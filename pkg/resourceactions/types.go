// Package resourceactions defines Radar's shared Kubernetes resource action
// identity types.
package resourceactions

// ActionID is the stable identifier of a concrete action, formatted as
// "<group>/<Kind>/<action>" ("core" represents the core API group).
type ActionID string

// ActionKey uniquely identifies a concrete action by canonical API group,
// canonical Kind, and action verb. The core API group is "".
type ActionKey struct {
	Group  string
	Kind   string
	Action string
}

// Valid reports whether k has a canonical Kind and action verb.
func (k ActionKey) Valid() bool {
	return k.Kind != "" && k.Action != ""
}

// ID formats k as a stable ActionID.
func (k ActionKey) ID() ActionID {
	group := k.Group
	if group == "" {
		group = "core"
	}
	return ActionID(group + "/" + k.Kind + "/" + k.Action)
}

// Family groups related concrete actions exposed by the same route or tool family.
type Family string
