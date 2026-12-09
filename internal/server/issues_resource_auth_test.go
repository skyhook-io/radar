package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/sveltos"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func resourceIssuesRequest(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rt := chi.NewRouter()
	rt.Get("/api/issues/resource/{kind}/{namespace}/{name}", s.handleResourceIssues)
	rt.Get("/api/issues", s.handleIssues)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, requestWithUser(http.MethodGet, path, &auth.User{Username: "pg-user"}))
	return w
}

func TestIssuesAPICompletedPodsRemainQuiet(t *testing.T) {
	completed := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "completed", Namespace: "batch"},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded, Conditions: []corev1.PodCondition{{
			Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "PodCompleted",
		}}},
	}
	failed := completed.DeepCopy()
	failed.Name = "failed"
	failed.Status.Phase = corev1.PodFailed
	failed.Status.Conditions[0].Reason = "PodFailed"
	useTestResourceCache(t, fake.NewClientset(completed, failed))
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, completed, failed)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Version: "v1", Kind: "Pod", Name: "pods", Namespaced: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	if _, err := k8s.GetDynamicResourceCache().ListBlocking(gvr, "batch", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"none", "proxy"} {
		t.Run(mode, func(t *testing.T) {
			s := newAuthServer(auth.Config{Mode: mode})
			var user *auth.User
			if mode == "proxy" {
				user = &auth.User{Username: "batch-user"}
				s.seedUserPerms(user.Username, nil, &auth.UserPermissions{AllowedNamespaces: []string{"batch"}})
			}
			for range 2 {
				w := httptest.NewRecorder()
				s.handleIssues(w, requestWithUser(http.MethodGet, "/api/issues?namespaces=batch&kind=Pod", user))
				if w.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				var response issuesapi.Response
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				failedReported := false
				for _, issue := range response.Issues {
					if issue.Name != failed.Name {
						t.Errorf("completed Pod must not appear in Issues: %s", w.Body.String())
					}
					failedReported = failedReported || (issue.Name == failed.Name && issue.Severity == issues.SeverityCritical)
				}
				if !failedReported {
					t.Fatalf("failed Pod must remain critical: %s", w.Body.String())
				}
			}
		})
	}
}

func TestIssuesAPISchedulingBlockerUsesAuthorizedNodeList(t *testing.T) {
	objects := testNamespaces("visible", "partial", "hidden")
	now := metav1.Now()
	for _, namespace := range []string{"visible", "partial", "hidden"} {
		replicas := int32(1)
		if namespace == "partial" {
			replicas = 2
		}
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "blocked", Namespace: namespace, UID: types.UID(namespace + "-deployment"), Generation: 1, Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"}},
			Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: replicas, UpdatedReplicas: replicas, UnavailableReplicas: replicas},
		}
		replicaSet := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: "blocked-rs", Namespace: namespace, UID: types.UID(namespace + "-rs"),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(deployment, appsv1.SchemeGroupVersion.WithKind("Deployment"))},
				Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"}},
			Spec: appsv1.ReplicaSetSpec{Replicas: &replicas},
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "pending", Namespace: namespace, UID: types.UID(namespace + "-pod"), CreationTimestamp: now,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(replicaSet, appsv1.SchemeGroupVersion.WithKind("ReplicaSet"))}},
			Spec: corev1.PodSpec{NodeSelector: map[string]string{"tier": "special"}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
				Message: "0/1 nodes are available: 1 node(s) didn't match Pod's node affinity/selector.", LastTransitionTime: now,
			}}},
		}
		objects = append(objects, deployment, replicaSet, pod)
	}
	useTestResourceCache(t, fake.NewClientset(objects...))
	var lists atomic.Int32
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/nodes" {
			http.NotFound(w, r)
			return
		}
		lists.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Impersonate-User") {
		case "paged":
			_, _ = w.Write([]byte(`{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","metadata":{"continue":"next"},"items":[{"metadata":{"name":"node"}}]}`))
			return
		case "allowed", "partial":
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","items":[{"metadata":{"name":"node","labels":{"tier":"ordinary"}}}]}`))
	}))
	t.Cleanup(kube.Close)
	previous := k8s.SetTestConfig(&rest.Config{Host: kube.URL})
	t.Cleanup(func() { k8s.SetTestConfig(previous) })

	s := newAuthServer(auth.Config{Mode: "proxy"})
	for _, user := range []string{"allowed", "partial", "denied", "paged"} {
		namespace := "visible"
		if user == "partial" {
			namespace = "partial"
		}
		permissions := &auth.UserPermissions{AllowedNamespaces: []string{namespace}}
		permissions.SetCanI("list", "", "nodes", "", user != "denied")
		permissions.SetCanI("list", "", "pods", namespace, true)
		permissions.SetCanI("get", "apps", "deployments", namespace, true)
		permissions.SetCanI("get", "apps", "replicasets", namespace, true)
		s.seedUserPerms(user, nil, permissions)
		w := httptest.NewRecorder()
		s.handleIssues(w, requestWithUser(http.MethodGet, "/api/issues?view=blockers&kind=Deployment", &auth.User{Username: user}))
		var response issuesapi.Response
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || !response.SchedulingBlockerView {
			t.Fatalf("%s: status=%d body=%s error=%v", user, w.Code, w.Body, err)
		}
		if user == "allowed" {
			if len(response.Issues) != 0 || len(response.SchedulingBlockers) != 1 || response.SchedulingBlockers[0].AffectedWorkloads != 1 || response.SchedulingBlockers[0].Severity != issuesapi.SeverityCritical {
				t.Fatalf("expected one visible manifestation in the blocker: %s", w.Body)
			}
			rt := chi.NewRouter()
			rt.Get("/api/issues/resource/{kind}/{namespace}/{name}", s.handleResourceIssues)
			local := httptest.NewRecorder()
			rt.ServeHTTP(local, requestWithUser(http.MethodGet, "/api/issues/resource/Deployment/visible/blocked?group=apps&view=blockers", &auth.User{Username: user}))
			var localIssues []issuesapi.Issue
			if err := json.Unmarshal(local.Body.Bytes(), &localIssues); err != nil || local.Code != http.StatusOK || len(localIssues) != 2 {
				t.Fatalf("expected the local issue with the same blocker key: status=%d body=%s error=%v", local.Code, local.Body, err)
			}
			var memberID string
			for _, issue := range localIssues {
				if issue.SchedulingBlocker != nil {
					memberID = issue.SchedulingBlocker.ID
				}
			}
			if memberID != response.SchedulingBlockers[0].ID {
				t.Fatalf("expected the same blocker key on the local scheduling issue: %s", local.Body)
			}
			filtered := httptest.NewRecorder()
			s.handleIssues(filtered, requestWithUser(http.MethodGet, "/api/issues?view=blockers&kind=Deployment&filter=source%20%3D%3D%20%27problem%27", &auth.User{Username: user}))
			var problemOnly issuesapi.Response
			if err := json.Unmarshal(filtered.Body.Bytes(), &problemOnly); err != nil || filtered.Code != http.StatusOK || len(problemOnly.SchedulingBlockers) != 0 ||
				len(problemOnly.Issues) != 1 || problemOnly.Issues[0].Reason != "0/1 available" || problemOnly.Issues[0].Severity != issuesapi.SeverityCritical {
				t.Fatalf("filtered scheduling evidence must leave the critical Deployment issue: status=%d body=%s error=%v", filtered.Code, filtered.Body, err)
			}
		} else if user == "partial" {
			if len(response.Issues) != 1 || response.Issues[0].Reason != "0/2 available" ||
				len(response.SchedulingBlockers) != 1 || response.SchedulingBlockers[0].Severity != issuesapi.SeverityWarning {
				t.Fatalf("some failed replicas are unexplained, so the availability issue must remain: %s", w.Body)
			}
		} else {
			wantGap := readreason.UserForbidden
			if user == "paged" {
				wantGap = readreason.ListTooLarge
			}
			if len(response.Issues) != 2 || len(response.SchedulingBlockers) != 0 || response.Issues[0].SchedulingBlocker != nil || response.SchedulingNodeGap != wantGap {
				t.Fatalf("expected the original workload issues and %s when Node evidence is unavailable: %s", wantGap, w.Body)
			}
		}
	}
	if lists.Load() != 6 {
		t.Fatalf("expected one Node list per request, got %d", lists.Load())
	}
}

