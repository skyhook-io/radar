package mcp

import (
	"context"

	"github.com/skyhook-io/radar/internal/server"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/ownership"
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
	return server.NewOwnershipAccess(server.OwnershipAccessOptions{
		Catalog:          catalog,
		Namespaces:       namespaces,
		NamespacesFailed: failed,
		ExactGet:         exactGet,
		CanRead: func(group, resource, namespace, verb string) (bool, bool) {
			return canReadInNamespaceDecision(ctx, group, resource, namespace, verb)
		},
	})
}
