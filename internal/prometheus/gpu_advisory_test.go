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
	"github.com/skyhook-io/radar/pkg/resourceactions"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

func TestGPUAdvisoryModeFromEnv(t *testing.T) {
	for env, want := range map[string]GPUAdvisoryMode{
		"": GPUAdvisoryOff, "off": GPUAdvisoryOff, "yes": GPUAdvisoryOff,
		"on": GPUAdvisoryOn, "1": GPUAdvisoryOn, "TRUE": GPUAdvisoryOn,
		"validation": GPUAdvisoryValidation, " Validation ": GPUAdvisoryValidation,
	} {
		t.Setenv("RADAR_GPU_ADVISORY", env)
		if got := GPUAdvisoryModeFromEnv(); got != want {
			t.Errorf("RADAR_GPU_ADVISORY=%q: mode = %q, want %q", env, got, want)
		}
		if GPUAdvisoryEnabled() != (want != GPUAdvisoryOff) {
			t.Errorf("RADAR_GPU_ADVISORY=%q: enabled = %v", env, GPUAdvisoryEnabled())
		}
	}
}

// podGPUSeries is one Pod's readings on GPU gpu of node n1 over the window.
func podGPUSeries(ns, pod, uid, gpu string, ratio float64) prom.Series {
	return prom.Series{
		Labels:     map[string]string{"Hostname": "n1", "gpu": gpu, "UUID": "GPU-n1-" + gpu, "namespace": ns, "pod": pod, "pod_uid": uid},
		DataPoints: advisoryPoints(gpuadvisory.Window, 0, ratio, nil),
	}
}

func advisoryQuerier(series ...prom.Series) *fakeGPUQuerier {
	return &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
		onRange: func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
			return &prom.QueryResult{ResultType: "matrix", Series: series}, nil
		},
	}
}

func TestGPUAdvisory_ScalePointerOnlyWhenEveryGPUFires(t *testing.T) {
	node := gpuNode("n1", "2", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	p0 := gpuPod("ml", "trainer-0", "uid-0", "n1", nil, nil)
	p1 := gpuPod("ml", "trainer-1", "uid-1", "n1", nil, nil)
	cache := initGPUCache(t, node, p0, p1)
	quiet := []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.01)}
	oneBusy := []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.6)}

	tests := []struct {
		name       string
		kind       string
		series     []prom.Series
		wantAction resourceactions.ActionID
	}{
		{"Deployment, every GPU quiet", "Deployment", quiet, resourceactions.ActionDeploymentScale},
		{"StatefulSet, every GPU quiet", "StatefulSet", quiet, resourceactions.ActionStatefulSetScale},
		{"Deployment, one GPU busy", "Deployment", oneBusy, ""},
		{"DaemonSet has no scale action", "DaemonSet", quiet, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: tt.kind, Namespace: "ml", Name: "trainer"}
			scope := PodScopeFromPods(tt.kind, "ml", "trainer", []*corev1.Pod{p0, p1}, 10)
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: advisoryQuerier(tt.series...), resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 2 {
				t.Fatalf("resp = %+v err = %v", resp, err)
			}
			if tt.wantAction == "" {
				if resp.ReviewedActions != nil {
					t.Fatalf("reviewed_actions = %+v, want none", resp.ReviewedActions)
				}
				return
			}
			got, _ := json.Marshal(resp.ReviewedActions)
			want := `[{"action_id":"` + string(tt.wantAction) + `","target":{"namespace":"ml","name":"trainer"},"evidence":["gpu_advisory:compute_quiet","gpu_device:n1/GPU-n1-0","gpu_device:n1/GPU-n1-1"]}]`
			if string(got) != want {
				t.Fatalf("reviewed_actions =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestGPUAdvisory_NoScalePointerWithoutEveryGPUObserved(t *testing.T) {
	node := gpuNode("n1", "2", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	p0 := gpuPod("ml", "trainer-0", "uid-0", "n1", nil, nil)
	p1 := gpuPod("ml", "trainer-1", "uid-1", "n1", corev1.ResourceList{
		"nvidia.com/gpu": resource.MustParse("1"), "nvidia.com/mig-1g.5gb": resource.MustParse("1"),
	}, nil)
	cache := initGPUCache(t, node, p0, p1)
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "trainer"}
	for name, c := range map[string]struct {
		maxPods int
		series  []prom.Series
	}{
		"a Pod with no readings":       {10, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01)}},
		"Pods cut by the scope cap":    {1, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01)}},
		"a MIG slice with no readings": {10, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.01)}},
	} {
		t.Run(name, func(t *testing.T) {
			scope := PodScopeFromPods("Deployment", "ml", "trainer", []*corev1.Pod{p0, p1}, c.maxPods)
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: advisoryQuerier(c.series...), resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil || len(resp.Devices) == 0 || !resp.Devices[0].Fire {
				t.Fatalf("resp = %+v err = %v", resp, err)
			}
			if resp.ReviewedActions != nil {
				t.Fatalf("reviewed_actions = %+v, want none", resp.ReviewedActions)
			}
		})
	}
}

