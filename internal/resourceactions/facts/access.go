package facts

import (
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// AccessFunc builds the request's ownership.Access once the session's
// discovery catalog is known.
type AccessFunc func(*ownership.Catalog) ownership.Access

// DecisionFunc evaluates a single request-scoped Kubernetes RBAC check,
// matching Server.canReadDecision and mcp.canReadInNamespaceDecision.
// decided is false when the review could not be completed (fail-closed as
// ownership.Undecided).
type DecisionFunc func(group, resource, namespace, verb string) (allowed, decided bool)

// NewExactAccess adapts a per-tuple RBAC decision function into an
// ownership.Access suitable for preview fact lookups.
//
// Secondary fact kinds (HPAs, KEDA ScaledObjects, Argo CD Applications, Flux
// Kustomizations and HelmReleases) are checked with the "list" verb because
// discovering which controller targets a workload requires enumerating that
// kind. Other kinds (the previewed workload itself and any controller
// ownerReference ancestors) are checked with "get".
//
// Unlike namespace-discovery-gated access, exact checks do not require
// "list pods" in a GitOps control-plane namespace (such as argocd or
// flux-system) for a caller who has direct RBAC on Applications or
// Kustomizations there.
func NewExactAccess(catalog *ownership.Catalog, check DecisionFunc) ownership.Access {
	if check == nil {
		return undecidedAccess{}
	}
	return &exactAccess{
		catalog: catalog,
		check:   check,
		cache:   make(map[exactAccessKey]ownership.Decision),
	}
}

type exactAccessKey struct {
	kind      resourceid.GroupKind
	namespace string
}

type exactAccess struct {
	catalog *ownership.Catalog
	check   DecisionFunc
	cache   map[exactAccessKey]ownership.Decision
}

func (a *exactAccess) CanRead(kind resourceid.GroupKind, namespace string) ownership.Decision {
	key := exactAccessKey{kind: kind, namespace: namespace}
	if d, ok := a.cache[key]; ok {
		return d
	}
	d := a.evaluate(kind, namespace)
	a.cache[key] = d
	return d
}

func (a *exactAccess) evaluate(kind resourceid.GroupKind, namespace string) ownership.Decision {
	resource, known := a.resolveResource(kind)
	switch {
	case !known && a.catalog != nil && a.catalog.Ambiguous(kind):
		return ownership.Undecided
	case !known:
		// Unserved kinds hold nothing to read; returning Allowed lets the
		// cache/catalog layer report why instead of mislabeling it as Denied.
		return ownership.Allowed
	}
	verb := "get"
	if isEnumeratedFactKind(kind) {
		verb = "list"
	}
	allowed, decided := a.check(kind.Group, resource, namespace, verb)
	switch {
	case !decided:
		return ownership.Undecided
	case allowed:
		return ownership.Allowed
	default:
		return ownership.Denied
	}
}

func (a *exactAccess) resolveResource(kind resourceid.GroupKind) (string, bool) {
	if b, ok := resourceid.BuiltinForKind(kind.Kind); ok && b.Group == kind.Group {
		return b.Resource, true
	}
	if a.catalog != nil {
		if k, ok := a.catalog.Kind(kind); ok {
			return k.Resource, true
		}
	}
	return "", false
}

// Namespaces reports that namespace visibility is decided per kind by CanRead
// rather than pre-filtered by a pod/deployment namespace sentinel.
func (a *exactAccess) Namespaces() ([]string, bool) {
	return nil, true
}

func isEnumeratedFactKind(gk resourceid.GroupKind) bool {
	if ownership.IsRecordingManager(gk) {
		return true
	}
	return gk == kindHPA || gk == kindScaledObject
}

type undecidedAccess struct{}

func (undecidedAccess) CanRead(resourceid.GroupKind, string) ownership.Decision {
	return ownership.Undecided
}

func (undecidedAccess) Namespaces() ([]string, bool) {
	return []string{}, false
}
