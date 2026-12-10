package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
)

func TestHandleGitOpsManagedResourcesAppNamespace(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: "bare",
			Labels: map[string]string{gitopstree.ArgoInstanceLabel: "web"},
		}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: "qualified",
			Annotations: map[string]string{gitopstree.ArgoTrackingAnnotation: "team_web:apps/Deployment:prod/qualified"},
		}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: "other-app",
			Annotations: map[string]string{gitopstree.ArgoTrackingAnnotation: "other_web:apps/Deployment:prod/other-app"},
		}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: "staging", Name: "other-destination-namespace",
			Labels: map[string]string{gitopstree.ArgoInstanceLabel: "team_web"},
		}},
	))
	restore, err := k8s.SetTestResourceDiscovery(appsDiscovery())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{name: "with app namespace", query: "&appNamespace=team", want: []string{"bare", "qualified"}},
		{name: "without app namespace", want: []string{"bare"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/gitops/managed-resources?app=web&namespace=prod"+tc.query, nil)
			rec := httptest.NewRecorder()
			testServerSrv.handleGitOpsManagedResources(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
			}
			var tree gitopstree.ResourceTree
			if err := json.NewDecoder(rec.Body).Decode(&tree); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, node := range tree.Nodes {
				if node.Role != gitopstree.RoleRoot {
					got = append(got, node.Ref.Name)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("matched resources = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestManagedScanDenyList pins the deny-list contents that
// handleGitOpsManagedResources uses to filter the dynamic discovery
// output. Verifying the list shape here (rather than via an
// integration test that mocks discovery) keeps the contract obvious:
// adding or removing a Kind is a single-file change with an explicit
// regression check.
//
// The list answers "which Kinds does Argo NEVER stamp with the tracking
// annotation, so they'd never match anyway and just slow down the scan?"
// Two categories:
//  1. Descendants — owned by Argo-managed resources, walked from owners
//     by the tree builder (Pod, ReplicaSet, ControllerRevision,
//     Endpoints, EndpointSlice).
//  2. Platform-internal noise — never user-managed (Event, Lease,
//     FlowSchema, PriorityLevelConfiguration, TokenRequest, the *Review
//     subject-action stubs, Binding).
//
// NOT a security boundary — filterGitOpsTreeForUser is what gates what
// each caller sees per-resource.
func TestManagedScanDenyList(t *testing.T) {
	// Owned-by-managed-resource kinds we never want to scan directly.
	descendants := []string{
		"Pod", "ReplicaSet", "ControllerRevision",
		"Endpoints", "EndpointSlice",
	}
	for _, k := range descendants {
		if !managedScanDenyList[k] {
			t.Errorf("descendant kind %q must be in managedScanDenyList", k)
		}
	}

	// Platform-internal noise.
	noise := []string{
		"Event", "Lease",
		"FlowSchema", "PriorityLevelConfiguration",
		"TokenRequest", "TokenReview",
		"SubjectAccessReview", "SelfSubjectAccessReview",
		"LocalSubjectAccessReview", "SelfSubjectRulesReview",
		"Binding",
	}
	for _, k := range noise {
		if !managedScanDenyList[k] {
			t.Errorf("platform-noise kind %q must be in managedScanDenyList", k)
		}
	}

	// Things that ARE user-managed and must NOT be in the deny-list.
	// Regression-prone: a future "let's expand the deny-list" PR could
	// accidentally hide common workload kinds. This pins the contract.
	mustNotDeny := []string{
		"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob",
		"Service", "ConfigMap", "Secret",
		"Ingress", "HTTPRoute",
		"Certificate", "ClusterIssuer",
		"Rollout", "Application", "AppProject",
		"ClusterRole", "ClusterRoleBinding", "Namespace",
	}
	for _, k := range mustNotDeny {
		if managedScanDenyList[k] {
			t.Errorf("user-managed kind %q must NOT be in managedScanDenyList (would hide it from the fleet detail tree)", k)
		}
	}
}
