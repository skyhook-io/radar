package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/prom"
)

// gpuDeviceLimit keeps one Node whole (8 GPUs split into 7 MIG slices is 56
// devices) and cuts only large workloads.
const gpuDeviceLimit = 64

// gpuCoResidentLimit bounds the co-resident Pods named per device.
const gpuCoResidentLimit = 3

// attachGPUTelemetry answers include=gpu with the body the REST Node or
// workload GPU route returns for the same target, served by that route's
// handler so its gate, scope checks and states apply unchanged, then bounded
// for the model by gpuForModel. Group must match the builtin so a look-alike
// CRD kind is refused. The read asks the route to answer no_gpu_requested,
// without querying, for a target that cannot be using a GPU.
func attachGPUTelemetry(ctx context.Context, result map[string]any, kind, group, namespace, name string) {
	wantGroup, _, builtin := k8s.NamespacedBuiltinGVR(kind)
	if kind == "Node" {
		wantGroup, _, builtin = k8s.ClusterOnlyKindGVR(kind)
	}
	if !builtin || group != wantGroup || !slices.Contains(prom.SupportedKinds(), kind) {
		result["gpuError"] = "gpu is available for " + strings.Join(prom.SupportedKinds(), ", ")
		return
	}
	body := prometheuspkg.Routes{Capture: connectionruntime.CaptureMetrics}.GPUTelemetryFor(ctx, kind, namespace, name)
	var parsed prometheuspkg.GPUTelemetryResponse
	switch {
	case json.Unmarshal(body, &parsed) != nil:
		result["gpuError"] = "GPU telemetry read did not complete"
	case parsed.Status != "":
		result["gpu"] = gpuForModel(parsed)
	default:
		result["gpuError"] = parsed.Error
	}
}

type gpuModelDevice struct {
	prometheuspkg.GPUDeviceTelemetry
	CoResidentPodsTotal int `json:"coResidentPodsTotal,omitempty"`
}

type gpuModelSummary struct {
	Devices           int      `json:"devices"`
	Fresh             int      `json:"fresh"`
	Stale             int      `json:"stale"`
	NoComputeReading  int      `json:"noComputeReading"`
	ComputePercentMin *float64 `json:"computePercentMin,omitempty"`
	ComputePercentAvg *float64 `json:"computePercentAvg,omitempty"`
	ComputePercentMax *float64 `json:"computePercentMax,omitempty"`
	FBUsedBytes       int64    `json:"fbUsedBytes,omitempty"`
	FBTotalBytes      int64    `json:"fbTotalBytes,omitempty"`
	FBReadingDevices  int      `json:"fbReadingDevices,omitempty"`
}

// gpuModelAnswer's Devices shadows the embedded response's.
type gpuModelAnswer struct {
	prometheuspkg.GPUTelemetryResponse
	Devices          []gpuModelDevice `json:"devices"`
	Summary          *gpuModelSummary `json:"summary,omitempty"`
	DevicesShown     int              `json:"devicesShown"`
	DevicesTruncated bool             `json:"devicesTruncated,omitempty"`
	Note             string           `json:"note,omitempty"`
}

// gpuForModel bounds the route's body for an AI context. The summary covers
// every device; the list keeps gpuDeviceLimit devices, those without a fresh
// reading and the least used first, so a cut drops only the busiest; each
// device names at most gpuCoResidentLimit co-resident Pods and drops its Pod
// UID history.
func gpuForModel(resp prometheuspkg.GPUTelemetryResponse) gpuModelAnswer {
	all := resp.Devices
	out := gpuModelAnswer{GPUTelemetryResponse: resp, Devices: []gpuModelDevice{}}
	out.GPUTelemetryResponse.Devices = nil
	if len(all) > 0 {
		out.Summary = summarizeGPUDevices(all)
	}
	ordered := slices.Clone(all)
	slices.SortStableFunc(ordered, func(a, b prometheuspkg.GPUDeviceTelemetry) int {
		if c := cmp.Compare(gpuDeviceRank(a), gpuDeviceRank(b)); c != 0 {
			return c
		}
		if a.ComputePercent != nil && b.ComputePercent != nil {
			return cmp.Compare(*a.ComputePercent, *b.ComputePercent)
		}
		return 0
	})
	shown := ordered[:min(len(ordered), gpuDeviceLimit)]
	for _, d := range shown {
		md := gpuModelDevice{GPUDeviceTelemetry: d}
		if len(d.CoResidentPods) > gpuCoResidentLimit {
			md.CoResidentPodsTotal = len(d.CoResidentPods)
			md.CoResidentPods = d.CoResidentPods[:gpuCoResidentLimit]
		}
		md.DistinctPodUIDs = nil
		out.Devices = append(out.Devices, md)
	}
	out.DevicesShown = len(shown)
	if len(all) > len(shown) {
		out.DevicesTruncated = true
		out.Note = fmt.Sprintf("Showing %d of %d devices, those without a fresh reading and the least used first; summary covers all %d. For the others, call get_resource include=gpu on one Pod or Node, or use query_prometheus.", len(shown), len(all), len(all))
	}
	return out
}

// gpuDeviceRank orders stale devices, then fresh ones without a compute
// reading, before measured ones.
func gpuDeviceRank(d prometheuspkg.GPUDeviceTelemetry) int {
	switch {
	case !d.Fresh:
		return 0
	case d.ComputePercent == nil:
		return 1
	default:
		return 2
	}
}

func summarizeGPUDevices(devices []prometheuspkg.GPUDeviceTelemetry) *gpuModelSummary {
	s := &gpuModelSummary{Devices: len(devices)}
	var sum float64
	var measured int
	for _, d := range devices {
		if d.Fresh {
			s.Fresh++
		} else {
			s.Stale++
		}
		if d.ComputePercent == nil {
			s.NoComputeReading++
		} else if d.Fresh {
			v := *d.ComputePercent
			if s.ComputePercentMin == nil || v < *s.ComputePercentMin {
				s.ComputePercentMin = &v
			}
			if s.ComputePercentMax == nil || v > *s.ComputePercentMax {
				s.ComputePercentMax = &v
			}
			sum += v
			measured++
		}
		if d.FBUsedBytes != nil && d.FBTotalBytes != nil {
			s.FBUsedBytes += *d.FBUsedBytes
			s.FBTotalBytes += *d.FBTotalBytes
			s.FBReadingDevices++
		}
	}
	if measured > 0 {
		avg := sum / float64(measured)
		s.ComputePercentAvg = &avg
	}
	return s
}
