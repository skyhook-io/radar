package prometheus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

// fleetCluster is n GPU nodes, each with one exclusive GPU held by one Pod
// ml/train-<i> (uid-<i>) on node n<i>.
func fleetCluster(t *testing.T, n int) *k8s.ResourceCache {
	t.Helper()
	var objs []runtime.Object
	for i := 1; i <= n; i++ {
		node := fmt.Sprintf("n%d", i)
		objs = append(objs, exclusiveGPUNode(node), gpuPod("ml", fmt.Sprintf("train-%d", i), fmt.Sprintf("uid-%d", i), node, nil, nil))
	}
	return initGPUCache(t, objs...)
}

// fleetSeries is the quiet 24h compute series of ml/train-<i> on node n<i>.
func fleetSeries(node string) prom.Series {
	i := strings.TrimPrefix(node, "n")
	return advisorySeries(node, "0", map[string]string{"pod": "train-" + i, "pod_uid": "uid-" + i}, advisoryPoints(gpuadvisory.Window, 0, 0.01, nil))
}

func fleetNodeOf(query string) string {
	for i := 1; i <= 9; i++ {
		if n := fmt.Sprintf("n%d", i); strings.Contains(query, `"`+n+`"`) {
			return n
		}
	}
	return ""
}

type testFleet struct {
	*gpuAdvisoryFleet
	id        atomic.Pointer[gpuFleetIdentity]
	resolves  atomic.Int32
	cancelAll context.CancelFunc
}

func newTestFleet(t *testing.T, cache *k8s.ResourceCache, q gpuQuerier, settings GPUFleetSettings) *testFleet {
	t.Helper()
	lifetime, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tf := &testFleet{cancelAll: cancel}
	tf.id.Store(&gpuFleetIdentity{generation: 1, epoch: 1})
	resolve := singleClusterScopeResolver()
	tf.gpuAdvisoryFleet = &gpuAdvisoryFleet{
		settings: settings,
		lifetime: lifetime,
		cache:    cache,
		identity: func() gpuFleetIdentity { return *tf.id.Load() },
		deps: func(context.Context) gpuDeps {
			return gpuDeps{q: q, cache: cache, resolve: func(ctx context.Context, req ViewScopeRequest) (ViewScope, error) {
				tf.resolves.Add(1)
				return resolve(ctx, req)
			}}
		},
		now:         func() time.Time { return advisoryNow },
		minWait:     10 * time.Second,
		nodeTimeout: gpuQueryTimeout,
		wake:        make(chan struct{}, 1),
		nodes:       map[string]GPUFleetNode{},
	}
	return tf
}

var longFleetSettings = GPUFleetSettings{RefreshInterval: time.Hour, PassDeadline: time.Minute, IdleStop: time.Hour}

func (tf *testFleet) node(name string) (GPUFleetNode, bool) {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	n, ok := tf.nodes[name]
	return n, ok
}

func TestGPUFleet_PassResolvesSetupOnceAndSharesOneLimiter(t *testing.T) {
	cache := fleetCluster(t, 6)
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	var presence atomic.Int32
	q := &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				presence.Add(1)
			}
			return allDCGMPresent(query)
		},
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			mu.Lock()
			inFlight++
			maxInFlight = max(maxInFlight, inFlight)
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inFlight--
			mu.Unlock()
			if isComputeQuery(query) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(fleetNodeOf(query))}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix"}, nil
		},
	}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.runPass(context.Background())

	if got := presence.Load(); got != 1 {
		t.Fatalf("%d presence probes in one pass over 6 nodes, want 1", got)
	}
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("%d scope resolutions in one pass over 6 nodes, want 1", got)
	}
	if maxInFlight > gpuAdvisoryQueryConcurrency || maxInFlight < 2 {
		t.Fatalf("at most %d queries in flight across the fleet, want 2 to %d", maxInFlight, gpuAdvisoryQueryConcurrency)
	}
	for i := 1; i <= 6; i++ {
		n, ok := f.node(fmt.Sprintf("n%d", i))
		if !ok || n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 || !n.Devices[0].Fire || !n.EvaluatedAt.Equal(advisoryNow) {
			t.Fatalf("n%d = %+v (ok %v)", i, n, ok)
		}
		if n.Devices[0].Workload != nil {
			t.Fatalf("fleet reads name no workload, got %+v", n.Devices[0].Workload)
		}
	}
}

// countGPUPodIndexes counts how often the GPU Pod index is built.
func countGPUPodIndexes(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	t.Cleanup(func() { indexGPUPods = indexGPUPodsByNode })
	indexGPUPods = func(cache *k8s.ResourceCache) (map[string][]*corev1.Pod, error) {
		n.Add(1)
		return indexGPUPodsByNode(cache)
	}
	return &n
}

func TestGPUFleet_PassBuildsTheGPUPodIndexOnce(t *testing.T) {
	cache := fleetCluster(t, 4)
	indexes := countGPUPodIndexes(t)
	q := &fakeGPUQuerier{
		onInstant: allDCGMPresent,
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if isComputeQuery(query) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(fleetNodeOf(query))}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix"}, nil
		},
	}
	f := newTestFleet(t, cache, q, longFleetSettings)
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("outcome = %v", outcome)
	}
	if got := indexes.Load(); got != 1 {
		t.Fatalf("%d GPU Pod indexes for one pass over 4 Nodes, want 1", got)
	}
	for i := 1; i <= 4; i++ {
		if n, _ := f.node(fmt.Sprintf("n%d", i)); len(n.Devices) != 1 || !n.Devices[0].Fire {
			t.Fatalf("n%d = %+v, want its quiet GPU judged from the shared index", i, n)
		}
	}

	indexes.Store(0)
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"}
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, cache: cache, resolve: singleClusterScopeResolver()}, target, GPUAdvisoryNodeAccess{}, advisoryNow)
	if err != nil || len(resp.Devices) != 1 || indexes.Load() != 1 {
		t.Fatalf("the per-Node route: err %v, %d devices, %d indexes; want its own index as before", err, len(resp.Devices), indexes.Load())
	}
}

