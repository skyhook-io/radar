// Package resourceactions binds Radar's shared resource-action contract to live
// execution and review lifecycles. It compiles independently of internal/server,
// internal/mcp, and internal/k8s so adapters depend on it, never the reverse.
package resourceactions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// GVRResolver resolves the live served API version for a registered CRD action
// whose Spec.Target.Version is empty (varying across clusters).
type GVRResolver func(group, kind, resource string) (schema.GroupVersionResource, bool)

// DirectRequest carries the typed target, client, and action-specific parameters
// for a direct (non-previewed) execution via manual HTTP or MCP.
type DirectRequest struct {
	Client     dynamic.Interface
	ResolveGVR GVRResolver
	Namespace  string
	Name       string
	Params     any
}

// DirectResult holds the outcome of a direct execution.
type DirectResult struct {
	Restart *workloadrestart.Result
}

// DirectRestartParams configures direct restart execution. Nil Preconditions
// runs an unconditional restart; non-nil Preconditions runs the guarded
// UID-bound restart with bounded conflict retries when ResourceVersion is empty.
type DirectRestartParams struct {
	Preconditions *workloadrestart.Preconditions
}

// DirectExecutor executes one concrete action directly with the caller's client.
type DirectExecutor func(ctx context.Context, entry Entry, req DirectRequest) (DirectResult, error)

// ReviewInput carries the validated inputs needed to prepare a reviewed action.
type ReviewInput struct {
	Namespace string
	Name      string
	Execute   bool
	Now       time.Time
	Params    any
}

// ReviewEvidence holds live action-specific evidence gathered after target
// identity and expectedResourceVersion are verified, and before reviewToken
// comparison and execution.
type ReviewEvidence struct {
	ReviewToken          string
	Facts                any
	TokenMismatchCode    string
	TokenMismatchMessage string
}

// PreparedReview holds the preview facts and execution lifecycle callbacks for
// a reviewed action. Non-scalar actions (patch, named create, eviction) supply
// their own AlreadySatisfied predicate and Execute callback so RunReviewed does
// not assume every write returns the original target object.
type PreparedReview struct {
	Field                string
	Before               any
	After                any
	Effect               string
	Facts                any
	DigestMaterial       []any
	TokenMismatchMessage string
	Plan                 func(obj *unstructured.Unstructured, view *pkgactions.ReviewView) error
	AlreadySatisfied     func(obj *unstructured.Unstructured) bool
	BindEvidence         func(ctx context.Context, client dynamic.Interface, obj *unstructured.Unstructured, baseToken string) (ReviewEvidence, error)
	CheckLive            func(obj *unstructured.Unstructured) error
	Execute              func(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured, view *pkgactions.ReviewView) (auditOutcome string, err error)
}

// ReviewHandler prepares a reviewed action against a fetched live object.
type ReviewHandler func(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error)

// TypedReviewInput carries the validated inputs and caller clients needed to
// preview or execute a typed reviewed action.
type TypedReviewInput struct {
	Client                  dynamic.Interface
	TypedClient             kubernetes.Interface
	ResolveGVR              GVRResolver
	ConnectionID            string
	Namespace               string
	Name                    string
	Execute                 bool
	Now                     time.Time
	Params                  any
	UID                     string
	ReviewToken             string
	ExpectedResourceVersion string
}

// TypedReviewedOutcome carries the typed preview or execute envelope and audit outcome.
type TypedReviewedOutcome struct {
	Entry        Entry
	Preview      *pkgactions.TypedReviewPreview
	Result       *pkgactions.TypedReviewExecuteResult
	AuditOutcome string
}

// TypedReviewHandler executes preview (in.Execute=false) or execute (in.Execute=true)
// for a typed reviewed action served by /api/resource-actions/{group}/{kind}/{namespace}/{name}/{preview|execute}.
type TypedReviewHandler func(ctx context.Context, entry Entry, in TypedReviewInput) (TypedReviewedOutcome, error)

// Entry binds one canonical ActionKey to its target resource, lookup aliases,
// and execution/review handlers.
type Entry struct {
	Spec             pkgactions.Spec
	Aliases          []string
	AllowUnqualified bool
	Direct           DirectExecutor
	Review           ReviewHandler
	TypedReview      TypedReviewHandler
}

