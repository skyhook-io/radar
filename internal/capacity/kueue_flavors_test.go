package capacity

import (
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func testNode(name string, labels map[string]string, taints []corev1.Taint, alloc corev1.ResourceList, unschedulable bool) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: corev1.NodeSpec{
			Unschedulable: unschedulable,
			Taints:        taints,
		},
		Status: corev1.NodeStatus{
			Allocatable: alloc,
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func testRF(name string, nodeLabels map[string]any, nodeTaints []any, tolerations []any) *unstructured.Unstructured {
	spec := map[string]any{}
	if nodeLabels != nil {
		spec["nodeLabels"] = nodeLabels
	}
	if nodeTaints != nil {
		spec["nodeTaints"] = nodeTaints
	}
	if tolerations != nil {
		spec["tolerations"] = tolerations
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "ResourceFlavor",
			"metadata":   map[string]any{"name": name, "uid": "rf-" + name},
			"spec":       spec,
		},
	}
}

func testCQ(name, cohort, stopPolicy, flavor string, resList []map[string]any) *unstructured.Unstructured {
	resources := make([]any, 0, len(resList))
	for _, r := range resList {
		resources = append(resources, r)
	}
	spec := map[string]any{
		"resourceGroups": []any{
			map[string]any{
				"flavors": []any{
					map[string]any{
						"name":      flavor,
						"resources": resources,
					},
				},
			},
		},
	}
	if cohort != "" {
		spec["cohortName"] = cohort
	}
	if stopPolicy != "" {
		spec["stopPolicy"] = stopPolicy
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "ClusterQueue",
			"metadata":   map[string]any{"name": name, "uid": "cq-" + name},
			"spec":       spec,
		},
	}
}

func completeCov() *resourceapi.Coverage {
	scope := resourceapi.Scope{Type: resourceapi.ScopeCluster}
	return &resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: scope, Read: &scope}
}

