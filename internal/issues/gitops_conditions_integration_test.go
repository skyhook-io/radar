package issues

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	"github.com/skyhook-io/radar/pkg/gitops/insights"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestGitOpsConditionsFixtureThroughIssues(t *testing.T) {
	defer k8s.ResetTestDynamicState()
	data, err := os.ReadFile("testdata/argo-blocked-autosync.json")
	if err != nil {
		t.Fatal(err)
	}
	app := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &app.Object); err != nil {
		t.Fatal(err)
	}
	original := app.DeepCopy()
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ApplicationList"}, app)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "Application", Namespaced: true, Verbs: []string{"list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	cache := k8s.GetDynamicResourceCache()
	if err := cache.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !cache.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("Application informer did not sync")
	}
	provider := &CacheProvider{dynamic: cache, discovery: k8s.GetResourceDiscovery()}
	problems := provider.DetectGitOpsProblems([]string{app.GetNamespace()})
	for _, problem := range problems {
		if problem.Reason == "RepeatedResourceWarning" && problem.Severity != "info" {
			t.Fatalf("repeated render must be info: %+v", problem)
		}
	}
	p := &fakeProvider{
		gitopsProblems: problems,
		dynamic:        map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {app}},
		kinds:          map[schema.GroupVersionResource]string{gvr: "Application"},
		namespaced:     map[schema.GroupVersionResource]bool{gvr: true},
	}
	initialIDs := map[bool]map[string]string{}
	for _, grouped := range []bool{false, true} {
		initialIDs[grouped] = map[string]string{}
		rows, stats := ComposeWithStats(p, Filters{Limit: NoLimit, Grouped: grouped})
		response := NewListResponse(rows, stats)
		if response.Total != 3 || response.TotalMatched != 3 {
			t.Fatalf("repeated info must not count toward totals: %+v", response)
		}
		warnings, warningStats := ComposeWithStats(p, Filters{Limit: NoLimit, Grouped: grouped, Severities: []Severity{SeverityWarning}})
		if len(warnings) != 2 || warningStats.TotalMatched != 2 {
			t.Fatalf("want only shared/orphaned in warning totals: %+v, %+v", warnings, warningStats)
		}
		if len(rows) != 3 {
			t.Fatalf("grouped=%v: want 3 operational issues, got %+v", grouped, rows)
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if seen[row.Reason] {
				t.Fatalf("duplicate condition row: %+v", row)
			}
			seen[row.Reason] = true
			initialIDs[grouped][row.Reason] = row.ID
			if row.Group != gvr.Group || row.Kind != "Application" || row.Name != app.GetName() || row.Namespace != app.GetNamespace() {
				t.Fatalf("lost Application identity: %+v", row)
			}
			switch row.Reason {
			case "AutoSyncBlockedEmpty":
				if row.Hazard == "" || row.ActionPrimary == "" || row.ActionSecondaryTitle != "If removing all managed resources is intended" || len(row.ActionSecondary) != 2 || row.Action != row.ActionPrimary+" "+strings.Join(row.ActionSecondary, " ") {
					t.Fatalf("lost split or complete guidance: %+v", row)
				}
				wire, err := json.Marshal(response)
				if err != nil || !strings.Contains(string(wire), `"action_primary":`) || !strings.Contains(string(wire), `"action_secondary":`) || !strings.Contains(string(wire), "syncPolicy.automated.allowEmpty: true") {
					t.Fatalf("API/MCP response must include all guidance: %s, %v", wire, err)
				}
				if row.Category != issuesapi.CategoryGitOpsSyncFailed || row.Severity != SeverityCritical || !strings.Contains(row.Action, "a sync with Prune enabled could delete all of them") || row.RemediationKind != "" {
					t.Fatalf("lost safe blocked-auto-sync diagnosis: %+v", row)
				}
			case "SharedResourceWarning", "OrphanedResourceWarning":
				if row.Reason == "SharedResourceWarning" {
					guidance := diagnose.ArgoConditionGuidance(row.Reason, "", []string{"Deployment/web is part of applications argocd/billing and payments"})
					if row.ActionPrimary == "" || row.ActionSecondaryTitle != guidance.ActionSecondaryTitle || len(row.ActionSecondary) != len(guidance.ActionSecondary) || row.Action != row.ActionPrimary+" "+row.ActionSecondaryTitle+": "+strings.Join(row.ActionSecondary, " ")+" "+row.Hazard || row.Hazard == "" {
						t.Fatalf("cluster Issues lost move steps or hazard: %+v", row)
					}
					wire, err := json.Marshal(row)
					if err != nil || !strings.Contains(string(wire), `"hazard":`) {
						t.Fatalf("wire lost hazard: %s, %v", wire, err)
					}
				}
				if row.Category != issuesapi.CategoryGitOpsResourceWarning || row.Severity != SeverityWarning || row.Action == "" {
					t.Fatalf("lost warning: %+v", row)
				}
			default:
				t.Fatalf("unexpected issue: %+v", row)
			}
			t.Logf("grouped=%v: %s %s: %s | %s", grouped, row.Severity, row.Reason, row.Message, row.Action)
		}
	}
	detail := insights.Build(app, nil, nil)
	if len(detail.Issues) != 4 {
		t.Fatalf("detail must retain one condition row each, got %+v", detail.Issues)
	}
	for _, issue := range detail.Issues {
		if issue.Reason == "SharedResourceWarning" && (issue.ActionPrimary == "" || issue.ActionSecondaryTitle != "To move it to this Application" || len(issue.ActionSecondary) != 7 || issue.Action != issue.ActionPrimary+" "+issue.ActionSecondaryTitle+": "+strings.Join(issue.ActionSecondary, " ")) {
			t.Fatalf("detail insights lost ordered move guidance: %+v", issue)
		}
		if issue.Reason == "RepeatedResourceWarning" && issue.Severity != insights.SeverityInfo {
			t.Fatalf("detail must retain repeated as info: %+v", issue)
		}
		if issue.Reason == "AutoSyncBlockedEmpty" && (issue.ActionPrimary == "" || len(issue.ActionSecondary) != 2 || issue.Action != issue.ActionPrimary+" "+strings.Join(issue.ActionSecondary, " ")) {
			t.Fatalf("detail insights lost complete guidance: %+v", issue)
		}
	}
	current, err := client.Resource(gvr).Namespace(app.GetNamespace()).Get(t.Context(), app.GetName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(current.Object, original.Object) {
		t.Fatal("diagnosis must not mutate the Application")
	}
	updated := app.DeepCopy()
	conditions, _, _ := unstructured.NestedSlice(updated.Object, "status", "conditions")
	conditions[3].(map[string]any)["message"] = "Application has 42 orphaned resources"
	conditions[3].(map[string]any)["lastTransitionTime"] = "2026-10-10T00:01:00Z"
	conditions = append(conditions, map[string]any{"type": "SharedResourceWarning", "message": "Service/api is part of applications empty-addons and another-owner", "lastTransitionTime": "2026-10-10T00:01:00Z"})
	_ = unstructured.SetNestedSlice(updated.Object, conditions, "status", "conditions")
	if _, err := client.Resource(gvr).Namespace(app.GetNamespace()).Update(t.Context(), updated, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.gitopsProblems = provider.DetectGitOpsProblems([]string{app.GetNamespace()})
		var observed bool
		for _, d := range p.gitopsProblems {
			if d.Reason == "OrphanedResourceWarning" && strings.Contains(d.Message, "42 orphaned") {
				observed = true
			}
		}
		if observed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("informer did not observe changed warning count")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, grouped := range []bool{false, true} {
		rows := Compose(p, Filters{Limit: NoLimit, Grouped: grouped})
		if len(rows) != 3 {
			t.Fatalf("grouped=%v: warning explosion: %+v", grouped, rows)
		}
		for _, row := range rows {
			if initialIDs[grouped][row.Reason] != row.ID {
				t.Fatalf("grouped=%v: episode ID changed for %s: %s -> %s", grouped, row.Reason, initialIDs[grouped][row.Reason], row.ID)
			}
			if row.Reason == "OrphanedResourceWarning" && row.FirstSeen.Format(time.RFC3339) != "2026-10-10T00:01:00Z" {
				t.Fatalf("changed count must use the new controller transition time: %+v", row)
			}
			if row.Reason == "SharedResourceWarning" && (!strings.Contains(row.Message, "2 resources") || !strings.Contains(row.Message, "another-owner") || row.FirstSeen.Format(time.RFC3339) != "2026-10-09T23:58:00Z") {
				t.Fatalf("aggregate lost evidence: %+v", row)
			}
		}
	}
}

func TestGitOpsFailedOperationAndIndependentConditionThroughIssues(t *testing.T) {
	defer k8s.ResetTestDynamicState()
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "broken", "namespace": "gaps-r3-gitops", "uid": "broken-fixture"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}},
		"status": map[string]any{
			"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": "dial tcp 10.0.0.1:443: connection refused"},
			"conditions":     []any{map[string]any{"type": "SyncError", "message": `namespaces "foo" not found`}},
		},
	}}
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ApplicationList"}, app)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "Application", Namespaced: true, Verbs: []string{"list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	cache := k8s.GetDynamicResourceCache()
	if err := cache.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !cache.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("Application informer did not sync")
	}
	provider := &CacheProvider{dynamic: cache, discovery: k8s.GetResourceDiscovery()}
	p := &fakeProvider{gitopsProblems: provider.DetectGitOpsProblems([]string{app.GetNamespace()})}
	for _, grouped := range []bool{false, true} {
		rows := Compose(p, Filters{Limit: NoLimit, Grouped: grouped})
		if len(rows) != 2 || rows[0].ID == rows[1].ID {
			t.Fatalf("grouped=%v: want two distinct failures, got %+v", grouped, rows)
		}
		seen := map[string]bool{}
		for _, row := range rows {
			seen[row.Reason] = true
			if row.Category != issuesapi.CategoryGitOpsOperationFailed || (row.Action == "" && row.RemediationKind == "") {
				t.Fatalf("grouped=%v: lost category or guidance: %+v", grouped, row)
			}
			switch row.Reason {
			case "OperationFailed":
				if row.Message != "dial tcp 10.0.0.1:443: connection refused" || row.Cause == "" || !strings.Contains(row.Action, "operation details") {
					t.Fatalf("grouped=%v: lost operation diagnosis: %+v", grouped, row)
				}
			case "SyncError":
				if row.Cause == "" || row.RemediationKind != "create-namespace" || row.RemediationTarget != "foo" {
					t.Fatalf("grouped=%v: lost condition diagnosis: %+v", grouped, row)
				}
			default:
				t.Fatalf("grouped=%v: unexpected diagnosis: %+v", grouped, row)
			}
		}
		if !seen["OperationFailed"] || !seen["SyncError"] {
			t.Fatalf("grouped=%v: lost independent diagnosis: %+v", grouped, rows)
		}
	}
}

