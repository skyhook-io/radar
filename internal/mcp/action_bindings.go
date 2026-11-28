package mcp

import (
	"fmt"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// mcpToolActionBinding pairs a registered MCP tool with the concrete catalog
// ActionIDs it dispatches and an optional live argument resolver.
type mcpToolActionBinding struct {
	ActionIDs []pkgactions.ActionID
	Resolve   func(args map[string]any) (resourceactions.Entry, bool)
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
		Resolve: func(map[string]any) (resourceactions.Entry, bool) {
			return resourceactions.Default().LookupByID(id)
		},
	}
}

func resolveCatalogActionID(id pkgactions.ActionID) (resourceactions.Entry, error) {
	entry, ok := resourceactions.Default().LookupByID(id)
	if !ok {
		return resourceactions.Entry{}, fmt.Errorf("resource action %q is not registered", id)
	}
	return entry, nil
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

func stringArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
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
	return mcpToolActionBinding{
		ActionIDs: ids,
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			kind := normalizeWorkloadKind(stringArg(args, "kind"))
			if kind == "" {
				return resourceactions.Entry{}, false
			}
			action := strings.ToLower(stringArg(args, "action"))
			return resourceactions.Default().ResolveUnqualified(kind, action)
		},
	}
}

func manageRolloutActionBinding() mcpToolActionBinding {
	ids := make([]pkgactions.ActionID, 0, len(rolloutActions))
	for _, op := range rolloutActions {
		ids = append(ids, op.ActionID)
	}
	slices.Sort(ids)
	return mcpToolActionBinding{
		ActionIDs: ids,
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			op, ok := rolloutActions[strings.ToLower(stringArg(args, "action"))]
			if !ok {
				return resourceactions.Entry{}, false
			}
			return resourceactions.Default().LookupByID(op.ActionID)
		},
	}
}

func manageCronJobActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: sortedActionIDsFromMap(cronJobActionIDs),
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			id, ok := cronJobActionIDs[strings.ToLower(stringArg(args, "action"))]
			if !ok {
				return resourceactions.Entry{}, false
			}
			return resourceactions.Default().LookupByID(id)
		},
	}
}

func manageNodeActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: sortedActionIDsFromMap(nodeActionIDs),
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			id, ok := nodeActionIDs[strings.ToLower(stringArg(args, "action"))]
			if !ok {
				return resourceactions.Entry{}, false
			}
			return resourceactions.Default().LookupByID(id)
		},
	}
}

func manageHelmActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: sortedActionIDsFromMap(helmActionIDs),
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			id, ok := helmActionIDs[strings.ToLower(stringArg(args, "action"))]
			if !ok {
				return resourceactions.Entry{}, false
			}
			return resourceactions.Default().LookupByID(id)
		},
	}
}

func manageGitOpsActionBinding() mcpToolActionBinding {
	ids := sortedActionIDsFromMap(argoCDActionIDs)
	for _, verb := range fluxActionVerbs {
		ids = append(ids, resourceactions.FluxActionIDs(verb)...)
	}
	slices.Sort(ids)
	return mcpToolActionBinding{
		ActionIDs: ids,
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			tool := strings.ToLower(stringArg(args, "tool"))
			action := strings.ToLower(stringArg(args, "action"))
			switch tool {
			case "argocd":
				id, ok := argoCDActionIDs[action]
				if !ok {
					return resourceactions.Entry{}, false
				}
				return resourceactions.Default().LookupByID(id)
			case "fluxcd":
				kindEntry, err := gitops.ResolveFluxKind(stringArg(args, "kind"))
				if err != nil {
					return resourceactions.Entry{}, false
				}
				return resourceactions.Default().Resolve(kindEntry.GVR.Group, kindEntry.Kind, action)
			default:
				return resourceactions.Entry{}, false
			}
		},
	}
}

func diagnoseActionBinding() mcpToolActionBinding {
	return mcpToolActionBinding{
		ActionIDs: []pkgactions.ActionID{resourceactions.ActionTraceProbeInCluster},
		Resolve: func(args map[string]any) (resourceactions.Entry, bool) {
			inCluster, _ := args["in_cluster"].(bool)
			if !inCluster {
				return resourceactions.Entry{}, false
			}
			return resourceactions.Default().LookupByID(resourceactions.ActionTraceProbeInCluster)
		},
	}
}
