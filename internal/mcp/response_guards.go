package mcp

import (
	"fmt"
	"sort"
	"strings"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

// Large ConfigMaps (init scripts, bundled JSON configs) can dominate a
// get_resource response with tens of KB the agent rarely needs in full.
// Values are truncated only when the total data size is genuinely large, and
// always with an explicit warning — silent truncation would read as "that's
// the whole value".
const (
	configMapGuardTotalBytes  = 16 * 1024
	configMapGuardValueBytes  = 8 * 1024
	maxMultiPodLogBundleBytes = 32 * 1024
	// maxFallbackPinBytes bounds Pass 1's fair-floor reservation for fallback/
	// tail-only streams so healthy streams with giant JSON INFO blobs cannot
	// exhaust the 32 KiB cap while unpatterned crashes ("Killed", "Migration
	// failed") still survive noisy sidecar ERROR bursts.
	maxFallbackPinBytes = 1024
	// maxOmittedSentinelBytes reserves budget for "... (N lines omitted) ...\n"
	// markers whenever capping introduces an internal gap between kept lines.
	maxOmittedSentinelBytes = 36
	// configMapGuardValueFloor bounds how far the per-value cap tightens when
	// many medium values blow the total budget — below this, values stop
	// being readable at all.
	configMapGuardValueFloor = 512
)

type multiPodLogBundleCap struct {
	Truncated             bool
	ShownLines            int
	TotalLines            int
	ShownPods             int
	TotalPods             int
	FirstOmittedPod       string
	FirstOmittedContainer string
	FirstOmittedBundle    int
}

// capMultiPodLogBundles keeps aggregate log responses from consuming the
// agent's context window. Within the 32 KiB cap it preserves evidence by
// severity and stream fairness: Pass 1 gives every stream a single highest-
// severity representative line (Fatal -> Error -> Warn -> <=1 KiB fallback/
// tail) so noisy sidecars cannot starve unpatterned crashing containers and
// healthy INFO lines cannot evict previous crashes; Pass 2 fills remaining
// budget breadth-first by descending tier; Pass 3 fills trailing Tail lines.
// Internal gap markers reserve bytes as lines are selected so returned bytes
// (including sentinels) never exceed 32 KiB and gaps are never silently erased.
func capMultiPodLogBundles(bundles ...[]podLogEntry) ([][]podLogEntry, multiPodLogBundleCap) {
	stats := multiPodLogBundleCap{FirstOmittedBundle: -1}
	totalBytes := 0
	totalPods := map[string]struct{}{}
	activeStreams := 0
	streamHasReal := make([][]bool, len(bundles))
	streamCountTailInCoverage := make([][]bool, len(bundles))
	for bi, bundle := range bundles {
		streamHasReal[bi] = make([]bool, len(bundle))
		streamCountTailInCoverage[bi] = make([]bool, len(bundle))
		for ei, entry := range bundle {
			hasRealLines := false
			hasRealTail := false
			for _, line := range entry.Logs.Lines {
				totalBytes += len(line) + 1
				if aicontext.IsOmittedLogSentinel(line) {
					continue
				}
				hasRealLines = true
				stats.TotalLines++
			}
			for _, line := range entry.Logs.Tail {
				totalBytes += len(line) + 1
				if aicontext.IsOmittedLogSentinel(line) {
					continue
				}
				hasRealTail = true
			}
			if !hasRealLines && hasRealTail {
				// Tail-only stream: Tail IS the stream's diagnostic surface.
				// When a stream also has Lines, bonus Tail context stays inside
				// the 32 KiB cap without marking diagnostic Lines truncated.
				streamCountTailInCoverage[bi][ei] = true
				for _, line := range entry.Logs.Tail {
					if !aicontext.IsOmittedLogSentinel(line) {
						stats.TotalLines++
					}
				}
			}
			if hasRealLines || hasRealTail {
				streamHasReal[bi][ei] = true
				activeStreams++
				totalPods[entry.Pod] = struct{}{}
			}
		}
	}
	stats.TotalPods = len(totalPods)
	if totalBytes <= maxMultiPodLogBundleBytes {
		stats.ShownLines = stats.TotalLines
		stats.ShownPods = stats.TotalPods
		return bundles, stats
	}

	capped := make([][]podLogEntry, len(bundles))
	keptLineIdx := make([][]map[int]bool, len(bundles))
	keptTailIdx := make([][]map[int]bool, len(bundles))
	streamKeptCount := make([][]int, len(bundles))
	for bi, bundle := range bundles {
		capped[bi] = make([]podLogEntry, len(bundle))
		keptLineIdx[bi] = make([]map[int]bool, len(bundle))
		keptTailIdx[bi] = make([]map[int]bool, len(bundle))
		streamKeptCount[bi] = make([]int, len(bundle))
		copy(capped[bi], bundle)
		for ei, entry := range bundle {
			if len(entry.Logs.Lines) > 0 {
				keptLineIdx[bi][ei] = make(map[int]bool)
			}
			if len(entry.Logs.Tail) > 0 {
				keptTailIdx[bi][ei] = make(map[int]bool)
			}
		}
	}

	usedBytes := 0
	shownPods := map[string]struct{}{}
	recordOmitted := func(bi int, entry podLogEntry) {
		if stats.FirstOmittedBundle < 0 {
			stats.FirstOmittedPod = entry.Pod
			stats.FirstOmittedContainer = entry.Container
			stats.FirstOmittedBundle = bi
		}
	}

	// gapDelta computes how many internal gap sentinels inserting idx into kept
	// adds (+1), removes (-1), or leaves unchanged (0). When src starts or ends
	// with an explicit omission marker, the first kept line also reserves
	// marker slot(s) so leading/terminal omission is preserved on reassembly.
	gapDelta := func(kept map[int]bool, src []string, idx int) int {
		if len(kept) == 0 {
			markers := 0
			if len(src) > 0 && aicontext.IsOmittedLogSentinel(src[0]) {
				markers++
			}
			if len(src) > 1 && aicontext.IsOmittedLogSentinel(src[len(src)-1]) {
				markers++
			}
			return markers
		}
		leftAdj := idx > 0 && kept[idx-1]
		rightAdj := idx+1 < len(src) && kept[idx+1]
		if leftAdj && rightAdj {
			return -1
		}
		if leftAdj || rightAdj {
			return 0
		}
		return 1
	}

	tryKeepLine := func(bi, ei, idx int, entry podLogEntry) bool {
		if keptLineIdx[bi][ei][idx] || aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) {
			return false
		}
		line := entry.Logs.Lines[idx]
		deltaBytes := len(line) + 1 + gapDelta(keptLineIdx[bi][ei], entry.Logs.Lines, idx)*maxOmittedSentinelBytes
		if usedBytes+deltaBytes > maxMultiPodLogBundleBytes {
			recordOmitted(bi, entry)
			return false
		}
		keptLineIdx[bi][ei][idx] = true
		usedBytes += deltaBytes
		stats.ShownLines++
		streamKeptCount[bi][ei]++
		shownPods[entry.Pod] = struct{}{}
		return true
	}
	tryKeepTail := func(bi, ei, idx int, entry podLogEntry) bool {
		if keptTailIdx[bi][ei][idx] || aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) {
			return false
		}
		line := entry.Logs.Tail[idx]
		deltaBytes := len(line) + 1 + gapDelta(keptTailIdx[bi][ei], entry.Logs.Tail, idx)*maxOmittedSentinelBytes
		if usedBytes+deltaBytes > maxMultiPodLogBundleBytes {
			if streamCountTailInCoverage[bi][ei] {
				recordOmitted(bi, entry)
			}
			return false
		}
		keptTailIdx[bi][ei][idx] = true
		usedBytes += deltaBytes
		if streamCountTailInCoverage[bi][ei] {
			stats.ShownLines++
		}
		streamKeptCount[bi][ei]++
		shownPods[entry.Pod] = struct{}{}
		return true
	}

	lineTierAt := func(entry podLogEntry, idx int) aicontext.LogLineTier {
		if len(entry.lineTiers) == len(entry.Logs.Lines) {
			return entry.lineTiers[idx]
		}
		if entry.Logs.Fallback {
			return aicontext.LogTierNormal
		}
		return aicontext.LogTierError
	}

	// Bound Pass 1 per-stream admission to a true fair share without an upward
	// 1 KiB clamp so >32 active streams (e.g. 10 pods x 2 containers x 2 bundles)
	// cannot exhaust 32 KiB before logsPrevious streams receive a line.
	pass1PerStreamCap := maxMultiPodLogBundleBytes
	if activeStreams > 1 {
		pass1PerStreamCap = max(128, maxMultiPodLogBundleBytes/activeStreams)
	}
	fairFallbackCap := min(maxFallbackPinBytes, pass1PerStreamCap)

	admitRepresentative := func(tier aicontext.LogLineTier, capBytes int, overflowPass bool) {
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				// On an overflow pass, still admit a deferred primary
				// crashLineIdx of this tier even if a shorter secondary line
				// from the same stream was kept in the fair-share pass.
				if entry.hasCrashLine && entry.crashLineIdx >= 0 && entry.crashLineIdx < len(entry.Logs.Lines) &&
					!keptLineIdx[bi][ei][entry.crashLineIdx] &&
					!aicontext.IsOmittedLogSentinel(entry.Logs.Lines[entry.crashLineIdx]) &&
					lineTierAt(entry, entry.crashLineIdx) == tier &&
					len(entry.Logs.Lines[entry.crashLineIdx])+1 <= capBytes {
					if tryKeepLine(bi, ei, entry.crashLineIdx, entry) {
						continue
					}
				}
				if streamKeptCount[bi][ei] > 0 {
					continue
				}
				if overflowPass && capBytes == pass1PerStreamCap {
					continue
				}
				for idx := len(entry.Logs.Lines) - 1; idx >= 0; idx-- {
					if aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) {
						continue
					}
					if lineTierAt(entry, idx) == tier && len(entry.Logs.Lines[idx])+1 <= capBytes {
						if tryKeepLine(bi, ei, idx, entry) {
							break
						}
					}
				}
			}
		}
	}

	// Pass 1a: Fatal representatives (fair share first, then overflow so large
	// FATALs always beat lower tiers).
	admitRepresentative(aicontext.LogTierFatal, pass1PerStreamCap, false)
	if pass1PerStreamCap < maxMultiPodLogBundleBytes {
		admitRepresentative(aicontext.LogTierFatal, maxMultiPodLogBundleBytes, true)
	}

	// Pass 1b/1c: Fair-share Error and Warn representatives across all streams.
	admitRepresentative(aicontext.LogTierError, pass1PerStreamCap, false)
	admitRepresentative(aicontext.LogTierWarn, pass1PerStreamCap, false)

	// Pass 1d: Fair floor for streams that still have zero kept lines (e.g. an
	// unpatterned "Killed" / "Migration failed" fallback or tail-only crash)
	// BEFORE Error/Warn oversized overflow redistribution so individually huge
	// WARN lines cannot starve an unpatterned crashing stream.
	for bi, bundle := range bundles {
		for ei, entry := range bundle {
			if streamKeptCount[bi][ei] > 0 {
				continue
			}
			if entry.hasCrashLine && entry.crashLineIdx >= 0 && entry.crashLineIdx < len(entry.Logs.Lines) &&
				!aicontext.IsOmittedLogSentinel(entry.Logs.Lines[entry.crashLineIdx]) &&
				len(entry.Logs.Lines[entry.crashLineIdx])+1 <= fairFallbackCap {
				if tryKeepLine(bi, ei, entry.crashLineIdx, entry) {
					continue
				}
			}
			pinned := false
			for idx := len(entry.Logs.Lines) - 1; idx >= 0; idx-- {
				if aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) {
					continue
				}
				if len(entry.Logs.Lines[idx])+1 <= fairFallbackCap {
					if tryKeepLine(bi, ei, idx, entry) {
						pinned = true
						break
					}
				}
			}
			if !pinned && streamCountTailInCoverage[bi][ei] {
				for idx := len(entry.Logs.Tail) - 1; idx >= 0; idx-- {
					if aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) {
						continue
					}
					if len(entry.Logs.Tail[idx])+1 <= fairFallbackCap {
						if tryKeepTail(bi, ei, idx, entry) {
							break
						}
					}
				}
			}
		}
	}

	// Pass 2 helper: breadth-first across streams for a matched tier, tail-first.
	fillLinesForTier := func(tier aicontext.LogLineTier) {
		queues := make([][][]int, len(bundles))
		for bi, bundle := range bundles {
			queues[bi] = make([][]int, len(bundle))
			for ei, entry := range bundle {
				var q []int
				for idx := len(entry.Logs.Lines) - 1; idx >= 0; idx-- {
					if keptLineIdx[bi][ei][idx] || aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) {
						continue
					}
					if lineTierAt(entry, idx) == tier {
						q = append(q, idx)
					}
				}
				queues[bi][ei] = q
			}
		}
		for round := 0; ; round++ {
			found := false
			for bi, bundle := range bundles {
				for ei, entry := range bundle {
					q := queues[bi][ei]
					if round >= len(q) {
						continue
					}
					found = true
					tryKeepLine(bi, ei, q[round], entry)
				}
			}
			if !found {
				break
			}
		}
	}

	// Pass 1e (Error): Oversized Error representatives (> pass1PerStreamCap)
	// run ahead of Pass 2a so a crashing container whose only ERROR exceeds
	// fair-share still gets a representative line before secondary FATALs fill
	// the remaining budget.
	if pass1PerStreamCap < maxMultiPodLogBundleBytes {
		admitRepresentative(aicontext.LogTierError, maxMultiPodLogBundleBytes, true)
	}

	// Pass 2a: Secondary FATAL lines outrank oversized Warn overflow and
	// trailing INFO tails.
	fillLinesForTier(aicontext.LogTierFatal)

	// Pass 1e (Warn): Oversized Warn representatives (> pass1PerStreamCap).
	if pass1PerStreamCap < maxMultiPodLogBundleBytes {
		admitRepresentative(aicontext.LogTierWarn, maxMultiPodLogBundleBytes, true)
	}

	// Pass 1f: Preserve one trailing Tail representative for streams that need
	// it (WARN-only + "Killed" exit, or panic/traceback preserveTailHead streams
	// where the first Tail frame is goroutine 1 / top stack frame), without
	// letting healthy INFO tails on Error/Fatal streams evict secondary FATALs.
	streamHasHighTier := func(bi, ei int, entry podLogEntry) bool {
		for idx := range keptLineIdx[bi][ei] {
			if lineTierAt(entry, idx) >= aicontext.LogTierError {
				return true
			}
		}
		return false
	}
	for bi, bundle := range bundles {
		for ei, entry := range bundle {
			if len(entry.Logs.Tail) == 0 || len(keptTailIdx[bi][ei]) > 0 {
				continue
			}
			if entry.preserveTailHead {
				for idx := 0; idx < len(entry.Logs.Tail); idx++ {
					if aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) {
						continue
					}
					if len(entry.Logs.Tail[idx])+1 <= fairFallbackCap {
						if tryKeepTail(bi, ei, idx, entry) {
							break
						}
					}
				}
				continue
			}
			if streamHasHighTier(bi, ei, entry) {
				continue
			}
			for idx := len(entry.Logs.Tail) - 1; idx >= 0; idx-- {
				if aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) {
					continue
				}
				if len(entry.Logs.Tail[idx])+1 <= fairFallbackCap {
					if tryKeepTail(bi, ei, idx, entry) {
						break
					}
				}
			}
		}
	}

	// Pass 2b: Secondary ERROR lines.
	fillLinesForTier(aicontext.LogTierError)

	// Pass 2c: Preserve panic/traceback head frames in Tail ahead of other
	// pods' secondary WARN lines (walking head-first so goroutine 1 / top stack
	// frames survive 32 KiB multi-pod pressure).
	for round := 0; ; round++ {
		found := false
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				if !entry.preserveTailHead || round >= len(entry.Logs.Tail) {
					continue
				}
				found = true
				tryKeepTail(bi, ei, round, entry)
			}
		}
		if !found {
			break
		}
	}

	// Pass 2d: Secondary WARN lines.
	fillLinesForTier(aicontext.LogTierWarn)

	// Pass 3: remaining trailing raw Tail lines (head-first for preserveTailHead,
	// tail-first otherwise) get remaining budget before Pass 4 healthy INFO fallbacks.
	for round := 0; ; round++ {
		found := false
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				var idx int
				if entry.preserveTailHead {
					idx = round
					if idx >= len(entry.Logs.Tail) {
						continue
					}
				} else {
					idx = len(entry.Logs.Tail) - 1 - round
					if idx < 0 {
						continue
					}
				}
				found = true
				tryKeepTail(bi, ei, idx, entry)
			}
		}
		if !found {
			break
		}
	}

	// Pass 4: remaining healthy INFO fallback lines (LogTierNormal).
	fillLinesForTier(aicontext.LogTierNormal)

	// Reassemble kept lines and tails in original chronological order,
	// inserting omission sentinels between non-adjacent kept lines (bytes were
	// already reserved in tryKeepLine/tryKeepTail, so returned bytes never
	// exceed maxMultiPodLogBundleBytes and no orphan sentinels appear).
	reassemble := func(src []string, kept map[int]bool) []string {
		out := make([]string, 0, len(kept)+2)
		lastKept := -1
		for idx, line := range src {
			if !kept[idx] {
				continue
			}
			if lastKept < 0 && idx > 0 && aicontext.IsOmittedLogSentinel(src[0]) {
				omitted := 0
				for k := 0; k < idx; k++ {
					if n := aicontext.OmittedLogSentinelCount(src[k]); n > 0 {
						omitted += n
					} else if !aicontext.IsOmittedLogSentinel(src[k]) {
						omitted += dedupRunOccurrences(src[k])
					}
				}
				if omitted > 0 {
					out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
				}
			} else if lastKept >= 0 && idx > lastKept+1 {
				omitted := 0
				for k := lastKept + 1; k < idx; k++ {
					if n := aicontext.OmittedLogSentinelCount(src[k]); n > 0 {
						omitted += n
					} else if !aicontext.IsOmittedLogSentinel(src[k]) {
						omitted += dedupRunOccurrences(src[k])
					}
				}
				if omitted > 0 {
					out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
				}
			}
			out = append(out, line)
			lastKept = idx
		}
		// Preserve an existing terminal omission marker (e.g. from Tail when
		// trailing oversized lines were omitted) so truncation at the end of a
		// stream is never silently erased.
		if lastKept >= 0 && len(src) > 0 && aicontext.IsOmittedLogSentinel(src[len(src)-1]) {
			omitted := 0
			for k := lastKept + 1; k < len(src); k++ {
				if n := aicontext.OmittedLogSentinelCount(src[k]); n > 0 {
					omitted += n
				} else if !aicontext.IsOmittedLogSentinel(src[k]) {
					omitted += dedupRunOccurrences(src[k])
				}
			}
			if omitted > 0 {
				out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
			}
		}
		return out
	}

	droppedTailOnlyMarker := false
	for bi, bundle := range bundles {
		for ei, entry := range bundle {
			if len(entry.Logs.Lines) > 0 {
				capped[bi][ei].Logs.Lines = reassemble(entry.Logs.Lines, keptLineIdx[bi][ei])
			}
			if len(entry.Logs.Tail) > 0 {
				kept := reassemble(entry.Logs.Tail, keptTailIdx[bi][ei])
				if len(kept) == 0 && len(entry.Logs.Tail) == 1 && aicontext.IsOmittedLogSentinel(entry.Logs.Tail[0]) {
					marker := entry.Logs.Tail[0]
					if usedBytes+len(marker)+1 <= maxMultiPodLogBundleBytes {
						kept = []string{marker}
						usedBytes += len(marker) + 1
					} else if len(entry.Logs.Lines) == 0 {
						droppedTailOnlyMarker = true
						recordOmitted(bi, entry)
					}
				}
				if len(kept) == 0 {
					capped[bi][ei].Logs.Tail = nil
				} else {
					capped[bi][ei].Logs.Tail = kept
				}
			}
		}
	}

	stats.Truncated = stats.ShownLines < stats.TotalLines || droppedTailOnlyMarker
	stats.ShownPods = len(shownPods)
	// Prefer a stream that received zero lines for narrowHint so the agent is
	// pointed at a starved container rather than a noisy sidecar.
	if stats.Truncated {
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				if streamHasReal[bi][ei] && streamKeptCount[bi][ei] == 0 {
					stats.FirstOmittedPod = entry.Pod
					stats.FirstOmittedContainer = entry.Container
					stats.FirstOmittedBundle = bi
					return capped, stats
				}
			}
		}
	}
	return capped, stats
}

