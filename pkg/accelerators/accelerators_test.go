package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
		if _, _, provable := NodePhysicalGPUCount(node); provable {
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
		phys, exact, provable := NodePhysicalGPUCount(node)
		if !provable || !exact || phys != 8 {
			t.Errorf("NodePhysicalGPUCount = (%d, %v, %v), want (8, true, true)", phys, exact, provable)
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
		phys, exact, provable := NodePhysicalGPUCount(node)
		if !provable || !exact || phys != 4 {
			t.Errorf("NodePhysicalGPUCount = (%d, %v, %v), want (4, true, true)", phys, exact, provable)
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

	t.Run("single-mode MIG resolves profile and never mislabels as exclusive or provable physical", func(t *testing.T) {
		node := makeNode("mig-single-1", map[string]string{
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-3g.40gb",
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.count":    "8",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingMIG || entries[0].MIGProfile != "3g.40gb" || entries[0].Unit != UnitMIGSlice {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		if entries[0].Product != "NVIDIA A100 SXM4 80GB" {
			t.Errorf("Product = %q, want cleaned base product", entries[0].Product)
		}
		if _, _, provable := NodePhysicalGPUCount(node); provable {
			t.Errorf("single-mode MIG nvidia.com/gpu.count counts slices, not physical cards; must be unprovable")
		}
	})

	t.Run("time-sliced MIG reports shares instead of dedicated MIG slices", func(t *testing.T) {
		node := makeNode("mig-ts-1", map[string]string{
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB",
			"nvidia.com/gpu.replicas": "2",
		}, nil, map[string]string{"nvidia.com/mig-3g.40gb.shared": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced || entries[0].Unit != UnitShare || entries[0].MIGProfile != "3g.40gb" || entries[0].SharingFactor != 2 {
			t.Fatalf("unexpected time-sliced MIG entries: %+v", entries)
		}
	})

	t.Run("whole-GPU time-slicing does not override an unshared MIG profile on the same node", func(t *testing.T) {
		node := makeNode("mig-mixed-ts", map[string]string{
			"nvidia.com/gpu.product":          "NVIDIA-A100-SXM4-80GB",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/mps.capable":          "true",
		}, nil, map[string]string{
			"nvidia.com/mig-3g.40gb": "2",
			"nvidia.com/gpu":         "4",
		}, true)
		entries := ClassifyNode(node)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %+v", entries)
		}
		for _, e := range entries {
			if e.ResourceKey == "nvidia.com/mig-3g.40gb" && (e.Sharing != SharingMIG || e.Unit != UnitMIGSlice) {
				t.Errorf("unshared MIG profile must stay SharingMIG, got %+v", e)
			}
			if e.ResourceKey == "nvidia.com/gpu" && e.Sharing != SharingTimeSliced {
				t.Errorf("explicit time-slicing must beat mps.capable=true on nvidia.com/gpu, got %+v", e)
			}
		}
	})

	t.Run("HAMi vGPU counts only physical GPU- UUIDs and ignores MIG- partitions", func(t *testing.T) {
		node := makeNode("hami-1", map[string]string{
			"nvidia.com/gpu.product": "NVIDIA-L40S",
		}, map[string]string{
			"hami.io/node-nvidia-register": "GPU-aaa,10,46068,100,NVIDIA-L40S,0,true:invalid-entry:MIG-bbb,10,20000,100,NVIDIA-L40S,0,true:GPU-ccc,10,46068,100,NVIDIA-L40S,0,true:",
		}, map[string]string{"nvidia.com/vgpu": "20"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingHAMi || entries[0].Unit != UnitVGPU {
			t.Fatalf("unexpected entries: %+v", entries)
		}
		phys, exact, provable := NodePhysicalGPUCount(node)
		if !provable || !exact || phys != 2 {
			t.Errorf("NodePhysicalGPUCount = (%d, %v, %v), want (2, true, true)", phys, exact, provable)
		}
	})

	t.Run("explicit time-slicing strategy takes precedence over mps.capable on shared key", func(t *testing.T) {
		node := makeNode("ts-1", map[string]string{
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/mps.capable":          "true",
			"nvidia.com/gpu.replicas":         "4",
		}, nil, map[string]string{"nvidia.com/gpu.shared": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced {
			t.Fatalf("expected explicit time-slicing precedence, got %+v", entries)
		}
	})

	t.Run("mps.capable alone never implies active MPS", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			labels map[string]string
			res    map[string]string
		}{
			{
				name: "replicas>1 with mps.capable=true",
				labels: map[string]string{
					"nvidia.com/mps.capable":  "true",
					"nvidia.com/gpu.replicas": "4",
					"nvidia.com/gpu.count":    "1",
				},
				res: map[string]string{"nvidia.com/gpu": "4"},
			},
			{
				name: "gpu.shared with mps.capable=true",
				labels: map[string]string{
					"nvidia.com/mps.capable":  "true",
					"nvidia.com/gpu.replicas": "4",
					"nvidia.com/gpu.count":    "1",
				},
				res: map[string]string{"nvidia.com/gpu.shared": "4"},
			},
			{
				name: "mig.shared with mps.capable=true",
				labels: map[string]string{
					"nvidia.com/mps.capable":  "true",
					"nvidia.com/gpu.replicas": "2",
				},
				res: map[string]string{"nvidia.com/mig-1g.10gb.shared": "4"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				node := makeNode("node-mps-cap", tc.labels, nil, tc.res, true)
				entries := ClassifyNode(node)
				if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced {
					t.Fatalf("%s: got %+v, want SharingTimeSliced", tc.name, entries)
				}
			})
		}
	})

	t.Run("shared product suffix, virtualCap>physicalCount, custom strategy, invalid replicas, and MIG MPS", func(t *testing.T) {
		cases := []struct {
			name    string
			labels  map[string]string
			res     map[string]string
			want    SharingMode
			wantMIG string
		}{
			{
				name: "product -SHARED suffix",
				labels: map[string]string{
					"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB-SHARED",
					"nvidia.com/gpu.count":   "1",
				},
				res:  map[string]string{"nvidia.com/gpu": "4"},
				want: SharingTimeSliced,
			},
			{
				name: "virtual capacity exceeds physical count",
				labels: map[string]string{
					"nvidia.com/gpu.count": "2",
				},
				res:  map[string]string{"nvidia.com/gpu": "8"},
				want: SharingTimeSliced,
			},
			{
				name: "custom unrecognized sharing strategy",
				labels: map[string]string{
					"nvidia.com/gpu.sharing-strategy": "custom-mux",
					"nvidia.com/gpu.count":            "1",
				},
				res:  map[string]string{"nvidia.com/gpu": "4"},
				want: SharingUnknown,
			},
			{
				name: "invalid replicas label",
				labels: map[string]string{
					"nvidia.com/gpu.replicas": "not-an-int",
					"nvidia.com/gpu.count":    "2",
				},
				res:  map[string]string{"nvidia.com/gpu": "2"},
				want: SharingUnknown,
			},
			{
				name: "per-profile MIG MPS",
				labels: map[string]string{
					"nvidia.com/mig-1g.10gb.sharing-strategy": "mps",
					"nvidia.com/mig-1g.10gb.replicas":         "2",
				},
				res:     map[string]string{"nvidia.com/mig-1g.10gb": "4"},
				want:    SharingMPS,
				wantMIG: "1g.10gb",
			},
			{
				name: "explicit node MPS strategy",
				labels: map[string]string{
					"nvidia.com/gpu.sharing-strategy": "mps",
					"nvidia.com/gpu.replicas":         "4",
					"nvidia.com/gpu.count":            "1",
				},
				res:  map[string]string{"nvidia.com/gpu": "4"},
				want: SharingMPS,
			},
			{
				name: "per-profile MIG product -SHARED suffix",
				labels: map[string]string{
					"nvidia.com/mig-1g.10gb.product": "NVIDIA-A100-SXM4-80GB-MIG-1g.10gb-SHARED",
				},
				res:     map[string]string{"nvidia.com/mig-1g.10gb": "4"},
				want:    SharingTimeSliced,
				wantMIG: "1g.10gb",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				node := makeNode("node-case", tc.labels, nil, tc.res, true)
				entries := ClassifyNode(node)
				if len(entries) != 1 || entries[0].Sharing != tc.want || entries[0].MIGProfile != tc.wantMIG {
					t.Fatalf("%s: got %+v, want sharing=%q mig=%q", tc.name, entries, tc.want, tc.wantMIG)
				}
			})
		}
	})

	t.Run("mig.strategy=single without -MIG- product stays exclusive and proves physical count", func(t *testing.T) {
		node := makeNode("t4-operator-default", map[string]string{
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.product":  "Tesla-T4",
			"nvidia.com/gpu.count":    "1",
		}, nil, map[string]string{"nvidia.com/gpu": "1"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingExclusive || entries[0].Unit != UnitGPU {
			t.Fatalf("unpartitioned GPU with default mig.strategy=single misclassified: %+v", entries)
		}
		phys, exact, provable := NodePhysicalGPUCount(node)
		if !provable || !exact || phys != 1 {
			t.Errorf("NodePhysicalGPUCount = (%d, %v, %v), want (1, true, true)", phys, exact, provable)
		}
	})

	t.Run("active single-mode MIG takes precedence over stale hami annotation and stays consistent across entrypoints", func(t *testing.T) {
		node := makeNode("mig-single-hami", map[string]string{
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-3g.40gb",
			"nvidia.com/gpu.count":    "8",
		}, map[string]string{
			"hami.io/node-handshake": "2026-01-01",
		}, map[string]string{"nvidia.com/gpu": "8"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingMIG || entries[0].MIGProfile != "3g.40gb" || entries[0].Unit != UnitMIGSlice {
			t.Fatalf("ClassifyNode single-mode MIG = %+v, want SharingMIG 3g.40gb", entries)
		}
		gpuRes := ClassifyNodeGPUSharing(node, "", false)
		if gpuRes.Mode != SharingMIG || gpuRes.Shared || !gpuRes.MIG || gpuRes.MIGProfile != "3g.40gb" {
			t.Fatalf("ClassifyNodeGPUSharing single-mode MIG = %+v, want SharingMIG 3g.40gb", gpuRes)
		}
	})

	t.Run("disagreeing MIG profiles without DCGM profile fail closed to unknown shared", func(t *testing.T) {
		node := makeNode("mig-mixed-profiles", map[string]string{
			"nvidia.com/mig-1g.10gb.replicas": "2",
		}, nil, map[string]string{
			"nvidia.com/mig-1g.10gb": "4",
			"nvidia.com/mig-3g.40gb": "2",
		}, true)
		res := ClassifyNodeGPUSharing(node, "", true)
		if res.Mode != SharingUnknown || !res.Shared || !res.MIG {
			t.Fatalf("disagreeing MIG profiles without profile label = %+v, want SharingUnknown + Shared=true + MIG=true", res)
		}
	})

	t.Run("single-mode MIG with renamed nvidia.com/gpu.shared preserves MIG profile", func(t *testing.T) {
		node := makeNode("mig-single-shared", map[string]string{
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-3g.40gb",
			"nvidia.com/gpu.replicas": "2",
		}, nil, map[string]string{"nvidia.com/gpu.shared": "16"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced || entries[0].MIGProfile != "3g.40gb" || entries[0].Unit != UnitShare || entries[0].SharingFactor != 2 {
			t.Fatalf("ClassifyNode single-mode MIG gpu.shared = %+v, want SharingTimeSliced 3g.40gb UnitShare 2x", entries)
		}
		gpuRes := ClassifyNodeGPUSharing(node, "", false)
		if gpuRes.Mode != SharingTimeSliced || !gpuRes.Shared || !gpuRes.MIG || gpuRes.MIGProfile != "3g.40gb" {
			t.Fatalf("ClassifyNodeGPUSharing single-mode MIG gpu.shared = %+v, want SharingTimeSliced 3g.40gb", gpuRes)
		}
	})

	t.Run("unmatched DCGM MIG profile falls back to node MIG candidates and stays shared", func(t *testing.T) {
		node := makeNode("mig-profile-mismatch", nil, nil, map[string]string{
			"nvidia.com/mig-7g.80gb.shared": "4",
		}, true)
		res := ClassifyNodeGPUSharing(node, "7g.79gb", true)
		if res.Mode != SharingTimeSliced || !res.Shared || !res.MIG {
			t.Fatalf("unmatched DCGM profile against shared 7g.80gb = %+v, want SharingTimeSliced + Shared=true + MIG=true", res)
		}

		// With disagreeing candidates, unmatched DCGM profile fails closed to unknown+shared.
		mixed := makeNode("mig-profile-mismatch-mixed", nil, nil, map[string]string{
			"nvidia.com/mig-7g.80gb.shared": "4",
			"nvidia.com/mig-1g.10gb":        "2",
		}, true)
		mixedRes := ClassifyNodeGPUSharing(mixed, "7g.79gb", true)
		if mixedRes.Mode != SharingUnknown || !mixedRes.Shared || !mixedRes.MIG {
			t.Fatalf("unmatched DCGM profile against mixed MIG candidates = %+v, want SharingUnknown + Shared=true + MIG=true", mixedRes)
		}

		// Stale label-only MIG profile must not bypass advertised shared capacity.
		staleLabel := makeNode("mig-stale-label-mismatch", map[string]string{
			"nvidia.com/mig-7g.79gb.replicas": "1",
		}, nil, map[string]string{
			"nvidia.com/mig-7g.80gb.shared": "4",
		}, true)
		staleRes := ClassifyNodeGPUSharing(staleLabel, "7g.79gb", true)
		if staleRes.Mode != SharingTimeSliced || !staleRes.Shared || !staleRes.MIG || staleRes.MIGProfile != "7g.79gb" {
			t.Fatalf("stale label-only MIG profile bypassed advertised shared key: %+v", staleRes)
		}
	})

	t.Run("heterogeneous node with gpu.replicas=1 and capacity > gpu.count stays unknown+shared and withholds physical count", func(t *testing.T) {
		node := makeNode("hetero-node", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, map[string]string{"nvidia.com/gpu": "2"}, true)
		entries := ClassifyNode(node)
		if len(entries) != 1 || entries[0].Sharing != SharingUnknown || entries[0].Unit != UnitGPU {
			t.Fatalf("heterogeneous node = %+v, want SharingUnknown/UnitGPU", entries)
		}
		gpuRes := ClassifyNodeGPUSharing(node, "", false)
		if gpuRes.Mode != SharingUnknown || !gpuRes.Shared {
			t.Fatalf("heterogeneous node ClassifyNodeGPUSharing = %+v, want SharingUnknown + Shared=true", gpuRes)
		}
		phys, exact, provable := NodePhysicalGPUCount(node)
		if provable || exact || phys != 0 {
			t.Fatalf("NodePhysicalGPUCount on heterogeneous node = (%d, %v, %v), want (0, false, false)", phys, exact, provable)
		}

		// Heterogeneous node with time-sliced L4 (gpu=4, replicas=4, gpu.count=1) + A100 MIG must also withhold physical count.
		heteroMixed := makeNode("hetero-l4-a100-mig", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
		}, nil, map[string]string{
			"nvidia.com/gpu":         "4",
			"nvidia.com/mig-1g.10gb": "7",
		}, true)
		phys, exact, provable = NodePhysicalGPUCount(heteroMixed)
		if provable || exact || phys != 0 {
			t.Fatalf("NodePhysicalGPUCount on heterogeneous L4+A100-MIG node = (%d, %v, %v), want (0, false, false)", phys, exact, provable)
		}
	})

	t.Run("generic hami handshake does not override explicit NVIDIA sharing, while strong HAMi conflict fails closed", func(t *testing.T) {
		staleHandshake := makeNode("gpu-shared-stale-hami", map[string]string{
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/gpu.replicas":         "4",
		}, map[string]string{
			"hami.io/node-handshake": "2026-01-01",
		}, map[string]string{"nvidia.com/gpu.shared": "4"}, true)
		entries := ClassifyNode(staleHandshake)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced || entries[0].Unit != UnitShare || entries[0].SharingFactor != 4 {
			t.Fatalf("stale hami handshake overrode explicit time-slicing: %+v", entries)
		}
		gpuRes := ClassifyNodeGPUSharing(staleHandshake, "", false)
		if gpuRes.Mode != SharingTimeSliced || !gpuRes.Shared {
			t.Fatalf("ClassifyNodeGPUSharing stale hami handshake = %+v, want SharingTimeSliced + Shared=true", gpuRes)
		}

		strongConflict := makeNode("gpu-shared-strong-hami-conflict", map[string]string{
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/gpu.replicas":         "4",
		}, map[string]string{
			"hami.io/node-nvidia-register": `[{"id":"GPU-aaa","count":10,"devmem":16384}]`,
		}, map[string]string{"nvidia.com/gpu.shared": "4"}, true)
		conflictRes := ClassifyNodeGPUSharing(strongConflict, "", false)
		if conflictRes.Mode != SharingUnknown || !conflictRes.Shared {
			t.Fatalf("strong HAMi + explicit time-slicing conflict = %+v, want SharingUnknown + Shared=true", conflictRes)
		}
	})

	t.Run("HAMi JSON registration format counts unique physical GPUs and skips MIG partitions", func(t *testing.T) {
		node := makeNode("hami-json", nil, map[string]string{
			"hami.io/node-nvidia-register": `[{"id":"GPU-aaa","count":10,"devmem":16384},{"id":"GPU-bbb","count":10,"devmem":16384},{"id":"GPU-aaa","count":10,"devmem":16384},{"id":"MIG-ccc","count":5,"devmem":4096}]`,
		}, map[string]string{"nvidia.com/gpu": "20"}, true)
		phys, exact, provable := NodePhysicalGPUCount(node)
		if !provable || !exact || phys != 2 {
			t.Fatalf("HAMi JSON NodePhysicalGPUCount = (%d, %v, %v), want (2, true, true)", phys, exact, provable)
		}

		migOnly := makeNode("hami-json-mig-only", nil, map[string]string{
			"hami.io/node-nvidia-register": `[{"id":"MIG-aaa","count":5,"devmem":4096}]`,
		}, map[string]string{"nvidia.com/gpu": "5"}, true)
		phys, exact, provable = NodePhysicalGPUCount(migOnly)
		if provable || exact || phys != 0 {
			t.Fatalf("HAMi JSON MIG-only NodePhysicalGPUCount = (%d, %v, %v), want (0, false, false)", phys, exact, provable)
		}
	})

	t.Run("single-mode MIG gpu.shared with invalid replicas fails closed with UnitShare", func(t *testing.T) {
		node := makeNode("mig-single-bad-replicas", map[string]string{
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-3g.40gb",
			"nvidia.com/gpu.replicas": "bogus",
		}, nil, map[string]string{"nvidia.com/gpu.shared": "16"}, true)
		res := classifyNodeResourceSharing(node, "nvidia.com/gpu.shared")
		if res.Mode != SharingUnknown || !res.Shared || !res.MIG || res.Unit != UnitShare {
			t.Fatalf("single-mode MIG bad replicas = %+v, want SharingUnknown + Shared=true + MIG=true + UnitShare", res)
		}
	})

	t.Run("nil node with MIG labels stays unknown", func(t *testing.T) {
		res := ClassifyNodeGPUSharing(nil, "1g.10gb", true)
		if res.Mode != SharingUnknown || res.Shared || !res.MIG || res.MIGProfile != "1g.10gb" {
			t.Fatalf("nil node MIG = %+v, want SharingUnknown + Shared=false + MIG=true", res)
		}
	})

	t.Run("GKE managed GPU sharing and MIG labels classify accurately and prove physical count", func(t *testing.T) {
		tsNode := makeNode("gke-time-sharing", map[string]string{
			"cloud.google.com/gke-accelerator":                "nvidia-l4",
			"cloud.google.com/gke-gpu-sharing-strategy":       "time-sharing",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "4",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		entries := ClassifyNode(tsNode)
		if len(entries) != 1 || entries[0].Sharing != SharingTimeSliced || entries[0].SharingFactor != 4 || entries[0].Unit != UnitShare {
			t.Fatalf("GKE time-sharing = %+v, want SharingTimeSliced 4x UnitShare", entries)
		}
		if phys, exact, provable := NodePhysicalGPUCount(tsNode); !provable || !exact || phys != 2 {
			t.Fatalf("GKE time-sharing NodePhysicalGPUCount = (%d, %v, %v), want (2, true, true)", phys, exact, provable)
		}

		mpsNode := makeNode("gke-mps", map[string]string{
			"cloud.google.com/gke-accelerator":                "nvidia-h100-80gb",
			"cloud.google.com/gke-gpu-sharing-strategy":       "mps",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "8",
		}, nil, map[string]string{"nvidia.com/gpu": "16"}, true)
		entries = ClassifyNode(mpsNode)
		if len(entries) != 1 || entries[0].Sharing != SharingMPS || entries[0].SharingFactor != 8 || entries[0].Unit != UnitShare {
			t.Fatalf("GKE MPS = %+v, want SharingMPS 8x UnitShare", entries)
		}

		migNode := makeNode("gke-mig", map[string]string{
			"cloud.google.com/gke-accelerator":        "nvidia-tesla-a100",
			"cloud.google.com/gke-gpu-partition-size": "1g.5gb",
		}, nil, map[string]string{"nvidia.com/gpu": "7"}, true)
		entries = ClassifyNode(migNode)
		if len(entries) != 1 || entries[0].Sharing != SharingMIG || entries[0].MIGProfile != "1g.5gb" || entries[0].Unit != UnitMIGSlice {
			t.Fatalf("GKE MIG = %+v, want SharingMIG 1g.5gb UnitMIGSlice", entries)
		}
		if phys, exact, provable := NodePhysicalGPUCount(migNode); provable || exact || phys != 0 {
			t.Fatalf("GKE MIG NodePhysicalGPUCount = (%d, %v, %v), want unprovable (0, false, false)", phys, exact, provable)
		}
	})

	t.Run("GFD v0.20.2 replicas=0 with sharing-strategy=none on all-MIG node stays unshared MIG and -MIG-INVALID is rejected", func(t *testing.T) {
		allMIG := makeNode("gfd-all-mig-zero-replicas", map[string]string{
			"nvidia.com/gpu.count":            "4",
			"nvidia.com/gpu.replicas":         "0",
			"nvidia.com/gpu.sharing-strategy": "none",
		}, nil, map[string]string{"nvidia.com/mig-1g.10gb": "28"}, true)
		entries := ClassifyNode(allMIG)
		if len(entries) != 1 || entries[0].Sharing != SharingMIG || entries[0].MIGProfile != "1g.10gb" || entries[0].Unit != UnitMIGSlice {
			t.Fatalf("GFD all-MIG with replicas=0 & strategy=none = %+v, want SharingMIG 1g.10gb", entries)
		}
		gpuRes := ClassifyNodeGPUSharing(allMIG, "1g.10gb", true)
		if gpuRes.Mode != SharingMIG || gpuRes.Shared || !gpuRes.MIG {
			t.Fatalf("ClassifyNodeGPUSharing all-MIG replicas=0 = %+v, want SharingMIG unshared", gpuRes)
		}

		invalidMIG := makeNode("gfd-mig-invalid", map[string]string{
			"nvidia.com/mig.strategy": "single",
			"nvidia.com/gpu.product":  "NVIDIA-A100-SXM4-80GB-MIG-INVALID",
			"nvidia.com/gpu.count":    "0",
			"nvidia.com/gpu.replicas": "0",
		}, nil, map[string]string{"nvidia.com/gpu": "1"}, true)
		if IsSingleModeMIG(invalidMIG) {
			t.Fatalf("IsSingleModeMIG must reject -MIG-INVALID sentinel")
		}
		entries = ClassifyNode(invalidMIG)
		if len(entries) != 1 || entries[0].Sharing != SharingUnknown || entries[0].MIGProfile != "" {
			t.Fatalf("-MIG-INVALID node = %+v, want SharingUnknown with empty MIGProfile", entries)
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
	if model.PhysicalInventory.Total.Certainty != CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
		t.Errorf("expected unknown physical inventory when nodes denied, got %+v", model.PhysicalInventory)
	}
	if model.PhysicalInventory.ProvableNodes != nil || model.PhysicalInventory.ObservedGPUNodes != nil {
		t.Errorf("expected omitted node tallies when nodes denied, got %+v", model.PhysicalInventory)
	}
	if len(model.Classes) != 1 {
		t.Fatalf("got %d classes, want 1", len(model.Classes))
	}
	c := model.Classes[0]
	if c.Product != "Unknown (no Node access)" || c.Allocatable.Certainty != CertaintyUnknown || c.Requested.Certainty != CertaintyLowerBound || *c.Requested.Value != 2 {
		t.Errorf("unexpected degraded class: %+v", c)
	}
	if model.Waiting.UnscheduledGPUPods.Certainty != CertaintyLowerBound || *model.Waiting.UnscheduledGPUPods.Value != 1 {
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
		{ID: "i1", Severity: issuesapi.SeverityWarning, Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Warning 1"},
		{ID: "i2", Severity: issuesapi.SeverityCritical, Kind: "Node", Name: "gpu-2", Title: "Node NotReady"},
		{ID: "i3", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-2", Title: "DiskPressure"},
		{ID: "i4", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-1", Title: "Notice 1"},
		{ID: "i5", Severity: issuesapi.SeverityWarning, Kind: "Node", Name: "gpu-1", Title: "Notice 2"},
		{ID: "i6", Severity: issuesapi.SeverityWarning, Kind: "Pod", Namespace: "ml", Name: "job-1", Title: "Notice 3"},
		{ID: "i7", Severity: issuesapi.SeverityCritical, Kind: "Node", Name: "cpu-node", Title: "Unrelated CPU node"},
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
		if IsGPUDRADriver("compute-domain.nvidia.com") {
			t.Fatalf("compute-domain.nvidia.com must not be classified as a GPU DRA driver")
		}
	})

	t.Run("stale DRA generation with GPU devices does not trigger HasGPUEvidence when winning generation is empty", func(t *testing.T) {
		stale := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "pool-gen1"},
				"spec": map[string]any{
					"driver":   "gpu.nvidia.com",
					"nodeName": "dra-node-1",
					"pool":     map[string]any{"name": "dra-node-1", "generation": int64(1), "resourceSliceCount": int64(1)},
					"devices":  []any{map[string]any{"name": "gpu-0"}},
				},
			},
		}
		winningEmpty := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "pool-gen2"},
				"spec": map[string]any{
					"driver":   "gpu.nvidia.com",
					"nodeName": "dra-node-1",
					"pool":     map[string]any{"name": "dra-node-1", "generation": int64(2), "resourceSliceCount": int64(1)},
					"devices":  []any{},
				},
			},
		}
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
		poolSlice := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "shared-pool-0"},
				"spec": map[string]any{
					"driver": "gpu.nvidia.com",
					"pool":   map[string]any{"name": "fabric-pool-a", "generation": int64(1), "resourceSliceCount": int64(2)},
					"devices": []any{
						map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
					},
				},
			},
		}
		nonGPUPeer := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "shared-pool-1"},
				"spec": map[string]any{
					"driver": "gpu.nvidia.com",
					"pool":   map[string]any{"name": "fabric-pool-a", "generation": int64(1), "resourceSliceCount": int64(2)},
					"devices": []any{
						map[string]any{"name": "mig-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "mig"}}}},
					},
				},
			},
		}
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{poolSlice, nonGPUPeer},
			ResourceSlicesState: SourceFull,
		})
		if model.PhysicalInventory.Total.Certainty != CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
			t.Fatalf("unnamed DRA pool must not produce exact 0 physical inventory, got %+v", model.PhysicalInventory)
		}
		if len(model.Classes) != 1 || model.Classes[0].Allocatable.Certainty != CertaintyExact {
			t.Fatalf("zero-GPU peer slice should satisfy pool resourceSliceCount=2 for exact certainty, got %+v", model.Classes)
		}
		if len(model.Devices) != 1 || model.Devices[0].NodeName != "" || model.Devices[0].PoolName != "fabric-pool-a" {
			t.Fatalf("expected empty nodeName + poolName=fabric-pool-a, got %+v", model.Devices)
		}
	})

	t.Run("DRA pool generation dedupe, incomplete pool certainty, and DRA-only physical inventory unknown", func(t *testing.T) {
		stale := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "slice-gen1"},
				"spec": map[string]any{
					"driver":   "gpu.nvidia.com",
					"nodeName": "dra-node-1",
					"pool":     map[string]any{"name": "dra-node-1", "generation": int64(1), "resourceSliceCount": int64(1)},
					"devices": []any{
						map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
						map[string]any{"name": "gpu-1", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-B200"}}}},
					},
				},
			},
		}
		latest := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"name": "slice-gen2-a"},
				"spec": map[string]any{
					"driver":   "gpu.nvidia.com",
					"nodeName": "dra-node-1",
					"pool":     map[string]any{"name": "dra-node-1", "generation": int64(2), "resourceSliceCount": int64(2)},
					"devices": []any{
						map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
						map[string]any{"name": "mig-0", "basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "mig"}, "productName": map[string]any{"string": "NVIDIA-B200"}}}},
					},
				},
			},
		}
		model := BuildWorkspace(WorkspaceInput{
			NodesState:          SourceFull,
			PodsState:           SourceFull,
			ResourceSlices:      []*unstructured.Unstructured{stale, latest},
			ResourceSlicesState: SourceFull,
		})
		if len(model.Classes) != 1 {
			t.Fatalf("expected 1 DRA class, got %+v", model.Classes)
		}
		c := model.Classes[0]
		if c.Allocatable.Value == nil || *c.Allocatable.Value != 1 {
			t.Fatalf("expected stale gen1 skipped and non-gpu type filtered leaving 1 device, got %+v", c.Allocatable)
		}
		if c.Allocatable.Certainty != CertaintyLowerBound {
			t.Errorf("incomplete pool (1 of 2 slices observed) should be lower_bound, got %q", c.Allocatable.Certainty)
		}
		if model.PhysicalInventory.Total.Certainty != CertaintyUnknown || model.PhysicalInventory.Total.Value != nil {
			t.Errorf("DRA-only node must report unknown physical inventory (never exact 0), got %+v", model.PhysicalInventory)
		}
		if len(model.Devices) != 1 || model.Devices[0].ID != "dra/slice-gen2-a" {
			t.Errorf("expected unique dra/<sliceName> device row, got %+v", model.Devices)
		}
	})
}

