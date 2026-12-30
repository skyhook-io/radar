package k8s

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// NodeFaultTestObjects is a GPU cluster for node fault Issue tests: gpu-1 has
// an NVSentinel GpuMemWatch fault, gpu-2 an EKS AcceleratedHardwareReady=False
// fault and gpu-3 only healthy or unknown conditions. Every node offers fewer
// GPUs than it has. Pods ml/trainer and other/hidden-trainer request GPUs on
// gpu-1, ml/eks-trainer on gpu-2; ml/web (no GPU) and ml/finished (Succeeded)
// are on gpu-1 too. For tests only: production code never calls it.
func NodeFaultTestObjects() []runtime.Object {
	since := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	gpus := func(n string) corev1.ResourceList {
		return corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(n)}
	}
	node := func(name string, conds ...corev1.NodeCondition) *corev1.Node {
		for i := range conds {
			conds[i].LastTransitionTime = since
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Now().Add(-48 * time.Hour))},
			Status: corev1.NodeStatus{
				Conditions:  append([]corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}, conds...),
				Capacity:    gpus("8"),
				Allocatable: gpus("7"),
			},
		}
	}
	pod := func(ns, name, nodeName string, requests corev1.ResourceList, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: since},
			Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{
				Name: "c", Image: "busybox", Resources: corev1.ResourceRequirements{Requests: requests, Limits: requests},
			}}},
			Status: corev1.PodStatus{Phase: phase},
		}
	}
	return []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
		node("gpu-1", corev1.NodeCondition{Type: "GpuMemWatch", Status: corev1.ConditionTrue, Reason: "GpuMemWatchIsNotHealthy", Message: "DBE detected on GPU 0"}),
		node("gpu-2", corev1.NodeCondition{Type: "AcceleratedHardwareReady", Status: corev1.ConditionFalse, Reason: "NvidiaXID79Error"}),
		node("gpu-3", corev1.NodeCondition{Type: "AcceleratedHardwareReady", Status: corev1.ConditionTrue}, corev1.NodeCondition{Type: "VendorGpuWatch", Status: corev1.ConditionTrue}),
		pod("ml", "trainer", "gpu-1", gpus("1"), corev1.PodRunning),
		pod("other", "hidden-trainer", "gpu-1", gpus("1"), corev1.PodRunning),
		pod("ml", "web", "gpu-1", nil, corev1.PodRunning),
		pod("ml", "finished", "gpu-1", gpus("1"), corev1.PodSucceeded),
		pod("ml", "eks-trainer", "gpu-2", gpus("2"), corev1.PodRunning),
	}
}
