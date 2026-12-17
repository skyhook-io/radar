package prometheus

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	corev1 "k8s.io/api/core/v1"
)

// GPUFleetSettings bound the background fleet advisory read: the node advisory
// read run for every Node that holds an exclusive whole GPU.
type GPUFleetSettings struct {
	// RefreshInterval is how often each Node is read again at most.
	RefreshInterval time.Duration
	// PassDeadline caps one pass. Nodes it did not reach come first next pass.
	PassDeadline time.Duration
	// IdleStop stops refreshing after this long without a request. Retained
	// results keep being served, each with its own evaluation time.
	IdleStop time.Duration
}

const (
	defaultGPUFleetRefresh      = 10 * time.Minute
	defaultGPUFleetPassDeadline = 3 * time.Minute
	defaultGPUFleetIdleStop     = 30 * time.Minute
	gpuFleetMinSetting          = time.Minute
	// gpuFleetNodeConcurrency bounds how many Nodes a pass reads at once, which
	// bounds memory: each Node read holds up to the 10 MiB response cap per
	// metric. Queries are bounded separately by the pass's shared limiter.
	gpuFleetNodeConcurrency = 2
	// gpuFleetMaxNodeTimeouts Node reads timing out in a row end a pass and
	// back off: a Prometheus that slow would only time out the rest too.
	gpuFleetMaxNodeTimeouts = 3
)

// gpuFleetPassOutcome is what a pass left for the loop to do.
type gpuFleetPassOutcome int

const (
	// gpuFleetPassDone left no due Node.
	gpuFleetPassDone gpuFleetPassOutcome = iota
	// gpuFleetPassRetry left due Nodes (its deadline, the caches still
	// syncing, a superseded backend): retry after minWait.
	gpuFleetPassRetry
	// gpuFleetPassFailed could not reach Prometheus, kept timing out or
	// read no Node: retry with exponential backoff.
	gpuFleetPassFailed
	// gpuFleetPassIdle found no Node due yet while some retained Node still
	// carries a failure: wait until a Node is due without clearing the streak.
	gpuFleetPassIdle
)

// GPUFleetSettingsFromEnv reads RADAR_GPU_ADVISORY_FLEET_REFRESH,
// RADAR_GPU_ADVISORY_FLEET_PASS_DEADLINE and RADAR_GPU_ADVISORY_FLEET_IDLE_STOP
// as Go durations. A missing, invalid or sub-minute value keeps the default.
func GPUFleetSettingsFromEnv() GPUFleetSettings {
	return GPUFleetSettings{
		RefreshInterval: gpuFleetEnvDuration("RADAR_GPU_ADVISORY_FLEET_REFRESH", defaultGPUFleetRefresh),
		PassDeadline:    gpuFleetEnvDuration("RADAR_GPU_ADVISORY_FLEET_PASS_DEADLINE", defaultGPUFleetPassDeadline),
		IdleStop:        gpuFleetEnvDuration("RADAR_GPU_ADVISORY_FLEET_IDLE_STOP", defaultGPUFleetIdleStop),
	}
}

func gpuFleetEnvDuration(name string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(name)))
	if err != nil || d < gpuFleetMinSetting {
		return def
	}
	return d
}

// GPUFleetStatus is whether the fleet read can judge any GPU.
type GPUFleetStatus string

const (
	GPUFleetAvailable GPUFleetStatus = "available"
	// GPUFleetPodCacheScoped means Radar watches Pods in some namespaces only,
	// so no GPU can be proven unshared and the read does not run.
	GPUFleetPodCacheScoped GPUFleetStatus = "pod_cache_scoped"
	// GPUFleetPrometheusUnavailable means the last pass reached no metrics
	// backend.
	GPUFleetPrometheusUnavailable GPUFleetStatus = "prometheus_unavailable"
)

