package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/sveltos"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestHandleManageGitOpsPreservesProducerNoChange(t *testing.T) {
	gvr := schema.GroupVersionResource{
		Group: "argoproj.io", Version: "v1alpha1", Resource: "applications",
	}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata": map[string]any{
			"name": "demo", "namespace": "argocd",
		},
		"operation": map[string]any{"sync": map[string]any{"revision": "abc123"}},
		"status": map[string]any{
			"operationState": map[string]any{"phase": "Terminating"},
		},
	}}
	setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{
		Group: "argoproj.io", Version: "v1alpha1", Kind: "Application",
		Name: "applications", Namespaced: true, Verbs: []string{"get", "patch"},
	}, app)

	result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
		Action: "terminate", Tool: "argocd", Namespace: "argocd", Name: "demo",
	})
	if err != nil {
		t.Fatalf("handleManageGitOps: %v", err)
	}
	decoded := decodeToolResult(t, result)
	if decoded["status"] != "ok" || decoded["noChange"] != true {
		t.Fatalf("result = %+v, want status=ok and noChange=true", decoded)
	}
}

func TestManageGitOpsReportsExplicitPermissionDenied(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	dyn := setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: "Application", Name: gvr.Resource, Namespaced: true})
	dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "applications", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(`User "opaque-user" cannot patch resource "applications": requires one of ["container.thirdPartyObjects.update"] permission(s)`))
	})
	result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{Action: "refresh", Tool: "argocd", Namespace: "argocd", Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	decoded := decodeToolResult(t, result)
	if !result.IsError || decoded["error_code"] != "rbac_denied" || decoded["verb"] != "patch" || decoded["resource"] != "applications" || decoded["namespace"] != "argocd" {
		t.Fatalf("result=%+v", decoded)
	}
	if strings.Contains(decoded["error"].(string), "opaque-user") {
		t.Fatalf("raw identity in summary: %v", decoded)
	}
	if raw, ok := decoded["raw_error"].(string); !ok || !strings.Contains(raw, "container.thirdPartyObjects.update") {
		t.Fatalf("missing authorizer detail: %v", decoded)
	}
}

