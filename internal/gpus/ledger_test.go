package gpus

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func makeNode(name string, labels, annotations map[string]string, alloc map[string]string, ready bool) *corev1.Node {
	rl := corev1.ResourceList{}
	for k, v := range alloc {
		rl[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	condStatus := corev1.ConditionTrue
	if !ready {
		condStatus = corev1.ConditionFalse
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      labels,
			Annotations: annotations,
		},
		Status: corev1.NodeStatus{
			Allocatable: rl,
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: condStatus},
			},
		},
	}
}

func makePod(ns, name, nodeName string, phase corev1.PodPhase, limits map[string]string) *corev1.Pod {
	rl := corev1.ResourceList{}
	for k, v := range limits {
		rl[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Requests: rl,
						Limits:   rl,
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func makeDRASlice(name, driver, nodeName, poolName string, gen, sliceCount int64, devices []any) *unstructured.Unstructured {
	spec := map[string]any{
		"driver": driver,
		"pool": map[string]any{
			"name":               poolName,
			"generation":         gen,
			"resourceSliceCount": sliceCount,
		},
	}
	if nodeName != "" {
		spec["nodeName"] = nodeName
	}
	if devices != nil {
		spec["devices"] = devices
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": name},
			"spec":     spec,
		},
	}
}

func makeDRAClaim(ns, name string, results ...map[string]any) *unstructured.Unstructured {
	rawResults := make([]any, len(results))
	for i, r := range results {
		rawResults[i] = r
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": name, "namespace": ns},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": rawResults,
					},
				},
			},
		},
	}
}

func TestMixedMIGWorkspacePhysicalInventory(t *testing.T) {
	t.Run("mixed MIG node counts physical GPUs once across multiple profile classes", func(t *testing.T) {
		node := makeNode("mig-1", map[string]string{
			"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB",
			"nvidia.com/gpu.count":   "4",
		}, nil, map[string]string{
			"nvidia.com/mig-3g.40gb": "4",
			"nvidia.com/mig-1g.10gb": "8",
		}, true)
		model := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{node},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		})
		if len(model.Classes) != 2 {
			t.Fatalf("got %d classes, want 2", len(model.Classes))
		}
		if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyExact || *model.PhysicalInventory.Total.Value != 4 {
			t.Errorf("PhysicalInventory = %+v, want exact 4", model.PhysicalInventory)
		}
		for _, c := range model.Classes {
			if c.Unit != accelerators.UnitMIGSlice || c.Sharing != accelerators.SharingMIG {
				t.Errorf("expected MIG slice class, got %+v", c)
			}
			if c.SingleNodeName != "mig-1" {
				t.Errorf("expected SingleNodeName=mig-1 on 1-node class, got %q", c.SingleNodeName)
			}
		}
	})
}

func TestDRADiscoveryAndKueue(t *testing.T) {
	emptySlice := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "empty-slice"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "node-1",
				"devices":  []any{},
			},
		},
	}
	model := BuildWorkspace(WorkspaceInput{
		NodesState:          SourceFull,
		PodsState:           SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{emptySlice},
		ResourceSlicesState: SourceFull,
	})
	if model.Discovered {
		t.Fatalf("empty DRA ResourceSlice must NOT establish GPU discovery")
	}

	populatedSlice := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "gpu-slice-1"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "node-dra-1",
				"devices": []any{
					map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
					map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
				},
			},
		},
	}
	model = BuildWorkspace(WorkspaceInput{
		NodesState:          SourceFull,
		PodsState:           SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{populatedSlice},
		ResourceSlicesState: SourceFull,
	})
	if !model.Discovered || len(model.Classes) != 1 || model.Classes[0].Unit != accelerators.UnitDRADevice || *model.Classes[0].Allocatable.Value != 2 {
		t.Fatalf("expected populated DRA slice to establish discovery in dra_device unit, got %+v", model)
	}

	gpuClaim := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"namespace": "ml", "name": "train-claim"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{
							map[string]any{"driver": "gpu.nvidia.com"},
						},
					},
				},
			},
		},
	}
	model = BuildWorkspace(WorkspaceInput{
		NodesState:     SourceFull,
		PodsState:      SourceFull,
		ResourceClaims: []*unstructured.Unstructured{gpuClaim},
	})
	if !model.Discovered {
		t.Fatalf("allocated GPU ResourceClaim must establish discovery")
	}

	kueueGPU := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"namespace": "ml", "name": "queued-train"},
			"spec": map[string]any{
				"podSets": []any{
					map[string]any{
						"name":  "main",
						"count": int64(2),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{
										"name": "worker",
										"resources": map[string]any{
											"limits": map[string]any{"nvidia.com/gpu": "4"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	model = BuildWorkspace(WorkspaceInput{
		NodesState:     SourceFull,
		PodsState:      SourceFull,
		KueueWorkloads: []*unstructured.Unstructured{kueueGPU},
	})
	if !model.Discovered {
		t.Fatalf("Kueue Workload requesting GPUs must establish discovery")
	}
}

func TestDeniedNodesGracefulDegradation(t *testing.T) {
	pod := makePod("ml", "train-0", "gpu-node-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})
	pending := makePod("ml", "train-1", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4"})

	model := BuildWorkspace(WorkspaceInput{
		NodesState: SourceDenied,
		Pods:       []*corev1.Pod{pod, pending},
		PodsState:  SourcePartial,
	})

	if !model.Discovered {
		t.Fatalf("expected discovery from readable GPU pods even when list nodes is denied")
	}
	if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
		t.Errorf("expected unknown physical inventory when nodes denied, got %+v", model.PhysicalInventory)
	}
	if model.PhysicalInventory.ProvableNodes != nil || model.PhysicalInventory.ObservedGPUNodes != nil {
		t.Errorf("expected omitted node tallies when nodes denied, got %+v", model.PhysicalInventory)
	}
	if len(model.Classes) != 1 {
		t.Fatalf("got %d classes, want 1", len(model.Classes))
	}
	c := model.Classes[0]
	if c.Product != "Unknown (no Node access)" || c.Allocatable.Certainty != accelerators.CertaintyUnknown || c.Requested.Certainty != accelerators.CertaintyLowerBound || *c.Requested.Value != 2 {
		t.Errorf("unexpected degraded class: %+v", c)
	}
	if model.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyLowerBound || *model.Waiting.UnscheduledGPUPods.Value != 1 {
		t.Errorf("UnscheduledGPUPods = %+v, want lower_bound 1", model.Waiting.UnscheduledGPUPods)
	}
	if len(model.Devices) != 1 || model.Devices[0].NodeAccessible || model.Devices[0].NodeName != "gpu-node-1" {
		t.Errorf("expected synthetic device row for gpu-node-1, got %+v", model.Devices)
	}
}

func TestOtherAcceleratorsSeparatedAndNeverCountedAsGPUs(t *testing.T) {
	gpuNode := makeNode("a100-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-A100-80GB",
		"nvidia.com/gpu.count":   "8",
	}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
	neuronNode := makeNode("inf2-1", nil, nil, map[string]string{"aws.amazon.com/neuron": "4"}, true)

	model := BuildWorkspace(WorkspaceInput{
		Nodes:      []*corev1.Node{gpuNode, neuronNode},
		NodesState: SourceFull,
		PodsState:  SourceFull,
	})
	if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyExact || *model.PhysicalInventory.Total.Value != 8 {
		t.Errorf("Neuron devices must never be added to PhysicalInventory: %+v", model.PhysicalInventory)
	}
	if len(model.Classes) != 2 || model.Classes[0].Family != accelerators.FamilyGPU || model.Classes[1].Family != accelerators.FamilyAccelerator {
		t.Fatalf("expected GPU class first then Accelerator class: %+v", model.Classes)
	}
	if model.Classes[1].Unit != accelerators.UnitNeuronDevice {
		t.Errorf("expected neuron_device unit, got %q", model.Classes[1].Unit)
	}
}

func TestAttentionCapAndProblemsFirstDevices(t *testing.T) {
	n1 := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
	n2 := makeNode("gpu-2", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "8"}, false)
	p1 := makePod("ml", "job-1", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"})

	issues := []AttentionInput{
		{Item: AttentionItem{ID: "i1", Severity: issuesapi.SeverityWarning, Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Warning 1"}},
		{Item: AttentionItem{ID: "i2", Severity: issuesapi.SeverityCritical, Kind: "Node", Name: "gpu-2", Title: "Node NotReady"}},
		{Item: AttentionItem{ID: "i3", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-2", Title: "DiskPressure"}},
		{Item: AttentionItem{ID: "i4", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-1", Title: "Notice 1"}},
		{Item: AttentionItem{ID: "i5", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-1", Title: "Notice 2"}},
		{Item: AttentionItem{ID: "i6", Severity: issuesapi.SeverityWarning, Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Notice 3"}},
		{Item: AttentionItem{ID: "i7", Severity: issuesapi.SeverityCritical, Kind: "Node", Name: "cpu-node", Title: "Unrelated CPU node"}},
	}

	model := BuildWorkspace(WorkspaceInput{
		Nodes:      []*corev1.Node{n1, n2},
		NodesState: SourceFull,
		Pods:       []*corev1.Pod{p1},
		PodsState:  SourceFull,
		Issues:     issues,
	})

	if model.AttentionTotal != 6 {
		t.Errorf("AttentionTotal = %d, want 6 (unrelated cpu-node excluded)", model.AttentionTotal)
	}
	if len(model.Attention) != 5 {
		t.Errorf("len(Attention) = %d, want capped at 5", len(model.Attention))
	}
	if model.Attention[0].ID != "i2" {
		t.Errorf("expected critical Node issue first, got %+v", model.Attention[0])
	}
	if len(model.Devices) != 2 || model.Devices[0].NodeName != "gpu-2" {
		t.Errorf("expected problem node gpu-2 sorted first in Devices, got %+v", model.Devices)
	}
}

func TestDRAPoolGenerationsAndAllocationClaims(t *testing.T) {
	t.Run("compute-domain IMEX driver is not classified as GPU", func(t *testing.T) {
		if isGPUDRADriver("compute-domain.nvidia.com") {
			t.Fatalf("compute-domain.nvidia.com must not be classified as a GPU DRA driver")
		}
	})

	t.Run("stale DRA generation with GPU devices does not trigger HasGPUEvidence when winning generation is empty", func(t *testing.T) {
		stale := makeDRASlice("pool-gen1", "gpu.nvidia.com", "dra-node-1", "dra-node-1", 1, 1, []any{map[string]any{"name": "gpu-0"}})
		winningEmpty := makeDRASlice("pool-gen2", "gpu.nvidia.com", "dra-node-1", "dra-node-1", 2, 1, []any{})
		in := WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{stale, winningEmpty},
			ResourceSlicesState: SourceFull,
		}
		if HasGPUEvidence(in) {
			t.Fatalf("stale DRA generation must not trigger HasGPUEvidence")
		}
		if model := BuildWorkspace(in); model.Discovered {
			t.Fatalf("stale DRA generation must not set Discovered=true")
		}
	})

	t.Run("unnamed DRA pool keeps physical inventory unknown and exposes poolName without fake nodeName", func(t *testing.T) {
		poolSlice := makeDRASlice("shared-pool-0", "gpu.nvidia.com", "", "fabric-pool-a", 1, 2, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
		})
		nonGPUPeer := makeDRASlice("shared-pool-1", "gpu.nvidia.com", "", "fabric-pool-a", 1, 2, []any{
			map[string]any{"name": "fabric-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "fabric"}}}},
		})
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{poolSlice, nonGPUPeer},
			ResourceSlicesState: SourceFull,
		})
		if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
			t.Fatalf("unnamed DRA pool must not produce exact 0 physical inventory, got %+v", model.PhysicalInventory)
		}
		if len(model.Classes) != 1 || model.Classes[0].Allocatable.Certainty != accelerators.CertaintyExact {
			t.Fatalf("zero-GPU peer slice should satisfy pool resourceSliceCount=2 for exact certainty, got %+v", model.Classes)
		}
		if len(model.Devices) != 1 || model.Devices[0].NodeName != "" || model.Devices[0].PoolName != "fabric-pool-a" {
			t.Fatalf("expected empty nodeName + poolName=fabric-pool-a, got %+v", model.Devices)
		}
	})

	t.Run("DRA pool generation dedupe, incomplete pool certainty, and DRA-only physical inventory unknown", func(t *testing.T) {
		stale := makeDRASlice("slice-gen1", "gpu.nvidia.com", "dra-node-1", "dra-node-1", 1, 1, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
			map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
		})
		latest := makeDRASlice("slice-gen2-a", "gpu.nvidia.com", "dra-node-1", "dra-node-1", 2, 2, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
			map[string]any{"name": "mig-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "mig"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
		})
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{stale, latest},
			ResourceSlicesState: SourceFull,
		})
		if len(model.Classes) != 2 {
			t.Fatalf("expected 2 DRA classes (whole GPU + unquantified DRA MIG), got %+v", model.Classes)
		}
		var gpuClass, migClass *AcceleratorClass
		for i := range model.Classes {
			if model.Classes[i].Unit == accelerators.UnitDRADevice {
				gpuClass = &model.Classes[i]
			} else if model.Classes[i].Unit == accelerators.UnitMIGSlice {
				migClass = &model.Classes[i]
			}
		}
		if gpuClass == nil || migClass == nil {
			t.Fatalf("expected both DRA whole-GPU and DRA MIG classes, got %+v", model.Classes)
		}
		if gpuClass.Allocatable.Certainty != accelerators.CertaintyUnknown || gpuClass.Allocatable.Value != nil || !gpuClass.PoolIncomplete {
			t.Fatalf("incomplete-only DRA pool (1 of 2 slices observed) must exclude devices from Allocatable (unknown) and flag PoolIncomplete=true, got %+v", gpuClass)
		}
		if migClass.Allocatable.Certainty != accelerators.CertaintyUnknown || migClass.Allocatable.Value != nil || !migClass.PoolIncomplete {
			t.Errorf("DRA MIG class from incomplete pool must stay unknown allocatable with PoolIncomplete=true, got %+v", migClass)
		}
		if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
			t.Errorf("DRA-only node must report unknown physical inventory (never exact 0), got %+v", model.PhysicalInventory)
		}
		if len(model.Devices) != 2 {
			t.Fatalf("expected unique dra/ and dra-mig/ device rows, got %+v", model.Devices)
		}
		devIDs := map[string]bool{model.Devices[0].ID: true, model.Devices[1].ID: true}
		if !devIDs["dra/slice-gen2-a"] || !devIDs["dra-mig/slice-gen2-a"] {
			t.Errorf("expected unique dra/<sliceName> and dra-mig/<sliceName> device rows, got %+v", model.Devices)
		}
		for _, dev := range model.Devices {
			if dev.Allocatable.Certainty != accelerators.CertaintyUnknown || dev.Allocatable.Value != nil || !dev.PoolIncomplete {
				t.Errorf("incomplete-pool DRA DeviceRow must keep Allocatable=unknown and PoolIncomplete=true, got %+v", dev)
			}
		}

		// Adding a second complete pool for the same class must count ONLY the
		// complete pool's devices in Allocatable (as lower_bound while the other
		// pool publishes) and keep each DeviceRow's pool completeness accurate.
		completePeer := makeDRASlice("slice-node2-complete", "gpu.nvidia.com", "dra-node-2", "dra-node-2", 1, 1, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
			map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
		})
		mixedModel := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{stale, latest, completePeer},
			ResourceSlicesState: SourceFull,
		})
		var mixedGPUClass *AcceleratorClass
		for i := range mixedModel.Classes {
			if mixedModel.Classes[i].Unit == accelerators.UnitDRADevice {
				mixedGPUClass = &mixedModel.Classes[i]
			}
		}
		if mixedGPUClass == nil ||
			mixedGPUClass.Allocatable.Certainty != accelerators.CertaintyLowerBound ||
			mixedGPUClass.Allocatable.Value == nil || *mixedGPUClass.Allocatable.Value != 2 ||
			!mixedGPUClass.PoolIncomplete {
			t.Fatalf("mixed complete+incomplete DRA pools must count only complete pool (lower_bound 2) with PoolIncomplete=true, got %+v", mixedGPUClass)
		}
		for _, dev := range mixedModel.Devices {
			if dev.ID == "dra/slice-node2-complete" && (dev.PoolIncomplete || dev.Allocatable.Certainty != accelerators.CertaintyExact || dev.Allocatable.Value == nil || *dev.Allocatable.Value != 2) {
				t.Errorf("complete DRA pool DeviceRow must report exact 2 allocatable, got %+v", dev)
			}
			if dev.ID == "dra/slice-gen2-a" && (!dev.PoolIncomplete || dev.Allocatable.Certainty != accelerators.CertaintyUnknown) {
				t.Errorf("incomplete DRA pool DeviceRow must remain unknown allocatable, got %+v", dev)
			}
		}
	})
}

func TestDiscoveryBoundariesAndDeniedMultiPod(t *testing.T) {
	t.Run("terminal GPU pods and finished Kueue workloads do not establish discovery", func(t *testing.T) {
		donePod := makePod("ml", "done-job", "gpu-1", corev1.PodSucceeded, map[string]string{"nvidia.com/gpu": "1"})
		failedPod := makePod("ml", "fail-job", "gpu-1", corev1.PodFailed, map[string]string{"nvidia.com/gpu": "1"})
		finishedKueue := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kueue.x-k8s.io/v1beta2",
				"kind":       "Workload",
				"metadata":   map[string]any{"namespace": "ml", "name": "done-wl"},
				"spec": map[string]any{
					"podSets": []any{
						map[string]any{
							"name":  "main",
							"count": int64(1),
							"template": map[string]any{
								"spec": map[string]any{
									"containers": []any{
										map[string]any{
											"name":      "worker",
											"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "1"}},
										},
									},
								},
							},
						},
					},
				},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Finished", "status": "True"},
					},
				},
			},
		}
		in := WorkspaceInput{
			NodesState:     SourceFull,
			Pods:           []*corev1.Pod{donePod, failedPod},
			PodsState:      SourceFull,
			KueueWorkloads: []*unstructured.Unstructured{finishedKueue},
		}
		if HasGPUEvidence(in) {
			t.Fatalf("HasGPUEvidence must be false for terminal pods and finished Kueue workloads")
		}
		if model := BuildWorkspace(in); model.Discovered {
			t.Fatalf("BuildWorkspace.Discovered must be false for terminal pods and finished Kueue workloads")
		}
	})

	t.Run("other-accelerator-only cluster does not trigger GPU discovery", func(t *testing.T) {
		neuronNode := makeNode("inf2-1", nil, nil, map[string]string{"aws.amazon.com/neuron": "4"}, true)
		in := WorkspaceInput{
			Nodes:      []*corev1.Node{neuronNode},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		}
		if HasGPUEvidence(in) {
			t.Fatalf("Neuron-only cluster must not trigger /gpus discovery")
		}
		model := BuildWorkspace(in)
		if model.Discovered {
			t.Fatalf("expected Discovered=false, got %+v", model)
		}
	})

	t.Run("denied nodes accumulates multi-pod totals per node and keeps pending-only fallback class", func(t *testing.T) {
		p1 := makePod("ml", "train-0", "gpu-node-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})
		p2 := makePod("ml", "train-1", "gpu-node-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "3"})
		pendingOnly := makePod("ml", "queued-0", "", corev1.PodPending, map[string]string{"amd.com/gpu": "2"})

		model := BuildWorkspace(WorkspaceInput{
			NodesState: SourceDenied,
			Pods:       []*corev1.Pod{p1, p2, pendingOnly},
			PodsState:  SourcePartial,
		})
		if len(model.Devices) != 1 {
			t.Fatalf("expected 1 device row for gpu-node-1, got %+v", model.Devices)
		}
		if *model.Devices[0].Requested.Value != 5 || *model.Devices[0].Pods.Value != 2 {
			t.Errorf("expected accumulated requested=5 pods=2 on gpu-node-1, got req=%+v pods=%+v", model.Devices[0].Requested, model.Devices[0].Pods)
		}
		if len(model.Classes) != 2 {
			t.Fatalf("expected both running nvidia.com/gpu and pending-only amd.com/gpu classes, got %+v", model.Classes)
		}
		for _, c := range model.Classes {
			if c.ResourceKey == "amd.com/gpu" && c.Requested.Certainty != accelerators.CertaintyUnknown {
				t.Errorf("pending-only denied fallback class should report unknown bound requests, got %+v", c.Requested)
			}
		}
	})
}

func TestPhysicalInventoryMixedVendorsAndDRACompleteness(t *testing.T) {
	t.Run("mixed NVIDIA and AMD node produces lower-bound physical inventory rather than exact", func(t *testing.T) {
		mixed := makeNode(
			"mixed-gpu-1",
			map[string]string{"nvidia.com/gpu.count": "4", "nvidia.com/gpu.product": "NVIDIA-A100-80GB"},
			nil,
			map[string]string{"nvidia.com/gpu": "4", "amd.com/gpu": "2"},
			true,
		)
		if count, exact, provable := accelerators.NodePhysicalGPUCount(mixed); !provable || exact || count != 4 {
			t.Fatalf("NodePhysicalGPUCount must return lower-bound subtotal (4, false, true) on mixed NVIDIA+AMD node, got count=%d exact=%v provable=%v", count, exact, provable)
		}
		model := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{mixed},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		})
		if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyLowerBound {
			t.Fatalf("expected lower_bound physical inventory on mixed NVIDIA+AMD node, got %+v", model.PhysicalInventory.Total)
		}
		if model.PhysicalInventory.Total.Value == nil || *model.PhysicalInventory.Total.Value != 4 {
			t.Fatalf("expected lower bound of 4 NVIDIA GPUs, got %+v", model.PhysicalInventory.Total)
		}
	})

	t.Run("denied DRA ResourceSlices prevents claiming exact 0 physical inventory", func(t *testing.T) {
		claim := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"namespace": "ml", "name": "gpu-claim"},
				"status": map[string]any{
					"allocation": map[string]any{
						"devices": map[string]any{
							"results": []any{map[string]any{"driver": "gpu.nvidia.com"}},
						},
					},
				},
			},
		}
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlicesState: SourceDenied,
			ResourceClaims:      []*unstructured.Unstructured{claim},
		})
		if !model.Discovered {
			t.Fatalf("expected Discovered=true from GPU ResourceClaim")
		}
		if model.PhysicalInventory.Total.Certainty == accelerators.CertaintyExact {
			t.Fatalf("denied ResourceSlices must never yield exact physical total, got %+v", model.PhysicalInventory.Total)
		}
	})
}

