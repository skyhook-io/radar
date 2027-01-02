package cronsched

import (
	"math"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func TestMinInterval(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		schedule string
		wantOK   bool
		atLeast  time.Duration // returned interval must be >= this
	}{
		{"*/5 * * * *", true, time.Hour}, // every 5 min → intra-day floor
		{"0 * * * *", true, time.Hour},   // hourly (minute 0, every hour) → intra-day floor
		{"0 0 * * *", true, day},         // daily
		{"0 0 * * 1", true, 7 * day},     // weekly
		{"0 0 1 * *", true, 28 * day},    // monthly (specific dom)
		{"0 0 1 */4 *", true, 100 * day}, // quarterly (every 4th month) — gap ~4 months
		{"0 0 1 1 *", true, 365 * day},   // yearly via numeric month (Jan 1)
		{"0 0 1 1,7 *", true, 180 * day}, // semi-annual (Jan + Jul) — 6-month gap
		{"0 0 ? * *", true, day},         // daily via Quartz '?' for day-of-month
		{"0 0 * * ?", true, day},         // daily via Quartz '?' for day-of-week
		{"@daily", true, day},            //
		{"@weekly", true, 7 * day},       //
		{"@yearly", true, 365 * day},     //
		// A step past the end leaves only the 1st.
		{"0 0 1/9223372036854775807 * *", true, 31 * day},
		{"@every 72h", true, 3 * day}, //
		{"@every soon", false, 0},     //
		{"@every -1h", false, 0},      //
		{"not a schedule", false, 0},  //
	}
	for _, c := range cases {
		got, ok := MinInterval(c.schedule)
		if ok != c.wantOK {
			t.Errorf("%q: ok=%v want %v", c.schedule, ok, c.wantOK)
			continue
		}
		if ok && got < c.atLeast {
			t.Errorf("%q: interval=%s, want >= %s", c.schedule, got, c.atLeast)
		}
	}
}

// TestMinInterval_MultiDayOfMonth pins day-of-month cadence to the real gap
// between firings. Any constrained day-of-month used to collapse to a flat 28
// days, so a twice-monthly job inherited a 42-day staleness grace and could miss
// two consecutive runs while still reading healthy for six weeks.
//
// This needs an UPPER bound — the main table asserts only a lower one, which is
// why the bug survived there.
func TestMinInterval_MultiDayOfMonth(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		schedule string
		atMost   time.Duration
		why      string
	}{
		// 1st and 15th: the widest gap is the 15th to the 1st of next month.
		{"0 0 1,15 * *", 18 * day, "twice monthly"},
		// Every fifth day: gaps of 5, plus the wrap off the 26th.
		{"0 0 */5 * *", 11 * day, "every fifth day"},
		// A contiguous run fires daily inside the window; the wrap off the 7th
		// is the widest gap.
		{"0 0 1-7 * *", 26 * day, "first week of each month"},
		// "N/step" runs from N to the end of the field.
		{"0 0 1/5 * *", 11 * day, "every fifth day, written from the 1st"},
		{"0 0 1 1/3 *", 93 * day, "quarterly, written from January"},
		// Cron runs on either day field, so Mondays keep this one yearly.
		{"0 0 31 2 MON", 365 * day, "Mondays in February"},
	}
	for _, c := range cases {
		got, ok := MinInterval(c.schedule)
		if !ok {
			t.Errorf("%q (%s): could not parse", c.schedule, c.why)
			continue
		}
		if got > c.atMost {
			t.Errorf("%q (%s): interval=%s, want <= %s — too wide a cadence grants "+
				"an unearned staleness grace", c.schedule, c.why, got, c.atMost)
		}
	}

	// A day that doesn't exist in every month must stay conservative rather
	// than alarm every February.
	if got, _ := MinInterval("0 0 31 * *"); got < 60*day {
		t.Errorf("dom=31: interval=%s, want >= 60d — the 31st is skipped in short "+
			"months, so the real gap can span two months", got)
	}
}

func TestStaleThreshold(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		schedule string
		want     time.Duration
	}{
		{"*/5 * * * *", day},                // intra-day → floored at 24h
		{"0 * * * *", day},                  // hourly → floored at 24h
		{"0 0 * * *", 36 * time.Hour},       // daily → 24h + 50% grace
		{"0 0 * * 1", 7*day + 84*time.Hour}, // weekly → 7d + 50% grace
		{"unparseable", day},                // fallback → flat 24h
		{"@every 2000000h", math.MaxInt64},  // the grace would overflow → capped
	}
	for _, c := range cases {
		if got := StaleThreshold(c.schedule); got != c.want {
			t.Errorf("%q: threshold=%s, want %s", c.schedule, got, c.want)
		}
	}
}

// A healthy CronJob must never read as stale, so the threshold has to outlast
// the longest real gap between two runs. The real gaps come from the cron
// library Kubernetes itself uses.
func TestStaleThreshold_OutlastsRealGap(t *testing.T) {
	for _, schedule := range []string{
		"0 0 1 1 *",
		"0 0 1 JAN *",
		"0 0 1 1,4,7,10 *",
		"0 0 1 JAN,APR,JUL,OCT *",
		"0 0 1 1/3 *",
		"0 0 1 */3 *",
		"0 0 1 jan-jun *",
		"0 0 * Jan-Mar *",
		"0 0 1 JAN-DEC/2 *",
		"0 0 1/7 * *",
		"0 0 31 * *",
		"0 0 31 1/1 *",
		"0 0 31 JAN,APR,JUL,OCT *",
		"0 0 29 2 *",
		"0 0 30 1/1 *",
		"0 0 31 2 MON",
		"0 0 * * MON",
		"@every 72h",
		"@monthly",
		"0 0 */1 * MON",
		"0 0 */01 * 1",
		"0 0 *,15 * MON",
		"0 0 */1 * MON-FRI",
	} {
		parsed, err := cron.ParseStandard(schedule)
		if err != nil {
			t.Fatalf("%q: %v", schedule, err)
		}
		var longest time.Duration
		start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		for prev := parsed.Next(start); prev.Before(start.AddDate(4, 0, 0)); {
			next := parsed.Next(prev)
			longest = max(longest, next.Sub(prev))
			prev = next
		}
		if got := StaleThreshold(schedule); got <= longest {
			t.Errorf("%q: threshold=%s, but a healthy job can go %s between runs", schedule, got, longest)
		}
	}
}

func TestMinInterval_WildcardDayOfMonthWithWeekday(t *testing.T) {
	cases := []struct {
		schedule string
		want     time.Duration
	}{
		{"0 0 */1 * MON-FRI", 3 * day},
		{"0 0 */1 * MON,WED,FRI", 3 * day},
		{"0 0 */1 * SAT,SUN", 6 * day},
		{"0 0 */1 * MON", 7 * day},
		{"0 0 */1 * */2", 2 * day},
	}
	for _, c := range cases {
		got, ok := MinInterval(c.schedule)
		if !ok || got != c.want {
			t.Errorf("%q: interval = %s, ok = %v; want %s", c.schedule, got, ok, c.want)
		}
	}
}
