package insights

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/gitops/diagnose"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
)

// argoApp builds a minimal Argo Application *unstructured.Unstructured for
// tests. Pass status as a nested map; tests that care about specific fields
// override entries directly.
func argoApp(status map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "billing"},
		"spec":       map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}},
		"status":     status,
	}}
}

func TestBuildIssuesArgoFailedOperationProducesCritical(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": "context deadline exceeded",
		},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	got := issues[0]
	if got.Severity != "critical" || got.Scope != "operation" || got.Reason != "Failed" {
		t.Fatalf("unexpected issue: %+v", got)
	}
	if got.Message != "context deadline exceeded" {
		t.Fatalf("expected message to be carried through, got %q", got.Message)
	}
}

func TestBuildArgoCleansControllerMessages(t *testing.T) {
	rawOperation := "rpc error: code = Unknown desc = app path does not exist"
	rawResource := "rpc error: code = Unknown desc = resource hook failed"
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":     "Failed",
			"message":   rawOperation,
			"startedAt": "2026-05-03T12:00:00Z",
		},
		"resources": []any{
			map[string]any{
				"group":     "apps",
				"kind":      "Deployment",
				"namespace": "apps",
				"name":      "api",
				"status":    "OutOfSync",
				"syncResult": map[string]any{
					"status":  "SyncFailed",
					"message": rawResource,
				},
			},
		},
	})

	got := Build(root, nil, nil)
	if got.Summary.OperationMessage != "app path does not exist" {
		t.Fatalf("summary operation message = %q, want cleaned app path error", got.Summary.OperationMessage)
	}
	if got.Summary.RawOperationMessage != rawOperation {
		t.Fatalf("summary raw operation message = %q, want %q", got.Summary.RawOperationMessage, rawOperation)
	}
	var opIssue *Issue
	for i := range got.Issues {
		if got.Issues[i].Scope == ScopeOperation {
			opIssue = &got.Issues[i]
			break
		}
	}
	if opIssue == nil || opIssue.Message != "app path does not exist" {
		t.Fatalf("operation issue did not carry cleaned message: %+v", got.Issues)
	}
	if opIssue.RawMessage != rawOperation {
		t.Fatalf("operation issue raw message = %q, want %q", opIssue.RawMessage, rawOperation)
	}
	if len(got.History) != 1 || got.History[0].Message != "app path does not exist" {
		t.Fatalf("history did not carry cleaned message: %+v", got.History)
	}
	if got.History[0].RawMessage != rawOperation {
		t.Fatalf("history raw message = %q, want %q", got.History[0].RawMessage, rawOperation)
	}
	if len(got.Changes) != 1 || got.Changes[0].SyncError != "resource hook failed" {
		t.Fatalf("resource change did not carry cleaned sync error: %+v", got.Changes)
	}
	if got.Changes[0].RawSyncError != rawResource {
		t.Fatalf("resource change raw sync error = %q, want %q", got.Changes[0].RawSyncError, rawResource)
	}
	for _, msg := range []string{
		got.Summary.OperationMessage,
		opIssue.Message,
		got.History[0].Message,
		got.Changes[0].SyncError,
	} {
		if strings.Contains(msg, "rpc error") || strings.Contains(msg, "Unknown desc") {
			t.Fatalf("Argo controller message leaked gRPC envelope: %q", msg)
		}
	}
}

func TestBuildIssuesArgoRunningOperationProducesInfo(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{"phase": "Running"},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if issues[0].Severity != "info" {
		t.Fatalf("expected info severity for Running, got %q", issues[0].Severity)
	}
}

func TestBuildIssuesArgoSortsCriticalBeforeWarning(t *testing.T) {
	// A Degraded resource (critical, resource scope) plus an app-level
	// ManualDrift warning (OutOfSync with auto-sync off). The detector chain
	// appends the warning first; the severity-stable sort must hoist the
	// critical resource issue above it.
	root := argoApp(map[string]any{
		"sync": map[string]any{"status": "OutOfSync"},
		"resources": []any{
			map[string]any{
				"kind":   "Deployment",
				"name":   "auth",
				"health": map[string]any{"status": "Degraded"},
				"status": "Synced",
			},
		},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues, got %d (%+v)", len(issues), issues)
	}
	if issues[0].Severity != "critical" {
		t.Fatalf("expected critical first, got %q (%+v)", issues[0].Severity, issues[0])
	}
	if issues[1].Severity != "warning" {
		t.Fatalf("expected warning second, got %q (%+v)", issues[1].Severity, issues[1])
	}
}

func TestBuildIssuesFluxStalledConditionProducesCritical(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "apps"},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Stalled", "status": "True", "reason": "DependencyNotReady", "message": "depends on missing source"},
			},
		},
	}}
	issues := buildIssues(root, nil, "fluxcd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if issues[0].Severity != "critical" {
		t.Fatalf("expected critical, got %q", issues[0].Severity)
	}
	if issues[0].Reason != "DependencyNotReady" {
		t.Fatalf("expected reason from condition, got %q", issues[0].Reason)
	}
}

func TestBuildIssuesDegradedTreeFallsThroughOnQuietRoot(t *testing.T) {
	// No conditions on root → no per-resource issues. Tree summary reports
	// degraded counts → the fallback "DegradedResources" warning fires.
	root := argoApp(map[string]any{})
	tree := &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 3}}
	issues := buildIssues(root, tree, "argocd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected fallback warning, got %d issues", len(issues))
	}
	if issues[0].Reason != "DegradedResources" {
		t.Fatalf("expected DegradedResources fallback, got %q", issues[0].Reason)
	}
}

func TestBuildIssuesDegradedTreeSuppressedWhenIssuesPresent(t *testing.T) {
	// If the root already produced an issue, the tree-level fallback should not fire.
	root := argoApp(map[string]any{
		"operationState": map[string]any{"phase": "Failed"},
	})
	tree := &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 3}}
	issues := buildIssues(root, tree, "argocd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected only the operation issue, got %d", len(issues))
	}
	if issues[0].Scope != "operation" {
		t.Fatalf("expected operation issue to win, got %q", issues[0].Scope)
	}
}

// describeArgoAutoSync produces user-visible chip labels — pin every state
// the function should emit so a rename of "Manual" / "Auto · prune" etc.
// requires intentional test updates rather than silently changing UX.
func TestDescribeArgoAutoSync(t *testing.T) {
	cases := []struct {
		name string
		spec map[string]any
		want string
	}{
		{name: "no automated → Manual", spec: map[string]any{"syncPolicy": map[string]any{}}, want: "Manual"},
		{name: "no syncPolicy at all → Manual", spec: map[string]any{}, want: "Manual"},
		{name: "automated empty → Auto", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{}}}, want: "Auto"},
		{name: "automated prune only → Auto · prune", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": true}}}, want: "Auto · prune"},
		{name: "automated selfHeal only → Auto · self-heal", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"selfHeal": true}}}, want: "Auto · self-heal"},
		{name: "automated prune + selfHeal → Auto · prune · self-heal", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}}}, want: "Auto · prune · self-heal"},
		// Bool-typed-as-string defensiveness: Argo's CRD schema enforces bool,
		// but unstructured paths can deliver string "true" if a webhook or
		// admission controller mangles values. Without the type assertion
		// failing safely, we'd report "Auto · prune" for "prune": "true".
		{name: "string 'true' for prune treated as not-set → Auto", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": "true"}}}, want: "Auto"},
		{name: "false flags → Auto", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": false, "selfHeal": false}}}, want: "Auto"},
		// Argo CD 3.x keeps the block but switches automation off.
		{name: "enabled false → Manual", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"enabled": false, "prune": true, "selfHeal": true}}}, want: "Manual"},
		{name: "enabled true → Auto · prune", spec: map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"enabled": true, "prune": true}}}, want: "Auto · prune"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{"spec": tc.spec}}
			if got := describeArgoAutoSync(root); got != tc.want {
				t.Fatalf("describeArgoAutoSync = %q, want %q", got, tc.want)
			}
		})
	}
}

// An ApplicationSet's spec.syncPolicy controls how generated Applications are
// created and deleted; it never carries `automated`. Read as an Application's
// policy it yields "Manual" for every ApplicationSet, which the detail header
// and the rollback gating both consume as a real sync mode.
func TestDescribeArgoAutoSyncApplicationSet(t *testing.T) {
	cases := []struct {
		name string
		spec map[string]any
	}{
		{name: "no syncPolicy", spec: map[string]any{}},
		{name: "applicationsSync policy is not a sync mode", spec: map[string]any{
			"syncPolicy": map[string]any{"applicationsSync": "create-update"},
		}},
		{name: "template automated belongs to generated apps, not the set", spec: map[string]any{
			"template": map[string]any{"spec": map[string]any{
				"syncPolicy": map[string]any{"automated": map[string]any{"prune": true}},
			}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{
				"kind": "ApplicationSet",
				"spec": tc.spec,
			}}
			if got := describeArgoAutoSync(root); got != "" {
				t.Fatalf("describeArgoAutoSync = %q, want empty for an ApplicationSet", got)
			}
		})
	}
}

// Rollback is offered only when a history entry records the source(s) a
// rollback syncs back to; multi-source entries carry `revisions`, not
// `revision`.
func TestBuildCapabilitiesArgoRollback(t *testing.T) {
	cases := []struct {
		name    string
		history []any
		want    bool
	}{
		{name: "no history", history: nil, want: false},
		{name: "single-source entry", history: []any{map[string]any{"id": int64(0), "revision": "abc", "source": map[string]any{"repoURL": "https://example.com/repo"}}}, want: true},
		{name: "multi-source entry", history: []any{map[string]any{"id": int64(0), "revisions": []any{"a", "b"}, "sources": []any{map[string]any{"repoURL": "https://example.com/a"}, map[string]any{"repoURL": "https://example.com/b"}}, "source": map[string]any{"repoURL": ""}}}, want: true},
		{name: "entry without a source", history: []any{map[string]any{"id": int64(0), "revision": "abc"}}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{
				"kind":   "Application",
				"status": map[string]any{"history": tc.history},
			}}
			if got := buildCapabilities(root, "argocd").Rollback; got != tc.want {
				t.Fatalf("Rollback capability = %v, want %v", got, tc.want)
			}
		})
	}
}

// An Application with the same shape must keep reporting its real mode.
func TestDescribeArgoAutoSyncApplicationUnaffected(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"kind": "Application",
		"spec": map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": true}}},
	}}
	if got := describeArgoAutoSync(root); got != "Auto · prune" {
		t.Fatalf("describeArgoAutoSync = %q, want %q", got, "Auto · prune")
	}
}

// argoResourceChanges' syncResult-status gating decides whether a per-resource
// failure message surfaces in the UI as a red SyncError. Pin the contract so
// a future refactor that simplifies the status check (e.g. `if status != ""`)
// doesn't accidentally hide pre-apply failures or leak success messages.
func TestArgoResourceChangesSyncResultGating(t *testing.T) {
	cases := []struct {
		name        string
		syncResult  map[string]any
		wantSyncErr string
		wantHook    string
	}{
		{name: "SyncFailed status → message surfaced", syncResult: map[string]any{"status": "SyncFailed", "message": "boom"}, wantSyncErr: "boom"},
		{name: "Synced status → message suppressed", syncResult: map[string]any{"status": "Synced", "message": "ok"}, wantSyncErr: ""},
		{name: "Pruned status → message suppressed", syncResult: map[string]any{"status": "Pruned", "message": "removed"}, wantSyncErr: ""},
		{name: "empty status → message surfaced (pre-apply error case)", syncResult: map[string]any{"status": "", "message": "validation failed"}, wantSyncErr: "validation failed"},
		{name: "no status field → message surfaced", syncResult: map[string]any{"message": "schema error"}, wantSyncErr: "schema error"},
		{name: "hookPhase extracted regardless of status", syncResult: map[string]any{"status": "Synced", "hookPhase": "PostSync"}, wantSyncErr: "", wantHook: "PostSync"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := argoApp(map[string]any{
				"resources": []any{map[string]any{
					"kind":       "Deployment",
					"name":       "auth",
					"syncResult": tc.syncResult,
				}},
			})
			out := argoResourceChanges(root, nil, nil)
			if len(out) != 1 {
				t.Fatalf("expected 1 change, got %d", len(out))
			}
			if out[0].SyncError != tc.wantSyncErr {
				t.Fatalf("SyncError = %q, want %q", out[0].SyncError, tc.wantSyncErr)
			}
			if out[0].HookPhase != tc.wantHook {
				t.Fatalf("HookPhase = %q, want %q", out[0].HookPhase, tc.wantHook)
			}
		})
	}
}

// TestRemediationFromParsed_CreateNamespace pins the adapter that maps the
// vocabulary-neutral remediation primitives from pkg/gitops/diagnose onto the
// insights Remediation wire type. The pure parse-table coverage lives in
// pkg/gitops/diagnose; this asserts the one-click fix still reaches the
// failure card after the boundary crossing.
func TestRemediationFromParsed_CreateNamespace(t *testing.T) {
	parsed := diagnose.ParseArgoOperationError(`failed to create resource: namespaces "demo-broken-sync" not found`)
	got := remediationFromParsed(parsed)
	if got == nil {
		t.Fatalf("expected Remediation, got nil")
	}
	if got.Kind != RemediationCreateNamespace {
		t.Errorf("Kind = %q, want %q", got.Kind, RemediationCreateNamespace)
	}
	if got.Target != "demo-broken-sync" {
		t.Errorf("Target = %q, want %q", got.Target, "demo-broken-sync")
	}
	if err := got.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

// TestRemediationFromParsed_NoRemediation confirms a parsed failure without a
// structured fix yields a nil Remediation (the common case) rather than a
// broken button.
func TestRemediationFromParsed_NoRemediation(t *testing.T) {
	parsed := diagnose.ParseArgoOperationError(`Deployment.apps "billing" is forbidden: User "x" cannot patch resource`)
	if got := remediationFromParsed(parsed); got != nil {
		t.Errorf("remediationFromParsed = %+v, want nil for non-remediable failure", got)
	}
}

// TestFluxPhaseLabel pins the (status, reason) → outcome mapping used by
// Flux history rows. The substring matches are order-sensitive; a reorder
// (e.g. "error" before "succeed") could shadow "PartialSucceededError"-type
// reasons. The fallback paths ensure unknown reasons surface to the UI as
// the raw reason rather than an empty chip.
func TestFluxPhaseLabel(t *testing.T) {
	cases := []struct {
		status string
		reason string
		want   string
	}{
		{"True", "InstallSucceeded", "Succeeded"},
		{"True", "UpgradeSucceeded", "Succeeded"},
		{"False", "UpgradeFailed", "Failed"},
		{"False", "ArtifactFetchError", "Failed"},
		{"True", "Progressing", "Reconciling"},
		{"True", "Reconciling", "Reconciling"},
		{"True", "Suspended", "Suspended"},
		{"True", "WeirdNovelReason", "WeirdNovelReason"}, // unknown → raw reason
		{"True", "", "True"},                             // empty reason → status
		{"", "", ""},                                     // both empty → empty
	}
	for _, tc := range cases {
		if got := fluxPhaseLabel(tc.status, tc.reason); got != tc.want {
			t.Errorf("fluxPhaseLabel(%q, %q) = %q, want %q", tc.status, tc.reason, got, tc.want)
		}
	}
}

func TestRemediationValidate_RejectsEmptyTarget(t *testing.T) {
	r := &Remediation{Kind: RemediationCreateNamespace}
	if err := r.Validate(); err == nil {
		t.Errorf("Validate() on create-namespace with empty Target = nil, want error")
	}
}

// TestRemediationConstantMatchesDiagnose pins the cross-package contract: the
// issues-engine path ships diagnose.RemediationCreateNamespace while the
// insights path ships insights.RemediationCreateNamespace, and both must equal
// the literal the frontend dispatches on. This is the only package that can
// import both, so the equality assertion lives here.
func TestRemediationConstantMatchesDiagnose(t *testing.T) {
	if diagnose.RemediationCreateNamespace != string(RemediationCreateNamespace) {
		t.Errorf("diagnose.RemediationCreateNamespace=%q != insights.RemediationCreateNamespace=%q — one-click fix wiring would silently break",
			diagnose.RemediationCreateNamespace, string(RemediationCreateNamespace))
	}
}

func TestNewCreateNamespaceRemediation_NilOnEmpty(t *testing.T) {
	if r := NewCreateNamespaceRemediation("", "hint"); r != nil {
		t.Errorf("NewCreateNamespaceRemediation(\"\", …) = %v, want nil", r)
	}
	if r := NewCreateNamespaceRemediation("demo", "hint"); r == nil || r.Target != "demo" {
		t.Errorf("NewCreateNamespaceRemediation(\"demo\", …) = %v, want valid", r)
	}
}

func TestBuildIssuesSuppressesResourceIssueDuplicatedByOperationFailure(t *testing.T) {
	// When the operation message names CRD scaledjobs.keda.sh AND the
	// resources[] list also flags the same CRD as Missing, we want only
	// the operation issue. The resource issue is the same root cause from
	// a different angle and adds noise.
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": `error when patching "/dev/shm/foo": CustomResourceDefinition.apiextensions.k8s.io "scaledjobs.keda.sh" is invalid: metadata.annotations: Too long`,
		},
		"resources": []any{map[string]any{
			"kind":   "CustomResourceDefinition",
			"name":   "scaledjobs.keda.sh",
			"status": "OutOfSync",
			"health": map[string]any{"status": "Missing"},
		}},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	for _, iss := range issues {
		if iss.Scope == ScopeResource {
			for _, ref := range iss.Refs {
				if ref.Kind == "CustomResourceDefinition" && ref.Name == "scaledjobs.keda.sh" {
					t.Fatalf("expected the resource issue for the same CRD to be suppressed when the operation failure already names it; issues=%v", issues)
				}
			}
		}
	}
}

// TestBuildIssuesSuppressesResourceIssueForNamespacedKind pins the namespace
// projection used by the operation-message suppression. argoAffectedRefRE
// captures Kind+Name only — never a namespace — so the suppression key must
// be projected to the same shape on both sides. Earlier versions used refKey
// (which includes namespace) and silently failed to match any namespaced
// resource; only the CRD fixture in the test above passed.
func TestBuildIssuesSuppressesResourceIssueForNamespacedKind(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": `error when patching "/dev/shm/foo": Deployment.apps "guestbook-ui" is invalid: spec.replicas: Invalid value`,
		},
		"resources": []any{map[string]any{
			"kind":      "Deployment",
			"name":      "guestbook-ui",
			"namespace": "demo-healthy",
			"status":    "OutOfSync",
			"health":    map[string]any{"status": "Missing"},
		}},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	for _, iss := range issues {
		if iss.Scope == ScopeResource {
			for _, ref := range iss.Refs {
				if ref.Kind == "Deployment" && ref.Name == "guestbook-ui" && ref.Namespace == "demo-healthy" {
					t.Fatalf("expected namespaced Deployment issue to be suppressed by the operation failure that already names it; issues=%v", issues)
				}
			}
		}
	}
}

// TestBuildIssuesSuppressesEveryResourceInRemediatedNamespace pins the
// "missing-namespace remediation collapses downstream symptoms" path.
// When the parent op fails because namespace X doesn't exist, every Missing
// resource targeting X is just a derivative symptom of the same root cause —
// surfacing them turns one actionable issue into N+1 noisy rows.
func TestBuildIssuesSuppressesEveryResourceInRemediatedNamespace(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": `failed to create resource: namespaces "demo-broken-sync" not found`,
		},
		"resources": []any{
			map[string]any{"kind": "Deployment", "name": "guestbook-ui", "namespace": "demo-broken-sync", "status": "OutOfSync", "health": map[string]any{"status": "Missing"}},
			map[string]any{"kind": "Service", "name": "guestbook-ui", "namespace": "demo-broken-sync", "status": "OutOfSync", "health": map[string]any{"status": "Missing"}},
			// Control: a resource in a *different* namespace must still surface
			// — the suppression is namespace-scoped, not blanket.
			map[string]any{"kind": "Deployment", "name": "bystander", "namespace": "other-ns", "status": "OutOfSync", "health": map[string]any{"status": "Missing"}},
		},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	var brokenNsRefs []Ref
	var otherNsSeen bool
	for _, iss := range issues {
		if iss.Scope != ScopeResource {
			continue
		}
		for _, ref := range iss.Refs {
			switch ref.Namespace {
			case "demo-broken-sync":
				brokenNsRefs = append(brokenNsRefs, ref)
			case "other-ns":
				otherNsSeen = true
			}
		}
	}
	if len(brokenNsRefs) > 0 {
		t.Errorf("expected all resource issues in the remediated namespace to be suppressed; got: %v", brokenNsRefs)
	}
	if !otherNsSeen {
		t.Errorf("expected the bystander Deployment in other-ns to still surface (suppression is per-namespace, not blanket)")
	}
}