// GPUFleetNodeExpired is the Status of a Node read older than
// GPUFleetSettings.MaxAge: its decisions are withheld rather than counted as
// current while refreshes are failing or stopped.
const GPUFleetNodeExpired GPUTelemetryState = "evaluation_expired"

// MaxAge is how old a Node read may be and still count: two refresh intervals
// and a pass, so one failed or cut pass never expires a read.
func (s GPUFleetSettings) MaxAge() time.Duration {
	return 2*s.RefreshInterval + s.PassDeadline
}

// GPUFleetNode is the latest advisory decision of one Node.
type GPUFleetNode struct {
	EvaluatedAt time.Time
	// Status is the node read's telemetry state; Devices is empty unless it
	// is available. Devices name Pods but never workloads.
	Status  GPUTelemetryState
	Devices []GPUAdvisoryDevice
	// LastAttemptAt is the latest read of the Node, whether or not it
	// succeeded; the Node is due again a refresh interval after it.
	LastAttemptAt time.Time
	// LastError is the state of the latest read when it failed. A failed read
	// keeps the decision it would have replaced, which still expires by
	// EvaluatedAt; a Node without one holds the failure as its Status.
	LastError GPUTelemetryState
}

// gpuFleetReadFailed reports whether a read state says nothing about the
// Node, only that it could not be read.
func gpuFleetReadFailed(s GPUTelemetryState) bool {
	return s == GPUTelemetryQueryFailed || s == GPUTelemetryPrometheusUnavailable
}

// mergeGPUFleetNode is next, unless next is a failure and prev a decision:
// then prev, with the failure recorded next to it.
func mergeGPUFleetNode(prev GPUFleetNode, had bool, next GPUFleetNode) GPUFleetNode {
	if !gpuFleetReadFailed(next.Status) {
		return next
	}
	next.LastError = next.Status
	if !had || gpuFleetReadFailed(prev.Status) {
		if next.LastAttemptAt.IsZero() {
			next.LastAttemptAt = prev.LastAttemptAt
		}
		return next
	}
	prev.LastError = next.Status
	if !next.LastAttemptAt.IsZero() {
		prev.LastAttemptAt = next.LastAttemptAt
	}
	return prev
}

// GPUFleetSnapshot is every retained Node read, read under Radar's identity
// and shared by all callers: project it per caller, never return it as is.
// Nodes and their Devices are shared and must not be modified.
type GPUFleetSnapshot struct {
	Status   GPUFleetStatus
	Settings GPUFleetSettings
	Nodes    map[string]GPUFleetNode
	// LastRefreshAt and LastRefreshDuration describe the last full refresh
	// (every Node due when it began, read once); zero until one completes.
	LastRefreshAt       time.Time
	LastRefreshDuration time.Duration
	// FailedPasses counts passes in a row that could not reach Prometheus,
	// kept timing out or read no Node; the next pass backs off while it is
	// above zero.
	FailedPasses int
}

type gpuFleetIdentity struct{ generation, epoch uint64 }

// gpuAdvisoryFleet is one metrics connection's fleet advisory read: a single
// background refresher, started by the first request and stopped after
// IdleStop without one, that reads the oldest Nodes first under one query
// limiter for the whole pass.
type gpuAdvisoryFleet struct {
	settings GPUFleetSettings
	lifetime context.Context
	cache    *k8s.ResourceCache
	identity func() gpuFleetIdentity
	deps     func(context.Context) gpuDeps
	now      func() time.Time
	// minWait is the shortest pause between passes, the retry pause while
	// the Pod cache is still syncing and the first backoff step.
	minWait time.Duration
	// nodeTimeout bounds one Node read.
	nodeTimeout time.Duration

	// wake makes a sleeping refresher start a pass now (a backend change).
	wake chan struct{}

	mu          sync.Mutex
	owner       gpuFleetIdentity
	nodes       map[string]GPUFleetNode
	unreachable bool
	running     bool
	lastRequest time.Time
	// failures counts failed passes in a row; it sets the backoff.
	failures int
	// refreshStart is when the current full refresh started, and
	// refreshPending the Nodes due then and not attempted since; the refresh
	// ends when none is left. Both are zero between refreshes.
	refreshStart   time.Time
	refreshPending map[string]bool
	// setup is cluster scope and DCGM presence, resolved once per full
	// refresh rather than per pass.
	setup               *gpuPassSetup
	lastRefreshAt       time.Time
	lastRefreshDuration time.Duration
}

