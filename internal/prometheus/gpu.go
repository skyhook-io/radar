package prometheus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// GPUTelemetryState is the explicit availability / scope outcome of a curated
// DCGM telemetry read. Missing or failed reads never collapse into 0%.
type GPUTelemetryState string

const (
	GPUTelemetryAvailable               GPUTelemetryState = "available"
	GPUTelemetryPrometheusUnavailable   GPUTelemetryState = "prometheus_unavailable"
	GPUTelemetryQueryFailed             GPUTelemetryState = "query_failed"
	GPUTelemetryScopeDeniedOrUnprovable GPUTelemetryState = "scope_denied_or_unprovable"
	GPUTelemetryExporterAbsent          GPUTelemetryState = "exporter_absent"
	GPUTelemetryNoSeriesForTarget       GPUTelemetryState = "no_series_for_target"
)

// GPUTelemetrySchema identifies which DCGM Exporter metric schema produced the
// readings. v4.9+/4.10+ uses OpenMetrics _RATIO / _BYTES suffixes; legacy
// 2.x–4.8 uses percent and MiB counters.
type GPUTelemetrySchema string

const (
	GPUSchemaV410   GPUTelemetrySchema = "v4.10"
	GPUSchemaLegacy GPUTelemetrySchema = "legacy"
	GPUSchemaMixed  GPUTelemetrySchema = "mixed"
	GPUSchemaNone   GPUTelemetrySchema = "none"
)

// GPUMetricFamily names the specific DCGM compute utilization metric family
// that produced a device's ComputePercent reading.
type GPUMetricFamily string

const (
	GPUMetricGREngineUtilRatio GPUMetricFamily = "gr_engine_util_ratio"
	GPUMetricGREngineActive    GPUMetricFamily = "gr_engine_active"
	GPUMetricDevGPUUtilRatio   GPUMetricFamily = "dev_gpu_util_ratio"
	GPUMetricDevGPUUtil        GPUMetricFamily = "dev_gpu_util"
)

// GPUAttributionProvenance records how strongly a GPU reading is attributed to
// a Kubernetes Pod. Weak matches are never promoted silently.
type GPUAttributionProvenance string

const (
	GPUProvenanceUIDVerified GPUAttributionProvenance = "uid_verified"
	GPUProvenanceNameMatched GPUAttributionProvenance = "name_matched"
	GPUProvenanceDeviceOnly  GPUAttributionProvenance = "device_only"
)

// GPUSharingMode classifies how a physical GPU is partitioned or shared.
type GPUSharingMode string

const (
	GPUSharingExclusive  GPUSharingMode = "exclusive"
	GPUSharingMIG        GPUSharingMode = "mig"
	GPUSharingTimeSliced GPUSharingMode = "time_sliced"
	GPUSharingHAMi       GPUSharingMode = "hami"
	GPUSharingUnknown    GPUSharingMode = "unknown"
)

// GPUReadingScope states whether a reading belongs to a Pod/slice or strictly
// to the shared physical device.
type GPUReadingScope string

const (
	GPUReadingScopePod    GPUReadingScope = "pod"
	GPUReadingScopeDevice GPUReadingScope = "device"
)

const (
	dcgmMetricGREngineUtilRatio = "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"
	dcgmMetricGREngineActive    = "DCGM_FI_PROF_GR_ENGINE_ACTIVE"
	dcgmMetricDevGPUUtilRatio   = "DCGM_FI_DEV_GPU_UTIL_RATIO"
	dcgmMetricDevGPUUtil        = "DCGM_FI_DEV_GPU_UTIL"
	dcgmMetricFBUsedBytes       = "DCGM_FI_DEV_FB_USED_BYTES"
	dcgmMetricFBFreeBytes       = "DCGM_FI_DEV_FB_FREE_BYTES"
	dcgmMetricFBUsedMiB         = "DCGM_FI_DEV_FB_USED"
	dcgmMetricFBFreeMiB         = "DCGM_FI_DEV_FB_FREE"

	dcgmPresenceTagLabel = "radar_dcgm_metric"
	gpuMaxFreshSampleAge = 5 * time.Minute
	gpuPodBatchSize      = 50
	mibToBytes           = 1024 * 1024
)

type dcgmMetricKind int

const (
	dcgmKindCompute dcgmMetricKind = iota
	dcgmKindFBUsed
	dcgmKindFBFree
)

type dcgmMetricSpec struct {
	name   string
	schema GPUTelemetrySchema
	kind   dcgmMetricKind
	family GPUMetricFamily
	scale  float64
}

// dcgmMetrics is ordered by strict preference within each kind:
// GR_ENGINE_UTIL_RATIO > GR_ENGINE_ACTIVE > DEV_GPU_UTIL_RATIO > DEV_GPU_UTIL,
// and v4.10 *_BYTES > legacy MiB for framebuffer memory.
var dcgmMetrics = []dcgmMetricSpec{
	{name: dcgmMetricGREngineUtilRatio, schema: GPUSchemaV410, kind: dcgmKindCompute, family: GPUMetricGREngineUtilRatio, scale: 100},
	{name: dcgmMetricGREngineActive, schema: GPUSchemaLegacy, kind: dcgmKindCompute, family: GPUMetricGREngineActive, scale: 100},
	{name: dcgmMetricDevGPUUtilRatio, schema: GPUSchemaV410, kind: dcgmKindCompute, family: GPUMetricDevGPUUtilRatio, scale: 100},
	{name: dcgmMetricDevGPUUtil, schema: GPUSchemaLegacy, kind: dcgmKindCompute, family: GPUMetricDevGPUUtil, scale: 1},
	{name: dcgmMetricFBUsedBytes, schema: GPUSchemaV410, kind: dcgmKindFBUsed, scale: 1},
	{name: dcgmMetricFBFreeBytes, schema: GPUSchemaV410, kind: dcgmKindFBFree, scale: 1},
	{name: dcgmMetricFBUsedMiB, schema: GPUSchemaLegacy, kind: dcgmKindFBUsed, scale: mibToBytes},
	{name: dcgmMetricFBFreeMiB, schema: GPUSchemaLegacy, kind: dcgmKindFBFree, scale: mibToBytes},
}

