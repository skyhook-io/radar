package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
