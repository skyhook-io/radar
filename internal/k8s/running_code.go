package k8s

import (
	"context"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	toolscache "k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/internal/imageid"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	runningCodeQueueSize          = 64
	runningCodeResolveWorkers     = 4
	runningCodeUnresolvedCap      = 4096
	runningCodeMaxJobAge          = 5 * time.Minute
	runningCodeResolveBudget      = 45 * time.Second
	runningCodeBaselineSkewMargin = 30 * time.Second

	defaultMaxTrackedPods        = 100_000
	defaultMaxTrackedRoots       = 20_000
	defaultMaxPendingPods        = 10_000
	defaultMaxLastCohort         = 8
	defaultRootIdleTTL           = 24 * time.Hour
	defaultContainerIdleTTL      = 1 * time.Hour
	defaultRollbackGrace         = 60 * time.Second
	defaultRollbackCheckInterval = 15 * time.Second

	envDDGitRepoURL   = "DD_GIT_REPOSITORY_URL"
	envDDGitCommitSHA = "DD_GIT_COMMIT_SHA"
)

// RunningCodeUnknownNotResolved marks a side whose source was never read.
const RunningCodeUnknownNotResolved = "not_resolved"

// RunningCodeTransition describes how a container's running digest set moved.
// Ordinary changes leave the field empty (omitted on the wire); only
// rolled_back is serialized.
type RunningCodeTransition string

const (
	RunningCodeTransitionStarted    RunningCodeTransition = ""
	RunningCodeTransitionRolledBack RunningCodeTransition = "rolled_back"
)

// RunningCodeRoot identifies the Deployment, StatefulSet, or DaemonSet whose
// running container digests changed.
type RunningCodeRoot struct {
	Group      string
	Kind       string
	APIVersion string
	Namespace  string
	Name       string
	UID        string
}

// RunningCodeSide is the recorded image and source identity for one digest on
// a RunningCodeChanged timeline row.
type RunningCodeSide struct {
	Digest            string            `json:"digest,omitempty"`
	Image             string            `json:"image,omitempty"`
	Repository        *imagesource.Fact `json:"repository,omitempty"`
	Revision          *imagesource.Fact `json:"revision,omitempty"`
	RevisionCandidate *imagesource.Fact `json:"revisionCandidate,omitempty"`
	Provenance        string            `json:"provenance,omitempty"`
	Unknown           string            `json:"unknown,omitempty"`
}

// RunningCodeNewSide is the newValue of a RunningCodeChanged field, combining
// the new image's RunningCodeSide with event-level transition metadata.
// Embedding RunningCodeSide preserves the flat JSON keys and positions.
type RunningCodeNewSide struct {
	RunningCodeSide
	Transition RunningCodeTransition `json:"transition,omitempty"`
	OmittedOld int                   `json:"omittedOld,omitempty"`
	SetBy      *RunningCodeSetter    `json:"setBy,omitempty"`
	// Reconstructed marks a change rebuilt from a Deployment's ReplicaSets
	// rather than observed as its Pods started.
	Reconstructed bool `json:"reconstructed,omitempty"`
	// ApproximateTime marks a rebuilt change whose row time is only the
	// earliest it could have happened, not when it did.
	ApproximateTime bool `json:"approximateTime,omitempty"`
}

// RunningCodeSetter is the field manager that last wrote the container's image
// in the workload's pod template, as the API server recorded it. The manager
// name is recorded as is; naming the tool behind it is the reader's job.
type RunningCodeSetter struct {
	Manager string `json:"manager"`
}

// RunningCodeSides maps normalized image digests (repo@sha256:...) to resolved
// source sides.
type RunningCodeSides map[string]RunningCodeSide

// RunningCodeResolution is the resolver's output for one transition job.
type RunningCodeResolution struct {
	Sides RunningCodeSides
	SetBy *RunningCodeSetter
}

// RunningCodeJob carries the immutable snapshots and metadata for one running
// container digest transition to be resolved and written asynchronously.
type RunningCodeJob struct {
	Cache          *ResourceCache
	Root           RunningCodeRoot
	Container      string
	OldDigests     []string
	OmittedOld     int
	NewDigest      string
	Images         map[string]string
	Snapshots      map[string]*corev1.Pod
	Transition     RunningCodeTransition
	ObservedAt     time.Time
	Binding        *timeline.StoreBinding
	ClusterContext string

	coreCache   *k8score.ResourceCache
	skipResolve bool
}

// RunningCodeResolver resolves source metadata for the digests in a job.
type RunningCodeResolver func(ctx context.Context, job RunningCodeJob) (RunningCodeResolution, error)

var (
	runningCodeResolverMu sync.RWMutex
	runningCodeResolver   RunningCodeResolver
)

// SetRunningCodeResolver registers the process-wide resolver used by running-code
// trackers and returns the previous resolver.
func SetRunningCodeResolver(fn RunningCodeResolver) RunningCodeResolver {
	runningCodeResolverMu.Lock()
	prev := runningCodeResolver
	runningCodeResolver = fn
	runningCodeResolverMu.Unlock()
	return prev
}

func getRunningCodeResolver() RunningCodeResolver {
	runningCodeResolverMu.RLock()
	fn := runningCodeResolver
	runningCodeResolverMu.RUnlock()
	return fn
}

type runningContainerEntry struct {
	digestHash string // "sha256:..." used for cohort membership & comparisons
	digestRef  string // normalized "repo@sha256:..." kept for display & resolver
	image      string
	snapshot   *corev1.Pod
}

type runningContainerState struct {
	current       map[string]int         // digestHash -> active Pod count
	lastCohort    []string               // []digestHash
	lastAnnounced string                 // digestHash
	emptySince    time.Time              // non-zero while len(current) == 0
	fullRefs      map[string]string      // digestHash -> full repo@sha256 ref
	images        map[string]string      // digestHash -> spec image
	snapshots     map[string]*corev1.Pod // digestHash -> trimmed Pod snapshot
}

func newRunningContainerState() *runningContainerState {
	return &runningContainerState{
		current:   make(map[string]int),
		fullRefs:  make(map[string]string),
		images:    make(map[string]string),
		snapshots: make(map[string]*corev1.Pod),
	}
}

func (cs *runningContainerState) pruneMetadata() {
	keep := make(map[string]struct{}, len(cs.current)+len(cs.lastCohort)+1)
	for d := range cs.current {
		keep[d] = struct{}{}
	}
	for _, d := range cs.lastCohort {
		keep[d] = struct{}{}
	}
	if cs.lastAnnounced != "" {
		keep[cs.lastAnnounced] = struct{}{}
	}
	for d := range cs.fullRefs {
		if _, ok := keep[d]; !ok {
			delete(cs.fullRefs, d)
		}
	}
	for d := range cs.images {
		if _, ok := keep[d]; !ok {
			delete(cs.images, d)
		}
	}
	for d := range cs.snapshots {
		if _, ok := keep[d]; !ok {
			delete(cs.snapshots, d)
		}
	}
}

type pendingRollbackKey struct {
	rootUID   string
	container string
}

type pendingRollback struct {
	root      RunningCodeRoot
	container string
	from      string // digestHash (lastAnnounced)
	to        string // digestHash (sole surviving cohort digest)
	since     time.Time
}

type runningRootState struct {
	root       RunningCodeRoot
	containers map[string]*runningContainerState
	activePods int
	lastSeen   time.Time
	deleted    bool
}

type trackedPodState struct {
	rootUID    string
	containers map[string]string // container name -> digestHash ("sha256:...")
}

type pendingPodEntry struct {
	podUID          types.UID
	rsName          string
	rsUID           types.UID
	namespace       string
	fromInitialSync bool
	entries         map[string]runningContainerEntry
}

type runningCodeTrackerOptions struct {
	now                   func() time.Time
	rollbackGrace         time.Duration
	rollbackCheckInterval time.Duration
	containerIdleTTL      time.Duration
}