// ResolveGVR returns the live GroupVersionResource for e. Entries with a fixed
// Spec.Target.Version return it directly; entries with an empty
// Spec.Target.Version (CRDs whose served version varies by cluster) resolve
// through resolver.
func (e Entry) ResolveGVR(resolver GVRResolver) (schema.GroupVersionResource, error) {
	if e.Spec.Target.Version != "" && e.Spec.Target.Resource != "" {
		return schema.GroupVersionResource{
			Group:    e.Spec.Target.Group,
			Version:  e.Spec.Target.Version,
			Resource: e.Spec.Target.Resource,
		}, nil
	}
	if resolver == nil {
		return schema.GroupVersionResource{}, fmt.Errorf("resource version for %s/%s is not discovered", e.Spec.Target.Group, e.Spec.Target.Kind)
	}
	gvr, ok := resolver(e.Spec.Target.Group, e.Spec.Target.Kind, e.Spec.Target.Resource)
	if !ok || gvr.Version == "" || gvr.Resource == "" {
		return schema.GroupVersionResource{}, fmt.Errorf("resource %s/%s is not installed or discovered in this cluster", e.Spec.Target.Group, e.Spec.Target.Kind)
	}
	if gvr.Group != e.Spec.Target.Group {
		return schema.GroupVersionResource{}, fmt.Errorf("discovered group %q does not match expected group %q for %s", gvr.Group, e.Spec.Target.Group, e.Spec.Target.Kind)
	}
	if e.Spec.Target.Resource != "" && gvr.Resource != e.Spec.Target.Resource {
		return schema.GroupVersionResource{}, fmt.Errorf("discovered resource %q does not match expected resource %q for %s/%s", gvr.Resource, e.Spec.Target.Resource, e.Spec.Target.Group, e.Spec.Target.Kind)
	}
	return gvr, nil
}

type groupNameActionKey struct {
	group  string
	name   string
	action string
}

type unqualifiedActionKey struct {
	name   string
	action string
}

// Registry is Radar's internal action registry indexed by canonical ActionKey,
// stable ActionID, explicit (group, name, action), and opted-in unqualified
// (name, action) spellings.
type Registry struct {
	byKey         map[pkgactions.ActionKey]Entry
	byID          map[pkgactions.ActionID]Entry
	byGroupName   map[groupNameActionKey]Entry
	byUnqualified map[unqualifiedActionKey]Entry
	ambiguous     map[unqualifiedActionKey]bool
}

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		byKey:         make(map[pkgactions.ActionKey]Entry),
		byID:          make(map[pkgactions.ActionID]Entry),
		byGroupName:   make(map[groupNameActionKey]Entry),
		byUnqualified: make(map[unqualifiedActionKey]Entry),
		ambiguous:     make(map[unqualifiedActionKey]bool),
	}
}

func entryLookupNames(entry Entry) []string {
	seen := make(map[string]struct{}, 4+len(entry.Aliases))
	var names []string
	add := func(raw string) {
		n := strings.ToLower(strings.TrimSpace(raw))
		if n == "" {
			return
		}
		if _, exists := seen[n]; exists {
			return
		}
		seen[n] = struct{}{}
		names = append(names, n)
	}
	add(entry.Spec.Key.Kind)
	add(entry.Spec.Target.Kind)
	add(entry.Spec.Target.Resource)
	if b, ok := resourceid.BuiltinForKind(entry.Spec.Target.Kind); ok && b.Group == entry.Spec.Target.Group {
		add(b.Resource)
		for _, alias := range b.Aliases {
			add(alias)
		}
	}
	for _, alias := range entry.Aliases {
		add(alias)
	}
	return names
}

