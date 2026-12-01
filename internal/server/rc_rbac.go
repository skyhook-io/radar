package server

import (
	"context"
	"net/http"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

// requestScopedChecker adapts Server.canRead into resourcecontext.RefAccessChecker
// with a request-local memoization layer keyed on (verb, group, kind, namespace).
//
// A single resourceContext build emits ~30 candidate refs but only ~5 distinct
// (group, kind, namespace) tuples — most workloads point at ConfigMaps and
// Secrets in their own namespace, plus a ServiceAccount and a Node. Caching
// here collapses the SAR fan-out before reaching s.canRead's per-user cache.
//
// The map is intentionally request-scoped (not server-scoped): server-scoped
// caching is already in pkg/auth.PermissionCache (2-min TTL) and reused via
// s.canRead. The per-request layer exists only to deduplicate the burst this
// builder generates within a single response.
type requestScopedChecker struct {
	s     *Server
	req   *http.Request
	cache map[string]ownership.Decision
}

// newRequestScopedChecker returns a checker scoped to a single HTTP request.
// Not safe for concurrent use across requests; each handler invocation MUST
// construct its own checker.
func (s *Server) newRequestScopedChecker(r *http.Request) *requestScopedChecker {
	return &requestScopedChecker{
		s:     s,
		req:   r,
		cache: make(map[string]ownership.Decision, 8),
	}
}

// workloadReadAccess adapts the request's checker to trace.Deps.CanReadWorkload.
func (s *Server) workloadReadAccess(r *http.Request) func(group, kind, namespace string) bool {
	checker := s.newRequestScopedChecker(r)
	return func(group, kind, namespace string) bool {
		return checker.CanRead(r.Context(), group, kind, namespace)
	}
}

// CanRead implements resourcecontext.RefAccessChecker.
//
// Authorization rules:
//   - Namespaced kinds: SAR on (verb=get, group, resource, namespace).
//   - Cluster-scoped kinds (namespace == ""): SAR on (verb=get, group, resource, "").
//   - Unknown kinds (not in discovery, not in static catalogue) pass through —
//     mirrors the rest of the codebase's unknown-kind passthrough semantics.
//     This is safe because Build only emits refs whose kinds are known to the
//     topology builder (which itself uses discovery); a kind unknown here is a
//     temporary discovery-cold state, not a permission bypass vector.
func (c *requestScopedChecker) CanRead(ctx context.Context, group, kind, namespace string) bool {
	return c.DecideRead(ctx, group, kind, namespace) == ownership.Allowed
}

// DecideRead implements resourcecontext.RefAccessDecider: CanRead's check,
// Undecided when it couldn't be made.
func (c *requestScopedChecker) DecideRead(_ context.Context, group, kind, namespace string) ownership.Decision {
	key := "get|" + group + "|" + kind + "|" + namespace
	if v, ok := c.cache[key]; ok {
		return v
	}

	gvrGroup, resource := k8s.BoundOrCurrent(c.req.Context()).Discovery().LookupResourceGVR(kind, group)
	if resource == "" {
		// Unknown kind — passthrough. See doc comment for rationale.
		c.cache[key] = ownership.Allowed
		return ownership.Allowed
	}

	decision := ownership.Denied
	switch allowed, decided := c.s.canReadDecision(c.req, gvrGroup, resource, namespace, "get"); {
	case !decided:
		decision = ownership.Undecided
	case allowed:
		decision = ownership.Allowed
	}
	c.cache[key] = decision
	return decision
}

// Compile-time assertion that requestScopedChecker satisfies the contract.
var _ resourcecontext.RefAccessDecider = (*requestScopedChecker)(nil)
