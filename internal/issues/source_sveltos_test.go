package issues

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

type sveltosSyncTestProvider struct {
	*fakeProvider
	unsynced map[string]bool
	observed map[types.UID]time.Time
}

func (p *sveltosSyncTestProvider) DynamicNamespaceSynced(gvr schema.GroupVersionResource, ns string) bool {
	if p.unsynced == nil {
		return true
	}
	return !p.unsynced[gvr.Resource+"/"+ns]
}

func (p *sveltosSyncTestProvider) ObserveSveltosBlocked(uid types.UID, blocked bool, now time.Time) time.Time {
	if p.observed == nil {
		p.observed = map[types.UID]time.Time{}
	}
	if !blocked {
		delete(p.observed, uid)
		return time.Time{}
	}
	if ts, ok := p.observed[uid]; ok {
		return ts
	}
	p.observed[uid] = now
	return now
}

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
		conflict.Category != "gitops_sync_failed" || conflict.Severity != SeverityCritical {
		t.Fatalf("conflict = %q (%s, %s)", conflict.Message, conflict.Category, conflict.Severity)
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
		preview.Category != "gitops_resource_warning" || preview.Severity != SeverityWarning {
		t.Fatalf("dry-run conflict = %q (%s, %s)", preview.Message, preview.Category, preview.Severity)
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

func TestSveltosRolloutHaltedIssueAndRequiredReads(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "sveltosclusters"}

	mkSC := func(ns, name string, ready, paused bool) *unstructured.Unstructured {
		status := map[string]any{"ready": ready, "connectionStatus": "Healthy"}
		if !ready {
			status["connectionStatus"] = "Down"
		}
		spec := map[string]any{}
		if paused {
			spec["paused"] = true
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": ns, "name": name, "uid": "u-" + name},
			"spec":     spec,
			"status":   status,
		}}
	}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "canary-config", "uid": "cp-canary"},
		"spec": map[string]any{
			"syncMode":   "Continuous",
			"maxUpdate":  int64(1),
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "default", "name": "v2"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-updating", "name": "spoke-a", "uid": "u-a"},
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-waiting", "name": "spoke-b", "uid": "u-b"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-updating", "name": "spoke-a", "uid": "u-a"},
				},
			},
		},
	}}
	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "canary-config-sveltos-spoke-a", "namespace": "ns-updating",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "canary-config", "uid": "cp-canary",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "ns-updating", "clusterName": "spoke-a", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":   "Continuous",
				"maxUpdate":  int64(1),
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "default", "name": "v2"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "health check failed"},
			},
		},
	}}

	makeProvider := func(scB *unstructured.Unstructured, unsynced map[string]bool) *sveltosSyncTestProvider {
		return &sveltosSyncTestProvider{
			fakeProvider: &fakeProvider{
				dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
					cpGVR:  {cp},
					sumGVR: {sumA},
					scGVR:  {mkSC("ns-updating", "spoke-a", true, false), scB},
				},
				kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary", scGVR: "SveltosCluster"},
				namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true, scGVR: true},
			},
			unsynced: unsynced,
		}
	}

	p := makeProvider(mkSC("ns-waiting", "spoke-b", true, false), nil)

	// Authorized for both updating and waiting namespaces -> SveltosRolloutHalted emitted immediately.
	all := Compose(p, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }})
	var halted *Issue
	for i := range all {
		if all[i].Reason == "SveltosRolloutHalted" {
			halted = &all[i]
			break
		}
	}
	if halted == nil {
		t.Fatalf("expected SveltosRolloutHalted, got %+v", all)
	}
	if halted.Category != "gitops_operation_failed" || !strings.Contains(halted.Message, "spoke-a") || !strings.Contains(halted.Message, "1 cluster is waiting") {
		t.Fatalf("unexpected halted issue: %+v", halted)
	}

	// Caller denied ClusterSummaries in the updating namespace -> withheld.
	deniedUpdating := Compose(p, Filters{
		CanReadEvidence: func(r EvidenceRead) bool {
			return !(r.Resource == "clustersummaries" && r.Namespace == "ns-updating")
		},
	})
	for _, iss := range deniedUpdating {
		if iss.Reason == "SveltosRolloutHalted" {
			t.Fatalf("SveltosRolloutHalted leaked without updating namespace read: %+v", iss)
		}
	}

	// Caller denied ClusterSummaries in the waiting namespace -> withheld.
	deniedWaiting := Compose(p, Filters{
		CanReadEvidence: func(r EvidenceRead) bool {
			return !(r.Resource == "clustersummaries" && r.Namespace == "ns-waiting")
		},
	})
	for _, iss := range deniedWaiting {
		if iss.Reason == "SveltosRolloutHalted" {
			t.Fatalf("SveltosRolloutHalted leaked without waiting namespace read: %+v", iss)
		}
	}

	// Caller allowed ClusterSummaries in both namespaces, but DENIED SveltosCluster registration in ns-waiting -> withheld.
	deniedWaitingReg := Compose(p, Filters{
		CanReadEvidence: func(r EvidenceRead) bool {
			return !(r.Group == sveltos.ClusterGroup && r.Resource == "sveltosclusters" && r.Namespace == "ns-waiting")
		},
	})
	for _, iss := range deniedWaitingReg {
		if iss.Reason == "SveltosRolloutHalted" {
			t.Fatalf("SveltosRolloutHalted leaked without waiting registration read: %+v", iss)
		}
	}

	// CAPI Cluster waiting target adds cluster.x-k8s.io/clusters to RequiredReads.
	t.Run("CAPI waiting target requires clusters read", func(t *testing.T) {
		capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta2", Resource: "clusters"}
		capiCP := cp.DeepCopy()
		_ = unstructured.SetNestedSlice(capiCP.Object, []any{
			map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "ns-updating", "name": "capi-a"},
			map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "ns-waiting", "name": "capi-b"},
		}, "status", "matchingClusters")
		_ = unstructured.SetNestedSlice(capiCP.Object, []any{
			map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "ns-updating", "name": "capi-a"},
		}, "status", "updatingClusters", "clusters")
		capiSumA := sumA.DeepCopy()
		_ = unstructured.SetNestedField(capiSumA.Object, "capi-a", "spec", "clusterName")
		_ = unstructured.SetNestedField(capiSumA.Object, "Capi", "spec", "clusterType")
		mkCAPI := func(ns, name string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster",
				"metadata": map[string]any{"namespace": ns, "name": name},
				"status":   map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}},
			}}
		}
		pc := &sveltosSyncTestProvider{
			fakeProvider: &fakeProvider{
				dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
					cpGVR:   {capiCP},
					sumGVR:  {capiSumA},
					capiGVR: {mkCAPI("ns-updating", "capi-a"), mkCAPI("ns-waiting", "capi-b")},
				},
				kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary", capiGVR: "Cluster"},
				namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true, capiGVR: true},
			},
		}
		gotAll := Compose(pc, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }})
		found := false
		for _, iss := range gotAll {
			if iss.Reason == "SveltosRolloutHalted" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected SveltosRolloutHalted for CAPI waiting target, got %+v", gotAll)
		}
		deniedCAPIReg := Compose(pc, Filters{
			CanReadEvidence: func(r EvidenceRead) bool {
				return !(r.Group == sveltos.CAPIGroup && r.Resource == "clusters" && r.Namespace == "ns-waiting")
			},
		})
		for _, iss := range deniedCAPIReg {
			if iss.Reason == "SveltosRolloutHalted" {
				t.Fatalf("SveltosRolloutHalted leaked without CAPI cluster registration read: %+v", iss)
			}
		}
	})

	// Unsynced waiting summary namespace must NOT emit SveltosRolloutHalted even when caller has permission.
	pUnsynced := makeProvider(mkSC("ns-waiting", "spoke-b", true, false), map[string]bool{"clustersummaries/ns-waiting": true})
	for _, iss := range Compose(pUnsynced, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}) {
		if iss.Reason == "SveltosRolloutHalted" {
			t.Fatalf("unsynced waiting namespace emitted false SveltosRolloutHalted: %+v", iss)
		}
	}

	// Paused or unready candidate cluster must NOT emit SveltosRolloutHalted.
	for _, tc := range []struct {
		name string
		scB  *unstructured.Unstructured
	}{
		{"paused candidate", mkSC("ns-waiting", "spoke-b", true, true)},
		{"unready candidate", mkSC("ns-waiting", "spoke-b", false, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pIneligible := makeProvider(tc.scB, nil)
			for _, iss := range Compose(pIneligible, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}) {
				if iss.Reason == "SveltosRolloutHalted" {
					t.Fatalf("%s emitted false SveltosRolloutHalted: %+v", tc.name, iss)
				}
			}
		})
	}
}

