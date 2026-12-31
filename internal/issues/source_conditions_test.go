package issues

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
)

func rolloutWithConditions(conds []map[string]any) *unstructured.Unstructured {
	raw := make([]any, len(conds))
	for i, c := range conds {
		raw[i] = c
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"conditions": raw},
	}}
}

func TestGenericConditionSelectionKeepsActionableFailures(t *testing.T) {
	failedAt := time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Second)
	creating := map[string]any{"type": "Ready", "status": "False", "reason": "Creating", "lastTransitionTime": failedAt.Add(-time.Minute).Format(time.RFC3339)}
	failure := map[string]any{"type": "Synced", "status": "False", "reason": "ReconcileError", "message": "credentials rejected", "lastTransitionTime": failedAt.Format(time.RFC3339)}
	readyFailure := map[string]any{"type": "Ready", "status": "False", "reason": "Unavailable", "lastTransitionTime": failedAt.Format(time.RFC3339)}
	for _, tc := range []struct {
		name        string
		legacy      []map[string]any
		current     []map[string]any
		suspended   bool
		lagging     bool
		wantReason  string
		wantMessage string
	}{
		{name: "expected first", legacy: []map[string]any{creating, failure}, wantReason: "Synced: ReconcileError", wantMessage: "credentials rejected"},
		{name: "failure first", legacy: []map[string]any{failure, creating}, wantReason: "Synced: ReconcileError", wantMessage: "credentials rejected"},
		{name: "only expected", legacy: []map[string]any{creating}},
		{name: "actionable order unchanged", legacy: []map[string]any{readyFailure, failure}, wantReason: "Ready: Unavailable"},
		{name: "current expected hides stale same type", current: []map[string]any{creating}, legacy: []map[string]any{readyFailure, failure}, wantReason: "Synced: ReconcileError", wantMessage: "credentials rejected"},
		{name: "current healthy hides stale same type", current: []map[string]any{{"type": "Ready", "status": "True"}}, legacy: []map[string]any{readyFailure}},
		{name: "current unknown hides stale same type", current: []map[string]any{{"type": "Ready", "status": "Unknown"}}, legacy: []map[string]any{readyFailure}},
		{name: "current healthy does not hide independent failure", current: []map[string]any{{"type": "Ready", "status": "True"}}, legacy: []map[string]any{readyFailure, failure}, wantReason: "Synced: ReconcileError", wantMessage: "credentials rejected"},
		{name: "current failing overrides older healthy", current: []map[string]any{readyFailure}, legacy: []map[string]any{{"type": "Ready", "status": "True"}}, wantReason: "Ready: Unavailable"},
		{name: "first duplicate healthy is authoritative", legacy: []map[string]any{{"type": "Ready", "status": "True"}, readyFailure}},
		{name: "first duplicate expected is authoritative", legacy: []map[string]any{creating, readyFailure}},
		{name: "suspend preserved", legacy: []map[string]any{creating, failure}, suspended: true},
		{name: "generation lag preserved", legacy: []map[string]any{creating, failure}, lagging: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := rolloutWithConditions(tc.legacy)
			u.SetName("example")
			u.SetNamespace("test")
			if tc.current != nil {
				u.Object["status"].(map[string]any)["v1beta2"] = rolloutWithConditions(tc.current).Object["status"]
			}
			if tc.suspended {
				u.Object["spec"] = map[string]any{"suspend": true}
			}
			if tc.lagging {
				u.SetGeneration(2)
				u.Object["status"].(map[string]any)["observedGeneration"] = int64(1)
			}
			gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
			p := &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
				kinds:      map[schema.GroupVersionResource]string{gvr: "Widget"},
				namespaced: map[schema.GroupVersionResource]bool{gvr: true},
			}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if tc.wantReason == "" {
					if len(got) != 0 {
						t.Fatalf("grouped=%v: expected no issue, got %+v", grouped, got)
					}
					continue
				}
				if len(got) != 1 || got[0].Reason != tc.wantReason || got[0].Severity != SeverityWarning {
					t.Fatalf("grouped=%v: got %+v, want one warning %q", grouped, got, tc.wantReason)
				}
				if got[0].Message != tc.wantMessage {
					t.Fatalf("message = %q, want %q", got[0].Message, tc.wantMessage)
				}
				if !got[0].FirstSeen.Equal(failedAt) {
					t.Fatalf("failure onset = %v, want %v", got[0].FirstSeen, failedAt)
				}
			}
		})
	}
}

func TestGenericConditionsRespectExplicitCrossplanePause(t *testing.T) {
	for _, tc := range []struct {
		name, annotation, condType, reason, want string
		failureFirst                             bool
		independentFailure                       bool
		current                                  []map[string]any
	}{
		{name: "intentional pause", annotation: "true", condType: "Synced", reason: "ReconcilePaused"},
		{name: "missing annotation", condType: "Synced", reason: "ReconcilePaused", want: "Synced: ReconcilePaused"},
		{name: "false annotation", annotation: "false", condType: "Synced", reason: "ReconcilePaused", want: "Synced: ReconcilePaused"},
		{name: "noncanonical annotation", annotation: "True", condType: "Synced", reason: "ReconcilePaused", want: "Synced: ReconcilePaused"},
		{name: "different condition", annotation: "true", condType: "Ready", reason: "ReconcilePaused", want: "Ready: ReconcilePaused"},
		{name: "error while paused", annotation: "true", condType: "Synced", reason: "ReconcileError", want: "Synced: ReconcileError"},
		{name: "independent error after pause", annotation: "true", condType: "Synced", reason: "ReconcilePaused", independentFailure: true, want: "Ready: Unavailable"},
		{name: "independent error before pause", annotation: "true", condType: "Synced", reason: "ReconcilePaused", independentFailure: true, failureFirst: true, want: "Ready: Unavailable"},
		{name: "current pause replaces older error", annotation: "true", condType: "Synced", reason: "ReconcileError", current: []map[string]any{{"type": "Synced", "status": "False", "reason": "ReconcilePaused"}}},
		{name: "current error replaces older pause", annotation: "true", condType: "Synced", reason: "ReconcilePaused", current: []map[string]any{{"type": "Synced", "status": "False", "reason": "ReconcileError"}}, want: "Synced: ReconcileError"},
		{name: "current unknown replaces older pause", condType: "Synced", reason: "ReconcilePaused", current: []map[string]any{{"type": "Synced", "status": "Unknown"}}},
		{name: "current true replaces older pause", condType: "Synced", reason: "ReconcilePaused", current: []map[string]any{{"type": "Synced", "status": "True"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conds := []map[string]any{{"type": tc.condType, "status": "False", "reason": tc.reason}}
			if tc.independentFailure {
				failure := map[string]any{"type": "Ready", "status": "False", "reason": "Unavailable"}
				if tc.failureFirst {
					conds = append([]map[string]any{failure}, conds...)
				} else {
					conds = append(conds, failure)
				}
			}
			u := rolloutWithConditions(conds)
			u.SetName("example")
			u.SetNamespace("test")
			if tc.annotation != "" {
				u.SetAnnotations(map[string]string{"crossplane.io/paused": tc.annotation})
			}
			if tc.current != nil {
				u.Object["status"].(map[string]any)["v1beta2"] = rolloutWithConditions(tc.current).Object["status"]
			}
			gvr := schema.GroupVersionResource{Group: "platform.example.com", Version: "v1", Resource: "databases"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Database"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if tc.want == "" {
					if len(got) != 0 {
						t.Fatalf("expected quiet pause, got %+v", got)
					}
					continue
				}
				if len(got) != 1 || got[0].Reason != tc.want || got[0].Severity != SeverityWarning {
					t.Fatalf("want warning %q, got %+v", tc.want, got)
				}
			}
		})
	}
}

func TestCrossplanePauseKeepsIndependentFailureObservation(t *testing.T) {
	failedAt := time.Now().Add(-8 * time.Minute).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name                        string
		stale, unknownTime, lagging bool
	}{
		{name: "known onset"},
		{name: "older generation", stale: true},
		{name: "unknown onset", unknownTime: true},
		{name: "existing object generation gate", stale: true, lagging: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := map[string]any{"type": "Ready", "status": "False", "reason": "Unavailable", "message": "last known availability failure"}
			if !tc.unknownTime {
				failure["lastTransitionTime"] = failedAt.Format(time.RFC3339)
			}
			if tc.stale {
				failure["observedGeneration"] = int64(1)
			}
			u := rolloutWithConditions([]map[string]any{{"type": "Synced", "status": "False", "reason": "ReconcilePaused", "lastTransitionTime": failedAt.Add(-time.Hour).Format(time.RFC3339)}, failure})
			u.SetName("example")
			u.SetNamespace("test")
			u.SetGeneration(2)
			u.SetAnnotations(map[string]string{"crossplane.io/paused": "true"})
			if tc.lagging {
				u.Object["status"].(map[string]any)["observedGeneration"] = int64(1)
			}
			gvr := schema.GroupVersionResource{Group: "platform.example.com", Version: "v1", Resource: "databases"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Database"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if tc.lagging {
					if len(got) != 0 {
						t.Fatalf("existing generation gate changed: %+v", got)
					}
					continue
				}
				message := "last known availability failure"
				if tc.stale {
					message = "Condition was last reported for generation 1; current resource generation is 2. " + message
				}
				if len(got) != 1 || got[0].Reason != "Ready: Unavailable" || got[0].Message != message || got[0].OnsetUnknown != tc.unknownTime {
					t.Fatalf("independent observation changed: %+v", got)
				}
				if !tc.unknownTime && !got[0].FirstSeen.Equal(failedAt) {
					t.Fatalf("failure inherited pause timestamp: %v, want %v", got[0].FirstSeen, failedAt)
				}
			}
		})
	}
}

func TestCuratedConditionsContinueAfterAnExpectedCondition(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	u := rolloutWithConditions([]map[string]any{
		{"type": "Established", "status": "False", "reason": "Creating"},
		{"type": "NamesAccepted", "status": "False", "reason": "NameConflict", "message": "name is already in use"},
	})
	u.SetName("widgets.example.com")
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "CustomResourceDefinition"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: false},
	}
	got := Compose(p, Filters{})
	if len(got) != 1 || got[0].Reason != "NamesAccepted: NameConflict" || got[0].Severity != SeverityCritical {
		t.Fatalf("expected critical name conflict, got %+v", got)
	}
	if !got[0].OnsetUnknown || !got[0].FirstSeen.IsZero() || got[0].IssueTiming != "" {
		t.Fatalf("missing transition time must remain unknown: %+v", got[0])
	}
}