func TestIssuesAPISkipsUnusedConfigMapVolume(t *testing.T) {
	running := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "running", Namespace: "default"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app"}},
			Volumes: []corev1.Volume{{
				Name: "config",
				VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "absent"},
				}},
			}},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	pending := running.DeepCopy()
	pending.Name = "pending"
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending}
	pending.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/config"}}
	objects := append(testNamespaces("default"), running, pending)
	useTestResourceCache(t, fake.NewClientset(objects...))
	deadline := time.Now().Add(5 * time.Second)
	cache := k8s.GetResourceCache()
	for time.Now().Before(deadline) && !cache.IsKindReady("configmaps") {
		time.Sleep(10 * time.Millisecond)
	}

	s := newAuthServer(auth.Config{Mode: "none"})
	w := resourceIssuesRequest(t, s, "/api/issues?namespace=default&kind=Pod")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response issuesapi.Response
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	var missingConfig []issuesapi.Issue
	for _, issue := range response.Issues {
		if issue.Category == issuesapi.CategoryMissingConfigRef {
			missingConfig = append(missingConfig, issue)
		}
	}
	if len(missingConfig) != 1 || missingConfig[0].Name != pending.Name || missingConfig[0].Severity != issues.SeverityCritical {
		t.Fatalf("expected only the Pod mounting the missing ConfigMap to report a critical config issue, got %+v", missingConfig)
	}
}

