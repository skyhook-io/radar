package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

var advisoryNow = time.Unix(1700086400, 30)

// advisoryPoints returns one point per minute over [from, to] (offsets from
// the advisory window end), skipping minutes for which skip returns true.
func advisoryPoints(from, to time.Duration, ratio float64, skip func(time.Duration) bool) []prom.DataPoint {
	end := advisoryNow.Truncate(gpuadvisory.ExpectedSampleInterval)
	var pts []prom.DataPoint
	for off := from; off >= to; off -= time.Minute {
		if skip != nil && skip(off) {
			continue
		}
		pts = append(pts, prom.DataPoint{Timestamp: end.Add(-off).Unix(), Value: ratio})
	}
	return pts
}

func advisorySeries(node, gpu string, extra map[string]string, pts []prom.DataPoint) prom.Series {
	lbls := map[string]string{"Hostname": node, "gpu": gpu, "UUID": "GPU-" + node + "-" + gpu, "namespace": "ml", "pod": "train-0"}
	for k, v := range extra {
		lbls[k] = v
	}
	return prom.Series{Labels: lbls, DataPoints: pts}
}

func exclusiveGPUNode(name string) *corev1.Node {
	return gpuNode(name, "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
}

func TestGPUAdvisory_PerSampleReadAndDecision(t *testing.T) {
	full := advisoryPoints(gpuadvisory.Window, 0, 0, nil)
	uid := map[string]string{"pod_uid": "uid-train"}
	servingPodObj := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	servingPodObj.Labels = map[string]string{"serving.kserve.io/inferenceservice": "llm"}
	migNode := gpuNode("n1", "1", map[string]string{"nvidia.com/mig.strategy": "single"}, nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("7")})
	tsNode := gpuNode("n1", "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing", "nvidia.com/gpu.replicas": "4"}, nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")})

	tests := []struct {
		name       string
		objs       []runtime.Object
		presence   []string
		fbUsed     []prom.Series
		series     []prom.Series
		wantStatus GPUTelemetryState
		wantFire   bool
		wantReason gpuadvisory.Reason
	}{
		{
			name:     "fires on a verified exclusive GPU quiet for the window",
			series:   []prom.Series{advisorySeries("n1", "0", uid, full)},
			fbUsed:   []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 4096, nil))},
			wantFire: true,
		},
		{
			name:       "readings without pod_uid",
			series:     []prom.Series{advisorySeries("n1", "0", nil, full)},
			wantReason: gpuadvisory.ReasonNoPodUID,
		},
		{
			name:       "pod_uid only for the last hour",
			series:     []prom.Series{advisorySeries("n1", "0", nil, advisoryPoints(gpuadvisory.Window, 61*time.Minute, 0, nil)), advisorySeries("n1", "0", uid, advisoryPoints(time.Hour, 0, 0, nil))},
			wantReason: gpuadvisory.ReasonNoPodUID,
		},
		{
			name:       "busy",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 0.5, nil))},
			wantReason: gpuadvisory.ReasonActive,
		},
		{
			name:       "only two hours of readings",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(2*time.Hour, 0, 0, nil))},
			wantReason: gpuadvisory.ReasonWindowIncomplete,
		},
		{
			name:       "half-hour gap",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 0, func(off time.Duration) bool { return off > 10*time.Hour && off < 10*time.Hour+30*time.Minute }))},
			wantReason: gpuadvisory.ReasonSampleGap,
		},
		{
			name:       "time-sliced node",
			objs:       []runtime.Object{tsNode, gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonTimeSliced,
		},
		{
			name:       "MIG slice",
			objs:       []runtime.Object{migNode, gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)},
			series:     []prom.Series{advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train", "GPU_I_ID": "1", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb"}, full)},
			wantReason: gpuadvisory.ReasonMIG,
		},
		{
			name:       "serving Pod",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), servingPodObj},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonServing,
		},
		{
			name:       "no curated DCGM metrics",
			presence:   []string{},
			wantStatus: GPUTelemetryNoSeriesForTarget,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := tt.objs
			if objs == nil {
				objs = []runtime.Object{exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)}
			}
			cache := initGPUCache(t, objs...)
			presence := tt.presence
			if presence == nil {
				presence = []string{dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes}
			}
			var rangeCalls []string
			q := &fakeGPUQuerier{
				onInstant: func(query string) (*prom.QueryResult, error) {
					if strings.Contains(query, dcgmPresenceTagLabel) {
						return gpuPresenceResult(presence...), nil
					}
					return &prom.QueryResult{ResultType: "vector"}, nil
				},
				onRange: func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
					rangeCalls = append(rangeCalls, query)
					if step != gpuadvisory.ExpectedSampleInterval || end.Sub(start) != gpuadvisory.Window || end.After(advisoryNow) {
						t.Errorf("range = [%v, %v] step %v, want the advisory window at its sample interval", start, end, step)
					}
					if strings.Contains(query, dcgmMetricFBUsedBytes) {
						return &prom.QueryResult{ResultType: "matrix", Series: tt.fbUsed}, nil
					}
					return &prom.QueryResult{ResultType: "matrix", Series: tt.series}, nil
				},
			}
			target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}
			scope, failure := resolveGPUWorkloadPodScope(context.Background(), cache, "Pod", "ml", "train-0")
			if failure != nil {
				t.Fatalf("scope failure: %+v", failure)
			}
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil {
				t.Fatalf("collectGPUAdvisory: %v", err)
			}
			for _, call := range rangeCalls {
				if !strings.Contains(call, `"ml"`) || !strings.Contains(call, "train-0") {
					t.Fatalf("range query not scoped to the workload's Pods: %s", call)
				}
			}
			wantStatus := tt.wantStatus
			if wantStatus == "" {
				wantStatus = GPUTelemetryAvailable
			}
			if resp.Status != wantStatus {
				t.Fatalf("status = %q (%s), want %q", resp.Status, resp.Reason, wantStatus)
			}
			if wantStatus != GPUTelemetryAvailable {
				if len(resp.Devices) != 0 {
					t.Fatalf("devices = %+v, want none", resp.Devices)
				}
				return
			}
			if len(resp.Devices) != 1 {
				t.Fatalf("devices = %+v, want 1", resp.Devices)
			}
			d := resp.Devices[0]
			if d.Fire != tt.wantFire || d.Reason != tt.wantReason {
				t.Fatalf("decision = (fire=%v, %q), want (%v, %q)", d.Fire, d.Reason, tt.wantFire, tt.wantReason)
			}
			if tt.wantFire {
				if d.P95Percent == nil || *d.P95Percent != 0 || d.VRAMUsedBytes == nil || *d.VRAMUsedBytes != 4096 || d.WindowEnd == 0 || d.Pod == nil || d.Pod.UID != "uid-train" {
					t.Fatalf("fired facts = %+v", d)
				}
			}
		})
	}
}

