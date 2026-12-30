package issues

import (
	"fmt"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceactions"
)

// Each fault on a node is its own node_fault row and keeps its own pointers,
// flat and grouped; other node Issues carry none.
func TestNodeFaultRowsKeepTheirReviewedActions(t *testing.T) {
	node := resourceactions.TargetRef{Name: "gpu-1"}
	pointer := func(id resourceactions.ActionID, evidence string) issuesapi.ReviewedAction {
		return issuesapi.ReviewedAction{ActionID: id, Target: node, Evidence: []string{evidence}}
	}
	p := &fakeProvider{problems: []k8s.Detection{
		{Kind: "Node", Name: "gpu-1", Severity: "critical", Reason: "KernelDeadlock", Fingerprint: "node:KernelDeadlock",
			ReviewedActions: []issuesapi.ReviewedAction{pointer(resourceactions.ActionNodeCordon, "node_condition:KernelDeadlock=True")}},
		{Kind: "Node", Name: "gpu-1", Severity: "critical", Reason: "GpuMemWatch", Fingerprint: "node:GpuMemWatch",
			ReviewedActions: []issuesapi.ReviewedAction{
				pointer(resourceactions.ActionNodeCordon, "node_condition:GpuMemWatch=True"),
				pointer(resourceactions.ActionNodeDrain, "node_condition:GpuMemWatch=True"),
			}},
		{Kind: "Node", Name: "gpu-2", Severity: "critical", Reason: "NotReady"},
	}}
	want := map[string]string{
		"gpu-1/KernelDeadlock": "[{core/Node/cordon { gpu-1} [node_condition:KernelDeadlock=True]}]",
		"gpu-1/GpuMemWatch":    "[{core/Node/cordon { gpu-1} [node_condition:GpuMemWatch=True]} {core/Node/drain { gpu-1} [node_condition:GpuMemWatch=True]}]",
		"gpu-2/NotReady":       "[]",
	}
	for _, grouped := range []bool{false, true} {
		got := map[string]string{}
		for _, i := range Compose(p, Filters{Limit: NoLimit, Grouped: grouped}) {
			got[i.Name+"/"+i.Reason] = fmt.Sprint(i.ReviewedActions)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("grouped=%v\n got  %v\n want %v", grouped, got, want)
		}
	}
}
