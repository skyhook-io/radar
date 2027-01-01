package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	kjson "sigs.k8s.io/json"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// DebugEvents enables verbose event debugging when true (set via --debug-events flag)
var DebugEvents bool

// ListPageSize, when > 0, makes high-cardinality informers (Pods, ReplicaSets)
// paginate their initial LIST instead of pulling it in one response (set via
// --list-page-size flag). It has no effect where the initial state streams. 0
// leaves the choice to Connection.initialLoad.
var ListPageSize int64

// ForceNamespaceScope pins all namespaced informer caches to one namespace.
// Cluster-scoped resources still use cluster-wide informers.
var ForceNamespaceScope bool

// TimingLogs enables [startup-timing] log lines when true (set via --dev flag).
// These are useful for profiling startup but too noisy for production.
var TimingLogs bool

// LogTiming prints a [startup-timing] log line if TimingLogs is enabled.
func LogTiming(format string, args ...any) {
	if TimingLogs {
		log.Printf("[startup-timing] "+format, args...)
	}
}

var logTiming = LogTiming

// InitialSyncComplete reports whether the current cache has finished its
// initial sync, after which an add is an object Radar had not seen before.
func InitialSyncComplete() bool {
	conn := Current()
	return conn != nil && conn.cacheState().initialSyncComplete.Load()
}

// deferredResources lists informer keys that are NOT required for the initial
// dashboard render. These sync in the background after the critical informers
// complete, so the UI can render immediately with core resources.
// Critical: pods, deployments, services, statefulsets, daemonsets, nodes, namespaces, ingresses, jobs, cronjobs.
var deferredResources = map[string]bool{
	"secrets":                  true,
	"events":                   true,
	"configmaps":               true,
	"persistentvolumeclaims":   true,
	"persistentvolumes":        true,
	"storageclasses":           true,
	"poddisruptionbudgets":     true,
	"networkpolicies":          true,
	"replicasets":              true, // topology-only (Deployment→RS→Pod); can be very large
	"horizontalpodautoscalers": true, // problems detection, not critical for first render
	"serviceaccounts":          true, // audit inheritance lookups, not first-render
	"limitranges":              true, // audit inheritance lookups, not first-render
	"resourcequotas":           true, // scheduling/admission diagnostics, not first-render
}

// minimalFirstPaintSet is the subset of critical informers the home
// dashboard needs to feel coherent. Pods are included despite being
// typically the largest kind — without pods the topology graph and
// resource counts are empty. The patience window absorbs pod-sync
// latency on healthy clusters; on slow ones, the user sees a working
// home view sooner with a "still loading" hint for the rest.
var minimalFirstPaintSet = map[string]bool{
	"pods":        true,
	"namespaces":  true,
	"nodes":       true,
	"services":    true,
	"deployments": true,
}

// firstPaintPatience is how long we wait for ALL critical informers before
// falling back to the minimal set. On most clusters the full critical set
// syncs well inside this window, so first paint is complete and there is
// no progressive fill-in. Slow clusters fall through to the minimal-set
// gate and render with whatever is ready then.
const firstPaintPatience = 8 * time.Second

// firstPaintBackstop now lives in deadlines.go as the exported package
// variable FirstPaintBackstop so operators can widen the bound from the
// command line without recompiling. The 5-minute default is preserved.

// ResourceChange is a type alias for the canonical definition in pkg/k8score.
type ResourceChange = k8score.ResourceChange

// ResourceCache provides fast, eventually-consistent access to K8s resources
// using SharedInformers. It embeds *k8score.ResourceCache for the shared
// informer logic and adds Radar-specific extensions (dynamic cache, resource
// status, pod workload lookup, timeline integration).
type ResourceCache struct {
	observers resourceObservers
	// owner is the connection that built this cache; detectors read its
	// discovery and dynamic cache so one scan never mixes two clusters.
	owner *Connection
	*k8score.ResourceCache
	lastClusterInfo     atomic.Pointer[clusterInfoObservation]
	apiDiscoveryPending atomic.Bool
	permissionResult    *PermissionCheckResult
	secretsEnabled      bool // Whether secrets informer is running (requires RBAC)
	// argoDrift tracks how long each manual-sync ArgoCD Application has been
	// continuously OutOfSync. Lives here so its lifecycle is the cache's:
	// recreated per cluster, dropped on a kubeconfig context switch.
	argoDrift *argoDriftTracker
	// cronJobScheduleObservations only counts schedule changes observed by this cache, so
	// restart and context-switch boundaries cannot manufacture run history.
	cronJobScheduleObservations *cronJobScheduleObservationTracker
	// secretWriteTimes preserves verified Secret data-owner write times that
	// the shared informer transform intentionally strips before caching.
	secretWriteTimes *secretDataManagerWriteIndex
	// workloadImageSetters preserves per-container template image field
	// managers captured before the informer transform strips managedFields.
	workloadImageSetters *workloadImageSetterIndex
	// runningCode tracks per-workload running container image digests and
	// records RunningCodeChanged timeline rows asynchronously.
	runningCode *runningCodeTracker
	// runningCodeStartedAt overrides RunningCodeStartedAt in tests that build a
	// cache without attaching a runningCodeTracker.
	runningCodeStartedAt time.Time
	// generation scopes external memos to this construction, including same-client rebuilds.
	generation uint64
	// initialLoad is how this cache's informers fetched the cluster.
	initialLoad initialLoad
}

// InitialLoad describes how the cache fetched its first copy of the cluster.
func (c *ResourceCache) InitialLoad() string {
	return c.initialLoad.String()
}

// Stop halts the cache's background trackers and underlying informers.
func (c *ResourceCache) Stop() {
	if c == nil {
		return
	}
	if c.runningCode != nil {
		c.runningCode.stop()
	}
	if c.ResourceCache != nil {
		c.ResourceCache.Stop()
	}
}

// Generation identifies the construction this cache came from. Every
// context switch and namespace rescope replaces the cache through
// ResetResourceCache, so the replacement always has a different value. Use
// it to scope anything derived from the cache's contents, so a result built
// from the previous cluster is never served to a request holding the new
// cache.
func (c *ResourceCache) Generation() uint64 {
	return c.generation
}

// RunningCodeStartedAt returns when this cache's running-code tracker began
// tracking Pods, or zero when no tracker is attached.
func (c *ResourceCache) RunningCodeStartedAt() time.Time {
	if c == nil {
		return time.Time{}
	}
	if c.runningCode != nil {
		return c.runningCode.startedAt
	}
	return c.runningCodeStartedAt
}

// SetRunningCodeStartedAtForTest sets the tracker start boundary on a test
// cache that has no live runningCodeTracker attached.
func (c *ResourceCache) SetRunningCodeStartedAtForTest(at time.Time) {
	if c == nil {
		return
	}
	c.runningCodeStartedAt = at
}

type secretDataManagerWrite struct {
	uid string
	at  time.Time
	// managers are the field managers whose entries carry at, the latest
	// timestamp among managers that own Secret data (more than one on a tie),
	// sorted. A manager's timestamp moves on a write to any field it owns,
	// so at is the time of that manager's last write, not necessarily of a
	// data change.
	managers []string
}

type secretDataManagerWriteVersion struct {
	namespace       string
	name            string
	uid             string
	resourceVersion string
}

type pendingSecretDataManagerWrite struct {
	write *secretDataManagerWrite
	helm  bool
}

type secretDataManagerWriteIndex struct {
	mu           sync.Mutex
	committed    map[string]secretDataManagerWrite
	pending      map[secretDataManagerWriteVersion]pendingSecretDataManagerWrite
	pendingLimit int
}

const maxPendingSecretDataManagerWrites = 10_000

func newSecretDataManagerWriteIndex() *secretDataManagerWriteIndex {
	return &secretDataManagerWriteIndex{
		committed:    make(map[string]secretDataManagerWrite),
		pending:      make(map[secretDataManagerWriteVersion]pendingSecretDataManagerWrite),
		pendingLimit: maxPendingSecretDataManagerWrites,
	}
}

func secretWriteKey(namespace, name string) string {
	return namespace + "\x00" + name
}

func secretChangeWritesData(change k8score.ResourceChange) bool {
	if change.Diff == nil {
		return false
	}
	for _, field := range change.Diff.Fields {
		if isSecretDataWritePath(field.Path) {
			return true
		}
	}
	return false
}

func isSecretDataWritePath(path string) bool {
	switch path {
	case "data (added keys)", "data (removed keys)", "data (modified keys)",
		"stringData (added keys)", "stringData (removed keys)", "stringData (modified keys)":
		return true
	default:
		return false
	}
}

