package resourceactions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// MaxRollbackChangedPaths bounds the display-safe path list in a
	// Deployment rollback preview.
	MaxRollbackChangedPaths = 32
	// MaxEvictDisruptionBudgets bounds the matching PodDisruptionBudget name
	// list in a Pod eviction preview.
	MaxEvictDisruptionBudgets = 16
)

// Stable wire error_code values emitted by Radar's resource action endpoints
// and consumed by Radar Hub and standalone UI callers.
const (
	ErrCodeWorkloadChanged          = "workload_changed"
	ErrCodeWorkloadTerminating      = "workload_terminating"
	ErrCodeWorkloadNotFound         = "workload_not_found"
	ErrCodeWorkloadPaused           = "workload_paused"
	ErrCodeActionUnchanged          = "workload_action_unchanged"
	ErrCodeActionNotStored          = "workload_action_not_stored"
	ErrCodeActionUnconfirmed        = "workload_action_unconfirmed"
	ErrCodeRollbackRevisionNotFound = "rollback_revision_not_found"
	ErrCodeJobNameOccupied          = "job_name_occupied"
	ErrCodePodEvictNotApplicable    = "pod_evict_not_applicable"
	ErrCodePodEvictionPDBBlocked    = "pod_eviction_pdb_blocked"
	ErrCodePodEvictionThrottled     = "pod_eviction_throttled"
)

// ObservedTarget identifies the verified Kubernetes object as observed prior
// to mutation. Group is the canonical API group ("" for the core API group).
// Namespace is omitted for cluster-scoped targets. On execute responses,
// ResourceVersion and Generation retain the pre-write observed source;
// post-write stored metadata lives in the action's result payload.
type ObservedTarget struct {
	Group           string `json:"group"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace,omitempty"`
	Name            string `json:"name"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation,omitempty"`
}

// AccessVerdict is the tri-state advisory permission result returned by
// POST /api/resource-actions/access.
type AccessVerdict string

const (
	AccessAllowed AccessVerdict = "allowed"
	AccessDenied  AccessVerdict = "denied"
	AccessUnknown AccessVerdict = "unknown"
)

// ActionAccessResponse is the wire response for POST /api/resource-actions/access.
type ActionAccessResponse struct {
	ActionID ActionID      `json:"actionId"`
	Access   AccessVerdict `json:"access"`
}

// ActionOutcome classifies what Radar verified from Kubernetes on execute.
type ActionOutcome string

const (
	// OutcomeStored means Kubernetes persisted the reviewed change on the target object.
	OutcomeStored ActionOutcome = "stored"
	// OutcomeCreated means Kubernetes created (or provenance-recovered) a child object.
	OutcomeCreated ActionOutcome = "created"
	// OutcomeAccepted means Kubernetes accepted an asynchronous request (such as eviction).
	OutcomeAccepted ActionOutcome = "accepted"
)

// ActionPreview is the unified wire response envelope for
// POST /api/resource-actions/preview.
// Parameters, when present, are the exact executable inputs to echo on execute.
// PreviewToken is opaque preview evidence returned to execute as review.token.
type ActionPreview struct {
	ActionID     ActionID        `json:"actionId"`
	Target       ObservedTarget  `json:"target"`
	Parameters   json.RawMessage `json:"parameters,omitempty"`
	PreviewToken string          `json:"previewToken"`
	Change       json.RawMessage `json:"change"`
}

// ActionExecuteResult is the unified wire response envelope for
// POST /api/resource-actions/execute.
// Target retains the verified pre-write observed source; Outcome and Result
// record what Kubernetes verified.
type ActionExecuteResult struct {
	ActionID ActionID        `json:"actionId"`
	Target   ObservedTarget  `json:"target"`
	Outcome  ActionOutcome   `json:"outcome"`
	Result   json.RawMessage `json:"result"`
}

// FieldChange describes a single-field preview change for scalar actions
// (scale, pause, resume, suspend, restart). Child action payloads may embed
// FieldChange to attach additional preview details.
type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
	Effect string `json:"effect,omitempty"`
}

