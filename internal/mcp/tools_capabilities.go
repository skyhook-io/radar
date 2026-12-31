package mcp

import (
	"context"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// toolRequiredCRDs maps CRD-backed tools to the API kinds that make them
// usable. A tool is omitted from tools/list only when discovery has settled
// and confirmed every one of its required kinds absent; while discovery is
// unavailable, failed, or incomplete for any of those groups, the tool stays
// listed (fail-open). Handlers remain registered so direct tools/call behaves
// unchanged. Clients list tools when they connect, so a tool appears on the
// next connection after its CRD is installed or after a context switch.
var toolRequiredCRDs = buildToolRequiredCRDs()

func buildToolRequiredCRDs() map[string][]schema.GroupKind {
	gitopsKinds := []schema.GroupKind{
		{Group: "argoproj.io", Kind: "Application"},
		{Group: gitops.FluxOperatorGroup, Kind: "FluxInstance"},
		{Group: gitops.FluxOperatorGroup, Kind: "ResourceSet"},
		{Group: gitops.FluxOperatorGroup, Kind: "ResourceSetInputProvider"},
	}
	for _, entry := range gitops.FluxKinds() {
		gitopsKinds = append(gitopsKinds, schema.GroupKind{
			Group: entry.GVR.Group,
			Kind:  entry.Kind,
		})
	}
	return map[string][]schema.GroupKind{
		"list_vulnerabilities": {{Group: aicontext.TrivyGroup, Kind: "VulnerabilityReport"}},
		"manage_rollout":       {{Group: "argoproj.io", Kind: "Rollout"}},
		"manage_gitops":        gitopsKinds,
		"manage_sveltos": {
			{Group: sveltos.ConfigGroup, Kind: "Profile"},
			{Group: sveltos.ConfigGroup, Kind: "ClusterProfile"},
		},
	}
}

// filterToolsByClusterCapabilities leaves CRD-backed integration tools out of
// tools/list when the connected cluster is confirmed not to serve any of their
// backing CRDs.
func filterToolsByClusterCapabilities(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if method != "tools/list" || err != nil {
			return res, err
		}
		list, ok := res.(*mcp.ListToolsResult)
		if !ok || len(list.Tools) == 0 {
			return res, err
		}
		discovery := k8s.BoundOrCurrent(ctx).Discovery()
		if discovery == nil {
			return res, err
		}
		var hidden map[string]bool
		for _, tool := range list.Tools {
			required := toolRequiredCRDs[tool.Name]
			if len(required) == 0 {
				continue
			}
			if discovery.AllKindsConfirmedAbsent(required...) {
				if hidden == nil {
					hidden = make(map[string]bool, len(toolRequiredCRDs))
				}
				hidden[tool.Name] = true
			}
		}
		if len(hidden) == 0 {
			return res, err
		}
		list.Tools = slices.DeleteFunc(slices.Clone(list.Tools), func(t *mcp.Tool) bool { return hidden[t.Name] })
		return res, err
	}
}