// stuckLoopApp builds an Argo Application in the stuck-drift state used
// across detector tests. Defaults match the user's actual cluster state
// (sync=OutOfSync, last operation Succeeded, recent reconcile, auto-sync
// with prune+selfHeal).
func stuckLoopApp(t *testing.T, opts ...func(*unstructured.Unstructured)) *unstructured.Unstructured {
	t.Helper()
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "x"},
		"spec": map[string]any{
			"syncPolicy": map[string]any{
				"automated": map[string]any{"prune": true, "selfHeal": true},
			},
		},
		"status": map[string]any{
			"sync":   map[string]any{"status": "OutOfSync", "revision": "current", "comparedTo": map[string]any{"source": map[string]any{"repoURL": "repo", "path": "app"}}},
			"health": map[string]any{"status": "Progressing"},
			"operationState": map[string]any{
				"phase":      "Succeeded",
				"message":    "successfully synced (all tasks run)",
				"syncResult": map[string]any{"revision": "current", "source": map[string]any{"repoURL": "repo", "path": "app"}},
			},
			"reconciledAt": time.Now().UTC().Format(time.RFC3339),
		},
	}}
	for _, opt := range opts {
		opt(app)
	}
	return app
}

func TestDetectStuckDriftLoop_FiresOnTextbookCase(t *testing.T) {
	got := detectStuckDriftLoop(stuckLoopApp(t))
	if got == nil {
		t.Fatal("expected stuck-loop issue, got nil")
	}
	if got.Reason != "StuckDriftLoop" || got.Severity != "critical" {
		t.Errorf("unexpected issue: %+v", got)
	}
	if !got.Stuck {
		t.Error("expected Stuck flag to be true")
	}
}

func TestDetectStuckDriftLoop_DoesNotFireForVariousReasons(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*unstructured.Unstructured)
	}{
		{
			name: "synced",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Synced", "status", "sync", "status")
			},
		},
		{
			name: "operation still running",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Running", "status", "operationState", "phase")
			},
		},
		{
			name: "operation failed (not stuck loop — it's a real failure)",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Failed", "status", "operationState", "phase")
			},
		},
		{
			name: "auto-sync disabled",
			mut: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "spec", "syncPolicy", "automated")
			},
		},
		{
			name: "stale reconcile (>30min)",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339), "status", "reconciledAt")
			},
		},
		{
			name: "no reconcile timestamp at all",
			mut: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "status", "reconciledAt")
			},
		},
		{
			// Auto-sync configured but self-heal off: persistent post-sync drift
			// is expected (Argo won't re-correct it), so this is not a loop —
			// detectAutoDriftSelfHealOff owns it.
			name: "auto-sync on but self-heal off",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "selfHeal")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := detectStuckDriftLoop(stuckLoopApp(t, tc.mut))
			if got != nil {
				t.Errorf("expected no issue, got %+v", got)
			}
		})
	}
}

func TestDetectAutoDriftSelfHealOff(t *testing.T) {
	cases := []struct {
		name     string
		mut      func(*unstructured.Unstructured)
		wantFire bool
	}{
		{
			name: "OutOfSync + auto-sync + self-heal off → fires",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "selfHeal")
			},
			wantFire: true,
		},
		{
			// stuckLoopApp defaults to selfHeal: true.
			name:     "OutOfSync + auto-sync + self-heal on → no fire (StuckDriftLoop owns it)",
			mut:      func(u *unstructured.Unstructured) {},
			wantFire: false,
		},
		{
			name: "OutOfSync + manual → no fire (ManualDrift owns it)",
			mut: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "spec", "syncPolicy", "automated")
			},
			wantFire: false,
		},
		{
			name: "OutOfSync + automated block with enabled false → no fire (ManualDrift owns it)",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "selfHeal")
				_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "enabled")
			},
			wantFire: false,
		},
		{
			name: "Synced + auto-sync + self-heal off → no fire",
			mut: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "selfHeal")
				_ = unstructured.SetNestedField(u.Object, "Synced", "status", "sync", "status")
			},
			wantFire: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := stuckLoopApp(t, tc.mut)
			got := detectAutoDriftSelfHealOff(root, argoSyncHazardAction(root))
			if (got != nil) != tc.wantFire {
				t.Errorf("fire = %v, want %v; issue=%+v", got != nil, tc.wantFire, got)
			}
			if got != nil && got.Reason != "SelfHealDisabled" {
				t.Errorf("Reason = %q, want SelfHealDisabled", got.Reason)
			}
		})
	}
}

// The gap that dropping per-resource OutOfSync issues could otherwise open:
// auto-sync configured but self-heal off + an OutOfSync app. No per-resource
// issue is emitted for plain drift, so the app-level SelfHealDisabled warning
// must be the band signal that nothing will reconcile this.
func TestBuildIssuesArgoAutoSyncSelfHealOffSurfacesDrift(t *testing.T) {
	root := argoApp(map[string]any{
		"sync":           map[string]any{"status": "OutOfSync"},
		"operationState": map[string]any{"phase": "Succeeded"},
	})
	_ = unstructured.SetNestedMap(root.Object, map[string]any{"prune": true}, "spec", "syncPolicy", "automated")
	issues := buildIssues(root, nil, "argocd", nil)
	var found bool
	for _, iss := range issues {
		if iss.Reason == "SelfHealDisabled" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a SelfHealDisabled issue for auto-sync-without-self-heal drift; got %+v", issues)
	}
}

func TestDetectManualDriftWithoutAutoSync(t *testing.T) {
	cases := []struct {
		name     string
		mut      func(*unstructured.Unstructured)
		wantFire bool
	}{
		{
			name: "OutOfSync + manual sync → fires",
			mut: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "spec", "syncPolicy", "automated")
			},
			wantFire: true,
		},
		{
			name:     "OutOfSync + auto-sync → no fire (StuckDriftLoop owns this case)",
			mut:      func(u *unstructured.Unstructured) {},
			wantFire: false,
		},
		{
			name: "Synced + manual → no fire",
			mut: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "spec", "syncPolicy", "automated")
				_ = unstructured.SetNestedField(u.Object, "Synced", "status", "sync", "status")
			},
			wantFire: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := stuckLoopApp(t, tc.mut)
			got := detectManualDriftWithoutAutoSync(root, argoSyncHazardAction(root))
			if (got != nil) != tc.wantFire {
				t.Errorf("fire = %v, want %v; issue=%+v", got != nil, tc.wantFire, got)
			}
			if got != nil && got.Reason != "ManualDrift" {
				t.Errorf("Reason = %q, want ManualDrift", got.Reason)
			}
		})
	}
}

func TestManualDriftGuidanceDoesNotInferWhoInitiatesSync(t *testing.T) {
	for _, explicitFalse := range []bool{false, true} {
		t.Run(fmt.Sprint("explicit disabled: ", explicitFalse), func(t *testing.T) {
			root := stuckLoopApp(t, func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "spec", "syncPolicy", "automated")
				if explicitFalse {
					_ = unstructured.SetNestedField(u.Object, false, "spec", "syncPolicy", "automated", "enabled")
				}
				_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{
					"apiVersion": "argoproj.io/v1alpha1", "kind": "ApplicationSet", "name": "clusters", "uid": "parent", "controller": true,
				}}, "metadata", "ownerReferences")
			})
			if describeArgoAutoSync(root) != "Manual" {
				t.Fatal("auto-sync wire value changed")
			}
			issue := detectManualDriftWithoutAutoSync(root, "")
			if issue == nil || issue.Message != "Application is OutOfSync and auto-sync is disabled." || issue.Action != "Review the desired changes and sync policy before deciding whether to sync." {
				t.Fatalf("unexpected guidance: %+v", issue)
			}
		})
	}
}

func TestBuildIssuesArgoRollbackState(t *testing.T) {
	ctx := context.Background()
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	root := argoApp(map[string]any{
		"sync": map[string]any{"status": "OutOfSync"},
		"history": []any{map[string]any{
			"id": int64(0), "revision": "rev-old",
			"source": map[string]any{"repoURL": "https://example.com/repo", "path": "app"},
		}},
	})
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), root)
	if _, err := gitops.RollbackArgoApp(ctx, client, "argocd", "billing", gitops.ArgoRollbackOptions{ID: 0}); err != nil {
		t.Fatal(err)
	}
	root, err := client.Resource(gvr).Namespace("argocd").Get(ctx, "billing", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	operation, _, _ := unstructured.NestedMap(root.Object, "operation")
	unstructured.RemoveNestedField(root.Object, "operation")
	_ = unstructured.SetNestedMap(root.Object, map[string]any{
		"phase": "Succeeded", "operation": operation,
		"syncResult": map[string]any{"revision": "rev-old"},
	}, "status", "operationState")

	wantRollback := "Last rollback deployed rev-old by radar."
	cases := []struct {
		name    string
		mutate  func(*unstructured.Unstructured)
		reason  string
		message string
		cause   string
	}{
		{name: "successful Radar rollback", reason: "RolledBack", message: wantRollback},
		{
			name: "unrelated operation info coexists", reason: "RolledBack", message: wantRollback,
			mutate: func(u *unstructured.Unstructured) {
				info, _, _ := unstructured.NestedSlice(u.Object, "status", "operationState", "operation", "info")
				info = append([]any{map[string]any{"name": "Initiated via", "value": "Radar"}}, info...)
				_ = unstructured.SetNestedSlice(u.Object, info, "status", "operationState", "operation", "info")
			},
		},
		{
			name: "automated.enabled false counts as manual", reason: "RolledBack", message: wantRollback,
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedMap(u.Object, map[string]any{"enabled": false, "prune": true}, "spec", "syncPolicy", "automated")
			},
		},
		{
			name: "unknown user omitted", reason: "RolledBack",
			message: "Last rollback deployed rev-old.",
			mutate: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "status", "operationState", "operation", "initiatedBy")
			},
		},
		{
			name: "multi-source result names every revision", reason: "RolledBack",
			message: "Last rollback deployed rev-a, rev-b by alice.",
			cause:   "Auto-sync is off. Changes made since the rollback can also show as drift. Syncing or enabling auto-sync deploys the current revisions and can undo the rollback.",
			mutate: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "status", "operationState", "syncResult", "revision")
				_ = unstructured.SetNestedStringSlice(u.Object, []string{"rev-a", "rev-b"}, "status", "operationState", "syncResult", "revisions")
				_ = unstructured.SetNestedStringSlice(u.Object, []string{"rev-a", "rev-b"}, "status", "operationState", "operation", "sync", "revisions")
				_ = unstructured.SetNestedField(u.Object, "alice", "status", "operationState", "operation", "initiatedBy", "username")
			},
		},
		{
			name: "plain pinned sync to old revision is not proof", reason: "ManualDrift",
			mutate: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "status", "operationState", "operation", "info")
			},
		},
		{
			name: "provenance alone is not proof", reason: "ManualDrift",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"name": "Initiated via", "value": "Radar"}}, "status", "operationState", "operation", "info")
			},
		},
		{
			name: "successful dry-run is not a rollback", reason: "ManualDrift",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, true, "status", "operationState", "operation", "sync", "dryRun")
			},
		},
		{
			name: "no applied revision warns without inventing one", reason: "RollbackRevisionMismatch",
			message: "Couldn't verify the rollback target rev-old: Argo CD recorded no applied revisions.",
			mutate: func(u *unstructured.Unstructured) {
				unstructured.RemoveNestedField(u.Object, "status", "operationState", "syncResult")
			},
		},
		{
			name: "marker with a different applied revision warns", reason: "RollbackRevisionMismatch",
			message: "Last rollback deployed different sources or revisions than requested: rev-new instead of rev-old.",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "rev-new", "status", "operationState", "syncResult", "revision")
			},
		},
		{
			name: "running rollback", reason: "Running",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Running", "status", "operationState", "phase")
			},
		},
		{
			name: "failed rollback keeps failure", reason: "Failed",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Failed", "status", "operationState", "phase")
			},
		},
		{
			name: "auto-sync enabled restores normal drift insight", reason: "SelfHealDisabled",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedMap(u.Object, map[string]any{"enabled": true}, "spec", "syncPolicy", "automated")
			},
		},
		{
			name: "Synced no longer needs a drift insight",
			mutate: func(u *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(u.Object, "Synced", "status", "sync", "status")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := root.DeepCopy()
			if tc.mutate != nil {
				tc.mutate(app)
			}
			issues := buildIssues(app, nil, "argocd", nil)
			if tc.reason == "" {
				if len(issues) != 0 {
					t.Fatalf("expected no issues, got %+v", issues)
				}
				return
			}
			if len(issues) != 1 || issues[0].Reason != tc.reason {
				t.Fatalf("expected only %s, got %+v", tc.reason, issues)
			}
			issue := issues[0]
			if tc.message != "" && issue.Message != tc.message {
				t.Fatalf("message = %q, want %q", issue.Message, tc.message)
			}
			if tc.reason == "RolledBack" && (issue.Severity != SeverityInfo || issue.Action != "") {
				t.Fatalf("rollback should be informational without a remediation action, got %+v", issue)
			}
			if tc.reason == "RolledBack" {
				wantCause := tc.cause
				if wantCause == "" {
					wantCause = "Auto-sync is off. Changes made since the rollback can also show as drift. Syncing or enabling auto-sync deploys the current revision and can undo the rollback."
				}
				if issue.Cause != wantCause {
					t.Fatalf("cause = %q, want %q", issue.Cause, wantCause)
				}
			}
			if tc.reason == "ManualDrift" && (issue.Severity != SeverityWarning || issue.Message != "Application is OutOfSync and auto-sync is disabled." || issue.Action != "Review the desired changes and sync policy before deciding whether to sync.") {
				t.Fatalf("manual drift changed: %+v", issue)
			}
		})
	}

	for _, dryRun := range []bool{false, true} {
		name := "later successful sync restores ManualDrift"
		if dryRun {
			name = "later dry-run replaces rollback evidence without moving the app"
		}
		t.Run(name, func(t *testing.T) {
			if _, err := client.Resource(gvr).Namespace("argocd").Update(ctx, root, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := gitops.SyncArgoApp(ctx, client, "argocd", "billing", gitops.ArgoSyncOptions{Revision: "rev-old", DryRun: &dryRun}); err != nil {
				t.Fatal(err)
			}
			app, err := client.Resource(gvr).Namespace("argocd").Get(ctx, "billing", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, issue := range buildIssues(app, nil, "argocd", nil) {
				if issue.Reason == "RolledBack" {
					t.Fatalf("pending sync must not report a completed rollback: %+v", issue)
				}
			}
			syncOperation, _, _ := unstructured.NestedMap(app.Object, "operation")
			body, err := json.Marshal(map[string]any{
				"operation": nil,
				"status": map[string]any{"operationState": map[string]any{
					"phase": "Succeeded", "operation": syncOperation,
					"syncResult": map[string]any{"revision": "rev-old"},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			app, err = client.Resource(gvr).Namespace("argocd").Patch(ctx, "billing", types.MergePatchType, body, metav1.PatchOptions{})
			if err != nil {
				t.Fatal(err)
			}
			issues := buildIssues(app, nil, "argocd", nil)
			if len(issues) != 1 || issues[0].Reason != "ManualDrift" {
				t.Fatalf("expected ManualDrift after a sync with remaining drift, got %+v", issues)
			}
		})
	}
}

func TestArgoApplicationConditions_MapsTypesToSeverity(t *testing.T) {
	root := argoApp(map[string]any{
		"conditions": []any{
			map[string]any{"type": "ComparisonError", "message": "rpc error: code = Unknown desc = revision not found"},
			map[string]any{"type": "OrphanedResourceWarning", "message": "ConfigMap foo has no owner"},
			map[string]any{"type": "SomeUnrelatedInfo", "message": "noise"},
			map[string]any{"type": "", "message": ""}, // skipped
		},
	})
	got := argoApplicationConditions(root, argoSyncHazardAction(root))
	if len(got) != 3 {
		t.Fatalf("expected 3 conditions (one filtered), got %d: %+v", len(got), got)
	}
	bySev := map[string]Severity{}
	for _, iss := range got {
		bySev[iss.Reason] = iss.Severity
	}
	byMessage := map[string]string{}
	for _, iss := range got {
		byMessage[iss.Reason] = iss.Message
	}
	if bySev["ComparisonError"] != SeverityCritical {
		t.Errorf("ComparisonError severity = %q, want critical", bySev["ComparisonError"])
	}
	if byMessage["ComparisonError"] != "revision not found" {
		t.Errorf("ComparisonError message = %q, want cleaned revision error", byMessage["ComparisonError"])
	}
	if strings.Contains(byMessage["ComparisonError"], "rpc error") || strings.Contains(byMessage["ComparisonError"], "Unknown desc") {
		t.Errorf("ComparisonError message leaked gRPC envelope: %q", byMessage["ComparisonError"])
	}
	if bySev["OrphanedResourceWarning"] != SeverityWarning {
		t.Errorf("OrphanedResourceWarning severity = %q, want warning", bySev["OrphanedResourceWarning"])
	}
	if bySev["SomeUnrelatedInfo"] != "info" {
		t.Errorf("unrecognized condition should default to info; got %q", bySev["SomeUnrelatedInfo"])
	}
}

// Argo's initiatedBy.automated is a *bool* (true when the auto-sync
// controller fires), not a string. The previous code did
// gitops.StringValue(ib["automated"]) which always yielded "" — automated
// history rows showed an empty initiator. Verify the bool is now coerced
// to "automated".
func TestBuildHistoryArgo_AutomatedBoolBecomesInitiator(t *testing.T) {
	root := argoApp(map[string]any{
		"history": []any{
			map[string]any{
				"id":         int64(7),
				"revision":   "abcdef0",
				"deployedAt": "2026-05-03T12:00:00Z",
				"initiatedBy": map[string]any{
					"automated": true,
				},
			},
		},
	})
	hist := BuildHistory(root)
	// First entry should be the only history row (no operationState set).
	if len(hist) != 1 {
		t.Fatalf("expected 1 history entry, got %d", len(hist))
	}
	if hist[0].InitiatedBy != "automated" {
		t.Errorf("InitiatedBy = %q, want %q", hist[0].InitiatedBy, "automated")
	}
}

// A multi-source deploy records `revisions` and `sources`, with an empty
// placeholder `source`; its history row and the rollback dialog need those,
// not the empty singular fields.
func TestBuildHistoryArgo_MultiSourceEntry(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Succeeded",
			"finishedAt": "2026-05-03T13:00:00Z",
			"syncResult": map[string]any{"revisions": []any{"aaa111", "bbb222"}},
		},
		"history": []any{
			map[string]any{
				"id":         int64(0),
				"deployedAt": "2026-05-03T12:00:00Z",
				"revisions":  []any{"aaa111", "bbb222"},
				"source":     map[string]any{"repoURL": ""},
				"sources": []any{
					map[string]any{"repoURL": "https://github.com/org/app", "path": "guestbook"},
					map[string]any{"repoURL": "https://github.com/org/app", "path": "kustomize-guestbook"},
				},
			},
		},
	})
	hist := BuildHistory(root)
	if len(hist) != 2 {
		t.Fatalf("expected the entry and the operation row, got %d", len(hist))
	}
	for _, item := range hist {
		if item.Revision != "aaa111, bbb222" {
			t.Errorf("Revision = %q, want %q (item %+v)", item.Revision, "aaa111, bbb222", item)
		}
	}
	entry := hist[1]
	if !entry.RollbackMultiSourceWarning {
		t.Error("multi-source history must carry the controller compatibility warning")
	}
	if entry.ID != "0" || entry.Source != "https://github.com/org/app · guestbook (+1 more)" {
		t.Errorf("entry = %+v, want id 0 and the first source plus a count", entry)
	}
}

// Each Argo history row carries whether RollbackArgoApp accepts it, so the UI
// disables Rollback on the same entries the API refuses; the current
// operation row is not a history entry and carries nothing.
func TestBuildHistoryArgo_Rollbackable(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{"phase": "Succeeded", "finishedAt": "2026-05-03T14:00:00Z"},
		"history": []any{
			map[string]any{"id": int64(0), "deployedAt": "2026-05-03T11:00:00Z", "revision": "aaa111"},
			map[string]any{"id": int64(1), "deployedAt": "2026-05-03T12:00:00Z", "revision": "bbb222", "source": map[string]any{"repoURL": "https://github.com/org/app", "path": "guestbook"}},
			map[string]any{
				"id":         int64(2),
				"deployedAt": "2026-05-03T13:00:00Z",
				"revisions":  []any{"ccc333", "ddd444"},
				"source":     map[string]any{"repoURL": ""},
				"sources":    []any{map[string]any{"repoURL": "https://github.com/org/app", "path": "guestbook"}},
			},
		},
	})
	got := map[string]*bool{}
	for _, item := range BuildHistory(root) {
		got[item.ID] = item.Rollbackable
	}
	if r := got[""]; r != nil {
		t.Errorf("operation row rollbackable = %v, want unset", *r)
	}
	for id, want := range map[string]bool{"0": false, "1": true, "2": true} {
		if r := got[id]; r == nil || *r != want {
			t.Errorf("entry %s rollbackable = %v, want %v", id, r, want)
		}
	}
}

