package resourceactions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	kjson "sigs.k8s.io/json"
)

const (
	// MinScaleReplicas is the lower bound accepted by all scale adapters.
	MinScaleReplicas int32 = 0
	// MaxScaleReplicas is the upper bound enforced by manual HTTP and reviewed scale.
	MaxScaleReplicas int32 = 10000
	// MaxTriggerJobNameLength matches the Kubernetes label-value limit because
	// Kubernetes copies a Job's name into the job-name label on its Pods.
	MaxTriggerJobNameLength = 63
	// RestartClockSkew allows modest clock skew across Radar replicas serving
	// preview and execute without accepting scheduled future restarts.
	RestartClockSkew = time.Minute
)

// ScaleBounds defines the inclusive replica range enforced by a surface.
type ScaleBounds struct {
	Min int32
	Max int32
}

// ScaleParams are the validated parameters for a scale action.
type ScaleParams struct {
	Replicas int32 `json:"replicas"`
}

// RestartExecuteParams are the validated parameters for a reviewed restart execution.
type RestartExecuteParams struct {
	RestartAt string `json:"restartAt"`
}

// RollbackParams are the validated parameters for a reviewed Deployment rollback.
type RollbackParams struct {
	Revision int64 `json:"revision"`
}

// CronJobTriggerExecuteParams are the validated parameters for a reviewed
// CronJob trigger execution, echoing the exact Job name selected at preview.
type CronJobTriggerExecuteParams struct {
	JobName string `json:"jobName"`
}