func TestSveltosTargetBlockedGraceAndDependencyEvidence(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	now := time.Now().UTC()

	depCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "base", "uid": "cp-base"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "u-a"},
			},
		},
	}}
	appCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-app"},
		"spec":     map[string]any{"dependsOn": []any{"base"}},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "u-a"},
			},
		},
	}}
	mkBlockedSummary := func(uid string, createdAge time.Duration, blockedAge time.Duration, withCond bool, embeddedDeps []any) *unstructured.Unstructured {
		status := map[string]any{
			"dependencies":     "waiting on ClusterProfile base",
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Blocked"}},
		}
		if withCond {
			status["conditions"] = []any{
				map[string]any{
					"type":               "Dependencies",
					"status":             "False",
					"reason":             "Blocked",
					"lastTransitionTime": now.Add(-blockedAge).Format(time.RFC3339),
				},
			}
		}
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "app-sveltos-spoke-a", "namespace": "fleet", "uid": uid,
				"ownerReferences": []any{map[string]any{
					"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-app",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
				"clusterProfileSpec": map[string]any{"dependsOn": embeddedDeps},
			},
			"status": status,
		}}
		u.SetCreationTimestamp(metav1.NewTime(now.Add(-createdAge)))
		return u
	}
	mkDepSummary := func(failed bool) *unstructured.Unstructured {
		status := "Provisioning"
		if failed {
			status = "Failed"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "base-sveltos-spoke-a", "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "base", "uid": "cp-base",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": status}},
			},
		}}
	}

	// 1. Week-old summary with a newly added dependency (no condition timestamp, first observed now) -> suppressed during 5m grace.
	pOldSummaryFreshBlock := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {depCP, appCP},
				sumGVR: {mkDepSummary(false), mkBlockedSummary("sum-old", 7*24*time.Hour, 0, false, []any{"base"})},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
		},
	}
	for _, iss := range Compose(pOldSummaryFreshBlock, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}) {
		if iss.Reason == "SveltosTargetBlocked" {
			t.Fatalf("week-old summary freshly observed blocked should stay silent within grace: %+v", iss)
		}
	}

	// 2. Dependency still provisioning, blocked condition past 5m -> subject-only issue without RequiredReads.
	pPastGrace := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {depCP, appCP},
			sumGVR: {mkDepSummary(false), mkBlockedSummary("sum-past", 6*time.Minute, 6*time.Minute, true, []any{"base"})},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
	}
	gotPast := Compose(pPastGrace, Filters{CanReadEvidence: func(EvidenceRead) bool { return false }})
	if len(gotPast) != 1 || gotPast[0].Reason != "SveltosTargetBlocked" || gotPast[0].Category != "gitops_sync_failed" {
		t.Fatalf("past-grace subject-only blocked issue = %+v", gotPast)
	}

	// 3. Dependency failed, blocked younger than 5m -> immediate issue for authorized caller, withheld for unauthorized caller.
	pDepFailedYoung := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {depCP, appCP},
			sumGVR: {mkDepSummary(true), mkBlockedSummary("sum-young", 10*time.Second, 10*time.Second, true, []any{"base"})},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
	}
	var gotImmediate *Issue
	for _, iss := range Compose(pDepFailedYoung, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}) {
		if iss.Reason == "SveltosTargetBlocked" {
			cpIss := iss
			gotImmediate = &cpIss
		}
	}
	if gotImmediate == nil || !strings.Contains(gotImmediate.Message, "dependency ClusterProfile base is failed") {
		t.Fatalf("expected immediate dependency-failed SveltosTargetBlocked, got %+v", gotImmediate)
	}
	for _, iss := range Compose(pDepFailedYoung, Filters{CanReadEvidence: func(r EvidenceRead) bool { return r.Resource != "clusterprofiles" }}) {
		if iss.Reason == "SveltosTargetBlocked" {
			t.Fatalf("young dependency-failed issue leaked without clusterprofiles read: %+v", iss)
		}
	}

	// 4. Dependency failed, blocked past 5m -> degrades to subject-only for caller lacking clusterprofiles read.
	pDepFailedOld := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {depCP, appCP},
			sumGVR: {mkDepSummary(true), mkBlockedSummary("sum-old-fail", 6*time.Minute, 6*time.Minute, true, []any{"base"})},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
	}
	var gotDegraded *Issue
	for _, iss := range Compose(pDepFailedOld, Filters{CanReadEvidence: func(r EvidenceRead) bool { return r.Resource != "clusterprofiles" }}) {
		if iss.Reason == "SveltosTargetBlocked" {
			cpIss := iss
			gotDegraded = &cpIss
		}
	}
	if gotDegraded == nil || strings.Contains(gotDegraded.Message, "is failed") {
		t.Fatalf("past-grace denied caller should get degraded subject-only message, got %+v", gotDegraded)
	}

	// 5. Staged update: current profile depends on failing base-v2 while summary still embeds base-v1 (provisioning) -> no immediate blame of base-v2.
	baseV1CP := depCP.DeepCopy()
	baseV1CP.SetName("base-v1")
	baseV1CP.SetUID("cp-base-v1")
	baseV2CP := depCP.DeepCopy()
	baseV2CP.SetName("base-v2")
	baseV2CP.SetUID("cp-base-v2")
	appStagedCP := appCP.DeepCopy()
	_ = unstructured.SetNestedStringSlice(appStagedCP.Object, []string{"base-v2"}, "spec", "dependsOn")

	sumV1 := mkDepSummary(false)
	sumV1.SetName("base-v1-sveltos-spoke-a")
	sumV1.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "config.projectsveltos.io/v1beta1", Kind: "ClusterProfile", Name: "base-v1", UID: "cp-base-v1"}})
	sumV2 := mkDepSummary(true)
	sumV2.SetName("base-v2-sveltos-spoke-a")
	sumV2.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "config.projectsveltos.io/v1beta1", Kind: "ClusterProfile", Name: "base-v2", UID: "cp-base-v2"}})
	sumStaged := mkBlockedSummary("sum-staged", 24*time.Hour, 30*time.Second, true, []any{"base-v1"})
	_ = unstructured.SetNestedField(sumStaged.Object, "waiting on ClusterProfile base-v1", "status", "dependencies")

	pStaged := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {baseV1CP, baseV2CP, appStagedCP},
			sumGVR: {sumV1, sumV2, sumStaged},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
	}
	for _, iss := range Compose(pStaged, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}) {
		if iss.Reason == "SveltosTargetBlocked" {
			t.Fatalf("staged update wrongly fired or blamed current profile dep base-v2: %+v", iss)
		}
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
					"status":          "Provisioned",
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
	if len(got) != 1 || got[0].Reason != "SveltosDriftDetected" || got[0].Category != "gitops_sync_failed" {
		t.Fatalf("drift issue = %+v, want SveltosDriftDetected (gitops_sync_failed)", got)
	}
}

