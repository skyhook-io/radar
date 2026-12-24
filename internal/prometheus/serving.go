package prometheus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/pkg/prom"
	"golang.org/x/sync/errgroup"
)

// ServingEngine identifies the LLM serving engine emitting scraped Prometheus
// metrics for a workload.
type ServingEngine string

const (
	ServingEngineNone   ServingEngine = "none"
	ServingEngineVLLM   ServingEngine = "vllm"
	ServingEngineSGLang ServingEngine = "sglang"
)

// ServingMetricsState is the explicit top-level availability / scope outcome
// for a workload serving-metrics read.
type ServingMetricsState string

const (
	ServingMetricsAvailable             ServingMetricsState = "available"
	ServingMetricsPrometheusUnavailable ServingMetricsState = "prometheus_unavailable"
	ServingMetricsNoServingSeries       ServingMetricsState = "no_serving_series"
	ServingMetricsScopeUnprovable       ServingMetricsState = "scope_unprovable"
	ServingMetricsAccessDenied          ServingMetricsState = "access_denied"
	ServingMetricsQueryFailed           ServingMetricsState = "query_failed"
)

// ServingPanelState describes the outcome of one curated serving metric panel.
type ServingPanelState string

const (
	ServingPanelAvailable ServingPanelState = "available"
	// ServingPanelNoTraffic is emitted ONLY when the +Inf histogram bucket
	// returned finite samples and every observed sample had a zero request rate.
	ServingPanelNoTraffic   ServingPanelState = "no_traffic"
	ServingPanelUnavailable ServingPanelState = "unavailable"
	ServingPanelQueryFailed ServingPanelState = "query_failed"
)