func (c *Client) newGPUAdvisoryFleet() *gpuAdvisoryFleet {
	return &gpuAdvisoryFleet{
		settings:    GPUFleetSettingsFromEnv(),
		lifetime:    c.lifetime,
		cache:       c.cache,
		identity:    func() gpuFleetIdentity { return gpuFleetIdentity{c.DiscoveryGeneration(), c.BackendEpoch()} },
		deps:        func(ctx context.Context) gpuDeps { return productionGPUFleetDeps(ctx, c) },
		now:         time.Now,
		minWait:     10 * time.Second,
		nodeTimeout: gpuQueryTimeout,
		wake:        make(chan struct{}, 1),
		nodes:       map[string]GPUFleetNode{},
	}
}

// GPUFleetAdvisories returns the retained fleet advisory reads and keeps the
// background refresher running. Callers own the RADAR_GPU_ADVISORY toggle.
func (c *Client) GPUFleetAdvisories() (GPUFleetSnapshot, error) {
	if c.Closed() {
		return GPUFleetSnapshot{}, errors.New(ConnectionClosedMessage)
	}
	return c.gpuAdvisoryFleet.snapshot(), nil
}

func (f *gpuAdvisoryFleet) snapshot() GPUFleetSnapshot {
	if f.cache == nil || f.cache.Pods() == nil || !f.cache.KindCoversNamespace("pods", "") {
		return GPUFleetSnapshot{Status: GPUFleetPodCacheScoped, Settings: f.settings}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRequest = f.now()
	if f.resetIfChangedLocked() && f.running {
		select {
		case f.wake <- struct{}{}:
		default:
		}
	}
	if !f.running && f.lifetime.Err() == nil {
		f.running = true
		go f.loop()
	}
	nodes := maps.Clone(f.nodes)
	for name, n := range nodes {
		if f.lastRequest.Sub(n.EvaluatedAt) > f.settings.MaxAge() {
			nodes[name] = GPUFleetNode{EvaluatedAt: n.EvaluatedAt, Status: GPUFleetNodeExpired, LastAttemptAt: n.LastAttemptAt, LastError: n.LastError}
		}
	}
	status := GPUFleetAvailable
	if f.unreachable {
		status = GPUFleetPrometheusUnavailable
	}
	return GPUFleetSnapshot{
		Status: status, Settings: f.settings, Nodes: nodes,
		LastRefreshAt: f.lastRefreshAt, LastRefreshDuration: f.lastRefreshDuration, FailedPasses: f.failures,
	}
}

// resetIfChangedLocked drops every result read from another backend and
// reports whether it did.
func (f *gpuAdvisoryFleet) resetIfChangedLocked() bool {
	id := f.identity()
	if id == f.owner {
		return false
	}
	f.owner = id
	f.unreachable = false
	f.failures, f.lastRefreshAt, f.lastRefreshDuration = 0, time.Time{}, 0
	f.abandonRefreshLocked()
	clear(f.nodes)
	return true
}

// abandonRefreshLocked forgets the current full refresh: the next one
// resolves scope and presence again.
func (f *gpuAdvisoryFleet) abandonRefreshLocked() {
	f.refreshStart, f.refreshPending, f.setup = time.Time{}, nil, nil
}

// finishRefreshLocked records and logs the full refresh when no Node due at
// its start is left to attempt.
func (f *gpuAdvisoryFleet) finishRefreshLocked() {
	if f.refreshPending == nil || len(f.refreshPending) > 0 {
		return
	}
	f.lastRefreshAt = f.now()
	f.lastRefreshDuration = f.lastRefreshAt.Sub(f.refreshStart)
	failing := 0
	for _, n := range f.nodes {
		if n.LastError != "" {
			failing++
		}
	}
	log.Printf("[prometheus] GPU fleet advisory refresh read %d Nodes in %s, %d failing", len(f.nodes), f.lastRefreshDuration.Round(time.Second), failing)
	f.abandonRefreshLocked()
}

func (f *gpuAdvisoryFleet) loop() {
	ctx := f.lifetime
	for {
		outcome := f.runPass(ctx)
		f.mu.Lock()
		wait := f.afterPassLocked(outcome)
		// Wake at the idle deadline too, so an idle refresher stops on time
		// and the next request can start it again.
		wait = min(wait, f.lastRequest.Add(f.settings.IdleStop).Sub(f.now()))
		f.mu.Unlock()
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-f.wake:
				timer.Stop()
			case <-timer.C:
			}
		}
		f.mu.Lock()
		if ctx.Err() != nil || f.now().Sub(f.lastRequest) >= f.settings.IdleStop {
			// A refresh resumed after an idle stop would count the idle
			// time and reuse a setup resolved long before.
			f.abandonRefreshLocked()
			f.running = false
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
	}
}

