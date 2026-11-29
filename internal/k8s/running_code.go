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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	toolscache "k8s.io/client-go/tools/cache"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	runningCodeQueueSize          = 64
	runningCodeUnresolvedCap      = 256
	runningCodeMaxJobAge          = 2 * time.Minute
	runningCodeResolveBudget      = 10 * time.Second
	runningCodeUnknownNotResolved = "not_resolved"

	defaultMaxTrackedPods  = 100_000
	defaultMaxTrackedRoots = 20_000
	defaultMaxPendingPods  = 10_000
	defaultMaxLastCohort   = 8
	defaultRootIdleTTL     = 24 * time.Hour

	envDDGitRepoURL   = "DD_GIT_REPOSITORY_URL"
	envDDGitCommitSHA = "DD_GIT_COMMIT_SHA"
)

// RunningCodeTransition describes how a container's running digest set moved.
type RunningCodeTransition string

const (
	RunningCodeTransitionStarted    RunningCodeTransition = "started"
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
	Digest            string            `json:"digest"`
	Image             string            `json:"image,omitempty"`
	Platform          string            `json:"platform,omitempty"`
	Repository        *imagesource.Fact `json:"repository,omitempty"`
	Revision          *imagesource.Fact `json:"revision,omitempty"`
	RevisionCandidate *imagesource.Fact `json:"revisionCandidate,omitempty"`
	Provenance        string            `json:"provenance,omitempty"`
	Unknown           string            `json:"unknown,omitempty"`
	Transition        string            `json:"transition,omitempty"`
}

// RunningCodeSides maps normalized image digests (repo@sha256:...) to resolved
// source sides.
type RunningCodeSides map[string]RunningCodeSide

// RunningCodeJob carries the immutable snapshots and metadata for one running
// container digest transition to be resolved and written asynchronously.
type RunningCodeJob struct {
	Cache          *ResourceCache
	Root           RunningCodeRoot
	Container      string
	OldDigests     []string
	NewDigest      string
	Images         map[string]string
	Snapshots      map[string]*corev1.Pod
	Transition     RunningCodeTransition
	ObservedAt     time.Time
	Binding        *timeline.StoreBinding
	ClusterContext string

	skipResolve bool
}

// RunningCodeResolver resolves source metadata for the digests in a job.
type RunningCodeResolver func(ctx context.Context, job RunningCodeJob) (RunningCodeSides, error)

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
	digest   string
	image    string
	snapshot *corev1.Pod
}

type runningContainerState struct {
	current       map[string]int
	lastCohort    []string
	lastAnnounced string
	images        map[string]string
	snapshots     map[string]*corev1.Pod
}