// GPUTarget names the scope of a GPU telemetry response.
type GPUTarget struct {
	Scope     string `json:"scope"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
}

// GPUPodRef identifies a Kubernetes Pod associated with a GPU reading.
type GPUPodRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// GPULabelDetection records which Kubernetes Pod/namespace labels were observed
// on the DCGM series (accounting for honor_labels: true vs false).
type GPULabelDetection struct {
	PodLabel       string `json:"podLabel,omitempty"`
	NamespaceLabel string `json:"namespaceLabel,omitempty"`
	HasPodUIDLabel bool   `json:"hasPodUidLabel"`
}

// GPUSamplePoint is one timestamped observation on a GPU device.
type GPUSamplePoint struct {
	Timestamp      int64                    `json:"timestamp"`
	ComputePercent *float64                 `json:"computePercent,omitempty"`
	FBUsedBytes    *int64                   `json:"fbUsedBytes,omitempty"`
	FBFreeBytes    *int64                   `json:"fbFreeBytes,omitempty"`
	Pod            string                   `json:"pod,omitempty"`
	Namespace      string                   `json:"namespace,omitempty"`
	PodUID         string                   `json:"podUid,omitempty"`
	Provenance     GPUAttributionProvenance `json:"provenance"`
}

// GPUDeviceTelemetry is the normalized telemetry, attribution provenance, and
// sharing honesty record for one physical GPU or MIG slice.
type GPUDeviceTelemetry struct {
	Node          string `json:"node"`
	GPU           string `json:"gpu,omitempty"`
	Device        string `json:"device,omitempty"`
	UUID          string `json:"uuid,omitempty"`
	ModelName     string `json:"modelName,omitempty"`
	MIGInstanceID string `json:"migInstanceId,omitempty"`
	MIGProfile    string `json:"migProfile,omitempty"`

	SharingMode     GPUSharingMode  `json:"sharingMode"`
	ReadingScope    GPUReadingScope `json:"readingScope"`
	DeviceScopeOnly bool            `json:"deviceScopeOnly,omitempty"`
	SharingNotice   string          `json:"sharingNotice,omitempty"`

	Provenance         GPUAttributionProvenance `json:"provenance"`
	Labels             GPULabelDetection        `json:"labels"`
	Pod                *GPUPodRef               `json:"pod,omitempty"`
	PodAccessWithheld  bool                     `json:"podAccessWithheld,omitempty"`
	PodUIDMismatch     bool                     `json:"podUidMismatch,omitempty"`
	CoResidentPods     []GPUPodRef              `json:"coResidentPods,omitempty"`
	CoResidentWithheld int                      `json:"coResidentWithheld,omitempty"`

	// Pointer fields keep fresh measured 0% / 0 bytes distinct from missing data.
	ComputePercent      *float64           `json:"computePercent,omitempty"`
	ComputeMetricFamily GPUMetricFamily    `json:"computeMetricFamily,omitempty"`
	ComputeMetricName   string             `json:"computeMetricName,omitempty"`
	ComputeSchema       GPUTelemetrySchema `json:"computeSchema,omitempty"`

	FBUsedBytes  *int64             `json:"fbUsedBytes,omitempty"`
	FBFreeBytes  *int64             `json:"fbFreeBytes,omitempty"`
	FBTotalBytes *int64             `json:"fbTotalBytes,omitempty"`
	FBSchema     GPUTelemetrySchema `json:"fbSchema,omitempty"`

	LastSampleTimestamp  int64            `json:"lastSampleTimestamp"`
	FirstSampleTimestamp int64            `json:"firstSampleTimestamp,omitempty"`
	SampleAgeSeconds     float64          `json:"sampleAgeSeconds"`
	Fresh                bool             `json:"fresh"`
	SampleCount          int              `json:"sampleCount"`
	MaxSampleGapSeconds  int64            `json:"maxSampleGapSeconds,omitempty"`
	DistinctPodUIDs      []string         `json:"distinctPodUids,omitempty"`
	Samples              []GPUSamplePoint `json:"samples,omitempty"`
}

// GPUTelemetryResponse is the curated response returned by GPU telemetry routes.
type GPUTelemetryResponse struct {
	Status       GPUTelemetryState  `json:"status"`
	Reason       string             `json:"reason,omitempty"`
	Error        string             `json:"error,omitempty"`
	Target       GPUTarget          `json:"target"`
	Schema       GPUTelemetrySchema `json:"schema"`
	ClusterScope *ClusterScope      `json:"clusterScope,omitempty"`

	EvaluatedAt int64  `json:"evaluatedAt"`
	Range       string `json:"range,omitempty"`
	Start       int64  `json:"start,omitempty"`
	End         int64  `json:"end,omitempty"`
	StepSeconds int64  `json:"stepSeconds,omitempty"`

	PhysicalDeviceCount int `json:"physicalDeviceCount"`
	LogicalDeviceCount  int `json:"logicalDeviceCount"`

	Pods      *int `json:"pods,omitempty"`
	PodsTotal int  `json:"podsTotal,omitempty"`

	Devices []GPUDeviceTelemetry `json:"devices"`
}

type gpuTelemetryOptions struct {
	rangeName  string
	useRange   bool
	start      time.Time
	end        time.Time
	step       time.Duration
	now        time.Time
	podScope   *PodScope
	canReadPod func(namespace string) bool
}

type gpuDeps struct {
	q          seriesQuerier
	resolve    ChartScopeResolver
	cache      *k8s.ResourceCache
	connectErr error
}

func productionGPUDeps(ctx context.Context, client *Client) gpuDeps {
	bound, err := client.bindStore(ctx)
	return gpuDeps{
		q:          bound,
		resolve:    BoundResolver(client, bound.conn, ResolverFor(client, client.cache)),
		cache:      client.cache,
		connectErr: err,
	}
}

func gpuViewScopeRequest(target GPUTarget, span time.Duration, cache *k8s.ResourceCache) ViewScopeRequest {
	anchors := NodeAnchors(cache)
	if target.Scope == "node" && liveNode(cache, target.Name) {
		anchors = BoundViewAnchors(append(anchors, target.Name))
	}
	metrics := make([]ViewMetric, 0, len(dcgmMetrics))
	for _, m := range dcgmMetrics {
		metrics = append(metrics, ViewMetric{
			Name:         m.name,
			AnchorLabel:  "Hostname",
			AnchorValues: anchors,
			Foreign:      NodeForeignCheck("Hostname"),
		})
	}
	return ViewScopeRequest{
		View:      "gpu_" + target.Scope,
		Metrics:   metrics,
		Span:      max(span, viewScopeMinSpan),
		Namespace: target.Namespace,
	}
}

// collectGPUTelemetry executes the curated DCGM pipeline:
// connectivity -> ResolveViewScope -> exporter presence -> target queries ->
// dual-schema normalization, provenance, sharing honesty, and RBAC pod redaction.
func collectGPUTelemetry(ctx context.Context, deps gpuDeps, target GPUTarget, opts gpuTelemetryOptions) (GPUTelemetryResponse, error) {
	now := opts.now
	if now.IsZero() {
		now = time.Now()
	}
	resp := GPUTelemetryResponse{
		Target:      target,
		Schema:      GPUSchemaNone,
		EvaluatedAt: now.Unix(),
		Devices:     []GPUDeviceTelemetry{},
	}
	if opts.useRange {
		resp.Range = opts.rangeName
		resp.Start = opts.start.Unix()
		resp.End = opts.end.Unix()
		resp.StepSeconds = int64(opts.step / time.Second)
	}
	if opts.podScope != nil {
		pods := len(opts.podScope.CurrentPods)
		resp.Pods = &pods
		resp.PodsTotal = opts.podScope.CurrentTotal
	}

	if deps.connectErr != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		if portforward.IsMemberClosed(ctx, deps.connectErr) || errors.Is(deps.connectErr, errDiscoverySuperseded) {
			return resp, deps.connectErr
		}
		resp.Status = GPUTelemetryPrometheusUnavailable
		resp.Reason = "No reachable Prometheus metrics backend: " + deps.connectErr.Error()
		return resp, nil
	}
	if deps.q == nil || deps.resolve == nil {
		resp.Status = GPUTelemetryPrometheusUnavailable
		resp.Reason = "Prometheus client is not connected."
		return resp, nil
	}

	span := viewScopeMinSpan
	if opts.useRange {
		span = opts.end.Sub(opts.start) + chartImplicitLookback
	}
	view, err := ResolveChartScope(ctx, deps.resolve, gpuViewScopeRequest(target, span, deps.cache))
	if err != nil {
		return resp, err
	}
	resp.ClusterScope = ClusterScopeOf(view)
	if view.Withheld {
		resp.Status = GPUTelemetryScopeDeniedOrUnprovable
		resp.Reason = view.Note
		if resp.Reason == "" {
			resp.Reason = "Cluster scope could not be proven for GPU telemetry."
		}
		return resp, nil
	}

	sq := strictQuerier{deps.q}
	presentMetrics, anyDCGM, err := detectPresentDCGMMetrics(ctx, sq, view, opts)
	if err != nil {
		if ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded) {
			return resp, err
		}
		resp.Status = GPUTelemetryQueryFailed
		resp.Reason = "DCGM presence probe failed: " + err.Error()
		return resp, nil
	}
	if !anyDCGM {
		resp.Status = GPUTelemetryExporterAbsent
		resp.Reason = "Prometheus is reachable and cluster scope is verified, but no DCGM_FI_* metrics were found."
		return resp, nil
	}
	if len(presentMetrics) == 0 {
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = "DCGM exporter is active in this cluster, but none of the curated GPU utilization or framebuffer metrics are exported."
		return resp, nil
	}

	var sharedWorkloadNodes []string
	var targetPodUIDs map[string]string
	if target.Scope == "workload" && opts.podScope != nil {
		targetPodUIDs = make(map[string]string, len(opts.podScope.Identities))
		for _, id := range opts.podScope.Identities {
			if id.UID != "" {
				targetPodUIDs[id.Name] = id.UID
			}
		}
		sharedWorkloadNodes = sharedGPUNodesForPods(deps.cache, target.Namespace, opts.podScope.CurrentPods)
		if len(opts.podScope.CurrentPods) == 0 {
			resp.Status = GPUTelemetryNoSeriesForTarget
			resp.Reason = "DCGM exporter is active in this cluster, but this workload currently controls no Pods."
			return resp, nil
		}
	}

	rawByMetric := make(map[string][]prom.Series, len(presentMetrics))
	for _, spec := range presentMetrics {
		series, qerr := queryTargetDCGMMetric(ctx, sq, spec.name, view.Filter(spec.name), target, opts, sharedWorkloadNodes)
		if qerr != nil {
			if ctx.Err() != nil || portforward.IsMemberClosed(ctx, qerr) || errors.Is(qerr, errDiscoverySuperseded) {
				return resp, qerr
			}
			resp.Status = GPUTelemetryQueryFailed
			resp.Reason = fmt.Sprintf("DCGM query for %s failed: %v", spec.name, qerr)
			return resp, nil
		}
		rawByMetric[spec.name] = series
	}

	devices, schema := normalizeDCGMSeries(rawByMetric, deps.cache, target, opts, targetPodUIDs, now)
	if len(devices) == 0 {
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = noSeriesReasonForTarget(target)
		return resp, nil
	}

	resp.Status = GPUTelemetryAvailable
	resp.Schema = schema
	resp.Devices = devices
	resp.LogicalDeviceCount = len(devices)
	resp.PhysicalDeviceCount = countDistinctPhysicalGPUs(devices)
	return resp, nil
}

func noSeriesReasonForTarget(target GPUTarget) string {
	switch target.Scope {
	case "node":
		return fmt.Sprintf("DCGM exporter is active in this cluster, but no recent GPU series matched node %q.", target.Name)
	case "workload":
		return fmt.Sprintf("DCGM exporter is active in this cluster, but no recent GPU series matched %s %s/%s.", target.Kind, target.Namespace, target.Name)
	default:
		return "DCGM exporter is active, but no recent GPU utilization or framebuffer series were returned."
	}
}

func detectPresentDCGMMetrics(ctx context.Context, q seriesQuerier, view ViewScope, opts gpuTelemetryOptions) (present []dcgmMetricSpec, anyDCGM bool, err error) {
	parts := make([]string, 0, len(dcgmMetrics))
	window := ""
	if opts.useRange {
		window = promSeconds(max(opts.end.Sub(opts.start), viewScopeMinSpan))
	}
	for _, spec := range dcgmMetrics {
		sel := vectorSelector(spec.name, view.Filter(spec.name))
		expr := "count(" + sel + ")"
		if window != "" {
			expr = "count(count_over_time(" + sel + "[" + window + "]))"
		}
		parts = append(parts, viewTagged(dcgmPresenceTagLabel, spec.name, expr))
	}
	res, err := q.Query(ctx, strings.Join(parts, " or "))
	if err != nil {
		return nil, false, err
	}
	found := make(map[string]bool, len(res.Series))
	for _, s := range res.Series {
		if name := s.Labels[dcgmPresenceTagLabel]; name != "" {
			found[name] = true
		}
	}
	for _, spec := range dcgmMetrics {
		if found[spec.name] {
			present = append(present, spec)
		}
	}
	if len(present) > 0 {
		return present, true, nil
	}

	// None of the 8 curated metrics exist; distinguish exporter_absent from an
	// exporter running with only non-utilization DCGM_FI_* metrics.
	scopeFilter := view.Filter(dcgmMetricDevGPUUtil)
	wildcardSel := withScope(`__name__=~"DCGM_FI_.*"`, scopeFilter)
	expr := "count({" + wildcardSel + "})"
	if window != "" {
		expr = "count(count_over_time({" + wildcardSel + "}[" + window + "]))"
	}
	wildRes, err := q.Query(ctx, expr)
	if err != nil {
		return nil, false, err
	}
	return nil, len(wildRes.Series) > 0, nil
}

func queryTargetDCGMMetric(ctx context.Context, q seriesQuerier, metric, scopeFilter string, target GPUTarget, opts gpuTelemetryOptions, sharedWorkloadNodes []string) ([]prom.Series, error) {
	queries := buildCuratedDCGMQueries(metric, scopeFilter, target, opts.podScope, sharedWorkloadNodes)
	var all []prom.Series
	for _, expr := range queries {
		var res *prom.QueryResult
		var err error
		if opts.useRange {
			res, err = q.QueryRange(ctx, expr, opts.start, opts.end, opts.step)
		} else {
			res, err = q.Query(ctx, expr)
		}
		if err != nil {
			return nil, err
		}
		if res != nil {
			all = append(all, res.Series...)
		}
	}
	return all, nil
}

func buildCuratedDCGMQueries(metric, scopeFilter string, target GPUTarget, podScope *PodScope, sharedWorkloadNodes []string) []string {
	switch target.Scope {
	case "cluster":
		return []string{vectorSelector(metric, scopeFilter)}
	case "node":
		return []string{buildNodeDCGMQuery(metric, target.Name, scopeFilter)}
	case "workload":
		if podScope == nil {
			return nil
		}
		var queries []string
		for start := 0; start < len(podScope.CurrentPods); start += gpuPodBatchSize {
			end := min(start+gpuPodBatchSize, len(podScope.CurrentPods))
			batch := podScope.CurrentPods[start:end]
			podMatcher := labelRegexMatcher("pod", batch)
			exportedPodMatcher := labelRegexMatcher("exported_pod", batch)
			nsQuoted := strconv.Quote(target.Namespace)
			exportedBranch := vectorSelector(metric, withScope("exported_namespace="+nsQuoted+","+exportedPodMatcher, scopeFilter))
			directBranch := vectorSelector(metric, withScope(`exported_pod="",namespace=`+nsQuoted+","+podMatcher, scopeFilter))
			queries = append(queries, "("+exportedBranch+" or "+directBranch+")")
		}
		for _, nodeName := range sharedWorkloadNodes {
			queries = append(queries, buildNodeDCGMQuery(metric, nodeName, scopeFilter))
		}
		return queries
	default:
		return nil
	}
}

func buildNodeDCGMQuery(metric, nodeName, scopeFilter string) string {
	quoted := strconv.Quote(nodeName)
	hostBranch := vectorSelector(metric, withScope("Hostname="+quoted, scopeFilter))
	nodeBranch := vectorSelector(metric, withScope("node="+quoted, scopeFilter))
	return "(" + hostBranch + " or " + nodeBranch + ")"
}

type rawDeviceObservation struct {
	node          string
	physicalKey   string
	gpu           string
	device        string
	uuid          string
	modelName     string
	migInstanceID string
	migProfile    string
	byMetric      map[string][]prom.Series
}

type sampleAttribution struct {
	namespace string
	pod       string
	podUID    string
	labels    GPULabelDetection
}

func normalizeDCGMSeries(
	rawByMetric map[string][]prom.Series,
	cache *k8s.ResourceCache,
	target GPUTarget,
	opts gpuTelemetryOptions,
	targetPodUIDs map[string]string,
	now time.Time,
) ([]GPUDeviceTelemetry, GPUTelemetrySchema) {
	hasExportedPodLabels := detectExportedPodLabels(rawByMetric)
	liveNodes := liveNodeSet(cache)

	devicesByKey := map[string]*rawDeviceObservation{}
	for _, spec := range dcgmMetrics {
		for _, s := range rawByMetric[spec.name] {
			if len(s.DataPoints) == 0 {
				continue
			}
			node := extractDCGMNode(s.Labels, liveNodes)
			if target.Scope == "node" && node == "" {
				node = target.Name
			}
			physKey := extractPhysicalGPUKey(s.Labels)
			migID := strings.TrimSpace(s.Labels["GPU_I_ID"])
			key := node + "\x00" + physKey + "\x00" + migID
			obs, ok := devicesByKey[key]
			if !ok {
				obs = &rawDeviceObservation{
					node:          node,
					physicalKey:   physKey,
					gpu:           s.Labels["gpu"],
					device:        s.Labels["device"],
					uuid:          s.Labels["UUID"],
					modelName:     s.Labels["modelName"],
					migInstanceID: migID,
					migProfile:    strings.TrimSpace(s.Labels["GPU_I_PROFILE"]),
					byMetric:      map[string][]prom.Series{},
				}
				devicesByKey[key] = obs
			} else {
				if obs.gpu == "" {
					obs.gpu = s.Labels["gpu"]
				}
				if obs.device == "" {
					obs.device = s.Labels["device"]
				}
				if obs.uuid == "" {
					obs.uuid = s.Labels["UUID"]
				}
				if obs.modelName == "" {
					obs.modelName = s.Labels["modelName"]
				}
				if obs.migProfile == "" {
					obs.migProfile = strings.TrimSpace(s.Labels["GPU_I_PROFILE"])
				}
			}
			obs.byMetric[spec.name] = append(obs.byMetric[spec.name], s)
		}
	}

	// Count observed physical GPUs per node to catch time-slicing / HAMi oversubscription
	// when K8s advertises more virtual nvidia.com/gpu units than physical cards.
	observedPhysicalPerNode := map[string]map[string]bool{}
	for _, obs := range devicesByKey {
		if observedPhysicalPerNode[obs.node] == nil {
			observedPhysicalPerNode[obs.node] = map[string]bool{}
		}
		observedPhysicalPerNode[obs.node][obs.physicalKey] = true
	}

	keys := make([]string, 0, len(devicesByKey))
	for k := range devicesByKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	evalUnix := now.Unix()
	if opts.useRange && !opts.end.IsZero() {
		evalUnix = opts.end.Unix()
	}

	var out []GPUDeviceTelemetry
	schemasUsed := map[GPUTelemetrySchema]bool{}
	for _, k := range keys {
		obs := devicesByKey[k]
		dev, keep := buildGPUDeviceTelemetry(obs, len(observedPhysicalPerNode[obs.node]), hasExportedPodLabels, cache, target, opts, targetPodUIDs, evalUnix)
		if !keep {
			continue
		}
		if dev.ComputeSchema != "" && dev.ComputeSchema != GPUSchemaNone {
			schemasUsed[dev.ComputeSchema] = true
		}
		if dev.FBSchema != "" && dev.FBSchema != GPUSchemaNone {
			schemasUsed[dev.FBSchema] = true
		}
		out = append(out, dev)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Node != out[j].Node {
			return out[i].Node < out[j].Node
		}
		if out[i].GPU != out[j].GPU {
			return compareNumericString(out[i].GPU, out[j].GPU) < 0
		}
		if out[i].MIGInstanceID != out[j].MIGInstanceID {
			return compareNumericString(out[i].MIGInstanceID, out[j].MIGInstanceID) < 0
		}
		return out[i].UUID < out[j].UUID
	})

	return out, resolveAggregateSchema(schemasUsed)
}

func buildGPUDeviceTelemetry(
	obs *rawDeviceObservation,
	observedPhysicalOnNode int,
	hasExportedPodLabels bool,
	cache *k8s.ResourceCache,
	target GPUTarget,
	opts gpuTelemetryOptions,
	targetPodUIDs map[string]string,
	evalUnix int64,
) (GPUDeviceTelemetry, bool) {
	computeSpec, computePts, computeMultiPodSameTS := selectWinningCompute(obs, hasExportedPodLabels, cache)
	fbSchema, fbUsedPts, fbFreePts := selectWinningFB(obs, hasExportedPodLabels, cache)

	if len(computePts) == 0 && len(fbUsedPts) == 0 && len(fbFreePts) == 0 {
		return GPUDeviceTelemetry{}, false
	}

	sharingMode, sharingNotice := detectDeviceSharingMode(obs, observedPhysicalOnNode, computeMultiPodSameTS, cache)
	sharedPhysical := sharingMode == GPUSharingTimeSliced || sharingMode == GPUSharingHAMi

	dev := GPUDeviceTelemetry{
		Node:            obs.node,
		GPU:             obs.gpu,
		Device:          obs.device,
		UUID:            obs.uuid,
		ModelName:       obs.modelName,
		MIGInstanceID:   obs.migInstanceID,
		MIGProfile:      obs.migProfile,
		SharingMode:     sharingMode,
		DeviceScopeOnly: sharedPhysical,
		SharingNotice:   sharingNotice,
		Provenance:      GPUProvenanceDeviceOnly,
		ReadingScope:    GPUReadingScopeDevice,
	}

	// Merge timeline across winning compute + FB metrics without double-summing.
	tsSet := map[int64]bool{}
	for ts := range computePts {
		tsSet[ts] = true
	}
	for ts := range fbUsedPts {
		tsSet[ts] = true
	}
	for ts := range fbFreePts {
		tsSet[ts] = true
	}
	timestamps := make([]int64, 0, len(tsSet))
	for ts := range tsSet {
		timestamps = append(timestamps, ts)
	}
	slices.Sort(timestamps)

	var latestAttr sampleAttribution
	var hasLatestAttr bool
	distinctUIDSet := map[string]bool{}
	samples := make([]GPUSamplePoint, 0, len(timestamps))

	for _, ts := range timestamps {
		sp := GPUSamplePoint{
			Timestamp:  ts,
			Provenance: GPUProvenanceDeviceOnly,
		}
		var attr sampleAttribution
		var hasAttr bool
		if cp, ok := computePts[ts]; ok {
			v := cp.value
			sp.ComputePercent = &v
			attr, hasAttr = cp.attr, true
		}
		if up, ok := fbUsedPts[ts]; ok {
			v := up.value
			sp.FBUsedBytes = &v
			if !hasAttr {
				attr, hasAttr = up.attr, true
			}
		}
		if fp, ok := fbFreePts[ts]; ok {
			v := fp.value
			sp.FBFreeBytes = &v
			if !hasAttr {
				attr, hasAttr = fp.attr, true
			}
		}

		if hasAttr {
			latestAttr = attr
			hasLatestAttr = true
			if !sharedPhysical {
				prov, mismatch := classifyAttribution(attr, obs.node, cache)
				sp.Provenance = prov
				if prov != GPUProvenanceDeviceOnly && !mismatch {
					sp.Namespace = attr.namespace
					sp.Pod = attr.pod
					sp.PodUID = attr.podUID
				}
				if attr.podUID != "" {
					distinctUIDSet[attr.podUID] = true
				}
			}
		}
		samples = append(samples, sp)
	}

	if computeSpec != nil && len(computePts) > 0 {
		latestTS := maxMapKey(computePts)
		v := computePts[latestTS].value
		dev.ComputePercent = &v
		dev.ComputeMetricFamily = computeSpec.family
		dev.ComputeMetricName = computeSpec.name
		dev.ComputeSchema = computeSpec.schema
	}
	if len(fbUsedPts) > 0 {
		latestTS := maxMapKey(fbUsedPts)
		v := fbUsedPts[latestTS].value
		dev.FBUsedBytes = &v
		dev.FBSchema = fbSchema
	}
	if len(fbFreePts) > 0 {
		latestTS := maxMapKey(fbFreePts)
		v := fbFreePts[latestTS].value
		dev.FBFreeBytes = &v
		dev.FBSchema = fbSchema
	}
	if dev.FBUsedBytes != nil && dev.FBFreeBytes != nil {
		total := *dev.FBUsedBytes + *dev.FBFreeBytes
		dev.FBTotalBytes = &total
	}

	// Attribution & sharing honesty on latest device summary.
	if hasLatestAttr {
		dev.Labels = latestAttr.labels
	}
	if sharedPhysical {
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		dev.CoResidentPods, dev.CoResidentWithheld = collectCoResidentPods(cache, obs.node, opts.canReadPod)
	} else if hasLatestAttr {
		prov, mismatch := classifyAttribution(latestAttr, obs.node, cache)
		dev.Provenance = prov
		dev.PodUIDMismatch = mismatch
		if prov != GPUProvenanceDeviceOnly && !mismatch {
			dev.Pod = &GPUPodRef{
				Namespace: latestAttr.namespace,
				Name:      latestAttr.pod,
				UID:       latestAttr.podUID,
			}
			dev.ReadingScope = GPUReadingScopePod
		}
	}

	// Workload target guard: exclude non-shared series whose pod_uid belongs to a
	// different (recreated) Pod incarnation or another namespace/pod.
	if target.Scope == "workload" && !sharedPhysical {
		if dev.PodUIDMismatch {
			return GPUDeviceTelemetry{}, false
		}
		if dev.Pod == nil || dev.Pod.Namespace != target.Namespace {
			return GPUDeviceTelemetry{}, false
		}
		if expectedUID := targetPodUIDs[dev.Pod.Name]; expectedUID != "" && dev.Pod.UID != "" && dev.Pod.UID != expectedUID {
			return GPUDeviceTelemetry{}, false
		}
	}

	// Sample metadata & freshness.
	dev.FirstSampleTimestamp = timestamps[0]
	dev.LastSampleTimestamp = timestamps[len(timestamps)-1]
	age := float64(evalUnix - dev.LastSampleTimestamp)
	if age < 0 {
		age = 0
	}
	dev.SampleAgeSeconds = age
	dev.Fresh = age <= gpuMaxFreshSampleAge.Seconds()
	dev.SampleCount = len(timestamps)
	dev.MaxSampleGapSeconds = computeMaxSampleGap(timestamps, opts)
	if len(distinctUIDSet) > 0 && !sharedPhysical {
		uids := make([]string, 0, len(distinctUIDSet))
		for u := range distinctUIDSet {
			uids = append(uids, u)
		}
		sort.Strings(uids)
		dev.DistinctPodUIDs = uids
	}
	if opts.useRange {
		dev.Samples = samples
	}

	// Enforce per-caller Pod namespace RBAC on Node & Cluster views so a user
	// with Node access cannot read Pod names from unauthorized namespaces.
	if (target.Scope == "node" || target.Scope == "cluster") && opts.canReadPod != nil {
		redactUnauthorizedPodAttribution(&dev, opts.canReadPod)
	}

	return dev, true
}

type normalizedFloatPoint struct {
	value float64
	attr  sampleAttribution
}

type normalizedIntPoint struct {
	value int64
	attr  sampleAttribution
}

func selectWinningCompute(obs *rawDeviceObservation, hasExportedPodLabels bool, cache *k8s.ResourceCache) (*dcgmMetricSpec, map[int64]normalizedFloatPoint, bool) {
	for i := range dcgmMetrics {
		spec := &dcgmMetrics[i]
		if spec.kind != dcgmKindCompute {
			continue
		}
		series := obs.byMetric[spec.name]
		if len(series) == 0 {
			continue
		}
		pts, multiPod := normalizeComputeSeries(series, spec.scale, hasExportedPodLabels, cache)
		if len(pts) > 0 {
			return spec, pts, multiPod
		}
	}
	return nil, nil, false
}

func selectWinningFB(obs *rawDeviceObservation, hasExportedPodLabels bool, cache *k8s.ResourceCache) (GPUTelemetrySchema, map[int64]normalizedIntPoint, map[int64]normalizedIntPoint) {
	v4Used := normalizeFBSeries(obs.byMetric[dcgmMetricFBUsedBytes], 1, hasExportedPodLabels, cache)
	v4Free := normalizeFBSeries(obs.byMetric[dcgmMetricFBFreeBytes], 1, hasExportedPodLabels, cache)
	if len(v4Used) > 0 || len(v4Free) > 0 {
		return GPUSchemaV410, v4Used, v4Free
	}
	legUsed := normalizeFBSeries(obs.byMetric[dcgmMetricFBUsedMiB], mibToBytes, hasExportedPodLabels, cache)
	legFree := normalizeFBSeries(obs.byMetric[dcgmMetricFBFreeMiB], mibToBytes, hasExportedPodLabels, cache)
	if len(legUsed) > 0 || len(legFree) > 0 {
		return GPUSchemaLegacy, legUsed, legFree
	}
	return GPUSchemaNone, nil, nil
}

func normalizeComputeSeries(series []prom.Series, scale float64, hasExportedPodLabels bool, cache *k8s.ResourceCache) (map[int64]normalizedFloatPoint, bool) {
	type candidate struct {
		pt   normalizedFloatPoint
		rank string
	}
	byTS := map[int64]candidate{}
	podsAtTS := map[int64]map[string]bool{}
	multiPodSameTS := false

	for _, s := range series {
		attr := extractAttribution(s.Labels, hasExportedPodLabels, cache)
		rank := seriesTieBreakRank(s.Labels, attr)
		for _, dp := range s.DataPoints {
			norm, ok := normalizeComputeValue(dp.Value, scale)
			if !ok {
				continue
			}
			if attr.pod != "" {
				if podsAtTS[dp.Timestamp] == nil {
					podsAtTS[dp.Timestamp] = map[string]bool{}
				}
				podsAtTS[dp.Timestamp][attr.namespace+"/"+attr.pod] = true
				if len(podsAtTS[dp.Timestamp]) > 1 {
					multiPodSameTS = true
				}
			}
			prev, exists := byTS[dp.Timestamp]
			if !exists || rank < prev.rank {
				byTS[dp.Timestamp] = candidate{
					pt:   normalizedFloatPoint{value: norm, attr: attr},
					rank: rank,
				}
			}
		}
	}

	out := make(map[int64]normalizedFloatPoint, len(byTS))
	for ts, c := range byTS {
		out[ts] = c.pt
	}
	return out, multiPodSameTS
}

func normalizeFBSeries(series []prom.Series, scale float64, hasExportedPodLabels bool, cache *k8s.ResourceCache) map[int64]normalizedIntPoint {
	type candidate struct {
		pt   normalizedIntPoint
		rank string
	}
	byTS := map[int64]candidate{}
	for _, s := range series {
		attr := extractAttribution(s.Labels, hasExportedPodLabels, cache)
		rank := seriesTieBreakRank(s.Labels, attr)
		for _, dp := range s.DataPoints {
			bytesVal, ok := normalizeFBValue(dp.Value, scale)
			if !ok {
				continue
			}
			prev, exists := byTS[dp.Timestamp]
			if !exists || rank < prev.rank {
				byTS[dp.Timestamp] = candidate{
					pt:   normalizedIntPoint{value: bytesVal, attr: attr},
					rank: rank,
				}
			}
		}
	}
	out := make(map[int64]normalizedIntPoint, len(byTS))
	for ts, c := range byTS {
		out[ts] = c.pt
	}
	return out
}

func normalizeComputeValue(raw, scale float64) (float64, bool) {
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return 0, false
	}
	pct := raw * scale
	if pct > 100 && pct <= 100.1 {
		pct = 100
	}
	if pct > 100.1 {
		return 0, false
	}
	return math.Round(pct*1e4) / 1e4, true
}

func normalizeFBValue(raw, scale float64) (int64, bool) {
	if math.IsNaN(raw) || math.IsInf(raw, 0) || raw < 0 {
		return 0, false
	}
	scaled := raw * scale
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled >= math.Exp2(63) {
		return 0, false
	}
	return int64(math.Round(scaled)), true
}

func detectExportedPodLabels(rawByMetric map[string][]prom.Series) bool {
	for _, list := range rawByMetric {
		for _, s := range list {
			if strings.TrimSpace(s.Labels["exported_pod"]) != "" || strings.TrimSpace(s.Labels["exported_namespace"]) != "" {
				return true
			}
		}
	}
	return false
}

func extractAttribution(lbls map[string]string, hasExportedPodLabels bool, cache *k8s.ResourceCache) sampleAttribution {
	podUID := strings.TrimSpace(lbls["pod_uid"])
	exportedPod := strings.TrimSpace(lbls["exported_pod"])
	exportedNS := strings.TrimSpace(lbls["exported_namespace"])

	if exportedPod != "" || exportedNS != "" {
		attr := sampleAttribution{
			namespace: exportedNS,
			pod:       exportedPod,
			podUID:    podUID,
			labels: GPULabelDetection{
				HasPodUIDLabel: podUID != "",
			},
		}
		if exportedPod != "" {
			attr.labels.PodLabel = "exported_pod"
		}
		if exportedNS != "" {
			attr.labels.NamespaceLabel = "exported_namespace"
		}
		return attr
	}

	// When honor_labels: false is in effect elsewhere in this scrape, an empty
	// exported_pod means the GPU is unassigned — the target pod label belongs
	// to dcgm-exporter itself, never to a workload Pod.
	if hasExportedPodLabels {
		return sampleAttribution{
			labels: GPULabelDetection{HasPodUIDLabel: podUID != ""},
		}
	}

	pod := strings.TrimSpace(lbls["pod"])
	ns := strings.TrimSpace(lbls["namespace"])
	if pod != "" && isDCGMExporterSelfPod(lbls, ns, pod, cache) {
		return sampleAttribution{
			labels: GPULabelDetection{HasPodUIDLabel: podUID != ""},
		}
	}

	attr := sampleAttribution{
		namespace: ns,
		pod:       pod,
		podUID:    podUID,
		labels: GPULabelDetection{
			HasPodUIDLabel: podUID != "",
		},
	}
	if pod != "" {
		attr.labels.PodLabel = "pod"
	}
	if ns != "" {
		attr.labels.NamespaceLabel = "namespace"
	}
	return attr
}

// isDCGMExporterSelfPod prevents idle GPUs scraped with honor_labels: false
// from being attributed to the dcgm-exporter DaemonSet Pod itself.
func isDCGMExporterSelfPod(lbls map[string]string, namespace, pod string, cache *k8s.ResourceCache) bool {
	if strings.Contains(strings.ToLower(lbls["container"]), "dcgm-exporter") {
		return true
	}
	if !strings.Contains(strings.ToLower(pod), "dcgm-exporter") {
		return false
	}
	if cache != nil && cache.Pods() != nil && namespace != "" {
		if p, err := cache.Pods().Pods(namespace).Get(pod); err == nil && podRequestsAnyGPU(p) {
			return false
		}
	}
	return true
}

func classifyAttribution(attr sampleAttribution, deviceNode string, cache *k8s.ResourceCache) (provenance GPUAttributionProvenance, uidMismatch bool) {
	if attr.pod == "" || attr.namespace == "" {
		return GPUProvenanceDeviceOnly, false
	}
	if attr.podUID == "" {
		return GPUProvenanceNameMatched, false
	}
	if cache == nil || cache.Pods() == nil {
		// Without a live K8s Pod to verify pod_uid against, never promote to uid_verified.
		return GPUProvenanceNameMatched, false
	}
	livePod, err := cache.Pods().Pods(attr.namespace).Get(attr.pod)
	if err != nil || livePod == nil {
		return GPUProvenanceNameMatched, false
	}
	if string(livePod.UID) != attr.podUID {
		return GPUProvenanceDeviceOnly, true
	}
	if deviceNode != "" && livePod.Spec.NodeName != "" && livePod.Spec.NodeName != deviceNode {
		return GPUProvenanceDeviceOnly, true
	}
	return GPUProvenanceUIDVerified, false
}

func detectDeviceSharingMode(obs *rawDeviceObservation, observedPhysicalOnNode int, multiPodSameTS bool, cache *k8s.ResourceCache) (GPUSharingMode, string) {
	// Strongest direct DCGM signal: MIG instance labels.
	if obs.migInstanceID != "" || obs.migProfile != "" {
		return GPUSharingMIG, ""
	}
	if cache == nil || cache.Nodes() == nil || obs.node == "" {
		if multiPodSameTS {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
		}
		return GPUSharingUnknown, "Node metadata unavailable; GPU sharing mode could not be verified."
	}
	node, err := cache.Nodes().Get(obs.node)
	if err != nil || node == nil {
		if multiPodSameTS {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
		}
		return GPUSharingUnknown, "Node not found in cluster cache; GPU sharing mode could not be verified."
	}

	mode, notice := classifyNodeGPUSharing(node, observedPhysicalOnNode, multiPodSameTS, cache)
	return mode, notice
}

func classifyNodeGPUSharing(node *corev1.Node, observedPhysicalOnNode int, multiPodSameTS bool, cache *k8s.ResourceCache) (GPUSharingMode, string) {
	if nodeHasHAMi(node, cache) {
		return GPUSharingHAMi, sharedDeviceNotice(GPUSharingHAMi)
	}
	if nodeIsAllMIG(node) {
		return GPUSharingMIG, ""
	}

	// NVIDIA GPU Operator time-slicing signals.
	strategy := strings.ToLower(strings.TrimSpace(node.Labels["nvidia.com/gpu.sharing-strategy"]))
	switch strategy {
	case "time-slicing":
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
	case "", "none":
		// Continue checking other signals.
	default:
		return GPUSharingUnknown, fmt.Sprintf("Unrecognized GPU sharing strategy %q; treating sharing mode as unknown.", strategy)
	}

	if strings.HasSuffix(strings.ToUpper(node.Labels["nvidia.com/gpu.product"]), "-SHARED") {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
	}

	if rawReplicas := strings.TrimSpace(node.Labels["nvidia.com/gpu.replicas"]); rawReplicas != "" {
		replicas, err := strconv.Atoi(rawReplicas)
		if err != nil || replicas < 1 {
			return GPUSharingUnknown, fmt.Sprintf("Invalid nvidia.com/gpu.replicas label %q; treating sharing mode as unknown.", rawReplicas)
		}
		if replicas > 1 {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
		}
	}

	physicalCount := physicalGPUCountForNode(node, observedPhysicalOnNode)
	virtualCap := nodeResourceInt64(node.Status.Capacity, "nvidia.com/gpu")
	if physicalCount > 0 && virtualCap > int64(physicalCount) {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
	}

	if multiPodSameTS {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
	}

	// Check live Pods on this node for oversubscription against physical card count.
	if cache != nil && cache.Pods() != nil {
		gpuPods, err := runningGPUPodsOnNode(cache, node.Name)
		if err != nil {
			return GPUSharingUnknown, "Pod inventory unavailable; GPU sharing mode could not be verified."
		}
		if physicalCount > 0 && len(gpuPods) > physicalCount {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced)
		}
	}

	return GPUSharingExclusive, ""
}

func sharedDeviceNotice(mode GPUSharingMode) string {
	switch mode {
	case GPUSharingHAMi:
		return "HAMi virtual GPU sharing active on this node. Readings are physical-device scoped and are never divided across co-resident Pods or summed as physical cards."
	case GPUSharingTimeSliced:
		return "Time-slicing is active on this node. Readings are physical-device scoped and are never divided across co-resident Pods or summed as physical cards."
	default:
		return ""
	}
}

func nodeHasHAMi(node *corev1.Node, cache *k8s.ResourceCache) bool {
	for _, resName := range []corev1.ResourceName{"nvidia.com/gpumem", "nvidia.com/gpucores", "nvidia.com/gpumem-percentage", "nvidia.com/vgpu"} {
		if nodeResourceInt64(node.Status.Capacity, resName) > 0 || nodeResourceInt64(node.Status.Allocatable, resName) > 0 {
			return true
		}
	}
	for k := range node.Annotations {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	for k := range node.Labels {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	if cache != nil && cache.Pods() != nil {
		if pods, err := runningGPUPodsOnNode(cache, node.Name); err == nil {
			for _, p := range pods {
				if podHasHAMi(p) {
					return true
				}
			}
		}
	}
	return false
}

func podHasHAMi(pod *corev1.Pod) bool {
	for k := range pod.Annotations {
		if strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	for _, c := range pod.Spec.Containers {
		for _, resName := range []corev1.ResourceName{"nvidia.com/gpumem", "nvidia.com/gpucores", "nvidia.com/gpumem-percentage", "nvidia.com/vgpu"} {
			if q := c.Resources.Requests[resName]; !q.IsZero() {
				return true
			}
			if q := c.Resources.Limits[resName]; !q.IsZero() {
				return true
			}
		}
	}
	return false
}

func nodeIsAllMIG(node *corev1.Node) bool {
	hasMIGResource := false
	for k, q := range node.Status.Capacity {
		if strings.HasPrefix(string(k), "nvidia.com/mig-") && !q.IsZero() {
			hasMIGResource = true
			break
		}
	}
	if hasMIGResource && nodeResourceInt64(node.Status.Capacity, "nvidia.com/gpu") == 0 {
		return true
	}
	strategy := strings.ToLower(strings.TrimSpace(node.Labels["nvidia.com/mig.strategy"]))
	product := strings.ToUpper(node.Labels["nvidia.com/gpu.product"])
	if strategy == "single" && strings.Contains(product, "-MIG-") {
		return true
	}
	return false
}

func physicalGPUCountForNode(node *corev1.Node, observedPhysicalOnNode int) int {
	if raw := strings.TrimSpace(node.Labels["nvidia.com/gpu.count"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return observedPhysicalOnNode
}

func nodeResourceInt64(list corev1.ResourceList, name corev1.ResourceName) int64 {
	if q, ok := list[name]; ok {
		return q.Value()
	}
	return 0
}

func podRequestsAnyGPU(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	check := func(list corev1.ResourceList) bool {
		for k, q := range list {
			if q.IsZero() {
				continue
			}
			name := string(k)
			if name == "nvidia.com/gpu" || strings.HasPrefix(name, "nvidia.com/mig-") ||
				name == "nvidia.com/gpumem" || name == "nvidia.com/gpucores" || name == "nvidia.com/vgpu" {
				return true
			}
		}
		return false
	}
	for _, c := range pod.Spec.Containers {
		if check(c.Resources.Requests) || check(c.Resources.Limits) {
			return true
		}
	}
	for _, c := range pod.Spec.InitContainers {
		if check(c.Resources.Requests) || check(c.Resources.Limits) {
			return true
		}
	}
	return false
}

func runningGPUPodsOnNode(cache *k8s.ResourceCache, nodeName string) ([]*corev1.Pod, error) {
	if cache == nil || cache.Pods() == nil {
		return nil, errors.New("pod lister unavailable")
	}
	allPods, err := cache.Pods().List(labels.Everything())
	if err != nil {
		return nil, err
	}
	var out []*corev1.Pod
	for _, p := range allPods {
		if p.Spec.NodeName != nodeName {
			continue
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if podRequestsAnyGPU(p) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func sharedGPUNodesForPods(cache *k8s.ResourceCache, namespace string, podNames []string) []string {
	if cache == nil || cache.Pods() == nil || cache.Nodes() == nil {
		return nil
	}
	nodeSet := map[string]bool{}
	for _, name := range podNames {
		p, err := cache.Pods().Pods(namespace).Get(name)
		if err != nil || p == nil || p.Spec.NodeName == "" || !podRequestsAnyGPU(p) {
			continue
		}
		node, err := cache.Nodes().Get(p.Spec.NodeName)
		if err != nil || node == nil {
			continue
		}
		mode, _ := classifyNodeGPUSharing(node, 0, false, cache)
		if mode == GPUSharingTimeSliced || mode == GPUSharingHAMi {
			nodeSet[node.Name] = true
		}
	}
	nodes := make([]string, 0, len(nodeSet))
	for n := range nodeSet {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	return nodes
}

func collectCoResidentPods(cache *k8s.ResourceCache, nodeName string, canReadPod func(string) bool) (visible []GPUPodRef, withheld int) {
	pods, err := runningGPUPodsOnNode(cache, nodeName)
	if err != nil {
		return nil, 0
	}
	for _, p := range pods {
		if canReadPod != nil && !canReadPod(p.Namespace) {
			withheld++
			continue
		}
		visible = append(visible, GPUPodRef{
			Namespace: p.Namespace,
			Name:      p.Name,
			UID:       string(p.UID),
		})
	}
	return visible, withheld
}

func redactUnauthorizedPodAttribution(dev *GPUDeviceTelemetry, canReadPod func(string) bool) {
	if dev.Pod != nil && !canReadPod(dev.Pod.Namespace) {
		dev.Pod = nil
		dev.PodAccessWithheld = true
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		dev.DistinctPodUIDs = nil
	}
	if len(dev.Samples) > 0 {
		for i := range dev.Samples {
			ns := dev.Samples[i].Namespace
			if ns != "" && !canReadPod(ns) {
				dev.Samples[i].Namespace = ""
				dev.Samples[i].Pod = ""
				dev.Samples[i].PodUID = ""
				dev.Samples[i].Provenance = GPUProvenanceDeviceOnly
				dev.PodAccessWithheld = true
				dev.DistinctPodUIDs = nil
			}
		}
	}
}

func liveNodeSet(cache *k8s.ResourceCache) map[string]bool {
	if cache == nil || cache.Nodes() == nil {
		return nil
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return nil
	}
	out := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		out[n.Name] = true
	}
	return out
}

func extractDCGMNode(lbls map[string]string, liveNodes map[string]bool) string {
	candidates := []string{
		strings.TrimSpace(lbls["Hostname"]),
		strings.TrimSpace(lbls["node"]),
		strings.TrimSpace(lbls["kubernetes_node"]),
	}
	if len(liveNodes) > 0 {
		for _, c := range candidates {
			if c != "" && liveNodes[c] {
				return c
			}
		}
	}
	for _, c := range candidates {
		if c != "" {
			return c
		}
	}
	if inst := strings.TrimSpace(lbls["instance"]); inst != "" {
		if host, _, ok := strings.Cut(inst, ":"); ok && host != "" {
			return host
		}
		return inst
	}
	return ""
}

func extractPhysicalGPUKey(lbls map[string]string) string {
	if uuid := strings.TrimSpace(lbls["UUID"]); uuid != "" {
		return "uuid:" + uuid
	}
	if gpu := strings.TrimSpace(lbls["gpu"]); gpu != "" {
		return "gpu:" + gpu
	}
	if dev := strings.TrimSpace(lbls["device"]); dev != "" {
		return "device:" + dev
	}
	return "unknown"
}

func seriesTieBreakRank(lbls map[string]string, attr sampleAttribution) string {
	// Prefer series carrying pod_uid, then pod attribution, then deterministic label order.
	prefix := "2"
	if attr.podUID != "" {
		prefix = "0"
	} else if attr.pod != "" {
		prefix = "1"
	}
	keys := make([]string, 0, len(lbls))
	for k := range lbls {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(prefix)
	for _, k := range keys {
		b.WriteByte(0)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(lbls[k])
	}
	return b.String()
}

func computeMaxSampleGap(timestamps []int64, opts gpuTelemetryOptions) int64 {
	if len(timestamps) < 2 {
		return 0
	}
	var maxGap int64
	for i := 1; i < len(timestamps); i++ {
		if gap := timestamps[i] - timestamps[i-1]; gap > maxGap {
			maxGap = gap
		}
	}
	if opts.useRange && !opts.end.IsZero() {
		if tail := opts.end.Unix() - timestamps[len(timestamps)-1]; tail > maxGap {
			maxGap = tail
		}
	}
	return maxGap
}

func countDistinctPhysicalGPUs(devices []GPUDeviceTelemetry) int {
	seen := map[string]bool{}
	for _, d := range devices {
		phys := d.UUID
		if phys == "" {
			phys = "gpu:" + d.GPU
			if d.GPU == "" {
				phys = "device:" + d.Device
			}
		}
		seen[d.Node+"\x00"+phys] = true
	}
	return len(seen)
}

func resolveAggregateSchema(used map[GPUTelemetrySchema]bool) GPUTelemetrySchema {
	hasV4 := used[GPUSchemaV410]
	hasLegacy := used[GPUSchemaLegacy]
	switch {
	case hasV4 && hasLegacy:
		return GPUSchemaMixed
	case hasV4:
		return GPUSchemaV410
	case hasLegacy:
		return GPUSchemaLegacy
	default:
		return GPUSchemaNone
	}
}

func maxMapKey[V any](m map[int64]V) int64 {
	var best int64
	first := true
	for k := range m {
		if first || k > best {
			best = k
			first = false
		}
	}
	return best
}

func compareNumericString(a, b string) int {
	ai, aerr := strconv.Atoi(a)
	bi, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		return ai - bi
	}
	return strings.Compare(a, b)
}
