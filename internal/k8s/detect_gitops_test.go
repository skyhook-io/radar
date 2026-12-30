package k8s

import (
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	gitopsinsights "github.com/skyhook-io/radar/pkg/gitops/insights"
)

func argoApp(name, ns, health, sync, phase string, automated bool, conds []any) *unstructured.Unstructured {
	status := map[string]any{}
	if health != "" {
		status["health"] = map[string]any{"status": health}
	}
	if sync != "" {
		status["sync"] = map[string]any{"status": sync}
	}
	if phase != "" {
		status["operationState"] = map[string]any{"phase": phase}
	}
	if conds != nil {
		status["conditions"] = conds
	}
	spec := map[string]any{}
	if automated {
		spec["syncPolicy"] = map[string]any{"automated": map[string]any{}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec":       spec,
		"status":     status,
	}}
}

func fluxKust(name, ns string, suspend bool, generation, observed int64, readyStatus, reason string) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "namespace": ns}
	if generation > 0 {
		meta["generation"] = generation
	}
	status := map[string]any{
		"conditions": []any{
			map[string]any{"type": "Ready", "status": readyStatus, "reason": reason, "message": reason + " detail"},
		},
	}
	if observed > 0 {
		status["observedGeneration"] = observed
	}
	spec := map[string]any{}
	if suspend {
		spec["suspend"] = true
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   meta,
		"spec":       spec,
		"status":     status,
	}}
}

func TestDetectGitOpsProblems(t *testing.T) {
	defer ResetTestDynamicState()

	appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	kustGVR := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}

	comparisonErr := []any{
		map[string]any{"type": "ComparisonError", "message": "rpc error: code = Unknown desc = app path does not exist"},
	}

	objs := []runtime.Object{
		// Argo — should flag.
		argoApp("degraded", "argocd", "Degraded", "Synced", "", true, nil),                      // critical HealthDegraded
		argoApp("missing-auto", "argocd", "Missing", "OutOfSync", "", true, nil),                // high HealthMissing
		argoApp("drift-auto", "argocd", "Healthy", "OutOfSync", "", true, nil),                  // high OutOfSync
		argoApp("comparison", "argocd", "Healthy", "Unknown", "", false, comparisonErr),         // high ComparisonError (even manual)
		argoApp("degraded-and-error", "argocd", "Degraded", "Unknown", "", true, comparisonErr), // critical health and comparison failures
		// Argo — should NOT flag.
		argoApp("missing-manual", "argocd", "Missing", "OutOfSync", "", false, nil), // manual app: expected un-synced
		argoApp("suspended", "argocd", "Suspended", "OutOfSync", "", true, nil),     // intentionally paused
		argoApp("progressing", "argocd", "Progressing", "OutOfSync", "", true, nil), // mid-sync
		argoApp("syncing", "argocd", "Degraded", "OutOfSync", "Running", true, nil), // operation in flight
		argoApp("healthy", "argocd", "Healthy", "Synced", "", true, nil),            // all good
		// Flux — should flag.
		fluxKust("recon-failed", "flux", false, 0, 0, "False", "ReconciliationFailed"),
		fluxKust("artifact-failed", "flux", false, 0, 0, "False", "ArtifactFailed"), // genuine stuck (narrow transient set)
		// Flux — should NOT flag.
		fluxKust("reconciling", "flux", false, 0, 0, "False", "Progressing"),
		fluxKust("suspended", "flux", true, 0, 0, "False", "ReconciliationFailed"),
		fluxKust("stale-gen", "flux", false, 5, 3, "False", "ReconciliationFailed"),
		fluxKust("ready", "flux", false, 0, 0, "True", "ReconciliationSucceeded"),
	}

	scheme := runtime.NewScheme()
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		map[schema.GroupVersionResource]string{
			appGVR:  "ApplicationList",
			kustGVR: "KustomizationList",
		},
		objs...,
	)
	if err := InitTestDynamicResourceCache(dynClient, []APIResource{
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, Verbs: []string{"list", "watch"}},
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Name: "kustomizations", Namespaced: true, Verbs: []string{"list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dynCache := GetDynamicResourceCache()
	discovery := GetResourceDiscovery()
	for _, gvr := range []schema.GroupVersionResource{appGVR, kustGVR} {
		if err := dynCache.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching %s: %v", gvr, err)
		}
		if !dynCache.WaitForSync(gvr, 2*time.Second) {
			t.Fatalf("dynamic cache for %s did not sync", gvr)
		}
	}

	problems := DetectGitOpsProblems(GetResourceCache(), dynCache, discovery, "")

	bySubject := map[string]Detection{}
	for _, p := range problems {
		bySubject[p.Name] = p
	}

	wantFlag := map[string]struct {
		severity, reason string
	}{
		"degraded":           {"critical", "HealthDegraded"},
		"degraded-and-error": {"critical", "HealthDegraded"},
		"missing-auto":       {"critical", "HealthMissing"},   // auto-synced resources gone → critical
		"drift-auto":         {"high", "OutOfSync"},           // drift self-heals → stays warning
		"comparison":         {"critical", "ComparisonError"}, // sync failure → critical
		"recon-failed":       {"critical", "ReconciliationFailed"},
		"artifact-failed":    {"critical", "ArtifactFailed"},
	}
	for name, want := range wantFlag {
		p, ok := bySubject[name]
		if !ok {
			t.Errorf("expected %q to be flagged, but it was not. got=%+v", name, problems)
			continue
		}
		if p.Severity != want.severity || p.Reason != want.reason {
			t.Errorf("%q: got severity=%q reason=%q, want %q/%q", name, p.Severity, p.Reason, want.severity, want.reason)
		}
	}

	var comparisonFound bool
	for _, d := range problems {
		if d.Name == "degraded-and-error" && d.Reason == "ComparisonError" {
			comparisonFound = true
		}
	}
	if !comparisonFound {
		t.Fatal("Degraded must retain the ComparisonError row too")
	}

	// The ComparisonError condition branch must attach its condition-specific
	// action (not leave it empty).
	if c, ok := bySubject["comparison"]; ok && c.Action == "" {
		t.Errorf("ComparisonError problem should carry an Action, got empty")
	}
	if c, ok := bySubject["comparison"]; ok {
		if c.Message != "app path does not exist" {
			t.Errorf("ComparisonError message = %q, want cleaned app path error", c.Message)
		}
		if strings.Contains(c.Message, "rpc error") || strings.Contains(c.Message, "Unknown desc") {
			t.Errorf("ComparisonError message leaked gRPC envelope: %q", c.Message)
		}
	}

	wantSkip := []string{"missing-manual", "suspended", "progressing", "syncing", "healthy", "reconciling", "stale-gen", "ready"}
	// Two Flux objects share the name "suspended"/"ready" semantics but live in
	// different namespaces from Argo ones with similar names; assert by checking
	// no flagged problem carries a skip-name that isn't also a flagged name.
	for _, name := range wantSkip {
		if _, ok := wantFlag[name]; ok {
			continue
		}
		if p, ok := bySubject[name]; ok {
			t.Errorf("%q should NOT be flagged, but got %+v", name, p)
		}
	}
}

func TestDetectFluxProblems_HelmRelease(t *testing.T) {
	now := time.Now()
	hr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       "HelmRelease",
		"metadata":   map[string]any{"name": "hr", "namespace": "flux"},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "InstallFailed", "message": "chart install failed"},
		}},
	}}
	got := detectFluxProblems([]*unstructured.Unstructured{hr}, "HelmRelease", fluxHelmGrp, now)
	if len(got) != 1 || got[0].Kind != "HelmRelease" || got[0].Reason != "InstallFailed" {
		t.Fatalf("want 1 HelmRelease InstallFailed problem, got %+v", got)
	}
	// The reason-specific action must be copied onto the Detection (not just
	// computed and dropped).
	if got[0].Action == "" {
		t.Errorf("Flux problem should carry an Action for reason InstallFailed")
	}
}

// TestDetectArgoAppProblems_OperationFailedOutranksDegraded pins the category
// contract: when an app is BOTH Degraded and has a Failed sync operation, the
// failed apply is the actionable root cause, so the row is OperationFailed
// (gitops_operation_failed) carrying the parsed cause/remediation — NOT
// HealthDegraded with the diagnosis dropped. The degraded health is a
// downstream symptom, surfaced separately as the managed resources' own issues.
func TestDetectArgoAppProblems_OperationFailedOutranksDegraded(t *testing.T) {
	now := time.Now()
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "both", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
		"status": map[string]any{
			"health":         map[string]any{"status": "Degraded"},
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo-x" not found`},
		},
	}}
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
	if len(got) != 1 || got[0].Reason != "OperationFailed" {
		t.Fatalf("a Failed operation must win over Degraded (honest category), got %+v", got)
	}
	if got[0].Cause == "" || got[0].RemediationKind != diagnose.RemediationCreateNamespace {
		t.Errorf("the parsed operation diagnosis must survive: cause=%q remediation=%q", got[0].Cause, got[0].RemediationKind)
	}
}

func TestDetectArgoAppProblems_OperationFailedOutranksProgressing(t *testing.T) {
	now := time.Now()
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "progressing-failed", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
		"status": map[string]any{
			"health":         map[string]any{"status": "Progressing"},
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo-x" not found`},
		},
	}}
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
	if len(got) != 1 || got[0].Reason != "OperationFailed" {
		t.Fatalf("a Failed operation must win over Progressing health, got %+v", got)
	}
	if got[0].Cause == "" || got[0].RemediationKind != diagnose.RemediationCreateNamespace {
		t.Errorf("the parsed operation diagnosis must survive: cause=%q remediation=%q", got[0].Cause, got[0].RemediationKind)
	}
}

func TestDetectArgoAppProblems_EnabledFalseIsManual(t *testing.T) {
	now := time.Now()
	// automated present but enabled:false => manual => Missing/OutOfSync must NOT flag.
	disabled := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "auto-off", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{"enabled": false}}},
		"status":   map[string]any{"health": map[string]any{"status": "Missing"}, "sync": map[string]any{"status": "OutOfSync"}},
	}}
	if got := detectArgoAppProblems([]*unstructured.Unstructured{disabled}, nil, now); len(got) != 0 {
		t.Errorf("automated.enabled:false is manual — Missing/OutOfSync must NOT flag, got %+v", got)
	}
	// automated present without enabled (the common case) => automated => flags.
	enabled := disabled.DeepCopy()
	_ = unstructured.SetNestedMap(enabled.Object, map[string]any{}, "spec", "syncPolicy", "automated")
	if got := detectArgoAppProblems([]*unstructured.Unstructured{enabled}, nil, now); len(got) != 1 {
		t.Errorf("automated present (no enabled key) should flag Missing, got %+v", got)
	}
}