func (index *secretDataManagerWriteIndex) capture(obj any) {
	secret, ok := obj.(*corev1.Secret)
	if !ok || secret == nil || index == nil {
		return
	}
	var latest time.Time
	var latestManagers []string
	for _, entry := range secret.ManagedFields {
		if entry.Time == nil || entry.FieldsV1 == nil ||
			(entry.Operation != metav1.ManagedFieldsOperationApply && entry.Operation != metav1.ManagedFieldsOperationUpdate) {
			continue
		}
		raw := entry.FieldsV1.Raw
		if !bytes.Contains(raw, []byte(`"f:data"`)) && !bytes.Contains(raw, []byte(`"f:stringData"`)) {
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		if _, ownsData := fields["f:data"]; !ownsData {
			if _, ownsStringData := fields["f:stringData"]; !ownsStringData {
				continue
			}
		}
		switch {
		case entry.Time.Time.After(latest):
			latest = entry.Time.Time
			latestManagers = []string{entry.Manager}
		case entry.Time.Time.Equal(latest) && !slices.Contains(latestManagers, entry.Manager):
			latestManagers = append(latestManagers, entry.Manager)
		}
	}
	slices.Sort(latestManagers)
	version := secretDataManagerWriteVersion{
		namespace:       secret.Namespace,
		name:            secret.Name,
		uid:             string(secret.UID),
		resourceVersion: secret.ResourceVersion,
	}
	pending := pendingSecretDataManagerWrite{
		helm: secret.Type == corev1.SecretType("helm.sh/release.v1"),
	}
	if !latest.IsZero() {
		pending.write = &secretDataManagerWrite{uid: string(secret.UID), at: latest, managers: latestManagers}
	}
	index.mu.Lock()
	// Watch-list informers transform each object present at startup twice,
	// and the second pass sees the managedFields the first one stripped (the
	// same reason DropManagedFields checks for Helm digests). One object
	// version always carries the same managedFields, so an empty set on a
	// version already captured is that second pass, not new evidence: keep
	// the first capture.
	if _, captured := index.pending[version]; captured && len(secret.ManagedFields) == 0 {
		index.mu.Unlock()
		return
	}
	if _, exists := index.pending[version]; !exists && len(index.pending) >= index.pendingLimit {
		// Transform observations are advisory. Under callback starvation,
		// discard unmatched candidates rather than grow without bound; a
		// missing fallback fails closed and a later object version can restage.
		clear(index.pending)
	}
	index.pending[version] = pending
	index.mu.Unlock()
}

func (index *secretDataManagerWriteIndex) reconcile(change k8score.ResourceChange, obj any) {
	if index == nil || change.Kind != "Secret" {
		return
	}
	key := secretWriteKey(change.Namespace, change.Name)
	index.mu.Lock()
	defer index.mu.Unlock()

	if change.Operation == k8score.OpDelete {
		if write, ok := index.committed[key]; ok && write.uid == change.UID {
			delete(index.committed, key)
		}
		for version := range index.pending {
			if version.namespace == change.Namespace && version.name == change.Name && version.uid == change.UID {
				delete(index.pending, version)
			}
		}
		return
	}

	meta, ok := obj.(metav1.Object)
	if !ok || meta == nil {
		return
	}
	version := secretDataManagerWriteVersion{
		namespace:       change.Namespace,
		name:            change.Name,
		uid:             change.UID,
		resourceVersion: meta.GetResourceVersion(),
	}
	pending, ok := index.pending[version]
	if !ok {
		return
	}
	delete(index.pending, version)

	if pending.helm {
		if write, ok := index.committed[key]; !ok || write.uid == change.UID {
			delete(index.committed, key)
		}
		return
	}
	if change.Operation == k8score.OpUpdate && !secretChangeWritesData(change) {
		return
	}
	if write, ok := index.committed[key]; ok && write.uid != change.UID && change.Operation != k8score.OpAdd {
		return
	}
	if pending.write == nil {
		delete(index.committed, key)
		return
	}
	index.committed[key] = *pending.write
}

func (index *secretDataManagerWriteIndex) load(namespace, name string) (secretDataManagerWrite, bool) {
	if index == nil {
		return secretDataManagerWrite{}, false
	}
	index.mu.Lock()
	defer index.mu.Unlock()
	write, ok := index.committed[secretWriteKey(namespace, name)]
	return write, ok
}

type cacheLifecycle struct {
	mu     sync.RWMutex
	once   sync.Once
	closed bool
}

// whileOpen runs an informer callback only while its cache is open, so a
// callback that fires after a switch closed the cache records nothing. A
// callback already running when the cache closes finishes; close doesn't wait
// for it, so slow timeline storage can't hold up a switch. Observers can call
// back into the cache, so fn runs outside mu.
func (s *cacheLifecycle) whileOpen(fn func()) {
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if !closed {
		fn()
	}
}

func (s *cacheLifecycle) computeDiff(kind string, oldObj, newObj any) *DiffInfo {
	var diff *DiffInfo
	s.whileOpen(func() { diff = ComputeDiff(kind, oldObj, newObj) })
	return diff
}

func (s *cacheLifecycle) closeCallbacks() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

type connectionCache struct {
	// Hot-path reads of the promoted handle are lock-free. The lock keeps
	// promotion, retirement of the syncing handle and completion one step.
	cacheLifecycle
	promoted            atomic.Pointer[ResourceCache]
	syncing             *ResourceCache
	initialSyncComplete atomic.Bool

	// Late events can arrive after the subject has left the live informer.
	tombstones *timeline.TombstoneCache
	recreates  recreateStash
}

// connection is the connection that built c, or the installed one for a cache
// built without one.
func (c *ResourceCache) connection() *Connection {
	if c != nil && c.owner != nil {
		return c.owner
	}
	return Current()
}

// connectionFor is the connection that built c, else ctx's, so a read on one
// cluster's cache never takes its dynamic cache or discovery from another.
func (c *ResourceCache) connectionFor(ctx context.Context) *Connection {
	if c != nil && c.owner != nil {
		return c.owner
	}
	return BoundOrCurrent(ctx)
}

func newConnectionCache() *connectionCache {
	return &connectionCache{tombstones: timeline.NewTombstoneCache(15*time.Minute, 4000)}
}

func (c *Connection) cacheState() *connectionCache {
	if state := c.cache.Load(); state != nil {
		return state
	}
	c.cache.CompareAndSwap(nil, newConnectionCache())
	return c.cache.Load()
}

// InitResourceCache initializes the resource cache with timeline-wired callbacks.
func InitResourceCache(ctx context.Context) error {
	return Current().initResourceCache(ctx)
}

func (conn *Connection) initResourceCache(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if conn == nil {
		return fmt.Errorf("cannot create resource cache: k8s client not initialized")
	}
	state := conn.cacheState()
	var initErr error
	state.once.Do(func() {
		client, informerClient := conn.Client(), conn.InformerClient()
		if client == nil {
			initErr = fmt.Errorf("cannot create resource cache: k8s client not initialized")
			return
		}

		// Probe per-resource list access before creating informers. The
		// returned scope map is authoritative for both enablement and
		// per-kind namespace scoping (some kinds may be cluster-wide while
		// others are namespace-scoped to the same fallback namespace).
		rbacStart := time.Now()
		probe, probeErr := probeCachePermissions(ctx, conn.freshResourcePermissions)
		logTiming("    Resource access probes: %v", time.Since(rbacStart))

		if probeErr != nil {
			initErr = probeErr
			return
		}

		if ctx.Err() != nil {
			initErr = ctx.Err()
			return
		}
		// Only the result the informers are built from becomes the
		// connection's cached result; a retry the probe budget cut short is never
		// published.
		probe.publish()
		permResult := probe.result

		// scopes drives which informers are created and at what scope.
		// k8score routes each kind through the matching factory (cluster-wide
		// or namespace-scoped) based on these per-kind decisions.
		scopes := permResult.Scopes
		if scopes == nil {
			scopes = map[string]k8score.ResourceScope{}
		}

		secretWriteTimes := newSecretDataManagerWriteIndex()
		workloadImageSetters := newWorkloadImageSetterIndex()
		cronJobScheduleObservations := newCronJobScheduleObservationTracker()

		load := conn.initialLoad(ctx)
		log.Printf("First load of the cluster uses %s", load)

		cfg := k8score.CacheConfig{
			Client:                  load.typedClient(informerClient),
			ResourceScopes:          scopes,
			ResourceScopeNamespaces: permResult.ScopeNamespaces,
			DeferredTypes:           deferredResources,
			DebugEvents:             DebugEvents,
			TimingLogger:            logTiming,
			PatienceWindow:          firstPaintPatience,
			MinimalSet:              minimalFirstPaintSet,
			SyncTimeout:             FirstPaintBackstop,
			DeferredSyncTimeout:     3 * time.Minute,
			ListPageSize:            load.pageSize,

			OnTransform: func(obj any) {
				secretWriteTimes.capture(obj)
				workloadImageSetters.capture(obj)
			},
			IsNoisyResource: isNoisyResource,
		}

		wrapped := &ResourceCache{
			owner:                       conn,
			permissionResult:            clonePermissionCheckResult(permResult),
			secretsEnabled:              scopes["secrets"].Enabled,
			argoDrift:                   newArgoDriftTracker(),
			cronJobScheduleObservations: cronJobScheduleObservations,
			secretWriteTimes:            secretWriteTimes,
			workloadImageSetters:        workloadImageSetters,
			generation:                  clusterBuildSequence.Add(1),
			initialLoad:                 load,
		}
		runningCode := newRunningCodeTracker(wrapped, state, conn.captureTimeline(), TimelineClusterContext(conn.ContextName()))
		wrapped.runningCode = runningCode
		conn.configureTypedCallbacks(&cfg, observedChangeHandler(client, secretWriteTimes.observeChange, workloadImageSetters.observeChange, cronJobScheduleObservations.observeChange, runningCode.observeChange, wrapped.notifyObservedChanges))
		// OnInformersStarted runs synchronously inside NewResourceCache, so
		// wrapped.ResourceCache is visible-before-publication under the lifecycle lock.
		var stopOnCancel func() bool
		cfg.OnInformersStarted = func(syncing *k8score.ResourceCache) {
			stopOnCancel = context.AfterFunc(ctx, syncing.Stop)
			wrapped.ResourceCache = syncing
			runningCode.setCoreCache(syncing)
			if !state.publishSyncing(wrapped) {
				runningCode.stop()
				syncing.Stop()
			}
		}
		cfg.DebugSyncDelays = parseDebugSyncDelays(os.Getenv("RADAR_DEBUG_SYNC_DELAY"))

		core, err := k8score.NewResourceCache(cfg)
		if stopOnCancel != nil {
			stopOnCancel()
		}
		if ctx.Err() != nil {
			if core != nil {
				core.Stop()
			}
			err = ctx.Err()
		}
		if err != nil {
			runningCode.stop()
			state.clearSyncing()
			initErr = err
			return
		}

		// Only the no-enabled-resources path (OnInformersStarted never ran)
		// reaches here with a nil embedded pointer; when the callback did run
		// it already set the same core, and rewriting it would race with
		// handlers reading the published wrapper.
		if wrapped.ResourceCache == nil {
			wrapped.ResourceCache = core
			runningCode.setCoreCache(core)
		}

		if !state.promote(wrapped, core.IsSyncComplete()) {
			initErr = fmt.Errorf("cluster changed during cache initialization")
			return
		}
		runningCode.maybeDrainPendingOnSync()
	})
	return initErr
}

func (conn *Connection) configureTypedCallbacks(cfg *k8score.CacheConfig, observe func(ResourceChange, any, any)) {
	state := conn.cacheState()
	cluster := TimelineClusterContext(conn.ContextName())
	binding := conn.captureTimeline()
	if binding == nil {
		return
	}
	cfg.ComputeDiff = state.computeDiff
	cfg.IsNoisyUpdate = isNoisyConfigMapUpdate
	cfg.SyncProgress = func(synced, total int, minimalReady bool) {
		state.whileOpen(func() { emitSyncProgress(synced, total, minimalReady) })
	}
	cfg.OnReceived = func(kind string) {
		state.whileOpen(func() { binding.IncrementReceived(kind) })
	}
	cfg.OnObservedChange = func(change ResourceChange, obj, oldObj any) {
		state.whileOpen(func() { observe(change, obj, oldObj) })
	}
	cfg.OnChange = func(change ResourceChange, obj, oldObj any) {
		state.whileOpen(func() {
			if DebugEvents && change.Operation == "add" &&
				(change.Kind == "Pod" || change.Kind == "Deployment" || change.Kind == "Service") {
				log.Printf("[DEBUG] enqueueChange: %s add %s/%s", change.Kind, change.Namespace, change.Name)
			}
			state.recordToTimelineStore(binding, cluster, change.Kind, change.Namespace, change.Name, change.UID, change.Operation, oldObj, obj, change.Diff, true)
		})
	}
	cfg.OnEventChange = func(obj any, op string) {
		// Deleting the Kubernetes Event does not erase the occurrence from history.
		if op != "delete" {
			state.whileOpen(func() { state.recordK8sEventToTimeline(binding, cluster, obj) })
		}
	}
	cfg.OnDrop = func(kind, ns, name, reason, op string) {
		state.whileOpen(func() {
			binding.RecordDrop(kind, ns, name, reason, op, cluster)
			if DebugEvents {
				log.Printf("[DEBUG] Change dropped: %s/%s/%s reason=%s op=%s", kind, ns, name, reason, op)
			}
		})
	}
}

func (s *connectionCache) publishSyncing(cache *ResourceCache) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.syncing = cache
	return true
}

func (s *connectionCache) clearSyncing() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncing = nil
}

func (s *connectionCache) promote(cache *ResourceCache, complete bool) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cache.Stop()
		return false
	}
	s.promoted.Store(cache)
	s.syncing = nil
	s.initialSyncComplete.Store(complete)
	s.mu.Unlock()
	return true
}

func (c *Connection) cacheIsCurrent() bool {
	if c == nil {
		return false
	}
	state := c.cacheState()
	state.mu.RLock()
	defer state.mu.RUnlock()
	return !state.closed && c == Current()
}

// parseDebugSyncDelays parses RADAR_DEBUG_SYNC_DELAY — a development seam for
// exercising the progressive-readiness window on fast clusters. Accepts a
// bare duration ("60s", applied to pods) or per-kind pairs
// ("pods=60s,deployments=10s"). Returns nil for empty/invalid input.
func parseDebugSyncDelays(raw string) map[string]time.Duration {
	if raw == "" {
		return nil
	}
	delays := map[string]time.Duration{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, found := strings.Cut(part, "=")
		if !found {
			key, val = "pods", part
		}
		d, err := time.ParseDuration(strings.TrimSpace(val))
		if err != nil || d <= 0 {
			log.Printf("[cache] ignoring invalid RADAR_DEBUG_SYNC_DELAY entry %q: %v", part, err)
			continue
		}
		delays[strings.TrimSpace(key)] = d
	}
	if len(delays) == 0 {
		return nil
	}
	log.Printf("[cache] DEBUG: artificial informer sync delays active: %v", delays)
	return delays
}

// GetResourceCache returns the installed connection's promoted cache.
func GetResourceCache() *ResourceCache {
	return Current().ResourceCache()
}

// ResourceCache returns the connection's promoted typed cache, or nil.
func (c *Connection) ResourceCache() *ResourceCache {
	if c == nil {
		return nil
	}
	return c.cacheState().promoted.Load()
}