func TestManageGitOpsReportsAdmissionDenied(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	policy := apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: Application demo is change-frozen`))
	policy.ErrStatus.Reason, policy.ErrStatus.Code = metav1.StatusReasonInvalid, 422
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"webhook", apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(`admission webhook "validation.gatekeeper.sh" denied the request: missing owner`)), "Request for Application argocd/demo rejected by admission webhook validation.gatekeeper.sh: missing owner"},
		{"validating admission policy", policy, "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: Application demo is change-frozen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dyn := setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: "Application", Name: gvr.Resource, Namespaced: true})
			dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "applications", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.err
			})
			result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{Action: "refresh", Tool: "argocd", Namespace: "argocd", Name: "demo"})
			if err != nil {
				t.Fatal(err)
			}
			decoded := decodeToolResult(t, result)
			if !result.IsError || decoded["error_code"] != "admission_denied" || decoded["error"] != tc.want {
				t.Fatalf("result=%v", decoded)
			}
		})
	}
}

func TestManageGitOpsReportsUpstreamSourcePermissionDenied(t *testing.T) {
	for _, verb := range []string{"get", "patch"} {
		t.Run(verb, func(t *testing.T) {
			hr := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}}}
			chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": "shared", "namespace": "charts"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}}
			repo := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository", "metadata": map[string]any{"name": "repo", "namespace": "charts"}}}
			gvr := schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
			dyn := setupMCPDynamicResource(t, gvr, "HelmReleaseList", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: "HelmRelease", Name: gvr.Resource, Namespaced: true}, hr, chart, repo)
			dyn.(*dynamicfake.FakeDynamicClient).PrependReactor(verb, "helmrepositories", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "helmrepositories"}, "repo", errors.New(`User "alice" cannot `+verb+` resource "helmrepositories"`))
			})
			result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{Action: "sync-with-source", Tool: "fluxcd", Kind: "helmrelease", Namespace: "apps", Name: "demo"})
			if err != nil {
				t.Fatal(err)
			}
			decoded := decodeToolResult(t, result)
			if !result.IsError || decoded["error_code"] != "rbac_denied" || decoded["verb"] != verb || decoded["group"] != "source.toolkit.fluxcd.io" || decoded["resource"] != "helmrepositories" || decoded["kind"] != "HelmRepository" || decoded["namespace"] != "charts" || decoded["name"] != "repo" {
				t.Fatalf("result=%+v", decoded)
			}
		})
	}
}

// A sync-with-source can patch the source and then be refused on the target.
// The structured denial must still say the source was reconciled.
func TestManageGitOpsDenialAfterSourcesReconciledKeepsNote(t *testing.T) {
	ks := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo"}}}}
	repo := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "GitRepository", "metadata": map[string]any{"name": "repo", "namespace": "apps"}}}
	gvr := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	dyn := setupMCPDynamicResource(t, gvr, "KustomizationList", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: "Kustomization", Name: gvr.Resource, Namespaced: true}, ks, repo)
	sourcePatched := false
	dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "gitrepositories", func(ktesting.Action) (bool, runtime.Object, error) {
		sourcePatched = true
		return true, repo, nil
	})
	dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "kustomizations", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(`User "opaque-user" cannot patch resource "kustomizations"`))
	})
	result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{Action: "sync-with-source", Tool: "fluxcd", Kind: "kustomization", Namespace: "apps", Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	body := decodeToolResult(t, result)
	if !sourcePatched || !result.IsError || body["error_code"] != "rbac_denied" {
		t.Fatalf("sourcePatched=%v result=%+v", sourcePatched, body)
	}
	if note, _ := body["note"].(string); note != "Reconcile already requested for GitRepository apps/repo." {
		t.Fatalf("denial lost the partial-write note: %+v", body)
	}
	if strings.Contains(body["error"].(string), "opaque-user") {
		t.Fatalf("denial leaked the apiserver user: %+v", body)
	}
}

func TestManageGitOpsMiddleSourceDenialNamesRequestedObjects(t *testing.T) {
	for _, deniedResource := range []string{"helmcharts", "helmreleases"} {
		t.Run(deniedResource, func(t *testing.T) {
			hr := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}}}
			chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": "shared", "namespace": "charts"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}}
			repo := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository", "metadata": map[string]any{"name": "repo", "namespace": "charts"}}}
			gvr := schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
			dyn := setupMCPDynamicResource(t, gvr, "HelmReleaseList", k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Kind: "HelmRelease", Name: gvr.Resource, Namespaced: true}, hr, chart, repo)
			dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", deniedResource, func(action ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "demo", errors.New(`admission webhook "freeze" denied the request: frozen`))
			})
			result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{Action: "sync-with-source", Tool: "fluxcd", Kind: "helmrelease", Namespace: "apps", Name: "demo"})
			if err != nil {
				t.Fatal(err)
			}
			body := decodeToolResult(t, result)
			want := "Reconcile already requested for HelmRepository charts/repo"
			if deniedResource == "helmreleases" {
				want += ", HelmChart charts/shared"
			}
			if !result.IsError || body["error_code"] != "admission_denied" || body["note"] != want+"." {
				t.Fatalf("partial denial=%+v", body)
			}
		})
	}
}

func TestHandleManageGitOpsRollback(t *testing.T) {
	gvr := schema.GroupVersionResource{
		Group: "argoproj.io", Version: "v1alpha1", Resource: "applications",
	}
	setup := func(t *testing.T, syncPolicy map[string]any) {
		t.Helper()
		spec := map[string]any{"project": "default"}
		if syncPolicy != nil {
			spec["syncPolicy"] = syncPolicy
		}
		app := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
			"spec":       spec,
			"status": map[string]any{"history": []any{map[string]any{
				"id":       int64(0),
				"revision": "abc123",
				"source":   map[string]any{"repoURL": "https://example.com/repo", "path": "app"},
			}}},
		}}
		setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{
			Group: "argoproj.io", Version: "v1alpha1", Kind: "Application",
			Name: "applications", Namespaced: true, Verbs: []string{"get", "patch"},
		}, app)
	}
	historyID := func(id int64) *int64 { return &id }

	t.Run("history_id 0 starts a sync to the first entry", func(t *testing.T) {
		setup(t, nil)
		result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Action: "rollback", Tool: "argocd", Namespace: "argocd", Name: "demo", HistoryID: historyID(0),
		})
		if err != nil {
			t.Fatalf("handleManageGitOps: %v", err)
		}
		want := "Rollback to history #0 initiated for ArgoCD Application argocd/demo. Auto-sync is off. Later changes can still cause drift. Syncing or using manage_gitops with tool=argocd and action=resume deploys current Git and can undo the rollback."
		if got := decodeToolResult(t, result)["message"]; got != want {
			t.Fatalf("message = %q, want %q", got, want)
		}
		app, err := k8s.GetDynamicClient().Resource(gvr).Namespace("argocd").Get(context.Background(), "demo", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get app: %v", err)
		}
		if revision, _, _ := unstructured.NestedString(app.Object, "operation", "sync", "revision"); revision != "abc123" {
			t.Fatalf("operation.sync.revision = %q, want abc123; operation=%v", revision, app.Object["operation"])
		}
	})

	t.Run("dry-run only promises a preview", func(t *testing.T) {
		setup(t, nil)
		dryRun := true
		result, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Action: "rollback", Tool: "argocd", Namespace: "argocd", Name: "demo", HistoryID: historyID(0), DryRun: &dryRun,
		})
		if err != nil {
			t.Fatalf("handleManageGitOps: %v", err)
		}
		want := "Rollback dry-run to history #0 initiated for ArgoCD Application argocd/demo — preview only; no changes will be applied"
		if got := decodeToolResult(t, result)["message"]; got != want {
			t.Fatalf("message = %q, want %q", got, want)
		}
	})

	t.Run("missing history_id is rejected", func(t *testing.T) {
		setup(t, nil)
		if _, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Action: "rollback", Tool: "argocd", Namespace: "argocd", Name: "demo",
		}); err == nil {
			t.Fatal("expected an error without history_id")
		}
	})

	t.Run("auto-sync enabled is refused", func(t *testing.T) {
		setup(t, map[string]any{"automated": map[string]any{"prune": true}})
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Action: "rollback", Tool: "argocd", Namespace: "argocd", Name: "demo", HistoryID: historyID(0),
		})
		if !errors.Is(err, gitops.ErrAutoSyncEnabled) {
			t.Fatalf("expected ErrAutoSyncEnabled, got %v", err)
		}
		if !strings.Contains(err.Error(), "(MCP: manage_gitops with tool=argocd and action=suspend)") {
			t.Fatalf("error lacks the suspend action: %v", err)
		}
	})
}

// Through the real MCP decode path: an omitted prune doesn't prune, an
// omitted sync_options uses the Application's own, and [] clears them.
func TestManageGitOpsSyncDefaults(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	appOptions := []any{"CreateNamespace=true", "ServerSideApply=true"}
	for _, tc := range []struct {
		name        string
		args        map[string]any
		wantPrune   bool
		wantOptions []any
	}{
		{name: "defaults", args: map[string]any{}, wantOptions: appOptions},
		{name: "explicit empty options", args: map[string]any{"sync_options": []any{}}},
		{name: "explicit options and prune", args: map[string]any{"sync_options": []any{"Replace=true"}, "prune": true}, wantPrune: true, wantOptions: []any{"Replace=true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{
				Group: "argoproj.io", Version: "v1alpha1", Kind: "Application",
				Name: "applications", Namespaced: true, Verbs: []string{"get", "patch"},
			}, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
				"spec":       map[string]any{"project": "default", "syncPolicy": map[string]any{"syncOptions": appOptions}},
			}})
			args := map[string]any{"action": "sync", "tool": "argocd", "namespace": "argocd", "name": "demo"}
			for k, v := range tc.args {
				args[k] = v
			}
			res, err := connectTestServer(t).CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "manage_gitops", Arguments: args})
			if err != nil || res.IsError {
				t.Fatalf("CallTool: err=%v result=%s", err, renderContent(res.Content))
			}
			app, err := k8s.GetDynamicClient().Resource(gvr).Namespace("argocd").Get(context.Background(), "demo", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get app: %v", err)
			}
			sync, _, _ := unstructured.NestedMap(app.Object, "operation", "sync")
			if sync["prune"] != tc.wantPrune {
				t.Fatalf("prune = %#v, want %v", sync["prune"], tc.wantPrune)
			}
			got, _ := sync["syncOptions"].([]any)
			if len(got) != len(tc.wantOptions) || (len(got) > 0 && !reflect.DeepEqual(got, tc.wantOptions)) {
				t.Fatalf("syncOptions = %#v, want %#v", sync["syncOptions"], tc.wantOptions)
			}
			if username, _, _ := unstructured.NestedString(app.Object, "operation", "initiatedBy", "username"); username != "radar" {
				t.Fatalf("initiatedBy.username = %q, want radar without per-user auth", username)
			}
		})
	}
}

// sync_options is accepted only by sync: an explicit empty list sent to
// another action is refused like any other option it can't use.
func TestValidateGitOpsActionInputRejectsEmptySyncOptions(t *testing.T) {
	err := validateGitOpsActionInput("rollback", manageGitOpsInput{SyncOptions: []string{}})
	if err == nil || !strings.Contains(err.Error(), "sync_options") {
		t.Fatalf("error = %v, want sync_options rejected", err)
	}
}

// resume on an Application Radar never suspended turns auto-sync on with
// prune off, as Argo CD's UI does.
func TestManageGitOpsResumeNeverAutomatedLeavesPruneOff(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{
		Group: "argoproj.io", Version: "v1alpha1", Kind: "Application",
		Name: "applications", Namespaced: true, Verbs: []string{"get", "patch"},
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
		"spec":       map[string]any{"project": "default"},
	}})
	res, err := connectTestServer(t).CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "manage_gitops", Arguments: map[string]any{
		"action": "resume", "tool": "argocd", "namespace": "argocd", "name": "demo",
	}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: err=%v result=%s", err, renderContent(res.Content))
	}
	app, err := k8s.GetDynamicClient().Resource(gvr).Namespace("argocd").Get(context.Background(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get app: %v", err)
	}
	automated, _, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy", "automated")
	if !reflect.DeepEqual(automated, map[string]any{"prune": false, "selfHeal": false}) {
		t.Fatalf("automated = %#v, want prune and selfHeal off", automated)
	}
}

func TestManageGitOpsSyncAutoSyncRevisionGuidance(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	setupMCPDynamicResource(t, gvr, "ApplicationList", k8s.APIResource{
		Group: "argoproj.io", Version: "v1alpha1", Kind: "Application",
		Name: "applications", Namespaced: true, Verbs: []string{"get", "patch"},
	}, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "demo", "namespace": "argocd"},
		"spec": map[string]any{
			"source":     map[string]any{"targetRevision": "main"},
			"syncPolicy": map[string]any{"automated": map[string]any{}},
		},
	}})
	_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
		Action: "sync", Tool: "argocd", Namespace: "argocd", Name: "demo", Revision: "old-sha",
	})
	if !errors.Is(err, gitops.ErrAutoSyncEnabled) || !strings.Contains(err.Error(), "(MCP: manage_gitops with tool=argocd and action=suspend)") {
		t.Fatalf("error = %v, want ErrAutoSyncEnabled with MCP suspend guidance", err)
	}
	res, callErr := connectTestServer(t).CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "manage_gitops", Arguments: map[string]any{
		"action": "sync", "tool": "argocd", "namespace": "argocd", "name": "demo", "revision": "old-sha",
	}})
	if callErr != nil || !res.IsError || !strings.Contains(renderContent(res.Content), "action=suspend") {
		t.Fatalf("CallTool: err=%v result=%v, want tool error with suspend guidance", callErr, res)
	}
}

func strPtr(s string) *string { return &s }

func setupSveltosManageGitOps(t *testing.T, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	pGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR: "ClusterProfileList",
		pGVR:  "ProfileList",
	}, objs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", IsCRD: true, Verbs: []string{"get", "list", "patch"}},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "patch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "sveltos-test"})
	t.Cleanup(k8s.ResetTestDynamicState)
	return dyn
}

func makeSveltosProfileObj(kind, namespace, name, rv string, annotations map[string]string, terminating bool) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       kind,
		"metadata": map[string]any{
			"name":            name,
			"uid":             "profile-uid-1",
			"resourceVersion": rv,
		},
	}}
	if namespace != "" {
		obj.SetNamespace(namespace)
	}
	if annotations != nil {
		obj.SetAnnotations(annotations)
	}
	if terminating {
		now := metav1.Now()
		obj.SetDeletionTimestamp(&now)
	}
	return obj
}

func TestManageGitOpsSveltosValidation(t *testing.T) {
	setupSveltosManageGitOps(t)
	boolTrue := true
	histZero := int64(0)

	cases := []struct {
		name    string
		input   manageGitOpsInput
		wantErr string
	}{
		{
			name:    "unknown action for sveltos",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "suspend", Kind: "ClusterProfile", Name: "platform"},
			wantErr: `unknown Sveltos action "suspend"`,
		},
		{
			name:    "sync rejected for sveltos",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "sync", Kind: "ClusterProfile", Name: "platform"},
			wantErr: `unknown Sveltos action "sync"`,
		},
		{
			name:    "missing kind",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Name: "platform"},
			wantErr: "kind for Sveltos must be ClusterProfile or Profile",
		},
		{
			name:    "unsupported kind ClusterSummary",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterSummary", Namespace: "fleet", Name: "platform"},
			wantErr: "kind for Sveltos must be ClusterProfile or Profile",
		},
		{
			name:    "plural kind rejected",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "clusterprofiles", Name: "platform"},
			wantErr: "kind for Sveltos must be ClusterProfile or Profile",
		},
		{
			name:    "ClusterProfile rejects namespace",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Namespace: "fleet", Name: "platform"},
			wantErr: "ClusterProfile is cluster-scoped; omit namespace",
		},
		{
			name:    "ClusterProfile rejects underscore namespace",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Namespace: "_", Name: "platform"},
			wantErr: "ClusterProfile is cluster-scoped; omit namespace",
		},
		{
			name:    "Profile requires namespace",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "Profile", Name: "platform"},
			wantErr: "namespace is required for Sveltos Profile",
		},
		{
			name:    "Argo revision rejected on Sveltos pause",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", Revision: "main"},
			wantErr: `action "pause" does not accept fields: revision`,
		},
		{
			name:    "Argo flags rejected on Sveltos resume",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "resume", Kind: "ClusterProfile", Name: "platform", Prune: &boolTrue, DryRun: &boolTrue, Force: &boolTrue, ApplyOnly: &boolTrue, SyncOptions: []string{}, HistoryID: &histZero},
			wantErr: `action "resume" does not accept fields: prune, dry_run, force, apply_only, sync_options, history_id`,
		},
		{
			name:    "resource_version rejected on Argo sync",
			input:   manageGitOpsInput{Tool: "argocd", Action: "sync", Namespace: "argocd", Name: "app", ResourceVersion: strPtr("7")},
			wantErr: `action "sync" does not accept fields: resource_version`,
		},
		{
			name:    "empty resource_version rejected on Argo sync",
			input:   manageGitOpsInput{Tool: "argocd", Action: "sync", Namespace: "argocd", Name: "app", ResourceVersion: strPtr("")},
			wantErr: `action "sync" does not accept fields: resource_version`,
		},
		{
			name:    "resource_version rejected on Argo resume",
			input:   manageGitOpsInput{Tool: "argocd", Action: "resume", Namespace: "argocd", Name: "app", ResourceVersion: strPtr("7")},
			wantErr: `action "resume" does not accept fields: resource_version`,
		},
		{
			name:    "resource_version rejected on Flux suspend",
			input:   manageGitOpsInput{Tool: "fluxcd", Action: "suspend", Kind: "kustomization", Namespace: "flux-system", Name: "app", ResourceVersion: strPtr("7")},
			wantErr: `action "suspend" does not accept fields: resource_version`,
		},
		{
			name:    "empty resource_version rejected on Flux suspend",
			input:   manageGitOpsInput{Tool: "fluxcd", Action: "suspend", Kind: "kustomization", Namespace: "flux-system", Name: "app", ResourceVersion: strPtr("")},
			wantErr: `action "suspend" does not accept fields: resource_version`,
		},
		{
			name:    "empty resource_version rejected on Sveltos pause",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", UID: strPtr("profile-uid-1"), ResourceVersion: strPtr("")},
			wantErr: "resource_version must not be empty",
		},
		{
			name:    "missing resource_version rejected on Sveltos pause",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", UID: strPtr("profile-uid-1")},
			wantErr: "resource_version is required for Sveltos",
		},
		{
			name:    "missing uid rejected on Sveltos pause",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7")},
			wantErr: "uid is required for Sveltos",
		},
		{
			name:    "uid rejected on Argo sync",
			input:   manageGitOpsInput{Tool: "argocd", Action: "sync", Namespace: "argocd", Name: "app", UID: strPtr("u1")},
			wantErr: `action "sync" does not accept fields: uid`,
		},
		{
			name:    "empty uid rejected on Argo sync",
			input:   manageGitOpsInput{Tool: "argocd", Action: "sync", Namespace: "argocd", Name: "app", UID: strPtr("")},
			wantErr: `action "sync" does not accept fields: uid`,
		},
		{
			name:    "uid rejected on Flux suspend",
			input:   manageGitOpsInput{Tool: "fluxcd", Action: "suspend", Kind: "kustomization", Namespace: "flux-system", Name: "app", UID: strPtr("u1")},
			wantErr: `action "suspend" does not accept fields: uid`,
		},
		{
			name:    "empty uid rejected on Sveltos pause",
			input:   manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", UID: strPtr(""), ResourceVersion: strPtr("7")},
			wantErr: "uid must not be empty",
		},
		{
			name:    "Argo requires namespace",
			input:   manageGitOpsInput{Tool: "argocd", Action: "refresh", Name: "app"},
			wantErr: "namespace is required for ArgoCD operations",
		},
		{
			name:    "Flux requires namespace",
			input:   manageGitOpsInput{Tool: "fluxcd", Action: "reconcile", Kind: "kustomization", Name: "app"},
			wantErr: "namespace is required for FluxCD operations",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := handleManageGitOps(context.Background(), nil, tc.input)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestManageGitOpsSveltosPauseAndResume(t *testing.T) {
	for _, tc := range []struct {
		name            string
		kindInput       string
		canonicalKind   string
		resource        string
		namespace       string
		resourceVersion *string
		uid             *string
	}{
		{name: "ClusterProfile", kindInput: "clusterprofile", canonicalKind: "ClusterProfile", resource: "clusterprofiles", resourceVersion: strPtr("7"), uid: strPtr("profile-uid-1")},
		{name: "Profile", kindInput: "PROFILE", canonicalKind: "Profile", resource: "profiles", namespace: "fleet", resourceVersion: strPtr("7"), uid: strPtr("profile-uid-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := makeSveltosProfileObj(tc.canonicalKind, tc.namespace, "platform", "7", map[string]string{"example.org/keep": "yes"}, false)
			dyn := setupSveltosManageGitOps(t, obj)
			// Simulate apiserver bumping resourceVersion on patch.
			nextRV := "8"
			dyn.PrependReactor("patch", tc.resource, func(action ktesting.Action) (bool, runtime.Object, error) {
				pa := action.(ktesting.PatchAction)
				if pa.GetPatchType() != types.MergePatchType {
					t.Errorf("patch type = %v, want merge", pa.GetPatchType())
				}
				var body map[string]any
				if err := json.Unmarshal(pa.GetPatch(), &body); err != nil {
					t.Fatalf("unmarshal patch: %v", err)
				}
				meta, _ := body["metadata"].(map[string]any)
				if gotRV, _ := meta["resourceVersion"].(string); gotRV == "" {
					t.Errorf("patch omitted metadata.resourceVersion (blind write): %s", pa.GetPatch())
				}
				cur, err := dyn.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
				if err != nil {
					return true, nil, err
				}
				u := cur.(*unstructured.Unstructured).DeepCopy()
				anns := u.GetAnnotations()
				if anns == nil {
					anns = map[string]string{}
				}
				if annPatch, ok := meta["annotations"].(map[string]any); ok {
					for k, v := range annPatch {
						if v == nil {
							delete(anns, k)
						} else if s, ok := v.(string); ok {
							anns[k] = s
						}
					}
				}
				u.SetAnnotations(anns)
				u.SetResourceVersion(nextRV)
				if err := dyn.Tracker().Update(pa.GetResource(), u, pa.GetNamespace()); err != nil {
					return true, nil, err
				}
				return true, u, nil
			})

			// Pause
			res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
				Tool: "sveltos", Action: "pause", Kind: tc.kindInput, Namespace: tc.namespace, Name: "platform", ResourceVersion: tc.resourceVersion, UID: tc.uid,
			})
			if err != nil {
				t.Fatalf("pause: %v", err)
			}
			out := decodeToolResult(t, res)
			if out["status"] != "ok" || out["outcome"] != gitops.SveltosPauseOutcomeApplied || out["paused"] != true || out["pauseAnnotationPresent"] != true || out["resourceVersion"] != "8" || out["uid"] != "profile-uid-1" {
				t.Fatalf("pause result = %+v", out)
			}
			wantPauseState := map[string]string{"ClusterProfile": string(sveltos.PauseRequested), "Profile": string(sveltos.PausePaused)}[tc.canonicalKind]
			if out["pauseState"] != wantPauseState {
				t.Fatalf("pauseState = %v, want %q", out["pauseState"], wantPauseState)
			}
			msg, _ := out["message"].(string)
			for _, want := range []string{"Set the pause annotation", "once its controller sees it", "resourceVersion 8", "edits wait", "new matching clusters get nothing", "existing clusters keep"} {
				if !strings.Contains(msg, want) {
					t.Errorf("pause message %q missing %q", msg, want)
				}
			}

			// Idempotent pause with current version performs no patch.
			dyn.ClearActions()
			res, _, err = handleManageGitOps(context.Background(), nil, manageGitOpsInput{
				Tool: "sveltos", Action: "pause", Kind: tc.kindInput, Namespace: tc.namespace, Name: "platform", ResourceVersion: strPtr("8"), UID: tc.uid,
			})
			if err != nil {
				t.Fatalf("idempotent pause: %v", err)
			}
			out = decodeToolResult(t, res)
			_, hasNoChange := out["noChange"]
			if out["outcome"] != gitops.SveltosPauseOutcomeAlreadyInDesiredState || hasNoChange || out["resourceVersion"] != "8" || out["uid"] != "profile-uid-1" {
				t.Fatalf("idempotent pause = %+v", out)
			}
			if msg, _ := out["message"].(string); !strings.Contains(msg, "pause annotation was already set") {
				t.Errorf("idempotent pause message = %q, want observed annotation state", msg)
			}
			for _, a := range dyn.Actions() {
				if a.GetVerb() == "patch" {
					t.Fatalf("unexpected patch on idempotent pause: %v", dyn.Actions())
				}
			}

			// A stale version is rejected even if the pause annotation already matches.
			if _, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
				Tool: "sveltos", Action: "pause", Kind: tc.kindInput, Namespace: tc.namespace, Name: "platform", ResourceVersion: strPtr("7"), UID: tc.uid,
			}); err == nil || !strings.Contains(err.Error(), "changed") {
				t.Fatalf("stale no-op pause err = %v, want conflict/changed error", err)
			}

			// Resume
			nextRV = "9"
			res, _, err = handleManageGitOps(context.Background(), nil, manageGitOpsInput{
				Tool: "sveltos", Action: "resume", Kind: tc.kindInput, Namespace: tc.namespace, Name: "platform", ResourceVersion: strPtr("8"), UID: tc.uid,
			})
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			out = decodeToolResult(t, res)
			if out["status"] != "ok" || out["outcome"] != gitops.SveltosPauseOutcomeApplied || out["paused"] != false || out["pauseAnnotationPresent"] != false || out["pauseState"] != string(sveltos.PauseActive) || out["resourceVersion"] != "9" || out["uid"] != "profile-uid-1" {
				t.Fatalf("resume result = %+v", out)
			}
			msg, _ = out["message"].(string)
			for _, want := range []string{"Removed the pause annotation", "resourceVersion 9", "applying the current profile", "separate controller suspension stays"} {
				if !strings.Contains(msg, want) {
					t.Errorf("resume message %q missing %q", msg, want)
				}
			}

			// Verify unrelated annotation survived both writes.
			gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: tc.resource}
			cur, err := dyn.Resource(gvr).Namespace(tc.namespace).Get(context.Background(), "platform", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get after resume: %v", err)
			}
			if got := cur.GetAnnotations()["example.org/keep"]; got != "yes" {
				t.Errorf("example.org/keep = %q, want yes", got)
			}
			if _, stillPaused := cur.GetAnnotations()[sveltos.PauseAnnotation]; stillPaused {
				t.Errorf("pause annotation still set after resume: %v", cur.GetAnnotations())
			}
		})
	}

	// Verify real MCP CallTool wire path forwards resource_version and uid (mismatches conflict with zero patches).
	t.Run("MCP CallTool stale resource_version conflicts with zero patches", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		res, err := connectTestServer(t).CallTool(context.Background(), &mcpsdk.CallToolParams{
			Name: "manage_gitops",
			Arguments: map[string]any{
				"tool":             "sveltos",
				"action":           "pause",
				"kind":             "ClusterProfile",
				"name":             "platform",
				"resource_version": "6",
				"uid":              "profile-uid-1",
			},
		})
		if err != nil {
			t.Fatalf("CallTool transport err: %v", err)
		}
		if !res.IsError || !strings.Contains(renderContent(res.Content), "changed") {
			t.Fatalf("CallTool result = %s (isError=%v), want conflict error", renderContent(res.Content), res.IsError)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch on stale resource_version: %v", dyn.Actions())
			}
		}
	})

	t.Run("MCP CallTool mismatched uid conflicts with zero patches", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		res, err := connectTestServer(t).CallTool(context.Background(), &mcpsdk.CallToolParams{
			Name: "manage_gitops",
			Arguments: map[string]any{
				"tool":             "sveltos",
				"action":           "pause",
				"kind":             "ClusterProfile",
				"name":             "platform",
				"resource_version": "7",
				"uid":              "wrong-uid",
			},
		})
		if err != nil {
			t.Fatalf("CallTool transport err: %v", err)
		}
		if !res.IsError || !strings.Contains(renderContent(res.Content), "changed") {
			t.Fatalf("CallTool result = %s (isError=%v), want conflict error", renderContent(res.Content), res.IsError)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch on mismatched uid: %v", dyn.Actions())
			}
		}
	})

	t.Run("MCP CallTool rejects JSON null for resource_version and uid on every tool", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		client := connectTestServer(t)
		for _, field := range []string{"resource_version", "uid"} {
			for _, tc := range []struct {
				name string
				args map[string]any
			}{
				{
					name: "sveltos_" + field,
					args: map[string]any{"tool": "sveltos", "action": "pause", "kind": "ClusterProfile", "name": "platform", field: nil},
				},
				{
					name: "argocd_" + field,
					args: map[string]any{"tool": "argocd", "action": "sync", "namespace": "argocd", "name": "app", field: nil},
				},
				{
					name: "fluxcd_" + field,
					args: map[string]any{"tool": "fluxcd", "action": "suspend", "kind": "kustomization", "namespace": "flux-system", "name": "app", field: nil},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					dyn.ClearActions()
					res, err := client.CallTool(context.Background(), &mcpsdk.CallToolParams{
						Name:      "manage_gitops",
						Arguments: tc.args,
					})
					if err != nil {
						t.Fatalf("CallTool transport err: %v", err)
					}
					if !res.IsError {
						t.Fatalf("expected error for %s=null, got ok: %s", field, renderContent(res.Content))
					}
					if len(dyn.Actions()) != 0 {
						t.Fatalf("null %s touched Kubernetes: %v", field, dyn.Actions())
					}
				})
			}
		}
	})

	t.Run("no-op resume does not claim separate controller suspension", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		_ = unstructured.SetNestedField(obj.Object, true, "status", "reconciliationSuspended")
		dyn := setupSveltosManageGitOps(t, obj)
		res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "resume", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err != nil {
			t.Fatalf("no-op resume: %v", err)
		}
		out := decodeToolResult(t, res)
		msg, _ := out["message"].(string)
		_, hasNoChange := out["noChange"]
		if out["outcome"] != gitops.SveltosPauseOutcomeAlreadyInDesiredState || hasNoChange || !strings.Contains(msg, "already absent") || strings.Contains(strings.ToLower(msg), "suspension") {
			t.Fatalf("no-op resume = %+v", out)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch on no-op resume: %v", dyn.Actions())
			}
		}
	})
}

func TestManageGitOpsSveltosErrors(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}

	t.Run("version changed before patch", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "8", nil, false))
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("err = %v, want conflict/changed error", err)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch after version mismatch: %v", dyn.Actions())
			}
		}
	})

	t.Run("mismatched uid rejected with zero patches", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("other-uid"),
		})
		if err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("err = %v, want conflict/changed error", err)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch after uid mismatch: %v", dyn.Actions())
			}
		}
	})

	t.Run("matching uid succeeds", func(t *testing.T) {
		setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err != nil {
			t.Fatalf("matching uid pause: %v", err)
		}
		out := decodeToolResult(t, res)
		if out["status"] != "ok" || out["paused"] != true {
			t.Fatalf("result = %+v", out)
		}
	})

	t.Run("whitespace resource_version compared verbatim and conflicts with zero patches", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr(" "), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("err = %v, want conflict/changed error", err)
		}
		for _, a := range dyn.Actions() {
			if a.GetVerb() == "patch" {
				t.Fatalf("unexpected patch after whitespace version mismatch: %v", dyn.Actions())
			}
		}
	})

	t.Run("conflict racing patch", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		dyn.PrependReactor("patch", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewConflict(cpGVR.GroupResource(), "platform", nil)
		})
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("err = %v, want conflict/changed error", err)
		}
	})

	t.Run("mutating admission reverting pause annotation fails", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		dyn.PrependReactor("patch", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
			returned := obj.DeepCopy()
			returned.SetResourceVersion("8")
			returned.SetAnnotations(nil)
			return true, returned, nil
		})
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if !errors.Is(err, gitops.ErrPauseMutationNotApplied) {
			t.Fatalf("err = %v, want ErrPauseMutationNotApplied", err)
		}
	})

	t.Run("terminating pause refused", func(t *testing.T) {
		setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", map[string]string{sveltos.PauseAnnotation: "true"}, true))
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Fatalf("err = %v, want terminating error", err)
		}
	})

	t.Run("terminating unpaused resume refused", func(t *testing.T) {
		setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, true))
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "resume", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Fatalf("err = %v, want terminating error", err)
		}
	})

	t.Run("terminating paused resume allowed", func(t *testing.T) {
		setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", map[string]string{sveltos.PauseAnnotation: "true"}, true))
		res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "resume", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err != nil {
			t.Fatalf("resume terminating paused: %v", err)
		}
		out := decodeToolResult(t, res)
		if out["status"] != "ok" || out["paused"] != false || !strings.Contains(out["message"].(string), "finish deleting") {
			t.Fatalf("result = %+v", out)
		}
	})

	t.Run("not found", func(t *testing.T) {
		setupSveltosManageGitOps(t)
		_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "missing", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v, want not found", err)
		}
	})

	t.Run("forbidden on read returns structured rbac_denied", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		dyn.PrependReactor("get", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(cpGVR.GroupResource(), "platform", errors.New(`User "alice" cannot get resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`))
		})
		res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err != nil {
			t.Fatalf("unexpected transport err: %v", err)
		}
		decoded := decodeToolResult(t, res)
		if !res.IsError || decoded["error_code"] != "rbac_denied" || decoded["verb"] != "get" || decoded["resource"] != "clusterprofiles" || decoded["group"] != sveltos.ConfigGroup || decoded["kind"] != "ClusterProfile" {
			t.Fatalf("decoded = %+v, want rbac_denied", decoded)
		}
	})

	t.Run("forbidden on patch returns structured rbac_denied", func(t *testing.T) {
		dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
		dyn.PrependReactor("patch", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(cpGVR.GroupResource(), "platform", errors.New(`User "alice" cannot patch resource "clusterprofiles" in API group "config.projectsveltos.io" at the cluster scope`))
		})
		res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err != nil {
			t.Fatalf("unexpected transport err: %v", err)
		}
		decoded := decodeToolResult(t, res)
		if !res.IsError || decoded["error_code"] != "rbac_denied" || decoded["verb"] != "patch" || decoded["resource"] != "clusterprofiles" || decoded["group"] != sveltos.ConfigGroup || decoded["kind"] != "ClusterProfile" {
			t.Fatalf("decoded = %+v, want rbac_denied", decoded)
		}
	})

	t.Run("admission denial returns structured admission_denied", func(t *testing.T) {
		vap := apierrors.NewForbidden(cpGVR.GroupResource(), "platform", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: ClusterProfile platform is change-frozen`))
		vap.ErrStatus.Reason, vap.ErrStatus.Code = metav1.StatusReasonInvalid, 422
		for _, tc := range []struct {
			name string
			err  error
			want string
		}{
			{"webhook", apierrors.NewForbidden(cpGVR.GroupResource(), "platform", errors.New(`admission webhook "kyverno.svc" denied the request: change freeze`)), "Request for ClusterProfile platform rejected by admission webhook kyverno.svc: change freeze"},
			{"validating admission policy", vap, "Request for ClusterProfile platform rejected by ValidatingAdmissionPolicy freeze: ClusterProfile platform is change-frozen"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dyn := setupSveltosManageGitOps(t, makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false))
				dyn.PrependReactor("patch", "clusterprofiles", func(ktesting.Action) (bool, runtime.Object, error) {
					return true, nil, tc.err
				})
				res, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
					Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
				})
				if err != nil {
					t.Fatalf("unexpected transport err: %v", err)
				}
				decoded := decodeToolResult(t, res)
				if !res.IsError || decoded["error_code"] != "admission_denied" || decoded["error"] != tc.want {
					t.Fatalf("decoded = %+v, want admission_denied %q", decoded, tc.want)
				}
			})
		}
	})
}

