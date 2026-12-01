package k8score

import (
	"encoding/json"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestWorkflowStopHelpersAndPatch(t *testing.T) {
	if got := JSONPointer(WorkflowShutdownPatchPath()...); got != "/spec/shutdown" {
		t.Fatalf("WorkflowShutdownPatchPath pointer = %q, want /spec/shutdown", got)
	}

	for _, phase := range []string{"Succeeded", "Failed", "Error"} {
		if !IsWorkflowTerminal(map[string]any{"status": map[string]any{"phase": phase}}) {
			t.Errorf("IsWorkflowTerminal(%q) = false, want true", phase)
		}
	}
	for _, wf := range []map[string]any{
		nil,
		{},
		{"status": map[string]any{"phase": ""}},
		{"status": map[string]any{"phase": "Pending"}},
		{"status": map[string]any{"phase": "Running"}},
		{"status": map[string]any{"phase": 123}},
		{"status": "bad"},
	} {
		if IsWorkflowTerminal(wf) {
			t.Errorf("IsWorkflowTerminal(%#v) = true, want false", wf)
		}
	}

	pt, body, err := BuildScalarFieldPatch(&ScalarPatchPrecondition{
		UID:             "wf-uid-1",
		ResourceVersion: "11",
	}, WorkflowShutdownStop, WorkflowShutdownPatchPath()...)
	if err != nil || pt != types.MergePatchType {
		t.Fatalf("BuildScalarFieldPatch = (%q, %s, %v)", pt, body, err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"metadata": map[string]any{"uid": "wf-uid-1", "resourceVersion": "11"},
		"spec":     map[string]any{"shutdown": WorkflowShutdownStop},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("patch = %#v, want %#v", got, want)
	}
}
