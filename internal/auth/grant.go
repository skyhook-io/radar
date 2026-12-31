package auth

// Grant is one Kubernetes RBAC permission a read or an action needs, as the
// caller would have to be given it. An empty Namespace means cluster-wide.
// Name narrows it to one object, as a Role's resourceNames does; empty means
// any object of the resource.
type Grant struct {
	Verb        string `json:"verb"`
	Group       string `json:"group,omitempty"`
	Resource    string `json:"resource"`
	Subresource string `json:"subresource,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	Name        string `json:"name,omitempty"`
}

// In returns g bound to namespace ("" for cluster-wide).
func (g Grant) In(namespace string) Grant {
	g.Namespace = namespace
	return g
}

// Named returns g narrowed to the object called name.
func (g Grant) Named(name string) Grant {
	g.Name = name
	return g
}

// Ref returns a copy of g for an optional field.
func (g Grant) Ref() *Grant {
	return &g
}

// String words the grant for a person: "patch clusters/status
// (postgresql.cnpg.io) in namespace pg", or for a cluster-wide grant "get
// pods/proxy cluster-wide", where the group is written resource.group so the
// text reads without nested parentheses when quoted inside "(needs …)". A
// named grant reads as the object's path: "promote stages/prod
// (kargo.akuity.io) in namespace kargo-demo".
func (g Grant) String() string {
	name := ""
	if g.Name != "" {
		name = "/" + g.Name
	}
	if g.Namespace == "" {
		res := g.Resource
		if g.Group != "" {
			res += "." + g.Group
		}
		res += name
		if g.Subresource != "" {
			res += "/" + g.Subresource
		}
		return g.Verb + " " + res + " cluster-wide"
	}
	res := g.Resource + name
	if g.Subresource != "" {
		res += "/" + g.Subresource
	}
	if g.Group != "" {
		res += " (" + g.Group + ")"
	}
	return g.Verb + " " + res + " in namespace " + g.Namespace
}