// dedupRunOccurrences returns the raw line count represented by a possibly
// deduplicated log line ("... (repeated ×N, ...)" or "... (repeated xN)").
func dedupRunOccurrences(line string) int {
	for _, marker := range []string{" (repeated ×", " (repeated x"} {
		idx := strings.LastIndex(line, marker)
		if idx < 0 {
			continue
		}
		rest := line[idx+len(marker):]
		n := 0
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
			if digits > 9 {
				return 1
			}
			n = n*10 + int(rest[digits-1]-'0')
		}
		if digits > 0 && n > 0 && digits < len(rest) && (rest[digits] == ')' || rest[digits] == ',') {
			return n
		}
	}
	return 1
}

func multiPodLogBundleNarrowHint(namespace string, stats multiPodLogBundleCap, previous bool) string {
	scope := fmt.Sprintf(
		"showing logs from %d of %d pods / %d of %d lines",
		stats.ShownPods, stats.TotalPods, stats.ShownLines, stats.TotalLines,
	)
	if stats.ShownPods == stats.TotalPods {
		scope = fmt.Sprintf(
			"showing %d of %d lines across %d pods",
			stats.ShownLines, stats.TotalLines, stats.TotalPods,
		)
	}
	return fmt.Sprintf(
		"log bundle truncated: %s (%d KiB aggregate log-content cap reached) — use `get_pod_logs namespace=%q name=%q container=%q previous=%t` to inspect the omitted stream, or narrow with since= or grep=",
		scope, maxMultiPodLogBundleBytes/1024, namespace, stats.FirstOmittedPod, stats.FirstOmittedContainer, previous,
	)
}

