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

	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/prom"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// GPUTelemetryState is the explicit availability / scope outcome of a curated
// DCGM telemetry read. Missing or failed reads never collapse into 0%.
type GPUTelemetryState string

const (
	// GPUTelemetryAvailable means at least one usable curated measurement
	// (compute and/or framebuffer) was returned for the target.
	GPUTelemetryAvailable GPUTelemetryState = "available"
	// GPUTelemetryPrometheusUnavailable means no Prometheus backend is
	// configured or reachable (returned with HTTP 200).
	GPUTelemetryPrometheusUnavailable GPUTelemetryState = "prometheus_unavailable"
	// GPUTelemetryQueryFailed means a Prometheus query failed, timed out,
	// returned a partial/warning response, or workload cache resolution failed.
	GPUTelemetryQueryFailed GPUTelemetryState = "query_failed"
	// GPUTelemetryAccessDenied means the caller lacks RBAC permission or the
	// cluster cache is namespace-pinned away from the target (HTTP 403, error populated).
	GPUTelemetryAccessDenied GPUTelemetryState = "access_denied"
	// GPUTelemetryScopeUnprovable means ResolveChartScope withheld data because
	// cluster identity could not be proven in a shared store (HTTP 200,
	// clusterScope populated).
	GPUTelemetryScopeUnprovable GPUTelemetryState = "scope_unprovable"
	// GPUTelemetryNoDCGMSeries means Prometheus was reachable and passed
	// cluster-scope checks, but the scoped presence probe found zero DCGM_FI_*
	// series (capped at 1h lookback for the wildcard fallback on range reads).
	GPUTelemetryNoDCGMSeries GPUTelemetryState = "no_dcgm_series"
	// GPUTelemetryNoSeriesForTarget means no usable curated measurements matched
	// this target — either DCGM_FI_* series exist in the store without matching
	// curated metrics for this target, or a workload controls zero current Pods
	// (which short-circuits before probing DCGM).
	GPUTelemetryNoSeriesForTarget GPUTelemetryState = "no_series_for_target"
	// GPUTelemetryNoGPURequested means no query ran because the target cannot
	// be using a GPU: none of its current Pods requests one, or the Node has
	// no GPU signals. Only reads that ask for the check get it (MCP); the REST
	// routes never return it.
	GPUTelemetryNoGPURequested GPUTelemetryState = "no_gpu_requested"
)

// GPUTelemetrySchema identifies which DCGM Exporter metric convention produced
// the winning readings. OpenMetrics naming (DCGM Exporter v4.9+/4.10+) uses
// _RATIO / _BYTES suffixes and lowercase hostname; legacy 2.x–4.8 uses percent
// (or 0–1 GR_ENGINE_ACTIVE) and MiB counters.
type GPUTelemetrySchema string

const (
	// GPUSchemaOpenMetrics represents DCGM Exporter OpenMetrics naming (_RATIO / _BYTES, e.g. v4.9+/4.10+).
	GPUSchemaOpenMetrics GPUTelemetrySchema = "openmetrics"
	// GPUSchemaLegacy represents DCGM Exporter 2.x–4.8 naming (GR_ENGINE_ACTIVE, DEV_GPU_UTIL, MiB FB).
	GPUSchemaLegacy GPUTelemetrySchema = "legacy"
	// GPUSchemaMixed means both openmetrics and legacy schemas contributed winning points across devices or a range upgrade.
	GPUSchemaMixed GPUTelemetrySchema = "mixed"
	// GPUSchemaNone means no schema is represented (always emitted for non-available responses).
	GPUSchemaNone GPUTelemetrySchema = "none"
)

// GPUMetricFamily names the specific DCGM compute utilization metric family
// that produced a device's latest ComputePercent reading.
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
	// GPUProvenanceUIDVerified means the series pod_uid matched the live cached
	// K8s Pod UID (and node agreed when the resolved node is a known live Node).
	GPUProvenanceUIDVerified GPUAttributionProvenance = "uid_verified"
	// GPUProvenancePodLabelOnly means the series carried a namespace/pod label
	// without live pod_uid verification (either pod_uid was absent or the Pod
	// was not in the local cache).
	GPUProvenancePodLabelOnly GPUAttributionProvenance = "pod_label_only"
	// GPUProvenanceDeviceOnly means no usable Pod attribution is exposed: the
	// GPU is unassigned, pod_uid or node placement mismatched, the device is
	// shared (device-scoped), or attribution was redacted (in which case
	// PodAccessWithheld is true).
	GPUProvenanceDeviceOnly GPUAttributionProvenance = "device_only"
)

// GPUReadingScope states whether a reading is attributed to a visible Pod/slice
// or strictly scoped to the physical/unattributed device.
type GPUReadingScope string

const (
	// GPUReadingScopePod means the reading is attributed to a visible Pod (Pod != nil).
	GPUReadingScopePod GPUReadingScope = "pod"
	// GPUReadingScopeDevice means the reading is device-scoped (shared physical
	// GPU, unassigned, unrecognized explicit sharing strategy, or RBAC-redacted).
	GPUReadingScopeDevice GPUReadingScope = "device"
)

// GPUTargetScope is the closed set of target scopes accepted by GPU telemetry routes.
type GPUTargetScope string