func TestManageGitOpsSveltosNamespacePin(t *testing.T) {
	oldPin, oldTarget := k8s.ForceNamespaceScope, k8s.GetNamespaceScopeTarget()
	k8s.ForceNamespaceScope = true
	k8s.SetNamespaceScopeOverride("apps")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = oldPin
		k8s.SetNamespaceScopeOverride(oldTarget)
	})

	dyn := setupSveltosManageGitOps(t,
		makeSveltosProfileObj("Profile", "apps", "in-pin", "7", nil, false),
		makeSveltosProfileObj("Profile", "fleet", "out-pin", "7", nil, false),
		makeSveltosProfileObj("ClusterProfile", "", "cluster-wide", "7", nil, false),
	)

	// Profile outside the pin fails before touching Kubernetes.
	dyn.ClearActions()
	_, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
		Tool: "sveltos", Action: "pause", Kind: "Profile", Namespace: "fleet", Name: "out-pin", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
	})
	if err == nil || !strings.Contains(err.Error(), ReasonOutsideNamespacePin) {
		t.Fatalf("outside pin err = %v, want %s", err, ReasonOutsideNamespacePin)
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("outside pin touched Kubernetes: %v", dyn.Actions())
	}

	// Profile inside the pin succeeds.
	if _, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
		Tool: "sveltos", Action: "pause", Kind: "Profile", Namespace: "apps", Name: "in-pin", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
	}); err != nil {
		t.Fatalf("inside pin Profile pause failed: %v", err)
	}

	// ClusterProfile succeeds under a namespace pin.
	if _, _, err := handleManageGitOps(context.Background(), nil, manageGitOpsInput{
		Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "cluster-wide", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
	}); err != nil {
		t.Fatalf("ClusterProfile pause under pin failed: %v", err)
	}
}

