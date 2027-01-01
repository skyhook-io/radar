package audit

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestRunFromCacheServiceBehindDaemonSetWithNoMatchingNodes(t *testing.T) {
	for desired, want := range map[int32]int{0: 0, 2: 1} {
		selector := map[string]string{"app": "exporter"}
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "exporter", Namespace: "prod"}, Spec: corev1.ServiceSpec{Selector: selector}}
		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "exporter", Namespace: "prod"},
			Spec:       appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: selector}}},
			Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: desired},
		}
		if err := k8s.InitTestResourceCache(fake.NewClientset(svc, ds)); err != nil {
			t.Fatal(err)
		}
		if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, f := range RunFromCache(k8s.GetResourceCache(), []string{"prod"}, nil).Findings {
			if f.CheckID == "serviceNoMatchingPods" {
				got++
			}
		}
		k8s.ResetTestState()
		if got != want {
			t.Errorf("DaemonSet wanting %d pods: %d findings, want %d", desired, got, want)
		}
	}
}