func TestGPUFleet_SetupWaitsForTheFleetLimiter(t *testing.T) {
	cache := fleetCluster(t, 1)
	q := advisoryQuerier()
	limit := make(chan struct{}, gpuAdvisoryQueryConcurrency)
	for range cap(limit) {
		limit <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	setup, _, err := readGPUFleetPassSetup(ctx, gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, limit, advisoryNow)
	if setup != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("setup = %+v, err = %v; want it to wait for a limiter slot", setup, err)
	}
	if len(q.instantCalls)+len(q.rangeCalls) != 0 {
		t.Fatalf("setup queried without a limiter slot: %v %v", q.instantCalls, q.rangeCalls)
	}
}

func TestGPUFleet_SetupFailureMarksEveryDueNode(t *testing.T) {
	cache := fleetCluster(t, 2)
	q := &fakeGPUQuerier{onInstant: func(query string) (*prom.QueryResult, error) {
		if strings.HasPrefix(query, "absent_over_time(") {
			return &prom.QueryResult{ResultType: "vector", Series: []prom.Series{{DataPoints: []prom.DataPoint{{Value: 1}}}}}, nil
		}
		return &prom.QueryResult{ResultType: "vector"}, nil
	}}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.runPass(context.Background())
	for _, name := range []string{"n1", "n2"} {
		if n, ok := f.node(name); !ok || n.Status != GPUTelemetryNoDCGMSeries {
			t.Fatalf("%s = %+v (ok %v), want no_dcgm_series", name, n, ok)
		}
	}
	if len(q.rangeCalls) != 0 {
		t.Fatalf("no node is read without DCGM: %v", q.rangeCalls)
	}
}

func TestGPUFleet_OversizedNodeFailsAlone(t *testing.T) {
	cache := fleetCluster(t, 2)
	q := advisoryQuerier()
	q.onRange = func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
		node := fleetNodeOf(query)
		if node == "n2" {
			return nil, fmt.Errorf("prom.HTTPTransport: %w", prom.ErrResponseTooLarge)
		}
		if isComputeQuery(query) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(node)}}, nil
		}
		return &prom.QueryResult{ResultType: "matrix"}, nil
	}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.runPass(context.Background())
	if n, _ := f.node("n2"); n.Status != GPUTelemetryQueryFailed || len(n.Devices) != 0 {
		t.Fatalf("n2 = %+v, want query_failed", n)
	}
	if n, _ := f.node("n1"); n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 || !n.Devices[0].Fire {
		t.Fatalf("n1 = %+v, want its quiet GPU judged", n)
	}
}

func TestGPUFleet_DueOrderIsNeverReadThenOldest(t *testing.T) {
	now := advisoryNow
	nodes := map[string]GPUFleetNode{
		"a-fresh": {LastAttemptAt: now.Add(-time.Minute)},
		"b-old":   {LastAttemptAt: now.Add(-20 * time.Minute)},
		// A failed attempt keeps an older decision but is not due again
		// before a refresh interval.
		"c-older":  {LastAttemptAt: now.Add(-40 * time.Minute)},
		"f-failed": {EvaluatedAt: now.Add(-15 * time.Minute), LastAttemptAt: now.Add(-time.Minute), LastError: GPUTelemetryQueryFailed},
	}
	targets := map[string]bool{"a-fresh": true, "b-old": true, "c-older": true, "d-new": true, "e-new": true, "f-failed": true}
	got := gpuFleetDue(nodes, targets, now, 10*time.Minute)
	want := []string{"d-new", "e-new", "c-older", "b-old"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("due = %v, want %v", got, want)
	}
}

func TestGPUFleet_PassDeadlineDoesNotStarveNodes(t *testing.T) {
	cache := fleetCluster(t, 3)
	q := &ctxQuerier{fakeGPUQuerier: advisoryQuerier()}
	q.block.Store(true)
	q.onRange = func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
		node := fleetNodeOf(query)
		if isComputeQuery(query) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(node)}}, nil
		}
		return &prom.QueryResult{ResultType: "matrix"}, nil
	}
	settings := longFleetSettings
	settings.PassDeadline = 150 * time.Millisecond
	f := newTestFleet(t, cache, q, settings)
	f.runPass(context.Background())
	if _, ok := f.node("n1"); ok {
		t.Fatal("n1 was published although the pass deadline cut its read")
	}
	for _, name := range []string{"n2", "n3"} {
		if _, ok := f.node(name); !ok {
			t.Fatalf("%s was not read in the first pass", name)
		}
	}
	q.block.Store(false)
	q.rangeCalls = nil
	f.runPass(context.Background())
	if _, ok := f.node("n1"); !ok {
		t.Fatal("n1 was not read in the next pass")
	}
	for _, call := range q.rangeCalls {
		if n := fleetNodeOf(call); n != "n1" {
			t.Fatalf("the next pass re-read %s before it was due", n)
		}
	}
}

