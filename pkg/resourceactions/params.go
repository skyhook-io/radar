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

	"k8s.io/apimachinery/pkg/util/validation"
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

// RestartExecuteParams are the validated parameters for a restart execution.
type RestartExecuteParams struct {
	RestartAt string `json:"restartAt"`
}

// RollbackParams are the validated parameters for a Deployment rollback.
type RollbackParams struct {
	Revision int64 `json:"revision"`
}

// CronJobTriggerExecuteParams are the validated parameters for a CronJob
// trigger execution, echoing the exact Job name selected at preview.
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
		return errors.New("resourceVersion must be a nonempty string")
	}
	*v = OptionalResourceVersion(value)
	return nil
}

// ActionStage identifies one of the three fixed resource-action endpoints.
type ActionStage string

const (
	StageAccess  ActionStage = "access"
	StagePreview ActionStage = "preview"
	StageExecute ActionStage = "execute"
)

// TargetRef identifies the target Kubernetes object in a resource action request.
// Group and Kind are supplied by ActionID. Namespace is required for namespaced
// actions and must be omitted for cluster-scoped actions.
type TargetRef struct {
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (t *TargetRef) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("target must be a JSON object")
	}
	var wire struct {
		Namespace json.RawMessage `json:"namespace,omitempty"`
		Name      json.RawMessage `json:"name"`
	}
	fieldErrors, err := kjson.UnmarshalStrict(trimmed, &wire)
	if err != nil || len(fieldErrors) > 0 {
		return fmt.Errorf("invalid target: %s", errors.Join(append(fieldErrors, err)...))
	}
	var out TargetRef
	if len(bytes.TrimSpace(wire.Namespace)) > 0 {
		if err := json.Unmarshal(wire.Namespace, &out.Namespace); err != nil || strings.TrimSpace(out.Namespace) == "" {
			return errors.New("target.namespace must be a nonempty string when present")
		}
	}
	if len(bytes.TrimSpace(wire.Name)) == 0 {
		return errors.New("target.name is required")
	}
	if err := json.Unmarshal(wire.Name, &out.Name); err != nil || strings.TrimSpace(out.Name) == "" {
		return errors.New("target.name must be a nonempty string")
	}
	*t = out
	return nil
}

// ActionReview binds an execute request to a previously observed preview.
type ActionReview struct {
	UID             string                  `json:"uid"`
	Token           string                  `json:"token"`
	ResourceVersion OptionalResourceVersion `json:"resourceVersion,omitempty"`
}

// ActionRequest is the shared wire request envelope for
// POST /api/resource-actions/{access,preview,execute}.
type ActionRequest struct {
	ActionID            ActionID        `json:"actionId"`
	Target              *TargetRef      `json:"target"`
	Parameters          json.RawMessage `json:"parameters,omitempty"`
	Review              *ActionReview   `json:"review,omitempty"`
	RequireUserIdentity bool            `json:"requireUserIdentity,omitempty"`
}

