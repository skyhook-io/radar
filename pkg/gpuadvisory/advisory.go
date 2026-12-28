// Package gpuadvisory decides whether one Pod's GPU has been compute-quiet over
// a sustained window. It judges compute activity only: GPU memory in use is
// passed through when collected but never decides the outcome. It is a pure
// function over readings the caller has already collected; it never queries
// Prometheus or the cluster.
//
// The advisory fires only on evidence strong enough to show a user: one live
// Pod, verified by pod_uid, alone on a whole physical GPU, measured
// continuously and freshly for the full window. Anything less returns a single
// suppression reason instead, so a missing or ambiguous reading is never shown
// as a quiet GPU.
package gpuadvisory

import (
	"cmp"
	"slices"
	"time"

	"github.com/skyhook-io/radar/pkg/accelerators"
)

const (
	// Window is how long the Pod must stay compute-quiet before the advisory
	// fires. One day spans a full daily cycle (nightly jobs, working hours)
	// while still catching an idle notebook or dev Pod before it has held the
	// GPU for a week.
	Window = 24 * time.Hour

	// ExpectedSampleInterval is the step callers should query the window at.
	// It sits well inside Prometheus's default 5m lookback, so a missing step
	// means the exporter really reported nothing for minutes. Step timestamps
	// are not scrape times: a failed scrape ends the series at once through
	// Prometheus's staleness markers, but where none is written (Prometheus
	// itself down, federated or remote-written data) lookback can repeat the
	// last scrape for up to 5m. Callers should drop a step whose scrape time
	// (timestamp()) is more than this interval before it; otherwise a real
	// outage of up to MaxSampleGap plus lookback, or a reading up to
	// MaxSampleAge plus lookback old, can pass.
	ExpectedSampleInterval = time.Minute

	// MaxSampleGap is the largest tolerated gap between consecutive measured
	// samples, and between the window start and the first sample. It absorbs
	// an exporter restart or a few failed scrapes, not an outage.
	MaxSampleGap = 10 * time.Minute

	// MaxSampleAge is how old the latest measured sample may be at evaluation
	// time. It matches the telemetry engine's own freshness bound.
	MaxSampleAge = 5 * time.Minute

	// ActivityThresholdPercent is the graphics-engine activity (DCGM
	// GR_ENGINE_ACTIVE, or GPU_UTIL where profiling metrics are absent) that
	// the window's p95 must stay strictly below. Any real training or
	// inference loop holds this far above 5%; an idle CUDA context reads 0%.
	// Using p95 tolerates short bursts, such as running one notebook cell.
	ActivityThresholdPercent = 5.0
)

// TelemetryStatus is the telemetry engine's read state for the target, using
// the engine's names.
type TelemetryStatus string

const (
	TelemetryAvailable             TelemetryStatus = "available"
	TelemetryPrometheusUnavailable TelemetryStatus = "prometheus_unavailable"
	TelemetryQueryFailed           TelemetryStatus = "query_failed"
	TelemetryAccessDenied          TelemetryStatus = "access_denied"
	TelemetryScopeUnprovable       TelemetryStatus = "scope_unprovable"
	TelemetryNoDCGMSeries          TelemetryStatus = "no_dcgm_series"
	TelemetryNoSeriesForTarget     TelemetryStatus = "no_series_for_target"
	TelemetryNoGPURequested        TelemetryStatus = "no_gpu_requested"
)

// Provenance is how a sample was attributed to a Pod, using the telemetry
// engine's names.
type Provenance string

const (
	ProvenanceUIDVerified  Provenance = "uid_verified"
	ProvenancePodLabelOnly Provenance = "pod_label_only"
	ProvenanceDeviceOnly   Provenance = "device_only"
)

// Sample is one timestamped reading on the device attributed to the Pod.
type Sample struct {
	Timestamp time.Time
	// GraphicsActivityPercent is graphics-engine activity (0–100). Nil, NaN
	// or out-of-range means not measured, which is never treated as 0%.
	GraphicsActivityPercent *float64
	// PodUID is the sample's pod_uid label; empty when the exporter does not
	// emit it.
	PodUID      string
	Provenance  Provenance
	SharingMode accelerators.SharingMode
	MIG         bool
	// DeviceUUID is the physical GPU's UUID. Empty means the device is not
	// identified, which suppresses the advisory.
	DeviceUUID string
	Node       string
	// VRAMUsedBytes is framebuffer used, when collected.
	VRAMUsedBytes *int64
}

// Input is everything the decision needs for one Pod on one GPU. Evaluate
// each GPU of a multi-GPU Pod separately.
type Input struct {
	Now        time.Time
	Telemetry  TelemetryStatus
	LivePodUID string
	// Serving marks inference servers, which legitimately hold a model in
	// VRAM while waiting for requests. Detecting them is the caller's job.
	Serving bool
	// ServingUnknown means the caller could not tell whether the Pod is an
	// inference server. It only withholds an advisory that would otherwise
	// fire; every other reason still reads as itself.
	ServingUnknown bool
	Samples        []Sample
}