// TestArgoRolloutFailure pins that the Rollout reader prefers the definitive
// root cause (InvalidSpec, then ProgressDeadlineExceeded) over the generic
// Healthy=False/RolloutHealthy that FindFalseCondition surfaces first.
func TestArgoRolloutFailure(t *testing.T) {
	// The real-cluster shape: Healthy=False appears first, but InvalidSpec=True
	// is the actionable cause and must win.
	ro := rolloutWithConditions([]map[string]any{
		{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
		{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "deadline"},
		{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec", "message": "bad stableService"},
	})
	if r, m, _, _, ok := argoRolloutFailure(ro); !ok || r != "InvalidSpec" || m != "bad stableService" {
		t.Errorf("InvalidSpec must win: got (%q,%q,%v)", r, m, ok)
	}

	// No InvalidSpec → fall to the progress-deadline stall.
	stalled := rolloutWithConditions([]map[string]any{
		{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
		{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "timed out"},
	})
	if r, _, _, _, ok := argoRolloutFailure(stalled); !ok || r != "Progressing: ProgressDeadlineExceeded" {
		t.Errorf("ProgressDeadlineExceeded fallback: got (%q,%v)", r, ok)
	}

	// A rollout that's merely mid-progress (no definitive failure) must NOT be
	// overridden — leave the generic reason/severity alone.
	progressing := rolloutWithConditions([]map[string]any{
		{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
		{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated"},
	})
	if _, _, _, _, ok := argoRolloutFailure(progressing); ok {
		t.Error("a mid-progress rollout must not be flagged as a definitive failure")
	}

	// The override condition's lastTransitionTime drives first_seen and issue_timing —
	// a valid LTT must round-trip into the returned since.
	withLTT := rolloutWithConditions([]map[string]any{
		{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
		{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec", "message": "bad", "lastTransitionTime": time.Now().Add(-5 * time.Minute).Format(time.RFC3339)},
	})
	if _, _, transitionAt, known, ok := argoRolloutFailure(withLTT); !ok || !known || time.Since(transitionAt) < 4*time.Minute || time.Since(transitionAt) > 6*time.Minute {
		t.Errorf("valid LTT must produce transition ≈ 5m ago, got (%v, %v, %v)", transitionAt, known, ok)
	}

	// Malformed or missing LTT means "omit issue_timing"
	// rather than falling back to a wrong timestamp.
	badLTT := rolloutWithConditions([]map[string]any{
		{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec", "lastTransitionTime": "not-a-timestamp"},
	})
	if _, _, transitionAt, known, ok := argoRolloutFailure(badLTT); !ok || known || !transitionAt.IsZero() {
		t.Errorf("malformed LTT must produce unknown transition, got (%v, %v, %v)", transitionAt, known, ok)
	}
}

func TestIsTransientCRDConditionArgoRolloutPause(t *testing.T) {
	paused := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"status": map[string]any{
			"phase": "Paused",
			"conditions": []any{
				map[string]any{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
			},
		},
	}}
	if !isTransientCRDCondition(paused, "RolloutHealthy") {
		t.Fatal("an intentional Argo Rollout pause must not become a stalled-rollout issue")
	}

	paused.Object["status"].(map[string]any)["phase"] = "Progressing"
	paused.Object["status"].(map[string]any)["pauseConditions"] = []any{
		map[string]any{"reason": "InconclusiveAnalysisRun"},
	}
	if !isTransientCRDCondition(paused, "RolloutHealthy") {
		t.Fatal("a Rollout paused mid-analysis must not become a stalled-rollout issue")
	}

	paused.Object["status"].(map[string]any)["conditions"] = []any{
		map[string]any{"type": "Healthy", "status": "False", "reason": "RolloutHealthy"},
		map[string]any{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec"},
	}
	if isTransientCRDCondition(paused, "RolloutHealthy") {
		t.Fatal("a paused Rollout with a definitive failure must remain an issue")
	}
}

func TestIsTransientCRDConditionPausedResourceSet(t *testing.T) {
	set := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSet", "metadata": map[string]any{"name": "tenants"},
	}}
	if isTransientCRDCondition(set, "BuildFailed") {
		t.Fatal("a running ResourceSet's failure must become an issue")
	}
	set.SetAnnotations(map[string]string{"fluxcd.controlplane.io/reconcile": "Disabled"})
	if !isTransientCRDCondition(set, "BuildFailed") {
		t.Fatal("a paused ResourceSet's stale Ready=False must not become an issue")
	}
}

func TestIsTransientCRDConditionPausedArtifactGenerator(t *testing.T) {
	gen := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.extensions.fluxcd.io/v1beta1",
		"kind":       "ArtifactGenerator",
		"metadata":   map[string]any{"annotations": map[string]any{"source.extensions.fluxcd.io/reconcile": "Disabled"}},
	}}
	if !isTransientCRDCondition(gen, "BuildFailed") {
		t.Fatal("a paused ArtifactGenerator's stale Ready=False must not become an issue")
	}
	gen.SetAnnotations(nil)
	if isTransientCRDCondition(gen, "BuildFailed") {
		t.Fatal("a failing ArtifactGenerator must remain an issue")
	}
	gen.SetAPIVersion("example.com/v1")
	gen.SetAnnotations(map[string]string{"source.extensions.fluxcd.io/reconcile": "disabled"})
	if isTransientCRDCondition(gen, "BuildFailed") {
		t.Fatal("a foreign ArtifactGenerator must not read source-watcher's annotation")
	}
}

// TestNewConditionIssue_IssueTimingSinceGuard pins the missing-timestamp guard: a condition
// with no lastTransitionTime must not produce an issue_timing. Without the guard,
// lastSeen=now makes failingFor≈0 and any old resource looks like it was
// "healthy for ages then broke" — a false runtime classification.
func TestNewConditionIssue_IssueTimingSinceGuard(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	createdAt := time.Now().Add(-2 * time.Hour)

	noLTT := newConditionIssue(gvr, "Widget", "ns", "w", SeverityWarning, "Ready: Bad", "msg", time.Time{}, false, "fp", createdAt)
	if noLTT.IssueTiming != "" || noLTT.IssueTimingBasis != "" {
		t.Errorf("missing transition must omit issue_timing, got (%q, %q)", noLTT.IssueTiming, noLTT.IssueTimingBasis)
	}
	if !noLTT.OnsetUnknown || !noLTT.FirstSeen.IsZero() || noLTT.LastSeen.IsZero() {
		t.Errorf("missing transition onset = unknown:%v first:%v last:%v, want unknown with observation time only", noLTT.OnsetUnknown, noLTT.FirstSeen, noLTT.LastSeen)
	}

	withLTT := newConditionIssue(gvr, "Widget", "ns", "w", SeverityWarning, "Ready: Bad", "msg", time.Now().Add(-30*time.Minute), true, "fp", createdAt)
	if withLTT.IssueTiming != "started_after_resource_was_healthy" || withLTT.IssueTimingBasis != "condition" {
		t.Errorf("90m healthy then failing 30m must be started_after_resource_was_healthy/condition, got (%q, %q)", withLTT.IssueTiming, withLTT.IssueTimingBasis)
	}
	if withLTT.OnsetUnknown || withLTT.FirstSeen.IsZero() {
		t.Errorf("timestamped condition onset = unknown:%v first:%v, want known", withLTT.OnsetUnknown, withLTT.FirstSeen)
	}

	future := newConditionIssue(gvr, "Widget", "ns", "w", SeverityWarning, "Ready: Bad", "msg", time.Now().Add(time.Hour), true, "fp", createdAt)
	if !future.OnsetUnknown || !future.FirstSeen.IsZero() || future.IssueTiming != "" {
		t.Errorf("future condition timestamp must be rejected as onset evidence: %+v", future)
	}
}

func TestDetectGenericCRDIssues_UnknownOnsetWithoutTransitionTime(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	knownLTT := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	widget := func(name string, lastTransitionTime string) *unstructured.Unstructured {
		condition := map[string]any{
			"type": "Ready", "status": "False", "reason": "Broken", "message": "controller failed",
		}
		if lastTransitionTime != "" {
			condition["lastTransitionTime"] = lastTransitionTime
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "prod"},
			"status":   map[string]any{"conditions": []any{condition}},
		}}
	}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			gvr: {widget("unknown", ""), widget("known", knownLTT)},
		},
		kinds:      map[schema.GroupVersionResource]string{gvr: "Widget"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}

	out := Compose(p, Filters{Limit: NoLimit})
	if len(out) != 2 {
		t.Fatalf("generic condition issues = %d, want 2: %+v", len(out), out)
	}
	byName := map[string]Issue{}
	for _, issue := range out {
		byName[issue.Name] = issue
	}
	unknown := byName["unknown"]
	if !unknown.OnsetUnknown || !unknown.FirstSeen.IsZero() || unknown.LastSeen.IsZero() {
		t.Errorf("timestamp-less generic condition = unknown:%v first:%v last:%v", unknown.OnsetUnknown, unknown.FirstSeen, unknown.LastSeen)
	}
	known := byName["known"]
	if known.OnsetUnknown || known.FirstSeen.IsZero() {
		t.Errorf("timestamped generic condition = unknown:%v first:%v", known.OnsetUnknown, known.FirstSeen)
	}
}

// A Rollout override (InvalidSpec) without a parseable LTT must omit
// issue_timing but KEEP the generic Healthy condition's age anchor for
// FirstSeen — resetting it to compose-time would make a long-broken rollout
// look newly broken and jump the queue on every poll.
func TestDetectGenericCRDIssues_RolloutOverrideWithoutLTTKeepsAnchor(t *testing.T) {
	rolloutGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	healthyLTT := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			rolloutGVR: {{
				Object: map[string]any{
					"metadata": map[string]any{"name": "checkout", "namespace": "prod"},
					"status": map[string]any{
						"conditions": []any{
							map[string]any{"type": "Healthy", "status": "False", "reason": "RolloutHealthy", "lastTransitionTime": healthyLTT},
							map[string]any{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec", "message": "bad stableService"},
						},
					},
				},
			}},
		},
		kinds:      map[schema.GroupVersionResource]string{rolloutGVR: "Rollout"},
		namespaced: map[schema.GroupVersionResource]bool{rolloutGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 1 {
		t.Fatalf("Compose() issues = %d, want 1: %+v", len(got), got)
	}
	iss := got[0]
	if iss.Reason != "InvalidSpec" || iss.Severity != SeverityCritical {
		t.Errorf("override must still win: reason=%q severity=%q", iss.Reason, iss.Severity)
	}
	if iss.IssueTiming != "" || iss.IssueTimingBasis != "" {
		t.Errorf("no override LTT → issue_timing must be omitted, got (%q, %q)", iss.IssueTiming, iss.IssueTimingBasis)
	}
	if age := time.Since(iss.FirstSeen); age < 90*time.Minute {
		t.Errorf("FirstSeen must keep the Healthy condition's 2h anchor, got %v ago", age)
	}
}

func TestDetectGenericCRDIssues_GatewayRouteParentConditions(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			routeGVR: {{
				Object: map[string]any{
					"metadata": map[string]any{"name": "web", "namespace": "prod"},
					"spec": map[string]any{
						"parentRefs": []any{
							map[string]any{"name": "edge", "namespace": "infra", "sectionName": "https"},
						},
					},
					"status": map[string]any{
						"parents": []any{
							map[string]any{
								"parentRef": map[string]any{"name": "edge", "namespace": "infra", "sectionName": "https"},
								"conditions": []any{
									map[string]any{
										"type":               "ResolvedRefs",
										"status":             "False",
										"reason":             "BackendNotFound",
										"message":            "Service prod/api does not exist",
										"lastTransitionTime": now,
									},
								},
							},
						},
					},
				},
			}},
		},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 1 {
		t.Fatalf("Compose() issues = %d, want 1: %+v", len(got), got)
	}
	if got[0].Category != issuesapi.CategoryGatewayRouteInvalid || got[0].Reason != "ResolvedRefs: BackendNotFound" {
		t.Fatalf("route issue category/reason = %q/%q, want %q/ResolvedRefs: BackendNotFound", got[0].Category, got[0].Reason, issuesapi.CategoryGatewayRouteInvalid)
	}
	if got[0].Message == "" || got[0].Message == "Service prod/api does not exist" {
		t.Fatalf("route issue should include parent context; got message %q", got[0].Message)
	}
}

// routeWithParents builds an HTTPRoute whose status.parents each carry one
// Accepted=False condition with the given (sectionName, reason, message). The
// route's spec.parentRefs mirrors each status parent exactly, so every entry is
// a current parent and the stale-parent filter keeps it.
func routeWithParents(gw string, listeners []struct{ section, reason, message string }) *unstructured.Unstructured {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	parents := make([]any, len(listeners))
	specParents := make([]any, len(listeners))
	for i, l := range listeners {
		parents[i] = map[string]any{
			"parentRef": map[string]any{"name": gw, "namespace": "infra", "sectionName": l.section},
			"conditions": []any{
				map[string]any{"type": "Accepted", "status": "False", "reason": l.reason, "message": l.message, "lastTransitionTime": now},
			},
		}
		specParents[i] = map[string]any{"name": gw, "namespace": "infra", "sectionName": l.section}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "web", "namespace": "prod"},
		"spec":     map[string]any{"parentRefs": specParents},
		"status":   map[string]any{"parents": parents},
	}}
}

