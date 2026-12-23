package resourceactions

import (
	"encoding/json"

	"github.com/skyhook-io/radar/pkg/auth"
)

const (
	// ContractVersion is the wire contract version advertised in capabilities
	// and the static catalog.
	ContractVersion = 1

	// DigestPrefix prefixes every v1 canonical preview digest.
	DigestPrefix = "v1:sha256:"
)

// TargetScope specifies whether an action targets a namespaced or cluster-scoped resource.
type TargetScope string

const (
	ScopeNamespaced TargetScope = "namespaced"
	ScopeCluster    TargetScope = "cluster"
)

// ReviewedActionsCapability is published under GET /api/capabilities so
// embedded UIs and Hub can detect reviewed-action support before calling D4 routes.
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
	Observe          bool           `json:"observe"`
}

// TargetRef identifies the target resource in a request body. Group and Kind
// live in the URL path, never in the body.
type TargetRef struct {
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// ResolvedTarget identifies the live Kubernetes target resolved during preview.
type ResolvedTarget struct {
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	APIVersion string `json:"apiVersion"`
}

// ObjectRef identifies a Kubernetes object affected by an action.
type ObjectRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name,omitempty"`
	UID        string `json:"uid,omitempty"`
}

// CallerIdentity echoes the Kubernetes principal or auth-disabled request-local
// identity used for preview or a fresh execute call.
type CallerIdentity struct {
	User   string   `json:"user"`
	Groups []string `json:"groups"`
}

func (c CallerIdentity) MarshalJSON() ([]byte, error) {
	groups := c.Groups
	if groups == nil {
		groups = []string{}
	}
	return json.Marshal(struct {
		User   string   `json:"user"`
		Groups []string `json:"groups"`
	}{
		User:   c.User,
		Groups: groups,
	})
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
	Target TargetRef `json:"target"`
}

