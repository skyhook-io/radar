package gpuadvisory

import (
	"math"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/accelerators"
)

const liveUID = "uid-live"

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// window returns one sample per ExpectedSampleInterval from the window start
// to now, all verified, exclusive, on one device, at the given activity.
func window(activity float64) []Sample {
	var out []Sample
	for ts := now.Add(-Window); !ts.After(now); ts = ts.Add(ExpectedSampleInterval) {
		out = append(out, Sample{
			Timestamp:               ts,
			GraphicsActivityPercent: ptr(activity),
			PodUID:                  liveUID,
			Provenance:              ProvenanceUIDVerified,
			SharingMode:             accelerators.SharingExclusive,
			DeviceUUID:              "GPU-aaaa",
			Node:                    "gpu-node-1",
			VRAMUsedBytes:           ptr(int64(40 << 30)),
		})
	}
	return out
}

// edit applies f to every sample at or after now-ago.
func edit(samples []Sample, ago time.Duration, f func(*Sample)) []Sample {
	cut := now.Add(-ago)
	for i := range samples {
		if !samples[i].Timestamp.Before(cut) {
			f(&samples[i])
		}
	}
	return samples
}

// editBefore applies f to every sample before now-ago.
func editBefore(samples []Sample, ago time.Duration, f func(*Sample)) []Sample {
	cut := now.Add(-ago)
	for i := range samples {
		if samples[i].Timestamp.Before(cut) {
			f(&samples[i])
		}
	}
	return samples
}

func drop(samples []Sample, keep func(Sample) bool) []Sample {
	var out []Sample
	for _, s := range samples {
		if keep(s) {
			out = append(out, s)
		}
	}
	return out
}