// logStreamTailNarrowHint formats the per-stream tail-cap steering hint for
// get_pod_logs (multiPod=false) and get_workload_logs (multiPod=true), omitting
// parameters the caller already provided and reflecting Kubernetes PodLogOptions
// semantics (tail_lines caps the fetched tail before client-side grep=, and
// sinceSeconds intersects tail_lines rather than widening past it).
func logStreamTailNarrowHint(multiPod bool, tailLines int64, hasSince, hasGrep, hasContainer bool) string {
	if hasGrep {
		prefix := fmt.Sprintf("grep= only scanned the fetched tail (tail_lines=%d cap reached)", tailLines)
		if multiPod {
			prefix = fmt.Sprintf("grep= only scanned each container's fetched tail (at least one reached tail_lines=%d)", tailLines)
		}
		if multiPod && !hasContainer {
			return prefix + " — raise tail_lines, or narrow with container="
		}
		return prefix + " — raise tail_lines"
	}

	var filterOpts []string
	if !hasSince {
		filterOpts = append(filterOpts, "since= (e.g. 10m)")
	}
	filterOpts = append(filterOpts, "grep= regex")
	if !hasContainer {
		filterOpts = append(filterOpts, "container=")
	}

	prefix := fmt.Sprintf("log stream tailed to %d lines (cap reached)", tailLines)
	if multiPod {
		prefix = fmt.Sprintf("at least one pod's log stream tailed to %d lines (cap reached)", tailLines)
	}
	return fmt.Sprintf("%s — raise tail_lines for earlier lines, or filter with %s", prefix, strings.Join(filterOpts, ", "))
}

