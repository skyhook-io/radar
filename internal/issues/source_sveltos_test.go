package issues

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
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
			name: "dry run non-retriable no-op is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", resource: "clustersummaries", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": "mode is DryRun. Nothing is reconciled"}}},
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
		failed.Category != "gitops_operation_failed" || failed.Severity != SeverityCritical {
		t.Fatalf("feature failure = %q (%s, %s)", failed.Message, failed.Category, failed.Severity)
	}
	if !strings.HasPrefix(conflict.Message, "ClusterProfile podinfo on fleet/spoke-b: another profile manages Helm release cache/redis") ||
		conflict.Category != "gitops_resource_warning" || conflict.Severity != SeverityWarning {
		t.Fatalf("conflict = %q (%s, %s)", conflict.Message, conflict.Category, conflict.Severity)
	}

	u.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "config.projectsveltos.io/v1beta1", Kind: "Profile", Name: "team-a", UID: "u2"}})
	u.Object["status"].(map[string]any)["featureSummaries"] = []any{}
	if gotDry := Compose(p, Filters{}); len(gotDry) != 0 {
		t.Fatalf("dry-run helm preview should not emit live issues, got %+v", gotDry)
	}
}

func TestSveltosClusterNotReadyGraceWindow(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "sveltosclusters"}
	now := time.Now()
	mkCluster := func(name string, age time.Duration, status map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "lib.projectsveltos.io/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": name, "namespace": "fleet"},
			"status":     status,
		}}
		u.SetCreationTimestamp(metav1.NewTime(now.Add(-age)))
		return u
	}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			gvr: {
				mkCluster("young", 30*time.Second, map[string]any{"ready": false}),
				mkCluster("stale", 2*time.Minute, map[string]any{"ready": false}),
				mkCluster("down", 10*time.Second, map[string]any{"ready": false, "connectionStatus": "Down"}),
			},
		},
		kinds:      map[schema.GroupVersionResource]string{gvr: "SveltosCluster"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	got := map[string]Issue{}
	for _, iss := range Compose(p, Filters{}) {
		got[iss.Name] = iss
	}
	if _, ok := got["young"]; ok {
		t.Fatalf("young cluster within 60s grace should not raise issue: %+v", got["young"])
	}
	if stale, ok := got["stale"]; !ok || stale.Reason != "SveltosClusterNotReady" || stale.Severity != SeverityWarning {
		t.Fatalf("stale cluster = %+v (ok=%v), want SveltosClusterNotReady", stale, ok)
	}
	if down, ok := got["down"]; !ok || down.Reason != "SveltosConnectionDown" {
		t.Fatalf("down cluster = %+v (ok=%v), want SveltosConnectionDown immediately", down, ok)
	}
}

func TestSveltosReleaseFailedAndProfileFailedTarget(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "profiles"}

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
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "helm upgrade apps/web failed: chart missing"},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Managing", "failureMessage": "chart missing"},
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
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-old", "uid": "uid-old"},
					"failureMessage": "stale former target",
				},
			},
		},
	}}
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile",
		"metadata": map[string]any{"name": "team-a", "namespace": "fleet", "uid": "p-1"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
			},
			"failedClusters": []any{
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-mismatch"},
					"failureMessage": "mismatched uid must be ignored",
				},
			},
		},
	}}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			sumGVR:  {summary},
			cpGVR:   {cp},
			profGVR: {prof},
		},
		kinds: map[schema.GroupVersionResource]string{
			sumGVR:  "ClusterSummary",
			cpGVR:   "ClusterProfile",
			profGVR: "Profile",
		},
		namespaced: map[schema.GroupVersionResource]bool{
			sumGVR:  true,
			cpGVR:   false,
			profGVR: true,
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
		"ClusterSummary:SveltosFeatureFailed",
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

func TestSveltosDriftDetectedIssueViaCompose(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	now := time.Now().UTC()
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "apps-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "apps", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{
					"featureID":       "Resources",
					"status":          "Provisioning",
					"lastAppliedTime": now.Add(-15 * time.Minute).Format(time.RFC3339),
					"driftHistory": map[string]any{
						"lastDetectedTime": now.Add(-10 * time.Minute).Format(time.RFC3339),
						"resources": []any{
							map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg", "detectedTime": now.Add(-10 * time.Minute).Format(time.RFC3339)},
						},
					},
				},
			},
		},
	}}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{sumGVR: {u}},
		kinds:      map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{sumGVR: true},
	}
	got := Compose(p, Filters{})
	if len(got) != 1 || got[0].Reason != "SveltosDriftDetected" || got[0].Category != issuesapi.CategoryGitOpsOutOfSync {
		t.Fatalf("drift issue = %+v, want SveltosDriftDetected (gitops_out_of_sync)", got)
	}
}

