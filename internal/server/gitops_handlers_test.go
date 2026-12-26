package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	gitopsinsights "github.com/skyhook-io/radar/pkg/gitops/insights"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
	"github.com/skyhook-io/radar/pkg/k8score"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// TestWriteGitOpsErrorStatusMapping pins the typed-sentinel → HTTP
// status mapping that every GitOps mutating handler depends on. The
// operations layer returns sentinel errors (ErrResourceTerminating,
// ErrOperationInProgress, etc); writeGitOpsError maps each to a
// specific HTTP status code that the frontend special-cases for soft
// vs hard error toasts. A bad case-clause refactor that re-orders or
// drops a branch would silently downgrade 409 → 500, regressing the
// frontend's terminating-toast UX without any operation-layer test
// catching it.
func TestWriteGitOpsErrorStatusMapping(t *testing.T) {
	gvr := schema.GroupResource{Group: "argoproj.io", Resource: "applications"}
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{
			name:       "K8s NotFound (resource missing)",
			err:        apierrors.NewNotFound(gvr, "demo"),
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "K8s Forbidden (RBAC denied)",
			err:        apierrors.NewForbidden(gvr, "demo", errors.New("rbac denied")),
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "ErrHistoryEntryNotFound → 404",
			err:        gitops.ErrHistoryEntryNotFound,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "ErrOperationInProgress → 409",
			err:        gitops.ErrOperationInProgress,
			wantStatus: http.StatusConflict,
		},
		{
			name:       "ErrResourceTerminating → 409",
			err:        gitops.ErrResourceTerminating,
			wantStatus: http.StatusConflict,
		},
		{
			name:       "wrapped ErrResourceTerminating still maps to 409",
			err:        errors.Join(gitops.ErrResourceTerminating, errors.New("extra context")),
			wantStatus: http.StatusConflict,
		},
		{
			name:       "ErrNoOperationInProgress → 400",
			err:        gitops.ErrNoOperationInProgress,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "ErrInvalidResourceSelection → 400",
			err:        gitops.ErrInvalidResourceSelection,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "wrapped ErrInvalidRevision → 400",
			err:        errors.Join(gitops.ErrInvalidRevision, errors.New("multi-source Application")),
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "wrapped ErrAutoSyncEnabled → 409",
			err:        errors.Join(gitops.ErrAutoSyncEnabled, errors.New("extra context")),
			wantStatus: http.StatusConflict,
		},
		{
			name:       "ErrHistoryEntryNotRollbackable → 400",
			err:        gitops.ErrHistoryEntryNotRollbackable,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "unclassified K8s Invalid → 500",
			err:        apierrors.NewInvalid(schema.GroupKind{Group: "argoproj.io", Kind: "Application"}, "demo", nil),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "K8s TooManyRequests (throttling) → 500",
			err:        apierrors.NewTooManyRequests("rate limited", 1),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "K8s Timeout → 500",
			err:        apierrors.NewTimeoutError("apiserver timeout", 1),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "K8s ServerTimeout → 500",
			err:        apierrors.NewServerTimeout(gvr, "patch", 1),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "K8s ServiceUnavailable → 500",
			err:        apierrors.NewServiceUnavailable("apiserver restarting"),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "context.DeadlineExceeded → 504",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusGatewayTimeout,
		},
		{
			name:       "unrecognized error → 500",
			err:        errors.New("something else"),
			wantStatus: http.StatusInternalServerError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			s := &Server{}
			s.writeGitOpsError(rr, tt.err, "argo", "sync", "argocd", "demo")
			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (err=%v)", rr.Code, tt.wantStatus, tt.err)
			}
			body := rr.Body.String()
			if !strings.Contains(body, "error") {
				t.Fatalf("expected JSON body with 'error' field; got %q", body)
			}
		})
	}
}

// TestEventMatchesGroup pins the cross-group event filter used by the
// insights resolver's RecentEvents path. Without correct group matching,
// events from a CNPG Cluster could surface on a CAPI Cluster insights
// view (kind+name collide across groups), or vice versa.
func TestEventMatchesGroup(t *testing.T) {
	cases := []struct {
		name       string
		group      string
		apiVersion string
		want       bool
	}{
		{name: "exact group match (grouped kind)", group: "argoproj.io", apiVersion: "argoproj.io/v1alpha1", want: true},
		{name: "different group rejected", group: "argoproj.io", apiVersion: "fluxcd.io/v1", want: false},
		{name: "core (no slash) accepted when caller asks for any group", group: "", apiVersion: "v1", want: true},
		{name: "core apiVersion, requested group → rejected (event is on a core kind)", group: "argoproj.io", apiVersion: "v1", want: false},
		{name: "empty apiVersion accepted (informer stripped it)", group: "argoproj.io", apiVersion: "", want: true},
		{name: "empty group accepted (caller doesn't care)", group: "", apiVersion: "argoproj.io/v1alpha1", want: true},
		{name: "subgroup not equal to parent group rejected", group: "fluxcd.io", apiVersion: "kustomize.toolkit.fluxcd.io/v1", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := eventMatchesGroup(tc.group, tc.apiVersion); got != tc.want {
				t.Fatalf("eventMatchesGroup(%q, %q) = %v, want %v", tc.group, tc.apiVersion, got, tc.want)
			}
		})
	}
}