// Reason is why the advisory did not fire.
type Reason string

const (
	ReasonPrometheusUnavailable Reason = Reason(TelemetryPrometheusUnavailable)
	ReasonQueryFailed           Reason = Reason(TelemetryQueryFailed)
	ReasonAccessDenied          Reason = Reason(TelemetryAccessDenied)
	ReasonScopeUnprovable       Reason = Reason(TelemetryScopeUnprovable)
	ReasonNoDCGMSeries          Reason = Reason(TelemetryNoDCGMSeries)
	ReasonNoSeriesForTarget     Reason = Reason(TelemetryNoSeriesForTarget)
	ReasonNoGPURequested        Reason = Reason(TelemetryNoGPURequested)
	// ReasonTelemetryUnknown means Input.Telemetry was empty or not one of
	// the engine's states.
	ReasonTelemetryUnknown Reason = "telemetry_unknown"

	ReasonServing Reason = "serving"
	// ReasonServingUnknown means the GPU was compute-quiet but the Pod could
	// not be ruled out as an inference server.
	ReasonServingUnknown Reason = "serving_unknown"
	ReasonStale          Reason = "stale"

	ReasonMIG            Reason = "mig"
	ReasonTimeSliced     Reason = "time_sliced"
	ReasonMPS            Reason = "mps"
	ReasonHAMi           Reason = "hami"
	ReasonDRA            Reason = "dra"
	ReasonSharingUnknown Reason = "sharing_unknown"

	// ReasonNoPodUID means a reading the window depends on carries no pod_uid
	// label, which dcgm-exporter emits only with --kubernetes-enable-pod-uid.
	ReasonNoPodUID     Reason = "no_pod_uid"
	ReasonPodLabelOnly Reason = "pod_label_only"
	ReasonDeviceOnly   Reason = "device_only"

	// ReasonDeviceUnknown means a reading the window depends on carries no
	// GPU UUID, so continuity on one physical device cannot be shown.
	ReasonDeviceUnknown  Reason = "device_unknown"
	ReasonPodRecreated   Reason = "pod_recreated"
	ReasonMigrated       Reason = "migrated"
	ReasonSharingChanged Reason = "sharing_changed"

	ReasonWindowIncomplete Reason = "window_incomplete"
	ReasonSampleGap        Reason = "sample_gap"
	ReasonActive           Reason = "activity_above_threshold"
)

// Decision is the outcome: Fire with the facts behind it, or one Reason.
type Decision struct {
	Fire   bool
	Reason Reason

	// Set only when Fire.
	WindowStart time.Time
	WindowEnd   time.Time
	P50Percent  float64
	P95Percent  float64
	// VRAMUsedBytes is the newest framebuffer used reading in the continuous
	// segment, when one was collected within MaxSampleAge.
	VRAMUsedBytes *int64
}

// Evaluate decides the advisory for one Pod.
func Evaluate(in Input) Decision {
	switch in.Telemetry {
	case TelemetryAvailable:
	case TelemetryPrometheusUnavailable, TelemetryQueryFailed, TelemetryAccessDenied,
		TelemetryScopeUnprovable, TelemetryNoDCGMSeries, TelemetryNoSeriesForTarget, TelemetryNoGPURequested:
		return suppress(Reason(in.Telemetry))
	default:
		return suppress(ReasonTelemetryUnknown)
	}
	if in.Serving {
		return suppress(ReasonServing)
	}

	windowStart := in.Now.Add(-Window)
	var samples []Sample
	for _, s := range in.Samples {
		if !s.Timestamp.Before(windowStart) && !s.Timestamp.After(in.Now) {
			samples = append(samples, s)
		}
	}
	slices.SortFunc(samples, func(a, b Sample) int { return a.Timestamp.Compare(b.Timestamp) })

	// Identity and sharing continuity use every observation, measured or not:
	// a framebuffer-only reading still shows who held which device.
	var measured []Sample
	for _, s := range samples {
		if measuredActivity(s) {
			measured = append(measured, s)
		}
	}
	if len(measured) == 0 {
		return suppress(ReasonWindowIncomplete)
	}
	latest := measured[len(measured)-1]
	if in.Now.Sub(latest.Timestamp) > MaxSampleAge {
		return suppress(ReasonStale)
	}
	newest := samples[len(samples)-1]
	if r := sharingReason(newest); r != "" {
		return suppress(r)
	}
	if r := attributionReason(newest, in.LivePodUID); r != "" {
		return suppress(r)
	}
	if newest.DeviceUUID == "" {
		return suppress(ReasonDeviceUnknown)
	}

	start := len(samples) - 1
	var breakReason Reason
	for start > 0 {
		if breakReason = segmentBreak(samples[start-1], newest, in.LivePodUID); breakReason != "" {
			break
		}
		start--
	}
	var segment []Sample
	for _, s := range samples[start:] {
		if measuredActivity(s) {
			segment = append(segment, s)
		}
	}

	if len(segment) == 0 || segment[0].Timestamp.Sub(windowStart) > MaxSampleGap {
		if breakReason != "" {
			return suppress(breakReason)
		}
		return suppress(ReasonWindowIncomplete)
	}
	for i := 1; i < len(segment); i++ {
		if segment[i].Timestamp.Sub(segment[i-1].Timestamp) > MaxSampleGap {
			return suppress(ReasonSampleGap)
		}
	}

	p95 := percentile(segment, in.Now, 0.95)
	if p95 >= ActivityThresholdPercent {
		return suppress(ReasonActive)
	}
	if in.ServingUnknown {
		return suppress(ReasonServingUnknown)
	}
	var vram *int64
	for i := len(samples) - 1; i >= start && in.Now.Sub(samples[i].Timestamp) <= MaxSampleAge; i-- {
		if samples[i].VRAMUsedBytes != nil {
			vram = samples[i].VRAMUsedBytes
			break
		}
	}
	return Decision{
		Fire:          true,
		WindowStart:   segment[0].Timestamp,
		WindowEnd:     latest.Timestamp,
		P50Percent:    percentile(segment, in.Now, 0.50),
		P95Percent:    p95,
		VRAMUsedBytes: vram,
	}
}

