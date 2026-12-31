package insights

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestBuildIssuesFluxHelmReleaseDrift(t *testing.T) {
	const message = "Cluster state of release apps/web.v3 has drifted from the desired state:\nService/apps/web removed"
	cond := func(typ, status string, generation int64) map[string]any {
		c := map[string]any{"type": typ, "status": status, "reason": typ + status, "message": message}
		if generation > 0 {
			c["observedGeneration"] = generation
		}
		return c
	}
	for _, tc := range []struct {
		name       string
		spec       map[string]any
		conditions []any
		action     string // empty: no issue
	}{
		{"warn", map[string]any{"driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 1)}, "Flux only reports"},
		{"enabled", map[string]any{"driftDetection": map[string]any{"mode": "enabled"}}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 1)}, "Flux is set to correct"},
		{"suspended, which moves metadata.generation on", map[string]any{"suspend": true, "driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 1)}, "until you resume it"},
		{"no generation recorded", map[string]any{"driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 0)}, "Flux only reports"},
		{"no drift", map[string]any{"driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Ready", "True", 1), cond("Drifted", "False", 1)}, ""},
		{"detection disabled since", map[string]any{"driftDetection": map[string]any{"mode": "disabled"}}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 1)}, ""},
		{"detection removed since", map[string]any{}, []any{cond("Ready", "True", 1), cond("Drifted", "True", 1)}, ""},
		{"a later upgrade failed before the check", map[string]any{"driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Released", "False", 1), cond("Ready", "False", 1), cond("Drifted", "True", 1)}, ""},
		{"a correction keeps failing", map[string]any{"driftDetection": map[string]any{"mode": "enabled"}}, []any{cond("Ready", "Unknown", 1), cond("Drifted", "True", 1)}, "Flux is set to correct"},
		{"a newer spec is being released", map[string]any{"driftDetection": map[string]any{"mode": "warn"}}, []any{cond("Ready", "Unknown", 2), cond("Drifted", "True", 1)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2",
				"kind":       "HelmRelease",
				"metadata":   map[string]any{"namespace": "apps", "name": "web", "generation": int64(2)},
				"spec":       tc.spec,
				"status":     map[string]any{"conditions": tc.conditions},
			}}
			issues := buildIssues(root, nil, "fluxcd", nil)
			var drift []Issue
			for _, issue := range issues {
				if issue.Reason == "DriftDetected" {
					drift = append(drift, issue)
				}
			}
			if tc.action == "" {
				if len(drift) != 0 {
					t.Fatalf("want no drift issue, got %+v", drift)
				}
				return
			}
			if len(drift) != 1 {
				t.Fatalf("want one drift issue, got %+v", issues)
			}
			severity := SeverityWarning
			if tc.spec["suspend"] == true {
				severity = SeverityInfo
			}
			got := drift[0]
			if got.Severity != severity || got.Message != message || !strings.Contains(got.Action, tc.action) {
				t.Fatalf("unexpected issue %+v", got)
			}
		})
	}
}
