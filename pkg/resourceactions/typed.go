package resourceactions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// MaxRollbackChangedPaths bounds the display-safe path list in a
	// Deployment rollback preview.
	MaxRollbackChangedPaths = 32
	// MaxEvictDisruptionBudgets bounds the matching PodDisruptionBudget name
	// list in a Pod eviction preview.
	MaxEvictDisruptionBudgets = 16
)

// Stable wire error_code values emitted by Radar's reviewed action endpoints
// and consumed by Radar Hub's typed-review client.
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

// ReviewedTarget identifies the verified original Kubernetes object as observed
// prior to mutation for a typed reviewed action preview or execute call.
// Group is the canonical API group ("" for the core API group).
// On execute responses, ResourceVersion and Generation retain the pre-write
// reviewed source; any post-write stored version lives on the action-specific
// result payload (for example DeploymentRollbackResult).
type ReviewedTarget struct {
	Group           string `json:"group"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation,omitempty"`
}

// TypedReviewPreview is the wire response envelope for
// POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/preview.
// ActionID is the sole discriminator for the concrete payload in Change.
type TypedReviewPreview struct {
	ActionID    ActionID        `json:"actionId"`
	Target      ReviewedTarget  `json:"target"`
	ReviewToken string          `json:"reviewToken"`
	Change      json.RawMessage `json:"change"`
}

