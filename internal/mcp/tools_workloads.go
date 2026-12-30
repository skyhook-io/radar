package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/podlogs"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/k8score"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// Workload tool input types

type manageWorkloadInput struct {
	Action    string `json:"action" jsonschema:"action to perform: restart, scale, rollback, pause, or resume"`
	Kind      string `json:"kind" jsonschema:"workload kind: deployment, statefulset, daemonset, or rollout"`
	Namespace string `json:"namespace" jsonschema:"workload namespace"`
	Name      string `json:"name" jsonschema:"workload name"`
	Replicas  *int32 `json:"replicas,omitempty" jsonschema:"target replica count (required for scale)"`
	Revision  *int64 `json:"revision,omitempty" jsonschema:"target revision number (required for rollback); enumerate valid values with get_resource include=revisions"`
}

// manageWorkloadInputSchema publishes the replica count's real domain. The
// generator emits int32 bounds, which advertise negative counts.
// Shared across servers via SchemaCache; never mutate the returned schema.
var manageWorkloadInputSchema = sync.OnceValue(func() *jsonschema.Schema {
	schema, err := jsonschema.For[manageWorkloadInput](nil)
	if err != nil {
		panic(err)
	}
	minReplicas := float64(0)
	schema.Properties["replicas"].Minimum = &minReplicas
	return schema
})

type manageRolloutInput struct {
	Action    string `json:"action" jsonschema:"action to perform: abort (revert traffic to stable now), retry (clear an abort), promote (advance one step), promote-full (skip all remaining steps/pauses/analysis), or skip-step (advance exactly one canary step)"`
	Namespace string `json:"namespace" jsonschema:"rollout namespace"`
	Name      string `json:"name" jsonschema:"rollout name"`
}

type manageCronJobInput struct {
	Action    string `json:"action" jsonschema:"action to perform: trigger, suspend, or resume"`
	Namespace string `json:"namespace" jsonschema:"cronjob namespace"`
	Name      string `json:"name" jsonschema:"cronjob name"`
	JobName   string `json:"job_name,omitempty" jsonschema:"trigger only: the new Job's name; omit to generate one"`
}

type getWorkloadLogsInput struct {
	Kind      string `json:"kind,omitempty" jsonschema:"workload kind: deployment, statefulset, daemonset, rollout, job, or workflow. Defaults to deployment when omitted."`
	Namespace string `json:"namespace" jsonschema:"workload namespace"`
	Name      string `json:"name" jsonschema:"workload name"`
	Container string `json:"container,omitempty" jsonschema:"specific container name, defaults to all containers"`
	TailLines int    `json:"tail_lines,omitempty" jsonschema:"lines per pod (default 100)"`
	Grep      string `json:"grep,omitempty" jsonschema:"optional Go RE2 regex (no lookahead/lookbehind like (?!...)); when set, only matching timestamp-prefixed lines are returned, like kubectl logs --timestamps | grep PATTERN; when omitted, lines are auto-filtered for diagnostic relevance"`
	Since     string `json:"since,omitempty" jsonschema:"only return logs newer than this duration (e.g. 30s, 10m, 1h), like kubectl logs --since"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"return logs from the previous terminated container instance (e.g. for CrashLoopBackOff diagnosis), like kubectl logs -p"`
}

// validateLogGrep checks that a non-blank grep expression compiles as Go RE2
// and appends an actionable recovery hint when the caller used Perl regex
// syntax RE2 does not support (such as lookarounds or backreferences).
func validateLogGrep(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return nil
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return formatLogGrepError(err)
	}
	return nil
}

func formatLogGrepError(err error) error {
	var syntaxErr *syntax.Error
	if errors.As(err, &syntaxErr) && isUnsupportedRE2PerlSyntax(syntaxErr) {
		return fmt.Errorf("invalid grep regex: %w — grep uses Go RE2 syntax (no Perl-only extensions such as lookarounds (?!...) or backreferences); match a broader RE2 pattern (e.g. a|b or . with since=) and filter client-side, or omit grep for diagnostic auto-filtering", err)
	}
	return fmt.Errorf("invalid grep regex: %w", err)
}

func isUnsupportedRE2PerlSyntax(err *syntax.Error) bool {
	switch err.Code {
	case syntax.ErrInvalidPerlOp:
		return true
	case syntax.ErrInvalidNamedCapture:
		// Go parses (?<name>...) as a named capture, so Perl lookbehinds
		// (?<=...) and (?<!...) report ErrInvalidNamedCapture instead of ErrInvalidPerlOp.
		return strings.HasPrefix(err.Expr, "(?<=") || strings.HasPrefix(err.Expr, "(?<!")
	case syntax.ErrInvalidEscape:
		return len(err.Expr) >= 2 && err.Expr[0] == '\\' && ((err.Expr[1] >= '1' && err.Expr[1] <= '9') || err.Expr[1] == 'k')
	default:
		return false
	}
}

// parseLogsSince converts a relative duration string like "30s"/"10m"/"1h"
// into seconds for corev1.PodLogOptions.SinceSeconds. Empty input returns
// (nil, nil) so the caller can leave SinceSeconds unset. Negative or zero
// durations are rejected — kubectl's behavior on these is implementation-
// dependent and not useful for diagnosis.
func parseLogsSince(s string) (*int64, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return nil, fmt.Errorf("invalid since duration %q: %w (expected e.g. 30s, 10m, 1h)", s, err)
	}
	if d <= 0 {
		return nil, fmt.Errorf("invalid since duration %q: must be positive", s)
	}
	secs := int64(d.Seconds())
	if secs < 1 {
		secs = 1
	}
	return &secs, nil
}

// Workload tool handlers

