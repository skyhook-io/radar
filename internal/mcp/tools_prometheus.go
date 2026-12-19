package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"

	"github.com/skyhook-io/radar/internal/connectionruntime"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/common/model"

	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/prom"
)

// These are vars so tests can shrink them to exercise timeout paths.
var (
	promQueryTimeout      = 30 * time.Second
	promSuggestionTimeout = 5 * time.Second
	promNearMissTimeout   = 2 * time.Second
)

var errMetricsConnectionClosed = errors.New("metrics connection closed. Retry the request")

var (
	promMetricNamePattern     = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	promVectorSelectorPattern = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)\s*[\{\[]`)
)

const (
	promMaxQueryTimeout      = 180 * time.Second
	promDefaultSince         = time.Hour
	promDefaultMaxPoints     = 300
	promHardMaxPoints        = 600
	promMinStep              = 15 * time.Second
	promDiscoverDefaultLimit = 100
	promDiscoverMaxLimit     = 500
	promDiscoverLookback     = time.Hour
	promSuggestionLimit      = 20
	promMetadataLimit        = 5000
	promRulesDefaultLimit    = 50
	promRulesMaxLimit        = 200
)

type queryPrometheusInput struct {
	Query     string `json:"query" jsonschema:"PromQL query to execute. For metrics with many series (>10), wrap with topk(5, ...) to bound the result. Use discover_metrics first when unsure of metric or label names."`
	Type      string `json:"type,omitempty" jsonschema:"instant (default) for current values, or range for time series history"`
	Since     string `json:"since,omitempty" jsonschema:"range queries: how far back to look, e.g. 30m, 1h, 24h, 7d (default 1h). Ignored for instant"`
	Start     string `json:"start,omitempty" jsonschema:"range queries: RFC3339 start time. Overrides since when set (use with end to zoom into an incident window)"`
	End       string `json:"end,omitempty" jsonschema:"range queries: RFC3339 end time (default now)"`
	Step      string `json:"step,omitempty" jsonschema:"range queries: resolution like 30s, 5m. Omit to auto-calculate; the server lowers resolution when the result would exceed the point budget"`
	MaxPoints int    `json:"max_points,omitempty" jsonschema:"range queries: max data points per series (default 300, max 600). Raise only for 1-3 series when hunting short spikes; narrow the window instead when possible"`
	Timeout   int    `json:"timeout,omitempty" jsonschema:"query timeout in seconds (default 30, max 180). Raise only when a complex long-range query timed out at the default — prefer simplifying the query"`
}

type getPrometheusRulesInput struct {
	Type  string `json:"type,omitempty" jsonschema:"alert for alerting rules, record for recording rules. Omit for both"`
	Name  string `json:"name,omitempty" jsonschema:"case-insensitive substring filter on rule name, e.g. CrashLoop"`
	Group string `json:"group,omitempty" jsonschema:"case-insensitive substring filter on rule group name"`
	State string `json:"state,omitempty" jsonschema:"alerting rules only: firing, pending, or inactive. Implies type=alert"`
	Limit int    `json:"limit,omitempty" jsonschema:"max rules returned (default 50, max 200)"`
}

// ruleWithGroup is the flat shape the tool emits: a prom.Rule with its group
// name stamped on, so the model gets a flat list instead of walking groups.
type ruleWithGroup struct {
	Group string `json:"group"`
	prom.Rule
}

type promRulesResponse struct {
	Count     int             `json:"count"`
	Rules     []ruleWithGroup `json:"rules"`
	Truncated bool            `json:"truncated,omitempty"`
	Note      string          `json:"note,omitempty"`
}

type discoverMetricsInput struct {
	Match string `json:"match,omitempty" jsonschema:"PromQL series selector to filter, e.g. {__name__=~\"node_cpu.*|node_memory.*\"} or {namespace=\"payments\"}. Combine patterns with regex | to reduce calls. Required when label is empty (unfiltered metric-name listing is rarely useful). This tool takes no namespace argument — scope to a namespace inside the selector, as {namespace=\"payments\"}"`
	Label string `json:"label,omitempty" jsonschema:"discover values of this label instead of metric names, e.g. namespace, pod, job, instance"`
	Limit int    `json:"limit,omitempty" jsonschema:"max values returned (default 100, max 500)"`
}

type promQueryResponse struct {
	Warnings           []string        `json:"warnings,omitempty"`
	Infos              []string        `json:"infos,omitempty"`
	AnnotationsOmitted int             `json:"annotationsOmitted,omitempty"`
	Partial            bool            `json:"partial,omitempty"`
	Query              string          `json:"query"`
	Type               string          `json:"type"`
	Start              string          `json:"start,omitempty"`
	End                string          `json:"end,omitempty"`
	Step               string          `json:"step,omitempty"`
	ResultType         string          `json:"resultType,omitempty"`
	SeriesCount        int             `json:"seriesCount"`
	Series             []prom.Series   `json:"series"`
	Truncated          bool            `json:"truncated,omitempty"`
	Summary            json.RawMessage `json:"summary,omitempty"`
	Note               string          `json:"note,omitempty"`
	SuggestedMetrics   []string        `json:"suggestedMetrics,omitempty"`
	// Selectors is the query's vector-selector inventory, so a consumer can
	// tell a query scoped to one workload from a cluster-wide one without
	// re-parsing PromQL. Always an array; SelectorsUnknown marks a query the
	// tokenizer could not account for, which must be read as "any scope".
	Selectors        []prometheus.Selector `json:"selectors"`
	SelectorsUnknown bool                  `json:"selectorsUnknown,omitempty"`
}

type promMetricInfo struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Help string `json:"help,omitempty"`
}

type discoverMetricsResponse struct {
	NearMisses []string         `json:"nearMisses,omitempty"`
	Match      string           `json:"match,omitempty"`
	Label      string           `json:"label,omitempty"`
	Count      int              `json:"count"`
	Metrics    []promMetricInfo `json:"metrics,omitempty"`
	Values     []string         `json:"values,omitempty"`
	Truncated  bool             `json:"truncated,omitempty"`
	Note       string           `json:"note,omitempty"`
	Usage      string           `json:"usage,omitempty"`
}

// openObserveMetricNamesNote answers a metric-name listing on metrics served
// from OpenObserve. OpenObserve lists metric names for the whole
// organization, every cluster's together, and refuses or ignores a cluster
// filter on that listing, so Radar can't narrow it to this cluster.
const openObserveMetricNamesNote = "listing metric names isn't available for metrics served from OpenObserve: it can only list every cluster's metric names together, not this cluster's. Query a metric by its name with query_prometheus instead (e.g. container_cpu_usage_seconds_total, container_memory_working_set_bytes, kube_pod_info), or list a label's values with discover_metrics label=<name> and a match selector that names the metric"

// metricsFromOpenObserve reports whether metrics are being served from
// OpenObserve (local or through Radar Hub) right now.
func metricsFromOpenObserve(c *prometheus.Client) bool {
	if !c.RelayActive() {
		return false
	}
	st := c.GetStatus()
	return st.Source != nil && st.Source.Kind == "openobserve"
}

// requireClusterWideMetrics gates the tools whose queries are unbounded by a
// resource on the any-namespace list-pods SubjectAccessReview, the same
// grant the REST raw-query and cluster-aggregate routes require. Passes
// through when no user is on the context (auth-mode=none).
func requireClusterWideMetrics(ctx context.Context) error {
	if !canReadInNamespace(ctx, "", "pods", "", "list") {
		return errors.New(prometheus.ClusterWideMetricsDeniedMessage)
	}
	return nil
}

func handleQueryPrometheus(ctx context.Context, req *mcp.CallToolRequest, input queryPrometheusInput) (*mcp.CallToolResult, any, error) {
	if err := requireClusterWideMetrics(ctx); err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(input.Query) == "" {
		return nil, nil, fmt.Errorf("query is required — a PromQL expression, e.g. topk(5, rate(container_cpu_usage_seconds_total[5m]))")
	}
	queryType := input.Type
	if queryType == "" {
		queryType = "instant"
	}
	if queryType != "instant" && queryType != "range" {
		return nil, nil, fmt.Errorf("type must be instant or range, got %q", input.Type)
	}

	timeout := resolveQueryTimeout(input.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	set := connectionruntime.Capture(ctx)
	p, connErr := connectProm(ctx, set)
	if connErr != nil {
		return nil, nil, connErr
	}

	resp := promQueryResponse{Query: input.Query, Type: queryType}
	resp.Selectors, resp.SelectorsUnknown = prometheus.ExtractSelectors(input.Query)
	var result *prom.QueryResult
	var err error

	if queryType == "instant" {
		result, err = p.Query(ctx, input.Query)
	} else {
		var start, end time.Time
		start, end, err = resolveRange(input.Since, input.Start, input.End)
		if err != nil {
			return nil, nil, err
		}
		step, stepErr := adjustStep(end.Sub(start), input.Step, input.MaxPoints)
		if stepErr != nil {
			return nil, nil, stepErr
		}
		resp.Start = start.UTC().Format(time.RFC3339)
		resp.End = end.UTC().Format(time.RFC3339)
		resp.Step = step.String()
		result, err = p.QueryRange(ctx, input.Query, start, end, step)
	}
	if err != nil {
		return nil, nil, promQueryError(ctx, input.Query, timeout, err)
	}

	resp.Partial = result.Annotations.Partial
	annotationBytes := 0
	exhausted := false
	for _, kind := range []struct {
		in  []string
		out *[]string
	}{{result.Annotations.Warnings, &resp.Warnings}, {result.Annotations.Infos, &resp.Infos}} {
		for _, annotation := range kind.in {
			annotation = prom.RedactURLs(annotation)
			if exhausted || annotationBytes+len(annotation) > 2048 {
				exhausted = true
				resp.AnnotationsOmitted++
				continue
			}
			*kind.out = append(*kind.out, annotation)
			annotationBytes += len(annotation)
		}
	}
	partialNote := ""
	if resp.Partial {
		partialNote = "backend returned a partial result (some stores did not answer) — absent series are not zero. "
	}
	resp.Note = strings.TrimSpace(partialNote)
	resp.ResultType = result.ResultType
	resp.SeriesCount = len(result.Series)
	resp.Series = []prom.Series{}
	if len(result.Series) == 0 {
		resp.Note = partialNote + "query returned no data — verify metric and label names with discover_metrics"
		prefix := promMetricFamilyPrefix(input.Query)
		if prefix != "" && !metricsFromOpenObserve(set.Metrics) {
			discoveryCtx, discoveryCancel := context.WithTimeout(ctx, promSuggestionTimeout)
			values, truncated, discoveryErr := discoverPromLabelValues(
				discoveryCtx,
				p,
				"__name__",
				[]string{fmt.Sprintf(`{__name__=~"%s.*"}`, prefix)},
				promSuggestionLimit,
			)
			discoveryCancel()
			if discoveryErr == nil && len(values) > 0 {
				resp.SuggestedMetrics = values
				qualifier := ""
				if truncated {
					qualifier = fmt.Sprintf(" (first %d)", promSuggestionLimit)
				}
				resp.Note = partialNote + fmt.Sprintf("query returned no data — suggestedMetrics contains active metric names beginning with %q%s; verify metric and label names with discover_metrics", prefix, qualifier)
			}
		}
		return toJSONResult(resp)
	}

	seriesBytes, err := json.Marshal(result.Series)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal series: %w", err)
	}
	if len(seriesBytes) > prometheus.MaxResponseBytes() {
		resp.Truncated = true
		resp.Summary = prometheus.SummarizeLargeResult(result, input.Query, queryType == "range")
		resp.Note = partialNote + "result too large to return raw — do NOT answer from partial data. Retry with the summary's suggestion (topk), a tighter label selector, or a shorter window; labelCardinality shows which label to constrain."
		return toJSONResult(resp)
	}

	resp.Series = result.Series
	return toJSONResult(resp)
}

func handleDiscoverMetrics(ctx context.Context, req *mcp.CallToolRequest, input discoverMetricsInput) (*mcp.CallToolResult, any, error) {
	if err := requireClusterWideMetrics(ctx); err != nil {
		return nil, nil, err
	}
	if input.Label == "" && strings.TrimSpace(input.Match) == "" {
		return nil, nil, errors.New("match is required when listing metric names — unbounded listing returns thousands of entries; " +
			`use a selector like {__name__=~"node_cpu.*"} or {namespace="payments"}`)
	}

	limit := input.Limit
	if limit <= 0 {
		limit = promDiscoverDefaultLimit
	}
	if limit > promDiscoverMaxLimit {
		limit = promDiscoverMaxLimit
	}

	set := connectionruntime.Capture(ctx)
	if (input.Label == "" || input.Label == "__name__") && metricsFromOpenObserve(set.Metrics) {
		return toJSONResult(discoverMetricsResponse{Match: input.Match, Note: openObserveMetricNamesNote})
	}

	ctx, cancel := context.WithTimeout(ctx, promQueryTimeout)
	defer cancel()

	p, connErr := connectProm(ctx, set)
	if connErr != nil {
		return nil, nil, connErr
	}

	var matches []string
	if strings.TrimSpace(input.Match) != "" {
		matches = []string{input.Match}
	}
	label := input.Label
	if label == "" {
		label = "__name__"
	}
	values, truncated, err := discoverPromLabelValues(ctx, p, label, matches, limit)
	if err != nil {
		return nil, nil, promDiscoverError(ctx, input.Match, err)
	}

	resp := discoverMetricsResponse{
		Match: input.Match,
		Label: input.Label,
		Count: len(values),
	}
	if truncated {
		resp.Truncated = true
		// Count is the post-cap length (== limit); frame it as a floor so the
		// model doesn't read it as an authoritative total. In label mode the
		// caller may have supplied no match, so suggest both levers.
		if input.Label != "" {
			resp.Note = fmt.Sprintf("showing the first %d values — more exist; raise limit, or add/tighten a match selector to scope", limit)
		} else {
			resp.Note = fmt.Sprintf("showing the first %d names — more exist; use a more specific match selector", limit)
		}
	}

	if input.Label != "" {
		resp.Values = values
		return toJSONResult(resp)
	}

	// Metadata enrichment is best-effort: recording rules and remote-write
	// series have no metadata, and a metadata fetch failure must not turn a
	// successful discovery into an error. The limit bounds the catalog pulled
	// on large backends (names beyond it simply degrade to empty type/help).
	metadata, mdErr := p.Metadata(ctx, promMetadataLimit)
	if portforward.IsMemberClosed(ctx, mdErr) {
		return nil, nil, errMetricsConnectionClosed
	}
	if mdErr != nil {
		log.Printf("[mcp] discover_metrics: metadata fetch failed, returning bare names: %v", mdErr)
	}
	resp.Metrics = make([]promMetricInfo, 0, len(values))
	hasCounter := false
	for _, name := range values {
		info := promMetricInfo{Name: name}
		// Prometheus reports a list per name (targets can disagree); the first
		// entry is a fine default for the enrichment hint.
		if entries, ok := metadata[name]; ok && len(entries) > 0 {
			info.Type = entries[0].Type
			info.Help = entries[0].Help
			if info.Type == "counter" {
				hasCounter = true
			}
		}
		resp.Metrics = append(resp.Metrics, info)
	}
	// JIT reminder at the moment the model is about to compose a query: a
	// counter is cumulative, so querying it raw is almost always a mistake.
	if hasCounter {
		resp.Usage = "some results are counters (type=counter) — they only ever increase, so wrap them in rate(metric[5m]) before querying; gauges can be queried directly"
	}
	nearMisses, pattern := discoverPromNearMisses(ctx, p, input.Match, values)
	if set.Metrics != nil && set.Metrics.Closed() {
		return nil, nil, errMetricsConnectionClosed
	}
	resp.NearMisses = nearMisses
	if len(resp.NearMisses) > 0 {
		if resp.Usage != "" {
			resp.Usage += "; "
		}
		resp.Usage += "PromQL regex matchers are fully anchored; nearMisses contain your pattern but were excluded. To match anywhere use __name__=~" + strconv.Quote(".*(?:"+pattern+").*")
	}
	return toJSONResult(resp)
}

func discoverPromNearMisses(ctx context.Context, p *prom.Client, match string, primary []string) ([]string, string) {
	selectors, unknown := prometheus.ExtractSelectors(match)
	if unknown || len(selectors) != 1 || selectors[0].Metric != "" {
		return nil, ""
	}
	nameMatchers := 0
	pattern := ""
	hasScope := false
	var scope []string
	for _, matcher := range selectors[0].Matchers {
		if matcher.Label == "__name__" {
			nameMatchers++
			if matcher.Op != "=~" {
				return nil, ""
			}
			pattern = matcher.Value
			continue
		}
		if matcher.Op == "=" && matcher.Value != "" {
			hasScope = true
		}
		scope = append(scope, matcher.Label+matcher.Op+strconv.Quote(matcher.Value))
	}
	if nameMatchers != 1 || !hasScope {
		return nil, ""
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, ""
	}
	anchored, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return nil, ""
	}
	scopeCtx, cancel := context.WithTimeout(ctx, promNearMissTimeout)
	defer cancel()
	values, truncated, err := discoverPromLabelValues(scopeCtx, p, "__name__", []string{"{" + strings.Join(scope, ",") + "}"}, 500)
	if err != nil || truncated || scopeCtx.Err() != nil {
		return nil, ""
	}
	seen := make(map[string]bool, len(primary))
	for _, name := range primary {
		seen[name] = true
	}
	var nearMisses []string
	for _, name := range values {
		if !seen[name] && re.MatchString(name) && !anchored.MatchString(name) {
			nearMisses = append(nearMisses, name)
			seen[name] = true
		}
	}
	sort.Strings(nearMisses)
	if len(nearMisses) > 10 {
		nearMisses = nearMisses[:10]
	}
	return nearMisses, pattern
}

func discoverPromLabelValues(ctx context.Context, p *prom.Client, label string, matches []string, limit int) ([]string, bool, error) {
	// The one-hour window excludes dead series, while limit+1 distinguishes an
	// exact-limit result from a truncated one.
	end := time.Now()
	start := end.Add(-promDiscoverLookback)
	values, err := p.LabelValues(ctx, label, matches, start, end, limit+1)
	if err != nil {
		return nil, false, err
	}
	// Prometheus versions before 2.55 and some compatible backends ignore the
	// wire limit, so the response must also be capped client-side.
	truncated := len(values) > limit
	if truncated {
		values = values[:limit]
	}
	return values, truncated, nil
}

func promMetricFamilyPrefix(query string) string {
	query = strings.TrimSpace(withoutPromStringLiterals(query))
	name := query
	if !promMetricNamePattern.MatchString(query) {
		if promHasBinaryOperator(query) {
			return ""
		}
		matches := promVectorSelectorPattern.FindAllStringSubmatch(query, -1)
		if len(matches) != 1 {
			return ""
		}
		name = matches[0][1]
	}

	separatorCount := 0
	for i, ch := range name {
		if ch != '_' && ch != ':' {
			continue
		}
		separatorCount++
		if separatorCount == 2 {
			return name[:i]
		}
	}
	return name
}

func promHasBinaryOperator(query string) bool {
	braceDepth := 0
	for i := 0; i < len(query); {
		switch query[i] {
		case '{':
			braceDepth++
			i++
			continue
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
			i++
			continue
		}
		if braceDepth > 0 {
			i++
			continue
		}

		if strings.ContainsRune("+-*/%^><=!", rune(query[i])) {
			return true
		}
		if (query[i] >= 'a' && query[i] <= 'z') || (query[i] >= 'A' && query[i] <= 'Z') || query[i] == '_' {
			start := i
			for i < len(query) && ((query[i] >= 'a' && query[i] <= 'z') || (query[i] >= 'A' && query[i] <= 'Z') || (query[i] >= '0' && query[i] <= '9') || query[i] == '_' || query[i] == ':') {
				i++
			}
			switch query[start:i] {
			case "and", "or", "unless", "atan2":
				return true
			}
			continue
		}
		i++
	}
	return false
}

func withoutPromStringLiterals(query string) string {
	var b strings.Builder
	b.Grow(len(query))
	var quote byte
	escaped := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if quote != 0 {
			if quote != '`' && escaped {
				escaped = false
			} else if quote != '`' && ch == '\\' {
				escaped = true
			} else if ch == quote {
				quote = 0
			}
			b.WriteByte(' ')
			continue
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			quote = ch
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func handleGetPrometheusRules(ctx context.Context, req *mcp.CallToolRequest, input getPrometheusRulesInput) (*mcp.CallToolResult, any, error) {
	if err := requireClusterWideMetrics(ctx); err != nil {
		return nil, nil, err
	}
	if input.Type != "" && input.Type != "alert" && input.Type != "record" {
		return nil, nil, fmt.Errorf("type must be alert or record, got %q", input.Type)
	}
	if input.State != "" && input.State != "firing" && input.State != "pending" && input.State != "inactive" {
		return nil, nil, fmt.Errorf("state must be firing, pending, or inactive, got %q", input.State)
	}

	if input.State != "" && input.Type == "record" {
		return nil, nil, errors.New("state filters alerting rules only — it cannot combine with type=record (recording rules have no state); drop one")
	}

	limit := input.Limit
	if limit <= 0 {
		limit = promRulesDefaultLimit
	}
	if limit > promRulesMaxLimit {
		limit = promRulesMaxLimit
	}

	ctx, cancel := context.WithTimeout(ctx, promQueryTimeout)
	defer cancel()

	p, connErr := connectProm(ctx, connectionruntime.Capture(ctx))
	if connErr != nil {
		return nil, nil, connErr
	}

	groups, err := p.Rules(ctx, input.Type)
	if err != nil {
		if portforward.IsMemberClosed(ctx, err) {
			return nil, nil, errMetricsConnectionClosed
		}
		var httpErr *prom.HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == 404 {
			return nil, nil, errors.New("this metrics backend does not expose /api/v1/rules (common for managed offerings like Amazon Managed Prometheus) — alerting rules are not queryable here")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, nil, fmt.Errorf("fetching prometheus rules timed out after %s", promQueryTimeout)
		}
		// Other HTTP errors (500/503/401/422) go through the shared sanitizer
		// so the backend URL in the raw *prom.HTTPError doesn't leak.
		if e := promHTTPError(err, "rules request", ""); e != nil {
			return nil, nil, e
		}
		return nil, nil, err
	}

	// Flatten the nested groups into one list with the group stamped on each
	// rule (the shape the model reasons over), filtering client-side: older
	// backends ignore the server-side type param, and name/group/state have no
	// server-side equivalent at all.
	var filtered []ruleWithGroup
	for _, g := range groups {
		for _, r := range g.Rules {
			if input.Type == "alert" && r.Type != "alerting" {
				continue
			}
			if input.Type == "record" && r.Type != "recording" {
				continue
			}
			if input.State != "" && r.State != input.State {
				continue
			}
			if input.Name != "" && !strings.Contains(strings.ToLower(r.Name), strings.ToLower(input.Name)) {
				continue
			}
			if input.Group != "" && !strings.Contains(strings.ToLower(g.Name), strings.ToLower(input.Group)) {
				continue
			}
			filtered = append(filtered, ruleWithGroup{Group: g.Name, Rule: r})
		}
	}

	var resp promRulesResponse
	if len(filtered) > limit {
		filtered = filtered[:limit]
		resp.Truncated = true
		resp.Note = "narrow with name, group, state, or type filters"
	}
	if filtered == nil {
		filtered = []ruleWithGroup{}
	}
	resp.Rules = filtered
	resp.Count = len(filtered)
	if len(filtered) == 0 {
		resp.Note = "no rules matched — drop filters to see what exists, or the backend may have no rules configured"
	}
	return toJSONResult(resp)
}

// resolveRange computes the [start, end] window: explicit RFC3339 start/end
// win over since; since defaults to 1h back from now.
func resolveRange(since, startStr, endStr string) (time.Time, time.Time, error) {
	now := time.Now()

	end := now
	if endStr != "" {
		t, err := time.Parse(time.RFC3339, endStr)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid end %q: must be RFC3339, e.g. 2026-01-02T15:04:05Z", endStr)
		}
		end = t
	}

	var start time.Time
	if startStr != "" {
		t, err := time.Parse(time.RFC3339, startStr)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid start %q: must be RFC3339, e.g. 2026-01-02T15:04:05Z", startStr)
		}
		start = t
	} else {
		window := promDefaultSince
		if since != "" {
			d, err := parsePromDuration(since)
			if err != nil {
				return time.Time{}, time.Time{}, err
			}
			window = d
		}
		start = end.Add(-window)
	}

	if !start.Before(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("start (%s) must be before end (%s)",
			start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	}
	return start, end, nil
}

