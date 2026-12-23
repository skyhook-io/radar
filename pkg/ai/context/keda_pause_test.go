package context

import (
	"cmp"
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKEDAScalerSummaryContract(t *testing.T) {
	raw, err := os.ReadFile("../../health/testdata/keda.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Object   unstructured.Unstructured
		Text     string
		AIStatus string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			want := cmp.Or(tc.AIStatus, tc.Text, extractReadyCondition(&tc.Object))
			if got := summarizeUnstructured(&tc.Object).Status; got != want {
				t.Fatalf("status = %q, want %q", got, want)
			}
		})
	}
}
