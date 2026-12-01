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
	runningCodeReconstructRowScan      = 500
	deploymentRevisionAnnotation       = "deployment.kubernetes.io/revision"
	runningCodeReconstructedSuffix     = " (from ReplicaSet history)"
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
// change time or its order is not what the ReplicaSets say:
//   - a missing revision between them (the change went through another one)
//   - a newer ReplicaSet created before the older one: a rollback renumbers
//     the ReplicaSet it returns to, which keeps its first creation time
//   - an older ReplicaSet that still has replicas: the rollout is not over,
//     and the running-code tracker records it as the new Pods start
func reconstructedImageChanges(revs []replicaSetRevision) []reconstructedImageChange {
	var out []reconstructedImageChange
	for i := 1; i < len(revs); i++ {
		older, newer := revs[i-1], revs[i]
		if newer.revision != older.revision+1 {
			continue
		}
		if newer.rs.CreationTimestamp.Before(&older.rs.CreationTimestamp) {
			continue
		}
		if (older.rs.Spec.Replicas != nil && *older.rs.Spec.Replicas > 0) || older.rs.Status.Replicas > 0 {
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
				container: c.Name,
				oldImage:  oldImage,
				newImage:  c.Image,
				older:     older.rs,
				newer:     newer.rs,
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
	// ReplicaSets sync in the background after the initial sync; a pass that ran
	// before them would find no history and never run again.
	for _, kind := range []string{"Deployment", "ReplicaSet"} {
		if synced, known := t.coreCache.Load().InformerSynced(kind); known && !synced {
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
	cutoff := t.reconstructCutoff()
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
		for _, dep := range deployments {
			if t.ctx.Err() != nil {
				return
			}
			t.reconstructDeployment(dep, byOwner[string(dep.UID)], cutoff)
		}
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
			t.reconstructDeployment(dep, replicaSets, t.reconstructCutoff())
		}
	}
}

// reconstructCutoff is the oldest time a rebuilt row may carry: a row the
// store would already have dropped for age would only be written again.
func (t *runningCodeTracker) reconstructCutoff() time.Time {
	if t.binding == nil {
		return time.Time{}
	}
	store := t.binding.Store()
	if store == nil {
		return time.Time{}
	}
	if age := store.Stats().RetentionAge; age > 0 {
		return t.now().Add(-age)
	}
	return time.Time{}
}

func (t *runningCodeTracker) reconstructDeployment(dep *appsv1.Deployment, replicaSets []*appsv1.ReplicaSet, cutoff time.Time) {
	if dep == nil || dep.UID == "" || t.binding == nil || t.binding.Retired() {
		return
	}
	changes := reconstructedImageChanges(deploymentRevisions(dep, replicaSets))
	if len(changes) == 0 {
		return
	}
	store := t.binding.Store()
	if store == nil {
		return
	}
	recorded, ok := t.recordedImageChanges(store, dep)
	if !ok {
		return
	}
	for _, change := range changes {
		if t.ctx.Err() != nil || t.binding.Retired() {
			return
		}
		at := change.newer.CreationTimestamp.Time
		if at.IsZero() || (!cutoff.IsZero() && at.Before(cutoff)) {
			continue
		}
		if recorded[reconstructedChangeKey(change.container, change.oldImage, change.newImage)] {
			continue
		}
		event := t.buildReconstructedEvent(dep, change)
		if err := store.Append(context.Background(), event); err != nil {
			if !t.binding.Retired() {
				log.Printf("[running-code] failed to record rebuilt change for Deployment %s/%s: %v", dep.Namespace, dep.Name, err)
			}
			t.binding.RecordDrop("Deployment", dep.Namespace, dep.Name, timeline.DropReasonStoreFailed, "update", t.clusterContext)
			return
		}
		t.binding.IncrementRecorded("Deployment")
	}
}

// recordedImageChanges lists the image changes the store already holds for
// the Deployment, live or rebuilt, as container/old image/new image keys.
func (t *runningCodeTracker) recordedImageChanges(store timeline.EventStore, dep *appsv1.Deployment) (map[string]bool, bool) {
	events, err := store.Query(context.Background(), timeline.QueryOptions{
		ClusterContext: t.clusterContext,
		Kinds:          []string{"Deployment"},
		Namespaces:     []string{dep.Namespace},
		Names:          []string{dep.Name},
		Reasons:        []string{timeline.ReasonRunningCodeChanged},
		IncludeManaged: true,
		Limit:          runningCodeReconstructRowScan,
	})
	if err != nil {
		return nil, false
	}
	out := make(map[string]bool)
	for _, event := range events {
		if event.UID != string(dep.UID) || event.Diff == nil {
			continue
		}
		for _, field := range event.Diff.Fields {
			container, ok := strings.CutPrefix(field.Path, "running.")
			if !ok {
				continue
			}
			var newSide RunningCodeSide
			if !remarshal(field.NewValue, &newSide) || newSide.Image == "" {
				continue
			}
			var oldSides []RunningCodeSide
			if !remarshal(field.OldValue, &oldSides) {
				continue
			}
			for _, old := range oldSides {
				if old.Image != "" {
					out[reconstructedChangeKey(container, old.Image, newSide.Image)] = true
				}
			}
		}
	}
	return out, true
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
	newSide := t.reconstructedSide(dep, change.newer, change.newImage)
	newSide.Transition = string(RunningCodeTransitionStarted)
	newSide.Reconstructed = true

	summary := formatReconstructedSummary(change.container, oldSide, newSide)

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
		ID:             fmt.Sprintf("running-code/replicaset/%s/%s/%s", dep.UID, change.container, change.newer.UID),
		Timestamp:      change.newer.CreationTimestamp.Time.UTC(),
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

func formatReconstructedSummary(container string, oldSide, newSide RunningCodeSide) string {
	oldLabel, newLabel := reconstructedSideLabel(oldSide), reconstructedSideLabel(newSide)
	if oldLabel == newLabel {
		oldLabel, newLabel = oldSide.Image, newSide.Image
	}
	return fmt.Sprintf("%s: %s → %s%s", container, oldLabel, newLabel, runningCodeReconstructedSuffix)
}