func newRunningContainerState() *runningContainerState {
	return &runningContainerState{
		current:   make(map[string]int),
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

type runningRootState struct {
	root       RunningCodeRoot
	containers map[string]*runningContainerState
	activePods int
	lastSeen   time.Time
	deleted    bool
}

type trackedPodState struct {
	rootUID    string
	containers map[string]string // container name -> normalized digest
}

type pendingPodEntry struct {
	podUID          types.UID
	rsUID           types.UID
	namespace       string
	fromInitialSync bool
	entries         map[string]runningContainerEntry
}

type runningCodeTracker struct {
	cache          *ResourceCache
	isSynced       func() bool
	binding        *timeline.StoreBinding
	clusterContext string
	now            func() time.Time

	maxTrackedPods  int
	maxTrackedRoots int
	maxPendingPods  int
	maxLastCohort   int
	rootIdleTTL     time.Duration
	resolveBudget   time.Duration

	mu              sync.Mutex
	roots           map[string]*runningRootState
	pods            map[types.UID]trackedPodState
	pendingByRS     map[types.UID]map[types.UID]*pendingPodEntry
	pendingPodRS    map[types.UID]types.UID
	pendingRSCount  atomic.Int32
	rootCapDrops    int64
	podCapDrops     int64
	rootCapLogged   bool
	podCapLogged    bool
	observationTick int

	queue            chan RunningCodeJob
	queueMu          sync.Mutex
	unresolved       []RunningCodeJob
	unresolvedNotify chan struct{}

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
	ctx, cancel := context.WithCancel(context.Background())
	t := &runningCodeTracker{
		cache:            cache,
		isSynced:         isSynced,
		binding:          binding,
		clusterContext:   clusterContext,
		now:              time.Now,
		maxTrackedPods:   defaultMaxTrackedPods,
		maxTrackedRoots:  defaultMaxTrackedRoots,
		maxPendingPods:   defaultMaxPendingPods,
		maxLastCohort:    defaultMaxLastCohort,
		rootIdleTTL:      defaultRootIdleTTL,
		resolveBudget:    runningCodeResolveBudget,
		roots:            make(map[string]*runningRootState),
		pods:             make(map[types.UID]trackedPodState),
		pendingByRS:      make(map[types.UID]map[types.UID]*pendingPodEntry),
		pendingPodRS:     make(map[types.UID]types.UID),
		queue:            make(chan RunningCodeJob, runningCodeQueueSize),
		unresolvedNotify: make(chan struct{}, 1),
		ctx:              ctx,
		cancel:           cancel,
		done:             make(chan struct{}),
	}
	go t.run()
	return t
}

func (t *runningCodeTracker) stop() {
	if t == nil {
		return
	}
	t.stopOnce.Do(func() {
		t.stopped.Store(true)
		t.cancel()
	})
}

func (t *runningCodeTracker) observeChange(_ kubernetes.Interface, change ResourceChange, obj, oldObj any) {
	if t == nil || t.stopped.Load() {
		return
	}
	switch change.Kind {
	case "Pod":
		t.observePod(change.Operation, obj, oldObj)
	case "ReplicaSet":
		// Zero-lock fast path when no Pods are waiting on an unseen ReplicaSet.
		if t.pendingRSCount.Load() == 0 {
			return
		}
		t.observeReplicaSet(change.Operation, obj)
	case "Deployment", "StatefulSet", "DaemonSet":
		if change.Operation == k8score.OpDelete && change.UID != "" {
			t.observeRootDelete(change.UID)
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

func (t *runningCodeTracker) observePod(op string, obj, oldObj any) {
	pod := unwrapPod(obj)
	if pod == nil || pod.UID == "" {
		return
	}

	if op == k8score.OpUpdate {
		if prev := unwrapPod(oldObj); prev != nil && podRunningImageIDsEqual(prev, pod) {
			return
		}
	}

	if !hasTrackedRootOwnerHint(pod) {
		return
	}

	if op == k8score.OpDelete {
		t.handlePodDelete(pod.UID)
		return
	}

	entries := extractRunningContainers(pod)
	if op == k8score.OpAdd && len(entries) == 0 {
		return
	}

	root, pendingRSUID, resolved := t.resolvePodRoot(pod)
	if !resolved {
		if pendingRSUID != "" && len(entries) > 0 {
			t.stashPendingPod(pod.UID, pendingRSUID, pod.Namespace, entries, !t.isSynced())
		} else {
			t.dropPendingPod(pod.UID)
		}
		return
	}

	t.applyPodEntries(pod.UID, root, entries, !t.isSynced())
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
	drained := make([]*pendingPodEntry, 0, len(pending))
	for _, entry := range pending {
		drained = append(drained, entry)
	}
	t.clearPendingRSLocked(rs.UID)
	var jobs []RunningCodeJob
	now := t.now()
	synced := t.isSynced()
	for _, entry := range drained {
		baseline := entry.fromInitialSync || !synced
		jobs = append(jobs, t.applyPodEntriesLocked(entry.podUID, root, entry.entries, baseline, now)...)
	}
	t.mu.Unlock()

	for _, job := range jobs {
		t.enqueueJob(job)
	}
}

func (t *runningCodeTracker) observeRootDelete(uid string) {
	t.mu.Lock()
	if root, ok := t.roots[uid]; ok {
		root.deleted = true
		if root.activePods == 0 {
			delete(t.roots, uid)
		}
	}
	t.mu.Unlock()
}

func (t *runningCodeTracker) stashPendingPod(podUID, rsUID types.UID, namespace string, entries map[string]runningContainerEntry, fromInitialSync bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if prevRS, ok := t.pendingPodRS[podUID]; ok && prevRS != rsUID {
		t.removePendingPodLocked(podUID)
	}
	if _, exists := t.pendingPodRS[podUID]; !exists && len(t.pendingPodRS) >= t.maxPendingPods {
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
		rsUID:           rsUID,
		namespace:       namespace,
		fromInitialSync: fromInitialSync,
		entries:         entries,
	}
	t.pendingPodRS[podUID] = rsUID
	t.pendingRSCount.Store(int32(len(t.pendingByRS)))
}

func (t *runningCodeTracker) dropPendingPod(podUID types.UID) {
	if t.pendingRSCount.Load() == 0 {
		return
	}
	t.mu.Lock()
	t.removePendingPodLocked(podUID)
	t.mu.Unlock()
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
			newDigest = newEntry.digest
		}
		if oldDigest == newDigest {
			if hasNew {
				if cs := root.containers[containerName]; cs != nil {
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
			if newEntry.image != "" {
				cs.images[newDigest] = newEntry.image
			}
			if newEntry.snapshot != nil {
				cs.snapshots[newDigest] = newEntry.snapshot
			}
			cs.lastCohort = nil
		}

		if len(cs.current) == 0 && len(previous) > 0 {
			if len(previous) > t.maxLastCohort {
				previous = previous[:t.maxLastCohort]
			}
			cs.lastCohort = previous
		}

		if !baseline {
			if newDigest != "" && len(previous) > 0 && !slices.Contains(previous, newDigest) {
				jobs = append(jobs, t.buildJobLocked(root.root, containerName, previous, newDigest, RunningCodeTransitionStarted, cs, now))
				cs.lastAnnounced = newDigest
			} else if len(cs.current) == 1 && cs.lastAnnounced != "" && cs.current[cs.lastAnnounced] == 0 {
				var sole string
				for d := range cs.current {
					sole = d
				}
				if sole != cs.lastAnnounced {
					oldList := []string{cs.lastAnnounced}
					jobs = append(jobs, t.buildJobLocked(root.root, containerName, oldList, sole, RunningCodeTransitionRolledBack, cs, now))
					cs.lastAnnounced = sole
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
			nextContainers[c] = e.digest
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
		if len(cs.current) == 0 && len(previous) > 0 {
			if len(previous) > t.maxLastCohort {
				previous = previous[:t.maxLastCohort]
			}
			cs.lastCohort = previous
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

func (t *runningCodeTracker) maybeCleanupRootLocked(root *runningRootState) {
	if root == nil || root.activePods > 0 {
		return
	}
	if root.deleted {
		delete(t.roots, root.root.UID)
		return
	}
	for _, cs := range root.containers {
		if len(cs.lastCohort) > 0 {
			return
		}
	}
	delete(t.roots, root.root.UID)
}

func (t *runningCodeTracker) evictIdleRootsLocked(now time.Time) {
	for uid, root := range t.roots {
		if root.activePods == 0 && now.Sub(root.lastSeen) >= t.rootIdleTTL {
			delete(t.roots, uid)
		}
	}
}

func (t *runningCodeTracker) buildJobLocked(root RunningCodeRoot, container string, oldDigests []string, newDigest string, transition RunningCodeTransition, cs *runningContainerState, now time.Time) RunningCodeJob {
	oldCopy := slices.Clone(oldDigests)
	images := make(map[string]string, len(oldCopy)+1)
	snapshots := make(map[string]*corev1.Pod, len(oldCopy)+1)
	addDigest := func(d string) {
		if img := cs.images[d]; img != "" {
			images[d] = img
		}
		if snap := cs.snapshots[d]; snap != nil {
			snapshots[d] = snap
		}
	}
	for _, d := range oldCopy {
		addDigest(d)
	}
	addDigest(newDigest)

	return RunningCodeJob{
		Cache:          t.cache,
		Root:           root,
		Container:      container,
		OldDigests:     oldCopy,
		NewDigest:      newDigest,
		Images:         images,
		Snapshots:      snapshots,
		Transition:     transition,
		ObservedAt:     now.UTC(),
		Binding:        t.binding,
		ClusterContext: t.clusterContext,
	}
}

func (t *runningCodeTracker) enqueueJob(job RunningCodeJob) {
	if t.stopped.Load() {
		return
	}
	select {
	case t.queue <- job:
		return
	default:
	}

	// Queue is full: do not block the informer callback; still record the row
	// asynchronously with digests only (not_resolved) via the bounded fallback.
	job.skipResolve = true
	job.Snapshots = nil
	t.queueMu.Lock()
	if len(t.unresolved) >= runningCodeUnresolvedCap {
		t.queueMu.Unlock()
		if job.Binding != nil && !job.Binding.Retired() {
			job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonChannelFull, "update", job.ClusterContext)
		}
		return
	}
	t.unresolved = append(t.unresolved, job)
	t.queueMu.Unlock()

	select {
	case t.unresolvedNotify <- struct{}{}:
	default:
	}
}

func (t *runningCodeTracker) popUnresolved() (RunningCodeJob, bool) {
	t.queueMu.Lock()
	defer t.queueMu.Unlock()
	if len(t.unresolved) == 0 {
		return RunningCodeJob{}, false
	}
	job := t.unresolved[0]
	t.unresolved[0] = RunningCodeJob{}
	t.unresolved = t.unresolved[1:]
	if len(t.unresolved) == 0 {
		t.unresolved = nil
	}
	return job, true
}

func (t *runningCodeTracker) run() {
	defer close(t.done)
	for {
		for {
			if t.ctx.Err() != nil {
				return
			}
			job, ok := t.popUnresolved()
			if !ok {
				break
			}
			t.handleJob(job)
		}

		select {
		case <-t.ctx.Done():
			return
		case job := <-t.queue:
			if t.ctx.Err() != nil {
				return
			}
			t.handleJob(job)
		case <-t.unresolvedNotify:
		}
	}
}

func (t *runningCodeTracker) handleJob(job RunningCodeJob) {
	if job.Binding == nil || job.Binding.Retired() {
		return
	}

	var resolved RunningCodeSides
	resolver := getRunningCodeResolver()
	if !job.skipResolve && resolver != nil && t.now().Sub(job.ObservedAt) <= runningCodeMaxJobAge {
		budget := t.resolveBudget
		if budget <= 0 {
			budget = runningCodeResolveBudget
		}
		resolveCtx, cancel := context.WithTimeout(t.ctx, budget)
		sides, err := resolver(resolveCtx, job)
		resolveErr := resolveCtx.Err()
		cancel()

		if t.ctx.Err() != nil {
			return
		}
		if err == nil && resolveErr == nil {
			resolved = sides
		}
	}

	if t.ctx.Err() != nil || job.Binding.Retired() {
		return
	}

	event := buildRunningCodeTimelineEvent(job, resolved)
	store := job.Binding.Store()
	if store == nil {
		job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonStoreDown, "update", job.ClusterContext)
		return
	}
	if err := store.Append(context.Background(), event); err != nil {
		if !job.Binding.Retired() {
			log.Printf("[running-code] failed to record timeline event for %s %s/%s: %v", job.Root.Kind, job.Root.Namespace, job.Root.Name, err)
		}
		job.Binding.RecordDrop(job.Root.Kind, job.Root.Namespace, job.Root.Name, timeline.DropReasonStoreFailed, "update", job.ClusterContext)
		return
	}
	job.Binding.IncrementRecorded(job.Root.Kind)
}

func buildRunningCodeTimelineEvent(job RunningCodeJob, resolved RunningCodeSides) timeline.TimelineEvent {
	sideFor := func(digest string) RunningCodeSide {
		if resolved != nil {
			if side, ok := resolved[digest]; ok {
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
			Unknown: runningCodeUnknownNotResolved,
		}
	}

	oldSides := make([]RunningCodeSide, len(job.OldDigests))
	for i, d := range job.OldDigests {
		oldSides[i] = sideFor(d)
		oldSides[i].Transition = ""
	}
	newSide := sideFor(job.NewDigest)
	newSide.Transition = string(job.Transition)

	summary := formatRunningCodeSummary(job.Container, job.Transition, oldSides, newSide)

	var (
		owner         *timeline.OwnerInfo
		ownerEvidence timeline.OwnerEvidence
		labels        map[string]string
		createdAt     *time.Time
	)
	if rootObj := cachedRootObject(job.Cache, job.Root); rootObj != nil {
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

func shortCommit(side RunningCodeSide) string {
	var rev string
	if side.Revision != nil && side.Revision.Value != "" {
		rev = side.Revision.Value
	} else if side.RevisionCandidate != nil && side.RevisionCandidate.Value != "" {
		rev = side.RevisionCandidate.Value
	}
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

func shortRepoLabel(side RunningCodeSide) string {
	if side.Repository == nil || side.Repository.Value == "" {
		return ""
	}
	u, err := url.Parse(side.Repository.Value)
	if err != nil {
		return side.Repository.Value
	}
	host := strings.ToLower(u.Hostname())
	path := strings.Trim(u.Path, "/")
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

func formatRunningCodeSummary(container string, transition RunningCodeTransition, oldSides []RunningCodeSide, newSide RunningCodeSide) string {
	newCommit := shortCommit(newSide)
	newLabel := newCommit
	if newLabel == "" {
		newLabel = shortDigestLabel(newSide.Digest)
	}

	if transition == RunningCodeTransitionRolledBack {
		if newCommit != "" {
			return fmt.Sprintf("%s: rolled back to %s", container, newCommit)
		}
		return fmt.Sprintf("%s: rolled back to %s (commit unknown)", container, newLabel)
	}

	if len(oldSides) > 1 {
		if newCommit == "" {
			return fmt.Sprintf("%s: %d versions → %s (commit unknown)", container, len(oldSides), newLabel)
		}
		return fmt.Sprintf("%s: %d versions → %s", container, len(oldSides), newLabel)
	}

	if len(oldSides) == 1 {
		oldSide := oldSides[0]
		oldCommit := shortCommit(oldSide)
		oldLabel := oldCommit
		if oldLabel == "" {
			oldLabel = shortDigestLabel(oldSide.Digest)
		}
		if oldCommit == "" && newCommit == "" {
			return fmt.Sprintf("%s: %s → %s (commit unknown)", container, oldLabel, newLabel)
		}
		oldRepo := shortRepoLabel(oldSide)
		newRepo := shortRepoLabel(newSide)
		switch {
		case newRepo != "" && (oldRepo == "" || strings.EqualFold(oldRepo, newRepo)):
			return fmt.Sprintf("%s: %s %s → %s", container, newRepo, oldLabel, newLabel)
		case oldRepo != "" && newRepo != "":
			return fmt.Sprintf("%s: %s %s → %s %s", container, oldRepo, oldLabel, newRepo, newLabel)
		case oldRepo != "":
			return fmt.Sprintf("%s: %s %s → %s", container, oldRepo, oldLabel, newLabel)
		default:
			return fmt.Sprintf("%s: %s → %s", container, oldLabel, newLabel)
		}
	}

	if newCommit == "" {
		return fmt.Sprintf("%s: %s (commit unknown)", container, newLabel)
	}
	return fmt.Sprintf("%s: %s", container, newLabel)
}

func cachedRootObject(cache *ResourceCache, root RunningCodeRoot) any {
	if cache == nil || cache.ResourceCache == nil {
		return nil
	}
	switch root.Kind {
	case "Deployment":
		if lister := cache.Deployments(); lister != nil {
			if obj, err := lister.Deployments(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	case "StatefulSet":
		if lister := cache.StatefulSets(); lister != nil {
			if obj, err := lister.StatefulSets(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	case "DaemonSet":
		if lister := cache.DaemonSets(); lister != nil {
			if obj, err := lister.DaemonSets(root.Namespace).Get(root.Name); err == nil && string(obj.UID) == root.UID {
				return obj
			}
		}
	}
	return nil
}

func (t *runningCodeTracker) resolvePodRoot(pod *corev1.Pod) (root RunningCodeRoot, pendingRSUID types.UID, ok bool) {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.UID == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != "apps" {
		return RunningCodeRoot{}, "", false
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
		}, "", true
	case "ReplicaSet":
		if t.cache == nil || t.cache.ResourceCache == nil || t.cache.ReplicaSets() == nil {
			return RunningCodeRoot{}, owner.UID, false
		}
		rs, err := t.cache.ReplicaSets().ReplicaSets(pod.Namespace).Get(owner.Name)
		if err != nil || rs == nil {
			return RunningCodeRoot{}, owner.UID, false
		}
		if !ControllerMatchesIdentity(owner, "ReplicaSet", rs.Name, "apps", rs.UID) {
			return RunningCodeRoot{}, "", false
		}
		rsOwner := metav1.GetControllerOf(rs)
		if rsOwner == nil || rsOwner.Kind != "Deployment" || rsOwner.UID == "" || resourceid.GroupFromAPIVersion(rsOwner.APIVersion) != "apps" {
			return RunningCodeRoot{}, "", false
		}
		return RunningCodeRoot{
			Group:      "apps",
			Kind:       "Deployment",
			APIVersion: "apps/v1",
			Namespace:  pod.Namespace,
			Name:       rsOwner.Name,
			UID:        string(rsOwner.UID),
		}, "", true
	default:
		return RunningCodeRoot{}, "", false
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

func parseRunningImageDigest(imageID string) (string, bool) {
	repo, digest, ok := imagesource.ParseImageIDDigest(imageID)
	if !ok {
		return "", false
	}
	ref, err := name.NewDigest(repo + "@" + digest)
	if err != nil {
		return "", false
	}
	return ref.Name(), true
}

func extractRunningContainers(pod *corev1.Pod) map[string]runningContainerEntry {
	var out map[string]runningContainerEntry
	if !podHoldsImages(pod) {
		return nil
	}
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		digest, ok := parseRunningImageDigest(status.ImageID)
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
			digest:   digest,
			image:    specImage,
			snapshot: trimPodSnapshot(pod, status.Name, specContainer, found, status),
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
