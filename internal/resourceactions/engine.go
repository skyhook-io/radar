package resourceactions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// GVRResolver resolves a Kubernetes GroupVersionResource from discovery.
type GVRResolver func(group, kind, resource string) (schema.GroupVersionResource, bool)

// Permission describes one Kubernetes RBAC requirement evaluated by /access.
type Permission struct {
	Group            string
	Resource         string
	Subresource      string
	Verb             string
	SelectorNarrowed bool
}

// ActionCall carries request-bound clients, target, caller identity, and clock
// into a single engine invocation.
type ActionCall struct {
	Client      dynamic.Interface
	TypedClient kubernetes.Interface
	ResolveGVR  GVRResolver
	Target      pkgactions.TargetRef
	Caller      pkgactions.CallerIdentity
	Now         time.Time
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
	Preconditions []pkgactions.Precondition
	DigestInput   pkgactions.DigestInput
	Noop          bool
	// State holds private write inputs built by Prepare and dispatched directly
	// by Execute without re-crossing the wire.
	State any
}

// ExecuteResult is returned by an action's Dispatch or Replay handler.
type ExecuteResult struct {
	HTTPStatus int
	Outcome    pkgactions.ExecuteOutcome
	Effects    []pkgactions.Effect
	AuditState string
}

// ActionDefinition binds one D4 reviewable action to its static metadata,
// closed parameter decoding, shared Prepare, optional Replay/Observe, and Dispatch.
type ActionDefinition struct {
	ID                 ActionID
	Key                ActionKey
	ActionVersion      int
	Family             Family
	Scope              pkgactions.TargetScope
	Observe            bool
	NeedsTypedClient   bool
	ParametersSchema   func() map[string]any
	PreviewPermissions []Permission
	ExecutePermissions []Permission
	ResolveGVR         func(resolver GVRResolver) (schema.GroupVersionResource, string, error)
	DecodeParams       func(raw json.RawMessage) (any, error)
	ValidateGuard      func(pre pkgactions.Precondition) error
	Prepare            func(ctx context.Context, call ActionCall, params any) (*PreparedAction, error)
	Replay             func(ctx context.Context, call ActionCall, fromPreview pkgactions.FromPreview, executionID string) (*ExecuteResult, bool, error)
	Dispatch           func(ctx context.Context, call ActionCall, prepared *PreparedAction, fromPreview pkgactions.FromPreview, executionID string) (*ExecuteResult, error)
	ObserveEvidence    func(ctx context.Context, call ActionCall, fromPreview pkgactions.FromPreview, executionID string) (pkgactions.ObserveDispatch, error)
}