// A running operation has finishedAt="" and used to fall to the bottom of
// history due to the descending DeployedAt sort. Falling back to startedAt
// keeps it at the top where it belongs.
func TestBuildHistoryArgo_RunningOpStaysOnTop(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":     "Running",
			"message":   "syncing",
			"startedAt": "2026-05-03T13:00:00Z",
			// finishedAt intentionally absent
		},
		"history": []any{
			map[string]any{
				"id":         int64(1),
				"revision":   "old",
				"deployedAt": "2026-05-03T11:00:00Z",
			},
			map[string]any{
				"id":         int64(2),
				"revision":   "newer",
				"deployedAt": "2026-05-03T12:00:00Z",
			},
		},
	})
	hist := BuildHistory(root)
	if len(hist) < 1 || hist[0].Phase != "Running" {
		t.Fatalf("expected the running operation to sort to the top; got hist=%+v", hist)
	}
	if hist[0].StartedAt != "2026-05-03T13:00:00Z" {
		t.Fatalf("running operation StartedAt = %q, want 2026-05-03T13:00:00Z", hist[0].StartedAt)
	}
}

func TestBuildHistoryArgo_ExposesStartedAt(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Succeeded",
			"startedAt":  "2026-05-03T10:10:00Z",
			"finishedAt": "2026-05-03T10:12:00Z",
			"syncResult": map[string]any{"revision": "bbbb"},
		},
		"history": []any{
			map[string]any{
				"id":              int64(1),
				"revision":        "aaaa",
				"deployStartedAt": "2026-05-03T09:59:00Z",
				"deployedAt":      "2026-05-03T10:00:00Z",
			},
		},
	})
	hist := BuildHistory(root)
	if len(hist) != 2 {
		t.Fatalf("len(hist) = %d, want 2: %+v", len(hist), hist)
	}
	if hist[0].StartedAt != "2026-05-03T10:10:00Z" || hist[0].DeployedAt != "2026-05-03T10:12:00Z" {
		t.Fatalf("op entry = %+v, want StartedAt=10:10 DeployedAt=10:12", hist[0])
	}
	if hist[1].StartedAt != "2026-05-03T09:59:00Z" || hist[1].DeployedAt != "2026-05-03T10:00:00Z" {
		t.Fatalf("history entry = %+v, want StartedAt=09:59 DeployedAt=10:00", hist[1])
	}
}

// TestDetectPendingDeletion_SeverityRamp pins the age-based severity
// thresholds: <5min=info, 5-30min=warning, >30min=alert. Without explicit
// boundaries, a refactor that "tidies up" the cutoffs would silently
// downgrade the user-visible severity for a stuck-deletion case.
func TestDetectPendingDeletion_SeverityRamp(t *testing.T) {
	withDeletion := func(ago time.Duration, finalizers []string) *unstructured.Unstructured {
		obj := argoApp(map[string]any{})
		md, _ := obj.Object["metadata"].(map[string]any)
		md["deletionTimestamp"] = time.Now().Add(-ago).UTC().Format(time.RFC3339)
		if len(finalizers) > 0 {
			anyFinalizers := make([]any, len(finalizers))
			for i, f := range finalizers {
				anyFinalizers[i] = f
			}
			md["finalizers"] = anyFinalizers
		}
		return obj
	}

	tests := []struct {
		name      string
		age       time.Duration
		want      Severity
		wantStuck bool
	}{
		{"just deleted is info", 30 * time.Second, SeverityInfo, false},
		{"under 5min is info", 4 * time.Minute, SeverityInfo, false},
		// Inclusive boundary at 5min — 4m59s stays info, 5m exactly escalates.
		{"4m59s stays info", 4*time.Minute + 59*time.Second, SeverityInfo, false},
		{"5min escalates to warning", 5 * time.Minute, SeverityWarning, false},
		{"29min is warning", 29 * time.Minute, SeverityWarning, false},
		{"29m59s stays warning", 29*time.Minute + 59*time.Second, SeverityWarning, false},
		{"30min escalates to alert", 30 * time.Minute, SeverityAlert, true},
		{"21d is alert and stuck", 21 * 24 * time.Hour, SeverityAlert, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := detectPendingDeletion(withDeletion(tt.age, []string{"finalizers.fluxcd.io"}), nil)
			if got == nil {
				t.Fatalf("expected an issue, got nil")
			}
			if got.Severity != tt.want {
				t.Fatalf("severity = %q, want %q", got.Severity, tt.want)
			}
			if got.Stuck != tt.wantStuck {
				t.Fatalf("stuck = %v, want %v", got.Stuck, tt.wantStuck)
			}
			if got.Scope != ScopeLifecycle {
				t.Fatalf("scope = %q, want %q", got.Scope, ScopeLifecycle)
			}
			if got.Reason != "Terminating" {
				t.Fatalf("reason = %q, want Terminating", got.Reason)
			}
			// Finalizer is mentioned in the message — the most actionable
			// piece for the operator. Without this they have to drill
			// into YAML to find what's blocking cleanup.
			if !strings.Contains(got.Message, "finalizers.fluxcd.io") {
				t.Fatalf("expected message to mention finalizer; got %q", got.Message)
			}
		})
	}
}

// TestDetectPendingDeletion_SkipsHealthyResource ensures we don't fire
// the issue on resources that aren't being deleted. Cheap regression
// guard against accidentally returning a non-nil zero-value Issue.
func TestDetectPendingDeletion_SkipsHealthyResource(t *testing.T) {
	if got := detectPendingDeletion(argoApp(map[string]any{}), nil); got != nil {
		t.Fatalf("expected nil for healthy resource, got %+v", got)
	}
}

// TestBuildIssues_TerminatingFiresFirst pins the ordering: when a
// resource is Terminating AND has degraded children, the lifecycle
// issue surfaces first. This is the user-experience contract — knowing
// the resource is being deleted dominates everything else.
func TestBuildIssues_TerminatingFiresFirst(t *testing.T) {
	root := argoApp(map[string]any{
		"sync":   map[string]any{"status": "OutOfSync"},
		"health": map[string]any{"status": "Degraded"},
	})
	md, _ := root.Object["metadata"].(map[string]any)
	md["deletionTimestamp"] = time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
	md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}

	issues := buildIssues(root, &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 2}}, "argocd", nil)
	if len(issues) == 0 {
		t.Fatalf("expected at least one issue")
	}
	// Lifecycle scope must be the first issue regardless of severity sort
	// — we append it before the others, and severity-stable-sort preserves
	// position when severity ties.
	if issues[0].Scope != "lifecycle" {
		t.Fatalf("expected lifecycle issue first; got scope=%q", issues[0].Scope)
	}
}

// fakeResolver lets us assert the detector wires the finalizer key + root
// through to FinalizerOwnerStatus and surfaces the returned text in
// Issue.Cause.
type fakeResolver struct {
	statuses map[string]string            // finalizer → status string
	calls    []string                     // finalizers passed (in order)
	problems map[string][]ResourceProblem // resource name → workload problems
	events   map[string][]EventSummary    // resource name → recent events
	live     map[string]*unstructured.Unstructured
}

func (f *fakeResolver) GetLive(_, _, _, name string) *unstructured.Unstructured {
	return f.live[name]
}
func (f *fakeResolver) RecentEvents(_, _, _, name string) []EventSummary {
	return f.events[name]
}
func (f *fakeResolver) ResourceProblems(_, _, _, name string) []ResourceProblem {
	return f.problems[name]
}
func (f *fakeResolver) FinalizerOwnerStatus(finalizer string, _ *unstructured.Unstructured) string {
	f.calls = append(f.calls, finalizer)
	return f.statuses[finalizer]
}

// TestBuildIssues_EnrichesDegradedResourceWithWorkloadCause pins the L4 bridge:
// a managed resource Argo reports as Degraded gets the concrete workload "why"
// (from the issues engine, via the resolver) attached as Issue.Cause — instead
// of only "open the resource drawer". A nil resolver keeps the generic guidance.
func TestBuildIssues_EnrichesDegradedResourceWithWorkloadCause(t *testing.T) {
	root := argoApp(map[string]any{
		"resources": []any{
			map[string]any{
				"group": "apps", "kind": "Deployment", "namespace": "argocd", "name": "billing",
				"health": map[string]any{"status": "Degraded"},
				"status": "Synced",
			},
		},
	})
	resourceIssue := func(out []Issue) *Issue {
		for i := range out {
			if out[i].Scope == ScopeResource {
				return &out[i]
			}
		}
		return nil
	}

	// With a resolver that classifies the Deployment, the cause is attached.
	r := &fakeResolver{problems: map[string][]ResourceProblem{
		"billing": {{Reason: "CrashLoopBackOff", Message: "1/1 pods crashlooping (last exit OOMKilled)", Category: "crashloop", Severity: "critical"}},
	}}
	got := resourceIssue(buildIssues(root, nil, "argocd", r))
	if got == nil {
		t.Fatalf("expected a resource-scope issue for the Degraded Deployment")
	}
	if got.Cause != "1/1 pods crashlooping (last exit OOMKilled)" {
		t.Errorf("Cause = %q, want the workload reason from the issues engine", got.Cause)
	}

	// With a nil resolver, the issue still emits but carries no fabricated cause.
	plain := resourceIssue(buildIssues(root, nil, "argocd", nil))
	if plain == nil || plain.Cause != "" {
		t.Errorf("nil resolver should yield a resource issue with empty Cause, got %+v", plain)
	}
}

// TestBuildIssues_DegradedAppFallsBackToLoudestResourceEvent pins the
// weakest attribution tier: an Application whose aggregate health is
// Degraded with no per-resource health.status in status.resources[] (the
// Argo CD 3.x default — resource health is no longer persisted in the CR),
// and nothing classified by the issues engine for any managed resource. The
// fallback attributes the app-level Degraded badge to the managed resource
// with the loudest Warning event instead of leaving it unexplained.
func TestBuildIssues_DegradedAppFallsBackToLoudestResourceEvent(t *testing.T) {
	root := argoApp(map[string]any{
		"health": map[string]any{"status": "Degraded"},
		"resources": []any{
			map[string]any{
				"group": "external-secrets.io", "kind": "ClusterSecretStore", "name": "platform-secret-store",
				"status": "Synced",
			},
			map[string]any{
				"kind": "Namespace", "name": "platform-secrets",
				"status": "Synced",
			},
		},
	})
	r := &fakeResolver{events: map[string][]EventSummary{
		"platform-secret-store": {
			{Type: "Warning", Reason: "InvalidProviderConfig", Message: "no route to host", Count: 17},
			{Type: "Normal", Reason: "Synced", Message: "resource synced", Count: 40},
		},
	}}
	issues := buildIssues(root, nil, "argocd", r)
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 fallback issue, got %d: %+v", len(issues), issues)
	}
	got := issues[0]
	if got.Scope != ScopeResource {
		t.Errorf("Scope = %q, want %q", got.Scope, ScopeResource)
	}
	if len(got.Refs) != 1 || got.Refs[0].Name != "platform-secret-store" {
		t.Errorf("Refs = %+v, want a single ref to platform-secret-store", got.Refs)
	}
	if got.Reason != "PossibleCause" || got.Severity != SeverityWarning || got.Cause != "no route to host" {
		t.Errorf("issue = %+v, want a warning-tier PossibleCause lead carrying the winning event's message as Cause", got)
	}

	empty := buildIssues(root, nil, "argocd", &fakeResolver{})
	if len(empty) != 0 {
		t.Errorf("expected no issues when no resource has a Warning event, got %+v", empty)
	}

	// A nil resolver can't look up events → no fabricated issue either.
	plain := buildIssues(root, nil, "argocd", nil)
	if len(plain) != 0 {
		t.Errorf("expected no issues with a nil resolver, got %+v", plain)
	}
}

// TestBuildIssues_DegradedAppLeadIsGatedAndDoesNotExplain: the live-state
// tier only runs for an app deploying to this cluster (Radar's engine and
// events describe local objects), still runs alongside an informational
// Running row, and an events lead leaves the degraded-resources summary
// visible because it is a pointer, not an explanation.
func TestBuildIssues_DegradedAppLeadIsGatedAndDoesNotExplain(t *testing.T) {
	status := func() map[string]any {
		return map[string]any{
			"health":         map[string]any{"status": "Degraded"},
			"operationState": map[string]any{"phase": "Running"},
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "status": "Synced"},
			},
		}
	}
	r := &fakeResolver{events: map[string][]EventSummary{"web": {{Type: "Warning", Reason: "BackOff", Message: "restarting", Count: 3}}}}
	tree := &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 2}}

	local := buildIssues(argoApp(status()), tree, "argocd", r)
	var lead, running, summary bool
	for _, iss := range local {
		switch iss.Reason {
		case "PossibleCause":
			lead = true
		case "Running":
			running = true
		case "DegradedResources":
			summary = true
		}
	}
	if !lead || !running || !summary {
		t.Errorf("want the events lead, the Running info row AND the degraded summary together, got %+v", local)
	}

	remoteApp := argoApp(status())
	remoteApp.Object["spec"] = map[string]any{"destination": map[string]any{"server": "https://spoke-1.example.com:6443"}}
	for _, iss := range buildIssues(remoteApp, tree, "argocd", r) {
		if iss.Reason == "PossibleCause" {
			t.Errorf("remote-destination app must not get a locally derived lead, got %+v", iss)
		}
	}
}

// TestBuildIssues_DriftLoopDoesNotHideDegradedFallback: StuckDriftLoop is a
// sync signal, not a health explanation; a Degraded app in a drift loop
// still gets the live-state attribution and the tree summary.
func TestBuildIssues_DriftLoopDoesNotHideDegradedFallback(t *testing.T) {
	root := argoApp(map[string]any{
		"health":         map[string]any{"status": "Degraded"},
		"sync":           map[string]any{"status": "OutOfSync"},
		"reconciledAt":   time.Now().UTC().Format(time.RFC3339),
		"operationState": map[string]any{"phase": "Succeeded", "finishedAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "syncResult": map[string]any{"revision": "current", "source": map[string]any{"path": "app"}}},
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "status": "OutOfSync"},
		},
	})
	root.Object["spec"] = map[string]any{
		"destination": map[string]any{"server": "https://kubernetes.default.svc"},
		"syncPolicy":  map[string]any{"automated": map[string]any{"selfHeal": true}},
	}
	_ = unstructured.SetNestedField(root.Object, "current", "status", "sync", "revision")
	_ = unstructured.SetNestedMap(root.Object, map[string]any{"source": map[string]any{"path": "app"}}, "status", "sync", "comparedTo")
	r := &fakeResolver{events: map[string][]EventSummary{"web": {{Type: "Warning", Reason: "BackOff", Message: "restarting", Count: 3}}}}
	issues := buildIssues(root, &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 1}}, "argocd", r)
	var drift, lead, summary bool
	for _, iss := range issues {
		switch iss.Reason {
		case "StuckDriftLoop":
			drift = true
		case "PossibleCause":
			lead = true
		case "DegradedResources":
			summary = true
		}
	}
	if !drift {
		t.Fatalf("fixture did not trigger the StuckDriftLoop detector, got %+v", issues)
	}
	if !lead || !summary {
		t.Errorf("drift loop must suppress neither the events lead nor the degraded summary, got %+v", issues)
	}
}

// TestBuildIssues_DegradedAppFallsBackEvenWhenEventCountIsZero pins that a
// genuine single-occurrence Warning event isn't treated as "no signal" just
// because it has no explicit Count — the events.k8s.io/v1 API only sets a
// count once an event has repeated into a series, so a real, first-time
// Warning commonly reports Count == 0 on modern clusters.
func TestBuildIssues_DegradedAppFallsBackEvenWhenEventCountIsZero(t *testing.T) {
	root := argoApp(map[string]any{
		"health": map[string]any{"status": "Degraded"},
		"resources": []any{
			map[string]any{
				"group": "external-secrets.io", "kind": "ClusterSecretStore", "name": "platform-secret-store",
				"status": "Synced",
			},
		},
	})
	r := &fakeResolver{events: map[string][]EventSummary{
		"platform-secret-store": {
			{Type: "Warning", Reason: "InvalidProviderConfig", Message: "no route to host", Count: 0},
		},
	}}
	issues := buildIssues(root, nil, "argocd", r)
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 fallback issue for a zero-count Warning, got %d: %+v", len(issues), issues)
	}
	if issues[0].Cause != "no route to host" {
		t.Errorf("Cause = %q, want the zero-count event's message", issues[0].Cause)
	}
}

func TestResourceProblemCause(t *testing.T) {
	if got := resourceProblemCause(nil); got != "" {
		t.Errorf("no problems → %q, want empty", got)
	}
	// Critical wins over a warning regardless of order.
	got := resourceProblemCause([]ResourceProblem{
		{Reason: "OutOfSync", Message: "drifted", Severity: "warning"},
		{Reason: "OOMKilled", Message: "out of memory", Severity: "critical"},
	})
	if got != "out of memory" {
		t.Errorf("critical should win, got %q", got)
	}
	// Falls back to Reason when Message is empty.
	if got := resourceProblemCause([]ResourceProblem{{Reason: "ImagePullBackOff", Severity: "critical"}}); got != "ImagePullBackOff" {
		t.Errorf("empty message → reason, got %q", got)
	}
}

// TestDetectPendingDeletion_EnrichesWithControllerHealth pins the contract
// that the lifecycle detector consults the resolver for finalizer-owner
// status and embeds the result in Issue.Cause. Without this contract,
// stuck deletions remain "investigate the controller" instead of
// "argocd-application-controller is CrashLoopBackOff — start there".
func TestDetectPendingDeletion_EnrichesWithControllerHealth(t *testing.T) {
	t.Run("warning tier surfaces controller status", func(t *testing.T) {
		obj := argoApp(map[string]any{})
		md, _ := obj.Object["metadata"].(map[string]any)
		md["deletionTimestamp"] = time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
		md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}
		r := &fakeResolver{statuses: map[string]string{
			"resources-finalizer.argocd.argoproj.io": "argocd-application-controller is CrashLoopBackOff (2/2 pods)",
		}}
		got := detectPendingDeletion(obj, r)
		if got == nil {
			t.Fatal("expected issue, got nil")
		}
		if got.Cause != "argocd-application-controller is CrashLoopBackOff (2/2 pods)" {
			t.Fatalf("expected controller status in Cause, got %q", got.Cause)
		}
	})

	t.Run("info tier (recent deletion) skips controller probe", func(t *testing.T) {
		// Recent deletions are presumably fine — adding a controller-health
		// line on a healthy controller would overstate urgency. The detector
		// must skip the resolver entirely below the warning threshold.
		obj := argoApp(map[string]any{})
		md, _ := obj.Object["metadata"].(map[string]any)
		md["deletionTimestamp"] = time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
		md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}
		r := &fakeResolver{statuses: map[string]string{
			"resources-finalizer.argocd.argoproj.io": "should never be returned",
		}}
		got := detectPendingDeletion(obj, r)
		if got == nil {
			t.Fatal("expected issue, got nil")
		}
		if len(r.calls) != 0 {
			t.Fatalf("expected no resolver calls at info tier, got %v", r.calls)
		}
		if got.Cause != "" {
			t.Fatalf("expected empty Cause at info tier, got %q", got.Cause)
		}
	})

	t.Run("first informative finalizer wins", func(t *testing.T) {
		// Resources can carry multiple finalizers (Argo + foreground-cascade
		// is common); only the first one we can identify should drive the
		// controller-health enrichment. Concatenating all of them would
		// produce noisy Cause text.
		obj := argoApp(map[string]any{})
		md, _ := obj.Object["metadata"].(map[string]any)
		md["deletionTimestamp"] = time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
		md["finalizers"] = []any{"unknown.example.com/cleanup", "resources-finalizer.argocd.argoproj.io"}
		r := &fakeResolver{statuses: map[string]string{
			"resources-finalizer.argocd.argoproj.io": "argocd-application-controller is healthy (1 pod ready)",
		}}
		got := detectPendingDeletion(obj, r)
		if got == nil {
			t.Fatal("expected issue, got nil")
		}
		if got.Cause != "argocd-application-controller is healthy (1 pod ready)" {
			t.Fatalf("expected the recognized finalizer to win; got %q", got.Cause)
		}
	})

	t.Run("nil resolver leaves Cause empty", func(t *testing.T) {
		// Production handler may pass a nil resolver in some paths
		// (preview, tests) — must not panic.
		obj := argoApp(map[string]any{})
		md, _ := obj.Object["metadata"].(map[string]any)
		md["deletionTimestamp"] = time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
		md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}
		got := detectPendingDeletion(obj, nil)
		if got == nil {
			t.Fatal("expected issue, got nil")
		}
		if got.Cause != "" {
			t.Fatalf("expected empty Cause with nil resolver, got %q", got.Cause)
		}
	})
}

