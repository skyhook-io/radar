package mcp

import (
	"context"
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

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

	// 2. Full write+exec server + in-cluster HTTP tool: every non-read-only tool must be bound.
	tools, reg := listRegisteredToolsWithRegistry(t, true)
	httpSrv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "radar-http-test", Version: "test"}, nil)
	httpReg := newToolParamRegistry()
	boolPtr := func(b bool) *bool { return &b }
	registerHTTPTools(httpSrv, httpReg, &mcpsdk.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)})
	if b, ok := httpReg.actions["curl_service"]; !ok || !slices.Equal(b.ActionIDs, []resourceactions.ActionID{resourceactions.ActionServiceCurl}) {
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
			t.Errorf("non-read-only MCP tool %q has no resourceactions binding", tool.Name)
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

	// 3. Cross-check live handler switches against registered bindings.
	workloadFn := parseHandler(t, "tools_workloads.go", "handleManageWorkload")
	workloadCases := stringCases(t, findSwitch(t, workloadFn.Body, "strings.ToLower(input.Action)"))
	workloadKinds := map[string][]string{
		"restart":  {"deployments", "statefulsets", "daemonsets", "rollouts"},
		"scale":    {"deployments", "statefulsets", "rollouts"},
		"rollback": {"deployments", "statefulsets", "daemonsets", "rollouts"},
		"pause":    {"deployments"},
		"resume":   {"deployments"},
	}
	var wantWorkloadIDs []resourceactions.ActionID
	for verb := range workloadCases {
		kinds, ok := workloadKinds[verb]
		if !ok {
			t.Errorf("manage_workload verb %q missing from expectations", verb)
			continue
		}
		for _, kind := range kinds {
			var key resourceactions.ActionKey
			if kind == "rollouts" {
				key = resourceactions.ActionKey{Group: rollouts.GVR.Group, Kind: "Rollout", Verb: verb}
			} else {
				builtin, ok := resourceid.BuiltinForName(kind)
				if !ok {
					t.Fatalf("unknown builtin workload kind %q", kind)
				}
				key = resourceactions.ActionKey{Group: builtin.Group, Kind: builtin.Kind, Verb: verb}
			}
			wantWorkloadIDs = append(wantWorkloadIDs, key.ID())
		}
	}
	slices.Sort(wantWorkloadIDs)
	if !slices.Equal(boundTools["manage_workload"].ActionIDs, wantWorkloadIDs) {
		t.Errorf("manage_workload ActionIDs = %v, want %v", boundTools["manage_workload"].ActionIDs, wantWorkloadIDs)
	}

	wantRolloutIDs := []resourceactions.ActionID{
		"argoproj.io/Rollout/abort",
		"argoproj.io/Rollout/promote",
		"argoproj.io/Rollout/promote-full",
		"argoproj.io/Rollout/retry",
		"argoproj.io/Rollout/skip-step",
	}
	if !slices.Equal(boundTools["manage_rollout"].ActionIDs, wantRolloutIDs) {
		t.Errorf("manage_rollout ActionIDs = %v, want %v", boundTools["manage_rollout"].ActionIDs, wantRolloutIDs)
	}

	cronFn := parseHandler(t, "tools_workloads.go", "handleManageCronJob")
	if got := exprCases(t, findSwitch(t, cronFn.Body, "actionID")); len(got) != len(cronJobActionIDs) {
		t.Errorf("handleManageCronJob switch has %d cases (%v), want %d", len(got), got, len(cronJobActionIDs))
	}
	if !slices.Equal(boundTools["manage_cronjob"].ActionIDs, sortedActionIDsFromMap(cronJobActionIDs)) {
		t.Errorf("manage_cronjob ActionIDs = %v, want %v", boundTools["manage_cronjob"].ActionIDs, sortedActionIDsFromMap(cronJobActionIDs))
	}

	nodeFn := parseHandler(t, "tools_workloads.go", "handleManageNode")
	if got := exprCases(t, findSwitch(t, nodeFn.Body, "actionID")); len(got) != len(nodeActionIDs) {
		t.Errorf("handleManageNode switch has %d cases (%v), want %d", len(got), got, len(nodeActionIDs))
	}
	if !slices.Equal(boundTools["manage_node"].ActionIDs, sortedActionIDsFromMap(nodeActionIDs)) {
		t.Errorf("manage_node ActionIDs = %v, want %v", boundTools["manage_node"].ActionIDs, sortedActionIDsFromMap(nodeActionIDs))
	}

	gitopsFn := parseHandler(t, "tools_gitops.go", "handleManageGitOps")
	toolClauses := stringCases(t, findSwitch(t, gitopsFn.Body, "tool"))
	if got := exprCases(t, findSwitch(t, toolClauses["argocd"], "actionID")); len(got) != len(argoCDActionIDs) {
		t.Errorf("handleManageGitOps argocd switch has %d cases (%v), want %d", len(got), got, len(argoCDActionIDs))
	}
	fluxCases := stringCases(t, findSwitch(t, toolClauses["fluxcd"], "action"))
	if len(fluxCases) != len(fluxActionVerbs) {
		t.Errorf("handleManageGitOps fluxcd switch has %d verbs, want %d", len(fluxCases), len(fluxActionVerbs))
	}
	var wantGitOpsIDs []resourceactions.ActionID
	wantGitOpsIDs = append(wantGitOpsIDs, sortedActionIDsFromMap(argoCDActionIDs)...)
	for verb := range fluxCases {
		wantGitOpsIDs = append(wantGitOpsIDs, resourceactions.FluxActionIDs(verb)...)
	}
	slices.Sort(wantGitOpsIDs)
	if !slices.Equal(boundTools["manage_gitops"].ActionIDs, wantGitOpsIDs) {
		t.Errorf("manage_gitops ActionIDs = %v, want %v", boundTools["manage_gitops"].ActionIDs, wantGitOpsIDs)
	}

	helmValidateFn := parseHandler(t, "tools_helm_write.go", "validate")
	helmValidateVerbs := stringCases(t, findSwitch(t, helmValidateFn.Body, "in.Action"))
	if len(helmValidateVerbs) != len(helmActionIDs) {
		t.Errorf("manageHelmInput.validate has %d verbs, want %d", len(helmValidateVerbs), len(helmActionIDs))
	}
	helmDispatchFn := parseHandler(t, "tools_helm_write.go", "manageHelm")
	if got := exprCases(t, findSwitch(t, helmDispatchFn.Body, "helmActionIDs[in.Action]")); len(got) != len(helmActionIDs) {
		t.Errorf("manageHelm dispatch switch has %d cases (%v), want %d", len(got), got, len(helmActionIDs))
	}
	if !slices.Equal(boundTools["manage_helm"].ActionIDs, sortedActionIDsFromMap(helmActionIDs)) {
		t.Errorf("manage_helm ActionIDs = %v, want %v", boundTools["manage_helm"].ActionIDs, sortedActionIDsFromMap(helmActionIDs))
	}

	for tool, wantID := range map[string]resourceactions.ActionID{
		"apply_resource":               resourceactions.ActionResourceApply,
		"patch_resource":               resourceactions.ActionResourcePatch,
		"delete_resource":              resourceactions.ActionResourceDelete,
		"exec_pod":                     resourceactions.ActionPodExec,
		"curl_service":                 resourceactions.ActionServiceCurl,
		"collect_application_evidence": resourceactions.ActionApplicationEvidence,
		"diagnose":                     resourceactions.ActionTraceProbeInCluster,
	} {
		if !slices.Equal(boundTools[tool].ActionIDs, []resourceactions.ActionID{wantID}) {
			t.Errorf("%s ActionIDs = %v, want [%s]", tool, boundTools[tool].ActionIDs, wantID)
		}
	}
}

