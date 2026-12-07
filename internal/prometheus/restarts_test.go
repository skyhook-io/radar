package prometheus

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func sumPositiveDeltas(res *prom.QueryResult) float64 {
	var total float64
	for _, s := range res.Series {
		for i := 1; i < len(s.DataPoints); i++ {
			if d := s.DataPoints[i].Value - s.DataPoints[i-1].Value; d > 0 {
				total += d
			}
		}
	}
	return total
}

func TestNormalizeRestartCounter_MonotonicAcrossRanges(t *testing.T) {
	// Simulate a pod created 19h30m ago that restarts once every 5 minutes
	// (234 total restarts at `end`). Rebucketing the exact same history across
	// 10m..14d must stay monotonic and never drop restarts on coarser steps or
	// lose early restarts on young pods.
	end := time.Unix(1796560000, 0)
	created := end.Add(-(19*time.Hour + 30*time.Minute))
	const totalSinceCreation = 234

	counterAt := func(ts time.Time) (float64, bool) {
		if ts.Before(created) {
			return 0, false
		}
		elapsed := ts.Sub(created)
		n := math.Floor(elapsed.Minutes() / 5.0)
		if n > totalSinceCreation {
			n = totalSinceCreation
		}
		return n, true
	}

	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "gl-crash-config",
		Name:        "api-1",
		CurrentPods: []string{"api-1"},
		Created:     map[string]time.Time{"api-1": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "api-1", UID: "uid-current"}},
	}

	type rangeCase struct {
		name     string
		duration time.Duration
		step     time.Duration
		want     float64
	}
	cases := []rangeCase{
		{"10m", 10 * time.Minute, 15 * time.Second, 2},
		{"30m", 30 * time.Minute, 30 * time.Second, 6},
		{"1h", time.Hour, time.Minute, 12},
		{"6h", 6 * time.Hour, 5 * time.Minute, 72},
		{"12h", 12 * time.Hour, 10 * time.Minute, 144},
		{"24h", 24 * time.Hour, 15 * time.Minute, 234},
		{"7d", 7 * 24 * time.Hour, time.Hour, 234},
		{"14d", 14 * 24 * time.Hour, 2 * time.Hour, 234},
	}

	var prevTotal float64
	for _, tc := range cases {
		start := end.Add(-tc.duration)
		var pts []prom.DataPoint
		for ts := start; !ts.After(end); ts = ts.Add(tc.step) {
			if v, ok := counterAt(ts); ok {
				pts = append(pts, prom.DataPoint{Timestamp: ts.Unix(), Value: v})
			}
		}
		raw := &prom.QueryResult{
			ResultType: "matrix",
			Series: []prom.Series{{
				Labels:     map[string]string{"namespace": "gl-crash-config", "pod": "api-1", "container": "api", "uid": "uid-current"},
				DataPoints: pts,
			}},
		}
		got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
		total := sumPositiveDeltas(got)
		if total != tc.want {
			t.Errorf("%s: total = %v, want %v (pts=%d)", tc.name, total, tc.want, len(got.Series[0].DataPoints))
		}
		if total < prevTotal {
			t.Errorf("%s: non-monotonic total %v < previous %v", tc.name, total, prevTotal)
		}
		prevTotal = total
		if len(got.Series) != 1 || got.Series[0].Labels["container"] != "api" || got.Series[0].Labels["uid"] != "" {
			t.Errorf("%s: unexpected output labels: %+v", tc.name, got.Series[0].Labels)
		}
	}
}

func TestNormalizeRestartCounter_YoungUIDlessPodPreservedOn7d(t *testing.T) {
	// A 20-minute-old UID-less pod must keep its restarts at 24h AND 7d
	// (because last_over_time(...[5m]) bounds lookback to 5m, not step).
	end := time.Unix(1796560000, 0)
	created := end.Add(-20 * time.Minute)
	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "app",
		Name:        "young-1",
		CurrentPods: []string{"young-1"},
		Created:     map[string]time.Time{"young-1": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "young-1", UID: "uid-young"}},
	}

	for _, tc := range []struct {
		name     string
		duration time.Duration
	}{
		{"24h", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := end.Add(-tc.duration)
			raw := &prom.QueryResult{
				ResultType: "matrix",
				Series: []prom.Series{{
					Labels: map[string]string{"namespace": "app", "pod": "young-1", "container": "app"},
					DataPoints: []prom.DataPoint{
						{Timestamp: end.Unix(), Value: 4},
					},
				}},
			}
			got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
			if total := sumPositiveDeltas(got); total != 4 {
				t.Fatalf("%s: total = %v, want 4", tc.name, total)
			}
		})
	}
}