// TestDedupeIssues_CollapsesIdenticalConditions pins the dedup contract
// for the Flux case where Released=False *and* Reconciling=False both
// carry the same UpgradeFailed reason+message — without dedup, the
// Issues panel renders two identical "Helm upgrade failed" rows.
func TestDedupeIssues_CollapsesIdenticalConditions(t *testing.T) {
	in := []Issue{
		{Scope: "condition", Severity: "critical", Reason: "UpgradeFailed", Message: "Helm upgrade failed for release demo/auth"},
		{Scope: "condition", Severity: "critical", Reason: "UpgradeFailed", Message: "Helm upgrade failed for release demo/auth"},
		{Scope: "condition", Severity: "critical", Reason: "Stalled", Message: "Different message"},
	}
	got := dedupeIssues(in)
	if len(got) != 2 {
		t.Fatalf("expected 2 issues after dedup, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "UpgradeFailed" || got[1].Reason != "Stalled" {
		t.Fatalf("expected first occurrence preserved; got %+v", got)
	}
}

// TestDedupeIssues_PerResourceIssuesAreDistinct ensures resource-scoped
// issues with different Refs but the same reason+message stay separate.
// Two pods both ImagePullBackOff with the same message are different
// problems — collapsing them would hide pod #2.
func TestDedupeIssues_PerResourceIssuesAreDistinct(t *testing.T) {
	in := []Issue{
		{Scope: "resource", Severity: "critical", Reason: "Degraded", Message: "Pod is Degraded", Refs: []Ref{{Kind: "Pod", Name: "p1"}}},
		{Scope: "resource", Severity: "critical", Reason: "Degraded", Message: "Pod is Degraded", Refs: []Ref{{Kind: "Pod", Name: "p2"}}},
	}
	got := dedupeIssues(in)
	if len(got) != 2 {
		t.Fatalf("expected both per-resource issues kept, got %d: %+v", len(got), got)
	}
}

// TestBuildIssues_LifecycleVsCriticalOperation pins what happens when a
// Terminating resource also has a critical operation failure. The
// backend severity-stable sort puts critical (rank 0) above alert (rank
// 1), so the lifecycle Issue is *not* at index 0 in the array — the
// frontend's GitOpsIssuesBand extracts scope=lifecycle to render as a
// banner, which is what makes the user-facing "lifecycle dominates"
// promise true. This test pins the *current backend ordering* so a
// future refactor that hoists lifecycle pre-sort doesn't silently break
// the frontend banner extraction (or vice versa). If the contract
// changes, both this test and the GitOpsIssuesBand renderer must change
// together.
func TestBuildIssues_LifecycleVsCriticalOperation(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": "context deadline exceeded",
		},
	})
	md, _ := root.Object["metadata"].(map[string]any)
	md["deletionTimestamp"] = time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
	md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}

	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) < 2 {
		t.Fatalf("expected both lifecycle + operation issues, got %d", len(issues))
	}
	// Critical operation failure (severity rank 0) wins the array sort
	// over alert-tier lifecycle (rank 1). The user-facing banner pattern
	// is enforced by the frontend extracting scope=lifecycle separately.
	if issues[0].Severity != "critical" || issues[0].Scope != "operation" {
		t.Fatalf("expected critical operation issue at index 0, got severity=%q scope=%q", issues[0].Severity, issues[0].Scope)
	}
	// Lifecycle still appears in the slice — it just sorts after the
	// critical operation. Verify it survived the sort and dedup.
	foundLifecycle := false
	for _, iss := range issues {
		if iss.Scope == "lifecycle" && iss.Reason == "Terminating" {
			foundLifecycle = true
			break
		}
	}
	if !foundLifecycle {
		t.Fatal("expected lifecycle Terminating issue in the slice")
	}
}

// TestBuildIssues_LifecycleBeatsRunningOperation: an alert-tier
// lifecycle issue (1h pending deletion) must sort above an info-tier
// running operation. This is the inverse of the critical case above
// and confirms the severity-rank ordering works in both directions.
func TestBuildIssues_LifecycleBeatsRunningOperation(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{"phase": "Running"},
	})
	md, _ := root.Object["metadata"].(map[string]any)
	md["deletionTimestamp"] = time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
	md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}

	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) < 2 {
		t.Fatalf("expected both issues, got %d", len(issues))
	}
	if issues[0].Scope != "lifecycle" || issues[0].Severity != "alert" {
		t.Fatalf("expected alert-tier lifecycle at index 0; got scope=%q severity=%q", issues[0].Scope, issues[0].Severity)
	}
}

// TestBuildSummary_TerminatingFields pins the Summary fields that drive
// the UI's [Terminating] chip. Renaming or omitting these silently
// regresses the chip to "Healthy"-looking which is the entire bug
// this work fixes.
func TestBuildSummary_TerminatingFields(t *testing.T) {
	root := argoApp(map[string]any{})
	md, _ := root.Object["metadata"].(map[string]any)
	stamp := "2026-04-13T13:14:42Z"
	md["deletionTimestamp"] = stamp
	md["finalizers"] = []any{"resources-finalizer.argocd.argoproj.io"}

	s := buildSummary(root, "argocd")
	if !s.Terminating {
		t.Fatal("expected Terminating=true")
	}
	if s.TerminationStartedAt != stamp {
		t.Fatalf("TerminationStartedAt = %q, want %q", s.TerminationStartedAt, stamp)
	}
	if len(s.Finalizers) != 1 || s.Finalizers[0] != "resources-finalizer.argocd.argoproj.io" {
		t.Fatalf("Finalizers = %v, want [resources-finalizer.argocd.argoproj.io]", s.Finalizers)
	}
}

// TestBuildSummary_IgnoredDifferences pins the Argo comparison-coverage
// disclosure: RuleCount counts every spec.ignoreDifferences entry,
// UnsupportedRuleCount counts those using jqPathExpressions OR
// managedFieldsManagers (Radar's drift filter applies neither — the drift
// panel may surface fields Argo's UI suppresses), and Kinds is the sorted
// unique Group/Kind targets with a group-wildcard rule (kind omitted)
// rendered as "group/*".
func TestBuildSummary_IgnoredDifferences(t *testing.T) {
	root := argoApp(map[string]any{})
	root.Object["spec"] = map[string]any{
		"ignoreDifferences": []any{
			// jsonPointers rule, namespaced group + kind → "apps/Deployment".
			map[string]any{
				"group":        "apps",
				"kind":         "Deployment",
				"jsonPointers": []any{"/spec/replicas"},
			},
			// jqPathExpressions rule, core resource (empty group) → "ConfigMap".
			map[string]any{
				"kind":              "ConfigMap",
				"jqPathExpressions": []any{".data.checksum"},
			},
			// managedFieldsManagers rule — the other exclusion shape Radar's
			// drift filter doesn't apply.
			map[string]any{
				"group":                 "apps",
				"kind":                  "Deployment",
				"managedFieldsManagers": []any{"kube-controller-manager"},
			},
			// Group-wildcard rule: group set, kind omitted → "networking.k8s.io/*".
			map[string]any{
				"group":        "networking.k8s.io",
				"jsonPointers": []any{"/spec/rules"},
			},
		},
	}

	s := buildSummary(root, "argocd")
	if s.IgnoredDifferences == nil {
		t.Fatal("expected IgnoredDifferences to be populated")
	}
	if s.IgnoredDifferences.RuleCount != 4 {
		t.Errorf("RuleCount = %d, want 4", s.IgnoredDifferences.RuleCount)
	}
	if s.IgnoredDifferences.UnsupportedRuleCount != 2 {
		t.Errorf("UnsupportedRuleCount = %d, want 2", s.IgnoredDifferences.UnsupportedRuleCount)
	}
	want := []string{"ConfigMap", "apps/Deployment", "networking.k8s.io/*"}
	if !reflect.DeepEqual(s.IgnoredDifferences.Kinds, want) {
		t.Errorf("Kinds = %v, want %v", s.IgnoredDifferences.Kinds, want)
	}
}

// TestBuildSummary_IgnoredDifferences_NilWhenAbsent confirms the field stays
// nil (and json-omitted) when the Application declares no exclusions.
func TestBuildSummary_IgnoredDifferences_NilWhenAbsent(t *testing.T) {
	s := buildSummary(argoApp(map[string]any{}), "argocd")
	if s.IgnoredDifferences != nil {
		t.Errorf("expected nil IgnoredDifferences when spec.ignoreDifferences absent, got %+v", s.IgnoredDifferences)
	}
}

// TestBuildSummary_IgnoredDifferences_NilForFlux pins that the disclosure is
// Argo-only: it describes Argo's comparison pipeline, so a Flux root leaves the
// field nil even if it somehow carried spec.ignoreDifferences.
func TestBuildSummary_IgnoredDifferences_NilForFlux(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "apps"},
		"spec": map[string]any{
			"ignoreDifferences": []any{
				map[string]any{"kind": "ConfigMap", "jsonPointers": []any{"/data"}},
			},
		},
		"status": map[string]any{},
	}}
	s := buildSummary(root, "fluxcd")
	if s.IgnoredDifferences != nil {
		t.Errorf("expected nil IgnoredDifferences for Flux root, got %+v", s.IgnoredDifferences)
	}
}

// TestCategorizeArgoChange pins the closed mapping from Argo's per-resource
// sync + health vocabularies onto the typed Category constants. A mapping
// gap would silently drop a row into changeRank's default bucket and
// misorder the Changes view (Progressing sorting alongside Synced).
func TestCategorizeArgoChange(t *testing.T) {
	cases := []struct {
		name   string
		sync   string
		health string
		want   Category
	}{
		{"healthy + Synced → Synced", "Synced", "Healthy", CategorySynced},
		{"OutOfSync overrides Healthy", "OutOfSync", "Healthy", CategoryOutOfSync},
		{"Degraded health wins over Synced", "Synced", "Degraded", CategoryDegraded},
		{"Missing health wins over OutOfSync", "OutOfSync", "Missing", CategoryMissing},
		{"Progressing health surfaced", "Synced", "Progressing", CategoryProgressing},
		{"Suspended health surfaced", "Synced", "Suspended", CategorySuspended},
		{"Pruned sync without health", "Pruned", "", CategoryPruned},
		{"empty sync + empty health → Unknown", "", "", CategoryUnknown},
		{"explicit Unknown sync", "Unknown", "Healthy", CategoryUnknown},
		{"unrecognized values → Unknown (and log)", "Lol", "Wat", CategoryUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := categorizeArgoChange(tc.sync, tc.health); got != tc.want {
				t.Errorf("categorizeArgoChange(%q, %q) = %q, want %q", tc.sync, tc.health, got, tc.want)
			}
		})
	}
}

// TestCategorizeFluxChange covers the Flux variant which reads from tree
// nodes rather than Argo status. Flux's inventory check means "no degraded
// health, no OutOfSync" → Synced (a known limitation: per-field drift
// against the desired manifest isn't computed).
func TestCategorizeFluxChange(t *testing.T) {
	cases := []struct {
		name   string
		sync   string
		health string
		want   Category
	}{
		{"healthy → Synced", "Synced", "Healthy", CategorySynced},
		{"empty → Synced (inventory pass)", "", "", CategorySynced},
		{"Degraded health surfaces", "Synced", "Degraded", CategoryDegraded},
		{"Missing health surfaces", "Synced", "Missing", CategoryMissing},
		{"OutOfSync sync surfaces", "OutOfSync", "Healthy", CategoryOutOfSync},
		{"Progressing health surfaces", "Synced", "Progressing", CategoryProgressing},
		{"Suspended health surfaces", "Synced", "Suspended", CategorySuspended},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := categorizeFluxChange(tc.sync, tc.health); got != tc.want {
				t.Errorf("categorizeFluxChange(%q, %q) = %q, want %q", tc.sync, tc.health, got, tc.want)
			}
		})
	}
}

// TestChangeRank pins the rank of every Category constant. Adding a new
// Category to vocab.go without giving it an explicit rank here lands it
// in the default bucket — making this test fail is the canary.
func TestChangeRank(t *testing.T) {
	cases := []struct {
		category Category
		want     int
	}{
		{CategoryDegraded, 0},
		{CategoryMissing, 0},
		{CategoryOutOfSync, 1},
		{CategoryProgressing, 2},
		{CategoryReconciling, 2},
		{CategoryUnknown, 3},
		{CategorySynced, 4},
		{CategoryPruned, 4},
		{CategoryHook, 4},
		{CategorySuspended, 4},
	}
	for _, tc := range cases {
		t.Run(string(tc.category), func(t *testing.T) {
			if got := changeRank(tc.category); got != tc.want {
				t.Errorf("changeRank(%q) = %d, want %d", tc.category, got, tc.want)
			}
		})
	}
	// The default branch lives below the named-constant ranks so unknown
	// values don't silently mix with valid ones in the sorted output.
	if got := changeRank(Category("Bogus")); got <= 4 {
		t.Errorf("changeRank(Bogus) = %d, want > 4 (default branch must rank below all named constants)", got)
	}
}

func TestDedupeIssues_SameNameDifferentNamespaceKept(t *testing.T) {
	// Two genuinely distinct Degraded resources sharing a kind+name across
	// namespaces (an ApplicationSet fanning out an identically-named workload)
	// must BOTH survive dedup — the namespace is part of the key.
	in := []Issue{
		{Scope: "resource", Severity: "critical", Reason: "Degraded", Message: "Deployment api is Degraded", Refs: []Ref{{Kind: "Deployment", Namespace: "team-a", Name: "api"}}},
		{Scope: "resource", Severity: "critical", Reason: "Degraded", Message: "Deployment api is Degraded", Refs: []Ref{{Kind: "Deployment", Namespace: "team-b", Name: "api"}}},
	}
	got := dedupeIssues(in)
	if len(got) != 2 {
		t.Fatalf("expected both namespaces' issues kept, got %d: %+v", len(got), got)
	}
}

func TestArgoResourceChanges_TakesTreeHealthWhenCRHasNone(t *testing.T) {
	root := argoApp(map[string]any{
		"resourceHealthSource": "appTree",
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "staging", "name": "radar-hub", "status": "Synced"},
			map[string]any{"kind": "Service", "namespace": "staging", "name": "radar-hub", "status": "Synced", "health": map[string]any{"status": "Progressing", "message": "argo says so"}},
			map[string]any{"kind": "ConfigMap", "namespace": "staging", "name": "vars", "status": "Synced"},
			map[string]any{"kind": "SealedSecret", "namespace": "staging", "name": "x", "status": "Synced"},
		},
	})
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, Nodes: []gitopstree.Node{
		{Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "staging", Name: "radar-hub"}, Health: "Degraded", HealthSource: gitopstree.HealthSourceRadar, HealthReason: "CrashLoopBackOff", HealthMessage: "back-off restarting failed container", HealthSeverity: "critical"},
		{Ref: gitopstree.ResourceRef{Kind: "Service", Namespace: "staging", Name: "radar-hub"}, Health: "Healthy", HealthSource: gitopstree.HealthSourceRadar},
		{Ref: gitopstree.ResourceRef{Kind: "ConfigMap", Namespace: "staging", Name: "vars"}, Health: ""},
	}}
	byName := map[string]Change{}
	for _, c := range argoResourceChanges(root, tree, nil) {
		byName[c.Ref.Name+"/"+c.Ref.Kind] = c
	}
	dep := byName["radar-hub/Deployment"]
	if dep.Health != "Degraded" || dep.HealthSource != "radar" || dep.HealthReason != "CrashLoopBackOff" || dep.Message != "back-off restarting failed container" || dep.Category != CategoryDegraded {
		t.Errorf("Deployment should take the tree's Radar-derived health with provenance, got %+v", dep)
	}
	svc := byName["radar-hub/Service"]
	if svc.Health != "Progressing" || svc.HealthSource != "controller" || svc.Message != "argo says so" {
		t.Errorf("Service has controller health in the CR; it must win over the tree, got %+v", svc)
	}
	if cm := byName["vars/ConfigMap"]; cm.Health != "" || cm.HealthSource != "" {
		t.Errorf("ConfigMap has no health anywhere; must stay empty, got %+v", cm)
	}
	if ss := byName["x/SealedSecret"]; ss.Health != "" {
		t.Errorf("SealedSecret is not in the tree; must stay empty, got %+v", ss)
	}
}

// TestArgoResourceChanges_APIOverlayBeatsInlineValue: when the host filled
// the tree from Argo's API, a value the CR still carries inline is older
// and must not win.
func TestArgoResourceChanges_APIOverlayBeatsInlineValue(t *testing.T) {
	root := argoApp(map[string]any{
		"resourceHealthSource": "appTree",
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "p", "name": "web", "status": "Synced", "health": map[string]any{"status": "Degraded", "message": "old story"}},
		},
	})
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, HealthFromAPI: true, Nodes: []gitopstree.Node{
		{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "p", Name: "web"}, Health: "Healthy", HealthSource: gitopstree.HealthSourceControllerAPI},
	}}
	out := argoResourceChanges(root, tree, nil)
	if len(out) != 1 || out[0].Health != "Healthy" || out[0].HealthSource != "controllerApi" || out[0].Message != "" {
		t.Errorf("API overlay must beat the CR's inline value, got %+v", out)
	}
}

// TestBuildIssues_RadarDerivedHealthYieldsEngineIssue pins the Argo 3
// shape: no per-resource health in the CR, the tree carries the issues
// engine's finding (overlaid by the host), and the resulting Issue is the
// engine's finding — its reason, message and severity, with source=radar —
// not an Argo-vocabulary "is Degraded" row.
func TestBuildIssues_RadarDerivedHealthYieldsEngineIssue(t *testing.T) {
	root := argoApp(map[string]any{
		"health":               map[string]any{"status": "Degraded"},
		"resourceHealthSource": "appTree",
		"resources": []any{
			map[string]any{"group": "external-secrets.io", "kind": "ClusterSecretStore", "name": "platform", "status": "Synced"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "platform", "name": "web", "status": "Synced"},
		},
	})
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, Nodes: []gitopstree.Node{
		{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "external-secrets.io", Kind: "ClusterSecretStore", Name: "platform"}, Health: "Degraded", HealthSource: gitopstree.HealthSourceRadar, HealthReason: "Ready: InvalidProviderConfig", HealthMessage: "no route to host", HealthSeverity: "warning"},
		{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "platform", Name: "web"}, Health: "Degraded", HealthSource: gitopstree.HealthSourceRadar, HealthReason: "CrashLoopBackOff", HealthMessage: "back-off restarting", HealthSeverity: "critical"},
	}}
	tree.Summary = gitopstree.Summarize(tree.Nodes)
	issues := buildIssues(root, tree, "argocd", &fakeResolver{})
	if len(issues) != 2 {
		t.Fatalf("expected one Issue per Radar-derived Degraded resource, got %d: %+v", len(issues), issues)
	}
	// Severity-sorted: the critical crashloop first.
	if issues[0].Reason != "CrashLoopBackOff" || issues[0].Severity != SeverityCritical || issues[0].Source != "radar" {
		t.Errorf("crashloop Issue = %+v, want engine reason, critical, source=radar", issues[0])
	}
	if issues[1].Reason != "Ready: InvalidProviderConfig" || issues[1].Severity != SeverityWarning || issues[1].Source != "radar" {
		t.Errorf("condition Issue = %+v, want engine reason, WARNING (engine severity, not promoted), source=radar", issues[1])
	}
	if !strings.Contains(issues[1].Message, "no route to host") {
		t.Errorf("Message = %q, want the engine message", issues[1].Message)
	}
	for _, iss := range issues {
		if iss.Reason == "DegradedResources" {
			t.Errorf("tree-summary fallback must not fire when per-resource findings exist: %+v", iss)
		}
	}

	// Warning-tier findings alone still name their resources; the count
	// must not stack on them either.
	tree.Nodes = tree.Nodes[:1]
	tree.Summary = gitopstree.Summarize(tree.Nodes)
	for _, iss := range buildIssues(root, tree, "argocd", &fakeResolver{}) {
		if iss.Reason == "DegradedResources" || iss.Reason == "PossibleCause" {
			t.Errorf("neither the count nor an events lead may stack on a warning-tier finding: %+v", iss)
		}
	}
}

