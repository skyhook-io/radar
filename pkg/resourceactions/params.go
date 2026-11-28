package resourceactions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	kjson "sigs.k8s.io/json"
)

const (
	// MinScaleReplicas is the lower bound accepted by all scale adapters.
	MinScaleReplicas int32 = 0
	// MaxScaleReplicas is the upper bound enforced by manual HTTP and reviewed scale.
	MaxScaleReplicas int32 = 10000
	// RestartClockSkew allows modest clock skew across Radar replicas serving
	// preview and execute without accepting scheduled future restarts.
	RestartClockSkew = time.Minute
)

// ScaleBounds defines the inclusive replica range enforced by a surface.
type ScaleBounds struct {
	Min int32
	Max int32
}

var (
	// ReviewedScaleBounds is enforced on reviewed preview and execute calls.
	ReviewedScaleBounds = ScaleBounds{Min: MinScaleReplicas, Max: MaxScaleReplicas}
	// ManualScaleBounds is enforced on direct HTTP scale calls.
	ManualScaleBounds = ScaleBounds{Min: MinScaleReplicas, Max: MaxScaleReplicas}
	// MCPScaleBounds preserves the existing direct MCP tool range (0..MaxInt32).
	MCPScaleBounds = ScaleBounds{Min: MinScaleReplicas, Max: math.MaxInt32}
)

// ScaleParams are the validated parameters for a scale action.
type ScaleParams struct {
	Replicas int32 `json:"replicas"`
}

// RestartExecuteParams are the validated parameters for a reviewed restart execution.
type RestartExecuteParams struct {
	RestartAt string `json:"restartAt"`
}

// NoParams marks an action or stage that takes no parameters.
type NoParams struct{}

// OptionalResourceVersion rejects explicit empty or null JSON values so callers
// cannot silently downgrade an exact-version review to status-tolerant mode.
type OptionalResourceVersion string

func (v *OptionalResourceVersion) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || strings.TrimSpace(value) == "" {
		return errors.New("expectedResourceVersion must be a nonempty string")
	}
	*v = OptionalResourceVersion(value)
	return nil
}

// ReviewRequest is the wire request envelope for reviewed workload preview/execute.
type ReviewRequest struct {
	Action                  string                  `json:"action"`
	Parameters              json.RawMessage         `json:"parameters,omitempty"`
	UID                     string                  `json:"uid,omitempty"`
	ReviewToken             string                  `json:"reviewToken,omitempty"`
	ExpectedResourceVersion OptionalResourceVersion `json:"expectedResourceVersion,omitempty"`
	RequireUserIdentity     bool                    `json:"requireUserIdentity,omitempty"`
}

// ReviewView is the wire response envelope returned by reviewed preview and execute.
type ReviewView struct {
	Action          string `json:"action"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation,omitempty"`
	ReviewToken     string `json:"reviewToken"`
	Field           string `json:"field"`
	Before          any    `json:"before"`
	After           any    `json:"after"`
	Effect          string `json:"effect"`
}

// DecodeStrictObject decodes a JSON object strictly (rejecting null, non-objects,
// unknown fields, duplicate keys, case-mismatched fields, and trailing tokens).
func DecodeStrictObject(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("parameters must be a JSON object")
	}
	fieldErrors, err := kjson.UnmarshalStrict(trimmed, dst)
	if err != nil || len(fieldErrors) > 0 {
		return fmt.Errorf("invalid parameters: %s", errors.Join(append(fieldErrors, err)...))
	}
	return nil
}

// RequireNoParams rejects any non-empty JSON parameters payload (including {} and null).
func RequireNoParams(raw json.RawMessage, message string) error {
	if len(bytes.TrimSpace(raw)) != 0 {
		return errors.New(message)
	}
	return nil
}