func handleManageWorkload(ctx context.Context, req *mcp.CallToolRequest, input manageWorkloadInput) (*mcp.CallToolResult, any, error) {
	kind := normalizeWorkloadKind(input.Kind)
	if kind == "" {
		return nil, nil, fmt.Errorf("invalid kind %q: must be deployment, statefulset, daemonset, or rollout", input.Kind)
	}

	dynClient := k8s.DynamicClientFromContext(ctx)
	if dynClient == nil {
		return nil, nil, errNotConnected()
	}

	switch strings.ToLower(input.Action) {
	case "restart":
		if !k8score.SupportsWorkloadRestart(kind) {
			return nil, nil, restartFailure(k8score.ErrUnsupportedRestartKind)
		}
		warnings := schedulingBlockerWarnings(ctx, kind, input.Namespace, input.Name)
		restart, err := k8s.RestartWorkloadWithClient(ctx, kind, input.Namespace, input.Name, dynClient)
		if err != nil {
			return nil, nil, restartFailure(err)
		}
		target := fmt.Sprintf("%s %s/%s", k8s.CanonicalWorkloadKind(kind), input.Namespace, input.Name)
		resp := map[string]any{}
		if !restart.Changed {
			resp["status"] = "unconfirmed"
			resp["message"] = fmt.Sprintf("Kubernetes accepted the patch for %s but did not confirm a new restart marker.", target)
			resp["next"] = "Use get_resource to check the Pod template's kubectl.kubernetes.io/restartedAt annotation. Check Pod creation times before retrying."
			if kind == "rollouts" {
				resp["next"] = "Use get_resource to check spec.restartAt. Check Pod creation times before retrying."
			}
		} else {
			resp["status"] = "ok"
			resp["message"] = fmt.Sprintf("Kubernetes stored the restart marker for %s.", target)
			switch kind {
			case "rollouts":
				resp["next"] = fmt.Sprintf("Compare Pod creation times with spec.restartAt (%s) to verify replacement.", restart.RestartedAt)
			case "statefulsets":
				resp["next"] = "Use wait_for for RollingUpdate. A partition can leave Pods unchanged. OnDelete leaves existing Pods in place."
			case "daemonsets":
				resp["next"] = "Use wait_for for RollingUpdate. OnDelete leaves existing Pods in place."
			default:
				resp["next"] = fmt.Sprintf("wait_for Deployment %s in %s to follow the rollout", input.Name, input.Namespace)
			}
		}
		if len(warnings) > 0 {
			resp["warnings"] = warnings
		}
		return toJSONResult(resp)

	case "scale":
		if input.Replicas == nil {
			return nil, nil, fmt.Errorf("replicas is required for scale action")
		}
		if kind == "daemonsets" {
			return nil, nil, fmt.Errorf("scaling is not supported for DaemonSets (only Deployments and StatefulSets)")
		}
		updated, err := k8s.ScaleWorkloadWithClient(ctx, kind, input.Namespace, input.Name, *input.Replicas, dynClient)
		if err != nil {
			return nil, nil, fmt.Errorf("scale failed: %w", err)
		}
		resp := map[string]any{
			"next":     fmt.Sprintf("wait_for %s %s in %s to see it finish", k8s.CanonicalWorkloadKind(kind), input.Name, input.Namespace),
			"status":   "ok",
			"message":  fmt.Sprintf("Scaled %s %s/%s to %d replicas", kind, input.Namespace, input.Name, *input.Replicas),
			"action":   "scale",
			"replicas": *input.Replicas,
			// Bind verification to the actual write, not a later lookup by name.
			"uid":       updated.GetUID(),
			"kind":      updated.GetKind(),
			"group":     updated.GroupVersionKind().Group,
			"namespace": updated.GetNamespace(),
			"name":      updated.GetName(),
			"scaledAt":  time.Now().UTC(),
		}
		if warnings := scaleDownClaimWarnings(ctx, dynClient, updated, *input.Replicas); len(warnings) > 0 {
			resp["warnings"] = warnings
		}
		return toJSONResult(resp)

	case "rollback":
		if input.Revision == nil {
			return nil, nil, fmt.Errorf("revision is required for rollback action (list valid numbers with get_resource include=revisions)")
		}
		resp, err := rollbackResult(kind, input.Namespace, input.Name, *input.Revision,
			k8s.RollbackWorkloadWithClient(ctx, kind, input.Namespace, input.Name, *input.Revision, dynClient))
		if err != nil {
			return nil, nil, err
		}
		return toJSONResult(resp)

	case "pause", "resume":
		action := strings.ToLower(input.Action)
		if kind != "deployments" {
			return nil, nil, fmt.Errorf("%s is only supported for Deployments", action)
		}
		paused := action == "pause"
		if err := k8s.SetDeploymentPausedWithClient(ctx, input.Namespace, input.Name, paused, dynClient); err != nil {
			return nil, nil, fmt.Errorf("%s failed: %w", action, err)
		}
		return toJSONResult(deploymentPausedResult(input.Namespace, input.Name, paused))

	default:
		return nil, nil, fmt.Errorf("unknown action %q: must be restart, scale, rollback, pause, or resume", input.Action)
	}
}

// deploymentPausedResult offers wait_for only after a resume: a paused
// Deployment starts no rollout, so there is nothing to wait for.
func deploymentPausedResult(namespace, name string, paused bool) map[string]any {
	if paused {
		return map[string]any{
			"status":  "ok",
			"message": fmt.Sprintf("Paused rollouts of Deployment %s/%s: pod template changes wait, and rollback is refused, until action=resume", namespace, name),
		}
	}
	return map[string]any{
		"next":    fmt.Sprintf("wait_for Deployment %s in %s to see any held rollout finish", name, namespace),
		"status":  "ok",
		"message": fmt.Sprintf("Resumed rollouts of Deployment %s/%s", namespace, name),
	}
}

func restartFailure(err error) error {
	if errors.Is(err, k8score.ErrRestartPaused) {
		return fmt.Errorf("restart failed: %w (manage_workload action=resume)", err)
	}
	return fmt.Errorf("restart failed: %w", err)
}