type runningCodeTracker struct {
	cache          *ResourceCache
	coreCache      atomic.Pointer[k8score.ResourceCache]
	isSynced       func() bool
	binding        *timeline.StoreBinding
	clusterContext string
	now            func() time.Time
	startedAt      time.Time

	maxTrackedPods        int
	maxTrackedRoots       int
	maxPendingPods        int
	maxLastCohort         int
	rootIdleTTL           time.Duration
	containerIdleTTL      time.Duration
	rollbackGrace         time.Duration
	rollbackCheckInterval time.Duration
	resolveBudget         time.Duration
	beforeStashPending    func() // test hook invoked between RS cache lookup and stash

	mu                   sync.Mutex
	roots                map[string]*runningRootState
	pods                 map[types.UID]trackedPodState
	pendingByRS          map[types.UID]map[types.UID]*pendingPodEntry
	pendingPodRS         map[types.UID]types.UID
	pendingRollbacks     map[pendingRollbackKey]*pendingRollback
	pendingRSCount       atomic.Int32
	syncedDrainDone      atomic.Bool
	rsBaselineRescanDone atomic.Bool
	rootCapDrops         int64
	podCapDrops          int64
	rootCapLogged        bool
	podCapLogged         bool
	observationTick      int

	queueMu              sync.Mutex
	queue                []RunningCodeJob
	unresolved           []RunningCodeJob
	unresolvedByWorkload map[string]int
	inFlight             map[string]bool
	activeWorkers        int
	workNotify           chan struct{}

	reconstructStarted  atomic.Bool
	reconstructPassDone atomic.Bool
	reconstructQueue    chan string
	reconstructWG       sync.WaitGroup
	// reconstructCapLogged is only touched by the reconstruction goroutine.
	reconstructCapLogged bool

	ctx      context.Context
	cancel   context.CancelFunc
	stopped  atomic.Bool
	stopOnce sync.Once
	done     chan struct{}
}

func newRunningCodeTracker(cache *ResourceCache, state *connectionCache, binding *timeline.StoreBinding, clusterContext string) *runningCodeTracker {
	isSynced := func() bool {
		return state != nil && state.initialSyncComplete.Load()
	}
	return newRunningCodeTrackerWithDeps(cache, isSynced, binding, clusterContext)
}

func newRunningCodeTrackerWithDeps(cache *ResourceCache, isSynced func() bool, binding *timeline.StoreBinding, clusterContext string) *runningCodeTracker {
	return newRunningCodeTrackerWithOptions(cache, isSynced, binding, clusterContext, runningCodeTrackerOptions{})
}