// TestBuildIssues_TopologyReadIsWarningAndSilentOnHealthyApp: Radar's own
// topology read (no engine reason) is an observation, not a verdict — a
// warning-tier Issue on a Degraded app, and no Issue at all when Argo calls
// the app Healthy.
func TestBuildIssues_TopologyReadIsWarningAndSilentOnHealthyApp(t *testing.T) {
	mk := func(health string) *unstructured.Unstructured {
		return argoApp(map[string]any{
			"health":               map[string]any{"status": health},
			"resourceHealthSource": "appTree",
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "status": "Synced"},
			},
		})
	}
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, Nodes: []gitopstree.Node{
		{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "prod", Name: "web"}, Health: "Degraded", HealthSource: gitopstree.HealthSourceRadar},
	}}
	tree.Summary = gitopstree.Summarize(tree.Nodes)
	degraded := buildIssues(mk("Degraded"), tree, "argocd", &fakeResolver{})
	if len(degraded) != 1 || degraded[0].Severity != SeverityWarning || degraded[0].Source != "radar" {
		t.Errorf("topology read on a Degraded app = %+v, want one warning-tier radar Issue", degraded)
	}
	for _, iss := range buildIssues(mk("Healthy"), tree, "argocd", &fakeResolver{}) {
		if iss.Scope == ScopeResource || iss.Reason == "DegradedResources" {
			t.Errorf("neither a per-resource Issue nor the degraded count may contradict a Healthy app, got %+v", iss)
		}
	}
}

// TestBuildIssues_EventsLeadYieldsToRadarFinding: once the tree carries a
// Radar-sourced finding for a resource (even a warning-tier one), the
// Warning-event lead stays out — it would only restate the same app.
func TestBuildIssues_EventsLeadYieldsToRadarFinding(t *testing.T) {
	root := argoApp(map[string]any{
		"health":               map[string]any{"status": "Degraded"},
		"resourceHealthSource": "appTree",
		"resources": []any{
			map[string]any{"group": "radar.demo", "kind": "Gadget", "namespace": "demo", "name": "g", "status": "Synced"},
		},
	})
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, Nodes: []gitopstree.Node{
		{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "radar.demo", Kind: "Gadget", Namespace: "demo", Name: "g"}, Health: "Degraded", HealthSource: gitopstree.HealthSourceRadar, HealthReason: "Ready: NotConfigured", HealthMessage: "no config", HealthSeverity: "warning"},
	}}
	tree.Summary = gitopstree.Summarize(tree.Nodes)
	r := &fakeResolver{events: map[string][]EventSummary{"g": {{Type: "Warning", Reason: "Bad", Message: "boom", Count: 9}}}}
	for _, iss := range buildIssues(root, tree, "argocd", r) {
		if iss.Reason == "PossibleCause" {
			t.Errorf("events lead must not stack on a Radar finding, got %+v", iss)
		}
	}
}

func TestBuildIssues_ControllerHealthIssueKeepsArgoVocabulary(t *testing.T) {
	root := argoApp(map[string]any{
		"health": map[string]any{"status": "Degraded"},
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "platform", "name": "web", "status": "Synced", "health": map[string]any{"status": "Degraded"}},
		},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %+v", len(issues), issues)
	}
	if issues[0].Reason != "Degraded" || issues[0].Source != "controller" || issues[0].Severity != SeverityCritical {
		t.Errorf("controller-sourced Issue = %+v, want Reason=Degraded, Source=controller, critical", issues[0])
	}
}

// TestBuildIssues_TreeFallbackNotSuppressedByInfoIssue: a running sync is
// informational and does not explain degraded resources, so the tree-summary
// fallback must still fire alongside it.
func TestBuildIssues_TreeFallbackNotSuppressedByInfoIssue(t *testing.T) {
	root := argoApp(map[string]any{
		"health":         map[string]any{"status": "Degraded"},
		"operationState": map[string]any{"phase": "Running"},
		"resources":      []any{},
	})
	tree := &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 2}}
	issues := buildIssues(root, tree, "argocd", nil)
	var sawRunning, sawTree bool
	for _, iss := range issues {
		if iss.Reason == "Running" {
			sawRunning = true
		}
		if iss.Reason == "DegradedResources" {
			sawTree = true
		}
	}
	if !sawRunning || !sawTree {
		t.Errorf("want both the Running info row and the DegradedResources fallback, got %+v", issues)
	}
}

func TestBuildIssues_RemoteDestinationSkipsLocalCauseBridge(t *testing.T) {
	root := argoApp(map[string]any{
		"health": map[string]any{"status": "Degraded"},
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "status": "Synced", "health": map[string]any{"status": "Degraded"}},
		},
	})
	r := &fakeResolver{problems: map[string][]ResourceProblem{"web": {{Reason: "CrashLoopBackOff", Message: "a LOCAL deployment's problem", Severity: "critical"}}}}
	issues := buildIssues(root, &gitopstree.ResourceTree{RemoteDestination: true}, "argocd", r)
	if len(issues) != 1 || issues[0].Cause != "" {
		t.Errorf("remote app must not borrow a local resource's cause, got %+v", issues)
	}
	local := buildIssues(root, &gitopstree.ResourceTree{}, "argocd", r)
	if len(local) != 1 || local[0].Cause == "" {
		t.Errorf("in-cluster app keeps the cause bridge, got %+v", local)
	}
}

func TestBuildChanges_RemoteDestinationSkipsLocalEnrichment(t *testing.T) {
	root := argoApp(map[string]any{
		"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "status": "OutOfSync"},
		},
	})
	r := &fakeResolver{events: map[string][]EventSummary{"web": {{Type: "Warning", Reason: "BackOff", Message: "local pod"}}}}
	remote := buildChanges(root, &gitopstree.ResourceTree{RemoteDestination: true}, "argocd", r)
	if len(remote) != 1 || len(remote[0].RecentEvents) != 0 || remote[0].Drift != nil {
		t.Errorf("remote app must not carry local events/drift, got %+v", remote)
	}
	local := buildChanges(root, &gitopstree.ResourceTree{}, "argocd", r)
	if len(local) != 1 || len(local[0].RecentEvents) != 1 {
		t.Errorf("in-cluster app keeps event enrichment, got %+v", local)
	}
}

func TestBuild_SummaryCarriesHealthModeAndDestination(t *testing.T) {
	root := argoApp(map[string]any{"resourceHealthSource": "appTree"})
	tree := &gitopstree.ResourceTree{HealthMode: gitopstree.HealthModeAppTree, RemoteDestination: true}
	out := Build(root, tree, nil)
	if out.Summary.ResourceHealthMode != "appTree" || !out.Summary.RemoteDestination {
		t.Errorf("Summary = %+v, want resourceHealthMode=appTree, remoteDestination=true", out.Summary)
	}
}

func TestBuildIssues_RemoteDestinationOffersNoLocalRemediation(t *testing.T) {
	root := argoApp(map[string]any{
		"operationState": map[string]any{"phase": "Failed", "message": `namespaces "payments" not found`},
	})
	root.Object["spec"] = map[string]any{"destination": map[string]any{"name": "prod-spoke"}}
	issues := buildIssues(root, nil, "argocd", nil)
	var op *Issue
	for i := range issues {
		if issues[i].Scope == ScopeOperation {
			op = &issues[i]
		}
	}
	if op == nil {
		t.Fatalf("no operation issue in %+v", issues)
	}
	if op.Remediation != nil {
		t.Errorf("remote Application must not offer a fix that acts on this cluster, got %+v", op.Remediation)
	}
	if !strings.Contains(op.Action, "destination cluster") || !strings.Contains(op.Action, "payments") {
		t.Errorf("Action = %q, want the namespace named on the destination cluster", op.Action)
	}
}

func TestBuild_DestinationlessAppIsNotReportedRemote(t *testing.T) {
	root := argoApp(map[string]any{})
	delete(root.Object, "spec")
	tree := &gitopstree.ResourceTree{RemoteDestination: true}
	if out := Build(root, tree, nil); out.Summary.RemoteDestination {
		t.Error("an Application with no destination is invalid, not deploying elsewhere")
	}
}

// An operation held by a sync window stays Running with Argo's "blocked by
// sync window" message; the issue must say so instead of "currently running",
// and a termination requested meanwhile must say it waits for the window too.
func TestBuildIssuesArgoSyncWindowBlockedOperation(t *testing.T) {
	for _, tc := range []struct {
		phase, message, wantReason string
	}{
		{phase: "Running", message: "Sync operation blocked by sync window", wantReason: "SyncWindowBlocked"},
		{phase: "Terminating", message: "Sync operation blocked by sync window", wantReason: "SyncWindowBlocked"},
		{phase: "Running", message: "waiting for completion of hook batch/Job/migrate", wantReason: "Running"},
	} {
		t.Run(tc.phase+"/"+tc.message, func(t *testing.T) {
			root := argoApp(map[string]any{
				"operationState": map[string]any{"phase": tc.phase, "message": tc.message},
			})
			issues := buildIssues(root, nil, "argocd", nil)
			if len(issues) != 1 || issues[0].Reason != tc.wantReason {
				t.Fatalf("issues = %+v, want one %s issue", issues, tc.wantReason)
			}
			if tc.wantReason == "SyncWindowBlocked" {
				if issues[0].Severity != SeverityWarning || !strings.Contains(issues[0].Message, "sync window") {
					t.Fatalf("blocked issue = %+v, want a warning naming the sync window", issues[0])
				}
				if tc.phase == "Running" && !strings.Contains(issues[0].Action, "terminate the operation to drop it") {
					t.Fatalf("blocked action = %q, want guidance to terminate the held operation", issues[0].Action)
				}
			}
		})
	}
}

// prunedResources is status.resources as Argo reports it while the empty-render
// guard holds: every managed resource requires pruning.
func prunedResources() []any {
	return []any{
		map[string]any{"version": "v1", "kind": "Service", "namespace": "demo", "name": "web", "status": "OutOfSync", "requiresPruning": true},
		map[string]any{"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "demo", "name": "web", "status": "OutOfSync", "requiresPruning": true},
	}
}

func TestBuildIssuesArgoEmptyAutoSyncAdvice(t *testing.T) {
	message := "Skipping sync attempt to [new-revision]: auto-sync will wipe out all resources"
	for _, phase := range []string{"", "Failed", "Error"} {
		for _, opMessage := range []string{"admission webhook denied the request", ""} {
			root := argoApp(map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "resources": prunedResources(), "conditions": []any{map[string]any{"type": "SyncError", "message": message, "lastTransitionTime": "2026-10-09T23:58:00Z"}}})
			_ = unstructured.SetNestedMap(root.Object, map[string]any{"prune": true, "selfHeal": true}, "spec", "syncPolicy", "automated")
			if phase != "" {
				_ = unstructured.SetNestedMap(root.Object, map[string]any{"phase": phase, "message": opMessage}, "status", "operationState")
			}
			got := buildIssues(root, nil, "argocd", nil)
			want := 1
			if phase != "" {
				want++
			}
			if len(got) != want {
				t.Fatalf("want %d issues, got %+v", want, got)
			}
			var found bool
			for _, d := range got {
				if d.Reason == "AutoSyncBlockedEmpty" {
					found = true
					if d.Scope != ScopeCondition || !strings.Contains(d.Cause, "reported render included none of this Application's managed resources") || !strings.Contains(d.Action, "a sync with Prune enabled could delete all of them") || !strings.Contains(d.Action, "allowEmpty") || strings.Contains(d.Action, "retry") || d.Remediation != nil {
						t.Fatalf("expected condition-only safe advice, got %+v", d)
					}
					if !strings.HasPrefix(d.Message, "Auto-sync blocked") || d.RawMessage != message {
						t.Fatalf("headline must lead with the meaning and keep the controller text raw: %+v", d)
					}
				}
			}
			if !found {
				t.Fatalf("missing empty guard alongside stale operation: %+v", got)
			}
		}
	}
}

func TestBuildIssuesArgoFailedAttemptConditionDedup(t *testing.T) {
	for _, phase := range []string{"Failed", "Error"} {
		for _, message := range []string{"Failed sync attempt to [old]: failed to apply", "Failed last sync attempt to [old]: failed to apply", "Skipping sync attempt to [new]: auto-sync will wipe out all resources", "a different sync error"} {
			root := argoApp(map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "resources": prunedResources(), "operationState": map[string]any{"phase": phase, "message": "failed to apply"}, "conditions": []any{map[string]any{"type": "SyncError", "message": message, "lastTransitionTime": "2026-10-09T23:58:00Z"}}})
			_ = unstructured.SetNestedMap(root.Object, map[string]any{"prune": true, "selfHeal": true}, "spec", "syncPolicy", "automated")
			got := buildIssues(root, nil, "argocd", nil)
			want := 2
			if strings.HasPrefix(message, "Failed") {
				want = 1
			}
			if len(got) != want {
				t.Fatalf("%s/%s: want %d, got %+v", phase, message, want, got)
			}
		}
	}
}

func TestBuildIssuesArgoStaleEmptyGuard(t *testing.T) {
	guard := []any{map[string]any{"type": "SyncError", "message": "Skipping sync attempt to [old]: auto-sync will wipe out all resources", "lastTransitionTime": "2026-10-09T23:58:00Z"}}
	for _, sync := range []string{"Synced", "Unknown", ""} {
		root := argoApp(map[string]any{"sync": map[string]any{"status": sync}, "resources": prunedResources(), "conditions": guard})
		if got := buildIssues(root, nil, "argocd", nil); len(got) != 0 {
			t.Fatalf("%s: stale guard: %+v", sync, got)
		}
	}
	// Argo leaves the condition behind when a sync window blocks auto-sync
	// after the render recovers. Later drift makes the app OutOfSync again,
	// but no resource requires pruning, so the guard is not what holds it.
	drifted := []any{
		map[string]any{"version": "v1", "kind": "Service", "namespace": "demo", "name": "web", "status": "Synced"},
		map[string]any{"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "demo", "name": "web", "status": "OutOfSync"},
	}
	for name, resources := range map[string][]any{"stale guard plus drift": drifted, "no resources": nil} {
		root := argoApp(map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "operationState": map[string]any{"phase": "Succeeded"}, "conditions": guard})
		if resources != nil {
			_ = unstructured.SetNestedSlice(root.Object, resources, "status", "resources")
		}
		_ = unstructured.SetNestedMap(root.Object, map[string]any{"prune": true}, "spec", "syncPolicy", "automated")
		got := buildIssues(root, nil, "argocd", nil)
		var drift bool
		for _, issue := range got {
			if issue.Reason == "AutoSyncBlockedEmpty" || issue.Severity == SeverityCritical {
				t.Fatalf("%s: stale guard raised: %+v", name, got)
			}
			drift = drift || issue.Reason == "SelfHealDisabled"
		}
		if !drift {
			t.Fatalf("%s: the real drift must still surface: %+v", name, got)
		}
	}
}

// With the guard holding, any sync prunes everything: no row may tell the
// operator to sync, and a drift row would misexplain the OutOfSync.
func TestBuildIssuesArgoEmptyGuardSuppressesSyncAdvice(t *testing.T) {
	recent := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	for name, automated := range map[string]map[string]any{
		"self-heal off": {"prune": true},
		"self-heal on":  {"prune": true, "selfHeal": true},
	} {
		root := argoApp(map[string]any{
			"sync":           map[string]any{"status": "OutOfSync"},
			"resources":      prunedResources(),
			"operationState": map[string]any{"phase": "Succeeded"},
			"reconciledAt":   recent,
			"conditions":     []any{map[string]any{"type": "SyncError", "message": "Skipping sync attempt to [abc]: auto-sync will wipe out all resources"}},
		})
		_ = unstructured.SetNestedMap(root.Object, automated, "spec", "syncPolicy", "automated")
		got := buildIssues(root, nil, "argocd", nil)
		if len(got) != 1 || got[0].Reason != "AutoSyncBlockedEmpty" {
			t.Fatalf("%s: want only the guard, got %+v", name, got)
		}
	}
}

func TestBuildIssuesArgoDriftAdviceRespectsSyncHazards(t *testing.T) {
	shared := []any{map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}}
	for _, tc := range []struct {
		name, reason, wantAction string
		automated                map[string]any
		status                   map[string]any
	}{
		{"manual, shared", "ManualDrift", "also tracked by Application payments", nil, map[string]any{"conditions": shared}},
		{"self-heal off, shared", "SelfHealDisabled", "also tracked by Application payments", map[string]any{"prune": true}, map[string]any{"conditions": shared}},
		{"manual, empty render", "ManualDrift", "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation.", nil, map[string]any{"resources": prunedResources()}},
		{"manual, plain drift", "ManualDrift", "before deciding whether to sync", nil, map[string]any{}},
	} {
		status := map[string]any{"sync": map[string]any{"status": "OutOfSync"}}
		for k, v := range tc.status {
			status[k] = v
		}
		root := argoApp(status)
		if tc.automated != nil {
			_ = unstructured.SetNestedMap(root.Object, tc.automated, "spec", "syncPolicy", "automated")
		}
		var drift *Issue
		for _, issue := range buildIssues(root, nil, "argocd", nil) {
			if issue.Reason == tc.reason {
				drift = &issue
			}
		}
		if drift == nil {
			t.Fatalf("%s: missing %s", tc.name, tc.reason)
		}
		if !strings.Contains(drift.Action, tc.wantAction) {
			t.Errorf("%s: action %q, want %q", tc.name, drift.Action, tc.wantAction)
		}
		if tc.wantAction == "before deciding whether to sync" {
			if drift.Hazard != "" {
				t.Errorf("%s: plain drift must not carry a hazard: %+v", tc.name, drift)
			}
		} else if drift.Hazard != drift.Action {
			t.Errorf("%s: resource rows need the same hazard as the drift advice: %+v", tc.name, drift)
		}
		if tc.wantAction != "before deciding whether to sync" && (strings.Contains(drift.Action, "click Sync") || strings.Contains(drift.Message, "click Sync") || strings.Contains(drift.Message, "until you sync")) {
			t.Errorf("%s: sync advice despite the hazard: %+v", tc.name, drift)
		}
	}
}

func TestBuildIssuesCarriesConditionSyncHazardWithoutFailedOperation(t *testing.T) {
	for _, tc := range []struct {
		condition, message, reason string
	}{
		{"SyncError", "Skipping sync attempt to [abc]: auto-sync will wipe out all resources", "AutoSyncBlockedEmpty"},
		{"SharedResourceWarning", "ConfigMap/settings is part of applications argocd/billing and payments", "SharedResourceWarning"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			root := argoApp(map[string]any{
				"sync":       map[string]any{"status": "OutOfSync"},
				"resources":  prunedResources(),
				"conditions": []any{map[string]any{"type": tc.condition, "message": tc.message}},
			})
			_ = unstructured.SetNestedMap(root.Object, map[string]any{"prune": true}, "spec", "syncPolicy", "automated")
			if tc.condition == "SharedResourceWarning" {
				unstructured.RemoveNestedField(root.Object, "status", "resources")
			}
			for _, issue := range buildIssues(root, nil, "argocd", nil) {
				if issue.Reason == tc.reason {
					if want := argoSyncHazardAction(root); want == "" || issue.Hazard != want {
						t.Fatalf("condition must carry the hazard for resource rows: %+v, want %q", issue, want)
					}
					return
				}
			}
			t.Fatal("missing condition issue")
		})
	}
}

func TestArgoApplicationConditionsNameWhatTheWarningCannot(t *testing.T) {
	root := argoApp(map[string]any{"conditions": []any{
		map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"},
		map[string]any{"type": "OrphanedResourceWarning", "message": "Application has 3 orphaned resources"},
	}})
	for _, issue := range argoApplicationConditions(root, argoSyncHazardAction(root)) {
		switch issue.Reason {
		case "SharedResourceWarning":
			guidance := diagnose.ArgoConditionGuidance(issue.Reason, "argocd/billing", []string{"Deployment/web is part of applications argocd/billing and payments"})
			if issue.Action != guidance.Action || issue.ActionPrimary != guidance.ActionPrimary || issue.ActionSecondaryTitle != guidance.ActionSecondaryTitle || !reflect.DeepEqual(issue.ActionSecondary, guidance.ActionSecondary) {
				t.Fatalf("shared row lost split or full guidance: %+v", issue)
			}
			if !strings.HasPrefix(issue.Action, "To leave it with Application payments, ") || strings.Contains(issue.Action, "These resources") {
				t.Errorf("shared row must name the other owner in the singular: %q", issue.Action)
			}
		case "OrphanedResourceWarning":
			if !strings.Contains(issue.Action, "argocd app resources argocd/billing --orphaned") {
				t.Errorf("orphan row must say where to see which: %q", issue.Action)
			}
		}
	}
}