// TestDetectArgoAppProblems_OperationFailedParsesCause pins that a Failed sync
// operation is emitted from status.operationState.message with a parsed Cause +
// structured remediation, and that the operation failure supersedes the
// parallel SyncError condition encoding so a single failure isn't
// double-reported.
func TestDetectArgoAppProblems_OperationFailedParsesCause(t *testing.T) {
	now := time.Now()
	rawMessage := `rpc error: code = Unknown desc = failed to create resource: namespaces "demo-broken-sync" not found`
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "broken-sync", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
		"status": map[string]any{
			"health": map[string]any{"status": "Healthy"},
			"sync":   map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{
				"phase":   "Failed",
				"message": rawMessage,
			},
			// Argo writes a SyncError condition that parallel-encodes the same
			// failure; the operation branch must supersede it (one row, not two).
			"conditions": []any{
				map[string]any{"type": "SyncError", "message": `Failed last sync attempt to [old-revision]: namespaces "demo-broken-sync" not found`},
			},
		},
	}}
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
	if len(got) != 1 {
		t.Fatalf("want exactly 1 problem (operation failure supersedes SyncError), got %d: %+v", len(got), got)
	}
	d := got[0]
	if d.Severity != "critical" || d.Reason != "OperationFailed" {
		t.Errorf("got severity=%q reason=%q, want critical/OperationFailed", d.Severity, d.Reason)
	}
	if d.Cause == "" {
		t.Error("expected parsed Cause from operationState.message, got empty")
	}
	if d.RemediationKind != diagnose.RemediationCreateNamespace || d.RemediationTarget != "demo-broken-sync" {
		t.Errorf("got remediation kind=%q target=%q, want %q/demo-broken-sync", d.RemediationKind, d.RemediationTarget, diagnose.RemediationCreateNamespace)
	}
	if d.Message != `failed to create resource: namespaces "demo-broken-sync" not found` {
		t.Errorf("operation message = %q, want cleaned failure text", d.Message)
	}
	if d.RawMessage != rawMessage {
		t.Errorf("operation raw message = %q, want %q", d.RawMessage, rawMessage)
	}
	if strings.Contains(d.Message, "rpc error") || strings.Contains(d.Message, "Unknown desc") {
		t.Errorf("operation message leaked gRPC envelope: %q", d.Message)
	}
}

func TestDetectArgoAppProblems_OperationFailedUsesOperationTimestamp(t *testing.T) {
	now := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "fresh-failure", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
		"status": map[string]any{
			"health": map[string]any{"status": "Healthy"},
			"sync":   map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{
				"phase":      "Failed",
				"message":    `namespaces "demo-x" not found`,
				"finishedAt": now.Add(-2 * time.Minute).Format(time.RFC3339),
			},
		},
	}}
	app.SetCreationTimestamp(metav1.NewTime(now.Add(-365 * 24 * time.Hour)))
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
	if len(got) != 1 {
		t.Fatalf("want one failed operation, got %+v", got)
	}
	if got[0].DurationSeconds != int64((2 * time.Minute).Seconds()) {
		t.Fatalf("failed operation should age from operation finishedAt, got duration=%ds", got[0].DurationSeconds)
	}
}

func TestDetectArgoAppProblems_ErrorConditionUsesTransitionTimestamp(t *testing.T) {
	now := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "fresh-condition", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
		"status": map[string]any{
			"health": map[string]any{"status": "Healthy"},
			"sync":   map[string]any{"status": "Unknown"},
			"conditions": []any{
				map[string]any{
					"type":               "ComparisonError",
					"message":            "rpc error: code = Unknown desc = failed to generate manifests: rpc error: code = Unknown desc = app path does not exist",
					"lastTransitionTime": now.Add(-3 * time.Minute).Format(time.RFC3339),
				},
			},
		},
	}}
	app.SetCreationTimestamp(metav1.NewTime(now.Add(-365 * 24 * time.Hour)))
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
	if len(got) != 1 || got[0].Reason != "ComparisonError" {
		t.Fatalf("want one ComparisonError, got %+v", got)
	}
	if got[0].DurationSeconds != int64((3 * time.Minute).Seconds()) {
		t.Fatalf("condition should age from lastTransitionTime, got duration=%ds", got[0].DurationSeconds)
	}
	if got[0].Message != "failed to generate manifests: app path does not exist" {
		t.Fatalf("condition message = %q, want cleaned manifest-generation error", got[0].Message)
	}
}

// TestDetectArgoAppProblems_StuckDriftLoop pins the "applied but still drifting"
// upgrade: an auto-synced app whose last sync Succeeded yet remains OutOfSync
// with a recent reconcile is StuckDriftLoop (critical), not ordinary OutOfSync
// (high). A stale reconcile (controller likely down) stays ordinary OutOfSync.
func TestDetectArgoAppProblems_StuckDriftLoop(t *testing.T) {
	now := time.Now()
	// phase="Succeeded" + sync=OutOfSync + auto-sync is the precondition; the
	// reconciledAt recency decides stuck-loop vs ordinary drift.
	mk := func(phase, reconciledAt string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": "stuck", "namespace": "argocd", "uid": "stuck-uid"},
			"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
			"status": map[string]any{
				"health":         map[string]any{"status": "Healthy"},
				"sync":           map[string]any{"status": "OutOfSync", "revision": "current", "comparedTo": map[string]any{"source": map[string]any{"path": "app"}}},
				"operationState": map[string]any{"phase": phase, "syncResult": map[string]any{"revision": "current", "source": map[string]any{"path": "app"}}},
				"reconciledAt":   reconciledAt,
			},
		}}
	}
	ago := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	cases := []struct {
		name       string
		phase      string
		reconciled string
		sustained  bool // been OutOfSync long enough to satisfy the stuck-loop gate?
		wantReason string
	}{
		{"recent reconcile + sustained is stuck", "Succeeded", ago(2 * time.Minute), true, "StuckDriftLoop"},
		{"within the 30m window + sustained is stuck", "Succeeded", ago(29 * time.Minute), true, "StuckDriftLoop"},
		{"recent reconcile but not yet sustained is ordinary drift", "Succeeded", ago(2 * time.Minute), false, "OutOfSync"},
		{"past the 30m window is ordinary drift", "Succeeded", ago(31 * time.Minute), true, "OutOfSync"},
		{"missing reconciledAt is ordinary drift", "Succeeded", "", true, "OutOfSync"},
		{"unparseable reconciledAt is ordinary drift", "Succeeded", "not-a-timestamp", true, "OutOfSync"},
		{"no completed operation is ordinary drift", "", ago(2 * time.Minute), true, "OutOfSync"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := mk(tc.phase, tc.reconciled)
			tracker := newArgoDriftTracker()
			if tc.sustained {
				// Establish continuous OutOfSync beyond argoStuckDriftMinDuration so
				// the stuck-loop gate is satisfied; reconciledAt recency then decides.
				tracker.observe(app.GetUID(), true, now.Add(-10*time.Minute))
			}
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, now)
			if len(got) != 1 || got[0].Reason != tc.wantReason {
				t.Fatalf("want 1 %s, got %+v", tc.wantReason, got)
			}
			if tc.wantReason == "StuckDriftLoop" {
				if got[0].Severity != "critical" {
					t.Errorf("StuckDriftLoop severity = %q, want critical", got[0].Severity)
				}
				if got[0].Action == "" || got[0].Cause == "" {
					t.Errorf("StuckDriftLoop should carry both a Cause and an Action; got cause=%q action=%q", got[0].Cause, got[0].Action)
				}
			}
		})
	}
}

func TestDetectArgoAppProblems_ObservedDriftOnsetIsStable(t *testing.T) {
	base := time.Date(2026, 8, 9, 14, 46, 53, 140112208, time.UTC)
	app := argoApp("drifting", "argocd", "Healthy", "OutOfSync", "", true, nil)
	app.SetUID(types.UID("drifting-uid"))
	tracker := newArgoDriftTracker()

	detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, base)
	for _, observedAt := range []time.Time{base.Add(time.Second), base.Add(5 * time.Minute)} {
		detection, ok := findDetectionReason(detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, observedAt), "OutOfSync")
		if !ok {
			t.Fatalf("OutOfSync detection missing at %v", observedAt)
		}
		if !detection.OnsetAt.Equal(base) {
			t.Fatalf("onset at %v = %v, want exact first observation %v", observedAt, detection.OnsetAt, base)
		}
	}
}

// insightsOpDiagnosis extracts the operation-failure issue's parsed diagnosis
// from a detail-page Insight (the operation scope, excluding the in-flight /
// stuck-drift / manual-drift rows that share that scope).
type opDiagnosis struct {
	cause, remKind, remTarget string
	retryCount                int
	stuck                     bool
}

func insightsOpDiagnosis(in gitopsinsights.Insight) (opDiagnosis, bool) {
	for _, iss := range in.Issues {
		if iss.Scope != gitopsinsights.ScopeOperation {
			continue
		}
		if iss.Reason == "Running" || iss.Reason == "StuckDriftLoop" || iss.Reason == "ManualDrift" {
			continue
		}
		d := opDiagnosis{cause: iss.Cause, retryCount: iss.RetryCount, stuck: iss.Stuck}
		if iss.Remediation != nil {
			d.remKind = string(iss.Remediation.Kind)
			d.remTarget = iss.Remediation.Target
		}
		return d, true
	}
	return opDiagnosis{}, false
}