func newRunningCodeTrackerWithOptions(cache *ResourceCache, isSynced func() bool, binding *timeline.StoreBinding, clusterContext string, opts runningCodeTrackerOptions) *runningCodeTracker {
	nowFn := opts.now
	if nowFn == nil {
		nowFn = time.Now
	}
	rollbackGrace := opts.rollbackGrace
	if rollbackGrace <= 0 {
		rollbackGrace = defaultRollbackGrace
	}
	rollbackCheckInterval := opts.rollbackCheckInterval
	if rollbackCheckInterval <= 0 {
		rollbackCheckInterval = defaultRollbackCheckInterval
	}
	containerIdleTTL := opts.containerIdleTTL
	if containerIdleTTL <= 0 {
		containerIdleTTL = defaultContainerIdleTTL
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &runningCodeTracker{
		cache:                 cache,
		isSynced:              isSynced,
		binding:               binding,
		clusterContext:        clusterContext,
		now:                   nowFn,
		startedAt:             nowFn(),
		maxTrackedPods:        defaultMaxTrackedPods,
		maxTrackedRoots:       defaultMaxTrackedRoots,
		maxPendingPods:        defaultMaxPendingPods,
		maxLastCohort:         defaultMaxLastCohort,
		rootIdleTTL:           defaultRootIdleTTL,
		containerIdleTTL:      containerIdleTTL,
		rollbackGrace:         rollbackGrace,
		rollbackCheckInterval: rollbackCheckInterval,
		resolveBudget:         runningCodeResolveBudget,
		roots:                 make(map[string]*runningRootState),
		pods:                  make(map[types.UID]trackedPodState),
		pendingByRS:           make(map[types.UID]map[types.UID]*pendingPodEntry),
		pendingPodRS:          make(map[types.UID]types.UID),
		pendingRollbacks:      make(map[pendingRollbackKey]*pendingRollback),
		inFlight:              make(map[string]bool),
		unresolvedByWorkload:  make(map[string]int),
		workNotify:            make(chan struct{}, 1),
		reconstructQueue:      make(chan string, runningCodeReconstructQueueSize),
		ctx:                   ctx,
		cancel:                cancel,
		done:                  make(chan struct{}),
	}
	if cache != nil && cache.ResourceCache != nil {
		t.coreCache.Store(cache.ResourceCache)
	}
	go t.run()
	return t
}

func (t *runningCodeTracker) setCoreCache(core *k8score.ResourceCache) {
	if t == nil || core == nil {
		return
	}
	t.coreCache.Store(core)
}

func (t *runningCodeTracker) stop() {
	if t == nil {
		return
	}
	t.stopOnce.Do(func() {
		t.stopped.Store(true)
		t.cancel()
	})
	<-t.done
}

func (t *runningCodeTracker) observeChange(_ kubernetes.Interface, change ResourceChange, obj, oldObj any) {
	if t == nil || t.stopped.Load() {
		return
	}
	switch change.Kind {
	case "Pod":
		t.observePod(change.Operation, obj, oldObj, change.Existing)
	case "ReplicaSet":
		t.maybeRescanBaselineOnReplicaSetSync()
		// Zero-lock fast path when no Pods are waiting on an unseen ReplicaSet.
		if t.pendingRSCount.Load() == 0 {
			return
		}
		t.observeReplicaSet(change.Operation, obj)
	case "Deployment", "StatefulSet", "DaemonSet":
		if change.UID != "" && (change.Operation == k8score.OpDelete || objectHasDeletionTimestamp(obj)) {
			t.observeRootDelete(change.UID)
		}
		if change.Kind == "Deployment" && change.Operation == k8score.OpAdd {
			t.queueDeploymentReconstruction(change.Namespace, change.Name)
		}
	}
}

func unwrapPod(obj any) *corev1.Pod {
	if obj == nil {
		return nil
	}
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	pod, _ := obj.(*corev1.Pod)
	return pod
}

func unwrapReplicaSet(obj any) *appsv1.ReplicaSet {
	if obj == nil {
		return nil
	}
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	rs, _ := obj.(*appsv1.ReplicaSet)
	return rs
}

// isPreStartPod allows for clock skew, except for a Pod that existed when its
// watch began, which needs no such margin.
func (t *runningCodeTracker) isPreStartPod(pod *corev1.Pod, existing bool) bool {
	if pod == nil || pod.CreationTimestamp.IsZero() {
		return false
	}
	if existing && !pod.CreationTimestamp.Time.After(t.startedAt) {
		return true
	}
	return pod.CreationTimestamp.Time.Before(t.startedAt.Add(-runningCodeBaselineSkewMargin))
}

func (t *runningCodeTracker) observePod(op string, obj, oldObj any, existing bool) {
	pod := unwrapPod(obj)
	if pod == nil || pod.UID == "" {
		return
	}

	if op == k8score.OpDelete {
		t.maybeDrainPendingOnSync()
		t.handlePodDelete(pod.UID)
		return
	}

	if op == k8score.OpUpdate {
		if prev := unwrapPod(oldObj); prev != nil {
			if prev.UID != "" && prev.UID != pod.UID {
				t.handlePodDelete(prev.UID)
				op = k8score.OpAdd
			} else if podControllerEqual(prev, pod) && podRunningImageIDsEqual(prev, pod) {
				return
			}
		}
	}

	if !hasTrackedRootOwnerHint(pod) {
		if op == k8score.OpUpdate {
			t.handlePodDelete(pod.UID)
		}
		return
	}

	t.maybeDrainPendingOnSync()

	entries := extractRunningContainers(pod)
	if op == k8score.OpAdd && len(entries) == 0 {
		return
	}

	baseline := !t.isSynced() || (op == k8score.OpAdd && t.isPreStartPod(pod, existing))

	root, pendingRSName, pendingRSUID, resolved := t.resolvePodRoot(pod)
	if !resolved {
		if pendingRSUID != "" && len(entries) > 0 {
			if t.beforeStashPending != nil {
				t.beforeStashPending()
			}
			t.stashPendingPod(pod.UID, pendingRSName, pendingRSUID, pod.Namespace, entries, baseline)
		} else {
			t.handlePodDelete(pod.UID)
		}
		return
	}

	t.applyPodEntries(pod.UID, root, entries, baseline)
}

func (t *runningCodeTracker) observeReplicaSet(op string, obj any) {
	rs := unwrapReplicaSet(obj)
	if rs == nil || rs.UID == "" {
		return
	}

	if op == k8score.OpDelete {
		t.mu.Lock()
		t.clearPendingRSLocked(rs.UID)
		t.mu.Unlock()
		return
	}

	t.mu.Lock()
	pending := t.pendingByRS[rs.UID]
	if len(pending) == 0 {
		t.mu.Unlock()
		return
	}
	rsOwner := metav1.GetControllerOf(rs)
	validDeployment := rsOwner != nil &&
		rsOwner.Kind == "Deployment" &&
		rsOwner.UID != "" &&
		resourceid.GroupFromAPIVersion(rsOwner.APIVersion) == "apps"
	if !validDeployment {
		t.clearPendingRSLocked(rs.UID)
		t.mu.Unlock()
		return
	}
	root := RunningCodeRoot{
		Group:      "apps",
		Kind:       "Deployment",
		APIVersion: "apps/v1",
		Namespace:  rs.Namespace,
		Name:       rsOwner.Name,
		UID:        string(rsOwner.UID),
	}
	jobs := t.drainPendingRSLocked(rs.UID, root)
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) drainPendingRSLocked(rsUID types.UID, root RunningCodeRoot) []RunningCodeJob {
	pending := t.pendingByRS[rsUID]
	if len(pending) == 0 {
		return nil
	}
	drained := make([]*pendingPodEntry, 0, len(pending))
	for _, entry := range pending {
		drained = append(drained, entry)
	}
	t.clearPendingRSLocked(rsUID)
	var jobs []RunningCodeJob
	now := t.now()
	synced := t.isSynced()
	for _, entry := range drained {
		baseline := entry.fromInitialSync || !synced
		jobs = append(jobs, t.applyPodEntriesLocked(entry.podUID, root, entry.entries, baseline, now)...)
	}
	return jobs
}

func (t *runningCodeTracker) observeRootDelete(uid string) {
	t.mu.Lock()
	if root, ok := t.roots[uid]; ok {
		root.deleted = true
		t.clearPendingRollbacksForRootLocked(uid)
		if root.activePods == 0 {
			delete(t.roots, uid)
		}
	}
	t.mu.Unlock()
}

func objectHasDeletionTimestamp(obj any) bool {
	if obj == nil {
		return false
	}
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	m, ok := obj.(metav1.Object)
	return ok && m.GetDeletionTimestamp() != nil
}

func (t *runningCodeTracker) rootIsDeletingLocked(root *runningRootState) bool {
	if root == nil {
		return true
	}
	if root.deleted {
		return true
	}
	if objectHasDeletionTimestamp(cachedRootObject(t.coreCache.Load(), root.root)) {
		root.deleted = true
		return true
	}
	return false
}

func sameMultiArchImagePlatformSibling(core *k8score.ResourceCache, cs *runningContainerState, from, to string) bool {
	if cs == nil || from == "" || to == "" || from == to {
		return false
	}
	imgFrom, imgTo := cs.images[from], cs.images[to]
	if imgFrom == "" || imgFrom != imgTo {
		return false
	}
	// Two child digests under the same digest-pinned index ref are platforms of
	// one immutable image, never a rollback.
	if strings.Contains(imgFrom, "@sha256:") {
		return true
	}
	osA, archA, okA := snapshotNodePlatform(core, cs.snapshots[from])
	osB, archB, okB := snapshotNodePlatform(core, cs.snapshots[to])
	return okA && okB && (osA != osB || archA != archB)
}

func sameMultiArchImagePlatformSiblingOfAny(core *k8score.ResourceCache, cs *runningContainerState, candidates []string, digest string) bool {
	for _, c := range candidates {
		if sameMultiArchImagePlatformSibling(core, cs, c, digest) {
			return true
		}
	}
	return false
}

func snapshotNodePlatform(core *k8score.ResourceCache, pod *corev1.Pod) (osName, arch string, ok bool) {
	if core == nil || core.Nodes() == nil || pod == nil || pod.Spec.NodeName == "" {
		return "", "", false
	}
	node, err := core.Nodes().Get(pod.Spec.NodeName)
	if err != nil || node == nil {
		return "", "", false
	}
	osName = node.Status.NodeInfo.OperatingSystem
	arch = node.Status.NodeInfo.Architecture
	if osName == "" || arch == "" {
		return "", "", false
	}
	return osName, arch, true
}

func (t *runningCodeTracker) stashPendingPod(podUID types.UID, rsName string, rsUID types.UID, namespace string, entries map[string]runningContainerEntry, fromInitialSync bool) {
	var jobs []RunningCodeJob

	t.mu.Lock()
	if prevRS, ok := t.pendingPodRS[podUID]; ok && prevRS != rsUID {
		t.removePendingPodLocked(podUID)
	}
	if _, exists := t.pendingPodRS[podUID]; !exists && len(t.pendingPodRS) >= t.maxPendingPods {
		t.mu.Unlock()
		return
	}
	bucket := t.pendingByRS[rsUID]
	if bucket == nil {
		bucket = make(map[types.UID]*pendingPodEntry)
		t.pendingByRS[rsUID] = bucket
	}
	if prev, ok := bucket[podUID]; ok {
		fromInitialSync = prev.fromInitialSync && fromInitialSync
	}
	bucket[podUID] = &pendingPodEntry{
		podUID:          podUID,
		rsName:          rsName,
		rsUID:           rsUID,
		namespace:       namespace,
		fromInitialSync: fromInitialSync,
		entries:         entries,
	}
	t.pendingPodRS[podUID] = rsUID
	t.pendingRSCount.Store(int32(len(t.pendingByRS)))

	// Re-check the cache while holding t.mu so a ReplicaSet add that ran
	// between resolvePodRoot and stashing is not lost.
	if root, found, validDeployment := t.resolveReplicaSetFromCache(namespace, rsName, rsUID); found {
		if validDeployment {
			jobs = t.drainPendingRSLocked(rsUID, root)
		} else {
			t.clearPendingRSLocked(rsUID)
		}
	}
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) removePendingPodLocked(podUID types.UID) {
	rsUID, ok := t.pendingPodRS[podUID]
	if !ok {
		return
	}
	delete(t.pendingPodRS, podUID)
	if bucket := t.pendingByRS[rsUID]; bucket != nil {
		delete(bucket, podUID)
		if len(bucket) == 0 {
			delete(t.pendingByRS, rsUID)
		}
	}
	t.pendingRSCount.Store(int32(len(t.pendingByRS)))
}

func (t *runningCodeTracker) clearPendingRSLocked(rsUID types.UID) {
	bucket := t.pendingByRS[rsUID]
	if bucket == nil {
		return
	}
	for podUID := range bucket {
		delete(t.pendingPodRS, podUID)
	}
	delete(t.pendingByRS, rsUID)
	t.pendingRSCount.Store(int32(len(t.pendingByRS)))
}

func (t *runningCodeTracker) handlePodDelete(podUID types.UID) {
	t.mu.Lock()
	t.removePendingPodLocked(podUID)
	prev, tracked := t.pods[podUID]
	if !tracked {
		t.mu.Unlock()
		return
	}
	root := t.roots[prev.rootUID]
	if root == nil {
		delete(t.pods, podUID)
		t.mu.Unlock()
		return
	}
	jobs := t.applyPodEntriesLocked(podUID, root.root, nil, !t.isSynced(), t.now())
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) applyPodEntries(podUID types.UID, root RunningCodeRoot, entries map[string]runningContainerEntry, baseline bool) {
	t.mu.Lock()
	t.removePendingPodLocked(podUID)
	jobs := t.applyPodEntriesLocked(podUID, root, entries, baseline, t.now())
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) applyPodEntriesLocked(podUID types.UID, rootRef RunningCodeRoot, entries map[string]runningContainerEntry, baseline bool, now time.Time) []RunningCodeJob {
	t.observationTick++
	if t.observationTick%1024 == 0 {
		t.evictIdleRootsLocked(now)
	}

	prev, existed := t.pods[podUID]
	if !existed && len(entries) == 0 {
		return nil
	}

	// If a Pod somehow switched root UID, detach from the old root first.
	if existed && prev.rootUID != rootRef.UID {
		if oldRoot := t.roots[prev.rootUID]; oldRoot != nil {
			t.detachPodFromRootLocked(podUID, oldRoot, prev, true, now)
		}
		delete(t.pods, podUID)
		prev = trackedPodState{}
		existed = false
	}

	root := t.roots[rootRef.UID]
	if root == nil {
		if len(entries) == 0 {
			delete(t.pods, podUID)
			return nil
		}
		if len(t.roots) >= t.maxTrackedRoots {
			t.evictIdleRootsLocked(now)
			if len(t.roots) >= t.maxTrackedRoots {
				t.rootCapDrops++
				if !t.rootCapLogged {
					t.rootCapLogged = true
					log.Printf("[running-code] tracker reached root cap (%d); ignoring new workloads", t.maxTrackedRoots)
				}
				return nil
			}
		}
		root = &runningRootState{
			root:       rootRef,
			containers: make(map[string]*runningContainerState),
			lastSeen:   now,
		}
		t.roots[rootRef.UID] = root
	} else {
		root.root = rootRef
		root.lastSeen = now
	}

	if !existed {
		if len(t.pods) >= t.maxTrackedPods {
			t.podCapDrops++
			if !t.podCapLogged {
				t.podCapLogged = true
				log.Printf("[running-code] tracker reached pod cap (%d); ignoring new pods", t.maxTrackedPods)
			}
			t.maybeCleanupRootLocked(root)
			return nil
		}
		root.activePods++
	}

	// Collect all affected container names in deterministic order.
	containerSet := make(map[string]struct{}, len(prev.containers)+len(entries))
	for c := range prev.containers {
		containerSet[c] = struct{}{}
	}
	for c := range entries {
		containerSet[c] = struct{}{}
	}
	containers := make([]string, 0, len(containerSet))
	for c := range containerSet {
		containers = append(containers, c)
	}
	slices.Sort(containers)

	var jobs []RunningCodeJob
	for _, containerName := range containers {
		oldDigest := prev.containers[containerName]
		newEntry, hasNew := entries[containerName]
		newDigest := ""
		if hasNew {
			newDigest = newEntry.digestHash
		}
		if oldDigest == newDigest {
			if hasNew {
				if cs := root.containers[containerName]; cs != nil {
					if newEntry.digestRef != "" {
						cs.fullRefs[newDigest] = newEntry.digestRef
					}
					if newEntry.image != "" {
						cs.images[newDigest] = newEntry.image
					}
					if newEntry.snapshot != nil {
						cs.snapshots[newDigest] = newEntry.snapshot
					}
				}
			}
			continue
		}

		cs := root.containers[containerName]
		if cs == nil {
			if newDigest == "" {
				continue
			}
			cs = newRunningContainerState()
			root.containers[containerName] = cs
		}

		var previous []string
		if len(cs.current) > 0 {
			previous = slices.Sorted(maps.Keys(cs.current))
		} else if len(cs.lastCohort) > 0 {
			previous = slices.Clone(cs.lastCohort)
		}

		if oldDigest != "" {
			if n := cs.current[oldDigest]; n <= 1 {
				delete(cs.current, oldDigest)
			} else {
				cs.current[oldDigest] = n - 1
			}
		}
		if newDigest != "" {
			cs.current[newDigest]++
			if newEntry.digestRef != "" {
				cs.fullRefs[newDigest] = newEntry.digestRef
			}
			if newEntry.image != "" {
				cs.images[newDigest] = newEntry.image
			}
			if newEntry.snapshot != nil {
				cs.snapshots[newDigest] = newEntry.snapshot
			}
			cs.lastCohort = nil
			cs.emptySince = time.Time{}
		}

		if len(cs.current) == 0 {
			if cs.emptySince.IsZero() {
				cs.emptySince = now
			}
			if len(previous) > 0 {
				if len(previous) > t.maxLastCohort {
					previous = previous[:t.maxLastCohort]
				}
				cs.lastCohort = previous
			}
		}

		rbKey := pendingRollbackKey{rootUID: root.root.UID, container: containerName}
		pendingRB := t.pendingRollbacks[rbKey]
		reappearedAnnounced := false
		deleting := t.rootIsDeletingLocked(root)
		if pendingRB != nil {
			if deleting || sameMultiArchImagePlatformSibling(t.coreCache.Load(), cs, pendingRB.from, pendingRB.to) {
				delete(t.pendingRollbacks, rbKey)
				pendingRB = nil
			} else {
				matured := !baseline && cs.lastAnnounced == pendingRB.from && now.Sub(pendingRB.since) >= t.rollbackGrace
				if newDigest != "" && newDigest == pendingRB.from {
					delete(t.pendingRollbacks, rbKey)
					if matured {
						rollbackAt := pendingRB.since
						jobs = append(jobs, t.buildJobLocked(root.root, containerName, []string{pendingRB.from}, pendingRB.to, RunningCodeTransitionRolledBack, cs, rollbackAt))
						cs.lastAnnounced = pendingRB.to
					} else {
						reappearedAnnounced = true
					}
					pendingRB = nil
				} else if len(cs.current) != 1 || cs.current[pendingRB.to] == 0 {
					delete(t.pendingRollbacks, rbKey)
					if matured {
						rollbackAt := pendingRB.since
						jobs = append(jobs, t.buildJobLocked(root.root, containerName, []string{pendingRB.from}, pendingRB.to, RunningCodeTransitionRolledBack, cs, rollbackAt))
						cs.lastAnnounced = pendingRB.to
					}
					pendingRB = nil
				}
			}
		}

		if !baseline {
			if newDigest != "" && len(previous) > 0 && !slices.Contains(previous, newDigest) {
				core := t.coreCache.Load()
				sibling := sameMultiArchImagePlatformSiblingOfAny(core, cs, previous, newDigest) ||
					sameMultiArchImagePlatformSibling(core, cs, cs.lastAnnounced, newDigest)
				if !reappearedAnnounced && !sibling {
					delete(t.pendingRollbacks, rbKey)
					jobs = append(jobs, t.buildJobLocked(root.root, containerName, previous, newDigest, RunningCodeTransitionStarted, cs, now))
					cs.lastAnnounced = newDigest
				}
			} else if !deleting && len(cs.current) == 1 && cs.lastAnnounced != "" && cs.current[cs.lastAnnounced] == 0 {
				var sole string
				for d := range cs.current {
					sole = d
				}
				if sole != cs.lastAnnounced && !sameMultiArchImagePlatformSibling(t.coreCache.Load(), cs, cs.lastAnnounced, sole) {
					if pendingRB == nil || pendingRB.from != cs.lastAnnounced || pendingRB.to != sole {
						t.pendingRollbacks[rbKey] = &pendingRollback{
							root:      root.root,
							container: containerName,
							from:      cs.lastAnnounced,
							to:        sole,
							since:     now,
						}
					}
				}
			}
		}

		cs.pruneMetadata()
	}

	if len(entries) == 0 {
		delete(t.pods, podUID)
		if existed && root.activePods > 0 {
			root.activePods--
		}
	} else {
		nextContainers := make(map[string]string, len(entries))
		for c, e := range entries {
			nextContainers[c] = e.digestHash
		}
		t.pods[podUID] = trackedPodState{
			rootUID:    rootRef.UID,
			containers: nextContainers,
		}
	}

	t.maybeCleanupRootLocked(root)
	return jobs
}

func (t *runningCodeTracker) detachPodFromRootLocked(podUID types.UID, root *runningRootState, prev trackedPodState, baseline bool, now time.Time) {
	for containerName, oldDigest := range prev.containers {
		cs := root.containers[containerName]
		if cs == nil {
			continue
		}
		var previous []string
		if len(cs.current) > 0 {
			previous = slices.Sorted(maps.Keys(cs.current))
		}
		if n := cs.current[oldDigest]; n <= 1 {
			delete(cs.current, oldDigest)
		} else {
			cs.current[oldDigest] = n - 1
		}
		if len(cs.current) == 0 {
			if cs.emptySince.IsZero() {
				cs.emptySince = now
			}
			if len(previous) > 0 {
				if len(previous) > t.maxLastCohort {
					previous = previous[:t.maxLastCohort]
				}
				cs.lastCohort = previous
			}
			delete(t.pendingRollbacks, pendingRollbackKey{rootUID: root.root.UID, container: containerName})
		}
		cs.pruneMetadata()
	}
	if root.activePods > 0 {
		root.activePods--
	}
	root.lastSeen = now
	_ = podUID
	_ = baseline
	t.maybeCleanupRootLocked(root)
}

func (t *runningCodeTracker) clearPendingRollbacksForRootLocked(rootUID string) {
	for key := range t.pendingRollbacks {
		if key.rootUID == rootUID {
			delete(t.pendingRollbacks, key)
		}
	}
}

func (t *runningCodeTracker) maybeCleanupRootLocked(root *runningRootState) {
	if root == nil || root.activePods > 0 {
		return
	}
	if root.deleted {
		t.clearPendingRollbacksForRootLocked(root.root.UID)
		delete(t.roots, root.root.UID)
		return
	}
	for _, cs := range root.containers {
		if len(cs.lastCohort) > 0 {
			return
		}
	}
	t.clearPendingRollbacksForRootLocked(root.root.UID)
	delete(t.roots, root.root.UID)
}

func (t *runningCodeTracker) evictIdleRootsLocked(now time.Time) {
	for uid, root := range t.roots {
		if root.activePods == 0 {
			if now.Sub(root.lastSeen) >= t.rootIdleTTL {
				t.clearPendingRollbacksForRootLocked(uid)
				delete(t.roots, uid)
			}
			continue
		}
		hasRunningContainer := false
		for _, cs := range root.containers {
			if len(cs.current) > 0 {
				hasRunningContainer = true
				break
			}
		}
		if !hasRunningContainer {
			continue
		}
		for containerName, cs := range root.containers {
			if len(cs.current) == 0 && !cs.emptySince.IsZero() && now.Sub(cs.emptySince) >= t.containerIdleTTL {
				delete(t.pendingRollbacks, pendingRollbackKey{rootUID: uid, container: containerName})
				delete(root.containers, containerName)
			}
		}
		t.maybeCleanupRootLocked(root)
	}
}

func (t *runningCodeTracker) buildJobLocked(root RunningCodeRoot, container string, oldHashes []string, newHash string, transition RunningCodeTransition, cs *runningContainerState, now time.Time) RunningCodeJob {
	maxOld := t.maxLastCohort
	if maxOld <= 0 {
		maxOld = defaultMaxLastCohort
	}
	sortedOld := slices.Clone(oldHashes)
	slices.Sort(sortedOld)
	omittedOld := 0
	if len(sortedOld) > maxOld {
		omittedOld = len(sortedOld) - maxOld
		sortedOld = sortedOld[:maxOld]
	}

	oldRefs := make([]string, len(sortedOld))
	images := make(map[string]string, len(sortedOld)+1)
	snapshots := make(map[string]*corev1.Pod, len(sortedOld)+1)
	addHash := func(hash string) string {
		ref := cs.fullRefs[hash]
		if ref == "" {
			ref = hash
		}
		if img := cs.images[hash]; img != "" {
			images[ref] = img
		}
		if snap := cs.snapshots[hash]; snap != nil {
			snapshots[ref] = snap
		}
		return ref
	}
	for i, h := range sortedOld {
		oldRefs[i] = addHash(h)
	}
	newRef := addHash(newHash)

	return RunningCodeJob{
		Cache:          t.cache,
		coreCache:      t.coreCache.Load(),
		Root:           root,
		Container:      container,
		OldDigests:     oldRefs,
		OmittedOld:     omittedOld,
		NewDigest:      newRef,
		Images:         images,
		Snapshots:      snapshots,
		Transition:     transition,
		ObservedAt:     now.UTC(),
		Binding:        t.binding,
		ClusterContext: t.clusterContext,
	}
}

func runningCodeWorkloadKey(root RunningCodeRoot) string {
	if root.UID != "" {
		return root.UID
	}
	return root.Kind + "/" + root.Namespace + "/" + root.Name
}

func (t *runningCodeTracker) prepareUnresolvedJob(job RunningCodeJob) RunningCodeJob {
	job.skipResolve = true
	job.Snapshots = nil
	maxOld := t.maxLastCohort
	if maxOld <= 0 {
		maxOld = defaultMaxLastCohort
	}
	if len(job.OldDigests) > maxOld {
		sorted := slices.Clone(job.OldDigests)
		slices.Sort(sorted)
		job.OmittedOld += len(sorted) - maxOld
		job.OldDigests = sorted[:maxOld]
	}
	if len(job.Images) > 0 {
		bounded := make(map[string]string, len(job.OldDigests)+1)
		for _, d := range job.OldDigests {
			if img, ok := job.Images[d]; ok {
				bounded[d] = img
			}
		}
		if img, ok := job.Images[job.NewDigest]; ok {
			bounded[job.NewDigest] = img
		}
		job.Images = bounded
	}
	return job
}

func (t *runningCodeTracker) enqueueJob(job RunningCodeJob) {
	if t.stopped.Load() {
		return
	}
	key := runningCodeWorkloadKey(job.Root)
	var dropped bool

	t.queueMu.Lock()
	// Decide queue vs overflow and append under one lock hold so a later job
	// for the same workload cannot land in t.queue ahead of an earlier job
	// already waiting in t.unresolved.
	if len(t.queue) < runningCodeQueueSize && t.unresolvedByWorkload[key] == 0 {
		t.queue = append(t.queue, job)
		t.queueMu.Unlock()
		select {
		case t.workNotify <- struct{}{}:
		default:
		}
		return
	}

	// Queue is full or this workload already has a pending overflow job: do not
	// block the informer callback; still record the row asynchronously with
	// digests only (not_resolved) via the bounded fallback.
	if len(t.unresolved) >= runningCodeUnresolvedCap {
		dropped = true
	} else {
		t.unresolved = append(t.unresolved, t.prepareUnresolvedJob(job))
		if t.unresolvedByWorkload == nil {
			t.unresolvedByWorkload = make(map[string]int)
		}
		t.unresolvedByWorkload[key]++
	}
	t.queueMu.Unlock()

	if dropped {
		if job.Binding != nil && !job.Binding.Retired() {
			job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonChannelFull, "update", job.ClusterContext)
		}
		return
	}

	select {
	case t.workNotify <- struct{}{}:
	default:
	}
}

