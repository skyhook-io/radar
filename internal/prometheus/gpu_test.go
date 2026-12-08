package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/prom"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

type fakeGPUQuerier struct {
	mu           sync.Mutex
	instantCalls []string
	rangeCalls   []string
	onInstant    func(query string) (*prom.QueryResult, error)
	onRange      func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error)
}

func (f *fakeGPUQuerier) Query(_ context.Context, query string) (*prom.QueryResult, error) {
	f.mu.Lock()
	f.instantCalls = append(f.instantCalls, query)
	f.mu.Unlock()
	if f.onInstant != nil {
		return f.onInstant(query)
	}
	return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{}}, nil
}

func (f *fakeGPUQuerier) QueryRange(_ context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	f.mu.Lock()
	f.rangeCalls = append(f.rangeCalls, query)
	f.mu.Unlock()
	if f.onRange != nil {
		return f.onRange(query, start, end, step)
	}
	return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{}}, nil
}

func gpuPresenceResult(metrics ...string) *prom.QueryResult {
	series := make([]prom.Series, 0, len(metrics))
	for _, m := range metrics {
		series = append(series, prom.Series{
			Labels:     map[string]string{dcgmPresenceTagLabel: m},
			DataPoints: []prom.DataPoint{{Timestamp: 1700000000, Value: 1}},
		})
	}
	return &prom.QueryResult{ResultType: "vector", Series: series}
}

func singleClusterScopeResolver() ChartScopeResolver {
	return func(_ context.Context, req ViewScopeRequest) (ViewScope, error) {
		filters := make(map[string]string, len(req.Metrics))
		for _, m := range req.Metrics {
			filters[m.Name] = ""
		}
		return ViewScope{State: ViewScopeSingleClusterAsserted, Filters: filters, Note: viewScopeSingleNote}, nil
	}
}

func labeledClusterScopeResolver(cluster string) ChartScopeResolver {
	return func(_ context.Context, req ViewScopeRequest) (ViewScope, error) {
		filters := make(map[string]string, len(req.Metrics))
		matcher := `cluster="` + cluster + `"`
		for _, m := range req.Metrics {
			filters[m.Name] = matcher
		}
		return ViewScope{
			State:   ViewScopeVerified,
			Labels:  map[string]string{"cluster": cluster},
			Filters: filters,
			Note:    viewScopeVerifiedNote,
		}, nil
	}
}

func initGPUCache(t *testing.T, objs ...runtime.Object) *k8s.ResourceCache {
	t.Helper()
	if err := k8s.InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	return k8s.GetResourceCache()
}

func gpuNode(name string, gpuCount string, lbls, anns map[string]string, capList corev1.ResourceList) *corev1.Node {
	if capList == nil {
		capList = corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu"): resource.MustParse(gpuCount),
		}
	}
	if lbls == nil {
		lbls = map[string]string{}
	}
	if gpuCount != "" {
		if _, ok := lbls["nvidia.com/gpu.count"]; !ok {
			lbls["nvidia.com/gpu.count"] = gpuCount
		}
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: lbls, Annotations: anns},
		Status:     corev1.NodeStatus{Capacity: capList, Allocatable: capList},
	}
}

func gpuPod(ns, name, uid, nodeName string, req corev1.ResourceList, anns map[string]string) *corev1.Pod {
	if req == nil {
		req = corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid), Annotations: anns},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{{
				Name:      "trainer",
				Resources: corev1.ResourceRequirements{Requests: req, Limits: req},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func TestGPU_DualSchema_V410OpenMetrics(t *testing.T) {
	now := time.Unix(1700000100, 0)
	cache := initGPUCache(t,
		gpuNode("gpu-h100-1", "1", nil, nil, nil),
		gpuPod("ml", "train-0", "uid-train-0", "gpu-h100-1", nil, nil),
	)
	baseLabels := map[string]string{
		"hostname":  "gpu-h100-1",
		"gpu":       "0",
		"device":    "nvidia0",
		"UUID":      "GPU-aaaa-1111",
		"modelName": "NVIDIA H100 80GB HBM3",
		"namespace": "ml",
		"pod":       "train-0",
		"pod_uid":   "uid-train-0",
	}
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(
					dcgmMetricGREngineUtilRatio,
					dcgmMetricDevGPUUtilRatio,
					dcgmMetricFBUsedBytes,
					dcgmMetricFBFreeBytes,
				), nil
			}
			switch {
			case strings.Contains(query, dcgmMetricGREngineUtilRatio):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: baseLabels, DataPoints: []prom.DataPoint{{Timestamp: 1700000080, Value: 0.64}},
				}}}, nil
			case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: baseLabels, DataPoints: []prom.DataPoint{{Timestamp: 1700000080, Value: 0.42}},
				}}}, nil
			case strings.Contains(query, dcgmMetricFBUsedBytes):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: baseLabels, DataPoints: []prom.DataPoint{{Timestamp: 1700000080, Value: 42949672960}},
				}}}, nil
			case strings.Contains(query, dcgmMetricFBFreeBytes):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: baseLabels, DataPoints: []prom.DataPoint{{Timestamp: 1700000080, Value: 42949672960}},
				}}}, nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-h100-1"}, gpuTelemetryOptions{now: now})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if resp.Status != GPUTelemetryAvailable {
		t.Fatalf("status = %q, want %q (reason=%q)", resp.Status, GPUTelemetryAvailable, resp.Reason)
	}
	if resp.Schema != GPUSchemaV410 {
		t.Fatalf("schema = %q, want %q", resp.Schema, GPUSchemaV410)
	}
	if resp.PhysicalDeviceCount != 1 || resp.LogicalDeviceCount != 1 || len(resp.Devices) != 1 {
		t.Fatalf("counts phys=%d logical=%d len=%d, want 1", resp.PhysicalDeviceCount, resp.LogicalDeviceCount, len(resp.Devices))
	}
	d := resp.Devices[0]
	if d.ComputePercent == nil || *d.ComputePercent != 64 {
		t.Fatalf("computePercent = %v, want 64 (GR_ENGINE_UTIL_RATIO preferred over DEV_GPU_UTIL_RATIO)", d.ComputePercent)
	}
	if d.ComputeMetricFamily != GPUMetricGREngineUtilRatio || d.ComputeMetricName != dcgmMetricGREngineUtilRatio {
		t.Fatalf("compute metric = (%q, %q), want (%q, %q)", d.ComputeMetricFamily, d.ComputeMetricName, GPUMetricGREngineUtilRatio, dcgmMetricGREngineUtilRatio)
	}
	if d.FBUsedBytes == nil || *d.FBUsedBytes != 42949672960 {
		t.Fatalf("fbUsedBytes = %v, want 42949672960", d.FBUsedBytes)
	}
	if d.FBFreeBytes == nil || *d.FBFreeBytes != 42949672960 {
		t.Fatalf("fbFreeBytes = %v, want 42949672960", d.FBFreeBytes)
	}
	if d.FBTotalBytes == nil || *d.FBTotalBytes != 85899345920 {
		t.Fatalf("fbTotalBytes = %v, want 85899345920", d.FBTotalBytes)
	}
	if d.Provenance != GPUProvenanceUIDVerified {
		t.Fatalf("provenance = %q, want %q", d.Provenance, GPUProvenanceUIDVerified)
	}
	if d.SharingMode != GPUSharingExclusive || d.ReadingScope != GPUReadingScopePod || d.DeviceScopeOnly {
		t.Fatalf("sharing=%q readingScope=%q deviceScopeOnly=%v", d.SharingMode, d.ReadingScope, d.DeviceScopeOnly)
	}
	if !d.Fresh || d.SampleAgeSeconds != 20 || d.LastSampleTimestamp != 1700000080 {
		t.Fatalf("freshness = (fresh=%v age=%v ts=%d), want (true, 20, 1700000080)", d.Fresh, d.SampleAgeSeconds, d.LastSampleTimestamp)
	}
}

func TestGPU_DualSchema_Legacy2xTo48(t *testing.T) {
	now := time.Unix(1700000100, 0)
	cache := initGPUCache(t,
		gpuNode("gpu-a100-1", "2", nil, nil, nil),
		gpuPod("ml", "job-0", "uid-job-0", "gpu-a100-1", nil, nil),
		gpuPod("ml", "job-1", "uid-job-1", "gpu-a100-1", nil, nil),
	)
	gpu0 := map[string]string{
		"Hostname": "gpu-a100-1", "gpu": "0", "device": "nvidia0", "UUID": "GPU-leg-0",
		"modelName": "NVIDIA A100-SXM4-80GB", "namespace": "ml", "pod": "job-0",
	}
	gpu1 := map[string]string{
		"Hostname": "gpu-a100-1", "gpu": "1", "device": "nvidia1", "UUID": "GPU-leg-1",
		"modelName": "NVIDIA A100-SXM4-80GB", "namespace": "ml", "pod": "job-1", "pod_uid": "uid-job-1",
	}
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineActive, dcgmMetricDevGPUUtil, dcgmMetricFBUsedMiB, dcgmMetricFBFreeMiB), nil
			}
			switch {
			case strings.Contains(query, dcgmMetricGREngineActive):
				// Only GPU 1 has profiling active counter; GPU 0 must fall back to DEV_GPU_UTIL.
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: gpu1, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.82}},
				}}}, nil
			case strings.Contains(query, dcgmMetricDevGPUUtil):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: gpu0, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 73}}},
					{Labels: gpu1, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 55}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBUsedMiB):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: gpu0, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 16384}}},
					{Labels: gpu1, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 32768}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBFreeMiB):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: gpu0, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 65536}}},
					{Labels: gpu1, DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 49152}}},
				}}, nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-a100-1"}, gpuTelemetryOptions{now: now})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if resp.Status != GPUTelemetryAvailable || resp.Schema != GPUSchemaLegacy {
		t.Fatalf("status=%q schema=%q, want available/legacy", resp.Status, resp.Schema)
	}
	if len(resp.Devices) != 2 || resp.PhysicalDeviceCount != 2 {
		t.Fatalf("devices=%d phys=%d, want 2", len(resp.Devices), resp.PhysicalDeviceCount)
	}
	// GPU 0: DEV_GPU_UTIL (already 0-100%), MiB -> bytes, name_matched (no pod_uid).
	d0 := resp.Devices[0]
	if d0.ComputePercent == nil || *d0.ComputePercent != 73 || d0.ComputeMetricFamily != GPUMetricDevGPUUtil {
		t.Fatalf("gpu0 compute = (%v, %q), want (73, dev_gpu_util)", d0.ComputePercent, d0.ComputeMetricFamily)
	}
	if d0.FBUsedBytes == nil || *d0.FBUsedBytes != 16384*mibToBytes {
		t.Fatalf("gpu0 fbUsedBytes = %v, want %d", d0.FBUsedBytes, 16384*mibToBytes)
	}
	if d0.FBFreeBytes == nil || *d0.FBFreeBytes != 65536*mibToBytes {
		t.Fatalf("gpu0 fbFreeBytes = %v, want %d", d0.FBFreeBytes, 65536*mibToBytes)
	}
	if d0.Provenance != GPUProvenanceNameMatched {
		t.Fatalf("gpu0 provenance = %q, want name_matched", d0.Provenance)
	}
	// GPU 1: GR_ENGINE_ACTIVE preferred over DEV_GPU_UTIL (0.82 -> 82%), uid_verified.
	d1 := resp.Devices[1]
	if d1.ComputePercent == nil || *d1.ComputePercent != 82 || d1.ComputeMetricFamily != GPUMetricGREngineActive {
		t.Fatalf("gpu1 compute = (%v, %q), want (82, gr_engine_active)", d1.ComputePercent, d1.ComputeMetricFamily)
	}
	if d1.Provenance != GPUProvenanceUIDVerified {
		t.Fatalf("gpu1 provenance = %q, want uid_verified", d1.Provenance)
	}
}

