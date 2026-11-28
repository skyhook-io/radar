package mcp

import (
	"context"
	"slices"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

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

	// 3. Cross-check every verb in actual handler switch statements and tables
	//    against the live bindings so a new verb cannot slip past binding.

	// manage_workload verbs from actual AST switch.
	workloadFn := parseHandler(t, "tools_workloads.go", "handleManageWorkload")
	workloadCases := stringCases(t, findSwitch(t, workloadFn.Body, "strings.ToLower(input.Action)"))
	workloadKinds := map[string][]string{
		"restart":  {"deployment", "statefulset", "daemonset", "rollout"},
		"scale":    {"deployment", "statefulset", "rollout"},
		"rollback": {"deployment", "statefulset", "daemonset", "rollout"},
		"pause":    {"deployment"},
		"resume":   {"deployment"},
	}
	for verb := range workloadCases {
		kinds, ok := workloadKinds[verb]
		if !ok {
			t.Errorf("manage_workload verb %q is missing from test coverage expectations", verb)
			continue
		}
		for _, kind := range kinds {
			entry, ok := boundTools["manage_workload"].Resolve(map[string]any{"kind": kind, "action": verb})
			if !ok || !slices.Contains(boundTools["manage_workload"].ActionIDs, entry.Spec.ID) {
				t.Errorf("manage_workload Resolve(kind=%s, action=%s) = %q (ok=%v)", kind, verb, entry.Spec.ID, ok)
			}
		}
	}

	// manage_rollout verbs from shared rolloutActions table.
	for verb, op := range rolloutActions {
		entry, ok := boundTools["manage_rollout"].Resolve(map[string]any{"action": verb})
		if !ok || entry.Spec.ID != op.ActionID {
			t.Errorf("manage_rollout Resolve(action=%s) = %q (ok=%v), want %q", verb, entry.Spec.ID, ok, op.ActionID)
		}
	}

	// manage_cronjob verbs from actual AST switch.
	cronFn := parseHandler(t, "tools_workloads.go", "handleManageCronJob")
	for verb := range stringCases(t, findSwitch(t, cronFn.Body, "action")) {
		entry, ok := boundTools["manage_cronjob"].Resolve(map[string]any{"action": verb})
		if !ok || entry.Spec.ID != cronJobActionIDs[verb] {
			t.Errorf("manage_cronjob Resolve(action=%s) = %q (ok=%v), want %q", verb, entry.Spec.ID, ok, cronJobActionIDs[verb])
		}
	}

	// manage_node verbs from actual AST switch.
	nodeFn := parseHandler(t, "tools_workloads.go", "handleManageNode")
	for verb := range stringCases(t, findSwitch(t, nodeFn.Body, "action")) {
		entry, ok := boundTools["manage_node"].Resolve(map[string]any{"action": verb})
		if !ok || entry.Spec.ID != nodeActionIDs[verb] {
			t.Errorf("manage_node Resolve(action=%s) = %q (ok=%v), want %q", verb, entry.Spec.ID, ok, nodeActionIDs[verb])
		}
	}

	// manage_gitops Argo CD + Flux verbs from actual AST switch.
	gitopsFn := parseHandler(t, "tools_gitops.go", "handleManageGitOps")
	for tool, clause := range stringCases(t, findSwitch(t, gitopsFn.Body, "tool")) {
		for verb := range stringCases(t, findSwitch(t, clause, "action")) {
			switch tool {
			case "argocd":
				entry, ok := boundTools["manage_gitops"].Resolve(map[string]any{"tool": "argocd", "action": verb})
				if !ok || entry.Spec.ID != argoCDActionIDs[verb] {
					t.Errorf("manage_gitops argocd Resolve(action=%s) = %q (ok=%v), want %q", verb, entry.Spec.ID, ok, argoCDActionIDs[verb])
				}
			case "fluxcd":
				kinds := []string{"kustomization", "helmrelease", "gitrepository", "ocirepository", "helmrepository", "helmchart", "bucket"}
				if verb != "sync-with-source" {
					kinds = append(kinds, "alert")
				}
				for _, kind := range kinds {
					entry, ok := boundTools["manage_gitops"].Resolve(map[string]any{"tool": "fluxcd", "kind": kind, "action": verb})
					if !ok || !slices.Contains(boundTools["manage_gitops"].ActionIDs, entry.Spec.ID) {
						t.Errorf("manage_gitops fluxcd Resolve(kind=%s, action=%s) = %q (ok=%v)", kind, verb, entry.Spec.ID, ok)
					}
				}
			default:
				t.Errorf("unclassified manage_gitops tool %q", tool)
			}
		}
	}

	// manage_helm verbs from actual AST switch in manageHelmInput.validate.
	helmFn := parseHandler(t, "tools_helm_write.go", "validate")
	for verb := range stringCases(t, findSwitch(t, helmFn.Body, "in.Action")) {
		entry, ok := boundTools["manage_helm"].Resolve(map[string]any{"action": verb})
		if !ok || entry.Spec.ID != helmActionIDs[verb] {
			t.Errorf("manage_helm Resolve(action=%s) = %q (ok=%v), want %q", verb, entry.Spec.ID, ok, helmActionIDs[verb])
		}
	}

	// Single-action tools & diagnose conditional operational probe.
	for tool, wantID := range map[string]pkgactions.ActionID{
		"apply_resource":               resourceactions.ActionResourceApply,
		"patch_resource":               resourceactions.ActionResourcePatch,
		"delete_resource":              resourceactions.ActionResourceDelete,
		"exec_pod":                     resourceactions.ActionPodExec,
		"curl_service":                 resourceactions.ActionServiceCurl,
		"collect_application_evidence": resourceactions.ActionApplicationEvidence,
	} {
		entry, ok := boundTools[tool].Resolve(nil)
		if !ok || entry.Spec.ID != wantID {
			t.Errorf("%s Resolve() = %q (ok=%v), want %q", tool, entry.Spec.ID, ok, wantID)
		}
	}
	if _, ok := boundTools["diagnose"].Resolve(map[string]any{"in_cluster": false}); ok {
		t.Error("diagnose Resolve(in_cluster=false) unexpectedly matched a write action")
	}
	if entry, ok := boundTools["diagnose"].Resolve(map[string]any{"in_cluster": true}); !ok || entry.Spec.ID != resourceactions.ActionTraceProbeInCluster {
		t.Errorf("diagnose Resolve(in_cluster=true) = %q (ok=%v), want %q", entry.Spec.ID, ok, resourceactions.ActionTraceProbeInCluster)
	}
}

func TestMCPLiveDispatchBoundVerbs(t *testing.T) {
	// Live dispatch smoke check for bound CronJob trigger and Rollout abort via
	// fake dynamic client (no loopback needed).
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

	// Verify FluxCD bound dispatch rejects unsupported action before touching cluster.
	if _, _, err := handleManageGitOps(ctx, nil, manageGitOpsInput{
		Tool: "fluxcd", Kind: "kustomization", Action: "unknown", Namespace: "prod", Name: "app",
	}); err == nil {
		t.Error("handleManageGitOps accepted unknown Flux action")
	}
}
