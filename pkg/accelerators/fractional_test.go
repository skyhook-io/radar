package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodFractionalGPURequests_KAI(t *testing.T) {
	t.Run("gpu-fraction and queue label", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "infer-0",
				Labels:      map[string]string{LabelKAIQueue: "research-team"},
				Annotations: map[string]string{AnnotationKAIGPUFraction: "0.5"},
			},
		}
		if got := PodKAIQueue(pod); got != "research-team" {
			t.Fatalf("PodKAIQueue = %q, want research-team", got)
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 || reqs[0].Provider != FractionalProviderKAI || reqs[0].Label != "0.5 GPU" {
			t.Fatalf("reqs = %+v, want 0.5 GPU KAI", reqs)
		}
		if !PodHasKAISharing(pod) || !HasFractionalGPURequest(pod) {
			t.Fatal("expected KAI sharing and fractional request true")
		}
		// Integer whole-GPU counts remain untouched.
		if got := EffectivePodAcceleratorRequests(pod); len(got) != 0 {
			t.Fatalf("EffectivePodAcceleratorRequests = %+v, want empty", got)
		}
	})

	t.Run("gpu-memory MiB with multi-device multiplier", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "mem-pod",
				Annotations: map[string]string{
					AnnotationKAIGPUMemory:     "4096",
					AnnotationKAIGPUNumDevices: "2",
				},
			},
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 || reqs[0].Label != "2×4 GiB" || reqs[0].Devices != 2 || reqs[0].MemoryMiB == nil || *reqs[0].MemoryMiB != 4096 {
			t.Fatalf("reqs = %+v, want 2×4 GiB", reqs)
		}
	})

	t.Run("NvFractions per-container request and limit", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nvfrac-pod",
				Annotations: map[string]string{
					"nvidia.com/container.trainer.gpu-memory.request": "4096Mi",
					"nvidia.com/container.trainer.gpu-memory.limit":   "8192Mi",
				},
			},
		}
		reqs := PodFractionalGPURequests(pod)
		if len(reqs) != 1 || reqs[0].Container != "trainer" || reqs[0].Label != "4 GiB (limit 8 GiB)" {
			t.Fatalf("reqs = %+v, want trainer 4 GiB (limit 8 GiB)", reqs)
		}
	})

	t.Run("invalid values ignored", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bad-pod",
				Annotations: map[string]string{
					AnnotationKAIGPUFraction: "1.5",
					AnnotationKAIGPUMemory:   "-100",
				},
			},
		}
		if HasFractionalGPURequest(pod) {
			t.Fatalf("invalid KAI annotations produced fractional request: %+v", PodFractionalGPURequests(pod))
		}
	})

	t.Run("reservation pod detected for sharing honesty", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "kai-reservation-abc12",
				Namespace:   "kai-resource-reservation",
				Labels:      map[string]string{"app": "kai-reservation"},
				Annotations: map[string]string{AnnotationKAIGPUGroup: "grp-1"},
			},
		}
		if !IsKAIReservationPod(pod) || !PodHasKAISharing(pod) {
			t.Fatal("expected KAI reservation pod to be detected as shared")
		}
	})
}

func TestPodFractionalGPURequests_HAMi(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "hami-pod"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "worker",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						"nvidia.com/gpu":     resource.MustParse("1"),
						ResourceHAMiGPUMem:   resource.MustParse("4096"),
						ResourceHAMiGPUCores: resource.MustParse("50"),
					},
					Limits: corev1.ResourceList{
						"nvidia.com/gpu":     resource.MustParse("1"),
						ResourceHAMiGPUMem:   resource.MustParse("4096"),
						ResourceHAMiGPUCores: resource.MustParse("50"),
					},
				},
			}},
		},
	}
	reqs := PodFractionalGPURequests(pod)
	if len(reqs) != 1 || reqs[0].Provider != FractionalProviderHAMi || reqs[0].Label != "4 GiB · 50% core" {
		t.Fatalf("HAMi reqs = %+v, want 4 GiB · 50%% core", reqs)
	}
	// Integer GPU key stays 1 and gpumem/gpucores are NOT added into integer totals.
	intReqs := EffectivePodAcceleratorRequests(pod)
	if len(intReqs) != 1 || intReqs["nvidia.com/gpu"] != 1 {
		t.Fatalf("EffectivePodAcceleratorRequests = %+v, want only nvidia.com/gpu=1", intReqs)
	}
}