// afterPassLocked is how long to wait before the next pass: until the next
// Node is due, minWait to finish due work, or a backoff doubling from minWait
// up to RefreshInterval while passes keep failing.
func (f *gpuAdvisoryFleet) afterPassLocked(outcome gpuFleetPassOutcome) time.Duration {
	refresh := f.settings.RefreshInterval
	switch outcome {
	case gpuFleetPassDone:
		f.failures = 0
		return f.untilNextDueLocked()
	case gpuFleetPassIdle:
		return f.untilNextDueLocked()
	case gpuFleetPassFailed:
		f.failures++
		wait := min(f.minWait<<min(f.failures-1, 20), refresh)
		log.Printf("[prometheus] GPU fleet advisory pass failed (%d in a row), next in %s", f.failures, wait)
		return wait
	}
	return min(f.minWait, refresh)
}

func (f *gpuAdvisoryFleet) hasFailedNodeLocked() bool {
	for _, n := range f.nodes {
		if n.LastError != "" || gpuFleetReadFailed(n.Status) {
			return true
		}
	}
	return false
}

// untilNextDueLocked is how long until the oldest retained Node is due,
// never longer than RefreshInterval so new GPU Nodes are picked up.
func (f *gpuAdvisoryFleet) untilNextDueLocked() time.Duration {
	refresh := f.settings.RefreshInterval
	wait := refresh
	now := f.now()
	for _, n := range f.nodes {
		wait = min(wait, n.LastAttemptAt.Add(refresh).Sub(now))
	}
	return max(wait, min(f.minWait, refresh))
}

