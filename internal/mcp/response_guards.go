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

// capMultiPodLogBundles keeps aggregate log responses within 32 KiB.
//
// Phase 1 budgets all `Lines`: if all `Lines` fit within 32 KiB, 100% of them
// are preserved untouched (Truncated=false) and only leftover bytes go to
// `Tail`, so bonus `Tail` never evicts fallback `Lines`. When `Lines` exceed
// 32 KiB, compact fair-floor representatives (`<= 1 KiB`) for Fatal/Error/Normal
// run first across all streams, followed by oversized Fatal/Error primaries,
// compact Warn reps, secondary Fatal lines, compact Tail reps for streams that
// need them, remaining Lines by tier, and remaining Tail lines (only for streams
// that retained at least one `Lines` entry). Every partially trimmed Tail emits
// an explicit omission marker whose bytes are reserved up front; for streams
// that retained Lines, an entirely dropped Tail emits a lone omission marker
// whenever budget permits.
func capMultiPodLogBundles(bundles ...[]podLogEntry) ([][]podLogEntry, multiPodLogBundleCap) {
	stats := multiPodLogBundleCap{FirstOmittedBundle: -1}
	linesBytes := 0
	totalBytes := 0
	totalPods := map[string]struct{}{}
	activeStreams := 0
	streamHasLines := make([][]bool, len(bundles))
	for bi, bundle := range bundles {
		streamHasLines[bi] = make([]bool, len(bundle))
		for ei, entry := range bundle {
			hasReal := false
			for _, line := range entry.Logs.Lines {
				linesBytes += len(line) + 1
				if aicontext.IsOmittedLogSentinel(line) {
					continue
				}
				hasReal = true
				stats.TotalLines++
			}
			for _, line := range entry.Logs.Tail {
				totalBytes += len(line) + 1
			}
			if hasReal {
				streamHasLines[bi][ei] = true
				activeStreams++
				totalPods[entry.Pod] = struct{}{}
			}
		}
	}
	totalBytes += linesBytes
	stats.TotalPods = len(totalPods)
	if totalBytes <= maxMultiPodLogBundleBytes {
		stats.ShownLines = stats.TotalLines
		stats.ShownPods = stats.TotalPods
		return bundles, stats
	}

	capped := make([][]podLogEntry, len(bundles))
	keptLineIdx := make([][]map[int]bool, len(bundles))
	keptTailIdx := make([][]map[int]bool, len(bundles))
	streamKeptLines := make([][]int, len(bundles))
	streamMaxTier := make([][]aicontext.LogLineTier, len(bundles))
	for bi, bundle := range bundles {
		capped[bi] = make([]podLogEntry, len(bundle))
		keptLineIdx[bi] = make([]map[int]bool, len(bundle))
		keptTailIdx[bi] = make([]map[int]bool, len(bundle))
		streamKeptLines[bi] = make([]int, len(bundle))
		streamMaxTier[bi] = make([]aicontext.LogLineTier, len(bundle))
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

	// gapDelta computes net change in omission markers when inserting idx into
	// kept. When markEnds is true (used for Tail), any omitted leading or
	// trailing elements also get an explicit marker; when false (used for
	// Lines), only internal gaps and pre-existing end markers are reserved.
	gapDelta := func(kept map[int]bool, src []string, idx int, markEnds bool) int {
		if len(kept) == 0 {
			markers := 0
			if idx > 0 && (markEnds || aicontext.IsOmittedLogSentinel(src[0])) {
				markers++
			}
			if idx+1 < len(src) && (markEnds || aicontext.IsOmittedLogSentinel(src[len(src)-1])) {
				markers++
			}
			return markers
		}
		leftAdj := idx > 0 && kept[idx-1]
		rightAdj := idx+1 < len(src) && kept[idx+1]
		if markEnds && (idx == 0 || idx+1 == len(src)) {
			if leftAdj || rightAdj {
				return -1
			}
			return 0
		}
		if leftAdj && rightAdj {
			return -1
		}
		if leftAdj || rightAdj {
			return 0
		}
		return 1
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

	tryKeepLine := func(bi, ei, idx int, entry podLogEntry) bool {
		if keptLineIdx[bi][ei][idx] || aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) {
			return false
		}
		deltaBytes := len(entry.Logs.Lines[idx]) + 1 + gapDelta(keptLineIdx[bi][ei], entry.Logs.Lines, idx, false)*maxOmittedSentinelBytes
		if usedBytes+deltaBytes > maxMultiPodLogBundleBytes {
			recordOmitted(bi, entry)
			return false
		}
		keptLineIdx[bi][ei][idx] = true
		usedBytes += deltaBytes
		stats.ShownLines++
		streamKeptLines[bi][ei]++
		if t := lineTierAt(entry, idx); t > streamMaxTier[bi][ei] {
			streamMaxTier[bi][ei] = t
		}
		shownPods[entry.Pod] = struct{}{}
		return true
	}
	tryKeepTail := func(bi, ei, idx int, entry podLogEntry) bool {
		if keptTailIdx[bi][ei][idx] || aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) {
			return false
		}
		deltaBytes := len(entry.Logs.Tail[idx]) + 1 + gapDelta(keptTailIdx[bi][ei], entry.Logs.Tail, idx, true)*maxOmittedSentinelBytes
		if usedBytes+deltaBytes > maxMultiPodLogBundleBytes {
			return false
		}
		keptTailIdx[bi][ei][idx] = true
		usedBytes += deltaBytes
		return true
	}

	fairFloor := maxFallbackPinBytes
	if activeStreams > 1 {
		fairFloor = min(maxFallbackPinBytes, max(128, maxMultiPodLogBundleBytes/activeStreams))
	}

	admitTailRep := func() {
		streamNeedsEndTail := func(bi, ei int, entry podLogEntry) bool {
			if entry.crashLineSelection == aicontext.CrashLineHeaderOnly {
				return true
			}
			// WARN-only stream with trailing exit evidence (e.g. "Killed").
			if linesBytes <= maxMultiPodLogBundleBytes {
				for idx := range entry.Logs.Lines {
					if !aicontext.IsOmittedLogSentinel(entry.Logs.Lines[idx]) && lineTierAt(entry, idx) >= aicontext.LogTierError {
						return false
					}
				}
				return true
			}
			for idx := range keptLineIdx[bi][ei] {
				if lineTierAt(entry, idx) >= aicontext.LogTierError {
					return false
				}
			}
			return true
		}
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				if len(entry.Logs.Tail) == 0 || len(keptTailIdx[bi][ei]) > 0 || streamKeptLines[bi][ei] == 0 {
					continue
				}
				if entry.preserveTailHead {
					for idx := 0; idx < len(entry.Logs.Tail); idx++ {
						if !aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) && len(entry.Logs.Tail[idx])+1 <= fairFloor {
							if tryKeepTail(bi, ei, idx, entry) {
								break
							}
						}
					}
					continue
				}
				if !streamNeedsEndTail(bi, ei, entry) {
					continue
				}
				for idx := len(entry.Logs.Tail) - 1; idx >= 0; idx-- {
					if !aicontext.IsOmittedLogSentinel(entry.Logs.Tail[idx]) && len(entry.Logs.Tail[idx])+1 <= fairFloor {
						if tryKeepTail(bi, ei, idx, entry) {
							break
						}
					}
				}
			}
		}
	}

	fillRemainingTail := func() {
		for round := 0; ; round++ {
			found := false
			for bi, bundle := range bundles {
				for ei, entry := range bundle {
					if streamKeptLines[bi][ei] == 0 {
						continue
					}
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
	}

	allLinesFit := linesBytes <= maxMultiPodLogBundleBytes
	if allLinesFit {
		// Fast path: every stream's Lines fit in 32 KiB; keep 100% of Lines
		// untouched and spend only the remaining budget on Tail.
		usedBytes = linesBytes
		stats.ShownLines = stats.TotalLines
		stats.ShownPods = stats.TotalPods
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				for _, line := range entry.Logs.Lines {
					if !aicontext.IsOmittedLogSentinel(line) {
						streamKeptLines[bi][ei]++
					}
				}
			}
		}
		admitTailRep()
		fillRemainingTail()
	} else {
		admitRepresentative := func(tier aicontext.LogLineTier, capBytes int, allowDeferredCrash bool) {
			for bi, bundle := range bundles {
				for ei, entry := range bundle {
					if entry.hasCrashLine && entry.crashLineIdx >= 0 && entry.crashLineIdx < len(entry.Logs.Lines) &&
						!keptLineIdx[bi][ei][entry.crashLineIdx] &&
						!aicontext.IsOmittedLogSentinel(entry.Logs.Lines[entry.crashLineIdx]) &&
						lineTierAt(entry, entry.crashLineIdx) == tier &&
						len(entry.Logs.Lines[entry.crashLineIdx])+1 <= capBytes &&
						(allowDeferredCrash || streamKeptLines[bi][ei] == 0) {
						if tryKeepLine(bi, ei, entry.crashLineIdx, entry) {
							continue
						}
					}
					if allowDeferredCrash {
						if streamKeptLines[bi][ei] > 0 && streamMaxTier[bi][ei] >= tier {
							continue
						}
					} else if streamKeptLines[bi][ei] > 0 {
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

		// Step 1: Compact fair-floor representative per stream for Fatal, Error,
		// and Normal (unpatterned fallback "Killed") so compact crash lines
		// survive noisy bursts before oversized admissions run.
		for _, tier := range []aicontext.LogLineTier{
			aicontext.LogTierFatal,
			aicontext.LogTierError,
			aicontext.LogTierNormal,
		} {
			admitRepresentative(tier, fairFloor, false)
		}
		// Step 2: Oversized Fatal and Error primary representatives ahead of
		// Warn streams so compact WARNs can never starve an oversized ERROR.
		admitRepresentative(aicontext.LogTierFatal, maxMultiPodLogBundleBytes, true)
		admitRepresentative(aicontext.LogTierError, maxMultiPodLogBundleBytes, true)
		// Step 3: Compact Warn representatives and secondary Fatal lines.
		admitRepresentative(aicontext.LogTierWarn, fairFloor, false)
		fillLinesForTier(aicontext.LogTierFatal)
		// Step 4: One compact Tail representative for streams that need it
		// (panic head frames, bare Python traceback closing exception, WARN+Killed).
		admitTailRep()
		// Step 5: Remaining Lines by descending tier.
		fillLinesForTier(aicontext.LogTierError)
		fillLinesForTier(aicontext.LogTierWarn)
		fillLinesForTier(aicontext.LogTierNormal)
		// Step 6: Remaining Tail lines breadth-first.
		fillRemainingTail()
	}

	countOmittedLines := func(src []string, start, end int) int {
		omitted := 0
		for k := start; k < end; k++ {
			if n := aicontext.OmittedLogSentinelCount(src[k]); n > 0 {
				omitted += n
			} else {
				omitted += dedupRunOccurrences(src[k])
			}
		}
		return omitted
	}

	reassemble := func(src []string, kept map[int]bool, markEnds bool) []string {
		out := make([]string, 0, len(kept)+2)
		lastKept := -1
		for idx, line := range src {
			if !kept[idx] {
				continue
			}
			if lastKept < 0 && idx > 0 && (markEnds || aicontext.IsOmittedLogSentinel(src[0])) {
				if omitted := countOmittedLines(src, 0, idx); omitted > 0 {
					out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
				}
			} else if lastKept >= 0 && idx > lastKept+1 {
				if omitted := countOmittedLines(src, lastKept+1, idx); omitted > 0 {
					out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
				}
			}
			out = append(out, line)
			lastKept = idx
		}
		if lastKept >= 0 && lastKept+1 < len(src) && (markEnds || aicontext.IsOmittedLogSentinel(src[len(src)-1])) {
			if omitted := countOmittedLines(src, lastKept+1, len(src)); omitted > 0 {
				out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
			}
		}
		return out
	}

	for bi, bundle := range bundles {
		for ei, entry := range bundle {
			if !allLinesFit && len(entry.Logs.Lines) > 0 {
				capped[bi][ei].Logs.Lines = reassemble(entry.Logs.Lines, keptLineIdx[bi][ei], false)
			}
			if len(entry.Logs.Tail) > 0 {
				if streamKeptLines[bi][ei] == 0 {
					capped[bi][ei].Logs.Tail = nil
					continue
				}
				kept := reassemble(entry.Logs.Tail, keptTailIdx[bi][ei], true)
				if len(kept) == 0 {
					if omitted := countOmittedLines(entry.Logs.Tail, 0, len(entry.Logs.Tail)); omitted > 0 {
						marker := fmt.Sprintf("... (%d lines omitted) ...", omitted)
						if usedBytes+len(marker)+1 <= maxMultiPodLogBundleBytes {
							kept = []string{marker}
							usedBytes += len(marker) + 1
						}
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

	stats.Truncated = stats.ShownLines < stats.TotalLines
	if !allLinesFit {
		stats.ShownPods = len(shownPods)
	}
	// Prefer a stream that received zero Lines for narrowHint so the agent is
	// pointed at a starved container rather than a noisy sidecar.
	if stats.Truncated {
		for bi, bundle := range bundles {
			for ei, entry := range bundle {
				if streamHasLines[bi][ei] && streamKeptLines[bi][ei] == 0 {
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