// HasNamespaceAccess is the gitopsRequest method that handlers call before
// running the (potentially expensive) topology+tree build. It mirrors the
// readscope.NoNamespaceAccess contract (tested in server_auth_test.go) but as a
// method on the request struct, so this guards against the predicate
// drifting out of sync with the underlying helper.
func TestGitopsRequestHasNamespaceAccess(t *testing.T) {
	cases := []struct {
		name string
		ns   []string
		want bool
	}{
		{name: "nil → allowed (no filter)", ns: nil, want: true},
		{name: "empty slice → denied", ns: []string{}, want: false},
		{name: "specific ns → allowed", ns: []string{"argocd"}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &gitopsRequest{AllowedNamespaces: tc.ns}
			if got := req.HasNamespaceAccess(); got != tc.want {
				t.Fatalf("HasNamespaceAccess() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFilterGitOpsTreeForUserAppliesNamespaceAndClusterScope(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("gitops-tree-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}})
	s.permCache.Get("gitops-tree-user", nil).SetCanI("get", "apps", "deployments", "team-a", true)
	req := &gitopsRequest{AllowedNamespaces: []string{"team-a"}}
	tree := &gitopstree.ResourceTree{
		Root: gitopstree.Node{ID: "root", Role: gitopstree.RoleRoot, Ref: gitopstree.ResourceRef{Kind: "Application", Namespace: "argocd", Name: "app"}},
		Nodes: []gitopstree.Node{
			{ID: "root", Role: gitopstree.RoleRoot, Ref: gitopstree.ResourceRef{Kind: "Application", Namespace: "argocd", Name: "app"}},
			{ID: "allowed", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "Deployment", Namespace: "team-a", Name: "api"}},
			{ID: "other-ns", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "Deployment", Namespace: "team-b", Name: "api"}},
			{ID: "node", Role: gitopstree.RoleGenerated, Ref: gitopstree.ResourceRef{Kind: "Node", Name: "worker-1"}},
		},
		Edges: []gitopstree.Edge{
			{Source: "root", Target: "allowed", Type: gitopstree.EdgeOwns},
			{Source: "root", Target: "other-ns", Type: gitopstree.EdgeOwns},
			{Source: "allowed", Target: "node", Type: gitopstree.EdgeOwns},
		},
	}
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree/applications/argocd/app", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "gitops-tree-user"}))

	got := s.filterGitOpsTreeForUser(r, req, tree)
	if len(got.Nodes) != 2 {
		t.Fatalf("expected root + one allowed namespaced node, got %#v", got.Nodes)
	}
	for _, node := range got.Nodes {
		if node.ID == "other-ns" || node.ID == "node" {
			t.Fatalf("node %q should have been hidden by RBAC filter: %#v", node.ID, got.Nodes)
		}
	}
	if len(got.Edges) != 1 || got.Edges[0].Target != "allowed" {
		t.Fatalf("expected only edge to allowed node, got %#v", got.Edges)
	}
	if got.Summary.Declared != 1 || got.Summary.Generated != 0 {
		t.Fatalf("summary not recomputed after filtering: %#v", got.Summary)
	}
	if len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "hidden by RBAC") {
		t.Fatalf("expected RBAC warning, got %#v", got.Warnings)
	}
}

func TestGitOpsFinalizerEmptyOwnerNamespace(t *testing.T) {
	cache := k8s.GetResourceCache()
	if cache == nil || cache.Pods() == nil {
		t.Fatal("test cache unavailable")
	}
	resolver := &insightsResolver{cache: cache, canAccess: func(string, string, string, string) bool {
		t.Fatal("empty namespace catalog owner reached inventory access")
		return true
	}}
	root := &unstructured.Unstructured{}
	root.SetAPIVersion("operator.victoriametrics.com/v1")
	if got := resolver.FinalizerOwnerStatus("apps.victoriametrics.com/finalizer", root); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestGitOpsFinalizerHealthDuringControllerRollout(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}}}
	pod.SetName("rollout-source-controller")
	pod.SetNamespace("flux-system")
	pod.SetLabels(map[string]string{"app": "source-controller"})
	pod.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	resolver := &insightsResolver{cache: k8s.GetResourceCache()}
	root := &unstructured.Unstructured{}
	root.SetAPIVersion("source.toolkit.fluxcd.io/v1")
	if got := resolver.FinalizerOwnerStatus("finalizers.source.toolkit.fluxcd.io", root); got != "source-controller is healthy (1 pod ready)" {
		t.Fatalf("rollout changed GitOps controller health text: %q", got)
	}
}

func TestGitOpsFinalizerOwnerMayRunOffCluster(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	resolver := &insightsResolver{cache: k8s.GetResourceCache()}
	root := &unstructured.Unstructured{}
	root.SetAPIVersion("argoproj.io/v1alpha1")
	if got := resolver.FinalizerOwnerStatus("resources-finalizer.argocd.argoproj.io", root); !strings.Contains(got, "argocd-application-controller has no pods in namespace argocd (it may run outside the cluster under Amazon EKS Capabilities") {
		t.Fatalf("managed Argo CD read as missing: %q", got)
	}
}

func TestGitOpsTreeDeniesUnreadableKindInsideAllowedNamespace(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("source-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team"}})
	s.permCache.Get("source-user", nil).SetCanI("get", "", "secrets", "team", false)
	req := &gitopsRequest{AllowedNamespaces: []string{"team"}}
	tree := &gitopstree.ResourceTree{
		Root: gitopstree.Node{ID: "root", Role: gitopstree.RoleRoot},
		Nodes: []gitopstree.Node{
			{ID: "root", Role: gitopstree.RoleRoot},
			{ID: "source", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "Secret", Namespace: "team", Name: "unreadable"}, Data: map[string]any{"labels": map[string]string{"private": "metadata"}}},
		},
		Edges: []gitopstree.Edge{{Source: "root", Target: "source", Type: gitopstree.EdgeSource}},
	}
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "source-user"}))
	filtered := s.filterGitOpsTreeForUser(r, req, tree)
	if len(filtered.Nodes) != 1 || len(filtered.Edges) != 0 || filtered.Summary.Declared != 0 {
		t.Fatalf("unreadable kind metadata leaked: %+v", filtered)
	}
}

