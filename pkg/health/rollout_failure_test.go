package health

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func crashingPod(name, hash string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: map[string]string{"pod-template-hash": hash}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", RestartCount: 6,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		}}},
	}
}

func TestUpdatedRevisionFailure(t *testing.T) {
	now := time.Now()
	rolling := WorkloadRolloutActivity{Phase: RolloutProgressing, Active: true, Label: "Rolling out", Desired: 3, Updated: 1}
	pods := []*corev1.Pod{crashingPod("web-new-b", "new"), crashingPod("web-new-a", "new"), crashingPod("web-old-a", "old")}

	got := UpdatedRevisionFailure(rolling, pods, "pod-template-hash", "new", true, now)
	if got.Phase != RolloutStalled || got.Active || got.Label != "New revision cannot start" || got.Detail != "CrashLoopBackOff · Pod web-new-a" || got.Desired != 3 {
		t.Fatalf("crashing new revision = %+v", got)
	}
	// Only the updated revision's Pods count: the old one crashing is not the rollout's news.
	if anonymous := UpdatedRevisionFailure(rolling, pods, "pod-template-hash", "new", false, now); anonymous.Detail != "CrashLoopBackOff in the new revision" {
		t.Fatalf("detail without the Pod's name = %q", anonymous.Detail)
	}
	if got := UpdatedRevisionFailure(rolling, pods[2:], "pod-template-hash", "new", true, now); got != rolling {
		t.Fatalf("old revision crashing = %+v", got)
	}
	if got := UpdatedRevisionFailure(rolling, pods, "pod-template-hash", "", true, now); got != rolling {
		t.Fatalf("unknown revision = %+v", got)
	}
	// An evicted Pod lingers in phase Failed after its replacement is up; a
	// rollout waiting for promotion must keep waiting.
	evicted := crashingPod("web-new-evicted", "new")
	evicted.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}
	waiting := WorkloadRolloutActivity{Phase: RolloutPaused, Active: true, Manual: true, Label: "Waiting for promotion"}
	if got := UpdatedRevisionFailure(waiting, []*corev1.Pod{evicted}, "pod-template-hash", "new", true, now); got != waiting {
		t.Fatalf("evicted Pod blocked the rollout: %+v", got)
	}
	deleting := crashingPod("web-new-deleting", "new")
	deleting.DeletionTimestamp = &metav1.Time{Time: now}
	if got := UpdatedRevisionFailure(waiting, []*corev1.Pod{deleting}, "pod-template-hash", "new", true, now); got != waiting {
		t.Fatalf("a Pod being deleted blocked the rollout: %+v", got)
	}
	applying := WorkloadRolloutActivity{Phase: RolloutApplying, Active: true, Label: "Applying change"}
	if got := UpdatedRevisionFailure(applying, pods, "pod-template-hash", "new", true, now); got != applying {
		t.Fatalf("still applying = %+v", got)
	}
}

func unschedulablePod(name string, created time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: map[string]string{"pod-template-hash": "new"}, CreationTimestamp: metav1.Time{Time: created}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
		}}},
	}
}

// A StatefulSet has no progress deadline, so a new Pod no node can take would
// otherwise read as rolling out forever. Inside the startup grace a cluster
// autoscaler may still be adding the node.
func TestUpdatedRevisionFailureUnschedulable(t *testing.T) {
	now := time.Now()
	rolling := WorkloadRolloutActivity{Phase: RolloutProgressing, Active: true, Label: "Rolling out"}

	stuck := unschedulablePod("web-new-a", now.Add(-6*time.Minute))
	got := UpdatedRevisionFailure(rolling, []*corev1.Pod{stuck}, "pod-template-hash", "new", true, now)
	if got.Phase != RolloutStalled || got.Label != "New revision cannot start" || got.Detail != "Unschedulable · Pod web-new-a" {
		t.Fatalf("unschedulable past the grace = %+v", got)
	}

	fresh := unschedulablePod("web-new-a", now.Add(-time.Minute))
	if got := UpdatedRevisionFailure(rolling, []*corev1.Pod{fresh}, "pod-template-hash", "new", true, now); got != rolling {
		t.Fatalf("unschedulable inside the grace = %+v", got)
	}

	gated := unschedulablePod("web-new-a", now.Add(-time.Hour))
	gated.Status.Conditions[0].Reason = corev1.PodReasonSchedulingGated
	if got := UpdatedRevisionFailure(rolling, []*corev1.Pod{gated}, "pod-template-hash", "new", true, now); got != rolling {
		t.Fatalf("scheduling-gated Pod = %+v", got)
	}
}