func TestMCPLiveDispatchBoundVerbs(t *testing.T) {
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

	if _, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{
		Action: "suspend", Namespace: "prod", Name: "nightly",
	}); err != nil {
		t.Fatalf("handleManageCronJob suspend: %v", err)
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

	// Argo CD unknown action rejected through shared argoCDActionIDs dispatch map.
	if _, _, err := handleManageGitOps(ctx, nil, manageGitOpsInput{
		Tool: "argocd", Action: "unknown", Namespace: "argocd", Name: "app",
	}); err == nil || !strings.Contains(err.Error(), "unknown ArgoCD action") {
		t.Errorf("handleManageGitOps unknown ArgoCD action err = %v, want unknown ArgoCD action", err)
	}

	// Flux unknown action and Rollout unknown action rejected cleanly.
	if _, _, err := handleManageGitOps(ctx, nil, manageGitOpsInput{
		Tool: "fluxcd", Kind: "kustomization", Action: "unknown", Namespace: "prod", Name: "app",
	}); err == nil || !strings.Contains(err.Error(), "unknown FluxCD action") {
		t.Errorf("handleManageGitOps unknown Flux action err = %v, want unknown FluxCD action", err)
	}
	if _, _, err := handleManageRollout(ctx, nil, manageRolloutInput{
		Action: "bogus", Namespace: "prod", Name: "web",
	}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("handleManageRollout bogus err = %v, want unknown action error", err)
	}

	// Flux sync-with-source refuses GitRepository (only Kustomization and HelmRelease support it).
	gitRepoGVR := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
	gitRepo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.toolkit.fluxcd.io/v1",
		"kind":       "GitRepository",
		"metadata":   map[string]any{"name": "podinfo", "namespace": "flux-system"},
		"spec":       map[string]any{"url": "https://example.invalid/podinfo"},
	}}
	setupMCPDynamicResource(
		t,
		gitRepoGVR,
		"GitRepositoryList",
		k8s.APIResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository", Name: "gitrepositories", Namespaced: true, IsCRD: true},
		gitRepo,
	)
	if _, _, err := handleManageGitOps(ctx, nil, manageGitOpsInput{
		Tool: "fluxcd", Kind: "gitrepository", Action: "sync-with-source", Namespace: "flux-system", Name: "podinfo",
	}); err == nil || !strings.Contains(err.Error(), "only supported for Kustomization and HelmRelease") {
		t.Errorf("handleManageGitOps GitRepository sync-with-source err = %v, want unsupported error", err)
	}
}