// A single gateway fault reported on several listeners with the SAME reason and
// message collapses to one gateway-level issue that NAMES the affected listeners
// (so an explicit per-listener attachment isn't silently flattened) rather than
// emitting one near-identical row per listener.
func TestDetectGatewayRouteParentIssues_CollapsesPerListenerDupes(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	route := routeWithParents("primary-gateway", []struct{ section, reason, message string }{
		{"http", "NoMatchingListenerHostname", "no hostname intersections"},
		{"https", "NoMatchingListenerHostname", "no hostname intersections"},
	})
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {route}},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 1 {
		t.Fatalf("per-listener dupes must collapse to 1 issue, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "Accepted: NoMatchingListenerHostname" {
		t.Fatalf("reason = %q, want Accepted: NoMatchingListenerHostname", got[0].Reason)
	}
	if got[0].OnsetCoverage != nil {
		t.Fatalf("all-known listener coverage should be omitted, got %+v", got[0].OnsetCoverage)
	}
	// Names the gateway and BOTH affected listeners, and the shared detail once.
	for _, want := range []string{"Gateway infra/primary-gateway", "listeners http, https", "no hostname intersections"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("collapsed message %q must contain %q", got[0].Message, want)
		}
	}
}

func TestDetectGatewayRouteParentIssues_PreservesMixedOnsetCoverage(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	route := routeWithParents("primary-gateway", []struct{ section, reason, message string }{
		{"http", "NoMatchingListenerHostname", "no hostname intersections"},
		{"https", "NoMatchingListenerHostname", "no hostname intersections"},
	})
	parents, _, _ := unstructured.NestedSlice(route.Object, "status", "parents")
	second := parents[1].(map[string]any)
	condition := second["conditions"].([]any)[0].(map[string]any)
	delete(condition, "lastTransitionTime")
	if err := unstructured.SetNestedSlice(route.Object, parents, "status", "parents"); err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {route}},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 1 {
		t.Fatalf("mixed listener onset must collapse to 1 issue, got %d: %+v", len(got), got)
	}
	issue := got[0]
	if issue.FirstSeen.IsZero() || issue.OnsetUnknown || issue.OnsetCoverage == nil || issue.OnsetCoverage.Known != 1 || issue.OnsetCoverage.Unknown != 1 {
		t.Fatalf("mixed listener onset provenance = first:%v unknown:%v coverage:%+v", issue.FirstSeen, issue.OnsetUnknown, issue.OnsetCoverage)
	}
	if issue.IssueTiming != "" || issue.IssueTimingBasis != "" {
		t.Fatalf("mixed listener group must not claim one timing class: %q/%q", issue.IssueTiming, issue.IssueTimingBasis)
	}
}

// When listeners fail with the same reason but DIFFERENT messages, the collapse
// must keep all of them (attributed per listener) — never drop the others.
func TestDetectGatewayRouteParentIssues_DifferentMessagesAggregated(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	route := routeWithParents("primary-gateway", []struct{ section, reason, message string }{
		{"http", "NoMatchingListenerHostname", "no host match for a.example.com"},
		{"https", "NoMatchingListenerHostname", "no host match for b.example.com"},
	})
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {route}},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 1 {
		t.Fatalf("same-reason listeners collapse to 1 issue, got %d: %+v", len(got), got)
	}
	for _, want := range []string{"a.example.com", "b.example.com", "http", "https"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("aggregated message %q must retain %q", got[0].Message, want)
		}
	}
}

// Listeners on the same gateway failing for DIFFERENT reasons are distinct
// problems and must stay as separate rows.
func TestDetectGatewayRouteParentIssues_DistinctReasonsStaySeparate(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	route := routeWithParents("primary-gateway", []struct{ section, reason, message string }{
		{"http", "NoMatchingListenerHostname", "no hostname intersections"},
		{"https", "NoMatchingParent", "no matching parent"},
	})
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {route}},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}

	got := Compose(p, Filters{})
	if len(got) != 2 {
		t.Fatalf("distinct reasons must stay separate, got %d issues: %+v", len(got), got)
	}
}

// The single-listener issue's identity must not change when a second listener
// starts failing the same way — otherwise acknowledgement/history is lost. The
// gateway-level fingerprint keeps the ID stable across the 1↔many boundary.
func TestDetectGatewayRouteParentIssues_StableIdentityAcrossListenerCount(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	mk := func(listeners []struct{ section, reason, message string }) Issue {
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {routeWithParents("primary-gateway", listeners)}},
			kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
			namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
		}
		got := Compose(p, Filters{})
		if len(got) != 1 {
			t.Fatalf("want 1 issue, got %d: %+v", len(got), got)
		}
		return got[0]
	}
	one := mk([]struct{ section, reason, message string }{{"http", "NoMatchingListenerHostname", "x"}})
	two := mk([]struct{ section, reason, message string }{
		{"http", "NoMatchingListenerHostname", "x"},
		{"https", "NoMatchingListenerHostname", "x"},
	})
	if one.ID == "" || one.ID != two.ID {
		t.Fatalf("issue ID must be stable as listeners join the same fault: one=%q two=%q", one.ID, two.ID)
	}
}

// httpRouteObject builds an HTTPRoute from explicit spec.parentRefs and
// status.parents (each given as raw maps), plus optional metadata.generation.
// spec is written independently of status so membership assertions are not
// tautological.
func httpRouteObject(generation int64, specParentRefs, statusParents []any) *unstructured.Unstructured {
	meta := map[string]any{"name": "web", "namespace": "prod"}
	if generation > 0 {
		meta["generation"] = generation
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": meta,
		"spec":     map[string]any{"parentRefs": specParentRefs},
		"status":   map[string]any{"parents": statusParents},
	}}
}

func httpRouteProvider(route *unstructured.Unstructured) *fakeProvider {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	return &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{routeGVR: {route}},
		kinds:      map[schema.GroupVersionResource]string{routeGVR: "HTTPRoute"},
		namespaced: map[schema.GroupVersionResource]bool{routeGVR: true},
	}
}

func failedParent(gw, section string) map[string]any {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	ref := map[string]any{"name": gw, "namespace": "infra"}
	if section != "" {
		ref["sectionName"] = section
	}
	return map[string]any{
		"parentRef": ref,
		"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "reason": "NoMatchingParent", "message": "No listeners match this parent ref", "lastTransitionTime": now},
		},
	}
}

func acceptedParent(gw, section string) map[string]any {
	ref := map[string]any{"name": gw, "namespace": "infra"}
	if section != "" {
		ref["sectionName"] = section
	}
	return map[string]any{
		"parentRef":  ref,
		"conditions": []any{map[string]any{"type": "Accepted", "status": "True", "reason": "Accepted"}},
	}
}

// A status entry for a parentRef no longer in spec is stale and must not raise a
// warning while the current parent is accepted.
func TestDetectGatewayRouteParentIssues_StaleParentDropped(t *testing.T) {
	route := httpRouteObject(0,
		[]any{map[string]any{"name": "gw", "namespace": "infra", "sectionName": "current"}},
		[]any{failedParent("gw", "stale"), acceptedParent("gw", "current")},
	)
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 0 {
		t.Fatalf("stale parent entry must produce no issue, got %d: %+v", len(got), got)
	}
}