func TestGPU_ZeroDoubleSumming_BothSchemasAndHAReplicas(t *testing.T) {
	now := time.Unix(1700000100, 0)
	cache := initGPUCache(t,
		gpuNode("gpu-upgrade-1", "1", nil, nil, nil),
		gpuPod("ml", "train-0", "uid-train-0", "gpu-upgrade-1", nil, nil),
	)
	replicaA := map[string]string{
		"Hostname": "gpu-upgrade-1", "gpu": "0", "UUID": "GPU-dual-0",
		"namespace": "ml", "pod": "train-0", "pod_uid": "uid-train-0", "prometheus_replica": "prom-0",
	}
	replicaB := map[string]string{
		"Hostname": "gpu-upgrade-1", "gpu": "0", "UUID": "GPU-dual-0",
		"namespace": "ml", "pod": "train-0", "pod_uid": "uid-train-0", "prometheus_replica": "prom-1",
	}
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(
					dcgmMetricGREngineUtilRatio, dcgmMetricGREngineActive,
					dcgmMetricDevGPUUtilRatio, dcgmMetricDevGPUUtil,
					dcgmMetricFBUsedBytes, dcgmMetricFBUsedMiB,
					dcgmMetricFBFreeBytes, dcgmMetricFBFreeMiB,
				), nil
			}
			switch {
			case strings.Contains(query, dcgmMetricGREngineUtilRatio):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 0.45}}},
					{Labels: replicaB, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 0.45}}},
				}}, nil
			case strings.Contains(query, dcgmMetricGREngineActive):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 0.44}}},
				}}, nil
			case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 0.30}}},
				}}, nil
			case strings.Contains(query, dcgmMetricDevGPUUtil):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 30}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBUsedBytes):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 1000000000}}},
					{Labels: replicaB, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 1000000000}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBUsedMiB):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 954}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBFreeBytes):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 7000000000}}},
				}}, nil
			case strings.Contains(query, dcgmMetricFBFreeMiB):
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: replicaA, DataPoints: []prom.DataPoint{{Timestamp: 1700000095, Value: 6676}}},
				}}, nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "cluster"}, gpuTelemetryOptions{now: now})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if resp.LogicalDeviceCount != 1 || resp.PhysicalDeviceCount != 1 || len(resp.Devices) != 1 {
		t.Fatalf("expected 1 deduplicated device, got logical=%d physical=%d", resp.LogicalDeviceCount, resp.PhysicalDeviceCount)
	}
	d := resp.Devices[0]
	if d.ComputePercent == nil || *d.ComputePercent != 45 {
		t.Fatalf("computePercent = %v, want 45 (never double-summed)", d.ComputePercent)
	}
	if d.FBUsedBytes == nil || *d.FBUsedBytes != 1000000000 {
		t.Fatalf("fbUsedBytes = %v, want 1000000000 (v4.10 bytes, never double-summed)", d.FBUsedBytes)
	}
	if d.FBTotalBytes == nil || *d.FBTotalBytes != 8000000000 {
		t.Fatalf("fbTotalBytes = %v, want 8000000000", d.FBTotalBytes)
	}
}

func TestGPU_FreshZeroPreserved_MissingAndNaNNotZero(t *testing.T) {
	now := time.Unix(1700001000, 0)
	cache := initGPUCache(t, gpuNode("gpu-zero-1", "3", nil, nil, nil))
	g0 := map[string]string{"Hostname": "gpu-zero-1", "gpu": "0", "UUID": "GPU-z0"}
	g1 := map[string]string{"Hostname": "gpu-zero-1", "gpu": "1", "UUID": "GPU-z1"}
	g2 := map[string]string{"Hostname": "gpu-zero-1", "gpu": "2", "UUID": "GPU-z2"}
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes), nil
			}
			if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					// GPU 0: fresh measured 0%
					{Labels: g0, DataPoints: []prom.DataPoint{{Timestamp: 1700000990, Value: 0}}},
					// GPU 1: NaN compute (must stay nil, NEVER 0)
					{Labels: g1, DataPoints: []prom.DataPoint{{Timestamp: 1700000990, Value: math.NaN()}}},
					// GPU 2: stale sample (10 minutes old) with 0%
					{Labels: g2, DataPoints: []prom.DataPoint{{Timestamp: 1700000400, Value: 0}}},
				}}, nil
			}
			if strings.Contains(query, dcgmMetricFBUsedBytes) {
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{Labels: g0, DataPoints: []prom.DataPoint{{Timestamp: 1700000990, Value: 0}}},
					{Labels: g1, DataPoints: []prom.DataPoint{{Timestamp: 1700000990, Value: 512}}},
				}}, nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-zero-1"}, gpuTelemetryOptions{now: now})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if len(resp.Devices) != 3 {
		t.Fatalf("devices = %d, want 3", len(resp.Devices))
	}

	// Verify JSON wire serialization keeps fresh 0% explicit and omits NaN compute.
	rawJSON, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	// GPU 0: fresh 0% and 0 bytes serialized explicitly.
	if v, ok := decoded.Devices[0]["computePercent"]; !ok || v.(float64) != 0 {
		t.Fatalf("gpu0 JSON computePercent = (%v, %v), want explicit 0", v, ok)
	}
	if v, ok := decoded.Devices[0]["fbUsedBytes"]; !ok || v.(float64) != 0 {
		t.Fatalf("gpu0 JSON fbUsedBytes = (%v, %v), want explicit 0", v, ok)
	}
	if !resp.Devices[0].Fresh {
		t.Fatalf("gpu0 Fresh = false, want true")
	}

	// GPU 1: NaN compute omitted (never 0), valid FB preserved.
	if _, exists := decoded.Devices[1]["computePercent"]; exists {
		t.Fatalf("gpu1 JSON unexpectedly emitted computePercent for NaN sample: %v", decoded.Devices[1])
	}
	if resp.Devices[1].FBUsedBytes == nil || *resp.Devices[1].FBUsedBytes != 512 {
		t.Fatalf("gpu1 fbUsedBytes = %v, want 512", resp.Devices[1].FBUsedBytes)
	}

	// GPU 2: stale sample flagged Fresh=false with exact age.
	if resp.Devices[2].Fresh || resp.Devices[2].SampleAgeSeconds != 600 {
		t.Fatalf("gpu2 fresh=%v age=%v, want false/600", resp.Devices[2].Fresh, resp.Devices[2].SampleAgeSeconds)
	}
}

func TestGPU_FiveMissingDataAndScopeStates(t *testing.T) {
	now := time.Unix(1700000100, 0)
	target := GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-1"}

	t.Run("prometheus_unavailable", func(t *testing.T) {
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			connectErr: errors.New("no Prometheus service found in cluster"),
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryPrometheusUnavailable || len(resp.Devices) != 0 {
			t.Fatalf("got status=%q devices=%d, want prometheus_unavailable/0", resp.Status, len(resp.Devices))
		}
	})

	t.Run("query_failed_http5xx", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(string) (*prom.QueryResult, error) {
				return nil, errors.New("HTTP 503 Service Unavailable")
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryQueryFailed || len(resp.Devices) != 0 {
			t.Fatalf("got status=%q devices=%d, want query_failed/0", resp.Status, len(resp.Devices))
		}
	})

	t.Run("query_failed_partial_response", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{
					ResultType:  "vector",
					Series:      []prom.Series{},
					Annotations: prom.QueryAnnotations{Partial: true},
				}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryQueryFailed {
			t.Fatalf("got status=%q, want query_failed on partial response", resp.Status)
		}
	})

	t.Run("scope_denied_or_unprovable_distinct_from_exporter_absent", func(t *testing.T) {
		q := &fakeGPUQuerier{}
		withheld := func(context.Context, ViewScopeRequest) (ViewScope, error) {
			return ViewScope{State: ViewScopeSeveralClusters, Withheld: true, Note: viewScopeSeveralNote}, nil
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: withheld,
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryScopeDeniedOrUnprovable {
			t.Fatalf("got status=%q, want scope_denied_or_unprovable", resp.Status)
		}
		if resp.ClusterScope == nil || resp.ClusterScope.State != ViewScopeSeveralClusters {
			t.Fatalf("clusterScope = %+v, want several_clusters", resp.ClusterScope)
		}
		if len(q.instantCalls) != 0 {
			t.Fatalf("withheld scope still executed %d data queries", len(q.instantCalls))
		}
	})

	t.Run("exporter_absent", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(string) (*prom.QueryResult, error) {
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: labeledClusterScopeResolver("prod-a"),
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryExporterAbsent || len(resp.Devices) != 0 {
			t.Fatalf("got status=%q devices=%d, want exporter_absent/0", resp.Status, len(resp.Devices))
		}
		// Ensure presence probe honored the cluster scope filter.
		for _, call := range q.instantCalls {
			if !strings.Contains(call, `cluster="prod-a"`) {
				t.Fatalf("presence query missed cluster scope filter: %s", call)
			}
		}
	})

	t.Run("no_series_for_target", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, target, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Status != GPUTelemetryNoSeriesForTarget || len(resp.Devices) != 0 {
			t.Fatalf("got status=%q devices=%d, want no_series_for_target/0", resp.Status, len(resp.Devices))
		}
	})
}