// runPass reads every due Node, oldest first, until PassDeadline. Scope and
// DCGM presence are resolved once per full refresh, under the same query
// limiter as the Node reads, so a pass never runs more than
// gpuAdvisoryQueryConcurrency queries at once. A setup that cannot reach
// Prometheus, or gpuFleetMaxNodeTimeouts Node reads timing out in a row, fail
// the pass so the loop backs off, as does a pass whose every Node read failed.
func (f *gpuAdvisoryFleet) runPass(ctx context.Context) gpuFleetPassOutcome {
	f.mu.Lock()
	f.resetIfChangedLocked()
	owner, now := f.owner, f.now()
	// Without a Node informer (Radar cannot list Nodes) no GPU is a target
	// and none will become one, so the pass is done rather than retried.
	var gpuPods map[string][]*corev1.Pod
	var targets map[string]bool
	var err error
	if _, known := f.cache.InformerSynced("nodes"); known {
		gpuPods, err = indexGPUPods(f.cache)
		if err == nil {
			targets, err = gpuFleetTargets(f.cache, gpuPods)
		}
	}
	if err != nil {
		f.mu.Unlock()
		return gpuFleetPassRetry
	}
	for name := range f.nodes {
		if !targets[name] {
			delete(f.nodes, name)
		}
	}
	for name := range f.refreshPending {
		if !targets[name] {
			delete(f.refreshPending, name)
		}
	}
	f.finishRefreshLocked()
	due := gpuFleetDue(f.nodes, targets, now, f.settings.RefreshInterval)
	if len(due) == 0 {
		outcome := gpuFleetPassDone
		if f.hasFailedNodeLocked() {
			outcome = gpuFleetPassIdle
		}
		f.mu.Unlock()
		return outcome
	}
	if f.refreshPending == nil {
		f.refreshStart, f.refreshPending = now, make(map[string]bool, len(due))
		for _, name := range due {
			f.refreshPending[name] = true
		}
	}
	setup := f.setup
	if setup != nil && !setup.expiresAt.IsZero() && !now.Before(setup.expiresAt) {
		setup = nil
		f.setup = nil
	}
	f.mu.Unlock()

	// The pass's own timeouts and backoff handle a slow or gone Prometheus,
	// and each pass's connect probes the endpoint, so its queries do not also
	// ask for rediscovery.
	passCtx, cancel := context.WithTimeout(withoutFailureReport(ctx), f.settings.PassDeadline)
	defer cancel()
	deps := f.deps(passCtx)
	limit := make(chan struct{}, gpuAdvisoryQueryConcurrency)
	var status GPUTelemetryState
	if setup == nil {
		setup, status, err = readGPUFleetPassSetup(passCtx, deps, limit, now)
	} else if status, err = gpuFleetConnState(passCtx, deps); status != "" {
		setup = nil
	}
	if err != nil {
		// A setup still waiting at the pass deadline is a Prometheus too
		// slow to answer, not a cancelled pass.
		if ctx.Err() == nil && errors.Is(passCtx.Err(), context.DeadlineExceeded) && !errors.Is(err, errDiscoverySuperseded) {
			sanitizeGPUQueryError("fleet setup", err)
			f.publish(owner, due, GPUFleetNode{EvaluatedAt: now, Status: GPUTelemetryQueryFailed})
			return gpuFleetPassFailed
		}
		return gpuFleetPassRetry
	}
	f.mu.Lock()
	if f.owner == owner {
		f.unreachable = status == GPUTelemetryPrometheusUnavailable
		f.setup = setup
	}
	f.mu.Unlock()
	if setup == nil {
		// A setup that could not reach Prometheus read no Node, so the due
		// Nodes stay due; one that answered (no DCGM, scope unprovable)
		// answers for every Node.
		result := GPUFleetNode{EvaluatedAt: now, Status: status}
		if gpuFleetReadFailed(status) {
			f.publish(owner, due, result)
			return gpuFleetPassFailed
		}
		result.LastAttemptAt = now
		if !f.publish(owner, due, result) {
			return gpuFleetPassRetry
		}
		return gpuFleetPassDone
	}
	var published, timeouts atomic.Int64
	var progressed, sick atomic.Bool
	work := make(chan string)
	var wg sync.WaitGroup
	for range gpuFleetNodeConcurrency {
		wg.Go(func() {
			for name := range work {
				result, ok, timedOut := f.readNode(passCtx, deps, gpuTelemetryOptions{pass: setup, queryLimit: limit, gpuPods: gpuPods}, name)
				if !ok || !f.publish(owner, []string{name}, result) {
					cancel()
					continue
				}
				published.Add(1)
				switch {
				case timedOut:
					if timeouts.Add(1) >= gpuFleetMaxNodeTimeouts {
						sick.Store(true)
						cancel()
					}
				case !gpuFleetReadFailed(result.Status):
					timeouts.Store(0)
					progressed.Store(true)
				default:
					timeouts.Store(0)
				}
			}
		})
	}
feed:
	for _, name := range due {
		select {
		case work <- name:
		case <-passCtx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	switch {
	case sick.Load(), !progressed.Load() && published.Load() > 0:
		return gpuFleetPassFailed
	case progressed.Load():
		f.mu.Lock()
		f.failures = 0
		f.mu.Unlock()
	}
	if published.Load() == int64(len(due)) {
		return gpuFleetPassDone
	}
	return gpuFleetPassRetry
}

// readNode reads one Node; ok is false when the pass must stop (its deadline,
// a closed connection or superseded discovery), leaving the old result.
// timedOut is a read that hit nodeTimeout.
func (f *gpuAdvisoryFleet) readNode(ctx context.Context, deps gpuDeps, opts gpuTelemetryOptions, name string) (result GPUFleetNode, ok, timedOut bool) {
	now := f.now()
	nodeCtx, cancel := context.WithTimeout(ctx, f.nodeTimeout)
	defer cancel()
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: name}
	resp, err := collectNodeGPUAdvisoryWith(nodeCtx, deps, target, GPUAdvisoryNodeAccess{}, now, opts)
	if err != nil {
		if ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded) {
			return GPUFleetNode{}, false, false
		}
		sanitizeGPUQueryError("fleet advisory", err)
		return GPUFleetNode{EvaluatedAt: now, Status: GPUTelemetryQueryFailed, LastAttemptAt: now}, true, errors.Is(err, context.DeadlineExceeded)
	}
	return GPUFleetNode{EvaluatedAt: now, Status: resp.Status, Devices: resp.Devices, LastAttemptAt: now}, true, false
}