// When spec widens a scoped parentRef to an unscoped one, the status entry for
// the old scope is stale. Exact (non-wildcard) matching must drop it rather than
// let the unscoped spec ref re-admit it.
func TestDetectGatewayRouteParentIssues_ScopedReplacedByUnscopedDropsOldScope(t *testing.T) {
	route := httpRouteObject(0,
		[]any{map[string]any{"name": "gw", "namespace": "infra"}},
		[]any{failedParent("gw", "old"), acceptedParent("gw", "")},
	)
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 0 {
		t.Fatalf("old-scope entry must be dropped under exact matching, got %d: %+v", len(got), got)
	}
}

// A False condition on a CURRENT parent still raises a warning even when its
// observedGeneration lags the route generation — membership is spec-only, never
// an observedGeneration filter.
func TestDetectGatewayRouteParentIssues_CurrentParentOlderGenerationStillEmits(t *testing.T) {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	staleGenParent := map[string]any{
		"parentRef": map[string]any{"name": "gw", "namespace": "infra", "sectionName": "current"},
		"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "reason": "NoMatchingParent", "message": "No listeners match this parent ref", "observedGeneration": int64(3), "lastTransitionTime": now},
		},
	}
	route := httpRouteObject(5,
		[]any{map[string]any{"name": "gw", "namespace": "infra", "sectionName": "current"}},
		[]any{staleGenParent},
	)
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 1 {
		t.Fatalf("current parent with older observedGeneration must still emit, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "Accepted: NoMatchingParent" {
		t.Fatalf("reason = %q, want Accepted: NoMatchingParent", got[0].Reason)
	}
}

// A route attaching to default Gateways records Gateway parents in status that
// are not listed in spec.parentRefs; their real failures must still surface.
func TestDetectGatewayRouteParentIssues_UseDefaultGatewaysKeepsGatewayFailure(t *testing.T) {
	route := httpRouteObject(0, nil, []any{failedParent("default-gw", "https")})
	route.Object["spec"].(map[string]any)["useDefaultGateways"] = "All"
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 1 {
		t.Fatalf("useDefaultGateways route must keep its Gateway failure, got %d: %+v", len(got), got)
	}
}

// On a default-Gateways route, an unmatched non-Gateway status entry (a mesh
// Service parent the spec dropped) cannot be a default attachment and is stale,
// so it is ignored while a failing default Gateway still surfaces.
func TestDetectGatewayRouteParentIssues_UseDefaultGatewaysDropsRemovedMeshService(t *testing.T) {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	meshService := map[string]any{
		"parentRef": map[string]any{"group": "", "kind": "Service", "name": "legacy-mesh", "namespace": "prod"},
		"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "reason": "NoMatchingParent", "message": "mesh parent gone", "lastTransitionTime": now},
		},
	}
	route := httpRouteObject(0, nil, []any{meshService, failedParent("default-gw", "https")})
	route.Object["spec"].(map[string]any)["useDefaultGateways"] = "All"
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 1 {
		t.Fatalf("dropped mesh Service must not add a row; only the Gateway failure should surface, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "Accepted: NoMatchingParent" || !strings.Contains(got[0].Message, "default-gw") {
		t.Fatalf("surviving issue should be the default Gateway's, got reason=%q message=%q", got[0].Reason, got[0].Message)
	}
	if strings.Contains(got[0].Message, "mesh parent gone") {
		t.Fatalf("dropped mesh Service detail must not leak: %q", got[0].Message)
	}
}

// A stale failed entry and a current failed entry on the same gateway: only the
// current one survives the filter and shapes the issue.
func TestDetectGatewayRouteParentIssues_StaleAndCurrentBothFailing(t *testing.T) {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	currentFailed := map[string]any{
		"parentRef": map[string]any{"name": "gw", "namespace": "infra", "sectionName": "current"},
		"conditions": []any{
			map[string]any{"type": "Accepted", "status": "False", "reason": "NoMatchingListenerHostname", "message": "no hostname intersections", "lastTransitionTime": now},
		},
	}
	route := httpRouteObject(0,
		[]any{map[string]any{"name": "gw", "namespace": "infra", "sectionName": "current"}},
		[]any{failedParent("gw", "stale"), currentFailed},
	)
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 1 {
		t.Fatalf("only the current listener's failure should surface, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "Accepted: NoMatchingListenerHostname" {
		t.Fatalf("reason = %q, want the current listener's Accepted: NoMatchingListenerHostname", got[0].Reason)
	}
	if strings.Contains(got[0].Message, "No listeners match this parent ref") {
		t.Fatalf("stale listener detail must not leak into the message: %q", got[0].Message)
	}
}

// A route whose spec moved from one listener to another can keep the old
// listener's failed status.parents entry (Envoy Gateway does not prune it). Only
// parents still referenced by spec.parentRefs describe the live route.
func TestDetectGatewayRouteParentIssues_IgnoresParentsRemovedFromSpec(t *testing.T) {
	routeGVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	ts := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	gwRef := func(section string) map[string]any {
		return map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "envoy-public", "namespace": "kube-system", "sectionName": section}
	}
	cond := func(condType, status, reason, message string, gen int64) map[string]any {
		return map[string]any{"type": condType, "status": status, "reason": reason, "message": message, "observedGeneration": gen, "lastTransitionTime": ts}
	}
	staleHTTPS := map[string]any{
		"parentRef": gwRef("https"),
		"conditions": []any{
			cond("Accepted", "False", "NoMatchingParent", "No listeners match this parent ref", 1),
			cond("BackendsAvailable", "False", "EndpointsNotFound", "no ready endpoints", 1),
			cond("ResolvedRefs", "True", "ResolvedRefs", "Resolved all the Object references for the Route", 1),
		},
	}
	route := func(specRefs []any, parents ...any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "immich", "namespace": "immich", "generation": int64(2)},
			"spec":     map[string]any{"parentRefs": specRefs},
			"status":   map[string]any{"parents": parents},
		}}
	}

	tests := []struct {
		name        string
		route       *unstructured.Unstructured
		wantReasons []string
		wantMsg     string
	}{
		{
			name: "stale removed parent ignored, current parent accepted",
			route: route([]any{gwRef("websecure")}, staleHTTPS, map[string]any{
				"parentRef": gwRef("websecure"),
				"conditions": []any{
					cond("Accepted", "True", "Accepted", "Route is accepted", 2),
					cond("ResolvedRefs", "True", "ResolvedRefs", "Resolved all the Object references for the Route", 2),
				},
			}),
		},
		{
			name: "current parent failure still reported",
			route: route([]any{gwRef("websecure")}, staleHTTPS, map[string]any{
				"parentRef": gwRef("websecure"),
				"conditions": []any{
					cond("Accepted", "False", "NotAllowedByListeners", "listener does not allow this route", 2),
				},
			}),
			wantReasons: []string{"Accepted: NotAllowedByListeners"},
			wantMsg:     "listener websecure: listener does not allow this route",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := detectGatewayRouteParentIssues(routeGVR, "HTTPRoute", tt.route)
			var reasons []string
			for _, iss := range got {
				reasons = append(reasons, iss.Reason)
			}
			if !slices.Equal(reasons, tt.wantReasons) {
				t.Fatalf("reasons = %q, want %q", reasons, tt.wantReasons)
			}
			if tt.wantMsg != "" && !strings.Contains(got[0].Message, tt.wantMsg) {
				t.Fatalf("message %q must contain %q", got[0].Message, tt.wantMsg)
			}
		})
	}
}

// The moved-listener route above, at generation 2, in the other shapes a
// controller leaves in status.parents: NGINX Gateway Fabric's single-listener
// report for a parentRef that names no listener, the old listener's entry after
// the parentRef was widened, a route with no spec.parentRefs, and a failing exact
// parent whose observedGeneration lags.
func TestDetectGatewayRouteParentIssues_ListenerShapesAtCurrentGeneration(t *testing.T) {
	ts := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	gwRef := func(section string) map[string]any {
		ref := map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "envoy-public", "namespace": "kube-system"}
		if section != "" {
			ref["sectionName"] = section
		}
		return ref
	}
	cond := func(condType, status, reason, message string, gen int64) map[string]any {
		return map[string]any{"type": condType, "status": status, "reason": reason, "message": message, "observedGeneration": gen, "lastTransitionTime": ts}
	}
	report := func(ref map[string]any, conds ...any) map[string]any {
		return map[string]any{"parentRef": ref, "conditions": conds}
	}
	route := func(specRefs []any, parents ...any) *unstructured.Unstructured {
		obj := map[string]any{
			"metadata": map[string]any{"name": "immich", "namespace": "immich", "generation": int64(2)},
			"status":   map[string]any{"parents": parents},
		}
		if specRefs != nil {
			obj["spec"] = map[string]any{"parentRefs": specRefs}
		}
		return &unstructured.Unstructured{Object: obj}
	}
	unscoped := []any{gwRef("")}
	oldHTTPS := report(gwRef("https"), cond("Accepted", "False", "NoMatchingParent", "No listeners match this parent ref", 1))
	accepted := report(gwRef(""),
		cond("Accepted", "True", "Accepted", "Route is accepted", 2),
		cond("ResolvedRefs", "True", "ResolvedRefs", "Resolved all the Object references for the Route", 2),
	)

	tests := []struct {
		name        string
		route       *unstructured.Unstructured
		wantReasons []string
	}{
		{
			name: "single-listener report for an unscoped parentRef at the current generation",
			route: route(unscoped, report(gwRef("web"),
				cond("Accepted", "False", "NoMatchingListenerHostname", "no hostname intersections", 2),
			)),
			wantReasons: []string{"Accepted: NoMatchingListenerHostname"},
		},
		{
			name:  "widened parentRef drops the old listener's entry before the new report",
			route: route(unscoped, oldHTTPS),
		},
		{
			name:  "widened parentRef drops the old listener's entry next to the new report",
			route: route(unscoped, oldHTTPS, accepted),
		},
		{
			name: "single-listener report missing observedGeneration is not inferred",
			route: route(unscoped, report(gwRef("web"), map[string]any{
				"type": "Accepted", "status": "False", "reason": "NoMatchingListenerHostname", "message": "no hostname intersections", "lastTransitionTime": ts,
			})),
		},
		{
			name: "no spec.parentRefs attaches to nothing, even at the current generation",
			route: route(nil, report(gwRef("web"),
				cond("Accepted", "False", "NoMatchingListenerHostname", "no hostname intersections", 2),
			)),
		},
		{
			name: "failing exact parent with a lagging observedGeneration is still reported",
			route: route([]any{gwRef("websecure")}, report(gwRef("websecure"),
				cond("Accepted", "False", "NotAllowedByListeners", "listener does not allow this route", 1),
			)),
			wantReasons: []string{"Accepted: NotAllowedByListeners"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Compose(httpRouteProvider(tt.route), Filters{})
			var reasons []string
			for _, iss := range got {
				reasons = append(reasons, iss.Reason)
			}
			if !slices.Equal(reasons, tt.wantReasons) {
				t.Fatalf("reasons = %q, want %q", reasons, tt.wantReasons)
			}
		})
	}
}