func TestBuildKueueFlavorCapacity_MatchingTaintsOverlapsAndLimits(t *testing.T) {
	now := time.Now().UTC()
	nodes := []*corev1.Node{
		// Ready H100 node with GKE GPU taint (undeclared on flavor -> kept with caveat).
		testNode("h100-1", map[string]string{"gpu": "h100"}, []corev1.Taint{
			{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule},
		}, corev1.ResourceList{
			corev1.ResourceCPU:                    resource.MustParse("64"),
			corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8"),
		}, false),
		// Cordoned H100 node with Karpenter removal taint -> counted in All matched (16), excluded from Ready (8), NOT flagged as undeclared permanent taint!
		testNode("h100-2", map[string]string{"gpu": "h100"}, []corev1.Taint{
			{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule},
		}, corev1.ResourceList{
			corev1.ResourceCPU:                    resource.MustParse("64"),
			corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8"),
		}, true),
		// Control-plane node -> excluded from default flavor (no control-plane toleration).
		testNode("cp-1", map[string]string{}, []corev1.Taint{
			{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule},
		}, corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("8"),
		}, false),
	}

	rfs := []*unstructured.Unstructured{
		testRF("default-flavor", nil, nil, nil),
		testRF("h100-flavor", map[string]any{"gpu": "h100"}, nil, nil),
	}
	cqs := []*unstructured.Unstructured{
		testCQ("ml-train", "ml-cohort", "None", "h100-flavor", []map[string]any{
			{"name": "nvidia.com/gpu", "nominalQuota": "12", "borrowingLimit": "4", "lendingLimit": "0"},
			{"name": "logical.kueue/tokens", "nominalQuota": "100"},
		}),
		testCQ("ml-hold", "ml-cohort", "Hold", "h100-flavor", []map[string]any{
			{"name": "nvidia.com/gpu", "nominalQuota": "4"},
		}),
		testCQ("broken-cq", "", "", "missing-flavor", []map[string]any{
			{"name": "nvidia.com/gpu", "nominalQuota": "2"},
		}),
	}

	got := BuildKueueFlavorCapacityOverview(KueueFlavorCapacityInput{
		GeneratedAt:             now,
		ClusterQueues:           cqs,
		ClusterQueuesCoverage:   completeCov(),
		ResourceFlavors:         rfs,
		ResourceFlavorsCoverage: completeCov(),
		Nodes:                   nodes,
		NodesCertainty:          capacityapi.CertaintyExact,
	})

	if len(got.Flavors) != 3 {
		t.Fatalf("flavors len = %d, want 3 (default-flavor, h100-flavor, missing-flavor)", len(got.Flavors))
	}

	byName := map[string]capacityapi.KueueFlavorComparison{}
	for _, f := range got.Flavors {
		byName[f.Name] = f
	}

	// 1. h100-flavor: 2 nodes (1 ready, 1 removing), ReadyAllocatable=8, Allocatable=16, Nominal=16, overlap with default-flavor.
	h100 := byName["h100-flavor"]
	if h100.Status != capacityapi.KueueFlavorObserved {
		t.Fatalf("h100 status = %q, want observed", h100.Status)
	}
	if h100.Nodes == nil || h100.Nodes.Total != 2 || h100.Nodes.Ready != 1 || h100.Nodes.Removing != 1 {
		t.Fatalf("h100 nodes = %+v, want total=2 ready=1 removing=1", h100.Nodes)
	}
	// Only h100-1 has undeclared permanent taint; h100-2's karpenter.sh/disrupted is a transient removal taint and must NOT be flagged.
	if h100.Nodes.NodesWithUndeclaredTaints != 1 || len(h100.Nodes.UndeclaredTaintKeys) != 1 || h100.Nodes.UndeclaredTaintKeys[0] != "nvidia.com/gpu" {
		t.Fatalf("undeclared taints = %+v, want 1 node with [nvidia.com/gpu] only", h100.Nodes)
	}
	if len(h100.OverlapsWith) != 1 || h100.OverlapsWith[0] != "default-flavor" {
		t.Fatalf("overlaps = %+v, want [default-flavor]", h100.OverlapsWith)
	}
	if len(h100.Resources) != 2 {
		t.Fatalf("h100 resources = %+v, want 2", h100.Resources)
	}
	gpuRes := h100.Resources[0]
	if gpuRes.Resource != "nvidia.com/gpu" || gpuRes.NominalQuotaTotal != "16" || gpuRes.AllocatableState != capacityapi.KueueAllocatableObserved || gpuRes.ReadyAllocatable != "8" || gpuRes.Allocatable != "16" {
		t.Fatalf("gpu resource = %+v, want nominal=16 ready=8 alloc=16 observed", gpuRes)
	}
	logicalRes := h100.Resources[1]
	if logicalRes.Resource != "logical.kueue/tokens" || logicalRes.AllocatableState != capacityapi.KueueAllocatableNotAdvertised || logicalRes.Allocatable != "" {
		t.Fatalf("logical resource = %+v, want not_advertised with empty allocatable", logicalRes)
	}
	// Verify borrowingLimit/lendingLimit nil vs "0" and stopPolicy "None" omitted vs "Hold" kept.
	if h100.ClusterQueues[0].StopPolicy != "Hold" || h100.ClusterQueues[1].StopPolicy != "" {
		t.Fatalf("stopPolicies = [%q, %q], want [Hold, '']", h100.ClusterQueues[0].StopPolicy, h100.ClusterQueues[1].StopPolicy)
	}
	mlTrainRes := h100.ClusterQueues[1].Resources[0]
	if mlTrainRes.BorrowingLimit == nil || *mlTrainRes.BorrowingLimit != "4" || mlTrainRes.LendingLimit == nil || *mlTrainRes.LendingLimit != "0" {
		t.Fatalf("limits = borrow:%v lend:%v, want 4 and 0", mlTrainRes.BorrowingLimit, mlTrainRes.LendingLimit)
	}
	mlHoldRes := h100.ClusterQueues[0].Resources[0]
	if mlHoldRes.BorrowingLimit != nil || mlHoldRes.LendingLimit != nil {
		t.Fatalf("unset limits must remain nil, got borrow:%v lend:%v", mlHoldRes.BorrowingLimit, mlHoldRes.LendingLimit)
	}

	// 2. default-flavor excluded cp-1.
	def := byName["default-flavor"]
	if def.Nodes == nil || def.Nodes.ControlPlaneExcluded != 1 || def.Nodes.Total != 2 {
		t.Fatalf("default-flavor nodes = %+v, want total=2 controlPlaneExcluded=1", def.Nodes)
	}

	// 3. missing-flavor retains its configured nominal quota and ClusterQueue entry with status="missing".
	missing := byName["missing-flavor"]
	if missing.Status != capacityapi.KueueFlavorMissing {
		t.Fatalf("missing-flavor status = %q, want missing", missing.Status)
	}
	if len(missing.Resources) != 1 || missing.Resources[0].NominalQuotaTotal != "2" || missing.Resources[0].AllocatableState != capacityapi.KueueAllocatableUnavailable {
		t.Fatalf("missing-flavor resources = %+v, want nominal=2 unavailable", missing.Resources)
	}
	if len(missing.ClusterQueues) != 1 || missing.ClusterQueues[0].ClusterQueue.Ref.Name != "broken-cq" {
		t.Fatalf("missing-flavor queues = %+v, want [broken-cq]", missing.ClusterQueues)
	}
}

