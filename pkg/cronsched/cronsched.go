// Package cronsched provides coarse cadence estimation for cron schedules so
// staleness checks can grade "this CronJob hasn't run recently" against the
// schedule's own interval instead of a flat daily threshold. A quarterly job
// that ran on schedule 29 days ago is healthy, not stale.
package cronsched

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

const day = 24 * time.Hour

// MinInterval estimates a representative interval between runs of a standard
// 5-field cron schedule (minute hour dom month dow), plus the common @-macros.
// It is deliberately approximate — its only job is to keep staleness checks from
// flagging a rare-cadence job (weekly / monthly / quarterly / yearly) as stale
// against a flat daily threshold. For month-constrained schedules it returns the
// largest gap between firing months (so a once-a-year job reads as ~yearly, not
// monthly). ok=false for schedules it can't parse; callers then fall back to the
// flat threshold.
func MinInterval(schedule string) (time.Duration, bool) {
	s := strings.TrimSpace(schedule)
	// '?' is the Quartz "no specific value" token some schedules use in the
	// day-of-month / day-of-week field; treat it as '*' so a daily "0 0 ? * *"
	// isn't misread as a monthly cadence (and given a 42-day stale window).
	s = strings.ReplaceAll(s, "?", "*")
	switch s {
	case "@yearly", "@annually":
		return 365 * day, true
	case "@monthly":
		return 28 * day, true
	case "@weekly":
		return 7 * day, true
	case "@daily", "@midnight":
		return day, true
	case "@hourly":
		return time.Hour, true
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return 0, false
	}
	hour, dom, month, dow := fields[1], fields[2], fields[3], fields[4]
	if month != "*" {
		// Constrained months -> cadence is the largest gap between firing months
		// (yearly if a single month, quarterly for */4, etc.), not a flat month.
		// Full-range expressions like "*/1" or "1-12" cover every month and fall through.
		months, ok := cronFieldValues(month, 1, 12)
		if !ok {
			return 28 * day, true
		}
		if len(months) < 12 {
			return monthGapDays(months), true
		}
	}
	domCoversAllDays := false
	if dom != "*" {
		// Specific day(s)-of-month -> take the real largest gap, not a flat
		// month. Full-range expressions like "*/1" or "1-31" fire every day and fall through.
		days, ok := cronFieldValues(dom, 1, 31)
		if !ok {
			return 28 * day, true
		}
		if len(days) < 31 {
			return domGapDays(days), true
		}
		domCoversAllDays = true
	}
	switch {
	case dow != "*" && !domCoversAllDays:
		// Specific day(s)-of-week -> weekly is the conservative lower bound.
		// When dom explicitly covers all 31 days (1-31 or */1), standard cron
		// ORs non-wildcard dom and dow, so the job fires every day.
		return 7 * day, true
	case hour != "*" && !strings.HasPrefix(hour, "*/"):
		// Specific hour(s) each day -> daily.
		return day, true
	default:
		// Intra-day cadence (every minute / */n minutes or hours).
		return time.Hour, true
	}
}

// domGapDays returns the longest stretch (in days) a constrained day-of-month
// set can go between firings. Unlike months, days-of-month are not uniform
// units: the wrap from the last firing day of one month to the first of the
// next depends on month length, and a day past 29 is skipped entirely in short
// months.
//
// Both are resolved upward so the estimate stays an upper bound — a staleness
// threshold must never trip on a healthy rare-cadence job:
//   - the wrap gap uses a 31-day month,
//   - any day above 29 is treated as possibly skipping a whole month.
func domGapDays(days []int) time.Duration {
	// Only days that exist in EVERY month can be relied on to fire. The 29th
	// through 31st are skipped in short months, so a schedule firing solely on
	// those can pass a whole month without running.
	reliable := make([]int, 0, len(days))
	for _, d := range days {
		if d <= 28 {
			reliable = append(reliable, d)
		}
	}
	if len(reliable) == 0 {
		return 62 * day // e.g. the 31st: Jan 31 -> Mar 31
	}
	// Wrap from the last reliable day to the first of the following month,
	// measured against the LONGEST month. A 31-day month only adds firings if
	// those extra days are in the set — and 29-31 were filtered out above
	// precisely because they aren't dependable — so a long month simply
	// stretches the wrap rather than narrowing it. A single day therefore
	// yields a 31-day cycle, which is the true monthly case: Jan 1 -> Feb 1 is
	// 31 days, not 28.
	maxGap := (31 - reliable[len(reliable)-1]) + reliable[0]
	for i := 1; i < len(reliable); i++ {
		if g := reliable[i] - reliable[i-1]; g > maxGap {
			maxGap = g
		}
	}
	return time.Duration(maxGap) * day
}

// monthGapDays returns the longest stretch (in days) the schedule can go
// between firing months, given a non-empty constrained month set. A single
// month fires once a year; */4 fires every four months; a list takes the widest
// gap between consecutive entries (wrapping past December). Months are valued
// at 31 days so the estimate stays an upper bound.
func monthGapDays(months []int) time.Duration {
	if len(months) == 1 {
		return 365 * day
	}
	maxGap := months[0] + 12 - months[len(months)-1] // wrap from last to first next year
	for i := 1; i < len(months); i++ {
		if g := months[i] - months[i-1]; g > maxGap {
			maxGap = g
		}
	}
	return time.Duration(maxGap) * 31 * day
}

// cronFieldValues expands a single cron field (lists, ranges, steps, and *) into
// its sorted set of concrete values within [lo, hi]. ok=false on any token it
// can't parse so the caller can fall back rather than trust a partial set.
func cronFieldValues(field string, lo, hi int) ([]int, bool) {
	set := make(map[int]bool)
	for _, part := range strings.Split(field, ",") {
		step := 1
		hasStep := false
		if i := strings.Index(part, "/"); i >= 0 {
			st, err := strconv.Atoi(part[i+1:])
			if err != nil || st <= 0 {
				return nil, false
			}
			step = st
			hasStep = true
			part = part[:i]
		}
		start, end := lo, hi
		switch {
		case part == "*":
			// start/end already span [lo, hi]
		case strings.Contains(part, "-"):
			bounds := strings.SplitN(part, "-", 2)
			a, err1 := strconv.Atoi(bounds[0])
			b, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil {
				return nil, false
			}
			start, end = a, b
		default:
			v, err := strconv.Atoi(part)
			if err != nil {
				return nil, false
			}
			start, end = v, v
			if hasStep {
				end = hi
			}
		}
		if start < lo || end > hi || start > end {
			return nil, false
		}
		for v := start; ; v += step {
			set[v] = true
			if step > end-v {
				break
			}
		}
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Ints(out)
	return out, len(out) > 0
}

// StaleThreshold returns how long a CronJob may go without running before it is
// considered stale. Cadence-relative (interval + 50% grace) but floored at 24h
// so frequent jobs keep the original sensitivity.
func StaleThreshold(schedule string) time.Duration {
	threshold := day
	if interval, ok := MinInterval(schedule); ok {
		if grace := interval + interval/2; grace > threshold {
			threshold = grace
		}
	}
	return threshold
}
