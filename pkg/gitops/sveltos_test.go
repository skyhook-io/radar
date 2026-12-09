package gitops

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
)

func newFakeSveltosClient(version string, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	cpGVR := schema.GroupVersionResource{Group: SveltosConfigGroup, Version: version, Resource: "clusterprofiles"}
	pGVR := schema.GroupVersionResource{Group: SveltosConfigGroup, Version: version, Resource: "profiles"}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR: "ClusterProfileList",
		pGVR:  "ProfileList",
	}, objs...)
}

func makeSveltosProfile(version, kind, ns, name, rv string, anns map[string]string, terminating bool) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": SveltosConfigGroup + "/" + version,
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

func TestResolveSveltosKindAndServedVersion(t *testing.T) {
	for _, tc := range []struct {
		input      string
		kind       string
		resource   string
		namespaced bool
	}{
		{"ClusterProfile", SveltosKindClusterProfile, "clusterprofiles", false},
		{"clusterprofiles", SveltosKindClusterProfile, "clusterprofiles", false},
		{"Profile", SveltosKindProfile, "profiles", true},
		{"profiles", SveltosKindProfile, "profiles", true},
	} {
		entry, err := ResolveSveltosKind(tc.input)
		if err != nil {
			t.Fatalf("ResolveSveltosKind(%q): %v", tc.input, err)
		}
		if entry.Kind != tc.kind || entry.GVR.Resource != tc.resource || entry.GVR.Group != SveltosConfigGroup || entry.GVR.Version != "v1beta1" || entry.Namespaced != tc.namespaced {
			t.Fatalf("entry = %+v", entry)
		}
		served := entry.Served(func(group, kind string) (schema.GroupVersionResource, bool) {
			if group == SveltosConfigGroup && kind == tc.kind {
				return schema.GroupVersionResource{Group: group, Version: "v1", Resource: tc.resource}, true
			}
			return schema.GroupVersionResource{}, false
		})
		if served.GVR.Version != "v1" {
			t.Fatalf("served version = %q, want v1", served.GVR.Version)
		}
	}
	if _, err := ResolveSveltosKind("ClusterSummary"); !errors.Is(err, ErrInvalidSveltosKind) {
		t.Fatalf("err = %v, want ErrInvalidSveltosKind", err)
	}
}