// LabelParams are the validated parameters for a reviewed label change
// (apps/Deployment/setPodTemplateLabel or core/Service/setServiceSelectorLabel).
type LabelParams struct {
	LabelKey   string `json:"labelKey"`
	LabelValue string `json:"labelValue"`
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

// ReviewRequest is the portable wire request envelope for reviewed preview/execute.
type ReviewRequest struct {
	Action                  string                  `json:"action"`
	Parameters              json.RawMessage         `json:"parameters,omitempty"`
	UID                     string                  `json:"uid,omitempty"`
	ReviewToken             string                  `json:"reviewToken,omitempty"`
	ExpectedResourceVersion OptionalResourceVersion `json:"expectedResourceVersion,omitempty"`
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
	return decodeStrictJSONObject(raw, "parameters", dst)
}

func decodeStrictJSONObject(raw json.RawMessage, label string, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%s must be a JSON object", label)
	}
	fieldErrors, err := kjson.UnmarshalStrict(trimmed, dst)
	if err != nil || len(fieldErrors) > 0 {
		return fmt.Errorf("invalid %s: %s", label, errors.Join(append(fieldErrors, err)...))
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

// ValidateRollbackRevision validates an explicit positive rollback revision.
// Nil, zero, and negative values are rejected.
func ValidateRollbackRevision(revision *int64) (RollbackParams, error) {
	if revision == nil || *revision <= 0 {
		return RollbackParams{}, errors.New("rollback requires an explicit positive revision")
	}
	return RollbackParams{Revision: *revision}, nil
}

// DecodeRollbackParams strictly decodes and validates {"revision": <n>} JSON.
func DecodeRollbackParams(raw json.RawMessage) (RollbackParams, error) {
	var wire struct {
		Revision *int64 `json:"revision"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return RollbackParams{}, err
	}
	return ValidateRollbackRevision(wire.Revision)
}

const (
	maxDNS1123SubdomainLength = 253
	maxQualifiedNameLength    = 63
	maxLabelValueLength       = 63
)

func isValidDNS1123SubdomainWithMax(name string, maxLen int) bool {
	if len(name) == 0 || len(name) > maxLen {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			isLower := c >= 'a' && c <= 'z'
			isDigit := c >= '0' && c <= '9'
			if isLower || isDigit {
				continue
			}
			if c == '-' && i > 0 && i < len(label)-1 {
				continue
			}
			return false
		}
	}
	return true
}

func isValidDNS1123Subdomain(name string) bool {
	return isValidDNS1123SubdomainWithMax(name, MaxTriggerJobNameLength)
}

func isASCIIAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isValidQualifiedNamePart(s string, maxLen int) bool {
	if len(s) == 0 || len(s) > maxLen {
		return false
	}
	if !isASCIIAlnum(s[0]) || !isASCIIAlnum(s[len(s)-1]) {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		c := s[i]
		if !isASCIIAlnum(c) && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func isValidQualifiedName(value string) bool {
	parts := strings.Split(value, "/")
	switch len(parts) {
	case 1:
		return isValidQualifiedNamePart(parts[0], maxQualifiedNameLength)
	case 2:
		return isValidDNS1123SubdomainWithMax(parts[0], maxDNS1123SubdomainLength) &&
			isValidQualifiedNamePart(parts[1], maxQualifiedNameLength)
	default:
		return false
	}
}

func isValidLabelValue(value string) bool {
	if value == "" {
		return true
	}
	return isValidQualifiedNamePart(value, maxLabelValueLength)
}

// ValidateLabelParams validates a Kubernetes label key and explicit label value
// pointer. Nil values are rejected; an explicit empty string "" is valid.
// When rejectPodTemplateHash is true (Deployment Pod templates), the reserved
// "pod-template-hash" key is rejected.
func ValidateLabelParams(labelKey string, labelValue *string, rejectPodTemplateHash bool) (LabelParams, error) {
	if !isValidQualifiedName(labelKey) || labelValue == nil || !isValidLabelValue(*labelValue) {
		return LabelParams{}, errors.New("the action requires a valid Kubernetes labelKey and labelValue")
	}
	if rejectPodTemplateHash && labelKey == "pod-template-hash" {
		return LabelParams{}, errors.New("pod-template-hash is assigned by the Deployment controller")
	}
	return LabelParams{LabelKey: labelKey, LabelValue: *labelValue}, nil
}

// DecodeLabelParams strictly decodes and validates {"labelKey": "...", "labelValue": "..."} JSON.
func DecodeLabelParams(raw json.RawMessage, rejectPodTemplateHash bool) (LabelParams, error) {
	var wire struct {
		LabelKey   string  `json:"labelKey"`
		LabelValue *string `json:"labelValue"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return LabelParams{}, err
	}
	return ValidateLabelParams(wire.LabelKey, wire.LabelValue, rejectPodTemplateHash)
}

// ValidateTriggerJobName validates the exact Kubernetes Job name selected at
// preview and echoed on trigger execute.
func ValidateTriggerJobName(jobName string) (CronJobTriggerExecuteParams, error) {
	if !isValidDNS1123Subdomain(jobName) {
		return CronJobTriggerExecuteParams{}, fmt.Errorf("jobName must be a valid Kubernetes Job name (DNS-1123 subdomain, max %d characters)", MaxTriggerJobNameLength)
	}
	return CronJobTriggerExecuteParams{JobName: jobName}, nil
}

// DecodeCronJobTriggerExecuteParams strictly decodes and validates {"jobName": "<name>"} JSON.
func DecodeCronJobTriggerExecuteParams(raw json.RawMessage) (CronJobTriggerExecuteParams, error) {
	var wire struct {
		JobName *string `json:"jobName"`
	}
	if err := DecodeStrictObject(raw, &wire); err != nil {
		return CronJobTriggerExecuteParams{}, err
	}
	if wire.JobName == nil {
		return CronJobTriggerExecuteParams{}, errors.New("trigger execute requires the exact jobName returned by preview")
	}
	return ValidateTriggerJobName(*wire.JobName)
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
		return DecodeScaleParams(raw, ScaleBounds{Min: MinScaleReplicas, Max: MaxScaleReplicas})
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
	case FamilyDeploymentPodTemplateLabel:
		return DecodeLabelParams(raw, true)
	case FamilyServiceSelectorLabel:
		return DecodeLabelParams(raw, false)
	case FamilyDeploymentContainerResources:
		return DecodeContainerResourcesParams(raw)
	case FamilyDeploymentRollback:
		return DecodeRollbackParams(raw)
	case FamilyCronJobTrigger:
		if execute {
			return DecodeCronJobTriggerExecuteParams(raw)
		}
		if err := RequireNoParams(raw, "trigger preview does not accept parameters"); err != nil {
			return nil, err
		}
		return NoParams{}, nil
	case FamilyPodEvict:
		if err := RequireNoParams(raw, "evict does not accept parameters"); err != nil {
			return nil, err
		}
		return NoParams{}, nil
	default:
		return nil, fmt.Errorf("action %q is not supported on %q", spec.Key.Action, spec.Target.Kind)
	}
}
