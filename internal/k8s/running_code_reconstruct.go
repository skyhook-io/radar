package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/timeline"
)

const (
	// A Deployment keeps revisionHistoryLimit old ReplicaSets (10 by default);
	// this only bounds a limit set very high.
	runningCodeReconstructMaxRevisions = 32
	runningCodeReconstructQueueSize    = 256
	runningCodeReconstructPageSize     = 1000
	runningCodeReconstructMaxScan      = 100_000
	// The timeline's default range; rows older than it would only sit in a
	// store that keeps no age limit.
	runningCodeReconstructWindow        = 7 * 24 * time.Hour
	runningCodeReconstructPerDeployment = 5
	runningCodeReconstructMaxRows       = 500
	runningCodeReconstructCapacityShare = 20
	deploymentRevisionAnnotation        = "deployment.kubernetes.io/revision"
	runningCodeReconstructedSuffix      = " (from ReplicaSet history)"
	runningCodeApproximateSuffix        = " (from ReplicaSet history, time approximate)"
)

// RunningCodeCachedSource answers a pod template's image from source reads
// already cached, without contacting a registry. It answers false for an image
// that is not pinned by digest or whose digest no read has cached.
type RunningCodeCachedSource func(ctx context.Context, cache *ResourceCache, namespace string, spec *corev1.PodSpec, image string) (RunningCodeSide, bool)

var (
	runningCodeCachedSourceMu sync.RWMutex
	runningCodeCachedSource   RunningCodeCachedSource
)

// SetRunningCodeCachedSource registers the process-wide cached source lookup
// used for code changes rebuilt from ReplicaSets, and returns the previous one.
func SetRunningCodeCachedSource(fn RunningCodeCachedSource) RunningCodeCachedSource {
	runningCodeCachedSourceMu.Lock()
	prev := runningCodeCachedSource
	runningCodeCachedSource = fn
	runningCodeCachedSourceMu.Unlock()
	return prev
}

func getRunningCodeCachedSource() RunningCodeCachedSource {
	runningCodeCachedSourceMu.RLock()
	fn := runningCodeCachedSource
	runningCodeCachedSourceMu.RUnlock()
	return fn
}

type replicaSetRevision struct {
	rs       *appsv1.ReplicaSet
	revision int64
}

// reconstructedImageChange is one container whose image differs between two
// consecutive revisions of a Deployment.
type reconstructedImageChange struct {
	container string
	oldImage  string
	newImage  string
	older     *appsv1.ReplicaSet
	newer     *appsv1.ReplicaSet
	// newerRevision tells apart the rows of a ReplicaSet reused more than once.
	newerRevision int64
	// at is when the change happened, or with approximate only the earliest
	// it can have.
	at          time.Time
	approximate bool
}

// deploymentRevisions returns the ReplicaSets the Deployment controls, oldest
// revision first, keeping the newest runningCodeReconstructMaxRevisions.
func deploymentRevisions(dep *appsv1.Deployment, replicaSets []*appsv1.ReplicaSet) []replicaSetRevision {
	var out []replicaSetRevision
	for _, rs := range replicaSets {
		owner := metav1.GetControllerOf(rs)
		if owner == nil || owner.Kind != "Deployment" || owner.UID != dep.UID || rs.Namespace != dep.Namespace {
			continue
		}
		rev, err := strconv.ParseInt(rs.Annotations[deploymentRevisionAnnotation], 10, 64)
		if err != nil || rev <= 0 {
			continue
		}
		out = append(out, replicaSetRevision{rs: rs, revision: rev})
	}
	slices.SortFunc(out, func(a, b replicaSetRevision) int {
		return int(min(max(a.revision-b.revision, -1), 1))
	})
	if len(out) > runningCodeReconstructMaxRevisions {
		out = out[len(out)-runningCodeReconstructMaxRevisions:]
	}
	return out
}