// Namespaced issues follow the drawer: namespace access opens a Deployment,
// so it opens the Deployment's issues too, with no per-kind check.
// Fixture: TestMain seeds Deployment broken/stuck-app with no available replicas.
func TestResourceIssuesFollowTheDrawersNamespaceAccess(t *testing.T) {
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("pg-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"broken"}})

	w := resourceIssuesRequest(t, s, "/api/issues/resource/Deployment/broken/stuck-app?group=apps&coverage=1")
	if w.Code != http.StatusOK {
		t.Fatalf("namespace access: status %d (body %s)", w.Code, w.Body.String())
	}
	var resp ResourceIssuesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Issues) == 0 {
		t.Fatal("a caller with namespace access got no issues for the broken Deployment")
	}
	if resp.Coverage != resourceIssuesCoverageOK {
		t.Fatalf("coverage %q, want ok for a synced typed kind", resp.Coverage)
	}
	if w := resourceIssuesRequest(t, s, "/api/issues/resource/deployments/broken/stuck-app"); w.Code != http.StatusOK {
		t.Fatalf("plural kind: status %d (body %s)", w.Code, w.Body.String())
	}

	s.seedUserPerms("pg-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"other"}})
	if w := resourceIssuesRequest(t, s, "/api/issues/resource/Deployment/broken/stuck-app?group=apps"); w.Code != http.StatusForbidden {
		t.Fatalf("no namespace access: status %d, want 403", w.Code)
	}
}

func TestIssueSubjectAccessFollowsTheDrawer(t *testing.T) {
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	perms.SetCanI("get", "", "secrets", "team-a", false)
	s.seedUserPerms("pg-user", nil, perms)
	access := s.issueSubjectAccess(requestWithUser(http.MethodGet, "/", &auth.User{Username: "pg-user"}))

	if !access(issues.Ref{Group: "apps", Kind: "Deployment", Namespace: "team-a", Name: "web"}) {
		t.Fatal("namespace access must open a Deployment's issues")
	}
	if access(issues.Ref{Group: "apps", Kind: "Deployment", Namespace: "team-b", Name: "web"}) {
		t.Fatal("another namespace's row was authorized")
	}
	if access(issues.Ref{Kind: "Secret", Namespace: "team-a", Name: "creds"}) {
		t.Fatal("a Secret's issue was authorized without Secret access")
	}
	perms.SetCanI("get", "", "secrets", "team-a", true)
	if !access(issues.Ref{Kind: "Secret", Namespace: "team-a", Name: "creds"}) {
		t.Fatal("Secret access did not open the Secret's issue")
	}

	open := newAuthServer(auth.Config{Mode: "none"}).issueSubjectAccess(httptest.NewRequest(http.MethodGet, "/", nil))
	if !open(issues.Ref{Kind: "Secret", Namespace: "team-b", Name: "creds"}) {
		t.Fatal("auth off must not gate rows")
	}
}

func TestIssueEvidenceAccessFollowsReadGranularity(t *testing.T) {
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	perms.SetCanI("list", "", "secrets", "team-a", false)
	perms.SetCanI("list", "", "nodes", "", false)
	s.seedUserPerms("pg-user", nil, perms)
	access := s.issueEvidenceAccess(requestWithUser(http.MethodGet, "/", &auth.User{Username: "pg-user"}))

	if !access(issues.EvidenceRead{Resource: "pods", Namespace: "team-a", Verb: "list"}) {
		t.Fatal("namespace access must authorize a namespaced inventory")
	}
	if access(issues.EvidenceRead{Resource: "pods", Namespace: "team-b", Verb: "list"}) {
		t.Fatal("another namespace's inventory was authorized")
	}
	if access(issues.EvidenceRead{Resource: "secrets", Namespace: "team-a", Verb: "list"}) {
		t.Fatal("Secrets were authorized without Secret access")
	}
	if access(issues.EvidenceRead{Resource: "nodes", Verb: "list"}) {
		t.Fatal("a cluster-wide inventory was authorized without the SAR")
	}
	perms.SetCanI("list", "", "secrets", "team-a", true)
	perms.SetCanI("list", "", "nodes", "", true)
	if !access(issues.EvidenceRead{Resource: "secrets", Namespace: "team-a", Verb: "list"}) || !access(issues.EvidenceRead{Resource: "nodes", Verb: "list"}) {
		t.Fatal("granted inventories were withheld")
	}
}

// A Secret stuck terminating is an issue about the Secret, so it reaches only
// a caller who can read Secrets there, on the list as on the drawer.
func TestIssuesListWithholdsSecretsTheCallerCantRead(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	deleted := metav1.NewTime(time.Now().Add(-2 * time.Hour))
	client := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: "creds", Namespace: "vault", DeletionTimestamp: &deleted, Finalizers: []string{"example.com/hold"},
	}})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"vault"}}
	perms.SetCanI("get", "", "secrets", "vault", false)
	s.seedUserPerms("pg-user", nil, perms)

	secretIssue := func() bool {
		w := resourceIssuesRequest(t, s, "/api/issues?namespaces=vault")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			Issues []issues.Issue `json:"issues"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, i := range resp.Issues {
			if i.Kind == "Secret" && i.Name == "creds" {
				return true
			}
		}
		return false
	}
	if secretIssue() {
		t.Fatal("a caller without Secret access saw the Secret's issue")
	}
	perms.SetCanI("get", "", "secrets", "vault", true)
	if !secretIssue() {
		t.Fatal("a caller with Secret access lost the Secret's issue")
	}
}

func TestResourceIssuesCoverageOfAnUnwatchedKind(t *testing.T) {
	if got := resourceIssuesCoverage(k8s.Current(), "Widget", "example.com", "pg"); got != resourceIssuesCoverageNotWatched {
		t.Fatalf("coverage %q, want notWatched before discovery is ready", got)
	}
}

// A link made on one cluster can open on another that has no such kind; that
// is not a kind Radar could start watching.
func TestResourceIssuesCoverageOfAKindTheClusterDoesNotServe(t *testing.T) {
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{appGVR: "ApplicationList"})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	if got := resourceIssuesCoverage(k8s.Current(), "Widget", "example.com", "pg"); got != resourceIssuesCoverageUnknownKind {
		t.Fatalf("coverage %q, want unknownKind for a kind discovery doesn't serve", got)
	}
	if got := resourceIssuesCoverage(k8s.Current(), "Application", "argoproj.io", "pg"); got != resourceIssuesCoverageNotWatched {
		t.Fatalf("coverage %q, want notWatched for a served kind with no watch", got)
	}
}

func restoreFixtureCache(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatalf("restore package fixture cache: %v", err)
		}
	})
}

func TestResourceIssuesCoverageOfAKindWatchedElsewhere(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	if err := k8s.InitScopedTestResourceCache(testFakeClient, map[string]k8score.ResourceScope{
		"deployments": {Enabled: true, Namespace: "default"},
	}); err != nil {
		t.Fatalf("InitScopedTestResourceCache: %v", err)
	}
	if got := resourceIssuesCoverage(k8s.Current(), "Deployment", "apps", "broken"); got != resourceIssuesCoverageNotWatched {
		t.Fatalf("coverage in an unwatched namespace %q, want notWatched", got)
	}
	if got := resourceIssuesCoverage(k8s.Current(), "Deployment", "apps", "default"); got != resourceIssuesCoverageOK {
		t.Fatalf("coverage in the watched namespace %q, want ok", got)
	}
}

func TestResourceIssuesCountNodeIssuesTheListGateDropped(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	since := metav1.NewTime(time.Now().Add(-time.Hour))
	client := fake.NewClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", CreationTimestamp: since},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: since,
		}}},
	})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("get", "", "nodes", "", true)
	perms.SetCanI("list", "", "nodes", "", false)
	s.seedUserPerms("pg-user", nil, perms)

	w := resourceIssuesRequest(t, s, "/api/issues/resource/Node/_/n1?coverage=1")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d (body %s)", w.Code, w.Body.String())
	}
	var resp ResourceIssuesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Issues) != 0 {
		t.Fatalf("a caller who cannot list nodes got node issues: %+v", resp.Issues)
	}
	if resp.Withheld == nil || resp.Withheld.Issues == 0 {
		t.Fatalf("withheld %+v: the NotReady node's issue vanished instead of being counted", resp.Withheld)
	}

	perms.SetCanI("list", "", "nodes", "", true)
	w = resourceIssuesRequest(t, s, "/api/issues/resource/Node/_/n1?coverage=1")
	resp = ResourceIssuesResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Issues) == 0 || resp.Withheld != nil {
		t.Fatalf("a caller who can list nodes: issues %d withheld %+v", len(resp.Issues), resp.Withheld)
	}
}

func TestResourceIssuesCountWithheldWithAndWithoutTheGroupParam(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	client := fake.NewClientset(&rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "dangling"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "gone"},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "someone"}},
	})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("get", "rbac.authorization.k8s.io", "clusterrolebindings", "", true)
	perms.SetCanI("list", "rbac.authorization.k8s.io", "clusterrolebindings", "", false)
	s.seedUserPerms("pg-user", nil, perms)

	for _, path := range []string{
		"/api/issues/resource/ClusterRoleBinding/_/dangling?coverage=1",
		"/api/issues/resource/ClusterRoleBinding/_/dangling?coverage=1&group=rbac.authorization.k8s.io",
	} {
		w := resourceIssuesRequest(t, s, path)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d (body %s)", path, w.Code, w.Body.String())
		}
		var resp ResourceIssuesResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode: %v", path, err)
		}
		if len(resp.Issues) != 0 || resp.Withheld == nil || resp.Withheld.Issues == 0 {
			t.Fatalf("%s: issues %d withheld %+v, want the dangling binding's issue counted as withheld", path, len(resp.Issues), resp.Withheld)
		}
	}

	w := resourceIssuesRequest(t, s, "/api/issues/resource/ClusterRoleBinding/_/dangling")
	var bare []issues.Issue
	if err := json.Unmarshal(w.Body.Bytes(), &bare); err != nil || len(bare) != 0 {
		t.Fatalf("bare path: %v, %d issues", err, len(bare))
	}
}

func TestResourceIssuesUnresolvedKindUsesPreflight(t *testing.T) {
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("pg-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"broken"}})
	w := resourceIssuesRequest(t, s, "/api/issues/resource/NewWidget/broken/new?group=widgets.example.io&coverage=1")
	if w.Code != http.StatusOK {
		t.Fatalf("unresolved kind: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp ResourceIssuesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Coverage != resourceIssuesCoverageNotWatched {
		t.Fatalf("coverage %q, want notWatched for an undiscovered kind", resp.Coverage)
	}
	if w := resourceIssuesRequest(t, s, "/api/issues/resource/NewWidget/denied/new?group=widgets.example.io"); w.Code != http.StatusForbidden {
		t.Fatalf("preflight deny: status=%d body=%s", w.Code, w.Body.String())
	}
}

// A finding drawn from a Secret's history is told to a caller who can't read
// the Secret without that history: the Pod may hold a stale value and needs a
// restart, but not which Secret, which key, or when it changed. A missing TLS
// Secret names only what the Ingress names, so it needs only namespace access.
func TestSecretDerivedFindingsDegradeWithoutSecretAccess(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	now := time.Now().UTC().Truncate(time.Second)
	started := metav1.NewTime(now.Add(-2 * time.Minute))
	secretEnv := []corev1.EnvVar{{
		Name: "DB_PASSWORD",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "db-conn"}, Key: "password",
		}},
	}}
	controller := true
	client := fake.NewClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "shop", UID: "dep", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
			Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "worker"}}},
		},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Name: "worker-abc", Namespace: "shop", UID: "rs",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "worker", UID: "dep", Controller: &controller}},
		}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "worker-abc-1", Namespace: "shop", CreationTimestamp: started,
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "worker-abc", UID: "rs", Controller: &controller}},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Env: secretEnv}}},
			Status: corev1.PodStatus{
				Phase:      corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: started}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop", CreationTimestamp: started},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Env: secretEnv}}},
			Status: corev1.PodStatus{
				Phase:      corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: started}},
				}},
			},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db-conn", Namespace: "shop"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "front", Namespace: "shop", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{{Hosts: []string{"shop.example.com"}, SecretName: "shop-tls"}},
				DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
					Name: "web", Port: networkingv1.ServiceBackendPort{Number: 80},
				}},
			},
		},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 10}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(func() {
		timeline.ResetStore()
		if err := timeline.InitStore(timeline.DefaultStoreConfig()); err != nil {
			t.Fatalf("re-init global store: %v", err)
		}
	})
	if err := timeline.RecordEvent(context.Background(), timeline.TimelineEvent{
		ID: "db-conn-change", Timestamp: now.Add(-time.Minute), Source: timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(), Kind: "Secret", Namespace: "shop", Name: "db-conn",
		EventType: timeline.EventTypeUpdate,
		Diff:      &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: "data (modified keys)", NewValue: []string{"password"}}}},
	}); err != nil {
		t.Fatalf("RecordEvent: %v", err)
	}

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	perms.SetCanI("get", "", "secrets", "shop", false)
	s.seedUserPerms("pg-user", nil, perms)
	env := newAuthTestServer(t)
	env.srv.seedUserPerms("pg-user", nil, perms)

	findings := func() (stale *issues.Issue, tls bool) {
		w := resourceIssuesRequest(t, s, "/api/issues?namespaces=shop")
		var resp struct {
			Issues []issues.Issue `json:"issues"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %d: %v (%s)", w.Code, err, w.Body.String())
		}
		for i := range resp.Issues {
			switch resp.Issues[i].Reason {
			case "StaleSecretEnv":
				if resp.Issues[i].Kind == "Pod" && resp.Issues[i].Name == "api-0" {
					stale = &resp.Issues[i]
				}
			case "Missing TLS Secret":
				tls = true
			}
		}
		return stale, tls
	}
	dashboard := func() (stale *DashboardProblem, tls bool) {
		resp := env.authGet(t, "/api/dashboard?namespaces=shop", "pg-user", "")
		defer resp.Body.Close()
		var body DashboardResponse
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode dashboard %d: %v", resp.StatusCode, err)
		}
		for i := range body.Problems {
			switch body.Problems[i].Reason {
			case "StaleSecretEnv":
				if body.Problems[i].Kind == "Deployment" && body.Problems[i].Name == "worker" {
					stale = &body.Problems[i]
				}
			case "Missing TLS Secret":
				tls = true
			}
		}
		return stale, tls
	}
	revealsTheSecret := func(text string) bool {
		return strings.Contains(text, "db-conn") || strings.Contains(text, "password")
	}

	stale, tls := findings()
	if stale == nil {
		t.Fatal("a caller without Secret access lost the stale-env finding instead of a degraded one")
	}
	if revealsTheSecret(stale.Message+stale.RawMessage+stale.Cause+stale.Action) || !stale.FirstSeen.IsZero() || !stale.OnsetUnknown ||
		!strings.Contains(stale.Cause, "shown only to callers who can read the Secret") || !strings.Contains(stale.Action, "Restart the pod") {
		t.Fatalf("degraded issue = %+v", stale)
	}
	problem, dashTLS := dashboard()
	if problem == nil || revealsTheSecret(problem.Message) || !strings.Contains(problem.Message, "may hold stale Secret-backed environment values") ||
		problem.Duration != "" || !problem.OnsetUnknown {
		t.Fatalf("degraded dashboard problem = %+v", problem)
	}
	if !tls || !dashTLS {
		t.Fatal("a caller with namespace access lost the missing-TLS finding")
	}

	perms.SetCanI("get", "", "secrets", "shop", true)
	stale, _ = findings()
	if stale == nil || !strings.Contains(stale.Message, "Secret/db-conn key password") || stale.FirstSeen.IsZero() {
		t.Fatalf("a caller with Secret access lost the full finding: %+v", stale)
	}
	if problem, _ := dashboard(); problem == nil || !strings.Contains(problem.Message, "before Radar observed") || problem.Duration == "" {
		t.Fatalf("a caller with Secret access lost the full dashboard problem: %+v", problem)
	}
}

