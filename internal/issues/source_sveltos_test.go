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
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-updating", "name": "spoke-a", "uid": "u-spoke-a"},
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-waiting", "name": "spoke-b", "uid": "u-spoke-b"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "ns-updating", "name": "spoke-a", "uid": "u-spoke-a"},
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
	if halted.Category != "gitops_operation_failed" || halted.Severity != SeverityCritical || halted.Source != SourceProblem ||
		!strings.Contains(halted.Message, "spoke-a") || !strings.Contains(halted.Message, "1 cluster is waiting") {
		t.Fatalf("unexpected halted issue: %+v", halted)
	}
	groupedAll := Compose(p, Filters{Grouped: true, CanReadEvidence: func(EvidenceRead) bool { return true }})
	var sawHalted, sawFailed bool
	for _, iss := range groupedAll {
		if iss.Reason == "SveltosRolloutHalted" {
			sawHalted = true
		}
		if iss.Reason == "SveltosFeatureFailed" {
			sawFailed = true
		}
	}
	if !sawHalted || !sawFailed {
		t.Fatalf("grouped halted rollout should preserve both SveltosRolloutHalted and SveltosFeatureFailed, got %+v", groupedAll)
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

func TestSveltosRolloutHaltedCallerProjectionNoHiddenWaiterWithheld(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "sveltosclusters"}

	mkSC := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "lib.projectsveltos.io/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": name, "namespace": ns},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
	}
	mkFailSummary := func(ns, name, clusterName string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
				"ownerReferences": []any{
					map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "canary-rollout", "uid": "cp-uid"},
				},
			},
			"spec": map[string]any{"clusterNamespace": ns, "clusterName": clusterName, "clusterType": "Sveltos"},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply failed"},
				},
			},
		}}
	}
	mkCP := func(matching []any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "canary-rollout", "uid": "cp-uid"},
			"spec": map[string]any{
				"syncMode":   "Continuous",
				"maxUpdate":  int64(1),
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "default", "name": "v2"}},
			},
			"status": map[string]any{
				"matchingClusters": matching,
				"updatingClusters": map[string]any{
					"clusters": []any{
						map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "canary-a"},
					},
				},
			},
		}}
	}
	canReadVisibleOnly := func(r EvidenceRead) bool {
		return r.Namespace == "" || r.Namespace == "canary" || r.Namespace == "prod"
	}

	// Case A: visible failing wave-holder (canary) + visible waiter (prod) + hidden waiter (private).
	// Must emit visible SveltosRolloutHalted for count=1 (prod only) and withhold 0 issues.
	cpBoth := mkCP([]any{
		map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "canary-a"},
		map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "prod", "name": "prod-a"},
		map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "private", "name": "priv-a"},
	})
	pBoth := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {cpBoth},
				sumGVR: {mkFailSummary("canary", "canary-rollout-sveltos-canary-a", "canary-a")},
				scGVR:  {mkSC("canary", "canary-a"), mkSC("prod", "prod-a"), mkSC("private", "priv-a")},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary", scGVR: "SveltosCluster"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true, scGVR: true},
		},
	}
	withheldBoth := 0
	gotBoth := Compose(pBoth, Filters{
		CanReadEvidence: canReadVisibleOnly,
		OnEvidenceWithheld: func(Issue) {
			withheldBoth++
		},
	})
	if withheldBoth != 0 {
		t.Fatalf("case A withheld=%d, want 0 (hidden private waiter must not withhold visible halt issue)", withheldBoth)
	}
	var haltA *Issue
	for i := range gotBoth {
		if gotBoth[i].Reason == "SveltosRolloutHalted" {
			haltA = &gotBoth[i]
		}
	}
	if haltA == nil {
		t.Fatalf("case A missing visible SveltosRolloutHalted, got %+v", gotBoth)
	}
	if !strings.Contains(haltA.Message, "1 cluster is waiting") || strings.Contains(haltA.Message, "priv-a") {
		t.Fatalf("case A message = %q, want 1 visible waiting cluster without hidden waiter", haltA.Message)
	}

	// Case B: visible failing wave-holder (canary) + ONLY hidden waiter (private).
	// Must emit NO SveltosRolloutHalted and withhold 0 issues (no existence oracle).
	cpHiddenOnly := mkCP([]any{
		map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "canary-a"},
		map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "private", "name": "priv-a"},
	})
	pHiddenOnly := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {cpHiddenOnly},
				sumGVR: {mkFailSummary("canary", "canary-rollout-sveltos-canary-a", "canary-a")},
				scGVR:  {mkSC("canary", "canary-a"), mkSC("private", "priv-a")},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary", scGVR: "SveltosCluster"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true, scGVR: true},
		},
	}
	withheldHidden := 0
	gotHidden := Compose(pHiddenOnly, Filters{
		CanReadEvidence: canReadVisibleOnly,
		OnEvidenceWithheld: func(Issue) {
			withheldHidden++
		},
	})
	if withheldHidden != 0 {
		t.Fatalf("case B withheld=%d, want 0 (hidden-only waiter must not signal withheld.issues)", withheldHidden)
	}
	for _, iss := range gotHidden {
		if iss.Reason == "SveltosRolloutHalted" {
			t.Fatalf("case B emitted SveltosRolloutHalted for hidden-only waiter: %+v", iss)
		}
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
	mkBlockedSummary := func(uid string, createdAge time.Duration, embeddedDeps []any) *unstructured.Unstructured {
		status := map[string]any{
			"dependencies":     "waiting on ClusterProfile base",
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Blocked"}},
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

	// 1. Week-old summary first observed blocked now -> suppressed during 5m grace.
	pOldSummaryFreshBlock := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {depCP, appCP},
				sumGVR: {mkDepSummary(false), mkBlockedSummary("sum-old", 7*24*time.Hour, []any{"base"})},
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

	// 2. Dependency still provisioning, first observed blocked past 5m -> subject-only issue without RequiredReads.
	pPastGrace := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {depCP, appCP},
				sumGVR: {mkDepSummary(false), mkBlockedSummary("sum-past", 6*time.Minute, []any{"base"})},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
		},
		observed: map[types.UID]time.Time{"sum-past": now.Add(-6 * time.Minute)},
	}
	gotPast := Compose(pPastGrace, Filters{CanReadEvidence: func(EvidenceRead) bool { return false }})
	if len(gotPast) != 1 || gotPast[0].Reason != "SveltosTargetBlocked" || gotPast[0].Category != "gitops_sync_failed" {
		t.Fatalf("past-grace subject-only blocked issue = %+v", gotPast)
	}

	// 3. Dependency failed, observed blocked younger than 5m -> immediate issue for authorized caller, withheld for unauthorized caller.
	pDepFailedYoung := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {depCP, appCP},
				sumGVR: {mkDepSummary(true), mkBlockedSummary("sum-young", 10*time.Second, []any{"base"})},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
		},
		observed: map[types.UID]time.Time{"sum-young": now.Add(-10 * time.Second)},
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

	// 4. Dependency failed, observed blocked past 5m -> degrades to subject-only for caller lacking clusterprofiles read.
	pDepFailedOld := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {depCP, appCP},
				sumGVR: {mkDepSummary(true), mkBlockedSummary("sum-old-fail", 6*time.Minute, []any{"base"})},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
		},
		observed: map[types.UID]time.Time{"sum-old-fail": now.Add(-6 * time.Minute)},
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
	sumStaged := mkBlockedSummary("sum-staged", 24*time.Hour, []any{"base-v1"})
	_ = unstructured.SetNestedField(sumStaged.Object, "waiting on ClusterProfile base-v1", "status", "dependencies")

	pStaged := &sveltosSyncTestProvider{
		fakeProvider: &fakeProvider{
			dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
				cpGVR:  {baseV1CP, baseV2CP, appStagedCP},
				sumGVR: {sumV1, sumV2, sumStaged},
			},
			kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", sumGVR: "ClusterSummary"},
			namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, sumGVR: true},
		},
		observed: map[types.UID]time.Time{"sum-staged": now.Add(-30 * time.Second)},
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
		"SveltosHelmConflict", "SveltosDriftDetected", "SveltosTargetBlocked",
		"SveltosProfileFailedTarget", "SveltosRolloutHalted",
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

