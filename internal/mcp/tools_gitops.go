package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/gitops"
)

// GitOps tool input types

type manageGitOpsInput struct {
	Action    string `json:"action" jsonschema:"action: sync, refresh, terminate, rollback (Argo CD only), reconcile or sync-with-source (Flux), suspend, or resume"`
	Tool      string `json:"tool" jsonschema:"gitops tool: argocd or fluxcd"`
	Kind      string `json:"kind,omitempty" jsonschema:"resource kind (Flux only): kustomization, helmrelease, gitrepository, etc."`
	Namespace string `json:"namespace" jsonschema:"resource namespace"`
	Name      string `json:"name" jsonschema:"resource name"`

	// ArgoCD sync options (all optional; ignored for FluxCD).
	Revision    string   `json:"revision,omitempty" jsonschema:"sync: single-source branch/tag/SHA. Omit: pin matching compared revisions, else resolve at run time. Branches float on retry."`
	Prune       *bool    `json:"prune,omitempty" jsonschema:"sync/rollback — delete resources no longer in source. Default false."`
	DryRun      *bool    `json:"dry_run,omitempty" jsonschema:"sync/rollback — preview only, do not apply."`
	Force       *bool    `json:"force,omitempty" jsonschema:"sync only — kubectl --force; required for some immutable-field changes."`
	ApplyOnly   *bool    `json:"apply_only,omitempty" jsonschema:"sync only — skip PreSync/PostSync/SyncFail hooks."`
	SyncOptions []string `json:"sync_options,omitempty" jsonschema:"sync only — Argo SyncOption strings, e.g. Replace=true, ServerSideApply=true. Omit to use the Application's own syncPolicy.syncOptions; a list replaces them ([] = none). Include existing options you want to keep (e.g. CreateNamespace=true)."`

	// ArgoCD rollback options (rollback only).
	HistoryID *int64 `json:"history_id,omitempty" jsonschema:"rollback only — status.history[].id from get_resource Application (first is 0); auto-sync must be off; before Argo CD 2.12, rollback across a single-source/multi-source change or of a multi-source entry can deploy wrong revisions or render nothing; prune can delete resources."`
}

// GitOps tool handler

func handleManageGitOps(ctx context.Context, req *mcp.CallToolRequest, input manageGitOpsInput) (*mcp.CallToolResult, any, error) {
	dynClient := k8s.DynamicClientFromContext(ctx)
	if dynClient == nil {
		return nil, nil, errNotConnected()
	}

	tool := strings.ToLower(input.Tool)
	action := strings.ToLower(input.Action)

	// Loud-fail when an LLM caller attaches fields that don't apply to the
	// chosen action — silently dropping (e.g.) `force: true` from a suspend
	// call would let the model believe a safety-relevant flag took effect.
	if err := validateGitOpsActionInput(action, input); err != nil {
		return nil, nil, err
	}

	var result gitops.OperationResult
	var err error

	switch tool {
	case "argocd":
		if actionID, ok := argoCDActionIDs[action]; ok {
			if _, resolveErr := resolveCatalogActionID(actionID); resolveErr != nil {
				return nil, nil, resolveErr
			}
		}
		switch action {
		case "sync":
			result, err = gitops.SyncArgoApp(ctx, dynClient, input.Namespace, input.Name, gitops.ArgoSyncOptions{
				Revision:    input.Revision,
				Prune:       input.Prune,
				DryRun:      input.DryRun,
				Force:       input.Force,
				ApplyOnly:   input.ApplyOnly,
				SyncOptions: input.SyncOptions,
			})
		case "refresh":
			result, err = gitops.RefreshArgoApp(ctx, dynClient, input.Namespace, input.Name, "normal")
		case "terminate":
			result, err = gitops.TerminateArgoSync(ctx, dynClient, input.Namespace, input.Name)
		case "rollback":
			if input.HistoryID == nil || *input.HistoryID < 0 {
				return nil, nil, fmt.Errorf("rollback requires history_id (non-negative integer from Application status.history[].id)")
			}
			result, err = gitops.RollbackArgoApp(ctx, dynClient, input.Namespace, input.Name, gitops.ArgoRollbackOptions{
				ID:     *input.HistoryID,
				Prune:  input.Prune,
				DryRun: input.DryRun,
			})
		case "suspend":
			result, err = gitops.SetArgoAutoSync(ctx, dynClient, input.Namespace, input.Name, false)
		case "resume":
			result, err = gitops.SetArgoAutoSync(ctx, dynClient, input.Namespace, input.Name, true)
		default:
			return nil, nil, fmt.Errorf("unknown ArgoCD action %q: must be sync, refresh, terminate, rollback, suspend, or resume", action)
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
		if action == "reconcile" || action == "suspend" || action == "resume" || (action == "sync-with-source" && entry.Kind != "Alert") {
			if _, ok := resourceactions.Default().Resolve(entry.GVR.Group, entry.Kind, action); !ok {
				return nil, nil, fmt.Errorf("action %q is not registered for Flux %s", action, entry.Kind)
			}
		}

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
		return nil, nil, fmt.Errorf("unknown tool %q: must be argocd or fluxcd", input.Tool)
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
	var u used
	switch action {
	case "sync":
		u = used{revision: true, prune: true, dryRun: true, force: true, applyOnly: true, syncOptions: true}
	case "rollback":
		u = used{prune: true, dryRun: true, historyID: true}
	case "refresh", "terminate", "reconcile", "sync-with-source", "suspend", "resume":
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
