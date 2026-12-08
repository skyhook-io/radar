package issues

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

// Pending pods of one workload that disagree on whether their cause rests on
// Node reads stay visible to a caller who can't list Nodes, without the taint.
func TestGroupedUnschedulableWithNodeTaintStaysVisibleWithoutNodeAccess(t *testing.T) {
	defer k8s.ResetTestState()
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml", UID: "rs-uid"}}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Labels: map[string]string{"pool": "gpu"}},
		Spec:       corev1.NodeSpec{Taints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule}}},
	}
	pending := func(name, verdict string, transition time.Time) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ml", UID: types.UID("uid-" + name),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer", UID: "rs-uid", Controller: new(true)}}},
			Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "gpu"}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: verdict,
				LastTransitionTime: metav1.NewTime(transition),
			}}},
		}
	}
	now := time.Now()
	tainted := pending("trainer-a", "0/1 nodes are available: 1 node(s) had untolerated taint(s).", now)
	cpu := pending("trainer-b", "0/1 nodes are available: 1 Insufficient cpu.", now.Add(-time.Hour))
	if err := k8s.InitTestResourceCache(fake.NewClientset(rs, node, tainted, cpu)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	var flat []Issue
	for _, d := range k8s.DetectSchedulingProblems(k8s.GetResourceCache(), "ml") {
		flat = append(flat, fromProblem(d, now, SourceProblem))
	}
	if len(flat) != 2 {
		t.Fatalf("detections = %+v, want two", flat)
	}
	grouped := GroupIssues(flat)
	if len(grouped) != 1 {
		t.Fatalf("grouped = %+v, want one", grouped)
	}
	shown, ok := ForEvidence(grouped[0], func(r EvidenceRead) bool { return r.Resource != "nodes" }, false)
	if !ok {
		t.Fatal("grouped issue withheld from a caller who can read the pods")
	}
	if shown.Cause != "" {
		t.Errorf("cause = %q, want none without node access", shown.Cause)
	}
}
