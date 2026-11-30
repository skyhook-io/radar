package resourceactions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// GVRResolver resolves a Kubernetes GroupVersionResource from discovery.
type GVRResolver func(group, kind, resource string) (schema.GroupVersionResource, bool)

// Permission describes one Kubernetes RBAC requirement evaluated by /access.
type Permission struct {
	Group       string
	Resource    string
	Subresource string
	Verb        string
}

// FactsCollector computes best-effort preview facts (such as autoscaler or
// gitops) using the live UID-verified object already read by Prepare, avoiding
// an extra cluster GET. Facts never enter the digest.
type FactsCollector func(ctx context.Context, def ActionDefinition, target pkgactions.ResolvedTarget, targetObj any) map[string]pkgactions.Fact

// ActionCall carries request-bound clients, target, caller identity, clock, and
// optional preview fact collector into a single engine invocation.
type ActionCall struct {
	Client       dynamic.Interface
	TypedClient  kubernetes.Interface
	ResolveGVR   GVRResolver
	Target       pkgactions.TargetRef
	Caller       pkgactions.CallerIdentity
	Now          time.Time
	CollectFacts FactsCollector
	// ExpectedUID is set during execute so Prepare can report target_replaced
	// before applicability checks when the target was recreated.
	ExpectedUID string
}

// PreparedAction is the output of shared Prepare, consumed by both Preview and Execute.
type PreparedAction struct {
	Target        pkgactions.ResolvedTarget
	Summary       string
	Changes       []pkgactions.Change
	Warnings      []pkgactions.Warning
	Detail        any
	Preconditions []Precondition
	DigestInput   DigestInput
	Noop          bool
	// TargetObject holds the live UID-verified object read by Prepare
	// (*unstructured.Unstructured or typed runtime object like *corev1.Pod).
	// It stays strictly internal (off the wire and outside pkg/resourceactions)
	// so preview fact collectors can reuse it without another cluster GET.
	TargetObject any
	// State holds private write inputs built by Prepare and dispatched directly
	// by Execute without re-crossing the wire.
	State any
}

// ExecuteResult is returned by an action's Dispatch or Replay handler.
// Replayed marks a matching duplicate receipt recovered during Dispatch (such
// as AlreadyExists on CronJob trigger) so Execute omits executedAs rather than
// attributing the current caller.
type ExecuteResult struct {
	Outcome  pkgactions.ExecuteOutcome
	Effects  []pkgactions.Effect
	Replayed bool
}

// EvidenceLookup is returned by an action's read-only Replay/evidence check.
// Matched reports verified attempt evidence; EvidenceDestroyed reports that the
// sole evidence carrier (for example, a native restart target workload) is gone
// or replaced with a different UID so /observe returns terminal unknown instead
// of polling forever. Execute ignores EvidenceDestroyed and falls through to
// Prepare so missing or replaced targets still report target_not_found or
// target_replaced.
type EvidenceLookup struct {
	Result            *ExecuteResult
	Matched           bool
	EvidenceDestroyed bool
}

// ActionDefinition binds one D4 reviewable action by its canonical ActionID.
// Key and Family are populated from the canonical Registry on Engine.Register.
type ActionDefinition struct {
	ID               ActionID
	Key              ActionKey
	ActionVersion    int
	Family           Family
	Scope            pkgactions.TargetScope
	NeedsTypedClient bool
	ParametersSchema func() map[string]any
	Permissions      []Permission
	ResolveGVR       func(resolver GVRResolver) (schema.GroupVersionResource, string, error)
	DecodeParams     func(raw json.RawMessage) (any, error)
	ValidateGuard    func(pre Precondition) error
	Prepare          func(ctx context.Context, call ActionCall, params any) (*PreparedAction, error)
	Replay           func(ctx context.Context, call ActionCall, digest string, pres []Precondition, executionID string) (EvidenceLookup, error)
	// ReplayPrepared optionally inspects the live UID-verified object already
	// fetched by Prepare for same-ID attempt evidence before digest comparison,
	// closing the checkReplay-to-Prepare race without another Kubernetes read.
	ReplayPrepared   func(prepared *PreparedAction, digest string, pres []Precondition, executionID string) (EvidenceLookup, error)
	Dispatch         func(ctx context.Context, call ActionCall, prepared *PreparedAction, digest string, pres []Precondition, executionID string) (*ExecuteResult, error)
	useSharedCatalog bool
}