func TestGPUFleet_SetupIsResolvedOncePerFullRefresh(t *testing.T) {
	cache := fleetCluster(t, 3)
	var presence []string
	var presenceMu sync.Mutex
	q := &ctxQuerier{fakeGPUQuerier: &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				presenceMu.Lock()
				presence = append(presence, query)
				presenceMu.Unlock()
			}
			return allDCGMPresent(query)
		},
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if isComputeQuery(query) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(fleetNodeOf(query))}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix"}, nil
		},
	}}
	q.block.Store(true)
	settings := longFleetSettings
	settings.PassDeadline = 150 * time.Millisecond
	f := newTestFleet(t, cache, q, settings)
	clock := &fleetClock{t: advisoryNow}
	f.now = clock.now

	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassRetry {
		t.Fatalf("a pass cut by its deadline = %v, want retry", outcome)
	}
	q.block.Store(false)
	clock.add(10 * time.Second)
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("the pass finishing the refresh = %v, want done", outcome)
	}
	if len(presence) != 1 || f.resolves.Load() != 1 {
		t.Fatalf("%d presence probes and %d scope resolutions over one refresh of two passes, want 1 each", len(presence), f.resolves.Load())
	}
	f.mu.Lock()
	took, at := f.lastRefreshDuration, f.lastRefreshAt
	f.mu.Unlock()
	if took != 10*time.Second || !at.Equal(clock.now()) {
		t.Fatalf("last refresh = %s at %s, want the two passes' 10s ending now", took, at)
	}
	for _, spec := range dcgmMetrics {
		if spec.kind == dcgmKindFBFree && strings.Contains(presence[0], spec.name) {
			t.Fatalf("the fleet presence probe asks for %s, which the advisory never reads: %s", spec.name, presence[0])
		}
	}

	clock.add(longFleetSettings.RefreshInterval)
	f.runPass(context.Background())
	if len(presence) != 2 || f.resolves.Load() != 2 {
		t.Fatalf("the next refresh reused the previous refresh's setup: %d probes, %d resolutions", len(presence), f.resolves.Load())
	}
}

func TestGPUFleet_RefreshEndsWhenTheNodesDueAtItsStartWereRead(t *testing.T) {
	cache := fleetCluster(t, 3)
	var probes atomic.Int32
	q := &ctxQuerier{fakeGPUQuerier: advisoryQuerier()}
	q.onInstant = func(query string) (*prom.QueryResult, error) {
		if strings.Contains(query, dcgmPresenceTagLabel) {
			probes.Add(1)
		}
		return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
	}
	q.onRange = func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
		if isComputeQuery(query) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(fleetNodeOf(query))}}, nil
		}
		return &prom.QueryResult{ResultType: "matrix"}, nil
	}
	q.block.Store(true)
	settings := longFleetSettings
	settings.PassDeadline = 150 * time.Millisecond
	f := newTestFleet(t, cache, q, settings)
	clock := &fleetClock{t: advisoryNow}
	f.now = clock.now
	f.running = true // test drives runPass and clock synchronously
	f.runPass(context.Background())

	// By the next pass n2 and n3 are due again and n3 is cut: a backlog that
	// never empties the due list still ends the refresh begun for n1-n3.
	clock.add(longFleetSettings.RefreshInterval)
	n3 := "n3"
	q.blockNode.Store(&n3)
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassRetry {
		t.Fatalf("outcome = %v, want retry for n3", outcome)
	}
	f.mu.Lock()
	at, setup := f.lastRefreshAt, f.setup
	f.mu.Unlock()
	if !at.Equal(clock.now()) || setup != nil {
		t.Fatalf("refresh not ended once n1-n3 were each attempted: last %s, setup kept %v", at, setup != nil)
	}
	f.runPass(context.Background())
	if got := probes.Load(); got != 2 {
		t.Fatalf("%d presence probes, want a new one for the next refresh", got)
	}
}

func TestGPUFleet_AHealthyNodeDoesNotResetTheBackoffOfAFailedPass(t *testing.T) {
	cache := fleetCluster(t, 5)
	q := &slowQuerier{fakeGPUQuerier: advisoryQuerier(fleetSeries("n1")), fast: "n1"}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.nodeTimeout = 20 * time.Millisecond
	f.owner, f.failures = f.identity(), 2
	outcome := f.runPass(context.Background())
	f.mu.Lock()
	f.afterPassLocked(outcome)
	failures := f.failures
	f.mu.Unlock()
	if outcome != gpuFleetPassFailed || failures != 3 {
		t.Fatalf("outcome %v, failures %d; want failed and 3", outcome, failures)
	}
	if n, _ := f.node("n1"); n.Status != GPUTelemetryAvailable {
		t.Fatalf("n1 = %+v, want read", n)
	}
}

// hangingSetupQuerier holds every instant query until its context ends.
type hangingSetupQuerier struct{ *fakeGPUQuerier }

func (q *hangingSetupQuerier) QueryAtPost(ctx context.Context, _ string, _ time.Time) (*prom.QueryResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestGPUFleet_SetupHangingToThePassDeadlineFailsThePass(t *testing.T) {
	cache := fleetCluster(t, 2)
	settings := longFleetSettings
	settings.PassDeadline = 50 * time.Millisecond
	f := newTestFleet(t, cache, &hangingSetupQuerier{advisoryQuerier()}, settings)
	f.owner = f.identity()
	f.nodes["n1"] = GPUFleetNode{EvaluatedAt: advisoryNow.Add(-2 * time.Hour), LastAttemptAt: advisoryNow.Add(-2 * time.Hour), Status: GPUTelemetryAvailable, Devices: []GPUAdvisoryDevice{{Node: "n1", Fire: true}}}
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassFailed {
		t.Fatalf("a pass whose setup hung to the deadline = %v, want failed", outcome)
	}
	if n, _ := f.node("n1"); n.Status != GPUTelemetryAvailable || n.LastError != GPUTelemetryQueryFailed {
		t.Fatalf("n1 = %+v, want its decision kept with the failure", n)
	}
	if n, _ := f.node("n2"); n.Status != GPUTelemetryQueryFailed {
		t.Fatalf("never-judged n2 = %+v, want query_failed", n)
	}
}

func TestGPUFleet_UnreachableBackendDropsTheCachedSetup(t *testing.T) {
	cache := fleetCluster(t, 2)
	q := &ctxQuerier{fakeGPUQuerier: advisoryQuerier(fleetSeries("n1"), fleetSeries("n2"))}
	q.block.Store(true)
	settings := longFleetSettings
	settings.PassDeadline = 150 * time.Millisecond
	f := newTestFleet(t, cache, q, settings)
	f.runPass(context.Background())
	f.mu.Lock()
	cached := f.setup != nil
	f.mu.Unlock()
	if !cached {
		t.Fatal("a refresh left unfinished dropped its setup")
	}
	f.deps = func(context.Context) gpuDeps { return gpuDeps{cache: cache, connectErr: ErrPrometheusNotFound} }
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassFailed {
		t.Fatalf("a pass without a backend = %v, want failed", outcome)
	}
	if s := f.snapshot(); s.Status != GPUFleetPrometheusUnavailable {
		t.Fatalf("status = %q with a cached setup and no backend", s.Status)
	}
}

// ctxQuerier holds n1's range queries (or blockNode's, when set) until their
// context ends while block is set, as a slow Prometheus would.
type ctxQuerier struct {
	*fakeGPUQuerier
	block     atomic.Bool
	blockNode atomic.Pointer[string]
}

func (c *ctxQuerier) QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	blocked := "n1"
	if n := c.blockNode.Load(); n != nil {
		blocked = *n
	}
	if fleetNodeOf(query) == blocked && c.block.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.fakeGPUQuerier.QueryRangePost(ctx, query, start, end, step)
}

