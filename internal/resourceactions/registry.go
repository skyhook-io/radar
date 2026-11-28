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

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

// DirectRequest carries the typed target, client, and action-specific parameters
// for a direct (non-previewed) execution via manual HTTP or MCP.
type DirectRequest struct {
	Client    dynamic.Interface
	Namespace string
	Name      string
	Params    any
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

// PreparedReview holds the preview facts and write/verify callbacks for a
// reviewed action. Keeping apply and verify as callbacks lets future actions
// supply strategic merge patches, child object creation, or custom verification
// without replacing the shared review lifecycle.
type PreparedReview struct {
	Field          string
	Before         any
	After          any
	Effect         string
	DigestMaterial []any
	CheckLive      func(obj *unstructured.Unstructured) error
	Apply          func(ctx context.Context, client dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error)
	Verify         func(before, stored *unstructured.Unstructured) error
}

// ReviewHandler prepares a reviewed action against a fetched live object.
type ReviewHandler func(entry Entry, obj *unstructured.Unstructured, in ReviewInput) (PreparedReview, error)

// Entry binds one canonical ActionKey to its GVR and executors.
type Entry struct {
	Spec   pkgactions.Spec
	GVR    schema.GroupVersionResource
	Direct DirectExecutor
	Review ReviewHandler
}

// Registry is Radar's internal action registry indexed by canonical ActionKey
// and stable ActionID.
type Registry struct {
	byKey map[pkgactions.ActionKey]Entry
	byID  map[pkgactions.ActionID]Entry
}

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		byKey: make(map[pkgactions.ActionKey]Entry),
		byID:  make(map[pkgactions.ActionID]Entry),
	}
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
	if entry.Review != nil && !entry.Spec.Reviewable {
		return fmt.Errorf("resourceactions: action %q registers a review handler but Spec.Reviewable is false", entry.Spec.ID)
	}
	if _, exists := r.byKey[entry.Spec.Key]; exists {
		return fmt.Errorf("resourceactions: duplicate action key %+v", entry.Spec.Key)
	}
	if _, exists := r.byID[entry.Spec.ID]; exists {
		return fmt.Errorf("resourceactions: duplicate action ID %q", entry.Spec.ID)
	}
	r.byKey[entry.Spec.Key] = entry
	r.byID[entry.Spec.ID] = entry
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

// Resolve looks up a registered entry using an explicit API group, kind/plural/alias,
// and action verb. The group must match the target's exact canonical API group.
func (r *Registry) Resolve(group, kind, action string) (Entry, bool) {
	target, ok := pkgactions.ResolveTargetWithGroup(group, kind)
	if !ok {
		return Entry{}, false
	}
	return r.Lookup(pkgactions.ActionKey{
		Group:  target.Group,
		Kind:   target.Kind,
		Action: strings.ToLower(strings.TrimSpace(action)),
	})
}

// ResolveUnqualified looks up a registered entry from an unqualified kind
// spelling (such as a URL path parameter or MCP kind argument) and action verb.
func (r *Registry) ResolveUnqualified(kind, action string) (Entry, bool) {
	target, ok := pkgactions.ResolveTargetByName(kind)
	if !ok {
		return Entry{}, false
	}
	return r.Lookup(pkgactions.ActionKey{
		Group:  target.Group,
		Kind:   target.Kind,
		Action: strings.ToLower(strings.TrimSpace(action)),
	})
}

// ReviewedCapability projects live review-capable registrations into the
// capability descriptor advertised on /api/capabilities.
func (r *Registry) ReviewedCapability() pkgactions.ReviewedActionsCapability {
	actions := make([]pkgactions.ActionID, 0, len(r.byID))
	for _, entry := range r.byID {
		if entry.Spec.Reviewable && entry.Review != nil {
			actions = append(actions, entry.Spec.ID)
		}
	}
	slices.Sort(actions)
	return pkgactions.ReviewedActionsCapability{
		ContractVersion: pkgactions.ContractVersion,
		Actions:         actions,
	}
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

// NewDefaultRegistry builds a fresh Registry populated with the reviewed workload families.
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	if err := registerReviewedWorkloadFamilies(r); err != nil {
		panic(err)
	}
	return r
}