// CatalogEntry builds the static, caller-independent D4 catalog entry for d.
func (d ActionDefinition) CatalogEntry() pkgactions.CatalogEntry {
	if d.useSharedCatalog {
		if entry, ok := pkgactions.LookupCatalogEntry(d.ID); ok {
			return entry
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{},
		"additionalProperties": false,
	}
	if d.ParametersSchema != nil {
		schema = d.ParametersSchema()
	}
	return pkgactions.CatalogEntry{
		ID:               d.ID,
		ActionVersion:    d.ActionVersion,
		Family:           d.Family,
		Verb:             d.Key.Verb,
		Scope:            d.Scope,
		ParametersSchema: schema,
		Observe:          d.Replay != nil,
	}
}

// ResolveTargetGVR resolves the action's GVR and apiVersion string.
func (d ActionDefinition) ResolveTargetGVR(resolver GVRResolver) (schema.GroupVersionResource, string, error) {
	if d.ResolveGVR != nil {
		return d.ResolveGVR(resolver)
	}
	if b, ok := resourceid.BuiltinForKind(d.Key.Kind); ok && b.Group == d.Key.Group && b.Version != "" {
		gvr := schema.GroupVersionResource{Group: b.Group, Version: b.Version, Resource: b.Resource}
		return gvr, gvr.GroupVersion().String(), nil
	}
	if resolver != nil {
		if gvr, ok := resolver(d.Key.Group, d.Key.Kind, ""); ok && gvr.Version != "" {
			return gvr, gvr.GroupVersion().String(), nil
		}
	}
	return schema.GroupVersionResource{}, "", ErrAPIVersionUnavailable("API version for " + string(d.ID) + " is not available in this cluster")
}

// Engine executes D4 catalog, preview, execute, and observe requests over the
// registered reviewable actions, sourcing canonical ID/Key/Family metadata from
// Registry.
type Engine struct {
	registry *Registry
	byID     map[ActionID]ActionDefinition
}

// NewEngine creates an empty D4 action engine backed by the default canonical Registry.
func NewEngine() *Engine {
	return &Engine{
		registry: Default(),
		byID:     make(map[ActionID]ActionDefinition),
	}
}

func (e *Engine) newAction(id ActionID) (ActionDefinition, error) {
	entry, ok := e.registry.LookupByID(id)
	if !ok {
		return ActionDefinition{}, fmt.Errorf("resourceactions: action %q is not registered in canonical Registry", id)
	}
	cat, ok := pkgactions.LookupCatalogEntry(id)
	if !ok {
		return ActionDefinition{}, fmt.Errorf("resourceactions: action %q is not in shared public catalog", id)
	}
	if entry.Family != cat.Family || entry.Key.Verb != cat.Verb {
		return ActionDefinition{}, fmt.Errorf("resourceactions: action %q metadata drifted between Registry (%s/%s) and public catalog (%s/%s)", id, entry.Family, entry.Key.Verb, cat.Family, cat.Verb)
	}
	return ActionDefinition{
		ID:               entry.ID,
		Key:              entry.Key,
		ActionVersion:    cat.ActionVersion,
		Family:           entry.Family,
		Scope:            cat.Scope,
		useSharedCatalog: true,
	}, nil
}

// Register adds one reviewable action definition keyed by its canonical ID in
// the Registry, populating Key and Family from that single source of truth.
func (e *Engine) Register(def ActionDefinition) error {
	if def.ID == "" && def.Key.Valid() {
		def.ID = def.Key.ID()
	}
	entry, ok := e.registry.LookupByID(def.ID)
	if !ok {
		return fmt.Errorf("resourceactions: action %q is not registered in canonical Registry", def.ID)
	}
	def.ID = entry.ID
	def.Key = entry.Key
	def.Family = entry.Family
	if def.ActionVersion <= 0 {
		def.ActionVersion = 1
	}
	if def.Scope == "" {
		def.Scope = pkgactions.ScopeNamespaced
	}
	if def.useSharedCatalog {
		cat, ok := pkgactions.LookupCatalogEntry(def.ID)
		if !ok {
			return fmt.Errorf("resourceactions: action %q is not in shared public catalog", def.ID)
		}
		if (def.Replay != nil) != cat.Observe {
			return fmt.Errorf("resourceactions: action %q observe mismatch: Replay!=nil is %v, catalog Observe is %v", def.ID, def.Replay != nil, cat.Observe)
		}
	}
	if _, dup := e.byID[def.ID]; dup {
		return fmt.Errorf("resourceactions: duplicate engine action %q", def.ID)
	}
	if def.Prepare == nil || def.Dispatch == nil {
		return fmt.Errorf("resourceactions: action %q requires Prepare and Dispatch", def.ID)
	}
	e.byID[def.ID] = def
	return nil
}

// Lookup returns the reviewable ActionDefinition for id.
func (e *Engine) Lookup(id ActionID) (ActionDefinition, bool) {
	def, ok := e.byID[id]
	return def, ok
}

// ActionIDs returns sorted ActionIDs registered in this engine.
func (e *Engine) ActionIDs() []ActionID {
	ids := make([]ActionID, 0, len(e.byID))
	for id := range e.byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Catalog returns the static, caller-independent D4 catalog sorted by ActionID.
func (e *Engine) Catalog() pkgactions.CatalogResponse {
	ids := e.ActionIDs()
	entries := make([]pkgactions.CatalogEntry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, e.byID[id].CatalogEntry())
	}
	return pkgactions.CatalogResponse{
		ContractVersion: pkgactions.ContractVersion,
		Actions:         entries,
	}
}

var (
	defaultEngineOnce sync.Once
	defaultEngine     *Engine
)

// DefaultEngine returns the process-wide D4 engine populated with all enabled
// reviewable actions.
func DefaultEngine() *Engine {
	defaultEngineOnce.Do(func() {
		defaultEngine = NewDefaultEngine()
	})
	return defaultEngine
}

// NewDefaultEngine constructs a fresh D4 engine populated with all enabled
// reviewable actions.
func NewDefaultEngine() *Engine {
	e := NewEngine()
	for _, register := range defaultEngineRegistrars {
		if err := register(e); err != nil {
			panic(err)
		}
	}
	return e
}

var defaultEngineRegistrars []func(*Engine) error

func registerEngineActions(fn func(*Engine) error) {
	defaultEngineRegistrars = append(defaultEngineRegistrars, fn)
}

// Preview prepares a read-only preview and canonical digest for def.
func (e *Engine) Preview(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.PreviewRequest) (*pkgactions.PreviewResponse, *Error) {
	if req.ActionVersion != nil && *req.ActionVersion != def.ActionVersion {
		return nil, ErrActionVersionMismatch(fmt.Sprintf("action %s is at version %d, requested %d", def.ID, def.ActionVersion, *req.ActionVersion))
	}
	if err := pkgactions.ValidateTargetRef(req.Target, def.Scope); err != nil {
		return nil, ErrInvalidRequest(err.Error())
	}
	params, err := decodeParams(def, req.Parameters)
	if err != nil {
		return nil, ErrInvalidRequest(err.Error())
	}
	if _, _, err := def.ResolveTargetGVR(call.ResolveGVR); err != nil {
		return nil, asActionError(err)
	}
	call.Target = req.Target
	if call.Now.IsZero() {
		call.Now = time.Now()
	}

	prepared, err := def.Prepare(ctx, call, params)
	if err != nil {
		return nil, asActionError(err)
	}
	digest, err := ComputeDigest(prepared.DigestInput)
	if err != nil {
		return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to compute preview digest", err)
	}
	rawPreconditions, err := MarshalPreconditions(prepared.Preconditions)
	if err != nil {
		return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to encode preview preconditions", err)
	}
	changes := prepared.Changes
	if changes == nil {
		changes = []pkgactions.Change{}
	}
	for i := range changes {
		if changes[i].Deltas == nil {
			changes[i].Deltas = []pkgactions.Delta{}
		}
	}
	warnings := prepared.Warnings
	if warnings == nil {
		warnings = []pkgactions.Warning{}
	}
	facts := map[string]pkgactions.Fact{}
	if call.CollectFacts != nil {
		if collected := call.CollectFacts(ctx, def, prepared.Target, prepared.TargetObject); len(collected) > 0 {
			facts = collected
		}
	}
	return &pkgactions.PreviewResponse{
		ActionID:      def.ID,
		ActionVersion: def.ActionVersion,
		Target:        prepared.Target,
		PreviewedAs:   normalizeCaller(call.Caller),
		Summary:       prepared.Summary,
		Changes:       changes,
		Facts:         facts,
		Warnings:      warnings,
		Detail:        prepared.Detail,
		FromPreview: pkgactions.FromPreview{
			Digest:        digest,
			ActionVersion: def.ActionVersion,
			APIVersion:    prepared.Target.APIVersion,
			Preconditions: rawPreconditions,
		},
	}, nil
}

// Execute verifies fromPreview, checks attempt evidence before preparing,
// re-runs Prepare under the acting caller, dispatches with the fresh prepared
// guard, and retries at most once on a demonstrably definitive RV-guarded
// Kubernetes conflict when UID and digest remain unchanged.
func (e *Engine) Execute(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.ExecuteRequest) (*pkgactions.ExecuteResponse, int, string, *Error) {
	pres, actionErr := validateExecutionEnvelope(def, call, req.Target, req.ExecutionID, req.FromPreview, "execute")
	if actionErr != nil {
		return nil, 0, actionErr.AuditOutcome, actionErr
	}
	params, err := decodeParams(def, req.Parameters)
	if err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}

	caller := normalizeCaller(call.Caller)
	call.Target = req.Target
	call.ExpectedUID = pres[0].UID
	if call.Now.IsZero() {
		call.Now = time.Now()
	}

	replayedResponse := func(result *ExecuteResult) (*pkgactions.ExecuteResponse, int, string) {
		return &pkgactions.ExecuteResponse{
			ExecutionID: req.ExecutionID,
			Outcome:     result.Outcome,
			Effects:     result.Effects,
		}, http.StatusOK, "replayed"
	}

	checkReplay := func() (*pkgactions.ExecuteResponse, int, string, *Error, bool) {
		if def.Replay == nil {
			return nil, 0, "", nil, false
		}
		ev, replayErr := def.Replay(ctx, call, req.FromPreview.Digest, pres, req.ExecutionID)
		if replayErr != nil {
			ae := asActionError(replayErr).WithExecutionID(req.ExecutionID)
			return nil, 0, ae.AuditOutcome, ae, true
		}
		if ev.Matched && ev.Result != nil {
			resp, status, outcome := replayedResponse(ev.Result)
			return resp, status, outcome, nil, true
		}
		return nil, 0, "", nil, false
	}

	// Inspect attempt-specific evidence BEFORE preparing or checking live state.
	// Recovered replies omit executedAs because Kubernetes markers do not record
	// who originally wrote the attempt; claiming the current caller would be false.
	if resp, status, outcome, replayErr, done := checkReplay(); done {
		return resp, status, outcome, replayErr
	}

	prepareAndVerify := func() (*PreparedAction, *pkgactions.ExecuteResponse, int, string, *Error) {
		prepared, err := def.Prepare(ctx, call, params)
		if err != nil {
			prepErr := asActionError(err).WithExecutionID(req.ExecutionID)
			if shouldRecheckReplayOnPrepareError(def, prepErr) {
				if resp, status, outcome, replayErr, done := checkReplay(); done {
					return nil, resp, status, outcome, replayErr
				}
			}
			return nil, nil, 0, prepErr.AuditOutcome, prepErr
		}
		if prepared.Target.UID != pres[0].UID {
			prepErr := ErrTargetReplaced("target object was replaced after preview").WithExecutionID(req.ExecutionID)
			if shouldRecheckReplayOnPrepareError(def, prepErr) {
				if resp, status, outcome, replayErr, done := checkReplay(); done {
					return nil, resp, status, outcome, replayErr
				}
			}
			return nil, nil, 0, prepErr.AuditOutcome, prepErr
		}
		if def.ReplayPrepared != nil {
			ev, replayErr := def.ReplayPrepared(prepared, req.FromPreview.Digest, pres, req.ExecutionID)
			if replayErr != nil {
				ae := asActionError(replayErr).WithExecutionID(req.ExecutionID)
				return nil, nil, 0, ae.AuditOutcome, ae
			}
			if ev.Matched && ev.Result != nil {
				resp, status, outcome := replayedResponse(ev.Result)
				return nil, resp, status, outcome, nil
			}
		}
		liveDigest, err := ComputeDigest(prepared.DigestInput)
		if err != nil {
			ae := ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to verify preview digest", err).WithExecutionID(req.ExecutionID)
			return nil, nil, 0, ae.AuditOutcome, ae
		}
		if liveDigest != req.FromPreview.Digest {
			if def.Replay != nil && def.ReplayPrepared == nil {
				if resp, status, outcome, replayErr, done := checkReplay(); done {
					return nil, resp, status, outcome, replayErr
				}
			}
			ae := ErrPreviewMismatch("target state or intended change no longer matches preview digest").WithExecutionID(req.ExecutionID)
			return nil, nil, 0, ae.AuditOutcome, ae
		}
		if err := validatePreparedPreconditions(pres, prepared.Preconditions); err != nil {
			ae := err.WithExecutionID(req.ExecutionID)
			return nil, nil, 0, ae.AuditOutcome, ae
		}
		return prepared, nil, 0, "", nil
	}

	prepared, replayResp, replayStatus, prepOutcome, prepErr := prepareAndVerify()
	if replayResp != nil || prepErr != nil {
		return replayResp, replayStatus, prepOutcome, prepErr
	}
	if prepared.Noop {
		return &pkgactions.ExecuteResponse{
			ExecutionID: req.ExecutionID,
			Outcome:     pkgactions.OutcomeNoop,
			ExecutedAs:  &caller,
			Effects:     []pkgactions.Effect{},
		}, http.StatusOK, "noop", nil
	}

	dispatchPres := prepared.Preconditions
	dispatchCtx := k8score.WithSingleAttemptWrite(ctx)
	targetDesc := formatTargetDesc(def.Key.Kind, call.Target.Namespace, call.Target.Name)
	result, err := def.Dispatch(dispatchCtx, call, prepared, req.FromPreview.Digest, dispatchPres, req.ExecutionID)
	if err != nil {
		firstErr := asDispatchError(err, targetDesc).WithExecutionID(req.ExecutionID)
		if !canRetryGuardedConflict(dispatchPres, firstErr) {
			return nil, 0, firstErr.AuditOutcome, firstErr
		}

		// Attempt 1 failed with a definitive Kubernetes 409 Conflict on an RV-guarded
		// write. Re-check replay evidence, re-prepare once with the fixed execute
		// clock, verify UID and digest, and retry at most once only when RV moved.
		if resp, status, outcome, replayErr, done := checkReplay(); done {
			return resp, status, outcome, replayErr
		}

		sentRV := dispatchPres[0].ResourceVersion
		prepared2, replayResp2, replayStatus2, prepOutcome2, prepErr2 := prepareAndVerify()
		if replayResp2 != nil || prepErr2 != nil {
			return replayResp2, replayStatus2, prepOutcome2, prepErr2
		}
		if prepared2.Preconditions[0].ResourceVersion == sentRV {
			// Consistent quorum GET still shows the exact RV that was sent, so the
			// 409 did not come from an etcd RV mismatch (e.g., admission webhook 409).
			// Treat as a non-retryable refusal rather than retrying or returning retry:later.
			refusal := ErrActionNotApplicable(
				"Kubernetes rejected the change for "+targetDesc,
				firstErr.Cause,
			).WithExecutionID(req.ExecutionID)
			return nil, 0, refusal.AuditOutcome, refusal
		}
		if prepared2.Noop {
			return &pkgactions.ExecuteResponse{
				ExecutionID: req.ExecutionID,
				Outcome:     pkgactions.OutcomeNoop,
				ExecutedAs:  &caller,
				Effects:     []pkgactions.Effect{},
			}, http.StatusOK, "noop", nil
		}

		result, err = def.Dispatch(dispatchCtx, call, prepared2, req.FromPreview.Digest, prepared2.Preconditions, req.ExecutionID)
		if err != nil {
			retryErr := asDispatchError(err, targetDesc).WithExecutionID(req.ExecutionID)
			return nil, 0, retryErr.AuditOutcome, retryErr
		}
	}

	status := http.StatusOK
	if result.Outcome == pkgactions.OutcomeAccepted {
		status = http.StatusAccepted
	}
	auditOutcome := string(result.Outcome)
	resp := &pkgactions.ExecuteResponse{
		ExecutionID: req.ExecutionID,
		Outcome:     result.Outcome,
	}
	if result.Replayed {
		auditOutcome = "replayed"
	} else {
		resp.ExecutedAs = &caller
	}
	if result.Outcome != pkgactions.OutcomeAccepted {
		resp.Effects = result.Effects
		if resp.Effects == nil {
			resp.Effects = []pkgactions.Effect{}
		}
	}
	return resp, status, auditOutcome, nil
}

