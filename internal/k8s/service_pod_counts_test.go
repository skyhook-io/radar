package k8s

import (
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestCountServicePods(t *testing.T) {
	service := func(name string, selector map[string]string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"}, Spec: corev1.ServiceSpec{Selector: selector}}
	}
	pod := func(namespace string, labels map[string]string, phase corev1.PodPhase, ready bool) *corev1.Pod {
		status := corev1.ConditionFalse
		if ready {
			status = corev1.ConditionTrue
		}
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Labels: labels},
			Status: corev1.PodStatus{Phase: phase, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}}}
	}
	web, webBlue := map[string]string{"app": "web"}, map[string]string{"app": "web", "track": "blue"}
	terminating := pod("shop", web, corev1.PodRunning, true)
	terminating.DeletionTimestamp = new(metav1.Now())
	external := service("external", web)
	external.Spec.Type = corev1.ServiceTypeExternalName

	got := CountServicePods(
		[]runtime.Object{service("web", web), service("web-blue", webBlue), service("empty", map[string]string{"app": "gone"}), service("manual", nil), external},
		[]runtime.Object{
			pod("shop", web, corev1.PodRunning, true),
			pod("shop", webBlue, corev1.PodRunning, true),
			pod("shop", webBlue, corev1.PodPending, false),
			terminating,
			pod("shop", web, corev1.PodFailed, false),
			pod("shop", web, corev1.PodSucceeded, false),
			pod("shop", map[string]string{"track": "blue"}, corev1.PodRunning, true),
			pod("other", web, corev1.PodRunning, true),
		})
	want := map[string]ServicePodCount{"shop/web": {Ready: 2, Total: 3, Terminating: 1}, "shop/web-blue": {Ready: 1, Total: 2}, "shop/empty": {}}
	if !maps.Equal(got, want) {
		t.Fatalf("CountServicePods = %v, want %v", got, want)
	}
}