// ValidateScaleReplicas validates an explicit replica pointer against bounds.
// Nil is always rejected so omitted or null fields cannot silently scale to zero.
func ValidateScaleReplicas(replicas *int32, bounds ScaleBounds) (ScaleParams, error) {
	if replicas == nil {
		return ScaleParams{}, fmt.Errorf("scale requires replicas between %d and %d", bounds.Min, bounds.Max)
	}
	if *replicas < bounds.Min || *replicas > bounds.Max {
		return ScaleParams{}, fmt.Errorf("scale requires replicas between %d and %d", bounds.Min, bounds.Max)
	}
	return ScaleParams{Replicas: *replicas}, nil
}

// DecodeScaleParams strictly decodes and validates {"replicas": <n>} JSON.
func DecodeScaleParams(raw json.RawMessage, bounds ScaleBounds) (ScaleParams, error) {
	var wire struct {
		Replicas *int32 `json:"replicas"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return ScaleParams{}, err
	}
	return ValidateScaleReplicas(wire.Replicas, bounds)
}

// RestartMarkerLayout returns the timestamp layout required for target's restart marker.
func RestartMarkerLayout(target TargetResource) string {
	if target.Group == rolloutGroup && target.Kind == rolloutKind {
		return time.RFC3339
	}
	return time.RFC3339Nano
}

// ValidateRestartAt checks that restartAt is a canonical UTC marker in the
// target's layout and within RestartClockSkew of now.
func ValidateRestartAt(restartAt string, target TargetResource, now time.Time) (RestartExecuteParams, error) {
	layout := RestartMarkerLayout(target)
	t, err := time.Parse(layout, restartAt)
	if err != nil || t.UTC().Format(layout) != restartAt || t.After(now.Add(RestartClockSkew)) {
		return RestartExecuteParams{}, errors.New("restartAt must be the UTC restart marker returned by preview")
	}
	return RestartExecuteParams{RestartAt: restartAt}, nil
}

// DecodeRestartExecuteParams strictly decodes and validates {"restartAt": "<marker>"}.
func DecodeRestartExecuteParams(raw json.RawMessage, target TargetResource, now time.Time) (RestartExecuteParams, error) {
	var wire struct {
		RestartAt string `json:"restartAt"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return RestartExecuteParams{}, err
	}
	return ValidateRestartAt(wire.RestartAt, target, now)
}

// ValidateReviewPreconditions checks preview-vs-execute envelope invariants.
func ValidateReviewPreconditions(req ReviewRequest, execute bool) error {
	if execute {
		digest, err := hex.DecodeString(req.ReviewToken)
		if strings.TrimSpace(req.UID) == "" || err != nil || len(digest) != sha256.Size {
			return errors.New("execution requires the uid and reviewToken returned by preview")
		}
		return nil
	}
	if req.UID != "" || req.ReviewToken != "" || req.ExpectedResourceVersion != "" {
		return errors.New("preview accepts only the action and its parameters")
	}
	return nil
}

// DecodeReviewedParameters validates and decodes the typed parameters for a
// reviewed action at either preview (execute=false) or execute (execute=true) stage.
func DecodeReviewedParameters(spec Spec, raw json.RawMessage, execute bool, now time.Time) (any, error) {
	switch spec.Family {
	case FamilyScale:
		return DecodeScaleParams(raw, ReviewedScaleBounds)
	case FamilyDeploymentPause, FamilyCronJobSuspend:
		if err := RequireNoParams(raw, fmt.Sprintf("action %q does not accept parameters", spec.Key.Action)); err != nil {
			return nil, err
		}
		return NoParams{}, nil
	case FamilyRestart:
		if execute {
			return DecodeRestartExecuteParams(raw, spec.Target, now)
		}
		if err := RequireNoParams(raw, "restart preview does not accept parameters"); err != nil {
			return nil, err
		}
		return NoParams{}, nil
	default:
		return nil, fmt.Errorf("action %q is not supported on %q", spec.Key.Action, spec.Target.Kind)
	}
}
