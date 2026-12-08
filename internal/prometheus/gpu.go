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
	"github.com/skyhook-io/radar/pkg/prom"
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
	// GPUTelemetryScopeDeniedOrUnprovable means either the caller lacks RBAC or
	// cache namespace coverage (HTTP 403, error populated) or ResolveChartScope
	// withheld data because cluster identity could not be proven (HTTP 200,
	// clusterScope populated).
	GPUTelemetryScopeDeniedOrUnprovable GPUTelemetryState = "scope_denied_or_unprovable"
	// GPUTelemetryExporterAbsent means Prometheus was reachable and passed
	// cluster-scope checks, but the scoped presence probe found zero DCGM_FI_*
	// series (capped at 1h lookback for the wildcard fallback on range reads).
	GPUTelemetryExporterAbsent GPUTelemetryState = "exporter_absent"
	// GPUTelemetryNoSeriesForTarget means DCGM_FI_* series exist in the store,
	// but no usable curated measurements matched this target (including a
	// workload with zero current Pods or an exporter missing all 8 curated metrics).
	GPUTelemetryNoSeriesForTarget GPUTelemetryState = "no_series_for_target"
)

// GPUTelemetrySchema identifies which DCGM Exporter metric convention produced
// the winning readings. v4.9+/4.10+ uses OpenMetrics _RATIO / _BYTES suffixes
// and lowercase hostname; legacy 2.x–4.8 uses percent (or 0–1 GR_ENGINE_ACTIVE)
// and MiB counters.
type GPUTelemetrySchema string

const (
	// GPUSchemaV410 represents DCGM Exporter v4.9+/4.10+ OpenMetrics naming (_RATIO / _BYTES).
	GPUSchemaV410 GPUTelemetrySchema = "v4.10"
	// GPUSchemaLegacy represents DCGM Exporter 2.x–4.8 naming (GR_ENGINE_ACTIVE, DEV_GPU_UTIL, MiB FB).
	GPUSchemaLegacy GPUTelemetrySchema = "legacy"
	// GPUSchemaMixed means both v4.10 and legacy schemas contributed winning points across devices or a range upgrade.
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
	// GPUProvenanceNameMatched means the series carried a namespace/pod label
	// without pod_uid verification (either pod_uid was absent or the Pod was not
	// in the local cache).
	GPUProvenanceNameMatched GPUAttributionProvenance = "name_matched"
	// GPUProvenanceDeviceOnly means no usable Pod attribution is exposed: the
	// GPU is unassigned, pod_uid mismatched, the device is shared (device-scoped),
	// or attribution was redacted (in which case PodAccessWithheld is true).
	GPUProvenanceDeviceOnly GPUAttributionProvenance = "device_only"
)

// GPUSharingMode classifies how a physical GPU is partitioned or shared at read
// time based on DCGM labels, Node labels/capacity, and running Pod inventory.
type GPUSharingMode string