func TestBuildKueueFlavorCapacity_EmptyLabelValueAndControlPlaneNodeTaintAndExplicitZero(t *testing.T) {
	now := time.Now().UTC()
	nodes := []*corev1.Node{
		// Worker WITHOUT the node-role.kubernetes.io/gpu label -> MUST NOT match empty-value label!
		testNode("cpu-1", map[string]string{"tier": "general"}, nil, corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("16"),
		}, false),
		// GPU node WITH explicit empty-value label and explicit nvidia.com/gpu: 0 (broken device plugin).
		testNode("gpu-broken", map[string]string{"node-role.kubernetes.io/gpu": ""}, nil, corev1.ResourceList{
			corev1.ResourceCPU:                    resource.MustParse("32"),
			corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("0"),
		}, false),
		// Control-plane node with value="true" taint.
		testNode("cp-1", map[string]string{}, []corev1.Taint{
			{Key: "node-role.kubernetes.io/control-plane", Value: "true", Effect: corev1.TaintEffectNoSchedule},
		}, corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("8"),
		}, false),
	}

	rfs := []*unstructured.Unstructured{
		testRF("gpu-role-flavor", map[string]any{"node-role.kubernetes.io/gpu": ""}, nil, nil),
		// Flavor with control-plane in spec.nodeTaints (NOT spec.tolerations) must STILL exclude cp-1!
		testRF("node-taint-flavor", nil, []any{
			map[string]any{"key": "node-role.kubernetes.io/control-plane", "value": "", "effect": "NoSchedule"},
		}, nil),
	}
	cqs := []*unstructured.Unstructured{
		testCQ("cq-gpu", "", "", "gpu-role-flavor", []map[string]any{
			{"name": "nvidia.com/gpu", "nominalQuota": "8"},
		}),
	}

	got := BuildKueueFlavorCapacityOverview(KueueFlavorCapacityInput{
		GeneratedAt:             now,
		ClusterQueues:           cqs,
		ClusterQueuesCoverage:   completeCov(),
		ResourceFlavors:         rfs,
		ResourceFlavorsCoverage: completeCov(),
		Nodes:                   nodes,
		NodesCertainty:          capacityapi.CertaintyExact,
	})

	byName := map[string]capacityapi.KueueFlavorComparison{}
	for _, f := range got.Flavors {
		byName[f.Name] = f
	}

	// Empty-valued label matches ONLY gpu-broken (not cpu-1 or cp-1).
	gpuRole := byName["gpu-role-flavor"]
	if gpuRole.Nodes == nil || gpuRole.Nodes.Total != 1 {
		t.Fatalf("empty-valued label matched %+v, want total=1 (gpu-broken only)", gpuRole.Nodes)
	}
	// Explicit 0 in status.allocatable MUST be treated as observed (0), NOT not_advertised!
	if len(gpuRole.Resources) != 1 || gpuRole.Resources[0].AllocatableState != capacityapi.KueueAllocatableObserved || gpuRole.Resources[0].Allocatable != "0" || gpuRole.Resources[0].ReadyAllocatable != "0" {
		t.Fatalf("explicit-zero GPU resource = %+v, want observed with allocatable=0", gpuRole.Resources)
	}

	// spec.nodeTaints must NOT bypass control-plane exclusion.
	ntFlavor := byName["node-taint-flavor"]
	if ntFlavor.Nodes == nil || ntFlavor.Nodes.ControlPlaneExcluded != 1 || ntFlavor.Nodes.Total != 2 {
		t.Fatalf("node-taint-flavor must still exclude cp-1, got %+v", ntFlavor.Nodes)
	}

	// Scaled-to-zero H100 flavor MUST stay not_advertised even when an unrelated GPU node exists in the cluster.
	multiPool := BuildKueueFlavorCapacityOverview(KueueFlavorCapacityInput{
		GeneratedAt:             now,
		ClusterQueues:           []*unstructured.Unstructured{testCQ("cq-h100", "", "", "h100-empty", []map[string]any{{"name": "nvidia.com/gpu", "nominalQuota": "8"}})},
		ClusterQueuesCoverage:   completeCov(),
		ResourceFlavors:         []*unstructured.Unstructured{testRF("h100-empty", map[string]any{"gpu": "h100"}, nil, nil)},
		ResourceFlavorsCoverage: completeCov(),
		Nodes: []*corev1.Node{
			testNode("a100-1", map[string]string{"gpu": "a100"}, nil, corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8")}, false),
		},
		NodesCertainty: capacityapi.CertaintyExact,
	})
	if len(multiPool.Flavors) != 1 || multiPool.Flavors[0].Resources[0].AllocatableState != capacityapi.KueueAllocatableNotAdvertised {
		t.Fatalf("scaled-to-zero H100 flavor with unrelated A100 node must stay not_advertised, got %+v", multiPool.Flavors)
	}
}

