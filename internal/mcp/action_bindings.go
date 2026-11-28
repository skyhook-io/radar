package mcp

import (
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// mcpToolActionBinding pairs a registered MCP tool with the concrete catalog
// ActionIDs it dispatches.
type mcpToolActionBinding struct {
	ActionIDs []pkgactions.ActionID
}

func addActionToolWithRegistry[In, Out any](
	registry *toolParamRegistry,
	s *mcpsdk.Server,
	t *mcpsdk.Tool,
	binding mcpToolActionBinding,
	h mcpsdk.ToolHandlerFor[In, Out],
) {
	registry.mu.Lock()
	registry.actions[t.Name] = binding
	registry.mu.Unlock()
	addToolWithRegistry(registry, s, t, h)
}

func singleMCPActionBinding(id pkgactions.ActionID) mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: []pkgactions.ActionID{id},
	}
}

// Shared verb-to-ActionID tables consumed by both actual MCP tool dispatch and
// live MCP dispatch coverage tests.
var (
	cronJobActionIDs = map[string]pkgactions.ActionID{
		"trigger": resourceactions.ActionCronJobTrigger,
		"suspend": pkgactions.ActionCronJobSuspend,
		"resume":  pkgactions.ActionCronJobResume,
	}

	nodeActionIDs = map[string]pkgactions.ActionID{
		"cordon":   resourceactions.ActionNodeCordon,
		"uncordon": resourceactions.ActionNodeUncordon,
		"drain":    resourceactions.ActionNodeDrain,
	}

	helmActionIDs = map[string]pkgactions.ActionID{
		"install":   resourceactions.ActionHelmInstall,
		"upgrade":   resourceactions.ActionHelmUpgrade,
		"rollback":  resourceactions.ActionHelmRollback,
		"uninstall": resourceactions.ActionHelmUninstall,
	}

	argoCDActionIDs = map[string]pkgactions.ActionID{
		"sync":      resourceactions.ActionArgoAppSync,
		"refresh":   resourceactions.ActionArgoAppRefresh,
		"terminate": resourceactions.ActionArgoAppTerminate,
		"rollback":  resourceactions.ActionArgoAppRollback,
		"suspend":   resourceactions.ActionArgoAppSuspend,
		"resume":    resourceactions.ActionArgoAppResume,
	}

	fluxActionVerbs = []string{"reconcile", "sync-with-source", "suspend", "resume"}
)

func sortedActionIDsFromMap(m map[string]pkgactions.ActionID) []pkgactions.ActionID {
	out := make([]pkgactions.ActionID, 0, len(m))
	for _, id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func manageWorkloadActionBinding() mcpToolActionBinding {
	ids := []pkgactions.ActionID{
		pkgactions.ActionDeploymentRestart,
		pkgactions.ActionStatefulSetRestart,
		pkgactions.ActionDaemonSetRestart,
		pkgactions.ActionRolloutRestart,
		pkgactions.ActionDeploymentScale,
		pkgactions.ActionStatefulSetScale,
		pkgactions.ActionRolloutScale,
		pkgactions.ActionDeploymentPause,
		pkgactions.ActionDeploymentResume,
		resourceactions.ActionDeploymentRollback,
		resourceactions.ActionStatefulSetRollback,
		resourceactions.ActionDaemonSetRollback,
		resourceactions.ActionRolloutRollback,
	}
	slices.Sort(ids)
	return mcpToolActionBinding{ActionIDs: ids}
}

func manageRolloutActionBinding() mcpToolActionBinding {
	ids := make([]pkgactions.ActionID, 0, len(rolloutActions))
	for _, op := range rolloutActions {
		ids = append(ids, op.ActionID)
	}
	slices.Sort(ids)
	return mcpToolActionBinding{ActionIDs: ids}
}

func manageCronJobActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{ActionIDs: sortedActionIDsFromMap(cronJobActionIDs)}
}

func manageNodeActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{ActionIDs: sortedActionIDsFromMap(nodeActionIDs)}
}

func manageHelmActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{ActionIDs: sortedActionIDsFromMap(helmActionIDs)}
}

func manageGitOpsActionBinding() mcpToolActionBinding {
	ids := sortedActionIDsFromMap(argoCDActionIDs)
	for _, verb := range fluxActionVerbs {
		ids = append(ids, resourceactions.FluxActionIDs(verb)...)
	}
	slices.Sort(ids)
	return mcpToolActionBinding{ActionIDs: ids}
}

func diagnoseActionBinding() mcpToolActionBinding {
	return singleMCPActionBinding(resourceactions.ActionTraceProbeInCluster)
}