// TestGitOpsOperationDiagnosisParity is the parity guard for the FAILED-
// OPERATION path specifically: the cluster-wide issues engine
// (detectArgoAppProblems) and the GitOps detail page (insights.Build) must
// surface the SAME parsed cause + remediation. Both call pkg/gitops/diagnose,
// so this pins that the two authors agree on failed-operation diagnosis — and
// catches precedence drift that would drop it on one surface (the
// Degraded-shadows-OperationFailed bug). It is intentionally narrow: it does
// NOT prove general no-drift across every scope. Reason/category framing
// differs by design; detail-only scopes (lifecycle / per-resource / tree) and
// deferred advisories (manual-drift / *Warning) are out of scope.
func TestGitOpsOperationDiagnosisParity(t *testing.T) {
	now := time.Now()
	cases := []struct{ name, health, phase, msg string }{
		// The regression case: a failed apply while the app is also Degraded.
		{"missing namespace while degraded", "Degraded", "Failed", `one or more objects failed to apply, reason: namespaces "demo-x" not found`},
		{"rbac forbidden", "Healthy", "Error", `Deployment.apps "billing" is forbidden: User "x" cannot patch resource`},
		{"webhook denied", "Healthy", "Failed", `admission webhook "v.gatekeeper.sh" denied the request: missing label`},
		// Carries a retry suffix → both authors must agree retry_count=5, stuck.
		{"stuck after retries", "Degraded", "Failed", `one or more objects failed to apply, reason: namespaces "demo-x" not found (retried 5 times)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
				"metadata": map[string]any{"name": "app", "namespace": "argocd"},
				"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
				"status": map[string]any{
					"health":         map[string]any{"status": tc.health},
					"sync":           map[string]any{"status": "OutOfSync"},
					"operationState": map[string]any{"phase": tc.phase, "message": tc.msg},
				},
			}}
			canon := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
			if len(canon) != 1 || canon[0].Reason != "OperationFailed" {
				t.Fatalf("issues engine: want 1 OperationFailed, got %+v", canon)
			}
			d, found := insightsOpDiagnosis(gitopsinsights.Build(app, nil, nil))
			if !found {
				t.Fatalf("detail page produced no operation issue for %q", tc.msg)
			}
			if canon[0].Cause != d.cause {
				t.Errorf("cause drift between authors:\n issues = %q\n detail = %q", canon[0].Cause, d.cause)
			}
			if canon[0].RemediationKind != d.remKind || canon[0].RemediationTarget != d.remTarget {
				t.Errorf("remediation drift: issues=(%q,%q) detail=(%q,%q)", canon[0].RemediationKind, canon[0].RemediationTarget, d.remKind, d.remTarget)
			}
			if canon[0].OperationRetryCount != d.retryCount || canon[0].Stuck != d.stuck {
				t.Errorf("retry/stuck drift: issues=(%d,%v) detail=(%d,%v)", canon[0].OperationRetryCount, canon[0].Stuck, d.retryCount, d.stuck)
			}
			// Every failed-operation row needs a next step: a structured
			// remediation, or (RBAC / webhook / unrecognized) an Action.
			if canon[0].RemediationKind == "" && canon[0].Action == "" {
				t.Errorf("a failed operation without remediation must still carry an Action")
			}
		})
	}
}

// TestDetectArgoAppProblems_EmptyOpMessagePrefersCondition pins that a Failed
// operation with NO message defers to a specific error condition (which holds
// the actionable guidance) rather than masking it with a generic operation row
// — but still emits a generic OperationFailed when there's no condition either.
func TestDetectArgoAppProblems_EmptyOpMessagePrefersCondition(t *testing.T) {
	now := time.Now()
	mk := func(conds []any) *unstructured.Unstructured {
		status := map[string]any{
			"health":         map[string]any{"status": "Healthy"},
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed"}, // no message
		}
		if conds != nil {
			status["conditions"] = conds
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": "app", "namespace": "argocd"},
			"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}, "syncPolicy": map[string]any{"automated": map[string]any{}}},
			"status":   status,
		}}
	}
	// Empty op message + ComparisonError → the condition wins.
	got := detectArgoAppProblems([]*unstructured.Unstructured{mk([]any{
		map[string]any{"type": "ComparisonError", "message": "app path does not exist"},
	})}, nil, now)
	if len(got) != 1 || got[0].Reason != "ComparisonError" || got[0].Action == "" {
		t.Fatalf("empty op message should defer to the ComparisonError condition with an action, got %+v", got)
	}
	// Empty op message + SyncError → the condition wins, but its Argo-shaped
	// message is still parsed so remediation/retry data survives.
	got = detectArgoAppProblems([]*unstructured.Unstructured{mk([]any{
		map[string]any{"type": "SyncError", "message": `namespaces "demo-x" not found (retried 5 times)`},
	})}, nil, now)
	if len(got) != 1 || got[0].Reason != "SyncError" {
		t.Fatalf("empty op message should defer to the SyncError condition, got %+v", got)
	}
	if got[0].Cause == "" || got[0].RemediationKind != diagnose.RemediationCreateNamespace || got[0].OperationRetryCount != 5 || !got[0].Stuck {
		t.Fatalf("SyncError condition diagnosis was not parsed: %+v", got[0])
	}
	if got[0].Action != "" {
		t.Fatalf("structured remediation should be the next step; got extra action %q", got[0].Action)
	}
	// Empty op message + no condition → generic OperationFailed (not dropped).
	got = detectArgoAppProblems([]*unstructured.Unstructured{mk(nil)}, nil, now)
	if len(got) != 1 || got[0].Reason != "OperationFailed" {
		t.Fatalf("empty op message without a condition should still emit OperationFailed, got %+v", got)
	}
}

func TestDetectCronJobProblems_CadenceAware(t *testing.T) {
	now := time.Now()
	mk := func(name, schedule string, lastRunAgo time.Duration) *batchv1.CronJob {
		last := metav1.NewTime(now.Add(-lastRunAgo))
		return &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", CreationTimestamp: metav1.NewTime(now.Add(-365 * 24 * time.Hour))},
			Spec:       batchv1.CronJobSpec{Schedule: schedule},
			Status:     batchv1.CronJobStatus{LastScheduleTime: &last},
		}
	}
	cjs := []*batchv1.CronJob{
		mk("quarterly", "0 0 1 */4 *", 29*24*time.Hour), // ran 29d ago, on schedule → NOT stale (the hubble FP)
		mk("daily-stale", "0 0 * * *", 3*24*time.Hour),  // daily, silent 3d → stale
	}
	stale := map[string]bool{}
	for _, p := range DetectCronJobProblems(cjs, nil, nil, now) {
		if p.Problem == "stale" {
			stale[p.Name] = true
		}
	}
	if stale["quarterly"] {
		t.Error("on-schedule quarterly CronJob must NOT be flagged stale")
	}
	if !stale["daily-stale"] {
		t.Error("daily CronJob silent for 3 days must be flagged stale")
	}
}

func findDetectionReason(dets []Detection, reason string) (Detection, bool) {
	for _, d := range dets {
		if d.Reason == reason {
			return d, true
		}
	}
	return Detection{}, false
}

func hasDetectionReason(dets []Detection, reason string) bool {
	_, ok := findDetectionReason(dets, reason)
	return ok
}

// TestDetectArgoAppProblems_ManualDriftGate pins Feature A: a manual-sync app
// only warns once it has been continuously OutOfSync past manualDriftGate, the
// warning anchors its duration to drift onset, an in-sync observation resets the
// clock, and auto-synced apps are never routed here.
func TestDetectArgoAppProblems_ManualDriftGate(t *testing.T) {
	base := time.Now()
	mkManual := func(uid, sync string) *unstructured.Unstructured {
		app := argoApp("payments", "argocd", "Healthy", sync, "", false, nil)
		app.SetUID(types.UID(uid))
		app.SetCreationTimestamp(metav1.NewTime(base.Add(-400 * 24 * time.Hour)))
		return app
	}

	t.Run("below the gate does not flag", func(t *testing.T) {
		tr := newArgoDriftTracker()
		detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base)
		got := detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base.Add(23*time.Hour))
		if hasDetectionReason(got, "OutOfSyncManual") {
			t.Fatalf("manual drift under 24h must not flag, got %+v", got)
		}
	})

	t.Run("past the gate flags with the drift duration", func(t *testing.T) {
		tr := newArgoDriftTracker()
		detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base)
		got := detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base.Add(25*time.Hour))
		d, ok := findDetectionReason(got, "OutOfSyncManual")
		if !ok {
			t.Fatalf("manual drift past 24h must flag, got %+v", got)
		}
		if d.Severity != "warning" {
			t.Errorf("severity = %q, want warning", d.Severity)
		}
		if d.DurationSeconds != int64((25 * time.Hour).Seconds()) {
			t.Errorf("DurationSeconds = %d, want the observed 25h drift", d.DurationSeconds)
		}
		if !d.OnsetAt.Equal(base) {
			t.Errorf("OnsetAt = %v, want exact first observation %v", d.OnsetAt, base)
		}
		if d.Action != "Review the desired changes and sync policy before deciding whether to sync." {
			t.Errorf("unexpected manual drift guidance: %s", d.Action)
		}
	})

	t.Run("successful rollback past the gate keeps its identity with recovery guidance", func(t *testing.T) {
		tr := newArgoDriftTracker()
		app := mkManual("rollback", "OutOfSync")
		_ = unstructured.SetNestedMap(app.Object, map[string]any{
			"phase": "Succeeded",
			"operation": map[string]any{
				"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}},
				"sync": map[string]any{"revision": "rev-old"},
			},
			"syncResult": map[string]any{"revision": "rev-old"},
		}, "status", "operationState")
		detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base)
		got := detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base.Add(25*time.Hour))
		d, ok := findDetectionReason(got, "OutOfSyncManual")
		if !ok || d.Severity != "warning" || !d.OnsetAt.Equal(base) || d.DurationSeconds != int64((25*time.Hour).Seconds()) {
			t.Fatalf("rollback must retain the manual-drift warning identity and timing: %+v", got)
		}
		if d.Message != "Last rollback deployed rev-old; the live state differs from the desired state and auto-sync is off." {
			t.Errorf("message = %q", d.Message)
		}
		if d.Action != "Syncing or enabling auto-sync applies the current source and can undo the rollback. Fix or revert the source before syncing again. Review Resources for later edits." {
			t.Errorf("action = %q", d.Action)
		}
	})

	t.Run("returning to Synced resets the clock", func(t *testing.T) {
		tr := newArgoDriftTracker()
		detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base)
		detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "Synced")}, tr, base.Add(25*time.Hour))
		// Drift resumes, but from a fresh firstSeen — not the original onset.
		got := detectArgoAppProblems([]*unstructured.Unstructured{mkManual("u1", "OutOfSync")}, tr, base.Add(26*time.Hour))
		if hasDetectionReason(got, "OutOfSyncManual") {
			t.Fatalf("a Synced observation must reset the drift clock, got %+v", got)
		}
	})

	t.Run("automated apps are unaffected", func(t *testing.T) {
		tr := newArgoDriftTracker()
		auto := argoApp("auto", "argocd", "Healthy", "OutOfSync", "", true, nil)
		auto.SetUID(types.UID("auto"))
		detectArgoAppProblems([]*unstructured.Unstructured{auto}, tr, base)
		got := detectArgoAppProblems([]*unstructured.Unstructured{auto}, tr, base.Add(25*time.Hour))
		if hasDetectionReason(got, "OutOfSyncManual") {
			t.Fatalf("automated apps must never emit OutOfSyncManual, got %+v", got)
		}
		if !hasDetectionReason(got, "OutOfSync") {
			t.Fatalf("automated OutOfSync app should still flag ordinary OutOfSync, got %+v", got)
		}
	})
}

func staleArgoApp(name, ns, reconciledAt, phase string) *unstructured.Unstructured {
	status := map[string]any{}
	if reconciledAt != "" {
		status["reconciledAt"] = reconciledAt
	}
	if phase != "" {
		status["operationState"] = map[string]any{"phase": phase}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": name, "namespace": ns},
		"status":   status,
	}}
}

// TestDetectArgoStale pins Feature B's two-level verdict: a down controller
// rolls up to a single critical (no per-app noise); a healthy controller with a
// stale majority of a non-trivial fleet rolls up to one warning; otherwise each
// stale app gets its own row; and never-reconciled / terminating / mid-op apps
// are ineligible.
func TestDetectArgoStale(t *testing.T) {
	now := time.Now()
	threshold := 30 * time.Minute
	stale := now.Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	fresh := now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	ctrl := func(ready int) argoControllerHealth {
		return argoControllerHealth{visible: true, ready: ready, subjectKind: "StatefulSet", subjectName: "argocd-application-controller", subjectNamespace: "argocd", subjectCreatedAt: now.Add(-24 * time.Hour)}
	}
	ctrlDown := ctrl(0)
	ctrlUp := ctrl(1)
	ctrlHidden := argoControllerHealth{}

	t.Run("controller down rolls up to one critical, no per-app rows", func(t *testing.T) {
		apps := []*unstructured.Unstructured{
			staleArgoApp("a", "argocd", stale, ""),
			staleArgoApp("b", "argocd", stale, ""),
		}
		got := detectArgoStale(apps, ctrlDown, threshold, now)
		if len(got) != 1 {
			t.Fatalf("want exactly one controller rollup, got %+v", got)
		}
		if got[0].Reason != "GitOpsControllerStalled" || got[0].Severity != "critical" {
			t.Errorf("got %q/%q, want GitOpsControllerStalled/critical", got[0].Reason, got[0].Severity)
		}
		if got[0].Kind != "StatefulSet" || got[0].Name != "argocd-application-controller" || got[0].Group != "apps" {
			t.Errorf("rollup subject = %s.%s/%s, want the controller workload", got[0].Group, got[0].Kind, got[0].Name)
		}
		if !got[0].OnsetAt.IsZero() || !got[0].OnsetUnknown || got[0].DurationSeconds != 0 {
			t.Errorf("controller-down rollup onset = %v unknown=%v (%ds), want unknown without controller transition evidence", got[0].OnsetAt, got[0].OnsetUnknown, got[0].DurationSeconds)
		}
		if !got[0].ResourceCreatedAt.Equal(ctrlDown.subjectCreatedAt) {
			t.Errorf("controller-down resource creation = %v, want controller creation %v", got[0].ResourceCreatedAt, ctrlDown.subjectCreatedAt)
		}
	})

	t.Run("healthy controller, 1 of 5 stale, one per-app row", func(t *testing.T) {
		apps := []*unstructured.Unstructured{
			staleArgoApp("a", "argocd", stale, ""),
			staleArgoApp("b", "argocd", fresh, ""),
			staleArgoApp("c", "argocd", fresh, ""),
			staleArgoApp("d", "argocd", fresh, ""),
			staleArgoApp("e", "argocd", fresh, ""),
		}
		got := detectArgoStale(apps, ctrlUp, threshold, now)
		if len(got) != 1 || got[0].Reason != "ComparisonStale" || got[0].Name != "a" {
			t.Fatalf("want one per-app ComparisonStale on 'a', got %+v", got)
		}
		if got[0].Severity != "warning" || got[0].DurationSeconds == 0 {
			t.Errorf("per-app stale = %q sev, %ds dur; want warning with a non-zero comparison age", got[0].Severity, got[0].DurationSeconds)
		}
		wantOnset := now.Add(-2 * time.Hour).UTC().Truncate(time.Second).Add(threshold)
		if !got[0].OnsetAt.Equal(wantOnset) {
			t.Errorf("per-app stale onset = %v, want threshold crossing %v", got[0].OnsetAt, wantOnset)
		}
	})

	t.Run("stale majority of >=3 eligible rolls up to one warning", func(t *testing.T) {
		apps := []*unstructured.Unstructured{
			staleArgoApp("a", "argocd", now.Add(-30*time.Hour).Format(time.RFC3339), ""),
			staleArgoApp("b", "argocd", now.Add(-2*time.Hour).Format(time.RFC3339), ""),
			staleArgoApp("c", "argocd", now.Add(-90*time.Minute).Format(time.RFC3339), ""),
			staleArgoApp("d", "argocd", fresh, ""),
		}
		got := detectArgoStale(apps, ctrlUp, threshold, now)
		if len(got) != 1 || got[0].Reason != "GitOpsComparisonsStale" || got[0].Severity != "warning" {
			t.Fatalf("want one GitOpsComparisonsStale rollup, got %+v", got)
		}
		wantOnset := now.Add(-90 * time.Minute).UTC().Truncate(time.Second).Add(threshold)
		if got[0].DurationSeconds == 0 || !got[0].OnsetAt.Equal(wantOnset) {
			t.Errorf("comparisons-stale rollup onset = %v (%ds), want majority threshold crossing %v", got[0].OnsetAt, got[0].DurationSeconds, wantOnset)
		}
	})

	t.Run("fewer than 3 eligible never rolls up", func(t *testing.T) {
		apps := []*unstructured.Unstructured{
			staleArgoApp("a", "argocd", stale, ""),
			staleArgoApp("b", "argocd", stale, ""),
		}
		got := detectArgoStale(apps, ctrlUp, threshold, now)
		if len(got) != 2 {
			t.Fatalf("want two per-app rows (no rollup under 3 eligible), got %+v", got)
		}
		for _, d := range got {
			if d.Reason != "ComparisonStale" {
				t.Errorf("got %q, want per-app ComparisonStale", d.Reason)
			}
		}
	})

	t.Run("never-reconciled, terminating, and mid-op apps are ineligible", func(t *testing.T) {
		never := staleArgoApp("never", "argocd", "", "")
		mid := staleArgoApp("mid", "argocd", stale, "Running")
		term := staleArgoApp("term", "argocd", stale, "")
		term.SetDeletionTimestamp(&metav1.Time{Time: now})
		got := detectArgoStale([]*unstructured.Unstructured{never, mid, term}, ctrlUp, threshold, now)
		if len(got) != 0 {
			t.Fatalf("ineligible apps must not produce stale rows, got %+v", got)
		}
	})

	t.Run("hidden controller falls back to per-app rows", func(t *testing.T) {
		got := detectArgoStale([]*unstructured.Unstructured{staleArgoApp("a", "argocd", stale, "")}, ctrlHidden, threshold, now)
		if len(got) != 1 || got[0].Reason != "ComparisonStale" {
			t.Fatalf("hidden controller should fall back to per-app rows, got %+v", got)
		}
	})
}

func TestGitOpsProblemUsesInjectedClockForResourceAge(t *testing.T) {
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	createdAt := now.Add(-90 * time.Minute)
	got := gitopsProblem(now, "Application", argoGroup, "argocd", "shop", "warning", "ComparisonStale", "stale", createdAt)
	if got.AgeSeconds != int64((90*time.Minute).Seconds()) || got.Age != "1h" {
		t.Fatalf("resource age = %q/%ds, want injected-clock age 1h/5400s", got.Age, got.AgeSeconds)
	}
}

func TestArgoStaleThresholdFromValue(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"6m", 60 * time.Minute},   // 10× 6m clears the floor
		{"180s", 30 * time.Minute}, // 10× 180s == floor
		{"3m", 30 * time.Minute},   // 10× 3m == floor
		{"", 30 * time.Minute},     // absent → floor
		{"garbage", 30 * time.Minute},
		{"0s", 30 * time.Minute},
	}
	for _, tc := range cases {
		if got := argoStaleThresholdFromValue(tc.raw); got != tc.want {
			t.Errorf("argoStaleThresholdFromValue(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestDetectArgoAppProblems_RemoteDestinationOffersNoLocalRemediation(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "payments-prod", "namespace": "argocd"},
		"spec":     map[string]any{"destination": map[string]any{"server": "https://prod.example.com:6443"}},
		"status": map[string]any{
			"health":         map[string]any{"status": "Healthy"},
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "payments" not found`},
		},
	}}
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
	if len(got) != 1 {
		t.Fatalf("want 1 problem, got %+v", got)
	}
	d := got[0]
	if d.RemediationKind != "" || d.RemediationTarget != "" {
		t.Errorf("remote Application must not offer a fix that acts on this cluster, got %q/%q", d.RemediationKind, d.RemediationTarget)
	}
	if !strings.Contains(d.Action, "destination cluster") || !strings.Contains(d.Action, "payments") {
		t.Errorf("Action = %q, want the namespace named on the destination cluster", d.Action)
	}
	if d.Cause == "" {
		t.Error("the diagnosis itself must survive; only the local fix is dropped")
	}
}