func TestNormalizeRestartCounter_UIDDeduplicationAndReusedPodName(t *testing.T) {
	end := time.Unix(1796560000, 0)
	start := end.Add(-time.Hour)
	created := end.Add(-2 * time.Minute) // Replaced StatefulSet pod only 2m old.

	scope := &PodScope{
		Kind:        "StatefulSet",
		Namespace:   "db",
		Name:        "pg",
		CurrentPods: []string{"pg-0"},
		Created:     map[string]time.Time{"pg-0": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "pg-0", UID: "uid-new"}},
	}

	raw := &prom.QueryResult{
		ResultType: "matrix",
		Series: []prom.Series{
			// Previous incarnation of pg-0 with 50 restarts.
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg", "uid": "uid-old"},
				DataPoints: []prom.DataPoint{
					{Timestamp: start.Unix(), Value: 48},
					{Timestamp: created.Add(-time.Minute).Unix(), Value: 50},
				},
			},
			// Duplicate scraper without uid label (should be ignored when uid-matching series exists).
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg"},
				DataPoints: []prom.DataPoint{
					{Timestamp: created.Add(time.Minute).Unix(), Value: 2},
				},
			},
			// Current incarnation of pg-0 with 2 early restarts within its first 2 minutes,
			// plus a duplicate row with the same UID to verify max-collapse (not sum).
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg", "uid": "uid-new"},
				DataPoints: []prom.DataPoint{
					{Timestamp: created.Add(time.Minute).Unix(), Value: 2},
					{Timestamp: end.Unix(), Value: 3},
				},
			},
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg", "uid": "uid-new"},
				DataPoints: []prom.DataPoint{
					{Timestamp: created.Add(time.Minute).Unix(), Value: 2},
					{Timestamp: end.Unix(), Value: 3},
				},
			},
		},
	}

	got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
	if len(got.Series) != 1 {
		t.Fatalf("got %d series, want 1: %+v", len(got.Series), got.Series)
	}
	if total := sumPositiveDeltas(got); total != 3 {
		t.Fatalf("total = %v, want 3 (no double-count, no old-pod bleed, no 5m blind spot)", total)
	}
}

func TestNormalizeRestartCounter_UIDlessFallbackAfterRelabelChange(t *testing.T) {
	end := time.Unix(1796560000, 0)
	start := end.Add(-6 * time.Hour)
	created := end.Add(-2 * time.Hour)

	scope := &PodScope{
		Kind:        "StatefulSet",
		Namespace:   "db",
		Name:        "pg",
		CurrentPods: []string{"pg-0"},
		Created:     map[string]time.Time{"pg-0": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "pg-0", UID: "uid-new"}},
	}

	// Old incarnation carried uid="uid-old"; after a relabeling change, current
	// incarnation emits without uid. Old UID must be excluded, while the
	// UID-less series (trimmed at created+5m) must still be used.
	raw := &prom.QueryResult{
		ResultType: "matrix",
		Series: []prom.Series{
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg", "uid": "uid-old"},
				DataPoints: []prom.DataPoint{
					{Timestamp: start.Unix(), Value: 50},
				},
			},
			{
				Labels: map[string]string{"namespace": "db", "pod": "pg-0", "container": "pg"},
				DataPoints: []prom.DataPoint{
					{Timestamp: created.Add(2 * time.Minute).Unix(), Value: 50}, // trimmed (<= created+5m)
					{Timestamp: created.Add(10 * time.Minute).Unix(), Value: 2}, // kept
					{Timestamp: created.Add(30 * time.Minute).Unix(), Value: 5},
				},
			},
		},
	}

	got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
	if total := sumPositiveDeltas(got); total != 5 {
		t.Fatalf("total = %v, want 5", total)
	}
}

