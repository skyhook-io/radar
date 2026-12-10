package health

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// UpdatedRevisionFailure reads a rollout whose new revision has a Pod that
// cannot run as stalled, whatever its controller still calls it: "Rolling
// out" while the new Pods crash or never pull their image is the rollout
// looking busy while it's stuck. The updated revision's Pods are those whose
// label carries value (a Deployment's or an Argo Rollout's pod-template hash,
// a StatefulSet's update revision). The detail gives the first such Pod's
// problem, and names that Pod when namePod is set: a surface whose readers
// may not be allowed to read Pods leaves the name out. A Pod being deleted, or
// one that has finished (Failed or Succeeded, such as one evicted and already
// replaced), is no replica of anything and doesn't count. A rollout that isn't
// under way, is still applying its change, or whose revision can't be told is
// returned as it is.
//
// Shared by the Applications list, the GitOps tree and topology, so all three
// say the same thing; the workload page reaches the same answer from the
// per-Pod flags the server sends it.
func UpdatedRevisionFailure(activity WorkloadRolloutActivity, pods []*corev1.Pod, label, value string, namePod bool, now time.Time) WorkloadRolloutActivity {
	if (!activity.Active && activity.Phase != RolloutStalled) || activity.Phase == RolloutApplying || label == "" || value == "" {
		return activity
	}
	var failed *corev1.Pod
	var reason string
	for _, pod := range pods {
		if pod.Labels[label] != value || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		problem := podCannotStartReason(pod, now)
		if problem == "" {
			continue
		}
		if failed == nil || pod.Name < failed.Name {
			failed, reason = pod, problem
		}
	}
	if failed == nil {
		return activity
	}
	detail := fmt.Sprintf("%s in the new revision", reason)
	if namePod {
		detail = fmt.Sprintf("%s · Pod %s", reason, failed.Name)
	}
	return activity.with(RolloutStalled, false, "New revision cannot start", detail)
}

// podCannotStartReason names why a pod can't run: an unhealthy verdict, or a
// pod no node could take past the startup grace. Pod() leaves scheduling out
// of its verdict, and without it a StatefulSet, which has no progress
// deadline, would read as rolling out forever.
func podCannotStartReason(pod *corev1.Pod, now time.Time) string {
	if Pod(pod, now).Level == LevelUnhealthy {
		return PodProblemReason(pod, now)
	}
	if PodCannotSchedule(pod, now) {
		return corev1.PodReasonUnschedulable
	}
	return ""
}