func TestGitOpsProactiveSyncWindowThroughIssuesRBACAndGrouping(t *testing.T) {
	defer k8s.ResetTestDynamicState()
	now := time.Now().UTC()
	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	projGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "appprojects"}
	src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "billing", "namespace": "argocd", "uid": "uid-win"},
		"spec": map[string]any{
			"project":     "prod",
			"source":      src,
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
			"syncPolicy":  map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}},
		},
		"status": map[string]any{
			"controllerNamespace": "argocd",
			"health":              map[string]any{"status": "Healthy"},
			"sync":                map[string]any{"status": "OutOfSync", "revision": "rev-1", "comparedTo": map[string]any{"source": src}},
			"reconciledAt":        now.Add(-1 * time.Minute).Format(time.RFC3339),
		},
	}}
	// Always-active deny window (every hour for 2h).
	proj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"name": "prod", "namespace": "argocd"},
		"spec": map[string]any{"syncWindows": []any{map[string]any{
			"kind": "deny", "schedule": "0 * * * *", "duration": "2h",
			"applications": []any{"billing"}, "manualSync": false,
			"description": "Secret change freeze",
		}}},
	}}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		appGVR:  "ApplicationList",
		projGVR: "AppProjectList",
	}, app, proj)
	if err := k8s.InitTestDynamicResourceCache(client, []k8s.APIResource{
		{Group: appGVR.Group, Version: appGVR.Version, Name: appGVR.Resource, Kind: "Application", Namespaced: true, Verbs: []string{"list", "watch"}},
		{Group: projGVR.Group, Version: projGVR.Version, Name: projGVR.Resource, Kind: "AppProject", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	cache := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{appGVR, projGVR} {
		if err := cache.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !cache.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("informer %s did not sync", gvr)
		}
	}
	provider := &CacheProvider{dynamic: cache, discovery: k8s.GetResourceDiscovery()}
	p := &fakeProvider{gitopsProblems: provider.DetectGitOpsProblems([]string{"argocd"})}

	for _, grouped := range []bool{false, true} {
		// Caller WITH AppProject get access sees ONLY SyncWindowBlocked (warning), NOT OutOfSync.
		allowed := Compose(p, Filters{
			Limit:           NoLimit,
			Grouped:         grouped,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(allowed) != 1 || allowed[0].Reason != insights.ReasonSyncWindowBlocked || allowed[0].Severity != SeverityWarning {
			t.Fatalf("grouped=%v authorized caller: want single warning SyncWindowBlocked, got %+v", grouped, allowed)
		}
		if !allowed[0].OnsetUnknown {
			t.Fatalf("grouped=%v SyncWindowBlocked must keep OnsetUnknown=true (not inherit drift age): %+v", grouped, allowed[0])
		}

		// Caller WITHOUT AppProject get access sees ONLY baseline OutOfSync, zero leak of window note.
		denied := Compose(p, Filters{
			Limit:   NoLimit,
			Grouped: grouped,
			CanReadEvidence: func(read EvidenceRead) bool {
				return read.Resource != "appprojects"
			},
		})
		if len(denied) != 1 || denied[0].Reason != "OutOfSync" {
			t.Fatalf("grouped=%v restricted caller: want baseline OutOfSync, got %+v", grouped, denied)
		}
		if strings.Contains(denied[0].Message+denied[0].Cause+denied[0].Action, "Secret change freeze") {
			t.Fatalf("grouped=%v restricted caller leaked hidden AppProject description: %+v", grouped, denied[0])
		}
	}

	// 3-tier RBAC parity when argocd-cm is also consulted:
	// Tier 0 (no appprojects) -> baseline OutOfSync only;
	// Tier 1 (appprojects only, no configmaps) -> local-only degraded SyncWindowBlocked (no reopening time / no argocd-cm leak);
	// Tier 2 (appprojects + configmaps) -> full SyncWindowBlocked with verified reopening time.
	appProjRead := EvidenceRead{Group: "argoproj.io", Resource: "appprojects", Namespace: "argocd", Verb: "get", Exact: true}
	cmRead := EvidenceRead{Resource: "configmaps", Namespace: "argocd", Verb: "get", Exact: true}
	threeTier := &fakeProvider{gitopsProblems: []k8s.Detection{
		{
			Kind: "Application", Group: "argoproj.io", Namespace: "argocd", Name: "billing",
			Severity: "high", Reason: "OutOfSync", Message: "auto-synced Application has drifted",
			ExpectedWhenVerified: true,
			RequiredReads:        []EvidenceRead{appProjRead},
			Degraded:             &DegradedFinding{Message: "auto-synced Application has drifted", KeepSubjectOnset: true},
		},
		{
			Kind: "Application", Group: "argoproj.io", Namespace: "argocd", Name: "billing",
			Severity: "warning", Reason: insights.ReasonSyncWindowBlocked, Fingerprint: "argo:sync-window-blocked",
			Message:       "Syncs are blocked by AppProject \"prod\" sync window until 17:00 UTC (2026-06-01).",
			Cause:         "Window note: Local freeze; Global freeze",
			RequiredReads: []EvidenceRead{appProjRead, cmRead},
			Degraded: &DegradedFinding{
				Message:       "Syncs are blocked by AppProject \"prod\" sync window.",
				Cause:         "Window note: Local freeze",
				RequiredReads: []EvidenceRead{appProjRead},
			},
		},
	}}
	for _, grouped := range []bool{false, true} {
		tier0 := Compose(threeTier, Filters{Limit: NoLimit, Grouped: grouped, CanReadEvidence: func(EvidenceRead) bool { return false }})
		if len(tier0) != 1 || tier0[0].Reason != "OutOfSync" {
			t.Fatalf("grouped=%v tier0: want OutOfSync only, got %+v", grouped, tier0)
		}
		tier1 := Compose(threeTier, Filters{Limit: NoLimit, Grouped: grouped, CanReadEvidence: func(r EvidenceRead) bool { return r.Resource == "appprojects" }})
		if len(tier1) != 1 || tier1[0].Reason != insights.ReasonSyncWindowBlocked || strings.Contains(tier1[0].Message, "17:00 UTC") || strings.Contains(tier1[0].Cause, "Global freeze") {
			t.Fatalf("grouped=%v tier1 (appprojects only): want local-only SyncWindowBlocked without reopening time or global leak, got %+v", grouped, tier1)
		}
		tier2 := Compose(threeTier, Filters{Limit: NoLimit, Grouped: grouped, CanReadEvidence: func(EvidenceRead) bool { return true }})
		if len(tier2) != 1 || tier2[0].Reason != insights.ReasonSyncWindowBlocked || !strings.Contains(tier2[0].Message, "17:00 UTC") {
			t.Fatalf("grouped=%v tier2 (full): want full SyncWindowBlocked with reopening time, got %+v", grouped, tier2)
		}
	}
}
