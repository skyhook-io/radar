package k8s

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/imageid"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	// runningCodeRecentRows bounds the one query that dates a workload's
	// running digests: enough rows for every container's latest change in all
	// but very wide Pods.
	runningCodeRecentRows = 32

	deploymentRevisionHistoryAnnotation = "deployment.kubernetes.io/revision-history"
)

// RunningCodeChange is one container's change on a RunningCodeChanged
// timeline row.
type RunningCodeChange struct {
	Container     string
	At            time.Time
	New           RunningCodeNewSide
	Old           []RunningCodeSide
	Reconstructed bool
}

// RecentRunningCodeChanges reads the newest RunningCodeChanged rows recorded
// for one incarnation of a workload on one cluster, newest first. Rows of an
// earlier object with the same name are dropped by UID.
func RecentRunningCodeChanges(ctx context.Context, store timeline.EventStore, clusterContext string, workload resourceid.Ref, uid types.UID) ([]RunningCodeChange, error) {
	if store == nil || clusterContext == "" || uid == "" {
		return nil, nil
	}
	events, err := store.Query(ctx, timeline.QueryOptions{
		ClusterContext:    clusterContext,
		Namespaces:        []string{workload.Namespace},
		Kinds:             []string{workload.Kind},
		Names:             []string{workload.Name},
		APIGroups:         []string{workload.Group},
		RequireAPIVersion: true,
		Reasons:           []string{timeline.ReasonRunningCodeChanged},
		IncludeManaged:    true,
		Limit:             runningCodeRecentRows,
	})
	if err != nil {
		return nil, err
	}
	var out []RunningCodeChange
	for _, event := range events {
		if event.UID != string(uid) || event.Diff == nil {
			continue
		}
		for _, field := range event.Diff.Fields {
			container, ok := strings.CutPrefix(field.Path, "running.")
			if !ok {
				continue
			}
			// Rows with no digest (rebuilt by tag) stay: as a container's newest
			// change they mean no recorded row can date what runs now.
			var change RunningCodeChange
			if !remarshal(field.NewValue, &change.New) {
				continue
			}
			remarshal(field.OldValue, &change.Old)
			change.Container, change.At = container, event.Timestamp
			change.Reconstructed = event.Source == timeline.SourceHistorical || change.New.Reconstructed
			out = append(out, change)
		}
	}
	// Stores page by arrival or by time; the answer is about time.
	slices.SortStableFunc(out, func(a, b RunningCodeChange) int { return b.At.Compare(a.At) })
	return out, nil
}

// SameImageDigest compares two digest references by their content digest, so
// the same image recorded under two spellings of its repository still matches.
func SameImageDigest(a, b string) bool {
	da, db := digestPart(a), digestPart(b)
	return da != "" && da == db
}

func digestPart(ref string) string {
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		ref = ref[i+1:]
	}
	if !strings.HasPrefix(ref, "sha256:") {
		return ""
	}
	return ref
}

func podContainerDigest(pod *corev1.Pod, container string) (string, bool) {
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses} {
		for _, st := range statuses {
			if st.Name != container {
				continue
			}
			_, digest, ok := imageid.ParsePullable(st.ImageID)
			return digest, ok
		}
	}
	return "", false
}