const (
	// GPUSharingExclusive means Node and Pod inventory were checked and no
	// sharing or oversubscription signal was detected at read time.
	GPUSharingExclusive GPUSharingMode = "exclusive"
	// GPUSharingMIG means NVIDIA Multi-Instance GPU partitioning (either per-slice
	// GPU_I_ID/GPU_CI_ID labels or all-MIG Node capacity).
	GPUSharingMIG GPUSharingMode = "mig"
	// GPUSharingTimeSliced means NVIDIA time-slicing (explicit sharing-strategy,
	// -SHARED product suffix, replicas > 1, virtual capacity > physical count,
	// multi-Pod same-timestamp series, or running GPU request oversubscription).
	GPUSharingTimeSliced GPUSharingMode = "time_sliced"
	// GPUSharingHAMi means HAMi virtual GPU sharing (Node/Pod resources or hami.io/* metadata).
	GPUSharingHAMi GPUSharingMode = "hami"
	// GPUSharingUnknown means sharing could not be verified (missing Node or Pod
	// inventory, invalid replicas label, or unrecognized sharing-strategy such as MPS).
	GPUSharingUnknown GPUSharingMode = "unknown"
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
	gpuMaxFreshSampleAge         = 5 * time.Minute
	gpuPresenceMaxWindow         = 24 * time.Hour
	gpuWildcardPresenceMaxWindow = time.Hour
	gpuPodBatchSize              = 50
	gpuMaxBatchQueryBytes        = 4096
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

// GPULabelDetection records which Kubernetes Pod/namespace label keys were
// selected for the device's latest attributed sample (accounting for per-target
// honor_labels: true vs false).
type GPULabelDetection struct {
	// PodLabel is "exported_pod" or "pod" when a workload Pod label was selected; omitted otherwise.
	PodLabel string `json:"podLabel,omitempty"`
	// NamespaceLabel is "exported_namespace" or "namespace" when a Pod label was selected; omitted otherwise.
	NamespaceLabel string `json:"namespaceLabel,omitempty"`
	// HasPodUIDLabel reports whether a non-empty pod_uid label was present on the latest selected source series.
	HasPodUIDLabel bool `json:"hasPodUidLabel"`
}

// GPUSamplePoint is one timestamped observation on a GPU device (returned only
// on range requests). Compute and framebuffer values at the same Unix-second
// timestamp are merged; when compute is present it supplies the point's
// attribution, falling back to framebuffer attribution otherwise.
type GPUSamplePoint struct {
	// Timestamp is the Prometheus evaluation timestamp in Unix seconds.
	Timestamp      int64    `json:"timestamp"`
	ComputePercent *float64 `json:"computePercent,omitempty"`
	FBUsedBytes    *int64   `json:"fbUsedBytes,omitempty"`
	FBFreeBytes    *int64   `json:"fbFreeBytes,omitempty"`
	Pod            string   `json:"pod,omitempty"`
	Namespace      string   `json:"namespace,omitempty"`
	PodUID         string   `json:"podUid,omitempty"`
	// Provenance is evaluated against the current live cached Pod; earlier
	// incarnations whose UID differs from the live Pod become device_only here
	// while remaining visible in DistinctPodUIDs when authorized.
	Provenance GPUAttributionProvenance `json:"provenance"`
}

// GPUDeviceTelemetry is the normalized telemetry, attribution provenance, and
// sharing honesty record for one observed physical GPU, MIG GPU instance, or
// MIG compute instance.
//
// Latest-sample fields: ComputePercent, ComputeMetricFamily, ComputeMetricName,
// FBUsedBytes, FBFreeBytes, FBTotalBytes, Labels, Pod, Provenance, PodUIDMismatch.
// Window-level fields: ComputeSchema, FBSchema, FirstSampleTimestamp,
// LastSampleTimestamp, SampleCount, MaxSampleGapSeconds, DistinctPodUIDs, Samples.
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

	// SharingMode is classified at read time from DCGM labels, Node metadata, and running Pods.
	SharingMode  GPUSharingMode  `json:"sharingMode"`
	ReadingScope GPUReadingScope `json:"readingScope"`
	// DeviceScopeOnly is true when sharing forces physical-device-only semantics
	// (time_sliced, hami, or an explicit unrecognized sharing-strategy such as mps).
	DeviceScopeOnly bool `json:"deviceScopeOnly,omitempty"`
	// SharingNotice is optional operator-facing text explaining sharing or unknown-mode caveats.
	SharingNotice string `json:"sharingNotice,omitempty"`

	Provenance GPUAttributionProvenance `json:"provenance"`
	Labels     GPULabelDetection        `json:"labels"`
	// Pod is the latest sample's attributed Pod when visible and not device-scoped.
	Pod *GPUPodRef `json:"pod,omitempty"`
	// PodAccessWithheld is true when any Pod identity or UID on this device was
	// redacted due to caller RBAC or cache namespace pin.
	PodAccessWithheld bool `json:"podAccessWithheld,omitempty"`
	// PodUIDMismatch is true when the latest sample's pod_uid disagreed with the
	// live cached Pod UID or live Node placement.
	PodUIDMismatch bool `json:"podUidMismatch,omitempty"`
	// CoResidentPods lists visible co-resident GPU Pods on shared physical GPUs:
	// Running GPU Pods on inferred 1-GPU nodes, or series-observed Pods on multi-GPU nodes.
	CoResidentPods     []GPUPodRef `json:"coResidentPods,omitempty"`
	CoResidentWithheld int         `json:"coResidentWithheld,omitempty"`

	// ComputePercent is the latest valid compute utilization (0–100%). A pointer
	// keeps fresh measured 0% distinct from missing/NaN data. Check Fresh and
	// Samples for historical range windows.
	ComputePercent      *float64        `json:"computePercent,omitempty"`
	ComputeMetricFamily GPUMetricFamily `json:"computeMetricFamily,omitempty"`
	ComputeMetricName   string          `json:"computeMetricName,omitempty"`
	// ComputeSchema aggregates all schemas that supplied winning compute points across the window.
	ComputeSchema GPUTelemetrySchema `json:"computeSchema,omitempty"`

	// FBUsedBytes and FBFreeBytes are the latest valid framebuffer readings in bytes.
	FBUsedBytes *int64 `json:"fbUsedBytes,omitempty"`
	FBFreeBytes *int64 `json:"fbFreeBytes,omitempty"`
	// FBTotalBytes is used + free from the latest timestamp where both were observed
	// (usable VRAM; excludes driver-reserved FB_RESERVED memory).
	FBTotalBytes *int64 `json:"fbTotalBytes,omitempty"`
	// FBSchema aggregates all schemas that supplied winning framebuffer points across the window.
	FBSchema GPUTelemetrySchema `json:"fbSchema,omitempty"`

	// LastSampleTimestamp and FirstSampleTimestamp are Unix-second bounds of the
	// merged compute/framebuffer timeline for this device.
	LastSampleTimestamp  int64 `json:"lastSampleTimestamp"`
	FirstSampleTimestamp int64 `json:"firstSampleTimestamp,omitempty"`
	// SampleAgeSeconds is wall-clock EvaluatedAt minus LastSampleTimestamp (>= 0).
	// On instant queries Prometheus returns the evaluation timestamp within its 5m lookback delta.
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
}