const (
	GPUTargetScopeCluster  GPUTargetScope = "cluster"
	GPUTargetScopeNode     GPUTargetScope = "node"
	GPUTargetScopeWorkload GPUTargetScope = "workload"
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

	dcgmPresenceTagLabel         = "radar_dcgm_metric"
	gpuHistoryPodLabel           = "radar_owned_pod"
	gpuMaxFreshSampleAge         = 5 * time.Minute
	gpuWildcardPresenceMaxWindow = time.Hour
	gpuPodBatchSize              = 50
	mibToBytes                   = 1024 * 1024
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

// dcgmNodeLabels is the ordered list of node-identity labels accepted across
// view-scope probes, node queries, and series extraction. dcgm-exporter
// switched Hostname -> hostname in 4.6.0-4.8.3 and custom relabeling can map
// node identity onto node or kubernetes_node.
var dcgmNodeLabels = []string{"hostname", "Hostname", "node", "kubernetes_node"}

// dcgmMetrics is ordered by strict preference within each kind:
// GR_ENGINE_UTIL_RATIO > GR_ENGINE_ACTIVE > DEV_GPU_UTIL_RATIO > DEV_GPU_UTIL,
// and OpenMetrics *_BYTES > legacy MiB for framebuffer memory.
var dcgmMetrics = []dcgmMetricSpec{
	{name: dcgmMetricGREngineUtilRatio, schema: GPUSchemaOpenMetrics, kind: dcgmKindCompute, family: GPUMetricGREngineUtilRatio, scale: 100},
	{name: dcgmMetricGREngineActive, schema: GPUSchemaLegacy, kind: dcgmKindCompute, family: GPUMetricGREngineActive, scale: 100},
	{name: dcgmMetricDevGPUUtilRatio, schema: GPUSchemaOpenMetrics, kind: dcgmKindCompute, family: GPUMetricDevGPUUtilRatio, scale: 100},
	{name: dcgmMetricDevGPUUtil, schema: GPUSchemaLegacy, kind: dcgmKindCompute, family: GPUMetricDevGPUUtil, scale: 1},
	{name: dcgmMetricFBUsedBytes, schema: GPUSchemaOpenMetrics, kind: dcgmKindFBUsed, scale: 1},
	{name: dcgmMetricFBFreeBytes, schema: GPUSchemaOpenMetrics, kind: dcgmKindFBFree, scale: 1},
	{name: dcgmMetricFBUsedMiB, schema: GPUSchemaLegacy, kind: dcgmKindFBUsed, scale: mibToBytes},
	{name: dcgmMetricFBFreeMiB, schema: GPUSchemaLegacy, kind: dcgmKindFBFree, scale: mibToBytes},
}

var dcgmMetricKindByName = func() map[string]dcgmMetricKind {
	m := make(map[string]dcgmMetricKind, len(dcgmMetrics))
	for _, spec := range dcgmMetrics {
		m[spec.name] = spec.kind
	}
	return m
}()

// GPUTarget names the scope of a GPU telemetry response.
type GPUTarget struct {
	// Scope is "cluster", "node", or "workload".
	Scope GPUTargetScope `json:"scope"`
	// Kind is the canonical Kubernetes kind ("Node", "Pod", "Deployment", ...), empty for cluster scope.
	Kind string `json:"kind,omitempty"`
	// Namespace is set for workload scope.
	Namespace string `json:"namespace,omitempty"`
	// Name is set for node and workload scopes.
	Name string `json:"name,omitempty"`
}

// GPUPodRef identifies a Kubernetes Pod associated with a GPU reading or
// co-resident list. Verification strength is carried by the enclosing field
// (e.g. GPUDeviceTelemetry.Provenance); UID presence alone does not imply uid_verified.
type GPUPodRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// GPUSamplePoint is one timestamped observation on a GPU device (returned only
// on range requests). Pod attribution stays on GPUDeviceTelemetry; samples carry
// only numeric measurements to keep multi-day range payloads lean.
type GPUSamplePoint struct {
	// Timestamp is the Prometheus evaluation timestamp in Unix seconds.
	Timestamp      int64    `json:"timestamp"`
	ComputePercent *float64 `json:"computePercent,omitempty"`
	FBUsedBytes    *int64   `json:"fbUsedBytes,omitempty"`
	FBFreeBytes    *int64   `json:"fbFreeBytes,omitempty"`
	// ComputeMetricFamily is set only when ComputePercent comes from another
	// metric than the device's ComputeMetricFamily (an exporter change inside
	// the window), so a chart never joins different measurements into one line.
	ComputeMetricFamily GPUMetricFamily `json:"computeMetricFamily,omitempty"`
}

// GPUDeviceTelemetry is the normalized telemetry, attribution provenance, and
// sharing honesty record for one observed physical GPU, MIG GPU instance, or
// MIG compute instance.
//
// Latest-sample fields: ComputePercent, ComputeMetricFamily, FBUsedBytes,
// FBFreeBytes, FBTotalBytes, Pod, Provenance, AttributionMismatch.
// Window-level fields: FirstSampleTimestamp, LastSampleTimestamp, SampleCount,
// MaxSampleGapSeconds, DistinctPodUIDs, Samples.
type GPUDeviceTelemetry struct {
	// Node prefers a live Kubernetes Node name matched from hostname/Hostname/node/kubernetes_node;
	// when uncached it falls back to the raw exporter host or instance host (which may be an IP).
	Node string `json:"node"`
	// GPU is the exporter's minor GPU index label (e.g. "0").
	GPU string `json:"gpu,omitempty"`
	// Device is the OS device name label (e.g. "nvidia0").
	Device string `json:"device,omitempty"`
	// UUID is the physical GPU UUID (the parent card's UUID on MIG slices).
	UUID                 string `json:"uuid,omitempty"`
	ModelName            string `json:"modelName,omitempty"`
	MIGInstanceID        string `json:"migInstanceId,omitempty"`
	MIGComputeInstanceID string `json:"migComputeInstanceId,omitempty"`
	MIGProfile           string `json:"migProfile,omitempty"`

	// Sharing is classified at read time via pkg/accelerators' canonical node
	// sharing classifier layered with DCGM runtime facts (dra is never emitted
	// by DCGM telemetry).
	Sharing accelerators.SharingMode `json:"sharing"`
	// SharingUnknownFromPreviousPods is true when Sharing is unknown only
	// because the readings include replaced Pods (?previousPods=true): nothing
	// about a current Pod's GPU is in doubt and nothing shows it was shared.
	SharingUnknownFromPreviousPods bool `json:"sharingUnknownFromPreviousPods,omitempty"`
	// ReadingScope is "pod" when attributed to a visible Pod on an unshared device,
	// or "device" when shared (time_sliced, mps, hami, shared MIG), unassigned, or redacted.
	ReadingScope GPUReadingScope `json:"readingScope"`

	Provenance GPUAttributionProvenance `json:"provenance"`
	// Pod is the latest sample's attributed Pod when visible and not device-scoped.
	Pod *GPUPodRef `json:"pod,omitempty"`
	// PodAccessWithheld is true when any Pod identity or UID on this device was
	// redacted due to caller RBAC or cache namespace pin.
	PodAccessWithheld bool `json:"podAccessWithheld,omitempty"`
	// AttributionMismatch is true when the latest sample's pod_uid or live Node
	// placement disagreed with the live cached Pod.
	AttributionMismatch bool `json:"attributionMismatch,omitempty"`
	// CoResidentPods lists visible co-resident GPU Pods on shared physical GPUs:
	// Running GPU Pods on confirmed 1-GPU nodes, or series-observed Pods on multi-GPU nodes.
	CoResidentPods     []GPUPodRef `json:"coResidentPods,omitempty"`
	CoResidentWithheld int         `json:"coResidentWithheld,omitempty"`

	// ComputePercent is the latest valid compute utilization (0–100%). A pointer
	// keeps fresh measured 0% distinct from missing/NaN data. Check Fresh and
	// Samples for historical range windows.
	ComputePercent      *float64        `json:"computePercent,omitempty"`
	ComputeMetricFamily GPUMetricFamily `json:"computeMetricFamily,omitempty"`

	// FBUsedBytes and FBFreeBytes are the latest valid framebuffer readings in bytes.
	FBUsedBytes *int64 `json:"fbUsedBytes,omitempty"`
	FBFreeBytes *int64 `json:"fbFreeBytes,omitempty"`
	// FBTotalBytes is observed used + free from the latest compatible timestamp
	// where both were present.
	FBTotalBytes *int64 `json:"fbTotalBytes,omitempty"`

	// LastSampleTimestamp and FirstSampleTimestamp are Unix-second bounds of the
	// merged compute/framebuffer timeline for this device.
	LastSampleTimestamp  int64 `json:"lastSampleTimestamp"`
	FirstSampleTimestamp int64 `json:"firstSampleTimestamp,omitempty"`
	// SampleAgeSeconds is wall-clock EvaluatedAt minus the latest compute sample
	// timestamp when ComputePercent != nil (falling back to LastSampleTimestamp
	// when compute is absent), clamped >= 0. On instant queries Prometheus
	// returns the evaluation timestamp within its 5m lookback delta.
	SampleAgeSeconds float64 `json:"sampleAgeSeconds"`
	// Fresh is true when SampleAgeSeconds <= 300s (gpuMaxFreshSampleAge).
	Fresh bool `json:"fresh"`
	// SampleCount is the number of merged timestamps with at least one valid measurement.
	SampleCount int `json:"sampleCount"`
	// MaxSampleGapSeconds is the largest Unix-second gap across the merged timeline,
	// including both range start-to-first and last-to-end gaps on range requests.
	MaxSampleGapSeconds int64 `json:"maxSampleGapSeconds,omitempty"`
	// DistinctPodUIDs lists all authorized observed pod_uid labels across the
	// device's window (including mismatched historical UIDs for recreation detection).
	DistinctPodUIDs []string `json:"distinctPodUids,omitempty"`
	// Samples is populated only when ?range= is supplied.
	Samples []GPUSamplePoint `json:"samples,omitempty"`

	// attributed carries each merged timestamp's Pod attribution for the
	// efficiency advisory; set only by per-sample reads, never serialized.
	attributed []gpuAttributedSample
}

// gpuAttributedSample is one merged timestamp with the attribution behind it.
// Provenance is classified per sample, the same way the device summary
// classifies its latest one.
type gpuAttributedSample struct {
	timestamp      int64
	computePercent *float64
	fbUsedBytes    *int64
	attr           sampleAttribution
	provenance     GPUAttributionProvenance
}

// GPUTelemetryResponse is the curated response returned by GPU telemetry routes.
// Callers must inspect Status before interpreting Devices or counts; non-available
// responses carry Schema="none" and Devices=[].
type GPUTelemetryResponse struct {
	Status GPUTelemetryState `json:"status"`
	// Reason is human-readable presentation context for non-available states,
	// or partial-omission warnings on available responses (for example when
	// ambiguous vgpu-labeled series were withheld on a shared physical GPU).
	Reason string `json:"reason,omitempty"`
	// Error mirrors Reason on typed HTTP >= 400 responses so generic error handlers work.
	Error        string             `json:"error,omitempty"`
	Target       GPUTarget          `json:"target"`
	Schema       GPUTelemetrySchema `json:"schema"`
	ClusterScope *ClusterScope      `json:"clusterScope,omitempty"`

	// EvaluatedAt is the wall-clock Unix-second reference time for freshness calculations.
	EvaluatedAt int64 `json:"evaluatedAt"`
	// Range, Start, End, and StepSeconds are populated on range queries that
	// reach telemetry collection (aligned Unix seconds); omitted on
	// pre-collection handler failures (e.g. access_denied or backend unavailable).
	Range       string `json:"range,omitempty"`
	Start       int64  `json:"start,omitempty"`
	End         int64  `json:"end,omitempty"`
	StepSeconds int64  `json:"stepSeconds,omitempty"`

	// ObservedPhysicalDeviceCount counts distinct observed physical GPUs in
	// Devices. Populated only when Status=="available" (omitted on non-available
	// responses so unavailable states never serialize as 0).
	ObservedPhysicalDeviceCount *int `json:"observedPhysicalDeviceCount,omitempty"`

	// Workload routes carry the pods selected for the target, established by
	// controller ownership: Pods counts the selected pods (up to the cap,
	// populated before backend/scope checks), and PodsTotal reports the
	// workload's full current Pod count whenever it is positive (not only when
	// capped). Pods is a pointer because zero is an answer — a workload that
	// controls none — and has to survive the wire distinct from cluster/node
	// routes.
	Pods      *int `json:"pods,omitempty"`
	PodsTotal int  `json:"podsTotal,omitempty"`

	// History says which Pods a ?previousPods=true range read covers, as the
	// workload charts' history does; omitted on every other read.
	History *workloadMetricScope `json:"history,omitempty"`

	// Devices is always a non-null JSON array.
	Devices []GPUDeviceTelemetry `json:"devices"`
}

// GPUTelemetryBucket aggregates instant GPU telemetry rows sharing one
// homogeneous (product, sharing, migProfile, measurementUnit, computeMetricFamily)
// key so multi-cluster rollups compute exact count-weighted means without
// blending incompatible metric families or measurement granularities.
type GPUTelemetryBucket struct {
	Product             string                   `json:"product,omitempty"`
	Sharing             accelerators.SharingMode `json:"sharing"`
	MIGProfile          string                   `json:"migProfile,omitempty"`
	MeasurementUnit     GPUMeasurementUnit       `json:"measurementUnit"`
	ComputeMetricFamily GPUMetricFamily          `json:"computeMetricFamily,omitempty"`
	ObservedCount       int                      `json:"observedCount"`
	FreshComputeCount   int                      `json:"freshComputeCount"`
	StaleCount          int                      `json:"staleCount"`
	PodScopedCount      int                      `json:"podScopedCount"`
	DeviceScopedCount   int                      `json:"deviceScopedCount"`
	ComputePercentSum   float64                  `json:"computePercentSum"`
	FBUsedBytes         int64                    `json:"fbUsedBytes"`
	FBTotalBytes        int64                    `json:"fbTotalBytes"`
	FBMeasuredCount     int                      `json:"fbMeasuredCount"`
}

// GPUClusterSummaryResponse is the bounded O(buckets) cluster-wide instant
// DCGM telemetry summary returned by GET /api/prometheus/gpu/cluster-summary.
// Callers must inspect Status before interpreting Buckets or device counts;
// non-available responses carry Schema="none", Buckets=[], and omit
// ObservedPhysicalDeviceCount.
//
// ObservedPhysicalDeviceCount counts distinct physical GPUs, whereas
// TotalDevices, FreshDevices, StaleDevices, and PodAccessWithheldCount count
// observed GPUDeviceTelemetry rows (including MIG slices and MIG compute
// instances).
type GPUClusterSummaryResponse struct {
	Status                      GPUTelemetryState    `json:"status"`
	Reason                      string               `json:"reason,omitempty"`
	Error                       string               `json:"error,omitempty"`
	Schema                      GPUTelemetrySchema   `json:"schema"`
	ClusterScope                *ClusterScope        `json:"clusterScope,omitempty"`
	EvaluatedAt                 int64                `json:"evaluatedAt"`
	ObservedPhysicalDeviceCount *int                 `json:"observedPhysicalDeviceCount,omitempty"`
	FreshDevices                int                  `json:"freshDevices"`
	StaleDevices                int                  `json:"staleDevices"`
	TotalDevices                int                  `json:"totalDevices"`
	PodAccessWithheldCount      int                  `json:"podAccessWithheldCount"`
	Buckets                     []GPUTelemetryBucket `json:"buckets"`
}

type gpuTelemetryOptions struct {
	rangeName   string
	useRange    bool
	start       time.Time
	end         time.Time
	step        time.Duration
	now         time.Time
	podScope    *PodScope
	canReadPod  func(namespace string) bool
	canReadNode bool
	// skipWithoutGPU answers GPUTelemetryNoGPURequested without querying
	// when the target cannot be using a GPU (see gpuNotInUse).
	skipWithoutGPU bool
	// previousPods asks a workload range read to include replaced Pods; history
	// is the retained ownership that selects them, set once it is proven.
	previousPods bool
	history      *prom.WorkloadHistory
	// perSample keeps each sample's attribution on the device (attributed).
	perSample bool
	// queryLimit, when set, runs the read's Prometheus queries concurrently,
	// at most cap(queryLimit) at a time; nil runs them one after another.
	queryLimit chan struct{}
	// pass, when set, is cluster scope and DCGM presence already resolved
	// once for every node of a fleet advisory pass, so the read skips both.
	pass *gpuPassSetup
	// gpuPods, when set, is the GPU Pod index a fleet pass built once for
	// all its Node reads, instead of listing every Pod per Node.
	gpuPods map[string][]*corev1.Pod
}

// gpuPassSetup is what one fleet advisory pass resolves once for all nodes,
// valid until expiresAt (the view scope's TTL) so multi-pass sweeps re-check
// inferred cluster scope before querying a later window.
type gpuPassSetup struct {
	view      ViewScope
	present   []dcgmMetricSpec
	expiresAt time.Time
}

// errNoScrapeTimes means Prometheus answered the readings but not their scrape
// times, so repeats cannot be told from fresh readings.
var errNoScrapeTimes = errors.New("Prometheus returned no scrape times for these readings")

type gpuQuerier interface {
	QueryAtPost(ctx context.Context, query string, at time.Time) (*prom.QueryResult, error)
	QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error)
}

type gpuDeps struct {
	q          gpuQuerier
	resolve    ChartScopeResolver
	cache      *k8s.ResourceCache
	connectErr error
}

func productionGPUDeps(ctx context.Context, client *Client) gpuDeps {
	bound, err := client.bindStore(ctx)
	return gpuDepsOn(client, bound, err)
}

func productionGPUFleetDeps(ctx context.Context, client *Client) gpuDeps {
	bound, err := client.bindGPUFleetStore(ctx)
	return gpuDepsOn(client, bound, err)
}

func gpuDepsOn(client *Client, bound boundStore, err error) gpuDeps {
	return gpuDeps{
		q:          bound,
		resolve:    BoundResolver(client, bound.conn, ResolverFor(client, client.cache)),
		cache:      client.cache,
		connectErr: err,
	}
}

func gpuViewScopeRequest(target GPUTarget, span time.Duration, at time.Time, cache *k8s.ResourceCache) ViewScopeRequest {
	return gpuViewScopeRequestOf(target, span, at, cache, dcgmMetrics)
}

func gpuViewScopeRequestOf(target GPUTarget, span time.Duration, at time.Time, cache *k8s.ResourceCache, specs []dcgmMetricSpec) ViewScopeRequest {
	anchors := gpuNodeAnchors(cache, target)
	metrics := make([]ViewMetric, 0, len(specs))
	for _, m := range specs {
		metrics = append(metrics, ViewMetric{
			Name:            m.name,
			AnchorLabel:     dcgmNodeLabels[0],
			AnchorAltLabels: dcgmNodeLabels[1:],
			AnchorValues:    anchors,
			Foreign:         NodeForeignCheckAny(dcgmNodeLabels[0], dcgmNodeLabels[1:]...),
		})
	}
	return ViewScopeRequest{
		View:      "gpu_" + string(target.Scope),
		Metrics:   metrics,
		Joined:    true,
		Span:      max(span, viewScopeMinSpan),
		At:        at,
		Namespace: target.Namespace,
	}
}

// GPUComputeViewMetrics are the DCGM compute metrics, anchored on this
// cluster's GPU nodes, for a joined view that must prove other metrics
// describe the same cluster as DCGM.
func GPUComputeViewMetrics(cache *k8s.ResourceCache) []ViewMetric {
	anchors := gpuNodeAnchors(cache, GPUTarget{Scope: GPUTargetScopeCluster})
	var metrics []ViewMetric
	for _, m := range dcgmMetrics {
		if m.kind != dcgmKindCompute {
			continue
		}
		metrics = append(metrics, ViewMetric{
			Name:            m.name,
			AnchorLabel:     dcgmNodeLabels[0],
			AnchorAltLabels: dcgmNodeLabels[1:],
			AnchorValues:    anchors,
			Foreign:         NodeForeignCheckAny(dcgmNodeLabels[0], dcgmNodeLabels[1:]...),
		})
	}
	return metrics
}