// parsePromDuration resolves the duration strings models reach for, which no
// single parser covers: Go durations (30m, 1h30m, 100ms, 1.5h), Prometheus
// durations including compound and week/year units (7d, 1d12h, 2w, 1y), and
// bare fractional days (1.5d).
func parsePromDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	d, ok := parsePromDurationValue(s)
	if !ok {
		return 0, fmt.Errorf("invalid duration %q: use formats like 30m, 6h, 7d, 1d12h, 2w", s)
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", s)
	}
	return d, nil
}

// parsePromDurationValue tries three grammars, widest compatibility first:
// Go's time.ParseDuration, then Prometheus's model.ParseDuration (adds d/w/y
// and compound units), then a bare fractional-day count that neither accepts.
func parsePromDurationValue(s string) (time.Duration, bool) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	if d, err := model.ParseDuration(s); err == nil {
		return time.Duration(d), true
	}
	if strings.HasSuffix(s, "d") {
		// Cap the magnitude before converting: a huge float day count
		// overflows time.Duration with implementation-defined results.
		days, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err == nil && !math.IsNaN(days) && !math.IsInf(days, 0) && math.Abs(days) <= 3650 {
			return time.Duration(days * 24 * float64(time.Hour)), true
		}
	}
	return 0, false
}

// adjustStep resolves the effective range-query step so the sample count
// never exceeds the point budget. Two Prometheus realities shape the math:
// range results include both endpoints (floor(window/step)+1 samples), so the
// budget divides by maxPoints-1; and the wire format truncates steps to whole
// seconds, so fractional steps would execute at a different resolution than
// the one echoed back to the model — everything rounds up to whole seconds.
func adjustStep(window time.Duration, stepStr string, maxPoints int) (time.Duration, error) {
	if maxPoints <= 0 {
		maxPoints = promDefaultMaxPoints
	}
	if maxPoints > promHardMaxPoints {
		log.Printf("[mcp] query_prometheus: max_points %d clamped to %d", maxPoints, promHardMaxPoints)
		maxPoints = promHardMaxPoints
	}
	if maxPoints < 2 {
		maxPoints = 2
	}

	floor := time.Duration(math.Ceil(window.Seconds()/float64(maxPoints-1))) * time.Second

	var step time.Duration
	if stepStr != "" {
		d, err := parsePromDuration(stepStr)
		if err != nil {
			return 0, fmt.Errorf("invalid step: %w", err)
		}
		step = d
	}
	if step == 0 {
		step = promMinStep
	}
	if step < floor {
		step = floor
	}
	return time.Duration(math.Ceil(step.Seconds())) * time.Second, nil
}

