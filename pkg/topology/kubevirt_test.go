package topology

import (
	"os"
	"testing"

	"github.com/skyhook-io/radar/pkg/health"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
)

// KubeVirt sets Ready=False on every VM that is not running, so the generic
// condition reading would draw a stopped VM as failing.
func TestKubeVirtNodesUseTheSharedStatus(t *testing.T) {
	raw, err := os.ReadFile("../kubevirt/testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	type testCase struct {
		Name   string         `json:"name"`
		Level  string         `json:"level"`
		Object map[string]any `json:"object"`
	}
	var fixture struct {
		VMs  []testCase `json:"vms"`
		VMIs []testCase `json:"vmis"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for kind, cases := range map[string][]testCase{"VirtualMachine": fixture.VMs, "VirtualMachineInstance": fixture.VMIs} {
		if len(cases) == 0 {
			t.Errorf("no %s cases", kind)
		}
		for _, tc := range cases {
			u := &unstructured.Unstructured{Object: tc.Object}
			u.SetAPIVersion("kubevirt.io/v1")
			u.SetKind(kind)
			if got, want := extractGenericStatus(u), healthLevelToStatus(health.Level(tc.Level)); got != want {
				t.Errorf("%s %q: got %s, want %s", kind, tc.Name, got, want)
			}
		}
	}
}