// FieldChangeResult confirms a stored single-field mutation and records the
// post-write stored resourceVersion and generation observed from Kubernetes.
type FieldChangeResult struct {
	Field           string `json:"field"`
	Before          any    `json:"before"`
	After           any    `json:"after"`
	Effect          string `json:"effect,omitempty"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation,omitempty"`
}

// DeploymentRollbackPreviewChange holds the bounded, display-safe preview facts
// for apps/Deployment/rollback. Revision identifies the selected historical
// revision to restore. ChangedPaths contains bounded, redacted field paths with
// no raw templates, annotation values, Secret data, or environment values;
// ChangedPathsTruncated is true when additional changed paths were omitted
// beyond MaxRollbackChangedPaths.
type DeploymentRollbackPreviewChange struct {
	Revision              int64    `json:"revision"`
	ReplicaSetName        string   `json:"replicaSetName"`
	ReplicaSetUID         string   `json:"replicaSetUID"`
	TemplateDigest        string   `json:"templateDigest"`
	ChangedPaths          []string `json:"changedPaths"`
	ChangedPathsTruncated bool     `json:"changedPathsTruncated,omitempty"`
}

// DeploymentRollbackResult confirms the admitted template digest and post-write
// stored resourceVersion and generation on the original Deployment. Revision
// identifies the selected historical revision that was restored; Kubernetes
// assigns the new active revision number separately.
type DeploymentRollbackResult struct {
	Revision        int64  `json:"revision"`
	ReplicaSetName  string `json:"replicaSetName"`
	ReplicaSetUID   string `json:"replicaSetUID"`
	TemplateDigest  string `json:"templateDigest"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation"`
}

// CronJobTriggerPreviewChange holds the selected Job name and exact child
// payload digest for batch/CronJob/trigger.
type CronJobTriggerPreviewChange struct {
	JobName       string `json:"jobName"`
	PayloadDigest string `json:"payloadDigest"`
}

// CronJobTriggerResult identifies the created child Job and its matching
// payload digest provenance. The source CronJob remains in the envelope Target.
// Recovered is true when the Job was verified by a read-only provenance lookup
// after an ambiguous create response.
type CronJobTriggerResult struct {
	JobNamespace  string `json:"jobNamespace"`
	JobName       string `json:"jobName"`
	JobUID        string `json:"jobUID"`
	PayloadDigest string `json:"payloadDigest"`
	Recovered     bool   `json:"recovered,omitempty"`
}

// PodControllerRef is a display label identifying the Pod's managing controller.
type PodControllerRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// PodDisruptionContext summarizes matching PodDisruptionBudgets observed at
// preview time without promising execute-time admission.
// A nil Disruption on PodEvictPreviewChange means PDB status was not checked or
// unavailable (never zero matching budgets). When non-nil, PodDisruptionBudgets
// is non-nil (empty slice means checked with zero matching budgets), holds plain
// PDB names in the Pod's namespace bounded by MaxEvictDisruptionBudgets, and
// MayBlock reports whether at least one matching PDB currently allows zero
// disruptions.
type PodDisruptionContext struct {
	PodDisruptionBudgets []string `json:"podDisruptionBudgets"`
	Truncated            bool     `json:"truncated,omitempty"`
	MayBlock             bool     `json:"mayBlock,omitempty"`
}

// PodEvictPreviewChange holds the required managing controller identity and
// optional scheduling and disruption context for core/Pod/evict.
// NodeName is omitted when the Pod is not yet assigned to a node.
type PodEvictPreviewChange struct {
	Controller PodControllerRef      `json:"controller"`
	NodeName   string                `json:"nodeName,omitempty"`
	Disruption *PodDisruptionContext `json:"disruption,omitempty"`
}

// PodEvictResult confirms explicit Kubernetes acceptance of the UID-bound
// eviction request for the verified target Pod in the envelope Target.
type PodEvictResult struct {
	Accepted bool `json:"accepted"`
}

