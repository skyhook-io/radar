// Package resourceactions defines Radar's shared Kubernetes resource action
// wire types, identity helpers, strict request decoding, and canonical digest.
package resourceactions

import "strings"

// ActionID is the stable identifier of a concrete action, formatted as
// "<group>/<Kind>/<verb>" ("core" represents the core API group).
type ActionID string

// ActionKey uniquely identifies a concrete action by canonical API group,
// canonical Kind, and action verb. The core API group is "".
type ActionKey struct {
	Group string
	Kind  string
	Verb  string
}

// Valid reports whether k has a canonical Kind and action verb.
func (k ActionKey) Valid() bool {
	return k.Kind != "" && k.Verb != ""
}

// ID formats k as a stable ActionID.
func (k ActionKey) ID() ActionID {
	group := k.Group
	if group == "" {
		group = "core"
	}
	return ActionID(group + "/" + k.Kind + "/" + k.Verb)
}

// ActionKeyFromPath builds an ActionKey from URL path segments where "core"
// represents the core API group ("").
func ActionKeyFromPath(group, kind, verb string) (ActionKey, bool) {
	if group == "" || kind == "" || verb == "" {
		return ActionKey{}, false
	}
	if strings.ContainsAny(group, "/ \t\r\n") || strings.ContainsAny(kind, "/ \t\r\n") || strings.ContainsAny(verb, "/ \t\r\n") {
		return ActionKey{}, false
	}
	if group == "core" {
		group = ""
	}
	key := ActionKey{Group: group, Kind: kind, Action: verb}
	return key, key.Valid()
}

// ParseActionID parses a "<group>/<Kind>/<verb>" ActionID into an ActionKey.
func ParseActionID(id ActionID) (ActionKey, bool) {
	parts := strings.Split(string(id), "/")
	if len(parts) != 3 {
		return ActionKey{}, false
	}
	return ActionKeyFromPath(parts[0], parts[1], parts[2])
}

// Family groups related concrete actions exposed by the same route or tool family.
type Family string
