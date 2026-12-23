package resourcecontext

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKEDAPauseAgentHealthContract(t *testing.T) {
	raw, err := os.ReadFile("../health/testdata/keda.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Text   string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got, want := unstructuredHealth(&tc.Object), tc.Text != ""; (got == "neutral") != want {
				t.Fatalf("health = %q, want neutral = %v", got, want)
			}
		})
	}
}
