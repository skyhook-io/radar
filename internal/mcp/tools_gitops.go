package mcp

import (
	"context"
	"crypto/rand"
	"errors"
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
	"github.com/skyhook-io/radar/pkg/gitops"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GitOps tool input types

type manageGitOpsInput struct {
	Action    string `json:"action" jsonschema:"action: sync, refresh, terminate, rollback (Argo CD only), reconcile or sync-with-source (Flux), suspend, or resume; Sveltos: pause or resume"`
	Tool      string `json:"tool" jsonschema:"gitops tool: argocd, fluxcd or sveltos"`
	Kind      string `json:"kind,omitempty" jsonschema:"Flux kind or Sveltos Profile/ClusterProfile"`
	Namespace string `json:"namespace,omitempty" jsonschema:"required except for ClusterProfile"`
	Name      string `json:"name" jsonschema:"resource name"`

	PreviewDigest string `json:"preview_digest,omitempty" jsonschema:"Sveltos resume: required to apply. Copy previewDigest from dry_run=true."`

	// ArgoCD sync options (all optional; ignored for FluxCD).
	Revision    string   `json:"revision,omitempty" jsonschema:"sync: single-source branch/tag/SHA. Omit: pin matching compared revisions, else resolve at run time. Branches float on retry."`
	Prune       *bool    `json:"prune,omitempty" jsonschema:"sync/rollback — delete resources no longer in source. Default false."`
	DryRun      *bool    `json:"dry_run,omitempty" jsonschema:"Sveltos pause/resume or sync/rollback — preview only, do not apply."`
	Force       *bool    `json:"force,omitempty" jsonschema:"sync only — kubectl --force; required for some immutable-field changes."`
	ApplyOnly   *bool    `json:"apply_only,omitempty" jsonschema:"sync only — skip PreSync/PostSync/SyncFail hooks."`
	SyncOptions []string `json:"sync_options,omitempty" jsonschema:"sync only — Argo SyncOption strings, e.g. Replace=true, ServerSideApply=true. Omit to use the Application's own syncPolicy.syncOptions; a list replaces them ([] = none). Include existing options you want to keep (e.g. CreateNamespace=true)."`

	// ArgoCD rollback options (rollback only).
	HistoryID *int64 `json:"history_id,omitempty" jsonschema:"rollback only — status.history[].id from get_resource Application (first is 0); auto-sync must be off; before Argo CD 2.12, rollback across a single-source/multi-source change or of a multi-source entry can deploy wrong revisions or render nothing; prune can delete resources."`
}

// GitOps tool handler

func handleManageGitOps(ctx context.Context, req *mcp.CallToolRequest, input manageGitOpsInput) (*mcp.CallToolResult, any, error) {
	tool := strings.ToLower(input.Tool)
	action := strings.ToLower(input.Action)

	// Loud-fail when an LLM caller attaches fields that don't apply to the
	// chosen action — silently dropping (e.g.) `force: true` from a suspend
	// call would let the model believe a safety-relevant flag took effect.
	if err := validateGitOpsActionInput(action, input); err != nil {
		return nil, nil, err
	}

	if tool == "sveltos" {
		return manageSveltos(ctx, input, action)
	}
	if input.Namespace == "" {
		return nil, nil, fmt.Errorf("namespace is required")
	}

	dynClient := k8s.DynamicClientFromContext(ctx)
	if dynClient == nil {
		return nil, nil, errNotConnected()
	}

	var result gitops.OperationResult
	var err error

	switch tool {
	case "argocd":
		actionID, ok := argoCDActionIDs[action]
		if !ok {
			return nil, nil, fmt.Errorf("unknown ArgoCD action %q: must be sync, refresh, terminate, rollback, suspend, or resume", action)
		}
		switch actionID {
		case resourceactions.ActionArgoAppSync:
			result, err = gitops.SyncArgoApp(ctx, dynClient, input.Namespace, input.Name, gitops.ArgoSyncOptions{
				Revision:    input.Revision,
				Prune:       input.Prune,
				DryRun:      input.DryRun,
				Force:       input.Force,
				ApplyOnly:   input.ApplyOnly,
				SyncOptions: input.SyncOptions,
			})
		case resourceactions.ActionArgoAppRefresh:
			result, err = gitops.RefreshArgoApp(ctx, dynClient, input.Namespace, input.Name, "normal")
		case resourceactions.ActionArgoAppTerminate:
			result, err = gitops.TerminateArgoSync(ctx, dynClient, input.Namespace, input.Name)
		case resourceactions.ActionArgoAppRollback:
			if input.HistoryID == nil || *input.HistoryID < 0 {
				return nil, nil, fmt.Errorf("rollback requires history_id (non-negative integer from Application status.history[].id)")
			}
			result, err = gitops.RollbackArgoApp(ctx, dynClient, input.Namespace, input.Name, gitops.ArgoRollbackOptions{
				ID:     *input.HistoryID,
				Prune:  input.Prune,
				DryRun: input.DryRun,
			})
		case resourceactions.ActionArgoAppSuspend:
			result, err = gitops.SetArgoAutoSync(ctx, dynClient, input.Namespace, input.Name, false)
		case resourceactions.ActionArgoAppResume:
			result, err = gitops.SetArgoAutoSync(ctx, dynClient, input.Namespace, input.Name, true)
		}

	case "fluxcd":
		if input.Kind == "" {
			return nil, nil, fmt.Errorf("kind is required for FluxCD operations (e.g. kustomization, helmrelease, gitrepository)")
		}
		entry, resolveErr := gitops.ResolveFluxKind(input.Kind)
		if resolveErr != nil {
			return nil, nil, resolveErr
		}
		entry = entry.Served(k8s.ServedGVRFor(ctx))

		switch action {
		case "reconcile":
			result, err = gitops.ReconcileFlux(ctx, dynClient, entry, input.Namespace, input.Name)
		case "sync-with-source":
			result, err = gitops.SyncFluxWithSource(ctx, dynClient, input.Kind, input.Namespace, input.Name, k8s.ServedGVRFor(ctx))
		case "suspend":
			result, err = gitops.SetFluxSuspend(ctx, dynClient, entry, input.Namespace, input.Name, true)
		case "resume":
			result, err = gitops.SetFluxSuspend(ctx, dynClient, entry, input.Namespace, input.Name, false)
		default:
			return nil, nil, fmt.Errorf("unknown FluxCD action %q: must be reconcile, sync-with-source, suspend, or resume", action)
		}

	default:
		return nil, nil, fmt.Errorf("unknown tool %q: must be argocd, fluxcd or sveltos", input.Tool)
	}

	if err != nil {
		if tool == "argocd" && errors.Is(err, gitops.ErrAutoSyncEnabled) {
			return nil, nil, fmt.Errorf("%w (MCP: manage_gitops with tool=argocd and action=suspend)", err)
		}
		var denied *gitops.PermissionDenied
		var admission *gitops.AdmissionDenied
		var body map[string]any
		switch {
		case errors.As(err, &denied):
			body = map[string]any{"error": denied.Summary(), "error_code": "rbac_denied", "verb": denied.Verb, "group": denied.Group, "resource": denied.Resource, "namespace": denied.Namespace, "name": denied.Name, "kind": denied.Kind}
		case errors.As(err, &admission):
			body = map[string]any{"error": admission.Summary(), "error_code": "admission_denied"}
		}
		if body != nil {
			body["raw_error"] = err.Error()
			var partial *gitops.PartialSyncError
			if errors.As(err, &partial) {
				body["note"] = partial.Note()
			}
			response, _, marshalErr := toJSONResult(body)
			if marshalErr != nil {
				return nil, nil, marshalErr
			}
			response.SetError(err)
			return response, nil, nil
		}
		return nil, nil, err
	}
	if tool == "argocd" && action == "rollback" {
		if input.DryRun != nil && *input.DryRun {
			result.Message = fmt.Sprintf("Rollback dry-run to history #%d initiated for ArgoCD Application %s/%s — preview only; no changes will be applied", *input.HistoryID, input.Namespace, input.Name)
		} else {
			result.Message += ". Auto-sync is off. Later changes can still cause drift. Syncing or using manage_gitops with tool=argocd and action=resume deploys current Git and can undo the rollback."
		}
	}

	resp := map[string]any{
		"status":  "ok",
		"message": result.Message,
	}
	if result.RequestedAt != "" {
		resp["requestedAt"] = result.RequestedAt
	}
	if result.NoChange {
		resp["noChange"] = true
	}
	return toJSONResult(resp)
}

// validateGitOpsActionInput rejects option fields not consumed by the chosen
// action so an LLM caller doesn't silently pass `force: true` to a suspend
// and believe it took effect.
func validateGitOpsActionInput(action string, in manageGitOpsInput) error {
	type used struct {
		revision, prune, dryRun, force, applyOnly, syncOptions, historyID bool
	}
	if in.PreviewDigest != "" && (!strings.EqualFold(in.Tool, "sveltos") || in.DryRun != nil && *in.DryRun) {
		return fmt.Errorf("preview_digest is only for applying a Sveltos action")
	}
	var u used
	switch action {
	case "sync":
		u = used{revision: true, prune: true, dryRun: true, force: true, applyOnly: true, syncOptions: true}
	case "rollback":
		u = used{prune: true, dryRun: true, historyID: true}
	case "pause", "resume":
		u.dryRun = strings.EqualFold(in.Tool, "sveltos")
	case "refresh", "terminate", "reconcile", "sync-with-source", "suspend":
		// none — all option fields are ignored
	default:
		// Unknown action — let the action switch below produce the canonical error.
		return nil
	}
	var rejected []string
	if !u.revision && in.Revision != "" {
		rejected = append(rejected, "revision")
	}
	if !u.prune && in.Prune != nil {
		rejected = append(rejected, "prune")
	}
	if !u.dryRun && in.DryRun != nil {
		rejected = append(rejected, "dry_run")
	}
	if !u.force && in.Force != nil {
		rejected = append(rejected, "force")
	}
	if !u.applyOnly && in.ApplyOnly != nil {
		rejected = append(rejected, "apply_only")
	}
	if !u.syncOptions && in.SyncOptions != nil {
		rejected = append(rejected, "sync_options")
	}
	if !u.historyID && in.HistoryID != nil {
		rejected = append(rejected, "history_id")
	}
	if len(rejected) > 0 {
		return fmt.Errorf("action %q does not accept fields: %s", action, strings.Join(rejected, ", "))
	}
	return nil
}

var sveltosActions = map[string]resourceactions.ActionID{
	"clusterprofile/pause":  pkgactions.ActionSveltosClusterProfilePause,
	"clusterprofile/resume": pkgactions.ActionSveltosClusterProfileResume,
	"profile/pause":         pkgactions.ActionSveltosProfilePause,
	"profile/resume":        pkgactions.ActionSveltosProfileResume,
}

func manageSveltos(ctx context.Context, in manageGitOpsInput, action string) (*mcp.CallToolResult, any, error) {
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