func TestSveltosConnectionDownFoldsDeliveryFailures(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "baseline", "uid": "cp-baseline"},
	}}
	scDown := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"name": "spoke-down", "namespace": "fleet"},
		"status":   map[string]any{"connectionStatus": "Down", "failureMessage": "kubeconfig expired"},
	}}
	mkFailSum := func(clusterName string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "baseline-sveltos-" + clusterName, "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "baseline", "uid": "cp-baseline",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": clusterName, "clusterType": "Sveltos"},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "context deadline exceeded"}},
			},
		}}
	}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR:  {cp},
			scGVR:  {scDown},
			sumGVR: {mkFailSum("spoke-down"), mkFailSum("spoke-ok")},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", scGVR: "SveltosCluster", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, scGVR: true, sumGVR: true},
	}

	got := Compose(p, Filters{Grouped: true})
	if len(got) != 2 {
		t.Fatalf("expected 2 grouped issues (SveltosConnectionDown + 1 profile failure for spoke-ok), got %d: %+v", len(got), got)
	}
	byReason := map[string]Issue{}
	for _, iss := range got {
		byReason[iss.Reason] = iss
	}
	connDown := byReason["SveltosConnectionDown"]
	if connDown.Severity != SeverityCritical {
		t.Fatalf("SveltosConnectionDown severity = %q, want Critical", connDown.Severity)
	}
	wantProfile := Ref{Group: sveltos.ConfigGroup, Kind: "ClusterProfile", Name: "baseline"}
	wantSummary := Ref{Group: sveltos.ConfigGroup, Kind: "ClusterSummary", Namespace: "fleet", Name: "baseline-sveltos-spoke-down"}
	if !slices.Contains(connDown.AffectedRefs, wantProfile) || !slices.Contains(connDown.AffectedRefs, wantSummary) {
		t.Fatalf("SveltosConnectionDown AffectedRefs = %+v, want both %+v and %+v", connDown.AffectedRefs, wantProfile, wantSummary)
	}
	if connDown.DiagnosticContext == nil || len(connDown.DiagnosticContext.Facts) != 1 ||
		len(connDown.DiagnosticContext.Facts[0].Refs) != 1 || connDown.DiagnosticContext.Facts[0].Refs[0] != wantProfile {
		t.Fatalf("SveltosConnectionDown fact = %+v, want single profile link %+v", connDown.DiagnosticContext, wantProfile)
	}
	profFail := byReason["SveltosFeatureFailed"]
	if profFail.Kind != "ClusterProfile" || profFail.Count != 1 || len(profFail.Members) != 1 || profFail.Members[0].Name != "baseline-sveltos-spoke-ok" {
		t.Fatalf("remaining profile failure = %+v, want only spoke-ok", profFail)
	}

	// RelatedIssues on the folded ClusterSummary still surfaces SveltosConnectionDown.
	summaryRelated := RelatedIssues(p, RelatedIssueOptions{
		CanReadRelated: func(Ref) bool { return true },
	}, sveltos.ConfigGroup, "ClusterSummary", "fleet", "baseline-sveltos-spoke-down")
	if len(summaryRelated) != 1 || summaryRelated[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("RelatedIssues(folded ClusterSummary) = %+v, want SveltosConnectionDown", summaryRelated)
	}

	// If the caller cannot read SveltosCluster, SveltosConnectionDown is hidden and must NOT suppress spoke-down's delivery failure.
	noClusterAccess := Compose(p, Filters{
		Grouped: true,
		CanReadSubject: func(ref Ref) bool {
			return !(ref.Group == sveltos.ClusterGroup && ref.Kind == "SveltosCluster")
		},
	})
	if len(noClusterAccess) != 1 || noClusterAccess[0].Reason != "SveltosFeatureFailed" || noClusterAccess[0].Count != 2 {
		t.Fatalf("caller without SveltosCluster read = %+v, want both delivery failures visible", noClusterAccess)
	}
}

