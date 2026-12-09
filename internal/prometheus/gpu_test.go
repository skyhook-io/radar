package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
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

func (f *fakeGPUQuerier) QueryAtPost(_ context.Context, query string, _ time.Time) (*prom.QueryResult, error) {
	f.mu.Lock()
	f.instantCalls = append(f.instantCalls, query)
	f.mu.Unlock()
	if f.onInstant != nil {
		return f.onInstant(query)
	}
	return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{}}, nil
}

func (f *fakeGPUQuerier) QueryRangePost(_ context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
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
	if resp.Schema != GPUSchemaOpenMetrics {
		t.Fatalf("schema = %q, want %q", resp.Schema, GPUSchemaOpenMetrics)
	}
	if resp.ObservedPhysicalDeviceCount != 1 || len(resp.Devices) != 1 {
		t.Fatalf("counts observedPhys=%d len=%d, want 1", resp.ObservedPhysicalDeviceCount, len(resp.Devices))
	}
	d := resp.Devices[0]
	if d.ComputePercent == nil || *d.ComputePercent != 64 {
		t.Fatalf("computePercent = %v, want 64 (GR_ENGINE_UTIL_RATIO preferred over DEV_GPU_UTIL_RATIO)", d.ComputePercent)
	}
	if d.ComputeMetricFamily != GPUMetricGREngineUtilRatio {
		t.Fatalf("compute metric family = %q, want %q", d.ComputeMetricFamily, GPUMetricGREngineUtilRatio)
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
	if d.Sharing != accelerators.SharingExclusive || d.ReadingScope != GPUReadingScopePod {
		t.Fatalf("sharing=%q readingScope=%q", d.Sharing, d.ReadingScope)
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
	if len(resp.Devices) != 2 || resp.ObservedPhysicalDeviceCount != 2 {
		t.Fatalf("devices=%d phys=%d, want 2", len(resp.Devices), resp.ObservedPhysicalDeviceCount)
	}
	// GPU 0: DEV_GPU_UTIL (already 0-100%), MiB -> bytes, pod_label_only (no pod_uid).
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
	if d0.Provenance != GPUProvenancePodLabelOnly {
		t.Fatalf("gpu0 provenance = %q, want pod_label_only", d0.Provenance)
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
	if resp.ObservedPhysicalDeviceCount != 1 || len(resp.Devices) != 1 {
		t.Fatalf("expected 1 deduplicated device, got observedPhys=%d len=%d", resp.ObservedPhysicalDeviceCount, len(resp.Devices))
	}
	d := resp.Devices[0]
	if d.ComputePercent == nil || *d.ComputePercent != 45 {
		t.Fatalf("computePercent = %v, want 45 (never double-summed)", d.ComputePercent)
	}
	if d.FBUsedBytes == nil || *d.FBUsedBytes != 1000000000 {
		t.Fatalf("fbUsedBytes = %v, want 1000000000 (openmetrics bytes, never double-summed)", d.FBUsedBytes)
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

	t.Run("scope_unprovable_distinct_from_no_dcgm_series", func(t *testing.T) {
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
		if resp.Status != GPUTelemetryScopeUnprovable {
			t.Fatalf("got status=%q, want scope_unprovable", resp.Status)
		}
		if resp.ClusterScope == nil || resp.ClusterScope.State != ViewScopeSeveralClusters {
			t.Fatalf("clusterScope = %+v, want several_clusters", resp.ClusterScope)
		}
		if len(q.instantCalls) != 0 {
			t.Fatalf("withheld scope still executed %d data queries", len(q.instantCalls))
		}
	})

	t.Run("no_dcgm_series", func(t *testing.T) {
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
		if resp.Status != GPUTelemetryNoDCGMSeries || len(resp.Devices) != 0 {
			t.Fatalf("got status=%q devices=%d, want no_dcgm_series/0", resp.Status, len(resp.Devices))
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
				// GPU 1: exported_pod without pod_uid -> pod_label_only (never promoted!)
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
				// GPU 3: recreated Pod whose series still carries old pod_uid -> AttributionMismatch + device_only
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

	// GPU 1: pod_label_only
	d1 := resp.Devices[1]
	if d1.Provenance != GPUProvenancePodLabelOnly || d1.Pod == nil || d1.Pod.Name != "train-nameonly" || d1.Pod.UID != "" {
		t.Fatalf("gpu1 = %+v, want pod_label_only train-nameonly", d1)
	}

	// GPU 2: idle GPU under honor_labels:false -> NOT misattributed to dcgm-exporter!
	d2 := resp.Devices[2]
	if d2.Provenance != GPUProvenanceDeviceOnly || d2.Pod != nil || d2.ReadingScope != GPUReadingScopeDevice {
		t.Fatalf("gpu2 = %+v, want device_only with nil Pod (never dcgm-exporter)", d2)
	}

	// GPU 3: recreated Pod UID mismatch -> never promoted to uid_verified or pod_label_only
	d3 := resp.Devices[3]
	if d3.Provenance != GPUProvenanceDeviceOnly || !d3.AttributionMismatch || d3.Pod != nil {
		t.Fatalf("gpu3 = %+v, want device_only + AttributionMismatch=true", d3)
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
		if resp.ObservedPhysicalDeviceCount != 1 || len(resp.Devices) != 2 {
			t.Fatalf("counts observedPhys=%d len=%d, want 1/2", resp.ObservedPhysicalDeviceCount, len(resp.Devices))
		}
		for _, d := range resp.Devices {
			if d.Sharing != accelerators.SharingMIG || d.MIGProfile != "1g.10gb" || d.Provenance != GPUProvenanceUIDVerified || d.ReadingScope != GPUReadingScopePod {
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
		if resp.Status != GPUTelemetryAvailable || resp.ObservedPhysicalDeviceCount != 1 || len(resp.Devices) != 1 {
			t.Fatalf("status=%q phys=%d len=%d", resp.Status, resp.ObservedPhysicalDeviceCount, len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice {
			t.Fatalf("time-sliced device = %+v", d)
		}
		if d.Provenance != GPUProvenanceDeviceOnly || d.Pod != nil {
			t.Fatalf("time-sliced device must remain device_only with nil Pod, got prov=%q pod=%+v", d.Provenance, d.Pod)
		}
		if d.ComputePercent == nil || *d.ComputePercent != 80 {
			t.Fatalf("computePercent = %v, want full physical 80 (never divided)", d.ComputePercent)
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
		if d.Sharing != accelerators.SharingHAMi || d.ReadingScope != GPUReadingScopeDevice || resp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("hami device = %+v phys=%d", d, resp.ObservedPhysicalDeviceCount)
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
		if resp.Devices[0].Sharing != accelerators.SharingUnknown {
			t.Fatalf("sharing = %q, want unknown", resp.Devices[0].Sharing)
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

	// 1. Denied caller gets 403 + access_denied and touches zero Prometheus queries.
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
		if body.Status != GPUTelemetryAccessDenied || body.Error == "" {
			t.Fatalf("%s denied body = %+v, want access_denied + error", path, body)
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

func TestGPU_SharingAttributionAndQuerySafety(t *testing.T) {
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
		if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || resp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("got status=%q len=%d phys=%d, want available/1/1", resp.Status, len(resp.Devices), resp.ObservedPhysicalDeviceCount)
		}
		d := resp.Devices[0]
		if d.UUID != "GPU-0" || d.ReadingScope != GPUReadingScopeDevice || d.Sharing != accelerators.SharingTimeSliced || d.Pod != nil {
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
		if d.Sharing != accelerators.SharingUnknown || d.ReadingScope != GPUReadingScopePod || d.Provenance != GPUProvenanceUIDVerified {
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
		if len(resp.Devices) != 1 || resp.Devices[0].Sharing != accelerators.SharingExclusive {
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
		if resp.ObservedPhysicalDeviceCount != 1 || len(resp.Devices) != 2 {
			t.Fatalf("MIG CI counts observedPhys=%d len=%d, want 1/2", resp.ObservedPhysicalDeviceCount, len(resp.Devices))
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
		if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || resp.Devices[0].Provenance != GPUProvenanceUIDVerified || resp.Devices[0].AttributionMismatch {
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
		if len(resp.Devices) != 1 || len(resp.Devices[0].Samples) != 1 || *resp.Devices[0].ComputePercent != 22 || resp.Devices[0].Provenance != GPUProvenancePodLabelOnly {
			t.Fatalf("uidless recreated pod = %+v, want 1 sample (22%%, pod_label_only)", resp.Devices)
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
		if body.Status != GPUTelemetryAccessDenied {
			t.Fatalf("out-of-pin status = %q, want access_denied", body.Status)
		}
	})

	t.Run("mps_sharing_strategy_reports_mps_and_device_scope", func(t *testing.T) {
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
		if d.Sharing != accelerators.SharingMPS || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("MPS node must report sharing=mps with device readingScope: %+v", d)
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
		if len(resp.Devices) != 1 || resp.Devices[0].Sharing != accelerators.SharingUnknown {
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
		if d.Sharing != accelerators.SharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("time-sliced MIG slice must report sharing=time_sliced with device scope: %+v", d)
		}
	})

	t.Run("unauthorized_mismatched_pod_redacts_mismatch_flag", func(t *testing.T) {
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
		if d.AttributionMismatch || !d.PodAccessWithheld || d.Pod != nil {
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
		if d.LastSampleTimestamp != now.Unix()-10 || d.Fresh || d.SampleAgeSeconds != 600 {
			t.Fatalf("stale compute with fresh FB got lastTS=%d fresh=%v age=%v, want %d / false / 600", d.LastSampleTimestamp, d.Fresh, d.SampleAgeSeconds, now.Unix()-10)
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
		if !sawAbsent || resp.Status != GPUTelemetryNoDCGMSeries {
			t.Fatalf("sawAbsent=%v status=%q, want true/no_dcgm_series", sawAbsent, resp.Status)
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
		if d.ReadingScope != GPUReadingScopeDevice || d.CoResidentWithheld != 0 || len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "pod-alpha" {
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
		if d.Sharing != accelerators.SharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice {
			t.Fatalf("all-MIG time-sliced fallback must report sharing=time_sliced with device scope: %+v", d)
		}
		if len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "slice-a-pod" {
			t.Fatalf("MIG slice coResidentPods must not pull unrelated slices from node inventory: %+v", d.CoResidentPods)
		}
	})

	t.Run("selector_parity_kubernetes_node_exported_pod_and_50_pod_batching", func(t *testing.T) {
		nodeQ := buildNodeDCGMQuery(dcgmMetricDevGPUUtil, "node-a", "")
		if !strings.Contains(nodeQ, `kubernetes_node="node-a"`) {
			t.Fatalf("buildNodeDCGMQuery missing kubernetes_node selector: %s", nodeQ)
		}
		wlQueries := buildWorkloadDCGMQueries(dcgmMetricDevGPUUtil, "", "ml", []string{"pod-1"})
		if len(wlQueries) != 1 || !strings.Contains(wlQueries[0], `exported_namespace="",namespace="ml",exported_pod=~"^(pod-1)$"`) {
			t.Fatalf("buildWorkloadDCGMQueries missing exported_pod + direct namespace branch: %v", wlQueries)
		}
		manyPods := make([]string, 0, 120)
		for i := 0; i < 120; i++ {
			manyPods = append(manyPods, fmt.Sprintf("gpu-worker-%04d", i))
		}
		batched := buildWorkloadDCGMQueries(dcgmMetricDevGPUUtil, "", "ml", manyPods)
		if len(batched) != 3 {
			t.Fatalf("expected 50-pod POST batching to split 120 short pods into 3 queries, got %d", len(batched))
		}
		longPods := make([]string, 0, 50)
		for i := 0; i < 50; i++ {
			name := fmt.Sprintf("gpu-training-worker-long-pod-name-%04d-%s", i, strings.Repeat("a", 41))
			if len(name) != 80 {
				t.Fatalf("expected 80-byte test pod name, got %d", len(name))
			}
			longPods = append(longPods, name)
		}
		longBatched := buildWorkloadDCGMQueries(dcgmMetricGREngineUtilRatio, "", "ml", longPods)
		if len(longBatched) < 2 {
			t.Fatalf("expected 50 x 80-byte pod names to split below prom.MaxWorkloadQueryBytes (%d), got %d query", prom.MaxWorkloadQueryBytes, len(longBatched))
		}
		for i, qStr := range longBatched {
			if len(qStr) > prom.MaxWorkloadQueryBytes {
				t.Fatalf("batch %d length %d exceeds prom.MaxWorkloadQueryBytes (%d)", i, len(qStr), prom.MaxWorkloadQueryBytes)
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

	t.Run("range_presence_probe_uses_full_14d_window_for_curated_metrics", func(t *testing.T) {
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
		wantWindow := "[" + promSeconds(14*24*time.Hour+chartImplicitLookback) + "]"
		if !strings.Contains(presenceQuery, wantWindow) {
			t.Fatalf("14d range presence probe did not cover full requested range %s: %s", wantWindow, presenceQuery)
		}
	})

	t.Run("nvidia_gpu_shared_resource_classified_as_time_sliced", func(t *testing.T) {
		node := gpuNode("gpu-shared-res", "1", nil, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("4"),
		})
		pod := gpuPod("ml", "shared-worker", "uid-shared-1", "gpu-shared-res", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("1"),
		}, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-shared-res", "gpu": "0", "uuid": "GPU-shared-lower-0",
						"namespace": "ml", "pod": "shared-worker", "pod_uid": "uid-shared-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.62}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-shared-res"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("nvidia.com/gpu.shared node must classify as time_sliced with device scope: %+v", d)
		}
		if d.UUID != "GPU-shared-lower-0" {
			t.Fatalf("lowercase uuid label not extracted: got %q, want GPU-shared-lower-0", d.UUID)
		}
		if len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "shared-worker" {
			t.Fatalf("pod requesting nvidia.com/gpu.shared missing from coResidentPods: %+v", d.CoResidentPods)
		}
	})

	t.Run("fb_total_skips_cross_pod_used_and_free_pair", func(t *testing.T) {
		cache := initGPUCache(t,
			gpuNode("gpu-fb-pair", "1", nil, nil, nil),
			gpuPod("ml", "pod-a", "uid-a", "gpu-fb-pair", nil, nil),
			gpuPod("ml", "pod-b", "uid-b", "gpu-fb-pair", nil, nil),
		)
		ts := now.Unix() - 10
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     map[string]string{"hostname": "gpu-fb-pair", "gpu": "0", "UUID": "GPU-fb0"},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.30}},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricFBUsedBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-fb-pair", "gpu": "0", "UUID": "GPU-fb0",
							"namespace": "ml", "pod": "pod-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 1024}},
					}}}, nil
				}
				if strings.Contains(query, dcgmMetricFBFreeBytes) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-fb-pair", "gpu": "0", "UUID": "GPU-fb0",
							"namespace": "ml", "pod": "pod-b", "pod_uid": "uid-b",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 4096}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-fb-pair"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		if resp.Devices[0].FBTotalBytes != nil {
			t.Fatalf("cross-Pod fbUsed/fbFree must not be summed into fbTotalBytes, got %d", *resp.Devices[0].FBTotalBytes)
		}
	})

	t.Run("dedicated_multi_gpu_node_without_gfd_count_and_single_active_card_not_marked_timesliced", func(t *testing.T) {
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "eks-h100-4"},
			Status: corev1.NodeStatus{
				Capacity:    corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
				Allocatable: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
			},
		}
		pod := gpuPod("ml", "job-0", "uid-job-0", "eks-h100-4", nil, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				// Only 1 of 4 physical cards emits telemetry right now.
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "eks-h100-4", "gpu": "0", "UUID": "GPU-h100-0",
						"namespace": "ml", "pod": "job-0", "pod_uid": "uid-job-0",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.70}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "eks-h100-4"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingUnknown || d.ReadingScope != GPUReadingScopePod || d.Provenance != GPUProvenanceUIDVerified {
			t.Fatalf("multi-GPU node without nvidia.com/gpu.count must report unknown (never false time_sliced): %+v", d)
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

func TestGPU_SharingParityWithAccelerators(t *testing.T) {
	now := time.Unix(1700000100, 0)
	cases := []struct {
		name             string
		labels           map[string]string
		annotations      map[string]string
		capacity         corev1.ResourceList
		dcgmLabels       map[string]string
		wantSharing      accelerators.SharingMode
		wantReadingScope GPUReadingScope
	}{
		{
			name:   "exclusive",
			labels: map[string]string{"nvidia.com/gpu.count": "2"},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2"),
			},
			wantSharing:      accelerators.SharingExclusive,
			wantReadingScope: GPUReadingScopePod,
		},
		{
			name: "exclusive_default_mig_strategy_single_unpartitioned_t4",
			labels: map[string]string{
				"nvidia.com/mig.strategy": "single",
				"nvidia.com/gpu.product":  "Tesla-T4",
				"nvidia.com/gpu.count":    "1",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
			},
			wantSharing:      accelerators.SharingExclusive,
			wantReadingScope: GPUReadingScopePod,
		},
		{
			name: "unlabeled",
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingUnknown,
			wantReadingScope: GPUReadingScopePod,
		},
		{
			name: "replicas_4_with_mps_capable_true",
			labels: map[string]string{
				"nvidia.com/gpu.count":    "1",
				"nvidia.com/gpu.replicas": "4",
				"nvidia.com/mps.capable":  "true",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "sharing_strategy_mps",
			labels: map[string]string{
				"nvidia.com/gpu.count":            "1",
				"nvidia.com/gpu.sharing-strategy": "mps",
				"nvidia.com/gpu.replicas":         "4",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingMPS,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "gpu_shared",
			labels: map[string]string{
				"nvidia.com/gpu.count":   "1",
				"nvidia.com/mps.capable": "true",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "product_shared_suffix",
			labels: map[string]string{
				"nvidia.com/gpu.count":   "1",
				"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB-SHARED",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "virtual_cap_exceeds_physical_count",
			labels: map[string]string{
				"nvidia.com/gpu.count": "2",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8"),
			},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "custom_sharing_strategy",
			labels: map[string]string{
				"nvidia.com/gpu.count":            "1",
				"nvidia.com/gpu.sharing-strategy": "custom-scheduler",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
			},
			wantSharing:      accelerators.SharingUnknown,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "invalid_replicas",
			labels: map[string]string{
				"nvidia.com/gpu.count":    "2",
				"nvidia.com/gpu.replicas": "0",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2"),
			},
			wantSharing:      accelerators.SharingUnknown,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name:   "mig_unshared",
			labels: map[string]string{"nvidia.com/gpu.count": "1"},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("2"),
			},
			dcgmLabels:       map[string]string{"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb"},
			wantSharing:      accelerators.SharingMIG,
			wantReadingScope: GPUReadingScopePod,
		},
		{
			name: "mig_time_sliced",
			labels: map[string]string{
				"nvidia.com/gpu.count":            "1",
				"nvidia.com/mig-1g.10gb.replicas": "2",
				"nvidia.com/mps.capable":          "true",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("4"),
			},
			dcgmLabels:       map[string]string{"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb"},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "mig_mps",
			labels: map[string]string{
				"nvidia.com/gpu.count":                    "1",
				"nvidia.com/mig-1g.10gb.sharing-strategy": "mps",
				"nvidia.com/mig-1g.10gb.replicas":         "2",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("4"),
			},
			dcgmLabels:       map[string]string{"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb"},
			wantSharing:      accelerators.SharingMPS,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name: "mig_product_shared_suffix",
			labels: map[string]string{
				"nvidia.com/gpu.count":           "1",
				"nvidia.com/mig-1g.10gb.product": "NVIDIA-A100-SXM4-80GB-MIG-1g.10gb-SHARED",
			},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("4"),
			},
			dcgmLabels:       map[string]string{"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb"},
			wantSharing:      accelerators.SharingTimeSliced,
			wantReadingScope: GPUReadingScopeDevice,
		},
		{
			name:        "hami",
			annotations: map[string]string{"hami.io/node-nvidia-register": "GPU-hami-0,10,46068,100,NVIDIA-L40S,0,true"},
			capacity: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/vgpu"): resource.MustParse("10"),
			},
			wantSharing:      accelerators.SharingHAMi,
			wantReadingScope: GPUReadingScopeDevice,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodeName := "parity-" + strings.ReplaceAll(tc.name, "_", "-")
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name:        nodeName,
					Labels:      tc.labels,
					Annotations: tc.annotations,
				},
				Status: corev1.NodeStatus{
					Capacity:    tc.capacity,
					Allocatable: tc.capacity,
				},
			}
			pod := gpuPod("ml", "worker-0", "uid-worker-0", nodeName, nil, nil)

			accelEntries := accelerators.ClassifyNode(node)
			if len(accelEntries) != 1 {
				t.Fatalf("accelerators.ClassifyNode = %d entries (%+v), want 1", len(accelEntries), accelEntries)
			}
			if accelEntries[0].Sharing != tc.wantSharing {
				t.Fatalf("accelerators.ClassifyNode sharing = %q, want %q", accelEntries[0].Sharing, tc.wantSharing)
			}

			cache := initGPUCache(t, node, pod)
			lbls := map[string]string{
				"hostname":  nodeName,
				"gpu":       "0",
				"UUID":      "GPU-parity-0",
				"namespace": "ml",
				"pod":       "worker-0",
				"pod_uid":   "uid-worker-0",
			}
			for k, v := range tc.dcgmLabels {
				lbls[k] = v
			}
			q := &fakeGPUQuerier{
				onInstant: func(query string) (*prom.QueryResult, error) {
					if strings.Contains(query, dcgmPresenceTagLabel) {
						return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
					}
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     lbls,
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.50}},
					}}}, nil
				},
			}
			resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
				q: q, resolve: singleClusterScopeResolver(), cache: cache,
			}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: nodeName}, gpuTelemetryOptions{now: now})
			if err != nil {
				t.Fatalf("collectGPUTelemetry: %v", err)
			}
			if len(resp.Devices) != 1 {
				t.Fatalf("telemetry devices = %d, want 1", len(resp.Devices))
			}
			dev := resp.Devices[0]
			if dev.Sharing != accelEntries[0].Sharing {
				t.Fatalf("surface drift: telemetry sharing=%q vs accelerators sharing=%q", dev.Sharing, accelEntries[0].Sharing)
			}
			if dev.ReadingScope != tc.wantReadingScope {
				t.Fatalf("readingScope = %q, want %q", dev.ReadingScope, tc.wantReadingScope)
			}

			// Verify wire JSON uses expected field names and does not emit logicalDeviceCount.
			raw, err := json.Marshal(resp)
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if _, ok := decoded["observedPhysicalDeviceCount"]; !ok {
				t.Fatalf("wire JSON missing observedPhysicalDeviceCount: %s", raw)
			}
			if _, ok := decoded["logicalDeviceCount"]; ok {
				t.Fatalf("wire JSON must not emit logicalDeviceCount: %s", raw)
			}
			devs := decoded["devices"].([]any)
			devMap := devs[0].(map[string]any)
			if devMap["sharing"] != string(tc.wantSharing) {
				t.Fatalf("wire JSON device.sharing = %v, want %q", devMap["sharing"], tc.wantSharing)
			}
			if _, ok := devMap["sharingMode"]; ok {
				t.Fatalf("wire JSON must not emit legacy sharingMode: %s", raw)
			}
		})
	}

	t.Run("hami_pod_on_mixed_node_does_not_override_identified_mig_slice", func(t *testing.T) {
		node := gpuNode("gpu-mig-hami-mixed", "2", map[string]string{
			"nvidia.com/gpu.count": "2",
		}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("2"),
			corev1.ResourceName("nvidia.com/gpu"):         resource.MustParse("1"),
		})
		migPod := gpuPod("ml", "mig-worker", "uid-mig-1", "gpu-mig-hami-mixed", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil)
		hamiPod := gpuPod("ml", "hami-worker", "uid-hami-1", "gpu-mig-hami-mixed", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpumem"): resource.MustParse("16384"),
		}, nil)
		cache := initGPUCache(t, node, migPod, hamiPod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mig-hami-mixed", "gpu": "0", "UUID": "GPU-mh-0",
						"GPU_I_ID": "3", "GPU_I_PROFILE": "1g.10gb",
						"namespace": "ml", "pod": "mig-worker", "pod_uid": "uid-mig-1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.40}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-hami-mixed"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingMIG || d.ReadingScope != GPUReadingScopePod || d.Provenance != GPUProvenanceUIDVerified {
			t.Fatalf("unshared MIG slice was overridden by sibling HAMi pod: %+v", d)
		}
	})

	t.Run("unmatched_dcgm_mig_profile_fails_closed_to_device_scope", func(t *testing.T) {
		node := gpuNode("gpu-mig-79gb", "1", nil, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-7g.80gb.shared"): resource.MustParse("4"),
		})
		pod := gpuPod("ml", "train-mig", "uid-mig-79", "gpu-mig-79gb", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-7g.80gb.shared"): resource.MustParse("1"),
		}, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mig-79gb", "gpu": "0", "UUID": "GPU-mig-79",
						"GPU_I_ID": "0", "GPU_I_PROFILE": "7g.79gb",
						"namespace": "ml", "pod": "train-mig", "pod_uid": "uid-mig-79",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.55}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-79gb"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingTimeSliced || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("unmatched DCGM MIG profile must fail closed to device scope: %+v", d)
		}
	})

	t.Run("uidless_placement_mismatch_sets_attribution_mismatch_and_filters_shared_workload", func(t *testing.T) {
		nodeA := gpuNode("gpu-place-a", "1", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		nodeAShared := gpuNode("gpu-place-shared-a", "4", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
		}, nil, nil)
		nodeB := gpuNode("gpu-place-b", "1", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		// Live Pod is scheduled on gpu-place-b, NOT gpu-place-a / gpu-place-shared-a.
		pod := gpuPod("ml", "moved-pod", "uid-moved", "gpu-place-b", nil, nil)
		cache := initGPUCache(t, nodeA, nodeAShared, nodeB, pod)

		// Node route: UID-less series on gpu-place-a must flag AttributionMismatch.
		qNode := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtil), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-place-a", "gpu": "0", "UUID": "GPU-pa-0",
						"namespace": "ml", "pod": "moved-pod",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 42}},
				}}}, nil
			},
		}
		nodeResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qNode, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-place-a"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry node: %v", err)
		}
		if len(nodeResp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(nodeResp.Devices))
		}
		d := nodeResp.Devices[0]
		if !d.AttributionMismatch || d.Provenance != GPUProvenanceDeviceOnly || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("uid-less placement mismatch must set attributionMismatch + device_only: %+v", d)
		}

		// Workload route on a shared device: series from gpu-place-shared-a must be dropped when live Pod is on gpu-place-b.
		podScope := PodScopeFromPods("Pod", "ml", "moved-pod", []*corev1.Pod{pod}, 1)
		qWorkload := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtil), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"Hostname": "gpu-place-shared-a", "gpu": "0", "UUID": "GPU-psa-0",
						"namespace": "ml", "pod": "moved-pod",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 75}},
				}}}, nil
			},
		}
		wlResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qWorkload, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "moved-pod"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry workload: %v", err)
		}
		if wlResp.Status != GPUTelemetryNoSeriesForTarget || len(wlResp.Devices) != 0 {
			t.Fatalf("shared device on wrong live node must be filtered out on workload route: status=%q devices=%+v", wlResp.Status, wlResp.Devices)
		}
		if strings.Contains(wlResp.Reason, "exporter is active") {
			t.Fatalf("empty reason must not claim exporter liveness: %q", wlResp.Reason)
		}
	})

	t.Run("runtime_coresidency_without_labels_reports_unknown_with_device_scope", func(t *testing.T) {
		node := gpuNode("gpu-coresident-unlabeled", "1", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		podA := gpuPod("ml", "worker-a", "uid-a", "gpu-coresident-unlabeled", nil, nil)
		podB := gpuPod("ml", "worker-b", "uid-b", "gpu-coresident-unlabeled", nil, nil)
		cache := initGPUCache(t, node, podA, podB)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				ts := now.Unix() - 10
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"hostname": "gpu-coresident-unlabeled", "gpu": "0", "UUID": "GPU-cr-0",
							"namespace": "ml", "pod": "worker-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.40}},
					},
					{
						Labels: map[string]string{
							"hostname": "gpu-coresident-unlabeled", "gpu": "0", "UUID": "GPU-cr-0",
							"namespace": "ml", "pod": "worker-b", "pod_uid": "uid-b",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.60}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-coresident-unlabeled"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingUnknown || d.ReadingScope != GPUReadingScopeDevice || d.Provenance != GPUProvenanceDeviceOnly || d.Pod != nil {
			t.Fatalf("runtime co-residency without labels must report sharing=unknown with device scope: %+v", d)
		}
	})

	t.Run("conflicting_count_and_replicas_fails_closed_to_device_scope_on_node_and_workload", func(t *testing.T) {
		node := gpuNode("gpu-conflict-1", "4", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		pod := gpuPod("ml", "worker-conflict", "uid-c1", "gpu-conflict-1", nil, nil)
		cache := initGPUCache(t, node, pod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-conflict-1", "gpu": "0", "UUID": "GPU-conf-0",
						"namespace": "ml", "pod": "worker-conflict", "pod_uid": "uid-c1",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.50}},
				}}}, nil
			},
		}
		nodeResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-conflict-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry node: %v", err)
		}
		if len(nodeResp.Devices) != 1 {
			t.Fatalf("node devices = %d, want 1", len(nodeResp.Devices))
		}
		d := nodeResp.Devices[0]
		if d.Sharing != accelerators.SharingUnknown || d.ReadingScope != GPUReadingScopeDevice || d.Provenance != GPUProvenanceDeviceOnly || d.Pod != nil {
			t.Fatalf("node conflicting count/replicas must fail closed to device scope: %+v", d)
		}

		podScope := PodScopeFromPods("Pod", "ml", "worker-conflict", []*corev1.Pod{pod}, 1)
		wlResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "worker-conflict"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry workload: %v", err)
		}
		if len(wlResp.Devices) != 1 {
			t.Fatalf("workload devices = %d, want 1", len(wlResp.Devices))
		}
		wd := wlResp.Devices[0]
		if wd.Sharing != accelerators.SharingUnknown || wd.ReadingScope != GPUReadingScopeDevice || wd.Provenance != GPUProvenanceDeviceOnly || wd.Pod != nil {
			t.Fatalf("workload conflicting count/replicas must fail closed to device scope: %+v", wd)
		}
	})

	t.Run("heterogeneous_l4_and_a100_mig_does_not_conflate_coresident_pods", func(t *testing.T) {
		node := gpuNode("gpu-hetero-mixed", "4", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
		}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu"):         resource.MustParse("4"),
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("7"),
		})
		l4Pod := gpuPod("ml", "l4-worker", "uid-l4", "gpu-hetero-mixed", nil, nil)
		migPod := gpuPod("ml", "a100-mig-worker", "uid-mig", "gpu-hetero-mixed", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil)
		cache := initGPUCache(t, node, l4Pod, migPod)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-hetero-mixed", "gpu": "0", "UUID": "GPU-l4-0",
						"namespace": "ml", "pod": "l4-worker", "pod_uid": "uid-l4",
					},
					DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.65}},
				}}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-hetero-mixed"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if len(d.CoResidentPods) != 1 || d.CoResidentPods[0].Name != "l4-worker" {
			t.Fatalf("heterogeneous L4+A100-MIG must not list A100 MIG pod as co-resident on L4: %+v", d.CoResidentPods)
		}
	})

	t.Run("long_range_no_dcgm_series_reason_mentions_1h_wildcard_probe", func(t *testing.T) {
		cache := initGPUCache(t, gpuNode("gpu-empty-14d", "1", nil, nil, nil))
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.HasPrefix(query, "absent_over_time(") {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix(), Value: 1}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-empty-14d"}, gpuTelemetryOptions{
			rangeName: "14d", useRange: true, start: now.Add(-14 * 24 * time.Hour), end: now, step: time.Hour, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if resp.Status != GPUTelemetryNoDCGMSeries || !strings.Contains(resp.Reason, "trailing 1h wildcard probe") {
			t.Fatalf("14d no_dcgm_series = (status=%q reason=%q), want trailing 1h wildcard probe note", resp.Status, resp.Reason)
		}
	})

	t.Run("mig_suppresses_phantom_parent_gpu_row_from_fe_gpu_dev_gpu_util_ratio", func(t *testing.T) {
		node := gpuNode("gpu-mig-v410", "1", map[string]string{"nvidia.com/gpu.count": "1"}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("2"),
		})
		podA := gpuPod("ml", "mig-a", "uid-ma", "gpu-mig-v410", nil, nil)
		podB := gpuPod("ml", "mig-b", "uid-mb", "gpu-mig-v410", nil, nil)
		cache := initGPUCache(t, node, podA, podB)
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricGREngineUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							Labels: map[string]string{
								"hostname": "gpu-mig-v410", "gpu": "0", "UUID": "GPU-mig-parent",
								"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
								"namespace": "ml", "pod": "mig-a", "pod_uid": "uid-ma",
							},
							DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.40}},
						},
						{
							Labels: map[string]string{
								"hostname": "gpu-mig-v410", "gpu": "0", "UUID": "GPU-mig-parent",
								"GPU_I_ID": "1", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
								"namespace": "ml", "pod": "mig-b", "pod_uid": "uid-mb",
							},
							DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.70}},
						},
					}}, nil
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					// FE_GPU parent-level series emitted by dcgm-exporter v4.9.0+/v4.10.0 alongside MIG slices.
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-v410", "gpu": "0", "UUID": "GPU-mig-parent",
						},
						DataPoints: []prom.DataPoint{{Timestamp: now.Unix() - 10, Value: 0.55}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-v410"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 2 || resp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("phantom parent-GPU row leaked into devices: len=%d phys=%d devices=%+v", len(resp.Devices), resp.ObservedPhysicalDeviceCount, resp.Devices)
		}
		for _, d := range resp.Devices {
			if d.MIGInstanceID == "" {
				t.Fatalf("expected only MIG slice rows, got parent row: %+v", d)
			}
		}
	})

	t.Run("shared_gpu_virtual_gpus_prefers_unattributed_device_series_and_fb_capacity_fallback", func(t *testing.T) {
		node := gpuNode("gpu-vgpus-1", "4", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
		}, nil, nil)
		podA := gpuPod("ml", "idle-pod", "uid-idle", "gpu-vgpus-1", nil, nil)
		podB := gpuPod("ml", "busy-pod", "uid-busy", "gpu-vgpus-1", nil, nil)
		cache := initGPUCache(t, node, podA, podB)
		ts := now.Unix() - 10
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes, dcgmMetricFBCapacityBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							// Per-process NVML series for an idle sharing pod (0%).
							Labels: map[string]string{
								"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0",
								"vgpu": "0", "namespace": "ml", "pod": "idle-pod", "pod_uid": "uid-idle",
							},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.0}},
						},
						{
							// True whole-device unattributed series (85%).
							Labels: map[string]string{
								"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0",
							},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.85}},
						},
					}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					// Only per-process FB_USED present (no unattributed FB_USED) -> must NOT pair with whole-GPU FB_FREE.
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0",
							"vgpu": "0", "namespace": "ml", "pod": "busy-pod", "pod_uid": "uid-busy",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 2_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBFreeBytes):
					// Whole-GPU FB_FREE cloned onto pod with vgpu label.
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0",
							"vgpu": "0", "namespace": "ml", "pod": "busy-pod", "pod_uid": "uid-busy",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 40_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBCapacityBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 80_000_000_000}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-vgpus-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.ComputePercent == nil || *d.ComputePercent != 85 {
			t.Fatalf("shared GPU compute = %v, want 85 (unattributed whole-device series over idle pod 0%%)", d.ComputePercent)
		}
		// Verify per-process vgpu FB_USED (2GB) is excluded from whole-device FBUsedBytes
		// rather than misreported as total GPU VRAM used, and FB_CAPACITY_BYTES supplies FBTotalBytes.
		if d.FBUsedBytes != nil {
			t.Fatalf("shared GPU fbUsedBytes = %v, want nil (per-process vgpu FB_USED must not be reported as whole-device)", *d.FBUsedBytes)
		}
		if d.FBTotalBytes == nil || *d.FBTotalBytes != 80_000_000_000 {
			t.Fatalf("shared GPU fbTotalBytes = %v, want 80000000000 from FB_CAPACITY_BYTES (never per-pod 2GB + whole-GPU 40GB)", d.FBTotalBytes)
		}
		if !strings.Contains(resp.Reason, "Framebuffer-used series") || !strings.Contains(resp.Reason, "ambiguous") {
			t.Fatalf("partial vgpu omission must surface in available response reason, got %q", resp.Reason)
		}

		// When unattributed whole-device compute AND FB_USED are both present
		// alongside vgpu series at the same timestamps, nothing is omitted and
		// resp.Reason stays empty.
		qBothUnattributed := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							Labels:     map[string]string{"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0"},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.85}},
						},
						{
							Labels:     map[string]string{"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0", "vgpu": "0", "namespace": "ml", "pod": "idle-pod", "pod_uid": "uid-idle"},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.0}},
						},
					}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							Labels:     map[string]string{"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0"},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 40_000_000_000}},
						},
						{
							Labels:     map[string]string{"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0", "vgpu": "0", "namespace": "ml", "pod": "busy-pod", "pod_uid": "uid-busy"},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 2_000_000_000}},
						},
					}}, nil
				case strings.Contains(query, dcgmMetricFBFreeBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels:     map[string]string{"hostname": "gpu-vgpus-1", "gpu": "0", "UUID": "GPU-vg-0", "vgpu": "0", "namespace": "ml", "pod": "busy-pod", "pod_uid": "uid-busy"},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 40_000_000_000}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		healthyResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qBothUnattributed, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-vgpus-1"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry healthy vgpu: %v", err)
		}
		if healthyResp.Status != GPUTelemetryAvailable || healthyResp.Reason != "" {
			t.Fatalf("healthy whole-device + vgpu response should have empty reason, got status=%q reason=%q", healthyResp.Status, healthyResp.Reason)
		}
		if len(healthyResp.Devices) != 1 || healthyResp.Devices[0].FBUsedBytes == nil || *healthyResp.Devices[0].FBUsedBytes != 40_000_000_000 {
			t.Fatalf("healthy whole-device FBUsedBytes = %+v, want 40000000000", healthyResp.Devices)
		}
	})

	t.Run("vgpu_label_proves_runtime_sharing_and_excludes_per_process_series_on_workload_and_unlabeled_nodes", func(t *testing.T) {
		node := gpuNode("gpu-vgpu-unlabeled", "1", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		pod := gpuPod("ml", "idle-vgpu", "uid-iv", "gpu-vgpu-unlabeled", nil, nil)
		cache := initGPUCache(t, node, pod)
		ts := now.Unix() - 10
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpu-unlabeled", "gpu": "0", "UUID": "GPU-vu-0",
							"vgpu": "0", "namespace": "ml", "pod": "idle-vgpu", "pod_uid": "uid-iv",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.0}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpu-unlabeled", "gpu": "0", "UUID": "GPU-vu-0",
							"vgpu": "0", "namespace": "ml", "pod": "idle-vgpu", "pod_uid": "uid-iv",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 2_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBFreeBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpu-unlabeled", "gpu": "0", "UUID": "GPU-vu-0",
							"vgpu": "0", "namespace": "ml", "pod": "idle-vgpu", "pod_uid": "uid-iv",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 40_000_000_000}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		podScope := PodScopeFromPods("Pod", "ml", "idle-vgpu", []*corev1.Pod{pod}, 1)
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "idle-vgpu"}, gpuTelemetryOptions{
			now: now, podScope: &podScope,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 1 {
			t.Fatalf("devices = %d, want 1", len(resp.Devices))
		}
		d := resp.Devices[0]
		if d.Sharing != accelerators.SharingUnknown || d.ReadingScope != GPUReadingScopeDevice || d.Pod != nil {
			t.Fatalf("vgpu label must force runtime sharing (unknown + device scope): %+v", d)
		}
		if d.ComputePercent != nil || d.FBUsedBytes != nil {
			t.Fatalf("per-process vgpu compute (0%%) and FB_USED (2GB) must not be emitted as whole-device readings: %+v", d)
		}
		if d.FBFreeBytes == nil || *d.FBFreeBytes != 40_000_000_000 {
			t.Fatalf("whole-GPU FB_FREE must be retained: %+v", d)
		}
		if resp.Status != GPUTelemetryAvailable || !strings.Contains(resp.Reason, "Compute utilization and framebuffer-used series") || !strings.Contains(resp.Reason, "ambiguous") {
			t.Fatalf("partial vgpu survival must surface ambiguous-provenance omission in reason, got status=%q reason=%q", resp.Status, resp.Reason)
		}
		if strings.Contains(resp.Reason, "only per-Pod readings") {
			t.Fatalf("reason must not overclaim confirmed per-Pod provenance: %q", resp.Reason)
		}

		// MIG process-memory lookup fallback (dcgm-exporter v4.9+): when process
		// collection falls back and clones FB_USED with the vgpu label while
		// GR_ENGINE_UTIL_RATIO and FB_FREE_BYTES survive, Radar must keep
		// withholding the ambiguous vgpu FB_USED and explain the omission.
		migNode := gpuNode("gpu-mig-vgpu-fb", "0", map[string]string{
			"nvidia.com/mig.strategy": "mixed",
		}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb.shared"): resource.MustParse("4"),
		})
		migCache := initGPUCache(t, migNode)
		qMigFallback := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricGREngineUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-vgpu-fb", "gpu": "0", "UUID": "GPU-mv-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
							"vgpu": "0", "namespace": "ml", "pod": "mig-pod", "pod_uid": "uid-mp",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.62}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-vgpu-fb", "gpu": "0", "UUID": "GPU-mv-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
							"vgpu": "0", "namespace": "ml", "pod": "mig-pod", "pod_uid": "uid-mp",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 4_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBFreeBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-vgpu-fb", "gpu": "0", "UUID": "GPU-mv-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
							"vgpu": "0", "namespace": "ml", "pod": "mig-pod", "pod_uid": "uid-mp",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 6_000_000_000}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		migResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qMigFallback, resolve: singleClusterScopeResolver(), cache: migCache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-vgpu-fb"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry mig vgpu fallback: %v", err)
		}
		if migResp.Status != GPUTelemetryAvailable || len(migResp.Devices) != 1 {
			t.Fatalf("mig fallback resp = (status=%q devices=%d), want available with 1 device", migResp.Status, len(migResp.Devices))
		}
		md := migResp.Devices[0]
		if md.ComputePercent == nil || *md.ComputePercent != 62 || md.FBUsedBytes != nil || md.FBFreeBytes == nil || *md.FBFreeBytes != 6_000_000_000 {
			t.Fatalf("mig fallback device = %+v, want compute=62 fbUsed=nil fbFree=6GB", md)
		}
		if !strings.Contains(migResp.Reason, "Framebuffer-used series") || !strings.Contains(migResp.Reason, "ambiguous") {
			t.Fatalf("mig fallback reason = %q, want ambiguous vgpu framebuffer-used omission explanation", migResp.Reason)
		}

		// Pod-stripped vgpu series (e.g. relabeling removed pod label) must still
		// be excluded from whole-device compute and FB_USED, and a workload whose
		// only matching series were per-process vGPU readings must get an explicit
		// shared-device reason rather than "no curated GPU series matched".
		qPodStripped := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpu-unlabeled", "gpu": "0", "UUID": "GPU-vu-0", "vgpu": "0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.15}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-vgpu-unlabeled", "gpu": "0", "UUID": "GPU-vu-0", "vgpu": "0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 1_048_576}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		strippedResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qPodStripped, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-vgpu-unlabeled"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry pod-stripped: %v", err)
		}
		if strippedResp.Status != GPUTelemetryNoSeriesForTarget || len(strippedResp.Devices) != 0 {
			t.Fatalf("pod-stripped vgpu per-process series must never leak as whole-device readings: %+v", strippedResp)
		}
		if !strings.Contains(strippedResp.Reason, "KubernetesVirtualGPUs") || !strings.Contains(strippedResp.Reason, "ambiguous") {
			t.Fatalf("reason = %q, want explicit KubernetesVirtualGPUs ambiguous-provenance explanation", strippedResp.Reason)
		}
		if strings.Contains(strippedResp.Reason, "only per-Pod readings") {
			t.Fatalf("reason must not overclaim confirmed per-Pod provenance: %q", strippedResp.Reason)
		}
	})

	t.Run("mig_parent_suppression_is_timestamp_scoped_preserving_pre_mig_history", func(t *testing.T) {
		node := gpuNode("gpu-mig-transition", "1", map[string]string{"nvidia.com/gpu.count": "1"}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		})
		cache := initGPUCache(t, node)
		tBefore := now.Unix() - 120
		tAfter := now.Unix() - 60
		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricDevGPUUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
				switch {
				case strings.Contains(query, dcgmMetricGREngineUtilRatio):
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-transition", "gpu": "0", "UUID": "GPU-trans-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
						},
						DataPoints: []prom.DataPoint{{Timestamp: tAfter, Value: 0.50}},
					}}}, nil
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-transition", "gpu": "0", "UUID": "GPU-trans-0",
						},
						DataPoints: []prom.DataPoint{
							{Timestamp: tBefore, Value: 0.80},
							{Timestamp: tAfter, Value: 0.50},
						},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "matrix"}, nil
				}
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-transition"}, gpuTelemetryOptions{
			rangeName: "10m", useRange: true, start: now.Add(-10 * time.Minute), end: now, step: time.Minute, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry: %v", err)
		}
		if len(resp.Devices) != 2 || resp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("want pre-MIG parent row + MIG slice row deduplicated to 1 physical GPU; got len=%d phys=%d devices=%+v", len(resp.Devices), resp.ObservedPhysicalDeviceCount, resp.Devices)
		}
		var parentRow *GPUDeviceTelemetry
		for i := range resp.Devices {
			if resp.Devices[i].MIGInstanceID == "" {
				parentRow = &resp.Devices[i]
			}
		}
		if parentRow == nil || len(parentRow.Samples) != 1 || parentRow.Samples[0].Timestamp != tBefore {
			t.Fatalf("parent row must keep only pre-MIG sample at %d and suppress %d: %+v", tBefore, tAfter, parentRow)
		}
	})

	t.Run("mig_fb_only_slice_preserves_parent_compute_and_keeps_gi_and_ci_distinct", func(t *testing.T) {
		node := gpuNode("gpu-mig-fb-only", "1", map[string]string{"nvidia.com/gpu.count": "1"}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		})
		cache := initGPUCache(t, node)
		t1 := now.Unix() - 60

		// Free-only MIG slice + parent GPU compute (81%), FB used, and FB capacity ->
		// preserve parent compute, parent FB used, and parent FBTotalBytes capacity
		// fallback while deduplicating physical count to 1.
		qFBOnly := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes, dcgmMetricFBFreeBytes, dcgmMetricFBCapacityBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricFBFreeBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
						},
						DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 6_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 4_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricFBCapacityBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 80_000_000_000}},
					}}}, nil
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
						},
						DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 0.81}},
					}}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		fbOnlyResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qFBOnly, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-fb-only"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry fb-only: %v", err)
		}
		if len(fbOnlyResp.Devices) != 2 || fbOnlyResp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("expected parent compute/used + MIG FB-free slice deduplicated to 1 physical GPU: len=%d phys=%d devices=%+v",
				len(fbOnlyResp.Devices), fbOnlyResp.ObservedPhysicalDeviceCount, fbOnlyResp.Devices)
		}
		foundParent := false
		for _, d := range fbOnlyResp.Devices {
			if d.MIGInstanceID == "" && d.ComputePercent != nil && *d.ComputePercent == 81 && d.FBUsedBytes != nil && *d.FBUsedBytes == 4_000_000_000 && d.FBTotalBytes != nil && *d.FBTotalBytes == 80_000_000_000 {
				foundParent = true
			}
		}
		if !foundParent {
			t.Fatalf("expected parent 81%% compute, 4GB FB used, and 80GB FBTotalBytes capacity fallback to survive when MIG slice only reports FB free: %+v", fbOnlyResp.Devices)
		}

		// FE_GPU_I (no GPU_CI_ID) and FE_GPU_CI (GPU_CI_ID="0") stay distinct so
		// GI-scoped metrics never merge onto a Pod-attributed CI row.
		qDistinctGICI := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes), nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
							"GPU_I_ID": "0", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
						},
						DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 0.60}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mig-fb-only", "gpu": "0", "UUID": "GPU-fbo-0",
						"GPU_I_ID": "0", "GPU_I_PROFILE": "1g.10gb",
					},
					DataPoints: []prom.DataPoint{{Timestamp: t1, Value: 3_000_000_000}},
				}}}, nil
			},
		}
		giCiResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qDistinctGICI, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mig-fb-only"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry distinct GI/CI: %v", err)
		}
		if len(giCiResp.Devices) != 2 || giCiResp.ObservedPhysicalDeviceCount != 1 {
			t.Fatalf("expected GI and CI rows to stay distinct (deduplicated to 1 physical card), got %+v", giCiResp.Devices)
		}
	})

	t.Run("pod_only_hami_does_not_override_mps_or_bleed_across_gpus_on_multi_gpu_node", func(t *testing.T) {
		mpsNode := gpuNode("gpu-mps-stale-hami", "2", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "2",
			"nvidia.com/gpu.sharing-strategy": "mps",
		}, nil, nil)
		staleHamiPod := gpuPod("ml", "stale-hami", "uid-sh", "gpu-mps-stale-hami", nil, map[string]string{
			"hami.io/vgpu-ids-new": "GPU-mps-0",
		})
		multiNode := gpuNode("gpu-multi-hami", "2", map[string]string{
			"nvidia.com/gpu.count":    "2",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		exclPod := gpuPod("ml", "excl-pod", "uid-ex", "gpu-multi-hami", nil, nil)
		hamiPod := gpuPod("ml", "hami-pod", "uid-hm", "gpu-multi-hami", nil, map[string]string{
			"hami.io/vgpu-ids-new": "GPU-multi-1",
		})
		cache := initGPUCache(t, mpsNode, staleHamiPod, multiNode, exclPod, hamiPod)
		ts := now.Unix() - 10

		qMPS := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-mps-stale-hami", "gpu": "0", "UUID": "GPU-mps-0",
						"namespace": "ml", "pod": "stale-hami", "pod_uid": "uid-sh",
					},
					DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.45}},
				}}}, nil
			},
		}
		mpsResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qMPS, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mps-stale-hami"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry mps: %v", err)
		}
		if len(mpsResp.Devices) != 1 || mpsResp.Devices[0].Sharing != accelerators.SharingMPS {
			t.Fatalf("stale hami.io pod annotation must not overwrite explicit MPS node: %+v", mpsResp.Devices)
		}

		qMulti := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"hostname": "gpu-multi-hami", "gpu": "0", "UUID": "GPU-multi-0",
							"namespace": "ml", "pod": "excl-pod", "pod_uid": "uid-ex",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.30}},
					},
					{
						Labels: map[string]string{
							"hostname": "gpu-multi-hami", "gpu": "1", "UUID": "GPU-multi-1",
							"namespace": "ml", "pod": "hami-pod", "pod_uid": "uid-hm",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.70}},
					},
				}}, nil
			},
		}
		multiResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qMulti, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-multi-hami"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry multi: %v", err)
		}
		if len(multiResp.Devices) != 2 {
			t.Fatalf("devices = %d, want 2", len(multiResp.Devices))
		}
		if multiResp.Devices[0].Sharing != accelerators.SharingExclusive || multiResp.Devices[0].ReadingScope != GPUReadingScopePod {
			t.Fatalf("GPU 0 without HAMi pod must stay exclusive/pod-scoped: %+v", multiResp.Devices[0])
		}
		if multiResp.Devices[1].Sharing != accelerators.SharingHAMi || multiResp.Devices[1].ReadingScope != GPUReadingScopeDevice {
			t.Fatalf("GPU 1 with HAMi pod must be hami/device-scoped: %+v", multiResp.Devices[1])
		}
	})

	t.Run("fb_capacity_fallback_does_not_fill_timeline_gaps_and_filtered_legacy_fb_does_not_report_mixed_schema", func(t *testing.T) {
		node := gpuNode("gpu-cap-schema", "1", map[string]string{
			"nvidia.com/gpu.count":    "1",
			"nvidia.com/gpu.replicas": "1",
		}, nil, nil)
		podA := gpuPod("ml", "pod-a", "uid-a", "gpu-cap-schema", nil, nil)
		podB := gpuPod("ml", "pod-b", "uid-b", "gpu-cap-schema", nil, nil)
		cache := initGPUCache(t, node, podA, podB)
		ts := now.Unix() - 10

		// FB_CAPACITY_BYTES alone must not admit a device without compute/used/free.
		qCapOnly := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricFBCapacityBytes), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels:     map[string]string{"hostname": "gpu-cap-schema", "gpu": "0", "UUID": "GPU-cap-0"},
					DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 80_000_000_000}},
				}}}, nil
			},
		}
		capOnlyResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qCapOnly, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-cap-schema"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry cap-only: %v", err)
		}
		if capOnlyResp.Status != GPUTelemetryNoSeriesForTarget || len(capOnlyResp.Devices) != 0 {
			t.Fatalf("FB_CAPACITY_BYTES alone must not synthesize an available device: %+v", capOnlyResp)
		}

		// On a range query where compute has a gap at tMid while FB_CAPACITY_BYTES
		// is continuous, FB_CAPACITY_BYTES supplies FBTotalBytes without inserting
		// an empty sample point at tMid or shrinking MaxSampleGapSeconds.
		t0, tMid, t1 := now.Unix()-180, now.Unix()-120, now.Unix()-60
		qCapGap := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBCapacityBytes), nil
				}
				return &prom.QueryResult{ResultType: "vector"}, nil
			},
			onRange: func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
						Labels: map[string]string{"hostname": "gpu-cap-schema", "gpu": "0", "UUID": "GPU-cap-0"},
						DataPoints: []prom.DataPoint{
							{Timestamp: t0, Value: 0.50},
							{Timestamp: t1, Value: 0.60},
						},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					Labels: map[string]string{"hostname": "gpu-cap-schema", "gpu": "0", "UUID": "GPU-cap-0"},
					DataPoints: []prom.DataPoint{
						{Timestamp: t0, Value: 80_000_000_000},
						{Timestamp: tMid, Value: 80_000_000_000},
						{Timestamp: t1, Value: 80_000_000_000},
					},
				}}}, nil
			},
		}
		capGapResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qCapGap, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-cap-schema"}, gpuTelemetryOptions{
			rangeName: "10m", useRange: true, start: time.Unix(t0, 0), end: time.Unix(t1, 0), step: time.Minute, now: now,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry cap-gap: %v", err)
		}
		if len(capGapResp.Devices) != 1 || capGapResp.Devices[0].FBTotalBytes == nil || *capGapResp.Devices[0].FBTotalBytes != 80_000_000_000 {
			t.Fatalf("expected FBTotalBytes from FB_CAPACITY_BYTES: %+v", capGapResp.Devices)
		}
		if capGapResp.Devices[0].SampleCount != 2 || len(capGapResp.Devices[0].Samples) != 2 || capGapResp.Devices[0].MaxSampleGapSeconds != 120 {
			t.Fatalf("FB_CAPACITY_BYTES must not fill timeline gaps or emit empty points: sampleCount=%d samples=%+v maxGap=%v",
				capGapResp.Devices[0].SampleCount, capGapResp.Devices[0].Samples, capGapResp.Devices[0].MaxSampleGapSeconds)
		}

		// Pod A has OpenMetrics compute; Pod B has incompatible Legacy FB_USED -> filtered out, schema must remain openmetrics (not mixed).
		qSchema := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedMiB), nil
				}
				if strings.Contains(query, dcgmMetricGREngineUtilRatio) {
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
						Labels: map[string]string{
							"hostname": "gpu-cap-schema", "gpu": "0", "UUID": "GPU-cap-0",
							"namespace": "ml", "pod": "pod-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.60}},
					}}}, nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{
					Labels: map[string]string{
						"hostname": "gpu-cap-schema", "gpu": "0", "UUID": "GPU-cap-0",
						"namespace": "ml", "pod": "pod-b", "pod_uid": "uid-b",
					},
					DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 1024}},
				}}}, nil
			},
		}
		schemaResp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qSchema, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-cap-schema"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry schema: %v", err)
		}
		if schemaResp.Schema != GPUSchemaOpenMetrics || schemaResp.Devices[0].FBUsedBytes != nil {
			t.Fatalf("filtered-out legacy FB from another pod must not pollute schema to mixed: schema=%q dev=%+v", schemaResp.Schema, schemaResp.Devices[0])
		}
	})

	t.Run("gpu_view_scope_request_accepts_all_four_node_label_spellings", func(t *testing.T) {
		cache := initGPUCache(t, gpuNode("gpu-484", "1", nil, nil, nil))
		req := gpuViewScopeRequest(GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-484"}, 5*time.Minute, now, cache)
		normReq, err := normalizeViewScopeRequest(req)
		if err != nil {
			t.Fatalf("normalizeViewScopeRequest(gpuViewScopeRequest): %v", err)
		}
		wantAlts := []string{"Hostname", "kubernetes_node", "node"}
		foundLegacy := false
		for _, m := range normReq.Metrics {
			if m.Name == dcgmMetricDevGPUUtil {
				foundLegacy = true
				if m.AnchorLabel != "hostname" || !slices.Equal(m.AnchorAltLabels, wantAlts) {
					t.Fatalf("legacy metric anchor labels = (%q, %v), want (hostname, %v)", m.AnchorLabel, m.AnchorAltLabels, wantAlts)
				}
				if len(m.Foreign.Keys) != 1 || m.Foreign.Keys[0].Label != "hostname" || !slices.Equal(m.Foreign.KeyAltLabels["hostname"], wantAlts) {
					t.Fatalf("legacy metric foreign keys = %+v, want hostname + alts %v", m.Foreign, wantAlts)
				}
			}
		}
		if !foundLegacy {
			t.Fatalf("missing legacy metric %s in gpuViewScopeRequest", dcgmMetricDevGPUUtil)
		}
	})

	t.Run("dcgm_multiple_observed_uuids_disable_single_card_node_shortcuts", func(t *testing.T) {
		ts := now.Unix() - 10
		// Stale gpu.count=1 on a shared 2-GPU node where DCGM observes 2 distinct UUIDs:
		// GPU-0 must NOT pull pod-b (on GPU-1) via the single-card node-wide co-residency shortcut.
		sharedNode := gpuNode("gpu-stale-count-shared", "4", map[string]string{
			"nvidia.com/gpu.count":            "1",
			"nvidia.com/gpu.replicas":         "4",
			"nvidia.com/gpu.sharing-strategy": "time-slicing",
		}, nil, nil)
		podA := gpuPod("ml", "pod-a", "uid-a", "gpu-stale-count-shared", nil, nil)
		podB := gpuPod("ml", "pod-b", "uid-b", "gpu-stale-count-shared", nil, nil)
		cache := initGPUCache(t, sharedNode, podA, podB)

		qShared := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
				}
				return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
					{
						Labels: map[string]string{
							"hostname": "gpu-stale-count-shared", "gpu": "0", "UUID": "GPU-stale-0",
							"namespace": "ml", "pod": "pod-a", "pod_uid": "uid-a",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.40}},
					},
					{
						Labels: map[string]string{
							"hostname": "gpu-stale-count-shared", "gpu": "1", "UUID": "GPU-stale-1",
							"namespace": "ml", "pod": "pod-b", "pod_uid": "uid-b",
						},
						DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.60}},
					},
				}}, nil
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: qShared, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-stale-count-shared"}, gpuTelemetryOptions{
			now: now, canReadNode: true,
		})
		if err != nil {
			t.Fatalf("collectGPUTelemetry stale count shared: %v", err)
		}
		if len(resp.Devices) != 2 || resp.ObservedPhysicalDeviceCount != 2 {
			t.Fatalf("devices = %d phys = %d, want 2/2", len(resp.Devices), resp.ObservedPhysicalDeviceCount)
		}
		if len(resp.Devices[0].CoResidentPods) != 1 || resp.Devices[0].CoResidentPods[0].Name != "pod-a" {
			t.Fatalf("GPU-0 must not pull pod-b via single-card node-wide shortcut when DCGM sees 2 UUIDs: %+v", resp.Devices[0].CoResidentPods)
		}
		if len(resp.Devices[1].CoResidentPods) != 1 || resp.Devices[1].CoResidentPods[0].Name != "pod-b" {
			t.Fatalf("GPU-1 must only report its own observed pod-b: %+v", resp.Devices[1].CoResidentPods)
		}
	})

	t.Run("mixed_whole_and_mig_node_fb_only_mig_slices_classify_parent_compute_as_mig_device_scoped", func(t *testing.T) {
		ts := now.Unix() - 10
		mixedNode := gpuNode("gpu-mixed-fb-only", "2", map[string]string{
			"nvidia.com/gpu.count":    "2",
			"nvidia.com/mig.strategy": "mixed",
		}, nil, corev1.ResourceList{
			corev1.ResourceName("nvidia.com/gpu"):         resource.MustParse("1"),
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("7"),
		})
		wholePod := gpuPod("ml", "whole-pod", "uid-whole", "gpu-mixed-fb-only", nil, nil)
		migPod := gpuPod("ml", "mig-pod", "uid-mig", "gpu-mixed-fb-only", corev1.ResourceList{
			corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("1"),
		}, nil)
		cache := initGPUCache(t, mixedNode, wholePod, migPod)

		q := &fakeGPUQuerier{
			onInstant: func(query string) (*prom.QueryResult, error) {
				if strings.Contains(query, dcgmPresenceTagLabel) {
					return gpuPresenceResult(dcgmMetricDevGPUUtilRatio, dcgmMetricFBUsedBytes), nil
				}
				switch {
				case strings.Contains(query, dcgmMetricDevGPUUtilRatio):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							Labels: map[string]string{
								"hostname": "gpu-mixed-fb-only", "gpu": "0", "UUID": "GPU-whole-0",
								"namespace": "ml", "pod": "whole-pod", "pod_uid": "uid-whole",
							},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.70}},
						},
						{
							// Parent GPU-1 compute row (no GPU_I_ID) carrying a pod label:
							// must still fail closed to MIG + device-scoped because Pass 1
							// observed a MIG slice on GPU-1.
							Labels: map[string]string{
								"hostname": "gpu-mixed-fb-only", "gpu": "1", "UUID": "GPU-mig-1",
								"namespace": "ml", "pod": "mig-pod", "pod_uid": "uid-mig",
							},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 0.55}},
						},
					}}, nil
				case strings.Contains(query, dcgmMetricFBUsedBytes):
					return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{
						{
							Labels: map[string]string{
								"hostname": "gpu-mixed-fb-only", "gpu": "1", "UUID": "GPU-mig-1",
								"GPU_I_ID": "1", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb",
								"namespace": "ml", "pod": "mig-pod", "pod_uid": "uid-mig",
							},
							DataPoints: []prom.DataPoint{{Timestamp: ts, Value: 2_000_000_000}},
						},
					}}, nil
				default:
					return &prom.QueryResult{ResultType: "vector"}, nil
				}
			},
		}
		resp, err := collectGPUTelemetry(context.Background(), gpuDeps{
			q: q, resolve: singleClusterScopeResolver(), cache: cache,
		}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "gpu-mixed-fb-only"}, gpuTelemetryOptions{now: now})
		if err != nil {
			t.Fatalf("collectGPUTelemetry mixed fb-only: %v", err)
		}
		if len(resp.Devices) != 3 || resp.ObservedPhysicalDeviceCount != 2 {
			t.Fatalf("expected whole GPU-0 + parent GPU-1 + MIG slice GPU-1 (2 physical cards), got len=%d phys=%d devices=%+v",
				len(resp.Devices), resp.ObservedPhysicalDeviceCount, resp.Devices)
		}
		var wholeRow, migParentRow, migSliceRow *GPUDeviceTelemetry
		for i := range resp.Devices {
			d := &resp.Devices[i]
			switch {
			case d.UUID == "GPU-whole-0":
				wholeRow = d
			case d.UUID == "GPU-mig-1" && d.MIGInstanceID == "":
				migParentRow = d
			case d.UUID == "GPU-mig-1" && d.MIGInstanceID == "1":
				migSliceRow = d
			}
		}
		if wholeRow == nil || wholeRow.Sharing != accelerators.SharingExclusive || wholeRow.ReadingScope != GPUReadingScopePod || wholeRow.Pod == nil || wholeRow.Pod.Name != "whole-pod" {
			t.Fatalf("whole GPU-0 must remain exclusive/pod-scoped: %+v", wholeRow)
		}
		if migSliceRow == nil || migSliceRow.Sharing != accelerators.SharingMIG || migSliceRow.ReadingScope != GPUReadingScopePod || migSliceRow.Pod == nil || migSliceRow.Pod.Name != "mig-pod" {
			t.Fatalf("MIG slice on GPU-1 must remain mig/pod-scoped: %+v", migSliceRow)
		}
		if migParentRow == nil || migParentRow.Sharing != accelerators.SharingMIG || migParentRow.ReadingScope != GPUReadingScopeDevice || migParentRow.Provenance != GPUProvenanceDeviceOnly || migParentRow.Pod != nil {
			t.Fatalf("surviving parent compute row of MIG-partitioned GPU-1 must be mig/device-scoped (not exclusive): %+v", migParentRow)
		}
	})
}
