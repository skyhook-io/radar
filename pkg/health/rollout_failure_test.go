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