type routeCond struct {
	condType, status, reason string
	observed                 int64
}

// routeParentReport builds a status.parents entry for Gateway infra/gw with the
// given listener ("" for none) and conditions written as type/status/reason
// plus observedGeneration (0 leaves it out).
func routeParentReport(section string, conds ...routeCond) map[string]any {
	now := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	ref := map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "gw", "namespace": "infra"}
	if section != "" {
		ref["sectionName"] = section
	}
	out := make([]any, 0, len(conds))
	for _, c := range conds {
		cm := map[string]any{"type": c.condType, "status": c.status, "reason": c.reason, "message": c.reason + " detail", "lastTransitionTime": now}
		if c.observed > 0 {
			cm["observedGeneration"] = c.observed
		}
		out = append(out, cm)
	}
	return map[string]any{"parentRef": ref, "conditions": out}
}

// NGINX Gateway Fabric writes the listener into status for an unscoped spec
// parentRef when the Gateway has a single listener. That report is the route's
// real, current status, so its failure must surface.
func TestDetectGatewayRouteParentIssues_ListenerScopedReportForUnscopedRef(t *testing.T) {
	route := httpRouteObject(1,
		[]any{map[string]any{"name": "gw", "namespace": "infra"}},
		[]any{routeParentReport("web",
			routeCond{"Accepted", "False", "NoMatchingListenerHostname", 1},
			routeCond{"ResolvedRefs", "True", "ResolvedRefs", 1},
		)},
	)
	got := Compose(httpRouteProvider(route), Filters{})
	if len(got) != 1 || got[0].Reason != "Accepted: NoMatchingListenerHostname" {
		t.Fatalf("listener-scoped report for an unscoped parentRef must surface its failure, got %d: %+v", len(got), got)
	}
}

// The same shape is what widening a scoped parentRef to an unscoped one leaves
// behind. Only conditions written for the current generation can tell them
// apart, so an older-generation listener report never counts for an unscoped
// ref, with or without a replacement report and with or without mixed
// generations inside the report.
func TestDetectGatewayRouteParentIssues_ListenerScopedReportNeedsCurrentGeneration(t *testing.T) {
	spec := []any{map[string]any{"name": "gw", "namespace": "infra"}}
	for _, tt := range []struct {
		name       string
		parents    []any
		wantReason string
	}{
		{
			name:    "old scope left behind, controller has not written the new report",
			parents: []any{routeParentReport("https", routeCond{"Accepted", "False", "NoMatchingParent", 1})},
		},
		{
			name: "old scope left behind next to the new exact report",
			parents: []any{
				routeParentReport("https", routeCond{"Accepted", "False", "NoMatchingParent", 1}),
				routeParentReport("", routeCond{"Accepted", "True", "Accepted", 2}),
			},
		},
		{
			name:    "no observedGeneration proves nothing",
			parents: []any{routeParentReport("web", routeCond{"Accepted", "False", "NoMatchingListenerHostname", 0})},
		},
		{
			name: "only the current-generation condition of a mixed report counts",
			parents: []any{routeParentReport("https",
				routeCond{"Accepted", "False", "NoMatchingParent", 1},
				routeCond{"ResolvedRefs", "False", "BackendNotFound", 2},
			)},
			wantReason: "ResolvedRefs: BackendNotFound",
		},
		{
			name: "another controller's healthy exact report does not hide a current listener report",
			parents: []any{
				routeParentReport("", routeCond{"Accepted", "True", "Accepted", 2}),
				routeParentReport("web", routeCond{"Accepted", "False", "NoMatchingListenerHostname", 2}),
			},
			wantReason: "Accepted: NoMatchingListenerHostname",
		},
	} {
		got := Compose(httpRouteProvider(httpRouteObject(2, spec, tt.parents)), Filters{})
		if tt.wantReason == "" {
			if len(got) != 0 {
				t.Errorf("%s: want no issue, got %d: %+v", tt.name, len(got), got)
			}
			continue
		}
		if len(got) != 1 || got[0].Reason != tt.wantReason {
			t.Errorf("%s: want one %q issue, got %d: %+v", tt.name, tt.wantReason, len(got), got)
		}
	}
}

func TestDetectGenericCRDIssues_PlatformConditions(t *testing.T) {
	apiGVR := schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
	crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	ts := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	conditioned := func(name string, cond map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name},
			"status":   map[string]any{"conditions": []any{cond}},
		}}
	}
	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			apiGVR: {conditioned("v1beta1.metrics.k8s.io", map[string]any{
				"type": "Available", "status": "False", "reason": "MissingEndpoints", "message": "endpoints missing", "lastTransitionTime": ts,
			})},
			crdGVR: {conditioned("widgets.example.com", map[string]any{
				"type": "Established", "status": "False", "reason": "Installing", "message": "names not accepted", "lastTransitionTime": ts,
			})},
		},
		kinds: map[schema.GroupVersionResource]string{
			apiGVR: "APIService",
			crdGVR: "CustomResourceDefinition",
		},
		namespaced: map[schema.GroupVersionResource]bool{
			apiGVR: false,
			crdGVR: false,
		},
	}

	got := Compose(p, Filters{})
	byKind := map[string]Issue{}
	for _, iss := range got {
		byKind[iss.Kind] = iss
	}
	if byKind["APIService"].Category != issuesapi.CategoryAPIServiceUnavailable || byKind["APIService"].Severity != SeverityCritical {
		t.Fatalf("APIService issue = %+v, want critical %q", byKind["APIService"], issuesapi.CategoryAPIServiceUnavailable)
	}
	if byKind["CustomResourceDefinition"].Category != issuesapi.CategoryOperatorConditionFail || byKind["CustomResourceDefinition"].Severity != SeverityCritical {
		t.Fatalf("CRD issue = %+v, want critical operator condition", byKind["CustomResourceDefinition"])
	}
}

func TestGenericConditionSelectionHonorsCandidateGeneration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		observed    *int64
		independent bool
		want        string
		message     string
	}{
		{name: "stale secondary error remains qualified", observed: ptr.To[int64](1), want: "Synced: ReconcileError", message: "Condition was last reported for generation 1; current resource generation is 2. original reconcile error"},
		{name: "current secondary error", observed: ptr.To[int64](2), want: "Synced: ReconcileError", message: "original reconcile error"},
		{name: "missing generation stays actionable", want: "Synced: ReconcileError", message: "original reconcile error"},
		{name: "zero generation stays actionable", observed: ptr.To[int64](0), want: "Synced: ReconcileError", message: "original reconcile error"},
		{name: "future generation is not known stale", observed: ptr.To[int64](3), want: "Synced: ReconcileError", message: "original reconcile error"},
		{name: "stale candidate keeps independent current error", observed: ptr.To[int64](1), independent: true, want: "Available: AvailabilityFailed", message: "current availability error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := map[string]any{"type": "Synced", "status": "False", "reason": "ReconcileError", "message": "original reconcile error"}
			if tc.observed != nil {
				failure["observedGeneration"] = *tc.observed
			}
			conds := []map[string]any{{"type": "Ready", "status": "False", "reason": "Creating", "observedGeneration": int64(2)}, failure}
			if tc.independent {
				conds = append(conds, map[string]any{"type": "Available", "status": "False", "reason": "AvailabilityFailed", "message": "current availability error", "observedGeneration": int64(2)})
			}
			u := rolloutWithConditions(conds)
			u.SetName("example")
			u.SetNamespace("test")
			u.SetGeneration(2)
			gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Widget"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if len(got) != 1 || got[0].Reason != tc.want || got[0].Message != tc.message {
					t.Fatalf("want %s message %q got %+v", tc.want, tc.message, got)
				}
			}
		})
	}
}

func TestActionableConditionsPreserveRolloutPauseAndFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		conds := []map[string]any{{"type": "Ready", "status": "False", "reason": "Creating"}, {"type": "Healthy", "status": "False", "reason": "RolloutHealthy"}}
		if failed {
			conds = append(conds, map[string]any{"type": "InvalidSpec", "status": "True", "reason": "InvalidSpec", "message": "bad rollout spec"})
		}
		u := rolloutWithConditions(conds)
		u.SetAPIVersion("argoproj.io/v1alpha1")
		u.SetKind("Rollout")
		u.SetName("rollout")
		u.SetNamespace("test")
		u.Object["status"].(map[string]any)["phase"] = "Paused"
		gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
		p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Rollout"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
		got := Compose(p, Filters{})
		if !failed {
			if len(got) != 0 {
				t.Fatalf("paused rollout became noisy: %+v", got)
			}
		} else if len(got) != 1 || got[0].Severity != SeverityCritical || got[0].Reason != "InvalidSpec" || got[0].Message != "bad rollout spec" {
			t.Fatalf("failure lost after expected condition: %+v", got)
		}
	}
}

