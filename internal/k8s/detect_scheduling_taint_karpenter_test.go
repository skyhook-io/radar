package k8s

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

// Pins which diagnosis owns the cause when the blocking-taint cause and the
// pinned Karpenter NodePool diagnosis both apply to a Pod.
func TestDetectSchedulingProblems_BlockingTaintBesidePinnedNodePool(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	timeline.SetObservationStartForTest(time.Now().UTC().Add(-time.Hour))

	pool := func(name string, ready bool) *unstructured.Unstructured {
		cond := map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}
		if !ready {
			cond = map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(1), "reason": "NodeClassNotReady", "message": `EC2NodeClass "missing-nc" not found`}
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
			"metadata": map[string]any{"name": name, "generation": int64(1)},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
				"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "playground-al2023"},
				"taints":       []any{map[string]any{"key": "nvidia.com/gpu", "value": "true", "effect": "NoSchedule"}},
			}}},
			"status": map[string]any{"conditions": []any{cond}},
		}}
	}
	seedKarpenterNodePoolsForTest(t, pool("gpu-tainted", true), pool("gpu-mixed", true), pool("gpu-broken", false), testReadyEC2NodeClass("playground-al2023"))

	system := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "system-1", Labels: map[string]string{"role": "system"}},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "CriticalAddonsOnly", Value: "true", Effect: corev1.TaintEffectNoSchedule}}},
	}
	mixedLive := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-mixed-1", Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-mixed"}},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}}},
	}
	const offPool = "0/1 nodes are available: 1 node(s) had untolerated taint(s). preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling."
	const twoTainted = "0/2 nodes are available: 2 node(s) had untolerated taint(s). preemption: 0/2 nodes are available: 2 Preemption is not helpful for scheduling."
	const namedOffPool = "0/2 nodes are available: 2 node(s) had untolerated taint {CriticalAddonsOnly: true}. preemption: 0/2 nodes are available: 2 Preemption is not helpful for scheduling."
	const threeTainted = "0/3 nodes are available: 3 node(s) had untolerated taint(s). preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."
	const tooSmall = "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) had untolerated taint(s). preemption: 0/3 nodes are available: 1 No preemption victims found for incoming pod, 2 Preemption is not helpful for scheduling."
	gpuToleration := []corev1.Toleration{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
	mkPod := func(name, msg string, spec corev1.PodSpec) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name)},
			Spec:       spec,
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: msg,
			}}},
		}
	}

	tests := []struct {
		name          string
		pod           *corev1.Pod
		wantMessage   string
		wantCause     string
		wantAction    string
		wantDegCause  string
		wantPinned    bool
		wantNodesRead bool
	}{
		{
			// No NodePool targeted: the blocking-taint cause stands.
			name:          "existing tainted node, no NodePool targeted",
			pod:           mkPod("plain", offPool, corev1.PodSpec{NodeSelector: map[string]string{"role": "system"}}),
			wantCause:     "Blocking taint CriticalAddonsOnly=true:NoSchedule. This Pod has no toleration for it.",
			wantNodesRead: true,
		},
		{
			// The pinned pool has no node, so no node the Pod targets carries a
			// taint: the pinned diagnosis owns message, cause and action.
			name:        "only matching NodePool is tainted",
			pod:         mkPod("pinned-taint", twoTainted, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}}),
			wantMessage: `Pod targets Karpenter NodePool "gpu-tainted" but does not tolerate taint nvidia.com/gpu=true:NoSchedule (0/2 nodes available)`,
			wantCause:   `Karpenter NodePool "gpu-tainted" is Ready and matches the pod's declared selector/affinity, but declares permanent taint nvidia.com/gpu=true:NoSchedule that the pod does not tolerate.`,
			wantAction:  `Add a matching toleration for nvidia.com/gpu=true:NoSchedule to the pod spec (or workload template) if this workload is intended for Karpenter NodePool "gpu-tainted"; otherwise update its placement to target another pool.`,
			wantPinned:  true,
		},
		{
			// An older scheduler names the off-pool node's taint. A caller who
			// can't list NodePools gets the generic message without it, as for
			// every pinned-pool diagnosis.
			name:        "only matching NodePool is tainted, scheduler names an off-pool taint",
			pod:         mkPod("pinned-named", namedOffPool, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}}),
			wantMessage: `Pod targets Karpenter NodePool "gpu-tainted" but does not tolerate taint nvidia.com/gpu=true:NoSchedule (0/2 nodes available)`,
			wantCause:   `Karpenter NodePool "gpu-tainted" is Ready and matches the pod's declared selector/affinity, but declares permanent taint nvidia.com/gpu=true:NoSchedule that the pod does not tolerate.`,
			wantPinned:  true,
		},
		{
			// A live node of the pinned pool exists, so the pinned diagnosis
			// steps aside and the live node's taint is named.
			name:          "pool's live node tainted and pool available",
			pod:           mkPod("mixed", twoTainted, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-mixed"}}),
			wantCause:     "Blocking taint nvidia.com/gpu=true:NoSchedule. This Pod has no toleration for it.",
			wantNodesRead: true,
		},
		{
			name:        "pinned to a NotReady NodePool",
			pod:         mkPod("pinned-notready", twoTainted, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-broken"}, Tolerations: gpuToleration}),
			wantMessage: `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/2 nodes available)`,
			wantCause:   `Pod targets Karpenter NodePool "gpu-broken", which exists but is NotReady (NodeClassNotReady: EC2NodeClass "missing-nc" not found), so Karpenter cannot provision nodes for it.`,
			wantAction:  `Inspect NodePool "gpu-broken" and its referenced EC2NodeClass "playground-al2023" to resolve why the pool is NotReady; keep the pod's placement unless you intend to move it to another pool.`,
			wantPinned:  true,
		},
		{
			// A node joined after the scheduler's last attempt.
			name:        "verdict counts fewer nodes than the cluster has",
			pod:         mkPod("pinned-joined", offPool, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}}),
			wantMessage: `Pod targets Karpenter NodePool "gpu-tainted" but does not tolerate taint nvidia.com/gpu=true:NoSchedule (0/1 nodes available)`,
			wantCause:   `Karpenter NodePool "gpu-tainted" is Ready and matches the pod's declared selector/affinity, but declares permanent taint nvidia.com/gpu=true:NoSchedule that the pod does not tolerate.`,
			wantPinned:  true,
		},
		{
			// A node left after the scheduler's last attempt.
			name:        "verdict counts more nodes than the cluster has",
			pod:         mkPod("pinned-left", threeTainted, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-broken"}, Tolerations: gpuToleration}),
			wantMessage: `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/3 nodes available)`,
			wantCause:   `Pod targets Karpenter NodePool "gpu-broken", which exists but is NotReady (NodeClassNotReady: EC2NodeClass "missing-nc" not found), so Karpenter cannot provision nodes for it.`,
			wantPinned:  true,
		},
		{
			name:          "pool has a live node and the count differs",
			pod:           mkPod("mixed-joined", offPool, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-mixed"}}),
			wantCause:     "Blocking taint nvidia.com/gpu=true:NoSchedule. This Pod has no toleration for it.",
			wantNodesRead: true,
		},
		{
			name:          "another filter also rejects nodes and the count differs",
			pod:           mkPod("other-blocker", tooSmall, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}}),
			wantNodesRead: true,
		},
		{
			name:          "NodePool is healthy and tolerated and the count differs",
			pod:           mkPod("healthy-pool", offPool, corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-tainted"}, Tolerations: gpuToleration}),
			wantNodesRead: true,
		},
	}

	cs := fake.NewClientset(system, mixedLive)
	for _, tt := range tests {
		if _, err := cs.CoreV1().Pods(tt.pod.Namespace).Create(t.Context(), tt.pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := InitTestResourceCache(cs); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectSchedulingProblems(GetResourceCache(), "ml")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := detectionFor(problems, tt.pod.Name)
			if !ok {
				t.Fatal("no detection")
			}
			if (p.KarpenterPinnedPool != nil) != tt.wantPinned {
				t.Errorf("KarpenterPinnedPool = %+v, want pinned=%v", p.KarpenterPinnedPool, tt.wantPinned)
			}
			if tt.wantMessage != "" && p.Message != tt.wantMessage {
				t.Errorf("Message\n got  %q\n want %q", p.Message, tt.wantMessage)
			}
			if p.Cause != tt.wantCause {
				t.Errorf("Cause\n got  %q\n want %q", p.Cause, tt.wantCause)
			}
			if tt.wantAction != "" && p.Action != tt.wantAction {
				t.Errorf("Action\n got  %q\n want %q", p.Action, tt.wantAction)
			}
			if denied := told(p); p.Degraded == nil || denied == nil || denied.Cause != tt.wantDegCause {
				t.Errorf("denied form = %+v, want cause %q", denied, tt.wantDegCause)
			}
			nodesRead := false
			for _, r := range p.RequiredReads {
				nodesRead = nodesRead || (r.Group == "" && r.Resource == "nodes")
			}
			if tt.wantPinned && !nodesRead {
				t.Errorf("RequiredReads = %+v, want list nodes: the diagnosis checked the pool has none", p.RequiredReads)
			}
			if !tt.wantPinned && nodesRead != tt.wantNodesRead {
				t.Errorf("RequiredReads = %+v, want nodes read %v", p.RequiredReads, tt.wantNodesRead)
			}
		})
	}
}