func TestBuildIssuesArgoFailedAttemptWithoutOperationMessage(t *testing.T) {
	for _, phase := range []string{"Failed", "Error"} {
		for _, prefix := range []string{"Failed sync attempt", "Failed last sync attempt"} {
			root := argoApp(map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "operationState": map[string]any{"phase": phase, "message": ""}, "conditions": []any{map[string]any{"type": "SyncError", "message": prefix + ` to x: namespaces "foo" not found`}}})
			got := buildIssues(root, nil, "argocd", nil)
			var found bool
			for _, issue := range got {
				if issue.Scope == ScopeCondition && issue.Reason == "SyncError" {
					found = true
					if issue.Cause == "" || issue.Remediation == nil || issue.Remediation.Target != "foo" || issue.Action == "" {
						t.Fatalf("%s/%s: lost actionable condition: %+v", phase, prefix, issue)
					}
				}
			}
			if !found {
				t.Fatalf("%s/%s: missing condition: %+v", phase, prefix, got)
			}
		}
	}
}

func TestBuildIssuesArgoFailedAttemptRemoteRemediation(t *testing.T) {
	root := argoApp(map[string]any{"operationState": map[string]any{"phase": "Failed", "message": ""}, "conditions": []any{map[string]any{"type": "SyncError", "message": `Failed sync attempt to x: namespaces "foo" not found`}}})
	_ = unstructured.SetNestedField(root.Object, "https://remote.example.com", "spec", "destination", "server")
	got := buildIssues(root, nil, "argocd", nil)
	for _, issue := range got {
		if issue.Scope == ScopeCondition {
			if issue.Cause == "" || issue.Remediation != nil || !strings.Contains(issue.Action, "destination cluster") {
				t.Fatalf("remote condition must keep cause without a local mutation: %+v", issue)
			}
			return
		}
	}
	t.Fatalf("missing actionable remote condition: %+v", got)
}

// A failed sync's one-click fix (create the namespace, then sync) and its
// "retry" advice are syncs too; they must not survive a sync hazard.
func TestBuildIssuesArgoSyncHazardDisarmsRetryAdvice(t *testing.T) {
	sharedWarning := map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}
	guard := map[string]any{"type": "SyncError", "message": "Skipping sync attempt to [new]: auto-sync will wipe out all resources"}
	for _, tc := range []struct {
		name   string
		status map[string]any
		want   string
	}{
		{"failed namespace sync, then an empty render", map[string]any{
			"sync": map[string]any{"status": "OutOfSync"}, "resources": prunedResources(),
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo" not found`},
			"conditions":     []any{guard},
		}, "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation."},
		{"failed namespace sync, everything else extraneous", map[string]any{
			"sync": map[string]any{"status": "Synced"}, "resources": prunedResources(),
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo" not found`},
		}, "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation."},
		{"failed namespace sync with shared resources", map[string]any{
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo" not found`},
			"conditions":     []any{sharedWarning},
		}, "also tracked by Application payments"},
		{"failed-attempt condition carrying the namespace fix, shared", map[string]any{
			"sync":           map[string]any{"status": "OutOfSync"},
			"operationState": map[string]any{"phase": "Failed", "message": ""},
			"conditions":     []any{map[string]any{"type": "SyncError", "message": `Failed sync attempt to x: namespaces "demo" not found`}, sharedWarning},
		}, "also tracked by Application payments"},
		{"generic sync error with shared resources", map[string]any{
			"sync":       map[string]any{"status": "OutOfSync"},
			"conditions": []any{map[string]any{"type": "SyncError", "message": "a different sync error"}, sharedWarning},
		}, "also tracked by Application payments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checked int
			for _, issue := range buildIssues(argoApp(tc.status), nil, "argocd", nil) {
				if issue.Reason == "AutoSyncBlockedEmpty" || issue.Reason == "SharedResourceWarning" {
					continue
				}
				checked++
				if issue.Remediation != nil {
					t.Errorf("%s still offers a fix that syncs: %+v", issue.Reason, issue)
				}
				// The failure card keeps its next step and states the hazard
				// apart from it, ahead of the cause's own advice; other rows
				// replace their sync advice with the hazard.
				warning := issue.Action
				if issue.Severity == SeverityCritical && issue.Scope == ScopeOperation {
					warning = issue.Hazard
					if issue.Action == "" || strings.Contains(issue.Action, tc.want) {
						t.Errorf("%s: next step %q must be present and not repeat the hazard", issue.Reason, issue.Action)
					}
				} else if issue.Hazard != issue.Action {
					t.Errorf("%s: resource rows need the same hazard as the action: %+v", issue.Reason, issue)
				}
				if !strings.Contains(warning, tc.want) || strings.Contains(issue.Action, "retry") {
					t.Errorf("%s warning %q, action %q, want %q and no retry", issue.Reason, warning, issue.Action, tc.want)
				}
			}
			if checked == 0 {
				t.Fatal("no failure row to check")
			}
		})
	}
}

// A remote failure's next step names the destination cluster; a hazard warns
// alongside it rather than replacing it.
func TestBuildIssuesArgoRemoteFailureKeepsNextStepBesideHazard(t *testing.T) {
	root := argoApp(map[string]any{
		"sync":           map[string]any{"status": "OutOfSync"},
		"operationState": map[string]any{"phase": "Failed", "message": `namespaces "demo" not found`},
		"conditions":     []any{map[string]any{"type": "SharedResourceWarning", "message": "Deployment/web is part of applications argocd/billing and payments"}},
	})
	_ = unstructured.SetNestedField(root.Object, "https://remote.example.com", "spec", "destination", "server")
	for _, issue := range buildIssues(root, nil, "argocd", nil) {
		if issue.Severity != SeverityCritical || issue.Scope != ScopeOperation {
			continue
		}
		if !strings.Contains(issue.Action, "destination cluster") || !strings.Contains(issue.Hazard, "also tracked by Application payments") || issue.Remediation != nil {
			t.Fatalf("want the destination-cluster step and the shared-ownership hazard, no fix: %+v", issue)
		}
		return
	}
	t.Fatal("missing operation failure")
}

func TestFluxDependencyChangesDoNotClaimInventoryOwnership(t *testing.T) {
	tree := &gitopstree.ResourceTree{
		Nodes: []gitopstree.Node{
			{ID: "source", Dependency: true, Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "OCIRepository", Name: "chart"}},
			{ID: "ordering", Dependency: true, Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "Kustomization", Name: "base"}},
			{ID: "managed", Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "Deployment", Name: "app"}},
		},
		Edges: []gitopstree.Edge{
			{Source: "root", Target: "source", Type: gitopstree.EdgeSource},
			{Source: "root", Target: "ordering", Type: gitopstree.EdgeDependsOn},
			{Source: "root", Target: "managed", Type: gitopstree.EdgeOwns},
		},
	}
	changes := buildChanges(nil, tree, "fluxcd", nil)
	if len(changes) != 3 {
		t.Fatalf("changes = %+v", changes)
	}
	for _, change := range changes {
		if change.Ref.Kind == "Deployment" {
			if !strings.Contains(change.PartialNote, "inventory confirms") {
				t.Fatalf("managed note = %s", change.PartialNote)
			}
		} else if strings.Contains(change.PartialNote, "inventory confirms") || !strings.Contains(change.PartialNote, "dependency") {
			t.Fatalf("dependency misrepresented as managed: %+v", change)
		}
	}
}

func TestFluxUnobservedDependenciesDoNotClaimSync(t *testing.T) {
	tree := &gitopstree.ResourceTree{
		Nodes: []gitopstree.Node{{ID: "source", Dependency: true, Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "prod", Name: "absent"}}},
		Edges: []gitopstree.Edge{{Source: "root", Target: "source", Type: gitopstree.EdgeSource}},
	}
	changes := buildChanges(nil, tree, "fluxcd", nil)
	if len(changes) != 1 || changes[0].Category != CategoryUnknown || changes[0].HasLive {
		t.Fatalf("unobserved source changes = %+v", changes)
	}
	tree.Nodes[0].Ref.UID = "observed-source"
	tree.Nodes[0].Sync, tree.Nodes[0].Health = "Unknown", "Unknown"
	changes = buildChanges(nil, tree, "fluxcd", nil)
	if len(changes) != 1 || changes[0].Category != CategoryUnknown || !changes[0].HasLive {
		t.Fatalf("unknown source status changes = %+v", changes)
	}
}

func TestInlineHelmReleaseSummaryKeepsDeclaredSource(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"namespace": "team", "name": "app"},
		"spec":     map[string]any{"chart": map[string]any{"spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}},
		"status":   map[string]any{"helmChart": "team/team-app"},
	}}
	if got := buildSummary(root, "fluxcd").Source; got != "HelmRepository/repo" {
		t.Fatalf("source summary = %q", got)
	}
}

func TestBuildIssuesArgoRollbackRevisionMismatch(t *testing.T) {
	for _, syncStatus := range []string{"Synced", "OutOfSync"} {
		for _, automated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/automated=%v", syncStatus, automated), func(t *testing.T) {
				root := argoApp(map[string]any{
					"sync": map[string]any{"status": syncStatus},
					"operationState": map[string]any{
						"phase": "Succeeded",
						"operation": map[string]any{
							"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}},
							"sync": map[string]any{"revisions": []any{"old-a", "old-b"}},
						},
						"syncResult": map[string]any{"revisions": []any{"new-a", "new-b"}},
					},
				})
				if automated {
					_ = unstructured.SetNestedMap(root.Object, map[string]any{}, "spec", "syncPolicy", "automated")
				}
				issues := buildIssues(root, nil, "argocd", nil)
				if len(issues) != 1 {
					t.Fatalf("expected one mismatch warning, got %+v", issues)
				}
				issue := issues[0]
				if issue.Reason != "RollbackRevisionMismatch" || issue.Severity != SeverityWarning || issue.Scope != ScopeOperation || issue.Message != "Last rollback deployed different sources or revisions than requested: new-a, new-b instead of old-a, old-b." {
					t.Fatalf("unexpected mismatch warning: %+v", issue)
				}
				if issue.Cause != "On Argo CD before 2.12, rolling back across a single-source/multi-source change or to a multi-source entry can deploy the wrong revisions or render nothing; with prune, it can delete resources." || issue.Action != "Check the Argo CD controller version, then sync the intended revision manually." {
					t.Fatalf("unexpected recovery advice: %+v", issue)
				}
			})
		}
	}
}

func TestBuildIssuesArgoSingleSourceRollbackMismatchDoesNotBlameMultiSource(t *testing.T) {
	root := argoApp(map[string]any{
		"sync": map[string]any{"status": "Synced"},
		"operationState": map[string]any{
			"phase": "Succeeded",
			"operation": map[string]any{
				"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}},
				"sync": map[string]any{"revision": "old"},
			},
			"syncResult": map[string]any{"revision": "new"},
		},
	})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 1 || issues[0].Reason != "RollbackRevisionMismatch" {
		t.Fatalf("expected one mismatch warning, got %+v", issues)
	}
	if issues[0].Cause != "Argo CD applied different sources or revisions than the rollback requested." || issues[0].Action != "Sync the intended revision manually, then check the result." {
		t.Fatalf("single-source mismatch advice = %+v", issues[0])
	}
}

func TestBuildHistoryArgoMultiSourceWarning(t *testing.T) {
	for _, tc := range []struct {
		name         string
		entry        map[string]any
		currentMulti bool
		want         bool
	}{
		{name: "current multi-source with singular history", currentMulti: true, entry: map[string]any{"revision": "a", "source": map[string]any{"path": "app"}}, want: true},
		{name: "singular source", entry: map[string]any{"revision": "a,b", "source": map[string]any{"path": "app"}}},
		{name: "sources array with one source", entry: map[string]any{"sources": []any{map[string]any{"path": "app"}}}, want: true},
		{name: "revisions array with one revision", entry: map[string]any{"revisions": []any{"a"}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.entry["id"] = int64(0)
			root := argoApp(map[string]any{"history": []any{tc.entry}})
			if tc.currentMulti {
				_ = unstructured.SetNestedSlice(root.Object, []any{map[string]any{"path": "current"}}, "spec", "sources")
			}
			history := BuildHistory(root)
			if len(history) != 1 || history[0].RollbackMultiSourceWarning != tc.want {
				t.Fatalf("history = %+v, want rollbackMultiSourceWarning=%v", history, tc.want)
			}
			encoded, err := json.Marshal(history[0])
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			if got, present := fields["rollbackMultiSourceWarning"]; present != tc.want || (present && got != true) {
				t.Fatalf("history JSON = %s, want rollbackMultiSourceWarning present=%v and true", encoded, tc.want)
			}
			if _, present := fields["multiSource"]; present {
				t.Fatalf("history JSON retains the old warning key: %s", encoded)
			}
		})
	}
}

func TestBuildIssuesArgoRollbackSourceMismatch(t *testing.T) {
	for _, syncStatus := range []string{"Synced", "OutOfSync"} {
		t.Run(syncStatus, func(t *testing.T) {
			root := argoApp(map[string]any{
				"sync": map[string]any{"status": syncStatus},
				"operationState": map[string]any{
					"phase": "Succeeded",
					"operation": map[string]any{
						"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}},
						"sync": map[string]any{"revisions": []any{"same"}, "sources": []any{map[string]any{"repoURL": "repo", "path": "historical"}}},
					},
					"syncResult": map[string]any{"revisions": []any{"same"}, "sources": []any{map[string]any{"repoURL": "repo", "path": "current"}}, "source": map[string]any{"repoURL": ""}},
				},
			})
			issues := buildIssues(root, nil, "argocd", nil)
			if len(issues) != 1 || issues[0].Reason != "RollbackRevisionMismatch" || issues[0].Severity != SeverityWarning || issues[0].Message != "Last rollback deployed different sources or revisions than requested." {
				t.Fatalf("expected source mismatch warning instead of success: %+v", issues)
			}
		})
	}
}

func TestBuildDecidesToolByAPIGroup(t *testing.T) {
	sigApp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "app.k8s.io/v1beta1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "shop", "name": "wordpress"},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "message": "all components ready", "lastTransitionTime": "2026-01-01T00:00:00Z"}},
		},
	}}
	got := Build(sigApp, nil, nil)
	if got.Summary.Tool != "" {
		t.Fatalf("SIG Apps Application tool = %q, want none", got.Summary.Tool)
	}
	if !reflect.DeepEqual(got.Capabilities, Capabilities{}) {
		t.Fatalf("SIG Apps Application offered operations: %+v", got.Capabilities)
	}
	if got.Summary.Kind != "Application" || got.Summary.Namespace != "shop" || got.Summary.Name != "wordpress" {
		t.Fatalf("summary identity = %+v", got.Summary)
	}
	if h := BuildHistory(sigApp); h != nil {
		t.Fatalf("SIG Apps Application history = %+v, want none", h)
	}

	argo := Build(argoApp(map[string]any{"sync": map[string]any{"status": "Synced"}}), nil, nil)
	if argo.Summary.Tool != "argocd" || !argo.Capabilities.Sync {
		t.Fatalf("Argo Application tool = %q, sync = %v; want argocd with sync", argo.Summary.Tool, argo.Capabilities.Sync)
	}

	kustomization := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "apps"},
	}}
	if tool := Build(kustomization, nil, nil).Summary.Tool; tool != "fluxcd" {
		t.Fatalf("Flux Kustomization tool = %q, want fluxcd", tool)
	}
}

func TestArgoConfigurationKindsDoNotOfferApplicationOperations(t *testing.T) {
	for _, kind := range []string{"ApplicationSet", "AppProject"} {
		t.Run(kind, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": kind,
				"metadata": map[string]any{"name": "config", "namespace": "gitops"},
			}}
			out := Build(root, nil, nil)
			if out.Summary.Tool != "argocd" {
				t.Fatalf("tool = %q, want argocd", out.Summary.Tool)
			}
			want := Capabilities{UnsupportedReason: "GitOps actions are only available for Argo CD Applications."}
			if !reflect.DeepEqual(out.Capabilities, want) {
				t.Fatalf("capabilities = %+v, want %+v", out.Capabilities, want)
			}
		})
	}
}

func TestDetectStuckDriftLoopRequiresCurrentComparison(t *testing.T) {
	for _, field := range []string{"revision", "source", "missing result"} {
		t.Run(field, func(t *testing.T) {
			root := stuckLoopApp(t)
			switch field {
			case "revision":
				_ = unstructured.SetNestedField(root.Object, "old", "status", "operationState", "syncResult", "revision")
			case "source":
				_ = unstructured.SetNestedField(root.Object, "other", "status", "operationState", "syncResult", "source", "path")
			case "missing result":
				unstructured.RemoveNestedField(root.Object, "status", "operationState", "syncResult")
			}
			result, _, _ := unstructured.NestedMap(root.Object, "status", "operationState", "syncResult")
			_ = unstructured.SetNestedMap(root.Object, map[string]any{"sync": result, "info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}}}, "status", "operationState", "operation")
			if got := detectStuckDriftLoop(root); got != nil {
				t.Fatalf("old apply treated as loop: %+v", got)
			}
			for _, issue := range buildIssues(root, nil, "argocd", nil) {
				if issue.Reason == "StuckDriftLoop" {
					t.Fatalf("build emitted loop: %+v", issue)
				}
			}
		})
	}
}

func TestBuildIssuesRollbackWithoutAppliedRevisions(t *testing.T) {
	root := argoApp(map[string]any{"operationState": map[string]any{
		"phase":      "Succeeded",
		"operation":  map[string]any{"info": []any{map[string]any{"name": "radarhq.io/rollback", "value": "true"}}, "sync": map[string]any{"revision": "old"}},
		"syncResult": map[string]any{},
	}})
	issues := buildIssues(root, nil, "argocd", nil)
	if len(issues) != 1 || issues[0].Reason != "RollbackRevisionMismatch" || issues[0].Message != "Couldn't verify the rollback target old: Argo CD recorded no applied revisions." {
		t.Fatalf("missing verification warning: %+v", issues)
	}
}

func TestBuildIssues_RemoteComparisonOffersNoLocalRemediationOrEventCause(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%t", failed), func(t *testing.T) {
			root := argoApp(map[string]any{
				"health":    map[string]any{"status": "Degraded"},
				"sync":      map[string]any{"comparedTo": map[string]any{"destination": map[string]any{"server": "https://remote.example"}}},
				"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "payments", "name": "web", "status": "Synced"}},
			})
			if failed {
				unstructured.SetNestedMap(root.Object, map[string]any{"phase": "Failed", "message": `namespaces "payments" not found`}, "status", "operationState")
				unstructured.SetNestedSlice(root.Object, []any{map[string]any{"type": "SyncError", "message": `namespaces "payments" not found`}}, "status", "conditions")
			}
			resolver := &fakeResolver{events: map[string][]EventSummary{"web": {{Type: "Warning", Reason: "BackOff", Message: "LOCAL object failure", Count: 3}}}}
			issues := buildIssues(root, &gitopstree.ResourceTree{RemoteDestination: true}, "argocd", resolver)
			for _, issue := range issues {
				if issue.Remediation != nil || issue.Reason == "PossibleCause" {
					t.Fatalf("remote comparison used local evidence: %+v", issues)
				}
			}
			if failed && len(issues) == 0 {
				t.Fatal("lost the recorded operation failure")
			}
		})
	}
}

func TestDegradedRollupQualifiesIncompleteTree(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "app", "namespace": "team"}}}
	for _, partial := range []bool{false, true} {
		tree := &gitopstree.ResourceTree{Summary: gitopstree.Summary{Degraded: 2}}
		if partial {
			tree.Warnings = []string{"Some generated resources could not be included; the resource tree is partial."}
		}
		issues := buildIssues(root, tree, "fluxcd", nil)
		want := "2 managed resources are degraded"
		if partial {
			want += " among the resources shown"
		}
		if len(issues) != 1 || issues[0].Message != want {
			t.Fatalf("partial=%t issues=%+v", partial, issues)
		}
	}
}