func TestCuratedGatewayConditionsHonorCandidateGeneration(t *testing.T) {
	for _, tc := range []struct {
		name, kind, plural                       string
		acceptedGeneration, programmedGeneration int64
		want                                     string
	}{
		{name: "all stale stays visible", kind: "Gateway", plural: "gateways", acceptedGeneration: 1, programmedGeneration: 1, want: "Accepted: ListenersNotValid"},
		{name: "stale accepted keeps current programmed failure", kind: "Gateway", plural: "gateways", acceptedGeneration: 1, programmedGeneration: 2, want: "Programmed: AddressNotAssigned"},
		{name: "current accepted failure", kind: "Gateway", plural: "gateways", acceptedGeneration: 2, programmedGeneration: 1, want: "Accepted: ListenersNotValid"},
		{name: "stale class failure stays visible", kind: "GatewayClass", plural: "gatewayclasses", acceptedGeneration: 1, want: "Accepted: InvalidParameters"},
		{name: "current class failure", kind: "GatewayClass", plural: "gatewayclasses", acceptedGeneration: 2, want: "Accepted: InvalidParameters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason := "ListenersNotValid"
			if tc.kind == "GatewayClass" {
				reason = "InvalidParameters"
			}
			conds := []map[string]any{{"type": "Accepted", "status": "False", "reason": reason, "observedGeneration": tc.acceptedGeneration}}
			if tc.programmedGeneration > 0 {
				conds = append(conds, map[string]any{"type": "Programmed", "status": "False", "reason": "AddressNotAssigned", "observedGeneration": tc.programmedGeneration})
			}
			u := rolloutWithConditions(conds)
			u.SetName("example")
			u.SetGeneration(2)
			u.Object["status"].(map[string]any)["observedGeneration"] = int64(2)
			gvr := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: tc.plural}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: tc.kind}, namespaced: map[schema.GroupVersionResource]bool{gvr: tc.kind == "Gateway"}}
			got := Compose(p, Filters{})
			if len(got) != 1 || got[0].Reason != tc.want || got[0].Severity != SeverityWarning {
				t.Fatalf("want warning %s got %+v", tc.want, got)
			}
			if len(got) == 1 {
				staleSelected := strings.HasPrefix(tc.want, "Accepted:") && tc.acceptedGeneration == 1
				if strings.Contains(got[0].Message, "generation 1") != staleSelected {
					t.Fatalf("generation certainty wrong: %+v", got[0])
				}
			}
		})
	}
}

func TestCurrentConditionGenerationDoesNotReviveOlderRepresentation(t *testing.T) {
	u := rolloutWithConditions([]map[string]any{{"type": "Ready", "status": "False", "reason": "Unavailable", "observedGeneration": int64(2)}})
	u.SetName("example")
	u.SetGeneration(2)
	u.Object["status"].(map[string]any)["v1beta2"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "Unavailable", "observedGeneration": int64(1)}}}
	if c, found := findActionableCondition(u); !found || c.ObservedGeneration != 1 || !strings.Contains(c.Message, "generation 1") {
		t.Fatalf("current representation must stay authoritative and qualified: %+v found=%v", c, found)
	}
}

func TestDeletionConditionSelectionRetainsSpecificEvidence(t *testing.T) {
	failedAt := time.Now().Add(-20 * time.Minute).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name                                       string
		deletionAge                                time.Duration
		missingDeletion, staleDeleting, staleError bool
		error, errorFirst, unknownOnset            bool
		currentReady                               string
		want                                       string
	}{
		{name: "recent deletion keeps older error", deletionAge: time.Minute, staleError: true, error: true, want: "Synced: ReconcileError"},
		{name: "overdue deletion keeps older error", deletionAge: 11 * time.Minute, staleError: true, error: true, want: "Synced: ReconcileError"},
		{name: "older error before overdue deletion", deletionAge: 11 * time.Minute, staleError: true, error: true, errorFirst: true, want: "Synced: ReconcileError"},
		{name: "uncertain deletion keeps older error", missingDeletion: true, staleError: true, error: true, want: "Synced: ReconcileError"},
		{name: "older deletion yields to current error", deletionAge: 11 * time.Minute, staleDeleting: true, error: true, want: "Synced: ReconcileError"},
		{name: "older deletion keeps qualification", deletionAge: 11 * time.Minute, staleDeleting: true, want: "Ready: Deleting"},
		{name: "older deletion cannot revive expected progress", deletionAge: time.Minute, staleDeleting: true},
		{name: "unknown time does not inherit deletion onset", deletionAge: 11 * time.Minute, error: true, unknownOnset: true, want: "Synced: ReconcileError"},
		{name: "modern unknown supersedes older deletion", deletionAge: 11 * time.Minute, currentReady: "Unknown"},
		{name: "modern true supersedes older deletion", deletionAge: 11 * time.Minute, currentReady: "True"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deleting := map[string]any{"type": "Ready", "status": "False", "reason": "Deleting", "message": "cleanup requested", "lastTransitionTime": failedAt.Add(-time.Hour).Format(time.RFC3339)}
			if tc.staleDeleting {
				deleting["observedGeneration"] = int64(1)
			}
			conds := []map[string]any{deleting}
			if tc.error {
				failure := map[string]any{"type": "Synced", "status": "False", "reason": "ReconcileError", "message": "delete failed: denied"}
				if tc.staleError {
					failure["observedGeneration"] = int64(1)
				}
				if !tc.unknownOnset {
					failure["lastTransitionTime"] = failedAt.Format(time.RFC3339)
				}
				if tc.errorFirst {
					conds = append([]map[string]any{failure}, conds...)
				} else {
					conds = append(conds, failure)
				}
			}
			u := rolloutWithConditions(conds)
			u.SetName("example")
			u.SetNamespace("test")
			u.SetGeneration(2)
			if !tc.missingDeletion {
				ts := metav1.NewTime(time.Now().Add(-tc.deletionAge))
				u.SetDeletionTimestamp(&ts)
			}
			if tc.currentReady != "" {
				u.Object["status"].(map[string]any)["v1beta2"] = rolloutWithConditions([]map[string]any{{"type": "Ready", "status": tc.currentReady}}).Object["status"]
			}
			gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Widget"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if tc.want == "" {
					if len(got) != 0 {
						t.Fatalf("expected quiet condition, got %+v", got)
					}
					continue
				}
				if len(got) != 1 || got[0].Reason != tc.want {
					t.Fatalf("want %s, got %+v", tc.want, got)
				}
				wantMessage, wantAt, stale := "cleanup requested", failedAt.Add(-time.Hour), tc.staleDeleting
				if tc.error {
					wantMessage, wantAt, stale = "delete failed: denied", failedAt, tc.staleError
				}
				if stale {
					wantMessage = "Condition was last reported for generation 1; current resource generation is 2. " + wantMessage
				}
				if got[0].Message != wantMessage || got[0].OnsetUnknown != tc.unknownOnset {
					t.Fatalf("selected observation changed: %+v", got[0])
				}
				if !tc.unknownOnset && !got[0].FirstSeen.Equal(wantAt) {
					t.Fatalf("wrong onset %v, want %v", got[0].FirstSeen, wantAt)
				}
			}
		})
	}
}

func TestDeletingFallbackDoesNotInventOnset(t *testing.T) {
	for _, timestamp := range []string{"", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)} {
		t.Run(timestamp, func(t *testing.T) {
			u := rolloutWithConditions([]map[string]any{{"type": "Ready", "status": "False", "reason": "Deleting", "lastTransitionTime": timestamp}})
			u.SetName("example")
			u.SetNamespace("test")
			deletion := metav1.NewTime(time.Now().Add(-11 * time.Minute))
			u.SetDeletionTimestamp(&deletion)
			gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Widget"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			var id string
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if len(got) != 1 || got[0].Reason != "Ready: Deleting" || !got[0].OnsetUnknown || !got[0].FirstSeen.IsZero() || got[0].IssueTiming != "" {
					t.Fatalf("deletion age invented condition onset: %+v", got)
				}
				if id != "" && got[0].ID != id {
					t.Fatalf("unknown onset changed identity: %s != %s", got[0].ID, id)
				}
				id = got[0].ID
			}
		})
	}
}

func TestDeletionPreservesExistingWholeObjectGenerationGate(t *testing.T) {
	u := rolloutWithConditions([]map[string]any{{"type": "Synced", "status": "False", "reason": "ReconcileError", "message": "provider was unavailable before deletion"}})
	u.SetName("example")
	u.SetNamespace("test")
	u.SetGeneration(2)
	u.Object["status"].(map[string]any)["observedGeneration"] = int64(1)
	deletion := metav1.NewTime(time.Now().Add(-time.Minute))
	u.SetDeletionTimestamp(&deletion)
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Widget"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
	for _, grouped := range []bool{false, true} {
		if got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped}); len(got) != 0 {
			t.Fatalf("existing whole-object generation policy changed: %+v", got)
		}
	}
}

func TestGenericConditionsDuringDeletion(t *testing.T) {
	for _, tc := range []struct {
		name                                                              string
		deletionAge                                                       time.Duration
		missing, zero, finalizer, failure, failureFirst, root, rootAccess bool
		condType                                                          string
		wantReason                                                        string
		wantCount                                                         int
	}{
		{name: "ordinary deletion", deletionAge: time.Minute},
		{name: "ordinary deletion with finalizer", deletionAge: time.Minute, finalizer: true},
		{name: "no deletion timestamp", missing: true, wantReason: "Ready: Deleting", wantCount: 1},
		{name: "zero deletion timestamp", zero: true, wantReason: "Ready: Deleting", wantCount: 1},
		{name: "small future deletion timestamp", deletionAge: -time.Minute},
		{name: "far future deletion timestamp", deletionAge: -time.Hour, wantReason: "Ready: Deleting", wantCount: 1},

		{name: "missing timestamp with error", missing: true, failure: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "zero timestamp with error", zero: true, failure: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "future timestamp with error", deletionAge: -time.Minute, failure: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "overdue without finalizer", deletionAge: 11 * time.Minute, wantReason: "Ready: Deleting", wantCount: 1},
		{name: "error after ordinary deletion", deletionAge: time.Minute, failure: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "error after overdue deletion", deletionAge: 11 * time.Minute, failure: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "error before overdue deletion", deletionAge: 11 * time.Minute, failure: true, failureFirst: true, wantReason: "Synced: ReconcileError", wantCount: 1},
		{name: "other condition meaning", deletionAge: time.Minute, condType: "Synced", wantReason: "Synced: Deleting", wantCount: 1},
		{name: "overdue with root", deletionAge: 11 * time.Minute, root: true, rootAccess: true, wantCount: 1},
		{name: "overdue root does not hide error", deletionAge: 11 * time.Minute, root: true, rootAccess: true, failure: true, wantReason: "Synced: ReconcileError", wantCount: 2},
		{name: "root not run keeps fallback", deletionAge: 11 * time.Minute, root: true, wantReason: "Ready: Deleting", wantCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			condType := tc.condType
			if condType == "" {
				condType = "Ready"
			}
			conds := []map[string]any{{"type": condType, "status": "False", "reason": "Deleting"}}
			if tc.failure {
				failure := map[string]any{"type": "Synced", "status": "False", "reason": "ReconcileError"}
				if tc.failureFirst {
					conds = append([]map[string]any{failure}, conds...)
				} else {
					conds = append(conds, failure)
				}
			}
			u := rolloutWithConditions(conds)
			u.SetName("example")
			u.SetNamespace("test")
			if !tc.missing {
				ts := metav1.NewTime(time.Now().Add(-tc.deletionAge))
				if tc.zero {
					ts = metav1.Time{}
				}
				u.SetDeletionTimestamp(&ts)
			}
			if tc.finalizer {
				u.SetFinalizers([]string{"example.com/cleanup"})
			}
			gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: "Widget"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			if tc.root {
				p.terminatingProblems = []k8s.Detection{{Group: gvr.Group, Kind: "Widget", Namespace: "test", Name: "example", Reason: "Terminating stuck", Severity: "high"}}
			}
			for _, grouped := range []bool{false, true} {
				f := Filters{Namespaces: []string{"test"}, Grouped: grouped}
				if tc.rootAccess {
					f.CanReadEvidence = func(EvidenceRead) bool { return true }
				}
				got := Compose(p, f)
				if len(got) != tc.wantCount {
					t.Fatalf("grouped=%v want %d, got %+v", grouped, tc.wantCount, got)
				}
				found := tc.wantReason == ""
				for _, issue := range got {
					if issue.Reason == tc.wantReason {
						found = true
					}
				}
				if !found {
					t.Fatalf("missing %q: %+v", tc.wantReason, got)
				}
				if tc.rootAccess {
					roots := 0
					for _, issue := range got {
						if issue.Category == issuesapi.CategoryTerminationStuck {
							roots++
						}
					}
					if roots != 1 {
						t.Fatalf("want one termination root, got %+v", got)
					}
				}
			}
		})
	}
}