func TestNormalizeRestartCounter_ReplicaLagZeroBlipAndScrapeGap(t *testing.T) {
	end := time.Unix(1796560000, 0)
	start := end.Add(-time.Hour)
	created := start.Add(-24 * time.Hour) // Pre-existing pod.

	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "app",
		Name:        "web-1",
		CurrentPods: []string{"web-1"},
		Created:     map[string]time.Time{"web-1": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "web-1", UID: "u1"}},
	}

	mk := func(vals ...float64) *prom.QueryResult {
		pts := make([]prom.DataPoint, len(vals))
		for i, v := range vals {
			pts[i] = prom.DataPoint{Timestamp: start.Add(time.Duration(i) * time.Minute).Unix(), Value: v}
		}
		return &prom.QueryResult{
			ResultType: "matrix",
			Series:     []prom.Series{{Labels: map[string]string{"namespace": "app", "pod": "web-1", "container": "web", "uid": "u1"}, DataPoints: pts}},
		}
	}

	cases := []struct {
		name string
		vals []float64
		want float64
	}{
		{"steady zero", []float64{0, 0, 0, 0}, 0},
		{"pre-window count untouched", []float64{20, 20, 20}, 0},
		{"HA replica lag wobble", []float64{20, 19, 20, 21, 20, 21}, 1},
		{"spurious zero blip", []float64{20, 0, 20, 21}, 1},
		{"zero blip followed by lagging replica", []float64{20, 0, 19, 20}, 0},
		{"scrape gap preserves count", []float64{20, math.NaN(), 29}, 9},
		{"negative and inf ignored", []float64{20, -5, math.Inf(1), 23}, 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRestartCounterResult(mk(tc.vals...), scope, start, end, chartRateWindow)
			if len(got.Series) != 1 {
				t.Fatalf("expected 1 series (even for steady zero), got %d", len(got.Series))
			}
			if total := sumPositiveDeltas(got); total != tc.want {
				t.Fatalf("total = %v, want %v (points=%+v)", total, tc.want, got.Series[0].DataPoints)
			}
		})
	}
}

func TestNormalizeRestartCounter_EnforcesWindowBounds(t *testing.T) {
	// If a backend snaps evaluation timestamps before start (e.g., OpenObserve)
	// or after end, pre-start jumps must NOT be counted as in-window restarts,
	// while the latest pre-start sample still serves as baseline for the first
	// in-window sample.
	start := time.Unix(1796550000, 0)
	end := start.Add(time.Hour)
	created := start.Add(-24 * time.Hour)

	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "app",
		Name:        "api-1",
		CurrentPods: []string{"api-1"},
		Created:     map[string]time.Time{"api-1": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "api-1", UID: "u1"}},
	}

	raw := &prom.QueryResult{
		ResultType: "matrix",
		Series: []prom.Series{{
			Labels: map[string]string{"namespace": "app", "pod": "api-1", "container": "api", "uid": "u1"},
			DataPoints: []prom.DataPoint{
				{Timestamp: start.Add(-10 * time.Minute).Unix(), Value: 5},
				{Timestamp: start.Add(-2 * time.Minute).Unix(), Value: 7}, // pre-window jump (+2), must NOT be counted
				{Timestamp: start.Add(10 * time.Minute).Unix(), Value: 9}, // in-window jump (+2)
				{Timestamp: end.Add(5 * time.Minute).Unix(), Value: 15},   // post-end, must be dropped
			},
		}},
	}

	got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
	if total := sumPositiveDeltas(got); total != 2 {
		t.Fatalf("total = %v, want 2 (pts=%+v)", total, got.Series[0].DataPoints)
	}
	for _, dp := range got.Series[0].DataPoints {
		if dp.Timestamp > end.Unix() {
			t.Fatalf("post-end timestamp leaked: %d > %d", dp.Timestamp, end.Unix())
		}
	}
}

func TestNormalizeRestartCounter_ScrapeOutageAtStartDoesNotCountPreWindow(t *testing.T) {
	end := time.Unix(1796560000, 0)
	start := end.Add(-12 * time.Hour)
	created := start.Add(-48 * time.Hour)

	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "app",
		Name:        "old-pod",
		CurrentPods: []string{"old-pod"},
		Created:     map[string]time.Time{"old-pod": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "old-pod", UID: "u-old"}},
	}

	raw := &prom.QueryResult{
		ResultType: "matrix",
		Series: []prom.Series{{
			Labels: map[string]string{"namespace": "app", "pod": "old-pod", "container": "app", "uid": "u-old"},
			DataPoints: []prom.DataPoint{
				{Timestamp: start.Add(2 * time.Hour).Unix(), Value: 94},
				{Timestamp: start.Add(3 * time.Hour).Unix(), Value: 96},
				{Timestamp: start.Add(4 * time.Hour).Unix(), Value: 99},
			},
		}},
	}

	got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
	if total := sumPositiveDeltas(got); total != 5 {
		t.Fatalf("total = %v, want 5 (pre-window 94 must not be counted)", total)
	}
}

