package k8s

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/karpenter"
)

const (
	waitsForCapacity = "Every candidate node is quarantined, so the Pod waits for healthy capacity: a repaired node or a new one."
	unknownTaint     = "Radar can't tell which taint blocks this Pod. Ask someone who can see the nodes what it's for before adding a toleration: some taints mark a faulty node."
	unnamedTaints    = "Add a toleration for the blocking taint(s), or remove them from the target nodes."
)

func leaveTaint(key string) string {
	return `Don't tolerate or remove quarantine taint "` + key + `" for a regular workload: it keeps Pods off a node that isn't fit to run them.`
}

func TestDetectSchedulingProblems_QuarantineTaints(t *testing.T) {
	defer ResetTestState()
	declared := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": karpenter.APIVersionV1, "kind": karpenter.NodePoolKind,
		"metadata": map[string]any{"name": "reserved", "generation": int64(1)},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"nodeClassRef": map[string]any{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "playground-al2023"},
			"taints":       []any{map[string]any{"key": "nvidia.com/gpu-error", "value": "true", "effect": "NoSchedule"}},
		}}},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}},
	}}
	seedKarpenterNodePoolsForTest(t, declared, testReadyGPUNodePool("gpu-ready"), testReadyEC2NodeClass("playground-al2023"))

	taint := func(key, value string) corev1.Taint {
		return corev1.Taint{Key: key, Value: value, Effect: corev1.TaintEffectNoSchedule}
	}
	applied := func(taints string) map[string]string {
		return map[string]string{"quarantineHealthEvent": `[{"checkName":"GpuMemWatch"}]`, "quarantineHealthEventAppliedTaints": taints}
	}
	node := func(name, group string, annotations map[string]string, taints ...corev1.Taint) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"group": group}, Annotations: annotations},
			Spec:       corev1.NodeSpec{Taints: taints},
		}
	}
	known, gpu, custom := taint("nvidia.com/gpu-error", "true"), taint("nvidia.com/gpu", "present"), taint("acme.io/bad-node", "true")
	const customApplied = `[{"key":"acme.io/bad-node","value":"true","effect":"NoSchedule","preExisting":false}]`
	faulty := node("known-1", "known", nil, known)
	faulty.Status.Conditions = []corev1.NodeCondition{{Type: "GpuMemWatch", Status: corev1.ConditionTrue}}
	otherFault := node("shared-2", "shared", nil, custom)
	otherFault.Status.Conditions = faulty.Status.Conditions
	dryRun := applied(`[{"key":"acme.io/dry-run","value":"true","effect":"NoSchedule","preExisting":false}]`)
	dryRun["quarantineHealthEventDryRun"] = "True"
	nodes := []*corev1.Node{
		faulty,
		node("custom-1", "custom", applied(customApplied), custom),
		node("site-1", "site", nil, custom),
		node("shared-1", "shared", applied(customApplied), custom),
		otherFault,
		node("both-1", "both", nil, known, gpu),
		node("two-1", "two", nil, known, taint("team", "a"), gpu),
		node("some-1", "some", nil, known),
		node("some-2", "some", nil, gpu),
		node("open-1", "open", nil, known),
		node("open-2", "open", nil),
		node("cpu-1", "cpu", nil),
		node("left-1", "left", applied(`[{"key":"acme.io/gone","value":"true","effect":"NoSchedule","preExisting":false}]`), gpu),
		node("ended-1", "ended", map[string]string{"quarantineHealthEventAppliedTaints": `[{"key":"acme.io/ended","value":"true","effect":"NoSchedule"}]`}, taint("acme.io/ended", "true")),
		node("dry-1", "dry", dryRun, taint("acme.io/dry-run", "true")),
		node("own-1", "own", applied(`[{"key":"acme.io/own","value":"true","effect":"NoSchedule","preExisting":true}]`), taint("acme.io/own", "true")),
		node("ordinary-1", "ordinary", nil, gpu),
		node("pool-1", "pool", nil, known),
	}
	nodes[len(nodes)-1].Labels[karpenter.NodePoolLabelKey] = "gpu-ready"

	const (
		unnamed   = "0/1 nodes are available: 1 node(s) had untolerated taint(s)."
		fault     = "Blocking taint nvidia.com/gpu-error=true:NoSchedule marks a node quarantined for a GPU fault. It isn't a valid target for a regular workload."
		faultPod  = "Blocking taint nvidia.com/gpu-error=true marks a node quarantined for a GPU fault. It isn't a valid target for a regular workload."
		tolerate  = `Add a toleration for taint "nvidia.com/gpu", or remove it from the target nodes.`
		noTol     = "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it."
		selector  = "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node."
		lifecycle = "1 node(s) had untolerated taint {node-role.kubernetes.io/control-plane: }"
	)
	mixedFleet := "0/5 nodes are available: 1 node(s) had untolerated taint {acme.io/bad-node: true}, " + lifecycle +
		", 1 node(s) had untolerated taint {nvidia.com/gpu: present}, 2 node(s) had untolerated taint {nvidia.com/gpu-error: true}."
	named := func(taint string) string {
		return "0/1 nodes are available: 1 node(s) had untolerated taint {" + taint + "}."
	}

	tests := []struct {
		name, group, verdict string
		cause, action        string
		podCause, podAction  string
	}{
		{"known key, not named", "known", unnamed,
			fault + " Node known-1 has a fault Issue with the details.", leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity,
			"", unknownTaint},
		{"known key, named", "known", named("nvidia.com/gpu-error: true"),
			fault + " Node known-1 has a fault Issue with the details.", leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity,
			faultPod, leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity},
		{"custom key, not named", "custom", unnamed,
			"Blocking taint acme.io/bad-node=true:NoSchedule marks a node NVSentinel quarantined as unhealthy. It isn't a valid target for a regular workload.",
			leaveTaint("acme.io/bad-node") + " " + waitsForCapacity,
			"", unknownTaint},
		{"custom key, named", "custom", named("acme.io/bad-node: true"),
			"Blocking taint acme.io/bad-node=true:NoSchedule marks a node NVSentinel quarantined as unhealthy. It isn't a valid target for a regular workload.",
			leaveTaint("acme.io/bad-node") + " " + waitsForCapacity,
			"Blocking taint acme.io/bad-node=true. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes.`},
		{"taint only another node records, not named", "site", unnamed,
			"Blocking taint acme.io/bad-node=true:NoSchedule. This Pod has no toleration for it.", unnamedTaints,
			"", unknownTaint},
		{"taint only another node records, named", "site", named("acme.io/bad-node: true"),
			"Blocking taint acme.io/bad-node=true:NoSchedule. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes.`,
			"Blocking taint acme.io/bad-node=true. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes.`},
		{"taint one of two targets records, not named", "shared", "0/2 nodes are available: 2 node(s) had untolerated taint(s).",
			"Blocking taint acme.io/bad-node=true:NoSchedule marks a node NVSentinel quarantined as unhealthy. It isn't a valid target for a regular workload.",
			leaveTaint("acme.io/bad-node"),
			"", unknownTaint},
		{"taint one of two targets records, named", "shared", "0/2 nodes are available: 2 node(s) had untolerated taint {acme.io/bad-node: true}.",
			"Blocking taint acme.io/bad-node=true:NoSchedule marks a node NVSentinel quarantined as unhealthy. It isn't a valid target for a regular workload.",
			leaveTaint("acme.io/bad-node"),
			"Blocking taint acme.io/bad-node=true. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes.`},
		{"recorded taint on nodes the Pod doesn't target", "absent", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint {acme.io/bad-node: true}.",
			"", selector + " " + leaveTaint("acme.io/bad-node"),
			"Blocking taint acme.io/bad-node=true. This Pod has no toleration for it.",
			`Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, add a toleration for taint "acme.io/bad-node", or remove it from the target nodes. Otherwise, ` + lowerFirst(selector)},
		{"both taints on one node", "both", unnamed,
			fault + " " + noTol, leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity + " " + tolerate,
			"", unknownTaint},
		{"quarantine beside two ordinary taints", "two", unnamed,
			fault + " " + noTol + " Blocking taint team=a:NoSchedule. This Pod has no toleration for it.",
			leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity + ` Add a toleration for the blocking taint(s) "nvidia.com/gpu", "team", or remove them from the target nodes.`,
			"", unknownTaint},
		{"some nodes quarantined, others tainted", "some", "0/2 nodes are available: 2 node(s) had untolerated taint(s).",
			fault + " " + noTol, tolerate + " " + leaveTaint("nvidia.com/gpu-error"),
			"", unknownTaint},
		{"only off-target nodes quarantined, target full", "cpu", "0/2 nodes are available: 1 Insufficient cpu, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
			"", "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes.",
			faultPod, "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes. " + leaveTaint("nvidia.com/gpu-error")},
		{"some nodes quarantined, others full", "open", "0/2 nodes are available: 1 Insufficient cpu, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
			fault, "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes. " + leaveTaint("nvidia.com/gpu-error"),
			faultPod, "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes. " + leaveTaint("nvidia.com/gpu-error")},
		{"quarantined targets beside other nodes", "known", "0/3 nodes are available: " + lifecycle + ", 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
			fault + " Node known-1 has a fault Issue with the details.", leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity,
			faultPod, "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, they're cordoned, not ready, or reserved by a taint — uncordon or recover one, or tolerate the reservation taint. Otherwise, no node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node. " + leaveTaint("nvidia.com/gpu-error")},
		{"selector and quarantine", "known", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
			fault + " Node known-1 has a fault Issue with the details.", leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity,
			faultPod, "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, the Pod waits for healthy capacity: a repaired node or a new one. Otherwise, " + lowerFirst(selector) + " " + leaveTaint("nvidia.com/gpu-error")},
		{"quarantine on nodes the Pod doesn't target", "absent", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}.",
			"", selector + " " + leaveTaint("nvidia.com/gpu-error"),
			faultPod, "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, the Pod waits for healthy capacity: a repaired node or a new one. Otherwise, " + lowerFirst(selector) + " " + leaveTaint("nvidia.com/gpu-error")},
		{"annotation without its taint", "left", unnamed, noTol, unnamedTaints, "", unknownTaint},
		{"annotation after the quarantine ended", "ended", unnamed,
			"Blocking taint acme.io/ended=true:NoSchedule. This Pod has no toleration for it.", unnamedTaints, "", unknownTaint},
		{"dry run", "dry", unnamed,
			"Blocking taint acme.io/dry-run=true:NoSchedule. This Pod has no toleration for it.", unnamedTaints, "", unknownTaint},
		{"the operator's own taint", "own", unnamed,
			"Blocking taint acme.io/own=true:NoSchedule. This Pod has no toleration for it.", unnamedTaints, "", unknownTaint},
		{"ordinary taint", "ordinary", unnamed, noTol, unnamedTaints, "", unknownTaint},
		{"ordinary taint, named", "ordinary", named("nvidia.com/gpu: present"), noTol, tolerate,
			"Blocking taint nvidia.com/gpu=present. This Pod has no toleration for it.", tolerate},
		{"ordinary taint beside quarantined nodes the Pod doesn't target", "ordinary", mixedFleet,
			noTol, tolerate,
			faultPod + " Blocking taint acme.io/bad-node=true. This Pod has no toleration for it. Blocking taint nvidia.com/gpu=present. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes. More than one constraint blocks scheduling — the message lists them all. ` + leaveTaint("nvidia.com/gpu-error")},
		{"quarantined target beside other quarantines", "custom", mixedFleet,
			"Blocking taint acme.io/bad-node=true:NoSchedule marks a node NVSentinel quarantined as unhealthy. It isn't a valid target for a regular workload.",
			leaveTaint("acme.io/bad-node") + " " + waitsForCapacity,
			faultPod + " Blocking taint acme.io/bad-node=true. This Pod has no toleration for it. Blocking taint nvidia.com/gpu=present. This Pod has no toleration for it.",
			`Add a toleration for taint "acme.io/bad-node", or remove it from the target nodes. More than one constraint blocks scheduling — the message lists them all. ` + leaveTaint("nvidia.com/gpu-error")},
		{"HyperPod names no confirmed fault", "absent", named("sagemaker.amazonaws.com/node-health-status: Unschedulable"),
			"", leaveTaint("sagemaker.amazonaws.com/node-health-status"),
			"Blocking taint sagemaker.amazonaws.com/node-health-status=Unschedulable marks a node SageMaker HyperPod holds back for a detected fault or a deep health check. It isn't a valid target for a regular workload.",
			leaveTaint("sagemaker.amazonaws.com/node-health-status") + " " + waitsForCapacity},
		{"HyperPod key with another value", "absent", named("sagemaker.amazonaws.com/node-health-status: Schedulable"),
			"", `Add a toleration for taint "sagemaker.amazonaws.com/node-health-status", or remove it from the target nodes.`,
			"Blocking taint sagemaker.amazonaws.com/node-health-status=Schedulable. This Pod has no toleration for it.",
			`Add a toleration for taint "sagemaker.amazonaws.com/node-health-status", or remove it from the target nodes.`},
	}
	cs := fake.NewClientset()
	for _, n := range nodes {
		if _, err := cs.CoreV1().Nodes().Create(t.Context(), n, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	podName := func(name string) string {
		return strings.NewReplacer(" ", "-", ",", "", "'", "").Replace(strings.ToLower(name))
	}
	addPod := func(name, verdict string, selector map[string]string, tolerations ...corev1.Toleration) {
		if _, err := cs.CoreV1().Pods("ml").Create(t.Context(), &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID(name)},
			Spec:       corev1.PodSpec{NodeSelector: selector, Tolerations: tolerations},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: verdict,
			}}},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range tests {
		addPod(podName(tt.name), tt.verdict, map[string]string{"group": tt.group})
	}
	addPod("ready-pool", "0/2 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint(s).",
		map[string]string{karpenter.NodePoolLabelKey: "gpu-ready"}, corev1.Toleration{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists})
	addPod("declared-by-pool", unnamed, map[string]string{karpenter.NodePoolLabelKey: "reserved"})
	if err := InitTestResourceCache(cs); err != nil {
		t.Fatal(err)
	}
	problems := DetectSchedulingProblems(GetResourceCache(), "ml")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := detectionFor(problems, podName(tt.name))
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
			if derived := tt.cause != tt.podCause || tt.action != tt.podAction; derived != requiresNodes(p.RequiredReads) {
				t.Errorf("RequiredReads = %+v, want list nodes: %v", p.RequiredReads, derived)
			}
		})
	}
	t.Run("a Ready NodePool can still launch a healthy node", func(t *testing.T) {
		p, _ := detectionFor(problems, "ready-pool")
		if p.KarpenterPoolProvisioning == nil || strings.Contains(p.Action, "oleration") {
			t.Fatalf("provisioning = %+v action = %q, want Karpenter's status without toleration advice", p.KarpenterPoolProvisioning, p.Action)
		}
		if want := leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity; p.Degraded.Action != want || !requiresNodes(p.Degraded.RequiredReads) {
			t.Errorf("without NodePools = %+v, want action %q behind list nodes", p.Degraded, want)
		}
	})
	t.Run("Karpenter fallbacks without Nodes", func(t *testing.T) {
		for name, want := range map[string]string{
			"ready-pool":       "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, " + unknownTaint + " Otherwise, " + lowerFirst(selector),
			"declared-by-pool": unknownTaint,
		} {
			p, _ := detectionFor(problems, name)
			if d := p.Degraded; d == nil || !requiresNodes(d.RequiredReads) || d.Degraded == nil || d.Degraded.Action != want {
				t.Errorf("%s: degraded = %+v, want action %q behind the form with Nodes", name, d, want)
			}
		}
	})
	t.Run("a NodePool that declares the taint is the operator's choice", func(t *testing.T) {
		p, _ := detectionFor(problems, "declared-by-pool")
		if p.KarpenterPinnedPool == nil || !strings.HasPrefix(p.Action, "Add a matching toleration for nvidia.com/gpu-error=true:NoSchedule") {
			t.Errorf("pinned = %+v action = %q, want today's toleration advice", p.KarpenterPinnedPool, p.Action)
		}
	})
}