// publish stores results only while the backend they were read from is still
// the connection's; it reports false otherwise. A failed result never
// replaces a decision (see mergeGPUFleetNode).
func (f *gpuAdvisoryFleet) publish(owner gpuFleetIdentity, names []string, result GPUFleetNode) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lifetime.Err() != nil || f.owner != owner || f.identity() != owner {
		return false
	}
	for _, name := range names {
		prev, had := f.nodes[name]
		f.nodes[name] = mergeGPUFleetNode(prev, had, result)
		if !result.LastAttemptAt.IsZero() {
			delete(f.refreshPending, name)
		}
	}
	f.finishRefreshLocked()
	return true
}

func gpuFleetPassStops(ctx context.Context, err error) bool {
	return ctx.Err() != nil || portforward.IsMemberClosed(ctx, err) || errors.Is(err, errDiscoverySuperseded)
}

// gpuFleetConnState is prometheus_unavailable when the pass has no metrics
// backend to query; an error means the pass must stop.
func gpuFleetConnState(ctx context.Context, deps gpuDeps) (GPUTelemetryState, error) {
	if deps.connectErr != nil {
		if gpuFleetPassStops(ctx, deps.connectErr) {
			return "", deps.connectErr
		}
		sanitizeGPUConnectError(deps.connectErr)
		return GPUTelemetryPrometheusUnavailable, nil
	}
	if deps.q == nil || deps.resolve == nil {
		return GPUTelemetryPrometheusUnavailable, nil
	}
	return "", nil
}

// gpuFleetPresenceSpecs are the curated families the advisory reads: every
// one but framebuffer free, which its rules never use.
var gpuFleetPresenceSpecs = slices.DeleteFunc(slices.Clone(dcgmMetrics), func(s dcgmMetricSpec) bool { return s.kind == dcgmKindFBFree })