// reconstructedImageChanges pairs consecutive revisions and reports each
// container whose image changed between them. A pair is skipped when its
// order is not what the ReplicaSets say:
//   - a missing revision between them (the change went through another one)
//   - an older ReplicaSet that still has replicas: the rollout is not over,
//     and the running-code tracker records it as the new Pods start
//
// A newer ReplicaSet that a rollback reused (it carries a revision history,
// or was created before the older one) keeps its first creation time, which
// says nothing about when the rollback happened. Its change is kept as
// approximate, timed at the later of the two creation times: the rollback
// came after the older revision's ReplicaSet existed (it is the revision
// being rolled back from) and after the newer one did, and nothing recorded
// narrows it further.
func reconstructedImageChanges(revs []replicaSetRevision) []reconstructedImageChange {
	var out []reconstructedImageChange
	for i := 1; i < len(revs); i++ {
		older, newer := revs[i-1], revs[i]
		if newer.revision != older.revision+1 {
			continue
		}
		_, reused := newer.rs.Annotations[deploymentRevisionHistoryAnnotation]
		reused = reused || newer.rs.CreationTimestamp.Before(&older.rs.CreationTimestamp)
		at := newer.rs.CreationTimestamp.Time
		if reused && older.rs.CreationTimestamp.After(at) {
			at = older.rs.CreationTimestamp.Time
		}
		if (older.rs.Spec.Replicas != nil && *older.rs.Spec.Replicas > 0) || older.rs.Status.Replicas > 0 {
			continue
		}
		// Skip the latest revision when it has never had a ready or available
		// replica (for example a typo image stuck pulling or a scaled-to-zero
		// Deployment). Superseded earlier revisions are normally at zero.
		if i == len(revs)-1 && newer.rs.Status.ReadyReplicas == 0 && newer.rs.Status.AvailableReplicas == 0 {
			continue
		}
		oldImages := make(map[string]string, len(older.rs.Spec.Template.Spec.Containers))
		for _, c := range older.rs.Spec.Template.Spec.Containers {
			oldImages[c.Name] = c.Image
		}
		for _, c := range newer.rs.Spec.Template.Spec.Containers {
			oldImage, ok := oldImages[c.Name]
			if !ok || oldImage == "" || c.Image == "" || oldImage == c.Image {
				continue
			}
			out = append(out, reconstructedImageChange{
				container:     c.Name,
				oldImage:      oldImage,
				newImage:      c.Image,
				older:         older.rs,
				newer:         newer.rs,
				newerRevision: newer.revision,
				at:            at,
				approximate:   reused,
			})
		}
	}
	slices.SortStableFunc(out, func(a, b reconstructedImageChange) int {
		return strings.Compare(a.container, b.container)
	})
	return out
}

func reconstructedChangeKey(container, oldImage, newImage string) string {
	return container + "\x00" + oldImage + "\x00" + newImage
}

// maybeStartReconstruction starts the one pass over every cached Deployment
// once the cache has synced. It runs on its own goroutine so the pass never
// holds up recording live changes.
func (t *runningCodeTracker) maybeStartReconstruction() {
	if t.reconstructStarted.Load() || !t.isSynced() || t.coreCache.Load() == nil {
		return
	}
	// Wait until the timeline store is attached rather than burning the startup
	// pass while the store is still initializing.
	if t.binding == nil || t.binding.Retired() || t.binding.Store() == nil {
		return
	}
	// ReplicaSets sync in the background after the initial sync; a pass that ran
	// before them would find no history and never run again.
	for _, key := range []string{"deployments", "replicasets"} {
		if synced, known := t.coreCache.Load().InformerSynced(key); known && !synced {
			return
		}
	}
	if !t.reconstructStarted.CompareAndSwap(false, true) {
		return
	}
	t.reconstructWG.Go(t.reconstructLoop)
}

// queueDeploymentReconstruction asks for one Deployment that appeared after
// the startup pass. It never blocks the informer callback; a full queue drops
// the request.
func (t *runningCodeTracker) queueDeploymentReconstruction(namespace, name string) {
	if !t.reconstructPassDone.Load() || namespace == "" || name == "" {
		return
	}
	select {
	case t.reconstructQueue <- namespace + "/" + name:
	default:
	}
}

func (t *runningCodeTracker) reconstructLoop() {
	core := t.coreCache.Load()
	if core == nil || core.Deployments() == nil || core.ReplicaSets() == nil {
		t.reconstructPassDone.Store(true)
		return
	}
	deployments, err := core.Deployments().List(labels.Everything())
	if err == nil {
		replicaSets, _ := core.ReplicaSets().List(labels.Everything())
		byOwner := make(map[string][]*appsv1.ReplicaSet)
		for _, rs := range replicaSets {
			if owner := metav1.GetControllerOf(rs); owner != nil && owner.Kind == "Deployment" {
				byOwner[string(owner.UID)] = append(byOwner[string(owner.UID)], rs)
			}
		}
		slices.SortFunc(deployments, func(a, b *appsv1.Deployment) int {
			return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
		})
		if len(deployments) > t.maxTrackedRoots {
			log.Printf("[running-code] rebuilding history for the first %d of %d Deployments", t.maxTrackedRoots, len(deployments))
			deployments = deployments[:t.maxTrackedRoots]
		}
		t.reconstructDeployments(deployments, byOwner, timeline.QueryOptions{})
	}
	t.reconstructPassDone.Store(true)

	for {
		select {
		case <-t.ctx.Done():
			return
		case key := <-t.reconstructQueue:
			namespace, name, _ := strings.Cut(key, "/")
			dep, err := core.Deployments().Deployments(namespace).Get(name)
			if err != nil || dep == nil {
				continue
			}
			replicaSets, err := core.ReplicaSets().ReplicaSets(namespace).List(labels.Everything())
			if err != nil {
				continue
			}
			t.reconstructDeployments([]*appsv1.Deployment{dep}, map[string][]*appsv1.ReplicaSet{string(dep.UID): replicaSets},
				timeline.QueryOptions{Namespaces: []string{namespace}, Names: []string{name}})
		}
	}
}