func TestGPUAdvisory_NodeRead(t *testing.T) {
	ctrl := true
	node := gpuNode("n1", "3", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	trainer := gpuPod("ml", "trainer-abc-0", "uid-t", "n1", nil, nil)
	trainer.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-abc", UID: "rs", Controller: &ctrl}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-abc", UID: "rs",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "trainer", UID: "d", Controller: &ctrl}}}}
	notebook := gpuPod("ml", "notebook", "uid-n", "n1", nil, nil)
	busy := gpuPod("ml", "busy-0", "uid-b", "n1", nil, nil)
	hidden := gpuPod("secret", "hidden-0", "uid-h", "n1", nil, nil)
	cache := initGPUCache(t, node, trainer, rs, notebook, busy, hidden)
	q := advisoryQuerier(
		podGPUSeries("ml", "trainer-abc-0", "uid-t", "0", 0.01),
		podGPUSeries("ml", "busy-0", "uid-b", "1", 0.7),
		podGPUSeries("secret", "hidden-0", "uid-h", "2", 0.01),
	)
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"}
	canReadRS := true
	access := GPUAdvisoryNodeAccess{
		CanReadPod: func(ns string) bool { return ns == "ml" },
		CanGet:     func(group, resource, ns string) bool { return canReadRS && resource == "replicasets" && ns == "ml" },
	}
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, access, advisoryNow)
	if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 3 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	byGPU := map[string]GPUAdvisoryDevice{}
	for _, d := range resp.Devices {
		byGPU[d.GPU] = d
	}
	if d := byGPU["0"]; !d.Fire || d.Pod == nil || d.Pod.Name != "trainer-abc-0" || d.Workload == nil || *d.Workload != (GPUAdvisoryWorkloadRef{Kind: "Deployment", Group: "apps", Name: "trainer"}) {
		t.Fatalf("quiet GPU = %+v (workload %+v)", d, d.Workload)
	}
	if d := byGPU["1"]; d.Fire || d.Reason != gpuadvisory.ReasonActive || d.Workload != nil {
		t.Fatalf("busy GPU = %+v", d)
	}
	if d := byGPU["2"]; d.Fire || d.Reason != gpuadvisory.ReasonAccessDenied || d.Pod != nil {
		t.Fatalf("GPU of a Pod the caller cannot read = %+v", d)
	}
	if body, _ := json.Marshal(resp); strings.Contains(string(body), "hidden-0") || strings.Contains(string(body), "secret") || strings.Contains(string(body), "uid-h") {
		t.Fatalf("hidden Pod leaked: %s", body)
	}
	if resp.ReviewedActions != nil {
		t.Fatalf("a node read carries no reviewed actions: %+v", resp.ReviewedActions)
	}

	canReadRS = false
	resp, _ = collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, access, advisoryNow)
	for _, d := range resp.Devices {
		if d.GPU == "0" && (d.Workload == nil || *d.Workload != (GPUAdvisoryWorkloadRef{Kind: "ReplicaSet", Group: "apps", Name: "trainer-abc"})) {
			t.Fatalf("without get replicasets the workload stops at the Pod's own controller: %+v", d.Workload)
		}
	}
}