// CatalogEntry builds the static, caller-independent D4 catalog entry for d.
func (d ActionDefinition) CatalogEntry() pkgactions.CatalogEntry {
	schema := pkgactions.EmptyParametersSchema()
	if d.ParametersSchema != nil {
		schema = d.ParametersSchema()
	}
	return pkgactions.CatalogEntry{
		ID:               d.ID,
		ActionVersion:    d.ActionVersion,
		Family:           d.Family,
		Verb:             d.Key.Action,
		Scope:            d.Scope,
		ParametersSchema: schema,
		Reviewable:       true,
		Observe:          d.Observe,
		EffectClasses:    []string{},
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
// registered reviewable actions. It stays separate from the full 123-action
// inventory while referencing the same ActionID and Family values.
type Engine struct {
	byID map[ActionID]ActionDefinition
}

// NewEngine creates an empty D4 action engine.
func NewEngine() *Engine {
	return &Engine{byID: make(map[ActionID]ActionDefinition)}
}

// Register adds one reviewable action definition, enforcing unique valid IDs.
func (e *Engine) Register(def ActionDefinition) error {
	if !def.Key.Valid() {
		return fmt.Errorf("resourceactions: invalid action key %+v", def.Key)
	}
	def.ID = def.Key.ID()
	if def.ActionVersion <= 0 {
		def.ActionVersion = 1
	}
	if def.Scope == "" {
		def.Scope = pkgactions.ScopeNamespaced
	}
	if _, dup := e.byID[def.ID]; dup {
		return fmt.Errorf("resourceactions: duplicate engine action %q", def.ID)
	}
	if def.Prepare == nil || def.Dispatch == nil {
		return fmt.Errorf("resourceactions: action %q requires Prepare and Dispatch", def.ID)
	}
	if def.Observe && def.ObserveEvidence == nil {
		return fmt.Errorf("resourceactions: observable action %q requires ObserveEvidence", def.ID)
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
	digest, err := pkgactions.ComputeDigest(prepared.DigestInput)
	if err != nil {
		return nil, ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to compute preview digest", err)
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
	return &pkgactions.PreviewResponse{
		ActionID:      def.ID,
		ActionVersion: def.ActionVersion,
		Target:        prepared.Target,
		PreviewedAs:   normalizeCaller(call.Caller),
		Summary:       prepared.Summary,
		Changes:       changes,
		Facts:         map[string]pkgactions.Fact{},
		Warnings:      warnings,
		Detail:        prepared.Detail,
		FromPreview: pkgactions.FromPreview{
			Digest:        digest,
			ActionVersion: def.ActionVersion,
			APIVersion:    prepared.Target.APIVersion,
			Preconditions: prepared.Preconditions,
		},
	}, nil
}

// Execute verifies fromPreview, checks attempt evidence before staleness,
// re-runs Prepare under the acting caller, enforces guards, and dispatches.
func (e *Engine) Execute(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.ExecuteRequest) (*pkgactions.ExecuteResponse, int, string, *Error) {
	if req.FromPreview == nil {
		return nil, 0, "rejected", ErrPreviewRequired("fromPreview is required for execute")
	}
	if err := pkgactions.ValidateExecutionID(req.ExecutionID); err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error())
	}
	if err := pkgactions.ValidateTargetRef(req.Target, def.Scope); err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}
	if err := pkgactions.ValidateFromPreview(req.FromPreview); err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}
	if req.FromPreview.ActionVersion != def.ActionVersion {
		return nil, 0, "rejected", ErrActionVersionMismatch(
			fmt.Sprintf("action %s is at version %d, preview was version %d", def.ID, def.ActionVersion, req.FromPreview.ActionVersion),
		).WithExecutionID(req.ExecutionID)
	}
	params, err := decodeParams(def, req.Parameters)
	if err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}
	_, resolvedAPIVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
	if err != nil {
		return nil, 0, "rejected", asActionError(err).WithExecutionID(req.ExecutionID)
	}
	if req.FromPreview.APIVersion != resolvedAPIVersion {
		return nil, 0, "rejected", ErrAPIVersionUnavailable(
			fmt.Sprintf("preview apiVersion %q does not match served %q", req.FromPreview.APIVersion, resolvedAPIVersion),
		).WithExecutionID(req.ExecutionID)
	}
	if err := validatePreconditionForTarget(def, req.Target, resolvedAPIVersion, req.FromPreview.Preconditions); err != nil {
		return nil, 0, "rejected", ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}

	caller := normalizeCaller(call.Caller)
	call.Target = req.Target
	call.ExpectedUID = req.FromPreview.Preconditions[0].UID
	if call.Now.IsZero() {
		call.Now = time.Now()
	}

	// Inspect attempt-specific evidence BEFORE checking staleness or source state.
	if def.Replay != nil {
		recovered, matched, replayErr := def.Replay(ctx, call, *req.FromPreview, req.ExecutionID)
		if replayErr != nil {
			return nil, 0, "rejected", asActionError(replayErr).WithExecutionID(req.ExecutionID)
		}
		if matched && recovered != nil {
			status := recovered.HTTPStatus
			if status == 0 {
				status = http.StatusOK
			}
			auditState := recovered.AuditState
			if auditState == "" {
				auditState = string(recovered.Outcome)
			}
			return &pkgactions.ExecuteResponse{
				ExecutionID: req.ExecutionID,
				Outcome:     recovered.Outcome,
				ExecutedAs:  caller,
				Effects:     recovered.Effects,
			}, status, auditState, nil
		}
	}

	prepared, err := def.Prepare(ctx, call, params)
	if err != nil {
		return nil, 0, "rejected", asActionError(err).WithExecutionID(req.ExecutionID)
	}
	if prepared.Target.UID != req.FromPreview.Preconditions[0].UID {
		return nil, 0, "rejected", ErrTargetReplaced("target object was replaced after preview").WithExecutionID(req.ExecutionID)
	}
	liveDigest, err := pkgactions.ComputeDigest(prepared.DigestInput)
	if err != nil {
		return nil, 0, "no-write", ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to verify preview digest", err).WithExecutionID(req.ExecutionID)
	}
	if liveDigest != req.FromPreview.Digest {
		return nil, 0, "rejected", ErrPreviewMismatch("target state or intended change no longer matches preview digest").WithExecutionID(req.ExecutionID)
	}
	if staleErr := checkPreconditionsFresh(req.FromPreview.Preconditions, prepared.Preconditions); staleErr != nil {
		return nil, 0, "rejected", staleErr.WithExecutionID(req.ExecutionID)
	}

	if prepared.Noop {
		return &pkgactions.ExecuteResponse{
			ExecutionID: req.ExecutionID,
			Outcome:     pkgactions.OutcomeNoop,
			ExecutedAs:  caller,
			Effects:     []pkgactions.Effect{},
		}, http.StatusOK, "noop", nil
	}

	result, err := def.Dispatch(ctx, call, prepared, *req.FromPreview, req.ExecutionID)
	if err != nil {
		actionErr := asActionError(err).WithExecutionID(req.ExecutionID)
		return nil, 0, actionErr.AuditOutcome, actionErr
	}
	status := result.HTTPStatus
	if status == 0 {
		if result.Outcome == pkgactions.OutcomeAccepted {
			status = http.StatusAccepted
		} else {
			status = http.StatusOK
		}
	}
	auditState := result.AuditState
	if auditState == "" {
		auditState = string(result.Outcome)
	}
	effects := result.Effects
	if result.Outcome != pkgactions.OutcomeAccepted && effects == nil {
		effects = []pkgactions.Effect{}
	}
	return &pkgactions.ExecuteResponse{
		ExecutionID: req.ExecutionID,
		Outcome:     result.Outcome,
		ExecutedAs:  caller,
		Effects:     effects,
	}, status, auditState, nil
}