func connectProm(ctx context.Context, set connectionruntime.Set) (*prom.Client, error) {
	client, connectionErr := set.MetricsClient()
	if connectionErr != nil {
		return nil, connectionErr
	}
	if _, _, err := client.EnsureConnected(ctx); err != nil {
		if portforward.IsMemberClosed(ctx, err) {
			return nil, errMetricsConnectionClosed
		}
		return nil, promNotConnectedError(client, err)
	}
	p := client.PromForMCP()
	if client.Closed() {
		return nil, errMetricsConnectionClosed
	}
	if p == nil {
		return nil, errors.New("prometheus connection was reset — retry")
	}
	return p, nil
}

// promNotConnectedError turns a discovery/connection failure into an
// actionable message including current status.
func promNotConnectedError(client *prometheus.Client, err error) error {
	return errors.New(notConnectedMessage(client.GetStatus().Address, err))
}

// notConnectedMessage is the message body, split out from the client lookup so
// the redaction it performs is testable without a live Prometheus client.
func notConnectedMessage(address string, err error) string {
	detail := ""
	if address != "" {
		// The address names which backend was tried, so the host stays; the
		// credential a --prometheus-url can carry does not. The wrapped error
		// quotes request URLs of its own, which get the stronger treatment.
		detail = fmt.Sprintf(" (last address: %s)", prom.SafeAddress(address))
	}
	return fmt.Sprintf("prometheus is not connected%s: %s — radar auto-discovers Prometheus in the cluster; "+
		"set --prometheus-url (with --prometheus-header for auth) or check Settings → Prometheus in the radar UI",
		detail, prom.RedactURLs(err.Error()))
}

