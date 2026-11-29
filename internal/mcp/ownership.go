package mcp

import (
	"context"
	"slices"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ownershipAccess is what an MCP request's user may read: an exact get check
// per kind and namespace, as the resource context gates every reference it
// emits. Without authentication, everything.
func ownershipAccess(ctx context.Context, catalog *ownership.Catalog) ownership.Access {
	return newMCPOwnershipAccess(ctx, catalog, true)
}

// namespaceOwnershipAccess mirrors REST's Server.ownershipAccess (namespace-level
// visibility with per-namespace list checks only for kinds that require exact
// namespace access). Used for workload-source GitOps manager selection so MCP
// and REST agree on manager ambiguity before exact get gates the chosen manager
// and any Flux sources.
func namespaceOwnershipAccess(ctx context.Context, catalog *ownership.Catalog) ownership.Access {
	return newMCPOwnershipAccess(ctx, catalog, false)
}

func newMCPOwnershipAccess(ctx context.Context, catalog *ownership.Catalog, exactGet bool) ownership.Access {
	if pkgauth.UserFromContext(ctx) == nil {
		return ownership.Unrestricted()
	}
	namespaces, failed := filterNamespacesForUserWithStatus(ctx, nil)
	return &mcpAccess{
		ctx:        ctx,
		catalog:    catalog,
		namespaces: namespaces,
		failed:     failed,
		exactGet:   exactGet,
	}
}

type mcpAccess struct {
	ctx     context.Context
	catalog *ownership.Catalog
	// namespaces are the user's, nil for every one; failed: they couldn't be discovered.
	namespaces []string
	failed     bool
	exactGet   bool
}

// CanRead's checks are memoized on the user's permissions, so asking again
// costs a lookup.
func (a *mcpAccess) CanRead(kind resourceid.GroupKind, namespace string) ownership.Decision {
	if !a.exactGet {
		return a.canList(kind, namespace)
	}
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
		// In at least one of the user's namespaces: a cluster-wide grant
		// allows it; anything else would take a check per namespace.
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

func (a *mcpAccess) canList(kind resourceid.GroupKind, namespace string) ownership.Decision {
	resource, namespaced, known := a.resource(kind)
	switch {
	case !known && a.catalog.Ambiguous(kind):
		return ownership.Undecided
	case !known:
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

func (a *mcpAccess) anyNamespace(kind resourceid.GroupKind, resource string) ownership.Decision {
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

func checkedInNamespace(group, resource string) bool {
	return k8s.RequiresExactNamespaceAccess(schema.GroupVersionResource{Group: group, Resource: resource}) ||
		group == "projectcalico.org" || group == "crd.projectcalico.org"
}

func (a *mcpAccess) resource(kind resourceid.GroupKind) (resource string, namespaced, known bool) {
	if b, ok := resourceid.BuiltinForKind(kind.Kind); ok && b.Group == kind.Group {
		return b.Resource, b.Namespaced, true
	}
	if k, ok := a.catalog.Kind(kind); ok {
		return k.Resource, k.Namespaced, true
	}
	return "", false, false
}

func (a *mcpAccess) check(group, resource, namespace, verb string) ownership.Decision {
	allowed, decided := canReadInNamespaceDecision(a.ctx, group, resource, namespace, verb)
	switch {
	case !decided:
		return ownership.Undecided
	case allowed:
		return ownership.Allowed
	}
	return ownership.Denied
}

func (a *mcpAccess) Namespaces() ([]string, bool) {
	if a.failed {
		return []string{}, false
	}
	return a.namespaces, a.namespaces == nil
}
