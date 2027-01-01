package k8s

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func idleDaemonSet(desired int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "exporter", Namespace: "prod", Generation: 1},
		Spec:       appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}}}},
		Status:     appsv1.DaemonSetStatus{ObservedGeneration: 1, DesiredNumberScheduled: desired},
	}
}

func edited(edit func(*appsv1.DaemonSet)) *appsv1.DaemonSet {
	ds := idleDaemonSet(0)
	edit(ds)
	return ds
}

func ingressTo(service string) *networkingv1.Ingress {
	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "front", Namespace: "prod"},
		Spec:       networkingv1.IngressSpec{DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: service}}},
	}
}

func routeTo(namespace, service string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute",
		"metadata": map[string]any{"name": "front", "namespace": "edge"},
		"spec":     map[string]any{"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": service, "namespace": namespace}}}}},
	}}
}

func traefikRouteTo(namespace, service string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "IngressRoute",
		"metadata": map[string]any{"name": "front", "namespace": namespace},
		"spec":     map[string]any{"routes": []any{map[string]any{"services": []any{map[string]any{"name": service}}}}},
	}}
}

func webhookTo(namespace, service, failurePolicy string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingWebhookConfiguration",
		"metadata": map[string]any{"name": "policy"},
		"webhooks": []any{map[string]any{
			"name": "validate.example.com", "failurePolicy": failurePolicy,
			"clientConfig": map[string]any{"service": map[string]any{"namespace": namespace, "name": service}},
		}},
	}}
}

func watchTrafficSources(t *testing.T, objects []runtime.Object) {
	t.Helper()
	gvrs := map[schema.GroupVersionResource]string{
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:                         "HTTPRouteList",
		{Group: "traefik.io", Version: "v1alpha1", Resource: "ingressroutes"}:                               "IngressRouteList",
		{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}: "ValidatingWebhookConfigurationList",
	}
	verbs := []string{"list", "watch"}
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvrs, objects...), []APIResource{
		{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute", Name: "httproutes", Namespaced: true, Verbs: verbs},
		{Group: "traefik.io", Version: "v1alpha1", Kind: "IngressRoute", Name: "ingressroutes", Namespaced: true, Verbs: verbs},
		{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Name: "validatingwebhookconfigurations", Verbs: verbs},
	}); err != nil {
		t.Fatal(err)
	}
	for gvr := range gvrs {
		if err := GetDynamicResourceCache().EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !GetDynamicResourceCache().WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("%s did not sync", gvr.Resource)
		}
	}
}

