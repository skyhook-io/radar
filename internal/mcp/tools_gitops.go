package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/sveltosaction"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// GitOps tool input types

type manageGitOpsInput struct {
	Action          string  `json:"action" jsonschema:"sync, refresh, terminate, rollback (Argo CD), reconcile/sync-with-source (Flux), suspend (Argo/Flux), pause (Sveltos), or resume"`
	Tool            string  `json:"tool" jsonschema:"argocd, fluxcd, or sveltos"`
	Kind            string  `json:"kind,omitempty" jsonschema:"Flux kind (kustomization, helmrelease, ...) or Sveltos (ClusterProfile, Profile)"`
	Namespace       string  `json:"namespace,omitempty" jsonschema:"resource namespace (omit for ClusterProfile)"`
	Name            string  `json:"name" jsonschema:"resource name"`
	ResourceVersion *string `json:"resource_version,omitempty" jsonschema:"Sveltos only: reviewed resourceVersion; omit to bind to read"`
	UID             *string `json:"uid,omitempty" jsonschema:"Sveltos only: reviewed UID; omit to skip check"`

	// ArgoCD sync options (all optional; ignored for FluxCD/Sveltos).
	Revision    string   `json:"revision,omitempty" jsonschema:"sync: single-source branch/tag/SHA. Omit: pin matching compared revisions, else resolve at run time. Branches float on retry."`
	Prune       *bool    `json:"prune,omitempty" jsonschema:"sync/rollback — delete resources no longer in source. Default false."`
	DryRun      *bool    `json:"dry_run,omitempty" jsonschema:"sync/rollback — preview only, do not apply."`
	Force       *bool    `json:"force,omitempty" jsonschema:"sync only — kubectl --force; required for some immutable-field changes."`
	ApplyOnly   *bool    `json:"apply_only,omitempty" jsonschema:"sync only — skip PreSync/PostSync/SyncFail hooks."`
	SyncOptions []string `json:"sync_options,omitempty" jsonschema:"sync only — Argo SyncOption strings, e.g. Replace=true, ServerSideApply=true. Omit to use the Application's own syncPolicy.syncOptions; a list replaces them ([] = none). Include existing options you want to keep (e.g. CreateNamespace=true)."`

	// ArgoCD rollback options (rollback only).
	HistoryID *int64 `json:"history_id,omitempty" jsonschema:"rollback only — status.history[].id from get_resource Application (first is 0); auto-sync must be off; before Argo CD 2.12, rollback across a single-source/multi-source change or of a multi-source entry can deploy wrong revisions or render nothing; prune can delete resources."`
}

// manageGitOpsInputSchema keeps resource_version and uid as non-nullable strings
// so explicit JSON null is rejected as invalid input on every tool instead of
// silently decoding to nil like an omitted field.
func manageGitOpsInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[manageGitOpsInput](nil)
	if err != nil {
		panic(err)
	}
	for _, field := range []string{"resource_version", "uid"} {
		schema.Properties[field].Type = "string"
		schema.Properties[field].Types = nil
	}
	return schema
}

// GitOps tool handler

