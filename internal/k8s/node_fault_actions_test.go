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
		name            string
		cordoned        bool
		nvsentinel      bool
		nvsentinelState string
		staleLabel      bool
		emptyQuarantine bool
		dryRun          bool
		quarantineTaint bool
		wantCordon      bool
		drainAllowed    bool
	}{
		{name: "schedulable", wantCordon: true, drainAllowed: true},
		{name: "cordoned by someone else", cordoned: true, drainAllowed: true},
		{name: "cordoned by NVSentinel", cordoned: true, nvsentinel: true},
		{name: "tainted, not cordoned, by an NVSentinel quarantine", nvsentinel: true, quarantineTaint: true, wantCordon: true},
		{name: "cordoned by NVSentinel with drain-failed", cordoned: true, nvsentinel: true, nvsentinelState: "drain-failed", drainAllowed: true},
		{name: "cordoned by NVSentinel with drain-stopped", cordoned: true, nvsentinel: true, nvsentinelState: "drain-stopped", drainAllowed: true},
		{name: "cordoned by hand during an NVSentinel dry-run quarantine", cordoned: true, nvsentinel: true, dryRun: true, drainAllowed: true},
		{name: "cordoned with only a leftover NVSentinel cordon label", cordoned: true, staleLabel: true, drainAllowed: true},
		{name: "cordoned with an empty NVSentinel quarantine", cordoned: true, emptyQuarantine: true, drainAllowed: true},
	}
	for _, row := range health.NodeFaultConditions {
		for _, state := range states {
			var labels, annotations map[string]string
			if state.nvsentinel {
				annotations = map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}
			}
			if state.nvsentinelState != "" {
				labels = map[string]string{"dgxc.nvidia.com/nvsentinel-state": state.nvsentinelState}
			}
			if state.dryRun {
				annotations["quarantineHealthEventDryRun"] = "True"
			}
			if state.emptyQuarantine {
				annotations = map[string]string{"quarantineHealthEvent": "[]"}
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
			if state.quarantineTaint {
				node.Spec.Taints = []corev1.Taint{{Key: "nvidia.com/gpu-error", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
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

	// A node being removed gets no pointers: cordon's preview refuses a
	// terminating node, and a drain would race the remover's own.
	now := metav1.Now()
	removing := map[string]*corev1.Node{
		"deleted":            {ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", DeletionTimestamp: &now, Finalizers: []string{"x"}}},
		"karpenter":          {ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"}, Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule}}}},
		"cluster autoscaler": {ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"}, Spec: corev1.NodeSpec{Taints: []corev1.Taint{{Key: "ToBeDeletedByClusterAutoscaler", Value: "1700000000", Effect: corev1.TaintEffectNoSchedule}}}},
	}
	for name, node := range removing {
		node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}, {Type: "GpuMemWatch", Status: corev1.ConditionTrue}}
		problems := DetectNodeProblems([]*corev1.Node{node})
		faults := 0
		for _, p := range problems {
			if p.Fault != nil {
				faults++
			}
			if p.ReviewedActions != nil {
				t.Errorf("node removed by %s: %s carries actions %+v", name, p.Problem, p.ReviewedActions)
			}
		}
		if faults != 1 {
			t.Errorf("node removed by %s: %d fault problems, want 1", name, faults)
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

func TestHyperPodPendingReplacementProblems(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", Labels: map[string]string{"sagemaker.amazonaws.com/node-health-status": "UnschedulablePendingReplacement"}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	if problems := DetectNodeProblems([]*corev1.Node{node}); len(problems) != 0 {
		t.Fatalf("a label dates no removal and is not a problem by itself: %+v", problems)
	}
	node.Status.Conditions[0].Status = corev1.ConditionUnknown
	node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{Type: "AcceleratedHardwareReady", Status: corev1.ConditionFalse})
	problems := DetectNodeProblems([]*corev1.Node{node})
	if len(problems) != 2 || problems[0].Problem != "NotReady" || problems[0].Severity != "critical" {
		t.Fatalf("problems %+v, want a critical NotReady and the fault", problems)
	}
	if actions := problems[1].ReviewedActions; len(actions) != 2 || actions[1].ActionID != resourceactions.ActionNodeDrain {
		t.Fatalf("actions %+v, want cordon and drain", actions)
	}
}
