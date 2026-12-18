package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
)

// Application HTTP recovery evidence: what one Deployment's own Pods counted
// in http_requests_total over the five minutes before a fix and the latest
// completed five-minute window after it. It reports counter changes only. Whether they amount to a
// recovery is decided by the caller, once, and never here.
//
// The named job scrapes a counter from the Pods. It covers
// every caller of those Pods, probes and in-cluster clients included, and is
// not evidence about an ingress, a public route or a Kubernetes alert.

const (
	httpRecoveryWindow = prom.HTTPRecoveryWindow
	// httpRecoverySettle is how long after the post window ends its last
	// scrapes are given to reach the store before the window is read.
	httpRecoverySettle = 30 * time.Second
	// httpRecoveryMaxAge bounds how far back a fix may be: the cluster scope is
	// proven against today's Pods and the Deployment's identity against today's
	// object.
	httpRecoveryMaxAge = 24 * time.Hour
)

const (
	httpRecoveryEvidence = "application_http_5xx"

	httpRecoveryAvailable   = "available"
	httpRecoveryPending     = "pending"
	httpRecoveryUnavailable = "unavailable"

	httpRecoveryPostWindowIncomplete = "post_window_incomplete"
	httpRecoveryWorkloadNotFound     = "workload_not_found"
	httpRecoveryWorkloadNotPresent   = "workload_not_present_across_windows"
	httpRecoveryScopeUnverified      = "cluster_scope_unverified"
	httpRecoverySourceUnsupported    = "metrics_source_unsupported"
	httpRecoveryQueryFailed          = "metrics_query_failed"
	httpRecoveryOwnershipUnavailable = "ownership_unavailable"
	httpRecoveryNoTelemetry          = "no_telemetry"
	httpRecoveryIncompleteCoverage   = "incomplete_pod_coverage"
	httpRecoveryAmbiguousPopulation  = "ambiguous_scrape_population"
	httpRecoveryInvalidStatus        = "invalid_status_label"
	httpRecoveryErrorCounterAbsent   = "error_counter_absent"
)

// httpRecoverySource names the metric and how its change is computed: PromQL
// increase() over exactly the window. That extrapolates to the window's edges
// from the scrapes inside it, so every count is declared an estimate.
type httpRecoverySource struct {
	Metric string `json:"metric"`

	Job       string `json:"job,omitempty"`
	Method    string `json:"method"`
	Estimated bool   `json:"estimated"`
}

// httpRecoveryCounts are one window's bounds and its measured counter changes. A partial
// response can contain the known request denominator. Absent counts are not zero.
type httpRecoveryCounts struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Requests  *float64  `json:"requests,omitempty"`
	Errors5xx *float64  `json:"errors5xx,omitempty"`
	Pods      *int      `json:"pods,omitempty"`
}

type httpRecoveryResponse struct {
	Evidence        string     `json:"evidence"`
	Kind            string     `json:"kind"`
	Namespace       string     `json:"namespace"`
	Name            string     `json:"name"`
	State           string     `json:"state"`
	Reason          string     `json:"reason,omitempty"`
	Message         string     `json:"message,omitempty"`
	FixedAt         time.Time  `json:"fixedAt"`
	TargetUID       string     `json:"targetUID,omitempty"`
	TargetCreatedAt *time.Time `json:"targetCreatedAt,omitempty"`

	AvailableAt *time.Time         `json:"availableAt,omitempty"`
	Source      httpRecoverySource `json:"source"`
	Before      httpRecoveryCounts `json:"before"`
	After       httpRecoveryCounts `json:"after"`
}

func newHTTPRecovery(namespace, name string, fixedAt time.Time) httpRecoveryResponse {
	fixedAt = fixedAt.UTC()
	return httpRecoveryResponse{
		Evidence: httpRecoveryEvidence, Kind: "Deployment", Namespace: namespace, Name: name,
		State: httpRecoveryUnavailable, FixedAt: fixedAt,
		Source: httpRecoverySource{Metric: prom.ApplicationHTTPMetric, Method: "increase", Estimated: true},
		Before: httpRecoveryCounts{Start: fixedAt.Add(-httpRecoveryWindow), End: fixedAt},
		After:  httpRecoveryCounts{Start: fixedAt, End: fixedAt.Add(httpRecoveryWindow)},
	}
}

