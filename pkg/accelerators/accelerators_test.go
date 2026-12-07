package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
						Limits: rl,
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestKeyClassification(t *testing.T) {
	gpuKeys := []string{
		"nvidia.com/gpu",
		"nvidia.com/gpu.shared",
		"nvidia.com/mig-3g.40gb",
		"nvidia.com/vgpu",
		"amd.com/gpu",
		"gpu.intel.com/i915",
		"gpu.intel.com/xe",
	}
	for _, k := range gpuKeys {
		if !IsGPUCountKey(k) {
			t.Errorf("expected IsGPUCountKey(%q) = true", k)
		}
		if IsOtherAcceleratorKey(k) {
			t.Errorf("expected IsOtherAcceleratorKey(%q) = false", k)
		}
	}

	otherKeys := []string{
		"aws.amazon.com/neuron",
		"aws.amazon.com/neurondevice",
		"aws.amazon.com/neuroncore",
		"google.com/tpu",
		"habana.ai/gaudi",
	}
	for _, k := range otherKeys {
		if !IsOtherAcceleratorKey(k) {
			t.Errorf("expected IsOtherAcceleratorKey(%q) = true", k)
		}
		if IsGPUCountKey(k) {
			t.Errorf("expected IsGPUCountKey(%q) = false", k)
		}
	}

	excluded := []string{
		"cpu",
		"memory",
		"hugepages-2Mi",
		"gpu.intel.com/millicores",
		"gpu.intel.com/memory.max",
		"gpu.intel.com/tiles",
		"nvidia.com/gpumem",
		"nvidia.com/gpucores",
		"example.com/fpga",
	}
	for _, k := range excluded {
		if IsAcceleratorCountKey(k) {
			t.Errorf("expected IsAcceleratorCountKey(%q) = false", k)
		}
	}
}

