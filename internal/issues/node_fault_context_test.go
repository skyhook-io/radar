package issues

import (
	"fmt"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestNodeFaultIssueLinksReadableGPUPods(t *testing.T) {
	pods := []Ref{{Kind: "Pod", Namespace: "ml", Name: "trainer"}, {Kind: "Pod", Namespace: "other", Name: "hidden"}}
	p := &fakeProvider{problems: []k8s.Detection{{
		Kind: "Node", Name: "gpu-1", Severity: "critical", Reason: "GpuMemWatch",
		Message: "NVSentinel reports GpuMemWatch=True", Fingerprint: "node:GpuMemWatch", AffectedRefs: pods,
	}}}
	linked := func(canRead func(Ref) bool) (issuesapi.Category, []string) {
		t.Helper()
		got := Compose(p, Filters{Limit: NoLimit, Grouped: true, CanReadRelated: canRead})
		if len(got) != 1 {
			t.Fatalf("Compose = %+v", got)
		}
		var refs []string
		if ctx := got[0].DiagnosticContext; ctx != nil {
			for _, f := range ctx.Facts {
				if f.Type == factNodeFaultAcceleratorPods {
					for _, r := range f.Refs {
						refs = append(refs, r.Namespace+"/"+r.Name)
					}
				}
			}
		}
		return got[0].Category, refs
	}
	for _, tc := range []struct {
		name    string
		canRead func(Ref) bool
		want    []string
	}{
		{"no authorizer", nil, []string{"ml/trainer", "other/hidden"}},
		{"one namespace", func(r Ref) bool { return r.Namespace != "other" }, []string{"ml/trainer"}},
		{"no pods", func(r Ref) bool { return r.Kind != "Pod" }, nil},
	} {
		category, refs := linked(tc.canRead)
		if category != issuesapi.CategoryNodeFault || fmt.Sprint(refs) != fmt.Sprint(tc.want) {
			t.Errorf("%s: category %s, pods %v, want %v", tc.name, category, refs, tc.want)
		}
	}
}