// missingNamespaceApp builds a failed Argo Application whose operation failed
// because a namespace is missing, with the CreateNamespace sync option set or
// not and deploying to this cluster or a remote one.
func missingNamespaceApp(createNamespaceSet, remote bool) *unstructured.Unstructured {
	root := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":   "Failed",
			"message": `one or more objects failed to apply, reason: namespaces "observability" not found (retried 5 times).`,
		},
	})
	if createNamespaceSet {
		_ = unstructured.SetNestedStringSlice(root.Object, []string{"CreateNamespace=true"}, "spec", "syncPolicy", "syncOptions")
	}
	if remote {
		_ = unstructured.SetNestedField(root.Object, "https://remote.example.com", "spec", "destination", "server")
	}
	return root
}

func operationIssue(t *testing.T, issues []Issue) Issue {
	t.Helper()
	for _, iss := range issues {
		if iss.Scope == ScopeOperation {
			return iss
		}
	}
	t.Fatalf("no operation-scope issue in %+v", issues)
	return Issue{}
}

const addOptionAdvice = "add the CreateNamespace=true sync option"
const optionInSyncOptionsAdvice = "CreateNamespace=true in the Application's syncOptions"

// TestBuildIssuesCreateNamespaceAlreadySet pins the operation-failed branch:
// when the Application already sets CreateNamespace=true, Radar must not
// re-suggest it, in either the local Cause or the remote Action.
func TestBuildIssuesCreateNamespaceAlreadySet(t *testing.T) {
	t.Run("unset local keeps the add-the-option advice (regression guard)", func(t *testing.T) {
		got := operationIssue(t, buildIssues(missingNamespaceApp(false, false), nil, "argocd", nil))
		if !strings.Contains(got.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("unset Cause should still advise enabling the option: %q", got.Cause)
		}
		if got.Remediation == nil || got.Remediation.Kind != RemediationCreateNamespace {
			t.Errorf("unset local should keep the one-click remediation, got %+v", got.Remediation)
		}
	})

	t.Run("set local drops the suggestion but keeps the one-click fix", func(t *testing.T) {
		got := operationIssue(t, buildIssues(missingNamespaceApp(true, false), nil, "argocd", nil))
		if strings.Contains(got.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("set Cause must not re-suggest the option: %q", got.Cause)
		}
		if !strings.Contains(got.Cause, "already sets CreateNamespace=true") {
			t.Errorf("set Cause should say the option is already set: %q", got.Cause)
		}
		if got.Remediation == nil || got.Remediation.Kind != RemediationCreateNamespace {
			t.Errorf("set local should keep the one-click remediation, got %+v", got.Remediation)
		}
	})

	t.Run("set remote drops the suggestion and strips the local fix", func(t *testing.T) {
		got := operationIssue(t, buildIssues(missingNamespaceApp(true, true), nil, "argocd", nil))
		if strings.Contains(got.Action, addOptionAdvice) {
			t.Errorf("set remote Action must not re-suggest the option: %q", got.Action)
		}
		if !strings.Contains(got.Action, "already sets CreateNamespace=true") {
			t.Errorf("set remote Action should say the option is already set: %q", got.Action)
		}
		if got.Remediation != nil {
			t.Errorf("remote remediation should be stripped, got %+v", got.Remediation)
		}
	})

	t.Run("unset remote keeps the add-the-option action", func(t *testing.T) {
		got := operationIssue(t, buildIssues(missingNamespaceApp(false, true), nil, "argocd", nil))
		if !strings.Contains(got.Action, addOptionAdvice) {
			t.Errorf("unset remote Action should offer the option: %q", got.Action)
		}
	})

	// A pruning hazard clears the one-click fix; that must hold even when
	// CreateNamespace=true is set, so a retrying sync can't prune everything.
	t.Run("sync hazard still wins over the one-click fix", func(t *testing.T) {
		root := missingNamespaceApp(true, false)
		_ = unstructured.SetNestedField(root.Object, "OutOfSync", "status", "sync", "status")
		_ = unstructured.SetNestedSlice(root.Object, []any{
			map[string]any{"kind": "ConfigMap", "name": "a", "requiresPruning": true},
		}, "status", "resources")
		got := operationIssue(t, buildIssues(root, nil, "argocd", nil))
		if got.Hazard == "" {
			t.Fatalf("expected a sync hazard to be set, got %+v", got)
		}
		if got.Remediation != nil {
			t.Errorf("hazard should keep the one-click fix cleared, got %+v", got.Remediation)
		}
	})
}

// TestArgoApplicationConditionsCreateNamespaceAlreadySet pins the SyncError
// condition branch (the third call site).
func TestArgoApplicationConditionsCreateNamespaceAlreadySet(t *testing.T) {
	appWithSyncError := func(createNamespaceSet, remote bool) *unstructured.Unstructured {
		root := argoApp(map[string]any{
			"conditions": []any{
				map[string]any{"type": "SyncError", "message": `namespaces "observability" not found`},
			},
		})
		if createNamespaceSet {
			_ = unstructured.SetNestedStringSlice(root.Object, []string{"CreateNamespace=true"}, "spec", "syncPolicy", "syncOptions")
		}
		if remote {
			_ = unstructured.SetNestedField(root.Object, "https://remote.example.com", "spec", "destination", "server")
		}
		return root
	}
	syncErrorIssue := func(t *testing.T, issues []Issue) Issue {
		t.Helper()
		for _, iss := range issues {
			if iss.Reason == "SyncError" {
				return iss
			}
		}
		t.Fatalf("no SyncError issue in %+v", issues)
		return Issue{}
	}

	t.Run("set local drops the suggestion, keeps the fix", func(t *testing.T) {
		got := syncErrorIssue(t, argoApplicationConditions(appWithSyncError(true, false), ""))
		if strings.Contains(got.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("set Cause must not re-suggest the option: %q", got.Cause)
		}
		if got.Remediation == nil || got.Remediation.Kind != RemediationCreateNamespace {
			t.Errorf("set local should keep the one-click remediation, got %+v", got.Remediation)
		}
	})

	t.Run("set remote drops the suggestion and the fix", func(t *testing.T) {
		got := syncErrorIssue(t, argoApplicationConditions(appWithSyncError(true, true), ""))
		if strings.Contains(got.Action, addOptionAdvice) {
			t.Errorf("set remote Action must not re-suggest the option: %q", got.Action)
		}
		if !strings.Contains(got.Action, "already sets CreateNamespace=true") {
			t.Errorf("set remote Action should give real guidance that the option is set, not empty: %q", got.Action)
		}
		if strings.Contains(got.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("set remote Cause must not re-suggest the option: %q", got.Cause)
		}
		if got.Remediation != nil {
			t.Errorf("remote remediation should be stripped, got %+v", got.Remediation)
		}
	})

	t.Run("unset local keeps the suggestion (regression guard)", func(t *testing.T) {
		got := syncErrorIssue(t, argoApplicationConditions(appWithSyncError(false, false), ""))
		if !strings.Contains(got.Cause, optionInSyncOptionsAdvice) {
			t.Errorf("unset Cause should still advise enabling the option: %q", got.Cause)
		}
	})

	t.Run("unset remote keeps the add-the-option action", func(t *testing.T) {
		got := syncErrorIssue(t, argoApplicationConditions(appWithSyncError(false, true), ""))
		if !strings.Contains(got.Action, addOptionAdvice) {
			t.Errorf("unset remote Action should offer the option: %q", got.Action)
		}
	})
}

// Ready moves on every reconcile, so a healthy Kustomization that deployed weeks
// ago must not read as deployed just now.
func TestKustomizationHistoryDatesARevisionByItsFirstReconcile(t *testing.T) {
	root := fluxKustomization(map[string]any{
		"lastAppliedRevision": "main@sha1:bbb",
		"conditions": []any{map[string]any{
			"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded",
			"message": "Applied revision: main@sha1:bbb", "lastTransitionTime": "2026-11-07T00:52:54Z",
		}},
		"history": []any{
			map[string]any{"digest": "sha256:b", "firstReconciled": "2026-11-07T00:32:53Z", "lastReconciled": "2026-11-07T00:52:54Z", "lastReconciledStatus": "ReconciliationSucceeded", "metadata": map[string]any{"revision": "main@sha1:bbb"}},
			map[string]any{"digest": "sha256:a", "firstReconciled": "2026-11-01T10:00:00Z", "lastReconciled": "2026-11-07T00:30:00Z", "lastReconciledStatus": "ReconciliationSucceeded", "metadata": map[string]any{"revision": "main@sha1:aaa"}},
		},
	})

	got := BuildHistory(root)
	if len(got) != 2 {
		t.Fatalf("history = %+v, want one item per revision", got)
	}
	if got[0].Revision != "main@sha1:bbb" || got[0].DeployedAt != "2026-11-07T00:32:53Z" || got[0].Phase != "Succeeded" {
		t.Fatalf("newest item = %+v", got[0])
	}
	if got[1].Revision != "main@sha1:aaa" || got[1].DeployedAt != "2026-11-01T10:00:00Z" {
		t.Fatalf("older item = %+v", got[1])
	}
}

func TestKustomizationHistoryKeepsAFailedReconcile(t *testing.T) {
	root := fluxKustomization(map[string]any{
		"lastAppliedRevision": "main@sha1:aaa",
		"conditions": []any{map[string]any{
			"type": "Ready", "status": "False", "reason": "BuildFailed",
			"message": "kustomization path not found", "lastTransitionTime": "2026-11-07T01:00:00Z",
		}},
		"history": []any{
			map[string]any{"digest": "sha256:a", "firstReconciled": "2026-11-01T10:00:00Z", "lastReconciledStatus": "ReconciliationSucceeded", "metadata": map[string]any{"revision": "main@sha1:aaa"}},
		},
	})

	got := BuildHistory(root)
	if len(got) != 2 || got[0].Phase != "Failed" || got[0].DeployedAt != "2026-11-07T01:00:00Z" {
		t.Fatalf("history = %+v, want the failure first", got)
	}
}

func TestKustomizationWithoutHistoryFallsBackToConditions(t *testing.T) {
	root := fluxKustomization(map[string]any{
		"lastAppliedRevision": "main@sha1:aaa",
		"conditions": []any{map[string]any{
			"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded",
			"message": "Applied revision: main@sha1:aaa", "lastTransitionTime": "2026-11-07T00:52:54Z",
		}},
	})

	got := BuildHistory(root)
	if len(got) != 1 || got[0].DeployedAt != "2026-11-07T00:52:54Z" {
		t.Fatalf("history = %+v", got)
	}
}

func TestFluxHelmReleaseHistoryDistinguishesSnapshotsFromConditions(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"status": map[string]any{
			"lastAttemptedRevision": "2.1",
			"history":               []any{map[string]any{"version": int64(14), "chartVersion": "2.1", "status": "failed", "lastDeployed": "2026-11-22T12:00:00Z"}},
			"conditions":            []any{map[string]any{"type": "Stalled", "status": "True", "reason": "UpgradeFailed", "lastTransitionTime": "2026-11-22T12:01:00Z"}},
		},
	}}
	got := BuildHistory(root)
	if len(got) != 2 || !got[0].Condition || got[1].Condition || got[1].Revision != "14" || got[1].Phase != "failed" || got[1].Source != "2.1" {
		t.Fatalf("unexpected records: %+v", got)
	}
}

func TestBuildHistoryArgoCompareOnlyAdjacentSyncsFromSameSource(t *testing.T) {
	entry := func(id int64, repo, path string) map[string]any {
		return map[string]any{"id": id, "revision": fmt.Sprintf("%040x", id), "source": map[string]any{"repoURL": repo, "path": path}}
	}
	multi := entry(6, "repo", "prod")
	multi["sources"] = []any{map[string]any{"repoURL": "other"}}
	root := argoApp(map[string]any{"history": []any{
		entry(2, "repo", "prod"), entry(1, "repo", "prod"), entry(4, "repo", "prod"),
		entry(5, "other", "prod"), multi, entry(7, "repo", "prod"), entry(8, "repo", "stage"),
	}})
	root.Object["spec"].(map[string]any)["source"] = map[string]any{"repoURL": "repo", "path": "prod"}
	items := BuildHistory(root)
	for _, item := range items {
		if item.ID == "6" {
			if item.Git != nil {
				t.Fatal("unexpected single-source comparison for multi-source sync")
			}
			continue
		}
		want, wantID := "", ""
		if item.ID == "2" {
			want, wantID = fmt.Sprintf("%040x", 1), "2"
		}
		if item.Git == nil || item.Git.PreviousRevision != want || item.Git.HistoryID != wantID {
			t.Errorf("sync %s git = %+v, want previous %q and history ID %q", item.ID, item.Git, want, wantID)
		}
		wantRenderable := item.ID == "1" || item.ID == "2" || item.ID == "4" || item.ID == "7"
		if item.Git.Renderable != wantRenderable {
			t.Errorf("sync %s renderable = %v, want %v", item.ID, item.Git.Renderable, wantRenderable)
		}
	}
}

type fakeAppProjectResolver struct {
	fakeResolver
	projects       map[string]*unstructured.Unstructured
	globalProjects map[string]string
	globalKnown    *bool
	stuckLoops     map[string]bool
	outOfSyncSince map[string]time.Time
}

func (f *fakeAppProjectResolver) GetAppProject(namespace, name string) *unstructured.Unstructured {
	return f.projects[namespace+"/"+name]
}

func (f *fakeAppProjectResolver) GetArgoGlobalProjects(controllerNamespace string) (string, bool) {
	if f.globalKnown != nil && !*f.globalKnown {
		return "", false
	}
	return f.globalProjects[controllerNamespace], true
}

func (f *fakeAppProjectResolver) ArgoDriftState(uid string) (time.Time, bool) {
	return f.outOfSyncSince[uid], f.stuckLoops[uid]
}

