package k8s

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

func requiresNodes(reads []issuesapi.EvidenceRead) bool {
	for _, r := range reads {
		if r.Group == "" && r.Resource == "nodes" && r.Verb == "list" {
			return true
		}
	}
	return false
}

func TestDetectSchedulingProblems_NodeFactsRequireListNodes(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	notReady := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
		"metadata": map[string]any{"name": "gpu-broken", "generation": int64(1)},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "NodeClassNotReady",
		}}},
	}}
	seedKarpenterNodePoolsForTest(t, testReadyGPUNodePool("gpu-ready"), notReady, testReadyEC2NodeClass("gpu"))

	const (
		mismatch   = "0/2 nodes are available: 2 node(s) didn't match Pod's node affinity/selector."
		mixed      = "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) were unschedulable."
		schedOnly  = "2 node(s) node affinity/selector mismatch (0/2 nodes available)"
		relax      = "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node."
		poolLabels = "2 node(s) carry karpenter.sh/nodepool: [gpu-mixed, system]"
	)
	node := func(name, pool string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{karpenter.NodePoolLabelKey: pool, "zone": "zone-of-" + pool}}}
	}
	pod := func(name, verdict string, spec corev1.PodSpec) *corev1.Pod {
		spec.Containers = []corev1.Container{{Name: "app"}}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name)},
			Spec:       spec,
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: verdict,
			}}},
		}
	}
	affinity := &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
		NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"zone-x"}}}}},
	}}}
	pool := func(name string) map[string]string { return map[string]string{karpenter.NodePoolLabelKey: name} }

	tests := []struct {
		name         string
		pod          *corev1.Pod
		karpenter    bool
		withNodes    string
		denied       string
		deniedAdvice string
	}{
		{"selector", pod("selector", mismatch, corev1.PodSpec{NodeSelector: pool("absent")}), false, poolLabels, schedOnly, relax},
		{"affinity", pod("affinity", mismatch, corev1.PodSpec{Affinity: affinity}), false, "fleet zone: [zone-of-gpu-mixed, zone-of-system]", schedOnly, relax},
		{"selector beside a cordon", pod("cordon", mixed, corev1.PodSpec{NodeSelector: pool("absent")}), false, poolLabels,
			"1 node(s) node affinity/selector mismatch, 1 node(s) cordoned/not-ready (0/2 nodes available)",
			"Some nodes were rejected before the nodeSelector/affinity check."},
		{"Karpenter provisioning", pod("provisioning", mismatch, corev1.PodSpec{NodeSelector: pool("gpu-ready"), Tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}}}), true, poolLabels, schedOnly, relax},
		{"Karpenter pinned pool", pod("pinned", mismatch, corev1.PodSpec{NodeSelector: pool("gpu-broken")}), true, poolLabels, schedOnly, relax},
	}
	cs := fake.NewClientset(node("n1", "gpu-mixed"), node("n2", "system"))
	for _, tt := range tests {
		if _, err := cs.CoreV1().Pods("ml").Create(t.Context(), tt.pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := InitTestResourceCache(cs); err != nil {
		t.Fatal(err)
	}
	problems := DetectSchedulingProblems(GetResourceCache(), "ml")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := detectionFor(problems, tt.pod.Name)
			if !ok || p.Degraded == nil {
				t.Fatalf("detection = %+v, want one with a degraded form", p)
			}
			if got := p.KarpenterPoolProvisioning != nil || p.KarpenterPinnedPool != nil; got != tt.karpenter {
				t.Fatalf("Karpenter diagnosis = %v, want %v", got, tt.karpenter)
			}
			message, reads, denied := p.Message, p.RequiredReads, p.Degraded
			if tt.karpenter {
				message, reads, denied = p.Degraded.Message, p.Degraded.RequiredReads, p.Degraded.Degraded
			}
			if !strings.Contains(message, tt.withNodes) || !requiresNodes(reads) {
				t.Errorf("with Nodes: message = %q reads = %+v, want %q behind list nodes", message, reads, tt.withNodes)
			}
			if denied == nil {
				t.Fatal("no form for a caller who can't list Nodes")
			}
			if denied.Message != tt.denied || !strings.HasPrefix(denied.Action, tt.deniedAdvice) {
				t.Errorf("without Nodes: %+v, want message %q and action %q", denied, tt.denied, tt.deniedAdvice)
			}
		})
	}
}

func TestDetectPostBindProblems_NodeMachineTypeRequiresListNodes(t *testing.T) {
	defer ResetTestState()
	now := time.Now()
	derived := redisAttachProblem(t, append(redisOnNode("n4d-standard-4"),
		attachEvent("echo", attachBackoffEcho, now.Add(-37*time.Minute), now.Add(-10*time.Second)))...)
	if !requiresNodes(derived.RequiredReads) || derived.Degraded == nil {
		t.Fatalf("machine type read from the Node must require list nodes: reads=%+v degraded=%+v", derived.RequiredReads, derived.Degraded)
	}
	if d := derived.Degraded; d.Message != derived.Message || d.Cause != "" || d.Action != "" {
		t.Errorf("degraded = %+v, want only the event's own message", d)
	}

	fromEvent := redisAttachProblem(t, append(redisOnNode("n4d-standard-4"),
		attachEvent("real", gceIncompatibleAttach, now.Add(-time.Minute), now.Add(-10*time.Second)))...)
	if fromEvent.Cause == "" || len(fromEvent.RequiredReads) != 0 {
		t.Errorf("a machine type the event names needs no Node read: cause=%q reads=%+v", fromEvent.Cause, fromEvent.RequiredReads)
	}
}