// A cluster-scoped problem needs list on its kind, on the dashboard as on
// Issues, even for a caller who can read Pods everywhere.
func TestDashboardClusterScopedProblemsNeedListOnTheKind(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	client := fake.NewClientset(&rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "dangling"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "gone"},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "someone"}},
	})
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "rbac.authorization.k8s.io", "clusterrolebindings", "", false)
	env.srv.seedUserPerms("pod-reader", nil, perms)

	dangling := func() bool {
		resp := env.authGet(t, "/api/dashboard", "pod-reader", "")
		defer resp.Body.Close()
		var body DashboardResponse
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode dashboard %d: %v", resp.StatusCode, err)
		}
		for _, p := range body.Problems {
			if p.Kind == "ClusterRoleBinding" && p.Name == "dangling" {
				return true
			}
		}
		return false
	}
	if dangling() {
		t.Fatal("a caller who can't list ClusterRoleBindings saw one's problem")
	}
	perms.SetCanI("list", "rbac.authorization.k8s.io", "clusterrolebindings", "", true)
	if !dangling() {
		t.Fatal("a caller who can list ClusterRoleBindings lost the problem")
	}
}

func TestResourceIssuesCountsWithheldTerminatingClusterCR(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	gvr := schema.GroupVersionResource{Group: "widgets.example.com", Version: "v1", Resource: "clusterwidgets"}
	widget := &unstructured.Unstructured{}
	widget.SetAPIVersion(gvr.Group + "/" + gvr.Version)
	widget.SetKind("ClusterWidget")
	widget.SetName("stuck")
	widget.SetUID("cluster-widget-uid")
	widget.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-24 * time.Hour)))
	widget.SetDeletionTimestamp(&metav1.Time{Time: time.Now().Add(-2 * time.Hour)})
	widget.SetFinalizers([]string{"widgets.example.com/cleanup"})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ClusterWidgetList"}, widget)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "ClusterWidget", Name: gvr.Resource, IsCRD: true, Verbs: []string{"list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(gvr, 2*time.Second) {
		t.Fatal("ClusterWidget cache did not sync")
	}
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	perms.SetCanI("get", gvr.Group, gvr.Resource, "", true)
	perms.SetCanI("list", gvr.Group, gvr.Resource, "", false)
	s.seedUserPerms("pg-user", nil, perms)
	w := resourceIssuesRequest(t, s, "/api/issues/resource/ClusterWidget/_/stuck?coverage=1&group="+gvr.Group)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response ResourceIssuesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Issues) != 0 || response.Coverage != resourceIssuesCoverageOK || response.Withheld == nil || response.Withheld.Issues != 1 {
		t.Fatalf("a get-only caller must see one withheld issue, not an all-clear: %s", w.Body.String())
	}
	perms.SetCanI("list", gvr.Group, gvr.Resource, "", true)
	w = resourceIssuesRequest(t, s, "/api/issues/resource/ClusterWidget/_/stuck?coverage=1&group="+gvr.Group)
	response = ResourceIssuesResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Issues) != 1 || response.Issues[0].Category != issuesapi.CategoryTerminationStuck || response.Withheld != nil {
		t.Fatalf("the list grant must expose the termination issue: %s", w.Body.String())
	}
}