// rollbackResult builds the manage_workload rollback result. A revision whose
// pod template is already live is reported as a skipped no-op, not a failure,
// as kubectl rollout undo does.
func rollbackResult(kind, namespace, name string, revision int64, err error) (map[string]any, error) {
	if errors.Is(err, rollouts.ErrTemplateUnchanged) {
		return map[string]any{
			"status":   "unchanged",
			"message":  fmt.Sprintf("Skipped rollback of %s %s/%s: its pod template already matches revision %d, so nothing was changed", kind, namespace, name, revision),
			"revision": revision,
		}, nil
	}
	if errors.Is(err, k8score.ErrWorkloadPaused) {
		return nil, fmt.Errorf("rollback failed: %w (manage_workload action=resume)", err)
	}
	if err != nil {
		return nil, fmt.Errorf("rollback failed: %w", err)
	}
	resp := map[string]any{
		"next":     fmt.Sprintf("wait_for %s %s in %s to see it finish", k8s.CanonicalWorkloadKind(kind), name, namespace),
		"status":   "ok",
		"message":  fmt.Sprintf("Rollback of %s %s/%s to revision %d initiated — the controller applies it", kind, namespace, name, revision),
		"revision": revision,
	}
	if kind == "rollouts" {
		resp["note"] = "This starts a new rollout of the old template — every canary step, pause, and analysis re-runs. " +
			"Use manage_rollout action=promote-full to skip them, or action=abort to revert traffic immediately instead."
	}
	return resp, nil
}

func handleManageRollout(ctx context.Context, req *mcp.CallToolRequest, input manageRolloutInput) (*mcp.CallToolResult, any, error) {
	dynClient := k8s.DynamicClientFromContext(ctx)
	if dynClient == nil {
		return nil, nil, errNotConnected()
	}

	action := strings.ToLower(strings.TrimSpace(input.Action))
	op, ok := rollouts.LookupOperation(action)
	if !ok {
		return nil, nil, fmt.Errorf("unknown action %q: must be abort, retry, promote, promote-full, or skip-step", input.Action)
	}

	result, err := op.Run(ctx, dynClient, input.Namespace, input.Name)
	if err != nil {
		return nil, nil, fmt.Errorf("%s failed: %w", action, err)
	}

	resp := map[string]any{
		"status":    "ok",
		"message":   result.Message,
		"operation": result.Operation,
	}
	if result.StepIndex != nil {
		resp["stepIndex"] = *result.StepIndex
	}
	if result.NoChange {
		resp["noChange"] = true
	}
	if action == "abort" {
		resp["note"] = "The Rollout stays aborted until manage_rollout action=retry, or a new revision is pushed."
	}
	return toJSONResult(resp)
}

func handleManageCronJob(ctx context.Context, req *mcp.CallToolRequest, input manageCronJobInput) (*mcp.CallToolResult, any, error) {
	dynClient := k8s.DynamicClientFromContext(ctx)
	if dynClient == nil {
		return nil, nil, errNotConnected()
	}

	action := strings.ToLower(input.Action)
	if input.JobName != "" && action != "trigger" {
		return nil, nil, fmt.Errorf("job_name applies only to action=trigger, not %q", input.Action)
	}
	actionID, ok := cronJobActionIDs[action]
	if !ok {
		return nil, nil, fmt.Errorf("unknown action %q: must be trigger, suspend, or resume", input.Action)
	}

	switch actionID {
	case resourceactions.ActionCronJobTrigger:
		job, err := k8s.TriggerCronJobWithClient(ctx, input.Namespace, input.Name, input.JobName, dynClient)
		if err != nil {
			return nil, nil, fmt.Errorf("trigger failed: %w", err)
		}
		return toJSONResult(map[string]string{
			"status":  "ok",
			"message": fmt.Sprintf("Triggered manual job from CronJob %s/%s", input.Namespace, input.Name),
			"jobName": job.GetName(),
		})

	case resourceactions.ActionCronJobSuspend:
		if err := k8s.SetCronJobSuspendWithClient(ctx, input.Namespace, input.Name, true, dynClient); err != nil {
			return nil, nil, fmt.Errorf("suspend failed: %w", err)
		}
		return toJSONResult(map[string]string{
			"status":  "ok",
			"message": fmt.Sprintf("Suspended CronJob %s/%s", input.Namespace, input.Name),
		})

	case resourceactions.ActionCronJobResume:
		if err := k8s.SetCronJobSuspendWithClient(ctx, input.Namespace, input.Name, false, dynClient); err != nil {
			return nil, nil, fmt.Errorf("resume failed: %w", err)
		}
		return toJSONResult(map[string]string{
			"status":  "ok",
			"message": fmt.Sprintf("Resumed CronJob %s/%s", input.Namespace, input.Name),
		})
	}
	return nil, nil, fmt.Errorf("unknown action %q: must be trigger, suspend, or resume", input.Action)
}

// workloadPodsHaveContainer accepts every container a log read can target,
// including init containers, which the default selection returns while one is
// failing during initialization.
func workloadPodsHaveContainer(pods []*corev1.Pod, name string) bool {
	for _, pod := range pods {
		if len(k8s.GetContainersForPod(pod, name, true)) > 0 {
			return true
		}
	}
	return false
}