// TypedReviewExecuteResult is the wire response envelope for
// POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/execute.
// Target remains the verified original pre-write source object; ActionID is the
// sole discriminator for the concrete payload in Result.
type TypedReviewExecuteResult struct {
	ActionID ActionID        `json:"actionId"`
	Target   ReviewedTarget  `json:"target"`
	Result   json.RawMessage `json:"result"`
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
type CronJobTriggerResult struct {
	JobNamespace  string `json:"jobNamespace"`
	JobName       string `json:"jobName"`
	JobUID        string `json:"jobUID"`
	PayloadDigest string `json:"payloadDigest"`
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

func validateReviewToken(token string) error {
	if len(token) != 2*sha256.Size {
		return errors.New("reviewToken must be a 64-character hex sha256 digest")
	}
	if _, err := hex.DecodeString(token); err != nil {
		return errors.New("reviewToken must be a 64-character hex sha256 digest")
	}
	return nil
}

func validateTypedTarget(actionID ActionID, target ReviewedTarget) error {
	spec, ok := LookupByID(actionID)
	if !ok || !spec.Reviewable || spec.ReviewRoute != ReviewRouteTyped {
		return fmt.Errorf("actionId %q does not use the typed review route", actionID)
	}
	if target.Group != spec.Target.Group || target.Kind != spec.Target.Kind {
		return fmt.Errorf("target %q/%q does not match actionId %q", target.Group, target.Kind, actionID)
	}
	if strings.TrimSpace(target.Namespace) == "" || strings.TrimSpace(target.Name) == "" {
		return errors.New("target namespace and name are required")
	}
	if strings.TrimSpace(target.UID) == "" || strings.TrimSpace(target.ResourceVersion) == "" {
		return errors.New("target uid and resourceVersion are required")
	}
	if target.Generation < 0 {
		return errors.New("target generation must be non-negative")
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
		if strings.TrimSpace(p) == "" {
			return errors.New("rollback preview changedPaths must not contain empty entries")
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

func validateTriggerResult(target ReviewedTarget, r CronJobTriggerResult) error {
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

func validateEvictResult(_ ReviewedTarget, r PodEvictResult) error {
	if !r.Accepted {
		return errors.New("evict result accepted must be true on success")
	}
	return nil
}

// NewTypedReviewPreview constructs a validated TypedReviewPreview envelope,
// ensuring change has the exact concrete type for actionID.
func NewTypedReviewPreview(actionID ActionID, target ReviewedTarget, reviewToken string, change any) (TypedReviewPreview, error) {
	if err := validateTypedTarget(actionID, target); err != nil {
		return TypedReviewPreview{}, err
	}
	if err := validateReviewToken(reviewToken); err != nil {
		return TypedReviewPreview{}, err
	}
	switch actionID {
	case ActionDeploymentRollback:
		c, ok := change.(DeploymentRollbackPreviewChange)
		if !ok {
			return TypedReviewPreview{}, fmt.Errorf("action %q requires DeploymentRollbackPreviewChange, got %T", actionID, change)
		}
		if err := validateRollbackPreviewChange(c); err != nil {
			return TypedReviewPreview{}, err
		}
	case ActionCronJobTrigger:
		c, ok := change.(CronJobTriggerPreviewChange)
		if !ok {
			return TypedReviewPreview{}, fmt.Errorf("action %q requires CronJobTriggerPreviewChange, got %T", actionID, change)
		}
		if err := validateTriggerPreviewChange(c); err != nil {
			return TypedReviewPreview{}, err
		}
	case ActionPodEvict:
		c, ok := change.(PodEvictPreviewChange)
		if !ok {
			return TypedReviewPreview{}, fmt.Errorf("action %q requires PodEvictPreviewChange, got %T", actionID, change)
		}
		if err := validateEvictPreviewChange(c); err != nil {
			return TypedReviewPreview{}, err
		}
	default:
		return TypedReviewPreview{}, fmt.Errorf("actionId %q does not use the typed review route", actionID)
	}
	raw, err := json.Marshal(change)
	if err != nil {
		return TypedReviewPreview{}, err
	}
	return TypedReviewPreview{
		ActionID:    actionID,
		Target:      target,
		ReviewToken: reviewToken,
		Change:      raw,
	}, nil
}

// NewTypedReviewExecuteResult constructs a validated TypedReviewExecuteResult
// envelope, ensuring result has the exact concrete type for actionID.
func NewTypedReviewExecuteResult(actionID ActionID, target ReviewedTarget, result any) (TypedReviewExecuteResult, error) {
	if err := validateTypedTarget(actionID, target); err != nil {
		return TypedReviewExecuteResult{}, err
	}
	switch actionID {
	case ActionDeploymentRollback:
		r, ok := result.(DeploymentRollbackResult)
		if !ok {
			return TypedReviewExecuteResult{}, fmt.Errorf("action %q requires DeploymentRollbackResult, got %T", actionID, result)
		}
		if err := validateRollbackResult(r); err != nil {
			return TypedReviewExecuteResult{}, err
		}
	case ActionCronJobTrigger:
		r, ok := result.(CronJobTriggerResult)
		if !ok {
			return TypedReviewExecuteResult{}, fmt.Errorf("action %q requires CronJobTriggerResult, got %T", actionID, result)
		}
		if err := validateTriggerResult(target, r); err != nil {
			return TypedReviewExecuteResult{}, err
		}
	case ActionPodEvict:
		r, ok := result.(PodEvictResult)
		if !ok {
			return TypedReviewExecuteResult{}, fmt.Errorf("action %q requires PodEvictResult, got %T", actionID, result)
		}
		if err := validateEvictResult(target, r); err != nil {
			return TypedReviewExecuteResult{}, err
		}
	default:
		return TypedReviewExecuteResult{}, fmt.Errorf("actionId %q does not use the typed review route", actionID)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return TypedReviewExecuteResult{}, err
	}
	return TypedReviewExecuteResult{
		ActionID: actionID,
		Target:   target,
		Result:   raw,
	}, nil
}

// DecodeChange strictly decodes and validates p.Change into the concrete
// preview change struct determined by p.ActionID.
func (p TypedReviewPreview) DecodeChange() (any, error) {
	if err := validateTypedTarget(p.ActionID, p.Target); err != nil {
		return nil, err
	}
	if err := validateReviewToken(p.ReviewToken); err != nil {
		return nil, err
	}
	switch p.ActionID {
	case ActionDeploymentRollback:
		var c DeploymentRollbackPreviewChange
		if err := decodeStrictJSONObject(p.Change, "typed review change", &c); err != nil {
			return nil, err
		}
		if err := validateRollbackPreviewChange(c); err != nil {
			return nil, err
		}
		return c, nil
	case ActionCronJobTrigger:
		var c CronJobTriggerPreviewChange
		if err := decodeStrictJSONObject(p.Change, "typed review change", &c); err != nil {
			return nil, err
		}
		if err := validateTriggerPreviewChange(c); err != nil {
			return nil, err
		}
		return c, nil
	case ActionPodEvict:
		var c PodEvictPreviewChange
		if err := decodeStrictJSONObject(p.Change, "typed review change", &c); err != nil {
			return nil, err
		}
		if err := validateEvictPreviewChange(c); err != nil {
			return nil, err
		}
		return c, nil
	default:
		return nil, fmt.Errorf("actionId %q does not use the typed review route", p.ActionID)
	}
}

// DecodeResult strictly decodes and validates r.Result into the concrete
// execute result struct determined by r.ActionID.
func (r TypedReviewExecuteResult) DecodeResult() (any, error) {
	if err := validateTypedTarget(r.ActionID, r.Target); err != nil {
		return nil, err
	}
	switch r.ActionID {
	case ActionDeploymentRollback:
		var out DeploymentRollbackResult
		if err := decodeStrictJSONObject(r.Result, "typed review result", &out); err != nil {
			return nil, err
		}
		if err := validateRollbackResult(out); err != nil {
			return nil, err
		}
		return out, nil
	case ActionCronJobTrigger:
		var out CronJobTriggerResult
		if err := decodeStrictJSONObject(r.Result, "typed review result", &out); err != nil {
			return nil, err
		}
		if err := validateTriggerResult(r.Target, out); err != nil {
			return nil, err
		}
		return out, nil
	case ActionPodEvict:
		var out PodEvictResult
		if err := decodeStrictJSONObject(r.Result, "typed review result", &out); err != nil {
			return nil, err
		}
		if err := validateEvictResult(r.Target, out); err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, fmt.Errorf("actionId %q does not use the typed review route", r.ActionID)
	}
}

// DecodeTypedReviewPreview strictly decodes a JSON typed preview response and
// returns both the envelope and its concrete Change payload.
func DecodeTypedReviewPreview(data []byte) (TypedReviewPreview, any, error) {
	var env TypedReviewPreview
	if err := decodeStrictJSONObject(data, "typed review preview", &env); err != nil {
		return TypedReviewPreview{}, nil, err
	}
	change, err := env.DecodeChange()
	if err != nil {
		return TypedReviewPreview{}, nil, err
	}
	return env, change, nil
}

// DecodeTypedReviewExecuteResult strictly decodes a JSON typed execute response
// and returns both the envelope and its concrete Result payload.
func DecodeTypedReviewExecuteResult(data []byte) (TypedReviewExecuteResult, any, error) {
	var env TypedReviewExecuteResult
	if err := decodeStrictJSONObject(data, "typed review execute result", &env); err != nil {
		return TypedReviewExecuteResult{}, nil, err
	}
	res, err := env.DecodeResult()
	if err != nil {
		return TypedReviewExecuteResult{}, nil, err
	}
	return env, res, nil
}
