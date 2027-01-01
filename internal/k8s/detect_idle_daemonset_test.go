package k8s

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
		serviceType  corev1.ServiceType
		wantSeverity string
		wantReason   string
		wantIdle     bool
	}{
		{name: "no node matches", objects: []runtime.Object{idleDaemonSet(0)}, wantSeverity: "info", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "exposed outside the cluster", objects: []runtime.Object{idleDaemonSet(0)}, serviceType: corev1.ServiceTypeLoadBalancer, wantSeverity: "warning", wantReason: DaemonSetNoNodesReason, wantIdle: true},
		{name: "wants pods but has none", objects: []runtime.Object{idleDaemonSet(2)}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "nothing matches the selector", wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "beside a Deployment at zero", objects: []runtime.Object{idleDaemonSet(0), parked}, wantSeverity: "warning", wantReason: ScaledToZeroReason},
		{name: "a DaemonSet wanting pods beside a Deployment at zero", objects: []runtime.Object{idleDaemonSet(2), parked}, wantSeverity: "warning", wantReason: SelectorMatchesNoPodsReason},
		{name: "finished pods match", objects: []runtime.Object{idleDaemonSet(0), finished}, wantSeverity: "warning", wantReason: SelectorMatchesOnlyCompletedPodsReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			svc := scaleZeroSvc("prod")
			svc.Spec.Type = tc.serviceType
			if err := InitTestResourceCache(fake.NewClientset(append(tc.objects, svc)...)); err != nil {
				t.Fatal(err)
			}
			var got []Detection
			for _, d := range DetectProblems(GetResourceCache(), "prod") {
				if d.Kind == "Service" && d.Reason != "LoadBalancer pending" {
					got = append(got, d)
				}
			}
			if len(got) != 1 || got[0].Severity != tc.wantSeverity || got[0].Reason != tc.wantReason {
				t.Fatalf("detections = %+v, want one %s %q", got, tc.wantSeverity, tc.wantReason)
			}
			if idle := ServiceIdleDaemonSets(GetResourceCache(), svc); (len(idle) > 0) != tc.wantIdle {
				t.Fatalf("idle DaemonSets = %d, want idle %v", len(idle), tc.wantIdle)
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
			if idle := ServiceIdleDaemonSets(cache, svc); len(idle) != 0 {
				t.Fatalf("an unread kind must not prove the Service idle: %d", len(idle))
			}
			got := detectServiceBackendProblems(cache, svc, nil, time.Now())
			if len(got) != 1 || got[0].Severity != "warning" || !strings.Contains(got[0].Message, "Radar can't read") {
				t.Fatalf("detections = %+v, want a warning that names the gap", got)
			}
		})
	}
}