func handleGetWorkloadLogs(ctx context.Context, req *mcp.CallToolRequest, input getWorkloadLogsInput) (*mcp.CallToolResult, any, error) {
	kind := normalizeWorkloadLogsKind(input.Kind)
	if kind == "" {
		return nil, nil, fmt.Errorf("invalid kind %q: must be deployment, statefulset, daemonset, rollout, job, or workflow", input.Kind)
	}

	if !checkNamespaceAccess(ctx, input.Namespace) {
		return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
	}

	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		return nil, nil, errNotConnected()
	}

	client := k8s.ClientFromContext(ctx)
	if client == nil {
		return nil, nil, errNotConnected()
	}

	if err := validateLogGrep(input.Grep); err != nil {
		return nil, nil, err
	}

	// The workload's own pods, by controller ownership: a label selector also
	// matches a bare debug pod or, during a Rollout workloadRef migration,
	// the referenced Deployment's pods, and their logs would then read as
	// this workload's.
	pods, err := k8s.WorkloadPods(ctx, cache, kind, input.Namespace, input.Name)
	if err != nil {
		return nil, nil, workloadSelectorMCPError(ctx, err, kind, input.Namespace, input.Name)
	}
	if len(pods) == 0 {
		empty := describeMCPWorkloadLogEmpty(ctx, cache, kind, input.Namespace, input.Name)
		response := map[string]any{
			"workload": fmt.Sprintf("%s/%s/%s", kind, input.Namespace, input.Name),
			"pods":     0,
			"logs":     empty.Message,
		}
		addMCPWorkloadLogEmptyMetadata(response, empty)
		return toJSONResult(response)
	}

	tailLines := int64(100)
	if input.TailLines > 0 {
		tailLines = int64(input.TailLines)
	}
	sinceSeconds, err := parseLogsSince(input.Since)
	if err != nil {
		return nil, nil, err
	}

	// Validate container name if specified
	if input.Container != "" {
		if !workloadPodsHaveContainer(pods, input.Container) {
			return nil, nil, fmt.Errorf("container %q not found in any pod of %s %s/%s", input.Container, kind, input.Namespace, input.Name)
		}
	}

	// Mirror diagnose's logsError contract: surface a missing kube client
	// distinctly from an empty pod set, so agents don't read "no log lines"
	// as truth when we couldn't even try to fetch.
	if k8s.ClientFromContext(ctx) == nil {
		return toJSONResult(map[string]any{
			"workload":  fmt.Sprintf("%s/%s/%s", kind, input.Namespace, input.Name),
			"pods":      len(pods),
			"logsError": "no kube client in request context",
		})
	}

	allLogs := fetchPodLogs(ctx, pods, input.Namespace, input.Container, input.Grep, tailLines, sinceSeconds, input.Previous)
	var narrowHint string
	// Steering hint when any pod's stream hit its tail cap. Compare against
	// RawLines (pre-grep) so grep-filtered streams still surface the hint.
	// Heuristic mirrors handleGetPodLogs.
	for _, e := range allLogs {
		if int64(e.RawLines) >= tailLines {
			hasContainer := strings.TrimSpace(input.Container) != "" || !logEntriesHaveMultipleContainers(allLogs)
			narrowHint = logStreamTailNarrowHint(true, tailLines, sinceSeconds != nil, strings.TrimSpace(input.Grep) != "", hasContainer)
			break
		}
	}
	capped, capStats := capMultiPodLogBundles(allLogs)
	allLogs = capped[0]
	if capStats.Truncated {
		// Raising tail_lines cannot recover aggregate-truncated output, so the
		// bundle-cap guidance supersedes the per-stream tail hint.
		narrowHint = multiPodLogBundleNarrowHint(input.Namespace, capStats, input.Previous)
	}

	resp := map[string]any{
		"workload": fmt.Sprintf("%s/%s/%s", kind, input.Namespace, input.Name),
		"pods":     len(pods),
		"logs":     allLogs,
	}
	if narrowHint != "" {
		resp["narrowHint"] = narrowHint
	}
	if w := computeWorkloadLogsWarnings(pods, allLogs, input.Previous); len(w) > 0 {
		resp["warnings"] = w
	}
	return toJSONResult(resp)
}

func workloadSelectorMCPError(ctx context.Context, err error, kind, namespace, name string) error {
	if errors.Is(err, k8s.ErrWorkloadCacheWarming) {
		return fmt.Errorf("%s %s/%s is not readable yet: %w. Retry in a moment", kind, namespace, name, err)
	}
	if errors.Is(err, k8s.ErrWorkloadAccessDenied) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		return fmt.Errorf("forbidden: cannot access %s %s/%s: %w", kind, namespace, name, err)
	}
	if apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound) || errors.Is(err, k8s.ErrWorkloadNotFound) {
		return notFoundError(ctx, err, kind, namespace, name)
	}
	if errors.Is(err, k8s.ErrUnknownDynamicKind) {
		return fmt.Errorf("%s (argoproj.io) is not installed or not yet discovered in this cluster", k8s.CanonicalWorkloadKind(kind))
	}
	if errors.Is(err, k8s.ErrWorkloadSelectorUnavailable) || errors.Is(err, rollouts.ErrWorkloadRefUnsupported) {
		return fmt.Errorf("invalid %s %s/%s: %w", kind, namespace, name, err)
	}
	return fmt.Errorf("get %s %s/%s: %w", kind, namespace, name, err)
}

type mcpWorkloadLogEmptyMetadata struct {
	Reason  string
	Message string
	Command string
}

func describeMCPWorkloadLogEmpty(ctx context.Context, cache *k8s.ResourceCache, kind, namespace, name string) mcpWorkloadLogEmptyMetadata {
	switch kind {
	case "jobs":
		return describeMCPJobLogEmpty(cache, namespace, name)
	case "workflows":
		return describeMCPWorkflowLogEmpty(ctx, cache, namespace, name)
	default:
		return mcpWorkloadLogEmptyMetadata{
			Reason:  "no-pods",
			Message: "no pods found for this workload",
		}
	}
}

func describeMCPJobLogEmpty(cache *k8s.ResourceCache, namespace, name string) mcpWorkloadLogEmptyMetadata {
	metadata := mcpWorkloadLogEmptyMetadata{
		Reason:  "no-pods",
		Message: "No pods found for this Job yet. Check scheduling, admission, or controller events.",
		Command: "kubectl logs job/" + name + " -n " + namespace,
	}
	if cache == nil || cache.Jobs() == nil {
		return metadata
	}
	job, err := cache.Jobs().Jobs(namespace).Get(name)
	if err != nil {
		return metadata
	}
	applyMCPTerminalJobEmptyState(&metadata, job, namespace, name)
	return metadata
}

func applyMCPTerminalJobEmptyState(metadata *mcpWorkloadLogEmptyMetadata, job *batchv1.Job, namespace, name string) {
	if !k8s.IsJobTerminal(job) {
		return
	}
	metadata.Reason = "pods-gone"
	metadata.Message = "This Job has finished, but its pods are no longer present in Kubernetes. If logs were retained externally, use your logging system; otherwise inspect the Job conditions and events."
	metadata.Command = "kubectl describe job/" + name + " -n " + namespace
}