func TestDetectArgoAppRollbackRevisionMismatch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, syncStatus := range []string{"Synced", "OutOfSync", "Unknown"} {
		for _, automated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/auto=%v", syncStatus, automated), func(t *testing.T) {
				app := argoApp("demo", "argocd", "Healthy", syncStatus, "Succeeded", automated, nil)
				_ = unstructured.SetNestedMap(app.Object, map[string]any{
					"phase": "Succeeded", "finishedAt": now.Add(-time.Minute).Format(time.RFC3339),
					"operation":  map[string]any{"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}}, "sync": map[string]any{"revisions": []any{"old-a", "old-b"}}},
					"syncResult": map[string]any{"revision": "new"},
				}, "status", "operationState")
				tracker := newArgoDriftTracker()
				detail := gitopsinsights.Build(app, nil, nil)
				got := detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, now)
				d, ok := findDetectionReason(got, "RollbackRevisionMismatch")
				if !ok || d.Severity != "warning" {
					t.Fatalf("missing mismatch warning: %+v", got)
				}
				if d.Message != detail.Issues[0].Message || d.Cause != detail.Issues[0].Cause || d.Action != detail.Issues[0].Action {
					t.Fatalf("detail and cluster differ: %+v / %+v", detail.Issues, got)
				}
				degraded := app.DeepCopy()
				_ = unstructured.SetNestedField(degraded.Object, "Degraded", "status", "health", "status")
				combined := detectArgoAppProblems([]*unstructured.Unstructured{degraded}, tracker, now)
				if !hasDetectionReason(combined, "RollbackRevisionMismatch") || !hasDetectionReason(combined, "HealthDegraded") {
					t.Fatalf("rollback outcome hid current health: %+v", combined)
				}
				unverified := app.DeepCopy()
				unstructured.RemoveNestedField(unverified.Object, "status", "operationState", "syncResult")
				missing := detectArgoAppProblems([]*unstructured.Unstructured{unverified}, tracker, now)
				if warning, ok := findDetectionReason(missing, "RollbackRevisionMismatch"); !ok || !strings.Contains(warning.Message, "Couldn't verify the rollback target") {
					t.Fatalf("missing verification warning: %+v", missing)
				}
				later := detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, now.Add(time.Hour))
				laterMismatch, ok := findDetectionReason(later, "RollbackRevisionMismatch")
				if !ok || laterMismatch.Message != d.Message || !laterMismatch.OnsetAt.Equal(d.OnsetAt) {
					t.Fatalf("outcome identity changed: %+v / %+v", got, later)
				}
				unstructured.RemoveNestedField(app.Object, "status", "operationState", "operation", "info")
				if replaced := detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, now); hasDetectionReason(replaced, "RollbackRevisionMismatch") {
					t.Fatalf("later operation retained mismatch: %+v", replaced)
				}
			})
		}
	}
}

func TestDetectArgoAppDriftLoopRequiresCurrentComparison(t *testing.T) {
	now := time.Now()
	for _, difference := range []string{"revision", "source", "none"} {
		t.Run(difference, func(t *testing.T) {
			app := argoApp("demo", "argocd", "Healthy", "OutOfSync", "Succeeded", true, nil)
			app.SetUID("demo")
			_ = unstructured.SetNestedField(app.Object, true, "spec", "syncPolicy", "automated", "selfHeal")
			_ = unstructured.SetNestedField(app.Object, now.Format(time.RFC3339), "status", "reconciledAt")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{"revision": "current", "source": map[string]any{"path": "app"}}, "status", "operationState", "syncResult")
			_ = unstructured.SetNestedField(app.Object, "current", "status", "sync", "revision")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{"source": map[string]any{"path": "app"}}, "status", "sync", "comparedTo")
			if difference == "revision" {
				_ = unstructured.SetNestedField(app.Object, "old", "status", "operationState", "syncResult", "revision")
			}
			if difference == "source" {
				_ = unstructured.SetNestedField(app.Object, "old", "status", "operationState", "syncResult", "source", "path")
			}
			result, _, _ := unstructured.NestedMap(app.Object, "status", "operationState", "syncResult")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{"sync": result, "info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}}}, "status", "operationState", "operation")
			tracker := newArgoDriftTracker()
			tracker.observe(app.GetUID(), true, now.Add(-10*time.Minute))
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, tracker, now)
			want := "OutOfSync"
			if difference == "none" {
				want = "StuckDriftLoop"
			}
			if len(got) != 1 || got[0].Reason != want {
				t.Fatalf("want %s, got %+v", want, got)
			}
		})
	}
}
func TestDetectArgoAppProblems_EmptyAutoSyncCondition(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	message := "Skipping sync attempt to [abc123]: auto-sync will wipe out all resources"
	for _, tc := range []struct{ health, phase, opMessage, wantReason string }{
		{"Progressing", "", "", "AutoSyncBlockedEmpty"},
		{"Degraded", "", "", "AutoSyncBlockedEmpty"},
		{"Healthy", "Succeeded", "", "AutoSyncBlockedEmpty"},
		{"Progressing", "Failed", "", "AutoSyncBlockedEmpty"},
		{"Healthy", "Error", "", "AutoSyncBlockedEmpty"},
		{"Suspended", "Failed", "sync failed", "AutoSyncBlockedEmpty"},
		{"Suspended", "", "", ""},
		{"Progressing", "Running", "", ""},
		{"Degraded", "Failed", "admission webhook denied the request", "AutoSyncBlockedEmpty"},
	} {
		t.Run(tc.health+"/"+tc.phase+"/"+tc.opMessage, func(t *testing.T) {
			app := argoApp("blocked", "argocd", tc.health, "OutOfSync", tc.phase, true, []any{
				map[string]any{"type": "SyncError", "message": message, "lastTransitionTime": now.Add(-2 * time.Minute).Format(time.RFC3339)},
			})
			_ = unstructured.SetNestedSlice(app.Object, argoPrunedResources(), "status", "resources")
			// Argo raises the guard only for auto-sync with prune enabled.
			_ = unstructured.SetNestedField(app.Object, true, "spec", "syncPolicy", "automated", "prune")
			if tc.opMessage != "" {
				_ = unstructured.SetNestedField(app.Object, tc.opMessage, "status", "operationState", "message")
			}
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
			if tc.wantReason == "" {
				if len(got) != 0 {
					t.Fatalf("expected suppression, got %+v", got)
				}
				return
			}
			wantCount := 1
			// A failed sync outranks Degraded health whether or not Argo wrote
			// an operation message.
			if tc.health == "Degraded" && tc.phase != "Failed" && tc.phase != "Error" {
				wantCount++
			}
			if tc.opMessage != "" {
				wantCount++
			}
			var diagnosis Detection
			for _, d := range got {
				if d.Reason == tc.wantReason {
					diagnosis = d
				}
			}
			if len(got) != wantCount || diagnosis.Reason != tc.wantReason {
				t.Fatalf("want %d rows including %s, got %+v", wantCount, tc.wantReason, got)
			}
			if tc.wantReason != "AutoSyncBlockedEmpty" {
				return
			}
			d := diagnosis
			if d.RawMessage != message || d.Severity != "critical" || d.DurationSeconds != 120 {
				t.Errorf("lost condition evidence: %+v", d)
			}
			// Issue lists truncate the message; the revision SHA must not lead it.
			if !strings.HasPrefix(d.Message, "Auto-sync blocked to prevent deleting managed resources") {
				t.Errorf("message must lead with the meaning: %q", d.Message)
			}
			if !strings.Contains(d.Cause, "reported render included none of this Application's managed resources") || !strings.Contains(d.Action, "a sync with Prune enabled could delete all of them") || !strings.Contains(d.Action, "syncPolicy.automated.allowEmpty: true") || !strings.Contains(d.Action, "ApplicationSet") || !strings.Contains(d.Action, "source path") || strings.Contains(d.Action, "retry") {
				t.Errorf("missing safe, specific advice: %+v", d)
			}
			if d.RemediationKind != "" || d.RemediationTarget != "" {
				t.Errorf("must not offer automatic remediation: %+v", d)
			}
		})
	}
}

