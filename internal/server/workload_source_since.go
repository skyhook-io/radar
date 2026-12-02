package server

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/imageid"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const runningSinceAnnotationTimeout = 2 * time.Second

// annotateRunningSince dates each image row's digest and names what the
// container ran before it. The recorded change the Pods were seen starting
// wins; a Deployment's digest is otherwise dated by its ReplicaSet when that
// ReplicaSet was never reused. Rows answer nothing rather than guess.
func annotateRunningSince(ctx context.Context, opts WorkloadSourceOptions, rows []images.ImageSource, pods []*corev1.Pod, workload resourceid.Ref, workloadUID types.UID) {
	if workloadUID == "" || len(rows) == 0 {
		return
	}
	var changes []k8s.RunningCodeChange
	if opts.Conn != nil {
		switch workload.Kind {
		case "Deployment", "StatefulSet", "DaemonSet":
			// The caller can read this workload, which is all the workload's own
			// history requires; these rows are about the workload itself.
			changes, _ = k8s.RecentRunningCodeChanges(ctx, timeline.GetStore(), k8s.TimelineClusterContext(opts.Conn.ContextName()), workload, workloadUID)
		}
	}
	var canReadReplicaSets *bool
	readReplicaSets := func() bool {
		if opts.CanReadReplicaSets == nil {
			return false
		}
		if canReadReplicaSets == nil {
			allowed := opts.CanReadReplicaSets(ctx)
			canReadReplicaSets = &allowed
		}
		return *canReadReplicaSets
	}

	// Filter out rebuilt rows the caller cannot read before selecting the
	// newest row per container, so neither runningSince nor previous derives
	// from ReplicaSet history without get replicasets.
	latest := map[string]k8s.RunningCodeChange{}
	for _, c := range changes {
		if c.Reconstructed && !readReplicaSets() {
			continue
		}
		if _, seen := latest[c.Container]; !seen {
			latest[c.Container] = c
		}
	}

	trackerStarted := opts.Cache.RunningCodeStartedAt()
	for i := range rows {
		row := &rows[i]
		if row.Digest == "" {
			continue
		}
		// Only the container's newest change may date it, and only live
		// observations prove a digest ran (rebuilt ReplicaSet rows are
		// template history, not runtime evidence). A row older than this
		// process's tracker can only answer when a currently running Pod with
		// that digest was created at or before the row time, ruling out a
		// change+revert while Radar was down.
		if c, ok := latest[row.Container]; ok && !c.Reconstructed && !c.New.ApproximateTime && k8s.SameImageDigest(c.New.Digest, row.Digest) {
			if trackerStarted.IsZero() || !c.At.Before(trackerStarted) || hasRunningPodAtOrBefore(pods, row.Container, row.Digest, c.At) {
				row.RunningSince = c.At.UTC().Format(time.RFC3339)
				row.RunningSinceFrom = images.RunningSinceRecorded
				if len(c.Old) == 1 && c.New.OmittedOld == 0 {
					row.Previous = previousImageForRow(c.Old[0], *row)
				}
				continue
			}
		}
		if workload.Kind != "Deployment" || !readReplicaSets() {
			continue
		}
		if at, ok := k8s.DeploymentReplicaSetSince(opts.Cache, workloadUID, pods, row.Container, row.Digest); ok {
			row.RunningSince = at.Format(time.RFC3339)
			row.RunningSinceFrom = images.RunningSinceReplicaSet
		}
	}
}

func hasRunningPodAtOrBefore(pods []*corev1.Pod, container, digest string, at time.Time) bool {
	for _, pod := range pods {
		if pod == nil || pod.CreationTimestamp.IsZero() || pod.CreationTimestamp.Time.After(at) {
			continue
		}
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, statuses := range [][]corev1.ContainerStatus{pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses} {
			for _, st := range statuses {
				if st.Name != container || st.State.Running == nil {
					continue
				}
				if _, podDigest, ok := imageid.ParsePullable(st.ImageID); ok && k8s.SameImageDigest(podDigest, digest) {
					return true
				}
			}
		}
	}
	return false
}

func previousImageForRow(side k8s.RunningCodeSide, row images.ImageSource) *images.PreviousImage {
	prev := images.PreviousImage{Image: side.Image, Digest: side.Digest}
	if side.Revision != nil && side.Revision.Suspect == "" {
		prev.Revision = side.Revision.Value
	}
	if side.Repository != nil && side.Repository.Suspect == "" {
		prev.Repository = side.Repository.Value
	}
	if samePreviousCommit(prev, row) {
		prev.Revision = ""
		prev.Repository = ""
		if prev.Image == row.Image {
			prev.Image = ""
		}
		if k8s.SameImageDigest(prev.Digest, row.Digest) {
			prev.Digest = ""
		}
	}
	if prev == (images.PreviousImage{}) {
		return nil
	}
	return &prev
}

func samePreviousCommit(prev images.PreviousImage, row images.ImageSource) bool {
	if prev.Revision == "" || row.Source.Revision == nil || row.Source.Revision.Suspect != "" || row.Source.Revision.Value == "" {
		return false
	}
	a := strings.ToLower(prev.Revision)
	b := strings.ToLower(row.Source.Revision.Value)
	if a != b && !strings.HasPrefix(a, b) && !strings.HasPrefix(b, a) {
		return false
	}
	prevRepo := normalizePreviousRepo(prev.Repository)
	curRepo := ""
	if row.Source.Repository != nil && row.Source.Repository.Suspect == "" {
		curRepo = normalizePreviousRepo(row.Source.Repository.Value)
	}
	return prevRepo == "" || curRepo == "" || prevRepo == curRepo
}

func normalizePreviousRepo(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if _, rest, ok := strings.Cut(v, "://"); ok {
		v = rest
	}
	v = strings.ToLower(strings.TrimRight(v, "/"))
	v = strings.TrimSuffix(v, ".git")
	return strings.TrimRight(v, "/")
}

// readCachedImageSetBy returns the per-container image field managers captured
// during the informer transform for the cached workload version matching
// workloadUID. Deployments, StatefulSets and DaemonSets only.
func readCachedImageSetBy(cache *k8s.ResourceCache, workload resourceid.Ref, workloadUID types.UID) map[string]k8s.RunningCodeSetter {
	if cache == nil || workloadUID == "" {
		return nil
	}
	switch workload.Kind {
	case "Deployment", "StatefulSet", "DaemonSet":
	default:
		return nil
	}
	cached, err := k8s.FetchResource(cache, workload.Kind, workload.Namespace, workload.Name)
	if err != nil || cached == nil {
		return nil
	}
	m, err := meta.Accessor(cached)
	if err != nil || m == nil || m.GetUID() != workloadUID {
		return nil
	}
	return cache.WorkloadImageSetBy(m.GetUID(), m.GetResourceVersion())
}
