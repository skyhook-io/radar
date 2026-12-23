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