// resolveQueryTimeout clamps the model-requested timeout to [default, max].
func resolveQueryTimeout(secs int) time.Duration {
	if secs <= 0 {
		return promQueryTimeout
	}
	maxSecs := int(promMaxQueryTimeout / time.Second)
	if secs > maxSecs {
		log.Printf("[mcp] query_prometheus: timeout %ds clamped to %s", secs, promMaxQueryTimeout)
		secs = maxSecs
	}
	return time.Duration(secs) * time.Second
}

// promHTTPError formats a non-2xx Prometheus response as status + body, echoing
// the offending input (noun is "query"/"match"/...), WITHOUT the backend URL
// embedded in the raw *prom.HTTPError. Every caller funnels HTTP errors through
// here so the URL sanitization can't drift between tools. Returns nil when err
// is not an *prom.HTTPError, so callers fall through.
func promHTTPError(err error, noun, value string) error {
	var httpErr *prom.HTTPError
	if !errors.As(err, &httpErr) {
		return nil
	}
	body := aicontext.BeforeCut(strings.TrimSpace(string(httpErr.Body)), 1024)
	if len(body) > 1024 {
		body = strings.ToValidUTF8(body[:1024], "") + "…"
	}
	if value == "" {
		return fmt.Errorf("prometheus returned %d for %s: %s", httpErr.StatusCode, noun, body)
	}
	return fmt.Errorf("prometheus returned %d for %s %q: %s", httpErr.StatusCode, noun, value, body)
}

