package capacity

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func limited(name string, limits map[corev1.ResourceName]string) corev1.Container {
	c := corev1.Container{Name: name, Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{}}}
	for k, v := range limits {
		c.Resources.Limits[k] = resource.MustParse(v)
	}
	return c
}

func onNode(name string, spec corev1.PodSpec) *corev1.Pod {
	spec.NodeName = "n1"
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}, Spec: spec, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

// Expected values are worked out by hand from the Kubernetes rules (containers
// and sidecars add up, an ordinary init container counts only if it is larger,
// a Pod-level limit replaces the containers' sum, overhead is added to
// non-zero limits), not from the code under test.
func TestAccountScheduledByNode_Limits(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	cpuMem := func(cpu, mem string) map[corev1.ResourceName]string {
		m := map[corev1.ResourceName]string{}
		if cpu != "" {
			m[corev1.ResourceCPU] = cpu
		}
		if mem != "" {
			m[corev1.ResourceMemory] = mem
		}
		return m
	}
	sidecar := limited("proxy", cpuMem("100m", "64Mi"))
	sidecar.RestartPolicy = &always

	cases := []struct {
		name                     string
		pod                      *corev1.Pod
		cpu, mem                 string
		cpuUnlimited, memUnlimit int
	}{
		{name: "fully limited", pod: onNode("a", corev1.PodSpec{Containers: []corev1.Container{limited("a", cpuMem("500m", "512Mi")), limited("b", cpuMem("250m", "256Mi"))}}),
			cpu: "750m", mem: "768Mi"},
		{name: "no memory limit on one container", pod: onNode("b", corev1.PodSpec{Containers: []corev1.Container{limited("a", cpuMem("200m", "")), limited("b", cpuMem("100m", "128Mi"))}}),
			cpu: "300m", mem: "128Mi", memUnlimit: 1},
		{name: "nothing limited", pod: onNode("c", corev1.PodSpec{Containers: []corev1.Container{{Name: "a"}}}),
			cpu: "0", mem: "0", cpuUnlimited: 1, memUnlimit: 1},
		{name: "native sidecar adds up", pod: onNode("d", corev1.PodSpec{InitContainers: []corev1.Container{sidecar}, Containers: []corev1.Container{limited("app", cpuMem("200m", "128Mi"))}}),
			cpu: "300m", mem: "192Mi"},
		{name: "larger ordinary init container wins", pod: onNode("e", corev1.PodSpec{InitContainers: []corev1.Container{limited("init", cpuMem("1", "1Gi"))}, Containers: []corev1.Container{limited("app", cpuMem("200m", "128Mi"))}}),
			cpu: "1", mem: "1Gi"},
		{name: "unlimited init container makes the Pod unlimited", pod: onNode("f", corev1.PodSpec{InitContainers: []corev1.Container{{Name: "init"}}, Containers: []corev1.Container{limited("app", cpuMem("200m", "128Mi"))}}),
			cpu: "200m", mem: "128Mi", cpuUnlimited: 1, memUnlimit: 1},
		{name: "pod-level limit replaces and bounds", pod: onNode("g", corev1.PodSpec{Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}}, Containers: []corev1.Container{limited("a", cpuMem("300m", "")), {Name: "b"}}}),
			cpu: "300m", mem: "2Gi", cpuUnlimited: 1},
		{name: "overhead added to non-zero limits only", pod: onNode("h", corev1.PodSpec{Overhead: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("32Mi")}, Containers: []corev1.Container{limited("a", cpuMem("100m", ""))}}),
			cpu: "150m", mem: "0", memUnlimit: 1},
		{name: "a limit of zero is no limit", pod: onNode("i", corev1.PodSpec{Containers: []corev1.Container{limited("a", cpuMem("500m", "64Mi")), limited("b", cpuMem("0", "64Mi"))}}),
			cpu: "500m", mem: "128Mi", cpuUnlimited: 1},
		{name: "a zero on an init container is no limit", pod: onNode("j", corev1.PodSpec{InitContainers: []corev1.Container{limited("init", cpuMem("0", "64Mi"))}, Containers: []corev1.Container{limited("a", cpuMem("100m", "64Mi"))}}),
			cpu: "100m", mem: "64Mi", cpuUnlimited: 1},
		{name: "a zero pod-level limit doesn't bound its containers", pod: onNode("k", corev1.PodSpec{Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("0")}}, Containers: []corev1.Container{limited("a", cpuMem("", "64Mi"))}}),
			cpu: "0", mem: "64Mi", cpuUnlimited: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := AccountScheduledByNode([]*corev1.Pod{tc.pod})["n1"]
			if node == nil {
				t.Fatal("no entry for n1")
			}
			if want := resource.MustParse(tc.cpu); node.CPULimit.Cmp(want) != 0 {
				t.Errorf("cpu limit = %s, want %s", node.CPULimit.String(), want.String())
			}
			if want := resource.MustParse(tc.mem); node.MemoryLimit.Cmp(want) != 0 {
				t.Errorf("memory limit = %s, want %s", node.MemoryLimit.String(), want.String())
			}
			if node.CPUUnlimited != tc.cpuUnlimited || node.MemoryUnlimited != tc.memUnlimit {
				t.Errorf("unlimited = cpu %d memory %d, want %d %d", node.CPUUnlimited, node.MemoryUnlimited, tc.cpuUnlimited, tc.memUnlimit)
			}
		})
	}
}

