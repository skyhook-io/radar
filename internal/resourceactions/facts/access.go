package facts

import (
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// NewExactAccess adapts a per-tuple RBAC decision function (matching
// Server.canReadDecision / mcp.canReadInNamespaceDecision) into an
// ownership.Access for preview fact lookups.
//
// Enumerated secondary kinds (HPAs, KEDA ScaledObjects, Argo CD Applications,
// Flux Kustomizations and HelmReleases) check "list"; the target and controller
// ancestors check "get". Unlike namespace-discovery-gated access, exact checks
// do not require "list pods" in control-plane namespaces like argocd or
// flux-system.
func NewExactAccess(catalog *ownership.Catalog, check func(group, resource, namespace, verb string) (allowed, decided bool)) ownership.Access {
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
	check   func(group, resource, namespace, verb string) (allowed, decided bool)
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
	if !known {
		if a.catalog != nil && a.catalog.Ambiguous(kind) {
			return ownership.Undecided
		}
		// Unserved kinds hold nothing to read; let catalog/cache report why.
		return ownership.Allowed
	}
	verb := "get"
	if ownership.IsRecordingManager(kind) || kind == kindHPA || kind == kindScaledObject {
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

func (a *exactAccess) Namespaces() ([]string, bool) { return nil, true }

type undecidedAccess struct{}

func (undecidedAccess) CanRead(resourceid.GroupKind, string) ownership.Decision {
	return ownership.Undecided
}
func (undecidedAccess) Namespaces() ([]string, bool) { return []string{}, false }