func (r *httpRecoveryResponse) unavailable(reason, message string) {
	r.State, r.Reason, r.Message = httpRecoveryUnavailable, reason, message
}

// parseHTTPRecoveryRequest reads the one parameter the route takes. Anything
// else is refused rather than ignored, so a caller cannot believe it chose the
// query, the windows, the cluster or the observer.
func parseHTTPRecoveryRequest(raw string, now time.Time) (time.Time, string) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return time.Time{}, "Malformed recovery query parameters."
	}
	for key, values := range query {
		if key != "fixedAt" || len(values) != 1 {
			return time.Time{}, "http-recovery accepts exactly one query parameter, fixedAt (RFC 3339)."
		}
	}
	fixedAt, err := time.Parse(time.RFC3339, query.Get("fixedAt"))
	if err != nil {
		return time.Time{}, "fixedAt is required and must be an RFC 3339 timestamp, for example 2026-01-02T15:04:05Z."
	}
	// The store is read at whole seconds; the response carries the instant used.
	fixedAt = fixedAt.Truncate(time.Second)
	if fixedAt.After(now) {
		return time.Time{}, "fixedAt is in the future."
	}
	if now.Sub(fixedAt) > httpRecoveryMaxAge {
		return time.Time{}, "fixedAt is more than 24 hours ago; application HTTP evidence is only read for recent fixes."
	}
	return fixedAt, ""
}

// admit decides what needs no metrics: whether the post window has finished,
// and whether the Deployment in this cluster now is the one that existed when
// the before window began. A Deployment created later has replaced a
// same-named one, whose Pods its name would otherwise claim.
func (r *httpRecoveryResponse) admit(uid string, created, now time.Time) bool {
	if uid != "" && !created.IsZero() {
		r.TargetUID, r.TargetCreatedAt = uid, &created
	}

	if uid == "" {
		r.unavailable(httpRecoveryWorkloadNotFound, "This Deployment is not in the cluster now, so it cannot be confirmed as the workload that ran across both windows.")
		return false
	}
	if created.IsZero() || created.After(r.Before.Start) {
		r.unavailable(httpRecoveryWorkloadNotPresent, "This Deployment was created after the before window began. An earlier Deployment with the same name is a different workload, so its requests are not reported as this one's.")
		return false
	}
	if ready := r.After.End.Add(httpRecoverySettle); now.Before(ready) {
		r.State, r.Reason, r.AvailableAt = httpRecoveryPending, httpRecoveryPostWindowIncomplete, &ready
		r.Message = "The 5-minute window after fixedAt has not finished, so neither window is reported yet. Check again at availableAt."
		return false
	}
	// Rechecking later must measure the service now, even when the first
	// five minutes after the fix were still bad. Leave time for ingestion.
	r.After.End = now.UTC().Add(-httpRecoverySettle).Truncate(time.Second)
	r.After.Start = r.After.End.Add(-httpRecoveryWindow)
	return true
}

var httpStatusCode = regexp.MustCompile(`^[1-5][0-9][0-9]$`)