// Observe inspects attempt-specific dispatch evidence without writing.
func (e *Engine) Observe(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.ObserveRequest) (*pkgactions.ObserveResponse, *Error) {
	if !def.Observe || def.ObserveEvidence == nil {
		return nil, ErrActionNotApplicable("observe is not supported for action "+string(def.ID), nil).WithExecutionID(req.ExecutionID)
	}
	if req.FromPreview == nil {
		return nil, ErrPreviewRequired("fromPreview is required for observe").WithExecutionID(req.ExecutionID)
	}
	if err := pkgactions.ValidateExecutionID(req.ExecutionID); err != nil {
		return nil, ErrInvalidRequest(err.Error())
	}
	if err := pkgactions.ValidateTargetRef(req.Target, def.Scope); err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}
	if err := pkgactions.ValidateFromPreview(req.FromPreview); err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}
	if req.FromPreview.ActionVersion != def.ActionVersion {
		return nil, ErrActionVersionMismatch(
			fmt.Sprintf("action %s is at version %d, preview was version %d", def.ID, def.ActionVersion, req.FromPreview.ActionVersion),
		).WithExecutionID(req.ExecutionID)
	}
	_, resolvedAPIVersion, err := def.ResolveTargetGVR(call.ResolveGVR)
	if err != nil {
		return nil, asActionError(err).WithExecutionID(req.ExecutionID)
	}
	if req.FromPreview.APIVersion != resolvedAPIVersion {
		return nil, ErrAPIVersionUnavailable(
			fmt.Sprintf("preview apiVersion %q does not match served %q", req.FromPreview.APIVersion, resolvedAPIVersion),
		).WithExecutionID(req.ExecutionID)
	}
	if err := validatePreconditionForTarget(def, req.Target, resolvedAPIVersion, req.FromPreview.Preconditions); err != nil {
		return nil, ErrInvalidRequest(err.Error()).WithExecutionID(req.ExecutionID)
	}

	call.Target = req.Target
	if call.Now.IsZero() {
		call.Now = time.Now()
	}
	dispatch, err := def.ObserveEvidence(ctx, call, *req.FromPreview, req.ExecutionID)
	if err != nil {
		return nil, asActionError(err).WithExecutionID(req.ExecutionID)
	}
	return &pkgactions.ObserveResponse{
		ExecutionID: req.ExecutionID,
		Dispatch:    dispatch,
		ObservedAs:  normalizeCaller(call.Caller),
	}, nil
}

func decodeParams(def ActionDefinition, raw json.RawMessage) (any, error) {
	if def.DecodeParams != nil {
		return def.DecodeParams(raw)
	}
	return pkgactions.DecodeNoParams(raw)
}

func validatePreconditionForTarget(def ActionDefinition, target pkgactions.TargetRef, apiVersion string, pres []pkgactions.Precondition) error {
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

func checkPreconditionsFresh(want, live []pkgactions.Precondition) *Error {
	if len(want) != len(live) {
		return ErrPreviewStale("target write preconditions changed after preview; refresh preview if unchanged")
	}
	for i := range want {
		w, l := want[i], live[i]
		if w.UID != l.UID {
			return ErrTargetReplaced("target object was replaced after preview")
		}
		if w.Strategy != l.Strategy {
			return ErrPreviewStale("target storage representation changed after preview; refresh preview if unchanged")
		}
		switch w.Strategy {
		case pkgactions.PreconditionResourceVersion:
			if w.ResourceVersion != l.ResourceVersion {
				return ErrPreviewStale("target resourceVersion changed after preview; refresh preview if unchanged")
			}
		case pkgactions.PreconditionFieldTest:
			if !fieldAssertionsEqual(w.FieldTests, l.FieldTests) {
				return ErrPreviewStale("target guarded fields changed after preview; refresh preview if unchanged")
			}
		case pkgactions.PreconditionUIDOnly:
			// UID already matched above.
		}
	}
	return nil
}

func fieldAssertionsEqual(a, b []pkgactions.FieldAssertion) bool {
	if len(a) != len(b) {
		return false
	}
	ca, errA := pkgactions.CanonicalJSON(a)
	cb, errB := pkgactions.CanonicalJSON(b)
	return errA == nil && errB == nil && string(ca) == string(cb)
}

func normalizeCaller(c pkgactions.CallerIdentity) pkgactions.CallerIdentity {
	user := strings.TrimSpace(c.User)
	if user == "" {
		user = "local-kubeconfig"
	}
	groups := make([]string, len(c.Groups))
	copy(groups, c.Groups)
	return pkgactions.CallerIdentity{
		User:   user,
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