func TestNormalizeRestartCounter_MultiContainerIndependent(t *testing.T) {
	end := time.Unix(1796560000, 0)
	start := end.Add(-time.Hour)
	created := start.Add(-2 * time.Hour)

	scope := &PodScope{
		Kind:        "Pod",
		Namespace:   "app",
		Name:        "multi-1",
		CurrentPods: []string{"multi-1"},
		Created:     map[string]time.Time{"multi-1": created},
		Identities:  []prom.WorkloadPodIdentity{{Name: "multi-1", UID: "u-m"}},
	}

	raw := &prom.QueryResult{
		ResultType: "matrix",
		Series: []prom.Series{
			{
				Labels: map[string]string{"namespace": "app", "pod": "multi-1", "container": "app", "uid": "u-m"},
				DataPoints: []prom.DataPoint{
					{Timestamp: start.Unix(), Value: 0},
					{Timestamp: start.Add(20 * time.Minute).Unix(), Value: 1},
					{Timestamp: start.Add(40 * time.Minute).Unix(), Value: 2},
				},
			},
			{
				Labels: map[string]string{"namespace": "app", "pod": "multi-1", "container": "sidecar", "uid": "u-m"},
				DataPoints: []prom.DataPoint{
					{Timestamp: start.Unix(), Value: 5},
					{Timestamp: start.Add(40 * time.Minute).Unix(), Value: 5},
				},
			},
		},
	}

	got := normalizeRestartCounterResult(raw, scope, start, end, chartRateWindow)
	if len(got.Series) != 2 {
		t.Fatalf("got %d series, want 2", len(got.Series))
	}
	if total := sumPositiveDeltas(got); total != 2 {
		t.Fatalf("total = %v, want 2", total)
	}
}

func TestReadChart_StaleWrongUIDFallsBackToGKE(t *testing.T) {
	// If conventional KSM returns only a stale wrong-UID series for a replaced
	// Pod, normalization drops it before deciding GKE fallback so GKE native
	// restarts can still serve the chart.
	c := gkeFixture(t, fixtureIssuer, 1)
	c.findGKEChartStore(t.Context(), 0, ErrPrometheusNotFound)
	g := c.gkeChartStore()
	if g == nil {
		t.Fatal("fixture frontend not discovered")
	}
	g.configured, g.fallback = true, true
	c.manualURL, c.baseURL, c.prom = "http://configured.invalid", "http://configured.invalid", g.store

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "nginx-abc-222",
			Namespace:         "default",
			UID:               types.UID("uid-current"),
			CreationTimestamp: metav1.NewTime(time.Now().Add(-30 * time.Minute)),
		},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	staleConv := &twoClusterStore{answer: func(string) (*prom.QueryResult, error) {
		now := time.Now().Unix()
		return &prom.QueryResult{
			ResultType: "matrix",
			Series: []prom.Series{{
				Labels: map[string]string{"namespace": "default", "pod": "nginx-abc-222", "container": "nginx", "uid": "uid-deleted"},
				DataPoints: []prom.DataPoint{
					{Timestamp: now - 300, Value: 10},
					{Timestamp: now, Value: 12},
				},
			}},
		}, nil
	}}

	d := chartDeps{
		gke:     g,
		q:       staleConv,
		resolve: func(context.Context, ViewScopeRequest) (ViewScope, error) { return ViewScope{}, nil },
		cache:   k8s.GetResourceCache(),
	}
	got, err := d.readChart(t.Context(), "Pod", "default", "nginx-abc-222", prom.CategoryRestarts, "1h", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != "gke" {
		t.Fatalf("source = %q, want %q (stale wrong-UID conventional series must not block GKE fallback)", got.Source, "gke")
	}
	if got.Start == 0 || got.End <= got.Start || got.StepSeconds != 60 {
		t.Fatalf("missing or invalid window metadata: start=%d end=%d step=%v", got.Start, got.End, got.StepSeconds)
	}
}