// DecodeActionRequest strictly decodes a POST /api/resource-actions/{access,preview,execute}
// request body.
func DecodeActionRequest(data []byte) (ActionRequest, error) {
	var wire struct {
		ActionRequest
		Review json.RawMessage `json:"review,omitempty"`
	}
	if err := decodeStrictJSONObject(data, "resource action request", &wire); err != nil {
		return ActionRequest{}, err
	}
	req := wire.ActionRequest
	if len(wire.Review) != 0 {
		var review ActionReview
		if err := decodeStrictJSONObject(wire.Review, "review binding", &review); err != nil {
			return ActionRequest{}, err
		}
		req.Review = &review
	}
	if req.Target == nil {
		return ActionRequest{}, errors.New("target is required")
	}
	return req, nil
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

// decodeAdditiveJSONObject decodes a response JSON object allowing additive
// unknown fields while still rejecting non-objects, duplicate keys, syntax errors,
// and trailing tokens. Field names are matched case-sensitively.
func decodeAdditiveJSONObject(raw json.RawMessage, label string, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%s must be a JSON object", label)
	}
	fieldErrors, err := kjson.UnmarshalStrict(trimmed, dst, kjson.DisallowDuplicateFields)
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

// ValidateTargetRef validates target against spec's scope (namespaced vs cluster-scoped).
func ValidateTargetRef(spec Spec, target *TargetRef) error {
	if target == nil {
		return errors.New("target is required")
	}
	if len(validation.IsDNS1123Subdomain(target.Name)) != 0 {
		return errors.New("target.name must be a valid Kubernetes resource name")
	}
	switch spec.Target.Scope {
	case ScopeCluster:
		if target.Namespace != "" {
			return fmt.Errorf("cluster-scoped action %q must omit target.namespace", spec.ID)
		}
	case ScopeNamespaced, "":
		if len(validation.IsDNS1123Label(target.Namespace)) != 0 {
			return fmt.Errorf("namespaced action %q requires a valid target.namespace", spec.ID)
		}
	default:
		return fmt.Errorf("action %q has unknown target scope %q", spec.ID, spec.Target.Scope)
	}
	return nil
}

// ValidateActionRequest checks envelope invariants for access, preview, or execute.
func ValidateActionRequest(req ActionRequest, spec Spec, stage ActionStage) error {
	if req.ActionID != spec.ID {
		return fmt.Errorf("actionId %q does not match %q", req.ActionID, spec.ID)
	}
	if err := ValidateTargetRef(spec, req.Target); err != nil {
		return err
	}
	switch stage {
	case StageExecute:
		if req.Review == nil {
			return errors.New("execution requires review.uid and review.token returned by preview")
		}
		digest, err := hex.DecodeString(req.Review.Token)
		if strings.TrimSpace(req.Review.UID) == "" || err != nil || len(digest) != sha256.Size {
			return errors.New("execution requires review.uid and review.token returned by preview")
		}
		return nil
	case StagePreview, StageAccess:
		if req.Review != nil {
			return fmt.Errorf("%s does not accept review preconditions", stage)
		}
		return nil
	default:
		return fmt.Errorf("unsupported action stage %q", stage)
	}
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

func validateRestartAtFormat(restartAt string, target TargetResource) (time.Time, error) {
	layout := RestartMarkerLayout(target)
	t, err := time.Parse(layout, restartAt)
	if err != nil || t.UTC().Format(layout) != restartAt {
		return time.Time{}, errors.New("restartAt must be the UTC restart marker returned by preview")
	}
	return t, nil
}

// ValidateRestartAt checks that restartAt is a canonical UTC marker in the
// target's layout and within RestartClockSkew of now.
func ValidateRestartAt(restartAt string, target TargetResource, now time.Time) (RestartExecuteParams, error) {
	t, err := validateRestartAtFormat(restartAt, target)
	if err != nil || t.After(now.Add(RestartClockSkew)) {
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

// ValidateLabelParams validates a Kubernetes label key and explicit label value
// pointer. Nil values are rejected; an explicit empty string "" is valid.
// When rejectPodTemplateHash is true (Deployment Pod templates), the reserved
// "pod-template-hash" key is rejected.
func ValidateLabelParams(labelKey string, labelValue *string, rejectPodTemplateHash bool) (LabelParams, error) {
	if len(validation.IsQualifiedName(labelKey)) != 0 || labelValue == nil || len(validation.IsValidLabelValue(*labelValue)) != 0 {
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
	if len(jobName) > MaxTriggerJobNameLength || len(validation.IsDNS1123Subdomain(jobName)) != 0 {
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

// DecodeActionParameters validates and decodes the typed parameters for an
// action at the given stage (access, preview, or execute).
func DecodeActionParameters(spec Spec, raw json.RawMessage, stage ActionStage, now time.Time) (any, error) {
	if stage == StageAccess && len(bytes.TrimSpace(raw)) == 0 {
		return NoParams{}, nil
	}
	execute := stage == StageExecute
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