// gpuNodeAnchors prefers GPU-bearing nodes so large clusters (>50 nodes) do not
// fill the anchor cap with CPU-only nodes, and always preserves an explicit
// target Node even if it sorts past the 50-node cap.
func gpuNodeAnchors(cache *k8s.ResourceCache, target GPUTarget) []string {
	if cache == nil || cache.Nodes() == nil {
		return nil
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil || len(nodes) == 0 {
		return nil
	}
	var gpuNames, allNames []string
	for _, n := range nodes {
		allNames = append(allNames, n.Name)
		if nodeHasGPUSignals(n) {
			gpuNames = append(gpuNames, n.Name)
		}
	}
	pool := gpuNames
	if len(pool) == 0 {
		pool = allNames
	}
	mustInclude := ""
	if target.Scope == "node" && liveNode(cache, target.Name) {
		mustInclude = target.Name
	}
	if mustInclude == "" {
		return BoundViewAnchors(pool)
	}
	others := make([]string, 0, len(pool))
	for _, name := range pool {
		if name != mustInclude && name != "" {
			others = append(others, name)
		}
	}
	others = slices.Compact(slices.Sorted(slices.Values(others)))
	if len(others) >= viewScopeAnchorLimit {
		others = others[:viewScopeAnchorLimit-1]
	}
	return slices.Sorted(slices.Values(append(others, mustInclude)))
}

func nodeHasGPUSignals(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	for k, q := range node.Status.Capacity {
		if q.IsZero() {
			continue
		}
		name := string(k)
		if name == "nvidia.com/gpu" || name == "nvidia.com/gpu.shared" || strings.HasPrefix(name, "nvidia.com/mig-") ||
			name == "nvidia.com/gpumem" || name == "nvidia.com/gpucores" || name == "nvidia.com/vgpu" {
			return true
		}
	}
	for k := range node.Labels {
		if strings.HasPrefix(k, "nvidia.com/gpu.") || strings.HasPrefix(k, "nvidia.com/mig.") || strings.HasPrefix(k, "hami.io/") {
			return true
		}
	}
	return false
}

// collectGPUWorkloadHistory reads a workload's range including replaced Pods
// when plan proves the ownership for it, and its current Pods when there is no
// such proof, saying which on the response. A lookup that failed proves neither,
// so it is a failed read.
func collectGPUWorkloadHistory(ctx context.Context, deps gpuDeps, target GPUTarget, opts gpuTelemetryOptions, plan workloadHistoryPlan) (GPUTelemetryResponse, error) {
	reason := plan.reason
	if plan.err != nil && deps.connectErr == nil && deps.q != nil {
		if ctx.Err() != nil || portforward.IsMemberClosed(ctx, plan.err) || errors.Is(plan.err, errDiscoverySuperseded) {
			return GPUTelemetryResponse{}, plan.err
		}
		errorlog.Record("prometheus", "warning", "GPU telemetry workload history lookup failed: %v", plan.err)
		return GPUTelemetryResponse{
			Status:      GPUTelemetryQueryFailed,
			Reason:      reason,
			Target:      target,
			Schema:      GPUSchemaNone,
			EvaluatedAt: time.Now().Unix(),
			History:     &workloadMetricScope{Mode: "unavailable", Reason: reason},
			Devices:     []GPUDeviceTelemetry{},
		}, nil
	}
	if plan.history != nil {
		withHistory := opts
		withHistory.history = plan.history
		resp, err := collectGPUTelemetry(ctx, deps, target, withHistory)
		if err != nil {
			return resp, err
		}
		if resp.Status != GPUTelemetryNoSeriesForTarget {
			resp.History = &workloadMetricScope{Mode: "workload-history"}
			return resp, nil
		}
		reason = historyNoSamplesReason
	}
	resp, err := collectGPUTelemetry(ctx, deps, target, opts)
	resp.History = &workloadMetricScope{Mode: "current-pods", Reason: reason}
	return resp, err
}

// collectGPUTelemetry executes the curated DCGM pipeline:
// connectivity -> ResolveViewScope -> exporter presence -> target queries ->
// dual-schema normalization, provenance, sharing honesty, and RBAC pod redaction.
func collectGPUTelemetry(ctx context.Context, deps gpuDeps, target GPUTarget, opts gpuTelemetryOptions) (GPUTelemetryResponse, error) {
	if opts.now.IsZero() {
		opts.now = time.Now()
	}
	now := opts.now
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
		resp.Reason = sanitizeGPUConnectError(deps.connectErr)
		return resp, nil
	}
	if deps.q == nil || deps.resolve == nil {
		resp.Status = GPUTelemetryPrometheusUnavailable
		resp.Reason = "Prometheus client is not connected."
		return resp, nil
	}

	span := viewScopeMinSpan
	var probeAt time.Time
	if opts.useRange {
		span = opts.end.Sub(opts.start) + chartImplicitLookback
		probeAt = opts.end
	}
	var view ViewScope
	var err error
	if opts.pass != nil {
		view = opts.pass.view
	} else if view, err = ResolveChartScope(ctx, deps.resolve, gpuViewScopeRequest(target, span, probeAt, deps.cache)); err != nil {
		return resp, err
	}
	resp.ClusterScope = ClusterScopeOf(view)
	if view.ProbeFailed {
		resp.Status = GPUTelemetryQueryFailed
		resp.Reason = view.Note
		if resp.Reason == "" {
			resp.Reason = viewScopeUnknownNote
		}
		return resp, nil
	}
	if view.Withheld {
		resp.Status = GPUTelemetryScopeUnprovable
		resp.Reason = view.Note
		if resp.Reason == "" {
			resp.Reason = "Cluster scope could not be proven for GPU telemetry."
		}
		return resp, nil
	}

	var targetPodUIDs map[string]string
	if target.Scope == GPUTargetScopeWorkload && opts.podScope != nil {
		if len(opts.podScope.CurrentPods) == 0 && opts.history == nil {
			resp.Status = GPUTelemetryNoSeriesForTarget
			resp.Reason = "This workload currently controls no Pods."
			return resp, nil
		}
		targetPodUIDs = make(map[string]string, len(opts.podScope.Identities))
		for _, id := range opts.podScope.Identities {
			if id.UID != "" {
				targetPodUIDs[id.Name] = id.UID
			}
		}
	}

	presentMetrics, anyDCGM := []dcgmMetricSpec(nil), false
	if opts.pass != nil {
		presentMetrics, anyDCGM = opts.pass.present, true
	} else {
		presentMetrics, anyDCGM, err = detectPresentDCGMMetrics(ctx, deps.q, view, opts)
	}
	if err != nil {
		if ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded) {
			return resp, err
		}
		resp.Status = GPUTelemetryQueryFailed
		resp.Reason = sanitizeGPUQueryError("presence probe", err)
		return resp, nil
	}
	if !anyDCGM {
		resp.Status = GPUTelemetryNoDCGMSeries
		if opts.useRange && opts.end.Sub(opts.start)+chartImplicitLookback > gpuWildcardPresenceMaxWindow {
			resp.Reason = "Prometheus is reachable and passed cluster-scope checks, but no curated DCGM metrics were found in the requested window and no DCGM_FI_* series were found in the trailing 1h wildcard probe."
		} else {
			resp.Reason = "Prometheus is reachable and passed cluster-scope checks, but no DCGM_FI_* metrics were found."
		}
		return resp, nil
	}
	if len(presentMetrics) == 0 {
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = "DCGM_FI_* series exist in Prometheus for the queried window, but none of the curated GPU utilization or framebuffer metrics were found."
		return resp, nil
	}

	var querySpecs []dcgmMetricSpec
	for _, spec := range presentMetrics {
		// The advisory's rules never use framebuffer free.
		if !opts.perSample || spec.kind != dcgmKindFBFree {
			querySpecs = append(querySpecs, spec)
		}
	}
	results := make([][]prom.Series, len(querySpecs))
	errs := make([]error, len(querySpecs))
	g, gctx := errgroup.WithContext(ctx)
	if opts.queryLimit == nil {
		g.SetLimit(1)
	}
	for i, spec := range querySpecs {
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			results[i], errs[i] = queryTargetDCGMMetric(gctx, deps.q, spec, view.Filter(spec.name), target, opts)
			return errs[i]
		})
	}
	if werr := g.Wait(); werr != nil {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		failed, qerr := "", werr
		for i, err := range errs {
			if err != nil && !errors.Is(err, context.Canceled) {
				failed, qerr = querySpecs[i].name, err
				break
			}
		}
		if portforward.IsMemberClosed(ctx, qerr) || errors.Is(qerr, errDiscoverySuperseded) {
			return resp, qerr
		}
		resp.Status = GPUTelemetryQueryFailed
		resp.Reason = sanitizeGPUQueryError(failed, qerr)
		return resp, nil
	}
	rawByMetric := make(map[string][]prom.Series, len(querySpecs))
	for i, spec := range querySpecs {
		rawByMetric[spec.name] = results[i]
	}

	devices, schema, computeWithheld, fbUsedWithheld := normalizeDCGMSeries(rawByMetric, deps.cache, target, opts, targetPodUIDs, now)
	if len(devices) == 0 {
		hadRawSeries := false
		for _, list := range rawByMetric {
			if len(list) > 0 {
				hadRawSeries = true
				break
			}
		}
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = noSeriesReasonForTarget(target, hadRawSeries, computeWithheld || fbUsedWithheld)
		return resp, nil
	}

	if opts.perSample && target.Scope == GPUTargetScopeWorkload {
		if err := markDevicesSharedOutsideWorkload(ctx, deps, view, presentMetrics, devices, opts); err != nil {
			if ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded) {
				return resp, err
			}
			resp.Status = GPUTelemetryQueryFailed
			resp.Reason = sanitizeGPUQueryError("co-residency", err)
			return resp, nil
		}
	}

	resp.Status = GPUTelemetryAvailable
	resp.Schema = schema
	resp.Devices = devices
	physCount := countDistinctPhysicalGPUs(devices)
	resp.ObservedPhysicalDeviceCount = &physCount
	if computeWithheld || fbUsedWithheld {
		resp.Reason = partialSharedVGPUReason(target, computeWithheld, fbUsedWithheld)
	}
	return resp, nil
}

func partialSharedVGPUReason(target GPUTarget, computeWithheld, fbUsedWithheld bool) string {
	what := "Framebuffer-used series"
	switch {
	case computeWithheld && fbUsedWithheld:
		what = "Compute utilization and framebuffer-used series"
	case computeWithheld:
		what = "Compute utilization series"
	}
	msg := what + " carrying the vgpu label from dcgm-exporter's KubernetesVirtualGPUs mode were withheld on a shared physical GPU because per-Pod vs whole-device provenance is ambiguous; remaining readings are device-scoped."
	if target.Scope == GPUTargetScopeWorkload {
		msg += " Check Node GPU telemetry (requires get nodes) if unattributed whole-device metrics are exported."
	}
	return msg
}

func noSeriesReasonForTarget(target GPUTarget, hadRawSeries, withheldAmbiguousVGPU bool) string {
	subject := "the cluster"
	switch target.Scope {
	case GPUTargetScopeNode:
		subject = fmt.Sprintf("node %q", target.Name)
	case GPUTargetScopeWorkload:
		subject = fmt.Sprintf("%s %s/%s", target.Kind, target.Namespace, target.Name)
	}
	if withheldAmbiguousVGPU {
		msg := fmt.Sprintf("Only vgpu-labeled series from dcgm-exporter's KubernetesVirtualGPUs mode matched %s on a shared physical GPU, and were withheld because per-Pod vs whole-device provenance is ambiguous.", subject)
		if target.Scope == GPUTargetScopeWorkload {
			return msg + " Check Node GPU telemetry (requires get nodes) if unattributed whole-device metrics are exported."
		}
		return msg + " Unattributed whole-device compute or memory series are required."
	}
	if hadRawSeries {
		return fmt.Sprintf("DCGM_FI_* series matched %s, but no usable GPU measurements remained after normalization and attribution checks.", subject)
	}
	if target.Scope == GPUTargetScopeNode || target.Scope == GPUTargetScopeWorkload {
		return fmt.Sprintf("DCGM_FI_* series exist in Prometheus for the queried window, but no curated GPU series matched %s.", subject)
	}
	return "DCGM_FI_* series exist in Prometheus for the queried window, but no curated GPU utilization or framebuffer series were returned."
}

func sanitizeGPUConnectError(err error) string {
	errorlog.Record("prometheus", "warning", "GPU telemetry backend unavailable: %v", err)
	return "No reachable Prometheus metrics backend."
}