// GPUTelemetryResponse is the curated response returned by GPU telemetry routes.
// Callers must inspect Status before interpreting Devices or counts; non-available
// responses carry Schema="none" and Devices=[].
type GPUTelemetryResponse struct {
	Status GPUTelemetryState `json:"status"`
	// Reason is human-readable presentation context for non-available states.
	Reason string `json:"reason,omitempty"`
	// Error mirrors Reason on typed HTTP >= 400 responses so generic error handlers work.
	Error        string             `json:"error,omitempty"`
	Target       GPUTarget          `json:"target"`
	Schema       GPUTelemetrySchema `json:"schema"`
	ClusterScope *ClusterScope      `json:"clusterScope,omitempty"`

	// EvaluatedAt is the wall-clock Unix-second reference time for freshness calculations.
	EvaluatedAt int64 `json:"evaluatedAt"`
	// Range, Start, End, and StepSeconds are populated on range queries (aligned Unix seconds).
	Range       string `json:"range,omitempty"`
	Start       int64  `json:"start,omitempty"`
	End         int64  `json:"end,omitempty"`
	StepSeconds int64  `json:"stepSeconds,omitempty"`

	// PhysicalDeviceCount counts distinct observed physical GPUs in Devices (meaningful only when Status=="available").
	PhysicalDeviceCount int `json:"physicalDeviceCount"`
	// LogicalDeviceCount equals len(Devices) (observed GPUs / MIG slices; meaningful only when Status=="available").
	LogicalDeviceCount int `json:"logicalDeviceCount"`

	// Workload routes carry the pods their query named, established by controller
	// ownership: Pods counts them, PodsTotal the workload's full set when the cap
	// cut the list. Pods is a pointer because zero is an answer — a workload that
	// controls none — and has to survive the wire distinct from cluster/node routes.
	Pods      *int `json:"pods,omitempty"`
	PodsTotal int  `json:"podsTotal,omitempty"`

	// Devices is always a non-null JSON array.
	Devices []GPUDeviceTelemetry `json:"devices"`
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

func gpuViewScopeRequest(target GPUTarget, span time.Duration, at time.Time, cache *k8s.ResourceCache) ViewScopeRequest {
	anchors := gpuNodeAnchors(cache, target)
	metrics := make([]ViewMetric, 0, len(dcgmMetrics))
	for _, m := range dcgmMetrics {
		hostLabel := "Hostname"
		if m.schema == GPUSchemaV410 {
			hostLabel = "hostname"
		}
		metrics = append(metrics, ViewMetric{
			Name:         m.name,
			AnchorLabel:  hostLabel,
			AnchorValues: anchors,
			Foreign:      NodeForeignCheck(hostLabel),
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
		if name == "nvidia.com/gpu" || strings.HasPrefix(name, "nvidia.com/mig-") ||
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
	view, err := ResolveChartScope(ctx, deps.resolve, gpuViewScopeRequest(target, span, probeAt, deps.cache))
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

	var targetPodUIDs map[string]string
	var hasSharedWorkloadNode bool
	if target.Scope == GPUTargetScopeWorkload && opts.podScope != nil {
		if len(opts.podScope.CurrentPods) == 0 {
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
		hasSharedWorkloadNode = len(sharedGPUNodesForPods(deps.cache, target.Namespace, opts.podScope.CurrentPods)) > 0
	}

	sq := strictQuerier{deps.q}
	presentMetrics, anyDCGM, err := detectPresentDCGMMetrics(ctx, sq, view, opts)
	if err != nil {
		if ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded) {
			return resp, err
		}
		resp.Status = GPUTelemetryQueryFailed
		resp.Reason = sanitizeGPUQueryError("presence probe", err)
		return resp, nil
	}
	if !anyDCGM {
		resp.Status = GPUTelemetryExporterAbsent
		resp.Reason = "Prometheus is reachable and passed cluster-scope checks, but no DCGM_FI_* metrics were found."
		return resp, nil
	}
	if len(presentMetrics) == 0 {
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = "DCGM exporter is active in this cluster, but none of the curated GPU utilization or framebuffer metrics are exported."
		return resp, nil
	}

	rawByMetric := make(map[string][]prom.Series, len(presentMetrics))
	for _, spec := range presentMetrics {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		series, qerr := queryTargetDCGMMetric(ctx, sq, spec.name, view.Filter(spec.name), target, opts)
		if qerr != nil {
			if ctx.Err() != nil || portforward.IsMemberClosed(ctx, qerr) || errors.Is(qerr, errDiscoverySuperseded) {
				return resp, qerr
			}
			resp.Status = GPUTelemetryQueryFailed
			resp.Reason = sanitizeGPUQueryError(spec.name, qerr)
			return resp, nil
		}
		rawByMetric[spec.name] = series
	}

	devices, schema := normalizeDCGMSeries(rawByMetric, deps.cache, target, opts, targetPodUIDs, now)
	if len(devices) == 0 {
		resp.Status = GPUTelemetryNoSeriesForTarget
		resp.Reason = noSeriesReasonForTarget(target, hasSharedWorkloadNode)
		return resp, nil
	}

	resp.Status = GPUTelemetryAvailable
	resp.Schema = schema
	resp.Devices = devices
	resp.LogicalDeviceCount = len(devices)
	resp.PhysicalDeviceCount = countDistinctPhysicalGPUs(devices)
	return resp, nil
}

func noSeriesReasonForTarget(target GPUTarget, onSharedNode bool) string {
	switch target.Scope {
	case "node":
		return fmt.Sprintf("DCGM exporter is active in this cluster, but no recent GPU series matched node %q.", target.Name)
	case "workload":
		if onSharedNode {
			return fmt.Sprintf("DCGM exporter is active in this cluster, but no per-Pod GPU series matched %s %s/%s. Shared (time-sliced or HAMi) GPU telemetry without per-Pod attribution is available on the Node view.", target.Kind, target.Namespace, target.Name)
		}
		return fmt.Sprintf("DCGM exporter is active in this cluster, but no recent GPU series matched %s %s/%s.", target.Kind, target.Namespace, target.Name)
	default:
		return "DCGM exporter is active, but no recent GPU utilization or framebuffer series were returned."
	}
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
	}
	var httpErr *prom.HTTPError
	if errors.As(err, &httpErr) {
		return fmt.Sprintf("Prometheus returned HTTP %d while querying GPU telemetry.", httpErr.StatusCode)
	}
	return "Prometheus query failed while collecting GPU telemetry."
}

type gpuInstantAtQuerier interface {
	QueryAt(ctx context.Context, query string, at time.Time) (*prom.QueryResult, error)
}

type gpuPostQuerier interface {
	QueryPost(ctx context.Context, query string) (*prom.QueryResult, error)
	QueryAtPost(ctx context.Context, query string, at time.Time) (*prom.QueryResult, error)
	QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error)
}

func queryGPUInstant(ctx context.Context, sq strictQuerier, expr string, opts gpuTelemetryOptions) (*prom.QueryResult, error) {
	if postQ, ok := sq.inner.(gpuPostQuerier); ok {
		if opts.useRange && !opts.end.IsZero() {
			return requireComplete(postQ.QueryAtPost(ctx, expr, opts.end))
		}
		if !opts.useRange && !opts.now.IsZero() {
			return requireComplete(postQ.QueryAtPost(ctx, expr, opts.now))
		}
		return requireComplete(postQ.QueryPost(ctx, expr))
	}
	if atQ, ok := sq.inner.(gpuInstantAtQuerier); ok {
		if opts.useRange && !opts.end.IsZero() {
			return requireComplete(atQ.QueryAt(ctx, expr, opts.end))
		}
		if !opts.useRange && !opts.now.IsZero() {
			return requireComplete(atQ.QueryAt(ctx, expr, opts.now))
		}
	}
	return sq.Query(ctx, expr)
}

func queryGPURange(ctx context.Context, sq strictQuerier, expr string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	if postQ, ok := sq.inner.(gpuPostQuerier); ok {
		return requireComplete(postQ.QueryRangePost(ctx, expr, start, end, step))
	}
	return sq.QueryRange(ctx, expr, start, end, step)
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

func detectPresentDCGMMetrics(ctx context.Context, q strictQuerier, view ViewScope, opts gpuTelemetryOptions) (present []dcgmMetricSpec, anyDCGM bool, err error) {
	parts := make([]string, 0, len(dcgmMetrics))
	window := ""
	wildcardWindow := ""
	if opts.useRange {
		fullSpan := max(opts.end.Sub(opts.start)+chartImplicitLookback, viewScopeMinSpan)
		window = promSeconds(min(fullSpan, gpuPresenceMaxWindow))
		wildcardWindow = promSeconds(min(fullSpan, gpuWildcardPresenceMaxWindow))
	}
	for _, spec := range dcgmMetrics {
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
	for _, spec := range dcgmMetrics {
		if found[spec.name] {
			present = append(present, spec)
		}
	}
	if len(present) > 0 {
		return present, true, nil
	}

	// None of the 8 curated metrics exist; distinguish exporter_absent from an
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

func queryTargetDCGMMetric(ctx context.Context, q strictQuerier, metric, scopeFilter string, target GPUTarget, opts gpuTelemetryOptions) ([]prom.Series, error) {
	queries := buildCuratedDCGMQueries(metric, scopeFilter, target, opts.podScope)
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

func buildCuratedDCGMQueries(metric, scopeFilter string, target GPUTarget, podScope *PodScope) []string {
	switch target.Scope {
	case GPUTargetScopeCluster:
		return []string{vectorSelector(metric, scopeFilter)}
	case GPUTargetScopeNode:
		return []string{buildNodeDCGMQuery(metric, target.Name, scopeFilter)}
	case GPUTargetScopeWorkload:
		if podScope == nil || len(podScope.CurrentPods) == 0 {
			return nil
		}
		return buildWorkloadDCGMQueries(metric, scopeFilter, target.Namespace, podScope.CurrentPods)
	default:
		return nil
	}
}

func buildWorkloadDCGMQueries(metric, scopeFilter, namespace string, pods []string) []string {
	var queries []string
	nsQuoted := strconv.Quote(namespace)
	buildBatch := func(batch []string) string {
		podMatcher := labelRegexMatcher("pod", batch)
		exportedPodMatcher := labelRegexMatcher("exported_pod", batch)
		exportedBoth := vectorSelector(metric, withScope("exported_namespace="+nsQuoted+","+exportedPodMatcher, scopeFilter))
		exportedPodDirectNS := vectorSelector(metric, withScope(`exported_namespace="",namespace=`+nsQuoted+","+exportedPodMatcher, scopeFilter))
		exportedNSOnly := vectorSelector(metric, withScope(`exported_pod="",exported_namespace=`+nsQuoted+","+podMatcher, scopeFilter))
		directBoth := vectorSelector(metric, withScope(`exported_pod="",exported_namespace="",namespace=`+nsQuoted+","+podMatcher, scopeFilter))
		return "(" + exportedBoth + " or " + exportedPodDirectNS + " or " + exportedNSOnly + " or " + directBoth + ")"
	}
	for i := 0; i < len(pods); {
		end := min(i+gpuPodBatchSize, len(pods))
		expr := buildBatch(pods[i:end])
		for end-i > 1 && len(expr) > gpuMaxBatchQueryBytes {
			end = i + (end-i)/2
			expr = buildBatch(pods[i:end])
		}
		queries = append(queries, expr)
		i = end
	}
	return queries
}

func buildNodeDCGMQuery(metric, nodeName, scopeFilter string) string {
	quoted := strconv.Quote(nodeName)
	upperHostBranch := vectorSelector(metric, withScope("Hostname="+quoted, scopeFilter))
	lowerHostBranch := vectorSelector(metric, withScope("hostname="+quoted, scopeFilter))
	nodeBranch := vectorSelector(metric, withScope("node="+quoted, scopeFilter))
	kubeNodeBranch := vectorSelector(metric, withScope("kubernetes_node="+quoted, scopeFilter))
	return "(" + upperHostBranch + " or " + lowerHostBranch + " or " + nodeBranch + " or " + kubeNodeBranch + ")"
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
	exportedTargets := detectExportedPodTargets(rawByMetric)
	liveNodes := liveNodeSet(cache)
	gpuPodsByNode, podCacheErr := indexGPUPodsByNode(cache)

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
					uuid:                 s.Labels["UUID"],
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

	// Count observed physical GPUs per node ONLY for full-node/cluster views.
	// Workload queries filter by Pod, so their observed device count is a subset
	// of the node's cards and must never be used to infer oversubscription.
	observedPhysicalPerNode := map[string]map[string]bool{}
	if target.Scope != "workload" {
		for _, obs := range devicesByKey {
			if observedPhysicalPerNode[obs.node] == nil {
				observedPhysicalPerNode[obs.node] = map[string]bool{}
			}
			observedPhysicalPerNode[obs.node][obs.physicalKey] = true
		}
	}

	keys := make([]string, 0, len(devicesByKey))
	for k := range devicesByKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	nowUnix := now.Unix()

	var out []GPUDeviceTelemetry
	schemasUsed := map[GPUTelemetrySchema]bool{}
	for _, k := range keys {
		obs := devicesByKey[k]
		dev, devSchemas, keep := buildGPUDeviceTelemetry(
			obs,
			len(observedPhysicalPerNode[obs.node]),
			exportedTargets,
			liveNodes,
			gpuPodsByNode,
			podCacheErr,
			cache,
			target,
			opts,
			targetPodUIDs,
			nowUnix,
		)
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

	return out, resolveAggregateSchema(schemasUsed)
}

func buildGPUDeviceTelemetry(
	obs *rawDeviceObservation,
	observedPhysicalOnNode int,
	exportedTargets map[string]bool,
	liveNodes map[string]bool,
	gpuPodsByNode map[string][]*corev1.Pod,
	podCacheErr error,
	cache *k8s.ResourceCache,
	target GPUTarget,
	opts gpuTelemetryOptions,
	targetPodUIDs map[string]string,
	nowUnix int64,
) (GPUDeviceTelemetry, map[GPUTelemetrySchema]bool, bool) {
	// Detect co-resident pods on the raw device series before any workload
	// filtering so time-slicing detection sees every pod sharing this device.
	rawMultiPodSameTS, rawObservedPods := inspectRawDevicePods(obs, exportedTargets, cache)

	sharingMode, sharingNotice, physicalCount, sharedPhysical := detectDeviceSharingMode(
		obs, observedPhysicalOnNode, rawMultiPodSameTS, cache, gpuPodsByNode, podCacheErr,
	)

	// For workload scope, filter series/points against target Pod membership,
	// UID, and creation time BEFORE merging compute and framebuffer timelines so
	// an earlier Pod incarnation can never bleed into a recreated Pod's readings
	// and a workload request can never return another tenant's GPU on a shared node.
	effectiveObs := obs
	if target.Scope == "workload" {
		effectiveObs = filterObservationForWorkload(obs, target, opts.podScope, targetPodUIDs, exportedTargets, cache)
	}

	computePts, computeSchemas := selectWinningCompute(effectiveObs, exportedTargets, cache)
	fbUsedPts, fbFreePts, fbSchemas := selectWinningFB(effectiveObs, exportedTargets, cache)

	if len(computePts) == 0 && len(fbUsedPts) == 0 && len(fbFreePts) == 0 {
		return GPUDeviceTelemetry{}, nil, false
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
		SharingMode:          sharingMode,
		DeviceScopeOnly:      sharedPhysical,
		SharingNotice:        sharingNotice,
		Provenance:           GPUProvenanceDeviceOnly,
		ReadingScope:         GPUReadingScopeDevice,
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
	checkPodRBAC := (target.Scope == "node" || target.Scope == "cluster") && opts.canReadPod != nil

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
			if !hasAttr || sharedPhysical || attributionsCompatible(attr, up.attr) {
				v := up.value
				sp.FBUsedBytes = &v
				if !hasAttr {
					attr, hasAttr = up.attr, true
				}
			}
		}
		if fp, ok := fbFreePts[ts]; ok {
			if !hasAttr || sharedPhysical || attributionsCompatible(attr, fp.attr) {
				v := fp.value
				sp.FBFreeBytes = &v
				if !hasAttr {
					attr, hasAttr = fp.attr, true
				}
			}
		}

		if hasAttr {
			latestAttr = attr
			hasLatestAttr = true
			if !sharedPhysical {
				prov, mismatch := classifyAttribution(attr, obs.node, liveNodes, cache)
				sp.Provenance = prov
				if prov != GPUProvenanceDeviceOnly && !mismatch {
					sp.Namespace = attr.namespace
					sp.Pod = attr.pod
					sp.PodUID = attr.podUID
				}
				if attr.podUID != "" {
					if checkPodRBAC && (attr.namespace == "" || !opts.canReadPod(attr.namespace)) {
						dev.PodAccessWithheld = true
					} else {
						distinctUIDSet[attr.podUID] = true
					}
				}
			}
		}
		samples = append(samples, sp)
	}

	devSchemas := map[GPUTelemetrySchema]bool{}
	for sc := range computeSchemas {
		devSchemas[sc] = true
	}
	for sc := range fbSchemas {
		devSchemas[sc] = true
	}

	var latestComputeTS int64
	if len(computePts) > 0 {
		latestComputeTS = maxMapKey(computePts)
		latest := computePts[latestComputeTS]
		v := latest.value
		dev.ComputePercent = &v
		if latest.spec != nil {
			dev.ComputeMetricFamily = latest.spec.family
			dev.ComputeMetricName = latest.spec.name
			dev.ComputeSchema = resolveAggregateSchema(computeSchemas)
		}
		// Keep summary attribution aligned with the summarized compute reading so
		// a later framebuffer sample from a different Pod cannot misattribute it.
		latestAttr = latest.attr
		hasLatestAttr = true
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
	summaryFBSchemas := map[GPUTelemetrySchema]bool{}
	for _, pt := range summaryFBUsedPts {
		if pt.schema != "" {
			summaryFBSchemas[pt.schema] = true
		}
	}
	for _, pt := range summaryFBFreePts {
		if pt.schema != "" {
			summaryFBSchemas[pt.schema] = true
		}
	}
	if len(summaryFBUsedPts) > 0 {
		latestTS := maxMapKey(summaryFBUsedPts)
		v := summaryFBUsedPts[latestTS].value
		dev.FBUsedBytes = &v
		dev.FBSchema = resolveAggregateSchema(summaryFBSchemas)
	}
	if len(summaryFBFreePts) > 0 {
		latestTS := maxMapKey(summaryFBFreePts)
		v := summaryFBFreePts[latestTS].value
		dev.FBFreeBytes = &v
		dev.FBSchema = resolveAggregateSchema(summaryFBSchemas)
	}
	if len(summaryFBUsedPts) > 0 && len(summaryFBFreePts) > 0 {
		var bestTS int64
		hasPair := false
		for ts := range summaryFBUsedPts {
			if _, ok := summaryFBFreePts[ts]; ok && (!hasPair || ts > bestTS) {
				bestTS = ts
				hasPair = true
			}
		}
		if hasPair {
			total := summaryFBUsedPts[bestTS].value + summaryFBFreePts[bestTS].value
			dev.FBTotalBytes = &total
		}
	}

	// Attribution & sharing honesty on latest device summary.
	latestUnauthorized := checkPodRBAC && hasLatestAttr &&
		(latestAttr.pod != "" || latestAttr.namespace != "" || latestAttr.podUID != "") &&
		(latestAttr.namespace == "" || !opts.canReadPod(latestAttr.namespace))
	if hasLatestAttr && !latestUnauthorized {
		dev.Labels = latestAttr.labels
	}
	if sharedPhysical {
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		isMIGSlice := sharingMode == GPUSharingMIG || obs.migInstanceID != "" || obs.migComputeInstanceID != "" || obs.migProfile != ""
		if target.Scope == GPUTargetScopeWorkload && !opts.canReadNode {
			// Callers without cluster-scoped `get nodes` must not learn hidden
			// other-tenant Pod counts from node-wide inventory on shared GPUs.
			dev.CoResidentPods, _ = collectObservedCoResidentPods(rawObservedPods, opts.canReadPod)
			dev.CoResidentWithheld = 0
		} else if physicalCount == 1 && !isMIGSlice {
			dev.CoResidentPods, dev.CoResidentWithheld = collectCoResidentPodsFromList(gpuPodsByNode[obs.node], opts.canReadPod)
		} else {
			dev.CoResidentPods, dev.CoResidentWithheld = collectObservedCoResidentPods(rawObservedPods, opts.canReadPod)
		}
	} else if latestUnauthorized {
		dev.PodAccessWithheld = true
		dev.Provenance = GPUProvenanceDeviceOnly
		dev.ReadingScope = GPUReadingScopeDevice
		dev.DistinctPodUIDs = nil
	} else if hasLatestAttr {
		prov, mismatch := classifyAttribution(latestAttr, obs.node, liveNodes, cache)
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

	// Final workload target guard on non-shared devices.
	if target.Scope == "workload" && !sharedPhysical {
		if dev.PodUIDMismatch {
			return GPUDeviceTelemetry{}, nil, false
		}
		if dev.Pod == nil || dev.Pod.Namespace != target.Namespace {
			return GPUDeviceTelemetry{}, nil, false
		}
		if expectedUID := targetPodUIDs[dev.Pod.Name]; expectedUID != "" && dev.Pod.UID != "" && dev.Pod.UID != expectedUID {
			return GPUDeviceTelemetry{}, nil, false
		}
	}

	// Sample metadata & freshness (always evaluated against real wall-clock now,
	// never against a coarse step-truncated range end). When compute samples are
	// present, freshness tracks the summarized compute reading so a newer
	// framebuffer sample cannot mask stale compute utilization as fresh. Note:
	// Prometheus instant queries return the evaluation timestamp bounded by
	// Prometheus's lookback delta (default 5m = gpuMaxFreshSampleAge).
	lastTS := timestamps[len(timestamps)-1]
	if len(computePts) > 0 {
		lastTS = latestComputeTS
	}
	dev.FirstSampleTimestamp = timestamps[0]
	dev.LastSampleTimestamp = lastTS
	age := float64(nowUnix - dev.LastSampleTimestamp)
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
	if checkPodRBAC {
		redactUnauthorizedPodAttribution(&dev, opts.canReadPod)
	}

	return dev, devSchemas, true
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

func inspectRawDevicePods(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache) (multiPodSameTS bool, observed []GPUPodRef) {
	podsAtTS := map[int64]map[string]bool{}
	seenPods := map[string]GPUPodRef{}
	for _, spec := range dcgmMetrics {
		for _, s := range obs.byMetric[spec.name] {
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
	return multiPodSameTS, observed
}

func filterObservationForWorkload(
	obs *rawDeviceObservation,
	target GPUTarget,
	podScope *PodScope,
	targetPodUIDs map[string]string,
	exportedTargets map[string]bool,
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
	filtered := &rawDeviceObservation{
		node:                 obs.node,
		physicalKey:          obs.physicalKey,
		gpu:                  obs.gpu,
		device:               obs.device,
		uuid:                 obs.uuid,
		modelName:            obs.modelName,
		migInstanceID:        obs.migInstanceID,
		migComputeInstanceID: obs.migComputeInstanceID,
		migProfile:           obs.migProfile,
		byMetric:             map[string][]prom.Series{},
	}
	for metricName, seriesList := range obs.byMetric {
		var kept []prom.Series
		for _, s := range seriesList {
			attr := extractAttribution(s.Labels, exportedTargets, cache)
			if attr.namespace != target.Namespace || !allowedPods[attr.pod] {
				continue
			}
			// Reject stale Pod incarnations before selecting/merging points.
			expectedUID := targetPodUIDs[attr.pod]
			if expectedUID == "" && cache != nil && cache.Pods() != nil {
				if p, err := cache.Pods().Pods(attr.namespace).Get(attr.pod); err == nil && p != nil {
					expectedUID = string(p.UID)
				}
			}
			if attr.podUID != "" && expectedUID != "" && attr.podUID != expectedUID {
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
	return filtered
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
// a mid-range exporter upgrade.
func selectWinningCompute(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache) (map[int64]normalizedFloatPoint, map[GPUTelemetrySchema]bool) {
	merged := map[int64]normalizedFloatPoint{}
	schemas := map[GPUTelemetrySchema]bool{}
	for i := range dcgmMetrics {
		spec := &dcgmMetrics[i]
		if spec.kind != dcgmKindCompute {
			continue
		}
		series := obs.byMetric[spec.name]
		if len(series) == 0 {
			continue
		}
		pts := normalizeComputeSeries(series, spec, exportedTargets, cache)
		for ts, pt := range pts {
			if _, exists := merged[ts]; !exists {
				merged[ts] = pt
				schemas[spec.schema] = true
			}
		}
	}
	return merged, schemas
}

// selectWinningFB prefers v4.10 *_BYTES over legacy MiB per timestamp, filling
// only timestamps absent from v4.10 (e.g., mid-range exporter upgrades).
func selectWinningFB(obs *rawDeviceObservation, exportedTargets map[string]bool, cache *k8s.ResourceCache) (map[int64]normalizedIntPoint, map[int64]normalizedIntPoint, map[GPUTelemetrySchema]bool) {
	used := map[int64]normalizedIntPoint{}
	free := map[int64]normalizedIntPoint{}
	schemas := map[GPUTelemetrySchema]bool{}

	mergeFB := func(dst map[int64]normalizedIntPoint, pts map[int64]normalizedIntPoint, schema GPUTelemetrySchema) {
		for ts, pt := range pts {
			if _, exists := dst[ts]; !exists {
				pt.schema = schema
				dst[ts] = pt
				schemas[schema] = true
			}
		}
	}

	mergeFB(used, normalizeFBSeries(obs.byMetric[dcgmMetricFBUsedBytes], 1, exportedTargets, cache), GPUSchemaV410)
	mergeFB(free, normalizeFBSeries(obs.byMetric[dcgmMetricFBFreeBytes], 1, exportedTargets, cache), GPUSchemaV410)
	mergeFB(used, normalizeFBSeries(obs.byMetric[dcgmMetricFBUsedMiB], mibToBytes, exportedTargets, cache), GPUSchemaLegacy)
	mergeFB(free, normalizeFBSeries(obs.byMetric[dcgmMetricFBFreeMiB], mibToBytes, exportedTargets, cache), GPUSchemaLegacy)

	return used, free, schemas
}

func normalizeComputeSeries(series []prom.Series, spec *dcgmMetricSpec, exportedTargets map[string]bool, cache *k8s.ResourceCache) map[int64]normalizedFloatPoint {
	type candidate struct {
		pt   normalizedFloatPoint
		rank string
	}
	byTS := map[int64]candidate{}

	for _, s := range series {
		attr := extractAttribution(s.Labels, exportedTargets, cache)
		rank := seriesTieBreakRank(s.Labels, attr)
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
	return out
}

func normalizeFBSeries(series []prom.Series, scale float64, exportedTargets map[string]bool, cache *k8s.ResourceCache) map[int64]normalizedIntPoint {
	type candidate struct {
		pt   normalizedIntPoint
		rank string
	}
	byTS := map[int64]candidate{}
	for _, s := range series {
		attr := extractAttribution(s.Labels, exportedTargets, cache)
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

	var pod, podLabel string
	if exportedPod != "" {
		pod = exportedPod
		podLabel = "exported_pod"
	} else if !exportedTargets[scrapeTargetKey(lbls)] && directPod != "" && !isDCGMExporterSelfPod(lbls, directNS, directPod, cache) {
		pod = directPod
		podLabel = "pod"
	}

	if pod == "" {
		return sampleAttribution{
			labels: GPULabelDetection{HasPodUIDLabel: podUID != ""},
		}
	}

	var ns, nsLabel string
	if exportedNS != "" {
		ns = exportedNS
		nsLabel = "exported_namespace"
	} else if directNS != "" {
		ns = directNS
		nsLabel = "namespace"
	}

	return sampleAttribution{
		namespace: ns,
		pod:       pod,
		podUID:    podUID,
		labels: GPULabelDetection{
			PodLabel:       podLabel,
			NamespaceLabel: nsLabel,
			HasPodUIDLabel: podUID != "",
		},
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

func classifyAttribution(attr sampleAttribution, deviceNode string, liveNodes map[string]bool, cache *k8s.ResourceCache) (provenance GPUAttributionProvenance, uidMismatch bool) {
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
	// Only enforce node agreement when deviceNode is a known live cluster Node;
	// legacy 2.x exporters without NODE_NAME emit the exporter Pod's hostname.
	if deviceNode != "" && liveNodes[deviceNode] && livePod.Spec.NodeName != "" && livePod.Spec.NodeName != deviceNode {
		return GPUProvenanceDeviceOnly, true
	}
	return GPUProvenanceUIDVerified, false
}

func detectDeviceSharingMode(
	obs *rawDeviceObservation,
	observedPhysicalOnNode int,
	multiPodSameTS bool,
	cache *k8s.ResourceCache,
	gpuPodsByNode map[string][]*corev1.Pod,
	podCacheErr error,
) (GPUSharingMode, string, int, bool) {
	// Direct DCGM MIG slice labels: preserve MIG partition identity while still
	// checking for MIG time-slicing / MPS sharing overlays on the slice.
	if obs.migInstanceID != "" || obs.migComputeInstanceID != "" || obs.migProfile != "" {
		if multiPodSameTS {
			return GPUSharingMIG, "MIG slice is shared across multiple Pods. Readings are slice-scoped and never divided across co-resident Pods.", observedPhysicalOnNode, true
		}
		if cache != nil && cache.Nodes() != nil && obs.node != "" {
			if node, err := cache.Nodes().Get(obs.node); err == nil && node != nil && nodeHasMIGTimeSlicing(node, obs.migProfile) {
				return GPUSharingMIG, "MIG slice time-slicing or MPS sharing is active on this node. Readings are slice-scoped and never divided across co-resident Pods.", observedPhysicalOnNode, true
			}
		}
		return GPUSharingMIG, "", observedPhysicalOnNode, false
	}
	if cache == nil || cache.Nodes() == nil || obs.node == "" {
		if multiPodSameTS {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), observedPhysicalOnNode, true
		}
		return GPUSharingUnknown, "Node metadata unavailable; GPU sharing mode could not be verified.", observedPhysicalOnNode, false
	}
	node, err := cache.Nodes().Get(obs.node)
	if err != nil || node == nil {
		if multiPodSameTS {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), observedPhysicalOnNode, true
		}
		return GPUSharingUnknown, "Node not found in cluster cache; GPU sharing mode could not be verified.", observedPhysicalOnNode, false
	}

	return classifyNodeGPUSharing(node, observedPhysicalOnNode, multiPodSameTS, gpuPodsByNode[node.Name], podCacheErr)
}

func nodeHasMIGTimeSlicing(node *corev1.Node, migProfile string) bool {
	strategy := strings.ToLower(strings.TrimSpace(node.Labels["nvidia.com/gpu.sharing-strategy"]))
	if strategy != "" && strategy != "none" {
		return true
	}
	if raw := strings.TrimSpace(node.Labels["nvidia.com/gpu.replicas"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 1 {
			return true
		}
	}
	if migProfile != "" {
		key := "nvidia.com/mig-" + migProfile + ".replicas"
		if raw := strings.TrimSpace(node.Labels[key]); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 1 {
				return true
			}
		}
		return false
	}
	for k, v := range node.Labels {
		if strings.HasPrefix(k, "nvidia.com/mig-") && strings.HasSuffix(k, ".replicas") {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 1 {
				return true
			}
		}
	}
	return false
}

func classifyNodeGPUSharing(
	node *corev1.Node,
	observedPhysicalOnNode int,
	multiPodSameTS bool,
	nodeGPUPods []*corev1.Pod,
	podCacheErr error,
) (GPUSharingMode, string, int, bool) {
	physicalCount := physicalGPUCountForNode(node, observedPhysicalOnNode)

	if nodeHasHAMi(node, nodeGPUPods) {
		return GPUSharingHAMi, sharedDeviceNotice(GPUSharingHAMi), physicalCount, true
	}
	if nodeIsAllMIG(node) {
		if multiPodSameTS || nodeHasMIGTimeSlicing(node, "") {
			return GPUSharingMIG, "MIG slice time-slicing or MPS sharing is active on this node. Readings are slice-scoped and never divided across co-resident Pods.", physicalCount, true
		}
		return GPUSharingMIG, "", physicalCount, false
	}

	// NVIDIA GPU Operator sharing-strategy signals (time-slicing, MPS, or custom).
	strategy := strings.ToLower(strings.TrimSpace(node.Labels["nvidia.com/gpu.sharing-strategy"]))
	switch strategy {
	case "time-slicing":
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
	case "", "none":
		// Continue checking other signals.
	case "mps":
		return GPUSharingUnknown, "NVIDIA MPS GPU sharing is active on this node. Readings are physical-device scoped and are never divided across co-resident Pods.", physicalCount, true
	default:
		return GPUSharingUnknown, fmt.Sprintf("Unrecognized GPU sharing strategy %q; treating readings as physical-device scoped.", strategy), physicalCount, true
	}

	if strings.HasSuffix(strings.ToUpper(node.Labels["nvidia.com/gpu.product"]), "-SHARED") {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
	}

	if rawReplicas := strings.TrimSpace(node.Labels["nvidia.com/gpu.replicas"]); rawReplicas != "" {
		replicas, err := strconv.Atoi(rawReplicas)
		if err != nil || replicas < 1 {
			return GPUSharingUnknown, fmt.Sprintf("Invalid nvidia.com/gpu.replicas label %q; treating sharing mode as unknown.", rawReplicas), physicalCount, true
		}
		if replicas > 1 {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
		}
	}

	virtualCap := nodeResourceInt64(node.Status.Capacity, "nvidia.com/gpu")
	if physicalCount > 0 && virtualCap > int64(physicalCount) {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
	}

	if multiPodSameTS {
		return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
	}

	// Check running Pods requesting plain nvidia.com/gpu against physical card
	// count. Skip mixed-MIG nodes (which host MIG slices alongside whole GPUs)
	// and ignore Pending Pods so neither causes a false time-slicing claim.
	if podCacheErr != nil {
		return GPUSharingUnknown, "Cluster-wide Pod inventory unavailable; GPU sharing mode could not be verified.", physicalCount, false
	}
	if physicalCount == 0 && virtualCap > 0 {
		return GPUSharingUnknown, "Physical GPU count unavailable on this node (missing nvidia.com/gpu.count label); GPU sharing mode could not be verified.", physicalCount, false
	}
	if physicalCount > 0 && !nodeHasMIGCapacity(node) {
		var requestedPlainGPUs int64
		for _, p := range nodeGPUPods {
			if p.Status.Phase != corev1.PodRunning {
				continue
			}
			requestedPlainGPUs += podPlainGPURequest(p)
		}
		if requestedPlainGPUs > int64(physicalCount) {
			return GPUSharingTimeSliced, sharedDeviceNotice(GPUSharingTimeSliced), physicalCount, true
		}
	}

	return GPUSharingExclusive, "", physicalCount, false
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

func nodeHasHAMi(node *corev1.Node, nodeGPUPods []*corev1.Pod) bool {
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
	for _, p := range nodeGPUPods {
		if podHasHAMi(p) {
			return true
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

func nodeHasMIGCapacity(node *corev1.Node) bool {
	for k, q := range node.Status.Capacity {
		if strings.HasPrefix(string(k), "nvidia.com/mig-") && !q.IsZero() {
			return true
		}
	}
	return false
}

func nodeIsAllMIG(node *corev1.Node) bool {
	if nodeHasMIGCapacity(node) && nodeResourceInt64(node.Status.Capacity, "nvidia.com/gpu") == 0 {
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

func podPlainGPURequest(pod *corev1.Pod) int64 {
	if pod == nil {
		return 0
	}
	var containerSum int64
	for _, c := range pod.Spec.Containers {
		q := nodeResourceInt64(c.Resources.Requests, "nvidia.com/gpu")
		if q == 0 {
			q = nodeResourceInt64(c.Resources.Limits, "nvidia.com/gpu")
		}
		containerSum += q
	}
	var maxInit int64
	for _, c := range pod.Spec.InitContainers {
		q := nodeResourceInt64(c.Resources.Requests, "nvidia.com/gpu")
		if q == 0 {
			q = nodeResourceInt64(c.Resources.Limits, "nvidia.com/gpu")
		}
		if q > maxInit {
			maxInit = q
		}
	}
	return max(containerSum, maxInit)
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

var errPodListerUnavailable = errors.New("pod lister unavailable")

func indexGPUPodsByNode(cache *k8s.ResourceCache) (map[string][]*corev1.Pod, error) {
	if cache == nil || cache.Pods() == nil || !cache.KindCoversNamespace("pods", "") {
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

func sharedGPUNodesForPods(cache *k8s.ResourceCache, namespace string, podNames []string) []string {
	if cache == nil || cache.Pods() == nil || cache.Nodes() == nil {
		return nil
	}
	gpuPodsByNode, podCacheErr := indexGPUPodsByNode(cache)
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
		mode, _, _, _ := classifyNodeGPUSharing(node, 0, false, gpuPodsByNode[node.Name], podCacheErr)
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
		strings.TrimSpace(lbls["hostname"]),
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
