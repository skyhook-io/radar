package resourceactions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// Execute verifies fromPreview, checks attempt evidence before staleness,
// re-runs Prepare under the acting caller, enforces guards, and dispatches.
func (e *Engine) Execute(ctx context.Context, def ActionDefinition, call ActionCall, req pkgactions.ExecuteRequest) (*pkgactions.ExecuteResponse, int, string, *Error) {
	pres, actionErr := validateExecutionEnvelope(def, call, req.Target, req.ExecutionID, req.FromPreview, "execute")
	if actionErr != nil {
		return nil, 0, "rejected", actionErr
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

	// Inspect attempt-specific evidence BEFORE checking staleness or source state.
	// Recovered replies omit executedAs because Kubernetes markers do not record
	// who originally wrote the attempt; claiming the current caller would be false.
	if def.Replay != nil {
		ev, replayErr := def.Replay(ctx, call, req.FromPreview.Digest, pres, req.ExecutionID)
		if replayErr != nil {
			return nil, 0, "rejected", asActionError(replayErr).WithExecutionID(req.ExecutionID)
		}
		if ev.Matched && ev.Result != nil {
			return &pkgactions.ExecuteResponse{
				ExecutionID: req.ExecutionID,
				Outcome:     ev.Result.Outcome,
				Effects:     ev.Result.Effects,
			}, http.StatusOK, "replayed", nil
		}
	}

	prepared, err := def.Prepare(ctx, call, params)
	if err != nil {
		return nil, 0, "rejected", asActionError(err).WithExecutionID(req.ExecutionID)
	}
	if prepared.Target.UID != pres[0].UID {
		return nil, 0, "rejected", ErrTargetReplaced("target object was replaced after preview").WithExecutionID(req.ExecutionID)
	}
	liveDigest, err := ComputeDigest(prepared.DigestInput)
	if err != nil {
		return nil, 0, "no-write", ErrTemporarilyUnavailable(http.StatusServiceUnavailable, "failed to verify preview digest", err).WithExecutionID(req.ExecutionID)
	}
	if liveDigest != req.FromPreview.Digest {
		return nil, 0, "rejected", ErrPreviewMismatch("target state or intended change no longer matches preview digest").WithExecutionID(req.ExecutionID)
	}
	if staleErr := checkPreconditionsFresh(pres, prepared.Preconditions); staleErr != nil {
		return nil, 0, "rejected", staleErr.WithExecutionID(req.ExecutionID)
	}

	if prepared.Noop {
		return &pkgactions.ExecuteResponse{
			ExecutionID: req.ExecutionID,
			Outcome:     pkgactions.OutcomeNoop,
			ExecutedAs:  &caller,
			Effects:     []pkgactions.Effect{},
		}, http.StatusOK, "noop", nil
	}

	result, err := def.Dispatch(ctx, call, prepared, req.FromPreview.Digest, pres, req.ExecutionID)
	if err != nil {
		actionErr := asActionError(err).WithExecutionID(req.ExecutionID)
		return nil, 0, actionErr.AuditOutcome, actionErr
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
		return nil, actionErr
	}

	call.Target = req.Target
	if call.Now.IsZero() {
		call.Now = time.Now()
	}
	ev, err := def.Replay(ctx, call, req.FromPreview.Digest, pres, req.ExecutionID)
	if err != nil {
		return nil, asActionError(err).WithExecutionID(req.ExecutionID)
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

func checkPreconditionsFresh(want, live []Precondition) *Error {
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
		case PreconditionResourceVersion:
			if w.ResourceVersion != l.ResourceVersion {
				return ErrPreviewStale("target resourceVersion changed after preview; refresh preview if unchanged")
			}
		case PreconditionFieldTest:
			if !fieldAssertionsEqual(w.FieldTests, l.FieldTests) {
				return ErrPreviewStale("target guarded fields changed after preview; refresh preview if unchanged")
			}
		case PreconditionUIDOnly:
		}
	}
	return nil
}

func fieldAssertionsEqual(a, b []FieldAssertion) bool {
	if len(a) != len(b) {
		return false
	}
	ca, errA := CanonicalJSON(a)
	cb, errB := CanonicalJSON(b)
	return errA == nil && errB == nil && string(ca) == string(cb)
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
