package resourceactions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	kjson "sigs.k8s.io/json"
)

const (
	// ContractVersion is the wire contract version advertised in capabilities
	// and the static catalog.
	ContractVersion = 1

	// DigestPrefix prefixes every v1 canonical preview digest.
	DigestPrefix = "v1:sha256:"

	// ExecutionIDAnnotation rides only on writes that already carry metadata
	// (native restart pod-template annotations and Radar-created objects).
	ExecutionIDAnnotation = "radar.skyhook.io/execution-id"

	// ActionProvenanceAnnotation pairs with ExecutionIDAnnotation to bind an
	// execution ID to its original action ID, target UID, and preview digest.
	ActionProvenanceAnnotation = "radar.skyhook.io/action-provenance"

	// MinScaleReplicas is the inclusive lower bound for scale requests.
	MinScaleReplicas int32 = 0
	// MaxScaleReplicas is the inclusive upper bound for scale requests.
	MaxScaleReplicas int32 = 10000

	maxExecutionIDLen = 128
)

// TargetScope specifies whether an action targets a namespaced or cluster-scoped resource.
type TargetScope string

const (
	ScopeNamespaced TargetScope = "namespaced"
	ScopeCluster    TargetScope = "cluster"
)

// ReviewedActionsCapability is published under GET /api/capabilities.
type ReviewedActionsCapability struct {
	ContractVersion int        `json:"contractVersion"`
	Actions         []ActionID `json:"actions"`
}

// CatalogResponse is returned by GET /api/resource-actions.
type CatalogResponse struct {
	ContractVersion int            `json:"contractVersion"`
	Actions         []CatalogEntry `json:"actions"`
}

// CatalogEntry describes one static, caller-independent reviewable action.
type CatalogEntry struct {
	ID               ActionID       `json:"id"`
	ActionVersion    int            `json:"actionVersion"`
	Family           Family         `json:"family"`
	Verb             string         `json:"verb"`
	Scope            TargetScope    `json:"scope"`
	ParametersSchema map[string]any `json:"parametersSchema"`
	Reviewable       bool           `json:"reviewable"`
	Observe          bool           `json:"observe"`
	EffectClasses    []string       `json:"effectClasses"`
}

// TargetRef identifies the target resource in a request body. Group and Kind
// live in the URL path, never in the body. APIVersion is reserved for future
// freeform actions.
type TargetRef struct {
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	APIVersion string `json:"apiVersion,omitempty"`
}

// ResolvedTarget identifies the live Kubernetes target resolved during preview.
type ResolvedTarget struct {
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	APIVersion string `json:"apiVersion"`
}

// ObjectRef identifies a Kubernetes object affected by or guarding an action.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name,omitempty"`
	UID        string `json:"uid,omitempty"`
}

// CallerIdentity echoes the Kubernetes principal used for a stage.
type CallerIdentity struct {
	User   string   `json:"user"`
	Groups []string `json:"groups"`
}

// AccessVerdict is the advisory SelfSubjectAccessReview verdict from /access.
type AccessVerdict string

const (
	AccessAllowed AccessVerdict = "allowed"
	AccessDenied  AccessVerdict = "denied"
	AccessUnknown AccessVerdict = "unknown"
)

// AccessRequest is the closed request body for POST /api/resource-actions/{group}/{kind}/{verb}/access.
type AccessRequest struct {
	Target        TargetRef `json:"target"`
	ActionVersion *int      `json:"actionVersion,omitempty"`
}

// AccessResponse is returned by POST /api/resource-actions/{group}/{kind}/{verb}/access.
type AccessResponse struct {
	ActionID      ActionID       `json:"actionId"`
	ActionVersion int            `json:"actionVersion"`
	Access        AccessVerdict  `json:"access"`
	CheckedAs     CallerIdentity `json:"checkedAs"`
}

// ChangeType classifies one planned mutation in preview.changes.
type ChangeType string

const (
	ChangeTypeUpdate ChangeType = "update"
	ChangeTypeCreate ChangeType = "create"
	ChangeTypeEvict  ChangeType = "evict"
)

