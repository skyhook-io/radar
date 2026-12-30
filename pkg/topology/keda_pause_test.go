package topology

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/health"
)

func TestKEDAScalerTopologyContract(t *testing.T) {
	raw, err := os.ReadFile("../health/testdata/keda.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Level  health.Level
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
			if tc.Level == "" {
				// An idle scaler is neutral too, without being paused.
				if got == StatusNeutral && tc.Name != "idle" {
					t.Fatal("status is neutral without a pause")
				}
				return
			}
			if want := healthLevelToStatus(tc.Level); got != want {
				t.Fatalf("status = %s, want %s", got, want)
			}
		})
	}
}