func popFirstRunnable(jobs *[]RunningCodeJob, inFlight map[string]bool) (RunningCodeJob, string, bool) {
	s := *jobs
	for i, job := range s {
		key := runningCodeWorkloadKey(job.Root)
		if inFlight[key] {
			continue
		}
		copy(s[i:], s[i+1:])
		s[len(s)-1] = RunningCodeJob{}
		s = s[:len(s)-1]
		if len(s) == 0 {
			s = nil
		}
		*jobs = s
		return job, key, true
	}
	return RunningCodeJob{}, "", false
}

// popRunnableJob selects the next queued job whose workload has no job in
// flight, preserving FIFO order per workload across both queue and overflow
// while bounding total concurrent resolutions to runningCodeResolveWorkers.
func (t *runningCodeTracker) popRunnableJob() (RunningCodeJob, string, bool) {
	t.queueMu.Lock()
	defer t.queueMu.Unlock()
	if t.activeWorkers >= runningCodeResolveWorkers {
		return RunningCodeJob{}, "", false
	}
	if job, key, ok := popFirstRunnable(&t.queue, t.inFlight); ok {
		t.inFlight[key] = true
		t.activeWorkers++
		return job, key, true
	}
	// Any remaining job in t.queue belongs to an in-flight workload, and
	// enqueueJob guarantees no workload ever has a newer job in t.queue ahead
	// of an older job in t.unresolved, so popping from t.unresolved preserves
	// per-workload arrival order.
	if job, key, ok := popFirstRunnable(&t.unresolved, t.inFlight); ok {
		if n := t.unresolvedByWorkload[key] - 1; n <= 0 {
			delete(t.unresolvedByWorkload, key)
		} else {
			t.unresolvedByWorkload[key] = n
		}
		t.inFlight[key] = true
		t.activeWorkers++
		return job, key, true
	}
	return RunningCodeJob{}, "", false
}

