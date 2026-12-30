package mcp

import (
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/resourceactions"
)

// mcpToolActionBinding pairs a registered MCP tool with the concrete catalog
// ActionIDs it dispatches.
type mcpToolActionBinding struct {
	ActionIDs []resourceactions.ActionID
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

func singleMCPActionBinding(id resourceactions.ActionID) mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: []resourceactions.ActionID{id},
	}
}

// Shared verb-to-ActionID dispatch tables consumed by both live MCP tool
// dispatch and tool registration bindings.
var (
	cronJobActionIDs = map[string]resourceactions.ActionID{
		"trigger": resourceactions.ActionCronJobTrigger,
		"suspend": resourceactions.ActionCronJobSuspend,
		"resume":  resourceactions.ActionCronJobResume,
	}

	nodeActionIDs = map[string]resourceactions.ActionID{
		"cordon":   resourceactions.ActionNodeCordon,
		"uncordon": resourceactions.ActionNodeUncordon,
		"drain":    resourceactions.ActionNodeDrain,
	}

	helmActionIDs = map[string]resourceactions.ActionID{
		"install":   resourceactions.ActionHelmInstall,
		"upgrade":   resourceactions.ActionHelmUpgrade,
		"rollback":  resourceactions.ActionHelmRollback,
		"uninstall": resourceactions.ActionHelmUninstall,
	}

	argoCDActionIDs = map[string]resourceactions.ActionID{
		"sync":      resourceactions.ActionArgoAppSync,
		"refresh":   resourceactions.ActionArgoAppRefresh,
		"terminate": resourceactions.ActionArgoAppTerminate,
		"rollback":  resourceactions.ActionArgoAppRollback,
		"suspend":   resourceactions.ActionArgoAppSuspend,
		"resume":    resourceactions.ActionArgoAppResume,
	}
)

// Flux verbs exposed by manage_gitops. The provider supplies each verb’s supported kinds.
var fluxActionVerbs = []string{"reconcile", "sync-with-source", "suspend", "resume"}

func sortedActionIDsFromMap(m map[string]resourceactions.ActionID) []resourceactions.ActionID {
	out := make([]resourceactions.ActionID, 0, len(m))
	for _, id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func manageWorkloadActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: resourceactions.Default().FamilyActionIDs(
			resourceactions.FamilyRestart,
			resourceactions.FamilyScale,
			resourceactions.FamilyDeploymentPause,
			resourceactions.FamilyWorkloadRollback,
		),
	}
}

func manageRolloutActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: resourceactions.Default().FamilyActionIDs(resourceactions.FamilyRolloutDelivery),
	}
}

func manageSveltosActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{ActionIDs: resourceactions.Default().FamilyActionIDs(resourceactions.FamilySveltos)}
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