// Observe inspects attempt-specific dispatch evidence without writing by
// reusing the action's read-only Replay evidence lookup.
func (e *Engine) Observe(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.ObserveRequest) (*pkgactions.ObserveResponse, *Error) {
	if def.Replay == nil {
		return nil, ErrActionNotApplicable("observe is not supported for action "+string(def.ID), nil).WithExecutionID(req.ExecutionID)
	}
	pres, actionErr := validateExecutionEnvelope(def, call, req.Target, req.ExecutionID, req.FromPreview, "observe")
	if actionErr != nil {
		return nil, observeErrorRetryHint(actionErr)
	}

	call.Target = req.Target
	if call.Now.IsZero() {
		call.Now = time.Now()
	}
	ev, err := def.Replay(ctx, call, req.FromPreview.Digest, pres, req.ExecutionID)
	if err != nil {
		return nil, observeErrorRetryHint(asActionError(err).WithExecutionID(req.ExecutionID))
	}
	dispatch := pkgactions.ObserveDispatch{State: pkgactions.ObserveStateUnknown, Terminal: ev.EvidenceDestroyed}
	if ev.Matched {
		dispatch = pkgactions.ObserveDispatch{State: pkgactions.ObserveStateLanded, Terminal: true}
	}
	return &pkgactions.ObserveResponse{
		ExecutionID: req.ExecutionID,
		Dispatch:    dispatch,
	}, nil
}

