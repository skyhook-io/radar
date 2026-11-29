package mcp

import (
	"context"
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// exprCases extracts every non-default case expression string from sw.
func exprCases(t *testing.T, sw *ast.SwitchStmt) []string {
	t.Helper()
	var out []string
	for _, stmt := range sw.Body.List {
		clause := stmt.(*ast.CaseClause)
		for _, expr := range clause.List {
			out = append(out, types.ExprString(expr))
		}
	}
	return out
}

func TestMCPActionBindingsCoverAllRegisteredEffectfulToolsAndVerbs(t *testing.T) {
	prevExec := execToolsEnabled.Swap(true)
	t.Cleanup(func() { execToolsEnabled.Store(prevExec) })

	// 1. Strict read-only server must expose zero bound action tools.
	roTools, roReg := listRegisteredToolsWithRegistry(t, false)
	for _, tool := range roTools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("read-only MCP server registered non-read-only tool %q", tool.Name)
		}
		if _, bound := roReg.actions[tool.Name]; bound {
			t.Errorf("read-only MCP tool %q unexpectedly has an action binding", tool.Name)
		}
	}

	// 2. Full write+exec server + in-cluster HTTP tool registration:
	//    every non-read-only tool MUST have a catalog action binding.
	tools, reg := listRegisteredToolsWithRegistry(t, true)
	// Also verify curl_service registration directly (gated by k8s.IsInCluster() in registerTools).
	httpSrv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "radar-http-test", Version: "test"}, nil)
	httpReg := newToolParamRegistry()
	boolPtr := func(b bool) *bool { return &b }
	registerHTTPTools(httpSrv, httpReg, &mcpsdk.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)})
	if b, ok := httpReg.actions["curl_service"]; !ok || !slices.Equal(b.ActionIDs, []pkgactions.ActionID{resourceactions.ActionServiceCurl}) {
		t.Fatalf("curl_service action binding = %+v (ok=%v), want [%s]", b.ActionIDs, ok, resourceactions.ActionServiceCurl)
	}
	reg.actions["curl_service"] = httpReg.actions["curl_service"]

	catalog := resourceactions.Default()
	boundTools := map[string]mcpToolActionBinding{}
	for _, tool := range tools {
		isReadOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		binding, isBound := reg.actions[tool.Name]
		if isReadOnly && isBound {
			t.Errorf("read-only MCP tool %q is bound to actions %v", tool.Name, binding.ActionIDs)
		}
		if !isReadOnly && !isBound {
			t.Errorf("non-read-only MCP tool %q has no resourceactions binding; register it with addActionToolWithRegistry", tool.Name)
		}
		if isBound {
			if len(binding.ActionIDs) == 0 {
				t.Errorf("MCP tool %q declares empty ActionIDs", tool.Name)
			}
			for _, id := range binding.ActionIDs {
				if _, ok := catalog.LookupByID(id); !ok {
					t.Errorf("MCP tool %q binds unregistered ActionID %q", tool.Name, id)
				}
			}
			boundTools[tool.Name] = binding
		}
	}
	boundTools["curl_service"] = httpReg.actions["curl_service"]

	// Verify every expected effectful tool category is present.
	for _, wantTool := range []string{
		"manage_workload",
		"manage_rollout",
		"manage_cronjob",
		"manage_node",
		"manage_gitops",
		"manage_helm",
		"apply_resource",
		"patch_resource",
		"delete_resource",
		"exec_pod",
		"curl_service",
		"collect_application_evidence",
		"diagnose",
	} {
		if _, ok := boundTools[wantTool]; !ok {
			t.Errorf("expected bound MCP tool %q not found", wantTool)
		}
	}

	// 3. Cross-check actual handler switches and dispatch tables against the
	//    live bindings so a new verb cannot slip past binding.

	// manage_workload verbs from actual AST switch.
	workloadFn := parseHandler(t, "tools_workloads.go", "handleManageWorkload")
	workloadCases := stringCases(t, findSwitch(t, workloadFn.Body, "strings.ToLower(input.Action)"))
	workloadKinds := map[string][]string{
		"restart":  {"deployments", "statefulsets", "daemonsets", "rollouts"},
		"scale":    {"deployments", "statefulsets", "rollouts"},
		"rollback": {"deployments", "statefulsets", "daemonsets", "rollouts"},
		"pause":    {"deployments"},
		"resume":   {"deployments"},
	}
	var wantWorkloadIDs []pkgactions.ActionID
	for verb := range workloadCases {
		kinds, ok := workloadKinds[verb]
		if !ok {
			t.Errorf("manage_workload verb %q is missing from test coverage expectations", verb)
			continue
		}
		for _, kind := range kinds {
			entry, ok := catalog.ResolveUnqualified(kind, verb)
			if !ok {
				t.Errorf("catalog missing manage_workload (%s, %s)", kind, verb)
				continue
			}
			wantWorkloadIDs = append(wantWorkloadIDs, entry.Spec.ID)
		}
	}
	slices.Sort(wantWorkloadIDs)
	if !slices.Equal(boundTools["manage_workload"].ActionIDs, wantWorkloadIDs) {
		t.Errorf("manage_workload ActionIDs = %v, want %v", boundTools["manage_workload"].ActionIDs, wantWorkloadIDs)
	}

	// manage_rollout verbs pinned independently of pkg/rollouts.Operations().
	wantRolloutIDs := []pkgactions.ActionID{
		"argoproj.io/Rollout/abort",
		"argoproj.io/Rollout/promote",
		"argoproj.io/Rollout/promote-full",
		"argoproj.io/Rollout/retry",
		"argoproj.io/Rollout/skip-step",
	}
	if !slices.Equal(boundTools["manage_rollout"].ActionIDs, wantRolloutIDs) {
		t.Errorf("manage_rollout ActionIDs = %v, want %v", boundTools["manage_rollout"].ActionIDs, wantRolloutIDs)
	}

	// manage_cronjob dispatches directly on actionID from cronJobActionIDs.
	cronFn := parseHandler(t, "tools_workloads.go", "handleManageCronJob")
	cronCases := exprCases(t, findSwitch(t, cronFn.Body, "actionID"))
	if len(cronCases) != len(cronJobActionIDs) {
		t.Errorf("handleManageCronJob switch actionID has %d cases (%v), want %d matching cronJobActionIDs", len(cronCases), cronCases, len(cronJobActionIDs))
	}
	if !slices.Equal(boundTools["manage_cronjob"].ActionIDs, sortedActionIDsFromMap(cronJobActionIDs)) {
		t.Errorf("manage_cronjob ActionIDs = %v, want %v", boundTools["manage_cronjob"].ActionIDs, sortedActionIDsFromMap(cronJobActionIDs))
	}

	// manage_node dispatches directly on actionID from nodeActionIDs.
	nodeFn := parseHandler(t, "tools_workloads.go", "handleManageNode")
	nodeCases := exprCases(t, findSwitch(t, nodeFn.Body, "actionID"))
	if len(nodeCases) != len(nodeActionIDs) {
		t.Errorf("handleManageNode switch actionID has %d cases (%v), want %d matching nodeActionIDs", len(nodeCases), nodeCases, len(nodeActionIDs))
	}
	if !slices.Equal(boundTools["manage_node"].ActionIDs, sortedActionIDsFromMap(nodeActionIDs)) {
		t.Errorf("manage_node ActionIDs = %v, want %v", boundTools["manage_node"].ActionIDs, sortedActionIDsFromMap(nodeActionIDs))
	}

	// manage_gitops Argo CD + Flux verbs from actual AST switch.
	gitopsFn := parseHandler(t, "tools_gitops.go", "handleManageGitOps")
	var wantGitOpsIDs []pkgactions.ActionID
	for tool, clause := range stringCases(t, findSwitch(t, gitopsFn.Body, "tool")) {
		for verb := range stringCases(t, findSwitch(t, clause, "action")) {
			switch tool {
			case "argocd":
				id, ok := argoCDActionIDs[verb]
				if !ok {
					t.Errorf("manage_gitops argocd verb %q missing from argoCDActionIDs", verb)
					continue
				}
				wantGitOpsIDs = append(wantGitOpsIDs, id)
			case "fluxcd":
				ids := resourceactions.FluxActionIDs(verb)
				if len(ids) == 0 {
					t.Errorf("manage_gitops fluxcd verb %q resolved no FluxActionIDs", verb)
					continue
				}
				wantGitOpsIDs = append(wantGitOpsIDs, ids...)
			default:
				t.Errorf("unclassified manage_gitops tool %q", tool)
			}
		}
	}
	slices.Sort(wantGitOpsIDs)
	if !slices.Equal(boundTools["manage_gitops"].ActionIDs, wantGitOpsIDs) {
		t.Errorf("manage_gitops ActionIDs = %v, want %v", boundTools["manage_gitops"].ActionIDs, wantGitOpsIDs)
	}

	// manage_helm verbs from actual AST switch in manageHelmInput.validate and dispatch switch in manageHelm.
	helmValidateFn := parseHandler(t, "tools_helm_write.go", "validate")
	helmValidateVerbs := stringCases(t, findSwitch(t, helmValidateFn.Body, "in.Action"))
	if len(helmValidateVerbs) != len(helmActionIDs) {
		t.Errorf("manageHelmInput.validate has %d verbs, want %d matching helmActionIDs", len(helmValidateVerbs), len(helmActionIDs))
	}
	for verb := range helmValidateVerbs {
		if _, ok := helmActionIDs[verb]; !ok {
			t.Errorf("manage_helm verb %q missing from helmActionIDs", verb)
		}
	}
	helmDispatchFn := parseHandler(t, "tools_helm_write.go", "manageHelm")
	helmDispatchCases := exprCases(t, findSwitch(t, helmDispatchFn.Body, "helmActionIDs[in.Action]"))
	if len(helmDispatchCases) != len(helmActionIDs) {
		t.Errorf("manageHelm dispatch switch has %d cases (%v), want %d matching helmActionIDs", len(helmDispatchCases), helmDispatchCases, len(helmActionIDs))
	}
	if !slices.Equal(boundTools["manage_helm"].ActionIDs, sortedActionIDsFromMap(helmActionIDs)) {
		t.Errorf("manage_helm ActionIDs = %v, want %v", boundTools["manage_helm"].ActionIDs, sortedActionIDsFromMap(helmActionIDs))
	}

	// Single-action tools and write-mode diagnose binding.
	for tool, wantID := range map[string]pkgactions.ActionID{
		"apply_resource":               resourceactions.ActionResourceApply,
		"patch_resource":               resourceactions.ActionResourcePatch,
		"delete_resource":              resourceactions.ActionResourceDelete,
		"exec_pod":                     resourceactions.ActionPodExec,
		"curl_service":                 resourceactions.ActionServiceCurl,
		"collect_application_evidence": resourceactions.ActionApplicationEvidence,
		"diagnose":                     resourceactions.ActionTraceProbeInCluster,
	} {
		if !slices.Equal(boundTools[tool].ActionIDs, []pkgactions.ActionID{wantID}) {
			t.Errorf("%s ActionIDs = %v, want [%s]", tool, boundTools[tool].ActionIDs, wantID)
		}
	}
}