func TestSharingAndPhysicalGPUs(t *testing.T) {
	t.Run("unlabeled nvidia.com/gpu stays sharing unknown and unprovable physical", func(t *testing.T) {
		node := makeNode("bare-1", nil, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 {
			t.Fatalf("got %d entries, want 1", len(entries))
		}
		if entries[0].Sharing != SharingUnknown {
			t.Errorf("Sharing = %q, want %q", entries[0].Sharing, SharingUnknown)
		}
		if entries[0].Product != "Unidentified NVIDIA GPU" {
			t.Errorf("Product = %q", entries[0].Product)
		}
		if _, ok := NodePhysicalGPUs(node); ok {
			t.Errorf("expected unprovable physical GPUs for unlabeled node")
		}
	})

	t.Run("explicit gpu.count proves exclusive physical cards", func(t *testing.T) {
		node := makeNode("h100-1", map[string]string{
			"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3",
			"nvidia.com/gpu.count":   "8",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingExclusive || entries[0].Unit != UnitGPU {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		phys, ok := NodePhysicalGPUs(node)
		if !ok || phys != 8 {
			t.Errorf("NodePhysicalGPUs = (%d, %v), want (8, true)", phys, ok)
		}
	})

	t.Run("time-sliced nvidia.com/gpu.shared reports shares and divides physical GPUs", func(t *testing.T) {
		node := makeNode("l4-ts-1", map[string]string{
			"nvidia.com/gpu.product":  "NVIDIA-L4",
			"nvidia.com/gpu.replicas": "4",
		}, nil, map[string]string{"nvidia.com/gpu.shared": "16"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced || entries[0].Unit != UnitShare || entries[0].SharingFactor != 4 {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		phys, ok := NodePhysicalGPUs(node)
		if !ok || phys != 4 {
			t.Errorf("NodePhysicalGPUs = (%d, %v), want (4, true)", phys, ok)
		}
	})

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
		if model.PhysicalInventory.Total.Certainty != CertaintyExact || *model.PhysicalInventory.Total.Value != 4 {
			t.Errorf("PhysicalInventory = %+v, want exact 4", model.PhysicalInventory)
		}
		for _, c := range model.Classes {
			if c.Unit != UnitMIGSlice || c.Sharing != SharingMIG {
				t.Errorf("expected MIG slice class, got %+v", c)
			}
			if c.SingleNodeName != "mig-1" {
				t.Errorf("expected SingleNodeName=mig-1 on 1-node class, got %q", c.SingleNodeName)
			}
		}
	})

	t.Run("single-mode MIG resolves profile and never mislabels as exclusive", func(t *testing.T) {
		node := makeNode("mig-single-1", map[string]string{
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-3g.40gb",
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.count":    "4",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingMIG || entries[0].MIGProfile != "3g.40gb" || entries[0].Unit != UnitMIGSlice {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		if entries[0].Product != "NVIDIA A100 SXM4 80GB" {
			t.Errorf("Product = %q, want cleaned base product", entries[0].Product)
		}
	})

	t.Run("HAMi vGPU parses physical count from node registration annotation", func(t *testing.T) {
		node := makeNode("hami-1", map[string]string{
			"nvidia.com/gpu.product": "NVIDIA-L40S",
		}, map[string]string{
			"hami.io/node-nvidia-register": "GPU-aaa,10,46068,100,NVIDIA-L40S,0,true:GPU-bbb,10,46068,100,NVIDIA-L40S,0,true:",
		}, map[string]string{"nvidia.com/vgpu": "20"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingHAMi || entries[0].Unit != UnitVGPU {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		phys, ok := NodePhysicalGPUs(node)
		if !ok || phys != 2 {
			t.Errorf("NodePhysicalGPUs = (%d, %v), want (2, true)", phys, ok)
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
	if !model.Discovered || len(model.Classes) != 1 || model.Classes[0].Unit != UnitDRADevice || *model.Classes[0].Allocatable.Value != 2 {
		t.Fatalf("expected populated DRA slice to establish discovery in dra_device unit, got %+v", model)
	}

	gpuDC := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "nvidia-gpu"},
			"spec": map[string]any{
				"selectors": []any{
					map[string]any{"cel": map[string]any{"expression": `device.driver == "gpu.nvidia.com"`}},
				},
			},
		},
	}
	gpuClaim := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"namespace": "ml", "name": "train-claim"},
			"spec": map[string]any{
				"devices": map[string]any{
					"requests": []any{
						map[string]any{"name": "gpu", "deviceClassName": "nvidia-gpu"},
					},
				},
			},
		},
	}
	model = BuildWorkspace(WorkspaceInput{
		NodesState:          SourceFull,
		PodsState:           SourceFull,
		DeviceClasses:       []*unstructured.Unstructured{gpuDC},
		ResourceClaims:      []*unstructured.Unstructured{gpuClaim},
		ResourceClaimsState: SourceFull,
	})
	if !model.Discovered {
		t.Fatalf("typed GPU ResourceClaim must establish discovery")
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
		KueueState:     SourceFull,
	})
	if !model.Discovered {
		t.Fatalf("Kueue Workload requesting GPUs must establish discovery")
	}
}

func TestDeniedNodesGracefulDegradation(t *testing.T) {
	pod := makePod("ml", "train-0", "gpu-node-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"})
	pending := makePod("ml", "train-1", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4"})

	model := BuildWorkspace(WorkspaceInput{
		NodesState:         SourceDenied,
		Pods:               []*corev1.Pod{pod, pending},
		PodsState:          SourcePartial,
		CapacityAccessible: false,
	})

	if !model.Discovered {
		t.Fatalf("expected discovery from readable GPU pods even when list nodes is denied")
	}
	if model.PhysicalInventory.Total.Certainty != CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
		t.Errorf("expected unknown physical inventory when nodes denied, got %+v", model.PhysicalInventory)
	}
	if len(model.Classes) != 1 {
		t.Fatalf("got %d classes, want 1", len(model.Classes))
	}
	c := model.Classes[0]
	if c.Product != "Unknown (no Node access)" || c.Allocatable.Certainty != CertaintyUnknown || c.Requested.Certainty != CertaintyLowerBound || *c.Requested.Value != 2 {
		t.Errorf("unexpected degraded class: %+v", c)
	}
	if model.Waiting.LinkTarget != "workloads" {
		t.Errorf("LinkTarget = %q, want workloads when capacity inaccessible", model.Waiting.LinkTarget)
	}
	if model.Waiting.PendingGPUPods.Certainty != CertaintyLowerBound || *model.Waiting.PendingGPUPods.Value != 1 {
		t.Errorf("PendingGPUPods = %+v, want lower_bound 1", model.Waiting.PendingGPUPods)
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
	if model.OnlyOtherAccelerators {
		t.Errorf("expected OnlyOtherAccelerators=false when GPU node present")
	}
	if model.PhysicalInventory.Total.Certainty != CertaintyExact || *model.PhysicalInventory.Total.Value != 8 {
		t.Errorf("Neuron devices must never be added to PhysicalInventory: %+v", model.PhysicalInventory)
	}
	if len(model.Classes) != 2 || model.Classes[0].Family != FamilyGPU || model.Classes[1].Family != FamilyAccelerator {
		t.Fatalf("expected GPU class first then Accelerator class: %+v", model.Classes)
	}
	if model.Classes[1].Unit != UnitNeuronDevice {
		t.Errorf("expected neuron_device unit, got %q", model.Classes[1].Unit)
	}
}

func TestAttentionCapAndProblemsFirstDevices(t *testing.T) {
	n1 := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
	n2 := makeNode("gpu-2", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, nil, map[string]string{"nvidia.com/gpu": "8"}, false)
	p1 := makePod("ml", "job-1", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"})

	issues := []AttentionItem{
		{ID: "i1", Severity: "medium", Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Warning 1"},
		{ID: "i2", Severity: "critical", Kind: "Node", Name: "gpu-2", Title: "Node NotReady"},
		{ID: "i3", Severity: "high", Kind: "Node", Name: "gpu-2", Title: "DiskPressure"},
		{ID: "i4", Severity: "medium", Kind: "Node", Name: "gpu-1", Title: "Notice 1"},
		{ID: "i5", Severity: "low", Kind: "Node", Name: "gpu-1", Title: "Notice 2"},
		{ID: "i6", Severity: "low", Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Notice 3"},
		{ID: "i7", Severity: "critical", Kind: "Node", Name: "cpu-node", Title: "Unrelated CPU node"},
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