func TestMCPLiveDispatchPatchOnlyParityWithGetDenied(t *testing.T) {
	depGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	stsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}
	dsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	cjGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}

	objs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": "web", "namespace": "shop"},
			"spec":     map[string]any{"replicas": int64(2)},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"name": "db", "namespace": "shop"},
			"spec":     map[string]any{"replicas": int64(3)},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "DaemonSet",
			"metadata": map[string]any{"name": "agent", "namespace": "shop"},
			"spec":     map[string]any{},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "batch/v1", "kind": "CronJob",
			"metadata": map[string]any{"name": "nightly", "namespace": "ops"},
			"spec":     map[string]any{"suspend": false},
		}},
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		depGVR: "DeploymentList",
		stsGVR: "StatefulSetList",
		dsGVR:  "DaemonSetList",
		cjGVR:  "CronJobList",
	}, objs...)
	dyn.PrependReactor("get", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true},
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true},
		{Group: "apps", Version: "v1", Kind: "DaemonSet", Name: "daemonsets", Namespaced: true},
		{Group: "batch", Version: "v1", Kind: "CronJob", Name: "cronjobs", Namespaced: true},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	ctx := context.Background()
	replicas := int32(4)
	cases := []struct {
		name string
		call func() (*mcpsdk.CallToolResult, error)
	}{
		{"scale_deployment", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageWorkload(ctx, nil, manageWorkloadInput{Action: "scale", Kind: "deployment", Namespace: "shop", Name: "web", Replicas: &replicas})
			return res, err
		}},
		{"pause_deployment", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageWorkload(ctx, nil, manageWorkloadInput{Action: "pause", Kind: "deployment", Namespace: "shop", Name: "web"})
			return res, err
		}},
		{"resume_deployment", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageWorkload(ctx, nil, manageWorkloadInput{Action: "resume", Kind: "deployment", Namespace: "shop", Name: "web"})
			return res, err
		}},
		{"restart_statefulset", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageWorkload(ctx, nil, manageWorkloadInput{Action: "restart", Kind: "statefulset", Namespace: "shop", Name: "db"})
			return res, err
		}},
		{"restart_daemonset", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageWorkload(ctx, nil, manageWorkloadInput{Action: "restart", Kind: "daemonset", Namespace: "shop", Name: "agent"})
			return res, err
		}},
		{"suspend_cronjob", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{Action: "suspend", Namespace: "ops", Name: "nightly"})
			return res, err
		}},
		{"resume_cronjob", func() (*mcpsdk.CallToolResult, error) {
			res, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{Action: "resume", Namespace: "ops", Name: "nightly"})
			return res, err
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dyn.ClearActions()
			res, err := tc.call()
			if err != nil {
				t.Fatalf("%s failed under GET-denied RBAC: %v", tc.name, err)
			}
			out := decodeToolResult(t, res)
			if out["status"] != "ok" {
				t.Fatalf("%s result = %+v, want status=ok", tc.name, out)
			}
			var gets, patches int
			for _, a := range dyn.Actions() {
				switch a.GetVerb() {
				case "get":
					gets++
				case "patch":
					patches++
				}
			}
			if gets != 0 || patches != 1 {
				t.Fatalf("%s actions: gets=%d patches=%d, want 0/1 (actions=%v)", tc.name, gets, patches, dyn.Actions())
			}
		})
	}
}