// ServingMetricPanel is one curated serving metric time-series panel.
type ServingMetricPanel struct {
	Label string            `json:"label"`
	Unit  string            `json:"unit"`
	State ServingPanelState `json:"state"`
	// Metrics lists the exact Prometheus metric names queried for this panel.
	Metrics []string `json:"metrics,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	// Incomplete is true when only a subset of the panel's sub-queries succeeded
	// (for example, p95 succeeded while p50 failed).
	Incomplete bool          `json:"incomplete,omitempty"`
	Series     []prom.Series `json:"series"`
}

// ServingMetricsPanels holds the fixed set of curated serving metric panels
// returned when Status=="available".
type ServingMetricsPanels struct {
	CacheOccupancy ServingMetricPanel `json:"cacheOccupancy"`
	WaitingQueue   ServingMetricPanel `json:"waitingQueue"`
	TTFT           ServingMetricPanel `json:"ttft"`
}

// ServingTarget identifies the Kubernetes workload queried for serving metrics.
type ServingTarget struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// ServingMetricsResponse is the wire contract for
// GET /api/prometheus/serving/workloads/{kind}/{namespace}/{name}.
//
// Queries match the workload's current Pods by namespace and Pod name
// (capped at servingMaxScopePods = 100 Pods and further bounded by
// prom.MaxWorkloadQueryBytes). Pods is nil when Pod membership was not checked
// (for example on 403 access_denied or prometheus_unavailable) and 0 when
// the workload currently controls zero Pods.
type ServingMetricsResponse struct {
	Status ServingMetricsState `json:"status"`
	Engine ServingEngine       `json:"engine"`
	Reason string              `json:"reason,omitempty"`
	// Error mirrors Reason on 4xx/5xx responses so standard HTTP clients see error.
	Error             string                `json:"error,omitempty"`
	Target            ServingTarget         `json:"target"`
	Range             string                `json:"range,omitempty"`
	Start             int64                 `json:"start,omitempty"`
	End               int64                 `json:"end,omitempty"`
	StepSeconds       float64               `json:"stepSeconds,omitempty"`
	RateWindowSeconds float64               `json:"rateWindowSeconds,omitempty"`
	Pods              *int                  `json:"pods,omitempty"`
	PodsTotal         int                   `json:"podsTotal,omitempty"`
	ClusterScope      *ClusterScope         `json:"clusterScope,omitempty"`
	Panels            *ServingMetricsPanels `json:"panels,omitempty"`
}

var servingProbeMetricNames = []string{
	"vllm:kv_cache_usage_perc",
	"vllm:gpu_cache_usage_perc",
	"vllm:num_requests_waiting",
	"vllm:time_to_first_token_seconds_bucket",
	"kserve_vllm:kv_cache_usage_perc",
	"kserve_vllm:gpu_cache_usage_perc",
	"kserve_vllm:num_requests_waiting",
	"kserve_vllm:time_to_first_token_seconds_bucket",
	"sglang:token_usage",
	"sglang:num_queue_reqs",
	"sglang:time_to_first_token_seconds_bucket",
}

const (
	servingPresenceTagLabel = "radar_serving_metric"
	// servingMaxScopePods caps initial Pod selection. Final Pod inclusion is
	// further bounded against prom.MaxWorkloadQueryBytes (16 KiB) after cluster
	// scope filters are resolved so repeated-selector TTFT queries stay in budget.
	servingMaxScopePods = 100
)

// fitPodsToServingQueryBudget trims pods so the worst-case serving PromQL
// query (repeated-selector TTFT histogram_quantile + >0 gate, including the
// resolved namespace, cluster-scope filter, and actual rate window) stays
// strictly within prom.MaxWorkloadQueryBytes (16 KiB). Returns nil if even a
// single Pod exceeds the query budget.
func fitPodsToServingQueryBudget(pods []string, namespace, scopeFilter, rateWinStr string) []string {
	if len(pods) == 0 {
		return nil
	}
	nsQuoted := strconv.Quote(namespace)
	worstCaseLen := func(n int) int {
		base := "namespace=" + nsQuoted + "," + labelRegexMatcher("pod", pods[:n])
		sel := withScope(base, scopeFilter)
		// Longest metric & dedupe dims: sglang:time_to_first_token_seconds_bucket
		// with 6 dedupe dims and repeated selector in bucketExpr + infRateExpr.
		const longestMetric = "sglang:time_to_first_token_seconds_bucket"
		const longestDedupe = "namespace, pod, dp_rank, is_streaming, engine_type, priority"
		bucket := `sum by (le) (max by (` + longestDedupe + `, le) (rate(` + vectorSelector(longestMetric, sel) + `[` + rateWinStr + `])))`
		infRate := `sum(max by (` + longestDedupe + `) (rate(` + vectorSelector(longestMetric, sel+`,le="+Inf"`) + `[` + rateWinStr + `])))`
		return len(`histogram_quantile(0.95, ` + bucket + `) and (` + infRate + ` > 0)`)
	}
	if worstCaseLen(1) > prom.MaxWorkloadQueryBytes {
		return nil
	}
	if worstCaseLen(len(pods)) <= prom.MaxWorkloadQueryBytes {
		return pods
	}
	lo, hi := 1, len(pods)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if worstCaseLen(mid) <= prom.MaxWorkloadQueryBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return pods[:lo]
}

type servingOptions struct {
	rangeName string
	start     time.Time
	end       time.Time
	step      time.Duration
	podScope  PodScope
}

func servingViewScopeRequest(sel prom.PodSelection, span time.Duration, at time.Time) ViewScopeRequest {
	subject := "namespace=" + strconv.Quote(sel.Namespace) + "," + labelRegexMatcher("pod", sel.Pods)
	anchors := BoundViewAnchors(sel.Pods)
	metrics := make([]ViewMetric, 0, len(servingProbeMetricNames))
	for _, name := range servingProbeMetricNames {
		metrics = append(metrics, ViewMetric{
			Name:            name,
			Subject:         subject,
			AnchorLabel:     "pod",
			AnchorValues:    anchors,
			AnchorNamespace: sel.Namespace,
			Foreign:         PodForeignCheck(false),
		})
	}
	return ViewScopeRequest{
		View:      "serving_workload",
		Metrics:   metrics,
		Joined:    true,
		Span:      max(span, viewScopeMinSpan),
		At:        at,
		Namespace: sel.Namespace,
	}
}

func collectServingMetrics(ctx context.Context, deps gpuDeps, target ServingTarget, opts servingOptions) (ServingMetricsResponse, error) {
	rateWin := prom.WorkloadRateWindow(opts.step)
	rateWinStr := promSeconds(rateWin)
	// Pre-trim before ResolveChartScope so scope-probe selectors stay bounded.
	fittedPods := fitPodsToServingQueryBudget(opts.podScope.Selection.Pods, opts.podScope.Selection.Namespace, "", rateWinStr)
	opts.podScope.Selection.Pods = fittedPods
	podCount := len(fittedPods)
	resp := ServingMetricsResponse{
		Status:            ServingMetricsNoServingSeries,
		Engine:            ServingEngineNone,
		Target:            target,
		Range:             opts.rangeName,
		Start:             opts.start.Unix(),
		End:               opts.end.Unix(),
		StepSeconds:       opts.step.Seconds(),
		RateWindowSeconds: rateWin.Seconds(),
		Pods:              &podCount,
		PodsTotal:         opts.podScope.CurrentTotal,
	}

	if deps.connectErr != nil {
		if ctx.Err() != nil || errors.Is(deps.connectErr, errDiscoverySuperseded) {
			return resp, deps.connectErr
		}
		resp.Status = ServingMetricsPrometheusUnavailable
		resp.Reason = sanitizeGPUConnectError(deps.connectErr)
		return resp, nil
	}
	if deps.q == nil || deps.resolve == nil {
		resp.Status = ServingMetricsPrometheusUnavailable
		resp.Reason = "Prometheus client is not connected."
		return resp, nil
	}
	if podCount == 0 {
		resp.Status = ServingMetricsNoServingSeries
		resp.Reason = "This workload currently controls no Pods."
		return resp, nil
	}

	span := opts.end.Sub(opts.start) + rateWin + chartImplicitLookback
	view, err := ResolveChartScope(ctx, deps.resolve, servingViewScopeRequest(opts.podScope.Selection, span, opts.end))
	if err != nil {
		return resp, err
	}
	resp.ClusterScope = ClusterScopeOf(view)
	if view.ProbeFailed {
		resp.Status = ServingMetricsQueryFailed
		resp.Reason = view.Note
		if resp.Reason == "" {
			resp.Reason = viewScopeUnknownNote
		}
		return resp, nil
	}
	if view.Withheld {
		resp.Status = ServingMetricsScopeUnprovable
		resp.Reason = view.Note
		if resp.Reason == "" {
			resp.Reason = "Cluster scope could not be proven for serving metrics."
		}
		return resp, nil
	}

	// Re-budget after ResolveChartScope using the longest resolved cluster-scope
	// filter so even very long cluster labels keep repeated-selector TTFT queries
	// strictly within prom.MaxWorkloadQueryBytes.
	longestFilter := ""
	for _, name := range servingProbeMetricNames {
		if f := view.Filter(name); len(f) > len(longestFilter) {
			longestFilter = f
		}
	}
	fittedPods = fitPodsToServingQueryBudget(opts.podScope.Selection.Pods, opts.podScope.Selection.Namespace, longestFilter, rateWinStr)
	opts.podScope.Selection.Pods = fittedPods
	podCount = len(fittedPods)
	resp.Pods = &podCount
	if podCount == 0 {
		resp.Status = ServingMetricsQueryFailed
		resp.Reason = "Serving metrics query exceeded Prometheus query size budget."
		return resp, nil
	}

	nsQuoted := strconv.Quote(opts.podScope.Selection.Namespace)
	basePodSel := "namespace=" + nsQuoted + "," + labelRegexMatcher("pod", opts.podScope.Selection.Pods)

	selExprFor := func(metric, extra string) string {
		sel := withScope(basePodSel, view.Filter(metric))
		if extra != "" {
			sel = sel + "," + extra
		}
		return vectorSelector(metric, sel)
	}

	// Probe metric presence in batches respecting prom.MaxWorkloadQueryBytes (16 KiB)
	// and requiring complete responses so partial Thanos/Mimir answers never read as absence.
	probeWindow := promSeconds(max(opts.end.Sub(opts.start)+chartImplicitLookback, viewScopeMinSpan))
	present, err := detectPresentServingMetrics(ctx, deps.q, opts.end, probeWindow, selExprFor)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errDiscoverySuperseded) {
			return resp, err
		}
		resp.Status = ServingMetricsQueryFailed
		resp.Reason = sanitizeServingQueryError("presence probe", err)
		return resp, nil
	}

	engine, multiEngine := detectServingEngine(present)
	if engine == ServingEngineNone {
		resp.Status = ServingMetricsNoServingSeries
		resp.Reason = "No vLLM or SGLang metrics were found for this workload's current Pods."
		return resp, nil
	}

	resp.Status = ServingMetricsAvailable
	resp.Engine = engine
	if multiEngine {
		resp.Reason = "Both vLLM and SGLang series were observed on this workload; showing vLLM."
	}

	var cachePanel, queuePanel, ttftPanel ServingMetricPanel

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		cachePanel = queryServingCachePanel(gctx, deps.q, engine, present, selExprFor, opts)
		return nil
	})
	g.Go(func() error {
		queuePanel = queryServingQueuePanel(gctx, deps.q, engine, present, selExprFor, opts)
		return nil
	})
	g.Go(func() error {
		ttftPanel = queryServingTTFTPanel(gctx, deps.q, engine, present, selExprFor, rateWinStr, opts)
		return nil
	})
	_ = g.Wait()

	panels := &ServingMetricsPanels{
		CacheOccupancy: cachePanel,
		WaitingQueue:   queuePanel,
		TTFT:           ttftPanel,
	}
	resp.Panels = panels

	if cachePanel.State == ServingPanelQueryFailed &&
		queuePanel.State == ServingPanelQueryFailed &&
		ttftPanel.State == ServingPanelQueryFailed {
		resp.Status = ServingMetricsQueryFailed
		resp.Reason = "Prometheus queries failed while collecting serving metrics."
		return resp, nil
	}

	return resp, nil
}

func detectPresentServingMetrics(
	ctx context.Context,
	q gpuQuerier,
	at time.Time,
	probeWindow string,
	selExprFor func(metric, extra string) string,
) (map[string]bool, error) {
	present := map[string]bool{}
	var batches [][]string
	var cur []string
	curBytes := 0
	const sepLen = 4 // " or "

	for _, name := range servingProbeMetricNames {
		expr := viewTagged(
			servingPresenceTagLabel,
			name,
			"count(count_over_time("+selExprFor(name, "")+"["+probeWindow+"]))",
		)
		addLen := len(expr)
		if len(cur) > 0 {
			addLen += sepLen
		}
		if len(cur) > 0 && curBytes+addLen > prom.MaxWorkloadQueryBytes {
			batches = append(batches, cur)
			cur = []string{expr}
			curBytes = len(expr)
		} else {
			cur = append(cur, expr)
			curBytes += addLen
		}
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}

	for _, batch := range batches {
		res, err := requireComplete(q.QueryAtPost(ctx, strings.Join(batch, " or "), at))
		if err != nil {
			return nil, err
		}
		for _, s := range res.Series {
			if name := s.Labels[servingPresenceTagLabel]; name != "" {
				present[name] = true
			}
		}
	}
	return present, nil
}

func detectServingEngine(present map[string]bool) (engine ServingEngine, multi bool) {
	hasVLLM := false
	hasSGLang := false
	for name := range present {
		switch {
		case strings.HasPrefix(name, "vllm:"), strings.HasPrefix(name, "kserve_vllm:"):
			hasVLLM = true
		case strings.HasPrefix(name, "sglang:"):
			hasSGLang = true
		}
	}
	if hasVLLM && hasSGLang {
		return ServingEngineVLLM, true
	}
	if hasVLLM {
		return ServingEngineVLLM, false
	}
	if hasSGLang {
		return ServingEngineSGLang, false
	}
	return ServingEngineNone, false
}

func pickVLLMPrefixFor(present map[string]bool, suffix string) (string, bool) {
	if present["vllm:"+suffix] {
		return "vllm:" + suffix, true
	}
	if present["kserve_vllm:"+suffix] {
		return "kserve_vllm:" + suffix, true
	}
	return "", false
}

func queryServingCachePanel(
	ctx context.Context,
	q gpuQuerier,
	engine ServingEngine,
	present map[string]bool,
	selExprFor func(metric, extra string) string,
	opts servingOptions,
) ServingMetricPanel {
	label := "KV-cache occupancy"
	if engine == ServingEngineSGLang {
		label = "Token cache occupancy"
	}
	panel := ServingMetricPanel{
		Label:  label,
		Unit:   "percent",
		State:  ServingPanelUnavailable,
		Series: []prom.Series{},
	}

	var innerExpr string
	var metrics []string
	switch engine {
	case ServingEngineVLLM:
		kvName, hasKV := pickVLLMPrefixFor(present, "kv_cache_usage_perc")
		gpuName, hasGPU := pickVLLMPrefixFor(present, "gpu_cache_usage_perc")
		switch {
		case hasKV && hasGPU:
			metrics = []string{kvName, gpuName}
			innerExpr = fmt.Sprintf(
				`max by (namespace, pod, engine) (%s) or max by (namespace, pod, engine) (%s)`,
				selExprFor(kvName, ""),
				selExprFor(gpuName, ""),
			)
		case hasKV:
			metrics = []string{kvName}
			innerExpr = fmt.Sprintf(`max by (namespace, pod, engine) (%s)`, selExprFor(kvName, ""))
		case hasGPU:
			metrics = []string{gpuName}
			innerExpr = fmt.Sprintf(`max by (namespace, pod, engine) (%s)`, selExprFor(gpuName, ""))
		default:
			panel.Reason = "Cache occupancy metric not exported by this workload."
			return panel
		}
	case ServingEngineSGLang:
		tokName := "sglang:token_usage"
		if !present[tokName] {
			panel.Reason = "sglang:token_usage metric not exported by this workload."
			return panel
		}
		metrics = []string{tokName}
		innerExpr = fmt.Sprintf(`max by (namespace, pod, dp_rank) (%s)`, selExprFor(tokName, ""))
	}

	panel.Metrics = metrics
	maxExpr := fmt.Sprintf(`100 * max(%s)`, innerExpr)
	avgExpr := fmt.Sprintf(`100 * avg(%s)`, innerExpr)

	var maxRes, avgRes *prom.QueryResult
	var maxErr, avgErr error
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		maxRes, maxErr = requireComplete(q.QueryRangePost(gctx, maxExpr, opts.start, opts.end, opts.step))
		return nil
	})
	g.Go(func() error {
		avgRes, avgErr = requireComplete(q.QueryRangePost(gctx, avgExpr, opts.start, opts.end, opts.step))
		return nil
	})
	_ = g.Wait()

	if maxErr != nil && avgErr != nil {
		panel.State = ServingPanelQueryFailed
		panel.Reason = sanitizeServingQueryError("cache occupancy", maxErr)
		return panel
	}
	panel.Incomplete = maxErr != nil || avgErr != nil

	var out []prom.Series
	if maxErr == nil {
		out = append(out, sanitizeServingSeries(maxRes, map[string]string{"agg": "max"}, 0, 100)...)
	}
	if avgErr == nil {
		out = append(out, sanitizeServingSeries(avgRes, map[string]string{"agg": "avg"}, 0, 100)...)
	}
	if !hasFinitePoints(out) {
		panel.State = ServingPanelUnavailable
		panel.Reason = "No samples returned in the selected time range."
		return panel
	}
	panel.State = ServingPanelAvailable
	panel.Series = out
	return panel
}

func queryServingQueuePanel(
	ctx context.Context,
	q gpuQuerier,
	engine ServingEngine,
	present map[string]bool,
	selExprFor func(metric, extra string) string,
	opts servingOptions,
) ServingMetricPanel {
	panel := ServingMetricPanel{
		Label:  "Waiting queue",
		Unit:   "count",
		State:  ServingPanelUnavailable,
		Series: []prom.Series{},
	}

	var expr string
	switch engine {
	case ServingEngineVLLM:
		name, ok := pickVLLMPrefixFor(present, "num_requests_waiting")
		if !ok {
			panel.Reason = "Waiting queue metric not exported by this workload."
			return panel
		}
		panel.Metrics = []string{name}
		expr = fmt.Sprintf(`sum(max by (namespace, pod, engine) (%s))`, selExprFor(name, ""))
	case ServingEngineSGLang:
		name := "sglang:num_queue_reqs"
		if !present[name] {
			panel.Reason = "sglang:num_queue_reqs metric not exported by this workload."
			return panel
		}
		panel.Metrics = []string{name}
		// Dedupe across TP ranks within each (namespace, pod, dp_rank) before summing.
		expr = fmt.Sprintf(`sum(max by (namespace, pod, dp_rank) (%s))`, selExprFor(name, ""))
	}

	res, err := requireComplete(q.QueryRangePost(ctx, expr, opts.start, opts.end, opts.step))
	if err != nil {
		panel.State = ServingPanelQueryFailed
		panel.Reason = sanitizeServingQueryError("waiting queue", err)
		return panel
	}
	series := sanitizeServingSeries(res, map[string]string{"metric": "Waiting queue"}, 0, math.Inf(1))
	if !hasFinitePoints(series) {
		panel.State = ServingPanelUnavailable
		panel.Reason = "No samples returned in the selected time range."
		return panel
	}
	panel.State = ServingPanelAvailable
	panel.Series = series
	return panel
}

func queryServingTTFTPanel(
	ctx context.Context,
	q gpuQuerier,
	engine ServingEngine,
	present map[string]bool,
	selExprFor func(metric, extra string) string,
	rateWinStr string,
	opts servingOptions,
) ServingMetricPanel {
	panel := ServingMetricPanel{
		Label:  "Time to first token",
		Unit:   "seconds",
		State:  ServingPanelUnavailable,
		Series: []prom.Series{},
	}

	var bucketMetric string
	var dedupeDims string
	switch engine {
	case ServingEngineVLLM:
		name, ok := pickVLLMPrefixFor(present, "time_to_first_token_seconds_bucket")
		if !ok {
			panel.Reason = "TTFT histogram not exported by this workload."
			return panel
		}
		bucketMetric = name
		dedupeDims = "namespace, pod, engine"
	case ServingEngineSGLang:
		bucketMetric = "sglang:time_to_first_token_seconds_bucket"
		if !present[bucketMetric] {
			panel.Reason = bucketMetric + " histogram not exported by this workload."
			return panel
		}
		// Preserve logical SGLang request populations (is_streaming, engine_type, priority)
		// across TP-rank scrape deduplication so distinct populations are summed, not max'd.
		dedupeDims = "namespace, pod, dp_rank, is_streaming, engine_type, priority"
	}
	panel.Metrics = []string{bucketMetric}

	// Assumes homogeneous histogram bucket boundaries across workload replicas,
	// matching standard Prometheus and vLLM/SGLang Grafana dashboard queries.
	bucketExpr := fmt.Sprintf(
		`sum by (le) (max by (%s, le) (rate(%s[%s])))`,
		dedupeDims, selExprFor(bucketMetric, ""), rateWinStr,
	)
	infRateExpr := fmt.Sprintf(
		`sum(max by (%s) (rate(%s[%s])))`,
		dedupeDims, selExprFor(bucketMetric, `le="+Inf"`), rateWinStr,
	)

	p50Expr := fmt.Sprintf(`histogram_quantile(0.50, %s) and (%s > 0)`, bucketExpr, infRateExpr)
	p95Expr := fmt.Sprintf(`histogram_quantile(0.95, %s) and (%s > 0)`, bucketExpr, infRateExpr)

	var p50Res, p95Res *prom.QueryResult
	var p50Err, p95Err error
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		p50Res, p50Err = requireComplete(q.QueryRangePost(gctx, p50Expr, opts.start, opts.end, opts.step))
		return nil
	})
	g.Go(func() error {
		p95Res, p95Err = requireComplete(q.QueryRangePost(gctx, p95Expr, opts.start, opts.end, opts.step))
		return nil
	})
	_ = g.Wait()

	if p50Err != nil && p95Err != nil {
		panel.State = ServingPanelQueryFailed
		panel.Reason = sanitizeServingQueryError("TTFT", p95Err)
		return panel
	}
	panel.Incomplete = p50Err != nil || p95Err != nil

	var out []prom.Series
	if p50Err == nil {
		out = append(out, sanitizeServingSeries(p50Res, map[string]string{"percentile": "p50"}, 0, math.Inf(1))...)
	}
	if p95Err == nil {
		out = append(out, sanitizeServingSeries(p95Res, map[string]string{"percentile": "p95"}, 0, math.Inf(1))...)
	}
	if hasFinitePoints(out) {
		panel.State = ServingPanelAvailable
		panel.Series = out
		return panel
	}

	// Only claim no_traffic when both percentile queries succeeded AND the +Inf
	// bucket rate explicitly produced finite zero samples covering the window
	// (no NaN/Inf samples and sufficient step coverage so a single zero at the
	// end of an empty gap never claims window-wide zero traffic).
	if !panel.Incomplete {
		infRes, infErr := requireComplete(q.QueryRangePost(ctx, infRateExpr, opts.start, opts.end, opts.step))
		if infErr == nil && isMeasuredZeroTraffic(infRes, opts.start, opts.end, opts.step) {
			panel.State = ServingPanelNoTraffic
			panel.Reason = "Observed zero requests across this time range."
			return panel
		}
	}

	panel.State = ServingPanelUnavailable
	panel.Reason = "No valid TTFT samples observed in this time range."
	return panel
}

func isMeasuredZeroTraffic(res *prom.QueryResult, start, end time.Time, step time.Duration) bool {
	if res == nil || len(res.Series) == 0 {
		return false
	}
	expectedSteps := 1
	if step > 0 && end.After(start) {
		expectedSteps = int(end.Sub(start)/step) + 1
	}
	finiteZeroCount := 0
	for _, s := range res.Series {
		for _, dp := range s.DataPoints {
			if math.IsNaN(dp.Value) || math.IsInf(dp.Value, 0) {
				return false
			}
			if dp.Value != 0 {
				return false
			}
			finiteZeroCount++
		}
	}
	return finiteZeroCount >= expectedSteps
}

func sanitizeServingSeries(res *prom.QueryResult, labels map[string]string, minVal, maxVal float64) []prom.Series {
	if res == nil || len(res.Series) == 0 {
		return nil
	}
	out := make([]prom.Series, 0, len(res.Series))
	for _, s := range res.Series {
		pts := make([]prom.DataPoint, 0, len(s.DataPoints))
		for _, dp := range s.DataPoints {
			v := dp.Value
			if math.IsNaN(v) || math.IsInf(v, 0) || v < minVal {
				pts = append(pts, prom.DataPoint{Timestamp: dp.Timestamp, Value: math.NaN()})
				continue
			}
			if !math.IsInf(maxVal, 1) && v > maxVal {
				v = maxVal
			}
			pts = append(pts, prom.DataPoint{Timestamp: dp.Timestamp, Value: v})
		}
		if len(pts) == 0 {
			continue
		}
		merged := map[string]string{}
		for k, v := range labels {
			merged[k] = v
		}
		out = append(out, prom.Series{Labels: merged, DataPoints: pts})
	}
	return out
}

func hasFinitePoints(series []prom.Series) bool {
	for _, s := range series {
		for _, dp := range s.DataPoints {
			if !math.IsNaN(dp.Value) && !math.IsInf(dp.Value, 0) {
				return true
			}
		}
	}
	return false
}

func sanitizeServingQueryError(stage string, err error) string {
	errorlog.Record("prometheus", "warning", "Serving metrics %s failed: %v", stage, err)
	switch {
	case errors.Is(err, prom.ErrPartialResponse):
		return "Prometheus returned an incomplete (partial) response for serving metrics."
	case errors.Is(err, prom.ErrQueryWarning):
		return "Prometheus returned query warnings for serving metrics."
	case errors.Is(err, context.DeadlineExceeded):
		return "Serving metrics query timed out."
	}
	var httpErr *prom.HTTPError
	if errors.As(err, &httpErr) {
		return fmt.Sprintf("Prometheus returned HTTP %d while querying serving metrics.", httpErr.StatusCode)
	}
	return "Prometheus query failed while collecting serving metrics."
}