// ExpectedOutcome returns the verified execute outcome for a built-in spec.
func ExpectedOutcome(spec Spec) (ActionOutcome, bool) {
	switch spec.Family {
	case FamilyScale, FamilyDeploymentPause, FamilyCronJobSuspend, FamilyRestart, FamilyDeploymentPodTemplateLabel, FamilyServiceSelectorLabel, FamilyDeploymentContainerResources, FamilyDeploymentRollback:
		return OutcomeStored, true
	case FamilyCronJobTrigger:
		return OutcomeCreated, true
	case FamilyPodEvict:
		return OutcomeAccepted, true
	default:
		return "", false
	}
}

// ValidateDigest checks that value is a canonical lowercase "sha256:<64-hex>" digest.
func ValidateDigest(value string) error {
	const prefix = "sha256:"
	if !strings.HasPrefix(value, prefix) {
		return errors.New("digest must use canonical sha256:<hex> format")
	}
	hexPart := value[len(prefix):]
	if len(hexPart) != 2*sha256.Size {
		return errors.New("digest must contain 64 lowercase hex characters")
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return errors.New("digest must contain 64 lowercase hex characters")
		}
	}
	return nil
}

// ValidatePreviewToken checks that token is a 64-character hex sha256 digest.
func ValidatePreviewToken(token string) error {
	if len(token) != 2*sha256.Size {
		return errors.New("previewToken must be a 64-character hex sha256 digest")
	}
	if _, err := hex.DecodeString(token); err != nil {
		return errors.New("previewToken must be a 64-character hex sha256 digest")
	}
	return nil
}

// ValidateObservedTarget verifies that target matches spec's group, kind, and
// scope and carries required live Kubernetes identity fields.
func ValidateObservedTarget(spec Spec, target ObservedTarget) error {
	if target.Group != spec.Target.Group || target.Kind != spec.Target.Kind {
		return fmt.Errorf("target %q/%q does not match actionId %q", target.Group, target.Kind, spec.ID)
	}
	switch spec.Target.Scope {
	case ScopeCluster:
		if target.Namespace != "" {
			return fmt.Errorf("cluster-scoped action %q must omit target.namespace", spec.ID)
		}
	case ScopeNamespaced, "":
		if strings.TrimSpace(target.Namespace) == "" {
			return errors.New("target namespace is required")
		}
	default:
		return fmt.Errorf("action %q has unknown target scope %q", spec.ID, spec.Target.Scope)
	}
	if strings.TrimSpace(target.Name) == "" {
		return errors.New("target name is required")
	}
	if strings.TrimSpace(target.UID) == "" || strings.TrimSpace(target.ResourceVersion) == "" {
		return errors.New("target uid and resourceVersion are required")
	}
	if target.Generation < 0 {
		return errors.New("target generation must be non-negative")
	}
	return nil
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		i := int64(n)
		if float64(i) == n {
			return i, true
		}
	}
	return 0, false
}

func validateFieldChange(spec Spec, c FieldChange) error {
	if strings.TrimSpace(c.Field) == "" {
		return errors.New("field change requires a nonempty field")
	}
	switch spec.Family {
	case FamilyScale:
		after, ok := asInt64(c.After)
		if !ok || after < int64(MinScaleReplicas) || after > int64(MaxScaleReplicas) {
			return fmt.Errorf("scale change requires integer after between %d and %d", MinScaleReplicas, MaxScaleReplicas)
		}
	case FamilyDeploymentPause, FamilyCronJobSuspend:
		if _, ok := c.After.(bool); !ok {
			return fmt.Errorf("%s change requires boolean after", spec.Key.Action)
		}
	case FamilyRestart:
		after, ok := c.After.(string)
		if !ok {
			return errors.New("restart change requires string after timestamp")
		}
		if _, err := validateRestartAtFormat(after, spec.Target); err != nil {
			return err
		}
	case FamilyDeploymentPodTemplateLabel, FamilyServiceSelectorLabel:
		after, ok := c.After.(string)
		if !ok {
			return fmt.Errorf("%s change requires string after label value", spec.Key.Action)
		}
		if len(validation.IsValidLabelValue(after)) != 0 {
			return errors.New("label change requires a valid Kubernetes label value in after")
		}
		if c.Before != nil {
			if _, ok := c.Before.(string); !ok {
				return fmt.Errorf("%s change requires string or null before label value", spec.Key.Action)
			}
		}
	default:
		if c.After == nil {
			return errors.New("field change requires a non-nil after value")
		}
	}
	return nil
}

