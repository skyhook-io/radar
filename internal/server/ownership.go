package server

import (
	"net/http"
	"slices"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// OwnershipAccessOptions configures NewOwnershipAccess for both REST handlers
// and MCP tools so both enforce the exact same namespace, exact-get, and
// per-namespace list ownership access rules.
type OwnershipAccessOptions struct {
	Catalog    *ownership.Catalog
	Namespaces []string
	// NamespacesFailed reports that the user's allowed namespaces could not be
	// discovered; namespaced decisions become Undecided.
	NamespacesFailed bool
	// ExactGet checks every kind/namespace with an exact "get" decision instead
	// of namespace-level visibility + per-namespace "list" for sensitive kinds.
	ExactGet bool
	// CanRead decides whether the caller may perform verb ("get" or "list") on
	// group/resource in namespace (empty namespace means cluster-scoped or
	// cluster-wide). Returns (allowed, decided).
	CanRead func(group, resource, namespace, verb string) (allowed, decided bool)
}

// NewOwnershipAccess returns an ownership.Access backed by the shared REST/MCP
// ownership access rules.
func NewOwnershipAccess(opts OwnershipAccessOptions) ownership.Access {
	return &requestAccess{
		catalog:    opts.Catalog,
		namespaces: opts.Namespaces,
		failed:     opts.NamespacesFailed,
		exactGet:   opts.ExactGet,
		canRead:    opts.CanRead,
	}
}

// requestAccess is what one request's user may read through Related
// Resources and the relation families: namespace
// access for namespaced kinds, with a list check per namespace for the kinds a
// resource read gates exactly (k8s.RequiresExactNamespaceAccess) and Calico's
// policies in either API group, and a list check for each cluster-scoped kind. Listing what an object owns enumerates names, so
// every check is a list check. When exactGet is set, every kind and namespace
// is checked with an exact get check instead.
type requestAccess struct {
	catalog *ownership.Catalog
	// namespaces are the user's namespaces, nil for every one; failed: they
	// couldn't be discovered.
	namespaces []string
	failed     bool
	exactGet   bool
	canRead    func(group, resource, namespace, verb string) (allowed, decided bool)
}

// ownershipAccess is what the request's user may read; without
// authentication, everything.
func (s *Server) ownershipAccess(r *http.Request, catalog *ownership.Catalog) ownership.Access {
	return s.newOwnershipAccess(r, catalog, false)
}

func (s *Server) agentOwnershipAccess(r *http.Request, catalog *ownership.Catalog) ownership.Access {
	return s.newOwnershipAccess(r, catalog, true)
}

func (s *Server) newOwnershipAccess(r *http.Request, catalog *ownership.Catalog, exactGet bool) ownership.Access {
	if auth.UserFromContext(r.Context()) == nil {
		return ownership.Unrestricted()
	}
	namespaces, failed := s.getUserNamespacesWithStatus(r, nil)
	return NewOwnershipAccess(OwnershipAccessOptions{
		Catalog:          catalog,
		Namespaces:       namespaces,
		NamespacesFailed: failed,
		ExactGet:         exactGet,
		CanRead: func(group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecision(r, group, resource, namespace, verb)
		},
	})
}

// CanRead's checks are memoized on the user's permissions, so asking again
// costs a lookup.
func (a *requestAccess) CanRead(kind resourceid.GroupKind, namespace string) ownership.Decision {
	if !a.exactGet {
		return a.canList(kind, namespace)
	}
	resource, namespaced, known := a.resource(kind)
	switch {
	case !known && a.catalog.Ambiguous(kind):
		return ownership.Undecided
	case !known:
		return ownership.Allowed
	case namespace == "" && namespaced:
		if a.check(kind.Group, resource, "", "get") == ownership.Allowed {
			return ownership.Allowed
		}
		return ownership.Undecided
	case namespace != "" && a.failed:
		return ownership.Undecided
	case namespace != "" && a.namespaces != nil && !slices.Contains(a.namespaces, namespace):
		return ownership.Denied
	}
	return a.check(kind.Group, resource, namespace, "get")
}

func (a *requestAccess) canList(kind resourceid.GroupKind, namespace string) ownership.Decision {
	resource, namespaced, known := a.resource(kind)
	switch {
	case !known && a.catalog.Ambiguous(kind):
		// Two resources serve the kind, so no one grant decides it. Denied
		// would drop a gap on it, and an answer would claim to be complete.
		return ownership.Undecided
	case !known:
		// No served resource names it, so there is nothing to read: the read
		// says why. Denied would count its objects as hidden from the user.
		return ownership.Allowed
	case namespace == "" && namespaced:
		return a.anyNamespace(kind, resource)
	case namespace == "":
		return a.check(kind.Group, resource, "", "list")
	case a.failed:
		return ownership.Undecided
	case a.namespaces != nil && !slices.Contains(a.namespaces, namespace):
		return ownership.Denied
	case checkedInNamespace(kind.Group, resource):
		return a.check(kind.Group, resource, namespace, "list")
	}
	return ownership.Allowed
}

// anyNamespace decides whether the user may read a namespaced kind in at
// least one of their namespaces: an ordinary kind wherever namespace access
// reaches. A kind checked per namespace is allowed by a cluster-wide grant,
// and otherwise undecided rather than checked namespace by namespace.
func (a *requestAccess) anyNamespace(kind resourceid.GroupKind, resource string) ownership.Decision {
	switch {
	case a.failed:
		return ownership.Undecided
	case !checkedInNamespace(kind.Group, resource):
		if a.namespaces == nil || len(a.namespaces) > 0 {
			return ownership.Allowed
		}
		return ownership.Denied
	case a.check(kind.Group, resource, "", "list") == ownership.Allowed:
		return ownership.Allowed
	}
	return ownership.Undecided
}

// checkedInNamespace reports the namespaced resources authorized per
// namespace beyond namespace access: those a resource read gates exactly, and
// Calico's policies in either API group.
func checkedInNamespace(group, resource string) bool {
	return k8s.RequiresExactNamespaceAccess(schema.GroupVersionResource{Group: group, Resource: resource}) ||
		group == "projectcalico.org" || group == "crd.projectcalico.org"
}

func (a *requestAccess) check(group, resource, namespace, verb string) ownership.Decision {
	if a.canRead == nil {
		return ownership.Undecided
	}
	allowed, decided := a.canRead(group, resource, namespace, verb)
	switch {
	case !decided:
		return ownership.Undecided
	case allowed:
		return ownership.Allowed
	}
	return ownership.Denied
}

func (a *requestAccess) resource(kind resourceid.GroupKind) (resource string, namespaced, known bool) {
	if b, ok := resourceid.BuiltinForKind(kind.Kind); ok && b.Group == kind.Group {
		return b.Resource, b.Namespaced, true
	}
	if k, ok := a.catalog.Kind(kind); ok {
		return k.Resource, k.Namespaced, true
	}
	return "", false, false
}

func (a *requestAccess) Namespaces() ([]string, bool) {
	if a.failed {
		return []string{}, false
	}
	return a.namespaces, a.namespaces == nil
}

// relationshipsFor answers a fetched resource's Related Resources within the
// request's namespace and kind access. Missing or replaced caches leave the
// answer unavailable so the write guard cannot mistake it for no manager.
func (s *Server) relationshipsFor(r *http.Request, resource any) *topology.Relationships {
	obj, ok := resource.(runtime.Object)
	if !ok {
		return nil
	}
	access := func(c *ownership.Catalog) ownership.Access { return s.ownershipAccess(r, c) }
	conn := k8s.BoundOrCurrent(r.Context())
	rel, _, _ := k8s.AnswerRelationships(conn, conn.ResourceCache(), obj, access, access)
	return rel
}
