package k8score

// Argo Workflows spec.shutdown strategy values.
const (
	WorkflowShutdownStop      = "Stop"
	WorkflowShutdownTerminate = "Terminate"
)

// WorkflowShutdownPatchPath returns the canonical field path for Argo Workflow shutdown.
func WorkflowShutdownPatchPath() []string { return []string{"spec", "shutdown"} }
