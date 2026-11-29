package resourceactions

// Well-known preview fact keys emitted in PreviewResponse.Facts.
const (
	FactAutoscaler = "autoscaler"
	FactGitOps     = "gitops"
)

// FactControllerRef is the minimal identity of a controller or ancestor
// referenced by a preview fact.
type FactControllerRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// AutoscalerFactValue is the wire value of the "autoscaler" preview fact when
// one or more autoscaler controllers manage spec.replicas on the scale target.
type AutoscalerFactValue struct {
	Controllers []FactControllerRef `json:"controllers"`
}

// GitOpsFactController identifies one GitOps controller managing a workload
// together with only the reconcile policy flags that are known for it.
type GitOpsFactController struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Tool      string `json:"tool,omitempty"`
	Auto      *bool  `json:"auto,omitempty"`
	SelfHeal  *bool  `json:"selfHeal,omitempty"`
	Prune     *bool  `json:"prune,omitempty"`
	Suspended *bool  `json:"suspended,omitempty"`
}

// GitOpsFactValue is the wire value of the "gitops" preview fact when GitOps
// management evidence was resolved for a workload target.
type GitOpsFactValue struct {
	Evidence    string                 `json:"evidence,omitempty"`
	Controllers []GitOpsFactController `json:"controllers"`
	Via         *FactControllerRef     `json:"via,omitempty"`
}