// measure reads both windows under a verified cluster scope and reports
// counts only when both are whole. One unusable window withholds both.
func (r *httpRecoveryResponse) measure(ctx context.Context, q instantQuerier, scope ViewScope) {
	cluster, ok := recoveryClusterFilter(scope)
	if !ok {
		r.unavailable(httpRecoveryScopeUnverified, historyScopeRemedy)
		return
	}
	queries, err := prom.BuildHTTPRecoveryQueries(r.Namespace, r.Name, cluster)
	if err != nil || len(queries.Counters) > prom.MaxWorkloadQueryBytes || len(queries.Coverage) > prom.MaxWorkloadQueryBytes {
		r.unavailable(httpRecoveryQueryFailed, "The evidence query could not be built within Radar's safe metrics query limit.")
		return
	}
	var measured [2]httpRecoveryMeasurement
	for i, window := range []httpRecoveryCounts{r.Before, r.After} {
		m, reason, message := measureHTTPRecoveryWindow(ctx, strictInstantQuerier{q}, queries, window.End)
		if reason != "" {
			r.unavailable(reason, []string{"Before", "After"}[i]+" window: "+message)
			return
		}
		measured[i] = m
	}
	before, after := measured[0], measured[1]
	if before.population != after.population {
		r.unavailable(httpRecoveryAmbiguousPopulation, "The scrape job or Prometheus replica changed between observations.")
		return
	}
	r.Source.Job = after.population[0]
	r.Before.Requests, r.Before.Errors5xx, r.Before.Pods = &before.requests, &before.errors5xx, &before.pods
	r.After.Requests, r.After.Pods = &after.requests, &after.pods
	if !after.coversFailingSeries(before) {
		r.unavailable(httpRecoveryErrorCounterAbsent, "The pods reported requests, but a previously failing HTTP counter is absent from the latest scrape. Its error count is unknown.")
		return
	}
	r.State, r.Reason, r.Message = httpRecoveryAvailable, "", ""
	r.After.Errors5xx = &after.errors5xx
}

// A scrape instance may legitimately change when Pods roll. Its job and HA
// replica labels identify the observer that must agree across both windows.
type httpRecoveryMeasurement struct {
	requests, errors5xx float64
	pods                int
	population          [8]string
	errors              map[recoveryErrorSeries]float64
	podErrors           map[string]map[string]bool
}

type recoveryErrorSeries struct {
	pod, instance, dimensions string
}

// coversFailingSeries distinguishes flat counters from a change in instrumentation.
func (after httpRecoveryMeasurement) coversFailingSeries(before httpRecoveryMeasurement) bool {
	for series, increase := range before.errors {
		if increase == 0 {
			continue
		}
		_, continuing := after.podErrors[series.pod]
		if _, exact := after.errors[series]; continuing && !exact {
			return false
		}
		for pod, dimensions := range after.podErrors {
			previous, existed := before.podErrors[pod]
			// A new pod must expose this dimension, even if the failing pod
			// continues. A surviving peer with a previously idle counter
			// must keep it. If the failing pod retired, require coverage
			// throughout the remaining population.
			if (!continuing || !existed || previous[series.dimensions]) && !dimensions[series.dimensions] {
				return false
			}
		}
	}
	return true
}