func TestSveltosDryRunPreviewsOmittedFromLiveIssues(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "guardrails-next", "uid": "cp-gn"},
		"spec":     map[string]any{"syncMode": "DryRun"},
	}}
	drySum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "guardrails-next-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
		},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}},
			"helmReleaseSummaries": []any{map[string]any{
				"releaseNamespace": "cache", "releaseName": "redis", "status": "Conflict",
				"conflictMessage": "ClusterSummary redis-sveltos-spoke-a managing it",
			}},
		},
	}}
	conflictRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{
			"name": "guardrails-next--sveltos--spoke-a", "namespace": "fleet",
			"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Conflict",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
				},
			},
		},
	}}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {cp},
			sumGVR: {drySum},
			repGVR: {conflictRep},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary", repGVR: "ClusterReport"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true, repGVR: true},
	}
	if got, stats := ComposeWithStats(p, Filters{Grouped: true}); len(got) != 0 || len(stats.Unchecked) != 0 {
		t.Fatalf("dry-run previews leaked into live issues: issues=%+v unchecked=%+v", got, stats.Unchecked)
	}
}

func TestSveltosOwnerFoldingMultipleTargets(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-baseline"},
	}}
	var sums []*unstructured.Unstructured
	for i := 1; i <= 6; i++ {
		clusterName := fmt.Sprintf("spoke-%02d", i)
		sums = append(sums, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "baseline-sveltos-" + clusterName, "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "baseline", "uid": "cp-baseline",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": clusterName, "clusterType": "Sveltos"},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{
					"featureID": "Helm", "status": "Failed", "failureMessage": "chart not found",
				}},
			},
		}})
	}

	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{cpGVR: {cp}, sumGVR: sums},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
	}

	grouped := Compose(p, Filters{Grouped: true})
	if len(grouped) != 1 {
		t.Fatalf("expected 1 grouped issue for 6 failing targets, got %d: %+v", len(grouped), grouped)
	}
	g := grouped[0]
	if g.Source != SourceProblem || g.Kind != "ClusterProfile" || g.Name != "baseline" || g.Namespace != "" {
		t.Fatalf("grouped subject/source = %s %s/%s (%s), want problem ClusterProfile/baseline", g.Source, g.Kind, g.Name, g.Namespace)
	}
	if g.Count != 6 || len(g.Members) != 6 || len(g.AffectedRefs) != 6 {
		t.Fatalf("count=%d members=%d affected=%d, want 6/6/6", g.Count, len(g.Members), len(g.AffectedRefs))
	}
	if !strings.Contains(g.Message, "6 clusters") || !strings.Contains(g.Message, "fleet/spoke-01") || !strings.Contains(g.Message, "and 1 more") {
		t.Fatalf("grouped message should name count and bounded cluster list, got %q", g.Message)
	}
	if g.Cause == "" || g.Action == "" {
		t.Fatalf("grouped issue missing Cause/Action: cause=%q action=%q", g.Cause, g.Action)
	}
	if g.DiagnosticContext == nil || len(g.DiagnosticContext.Facts) == 0 || g.DiagnosticContext.Facts[0].Type != factSveltosAffectedClusters {
		t.Fatalf("expected sveltos_affected_clusters diagnostic fact, got %+v", g.DiagnosticContext)
	}

	// RelatedIssues for the ClusterProfile returns the folded issue.
	related := RelatedIssues(p, RelatedIssueOptions{}, sveltos.ConfigGroup, "ClusterProfile", "", "baseline")
	if len(related) != 1 || related[0].ID != g.ID {
		t.Fatalf("RelatedIssues(ClusterProfile baseline) = %+v, want [%s]", related, g.ID)
	}

	// Filtering by kind=ClusterProfile still scans ClusterSummaries and surfaces the folded issue.
	byKind := Compose(p, Filters{Grouped: true, Kinds: []string{"ClusterProfile"}})
	if len(byKind) != 1 || byKind[0].ID != g.ID {
		t.Fatalf("Compose(Kinds=[ClusterProfile]) = %+v, want [%s]", byKind, g.ID)
	}

	// Caller who cannot read ClusterProfile degrades cleanly to per-ClusterSummary issues.
	degraded := Compose(p, Filters{
		Grouped: true,
		CanReadClusterScoped: func(kind, group string) bool {
			return !(group == sveltos.ConfigGroup && kind == "ClusterProfile")
		},
	})
	if len(degraded) != 6 {
		t.Fatalf("degraded caller without ClusterProfile read got %d issues, want 6 ClusterSummary issues", len(degraded))
	}
	for _, iss := range degraded {
		if iss.Kind != "ClusterSummary" || iss.Owner.Kind != "" {
			t.Fatalf("degraded issue = %+v, want ClusterSummary with empty Owner", iss)
		}
	}
}