func TestKServeIntentionalStopConditions(t *testing.T) {
	for _, tc := range []struct {
		name, annotation, stopped, group, kind string
		failureType, failureReason, want       string
		failureFirst                           bool
	}{
		{name: "acknowledged stop", annotation: "true", stopped: "True"},
		{name: "missing intent", stopped: "True", want: "Ready: Stopped"},
		{name: "false intent", annotation: "false", stopped: "True", want: "Ready: Stopped"},
		{name: "mixed case intent", annotation: "True", stopped: "True"},
		{name: "uppercase intent", annotation: "TRUE", stopped: "True"},
		{name: "padded intent is not a stop", annotation: " true ", stopped: "True", want: "Ready: Stopped"},
		{name: "mixed case independent failure", annotation: "tRuE", stopped: "True", failureType: "TransformerReady", failureReason: "RevisionFailed", want: "TransformerReady: RevisionFailed"},
		{name: "missing acknowledgment", annotation: "true", want: "Ready: Stopped"},
		{name: "unacknowledged stop", annotation: "true", stopped: "False", want: "Ready: Stopped"},
		{name: "unknown stop", annotation: "true", stopped: "Unknown", want: "Ready: Stopped"},
		{name: "wrong group", annotation: "true", stopped: "True", group: "serving.kserve.io.example.com", want: "Ready: Stopped"},
		{name: "wrong kind", annotation: "true", stopped: "True", kind: "InferenceGraph", want: "Ready: Stopped"},
		{name: "transformer failure after stop", annotation: "true", stopped: "True", failureType: "TransformerReady", failureReason: "RevisionFailed", want: "TransformerReady: RevisionFailed"},
		{name: "transformer failure before stop", annotation: "true", stopped: "True", failureType: "TransformerReady", failureReason: "RevisionFailed", failureFirst: true, want: "TransformerReady: RevisionFailed"},
		{name: "runtime failure", annotation: "true", stopped: "True", failureType: "PredictorReady", failureReason: "RuntimeUnhealthy", want: "PredictorReady: RuntimeUnhealthy"},
		{name: "explainer failure", annotation: "true", stopped: "True", failureType: "ExplainerReady", failureReason: "RevisionFailed", want: "ExplainerReady: RevisionFailed"},
		{name: "canary failure", annotation: "true", stopped: "True", failureType: "CanaryPredictorReady", failureReason: "CanariesNotReady", want: "CanaryPredictorReady: CanariesNotReady"},
		{name: "teardown failure", annotation: "true", stopped: "False", failureType: "Ready", failureReason: "StopFailed", failureFirst: true, want: "Ready: StopFailed"},
		{name: "teardown failure despite acknowledgment", annotation: "true", stopped: "True", failureType: "PredictorReady", failureReason: "StopFailed", want: "PredictorReady: StopFailed"},
		{name: "generic independent failure", annotation: "true", stopped: "True", failureType: "Synced", failureReason: "ReconcileError", want: "Synced: ReconcileError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conds := []map[string]any{{"type": "Ready", "status": "False", "reason": "Stopped"}}
			for _, typ := range []string{"PredictorReady", "TransformerReady", "ExplainerReady", "CanaryPredictorReady"} {
				conds = append(conds, map[string]any{"type": typ, "status": "False", "reason": "Stopped"})
			}
			if tc.stopped != "" {
				conds = append(conds, map[string]any{"type": "Stopped", "status": tc.stopped})
			}
			if tc.failureType != "" {
				for i := range conds {
					if conds[i]["type"] == tc.failureType {
						conds = append(conds[:i], conds[i+1:]...)
						break
					}
				}
				failure := map[string]any{"type": tc.failureType, "status": "False", "reason": tc.failureReason}
				if tc.failureFirst {
					conds = append([]map[string]any{failure}, conds...)
				} else {
					conds = append(conds, failure)
				}
			}
			u := rolloutWithConditions(conds)
			u.SetName("iris")
			u.SetNamespace("test")
			u.SetAnnotations(map[string]string{"serving.kserve.io/stop": tc.annotation})
			group, kind := tc.group, tc.kind
			if group == "" {
				group = "serving.kserve.io"
			}
			if kind == "" {
				kind = "InferenceService"
			}
			u.SetAPIVersion(group + "/v1beta1")
			u.SetKind(kind)
			before := u.DeepCopy()
			gvr := schema.GroupVersionResource{Group: group, Version: "v1beta1", Resource: "inferenceservices"}
			p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}}, kinds: map[schema.GroupVersionResource]string{gvr: kind}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
			for _, grouped := range []bool{false, true} {
				got := Compose(p, Filters{Namespaces: []string{"test"}, Grouped: grouped})
				if tc.want == "" {
					if len(got) != 0 {
						t.Fatalf("expected quiet stop, got %+v", got)
					}
				} else if len(got) != 1 || got[0].Reason != tc.want || got[0].Severity != SeverityWarning || got[0].Group != group {
					t.Fatalf("expected warning %q in %s, got %+v", tc.want, group, got)
				}
			}
			if !reflect.DeepEqual(before.Object, u.Object) {
				t.Fatal("condition detection mutated the resource")
			}
		})
	}
}

func TestKServeLLMInferenceServiceIssues(t *testing.T) {
	makeLLM := func(ann map[string]string, conds []map[string]any) *unstructured.Unstructured {
		u := rolloutWithConditions(conds)
		u.SetAPIVersion("serving.kserve.io/v1alpha2")
		u.SetKind("LLMInferenceService")
		u.SetName("qwen-72b")
		u.SetNamespace("ml")
		if ann != nil {
			u.SetAnnotations(ann)
		}
		return u
	}
	gvr := schema.GroupVersionResource{Group: "serving.kserve.io", Version: "v1alpha2", Resource: "llminferenceservices"}
	run := func(u *unstructured.Unstructured) []Issue {
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
			kinds:      map[schema.GroupVersionResource]string{gvr: "LLMInferenceService"},
			namespaced: map[schema.GroupVersionResource]bool{gvr: true},
		}
		return Compose(p, Filters{Namespaces: []string{"ml"}})
	}

	// 1. Quiet stop with annotation + Reason=Stopped (no Stopped condition exists on LLMInferenceService).
	stopped := makeLLM(map[string]string{"serving.kserve.io/stop": "true"}, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "Stopped"},
		{"type": "WorkloadsReady", "status": "False", "reason": "Stopped"},
		{"type": "MainWorkloadReady", "status": "False", "reason": "Stopped"},
	})
	if got := run(stopped); len(got) != 0 {
		t.Fatalf("expected quiet stop for LLMInferenceService, got %+v", got)
	}

	// 2. Without stop annotation, Ready=False/Stopped still fires an issue.
	unannotatedStop := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "Stopped"},
	})
	if got := run(unannotatedStop); len(got) != 1 || got[0].Reason != "Ready: Stopped" {
		t.Fatalf("expected Ready: Stopped without annotation, got %+v", got)
	}

	// 3. Specific leaf sub-condition (PrefillWorkloadReady) deduplicates generic parent Ready=False.
	cascading := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "WorkloadsNotReady"},
		{"type": "WorkloadsReady", "status": "False", "reason": "PrefillNotReady"},
		{"type": "PrefillWorkloadReady", "status": "False", "reason": "ImagePullBackOff", "message": "pull failed"},
	})
	if got := run(cascading); len(got) != 1 || got[0].Reason != "PrefillWorkloadReady: ImagePullBackOff" {
		t.Fatalf("expected specific PrefillWorkloadReady issue instead of generic Ready, got %+v", got)
	}

	// 4. Informational conditions (PerModelPathsDropped, DisaggregatedSetUsed, ModelExpressReady) never emit issues.
	informational := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "True"},
		{"type": "PerModelPathsDropped", "status": "False", "reason": "SingleModel"},
		{"type": "DisaggregatedSetUsed", "status": "False", "reason": "UnifiedMode"},
		{"type": "ModelExpressReady", "status": "False", "reason": "NotConfigured"},
	})
	if got := run(informational); len(got) != 0 {
		t.Fatalf("informational LLMInferenceService conditions must not emit issues, got %+v", got)
	}

	// 5. Stop with BOTH WorkloadsReady and RouterReady Stopped leaves tier empty and must NOT revive Ready.
	stoppedBoth := makeLLM(map[string]string{"serving.kserve.io/stop": "true"}, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "Stopped"},
		{"type": "WorkloadsReady", "status": "False", "reason": "Stopped"},
		{"type": "RouterReady", "status": "False", "reason": "Stopped"},
	})
	if got := run(stoppedBoth); len(got) != 0 {
		t.Fatalf("expected quiet stop when both WorkloadsReady and RouterReady are Stopped, got %+v", got)
	}

	// 6. PresetsCombined=False takes precedence over downstream router/workload failures.
	presetFailed := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "PresetsNotCombined"},
		{"type": "GatewaysReady", "status": "False", "reason": "StaleGateway"},
		{"type": "PresetsCombined", "status": "False", "reason": "PresetNotFound", "message": "preset vllm-h100 missing"},
	})
	if got := run(presetFailed); len(got) != 1 || got[0].Reason != "PresetsCombined: PresetNotFound" {
		t.Fatalf("expected PresetsCombined to take precedence, got %+v", got)
	}

	// 7. PrefillWorkerWorkloadReady leaf is surfaced specifically.
	prefillWorker := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "False", "reason": "WorkloadsNotReady"},
		{"type": "WorkloadsReady", "status": "False", "reason": "PrefillWorkerFailed"},
		{"type": "PrefillWorkerWorkloadReady", "status": "False", "reason": "OOMKilled"},
	})
	if got := run(prefillWorker); len(got) != 1 || got[0].Reason != "PrefillWorkerWorkloadReady: OOMKilled" {
		t.Fatalf("expected PrefillWorkerWorkloadReady issue, got %+v", got)
	}

	// 8. ScalingReady=False with WVAUnsupported is ignored when WVA is not installed.
	wvaUnsupported := makeLLM(nil, []map[string]any{
		{"type": "Ready", "status": "True"},
		{"type": "ScalingReady", "status": "False", "reason": "WVAUnsupported"},
		{"type": "PrefillScalingReady", "status": "False", "reason": "WVAUnsupported"},
	})
	if got := run(wvaUnsupported); len(got) != 0 {
		t.Fatalf("expected WVAUnsupported scaling conditions to be ignored, got %+v", got)
	}
}