func validateFieldChangeResult(spec Spec, r FieldChangeResult) error {
	if err := validateFieldChange(spec, FieldChange{
		Field:  r.Field,
		Before: r.Before,
		After:  r.After,
		Effect: r.Effect,
	}); err != nil {
		return err
	}
	if strings.TrimSpace(r.ResourceVersion) == "" {
		return errors.New("field change result requires post-write resourceVersion")
	}
	if r.Generation < 0 {
		return errors.New("field change result generation must be non-negative")
	}
	return nil
}

func validateRollbackPreviewChange(c DeploymentRollbackPreviewChange) error {
	if c.Revision <= 0 {
		return errors.New("rollback preview requires positive revision")
	}
	if strings.TrimSpace(c.ReplicaSetName) == "" || strings.TrimSpace(c.ReplicaSetUID) == "" {
		return errors.New("rollback preview requires replicaSetName and replicaSetUID")
	}
	if err := ValidateDigest(c.TemplateDigest); err != nil {
		return fmt.Errorf("rollback preview templateDigest: %w", err)
	}
	if len(c.ChangedPaths) == 0 || len(c.ChangedPaths) > MaxRollbackChangedPaths {
		return fmt.Errorf("rollback preview changedPaths must have between 1 and %d entries", MaxRollbackChangedPaths)
	}
	for _, p := range c.ChangedPaths {
		if strings.TrimSpace(p) == "" || strings.ContainsAny(p, "\r\n") {
			return errors.New("rollback preview changedPaths must contain single-line nonempty entries")
		}
	}
	return nil
}

func validateRollbackResult(r DeploymentRollbackResult) error {
	if r.Revision <= 0 {
		return errors.New("rollback result requires positive revision")
	}
	if strings.TrimSpace(r.ReplicaSetName) == "" || strings.TrimSpace(r.ReplicaSetUID) == "" {
		return errors.New("rollback result requires replicaSetName and replicaSetUID")
	}
	if err := ValidateDigest(r.TemplateDigest); err != nil {
		return fmt.Errorf("rollback result templateDigest: %w", err)
	}
	if strings.TrimSpace(r.ResourceVersion) == "" || r.Generation <= 0 {
		return errors.New("rollback result requires stored resourceVersion and positive generation")
	}
	return nil
}

func validateTriggerPreviewChange(c CronJobTriggerPreviewChange) error {
	if _, err := ValidateTriggerJobName(c.JobName); err != nil {
		return err
	}
	if err := ValidateDigest(c.PayloadDigest); err != nil {
		return fmt.Errorf("trigger preview payloadDigest: %w", err)
	}
	return nil
}

func validateTriggerResult(target ObservedTarget, r CronJobTriggerResult) error {
	if r.JobNamespace != target.Namespace {
		return errors.New("trigger result jobNamespace must match target namespace")
	}
	if _, err := ValidateTriggerJobName(r.JobName); err != nil {
		return err
	}
	if strings.TrimSpace(r.JobUID) == "" || r.JobUID == target.UID {
		return errors.New("trigger result requires a created jobUID distinct from target uid")
	}
	if err := ValidateDigest(r.PayloadDigest); err != nil {
		return fmt.Errorf("trigger result payloadDigest: %w", err)
	}
	return nil
}