func describeMCPWorkflowLogEmpty(ctx context.Context, cache *k8s.ResourceCache, namespace, name string) mcpWorkloadLogEmptyMetadata {
	metadata := mcpWorkloadLogEmptyMetadata{
		Reason:  "no-pods",
		Message: "No Workflow pods found yet. Check scheduling, admission, or controller events.",
		Command: "argo logs " + name + " -n " + namespace,
	}
	if cache == nil {
		return metadata
	}
	workflow, err := cache.GetDynamicWithGroupCached(ctx, "Workflow", namespace, name, "argoproj.io")
	if err != nil {
		return metadata
	}
	applyMCPTerminalWorkflowEmptyState(&metadata, workflow.Object, namespace, name)
	return metadata
}

func applyMCPTerminalWorkflowEmptyState(metadata *mcpWorkloadLogEmptyMetadata, workflow map[string]any, namespace, name string) {
	if !k8s.IsWorkflowTerminal(workflow) {
		return
	}
	metadata.Reason = "pods-gone"
	if k8s.WorkflowArchiveLogsConfigured(workflow) {
		metadata.Message = "This Workflow has finished and its pods are no longer present. Archived logs appear to be enabled; use the configured Argo or logging UI, or try argo logs " + name + " -n " + namespace + "."
	} else {
		metadata.Message = "This Workflow has finished and its pods are no longer present. Argo may have garbage-collected them; Kubernetes pod logs are no longer available here."
	}
}

func addMCPWorkloadLogEmptyMetadata(response map[string]any, metadata mcpWorkloadLogEmptyMetadata) {
	if metadata.Reason != "" {
		response["emptyReason"] = metadata.Reason
	}
	if metadata.Message != "" {
		response["emptyMessage"] = metadata.Message
	}
	if metadata.Command != "" {
		response["command"] = metadata.Command
	}
}

// scaleDownClaimWarnings takes the object the patch returned: its policy is the
// one Kubernetes applies, and its status still counts the Pods from before the write.
func scaleDownClaimWarnings(ctx context.Context, client dynamic.Interface, updated *unstructured.Unstructured, replicas int32) []string {
	var sts appsv1.StatefulSet
	if updated.GetKind() != "StatefulSet" || runtime.DefaultUnstructuredConverter.FromUnstructured(updated.Object, &sts) != nil {
		return nil
	}
	var out []string
	for _, w := range resourceactions.ScaleDownClaimWarnings(ctx, client, &sts, int64(sts.Status.Replicas), int64(replicas)) {
		out = append(out, w.Message)
	}
	return out
}

const schedulingBlockerReadBudget = 250 * time.Millisecond

// schedulingBlockerWarnings detects when a restart won't accomplish what the
// agent likely wants: if the workload currently has Pending pods blocked on
// scheduling or post-bind (CNI/volume) issues, a rolling restart just creates
// more pods that hit the same wall. The agent should fix the underlying
// constraint instead (taints/affinity/capacity/CNI/storage). Best-effort:
// membership gets schedulingBlockerReadBudget, so a Rollout inventory that is
// not watched yet delays the restart by at most that and skips the hint.
//
// Admission failures (quota/PSA/webhook) are intentionally out of scope: they
// block pod creation entirely, so there are no Pending pods to key on, and the
// FailedCreate event names the controller rather than a Pod.
func schedulingBlockerWarnings(ctx context.Context, kind, namespace, name string) []string {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, schedulingBlockerReadBudget)
	defer cancel()
	pods, err := k8s.WorkloadPods(ctx, cache, kind, namespace, name)
	if err != nil || len(pods) == 0 {
		return nil
	}

	var pendingCount int
	podNames := make(map[string]bool, len(pods))
	for _, p := range pods {
		if p.Status.Phase == corev1.PodPending {
			pendingCount++
		}
		podNames[p.Name] = true
	}
	if pendingCount == 0 {
		return nil
	}

	all := k8s.DetectSchedulingProblems(cache, namespace)
	all = append(all, k8s.DetectPostBindProblems(cache, namespace)...)

	reasons := map[string]struct{}{}
	for _, p := range all {
		if p.Kind != "Pod" || !podNames[p.Name] {
			continue
		}
		if p.Reason != "" {
			reasons[p.Reason] = struct{}{}
		}
	}
	if len(reasons) == 0 {
		// Pending pods exist but with no detected scheduling/admission cause —
		// could be initial pull or short transient. Skip the warning rather
		// than surface a generic "pending" note that the agent will ignore.
		return nil
	}

	rs := make([]string, 0, len(reasons))
	for r := range reasons {
		rs = append(rs, r)
	}
	sort.Strings(rs)
	return []string{fmt.Sprintf(
		"%d of %d pod(s) are currently `Pending` with cause(s): %s. A rolling restart replaces existing pods with new ones that face the same constraint — fix the underlying issue (taints/affinity/resources/quota/PSA) before restarting.",
		pendingCount, len(pods), strings.Join(rs, ", "),
	)}
}

