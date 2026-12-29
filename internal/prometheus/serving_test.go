package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/skyhook-io/radar/pkg/prom"
)

type fakeServingQuerier struct {
	t            *testing.T
	mu           sync.Mutex
	instantCalls []string
	rangeCalls   []string
	onInstant    func(query string) (*prom.QueryResult, error)
	onRange      func(query string) (*prom.QueryResult, error)
}

var promQLParser = parser.NewParser(parser.Options{})

func (f *fakeServingQuerier) validatePromQL(query string) {
	if f.t == nil {
		return
	}
	if _, err := promQLParser.ParseExpr(query); err != nil {
		f.t.Errorf("invalid PromQL emitted: %v\nquery: %s", err, query)
	}
	if len(query) > prom.MaxWorkloadQueryBytes {
		f.t.Errorf("query exceeded MaxWorkloadQueryBytes: %d > %d", len(query), prom.MaxWorkloadQueryBytes)
	}
}

func (f *fakeServingQuerier) QueryAtPost(_ context.Context, query string, _ time.Time) (*prom.QueryResult, error) {
	f.validatePromQL(query)
	f.mu.Lock()
	f.instantCalls = append(f.instantCalls, query)
	f.mu.Unlock()
	if f.onInstant != nil {
		return f.onInstant(query)
	}
	return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{}}, nil
}

func (f *fakeServingQuerier) QueryRangePost(_ context.Context, query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
	f.validatePromQL(query)
	f.mu.Lock()
	f.rangeCalls = append(f.rangeCalls, query)
	f.mu.Unlock()
	if f.onRange != nil {
		return f.onRange(query)
	}
	return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{}}, nil
}

func testServingOpts(pods ...string) servingOptions {
	end := time.Unix(1700003600, 0)
	start := end.Add(-time.Hour)
	return servingOptions{
		rangeName: "1h",
		start:     start,
		end:       end,
		step:      time.Minute,
		podScope: PodScope{
			Kind:         "Deployment",
			Namespace:    "ml",
			Name:         "llama-serve",
			CurrentPods:  pods,
			CurrentTotal: len(pods),
			Selection:    prom.SelectPods("ml", pods),
		},
	}
}

func allowServingScope(_ context.Context, req ViewScopeRequest) (ViewScope, error) {
	filters := map[string]string{}
	for _, m := range req.Metrics {
		filters[m.Name] = `cluster="prod-1"`
	}
	return ViewScope{
		State:   ViewScopeVerified,
		Filters: filters,
	}, nil
}

func TestCollectServingMetrics_VLLMMixedV0V1AndMaxAvgCache(t *testing.T) {
	q := &fakeServingQuerier{
		t: t,
		onInstant: func(query string) (*prom.QueryResult, error) {
			if !strings.Contains(query, `cluster="prod-1"`) {
				t.Errorf("presence probe missing cluster filter: %s", query)
			}
			return &prom.QueryResult{
				ResultType: "vector",
				Series: []prom.Series{
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:kv_cache_usage_perc"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:gpu_cache_usage_perc"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:num_requests_waiting"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:time_to_first_token_seconds_bucket"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
				},
			}, nil
		},
		onRange: func(query string) (*prom.QueryResult, error) {
			switch {
			case strings.Contains(query, "100 * max("):
				if !strings.Contains(query, "kv_cache_usage_perc") || !strings.Contains(query, "gpu_cache_usage_perc") || !strings.Contains(query, "max by (namespace, pod, engine)") {
					t.Errorf("expected v0/v1 union with engine dedupe, got %s", query)
				}
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 96.0}},
				}}}, nil
			case strings.Contains(query, "100 * avg("):
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 48.0}},
				}}}, nil
			case strings.Contains(query, "num_requests_waiting"):
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 5}},
				}}}, nil
			case strings.Contains(query, "histogram_quantile(0.50"):
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 0.18}},
				}}}, nil
			case strings.Contains(query, "histogram_quantile(0.95"):
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 0.62}},
				}}}, nil
			default:
				t.Errorf("unexpected range query: %s", query)
				return nil, nil
			}
		},
	}

	resp, err := collectServingMetrics(context.Background(), gpuDeps{q: q, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "llama-serve"}, testServingOpts("llama-0", "llama-1"))
	if err != nil {
		t.Fatalf("collectServingMetrics error: %v", err)
	}
	if resp.Status != ServingMetricsAvailable || resp.Engine != ServingEngineVLLM || resp.Panels == nil {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if resp.Panels.CacheOccupancy.Label != "KV-cache occupancy" || len(resp.Panels.CacheOccupancy.Series) != 2 || len(resp.Panels.CacheOccupancy.Metrics) != 2 {
		t.Fatalf("cache panel = %+v, want 2 series (max+avg) and 2 metrics", resp.Panels.CacheOccupancy)
	}
	if resp.Panels.WaitingQueue.State != ServingPanelAvailable || resp.Panels.TTFT.State != ServingPanelAvailable {
		t.Fatalf("panels = %+v", resp.Panels)
	}
}

