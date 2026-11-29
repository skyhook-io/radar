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

	// 2. Atomic JSON Patch field test (present scalar field).
	pt, body, err = BuildScalarFieldPatch(&ScalarPatchPrecondition{
		UID:            "uid-1",
		HasFieldTest:   true,
		FieldTestPath:  "/spec/replicas",
		FieldTestValue: int64(2),
	}, int64(5), ScalePatchPath()...)
	if err != nil {
		t.Fatalf("field test patch error: %v", err)
	}
	if pt != types.JSONPatchType {
		t.Fatalf("patch type = %q, want json patch", pt)
	}
	var ops []map[string]any
	if err := json.Unmarshal(body, &ops); err != nil {
		t.Fatalf("unmarshal json patch: %v", err)
	}
	if len(ops) != 3 || ops[0]["op"] != "test" || ops[0]["path"] != "/metadata/uid" || ops[1]["op"] != "test" || ops[1]["path"] != "/spec/replicas" || ops[2]["op"] != "replace" {
		t.Fatalf("unexpected ops: %+v", ops)
	}

	// 3. UID + RV merge patch (absent/defaulted field or Deployment pause).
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
}