// CustomResourcesPending reports the typed-only window after the API discovery wait expires.
func (c *ResourceCache) CustomResourcesPending() bool {
	return c.customResourcesPending(GetDynamicResourceCache())
}

// CustomResourcesPendingWith reports the typed-only window using the caller's
// captured dynamic cache rather than the installed connection's.
func (c *ResourceCache) CustomResourcesPendingWith(dynamicCache *DynamicResourceCache) bool {
	return c.customResourcesPending(dynamicCache)
}

func (c *ResourceCache) customResourcesPending(dynamicCache *DynamicResourceCache) bool {
	return c != nil && c.apiDiscoveryPending.Load() && dynamicCache == nil
}

// KindReadiness re-exports the k8score readiness vocabulary for handler use.
type KindReadiness = k8score.KindReadiness

const (
	KindUnavailable = k8score.KindUnavailable
	KindPending     = k8score.KindPending
	KindReady       = k8score.KindReady
	KindFailed      = k8score.KindFailed
)

// GetSyncingResourceCache returns the mid-sync cache handle published by
// OnInformersStarted, or nil when no construction is in flight. Reads through
// it MUST gate on KindReadinessFor — its listers are incomplete by definition.
func GetSyncingResourceCache() *ResourceCache {
	_, syncing := SnapshotCaches()
	return syncing
}

// SnapshotCaches returns the promoted singleton and the mid-sync handle as
// one consistent read under the lifecycle lock. Progressive-startup callers
// run concurrently with promotion and reset, so loading the two pointers
// separately could observe promotion half-applied (both set, or neither).
func SnapshotCaches() (promoted, syncing *ResourceCache) {
	return Current().SnapshotCaches()
}

// SnapshotCaches returns this connection's promoted cache and mid-sync handle
// as one consistent read under its lifecycle lock.
func (conn *Connection) SnapshotCaches() (promoted, syncing *ResourceCache) {
	if conn == nil {
		return nil, nil
	}
	state := conn.cacheState()
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.promoted.Load(), state.syncing
}

// ReadableCacheForKind picks the cache a typed-kind read should serve from:
// the promoted singleton when it exists (post-Phase-1 — readiness still
// gates promoted/deferred kinds that are syncing in background), otherwise
// the mid-sync handle. A nil cache means no construction has produced a
// handle yet (probing, or disconnected) — callers respond "not ready".
// key is an informer key (lowercase plural, e.g. "pods").
func ReadableCacheForKind(key string) (*ResourceCache, KindReadiness) {
	return Current().ReadableCacheForKind(key)
}

// ReadableCacheForKind is ReadableCacheForKind on this connection's caches.
func (conn *Connection) ReadableCacheForKind(key string) (*ResourceCache, KindReadiness) {
	promoted, syncing := conn.SnapshotCaches()
	if promoted != nil {
		return promoted, promoted.KindReadinessFor(key)
	}
	if syncing != nil {
		return syncing, syncing.KindReadinessFor(key)
	}
	return nil, KindUnavailable
}

// ResetResourceCache closes the installed connection's cache. A construction
// still inside NewResourceCache stops its own core when publication is refused.
func ResetResourceCache() {
	Current().closeResourceCache()
}

func (conn *Connection) closeResourceCache() {
	if conn == nil {
		return
	}
	s := conn.cacheState()
	s.closeCallbacks()
	s.mu.Lock()
	syncing := s.syncing
	s.syncing = nil
	// Detach before stopping so a new reader won't pick up a retiring cache.
	promoted := s.promoted.Swap(nil)
	s.initialSyncComplete.Store(false)
	s.recreates.clear()
	s.tombstones.Clear()
	s.mu.Unlock()
	if syncing != nil {
		syncing.Stop()
	}
	if promoted != nil {
		promoted.Stop()
	}
}

// recordK8sEventToTimeline records a K8s Event to the timeline store.
// clusterContext is the wiring-time capture (see InitResourceCache), not the
// live active context — a late callback must stamp the cluster it came from.
func (state *connectionCache) recordK8sEventToTimeline(binding *timeline.StoreBinding, clusterContext string, obj any) {
	event, ok := obj.(*corev1.Event)
	if !ok {
		return
	}

	store := binding.Store()
	if store == nil {
		binding.RecordDrop("K8sEvent:"+event.InvolvedObject.Kind, event.InvolvedObject.Namespace, event.InvolvedObject.Name, timeline.DropReasonStoreDown, "add", clusterContext)
		return
	}

	if DebugEvents {
		binding.IncrementReceived("K8sEvent:" + event.InvolvedObject.Kind)
	}

	owner, labels, createdAt, ownerEvidence := state.enrichInvolvedObject(event)

	timelineEvent := timeline.NewK8sEventTimelineEvent(event, owner)
	timelineEvent.OwnerEvidence = ownerEvidence
	timelineEvent.Labels = labels
	timelineEvent.CreatedAt = createdAt
	timelineEvent.ClusterContext = clusterContext

	ctx := context.Background()
	if err := store.Append(ctx, timelineEvent); err != nil {
		if !binding.Retired() {
			log.Printf("Warning: failed to record K8s event to timeline store: %v", err)
		}
		binding.RecordDrop("K8sEvent:"+event.InvolvedObject.Kind, event.InvolvedObject.Namespace, event.InvolvedObject.Name, timeline.DropReasonStoreFailed, "add", clusterContext)
	} else if DebugEvents {
		binding.IncrementRecorded("K8sEvent:" + event.InvolvedObject.Kind)
	}
}

// enrichInvolvedObject resolves the K8s Event's involved object to its
// controller owner, grouping labels, and creation time. The live informer cache
// is consulted first (freshest); the tombstone second, which is what carries the
// answer for delete-time and late events (e.g. "Killing") whose involved object
// has already left the cache. The evidence says which happened: the subject
// was found, missed, or can't be identified at all because the event carries
// no UID for it.
func (state *connectionCache) enrichInvolvedObject(event *corev1.Event) (owner *timeline.OwnerInfo, labels map[string]string, createdAt *time.Time, evidence timeline.OwnerEvidence) {
	subject := timeline.K8sEventSubject(event)
	if subject.UID == "" {
		return nil, nil, nil, timeline.OwnerUnidentified
	}
	if o, l, c, ok := liveInvolvedObject(state.promoted.Load(), subject); ok {
		return o, l, c, timeline.OwnerEnriched
	}
	if entry, ok := state.tombstones.Get(subject.UID, event.InvolvedObject.APIVersion, subject.Kind, subject.Namespace, subject.Name); ok {
		return entry.Owner, entry.Labels, entry.CreatedAt, timeline.OwnerEnriched
	}
	return nil, nil, nil, timeline.OwnerMissed
}

// liveInvolvedObject reads the involved object straight from the typed informer
// cache when it is still present. ok=false means the object is not (or no longer)
// cached, so the caller should fall back to the tombstone.
//
// The typed lister is keyed by namespace/name alone, so the event must prove it
// names that exact object: the built-in group and the object's UID. Otherwise a
// same-named object of another group, or a replacement incarnation, would lend
// its owner to an event about something else.
func liveInvolvedObject(cache *ResourceCache, subject resourceid.Reference) (owner *timeline.OwnerInfo, labels map[string]string, createdAt *time.Time, ok bool) {
	if cache == nil || subject.UID == "" || !subject.HasGroup() {
		return nil, nil, nil, false
	}
	if group, builtin := resourceid.BuiltinGroup(subject.Kind); !builtin || subject.Group != group {
		return nil, nil, nil, false
	}
	uid, namespace, name := subject.UID, subject.Namespace, subject.Name
	uidMatches := func(obj metav1.Object) bool {
		return string(obj.GetUID()) == uid
	}
	switch subject.Kind {
	case "Pod":
		if cache.Pods() == nil {
			return nil, nil, nil, false
		}
		pod, err := cache.Pods().Pods(namespace).Get(name)
		if err != nil || pod == nil || !uidMatches(pod) {
			return nil, nil, nil, false
		}
		return liveEntry(pod)
	case "ReplicaSet":
		if cache.ReplicaSets() == nil {
			return nil, nil, nil, false
		}
		rs, err := cache.ReplicaSets().ReplicaSets(namespace).Get(name)
		if err != nil || rs == nil || !uidMatches(rs) {
			return nil, nil, nil, false
		}
		return liveEntry(rs)
	}
	return nil, nil, nil, false
}

// liveEntry extracts a live object's enrichment exactly as its tombstone would,
// so an event's owner doesn't depend on whether the subject is still cached.
func liveEntry(obj metav1.Object) (*timeline.OwnerInfo, map[string]string, *time.Time, bool) {
	entry, _ := timeline.ExtractTombstoneEntry(obj)
	return entry.Owner, entry.Labels, entry.CreatedAt, true
}

// emitSyncProgress is the SyncProgress callback wired into the resource
// cache. It keeps the connection's progressMessage in step with the live
// informer-sync count so the connecting screen ticks up instead of
// sitting on a static message during a 30–60s sync. Once the cache
// returns and connection state flips to "connected", further progress
// lives in the home dashboard's deferred-loading indicator.
func emitSyncProgress(synced, total int, minimalReady bool) {
	if total == 0 {
		return
	}
	// Only update while we're still in the connecting phase. Once
	// connected, the connecting screen is gone and the message is moot.
	if GetConnectionStatus().State != StateConnecting {
		return
	}
	var msg string
	switch {
	case synced == total:
		msg = "Finalizing…"
	case minimalReady:
		msg = fmt.Sprintf("Loading cluster data… %d of %d ready (showing partial)", synced, total)
	default:
		msg = fmt.Sprintf("Loading cluster data… %d of %d ready", synced, total)
	}
	UpdateConnectionProgress(msg)
}

func isNoisyConfigMapUpdate(oldObj, newObj any) bool {
	oldCM, oldOK := oldObj.(*corev1.ConfigMap)
	newCM, newOK := newObj.(*corev1.ConfigMap)
	if !oldOK || !newOK || oldCM == nil || newCM == nil {
		return false
	}
	// GKE periodically writes timestamps into this ConfigMap's data.
	if newCM.Namespace == metav1.NamespaceSystem && newCM.Name == "gke-common-webhook-heartbeat" {
		return true
	}
	return isConfigMapLeaderRenewal(oldCM, newCM)
}

// A nil ConfigMap diff also covers changes to labels and ownership. Skip the
// topology refresh only if the same leader advanced its renewal timestamp.
func isConfigMapLeaderRenewal(oldCM, newCM *corev1.ConfigMap) bool {
	const key = resourcelock.LeaderElectionRecordAnnotationKey
	oldRaw, newRaw := oldCM.Annotations[key], newCM.Annotations[key]
	if oldRaw == "" || newRaw == "" || oldRaw == newRaw {
		return false
	}
	var before, after resourcelock.LeaderElectionRecord
	if problems, err := kjson.UnmarshalStrict([]byte(oldRaw), &before); err != nil || len(problems) != 0 {
		return false
	}
	if problems, err := kjson.UnmarshalStrict([]byte(newRaw), &after); err != nil || len(problems) != 0 {
		return false
	}
	if before.HolderIdentity == "" || before.LeaseDurationSeconds <= 0 || before.RenewTime.IsZero() || !after.RenewTime.After(before.RenewTime.Time) {
		return false
	}
	before.RenewTime = after.RenewTime
	if before != after {
		return false
	}

	expected := *oldCM
	expected.ResourceVersion = newCM.ResourceVersion
	expected.Annotations = maps.Clone(oldCM.Annotations)
	expected.Annotations[key] = newRaw
	return reflect.DeepEqual(&expected, newCM)
}

