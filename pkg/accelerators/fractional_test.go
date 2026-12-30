package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodFractionalGPURequests_KAI(t *testing.T) {
	t.Run("gpu-fraction with num-devices and queue label", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "kai-frac",
				Labels: map[string]string{
					LabelKAIQueue: "team-a",
				},
				Annotations: map[string]string{
					AnnotationKAIGPUFraction:   "0.5",
					AnnotationKAIGPUNumDevices: "2",
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker"}}},
		}
		if got := PodKAIQueue(pod); got != "team-a" {
			t.Fatalf("PodKAIQueue = %q, want team-a", got)
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 {
			t.Fatalf("len(reqs) = %d, want 1: %+v", len(reqs), reqs)
		}
		if reqs[0].Provider != FractionalProviderKAI || reqs[0].Label != "2×0.5 GPU" || reqs[0].Devices != 2 {
			t.Fatalf("req = %+v", reqs[0])
		}
	})

	t.Run("rejects invalid gpu-fraction=1, non-KAI stray annotations, and whole+fractional conflict", func(t *testing.T) {
		fracOne := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "bad-frac",
				Labels:      map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{AnnotationKAIGPUFraction: "1"},
			},
		}
		if HasFractionalGPURequest(fracOne) {
			t.Fatal("gpu-fraction=1 must be rejected per KAI admission rules")
		}
		stray := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "stray-pod",
				Annotations: map[string]string{AnnotationKAIGPUMemory: "4096"},
			},
		}
		if HasFractionalGPURequest(stray) {
			t.Fatal("unprefixed gpu-memory without KAI scheduler/queue/group marker must not trigger GPU demand")
		}
		conflict := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "conflict-pod",
				Labels:      map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{AnnotationKAIGPUFraction: "0.5"},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "worker",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
					},
				}},
			},
		}
		if HasFractionalGPURequest(conflict) {
			t.Fatal("whole nvidia.com/gpu + gpu-fraction conflict must not emit fractional request")
		}
		bothFracAndMem := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "both-frac-mem",
				Labels: map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{
					AnnotationKAIGPUFraction: "0.5",
					AnnotationKAIGPUMemory:   "4096",
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker"}}},
		}
		if HasFractionalGPURequest(bothFracAndMem) {
			t.Fatal("mutually exclusive gpu-fraction + gpu-memory must be rejected per KAI v0.17.0")
		}
		reqOverLimit := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "req-over-limit",
				Labels: map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{
					AnnotationKAIGPUMemory:                           "16384",
					"nvidia.com/container.worker.gpu-memory.request": "16Gi",
					"nvidia.com/container.worker.gpu-memory.limit":   "8Gi",
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker"}}},
		}
		if HasFractionalGPURequest(reqOverLimit) {
			t.Fatal("NvFractions request > limit must be rejected without falling back to legacy gpu-memory")
		}
	})

	t.Run("bound KAI pod merges gpu-fraction with NvFractions derived memory into one request", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "bound-frac",
				Labels: map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{
					AnnotationKAIGPUFraction:                         "0.5",
					"nvidia.com/container.worker.gpu-memory.request": "40Gi",
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker"}}},
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 {
			t.Fatalf("len(reqs) = %d, want 1 combined request: %+v", len(reqs), reqs)
		}
		if reqs[0].Label != "0.5 GPU (40 GiB)" || reqs[0].Fraction == nil || *reqs[0].Fraction != 0.5 || reqs[0].MemoryMiB == nil || *reqs[0].MemoryMiB != 40*1024 {
			t.Fatalf("combined req = %+v, want 0.5 GPU (40 GiB)", reqs[0])
		}
	})

	t.Run("NvFractions per-container memory deduplicates legacy gpu-memory and rejects tiny quantities", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "nvfrac",
				Labels: map[string]string{LabelKAIQueue: "team-a"},
				Annotations: map[string]string{
					AnnotationKAIGPUMemory:                           "4096",
					"nvidia.com/container.worker.gpu-memory.request": "4Gi",
					"nvidia.com/container.worker.gpu-memory.limit":   "8Gi",
					"nvidia.com/container.ghost.gpu-memory.request":  "2Gi",  // nonexistent container
					"nvidia.com/container.tiny.gpu-memory.request":   "4096", // < 1 MiB invalid
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "worker"}, {Name: "tiny"}},
			},
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 || reqs[0].Label != "4 GiB (limit 8 GiB)" || reqs[0].Container != "worker" {
			t.Fatalf("NvFractions reqs = %+v, want single deduped worker 4 GiB (limit 8 GiB)", reqs)
		}
	})

	t.Run("upstream KAI v0.17.0 reservation pod markers detected", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "gpu-reservation-node1-abc12",
				Namespace: "kai-resource-reservation",
				Labels: map[string]string{
					"app":              "kai-resource-reservation",
					LabelRunAIGPUGroup: "grp-1",
				},
			},
		}
		if !IsKAIReservationPod(pod) || !PodHasKAISharing(pod) {
			t.Fatal("expected upstream KAI v0.17.0 reservation pod to be detected")
		}
		// Label-only runai-gpu-group + gpu-reservation- prefix without app label also matches.
		pod2 := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "gpu-reservation-node2-xyz",
				Namespace: "custom-ns",
				Labels:    map[string]string{LabelRunAIGPUGroup: "grp-2"},
			},
		}
		if !IsKAIReservationPod(pod2) || !PodHasKAISharing(pod2) {
			t.Fatal("expected runai-gpu-group label + gpu-reservation- prefix to be detected")
		}
	})
}

func TestPodFractionalGPURequests_HAMi(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "hami-pod"},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{
				Name:          "sidecar",
				RestartPolicy: &always,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{ResourceHAMiGPUCores: resource.MustParse("20")},
				},
			}},
			Containers: []corev1.Container{{
				Name: "worker",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						"nvidia.com/gpu":     resource.MustParse("2"),
						ResourceHAMiGPUMem:   resource.MustParse("4096"),
						ResourceHAMiGPUCores: resource.MustParse("50"),
					},
					Limits: corev1.ResourceList{
						"nvidia.com/gpu":     resource.MustParse("2"),
						ResourceHAMiGPUMem:   resource.MustParse("4096"),
						ResourceHAMiGPUCores: resource.MustParse("50"),
					},
				},
			}},
		},
	}
	reqs := PodFractionalGPURequests(pod)
	if len(reqs) != 2 {
		t.Fatalf("len(HAMi reqs) = %d, want 2: %+v", len(reqs), reqs)
	}
	if reqs[0].Provider != FractionalProviderHAMi || reqs[0].Label != "2×(gpumem=4096 · 50% core)" || reqs[0].Devices != 2 {
		t.Fatalf("worker HAMi req = %+v, want 2×(gpumem=4096 · 50%% core)", reqs[0])
	}
	if reqs[1].Container != "sidecar" || reqs[1].Label != "20% core" {
		t.Fatalf("sidecar HAMi req = %+v, want sidecar 20%% core", reqs[1])
	}
	// Integer GPU key stays 2 and gpumem/gpucores are NOT added into integer totals.
	intReqs := EffectivePodAcceleratorRequests(pod)
	if len(intReqs) != 1 || intReqs["nvidia.com/gpu"] != 2 {
		t.Fatalf("EffectivePodAcceleratorRequests = %+v, want only nvidia.com/gpu=2", intReqs)
	}
}