func sharing(m accelerators.SharingMode) func(*Sample) {
	return func(s *Sample) { s.SharingMode = m }
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name      string
		telemetry TelemetryStatus
		serving   bool
		samples   []Sample
		want      Reason
	}{
		{name: "fresh measured 0% fires", samples: window(0)},
		{name: "quiet below threshold fires", samples: window(ActivityThresholdPercent - 0.1)},
		{name: "short bursts under 5% of samples still fire", samples: edit(window(0), time.Hour, func(s *Sample) { s.GraphicsActivityPercent = ptr(90.0) })},
		{name: "older samples outside the window are ignored", samples: append(window(0), Sample{
			Timestamp: now.Add(-Window - time.Hour), GraphicsActivityPercent: ptr(99.0), PodUID: "uid-old",
			Provenance: ProvenanceUIDVerified, SharingMode: accelerators.SharingTimeSliced,
		})},

		{name: "prometheus unavailable", telemetry: TelemetryPrometheusUnavailable, samples: window(0), want: ReasonPrometheusUnavailable},
		{name: "query failed", telemetry: TelemetryQueryFailed, samples: window(0), want: ReasonQueryFailed},
		{name: "access denied", telemetry: TelemetryAccessDenied, samples: window(0), want: ReasonAccessDenied},
		{name: "scope unprovable", telemetry: TelemetryScopeUnprovable, samples: window(0), want: ReasonScopeUnprovable},
		{name: "no dcgm series", telemetry: TelemetryNoDCGMSeries, samples: window(0), want: ReasonNoDCGMSeries},
		{name: "no gpu requested", telemetry: TelemetryNoGPURequested, samples: window(0), want: ReasonNoGPURequested},
		{name: "no series for target", telemetry: TelemetryNoSeriesForTarget, samples: window(0), want: ReasonNoSeriesForTarget},
		{name: "unrecognized telemetry state", telemetry: "something_new", samples: window(0), want: ReasonTelemetryUnknown},

		{name: "serving workload", serving: true, samples: window(0), want: ReasonServing},

		{name: "MIG mode", samples: edit(window(0), Window, sharing(accelerators.SharingMIG)), want: ReasonMIG},
		{name: "MIG slice labels on an otherwise exclusive reading", samples: edit(window(0), Window, func(s *Sample) { s.MIG = true }), want: ReasonMIG},
		{name: "time-sliced", samples: edit(window(0), Window, sharing(accelerators.SharingTimeSliced)), want: ReasonTimeSliced},
		{name: "MPS", samples: edit(window(0), Window, sharing(accelerators.SharingMPS)), want: ReasonMPS},
		{name: "HAMi", samples: edit(window(0), Window, sharing(accelerators.SharingHAMi)), want: ReasonHAMi},
		{name: "DRA", samples: edit(window(0), Window, sharing(accelerators.SharingDRA)), want: ReasonDRA},
		{name: "unknown sharing", samples: edit(window(0), Window, sharing(accelerators.SharingUnknown)), want: ReasonSharingUnknown},
		{name: "missing sharing mode", samples: edit(window(0), Window, sharing("")), want: ReasonSharingUnknown},

		{name: "no pod_uid on samples", samples: edit(window(0), Window, func(s *Sample) { s.PodUID = ""; s.Provenance = ProvenancePodLabelOnly }), want: ReasonNoPodUID},
		{name: "pod-label-only attribution", samples: edit(window(0), Window, func(s *Sample) { s.Provenance = ProvenancePodLabelOnly }), want: ReasonPodLabelOnly},
		{name: "device-only attribution", samples: edit(window(0), Window, func(s *Sample) { s.Provenance = ProvenanceDeviceOnly }), want: ReasonDeviceOnly},
		{name: "idle GPU with no Pod on its readings", samples: edit(window(0), Window, func(s *Sample) { s.PodUID = ""; s.Provenance = ProvenanceDeviceOnly }), want: ReasonDeviceOnly},
		{name: "pod_uid missing earlier in the window", samples: editBefore(window(0), 2*time.Hour, func(s *Sample) { s.PodUID = "" }), want: ReasonNoPodUID},
		{name: "latest pod_uid is not the live Pod", samples: edit(window(0), Window, func(s *Sample) { s.PodUID = "uid-other" }), want: ReasonPodRecreated},

		{name: "no GPU UUID on samples", samples: edit(window(0), Window, func(s *Sample) { s.DeviceUUID = "" }), want: ReasonDeviceUnknown},
		{name: "GPU UUID missing earlier in the window", samples: editBefore(window(0), 3*time.Hour, func(s *Sample) { s.DeviceUUID = "" }), want: ReasonDeviceUnknown},
		{name: "Pod recreated mid-window", samples: editBefore(window(0), 3*time.Hour, func(s *Sample) { s.PodUID = "uid-previous" }), want: ReasonPodRecreated},
		{name: "migrated to another device", samples: editBefore(window(0), 3*time.Hour, func(s *Sample) { s.DeviceUUID = "GPU-bbbb" }), want: ReasonMigrated},
		{name: "migrated to another node", samples: editBefore(window(0), 3*time.Hour, func(s *Sample) { s.Node = "gpu-node-2" }), want: ReasonMigrated},
		{name: "sharing changed mid-window", samples: editBefore(window(0), 3*time.Hour, sharing(accelerators.SharingTimeSliced)), want: ReasonSharingChanged},
		{name: "MIG turned off mid-window", samples: editBefore(window(0), 3*time.Hour, func(s *Sample) { s.MIG = true }), want: ReasonSharingChanged},
		{name: "compute-missing reading still breaks sharing continuity", samples: edit(window(0), 3*time.Hour, func(s *Sample) {
			if s.Timestamp.Equal(now.Add(-3 * time.Hour)) {
				s.GraphicsActivityPercent = nil
				s.SharingMode = accelerators.SharingTimeSliced
			}
		}), want: ReasonSharingChanged},
		{name: "compute-missing newest reading from another Pod", samples: append(window(0), Sample{
			Timestamp: now, PodUID: "uid-next", Provenance: ProvenanceUIDVerified,
			SharingMode: accelerators.SharingExclusive, DeviceUUID: "GPU-aaaa", Node: "gpu-node-1",
		}), want: ReasonPodRecreated},
		{name: "reset just inside the gap tolerance still fires", samples: editBefore(window(0), Window-MaxSampleGap, func(s *Sample) { s.PodUID = "uid-previous" })},

		{name: "window too short (young Pod)", samples: drop(window(0), func(s Sample) bool { return s.Timestamp.After(now.Add(-6 * time.Hour)) }), want: ReasonWindowIncomplete},
		{name: "no samples", samples: nil, want: ReasonWindowIncomplete},
		{name: "all values missing", samples: edit(window(0), Window, func(s *Sample) { s.GraphicsActivityPercent = nil }), want: ReasonWindowIncomplete},
		{name: "sample gap larger than the maximum", samples: drop(window(0), func(s Sample) bool {
			return s.Timestamp.Before(now.Add(-5*time.Hour)) || s.Timestamp.After(now.Add(-5*time.Hour+MaxSampleGap+time.Minute))
		}), want: ReasonSampleGap},
		{name: "missing values are a gap, not 0%", samples: edit(window(0), 5*time.Hour, func(s *Sample) {
			if s.Timestamp.Before(now.Add(-4 * time.Hour)) {
				s.GraphicsActivityPercent = nil
			}
		}), want: ReasonSampleGap},
		{name: "NaN values are missing, not 0%", samples: edit(window(0), 5*time.Hour, func(s *Sample) {
			if s.Timestamp.Before(now.Add(-4 * time.Hour)) {
				s.GraphicsActivityPercent = ptr(math.NaN())
			}
		}), want: ReasonSampleGap},
		{name: "negative values are missing, not quiet", samples: window(-1), want: ReasonWindowIncomplete},
		{name: "out-of-range values are a gap", samples: edit(window(0), 5*time.Hour, func(s *Sample) {
			if s.Timestamp.Before(now.Add(-4 * time.Hour)) {
				s.GraphicsActivityPercent = ptr(math.Inf(1))
			}
		}), want: ReasonSampleGap},
		{name: "sparsely sampled busy stretch still counts by time", samples: drop(
			edit(window(0), 3*time.Hour, func(s *Sample) {
				if s.Timestamp.Before(now.Add(-time.Hour)) {
					s.GraphicsActivityPercent = ptr(80.0)
				}
			}),
			func(s Sample) bool {
				busy := !s.Timestamp.Before(now.Add(-3*time.Hour)) && s.Timestamp.Before(now.Add(-time.Hour))
				return !busy || s.Timestamp.Minute()%10 == 0
			}), want: ReasonActive},
		{name: "busy duplicate at each timestamp counts (busy first)", samples: append(window(80), window(0)...), want: ReasonActive},
		{name: "busy duplicate at each timestamp counts (quiet first)", samples: append(window(0), window(80)...), want: ReasonActive},
		{name: "duplicated quiet readings do not dilute a busy stretch", samples: func() []Sample {
			busy := edit(window(0), 2*time.Hour, func(s *Sample) { s.GraphicsActivityPercent = ptr(80.0) })
			return append(busy, drop(window(0), func(s Sample) bool { return s.Timestamp.Before(now.Add(-2 * time.Hour)) })...)
		}(), want: ReasonActive},
		{name: "gap at the maximum is tolerated", samples: drop(window(0), func(s Sample) bool {
			return !s.Timestamp.After(now.Add(-5*time.Hour)) || !s.Timestamp.Before(now.Add(-5*time.Hour+MaxSampleGap))
		})},
		{name: "stale data", samples: drop(window(0), func(s Sample) bool { return s.Timestamp.Before(now.Add(-MaxSampleAge - time.Minute)) }), want: ReasonStale},

		{name: "activity at threshold", samples: window(ActivityThresholdPercent), want: ReasonActive},
		{name: "busy GPU", samples: window(80), want: ReasonActive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			telemetry := tt.telemetry
			if telemetry == "" {
				telemetry = TelemetryAvailable
			}
			got := Evaluate(Input{Now: now, Telemetry: telemetry, LivePodUID: liveUID, Serving: tt.serving, Samples: tt.samples})
			if got.Reason != tt.want || got.Fire != (tt.want == "") {
				t.Fatalf("got fire=%v reason=%q, want reason %q", got.Fire, got.Reason, tt.want)
			}
		})
	}
}

