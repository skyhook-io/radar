package topology

import (
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// What a node's controller is doing right now, kept as node data beside its
// status, which stays what it is: other readers of topology (MCP, AI context,
// the GitOps tree's health) rely on it. These only let a surface show work as
// work, and a wait on a person as one. Each key is set only while there is
// something to show.
//
//   - rollout: a workload's rollout as the workload page reads it
//     (health.WorkloadRollout), while it is under way or stalled.
//   - awaiting: {label, detail}, a rollout parked until a person acts: an Argo
//     Rollout on a pause only a promote lifts, or a Flagger Canary at a
//     confirmation gate.
//   - inFlight: a GitOps controller's pass running or requested
//     (gitops.Activity.Data). A request carries requestedAt: topology is
//     rebuilt only when something changes, so the reader tells a fresh request
//     from one the controller hasn't picked up.

// annotateRollout sets rollout, and awaiting for an Argo Rollout that waits
// for a person. No other kind awaits: a workload waiting for its Pods to be
// deleted (OnDelete) may have someone doing exactly that, and Radar can't
// tell whether anyone is waiting.
func annotateRollout(data map[string]any, obj any) {
	activity := health.WorkloadRollout(obj)
	if !activity.Active && activity.Phase != health.RolloutStalled {
		return
	}
	data["rollout"] = map[string]any{
		"phase":  string(activity.Phase),
		"active": activity.Active,
		"manual": activity.Manual,
		"label":  activity.Label,
		"detail": activity.Detail,
	}
	if r, ok := obj.(*unstructured.Unstructured); ok && activity.Active && activity.Manual && r.GetDeletionTimestamp() == nil {
		data["awaiting"] = map[string]any{"label": activity.Label, "detail": activity.Detail}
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
	delete(data, "rollout")
	delete(data, "awaiting")
	annotateRollout(data, workload)
}

func annotateFlaggerAwaiting(data map[string]any, obj *unstructured.Unstructured) {
	if obj.GroupVersionKind().Group != "flagger.app" || obj.GetKind() != "Canary" {
		return
	}
	if label := health.FlaggerCanaryAwaiting(obj); label != "" {
		data["awaiting"] = map[string]any{"label": label, "detail": "Flagger waits for its confirmation webhook to approve"}
	}
}
