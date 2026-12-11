package issues

import (
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestSveltosSummaryIssuesSuppressGenericCondition(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	for _, tc := range []struct {
		name    string
		status  map[string]any
		reasons []string
	}{
		{
			name: "feature failures and summary failure",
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
			name: "conflict loser is reported once",
			status: map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable",
					"failureMessage": "cannot manage chart podinfo/podinfo. ClusterSummary podinfo-sveltos-spoke-a managing it.\n"}},
				"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Conflict",
					"conflictMessage": "ClusterSummary podinfo-sveltos-spoke-a managing it"}},
			},
			reasons: []string{"SveltosHelmConflict"},
		},
		{
			name:   "generic condition alone is suppressed",
			status: map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileError", "message": "same observation"}}
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
				"metadata": map[string]any{"name": "example", "namespace": "fleet"},
				"status":   tc.status,
			}}
			p := &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
				kinds:      map[schema.GroupVersionResource]string{gvr: "ClusterSummary"},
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

func TestSveltosClusterIssues(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "sveltosclusters"}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "stale", "namespace": "fleet"},
		"status": map[string]any{
			"ready":      false,
			"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileError"}},
		},
	}}
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-2 * time.Minute)))
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "SveltosCluster"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	t.Run("stale cluster", func(t *testing.T) {
		got := Compose(p, Filters{})
		if len(got) != 1 || got[0].Reason != "SveltosClusterNotReady" || got[0].Severity != SeverityWarning {
			t.Fatalf("stale cluster issues = %+v, want one SveltosClusterNotReady warning", got)
		}
	})
	unstructured.RemoveNestedField(u.Object, "status", "ready")
	t.Run("generic condition alone is suppressed", func(t *testing.T) {
		if got := Compose(p, Filters{}); len(got) != 0 {
			t.Fatalf("cluster issues without reported readiness = %+v", got)
		}
	})
	for _, tc := range []struct{ connectionStatus, reason string }{
		{"Down", "SveltosConnectionDown"},
		{"Healthy", "SveltosClusterFailure"},
	} {
		t.Run(tc.connectionStatus+" with probe failure", func(t *testing.T) {
			status := u.Object["status"].(map[string]any)
			status["connectionStatus"] = tc.connectionStatus
			status["failureMessage"] = "probe failed"
			if got := Compose(p, Filters{}); len(got) != 1 || got[0].Reason != tc.reason {
				t.Fatalf("cluster issues with %s connection = %+v, want %s", tc.connectionStatus, got, tc.reason)
			}
		})
	}
}

func TestSveltosReleaseFailedAndProfileFailedTarget(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}

	summary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "apps-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "apps", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "api", "status": "Managing", "failureMessage": "release hook failed"},
			},
		},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "apps", "uid": "cp-1"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
			},
			"failedClusters": []any{
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
					"failureMessage": "failed to write ClusterSummary",
				},
			},
		},
	}}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			sumGVR: {summary},
			cpGVR:  {cp},
		},
		kinds: map[schema.GroupVersionResource]string{
			sumGVR: "ClusterSummary",
			cpGVR:  "ClusterProfile",
		},
		namespaced: map[schema.GroupVersionResource]bool{
			sumGVR: true,
			cpGVR:  false,
		},
	}

	all := Compose(p, Filters{})
	var reasons []string
	for _, iss := range all {
		reasons = append(reasons, iss.Kind+":"+iss.Reason)
		if iss.Reason == "SveltosReleaseFailed" && iss.Category != "gitops_operation_failed" {
			t.Fatalf("SveltosReleaseFailed category = %q", iss.Category)
		}
		if iss.Reason == "SveltosProfileFailedTarget" && iss.Category != "gitops_operation_failed" {
			t.Fatalf("SveltosProfileFailedTarget category = %q", iss.Category)
		}
	}
	slices.Sort(reasons)
	want := []string{
		"ClusterProfile:SveltosProfileFailedTarget",
		"ClusterSummary:SveltosReleaseFailed",
	}
	if !slices.Equal(reasons, want) {
		t.Fatalf("issues = %v, want %v", reasons, want)
	}

	// Cluster-scoped ClusterProfile issue is gated by CanReadClusterScoped.
	deniedCP := Compose(p, Filters{
		CanReadClusterScoped: func(kind, group string) bool { return false },
	})
	for _, iss := range deniedCP {
		if iss.Kind == "ClusterProfile" {
			t.Fatalf("cluster-scoped ClusterProfile issue leaked to denied caller: %+v", iss)
		}
	}
}

func TestSveltosProfileReadyFalseFallsThroughToGenericCondition(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "profiles"}

	readyFalse := []any{map[string]any{
		"type":    "Ready",
		"status":  "False",
		"reason":  "TemplateError",
		"message": "failed to render policy template",
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "broken-cp", "uid": "cp-1"},
		"status":   map[string]any{"conditions": readyFalse},
	}}
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile",
		"metadata": map[string]any{"name": "broken-prof", "namespace": "fleet", "uid": "p-1"},
		"status":   map[string]any{"conditions": readyFalse},
	}}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:   {cp},
			profGVR: {prof},
		},
		kinds: map[schema.GroupVersionResource]string{
			cpGVR:   "ClusterProfile",
			profGVR: "Profile",
		},
		namespaced: map[schema.GroupVersionResource]bool{
			cpGVR:   false,
			profGVR: true,
		},
	}

	got := Compose(p, Filters{})
	var keys []string
	for _, iss := range got {
		keys = append(keys, iss.Kind+":"+iss.Reason)
	}
	slices.Sort(keys)
	want := []string{"ClusterProfile:Ready: TemplateError", "Profile:Ready: TemplateError"}
	if !slices.Equal(keys, want) {
		t.Fatalf("generic condition fallback issues = %v, want %v", keys, want)
	}
}

func TestSveltosIssuesRedactSecrets(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "apps-sveltos-spoke-a", "namespace": "fleet"},
		"spec":     map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"failureMessage": "install failed: password=example-password",
		},
	}}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	got := Compose(p, Filters{})
	if len(got) != 1 || strings.Contains(got[0].Message, "example-password") || !strings.Contains(got[0].Message, "[REDACTED]") {
		t.Fatalf("sveltos issue did not redact secret: %+v", got)
	}
}