// truncateLargeConfigMapData truncates oversized values in a minified
// ConfigMap payload (map[string]any with "data" / "binaryData" sections),
// mutating the payload in place. binaryData counts too — base64 blobs (cert
// bundles, jars) are routinely the largest values. Returns the payload and a
// warning note ("" when nothing changed).
func truncateLargeConfigMapData(resourceData any) (any, string) {
	m, ok := resourceData.(map[string]any)
	if !ok {
		return resourceData, ""
	}
	var sections []map[string]any
	for _, key := range []string{"data", "binaryData"} {
		if section, ok := m[key].(map[string]any); ok {
			sections = append(sections, section)
		}
	}
	total, valueCount := 0, 0
	for _, section := range sections {
		for _, v := range section {
			if s, ok := v.(string); ok {
				total += len(s)
				valueCount++
			}
		}
	}
	if total <= configMapGuardTotalBytes {
		return resourceData, ""
	}

	// A swarm of medium values can blow the total budget without any single
	// value crossing the per-value cap — tighten the cap so the truncated
	// total lands near the budget. The floor means a huge key count can still
	// exceed the budget; accepted, the realistic bombs are few large values.
	valueCap := configMapGuardValueBytes
	if evenCap := configMapGuardTotalBytes / valueCount; evenCap < valueCap {
		valueCap = max(evenCap, configMapGuardValueFloor)
	}

	var truncatedKeys []string
	for _, section := range sections {
		for k, v := range section {
			s, ok := v.(string)
			if !ok || len(s) <= valueCap {
				continue
			}
			s = aicontext.RedactField(k, s) // the cut could leave half a secret, or half a JSON document
			if len(s) <= valueCap {
				section[k] = s
				continue
			}
			replacement := s[:valueCap] + fmt.Sprintf("\n…[truncated by radar: value is %d bytes, showing first %d]", len(s), valueCap)
			// Marker overhead can exceed the bytes saved for values only just
			// over the cap — never grow a value in the name of truncating it.
			if len(replacement) >= len(s) {
				continue
			}
			section[k] = replacement
			truncatedKeys = append(truncatedKeys, k)
		}
	}
	if len(truncatedKeys) == 0 {
		// Over budget but no value is large enough that truncating it would
		// shrink the payload (many small keys) — leave them intact, but the
		// size still deserves a warning.
		return resourceData, fmt.Sprintf(
			"large ConfigMap (%d bytes total across %d keys): no value truncated — none large enough that truncation would reduce the payload",
			total, valueCount,
		)
	}
	sort.Strings(truncatedKeys)
	return resourceData, fmt.Sprintf(
		"large ConfigMap (%d bytes total): values truncated to %d bytes for keys %v",
		total, valueCap, truncatedKeys,
	)
}
