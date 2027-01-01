package k8s

import (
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

// wantServiceDetection also holds the shared predicate to the detector's answer.
func wantServiceDetection(t *testing.T, severity, reason string) {
	t.Helper()
	var got []Detection
	for _, d := range DetectProblems(GetResourceCache(), "prod") {
		if d.Kind == "Service" {
			got = append(got, d)
		}
	}
	if len(got) != 1 || got[0].Severity != severity || got[0].Reason != reason {
		t.Fatalf("detections = %+v, want one %s %q", got, severity, reason)
	}
	if idle := IdleDaemonSetForService(GetResourceCache(), scaleZeroSvc("prod")) != nil; idle != (reason == DaemonSetNoNodesReason) {
		t.Fatalf("idle = %v, but the detector said %q", idle, reason)
	}
}

func TestServiceBehindDaemonSetWithNoMatchingNodes(t *testing.T) {
	parked, running := int32(0), int32(1)
	for _, tc := range []struct {
		name     string
		objects  []runtime.Object
		rollouts []*unstructured.Unstructured
		severity string
		reason   string
	}{
		{"no node matches", []runtime.Object{idleDaemonSet()}, nil, "info", DaemonSetNoNodesReason},
		{"two DaemonSets, no node matches either", []runtime.Object{idleDaemonSet(), idleDaemonSet(func(d *appsv1.DaemonSet) { d.Name = "exporter-arm" })}, nil, "info", DaemonSetNoNodesReason},
		{"wants pods but has none", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Status.DesiredNumberScheduled = 2 })}, nil, "warning", SelectorMatchesNoPodsReason},
		{"beside a DaemonSet that wants pods", []runtime.Object{idleDaemonSet(), idleDaemonSet(func(d *appsv1.DaemonSet) { d.Name, d.Status.DesiredNumberScheduled = "exporter-arm", 2 })}, nil, "warning", SelectorMatchesNoPodsReason},
		{"wrong selector", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Spec.Template.Labels = map[string]string{"app": "web"} })}, nil, "warning", SelectorMatchesNoPodsReason},
		{"another namespace", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Namespace = "other" })}, nil, "warning", SelectorMatchesNoPodsReason},
		{"status not refreshed", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) { d.Generation = 2 })}, nil, "warning", SelectorMatchesNoPodsReason},
		{"being deleted", []runtime.Object{idleDaemonSet(func(d *appsv1.DaemonSet) {
			d.DeletionTimestamp, d.Finalizers = &metav1.Time{Time: time.Now()}, []string{"test/hold"}
		})}, nil, "warning", SelectorMatchesNoPodsReason},
		{"beside a Deployment that wants pods", []runtime.Object{idleDaemonSet(), deploymentWithReplicas("api", "prod", running, lbl())}, nil, "warning", SelectorMatchesNoPodsReason},
		{"beside a Deployment at zero", []runtime.Object{idleDaemonSet(), deploymentWithReplicas("api", "prod", parked, lbl())}, nil, "warning", ScaledToZeroReason},
		{"beside a Rollout that wants pods", []runtime.Object{idleDaemonSet()}, []*unstructured.Unstructured{argoRolloutScaled("api", "prod", 1, lbl())}, "warning", SelectorMatchesNoPodsReason},
		{"beside an unrelated Rollout", []runtime.Object{idleDaemonSet()}, []*unstructured.Unstructured{argoRolloutScaled("web", "prod", 1, map[string]string{"app": "web"})}, "info", DaemonSetNoNodesReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			initDormancyEnv(t, append(tc.objects, scaleZeroSvc("prod")), tc.rollouts...)
			wantServiceDetection(t, tc.severity, tc.reason)
		})
	}
}

// An unread workload kind could hold the Service's real backend; an unread
// webhook kind says nothing about it, and the chart leaves it unread by default.
func TestIdleDaemonSetWithAnUnreadCustomKind(t *testing.T) {
	verbs := []string{"list", "watch"}
	for _, tc := range []struct {
		unread   APIResource
		severity string
		reason   string
	}{
		{APIResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, Verbs: verbs}, "warning", SelectorMatchesNoPodsReason},
		{APIResource{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Name: "validatingwebhookconfigurations", Verbs: verbs}, "info", DaemonSetNoNodesReason},
	} {
		t.Run(tc.unread.Kind, func(t *testing.T) {
			defer ResetTestState()
			initDormancyEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				{Group: tc.unread.Group, Version: tc.unread.Version, Resource: tc.unread.Name}: tc.unread.Kind + "List",
			})
			client.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: tc.unread.Group, Resource: tc.unread.Name}, "", nil)
			})
			if err := InitTestDynamicResourceCache(client, []APIResource{tc.unread}); err != nil {
				t.Fatal(err)
			}
			wantServiceDetection(t, tc.severity, tc.reason)
		})
	}
}

func TestIdleDaemonSetBehindAWebhookKeepsItsWarning(t *testing.T) {
	defer ResetTestState()
	initDormancyEnv(t, []runtime.Object{idleDaemonSet(), scaleZeroSvc("prod")})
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
	wantServiceDetection(t, "warning", SelectorMatchesNoPodsReason)
}

func TestIdleDaemonSetNeedsCompleteWorkloadReads(t *testing.T) {
	for _, kind := range []string{"pods", "daemonsets", "deployments", "statefulsets"} {
		t.Run(kind+" still loading", func(t *testing.T) {
			defer ResetTestState()
			client := fake.NewClientset(scaleZeroSvc("prod"), idleDaemonSet())
			if err := InitTestPromotedSyncingCache(client, 5*time.Second, time.Hour, map[string]time.Duration{kind: time.Hour}); err != nil {
				t.Fatal(err)
			}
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
			if ds := IdleDaemonSetForService(GetResourceCache(), scaleZeroSvc("prod")); ds != nil {
				t.Fatalf("%s can't be read, yet the Service was called idle", kind)
			}
		})
	}
}
