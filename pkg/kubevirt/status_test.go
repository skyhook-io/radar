package kubevirt

import (
	"encoding/json"
	"os"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/health"
)

type statusCase struct {
	Name   string         `json:"name"`
	Want   string         `json:"want"`
	Level  health.Level   `json:"level"`
	Reason string         `json:"reason"`
	Object map[string]any `json:"object"`
}

func TestStatusFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ VMs, VMIs []statusCase }
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for kind, set := range map[string]struct {
		cases []statusCase
		read  func(*unstructured.Unstructured) Status
	}{"VM": {file.VMs, VirtualMachine}, "VMI": {file.VMIs, VirtualMachineInstance}} {
		if len(set.cases) == 0 {
			t.Fatalf("no %s cases", kind)
		}
		for _, c := range set.cases {
			t.Run(kind+"/"+c.Name, func(t *testing.T) {
				// Whole numbers decode as float64 here and as int64 from the API.
				if f, ok, _ := unstructured.NestedFloat64(c.Object, "status", "startFailure", "consecutiveFailCount"); ok {
					_ = unstructured.SetNestedField(c.Object, int64(f), "status", "startFailure", "consecutiveFailCount")
				}
				got := set.read(&unstructured.Unstructured{Object: c.Object})
				if got.Text != c.Want || got.Level != c.Level || got.Reason != c.Reason {
					t.Fatalf("got %q %q %q, want %q %q %q", got.Text, got.Level, got.Reason, c.Want, c.Level, c.Reason)
				}
				if got.Failing() != (got.Reason != "") {
					t.Errorf("a failing status needs a reason and an intentional one has none: %+v", got)
				}
				if got.Failing() && got.Message == "" {
					t.Errorf("no message for %+v", got)
				}
			})
		}
	}
}

// The cause is only on the VM while an attempt is running.
func TestStartFailureKeepsItsCause(t *testing.T) {
	vm := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{
		"printableStatus": "Starting",
		"startFailure":    map[string]any{"consecutiveFailCount": int64(3)},
		"conditions":      []any{map[string]any{"type": "Synchronized", "status": "False", "reason": "Synchronizing with the Domain failed.", "message": "no such CPU"}},
	}}}
	want := "The guest failed to start 3 times in a row; KubeVirt keeps retrying"
	if s := VirtualMachine(vm); s.Reason != "CrashLoopBackOff" || s.Message != want+". Last error: no such CPU" {
		t.Errorf("got %+v", s)
	}
	unstructured.RemoveNestedField(vm.Object, "status", "conditions")
	if s := VirtualMachine(vm); s.Reason != "CrashLoopBackOff" || s.Message != want {
		t.Errorf("got %+v", s)
	}
}

func TestRunStrategy(t *testing.T) {
	for _, c := range []struct {
		spec map[string]any
		want string
	}{
		{map[string]any{"runStrategy": "RerunOnFailure"}, "RerunOnFailure"},
		{map[string]any{"running": true}, "Always"},
		{map[string]any{"running": false}, "Halted"},
		{map[string]any{}, ""},
	} {
		if got := RunStrategy(&unstructured.Unstructured{Object: map[string]any{"spec": c.spec}}); got != c.want {
			t.Errorf("%v: got %q, want %q", c.spec, got, c.want)
		}
	}
}