func handleManageGitOps(ctx context.Context, req *mcp.CallToolRequest, input manageGitOpsInput) (*mcp.CallToolResult, any, error) {
	_, wasBound := k8s.AdmissionFrom(ctx)
	_, boundCtx, admitErr := k8s.BoundServingAdmission(ctx)
	if admitErr != nil {
		if serving, hasServing := k8s.ServingAdmission(); hasServing {
			if captured, hasCaptured := k8s.AdmissionFrom(boundCtx); hasCaptured &&
				captured.Connection() == serving.Connection() && captured.ID() == serving.ID() {
				return nil, nil, readErrorf(readreason.ReadError, "Radar is busy updating cluster configuration; no change was applied — retry in a moment.")
			}
			if wasBound {
				return nil, nil, readErrorf(readreason.ConnectionChanged, "Radar's cluster connection changed (a context switch or reconnect); no change was applied.")
			}
		}
		return nil, nil, errNotConnected()
	}
	ctx = boundCtx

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
		if strings.TrimSpace(input.Namespace) == "" {
			return nil, nil, fmt.Errorf("namespace is required for ArgoCD operations")
		}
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
		if strings.TrimSpace(input.Namespace) == "" {
			return nil, nil, fmt.Errorf("namespace is required for FluxCD operations")
		}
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

	case "sveltos":
		var paused bool
		switch action {
		case "pause":
			paused = true
		case "resume":
			paused = false
		default:
			return nil, nil, fmt.Errorf("unknown Sveltos action %q: must be pause or resume", action)
		}
		return handleSveltosManageGitOps(ctx, dynClient, input, paused)

	default:
		return nil, nil, fmt.Errorf("unknown tool %q: must be argocd, fluxcd, or sveltos", input.Tool)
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

func handleSveltosManageGitOps(ctx context.Context, dynClient dynamic.Interface, input manageGitOpsInput, paused bool) (*mcp.CallToolResult, any, error) {
	var canonicalKind, resource string
	switch strings.ToLower(strings.TrimSpace(input.Kind)) {
	case "clusterprofile":
		canonicalKind = sveltosaction.KindClusterProfile
		resource = "clusterprofiles"
	case "profile":
		canonicalKind = sveltosaction.KindProfile
		resource = "profiles"
	default:
		return nil, nil, fmt.Errorf("kind for Sveltos must be ClusterProfile or Profile (got %q)", input.Kind)
	}

	namespace := strings.TrimSpace(input.Namespace)
	if canonicalKind == sveltosaction.KindClusterProfile {
		if namespace != "" {
			return nil, nil, fmt.Errorf("ClusterProfile is cluster-scoped; omit namespace")
		}
	} else {
		if namespace == "" {
			return nil, nil, fmt.Errorf("namespace is required for Sveltos Profile")
		}
		if !namespaceWithinPin(ctx, namespace) {
			return nil, nil, fmt.Errorf("%s: namespace %q is outside Radar's --namespace-scope pin", ReasonOutsideNamespacePin, namespace)
		}
	}

	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, nil, fmt.Errorf("name is required for Sveltos %s", canonicalKind)
	}

	target := name
	if namespace != "" {
		target = namespace + "/" + name
	}

	var expectedRV string
	if input.ResourceVersion != nil {
		expectedRV = *input.ResourceVersion
		if expectedRV == "" {
			return nil, nil, fmt.Errorf("resource_version must not be empty when provided (omit to bind to the version read)")
		}
	}
	var expectedUID string
	if input.UID != nil {
		expectedUID = *input.UID
		if expectedUID == "" {
			return nil, nil, fmt.Errorf("uid must not be empty when provided (omit to skip UID check)")
		}
	}

	res, err := sveltosaction.SetProfilePaused(ctx, dynClient, canonicalKind, namespace, name, expectedRV, expectedUID, paused)
	if err != nil {
		switch {
		case errors.Is(err, sveltosaction.ErrNotFound):
			return nil, nil, fmt.Errorf("Sveltos %s %s not found", canonicalKind, target)
		case errors.Is(err, sveltosaction.ErrReadForbidden):
			return nil, nil, fmt.Errorf("permission denied: cannot get Sveltos %s %s (requires get on %s.%s)", canonicalKind, target, resource, sveltos.ConfigGroup)
		case errors.Is(err, sveltosaction.ErrPatchForbidden):
			return nil, nil, fmt.Errorf("permission denied: cannot patch Sveltos %s %s (requires patch on %s.%s)", canonicalKind, target, resource, sveltos.ConfigGroup)
		case errors.Is(err, sveltosaction.ErrTerminating):
			return nil, nil, fmt.Errorf("conflict: Sveltos %s %s is being deleted; a terminating profile can only be resumed while paused", canonicalKind, target)
		case errors.Is(err, sveltosaction.ErrVersionChanged):
			return nil, nil, fmt.Errorf("conflict: Sveltos %s %s changed since it was read; review the current profile and retry", canonicalKind, target)
		case errors.Is(err, sveltosaction.ErrReadFailed):
			return nil, nil, fmt.Errorf("could not read Sveltos %s %s: %w", canonicalKind, target, err)
		default:
			return nil, nil, fmt.Errorf("could not change Sveltos %s %s: %w", canonicalKind, target, err)
		}
	}

	if res.Paused != paused {
		if paused {
			return nil, nil, fmt.Errorf("Kubernetes returned Sveltos %s %s without the pause annotation (resourceVersion %s)", canonicalKind, target, res.ResourceVersion)
		}
		return nil, nil, fmt.Errorf("Kubernetes returned Sveltos %s %s with the pause annotation still set (resourceVersion %s)", canonicalKind, target, res.ResourceVersion)
	}

	var message string
	switch {
	case paused && res.NoChange:
		message = fmt.Sprintf("The pause annotation was already set on Sveltos %s %s (resourceVersion %s). Profile edits wait until you resume, new matching clusters get nothing, and existing clusters keep reconciling the last profile configuration they received (changes to already-referenced ConfigMaps or Secrets, retries, and enabled drift correction continue).", canonicalKind, target, res.ResourceVersion)
	case paused:
		message = fmt.Sprintf("Set the pause annotation on Sveltos %s %s (resourceVersion %s); Sveltos stops applying profile changes once its controller sees it. Profile edits wait until you resume, new matching clusters get nothing, and existing clusters keep reconciling the last profile configuration they received (changes to already-referenced ConfigMaps or Secrets, retries, and enabled drift correction continue).", canonicalKind, target, res.ResourceVersion)
	case res.NoChange:
		message = fmt.Sprintf("The pause annotation was already absent on Sveltos %s %s (resourceVersion %s).", canonicalKind, target, res.ResourceVersion)
	case res.Terminating:
		message = fmt.Sprintf("Removed the pause annotation from Sveltos %s %s (resourceVersion %s). Sveltos can now finish deleting this profile and clean up once its controller sees the change; any separate controller suspension stays in place.", canonicalKind, target, res.ResourceVersion)
	default:
		message = fmt.Sprintf("Removed the pause annotation from Sveltos %s %s (resourceVersion %s). Sveltos resumes matching clusters and applying the current profile in its sync mode once its controller sees the change (including cleanup of former targets); any separate controller suspension stays in place.", canonicalKind, target, res.ResourceVersion)
	}

	resp := map[string]any{
		"status":          "ok",
		"message":         message,
		"resourceVersion": res.ResourceVersion,
		"paused":          res.Paused,
	}
	if res.NoChange {
		resp["noChange"] = true
	}
	return toJSONResult(resp)
}