func measureHTTPRecoveryWindow(ctx context.Context, q instantQuerier, queries prom.HTTPRecoveryQueries, end time.Time) (httpRecoveryMeasurement, string, string) {
	m := httpRecoveryMeasurement{errors: make(map[recoveryErrorSeries]float64), podErrors: make(map[string]map[string]bool)}
	failed := func() (httpRecoveryMeasurement, string, string) {
		return m, httpRecoveryQueryFailed, "the metrics query failed or returned an incomplete answer. No counts are reported."
	}
	sample := func(series prom.Series) (float64, bool) {
		if len(series.DataPoints) != 1 {
			return 0, false
		}
		value := series.DataPoints[0].Value
		return value, !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
	}
	coverage, err := q.QueryAtPost(ctx, queries.Coverage, end)
	if err != nil || coverage == nil || coverage.ResultType != "vector" {
		return failed()
	}
	checks := map[string]float64{}
	for _, series := range coverage.Series {
		value, ok := sample(series)
		if !ok {
			return failed()
		}
		checks[series.Labels["check"]] = value
	}
	owned, observed := checks["owned"], checks["observed"]
	switch {
	case owned < 1:
		return m, httpRecoveryOwnershipUnavailable, "no retained kube-state-metrics ownership (kube_pod_owner and kube_replicaset_owner) shows Pods controlled by this Deployment."
	case observed < 1:
		return m, httpRecoveryNoTelemetry, "none of the Deployment's Pods reported " + prom.ApplicationHTTPMetric + " with namespace and pod labels. This is missing telemetry, not zero requests."
	case checks["partial"] > 0:
		return m, httpRecoveryIncompleteCoverage, "The pod population, owner history or counter samples did not cover this full observation window."
	case observed != owned:
		return m, httpRecoveryIncompleteCoverage, fmt.Sprintf("%.0f of the %.0f Pods the Deployment controlled reported %s. Counts from part of the Pods are not reported.", observed, owned, prom.ApplicationHTTPMetric)
	case checks["targets"] != 1:
		return m, httpRecoveryAmbiguousPopulation, "a Pod's " + prom.ApplicationHTTPMetric + " was scraped by more than one target, so its responses would be counted more than once."
	}
	counters, err := q.QueryAtPost(ctx, queries.Counters, end)
	if err != nil || counters == nil || counters.ResultType != "vector" {
		return failed()
	}
	if len(counters.Series) > prom.MaxHTTPRecoverySeries {
		return failed()
	}
	populations := map[[8]string]bool{}
	invalidStatus := false
	for _, series := range counters.Series {
		value, ok := sample(series)
		if !ok {
			return failed()
		}
		population := [8]string{series.Labels["job"], series.Labels["replica"], series.Labels["prometheus_replica"], series.Labels["__replica__"], series.Labels["prometheus"], series.Labels["service"], series.Labels["endpoint"], series.Labels["container"]}
		if population[0] == "" {
			return m, httpRecoveryAmbiguousPopulation, "The scrape job is missing from this counter."
		}
		populations[population] = true
		m.population = population
		status := series.Labels["status"]
		if !httpStatusCode.MatchString(status) {
			// Responses without a usable status may be errors; they are never
			// counted as successes.
			invalidStatus = invalidStatus || value > 0
			continue
		}
		pod := series.Labels["pod"]
		if pod == "" {
			return failed()
		}
		if m.podErrors[pod] == nil {
			m.podErrors[pod] = make(map[string]bool)
		}
		m.requests += value
		if status[0] == '5' {
			m.errors5xx += value
			// A replacement can change the pod and scrape address. Route, method,
			// status and all other dimensions still identify what was measured.
			labels := maps.Clone(series.Labels)
			delete(labels, "pod")
			delete(labels, "instance")
			dimensions, _ := json.Marshal(labels) // Stable ordering for string label maps.
			key := recoveryErrorSeries{pod: pod, instance: series.Labels["instance"], dimensions: string(dimensions)}
			m.errors[key] = value
			m.podErrors[pod][key.dimensions] = true
		}
	}
	switch {
	case len(populations) == 0:
		return m, httpRecoveryNoTelemetry, "none of the Deployment's Pods reported " + prom.ApplicationHTTPMetric + " with namespace and pod labels. This is missing telemetry, not zero requests."
	case len(populations) > 1:
		return m, httpRecoveryAmbiguousPopulation, prom.ApplicationHTTPMetric + " was collected by more than one scrape job or replica, so responses would be counted more than once."
	case invalidStatus:
		return m, httpRecoveryInvalidStatus, "some counted responses carry no valid HTTP status label, so 5xx responses cannot be separated from them."
	}
	if len(m.podErrors) != int(observed) {
		return failed()
	}
	m.pods = int(owned)
	return m, "", ""
}

// Keep the exact readback matchers, including dimensions that must stay
// absent. A joined owner/counter query may not use an unproven population.
func recoveryClusterFilter(scope ViewScope) (string, bool) {
	if scope.Withheld {
		return "", false
	}
	switch scope.State {
	case ViewScopeSingleClusterAsserted:
		return "", true
	case ViewScopeConfigured, ViewScopeVerified:
		filter := scope.Filter(prom.ApplicationHTTPMetric)
		return filter, filter != "" && scope.Filter("kube_pod_owner") == filter && scope.Filter("kube_replicaset_owner") == filter
	}
	return "", false
}

