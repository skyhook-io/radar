package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/karpenter"
)

func leaveCordon(node string) string {
	return "Don't uncordon node " + node + " until its fault is fixed: NVSentinel cordoned it and may cordon it again while the fault lasts."
}

func TestDetectSchedulingProblems_NVSentinelCordons(t *testing.T) {
	defer ResetTestState()
	seedKarpenterNodePoolsForTest(t, testReadyGPUNodePool("gpu-ready"), testReadyEC2NodeClass("playground-al2023"))

	event := map[string]string{"quarantineHealthEvent": `[{"checkName":"GpuMemWatch"}]`, "quarantineHealthEventIsCordoned": "True"}
	with := func(k, v string) map[string]string {
		return map[string]string{"quarantineHealthEvent": event["quarantineHealthEvent"], "quarantineHealthEventIsCordoned": "True", k: v}
	}
	taint := func(key, value string) corev1.Taint {
		return corev1.Taint{Key: key, Value: value, Effect: corev1.TaintEffectNoSchedule}
	}
	node := func(group, name string, annotations map[string]string, cordoned bool, taints ...corev1.Taint) *corev1.Node {
		if cordoned {
			taints = append(taints, taint(corev1.TaintNodeUnschedulable, ""))
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"group": group}, Annotations: annotations},
			Spec:       corev1.NodeSpec{Unschedulable: cordoned, Taints: taints},
		}
	}
	faulty := func(n *corev1.Node) *corev1.Node {
		n.Status.Conditions = []corev1.NodeCondition{{Type: "GpuMemWatch", Status: corev1.ConditionTrue}}
		return n
	}
	quarantine, team, notReady := taint("nvidia.com/gpu-error", "true"), taint("team", "a"), taint(corev1.TaintNodeNotReady, "")
	pool := node("pool", "pool-1", event, true)
	pool.Labels[karpenter.NodePoolLabelKey] = "gpu-ready"
	cs := fake.NewClientset()
	for _, n := range []*corev1.Node{
		faulty(node("nvs", "nvs-1", event, true)),
		node("nvs2", "nvs2-1", event, true), node("nvs2", "nvs2-2", event, true),
		node("person", "person-1", nil, true),
		node("before", "before-1", with("quarantineHealthEventCordonPreExisting", "True"), true),
		node("dry", "dry-1", with("quarantineHealthEventDryRun", "True"), true),
		node("mixed", "mixed-1", event, true), faulty(node("mixed", "mixed-2", nil, true)),
		faulty(node("both", "both-1", event, true, quarantine)),
		faulty(node("tainted", "tainted-1", event, true)), faulty(node("tainted", "tainted-2", nil, false, quarantine)),
		faulty(node("same", "same-1", event, true, quarantine)), node("same", "same-2", nil, false, quarantine),
		node("notready", "notready-1", event, true), node("notready", "notready-2", nil, false, notReady),
		node("ordinary", "ordinary-1", event, true), node("ordinary", "ordinary-2", nil, false, team),
		node("full", "full-1", event, true), node("full", "full-2", nil, false),
		pool,
	} {
		if _, err := cs.CoreV1().Nodes().Create(t.Context(), n, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	const (
		unavailable = "Candidate nodes are unavailable (cordoned, not-ready, or reserved by a taint) — uncordon/recover a node, or tolerate the reservation taint."
		more        = " More than one constraint blocks scheduling — the message lists them all."
		early       = "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, they're cordoned, not ready, or reserved by a taint — uncordon or recover one, or tolerate the reservation taint. Otherwise, no node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node."
		cordonOne   = "0/1 nodes are available: 1 node(s) were unschedulable."
		noClaims    = " no new claims to deallocate, preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."
		cordonTwo   = "0/2 nodes are available: 2 node(s) were unschedulable."
		cpu         = "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes."
		gpuFault    = "Blocking taint nvidia.com/gpu-error=true:NoSchedule marks a node quarantined for a GPU fault. It isn't a valid target for a regular workload."
		noTeam      = "Blocking taint team=a:NoSchedule. This Pod has no toleration for it."
		tolerate    = `Add a toleration for taint "team", or remove it from the target nodes.`
	)
	cordoned := func(node string) string { return "Node " + node + " is cordoned by NVSentinel for a fault." }
	pointer := func(node string) string { return " Node " + node + " has a fault Issue with the details." }

	tests := []struct {
		name, group, verdict string
		cause, action        string
		podCause, podAction  string
	}{
		{"nvsentinel", "nvs", cordonOne,
			cordoned("nvs-1") + pointer("nvs-1"), leaveCordon("nvs-1") + " " + waitsForCapacity, "", unavailable},
		{"nvsentinel-beside-other-nodes", "nvs", "0/9 nodes are available: 3 node(s) were unschedulable, 6 node(s) didn't match Pod's node affinity/selector.",
			cordoned("nvs-1") + pointer("nvs-1"), leaveCordon("nvs-1") + " " + waitsForCapacity, "", early},
		{"nvsentinel-two-nodes", "nvs2", cordonTwo,
			"Node nvs2-1 and 1 more are cordoned by NVSentinel for a fault.",
			"Don't uncordon node nvs2-1 and 1 more until their faults are fixed: NVSentinel cordoned them and may cordon them again while the faults last. " + waitsForCapacity, "", unavailable},
		{"person", "person", cordonOne, "", unavailable, "", unavailable},
		{"cordoned-before-nvsentinel", "before", cordonOne, "", unavailable, "", unavailable},
		{"dry-run", "dry", cordonOne, "", unavailable, "", unavailable},
		{"person-beside-nvsentinel", "mixed", cordonTwo,
			cordoned("mixed-1"), "Node mixed-2 is cordoned or not ready — uncordon or recover it. " + leaveCordon("mixed-1"), "", unavailable},
		{"nvsentinel-dra-verdict", "nvs", "0/1 nodes are available: 1 node(s) were unschedulable." + noClaims,
			cordoned("nvs-1") + pointer("nvs-1"), leaveCordon("nvs-1") + " " + waitsForCapacity, "", genericUnschedulableAction},
		{"person-dra-verdict", "person", "0/1 nodes are available: 1 node(s) were unschedulable." + noClaims,
			"", genericUnschedulableAction, "", genericUnschedulableAction},
		{"person-beside-nvsentinel-dra-verdict", "mixed", "0/2 nodes are available: 2 node(s) were unschedulable." + noClaims,
			cordoned("mixed-1"), "Node mixed-2 is cordoned or not ready — uncordon or recover it. " + leaveCordon("mixed-1"), "", genericUnschedulableAction},
		{"cordon-beside-other-taints-dra-verdict", "nvs", "0/3 nodes are available: 2 node(s) had untolerated taint(s), 1 node(s) were unschedulable." + noClaims,
			cordoned("nvs-1") + pointer("nvs-1"), leaveCordon("nvs-1") + " " + waitsForCapacity, "", unknownTaint},
		{"cordon-and-quarantine-taint-on-one-node", "both", cordonOne,
			cordoned("both-1") + pointer("both-1"),
			leaveTaint("nvidia.com/gpu-error") + " " + leaveCordon("both-1") + " " + waitsForCapacity, "", unavailable},
		{"cordon-beside-quarantine-taint", "tainted", "0/2 nodes are available: 1 node(s) had untolerated taint(s), 1 node(s) were unschedulable.",
			gpuFault + pointer("tainted-2") + " " + cordoned("tainted-1") + pointer("tainted-1"),
			leaveTaint("nvidia.com/gpu-error") + " " + leaveCordon("tainted-1") + " " + waitsForCapacity,
			"", unknownTaint + more},
		{"cordon-and-quarantine-taint-beside-quarantine-taint", "same", "0/2 nodes are available: 1 node(s) had untolerated taint(s), 1 node(s) were unschedulable.",
			gpuFault + pointer("same-1") + " " + cordoned("same-1"),
			leaveTaint("nvidia.com/gpu-error") + " " + leaveCordon("same-1") + " " + waitsForCapacity,
			"", unknownTaint + more},
		{"cordon-beside-not-ready", "notready", "0/2 nodes are available: 1 node(s) had untolerated taint(s), 1 node(s) were unschedulable.",
			cordoned("notready-1"), "Node notready-2 is cordoned or not ready — uncordon or recover it. " + leaveCordon("notready-1"),
			"", unknownTaint + more},
		{"cordon-beside-not-ready-named", "notready", "0/2 nodes are available: 1 node(s) had untolerated taint {node.kubernetes.io/not-ready: }, 1 node(s) were unschedulable.",
			cordoned("notready-1"), "Node notready-2 is cordoned or not ready — uncordon or recover it. " + leaveCordon("notready-1"),
			"", unavailable},
		{"cordon-beside-ordinary-taint", "ordinary", "0/2 nodes are available: 1 node(s) had untolerated taint(s), 1 node(s) were unschedulable.",
			noTeam + " " + cordoned("ordinary-1"), tolerate + " " + leaveCordon("ordinary-1"),
			"", unknownTaint + more},
		{"cordon-beside-ordinary-taint-named", "ordinary", "0/2 nodes are available: 1 node(s) had untolerated taint {team: a}, 1 node(s) were unschedulable.",
			noTeam + " " + cordoned("ordinary-1"), tolerate + " " + leaveCordon("ordinary-1"),
			"Blocking taint team=a. This Pod has no toleration for it.", tolerate + more},
		{"cordon-beside-full-node", "full", "0/2 nodes are available: 1 Insufficient cpu, 1 node(s) were unschedulable.",
			cordoned("full-1"), cpu + " " + leaveCordon("full-1"), "", cpu + more},
		{"no-target", "absent", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) were unschedulable.",
			"", "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node." + more, "", early},
	}
	addPod := func(name, verdict string, spec corev1.PodSpec) {
		if _, err := cs.CoreV1().Pods("ml").Create(t.Context(), &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID(name)}, Spec: spec,
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: verdict,
			}}},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range tests {
		addPod(tt.name, tt.verdict, corev1.PodSpec{NodeSelector: map[string]string{"group": tt.group}})
	}
	addPod("ready-pool", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) were unschedulable.",
		corev1.PodSpec{NodeSelector: map[string]string{karpenter.NodePoolLabelKey: "gpu-ready"}, Tolerations: []corev1.Toleration{{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists}}})
	if err := InitTestResourceCache(cs); err != nil {
		t.Fatal(err)
	}
	problems := DetectSchedulingProblems(GetResourceCache(), "ml")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := detectionFor(problems, tt.name)
			denied := told(p)
			if !ok || denied == nil {
				t.Fatalf("detection = %+v, want one with a degraded form", p)
			}
			for _, c := range []struct{ what, got, want string }{
				{"cause", p.Cause, tt.cause}, {"action", p.Action, tt.action},
				{"cause without Nodes", denied.Cause, tt.podCause}, {"action without Nodes", denied.Action, tt.podAction},
			} {
				if c.got != c.want {
					t.Errorf("%s\n got  %q\n want %q", c.what, c.got, c.want)
				}
			}
			if derived := p.Message != denied.Message || tt.cause != tt.podCause || tt.action != tt.podAction; derived != requiresNodes(p.RequiredReads) {
				t.Errorf("RequiredReads = %+v, want list nodes: %v", p.RequiredReads, derived)
			}
		})
	}
	t.Run("behind a Karpenter diagnosis", func(t *testing.T) {
		p, _ := detectionFor(problems, "ready-pool")
		if p.KarpenterPoolProvisioning == nil {
			t.Fatalf("detection = %+v, want Karpenter's provisioning status", p)
		}
		d := p.Degraded
		if want := leaveCordon("pool-1") + " " + waitsForCapacity; d.Action != want || !requiresNodes(d.RequiredReads) || d.Degraded == nil || d.Degraded.Action != early {
			t.Errorf("without NodePools = %+v, want %q behind list nodes, then %q", d, want, early)
		}
	})
}

// No node matches both labels, though each is on some node.
func TestDiagnoseUnschedulable_NVSentinelCordonOffTarget(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{"a": "1", "b": "1"}}}
	held := NodeFacts{Name: "held", Labels: map[string]string{"a": "1"}, Cordoned: true, NVSentinelCordoned: true}
	const selector = "o node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node. "
	msg := "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) were unschedulable."
	_, action := diagnoseUnschedulable(pod, msg, []NodeFacts{held, {Name: "person", Labels: map[string]string{"b": "1"}, Cordoned: true}})
	if want := "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, node person is cordoned or not ready — uncordon or recover it. Otherwise, n" + selector + leaveCordon("held"); action != want {
		t.Errorf("beside a person's cordon\n got  %q\n want %q", action, want)
	}
	_, action = diagnoseUnschedulable(pod, msg, []NodeFacts{held, {Name: "ok", Labels: map[string]string{"b": "1"}}})
	if want := "N" + selector + leaveCordon("held"); action != want {
		t.Errorf("alone\n got  %q\n want %q", action, want)
	}
}