func TestAttentionDeduplicatesCanonicalIssueIDs(t *testing.T) {
	node := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.count": "4"}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
	pods := make([]*corev1.Pod, 0, 6)
	issues := make([]AttentionInput, 0, 6)
	for i := 0; i < 5; i++ {
		name := "worker-" + string(rune('a'+i))
		pods = append(pods, makePod("ml", name, "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}))
		issues = append(issues, AttentionInput{Item: AttentionItem{
			ID:        "same-canonical-id",
			Severity:  "warning",
			Reason:    "OOMKilled",
			Title:     "Container OOMKilled",
			Kind:      "Pod",
			Namespace: "ml",
			Name:      name,
			Category:  AttentionWorkload,
		}})
	}
	issues = append(issues, AttentionInput{Item: AttentionItem{
		ID:       "node-issue-1",
		Severity: "critical",
		Reason:   "NodeNotReady",
		Title:    "Node gpu-1 is NotReady",
		Kind:     "Node",
		Name:     "gpu-1",
		Category: AttentionDevice,
	}})
	model := BuildWorkspace(WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: SourceFull,
		Pods:       pods,
		PodsState:  SourceFull,
		Issues:     issues,
	})
	if model.AttentionTotal != 2 {
		t.Fatalf("expected deduplicated AttentionTotal=2, got %d (%+v)", model.AttentionTotal, model.Attention)
	}
	if model.WorkloadAttentionCount != 1 || model.DeviceAttentionCount != 1 {
		t.Fatalf("expected workload=1 device=1 after dedup, got workload=%d device=%d", model.WorkloadAttentionCount, model.DeviceAttentionCount)
	}
	if len(model.Attention) != 2 {
		t.Fatalf("expected both unique issues in preview without duplicate slots, got %+v", model.Attention)
	}
}

func TestAllocatedDRAClaimsAndRefinementRegressions(t *testing.T) {
	t.Run("ClassID avoids slug collisions for distinct raw resource keys and units", func(t *testing.T) {
		a := accelerators.NodeAcceleratorEntry{Family: accelerators.FamilyGPU, Vendor: "lab", Product: "GPU", Sharing: accelerators.SharingUnknown, ResourceKey: "lab-east.example/gpu"}
		b := accelerators.NodeAcceleratorEntry{Family: accelerators.FamilyGPU, Vendor: "lab", Product: "GPU", Sharing: accelerators.SharingUnknown, ResourceKey: "lab--east.example/gpu"}
		if a.ClassID() == b.ClassID() {
			t.Fatalf("distinct resource keys must not produce identical ClassID: %q", a.ClassID())
		}
		share := accelerators.NodeAcceleratorEntry{Family: accelerators.FamilyGPU, Vendor: "NVIDIA", Product: "NVIDIA A100", Sharing: accelerators.SharingUnknown, ResourceKey: "nvidia.com/mig-1g.10gb", Unit: accelerators.UnitShare}
		migSlice := accelerators.NodeAcceleratorEntry{Family: accelerators.FamilyGPU, Vendor: "NVIDIA", Product: "NVIDIA A100", Sharing: accelerators.SharingUnknown, ResourceKey: "nvidia.com/mig-1g.10gb", Unit: accelerators.UnitMIGSlice}
		if share.ClassID() == migSlice.ClassID() {
			t.Fatalf("distinct units (share vs mig_slice) must not produce identical ClassID: %q", share.ClassID())
		}
	})

	t.Run("allocated direct and template DRA claims count per driver, surface in waiting and attention, while Neuron issues stay out of GPU attention", func(t *testing.T) {
		claimDirect := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"namespace": "ml", "name": "direct-claim"},
				"status": map[string]any{
					"allocation": map[string]any{
						"devices": map[string]any{
							"results": []any{map[string]any{"driver": "gpu.nvidia.com"}},
						},
					},
				},
			},
		}
		claimTemplate := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"namespace": "ml", "name": "pod-tmpl-claim-0"},
				"status": map[string]any{
					"allocation": map[string]any{
						"devices": map[string]any{
							"results": []any{map[string]any{"driver": "gpu.nvidia.com"}},
						},
					},
				},
			},
		}
		claimDrivers := GPUClaimDrivers([]*unstructured.Unstructured{claimDirect, claimTemplate})
		directName := "direct-claim"
		tmplName := "pod-tmpl-claim-0"
		draPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "dra-trainer"},
			Spec: corev1.PodSpec{
				ResourceClaims: []corev1.PodResourceClaim{{Name: "c1", ResourceClaimName: &directName}},
			},
			Status: corev1.PodStatus{
				Phase:                 corev1.PodPending,
				ResourceClaimStatuses: []corev1.PodResourceClaimStatus{{Name: "c2", ResourceClaimName: &tmplName}},
			},
		}
		if keys := PodGPUClaimKeys(draPod, claimDrivers); len(keys) != 2 || keys["ml/direct-claim"] != "gpu.nvidia.com" || keys["ml/pod-tmpl-claim-0"] != "gpu.nvidia.com" {
			t.Fatalf("expected 2 distinct GPU claims for gpu.nvidia.com, got %+v", keys)
		}

		neuronPod := makePod("ml", "neuron-pod", "inf2-1", corev1.PodRunning, map[string]string{"aws.amazon.com/neuron": "1"})
		model := BuildWorkspace(WorkspaceInput{
			NodesState:     SourceFull,
			Pods:           []*corev1.Pod{draPod, neuronPod},
			PodsState:      SourceFull,
			ResourceClaims: []*unstructured.Unstructured{claimDirect, claimTemplate},
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "dra-iss", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "DRA pending", Kind: "Pod", Namespace: "ml", Name: "dra-trainer"}},
				{Item: AttentionItem{ID: "neuron-iss", Severity: issuesapi.SeverityCritical, Reason: "OOMKilled", Title: "Neuron OOM", Kind: "Pod", Namespace: "ml", Name: "neuron-pod"}},
			},
		})
		if model.Waiting.UnscheduledGPUPods.Value == nil || *model.Waiting.UnscheduledGPUPods.Value != 1 {
			t.Fatalf("expected DRA pending pod in waiting.unscheduledGpuPods=1, got %+v", model.Waiting.UnscheduledGPUPods)
		}
		if model.WorkloadAttentionCount != 1 || len(model.Attention) != 1 || model.Attention[0].ID != "dra-iss" {
			t.Fatalf("expected only DRA GPU pod issue (excluding Neuron pod issue), got %+v", model.Attention)
		}
	})

	t.Run("hybrid extended+DRA node downgrades physicalInventory to lower_bound and faulted allocatable=0 node preserves bound Pod requests", func(t *testing.T) {
		hybridNode := makeNode("hybrid-1", map[string]string{"nvidia.com/gpu.count": "4"}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
		draSlice := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "hybrid-slice"},
				"spec": map[string]any{
					"driver":   "gpu.nvidia.com",
					"nodeName": "hybrid-1",
					"pool":     map[string]any{"name": "hybrid-1", "generation": int64(1), "resourceSliceCount": int64(1)},
					"devices":  []any{map[string]any{"name": "gpu-0"}},
				},
			},
		}
		model := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{hybridNode},
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{draSlice},
			ResourceSlicesState: SourceFull,
		})
		if model.PhysicalInventory.Total.Certainty != accelerators.CertaintyLowerBound {
			t.Fatalf("hybrid extended+DRA node must downgrade physicalInventory.total to lower_bound, got %+v", model.PhysicalInventory.Total)
		}

		faultedNode := makeNode("fault-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4"}, nil, map[string]string{"nvidia.com/gpu": "0"}, true)
		faultedNode.Status.Capacity = corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")}
		boundPod := makePod("ml", "bound-0", "fault-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})
		faultModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{faultedNode},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{boundPod},
			PodsState:  SourceFull,
		})
		if len(faultModel.Classes) != 1 || *faultModel.Classes[0].Allocatable.Value != 0 || *faultModel.Classes[0].Requested.Value != 2 {
			t.Fatalf("faulted node (capacity=4, allocatable=0) must preserve class with allocatable=0 and requested=2, got %+v", faultModel.Classes)
		}
	})

	t.Run("deleted bound node omits SingleNodeName and downgrades node certainty; incomplete ResourceClaims downgrades waiting certainty", func(t *testing.T) {
		deletedNodePod := makePod("ml", "lingering-0", "deleted-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})
		pendingPod := makePod("ml", "pending-0", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"})
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{deletedNodePod, pendingPod},
			PodsState:           SourceFull,
			ResourceClaimsState: SourceSyncing,
		})
		if len(model.Classes) != 1 {
			t.Fatalf("expected 1 fallback class for lingering bound pod, got %+v", model.Classes)
		}
		if model.Classes[0].SingleNodeName != "" {
			t.Errorf("synthesized class for deleted/missing node must omit SingleNodeName, got %q", model.Classes[0].SingleNodeName)
		}
		if model.Classes[0].Nodes.Certainty != accelerators.CertaintyLowerBound {
			t.Errorf("synthesized class for deleted/missing node must report lower_bound nodes certainty, got %+v", model.Classes[0].Nodes)
		}
		if model.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyLowerBound {
			t.Errorf("syncing ResourceClaims must downgrade waiting.unscheduledGpuPods to lower_bound, got %+v", model.Waiting.UnscheduledGPUPods)
		}
	})

	t.Run("notAllocatable, sibling pod attention folding, whole-GPU waiting count, and Kueue awaiting count", func(t *testing.T) {
		node := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "6"}, true)
		node.Status.Capacity = corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8")}

		t1 := metav1.NewTime(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
		t2 := metav1.NewTime(time.Date(2026, 12, 8, 10, 5, 0, 0, time.UTC))
		p1 := makePod("ml", "llm-a", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "2"})
		p1.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", LastTransitionTime: t2}}
		p2 := makePod("ml", "llm-b", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "2"})
		p2.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", LastTransitionTime: t1}}
		migPending := makePod("ml", "mig-p", "", corev1.PodPending, map[string]string{"nvidia.com/mig-1g.10gb": "3"})

		kueueAwaiting := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-wait", "namespace": "ml"},
			"spec": map[string]any{
				"queueName": "gpu-queue",
				"podSets": []any{map[string]any{
					"name":  "main",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{map[string]any{
								"name":      "train",
								"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "4"}},
							}},
						},
					},
				}},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{
					"type":   "QuotaReserved",
					"status": "False",
					"reason": "Pending",
				}},
			},
		}}
		kueueAdmitted := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-done", "namespace": "ml"},
			"spec": map[string]any{
				"queueName": "gpu-queue",
				"podSets": []any{map[string]any{
					"name":  "main",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{map[string]any{
								"name":      "train",
								"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "4"}},
							}},
						},
					},
				}},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved"},
					map[string]any{"type": "Admitted", "status": "True", "reason": "Admitted"},
				},
			},
		}}

		model := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{node},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{p1, p2, migPending},
			PodsState:           SourceFull,
			KueueWorkloads:      []*unstructured.Unstructured{kueueAwaiting, kueueAdmitted},
			KueueWorkloadsState: SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "shared-llm-unsched", Severity: issuesapi.SeverityCritical, Reason: "Unschedulable", Title: "Insufficient nvidia.com/gpu", Kind: "Pod", Namespace: "ml", Name: "llm-a"}, OwnerKind: "Deployment", OwnerGroup: "apps", OwnerNamespace: "ml", OwnerName: "llm-inference"},
				{Item: AttentionItem{ID: "shared-llm-unsched", Severity: issuesapi.SeverityCritical, Reason: "Unschedulable", Title: "Insufficient nvidia.com/gpu", Kind: "Pod", Namespace: "ml", Name: "llm-b"}, OwnerKind: "Deployment", OwnerGroup: "apps", OwnerNamespace: "ml", OwnerName: "llm-inference"},
			},
		})
		if len(model.Classes) != 1 || model.Classes[0].NotAllocatable != 2 {
			t.Fatalf("expected notAllocatable=2 (capacity 8 - allocatable 6), got %+v", model.Classes)
		}
		if model.Classes[0].Unallocated.Value == nil || *model.Classes[0].Unallocated.Value != 6 || model.Classes[0].Unallocated.Certainty != accelerators.CertaintyExact {
			t.Fatalf("expected exact unallocated=6, got %+v", model.Classes[0].Unallocated)
		}
		if model.AttentionTotal != 1 || len(model.Attention) != 1 {
			t.Fatalf("expected 2 sibling Pod issues with shared Radar ID to fold into 1 item, got total=%d len=%d (%+v)", model.AttentionTotal, len(model.Attention), model.Attention)
		}
		folded := model.Attention[0]
		if folded.Kind != "Deployment" || folded.Name != "llm-inference" || folded.AffectedCount != 2 ||
			len(folded.RequestedByKey) != 1 || folded.RequestedByKey[0] != (PendingResourceRequest{ResourceKey: "nvidia.com/gpu", Quantity: 4}) {
			t.Errorf("unexpected folded attention item: %+v", folded)
		}
		if folded.WaitingSince == nil || !folded.WaitingSince.Equal(t1.Time) {
			t.Errorf("expected earliest waitingSince %v, got %v", t1.Time, folded.WaitingSince)
		}
		if model.DeviceAttentionCount+model.WorkloadAttentionCount != model.AttentionTotal {
			t.Errorf("attention category counts (%d+%d) != AttentionTotal (%d)", model.DeviceAttentionCount, model.WorkloadAttentionCount, model.AttentionTotal)
		}
		if model.Waiting.UnscheduledGPUPods.Value == nil || *model.Waiting.UnscheduledGPUPods.Value != 3 {
			t.Errorf("expected 3 unscheduled GPU pods, got %+v", model.Waiting.UnscheduledGPUPods)
		}
		if len(model.Waiting.UnscheduledRequestsByKey) != 2 ||
			model.Waiting.UnscheduledRequestsByKey[0] != (PendingResourceRequest{ResourceKey: "nvidia.com/gpu", Quantity: 4}) ||
			model.Waiting.UnscheduledRequestsByKey[1] != (PendingResourceRequest{ResourceKey: "nvidia.com/mig-1g.10gb", Quantity: 3}) {
			t.Errorf("expected per-key pending requests [4 nvidia.com/gpu, 3 nvidia.com/mig-1g.10gb], got %+v", model.Waiting.UnscheduledRequestsByKey)
		}
		if model.Waiting.KueueAwaitingWorkloads == nil || model.Waiting.KueueAwaitingWorkloads.Value == nil || *model.Waiting.KueueAwaitingWorkloads.Value != 1 {
			t.Errorf("expected 1 Kueue awaiting GPU workload, got %+v", model.Waiting.KueueAwaitingWorkloads)
		}
	})

	t.Run("node-level unallocated survives over-requested faulted sibling node and claims denial marks attention lower bound", func(t *testing.T) {
		faulted := makeNode("gpu-fault", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "4"}, nil, map[string]string{"nvidia.com/gpu": "0"}, true)
		faulted.Status.Capacity = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")}
		healthy := makeNode("gpu-ok", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "4"}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
		healthy.Status.Capacity = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")}
		pFault := makePod("ml", "bound-fault", "gpu-fault", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})
		pHealthy := makePod("ml", "bound-ok", "gpu-ok", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})

		model := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{faulted, healthy},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{pFault, pHealthy},
			PodsState:           SourceFull,
			ResourceClaimsState: SourceDenied,
		})
		if len(model.Classes) != 1 {
			t.Fatalf("expected 1 merged A100 class, got %+v", model.Classes)
		}
		// Total allocatable=4, total requested=4, yet healthy node still has 2 genuinely unallocated GPUs.
		if model.Classes[0].Unallocated.Value == nil || *model.Classes[0].Unallocated.Value != 2 {
			t.Errorf("expected per-node unallocated=2 despite faulted sibling over-request, got %+v", model.Classes[0].Unallocated)
		}
		if !model.AttentionLowerBound {
			t.Errorf("denied ResourceClaims must mark AttentionLowerBound=true")
		}

		// Syncing DRA ResourceSlices must also mark AttentionLowerBound=true,
		// and promoting a mirror Pod to a cluster-scoped Node owner must clear Namespace.
		mirrorModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{healthy},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{pHealthy},
			PodsState:           SourceFull,
			ResourceSlicesState: SourceSyncing,
			Issues: []AttentionInput{
				{
					Item:           AttentionItem{ID: "mirror-1", Severity: issuesapi.SeverityWarning, Reason: "CrashLoopBackOff", Title: "Mirror pod failing", Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
					OwnerKind:      "Node",
					OwnerNamespace: "",
					OwnerName:      "gpu-ok",
				},
			},
		})
		if !mirrorModel.AttentionLowerBound {
			t.Errorf("syncing ResourceSlices must mark AttentionLowerBound=true")
		}
		if len(mirrorModel.Attention) != 1 || mirrorModel.Attention[0].Kind != "Node" || mirrorModel.Attention[0].Namespace != "" || mirrorModel.Attention[0].Name != "gpu-ok" {
			t.Errorf("promoting Pod issue to cluster-scoped Node owner must clear Namespace, got %+v", mirrorModel.Attention)
		}

		// Distinct authorized GroupKeys sharing a canonical Issue ID stay separate
		// so sibling Pods under different readable ReplicaSets never merge or
		// disclose an unreadable parent Deployment.
		splitByGroupKey := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{healthy},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{pFault, pHealthy},
			PodsState:  SourceFull,
			Issues: []AttentionInput{
				{
					Item:           AttentionItem{ID: "deploy-shared-id", Severity: issuesapi.SeverityWarning, Reason: "FailedScheduling", Title: "Pod bound-fault unscheduled", Kind: "Pod", Namespace: "ml", Name: "bound-fault"},
					GroupKey:       SubjectKey("apps", "ReplicaSet", "ml", "train-rs-a"),
					OwnerKind:      "ReplicaSet",
					OwnerGroup:     "apps",
					OwnerNamespace: "ml",
					OwnerName:      "train-rs-a",
					IssueTarget:    &AttentionTarget{Kind: "Pod", Namespace: "ml", Name: "bound-fault"},
				},
				{
					Item:           AttentionItem{ID: "deploy-shared-id", Severity: issuesapi.SeverityWarning, Reason: "FailedScheduling", Title: "Pod bound-ok unscheduled", Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
					GroupKey:       SubjectKey("apps", "ReplicaSet", "ml", "train-rs-b"),
					OwnerKind:      "ReplicaSet",
					OwnerGroup:     "apps",
					OwnerNamespace: "ml",
					OwnerName:      "train-rs-b",
					IssueTarget:    &AttentionTarget{Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
				},
			},
		})
		if len(splitByGroupKey.Attention) != 2 {
			t.Fatalf("distinct authorized GroupKeys must not fold together, got %+v", splitByGroupKey.Attention)
		}
		if splitByGroupKey.Attention[0].IssueTarget == nil || splitByGroupKey.Attention[0].IssueTarget.Kind != "Pod" {
			t.Errorf("expected IssueTarget preserved on promoted ReplicaSet row, got %+v", splitByGroupKey.Attention[0])
		}

		// A workload-level issue + 1 Pod issue sharing ID and GroupKey must count
		// only the Pod in AffectedCount (1, never 2 pods).
		workloadAndPod := BuildWorkspace(WorkspaceInput{
			Nodes:            []*corev1.Node{healthy},
			NodesState:       SourceFull,
			Pods:             []*corev1.Pod{pHealthy},
			PodsState:        SourceFull,
			WorkloadSubjects: map[string]bool{SubjectKey("apps", "Deployment", "ml", "train"): true},
			Issues: []AttentionInput{
				{
					Item:     AttentionItem{ID: "dep-1", Severity: issuesapi.SeverityWarning, Reason: "ProgressDeadlineExceeded", Title: "Deployment stalled", Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "train"},
					GroupKey: SubjectKey("apps", "Deployment", "ml", "train"),
				},
				{
					Item:           AttentionItem{ID: "dep-1", Severity: issuesapi.SeverityWarning, Reason: "ProgressDeadlineExceeded", Title: "Deployment stalled", Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
					GroupKey:       SubjectKey("apps", "Deployment", "ml", "train"),
					OwnerKind:      "Deployment",
					OwnerGroup:     "apps",
					OwnerNamespace: "ml",
					OwnerName:      "train",
				},
			},
		})
		if len(workloadAndPod.Attention) != 1 || workloadAndPod.Attention[0].AffectedCount != 1 {
			t.Errorf("Deployment + 1 Pod sharing ID must report AffectedCount=1 (Pod-only), got %+v", workloadAndPod.Attention)
		}

		// Sibling Pods sharing one canonical Radar Issue ID under the same authorized
		// owner must fold into ONE row with a deterministic, input-order-independent
		// neutral summary whenever member causes diverge (never pinning Pod 1's
		// diagnosis onto all affected Pods or flipping with input order).
		divergeA := AttentionInput{
			Item:           AttentionItem{ID: "sched-1", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "Insufficient nvidia.com/gpu", Message: "0/20 nodes: Insufficient nvidia.com/gpu", Kind: "Pod", Namespace: "ml", Name: "bound-fault"},
			GroupKey:       SubjectKey("apps", "Deployment", "ml", "train"),
			OwnerKind:      "Deployment",
			OwnerGroup:     "apps",
			OwnerNamespace: "ml",
			OwnerName:      "train",
			IssueTarget:    &AttentionTarget{Kind: "Pod", Namespace: "ml", Name: "bound-fault"},
		}
		divergeB := AttentionInput{
			Item:           AttentionItem{ID: "sched-1", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "Node affinity mismatch", Message: "0/21 nodes: didn't match node affinity", Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
			GroupKey:       SubjectKey("apps", "Deployment", "ml", "train"),
			OwnerKind:      "Deployment",
			OwnerGroup:     "apps",
			OwnerNamespace: "ml",
			OwnerName:      "train",
			IssueTarget:    &AttentionTarget{Kind: "Pod", Namespace: "ml", Name: "bound-ok"},
		}
		foldFwd := BuildWorkspace(WorkspaceInput{Nodes: []*corev1.Node{healthy}, NodesState: SourceFull, Pods: []*corev1.Pod{pFault, pHealthy}, PodsState: SourceFull, Issues: []AttentionInput{divergeA, divergeB}})
		foldRev := BuildWorkspace(WorkspaceInput{Nodes: []*corev1.Node{healthy}, NodesState: SourceFull, Pods: []*corev1.Pod{pFault, pHealthy}, PodsState: SourceFull, Issues: []AttentionInput{divergeB, divergeA}})
		if len(foldFwd.Attention) != 1 || len(foldRev.Attention) != 1 || foldFwd.Attention[0].AffectedCount != 2 {
			t.Fatalf("diverging sibling Pods sharing canonical ID must fold into 1 row with AffectedCount=2: fwd=%+v rev=%+v", foldFwd.Attention, foldRev.Attention)
		}
		if foldFwd.Attention[0].Title != foldRev.Attention[0].Title ||
			!strings.Contains(foldFwd.Attention[0].Title, "Unschedulable across 2 pods") ||
			foldFwd.Attention[0].Message != "" || foldRev.Attention[0].Message != "" {
			t.Errorf("diverging folded group must emit identical neutral summary regardless of order: fwd=%+v rev=%+v", foldFwd.Attention[0], foldRev.Attention[0])
		}
		if foldFwd.Attention[0].IssueTarget == nil || foldRev.Attention[0].IssueTarget == nil ||
			foldFwd.Attention[0].IssueTarget.Name != foldRev.Attention[0].IssueTarget.Name {
			t.Errorf("diverging folded group must pick deterministic IssueTarget regardless of order: fwd=%+v rev=%+v", foldFwd.Attention[0].IssueTarget, foldRev.Attention[0].IssueTarget)
		}

		// Unclassifiable finished Kueue Workload (e.g. non-v1beta API version with
		// Finished=True) must still return false from KueueWorkloadRequestsGPU.
		finishedLegacyKueue := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1alpha1",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-done-legacy", "namespace": "ml"},
			"spec": map[string]any{
				"podSets": []any{map[string]any{
					"name":  "worker",
					"count": int64(1),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{map[string]any{
								"name":      "worker",
								"resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "1"}},
							}},
						},
					},
				}},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Finished", "status": "True"}},
			},
		}}
		if KueueWorkloadRequestsGPU(finishedLegacyKueue) {
			t.Errorf("finished Kueue Workload must not count as active GPU demand even when classifier returns ok=false")
		}

		// Multi-class Pod (requesting two MIG profiles) issue must deterministically
		// increment AttentionCount on BOTH classes instead of picking randomly.
		migNode := makeNode("mig-multi", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-80GB"},
			map[string]string{"nvidia.com/mig-1g.10gb": "2", "nvidia.com/mig-3g.40gb": "1"},
			map[string]string{"nvidia.com/mig-1g.10gb": "2", "nvidia.com/mig-3g.40gb": "1"}, true)
		migPod := makePod("ml", "multi-mig", "mig-multi", corev1.PodRunning, map[string]string{
			"nvidia.com/mig-1g.10gb": "1",
			"nvidia.com/mig-3g.40gb": "1",
		})
		migModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{migNode},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{migPod},
			PodsState:  SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "mig-crash", Severity: issuesapi.SeverityWarning, Reason: "CrashLoopBackOff", Title: "CrashLoopBackOff", Kind: "Pod", Namespace: "ml", Name: "multi-mig"}},
			},
		})
		if len(migModel.Classes) != 2 || migModel.Classes[0].AttentionCount != 1 || migModel.Classes[1].AttentionCount != 1 {
			t.Errorf("multi-class Pod issue must increment AttentionCount on every requested class, got %+v", migModel.Classes)
		}

		// Zero-sized GPU PodSet (count: 0) in a Kueue Workload must not trigger
		// GPU discovery or awaiting count.
		zeroSizedGPUWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-zero-gpu", "namespace": "ml"},
			"spec": map[string]any{
				"queueName": "gpu-queue",
				"podSets": []any{
					map[string]any{
						"name":  "driver",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{
									"name":      "driver",
									"resources": map[string]any{"requests": map[string]any{"cpu": "2"}},
								}},
							},
						},
					},
					map[string]any{
						"name":  "gpu-worker",
						"count": int64(0),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{
									"name":      "worker",
									"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "4"}},
								}},
							},
						},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"}},
			},
		}}
		if KueueWorkloadRequestsGPU(zeroSizedGPUWL) {
			t.Errorf("Kueue Workload with count=0 GPU PodSet must not count as requesting GPUs")
		}

		// Deterministic tie-breaking for two issues on the same subject (differing Reason).
		tieInputA := []AttentionInput{
			{Item: AttentionItem{ID: "n-2", Severity: issuesapi.SeverityWarning, Reason: "MemoryPressure", Title: "MemoryPressure", Kind: "Node", Name: "gpu-ok"}},
			{Item: AttentionItem{ID: "n-1", Severity: issuesapi.SeverityWarning, Reason: "DiskPressure", Title: "DiskPressure", Kind: "Node", Name: "gpu-ok"}},
		}
		tieInputB := []AttentionInput{tieInputA[1], tieInputA[0]}
		tieA := BuildWorkspace(WorkspaceInput{Nodes: []*corev1.Node{healthy}, NodesState: SourceFull, Issues: tieInputA})
		tieB := BuildWorkspace(WorkspaceInput{Nodes: []*corev1.Node{healthy}, NodesState: SourceFull, Issues: tieInputB})
		if len(tieA.Attention) != 2 || len(tieB.Attention) != 2 ||
			tieA.Attention[0].Reason != "DiskPressure" || tieB.Attention[0].Reason != "DiskPressure" {
			t.Errorf("same-subject attention items must sort deterministically by Reason/ID regardless of input order: A=%+v B=%+v", tieA.Attention, tieB.Attention)
		}

		// Partial Pod coverage on a mixed-node class (healthy node=4 allocatable,
		// faulted node=0 allocatable + 2 visible bound requests) must keep
		// Unallocated unknown while exposing provable ExcessRequested=2 (lower_bound).
		partialMixed := BuildWorkspace(WorkspaceInput{
			Nodes: []*corev1.Node{
				makeNode("gpu-ok-4", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-80GB"}, map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true),
				makeNode("gpu-fault-0", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-80GB"}, map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "0"}, false),
			},
			NodesState: SourceFull,
			Pods: []*corev1.Pod{
				makePod("ml", "bound-fault", "gpu-fault-0", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}),
			},
			PodsState: SourcePartial,
		})
		if len(partialMixed.Classes) != 1 {
			t.Fatalf("expected 1 class, got %d", len(partialMixed.Classes))
		}
		pmCls := partialMixed.Classes[0]
		if pmCls.Unallocated.Certainty != accelerators.CertaintyUnknown {
			t.Errorf("expected Unallocated unknown under partial Pods, got %+v", pmCls.Unallocated)
		}
		if pmCls.ExcessRequested == nil || pmCls.ExcessRequested.Certainty != accelerators.CertaintyLowerBound || pmCls.ExcessRequested.Value == nil || *pmCls.ExcessRequested.Value != 2 {
			t.Errorf("expected ExcessRequested=2 (lower_bound) on partial mixed class, got %+v", pmCls.ExcessRequested)
		}

		// Missing node (pod bound to node absent from partial node list) must NOT
		// fabricate ExcessRequested against an unknown node allocatable.
		missingNode := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{healthy},
			NodesState: SourcePartial,
			Pods: []*corev1.Pod{
				makePod("ml", "bound-absent", "gpu-missing-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}),
			},
			PodsState: SourceFull,
		})
		for _, c := range missingNode.Classes {
			if c.ExcessRequested != nil {
				t.Errorf("pod on absent node must not fabricate ExcessRequested, got %+v on %s", c.ExcessRequested, c.ID)
			}
		}

		// Healthy DRA-backed extended-resource Pod (status.extendedResourceClaimStatus)
		// must NOT fabricate a 0-allocatable extended-resource class or ExcessRequested.
		draNode := makeNode("dra-gpu-node", nil, nil, nil, true)
		draBackedPod := makePod("ml", "dra-ext-pod", "dra-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})
		draBackedPod.Status.ExtendedResourceClaimStatus = &corev1.PodExtendedResourceClaimStatus{
			ResourceClaimName: "dra-ext-claim",
			RequestMappings: []corev1.ContainerExtendedResourceRequest{
				{ContainerName: "c", ResourceName: "nvidia.com/gpu", RequestName: "req-0"},
			},
		}
		draBackedModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{draNode},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{draBackedPod},
			PodsState:  SourceFull,
		})
		if !draBackedModel.Discovered {
			t.Errorf("DRA-backed extended-resource Pod must still trigger GPU discovery")
		}
		for _, c := range draBackedModel.Classes {
			if c.ResourceKey == "nvidia.com/gpu" || c.ExcessRequested != nil {
				t.Errorf("DRA-backed extended-resource Pod must not fabricate extended class or ExcessRequested, got %+v", c)
			}
		}

		// Denied Nodes with an unsuffixed MIG key must keep sharing and unit neutral
		// instead of asserting hardware-isolated SharingMIG without Node labels.
		migDeniedPod := makePod("ml", "mig-denied", "n-hidden", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.10gb": "2"})
		migDeniedModel := BuildWorkspace(WorkspaceInput{
			NodesState: SourceDenied,
			Pods:       []*corev1.Pod{migDeniedPod},
			PodsState:  SourceFull,
		})
		if len(migDeniedModel.Classes) != 1 || migDeniedModel.Classes[0].Sharing != accelerators.SharingUnknown || migDeniedModel.Classes[0].Unit != accelerators.UnitUnknown {
			t.Errorf("unsuffixed MIG class under denied Nodes must stay SharingUnknown/UnitUnknown, got %+v", migDeniedModel.Classes)
		}

		// Bound pool-scoped DRA Pod must keep its Node's NotReady finding visible
		// in Needs attention without claiming the Node physically hosts GPUs.
		poolClaimName := "pool-gpu-claim"
		poolClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": poolClaimName, "namespace": "ml"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{map[string]any{"driver": "gpu.nvidia.com", "pool": "shared-pool", "device": "gpu-0"}},
					},
				},
			},
		}}
		poolPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "pool-dra-pod", Namespace: "ml"},
			Spec: corev1.PodSpec{
				NodeName:       "pool-worker-1",
				ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &poolClaimName}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
		poolNode := makeNode("pool-worker-1", nil, nil, nil, false)
		poolModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{poolNode},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{poolPod},
			PodsState:           SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{poolClaim},
			ResourceClaimsState: SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "pool-node-notready", Severity: issuesapi.SeverityCritical, Reason: "NodeNotReady", Title: "Node NotReady", Kind: "Node", Name: "pool-worker-1"}},
			},
		})
		if len(poolModel.Attention) != 1 || poolModel.Attention[0].ID != "pool-node-notready" {
			t.Errorf("Node NotReady on node hosting bound pool-scoped DRA Pod must appear in Attention, got %+v", poolModel.Attention)
		}

		// Unallocated DRA ResourceClaim targeting a DeviceClass name (even one named
		// "gpu.nvidia.com") must NOT falsely trigger discovery or fabricate exact GPU
		// demand without DeviceClass resolution, and when /gpus is active it must
		// downgrade pending certainty and AttentionLowerBound rather than giving an all-clear.
		pendingGPUClaimName := "pending-gpu-claim"
		pendingGPUClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": pendingGPUClaimName, "namespace": "ml"},
			"spec": map[string]any{
				"devices": map[string]any{
					"requests": []any{map[string]any{
						"name":    "gpu",
						"exactly": map[string]any{"deviceClassName": "gpu.nvidia.com"},
					}},
				},
			},
		}}
		pendingDRAPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "pending-dra-pod", Namespace: "ml"},
			Spec:       corev1.PodSpec{ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &pendingGPUClaimName}}},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		}
		if HasGPUEvidence(WorkspaceInput{ResourceClaims: []*unstructured.Unstructured{pendingGPUClaim}}) {
			t.Errorf("unallocated ResourceClaim DeviceClass name alone must not trigger HasGPUEvidence")
		}

		// Unallocated DRA ResourceClaim with an unresolved custom DeviceClass on a
		// cluster with GPU DRA slices must NOT give an unqualified exact 0 pending
		// count or unqualified empty attention all-clear.
		customClaimName := "custom-class-claim"
		customClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": customClaimName, "namespace": "ml"},
			"spec": map[string]any{
				"devices": map[string]any{
					"requests": []any{map[string]any{
						"name":    "acc",
						"exactly": map[string]any{"deviceClassName": "my-custom-h100"},
					}},
				},
			},
		}}
		customPendingPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "custom-dra-pending", Namespace: "ml"},
			Spec:       corev1.PodSpec{ResourceClaims: []corev1.PodResourceClaim{{Name: "acc", ResourceClaimName: &customClaimName}}},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		}
		h100Slice := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "slice-h100"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-node-1",
				"pool":     map[string]any{"name": "gpu-node-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices":  []any{map[string]any{"name": "h100-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}}},
			},
		}}
		customModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{customPendingPod, pendingDRAPod},
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{h100Slice},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{customClaim, pendingGPUClaim},
			ResourceClaimsState: SourceFull,
		})
		if customModel.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyLowerBound || *customModel.Waiting.UnscheduledGPUPods.Value != 0 {
			t.Errorf("unresolved pending DRA claims must downgrade pending GPU pods to lower_bound 0, got %+v", customModel.Waiting.UnscheduledGPUPods)
		}
		if len(customModel.Waiting.UnscheduledRequestsByKey) != 0 {
			t.Errorf("unallocated DRA claims must not enter extended-resource UnscheduledRequestsByKey, got %+v", customModel.Waiting.UnscheduledRequestsByKey)
		}
		if !customModel.AttentionLowerBound {
			t.Errorf("unresolved pending DRA claims must set AttentionLowerBound=true")
		}

		// Exact (driver, pool, device) join: an L4 claim allocated from a pool-scoped
		// slice on a node that also has a node-local H100 slice must attribute
		// ClaimClassByKey and Pod AttentionCount to the L4 class, NEVER H100.
		l4Slice := makeDRASlice("slice-l4-pool", "gpu.nvidia.com", "", "l4-pool", 1, 1, []any{
			map[string]any{"name": "l4-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA L4"}}}},
		})
		l4ClaimName := "l4-pool-claim"
		l4Claim := makeDRAClaim("ml", l4ClaimName, map[string]any{"driver": "gpu.nvidia.com", "pool": "l4-pool", "device": "l4-0"})
		l4PodOnH100Node := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "l4-on-h100-node", Namespace: "ml"},
			Spec: corev1.PodSpec{
				NodeName:       "gpu-node-1",
				ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &l4ClaimName}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
		l4Model := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{l4PodOnH100Node},
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{h100Slice, l4Slice},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{l4Claim},
			ResourceClaimsState: SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "l4-pod-crash", Severity: issuesapi.SeverityWarning, Reason: "CrashLoopBackOff", Title: "Crash loop", Kind: "Pod", Namespace: "ml", Name: "l4-on-h100-node"}},
			},
		})
		l4CIDs := l4Model.ClaimClassesByKey["ml/"+l4ClaimName]
		if len(l4CIDs) != 1 || l4CIDs[0] == "" {
			t.Fatalf("expected ClaimClassesByKey to resolve L4 pool claim, got %v", l4CIDs)
		}
		l4CID := l4CIDs[0]
		for _, c := range l4Model.Classes {
			if strings.Contains(c.Product, "H100") && c.AttentionCount != 0 {
				t.Errorf("H100 class must not receive AttentionCount from L4 pool claim pod, got %+v", c)
			}
			if strings.Contains(c.Product, "L4") {
				if c.ID != l4CID || c.AttentionCount != 1 {
					t.Errorf("L4 class must match ClaimClassByKey and have AttentionCount=1, got %+v (claimCID=%q)", c, l4CID)
				}
			}
		}

		// Native DRA DeviceClass extended resource keys — including literal class name
		// "gpu" (deviceclass.resource.kubernetes.io/gpu) — must NOT match the legacy
		// "/gpu" suffix, must NOT trigger discovery, and must NOT enter UnscheduledRequestsByKey.
		dcPendingPod := makePod("ml", "dc-pending", "", corev1.PodPending, map[string]string{
			"deviceclass.resource.kubernetes.io/gpu": "2",
		})
		if accelerators.IsGPUCountKey("deviceclass.resource.kubernetes.io/gpu") {
			t.Errorf("deviceclass.resource.kubernetes.io/gpu must NOT match IsGPUCountKey")
		}
		if HasGPUEvidence(WorkspaceInput{Pods: []*corev1.Pod{dcPendingPod}}) {
			t.Errorf("unverified deviceclass.resource.kubernetes.io/gpu name alone must not trigger HasGPUEvidence")
		}
		if accelerators.DefaultUnitForKey("deviceclass.resource.kubernetes.io/gpu") != accelerators.UnitUnknown {
			t.Errorf("DefaultUnitForKey for deviceclass.resource.kubernetes.io/gpu must be UnitUnknown, got %q", accelerators.DefaultUnitForKey("deviceclass.resource.kubernetes.io/gpu"))
		}
		zeroSliceDC := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{dcPendingPod},
			PodsState:           SourceFull,
			ResourceSlicesState: SourceFull,
			ResourceClaimsState: SourceFull,
		})
		if zeroSliceDC.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyLowerBound || *zeroSliceDC.Waiting.UnscheduledGPUPods.Value != 0 {
			t.Errorf("pending deviceclass.resource.kubernetes.io/gpu pod must downgrade UnscheduledGPUPods to lower_bound 0, got %+v", zeroSliceDC.Waiting.UnscheduledGPUPods)
		}
		if len(zeroSliceDC.Waiting.UnscheduledRequestsByKey) != 0 {
			t.Errorf("pending deviceclass.resource.kubernetes.io/gpu pod must not enter UnscheduledRequestsByKey, got %+v", zeroSliceDC.Waiting.UnscheduledRequestsByKey)
		}
		if !zeroSliceDC.AttentionLowerBound {
			t.Errorf("pending deviceclass.resource.kubernetes.io/gpu pod with zero slices must set AttentionLowerBound=true")
		}

		// MIG-only DRA ResourceSlice (type: mig, no whole-GPU devices, no allocated
		// claims yet) must still be discovered without inflating whole-GPU counts.
		migOnlyDRASlice := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "slice-mig-only"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-mig-dra-1",
				"pool":     map[string]any{"name": "gpu-mig-dra-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{
						"name": "mig-0",
						"basic": map[string]any{
							"attributes": map[string]any{
								"type": map[string]any{"string": "mig"},
							},
						},
					},
				},
			},
		}}
		if !HasCurrentDRAGPUSlices([]*unstructured.Unstructured{migOnlyDRASlice}) {
			t.Errorf("current MIG-only DRA ResourceSlice must satisfy HasCurrentDRAGPUSlices")
		}
		if !HasGPUEvidence(WorkspaceInput{ResourceSlices: []*unstructured.Unstructured{migOnlyDRASlice}}) {
			t.Errorf("current MIG-only DRA ResourceSlice must trigger HasGPUEvidence")
		}
		migDRAModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-mig-dra-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{migOnlyDRASlice},
			ResourceSlicesState: SourceFull,
		})
		if !migDRAModel.Discovered ||
			len(migDRAModel.Classes) != 1 ||
			migDRAModel.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown ||
			migDRAModel.Classes[0].UnitLabel != "DRA MIG slices" ||
			len(migDRAModel.Devices) != 1 ||
			migDRAModel.Devices[0].NodeName != "gpu-mig-dra-1" ||
			migDRAModel.Devices[0].Allocatable.Certainty != accelerators.CertaintyUnknown ||
			migDRAModel.PhysicalInventory.ObservedGPUNodes == nil ||
			*migDRAModel.PhysicalInventory.ObservedGPUNodes != 1 ||
			migDRAModel.PhysicalInventory.Total.Certainty == accelerators.CertaintyExact {
			t.Errorf("MIG-only DRA fleet must preserve unquantified supply and Node association without fabricating whole-GPU counts, got discovered=%v classes=%+v devices=%+v phys=%+v",
				migDRAModel.Discovered, migDRAModel.Classes, migDRAModel.Devices, migDRAModel.PhysicalInventory)
		}

		// Bound Pod whose Node disappeared from the cache must produce Unknown
		// Allocatable on its DeviceRow rather than ExactCount(0).
		absentNodePod := makePod("ml", "orphan-gpu-pod", "vanished-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})
		absentModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{absentNodePod},
			PodsState:  SourceFull,
		})
		if len(absentModel.Devices) != 1 || absentModel.Devices[0].Allocatable.Certainty != accelerators.CertaintyUnknown {
			t.Errorf("absent Node DeviceRow must emit Unknown Allocatable (never exact 0), got %+v", absentModel.Devices)
		}

		// Unresolved custom DRA claim must also downgrade waiting & AttentionLowerBound
		// even BEFORE any GPU ResourceSlice exists.
		zeroSliceCustom := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{customPendingPod},
			PodsState:           SourceFull,
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{customClaim},
			ResourceClaimsState: SourceFull,
		})
		if zeroSliceCustom.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyLowerBound || !zeroSliceCustom.AttentionLowerBound {
			t.Errorf("unresolved pending DRA claim with zero slices must still downgrade waiting & AttentionLowerBound, got waiting=%+v lower=%v", zeroSliceCustom.Waiting.UnscheduledGPUPods, zeroSliceCustom.AttentionLowerBound)
		}

		// Mixed dynamic-MIG DRA pool: whole-GPU + MIG entries in the same slice AND
		// across peer slices must both classify, keep MIG unquantified, and resolve
		// allocated MIG ResourceClaims via ClaimClassByKey.
		mixedDynamicSlice := makeDRASlice("slice-dyn-mig", "gpu.nvidia.com", "gpu-dyn-1", "gpu-dyn-1", 2, 1, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA H100"}}}},
			map[string]any{"name": "mig-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "mig"}, "productName": map[string]any{"string": "NVIDIA H100"}}}},
		})
		migClaim := makeDRAClaim("ml", "dyn-mig-claim", map[string]any{"driver": "gpu.nvidia.com", "pool": "gpu-dyn-1", "device": "mig-0"})
		mixedDynModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-dyn-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{mixedDynamicSlice},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{migClaim},
			ResourceClaimsState: SourceFull,
		})
		resolvedMIGClassIDs := mixedDynModel.ClaimClassesByKey["ml/dyn-mig-claim"]
		expectedMIGClassID := ""
		for _, c := range mixedDynModel.Classes {
			if c.Unit == accelerators.UnitMIGSlice {
				expectedMIGClassID = c.ID
			}
		}
		if expectedMIGClassID == "" || len(resolvedMIGClassIDs) != 1 || resolvedMIGClassIDs[0] != expectedMIGClassID {
			t.Errorf("allocated MIG device in mixed DRA slice must resolve to DRA MIG class %q, got %v (classes=%+v)", expectedMIGClassID, resolvedMIGClassIDs, mixedDynModel.Classes)
		}

		// ParseDRASlices().NodeNames must include MIG-only DRA nodes and exclude stale generations.
		staleSlice := makeDRASlice("slice-stale", "gpu.nvidia.com", "stale-dra-node", "gpu-mig-dra-1", 0, 1, []any{map[string]any{"name": "gpu-0"}})
		nodeNames := ParseDRASlices([]*unstructured.Unstructured{staleSlice, migOnlyDRASlice}).NodeNames
		if len(nodeNames) != 1 || nodeNames[0] != "gpu-mig-dra-1" {
			t.Errorf("ParseDRASlices().NodeNames must include MIG-only winning-gen node and drop stale generation, got %v", nodeNames)
		}

		// Incomplete DRA generation with shared counters only (no devices yet) must
		// report Incomplete=true while keeping HasSlices()=false.
		incompleteCounterSlice := makeDRASlice("slice-counters-only", "gpu.nvidia.com", "gpu-rolling-1", "gpu-rolling-1", 3, 2, nil)
		if !ParseDRASlices([]*unstructured.Unstructured{incompleteCounterSlice}).Incomplete {
			t.Errorf("incomplete DRA pool (1 of 2 slices) must report Incomplete=true")
		}
		if HasCurrentDRAGPUSlices([]*unstructured.Unstructured{incompleteCounterSlice}) {
			t.Errorf("counter-only incomplete slice must not falsely report populated GPU slices")
		}

		// Scheduling-gated (e.g. Kueue pre-admission) or deleting Pod with an
		// unresolved DRA claim must NOT turn exact 0 pending GPU pods into >=0,
		// while still marking AttentionLowerBound=true.
		gatedPod := customPendingPod.DeepCopy()
		gatedPod.Name = "kueue-gated-dra-pod"
		gatedPod.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/topology"}}
		gatedModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{gatedPod},
			PodsState:           SourceFull,
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{customClaim},
			ResourceClaimsState: SourceFull,
		})
		if gatedModel.Waiting.UnscheduledGPUPods.Certainty != accelerators.CertaintyExact ||
			gatedModel.Waiting.UnscheduledGPUPods.Value == nil ||
			*gatedModel.Waiting.UnscheduledGPUPods.Value != 0 {
			t.Errorf("scheduling-gated Pod with unresolved DRA claim must keep exact 0 pending GPU pods, got %+v", gatedModel.Waiting.UnscheduledGPUPods)
		}
		if !gatedModel.AttentionLowerBound {
			t.Errorf("unbound scheduling-gated Pod with unresolved DRA claim must still set AttentionLowerBound=true")
		}

		// SkipDevices must skip DeviceRow materialization while keeping Classes intact.
		skippedDevices := BuildWorkspace(WorkspaceInput{
			Nodes:       []*corev1.Node{makeNode("gpu-node-1", nil, map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, false)},
			NodesState:  SourceFull,
			PodsState:   SourceFull,
			SkipDevices: true,
		})
		if len(skippedDevices.Classes) != 1 || len(skippedDevices.Devices) != 0 {
			t.Errorf("SkipDevices must preserve Classes and omit DeviceRows, got classes=%d devices=%d", len(skippedDevices.Classes), len(skippedDevices.Devices))
		}

		// Cordoned and NotReady nodes must NOT inflate schedulable Unallocated;
		// their unrequested GPUs surface in UnavailableUnallocated instead.
		healthyFull := makeNode("gpu-full-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
		cordonedEmpty := makeNode("gpu-cordoned-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
		cordonedEmpty.Spec.Unschedulable = true
		notReadyEmpty := makeNode("gpu-notready-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, false)
		fullPod := makePod("ml", "full-job", "gpu-full-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "8"})
		unschedModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{healthyFull, cordonedEmpty, notReadyEmpty},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{fullPod},
			PodsState:  SourceFull,
		})
		if len(unschedModel.Classes) != 1 ||
			unschedModel.Classes[0].Unallocated.Value == nil || *unschedModel.Classes[0].Unallocated.Value != 0 ||
			unschedModel.Classes[0].UnavailableUnallocated != 12 {
			t.Errorf("cordoned (8) + NotReady (4) nodes must report Unallocated=0 and UnavailableUnallocated=12, got %+v", unschedModel.Classes)
		}

		// Static DRA MIG slice (explicit profile, no sharedCounters/consumesCounters)
		// must count exact per-profile supply, while dynamic MIG with consumesCounters
		// stays unquantified. Also verify a multi-class claim resolves BOTH classes.
		staticMIGSlice := makeDRASlice("slice-static-mig", "gpu.nvidia.com", "gpu-static-mig-1", "gpu-static-mig-1", 1, 1, []any{
			map[string]any{"name": "mig-a", "basic": map[string]any{"attributes": map[string]any{
				"type": map[string]any{"string": "mig"}, "profile": map[string]any{"string": "1g.10gb"}, "productName": map[string]any{"string": "NVIDIA H100"},
			}}},
			map[string]any{"name": "mig-b", "basic": map[string]any{"attributes": map[string]any{
				"type": map[string]any{"string": "mig"}, "profile": map[string]any{"string": "1g.10gb"}, "productName": map[string]any{"string": "NVIDIA H100"},
			}}},
		})
		dynamicMIGSlice := makeDRASlice("slice-dynamic-mig", "gpu.nvidia.com", "gpu-dyn-mig-1", "gpu-dyn-mig-1", 1, 1, []any{
			map[string]any{"name": "dyn-0", "basic": map[string]any{
				"attributes":       map[string]any{"type": map[string]any{"string": "mig"}, "profile": map[string]any{"string": "3g.40gb"}, "productName": map[string]any{"string": "NVIDIA H100"}},
				"consumesCounters": []any{map[string]any{"counterSet": "gpu-0"}},
			}},
		})
		multiClassClaim := makeDRAClaim("ml", "multi-class-claim",
			map[string]any{"driver": "gpu.nvidia.com", "pool": "gpu-static-mig-1", "device": "mig-a"},
			map[string]any{"driver": "gpu.nvidia.com", "pool": "gpu-dyn-mig-1", "device": "dyn-0"},
		)
		migModesModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-static-mig-1", nil, nil, nil, true), makeNode("gpu-dyn-mig-1", nil, nil, nil, true)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{staticMIGSlice, dynamicMIGSlice},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{multiClassClaim},
			ResourceClaimsState: SourceFull,
		})
		var sawStaticExact, sawDynamicUnknown bool
		for _, c := range migModesModel.Classes {
			if c.MIGProfile == "1g.10gb" && c.Allocatable.Certainty == accelerators.CertaintyExact && c.Allocatable.Value != nil && *c.Allocatable.Value == 2 {
				sawStaticExact = true
			}
			if c.MIGProfile == "" && c.Unit == accelerators.UnitMIGSlice && c.Allocatable.Certainty == accelerators.CertaintyUnknown {
				sawDynamicUnknown = true
			}
		}
		if !sawStaticExact || !sawDynamicUnknown {
			t.Errorf("static DRA MIG must count exact 2 by profile while dynamic MIG stays unquantified, got %+v", migModesModel.Classes)
		}
		if got := migModesModel.ClaimClassesByKey["ml/multi-class-claim"]; len(got) != 2 {
			t.Errorf("multi-class DRA claim must resolve both classes, got %v", got)
		}

		// Active Kueue Workload awaiting admission with native DeviceClass key must
		// downgrade KueueAwaitingWorkloads from exact 0 to lower_bound 0.
		dcKueueWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-dc", "namespace": "ml"},
			"spec": map[string]any{
				"queueName": "gpu-queue",
				"podSets": []any{
					map[string]any{
						"name":  "main",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{
										"name":      "train",
										"resources": map[string]any{"requests": map[string]any{"deviceclass.resource.kubernetes.io/gpu": "1"}},
									},
								},
							},
						},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
				},
			},
		}}
		dcKueueModel := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			KueueWorkloads:      []*unstructured.Unstructured{dcKueueWL},
			KueueWorkloadsState: SourceFull,
		})
		if dcKueueModel.Waiting.KueueAwaitingWorkloads == nil ||
			dcKueueModel.Waiting.KueueAwaitingWorkloads.Certainty != accelerators.CertaintyLowerBound ||
			*dcKueueModel.Waiting.KueueAwaitingWorkloads.Value != 0 {
			t.Errorf("unresolved DeviceClass Kueue workload must downgrade KueueAwaitingWorkloads to lower_bound 0, got %+v", dcKueueModel.Waiting.KueueAwaitingWorkloads)
		}

		// Mixed node-local + pool-scoped DRA slices in the same class must not set SingleNodeName.
		nodeLocalH100 := makeDRASlice("slice-node-h100", "gpu.nvidia.com", "gpu-n1", "pool-n1", 1, 1, []any{
			map[string]any{"name": "g0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}},
		})
		poolScopedH100 := makeDRASlice("slice-pool-h100", "gpu.nvidia.com", "", "pool-shared", 1, 1, []any{
			map[string]any{"name": "g1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}},
		})
		mixedScopeDRA := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-n1", nil, nil, nil, true)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{nodeLocalH100, poolScopedH100},
			ResourceSlicesState: SourceFull,
		})
		if len(mixedScopeDRA.Classes) != 1 || mixedScopeDRA.Classes[0].SingleNodeName != "" {
			t.Errorf("DRA class fed by both node-local and pool-scoped slices must not set SingleNodeName, got %+v", mixedScopeDRA.Classes)
		}

		// DRA device with a blocking NoSchedule taint (e.g. NVIDIA DRA health check
		// XID fault) must be excluded from Allocatable and surfaced in NotAllocatable
		// while preserving its device name for ResourceClaim class joins.
		taintedDRASlice := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "slice-tainted-dra"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-xid-1",
				"pool":     map[string]any{"name": "gpu-xid-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}},
					map[string]any{"name": "gpu-1", "basic": map[string]any{
						"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}},
						"taints":     []any{map[string]any{"key": "gpu.nvidia.com/xid-error", "effect": "NoSchedule"}},
					}},
				},
			},
		}}
		taintedModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-xid-1", nil, nil, nil, true)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{taintedDRASlice},
			ResourceSlicesState: SourceFull,
		})
		if len(taintedModel.Classes) != 1 ||
			taintedModel.Classes[0].Allocatable.Value == nil || *taintedModel.Classes[0].Allocatable.Value != 2 ||
			taintedModel.Classes[0].TaintedCount != 1 || taintedModel.Classes[0].NotAllocatable != 0 ||
			len(taintedModel.Devices) != 1 || taintedModel.Devices[0].TaintedCount != 1 ||
			taintedModel.Devices[0].NotAllocatable != 0 || taintedModel.Devices[0].SliceName != "slice-tainted-dra" {
			t.Errorf("NoSchedule-tainted DRA device must keep total advertised count (want 2), surface taint in Class+Device TaintedCount=1 (NotAllocatable=0), and carry SliceName, got classes=%+v devices=%+v", taintedModel.Classes, taintedModel.Devices)
		}

		// Pre-admission Kueue Workload expressing demand solely through a PodSet
		// ResourceClaimTemplate must downgrade KueueAwaitingWorkloads to lower_bound 0.
		claimTplKueueWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-claim-tpl", "namespace": "ml"},
			"spec": map[string]any{
				"queueName": "gpu-queue",
				"podSets": []any{
					map[string]any{
						"name":  "main",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"resourceClaims": []any{map[string]any{"name": "gpu", "resourceClaimTemplateName": "h100-tpl"}},
							},
						},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Pending"},
				},
			},
		}}
		claimTplKueueModel := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			KueueWorkloads:      []*unstructured.Unstructured{claimTplKueueWL},
			KueueWorkloadsState: SourceFull,
		})
		if claimTplKueueModel.Waiting.KueueAwaitingWorkloads == nil ||
			claimTplKueueModel.Waiting.KueueAwaitingWorkloads.Certainty != accelerators.CertaintyLowerBound ||
			*claimTplKueueModel.Waiting.KueueAwaitingWorkloads.Value != 0 {
			t.Errorf("ResourceClaimTemplate Kueue workload must downgrade KueueAwaitingWorkloads to lower_bound 0, got %+v", claimTplKueueModel.Waiting.KueueAwaitingWorkloads)
		}

		// Node missing a Ready condition must NOT contribute to proven schedulable
		// Unallocated; its idle GPUs enter UnavailableUnallocated instead.
		noReadyCondNode := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "gpu-no-ready-cond",
				Labels: map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"},
			},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")},
				Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")},
			},
		}
		noReadyModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{noReadyCondNode},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		})
		if len(noReadyModel.Classes) != 1 ||
			noReadyModel.Classes[0].Unallocated.Value == nil || *noReadyModel.Classes[0].Unallocated.Value != 0 ||
			noReadyModel.Classes[0].UnavailableUnallocated != 4 {
			t.Errorf("node without Ready condition must report Unallocated=0 and UnavailableUnallocated=4, got %+v", noReadyModel.Classes)
		}

		// Dynamic (unquantified) DRA MIG slice with NoSchedule taint must keep
		// Allocatable unknown while preserving TaintedCount on both Class and DeviceRow.
		taintedDynamicMIGSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "dra-dyn-mig-tainted"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-dyn-mig-1",
				"pool":     map[string]any{"name": "gpu-dyn-mig-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{
						"name": "mig-dyn-0",
						"attributes": map[string]any{
							"type":        map[string]any{"string": "mig"},
							"productName": map[string]any{"string": "NVIDIA H100"},
						},
						"consumesCounters": []any{map[string]any{"counterSet": "gpu-0"}},
						"taints":           []any{map[string]any{"key": "gpu.nvidia.com/xid", "effect": "NoSchedule"}},
					},
					map[string]any{
						"name": "mig-dyn-1",
						"attributes": map[string]any{
							"type":        map[string]any{"string": "mig"},
							"productName": map[string]any{"string": "NVIDIA H100"},
						},
						"consumesCounters": []any{map[string]any{"counterSet": "gpu-0"}},
					},
				},
			},
		}}
		taintedDynMIGModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-dyn-mig-1", nil, nil, nil, true)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{taintedDynamicMIGSlice},
			ResourceSlicesState: SourceFull,
		})
		if len(taintedDynMIGModel.Classes) != 1 ||
			taintedDynMIGModel.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown ||
			taintedDynMIGModel.Classes[0].TaintedCount != 1 || taintedDynMIGModel.Classes[0].NotAllocatable != 0 ||
			len(taintedDynMIGModel.Devices) != 1 || taintedDynMIGModel.Devices[0].TaintedCount != 1 ||
			taintedDynMIGModel.Devices[0].NotAllocatable != 0 || taintedDynMIGModel.Devices[0].SliceName != "dra-dyn-mig-tainted" {
			t.Errorf("tainted dynamic DRA MIG must keep Allocatable=unknown, preserve TaintedCount=1 (NotAllocatable=0), and carry SliceName, got classes=%+v devices=%+v",
				taintedDynMIGModel.Classes, taintedDynMIGModel.Devices)
		}

		// Bound Pod referencing a deleted/absent Node must keep unsuffixed MIG
		// requests neutral (UnitUnknown + resource key), keep Allocatable=unknown,
		// and stay separate from observed Node supply.
		missingNodeMIGPod := makePod("ml", "orphan-mig", "deleted-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.5gb": "1"})
		missingNodeModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{missingNodeMIGPod},
			PodsState:  SourceFull,
		})
		if len(missingNodeModel.Classes) != 1 ||
			missingNodeModel.Classes[0].Unit != accelerators.UnitUnknown ||
			missingNodeModel.Classes[0].UnitLabel != "nvidia.com/mig-1g.5gb" ||
			missingNodeModel.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown ||
			len(missingNodeModel.Devices) != 1 ||
			missingNodeModel.Devices[0].UnitLabel != "nvidia.com/mig-1g.5gb" {
			t.Errorf("missing-node unsuffixed MIG Pod must stay neutral UnitUnknown with resource-key label and unknown allocatable, got classes=%+v devices=%+v",
				missingNodeModel.Classes, missingNodeModel.Devices)
		}

		// Folded attention promoted to a cluster-scoped owner must still count
		// in source Pod namespaces (WorkloadAttentionByNS + WorkloadAttentionKeysByNS).
		clusterOwnerPodA := makePod("ml", "ray-a", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"})
		clusterOwnerPodB := makePod("research", "ray-b", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"})
		clusterOwnerModel := BuildWorkspace(WorkspaceInput{
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{clusterOwnerPodA, clusterOwnerPodB},
			PodsState:  SourceFull,
			Issues: []AttentionInput{
				{
					Item:           AttentionItem{ID: "iss-cluster-1", Kind: "Pod", Namespace: "ml", Name: "ray-a", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "Insufficient GPUs"},
					OwnerGroup:     "example.io",
					OwnerKind:      "ClusterTrainingJob",
					OwnerNamespace: "",
					OwnerName:      "global-train",
					GroupKey:       "example.io/ClusterTrainingJob//global-train",
				},
				{
					Item:           AttentionItem{ID: "iss-cluster-1", Kind: "Pod", Namespace: "research", Name: "ray-b", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "Insufficient GPUs"},
					OwnerGroup:     "example.io",
					OwnerKind:      "ClusterTrainingJob",
					OwnerNamespace: "",
					OwnerName:      "global-train",
					GroupKey:       "example.io/ClusterTrainingJob//global-train",
				},
			},
		})
		if clusterOwnerModel.WorkloadAttentionCount != 1 ||
			len(clusterOwnerModel.WorkloadAttentionKeysByNS["ml"]) != 1 ||
			len(clusterOwnerModel.WorkloadAttentionKeysByNS["research"]) != 1 ||
			clusterOwnerModel.WorkloadAttentionKeysByNS["ml"][0] != clusterOwnerModel.WorkloadAttentionKeysByNS["research"][0] {
			t.Errorf("cluster-scoped owner promoted from namespaced Pods must count in both source namespaces with identical dedup key, got count=%d keysByNS=%+v",
				clusterOwnerModel.WorkloadAttentionCount, clusterOwnerModel.WorkloadAttentionKeysByNS)
		}

		// Per-device nodeName (spec.perDeviceNodeSelection: true) must preserve
		// explicit Node associations, match Node issues, and keep selector-only
		// devices pool-scoped with unique DeviceRow IDs.
		perDeviceSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "fabric-per-device"},
			"spec": map[string]any{
				"driver":                 "gpu.nvidia.com",
				"perDeviceNodeSelection": true,
				"pool":                   map[string]any{"name": "fabric-pool", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{
						"name":     "gpu-0",
						"nodeName": "dra-n1",
						"attributes": map[string]any{
							"type":        map[string]any{"string": "gpu"},
							"productName": map[string]any{"string": "NVIDIA H200"},
						},
					},
					map[string]any{
						"name":     "gpu-1",
						"nodeName": "dra-n2",
						"attributes": map[string]any{
							"type":        map[string]any{"string": "gpu"},
							"productName": map[string]any{"string": "NVIDIA H200"},
						},
					},
					map[string]any{
						"name":         "gpu-pool",
						"nodeSelector": map[string]any{"nodeSelectorTerms": []any{}},
						"attributes": map[string]any{
							"type":        map[string]any{"string": "gpu"},
							"productName": map[string]any{"string": "NVIDIA H200"},
						},
					},
				},
			},
		}}
		perDevModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("dra-n1", nil, nil, nil, false), makeNode("dra-n2", nil, nil, nil, true)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{perDeviceSlice},
			ResourceSlicesState: SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "iss-dra-n1", Kind: "Node", Name: "dra-n1", Severity: issuesapi.SeverityCritical, Reason: "NodeNotReady", Title: "Node NotReady"}},
			},
		})
		if len(perDevModel.Classes) != 1 || perDevModel.Classes[0].Nodes.Value == nil || *perDevModel.Classes[0].Nodes.Value != 2 ||
			perDevModel.Classes[0].Nodes.Certainty != accelerators.CertaintyLowerBound ||
			perDevModel.Classes[0].Allocatable.Value == nil || *perDevModel.Classes[0].Allocatable.Value != 3 ||
			perDevModel.DeviceAttentionCount != 1 {
			t.Errorf("perDeviceNodeSelection slice with pool-scoped device must preserve 2 explicit nodes as lower_bound, 3 advertised devices, and match Node issue on dra-n1, got classes=%+v devAttn=%d",
				perDevModel.Classes, perDevModel.DeviceAttentionCount)
		}
		if len(perDevModel.Devices) != 3 {
			t.Fatalf("expected 3 distinct DeviceRows (dra-n1, dra-n2, pool), got %+v", perDevModel.Devices)
		}
		seenDevIDs := map[string]bool{}
		for _, d := range perDevModel.Devices {
			if seenDevIDs[d.ID] {
				t.Errorf("duplicate per-device DRA DeviceRow ID %q", d.ID)
			}
			seenDevIDs[d.ID] = true
		}

		// Extended-resource Ready node that lost allocatable capacity (capacity=8,
		// allocatable=0 -> NotAllocatable=8) must rank ahead of a healthy Ready node.
		healthyNode := makeNode("gpu-a-healthy", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"},
			nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		healthyNode.Status.Capacity = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")}
		lostCapNode := makeNode("gpu-z-lost", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"},
			nil, map[string]string{"nvidia.com/gpu": "0"}, true)
		lostCapNode.Status.Capacity = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")}
		lostCapModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{healthyNode, lostCapNode},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		})
		if len(lostCapModel.Devices) != 2 || lostCapModel.Devices[0].NodeName != "gpu-z-lost" || lostCapModel.Devices[0].NotAllocatable != 8 {
			t.Errorf("Ready node with reduced allocatable capacity must sort first in Devices with NotAllocatable=8, got %+v", lostCapModel.Devices)
		}

		// ParseDRASlices reports blocking taints in TaintedCount without
		// subtracting them from advertised DeviceCount.
		taintedSlice := makeDRASlice("slice-tainted", "gpu.nvidia.com", "gpu-dra-tainted", "gpu-dra-tainted", 1, 1, []any{
			map[string]any{
				"name": "gpu-0",
				"attributes": map[string]any{
					"type":        map[string]any{"string": "gpu"},
					"productName": map[string]any{"string": "NVIDIA H100"},
				},
			},
			map[string]any{
				"name": "gpu-1",
				"attributes": map[string]any{
					"type":        map[string]any{"string": "gpu"},
					"productName": map[string]any{"string": "NVIDIA H100"},
				},
				"taints": []any{
					map[string]any{"key": "gpu.nvidia.com/fault", "effect": "NoSchedule"},
				},
			},
		})
		parsedInv := ParseDRASlices([]*unstructured.Unstructured{taintedSlice})
		if len(parsedInv.WholeGPUSlices) != 1 ||
			parsedInv.WholeGPUSlices[0].DeviceCount != 2 ||
			parsedInv.WholeGPUSlices[0].TaintedCount != 1 {
			t.Errorf("ParseDRASlices must preserve advertised count + taint count, got parsed=%+v", parsedInv.WholeGPUSlices)
		}

		// ClassifyPodGPURequest must keep all unresolved */gpu and unsuffixed MIG
		// keys neutral (UnitUnknown + resource key) while distinguishing confirmed
		// exclusive GPUs from unconfirmed-sharing "GPU units".
		amdDenied := ClassifyPodGPURequest("amd.com/gpu", nil)
		intelDenied := ClassifyPodGPURequest("gpu.intel.com/xe", nil)
		if amdDenied.Unit != accelerators.UnitUnknown || amdDenied.UnitLabel != "amd.com/gpu" || amdDenied.ConfirmedExclusive {
			t.Errorf("unresolved amd.com/gpu must stay neutral, got %+v", amdDenied)
		}
		if intelDenied.Unit != accelerators.UnitUnknown || intelDenied.UnitLabel != "gpu.intel.com/xe" || intelDenied.ConfirmedExclusive {
			t.Errorf("unresolved gpu.intel.com/xe must stay neutral, got %+v", intelDenied)
		}
		exclAMD := ClassifyPodGPURequest("amd.com/gpu", &AcceleratorClass{
			Unit: accelerators.UnitGPU, UnitLabel: "GPUs", Product: "AMD Instinct MI300X", Sharing: accelerators.SharingExclusive,
		})
		if !exclAMD.ConfirmedExclusive || exclAMD.Unit != accelerators.UnitGPU || exclAMD.UnitLabel != "GPUs" {
			t.Errorf("confirmed exclusive amd.com/gpu must count as whole GPUs, got %+v", exclAMD)
		}
		unknownAMD := ClassifyPodGPURequest("amd.com/gpu", &AcceleratorClass{
			Unit: accelerators.UnitGPU, UnitLabel: "GPUs", Product: "AMD GPU", Sharing: accelerators.SharingUnknown,
		})
		if unknownAMD.ConfirmedExclusive || unknownAMD.Unit != accelerators.UnitUnknown || unknownAMD.UnitLabel != "GPU units" {
			t.Errorf("unconfirmed sharing amd.com/gpu on observed node must use UnitUnknown/'GPU units', got %+v", unknownAMD)
		}

		// Bound Pod referencing a missing/unallocated DRA claim must populate
		// UnresolvedBoundDRAPodNamespaces, whereas a bound Pod referencing an
		// allocated non-GPU claim must NOT trigger uncertainty.
		missingBoundClaimName := "lagging-claim"
		boundUnresolvedPod := makePod("ml", "bound-dra-lag", "gpu-node-1", corev1.PodRunning, nil)
		boundUnresolvedPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
			{Name: "gpu", ResourceClaimName: &missingBoundClaimName},
		}
		nonGPUClaimName := "nic-claim"
		boundNonGPUPod := makePod("net", "bound-nic", "gpu-node-1", corev1.PodRunning, nil)
		boundNonGPUPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
			{Name: "nic", ResourceClaimName: &nonGPUClaimName},
		}
		nonGPUClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": nonGPUClaimName, "namespace": "net"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{map[string]any{"driver": "network.example.com", "pool": "p1", "device": "nic-0"}},
					},
				},
			},
		}}
		boundDRAModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", nil, nil, map[string]string{"nvidia.com/gpu": "4"}, true)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{boundUnresolvedPod, boundNonGPUPod},
			PodsState:           SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{nonGPUClaim},
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if !boundDRAModel.UnresolvedBoundDRAPodNamespaces["ml"] {
			t.Errorf("bound Pod with missing/unallocated DRA claim must mark UnresolvedBoundDRAPodNamespaces[ml]=true, got %+v", boundDRAModel.UnresolvedBoundDRAPodNamespaces)
		}
		if boundDRAModel.UnresolvedBoundDRAPodNamespaces["net"] {
			t.Errorf("bound Pod with positively allocated non-GPU DRA claim must NOT mark UnresolvedBoundDRAPodNamespaces[net], got %+v", boundDRAModel.UnresolvedBoundDRAPodNamespaces)
		}

		// Hybrid bound Pod (extended nvidia.com/gpu + unresolved DRA claim) must
		// STILL record UnresolvedBoundDRAPodNamespaces, and a resolved implicit
		// deviceclass.resource.kubernetes.io/* claim must clear uncertainty.
		hybridBoundPod := makePod("hybrid", "hybrid-dra-pod", "gpu-node-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})
		hybridBoundPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
			{Name: "extra-dra", ResourceClaimName: &missingBoundClaimName},
		}
		implicitResolvedPod := makePod("net", "implicit-nic-pod", "gpu-node-1", corev1.PodRunning, map[string]string{
			"deviceclass.resource.kubernetes.io/nic-class": "1",
		})
		implicitResolvedPod.Status.ExtendedResourceClaimStatus = &corev1.PodExtendedResourceClaimStatus{
			ResourceClaimName: nonGPUClaimName,
			RequestMappings: []corev1.ContainerExtendedResourceRequest{
				{ContainerName: "c", ResourceName: "deviceclass.resource.kubernetes.io/nic-class", RequestName: "req-0"},
			},
		}
		hybridModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{hybridBoundPod, implicitResolvedPod},
			PodsState:           SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{nonGPUClaim},
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if !hybridModel.UnresolvedBoundDRAPodNamespaces["hybrid"] {
			t.Errorf("hybrid bound Pod with extended GPU + unresolved DRA claim must still record UnresolvedBoundDRAPodNamespaces[hybrid], got %+v", hybridModel.UnresolvedBoundDRAPodNamespaces)
		}
		if hybridModel.UnresolvedBoundDRAPodNamespaces["net"] {
			t.Errorf("bound Pod with resolved non-GPU implicit DeviceClass claim must clear UnresolvedBoundDRAPodNamespaces[net], got %+v", hybridModel.UnresolvedBoundDRAPodNamespaces)
		}

		// DRA class TaintedCount must only count tainted devices from the same
		// pool set counted in Allocatable (never mixing publishing-pool taints
		// into a class whose Allocatable counts only complete pools).
		completeUntaintedSlice := makeDRASlice("slice-complete-ok", "gpu.nvidia.com", "gpu-complete-1", "gpu-complete-1", 1, 1, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}},
			map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}},
		})
		publishingTaintedSlice := makeDRASlice("slice-publishing-tainted", "gpu.nvidia.com", "gpu-pub-1", "gpu-pub-1", 1, 2, []any{
			map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}, "taints": []any{map[string]any{"key": "gpu.nvidia.com/ecc", "effect": "NoSchedule"}}}},
			map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}, "taints": []any{map[string]any{"key": "gpu.nvidia.com/ecc", "effect": "NoSchedule"}}}},
			map[string]any{"name": "gpu-2", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}, "taints": []any{map[string]any{"key": "gpu.nvidia.com/ecc", "effect": "NoSchedule"}}}},
		})
		taintScopeModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-complete-1", nil, nil, nil, false), makeNode("gpu-pub-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{completeUntaintedSlice, publishingTaintedSlice},
			ResourceSlicesState: SourceFull,
			SkipAttention:       true,
		})
		if len(taintScopeModel.Classes) != 1 || taintScopeModel.Classes[0].Allocatable.Value == nil || *taintScopeModel.Classes[0].Allocatable.Value != 2 || taintScopeModel.Classes[0].TaintedCount != 0 {
			t.Errorf("complete-pool class Allocatable=2 must not include publishing-pool taints, got classes=%+v", taintScopeModel.Classes)
		}

		// A DRA slice mixing a labeled device (NVIDIA H100) and an unlabeled device
		// must NOT attribute the unlabeled device to H100; each must stay in its own
		// class and an allocated claim on the unlabeled device must join only the
		// unidentified DRA class.
		mixedProductSlice := makeDRASlice("slice-mixed-product", "gpu.nvidia.com", "worker-a", "pool-a", 1, 1, []any{
			map[string]any{"name": "known", "attributes": map[string]any{"type": "gpu", "productName": "NVIDIA H100"}},
			map[string]any{"name": "unknown", "attributes": map[string]any{"type": "gpu"}},
		})
		unknownDevClaim := makeDRAClaim("ml", "claim-unknown",
			map[string]any{"request": "gpu", "driver": "gpu.nvidia.com", "pool": "pool-a", "device": "unknown"},
		)
		mixedProdModel := BuildWorkspace(WorkspaceInput{
			ResourceSlices:      []*unstructured.Unstructured{mixedProductSlice},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{unknownDevClaim},
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if len(mixedProdModel.Classes) != 2 {
			t.Fatalf("expected 2 distinct DRA classes (1 NVIDIA H100 + 1 unidentified DRA gpu.nvidia.com), got %+v", mixedProdModel.Classes)
		}
		var h100Class, unidClass *AcceleratorClass
		for i := range mixedProdModel.Classes {
			c := &mixedProdModel.Classes[i]
			switch c.Product {
			case "NVIDIA H100":
				h100Class = c
			case "DRA gpu.nvidia.com":
				unidClass = c
			}
		}
		if h100Class == nil || unidClass == nil ||
			h100Class.Allocatable.Value == nil || *h100Class.Allocatable.Value != 1 ||
			unidClass.Allocatable.Value == nil || *unidClass.Allocatable.Value != 1 {
			t.Errorf("expected 1 NVIDIA H100 and 1 DRA gpu.nvidia.com, got classes=%+v", mixedProdModel.Classes)
		}
		if claimClasses := mixedProdModel.ClaimClassesByKey["ml/claim-unknown"]; unidClass == nil || len(claimClasses) != 1 || claimClasses[0] != unidClass.ID {
			t.Errorf("claim on unlabeled DRA device must resolve solely to unidentified DRA class %q, got %v", unidClass.ID, claimClasses)
		}
		if len(mixedProdModel.Devices) != 2 || mixedProdModel.Devices[0].ID == mixedProdModel.Devices[1].ID || mixedProdModel.Devices[0].ID >= mixedProdModel.Devices[1].ID {
			t.Errorf("mixed-product DRA slice must produce 2 distinct deterministically sorted DeviceRow IDs, got %+v", mixedProdModel.Devices)
		}

		// Per Kubernetes PodResourceClaimStatus contract, a missing status entry is
		// unresolved, whereas a matching status entry with nil ResourceClaimName
		// explicitly means no claim was needed and must NOT flag uncertainty.
		tmplName := "opt-tmpl"
		missingStatusPod := makePod("missing-st", "p1", "gpu-node-1", corev1.PodRunning, nil)
		missingStatusPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
			{Name: "opt", ResourceClaimTemplateName: &tmplName},
		}
		unneededStatusPod := makePod("unneeded-st", "p2", "gpu-node-1", corev1.PodRunning, nil)
		unneededStatusPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
			{Name: "opt", ResourceClaimTemplateName: &tmplName},
		}
		unneededStatusPod.Status.ResourceClaimStatuses = []corev1.PodResourceClaimStatus{
			{Name: "opt", ResourceClaimName: nil},
		}
		claimStatusModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-node-1", map[string]string{"nvidia.com/gpu": "4"}, map[string]string{"nvidia.com/gpu": "4"}, nil, false)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{missingStatusPod, unneededStatusPod},
			PodsState:           SourceFull,
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if !claimStatusModel.UnresolvedBoundDRAPodNamespaces["missing-st"] {
			t.Errorf("missing PodResourceClaimStatus must mark UnresolvedBoundDRAPodNamespaces[missing-st]=true, got %+v", claimStatusModel.UnresolvedBoundDRAPodNamespaces)
		}
		if claimStatusModel.UnresolvedBoundDRAPodNamespaces["unneeded-st"] {
			t.Errorf("PodResourceClaimStatus with nil ResourceClaimName (no claim needed) must NOT mark UnresolvedBoundDRAPodNamespaces[unneeded-st], got %+v", claimStatusModel.UnresolvedBoundDRAPodNamespaces)
		}

		// Upstream Kueue KEP-2941 partitionable-device ResourceSlice structure:
		// two overlapping counter-backed MIG placements carrying driver-qualified
		// gpu.nvidia.com/profile + consumesCounters WITHOUT an explicit `type`
		// attribute must stay unquantified (never exact whole-GPU count 2).
		kep2941Slice := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "slice-kep2941"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-part-1",
				"pool":     map[string]any{"name": "gpu-part-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{
						"name":             "mig-0",
						"attributes":       map[string]any{"gpu.nvidia.com/profile": map[string]any{"string": "1g.10gb"}, "productName": map[string]any{"string": "NVIDIA H100"}},
						"consumesCounters": []any{map[string]any{"counterSet": "gpu-0", "counters": map[string]any{"memory": map[string]any{"value": "10Gi"}}}},
					},
					map[string]any{
						"name":             "mig-1",
						"attributes":       map[string]any{"gpu.nvidia.com/profile": map[string]any{"string": "2g.20gb"}, "productName": map[string]any{"string": "NVIDIA H100"}},
						"consumesCounters": []any{map[string]any{"counterSet": "gpu-0", "counters": map[string]any{"memory": map[string]any{"value": "20Gi"}}}},
					},
				},
			},
		}}
		kepModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-part-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{kep2941Slice},
			ResourceSlicesState: SourceFull,
			SkipAttention:       true,
		})
		if len(kepModel.Classes) != 1 || kepModel.Classes[0].Unit != accelerators.UnitMIGSlice || kepModel.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown {
			t.Errorf("counter-backed partitionable DRA slice without explicit type must classify as unquantified DRA MIG, got %+v", kepModel.Classes)
		}

		// Distinct pending scheduler resource keys (nvidia.com/gpu + gpu.intel.com/xe)
		// must be preserved per key in UnscheduledRequestsByKey without combining them.
		pendNvidia := makePod("ml", "pend-nv", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "2"})
		pendIntel := makePod("ml", "pend-xe", "", corev1.PodPending, map[string]string{"gpu.intel.com/xe": "4"})
		mixedPendModel := BuildWorkspace(WorkspaceInput{
			NodesState:    SourceFull,
			Pods:          []*corev1.Pod{pendNvidia, pendIntel},
			PodsState:     SourceFull,
			SkipAttention: true,
		})
		if len(mixedPendModel.Waiting.UnscheduledRequestsByKey) != 2 ||
			mixedPendModel.Waiting.UnscheduledRequestsByKey[0] != (PendingResourceRequest{ResourceKey: "gpu.intel.com/xe", Quantity: 4}) ||
			mixedPendModel.Waiting.UnscheduledRequestsByKey[1] != (PendingResourceRequest{ResourceKey: "nvidia.com/gpu", Quantity: 2}) {
			t.Errorf("expected per-key pending breakdown [4 gpu.intel.com/xe, 2 nvidia.com/gpu], got %+v", mixedPendModel.Waiting.UnscheduledRequestsByKey)
		}

		// Two winning-generation slices in the same pool repeating a device name
		// violate Kubernetes pool uniqueness: retain slices for inspection, withhold
		// supply (Allocatable=Unknown), and withhold claim attribution.
		dupSliceA := makeDRASlice("slice-dup-a", "gpu.nvidia.com", "gpu-dup-1", "pool-dup", 2, 2, []any{
			map[string]any{"name": "gpu-0", "attributes": map[string]any{"type": "gpu", "productName": "NVIDIA H100"}},
		})
		dupSliceB := makeDRASlice("slice-dup-b", "gpu.nvidia.com", "gpu-dup-1", "pool-dup", 2, 2, []any{
			map[string]any{"name": "gpu-0", "attributes": map[string]any{"type": "gpu", "productName": "NVIDIA H100"}},
		})
		dupClaim := makeDRAClaim("ml", "claim-dup",
			map[string]any{"request": "gpu", "driver": "gpu.nvidia.com", "pool": "pool-dup", "device": "gpu-0"},
		)
		dupModel := BuildWorkspace(WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("gpu-dup-1", nil, nil, nil, false)},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{dupSliceA, dupSliceB},
			ResourceSlicesState: SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{dupClaim},
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if len(dupModel.Classes) != 1 || dupModel.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown ||
			!dupModel.Classes[0].PoolDuplicate || dupModel.Classes[0].PoolIncomplete {
			t.Errorf("duplicate-device DRA pool must withhold supply (CertaintyUnknown) with PoolDuplicate=true and PoolIncomplete=false, got %+v", dupModel.Classes)
		}
		if len(dupModel.Devices) != 2 {
			t.Errorf("duplicate-device DRA slices must remain inspectable in Devices, got %d", len(dupModel.Devices))
		}
		for _, dev := range dupModel.Devices {
			if !dev.PoolDuplicate || dev.PoolIncomplete {
				t.Errorf("duplicate-device DRA DeviceRow must set PoolDuplicate=true, PoolIncomplete=false, got %+v", dev)
			}
		}
		if len(dupModel.ClaimClassesByKey["ml/claim-dup"]) != 0 {
			t.Errorf("claim referencing duplicate-device DRA pool must withhold attribution, got classes=%v",
				dupModel.ClaimClassesByKey["ml/claim-dup"])
		}
	})
}