func (h Routes) handleWorkloadHTTPRecovery(w http.ResponseWriter, r *http.Request) {
	if !k8s.IsConnected() {
		writeError(w, http.StatusServiceUnavailable, "Not connected to cluster")
		return
	}
	if k8s.CanonicalWorkloadKind(chi.URLParam(r, "kind")) != "Deployment" {
		writeError(w, http.StatusBadRequest, "Application HTTP recovery evidence supports Deployment only.")
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !canReadMetricsResource(r, "Deployment", namespace) || !canRead(r, "", "pods", namespace, "list") {
		writeError(w, http.StatusForbidden, "Workload metrics require permission to get this workload kind and list Pods in its namespace.")
		return
	}
	now := time.Now()
	fixedAt, problem := parseHTTPRecoveryRequest(r.URL.RawQuery, now)
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		writeError(w, http.StatusServiceUnavailable, connectionErr.Error())
		return
	}
	cache := client.cache
	if cache == nil {
		writeError(w, http.StatusServiceUnavailable, "cluster cache not ready")
		return
	}
	_, err := ResolvePodScope(r.Context(), cache, "Deployment", namespace, name, 100)
	if err != nil {
		writeWorkloadPodScopeError(w, err)
		return
	}
	resp := newHTTPRecovery(namespace, name, fixedAt)
	var created time.Time
	var uid string
	if lister := cache.Deployments(); lister != nil {
		if deployment, err := lister.Deployments(namespace).Get(name); err == nil {
			created, uid = deployment.CreationTimestamp.Time, string(deployment.UID)
		}
	}
	if !resp.admit(uid, created, now) {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	store, err := client.bindStore(ctx)
	if err != nil {
		if !client.writeChartFailure(w, r.Context(), nil) {
			resp.unavailable(httpRecoveryQueryFailed, "The metrics store could not be reached.")
			writeJSON(w, http.StatusOK, resp)
		}
		return
	}
	// The fixed PromQL is only known to mean what it says on a Prometheus
	// queried directly: not through the metrics relay, and not on GKE's
	// system-metrics reader, which has no application counters.
	if native := client.gkeChartStore(); client.relayActive() || (native != nil && !native.fallback) {
		resp.unavailable(httpRecoverySourceUnsupported, "Application HTTP evidence needs a Prometheus-compatible store that Radar queries directly. The current metrics source is not supported.")
		writeJSON(w, http.StatusOK, resp)
		return
	}
	subject := "namespace=" + strconv.Quote(namespace)
	req := ViewScopeRequest{View: "deployment_http_recovery", Joined: true, Namespace: namespace, Span: httpRecoveryWindow,
		Metrics: []ViewMetric{{Name: prom.ApplicationHTTPMetric, Subject: subject}, {Name: "kube_pod_owner", Subject: subject}, {Name: "kube_replicaset_owner", Subject: subject}},
	}
	var beforeScope ViewScope
	for i, end := range []time.Time{resp.Before.End, resp.After.End} {
		req.At = end
		decision, err := resolveOnConnection(func() bool { return client.ConnectionCurrent(store.conn) }, func() (ViewScope, error) {
			return client.resolveViewScope(ctx, req, cache, true)
		})
		filter, ok := recoveryClusterFilter(decision)
		if err != nil || !ok {
			resp.unavailable(httpRecoveryScopeUnverified, historyScopeRemedy)
			break
		}
		if i == 0 {
			beforeScope = decision
			continue
		}
		if beforeFilter, _ := recoveryClusterFilter(beforeScope); beforeFilter != filter || beforeScope.State != decision.State {
			resp.unavailable(httpRecoveryScopeUnverified, "The metric store identified different cluster populations for the two observations.")
			break
		}
		resp.measure(ctx, store, decision)
	}
	if client.writeChartFailure(w, r.Context(), nil) {
		return
	}
	// The scope proof and the counts must come from the one connection.
	if !client.ConnectionCurrent(store.conn) {
		writeError(w, http.StatusConflict, "metrics connection changed; retry the request")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
