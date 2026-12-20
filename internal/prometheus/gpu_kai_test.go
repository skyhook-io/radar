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

// Verifies upstream KAI v0.17.0 reservation Pod detection on a multi-GPU node
// when stock dcgm-exporter names the reservation Pod (NOT the fractional Pod),
// plus namespace-scoped / missing-Node sharing protection.
func TestGPUTelemetryKAISharingMarksDeviceSharedPhysical(t *testing.T) {
	now := time.Unix(1700000100, 0)

	// 2-GPU node with NO HAMi or time-slicing node labels:
	// GPU 0 runs a KAI reservation Pod (upstream v0.17.0 markers);
	// GPU 1 runs an exclusive whole-GPU Pod.
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "kai-gpu-2",
			Labels: map[string]string{"nvidia.com/gpu.count": "2", "nvidia.com/gpu.replicas": "1", "nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")},
		},
	}

	// Upstream KAI v0.17.0 binder-generated reservation Pod:
	// app=kai-resource-reservation, gpu-reservation-<node>-<rand>, runai-gpu-group LABEL.
	resPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kai-resource-reservation",
			Name:      "gpu-reservation-kai-gpu-2-abc12",
			UID:       types.UID("uid-kai-res-0"),
			Labels: map[string]string{
				"app":                           "kai-resource-reservation",
				accelerators.LabelRunAIGPUGroup: "grp-abc",
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "kai-gpu-2",
			Containers: []corev1.Container{{
				Name: "reservation",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
					Limits:   corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	kaiPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml-team",
			Name:      "kai-frac-0",
			UID:       types.UID("uid-kai-frac-0"),
			Labels: map[string]string{
				accelerators.LabelKAIQueue:      "team-a",
				accelerators.LabelRunAIGPUGroup: "grp-abc",
			},
			Annotations: map[string]string{
				accelerators.AnnotationKAIGPUFraction: "0.5",
			},
		},
		Spec: corev1.PodSpec{
			NodeName:      "kai-gpu-2",
			SchedulerName: "kai-scheduler",
			Containers:    []corev1.Container{{Name: "worker"}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	t.Run("2-GPU node keeps KAI GPU 0 device_only without tainting exclusive GPU 1", func(t *testing.T) {
		exclPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "ml-team",
				Name:      "exclusive-train-0",
				UID:       types.UID("uid-excl-1"),
			},
			Spec: corev1.PodSpec{
				NodeName: "kai-gpu-2",
				Containers: []corev1.Container{{
					Name: "train",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
					},
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
		cache := initGPUCache(t, node, resPod, kaiPod, exclPod)
		gpu0Labels := map[string]string{
			"Hostname":           "kai-gpu-2",
			"gpu":                "0",
			"UUID":               "GPU-KAI-0001",
			"modelName":          "NVIDIA H100 80GB HBM3",
			"exported_namespace": "kai-resource-reservation",
			"exported_pod":       "gpu-reservation-kai-gpu-2-abc12",
			"pod_uid":            "uid-kai-res-0",
		}
		gpu1Labels := map[string]string{
			"Hostname":           "kai-gpu-2",
			"gpu":                "1",
			"UUID":               "GPU-EXCL-0002",
			"modelName":          "NVIDIA H100 80GB HBM3",
			"exported_namespace": "ml-team",
			"exported_pod":       "exclusive-train-0",
			"pod_uid":            "uid-excl-1",
		}
		fq := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				v0, v1 := 64.0, 91.0
				if strings.Contains(query, "timestamp(") {
					v0, v1 = float64(now.Unix()), float64(now.Unix())
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: gpu0Labels, DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: v0}}},
					{Labels: gpu1Labels, DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: v1}}},
				}}, nil
			},
		}
		deps := gpuDeps{q: fq, resolve: singleClusterScopeResolver(), cache: cache}
		opts := gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)}
		resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
		if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 2 {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s devices=%d", err, resp.Status, len(resp.Devices))
		}
		byUUID := map[string]GPUDeviceTelemetry{}
		for _, d := range resp.Devices {
			byUUID[d.UUID] = d
		}
		dev0 := byUUID["GPU-KAI-0001"]
		if dev0.Sharing == accelerators.SharingExclusive || dev0.ReadingScope != GPUReadingScopeDevice || dev0.Provenance != GPUProvenanceDeviceOnly {
			t.Fatalf("KAI reservation-backed GPU 0 must stay device/device_only, got %+v", dev0)
		}
		dev1 := byUUID["GPU-EXCL-0002"]
		if dev1.Sharing != accelerators.SharingExclusive || dev1.ReadingScope != GPUReadingScopePod || dev1.Pod == nil || dev1.Pod.Name != "exclusive-train-0" {
			t.Fatalf("exclusive GPU 1 must stay pod-scoped exclusive, got %+v", dev1)
		}
	})

	t.Run("uncached kai-resource-reservation Pod on multi-GPU node still flags KAI sharing", func(t *testing.T) {
		// Node is cached, but namespace-scoped cache lacks the reservation Pod.
		cache := initGPUCache(t, node, kaiPod)
		dcgmLabels := map[string]string{
			"Hostname":           "kai-gpu-2",
			"gpu":                "0",
			"UUID":               "GPU-KAI-UNCACHED-RES",
			"exported_namespace": "kai-resource-reservation",
			"exported_pod":       "gpu-reservation-kai-gpu-2-abc12",
			"pod_uid":            "uid-kai-res-0",
		}
		fq := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 50.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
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
		if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s devices=%d", err, resp.Status, len(resp.Devices))
		}
		dev := resp.Devices[0]
		if dev.Sharing == accelerators.SharingExclusive || dev.ReadingScope != GPUReadingScopeDevice || dev.Provenance != GPUProvenanceDeviceOnly {
			t.Fatalf("uncached KAI reservation pod must still stay device/device_only, got %+v", dev)
		}
	})

	t.Run("namespace-scoped single-GPU node preserves authorized observed CoResidentPods", func(t *testing.T) {
		singleNode := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "kai-gpu-1",
				Labels: map[string]string{"nvidia.com/gpu.count": "1", "nvidia.com/gpu.replicas": "1"},
			},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
				Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
			},
		}
		singleKAIPod := kaiPod.DeepCopy()
		singleKAIPod.Spec.NodeName = "kai-gpu-1"
		// Only ml-team pod is in cache; force namespace-scoped single-GPU fallback by omitting global node pod list via workload/scoped check.
		cache := initGPUCache(t, singleNode, singleKAIPod)
		dcgmLabels := map[string]string{
			"Hostname":           "kai-gpu-1",
			"gpu":                "0",
			"UUID":               "GPU-KAI-SINGLE",
			"exported_namespace": "ml-team",
			"exported_pod":       "kai-frac-0",
			"pod_uid":            "uid-kai-frac-0",
		}
		fq := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 33.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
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
		if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s devices=%d", err, resp.Status, len(resp.Devices))
		}
		dev := resp.Devices[0]
		if dev.ReadingScope != GPUReadingScopeDevice || len(dev.CoResidentPods) != 1 || dev.CoResidentPods[0].Name != "kai-frac-0" {
			t.Fatalf("single-GPU KAI device must preserve observed CoResidentPods, got %+v", dev)
		}
	})

	t.Run("missing Node metadata still marks observed KAI fractional Pod device_only", func(t *testing.T) {
		// Cache has the KAI fractional Pod, but NO Node object (e.g. Node RBAC denied or uncached).
		cache := initGPUCache(t, kaiPod)
		dcgmLabels := map[string]string{
			"Hostname":           "kai-gpu-2",
			"gpu":                "0",
			"UUID":               "GPU-KAI-NONODE",
			"exported_namespace": "ml-team",
			"exported_pod":       "kai-frac-0",
			"pod_uid":            "uid-kai-frac-0",
		}
		fq := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 42.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     dcgmLabels,
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
				}}}, nil
			},
		}
		deps := gpuDeps{q: fq, resolve: singleClusterScopeResolver(), cache: cache}
		opts := gpuTelemetryOptions{now: now, canReadNode: false, canReadPod: podReadableInCache(cache, nil)}
		resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
		if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s devices=%d", err, resp.Status, len(resp.Devices))
		}
		dev := resp.Devices[0]
		if dev.ReadingScope != GPUReadingScopeDevice || dev.Provenance != GPUProvenanceDeviceOnly || dev.Pod != nil {
			t.Fatalf("missing-Node KAI fractional GPU must stay device/device_only with nil Pod, got %+v", dev)
		}
	})
}