func TestDetectArgoAppProblems_ResourceWarnings(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	conditions := []any{
		map[string]any{"type": "SharedResourceWarning", "message": "ApplicationSet/prometheus is part of applications argocd/addons and other-addons", "lastTransitionTime": now.Add(-3 * time.Minute).Format(time.RFC3339)},
		map[string]any{"type": "RepeatedResourceWarning", "message": "Resource /ConfigMap/default/config appeared 2 times among application resources.", "lastTransitionTime": now.Add(-3 * time.Minute).Format(time.RFC3339)},
		map[string]any{"type": "OrphanedResourceWarning", "message": "Application has 1 orphaned resources", "lastTransitionTime": now.Add(-3 * time.Minute).Format(time.RFC3339)},
	}
	for _, tc := range []struct {
		health, sync, phase, primary string
		warnings                     int
	}{
		{"Healthy", "Synced", "", "", 3},
		{"Progressing", "OutOfSync", "", "", 3},
		{"Degraded", "OutOfSync", "", "HealthDegraded", 3},
		{"Healthy", "OutOfSync", "", "OutOfSync", 3},
		{"Healthy", "OutOfSync", "Failed", "OperationFailed", 3},
		{"Suspended", "OutOfSync", "", "", 3},
		{"Degraded", "OutOfSync", "Running", "", 3},
	} {
		t.Run(tc.health+"/"+tc.sync+"/"+tc.phase, func(t *testing.T) {
			app := argoApp("warnings", "argocd", tc.health, tc.sync, tc.phase, true, append(append([]any{}, conditions...), conditions[0]))
			if tc.phase == "Running" {
				_ = unstructured.SetNestedSlice(app.Object, append(append([]any{}, conditions...), map[string]any{"type": "ComparisonError", "message": "transient source failure"}), "status", "conditions")
			}
			if tc.phase == "Failed" {
				_ = unstructured.SetNestedField(app.Object, "sync failed", "status", "operationState", "message")
			}
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
			want := tc.warnings
			if tc.primary != "" {
				want++
			}
			if len(got) != want {
				t.Fatalf("want %d rows, got %+v", want, got)
			}
			for _, d := range got {
				if d.Reason == tc.primary {
					continue
				}
				if d.Reason != "SharedResourceWarning" && d.Reason != "OrphanedResourceWarning" && d.Reason != "RepeatedResourceWarning" {
					t.Fatalf("transient problem must stay suppressed: %+v", d)
				}
				wantSeverity := "warning"
				if d.Reason == "RepeatedResourceWarning" {
					wantSeverity = "info"
				}
				if d.Severity != wantSeverity || d.Action == "" || d.Message == "" {
					t.Errorf("lost warning guidance: %+v", d)
				}
				if d.Reason == "SharedResourceWarning" && (!strings.Contains(d.Message, conditions[0].(map[string]any)["message"].(string)) || d.DurationSeconds != 180) {
					t.Errorf("lost owner or transition evidence: %+v", d)
				}
			}
		})
	}
}

func TestDetectArgoAppProblems_ErrorConditionsCoexistWithHealth(t *testing.T) {
	for _, typ := range []string{"ComparisonError", "InvalidSpecError", "SyncError"} {
		for _, health := range []string{"Progressing", "Degraded"} {
			t.Run(typ+"/"+health, func(t *testing.T) {
				app := argoApp("broken", "argocd", health, "Unknown", "", false, []any{map[string]any{"type": typ, "message": "source failure", "lastTransitionTime": "2026-10-09T23:58:00Z"}})
				_ = unstructured.SetNestedField(app.Object, "Deployment api has 0/3 replicas", "status", "health", "message")
				got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
				want := 1
				if health == "Degraded" {
					want++
				}
				if len(got) != want || got[0].Reason != typ || got[0].Severity != "critical" {
					t.Fatalf("condition must surface alongside degraded health, got %+v", got)
				}
				if health == "Degraded" && (got[1].Reason != "HealthDegraded" || got[1].Message != "Deployment api has 0/3 replicas") {
					t.Fatalf("missing health: %+v", got)
				}
			})
		}
	}
}

func TestDetectArgoAppProblems_StableResourceWarnings(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for _, typ := range []string{"SharedResourceWarning", "RepeatedResourceWarning", "OrphanedResourceWarning"} {
		t.Run(typ, func(t *testing.T) {
			condition := func(msg string, at time.Time) any {
				return map[string]any{"type": typ, "message": msg, "lastTransitionTime": at.Format(time.RFC3339)}
			}
			app := argoApp("owners", "argocd", "Healthy", "Synced", "", false, []any{
				condition("first resource", now.Add(-10*time.Minute)), condition("second resource", now), condition("first resource", now),
			})
			rows := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
			if len(rows) != 1 || rows[0].Fingerprint != typ || rows[0].DurationSeconds != 600 || !strings.Contains(rows[0].Message, "second resource") {
				t.Fatalf("one stable aggregate with earliest onset required: %+v", rows)
			}
			_ = unstructured.SetNestedSlice(app.Object, []any{condition("Application has 20 orphaned resources", now.Add(3*time.Minute)), condition("changed resource", now.Add(3*time.Minute))}, "status", "conditions")
			next := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now.Add(3*time.Minute))
			if len(next) != 1 || next[0].Fingerprint != rows[0].Fingerprint || next[0].DurationSeconds != 0 || !next[0].OnsetAt.Equal(now.Add(3*time.Minute)) {
				t.Fatalf("identity must stay stable while changed messages reset onset: %+v -> %+v", rows, next)
			}
			many := []any{}
			for i := 0; i < 100; i++ {
				many = append(many, condition(fmt.Sprintf("resource-%03d", i), now))
			}
			_ = unstructured.SetNestedSlice(app.Object, many, "status", "conditions")
			bounded := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, now)
			if len(bounded) != 1 || !strings.Contains(bounded[0].Message, "(+97 more)") || len(bounded[0].Message) > 300 {
				t.Fatalf("unbounded output: %+v", bounded)
			}
		})
	}
}

// argoPrunedResources is status.resources as Argo reports it while the
// empty-render guard holds: every managed resource requires pruning.
func argoPrunedResources() []any {
	return []any{
		map[string]any{"version": "v1", "kind": "Service", "namespace": "demo", "name": "web", "status": "OutOfSync", "requiresPruning": true},
		map[string]any{"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "demo", "name": "web", "status": "OutOfSync", "requiresPruning": true},
	}
}

func TestDetectArgoAppProblems_StaleEmptyGuard(t *testing.T) {
	guard := []any{map[string]any{"type": "SyncError", "message": "Skipping sync attempt to [old]: auto-sync will wipe out all resources", "lastTransitionTime": "2026-10-09T00:00:00Z"}}
	for _, sync := range []string{"Synced", "Unknown", ""} {
		app := argoApp("stale", "argocd", "Healthy", sync, "", true, guard)
		_ = unstructured.SetNestedSlice(app.Object, argoPrunedResources(), "status", "resources")
		if got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now()); len(got) != 0 {
			t.Fatalf("%s: stale guard must not alert: %+v", sync, got)
		}
	}
	// Recorded on Argo CD 3.5.2: the guard condition outlives the empty render
	// while a sync window blocks auto-sync. Drifting the live Deployment makes
	// the app OutOfSync again, but no resource requires pruning.
	staleWithDrift := []any{
		map[string]any{"version": "v1", "kind": "Service", "namespace": "demo", "name": "web", "status": "Synced", "requiresPruning": nil},
		map[string]any{"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "demo", "name": "web", "status": "OutOfSync", "requiresPruning": nil},
	}
	partlyRendered := argoPrunedResources()
	partlyRendered[1].(map[string]any)["requiresPruning"] = false
	for name, resources := range map[string][]any{"stale guard plus drift": staleWithDrift, "one resource still rendered": partlyRendered, "no resources": nil} {
		t.Run(name, func(t *testing.T) {
			app := argoApp("stale", "argocd", "Healthy", "OutOfSync", "Succeeded", true, guard)
			if resources != nil {
				_ = unstructured.SetNestedSlice(app.Object, resources, "status", "resources")
			}
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
			if hasDetectionReason(got, "AutoSyncBlockedEmpty") || hasDetectionReason(got, "SyncError") {
				t.Fatalf("stale guard must not alert: %+v", got)
			}
			if !hasDetectionReason(got, "OutOfSync") {
				t.Fatalf("the real drift must still surface: %+v", got)
			}
		})
	}
}

func TestDetectArgoAppProblems_ManualDriftAdviceRespectsSyncHazards(t *testing.T) {
	base := time.Now()
	for _, tc := range []struct {
		name, want string
		mutate     func(*unstructured.Unstructured)
	}{
		{"plain drift", "before deciding whether to sync", func(*unstructured.Unstructured) {}},
		{"shared resources", "also tracked by Application payments", func(app *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(app.Object, []any{map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}}, "status", "conditions")
		}},
		{"empty render", "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation.", func(app *unstructured.Unstructured) {
			_ = unstructured.SetNestedSlice(app.Object, argoPrunedResources(), "status", "resources")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := argoApp("billing", "argocd", "Healthy", "OutOfSync", "", false, nil)
			app.SetUID(types.UID(tc.name))
			tc.mutate(app)
			tr := newArgoDriftTracker()
			detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base)
			d, ok := findDetectionReason(detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base.Add(25*time.Hour)), "OutOfSyncManual")
			if !ok {
				t.Fatal("missing OutOfSyncManual")
			}
			if want := argoSyncHazardAction(app); d.Hazard != want {
				t.Errorf("hazard = %q, want %q", d.Hazard, want)
			}
			if !strings.Contains(d.Action, tc.want) {
				t.Errorf("action %q, want %q", d.Action, tc.want)
			}
		})
	}
}

