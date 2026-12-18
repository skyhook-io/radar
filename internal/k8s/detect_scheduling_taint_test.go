package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const gpuTaintVerdict = "0/1 nodes are available: 1 node(s) had untolerated taint {nvidia.com/gpu: present}. preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling."

// Newer kube-scheduler releases no longer name the taint.
const unnamedTaintVerdict = "0/1 nodes are available: 1 node(s) had untolerated taint(s). preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling."

func gpuTaintedNodes(effects ...corev1.TaintEffect) []NodeFacts {
	var nodes []NodeFacts
	for _, e := range effects {
		nodes = append(nodes, NodeFacts{Name: "gpu-" + string(e), Taints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "present", Effect: e}}})
	}
	return nodes
}

func TestTaintToleranceCause(t *testing.T) {
	_, reasons := parseSchedulerMessage(gpuTaintVerdict)
	tests := []struct {
		name        string
		tolerations []corev1.Toleration
		nodes       []NodeFacts
		want        string
	}{
		{
			name:  "no toleration",
			nodes: gpuTaintedNodes(corev1.TaintEffectNoSchedule),
			want:  "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it.",
		},
		{
			name:  "no toleration, effect unknown",
			nodes: nil,
			want:  "Blocking taint nvidia.com/gpu=present. This Pod has no toleration for it.",
		},
		{
			name:  "nodes disagree on the effect",
			nodes: gpuTaintedNodes(corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute),
			want:  "Blocking taint nvidia.com/gpu=present. This Pod has no toleration for it.",
		},
		{
			name:        "same key, wrong value and effect",
			tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpEqual, Value: "true", Effect: corev1.TaintEffectNoExecute}},
			nodes:       gpuTaintedNodes(corev1.TaintEffectNoSchedule),
			want:        `Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod's toleration for nvidia.com/gpu doesn't match it (operator Equal, value "true", effect NoExecute).`,
		},
		{
			name:        "same key, effect unknown: can't tell",
			tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}},
			nodes:       nil,
			want:        "",
		},
		{
			name:        "nodes disagree on the effect, same key, wrong value",
			tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpEqual, Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			nodes:       gpuTaintedNodes(corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute),
			want:        `Blocking taint nvidia.com/gpu=present. This Pod's toleration for nvidia.com/gpu doesn't match it (operator Equal, value "true", effect NoSchedule).`,
		},
		{
			name:        "soft effect beside the hard one",
			tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpEqual, Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			nodes:       gpuTaintedNodes(corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule),
			want:        `Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod's toleration for nvidia.com/gpu doesn't match it (operator Equal, value "true", effect NoSchedule).`,
		},
		{
			name:  "only a soft effect on the target nodes",
			nodes: gpuTaintedNodes(corev1.TaintEffectPreferNoSchedule),
			want:  "",
		},
		{
			name:        "kubelet defaults only",
			tolerations: []corev1.Toleration{{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}},
			nodes:       gpuTaintedNodes(corev1.TaintEffectNoSchedule),
			want:        "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it.",
		},
		{
			name:        "already tolerated on every carrying node (stale verdict)",
			tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists}},
			nodes:       gpuTaintedNodes(corev1.TaintEffectNoSchedule),
			want:        "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{Spec: corev1.PodSpec{Tolerations: tt.tolerations}}
			if got := taintToleranceCause(pod, reasons, tt.nodes); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestTaintToleranceCause_UnnamedTaintFromTargetNodes(t *testing.T) {
	_, reasons := parseSchedulerMessage(unnamedTaintVerdict)
	gpuNode := NodeFacts{Name: "gpu-1", Labels: map[string]string{"pool": "gpu"}, Taints: []corev1.Taint{
		{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule},
		{Key: "node.kubernetes.io/not-ready", Effect: corev1.TaintEffectNoExecute},
		{Key: "team", Value: "ml", Effect: corev1.TaintEffectPreferNoSchedule},
	}}
	controlPlane := NodeFacts{Name: "cp", Labels: map[string]string{"pool": "system"}, Taints: []corev1.Taint{
		{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule},
		{Key: "dedicated", Value: "system", Effect: corev1.TaintEffectNoSchedule},
	}}
	nodes := []NodeFacts{gpuNode, controlPlane}
	tests := []struct {
		name string
		spec corev1.PodSpec
		want string
	}{
		{
			name: "selector targets the GPU pool",
			spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "gpu"}},
			want: "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it.",
		},
		{
			name: "selector targets the GPU pool, toleration has the wrong value",
			spec: corev1.PodSpec{
				NodeSelector: map[string]string{"pool": "gpu"},
				Tolerations:  []corev1.Toleration{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			},
			want: `Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod's toleration for nvidia.com/gpu doesn't match it (operator Equal, value "true", effect NoSchedule).`,
		},
		{
			name: "tolerates the GPU taint on its target nodes",
			spec: corev1.PodSpec{
				NodeSelector: map[string]string{"pool": "gpu"},
				Tolerations:  []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists}},
			},
			want: "",
		},
		{
			name: "no placement: every node's taints",
			spec: corev1.PodSpec{},
			want: "Blocking taint dedicated=system:NoSchedule. This Pod has no toleration for it. Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it.",
		},
		{
			name: "required affinity on metadata.name targets the system node",
			spec: corev1.PodSpec{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
					MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"cp"}}},
				}}},
			}}},
			want: "Blocking taint dedicated=system:NoSchedule. This Pod has no toleration for it.",
		},
		{
			name: "selector matches no node",
			spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "missing"}},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := taintToleranceCause(&corev1.Pod{Spec: tt.spec}, reasons, nodes); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestTaintToleranceCause_CapsSentences(t *testing.T) {
	_, reasons := parseSchedulerMessage(unnamedTaintVerdict)
	node := NodeFacts{Name: "n"}
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		node.Taints = append(node.Taints, corev1.Taint{Key: key, Effect: corev1.TaintEffectNoSchedule})
	}
	const want = "Blocking taint a:NoSchedule. This Pod has no toleration for it. Blocking taint b:NoSchedule. This Pod has no toleration for it. Blocking taint c:NoSchedule. This Pod has no toleration for it. 2 more blocking taints."
	if got := taintToleranceCause(&corev1.Pod{}, reasons, []NodeFacts{node}); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestTaintToleranceCause_IgnoresOtherReasons(t *testing.T) {
	_, reasons := parseSchedulerMessage("0/3 nodes are available: 3 Insufficient cpu, 1 node(s) had untolerated taint {node.kubernetes.io/not-ready: }.")
	if got := taintToleranceCause(&corev1.Pod{}, reasons, nil); got != "" {
		t.Errorf("got %q, want no taint answer for resources or lifecycle taints", got)
	}
}