// reconstructBounds is how far back rebuilt rows may go and how many one run
// may write. A store that drops rows by age sets the window; one that keeps a
// fixed number of rows (memory) gets the 7 days the timeline shows by
// default, and a cap of a small share of its capacity, so old ReplicaSets
// cannot push recent live rows out of the ring.
func (t *runningCodeTracker) reconstructBounds(store timeline.EventStore) (since time.Time, maxRows int) {
	var retentionAge time.Duration
	var maxEvents int
	if cfg, ok := store.(timeline.RetentionConfig); ok {
		retentionAge, maxEvents = cfg.RetentionConfig()
	} else {
		stats := store.Stats()
		retentionAge, maxEvents = stats.RetentionAge, stats.MaxEvents
	}
	if retentionAge > 0 {
		since = t.now().Add(-retentionAge)
	} else {
		since = t.now().Add(-runningCodeReconstructWindow)
	}
	maxRows = runningCodeReconstructMaxRows
	if maxEvents > 0 {
		maxRows = min(maxRows, max(1, maxEvents/runningCodeReconstructCapacityShare))
	}
	return since, maxRows
}

type pendingReconstructedChange struct {
	dep    *appsv1.Deployment
	change reconstructedImageChange
}

// reconstructDeployments writes the rebuilt changes for the Deployments: the
// newest few per Deployment within the window, minus those the store already
// holds, and at most the run's cap of them, newest first.
func (t *runningCodeTracker) reconstructDeployments(deployments []*appsv1.Deployment, byOwner map[string][]*appsv1.ReplicaSet, scope timeline.QueryOptions) {
	if t.binding == nil || t.binding.Retired() {
		return
	}
	store := t.binding.Store()
	if store == nil {
		return
	}

	type depCandidates struct {
		dep     *appsv1.Deployment
		changes []reconstructedImageChange
	}
	var candidates []depCandidates
	for _, dep := range deployments {
		if dep == nil || dep.UID == "" {
			continue
		}
		changes := reconstructedImageChanges(deploymentRevisions(dep, byOwner[string(dep.UID)]))
		changes = slices.DeleteFunc(changes, func(c reconstructedImageChange) bool {
			return c.at.IsZero()
		})
		if len(changes) > 0 {
			candidates = append(candidates, depCandidates{dep: dep, changes: changes})
		}
	}
	if len(candidates) == 0 {
		return
	}

	since, maxRows := t.reconstructBounds(store)

	var pending []pendingReconstructedChange
	for _, c := range candidates {
		changes := slices.DeleteFunc(c.changes, func(ch reconstructedImageChange) bool {
			return ch.at.Before(since)
		})
		slices.SortStableFunc(changes, func(a, b reconstructedImageChange) int {
			return b.at.Compare(a.at)
		})
		if len(changes) > runningCodeReconstructPerDeployment {
			changes = changes[:runningCodeReconstructPerDeployment]
		}
		for _, change := range changes {
			pending = append(pending, pendingReconstructedChange{dep: c.dep, change: change})
		}
	}
	if len(pending) == 0 {
		return
	}

	recorded, ok := t.recordedImageChanges(store, scope, since)
	if !ok {
		return
	}
	pending = slices.DeleteFunc(pending, func(p pendingReconstructedChange) bool {
		return recorded[string(p.dep.UID)][reconstructedChangeKey(p.change.container, p.change.oldImage, p.change.newImage)]
	})
	slices.SortStableFunc(pending, func(a, b pendingReconstructedChange) int {
		return b.change.at.Compare(a.change.at)
	})
	if len(pending) > maxRows {
		if !t.reconstructCapLogged {
			t.reconstructCapLogged = true
			log.Printf("[running-code] rebuilt %d of %d code changes from ReplicaSet history; the rest are older", maxRows, len(pending))
		}
		pending = pending[:maxRows]
	}
	// Oldest first, so the rows' arrival order follows their time.
	slices.Reverse(pending)
	for _, p := range pending {
		if t.ctx.Err() != nil || t.binding.Retired() {
			return
		}
		event := t.buildReconstructedEvent(p.dep, p.change)
		if err := store.Append(t.ctx, event); err != nil {
			if t.ctx.Err() == nil && !t.binding.Retired() {
				log.Printf("[running-code] failed to record rebuilt change for Deployment %s/%s: %v", p.dep.Namespace, p.dep.Name, err)
			}
			t.binding.RecordDrop("Deployment", p.dep.Namespace, p.dep.Name, timeline.DropReasonStoreFailed, "update", t.clusterContext)
			return
		}
		t.binding.IncrementRecorded("Deployment")
	}
}