func sanitizeGPUQueryError(stage string, err error) string {
	errorlog.Record("prometheus", "warning", "GPU telemetry %s failed: %v", stage, err)
	switch {
	case errors.Is(err, prom.ErrPartialResponse):
		return "Prometheus returned an incomplete (partial) response for GPU telemetry."
	case errors.Is(err, prom.ErrQueryWarning):
		return "Prometheus returned query warnings for GPU telemetry."
	case errors.Is(err, context.DeadlineExceeded):
		return "GPU telemetry query timed out."
	case errors.Is(err, errNoScrapeTimes):
		return errNoScrapeTimes.Error() + "."
	}
	var httpErr *prom.HTTPError
	if errors.As(err, &httpErr) {
		return fmt.Sprintf("Prometheus returned HTTP %d while querying GPU telemetry.", httpErr.StatusCode)
	}
	return "Prometheus query failed while collecting GPU telemetry."
}

func queryGPUInstant(ctx context.Context, q gpuQuerier, expr string, opts gpuTelemetryOptions) (*prom.QueryResult, error) {
	at := opts.now
	if opts.useRange && !opts.end.IsZero() {
		at = opts.end
	}
	return requireComplete(q.QueryAtPost(ctx, expr, at))
}

func queryGPURange(ctx context.Context, q gpuQuerier, expr string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	return requireComplete(q.QueryRangePost(ctx, expr, start, end, step))
}

func wildcardDCGMScopeFilter(view ViewScope) string {
	for _, spec := range dcgmMetrics {
		if f := view.Filter(spec.name); f != "" {
			return f
		}
	}
	if (view.State == ViewScopeVerified || view.State == ViewScopeConfigured) && len(view.Labels) > 0 {
		if m, err := (prom.WorkloadMetricsScope{ClusterLabels: view.Labels}).Matchers(); err == nil {
			return m
		}
	}
	return ""
}

func detectPresentDCGMMetrics(ctx context.Context, q gpuQuerier, view ViewScope, opts gpuTelemetryOptions) (present []dcgmMetricSpec, anyDCGM bool, err error) {
	return detectPresentDCGMMetricsOf(ctx, q, view, opts, dcgmMetrics)
}

// detectPresentDCGMMetricsOf is detectPresentDCGMMetrics over specs only.
func detectPresentDCGMMetricsOf(ctx context.Context, q gpuQuerier, view ViewScope, opts gpuTelemetryOptions, specs []dcgmMetricSpec) (present []dcgmMetricSpec, anyDCGM bool, err error) {
	parts := make([]string, 0, len(specs))
	window := ""
	wildcardWindow := ""
	if opts.useRange {
		fullSpan := max(opts.end.Sub(opts.start)+chartImplicitLookback, viewScopeMinSpan)
		window = promSeconds(fullSpan)
		wildcardWindow = promSeconds(min(fullSpan, gpuWildcardPresenceMaxWindow))
	}
	for _, spec := range specs {
		sel := vectorSelector(spec.name, view.Filter(spec.name))
		expr := "count(" + sel + ")"
		if window != "" {
			expr = "count(count_over_time(" + sel + "[" + window + "]))"
		}
		parts = append(parts, viewTagged(dcgmPresenceTagLabel, spec.name, expr))
	}
	res, err := queryGPUInstant(ctx, q, strings.Join(parts, " or "), opts)
	if err != nil {
		return nil, false, err
	}
	found := make(map[string]bool, len(res.Series))
	for _, s := range res.Series {
		if name := s.Labels[dcgmPresenceTagLabel]; name != "" {
			found[name] = true
		}
	}
	for _, spec := range specs {
		if found[spec.name] {
			present = append(present, spec)
		}
	}
	if len(present) > 0 {
		return present, true, nil
	}

	// None of the curated metrics exist; distinguish no_dcgm_series from an
	// exporter running with only non-utilization DCGM_FI_* metrics. Cap the
	// wildcard regex lookback so multi-day requests never scan weeks of TSDB.
	// On range requests use absent_over_time instead of count_over_time because
	// count_over_time strips __name__ and fails in Prometheus if two non-curated
	// DCGM metrics share identical label sets.
	scopeFilter := wildcardDCGMScopeFilter(view)
	wildcardSel := withScope(`__name__=~"DCGM_FI_.*"`, scopeFilter)
	if wildcardWindow != "" {
		expr := "absent_over_time({" + wildcardSel + "}[" + wildcardWindow + "])"
		wildRes, err := queryGPUInstant(ctx, q, expr, opts)
		if err != nil {
			return nil, false, err
		}
		return nil, len(wildRes.Series) == 0, nil
	}
	expr := "count({" + wildcardSel + "})"
	wildRes, err := queryGPUInstant(ctx, q, expr, opts)
	if err != nil {
		return nil, false, err
	}
	return nil, len(wildRes.Series) > 0, nil
}

// queryTargetDCGMMetric drops repeated readings only from compute metrics on
// advisory reads: framebuffer used is evidence there, never a rule input.
func queryTargetDCGMMetric(ctx context.Context, q gpuQuerier, spec dcgmMetricSpec, scopeFilter string, target GPUTarget, opts gpuTelemetryOptions) ([]prom.Series, error) {
	if opts.history != nil {
		query, err := buildWorkloadHistoryDCGMQuery(spec.name, scopeFilter, *opts.history)
		if err != nil {
			return nil, err
		}
		return queryDCGMSelectors(ctx, q, []string{query}, opts)
	}
	all, err := queryDCGMSelectors(ctx, q, buildCuratedDCGMQueries(vectorSelector, spec.name, scopeFilter, target, opts.podScope), opts)
	if err != nil || !opts.perSample || !opts.useRange || spec.kind != dcgmKindCompute || len(all) == 0 {
		return all, err
	}
	scraped, err := queryDCGMSelectors(ctx, q, buildCuratedDCGMQueries(scrapeTimestampSelector, spec.name, scopeFilter, target, opts.podScope), opts)
	if err != nil {
		return nil, err
	}
	if len(scraped) == 0 {
		return nil, errNoScrapeTimes
	}
	return dropRepeatedSamples(all, scraped), nil
}

