package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const imageSetByCacheSize = 256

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

	for i := range rows {
		row := &rows[i]
		if row.Digest == "" {
			continue
		}
		// Only the container's newest change may date it. One that names no
		// digest, another digest, or only a lower bound for its time leaves
		// the recorded rule without an answer; an older row would be stale.
		if c, ok := latest[row.Container]; ok && !c.New.ApproximateTime && k8s.SameImageDigest(c.New.Digest, row.Digest) {
			row.RunningSince = c.At.UTC().Format(time.RFC3339)
			row.RunningSinceFrom = images.RunningSinceRecorded
			if len(c.Old) > 0 {
				row.Previous = previousImage(c.Old[0])
			}
			continue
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

func previousImage(side k8s.RunningCodeSide) *images.PreviousImage {
	prev := images.PreviousImage{Image: side.Image, Digest: side.Digest}
	if side.Revision != nil && side.Revision.Suspect == "" {
		prev.Revision = side.Revision.Value
	}
	if side.Repository != nil && side.Repository.Suspect == "" {
		prev.Repository = side.Repository.Value
	}
	if prev == (images.PreviousImage{}) {
		return nil
	}
	return &prev
}

type imageSetByKey struct {
	// The requesting identity: an entry is the answer to one user's GET, so
	// another user (who may be denied that GET) never reads it.
	identity        string
	uid             types.UID
	resourceVersion string
}

// imageSetByIdentity names who the read is made as; empty without a user
// (auth off), where every read is Radar's own.
func imageSetByIdentity(ctx context.Context) string {
	user := pkgauth.UserFromContext(ctx)
	if user == nil {
		return ""
	}
	groups := slices.Clone(user.Groups)
	slices.Sort(groups)
	return strings.Join([]string{"u", user.Username, user.UID, strings.Join(groups, "\x01")}, "\x00")
}

// imageSetByCache holds the image field managers of recently read workload
// versions. A version's managedFields never change, so an entry stays right
// for as long as the object keeps that resourceVersion.
type imageSetByCache struct {
	mu      sync.Mutex
	entries map[imageSetByKey]map[string]k8s.RunningCodeSetter
	order   []imageSetByKey
}

var workloadImageSetBy = &imageSetByCache{entries: map[imageSetByKey]map[string]k8s.RunningCodeSetter{}}

func (c *imageSetByCache) get(key imageSetByKey) (map[string]k8s.RunningCodeSetter, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[key]
	return v, ok
}

func (c *imageSetByCache) put(key imageSetByKey, v map[string]k8s.RunningCodeSetter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		c.entries[key] = v
		return
	}
	if len(c.order) >= imageSetByCacheSize {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.entries[key] = v
	c.order = append(c.order, key)
}

// readImageSetBy names, per template container, the field manager that owns
// its image on the workload now. The informer cache drops managedFields, so a
// version not yet cached costs one GET through client, which the caller
// supplies as the requesting user's: the answer never rests on Radar's own
// access when a user is signed in. Any failure, or an object other than the
// one the response describes, answers nil.
func readImageSetBy(ctx context.Context, cache *k8s.ResourceCache, client kubernetes.Interface, workload resourceid.Ref, workloadUID types.UID) map[string]k8s.RunningCodeSetter {
	if client == nil || workloadUID == "" {
		return nil
	}
	switch workload.Kind {
	case "Deployment", "StatefulSet", "DaemonSet":
	default:
		return nil
	}
	identity := imageSetByIdentity(ctx)
	if cached, err := k8s.FetchResource(cache, workload.Kind, workload.Namespace, workload.Name); err == nil && cached != nil {
		if m, err := meta.Accessor(cached); err == nil && m.GetUID() == workloadUID && m.GetResourceVersion() != "" {
			if v, ok := workloadImageSetBy.get(imageSetByKey{identity, m.GetUID(), m.GetResourceVersion()}); ok {
				return nonEmptySetters(v)
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, runningCodeSetterReadTimeout)
	defer cancel()
	obj, template, err := readWorkloadTemplate(ctx, client, workload.Kind, workload.Namespace, workload.Name)
	if err != nil || obj.GetUID() != workloadUID {
		return nil
	}
	out := map[string]k8s.RunningCodeSetter{}
	for _, c := range template.Spec.Containers {
		if setter := imageFieldManager(obj, c.Name); setter != nil {
			out[c.Name] = *setter
		}
	}
	if obj.GetResourceVersion() != "" {
		workloadImageSetBy.put(imageSetByKey{identity, obj.GetUID(), obj.GetResourceVersion()}, out)
	}
	return nonEmptySetters(out)
}

func nonEmptySetters(v map[string]k8s.RunningCodeSetter) map[string]k8s.RunningCodeSetter {
	if len(v) == 0 {
		return nil
	}
	return v
}