// DeploymentReplicaSetSince dates a digest a Deployment's container runs by the
// creation of the ReplicaSet whose Pods run it. It answers only when exactly
// one of the Deployment's ReplicaSets runs the digest in that container, every
// Pod of that ReplicaSet runs it, and the ReplicaSet was created for its
// current revision: a ReplicaSet a rollback reused keeps its first creation
// time, which says nothing about when it last started running.
func DeploymentReplicaSetSince(cache *ResourceCache, deploymentUID types.UID, pods []*corev1.Pod, container, digest string) (time.Time, bool) {
	if cache == nil || cache.ResourceCache == nil || cache.ReplicaSets() == nil || deploymentUID == "" || container == "" || digestPart(digest) == "" {
		return time.Time{}, false
	}
	type rsKey struct {
		namespace, name string
		uid             types.UID
	}
	running := map[rsKey]bool{}
	mixed := map[rsKey]bool{}
	for _, pod := range pods {
		if pod == nil {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil || owner.Kind != "ReplicaSet" {
			continue
		}
		podDigest, ok := podContainerDigest(pod, container)
		if !ok {
			continue
		}
		key := rsKey{pod.Namespace, owner.Name, owner.UID}
		if SameImageDigest(podDigest, digest) {
			running[key] = true
		} else {
			mixed[key] = true
		}
	}
	if len(running) != 1 {
		return time.Time{}, false
	}
	var key rsKey
	for k := range running {
		key = k
	}
	if mixed[key] {
		return time.Time{}, false
	}
	rs, err := cache.ReplicaSets().ReplicaSets(key.namespace).Get(key.name)
	if err != nil || rs == nil || rs.UID != key.uid {
		return time.Time{}, false
	}
	owner := metav1.GetControllerOf(rs)
	if owner == nil || owner.Kind != "Deployment" || owner.UID != deploymentUID {
		return time.Time{}, false
	}
	if _, reused := rs.Annotations[deploymentRevisionHistoryAnnotation]; reused || rs.CreationTimestamp.IsZero() {
		return time.Time{}, false
	}
	// A mutable tag can move and be re-pulled under the same ReplicaSet long
	// after it was created, so only a digest-pinned template image may be dated
	// by the ReplicaSet's creation timestamp.
	rsDigest, pinned := replicaSetContainerPinnedDigest(&rs.Spec.Template.Spec, container)
	if !pinned {
		return time.Time{}, false
	}
	rev, hasRev, revValid := parseReplicaSetRevision(rs)
	if !revValid {
		return time.Time{}, false
	}
	siblings, err := cache.ReplicaSets().ReplicaSets(key.namespace).List(labels.Everything())
	if err != nil {
		return time.Time{}, false
	}
	foundPrevRev := false
	for _, other := range siblings {
		if other == nil || other.UID == rs.UID {
			continue
		}
		otherOwner := metav1.GetControllerOf(other)
		if otherOwner == nil || otherOwner.Kind != "Deployment" || otherOwner.UID != deploymentUID {
			continue
		}
		if otherDigest, otherPinned := replicaSetContainerPinnedDigest(&other.Spec.Template.Spec, container); otherPinned &&
			(SameImageDigest(otherDigest, rsDigest) || SameImageDigest(otherDigest, digest)) {
			return time.Time{}, false
		}
		if hasRev && rev > 1 {
			if otherRev, ok, valid := parseReplicaSetRevision(other); ok && valid && otherRev == rev-1 {
				foundPrevRev = true
			}
		}
	}
	if hasRev && rev > 1 && !foundPrevRev {
		return time.Time{}, false
	}
	return rs.CreationTimestamp.UTC(), true
}

func parseReplicaSetRevision(rs *appsv1.ReplicaSet) (rev int64, present, valid bool) {
	if rs == nil {
		return 0, false, false
	}
	raw := strings.TrimSpace(rs.Annotations[deploymentRevisionAnnotation])
	if raw == "" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, true, false
	}
	return n, true, true
}

func replicaSetContainerPinnedDigest(spec *corev1.PodSpec, container string) (string, bool) {
	if spec == nil {
		return "", false
	}
	for _, list := range [][]corev1.Container{spec.Containers, spec.InitContainers} {
		for _, c := range list {
			if c.Name != container {
				continue
			}
			ref, err := name.ParseReference(c.Image)
			if err != nil {
				return "", false
			}
			d, pinned := ref.(name.Digest)
			if !pinned {
				return "", false
			}
			return d.DigestStr(), true
		}
	}
	return "", false
}
