package mcp

import (
	"context"

	"github.com/skyhook-io/radar/internal/audit"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func auditOptions(ctx context.Context) *audit.RunOptions {
	conn := k8s.BoundOrCurrent(ctx)
	if auth.UserFromContext(ctx) == nil {
		return &audit.RunOptions{Connection: conn}
	}
	namespaces := filterNamespacesForUser(ctx, nil)
	secrets := namespaces
	if secrets == nil && !canReadInNamespace(ctx, "", "secrets", "", "list") {
		secrets = append([]string{}, mcpAllNamespaceNames(ctx)...)
	}
	secrets = filterNamespacesByCanRead(ctx, "", "secrets", "list", secrets)
	if secrets == nil {
		if rest, _, narrowed := k8s.WithoutBlockedSecretNamespaces(conn, auth.UserFromContext(ctx), "", "secrets", nil); narrowed {
			secrets = rest
		}
	}
	var policyCandidates []string
	if namespaces == nil {
		policyCandidates = mcpAllNamespaceNames(ctx)
	}
	scope := audit.ResolveReadScope(conn.DynamicResourceCache(), namespaces, secrets, func(group, resource, ns string) bool { return canReadInNamespace(ctx, group, resource, ns, "list") }, policyCandidates)
	return &audit.RunOptions{Connection: conn, Scope: scope}
}