// isNoisyResource returns true if this resource generates constant updates that aren't interesting
func isNoisyResource(kind, name, op string) bool {
	if op != "update" {
		return false
	}

	switch kind {
	case "Lease", "Endpoints", "EndpointSlice", "Event":
		return true
	case "VerticalPodAutoscalerCheckpoint":
		// VPA writes per-container resource recommendations here on every
		// reconcile (~1m). The whole point of the resource is to be a live
		// ticker — per-update is never user-meaningful.
		return true
	}

	if kind == "ConfigMap" {
		noisyPatterns := []string{
			"cluster-kubestore", "cluster-autoscaler-status",
			"datadog-token", "datadog-operator-lock", "datadog-leader-election",
			"kube-root-ca.certs",
		}
		for _, pattern := range noisyPatterns {
			if strings.Contains(name, pattern) {
				return true
			}
		}
	}

	if kind == "Secret" {
		if strings.Contains(name, "leader-election") {
			return true
		}
	}

	return false
}

// getGeneration returns the metadata.generation of an informer object, or 0
// if the object is nil or doesn't expose metav1.Object. Both typed K8s
// resources and *unstructured.Unstructured satisfy metav1.Object.
func getGeneration(obj any) int64 {
	if obj == nil {
		return 0
	}
	m, ok := obj.(metav1.Object)
	if !ok {
		return 0
	}
	return m.GetGeneration()
}

// deletionAccountsForGenerationBump reports whether an update is the start of
// deletion and that explains its whole generation bump. The API server
// increments generation once when it first sets deletionTimestamp: on graceful
// deletion (Pods, from Kubernetes 1.33) and on deletion held by finalizers.
// A larger jump means the informer folded a spec edit into the same update
// (a relist after a watch gap), so that still counts as a spec change.
func deletionAccountsForGenerationBump(oldObj, newObj any) bool {
	oldMeta, oldOK := oldObj.(metav1.Object)
	newMeta, newOK := newObj.(metav1.Object)
	if !oldOK || !newOK {
		return false
	}
	return oldMeta.GetDeletionTimestamp() == nil && newMeta.GetDeletionTimestamp() != nil &&
		newMeta.GetGeneration()-oldMeta.GetGeneration() == 1
}

func generationBumpSignalsSpecChange(kind string, oldObj, newObj any) bool {
	if oldU, newU, ok := unstructuredPair(oldObj, newObj); ok && !desiredStateStripped(newU) {
		oldDesired, newDesired := genericDesiredState(oldU), genericDesiredState(newU)
		if registration, audited := diffFunctions[kind]; audited && resourceid.GroupFromAPIVersion(newU.GetAPIVersion()) == registration.group {
			for _, root := range registration.requestRoots {
				delete(oldDesired, root)
				delete(newDesired, root)
			}
		}
		return !reflect.DeepEqual(oldDesired, newDesired)
	}
	// The delete event that follows records the removal.
	if deletionAccountsForGenerationBump(oldObj, newObj) {
		return false
	}
	if kind != "Deployment" {
		return true
	}
	oldDeployment, oldOK := oldObj.(*appsv1.Deployment)
	newDeployment, newOK := newObj.(*appsv1.Deployment)
	if !oldOK || !newOK {
		return true
	}

	// The Deployment API increments generation for top-level annotation
	// changes because those annotations are copied to ReplicaSets.
	return !apiequality.Semantic.DeepEqual(oldDeployment.Spec, newDeployment.Spec)
}

// isSyncAdd reports whether an add is an object that already existed rather
// than one just created: everything listed before the initial sync completes,
// and adds for objects older than 30s (a relist after a watch gap).
func (state *connectionCache) isSyncAdd(obj any) bool {
	if !state.initialSyncComplete.Load() {
		return true
	}
	if meta, ok := obj.(metav1.Object); ok {
		return time.Since(meta.GetCreationTimestamp().Time) > 30*time.Second
	}
	return false
}

// timelineUpdateDiff returns the diff an update is recorded with, and false when
// the update carries nothing the timeline records (a heartbeat, a
// managedFields-only write, a reconcile counter). The no-store path asks the same
// question, so an outage counts only the changes it actually lost.
func toTimelineDiff(d *DiffInfo) *timeline.DiffInfo {
	if d == nil {
		return nil
	}
	out := &timeline.DiffInfo{Fields: make([]timeline.FieldChange, len(d.Fields)), Summary: d.Summary}
	for i, f := range d.Fields {
		out.Fields[i] = timeline.FieldChange{Path: f.Path, OldValue: f.OldValue, NewValue: f.NewValue}
	}
	return out
}

func timelineUpdateDiff(kind string, oldObj, newObj any, precomputedDiff *DiffInfo, diffPrecomputed bool) (*timeline.DiffInfo, bool) {
	var diff *timeline.DiffInfo
	// Reuse the cache layer's already-computed diff on the hot path; only
	// recompute for callers (tests / non-cache) that didn't precompute it.
	localDiff := precomputedDiff
	if !diffPrecomputed {
		localDiff = ComputeDiff(kind, oldObj, newObj)
	}
	if localDiff != nil {
		diff = toTimelineDiff(localDiff)
	} else if KindHasDiffer(kind) || isUnstructuredUpdate(oldObj, newObj) {
		// Diff handling found nothing observable — usually a heartbeat,
		// managedFields-only update, or reconcile counter.
		// Before dropping, use metadata.generation to catch spec fields our
		// audited differ does not yet track.
		if oldGen, newGen := getGeneration(oldObj), getGeneration(newObj); oldGen != newGen && oldGen > 0 && newGen > 0 && generationBumpSignalsSpecChange(kind, oldObj, newObj) {
			diff = &timeline.DiffInfo{
				Fields: []timeline.FieldChange{{
					Path:     "metadata.generation",
					OldValue: oldGen,
					NewValue: newGen,
				}},
				Summary: fmt.Sprintf("spec changed (gen %d→%d, fields not specifically tracked)", oldGen, newGen),
			}
		} else {
			return nil, false
		}
	}
	return diff, true
}

// recordToTimelineStore records a resource change to the timeline.
// clusterContext is the wiring-time capture (see InitResourceCache), not the
// live active context — a late callback must stamp the cluster it came from.
// When the caller has already computed the update diff (the cache layer does,
// before firing OnChange), it passes it via precomputedDiff +
// diffPrecomputed=true so we don't recompute the identical diff on the hottest
// per-update path; callers without one (tests, non-cache paths) pass nil +
// false and the diff is computed here.
func (state *connectionCache) recordToTimelineStore(binding *timeline.StoreBinding, clusterContext, kind, namespace, name, uid, op string, oldObj, newObj any, precomputedDiff *DiffInfo, diffPrecomputed bool) {
	obj := newObj
	if obj == nil {
		obj = oldObj
	}
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}

	apiVersion := extractAPIVersion(kind, obj)
	apiGroup := ""
	if gvr, ok := BuiltinGVRAnyGroup(kind); ok {
		apiGroup = gvr.Group
	}
	if apiVersion != "" {
		apiGroup = resourceid.GroupFromAPIVersion(apiVersion)
	}

	// ServiceAccount token updates are token-controller bookkeeping; they are
	// not recorded, though their tombstone stays current below.
	serviceAccountTokenUpdate := false
	if kind == "Secret" && apiGroup == "" && op == "update" {
		var secretType string
		switch secret := obj.(type) {
		case *corev1.Secret:
			secretType = string(secret.Type)
		case *unstructured.Unstructured:
			secretType, _, _ = unstructured.NestedString(secret.Object, "type")
		}
		serviceAccountTokenUpdate = secretType == string(corev1.SecretTypeServiceAccountToken)
	}

	store := binding.Store()
	if store == nil {
		if serviceAccountTokenUpdate {
			binding.RecordDrop(kind, namespace, name, timeline.DropReasonNoisyFilter, op, clusterContext)
			return
		}
		if op == "delete" {
			binding.NoteDeletedWhileUnavailable(clusterContext, apiGroup, kind, namespace, name)
		}
		// No store means a configured backend could not be opened. Count the
		// change the same way a failed write is counted, so a timeline that is
		// quietly losing history still moves the drop counter an operator
		// watches. Objects listed at startup and updates with nothing to record
		// (heartbeats) would not have been recorded either, so they are not
		// counted as lost.
		if op == "add" && state.isSyncAdd(obj) {
			return
		}
		if op == "update" && oldObj != nil && newObj != nil {
			if _, recordable := timelineUpdateDiff(kind, oldObj, newObj, precomputedDiff, diffPrecomputed); !recordable {
				binding.RecordDrop(kind, namespace, name, timeline.DropReasonNoDiff, op, clusterContext)
				return
			}
		}
		binding.RecordDrop(kind, namespace, name, timeline.DropReasonStoreDown, op, clusterContext)
		return
	}

	if op == "add" {
		if store.IsResourceSeen(clusterContext, apiGroup, kind, namespace, name) {
			binding.RecordDrop(kind, namespace, name, timeline.DropReasonAlreadySeen, op, clusterContext)
			if DebugEvents {
				log.Printf("[DEBUG] Already seen, skipping: %s/%s/%s", kind, namespace, name)
			}
			return
		}
	} else if op == "delete" {
		store.ClearResourceSeen(clusterContext, apiGroup, kind, namespace, name)
	}

	resourceVersion := ""
	if obj != nil {
		if meta, ok := obj.(metav1.Object); ok {
			resourceVersion = meta.GetResourceVersion()
		}
	}

	if op == "delete" {
		state.recreates.stashDeletedForRecreate(apiGroup, kind, namespace, name, uid, obj)
	}

	// One extraction of owner/labels/createdAt, reused for both the event and
	// the tombstone.
	entry, extracted := timeline.ExtractTombstoneEntry(obj)
	owner := entry.Owner
	var ownerEvidence timeline.OwnerEvidence
	if extracted {
		ownerEvidence = timeline.OwnerObserved
	}
	labels := entry.Labels
	createdAt := entry.CreatedAt
	healthState := classifyTimelineChangeHealth(kind, oldObj, obj, time.Now())

	// Feed the tombstone on every add/update/delete. While the object is live
	// this mirrors its enrichment; once it is gone (delete, or a late K8s event
	// after eviction) the retained copy is the only source of owner/labels.
	// Only when the object actually unwrapped — an extract failure yields an
	// empty entry, and storing it would clobber the enrichment a prior good
	// entry was preserving.
	if name != "" && extracted {
		state.tombstones.Put(uid, apiVersion, kind, namespace, name, entry)
	}
	if serviceAccountTokenUpdate {
		binding.RecordDrop(kind, namespace, name, timeline.DropReasonNoisyFilter, op, clusterContext)
		return
	}

	var diff *timeline.DiffInfo
	if op == "update" && oldObj != nil && newObj != nil {
		var recordable bool
		if diff, recordable = timelineUpdateDiff(kind, oldObj, newObj, precomputedDiff, diffPrecomputed); !recordable {
			binding.RecordDrop(kind, namespace, name, timeline.DropReasonNoDiff, op, clusterContext)
			if DebugEvents {
				log.Printf("[DEBUG] No-diff update, skipping: %s/%s/%s", kind, namespace, name)
			}
			return
		}
	}
	if op == "add" || op == "delete" {
		diff = toTimelineDiff(rbacBindingLifecycleDiff(kind, op, obj))
	}

	// Recreate-join: an add that replaces a just-deleted object of the same
	// group, kind, namespace, and name but a different UID carries the diff
	// against its predecessor, so the change feed can show what the recreate
	// changed instead of a contentless delete+add pair. Guarded to young
	// objects post-sync — the same conditions under which the add below is
	// recorded at all.
	//
	// Status is stripped from BOTH sides before diffing: every recreate
	// resets status, so cross-recreate status deltas (ready 1→0, condition
	// flips) are tautological noise — and worse, a spec-identical recreate
	// (namespace re-apply) would otherwise emit a status-only "recreated
	// with changes" entry that reads as a config change.
	recreated := false
	if op == "add" && newObj != nil && state.initialSyncComplete.Load() {
		if meta, ok := newObj.(metav1.Object); ok && time.Since(meta.GetCreationTimestamp().Time) <= 30*time.Second {
			if stashed, ok := state.recreates.takeRecreateMatch(apiGroup, kind, namespace, name, uid); ok {
				if localDiff := ComputeDiff(kind, stripStatusForRecreateDiff(stashed), stripStatusForRecreateDiff(newObj)); localDiff != nil && len(localDiff.Fields) > 0 {
					diff = toTimelineDiff(withRecreatedBindingSnapshot(kind, newObj, localDiff))
					diff.Summary = "recreated with changes: " + localDiff.Summary
					recreated = true
				}
			}
		}
	}

	event := timeline.NewInformerEvent(
		kind, apiVersion, namespace, name, uid, resourceVersion,
		timeline.OperationToEventType(op),
		healthState,
		diff,
		owner,
		labels,
		createdAt,
	)
	event.ClusterContext = clusterContext
	event.OwnerEvidence = ownerEvidence
	if recreated {
		event.Reason = timeline.ReasonRecreated
	}

	var events []timeline.TimelineEvent
	if op == "add" && newObj != nil {
		historicalEvents := extractTimelineHistoricalEvents(clusterContext, kind, apiVersion, namespace, name, newObj, owner, labels)
		for i := range historicalEvents {
			historicalEvents[i].ClusterContext = event.ClusterContext
			historicalEvents[i].UID = uid
			if extracted {
				historicalEvents[i].OwnerEvidence = timeline.OwnerReconstructed
			}
		}
		events = append(events, historicalEvents...)
	}

	if op == "add" {
		if state.isSyncAdd(obj) {
			if DebugEvents {
				log.Printf("[DEBUG] Skipping sync add event: %s/%s/%s (extracted %d historical events)", kind, namespace, name, len(events))
			}
			if len(events) > 0 {
				ctx := context.Background()
				if err := store.AppendBatch(ctx, events); err != nil {
					if !binding.Retired() {
						log.Printf("Warning: failed to record historical events: %v", err)
					}
					binding.RecordDrop(kind, namespace, name, timeline.DropReasonStoreFailed, op, clusterContext)
					return
				}
			}
			store.MarkResourceSeen(clusterContext, apiGroup, kind, namespace, name)
			return
		}
	}

	events = append(events, event)

	ctx := context.Background()
	if err := store.AppendBatch(ctx, events); err != nil {
		if !binding.Retired() {
			log.Printf("Warning: failed to record to timeline store: %v", err)
		}
		binding.RecordDrop(kind, namespace, name, timeline.DropReasonStoreFailed, op, clusterContext)
		return
	}

	binding.IncrementRecorded(kind)

	if op == "add" {
		store.MarkResourceSeen(clusterContext, apiGroup, kind, namespace, name)
	}
}