// Register adds entry to r, rejecting invalid or duplicate identities.
func (r *Registry) Register(entry Entry) error {
	if !entry.Spec.Key.Valid() {
		return fmt.Errorf("resourceactions: invalid action key %+v", entry.Spec.Key)
	}
	expectedID := entry.Spec.Key.ID()
	if entry.Spec.ID == "" {
		entry.Spec.ID = expectedID
	} else if entry.Spec.ID != expectedID {
		return fmt.Errorf("resourceactions: action ID %q does not match key %+v (%q)", entry.Spec.ID, entry.Spec.Key, expectedID)
	}
	if entry.Review != nil && entry.TypedReview != nil {
		return fmt.Errorf("resourceactions: action %q cannot register both scalar and typed review handlers", entry.Spec.ID)
	}
	if (entry.Review != nil || entry.TypedReview != nil) && !entry.Spec.Reviewable {
		return fmt.Errorf("resourceactions: action %q registers a review handler but Spec.Reviewable is false", entry.Spec.ID)
	}
	if entry.Review != nil && entry.Spec.ReviewRoute != "" && entry.Spec.ReviewRoute != pkgactions.ReviewRouteScalar && entry.Spec.ReviewRoute != pkgactions.ReviewRouteService {
		return fmt.Errorf("resourceactions: review handler for %q requires ReviewRouteScalar or ReviewRouteService, got %q", entry.Spec.ID, entry.Spec.ReviewRoute)
	}
	if entry.TypedReview != nil && entry.Spec.ReviewRoute != pkgactions.ReviewRouteTyped {
		return fmt.Errorf("resourceactions: typed review handler for %q requires ReviewRouteTyped, got %q", entry.Spec.ID, entry.Spec.ReviewRoute)
	}
	if _, exists := r.byKey[entry.Spec.Key]; exists {
		return fmt.Errorf("resourceactions: duplicate action key %+v", entry.Spec.Key)
	}
	if _, exists := r.byID[entry.Spec.ID]; exists {
		return fmt.Errorf("resourceactions: duplicate action ID %q", entry.Spec.ID)
	}

	action := strings.ToLower(strings.TrimSpace(entry.Spec.Key.Action))
	group := entry.Spec.Key.Group
	names := entryLookupNames(entry)
	for _, name := range names {
		gk := groupNameActionKey{group: group, name: name, action: action}
		if existing, exists := r.byGroupName[gk]; exists {
			return fmt.Errorf("resourceactions: group-qualified alias collision for (%q, %q, %q) between %q and %q", group, name, action, existing.Spec.ID, entry.Spec.ID)
		}
	}

	r.byKey[entry.Spec.Key] = entry
	r.byID[entry.Spec.ID] = entry
	for _, name := range names {
		gk := groupNameActionKey{group: group, name: name, action: action}
		r.byGroupName[gk] = entry
		if entry.AllowUnqualified {
			uk := unqualifiedActionKey{name: name, action: action}
			if existing, exists := r.byUnqualified[uk]; exists && existing.Spec.ID != entry.Spec.ID {
				delete(r.byUnqualified, uk)
				r.ambiguous[uk] = true
			} else if !r.ambiguous[uk] {
				r.byUnqualified[uk] = entry
			}
		}
	}
	return nil
}

// Lookup returns the registered entry for an exact canonical ActionKey.
func (r *Registry) Lookup(key pkgactions.ActionKey) (Entry, bool) {
	entry, ok := r.byKey[key]
	return entry, ok
}

// LookupByID returns the registered entry for a stable ActionID.
func (r *Registry) LookupByID(id pkgactions.ActionID) (Entry, bool) {
	entry, ok := r.byID[id]
	return entry, ok
}

// Entries returns all registered entries sorted by ActionID.
func (r *Registry) Entries() []Entry {
	out := make([]Entry, 0, len(r.byID))
	for _, e := range r.byID {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int {
		return strings.Compare(string(a.Spec.ID), string(b.Spec.ID))
	})
	return out
}

// Resolve looks up a registered entry using an explicit API group, kind/plural/alias,
// and action verb. The group must match the entry's exact canonical API group.
// An empty group matches the core API group only (never "any group").
func (r *Registry) Resolve(group, kind, action string) (Entry, bool) {
	gk := groupNameActionKey{
		group:  group,
		name:   strings.ToLower(kind),
		action: strings.ToLower(action),
	}
	if gk.name == "" || gk.action == "" {
		return Entry{}, false
	}
	entry, ok := r.byGroupName[gk]
	return entry, ok
}