// observeErrorRetryHint suppresses write-reapproval hints on read-only /observe
// errors so a version or API mismatch never suggests approving a new write,
// while preserving retry:later for genuinely transient read failures.
func observeErrorRetryHint(err *Error) *Error {
	if err == nil || err.Retry != pkgactions.RetryReapprove {
		return err
	}
	cp := *err
	cp.Retry = pkgactions.RetryNone
	return &cp
}

func shouldRecheckReplayOnPrepareError(def ActionDefinition, prepErr *Error) bool {
	if def.Replay == nil || prepErr == nil {
		return false
	}
	switch prepErr.Code {
	case pkgactions.ErrCodeActionNotApplicable:
		return true
	case pkgactions.ErrCodeTargetNotFound, pkgactions.ErrCodeTargetReplaced:
		// Native restart evidence lives on the target itself; external-carrier
		// actions (CronJob trigger) can still recover durable Job evidence.
		return def.ReplayPrepared == nil
	default:
		return false
	}
}

func validateExecutionEnvelope(
	def ActionDefinition,
	call ActionCall,
	target pkgactions.TargetRef,
	executionID string,
	fp *pkgactions.FromPreview,
	stage string,
) ([]Precondition, *Error) {
	if fp == nil {
		return nil, ErrPreviewRequired("fromPreview is required for " + stage).WithExecutionID(executionID)
	}
	if err := pkgactions.ValidateExecutionID(executionID); err != nil {
		return nil, ErrInvalidRequest(err.Error())
	}
	if err := pkgactions.ValidateTargetRef(target, def.Scope); err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(executionID)
	}
	pres, err := ParseAndValidateFromPreview(fp)
	if err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(executionID)
	}
	if fp.ActionVersion != def.ActionVersion {
		return nil, ErrActionVersionMismatch(
			fmt.Sprintf("action %s is at version %d, preview was version %d", def.ID, def.ActionVersion, fp.ActionVersion),
		).WithExecutionID(executionID)
	}
	_, resolvedAPIVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
	if err != nil {
		return nil, asActionError(err).WithExecutionID(executionID)
	}
	if fp.APIVersion != resolvedAPIVersion {
		return nil, ErrAPIVersionUnavailable(
			fmt.Sprintf("preview apiVersion %q does not match served %q", fp.APIVersion, resolvedAPIVersion),
		).WithExecutionID(executionID)
	}
	if err := validatePreconditionForTarget(def, target, resolvedAPIVersion, pres); err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(executionID)
	}
	return pres, nil
}

