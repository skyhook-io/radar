// Package cronsched provides coarse cadence estimation for cron schedules so
// staleness checks can grade "this CronJob hasn't run recently" against the
// schedule's own interval instead of a flat daily threshold. A quarterly job
// that ran on schedule 29 days ago is healthy, not stale.
package cronsched

import (
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const day = 24 * time.Hour

// monthNumbers turns the month names cron accepts ("JAN", "jan-jun") into
// numbers. The field must be lowercased first.
var monthNumbers = strings.NewReplacer(
	"jan", "1", "feb", "2", "mar", "3", "apr", "4", "may", "5", "jun", "6",
	"jul", "7", "aug", "8", "sep", "9", "oct", "10", "nov", "11", "dec", "12",
)

var dowNumbers = strings.NewReplacer(
	"sun", "0", "mon", "1", "tue", "2", "wed", "3", "thu", "4", "fri", "5", "sat", "6",
)

// monthDays is the length of each month, with February in a common year.
var monthDays = [12]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}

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
	if every, found := strings.CutPrefix(s, "@every "); found {
		interval, err := time.ParseDuration(strings.TrimSpace(every))
		return interval, err == nil && interval > 0
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return 0, false
	}
	hour, dom, month, dow := fields[1], fields[2], fields[3], fields[4]
	switch {
	case month != "*":
		// Constrained months → cadence is the largest gap between firing months
		// (yearly if a single month, quarterly for */4, etc.), not a flat month.
		if gap, ok := maxMonthGapDays(month, dom, dow); ok {
			return gap, true
		}
		return 28 * day, true
	case hasCronStarBit(dom) && !hasCronStarBit(dow):
		// The parser keeps the star bit for a step of 1 and uses AND matching
		// for day fields, so the restricted day-of-week field sets the cadence.
		if gap, ok := maxDowGapDays(dow); ok {
			return gap, true
		}
		return 7 * day, true
	case dom != "*":
		// Specific day(s)-of-month → take the real largest gap, not a flat
		// month. "1,15" fires twice monthly; calling that a 28-day cadence gave
		// it a 42-day staleness grace, so it could miss two consecutive runs
		// and still read healthy for six weeks.
		if gap, ok := maxDomGapDays(dom); ok {
			return gap, true
		}
		return 28 * day, true
	case dow != "*":
		// Specific day(s)-of-week → weekly is the conservative lower bound.
		return 7 * day, true
	case hour != "*" && !strings.HasPrefix(hour, "*/"):
		// Specific hour(s) each day → daily.
		return day, true
	default:
		// Intra-day cadence (every minute / */n minutes or hours).
		return time.Hour, true
	}
}

// hasCronStarBit mirrors robfig/cron's wildcard star bit on a day field.
func hasCronStarBit(field string) bool {
	for _, part := range strings.Split(field, ",") {
		base, step, hasStep := strings.Cut(part, "/")
		first := strings.SplitN(base, "-", 2)[0]
		if first != "*" && first != "?" {
			continue
		}
		if !hasStep {
			return true
		}
		if n, err := strconv.Atoi(step); err == nil && n == 1 {
			return true
		}
	}
	return false
}

// maxDowGapDays returns the longest cyclic gap between selected weekdays.
func maxDowGapDays(field string) (time.Duration, bool) {
	days, ok := cronFieldValues(dowNumbers.Replace(strings.ToLower(field)), 0, 6)
	if !ok || len(days) == 0 {
		return 0, false
	}
	maxGap := 7 - days[len(days)-1] + days[0]
	for i := 1; i < len(days); i++ {
		if gap := days[i] - days[i-1]; gap > maxGap {
			maxGap = gap
		}
	}
	return time.Duration(maxGap) * day, true
}

// maxDomGapDays returns the longest stretch (in days) a day-of-month field can
// go between firings. Unlike months, days-of-month are not uniform units: the
// wrap from the last firing day of one month to the first of the next depends
// on month length, and a day past 29 is skipped entirely in short months.
//
// Both are resolved upward so the estimate stays an upper bound — a staleness
// threshold must never trip on a healthy rare-cadence job:
//   - the wrap gap uses a 31-day month,
//   - any day above 29 is treated as possibly skipping a whole month.
//
// ok=false when the field can't be parsed, so the caller falls back rather than
// trusting a partial set.
func maxDomGapDays(field string) (time.Duration, bool) {
	days, ok := cronFieldValues(field, 1, 31)
	if !ok || len(days) == 0 {
		return 0, false
	}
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
		return 62 * day, true // e.g. the 31st: Jan 31 → Mar 31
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
	return time.Duration(maxGap) * day, true
}

// maxMonthGapDays returns the longest stretch (in days) the schedule can go
// between firing months, given a constrained month field. A single month fires
// once a year; */4 fires every four months; a list takes the widest gap between
// consecutive entries (wrapping past December). Months are valued at 31 days so
// the estimate stays an upper bound — staleness should never trip on a healthy
// rare-cadence job. ok=false when the field can't be parsed.
//
// Months too short for the day-of-month don't count: "0 0 31 1,4,7,10 *" never
// runs in April, so it can go from January to July.
func maxMonthGapDays(month, dom, dow string) (time.Duration, bool) {
	months, ok := cronFieldValues(monthNumbers.Replace(strings.ToLower(month)), 1, 12)
	if !ok || len(months) == 0 {
		return 0, false
	}
	// With a day-of-week too, cron runs on either, so every month has a run.
	if days, ok := cronFieldValues(dom, 1, 31); ok && dow == "*" {
		months = slices.DeleteFunc(months, func(m int) bool { return days[0] > monthDays[m-1] })
		if len(months) == 0 {
			return (4*365 + 1) * day, true // February 29
		}
	}
	if len(months) == 1 {
		return 365 * day, true
	}
	maxGap := months[0] + 12 - months[len(months)-1] // wrap from last to first next year
	for i := 1; i < len(months); i++ {
		if g := months[i] - months[i-1]; g > maxGap {
			maxGap = g
		}
	}
	return time.Duration(maxGap) * 31 * day, true
}

// cronFieldValues expands a single cron field (lists, ranges, steps, and *) into
// its sorted set of concrete values within [lo, hi]. ok=false on any token it
// can't parse so the caller can fall back rather than trust a partial set.
func cronFieldValues(field string, lo, hi int) ([]int, bool) {
	set := make(map[int]bool)
	for _, part := range strings.Split(field, ",") {
		step := 1
		i := strings.Index(part, "/")
		if i >= 0 {
			st, err := strconv.Atoi(part[i+1:])
			if err != nil || st <= 0 {
				return nil, false
			}
			// A step past the end fires once. Capping it keeps a huge one from
			// overflowing the loop below.
			step = min(st, hi+1)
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
			if i >= 0 {
				// "1/3" means "from 1, every 3rd", not just 1.
				end = hi
			}
		}
		if start < lo || end > hi || start > end {
			return nil, false
		}
		for v := start; v <= end; v += step {
			set[v] = true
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
		// Capped, because a huge "@every" interval plus its grace can overflow.
		threshold = max(threshold, interval+min(interval/2, math.MaxInt64-interval))
	}
	return threshold
}