func TestGitOpsUnknownNamespacedDeclarationIsNotReadDenied(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("declaration-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team"}})
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "declaration-user"}))
	req := &gitopsRequest{AllowedNamespaces: []string{"team"}}
	if !s.canAccessGitOpsRef(r, req, "not-installed.example", "RemoteWidget", "team", "declared", false) {
		t.Fatal("unknown discovery erased readable inventory declaration")
	}
	if s.canAccessGitOpsRef(r, req, "not-installed.example", "RemoteWidget", "other", "declared", false) {
		t.Fatal("unknown kind bypassed namespace scope")
	}
	if s.canAccessGitOpsRef(r, req, "", "Secret", "team", "private", false) {
		t.Fatal("known kind denial bypassed by unknown handling")
	}
}

func TestSyntheticPodGroupReadsPodsInsteadOfPodGroupAPIs(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	permissions := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	permissions.SetCanI("get", "", "pods", "team", true)
	s.seedUserPerms("group-user", nil, permissions)
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "group-user"}))
	req := &gitopsRequest{AllowedNamespaces: []string{"team"}}
	if !s.canAccessGitOpsRef(r, req, "", "PodGroup", "team", "display", false) {
		t.Fatal("synthetic group did not use cached pod access")
	}
	permissions.SetCanI("get", "", "pods", "team", false)
	if s.canAccessGitOpsRef(r, req, "", "PodGroup", "team", "display", false) {
		t.Fatal("synthetic group ignored pod denial")
	}
}

func TestRemoteDeclaredTreeNodePreservesRootInventory(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("fleet-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"argocd"}})
	root := gitopstree.Node{ID: "root", Role: gitopstree.RoleRoot}
	remote := gitopstree.Node{ID: "remote", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Kind: "Secret", Namespace: "remote", Name: "declared"}, Sync: "Synced"}
	tree := &gitopstree.ResourceTree{Root: root, Nodes: []gitopstree.Node{root, remote}, Edges: []gitopstree.Edge{{Source: "root", Target: "remote", Type: gitopstree.EdgeOwns}}}
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "fleet-user"}))
	filtered := s.filterGitOpsTreeForUser(r, &gitopsRequest{AllowedNamespaces: []string{"argocd"}}, tree)
	if len(filtered.Nodes) != 2 || len(filtered.Edges) != 1 {
		t.Fatalf("local permissions erased remote inventory: %+v", filtered)
	}
}

func TestRemoteInsightPreservesOnlyRemoteInventoryDeclarations(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("fleet-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"argocd"}})
	remote := gitopstree.Node{ID: "remote", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Kind: "Secret", Namespace: "destination", Name: "declared"}}
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{remote}}
	ref := gitopsinsights.Ref{Kind: "Secret", Namespace: "destination", Name: "declared"}
	local := gitopsinsights.Ref{Kind: "Secret", Namespace: "other-local", Name: "private"}
	input := gitopsinsights.Insight{Changes: []gitopsinsights.Change{{Ref: ref}, {Ref: local}}}
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/insights", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "fleet-user"}))
	out := s.filterGitOpsInsightForUser(r, &gitopsRequest{AllowedNamespaces: []string{"argocd"}}, input, tree)
	if len(out.Changes) != 1 || out.Changes[0].Ref != ref {
		t.Fatalf("remote inventory dropped or unrelated local ref exposed: %+v", out.Changes)
	}
}

func TestFluxSourceInsightDropsDeniedStatusText(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	permissions := &auth.UserPermissions{AllowedNamespaces: []string{"team", "shared"}}
	s.seedUserPerms("source-user", nil, permissions)
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/insights", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "source-user"}))
	source := gitopsinsights.Ref{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "shared", Name: "private"}
	issue := gitopsinsights.Issue{Severity: gitopsinsights.SeverityWarning, Scope: gitopsinsights.ScopeTree, Reason: "SourceNotReady", Message: "GitRepository shared/private can't fetch updates: private status text. No artifact has been fetched yet.", Refs: []gitopsinsights.Ref{source}}
	input := gitopsinsights.Insight{Issues: []gitopsinsights.Issue{issue}}
	out := s.filterGitOpsInsightForUser(r, &gitopsRequest{AllowedNamespaces: []string{"team"}}, input, nil)
	if len(out.Issues) != 0 {
		t.Fatalf("denied source status leaked: %+v", out.Issues)
	}
	if len(input.Issues) != 1 || len(input.Issues[0].Refs) != 1 {
		t.Fatal("filter mutated shared insight")
	}
	out = s.filterGitOpsInsightForUser(r, &gitopsRequest{AllowedNamespaces: []string{"team", "shared"}}, input, nil)
	if len(out.Issues) != 1 || out.Issues[0].Message != issue.Message || len(out.Issues[0].Refs) != 1 {
		t.Fatalf("readable source issue lost: %+v", out)
	}
}

func TestFluxTreeResummarizesDependenciesAfterFiltering(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	permissions := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	permissions.SetCanI("get", "apps", "deployments", "team", true)
	s.seedUserPerms("tree-user", nil, permissions)
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "tree-user"}))
	root := gitopstree.Node{ID: "root", Role: gitopstree.RoleRoot}
	nodes := []gitopstree.Node{root, {ID: "source", Role: gitopstree.RoleDeclared, Dependency: true, Ref: gitopstree.ResourceRef{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "shared", Name: "repo"}, Health: "Degraded"}, {ID: "workload", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "team", Name: "app"}, Health: "Degraded", Sync: "OutOfSync"}}
	input := &gitopstree.ResourceTree{Root: root, Nodes: nodes, Summary: gitopstree.Summarize(nodes)}
	out := s.filterGitOpsTreeForUser(r, &gitopsRequest{AllowedNamespaces: []string{"team"}}, input)
	if len(out.Nodes) != 2 || out.Summary.Dependencies != 0 || out.Summary.Declared != 1 || out.Summary.Degraded != 1 || out.Summary.OutOfSync != 1 || input.Summary.Dependencies != 1 {
		t.Fatalf("filtered summary: %+v", out)
	}
}