func TestSveltosConnectionDownPreservesIndependentFailures(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	scDown := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"name": "spoke-down", "namespace": "fleet"},
		"status":   map[string]any{"connectionStatus": "Down", "failureMessage": "dial tcp 10.0.0.1:6443: i/o timeout"},
	}}
	mkSum := func(profName string, status map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": profName + "-sveltos-spoke-down", "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": profName, "uid": "cp-" + profName,
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-down", "clusterType": "Sveltos"},
			"status": status,
		}}
	}
	mkCP := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": name, "uid": "cp-" + name},
		}}
	}

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			cpGVR: {mkCP("values-err"), mkCP("template-err"), mkCP("conflict-err"), mkCP("not-ready"), mkCP("agent-down"), mkCP("conn-refused")},
			scGVR: {scDown},
			sumGVR: {
				mkSum("values-err", map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "values don't meet the specifications of the schema(s)"}},
				}),
				mkSum("template-err", map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "FailedNonRetriable", "failureMessage": "template: manifest:1: function \"bad\" not defined"}},
				}),
				mkSum("conflict-err", map[string]any{
					"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "app", "releaseName": "nginx", "status": "Conflict", "conflictMessage": "managed by other-profile"}},
				}),
				mkSum("not-ready", map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "cluster is not ready"}},
				}),
				mkSum("agent-down", map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "agent in managed cluster is not healthy."}},
				}),
				mkSum("conn-refused", map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Kustomize", "status": "Failed", "failureMessage": "Kubernetes cluster unreachable: dial tcp 10.0.0.1:6443: connect: connection refused"}},
				}),
			},
		},
		kinds:      map[schema.GroupVersionResource]string{cpGVR: "ClusterProfile", scGVR: "SveltosCluster", sumGVR: "ClusterSummary"},
		namespaced: map[schema.GroupVersionResource]bool{cpGVR: false, scGVR: true, sumGVR: true},
	}

	got := Compose(p, Filters{Grouped: true})
	bySubject := map[string]Issue{}
	for _, iss := range got {
		bySubject[iss.Kind+"/"+iss.Name] = iss
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 issues (SveltosConnectionDown + 3 independent failures), got %d: %+v", len(got), got)
	}
	for _, wantKept := range []string{"ClusterProfile/values-err", "ClusterProfile/template-err", "ClusterProfile/conflict-err"} {
		if _, ok := bySubject[wantKept]; !ok {
			t.Errorf("independent failure %s was wrongly folded under SveltosConnectionDown; got %+v", wantKept, got)
		}
	}
	for _, wantFolded := range []string{"ClusterProfile/not-ready", "ClusterProfile/agent-down", "ClusterProfile/conn-refused"} {
		if _, ok := bySubject[wantFolded]; ok {
			t.Errorf("connectivity failure %s was not folded under SveltosConnectionDown", wantFolded)
		}
	}
	connDown := bySubject["SveltosCluster/spoke-down"]
	for _, foldedName := range []string{"not-ready", "agent-down", "conn-refused"} {
		sumRef := Ref{Group: sveltos.ConfigGroup, Kind: "ClusterSummary", Namespace: "fleet", Name: foldedName + "-sveltos-spoke-down"}
		if !slices.Contains(connDown.AffectedRefs, sumRef) {
			t.Errorf("SveltosConnectionDown missing folded ClusterSummary ref %+v in AffectedRefs %+v", sumRef, connDown.AffectedRefs)
		}
	}
}

func TestSveltosBlockedTrackerPurgedOnlyOnClusterWidePass(t *testing.T) {
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	purged := 0
	p := &sveltosPurgeTestProvider{
		sveltosSyncTestProvider: &sveltosSyncTestProvider{
			fakeProvider: &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{sumGVR: {}},
				kinds:      map[schema.GroupVersionResource]string{sumGVR: "ClusterSummary"},
				namespaced: map[schema.GroupVersionResource]bool{sumGVR: true},
			},
		},
		onPurge: func(time.Time) { purged++ },
	}
	Compose(p, Filters{Namespaces: []string{"fleet"}})
	if purged != 0 {
		t.Fatalf("namespace-scoped pass purged blocked tracker %d times, want 0", purged)
	}
	Compose(p, Filters{})
	if purged != 1 {
		t.Fatalf("cluster-wide pass purged blocked tracker %d times, want 1", purged)
	}
}

type sveltosPurgeTestProvider struct {
	*sveltosSyncTestProvider
	onPurge func(time.Time)
}

func (p *sveltosPurgeTestProvider) PurgeSveltosBlocked(now time.Time) {
	if p.onPurge != nil {
		p.onPurge(now)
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
