package issues

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestSveltosIssues(t *testing.T) {
	for _, tc := range []struct {
		name, group, kind, resource, syncMode string
		status                                map[string]any
		reasons                               []string
	}{
		{
			name: "feature failures and summary failure", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries",
			status: map[string]any{
				"failureMessage": "summary rejected",
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply failed"},
					map[string]any{"featureID": "Kustomize", "status": "FailedNonRetriable"},
				},
			},
			reasons: []string{"SveltosFeatureFailed", "SveltosFeatureFailed", "SveltosSummaryFailure"},
		},
		{
			name: "conflict loser is reported once", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries",
			status: map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable",
					"failureMessage": "cannot manage chart podinfo/podinfo. ClusterSummary podinfo-sveltos-spoke-a managing it.\n"}},
				"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Conflict",
					"conflictMessage": "ClusterSummary podinfo-sveltos-spoke-a managing it"}},
			},
			reasons: []string{"SveltosHelmConflict"},
		},
		{
			name: "waiting and provisioning do not fail", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries",
			status: map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioning"},
					map[string]any{"featureID": "Resources", "status": "Blocked"},
				},
				"dependencies": "A dependency is not fully deployed yet",
			},
		},
		{
			// Live Sveltos v1.18: a failing health check alternates Failed and
			// Provisioning on every retry, keeping the message and the count.
			name: "a retry after a failure is still a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning", "consecutiveFailures": int64(227),
				"failureMessage": "health check 'canary-ready' for feature Resources failed"}}},
			reasons: []string{"SveltosFeatureFailed"},
		},
		{
			name: "dry run retry is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(3),
				"failureMessage": "mode is DryRun. Nothing is reconciled"}}},
		},
		{
			name: "dry run no-op is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "mode is DryRun. Nothing is reconciled"}}},
		},
		{
			name: "no readiness is not a failure", group: "lib.projectsveltos.io", kind: "SveltosCluster", resource: "sveltosclusters",
			status: map[string]any{},
		},
		{
			name: "connection down with failure", group: "lib.projectsveltos.io", kind: "SveltosCluster", resource: "sveltosclusters",
			status: map[string]any{"connectionStatus": "Down", "failureMessage": "timed out"}, reasons: []string{"SveltosConnectionDown"},
		},
		{
			name: "failure with connection healthy", group: "lib.projectsveltos.io", kind: "SveltosCluster", resource: "sveltosclusters",
			status: map[string]any{"connectionStatus": "Healthy", "failureMessage": "probe failed"}, reasons: []string{"SveltosClusterFailure"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gvr := schema.GroupVersionResource{Group: tc.group, Version: "v1beta1", Resource: tc.resource}
			tc.status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileError", "message": "same observation"}}
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.group + "/v1beta1", "kind": tc.kind,
				"metadata": map[string]any{"name": "example", "namespace": "fleet"},
				"spec":     map[string]any{"clusterProfileSpec": map[string]any{"syncMode": tc.syncMode}},
				"status":   tc.status,
			}}
			p := &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
				kinds:      map[schema.GroupVersionResource]string{gvr: tc.kind},
				namespaced: map[schema.GroupVersionResource]bool{gvr: true},
			}
			var reasons []string
			for _, issue := range Compose(p, Filters{}) {
				reasons = append(reasons, issue.Reason)
			}
			slices.Sort(reasons)
			if !slices.Equal(reasons, tc.reasons) {
				t.Fatalf("issue reasons = %v, want %v", reasons, tc.reasons)
			}
		})
	}
}

func TestSveltosIssueNamesProfileAndCluster(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "podinfo-sveltos-spoke-b", "namespace": "fleet", "ownerReferences": []any{
			map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "podinfo", "uid": "u1"},
		}},
		"spec": map[string]any{"clusterName": "spoke-b", "clusterNamespace": "fleet", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "no chart version found"}},
			"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Conflict",
				"conflictMessage": "ClusterSummary redis-sveltos-spoke-b managing it"}},
		},
	}}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	got := map[string]Issue{}
	for _, issue := range Compose(p, Filters{}) {
		got[issue.Reason] = issue
	}
	failed, conflict := got["SveltosFeatureFailed"], got["SveltosHelmConflict"]
	if failed.Message != "ClusterProfile podinfo on fleet/spoke-b: Helm delivery failed. no chart version found" ||
		failed.Category != "gitops_operation_failed" {
		t.Fatalf("feature failure = %q (%s)", failed.Message, failed.Category)
	}
	if !strings.HasPrefix(conflict.Message, "ClusterProfile podinfo on fleet/spoke-b: another profile manages Helm release cache/redis") ||
		conflict.Category != "gitops_sync_failed" {
		t.Fatalf("conflict = %q (%s)", conflict.Message, conflict.Category)
	}

	u.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "config.projectsveltos.io/v1beta1", Kind: "Profile", Name: "team-a", UID: "u2"}})
	u.Object["status"].(map[string]any)["featureSummaries"] = []any{}
	got = map[string]Issue{}
	for _, issue := range Compose(p, Filters{}) {
		got[issue.Reason] = issue
	}
	preview := got["SveltosHelmWouldConflict"]
	if !strings.HasPrefix(preview.Message, "Profile fleet/team-a on fleet/spoke-b: Helm release cache/redis would conflict") ||
		preview.Category != "gitops_resource_warning" {
		t.Fatalf("dry-run conflict = %q (%s)", preview.Message, preview.Category)
	}
}
