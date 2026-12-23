package context

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestGenericStatusVectorsSummarizeTheSameState(t *testing.T) {
	raw, err := os.ReadFile("../../conditions/testdata/generic_status.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name         string
			Spec         map[string]any
			Status       map[string]any
			Summary      string
			SummaryIssue string
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "example.test/v1", "kind": "Widget",
				"metadata": map[string]any{"name": "w"}, "status": tc.Status,
			}}
			if tc.Spec != nil {
				u.Object["spec"] = tc.Spec
			}
			if got := summarizeGenericCRD(u, ""); got.Status != tc.Summary || got.Issue != tc.SummaryIssue {
				t.Errorf("status = %q, issue = %q, want %q and %q", got.Status, got.Issue, tc.Summary, tc.SummaryIssue)
			}
		})
	}
}

func TestGenericSummaryReadsV1Beta2Readiness(t *testing.T) {
	ready := func(status, reason string) []any {
		return []any{map[string]any{"type": "Ready", "status": status, "reason": reason}}
	}
	for name, tc := range map[string]struct {
		status map[string]any
		want   string
	}{
		"nested failure beside a stale top-level success": {map[string]any{"conditions": ready("True", ""), "v1beta2": map[string]any{"conditions": ready("False", "NodeLost")}}, "NodeLost"},
		"nested success alone":                            {map[string]any{"v1beta2": map[string]any{"conditions": ready("True", "")}}, "Ready"},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.test/v1", "kind": "Widget", "metadata": map[string]any{"name": "w"}, "status": tc.status}}
		if got := MinifyUnstructured(u, LevelSummary).(*ResourceSummary); got.Status != tc.want || got.Issue != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
