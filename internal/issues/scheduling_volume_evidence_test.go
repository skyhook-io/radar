package issues

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

// A workload row needs every replica's reads but tells only its
// representative's text, so a caller missing another replica's read must still
// get all of the representative's text it can read.
func TestGroupedSchedulingKeepsWhatTheCallerCanRead(t *testing.T) {
	const (
		selectorVerdict = "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector."
		volumeVerdict   = "0/1 nodes are available: 1 node(s) didn't match PersistentVolume's node affinity."
	)
	for _, tt := range []struct {
		name          string
		first, second string
		has, denied   string
	}{
		{"node text represents, without PersistentVolumes", selectorVerdict, volumeVerdict, "node-label", "persistentvolumes"},
		{"volume text represents, without Nodes", volumeVerdict, selectorVerdict, "volume-zone", "nodes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer k8s.ResetTestState()
			objs := []runtime.Object{
				&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "data", UID: "sts"}},
				&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"pool": "node-label"}}},
				&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-1"},
					Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"volume-zone"}}}}},
					}}}},
				&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "data"},
					Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-1"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}},
			}
			now := time.Now()
			for name, verdict := range map[string]string{"db-0": tt.first, "db-1": tt.second} {
				objs = append(objs, &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "data", UID: types.UID(name), CreationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
						OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db", UID: "sts", Controller: new(true)}}},
					Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "absent"},
						Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}},
					Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
						Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: verdict,
						LastTransitionTime: metav1.NewTime(now.Add(-time.Hour)),
					}}},
				})
			}
			if err := k8s.InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
				t.Fatal(err)
			}
			var flat []Issue
			for _, d := range k8s.DetectSchedulingProblems(k8s.GetResourceCache(), "data") {
				flat = append(flat, fromProblem(d, now, SourceScheduling))
			}
			grouped := GroupIssues(flat)
			if len(flat) != 2 || len(grouped) != 1 || !strings.Contains(grouped[0].Message, tt.has) {
				t.Fatalf("grouped = %+v, want one row naming %q", grouped, tt.has)
			}
			shown, ok := ForEvidence(grouped[0], func(r EvidenceRead) bool { return r.Resource != tt.denied }, false)
			if !ok || shown.Message != grouped[0].Message {
				t.Errorf("without %s: message = %q (shown %v), want %q", tt.denied, shown.Message, ok, grouped[0].Message)
			}
			shown, ok = ForEvidence(grouped[0], func(EvidenceRead) bool { return false }, false)
			if !ok || strings.Contains(shown.Message, tt.has) || !strings.Contains(shown.Message, "0/1 nodes available") {
				t.Errorf("without either: message = %q (shown %v), want only the scheduler's verdict", shown.Message, ok)
			}
		})
	}
}