func TestDetectArgoAppProblems_WarningMessagesJoinCleanly(t *testing.T) {
	app := argoApp("repeat", "argocd", "Healthy", "Synced", "", false, []any{
		map[string]any{"type": "RepeatedResourceWarning", "message": "Resource apps/Deployment/demo/web appeared 2 times among application resources."},
		map[string]any{"type": "RepeatedResourceWarning", "message": "Resource /Service/demo/web appeared 2 times among application resources."},
	})
	got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
	if len(got) != 1 || strings.Contains(got[0].Message, ".;") || !strings.Contains(got[0].Message, "application resources; Resource") {
		t.Fatalf("joined warning reads badly: %+v", got)
	}
}

func TestDetectArgoAppProblems_FailedAttemptConditionDedup(t *testing.T) {
	for _, phase := range []string{"Failed", "Error"} {
		for _, msg := range []string{"Failed sync attempt to [old]: denied", "Failed last sync attempt to [old]: denied", "a different sync error"} {
			app := argoApp("broken", "argocd", "Healthy", "OutOfSync", phase, true, []any{map[string]any{"type": "SyncError", "message": msg, "lastTransitionTime": "2026-10-09T23:58:00Z"}})
			_ = unstructured.SetNestedField(app.Object, "denied", "status", "operationState", "message")
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
			want := 2
			if msg != "a different sync error" {
				want = 1
			}
			if len(got) != want {
				t.Fatalf("%s/%s: want %d got %+v", phase, msg, want, got)
			}
		}
	}
}

func TestDetectArgoAppProblems_FailedAttemptWithoutOperationMessage(t *testing.T) {
	for _, phase := range []string{"Failed", "Error"} {
		for _, prefix := range []string{"Failed sync attempt", "Failed last sync attempt"} {
			app := argoApp("broken", "argocd", "Healthy", "OutOfSync", phase, true, []any{map[string]any{"type": "SyncError", "message": prefix + ` to x: namespaces "foo" not found`}})
			_ = unstructured.SetNestedField(app.Object, "https://kubernetes.default.svc", "spec", "destination", "server")
			got := detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now())
			if len(got) != 1 || got[0].Reason != "SyncError" || got[0].Cause == "" || got[0].RemediationKind != diagnose.RemediationCreateNamespace || got[0].RemediationTarget != "foo" {
				t.Fatalf("%s/%s: lost actionable condition: %+v", phase, prefix, got)
			}
		}
	}
}

func TestDetectArgoAppProblems_SyncHazardDisarmsRetryAdvice(t *testing.T) {
	shared := map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}
	for _, tc := range []struct {
		name, opMessage string
		pruned          bool
		conditions      []any
		want            string
	}{
		{"failed namespace sync, then an empty render", `namespaces "demo" not found`, true,
			[]any{map[string]any{"type": "SyncError", "message": "Skipping sync attempt to [new]: auto-sync will wipe out all resources"}}, "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation."},
		{"failed namespace sync with shared resources", `namespaces "demo" not found`, false, []any{shared}, "also tracked by Application payments"},
		{"failed-attempt condition carrying the namespace fix, shared", "", false,
			[]any{map[string]any{"type": "SyncError", "message": `Failed sync attempt to x: namespaces "demo" not found`}, shared}, "also tracked by Application payments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := argoApp("billing", "argocd", "Healthy", "OutOfSync", "Failed", true, tc.conditions)
			_ = unstructured.SetNestedField(app.Object, tc.opMessage, "status", "operationState", "message")
			_ = unstructured.SetNestedField(app.Object, "https://kubernetes.default.svc", "spec", "destination", "server")
			if tc.pruned {
				_ = unstructured.SetNestedSlice(app.Object, argoPrunedResources(), "status", "resources")
			}
			var checked int
			for _, d := range detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now()) {
				if d.Reason == "AutoSyncBlockedEmpty" || d.Reason == "SharedResourceWarning" {
					continue
				}
				checked++
				if d.RemediationKind != "" {
					t.Errorf("%s still offers a fix that syncs: %+v", d.Reason, d)
				}
				if want := argoSyncHazardAction(app); d.Hazard != want {
					t.Errorf("hazard = %q, want %q", d.Hazard, want)
				}
				if !strings.Contains(d.Action, tc.want) {
					t.Errorf("%s action %q, want %q", d.Reason, d.Action, tc.want)
				}
			}
			if checked == 0 {
				t.Fatal("no failure row to check")
			}
		})
	}
}

func TestDetectArgoAppProblems_MissingCarriesSyncHazard(t *testing.T) {
	app := argoApp("billing", "argocd", "Missing", "OutOfSync", "", true, []any{
		map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"},
	})
	d, ok := findDetectionReason(detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now()), "HealthMissing")
	if !ok || d.Hazard == "" || d.Hazard != d.Action {
		t.Fatalf("missing-resource sync advice lost its hazard: %+v", d)
	}
}

func TestDetectArgoAppProblems_EmptyGuardWithFailedComparisonKeepsHazardInAction(t *testing.T) {
	app := argoApp("billing", "argocd", "Healthy", "OutOfSync", "", true, []any{
		map[string]any{"type": "SyncError", "message": "Skipping sync attempt: auto-sync will wipe out all resources"},
		map[string]any{"type": "ComparisonError", "message": "repository unavailable"},
	})
	_ = unstructured.SetNestedField(app.Object, true, "spec", "syncPolicy", "automated", "prune")
	_ = unstructured.SetNestedSlice(app.Object, argoPrunedResources(), "status", "resources")
	d, ok := findDetectionReason(detectArgoAppProblems([]*unstructured.Unstructured{app}, nil, time.Now()), "AutoSyncBlockedEmpty")
	if !ok || !strings.Contains(d.Hazard, "latest comparison may be incomplete") || !strings.Contains(d.Action, d.Hazard) {
		t.Fatalf("complete action lost the failed-comparison hazard: %+v", d)
	}
}

// A rollback explains which revision is deployed; it does not make a later
// sync safe. With both present the hazard carries the advice and the message
// keeps the rollback context.
func TestDetectArgoAppProblems_RollbackKeepsSyncHazard(t *testing.T) {
	base := time.Now()
	app := argoApp("billing", "argocd", "Healthy", "OutOfSync", "Succeeded", false, nil)
	app.SetUID("rollback-with-hazard")
	_ = unstructured.SetNestedMap(app.Object, map[string]any{
		"phase": "Succeeded",
		"operation": map[string]any{
			"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}},
			"sync": map[string]any{"revision": "rev-old"},
		},
		"syncResult": map[string]any{"revision": "rev-old"},
	}, "status", "operationState")
	_ = unstructured.SetNestedSlice(app.Object, []any{map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}}, "status", "conditions")
	tr := newArgoDriftTracker()
	detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base)
	d, ok := findDetectionReason(detectArgoAppProblems([]*unstructured.Unstructured{app}, tr, base.Add(25*time.Hour)), "OutOfSyncManual")
	if !ok {
		t.Fatal("missing OutOfSyncManual")
	}
	hazard := argoSyncHazardAction(app)
	if hazard == "" || d.Hazard != hazard || d.Action != hazard {
		t.Errorf("hazard must carry the advice: hazard=%q action=%q want %q", d.Hazard, d.Action, hazard)
	}
	if !strings.HasPrefix(d.Message, "Last rollback deployed rev-old") {
		t.Errorf("message lost the rollback context: %q", d.Message)
	}
}

// TestApplyArgoOperationDiagnosis_CreateNamespaceAlreadySet pins the cluster-wide
// issues engine's call site: a missing-namespace failure must not re-suggest
// CreateNamespace=true when the Application already sets it.
func TestApplyArgoOperationDiagnosis_CreateNamespaceAlreadySet(t *testing.T) {
	const msg = `one or more objects failed to apply, reason: namespaces "observability" not found (retried 5 times).`
	const addOptionAdvice = "add the CreateNamespace=true sync option"
	const optionInSyncOptionsAdvice = "CreateNamespace=true in the Application's syncOptions"

	app := func(createNamespaceSet, remote bool) *unstructured.Unstructured {
		server := "https://kubernetes.default.svc"
		if remote {
			server = "https://remote.example.com"
		}
		spec := map[string]any{"destination": map[string]any{"server": server}}
		if createNamespaceSet {
			spec["syncPolicy"] = map[string]any{"syncOptions": []any{"CreateNamespace=true"}}
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"name": "secrets", "namespace": "argocd"},
			"spec":       spec,
		}}
	}

	t.Run("set local drops the suggestion, keeps the fix", func(t *testing.T) {
		d := Detection{}
		applyArgoOperationDiagnosis(&d, app(true, false), msg)
		if strings.Contains(d.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("set Cause must not re-suggest the option: %q", d.Cause)
		}
		if !strings.Contains(d.Cause, "already sets CreateNamespace=true") {
			t.Errorf("set Cause should say the option is already set: %q", d.Cause)
		}
		if d.RemediationKind != diagnose.RemediationCreateNamespace {
			t.Errorf("set local should keep the one-click remediation, got %q", d.RemediationKind)
		}
	})

	t.Run("set remote drops the suggestion and the fix", func(t *testing.T) {
		d := Detection{}
		applyArgoOperationDiagnosis(&d, app(true, true), msg)
		if strings.Contains(d.Action, addOptionAdvice) {
			t.Errorf("set remote Action must not re-suggest the option: %q", d.Action)
		}
		if !strings.Contains(d.Action, "already sets CreateNamespace=true") {
			t.Errorf("set remote Action should say the option is already set: %q", d.Action)
		}
		if d.RemediationKind != "" {
			t.Errorf("remote remediation should be stripped, got %q", d.RemediationKind)
		}
	})

	t.Run("unset local keeps the suggestion (regression guard)", func(t *testing.T) {
		d := Detection{}
		applyArgoOperationDiagnosis(&d, app(false, false), msg)
		if !strings.Contains(d.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("unset Cause should still advise enabling the option: %q", d.Cause)
		}
		if d.RemediationKind != diagnose.RemediationCreateNamespace {
			t.Errorf("unset local should keep the one-click remediation, got %q", d.RemediationKind)
		}
	})

	t.Run("unset remote keeps the add-the-option action", func(t *testing.T) {
		d := Detection{}
		applyArgoOperationDiagnosis(&d, app(false, true), msg)
		if !strings.Contains(d.Action, addOptionAdvice) {
			t.Errorf("unset remote Action should offer the option: %q", d.Action)
		}
	})
}