// promQueryError maps query failures to self-correctable messages. A timeout
// gets a tailored hint (there's no body/status to carry the info); HTTP errors
// go through promHTTPError (status + body, no URL leak).
func promQueryError(ctx context.Context, query string, timeout time.Duration, err error) error {
	if portforward.IsMemberClosed(ctx, err) {
		return errMetricsConnectionClosed
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("prometheus query timed out after %s — narrow the time window, add aggregation (sum/avg by), or wrap with topk(5, ...); raise timeout (max 180) only as a last resort: %s",
			timeout, query)
	}
	if msg, ok := prometheus.QueryRefusal(err); ok {
		var httpErr *prom.HTTPError
		if errors.As(err, &httpErr) {
			if hint := promQLHint(string(httpErr.Body)); hint != "" {
				return fmt.Errorf("%s — hint: %s", msg, hint)
			}
		}
		return errors.New(msg)
	}
	if e := promHTTPError(err, "query", query); e != nil {
		var httpErr *prom.HTTPError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == 400 || httpErr.StatusCode == 422) {
			if hint := promQLHint(string(httpErr.Body)); hint != "" {
				return fmt.Errorf("%s — hint: %s", e, hint)
			}
		}
		return e
	}
	return err
}

// promDiscoverError is the discovery twin of promQueryError — the timeout hint
// points at the match selector rather than the query.
func promDiscoverError(ctx context.Context, match string, err error) error {
	if portforward.IsMemberClosed(ctx, err) {
		return errMetricsConnectionClosed
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("prometheus discovery timed out after %s — add or tighten the match selector to reduce the series scanned", promQueryTimeout)
	}
	if msg, ok := prometheus.QueryRefusal(err); ok {
		return errors.New(msg)
	}
	if e := promHTTPError(err, "match", match); e != nil {
		return e
	}
	return err
}