// measuredActivity treats NaN, infinities and values outside 0–100 as not
// measured, as the telemetry engine does.
func measuredActivity(s Sample) bool {
	v := s.GraphicsActivityPercent
	return v != nil && *v >= 0 && *v <= 100
}

func suppress(r Reason) Decision {
	return Decision{Reason: r}
}

// sharingReason accepts only an exclusive whole GPU. DRA is refused because a
// ResourceClaim can be shared by several Pods and the NVIDIA DRA driver can
// time-slice or MPS-share a device through opaque claim config, neither of
// which the telemetry shows.
func sharingReason(s Sample) Reason {
	if s.MIG {
		return ReasonMIG
	}
	switch s.SharingMode {
	case accelerators.SharingExclusive:
		return ""
	case accelerators.SharingMIG:
		return ReasonMIG
	case accelerators.SharingTimeSliced:
		return ReasonTimeSliced
	case accelerators.SharingMPS:
		return ReasonMPS
	case accelerators.SharingHAMi:
		return ReasonHAMi
	case accelerators.SharingDRA:
		return ReasonDRA
	default:
		return ReasonSharingUnknown
	}
}

func attributionReason(s Sample, livePodUID string) Reason {
	// A reading attributed to no Pod (an idle GPU) has no pod_uid however the
	// exporter is configured, so it must not read as a missing exporter flag.
	switch {
	case s.Provenance == ProvenanceDeviceOnly:
		return ReasonDeviceOnly
	case s.PodUID == "":
		return ReasonNoPodUID
	case s.Provenance == ProvenancePodLabelOnly:
		return ReasonPodLabelOnly
	case s.Provenance != ProvenanceUIDVerified:
		return ReasonDeviceOnly
	case s.PodUID != livePodUID:
		return ReasonPodRecreated
	}
	return ""
}

// segmentBreak reports why prev cannot extend the continuous segment that ends
// at latest.
func segmentBreak(prev, latest Sample, livePodUID string) Reason {
	if r := attributionReason(prev, livePodUID); r != "" {
		return r
	}
	if prev.DeviceUUID == "" {
		return ReasonDeviceUnknown
	}
	if prev.DeviceUUID != latest.DeviceUUID || prev.Node != latest.Node {
		return ReasonMigrated
	}
	if prev.SharingMode != latest.SharingMode || prev.MIG != latest.MIG {
		return ReasonSharingChanged
	}
	return ""
}

// percentile is a time-weighted nearest rank over samples sorted by time: each
// timestamp's reading holds until the next timestamp (the last until end).
// Weighting by time keeps a busy stretch with sparse samples from vanishing
// behind densely sampled quiet ones. Readings that share a timestamp count
// once, at their highest value.
func percentile(samples []Sample, end time.Time, p float64) float64 {
	type point struct {
		at            time.Time
		value, weight float64
	}
	var points []point
	for _, s := range samples {
		v := *s.GraphicsActivityPercent
		if n := len(points); n > 0 && points[n-1].at.Equal(s.Timestamp) {
			points[n-1].value = max(points[n-1].value, v)
			continue
		}
		points = append(points, point{at: s.Timestamp, value: v})
	}
	var total float64
	for i := range points {
		next := end
		if i+1 < len(points) {
			next = points[i+1].at
		}
		points[i].weight = next.Sub(points[i].at).Seconds()
		total += points[i].weight
	}
	slices.SortFunc(points, func(a, b point) int { return cmp.Compare(a.value, b.value) })
	var cum float64
	for _, pt := range points {
		cum += pt.weight
		if cum >= p*total {
			return pt.value
		}
	}
	return points[len(points)-1].value
}