func queryDCGMSelectors(ctx context.Context, q gpuQuerier, queries []string, opts gpuTelemetryOptions) ([]prom.Series, error) {
	if opts.queryLimit != nil {
		return queryDCGMSelectorsConcurrently(ctx, q, queries, opts)
	}
	var all []prom.Series
	for _, expr := range queries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var res *prom.QueryResult
		var err error
		if opts.useRange {
			res, err = queryGPURange(ctx, q, expr, opts.start, opts.end, opts.step)
		} else {
			res, err = queryGPUInstant(ctx, q, expr, opts)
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

// queryDCGMSelectorsConcurrently runs queries under opts.queryLimit, keeping
// their results in query order and stopping at the first error.
func queryDCGMSelectorsConcurrently(ctx context.Context, q gpuQuerier, queries []string, opts gpuTelemetryOptions) ([]prom.Series, error) {
	results := make([][]prom.Series, len(queries))
	g, gctx := errgroup.WithContext(ctx)
	for i, expr := range queries {
		g.Go(func() error {
			select {
			case opts.queryLimit <- struct{}{}:
			case <-gctx.Done():
				return gctx.Err()
			}
			defer func() { <-opts.queryLimit }()
			var res *prom.QueryResult
			var err error
			if opts.useRange {
				res, err = queryGPURange(gctx, q, expr, opts.start, opts.end, opts.step)
			} else {
				res, err = queryGPUInstant(gctx, q, expr, opts)
			}
			if err != nil {
				return err
			}
			if res != nil {
				results[i] = res.Series
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var all []prom.Series
	for _, r := range results {
		all = append(all, r...)
	}
	return all, nil
}

// selectorFunc spells one vector selector of a curated query.
type selectorFunc func(metric, matchers string) string

func buildCuratedDCGMQueries(sel selectorFunc, metric, scopeFilter string, target GPUTarget, podScope *PodScope) []string {
	switch target.Scope {
	case GPUTargetScopeCluster:
		return []string{sel(metric, scopeFilter)}
	case GPUTargetScopeNode:
		return []string{buildNodeDCGMQuery(sel, metric, target.Name, scopeFilter)}
	case GPUTargetScopeWorkload:
		if podScope == nil || len(podScope.CurrentPods) == 0 {
			return nil
		}
		return buildWorkloadDCGMQueries(sel, metric, scopeFilter, target.Namespace, podScope.CurrentPods)
	default:
		return nil
	}
}

func buildWorkloadDCGMQueries(sel selectorFunc, metric, scopeFilter, namespace string, pods []string) []string {
	var queries []string
	nsQuoted := strconv.Quote(namespace)
	buildBatch := func(batch []string) string {
		podMatcher := labelRegexMatcher("pod", batch)
		exportedPodMatcher := labelRegexMatcher("exported_pod", batch)
		exportedBoth := sel(metric, withScope("exported_namespace="+nsQuoted+","+exportedPodMatcher, scopeFilter))
		exportedPodDirectNS := sel(metric, withScope(`exported_namespace="",namespace=`+nsQuoted+","+exportedPodMatcher, scopeFilter))
		exportedNSOnly := sel(metric, withScope(`exported_pod="",exported_namespace=`+nsQuoted+","+podMatcher, scopeFilter))
		directBoth := sel(metric, withScope(`exported_pod="",exported_namespace="",namespace=`+nsQuoted+","+podMatcher, scopeFilter))
		return "(" + exportedBoth + " or " + exportedPodDirectNS + " or " + exportedNSOnly + " or " + directBoth + ")"
	}
	for i := 0; i < len(pods); {
		end := min(i+gpuPodBatchSize, len(pods))
		expr := buildBatch(pods[i:end])
		for end-i > 1 && len(expr) > prom.MaxWorkloadQueryBytes {
			end = i + (end-i)/2
			expr = buildBatch(pods[i:end])
		}
		queries = append(queries, expr)
		i = end
	}
	return queries
}

// buildWorkloadHistoryDCGMQuery selects the readings of every Pod the workload
// owned at each timestamp, replaced ones included. The DCGM series must carry
// the same proven cluster labels as the ownership series.
func buildWorkloadHistoryDCGMQuery(metric, scopeFilter string, history prom.WorkloadHistory) (string, error) {
	owner, err := history.OwnerQuery()
	if err != nil {
		return "", err
	}
	cluster, err := history.Scope.Matchers()
	if err != nil {
		return "", err
	}
	scope := withScope(cluster, scopeFilter)
	ns := strconv.Quote(history.Namespace)
	named := func(expr, podLabel string) string {
		return `label_replace(` + expr + `, "` + gpuHistoryPodLabel + `", "$1", "` + podLabel + `", "(.*)")`
	}
	branches := []string{
		named(vectorSelector(metric, withScope(`exported_namespace=`+ns+`,exported_pod!=""`, scope)), "exported_pod"),
		named(vectorSelector(metric, withScope(`exported_namespace="",namespace=`+ns+`,exported_pod!=""`, scope)), "exported_pod"),
		named(vectorSelector(metric, withScope(`exported_pod="",exported_namespace=`+ns+`,pod!=""`, scope)), "pod"),
		named(vectorSelector(metric, withScope(`exported_pod="",exported_namespace="",namespace=`+ns+`,pod!=""`, scope)), "pod"),
	}
	return "(" + strings.Join(branches, " or ") + ") and on (" + gpuHistoryPodLabel + ") " + named("("+owner+")", "pod"), nil
}

func buildNodeDCGMQuery(sel selectorFunc, metric, nodeName, scopeFilter string) string {
	quoted := strconv.Quote(nodeName)
	branches := make([]string, len(dcgmNodeLabels))
	for i, lbl := range dcgmNodeLabels {
		branches[i] = sel(metric, withScope(lbl+"="+quoted, scopeFilter))
	}
	return "(" + strings.Join(branches, " or ") + ")"
}

type rawDeviceObservation struct {
	node                 string
	physicalKey          string
	gpu                  string
	device               string
	uuid                 string
	modelName            string
	migInstanceID        string
	migComputeInstanceID string
	migProfile           string
	byMetric             map[string][]prom.Series
}

func (o *rawDeviceObservation) isMIG() bool {
	return o.migInstanceID != "" || o.migComputeInstanceID != "" || o.migProfile != ""
}

func (o *rawDeviceObservation) parentID() string {
	return o.node + "\x00" + o.physicalKey
}

type migCoverageKey struct {
	parentID string
	kind     dcgmMetricKind
}

type gpuNormalizeCtx struct {
	exportedTargets map[string]bool
	liveNodes       map[string]bool
	gpuPodsByNode   map[string][]*corev1.Pod
	podCacheErr     error
	cache           *k8s.ResourceCache
	target          GPUTarget
	opts            gpuTelemetryOptions
	targetPodUIDs   map[string]string
	nowUnix         int64
	migCoveredTS    map[migCoverageKey]map[int64]bool
}

type sampleAttribution struct {
	namespace string
	pod       string
	podUID    string
}

func normalizeDCGMSeries(
	rawByMetric map[string][]prom.Series,
	cache *k8s.ResourceCache,
	target GPUTarget,
	opts gpuTelemetryOptions,
	targetPodUIDs map[string]string,
	now time.Time,
) ([]GPUDeviceTelemetry, GPUTelemetrySchema, bool, bool) {
	exportedTargets := detectExportedPodTargets(rawByMetric)
	liveNodes := liveNodeSet(cache)
	gpuPodsByNode, podCacheErr := opts.gpuPods, error(nil)
	if gpuPodsByNode == nil {
		gpuPodsByNode, podCacheErr = indexGPUPods(cache)
	}

	devicesByKey := map[string]*rawDeviceObservation{}
	for _, spec := range dcgmMetrics {
		for _, s := range rawByMetric[spec.name] {
			if len(s.DataPoints) == 0 {
				continue
			}
			node := extractDCGMNode(s.Labels, liveNodes)
			if target.Scope == GPUTargetScopeNode {
				if node == "" {
					node = target.Name
				} else if node != target.Name {
					// Enforce one canonical node per series so conflicting labels
					// never allow the same series to appear under two nodes.
					continue
				}
			}
			physKey := extractPhysicalGPUKey(s.Labels)
			migID := strings.TrimSpace(s.Labels["GPU_I_ID"])
			migCIID := strings.TrimSpace(s.Labels["GPU_CI_ID"])
			key := node + "\x00" + physKey + "\x00" + migID + "\x00" + migCIID
			obs, ok := devicesByKey[key]
			if !ok {
				obs = &rawDeviceObservation{
					node:                 node,
					physicalKey:          physKey,
					gpu:                  s.Labels["gpu"],
					device:               s.Labels["device"],
					uuid:                 extractGPUUUID(s.Labels),
					modelName:            s.Labels["modelName"],
					migInstanceID:        migID,
					migComputeInstanceID: migCIID,
					migProfile:           strings.TrimSpace(s.Labels["GPU_I_PROFILE"]),
					byMetric:             map[string][]prom.Series{},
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
					obs.uuid = extractGPUUUID(s.Labels)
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

	observedPhysicalKeysByNode := map[string]map[string]bool{}
	migObservedByParent := map[string]bool{}
	for _, obs := range devicesByKey {
		if obs.isMIG() {
			migObservedByParent[obs.parentID()] = true
		}
		if obs.node == "" || obs.physicalKey == "" || obs.physicalKey == "unknown" {
			continue
		}
		set := observedPhysicalKeysByNode[obs.node]
		if set == nil {
			set = map[string]bool{}
			observedPhysicalKeysByNode[obs.node] = set
		}
		set[obs.physicalKey] = true
	}

	// Sort MIG slice observations ahead of non-MIG parent rows so surviving
	// slice coverage is recorded before timestamp-scoped parent suppression
	// runs in a single pass.
	keys := make([]string, 0, len(devicesByKey))
	for k := range devicesByKey {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		iMIG, jMIG := devicesByKey[keys[i]].isMIG(), devicesByKey[keys[j]].isMIG()
		if iMIG != jMIG {
			return iMIG
		}
		return keys[i] < keys[j]
	})

	nctx := &gpuNormalizeCtx{
		exportedTargets: exportedTargets,
		liveNodes:       liveNodes,
		gpuPodsByNode:   gpuPodsByNode,
		podCacheErr:     podCacheErr,
		cache:           cache,
		target:          target,
		opts:            opts,
		targetPodUIDs:   targetPodUIDs,
		nowUnix:         now.Unix(),
		migCoveredTS:    map[migCoverageKey]map[int64]bool{},
	}

	var out []GPUDeviceTelemetry
	schemasUsed := map[GPUTelemetrySchema]bool{}
	var computeWithheld, fbUsedWithheld bool
	for _, k := range keys {
		obs := devicesByKey[k]
		effectiveObs := obs
		parentCardHasMIG := false
		if !obs.isMIG() {
			parentCardHasMIG = migObservedByParent[obs.parentID()]
			effectiveObs = dropObservationTimestamps(obs, nctx.migCoveredTS)
		}
		dev, devSchemas, compW, fbW, keep := nctx.buildDevice(effectiveObs, len(observedPhysicalKeysByNode[obs.node]), parentCardHasMIG)
		computeWithheld = computeWithheld || compW
		fbUsedWithheld = fbUsedWithheld || fbW
		if !keep {
			continue
		}
		for sc := range devSchemas {
			if sc != "" && sc != GPUSchemaNone {
				schemasUsed[sc] = true
			}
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
		if out[i].MIGComputeInstanceID != out[j].MIGComputeInstanceID {
			return compareNumericString(out[i].MIGComputeInstanceID, out[j].MIGComputeInstanceID) < 0
		}
		return out[i].UUID < out[j].UUID
	})

	return out, resolveAggregateSchema(schemasUsed), computeWithheld, fbUsedWithheld
}

func dropObservationTimestamps(obs *rawDeviceObservation, covered map[migCoverageKey]map[int64]bool) *rawDeviceObservation {
	parentID := obs.parentID()
	hasAny := false
	for metric := range obs.byMetric {
		if kind, ok := dcgmMetricKindByName[metric]; ok && len(covered[migCoverageKey{parentID, kind}]) > 0 {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return obs
	}
	cp := *obs
	cp.byMetric = make(map[string][]prom.Series, len(obs.byMetric))
	for metric, seriesList := range obs.byMetric {
		kind, ok := dcgmMetricKindByName[metric]
		suppress := covered[migCoverageKey{parentID, kind}]
		if !ok || len(suppress) == 0 {
			cp.byMetric[metric] = seriesList
			continue
		}
		var kept []prom.Series
		for _, s := range seriesList {
			var pts []prom.DataPoint
			for _, dp := range s.DataPoints {
				if !suppress[dp.Timestamp] {
					pts = append(pts, dp)
				}
			}
			if len(pts) > 0 {
				sCopy := s
				sCopy.DataPoints = pts
				kept = append(kept, sCopy)
			}
		}
		if len(kept) > 0 {
			cp.byMetric[metric] = kept
		}
	}
	return &cp
}

func recordMIGCoverage(dst map[migCoverageKey]map[int64]bool, parentID string, samples []GPUSamplePoint) {
	mark := func(kind dcgmMetricKind, ts int64) {
		key := migCoverageKey{parentID, kind}
		tsMap := dst[key]
		if tsMap == nil {
			tsMap = map[int64]bool{}
			dst[key] = tsMap
		}
		tsMap[ts] = true
	}
	for _, sp := range samples {
		if sp.ComputePercent != nil {
			mark(dcgmKindCompute, sp.Timestamp)
		}
		if sp.FBUsedBytes != nil {
			mark(dcgmKindFBUsed, sp.Timestamp)
		}
		if sp.FBFreeBytes != nil {
			mark(dcgmKindFBFree, sp.Timestamp)
		}
	}
}

func (c *gpuNormalizeCtx) buildDevice(
	obs *rawDeviceObservation,
	observedPhysicalOnNode int,
	parentCardHasMIG bool,
) (GPUDeviceTelemetry, map[GPUTelemetrySchema]bool, bool, bool, bool) {
	// Detect co-resident pods and vgpu virtual-GPU markers on the raw device
	// series before any workload filtering so sharing detection sees every pod
	// sharing this device.
	rawMultiPodSameTS, rawHasVGPULabel, rawObservedPods := inspectRawDevicePods(obs, c.exportedTargets, c.cache)

	sharingMode, physicalCount, sharedPhysical, isMIGSlice := detectDeviceSharingMode(
		obs, rawMultiPodSameTS, rawHasVGPULabel, rawObservedPods, c.cache, c.gpuPodsByNode, c.podCacheErr,
		observedPhysicalOnNode, parentCardHasMIG,
	)

	// For workload scope, filter series/points against target Pod membership,
	// UID, and creation time BEFORE merging compute and framebuffer timelines so
	// an earlier Pod incarnation can never bleed into a recreated Pod's readings
	// and a workload request can never return another tenant's GPU on a shared node.
	effectiveObs := obs
	if c.target.Scope == GPUTargetScopeWorkload {
		if c.opts.history != nil {
			effectiveObs = filterObservationForHistory(obs, c.target.Namespace, c.exportedTargets, c.cache)
		} else {
			effectiveObs = filterObservationForWorkload(obs, c.target, c.opts.podScope, c.targetPodUIDs, c.exportedTargets, c.liveNodes, c.cache)
		}
	}

	computePts, computeWithheld := selectWinningCompute(effectiveObs, c.exportedTargets, c.cache, sharedPhysical)
	fbUsedPts, fbFreePts, fbUsedWithheld := selectWinningFB(effectiveObs, c.exportedTargets, c.cache, sharedPhysical)

	if len(computePts) == 0 && len(fbUsedPts) == 0 && len(fbFreePts) == 0 {
		return GPUDeviceTelemetry{}, nil, computeWithheld, fbUsedWithheld, false
	}

	dev := GPUDeviceTelemetry{
		Node:                 obs.node,
		GPU:                  obs.gpu,
		Device:               obs.device,
		UUID:                 obs.uuid,
		ModelName:            obs.modelName,
		MIGInstanceID:        obs.migInstanceID,
		MIGComputeInstanceID: obs.migComputeInstanceID,
		MIGProfile:           obs.migProfile,
		Sharing:              sharingMode,
		Provenance:           GPUProvenanceDeviceOnly,
		ReadingScope:         GPUReadingScopeDevice,
	}

	// Merge timeline across winning compute + FB used/free metrics without
	// double-summing.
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
	var hasPreviousPod, hasCurrentPod bool
	distinctUIDSet := map[string]bool{}
	devSchemas := map[GPUTelemetrySchema]bool{}
	samples := make([]GPUSamplePoint, 0, len(timestamps))
	checkPodRBAC := (c.target.Scope == GPUTargetScopeNode || c.target.Scope == GPUTargetScopeCluster) && c.opts.canReadPod != nil

	for _, ts := range timestamps {
		sp := GPUSamplePoint{
			Timestamp: ts,
		}
		var attr sampleAttribution
		var hasAttr bool
		if cp, ok := computePts[ts]; ok {
			v := cp.value
			sp.ComputePercent = &v
			attr, hasAttr = cp.attr, true
			if cp.spec != nil {
				devSchemas[cp.spec.schema] = true
			}
		}
		if up, ok := fbUsedPts[ts]; ok {
			if !hasAttr || sharedPhysical || attributionsCompatible(attr, up.attr) {
				v := up.value
				sp.FBUsedBytes = &v
				if c.opts.useRange {
					devSchemas[up.schema] = true
				}
				if !hasAttr {
					attr, hasAttr = up.attr, true
				}
			}
		}
		if fp, ok := fbFreePts[ts]; ok {
			if !hasAttr || sharedPhysical || attributionsCompatible(attr, fp.attr) {
				v := fp.value
				sp.FBFreeBytes = &v
				if c.opts.useRange {
					devSchemas[fp.schema] = true
				}
				if !hasAttr {
					attr, hasAttr = fp.attr, true
				}
			}
		}

		if c.opts.perSample {
			prov := GPUProvenanceDeviceOnly
			if hasAttr && !sharedPhysical {
				if p, mismatch := classifyAttribution(attr, obs.node, c.liveNodes, c.cache); !mismatch {
					prov = p
				}
			}
			dev.attributed = append(dev.attributed, gpuAttributedSample{
				timestamp: ts, computePercent: sp.ComputePercent, fbUsedBytes: sp.FBUsedBytes, attr: attr, provenance: prov,
			})
		}
		if hasAttr {
			latestAttr = attr
			hasLatestAttr = true
			if c.opts.history != nil {
				if c.isCurrentPod(attr, ts) {
					hasCurrentPod = true
				} else {
					hasPreviousPod = true
				}
			}
			if !sharedPhysical && attr.podUID != "" {
				if checkPodRBAC && (attr.namespace == "" || !c.opts.canReadPod(attr.namespace)) {
					dev.PodAccessWithheld = true
				} else {
					distinctUIDSet[attr.podUID] = true
				}
			}
		}
		samples = append(samples, sp)
	}

	var latestComputeTS int64
	if len(computePts) > 0 {
		latestComputeTS = maxMapKey(computePts)
		latest := computePts[latestComputeTS]
		v := latest.value
		dev.ComputePercent = &v
		if latest.spec != nil {
			dev.ComputeMetricFamily = latest.spec.family
			devSchemas[latest.spec.schema] = true
		}
		// Keep summary attribution aligned with the summarized compute reading so
		// a later framebuffer sample from a different Pod cannot misattribute it.
		latestAttr = latest.attr
		hasLatestAttr = true
		for i := range samples {
			if pt, ok := computePts[samples[i].Timestamp]; ok && pt.spec != nil && pt.spec.family != dev.ComputeMetricFamily {
				samples[i].ComputeMetricFamily = pt.spec.family
			}
		}
	}
	// Node labels describe sharing now, not when a replaced Pod ran.
	if hasPreviousPod {
		switch dev.Sharing {
		case accelerators.SharingExclusive, accelerators.SharingMIG:
			dev.Sharing = accelerators.SharingUnknown
			dev.SharingUnknownFromPreviousPods = true
		case accelerators.SharingUnknown:
			dev.SharingUnknownFromPreviousPods = !hasCurrentPod && !sharedPhysical
		}
	}

	// On non-shared devices with a Pod-attributed summary, keep summarized
	// framebuffer values consistent with that Pod so another Pod's later FB
	// reading cannot be reported under the summarized Pod's identity.
	summaryFBUsedPts := fbUsedPts
	summaryFBFreePts := fbFreePts
	if !sharedPhysical && hasLatestAttr && latestAttr.pod != "" {
		summaryFBUsedPts = filterCompatiblePoints(fbUsedPts, latestAttr)
		summaryFBFreePts = filterCompatiblePoints(fbFreePts, latestAttr)
	}
	if len(summaryFBUsedPts) > 0 {
		latestTS := maxMapKey(summaryFBUsedPts)
		pt := summaryFBUsedPts[latestTS]
		v := pt.value
		dev.FBUsedBytes = &v
		devSchemas[pt.schema] = true
	}
	if len(summaryFBFreePts) > 0 {
		latestTS := maxMapKey(summaryFBFreePts)
		pt := summaryFBFreePts[latestTS]
		v := pt.value
		dev.FBFreeBytes = &v
		devSchemas[pt.schema] = true
	}
	if len(summaryFBUsedPts) > 0 && len(summaryFBFreePts) > 0 {
		var bestTS int64
		hasPair := false
		for ts, usedPt := range summaryFBUsedPts {
			freePt, ok := summaryFBFreePts[ts]
			if !ok {
				continue
			}
			// Never sum pod-attributed FB_USED with unattributed whole-GPU FB_FREE
			// on a shared physical GPU.
			if sharedPhysical && usedPt.attr.pod != "" && freePt.attr.pod == "" {
				continue
			}
			if !sharedPhysical && !attributionsCompatible(usedPt.attr, freePt.attr) {
				continue
			}
			if !hasPair || ts > bestTS {
				bestTS = ts
				hasPair = true
			}
		}
		if hasPair {
			total := summaryFBUsedPts[bestTS].value + summaryFBFreePts[bestTS].value
			dev.FBTotalBytes = &total
			devSchemas[summaryFBUsedPts[bestTS].schema] = true
			devSchemas[summaryFBFreePts[bestTS].schema] = true
		}
	}

	// Attribution & sharing honesty on latest device summary.
	latestUnauthorized := checkPodRBAC && hasLatestAttr &&
		(latestAttr.pod != "" || latestAttr.namespace != "" || latestAttr.podUID != "") &&
		(latestAttr.namespace == "" || !c.opts.canReadPod(latestAttr.namespace))
	if sharedPhysical {
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		if c.target.Scope == GPUTargetScopeWorkload && !c.opts.canReadNode {
			// Callers without cluster-scoped `get nodes` must not learn hidden
			// other-tenant Pod counts from node-wide inventory on shared GPUs.
			dev.CoResidentPods, _ = collectObservedCoResidentPods(rawObservedPods, c.opts.canReadPod)
			dev.CoResidentWithheld = 0
		} else if physicalCount == 1 && !isMIGSlice && len(c.gpuPodsByNode[obs.node]) > 0 {
			dev.CoResidentPods, dev.CoResidentWithheld = collectCoResidentPodsFromList(c.gpuPodsByNode[obs.node], c.opts.canReadPod)
		} else {
			dev.CoResidentPods, dev.CoResidentWithheld = collectObservedCoResidentPods(rawObservedPods, c.opts.canReadPod)
		}
	} else if latestUnauthorized {
		dev.PodAccessWithheld = true
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		dev.DistinctPodUIDs = nil
	} else if hasLatestAttr {
		prov, mismatch := classifyAttribution(latestAttr, obs.node, c.liveNodes, c.cache)
		dev.Provenance = prov
		dev.AttributionMismatch = mismatch
		if prov != GPUProvenanceDeviceOnly && !mismatch {
			dev.Pod = &GPUPodRef{
				Namespace: latestAttr.namespace,
				Name:      latestAttr.pod,
				UID:       latestAttr.podUID,
			}
			dev.ReadingScope = GPUReadingScopePod
		}
	}

	// Final workload target guard on non-shared devices.
	if c.target.Scope == GPUTargetScopeWorkload && c.opts.history == nil && !sharedPhysical {
		if dev.AttributionMismatch {
			return GPUDeviceTelemetry{}, nil, computeWithheld, fbUsedWithheld, false
		}
		if dev.Pod == nil || dev.Pod.Namespace != c.target.Namespace {
			return GPUDeviceTelemetry{}, nil, computeWithheld, fbUsedWithheld, false
		}
		if expectedUID := c.targetPodUIDs[dev.Pod.Name]; expectedUID != "" && dev.Pod.UID != "" && dev.Pod.UID != expectedUID {
			return GPUDeviceTelemetry{}, nil, computeWithheld, fbUsedWithheld, false
		}
	}

	// Sample metadata & freshness (always evaluated against real wall-clock now,
	// never against a coarse step-truncated range end). LastSampleTimestamp
	// reflects the latest merged compute/FB timestamp, while SampleAgeSeconds
	// and Fresh track the displayed compute reading when ComputePercent != nil
	// so a newer FB sample cannot mark stale compute utilization as fresh.
	dev.FirstSampleTimestamp = timestamps[0]
	dev.LastSampleTimestamp = timestamps[len(timestamps)-1]
	freshnessTS := dev.LastSampleTimestamp
	if dev.ComputePercent != nil {
		freshnessTS = latestComputeTS
	}
	age := float64(c.nowUnix - freshnessTS)
	if age < 0 {
		age = 0
	}
	dev.SampleAgeSeconds = age
	dev.Fresh = age <= gpuMaxFreshSampleAge.Seconds()
	dev.SampleCount = len(timestamps)
	dev.MaxSampleGapSeconds = computeMaxSampleGap(timestamps, c.opts)
	if len(distinctUIDSet) > 0 && !sharedPhysical {
		uids := make([]string, 0, len(distinctUIDSet))
		for u := range distinctUIDSet {
			uids = append(uids, u)
		}
		sort.Strings(uids)
		dev.DistinctPodUIDs = uids
	}
	if c.opts.useRange {
		dev.Samples = samples
	}

	// Enforce per-caller Pod namespace RBAC on Node & Cluster views so a user
	// with Node access cannot read Pod names from unauthorized namespaces.
	if checkPodRBAC {
		redactUnauthorizedPodAttribution(&dev, c.opts.canReadPod)
	}

	if obs.isMIG() {
		recordMIGCoverage(c.migCoveredTS, obs.parentID(), samples)
	}
	return dev, devSchemas, computeWithheld, fbUsedWithheld, true
}

// attributionsCompatible reports whether two sample attributions can belong to
// the same Pod (or when either side carries no Pod identity, such as a
// device-only framebuffer sample alongside a Pod-labeled compute sample).
func attributionsCompatible(a, b sampleAttribution) bool {
	if a.pod == "" || b.pod == "" {
		return true
	}
	if a.pod != b.pod || a.namespace != b.namespace {
		return false
	}
	if a.podUID != "" && b.podUID != "" && a.podUID != b.podUID {
		return false
	}
	return true
}

func filterCompatiblePoints(pts map[int64]normalizedIntPoint, target sampleAttribution) map[int64]normalizedIntPoint {
	out := make(map[int64]normalizedIntPoint, len(pts))
	for ts, pt := range pts {
		if attributionsCompatible(target, pt.attr) {
			out[ts] = pt
		}
	}
	return out
}

func inspectRawDevicePods(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache) (multiPodSameTS bool, hasVGPULabel bool, observed []GPUPodRef) {
	podsAtTS := map[int64]map[string]bool{}
	seenPods := map[string]GPUPodRef{}
	for _, spec := range dcgmMetrics {
		for _, s := range obs.byMetric[spec.name] {
			if strings.TrimSpace(s.Labels["vgpu"]) != "" {
				hasVGPULabel = true
			}
			attr := extractAttribution(s.Labels, exportedTargets, cache)
			if attr.pod == "" || attr.namespace == "" {
				continue
			}
			podKey := attr.namespace + "/" + attr.pod
			if existing, ok := seenPods[podKey]; !ok || (existing.UID == "" && attr.podUID != "") {
				seenPods[podKey] = GPUPodRef{Namespace: attr.namespace, Name: attr.pod, UID: attr.podUID}
			}
			if spec.kind != dcgmKindCompute {
				continue
			}
			for _, dp := range s.DataPoints {
				if _, ok := normalizeComputeValue(dp.Value, spec.scale); !ok {
					continue
				}
				if podsAtTS[dp.Timestamp] == nil {
					podsAtTS[dp.Timestamp] = map[string]bool{}
				}
				podsAtTS[dp.Timestamp][podKey] = true
				if len(podsAtTS[dp.Timestamp]) > 1 {
					multiPodSameTS = true
				}
			}
		}
	}
	observed = make([]GPUPodRef, 0, len(seenPods))
	for _, ref := range seenPods {
		observed = append(observed, ref)
	}
	sort.Slice(observed, func(i, j int) bool {
		if observed[i].Namespace != observed[j].Namespace {
			return observed[i].Namespace < observed[j].Namespace
		}
		return observed[i].Name < observed[j].Name
	})
	return multiPodSameTS, hasVGPULabel, observed
}

func filterObservationForWorkload(
	obs *rawDeviceObservation,
	target GPUTarget,
	podScope *PodScope,
	targetPodUIDs map[string]string,
	exportedTargets map[string]bool,
	liveNodes map[string]bool,
	cache *k8s.ResourceCache,
) *rawDeviceObservation {
	allowedPods := map[string]bool{}
	var createdByPod map[string]time.Time
	if podScope != nil {
		for _, name := range podScope.CurrentPods {
			allowedPods[name] = true
		}
		createdByPod = podScope.Created
	}
	filtered := *obs
	filtered.byMetric = map[string][]prom.Series{}
	for metricName, seriesList := range obs.byMetric {
		var kept []prom.Series
		for _, s := range seriesList {
			attr := extractAttribution(s.Labels, exportedTargets, cache)
			if attr.namespace != target.Namespace || !allowedPods[attr.pod] {
				continue
			}
			// Reject stale Pod incarnations and known live Node placement
			// conflicts before selecting/merging points (covers shared and
			// unshared devices alike).
			var livePod *corev1.Pod
			if cache != nil && cache.Pods() != nil {
				if p, err := cache.Pods().Pods(attr.namespace).Get(attr.pod); err == nil && p != nil {
					livePod = p
				}
			}
			expectedUID := targetPodUIDs[attr.pod]
			if expectedUID == "" && livePod != nil {
				expectedUID = string(livePod.UID)
			}
			if attr.podUID != "" && expectedUID != "" && attr.podUID != expectedUID {
				continue
			}
			if livePod != nil && obs.node != "" && liveNodes[obs.node] && livePod.Spec.NodeName != "" && livePod.Spec.NodeName != obs.node {
				continue
			}
			// For UID-less series, drop samples strictly before the current Pod's
			// creation timestamp so pre-recreation metrics do not bleed in.
			if attr.podUID == "" && createdByPod != nil {
				if created := createdByPod[attr.pod]; !created.IsZero() {
					minTS := created.Unix()
					var pts []prom.DataPoint
					for _, dp := range s.DataPoints {
						if dp.Timestamp >= minTS {
							pts = append(pts, dp)
						}
					}
					if len(pts) == 0 {
						continue
					}
					cp := s
					cp.DataPoints = pts
					kept = append(kept, cp)
					continue
				}
			}
			kept = append(kept, s)
		}
		if len(kept) > 0 {
			filtered.byMetric[metricName] = kept
		}
	}
	return &filtered
}

// filterObservationForHistory drops only readings that name no workload Pod
// (the exporter's own labels): the ownership join already chose the rest.
func filterObservationForHistory(obs *rawDeviceObservation, namespace string, exportedTargets map[string]bool, cache *k8s.ResourceCache) *rawDeviceObservation {
	filtered := *obs
	filtered.byMetric = map[string][]prom.Series{}
	for metric, seriesList := range obs.byMetric {
		for _, s := range seriesList {
			if attr := extractAttribution(s.Labels, exportedTargets, cache); attr.pod != "" && attr.namespace == namespace {
				filtered.byMetric[metric] = append(filtered.byMetric[metric], s)
			}
		}
	}
	return &filtered
}

// isCurrentPod reports whether a reading at ts belongs to a Pod the workload
// controls now, not to a replaced one or an earlier Pod of the same name.
func (c *gpuNormalizeCtx) isCurrentPod(attr sampleAttribution, ts int64) bool {
	scope := c.opts.podScope
	if scope == nil || !slices.Contains(scope.CurrentPods, attr.pod) {
		return false
	}
	if uid := c.targetPodUIDs[attr.pod]; attr.podUID != "" && uid != "" {
		return attr.podUID == uid
	}
	created := scope.Created[attr.pod]
	return !created.IsZero() && ts >= created.Unix()
}

type normalizedFloatPoint struct {
	value float64
	attr  sampleAttribution
	spec  *dcgmMetricSpec
}

type normalizedIntPoint struct {
	value  int64
	attr   sampleAttribution
	schema GPUTelemetrySchema
}

// selectWinningCompute merges compute series in strict metric-preference order
// per timestamp: GR_ENGINE_UTIL_RATIO > GR_ENGINE_ACTIVE > DEV_GPU_UTIL_RATIO >
// DEV_GPU_UTIL. Higher-preference metrics always win overlapping timestamps
// (zero double-summing), while lower-preference metrics fill timestamps before
// a mid-range exporter upgrade. The returned bool reports whether any dropped
// vgpu-labeled DEV_GPU_UTIL* timestamp had no surviving compute substitute.
func selectWinningCompute(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache, sharedPhysical bool) (map[int64]normalizedFloatPoint, bool) {
	merged := map[int64]normalizedFloatPoint{}
	droppedTS := map[int64]bool{}
	for i := range dcgmMetrics {
		spec := &dcgmMetrics[i]
		if spec.kind != dcgmKindCompute {
			continue
		}
		series := obs.byMetric[spec.name]
		if len(series) == 0 {
			continue
		}
		pts, dropped := normalizeComputeSeries(series, spec, exportedTargets, cache, sharedPhysical)
		for ts := range dropped {
			droppedTS[ts] = true
		}
		for ts, pt := range pts {
			if _, exists := merged[ts]; !exists {
				merged[ts] = pt
			}
		}
	}
	withheld := false
	for ts := range droppedTS {
		if _, covered := merged[ts]; !covered {
			withheld = true
			break
		}
	}
	return merged, withheld
}

// selectWinningFB prefers OpenMetrics *_BYTES over legacy MiB per timestamp,
// filling only timestamps absent from OpenMetrics (e.g., mid-range exporter upgrades).
// The returned bool reports whether any dropped vgpu-labeled FB_USED* timestamp
// had no surviving whole-device FB_USED substitute.
func selectWinningFB(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache, sharedPhysical bool) (map[int64]normalizedIntPoint, map[int64]normalizedIntPoint, bool) {
	used := map[int64]normalizedIntPoint{}
	free := map[int64]normalizedIntPoint{}
	droppedUsedTS := map[int64]bool{}

	mergeFB := func(dst map[int64]normalizedIntPoint, pts map[int64]normalizedIntPoint, dropped map[int64]bool, schema GPUTelemetrySchema) {
		for ts := range dropped {
			droppedUsedTS[ts] = true
		}
		for ts, pt := range pts {
			if _, exists := dst[ts]; !exists {
				pt.schema = schema
				dst[ts] = pt
			}
		}
	}

	for i := range dcgmMetrics {
		spec := &dcgmMetrics[i]
		if spec.kind != dcgmKindFBUsed && spec.kind != dcgmKindFBFree {
			continue
		}
		series := obs.byMetric[spec.name]
		if len(series) == 0 {
			continue
		}
		if spec.kind == dcgmKindFBUsed {
			pts, dropped := normalizeFBSeries(series, spec.scale, exportedTargets, cache, sharedPhysical, sharedPhysical)
			mergeFB(used, pts, dropped, spec.schema)
		} else {
			pts, _ := normalizeFBSeries(series, spec.scale, exportedTargets, cache, sharedPhysical, false)
			mergeFB(free, pts, nil, spec.schema)
		}
	}

	withheld := false
	for ts := range droppedUsedTS {
		if _, covered := used[ts]; !covered {
			withheld = true
			break
		}
	}
	return used, free, withheld
}

func normalizeComputeSeries(series []prom.Series, spec *dcgmMetricSpec, exportedTargets map[string]bool, cache *k8s.ResourceCache, sharedPhysical bool) (map[int64]normalizedFloatPoint, map[int64]bool) {
	type candidate struct {
		pt   normalizedFloatPoint
		rank string
	}
	byTS := map[int64]candidate{}
	excludeAmbiguousVGPU := sharedPhysical && (spec.name == dcgmMetricDevGPUUtil || spec.name == dcgmMetricDevGPUUtilRatio)
	var droppedTS map[int64]bool

	for _, s := range series {
		// Under KubernetesVirtualGPUs=true, dcgm-exporter attaches the vgpu
		// label to per-process DEV_GPU_UTIL* series and also to fallback copies
		// when process collection fails (never to unattributed whole-device
		// series). Exclude on vgpu itself even if relabeling stripped pod labels.
		if excludeAmbiguousVGPU && strings.TrimSpace(s.Labels["vgpu"]) != "" {
			for _, dp := range s.DataPoints {
				if !math.IsNaN(dp.Value) && !math.IsInf(dp.Value, 0) && dp.Value >= 0 {
					if droppedTS == nil {
						droppedTS = map[int64]bool{}
					}
					droppedTS[dp.Timestamp] = true
				}
			}
			continue
		}
		attr := extractAttribution(s.Labels, exportedTargets, cache)
		rank := seriesTieBreakRank(s.Labels, attr, sharedPhysical)
		for _, dp := range s.DataPoints {
			norm, ok := normalizeComputeValue(dp.Value, spec.scale)
			if !ok {
				continue
			}
			prev, exists := byTS[dp.Timestamp]
			if !exists || rank < prev.rank {
				byTS[dp.Timestamp] = candidate{
					pt:   normalizedFloatPoint{value: norm, attr: attr, spec: spec},
					rank: rank,
				}
			}
		}
	}

	out := make(map[int64]normalizedFloatPoint, len(byTS))
	for ts, c := range byTS {
		out[ts] = c.pt
	}
	return out, droppedTS
}

func normalizeFBSeries(series []prom.Series, scale float64, exportedTargets map[string]bool, cache *k8s.ResourceCache, preferUnattributed bool, excludeAmbiguousVGPU bool) (map[int64]normalizedIntPoint, map[int64]bool) {
	type candidate struct {
		pt   normalizedIntPoint
		rank string
	}
	byTS := map[int64]candidate{}
	var droppedTS map[int64]bool
	for _, s := range series {
		if excludeAmbiguousVGPU && strings.TrimSpace(s.Labels["vgpu"]) != "" {
			for _, dp := range s.DataPoints {
				if _, ok := normalizeFBValue(dp.Value, scale); ok {
					if droppedTS == nil {
						droppedTS = map[int64]bool{}
					}
					droppedTS[dp.Timestamp] = true
				}
			}
			continue
		}
		attr := extractAttribution(s.Labels, exportedTargets, cache)
		rank := seriesTieBreakRank(s.Labels, attr, preferUnattributed)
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
	return out, droppedTS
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

func scrapeTargetKey(lbls map[string]string) string {
	job := strings.TrimSpace(lbls["job"])
	inst := strings.TrimSpace(lbls["instance"])
	if job != "" || inst != "" {
		return "target:" + job + "\x00" + inst
	}
	if h := strings.TrimSpace(lbls["hostname"]); h != "" {
		return "host:" + h
	}
	if h := strings.TrimSpace(lbls["Hostname"]); h != "" {
		return "host:" + h
	}
	return "default"
}

// detectExportedPodTargets identifies per scrape target whether Prometheus
// renamed workload pod labels into exported_pod (honor_labels: false), without
// affecting other scrape jobs in the same store that use honor_labels: true.
func detectExportedPodTargets(rawByMetric map[string][]prom.Series) map[string]bool {
	out := map[string]bool{}
	for _, list := range rawByMetric {
		for _, s := range list {
			if strings.TrimSpace(s.Labels["exported_pod"]) != "" {
				out[scrapeTargetKey(s.Labels)] = true
			}
		}
	}
	return out
}

func extractAttribution(lbls map[string]string, exportedTargets map[string]bool, cache *k8s.ResourceCache) sampleAttribution {
	podUID := strings.TrimSpace(lbls["pod_uid"])
	exportedPod := strings.TrimSpace(lbls["exported_pod"])
	exportedNS := strings.TrimSpace(lbls["exported_namespace"])
	directPod := strings.TrimSpace(lbls["pod"])
	directNS := strings.TrimSpace(lbls["namespace"])

	var pod string
	if exportedPod != "" {
		pod = exportedPod
	} else if !exportedTargets[scrapeTargetKey(lbls)] && directPod != "" && !isDCGMExporterSelfPod(lbls, directNS, directPod, cache) {
		pod = directPod
	}

	if pod == "" {
		return sampleAttribution{}
	}

	var ns string
	if exportedNS != "" {
		ns = exportedNS
	} else if directNS != "" {
		ns = directNS
	}

	return sampleAttribution{
		namespace: ns,
		pod:       pod,
		podUID:    podUID,
	}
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

func classifyAttribution(attr sampleAttribution, deviceNode string, liveNodes map[string]bool, cache *k8s.ResourceCache) (provenance GPUAttributionProvenance, mismatch bool) {
	if attr.pod == "" || attr.namespace == "" {
		return GPUProvenanceDeviceOnly, false
	}
	if cache == nil || cache.Pods() == nil {
		// Without a live K8s Pod to verify pod_uid or placement against, stay label-only.
		return GPUProvenancePodLabelOnly, false
	}
	livePod, err := cache.Pods().Pods(attr.namespace).Get(attr.pod)
	if err != nil || livePod == nil {
		return GPUProvenancePodLabelOnly, false
	}
	if attr.podUID != "" && string(livePod.UID) != attr.podUID {
		return GPUProvenanceDeviceOnly, true
	}
	// Only enforce node agreement when deviceNode is a known live cluster Node;
	// legacy 2.x exporters without NODE_NAME emit the exporter Pod's hostname.
	// Checked even when pod_uid is absent so a known placement conflict never
	// degrades silently into pod_label_only.
	if deviceNode != "" && liveNodes[deviceNode] && livePod.Spec.NodeName != "" && livePod.Spec.NodeName != deviceNode {
		return GPUProvenanceDeviceOnly, true
	}
	if attr.podUID == "" {
		return GPUProvenancePodLabelOnly, false
	}
	return GPUProvenanceUIDVerified, false
}

func detectDeviceSharingMode(
	obs *rawDeviceObservation,
	multiPodSameTS bool,
	hasVGPULabel bool,
	rawObservedPods []GPUPodRef,
	cache *k8s.ResourceCache,
	gpuPodsByNode map[string][]*corev1.Pod,
	podCacheErr error,
	observedPhysicalOnNode int,
	parentCardHasMIG bool,
) (mode accelerators.SharingMode, physicalCount int, sharedPhysical bool, isMIGSlice bool) {
	hasDCGMMIGLabel := obs.isMIG()
	var node *corev1.Node
	if cache != nil && cache.Nodes() != nil && obs.node != "" {
		if n, err := cache.Nodes().Get(obs.node); err == nil {
			node = n
		}
	}
	if node == nil {
		// Even when Node metadata is unavailable, inspect any observed Pods we
		// can read so affirmative HAMi/KAI sharing signals still prevent
		// misattributing a shared card as exclusive.
		if observedHAMi, observedKAI := observedPodsSharingSignals(cache, "", rawObservedPods); observedHAMi {
			return accelerators.SharingHAMi, 0, true, hasDCGMMIGLabel || parentCardHasMIG
		} else if observedKAI || multiPodSameTS || hasVGPULabel || parentCardHasMIG {
			return accelerators.SharingUnknown, 0, true, hasDCGMMIGLabel || parentCardHasMIG
		}
		return accelerators.SharingUnknown, 0, false, hasDCGMMIGLabel
	}

	physicalCount = physicalGPUCountForNode(node)
	if physicalCount > 0 && observedPhysicalOnNode > physicalCount {
		physicalCount = 0
	}
	res := accelerators.ClassifyNodeGPUSharing(node, obs.migProfile, hasDCGMMIGLabel || parentCardHasMIG)
	mode = res.Mode
	sharedPhysical = res.Shared || parentCardHasMIG
	isMIGSlice = res.MIG || hasDCGMMIGLabel

	// Layer telemetry-only runtime facts on top of the canonical node classifier:
	// 1. Live HAMi / KAI Pod annotations/requests (when sharing metadata is Pod-only).
	// Skip when the node classifier already established sharing (so a stale
	// annotation never overwrites MPS/time-slicing/conflicting unknown) or for
	// identified MIG slices. On single-GPU nodes with a global Pod index, inspect
	// all GPU Pods on the node; also ALWAYS inspect observed Pods on this device
	// so namespace-scoped caches (where gpuPodsByNode is empty) and multi-GPU
	// nodes still detect affirmative HAMi/KAI sharing.
	if !sharedPhysical && !isMIGSlice {
		if physicalCount == 1 {
			for _, p := range gpuPodsByNode[node.Name] {
				if podHasHAMi(p) {
					return accelerators.SharingHAMi, physicalCount, true, isMIGSlice
				}
				if accelerators.PodHasKAISharing(p) {
					return accelerators.SharingUnknown, physicalCount, true, isMIGSlice
				}
			}
		}
		if observedHAMi, observedKAI := observedPodsSharingSignals(cache, node.Name, rawObservedPods); observedHAMi {
			return accelerators.SharingHAMi, physicalCount, true, isMIGSlice
		} else if observedKAI {
			return accelerators.SharingUnknown, physicalCount, true, isMIGSlice
		}
	}
	// 2. Multiple Pods observed on the same device at the same timestamp, or a
	// DCGM vgpu label (KubernetesVirtualGPUs=true), proves active sharing even
	// if node labels did not declare it, without asserting whether the
	// underlying mechanism is time-slicing, MPS, or something else.
	if (multiPodSameTS || hasVGPULabel) && !sharedPhysical {
		return accelerators.SharingUnknown, physicalCount, true, isMIGSlice
	}
	// 3. Unsynced or namespace-pinned Pod informer prevents verifying absence of
	// Pod-only sharing (e.g. HAMi), so do not assert SharingExclusive.
	if podCacheErr != nil && mode == accelerators.SharingExclusive {
		return accelerators.SharingUnknown, physicalCount, false, isMIGSlice
	}
	return mode, physicalCount, sharedPhysical, isMIGSlice
}

func observedPodsSharingSignals(cache *k8s.ResourceCache, nodeName string, rawObservedPods []GPUPodRef) (hasHAMi, hasKAI bool) {
	for _, ref := range rawObservedPods {
		if ref.Namespace == "" || ref.Name == "" {
			continue
		}
		// Recognize KAI reservation pods directly from DCGM pod/namespace labels
		// even when a namespace-scoped cache cannot read kai-resource-reservation.
		if accelerators.IsKAIReservationPodRef(ref.Namespace, ref.Name) {
			hasKAI = true
			continue
		}
		if cache == nil || cache.Pods() == nil {
			continue
		}
		p, err := cache.Pods().Pods(ref.Namespace).Get(ref.Name)
		if err != nil || p == nil {
			continue
		}
		if nodeName != "" && p.Spec.NodeName != nodeName {
			continue
		}
		if ref.UID != "" && string(p.UID) != ref.UID {
			continue
		}
		if podHasHAMi(p) {
			hasHAMi = true
		}
		if accelerators.PodHasKAISharing(p) {
			hasKAI = true
		}
	}
	return hasHAMi, hasKAI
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

func physicalGPUCountForNode(node *corev1.Node) int {
	count, exact, provable := accelerators.NodePhysicalGPUCount(node)
	if !provable || !exact || count <= 0 {
		return 0
	}
	return int(count)
}

func podRequestsAnyGPU(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if accelerators.HasFractionalGPURequest(pod) {
		return true
	}
	check := func(list corev1.ResourceList) bool {
		for k, q := range list {
			if q.IsZero() {
				continue
			}
			name := string(k)
			if name == "nvidia.com/gpu" || name == "nvidia.com/gpu.shared" || strings.HasPrefix(name, "nvidia.com/mig-") ||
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

var errPodListerUnavailable = errors.New("pod lister unavailable")

// indexGPUPods is indexGPUPodsByNode; tests count its calls.
var indexGPUPods = indexGPUPodsByNode

func indexGPUPodsByNode(cache *k8s.ResourceCache) (map[string][]*corev1.Pod, error) {
	if cache == nil || cache.Pods() == nil || !cache.KindCoversNamespace("pods", "") {
		return nil, errPodListerUnavailable
	}
	if synced, known := cache.InformerSynced("pods"); !known || !synced {
		return nil, errPodListerUnavailable
	}
	allPods, err := cache.Pods().List(labels.Everything())
	if err != nil {
		return nil, err
	}
	byNode := map[string][]*corev1.Pod{}
	for _, p := range allPods {
		if p.Spec.NodeName == "" {
			continue
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if podRequestsAnyGPU(p) {
			byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], p)
		}
	}
	for _, pods := range byNode {
		sort.Slice(pods, func(i, j int) bool {
			if pods[i].Namespace != pods[j].Namespace {
				return pods[i].Namespace < pods[j].Namespace
			}
			return pods[i].Name < pods[j].Name
		})
	}
	return byNode, nil
}

func collectCoResidentPodsFromList(pods []*corev1.Pod, canReadPod func(string) bool) (visible []GPUPodRef, withheld int) {
	for _, p := range pods {
		if p.Status.Phase != corev1.PodRunning {
			continue
		}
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

func collectObservedCoResidentPods(observed []GPUPodRef, canReadPod func(string) bool) (visible []GPUPodRef, withheld int) {
	for _, ref := range observed {
		if canReadPod != nil && !canReadPod(ref.Namespace) {
			withheld++
			continue
		}
		visible = append(visible, ref)
	}
	return visible, withheld
}

func redactUnauthorizedPodAttribution(dev *GPUDeviceTelemetry, canReadPod func(string) bool) {
	if dev.Pod != nil && !canReadPod(dev.Pod.Namespace) {
		dev.Pod = nil
		dev.PodAccessWithheld = true
		dev.AttributionMismatch = false
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		dev.DistinctPodUIDs = nil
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
	var first string
	for _, key := range dcgmNodeLabels {
		c := strings.TrimSpace(lbls[key])
		if c == "" {
			continue
		}
		if liveNodes[c] {
			return c
		}
		if first == "" {
			first = c
		}
	}
	if first != "" {
		return first
	}
	if inst := strings.TrimSpace(lbls["instance"]); inst != "" {
		if host, _, ok := strings.Cut(inst, ":"); ok && host != "" {
			return host
		}
		return inst
	}
	return ""
}

func extractGPUUUID(lbls map[string]string) string {
	if uuid := strings.TrimSpace(lbls["UUID"]); uuid != "" {
		return uuid
	}
	return strings.TrimSpace(lbls["uuid"])
}

func extractPhysicalGPUKey(lbls map[string]string) string {
	if uuid := extractGPUUUID(lbls); uuid != "" {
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

func seriesTieBreakRank(lbls map[string]string, attr sampleAttribution, preferUnattributed bool) string {
	// On unshared devices, prefer series carrying pod_uid, then pod attribution,
	// then unattributed. On shared physical GPUs (e.g. KubernetesVirtualGPUs=true,
	// which emits both an unattributed whole-GPU series and per-pod NVML process
	// series), invert precedence so the whole-device series wins over any single
	// sharing pod's partial measurement.
	prefix := "2"
	if preferUnattributed {
		if attr.pod == "" && attr.podUID == "" {
			prefix = "0"
		} else if attr.podUID != "" {
			prefix = "1"
		}
	} else {
		if attr.podUID != "" {
			prefix = "0"
		} else if attr.pod != "" {
			prefix = "1"
		}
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
	if len(timestamps) == 0 {
		return 0
	}
	var maxGap int64
	if opts.useRange && !opts.start.IsZero() {
		if lead := timestamps[0] - opts.start.Unix(); lead > maxGap {
			maxGap = lead
		}
	}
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
	hasOpenMetrics := used[GPUSchemaOpenMetrics]
	hasLegacy := used[GPUSchemaLegacy]
	switch {
	case hasOpenMetrics && hasLegacy:
		return GPUSchemaMixed
	case hasOpenMetrics:
		return GPUSchemaOpenMetrics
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

type gpuSummaryBucketKey struct {
	product             string
	sharing             accelerators.SharingMode
	migProfile          string
	measurementUnit     GPUMeasurementUnit
	computeMetricFamily GPUMetricFamily
}

// SummarizeClusterGPUTelemetry projects an instant cluster GPUTelemetryResponse
// into a bounded O(buckets) GPUClusterSummaryResponse keyed by
// (product, sharing, migProfile, measurementUnit, computeMetricFamily).
func SummarizeClusterGPUTelemetry(resp GPUTelemetryResponse) GPUClusterSummaryResponse {
	out := GPUClusterSummaryResponse{
		Status:       resp.Status,
		Reason:       resp.Reason,
		Error:        resp.Error,
		Schema:       resp.Schema,
		ClusterScope: resp.ClusterScope,
		EvaluatedAt:  resp.EvaluatedAt,
		Buckets:      []GPUTelemetryBucket{},
	}
	if resp.Status != GPUTelemetryAvailable {
		return out
	}
	if resp.ObservedPhysicalDeviceCount != nil {
		n := *resp.ObservedPhysicalDeviceCount
		out.ObservedPhysicalDeviceCount = &n
	}
	// A MIG-partitioned card's parent row can retain a metric its slices lack;
	// exclude parent rows when any MIG slice/compute-instance exists for the same card.
	partitioned := map[string]bool{}
	for _, d := range resp.Devices {
		if id := physicalGPUIdentity(d); id != "" && gpuDeviceMeasurementUnit(d) != GPUMeasurementUnitPhysicalGPU {
			partitioned[d.Node+"\x00"+id] = true
		}
	}
	byKey := make(map[gpuSummaryBucketKey]*GPUTelemetryBucket)
	for _, d := range resp.Devices {
		unit := gpuDeviceMeasurementUnit(d)
		if unit == GPUMeasurementUnitPhysicalGPU && partitioned[d.Node+"\x00"+physicalGPUIdentity(d)] {
			continue
		}
		out.TotalDevices++
		key := gpuSummaryBucketKey{
			product:             accelerators.HumanizeProductName(d.ModelName),
			sharing:             d.Sharing,
			migProfile:          strings.TrimSpace(d.MIGProfile),
			measurementUnit:     unit,
			computeMetricFamily: d.ComputeMetricFamily,
		}
		b, ok := byKey[key]
		if !ok {
			b = &GPUTelemetryBucket{
				Product:             key.product,
				Sharing:             key.sharing,
				MIGProfile:          key.migProfile,
				MeasurementUnit:     key.measurementUnit,
				ComputeMetricFamily: key.computeMetricFamily,
			}
			byKey[key] = b
		}
		b.ObservedCount++
		if d.Fresh {
			out.FreshDevices++
			if d.ComputePercent != nil && !math.IsNaN(*d.ComputePercent) && !math.IsInf(*d.ComputePercent, 0) {
				b.FreshComputeCount++
				b.ComputePercentSum += *d.ComputePercent
			}
			if d.FBUsedBytes != nil && d.FBTotalBytes != nil && *d.FBTotalBytes > 0 {
				b.FBUsedBytes += *d.FBUsedBytes
				b.FBTotalBytes += *d.FBTotalBytes
				b.FBMeasuredCount++
			}
		} else {
			out.StaleDevices++
			b.StaleCount++
		}
		if d.ReadingScope == GPUReadingScopePod {
			b.PodScopedCount++
		} else {
			b.DeviceScopedCount++
		}
		if d.PodAccessWithheld {
			out.PodAccessWithheldCount++
		}
	}
	if len(byKey) == 0 {
		return out
	}
	buckets := make([]GPUTelemetryBucket, 0, len(byKey))
	for _, b := range byKey {
		buckets = append(buckets, *b)
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].Product != buckets[j].Product {
			return buckets[i].Product < buckets[j].Product
		}
		if buckets[i].Sharing != buckets[j].Sharing {
			return buckets[i].Sharing < buckets[j].Sharing
		}
		if buckets[i].MIGProfile != buckets[j].MIGProfile {
			return buckets[i].MIGProfile < buckets[j].MIGProfile
		}
		if buckets[i].MeasurementUnit != buckets[j].MeasurementUnit {
			return buckets[i].MeasurementUnit < buckets[j].MeasurementUnit
		}
		return buckets[i].ComputeMetricFamily < buckets[j].ComputeMetricFamily
	})
	out.Buckets = buckets
	return out
}