func TestFluxBlockerConditionSurvivesDeniedSource(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("blocker-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team"}})
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/insights", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "blocker-user"}))
	source := gitopsinsights.Ref{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "shared", Name: "private"}
	issue := gitopsinsights.Issue{Severity: gitopsinsights.SeverityCritical, Scope: gitopsinsights.ScopeCondition, Reason: "ArtifactFailed", Message: "Source artifact not found, retrying in 30s", Cause: "GitRepository private: private status text", Refs: []gitopsinsights.Ref{source}}
	out := s.filterGitOpsInsightForUser(r, &gitopsRequest{AllowedNamespaces: []string{"team"}}, gitopsinsights.Insight{Issues: []gitopsinsights.Issue{issue}}, nil)
	if len(out.Issues) != 1 || out.Issues[0].Message != issue.Message || out.Issues[0].Cause != "" || len(out.Issues[0].Refs) != 0 {
		t.Fatalf("root condition lost or source status leaked: %+v", out.Issues)
	}
}

// A request the client abandoned is not a server failure.
func TestWriteGitOpsBuildErrorIgnoresAbandonedRequest(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Server{}).writeGitOpsBuildError(rec, &gitopsRequest{}, fmt.Errorf("build: %w", context.Canceled))
	if rec.Code == http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Fatalf("abandoned request answered %d %q", rec.Code, rec.Body.String())
	}
}

// A root that is not an Argo CD or Flux object is a bad request, not a
// server failure, and the message names it.
func TestWriteGitOpsBuildErrorRefusesNonGitOpsRoot(t *testing.T) {
	s := &Server{}
	req := &gitopsRequest{Kind: "applications", Namespace: "shop", Name: "wordpress", Group: "app.k8s.io"}
	err := fmt.Errorf("Application.app.k8s.io shop/wordpress is %w, so it has no GitOps view", gitopstree.ErrNotGitOpsResource)
	rec := httptest.NewRecorder()
	s.writeGitOpsBuildError(rec, req, err)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if !strings.Contains(rec.Body.String(), "Application.app.k8s.io shop/wordpress is not a supported Argo CD or Flux resource") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestFluxChainHidesUnreadableSource(t *testing.T) {
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.Resources = []*metav1.APIResourceList{{GroupVersion: "source.toolkit.fluxcd.io/v1", APIResources: []metav1.APIResource{
		{Name: "gitrepositories", Kind: "GitRepository", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "watch"}},
	}}}
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	s.seedUserPerms("chain-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team"}})
	s.permCache.Get("chain-user", nil).SetCanI("get", "source.toolkit.fluxcd.io", "gitrepositories", "team", false)
	req := &gitopsRequest{AllowedNamespaces: []string{"team"}}
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"namespace": "team", "name": "app"},
		"spec":     map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo"}},
		"status":   map[string]any{"lastAppliedRevision": "main@sha1:aaa"},
	}}
	tree := &gitopstree.ResourceTree{
		Root: gitopstree.Node{ID: "root", Role: gitopstree.RoleRoot},
		Nodes: []gitopstree.Node{
			{ID: "root", Role: gitopstree.RoleRoot},
			{ID: "repo", Role: gitopstree.RoleDeclared, Dependency: true, Ref: gitopstree.ResourceRef{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "team", Name: "repo"}, Data: map[string]any{"artifactRevision": "main@sha1:bbb"}},
		},
		Edges: []gitopstree.Edge{{Source: "repo", Target: "root", Type: gitopstree.EdgeSource}},
	}
	r := httptest.NewRequest(http.MethodGet, "/api/gitops/tree", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "chain-user"}))
	summary := gitopsinsights.Build(root, s.filterGitOpsTreeForUser(r, req, tree), nil).Summary
	if summary.SourceRevision != "" || summary.Pending != nil || summary.AppliedRevision != "main@sha1:aaa" {
		t.Fatalf("hidden source fed the chain: %+v", summary)
	}
}

func TestWriteGitOpsPermissionDenied(t *testing.T) {
	original := apierrors.NewForbidden(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "gitrepositories"}, "repo", fmt.Errorf("User opaque-user cannot get resource"))
	denied := &gitops.PermissionDenied{Verb: "get", Group: "source.toolkit.fluxcd.io", Resource: "gitrepositories", Namespace: "sources", Err: original}
	w := httptest.NewRecorder()
	(&Server{}).writeGitOpsError(w, fmt.Errorf("wrapped: %w", denied), "flux", "sync-with-source", "apps", "demo")
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 403 || w.Header().Get("Content-Type") != "application/json" || body["error_code"] != "rbac_denied" || body["verb"] != "get" || body["summary"] != denied.Summary() || body["error"] != "wrapped: "+original.Error() || body["namespace"] != "sources" || body["resource"] != "gitrepositories" || body["group"] != "source.toolkit.fluxcd.io" {
		t.Fatalf("response=%d %v %v", w.Code, w.Header(), body)
	}
}

