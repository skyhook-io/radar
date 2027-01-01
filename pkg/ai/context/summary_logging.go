package context

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/logging"
)

func isLoggingOutput(obj *unstructured.Unstructured) bool {
	kind := obj.GetKind()
	return obj.GroupVersionKind().Group == logging.Group && (kind == "Output" || kind == "ClusterOutput")
}

// summarizeLoggingOutput names the output type only: the rest of an output
// block (hosts, tenants, token files, inline secrets) stays out of list summaries.
func summarizeLoggingOutput(obj *unstructured.Unstructured) *ResourceSummary {
	out := logging.OutputFrom(obj)
	s := &ResourceSummary{Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(), Age: age(obj.GetCreationTimestamp().Time), Type: out.Type, Status: "Not reported"}
	switch {
	case out.ProblemsCount > 0 || len(out.Problems) > 0:
		s.Status = fmt.Sprintf("%d problems", max(out.ProblemsCount, len(out.Problems)))
	case out.Active != nil && *out.Active:
		s.Status = "Active"
	case out.Active != nil:
		s.Status = "Inactive"
	}
	return s
}