func TestAMDDRAAndAdminAccessAndMaxNodeUnallocated(t *testing.T) {
	t.Run("AMD DRA whole GPUs, static partitions, and synthetic partitions are classified", func(t *testing.T) {
		wholeSlice := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "amd-whole-slice"},
			"spec": map[string]any{
				"driver":   "gpu.amd.com",
				"nodeName": "amd-n1",
				"pool":     map[string]any{"name": "amd-n1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{"name": "gpu-0-128", "attributes": map[string]any{
						"type":             map[string]any{"string": "amdgpu"},
						"productName":      map[string]any{"string": "AMD Instinct MI300X"},
						"partitionProfile": map[string]any{"string": "SPX_NPS1"},
					}},
					map[string]any{"name": "gpu-1-129", "attributes": map[string]any{
						"type":        map[string]any{"string": "amdgpu"},
						"productName": map[string]any{"string": "AMD Instinct MI300X"},
					}},
				},
			},
		}}
		staticPartSlice := makeDRASlice("amd-static-part", "gpu.amd.com", "amd-n2", "amd-n2", 1, 1, []any{
			map[string]any{"name": "gpu-0-128", "attributes": map[string]any{
				"type":             map[string]any{"string": "amdgpu-partition"},
				"productName":      map[string]any{"string": "AMD Instinct MI300X"},
				"partitionProfile": map[string]any{"string": "CPX_NPS4"},
			}},
			map[string]any{"name": "gpu-0-129", "attributes": map[string]any{
				"type":             map[string]any{"string": "amdgpu-partition"},
				"productName":      map[string]any{"string": "AMD Instinct MI300X"},
				"partitionProfile": map[string]any{"string": "CPX_NPS4"},
			}},
		})

		synthPartSlice := makeDRASlice("amd-synth-part", "gpu.amd.com", "amd-n3", "amd-n3", 1, 1, []any{
			map[string]any{
				"name":             "gpu-0-cpx-nps4",
				"consumesCounters": []any{map[string]any{"counterSet": "gpu-0-mutex"}},
				"attributes": map[string]any{
					"type":        map[string]any{"string": "amdgpu-synthetic-partition"},
					"productName": map[string]any{"string": "AMD Instinct MI300X"},
				},
			},
			map[string]any{
				"name":             "gpu-0-spx-nps1",
				"consumesCounters": []any{map[string]any{"counterSet": "gpu-0-mutex"}},
				"attributes": map[string]any{
					"type":        map[string]any{"string": "amdgpu"},
					"productName": map[string]any{"string": "AMD Instinct MI300X"},
				},
			},
		})

		model := BuildWorkspace(WorkspaceInput{
			Nodes: []*corev1.Node{
				makeNode("amd-n1", nil, nil, nil, false),
				makeNode("amd-n2", nil, nil, nil, false),
				makeNode("amd-n3", nil, nil, nil, false),
			},
			NodesState:          SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{wholeSlice, staticPartSlice, synthPartSlice},
			ResourceSlicesState: SourceFull,
			SkipAttention:       true,
		})
		if !model.Discovered {
			t.Fatal("AMD DRA ResourceSlices must trigger GPU workspace discovery")
		}
		byProd := map[string]AcceleratorClass{}
		for _, c := range model.Classes {
			byProd[c.Product] = c
		}
		if whole, ok := byProd["AMD Instinct MI300X"]; !ok || whole.Allocatable.Certainty != accelerators.CertaintyExact || whole.Allocatable.Value == nil || *whole.Allocatable.Value != 2 || whole.Unquantified {
			t.Errorf("expected quantified AMD whole GPU class (2), got %+v", byProd)
		}
		if part, ok := byProd["AMD Instinct MI300X (CPX_NPS4)"]; !ok || part.Allocatable.Certainty != accelerators.CertaintyExact || part.Allocatable.Value == nil || *part.Allocatable.Value != 2 || part.Unquantified {
			t.Errorf("expected quantified static AMD partition class (2), got %+v", byProd)
		}
		if synthGPU, ok := byProd["AMD Instinct MI300X (DRA GPU)"]; !ok || !synthGPU.Unquantified || synthGPU.Allocatable.Certainty != accelerators.CertaintyUnknown {
			t.Errorf("expected counter-backed auto-partition whole AMD GPU class distinct from partitions, got %+v", byProd)
		}
		if synth, ok := byProd["AMD Instinct MI300X (DRA partition)"]; !ok || !synth.Unquantified || synth.Allocatable.Certainty != accelerators.CertaintyUnknown {
			t.Errorf("expected unquantified synthetic AMD partition class, got %+v", byProd)
		}
		for _, d := range model.Devices {
			if d.SliceName == "amd-synth-part" && (!d.Unquantified || d.Allocatable.Certainty != accelerators.CertaintyUnknown) {
				t.Errorf("synthetic AMD partition DeviceRow must keep Allocatable=unknown and Unquantified=true, got %+v", d)
			}
		}
	})

	t.Run("DRA adminAccess claims are excluded from GPU holders and discovery without causing unresolved uncertainty", func(t *testing.T) {
		adminOnlyClaim := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "dcgm-admin-claim", "namespace": "monitoring"},
			"status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []any{
				map[string]any{"request": "gpu", "driver": "gpu.nvidia.com", "pool": "gpu-1", "device": "gpu-0", "adminAccess": true},
			}}}},
		}}
		mixedClaim := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "mixed-claim", "namespace": "ml"},
			"status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []any{
				map[string]any{"request": "diag", "driver": "gpu.nvidia.com", "pool": "gpu-1", "device": "gpu-0", "adminAccess": true},
				map[string]any{"request": "train", "driver": "gpu.nvidia.com", "pool": "gpu-1", "device": "gpu-1", "adminAccess": false},
			}}}},
		}}
		if IsGPUResourceClaim(adminOnlyClaim) {
			t.Error("adminAccess-only ResourceClaim must not be classified as a GPU holder claim")
		}
		if !draClaimAllocatedNonGPU(adminOnlyClaim) {
			t.Error("adminAccess-only ResourceClaim must be treated as resolved non-consuming allocation")
		}
		if HasGPUEvidence(WorkspaceInput{ResourceClaims: []*unstructured.Unstructured{adminOnlyClaim}}) {
			t.Error("adminAccess-only ResourceClaim must not trigger GPU discovery")
		}
		refs := draClaimDeviceRefs(mixedClaim)
		if len(refs) != 1 || refs[0].device != "gpu-1" {
			t.Fatalf("mixed claim should keep only non-admin device gpu-1, got %+v", refs)
		}

		adminPod := makePod("monitoring", "dcgm-diag", "gpu-1", corev1.PodRunning, nil)
		claimName := "dcgm-admin-claim"
		adminPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}}
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{adminPod},
			PodsState:           SourceFull,
			ResourceClaims:      []*unstructured.Unstructured{adminOnlyClaim},
			ResourceClaimsState: SourceFull,
			SkipAttention:       true,
		})
		if model.Discovered {
			t.Error("adminAccess-only pod/claim must not open GPU workspace")
		}
		if len(model.UnresolvedBoundDRAPodNamespaces) != 0 || len(model.UnresolvedDRAPodNamespaces) != 0 {
			t.Errorf("adminAccess-only pod must not mark namespace unresolved, got bound=%v unbound=%v",
				model.UnresolvedBoundDRAPodNamespaces, model.UnresolvedDRAPodNamespaces)
		}
	})

	t.Run("MaxNodeUnallocated reports largest contiguous free block only when fragmented across schedulable nodes", func(t *testing.T) {
		labels := map[string]string{
			"nvidia.com/gpu.product":          "NVIDIA-H100-SXM5-80GB",
			"nvidia.com/gpu.count":            "8",
			"nvidia.com/gpu.sharing-strategy": "none",
		}
		n1 := makeNode("h100-1", labels, map[string]string{"nvidia.com/gpu": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
		n2 := makeNode("h100-2", labels, map[string]string{"nvidia.com/gpu": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
		n3Cordoned := makeNode("h100-3", labels, map[string]string{"nvidia.com/gpu": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
		n3Cordoned.Spec.Unschedulable = true

		// Fragmented: n1 has 4 free, n2 has 2 free, n3Cordoned has 8 unavailable -> Unallocated=6, MaxNodeUnallocated=4.
		fragModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{n1, n2, n3Cordoned},
			NodesState: SourceFull,
			Pods: []*corev1.Pod{
				makePod("ml", "job-a", "h100-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"}),
				makePod("ml", "job-b", "h100-2", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "6"}),
			},
			PodsState:     SourceFull,
			SkipAttention: true,
		})
		if len(fragModel.Classes) != 1 {
			t.Fatalf("expected 1 class, got %+v", fragModel.Classes)
		}
		cls := fragModel.Classes[0]
		if cls.Unallocated.Certainty != accelerators.CertaintyExact || cls.Unallocated.Value == nil || *cls.Unallocated.Value != 6 {
			t.Fatalf("expected exact unallocated=6, got %+v", cls.Unallocated)
		}
		if cls.UnavailableUnallocated != 8 {
			t.Errorf("expected unavailableUnallocated=8, got %d", cls.UnavailableUnallocated)
		}
		if cls.MaxNodeUnallocated != 4 {
			t.Errorf("expected MaxNodeUnallocated=4 (cordoned node excluded), got %d", cls.MaxNodeUnallocated)
		}

		// Unfragmented: n1 is full (0 free), n2 has 4 free -> all 4 free GPUs sit on one node, so MaxNodeUnallocated is omitted (0).
		unfragModel := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{n1, n2},
			NodesState: SourceFull,
			Pods: []*corev1.Pod{
				makePod("ml", "job-a", "h100-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "8"}),
				makePod("ml", "job-b", "h100-2", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"}),
			},
			PodsState:     SourceFull,
			SkipAttention: true,
		})
		if unfragModel.Classes[0].MaxNodeUnallocated != 0 {
			t.Errorf("unfragmented multi-node class must omit MaxNodeUnallocated (0), got %d", unfragModel.Classes[0].MaxNodeUnallocated)
		}

		// Idle multi-node cluster (two empty 8-GPU nodes): max free (8) == maxNodeAllocatable (8),
		// so MaxNodeUnallocated must be omitted (0) to avoid noise on unfragmented idle fleets.
		idleModel := BuildWorkspace(WorkspaceInput{
			Nodes:         []*corev1.Node{n1, n2},
			NodesState:    SourceFull,
			PodsState:     SourceFull,
			SkipAttention: true,
		})
		if idleModel.Classes[0].MaxNodeUnallocated != 0 {
			t.Errorf("idle multi-node class with full nodes free must omit MaxNodeUnallocated (0), got %d", idleModel.Classes[0].MaxNodeUnallocated)
		}
	})

	t.Run("KueueWorkloadRequestsGPU checks fresh scheduler status.resourceRequests and ignores controller-only stopped-queue snapshots", func(t *testing.T) {
		freshDRA := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "dra-wl", "namespace": "ml", "generation": int64(2)},
			"spec":       map[string]any{"queueName": "gpu-lq"},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "QuotaReserved", "status": "False", "reason": "WaitingForQuota", "observedGeneration": int64(2)},
				},
				"resourceRequests": []any{
					map[string]any{"name": "workers", "resources": map[string]any{"nvidia.com/gpu": "4"}},
				},
			},
		}}
		if !KueueWorkloadRequestsGPU(freshDRA) {
			t.Error("expected fresh scheduler-evaluated status.resourceRequests with nvidia.com/gpu to trigger GPU discovery")
		}
		stoppedQueue := freshDRA.DeepCopy()
		_ = unstructured.SetNestedSlice(stoppedQueue.Object, []any{
			map[string]any{"type": "QuotaReserved", "status": "False", "reason": "Inadmissible", "message": "LocalQueue gpu-lq is stopped", "observedGeneration": int64(2)},
		}, "status", "conditions")
		if KueueWorkloadRequestsGPU(stoppedQueue) {
			t.Error("controller-reconciled stopped-queue Workload must not trust pre-edit status.resourceRequests")
		}
	})

	t.Run("formatShareUnitLabel keeps SharingUnknown neutral when factor > 1", func(t *testing.T) {
		if got := formatShareUnitLabel("", accelerators.SharingUnknown, 4); got != "4× shares" {
			t.Errorf("formatShareUnitLabel(SharingUnknown, 4) = %q, want %q", got, "4× shares")
		}
		if got := formatShareUnitLabel("", accelerators.SharingTimeSliced, 4); got != "time-sliced 4× shares" {
			t.Errorf("formatShareUnitLabel(SharingTimeSliced, 4) = %q, want %q", got, "time-sliced 4× shares")
		}
	})

	t.Run("folded multi-pod unscheduled attention sets PerPodRequestedGPUs only when all folded pods agree", func(t *testing.T) {
		waitTime := metav1.NewTime(time.Now().Add(-15 * time.Minute))
		unschedPod := func(name, gpus string) *corev1.Pod {
			p := makePod("ml", name, "", corev1.PodPending, map[string]string{"nvidia.com/gpu": gpus})
			p.Status.Conditions = []corev1.PodCondition{{
				Type:               corev1.PodScheduled,
				Status:             corev1.ConditionFalse,
				Reason:             corev1.PodReasonUnschedulable,
				LastTransitionTime: waitTime,
			}}
			return p
		}
		p1 := unschedPod("train-0", "4")
		p2 := unschedPod("train-1", "4")
		p3 := unschedPod("mix-0", "4")
		p4 := unschedPod("mix-1", "2")
		node := makeNode("h100-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)

		model := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{node},
			NodesState: SourceFull,
			Pods:       []*corev1.Pod{p1, p2, p3, p4},
			PodsState:  SourceFull,
			Issues: []AttentionInput{
				{Item: AttentionItem{ID: "iss-same", Severity: issuesapi.SeverityWarning, Reason: "PodUnschedulable", Title: "0/2 nodes available", Kind: "Pod", Namespace: "ml", Name: "train-0"}, OwnerKind: "Job", OwnerGroup: "batch", OwnerNamespace: "ml", OwnerName: "train"},
				{Item: AttentionItem{ID: "iss-same", Severity: issuesapi.SeverityWarning, Reason: "PodUnschedulable", Title: "0/2 nodes available", Kind: "Pod", Namespace: "ml", Name: "train-1"}, OwnerKind: "Job", OwnerGroup: "batch", OwnerNamespace: "ml", OwnerName: "train"},
				{Item: AttentionItem{ID: "iss-diff", Severity: issuesapi.SeverityWarning, Reason: "PodUnschedulable", Title: "0/2 nodes available", Kind: "Pod", Namespace: "ml", Name: "mix-0"}, OwnerKind: "Job", OwnerGroup: "batch", OwnerNamespace: "ml", OwnerName: "mix"},
				{Item: AttentionItem{ID: "iss-diff", Severity: issuesapi.SeverityWarning, Reason: "PodUnschedulable", Title: "0/2 nodes available", Kind: "Pod", Namespace: "ml", Name: "mix-1"}, OwnerKind: "Job", OwnerGroup: "batch", OwnerNamespace: "ml", OwnerName: "mix"},
			},
		})
		byID := map[string]AttentionItem{}
		for _, a := range model.Attention {
			byID[a.ID] = a
		}
		if got := byID["iss-same"]; got.AffectedCount != 2 || got.PerPodRequestedGPUs != 4 ||
			len(got.RequestedByKey) != 1 || got.RequestedByKey[0] != (PendingResourceRequest{ResourceKey: "nvidia.com/gpu", Quantity: 8}) {
			t.Errorf("uniform folded attention = %+v, want AffectedCount=2 RequestedByKey=[8 nvidia.com/gpu] PerPodRequestedGPUs=4", got)
		}
		if got := byID["iss-diff"]; got.AffectedCount != 2 || got.PerPodRequestedGPUs != 0 ||
			len(got.RequestedByKey) != 1 || got.RequestedByKey[0] != (PendingResourceRequest{ResourceKey: "nvidia.com/gpu", Quantity: 6}) {
			t.Errorf("heterogeneous folded attention = %+v, want AffectedCount=2 RequestedByKey=[6 nvidia.com/gpu] PerPodRequestedGPUs=0", got)
		}
	})
}

