package prometheus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestGPUTelemetryKAISharingMarksDeviceSharedPhysical(t *testing.T) {
	now := time.Unix(1700000100, 0)

	// 1-GPU node with NO HAMi or time-slicing node labels: only a KAI gpu-fraction Pod
	// and a KAI reservation Pod exist on the node.
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "kai-gpu-1",
			Labels: map[string]string{"nvidia.com/gpu.count": "1", "nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
		},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				"nvidia.com/gpu": resource.MustParse("1"),
			},
			Allocatable: corev1.ResourceList{
				"nvidia.com/gpu": resource.MustParse("1"),
			},
		},
	}

	kaiPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml-team",
			Name:      "kai-frac-0",
			UID:       types.UID("uid-kai-frac-0"),
			Annotations: map[string]string{
				"gpu-fraction": "0.5",
			},
		},
		Spec: corev1.PodSpec{
			NodeName:   "kai-gpu-1",
			Containers: []corev1.Container{{Name: "worker"}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	resPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kai-resource-reservation",
			Name:      "gpu-reservation-kai-gpu-1-0",
			UID:       types.UID("uid-kai-res-0"),
			Labels:    map[string]string{"app": "kai-reservation"},
		},
		Spec: corev1.PodSpec{
			NodeName: "kai-gpu-1",
			Containers: []corev1.Container{{
				Name: "reservation",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	cache := initGPUCache(t, node, kaiPod, resPod)

	dcgmLabels := map[string]string{
		"Hostname":           "kai-gpu-1",
		"gpu":                "0",
		"UUID":               "GPU-KAI-0001",
		"modelName":          "NVIDIA H100 80GB HBM3",
		"exported_namespace": "ml-team",
		"exported_pod":       "kai-frac-0",
		"exported_container": "worker",
	}
	fq := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL", "DCGM_FI_DEV_FB_USED", "DCGM_FI_DEV_FB_FREE"), nil
			}
			if strings.Contains(query, "timestamp(") {
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     dcgmLabels,
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: float64(now.Unix())}},
				}}}, nil
			}
			val := 64.0
			if strings.Contains(query, "DCGM_FI_DEV_FB_USED") {
				val = 12000
			} else if strings.Contains(query, "DCGM_FI_DEV_FB_FREE") {
				val = 68000
			}
			return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
				Labels:     dcgmLabels,
				DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
			}}}, nil
		},
	}

	deps := gpuDeps{q: fq, resolve: singleClusterScopeResolver(), cache: cache}
	opts := gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)}
	resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
	if err != nil || resp.Status != GPUTelemetryAvailable {
		t.Fatalf("collectGPUTelemetry: err=%v status=%s", err, resp.Status)
	}
	if len(resp.Devices) != 1 {
		t.Fatalf("len(resp.Devices) = %d, want 1", len(resp.Devices))
	}
	dev := resp.Devices[0]
	if dev.Sharing == accelerators.SharingExclusive {
		t.Fatalf("KAI-shared GPU must not be classified as SharingExclusive, got %+v", dev)
	}
	if dev.ReadingScope != GPUReadingScopeDevice {
		t.Errorf("ReadingScope = %q, want %q", dev.ReadingScope, GPUReadingScopeDevice)
	}
	if dev.Provenance != GPUProvenanceDeviceOnly {
		t.Errorf("Provenance = %q, want %q", dev.Provenance, GPUProvenanceDeviceOnly)
	}

	// Fleet pod view must classify the reading as shared device-level, NEVER pod-attributed.
	view := NewGPUFleetPodView(resp)
	attributed, shared := view.For(kaiPod.Namespace, kaiPod.Name, kaiPod.UID, kaiPod.CreationTimestamp.Time)
	if len(attributed) != 0 {
		t.Errorf("KAI fractional pod must not receive exclusive pod-attributed readings, got %+v", attributed)
	}
	if len(shared) != 1 {
		t.Errorf("expected 1 shared device reading for KAI fractional pod, got %+v", shared)
	}
}
