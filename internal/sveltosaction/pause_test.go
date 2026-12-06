package sveltosaction

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/sveltos"
)

func newFakeClient(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	pGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR: "ClusterProfileList",
		pGVR:  "ProfileList",
	}, objs...)
}

func makeObj(kind, ns, name, rv string, anns map[string]string, terminating bool) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       kind,
		"metadata":   map[string]any{"name": name, "resourceVersion": rv, "uid": "uid-1"},
	}}
	if ns != "" {
		u.SetNamespace(ns)
	}
	if anns != nil {
		u.SetAnnotations(anns)
	}
	if terminating {
		now := metav1.Now()
		u.SetDeletionTimestamp(&now)
	}
	return u
}

func TestSetProfilePaused(t *testing.T) {
	t.Run("invalid kind", func(t *testing.T) {
		_, err := SetProfilePaused(context.Background(), newFakeClient(), "ClusterSummary", "fleet", "p", "", "", true)
		if !errors.Is(err, ErrInvalidKind) {
			t.Fatalf("err = %v, want ErrInvalidKind", err)
		}
	})

	t.Run("omitted expected version still binds to read version", func(t *testing.T) {
		dyn := newFakeClient(makeObj(KindProfile, "fleet", "app", "12", nil, false))
		res, err := SetProfilePaused(context.Background(), dyn, KindProfile, "fleet", "app", "", "uid-1", true)
		if err != nil {
			t.Fatalf("SetProfilePaused: %v", err)
		}
		if !res.Paused || res.NoChange {
			t.Fatalf("res = %+v", res)
		}
		actions := dyn.Actions()
		if len(actions) != 2 {
			t.Fatalf("actions = %v, want get+patch", actions)
		}
		pa := actions[1].(ktesting.PatchAction)
		var body map[string]any
		if err := json.Unmarshal(pa.GetPatch(), &body); err != nil {
			t.Fatal(err)
		}
		meta, _ := body["metadata"].(map[string]any)
		if meta["resourceVersion"] != "12" {
			t.Fatalf("patch metadata.resourceVersion = %v, want 12", meta["resourceVersion"])
		}
	})

	t.Run("sentinel errors", func(t *testing.T) {
		gr := schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterprofiles"}
		for _, tc := range []struct {
			name    string
			obj     *unstructured.Unstructured
			verb    string
			inject  error
			rv      string
			uid     string
			paused  bool
			wantErr error
		}{
			{name: "not found", paused: true, wantErr: ErrNotFound},
			{name: "read forbidden", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "get", inject: apierrors.NewForbidden(gr, "p", nil), paused: true, wantErr: ErrReadForbidden},
			{name: "read conflict", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "get", inject: apierrors.NewConflict(gr, "p", nil), paused: true, wantErr: ErrVersionChanged},
			{name: "patch forbidden", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: apierrors.NewForbidden(gr, "p", nil), paused: true, wantErr: ErrPatchForbidden},
			{name: "version mismatch", obj: makeObj(KindClusterProfile, "", "p", "8", nil, false), rv: "7", paused: true, wantErr: ErrVersionChanged},
			{name: "uid mismatch", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), rv: "7", uid: "uid-other", paused: true, wantErr: ErrVersionChanged},
			{name: "uid mismatch even when already paused", obj: makeObj(KindClusterProfile, "", "p", "7", map[string]string{sveltos.PauseAnnotation: "true"}, false), rv: "7", uid: "uid-other", paused: true, wantErr: ErrVersionChanged},
			{name: "patch conflict", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: apierrors.NewConflict(gr, "p", nil), rv: "7", paused: true, wantErr: ErrVersionChanged},
			{name: "terminating pause", obj: makeObj(KindClusterProfile, "", "p", "7", map[string]string{sveltos.PauseAnnotation: "true"}, true), rv: "7", paused: true, wantErr: ErrTerminating},
			{name: "terminating unpaused resume", obj: makeObj(KindClusterProfile, "", "p", "7", nil, true), rv: "7", paused: false, wantErr: ErrTerminating},
			{name: "read failure", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "get", inject: errors.New("boom"), paused: true, wantErr: ErrReadFailed},
			{name: "patch failure", obj: makeObj(KindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: errors.New("boom"), paused: true, wantErr: ErrPatchFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var objs []runtime.Object
				if tc.obj != nil {
					objs = append(objs, tc.obj)
				}
				dyn := newFakeClient(objs...)
				if tc.verb != "" {
					dyn.PrependReactor(tc.verb, "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
						return true, nil, tc.inject
					})
				}
				_, err := SetProfilePaused(context.Background(), dyn, KindClusterProfile, "", "p", tc.rv, tc.uid, tc.paused)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.uid != "" {
					for _, a := range dyn.Actions() {
						if a.GetVerb() == "patch" {
							t.Fatalf("unexpected patch on UID mismatch: %v", dyn.Actions())
						}
					}
				}
			})
		}
	})
}