func TestDeviceRowsCarryNodeUIDOnlyForReadNodes(t *testing.T) {
	gpuNode := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100"}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
	gpuNode.UID = "uid-gpu-1"
	draNode := makeNode("dra-1", nil, nil, nil, true)
	draNode.UID = "uid-dra-1"
	gpuDevice := map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}}
	nodeSlice := makeDRASlice("slice-dra-1", "gpu.nvidia.com", "dra-1", "dra-1", 1, 1, []any{gpuDevice})
	poolSlice := makeDRASlice("slice-pool", "gpu.nvidia.com", "", "fabric-pool", 1, 1, []any{gpuDevice})

	model := BuildWorkspace(WorkspaceInput{
		Nodes:               []*corev1.Node{gpuNode, draNode},
		NodesState:          SourceFull,
		PodsState:           SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{nodeSlice, poolSlice},
		ResourceSlicesState: SourceFull,
	})
	got := map[string]string{}
	for _, d := range model.Devices {
		got[d.ID] = d.NodeUID
	}
	want := map[string]string{
		"gpu-1/nvidia.com/gpu": "uid-gpu-1",
		"dra/slice-dra-1":      "uid-dra-1",
		"dra/slice-pool":       "",
	}
	for id, uid := range want {
		if v, ok := got[id]; !ok || v != uid {
			t.Errorf("row %s: nodeUid = %q (present=%v), want %q; rows=%v", id, v, ok, uid, got)
		}
	}

	denied := BuildWorkspace(WorkspaceInput{
		NodesState: SourceDenied,
		Pods:       []*corev1.Pod{makePod("ml", "train-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})},
		PodsState:  SourceFull,
	})
	if len(denied.Devices) != 1 || denied.Devices[0].NodeUID != "" {
		t.Errorf("rows built from pod placement must carry no node UID, got %+v", denied.Devices)
	}
}

func TestDeviceRowsCarryPendingRepairOnlyForReadNodes(t *testing.T) {
	gpu := map[string]string{"nvidia.com/gpu": "4"}
	labeled := func(name, status string, alloc map[string]string, ready bool) *corev1.Node {
		return makeNode(name, map[string]string{"sagemaker.amazonaws.com/node-health-status": status}, nil, alloc, ready)
	}
	leaving := labeled("leaving", "UnschedulablePendingReplacement", gpu, true)
	leaving.Spec.Taints = []corev1.Taint{{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule}}
	gpuDevice := map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}}
	nodes := []*corev1.Node{
		labeled("replace", "UnschedulablePendingReplacement", gpu, true),
		labeled("reboot", "UnschedulablePendingReboot", gpu, true),
		labeled("replace-down", "UnschedulablePendingReplacement", gpu, false),
		labeled("healthy", "Schedulable", gpu, true),
		leaving,
		labeled("dra", "UnschedulablePendingReboot", nil, true),
	}
	input := WorkspaceInput{
		Nodes:      nodes,
		NodesState: SourceFull,
		Pods:       []*corev1.Pod{makePod("ml", "train-0", "replace", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})},
		PodsState:  SourceFull,
		ResourceSlices: []*unstructured.Unstructured{
			makeDRASlice("slice-dra", "gpu.nvidia.com", "dra", "dra", 1, 1, []any{gpuDevice}),
			makeDRASlice("slice-pool", "gpu.nvidia.com", "", "fabric-pool", 1, 1, []any{gpuDevice}),
		},
		ResourceSlicesState: SourceFull,
	}
	want := map[string]*NodePending{
		"replace/nvidia.com/gpu":      {Label: "Pending replacement (HyperPod)", Level: health.LevelDegraded},
		"reboot/nvidia.com/gpu":       {Label: "Pending reboot (HyperPod)", Level: health.LevelDegraded},
		"replace-down/nvidia.com/gpu": {Label: "Pending replacement (HyperPod) · NotReady", Level: health.LevelUnhealthy},
		"healthy/nvidia.com/gpu":      nil,
		"leaving/nvidia.com/gpu":      nil,
		"dra/slice-dra":               {Label: "Pending reboot (HyperPod)", Level: health.LevelDegraded},
		"dra/slice-pool":              nil,
	}
	got := map[string]*NodePending{}
	for _, d := range BuildWorkspace(input).Devices {
		got[d.ID] = d.NodePending
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nodePending by row:\n got %+v\nwant %+v", got, want)
	}

	input.NodesState = SourceDenied
	denied := BuildWorkspace(input).Devices
	if len(denied) == 0 {
		t.Fatal("expected rows from pod placement and slices")
	}
	for _, d := range denied {
		if d.NodePending != nil {
			t.Errorf("row %s discloses node state without list nodes: %+v", d.ID, d.NodePending)
		}
	}
}