// computeWorkloadLogsWarnings aggregates the not-Running, crashloop, and empty
// previous-log hints that get_pod_logs surfaces across the workload.
func computeWorkloadLogsWarnings(pods []*corev1.Pod, logs []podLogEntry, previous bool) []string {
	var notRunning, crashloop int
	podsByName := make(map[string]*corev1.Pod, len(pods))
	for _, p := range pods {
		podsByName[p.Name] = p
		if p.Status.Phase != corev1.PodRunning && p.Status.Phase != corev1.PodSucceeded {
			notRunning++
		}
		if !previous && pickCrashIndicator(p.Status.ContainerStatuses) != nil {
			crashloop++
		}
	}
	var out []string
	if notRunning > 0 {
		out = append(out, fmt.Sprintf(
			"%d of %d pod(s) are not in `Running` phase; their containers haven't produced application logs yet. Inspect scheduling/pull state via `diagnose` or `get_resource` with include=events.",
			notRunning, len(pods),
		))
	}
	if crashloop > 0 {
		out = append(out, fmt.Sprintf(
			"%d of %d pod(s) have container restarts on record; the error(s) that killed prior containers are in the previous instance's logs — call again with `previous: true` to see them.",
			crashloop, len(pods),
		))
	}
	if previous {
		var emptyCrashLogs int
		var examplePod string
		var exampleStatus *corev1.ContainerStatus
		for _, entry := range logs {
			if entry.RawLines != 0 || entry.Error != "" {
				continue
			}
			pod := podsByName[entry.Pod]
			if pod == nil {
				continue
			}
			statuses := filterContainerStatuses(pod.Status.ContainerStatuses, entry.Container)
			if cs := pickCrashIndicator(statuses); cs != nil {
				emptyCrashLogs++
				if exampleStatus == nil {
					examplePod = entry.Pod
					exampleStatus = cs
				}
			}
		}
		if emptyCrashLogs > 0 {
			reason := exampleStatus.LastTerminationState.Terminated.Reason
			if reason == "" {
				reason = "(reason unset)"
			}
			out = append(out, fmt.Sprintf(
				"No crash log was captured for %d previous pod/container instance(s) (for example, `%s/%s`; last recorded termination: `%s`, exit code %d). This is an absence of evidence, not evidence of health — do NOT infer a root cause from the empty log. Inspect `get_events`, `diagnose` (recent spec changes), and pod conditions instead.",
				emptyCrashLogs,
				examplePod,
				exampleStatus.Name,
				reason,
				exampleStatus.LastTerminationState.Terminated.ExitCode,
			))
		}
	}
	return out
}

// podLogEntry is the per-pod-per-container log row returned by fetchPodLogs.
//
// RawLines lets workload-logs detect upstream truncation independently of
// response filtering.
type podLogEntry struct {
	Pod       string                 `json:"pod"`
	Container string                 `json:"container"`
	RawLines  int                    `json:"-"`
	Logs      radarlogs.FilteredLogs `json:"logs,omitempty"`
	Error     string                 `json:"error,omitempty"`
	// expectedPreviousAbsence is captured from this pod/container's status,
	// never from an apiserver error string. It stays private on each row; the
	// semantic diagnose response promotes only matching pod/container references.
	expectedPreviousAbsence bool
	// previousLogNotFound distinguishes the specific kubelet absence response
	// from denied, unavailable, or interrupted reads. Never serialized.
	previousLogNotFound bool
	// Pre-cap diagnostic metadata computed by radarlogs.AnalyzeLogs. Private;
	// never serialized.
	analyzed           bool
	crashLine          string
	crashAnchor        string
	crashLineSelection string
	hasDNSSymptom      bool
}

// MarshalJSON omits the zero-value logs stub on error rows (encoding/json
// ignores omitempty on non-pointer structs) while preserving logs on all
// successful reads, including empty ones.
func (e podLogEntry) MarshalJSON() ([]byte, error) {
	type alias podLogEntry
	wire := struct {
		alias
		Logs *radarlogs.FilteredLogs `json:"logs,omitempty"`
	}{
		alias: alias(e),
	}
	if e.Error == "" {
		logs := e.Logs
		wire.Logs = &logs
	}
	return json.Marshal(wire)
}

// logEntriesHaveMultipleContainers reports whether allLogs spans more than one
// container name, so narrowHint only suggests container= when it can narrow.
func logEntriesHaveMultipleContainers(entries []podLogEntry) bool {
	var first string
	for _, e := range entries {
		if first == "" {
			first = e.Container
		} else if e.Container != first {
			return true
		}
	}
	return false
}

// expectedPreviousLogAbsence reports when captured Kubernetes status proves
// this container had no prior instance. A missing status is unknown, while a
// zero restart count with no last termination covers both an apiserver
// "not found" response and an empty successful previous-log stream.
func expectedPreviousLogAbsence(pod *corev1.Pod, container string) bool {
	had, known := podlogs.EarlierRun(pod, container)
	return known && !had
}

// fetchPodLogs fans out kubectl-logs requests across the given pods x containers.
// containerFilter "" includes every container; non-empty restricts to that name.
// grep replaces diagnostic filtering when set. previous=true
// fetches the prior terminated container instance (CrashLoopBackOff diagnosis).
// Returns entries sorted by (pod, container) for deterministic output.
// Resolves the kube client from ctx so the call still honors per-request RBAC.
func fetchPodLogs(ctx context.Context, pods []*corev1.Pod, namespace, containerFilter, grep string, tailLines int64, sinceSeconds *int64, previous bool) []podLogEntry {
	client := k8s.ClientFromContext(ctx)
	if client == nil {
		return nil
	}

	var allLogs []podLogEntry
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, pod := range pods {
		containers := k8s.GetContainersForPod(pod, containerFilter, true)
		for _, c := range containers {
			expectedAbsence := previous && expectedPreviousLogAbsence(pod, c)
			wg.Add(1)
			go func(podName, containerName string, expectedPreviousAbsence bool) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("[mcp] Panic fetching logs for %s/%s: %v", podName, containerName, r)
						mu.Lock()
						allLogs = append(allLogs, podLogEntry{
							Pod:       podName,
							Container: containerName,
							Error:     "internal error processing container logs",
						})
						mu.Unlock()
					}
				}()

				opts := &corev1.PodLogOptions{
					Container:    containerName,
					TailLines:    &tailLines,
					SinceSeconds: sinceSeconds,
					Previous:     previous,
					Timestamps:   true,
				}

				entry := podLogEntry{
					Pod:                     podName,
					Container:               containerName,
					expectedPreviousAbsence: expectedPreviousAbsence,
				}

				stream, err := client.CoreV1().Pods(namespace).GetLogs(podName, opts).Stream(ctx)
				if err != nil {
					log.Printf("[mcp] Failed to get logs for %s/%s: %v", podName, containerName, err)
					entry.Error = fmt.Sprintf("failed to get logs: %v", err)
					entry.previousLogNotFound = previous && podlogs.IsNoPreviousRun(err)
					mu.Lock()
					allLogs = append(allLogs, entry)
					mu.Unlock()
					return
				}
				defer stream.Close()

				data, err := io.ReadAll(stream)
				if err != nil {
					log.Printf("[mcp] Failed to read logs for %s/%s: %v", podName, containerName, err)
					entry.Error = fmt.Sprintf("failed to read logs: %v", err)
					mu.Lock()
					allLogs = append(allLogs, entry)
					mu.Unlock()
					return
				}
				if k8score.IsLogsUnavailableNotice(string(data)) {
					entry.Error = k8score.ErrLogsUnavailable.Error()
					mu.Lock()
					allLogs = append(allLogs, entry)
					mu.Unlock()
					return
				}

				populatePodLogEntry(&entry, string(data), grep)

				mu.Lock()
				allLogs = append(allLogs, entry)
				mu.Unlock()
			}(pod.Name, c, expectedAbsence)
		}
	}

	wg.Wait()

	sort.Slice(allLogs, func(i, j int) bool {
		if allLogs[i].Pod != allLogs[j].Pod {
			return allLogs[i].Pod < allLogs[j].Pod
		}
		return allLogs[i].Container < allLogs[j].Container
	})
	return allLogs
}