func TestWriteGitOpsAdmissionDenied(t *testing.T) {
	gr := schema.GroupResource{Group: "argoproj.io", Resource: "applications"}
	policyDenial := func(reason metav1.StatusReason, code int32) error {
		err := apierrors.NewForbidden(gr, "demo", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: Application demo is change-frozen`))
		err.ErrStatus.Reason, err.ErrStatus.Code = reason, code
		return err
	}
	for _, tc := range []struct {
		name    string
		err     error
		summary string
	}{
		{"webhook", apierrors.NewForbidden(gr, "demo", errors.New(`admission webhook "validation.gatekeeper.sh" denied the request: missing owner`)), "Request for Application argocd/demo rejected by admission webhook validation.gatekeeper.sh: missing owner"},
		{"policy default reason", policyDenial(metav1.StatusReasonInvalid, http.StatusUnprocessableEntity), "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: Application demo is change-frozen"},
		{"policy forbidden reason", policyDenial(metav1.StatusReasonForbidden, http.StatusForbidden), "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: Application demo is change-frozen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := gitops.ClassifyPermissionError(tc.err, "patch", schema.GroupVersionResource{Group: "argoproj.io", Resource: "applications"}, "argocd", "demo")
			w := httptest.NewRecorder()
			(&Server{}).writeGitOpsError(w, fmt.Errorf("failed to refresh Application argocd/demo: %w", err), "argo", "refresh", "argocd", "demo")
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 403 || body["error_code"] != "admission_denied" || body["summary"] != tc.summary || body["verb"] != nil {
				t.Fatalf("%d %v", w.Code, body)
			}
		})
	}
}

func TestWriteGitOpsPartialSourceErrorPreservesStatusAndNote(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Resource: "helmcharts"}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"rbac", apierrors.NewForbidden(gvr.GroupResource(), "shared", errors.New(`User "alice" cannot patch resource "helmcharts"`)), http.StatusForbidden, "rbac_denied"},
		{"admission", apierrors.NewForbidden(gvr.GroupResource(), "shared", errors.New(`admission webhook "freeze" denied the request: frozen`)), http.StatusForbidden, "admission_denied"},
		{"not found", apierrors.NewNotFound(gvr.GroupResource(), "shared"), http.StatusNotFound, ""},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout, ""},
		{"unclassified invalid", apierrors.NewInvalid(schema.GroupKind{Group: gvr.Group, Kind: "HelmChart"}, "shared", nil), http.StatusInternalServerError, ""},
		{"throttled", apierrors.NewTooManyRequests("rate limited", 1), http.StatusInternalServerError, ""},
		{"server timeout", apierrors.NewServerTimeout(gvr.GroupResource(), "patch", 1), http.StatusInternalServerError, ""},
		{"service unavailable", apierrors.NewServiceUnavailable("apiserver restarting"), http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &gitops.PartialSyncError{Requested: []gitops.SourceRef{{Kind: "HelmRepository", Namespace: "charts", Name: "repo"}}, Err: gitops.ClassifyPermissionError(tc.err, "patch", gvr, "charts", "shared")}
			w := httptest.NewRecorder()
			(&Server{}).writeGitOpsError(w, err, "flux", "sync-with-source", "apps", "demo")
			var body map[string]string
			if decodeErr := json.Unmarshal(w.Body.Bytes(), &body); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if w.Code != tc.status || body["error_code"] != tc.code || body["note"] != "Reconcile already requested for HelmRepository charts/repo." || !strings.Contains(body["error"], body["note"]) {
				t.Fatalf("status=%d body=%v", w.Code, body)
			}
			if tc.code == "admission_denied" && body["summary"] != "Request for HelmChart charts/shared rejected by admission webhook freeze: frozen" {
				t.Fatalf("summary lost the denied source: %v", body)
			}
		})
	}
}

func TestFilterRootEventViewsPreFilterUIDAndStrictGroup(t *testing.T) {
	base := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	mkEv := func(name, evType, reason, apiVer string, uid types.UID, offset time.Duration) k8score.EventView {
		return k8score.NewEventView(&corev1.Event{
			ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: "argocd"},
			Type:          evType,
			Reason:        reason,
			Message:       reason + " msg",
			LastTimestamp: metav1.NewTime(base.Add(offset)),
			InvolvedObject: corev1.ObjectReference{
				APIVersion: apiVer,
				Kind:       "Application",
				Namespace:  "argocd",
				Name:       "billing",
				UID:        uid,
			},
		})
	}
	views := []k8score.EventView{
		// Routine Normal events that must be skipped before capping.
		mkEv("n1", "Normal", "StatusRefreshed", "argoproj.io/v1alpha1", "uid-current", 6*time.Minute),
		mkEv("n2", "Normal", "OperationStarted", "argoproj.io/v1alpha1", "uid-current", 5*time.Minute),
		mkEv("n3", "Normal", "OperationCompleted", "argoproj.io/v1alpha1", "uid-current", 4*time.Minute),
		mkEv("n4", "Normal", "ResourceCreated", "argoproj.io/v1alpha1", "uid-current", 3*time.Minute),
		// Five newer non-routine Normal ResourceUpdated events: Warnings must still be reserved slots ahead of them.
		mkEv("ru1", "Normal", "ResourceUpdated", "argoproj.io/v1alpha1", "uid-current", 15*time.Minute),
		mkEv("ru2", "Normal", "ResourceUpdated", "argoproj.io/v1alpha1", "uid-current", 14*time.Minute),
		mkEv("ru3", "Normal", "ResourceUpdated", "argoproj.io/v1alpha1", "uid-current", 13*time.Minute),
		mkEv("ru4", "Normal", "ResourceUpdated", "argoproj.io/v1alpha1", "uid-current", 12*time.Minute),
		mkEv("ru5", "Normal", "ResourceUpdated", "argoproj.io/v1alpha1", "uid-current", 11*time.Minute),
		// Older Warning on the current UID must survive even with 5 newer Normal events.
		mkEv("w-current", "Warning", "SyncError", "argoproj.io/v1alpha1", "uid-current", 0),
		// Same-name recreated Application predecessor (different UID) must be excluded.
		mkEv("w-old-uid", "Warning", "OldAppWarning", "argoproj.io/v1alpha1", "uid-deleted", 7*time.Minute),
		// UID-less stale event must be excluded.
		mkEv("w-no-uid", "Warning", "NoUIDWarning", "argoproj.io/v1alpha1", "", 8*time.Minute),
		// Different API group Application (app.k8s.io) must be excluded.
		mkEv("w-other-group", "Warning", "OtherGroupWarning", "app.k8s.io/v1beta1", "uid-current", 9*time.Minute),
		// Missing apiVersion must be excluded for a grouped resource.
		mkEv("w-no-group", "Warning", "NoGroupWarning", "", "uid-current", 10*time.Minute),
		// Recurring events.k8s.io/v1 Series event: first EventTime is old (-1h),
		// but Series.LastObservedTime is newest (+20m) with Series.Count=7.
		k8score.NewEventView(&corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: "w-series", Namespace: "argocd"},
			Type:       "Warning",
			Reason:     "SeriesWarning",
			Message:    "recurring warning",
			EventTime:  metav1.NewMicroTime(base.Add(-1 * time.Hour)),
			Series: &corev1.EventSeries{
				Count:            7,
				LastObservedTime: metav1.NewMicroTime(base.Add(20 * time.Minute)),
			},
			InvolvedObject: corev1.ObjectReference{
				APIVersion: "argoproj.io/v1alpha1",
				Kind:       "Application",
				Namespace:  "argocd",
				Name:       "billing",
				UID:        "uid-current",
			},
		}),
	}
	idx := indexEventViewsByInvolvedObject(views)
	skip := func(reason string) bool {
		switch reason {
		case "StatusRefreshed", "OperationStarted", "OperationCompleted", "ResourceCreated":
			return true
		}
		return false
	}
	got := filterRootEventViews(idx, "argoproj.io", "Application", "argocd", "billing", "uid-current", skip)
	if len(got) != recentEventsCap {
		t.Fatalf("len(filterRootEventViews) = %d, want %d: %+v", len(got), recentEventsCap, got)
	}
	if got[0].Reason != "SeriesWarning" || got[0].Count != 7 {
		t.Fatalf("expected newest SeriesWarning (count 7) first, got %+v", got[0])
	}
	// Both Warnings must survive ahead of older Normal ResourceUpdated events.
	if got[4].Reason != "SyncError" || got[4].Type != "Warning" {
		t.Fatalf("expected older Warning SyncError preserved over 5 newer Normal events, got %+v", got)
	}
	// Empty UID must return nil (never match across recreated objects).
	if emptyUID := filterRootEventViews(idx, "argoproj.io", "Application", "argocd", "billing", "", skip); len(emptyUID) != 0 {
		t.Fatalf("empty root UID must return nil, got %+v", emptyUID)
	}
}

func TestFilterGitOpsInsightWaveBlockedZeroRBACLeak(t *testing.T) {
	// Real permission cache with explicit SAR grants (not nil permCache).
	newServer := func(setup func(p *auth.UserPermissions)) (*Server, *http.Request, *gitopsRequest) {
		s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"argocd", "public"}}
		perms.SetCanI("get", "apps", "deployments", "public", true)
		perms.SetCanI("get", "apps", "deployments", "secret-ns", false)
		perms.SetCanI("get", "batch", "jobs", "public", true)
		perms.SetCanI("list", "rbac.authorization.k8s.io", "clusterroles", "", false)
		if setup != nil {
			setup(perms)
		}
		s.seedUserPerms("alice", nil, perms)
		userReq := httptest.NewRequest(http.MethodGet, "/api/gitops/insights/applications/argocd/shop", nil)
		userReq = userReq.WithContext(auth.ContextWithUser(userReq.Context(), &auth.User{Username: "alice"}))
		req := &gitopsRequest{Kind: "applications", Namespace: "argocd", Name: "shop", AllowedNamespaces: []string{"argocd", "public"}}
		return s, userReq, req
	}

	src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
	mkApp := func(blockerNS string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "shop"},
			"spec":       map[string]any{"source": src, "destination": map[string]any{"server": "https://kubernetes.default.svc"}},
			"status": map[string]any{
				"sync": map[string]any{"status": "OutOfSync", "revision": "rev-a", "comparedTo": map[string]any{"source": src}},
				"resources": []any{
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": blockerNS, "name": "secret-blocker", "status": "OutOfSync", "syncWave": int64(0)},
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
					map[string]any{"group": "apps", "kind": "Deployment", "namespace": "secret-ns", "name": "hidden-waiter", "status": "OutOfSync", "syncWave": int64(2)},
				},
				"operationState": map[string]any{
					"phase": "Failed", "message": "failed",
					"operation": map[string]any{"sync": map[string]any{}},
					"syncResult": map[string]any{
						"revision": "rev-a", "source": src,
						"resources": []any{
							map[string]any{"group": "apps", "kind": "Deployment", "namespace": blockerNS, "name": "secret-blocker", "status": "SyncFailed", "syncPhase": "Sync"},
						},
					},
				},
			},
		}}
	}
	mkTree := func(blockerNS string) *gitopstree.ResourceTree {
		return &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
			{ID: "blocker", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: blockerNS, Name: "secret-blocker"}, Data: map[string]any{"syncWave": "0"}},
			{ID: "api", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "public", Name: "api"}, Data: map[string]any{"syncWave": "1"}},
			{ID: "hidden", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "secret-ns", Name: "hidden-waiter"}, Data: map[string]any{"syncWave": "2"}},
		}}
	}

	// Case 1: blocker is in denied "secret-ns" → blocker name must not appear anywhere in serialized response.
	s, userReq, req := newServer(nil)
	tree1 := mkTree("secret-ns")
	raw1 := gitopsinsights.Build(mkApp("secret-ns"), tree1, nil)
	filtered1 := s.filterGitOpsInsightForUser(userReq, req, raw1, tree1)
	b1, _ := json.Marshal(filtered1)
	if strings.Contains(string(b1), "secret-blocker") {
		t.Fatalf("denied blocker name leaked into serialized insight: %s", b1)
	}
	if strings.Contains(string(b1), "SyncWaveBlocked") || strings.Contains(string(b1), "blockedBy") {
		t.Fatalf("SyncWaveBlocked and blockedBy must be dropped when blocker is denied: %s", b1)
	}

	// Case 2: blocker is in allowed "public", one waiter in "public" (wave 1) and one in denied "secret-ns" (wave 2).
	tree2 := mkTree("public")
	raw2 := gitopsinsights.Build(mkApp("public"), tree2, nil)
	filtered2 := s.filterGitOpsInsightForUser(userReq, req, raw2, tree2)
	b2, _ := json.Marshal(filtered2)
	if strings.Contains(string(b2), "hidden-waiter") || strings.Contains(string(b2), "Waves 1–2") || strings.Contains(string(b2), "2 resources") {
		t.Fatalf("denied waiter leaked count or wave into serialized insight: %s", b2)
	}
	if !strings.Contains(string(b2), "Wave 1 (1 resource)") {
		t.Fatalf("expected SyncWaveBlocked to report only visible Wave 1 (1 resource): %s", b2)
	}

	// Case 3: unresolvable/removed CRD PreSync hook blocker in allowed namespace
	// must NOT bypass positive authorization via unknown discovery.
	app3 := mkApp("public")
	_ = unstructured.SetNestedSlice(app3.Object, []any{
		map[string]any{
			"group": "removed.example.io", "kind": "SecretHook", "namespace": "public", "name": "hidden-hook",
			"status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync",
		},
	}, "status", "operationState", "syncResult", "resources")
	raw3 := gitopsinsights.Build(app3, tree2, nil)
	filtered3 := s.filterGitOpsInsightForUser(userReq, req, raw3, tree2)
	b3, _ := json.Marshal(filtered3)
	if strings.Contains(string(b3), "hidden-hook") || strings.Contains(string(b3), "SyncWaveBlocked") {
		t.Fatalf("unresolvable CRD wave blocker must be withheld: %s", b3)
	}

	// Case 4: visible blocker with only an unresolvable CRD waiter must NOT
	// inflate SyncWaveBlocked counts/waves or emit blockedBy without positive RBAC.
	app4 := mkApp("public")
	_ = unstructured.SetNestedSlice(app4.Object, []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "secret-blocker", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "removed.example.io", "kind": "Widget", "namespace": "public", "name": "hidden-crd-waiter", "status": "OutOfSync", "syncWave": int64(1)},
	}, "status", "resources")
	tree4 := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		{ID: "blocker", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "public", Name: "secret-blocker"}, Data: map[string]any{"syncWave": "0"}},
		{ID: "waiter", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "removed.example.io", Kind: "Widget", Namespace: "public", Name: "hidden-crd-waiter"}, Data: map[string]any{"syncWave": "1"}},
	}}
	raw4 := gitopsinsights.Build(app4, tree4, nil)
	filtered4 := s.filterGitOpsInsightForUser(userReq, req, raw4, tree4)
	b4, _ := json.Marshal(filtered4)
	if strings.Contains(string(b4), "SyncWaveBlocked") || strings.Contains(string(b4), "blockedBy") {
		t.Fatalf("unresolvable CRD waiter must not produce SyncWaveBlocked or blockedBy: %s", b4)
	}

	// Case 5 (S3-01): remote-destination Application with an operation-only PreSync
	// Job blocker in "public". Even though alice has local `get batch/jobs` in "public",
	// remote operation-only hooks absent from remoteDeclarations must NOT fall through
	// to local-cluster RBAC.
	remoteApp := mkApp("public")
	_ = unstructured.SetNestedMap(remoteApp.Object, map[string]any{"server": "https://prod-remote.example.com", "namespace": "public"}, "spec", "destination")
	_ = unstructured.SetNestedSlice(remoteApp.Object, []any{
		map[string]any{"group": "batch", "kind": "Job", "namespace": "public", "name": "remote-secret-hook", "status": "SyncFailed", "hookPhase": "Failed", "syncPhase": "PreSync"},
	}, "status", "operationState", "syncResult", "resources")
	remoteTree := &gitopstree.ResourceTree{
		RemoteDestination: true,
		Nodes: []gitopstree.Node{
			{ID: "api", Role: gitopstree.RoleDeclared, Remote: true, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "public", Name: "api"}, Data: map[string]any{"syncWave": "1"}},
		},
	}
	raw5 := gitopsinsights.Build(remoteApp, remoteTree, nil)
	filtered5 := s.filterGitOpsInsightForUser(userReq, req, raw5, remoteTree)
	b5, _ := json.Marshal(filtered5)
	if strings.Contains(string(b5), "remote-secret-hook") || strings.Contains(string(b5), "SyncWaveBlocked") || strings.Contains(string(b5), "blockedBy") {
		t.Fatalf("remote operation-only blocker must not authorize via local RBAC: %s", b5)
	}

	// Case 6 (S3-02): cluster-scoped ClusterRole PreSync task carrying destination
	// namespace "public" must require cluster-scoped `list clusterroles` SAR, NOT
	// namespaced `get` in "public".
	s6, userReq6, req6 := newServer(func(p *auth.UserPermissions) {
		p.SetCanI("get", "rbac.authorization.k8s.io", "clusterroles", "public", true)
		p.SetCanI("list", "rbac.authorization.k8s.io", "clusterroles", "", false)
	})
	app6 := mkApp("public")
	_ = unstructured.SetNestedSlice(app6.Object, []any{
		map[string]any{"group": "rbac.authorization.k8s.io", "kind": "ClusterRole", "namespace": "public", "name": "cluster-admin-hook", "status": "SyncFailed", "syncPhase": "PreSync"},
	}, "status", "operationState", "syncResult", "resources")
	raw6 := gitopsinsights.Build(app6, tree2, nil)
	filtered6 := s6.filterGitOpsInsightForUser(userReq6, req6, raw6, tree2)
	b6, _ := json.Marshal(filtered6)
	if strings.Contains(string(b6), "cluster-admin-hook") || strings.Contains(string(b6), "SyncWaveBlocked") {
		t.Fatalf("cluster-scoped blocker carrying destination namespace must require cluster-scoped SAR: %s", b6)
	}

	// Case 7: 4 blockers where only the 4th (beyond maxPlanBlockedBy=3) is in
	// denied "secret-ns" → entire SyncWaveBlocked AND all Plan.BlockedBy cleared.
	app7 := mkApp("public")
	_ = unstructured.SetNestedSlice(app7.Object, []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b1", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b2", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b3", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "secret-ns", "name": "b4-hidden", "status": "OutOfSync", "syncWave": int64(0)},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "api", "status": "OutOfSync", "syncWave": int64(1)},
	}, "status", "resources")
	_ = unstructured.SetNestedSlice(app7.Object, []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b1", "status": "SyncFailed", "syncPhase": "Sync"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b2", "status": "SyncFailed", "syncPhase": "Sync"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "public", "name": "b3", "status": "SyncFailed", "syncPhase": "Sync"},
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "secret-ns", "name": "b4-hidden", "status": "SyncFailed", "syncPhase": "Sync"},
	}, "status", "operationState", "syncResult", "resources")
	raw7 := gitopsinsights.Build(app7, nil, nil)
	filtered7 := s.filterGitOpsInsightForUser(userReq, req, raw7, nil)
	b7, _ := json.Marshal(filtered7)
	if strings.Contains(string(b7), "b4-hidden") || strings.Contains(string(b7), "SyncWaveBlocked") || strings.Contains(string(b7), "blockedBy") {
		t.Fatalf("denying 4th blocker must drop SyncWaveBlocked and clear all Plan.BlockedBy: %s", b7)
	}
}

func TestInsightsResolverRootEventsRespectsListEventsRBAC(t *testing.T) {
	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "warn-1", Namespace: "argocd"},
		Type:       "Warning",
		Reason:     "SyncError",
		Message:    "secret repo url error",
		InvolvedObject: corev1.ObjectReference{
			APIVersion: "argoproj.io/v1alpha1",
			Kind:       "Application",
			Namespace:  "argocd",
			Name:       "billing",
			UID:        "uid-1",
		},
	}
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "billing", "uid": "uid-1"},
	}}
	resolver := &insightsResolver{
		allowedNamespaces: []string{"argocd"},
		canAccess:         func(_, _, _, _ string) bool { return true },
		canListEvents:     func(string) bool { return false },
		eventIndex:        indexEventViewsByInvolvedObject([]k8score.EventView{k8score.NewEventView(ev)}),
	}
	resolver.eventsOnce.Do(func() {})
	// With cache nil we exercise the cache-nil guard.
	if got, denied := resolver.RootEvents(root, nil); len(got) != 0 || denied {
		t.Fatalf("expected nil,false when cache is nil, got %+v denied=%v", got, denied)
	}
	// Test GetAppProject against a real populated dynamic AppProject cache:
	// explicit canReadAppProject denial must withhold the project and set appProjectDenied.
	appProjGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "appprojects"}
	proj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
		"spec":       map[string]any{"description": "secret-project-windows"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{appProjGVR: "AppProjectList"}, proj)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "AppProject", Name: "appprojects", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	liveCache := k8s.GetResourceCache()
	deniedEventsResolver := &insightsResolver{
		ctx:               context.Background(),
		cache:             liveCache,
		allowedNamespaces: []string{"argocd"},
		canAccess:         func(_, _, _, _ string) bool { return true },
		canListEvents:     func(string) bool { return false },
		eventIndex:        indexEventViewsByInvolvedObject([]k8score.EventView{k8score.NewEventView(ev)}),
	}
	deniedEventsResolver.eventsOnce.Do(func() {})
	if got, denied := deniedEventsResolver.RootEvents(root, nil); len(got) != 0 || !denied {
		t.Fatalf("expected nil and denied=true on denied list events, got %+v (denied=%v)", got, denied)
	}
	if got := deniedEventsResolver.RecentEvents("argoproj.io", "Application", "argocd", "billing"); len(got) != 0 || !deniedEventsResolver.recentEventsDenied {
		t.Fatalf("expected RecentEvents to withhold events and record recentEventsDenied, got %+v (denied=%v)", got, deniedEventsResolver.recentEventsDenied)
	}

	deniedResolver := &insightsResolver{
		ctx:               context.Background(),
		cache:             liveCache,
		allowedNamespaces: []string{"argocd"},
		canAccess:         func(_, _, _, _ string) bool { return true },
		canReadAppProject: func(string) bool { return false },
	}
	if got := deniedResolver.GetAppProject("argocd", "prod"); got != nil || !deniedResolver.appProjectDenied {
		t.Fatalf("expected nil and appProjectDenied=true when canReadAppProject denies access, got %+v (denied=%v)", got, deniedResolver.appProjectDenied)
	}

	allowedResolver := &insightsResolver{
		ctx:               context.Background(),
		cache:             liveCache,
		allowedNamespaces: []string{"argocd"},
		canAccess:         func(_, _, _, _ string) bool { return true },
		canReadAppProject: func(string) bool { return true },
	}
	if got := allowedResolver.GetAppProject("argocd", "prod"); got == nil || got.GetName() != "prod" {
		t.Fatalf("expected AppProject prod when canReadAppProject allows, got %+v", got)
	}
}
