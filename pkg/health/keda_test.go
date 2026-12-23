package health

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKEDAScalerContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/keda.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Pause  KEDAPause
		Text   string
		Level  Level
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := KEDAPauseOf(&tc.Object); !reflect.DeepEqual(got, tc.Pause) {
				t.Fatalf("pause = %+v, want %+v", got, tc.Pause)
			}
			v, ok := KEDAScalerVerdict(&tc.Object)
			if want := (Verdict{Level: tc.Level, Reason: tc.Text}); ok != (tc.Text != "") || v != want {
				t.Fatalf("verdict = %+v, %v, want %+v", v, ok, want)
			}
		})
	}
}