func TestServiceBehindDaemonSetWithNoMatchingNodes(t *testing.T) {
	zero := int32(0)
	parked := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}}}},
	}
	finished := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job", Namespace: "prod", Labels: map[string]string{"app": "api"}},
		Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
	for _, tc := range []struct {
		name         string
		objects      []runtime.Object
		dynamic      []runtime.Object
		editService  func(*corev1.Service)
		wantSeverity string
		wantReason   string
		wantIdle     bool
	}{
		{name: "no node matches", objects: []runtime.Object{idleDaemonSet(0)}, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "headless", objects: []runtime.Object{idleDaemonSet(0)}, editService: func(s *corev1.Service) { s.Spec.ClusterIP = "None" }, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "two DaemonSets, no node matches either", objects: []runtime.Object{idleDaemonSet(0), edited(func(d *appsv1.DaemonSet) { d.Name = "exporter-arm" })}, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "LoadBalancer", objects: []runtime.Object{idleDaemonSet(0)}, editService: func(s *corev1.Service) { s.Spec.Type = corev1.ServiceTypeLoadBalancer }, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "external IP", objects: []runtime.Object{idleDaemonSet(0)}, editService: func(s *corev1.Service) { s.Spec.ExternalIPs = []string{"192.0.2.1"} }, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "behind an Ingress", objects: []runtime.Object{idleDaemonSet(0), ingressTo("api")}, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "beside an Ingress to another Service", objects: []runtime.Object{idleDaemonSet(0), ingressTo("web")}, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "behind a route in another namespace", objects: []runtime.Object{idleDaemonSet(0)}, dynamic: []runtime.Object{routeTo("prod", "api")}, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "behind a Traefik route", objects: []runtime.Object{idleDaemonSet(0)}, dynamic: []runtime.Object{traefikRouteTo("prod", "api")}, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "beside a webhook to another Service", objects: []runtime.Object{idleDaemonSet(0)}, dynamic: []runtime.Object{webhookTo("prod", "web", "Fail")}, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "behind a fail-closed webhook", objects: []runtime.Object{idleDaemonSet(0)}, dynamic: []runtime.Object{webhookTo("prod", "api", "Fail")}, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "behind a fail-open webhook", objects: []runtime.Object{idleDaemonSet(0)}, dynamic: []runtime.Object{webhookTo("prod", "api", "Ignore")}, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "status not refreshed", objects: []runtime.Object{edited(func(d *appsv1.DaemonSet) { d.Generation = 2 })}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "being deleted", objects: []runtime.Object{edited(func(d *appsv1.DaemonSet) {
			d.DeletionTimestamp = &metav1.Time{Time: time.Now()}
			d.Finalizers = []string{"test/hold"}
		})}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "same labels in another namespace", objects: []runtime.Object{edited(func(d *appsv1.DaemonSet) { d.Namespace = "other" })}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "wants pods but has none", objects: []runtime.Object{idleDaemonSet(2)}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "nothing matches the selector", wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "beside a Deployment at zero", objects: []runtime.Object{idleDaemonSet(0), parked}, wantSeverity: "warning", wantReason: ScaledToZeroReason},
		{name: "a DaemonSet wanting pods beside a Deployment at zero", objects: []runtime.Object{idleDaemonSet(2), parked}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "finished pods match", objects: []runtime.Object{idleDaemonSet(0), finished}, wantSeverity: "warning", wantReason: SelectorMatchesOnlyCompletedPodsReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			svc := scaleZeroSvc("prod")
			if tc.editService != nil {
				tc.editService(svc)
			}
			if err := InitTestResourceCache(fake.NewClientset(append(tc.objects, svc)...)); err != nil {
				t.Fatal(err)
			}
			watchTrafficSources(t, tc.dynamic)
			var got []Detection
			for _, d := range DetectProblems(GetResourceCache(), "prod") {
				if d.Kind == "Service" && d.Reason != "LoadBalancer pending" {
					got = append(got, d)
				}
			}
			if len(got) != 1 || got[0].Severity != tc.wantSeverity || got[0].Reason != tc.wantReason {
				t.Fatalf("detections = %+v, want one %s %q", got, tc.wantSeverity, tc.wantReason)
			}
			idle := IdleBackendForService(GetResourceCache(), svc)
			if (idle != nil) != tc.wantIdle || idle != nil && idle.InUse != (tc.wantSeverity == "warning") {
				t.Fatalf("idle backend = %+v, want idle %v", idle, tc.wantIdle)
			}
		})
	}
}

func TestIdleDaemonSetServiceKeepsItsWarningUntilSendersAreRead(t *testing.T) {
	verbs := []string{"list", "watch"}
	for _, unread := range []APIResource{
		{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute", Name: "httproutes", Namespaced: true, Verbs: verbs},
		{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingWebhookConfiguration", Name: "validatingwebhookconfigurations", Verbs: verbs},
	} {
		t.Run(unread.Kind, func(t *testing.T) {
			defer ResetTestState()
			svc := scaleZeroSvc("prod")
			if err := InitTestResourceCache(fake.NewClientset(svc, idleDaemonSet(0))); err != nil {
				t.Fatal(err)
			}
			if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{unread}); err != nil {
				t.Fatal(err)
			}
			if idle := IdleBackendForService(GetResourceCache(), svc); idle == nil || !idle.InUse {
				t.Fatalf("idle backend = %+v, want in use while %s is unread", idle, unread.Kind)
			}
		})
	}
}

func TestIdleDaemonSetNeedsReadableWorkloads(t *testing.T) {
	for _, unread := range []string{"daemonsets", "deployments", "statefulsets"} {
		t.Run(unread, func(t *testing.T) {
			svc := scaleZeroSvc("prod")
			scopes := map[string]k8score.ResourceScope{}
			for _, r := range []string{"pods", "services", "deployments", "statefulsets", "daemonsets"} {
				scopes[r] = k8score.ResourceScope{Enabled: r != unread}
			}
			core, err := k8score.NewResourceCache(k8score.CacheConfig{Client: fake.NewClientset(svc, idleDaemonSet(0)), ResourceScopes: scopes})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(core.Stop)
			cache := &ResourceCache{ResourceCache: core}
			if idle := IdleBackendForService(cache, svc); idle != nil {
				t.Fatalf("an unread kind must not prove the Service idle: %+v", idle)
			}
			got := detectServiceBackendProblems(cache, svc, nil, time.Now())
			if len(got) != 1 || got[0].Severity != "warning" || !strings.Contains(got[0].Message, "Radar can't read") {
				t.Fatalf("detections = %+v, want a warning that names the gap", got)
			}
		})
	}
}