func (t *runningCodeTracker) finishWorkloadJob(workloadKey string) {
	t.queueMu.Lock()
	delete(t.inFlight, workloadKey)
	t.activeWorkers--
	t.queueMu.Unlock()
	select {
	case t.workNotify <- struct{}{}:
	default:
	}
}

func (t *runningCodeTracker) run() {
	defer close(t.done)
	// Wait for the ticker goroutine before waiting for reconstruction, because
	// the ticker is what calls maybeStartReconstruction (reconstructWG.Go).
	defer t.reconstructWG.Wait()
	var tickerWG sync.WaitGroup
	tickerWG.Go(t.runTicker)
	defer tickerWG.Wait()
	var workerWG sync.WaitGroup
	defer workerWG.Wait()

	for {
		for {
			if t.ctx.Err() != nil {
				return
			}
			job, workloadKey, ok := t.popRunnableJob()
			if !ok {
				break
			}
			workerWG.Go(func() {
				defer t.finishWorkloadJob(workloadKey)
				t.handleJob(job)
			})
		}

		select {
		case <-t.ctx.Done():
			return
		case <-t.workNotify:
		}
	}
}

func (t *runningCodeTracker) runTicker() {
	ticker := time.NewTicker(t.rollbackCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
			t.maybeRescanBaselineOnReplicaSetSync()
			t.flushPendingReplicaSets()
			t.flushPendingRollbacks()
			t.maybeStartReconstruction()
		}
	}
}

