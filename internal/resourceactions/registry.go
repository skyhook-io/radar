// Package resourceactions owns Radar's central registry of existing Kubernetes
// actions, pairing stable "<group>/<Kind>/<action>" IDs with canonical target
// metadata and live HTTP/MCP adapter bindings.
package resourceactions

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	pkgresourceactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// Shared action identity types live canonically in pkg/resourceactions.
type (
	ActionID  = pkgresourceactions.ActionID
	ActionKey = pkgresourceactions.ActionKey
	Family    = pkgresourceactions.Family
)

// Entry identifies a concrete operation and the set it belongs to.
type Entry struct {
	ID     ActionID
	Key    ActionKey
	Family Family
}

// Registry contains one entry for each concrete action.
type Registry struct {
	byID map[ActionID]Entry
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{byID: make(map[ActionID]Entry)}
}

// Register adds an action, rejecting invalid or duplicate identities.
func (r *Registry) Register(entry Entry) error {
	if !entry.Key.Valid() {
		return fmt.Errorf("resourceactions: invalid action key %+v", entry.Key)
	}
	entry.ID = entry.Key.ID()
	if _, exists := r.byID[entry.ID]; exists {
		return fmt.Errorf("resourceactions: duplicate action ID %q", entry.ID)
	}
	r.byID[entry.ID] = entry
	return nil
}

// LookupByID returns the registered entry for a stable ActionID.
func (r *Registry) LookupByID(id ActionID) (Entry, bool) {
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
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out
}

// FamilyActionIDs returns sorted registered ActionIDs belonging to any of families.
func (r *Registry) FamilyActionIDs(families ...Family) []ActionID {
	var actions []ActionID
	for _, entry := range r.byID {
		if slices.Contains(families, entry.Family) {
			actions = append(actions, entry.ID)
		}
	}
	slices.Sort(actions)
	return actions
}

var (
	defaultOnce     sync.Once
	defaultRegistry *Registry
)

// Default returns the process-wide Registry populated with Radar's existing actions.
func Default() *Registry {
	defaultOnce.Do(func() {
		defaultRegistry = NewDefaultRegistry()
	})
	return defaultRegistry
}

// NewDefaultRegistry builds a fresh Registry populated with Radar's existing actions.
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	if err := registerExistingCatalog(r); err != nil {
		panic(err)
	}
	return r
}
