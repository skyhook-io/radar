package server

import (
	"cmp"
	"context"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/gpus"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
)

const (
	gpuSortCompute = "compute"
	gpuSortMemory  = "memory"
)

// gpuSortReadWait bounds how long a sorted list waits for the shared fleet
// read, which goes on for later requests. Tests shorten it.
var gpuSortReadWait = 5 * time.Second

// GPUListSort is the sort a /gpus list applied. A list that could not read
// what it was asked to sort by omits it and keeps the default order.
type GPUListSort struct {
	Key string `json:"key"`
	Dir string `json:"dir"`
	// EvaluatedAt is the fleet read's, as in GPUFleetTelemetryResponse, so a UI
	// can show cells from the same read.
	EvaluatedAt int64 `json:"evaluatedAt"`
}

// parseGPUListSort returns nil when no sort is asked for, and a message when
// the request is invalid.
func parseGPUListSort(q url.Values) (*GPUListSort, string) {
	key, dir := q.Get("sort"), q.Get("dir")
	if key == "" {
		return nil, ""
	}
	if key != gpuSortCompute && key != gpuSortMemory {
		return nil, "sort must be compute or memory"
	}
	if dir == "" {
		dir = "desc"
	}
	if dir != "asc" && dir != "desc" {
		return nil, "dir must be asc or desc"
	}
	return &GPUListSort{Key: key, Dir: dir}, ""
}

// gpuSortReadings is the caller's own projection of the shared fleet read, the
// one GET /api/gpus/telemetry gives them; nil when there is none to sort by.
func (s *Server) gpuSortReadings(r *http.Request, snap *gpuClusterSnapshot, selected []string, nodesOnly bool) *gpuReadingIndex {
	if _, denied := s.gpuTelemetryDenied(r, snap, nodesOnly); denied {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), gpuSortReadWait)
	defer cancel()
	fleet, err := gpuFleetTelemetryRead(ctx)
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("[gpus] Listing in the default order, GPU telemetry read failed: %v", err)
		}
		return nil
	}
	if fleet.Status != prometheuspkg.GPUTelemetryAvailable {
		return nil
	}
	return newGPUReadingIndex(projectGPUFleetTelemetry(snap, snap.resolvedRoots, selected, nodesOnly, fleet))
}

// sortDevices keeps rows of one accelerator class together, classes in the
// order they first appear, and sorts inside each class.
func (ix *gpuReadingIndex) sortDevices(rows []gpus.DeviceRow, by GPUListSort) {
	class := map[string]int{}
	for _, row := range rows {
		if _, ok := class[row.ClassID]; !ok {
			class[row.ClassID] = len(class)
		}
	}
	sortGPURows(rows, by.Dir, func(row gpus.DeviceRow) (int, *float64) { return class[row.ClassID], ix.device(row, by.Key) })
}

func (ix *gpuReadingIndex) sortWorkloads(rows []GPUWorkloadRow, by GPUListSort) {
	sortGPURows(rows, by.Dir, func(row GPUWorkloadRow) (int, *float64) { return 0, ix.workload(row, by.Key) })
}

// sortGPURows puts rows without a value last in both directions; ties keep the
// order given.
func sortGPURows[T any](rows []T, dir string, keyOf func(T) (group int, value *float64)) {
	type keyed struct {
		row   T
		group int
		value *float64
	}
	keys := make([]keyed, len(rows))
	for i, row := range rows {
		group, value := keyOf(row)
		keys[i] = keyed{row, group, value}
	}
	slices.SortStableFunc(keys, func(a, b keyed) int {
		if c := cmp.Compare(a.group, b.group); c != 0 {
			return c
		}
		switch {
		case a.value == nil && b.value == nil:
			return 0
		case a.value == nil:
			return 1
		case b.value == nil:
			return -1
		}
		if dir == "asc" {
			return cmp.Compare(*a.value, *b.value)
		}
		return cmp.Compare(*b.value, *a.value)
	})
	for i, k := range keys {
		rows[i] = k.row
	}
}

// gpuReadingIndex finds the number a /gpus Compute or GPU memory cell shows for
// a row. The web cells apply the same rule (telemetryCells.tsx); both run the
// vectors in testdata/gpu_cell_values.json.
type gpuReadingIndex struct {
	evaluatedAt int64
	nodes       map[string][]prometheuspkg.GPUFleetNodeTelemetry
	workloads   map[string]GPUWorkloadTelemetry
}

func newGPUReadingIndex(resp GPUFleetTelemetryResponse) *gpuReadingIndex {
	ix := &gpuReadingIndex{evaluatedAt: resp.EvaluatedAt, nodes: map[string][]prometheuspkg.GPUFleetNodeTelemetry{}, workloads: map[string]GPUWorkloadTelemetry{}}
	if resp.Status != prometheuspkg.GPUTelemetryAvailable {
		return ix
	}
	if !resp.NodesWithheld {
		for _, n := range resp.Nodes {
			ix.nodes[n.Node] = append(ix.nodes[n.Node], n)
		}
	}
	for _, w := range resp.Workloads {
		ix.workloads[w.ID] = w
	}
	return ix
}