func (t *runningCodeTracker) maybeDrainPendingOnSync() {
	if !t.isSynced() {
		return
	}
	if t.coreCache.Load() == nil {
		return
	}
	t.maybeRescanBaselineOnReplicaSetSync()
	if !t.syncedDrainDone.Load() && t.syncedDrainDone.CompareAndSwap(false, true) {
		t.flushPendingReplicaSets()
	}
}

// maybeRescanBaselineOnReplicaSetSync rebuilds Deployment Pod baselines from
// the Pod informer cache once ReplicaSets finish syncing, so Pods dropped by
// the pending-buffer cap during startup are not silently lost.
func (t *runningCodeTracker) maybeRescanBaselineOnReplicaSetSync() {
	if t.rsBaselineRescanDone.Load() || !t.isSynced() || t.stopped.Load() {
		return
	}
	core := t.coreCache.Load()
	if core == nil {
		return
	}
	if core.ReplicaSets() == nil {
		t.rsBaselineRescanDone.Store(true)
		return
	}
	if synced, known := core.InformerSynced("replicasets"); known && !synced {
		return
	}
	if !t.rsBaselineRescanDone.CompareAndSwap(false, true) {
		return
	}
	if core.Pods() == nil {
		return
	}
	pods, err := core.Pods().List(labels.Everything())
	if err != nil {
		t.rsBaselineRescanDone.Store(false)
		return
	}
	type baselinePod struct {
		pod     *corev1.Pod
		root    RunningCodeRoot
		entries map[string]runningContainerEntry
	}
	var candidates []baselinePod
	for _, pod := range pods {
		if pod == nil || pod.UID == "" {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil || owner.Kind != "ReplicaSet" || owner.UID == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != "apps" {
			continue
		}
		entries := extractRunningContainers(pod)
		if len(entries) == 0 {
			continue
		}
		root, found, validDeployment := t.resolveReplicaSetFromCache(pod.Namespace, owner.Name, owner.UID)
		if !found || !validDeployment {
			continue
		}
		candidates = append(candidates, baselinePod{pod: pod, root: root, entries: entries})
	}
	if len(candidates) == 0 {
		return
	}
	slices.SortFunc(candidates, func(a, b baselinePod) int {
		at, bt := a.pod.CreationTimestamp.Time, b.pod.CreationTimestamp.Time
		if !at.Equal(bt) {
			if at.Before(bt) {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.pod.UID), string(b.pod.UID))
	})
	now := t.now()
	var jobs []RunningCodeJob
	t.mu.Lock()
	for _, c := range candidates {
		if _, exists := t.pods[c.pod.UID]; exists {
			continue
		}
		// Confirm the Pod is still live in the cache and still holds images
		// before adding it so a concurrent delete or terminal phase transition
		// is not resurrected.
		if cur, err := core.Pods().Pods(c.pod.Namespace).Get(c.pod.Name); err != nil || cur == nil || cur.UID != c.pod.UID || !podHoldsImages(cur) {
			continue
		}
		baseline := c.pod.CreationTimestamp.IsZero() || !c.pod.CreationTimestamp.Time.After(t.startedAt)
		if rsUID, ok := t.pendingPodRS[c.pod.UID]; ok {
			if entry := t.pendingByRS[rsUID][c.pod.UID]; entry != nil {
				baseline = entry.fromInitialSync
			}
			t.removePendingPodLocked(c.pod.UID)
		}
		jobs = append(jobs, t.applyPodEntriesLocked(c.pod.UID, c.root, c.entries, baseline, now)...)
	}
	t.mu.Unlock()
	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) flushPendingReplicaSets() {
	if t.stopped.Load() || t.pendingRSCount.Load() == 0 {
		return
	}
	if t.coreCache.Load() == nil {
		return
	}
	type pendingRSRef struct {
		uid       types.UID
		namespace string
		name      string
	}
	t.mu.Lock()
	if len(t.pendingByRS) == 0 {
		t.mu.Unlock()
		return
	}
	refs := make([]pendingRSRef, 0, len(t.pendingByRS))
	for rsUID, bucket := range t.pendingByRS {
		for _, entry := range bucket {
			if entry.rsName != "" {
				refs = append(refs, pendingRSRef{
					uid:       rsUID,
					namespace: entry.namespace,
					name:      entry.rsName,
				})
			}
			break
		}
	}
	slices.SortFunc(refs, func(a, b pendingRSRef) int {
		return strings.Compare(string(a.uid), string(b.uid))
	})
	var jobs []RunningCodeJob
	for _, ref := range refs {
		root, found, validDeployment := t.resolveReplicaSetFromCache(ref.namespace, ref.name, ref.uid)
		if !found {
			continue
		}
		if validDeployment {
			jobs = append(jobs, t.drainPendingRSLocked(ref.uid, root)...)
		} else {
			t.clearPendingRSLocked(ref.uid)
		}
	}
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) flushPendingRollbacks() {
	if t.stopped.Load() {
		return
	}
	t.mu.Lock()
	if len(t.pendingRollbacks) == 0 {
		t.mu.Unlock()
		return
	}
	now := t.now()
	var jobs []RunningCodeJob
	for key, pr := range t.pendingRollbacks {
		root := t.roots[key.rootUID]
		if t.rootIsDeletingLocked(root) {
			delete(t.pendingRollbacks, key)
			continue
		}
		cs := root.containers[key.container]
		if cs == nil || len(cs.current) != 1 || cs.current[pr.to] == 0 || cs.current[pr.from] > 0 || cs.lastAnnounced != pr.from || sameMultiArchImagePlatformSibling(t.coreCache.Load(), cs, pr.from, pr.to) {
			delete(t.pendingRollbacks, key)
			continue
		}
		if now.Sub(pr.since) < t.rollbackGrace {
			continue
		}
		jobs = append(jobs, t.buildJobLocked(root.root, key.container, []string{pr.from}, pr.to, RunningCodeTransitionRolledBack, cs, pr.since))
		cs.lastAnnounced = pr.to
		delete(t.pendingRollbacks, key)
		cs.pruneMetadata()
	}
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) handleJob(job RunningCodeJob) {
	if job.Binding == nil || job.Binding.Retired() {
		return
	}

	var resolved RunningCodeResolution
	resolver := getRunningCodeResolver()
	if !job.skipResolve && resolver != nil && t.now().Sub(job.ObservedAt) <= runningCodeMaxJobAge {
		budget := t.resolveBudget
		if budget <= 0 {
			budget = runningCodeResolveBudget
		}
		resolveCtx, cancel := context.WithTimeout(t.ctx, budget)
		res, err := resolver(resolveCtx, job)
		cancel()

		if t.ctx.Err() != nil {
			return
		}
		// A resolver that ran out of time returns the sides it read; keep them.
		if err == nil {
			resolved = res
		}
	}

	if t.ctx.Err() != nil || job.Binding.Retired() {
		return
	}

	if job.coreCache == nil {
		job.coreCache = t.coreCache.Load()
	}
	event := buildRunningCodeTimelineEvent(job, resolved)
	store := job.Binding.Store()
	if store == nil {
		job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonStoreDown, "update", job.ClusterContext)
		return
	}
	if err := store.Append(t.ctx, event); err != nil {
		if t.ctx.Err() == nil && !job.Binding.Retired() {
			log.Printf("[running-code] failed to record timeline event for %s %s/%s: %v", job.Root.Kind, job.Root.Namespace, job.Root.Name, err)
		}
		job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonStoreFailed, "update", job.ClusterContext)
		return
	}
	job.Binding.IncrementRecorded(job.Root.Kind)
}

