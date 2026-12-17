package topology

import (
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// What a node's controller is doing right now, kept as node data beside its
// status, which stays what it is: other readers of topology (MCP, AI context,
// the GitOps tree's health) rely on it. These only let a surface show work as
// work, and a wait on a person as one. Each key is set only while there is
// something to show.
//
//   - rollout: a workload's rollout as the workload page reads it
//     (health.WorkloadRollout), while it is under way or stalled.
//   - awaiting: {label, detail, gate?}, a rollout parked until a person acts: an Argo
//     Rollout on a pause only a promote lifts, or a Flagger Canary at a
//     confirmation gate.
//   - inFlight: a GitOps controller's pass running or requested
//     (gitops.Activity.Data). A request carries requestedAt: topology is
//     rebuilt only when something changes, so the reader tells a fresh request
//     from one the controller hasn't picked up.

// annotateRollout sets rollout, and awaiting for an Argo Rollout that waits
// for a person. No other kind awaits: a workload waiting for its Pods to be
// deleted (OnDelete) may have someone doing exactly that, and Radar can't
// tell whether anyone is waiting. With revisions, a rollout whose new
// revision has a Pod that cannot run reads as stalled
// (health.UpdatedRevisionFailure); without, it reads as its controller says.
func annotateRollout(data map[string]any, obj any, revisions *revisionIndex) {
	// A workload being deleted isn't rolling out, whatever its counters say
	// while finalizers hold it.
	if o, ok := obj.(metav1.Object); ok && o.GetDeletionTimestamp() != nil {
		return
	}
	activity := health.WorkloadRollout(obj)
	if !activity.Active && activity.Phase != health.RolloutStalled {
		return
	}
	attributed := false
	if label, value, pods := revisions.updatedRevision(obj); value != "" {
		before := activity
		activity = health.UpdatedRevisionFailure(activity, pods, label, value, false, time.Now())
		attributed = activity != before
	}
	rollout := map[string]any{
		"phase":  string(activity.Phase),
		"active": activity.Active,
		"manual": activity.Manual,
		"label":  activity.Label,
		"detail": activity.Detail,
	}
	// The spec generation a Pod failure was found for, so the GitOps tree,
	// which reads the live object without Pods, keeps it for that revision
	// and lets it go when the spec changes.
	if o, ok := obj.(metav1.Object); ok && attributed {
		rollout["failureGeneration"] = o.GetGeneration()
	}
	data["rollout"] = rollout
	if r, ok := obj.(*unstructured.Unstructured); ok && activity.Active && activity.Manual && r.GetDeletionTimestamp() == nil {
		awaiting := map[string]any{"label": activity.Label, "detail": activity.Detail}
		// The pause it waits at, for a Promote confirmed from this node
		// (rollouts.PromoteAt).
		if gate := health.ArgoPromotionGate(r); gate != "" {
			awaiting["gate"] = gate
		}
		data["awaiting"] = awaiting
	}
}

// annotateGitOpsActivity sets inFlight for a Flux object or an Argo CD
// Application its controller is working on, without the controller's message:
// topology is read with namespace access alone, and an Argo CD operation's
// message names resources in its destination namespaces. The GitOps tree,
// which reads each object as the caller, adds the message.
func annotateGitOpsActivity(data map[string]any, obj *unstructured.Unstructured) {
	if activity, ok := gitops.ActivityOf(obj); ok {
		activity.Message = ""
		data["inFlight"] = activity.Data()
	}
}

// AnnotateWorkloadActivity sets rollout and awaiting on a node from the live
// object, for the GitOps tree, whose nodes on a destination cluster are built
// without topology, and which can be a few seconds ahead of it. A copy of
// either that came with the node is replaced.
func AnnotateWorkloadActivity(data map[string]any, obj *unstructured.Unstructured) {
	var workload any
	switch resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) + "/" + obj.GetKind() {
	case "apps/Deployment":
		workload = &appsv1.Deployment{}
	case "apps/StatefulSet":
		workload = &appsv1.StatefulSet{}
	case "apps/DaemonSet":
		workload = &appsv1.DaemonSet{}
	case "argoproj.io/Rollout":
		workload = obj
	case "flagger.app/Canary":
		delete(data, "awaiting")
		annotateFlaggerAwaiting(data, obj)
		return
	default:
		return
	}
	if workload != obj {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, workload); err != nil {
			return
		}
	}
	// The live object can't see Pods, so it can't tell that a new revision
	// cannot start; topology could. Its reading stands while the rollout is
	// still under way on the spec it was found for (a canary crash-looping
	// during a pause still can't start, whatever the pause says); a new spec
	// starts over.
	if prior, _ := data["rollout"].(map[string]any); prior != nil && obj.GetDeletionTimestamp() == nil {
		if generation, ok := prior["failureGeneration"].(int64); ok && generation == obj.GetGeneration() {
			if live := health.WorkloadRollout(workload); live.Active || live.Phase == health.RolloutStalled {
				return
			}
		}
	}
	delete(data, "rollout")
	delete(data, "awaiting")
	annotateRollout(data, workload, nil)
}