func isUnstructuredUpdate(oldObj, newObj any) bool {
	_, oldOK := oldObj.(*unstructured.Unstructured)
	_, newOK := newObj.(*unstructured.Unstructured)
	return oldOK && newOK
}

// extractAPIVersion returns the exact dynamic apiVersion or restores the
// canonical version stripped from typed informer objects.
func extractAPIVersion(kind string, obj any) string {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return u.GetAPIVersion()
	}
	if apiVersion, ok := resourceid.BuiltinAPIVersion(kind); ok {
		return apiVersion
	}
	return ""
}

// extractTimelineHistoricalEvents extracts historical events from resource metadata/status
func extractTimelineHistoricalEvents(clusterContext, kind, apiVersion, namespace, name string, obj any, owner *timeline.OwnerInfo, labels map[string]string) []timeline.TimelineEvent {
	var events []timeline.TimelineEvent

	// A same-named CRD reaches these cases too and falls through to the generic
	// extraction below; pkg/timeline's historicalCollisionGroup group-qualifies
	// history IDs for exactly these Kinds, so keep the two lists in step.
	switch kind {
	case "Pod":
		if pod, ok := obj.(*corev1.Pod); ok {
			if !pod.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					pod.CreationTimestamp.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
			if pod.Status.StartTime != nil && !pod.Status.StartTime.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					pod.Status.StartTime.Time, "started", "", timeline.HealthDegraded, owner, labels))
			}
			for _, cond := range pod.Status.Conditions {
				if cond.LastTransitionTime.IsZero() {
					continue
				}
				health := timeline.HealthUnknown
				if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
					health = timeline.HealthHealthy
				} else if cond.Status == corev1.ConditionFalse {
					health = timeline.HealthDegraded
				}
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					cond.LastTransitionTime.Time, string(cond.Type), cond.Message, health, owner, labels))
			}
		}

	case "Deployment":
		if deploy, ok := obj.(*appsv1.Deployment); ok {
			if !deploy.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					deploy.CreationTimestamp.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
			for _, cond := range deploy.Status.Conditions {
				if cond.LastTransitionTime.IsZero() {
					continue
				}
				health := timeline.HealthUnknown
				if cond.Type == appsv1.DeploymentAvailable && cond.Status == corev1.ConditionTrue {
					health = timeline.HealthHealthy
				} else if cond.Status == corev1.ConditionFalse {
					health = timeline.HealthDegraded
				}
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					cond.LastTransitionTime.Time, string(cond.Type), cond.Message, health, owner, labels))
			}
		}

	case "ReplicaSet":
		if rs, ok := obj.(*appsv1.ReplicaSet); ok {
			if !rs.CreationTimestamp.IsZero() {
				health := timeline.HealthUnknown
				if rs.Status.ReadyReplicas > 0 && rs.Status.ReadyReplicas == rs.Status.Replicas {
					health = timeline.HealthHealthy
				}
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					rs.CreationTimestamp.Time, "created", "", health, owner, labels))
			}
		}

	case "StatefulSet":
		if sts, ok := obj.(*appsv1.StatefulSet); ok {
			if !sts.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					sts.CreationTimestamp.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
		}

	case "DaemonSet":
		if ds, ok := obj.(*appsv1.DaemonSet); ok {
			if !ds.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					ds.CreationTimestamp.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
		}

	case "Service":
		if svc, ok := obj.(*corev1.Service); ok {
			if !svc.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					svc.CreationTimestamp.Time, "created", "", timeline.HealthHealthy, owner, labels))
			}
		}

	case "Ingress":
		if ing, ok := obj.(*networkingv1.Ingress); ok {
			if !ing.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					ing.CreationTimestamp.Time, "created", "", timeline.HealthHealthy, owner, labels))
			}
		}

	case "CronJob":
		if cj, ok := obj.(*batchv1.CronJob); ok {
			if !cj.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					cj.CreationTimestamp.Time, "created", "", timeline.HealthHealthy, owner, labels))
			}
		}

	case "HorizontalPodAutoscaler":
		if hpa, ok := obj.(*autoscalingv2.HorizontalPodAutoscaler); ok {
			if !hpa.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					hpa.CreationTimestamp.Time, "created", "", timeline.HealthHealthy, owner, labels))
			}
		}

	case "Job":
		if job, ok := obj.(*batchv1.Job); ok {
			if !job.CreationTimestamp.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					job.CreationTimestamp.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
			if job.Status.StartTime != nil && !job.Status.StartTime.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					job.Status.StartTime.Time, "started", "", timeline.HealthDegraded, owner, labels))
			}
			if job.Status.CompletionTime != nil && !job.Status.CompletionTime.IsZero() {
				// CompletionTime is set only on SUCCESS — a completed Job is
				// neutral/idle (done by design), even if earlier attempts failed
				// (Status.Failed > 0 counts retries, not a terminal failure).
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					job.Status.CompletionTime.Time, "completed", "", timeline.HealthNeutral, owner, labels))
			} else {
				// Terminal failure (backoffLimit exceeded) has no CompletionTime —
				// surface the JobFailed condition as unhealthy at its transition time.
				for _, cond := range job.Status.Conditions {
					if cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
						events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
							cond.LastTransitionTime.Time, "failed", cond.Message, timeline.HealthUnhealthy, owner, labels))
						break
					}
				}
			}
		}

	case "Workload", "ProvisioningRequest":
		if u, ok := obj.(*unstructured.Unstructured); ok && resourceid.GroupFromAPIVersion(apiVersion) == diffFunctions[kind].group {
			if ct := u.GetCreationTimestamp(); !ct.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					ct.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
			for _, t := range kueueHistoricalEvents(u) {
				event := timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					t.at, t.reason, "", timeline.HealthUnknown, owner, labels)
				// A recreated resource can carry the same dated status snapshot.
				event.ID += "-" + string(u.GetUID())
				events = append(events, event)
			}
		}
	}

	if len(events) == 0 {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			ct := u.GetCreationTimestamp()
			if !ct.IsZero() {
				events = append(events, timeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name,
					ct.Time, "created", "", timeline.HealthUnknown, owner, labels))
			}
		}
	}

	return events
}

// knownKinds maps lowercase kind names to whether they're handled by the typed cache
var knownKinds = map[string]bool{
	"pod": true, "pods": true,
	"service": true, "services": true,
	"deployment": true, "deployments": true,
	"daemonset": true, "daemonsets": true,
	"statefulset": true, "statefulsets": true,
	"replicaset": true, "replicasets": true,
	"ingress": true, "ingresses": true,
	"configmap": true, "configmaps": true,
	"secret": true, "secrets": true,
	"event": true, "events": true,
	"persistentvolumeclaim": true, "persistentvolumeclaims": true, "pvc": true, "pvcs": true,
	"node": true, "nodes": true,
	"namespace": true, "namespaces": true,
	"job": true, "jobs": true,
	"cronjob": true, "cronjobs": true,
	"horizontalpodautoscaler": true, "horizontalpodautoscalers": true, "hpa": true, "hpas": true,
	"persistentvolume": true, "persistentvolumes": true, "pv": true, "pvs": true,
	"storageclass": true, "storageclasses": true, "sc": true,
	"poddisruptionbudget": true, "poddisruptionbudgets": true, "pdb": true, "pdbs": true,
	"networkpolicy": true, "networkpolicies": true, "netpol": true,
	"role": true, "roles": true,
	"clusterrole": true, "clusterroles": true,
	"rolebinding": true, "rolebindings": true,
	"clusterrolebinding": true, "clusterrolebindings": true,
}

// IsKnownKind returns true if the kind is handled by the typed cache
func IsKnownKind(kind string) bool {
	return knownKinds[strings.ToLower(kind)]
}

// ListDynamic returns resources of any type using the dynamic cache
func (c *ResourceCache) ListDynamic(ctx context.Context, kind string, namespace string) ([]*unstructured.Unstructured, error) {
	return c.ListDynamicWithGroup(ctx, kind, namespace, "")
}

// typedRouteGVR reports whether a dynamic-cache read for (kind, group) must
// be served by the typed cache instead of spinning up a dynamic informer
// that would duplicate a typed one (cluster-wide Secrets/ConfigMaps twice is
// a real memory cost, and the serial informer startups were the dominant
// cold-path cost of the GitOps tree). Dispatch mirrors the REST/MCP
// handlers' convention exactly: an explicit group must be owned by the
// built-in (CRDs whose kind shadows a built-in, e.g. Knative Service, keep
// their dynamic route); an empty group means "the built-in if this name is
// built-in".
func typedRouteGVR(kind, group string) (schema.GroupVersionResource, bool) {
	if group != "" && !TypedKindOwnsGroup(kind, group) {
		return schema.GroupVersionResource{}, false
	}
	return lookupTypedBuiltinGVR(kind)
}

// typedObjectToUnstructured converts a typed lister object to unstructured
// and stamps apiVersion/kind (informer objects carry no TypeMeta). The
// conversion allocates fresh maps, so the shared informer object is never
// mutated — which also makes the in-place strip below safe.
func typedObjectToUnstructured(obj runtime.Object, gvr schema.GroupVersionResource) (*unstructured.Unstructured, error) {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: m}
	// Match the dynamic path's outward contract (StripUnstructuredFields):
	// no managedFields, no kubectl last-applied. The typed informer
	// transform (DropManagedFields) covers only its explicit kind list —
	// RBAC kinds among others fall through with last-applied intact, and
	// exposing it here would leak a full JSON copy of the object into every
	// tree/list payload. Stripped in place: the converted map is fresh.
	unstructured.RemoveNestedField(u.Object, "metadata", "managedFields")
	if annotations := u.GetAnnotations(); annotations != nil {
		if _, ok := annotations["kubectl.kubernetes.io/last-applied-configuration"]; ok {
			delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
			if len(annotations) == 0 {
				u.SetAnnotations(nil)
			} else {
				u.SetAnnotations(annotations)
			}
		}
	}
	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		apiVersion := gvr.Version
		if gvr.Group != "" {
			apiVersion = gvr.Group + "/" + gvr.Version
		}
		u.SetAPIVersion(apiVersion)
		if kindName, ok := BuiltinKindForResource(gvr.Resource); ok {
			u.SetKind(kindName)
		}
	}
	return u, nil
}