func buildRunningCodeTimelineEvent(job RunningCodeJob, resolved RunningCodeResolution) timeline.TimelineEvent {
	sideFor := func(digest string) RunningCodeSide {
		if resolved.Sides != nil {
			if side, ok := resolved.Sides[digest]; ok {
				if side.Digest == "" {
					side.Digest = digest
				}
				if side.Image == "" {
					side.Image = job.Images[digest]
				}
				return side
			}
		}
		return RunningCodeSide{
			Digest:  digest,
			Image:   job.Images[digest],
			Unknown: RunningCodeUnknownNotResolved,
		}
	}

	oldSides := make([]RunningCodeSide, len(job.OldDigests))
	for i, d := range job.OldDigests {
		oldSides[i] = sideFor(d)
	}
	newSide := RunningCodeNewSide{
		RunningCodeSide: sideFor(job.NewDigest),
		Transition:      job.Transition,
		OmittedOld:      job.OmittedOld,
		SetBy:           resolved.SetBy,
	}

	summary := formatRunningCodeSummary(job.Container, job.Transition, oldSides, newSide)

	var (
		owner         *timeline.OwnerInfo
		ownerEvidence timeline.OwnerEvidence
		labels        map[string]string
		createdAt     *time.Time
	)
	if rootObj := cachedRootObject(job.coreCache, job.Root); rootObj != nil {
		if entry, ok := timeline.ExtractTombstoneEntry(rootObj); ok {
			owner = entry.Owner
			ownerEvidence = timeline.OwnerObserved
			labels = entry.Labels
			createdAt = entry.CreatedAt
		}
	}

	return timeline.TimelineEvent{
		ID:             runningCodeEventID(job.Root.UID, job.Container, job.NewDigest, job.ObservedAt),
		Timestamp:      job.ObservedAt,
		Source:         timeline.SourceInformer,
		ClusterContext: job.ClusterContext,
		Kind:           job.Root.Kind,
		APIVersion:     job.Root.APIVersion,
		Namespace:      job.Root.Namespace,
		Name:           job.Root.Name,
		UID:            job.Root.UID,
		CreatedAt:      createdAt,
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        summary,
		Diff: &timeline.DiffInfo{
			Fields: []timeline.FieldChange{{
				Path:     "running." + job.Container,
				OldValue: oldSides,
				NewValue: newSide,
			}},
			Summary: summary,
		},
		Owner:         owner,
		OwnerEvidence: ownerEvidence,
		Labels:        labels,
	}
}

func runningCodeEventID(rootUID, container, newDigest string, observedAt time.Time) string {
	return fmt.Sprintf("running-code/%s/%s/%s/%d", rootUID, container, digestHex12(newDigest), observedAt.UnixNano())
}

func digestHex12(digest string) string {
	_, rest, ok := strings.Cut(digest, "sha256:")
	if !ok {
		rest = digest
	}
	if len(rest) > 12 {
		return rest[:12]
	}
	return rest
}

func shortDigestLabel(digest string) string {
	return "sha256:" + digestHex12(digest)
}

func short7(v string) string {
	if len(v) > 7 {
		return v[:7]
	}
	return v
}

func verifiedRevision(side RunningCodeSide) bool {
	return side.Revision != nil && side.Revision.Value != "" && side.Revision.Suspect == ""
}

// shortCommit is the side's commit only when nothing marks it suspect; a
// suspect commit (one a base image may have set, or one missing its
// repository) reads as unverified instead.
func shortCommit(side RunningCodeSide) string {
	if !verifiedRevision(side) {
		return ""
	}
	return short7(side.Revision.Value)
}

func unverifiedCommitLabel(side RunningCodeSide) string {
	if side.Revision != nil && side.Revision.Value != "" && side.Revision.Suspect != "" {
		return short7(side.Revision.Value) + " (unverified)"
	}
	if side.RevisionCandidate == nil || side.RevisionCandidate.Value == "" {
		return ""
	}
	return "tag " + short7(side.RevisionCandidate.Value) + " (unverified)"
}

// An unverified label already says so, so it needs no second caveat.
func commitUnknownSuffix(side RunningCodeSide) string {
	if unverifiedCommitLabel(side) != "" {
		return ""
	}
	return " (commit unknown)"
}

func runningCodeSideLabel(side RunningCodeSide) string {
	if commit := shortCommit(side); commit != "" {
		return commit
	}
	if label := unverifiedCommitLabel(side); label != "" {
		return label
	}
	return shortDigestLabel(side.Digest)
}

func sameRunningCodeRevision(a, b RunningCodeSide) bool {
	if !verifiedRevision(a) || !verifiedRevision(b) {
		return false
	}
	av := strings.ToLower(a.Revision.Value)
	bv := strings.ToLower(b.Revision.Value)
	return av == bv || strings.HasPrefix(av, bv) || strings.HasPrefix(bv, av)
}

func normalizedRunningCodeRepo(side RunningCodeSide) string {
	if side.Repository == nil || side.Repository.Value == "" {
		return ""
	}
	v := strings.TrimSpace(side.Repository.Value)
	if idx := strings.Index(v, "://"); idx >= 0 {
		v = v[idx+3:]
	}
	v = strings.TrimRight(v, "/")
	v = strings.ToLower(v)
	v = strings.TrimSuffix(v, ".git")
	v = strings.TrimRight(v, "/")
	return v
}

func sameRunningCodeRepo(a, b RunningCodeSide) bool {
	return normalizedRunningCodeRepo(a) == normalizedRunningCodeRepo(b)
}

func sameRunningCodeRepoAndRevision(a, b RunningCodeSide) bool {
	return sameRunningCodeRevision(a, b) && sameRunningCodeRepo(a, b)
}

// shortRepoLabel names no repository a base image may have set: naming it
// beside the commit would read as this workload's source.
func shortRepoLabel(side RunningCodeSide) string {
	if side.Repository == nil || side.Repository.Value == "" || side.Repository.Suspect != "" {
		return ""
	}
	u, err := url.Parse(side.Repository.Value)
	if err != nil {
		return side.Repository.Value
	}
	host := strings.ToLower(u.Hostname())
	path := strings.Trim(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(path), ".git") {
		path = strings.TrimRight(path[:len(path)-4], "/")
	}
	if path == "" {
		return host
	}
	switch host {
	case "github.com", "gitlab.com", "bitbucket.org":
		return path
	default:
		if host != "" {
			return host + "/" + path
		}
		return path
	}
}

func formatRunningCodeSummary(container string, transition RunningCodeTransition, oldSides []RunningCodeSide, newSide RunningCodeNewSide) string {
	ns := newSide.RunningCodeSide
	newCommit := shortCommit(ns)
	newLabel := runningCodeSideLabel(ns)

	if transition == RunningCodeTransitionRolledBack {
		if newCommit != "" {
			if len(oldSides) == 1 && sameRunningCodeRepoAndRevision(oldSides[0], ns) {
				return fmt.Sprintf("%s: rolled back to %s (%s → %s)", container, newCommit, shortDigestLabel(oldSides[0].Digest), shortDigestLabel(ns.Digest))
			}
			if slices.ContainsFunc(oldSides, func(old RunningCodeSide) bool {
				return sameRunningCodeRepoAndRevision(old, ns)
			}) {
				return fmt.Sprintf("%s: rolled back to %s (%s)", container, newCommit, shortDigestLabel(ns.Digest))
			}
			return fmt.Sprintf("%s: rolled back to %s", container, newCommit)
		}
		return fmt.Sprintf("%s: rolled back to %s%s", container, newLabel, commitUnknownSuffix(ns))
	}

	if len(oldSides) > 1 || newSide.OmittedOld > 0 {
		versionCount := fmt.Sprintf("%d versions", len(oldSides))
		if len(oldSides) == 1 {
			versionCount = "1 version"
		}
		if newSide.OmittedOld > 0 {
			versionCount = fmt.Sprintf("%s (+%d more)", versionCount, newSide.OmittedOld)
		}
		if newCommit == "" {
			return fmt.Sprintf("%s: %s → %s%s", container, versionCount, newLabel, commitUnknownSuffix(ns))
		}
		if slices.ContainsFunc(oldSides, func(old RunningCodeSide) bool {
			return sameRunningCodeRepoAndRevision(old, ns)
		}) {
			return fmt.Sprintf("%s: %s → %s (%s)", container, versionCount, newCommit, shortDigestLabel(ns.Digest))
		}
		return fmt.Sprintf("%s: %s → %s", container, versionCount, newLabel)
	}

	if len(oldSides) == 1 {
		oldSide := oldSides[0]
		oldCommit := shortCommit(oldSide)
		oldLabel := runningCodeSideLabel(oldSide)
		if oldCommit == "" && newCommit == "" {
			if oldLabel == newLabel {
				// The same tag re-pushed to a new image: the digests are the change.
				oldLabel += " (" + shortDigestLabel(oldSide.Digest) + ")"
				newLabel += " (" + shortDigestLabel(ns.Digest) + ")"
			}
			return fmt.Sprintf("%s: %s → %s%s", container, oldLabel, newLabel, commitUnknownSuffix(ns))
		}
		oldRepo := shortRepoLabel(oldSide)
		newRepo := shortRepoLabel(ns)
		sameRepo := sameRunningCodeRepo(oldSide, ns)
		if sameRunningCodeRevision(oldSide, ns) && sameRepo {
			if newRepo != "" {
				return fmt.Sprintf("%s: %s %s rebuilt (%s → %s)", container, newRepo, newCommit, shortDigestLabel(oldSide.Digest), shortDigestLabel(ns.Digest))
			}
			return fmt.Sprintf("%s: %s rebuilt (%s → %s)", container, newCommit, shortDigestLabel(oldSide.Digest), shortDigestLabel(ns.Digest))
		}
		switch {
		case newRepo != "" && (oldRepo == "" || sameRepo):
			return fmt.Sprintf("%s: %s %s → %s", container, newRepo, oldLabel, newLabel)
		case oldRepo != "" && newRepo != "":
			if strings.EqualFold(oldRepo, newRepo) {
				return fmt.Sprintf("%s: %s %s → %s %s", container, normalizedRunningCodeRepo(oldSide), oldLabel, normalizedRunningCodeRepo(ns), newLabel)
			}
			return fmt.Sprintf("%s: %s %s → %s %s", container, oldRepo, oldLabel, newRepo, newLabel)
		case oldRepo != "":
			return fmt.Sprintf("%s: %s %s → %s", container, oldRepo, oldLabel, newLabel)
		default:
			return fmt.Sprintf("%s: %s → %s", container, oldLabel, newLabel)
		}
	}

	if newCommit == "" {
		return fmt.Sprintf("%s: %s%s", container, newLabel, commitUnknownSuffix(ns))
	}
	return fmt.Sprintf("%s: %s", container, newLabel)
}

