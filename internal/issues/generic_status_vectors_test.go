package issues

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestGenericStatusVectorsRaiseMatchingIssues(t *testing.T) {
	raw, err := os.ReadFile("../../pkg/conditions/testdata/generic_status.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name   string
			Spec   map[string]any
			Status map[string]any
			Issue  string
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	gvr := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "example.test/v1", "kind": "Widget",
				"metadata": map[string]any{"name": "w", "namespace": "test"},
				"status":   tc.Status,
			}}
			if tc.Spec != nil {
				u.Object["spec"] = tc.Spec
			}
			p := &fakeProvider{
				dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{gvr: {u}},
				kinds:      map[schema.GroupVersionResource]string{gvr: "Widget"},
				namespaced: map[schema.GroupVersionResource]bool{gvr: true},
			}
			reason := ""
			if got := Compose(p, Filters{}); len(got) > 1 {
				t.Fatalf("got %d issues: %+v", len(got), got)
			} else if len(got) == 1 {
				reason = got[0].Reason
			}
			if reason != tc.Issue {
				t.Errorf("issue = %q, want %q", reason, tc.Issue)
			}
		})
	}
}