func TestCollectServingMetrics_KServeVLLMPrefixValidPromQL(t *testing.T) {
	q := &fakeServingQuerier{
		t: t,
		onInstant: func(_ string) (*prom.QueryResult, error) {
			return &prom.QueryResult{
				ResultType: "vector",
				Series: []prom.Series{
					{Labels: map[string]string{servingPresenceTagLabel: "kserve_vllm:kv_cache_usage_perc"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "kserve_vllm:time_to_first_token_seconds_bucket"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
				},
			}, nil
		},
		onRange: func(query string) (*prom.QueryResult, error) {
			if !strings.Contains(query, "kserve_vllm:") {
				t.Errorf("expected kserve_vllm prefix, got %s", query)
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
				DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 41.2}},
			}}}, nil
		},
	}

	resp, err := collectServingMetrics(context.Background(), gpuDeps{q: q, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "isvc"}, testServingOpts("isvc-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if resp.Status != ServingMetricsAvailable || resp.Engine != ServingEngineVLLM || resp.Panels == nil {
		t.Fatalf("resp = %+v", resp)
	}
	if len(resp.Panels.CacheOccupancy.Metrics) != 1 || resp.Panels.CacheOccupancy.Metrics[0] != "kserve_vllm:kv_cache_usage_perc" {
		t.Fatalf("metrics = %+v", resp.Panels.CacheOccupancy.Metrics)
	}
}

func TestCollectServingMetrics_SGLangPreservesStreamingDimensions(t *testing.T) {
	q := &fakeServingQuerier{
		t: t,
		onInstant: func(_ string) (*prom.QueryResult, error) {
			return &prom.QueryResult{
				ResultType: "vector",
				Series: []prom.Series{
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:token_usage"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:num_queue_reqs"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:time_to_first_token_seconds_bucket"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
				},
			}, nil
		},
		onRange: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, "time_to_first_token_seconds_bucket") {
				for _, dim := range []string{"dp_rank", "is_streaming", "engine_type", "priority"} {
					if !strings.Contains(query, dim) {
						t.Errorf("SGLang TTFT query must preserve %s across dedupe: %s", dim, query)
					}
				}
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
				DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 0.45}},
			}}}, nil
		},
	}

	resp, err := collectServingMetrics(context.Background(), gpuDeps{q: q, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "sglang-serve"}, testServingOpts("sg-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if resp.Status != ServingMetricsAvailable || resp.Engine != ServingEngineSGLang || resp.Panels == nil {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Panels.CacheOccupancy.Label != "Token cache occupancy" {
		t.Fatalf("SGLang cache label = %q, want Token cache occupancy", resp.Panels.CacheOccupancy.Label)
	}
}