// getTypedAsUnstructured serves a single-object read for a typed built-in
// kind from the typed cache. Tri-state: a kind whose deferred informer
// hasn't synced yet falls back to a one-off direct GET — never to starting
// a dynamic informer; a kind the RBAC probe disabled stays forbidden.
// handled=false means the typed path can't answer and the caller should fall
// through to the dynamic cache.
//
// The deferred check runs BEFORE the lister read: several deferred kinds
// (ServiceAccounts, ReplicaSets, HPAs, LimitRanges, ResourceQuotas) expose
// a non-nil lister as soon as they're enabled, so during the warmup window
// they'd otherwise serve empty stores as confident NotFound/empty results.
// After it, a nil-lister "forbidden" error can only mean the RBAC probe
// disabled the kind — returned as-is.
func (c *ResourceCache) getTypedAsUnstructured(ctx context.Context, gvr schema.GroupVersionResource, kind, namespace, name string) (*unstructured.Unstructured, bool, error) {
	if c.IsDeferredPending(gvr.Resource) {
		return c.typedDirectGet(ctx, gvr, namespace, name)
	}
	obj, err := FetchResource(c, kind, namespace, name)
	if err != nil {
		if errors.Is(err, ErrUnknownKind) {
			return nil, false, nil
		}
		return nil, true, err
	}
	u, cerr := typedObjectToUnstructured(obj, gvr)
	return u, true, cerr
}

func (c *ResourceCache) typedDirectGet(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, bool, error) {
	dynamicCache := c.connectionFor(ctx).DynamicResourceCache()
	if dynamicCache == nil {
		return nil, true, fmt.Errorf("dynamic resource cache not initialized")
	}
	u, err := dynamicCache.GetDirect(ctx, gvr, namespace, name)
	return u, true, err
}

func (c *ResourceCache) typedDirectList(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, bool, error) {
	dynamicCache := c.connectionFor(ctx).DynamicResourceCache()
	if dynamicCache == nil {
		return nil, true, fmt.Errorf("dynamic resource cache not initialized")
	}
	us, err := dynamicCache.ListDirect(ctx, gvr, namespace)
	return us, true, err
}

// listTypedAsUnstructured is the list counterpart of getTypedAsUnstructured,
// with the same tri-state semantics (see there for why the deferred check
// precedes the lister read). A namespace filter on a cluster-only kind
// returns empty to match the dynamic cache's namespace-index behavior
// (FetchResourceList would ignore the filter and return everything).
func (c *ResourceCache) listTypedAsUnstructured(ctx context.Context, gvr schema.GroupVersionResource, kind, namespace string) ([]*unstructured.Unstructured, bool, error) {
	if namespace != "" {
		if _, _, clusterOnly := ClusterOnlyKindGVR(kind); clusterOnly {
			return []*unstructured.Unstructured{}, true, nil
		}
	}
	if c.IsDeferredPending(gvr.Resource) {
		return c.typedDirectList(ctx, gvr, namespace)
	}
	var namespaces []string
	if namespace != "" {
		namespaces = []string{namespace}
	}
	objs, err := FetchResourceList(c, kind, namespaces)
	if err != nil {
		if errors.Is(err, ErrUnknownKind) {
			return nil, false, nil
		}
		return nil, true, err
	}
	out := make([]*unstructured.Unstructured, 0, len(objs))
	for _, obj := range objs {
		u, cerr := typedObjectToUnstructured(obj, gvr)
		if cerr != nil {
			return nil, true, cerr
		}
		out = append(out, u)
	}
	return out, true, nil
}

// ListDynamicWithGroup returns resources, using the group to disambiguate
func (c *ResourceCache) ListDynamicWithGroup(ctx context.Context, kind string, namespace string, group string) ([]*unstructured.Unstructured, error) {
	return c.listDynamicWithGroup(ctx, kind, namespace, group, false)
}

// ListDynamicReadOnlyWithGroup preserves ListDynamicWithGroup's routing and
// watch activation, but borrows dynamic informer objects. Callers must not
// mutate them or retain them beyond their synchronous computation.
func (c *ResourceCache) ListDynamicReadOnlyWithGroup(ctx context.Context, kind, namespace, group string) ([]*unstructured.Unstructured, error) {
	return c.listDynamicWithGroup(ctx, kind, namespace, group, true)
}

func (c *ResourceCache) listDynamicWithGroup(ctx context.Context, kind, namespace, group string, readOnly bool) ([]*unstructured.Unstructured, error) {
	if gvr, ok := typedRouteGVR(kind, group); ok {
		if out, handled, err := c.listTypedAsUnstructured(ctx, gvr, kind, namespace); handled {
			return out, err
		}
	}

	conn := c.connectionFor(ctx)
	gvr, err := resolveDynamicGVR(conn.Discovery(), kind, group)
	if err != nil {
		return nil, err
	}

	dynamicCache := conn.DynamicResourceCache()
	if dynamicCache == nil {
		return nil, fmt.Errorf("%w: dynamic cache", ErrDynamicNotReady)
	}

	if ShouldBypassDynamicInformer(gvr) {
		return dynamicCache.ListDirect(ctx, gvr, namespace)
	}

	if readOnly {
		return dynamicCache.ListReadOnlyContext(ctx, gvr, namespace)
	}
	return dynamicCache.List(gvr, namespace)
}

// ListDirectSelectedWithGroup lists one bounded, label-selected page of a
// dynamic kind straight from the API server, never through an informer. It
// resolves the GVR the same way ListDynamicWithGroup does.
func (c *ResourceCache) ListDirectSelectedWithGroup(ctx context.Context, kind, namespace, group, labelSelector string, limit int64) ([]*unstructured.Unstructured, bool, error) {
	conn := c.connectionFor(ctx)
	gvr, err := resolveDynamicGVR(conn.Discovery(), kind, group)
	if err != nil {
		return nil, false, err
	}
	dynamicCache := conn.DynamicResourceCache()
	if dynamicCache == nil {
		return nil, false, fmt.Errorf("%w: dynamic cache", ErrDynamicNotReady)
	}
	return dynamicCache.ListDirectSelected(ctx, gvr, namespace, labelSelector, limit)
}

func resolveDynamicGVR(discovery *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, error) {
	if discovery == nil {
		return schema.GroupVersionResource{}, fmt.Errorf("%w: resource discovery", ErrDynamicNotReady)
	}

	var gvr schema.GroupVersionResource
	var ok bool

	if group != "" {
		gvr, ok = discovery.GetGVRWithGroup(kind, group)
	} else {
		gvr, ok = discovery.GetGVR(kind)
	}

	if !ok {
		gvr, ok = builtinGVRFallback(kind, group)
	}

	if !ok {
		if group != "" {
			return schema.GroupVersionResource{}, fmt.Errorf("%w: %s (group: %s)", ErrUnknownDynamicKind, kind, group)
		}
		return schema.GroupVersionResource{}, fmt.Errorf("%w: %s", ErrUnknownDynamicKind, kind)
	}
	return gvr, nil
}

// builtinGVRFallback resolves a built-in kind's GVR from the static table when
// API discovery couldn't (partial discovery under restricted RBAC, or a
// transient refresh miss). It only resolves built-ins addressed by their own
// group, so a CRD whose plural shadows a built-in still falls through as
// unknown. Live/dynamic fetch paths (notably the GitOps drift last-applied GET,
// which can't use the typed cache) rely on this so they don't silently fail
// when discovery is incomplete.
func builtinGVRFallback(kind, group string) (schema.GroupVersionResource, bool) {
	return BuiltinGVR(kind, group)
}

func ShouldBypassDynamicInformer(gvr schema.GroupVersionResource) bool {
	return (gvr.Group == "discovery.k8s.io" && gvr.Resource == "endpointslices") ||
		(gvr.Group == "coordination.k8s.io" && gvr.Resource == "leases") ||
		(gvr.Group == "" && gvr.Resource == "endpoints")
}

// ShouldGetDirect reports whether a read of one gvr object goes to the API
// server instead of the dynamic cache: kinds Radar doesn't cache, kinds whose
// cached copy is missing fields (k8score.TransformOmitsFields), and
// APIServices.
func ShouldGetDirect(gvr schema.GroupVersionResource) bool {
	return ShouldBypassDynamicInformer(gvr) ||
		k8score.TransformOmitsFields(gvr) ||
		(gvr.Group == "apiregistration.k8s.io" && gvr.Resource == "apiservices")
}

// ErrUnknownDynamicKind is returned by ListDynamic / GetDynamicWithGroup when
// the requested kind has no registered GVR in API discovery. Wrapped with
// fmt.Errorf("%w: ..."), so callers should match with errors.Is. The HTTP
// layer translates this to 400 Bad Request.
var ErrUnknownDynamicKind = errors.New("unknown resource kind")

// ErrDynamicNotReady is returned when API discovery or the dynamic cache hasn't
// been wired (early startup / a context without dynamic support). It is a
// definitive "dynamic support isn't available" - distinct from a transient List
// failure (RBAC / cache-not-synced) against an available CRD - so callers can
// treat it as a clean no-match rather than as actionable uncertainty.
var ErrDynamicNotReady = errors.New("dynamic resource support not initialized")

// GetDynamic returns a single resource of any type using the dynamic cache
func (c *ResourceCache) GetDynamic(ctx context.Context, kind string, namespace string, name string) (*unstructured.Unstructured, error) {
	return c.GetDynamicWithGroup(ctx, kind, namespace, name, "")
}

// GetDynamicWithGroup returns a single resource, using the group to disambiguate
func (c *ResourceCache) GetDynamicWithGroup(ctx context.Context, kind string, namespace string, name string, group string) (*unstructured.Unstructured, error) {
	return c.getDynamicWithGroup(ctx, kind, namespace, name, group, readDefault)
}

// GetDynamicWithGroupCached is GetDynamicWithGroup, except that a kind whose
// cached copy omits fields (k8score.TransformOmitsFields) is read from the
// cache when Radar already watches it, not from the API server. Only for
// callers that read what the cache keeps; never for an object that is shown or
// written back.
func (c *ResourceCache) GetDynamicWithGroupCached(ctx context.Context, kind, namespace, name, group string) (*unstructured.Unstructured, error) {
	return c.getDynamicWithGroup(ctx, kind, namespace, name, group, readCached)
}