func TestDiagnoseUnschedulable_UnnamedTaintWithoutNodes(t *testing.T) {
	const more = " More than one constraint blocks scheduling — the message lists them all."
	nodes := []NodeFacts{{Name: "a", Labels: map[string]string{"group": "a"}, Taints: []corev1.Taint{{Key: "team", Value: "a", Effect: corev1.TaintEffectNoSchedule}}}}
	pod := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: map[string]string{"group": "a"}}}
	unavailable := "Candidate nodes are unavailable (cordoned, not-ready, or reserved by a taint) — uncordon/recover a node, or tolerate the reservation taint."
	early := "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, "
	otherwise := " Otherwise, no node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node."
	cpu := "Candidate nodes don't have enough cpu — lower the pod's cpu request, free capacity, or add nodes."
	for _, tt := range []struct{ name, clauses, withNodes, withoutNodes string }{
		{"unnamed", "3 node(s) had untolerated taint(s)", unnamedTaints, unknownTaint},
		{"unnamed and cpu", "1 Insufficient cpu, 2 node(s) had untolerated taint(s)", unnamedTaints + more, unknownTaint + more},
		{"cpu rejects more nodes than an unnamed taint", "2 Insufficient cpu, 1 node(s) had untolerated taint(s)", cpu + more, cpu + more},
		{"unnamed and selector", "1 node(s) didn't match Pod's node affinity/selector, 2 node(s) had untolerated taint(s)",
			early + lowerFirst(unnamedTaints) + otherwise, early + unknownTaint + otherwise},
		{"unnamed, selector and cordon", "1 node(s) didn't match Pod's node affinity/selector, 1 node(s) were unschedulable, 2 node(s) had untolerated taint(s)",
			early + lowerFirst(unnamedTaints) + otherwise + more, early + unknownTaint + otherwise + more},
		{"named", "3 node(s) had untolerated taint {team: a}",
			`Add a toleration for taint "team", or remove it from the target nodes.`, `Add a toleration for taint "team", or remove it from the target nodes.`},
		{"control plane, named", "3 node(s) had untolerated taint {node-role.kubernetes.io/control-plane: }", unavailable, unavailable},
		{"not ready, named", "3 node(s) had untolerated taint {node.kubernetes.io/not-ready: }", unavailable, unavailable},
		{"cordoned", "3 node(s) were unschedulable", unavailable, unavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := "0/3 nodes are available: " + tt.clauses + "."
			if _, got := diagnoseUnschedulable(pod, msg, nodes); got != tt.withNodes {
				t.Errorf("with nodes\n got  %q\n want %q", got, tt.withNodes)
			}
			if _, got := diagnoseUnschedulable(pod, msg, nil); got != tt.withoutNodes {
				t.Errorf("without nodes\n got  %q\n want %q", got, tt.withoutNodes)
			}
		})
	}
}