func decodeParams(def ActionDefinition, raw json.RawMessage) (any, error) {
	if def.DecodeParams != nil {
		return def.DecodeParams(raw)
	}
	if def.useSharedCatalog {
		return pkgactions.DecodeParameters(def.ID, raw)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return struct{}{}, nil
	}
	var empty struct{}
	if err := UnmarshalStrictObject(trimmed, &empty); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}
	return struct{}{}, nil
}

func validatePreconditionForTarget(def ActionDefinition, target pkgactions.TargetRef, apiVersion string, pres []Precondition) error {
	if len(pres) != 1 {
		return fmt.Errorf("expected exactly 1 precondition for %s, got %d", def.ID, len(pres))
	}
	pre := pres[0]
	if pre.Object.Kind != def.Key.Kind || pre.Object.APIVersion != apiVersion || pre.Object.Namespace != target.Namespace || pre.Object.Name != target.Name {
		return fmt.Errorf("fromPreview.preconditions[0].object does not match target %s", def.ID)
	}
	if pre.Object.UID != "" && pre.Object.UID != pre.UID {
		return fmt.Errorf("fromPreview.preconditions[0].object.uid does not match precondition uid")
	}
	if def.ValidateGuard != nil {
		return def.ValidateGuard(pre)
	}
	return nil
}