func TestGPU_AttributionProvenance_ExportedLabelsAndRecreatedPod(t *testing.T) {
	now := time.Unix(1700000100, 0)
	cache := initGPUCache(t,
		gpuNode("gpu-attr-1", "4", nil, nil, nil),
		gpuPod("ml", "train-verified", "uid-live-1", "gpu-attr-1", nil, nil),
		gpuPod("ml", "train-nameonly", "uid-live-2", "gpu-attr-1", nil, nil),
		gpuPod("ml", "train-recreated", "uid-new-999", "gpu-attr-1", nil, nil),
	)

	// honor_labels: false -> Prometheus puts dcgm-exporter in pod/namespace and
	// workload identity in exported_pod/exported_namespace.
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
				// GPU 0: exported_pod + exported_namespace + matching pod_uid -> uid_verified
				{
					Labels: map[string]string{
						"Hostname": "gpu-attr-1", "gpu": "0", "UUID": "GPU-a0",
						"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-xyz",
						"exported_namespace": "ml", "exported_pod": "train-verified", "pod_uid": "uid-live-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.70}},
				},
				// GPU 1: exported_pod without pod_uid -> name_matched (never promoted!)
				{
					Labels: map[string]string{
						"Hostname": "gpu-attr-1", "gpu": "1", "UUID": "GPU-a1",
						"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-xyz",
						"exported_namespace": "ml", "exported_pod": "train-nameonly",
					},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.50}},
				},
				// GPU 2: idle GPU under honor_labels: false (exported_pod empty; pod is dcgm-exporter!) -> device_only
				{
					Labels: map[string]string{
						"Hostname": "gpu-attr-1", "gpu": "2", "UUID": "GPU-a2",
						"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-xyz",
					},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.0}},
				},
				// GPU 3: recreated Pod whose series still carries old pod_uid -> PodUIDMismatch + device_only
				{
					Labels: map[string]string{
						"Hostname": "gpu-attr-1", "gpu": "3", "UUID": "GPU-a3",
						"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-xyz",
						"exported_namespace": "ml", "exported_pod": "train-recreated", "pod_uid": "uid-old-111",
					},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.05}},
				},
			}}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-attr-1"}, gpuTelemetryOptions{now: now})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if len(resp.Devices) != 4 {
		t.Fatalf("devices = %d, want 4", len(resp.Devices))
	}

	// GPU 0: uid_verified via exported_*
	d0 := resp.Devices[0]
	if d0.Provenance != GPUProvenanceUIDVerified || d0.Pod == nil || d0.Pod.Name != "train-verified" || d0.Pod.UID != "uid-live-1" {
		t.Fatalf("gpu0 = %+v, want uid_verified train-verified", d0)
	}
	if d0.Labels.PodLabel != "exported_pod" || d0.Labels.NamespaceLabel != "exported_namespace" || !d0.Labels.HasPodUIDLabel {
		t.Fatalf("gpu0 labels = %+v", d0.Labels)
	}

	// GPU 1: name_matched
	d1 := resp.Devices[1]
	if d1.Provenance != GPUProvenanceNameMatched || d1.Pod == nil || d1.Pod.Name != "train-nameonly" || d1.Labels.HasPodUIDLabel {
		t.Fatalf("gpu1 = %+v, want name_matched train-nameonly", d1)
	}

	// GPU 2: idle GPU under honor_labels:false -> NOT misattributed to dcgm-exporter!
	d2 := resp.Devices[2]
	if d2.Provenance != GPUProvenanceDeviceOnly || d2.Pod != nil || d2.ReadingScope != GPUReadingScopeDevice {
		t.Fatalf("gpu2 = %+v, want device_only with nil Pod (never dcgm-exporter)", d2)
	}

	// GPU 3: recreated Pod UID mismatch -> never promoted to uid_verified or name_matched
	d3 := resp.Devices[3]
	if d3.Provenance != GPUProvenanceDeviceOnly || !d3.PodUIDMismatch || d3.Pod != nil {
		t.Fatalf("gpu3 = %+v, want device_only + PodUIDMismatch=true", d3)
	}

	// Querying workload telemetry for the recreated Pod must exclude stale pod_uid series -> no_series_for_target.
	podScope := PodScopeFromPods("Pod", "ml", "train-recreated", []*corev1.Pod{
		gpuPod("ml", "train-recreated", "uid-new-999", "gpu-attr-1", nil, nil),
	}, 1)
	qWorkload := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
				Labels: map[string]string{
					"Hostname": "gpu-attr-1", "gpu": "3", "UUID": "GPU-a3",
					"exported_namespace": "ml", "exported_pod": "train-recreated", "pod_uid": "uid-old-111",
				},
				DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.05}},
			}}}, nil
		},
	}
	wResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: qWorkload, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "ml", Name: "train-recreated"}, gpuTelemetryOptions{now: now, podScope: &podScope})
	if err != nil {
		t.Fatalf("workload collectGPUTelemetry: %v", err)
	}
	if wResp.Status != GPUTelemetryNoSeriesForTarget {
		t.Fatalf("recreated pod status = %q, want no_series_for_target", wResp.Status)
	}
}

func TestGPU_RangeSampleMetadata_PodTransitionAndGaps(t *testing.T) {
	start := time.Unix(1700000000, 0)
	end := time.Unix(1700000600, 0)
	step := 60 * time.Second
	cache := initGPUCache(t,
		gpuNode("gpu-rng-1", "1", nil, nil, nil),
		gpuPod("ml", "train-0", "uid-v2", "gpu-rng-1", nil, nil),
	)
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{
				// Earlier Pod incarnation (uid-v1) at t=0, t=60
				{
					Labels: map[string]string{
						"Hostname": "gpu-rng-1", "gpu": "0", "UUID": "GPU-r0",
						"namespace": "ml", "pod": "train-0", "pod_uid": "uid-v1",
					},
					DataPoints: []prom.DataPoint{
						{Timestamp: 1700000000, Value: 0.02},
						{Timestamp: 1700000060, Value: 0.01},
					},
				},
				// Gap of 240s, then recreated Pod incarnation (uid-v2) at t=300, t=540
				{
					Labels: map[string]string{
						"Hostname": "gpu-rng-1", "gpu": "0", "UUID": "GPU-r0",
						"namespace": "ml", "pod": "train-0", "pod_uid": "uid-v2",
					},
					DataPoints: []prom.DataPoint{
						{Timestamp: 1700000300, Value: 0.0},
						{Timestamp: 1700000540, Value: 0.0},
					},
				},
			}}, nil
		},
	}

	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
		q: q, resolve: singleClusterScopeResolver(), cache: cache,
	}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-rng-1"}, gpuTelemetryOptions{
		rangeName: "10m", useRange: true, start: start, end: end, step: step, now: end,
	})
	if err != nil {
		t.Fatalf("collectGPUTelemetry: %v", err)
	}
	if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
		t.Fatalf("status=%q devices=%d", resp.Status, len(resp.Devices))
	}
	d := resp.Devices[0]
	if d.SampleCount != 4 || len(d.Samples) != 4 {
		t.Fatalf("samples = (%d, %d), want 4", d.SampleCount, len(d.Samples))
	}
	if d.FirstSampleTimestamp != 1700000000 || d.LastSampleTimestamp != 1700000540 {
		t.Fatalf("timestamps = [%d..%d]", d.FirstSampleTimestamp, d.LastSampleTimestamp)
	}
	if d.MaxSampleGapSeconds != 240 {
		t.Fatalf("maxSampleGapSeconds = %d, want 240", d.MaxSampleGapSeconds)
	}
	if len(d.DistinctPodUIDs) != 2 || d.DistinctPodUIDs[0] != "uid-v1" || d.DistinctPodUIDs[1] != "uid-v2" {
		t.Fatalf("distinctPodUids = %v, want [uid-v1 uid-v2]", d.DistinctPodUIDs)
	}
	if d.Provenance != GPUProvenanceUIDVerified || d.Pod == nil || d.Pod.UID != "uid-v2" {
		t.Fatalf("latest attribution = (%q, %+v), want uid_verified uid-v2", d.Provenance, d.Pod)
	}
}

func TestGPU_SharingModes_MIG_TimeSliced_HAMi_Unknown(t *testing.T) {
	now := time.Unix(1700000100, 0)
	tsNode := gpuNode("gpu-ts-1", "1",
		map[string]string{
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.count":            "1",
		},
		nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
	)
	hamiNode := gpuNode("gpu-hami-1", "1",
		map[string]string{"nvidia.com/gpu.count": "1"},
		map[string]string{"hami.io/node-nvidia-register": `[{"id":"GPU-hami-0"}]`},
		corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu"):    resource.MustParse("10"),
			corev1.ResourceName("nvidia.com/gpumem"): resource.MustParse("81920"),
		},
	)
	migNode := gpuNode("gpu-mig-1", "1",
		map[string]string{"nvidia.com/mig.strategy": "mixed"},
		nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("2")},
	)
	cache := initGPUCache(t,
		tsNode,
		hamiNode,
		migNode,
		gpuPod("alpha", "ts-pod-a", "uid-ts-a", "gpu-ts-1", nil, nil),
		gpuPod("beta", "ts-pod-b", "uid-ts-b", "gpu-ts-1", nil, nil),
		gpuPod("alpha", "hami-pod-a", "uid-hami-a", "gpu-hami-1", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu"):    resource.MustParse("1"),
			corev1.ResourceName("nvidia.com/gpumem"): resource.MustParse("16384"),
		}, nil),
		gpuPod("alpha", "mig-pod-0", "uid-mig-0", "gpu-mig-1", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil),
		gpuPod("alpha", "mig-pod-1", "uid-mig-1", "gpu-mig-1", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil),
	)

	t.Run("mig_two_slices_one_physical_card", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"Hostname": "gpu-mig-1", "gpu": "0", "UUID": "GPU-mig-phys-0",
							"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb",
							"namespace": "alpha", "pod": "mig-pod-0", "pod_uid": "uid-mig-0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.35}},
					},
					{
						Labels: map[string]string{
							"Hostname": "gpu-mig-1", "gpu": "0", "UUID": "GPU-mig-phys-0",
							"GPU_I_ID": "4", "GPU_I_PROFILE": "1g.10gb",
							"namespace": "alpha", "pod": "mig-pod-1", "pod_uid": "uid-mig-1",
						},
						DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.60}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-mig-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.PhysicalDeviceCount != 1 || resp.LogicalDeviceCount != 2 {
			t.Fatalf("counts phys=%d logical=%d, want 1/2", resp.PhysicalDeviceCount, resp.LogicalDeviceCount)
		}
		for _, d := range resp.Devices {
			if d.SharingMode != GPUSharingMIG || d.MIGProfile != "1g.10gb" || d.Provenance != GPUProvenanceUIDVerified || d.DeviceScopeOnly {
				t.Fatalf("mig device = %+v", d)
			}
		}
	})

	t.Run("time_sliced_device_scope_honesty_and_workload_read", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				// Even if DCGM labels one pod on a time-sliced device, Radar must NOT
				// promote to pod attribution or divide 80% across the 2 co-resident pods.
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-ts-1", "gpu": "0", "UUID": "GPU-ts-phys-0",
						"namespace": "alpha", "pod": "ts-pod-a", "pod_uid": "uid-ts-a",
					},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.80}},
				}}}, nil
			},
		}
		podScope := PodScopeFromPods("Pod", "alpha", "ts-pod-a", []*corev1.Pod{
			gpuPod("alpha", "ts-pod-a", "uid-ts-a", "gpu-ts-1", nil, nil),
		}, 1)
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "alpha", Name: "ts-pod-a"}, gpuTelemetryOptions{
			now:         now,
			podScope:    &podScope,
			canReadNode: true,
			canReadPod: func(ns string) bool {
				return ns == "alpha"
			},
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryAvailable || resp.PhysicalDeviceCount != 1 || len(resp.Devices) != 1 {
			t.Fatalf("status=%q phys=%d len=%d", resp.Status, resp.PhysicalDeviceCount, len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice || !d.DeviceScopeOnly {
			t.Fatalf("time-sliced device = %+v", d)
		}
		if d.Provenance != GPUProvenanceDeviceOnly || d.Pod != nil {
			t.Fatalf("time-sliced device must remain device_only with nil Pod, got prov=%q pod=%+v", d.Provenance, d.Pod)
		}
		if d.ComputePercent == nil || *d.ComputePercent != 80 {
			t.Fatalf("computePercent = %v, want full physical 80 (never divided)", d.ComputePercent)
		}
		if d.SharingNotice == "" {
			t.Fatalf("expected non-empty SharingNotice for time-sliced GPU")
		}
		if len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "ts-pod-a" || d.CoResidentWithheld != 1 {
			t.Fatalf("coResidentPods=%+v withheld=%d, want [alpha/ts-pod-a] + 1 withheld (beta)", d.CoResidentPods, d.CoResidentWithheld)
		}
	})

	t.Run("hami_device_scope_honesty", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtil), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     map[string]string{"Hostname": "gpu-hami-1", "gpu": "0", "UUID": "GPU-hami-0"},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 65}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-hami-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingHAMi || d.ReadingScope != GPUReadingScopeDevice || !d.DeviceScopeOnly || resp.PhysicalDeviceCount != 1 {
			t.Fatalf("hami device = %+v phys=%d", d, resp.PhysicalDeviceCount)
		}
		if !strings.Contains(d.SharingNotice, "HAMi") {
			t.Fatalf("expected HAMi sharing notice, got %q", d.SharingNotice)
		}
	})

	t.Run("unknown_when_node_missing_from_cache", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     map[string]string{"Hostname": "gpu-uncached-9", "gpu": "0", "UUID": "GPU-unk-0"},
					DataPoints: []prom.DataPoint{{Timestamp: 1700000090, Value: 0.25}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-uncached-9"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Devices[0].SharingMode != GPUSharingUnknown {
			t.Fatalf("sharingMode = %q, want unknown", resp.Devices[0].SharingMode)
		}
	})
}