func TestEvaluateFireFacts(t *testing.T) {
	samples := window(1)
	samples = edit(samples, 2*time.Hour, func(s *Sample) { s.GraphicsActivityPercent = ptr(3.0) })
	got := Evaluate(Input{Now: now, Telemetry: TelemetryAvailable, LivePodUID: liveUID, Samples: samples})
	if !got.Fire {
		t.Fatalf("want fire, got %q", got.Reason)
	}
	if !got.WindowStart.Equal(now.Add(-Window)) || !got.WindowEnd.Equal(now) {
		t.Errorf("window = %v..%v", got.WindowStart, got.WindowEnd)
	}
	if got.P50Percent != 1 || got.P95Percent != 3 {
		t.Errorf("p50=%v p95=%v, want 1 and 3", got.P50Percent, got.P95Percent)
	}
	if got.VRAMUsedBytes == nil || *got.VRAMUsedBytes != 40<<30 {
		t.Errorf("vram = %v", got.VRAMUsedBytes)
	}
}

func TestEvaluateUnsortedSamples(t *testing.T) {
	samples := window(0)
	for i, j := 0, len(samples)-1; i < j; i, j = i+1, j-1 {
		samples[i], samples[j] = samples[j], samples[i]
	}
	if got := Evaluate(Input{Now: now, Telemetry: TelemetryAvailable, LivePodUID: liveUID, Samples: samples}); !got.Fire {
		t.Fatalf("want fire, got %q", got.Reason)
	}
}