func validateEvictPreviewChange(c PodEvictPreviewChange) error {
	if strings.TrimSpace(c.Controller.Kind) == "" || strings.TrimSpace(c.Controller.Name) == "" {
		return errors.New("evict preview requires controller kind and name")
	}
	if c.NodeName != "" && strings.TrimSpace(c.NodeName) == "" {
		return errors.New("evict preview nodeName must not be whitespace")
	}
	if c.Disruption != nil {
		if c.Disruption.PodDisruptionBudgets == nil {
			return errors.New("evict preview disruption requires podDisruptionBudgets array (use [] for zero matches)")
		}
		if len(c.Disruption.PodDisruptionBudgets) > MaxEvictDisruptionBudgets {
			return fmt.Errorf("evict preview podDisruptionBudgets exceeds bound %d", MaxEvictDisruptionBudgets)
		}
		for _, pdb := range c.Disruption.PodDisruptionBudgets {
			if strings.TrimSpace(pdb) == "" {
				return errors.New("evict preview podDisruptionBudgets must not contain empty entries")
			}
		}
	}
	return nil
}

func validateEvictResult(_ ObservedTarget, r PodEvictResult) error {
	if !r.Accepted {
		return errors.New("evict result accepted must be true on success")
	}
	return nil
}

func isNoParamsValue(v any) bool {
	if v == nil {
		return true
	}
	_, ok := v.(NoParams)
	return ok
}

// validatePreviewParameters strictly validates the executable parameters
// returned by preview and checks consistency with the decoded change payload.
func validatePreviewParameters(spec Spec, raw json.RawMessage, change any) error {
	switch spec.Family {
	case FamilyScale:
		params, err := DecodeScaleParams(raw, ScaleBounds{Min: MinScaleReplicas, Max: MaxScaleReplicas})
		if err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		fc := change.(FieldChange)
		after, _ := asInt64(fc.After)
		if int64(params.Replicas) != after {
			return errors.New("preview parameters.replicas must match change.after")
		}
		return nil
	case FamilyDeploymentPause, FamilyCronJobSuspend, FamilyPodEvict:
		return RequireNoParams(raw, fmt.Sprintf("preview for %q must omit parameters", spec.ID))
	case FamilyRestart:
		var wire struct {
			RestartAt string `json:"restartAt"`
		}
		if err := DecodeStrictObject(raw, &wire); err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		if _, err := validateRestartAtFormat(wire.RestartAt, spec.Target); err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		fc := change.(FieldChange)
		if after, _ := fc.After.(string); wire.RestartAt != after {
			return errors.New("preview parameters.restartAt must match change.after")
		}
		return nil
	case FamilyDeploymentPodTemplateLabel, FamilyServiceSelectorLabel:
		params, err := DecodeLabelParams(raw, spec.Family == FamilyDeploymentPodTemplateLabel)
		if err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		fc := change.(FieldChange)
		after, ok := fc.After.(string)
		if !ok || params.LabelValue != after {
			return errors.New("preview parameters.labelValue must match change.after")
		}
		expectedField := `spec.selector[` + strconv.Quote(params.LabelKey) + `]`
		if spec.Family == FamilyDeploymentPodTemplateLabel {
			expectedField = `spec.template.metadata.labels[` + strconv.Quote(params.LabelKey) + `]`
		}
		if fc.Field != expectedField {
			return fmt.Errorf("preview change.field %q does not match parameters.labelKey %q", fc.Field, params.LabelKey)
		}
		return nil
	case FamilyDeploymentContainerResources:
		params, err := DecodeContainerResourcesParams(raw)
		if err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		fc := change.(FieldChange)
		after, ok := fc.After.(map[string]any)
		field := `spec.template.spec.containers[name=` + strconv.Quote(params.Container) + `].resources`
		if !ok || fc.Field != field ||
			(params.Request != "" && after["request"] != string(params.Request)) ||
			(params.Limit != "" && after["limit"] != string(params.Limit)) {
			return errors.New("preview parameters do not match the container resource change")
		}
		return nil
	case FamilyDeploymentRollback:
		params, err := DecodeRollbackParams(raw)
		if err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		c := change.(DeploymentRollbackPreviewChange)
		if params.Revision != c.Revision {
			return errors.New("preview parameters.revision must match change.revision")
		}
		return nil
	case FamilyCronJobTrigger:
		params, err := DecodeCronJobTriggerExecuteParams(raw)
		if err != nil {
			return fmt.Errorf("preview parameters: %w", err)
		}
		c := change.(CronJobTriggerPreviewChange)
		if params.JobName != c.JobName {
			return errors.New("preview parameters.jobName must match change.jobName")
		}
		return nil
	default:
		return fmt.Errorf("actionId %q is not supported", spec.ID)
	}
}

