package context

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	policyReportGroup = "wgpolicyk8s.io"
	openReportsGroup  = "openreports.io"
)

func isPolicyReportKind(group, kind string) bool {
	return (group == policyReportGroup && (kind == "PolicyReport" || kind == "ClusterPolicyReport")) ||
		(group == openReportsGroup && (kind == "Report" || kind == "ClusterReport"))
}

// summarizePolicyReport summarizes a PolicyReport / ClusterPolicyReport
// (wgpolicyk8s.io) or Report / ClusterReport (openreports.io). Like Trivy
// reports, these CRDs have no spec or status: their finding totals live under
// top-level `summary`, and single-subject reports name their target under
// top-level `scope`.
func summarizePolicyReport(obj *unstructured.Unstructured) *ResourceSummary {
	// Read top-level fields in place: NestedMap deep-copies and a report may
	// hold hundreds of results this summary never inspects.
	s := &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
		Target:    policyReportScope(obj),
		Status:    policyReportCounts(obj.Object["summary"]),
	}
	if src, _ := obj.Object["source"].(string); src != "" {
		s.Type = src
	}
	return s
}

func policyReportScope(obj *unstructured.Unstructured) string {
	scope, _ := obj.Object["scope"].(map[string]any)
	if len(scope) == 0 {
		return ""
	}
	kind, _ := scope["kind"].(string)
	name, _ := scope["name"].(string)
	if kind == "" || name == "" {
		return ""
	}
	ns, _ := scope["namespace"].(string)
	if ns != "" && ns != obj.GetNamespace() {
		return kind + "/" + ns + "/" + name
	}
	return kind + "/" + name
}

// policyReportCounts renders summary's non-zero counts, worst first.
func policyReportCounts(raw any) string {
	summary, _ := raw.(map[string]any)
	if len(summary) == 0 {
		return ""
	}
	var parts []string
	for _, k := range []string{"error", "fail", "warn", "pass", "skip"} {
		if n := countValue(summary[k]); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k))
		}
	}
	if len(parts) == 0 {
		return "no results"
	}
	return strings.Join(parts, ", ")
}