func TestKServeInferenceServiceObservedGenerationNotTransient(t *testing.T) {
	u := rolloutWithConditions([]map[string]any{
		{"type": "Ready", "status": "False", "reason": "RevisionFailed", "message": "container exited"},
	})
	u.SetAPIVersion("serving.kserve.io/v1beta1")
	u.SetKind("InferenceService")
	u.SetName("llama-3")
	u.SetNamespace("ml")
	u.SetGeneration(5)
	_ = unstructured.SetNestedField(u.Object, int64(2), "status", "observedGeneration")

	gvr := schema.GroupVersionResource{Group: "serving.kserve.io", Version: "v1beta1", Resource: "inferenceservices"}
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "InferenceService"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	got := Compose(p, Filters{Namespaces: []string{"ml"}})
	if len(got) != 1 || got[0].Reason != "Ready: RevisionFailed" {
		t.Fatalf("InferenceService with observedGeneration < generation must still emit Issue, got %+v", got)
	}
}

func TestExternalSecretRefreshOverdue(t *testing.T) {
	last := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	gvr := schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	ready := map[string]any{"type": "Ready", "status": "True", "reason": "SecretSynced"}
	u := rolloutWithConditions([]map[string]any{ready})
	u.SetName("checkout")
	u.SetNamespace("store")
	u.SetGeneration(2)
	u.SetKind("ExternalSecret")
	u.SetAPIVersion("external-secrets.io/v1")
	u.Object["spec"] = map[string]any{"refreshInterval": "1h", "target": map[string]any{"creationPolicy": "CreateOrMerge"}}
	status := u.Object["status"].(map[string]any)
	status["refreshTime"] = last.Format(time.RFC3339)
	status["syncedResourceVersion"] = "2-abc"
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
		kinds:      map[schema.GroupVersionResource]string{gvr: "ExternalSecret"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true},
	}
	f := Filters{Grouped: true, Kinds: []string{"ExternalSecret"}, Namespaces: []string{"store"}}
	got := Compose(p, f)
	if len(got) != 1 || got[0].Category != "secret_refresh_overdue" || got[0].Severity != SeverityWarning {
		t.Fatalf("want one overdue warning despite Ready=True, got %+v", got)
	}
	i := got[0]
	if !i.FirstSeen.Equal(last.Add(2*time.Hour)) || i.IssueTiming != "" || i.MessageSource != issuesapi.MessageSourceRadar ||
		!strings.Contains(i.Cause, last.Format(time.RFC3339)) || !strings.Contains(i.Cause, "1h") || i.Action == "" {
		t.Fatalf("wrong timing or explanation: %+v", i)
	}
	if related := RelatedIssues(p, RelatedIssueOptions{}, gvr.Group, u.GetKind(), u.GetNamespace(), u.GetName()); len(related) != 1 || related[0].ID != i.ID {
		t.Fatalf("lost resource issue: %+v", related)
	}
	if denied := RelatedIssuesFrom(got, got, RelatedIssueOptions{CanReadSubject: func(Ref) bool { return false }}, gvr.Group, u.GetKind(), u.GetNamespace(), u.GetName()); len(denied) != 0 {
		t.Fatalf("denied subject leaked: %+v", denied)
	}
	if hidden := Compose(strimziScopedProvider{p}, Filters{Namespaces: []string{"other"}}); len(hidden) != 0 {
		t.Fatalf("namespace filter ignored: %+v", hidden)
	}
	for _, tc := range []struct {
		group, version, kind string
		want                 int
	}{
		{gvr.Group, "v1beta1", "ExternalSecret", 1}, {"other.io", "v1", "ExternalSecret", 0}, {gvr.Group, "v1", "ClusterExternalSecret", 0}, {gvr.Group, "v1alpha1", "PushSecret", 0},
	} {
		other := schema.GroupVersionResource{Group: tc.group, Version: tc.version, Resource: gvr.Resource}
		pp := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{other: {u}}, kinds: map[schema.GroupVersionResource]string{other: tc.kind}, namespaced: map[schema.GroupVersionResource]bool{other: true}}
		if rows := Compose(pp, Filters{}); len(rows) != tc.want {
			t.Errorf("dispatch %v: %+v", tc, rows)
		}
	}
	if !lessIssue(Issue{Severity: SeverityWarning, Source: SourceProblem}, i) {
		t.Error("a wave of late refreshes would crowd out other warnings")
	}
	status["conditions"] = []any{ready, map[string]any{"type": "Degraded", "status": "True", "reason": "Unavailable"}}
	if failed := Compose(p, f); len(failed) != 1 || failed[0].Reason != "Degraded: Unavailable" {
		t.Fatalf("lost other condition: %+v", failed)
	}
	status["conditions"] = []any{ready}
	ready["status"], ready["reason"] = "False", "SecretSyncedError"
	if failed := Compose(p, f); len(failed) != 1 || failed[0].Category != issuesapi.CategorySecretSyncFailed || failed[0].ID == i.ID {
		t.Fatalf("actual sync failure must stand alone: %+v", failed)
	}
	ready["status"], ready["reason"] = "True", "SecretSynced"
	status["refreshTime"] = time.Now().UTC().Format(time.RFC3339)
	if recovered := Compose(p, f); len(recovered) != 0 {
		t.Fatalf("fresh sync should clear warning: %+v", recovered)
	}
}

func TestExternalSecretRefreshSchedule(t *testing.T) {
	last := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	ready := map[string]any{"type": "Ready", "status": "True", "reason": "SecretSynced"}
	u := rolloutWithConditions([]map[string]any{ready})
	u.SetGeneration(1)
	status := u.Object["status"].(map[string]any)
	status["syncedResourceVersion"] = "1-def"
	status["refreshTime"] = last.Format(time.RFC3339)
	for _, tc := range []struct {
		interval  string
		threshold time.Duration
	}{
		{"", 2 * time.Hour},
		{"1m", 6 * time.Minute},
		{"0.5s", 5*time.Minute + 500*time.Millisecond},
		{"1h30m", 3 * time.Hour},
		{"720h", 60 * 24 * time.Hour},
	} {
		spec := map[string]any{}
		if tc.interval != "" {
			spec["refreshInterval"] = tc.interval
			spec["refreshPolicy"] = "Periodic"
		}
		u.Object["spec"] = spec
		at := last.Add(tc.threshold)
		if _, ok := externalSecretRefreshIssue(u, at); ok {
			t.Errorf("early at %v for %q", at, tc.interval)
		}
		now := at.Add(time.Nanosecond)
		if i, ok := externalSecretRefreshIssue(u, now); !ok || !i.FirstSeen.Equal(at) || !i.LastSeen.Equal(now) {
			t.Errorf("missing or mistimed after %v for %q: %+v", at, tc.interval, i)
		}
	}
	u.Object["spec"] = map[string]any{"refreshInterval": "1m"}
	now := last.Add(24 * time.Hour)
	for _, tc := range []struct {
		path  string
		value any
	}{
		{"spec.refreshPolicy", "OnChange"}, {"spec.refreshPolicy", "CreatedOnce"}, {"spec.refreshPolicy", "Other"},
		{"spec.refreshPolicy", false}, {"spec.refreshInterval", 0.5}, {"spec.refreshInterval", ""}, {"spec.refreshInterval", "bad"},
		{"spec.refreshInterval", "0s"}, {"spec.refreshInterval", "-1h"}, {"spec.refreshInterval", "2000000h"},
		{"spec.syncWindows", map[string]any{"windows": []any{map[string]any{"kind": "deny"}}}},
		{"spec.target.creationPolicy", "Other"}, {"spec.target.creationPolicy", true},
		{"spec.target.immutable", true}, {"spec.target.creationPolicy", "None"}, {"spec.suspend", true},
		{"metadata.deletionTimestamp", last.Format(time.RFC3339)}, {"metadata.generation", int64(2)},
		{"metadata.generation", int64(10)}, {"status.syncedResourceVersion", ""}, {"status.syncedResourceVersion", "1-"},
		{"status.refreshTime", "0001-01-01T00:00:00Z"}, {"status.refreshTime", nil}, {"status.refreshTime", "bad"},
		{"status.refreshTime", now.Add(time.Second).Format(time.RFC3339)},
		{"metadata.creationTimestamp", now.Format(time.RFC3339)},
	} {
		obj := u.DeepCopy()
		if err := unstructured.SetNestedField(obj.Object, tc.value, strings.Split(tc.path, ".")...); err != nil {
			t.Fatal(err)
		}
		if _, ok := externalSecretRefreshIssue(obj, now); ok {
			t.Errorf("warned for %s=%v", tc.path, tc.value)
		}
	}
	for _, reason := range []string{"SecretDeleted", "SecretMissing", "ResourceSynced", ""} {
		ready["reason"] = reason
		if _, ok := externalSecretRefreshIssue(u, now); ok {
			t.Errorf("warned for reason %q", reason)
		}
	}
}
