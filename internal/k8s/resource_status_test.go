package k8s

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDaemonSetStatusWithNoMatchingNodesIsNotProgressing(t *testing.T) {
	defer ResetTestState()
	ds := func(name string, desired, ready int32) *appsv1.DaemonSet {
		return &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kube-system"},
			Spec:       appsv1.DaemonSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}},
			Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, NumberReady: ready},
		}
	}
	if err := InitTestResourceCache(fake.NewClientset(ds("windows-only", 0, 0), ds("agent", 3, 3), ds("rolling", 3, 1))); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	for name, want := range map[string]string{"windows-only": "No matching nodes", "agent": "Running", "rolling": "Progressing"} {
		got := GetResourceCache().GetResourceStatus("DaemonSet", "kube-system", name)
		if got == nil || got.Status != want {
			t.Errorf("%s: status %+v, want %q", name, got, want)
		}
	}
}