func TestDiagnoseUnschedulable_ControlPlaneBesideQuarantine(t *testing.T) {
	const role = "node-role.kubernetes.io/control-plane"
	taint := func(key, value string) corev1.Taint {
		return corev1.Taint{Key: key, Value: value, Effect: corev1.TaintEffectNoSchedule}
	}
	cp := map[string]string{role: ""}
	tainted := NodeFacts{Name: "cp-1", Labels: cp, Taints: []corev1.Taint{taint(role, ""), taint("nvidia.com/gpu-error", "true")}}
	cordoned := NodeFacts{Name: "cp-1", Labels: cp, Cordoned: true, NVSentinelCordoned: true, Taints: []corev1.Taint{taint(role, "")}}
	healthy := NodeFacts{Name: "cp-2", Labels: cp, Taints: []corev1.Taint{taint(role, "")}}
	workerTainted := NodeFacts{Name: "gpu-1", Taints: []corev1.Taint{taint("nvidia.com/gpu-error", "true")}}
	workerCordoned := NodeFacts{Name: "gpu-1", Cordoned: true, NVSentinelCordoned: true}
	const (
		tolerate = `Add a toleration for taint "node-role.kubernetes.io/control-plane", or remove it from the target nodes. `
		unnamed  = "0/2 nodes are available: 2 node(s) had untolerated taint(s)."
		named    = "0/2 nodes are available: 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}, 1 node(s) had untolerated taint {node-role.kubernetes.io/control-plane: }."
		cordon   = "0/2 nodes are available: 1 node(s) had untolerated taint(s), 1 node(s) were unschedulable."
		cordonNm = "0/2 nodes are available: 1 node(s) had untolerated taint {node-role.kubernetes.io/control-plane: }, 1 node(s) were unschedulable."
	)
	for _, tt := range []struct {
		name, verdict string
		selector      map[string]string
		nodes         []NodeFacts
		want          string
	}{
		{"selected, beside a quarantine taint", unnamed, cp, []NodeFacts{tainted, healthy}, tolerate + leaveTaint("nvidia.com/gpu-error")},
		{"selected, beside a quarantine taint, named", named, cp, []NodeFacts{tainted, healthy}, tolerate + leaveTaint("nvidia.com/gpu-error")},
		{"selected, beside NVSentinel's cordon", cordon, cp, []NodeFacts{cordoned, healthy}, tolerate + leaveCordon("cp-1")},
		{"selected, beside NVSentinel's cordon, named", cordonNm, cp, []NodeFacts{cordoned, healthy}, tolerate + leaveCordon("cp-1")},
		{"selected and cordoned by a person, beside NVSentinel's cordon", "0/2 nodes are available: 2 node(s) were unschedulable.", cp,
			[]NodeFacts{cordoned, {Name: "cp-2", Labels: cp, Cordoned: true, Taints: healthy.Taints}},
			"Node cp-2 is cordoned or not ready — uncordon or recover it. " + leaveCordon("cp-1")},
		{"not asked for, beside a quarantine taint", unnamed, nil, []NodeFacts{workerTainted, healthy}, leaveTaint("nvidia.com/gpu-error") + " " + waitsForCapacity},
		{"not asked for, beside NVSentinel's cordon", cordon, nil, []NodeFacts{workerCordoned, healthy}, leaveCordon("gpu-1") + " " + waitsForCapacity},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, got := diagnoseUnschedulable(&corev1.Pod{Spec: corev1.PodSpec{NodeSelector: tt.selector}}, tt.verdict, tt.nodes); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestDiagnoseUnschedulable_NotReadyBesideQuarantineTaint(t *testing.T) {
	nodes := []NodeFacts{
		{Name: "gpu-1", Taints: []corev1.Taint{{Key: "nvidia.com/gpu-error", Value: "true", Effect: corev1.TaintEffectNoSchedule}}},
		{Name: "gpu-2", Taints: []corev1.Taint{{Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoSchedule}}},
	}
	want := "Node gpu-2 is cordoned or not ready — uncordon or recover it. " + leaveTaint("nvidia.com/gpu-error")
	for name, verdict := range map[string]string{
		"not named": "0/2 nodes are available: 2 node(s) had untolerated taint(s).",
		"named":     "0/2 nodes are available: 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}, 1 node(s) had untolerated taint {node.kubernetes.io/not-ready: }.",
	} {
		t.Run(name, func(t *testing.T) {
			if _, got := diagnoseUnschedulable(&corev1.Pod{}, verdict, nodes); got != want {
				t.Errorf("got  %q\nwant %q", got, want)
			}
		})
	}
}