func TestSveltosProfileFailedTargetFoldsWithoutPerTargetFingerprints(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	var matching, failed []any
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("spoke-%d", i)
		ref := map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": name, "uid": "u-" + name}
		matching = append(matching, ref)
		failed = append(failed, map[string]any{"clusterRef": ref, "failureMessage": "webhook denied"})
	}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-1"},
		"status":   map[string]any{"matchingClusters": matching, "failedClusters": failed},
	}}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{cpGVR: {cp}},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false},
	}
	got := Compose(p, Filters{Grouped: true})
	if len(got) != 1 || got[0].Reason != "SveltosProfileFailedTarget" || got[0].Fingerprint != "" {
		t.Fatalf("profile failed targets = %+v, want 1 folded SveltosProfileFailedTarget without fingerprint", got)
	}
	if !strings.Contains(got[0].Message, "4 targets") || len(got[0].AffectedRefs) != 4 {
		t.Fatalf("message=%q affected=%d, want 4 targets", got[0].Message, len(got[0].AffectedRefs))
	}
}

func TestSveltosSeverityAndRetryThreshold(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	mkSum := func(name string, feature map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{"name": name, "namespace": "fleet"},
			"spec":     map[string]any{"clusterNamespace": "fleet", "clusterName": name, "clusterType": "Sveltos"},
			"status":   map[string]any{"featureSummaries": []any{feature}},
		}}
	}
	scDown := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"name": "down-spoke", "namespace": "fleet"},
		"status":   map[string]any{"connectionStatus": "Down", "failureMessage": "dial tcp timeout"},
	}}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			sumGVR: {
				mkSum("retry-1", map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(1), "failureMessage": "transient timeout"}),
				mkSum("retry-2", map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(2), "failureMessage": "transient timeout"}),
				mkSum("retry-3", map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(3), "failureMessage": "sustained timeout"}),
				mkSum("failed-1", map[string]any{"featureID": "Resources", "status": "Failed", "consecutiveFailures": int64(1), "failureMessage": "apply error"}),
				mkSum("nonretriable", map[string]any{"featureID": "Kustomize", "status": "FailedNonRetriable", "failureMessage": "bad manifest"}),
			},
			scGVR: {scDown},
		},
		kinds:      map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary", scGVR: "SveltosCluster"},
		namespaced: map[schema.GroupVersionResource]bool{sumGVR: true, scGVR: true},
	}

	byName := map[string]Issue{}
	for _, iss := range Compose(p, Filters{}) {
		byName[iss.Name] = iss
		if iss.Source != SourceProblem {
			t.Errorf("%s source = %q, want problem", iss.Name, iss.Source)
		}
		if iss.Cause == "" || iss.Action == "" {
			t.Errorf("%s (%s) missing Cause/Action", iss.Name, iss.Reason)
		}
	}
	want := map[string]Severity{
		"retry-1":      SeverityWarning,
		"retry-2":      SeverityWarning,
		"retry-3":      SeverityCritical,
		"failed-1":     SeverityCritical,
		"nonretriable": SeverityCritical,
		"down-spoke":   SeverityCritical,
	}
	for name, sev := range want {
		iss, ok := byName[name]
		if !ok {
			t.Fatalf("missing issue for %s", name)
		}
		if iss.Severity != sev {
			t.Errorf("%s (%s) severity = %q, want %q", name, iss.Reason, iss.Severity, sev)
		}
	}

	// Every live Sveltos reason has a non-empty Cause and Action.
	for _, reason := range []string{
		"SveltosConnectionDown", "SveltosClusterFailure", "SveltosClusterNotReady",
		"SveltosSummaryFailure", "SveltosFeatureFailed", "SveltosReleaseFailed",
		"SveltosHelmConflict", "SveltosDriftDetected",
		"SveltosProfileFailedTarget",
	} {
		cause, action := sveltosCauseAndAction(reason)
		if cause == "" || action == "" {
			t.Errorf("reason %s missing cause (%q) or action (%q)", reason, cause, action)
		}
	}
}

