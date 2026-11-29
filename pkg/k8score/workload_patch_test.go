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
}