func validatePreparedPreconditions(envelope, live []Precondition) *Error {
	if len(envelope) != 1 || len(live) != 1 {
		return ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "prepared write preconditions are incomplete", nil)
	}
	if live[0].UID != envelope[0].UID {
		return ErrTargetReplaced("target object was replaced after preview")
	}
	if live[0].Strategy != envelope[0].Strategy {
		return ErrPreviewMismatch("target write guard strategy no longer matches preview")
	}
	if live[0].Strategy == PreconditionResourceVersion && strings.TrimSpace(live[0].ResourceVersion) == "" {
		return ErrActionNotApplicable("target object has no metadata.resourceVersion", nil)
	}
	return nil
}

func canRetryGuardedConflict(dispatchPres []Precondition, err *Error) bool {
	if err == nil || !err.guardedConflict || !apierrors.IsConflict(err.Cause) || apierrors.IsUnexpectedServerError(err.Cause) {
		return false
	}
	return len(dispatchPres) == 1 &&
		dispatchPres[0].Strategy == PreconditionResourceVersion &&
		dispatchPres[0].ResourceVersion != ""
}

func formatTargetDesc(kind, namespace, name string) string {
	if namespace == "" {
		return fmt.Sprintf("%s %s", kind, name)
	}
	return fmt.Sprintf("%s %s/%s", kind, namespace, name)
}