func TestGPUAdvisory_NodeHTTPRoute_ToggleAndGate(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	srv, seen := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, k8s.GetResourceCache())
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	const path = "/prometheus/gpu/nodes/n1/advisory"

	t.Setenv("RADAR_GPU_ADVISORY", "")
	recordingGate(t, func(gateCall) bool { return true })
	if rec := getMetrics(t, h, path); rec.Code != http.StatusNotFound {
		t.Fatalf("toggle off: status = %d, want 404", rec.Code)
	}

	t.Setenv("RADAR_GPU_ADVISORY", "validation")
	calls := recordingGate(t, func(c gateCall) bool { return c.resource != "nodes" })
	rec := getMetrics(t, h, path)
	var denied GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &denied); err != nil || rec.Code != http.StatusForbidden || denied.Status != GPUTelemetryAccessDenied || len(denied.Devices) != 0 {
		t.Fatalf("denied: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if len(*calls) != 1 || (*calls)[0] != (gateCall{"", "nodes", "", "get"}) {
		t.Fatalf("gate calls = %+v, want only get nodes", *calls)
	}
	if q := seen(); len(q) != 0 {
		t.Fatalf("toggle-off and denied requests sent %d Prometheus queries", len(q))
	}

	recordingGate(t, func(gateCall) bool { return true })
	rec = getMetrics(t, h, path)
	var resp GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("allowed: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp.Status != GPUTelemetryAvailable || resp.Target.Scope != GPUTargetScopeNode || len(resp.Devices) != 1 || !resp.Devices[0].Fire {
		t.Fatalf("allowed resp = %s", rec.Body.String())
	}
}

func TestGPUAdvisory_NodeReadJudgesTheCurrentPodLikeItsWorkload(t *testing.T) {
	pod := gpuPod("ml", "train-0", "uid-new", "n1", nil, nil)
	cache := initGPUCache(t, exclusiveGPUNode("n1"), pod)
	q := advisoryQuerier(
		advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-old"}, advisoryPoints(gpuadvisory.Window, 61*time.Minute, 0, nil)),
		advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-new"}, advisoryPoints(time.Hour, 0, 0, nil)),
	)
	deps := gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}
	nodeResp, err := collectNodeGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }, CanGet: func(string, string, string) bool { return true }}, advisoryNow)
	if err != nil || len(nodeResp.Devices) != 1 {
		t.Fatalf("node resp = %+v err = %v", nodeResp, err)
	}
	scope := PodScopeFromPods("Pod", "ml", "train-0", []*corev1.Pod{pod}, 1)
	podResp, err := collectGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}, &scope, advisoryNow)
	if err != nil || len(podResp.Devices) != 1 {
		t.Fatalf("pod resp = %+v err = %v", podResp, err)
	}
	if n, p := nodeResp.Devices[0].Reason, podResp.Devices[0].Reason; n != gpuadvisory.ReasonWindowIncomplete || n != p {
		t.Fatalf("recreated Pod: node reason %q, workload reason %q, want both %q", n, p, gpuadvisory.ReasonWindowIncomplete)
	}
}

func TestGPUAdvisory_HTTPRouteKeepsPodScopeFailureStatus(t *testing.T) {
	srv, _ := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, nil)
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	recordingGate(t, func(gateCall) bool { return true })
	telemetry := getMetrics(t, h, "/prometheus/gpu/workloads/Deployment/ml/trainer")
	advisory := getMetrics(t, h, "/prometheus/gpu/workloads/Deployment/ml/trainer/advisory")
	if advisory.Code != http.StatusServiceUnavailable || telemetry.Code != advisory.Code {
		t.Fatalf("cache not ready: advisory %d, telemetry %d (%s)", advisory.Code, telemetry.Code, advisory.Body.String())
	}
}

// evaluateGPUDevice converts provenance by name, so the engine's strings must
// be the rules' own.
func TestGPUAdvisory_ProvenanceNamesMatchRules(t *testing.T) {
	for engine, rule := range map[GPUAttributionProvenance]gpuadvisory.Provenance{
		GPUProvenanceUIDVerified:  gpuadvisory.ProvenanceUIDVerified,
		GPUProvenancePodLabelOnly: gpuadvisory.ProvenancePodLabelOnly,
		GPUProvenanceDeviceOnly:   gpuadvisory.ProvenanceDeviceOnly,
	} {
		if gpuadvisory.Provenance(engine) != rule {
			t.Errorf("engine provenance %q, rules %q", engine, rule)
		}
	}
}