func TestBuildKueueFlavorCapacity_DeniedAndUnobservedStatesNeverFabricateZero(t *testing.T) {
	// 1. ClusterQueues error omits Flavors completely.
	errResp := BuildKueueFlavorCapacityOverview(KueueFlavorCapacityInput{
		ClusterQueuesError: &resourceapi.ReadError{Error: "forbidden"},
		NodesCertainty:     capacityapi.CertaintyExact,
	})
	if len(errResp.Flavors) != 0 {
		t.Fatalf("expected empty flavors on ClusterQueuesError, got %+v", errResp.Flavors)
	}

	// 2. ResourceFlavors error keeps configured CQ quotas with status="unreadable" and allocatableState="unavailable".
	rfErrResp := BuildKueueFlavorCapacityOverview(KueueFlavorCapacityInput{
		ClusterQueues:        []*unstructured.Unstructured{testCQ("cq-1", "", "", "h100", []map[string]any{{"name": "nvidia.com/gpu", "nominalQuota": "8"}})},
		ResourceFlavorsError: &resourceapi.ReadError{Error: "forbidden"},
		NodesCertainty:       capacityapi.CertaintyExact,
	})
	if len(rfErrResp.Flavors) != 1 || rfErrResp.Flavors[0].Status != capacityapi.KueueFlavorUnreadable || rfErrResp.Flavors[0].Nodes != nil || rfErrResp.Flavors[0].Resources[0].AllocatableState != capacityapi.KueueAllocatableUnavailable {
		t.Fatalf("unreadable ResourceFlavors = %+v", rfErrResp.Flavors)
	}
}
