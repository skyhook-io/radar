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

func vclusterSyncedGPUPod(hostNS, hostPodName, nodeName string, uid types.UID, vclusterName, tenantNS, tenantPodName, tenantUID string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: hostNS,
			Name:      hostPodName,
			UID:       uid,
			Labels: map[string]string{
				accelerators.LabelVClusterManagedBy: vclusterName,
			},
			Annotations: map[string]string{
				accelerators.AnnotationVClusterObjectNamespace: tenantNS,
				accelerators.AnnotationVClusterObjectName:      tenantPodName,
				accelerators.AnnotationVClusterObjectUID:       tenantUID,
			},
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{{
				Name: "trainer",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
					Limits:   corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// Mandatory Acceptance Row 8 (DCGM layer): Two vClusters running identically
// named tenant Pods (default/trainer-0) must stay isolated on exclusive GPUs,
// never attach tenant identity on shared/time-sliced GPUs, never attach on
// pod_label_only or stale UID mismatches, and redact cleanly for unauthorized callers.
func TestGPUTelemetryVClusterTwoTenantIsolationGate(t *testing.T) {
	now := time.Unix(1700000200, 0)

	exclNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gpu-excl",
			Labels: map[string]string{
				"nvidia.com/gpu.count":    "3",
				"nvidia.com/gpu.replicas": "1",
				"nvidia.com/gpu.product":  "NVIDIA-H100-80GB-HBM3",
			},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("3")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("3")},
		},
	}
	sharedNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gpu-shared",
			Labels: map[string]string{
				"nvidia.com/gpu.count":            "1",
				"nvidia.com/gpu.replicas":         "4",
				"nvidia.com/gpu.sharing-strategy": "time-slicing",
				"nvidia.com/gpu.product":          "NVIDIA-A10G",
			},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")},
		},
	}

	// Colliding tenant workload names: both vClusters sync tenant "default/trainer-0".
	podAlpha := vclusterSyncedGPUPod("host-alpha", "trainer-0-x-default-x-vc-alpha", "gpu-excl", "uid-host-alpha", "vc-alpha", "default", "trainer-0", "uid-tenant-alpha")
	podBeta := vclusterSyncedGPUPod("host-beta", "trainer-0-x-default-x-vc-beta", "gpu-excl", "uid-host-beta", "vc-beta", "default", "trainer-0", "uid-tenant-beta")
	// Recreated pod in host-alpha: live UID is "uid-host-recreated-new" while DCGM still reports old UID.
	podRecreated := vclusterSyncedGPUPod("host-alpha", "recreated-x-default-x-vc-alpha", "gpu-excl", "uid-host-recreated-new", "vc-alpha", "default", "recreated", "uid-tenant-recreated")
	// Shared GPU co-resident pods from both tenants.
	podSharedA := vclusterSyncedGPUPod("host-alpha", "shared-0-x-default-x-vc-alpha", "gpu-shared", "uid-shared-a", "vc-alpha", "default", "shared-0", "uid-tenant-sa")
	podSharedB := vclusterSyncedGPUPod("host-beta", "shared-0-x-default-x-vc-beta", "gpu-shared", "uid-shared-b", "vc-beta", "default", "shared-0", "uid-tenant-sb")

	cache := initGPUCache(t, exclNode, sharedNode, podAlpha, podBeta, podRecreated, podSharedA, podSharedB)

	seriesSpec := []struct {
		labels map[string]string
		util   float64
	}{
		{
			// GPU 0: UID-verified vc-alpha
			labels: map[string]string{
				"Hostname": "gpu-excl", "gpu": "0", "UUID": "GPU-ALPHA",
				"exported_namespace": "host-alpha", "exported_pod": "trainer-0-x-default-x-vc-alpha", "pod_uid": "uid-host-alpha",
			},
			util: 82,
		},
		{
			// GPU 1: UID-verified vc-beta (same tenant name default/trainer-0!)
			labels: map[string]string{
				"Hostname": "gpu-excl", "gpu": "1", "UUID": "GPU-BETA",
				"exported_namespace": "host-beta", "exported_pod": "trainer-0-x-default-x-vc-beta", "pod_uid": "uid-host-beta",
			},
			util: 37,
		},
		{
			// GPU 2: Stale UID mismatch (recreated pod)
			labels: map[string]string{
				"Hostname": "gpu-excl", "gpu": "2", "UUID": "GPU-STALE",
				"exported_namespace": "host-alpha", "exported_pod": "recreated-x-default-x-vc-alpha", "pod_uid": "uid-host-recreated-OLD",
			},
			util: 55,
		},
		{
			// Shared GPU: time-sliced card running pods from both tenants
			labels: map[string]string{
				"Hostname": "gpu-shared", "gpu": "0", "UUID": "GPU-SHARED",
				"exported_namespace": "host-alpha", "exported_pod": "shared-0-x-default-x-vc-alpha", "pod_uid": "uid-shared-a",
			},
			util: 61,
		},
	}

	fq := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
			}
			series := make([]prom.Series, 0, len(seriesSpec))
			for _, sp := range seriesSpec {
				val := sp.util
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
				}
				series = append(series, prom.Series{
					Labels:     sp.labels,
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
				})
			}
			return &prom.QueryResult{ResultType: "vector", Series: series}, nil
		},
	}

	deps := gpuDeps{q: fq, resolve: singleClusterScopeResolver(), cache: cache}

	t.Run("full access isolates colliding tenant pods and keeps shared/stale devices unattributed", func(t *testing.T) {
		opts := gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)}
		resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
		if err != nil || resp.Status != GPUTelemetryAvailable {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s", err, resp.Status)
		}
		byUUID := map[string]GPUDeviceTelemetry{}
		for _, d := range resp.Devices {
			byUUID[d.UUID] = d
		}

		alpha := byUUID["GPU-ALPHA"]
		if alpha.ReadingScope != GPUReadingScopePod || alpha.Provenance != GPUProvenanceUIDVerified || alpha.Pod == nil || alpha.Pod.VCluster == nil {
			t.Fatalf("GPU-ALPHA = %+v, want pod-scoped uid_verified with vcluster", alpha)
		}
		if alpha.Pod.VCluster.ID != "host-alpha/vc-alpha" || alpha.Pod.VCluster.TenantNamespace != "default" || alpha.Pod.VCluster.TenantName != "trainer-0" {
			t.Errorf("GPU-ALPHA vcluster = %+v", alpha.Pod.VCluster)
		}

		beta := byUUID["GPU-BETA"]
		if beta.ReadingScope != GPUReadingScopePod || beta.Provenance != GPUProvenanceUIDVerified || beta.Pod == nil || beta.Pod.VCluster == nil {
			t.Fatalf("GPU-BETA = %+v, want pod-scoped uid_verified with vcluster", beta)
		}
		if beta.Pod.VCluster.ID != "host-beta/vc-beta" || beta.Pod.VCluster.TenantNamespace != "default" || beta.Pod.VCluster.TenantName != "trainer-0" {
			t.Errorf("GPU-BETA vcluster = %+v", beta.Pod.VCluster)
		}

		stale := byUUID["GPU-STALE"]
		if !stale.AttributionMismatch || stale.Pod != nil || stale.ReadingScope != GPUReadingScopeDevice || stale.Provenance != GPUProvenanceDeviceOnly {
			t.Errorf("GPU-STALE must not attribute recreated pod or vcluster: %+v", stale)
		}

		shared := byUUID["GPU-SHARED"]
		if shared.Pod != nil || shared.ReadingScope != GPUReadingScopeDevice || shared.Provenance != GPUProvenanceDeviceOnly {
			t.Errorf("GPU-SHARED must stay device-scoped device_only with nil Pod: %+v", shared)
		}
	})

	t.Run("pod_label_only series without pod_uid never attaches vCluster metadata", func(t *testing.T) {
		noUIDFQ := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 40.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-excl", "gpu": "0", "UUID": "GPU-NO-UID",
						"exported_namespace": "host-alpha", "exported_pod": "trainer-0-x-default-x-vc-alpha",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{q: noUIDFQ, resolve: singleClusterScopeResolver(), cache: cache}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)})
		if err != nil || len(resp.Devices) != 1 {
			t.Fatalf("err=%v devices=%d", err, len(resp.Devices))
		}
		dev := resp.Devices[0]
		if dev.Provenance != GPUProvenancePodLabelOnly {
			t.Fatalf("Provenance = %q, want pod_label_only", dev.Provenance)
		}
		if dev.Pod == nil || dev.Pod.VCluster != nil {
			t.Errorf("pod_label_only must NOT attach VCluster metadata: %+v", dev.Pod)
		}
	})

	t.Run("caller denied host-beta receives zero vc-beta pod or tenant metadata", func(t *testing.T) {
		opts := gpuTelemetryOptions{
			now:         now,
			canReadNode: true,
			canReadPod: func(ns string) bool {
				return ns == "host-alpha"
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeCluster}, opts)
		if err != nil || resp.Status != GPUTelemetryAvailable {
			t.Fatalf("collectGPUTelemetry: err=%v status=%s", err, resp.Status)
		}
		byUUID := map[string]GPUDeviceTelemetry{}
		for _, d := range resp.Devices {
			byUUID[d.UUID] = d
		}
		alpha := byUUID["GPU-ALPHA"]
		if alpha.Pod == nil || alpha.Pod.VCluster == nil || alpha.Pod.VCluster.Name != "vc-alpha" {
			t.Errorf("authorized GPU-ALPHA missing vcluster: %+v", alpha)
		}
		beta := byUUID["GPU-BETA"]
		if beta.Pod != nil || !beta.PodAccessWithheld || beta.ReadingScope != GPUReadingScopeDevice || beta.Provenance != GPUProvenanceDeviceOnly {
			t.Errorf("unauthorized GPU-BETA leaked pod/vcluster: %+v", beta)
		}
	})

	t.Run("unrecognized exporter hostname on shared node never attaches vCluster metadata", func(t *testing.T) {
		badHostFQ := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 61.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "nvidia-dcgm-exporter-abcde", "gpu": "0", "UUID": "GPU-SHARED-BADHOST",
						"exported_namespace": "host-alpha", "exported_pod": "shared-0-x-default-x-vc-alpha", "pod_uid": "uid-shared-a",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{q: badHostFQ, resolve: singleClusterScopeResolver(), cache: cache}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(cache, nil)})
		if err != nil || len(resp.Devices) != 1 {
			t.Fatalf("err=%v devices=%d", err, len(resp.Devices))
		}
		if resp.Devices[0].Pod != nil || resp.Devices[0].ReadingScope != GPUReadingScopeDevice || resp.Devices[0].Provenance != GPUProvenanceDeviceOnly {
			t.Fatalf("unrecognized hostname with unknown sharing must fail closed to device_only with nil Pod: %+v", resp.Devices[0])
		}
		view := NewGPUFleetPodView(resp)
		attributed, _ := view.For("host-alpha", "shared-0-x-default-x-vc-alpha", types.UID("uid-shared-a"), now.Add(-time.Minute))
		if len(attributed) != 0 {
			t.Fatalf("fleet projection must not attribute unrecognized-hostname reading to vCluster pod: %+v", attributed)
		}
	})

	t.Run("two-tenant HAMi shared GPU stays device_only with nil Pod", func(t *testing.T) {
		hamiNode := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "gpu-hami",
				Labels: map[string]string{"nvidia.com/gpu.count": "1", "nvidia.com/gpu.product": "NVIDIA-A10G"},
			},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{"nvidia.com/vgpu": resource.MustParse("4")},
				Allocatable: corev1.ResourceList{"nvidia.com/vgpu": resource.MustParse("4")},
			},
		}
		hamiA := vclusterSyncedGPUPod("host-alpha", "hami-0-x-default-x-vc-alpha", "gpu-hami", "uid-hami-a", "vc-alpha", "default", "hami-0", "uid-t-ha")
		hamiA.Spec.Containers[0].Resources.Requests = corev1.ResourceList{"nvidia.com/vgpu": resource.MustParse("1"), "nvidia.com/gpumem": resource.MustParse("4096")}
		hamiB := vclusterSyncedGPUPod("host-beta", "hami-0-x-default-x-vc-beta", "gpu-hami", "uid-hami-b", "vc-beta", "default", "hami-0", "uid-t-hb")
		hamiB.Spec.Containers[0].Resources.Requests = corev1.ResourceList{"nvidia.com/vgpu": resource.MustParse("1"), "nvidia.com/gpumem": resource.MustParse("4096")}
		hamiCache := initGPUCache(t, hamiNode, hamiA, hamiB)
		hamiFQ := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult("DCGM_FI_DEV_GPU_UTIL"), nil
				}
				val := 44.0
				if strings.Contains(query, "timestamp(") {
					val = float64(now.Unix())
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-hami", "gpu": "0", "UUID": "GPU-HAMI-0",
						"exported_namespace": "host-alpha", "exported_pod": "hami-0-x-default-x-vc-alpha", "pod_uid": "uid-hami-a",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: val}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{q: hamiFQ, resolve: singleClusterScopeResolver(), cache: hamiCache}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{now: now, canReadNode: true, canReadPod: podReadableInCache(hamiCache, nil)})
		if err != nil || len(resp.Devices) != 1 {
			t.Fatalf("err=%v devices=%d", err, len(resp.Devices))
		}
		dev := resp.Devices[0]
		if dev.Pod != nil || dev.ReadingScope != GPUReadingScopeDevice || dev.Provenance != GPUProvenanceDeviceOnly {
			t.Fatalf("HAMi two-tenant GPU must stay device/device_only with nil Pod: %+v", dev)
		}
	})
}
