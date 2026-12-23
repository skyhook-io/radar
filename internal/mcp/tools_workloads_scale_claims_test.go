package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestManageWorkloadScaleNamesDeletedClaims(t *testing.T) {
	replicas := int32(3)
	sts := &appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             &replicas,
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}},
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenScaled: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			},
		},
		Status: appsv1.StatefulSetStatus{Replicas: replicas},
	}
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "data-db-2"}}
	client := dynamicfake.NewSimpleDynamicClient(scheme.Scheme, sts, claim)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true, Verbs: []string{"patch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	scale := func(to int32) (warnings []any, verbs []string) {
		t.Helper()
		client.ClearActions()
		res, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "scale", Kind: "statefulset", Namespace: "shop", Name: "db", Replicas: &to,
		})
		if err != nil {
			t.Fatalf("scale to %d: %v", to, err)
		}
		for _, action := range client.Actions() {
			verbs = append(verbs, action.GetVerb())
		}
		warnings, _ = decodeToolResult(t, res)["warnings"].([]any)
		return warnings, verbs
	}
	if warnings, verbs := scale(4); warnings != nil || !slices.Equal(verbs, []string{"patch"}) {
		t.Fatalf("scale-up: warnings = %v, calls = %v, want none and one patch", warnings, verbs)
	}
	warnings, verbs := scale(2)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "removed pods: data-db-2.") {
		t.Fatalf("scale-down warnings = %v, want data-db-2 named", warnings)
	}
	if !slices.Equal(verbs, []string{"patch", "list"}) {
		t.Fatalf("scale-down calls = %v, want the write before the claim list", verbs)
	}
}