// revisionIndex finds the Pods of a workload's updated revision, for
// health.UpdatedRevisionFailure: Pods the workload controls (a Deployment's
// and an Argo Rollout's through their ReplicaSets, a StatefulSet's directly)
// carrying its updated revision's label: a Deployment's current pod-template
// hash (once it reports updated replicas, as the Applications list does: a
// paused Deployment can observe a new template before any ReplicaSet carries
// it), a StatefulSet's update revision, a Rollout's current pod hash. Not a
// DaemonSet's: its current revision lives in ControllerRevisions, which
// topology doesn't read. Pods are indexed once per topology build, on first
// use, by controlling workload, so a cluster with no rollout under way never
// pays for it and one with many looks each up directly.
type revisionIndex struct {
	provider       ResourceProvider
	built          bool
	podsByWorkload map[types.UID][]*corev1.Pod
	deploymentHash map[types.UID]string
}

func newRevisionIndex(provider ResourceProvider) *revisionIndex {
	return &revisionIndex{provider: provider}
}

func (r *revisionIndex) build() {
	if r.built {
		return
	}
	r.built = true
	r.podsByWorkload = map[types.UID][]*corev1.Pod{}
	if r.provider == nil {
		return
	}
	replicaSets, _ := r.provider.ReplicaSets()
	r.deploymentHash = k8score.CurrentDeploymentRevisionPodHashes(replicaSets)
	workloadOfReplicaSet := map[types.UID]types.UID{}
	for _, rs := range replicaSets {
		if rs == nil {
			continue
		}
		if owner := metav1.GetControllerOf(rs); owner != nil {
			workloadOfReplicaSet[rs.UID] = owner.UID
		}
	}
	pods, _ := r.provider.Pods()
	for _, pod := range pods {
		if pod == nil || pod.DeletionTimestamp != nil {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil {
			continue
		}
		workload := owner.UID
		if owner.Kind == "ReplicaSet" {
			if parent, ok := workloadOfReplicaSet[owner.UID]; ok {
				workload = parent
			}
		}
		r.podsByWorkload[workload] = append(r.podsByWorkload[workload], pod)
	}
}

// updatedRevision names the label and value that mark obj's updated
// revision's Pods, and the Pods obj controls; value is empty when it can't
// tell.
func (r *revisionIndex) updatedRevision(obj any) (label, value string, pods []*corev1.Pod) {
	if r == nil {
		return "", "", nil
	}
	var uid types.UID
	switch w := obj.(type) {
	case *appsv1.Deployment:
		if w.Status.UpdatedReplicas == 0 {
			return "", "", nil
		}
		r.build()
		label, value, uid = appsv1.DefaultDeploymentUniqueLabelKey, r.deploymentHash[w.UID], w.UID
	case *appsv1.StatefulSet:
		label, value, uid = appsv1.ControllerRevisionHashLabelKey, w.Status.UpdateRevision, w.UID
	case *unstructured.Unstructured:
		if w.GetKind() != "Rollout" || resourceid.GroupFromAPIVersion(w.GetAPIVersion()) != "argoproj.io" {
			return "", "", nil
		}
		hash, _, _ := unstructured.NestedString(w.Object, "status", "currentPodHash")
		label, value, uid = rollouts.PodTemplateHashLabel, hash, w.GetUID()
	default:
		return "", "", nil
	}
	if value == "" || uid == "" {
		return "", "", nil
	}
	r.build()
	return label, value, r.podsByWorkload[uid]
}

func annotateFlaggerAwaiting(data map[string]any, obj *unstructured.Unstructured) {
	if obj.GroupVersionKind().Group != "flagger.app" || obj.GetKind() != "Canary" {
		return
	}
	if label := health.FlaggerCanaryAwaiting(obj); label != "" {
		data["awaiting"] = map[string]any{"label": label, "detail": "Flagger waits for its confirmation webhook to approve"}
	}
}