// A Kueue queue check needs the ClusterQueue, which the server authorizes by
// one cluster-scoped permission; a caller without it gets "not checked" on the
// pages of the queue and its runs, never an empty "none".
func TestResourceIssuesReportAKueueQueueCheckTheCallerCannotMake(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	lqGVR := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "localqueues"}
	wlGVR := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}
	cqGVR := schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "clusterqueues"}
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	obj := func(gvr schema.GroupVersionResource, kind, namespace, name string, spec map[string]any, conditions []any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": gvr.Group + "/" + gvr.Version, "kind": kind, "spec": spec, "status": map[string]any{"conditions": conditions}}}
		u.SetNamespace(namespace)
		u.SetName(name)
		u.SetUID(types.UID(kind + "-" + name))
		u.SetGeneration(1)
		u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
		return u
	}
	cond := func(t, status, reason, message string) map[string]any {
		return map[string]any{"type": t, "status": status, "reason": reason, "message": message, "observedGeneration": int64(1), "lastTransitionTime": old}
	}
	lq := obj(lqGVR, "LocalQueue", "team", "q", map[string]any{"clusterQueue": "gpu", "stopPolicy": "None"}, []any{cond("Active", "False", "ClusterQueueIsInactive", "Can't submit new workloads to clusterQueue")})
	wl := obj(wlGVR, "Workload", "team", "w", map[string]any{"queueName": "q"}, []any{cond("QuotaReserved", "False", "Inadmissible", "ClusterQueue gpu is inactive")})
	cq := obj(cqGVR, "ClusterQueue", "", "gpu", map[string]any{"stopPolicy": "None"}, []any{cond("Active", "False", "FlavorNotFound", "Can't admit new workloads: references missing ResourceFlavor(s): gpu.")})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		lqGVR: "LocalQueueList", wlGVR: "WorkloadList", cqGVR: "ClusterQueueList",
	}, lq, wl, cq)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{
		{Group: lqGVR.Group, Version: lqGVR.Version, Kind: "LocalQueue", Name: lqGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: wlGVR.Group, Version: wlGVR.Version, Kind: "Workload", Name: wlGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: cqGVR.Group, Version: cqGVR.Version, Kind: "ClusterQueue", Name: cqGVR.Resource, IsCRD: true, Verbs: []string{"list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	// No pre-warm: the Issues read itself starts the namespace informers.
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
	perms.SetCanI("list", cqGVR.Group, cqGVR.Resource, "", false)
	perms.SetCanI("get", cqGVR.Group, cqGVR.Resource, "", false)
	s.seedUserPerms("pg-user", nil, perms)
	for _, path := range []string{
		"/api/issues/resource/LocalQueue/team/q?coverage=1&group=kueue.x-k8s.io",
		"/api/issues/resource/Workload/team/w?coverage=1&group=kueue.x-k8s.io",
	} {
		var w *httptest.ResponseRecorder
		var response ResourceIssuesResponse
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			w = resourceIssuesRequest(t, s, path)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", path, w.Code, w.Body.String())
			}
			response = ResourceIssuesResponse{}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Unchecked) == 1 && response.Unchecked[0].Reason == issuesapi.UncheckedReasonCallerAccessDenied || time.Now().After(deadline) {
				break
			}
		}
		if len(response.Issues) != 0 || len(response.Unchecked) != 1 || response.Unchecked[0].Source != issuesapi.UncheckedSourceKueue || response.Unchecked[0].Reason != issuesapi.UncheckedReasonCallerAccessDenied {
			t.Fatalf("%s: want an unchecked Kueue queue check, not an all-clear: %s", path, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "subjects") || strings.Contains(w.Body.String(), "FlavorNotFound") {
			t.Fatalf("%s leaks internal subjects or the ClusterQueue's state: %s", path, w.Body.String())
		}
	}

	// With the permission, the LocalQueue row shows and nothing is unchecked.
	perms.SetCanI("list", cqGVR.Group, cqGVR.Resource, "", true)
	perms.SetCanI("get", cqGVR.Group, cqGVR.Resource, "", true)
	// The first ClusterQueue read starts its informer; until it syncs the
	// LocalQueue page says so instead of "none".
	var w *httptest.ResponseRecorder
	var response ResourceIssuesResponse
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		w = resourceIssuesRequest(t, s, "/api/issues/resource/LocalQueue/team/q?coverage=1&group=kueue.x-k8s.io")
		response = ResourceIssuesResponse{}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Issues) > 0 || time.Now().After(deadline) {
			break
		}
		if len(response.Unchecked) != 1 || response.Unchecked[0].Reason != issuesapi.UncheckedReasonSyncPending {
			t.Fatalf("while ClusterQueues load the page must say so: %s", w.Body.String())
		}
	}
	if len(response.Issues) != 1 || response.Issues[0].Reason != issues.ReasonKueueClusterQueueInactive || len(response.Unchecked) != 0 {
		t.Fatalf("a caller who can list ClusterQueues gets the row: %s", w.Body.String())
	}
}

