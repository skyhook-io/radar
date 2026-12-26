package externalsecrets

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type Refresh struct {
	Policy    string
	Immutable bool
	Interval  time.Duration
	Valid     bool
}

func ReadRefresh(spec map[string]any) Refresh {
	policy, _, policyErr := unstructured.NestedString(spec, "refreshPolicy")
	immutable, _, immutableErr := unstructured.NestedBool(spec, "target", "immutable")
	raw, found, err := unstructured.NestedString(spec, "refreshInterval")
	if !found && err == nil {
		raw = "1h"
	}
	interval, err := time.ParseDuration(raw)
	return Refresh{Policy: policy, Immutable: immutable, Interval: interval, Valid: err == nil && policyErr == nil && immutableErr == nil}
}

func (r Refresh) Periodic() bool {
	return r.Policy == "" || r.Policy == "Periodic"
}