func normalizeCaller(c pkgactions.CallerIdentity) pkgactions.CallerIdentity {
	groups := make([]string, len(c.Groups))
	copy(groups, c.Groups)
	return pkgactions.CallerIdentity{
		User:   c.User,
		Groups: groups,
	}
}

func asActionError(err error) *Error {
	if err == nil {
		return nil
	}
	if ae, ok := err.(*Error); ok {
		return ae
	}
	return ErrTemporarilyUnavailable(http.StatusServiceUnavailable, err.Error(), err)
}

func asDispatchError(err error, targetDesc string) *Error {
	if err == nil {
		return nil
	}
	var ae *Error
	if errors.As(err, &ae) && ae != nil {
		return ae
	}
	return ErrDispatchUnknown("write outcome is unknown; inspect "+targetDesc+" before retrying", err)
}

func requireStrategyGuard(id ActionID, want PreconditionStrategy) func(Precondition) error {
	return func(pre Precondition) error {
		if pre.Strategy != want {
			return fmt.Errorf("%s requires %q precondition strategy", id, want)
		}
		return nil
	}
}

func targetGetPatchPermissions(group, resource string) []Permission {
	return []Permission{
		{Group: group, Resource: resource, Verb: "get"},
		{Group: group, Resource: resource, Verb: "patch"},
	}
}