// GetDynamicWithGroupVerified confirms cache misses with a direct API read.
// Only an API NotFound establishes absence; an unavailable cache or API does not.
func (c *ResourceCache) GetDynamicWithGroupVerified(ctx context.Context, kind, namespace, name, group string) (*unstructured.Unstructured, error) {
	obj, err := c.GetDynamicWithGroup(ctx, kind, namespace, name, group)
	if !apierrors.IsNotFound(err) && !errors.Is(err, k8score.ErrResourceNotFound) {
		return obj, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.getDynamicWithGroup(ctx, kind, namespace, name, group, readDirect)
}

// GetDynamicWithGroupPreserveLastApplied returns a single resource while
// preserving kubectl last-applied for internal drift computation. Do not use
// for API/UI/MCP responses.
func (c *ResourceCache) GetDynamicWithGroupPreserveLastApplied(ctx context.Context, kind string, namespace string, name string, group string) (*unstructured.Unstructured, error) {
	return c.getDynamicWithGroup(ctx, kind, namespace, name, group, readPreserveLastApplied)
}

// GetDynamicWithGroupPreserveDriftInputs returns a single resource from the API
// server with both kubectl last-applied and managedFields intact. It is for
// internal GitOps drift computation only and must not feed outward responses.
func (c *ResourceCache) GetDynamicWithGroupPreserveDriftInputs(ctx context.Context, kind string, namespace string, name string, group string) (*unstructured.Unstructured, error) {
	return c.getDynamicWithGroup(ctx, kind, namespace, name, group, readPreserveDriftInputs)
}

// dynamicRead says where getDynamicWithGroup reads from.
type dynamicRead int

const (
	readDefault             dynamicRead = iota // the cache, or the API server for a ShouldGetDirect kind
	readCached                                 // readDefault, but the cache also for a watched kind it trims
	readDirect                                 // the API server
	readPreserveLastApplied                    // the API server, keeping kubectl's last-applied annotation
	readPreserveDriftInputs                    // the API server, keeping last-applied and managedFields
)

func (c *ResourceCache) getDynamicWithGroup(ctx context.Context, kind string, namespace string, name string, group string, read dynamicRead) (*unstructured.Unstructured, error) {
	// The preserve modes must never take the typed route: the typed cache strips
	// drift inputs at ingestion, so serving them from it would silently return
	// "no drift" for every built-in kind.
	if read == readDefault || read == readCached {
		if gvr, ok := typedRouteGVR(kind, group); ok {
			if u, handled, err := c.getTypedAsUnstructured(ctx, gvr, kind, namespace, name); handled {
				return u, err
			}
		}
	}

	conn := c.connectionFor(ctx)
	discovery := conn.Discovery()
	if discovery == nil {
		return nil, fmt.Errorf("%w: resource discovery", ErrDynamicNotReady)
	}

	var gvr schema.GroupVersionResource
	var ok bool

	if group != "" {
		gvr, ok = discovery.GetGVRWithGroup(kind, group)
	} else {
		gvr, ok = discovery.GetGVR(kind)
	}

	if !ok {
		gvr, ok = builtinGVRFallback(kind, group)
	}

	if !ok {
		if group != "" {
			return nil, fmt.Errorf("%w: %s (group: %s)", ErrUnknownDynamicKind, kind, group)
		}
		return nil, fmt.Errorf("%w: %s", ErrUnknownDynamicKind, kind)
	}

	dynamicCache := conn.DynamicResourceCache()
	if dynamicCache == nil {
		return nil, fmt.Errorf("%w: dynamic cache", ErrDynamicNotReady)
	}

	// CRD detail views need spec.versions[].schema and spec.conversion, which
	// the dynamic cache strips to save memory. Bypass the cache on single-CRD
	// fetches so the YAML tab and MCP get_resource see the full object; list
	// views (which don't render schemas) still go through the cache.
	//
	// preserveLastApplied also goes via direct GET. The cached path would
	// otherwise force-start a dynamic informer for the resource's GVR — fine
	// for CRDs but a memory regression for core kinds (apps/Deployment,
	// /v1/Service, etc.) that Argo's status.resources commonly references,
	// since the informer would retain last-applied across every object
	// cluster-wide just to power a per-page-load drift diff.
	var u *unstructured.Unstructured
	var err error
	direct := read == readDirect || ShouldGetDirect(gvr)
	if read == readCached && k8score.TransformOmitsFields(gvr) && dynamicCache.HasCoveringInformer(gvr, namespace) {
		direct = false
	}
	switch {
	case read == readPreserveLastApplied:
		u, err = dynamicCache.GetDirectPreserveLastApplied(ctx, gvr, namespace, name)
	case read == readPreserveDriftInputs:
		u, err = dynamicCache.GetDirectPreserveDriftInputs(ctx, gvr, namespace, name)
	case direct:
		u, err = dynamicCache.GetDirect(ctx, gvr, namespace, name)
	default:
		u, err = dynamicCache.Get(gvr, namespace, name)
	}
	if err != nil {
		return nil, err
	}

	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		apiVersion := gvr.Version
		if gvr.Group != "" {
			apiVersion = gvr.Group + "/" + gvr.Version
		}
		u.SetAPIVersion(apiVersion)
		if kindName := discovery.GetKindForGVR(gvr); kindName != "" {
			u.SetKind(kindName)
		}
	}

	return u, nil
}

// ResourceStatus is an alias for topology.ResourceStatus so both packages share one definition.
type ResourceStatus = topology.ResourceStatus

// GetResourceStatus looks up a resource and returns its status
func (c *ResourceCache) GetResourceStatus(kind, namespace, name string) *ResourceStatus {
	if c == nil {
		return nil
	}

	kindLower := strings.ToLower(kind)

	switch kindLower {
	case "pod", "pods":
		if c.Pods() == nil {
			return nil
		}
		pod, err := c.Pods().Pods(namespace).Get(name)
		if err != nil {
			return nil
		}
		issue := getPodIssue(pod)
		status := string(pod.Status.Phase)
		summary := status
		if issue != "" {
			summary = issue
			status = issue
		}
		return &ResourceStatus{
			Status:  status,
			Ready:   getPodReadyCount(pod),
			Message: getPodStatusMessage(pod),
			Summary: summary,
			Issue:   issue,
		}

	case "deployment", "deployments":
		if c.Deployments() == nil {
			return nil
		}
		dep, err := c.Deployments().Deployments(namespace).Get(name)
		if err != nil {
			return nil
		}
		ready := fmt.Sprintf("%d/%d", dep.Status.ReadyReplicas, dep.Status.Replicas)
		status := "Progressing"
		if dep.Status.ReadyReplicas == dep.Status.Replicas && dep.Status.Replicas > 0 {
			status = "Running"
		} else if dep.Status.Replicas == 0 {
			status = "Scaled to 0"
		}

		result := &ResourceStatus{
			Status:  status,
			Ready:   ready,
			Summary: ready + " ready",
		}

		if dep.Status.ReadyReplicas < dep.Status.Replicas && dep.Status.Replicas > 0 {
			pods := c.GetPodsForWorkload(namespace, dep.Spec.Selector)
			if len(pods) > 0 {
				issueSummary := getPodsIssueSummary(pods)
				if issueSummary.TopIssue != "" {
					result.Status = issueSummary.TopIssue
					result.Issue = issueSummary.TopIssue
					result.Summary = issueSummary.FormatStatusSummary()
				}
			}
		}

		return result

	case "statefulset", "statefulsets":
		if c.StatefulSets() == nil {
			return nil
		}
		sts, err := c.StatefulSets().StatefulSets(namespace).Get(name)
		if err != nil {
			return nil
		}
		replicas := int32(1)
		if sts.Spec.Replicas != nil {
			replicas = *sts.Spec.Replicas
		}
		ready := fmt.Sprintf("%d/%d", sts.Status.ReadyReplicas, replicas)
		status := "Progressing"
		if sts.Status.ReadyReplicas == replicas && replicas > 0 {
			status = "Running"
		} else if replicas == 0 {
			status = "Scaled to 0"
		}

		result := &ResourceStatus{
			Status:  status,
			Ready:   ready,
			Summary: ready + " ready",
		}

		if sts.Status.ReadyReplicas < replicas && replicas > 0 {
			pods := c.GetPodsForWorkload(namespace, sts.Spec.Selector)
			if len(pods) > 0 {
				issueSummary := getPodsIssueSummary(pods)
				if issueSummary.TopIssue != "" {
					result.Status = issueSummary.TopIssue
					result.Issue = issueSummary.TopIssue
					result.Summary = issueSummary.FormatStatusSummary()
				}
			}
		}

		return result

	case "daemonset", "daemonsets":
		if c.DaemonSets() == nil {
			return nil
		}
		ds, err := c.DaemonSets().DaemonSets(namespace).Get(name)
		if err != nil {
			return nil
		}
		ready := fmt.Sprintf("%d/%d", ds.Status.NumberReady, ds.Status.DesiredNumberScheduled)
		status := "Progressing"
		if ds.Status.DesiredNumberScheduled == 0 {
			// The node selector matches no nodes: nothing to run, not a rollout.
			status = "No matching nodes"
		} else if ds.Status.NumberReady == ds.Status.DesiredNumberScheduled {
			status = "Running"
		}

		result := &ResourceStatus{
			Status:  status,
			Ready:   ready,
			Summary: ready + " ready",
		}

		if ds.Status.NumberReady < ds.Status.DesiredNumberScheduled {
			pods := c.GetPodsForWorkload(namespace, ds.Spec.Selector)
			if len(pods) > 0 {
				issueSummary := getPodsIssueSummary(pods)
				if issueSummary.TopIssue != "" {
					result.Status = issueSummary.TopIssue
					result.Issue = issueSummary.TopIssue
					result.Summary = issueSummary.FormatStatusSummary()
				}
			}
		}

		return result

	case "replicaset", "replicasets":
		if c.ReplicaSets() == nil {
			return nil
		}
		rs, err := c.ReplicaSets().ReplicaSets(namespace).Get(name)
		if err != nil {
			return nil
		}
		replicas := int32(1)
		if rs.Spec.Replicas != nil {
			replicas = *rs.Spec.Replicas
		}
		ready := fmt.Sprintf("%d/%d", rs.Status.ReadyReplicas, replicas)
		status := "Progressing"
		if rs.Status.ReadyReplicas == replicas && replicas > 0 {
			status = "Running"
		} else if replicas == 0 {
			status = "Scaled to 0"
		}
		return &ResourceStatus{
			Status: status,
			Ready:  ready,
		}

	case "service", "services":
		if c.Services() == nil {
			return nil
		}
		_, err := c.Services().Services(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	case "role", "roles":
		if c.Roles() == nil {
			return nil
		}
		if _, err := c.Roles().Roles(namespace).Get(name); err != nil {
			return nil
		}
		return &ResourceStatus{Status: "Active"}

	case "clusterrole", "clusterroles":
		if c.ClusterRoles() == nil {
			return nil
		}
		if _, err := c.ClusterRoles().Get(name); err != nil {
			return nil
		}
		return &ResourceStatus{Status: "Active"}

	case "rolebinding", "rolebindings":
		if c.RoleBindings() == nil {
			return nil
		}
		if _, err := c.RoleBindings().RoleBindings(namespace).Get(name); err != nil {
			return nil
		}
		return &ResourceStatus{Status: "Active"}

	case "clusterrolebinding", "clusterrolebindings":
		if c.ClusterRoleBindings() == nil {
			return nil
		}
		if _, err := c.ClusterRoleBindings().Get(name); err != nil {
			return nil
		}
		return &ResourceStatus{Status: "Active"}

	case "configmap", "configmaps":
		if c.ConfigMaps() == nil {
			return nil
		}
		_, err := c.ConfigMaps().ConfigMaps(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	case "secret", "secrets":
		lister := c.Secrets()
		if lister == nil {
			return nil
		}
		_, err := lister.Secrets(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	case "ingress", "ingresses":
		if c.Ingresses() == nil {
			return nil
		}
		_, err := c.Ingresses().Ingresses(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	case "job", "jobs":
		if c.Jobs() == nil {
			return nil
		}
		job, err := c.Jobs().Jobs(namespace).Get(name)
		if err != nil {
			return nil
		}
		status := "Running"
		if job.Status.Succeeded > 0 {
			status = "Succeeded"
		} else if job.Status.Failed > 0 {
			status = "Failed"
		}
		completions := int32(1)
		if job.Spec.Completions != nil {
			completions = *job.Spec.Completions
		}
		return &ResourceStatus{
			Status: status,
			Ready:  fmt.Sprintf("%d/%d", job.Status.Succeeded, completions),
		}

	case "cronjob", "cronjobs":
		if c.CronJobs() == nil {
			return nil
		}
		cj, err := c.CronJobs().CronJobs(namespace).Get(name)
		if err != nil {
			return nil
		}
		status := "Active"
		if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
			status = "Suspended"
		}
		return &ResourceStatus{
			Status: status,
		}

	case "horizontalpodautoscaler", "horizontalpodautoscalers", "hpa":
		if c.HorizontalPodAutoscalers() == nil {
			return nil
		}
		hpa, err := c.HorizontalPodAutoscalers().HorizontalPodAutoscalers(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
			Ready:  fmt.Sprintf("%d/%d", hpa.Status.CurrentReplicas, hpa.Status.DesiredReplicas),
		}

	case "persistentvolumeclaim", "persistentvolumeclaims", "pvc":
		if c.PersistentVolumeClaims() == nil {
			return nil
		}
		pvc, err := c.PersistentVolumeClaims().PersistentVolumeClaims(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: string(pvc.Status.Phase),
		}

	case "persistentvolume", "persistentvolumes", "pv":
		if c.PersistentVolumes() == nil {
			return nil
		}
		pv, err := c.PersistentVolumes().Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: string(pv.Status.Phase),
		}

	case "storageclass", "storageclasses", "sc":
		if c.StorageClasses() == nil {
			return nil
		}
		if _, err := c.StorageClasses().Get(name); err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	case "poddisruptionbudget", "poddisruptionbudgets", "pdb":
		if c.PodDisruptionBudgets() == nil {
			return nil
		}
		pdb, err := c.PodDisruptionBudgets().PodDisruptionBudgets(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
			Ready:  fmt.Sprintf("%d/%d", pdb.Status.CurrentHealthy, pdb.Status.DesiredHealthy),
		}

	case "networkpolicy", "networkpolicies", "netpol":
		if c.NetworkPolicies() == nil {
			return nil
		}
		_, err := c.NetworkPolicies().NetworkPolicies(namespace).Get(name)
		if err != nil {
			return nil
		}
		return &ResourceStatus{
			Status: "Active",
		}

	default:
		return nil
	}
}

// GetResourceCount shadows the embedded method to count only core topology
// resource types (the 9 types rendered in the UI topology view).
func (c *ResourceCache) GetResourceCount() int {
	if c == nil {
		return 0
	}
	counts := c.ResourceCache.GetKindObjectCounts()
	total := 0
	for kind, n := range counts {
		switch kind {
		case "Pod", "Service", "Node", "Namespace", "Deployment",
			"DaemonSet", "StatefulSet", "ReplicaSet", "Ingress":
			total += n
		}
	}
	return total
}

// getPodReadyCount returns the ready container count as "ready/total"
func getPodReadyCount(pod *corev1.Pod) string {
	ready := 0
	total := len(pod.Spec.Containers)
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
	}
	return fmt.Sprintf("%d/%d", ready, total)
}

// getPodStatusMessage returns a brief status message for a pod
func getPodStatusMessage(pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" {
			return cs.State.Terminated.Reason
		}
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Status == corev1.ConditionFalse && cond.Message != "" {
			return cond.Message
		}
	}
	return ""
}

