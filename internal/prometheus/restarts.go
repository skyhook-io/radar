package prometheus

import (
	"math"
	"sort"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
)

type restartSeriesKey struct {
	namespace string
	pod       string
	container string
}

type restartDeltaPoint struct {
	timestamp int64
	delta     float64
}

// normalizeRestartCounterResult turns cumulative per-container restart counter
// series into monotonic cumulative-in-window series keyed by (pod, namespace,
// container).
//
// Why cumulative-in-window instead of rolling [1h] or raw counters:
//   - A rolling [1h] window loses restarts whenever new restarts enter the
//     window in the same step that old ones age out (a steady CrashLoopBackOff
//     at 12h/10m step appears nearly flat).
//   - Raw cumulative counters lack pod creation/UID context on the client, so
//     young pods born inside the window lose restarts that happened before the
//     first evaluated step (making 7d report fewer restarts than 24h), and
//     reused StatefulSet pod names bleed previous-incarnation counts.
//   - Returning monotonic cumulative-in-window counts preserves wire
//     compatibility with both new and older frontends that compute positive
//     step deltas, while keeping flat-zero series non-empty so GKE fallback
//     and empty-result diagnostics stay accurate.
func normalizeRestartCounterResult(result *prom.QueryResult, pods *PodScope, start, end time.Time, uidlessLookback time.Duration) *prom.QueryResult {
	if result == nil {
		return nil
	}
	out := &prom.QueryResult{
		ResultType:  result.ResultType,
		Series:      make([]prom.Series, 0, len(result.Series)),
		Annotations: result.Annotations,
	}
	if len(result.Series) == 0 {
		return out
	}

	expectedUID := map[string]string{}
	createdAt := map[string]time.Time{}
	if pods != nil {
		for _, id := range pods.Identities {
			if id.Name != "" && id.UID != "" {
				expectedUID[id.Name] = id.UID
			}
		}
		for pod, ts := range pods.Created {
			if pod != "" && !ts.IsZero() {
				createdAt[pod] = ts
			}
		}
	}

	var keys []restartSeriesKey
	grouped := make(map[restartSeriesKey][]prom.Series)
	for _, s := range result.Series {
		key := restartSeriesKey{
			namespace: s.Labels["namespace"],
			pod:       s.Labels["pod"],
			container: s.Labels["container"],
		}
		if _, exists := grouped[key]; !exists {
			keys = append(keys, key)
		}
		grouped[key] = append(grouped[key], s)
	}

	for _, key := range keys {
		pts := normalizeContainerGroup(grouped[key], expectedUID[key.pod], createdAt[key.pod], start, end, uidlessLookback)
		if len(pts) == 0 {
			continue
		}
		labels := make(map[string]string, 3)
		if key.pod != "" {
			labels["pod"] = key.pod
		}
		if key.namespace != "" {
			labels["namespace"] = key.namespace
		}
		if key.container != "" {
			labels["container"] = key.container
		}
		out.Series = append(out.Series, prom.Series{
			Labels:     labels,
			DataPoints: pts,
		})
	}
	return out
}