func TestGPUFleet_LoopRetriesSoonAfterACutPass(t *testing.T) {
	cache := fleetCluster(t, 3)
	q := &ctxQuerier{fakeGPUQuerier: advisoryQuerier()}
	q.block.Store(true)
	q.onRange = func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
		if isComputeQuery(query) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{fleetSeries(fleetNodeOf(query))}}, nil
		}
		return &prom.QueryResult{ResultType: "matrix"}, nil
	}
	settings := longFleetSettings
	settings.PassDeadline = 150 * time.Millisecond
	f := newTestFleet(t, cache, q, settings)
	f.minWait = 20 * time.Millisecond
	f.snapshot()
	waitFor(t, "the first pass", func() bool { _, a := f.node("n2"); _, b := f.node("n3"); return a && b })
	q.block.Store(false)
	waitFor(t, "n1, which the first pass's deadline cut", func() bool { _, ok := f.node("n1"); return ok })
}

func TestGPUFleet_ExpiredReadsAreWithheld(t *testing.T) {
	cache := fleetCluster(t, 2)
	f := newTestFleet(t, cache, advisoryQuerier(), GPUFleetSettings{RefreshInterval: 10 * time.Minute, PassDeadline: 3 * time.Minute, IdleStop: time.Hour})
	quiet := []GPUAdvisoryDevice{{Node: "n1", Fire: true}}
	f.owner = f.identity()
	f.nodes["n1"] = GPUFleetNode{EvaluatedAt: advisoryNow.Add(-24 * time.Minute), Status: GPUTelemetryAvailable, Devices: quiet}
	f.nodes["n2"] = GPUFleetNode{EvaluatedAt: advisoryNow.Add(-22 * time.Minute), Status: GPUTelemetryAvailable, Devices: quiet}
	s := f.snapshot()
	if n := s.Nodes["n1"]; n.Status != GPUFleetNodeExpired || n.Devices != nil || !n.EvaluatedAt.Equal(advisoryNow.Add(-24*time.Minute)) {
		t.Fatalf("a read older than two refreshes and a pass = %+v, want expired", n)
	}
	if n := s.Nodes["n2"]; n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 {
		t.Fatalf("a read within the bound = %+v", n)
	}
}

// fleetClock is a settable clock for a test fleet.
type fleetClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fleetClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fleetClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// switchableQuerier fails the setup's instant queries while failInstant is
// set, and the Node reads' range queries while failRange is.
type switchableQuerier struct {
	*fakeGPUQuerier
	failInstant, failRange atomic.Bool
}

func (q *switchableQuerier) QueryAtPost(ctx context.Context, query string, at time.Time) (*prom.QueryResult, error) {
	if q.failInstant.Load() {
		return nil, errors.New("prometheus is sick")
	}
	return q.fakeGPUQuerier.QueryAtPost(ctx, query, at)
}

func (q *switchableQuerier) QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	if q.failRange.Load() {
		return nil, errors.New("prometheus is sick")
	}
	return q.fakeGPUQuerier.QueryRangePost(ctx, query, start, end, step)
}

func TestGPUFleet_FailedRefreshKeepsTheLastGoodDecisionUntilExpiry(t *testing.T) {
	cache := fleetCluster(t, 1)
	q := &switchableQuerier{fakeGPUQuerier: advisoryQuerier(fleetSeries("n1"))}
	settings := GPUFleetSettings{RefreshInterval: 10 * time.Minute, PassDeadline: 3 * time.Minute, IdleStop: time.Hour}
	f := newTestFleet(t, cache, q, settings)
	clock := &fleetClock{t: advisoryNow}
	f.now = clock.now
	// The test drives every pass; snapshots must not start the loop.
	f.running = true
	f.runPass(context.Background())
	good, _ := f.node("n1")
	if good.Status != GPUTelemetryAvailable || len(good.Devices) != 1 {
		t.Fatalf("n1 = %+v, want a decision", good)
	}

	clock.add(10 * time.Minute)
	q.failRange.Store(true)
	f.runPass(context.Background())
	n, _ := f.node("n1")
	if n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 || !n.EvaluatedAt.Equal(advisoryNow) {
		t.Fatalf("a failed refresh replaced the last good decision: %+v", n)
	}
	if n.LastError != GPUTelemetryQueryFailed || !n.LastAttemptAt.Equal(clock.now()) {
		t.Fatalf("the failure is not recorded next to the decision: %+v", n)
	}
	if s := f.snapshot(); s.Nodes["n1"].Status != GPUTelemetryAvailable {
		t.Fatalf("a decision within MaxAge withheld: %+v", s.Nodes["n1"])
	}
	clock.add(14 * time.Minute)
	if s := f.snapshot(); s.Nodes["n1"].Status != GPUFleetNodeExpired || s.Nodes["n1"].LastError != GPUTelemetryQueryFailed {
		t.Fatalf("a decision older than MaxAge = %+v, want expired with its failure", s.Nodes["n1"])
	}

	q.failRange.Store(false)
	f.runPass(context.Background())
	if n, _ := f.node("n1"); n.LastError != "" || !n.EvaluatedAt.Equal(clock.now()) {
		t.Fatalf("a successful read kept the old failure: %+v", n)
	}
}