func TestGPUAdvisory_PerSampleProvenance(t *testing.T) {
	cache := initGPUCache(t, exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))
	end := advisoryNow.Truncate(time.Minute)
	q := &fakeGPUQuerier{
		onInstant: func(string) (*prom.QueryResult, error) { return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil },
		onRange: func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{
				advisorySeries("n1", "0", nil, []prom.DataPoint{{Timestamp: end.Add(-3 * time.Minute).Unix(), Value: 0.1}}),
				advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train"}, []prom.DataPoint{{Timestamp: end.Add(-2 * time.Minute).Unix(), Value: 0.2}}),
				advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-old"}, []prom.DataPoint{{Timestamp: end.Add(-time.Minute).Unix(), Value: 0.3}}),
			}}, nil
		},
	}
	// Node scope keeps every series, so per-sample provenance is visible for
	// the mismatched incarnation too.
	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		gpuTelemetryOptions{useRange: true, start: end.Add(-10 * time.Minute), end: end, step: time.Minute, now: advisoryNow, perSample: true,
			canReadNode: true, canReadPod: func(string) bool { return true }})
	if err != nil || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v err=%v", resp, err)
	}
	got := resp.Devices[0].attributed
	want := []struct {
		uid  string
		prov GPUAttributionProvenance
		pct  float64
	}{{"", GPUProvenancePodLabelOnly, 10}, {"uid-train", GPUProvenanceUIDVerified, 20}, {"uid-old", GPUProvenanceDeviceOnly, 30}}
	if len(got) != len(want) {
		t.Fatalf("attributed = %+v", got)
	}
	for i, w := range want {
		if got[i].attr.podUID != w.uid || got[i].provenance != w.prov || got[i].computePercent == nil || *got[i].computePercent != w.pct {
			t.Fatalf("sample %d = %+v (pct %v), want %+v", i, got[i], got[i].computePercent, w)
		}
	}

	plain, err := collectGPUTelemetry(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		gpuTelemetryOptions{useRange: true, start: end.Add(-10 * time.Minute), end: end, step: time.Minute, now: advisoryNow,
			canReadNode: true, canReadPod: func(string) bool { return true }})
	if err != nil || plain.Devices[0].attributed != nil {
		t.Fatalf("attribution kept without perSample: %+v", plain.Devices[0].attributed)
	}
}