func TestSveltosPlanConflictIssueViaCompose(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}

	mkCP := func(syncMode string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "guardrails-next", "uid": "cp-gn"},
			"spec":     map[string]any{"syncMode": syncMode},
		}}
	}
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

	mkProvider := func(cp *unstructured.Unstructured, reps ...*unstructured.Unstructured) *fakeProvider {
		dyn := map[schema.GroupVersionResource][]*unstructured.Unstructured{sumGVR: {drySum}}
		kinds := map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary"}
		ns := map[schema.GroupVersionResource]bool{sumGVR: true}
		if cp != nil {
			dyn[cpGVR] = []*unstructured.Unstructured{cp}
			kinds[cpGVR] = "ClusterProfile"
			ns[cpGVR] = false
		}
		if len(reps) > 0 {
			dyn[repGVR] = reps
			kinds[repGVR] = "ClusterReport"
			ns[repGVR] = true
		}
		return &fakeProvider{dynamic: dyn, kinds: kinds, namespaced: ns}
	}

	pWatched := mkProvider(mkCP("DryRun"), conflictRep)

	// Summary + owner profile reader without direct clusterreports grant sees SveltosWouldConflict.
	gotSummaryOnly := Compose(pWatched, Filters{CanReadEvidence: func(r EvidenceRead) bool {
		if r.Group != sveltos.ConfigGroup || r.Verb != "list" || !r.Exact {
			return false
		}
		return (r.Resource == "clustersummaries" && r.Namespace == "fleet") ||
			(r.Resource == "clusterprofiles" && r.Namespace == "")
	}})
	if len(gotSummaryOnly) != 1 || gotSummaryOnly[0].Reason != "SveltosWouldConflict" || gotSummaryOnly[0].Category != "gitops_resource_warning" || gotSummaryOnly[0].Severity != SeverityWarning {
		t.Fatalf("summary+profile reader issue = %+v, want SveltosWouldConflict (warning, gitops_resource_warning)", gotSummaryOnly)
	}
	if !strings.Contains(gotSummaryOnly[0].Message, "ConfigMap platform-guardrails/guardrails would conflict with another profile") {
		t.Fatalf("plan conflict message = %q", gotSummaryOnly[0].Message)
	}

	// Summary reader without owner ClusterProfile access does not see SveltosWouldConflict.
	gotNoOwnerProfile := Compose(pWatched, Filters{CanReadEvidence: func(r EvidenceRead) bool {
		return r.Group == sveltos.ConfigGroup && r.Resource == "clustersummaries" && r.Namespace == "fleet" && r.Verb == "list" && r.Exact
	}})
	if len(gotNoOwnerProfile) != 0 {
		t.Fatalf("caller without owner ClusterProfile access saw finding: %+v", gotNoOwnerProfile)
	}

	// Namespaced Profile owner requires profiles list in the summary's namespace.
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile",
		"metadata": map[string]any{"name": "team-guardrails", "namespace": "fleet", "uid": "p-tg"},
		"spec":     map[string]any{"syncMode": "DryRun"},
	}}
	profSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"name": "p--team-guardrails-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile", "name": "team-guardrails", "uid": "p-tg",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
		},
		"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}},
	}}
	profRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{
			"name": "p--team-guardrails--sveltos--spoke-a", "namespace": "fleet",
			"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "Profile", "name": "team-guardrails", "uid": "p-tg",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Conflict",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "guardrails"},
				},
			},
		},
	}}
	pNamespaced := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			profGVR: {prof},
			sumGVR:  {profSum},
			repGVR:  {profRep},
		},
		kinds:      map[schema.GroupVersionResource]string{profGVR: "Profile", sumGVR: "ClusterSummary", repGVR: "ClusterReport"},
		namespaced: map[schema.GroupVersionResource]bool{profGVR: true, sumGVR: true, repGVR: true},
	}
	if got := Compose(pNamespaced, Filters{CanReadEvidence: func(r EvidenceRead) bool {
		return r.Group == sveltos.ConfigGroup && r.Resource == "clustersummaries" && r.Namespace == "fleet" && r.Verb == "list" && r.Exact
	}}); len(got) != 0 {
		t.Fatalf("caller without owner Profile access saw finding: %+v", got)
	}
	if got := Compose(pNamespaced, Filters{CanReadEvidence: func(r EvidenceRead) bool {
		if r.Group != sveltos.ConfigGroup || r.Namespace != "fleet" || r.Verb != "list" || !r.Exact {
			return false
		}
		return r.Resource == "clustersummaries" || r.Resource == "profiles"
	}}); len(got) != 1 || got[0].Reason != "SveltosWouldConflict" {
		t.Fatalf("summary+Profile reader issue = %+v, want SveltosWouldConflict", got)
	}

	// Caller without clustersummaries (neither clustersummaries nor clusterreports) does not see the issue.
	gotDenied := Compose(pWatched, Filters{CanReadEvidence: func(EvidenceRead) bool { return false }})
	if len(gotDenied) != 0 {
		t.Fatalf("caller without summary or report access leaked finding: %+v", gotDenied)
	}

	// Mode mismatch (profile switched to Continuous while summary still DryRun) -> no conflict.
	pMismatch := mkProvider(mkCP("Continuous"), conflictRep)
	if got := Compose(pMismatch, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 0 {
		t.Fatalf("mode mismatch emitted finding: %+v", got)
	}

	// Missing owning profile in cache -> skip finding.
	pNoProfile := mkProvider(nil, conflictRep)
	if got := Compose(pNoProfile, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 0 {
		t.Fatalf("missing profile emitted finding: %+v", got)
	}

	// Stale report (profile spec edited relative to summary) -> no conflict.
	cpEdited := mkCP("DryRun")
	_ = unstructured.SetNestedSlice(cpEdited.Object, []any{map[string]any{"kind": "ConfigMap", "name": "new-policy"}}, "spec", "policyRefs")
	pStale := mkProvider(cpEdited, conflictRep)
	if got := Compose(pStale, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 0 {
		t.Fatalf("stale report emitted finding: %+v", got)
	}

	// When ClusterReport is not watched, keeps no finding.
	pUnwatched := mkProvider(mkCP("DryRun"))
	if got := Compose(pUnwatched, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 0 {
		t.Fatalf("unwatched ClusterReport emitted finding: %+v", got)
	}

	// When provider can discover ClusterReport (cold informer), Compose lists it to kick off the watch
	// and skips while unsynced, then emits once synced.
	pCold := &sveltosReportWarmupTestProvider{
		sveltosSyncTestProvider: &sveltosSyncTestProvider{
			fakeProvider: mkProvider(mkCP("DryRun")),
			unsynced:     map[string]bool{"clusterreports/fleet": true},
		},
		repGVR: repGVR,
		reps:   []*unstructured.Unstructured{conflictRep},
	}
	if got := Compose(pCold, Filters{CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 0 {
		t.Fatalf("unsynced cold ClusterReport emitted finding: %+v", got)
	}
	if pCold.listedReports != 1 {
		t.Fatalf("expected cold ClusterReport list to kick off watch once, got %d", pCold.listedReports)
	}
	// While ClusterReport is unsynced, RelatedIssues records ClusterReport as unchecked for the dry-run summary.
	var unsyncedGaps []issuesapi.UncheckedSource
	RelatedIssues(pCold, RelatedIssueOptions{
		Namespaces:      []string{"fleet"},
		CanReadEvidence: func(EvidenceRead) bool { return true },
		OnUnchecked:     func(g []issuesapi.UncheckedSource) { unsyncedGaps = g },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "guardrails-next-sveltos-spoke-a")
	if len(unsyncedGaps) != 1 || unsyncedGaps[0].Source != issuesapi.UncheckedSourceCustomResources ||
		unsyncedGaps[0].Reason != issuesapi.UncheckedReasonSyncPending ||
		len(unsyncedGaps[0].Kinds) != 1 || unsyncedGaps[0].Kinds[0].Kind != "ClusterReport" {
		t.Fatalf("unsynced cold ClusterReport gaps = %+v, want kind_sync_pending for ClusterReport", unsyncedGaps)
	}
	// Unrelated resource does not inherit the dry-run summary's ClusterReport gap.
	var otherGaps []issuesapi.UncheckedSource
	RelatedIssues(pCold, RelatedIssueOptions{
		Namespaces:      []string{"fleet"},
		CanReadEvidence: func(EvidenceRead) bool { return true },
		OnUnchecked:     func(g []issuesapi.UncheckedSource) { otherGaps = g },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "other-summary")
	if len(otherGaps) != 0 {
		t.Fatalf("unrelated resource got ClusterReport gaps = %+v, want none", otherGaps)
	}

	pCold.unsynced["clusterreports/fleet"] = false
	var syncedGaps []issuesapi.UncheckedSource
	if got := RelatedIssues(pCold, RelatedIssueOptions{
		Namespaces:      []string{"fleet"},
		CanReadEvidence: func(EvidenceRead) bool { return true },
		OnUnchecked:     func(g []issuesapi.UncheckedSource) { syncedGaps = g },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "guardrails-next-sveltos-spoke-a"); len(got) != 1 || got[0].Reason != "SveltosWouldConflict" || len(syncedGaps) != 0 {
		t.Fatalf("synced ClusterReport after warmup = issues:%+v gaps:%+v, want SveltosWouldConflict and no gaps", got, syncedGaps)
	}

	// When Radar's ClusterReport list is denied (Forbidden), RelatedIssues records collector_access_denied for ClusterReport.
	pDenied := &sveltosReportWarmupTestProvider{
		sveltosSyncTestProvider: &sveltosSyncTestProvider{
			fakeProvider: mkProvider(mkCP("DryRun")),
			unsynced:     map[string]bool{"clusterreports/fleet": true},
		},
		repGVR: repGVR,
		repErr: apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterreports"}, "", nil),
	}
	var deniedGaps []issuesapi.UncheckedSource
	if got := RelatedIssues(pDenied, RelatedIssueOptions{
		Namespaces:      []string{"fleet"},
		CanReadEvidence: func(EvidenceRead) bool { return true },
		OnUnchecked:     func(g []issuesapi.UncheckedSource) { deniedGaps = g },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "guardrails-next-sveltos-spoke-a"); len(got) != 0 {
		t.Fatalf("denied ClusterReport emitted issues = %+v, want none", got)
	}
	if len(deniedGaps) != 1 || deniedGaps[0].Source != issuesapi.UncheckedSourceCustomResources ||
		deniedGaps[0].Reason != issuesapi.UncheckedReasonCollectorAccessDenied ||
		len(deniedGaps[0].Kinds) != 1 || deniedGaps[0].Kinds[0].Kind != "ClusterReport" {
		t.Fatalf("denied ClusterReport gaps = %+v, want collector_access_denied for ClusterReport", deniedGaps)
	}

	// Owner profile and summary are both DryRun, but their specs differ and ClusterReport is unavailable:
	// no SveltosWouldConflict and no ClusterReport unchecked entry.
	pStaleUnavailable := &sveltosReportWarmupTestProvider{
		sveltosSyncTestProvider: &sveltosSyncTestProvider{
			fakeProvider: mkProvider(cpEdited),
			unsynced:     map[string]bool{"clusterreports/fleet": true},
		},
		repGVR: repGVR,
		repErr: apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterreports"}, "", nil),
	}
	var staleUnavailableGaps []issuesapi.UncheckedSource
	if got := RelatedIssues(pStaleUnavailable, RelatedIssueOptions{
		Namespaces:      []string{"fleet"},
		CanReadEvidence: func(EvidenceRead) bool { return true },
		OnUnchecked:     func(g []issuesapi.UncheckedSource) { staleUnavailableGaps = g },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "guardrails-next-sveltos-spoke-a"); len(got) != 0 {
		t.Fatalf("spec-mismatched DryRun with unavailable ClusterReport emitted issues = %+v, want none", got)
	}
	if len(staleUnavailableGaps) != 0 {
		t.Fatalf("spec-mismatched DryRun with unavailable ClusterReport emitted gaps = %+v, want none", staleUnavailableGaps)
	}
	if pStaleUnavailable.listedReports != 0 {
		t.Fatalf("spec-mismatched DryRun listed ClusterReport %d times, want 0", pStaleUnavailable.listedReports)
	}
}

func TestListSyncedDynamicNSRejectsUnsyncedBeforeListing(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	item := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "s1", "namespace": "fleet"},
	}}
	p := &sveltosListBeforeSyncTestProvider{
		sveltosSyncTestProvider: &sveltosSyncTestProvider{
			fakeProvider: &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{sumGVR: {item}},
				kinds:      map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary"},
				namespaced: map[schema.GroupVersionResource]bool{sumGVR: true},
			},
			unsynced: map[string]bool{"clustersummaries/fleet": true},
		},
	}
	if items, ok := listSyncedDynamicNS(p, sumGVR, "fleet"); ok || len(items) != 0 {
		t.Fatalf("unsynced namespace returned items=%d ok=%v, want nil, false", len(items), ok)
	}
	if p.listCalls != 0 {
		t.Fatalf("listSyncedDynamicNS called ListDynamic %d times for unsynced namespace, want 0", p.listCalls)
	}
	p.unsynced["clustersummaries/fleet"] = false
	if items, ok := listSyncedDynamicNS(p, sumGVR, "fleet"); !ok || len(items) != 1 {
		t.Fatalf("synced namespace returned items=%d ok=%v, want 1, true", len(items), ok)
	}
}

type sveltosListBeforeSyncTestProvider struct {
	*sveltosSyncTestProvider
	listCalls int
}

func (p *sveltosListBeforeSyncTestProvider) ListDynamic(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	p.listCalls++
	// Flip synced to true during ListDynamic to prove sync is checked BEFORE listing.
	p.unsynced[gvr.Resource+"/"+namespace] = false
	return p.fakeProvider.ListDynamic(gvr, namespace)
}

type sveltosReportWarmupTestProvider struct {
	*sveltosSyncTestProvider
	repGVR        schema.GroupVersionResource
	reps          []*unstructured.Unstructured
	repErr        error
	listedReports int
}

func (p *sveltosReportWarmupTestProvider) sveltosClusterReportGVR() (schema.GroupVersionResource, bool) {
	return p.repGVR, true
}

func (p *sveltosReportWarmupTestProvider) ListDynamic(gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if gvr == p.repGVR {
		p.listedReports++
		if p.repErr != nil {
			return nil, p.repErr
		}
		return p.reps, nil
	}
	return p.fakeProvider.ListDynamic(gvr, namespace)
}