func TestMCPLiveDispatchBoundVerbs(t *testing.T) {
	// Live dispatch smoke check for bound CronJob trigger and error-order
	// preservation via fake dynamic client (no loopback needed).
	cronGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	jobGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	cj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1", "kind": "CronJob",
		"metadata": map[string]any{"name": "nightly", "namespace": "prod"},
		"spec":     map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{}}},
	}}
	dyn := setupMCPDynamicResource(
		t,
		cronGVR,
		"CronJobList",
		k8s.APIResource{Group: "batch", Version: "v1", Kind: "CronJob", Name: "cronjobs", Namespaced: true},
		cj,
	).(*dynamicfake.FakeDynamicClient)
	ctx := context.Background()

	if _, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{
		Action: "trigger", Namespace: "prod", Name: "nightly", JobName: "nightly-manual-1",
	}); err != nil {
		t.Fatalf("handleManageCronJob trigger: %v", err)
	}
	if _, err := dyn.Tracker().Get(jobGVR, "prod", "nightly-manual-1"); err != nil {
		t.Fatalf("expected triggered Job in fake tracker: %v", err)
	}

	// Error order preserved: job_name on non-trigger fails before unknown-action check.
	if _, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{
		Action: "bogus", Namespace: "prod", Name: "nightly", JobName: "custom",
	}); err == nil || !strings.Contains(err.Error(), "job_name applies only to action=trigger") {
		t.Errorf("handleManageCronJob bogus+job_name err = %v, want job_name error", err)
	}
	if _, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{
		Action: "bogus", Namespace: "prod", Name: "nightly",
	}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("handleManageCronJob bogus err = %v, want unknown action error", err)
	}

	// Verify FluxCD rejects unsupported action before touching cluster.
	if _, _, err := handleManageGitOps(ctx, nil, manageGitOpsInput{
		Tool: "fluxcd", Kind: "kustomization", Action: "unknown", Namespace: "prod", Name: "app",
	}); err == nil || !strings.Contains(err.Error(), "unknown FluxCD action") {
		t.Errorf("handleManageGitOps unknown Flux action err = %v, want unknown FluxCD action", err)
	}

	// Verify Rollout rejects unsupported action.
	if _, _, err := handleManageRollout(ctx, nil, manageRolloutInput{
		Action: "bogus", Namespace: "prod", Name: "web",
	}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("handleManageRollout bogus err = %v, want unknown action", err)
	}
}