// normalizeContainerGroup selects the valid incarnation series for one
// (namespace, pod, container) group, deduplicates any duplicate rows sharing
// the same UID by max per timestamp, and returns cumulative-in-window points.
func normalizeContainerGroup(group []prom.Series, wantUID string, created, start, end time.Time, uidlessLookback time.Duration) []prom.DataPoint {
	var uidOrder []string
	byUID := make(map[string][]prom.DataPoint)
	var uidlessPoints []prom.DataPoint

	for _, s := range group {
		if uid := s.Labels["uid"]; uid != "" {
			if _, exists := byUID[uid]; !exists {
				uidOrder = append(uidOrder, uid)
			}
			byUID[uid] = append(byUID[uid], s.DataPoints...)
		} else {
			uidlessPoints = append(uidlessPoints, s.DataPoints...)
		}
	}

	if wantUID != "" {
		// Prefer the matching current UID when it yields valid samples.
		if raw, ok := byUID[wantUID]; ok {
			if pts := normalizeSingleIncarnation(raw, created, true, start, end, uidlessLookback); len(pts) > 0 {
				return pts
			}
		}
		// Never accept mismatched non-empty UIDs (those belong to other pod
		// incarnations). If a UID-less series exists (e.g., relabeling dropped
		// uid on the current pod), allow it only under strict created+lookback
		// trimming so old incarnations cannot bleed across.
		if len(uidlessPoints) > 0 {
			return normalizeSingleIncarnation(uidlessPoints, created, false, start, end, uidlessLookback)
		}
		return nil
	}

	// Unknown current UID (e.g., pod absent from cache): prefer UID-tagged
	// incarnations when they yield valid samples, normalizing each distinct UID
	// independently before merging deltas so incarnations don't cross-contaminate
	// baselines.
	if len(uidOrder) > 0 {
		if len(uidOrder) == 1 {
			if pts := normalizeSingleIncarnation(byUID[uidOrder[0]], created, true, start, end, uidlessLookback); len(pts) > 0 {
				return pts
			}
		} else {
			incarnations := make([][]prom.DataPoint, len(uidOrder))
			for i, uid := range uidOrder {
				incarnations[i] = byUID[uid]
			}
			if pts := normalizeAndMergeIncarnations(incarnations, created, true, start, end, uidlessLookback); len(pts) > 0 {
				return pts
			}
		}
	}
	if len(uidlessPoints) > 0 {
		return normalizeSingleIncarnation(uidlessPoints, created, false, start, end, uidlessLookback)
	}
	return nil
}

func normalizeSingleIncarnation(raw []prom.DataPoint, created time.Time, uidVerified bool, start, end time.Time, uidlessLookback time.Duration) []prom.DataPoint {
	deltas, needsLeadingZero := incarnationDeltas(raw, created, uidVerified, start, end, uidlessLookback)
	if len(deltas) == 0 {
		return nil
	}
	return deltasToCumulative(deltas, needsLeadingZero)
}

func normalizeAndMergeIncarnations(incarnations [][]prom.DataPoint, created time.Time, uidVerified bool, start, end time.Time, uidlessLookback time.Duration) []prom.DataPoint {
	byTS := make(map[int64]float64)
	var firstAnchoredTS int64
	var anyAnchored bool
	for _, raw := range incarnations {
		deltas, needsLeadingZero := incarnationDeltas(raw, created, uidVerified, start, end, uidlessLookback)
		if len(deltas) == 0 {
			continue
		}
		if needsLeadingZero && deltas[0].delta > 0 {
			anyAnchored = true
			if firstAnchoredTS == 0 || deltas[0].timestamp < firstAnchoredTS {
				firstAnchoredTS = deltas[0].timestamp
			}
		}
		for _, d := range deltas {
			byTS[d.timestamp] += d.delta
		}
	}
	if len(byTS) == 0 {
		return nil
	}
	timestamps := make([]int64, 0, len(byTS))
	for ts := range byTS {
		timestamps = append(timestamps, ts)
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })
	merged := make([]restartDeltaPoint, len(timestamps))
	for i, ts := range timestamps {
		merged[i] = restartDeltaPoint{timestamp: ts, delta: byTS[ts]}
	}
	return deltasToCumulative(merged, anyAnchored && merged[0].timestamp == firstAnchoredTS)
}