func TestGPU_HTTPRoutes_AuthGate_NoRawPromQL_And_PodRedaction(t *testing.T) {
	owner := func(kind, name string) metav1.OwnerReference {
		return scopeOwner(kind, name)
	}
	objects := []runtime.Object{
		gpuNode("gpu-node-1", "2", nil, nil, nil),
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer", UID: "trainer-uid"}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer-rs", UID: "trainer-rs-uid", OwnerReferences: []metav1.OwnerReference{owner("Deployment", "trainer")}}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer-rs-0", UID: "pod-alpha-uid", OwnerReferences: []metav1.OwnerReference{owner("ReplicaSet", "trainer-rs")}},
			Spec: corev1.PodSpec{
				NodeName:   "gpu-node-1",
				Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")}}}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		gpuPod("beta", "secret-job-0", "pod-beta-uid", "gpu-node-1", nil, nil),
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(objects...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	var seenQueries []string
	var mu sync.Mutex
	fakeProm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		if r.URL.Path == "/api/v1/query" && q == "up" {
			_, _ = w.Write([]byte(authProbeBody))
			return
		}
		mu.Lock()
		seenQueries = append(seenQueries, q)
		mu.Unlock()
		if strings.HasPrefix(q, "label_replace(") && strings.Contains(q, dcgmPresenceTagLabel) {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
			return
		}
		if strings.HasPrefix(q, "label_replace(") {
			// ResolveViewScope probe: single unlabeled cluster.
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
			return
		}
		if strings.Contains(q, dcgmMetricGREngineUtilRatio) {
			if strings.Contains(q, `exported_namespace="alpha"`) {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"Hostname":"gpu-node-1","gpu":"0","UUID":"GPU-0","namespace":"alpha","pod":"trainer-rs-0","pod_uid":"pod-alpha-uid"},"value":[1700000090,"0.55"]}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
				`{"metric":{"Hostname":"gpu-node-1","gpu":"0","UUID":"GPU-0","namespace":"alpha","pod":"trainer-rs-0","pod_uid":"pod-alpha-uid"},"value":[1700000090,"0.55"]},` +
				`{"metric":{"Hostname":"gpu-node-1","gpu":"1","UUID":"GPU-1","namespace":"beta","pod":"secret-job-0","pod_uid":"pod-beta-uid"},"value":[1700000090,"0.90"]}` +
				`]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	t.Cleanup(fakeProm.Close)

	client := NewClient(nil, nil, "gpu-http-test", nil, false, k8s.GetResourceCache())
	client.Configure(fakeProm.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)

	// 1. Denied caller gets 403 + scope_denied_or_unprovable and touches zero Prometheus queries.
	recordingGate(t, func(gateCall) bool { return false })
	for _, path := range []string{
		"/prometheus/gpu/cluster",
		"/prometheus/gpu/nodes/gpu-node-1",
		"/prometheus/gpu/workloads/Deployment/alpha/trainer",
		"/prometheus/gpu/workloads/Pod/alpha/trainer-rs-0",
	} {
		rec := getMetrics(t, h, path)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s denied status = %d, want 403", path, rec.Code)
		}
		var body GPUTelemetryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s decode denied body: %v", path, err)
		}
		if body.Status != GPUTelemetryScopeDeniedOrUnprovable || body.Error == "" {
			t.Fatalf("%s denied body = %+v, want scope_denied_or_unprovable + error", path, body)
		}
	}
	mu.Lock()
	if len(seenQueries) != 0 {
		t.Fatalf("denied callers sent %d Prometheus queries", len(seenQueries))
	}
	mu.Unlock()

	// 2. Node reader who can read alpha Pods (not beta Pods) sees beta Pod redacted on Node view.
	recordingGate(t, func(c gateCall) bool {
		if c.resource == "nodes" && c.verb == "get" {
			return true
		}
		return c.namespace == "alpha"
	})
	rec := getMetrics(t, h, "/prometheus/gpu/nodes/gpu-node-1?query=injected_raw_promql")
	if rec.Code != http.StatusOK {
		t.Fatalf("node status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var nodeResp GPUTelemetryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nodeResp); err != nil {
		t.Fatalf("decode node body: %v", err)
	}
	if nodeResp.Status != GPUTelemetryAvailable || len(nodeResp.Devices) != 2 {
		t.Fatalf("nodeResp = %+v", nodeResp)
	}
	if nodeResp.Devices[0].Pod == nil || nodeResp.Devices[0].Pod.Name != "trainer-rs-0" || nodeResp.Devices[0].Provenance != GPUProvenanceUIDVerified {
		t.Fatalf("alpha gpu0 = %+v, want visible uid_verified", nodeResp.Devices[0])
	}
	if nodeResp.Devices[1].Pod != nil || !nodeResp.Devices[1].PodAccessWithheld || nodeResp.Devices[1].Provenance != GPUProvenanceDeviceOnly {
		t.Fatalf("beta gpu1 = %+v, want redacted pod + device_only", nodeResp.Devices[1])
	}
	if nodeResp.Devices[1].ComputePercent == nil || *nodeResp.Devices[1].ComputePercent != 90 {
		t.Fatalf("beta gpu1 compute = %v, want 90 (device compute visible to node reader)", nodeResp.Devices[1].ComputePercent)
	}

	// Verify no raw PromQL passthrough occurred.
	mu.Lock()
	for _, q := range seenQueries {
		if strings.Contains(q, "injected_raw_promql") {
			t.Fatalf("raw PromQL query parameter leaked into Prometheus query: %s", q)
		}
	}
	mu.Unlock()

	// 3. Workload route resolves Deployment -> ReplicaSet -> Pod and returns alpha workload GPU.
	wRec := getMetrics(t, h, "/prometheus/gpu/workloads/Deployment/alpha/trainer")
	if wRec.Code != http.StatusOK {
		t.Fatalf("workload status = %d, want 200; body=%s", wRec.Code, wRec.Body.String())
	}
	var wResp GPUTelemetryResponse
	if err := json.Unmarshal(wRec.Body.Bytes(), &wResp); err != nil {
		t.Fatalf("decode workload body: %v", err)
	}
	if wResp.Status != GPUTelemetryAvailable || len(wResp.Devices) != 1 || wResp.Pods == nil || *wResp.Pods != 1 {
		t.Fatalf("workload resp = %+v", wResp)
	}

	// 4. Unsupported kind returns 400.
	badRec := getMetrics(t, h, "/prometheus/gpu/workloads/Node/alpha/gpu-node-1")
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported kind status = %d, want 400", badRec.Code)
	}
}

func TestGPU_CrossReviewRegressions(t *testing.T) {
	now := time.Unix(1700010000, 0)

	t.Run("workload_on_multi_gpu_timesliced_node_never_returns_foreign_gpus", func(t *testing.T) {
		node := gpuNode("gpu-ts-8", "8",
			map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing", "nvidia.com/gpu.count": "8"},
			nil,
			corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("32")},
		)
		cache := initGPUCache(t,
			node,
			gpuPod("alpha", "alpha-job", "uid-alpha", "gpu-ts-8", nil, nil),
			gpuPod("beta", "beta-secret", "uid-beta", "gpu-ts-8", nil, nil),
		)
		podScope := PodScopeFromPods("Pod", "alpha", "alpha-job", []*corev1.Pod{
			gpuPod("alpha", "alpha-job", "uid-alpha", "gpu-ts-8", nil, nil),
		}, 1)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				// Ensure no node-wide query was issued for workload scope.
				if strings.Contains(query, `Hostname="gpu-ts-8"`) || strings.Contains(query, `hostname="gpu-ts-8"`) {
					t.Fatalf("workload route must not issue node-wide query: %s", query)
				}
				// Even if the backend returned a foreign GPU alongside alpha's GPU,
				// workload filtering must drop GPU-1 and never list beta-secret as co-resident on GPU-0.
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"hostname": "gpu-ts-8", "gpu": "0", "UUID": "GPU-0",
							"namespace": "alpha", "pod": "alpha-job", "pod_uid": "uid-alpha",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.72}},
					},
					{
						Labels: map[string]string{
							"hostname": "gpu-ts-8", "gpu": "1", "UUID": "GPU-1",
							"namespace": "beta", "pod": "beta-secret", "pod_uid": "uid-beta",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.99}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "alpha", Name: "alpha-job"}, gpuTelemetryOptions{
			now: now, podScope: &podScope, canReadPod: func(ns string) bool { return ns == "alpha" },
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || resp.PhysicalDeviceCount != 1 {
			t.Fatalf("got status=%q len=%d phys=%d, want available/1/1", resp.Status, len(resp.Devices), resp.PhysicalDeviceCount)
		}
		d := resp.Devices[0]
		if d.UUID != "GPU-0" || !d.DeviceScopeOnly || d.SharingMode != GPUSharingTimeSliced || d.Pod != nil {
			t.Fatalf("unexpected device: %+v", d)
		}
		if d.CoResidentWithheld != 0 || len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "alpha-job" {
			t.Fatalf("multi-GPU coResidentPods=%+v withheld=%d, must not claim GPU-1 pods on GPU-0", d.CoResidentPods, d.CoResidentWithheld)
		}
	})

	t.Run("gpu_node_anchors_prioritize_gpu_nodes_and_preserve_late_target_beyond_50_nodes", func(t *testing.T) {
		var objs []runtime.Object
		for i := 0; i < 60; i++ {
			name := "aaa-cpu-" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
			objs = append(objs, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}})
		}
		for i := 0; i < 55; i++ {
			name := "gpu-node-" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
			objs = append(objs, gpuNode(name, "1", nil, nil, nil))
		}
		objs = append(objs, gpuNode("zzz-target-gpu", "1", nil, nil, nil))
		cache := initGPUCache(t, objs...)

		req := gpuViewScopeRequest(GPUTarget{Scope: "node", Kind: "Node", Name: "zzz-target-gpu"}, time.Hour, now, cache)
		if !req.Joined {
			t.Fatal("gpuViewScopeRequest must set Joined=true")
		}
		if !req.At.Equal(now) {
			t.Fatalf("gpuViewScopeRequest.At = %v, want %v", req.At, now)
		}
		for _, m := range req.Metrics {
			if len(m.AnchorValues) > viewScopeAnchorLimit {
				t.Fatalf("anchors exceeded limit: %d", len(m.AnchorValues))
			}
			foundTarget := false
			for _, a := range m.AnchorValues {
				if strings.HasPrefix(a, "aaa-cpu-") {
					t.Fatalf("CPU node %q leaked into GPU anchors", a)
				}
				if a == "zzz-target-gpu" {
					foundTarget = true
				}
			}
			if !foundTarget {
				t.Fatalf("target node zzz-target-gpu was dropped from anchors for %s", m.Name)
			}
		}
	})

	t.Run("exclusive_multi_gpu_node_without_gfd_label_not_marked_timesliced_on_workload_view", func(t *testing.T) {
		// Node without nvidia.com/gpu.count label (common on GKE/EKS without GFD).
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "eks-p4d-1"},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8")},
				Allocatable: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8")},
			},
		}
		pod := gpuPod("ml", "single-gpu-job", "uid-single", "eks-p4d-1", nil, nil)
		cache := initGPUCache(t, node, pod)
		podScope := PodScopeFromPods("Pod", "ml", "single-gpu-job", []*corev1.Pod{pod}, 1)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "eks-p4d-1", "gpu": "0", "UUID": "GPU-p4d-0",
						"namespace": "ml", "pod": "single-gpu-job", "pod_uid": "uid-single",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 15, Value: 0.88}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "ml", Name: "single-gpu-job"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingUnknown || d.DeviceScopeOnly || d.Provenance != GPUProvenanceUIDVerified {
			t.Fatalf("GFD-less multi-GPU node on workload route should report unknown (neither time_sliced nor unverified exclusive) with uid_verified: %+v", d)
		}
	})

	t.Run("mixed_mig_and_pending_pods_do_not_trigger_false_timesliced", func(t *testing.T) {
		node := gpuNode("gpu-mixed-mig", "2",
			map[string]string{"nvidia.com/gpu.count": "2", "nvidia.com/mig.strategy": "mixed"},
			nil,
			corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"):         resource.MustParse("1"),
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("7"),
			},
		)
		pendingPod := gpuPod("ml", "pending-gpu", "uid-pend", "gpu-mixed-mig", nil, nil)
		pendingPod.Status.Phase = corev1.PodPending
		objs := []runtime.Object{
			node,
			gpuPod("ml", "full-gpu-0", "uid-full-0", "gpu-mixed-mig", nil, nil),
			pendingPod,
		}
		for i := 0; i < 7; i++ {
			objs = append(objs, gpuPod("ml", "mig-p-"+string(rune('0'+i)), "uid-m-"+string(rune('0'+i)), "gpu-mixed-mig",
				corev1.ResourceList{corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1")}, nil))
		}
		cache := initGPUCache(t, objs...)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mixed-mig", "gpu": "1", "UUID": "GPU-full-1",
						"namespace": "ml", "pod": "full-gpu-0", "pod_uid": "uid-full-0",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.50}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-mixed-mig"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 || resp.Devices[0].SharingMode != GPUSharingExclusive {
			t.Fatalf("mixed-MIG exclusive GPU misclassified: %+v", resp.Devices)
		}
	})

	t.Run("mig_compute_instances_distinct_logical_one_physical", func(t *testing.T) {
		cache := initGPUCache(t, gpuNode("gpu-mig-ci", "1", nil, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-2g.20gb"): resource.MustParse("1"),
		}))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"hostname": "gpu-mig-ci", "gpu": "0", "UUID": "GPU-ci-phys",
							"GPU_I_ID": "3", "GPU_CI_ID": "0", "GPU_I_PROFILE": "2g.20gb",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.25}},
					},
					{
						Labels: map[string]string{
							"hostname": "gpu-mig-ci", "gpu": "0", "UUID": "GPU-ci-phys",
							"GPU_I_ID": "3", "GPU_CI_ID": "1", "GPU_I_PROFILE": "2g.20gb",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.75}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-mig-ci"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.PhysicalDeviceCount != 1 || resp.LogicalDeviceCount != 2 || len(resp.Devices) != 2 {
			t.Fatalf("MIG CI counts phys=%d logical=%d len=%d, want 1/2/2", resp.PhysicalDeviceCount, resp.LogicalDeviceCount, len(resp.Devices))
		}
		if resp.Devices[0].MIGComputeInstanceID != "0" || resp.Devices[1].MIGComputeInstanceID != "1" {
			t.Fatalf("MIG CI IDs = (%q, %q), want (0, 1)", resp.Devices[0].MIGComputeInstanceID, resp.Devices[1].MIGComputeInstanceID)
		}
	})

	t.Run("mixed_honor_labels_jobs_and_exported_namespace_with_direct_pod", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-job-a", "1", nil, nil, nil),
			gpuNode("gpu-job-b", "1", nil, nil, nil),
			gpuNode("gpu-job-c", "1", nil, nil, nil),
			gpuPod("ml", "pod-a", "uid-a", "gpu-job-a", nil, nil),
			gpuPod("ml", "pod-b", "uid-b", "gpu-job-b", nil, nil),
			gpuPod("ml", "pod-c", "uid-c", "gpu-job-c", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					// Job A: honor_labels: false
					{
						Labels: map[string]string{
							"job": "dcgm-a", "instance": "10.0.0.1:9400", "hostname": "gpu-job-a", "gpu": "0", "UUID": "GPU-ja",
							"namespace": "gpu-operator", "pod": "nvidia-dcgm-exporter-1",
							"exported_namespace": "ml", "exported_pod": "pod-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.40}},
					},
					// Job B: honor_labels: true in same Prometheus store!
					{
						Labels: map[string]string{
							"job": "dcgm-b", "instance": "10.0.0.2:9400", "hostname": "gpu-job-b", "gpu": "0", "UUID": "GPU-jb",
							"namespace": "ml", "pod": "pod-b", "pod_uid": "uid-b",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.60}},
					},
					// Job C: conflict only on namespace -> exported_namespace + direct pod
					{
						Labels: map[string]string{
							"job": "dcgm-c", "instance": "10.0.0.3:9400", "hostname": "gpu-job-c", "gpu": "0", "UUID": "GPU-jc",
							"namespace": "monitoring", "exported_namespace": "ml", "pod": "pod-c", "pod_uid": "uid-c",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.80}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "cluster"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 3 {
			t.Fatalf("devices = %d, want 3", len(resp.Devices))
		}
		for i, wantPod := range []string{"pod-a", "pod-b", "pod-c"} {
			if resp.Devices[i].Pod == nil || resp.Devices[i].Pod.Name != wantPod || resp.Devices[i].Provenance != GPUProvenanceUIDVerified {
				t.Fatalf("device[%d] = %+v, want uid_verified %s", i, resp.Devices[i], wantPod)
			}
		}
	})

	t.Run("legacy_exporter_pod_hostname_not_false_uid_mismatch", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("real-k8s-node-1", "1", nil, nil, nil),
			gpuPod("ml", "train-legacy", "uid-leg-1", "real-k8s-node-1", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtil), nil
				}
				// Legacy 2.x exporter without NODE_NAME emits its own Pod hostname in Hostname.
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "nvidia-dcgm-exporter-abcde", "gpu": "0", "UUID": "GPU-leg-h",
						"namespace": "ml", "pod": "train-legacy", "pod_uid": "uid-leg-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 70}},
				}}}, nil
			},
		}
		podScope := PodScopeFromPods("Pod", "ml", "train-legacy", []*corev1.Pod{
			gpuPod("ml", "train-legacy", "uid-leg-1", "real-k8s-node-1", nil, nil),
		}, 1)
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "ml", Name: "train-legacy"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || resp.Devices[0].Provenance != GPUProvenanceUIDVerified || resp.Devices[0].PodUIDMismatch {
			t.Fatalf("legacy pod hostname caused false mismatch: %+v", resp)
		}
	})

	t.Run("recreated_pod_old_uid_compute_never_merges_with_new_uid_fb", func(t *testing.T) {
		newPod := gpuPod("ml", "train-0", "uid-new", "gpu-1", nil, nil)
		newPod.CreationTimestamp = metav1.NewTime(time.Unix(now.Unix()-60, 0))
		cache := initGPUCache(t, gpuNode("gpu-1", "1", nil, nil, nil), newPod)
		podScope := PodScopeFromPods("Pod", "ml", "train-0", []*corev1.Pod{newPod}, 1)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes), nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					// Old Pod incarnation produced compute; new incarnation hasn't yet.
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-1", "gpu": "0", "UUID": "GPU-1",
							"namespace": "ml", "pod": "train-0", "pod_uid": "uid-old",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 120, Value: 0.95}},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricFBUsedBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-1", "gpu": "0", "UUID": "GPU-1",
							"namespace": "ml", "pod": "train-0", "pod_uid": "uid-new",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 4096}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "ml", Name: "train-0"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
			t.Fatalf("status=%q len=%d", resp.Status, len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.ComputePercent != nil {
			t.Fatalf("old UID compute leaked into recreated pod: %v", *d.ComputePercent)
		}
		if d.FBUsedBytes == nil || *d.FBUsedBytes != 4096 || d.Provenance != GPUProvenanceUIDVerified {
			t.Fatalf("expected new UID FB only, got %+v", d)
		}
	})

	t.Run("stale_pod_uid_in_unauthorized_namespace_never_leaks_in_distinctPodUids", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-sec-1", "1", nil, nil, nil),
			gpuPod("beta", "secret-recreated", "uid-beta-new", "gpu-sec-1", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-sec-1", "gpu": "0", "UUID": "GPU-s0",
						"namespace": "beta", "pod": "secret-recreated", "pod_uid": "uid-beta-old",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.33}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-sec-1"}, gpuTelemetryOptions{
			now: now, canReadPod: func(ns string) bool { return ns == "alpha" },
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if len(d.DistinctPodUIDs) != 0 || !d.PodAccessWithheld || d.Pod != nil {
			t.Fatalf("unauthorized stale pod UID leaked: %+v", d)
		}
	})

	t.Run("range_freshness_uses_wall_clock_now_not_truncated_end", func(t *testing.T) {
		// Simulate 14d range where end snapped 1h50m behind wall-clock now.
		realNow := time.Unix(1700100000, 0)
		truncatedEnd := realNow.Add(-110 * time.Minute)
		start := truncatedEnd.Add(-14 * 24 * time.Hour)
		cache := initGPUCache(t, gpuNode("gpu-14d", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					Labels:     map[string]string{"hostname": "gpu-14d", "gpu": "0", "UUID": "GPU-14d"},
					DataPoints: []prom.DataPoint{{Timestamp: truncatedEnd.Unix(), Value: 0.40}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-14d"}, gpuTelemetryOptions{
			rangeName: "14d", useRange: true, start: start, end: truncatedEnd, step: 2 * time.Hour, now: realNow,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		if resp.Devices[0].Fresh || resp.Devices[0].SampleAgeSeconds != 6600 {
			t.Fatalf("stale 14d range read fresh=%v age=%v, want false/6600", resp.Devices[0].Fresh, resp.Devices[0].SampleAgeSeconds)
		}
	})

	t.Run("mid_range_upgrade_preserves_legacy_history_and_reports_mixed_schema", func(t *testing.T) {
		start := time.Unix(now.Unix()-600, 0)
		end := now
		cache := initGPUCache(t, gpuNode("gpu-upg", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricDevGPUUtil), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmMetricDevGPUUtil) {
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
						Labels: map[string]string{"Hostname": "gpu-upg", "gpu": "0", "UUID": "GPU-u0"},
						DataPoints: []prom.DataPoint{
							{Timestamp: now.Unix() - 600, Value: 50},
							{Timestamp: now.Unix() - 300, Value: 60},
						},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
						Labels: map[string]string{"hostname": "gpu-upg", "gpu": "0", "UUID": "GPU-u0"},
						DataPoints: []prom.DataPoint{
							{Timestamp: now.Unix() - 300, Value: 0.65}, // v4.10 wins overlap!
							{Timestamp: now.Unix() - 60, Value: 0.70},
						},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "matrix"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "node", Kind: "Node", Name: "gpu-upg"}, gpuTelemetryOptions{
			rangeName: "10m", useRange: true, start: start, end: end, step: 60 * time.Second, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Schema != GPUSchemaMixed || len(resp.Devices) != 1 || len(resp.Devices[0].Samples) != 3 {
			t.Fatalf("mid-range upgrade = schema:%q samples:%d, want mixed/3", resp.Schema, len(resp.Devices[0].Samples))
		}
		if *resp.Devices[0].Samples[0].ComputePercent != 50 || *resp.Devices[0].Samples[1].ComputePercent != 65 || *resp.Devices[0].Samples[2].ComputePercent != 70 {
			t.Fatalf("unexpected merged timeline: %+v", resp.Devices[0].Samples)
		}
	})

	t.Run("uidless_recreated_pod_drops_samples_before_creation_time", func(t *testing.T) {
		newPod := gpuPod("ml", "train-uidless", "uid-live-2", "gpu-u1", nil, nil)
		newPod.CreationTimestamp = metav1.NewTime(time.Unix(now.Unix()-60, 0))
		cache := initGPUCache(t, gpuNode("gpu-u1", "1", nil, nil, nil), newPod)
		podScope := PodScopeFromPods("Pod", "ml", "train-uidless", []*corev1.Pod{newPod}, 1)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtil), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-u1", "gpu": "0", "UUID": "GPU-ul",
						"namespace": "ml", "pod": "train-uidless",
					},
					DataPoints: []prom.DataPoint{
						{Timestamp: now.Unix() - 120, Value: 99}, // before pod creation -> dropped
						{Timestamp: now.Unix() - 30, Value: 22},  // after pod creation -> kept
					},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: "workload", Kind: "Pod", Namespace: "ml", Name: "train-uidless"}, gpuTelemetryOptions{
			rangeName: "10m", useRange: true, start: time.Unix(now.Unix()-600, 0), end: now, step: 30 * time.Second, now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 || len(resp.Devices[0].Samples) != 1 || *resp.Devices[0].ComputePercent != 22 || resp.Devices[0].Provenance != GPUProvenanceNameMatched {
			t.Fatalf("uidless recreated pod = %+v, want 1 sample (22%%, name_matched)", resp.Devices)
		}
	})

	t.Run("pod_route_enforces_namespace_pin", func(t *testing.T) {
		core, err := k8score.NewResourceCache(k8score.CacheConfig{
			Client:          fake.NewClientset(gpuPod("alpha", "p1", "uid-p1", "gpu-1", nil, nil)),
			ResourceTypes:   map[string]bool{k8score.Pods: true},
			DeferredTypes:   map[string]bool{},
			NamespaceScoped: true,
			Namespace:       "alpha",
		})
		if err != nil {
			t.Fatalf("NewResourceCache: %v", err)
		}
		t.Cleanup(core.Stop)
		pinnedCache := &k8s.ResourceCache{ResourceCache: core}

		fakeProm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			if r.Form.Get("query") == "up" {
				_, _ = w.Write([]byte(authProbeBody))
				return
			}
			t.Fatalf("pinned cache must reject beta Pod before querying Prometheus, got %s", r.Form.Get("query"))
		}))
		t.Cleanup(fakeProm.Close)

		client := NewClient(nil, nil, "gpu-pin-test", nil, false, pinnedCache)
		client.Configure(fakeProm.URL, nil)
		t.Cleanup(func() { _ = client.Close() })
		SetAuthGate(nil)
		h := metricsRouter(client)

		rec := getMetrics(t, h, "/prometheus/gpu/workloads/Pod/beta/other-pod")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("out-of-pin pod status = %d, want 403; body=%s", rec.Code, rec.Body.String())
		}
		var body GPUTelemetryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body.Status != GPUTelemetryScopeDeniedOrUnprovable {
			t.Fatalf("out-of-pin status = %q, want scope_denied_or_unprovable", body.Status)
		}
	})

	t.Run("mps_sharing_strategy_fails_closed_device_scope_only", func(t *testing.T) {
		node := gpuNode("gpu-mps-1", "1", map[string]string{
			"nvidia.com/gpu.sharing-strategy": "mps",
			"nvidia.com/gpu.count":            "1",
		}, nil, corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")})
		pod := gpuPod("ml", "mps-worker", "uid-mps-1", "gpu-mps-1", nil, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mps-1", "gpu": "0", "UUID": "GPU-mps-0",
						"namespace": "ml", "pod": "mps-worker", "pod_uid": "uid-mps-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.55}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mps-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingUnknown || !d.DeviceScopeOnly || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("MPS node must fail closed as deviceScopeOnly: %+v", d)
		}
	})

	t.Run("absent_pod_lister_reports_unknown_not_exclusive", func(t *testing.T) {
		core, err := k8score.NewResourceCache(k8score.CacheConfig{
			Client:        fake.NewClientset(gpuNode("gpu-nopods-1", "1", nil, nil, nil)),
			ResourceTypes: map[string]bool{k8score.Nodes: true},
			DeferredTypes: map[string]bool{},
		})
		if err != nil {
			t.Fatalf("NewResourceCache: %v", err)
		}
		t.Cleanup(core.Stop)
		nodesOnlyCache := &k8s.ResourceCache{ResourceCache: core}
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     map[string]string{"hostname": "gpu-nopods-1", "gpu": "0", "UUID": "GPU-np-0"},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.12}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: nodesOnlyCache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-nopods-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 || resp.Devices[0].SharingMode != GPUSharingUnknown {
			t.Fatalf("absent pod lister fell through to %+v, want unknown", resp.Devices)
		}
	})

	t.Run("node_route_rejects_foreign_node_series_and_resolves_target", func(t *testing.T) {
		cache := initGPUCache(t, gpuNode("node-a", "1", nil, nil, nil), gpuNode("node-b", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					// Series matches node-a via live `node` label when Hostname is exporter pod name -> canonical node-a.
					{
						Labels:     map[string]string{"Hostname": "nvidia-dcgm-exporter-xyz", "node": "node-a", "gpu": "0", "UUID": "GPU-a0"},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.45}},
					},
					// Conflicting live nodes (Hostname=node-b is a live node) -> canonical is node-b, rejected on /nodes/node-a so it never appears under two nodes.
					{
						Labels:     map[string]string{"Hostname": "node-b", "node": "node-a", "gpu": "1", "UUID": "GPU-b1"},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.90}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "node-a"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 || resp.Devices[0].Node != "node-a" || resp.Devices[0].UUID != "GPU-a0" {
			t.Fatalf("node route returned wrong devices: %+v", resp.Devices)
		}
	})

	t.Run("node_route_redacts_pods_outside_cache_namespace_pin", func(t *testing.T) {
		core, err := k8score.NewResourceCache(k8score.CacheConfig{
			Client: fake.NewClientset(
				gpuNode("gpu-pin-node", "2", nil, nil, nil),
				gpuPod("alpha", "pod-alpha", "uid-a", "gpu-pin-node", nil, nil),
			),
			ResourceTypes:   map[string]bool{k8score.Nodes: true, k8score.Pods: true},
			DeferredTypes:   map[string]bool{},
			NamespaceScoped: true,
			Namespace:       "alpha",
		})
		if err != nil {
			t.Fatalf("NewResourceCache: %v", err)
		}
		t.Cleanup(core.Stop)
		pinnedCache := &k8s.ResourceCache{ResourceCache: core}

		fakeProm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			q := r.Form.Get("query")
			if q == "up" {
				_, _ = w.Write([]byte(authProbeBody))
				return
			}
			if strings.HasPrefix(q, "label_replace(") && strings.Contains(q, dcgmPresenceTagLabel) {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
				return
			}
			if strings.HasPrefix(q, "label_replace(") {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
				`{"metric":{"hostname":"gpu-pin-node","gpu":"0","UUID":"GPU-0","namespace":"alpha","pod":"pod-alpha","pod_uid":"uid-a"},"value":[1700000090,"0.50"]},` +
				`{"metric":{"hostname":"gpu-pin-node","gpu":"1","UUID":"GPU-1","namespace":"beta","pod":"pod-beta","pod_uid":"uid-b"},"value":[1700000090,"0.75"]}` +
				`]}}`))
		}))
		t.Cleanup(fakeProm.Close)

		client := NewClient(nil, nil, "gpu-node-pin-test", nil, false, pinnedCache)
		client.Configure(fakeProm.URL, nil)
		t.Cleanup(func() { _ = client.Close() })
		SetAuthGate(nil)
		h := metricsRouter(client)

		rec := getMetrics(t, h, "/prometheus/gpu/nodes/gpu-pin-node")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var resp GPUTelemetryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Devices) != 2 {
			t.Fatalf("devices = %d, want 2", len(resp.Devices))
		}
		if resp.Devices[0].Pod == nil || resp.Devices[0].Pod.Name != "pod-alpha" {
			t.Fatalf("alpha pod should remain visible: %+v", resp.Devices[0])
		}
		if resp.Devices[1].Pod != nil || !resp.Devices[1].PodAccessWithheld || len(resp.Devices[1].DistinctPodUIDs) != 0 {
			t.Fatalf("beta pod outside namespace pin must be redacted: %+v", resp.Devices[1])
		}
	})

	t.Run("fb_total_bytes_requires_same_timestamp_pair", func(t *testing.T) {
		cache := initGPUCache(t, gpuNode("gpu-fb-ts", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				if strings.Contains(query, dcgmMetricFBUsedBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     map[string]string{"hostname": "gpu-fb-ts", "gpu": "0", "UUID": "GPU-fb0"},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 60, Value: 1000}},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricFBFreeBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     map[string]string{"hostname": "gpu-fb-ts", "gpu": "0", "UUID": "GPU-fb0"},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 9000}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-fb-ts"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		if resp.Devices[0].FBTotalBytes != nil {
			t.Fatalf("mismatched-timestamp used+free must not synthesize fbTotalBytes, got %d", *resp.Devices[0].FBTotalBytes)
		}
	})

	t.Run("max_sample_gap_includes_range_start_and_single_point_gaps", func(t *testing.T) {
		start := time.Unix(now.Unix()-3600, 0)
		end := now
		cache := initGPUCache(t, gpuNode("gpu-gap-1", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
				// Device first appears 50 minutes (3000s) into a 1h window with a single point.
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					Labels:     map[string]string{"hostname": "gpu-gap-1", "gpu": "0", "UUID": "GPU-g0"},
					DataPoints: []prom.DataPoint{{Timestamp: start.Unix() + 3000, Value: 0.0}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-gap-1"}, gpuTelemetryOptions{
			rangeName: "1h", useRange: true, start: start, end: end, step: 60 * time.Second, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 || resp.Devices[0].MaxSampleGapSeconds != 3000 {
			t.Fatalf("maxSampleGapSeconds = %d, want 3000 (leading gap on single-point range)", resp.Devices[0].MaxSampleGapSeconds)
		}
	})

	t.Run("mig_time_sliced_fails_closed_device_scope_only", func(t *testing.T) {
		node := gpuNode("gpu-mig-ts", "1", map[string]string{
			"nvidia.com/mig-1g.10gb.replicas": "2",
		}, nil, corev1.ResourceList{corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("2")})
		pod := gpuPod("ml", "mig-ts-pod", "uid-mts-1", "gpu-mig-ts", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mig-ts", "gpu": "0", "UUID": "GPU-mig-ts-0",
						"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb",
						"namespace": "ml", "pod": "mig-ts-pod", "pod_uid": "uid-mts-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.42}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-ts"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingMIG || !d.DeviceScopeOnly || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("time-sliced MIG slice must stay deviceScopeOnly: %+v", d)
		}
	})

	t.Run("unauthorized_mismatched_pod_redacts_mismatch_flag_and_labels", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-red-1", "1", nil, nil, nil),
			gpuPod("beta", "secret-pod", "uid-live-beta", "gpu-red-1", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-red-1", "gpu": "0", "UUID": "GPU-r1",
						"namespace": "beta", "pod": "secret-pod", "pod_uid": "uid-stale-beta",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.20}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-red-1"}, gpuTelemetryOptions{
			now: now, canReadPod: func(ns string) bool { return ns == "alpha" },
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		d := resp.Devices[0]
		if d.PodUIDMismatch || d.Labels.PodLabel != "" || d.Labels.HasPodUIDLabel || !d.PodAccessWithheld || d.Pod != nil {
			t.Fatalf("unauthorized mismatch leaked metadata: %+v", d)
		}
	})

	t.Run("summary_attribution_aligned_with_compute_not_later_other_pod_fb", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-align-1", "2", nil, nil, nil),
			gpuPod("ml", "pod-a", "uid-a", "gpu-align-1", nil, nil),
			gpuPod("ml", "pod-b", "uid-b", "gpu-align-1", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes), nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-align-1", "gpu": "0", "UUID": "GPU-al0",
							"namespace": "ml", "pod": "pod-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 600, Value: 0.77}},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricFBUsedBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-align-1", "gpu": "0", "UUID": "GPU-al0",
							"namespace": "ml", "pod": "pod-b", "pod_uid": "uid-b",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 2048}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-align-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		d := resp.Devices[0]
		if d.Pod == nil || d.Pod.Name != "pod-a" || *d.ComputePercent != 77 {
			t.Fatalf("compute summary misattributed to later FB pod: %+v", d)
		}
		if d.FBUsedBytes != nil {
			t.Fatalf("other Pod's FB leaked into pod-a summary: fbUsedBytes=%d", *d.FBUsedBytes)
		}
		if d.Fresh || d.LastSampleTimestamp != now.Unix()-600 {
			t.Fatalf("fresh FB from pod-b masked stale compute: fresh=%v lastTS=%d want false/%d", d.Fresh, d.LastSampleTimestamp, now.Unix()-600)
		}
	})

	t.Run("range_wildcard_presence_uses_absent_over_time", func(t *testing.T) {
		var sawAbsent bool
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, "absent_over_time") {
					sawAbsent = true
					// Non-empty result from absent_over_time means zero DCGM series exist.
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     map[string]string{},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: 1}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{
			rangeName: "1h", useRange: true, start: now.Add(-time.Hour), end: now, step: time.Minute, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if !sawAbsent || resp.Status != GPUTelemetryExporterAbsent {
			t.Fatalf("sawAbsent=%v status=%q, want true/exporter_absent", sawAbsent, resp.Status)
		}
	})

	t.Run("workload_without_node_permission_hides_coresident_withheld_count", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-ts-rbac", "1", map[string]string{
				"nvidia.com/gpu.sharing-strategy": "time-slicing",
				"nvidia.com/gpu.replicas":         "2",
			}, nil, corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2"),
			}),
			gpuPod("alpha", "pod-alpha", "uid-alpha", "gpu-ts-rbac", nil, nil),
			gpuPod("beta", "pod-beta", "uid-beta", "gpu-ts-rbac", nil, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-ts-rbac", "gpu": "0", "UUID": "GPU-ts-rbac-0",
						"namespace": "alpha", "pod": "pod-alpha", "pod_uid": "uid-alpha",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.55}},
				}}}, nil
			},
		}
		podScope := PodScopeFromPods("Pod", "alpha", "pod-alpha", []*corev1.Pod{
			gpuPod("alpha", "pod-alpha", "uid-alpha", "gpu-ts-rbac", nil, nil),
		}, 1)
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "alpha", Name: "pod-alpha"}, gpuTelemetryOptions{
			now:         now,
			podScope:    &podScope,
			canReadNode: false,
			canReadPod:  func(ns string) bool { return ns == "alpha" },
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if !d.DeviceScopeOnly || d.CoResidentWithheld != 0 || len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "pod-alpha" {
			t.Fatalf("without get nodes, must not leak other-tenant withheld count: %+v", d)
		}
	})

	t.Run("all_mig_node_without_slice_labels_respects_sharing_and_slice_coresidency", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-mig-shared", "1", map[string]string{
				"nvidia.com/mig-1g.10gb.replicas": "2",
			}, nil, corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("4"),
			}),
			gpuPod("ml", "slice-a-pod", "uid-sa", "gpu-mig-shared", corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
			}, nil),
			gpuPod("ml", "other-slice-pod", "uid-sb", "gpu-mig-shared", corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
			}, nil),
		)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mig-shared", "gpu": "0", "UUID": "GPU-mig-sh-0",
						"namespace": "ml", "pod": "slice-a-pod", "pod_uid": "uid-sa",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.45}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-shared"}, gpuTelemetryOptions{
			now:         now,
			canReadNode: true,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.SharingMode != GPUSharingMIG || !d.DeviceScopeOnly || d.ReadingScope != GPUReadingScopeDevice {
			t.Fatalf("all-MIG time-sliced fallback must stay deviceScopeOnly: %+v", d)
		}
		if len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "slice-a-pod" {
			t.Fatalf("MIG slice coResidentPods must not pull unrelated slices from node inventory: %+v", d.CoResidentPods)
		}
	})

	t.Run("selector_parity_kubernetes_node_exported_pod_and_byte_batching", func(t *testing.T) {
		nodeQ := buildNodeDCGMQuery(dcgmMetricDevGPUUtil, "node-a", "")
		if !strings.Contains(nodeQ, `kubernetes_node="node-a"`) {
			t.Fatalf("buildNodeDCGMQuery missing kubernetes_node selector: %s", nodeQ)
		}
		wlQueries := buildWorkloadDCGMQueries(dcgmMetricDevGPUUtil, "", "ml", []string{"pod-1"})
		if len(wlQueries) != 1 || !strings.Contains(wlQueries[0], `exported_namespace="",namespace="ml",exported_pod=~"^(pod-1)$"`) {
			t.Fatalf("buildWorkloadDCGMQueries missing exported_pod + direct namespace branch: %v", wlQueries)
		}
		longPods := make([]string, 0, 80)
		for i := 0; i < 80; i++ {
			longPods = append(longPods, fmt.Sprintf("very-long-gpu-training-worker-pod-name-with-hash-%04d-abcdef1234", i))
		}
		batched := buildWorkloadDCGMQueries(dcgmMetricDevGPUUtil, "", "ml", longPods)
		if len(batched) < 3 {
			t.Fatalf("expected byte-aware batching to split 80 long pod names into >=3 queries, got %d", len(batched))
		}
		for i, qStr := range batched {
			if len(qStr) > gpuMaxBatchQueryBytes {
				t.Fatalf("batch %d length %d exceeds gpuMaxBatchQueryBytes %d", i, len(qStr), gpuMaxBatchQueryBytes)
			}
		}
	})

	t.Run("empty_workload_short_circuits_before_presence_probe", func(t *testing.T) {
		calls := 0
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				calls++
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		emptyScope := PodScope{Kind: "Deployment", Namespace: "ml", Name: "scaled-zero"}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "scaled-zero"}, gpuTelemetryOptions{
			now: now, podScope: &emptyScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryNoSeriesForTarget || calls != 0 {
			t.Fatalf("empty workload got status=%q calls=%d, want no_series_for_target/0", resp.Status, calls)
		}
	})

	t.Run("range_presence_probe_caps_14d_window_to_24h", func(t *testing.T) {
		var presenceQuery string
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					presenceQuery = query
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		_, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{
			rangeName: "14d", useRange: true, start: now.Add(-14 * 24 * time.Hour), end: now, step: 30 * time.Minute, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if !strings.Contains(presenceQuery, "[86400s]") || strings.Contains(presenceQuery, "1209600s") {
			t.Fatalf("14d range presence probe did not cap window to 24h (86400s): %s", presenceQuery)
		}
	})

	t.Run("http_5xx_error_sanitizes_upstream_url_and_body", func(t *testing.T) {
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				return nil, &prom.HTTPError{
					StatusCode: 502,
					URL:        "http://internal-prom.monitoring.svc:9090/api/v1/query?secret=1",
					Body:       []byte("raw backend html stack trace"),
				}
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(),
		}, GPUTarget{Scope: GPUTargetScopeCluster}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryQueryFailed {
			t.Fatalf("status=%q, want query_failed", resp.Status)
		}
		if !strings.Contains(resp.Reason, "HTTP 502") {
			t.Fatalf("reason=%q, want HTTP 502 status summary", resp.Reason)
		}
		if strings.Contains(resp.Reason, "internal-prom") || strings.Contains(resp.Reason, "stack trace") {
			t.Fatalf("reason leaked upstream URL or body: %q", resp.Reason)
		}
	})
}

func TestGPU_LivePrometheusEndpoint(t *testing.T) {
	endpoint := os.Getenv("RADAR_TEST_GPU_PROM_URL")
	if endpoint == "" {
		t.Skip("set RADAR_TEST_GPU_PROM_URL to a loopback Prometheus endpoint to run live check")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
		t.Fatalf("RADAR_TEST_GPU_PROM_URL must target loopback, got %q", endpoint)
	}
	cache := initGPUCache(t, gpuNode("demo-a100-1", "1", nil, nil, nil))
	client := NewClient(nil, nil, "gpu-live-check", nil, false, cache)
	client.Configure(endpoint, nil)
	t.Cleanup(func() { _ = client.Close() })
	SetAuthGate(nil)
	h := metricsRouter(client)

	for _, path := range []string{
		"/prometheus/gpu/cluster",
		"/prometheus/gpu/nodes/demo-a100-1",
		"/prometheus/gpu/nodes/demo-a100-1?range=1h",
	} {
		rec := getMetrics(t, h, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
		var resp GPUTelemetryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s decode: %v", path, err)
		}
		t.Logf("%s -> status=%s schema=%s clusterScope=%+v devices=%d reason=%q", path, resp.Status, resp.Schema, resp.ClusterScope, len(resp.Devices), resp.Reason)
		if resp.Status != GPUTelemetryExporterAbsent && resp.Status != GPUTelemetryAvailable && resp.Status != GPUTelemetryNoSeriesForTarget {
			t.Fatalf("%s unexpected status=%q reason=%q", path, resp.Status, resp.Reason)
		}
	}
}

// TestGPU_LiveSyntheticDCGMEndpoint verifies Radar's curated GPU HTTP handlers
// end-to-end against a real Prometheus server scraping a synthetic DCGM
// exporter (not real NVIDIA hardware). Opt-in via RADAR_TEST_GPU_PROM_SYNTHETIC_URL.
func TestGPU_LiveSyntheticDCGMEndpoint(t *testing.T) {
	endpoint := os.Getenv("RADAR_TEST_GPU_PROM_SYNTHETIC_URL")
	if endpoint == "" {
		t.Skip("set RADAR_TEST_GPU_PROM_SYNTHETIC_URL to a loopback Prometheus endpoint scraping synthetic DCGM metrics")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
		t.Fatalf("RADAR_TEST_GPU_PROM_SYNTHETIC_URL must target loopback, got %q", endpoint)
	}
	cache := initGPUCache(t,
		gpuNode("synth-v410-node", "2", nil, nil, nil),
		gpuNode("synth-legacy-node", "1", nil, nil, nil),
		gpuNode("synth-ts-node", "1", map[string]string{
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.count":            "1",
		}, nil, corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")}),
		gpuPod("rad-854-live-test", "synth-trainer-v410", "uid-synth-v410", "synth-v410-node", nil, nil),
		gpuPod("rad-854-live-test", "synth-legacy-job", "uid-synth-leg", "synth-legacy-node", nil, nil),
		gpuPod("rad-854-live-test", "synth-ts-alpha", "uid-synth-ts-a", "synth-ts-node", nil, nil),
		gpuPod("other-tenant", "synth-ts-beta", "uid-synth-ts-b", "synth-ts-node", nil, nil),
	)
	client := NewClient(nil, nil, "gpu-live-synth", nil, false, cache)
	client.Configure(endpoint, nil)
	t.Cleanup(func() { _ = client.Close() })
	SetAuthGate(nil)
	h := metricsRouter(client)

	fetch := func(path string) GPUTelemetryResponse {
		t.Helper()
		rec := getMetrics(t, h, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
		var resp GPUTelemetryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s decode: %v", path, err)
		}
		t.Logf("LIVE %s => %s", path, strings.TrimSpace(rec.Body.String()))
		return resp
	}

	// 1. Cluster view: mixed schema across v4.10 + legacy + time-sliced nodes.
	clusterResp := fetch("/prometheus/gpu/cluster")
	if clusterResp.Status != GPUTelemetryAvailable || clusterResp.Schema != GPUSchemaMixed || clusterResp.PhysicalDeviceCount != 4 {
		t.Fatalf("cluster = status:%q schema:%q phys:%d, want available/mixed/4", clusterResp.Status, clusterResp.Schema, clusterResp.PhysicalDeviceCount)
	}

	// 2. v4.10 node: GPU 0 uid_verified 68% (GR_ENGINE_UTIL_RATIO preferred over 41% DEV_GPU_UTIL_RATIO); GPU 1 fresh 0% device_only.
	v410Resp := fetch("/prometheus/gpu/nodes/synth-v410-node")
	if v410Resp.Status != GPUTelemetryAvailable || v410Resp.Schema != GPUSchemaV410 || len(v410Resp.Devices) != 2 {
		t.Fatalf("v410 = status:%q schema:%q len:%d", v410Resp.Status, v410Resp.Schema, len(v410Resp.Devices))
	}
	if v410Resp.Devices[0].ComputePercent == nil || *v410Resp.Devices[0].ComputePercent != 68 || v410Resp.Devices[0].Provenance != GPUProvenanceUIDVerified || v410Resp.Devices[0].FBTotalBytes == nil || *v410Resp.Devices[0].FBTotalBytes != 85899345920 || v410Resp.Devices[0].SampleCount != 1 {
		t.Fatalf("v410 gpu0 = %+v, want 68%% uid_verified fbTotalBytes=85899345920 sampleCount=1", v410Resp.Devices[0])
	}
	if v410Resp.Devices[1].ComputePercent == nil || *v410Resp.Devices[1].ComputePercent != 0 || !v410Resp.Devices[1].Fresh || v410Resp.Devices[1].Provenance != GPUProvenanceDeviceOnly || v410Resp.Devices[1].FBTotalBytes == nil || *v410Resp.Devices[1].FBTotalBytes != 85899345920 {
		t.Fatalf("v410 gpu1 = %+v, want fresh 0%% device_only fbTotalBytes=85899345920", v410Resp.Devices[1])
	}

	// 3. Legacy 2.x-4.8 node: DEV_GPU_UTIL 74%, MiB -> bytes, name_matched.
	legResp := fetch("/prometheus/gpu/nodes/synth-legacy-node")
	if legResp.Status != GPUTelemetryAvailable || legResp.Schema != GPUSchemaLegacy || len(legResp.Devices) != 1 {
		t.Fatalf("legacy = status:%q schema:%q len:%d", legResp.Status, legResp.Schema, len(legResp.Devices))
	}
	if legResp.Devices[0].ComputePercent == nil || *legResp.Devices[0].ComputePercent != 74 || legResp.Devices[0].Provenance != GPUProvenanceNameMatched || *legResp.Devices[0].FBUsedBytes != 16384*mibToBytes {
		t.Fatalf("legacy gpu0 = %+v", legResp.Devices[0])
	}

	// 4. Time-sliced node: deviceScopeOnly=true, provenance=device_only, full 85% (never divided).
	tsResp := fetch("/prometheus/gpu/nodes/synth-ts-node")
	if tsResp.Status != GPUTelemetryAvailable || len(tsResp.Devices) != 1 {
		t.Fatalf("ts = %+v", tsResp)
	}
	if tsResp.Devices[0].SharingMode != GPUSharingTimeSliced || !tsResp.Devices[0].DeviceScopeOnly || tsResp.Devices[0].Pod != nil || *tsResp.Devices[0].ComputePercent != 85 {
		t.Fatalf("ts gpu0 = %+v", tsResp.Devices[0])
	}

	// 5. Workload Pod route (v4.10) + range query against real Prometheus TSDB.
	wlResp := fetch("/prometheus/gpu/workloads/Pod/rad-854-live-test/synth-trainer-v410?range=10m")
	if wlResp.Status != GPUTelemetryAvailable || len(wlResp.Devices) != 1 || len(wlResp.Devices[0].Samples) == 0 {
		t.Fatalf("workload range = %+v", wlResp)
	}

	// 6. Missing target while DCGM is active -> no_series_for_target.
	missResp := fetch("/prometheus/gpu/nodes/nonexistent-gpu-node")
	if missResp.Status != GPUTelemetryNoSeriesForTarget || len(missResp.Devices) != 0 {
		t.Fatalf("missing node = status:%q len:%d, want no_series_for_target/0", missResp.Status, len(missResp.Devices))
	}
}