func TestGPUFleet_SetupFailureKeepsDecisionsAndFailsOnlyUnjudgedNodes(t *testing.T) {
	cache := fleetCluster(t, 2)
	q := &switchableQuerier{fakeGPUQuerier: advisoryQuerier(fleetSeries("n1"))}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.owner = f.identity()
	f.nodes["n1"] = GPUFleetNode{EvaluatedAt: advisoryNow.Add(-2 * time.Hour), LastAttemptAt: advisoryNow.Add(-2 * time.Hour), Status: GPUTelemetryAvailable, Devices: []GPUAdvisoryDevice{{Node: "n1", Fire: true}}}
	q.failInstant.Store(true)
	f.runPass(context.Background())
	if n, _ := f.node("n1"); n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 || n.LastError != GPUTelemetryQueryFailed {
		t.Fatalf("a failed presence probe replaced n1's decision: %+v", n)
	}
	if n, ok := f.node("n2"); !ok || n.Status != GPUTelemetryQueryFailed {
		t.Fatalf("never-judged n2 = %+v (ok %v), want query_failed", n, ok)
	}
	f.mu.Lock()
	due := gpuFleetDue(f.nodes, map[string]bool{"n1": true, "n2": true}, advisoryNow, longFleetSettings.RefreshInterval)
	f.mu.Unlock()
	if len(due) != 2 {
		t.Fatalf("a setup failure read no Node, so both stay due; due = %v", due)
	}
}

func TestGPUFleet_BacksOffAfterConsecutiveFailures(t *testing.T) {
	cache := fleetCluster(t, 2)
	q := &switchableQuerier{fakeGPUQuerier: advisoryQuerier(fleetSeries("n1"), fleetSeries("n2"))}
	q.failInstant.Store(true)
	settings := GPUFleetSettings{RefreshInterval: time.Minute, PassDeadline: time.Minute, IdleStop: time.Hour}
	f := newTestFleet(t, cache, q, settings)
	var waits []time.Duration
	for range 5 {
		outcome := f.runPass(context.Background())
		if outcome != gpuFleetPassFailed {
			t.Fatalf("a pass whose presence probe failed = %v, want failed", outcome)
		}
		f.mu.Lock()
		waits = append(waits, f.afterPassLocked(outcome))
		f.mu.Unlock()
	}
	if want := "[10s 20s 40s 1m0s 1m0s]"; fmt.Sprint(waits) != want {
		t.Fatalf("waits after failed passes = %v, want %s (doubling, capped at the refresh)", waits, want)
	}
	if got := f.resolves.Load(); got != 5 {
		t.Fatalf("%d setups for 5 passes", got)
	}
	f.mu.Lock()
	failed := f.failures
	f.mu.Unlock()
	if failed != 5 {
		t.Fatalf("%d failed passes recorded, want 5", failed)
	}

	q.failInstant.Store(false)
	outcome := f.runPass(context.Background())
	f.mu.Lock()
	wait := f.afterPassLocked(outcome)
	failures := f.failures
	f.mu.Unlock()
	if outcome != gpuFleetPassDone || failures != 0 || wait != time.Minute {
		t.Fatalf("after a good pass: outcome %v, failures %d, wait %s; want done, 0, the refresh", outcome, failures, wait)
	}
}

// slowQuerier holds every range query until its context ends, as a
// Prometheus too slow to answer would.
// fast names a Node it answers at once.
type slowQuerier struct {
	*fakeGPUQuerier
	fast string
}