// ResolveUnqualified looks up a registered entry from an unqualified kind
// spelling (such as a legacy workload URL path parameter or MCP kind argument)
// and action verb. Only entries with AllowUnqualified set participate, and
// ambiguous spellings across multiple groups return false.
func (r *Registry) ResolveUnqualified(kind, action string) (Entry, bool) {
	uk := unqualifiedActionKey{
		name:   strings.ToLower(kind),
		action: strings.ToLower(action),
	}
	if uk.name == "" || uk.action == "" || r.ambiguous[uk] {
		return Entry{}, false
	}
	entry, ok := r.byUnqualified[uk]
	return entry, ok
}

// ReviewedCapability projects live review-capable registrations into the
// capability descriptor advertised on /api/capabilities. Only entries with an
// actual registered callable review implementation are advertised.
func (r *Registry) ReviewedCapability() pkgactions.ReviewedActionsCapability {
	actions := make([]pkgactions.ActionID, 0, len(r.byID))
	for _, entry := range r.byID {
		if entry.Spec.Reviewable && (entry.Review != nil || entry.TypedReview != nil) {
			actions = append(actions, entry.Spec.ID)
		}
	}
	slices.Sort(actions)
	return pkgactions.ReviewedActionsCapability{
		ContractVersion: pkgactions.ContractVersion,
		Actions:         actions,
	}
}

// ReviewedActionIDs returns the sorted live callable ActionIDs served by route.
// Scalar, Service, and typed route sets are strictly disjoint.
func (r *Registry) ReviewedActionIDs(route pkgactions.ReviewRoute) []pkgactions.ActionID {
	actions := make([]pkgactions.ActionID, 0, len(r.byID))
	for _, entry := range r.byID {
		if !entry.Spec.Reviewable {
			continue
		}
		switch route {
		case pkgactions.ReviewRouteScalar:
			if entry.Review != nil && (entry.Spec.ReviewRoute == pkgactions.ReviewRouteScalar || entry.Spec.ReviewRoute == "") {
				actions = append(actions, entry.Spec.ID)
			}
		case pkgactions.ReviewRouteService:
			if entry.Review != nil && entry.Spec.ReviewRoute == pkgactions.ReviewRouteService {
				actions = append(actions, entry.Spec.ID)
			}
		case pkgactions.ReviewRouteTyped:
			if entry.TypedReview != nil && entry.Spec.ReviewRoute == pkgactions.ReviewRouteTyped {
				actions = append(actions, entry.Spec.ID)
			}
		}
	}
	slices.Sort(actions)
	return actions
}

// FamilyActionIDs returns sorted registered ActionIDs belonging to any of families.
func (r *Registry) FamilyActionIDs(families ...pkgactions.Family) []pkgactions.ActionID {
	var actions []pkgactions.ActionID
	for _, entry := range r.byID {
		if slices.Contains(families, entry.Spec.Family) {
			actions = append(actions, entry.Spec.ID)
		}
	}
	slices.Sort(actions)
	return actions
}

// ExecuteDirect runs the direct executor registered for key using req.Client.
func (r *Registry) ExecuteDirect(ctx context.Context, key pkgactions.ActionKey, req DirectRequest) (DirectResult, error) {
	entry, ok := r.Lookup(key)
	if !ok {
		return DirectResult{}, fmt.Errorf("%w: %s", ErrUnsupportedAction, key.ID())
	}
	if entry.Direct == nil {
		return DirectResult{}, fmt.Errorf("%w: %s has no direct executor", ErrUnsupportedAction, entry.Spec.ID)
	}
	if req.Client == nil {
		return DirectResult{}, errors.New("dynamic client not initialized")
	}
	return entry.Direct(ctx, entry, req)
}

var (
	defaultOnce     sync.Once
	defaultRegistry *Registry
)

// Default returns the process-wide Registry populated with Radar's registered actions.
func Default() *Registry {
	defaultOnce.Do(func() {
		defaultRegistry = NewDefaultRegistry()
	})
	return defaultRegistry
}

// NewDefaultRegistry builds a fresh Registry populated with Radar's registered actions.
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	if err := registerReviewedWorkloadFamilies(r); err != nil {
		panic(err)
	}
	if err := registerTypedReviewedActions(r); err != nil {
		panic(err)
	}
	if err := registerExistingCatalog(r); err != nil {
		panic(err)
	}
	return r
}
