package k8score

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestBuildScalarFieldPatchModes(t *testing.T) {
	// 1. Legacy unconditional merge patch (pre == nil).
	pt, body, err := BuildScalarFieldPatch(nil, int64(4), ScalePatchPath()...)
	if err != nil {
		t.Fatalf("unconditional patch error: %v", err)
	}
	if pt != types.MergePatchType {
		t.Fatalf("patch type = %q, want merge patch", pt)
	}
	if string(body) != `{"spec":{"replicas":4}}` {
		t.Fatalf("body = %s", body)
	}

	// 2. Preconditioned UID + RV merge patch.
	pt, body, err = BuildScalarFieldPatch(&ScalarPatchPrecondition{
		UID:             "uid-1",
		ResourceVersion: "42",
	}, true, DeploymentPausedPatchPath()...)
	if err != nil {
		t.Fatalf("rv merge patch error: %v", err)
	}
	if pt != types.MergePatchType {
		t.Fatalf("patch type = %q, want merge patch", pt)
	}
	var merge map[string]any
	if err := json.Unmarshal(body, &merge); err != nil {
		t.Fatalf("unmarshal merge patch: %v", err)
	}
	meta := merge["metadata"].(map[string]any)
	if meta["uid"] != "uid-1" || meta["resourceVersion"] != "42" {
		t.Fatalf("metadata = %+v", meta)
	}
	spec := merge["spec"].(map[string]any)
	if spec["paused"] != true {
		t.Fatalf("spec = %+v", spec)
	}

	// 3. Incomplete preconditions are rejected.
	for _, bad := range []*ScalarPatchPrecondition{
		{UID: "uid-1"},
		{ResourceVersion: "42"},
	} {
		if _, _, err := BuildScalarFieldPatch(bad, int64(3), ScalePatchPath()...); err == nil {
			t.Fatalf("expected error for incomplete precondition %+v", bad)
		}
	}

	// 4. Node unschedulable path + reviewed merge patch (true/false) + legacy strategic merge patch (true/null).
	if ptr := JSONPointer(NodeUnschedulablePatchPath()...); ptr != "/spec/unschedulable" {
		t.Fatalf("NodeUnschedulablePatchPath pointer = %q, want /spec/unschedulable", ptr)
	}
	for _, wantVal := range []bool{true, false} {
		pt, body, err = BuildScalarFieldPatch(&ScalarPatchPrecondition{
			UID:             "node-uid-1",
			ResourceVersion: "7",
		}, wantVal, NodeUnschedulablePatchPath()...)
		if err != nil || pt != types.MergePatchType {
			t.Fatalf("BuildScalarFieldPatch(node, %v) = (%q, %s, %v)", wantVal, pt, body, err)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("unmarshal node merge patch: %v", err)
		}
		meta := m["metadata"].(map[string]any)
		spec := m["spec"].(map[string]any)
		if meta["uid"] != "node-uid-1" || meta["resourceVersion"] != "7" || spec["unschedulable"] != wantVal {
			t.Fatalf("node merge patch = %s, want uid/rv + unschedulable=%v", body, wantVal)
		}
	}
	pt, body, err = buildScalarFieldPatch(types.StrategicMergePatchType, nil, true, NodeUnschedulablePatchPath()...)
	if err != nil || pt != types.StrategicMergePatchType || string(body) != `{"spec":{"unschedulable":true}}` {
		t.Fatalf("strategic cordon patch = (%q, %s, %v)", pt, body, err)
	}
	pt, body, err = buildScalarFieldPatch(types.StrategicMergePatchType, nil, nil, NodeUnschedulablePatchPath()...)
	if err != nil || pt != types.StrategicMergePatchType || string(body) != `{"spec":{"unschedulable":null}}` {
		t.Fatalf("strategic uncordon patch = (%q, %s, %v)", pt, body, err)
	}
}