func TestSetSveltosProfilePaused(t *testing.T) {
	cpEntry, _ := ResolveSveltosKind("ClusterProfile")
	pEntry, _ := ResolveSveltosKind("Profile")

	t.Run("invalid kind", func(t *testing.T) {
		_, err := SetSveltosProfilePaused(context.Background(), newFakeSveltosClient("v1beta1"), SveltosKindEntry{Kind: "ClusterSummary"}, "fleet", "p", true, SveltosPauseOptions{})
		if !errors.Is(err, ErrInvalidSveltosKind) {
			t.Fatalf("err = %v, want ErrInvalidSveltosKind", err)
		}
	})

	t.Run("uses discovery served GVR version", func(t *testing.T) {
		served := cpEntry.Served(func(group, kind string) (schema.GroupVersionResource, bool) {
			return schema.GroupVersionResource{Group: SveltosConfigGroup, Version: "v1", Resource: "clusterprofiles"}, true
		})
		dyn := newFakeSveltosClient("v1", makeSveltosProfile("v1", SveltosKindClusterProfile, "", "platform", "7", nil, false))
		res, err := SetSveltosProfilePaused(context.Background(), dyn, served, "", "platform", true, SveltosPauseOptions{ExpectedResourceVersion: "7"})
		if err != nil {
			t.Fatalf("SetSveltosProfilePaused: %v", err)
		}
		if !res.PauseAnnotationPresent || res.Profile == nil || res.ResourceVersion != "7" || res.Outcome.Outcome != SveltosPauseOutcomeApplied || res.Outcome.UID != "uid-1" {
			t.Fatalf("res = %+v", res)
		}
		for _, a := range dyn.Actions() {
			if a.GetResource().Version != "v1" {
				t.Fatalf("action used version %q, want v1", a.GetResource().Version)
			}
		}
	})

	t.Run("omitted expected version still binds to read version", func(t *testing.T) {
		dyn := newFakeSveltosClient("v1beta1", makeSveltosProfile("v1beta1", SveltosKindProfile, "fleet", "app", "12", nil, false))
		res, err := SetSveltosProfilePaused(context.Background(), dyn, pEntry, "fleet", "app", true, SveltosPauseOptions{ExpectedUID: "uid-1"})
		if err != nil {
			t.Fatalf("SetSveltosProfilePaused: %v", err)
		}
		if !res.PauseAnnotationPresent || res.NoChange || res.Outcome.Outcome != SveltosPauseOutcomeApplied || res.Profile == nil {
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
		// Idempotent repeat returns already_in_desired_state without patching.
		dyn.ClearActions()
		repeat, err := SetSveltosProfilePaused(context.Background(), dyn, pEntry, "fleet", "app", true, SveltosPauseOptions{ExpectedUID: "uid-1", ExpectedResourceVersion: "12"})
		if err != nil {
			t.Fatalf("repeat SetSveltosProfilePaused: %v", err)
		}
		if !repeat.NoChange || repeat.Outcome.Outcome != SveltosPauseOutcomeAlreadyInDesiredState || repeat.Outcome.UID != "uid-1" {
			t.Fatalf("repeat = %+v", repeat)
		}
		if len(dyn.Actions()) != 1 {
			t.Fatalf("repeat actions = %v, want GET only", dyn.Actions())
		}
	})

	t.Run("classifies RBAC and admission denials and preserves conflict/terminating sentinels", func(t *testing.T) {
		gr := schema.GroupResource{Group: SveltosConfigGroup, Resource: "clusterprofiles"}
		vapErr := apierrors.NewForbidden(gr, "p", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: frozen`))
		vapErr.ErrStatus.Reason, vapErr.ErrStatus.Code = metav1.StatusReasonInvalid, 422
		webhookConflict := &apierrors.StatusError{ErrStatus: metav1.Status{
			Code: 409, Reason: metav1.StatusReasonConflict,
			Message: `admission webhook "change-window.example" denied the request: freeze`,
		}}
		for _, tc := range []struct {
			name          string
			obj           *unstructured.Unstructured
			verb          string
			inject        error
			rv            string
			uid           string
			paused        bool
			wantErr       error
			wantNotFound  bool
			wantRBAC      bool
			wantAdmission bool
		}{
			{name: "not found", paused: true, wantNotFound: true},
			{name: "read RBAC forbidden", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "get", inject: apierrors.NewForbidden(gr, "p", errors.New(`User "alice" cannot get resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`)), paused: true, wantRBAC: true},
			{name: "patch RBAC forbidden", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: apierrors.NewForbidden(gr, "p", errors.New(`User "alice" cannot patch resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`)), paused: true, wantRBAC: true},
			{name: "patch admission webhook 403", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: apierrors.NewForbidden(gr, "p", errors.New(`admission webhook "kyverno.svc" denied the request: frozen`)), paused: true, wantAdmission: true},
			{name: "patch ValidatingAdmissionPolicy 422", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: vapErr, paused: true, wantAdmission: true},
			{name: "patch admission webhook 409 stays admission not conflict", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: webhookConflict, paused: true, wantAdmission: true},
			{name: "read conflict", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "get", inject: apierrors.NewConflict(gr, "p", nil), paused: true, wantErr: ErrVersionChanged},
			{name: "version mismatch", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "8", nil, false), rv: "7", paused: true, wantErr: ErrVersionChanged},
			{name: "version mismatch even when already paused", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "8", map[string]string{SveltosPauseAnnotation: "true"}, false), rv: "7", uid: "uid-1", paused: true, wantErr: ErrVersionChanged},
			{name: "version mismatch even when already resumed", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "8", nil, false), rv: "7", uid: "uid-1", paused: false, wantErr: ErrVersionChanged},
			{name: "uid mismatch", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), rv: "7", uid: "uid-other", paused: true, wantErr: ErrVersionChanged},
			{name: "uid mismatch even when already paused", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", map[string]string{SveltosPauseAnnotation: "true"}, false), rv: "7", uid: "uid-other", paused: true, wantErr: ErrVersionChanged},
			{name: "patch conflict", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, false), verb: "patch", inject: apierrors.NewConflict(gr, "p", nil), rv: "7", paused: true, wantErr: ErrVersionChanged},
			{name: "terminating pause", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", map[string]string{SveltosPauseAnnotation: "true"}, true), rv: "7", paused: true, wantErr: ErrResourceTerminating},
			{name: "terminating unpaused resume", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", nil, true), rv: "7", paused: false, wantErr: ErrResourceTerminating},
			{name: "terminating pause with stale version still conflicts first", obj: makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "8", map[string]string{SveltosPauseAnnotation: "true"}, true), rv: "7", uid: "uid-1", paused: true, wantErr: ErrVersionChanged},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var objs []runtime.Object
				if tc.obj != nil {
					objs = append(objs, tc.obj)
				}
				dyn := newFakeSveltosClient("v1beta1", objs...)
				if tc.verb != "" {
					dyn.PrependReactor(tc.verb, "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
						return true, nil, tc.inject
					})
				}
				_, err := SetSveltosProfilePaused(context.Background(), dyn, cpEntry, "", "p", tc.paused, SveltosPauseOptions{
					ExpectedResourceVersion: tc.rv,
					ExpectedUID:             tc.uid,
				})
				if tc.wantNotFound && !apierrors.IsNotFound(err) {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				var denied *PermissionDenied
				if tc.wantRBAC && (!errors.As(err, &denied) || denied.Kind != SveltosKindClusterProfile || denied.Verb != tc.verb) {
					t.Fatalf("err = %v, denied = %+v, want PermissionDenied", err, denied)
				}
				var admission *AdmissionDenied
				if tc.wantAdmission && (!errors.As(err, &admission) || errors.Is(err, ErrVersionChanged) || admission.Summary() == "") {
					t.Fatalf("err = %v, admission = %+v, want AdmissionDenied", err, admission)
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

	t.Run("mutating admission reverting pause annotation fails with ErrPauseMutationNotApplied", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			initialAnns map[string]string
			wantPaused  bool
			storedAnns  map[string]string
		}{
			{name: "pause stripped by admission", initialAnns: nil, wantPaused: true, storedAnns: nil},
			{name: "resume re-added by admission", initialAnns: map[string]string{SveltosPauseAnnotation: "true"}, wantPaused: false, storedAnns: map[string]string{SveltosPauseAnnotation: "true"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				obj := makeSveltosProfile("v1beta1", SveltosKindClusterProfile, "", "p", "7", tc.initialAnns, false)
				dyn := newFakeSveltosClient("v1beta1", obj)
				dyn.PrependReactor("patch", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
					returned := obj.DeepCopy()
					returned.SetResourceVersion("8")
					returned.SetAnnotations(tc.storedAnns)
					return true, returned, nil
				})
				_, err := SetSveltosProfilePaused(context.Background(), dyn, cpEntry, "", "p", tc.wantPaused, SveltosPauseOptions{
					ExpectedResourceVersion: "7",
					ExpectedUID:             "uid-1",
				})
				if !errors.Is(err, ErrPauseMutationNotApplied) {
					t.Fatalf("err = %v, want ErrPauseMutationNotApplied", err)
				}
			})
		}
	})
}