func TestAccountScheduledByNode_LimitsSkipTerminalKeepTerminating(t *testing.T) {
	done := onNode("done", corev1.PodSpec{Containers: []corev1.Container{limited("a", map[corev1.ResourceName]string{corev1.ResourceCPU: "1"})}})
	done.Status.Phase = corev1.PodSucceeded
	leaving := onNode("leaving", corev1.PodSpec{Containers: []corev1.Container{limited("a", map[corev1.ResourceName]string{corev1.ResourceCPU: "300m", corev1.ResourceMemory: "1Gi"})}})
	now := metav1.Now()
	leaving.DeletionTimestamp = &now
	node := AccountScheduledByNode([]*corev1.Pod{done, leaving})["n1"]
	if node.Pods != 1 || node.CPULimit.Cmp(resource.MustParse("300m")) != 0 {
		t.Fatalf("pods %d cpu limit %s, want 1 and 300m", node.Pods, node.CPULimit.String())
	}
}

// A resize the kubelet hasn't applied yet: the spec lowered the CPU limit to
// 500m, the container still runs with 1. Radar counts what the node may still
// have to honour (the larger), as it does for requests. kubectl describe node
// counts the spec alone.
func TestAccountScheduledByNode_LimitsDuringResize(t *testing.T) {
	pod := onNode("resizing", corev1.PodSpec{Containers: []corev1.Container{limited("a", map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "256Mi"})}})
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "a", Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("256Mi"),
	}}}}
	if limitsAreContainerSum(pod) {
		t.Fatal("a status limit above the spec must leave the fast path")
	}
	node := AccountScheduledByNode([]*corev1.Pod{pod})["n1"]
	if node.CPULimit.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("cpu limit = %s, want 1 (the running limit)", node.CPULimit.String())
	}
	if node.CPUUnlimited != 0 {
		t.Fatalf("unlimited counts follow the spec, got %d", node.CPUUnlimited)
	}
}

// Steady-state Pods carry status resources equal to the spec; they must keep
// the fast path for both requests and limits.
func TestLimitsFastPathKeepsSteadyStatePods(t *testing.T) {
	pod := onNode("steady", corev1.PodSpec{Containers: []corev1.Container{limited("a", map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "256Mi"})}})
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "a", Resources: &corev1.ResourceRequirements{Limits: pod.Spec.Containers[0].Resources.Limits.DeepCopy()}}}
	if !limitsAreContainerSum(pod) {
		t.Fatal("status limits equal to the spec should keep the fast path")
	}
}
