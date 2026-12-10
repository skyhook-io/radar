package k8s

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestNodeFaultReviewedActions(t *testing.T) {
	states := []struct {
		name         string
		cordoned     bool
		nvsentinel   bool
		staleLabel   bool
		wantCordon   bool
		drainAllowed bool
	}{
		{name: "schedulable", wantCordon: true, drainAllowed: true},
		{name: "cordoned by someone else", cordoned: true, drainAllowed: true},
		{name: "cordoned by NVSentinel", cordoned: true, nvsentinel: true},
		{name: "schedulable with a leftover NVSentinel quarantine", nvsentinel: true, wantCordon: true, drainAllowed: true},
		{name: "cordoned with only a leftover NVSentinel cordon label", cordoned: true, staleLabel: true, drainAllowed: true},
	}
	for _, row := range health.NodeFaultConditions {
		for _, state := range states {
			var labels, annotations map[string]string
			if state.nvsentinel {
				annotations = map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}
			}
			if state.staleLabel {
				labels = map[string]string{"k8saas.nvidia.com/cordon-by": "NVSentinel"}
			}
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Labels: labels, Annotations: annotations},
				Spec:       corev1.NodeSpec{Unschedulable: state.cordoned},
				Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
					{Type: row.Type, Status: row.FaultStatus},
				}},
			}
			var want []resourceactions.ActionID
			if row.Level == health.LevelUnhealthy {
				if state.wantCordon {
					want = append(want, resourceactions.ActionNodeCordon)
				}
				if state.drainAllowed && (row.Source == health.NodeFaultSourceNVSentinel || row.Source == health.NodeFaultSourceEKS) {
					want = append(want, resourceactions.ActionNodeDrain)
				}
			}
			problems := DetectNodeProblems([]*corev1.Node{node})
			if len(problems) != 1 {
				t.Fatalf("%s: problems %+v", row.Type, problems)
			}
			var got []resourceactions.ActionID
			for _, a := range problems[0].ReviewedActions {
				got = append(got, a.ActionID)
				if _, ok := resourceactions.LookupCatalogEntry(a.ActionID); !ok {
					t.Errorf("%s: %s is not in the reviewed-action catalog", row.Type, a.ActionID)
				}
				wantEvidence := fmt.Sprintf("[node_condition:%s=%s]", row.Type, row.FaultStatus)
				if a.Target != (resourceactions.TargetRef{Name: "gpu-1"}) || fmt.Sprint(a.Evidence) != wantEvidence {
					t.Errorf("%s: pointer %+v, want target gpu-1 and evidence %s", row.Type, a, wantEvidence)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s, %s: actions %v, want %v", row.Type, state.name, got, want)
			}
		}
	}

	notReady := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n"},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}},
	}
	for _, p := range DetectNodeProblems([]*corev1.Node{notReady}) {
		if p.ReviewedActions != nil {
			t.Errorf("%s carries actions %+v", p.Problem, p.ReviewedActions)
		}
	}
}
