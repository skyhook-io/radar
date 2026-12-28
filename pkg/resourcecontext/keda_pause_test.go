package resourcecontext

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKEDAScalerAgentHealthContract(t *testing.T) {
	raw, err := os.ReadFile("../health/testdata/keda.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Level  string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := unstructuredHealth(&tc.Object)
			if tc.Level == "" && got == "neutral" || tc.Level != "" && got != tc.Level {
				t.Fatalf("health = %q, want %q", got, tc.Level)
			}
		})
	}
}