func (ix *gpuReadingIndex) device(row gpus.DeviceRow, key string) *float64 {
	isMIG := row.Unit == accelerators.UnitMIGSlice || row.MIGProfile != ""
	switch row.Unit {
	case accelerators.UnitGPU, accelerators.UnitShare, accelerators.UnitVGPU, accelerators.UnitDRADevice:
	default:
		if !isMIG {
			return nil
		}
	}
	if row.Family != accelerators.FamilyGPU || row.Vendor != "NVIDIA" || row.NodeName == "" {
		return nil
	}
	forNode := ix.nodes[row.NodeName]
	if isMIG {
		return migReading(forNode, row.MIGProfile, key)
	}
	for _, n := range forNode {
		if n.Unit == prometheuspkg.GPUMeasurementUnitPhysicalGPU {
			return readingValue(n.GPUReadingSummary, key)
		}
	}
	return nil
}

func migReading(forNode []prometheuspkg.GPUFleetNodeTelemetry, profile, key string) *float64 {
	pick := func(match func(string) bool) []prometheuspkg.GPUFleetNodeTelemetry {
		var out []prometheuspkg.GPUFleetNodeTelemetry
		for _, n := range forNode {
			if n.Unit != prometheuspkg.GPUMeasurementUnitPhysicalGPU && match(n.MIGProfile) {
				out = append(out, n)
			}
		}
		return out
	}
	candidates := pick(func(p string) bool { return profile == "" || p == profile })
	if profile != "" && len(candidates) == 0 {
		candidates = pick(func(p string) bool { return sameMIGProfile(p, profile) })
	}
	var slice, instance *prometheuspkg.GPUReadingSummary
	for i, n := range candidates {
		if n.MIGProfile != candidates[0].MIGProfile {
			return nil
		}
		switch {
		case n.Unit == prometheuspkg.GPUMeasurementUnitMIGSlice && slice == nil:
			slice = &candidates[i].GPUReadingSummary
		case n.Unit == prometheuspkg.GPUMeasurementUnitMIGComputeInstance && instance == nil:
			instance = &candidates[i].GPUReadingSummary
		}
	}
	entry := cmp.Or(slice, instance)
	if entry == nil {
		return nil
	}
	if slice != nil && instance != nil && ((key == gpuSortCompute && slice.ComputeDevices == 0) || (key == gpuSortMemory && slice.MemoryDevices == 0)) {
		entry = instance
	}
	return readingValue(*entry, key)
}

func (ix *gpuReadingIndex) workload(row GPUWorkloadRow, key string) *float64 {
	if len(row.Requests) > 0 && !slices.ContainsFunc(row.Requests, func(e GPUWorkloadRequestEntry) bool { return isNVIDIAKey(e.ResourceKey) }) {
		return nil
	}
	entry, ok := ix.workloads[row.ID]
	if !ok || row.NodeCount == 0 || entry.Reading == nil || (entry.UID != "" && row.UID != "" && entry.UID != row.UID) {
		return nil
	}
	return readingValue(entry.Reading.GPUReadingSummary, key)
}

func readingValue(s prometheuspkg.GPUReadingSummary, key string) *float64 {
	if key == gpuSortCompute {
		return s.ComputeMeanPercent
	}
	if s.FBUsedBytes == nil || s.FBTotalBytes == nil {
		return nil
	}
	used := float64(*s.FBUsedBytes)
	return &used
}

// isNVIDIAKey reads resource keys ("nvidia.com/gpu") and DRA drivers
// ("dra:gpu.nvidia.com").
func isNVIDIAKey(key string) bool {
	domain, _, _ := strings.Cut(strings.TrimPrefix(key, "dra:"), "/")
	domain = strings.ToLower(domain)
	return domain == "nvidia.com" || strings.HasSuffix(domain, ".nvidia.com")
}

var migProfileRE = regexp.MustCompile(`^(\d+)g\.(\d+)gb$`)

// sameMIGProfile allows DCGM and Kubernetes to name one profile differently:
// same compute slices, memory within 1 GB.
func sameMIGProfile(a, b string) bool {
	x := migProfileRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(a)))
	y := migProfileRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(b)))
	if x == nil || y == nil || x[1] != y[1] {
		return false
	}
	gbX, errX := strconv.Atoi(x[2])
	gbY, errY := strconv.Atoi(y[2])
	return errX == nil && errY == nil && gbX-gbY <= 1 && gbY-gbX <= 1
}