func incarnationDeltas(raw []prom.DataPoint, created time.Time, uidVerified bool, start, end time.Time, uidlessLookback time.Duration) ([]restartDeltaPoint, bool) {
	if len(raw) == 0 {
		return nil, false
	}

	var hasCutoff bool
	var cutoff int64
	var cutoffExclusive bool
	if !created.IsZero() {
		hasCutoff = true
		if uidVerified {
			cutoff = created.Unix()
			cutoffExclusive = false // drop ts < created
		} else {
			// UID-less series can carry forward an earlier incarnation's value
			// across the query's bounded lookback after a pod name is reused.
			cutoff = created.Add(uidlessLookback).Unix()
			cutoffExclusive = true // drop ts <= created + lookback
		}
	}
	hasEnd := !end.IsZero()
	endUnix := end.Unix()
	hasStart := !start.IsZero()
	startUnix := start.Unix()

	clean := make([]prom.DataPoint, 0, len(raw))
	for _, dp := range raw {
		if math.IsNaN(dp.Value) || math.IsInf(dp.Value, 0) || dp.Value < 0 {
			continue
		}
		if hasEnd && dp.Timestamp > endUnix {
			continue
		}
		if hasCutoff {
			if cutoffExclusive && dp.Timestamp <= cutoff {
				continue
			}
			if !cutoffExclusive && dp.Timestamp < cutoff {
				continue
			}
		}
		clean = append(clean, prom.DataPoint{
			Timestamp: dp.Timestamp,
			Value:     math.Round(dp.Value),
		})
	}
	if len(clean) == 0 {
		return nil, false
	}
	sort.Slice(clean, func(i, j int) bool { return clean[i].Timestamp < clean[j].Timestamp })

	// Collapse duplicate timestamps (e.g., duplicate scrape rows with the same
	// UID) by taking the highest counter observed at that timestamp.
	dedup := clean[:0]
	for _, dp := range clean {
		if n := len(dedup); n > 0 && dedup[n-1].Timestamp == dp.Timestamp {
			if dp.Value > dedup[n-1].Value {
				dedup[n-1].Value = dp.Value
			}
			continue
		}
		dedup = append(dedup, dp)
	}

	bornInWindow := !created.IsZero() && (!hasStart || !created.Before(start))
	hasBaseline := bornInWindow
	highWater := 0.0

	deltas := make([]restartDeltaPoint, 0, len(dedup))
	for _, dp := range dedup {
		val := dp.Value
		// Samples snapped before `start` (e.g., backend grid alignment) advance
		// the pre-window baseline without emitting pre-window restarts.
		if hasStart && dp.Timestamp < startUnix {
			if !hasBaseline || val > highWater {
				hasBaseline = true
				highWater = val
			}
			continue
		}

		if !hasBaseline {
			hasBaseline = true
			highWater = val
			deltas = append(deltas, restartDeltaPoint{timestamp: dp.Timestamp, delta: 0})
			continue
		}

		// Monotonic high-water mark per pod incarnation: HA scraper lag
		// (20 -> 19 -> 20) and spurious zero blips (20 -> 0 -> 19 -> 20) never
		// fabricate restarts, while genuine increases across scrape gaps
		// (20 -> gap -> 29) are preserved.
		if val > highWater {
			delta := val - highWater
			highWater = val
			deltas = append(deltas, restartDeltaPoint{timestamp: dp.Timestamp, delta: delta})
		} else {
			deltas = append(deltas, restartDeltaPoint{timestamp: dp.Timestamp, delta: 0})
		}
	}
	if len(deltas) == 0 {
		return nil, false
	}
	return deltas, deltas[0].delta > 0
}

func deltasToCumulative(deltas []restartDeltaPoint, needsLeadingZero bool) []prom.DataPoint {
	pts := make([]prom.DataPoint, 0, len(deltas)+1)
	if needsLeadingZero && deltas[0].delta > 0 {
		// Place the zero baseline immediately before the first observed sample
		// so every point stays within the trimmed lifetime window while still
		// exposing the initial jump (0 -> deltas[0].delta) at deltas[0].timestamp.
		pts = append(pts, prom.DataPoint{Timestamp: deltas[0].timestamp - 1, Value: 0})
	}
	var cumulative float64
	for _, d := range deltas {
		cumulative += d.delta
		pts = append(pts, prom.DataPoint{Timestamp: d.timestamp, Value: cumulative})
	}
	return pts
}