func TestConstants(t *testing.T) {
	if Window != 24*time.Hour || ExpectedSampleInterval != time.Minute || MaxSampleGap != 10*time.Minute ||
		MaxSampleAge != 5*time.Minute || ActivityThresholdPercent != 5 {
		t.Fatal("advisory defaults changed; update docs and callers deliberately")
	}
	if !(ExpectedSampleInterval <= MaxSampleAge && MaxSampleAge <= MaxSampleGap && MaxSampleGap < Window) {
		t.Fatal("sampling constants must satisfy interval <= max age <= max gap < window")
	}
}

func TestEvaluateVRAMFromNewestReading(t *testing.T) {
	newer := append(window(0), Sample{
		Timestamp: now, PodUID: liveUID, Provenance: ProvenanceUIDVerified,
		SharingMode: accelerators.SharingExclusive, DeviceUUID: "GPU-aaaa", Node: "gpu-node-1",
		VRAMUsedBytes: ptr(int64(41 << 30)),
	})
	newer = edit(newer, time.Minute, func(s *Sample) {
		if s.GraphicsActivityPercent != nil {
			s.VRAMUsedBytes = nil
		}
	})
	stale := edit(window(0), MaxSampleAge, func(s *Sample) { s.VRAMUsedBytes = nil })
	for _, tt := range []struct {
		name    string
		samples []Sample
		want    *int64
	}{
		{name: "framebuffer-only reading newer than compute", samples: newer, want: ptr(int64(41 << 30))},
		{name: "no fresh framebuffer reading", samples: stale, want: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(Input{Now: now, Telemetry: TelemetryAvailable, LivePodUID: liveUID, Samples: tt.samples})
			if !got.Fire {
				t.Fatalf("want fire, got %q", got.Reason)
			}
			if (got.VRAMUsedBytes == nil) != (tt.want == nil) || (got.VRAMUsedBytes != nil && *got.VRAMUsedBytes != *tt.want) {
				t.Errorf("vram = %v, want %v", got.VRAMUsedBytes, tt.want)
			}
		})
	}
}

func TestEvaluateServingUnknownOnlyWithholdsAFire(t *testing.T) {
	for _, tt := range []struct {
		name    string
		serving bool
		samples []Sample
		want    Reason
	}{
		{name: "quiet", samples: window(0), want: ReasonServingUnknown},
		{name: "busy", samples: window(50), want: ReasonActive},
		{name: "shared", samples: edit(window(0), Window, func(s *Sample) { s.SharingMode = accelerators.SharingTimeSliced }), want: ReasonTimeSliced},
		{name: "known serving wins", serving: true, samples: window(0), want: ReasonServing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(Input{Now: now, Telemetry: TelemetryAvailable, LivePodUID: liveUID, Serving: tt.serving, ServingUnknown: true, Samples: tt.samples})
			if got.Fire || got.Reason != tt.want {
				t.Fatalf("got fire=%v reason=%q, want reason %q", got.Fire, got.Reason, tt.want)
			}
		})
	}
}
