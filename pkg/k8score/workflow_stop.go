package k8score

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// Argo Workflows spec.shutdown strategy values.
const (
	WorkflowShutdownStop      = "Stop"
	WorkflowShutdownTerminate = "Terminate"
)

// WorkflowShutdownPatchPath returns the canonical field path for Argo Workflow shutdown.
func WorkflowShutdownPatchPath() []string { return []string{"spec", "shutdown"} }

// IsWorkflowTerminal reports whether an Argo Workflow has reached a terminal status.phase.
func IsWorkflowTerminal(workflow map[string]any) bool {
	phase, _, _ := unstructured.NestedString(workflow, "status", "phase")
	return phase == "Succeeded" || phase == "Failed" || phase == "Error"
}