func populatePodLogEntry(entry *podLogEntry, rawLogs, grep string) {
	// Capture pre-grep line count so callers can detect upstream truncation
	// even when grep filters heavily — see RawLines.
	entry.RawLines = countLines(rawLogs)
	entry.analyzed = false
	entry.crashLine = ""
	entry.crashAnchor = ""
	entry.crashLineSelection = ""
	entry.hasDNSSymptom = false
	if strings.TrimSpace(grep) == "" {
		analysis := radarlogs.AnalyzeLogs(rawLogs)
		entry.analyzed = true
		entry.Logs = analysis.Filtered
		entry.hasDNSSymptom = analysis.HasDNSSymptom
		if analysis.CrashLine != "" {
			entry.crashLine = strings.Clone(analysis.CrashLine)
			entry.crashAnchor = strings.Clone(analysis.CrashAnchor)
			entry.crashLineSelection = analysis.CrashLineKind
		}
		return
	}
	// handleGetWorkloadLogs pre-validates the regex, but fetchPodLogs is
	// package-internal — propagate any filter error per-entry so a caller
	// that skips pre-validation doesn't silently lose log lines.
	filtered, filterErr := radarlogs.FilterLogsByPattern(rawLogs, grep)
	if filterErr != nil {
		entry.Error = formatLogGrepError(filterErr).Error()
	} else {
		entry.Logs = filtered
	}
}

// Node tool input and handler

type manageNodeInput struct {
	Action             string `json:"action" jsonschema:"action to perform: cordon, uncordon, or drain"`
	Name               string `json:"name" jsonschema:"node name"`
	DeleteEmptyDirData *bool  `json:"delete_empty_dir_data,omitempty" jsonschema:"evict pods with emptyDir volumes (default true, set false to skip them)"`
	Force              bool   `json:"force,omitempty" jsonschema:"force evict pods not managed by a controller (default false)"`
	WaitForDeletion    *bool  `json:"wait_for_deletion,omitempty" jsonschema:"default true; false returns once evictions are accepted (pods may still be terminating)"`
	Timeout            int    `json:"timeout,omitempty" jsonschema:"drain deadline in seconds; 0 = server default (2m when waiting)"`
}

func handleManageNode(ctx context.Context, req *mcp.CallToolRequest, input manageNodeInput) (*mcp.CallToolResult, any, error) {
	if input.Name == "" {
		return nil, nil, fmt.Errorf("node name is required")
	}

	client := k8s.ClientFromContext(ctx)
	if client == nil {
		return nil, nil, errNotConnected()
	}

	action := strings.ToLower(input.Action)
	actionID, ok := nodeActionIDs[action]
	if !ok {
		return nil, nil, fmt.Errorf("unknown action %q: must be cordon, uncordon, or drain", input.Action)
	}

	switch actionID {
	case resourceactions.ActionNodeCordon:
		if err := k8s.CordonNodeWithClient(ctx, input.Name, client); err != nil {
			return nil, nil, fmt.Errorf("cordon failed: %w", err)
		}
		return toJSONResult(map[string]string{
			"status":  "ok",
			"message": fmt.Sprintf("Node %s cordoned (marked unschedulable)", input.Name),
		})

	case resourceactions.ActionNodeUncordon:
		if err := k8s.UncordonNodeWithClient(ctx, input.Name, client); err != nil {
			return nil, nil, fmt.Errorf("uncordon failed: %w", err)
		}
		return toJSONResult(map[string]string{
			"status":  "ok",
			"message": fmt.Sprintf("Node %s uncordoned (marked schedulable)", input.Name),
		})

	case resourceactions.ActionNodeDrain:
		// Default deleteEmptyDirData to true (most pods use emptyDir for tmp/caches)
		deleteLocal := true
		if input.DeleteEmptyDirData != nil {
			deleteLocal = *input.DeleteEmptyDirData
		}
		opts := k8s.DrainOptions{
			IgnoreDaemonSets:   true,
			DeleteEmptyDirData: deleteLocal,
			Force:              input.Force,
			// An accepted eviction does not establish that the workload has left.
			WaitForDeletion: input.WaitForDeletion == nil || *input.WaitForDeletion,
		}
		// Timeout left at 0 lets DrainNode pick a default sized for the operation.
		if input.Timeout > 0 {
			opts.Timeout = time.Duration(input.Timeout) * time.Second
		}
		result, err := k8s.DrainNodeWithClient(ctx, input.Name, opts, client)
		if err != nil {
			return nil, nil, fmt.Errorf("drain failed: %w", err)
		}
		status, msg := describeNodeDrain(input.Name, result)
		resp := map[string]any{
			"status":            status,
			"message":           msg,
			"evictedPods":       result.EvictedPods,
			"skippedPods":       skippedPodsForMCP(result.SkippedPods),
			"pendingPods":       result.PendingPods,
			"waitedForDeletion": result.WaitedForDeletion,
			"outcome":           result.CompletionOutcome(),
			"unconfirmedPods":   result.UnconfirmedPods,
			"verificationError": result.VerificationError,
			"errors":            result.Errors,
		}
		if len(result.TerminatingPods) > 0 {
			resp["terminatingPods"] = result.TerminatingPods
		}
		return toJSONResult(resp)

	default:
		return nil, nil, fmt.Errorf("unknown action %q: must be cordon, uncordon, or drain", input.Action)
	}
}

