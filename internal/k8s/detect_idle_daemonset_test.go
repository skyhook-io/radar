package k8s

import (
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func idleDaemonSet(edits ...func(*appsv1.DaemonSet)) *appsv1.DaemonSet {
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "exporter", Namespace: "prod", Generation: 1},
		Spec:       appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl()}}},
		Status:     appsv1.DaemonSetStatus{ObservedGeneration: 1},
	}
	for _, edit := range edits {
		edit(ds)
	}
	return ds
}

// initIdleEnv serves no custom kinds beyond the given Rollouts, so their
// absence is known rather than undiscovered.
func initIdleEnv(t *testing.T, typed []runtime.Object, rollouts ...*unstructured.Unstructured) {
	t.Helper()
	initDormancyEnv(t, typed, rollouts...)
	if len(rollouts) == 0 {
		serveNoCustomKinds(t)
	}
}

func serveNoCustomKinds(t *testing.T) {
	t.Helper()
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
}

// wantServiceWarning also holds the shared predicate to the detector's answer:
// no reason means the Service is left alone.
func wantServiceWarning(t *testing.T, reason string) {
	t.Helper()
	var got, want []string
	for _, d := range DetectProblems(GetResourceCache(), "prod") {
		if d.Kind == "Service" {
			got = append(got, d.Severity+" "+d.Reason)
		}
	}
	if reason != "" {
		want = []string{"warning " + reason}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("detections = %q, want %q", got, want)
	}
	if idle := ServiceBackedByIdleDaemonSet(GetResourceCache(), scaleZeroSvc("prod")); idle != (reason == "") {
		t.Fatalf("idle = %v, but the detector said %q", idle, reason)
	}
}

func TestServiceBehindDaemonSetWithNoMatchingNodes(t *testing.T) {
	parked, running := int32(0), int32(1)
	for _, tc := range []struct {
		name     string
		objects  []runtime.Object
		rollouts []*unstructured.Unstructured
		reason   string
	}{
		{"no node matches", []runtime.Object{idleDaemonSet()}, nil, ""},
		{"two DaemonSets, no node matches either", []runtime.Object{idleDaemonSet(), idleDaemonSet(func(d *appsv1.DaemonSet) { d.Name = "exporter-arm" })}, nil, ""},
		{"wants pods but has none", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Status.DesiredNumberScheduled = 2 })}, nil, SelectorMatchesNoPodsReason},
		{"beside a DaemonSet that wants pods", []runtime.Object{idleDaemonSet(), idleDaemonSet(func(d *appsv1.DaemonSet) { d.Name, d.Status.DesiredNumberScheduled = "exporter-arm", 2 })}, nil, SelectorMatchesNoPodsReason},
		{"wrong selector", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Spec.Template.Labels = map[string]string{"app": "web"} })}, nil, SelectorMatchesNoPodsReason},
		{"another namespace", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Namespace = "other" })}, nil, SelectorMatchesNoPodsReason},
		{"status not refreshed", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Generation = 2 })}, nil, SelectorMatchesNoPodsReason},
		{"being deleted", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) {
			d.DeletionTimestamp, d.Finalizers = &metav1.Time{Time: time.Now()}, []string{"test/hold"}
		})}, nil, SelectorMatchesNoPodsReason},
		{"beside a Deployment that wants pods", []runtime.Object{idleDaemonSet(), deploymentWithReplicas("api", "prod", running, lbl())}, nil, SelectorMatchesNoPodsReason},
		{"beside a Deployment at zero", []runtime.Object{idleDaemonSet(), deploymentWithReplicas("api", "prod", parked, lbl())}, nil, ScaledToZeroReason},
		{"beside a Rollout that wants pods", []runtime.Object{idleDaemonSet()}, []*unstructured.Unstructured{argoRolloutScaled("api", "prod", 1, lbl())}, SelectorMatchesNoPodsReason},
		{"beside an unrelated Rollout", []runtime.Object{idleDaemonSet()}, []*unstructured.Unstructured{argoRolloutScaled("web", "prod", 1, map[string]string{"app": "web"})}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			initIdleEnv(t, append(tc.objects, scaleZeroSvc("prod")), tc.rollouts...)
			wantServiceWarning(t, tc.reason)
		})
	}
}

// Audit, trace and resource reads use the predicate; only the detector's own
// scan may start the Rollout watch.
func TestIdleDaemonSetWithUnwatchedRollouts(t *testing.T) {
	defer ResetTestState()
	initIdleEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "RolloutList"})
	client.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", nil)
	})
	if err := InitTestDynamicResourceCache(client, []APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "Rollout", Name: gvr.Resource, Namespaced: true, Verbs: []string{"list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	client.ClearActions()
	if ServiceBackedByIdleDaemonSet(GetResourceCache(), scaleZeroSvc("prod")) {
		t.Error("an unread Rollout could be the backend, yet the Service was called idle")
	}
	if actions, watched := client.Actions(), GetDynamicResourceCache().GetWatchedResources(); len(actions) != 0 || len(watched) != 0 {
		t.Errorf("asking started a read: actions %v, watched %v", actions, watched)
	}
	wantServiceWarning(t, SelectorMatchesNoPodsReason)
}

func TestIdleDaemonSetWhenRolloutsCannotBeDiscovered(t *testing.T) {
	for _, tc := range []struct {
		group, reason string
	}{
		{"argoproj.io", SelectorMatchesNoPodsReason},
		{"metrics.k8s.io", ""},
	} {
		t.Run(tc.group, func(t *testing.T) {
			defer ResetTestState()
			initIdleEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
			restore, err := SetTestResourceDiscovery(fakeDiscoveryWithPartialGroup(t, tc.group, "v1"))
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			wantServiceWarning(t, tc.reason)
		})
	}
}

func TestIdleDaemonSetWithoutDiscovery(t *testing.T) {
	defer ResetTestState()
	initDormancyEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
	wantServiceWarning(t, SelectorMatchesNoPodsReason)
}

func TestIdleDaemonSetNeedsCompleteWorkloadReads(t *testing.T) {
	for _, kind := range []string{"pods", "daemonsets", "deployments", "statefulsets"} {
		t.Run(kind+" still loading", func(t *testing.T) {
			defer ResetTestState()
			client := fake.NewClientset(scaleZeroSvc("prod"), idleDaemonSet())
			if err := InitTestPromotedSyncingCache(client, 5*time.Second, time.Hour, map[string]time.Duration{kind: time.Hour}); err != nil {
				t.Fatal(err)
			}
			serveNoCustomKinds(t)
			if ServiceBackedByIdleDaemonSet(GetResourceCache(), scaleZeroSvc("prod")) {
				t.Fatalf("%s is still loading, yet the Service was called idle", kind)
			}
		})
		t.Run(kind+" not readable", func(t *testing.T) {
			defer ResetTestState()
			scopes := map[string]k8score.ResourceScope{}
			for _, r := range []string{"services", "pods", "daemonsets", "deployments", "statefulsets"} {
				scopes[r] = k8score.ResourceScope{Enabled: r != kind}
			}
			if err := InitScopedTestResourceCache(fake.NewClientset(scaleZeroSvc("prod"), idleDaemonSet()), scopes); err != nil {
				t.Fatal(err)
			}
			serveNoCustomKinds(t)
			if ServiceBackedByIdleDaemonSet(GetResourceCache(), scaleZeroSvc("prod")) {
				t.Fatalf("%s can't be read, yet the Service was called idle", kind)
			}
		})
	}
}