func TestDetectSchedulingProblems_BlockingTaintCause(t *testing.T) {
	defer ResetTestState()
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule}}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml"},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: unnamedTaintVerdict,
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(node, pod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	for _, p := range DetectSchedulingProblems(GetResourceCache(), "ml") {
		if p.Name == "trainer" {
			const want = "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it."
			if p.Cause != want {
				t.Errorf("Cause = %q, want %q", p.Cause, want)
			}
			if len(p.RequiredReads) != 1 || p.RequiredReads[0].Resource != "nodes" || p.Degraded == nil || p.Degraded.Cause != "" {
				t.Errorf("RequiredReads = %+v, Degraded = %+v: a caller without node access must not see the Node's taint", p.RequiredReads, p.Degraded)
			}
			return
		}
	}
	t.Fatal("no Unschedulable detection for trainer")
}

func TestTaintToleranceCause_NumericTolerations(t *testing.T) {
	_, reasons := parseSchedulerMessage(unnamedTaintVerdict)
	nodes := []NodeFacts{{Name: "n", Taints: []corev1.Taint{{Key: "budget", Value: "5", Effect: corev1.TaintEffectNoSchedule}}}}
	tolerating := []corev1.Toleration{{Key: "budget", Operator: corev1.TolerationOpLt, Value: "10"}}
	if got := taintToleranceCause(&corev1.Pod{Spec: corev1.PodSpec{Tolerations: tolerating}}, reasons, nodes); got != "" {
		t.Errorf("Lt 10 tolerates budget=5, got %q", got)
	}
	short := []corev1.Toleration{{Key: "budget", Operator: corev1.TolerationOpLt, Value: "3"}}
	const want = `Blocking taint budget=5:NoSchedule. This Pod's toleration for budget doesn't match it (operator Lt, value "3", any effect).`
	if got := taintToleranceCause(&corev1.Pod{Spec: corev1.PodSpec{Tolerations: short}}, reasons, nodes); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestTaintToleranceCause_NamedTaintOnlyOnExcludedNode(t *testing.T) {
	_, reasons := parseSchedulerMessage("0/2 nodes are available: 1 Insufficient cpu, 1 node(s) had untolerated taint {dedicated: cpu}.")
	nodes := []NodeFacts{
		{Name: "gpu-1", Labels: map[string]string{"pool": "gpu"}},
		{Name: "cpu-1", Labels: map[string]string{"pool": "cpu"}, Taints: []corev1.Taint{{Key: "dedicated", Value: "cpu", Effect: corev1.TaintEffectNoSchedule}}},
	}
	pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "gpu"}}}
	if got := taintToleranceCause(pod, reasons, nodes); got != "" {
		t.Errorf("got %q, want no answer: the taint is only on a node the Pod doesn't target", got)
	}
}