func fetchDynamicTarget(ctx context.Context, def ActionDefinition, call ActionCall) (schema.GroupVersionResource, string, *unstructured.Unstructured, string, error) {
	gvr, apiVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
	if err != nil {
		return schema.GroupVersionResource{}, "", nil, "", err
	}
	targetDesc := fmt.Sprintf("%s %s/%s", def.Key.Kind, call.Target.Namespace, call.Target.Name)
	live, err := call.Client.Resource(gvr).Namespace(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
	if err != nil {
		return schema.GroupVersionResource{}, "", nil, "", ClassifyReadError(err, targetDesc)
	}
	uid := string(live.GetUID())
	if call.ExpectedUID != "" && uid != call.ExpectedUID {
		return schema.GroupVersionResource{}, "", nil, "", ErrTargetReplaced(targetDesc + " was replaced after preview")
	}
	if uid == "" {
		return schema.GroupVersionResource{}, "", nil, "", ErrActionNotApplicable(targetDesc+" has no metadata.uid", nil)
	}
	return gvr, apiVersion, live, uid, nil
}

func targetObjectRef(apiVersion, kind, namespace, name, uid string) pkgactions.ObjectRef {
	return pkgactions.ObjectRef{
		APIVersion: apiVersion,
		Kind:       kind,
		Namespace:  namespace,
		Name:       name,
		UID:        uid,
	}
}

func buildDigestInput(def ActionDefinition, target pkgactions.ResolvedTarget, params map[string]any, changes []pkgactions.Change, inputs map[string]any) DigestInput {
	return DigestInput{
		Version:       pkgactions.ContractVersion,
		ActionID:      def.ID,
		ActionVersion: def.ActionVersion,
		Target: DigestTarget{
			Group:      def.Key.Group,
			Kind:       def.Key.Kind,
			Namespace:  target.Namespace,
			Name:       target.Name,
			UID:        target.UID,
			APIVersion: target.APIVersion,
		},
		Parameters: params,
		Changes:    changes,
		Inputs:     inputs,
	}
}

func singleObjectEffect(apiVersion, kind string, obj *unstructured.Unstructured) []pkgactions.Effect {
	return []pkgactions.Effect{{
		Object: pkgactions.ObjectRef{
			APIVersion: apiVersion,
			Kind:       kind,
			Namespace:  obj.GetNamespace(),
			Name:       obj.GetName(),
			UID:        string(obj.GetUID()),
		},
		ResourceVersion: obj.GetResourceVersion(),
		Generation:      obj.GetGeneration(),
	}}
}
