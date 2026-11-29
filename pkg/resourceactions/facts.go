package resourceactions

import (
	"bytes"
	"encoding/json"
	"fmt"
)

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
// Radar verified one or more readable HPA or KEDA ScaledObject controllers
// targeting spec.replicas on the scale target. A positive list reports verified
// evidence the caller can read, not a claim of sole or complete inventory.
type AutoscalerFactValue struct {
	Controllers []FactControllerRef `json:"controllers"`
}

// GitOpsFactController identifies one readable GitOps controller whose local
// status or inventory records the workload (or its controller ancestor),
// together with controller-wide sync policy settings when known. These flags
// reflect controller spec settings, not per-field or per-object remediation
// promises.
type GitOpsFactController struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Auto      *bool  `json:"auto,omitempty"`
	SelfHeal  *bool  `json:"selfHeal,omitempty"`
	Prune     *bool  `json:"prune,omitempty"`
	Suspended *bool  `json:"suspended,omitempty"`
}

// GitOpsFactValue is the wire value of the "gitops" preview fact when Radar
// verified one or more readable GitOps controllers recording the workload (or
// its controller ancestor). A positive list reports verified evidence the
// caller can read, not a claim of sole or complete inventory.
type GitOpsFactValue struct {
	Controllers []GitOpsFactController `json:"controllers"`
	Via         *FactControllerRef     `json:"via,omitempty"`
}

// Autoscaler decodes a known "autoscaler" preview fact payload. Known absence
// (null or empty value) and non-known states return (nil, nil); callers
// inspect f.State and f.Reason separately.
func (f Fact) Autoscaler() (*AutoscalerFactValue, error) {
	val, err := decodeFactValue[AutoscalerFactValue](f)
	if err != nil || val == nil {
		return nil, err
	}
	if val.Controllers == nil {
		return nil, fmt.Errorf("resourceactions: autoscaler fact missing controllers")
	}
	return val, nil
}

// GitOps decodes a known "gitops" preview fact payload. Known absence (null or
// empty value) and non-known states return (nil, nil); callers inspect f.State
// and f.Reason separately.
func (f Fact) GitOps() (*GitOpsFactValue, error) {
	val, err := decodeFactValue[GitOpsFactValue](f)
	if err != nil || val == nil {
		return nil, err
	}
	if val.Controllers == nil {
		return nil, fmt.Errorf("resourceactions: gitops fact missing controllers")
	}
	return val, nil
}

func decodeFactValue[T any](f Fact) (*T, error) {
	if f.State != FactStateKnown {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(f.Value)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