func TestSveltosDeletingSummarySkipped(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	now := metav1.Now()
	deleting := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "apps-sveltos-spoke-a", "namespace": "fleet"},
		"spec":     map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"failureMessage":   "cleanup failed",
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "apply failed"}},
		},
	}}
	deleting.SetDeletionTimestamp(&now)
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{sumGVR: {deleting}},
		kinds:      map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{sumGVR: true},
	}
	if got := Compose(p, Filters{Grouped: true}); len(got) != 0 {
		t.Fatalf("deleting ClusterSummary emitted delivery issues: %+v", got)
	}
}

func TestSveltosProfileFailedTargetProjectsThroughCallerAccess(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	visRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a", "uid": "u-vis"}
	hidRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-b", "name": "aaa-secret", "uid": "u-hid"}

	cpVisibleOnly := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-1"},
		"status": map[string]any{
			"matchingClusters": []any{visRef},
			"failedClusters": []any{
				map[string]any{"clusterRef": visRef, "failureMessage": "visible error"},
			},
		},
	}}
	cpMixed := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-1"},
		"status": map[string]any{
			"matchingClusters": []any{visRef, hidRef},
			"failedClusters": []any{
				map[string]any{"clusterRef": hidRef, "failureMessage": "secret failure detail"},
				map[string]any{"clusterRef": visRef, "failureMessage": "visible error"},
			},
		},
	}}
	cpHiddenOnly := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "hidden-only", "uid": "cp-2"},
		"status": map[string]any{
			"matchingClusters": []any{hidRef},
			"failedClusters": []any{
				map[string]any{"clusterRef": hidRef, "failureMessage": "secret failure detail"},
			},
		},
	}}

	onlyTeamA := func(ref Ref) bool { return ref.Namespace == "" || ref.Namespace == "team-a" }
	composeWith := func(cps ...*unstructured.Unstructured) []Issue {
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{cpGVR: cps},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false},
		}
		return Compose(p, Filters{Grouped: true, CanReadRelated: onlyTeamA})
	}

	base := composeWith(cpVisibleOnly)
	mixed := composeWith(cpMixed, cpHiddenOnly)
	if len(base) != 1 || len(mixed) != 1 {
		t.Fatalf("issues len: base=%d mixed=%d (mixed=%+v)", len(base), len(mixed), mixed)
	}
	if mixed[0].Message != base[0].Message {
		t.Fatalf("hidden failed target changed message:\n base = %q\nmixed = %q", base[0].Message, mixed[0].Message)
	}
	if strings.Contains(mixed[0].Message, "secret-b") || strings.Contains(mixed[0].Message, "aaa-secret") || strings.Contains(mixed[0].Message, "secret failure") {
		t.Fatalf("message leaked hidden failed target: %q", mixed[0].Message)
	}
	if len(mixed[0].AffectedRefs) != 1 || mixed[0].AffectedRefs[0].Namespace != "team-a" {
		t.Fatalf("affectedRefs = %+v, want only team-a/spoke-a", mixed[0].AffectedRefs)
	}
}