// validateGitOpsActionInput rejects option fields not consumed by the chosen
// action so an LLM caller doesn't silently pass `force: true` to a suspend
// and believe it took effect.
func validateGitOpsActionInput(action string, in manageGitOpsInput) error {
	type used struct {
		revision, prune, dryRun, force, applyOnly, syncOptions, historyID, resourceVersion, uid bool
	}
	var u used
	tool := strings.ToLower(in.Tool)
	if tool == "sveltos" {
		switch action {
		case "pause", "resume":
			u = used{resourceVersion: true, uid: true}
		default:
			return nil
		}
	} else {
		switch action {
		case "sync":
			u = used{revision: true, prune: true, dryRun: true, force: true, applyOnly: true, syncOptions: true}
		case "rollback":
			u = used{prune: true, dryRun: true, historyID: true}
		case "refresh", "terminate", "reconcile", "sync-with-source", "suspend", "resume":
			// none — all option fields are ignored
		default:
			var rejected []string
			if in.ResourceVersion != nil {
				rejected = append(rejected, "resource_version")
			}
			if in.UID != nil {
				rejected = append(rejected, "uid")
			}
			if len(rejected) > 0 {
				return fmt.Errorf("action %q does not accept fields: %s", action, strings.Join(rejected, ", "))
			}
			// Unknown action — let the action switch below produce the canonical error.
			return nil
		}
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
	if !u.resourceVersion && in.ResourceVersion != nil {
		rejected = append(rejected, "resource_version")
	}
	if !u.uid && in.UID != nil {
		rejected = append(rejected, "uid")
	}
	if len(rejected) > 0 {
		return fmt.Errorf("action %q does not accept fields: %s", action, strings.Join(rejected, ", "))
	}
	return nil
}