func TestDetectArgoAppProblems_ProactiveSyncWindowParityAndRBACGate(t *testing.T) {
	now := time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC) // Monday 11:30 UTC
	src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
	mkApp := func(syncStatus string, postApplyDrift bool) *unstructured.Unstructured {
		status := map[string]any{
			"controllerNamespace": "argocd",
			"health":              map[string]any{"status": "Healthy"},
			"sync":                map[string]any{"status": syncStatus, "revision": "rev-1", "comparedTo": map[string]any{"source": src}},
			"reconciledAt":        now.Add(-2 * time.Minute).Format(time.RFC3339),
		}
		if postApplyDrift {
			status["operationState"] = map[string]any{
				"phase":      "Succeeded",
				"syncResult": map[string]any{"revision": "rev-1", "source": src},
			}
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"name": "billing", "namespace": "argocd", "uid": "uid-billing"},
			"spec": map[string]any{
				"project":     "prod",
				"source":      src,
				"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
				"syncPolicy":  map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}},
			},
			"status": status,
		}}
	}
	denyProj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "AppProject",
		"metadata":   map[string]any{"name": "prod", "namespace": "argocd"},
		"spec": map[string]any{"syncWindows": []any{map[string]any{
			"kind": "deny", "schedule": "0 9 * * 1-5", "duration": "8h",
			"applications": []any{"billing"}, "manualSync": false,
			"description": "Business hours freeze",
		}}},
	}}
	projects := map[string]*unstructured.Unstructured{"argocd/prod": denyProj}

	t.Run("OutOfSync with sustained post-apply drift marks StuckDriftLoop ExpectedWhenVerified and emits SyncWindowBlocked", func(t *testing.T) {
		tr := newArgoDriftTracker()
		tr.observe(types.UID("uid-billing"), true, now.Add(-10*time.Minute))
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("OutOfSync", true)}, projects, tr, now)
		if len(got) != 2 {
			t.Fatalf("expected baseline ExpectedWhenVerified StuckDriftLoop + SyncWindowBlocked, got %+v", got)
		}
		stuck, ok1 := findDetectionReason(got, "StuckDriftLoop")
		win, ok2 := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok1 || !ok2 {
			t.Fatalf("missing expected rows: %+v", got)
		}
		if !stuck.ExpectedWhenVerified || stuck.Degraded == nil || len(stuck.RequiredReads) != 1 || stuck.RequiredReads[0].Resource != "appprojects" || !stuck.RequiredReads[0].Exact {
			t.Fatalf("StuckDriftLoop must degrade cleanly when caller lacks AppProject RBAC: %+v", stuck)
		}
		if win.Severity != "warning" || win.Degraded != nil || len(win.RequiredReads) != 1 || !strings.Contains(win.Message, "17:00 UTC (2026-06-01)") || !strings.Contains(win.Cause, "drifted again") || !win.OnsetUnknown {
			t.Fatalf("unexpected SyncWindowBlocked detection (must keep OnsetUnknown=true): %+v", win)
		}
	})

	t.Run("confirmed StuckDriftLoop survives a newly added 24h emergency freeze", func(t *testing.T) {
		tr := newArgoDriftTracker()
		// Observed drifting for 10m under a readable permissive AppProject (no
		// blocking sync window yet) → StuckDriftLoop confirmed.
		openProj := denyProj.DeepCopy()
		unstructured.RemoveNestedField(openProj.Object, "spec", "syncWindows")
		tr.observe(types.UID("uid-billing"), true, now.Add(-10*time.Minute))
		beforeFreeze := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("OutOfSync", true)}, map[string]*unstructured.Unstructured{"argocd/prod": openProj}, tr, now)
		if _, ok := findDetectionReason(beforeFreeze, "StuckDriftLoop"); !ok {
			t.Fatalf("expected StuckDriftLoop before freeze: %+v", beforeFreeze)
		}
		if _, confirmed := tr.driftState(types.UID("uid-billing")); !confirmed {
			t.Fatal("expected tracker to record confirmed StuckDriftLoop after definitive AutoAllowed verdict")
		}

		// Admin now adds an all-day emergency freeze covering both past and now.
		emergencyProj := denyProj.DeepCopy()
		_ = unstructured.SetNestedSlice(emergencyProj.Object, []any{map[string]any{
			"kind": "deny", "schedule": "0 0 * * *", "duration": "24h", "applications": []any{"billing"}, "manualSync": false,
		}}, "spec", "syncWindows")
		afterFreeze := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("OutOfSync", true)}, map[string]*unstructured.Unstructured{"argocd/prod": emergencyProj}, tr, now.Add(time.Minute))
		stuck, ok1 := findDetectionReason(afterFreeze, "StuckDriftLoop")
		win, ok2 := findDetectionReason(afterFreeze, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok1 || !ok2 {
			t.Fatalf("expected both StuckDriftLoop and SyncWindowBlocked after new freeze, got %+v", afterFreeze)
		}
		if stuck.ExpectedWhenVerified {
			t.Fatalf("previously confirmed StuckDriftLoop must NOT be erased by a newly added freeze: %+v", stuck)
		}
		if !win.OnsetUnknown {
			t.Fatalf("SyncWindowBlocked must keep OnsetUnknown=true: %+v", win)
		}
	})

	t.Run("unavailable or indeterminate policy does not prematurely confirm StuckDriftLoop", func(t *testing.T) {
		tr := newArgoDriftTracker()
		// Drift began inside the 09:00-17:00 freeze (at 11:20).
		tr.observe(types.UID("uid-billing"), true, now.Add(-10*time.Minute))
		// First tick runs while AppProjects informer has not synced yet (nil map).
		_ = detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("OutOfSync", true)}, nil, tr, now)
		if _, confirmed := tr.driftState(types.UID("uid-billing")); confirmed {
			t.Fatal("unavailable AppProjects cache must NOT permanently confirm StuckDriftLoop")
		}
		// Second tick runs while ConfigMaps informer has not synced yet (unknown globals).
		openProj := denyProj.DeepCopy()
		unstructured.RemoveNestedField(openProj.Object, "spec", "syncWindows")
		_ = detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{mkApp("OutOfSync", true)},
			map[string]*unstructured.Unstructured{"argocd/prod": openProj},
			map[string]argoGlobalProjectsEntry{"argocd": {unknown: true}},
			tr,
			now,
		)
		if _, confirmed := tr.driftState(types.UID("uid-billing")); confirmed {
			t.Fatal("indeterminate globalProjects state must NOT permanently confirm StuckDriftLoop")
		}
		// Once the real freeze project loads, StuckDriftLoop is properly suppressed.
		afterLoad := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("OutOfSync", true)}, projects, tr, now.Add(time.Minute))
		stuck, ok := findDetectionReason(afterLoad, "StuckDriftLoop")
		if !ok || !stuck.ExpectedWhenVerified {
			t.Fatalf("expected freeze to suppress false StuckDriftLoop after caches warm up, got %+v", afterLoad)
		}
	})

	t.Run("StuckDriftLoop already established before freeze stays critical alongside SyncWindowBlocked", func(t *testing.T) {
		// Freeze starts 09:00 UTC; drift started at 08:30 UTC (auto-sync allowed through 08:35+).
		at0930 := time.Date(2026, 6, 1, 9, 30, 0, 0, time.UTC)
		tr := newArgoDriftTracker()
		tr.observe(types.UID("uid-billing"), true, time.Date(2026, 6, 1, 8, 30, 0, 0, time.UTC))
		app := mkApp("OutOfSync", true)
		_ = unstructured.SetNestedField(app.Object, at0930.Add(-2*time.Minute).Format(time.RFC3339), "status", "reconciledAt")
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{app}, projects, tr, at0930)
		stuck, ok1 := findDetectionReason(got, "StuckDriftLoop")
		win, ok2 := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok1 || !ok2 {
			t.Fatalf("expected both StuckDriftLoop and SyncWindowBlocked, got %+v", got)
		}
		if stuck.ExpectedWhenVerified {
			t.Fatalf("pre-freeze StuckDriftLoop must NOT be suppressed when freeze starts: %+v", stuck)
		}
		if win.Severity != "warning" {
			t.Fatalf("expected SyncWindowBlocked context warning, got %+v", win)
		}
	})

	t.Run("manual OutOfSync app under full deny emits SyncWindowBlocked and gates OutOfSyncManual", func(t *testing.T) {
		manualApp := mkApp("OutOfSync", false)
		unstructured.RemoveNestedField(manualApp.Object, "spec", "syncPolicy")
		tr := newArgoDriftTracker()
		tr.observe(types.UID("uid-billing"), true, now.Add(-25*time.Hour))
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{manualApp}, projects, tr, now)
		win, ok1 := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		manual, ok2 := findDetectionReason(got, "OutOfSyncManual")
		if !ok1 || !ok2 {
			t.Fatalf("expected SyncWindowBlocked and RBAC-gated OutOfSyncManual, got %+v", got)
		}
		if win.Severity != "warning" || !strings.Contains(win.Message, "17:00 UTC (2026-06-01)") {
			t.Fatalf("unexpected manual SyncWindowBlocked: %+v", win)
		}
		if !manual.ExpectedWhenVerified || manual.Degraded == nil || len(manual.RequiredReads) != 1 {
			t.Fatalf("OutOfSyncManual should suppress for callers authorized to read AppProject: %+v", manual)
		}
	})

	t.Run("failed operation during full deny emits SyncWindowBlocked alongside OperationFailed", func(t *testing.T) {
		failedApp := mkApp("OutOfSync", false)
		_ = unstructured.SetNestedMap(failedApp.Object, map[string]any{
			"phase":   "Failed",
			"message": "one or more objects failed to apply",
		}, "status", "operationState")
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{failedApp}, projects, nil, now)
		if _, ok := findDetectionReason(got, "OperationFailed"); !ok {
			t.Fatalf("missing OperationFailed: %+v", got)
		}
		if _, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked); !ok {
			t.Fatalf("expected SyncWindowBlocked alongside OperationFailed: %+v", got)
		}
	})

	t.Run("global project deny inherited from argocd-cm requires both appprojects and configmaps RBAC", func(t *testing.T) {
		childProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"name": "prod", "namespace": "argocd", "labels": map[string]any{"env": "prod"}},
			"spec":       map[string]any{},
		}}
		globalProj := denyProj.DeepCopy()
		globalProj.SetName("global-prod")
		rules, err := gitops.ParseArgoGlobalProjects(map[string]string{
			"globalProjects": "- projectName: global-prod\n  labelSelector:\n    matchLabels:\n      env: prod\n",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{mkApp("OutOfSync", false)},
			map[string]*unstructured.Unstructured{"argocd/prod": childProj, "argocd/global-prod": globalProj},
			map[string]argoGlobalProjectsEntry{"argocd": {rules: rules}},
			nil,
			now,
		)
		win, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok {
			t.Fatalf("expected SyncWindowBlocked from global project, got %+v", got)
		}
		if len(win.RequiredReads) != 2 || win.RequiredReads[0].Resource != "appprojects" || win.RequiredReads[1].Resource != "configmaps" {
			t.Fatalf("expected exact RequiredReads for appprojects + configmaps, got %+v", win.RequiredReads)
		}
		// Local active full deny with argocd-cm also consulted degrades cleanly to
		// an AppProject-only verdict without reopening time when ConfigMap read is denied.
		gotLocal := detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{mkApp("OutOfSync", false)},
			map[string]*unstructured.Unstructured{"argocd/prod": denyProj},
			map[string]argoGlobalProjectsEntry{"argocd": {}},
			nil,
			now,
		)
		baseOut, okBase := findDetectionReason(gotLocal, "OutOfSync")
		winLocal, okWin := findDetectionReason(gotLocal, gitopsinsights.ReasonSyncWindowBlocked)
		if !okBase || !okWin {
			t.Fatalf("expected OutOfSync + SyncWindowBlocked, got %+v", gotLocal)
		}
		if len(baseOut.RequiredReads) != 1 || baseOut.RequiredReads[0].Resource != "appprojects" {
			t.Fatalf("base OutOfSync should suppress on appprojects read alone when local full deny settles verdict: %+v", baseOut)
		}
		if winLocal.Degraded == nil || len(winLocal.Degraded.RequiredReads) != 1 || winLocal.Degraded.RequiredReads[0].Resource != "appprojects" || strings.Contains(winLocal.Degraded.Message, "17:00 UTC") {
			t.Fatalf("SyncWindowBlocked should carry AppProject-only degraded local verdict without reopening time: %+v", winLocal.Degraded)
		}
	})

	t.Run("healthy Synced app in normal deny window emits no cluster issue", func(t *testing.T) {
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("Synced", false)}, projects, nil, now)
		if len(got) != 0 {
			t.Fatalf("healthy Synced app in normal deny window must not emit cluster issues, got %+v", got)
		}
	})

	t.Run("malformed matching AppProject syncWindow emits SyncWindowBlocked warning even on Synced app", func(t *testing.T) {
		badProj := denyProj.DeepCopy()
		_ = unstructured.SetNestedSlice(badProj.Object, []any{map[string]any{
			"kind": "deny", "schedule": "bad-cron", "duration": "8h", "applications": []any{"billing"},
		}}, "spec", "syncWindows")
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{mkApp("Synced", false)}, map[string]*unstructured.Unstructured{"argocd/prod": badProj}, nil, now)
		win, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok || win.Severity != "warning" || !strings.Contains(win.Message, "invalid sync window") {
			t.Fatalf("expected SyncWindowBlocked warning for invalid schedule, got %+v", got)
		}
	})

	t.Run("HealthMissing and HealthDegraded apps still surface active SyncWindowBlocked when OutOfSync", func(t *testing.T) {
		for _, tc := range []struct {
			health     string
			wantReason string
		}{
			{"Missing", "HealthMissing"},
			{"Degraded", "HealthDegraded"},
		} {
			app := mkApp("OutOfSync", false)
			_ = unstructured.SetNestedField(app.Object, tc.health, "status", "health", "status")
			got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{app}, projects, nil, now)
			if _, ok := findDetectionReason(got, tc.wantReason); !ok {
				t.Fatalf("health=%s missing %s: %+v", tc.health, tc.wantReason, got)
			}
			if _, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked); !ok {
				t.Fatalf("health=%s OutOfSync app must also surface SyncWindowBlocked, got %+v", tc.health, got)
			}
		}
	})

	t.Run("auto-only deny transitioning to full deny has no duplicate phrase and global project is named in headline", func(t *testing.T) {
		// 11:00 UTC: auto-only deny 09:00-17:00 + stricter full deny starting 12:00.
		childProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"name": "prod", "namespace": "argocd", "labels": map[string]any{"env": "prod"}},
			"spec":       map[string]any{},
		}}
		globalProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"name": "global-freeze", "namespace": "argocd"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 9 * * 1-5", "duration": "8h", "applications": []any{"billing"}, "manualSync": true},
				map[string]any{"kind": "deny", "schedule": "0 12 * * 1-5", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
			}},
		}}
		rules, err := gitops.ParseArgoGlobalProjects(map[string]string{
			"globalProjects": "- projectName: global-freeze\n  labelSelector:\n    matchLabels:\n      env: prod\n",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{mkApp("OutOfSync", false)},
			map[string]*unstructured.Unstructured{"argocd/prod": childProj, "argocd/global-freeze": globalProj},
			map[string]argoGlobalProjectsEntry{"argocd": {rules: rules}},
			nil,
			now,
		)
		win, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok {
			t.Fatalf("expected SyncWindowBlocked, got %+v", got)
		}
		if !strings.Contains(win.Message, `global AppProject "global-freeze"`) {
			t.Fatalf("expected headline to name owning global project, got %q", win.Message)
		}
		if strings.Count(win.Message, "manual sync is allowed") != 1 {
			t.Fatalf("expected no duplicate 'manual sync is allowed' phrase, got %q", win.Message)
		}
	})

	t.Run("Synced app with valid local full deny and malformed inherited global window does not leak degraded warning to configmaps-denied callers", func(t *testing.T) {
		localValidDeny := denyProj.DeepCopy()
		localValidDeny.SetLabels(map[string]string{"env": "prod"})
		brokenGlobal := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"name": "global-broken", "namespace": "argocd"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "not a cron", "duration": "2h", "applications": []any{"billing"}},
			}},
		}}
		rules, err := gitops.ParseArgoGlobalProjects(map[string]string{
			"globalProjects": "- projectName: global-broken\n  labelSelector:\n    matchLabels:\n      env: prod\n",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{mkApp("Synced", false)},
			map[string]*unstructured.Unstructured{"argocd/prod": localValidDeny, "argocd/global-broken": brokenGlobal},
			map[string]argoGlobalProjectsEntry{"argocd": {rules: rules}},
			nil,
			now,
		)
		win, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !ok {
			t.Fatalf("expected SyncWindowBlocked for full-access caller on malformed global window, got %+v", got)
		}
		if win.Degraded != nil {
			t.Fatalf("Synced app with valid local full deny must NOT attach local degraded SyncWindowBlocked (would leak hidden global error): %+v", win.Degraded)
		}
	})

	t.Run("intermediate scan between two freezes does not confirm StuckDriftLoop", func(t *testing.T) {
		proj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"name": "prod", "namespace": "argocd"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 9 * * *", "duration": "3m", "applications": []any{"billing"}},
				map[string]any{"kind": "deny", "schedule": "5 9 * * *", "duration": "55m", "applications": []any{"billing"}},
			}},
		}}
		app := mkApp("OutOfSync", true)
		tracker := newArgoDriftTracker()
		// Drift observed at 08:59 (before 09:00-09:03 deny).
		t0 := time.Date(2026, 6, 1, 8, 59, 0, 0, time.UTC)
		_ = unstructured.SetNestedField(app.Object, t0.Add(-1*time.Minute).Format(time.RFC3339), "status", "reconciledAt")
		_ = detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{app}, map[string]*unstructured.Unstructured{"argocd/prod": proj}, tracker, t0)

		// Intermediate scan at 09:04 (5m total elapsed, currently open, but interrupted by 09:00-09:03 deny):
		// must NOT permanently lock in stuckLoopConfirmed=true!
		tMid := time.Date(2026, 6, 1, 9, 4, 0, 0, time.UTC)
		_ = unstructured.SetNestedField(app.Object, tMid.Add(-30*time.Second).Format(time.RFC3339), "status", "reconciledAt")
		_ = detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{app}, map[string]*unstructured.Unstructured{"argocd/prod": proj}, tracker, tMid)
		if _, confirmed := tracker.driftState(app.GetUID()); confirmed {
			t.Fatal("intermediate scan at 09:04 after 09:00-09:03 freeze must not confirm StuckDriftLoop")
		}

		// Scan during the 09:05 deny must keep StuckDriftLoop ExpectedWhenVerified (suppressed).
		tFreeze := time.Date(2026, 6, 1, 9, 6, 0, 0, time.UTC)
		_ = unstructured.SetNestedField(app.Object, tFreeze.Add(-30*time.Second).Format(time.RFC3339), "status", "reconciledAt")
		gotFreeze := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{app}, map[string]*unstructured.Unstructured{"argocd/prod": proj}, tracker, tFreeze)
		stuck, ok := findDetectionReason(gotFreeze, "StuckDriftLoop")
		if !ok || !stuck.ExpectedWhenVerified {
			t.Fatalf("expected StuckDriftLoop to remain ExpectedWhenVerified during 09:06 freeze, got %+v", gotFreeze)
		}
	})

	t.Run("unknown argocd-cm still gates StuckDriftLoop suppression on configmaps read", func(t *testing.T) {
		app := mkApp("OutOfSync", true)
		tracker := newArgoDriftTracker()
		tracker.observe(app.GetUID(), true, now.Add(-10*time.Minute))
		got := detectArgoAppProblemsWithProjectsAndGlobals(
			[]*unstructured.Unstructured{app},
			map[string]*unstructured.Unstructured{"argocd/prod": denyProj},
			map[string]argoGlobalProjectsEntry{"argocd": {unknown: true}},
			tracker,
			now,
		)
		stuck, okStuck := findDetectionReason(got, "StuckDriftLoop")
		win, okWin := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked)
		if !okStuck || !okWin {
			t.Fatalf("expected StuckDriftLoop + SyncWindowBlocked, got %+v", got)
		}
		if len(stuck.RequiredReads) != 2 || stuck.RequiredReads[1].Resource != "configmaps" {
			t.Fatalf("StuckDriftLoop suppression must still require configmaps read when argocd-cm is unknown, got %+v", stuck.RequiredReads)
		}
		if len(win.RequiredReads) != 1 || win.RequiredReads[0].Resource != "appprojects" {
			t.Fatalf("local-only SyncWindowBlocked should require only appprojects read, got %+v", win.RequiredReads)
		}
	})

	t.Run("Progressing app still surfaces invalid or blocking sync window when eligible", func(t *testing.T) {
		progApp := mkApp("OutOfSync", false)
		_ = unstructured.SetNestedField(progApp.Object, "Progressing", "status", "health", "status")
		got := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{progApp}, projects, nil, now)
		if _, ok := findDetectionReason(got, gitopsinsights.ReasonSyncWindowBlocked); !ok {
			t.Fatalf("Progressing OutOfSync app during active deny must surface SyncWindowBlocked, got %+v", got)
		}
		// Synced Progressing app with a valid window emits nothing (no rollout noise).
		progSynced := mkApp("Synced", false)
		_ = unstructured.SetNestedField(progSynced.Object, "Progressing", "status", "health", "status")
		if gotSynced := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{progSynced}, projects, nil, now); len(gotSynced) != 0 {
			t.Fatalf("Synced Progressing app with valid window must emit no issues, got %+v", gotSynced)
		}
	})

	t.Run("HealthMissing uses window-aware action with RBAC degraded fallback", func(t *testing.T) {
		missingApp := mkApp("OutOfSync", true)
		_ = unstructured.SetNestedField(missingApp.Object, "Missing", "status", "health", "status")

		// Full deny: advises waiting for the sync window, not syncing immediately,
		// while preserving the baseline "Sync the Application..." degraded copy.
		gotFull := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{missingApp}, projects, nil, now)
		hm, ok := findDetectionReason(gotFull, "HealthMissing")
		if !ok {
			t.Fatalf("expected HealthMissing, got %+v", gotFull)
		}
		if !strings.Contains(hm.Action, "blocked by an active sync window") {
			t.Fatalf("expected window-aware full-deny HealthMissing action, got %q", hm.Action)
		}
		if len(hm.RequiredReads) != 1 || hm.RequiredReads[0].Resource != "appprojects" {
			t.Fatalf("HealthMissing must gate window-aware action on appprojects RBAC, got %+v", hm.RequiredReads)
		}
		if hm.Degraded == nil || !strings.Contains(hm.Degraded.Action, "Sync the Application") || !hm.Degraded.KeepSubjectOnset {
			t.Fatalf("expected baseline degraded fallback for callers denied appprojects RBAC, got %+v", hm.Degraded)
		}

		// Manual-allowed deny: notes auto-sync is paused and manual sync can recreate resources.
		manualProj := denyProj.DeepCopy()
		_ = unstructured.SetNestedSlice(manualProj.Object, []any{map[string]any{
			"kind": "deny", "schedule": "0 9 * * *", "duration": "8h", "applications": []any{"billing"}, "manualSync": true,
		}}, "spec", "syncWindows")
		gotManual := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{missingApp}, map[string]*unstructured.Unstructured{"argocd/prod": manualProj}, nil, now)
		hmManual, ok := findDetectionReason(gotManual, "HealthMissing")
		if !ok || !strings.Contains(hmManual.Action, "Trigger a manual sync") {
			t.Fatalf("expected manual-sync HealthMissing guidance, got %+v", hmManual)
		}

		// When selfHeal is off and the current revision was already applied,
		// waiting for the window won't recreate deleted resources automatically.
		noSelfHealApp := missingApp.DeepCopy()
		_ = unstructured.SetNestedField(noSelfHealApp.Object, false, "spec", "syncPolicy", "automated", "selfHeal")
		gotNoSelfHeal := detectArgoAppProblemsWithProjects([]*unstructured.Unstructured{noSelfHealApp}, map[string]*unstructured.Unstructured{"argocd/prod": manualProj}, nil, now)
		hmNoSH, ok := findDetectionReason(gotNoSelfHeal, "HealthMissing")
		if !ok || !strings.Contains(hmNoSH.Action, "Self-heal is off") {
			t.Fatalf("expected self-heal-off HealthMissing guidance, got %+v", hmNoSH)
		}
	})
}

func detectArgoAppProblemsWithProjects(apps []*unstructured.Unstructured, appProjects map[string]*unstructured.Unstructured, tracker *argoDriftTracker, now time.Time) []Detection {
	return detectArgoAppProblemsWithProjectsAndGlobals(apps, appProjects, nil, tracker, now)
}