func matrixJSON(series []prom.Series) string {
	var parts []string
	for _, s := range series {
		metric, _ := json.Marshal(s.Labels)
		var vals []string
		for _, dp := range s.DataPoints {
			vals = append(vals, fmt.Sprintf(`[%d,"%g"]`, dp.Timestamp, dp.Value))
		}
		parts = append(parts, fmt.Sprintf(`{"metric":%s,"values":[%s]}`, metric, strings.Join(vals, ",")))
	}
	return `{"status":"success","data":{"resultType":"matrix","result":[` + strings.Join(parts, ",") + `]}}`
}

// gpuAdvisoryFakeProm serves one Pod's quiet, uid-verified GPU readings over
// the window ending at the real current time.
func gpuAdvisoryFakeProm(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		if r.URL.Path == "/api/v1/query" && q == "up" {
			_, _ = w.Write([]byte(authProbeBody))
			return
		}
		mu.Lock()
		seen = append(seen, q)
		mu.Unlock()
		switch {
		case strings.HasPrefix(q, "label_replace(") && strings.Contains(q, dcgmPresenceTagLabel):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
		case r.URL.Path == "/api/v1/query_range" && strings.Contains(q, dcgmMetricGREngineUtilRatio):
			end := time.Now().Truncate(time.Minute)
			var pts []prom.DataPoint
			for ts := end.Add(-gpuadvisory.Window); !ts.After(end); ts = ts.Add(time.Minute) {
				pts = append(pts, prom.DataPoint{Timestamp: ts.Unix(), Value: 0.01})
			}
			_, _ = w.Write([]byte(matrixJSON([]prom.Series{{
				Labels:     map[string]string{"Hostname": "n1", "gpu": "0", "UUID": "GPU-0", "namespace": "ml", "pod": "train-0", "pod_uid": "uid-train"},
				DataPoints: pts,
			}})))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestGPUAdvisory_HTTPRoute_ToggleAndGate(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	srv, seen := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, k8s.GetResourceCache())
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	const path = "/prometheus/gpu/workloads/Pod/ml/train-0/advisory"

	t.Setenv("RADAR_GPU_ADVISORY", "")
	recordingGate(t, func(gateCall) bool { return true })
	if rec := getMetrics(t, h, path); rec.Code != http.StatusNotFound {
		t.Fatalf("toggle off: status = %d, want 404", rec.Code)
	}

	t.Setenv("RADAR_GPU_ADVISORY", "on")
	recordingGate(t, func(gateCall) bool { return false })
	rec := getMetrics(t, h, path)
	var denied GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &denied); err != nil || rec.Code != http.StatusForbidden || denied.Status != GPUTelemetryAccessDenied || denied.Error == "" {
		t.Fatalf("denied: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if q := seen(); len(q) != 0 {
		t.Fatalf("toggle-off and denied requests sent %d Prometheus queries", len(q))
	}

	recordingGate(t, func(c gateCall) bool { return c.namespace == "ml" })
	rec = getMetrics(t, h, path)
	var resp GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("allowed: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || !resp.Devices[0].Fire || resp.WindowSeconds != 86400 || resp.ThresholdPercent != 5 {
		t.Fatalf("allowed resp = %+v", resp)
	}
}