// Delta describes one field transition within a Change.
type Delta struct {
	Path   string `json:"path"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// Change describes the planned effect on one Kubernetes object.
type Change struct {
	Object     ObjectRef  `json:"object"`
	ChangeType ChangeType `json:"changeType"`
	Deltas     []Delta    `json:"deltas"`
}

// FactState classifies whether a best-effort preview fact was observed.
type FactState string

const (
	FactStateKnown      FactState = "known"
	FactStateIncomplete FactState = "incomplete"
)

// Fact is one named best-effort preview fact (never included in the digest).
type Fact struct {
	State  FactState `json:"state"`
	Value  any       `json:"value,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// WarningSeverity distinguishes advisory warnings from blocking conditions.
type WarningSeverity string

const (
	WarningSeverityWarn   WarningSeverity = "warn"
	WarningSeverityBlocks WarningSeverity = "blocks"
)

// Warning surfaces non-digest context or caveats discovered during preview.
type Warning struct {
	Code     string          `json:"code"`
	Severity WarningSeverity `json:"severity"`
	Message  string          `json:"message"`
}

// PreconditionStrategy names how an action guards a write on the API server.
type PreconditionStrategy string

const (
	PreconditionResourceVersion PreconditionStrategy = "resource_version"
	PreconditionFieldTest       PreconditionStrategy = "field_test"
	PreconditionUIDOnly         PreconditionStrategy = "uid_only"
)

// FieldAssertion pins one JSON Pointer path and exact before-value for atomic JSON Patch test ops.
type FieldAssertion struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// Precondition is one opaque per-object write guard returned by preview and
// echoed verbatim by execute.
type Precondition struct {
	Object          ObjectRef            `json:"object"`
	Strategy        PreconditionStrategy `json:"strategy"`
	UID             string               `json:"uid"`
	ResourceVersion string               `json:"resourceVersion,omitempty"`
	FieldTests      []FieldAssertion     `json:"fieldTests,omitempty"`
}

// FromPreview is the copy-through block linking preview to execute and observe.
type FromPreview struct {
	Digest        string         `json:"digest"`
	ActionVersion int            `json:"actionVersion"`
	APIVersion    string         `json:"apiVersion"`
	Preconditions []Precondition `json:"preconditions"`
}

// PreviewRequest is the closed request body for POST /api/resource-actions/{group}/{kind}/{verb}/preview.
type PreviewRequest struct {
	Target        TargetRef       `json:"target"`
	Parameters    json.RawMessage `json:"parameters,omitempty"`
	ActionVersion *int            `json:"actionVersion,omitempty"`
}

// PreviewResponse is returned by POST /api/resource-actions/{group}/{kind}/{verb}/preview.
type PreviewResponse struct {
	ActionID      ActionID        `json:"actionId"`
	ActionVersion int             `json:"actionVersion"`
	Target        ResolvedTarget  `json:"target"`
	PreviewedAs   CallerIdentity  `json:"previewedAs"`
	Summary       string          `json:"summary"`
	Changes       []Change        `json:"changes"`
	Facts         map[string]Fact `json:"facts"`
	Warnings      []Warning       `json:"warnings"`
	Detail        any             `json:"detail,omitempty"`
	FromPreview   FromPreview     `json:"fromPreview"`
}

// ExecuteOutcome classifies the confirmed result of /execute.
type ExecuteOutcome string

const (
	OutcomeApplied  ExecuteOutcome = "applied"
	OutcomeNoop     ExecuteOutcome = "noop"
	OutcomeAccepted ExecuteOutcome = "accepted"
)

// Effect reports one persisted object produced or updated by /execute.
type Effect struct {
	Object          ObjectRef `json:"object"`
	ResourceVersion string    `json:"resourceVersion,omitempty"`
	Generation      int64     `json:"generation,omitempty"`
}

// ExecuteRequest is the closed request body for POST /api/resource-actions/{group}/{kind}/{verb}/execute.
type ExecuteRequest struct {
	Target      TargetRef       `json:"target"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	ExecutionID string          `json:"executionId"`
	FromPreview *FromPreview    `json:"fromPreview"`
}

// ExecuteResponse is returned by POST /api/resource-actions/{group}/{kind}/{verb}/execute.
// Status 200 carries applied|noop with effects; status 202 carries accepted.
type ExecuteResponse struct {
	ExecutionID string         `json:"executionId"`
	Outcome     ExecuteOutcome `json:"outcome"`
	ExecutedAs  CallerIdentity `json:"executedAs"`
	Effects     []Effect       `json:"effects,omitempty"`
}

// DispatchObserveState reports whether /observe found matching dispatch evidence.
type DispatchObserveState string

const (
	ObserveStateLanded   DispatchObserveState = "landed"
	ObserveStateAccepted DispatchObserveState = "accepted"
	ObserveStateUnknown  DispatchObserveState = "unknown"
)

// ObserveDispatch is the dispatch-evidence projection inside ObserveResponse.
type ObserveDispatch struct {
	State    DispatchObserveState `json:"state"`
	Terminal bool                 `json:"terminal"`
}

// ObserveRequest is the closed request body for POST /api/resource-actions/{group}/{kind}/{verb}/observe.
type ObserveRequest struct {
	ExecutionID string       `json:"executionId"`
	Target      TargetRef    `json:"target"`
	FromPreview *FromPreview `json:"fromPreview"`
}

// ObserveResponse is returned by POST /api/resource-actions/{group}/{kind}/{verb}/observe.
type ObserveResponse struct {
	ExecutionID string          `json:"executionId"`
	Dispatch    ObserveDispatch `json:"dispatch"`
	ObservedAs  CallerIdentity  `json:"observedAs"`
}

// RetryPolicy tells callers whether and how an error may be retried.
type RetryPolicy string

const (
	RetryNone                      RetryPolicy = "none"
	RetryLater                     RetryPolicy = "later"
	RetryReapprove                 RetryPolicy = "reapprove"
	RetryRefreshPreviewIfUnchanged RetryPolicy = "refresh_preview_if_unchanged"
)

// DispatchState states whether a write may have been dispatched to Kubernetes.
type DispatchState string

const (
	DispatchNotDispatched DispatchState = "not_dispatched"
	DispatchUnknown       DispatchState = "unknown"
	DispatchApplied       DispatchState = "applied"
)

// ErrorCode is the closed set of D4 resource-action error codes.
type ErrorCode string

const (
	ErrCodeInvalidRequest         ErrorCode = "invalid_request"
	ErrCodePreviewRequired        ErrorCode = "preview_required"
	ErrCodeIdentityRequired       ErrorCode = "identity_required"
	ErrCodeForbidden              ErrorCode = "forbidden"
	ErrCodeActionNotFound         ErrorCode = "action_not_found"
	ErrCodeTargetNotFound         ErrorCode = "target_not_found"
	ErrCodePreviewMismatch        ErrorCode = "preview_mismatch"
	ErrCodeTargetReplaced         ErrorCode = "target_replaced"
	ErrCodeActionVersionMismatch  ErrorCode = "action_version_mismatch"
	ErrCodeAPIVersionUnavailable  ErrorCode = "api_version_unavailable"
	ErrCodePreviewStale           ErrorCode = "preview_stale"
	ErrCodeExecutionConflict      ErrorCode = "execution_conflict"
	ErrCodeActionNotApplicable    ErrorCode = "action_not_applicable"
	ErrCodeTemporarilyUnavailable ErrorCode = "temporarily_unavailable"
	ErrCodeDispatchUnknown        ErrorCode = "dispatch_unknown"
)

// ErrorResponse is the uniform JSON error envelope returned by all D4 endpoints.
type ErrorResponse struct {
	Code        ErrorCode     `json:"code"`
	Message     string        `json:"message"`
	Retry       RetryPolicy   `json:"retry"`
	ExecutionID string        `json:"executionId,omitempty"`
	Dispatch    DispatchState `json:"dispatch"`
}

// ScaleParams are the closed parameters for scale actions.
type ScaleParams struct {
	Replicas int32 `json:"replicas"`
}

// RollbackParams are the closed parameters for Deployment rollback.
type RollbackParams struct {
	Revision int64 `json:"revision"`
}

// NoParams represents actions that accept no parameters.
type NoParams struct{}

// EmptyParametersSchema returns a closed JSON Schema rejecting any property.
func EmptyParametersSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           map[string]any{},
		"additionalProperties": false,
	}
}

// ScaleParametersSchema returns the closed JSON Schema for scale actions.
func ScaleParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"replicas": map[string]any{
				"type":    "integer",
				"minimum": MinScaleReplicas,
				"maximum": MaxScaleReplicas,
			},
		},
		"required":             []string{"replicas"},
		"additionalProperties": false,
	}
}

// RollbackParametersSchema returns the closed JSON Schema for Deployment rollback.
func RollbackParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"revision": map[string]any{
				"type":    "integer",
				"minimum": 1,
			},
		},
		"required":             []string{"revision"},
		"additionalProperties": false,
	}
}

// UnmarshalStrictObject decodes a single JSON object into dst, rejecting null,
// non-objects, trailing tokens, duplicate keys, and unknown fields.
func UnmarshalStrictObject(data []byte, dst any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("request body is required")
	}
	if trimmed[0] != '{' {
		return errors.New("request body must be a JSON object")
	}
	// Verify there is no trailing data beyond the first JSON value.
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if dec.More() {
		return errors.New("unexpected trailing data after JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return errors.New("unexpected trailing data after JSON object")
	}
	strictErrs, err := kjson.UnmarshalStrict(trimmed, dst)
	if err != nil {
		return err
	}
	if len(strictErrs) > 0 {
		return errors.Join(strictErrs...)
	}
	return nil
}

// ValidateTargetRef validates target scope and name rules (C8).
func ValidateTargetRef(target TargetRef, scope TargetScope) error {
	if strings.TrimSpace(target.Name) == "" || target.Name != strings.TrimSpace(target.Name) {
		return errors.New("target.name must be a non-empty string without leading or trailing whitespace")
	}
	if target.APIVersion != "" {
		return errors.New("target.apiVersion is reserved and not accepted by this action")
	}
	switch scope {
	case ScopeNamespaced:
		if strings.TrimSpace(target.Namespace) == "" || target.Namespace != strings.TrimSpace(target.Namespace) {
			return errors.New("target.namespace is required for namespaced actions")
		}
	case ScopeCluster:
		if target.Namespace != "" {
			return errors.New("target.namespace must be omitted for cluster-scoped actions")
		}
	default:
		return fmt.Errorf("unsupported target scope %q", scope)
	}
	return nil
}

// ValidateExecutionID validates a caller-supplied executionId.
func ValidateExecutionID(id string) error {
	if len(id) == 0 || len(id) > maxExecutionIDLen {
		return fmt.Errorf("executionId must be 1 to %d characters", maxExecutionIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':'
		if !valid {
			return fmt.Errorf("executionId contains disallowed character %q", c)
		}
	}
	return nil
}

// ValidateFromPreview checks structural validity of a copy-through FromPreview block.
func ValidateFromPreview(fp *FromPreview) error {
	if fp == nil {
		return errors.New("fromPreview is required")
	}
	if !strings.HasPrefix(fp.Digest, DigestPrefix) || len(fp.Digest) != len(DigestPrefix)+64 {
		return errors.New("fromPreview.digest must be a valid v1:sha256 digest")
	}
	for _, c := range fp.Digest[len(DigestPrefix):] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return errors.New("fromPreview.digest must contain lowercase hex")
		}
	}
	if fp.ActionVersion <= 0 {
		return errors.New("fromPreview.actionVersion must be a positive integer")
	}
	if strings.TrimSpace(fp.APIVersion) == "" {
		return errors.New("fromPreview.apiVersion is required")
	}
	if len(fp.Preconditions) == 0 {
		return errors.New("fromPreview.preconditions must not be empty")
	}
	for i, pre := range fp.Preconditions {
		if strings.TrimSpace(pre.UID) == "" {
			return fmt.Errorf("fromPreview.preconditions[%d].uid is required", i)
		}
		if strings.TrimSpace(pre.Object.APIVersion) == "" || strings.TrimSpace(pre.Object.Kind) == "" {
			return fmt.Errorf("fromPreview.preconditions[%d].object must specify apiVersion and kind", i)
		}
		switch pre.Strategy {
		case PreconditionResourceVersion:
			if strings.TrimSpace(pre.ResourceVersion) == "" {
				return fmt.Errorf("fromPreview.preconditions[%d].resourceVersion is required for strategy %q", i, pre.Strategy)
			}
			if len(pre.FieldTests) > 0 {
				return fmt.Errorf("fromPreview.preconditions[%d].fieldTests must be omitted for strategy %q", i, pre.Strategy)
			}
		case PreconditionFieldTest:
			if len(pre.FieldTests) == 0 {
				return fmt.Errorf("fromPreview.preconditions[%d].fieldTests is required for strategy %q", i, pre.Strategy)
			}
			if pre.ResourceVersion != "" {
				return fmt.Errorf("fromPreview.preconditions[%d].resourceVersion must be omitted for strategy %q", i, pre.Strategy)
			}
			for j, ft := range pre.FieldTests {
				if !strings.HasPrefix(ft.Path, "/") {
					return fmt.Errorf("fromPreview.preconditions[%d].fieldTests[%d].path must be a JSON pointer", i, j)
				}
			}
		case PreconditionUIDOnly:
			if pre.ResourceVersion != "" || len(pre.FieldTests) > 0 {
				return fmt.Errorf("fromPreview.preconditions[%d] must not carry resourceVersion or fieldTests for strategy %q", i, pre.Strategy)
			}
		default:
			return fmt.Errorf("fromPreview.preconditions[%d].strategy %q is not supported", i, pre.Strategy)
		}
	}
	return nil
}

// DecodeNoParams validates that parameters are omitted or an empty JSON object "{}".
func DecodeNoParams(raw json.RawMessage) (NoParams, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return NoParams{}, nil
	}
	if string(trimmed) == "null" {
		return NoParams{}, errors.New("parameters must be an object, not null")
	}
	var empty struct{}
	if err := UnmarshalStrictObject(trimmed, &empty); err != nil {
		return NoParams{}, fmt.Errorf("invalid parameters: %w", err)
	}
	return NoParams{}, nil
}

// DecodeScaleParams strictly decodes and validates ScaleParams.
func DecodeScaleParams(raw json.RawMessage) (ScaleParams, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ScaleParams{}, errors.New("parameters.replicas is required")
	}
	var payload struct {
		Replicas *json.RawMessage `json:"replicas"`
	}
	if err := UnmarshalStrictObject(trimmed, &payload); err != nil {
		return ScaleParams{}, fmt.Errorf("invalid parameters: %w", err)
	}
	if payload.Replicas == nil {
		return ScaleParams{}, errors.New("parameters.replicas is required")
	}
	n, err := parseStrictJSONInt64(*payload.Replicas)
	if err != nil {
		return ScaleParams{}, fmt.Errorf("parameters.replicas must be an integer: %w", err)
	}
	if n < int64(MinScaleReplicas) || n > int64(MaxScaleReplicas) {
		return ScaleParams{}, fmt.Errorf("parameters.replicas must be between %d and %d", MinScaleReplicas, MaxScaleReplicas)
	}
	return ScaleParams{Replicas: int32(n)}, nil
}

// DecodeRollbackParams strictly decodes and validates RollbackParams.
func DecodeRollbackParams(raw json.RawMessage) (RollbackParams, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return RollbackParams{}, errors.New("parameters.revision is required")
	}
	var payload struct {
		Revision *json.RawMessage `json:"revision"`
	}
	if err := UnmarshalStrictObject(trimmed, &payload); err != nil {
		return RollbackParams{}, fmt.Errorf("invalid parameters: %w", err)
	}
	if payload.Revision == nil {
		return RollbackParams{}, errors.New("parameters.revision is required")
	}
	n, err := parseStrictJSONInt64(*payload.Revision)
	if err != nil {
		return RollbackParams{}, fmt.Errorf("parameters.revision must be a positive integer: %w", err)
	}
	if n < 1 {
		return RollbackParams{}, errors.New("parameters.revision must be a positive integer")
	}
	return RollbackParams{Revision: n}, nil
}

func parseStrictJSONInt64(raw json.RawMessage) (int64, error) {
	s := string(bytes.TrimSpace(raw))
	if s == "" || strings.ContainsAny(s, "\"'.eE") {
		return 0, fmt.Errorf("got %s", s)
	}
	var n int64
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		return 0, err
	}
	if n > math.MaxInt64 || n < math.MinInt64 {
		return 0, errors.New("integer out of range")
	}
	return n, nil
}