func TestCollectServingMetrics_MeasuredZeroTrafficVsScrapeGap(t *testing.T) {
	// Case A: +Inf rate returns finite 0 samples across the 1h window -> no_traffic.
	zeroPts := make([]prom.DataPoint, 0, 61)
	for i := 0; i <= 60; i++ {
		zeroPts = append(zeroPts, prom.DataPoint{Timestamp: int64(1700000000 + i*60), Value: 0})
	}
	qZero := &fakeServingQuerier{
		t: t,
		onInstant: func(_ string) (*prom.QueryResult, error) {
			return &prom.QueryResult{
				ResultType: "vector",
				Series: []prom.Series{
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:kv_cache_usage_perc"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
					{Labels: map[string]string{servingPresenceTagLabel: "vllm:time_to_first_token_seconds_bucket"}, DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 1}}},
				},
			}, nil
		},
		onRange: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, "kv_cache_usage_perc") {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 12.0}},
				}}}, nil
			}
			if strings.Contains(query, "histogram_quantile") {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: math.NaN()}},
				}}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{DataPoints: zeroPts}}}, nil
		},
	}
	respZero, err := collectServingMetrics(context.Background(), gpuDeps{q: qZero, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "idle-vllm"}, testServingOpts("vllm-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if respZero.Panels.TTFT.State != ServingPanelNoTraffic {
		t.Fatalf("measured zero traffic TTFT state = %q, want no_traffic", respZero.Panels.TTFT.State)
	}

	// Case B: single zero at end of 1h window (scrape gap for rest of hour) -> unavailable, NOT no_traffic.
	qSingleZero := &fakeServingQuerier{
		t:         t,
		onInstant: qZero.onInstant,
		onRange: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, "kv_cache_usage_perc") {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
					DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 12.0}},
				}}}, nil
			}
			if strings.Contains(query, "histogram_quantile") {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{{
				DataPoints: []prom.DataPoint{{Timestamp: 1700003600, Value: 0}},
			}}}, nil
		},
	}
	respGap, err := collectServingMetrics(context.Background(), gpuDeps{q: qSingleZero, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "gap-vllm"}, testServingOpts("vllm-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if respGap.Panels.TTFT.State != ServingPanelUnavailable {
		t.Fatalf("single zero in 1h gap TTFT state = %q, want unavailable (never no_traffic)", respGap.Panels.TTFT.State)
	}
	// C. Half-window scrape gap (30/61 zeros) and negative rate must NEVER return no_traffic.
	halfGapPts := make([]prom.DataPoint, 30)
	for i := range halfGapPts {
		halfGapPts[i] = prom.DataPoint{Timestamp: 1700001800 + int64(i)*60, Value: 0}
	}
	if isMeasuredZeroTraffic(&prom.QueryResult{Series: []prom.Series{{DataPoints: halfGapPts}}}, time.Unix(1700000000, 0), time.Unix(1700003600, 0), time.Minute) {
		t.Fatalf("30/61 zeros across scrape gap must not return true")
	}
	negPts := make([]prom.DataPoint, 61)
	for i := range negPts {
		negPts[i] = prom.DataPoint{Timestamp: 1700000000 + int64(i)*60, Value: 0}
	}
	negPts[5].Value = -0.1
	if isMeasuredZeroTraffic(&prom.QueryResult{Series: []prom.Series{{DataPoints: negPts}}}, time.Unix(1700000000, 0), time.Unix(1700003600, 0), time.Minute) {
		t.Fatalf("negative rate sample must not return true")
	}
}

