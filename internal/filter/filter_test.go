package filter

import (
	"strings"
	"testing"
)

func TestCompileObjectFilter_Simple(t *testing.T) {
	f, err := CompileObjectFilter(`kind == "Pod"`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := f.Match(map[string]any{"kind": "Pod"})
	if err != nil || !ok {
		t.Fatalf("expected match, got ok=%v err=%v", ok, err)
	}
	ok, _ = f.Match(map[string]any{"kind": "Service"})
	if ok {
		t.Fatal("expected no match")
	}
}

func TestCompileObjectFilter_BoolCombinators(t *testing.T) {
	f, err := CompileObjectFilter(`kind == "Pod" && metadata.namespace.startsWith("prod-")`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, _ := f.Match(map[string]any{
		"kind":     "Pod",
		"metadata": map[string]any{"namespace": "prod-east"},
	})
	if !ok {
		t.Fatal("expected match")
	}
	ok, _ = f.Match(map[string]any{
		"kind":     "Pod",
		"metadata": map[string]any{"namespace": "dev"},
	})
	if ok {
		t.Fatal("expected no match")
	}
}

func TestCompileObjectFilter_LabelMap(t *testing.T) {
	f, err := CompileObjectFilter(`labels["app"] == "cart"`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, _ := f.Match(map[string]any{"labels": map[string]string{"app": "cart"}})
	if !ok {
		t.Fatal("expected match")
	}
}

func TestCompileObjectFilter_HasGuard(t *testing.T) {
	// Optional-field access: agent must use has() before drilling into
	// a missing path. CEL's protection against the LLM mistake of
	// reaching into a nil field.
	f, err := CompileObjectFilter(`has(status.readyReplicas) && status.readyReplicas == 0`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, _ := f.Match(map[string]any{
		"status": map[string]any{"readyReplicas": int64(0)},
	})
	if !ok {
		t.Fatal("expected match")
	}
	// Missing field — has() short-circuits, no error.
	ok, errEval := f.Match(map[string]any{"status": map[string]any{}})
	if ok || errEval != nil {
		t.Fatalf("expected no-match no-error, got ok=%v err=%v", ok, errEval)
	}
}

func TestCompileObjectFilter_NumericComparison(t *testing.T) {
	f, err := CompileObjectFilter(`spec.replicas > 3`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, _ := f.Match(map[string]any{"spec": map[string]any{"replicas": int64(5)}})
	if !ok {
		t.Fatal("expected match")
	}
	ok, _ = f.Match(map[string]any{"spec": map[string]any{"replicas": int64(2)}})
	if ok {
		t.Fatal("expected no match")
	}
}

func TestCompileObjectFilter_ParseError(t *testing.T) {
	_, err := CompileObjectFilter(`kind == ` /* dangling */)
	if err == nil {
		t.Fatal("expected parse error")
	}
	// cel-go emits position-tagged diagnostics like
	// "ERROR: <input>:1:9: Syntax error: ...". Assert on the marker
	// substring directly — the agent reads this verbatim to fix the
	// expression, so losing the position info is a real regression.
	msg := err.Error()
	if !strings.Contains(msg, "Syntax") {
		t.Errorf("expected cel diagnostic containing 'Syntax', got %q", msg)
	}
	if !strings.Contains(msg, ":1:") {
		t.Errorf("expected diagnostic to include position '<input>:1:N:', got %q", msg)
	}
}

func TestCompileObjectFilter_NonBool(t *testing.T) {
	// Filters must return bool — non-bool is rejected at compile time
	// so the agent doesn't waste a fan-out cycle.
	_, err := CompileObjectFilter(`kind`)
	if err == nil {
		t.Fatal("expected non-bool to be rejected at compile time")
	}
}

func TestCompileIssueFilter_SeverityCount(t *testing.T) {
	f, err := CompileIssueFilter(`severity == "critical" && count > 5`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, _ := f.Match(map[string]any{
		"severity": "critical",
		"count":    int64(10),
	})
	if !ok {
		t.Fatal("expected match")
	}
	ok, _ = f.Match(map[string]any{
		"severity": "warning",
		"count":    int64(10),
	})
	if ok {
		t.Fatal("expected no match")
	}
}

func TestCompileIssueFilter_ResourceCreationFallback(t *testing.T) {
	f, err := CompileIssueFilter(`first_seen == 0 && resource_created_at < 1800000000`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := f.Match(map[string]any{"first_seen": int64(0), "resource_created_at": int64(1700000000)})
	if err != nil || !ok {
		t.Fatalf("expected match, ok=%v err=%v", ok, err)
	}
}

func TestCompileIssueFilter_ExactOnsetCoverage(t *testing.T) {
	f, err := CompileIssueFilter(`first_seen != 0 && !onset_unknown && onset_coverage_unknown == 0`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := f.Match(map[string]any{"first_seen": int64(1700000000), "onset_unknown": false, "onset_coverage_unknown": int64(0)})
	if err != nil || !ok {
		t.Fatalf("expected exact-onset match, ok=%v err=%v", ok, err)
	}
}

func TestCompileIssueFilter_OnsetExpressionsRemainCELCompatible(t *testing.T) {
	for _, expr := range []string{
		`first_seen < int(timestamp("2026-05-01T00:00:00Z"))`,
		`first_seen > int(timestamp("2026-05-01T00:00:00Z"))`,
		`first_seen != 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z"))`,
		`!onset_unknown && first_seen < int(timestamp("2026-05-01T00:00:00Z"))`,
		`onset_coverage_unknown == 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z"))`,
		`first_seen == 0 || (first_seen != 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z")))`,
		`severity == "critical" || (first_seen != 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z")))`,
		`first_seen != 0 ? first_seen < int(timestamp("2026-05-01T00:00:00Z")) : false`,
		`!(first_seen != 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z")))`,
	} {
		if _, err := CompileIssueFilter(expr); err != nil {
			t.Errorf("CompileIssueFilter(%q): %v", expr, err)
		}
	}
}

// TestCompileIssueFilter_StuckAndRetryCount pins that the GitOps operation
// signals are CEL-filterable for agents (e.g. find stuck, high-retry failures).
// stuck is a bool — exercises the BindingBool env type.
func TestCompileIssueFilter_StuckAndRetryCount(t *testing.T) {
	f, err := CompileIssueFilter(`stuck && operation_retry_count >= 5`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := f.Match(map[string]any{"stuck": true, "operation_retry_count": int64(5)})
	if err != nil || !ok {
		t.Fatalf("expected match, ok=%v err=%v", ok, err)
	}
	ok, _ = f.Match(map[string]any{"stuck": false, "operation_retry_count": int64(9)})
	if ok {
		t.Fatal("expected no match when not stuck")
	}
}

func TestCompileIssueFilter_DiagnosisFields(t *testing.T) {
	f, err := CompileIssueFilter(`remediation_kind == "create-namespace" && remediation_target == "demo" && cause.contains("namespace") && action == ""`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := f.Match(map[string]any{
		"remediation_kind":   "create-namespace",
		"remediation_target": "demo",
		"cause":              "The destination namespace does not exist.",
		"action":             "",
	})
	if err != nil || !ok {
		t.Fatalf("expected match, ok=%v err=%v", ok, err)
	}
	ok, _ = f.Match(map[string]any{
		"remediation_kind":   "",
		"remediation_target": "",
		"cause":              "The destination namespace does not exist.",
		"action":             "",
	})
	if ok {
		t.Fatal("expected no match without structured remediation")
	}
}

func TestCachedObjectFilter_HitsCache(t *testing.T) {
	expr := `kind == "Service"`
	f1, err := CachedObjectFilter(expr)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := CachedObjectFilter(expr)
	if err != nil {
		t.Fatal(err)
	}
	if f1 != f2 {
		t.Fatal("expected same instance from cache")
	}
}

func TestCachedFilters_EmptyExpressionReturnsNil(t *testing.T) {
	if f, err := CachedObjectFilter(""); f != nil || err != nil {
		t.Fatalf("empty obj: f=%v err=%v", f, err)
	}
	if f, err := CachedIssueFilter(""); f != nil || err != nil {
		t.Fatalf("empty issue: f=%v err=%v", f, err)
	}
}

func TestFilter_ReferencesType(t *testing.T) {
	var nilFilter *Filter
	if nilFilter.ReferencesType() {
		t.Fatal("nil Filter must not report ReferencesType")
	}

	cases := []struct {
		expr string
		want bool
	}{
		{`apiVersion.startsWith("chaos-mesh.org")`, true},
		{`kind == "NetworkChaos"`, true},
		{`object.apiVersion.startsWith("argoproj.io")`, true},
		{`object.kind == "Application"`, true},
		{`object["apiVersion"] == "v1"`, true},
		{`object["kind"] == "Pod"`, true},
		{`has(object.apiVersion)`, true},
		{`metadata.name == "apiVersion"`, false},
		{`metadata.name == "kind"`, false},
		{`has(labels.kind) && labels["kind"] == "web"`, false},
		{`has(spec.template) && has(spec.template.kind)`, false},
		{`status.phase == "Running"`, false},
		{`[1].exists(kind, kind == 1)`, false},
		{`[{"kind":"Pod"}].exists(object, object.kind == "Pod")`, false},
		{`[1].exists(kind, .kind == "Pod")`, true},
		{`[{"kind":"Pod"}].exists(object, .object.kind == "Pod")`, true},
		{`[1].exists(apiVersion, .apiVersion.startsWith("chaos-mesh.org"))`, true},
	}

	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			f, err := CompileObjectFilter(tc.expr)
			if err != nil {
				t.Fatalf("compile %q: %v", tc.expr, err)
			}
			if got := f.ReferencesType(); got != tc.want {
				t.Fatalf("ReferencesType(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}
}

// An age filter compares first_seen (unix seconds) with int(timestamp(...)).
// timestamp(...).getSeconds() is the seconds field (0-59), so a filter written
// with it compiles and silently matches nothing; this pins the semantics the
// issues tool's documented example relies on.
func TestCompileIssueFilter_DateComparisonUsesEpochSeconds(t *testing.T) {
	before := int64(1774000000) // 2026-03-20, before 2026-05-01
	after := int64(1793527200)  // 2026-11-01
	f, err := CompileIssueFilter(`first_seen != 0 && onset_coverage_unknown == 0 && first_seen < int(timestamp("2026-05-01T00:00:00Z"))`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for seen, want := range map[int64]bool{before: true, after: false, 0: false} {
		ok, err := f.Match(map[string]any{"first_seen": seen, "onset_coverage_unknown": int64(0)})
		if err != nil || ok != want {
			t.Errorf("first_seen=%d: match=%v err=%v, want %v", seen, ok, err, want)
		}
	}
	broken, err := CompileIssueFilter(`first_seen < timestamp("2026-05-01T00:00:00Z").getSeconds()`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ok, err := broken.Match(map[string]any{"first_seen": before})
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	if ok {
		t.Fatal("getSeconds() now yields epoch seconds; revisit the issues filter guidance")
	}
}