// recordedImageChanges reads, in arrival-order pages, every RunningCodeChanged
// Deployment row since the window opened, live or rebuilt, and indexes their
// changes by workload UID as container/old image/new image keys. A live row is
// stamped after its ReplicaSet was created, so rows before the window cannot
// cover a change inside it. It answers false when it could not read them all,
// so the caller writes nothing rather than risk a duplicate.
func (t *runningCodeTracker) recordedImageChanges(store timeline.EventStore, scope timeline.QueryOptions, since time.Time) (map[string]map[string]bool, bool) {
	opts := scope
	opts.ClusterContext = t.clusterContext
	opts.Kinds = []string{"Deployment"}
	opts.Reasons = []string{timeline.ReasonRunningCodeChanged}
	opts.IncludeManaged = true
	opts.Since = since
	opts.SeqPaging = true
	opts.Limit = runningCodeReconstructPageSize

	out := make(map[string]map[string]bool)
	for scanned := 0; ; {
		if t.ctx.Err() != nil {
			return nil, false
		}
		events, err := store.Query(t.ctx, opts)
		if err != nil {
			return nil, false
		}
		for _, event := range events {
			opts.SinceSeq = max(opts.SinceSeq, event.Seq)
			indexRecordedImageChanges(out, event)
		}
		scanned += len(events)
		if len(events) < runningCodeReconstructPageSize {
			return out, true
		}
		if scanned >= runningCodeReconstructMaxScan {
			log.Printf("[running-code] not rebuilding history: more than %d code-change rows to check against", runningCodeReconstructMaxScan)
			return nil, false
		}
	}
}

func indexRecordedImageChanges(out map[string]map[string]bool, event timeline.TimelineEvent) {
	if event.UID == "" || event.Diff == nil {
		return
	}
	for _, field := range event.Diff.Fields {
		container, ok := strings.CutPrefix(field.Path, "running.")
		if !ok {
			continue
		}
		var newSide RunningCodeNewSide
		if !remarshal(field.NewValue, &newSide) || newSide.Image == "" {
			continue
		}
		var oldSides []RunningCodeSide
		if !remarshal(field.OldValue, &oldSides) {
			continue
		}
		for _, old := range oldSides {
			if old.Image == "" {
				continue
			}
			if out[event.UID] == nil {
				out[event.UID] = make(map[string]bool)
			}
			out[event.UID][reconstructedChangeKey(container, old.Image, newSide.Image)] = true
		}
	}
}

