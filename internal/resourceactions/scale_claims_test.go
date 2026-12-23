package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestStatefulSetScaleDownWarnsAboutDeletedClaims(t *testing.T) {
	eng := NewDefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionStatefulSetScale)
	if !ok {
		t.Fatal("missing apps/StatefulSet/scale")
	}
	templates := []any{
		map[string]any{"metadata": map[string]any{"name": "data"}},
		map[string]any{"metadata": map[string]any{"name": "wal"}},
	}
	deleteOnScale := map[string]any{"whenScaled": "Delete", "whenDeleted": "Retain"}
	newClient := func(spec map[string]any, claims []string, listErr error) *dynamicfake.FakeDynamicClient {
		objects := []runtime.Object{setImagesWorkload("StatefulSet", "shop", "db", "uid-sts-1", "20", spec)}
		for _, name := range claims {
			objects = append(objects, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name}})
		}
		client := dynamicfake.NewSimpleDynamicClient(scheme.Scheme, objects...)
		if listErr != nil {
			client.PrependReactor("list", "persistentvolumeclaims", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, listErr })
		}
		return client
	}
	preview := func(spec map[string]any, replicas int, claims []string, listErr error) *pkgactions.PreviewResponse {
		t.Helper()
		resp, err := eng.Preview(context.Background(), def, ActionCall{Client: newClient(spec, claims, listErr)}, pkgactions.PreviewRequest{
			Target:     pkgactions.TargetRef{Namespace: "shop", Name: "db"},
			Parameters: json.RawMessage(fmt.Sprintf(`{"replicas":%d}`, replicas)),
		})
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		return resp
	}
	all := []string{"data-db-0", "wal-db-0", "data-db-1", "wal-db-1", "data-db-2", "wal-db-2", "data-db-3", "wal-db-3", "data-db-x", "data-db-03", "3", "data-other-3", "data-db-replica-3"}

	for _, tc := range []struct {
		name     string
		spec     map[string]any
		replicas int
		claims   []string
		listErr  error
		want     string
	}{
		{name: "names only the removed pods' claims", replicas: 3, claims: all, want: "removed pods: data-db-3, wal-db-3. What happens",
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "caps the names", replicas: 1, claims: all, want: "removed pods: data-db-1, wal-db-1, data-db-2, wal-db-2, data-db-3 and 1 more. What happens",
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "follows the first pod number", replicas: 1, claims: all, want: "removed pods: data-db-3, wal-db-3. What happens",
			spec: map[string]any{"replicas": int64(2), "ordinals": map[string]any{"start": int64(2)}, "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "omitted replicas means one", replicas: 0, claims: all, want: "removed pods: data-db-0, wal-db-0. What happens",
			spec: map[string]any{"volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "claims that cannot be listed", replicas: 3, claims: all, listErr: errors.New("forbidden"), want: "removed pods. Radar could not list the claims to name them. What happens",
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "orders pod numbers as numbers", replicas: 9, claims: []string{"data-db-10", "data-db-11", "data-db-9"}, want: "removed pods: data-db-9, data-db-10, data-db-11. What happens",
			spec: map[string]any{"replicas": int64(12), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "a count far beyond the claims", replicas: 3, claims: all, want: "removed pods: data-db-3, wal-db-3. What happens",
			spec: map[string]any{"replicas": int64(math.MaxInt32), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "no claim exists yet", replicas: 3, want: "removed pods. Radar found none right now. What happens",
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "scale up", replicas: 5, claims: all,
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "same count", replicas: 4, claims: all,
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
		{name: "retain on scale-down", replicas: 3, claims: all,
			spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": map[string]any{"whenScaled": "Retain", "whenDeleted": "Delete"}}},
		{name: "no policy", replicas: 3, claims: all, spec: map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates}},
		{name: "no claim templates", replicas: 3, claims: all,
			spec: map[string]any{"replicas": int64(4), "persistentVolumeClaimRetentionPolicy": deleteOnScale}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warnings := preview(tc.spec, tc.replicas, tc.claims, tc.listErr).Warnings
			if tc.want == "" {
				if len(warnings) != 0 {
					t.Fatalf("warnings = %+v, want none", warnings)
				}
				return
			}
			if len(warnings) != 1 || warnings[0].Code != "deletes_pvcs" || !strings.Contains(warnings[0].Message, tc.want) {
				t.Fatalf("warnings = %+v, want deletes_pvcs containing %q", warnings, tc.want)
			}
		})
	}

	// A policy switched to Delete after the review refuses the write. What the
	// claim list returns does not, and execute does not repeat it.
	retained := map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates}
	deleted := map[string]any{"replicas": int64(4), "volumeClaimTemplates": templates, "persistentVolumeClaimRetentionPolicy": deleteOnScale}
	execute := func(reviewed *pkgactions.PreviewResponse) (verbs []string, err *Error) {
		client := newClient(deleted, all, nil)
		_, _, _, err = eng.Execute(context.Background(), def, ActionCall{Client: client}, pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "db"}, Parameters: json.RawMessage(`{"replicas":3}`),
			ExecutionID: "scale-1", FromPreview: &reviewed.FromPreview,
		})
		for _, action := range client.Actions() {
			verbs = append(verbs, action.GetVerb())
		}
		return verbs, err
	}
	if verbs, err := execute(preview(retained, 3, all, nil)); err == nil || err.Code != "preview_mismatch" || slices.Contains(verbs, "patch") {
		t.Fatalf("policy switched to Delete: err = %v, calls = %v, want preview_mismatch and no patch", err, verbs)
	}
	for _, listErr := range []error{nil, errors.New("forbidden")} {
		if verbs, err := execute(preview(deleted, 3, nil, listErr)); err != nil || !slices.Contains(verbs, "patch") || slices.Contains(verbs, "list") {
			t.Fatalf("list error %v at preview: err = %v, calls = %v, want one patch and no list", listErr, err, verbs)
		}
	}
}