func TestManageGitOpsRejectsNonServingConnection(t *testing.T) {
	t.Run("retired bound connection rejected for all tools with zero API calls", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		admissionA, err := k8s.CaptureServingConnection()
		if err != nil {
			t.Fatalf("CaptureServingConnection: %v", err)
		}
		staleCtx := admissionA.Bind(context.Background())

		// Retire serving connection A and admit a different serving connection B.
		k8s.RetireServingConnection()
		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-b"})
		dyn.ClearActions()

		for _, tc := range []struct {
			name  string
			input manageGitOpsInput
		}{
			{name: "sveltos", input: manageGitOpsInput{Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1")}},
			{name: "argocd", input: manageGitOpsInput{Tool: "argocd", Action: "refresh", Namespace: "argocd", Name: "demo"}},
			{name: "fluxcd", input: manageGitOpsInput{Tool: "fluxcd", Action: "reconcile", Kind: "kustomization", Namespace: "flux-system", Name: "demo"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, err := handleManageGitOps(staleCtx, nil, tc.input)
				if err == nil {
					t.Fatalf("expected error for stale bound connection")
				}
				var re *readError
				if !errors.As(err, &re) || re.code != "connection_changed" {
					t.Fatalf("err = %v, want connection_changed readError", err)
				}
			})
		}
		if actions := dyn.Actions(); len(actions) != 0 {
			t.Fatalf("stale bound connection made API calls: %v", actions)
		}
	})

	t.Run("unadmitted opening connection rejected with not-connected error and zero API calls", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		k8s.RetireServingConnection()
		// Simulate /mcp capturing Current() while the next connection is still opening.
		openingCtx := k8s.CaptureConnection(context.Background())
		dyn.ClearActions()

		_, _, err := handleManageGitOps(openingCtx, nil, manageGitOpsInput{
			Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
		})
		if err == nil {
			t.Fatalf("expected error for unadmitted opening connection")
		}
		var re *readError
		if !errors.As(err, &re) || (re.code != "cluster_connecting" && re.code != "cluster_disconnected") {
			t.Fatalf("err = %v, want cluster_connecting or cluster_disconnected", err)
		}
		if actions := dyn.Actions(); len(actions) != 0 {
			t.Fatalf("unadmitted connection made API calls: %v", actions)
		}
	})

	t.Run("configuration lock contention returns retryable busy error not connection_changed", func(t *testing.T) {
		obj := makeSveltosProfileObj("ClusterProfile", "", "platform", "7", nil, false)
		dyn := setupSveltosManageGitOps(t, obj)
		admission, err := k8s.CaptureServingConnection()
		if err != nil {
			t.Fatalf("CaptureServingConnection: %v", err)
		}
		boundCtx := admission.Bind(context.Background())
		dyn.ClearActions()

		var callErr error
		k8s.WithClusterConfiguration(func() {
			_, _, callErr = handleManageGitOps(boundCtx, nil, manageGitOpsInput{
				Tool: "sveltos", Action: "pause", Kind: "ClusterProfile", Name: "platform", ResourceVersion: strPtr("7"), UID: strPtr("profile-uid-1"),
			})
		})
		if callErr == nil {
			t.Fatalf("expected retryable busy error while configuration lock is held")
		}
		var re *readError
		if !errors.As(callErr, &re) {
			t.Fatalf("err = %v, want readError", callErr)
		}
		if re.code == "connection_changed" {
			t.Fatalf("lock contention reported connection_changed: %v", callErr)
		}
		if !strings.Contains(strings.ToLower(callErr.Error()), "busy") || !strings.Contains(strings.ToLower(callErr.Error()), "retry") {
			t.Fatalf("err = %v, want busy/retry message", callErr)
		}
		if actions := dyn.Actions(); len(actions) != 0 {
			t.Fatalf("lock-contended call made API calls: %v", actions)
		}
	})
}