// ClientInterface is the clientset of the connection that built c, with
// Radar's own identity, or nil when there is none.
func (c *ResourceCache) ClientInterface() kubernetes.Interface {
	return c.connection().ClientInterface()
}

func cachedRootObject(core *k8score.ResourceCache, root RunningCodeRoot) any {
	if core == nil {
		return nil
	}
	switch root.Kind {
	case "Deployment":
		if lister := core.Deployments(); lister != nil {
			if obj, err := lister.Deployments(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	case "StatefulSet":
		if lister := core.StatefulSets(); lister != nil {
			if obj, err := lister.StatefulSets(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	case "DaemonSet":
		if lister := core.DaemonSets(); lister != nil {
			if obj, err := lister.DaemonSets(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	}
	return nil
}

func (t *runningCodeTracker) resolveReplicaSetFromCache(namespace, rsName string, rsUID types.UID) (root RunningCodeRoot, found bool, validDeployment bool) {
	core := t.coreCache.Load()
	if core == nil {
		return RunningCodeRoot{}, false, false
	}
	if core.ReplicaSets() == nil || !core.KindCoversNamespace("replicasets", namespace) {
		if t.isSynced() {
			return RunningCodeRoot{}, true, false
		}
		return RunningCodeRoot{}, false, false
	}
	rs, err := core.ReplicaSets().ReplicaSets(namespace).Get(rsName)
	if err != nil || rs == nil {
		return RunningCodeRoot{}, false, false
	}
	if rs.UID != rsUID {
		return RunningCodeRoot{}, true, false
	}
	rsOwner := metav1.GetControllerOf(rs)
	if rsOwner == nil || rsOwner.Kind != "Deployment" || rsOwner.UID == "" || resourceid.GroupFromAPIVersion(rsOwner.APIVersion) != "apps" {
		return RunningCodeRoot{}, true, false
	}
	return RunningCodeRoot{
		Group:      "apps",
		Kind:       "Deployment",
		APIVersion: "apps/v1",
		Namespace:  namespace,
		Name:       rsOwner.Name,
		UID:        string(rsOwner.UID),
	}, true, true
}

func (t *runningCodeTracker) resolvePodRoot(pod *corev1.Pod) (root RunningCodeRoot, pendingRSName string, pendingRSUID types.UID, ok bool) {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.UID == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != "apps" {
		return RunningCodeRoot{}, "", "", false
	}
	switch owner.Kind {
	case "StatefulSet", "DaemonSet":
		return RunningCodeRoot{
			Group:      "apps",
			Kind:       owner.Kind,
			APIVersion: "apps/v1",
			Namespace:  pod.Namespace,
			Name:       owner.Name,
			UID:        string(owner.UID),
		}, "", "", true
	case "ReplicaSet":
		root, found, validDeployment := t.resolveReplicaSetFromCache(pod.Namespace, owner.Name, owner.UID)
		if !found {
			return RunningCodeRoot{}, owner.Name, owner.UID, false
		}
		if !validDeployment {
			return RunningCodeRoot{}, "", "", false
		}
		return root, "", "", true
	default:
		return RunningCodeRoot{}, "", "", false
	}
}

func hasTrackedRootOwnerHint(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.UID == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != "apps" {
		return false
	}
	switch owner.Kind {
	case "ReplicaSet", "StatefulSet", "DaemonSet":
		return true
	default:
		return false
	}
}

func podControllerEqual(a, b *corev1.Pod) bool {
	ca, cb := metav1.GetControllerOf(a), metav1.GetControllerOf(b)
	if ca == nil || cb == nil {
		return ca == cb
	}
	return ca.UID == cb.UID && ca.Kind == cb.Kind && ca.APIVersion == cb.APIVersion && ca.Name == cb.Name
}

// podRunningImageIDsEqual reports whether two observations of a Pod hold the
// same container→digest membership, so the observer can skip the common
// status-only update before taking locks.
func podRunningImageIDsEqual(a, b *corev1.Pod) bool {
	if podHoldsImages(a) != podHoldsImages(b) {
		return false
	}
	if !podHoldsImages(a) {
		return true
	}
	as, bs := a.Status.ContainerStatuses, b.Status.ContainerStatuses
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i].Name != bs[i].Name || as[i].ImageID != bs[i].ImageID {
			return false
		}
	}
	return true
}

// podHoldsImages reports whether a Pod's pulled images still count as running
// for its workload. Membership follows the Pod, not each container's state: a
// crash-looping container keeps its imageID between restarts, and counting
// only Running containers would announce the new version and its rollback on
// every restart.
func podHoldsImages(pod *corev1.Pod) bool {
	return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
}

func parseRunningImageDigest(imageID string) (fullRef, digestHash string, ok bool) {
	repo, digest, ok := imageid.ParsePullable(imageID)
	if !ok {
		return "", "", false
	}
	ref, err := name.NewDigest(repo + "@" + digest)
	if err != nil {
		return "", "", false
	}
	return ref.Name(), ref.DigestStr(), true
}

func extractRunningContainers(pod *corev1.Pod) map[string]runningContainerEntry {
	var out map[string]runningContainerEntry
	if !podHoldsImages(pod) {
		return nil
	}
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		fullRef, digestHash, ok := parseRunningImageDigest(status.ImageID)
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]runningContainerEntry, len(pod.Status.ContainerStatuses))
		}
		specContainer, found := findRegularContainer(pod, status.Name)
		specImage := status.Image
		if found && specContainer.Image != "" {
			specImage = specContainer.Image
		}
		out[status.Name] = runningContainerEntry{
			digestHash: digestHash,
			digestRef:  fullRef,
			image:      specImage,
			snapshot:   trimPodSnapshot(pod, status.Name, specContainer, found, status),
		}
	}
	return out
}

func findRegularContainer(pod *corev1.Pod, name string) (corev1.Container, bool) {
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return c, true
		}
	}
	return corev1.Container{}, false
}

// trimPodSnapshot retains only the fields SourceReader needs for one container,
// dropping other containers (and their DD_GIT_* env) and keeping stored memory
// minimal while decoupling from the informer cache object.
func trimPodSnapshot(pod *corev1.Pod, containerName string, spec corev1.Container, hasSpec bool, status *corev1.ContainerStatus) *corev1.Pod {
	image := status.Image
	var env []corev1.EnvVar
	if hasSpec {
		if spec.Image != "" {
			image = spec.Image
		}
		for _, e := range spec.Env {
			if e.ValueFrom != nil {
				continue
			}
			if e.Name == envDDGitRepoURL || e.Name == envDDGitCommitSHA {
				env = append(env, corev1.EnvVar{Name: e.Name, Value: e.Value})
			}
		}
	}

	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pod.Name,
			Namespace: pod.Namespace,
		},
		Spec: corev1.PodSpec{
			NodeName:         pod.Spec.NodeName,
			ImagePullSecrets: slices.Clone(pod.Spec.ImagePullSecrets),
			Containers: []corev1.Container{{
				Name:  containerName,
				Image: image,
				Env:   env,
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    containerName,
				Image:   status.Image,
				ImageID: status.ImageID,
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{},
				},
			}},
		},
	}
}