// NewActionPreview builds a preview checked by the same decoder its consumers use.
func NewActionPreview(actionID ActionID, target ObservedTarget, parameters any, previewToken string, change any) (ActionPreview, error) {
	rawParams, err := MarshalRawJSON(parameters)
	if err != nil {
		return ActionPreview{}, err
	}
	rawChange, err := json.Marshal(change)
	if err != nil {
		return ActionPreview{}, err
	}
	preview := ActionPreview{ActionID: actionID, Target: target, Parameters: rawParams, PreviewToken: previewToken, Change: rawChange}
	if _, err := preview.DecodeChange(); err != nil {
		return ActionPreview{}, err
	}
	return preview, nil
}

// NewActionExecuteResult builds a receipt checked by the same decoder its consumers use.
func NewActionExecuteResult(actionID ActionID, target ObservedTarget, outcome ActionOutcome, result any) (ActionExecuteResult, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return ActionExecuteResult{}, err
	}
	receipt := ActionExecuteResult{ActionID: actionID, Target: target, Outcome: outcome, Result: raw}
	if _, err := receipt.DecodeResult(); err != nil {
		return ActionExecuteResult{}, err
	}
	return receipt, nil
}

// DecodeChange decodes and validates p.Change into the concrete preview change
// struct determined by p.ActionID, accepting additive response fields while
// strictly checking duplicate keys, executable parameters, and invariants.
func (p ActionPreview) DecodeChange() (any, error) {
	spec, ok := LookupByID(p.ActionID)
	if !ok || !spec.Reviewable {
		return nil, fmt.Errorf("actionId %q is not a supported previewable action", p.ActionID)
	}
	if err := ValidateObservedTarget(spec, p.Target); err != nil {
		return nil, err
	}
	if err := ValidatePreviewToken(p.PreviewToken); err != nil {
		return nil, err
	}

	var decoded any
	switch spec.Family {
	case FamilyScale, FamilyDeploymentPause, FamilyCronJobSuspend, FamilyRestart, FamilyDeploymentPodTemplateLabel, FamilyServiceSelectorLabel, FamilyDeploymentContainerResources:
		var c FieldChange
		if err := decodeAdditiveJSONObject(p.Change, "action preview change", &c); err != nil {
			return nil, err
		}
		if err := validateFieldChange(spec, c); err != nil {
			return nil, err
		}
		decoded = c
	case FamilyDeploymentRollback:
		var c DeploymentRollbackPreviewChange
		if err := decodeAdditiveJSONObject(p.Change, "action preview change", &c); err != nil {
			return nil, err
		}
		if err := validateRollbackPreviewChange(c); err != nil {
			return nil, err
		}
		decoded = c
	case FamilyCronJobTrigger:
		var c CronJobTriggerPreviewChange
		if err := decodeAdditiveJSONObject(p.Change, "action preview change", &c); err != nil {
			return nil, err
		}
		if err := validateTriggerPreviewChange(c); err != nil {
			return nil, err
		}
		decoded = c
	case FamilyPodEvict:
		var c PodEvictPreviewChange
		if err := decodeAdditiveJSONObject(p.Change, "action preview change", &c); err != nil {
			return nil, err
		}
		if err := validateEvictPreviewChange(c); err != nil {
			return nil, err
		}
		decoded = c
	default:
		return nil, fmt.Errorf("actionId %q is not a supported previewable action", p.ActionID)
	}

	if err := validatePreviewParameters(spec, p.Parameters, decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// DecodeResult decodes and validates r.Result into the concrete execute result
// struct determined by r.ActionID, accepting additive response fields while
// strictly checking duplicate keys, outcome, and result invariants.
func (r ActionExecuteResult) DecodeResult() (any, error) {
	spec, ok := LookupByID(r.ActionID)
	if !ok || !spec.Reviewable {
		return nil, fmt.Errorf("actionId %q is not a supported executable action", r.ActionID)
	}
	if err := ValidateObservedTarget(spec, r.Target); err != nil {
		return nil, err
	}
	wantOutcome, ok := ExpectedOutcome(spec)
	if !ok || r.Outcome != wantOutcome {
		return nil, fmt.Errorf("action %q requires outcome %q, got %q", r.ActionID, wantOutcome, r.Outcome)
	}

	switch spec.Family {
	case FamilyScale, FamilyDeploymentPause, FamilyCronJobSuspend, FamilyRestart, FamilyDeploymentPodTemplateLabel, FamilyServiceSelectorLabel, FamilyDeploymentContainerResources:
		var out FieldChangeResult
		if err := decodeAdditiveJSONObject(r.Result, "action execute result", &out); err != nil {
			return nil, err
		}
		if err := validateFieldChangeResult(spec, out); err != nil {
			return nil, err
		}
		return out, nil
	case FamilyDeploymentRollback:
		var out DeploymentRollbackResult
		if err := decodeAdditiveJSONObject(r.Result, "action execute result", &out); err != nil {
			return nil, err
		}
		if err := validateRollbackResult(out); err != nil {
			return nil, err
		}
		return out, nil
	case FamilyCronJobTrigger:
		var out CronJobTriggerResult
		if err := decodeAdditiveJSONObject(r.Result, "action execute result", &out); err != nil {
			return nil, err
		}
		if err := validateTriggerResult(r.Target, out); err != nil {
			return nil, err
		}
		return out, nil
	case FamilyPodEvict:
		var out PodEvictResult
		if err := decodeAdditiveJSONObject(r.Result, "action execute result", &out); err != nil {
			return nil, err
		}
		if err := validateEvictResult(r.Target, out); err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, fmt.Errorf("actionId %q is not a supported executable action", r.ActionID)
	}
}

// DecodeActionPreview decodes a JSON preview response (allowing additive fields
// while rejecting duplicate keys, invalid parameters, and violated invariants)
// and returns both the envelope and its concrete Change payload.
func DecodeActionPreview(data []byte) (ActionPreview, any, error) {
	var env ActionPreview
	if err := decodeAdditiveJSONObject(data, "action preview", &env); err != nil {
		return ActionPreview{}, nil, err
	}
	change, err := env.DecodeChange()
	if err != nil {
		return ActionPreview{}, nil, err
	}
	return env, change, nil
}

// DecodeActionExecuteResult decodes a JSON execute response (allowing additive
// fields while rejecting duplicate keys, wrong outcomes, and violated
// invariants) and returns both the envelope and its concrete Result payload.
func DecodeActionExecuteResult(data []byte) (ActionExecuteResult, any, error) {
	var env ActionExecuteResult
	if err := decodeAdditiveJSONObject(data, "action execute result", &env); err != nil {
		return ActionExecuteResult{}, nil, err
	}
	res, err := env.DecodeResult()
	if err != nil {
		return ActionExecuteResult{}, nil, err
	}
	return env, res, nil
}

// DecodeActionAccessResponse decodes a JSON access preflight response, allowing
// additive fields while rejecting duplicate keys and invalid verdicts.
func DecodeActionAccessResponse(data []byte) (ActionAccessResponse, error) {
	var resp ActionAccessResponse
	if err := decodeAdditiveJSONObject(data, "action access response", &resp); err != nil {
		return ActionAccessResponse{}, err
	}
	if _, ok := ParseActionID(resp.ActionID); !ok {
		return ActionAccessResponse{}, fmt.Errorf("invalid actionId %q", resp.ActionID)
	}
	switch resp.Access {
	case AccessAllowed, AccessDenied, AccessUnknown:
		return resp, nil
	default:
		return ActionAccessResponse{}, fmt.Errorf("invalid access verdict %q", resp.Access)
	}
}

// MarshalRawJSON marshals v into canonical compact json.RawMessage, or returns
// nil if v is nil or NoParams.
func MarshalRawJSON(v any) (json.RawMessage, error) {
	if isNoParamsValue(v) {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil, nil
	}
	return b, nil
}