func TestBuildProactiveArgoSyncWindowIssues(t *testing.T) {
	now := time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC)
	mkApp := func(syncStatus, opPhase string, autoSync bool) *unstructured.Unstructured {
		spec := map[string]any{
			"project":     "prod",
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
		}
		if autoSync {
			spec["syncPolicy"] = map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}}
		}
		status := map[string]any{
			"controllerNamespace": "argocd",
			"sync":                map[string]any{"status": syncStatus},
		}
		if opPhase != "" {
			status["operationState"] = map[string]any{"phase": opPhase}
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "billing"},
			"spec":       spec,
			"status":     status,
		}}
	}
	mkProj := func(manualSync bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{map[string]any{
				"kind": "deny", "schedule": "0 9 * * 1-5", "duration": "8h",
				"applications": []any{"billing"}, "manualSync": manualSync,
				"description": "Business hours freeze",
			}}},
		}}
	}

	t.Run("full deny on OutOfSync app emits warning with radar source and Summary.SyncWindow", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if got.Summary.SyncWindow == nil || !got.Summary.SyncWindow.AutoBlocked || !got.Summary.SyncWindow.ManualBlocked || got.Summary.SyncWindow.NextChange != "2026-06-01T17:00:00Z" {
			t.Fatalf("unexpected Summary.SyncWindow: %+v", got.Summary.SyncWindow)
		}
		if len(got.Issues) != 1 || got.Issues[0].Reason != ReasonSyncWindowBlocked || got.Issues[0].Severity != SeverityWarning || got.Issues[0].Source != "radar" {
			t.Fatalf("unexpected issues: %+v", got.Issues)
		}
		if !strings.Contains(got.Issues[0].Message, "17:00 UTC") || !strings.Contains(got.Issues[0].Cause, "Business hours freeze") {
			t.Fatalf("unexpected issue text: %+v", got.Issues[0])
		}
	})

	t.Run("full deny on healthy Synced app populates Summary.SyncWindow without Issues-band banner", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(mkApp("Synced", "", true), nil, r, now)
		if got.Summary.SyncWindow == nil || !got.Summary.SyncWindow.AutoBlocked || !got.Summary.SyncWindow.ManualBlocked {
			t.Fatalf("expected active Summary.SyncWindow for calm header chip, got %+v", got.Summary.SyncWindow)
		}
		if len(got.Issues) != 0 {
			t.Fatalf("healthy Synced app in normal deny window should not emit Issues-band banner, got %+v", got.Issues)
		}
	})

	t.Run("malformed matching AppProject syncWindow emits warning even on Synced app", func(t *testing.T) {
		badProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{map[string]any{
				"kind": "deny", "schedule": "not a cron", "duration": "8h",
				"applications": []any{"billing"},
			}}},
		}}
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": badProj}}
		got := buildAt(mkApp("Synced", "", true), nil, r, now)
		if len(got.Issues) != 1 || got.Issues[0].Reason != ReasonSyncWindowBlocked || got.Issues[0].Severity != SeverityWarning || !strings.Contains(got.Issues[0].Message, "invalid matching sync window") {
			t.Fatalf("expected warning SyncWindowBlocked for malformed project window, got %+v", got.Issues)
		}
	})

	t.Run("reactive automated waiting operation uses NextAutoOpen and controller source", func(t *testing.T) {
		overlapProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"billing"}, "manualSync": true},
			}},
		}}
		app := mkApp("OutOfSync", "Running", true)
		_ = unstructured.SetNestedMap(app.Object, map[string]any{
			"phase":   "Running",
			"message": "Operation blocked by sync window",
			"operation": map[string]any{
				"initiatedBy": map[string]any{"automated": true},
			},
		}, "status", "operationState")
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": overlapProj}}
		got := buildAt(app, nil, r, now)
		var found *Issue
		for i := range got.Issues {
			if got.Issues[i].Reason == ReasonSyncWindowBlocked {
				found = &got.Issues[i]
			}
		}
		if found == nil || found.Source != "controller" {
			t.Fatalf("expected reactive controller SyncWindowBlocked issue, got %+v", got.Issues)
		}
		// Manual opens at 12:00 UTC, but auto-sync doesn't open until 17:00 UTC.
		if !strings.Contains(found.Cause, "17:00 UTC") {
			t.Fatalf("automated reactive wait should cite NextAutoOpen (17:00 UTC), not manual-only 12:00 UTC: %+v", found)
		}
	})

	t.Run("post-apply drift suppressed by sync window preserves drift fact in Cause", func(t *testing.T) {
		src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
		app := mkApp("OutOfSync", "", true)
		_ = unstructured.SetNestedMap(app.Object, src, "spec", "source")
		_ = unstructured.SetNestedMap(app.Object, map[string]any{"status": "OutOfSync", "revision": "rev-1", "comparedTo": map[string]any{"source": src}}, "status", "sync")
		_ = unstructured.SetNestedMap(app.Object, map[string]any{
			"phase":      "Succeeded",
			"syncResult": map[string]any{"revision": "rev-1", "source": src},
		}, "status", "operationState")
		_ = unstructured.SetNestedField(app.Object, now.Add(-2*time.Minute).Format(time.RFC3339), "status", "reconciledAt")
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(app, nil, r, now)
		if len(got.Issues) != 1 || got.Issues[0].Reason != ReasonSyncWindowBlocked {
			t.Fatalf("expected only SyncWindowBlocked (suppressing StuckDriftLoop), got %+v", got.Issues)
		}
		if !strings.Contains(got.Issues[0].Cause, "Live state differs from the last successful apply") {
			t.Fatalf("expected post-apply drift context preserved in Cause, got %q", got.Issues[0].Cause)
		}

		// When the host already confirmed StuckDriftLoop before the freeze, preserve
		// both the critical StuckDriftLoop and the SyncWindowBlocked warning.
		app.SetUID("uid-confirmed")
		rConfirmed := &fakeAppProjectResolver{
			projects:   map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)},
			stuckLoops: map[string]bool{"uid-confirmed": true},
		}
		gotConfirmed := buildAt(app, nil, rConfirmed, now)
		var sawStuck, sawWin bool
		for _, iss := range gotConfirmed.Issues {
			if iss.Reason == "StuckDriftLoop" && iss.Severity == SeverityCritical {
				sawStuck = true
			}
			if iss.Reason == ReasonSyncWindowBlocked {
				sawWin = true
			}
		}
		if !sawStuck || !sawWin {
			t.Fatalf("confirmed StuckDriftLoop must stay visible alongside SyncWindowBlocked, got %+v", gotConfirmed.Issues)
		}

		// Even without stuckLoopConfirmed=true, if continuous OutOfSync started
		// before the 09:00 UTC freeze (e.g. 08:30 UTC), the detail page uses the
		// same historical schedule check as cluster Issues to preserve StuckDriftLoop.
		app.SetUID("uid-pre-freeze")
		rPreFreeze := &fakeAppProjectResolver{
			projects:       map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)},
			outOfSyncSince: map[string]time.Time{"uid-pre-freeze": time.Date(2026, 6, 1, 8, 30, 0, 0, time.UTC)},
		}
		gotPreFreeze := buildAt(app, nil, rPreFreeze, now)
		sawStuck, sawWin = false, false
		for _, iss := range gotPreFreeze.Issues {
			if iss.Reason == "StuckDriftLoop" && iss.Severity == SeverityCritical {
				sawStuck = true
			}
			if iss.Reason == ReasonSyncWindowBlocked {
				sawWin = true
			}
		}
		if !sawStuck || !sawWin {
			t.Fatalf("pre-freeze StuckDriftLoop (outOfSyncSince=08:30 before 09:00 freeze) must stay visible on detail page, got %+v", gotPreFreeze.Issues)
		}
	})

	t.Run("failed operation during full deny emits proactive SyncWindowBlocked alongside failure", func(t *testing.T) {
		app := mkApp("OutOfSync", "Failed", true)
		_ = unstructured.SetNestedField(app.Object, "one or more objects failed to apply", "status", "operationState", "message")
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(app, nil, r, now)
		found := false
		for _, iss := range got.Issues {
			if iss.Reason == ReasonSyncWindowBlocked && iss.Source == "radar" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected proactive SyncWindowBlocked alongside failed operation, got %+v", got.Issues)
		}
	})

	t.Run("manualSync=true deny on manual app emits nothing (window has no effect)", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(true)}}
		got := buildAt(mkApp("OutOfSync", "", false), nil, r, now)
		for _, iss := range got.Issues {
			if iss.Reason == ReasonSyncWindowBlocked {
				t.Fatalf("unexpected SyncWindowBlocked on manual app when manualSync=true: %+v", iss)
			}
		}
	})

	t.Run("manualSync=true deny on auto-sync app explains auto-sync blocked, manual allowed", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(true)}}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if len(got.Issues) != 1 || got.Issues[0].Reason != ReasonSyncWindowBlocked || !strings.Contains(got.Issues[0].Message, "manual sync is allowed") {
			t.Fatalf("unexpected issues: %+v", got.Issues)
		}
	})

	t.Run("suppressed while non-blocked Running operation is in flight (syncOverrun/manual override)", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(mkApp("OutOfSync", "Running", true), nil, r, now)
		for _, iss := range got.Issues {
			if iss.Reason == ReasonSyncWindowBlocked {
				t.Fatalf("must not contradict an in-flight Running operation: %+v", iss)
			}
		}
	})

	t.Run("outside deny window populates NextChange for allowed-to-blocked transition without issue", func(t *testing.T) {
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		before := time.Date(2026, 6, 1, 8, 30, 0, 0, time.UTC)
		got := buildAt(mkApp("Synced", "", true), nil, r, before)
		if got.Summary.SyncWindow == nil || got.Summary.SyncWindow.AutoBlocked || got.Summary.SyncWindow.NextChange != "2026-06-01T09:00:00Z" {
			t.Fatalf("expected NextChange for upcoming deny start: %+v", got.Summary.SyncWindow)
		}
		if len(got.Issues) != 0 {
			t.Fatalf("expected no issues outside window, got %+v", got.Issues)
		}
	})

	t.Run("missing controllerNamespace does not guess AppProject in app namespace", func(t *testing.T) {
		app := mkApp("OutOfSync", "", true)
		unstructured.RemoveNestedField(app.Object, "status", "controllerNamespace")
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}
		got := buildAt(app, nil, r, now)
		if got.Summary.SyncWindow != nil {
			t.Fatalf("expected nil SyncWindow when controllerNamespace missing: %+v", got.Summary.SyncWindow)
		}
		for _, iss := range got.Issues {
			if iss.Reason == ReasonSyncWindowBlocked {
				t.Fatalf("must not emit SyncWindowBlocked without controllerNamespace: %+v", iss)
			}
		}
	})

	t.Run("syncHazard overrides manual-sync advice and preserves SelfHealDisabled", func(t *testing.T) {
		app := mkApp("OutOfSync", "", true)
		_ = unstructured.SetNestedMap(app.Object, map[string]any{"prune": true, "selfHeal": false}, "spec", "syncPolicy", "automated")
		_ = unstructured.SetNestedSlice(app.Object, []any{
			map[string]any{"type": "SharedResourceWarning", "message": "ConfigMap/shared is part of applications argocd/billing and argocd/other"},
		}, "status", "conditions")
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(true)}}
		got := buildAt(app, nil, r, now)
		var winIssue, selfHealIssue *Issue
		for i := range got.Issues {
			switch got.Issues[i].Reason {
			case ReasonSyncWindowBlocked:
				winIssue = &got.Issues[i]
			case "SelfHealDisabled":
				selfHealIssue = &got.Issues[i]
			}
		}
		if winIssue == nil || winIssue.Hazard == "" || strings.Contains(winIssue.Action, "trigger a manual sync") {
			t.Fatalf("proactive window issue must carry hazard and not suggest manual sync: %+v", winIssue)
		}
		if selfHealIssue == nil || selfHealIssue.Hazard == "" {
			t.Fatalf("SelfHealDisabled must remain visible alongside sync window: %+v", got.Issues)
		}
	})

	t.Run("blocked new Git revision with selfHeal=false suppresses SelfHealDisabled while live drift keeps it", func(t *testing.T) {
		src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
		mkSelfHealApp := func(appliedRev string) *unstructured.Unstructured {
			app := mkApp("OutOfSync", "", true)
			_ = unstructured.SetNestedMap(app.Object, src, "spec", "source")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{"prune": true, "selfHeal": false}, "spec", "syncPolicy", "automated")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{"status": "OutOfSync", "revision": "rev-new", "comparedTo": map[string]any{"source": src}}, "status", "sync")
			_ = unstructured.SetNestedMap(app.Object, map[string]any{
				"phase":      "Succeeded",
				"syncResult": map[string]any{"revision": appliedRev, "source": src},
			}, "status", "operationState")
			return app
		}
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}

		// New Git revision (rev-old applied, rev-new desired) blocked by deny window:
		// Argo will deploy rev-new when the window opens, so do not emit SelfHealDisabled.
		pendingRollout := buildAt(mkSelfHealApp("rev-old"), nil, r, now)
		for _, iss := range pendingRollout.Issues {
			if iss.Reason == "SelfHealDisabled" {
				t.Fatalf("pending new Git revision behind deny window must not emit SelfHealDisabled: %+v", pendingRollout.Issues)
			}
		}

		// Live drift (rev-new already applied, still OutOfSync with selfHeal=false):
		// drift will persist even after the window opens, so keep SelfHealDisabled.
		liveDrift := buildAt(mkSelfHealApp("rev-new"), nil, r, now)
		foundSelfHeal := false
		for _, iss := range liveDrift.Issues {
			if iss.Reason == "SelfHealDisabled" {
				foundSelfHeal = true
			}
		}
		if !foundSelfHeal {
			t.Fatalf("live drift with selfHeal=false should keep SelfHealDisabled alongside sync window: %+v", liveDrift.Issues)
		}
	})

	t.Run("manual-only unlock transition labels boundary accurately", func(t *testing.T) {
		overlapProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"billing"}, "manualSync": true},
			}},
		}}
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": overlapProj}}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if len(got.Issues) != 1 || !strings.Contains(got.Issues[0].Message, "manual sync opens at 12:00 UTC") {
			t.Fatalf("expected manual-only unlock wording, got %+v", got.Issues)
		}
	})

	t.Run("stricter window closing manual sync does not claim auto-sync resumes", func(t *testing.T) {
		stricterProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"billing"}, "manualSync": true},
				map[string]any{"kind": "deny", "schedule": "0 12 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
			}},
		}}
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": stricterProj}}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if len(got.Issues) != 1 || !strings.Contains(got.Issues[0].Message, "manual sync is allowed until 12:00 UTC") {
			t.Fatalf("expected stricter-at-noon wording without claiming auto-sync resumes, got %+v", got.Issues)
		}
	})

	t.Run("exhausted overlap populates Summary.SyncWindow.RecheckAt without unverified until time", func(t *testing.T) {
		busyProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 0 1 6 *", "duration": "24h", "applications": []any{"billing"}},
				map[string]any{"kind": "deny", "schedule": "* * * * *", "duration": "30s", "applications": []any{"billing"}},
			}},
		}}
		r := &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": busyProj}}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if got.Summary.SyncWindow == nil || got.Summary.SyncWindow.NextChange != "" || got.Summary.SyncWindow.RecheckAt == "" {
			t.Fatalf("expected empty NextChange and populated RecheckAt, got %+v", got.Summary.SyncWindow)
		}
		if len(got.Issues) != 1 || strings.Contains(got.Issues[0].Message, "until") {
			t.Fatalf("must not advertise an unverified reopening time: %+v", got.Issues)
		}
	})

	t.Run("inherits global project sync windows from argocd-cm and fails safe when global config is unknown", func(t *testing.T) {
		child := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod", "labels": map[string]any{"tier": "prod"}},
			"spec":       map[string]any{},
		}}
		globalProj := mkProj(false)
		globalProj.SetName("global-prod")
		r := &fakeAppProjectResolver{
			projects: map[string]*unstructured.Unstructured{
				"argocd/prod":        child,
				"argocd/global-prod": globalProj,
			},
			globalProjects: map[string]string{
				"argocd": "- projectName: global-prod\n  labelSelector:\n    matchLabels:\n      tier: prod\n",
			},
		}
		got := buildAt(mkApp("OutOfSync", "", true), nil, r, now)
		if got.Summary.SyncWindow == nil || !got.Summary.SyncWindow.AutoBlocked || !got.Summary.SyncWindow.ManualBlocked {
			t.Fatalf("expected inherited global deny window in Summary.SyncWindow, got %+v", got.Summary.SyncWindow)
		}
		if len(got.Summary.SyncWindow.BlockingProjects) != 1 || got.Summary.SyncWindow.BlockingProjects[0] != "global-prod" {
			t.Fatalf("expected Summary.SyncWindow.BlockingProjects=[global-prod], got %+v", got.Summary.SyncWindow)
		}
		if len(got.Issues) != 1 || got.Issues[0].Reason != ReasonSyncWindowBlocked {
			t.Fatalf("expected SyncWindowBlocked from inherited global project, got %+v", got.Issues)
		}
		if !strings.Contains(got.Issues[0].Message, `global AppProject "global-prod"`) {
			t.Fatalf("expected proactive issue headline to name owning global AppProject, got %q", got.Issues[0].Message)
		}
		if !strings.Contains(got.Issues[0].Action, "AppProject global-prod") {
			t.Fatalf("expected remediation action to name owning global AppProject global-prod, got %q", got.Issues[0].Action)
		}

		// Normal Terminating operation (without controller sync-window hold message)
		// must emit Terminating info issue and NOT fall through into proactive SyncWindowBlocked.
		termApp := mkApp("OutOfSync", "Terminating", true)
		_ = unstructured.SetNestedField(termApp.Object, "terminating operation", "status", "operationState", "message")
		gotTerm := buildAt(termApp, nil, r, now)
		if len(gotTerm.Issues) != 1 || gotTerm.Issues[0].Reason != "Terminating" || gotTerm.Issues[0].Severity != SeverityInfo {
			t.Fatalf("expected single info Terminating issue without proactive fallthrough, got %+v", gotTerm.Issues)
		}

		// Malformed window on an inherited global project must name the global
		// project in diagnosis and remediation, not the child AppProject.
		brokenGlobal := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "global-broken"},
			"spec": map[string]any{"syncWindows": []any{map[string]any{
				"kind": "deny", "schedule": "bad-cron", "duration": "2h", "applications": []any{"billing"},
			}}},
		}}
		rBrokenGlobal := &fakeAppProjectResolver{
			projects: map[string]*unstructured.Unstructured{
				"argocd/prod":          child,
				"argocd/global-broken": brokenGlobal,
			},
			globalProjects: map[string]string{
				"argocd": "- projectName: global-broken\n  labelSelector:\n    matchLabels:\n      tier: prod\n",
			},
		}
		gotBroken := buildAt(mkApp("Synced", "", true), nil, rBrokenGlobal, now)
		if len(gotBroken.Issues) != 1 || !strings.Contains(gotBroken.Issues[0].Message, `global AppProject "global-broken"`) || !strings.Contains(gotBroken.Issues[0].Action, "AppProject global-broken") {
			t.Fatalf("expected malformed inherited window to blame global-broken, got %+v", gotBroken.Issues)
		}
		if gotBroken.Summary.SyncWindow == nil || !gotBroken.Summary.SyncWindow.InvalidWindow || len(gotBroken.Summary.SyncWindow.BlockingProjects) != 1 || gotBroken.Summary.SyncWindow.BlockingProjects[0] != "global-broken" {
			t.Fatalf("expected Summary.SyncWindow.InvalidWindow=true and BlockingProjects=[global-broken], got %+v", gotBroken.Summary.SyncWindow)
		}

		// When argocd-cm cannot be read (known=false), a non-full-deny project
		// fails safely to indeterminate (no SyncWindow / no false manual-allowed advice).
		denied := false
		rDenied := &fakeAppProjectResolver{
			projects:    map[string]*unstructured.Unstructured{"argocd/prod": mkProj(true)},
			globalKnown: &denied,
		}
		gotDenied := buildAt(mkApp("OutOfSync", "", true), nil, rDenied, now)
		if gotDenied.Summary.SyncWindow != nil {
			t.Fatalf("expected nil Summary.SyncWindow when global config is unknown on manual-allowed deny, got %+v", gotDenied.Summary.SyncWindow)
		}

		// When global config is unknown and a local full deny starts later (17:00),
		// Summary.SyncWindow stays nil while SyncWindowRecheckAt schedules a wake-up.
		futureLocalFullDeny := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{map[string]any{
				"kind": "deny", "schedule": "0 17 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false,
			}}},
		}}
		rDeniedFuture := &fakeAppProjectResolver{
			projects:    map[string]*unstructured.Unstructured{"argocd/prod": futureLocalFullDeny},
			globalKnown: &denied,
		}
		gotDeniedFuture := buildAt(mkApp("OutOfSync", "", true), nil, rDeniedFuture, now)
		if gotDeniedFuture.Summary.SyncWindow != nil || gotDeniedFuture.Summary.SyncWindowRecheckAt != "2026-06-01T17:00:00Z" {
			t.Fatalf("expected nil Summary.SyncWindow with SyncWindowRecheckAt=17:00Z, got %+v", gotDeniedFuture.Summary)
		}

		// Local active full deny with globalKnown=false (e.g. caller denied
		// configmaps RBAC) + confirmed=true from insightsResolver preserves
		// StuckDriftLoop alongside SyncWindowBlocked (matching Cluster Issues).
		src := map[string]any{"repoURL": "https://example.test/repo", "path": "app", "targetRevision": "main"}
		driftedApp := mkApp("OutOfSync", "", true)
		driftedApp.SetUID("billing-uid")
		_ = unstructured.SetNestedMap(driftedApp.Object, src, "spec", "source")
		_ = unstructured.SetNestedMap(driftedApp.Object, map[string]any{"status": "OutOfSync", "revision": "abc123", "comparedTo": map[string]any{"source": src}}, "status", "sync")
		_ = unstructured.SetNestedMap(driftedApp.Object, map[string]any{
			"phase":      "Succeeded",
			"finishedAt": now.Add(-10 * time.Minute).Format(time.RFC3339),
			"syncResult": map[string]any{"revision": "abc123", "source": src},
		}, "status", "operationState")
		_ = unstructured.SetNestedField(driftedApp.Object, now.Add(-1*time.Minute).Format(time.RFC3339), "status", "reconciledAt")
		rDeniedLocalFull := &fakeAppProjectResolver{
			projects:    map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)},
			globalKnown: &denied,
			stuckLoops:  map[string]bool{"billing-uid": true},
		}
		gotLocalConfirmed := buildAt(driftedApp, nil, rDeniedLocalFull, now)
		var hasStuck, hasWin bool
		for _, iss := range gotLocalConfirmed.Issues {
			if iss.Reason == "StuckDriftLoop" {
				hasStuck = true
			}
			if iss.Reason == ReasonSyncWindowBlocked {
				hasWin = true
			}
		}
		if !hasStuck || !hasWin {
			t.Fatalf("local full deny with globalKnown=false and confirmed drift must keep StuckDriftLoop + SyncWindowBlocked, got %+v", gotLocalConfirmed.Issues)
		}

		// Full access with a previously confirmed StuckDriftLoop + active local
		// full deny + missing global project (indeterminate sibling) must still
		// preserve the critical StuckDriftLoop alongside SyncWindowBlocked.
		rMissingGlobal := &fakeAppProjectResolver{
			projects: map[string]*unstructured.Unstructured{
				"argocd/prod": func() *unstructured.Unstructured {
					p := mkProj(false)
					p.SetLabels(map[string]string{"tier": "prod"})
					return p
				}(),
			},
			globalProjects: map[string]string{
				"argocd": "- projectName: missing-global\n  labelSelector:\n    matchLabels:\n      tier: prod\n",
			},
			stuckLoops: map[string]bool{"billing-uid": true},
		}
		gotMissingConfirmed := buildAt(driftedApp, nil, rMissingGlobal, now)
		hasStuck, hasWin = false, false
		for _, iss := range gotMissingConfirmed.Issues {
			if iss.Reason == "StuckDriftLoop" {
				hasStuck = true
			}
			if iss.Reason == ReasonSyncWindowBlocked {
				hasWin = true
			}
		}
		if !hasStuck || !hasWin {
			t.Fatalf("confirmed StuckDriftLoop with active full deny + missing global project must keep StuckDriftLoop + SyncWindowBlocked, got %+v", gotMissingConfirmed.Issues)
		}
	})

	t.Run("populates SyncWindowStatus evaluated vs unknown and sets NextState accurately", func(t *testing.T) {
		// Evaluated project with zero syncWindows → SyncWindowStatus="evaluated".
		emptyProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec":       map[string]any{},
		}}
		gotEmpty := buildAt(mkApp("Synced", "", true), nil, &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": emptyProj}}, now)
		if gotEmpty.Summary.SyncWindow != nil || gotEmpty.Summary.SyncWindowStatus != "evaluated" {
			t.Fatalf("evaluated project with no windows must leave SyncWindow=nil and SyncWindowStatus=evaluated, got %+v", gotEmpty.Summary)
		}

		// Indeterminate policy (missing AppProject / global config denied) → SyncWindowStatus="unknown".
		gotMissingProj := buildAt(mkApp("Synced", "", true), nil, &fakeAppProjectResolver{}, now)
		if gotMissingProj.Summary.SyncWindow != nil || gotMissingProj.Summary.SyncWindowStatus != "unknown" {
			t.Fatalf("indeterminate policy must set SyncWindowStatus=unknown, got %+v", gotMissingProj.Summary)
		}

		// Active full deny ending in allow → NextState="allow" and SyncWindowStatus="evaluated".
		gotAllow := buildAt(mkApp("OutOfSync", "", true), nil, &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": mkProj(false)}}, now)
		if gotAllow.Summary.SyncWindow == nil || gotAllow.Summary.SyncWindow.NextState != "allow" || gotAllow.Summary.SyncWindowStatus != "evaluated" {
			t.Fatalf("expected NextState=allow and SyncWindowStatus=evaluated, got %+v", gotAllow.Summary)
		}

		// Active full deny transitioning to manual-only → NextState="manual_only".
		overlapProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"billing"}, "manualSync": true},
			}},
		}}
		gotManualOnly := buildAt(mkApp("OutOfSync", "", true), nil, &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": overlapProj}}, now)
		if gotManualOnly.Summary.SyncWindow == nil || gotManualOnly.Summary.SyncWindow.NextState != "manual_only" {
			t.Fatalf("expected NextState=manual_only, got %+v", gotManualOnly.Summary.SyncWindow)
		}

		// Active manual-only deny transitioning to stricter full deny → NextState="deny".
		stricterProj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "AppProject",
			"metadata":   map[string]any{"namespace": "argocd", "name": "prod"},
			"spec": map[string]any{"syncWindows": []any{
				map[string]any{"kind": "deny", "schedule": "0 10 * * *", "duration": "7h", "applications": []any{"billing"}, "manualSync": true},
				map[string]any{"kind": "deny", "schedule": "0 12 * * *", "duration": "2h", "applications": []any{"billing"}, "manualSync": false},
			}},
		}}
		gotDeny := buildAt(mkApp("OutOfSync", "", true), nil, &fakeAppProjectResolver{projects: map[string]*unstructured.Unstructured{"argocd/prod": stricterProj}}, now)
		if gotDeny.Summary.SyncWindow == nil || gotDeny.Summary.SyncWindow.NextState != "deny" {
			t.Fatalf("expected NextState=deny, got %+v", gotDeny.Summary.SyncWindow)
		}
	})
}