// getPodIssue returns the primary issue affecting a pod (if any)
func getPodIssue(pod *corev1.Pod) string {
	for _, cs := range pod.Status.InitContainerStatuses {
		if issue := getContainerIssue(&cs); issue != "" {
			return issue
		}
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if issue := getContainerIssue(&cs); issue != "" {
			return issue
		}
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
			if cond.Reason != "" {
				return cond.Reason
			}
		}
	}
	return ""
}

// getContainerIssue extracts the issue from a container status
func getContainerIssue(cs *corev1.ContainerStatus) string {
	if cs.State.Waiting != nil {
		reason := cs.State.Waiting.Reason
		if reason != "" && reason != "PodInitializing" && reason != "ContainerCreating" {
			return reason
		}
	}
	if cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
		if cs.State.Terminated.Reason != "" {
			return cs.State.Terminated.Reason
		}
	}
	if cs.LastTerminationState.Terminated != nil {
		if cs.LastTerminationState.Terminated.Reason == "OOMKilled" {
			return "OOMKilled"
		}
	}
	return ""
}

// PodIssueSummary holds aggregated pod issue information
type PodIssueSummary struct {
	Total    int
	Ready    int
	Issues   map[string]int
	TopIssue string
	TopCount int
}

// getPodsIssueSummary analyzes a list of pods and returns issue summary
func getPodsIssueSummary(pods []*corev1.Pod) *PodIssueSummary {
	summary := &PodIssueSummary{
		Total:  len(pods),
		Issues: make(map[string]int),
	}

	for _, pod := range pods {
		if pod.Status.Phase == corev1.PodRunning {
			allReady := true
			for _, cs := range pod.Status.ContainerStatuses {
				if !cs.Ready {
					allReady = false
					break
				}
			}
			if allReady {
				summary.Ready++
			}
		}

		if issue := getPodIssue(pod); issue != "" {
			summary.Issues[issue]++
			if summary.Issues[issue] > summary.TopCount {
				summary.TopIssue = issue
				summary.TopCount = summary.Issues[issue]
			}
		}
	}

	return summary
}

// FormatStatusSummary creates a brief human-readable status string
func (s *PodIssueSummary) FormatStatusSummary() string {
	if s.Total == 0 {
		return "No pods"
	}
	if s.TopIssue != "" {
		return fmt.Sprintf("%d/%d %s", s.Ready, s.Total, s.TopIssue)
	}
	if s.Ready == s.Total {
		return fmt.Sprintf("%d/%d ready", s.Ready, s.Total)
	}
	return fmt.Sprintf("%d/%d ready", s.Ready, s.Total)
}

// GetPodsForWorkload returns pods matching the given label selector in a namespace
func (c *ResourceCache) GetPodsForWorkload(namespace string, selector *metav1.LabelSelector) []*corev1.Pod {
	if c == nil || selector == nil || c.Pods() == nil {
		return nil
	}

	allPods, err := c.Pods().Pods(namespace).List(labels.Everything())
	if err != nil {
		return nil
	}

	labelSelector, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil {
		return nil
	}

	var matchingPods []*corev1.Pod
	for _, pod := range allPods {
		if labelSelector.Matches(labels.Set(pod.Labels)) {
			matchingPods = append(matchingPods, pod)
		}
	}

	return matchingPods
}

func (rc *ResourceCache) AssessKindRead(resource string, requested []string) k8score.KindReadAssessment {
	var core *k8score.ResourceCache
	if rc != nil {
		core = rc.ResourceCache
	}
	return core.AssessKindRead(resource, requested)
}

// ReadableObjects, ReadableObject and ReadableCount are the nil-safe forms of
// k8score's readiness-gated reads: they serve a namespace whose own informer
// has synced even while the kind as a whole is still loading.
func (rc *ResourceCache) ReadableObjects(resource string, namespaces []string) ([]runtime.Object, bool) {
	if rc == nil {
		return nil, false
	}
	return rc.ResourceCache.ReadableObjects(resource, namespaces)
}

func (rc *ResourceCache) ReadableObject(resource, namespace, name string) (obj runtime.Object, found, ok bool) {
	if rc == nil {
		return nil, false, false
	}
	return rc.ResourceCache.ReadableObject(resource, namespace, name)
}

func (rc *ResourceCache) ReadableCount(resource string, namespaces []string) (int, bool) {
	if rc == nil {
		return 0, false
	}
	return rc.ResourceCache.ReadableCount(resource, namespaces)
}

// PermissionResult returns the probes that selected this cache's informer
// scope. A later global refresh must not re-label rows from this cache. Its
// errors, including 401s, describe this cache for its whole life; they clear
// only when the cache is rebuilt and probes again, as on a reconnect or a
// --namespace-scope change.
func (rc *ResourceCache) PermissionResult() *PermissionCheckResult {
	if rc == nil {
		return nil
	}
	return clonePermissionCheckResult(rc.permissionResult)
}

// bootstrapResourcePermissions runs the startup access probes that choose the
// cache's informer scope. A 401 rejects Radar's identity, not one scope, so a
// 401 in only some probes is most likely a token refreshed mid-probe: probe
// once more, within the same budget, rather than leave those kinds switched
// off for the life of the connection.
//
//   - Credentials rejected by every probe fail initialization into the
//     connection's auth owner.
//   - A rejection limited to some probes keeps what the others granted, as a
//     denial would: the identity works, and failing the connection would hide
//     every kind it can read.
//   - A retry the budget cut short is not used. Probes still in flight at the
//     deadline count as allowed, so its result is a guess; the first result
//     stands, under the same rules.
//   - Budget expiry otherwise keeps the grants the probe established.
//     Cancellation returns ctx.Err(), so a superseded initialization wires
//     nothing.
func bootstrapResourcePermissions(ctx context.Context, probe func(context.Context, bool) permissionProbe) (permissionProbe, error) {
	first := probe(ctx, false)
	rejected := permissionUnauthorized(first.result)
	if rejected != nil && ctx.Err() == nil {
		retry := probe(ctx, true)
		if ctx.Err() == nil {
			if err := permissionUnauthorized(retry.result); err != nil && credentialsRejectedEverywhere(retry.result) {
				return permissionProbe{}, fmt.Errorf("resource access probe rejected credentials: %w", err)
			}
			return retry, nil
		}
	}
	if err := ctx.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return permissionProbe{}, err
	}
	if rejected != nil && credentialsRejectedEverywhere(first.result) {
		return permissionProbe{}, fmt.Errorf("resource access probe rejected credentials: %w", rejected)
	}
	return first, nil
}

// permissionProbeBudget bounds the startup access probes. Under
// --secret-access=manual the Secret scan has its own budget instead.
var permissionProbeBudget = 15 * time.Second

// Credential plugins can block past request cancellation. Only the caller
// publishes a probe or builds informers, so a late worker cannot install them.
func probeCachePermissions(ctx context.Context, probe func(context.Context, bool) permissionProbe) (permissionProbe, error) {
	if err := ctx.Err(); err != nil {
		return permissionProbe{}, err
	}
	rbacCtx, cancel := context.WithTimeoutCause(ctx, permissionProbeBudget, errPermissionProbeBudget)
	defer cancel()
	type result struct {
		probe permissionProbe
		err   error
	}
	done := make(chan result, 1)
	go func() {
		chosen, err := bootstrapResourcePermissions(rbacCtx, probe)
		done <- result{chosen, err}
	}()
	select {
	case r := <-done:
		return r.probe, r.err
	case <-ctx.Done():
		return permissionProbe{}, ctx.Err()
	}
}

// freshResourcePermissions is the startup probe. It publishes nothing: startup
// publishes the result it picks. A retry bypasses the cached result, which may
// hold the very rejection being retried, without replacing it, so
// the first result can still be published if the retry is discarded. The
// first probe uses a manual Secret scan handed off by the re-check that
// started this rebuild, if there is one.
func (c *Connection) freshResourcePermissions(ctx context.Context, retry bool) permissionProbe {
	var handedOff *manualSecretScan
	if !retry {
		handedOff = takeManualSecretScan(c)
	}
	return c.probeResourcePermissionsWith(ctx, retry, c.InformerDynamicClient(), handedOff)
}

// credentialsRejectedEverywhere reports a probe in which no kind
// authenticated: every kind ended disabled by a credential rejection. A kind
// that was granted, or denied (which needs an authenticated identity), has no
// entry in ProbeErrors.
func credentialsRejectedEverywhere(result *PermissionCheckResult) bool {
	return result != nil && len(result.Scopes) > 0 && len(result.ProbeErrors) == len(result.Scopes)
}

func permissionUnauthorized(result *PermissionCheckResult) error {
	if result == nil {
		return nil
	}
	for _, err := range result.ProbeErrors {
		if apierrors.IsUnauthorized(err) {
			return err
		}
	}
	for _, byNamespace := range result.NamespaceProbeErrors {
		for _, err := range byNamespace {
			if apierrors.IsUnauthorized(err) {
				return err
			}
		}
	}
	return nil
}

// KnownMissingNamespaces returns the namespaces among names that Radar knows
// don't exist: its Namespace informer has synced and holds none by that name.
// Without a synced informer none is known to be missing. Only a caller who can
// see every namespace may be told the answer.
func (c *ResourceCache) KnownMissingNamespaces(names []string) []string {
	if c == nil || c.Namespaces() == nil || !c.IsKindReady("namespaces") {
		return nil
	}
	var missing []string
	for _, ns := range names {
		if _, err := c.Namespaces().Get(ns); apierrors.IsNotFound(err) {
			missing = append(missing, ns)
		}
	}
	return missing
}
