package audit

import "testing"

// A Knative serving.knative.dev/Service and the core Service of the same
// namespace and name must each look up only their own findings.
func TestIndexByResource_NoCrossGroupCollision(t *testing.T) {
	findings := []Finding{
		{Kind: "Service", Group: "", Namespace: "prod", Name: "api", CheckID: "core-finding"},
		{Kind: "Service", Group: "serving.knative.dev", Namespace: "prod", Name: "api", CheckID: "knative-finding"},
	}
	idx := IndexByResource(findings)

	core := idx[ResourceKey("", "Service", "prod", "api")]
	if len(core) != 1 || core[0].CheckID != "core-finding" {
		t.Errorf("core lookup: got %+v, want 1 finding with CheckID=core-finding", core)
	}
	knative := idx[ResourceKey("serving.knative.dev", "Service", "prod", "api")]
	if len(knative) != 1 || knative[0].CheckID != "knative-finding" {
		t.Errorf("knative lookup: got %+v, want 1 finding with CheckID=knative-finding", knative)
	}
}
