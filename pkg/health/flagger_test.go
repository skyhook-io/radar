package health

import (
	"encoding/json"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"os"
	"testing"
)

func TestFlaggerContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/flagger.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Level  Level
		Text   string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			v := FlaggerCanary(&tc.Object)
			if v.Level != tc.Level || v.Reason != tc.Text {
				t.Fatalf("got %+v, want %s/%s", v, tc.Level, tc.Text)
			}
		})
	}
}

func TestFlaggerCanaryAwaiting(t *testing.T) {
	canary := func(phase string, suspend bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
			"spec":   map[string]any{"suspend": suspend},
			"status": map[string]any{"phase": phase},
		}}
	}
	cases := []struct {
		phase   string
		suspend bool
		want    string
	}{
		{"Waiting", false, "Waiting for rollout confirmation"},
		{"WaitingPromotion", false, "Waiting for promotion"},
		{"WaitingPromotion", true, ""},
		{"Progressing", false, ""},
		{"Succeeded", false, ""},
	}
	for _, c := range cases {
		if got := FlaggerCanaryAwaiting(canary(c.phase, c.suspend)); got != c.want {
			t.Errorf("phase %s suspend %v: %q, want %q", c.phase, c.suspend, got, c.want)
		}
	}
}