// remarshal reads a diff value the same way whether the store kept the Go
// value (memory) or decoded JSON (SQLite, Postgres).
func remarshal(in, out any) bool {
	if in == nil {
		return false
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func (t *runningCodeTracker) reconstructedSide(dep *appsv1.Deployment, rs *appsv1.ReplicaSet, image string) RunningCodeSide {
	side := RunningCodeSide{Image: image, Unknown: RunningCodeUnknownNotResolved}
	ref, err := name.ParseReference(image)
	if err != nil {
		return side
	}
	digest, ok := ref.(name.Digest)
	if !ok {
		return side
	}
	side.Digest = digest.Name()
	if lookup := getRunningCodeCachedSource(); lookup != nil {
		ctx, cancel := context.WithTimeout(t.ctx, 5*time.Second)
		cached, ok := lookup(ctx, t.cache, dep.Namespace, &rs.Spec.Template.Spec, image)
		cancel()
		if ok {
			cached.Digest = side.Digest
			cached.Image = image
			return cached
		}
	}
	return side
}

func (t *runningCodeTracker) buildReconstructedEvent(dep *appsv1.Deployment, change reconstructedImageChange) timeline.TimelineEvent {
	oldSide := t.reconstructedSide(dep, change.older, change.oldImage)
	newSide := RunningCodeNewSide{
		RunningCodeSide: t.reconstructedSide(dep, change.newer, change.newImage),
		Reconstructed:   true,
		ApproximateTime: change.approximate,
	}

	summary := formatReconstructedSummary(change.container, oldSide, newSide)
	id := fmt.Sprintf("running-code/replicaset/%s/%s/%s", dep.UID, change.container, change.newer.UID)
	if change.approximate {
		id = fmt.Sprintf("%s/%d", id, change.newerRevision)
	}

	var (
		owner         *timeline.OwnerInfo
		ownerEvidence timeline.OwnerEvidence
		rowLabels     map[string]string
		createdAt     *time.Time
	)
	if entry, ok := timeline.ExtractTombstoneEntry(dep); ok {
		owner = entry.Owner
		ownerEvidence = timeline.OwnerObserved
		rowLabels = entry.Labels
		createdAt = entry.CreatedAt
	}

	return timeline.TimelineEvent{
		ID:             id,
		Timestamp:      change.at.UTC(),
		Source:         timeline.SourceHistorical,
		ClusterContext: t.clusterContext,
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      dep.Namespace,
		Name:           dep.Name,
		UID:            string(dep.UID),
		CreatedAt:      createdAt,
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        summary,
		Diff: &timeline.DiffInfo{
			Fields: []timeline.FieldChange{{
				Path:     "running." + change.container,
				OldValue: []RunningCodeSide{oldSide},
				NewValue: newSide,
			}},
			Summary: summary,
		},
		Owner:         owner,
		OwnerEvidence: ownerEvidence,
		Labels:        rowLabels,
	}
}

func reconstructedSideLabel(side RunningCodeSide) string {
	if commit := shortCommit(side); commit != "" {
		return commit
	}
	if label := unverifiedCommitLabel(side); label != "" {
		return label
	}
	if side.Digest != "" {
		return shortDigestLabel(side.Digest)
	}
	if tag := imageTagOf(side.Image); tag != "" {
		return tag
	}
	return side.Image
}

func imageTagOf(image string) string {
	ref, err := name.ParseReference(image)
	if err != nil {
		return ""
	}
	if tag, ok := ref.(name.Tag); ok && strings.Contains(image, ":"+tag.TagStr()) {
		return tag.TagStr()
	}
	return ""
}

func formatReconstructedSummary(container string, oldSide RunningCodeSide, newSide RunningCodeNewSide) string {
	oldLabel, newLabel := reconstructedSideLabel(oldSide), reconstructedSideLabel(newSide.RunningCodeSide)
	if oldLabel == newLabel {
		oldLabel, newLabel = oldSide.Image, newSide.Image
	}
	suffix := runningCodeReconstructedSuffix
	if newSide.ApproximateTime {
		suffix = runningCodeApproximateSuffix
	}
	return fmt.Sprintf("%s: %s → %s%s", container, oldLabel, newLabel, suffix)
}

// RunningCodeReconstructed reports whether a RunningCodeChanged row was rebuilt
// from ReplicaSet history rather than observed live on Pods.
func RunningCodeReconstructed(e timeline.TimelineEvent) bool {
	if e.Reason != timeline.ReasonRunningCodeChanged {
		return false
	}
	if e.Source == timeline.SourceHistorical {
		return true
	}
	if e.Diff == nil {
		return false
	}
	for _, field := range e.Diff.Fields {
		if !strings.HasPrefix(field.Path, "running.") {
			continue
		}
		var side struct {
			Reconstructed bool `json:"reconstructed"`
		}
		if remarshal(field.NewValue, &side) && side.Reconstructed {
			return true
		}
	}
	return false
}

// RunningCodeTimeApproximate reports whether a RunningCodeChanged row's time
// is only a lower bound: a change rebuilt from a ReplicaSet a rollback reused.
func RunningCodeTimeApproximate(e timeline.TimelineEvent) bool {
	if e.Reason != timeline.ReasonRunningCodeChanged || e.Diff == nil {
		return false
	}
	for _, field := range e.Diff.Fields {
		if !strings.HasPrefix(field.Path, "running.") {
			continue
		}
		var side struct {
			ApproximateTime bool `json:"approximateTime"`
		}
		if remarshal(field.NewValue, &side) && side.ApproximateTime {
			return true
		}
	}
	return false
}
