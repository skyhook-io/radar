package logs

import "fmt"

const (
	maxWeakRescueRuns = 2
)

type classifiedLogRun struct {
	text        string
	rawLine     string // first raw redacted line in the run (used for fatal_pattern)
	lastRawLine string // latest raw redacted line in the run (used for last_matched_line)
	occurrences int
	ev          lineEvidence
}

// renderTieredRuns renders up to maxFilteredLines deduplicated diagnostic runs
// in chronological order in O(n) time, guaranteeing pinnedIdx (crash line) and
// extraPinIdx (distinct DNS symptom line) are always included and inserting
// exact `... (N lines omitted) ...` sentinels across omitted gaps.
func renderTieredRuns(runs []classifiedLogRun, pinnedIdx, extraPinIdx int) []string {
	n := len(runs)
	if n == 0 {
		return nil
	}

	selected := make([]bool, n)
	selectedCount := 0
	curRendered := 0
	minSelected, maxSelected := n, -1
	weakSelected := 0

	trySelect := func(idx int, isPin bool) bool {
		if idx < 0 || idx >= n || selected[idx] {
			return false
		}
		if !isPin && runs[idx].ev.weakRescue && weakSelected >= maxWeakRescueRuns {
			return false
		}
		delta := renderedDelta(selected, idx, selectedCount, minSelected, maxSelected, n)
		if !isPin && curRendered+delta > maxFilteredLines {
			return false
		}
		selected[idx] = true
		selectedCount++
		curRendered += delta
		if idx < minSelected {
			minSelected = idx
		}
		if idx > maxSelected {
			maxSelected = idx
		}
		if runs[idx].ev.weakRescue {
			weakSelected++
		}
		return true
	}

	// 1. Always pin the chosen crash line and optional distinct DNS symptom line.
	trySelect(pinnedIdx, true)
	if extraPinIdx >= 0 && extraPinIdx != pinnedIdx {
		trySelect(extraPinIdx, true)
	}

	// 2. Partition remaining candidates using the exact same evidenceRank ladder
	// as pre-cap crash selection so rendering and selection never disagree.
	var buckets [rankFatal + 1][]int
	for i := range runs {
		if selected[i] {
			continue
		}
		r := runs[i].ev.rank()
		buckets[r] = append(buckets[r], i)
	}

	for r := rankFatal; r >= rankSourceEcho && curRendered < maxFilteredLines; r-- {
		if len(buckets[r]) == 0 {
			continue
		}
		selectBalanced(buckets[r], func() bool { return curRendered >= maxFilteredLines }, func(idx int) bool {
			return trySelect(idx, false)
		})
	}

	// 3. Emit selected runs in chronological order with exact omission counts.
	out := make([]string, 0, min(maxFilteredLines, curRendered))
	omitted := 0
	for i := range runs {
		if !selected[i] {
			omitted += runs[i].occurrences
			continue
		}
		if omitted > 0 {
			out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
			omitted = 0
		}
		out = append(out, runs[i].text)
	}
	if omitted > 0 {
		out = append(out, fmt.Sprintf("... (%d lines omitted) ...", omitted))
	}
	return out
}

// selectBalanced picks candidates from both ends of a tier (60% head / 40% tail,
// matching the classic 30+20 proportion) and exits immediately once the 50-line
// budget is full, keeping rendering strictly O(n).
func selectBalanced(candidates []int, isFull func() bool, trySelect func(int) bool) {
	head := 0
	tail := len(candidates) - 1
	turn := 0
	consecutiveMisses := 0
	for head <= tail && !isFull() {
		var idx int
		if turn < 3 {
			idx = candidates[head]
			head++
		} else {
			idx = candidates[tail]
			tail--
		}
		turn = (turn + 1) % 5
		if trySelect(idx) {
			consecutiveMisses = 0
		} else {
			// A selection that would add an omission sentinel may be rejected
			// at maxFilteredLines-1 while a boundary/adjacent candidate still fits;
			// bound probes so we stay O(1) when full.
			consecutiveMisses++
			if consecutiveMisses >= 4 {
				break
			}
		}
	}
}

// renderedDelta computes the exact O(1) change in rendered line count
// (selected runs + omission sentinels) when selecting idx.
func renderedDelta(selected []bool, idx, selectedCount, minSel, maxSel, totalRuns int) int {
	if selectedCount == 0 {
		delta := 1
		if idx > 0 {
			delta++
		}
		if idx < totalRuns-1 {
			delta++
		}
		return delta
	}

	delta := 1
	if idx < minSel {
		if idx == 0 {
			delta-- // removes leading sentinel
		}
		if idx+1 < minSel {
			delta++ // introduces internal gap between idx and minSel
		}
		return delta
	}
	if idx > maxSel {
		if idx == totalRuns-1 {
			delta-- // removes trailing sentinel
		}
		if idx-1 > maxSel {
			delta++ // introduces internal gap between maxSel and idx
		}
		return delta
	}

	leftSelected := selected[idx-1]
	rightSelected := selected[idx+1]
	switch {
	case leftSelected && rightSelected:
		delta-- // closes a 1-run gap, eliminating its sentinel (net 0)
	case !leftSelected && !rightSelected:
		delta++ // splits one gap into two
	}
	return delta
}