// readGPUFleetPassSetup resolves cluster scope and DCGM presence over the
// advisory window once for a full refresh. A nil setup with a status means no
// Node can be read; an error means the pass must stop.
func readGPUFleetPassSetup(ctx context.Context, deps gpuDeps, limit chan struct{}, now time.Time) (*gpuPassSetup, GPUTelemetryState, error) {
	stop := func(err error) bool { return gpuFleetPassStops(ctx, err) }
	if status, err := gpuFleetConnState(ctx, deps); status != "" || err != nil {
		return nil, status, err
	}
	select {
	case limit <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-limit }()

	step := gpuadvisory.ExpectedSampleInterval
	end := now.Truncate(step)
	opts := gpuTelemetryOptions{useRange: true, start: end.Add(-gpuadvisory.Window), end: end, step: step, now: now}
	req := gpuViewScopeRequestOf(GPUTarget{Scope: GPUTargetScopeCluster}, gpuadvisory.Window+chartImplicitLookback, end, deps.cache, gpuFleetPresenceSpecs)
	view, err := ResolveChartScope(ctx, deps.resolve, req)
	if err != nil {
		if stop(err) {
			return nil, "", err
		}
		sanitizeGPUQueryError("fleet scope", err)
		return nil, GPUTelemetryQueryFailed, nil
	}
	if view.ProbeFailed {
		return nil, GPUTelemetryQueryFailed, nil
	}
	if view.Withheld {
		return nil, GPUTelemetryScopeUnprovable, nil
	}
	present, anyDCGM, err := detectPresentDCGMMetricsOf(ctx, deps.q, view, opts, gpuFleetPresenceSpecs)
	switch {
	case err != nil:
		if stop(err) {
			return nil, "", err
		}
		sanitizeGPUQueryError("fleet presence probe", err)
		return nil, GPUTelemetryQueryFailed, nil
	case !anyDCGM:
		return nil, GPUTelemetryNoDCGMSeries, nil
	case len(present) == 0:
		return nil, GPUTelemetryNoSeriesForTarget, nil
	}
	var expiresAt time.Time
	if view.State != ViewScopeSingleClusterAsserted && view.State != ViewScopeConfigured {
		if ttl := viewScopeTTL(view); ttl > 0 {
			expiresAt = now.Add(ttl)
		}
	}
	return &gpuPassSetup{view: view, present: present, expiresAt: expiresAt}, "", nil
}

var errNodeListerUnavailable = errors.New("node lister unavailable")

// gpuFleetTargets names the Nodes holding at least one bound, non-terminal Pod
// that requests a whole GPU the Node advertises unshared: the only GPUs the
// advisory can fire for. byNode is the pass's GPU Pod index.
func gpuFleetTargets(cache *k8s.ResourceCache, byNode map[string][]*corev1.Pod) (map[string]bool, error) {
	if synced, known := cache.InformerSynced("nodes"); cache.Nodes() == nil || !known || !synced {
		return nil, errNodeListerUnavailable
	}
	targets := map[string]bool{}
	for name, pods := range byNode {
		node, err := cache.Nodes().Get(name)
		if err != nil {
			continue
		}
		for _, pod := range pods {
			for key, qty := range accelerators.EffectivePodAcceleratorRequests(pod) {
				if e := accelerators.ClassifyNodeKey(node, key); qty > 0 && e.Unit == accelerators.UnitGPU && e.Sharing == accelerators.SharingExclusive {
					targets[name] = true
				}
			}
		}
	}
	return targets, nil
}

// gpuFleetDue lists the target Nodes due for a read: never attempted first,
// then oldest attempt first, so a pass cut by its deadline never starves the
// same Nodes.
func gpuFleetDue(nodes map[string]GPUFleetNode, targets map[string]bool, now time.Time, refresh time.Duration) []string {
	var due []string
	for name := range targets {
		if n, ok := nodes[name]; !ok || now.Sub(n.LastAttemptAt) >= refresh {
			due = append(due, name)
		}
	}
	slices.SortFunc(due, func(a, b string) int {
		if c := nodes[a].LastAttemptAt.Compare(nodes[b].LastAttemptAt); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return due
}