func TestCollectServingMetrics_PartialProbeAndLargePodBatchingAndSanitizedErrors(t *testing.T) {
	// 1. Partial presence probe MUST return query_failed, never no_serving_series.
	qPartial := &fakeServingQuerier{
		onInstant: func(_ string) (*prom.QueryResult, error) {
			return &prom.QueryResult{
				ResultType:  "vector",
				Series:      []prom.Series{},
				Annotations: prom.QueryAnnotations{Partial: true},
			}, nil
		},
	}
	respPartial, err := collectServingMetrics(context.Background(), gpuDeps{q: qPartial, resolve: allowServingScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "vllm"}, testServingOpts("vllm-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if respPartial.Status != ServingMetricsQueryFailed {
		t.Fatalf("partial probe status = %q, want query_failed", respPartial.Status)
	}

	// 2. 100 pods with 253-character names AND a 1300-byte cluster scope filter
	// must trim to query byte budget so EVERY emitted instant AND range query (including
	// repeated-selector TTFT p50/p95) is valid PromQL and <= MaxWorkloadQueryBytes.
	longPrefix := strings.Repeat("a", 246)
	manyPods := make([]string, servingMaxScopePods)
	for i := range manyPods {
		manyPods[i] = longPrefix + "-" + string(rune('a'+i%26)) + string(rune('0'+i%10)) + "-pod" // 253 chars
	}
	longScope := func(_ context.Context, req ViewScopeRequest) (ViewScope, error) {
		filters := make(map[string]string, len(req.Metrics))
		for _, m := range req.Metrics {
			filters[m.Name] = `cluster="` + strings.Repeat("x", 1300) + `"`
		}
		return ViewScope{State: ViewScopeConfigured, Filters: filters}, nil
	}
	qBatch := &fakeServingQuerier{
		t: t,
		onInstant: func(_ string) (*prom.QueryResult, error) {
			return &prom.QueryResult{
				ResultType: "vector",
				Series: []prom.Series{
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:token_usage"}},
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:num_queue_reqs"}},
					{Labels: map[string]string{servingPresenceTagLabel: "sglang:time_to_first_token_seconds_bucket"}},
				},
			}, nil
		},
	}
	respLong, err := collectServingMetrics(context.Background(), gpuDeps{q: qBatch, resolve: longScope}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "large"}, testServingOpts(manyPods...))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if respLong.Pods == nil || *respLong.Pods == 0 || *respLong.Pods >= servingMaxScopePods {
		t.Fatalf("expected 253-char pod list to be trimmed to byte budget, got pods=%v", respLong.Pods)
	}
	if len(qBatch.instantCalls) < 2 || len(qBatch.rangeCalls) == 0 {
		t.Fatalf("expected batched probes and range queries, got instant=%d range=%d", len(qBatch.instantCalls), len(qBatch.rangeCalls))
	}

	// 3. Connect errors return prometheus_unavailable with safe message (never leaking raw URL).
	respConn, err := collectServingMetrics(context.Background(), gpuDeps{connectErr: errors.New("dial http://secret-internal-prom:9090 refused")}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "vllm"}, testServingOpts("vllm-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if respConn.Status != ServingMetricsPrometheusUnavailable || strings.Contains(respConn.Reason, "secret-internal-prom") {
		t.Fatalf("connect error leaked or wrong status: %+v", respConn)
	}
}

func TestCollectServingMetrics_MultiClusterScopeWithheld(t *testing.T) {
	q := &fakeServingQuerier{}
	withheld := func(_ context.Context, _ ViewScopeRequest) (ViewScope, error) {
		return ViewScope{State: ViewScopeSeveralClusters, Withheld: true, Note: "Multiple clusters share this Prometheus store."}, nil
	}
	resp, err := collectServingMetrics(context.Background(), gpuDeps{q: q, resolve: withheld}, ServingTarget{Kind: "Deployment", Namespace: "ml", Name: "vllm"}, testServingOpts("vllm-0"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if resp.Status != ServingMetricsScopeUnprovable || resp.ClusterScope == nil {
		t.Fatalf("expected scope_unprovable with clusterScope, got %+v", resp)
	}
	if len(q.instantCalls) != 0 || len(q.rangeCalls) != 0 {
		t.Fatalf("withheld scope must run zero queries, got instant=%d range=%d", len(q.instantCalls), len(q.rangeCalls))
	}
}

func TestHandleWorkloadServingMetrics_KindAndRBACGate(t *testing.T) {
	r := chi.NewRouter()
	Routes{}.RegisterRoutes(r)

	// 1. Node is rejected with 400.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/prometheus/serving/workloads/Node/default/n1", nil)
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Node kind status = %d, want 400", rec.Code)
	}

	// 2. Denied caller gets 403 with typed status=access_denied and Pods omitted (nil, never 0).
	t.Cleanup(func() { SetAuthGate(nil) })
	SetAuthGate(func(_ *http.Request, _, _, _, _ string) bool { return false })

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/prometheus/serving/workloads/Deployment/ml/vllm", nil)
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("denied caller status = %d, want 403", rec2.Code)
	}
	var body ServingMetricsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal 403 body: %v", err)
	}
	if body.Status != ServingMetricsAccessDenied || body.Pods != nil {
		t.Fatalf("403 body = %+v, want access_denied and pods=nil", body)
	}
}
