package mcp

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/server"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type manageSveltosInput struct {
	Action        string `json:"action" jsonschema:"pause or resume"`
	Kind          string `json:"kind" jsonschema:"Profile or ClusterProfile"`
	Name          string `json:"name" jsonschema:"profile name"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"Profile only, required"`
	DryRun        *bool  `json:"dry_run,omitempty" jsonschema:"preview only"`
	PreviewDigest string `json:"preview_digest,omitempty" jsonschema:"previewDigest from dry_run"`
}

var sveltosActions = map[string]resourceactions.ActionID{
	"clusterprofile/pause":  pkgactions.ActionSveltosClusterProfilePause,
	"clusterprofile/resume": pkgactions.ActionSveltosClusterProfileResume,
	"profile/pause":         pkgactions.ActionSveltosProfilePause,
	"profile/resume":        pkgactions.ActionSveltosProfileResume,
}

func handleManageSveltos(ctx context.Context, _ *mcp.CallToolRequest, in manageSveltosInput) (*mcp.CallToolResult, any, error) {
	if in.PreviewDigest != "" && in.DryRun != nil && *in.DryRun {
		return nil, nil, fmt.Errorf("preview_digest is only for applying a Sveltos action")
	}
	action := strings.ToLower(in.Action)
	id, ok := sveltosActions[strings.TrimSuffix(strings.ToLower(in.Kind), "s")+"/"+action]
	if !ok {
		return nil, nil, fmt.Errorf("use pause or resume with Profile or ClusterProfile")
	}
	engine := resourceactions.DefaultEngine()
	def, ok := engine.Lookup(id)
	if !ok {
		return nil, nil, fmt.Errorf("action unavailable")
	}
	if in.Name == "" {
		return nil, nil, fmt.Errorf("name is required")
	}
	if (def.Scope == pkgactions.ScopeCluster) != (in.Namespace == "") {
		return nil, nil, fmt.Errorf("set namespace for Profile and omit it for ClusterProfile")
	}
	previewOnly := in.DryRun != nil && *in.DryRun
	audit := auth.AuditActionDetails{
		Action: string(def.ID), Kind: def.Key.Kind, Group: def.Key.Group,
		Namespace: in.Namespace, Name: in.Name, Source: "mcp", Outcome: "rejected",
	}
	if !previewOnly {
		request := (&http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/mcp"}}).WithContext(ctx)
		defer func() { auth.AuditLogAction(request, audit) }()
	}
	admitted, ctx, err := k8s.BoundServingAdmission(ctx)
	if err != nil {
		return nil, nil, errNotConnected()
	}
	if admitted.APIUnreachable() {
		return nil, nil, k8s.ErrClusterUnreachable
	}
	policy, configured := server.WorkloadSourcePolicyFromContext(ctx)
	secured := policy.RequiresIdentity || cloud.Mode() || cloud.IsAuthenticatedTunnelRequest(ctx) || policy.AuthEnabled
	local, _ := ctx.Value(runtimeLocalCallerKey{}).(bool)
	shared := policy.SharedListener || (!configured && !local)
	caller, denial := server.ResourceActionCaller(ctx, def.SignInWhenShared && shared && !secured, secured, !previewOnly)
	if denial != nil {
		return nil, nil, denial
	}
	if def.Scope != pkgactions.ScopeCluster && !namespaceWithinPin(ctx, in.Namespace) {
		if pinExcludesVisible(ctx, []string{in.Namespace}) {
			return nil, nil, fmt.Errorf("outside Radar's namespace scope")
		}
		return nil, nil, fmt.Errorf("access denied")
	}
	if refusal := server.BlockedNamespaceActionRefusal(ctx, def, in.Namespace, in.Name); refusal != nil {
		return nil, nil, refusal
	}
	if !previewOnly && action == "resume" && in.PreviewDigest == "" {
		return nil, nil, fmt.Errorf("resume can remove deployed resources. Review dry_run=true first, then pass its previewDigest as preview_digest")
	}
	client := k8s.DynamicClientFromContext(ctx)
	if client == nil {
		return nil, nil, errNotConnected()
	}
	conn := k8s.BoundOrCurrent(ctx)
	target := pkgactions.TargetRef{Name: in.Name, Namespace: in.Namespace}
	call := resourceactions.ActionCall{
		CollectFacts: policy.CollectFacts,
		Client:       client,
		Target:       target,
		Now:          time.Now(),
		Caller:       caller,
		ResolveGVR: func(group, kind, resource string) (schema.GroupVersionResource, bool) {
			return conn.ServedGVR(group, resource)
		}}
	preview, failure := engine.Preview(ctx, def, call, pkgactions.PreviewRequest{Target: target})
	if failure != nil {
		return nil, nil, failure
	}
	response := map[string]any{"status": "ok", "action": action, "kind": def.Key.Kind, "name": in.Name, "outcome": "preview", "message": preview.Summary}
	if in.Namespace != "" {
		response["namespace"] = in.Namespace
	}
	if fact, ok := preview.Facts[pkgactions.FactGitOps]; ok {
		manager, err := fact.GitOps()
		if err != nil || fact.State != pkgactions.FactStateKnown {
			response["management"] = "Radar couldn’t verify GitOps ownership. A controller may undo this change."
		} else if manager != nil && len(manager.Controllers) > 0 {
			response["management"] = "A GitOps controller manages this profile and may undo this change."
		}
	}
	if previewOnly {
		response["dry_run"] = true
		response["previewDigest"] = preview.FromPreview.Digest
		return toJSONResult(response)
	}
	if in.PreviewDigest != "" && in.PreviewDigest != preview.FromPreview.Digest {
		return nil, nil, fmt.Errorf("the profile or action changed. Review dry_run=true again")
	}
	if !k8s.StillBound(ctx) {
		return nil, nil, fmt.Errorf("cluster connection changed. Preview again")
	}
	audit.InvocationID = "mcp-" + rand.Text()
	audit.SelectedUID = resourceactions.PreviewTargetUID(&preview.FromPreview)
	result, _, outcome, failure := engine.Execute(ctx, def, call, pkgactions.ExecuteRequest{Target: target, ExecutionID: audit.InvocationID, FromPreview: &preview.FromPreview})
	if outcome != "" {
		audit.Outcome = outcome
	}
	if failure != nil {
		return nil, nil, failure
	}
	message := preview.Summary
	if result.Outcome == pkgactions.OutcomeApplied {
		if action == "pause" {
			message = "Radar requested a pause. Work can continue until Sveltos sees it. " + message
		} else {
			message = "Radar removed the pause annotation. " + message
		}
	}
	if result.Outcome == pkgactions.OutcomeNoop {
		response["noChange"] = true
	}
	response["outcome"] = result.Outcome
	response["message"] = message
	return toJSONResult(response)
}