func (q *slowQuerier) QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	if q.fast != "" && fleetNodeOf(query) == q.fast {
		return q.fakeGPUQuerier.QueryRangePost(ctx, query, start, end, step)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestGPUFleet_PassEndsEarlyAfterConsecutiveNodeTimeouts(t *testing.T) {
	cache := fleetCluster(t, 8)
	q := &slowQuerier{fakeGPUQuerier: advisoryQuerier()}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.nodeTimeout = 20 * time.Millisecond
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassFailed {
		t.Fatalf("a pass of timeouts = %v, want failed", outcome)
	}
	attempted := 0
	for i := 1; i <= 8; i++ {
		if n, ok := f.node(fmt.Sprintf("n%d", i)); ok {
			if n.LastError != GPUTelemetryQueryFailed {
				t.Fatalf("n%d = %+v, want query_failed", i, n)
			}
			attempted++
		}
	}
	if attempted < gpuFleetMaxNodeTimeouts || attempted > gpuFleetMaxNodeTimeouts+gpuFleetNodeConcurrency-1 {
		t.Fatalf("%d of 8 Nodes attempted, want the pass to end after %d timeouts", attempted, gpuFleetMaxNodeTimeouts)
	}
}

// rangeThrough answers the pass setup from the fake and sends every Node read
// to store.
type rangeThrough struct {
	*fakeGPUQuerier
	store gpuQuerier
}

func (q rangeThrough) QueryRangePost(ctx context.Context, query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
	return q.store.QueryRangePost(ctx, query, start, end, step)
}

func TestGPUFleet_SlowPrometheusTimesNodeReadsOutWithoutRediscovery(t *testing.T) {
	runs := stubRediscovery(t, func(string) error { return nil })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query_range" {
			// The server notices the client leaving only once the body is read.
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[0,"1"]}]}}`)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(fake.NewClientset(), nil, "test", nil, false, nil)
	t.Cleanup(func() { c.Close() })
	c.baseURL = srv.URL
	// Scaled down: the shared client's 10s gives up before a Node read's 25s.
	c.httpClient.Timeout = 50 * time.Millisecond

	cache := fleetCluster(t, 8)
	setup := advisoryQuerier()
	f := newTestFleet(t, cache, nil, longFleetSettings)
	f.nodeTimeout = 150 * time.Millisecond
	f.deps = func(ctx context.Context) gpuDeps {
		d := c.gpuAdvisoryFleet.deps(ctx)
		return gpuDeps{q: rangeThrough{setup, d.q}, resolve: singleClusterScopeResolver(), cache: cache, connectErr: d.connectErr}
	}
	f.owner, f.failures = f.identity(), 2
	outcome := f.runPass(context.Background())
	f.mu.Lock()
	f.afterPassLocked(outcome)
	failures := f.failures
	f.mu.Unlock()
	attempted := 0
	for i := 1; i <= 8; i++ {
		if _, ok := f.node(fmt.Sprintf("n%d", i)); ok {
			attempted++
		}
	}
	if outcome != gpuFleetPassFailed || failures != 3 || attempted > gpuFleetMaxNodeTimeouts+gpuFleetNodeConcurrency-1 {
		t.Fatalf("outcome %v, failures %d, %d of 8 Nodes attempted; want failed, 3, the pass ended after %d timeouts", outcome, failures, attempted, gpuFleetMaxNodeTimeouts)
	}
	select {
	case run := <-runs:
		t.Fatalf("a fleet query asked for rediscovery: %s", run)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestGPUFleet_PassWhoseEveryNodeReadFailedBacksOff(t *testing.T) {
	cache := fleetCluster(t, 3)
	q := advisoryQuerier()
	q.onRange = func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
		return nil, errors.New("bad gateway")
	}
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.owner, f.failures = f.identity(), 2
	outcome := f.runPass(context.Background())
	f.mu.Lock()
	f.afterPassLocked(outcome)
	failures := f.failures
	f.mu.Unlock()
	if outcome != gpuFleetPassFailed || failures != 3 {
		t.Fatalf("outcome %v, failures %d; want failed and 3", outcome, failures)
	}
}

func TestGPUFleet_OnlyNodesWithExclusiveWholeGPUsAreRead(t *testing.T) {
	shared := gpuNode("shared", "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing", "nvidia.com/gpu.replicas": "4"}, nil, corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("4")})
	cache := initGPUCache(t,
		exclusiveGPUNode("n1"), gpuPod("ml", "train-1", "uid-1", "n1", nil, nil),
		exclusiveGPUNode("idle"),
		shared, gpuPod("ml", "slice", "uid-s", "shared", nil, nil),
	)
	byNode, err := indexGPUPodsByNode(cache)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := gpuFleetTargets(cache, byNode)
	if err != nil || fmt.Sprint(targets) != "map[n1:true]" {
		t.Fatalf("targets = %v, err %v; want only n1", targets, err)
	}
}

func TestGPUFleet_ConcurrentRequestsStartOneRefresher(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if s := f.snapshot(); s.Status != GPUFleetAvailable {
				t.Errorf("status = %q", s.Status)
			}
		})
	}
	wg.Wait()
	waitFor(t, "the first pass", func() bool { _, ok := f.node("n1"); return ok })
	time.Sleep(50 * time.Millisecond)
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("%d passes for 20 concurrent requests, want 1", got)
	}
	if s := f.snapshot(); len(s.Nodes) != 1 {
		t.Fatalf("snapshot = %+v", s)
	}
}

func TestGPUFleet_ConnectionChangeRefusesPublicationAndDropsResults(t *testing.T) {
	cache := fleetCluster(t, 2)
	release := make(chan struct{})
	q := advisoryQuerier()
	q.onRange = func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
		if fleetNodeOf(query) == "n2" {
			<-release
		}
		return &prom.QueryResult{ResultType: "matrix"}, nil
	}
	f := newTestFleet(t, cache, q, longFleetSettings)
	done := make(chan struct{})
	go func() { f.runPass(context.Background()); close(done) }()
	waitFor(t, "n1's read", func() bool { _, ok := f.node("n1"); return ok })
	f.id.Store(&gpuFleetIdentity{generation: 2, epoch: 1})
	close(release)
	<-done
	if _, ok := f.node("n2"); ok {
		t.Fatal("a read from the previous backend was published")
	}
	if s := f.snapshot(); len(s.Nodes) != 0 {
		t.Fatalf("results from the previous backend are still served: %+v", s.Nodes)
	}
}

func TestGPUFleet_IdleStopAndRestart(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(fleetSeries("n1")), GPUFleetSettings{RefreshInterval: 20 * time.Millisecond, PassDeadline: time.Minute, IdleStop: time.Millisecond})
	clock := advisoryNow
	var clockMu sync.Mutex
	f.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	f.snapshot()
	waitFor(t, "the first pass", func() bool { _, ok := f.node("n1"); return ok })
	clockMu.Lock()
	clock = clock.Add(time.Second)
	clockMu.Unlock()
	waitFor(t, "the idle stop", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return !f.running })
	if s := f.snapshot(); len(s.Nodes) != 1 {
		t.Fatalf("an idle stop dropped retained results: %+v", s.Nodes)
	}
	f.mu.Lock()
	running := f.running
	f.mu.Unlock()
	if !running {
		t.Fatal("a request after an idle stop did not restart the refresher")
	}
}

func TestGPUFleet_IdleStopIsOnTimeWhenRefreshIsLonger(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(fleetSeries("n1")), GPUFleetSettings{RefreshInterval: time.Hour, PassDeadline: time.Minute, IdleStop: 100 * time.Millisecond})
	f.now = time.Now
	f.snapshot()
	waitFor(t, "the idle stop", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return !f.running })
	if got := f.resolves.Load(); got != 1 {
		t.Fatalf("%d passes before the idle stop, want 1", got)
	}
}

func TestGPUFleet_ClosedConnectionStopsTheRefresher(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	f.snapshot()
	waitFor(t, "the first pass", func() bool { _, ok := f.node("n1"); return ok })
	f.cancelAll()
	waitFor(t, "the refresher to stop", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return !f.running })
	f.snapshot()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running {
		t.Fatal("a closed connection restarted the refresher")
	}
}

func TestGPUFleet_NamespaceScopedPodCacheDoesNotRun(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
		Client: fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-1", "uid-1", "n1", nil, nil)),
		ResourceScopes: map[string]k8score.ResourceScope{
			k8score.Nodes: {Enabled: true},
			k8score.Pods:  {Enabled: true, Namespace: "ml"},
		},
		DeferredTypes: map[string]bool{},
	}); err != nil {
		t.Fatal(err)
	}
	q := advisoryQuerier()
	f := newTestFleet(t, k8s.GetResourceCache(), q, longFleetSettings)
	if s := f.snapshot(); s.Status != GPUFleetPodCacheScoped || s.Nodes != nil {
		t.Fatalf("snapshot = %+v, want pod_cache_scoped", s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running || len(q.instantCalls)+len(q.rangeCalls) != 0 {
		t.Fatal("a namespace-scoped Pod cache started the fleet read")
	}
}

func TestGPUFleet_RetriesSoonWhileThePodCacheSyncs(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetTestState)
	client := fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-1", "uid-1", "n1", nil, nil))
	if err := k8s.InitTestPromotedSyncingCache(client, 50*time.Millisecond, 5*time.Second, map[string]time.Duration{"pods": 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	f := newTestFleet(t, k8s.GetResourceCache(), advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	f.minWait = 20 * time.Millisecond
	f.snapshot()
	waitFor(t, "n1 to be read once the Pod cache synced", func() bool { _, ok := f.node("n1"); return ok })
}

func TestGPUFleet_UnreachablePrometheusIsTheFleetStatus(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(), longFleetSettings)
	f.running = true // test drives runPass synchronously; avoid racing a background loop against id.Store
	f.deps = func(context.Context) gpuDeps { return gpuDeps{cache: cache, connectErr: ErrPrometheusNotFound} }
	f.runPass(context.Background())
	if s := f.snapshot(); s.Status != GPUFleetPrometheusUnavailable {
		t.Fatalf("status = %q after a pass found no Prometheus, want prometheus_unavailable", s.Status)
	}
	f.id.Store(&gpuFleetIdentity{generation: 2, epoch: 1})
	if s := f.snapshot(); s.Status != GPUFleetAvailable {
		t.Fatalf("status = %q for a new backend not read yet, want available", s.Status)
	}
}

func TestGPUFleet_WaitsForTheNodeCache(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetTestState)
	client := fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-1", "uid-1", "n1", nil, nil))
	if err := k8s.InitTestPromotedSyncingCache(client, 50*time.Millisecond, 5*time.Second, map[string]time.Duration{"nodes": 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	f := newTestFleet(t, k8s.GetResourceCache(), advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	f.minWait = 20 * time.Millisecond
	f.snapshot()
	waitFor(t, "n1 to be read once the Node cache synced", func() bool { _, ok := f.node("n1"); return ok })
}

func TestGPUFleet_WithoutANodeInformerWaitsAFullRefresh(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetTestState)
	client := fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-1", "uid-1", "n1", nil, nil))
	if err := k8s.InitScopedTestResourceCache(client, map[string]k8score.ResourceScope{string(k8score.Pods): {Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	indexes := countGPUPodIndexes(t)
	f := newTestFleet(t, k8s.GetResourceCache(), advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	outcome := f.runPass(context.Background())
	f.mu.Lock()
	wait := f.afterPassLocked(outcome)
	f.mu.Unlock()
	if outcome != gpuFleetPassDone || wait != longFleetSettings.RefreshInterval || indexes.Load() != 0 {
		t.Fatalf("outcome %v, wait %s, %d Pod indexes; want done, the refresh interval, none", outcome, wait, indexes.Load())
	}
}

func TestGPUFleet_BackendChangeWakesASleepingRefresher(t *testing.T) {
	cache := fleetCluster(t, 1)
	f := newTestFleet(t, cache, advisoryQuerier(fleetSeries("n1")), longFleetSettings)
	f.snapshot()
	waitFor(t, "the first pass", func() bool { _, ok := f.node("n1"); return ok })
	f.id.Store(&gpuFleetIdentity{generation: 2, epoch: 1})
	if s := f.snapshot(); len(s.Nodes) != 0 {
		t.Fatalf("results of the previous backend served: %+v", s.Nodes)
	}
	waitFor(t, "n1 read from the new backend", func() bool { _, ok := f.node("n1"); return ok })
}

func TestGPUFleetSettingsFromEnv(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY_FLEET_REFRESH", "15m")
	t.Setenv("RADAR_GPU_ADVISORY_FLEET_PASS_DEADLINE", "10s")
	t.Setenv("RADAR_GPU_ADVISORY_FLEET_IDLE_STOP", "nonsense")
	got := GPUFleetSettingsFromEnv()
	want := GPUFleetSettings{RefreshInterval: 15 * time.Minute, PassDeadline: defaultGPUFleetPassDeadline, IdleStop: defaultGPUFleetIdleStop}
	if got != want {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}
}

func TestGPUFleet_ScopeProbeFailureRetainsDecisionAndBacksOff(t *testing.T) {
	cache := fleetCluster(t, 1)
	clock := &fleetClock{t: advisoryNow}
	q := advisoryQuerier(fleetSeries("n1"))
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.now = clock.now
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("initial pass = %v, want done", outcome)
	}
	clock.add(longFleetSettings.RefreshInterval + time.Minute)
	// ResolveViewScope returns unknownViewScope() with nil err when a probe fails
	// or hits viewScopeFlightTimeout; fleet must retain prior decisions and back off.
	f.deps = func(context.Context) gpuDeps {
		return gpuDeps{
			cache: cache,
			q:     q,
			resolve: func(context.Context, ViewScopeRequest) (ViewScope, error) {
				return unknownViewScope(), nil
			},
		}
	}
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassFailed {
		t.Fatalf("scope probe failure pass = %v, want failed", outcome)
	}
	n, ok := f.node("n1")
	if !ok || n.Status != GPUTelemetryAvailable || len(n.Devices) != 1 || n.LastError != GPUTelemetryQueryFailed {
		t.Fatalf("expected retained decision with query_failed LastError, got %+v (ok=%v)", n, ok)
	}
}

func TestGPUFleet_MissingKSMScopeUnknownIsScopeUnprovableNotFailure(t *testing.T) {
	cache := fleetCluster(t, 1)
	clock := &fleetClock{t: advisoryNow}
	q := advisoryQuerier(fleetSeries("n1"))
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.now = clock.now
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("initial pass = %v, want done", outcome)
	}
	clock.add(longFleetSettings.RefreshInterval + time.Minute)
	// Missing kube-state-metrics cluster label returns ViewScopeUnknown with
	// ProbeFailed == false; fleet must record scope_unprovable and not back off.
	f.deps = func(context.Context) gpuDeps {
		return gpuDeps{
			cache: cache,
			q:     q,
			resolve: func(context.Context, ViewScopeRequest) (ViewScope, error) {
				return ViewScope{State: ViewScopeUnknown, Withheld: true, Note: "kube-state-metrics has no series with this cluster's label"}, nil
			},
		}
	}
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("missing KSM pass = %v, want done", outcome)
	}
	n, ok := f.node("n1")
	if !ok || n.Status != GPUTelemetryScopeUnprovable || len(n.Devices) != 0 {
		t.Fatalf("expected scope_unprovable clearing stale devices, got %+v (ok=%v)", n, ok)
	}
}

func TestGPUFleet_ScopeExcludesFramebufferFreeAndRevalidatesAfterTTL(t *testing.T) {
	cache := fleetCluster(t, 2)
	clock := &fleetClock{t: advisoryNow}
	q := advisoryQuerier(fleetSeries("n1"), fleetSeries("n2"))
	var scopeCalls int
	f := newTestFleet(t, cache, q, longFleetSettings)
	f.now = clock.now
	f.deps = func(context.Context) gpuDeps {
		return gpuDeps{
			cache: cache,
			q:     q,
			resolve: func(_ context.Context, req ViewScopeRequest) (ViewScope, error) {
				scopeCalls++
				for _, m := range req.Metrics {
					if strings.Contains(strings.ToLower(m.Name), "fb_free") {
						t.Errorf("fleet scope request unexpectedly included framebuffer free metric %q", m.Name)
					}
				}
				return ViewScope{State: ViewScopeUnlabeled, Filters: map[string]string{}}, nil
			},
		}
	}
	// Seed a pending refresh with an expired setup (past viewScopeUnscopedTTL = 1m).
	f.mu.Lock()
	f.setup = &gpuPassSetup{view: ViewScope{State: ViewScopeUnlabeled}, expiresAt: clock.now().Add(-time.Second)}
	f.mu.Unlock()
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassDone {
		t.Fatalf("pass = %v, want done", outcome)
	}
	if scopeCalls != 1 {
		t.Fatalf("scopeCalls = %d, want 1 after expired setup", scopeCalls)
	}
}

func TestGPUFleet_NoWorkPassPreservesFailedPassesStreak(t *testing.T) {
	cache := fleetCluster(t, 1)
	clock := &fleetClock{t: advisoryNow}
	f := newTestFleet(t, cache, advisoryQuerier(), longFleetSettings)
	f.now = clock.now
	presenceQ := advisoryQuerier(fleetSeries("n1"))
	f.deps = func(context.Context) gpuDeps {
		return gpuDeps{
			cache: cache,
			q: &fakeGPUQuerier{
				onInstant: func(query string) (*prom.QueryResult, error) {
					return presenceQ.QueryAtPost(context.Background(), query, clock.now())
				},
				onRange: func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
					return nil, errors.New("502 bad gateway")
				},
			},
			resolve: func(context.Context, ViewScopeRequest) (ViewScope, error) {
				return ViewScope{State: ViewScopeSingleClusterAsserted}, nil
			},
		}
	}
	// First pass fails on n1 (advancing n1's LastAttemptAt) and increments failures.
	if outcome := f.runPass(context.Background()); outcome != gpuFleetPassFailed {
		t.Fatalf("first pass = %v, want failed", outcome)
	}
	f.mu.Lock()
	f.afterPassLocked(gpuFleetPassFailed)
	f.mu.Unlock()
	// 10s later, n1 is not due yet; the no-work pass must NOT reset f.failures.
	clock.add(10 * time.Second)
	outcome := f.runPass(context.Background())
	if outcome != gpuFleetPassIdle {
		t.Fatalf("no-work pass while node failed = %v, want idle", outcome)
	}
	f.mu.Lock()
	f.afterPassLocked(outcome)
	streak := f.failures
	f.mu.Unlock()
	if streak != 1 {
		t.Fatalf("failures streak = %d after no-work pass, want 1", streak)
	}
}
