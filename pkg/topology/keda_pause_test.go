package topology

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKEDAPauseTopologyContract(t *testing.T) {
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
			extract := extractKedaScaledObjectStatus
			if tc.Object.GetKind() == "ScaledJob" {
				extract = extractKedaScaledJobStatus
			}
			got := extract(tc.Object)
			// An idle scaler is neutral too, without being paused.
			if want := tc.Text != "" || tc.Name == "idle"; (got == StatusNeutral) != want {
				t.Fatalf("status = %s, want neutral = %v", got, want)
			}
		})
	}
}
