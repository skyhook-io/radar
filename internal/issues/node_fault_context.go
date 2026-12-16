package issues

import (
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// factNodeFaultAcceleratorPods links a node fault issue to the Pods on that
// node that request GPUs or other accelerators, so the issue also shows up on
// them.
const factNodeFaultAcceleratorPods = "node_fault_accelerator_pods"

func nodeFaultAcceleratorPodsContext(p k8s.Detection) *issuesapi.DiagnosticContext {
	if p.Kind != "Node" || len(p.AffectedRefs) == 0 {
		return nil
	}
	return &issuesapi.DiagnosticContext{
		Role:  issuesapi.DiagnosticRoleAffected,
		Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factNodeFaultAcceleratorPods, "These Pods on this node request GPUs or other accelerators.", p.AffectedRefs)},
	}
}