// The DNS context carries raw kube-system config. A caller limited to some
// namespaces needs kube-system among them as well as the ConfigMap read.
func TestIssuesDNSContextNeedsKubeSystemInAllowedNamespaces(t *testing.T) {
	restoreFixtureCache(t)
	k8s.ResetResourceCache()
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system"},
			Data:       map[string]string{"Corefile": ".:53 {\n  rewrite name a.example a.default.svc.cluster.local\n}\n"},
		},
		&corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: "dns-failure", Namespace: "shop"},
			Type:       corev1.EventTypeWarning,
			Reason:     "Failed",
			Message:    "lookup payments.shop.svc.cluster.local: no such host",
		},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	s := newAuthServer(auth.Config{Mode: "proxy"})

	rules := func(allowed []string) []issuesapi.ClusterDNSRule {
		perms := &auth.UserPermissions{AllowedNamespaces: allowed}
		perms.SetCanI("list", "", "configmaps", "kube-system", true)
		s.seedUserPerms("pg-user", nil, perms)
		w := resourceIssuesRequest(t, s, "/api/issues?namespaces=shop")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", w.Code, w.Body.String())
		}
		var resp struct {
			ClusterContext *issuesapi.ClusterContext `json:"cluster_context"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.ClusterContext == nil || resp.ClusterContext.DNSConfig == nil {
			if strings.Contains(w.Body.String(), "a.example") {
				t.Fatalf("rule text leaked outside cluster_context: %s", w.Body.String())
			}
			return nil
		}
		return resp.ClusterContext.DNSConfig.Rules
	}

	if got := rules([]string{"shop"}); got != nil {
		t.Fatalf("a caller without kube-system among its namespaces got its config: %+v", got)
	}
	got := rules([]string{"shop", "kube-system"})
	if len(got) != 1 || !strings.Contains(got[0].Text, "rewrite name a.example") {
		t.Fatalf("a caller with kube-system access lost the stored rule: %+v", got)
	}
}

// The custom resources Radar reads only with the caller's own access to the
// kind open their issues only with it too, as their drawers do: a MetalLB
// BGPPeer, a Trivy report, a kagent RemoteMCPServer. Lookalike kinds in other
// groups keep namespace access.
func TestIssueSubjectAccessFollowsExactKindCRDs(t *testing.T) {
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []k8s.APIResource{
		{Group: "metallb.io", Version: "v1beta2", Kind: "BGPPeer", Name: "bgppeers", Namespaced: true, IsCRD: true, Verbs: []string{"list"}},
		{Group: "crd.projectcalico.org", Version: "v1", Kind: "BGPPeer", Name: "bgppeers", Namespaced: true, IsCRD: true, Verbs: []string{"list"}},
		{Group: "aquasecurity.github.io", Version: "v1alpha1", Kind: "VulnerabilityReport", Name: "vulnerabilityreports", Namespaced: true, IsCRD: true, Verbs: []string{"list"}},
		{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "RemoteMCPServer", Name: "remotemcpservers", Namespaced: true, IsCRD: true, Verbs: []string{"list"}},
		{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "Agent", Name: "agents", Namespaced: true, IsCRD: true, Verbs: []string{"list"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	exact := []struct{ group, kind, resource string }{
		{"metallb.io", "BGPPeer", "bgppeers"},
		{"aquasecurity.github.io", "VulnerabilityReport", "vulnerabilityreports"},
		{"api.kagent.dev", "RemoteMCPServer", "remotemcpservers"},
	}
	for _, granted := range []bool{false, true} {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
		for _, e := range exact {
			perms.SetCanI("get", e.group, e.resource, "team-a", granted)
		}
		s.seedUserPerms("pg-user", nil, perms)
		access := s.issueSubjectAccess(requestWithUser(http.MethodGet, "/", &auth.User{Username: "pg-user"}))
		for _, e := range exact {
			if got := access(issues.Ref{Group: e.group, Kind: e.kind, Namespace: "team-a", Name: "x"}); got != granted {
				t.Errorf("%s %s with get=%v: access %v", e.group, e.kind, granted, got)
			}
		}
		for _, ref := range []issues.Ref{{Group: "crd.projectcalico.org", Kind: "BGPPeer"}, {Group: "api.kagent.dev", Kind: "Agent"}} {
			ref.Namespace, ref.Name = "team-a", "x"
			if !access(ref) {
				t.Errorf("%s %s needs only namespace access", ref.Group, ref.Kind)
			}
		}
	}
}

func TestSveltosOwnerRebindFollowsProfileDetailGate(t *testing.T) {
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}

	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile",
		"metadata": map[string]any{"name": "app", "namespace": "team-a", "uid": "prof-1"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-1"},
	}}
	profSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "app-sveltos-spoke-1", "namespace": "team-a",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile", "name": "app", "uid": "prof-1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "team-a", "clusterName": "spoke-1", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "chart failed"}},
		},
	}}
	cpSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "baseline-sveltos-spoke-1", "namespace": "team-a",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "baseline", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "team-a", "clusterName": "spoke-1", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply failed"}},
		},
	}}

	scheme := runtime.NewScheme()
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		profGVR: "ProfileList",
		cpGVR:   "ClusterProfileList",
		sumGVR:  "ClusterSummaryList",
	}, prof, cp, profSum, cpSum)
	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	if dc := k8s.GetDynamicResourceCache(); dc.EnsureWatching(sumGVR) != nil || !dc.WaitForSync(sumGVR, 5*time.Second) {
		t.Fatalf("%s did not sync", sumGVR.Resource)
	}
	if dc := k8s.GetDynamicResourceCache(); dc.EnsureWatching(profGVR) != nil || !dc.WaitForSync(profGVR, 5*time.Second) {
		t.Fatalf("%s did not sync", profGVR.Resource)
	}
	if dc := k8s.GetDynamicResourceCache(); dc.EnsureWatching(cpGVR) != nil || !dc.WaitForSync(cpGVR, 5*time.Second) {
		t.Fatalf("%s did not sync", cpGVR.Resource)
	}

	composeFor := func(perms *auth.UserPermissions) map[string]issues.Issue {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		s.seedUserPerms("sveltos-user", nil, perms)
		req := requestWithUser(http.MethodGet, "/api/issues", &auth.User{Username: "sveltos-user"})
		provider := issues.NewCacheProviderFor(k8s.BoundOrCurrent(req.Context()))
		rows := issues.Compose(provider, issues.Filters{
			Namespaces:           []string{"team-a"},
			Grouped:              true,
			CanReadClusterScoped: s.issueClusterScopedAccess(req),
			CanReadRelated:       s.issueRelatedResourceAccess(req),
			CanReadSubject:       s.issueSubjectAccess(req),
			CanReadEvidence:      s.issueEvidenceAccess(req),
		})
		byReasonName := map[string]issues.Issue{}
		for _, r := range rows {
			byReasonName[r.Kind+"/"+r.Name] = r
		}
		return byReasonName
	}

	// Caller has namespace visibility for team-a (can read ClusterSummary) and list clusterprofiles,
	// but lacks get profiles and get clusterprofiles: both summaries stay their own subjects.
	denied := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	denied.SetCanI("get", sveltos.ConfigGroup, "profiles", "team-a", false)
	denied.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	denied.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", false)
	gotDenied := composeFor(denied)
	if _, ok := gotDenied["ClusterSummary/app-sveltos-spoke-1"]; !ok {
		t.Fatalf("without get profiles, expected ClusterSummary/app-sveltos-spoke-1 as subject, got %+v", gotDenied)
	}
	if _, ok := gotDenied["Profile/app"]; ok {
		t.Fatalf("without get profiles, must not rebind to Profile/app: %+v", gotDenied)
	}
	if _, ok := gotDenied["ClusterSummary/baseline-sveltos-spoke-1"]; !ok {
		t.Fatalf("without get clusterprofiles, expected ClusterSummary/baseline-sveltos-spoke-1 as subject, got %+v", gotDenied)
	}
	if _, ok := gotDenied["ClusterProfile/baseline"]; ok {
		t.Fatalf("without get clusterprofiles, must not rebind to ClusterProfile/baseline: %+v", gotDenied)
	}

	// With get profiles and get clusterprofiles granted, both rebind to their owning profiles.
	allowed := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	allowed.SetCanI("get", sveltos.ConfigGroup, "profiles", "team-a", true)
	allowed.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	allowed.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	gotAllowed := composeFor(allowed)
	if _, ok := gotAllowed["Profile/app"]; !ok {
		t.Fatalf("with get profiles, expected Profile/app as subject, got %+v", gotAllowed)
	}
	if _, ok := gotAllowed["ClusterProfile/baseline"]; !ok {
		t.Fatalf("with get+list clusterprofiles, expected ClusterProfile/baseline as subject, got %+v", gotAllowed)
	}
}