// AccessResponse is returned by POST /api/resource-actions/{group}/{kind}/{verb}/access.
type AccessResponse struct {
	Access AccessVerdict `json:"access"`
	// ReasonCode says why a denied verdict is denied when Radar's
	// constrained impersonation refused it: radar_ceiling,
	// identity_unsupported or impersonation_unavailable. Empty for the
	// caller's own permissions.
	ReasonCode string `json:"reasonCode,omitempty"`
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
// Known absence serializes with literal "value": null; incomplete facts omit
// "value" and carry "reason".
type Fact struct {
	State  FactState       `json:"state"`
	Value  json.RawMessage `json:"value,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

func (f Fact) MarshalJSON() ([]byte, error) {
	switch f.State {
	case FactStateKnown:
		return json.Marshal(struct {
			State FactState       `json:"state"`
			Value json.RawMessage `json:"value"`
		}{
			State: f.State,
			Value: f.Value,
		})
	case FactStateIncomplete:
		return json.Marshal(struct {
			State  FactState `json:"state"`
			Reason string    `json:"reason,omitempty"`
		}{
			State:  f.State,
			Reason: f.Reason,
		})
	default:
		type rawFact Fact
		return json.Marshal(rawFact(f))
	}
}

// WarningSeverity classifies preview warnings. Response enums are open to
// readers; clients should treat unknown warning severities as blocking auto-execute.
type WarningSeverity string

const (
	WarningSeverityWarn WarningSeverity = "warn"
)

// Warning surfaces non-digest context or caveats discovered during preview.
type Warning struct {
	Code     string          `json:"code"`
	Severity WarningSeverity `json:"severity"`
	Message  string          `json:"message"`
}

// FromPreview is the copy-through block linking preview to execute and observe.
// Preconditions are opaque JSON values owned by Radar; clients echo them
// verbatim without inspecting or choosing guard mechanics.
type FromPreview struct {
	Digest        string            `json:"digest"`
	ActionVersion int               `json:"actionVersion"`
	APIVersion    string            `json:"apiVersion"`
	Preconditions []json.RawMessage `json:"preconditions"`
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
// Status 200 carries applied|noop with effects ([] for noop) and executedAs
// when known (omitted on recovered replays where Kubernetes evidence does not
// attribute the original actor). Status 202 carries accepted with executedAs
// for fresh calls and without effects.
type ExecuteResponse struct {
	ExecutionID string          `json:"executionId"`
	Outcome     ExecuteOutcome  `json:"outcome"`
	ExecutedAs  *CallerIdentity `json:"executedAs,omitempty"`
	Effects     []Effect        `json:"effects,omitempty"`
}

func (r ExecuteResponse) MarshalJSON() ([]byte, error) {
	if r.Outcome == OutcomeAccepted {
		return json.Marshal(struct {
			ExecutionID string          `json:"executionId"`
			Outcome     ExecuteOutcome  `json:"outcome"`
			ExecutedAs  *CallerIdentity `json:"executedAs,omitempty"`
		}{
			ExecutionID: r.ExecutionID,
			Outcome:     r.Outcome,
			ExecutedAs:  r.ExecutedAs,
		})
	}
	effects := r.Effects
	if effects == nil {
		effects = []Effect{}
	}
	return json.Marshal(struct {
		ExecutionID string          `json:"executionId"`
		Outcome     ExecuteOutcome  `json:"outcome"`
		ExecutedAs  *CallerIdentity `json:"executedAs,omitempty"`
		Effects     []Effect        `json:"effects"`
	}{
		ExecutionID: r.ExecutionID,
		Outcome:     r.Outcome,
		ExecutedAs:  r.ExecutedAs,
		Effects:     effects,
	})
}

// DispatchObserveState reports whether /observe found matching dispatch evidence.
// Absent evidence (ObserveStateUnknown) does not imply the original write failed;
// Terminal: true with ObserveStateUnknown means the sole evidence carrier is gone
// or replaced so polling will never observe matching evidence.
type DispatchObserveState string

const (
	ObserveStateLanded  DispatchObserveState = "landed"
	ObserveStateUnknown DispatchObserveState = "unknown"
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
}

// RetryPolicy tells callers whether and how an error may be retried.
type RetryPolicy string

const (
	RetryNone      RetryPolicy = "none"
	RetryLater     RetryPolicy = "later"
	RetryReapprove RetryPolicy = "reapprove"
)

// DispatchState states whether a write may have been dispatched to Kubernetes
// by the failing request itself. On read-only /observe errors, "not_dispatched"
// refers only to that read request and implies nothing about the original write.
// Response enums are open to readers; unknown values must be treated as "unknown".
type DispatchState string

const (
	DispatchNotDispatched DispatchState = "not_dispatched"
	DispatchUnknown       DispatchState = "unknown"
	// DispatchPartial: writes were dispatched, and the error's Partial block
	// accounts for every object the action left unchanged. It is never safe to
	// resend; a client that does not know it reads it as unknown.
	DispatchPartial DispatchState = "partial"
)

// ErrorCode classifies Resource Actions error responses. Response enums are
// open to readers; unknown codes should be handled using retry and dispatch.
type ErrorCode string

const (
	ErrCodeInvalidRequest         ErrorCode = "invalid_request"
	ErrCodeConnectionChanged      ErrorCode = "connection_changed"
	ErrCodePreviewRequired        ErrorCode = "preview_required"
	ErrCodeIdentityRequired       ErrorCode = "identity_required"
	ErrCodeForbidden              ErrorCode = "forbidden"
	ErrCodeActionNotFound         ErrorCode = "action_not_found"
	ErrCodeTargetNotFound         ErrorCode = "target_not_found"
	ErrCodePreviewMismatch        ErrorCode = "preview_mismatch"
	ErrCodeTargetReplaced         ErrorCode = "target_replaced"
	ErrCodeActionVersionMismatch  ErrorCode = "action_version_mismatch"
	ErrCodeAPIVersionUnavailable  ErrorCode = "api_version_unavailable"
	ErrCodeExecutionConflict      ErrorCode = "execution_conflict"
	ErrCodeActionNotApplicable    ErrorCode = "action_not_applicable"
	ErrCodeTemporarilyUnavailable ErrorCode = "temporarily_unavailable"
	ErrCodeDispatchUnknown        ErrorCode = "dispatch_unknown"
	ErrCodePartiallyApplied       ErrorCode = "partially_applied"
)

// ErrorResponse is the uniform JSON error envelope returned by all D4 endpoints.
type ErrorResponse struct {
	Code        ErrorCode     `json:"code"`
	Message     string        `json:"message"`
	Retry       RetryPolicy   `json:"retry"`
	ExecutionID string        `json:"executionId,omitempty"`
	Dispatch    DispatchState `json:"dispatch"`
	// ReasonCode says why the action was refused when Radar's constrained
	// impersonation refused it, with AccessResponse's values. Empty
	// otherwise.
	ReasonCode string `json:"reasonCode,omitempty"`
	// Ceiling names what the operator would grant for Radar's ceiling to
	// allow the action, when ReasonCode is radar_ceiling and Radar could
	// name it.
	Ceiling *auth.CeilingNeed `json:"ceiling,omitempty"`
	// Partial is set only with dispatch "partial".
	Partial *PartialOutcome `json:"partial,omitempty"`
}

// MaxPartialRemaining caps PartialOutcome.Remaining; RemainingTotal keeps the full count.
const MaxPartialRemaining = 100

// PartialOutcome lists the objects a partially applied action left unchanged,
// sorted by namespace and name.
type PartialOutcome struct {
	Remaining      []RemainingObject `json:"remaining"`
	RemainingTotal int               `json:"remainingTotal"`
}

// RemainingObject is one object a partially applied action left unchanged, and why.
type RemainingObject struct {
	Object ObjectRef      `json:"object"`
	State  RemainingState `json:"state"`
	// Reason is Radar's own explanation, never Kubernetes error text.
	Reason string `json:"reason,omitempty"`
}

// RemainingState says why an object remains. Response enums are open to
// readers; an unknown state means only that the object remains.
type RemainingState string

const (
	// RemainingPDBBlocked: every eviction attempt was refused by a
	// PodDisruptionBudget until the deadline; no eviction landed.
	RemainingPDBBlocked RemainingState = "pdb_blocked"
	// RemainingTerminating: the drain evicted the Pod or found it already
	// being deleted, and it was still being deleted on the node at the deadline.
	RemainingTerminating RemainingState = "terminating"
	// RemainingLeftInPlace: the chosen options skip the Pod; Reason says why.
	RemainingLeftInPlace RemainingState = "left_in_place"
	// RemainingNotAttempted: the deadline passed before the eviction was sent.
	RemainingNotAttempted RemainingState = "not_attempted"
)

// ServiceSelectorParams replaces one existing selector value and names the intended backend.
type ServiceSelectorParams struct {
	Deployment string `json:"deployment"`
	Key        string `json:"key"`
	Value      string `json:"value"`
}

// ScaleParams are the closed parameters for scale actions.
type ScaleParams struct {
	Replicas int32 `json:"replicas"`
}

// KEDAPauseParams are the closed parameters for pausing a ScaledObject. Nil
// Replicas holds no fixed count and clears one already set.
type KEDAPauseParams struct {
	Replicas *int32 `json:"replicas,omitempty"`
}

// DrainParams are the closed parameters for Node drain. Omitted fields are
// false, the same defaults as the drain plan.
type DrainParams struct {
	Force              bool `json:"force"`
	DeleteEmptyDirData bool `json:"deleteEmptyDirData"`
}

// RollbackParams are the closed parameters for Deployment rollback.
type RollbackParams struct {
	Revision int64 `json:"revision"`
}

const (
	// WorkloadContainerTypeRegular identifies an entry in spec.template.spec.containers.
	WorkloadContainerTypeRegular = "container"
	// WorkloadContainerTypeInit identifies an entry in spec.template.spec.initContainers.
	WorkloadContainerTypeInit = "initContainer"
)

// SetImageUpdate specifies one container or initContainer image target in
// workload set-images parameters (strictly without previousImage).
type SetImageUpdate struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Image string `json:"image"`
}

// SetImagesParams are the closed parameters for workload set-images actions.
// Updates are deterministically ordered by (type, name) during decoding.
type SetImagesParams struct {
	Updates []SetImageUpdate `json:"updates"`
}
