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

	"github.com/skyhook-io/radar/pkg/issuesapi"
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
// no reason means a caller who can read the DaemonSet is not warned, and one
// who can't gets the plain warning.
func wantServiceWarning(t *testing.T, reason string) {
	t.Helper()
	var got []Detection
	for _, d := range DetectProblems(GetResourceCache(), "prod") {
		if d.Kind == "Service" {
			got = append(got, d)
		}
	}
	idle := reason == ""
	if idle {
		reason = SelectorMatchesNoPodsReason
	}
	if len(got) != 1 || got[0].Severity != "warning" || got[0].Reason != reason || got[0].ExpectedWhenVerified != idle {
		t.Fatalf("detections = %+v, want one %q, expected %v", got, reason, idle)
	}
	if idle && (!slices.Equal(got[0].RequiredReads, []issuesapi.EvidenceRead{IdleDaemonSetEvidence("prod")}) || got[0].Degraded == nil || got[0].Degraded.Message != got[0].Message) {
		t.Fatalf("detection = %+v, want the plain warning for a caller who can't read the DaemonSet", got[0])
	}
	if found := IdleDaemonSetForService(GetResourceCache(), scaleZeroSvc("prod")) != nil; found != idle {
		t.Fatalf("idle = %v, but the detector said %v", found, idle)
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

// An unread workload kind could hold the Service's real backend; an unread
// webhook kind says nothing about it, and the chart leaves it unread by default.
func TestIdleDaemonSetWithAnUnreadCustomKind(t *testing.T) {
	verbs := []string{"list", "watch"}
	for _, tc := range []struct {
		unread APIResource
		reason string
	}{
		{APIResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, Verbs: verbs}, SelectorMatchesNoPodsReason},
		{APIResource{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Name: "validatingwebhookconfigurations", Verbs: verbs}, ""},
	} {
		t.Run(tc.unread.Kind, func(t *testing.T) {
			defer ResetTestState()
			initIdleEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				{Group: tc.unread.Group, Version: tc.unread.Version, Resource: tc.unread.Name}: tc.unread.Kind + "List",
			})
			client.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: tc.unread.Group, Resource: tc.unread.Name}, "", nil)
			})
			if err := InitTestDynamicResourceCache(client, []APIResource{tc.unread}); err != nil {
				t.Fatal(err)
			}
			wantServiceWarning(t, tc.reason)
		})
	}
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

func TestIdleDaemonSetBehindAWebhookKeepsItsWarning(t *testing.T) {
	defer ResetTestState()
	initIdleEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
	gvr := schema.GroupVersionResource{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}
	webhook := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingWebhookConfiguration",
		"metadata": map[string]any{"name": "policy"},
		"webhooks": []any{map[string]any{
			"name":         "validate.example.com",
			"clientConfig": map[string]any{"service": map[string]any{"namespace": "prod", "name": "api"}},
		}},
	}}
	if err := InitTestDynamicResourceCache(
		dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ValidatingWebhookConfigurationList"}, webhook),
		[]APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "ValidatingWebhookConfiguration", Name: gvr.Resource, Verbs: []string{"list", "watch"}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := GetDynamicResourceCache().EnsureWatching(gvr); err != nil || !GetDynamicResourceCache().WaitForSync(gvr, 2*time.Second) {
		t.Fatalf("webhook configurations did not sync: %v", err)
	}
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
			if ds := IdleDaemonSetForService(GetResourceCache(), scaleZeroSvc("prod")); ds != nil {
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
			if ds := IdleDaemonSetForService(GetResourceCache(), scaleZeroSvc("prod")); ds != nil {
				t.Fatalf("%s can't be read, yet the Service was called idle", kind)
			}
		})
	}
}