var promRangeFunctionPattern = regexp.MustCompile(`expected type range vector in call to function \\?"([a-z_]+)\\?"`)

// Counter-rate functions are the only ones where the repair is "apply the
// function before aggregating"; a subquery over an aggregated counter hides
// per-series resets.
var promCounterRateFunctions = map[string]bool{"rate": true, "irate": true, "increase": true}

func promQLHint(body string) string {
	switch {
	case strings.Contains(body, "vector cannot contain metrics with the same labelset"):
		return "two or more result series ended up with identical labels; commonly a function such as rate() dropped the metric name across several metrics (query each metric separately), or label_replace/aggregation removed the label that kept series apart"
	case strings.Contains(body, "many-to-many matching not allowed"):
		side := "one side"
		if strings.Contains(body, "on the left hand-side") {
			side = "the left side"
		} else if strings.Contains(body, "on the right hand-side") {
			side = "the right side"
		}
		return side + " has several series per on()/ignoring() group; aggregate that side by the matching labels, or match on labels that are unique on that side"
	case strings.Contains(body, "expected type range vector in call to function"):
		if m := promRangeFunctionPattern.FindStringSubmatch(body); m != nil && promCounterRateFunctions[m[1]] {
			return m[1] + "() needs a range on a raw selector, e.g. " + m[1] + "(metric[5m]); apply it before aggregating: sum(" + m[1] + "(m[5m])), not " + m[1] + "(sum(m))"
		}
		return "this function needs a range vector: add a range to a raw selector, e.g. f(metric[5m]), or use a subquery for an expression, e.g. f((expr)[5m:1m])"
	case strings.Contains(body, "ranges only allowed for vector selectors"):
		return "a range applies only to a raw selector or a subquery; put it on the selector, e.g. sum(rate(m[5m])) for a counter, or write a subquery (expr)[5m:1m]"
	}
	return ""
}