func TestDiscoveryBoundariesAndDeniedMultiPod(t *testing.T) {
	t.Run("terminal GPU pods and finished Kueue workloads do not establish discovery", func(t *testing.T) {
		donePod := makePod("ml", "done-job", "gpu-1", corev1.PodSucceeded, map[string]string{"nvidia.com/gpu": "1"})
		failedPod := makePod("ml", "fail-job", "gpu-1", corev1.PodFailed, map[string]string{"nvidia.com/gpu": "1"})
		finishedKueue := &unstructured.Unstructured{
			Object: map[string]any{
				"metadata": map[string]any{"namespace": "ml", "name": "done-wl"},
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
			if c.ResourceKey == "amd.com/gpu" && c.Requested.Certainty != CertaintyUnknown {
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
		if count, exact, provable := NodePhysicalGPUCount(mixed); !provable || exact || count != 4 {
			t.Fatalf("NodePhysicalGPUCount must return lower-bound subtotal (4, false, true) on mixed NVIDIA+AMD node, got count=%d exact=%v provable=%v", count, exact, provable)
		}
		model := BuildWorkspace(WorkspaceInput{
			Nodes:      []*corev1.Node{mixed},
			NodesState: SourceFull,
			PodsState:  SourceFull,
		})
		if model.PhysicalInventory.Total.Certainty != CertaintyLowerBound {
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
		if model.PhysicalInventory.Total.Certainty == CertaintyExact {
			t.Fatalf("denied ResourceSlices must never yield exact physical total, got %+v", model.PhysicalInventory.Total)
		}
	})
}

func TestAttentionDeduplicatesCanonicalIssueIDs(t *testing.T) {
	node := makeNode("gpu-1", map[string]string{"nvidia.com/gpu.count": "4"}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
	pods := make([]*corev1.Pod, 0, 6)
	issues := make([]AttentionItem, 0, 6)
	for i := 0; i < 5; i++ {
		name := "worker-" + string(rune('a'+i))
		pods = append(pods, makePod("ml", name, "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}))
		issues = append(issues, AttentionItem{
			ID:        "same-canonical-id",
			Severity:  "warning",
			Reason:    "OOMKilled",
			Title:     "Container OOMKilled",
			Kind:      "Pod",
			Namespace: "ml",
			Name:      name,
			Category:  AttentionWorkload,
		})
	}
	issues = append(issues, AttentionItem{
		ID:       "node-issue-1",
		Severity: "critical",
		Reason:   "NodeNotReady",
		Title:    "Node gpu-1 is NotReady",
		Kind:     "Node",
		Name:     "gpu-1",
		Category: AttentionDevice,
	})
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
		a := NodeAcceleratorEntry{Family: FamilyGPU, Vendor: "lab", Product: "GPU", Sharing: SharingUnknown, ResourceKey: "lab-east.example/gpu"}
		b := NodeAcceleratorEntry{Family: FamilyGPU, Vendor: "lab", Product: "GPU", Sharing: SharingUnknown, ResourceKey: "lab--east.example/gpu"}
		if a.ClassID() == b.ClassID() {
			t.Fatalf("distinct resource keys must not produce identical ClassID: %q", a.ClassID())
		}
		share := NodeAcceleratorEntry{Family: FamilyGPU, Vendor: "NVIDIA", Product: "NVIDIA A100", Sharing: SharingUnknown, ResourceKey: "nvidia.com/mig-1g.10gb", Unit: UnitShare}
		migSlice := NodeAcceleratorEntry{Family: FamilyGPU, Vendor: "NVIDIA", Product: "NVIDIA A100", Sharing: SharingUnknown, ResourceKey: "nvidia.com/mig-1g.10gb", Unit: UnitMIGSlice}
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
		if byDriver := PodGPUClaimDrivers(draPod, claimDrivers); byDriver["gpu.nvidia.com"] != 2 {
			t.Fatalf("expected 2 distinct GPU claims for gpu.nvidia.com, got %+v", byDriver)
		}

		neuronPod := makePod("ml", "neuron-pod", "inf2-1", corev1.PodRunning, map[string]string{"aws.amazon.com/neuron": "1"})
		model := BuildWorkspace(WorkspaceInput{
			NodesState:     SourceFull,
			Pods:           []*corev1.Pod{draPod, neuronPod},
			PodsState:      SourceFull,
			ResourceClaims: []*unstructured.Unstructured{claimDirect, claimTemplate},
			Issues: []AttentionItem{
				{ID: "dra-iss", Severity: issuesapi.SeverityWarning, Reason: "Unschedulable", Title: "DRA pending", Kind: "Pod", Namespace: "ml", Name: "dra-trainer"},
				{ID: "neuron-iss", Severity: issuesapi.SeverityCritical, Reason: "OOMKilled", Title: "Neuron OOM", Kind: "Pod", Namespace: "ml", Name: "neuron-pod"},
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
		if model.PhysicalInventory.Total.Certainty != CertaintyLowerBound {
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
		if model.Classes[0].Nodes.Certainty != CertaintyLowerBound {
			t.Errorf("synthesized class for deleted/missing node must report lower_bound nodes certainty, got %+v", model.Classes[0].Nodes)
		}
		if model.Waiting.UnscheduledGPUPods.Certainty != CertaintyLowerBound {
			t.Errorf("syncing ResourceClaims must downgrade waiting.unscheduledGpuPods to lower_bound, got %+v", model.Waiting.UnscheduledGPUPods)
		}
	})
}

func TestNodePhysicalGPUCount_GKEAndDegradedSharedNode(t *testing.T) {
	t.Run("gke_degraded_shared_node_uses_capacity_not_allocatable", func(t *testing.T) {
		n := makeNode("gke-degraded", map[string]string{
			"cloud.google.com/gke-gpu-sharing-strategy":       "time-sharing",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "8",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		n.Status.Capacity = corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("16")}
		count, exact, provable := NodePhysicalGPUCount(n)
		if !provable || !exact || count != 2 {
			t.Fatalf("degraded 2-GPU GKE shared node (cap=16, alloc=8, clients=8) = (%d, exact=%v, provable=%v), want (2, true, true)", count, exact, provable)
		}
	})

	t.Run("gke_accelerator_count_covers_shared_and_single_mode_mig", func(t *testing.T) {
		migNode := makeNode("gke-mig-2gpu", map[string]string{
			"cloud.google.com/gke-accelerator":        "nvidia-tesla-a100",
			"cloud.google.com/gke-accelerator-count":  "2",
			"cloud.google.com/gke-gpu-partition-size": "1g.5gb",
		}, nil, map[string]string{"nvidia.com/gpu": "14"}, true)
		count, exact, provable := NodePhysicalGPUCount(migNode)
		if !provable || !exact || count != 2 {
			t.Fatalf("GKE 2-GPU MIG node = (%d, exact=%v, provable=%v), want (2, true, true)", count, exact, provable)
		}

		sharedNode := makeNode("gke-shared-2gpu", map[string]string{
			"cloud.google.com/gke-accelerator-count":          "2",
			"cloud.google.com/gke-gpu-sharing-strategy":       "mps",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "4",
		}, nil, map[string]string{"nvidia.com/gpu": "4"}, true)
		sharedNode.Status.Capacity = corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8")}
		count, exact, provable = NodePhysicalGPUCount(sharedNode)
		if !provable || !exact || count != 2 {
			t.Fatalf("GKE 2-GPU MPS node = (%d, exact=%v, provable=%v), want (2, true, true)", count, exact, provable)
		}

		// Coexisting GFD nvidia.com/gpu.replicas="1" must not invalidate an
		// explicit GKE hardware count validated by gke-max-shared-clients-per-gpu.
		gkeWithGFD := makeNode("gke-ts-gfd", map[string]string{
			"cloud.google.com/gke-accelerator-count":          "1",
			"cloud.google.com/gke-gpu-sharing-strategy":       "time-sharing",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "8",
			"nvidia.com/gpu.replicas":                         "1",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		count, exact, provable = NodePhysicalGPUCount(gkeWithGFD)
		if !provable || !exact || count != 1 {
			t.Fatalf("GKE 1-GPU time-sharing with GFD replicas=1 = (%d, exact=%v, provable=%v), want (1, true, true)", count, exact, provable)
		}

		// Without gke-accelerator-count, disagreeing gke-max-shared-clients-per-gpu=8
		// and nvidia.com/gpu.replicas=1 must fail closed rather than dividing 8/1 = 8.
		gkeDisagreeingFactors := makeNode("gke-ts-gfd-no-count", map[string]string{
			"cloud.google.com/gke-gpu-sharing-strategy":       "time-sharing",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "8",
			"nvidia.com/gpu.replicas":                         "1",
		}, nil, map[string]string{"nvidia.com/gpu": "8"}, true)
		if c, exact, ok := NodePhysicalGPUCount(gkeDisagreeingFactors); ok || exact || c != 0 {
			t.Fatalf("GKE node with disagreeing max-shared-clients=8 and gpu.replicas=1 without gke-accelerator-count must fail closed, got (%d, exact=%v, provable=%v)", c, exact, ok)
		}

		// Explicit conflicting GKE hardware count must fail closed rather than
		// falling through to slot-division.
		gkeConflict := makeNode("gke-conflict", map[string]string{
			"cloud.google.com/gke-accelerator-count":          "1",
			"cloud.google.com/gke-gpu-sharing-strategy":       "time-sharing",
			"cloud.google.com/gke-max-shared-clients-per-gpu": "8",
		}, nil, map[string]string{"nvidia.com/gpu": "16"}, true)
		if c, _, ok := NodePhysicalGPUCount(gkeConflict); ok || c != 0 {
			t.Fatalf("conflicting GKE hardware count (1 vs 16 slots / 8) must fail closed, got (%d, provable=%v)", c, ok)
		}

		// Conflicting GKE vs GFD physical counts outside single-mode MIG must
		// fail closed (matching sharing.go), while single-mode MIG still trusts
		// gke-accelerator-count when GFD gpu.count reports slice count.
		gkeVsGFDConflict := makeNode("gke-gfd-conflict", map[string]string{
			"cloud.google.com/gke-accelerator-count": "1",
			"nvidia.com/gpu.count":                   "2",
		}, nil, map[string]string{"nvidia.com/gpu": "2"}, true)
		if c, exact, ok := NodePhysicalGPUCount(gkeVsGFDConflict); ok || exact || c != 0 {
			t.Fatalf("conflicting gke-accelerator-count=1 vs gpu.count=2 must fail closed, got (%d, exact=%v, provable=%v)", c, exact, ok)
		}
		gkeSingleMIGWithGFDSlices := makeNode("gke-mig-gfd-slices", map[string]string{
			"cloud.google.com/gke-accelerator-count":  "2",
			"cloud.google.com/gke-gpu-partition-size": "1g.5gb",
			"nvidia.com/gpu.count":                    "14",
		}, nil, map[string]string{"nvidia.com/gpu": "14"}, true)
		if c, exact, ok := NodePhysicalGPUCount(gkeSingleMIGWithGFDSlices); !ok || !exact || c != 2 {
			t.Fatalf("GKE single-mode MIG with GFD slice gpu.count=14 = (%d, exact=%v, provable=%v), want (2, true, true)", c, exact, ok)
		}

		// Stale 1-card HAMi registration must fail closed when explicit NVIDIA
		// or GKE hardware counts / sharing replicas prove 2 physical cards, so
		// DCGM never uses the single-card co-residency shortcut.
		staleHAMi := makeNode("stale-hami", map[string]string{
			"nvidia.com/gpu.count":    "2",
			"nvidia.com/gpu.replicas": "4",
		}, map[string]string{
			"hami.io/node-nvidia-register": `[{"id":"GPU-stale-0","count":10}]`,
		}, map[string]string{"nvidia.com/gpu": "8"}, true)
		if c, _, ok := NodePhysicalGPUCount(staleHAMi); ok || c != 0 {
			t.Fatalf("stale 1-card HAMi on 2-card node must fail closed, got (%d, provable=%v)", c, ok)
		}

		// Valid 1-card HAMi node with coexisting GFD gpu.count=1 and replicas=1
		// (where capacity=10 reflects HAMi virtual slots) still proves 1 card.
		validHAMi := makeNode("valid-hami", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, map[string]string{
			"hami.io/node-nvidia-register": `[{"id":"GPU-live-0","count":10}]`,
		}, map[string]string{"nvidia.com/gpu": "10"}, true)
		if c, exact, ok := NodePhysicalGPUCount(validHAMi); !ok || !exact || c != 1 {
			t.Fatalf("valid 1-card HAMi node = (%d, exact=%v, provable=%v), want (1, true, true)", c, exact, ok)
		}

		// Exclusive GKE GPU node with gke-accelerator-count and no sharing labels
		// classifies as SharingExclusive (unifying sharing.go and classify.go).
		gkeExclusive := makeNode("gke-excl", map[string]string{
			"cloud.google.com/gke-accelerator":       "nvidia-l4",
			"cloud.google.com/gke-accelerator-count": "2",
		}, nil, map[string]string{"nvidia.com/gpu": "2"}, true)
		if res := ClassifyNodeGPUSharing(gkeExclusive, "", false); res.Mode != SharingExclusive || res.Shared || res.SharingFactor != 1 {
			t.Fatalf("exclusive GKE GPU node = %+v, want SharingExclusive/Shared=false/factor=1", res)
		}
	})

	t.Run("all_mig_node_with_stale_hami_hint_stays_mig_in_telemetry", func(t *testing.T) {
		allMIGStaleHAMi := makeNode("mig-stale-hami", map[string]string{
			"nvidia.com/gpu.count": "1",
		}, map[string]string{
			"hami.io/node-handshake": "2026-01-01",
		}, map[string]string{
			"nvidia.com/mig-1g.10gb": "7",
		}, true)
		if res := ClassifyNodeGPUSharing(allMIGStaleHAMi, "", false); res.Mode != SharingMIG || res.Shared || !res.MIG {
			t.Fatalf("all-MIG node with stale hami.io/node-handshake = %+v, want SharingMIG/Shared=false/MIG=true", res)
		}
	})

	t.Run("dcgm_mig_prefix_profile_matches_dedicated_slice_on_mixed_mig_node", func(t *testing.T) {
		mixedMIG := makeNode("mig-prefix-node", map[string]string{
			"nvidia.com/mig.strategy": "mixed",
		}, nil, map[string]string{
			"nvidia.com/mig-2g.20gb":        "1",
			"nvidia.com/mig-1g.10gb.shared": "4",
		}, true)
		res := ClassifyNodeGPUSharing(mixedMIG, "MIG 2g.20gb", true)
		if res.Mode != SharingMIG || res.Shared || !res.MIG || res.MIGProfile != "2g.20gb" {
			t.Fatalf("DCGM 'MIG 2g.20gb' on mixed MIG node = %+v, want SharingMIG/Shared=false/2g.20gb", res)
		}
	})
}