type mcpSkippedPod struct {
	Pod          string `json:"pod"`
	Reason       string `json:"reason"`
	ExpectedSkip bool   `json:"expectedSkip"`
}

func skippedPodsForMCP(skipped []k8score.PodDrainDecision) []mcpSkippedPod {
	out := make([]mcpSkippedPod, 0, len(skipped))
	for _, d := range skipped {
		out = append(out, mcpSkippedPod{Pod: d.Namespace + "/" + d.Name, Reason: d.Reason, ExpectedSkip: d.ExpectedSkip})
	}
	return out
}

func describeNodeDrain(name string, result *k8s.DrainResult) (status, message string) {
	outcome := result.CompletionOutcome()
	var details []string
	blocking, expected := 0, 0
	for _, pod := range result.SkippedPods {
		if pod.BlocksDrain() {
			blocking++
		} else {
			expected++
		}
	}
	if len(result.Errors) > 0 {
		details = append(details, fmt.Sprintf("Failed evictions: %d (see errors)", len(result.Errors)))
	}
	if len(result.PendingPods) > 0 {
		switch {
		case len(result.TerminatingPods) == 0:
			details = append(details, fmt.Sprintf("Evicted pods still on the node: %d (see pendingPods)", len(result.PendingPods)))
		case len(result.EvictedPods) == 0:
			details = append(details, fmt.Sprintf("Terminating pods still on the node: %d (see pendingPods)", len(result.PendingPods)))
		default:
			details = append(details, fmt.Sprintf("Pods still on the node: %d (see pendingPods)", len(result.PendingPods)))
		}
	}
	if blocking > 0 {
		details = append(details, fmt.Sprintf("Skipped pods requiring attention: %d (see skippedPods for reasons)", blocking))
	}
	if len(result.UnconfirmedPods) > 0 {
		details = append(details, fmt.Sprintf("Pods with unconfirmed deletion: %d (see unconfirmedPods)", len(result.UnconfirmedPods)))
	}
	if result.VerificationError != "" {
		details = append(details, "could not verify pod deletion: "+result.VerificationError)
	}
	if expected > 0 {
		details = append(details, fmt.Sprintf("Pods left in place by design: %d (see skippedPods)", expected))
	}
	status = "ok"
	switch outcome {
	case k8score.DrainIncomplete:
		status, message = "partial", "Drain incomplete on node "+name
	case k8score.DrainUnconfirmed:
		status, message = "partial", "Could not confirm drain completion on node "+name
	case k8score.DrainStarted:
		switch {
		case len(result.EvictedPods) > 0 && len(result.TerminatingPods) > 0:
			message = fmt.Sprintf("Evictions started on node %s: %d accepted and %d already terminating; pod deletion has not been confirmed", name, len(result.EvictedPods), len(result.TerminatingPods))
		case len(result.EvictedPods) == 0 && len(result.TerminatingPods) > 0:
			podLabel := "pods"
			if len(result.TerminatingPods) == 1 {
				podLabel = "pod"
			}
			message = fmt.Sprintf("Drain started on node %s: %d already-terminating %s still leaving; pod deletion has not been confirmed", name, len(result.TerminatingPods), podLabel)
		default:
			message = fmt.Sprintf("Evictions started on node %s: %d accepted; pod deletion has not been confirmed", name, len(result.EvictedPods))
		}
	default:
		switch {
		case len(result.EvictedPods) == 0 && len(result.TerminatingPods) == 0:
			message = "Drain complete on node " + name + ": nothing to evict"
		case len(result.EvictedPods) == 0 && len(result.TerminatingPods) > 0:
			podLabel := "pods"
			if len(result.TerminatingPods) == 1 {
				podLabel = "pod"
			}
			message = fmt.Sprintf("Drain complete on node %s: %d already-terminating %s confirmed gone", name, len(result.TerminatingPods), podLabel)
		case len(result.TerminatingPods) > 0:
			podLabel := "pods"
			if len(result.EvictedPods) == 1 {
				podLabel = "pod"
			}
			message = fmt.Sprintf("Drain complete on node %s: %d %s evicted and %d already-terminating confirmed gone", name, len(result.EvictedPods), podLabel, len(result.TerminatingPods))
		default:
			podLabel := "pods"
			if len(result.EvictedPods) == 1 {
				podLabel = "pod"
			}
			message = fmt.Sprintf("Drain complete on node %s: %d %s removed and confirmed gone", name, len(result.EvictedPods), podLabel)
		}
	}
	if len(details) > 0 {
		message += "; " + strings.Join(details, "; ")
	}
	message += ". The node remains cordoned."
	if status == "partial" {
		if blocking > 0 {
			message += " Review skipped workloads and drain options before retrying."
		}
		message += " Do not take the node down until required workloads are removed."
	}
	return status, message
}

// normalizeWorkloadKind converts various kind formats to the plural lowercase form.
func normalizeWorkloadKind(kind string) string {
	switch strings.ToLower(kind) {
	case "deployment", "deployments":
		return "deployments"
	case "statefulset", "statefulsets":
		return "statefulsets"
	case "daemonset", "daemonsets":
		return "daemonsets"
	case "rollout", "rollouts":
		return "rollouts"
	default:
		return ""
	}
}

func normalizeWorkloadLogsKind(kind string) string {
	if strings.TrimSpace(kind) == "" {
		return "deployments"
	}
	switch strings.ToLower(kind) {
	case "job", "jobs":
		return "jobs"
	case "workflow", "workflows":
		return "workflows"
	default:
		return normalizeWorkloadKind(kind)
	}
}