func TestComputePresence(t *testing.T) {
	checkedEmptyInput := func() WorkspaceInput {
		return WorkspaceInput{
			Nodes:               []*corev1.Node{makeNode("cpu-1", nil, nil, nil, true)},
			NodesState:          SourceFull,
			Pods:                []*corev1.Pod{makePod("default", "web-0", "cpu-1", corev1.PodRunning, nil)},
			PodsState:           SourceFull,
			ResourceSlicesState: SourceNotInstalled,
			ResourceClaimsState: SourceNotInstalled,
			KueueWorkloadsState: SourceNotInstalled,
		}
	}

	t.Run("checked_empty when all 5 sources checked and empty (notInstalled or full)", func(t *testing.T) {
		in := checkedEmptyInput()
		if got := ComputePresence(in); got != GPUPresenceCheckedEmpty {
			t.Fatalf("ComputePresence(notInstalled) = %q, want %q", got, GPUPresenceCheckedEmpty)
		}
		if got := BuildWorkspace(in).Presence; got != GPUPresenceCheckedEmpty {
			t.Fatalf("BuildWorkspace().Presence = %q, want %q", got, GPUPresenceCheckedEmpty)
		}

		in.ResourceSlicesState = SourceFull
		in.ResourceClaimsState = SourceFull
		in.KueueWorkloadsState = SourceFull
		if got := ComputePresence(in); got != GPUPresenceCheckedEmpty {
			t.Fatalf("ComputePresence(all full empty) = %q, want %q", got, GPUPresenceCheckedEmpty)
		}
	})

	t.Run("checked_empty for non-GPU accelerator only (TPU/Neuron)", func(t *testing.T) {
		in := checkedEmptyInput()
		in.Nodes = []*corev1.Node{makeNode("tpu-1", nil, nil, map[string]string{"google.com/tpu": "4"}, true)}
		if got := ComputePresence(in); got != GPUPresenceCheckedEmpty {
			t.Fatalf("TPU-only cluster presence = %q, want %q", got, GPUPresenceCheckedEmpty)
		}
		if got := BuildWorkspace(in).Presence; got != GPUPresenceCheckedEmpty {
			t.Fatalf("TPU-only BuildWorkspace().Presence = %q, want %q", got, GPUPresenceCheckedEmpty)
		}
	})

	t.Run("positive across each of the 5 evidence kinds even when other kinds denied", func(t *testing.T) {
		// 1. Node evidence
		nodeIn := WorkspaceInput{
			Nodes:      []*corev1.Node{makeNode("gpu-1", nil, nil, map[string]string{"nvidia.com/gpu": "1"}, true)},
			NodesState: SourceFull,
			PodsState:  SourceDenied,
		}
		if got := ComputePresence(nodeIn); got != GPUPresencePositive {
			t.Errorf("node evidence presence = %q, want positive", got)
		}
		if got := BuildWorkspace(nodeIn).Presence; got != GPUPresencePositive {
			t.Errorf("node evidence model presence = %q, want positive", got)
		}

		// 2. Pod evidence
		podIn := WorkspaceInput{
			NodesState: SourceDenied,
			Pods:       []*corev1.Pod{makePod("ml", "train-0", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"})},
			PodsState:  SourcePartial,
		}
		if got := ComputePresence(podIn); got != GPUPresencePositive {
			t.Errorf("pod evidence presence = %q, want positive", got)
		}

		// 3. DRA ResourceSlice evidence
		draSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "slice-gpu-1"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "dra-1",
				"pool":     map[string]any{"name": "dra-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices":  []any{map[string]any{"name": "gpu-0"}},
			},
		}}
		sliceIn := checkedEmptyInput()
		sliceIn.ResourceSlices = []*unstructured.Unstructured{draSlice}
		sliceIn.ResourceSlicesState = SourceFull
		if got := ComputePresence(sliceIn); got != GPUPresencePositive {
			t.Errorf("DRA slice evidence presence = %q, want positive", got)
		}

		// 4. DRA ResourceClaim evidence
		draClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": "claim-gpu", "namespace": "ml"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{
							map[string]any{"driver": "gpu.nvidia.com", "pool": "dra-1", "device": "gpu-0"},
						},
					},
				},
			},
		}}
		claimIn := checkedEmptyInput()
		claimIn.ResourceClaims = []*unstructured.Unstructured{draClaim}
		claimIn.ResourceClaimsState = SourceFull
		if got := ComputePresence(claimIn); got != GPUPresencePositive {
			t.Errorf("DRA claim evidence presence = %q, want positive", got)
		}

		// 5. Kueue Workload evidence
		kueueWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta1",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-gpu", "namespace": "ml"},
			"spec": map[string]any{
				"podSets": []any{
					map[string]any{
						"name":  "main",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{"name": "c", "resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "1"}}},
								},
							},
						},
					},
				},
			},
		}}
		kueueIn := checkedEmptyInput()
		kueueIn.KueueWorkloads = []*unstructured.Unstructured{kueueWL}
		kueueIn.KueueWorkloadsState = SourceFull
		if got := ComputePresence(kueueIn); got != GPUPresencePositive {
			t.Errorf("Kueue workload evidence presence = %q, want positive", got)
		}
	})

	t.Run("unchecked when any evidence kind is denied, partial, syncing, uncached, error, or incomplete DRA", func(t *testing.T) {
		nonCheckedStates := []SourceState{SourceDenied, SourcePartial, SourceSyncing, SourceUncached, SourceError, ""}
		for _, st := range nonCheckedStates {
			in := checkedEmptyInput()
			in.NodesState = st
			if got := ComputePresence(in); got != GPUPresenceUnchecked {
				t.Errorf("NodesState=%q presence = %q, want unchecked", st, got)
			}

			in = checkedEmptyInput()
			in.PodsState = st
			if got := ComputePresence(in); got != GPUPresenceUnchecked {
				t.Errorf("PodsState=%q presence = %q, want unchecked", st, got)
			}

			in = checkedEmptyInput()
			in.ResourceSlicesState = st
			if got := ComputePresence(in); got != GPUPresenceUnchecked {
				t.Errorf("ResourceSlicesState=%q presence = %q, want unchecked", st, got)
			}

			in = checkedEmptyInput()
			in.ResourceClaimsState = st
			if got := ComputePresence(in); got != GPUPresenceUnchecked {
				t.Errorf("ResourceClaimsState=%q presence = %q, want unchecked", st, got)
			}

			in = checkedEmptyInput()
			in.KueueWorkloadsState = st
			if got := ComputePresence(in); got != GPUPresenceUnchecked {
				t.Errorf("KueueWorkloadsState=%q presence = %q, want unchecked", st, got)
			}
		}

		// Core kinds (Nodes/Pods) cannot be notInstalled for checked_empty.
		in := checkedEmptyInput()
		in.NodesState = SourceNotInstalled
		if got := ComputePresence(in); got != GPUPresenceUnchecked {
			t.Errorf("NodesState=notInstalled presence = %q, want unchecked", got)
		}
		in = checkedEmptyInput()
		in.PodsState = SourceNotInstalled
		if got := ComputePresence(in); got != GPUPresenceUnchecked {
			t.Errorf("PodsState=notInstalled presence = %q, want unchecked", got)
		}

		// Incomplete DRA pool with 0 populated devices must be unchecked even if
		// IncludeIncompleteDRA=true and ResourceSlicesState=full.
		incompleteSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "slice-counters-1"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "dra-rolling",
				"pool":     map[string]any{"name": "dra-rolling", "generation": int64(2), "resourceSliceCount": int64(2)},
			},
		}}
		in = checkedEmptyInput()
		in.ResourceSlices = []*unstructured.Unstructured{incompleteSlice}
		in.ResourceSlicesState = SourceFull
		in.IncludeIncompleteDRA = true
		if got := ComputePresence(in); got != GPUPresenceUnchecked {
			t.Errorf("incomplete DRA pool presence = %q, want unchecked", got)
		}
		if got := BuildWorkspace(in).Presence; got != GPUPresenceUnchecked {
			t.Errorf("incomplete DRA pool BuildWorkspace().Presence = %q, want unchecked", got)
		}

		// Pending Pod with an unallocated DRA ResourceClaim (scaled-to-zero DRA cluster):
		// must report unchecked rather than contradicting unresolvedDemand=true with checked_empty.
		claimName := "pending-dra-claim"
		draPendingPod := makePod("ml", "dra-waiter", "", corev1.PodPending, nil)
		draPendingPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}}
		unallocClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": claimName, "namespace": "ml"},
		}}
		in = checkedEmptyInput()
		in.Pods = []*corev1.Pod{draPendingPod}
		in.ResourceSlicesState = SourceFull
		in.ResourceClaims = []*unstructured.Unstructured{unallocClaim}
		in.ResourceClaimsState = SourceFull
		if got := ComputePresence(in); got != GPUPresenceUnchecked {
			t.Errorf("unresolved DRA pod claim presence = %q, want unchecked", got)
		}
		if got := BuildWorkspace(in).Presence; got != GPUPresenceUnchecked {
			t.Errorf("unresolved DRA pod claim BuildWorkspace().Presence = %q, want unchecked", got)
		}

		// Once that claim is positively allocated to a non-GPU driver, presence returns to checked_empty.
		nonGPUClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": claimName, "namespace": "ml"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{
							map[string]any{"driver": "nic.example.io", "pool": "p1", "device": "eth0"},
						},
					},
				},
			},
		}}
		in.ResourceClaims = []*unstructured.Unstructured{nonGPUClaim}
		if got := ComputePresence(in); got != GPUPresenceCheckedEmpty {
			t.Errorf("allocated non-GPU DRA claim presence = %q, want checked_empty", got)
		}
		if got := BuildWorkspace(in).Presence; got != GPUPresenceCheckedEmpty {
			t.Errorf("allocated non-GPU DRA claim BuildWorkspace().Presence = %q, want checked_empty", got)
		}

		// An admitted (not awaiting) Kueue Workload with an unresolved DRA DeviceClass
		// request and no Pods/claims yet must stay unchecked without inflating waiting count.
		admittedDRAWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta1",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "admitted-dra", "namespace": "ml"},
			"spec": map[string]any{
				"podSets": []any{
					map[string]any{
						"name":  "main",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{
										"name": "worker",
										"resources": map[string]any{
											"requests": map[string]any{"deviceclass.resource.kubernetes.io/gpu-h100": "1"},
										},
									},
								},
							},
						},
					},
				},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Admitted", "status": "True"},
				},
			},
		}}
		in = checkedEmptyInput()
		in.KueueWorkloads = []*unstructured.Unstructured{admittedDRAWL}
		in.KueueWorkloadsState = SourceFull
		if got := ComputePresence(in); got != GPUPresenceUnchecked {
			t.Errorf("admitted DRA-only Kueue workload presence = %q, want unchecked", got)
		}
		model := BuildWorkspace(in)
		if model.Presence != GPUPresenceUnchecked || model.HasUnresolvedKueueDRADemand {
			t.Errorf("admitted DRA-only Kueue BuildWorkspace = (presence=%q, unresolved=%v), want (unchecked, false)", model.Presence, model.HasUnresolvedKueueDRADemand)
		}
		if model.Waiting.KueueAwaitingWorkloads != nil && model.Waiting.KueueAwaitingWorkloads.Value != nil && *model.Waiting.KueueAwaitingWorkloads.Value != 0 {
			t.Errorf("admitted workload must not inflate KueueAwaitingWorkloads: %+v", model.Waiting.KueueAwaitingWorkloads)
		}

		// Once PodsReady=True is reached (running job), Kueue itself no longer forces
		// unchecked — Pods/ResourceClaims own resolution directly.
		runningDRAWL := admittedDRAWL.DeepCopy()
		runningDRAWL.Object["status"] = map[string]any{
			"conditions": []any{
				map[string]any{"type": "Admitted", "status": "True"},
				map[string]any{"type": "PodsReady", "status": "True"},
			},
		}
		in.KueueWorkloads = []*unstructured.Unstructured{runningDRAWL}
		if got := ComputePresence(in); got != GPUPresenceCheckedEmpty {
			t.Errorf("running PodsReady DRA Kueue workload without unresolved Pods presence = %q, want checked_empty", got)
		}
		if got := BuildWorkspace(in); got.Presence != GPUPresenceCheckedEmpty || got.HasUnresolvedKueueDRADemand {
			t.Errorf("running PodsReady DRA Kueue BuildWorkspace = (presence=%q, unresolved=%v), want (checked_empty, false)", got.Presence, got.HasUnresolvedKueueDRADemand)
		}
	})
}
