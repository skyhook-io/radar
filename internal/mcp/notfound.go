package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/k8s"
)

// Not-found errors are prompts: a wrong kind or namespace guess should cost
// the agent one corrected call, not a search expedition. On not-found we do a
// cheap cached-lister sweep for the same name under a different kind (same
// namespace) and the same kind in another namespace, and say exactly how to
// retry. Cross-namespace suggestions are RBAC-gated — we never reveal a
// resource in a namespace the caller can't access. Secrets are excluded from
// suggestions entirely.
const maxNotFoundSuggestions = 3

// endpointSliceHintSARTimeout caps the optional SubjectAccessReview used to
// decide whether an EndpointSlice not-found hint may mention a same-named
// Service. A slow apiserver review must not stall an already-completed 404.
var endpointSliceHintSARTimeout = 2 * time.Second

// notFoundError wraps a not-found error with retry suggestions when the
// cache knows a likely match. Falls back to the bare error otherwise.
func notFoundError(ctx context.Context, baseErr error, kind, namespace, name string) error {
	if s := notFoundSuggestion(ctx, kind, namespace, name); s != "" {
		return fmt.Errorf("resource not found: %w — %s", baseErr, s)
	}
	return fmt.Errorf("resource not found: %w", baseErr)
}

type notFoundProbe struct {
	kind       string
	existsIn   func(namespace, name string) bool
	namespaces func(name string) []string
}

func notFoundProbes(cache *k8s.ResourceCache) []notFoundProbe {
	var probes []notFoundProbe
	everything := labels.Everything()
	if l := cache.Deployments(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "Deployment",
			existsIn: func(ns, name string) bool {
				_, err := l.Deployments(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	if l := cache.StatefulSets(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "StatefulSet",
			existsIn: func(ns, name string) bool {
				_, err := l.StatefulSets(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	if l := cache.DaemonSets(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "DaemonSet",
			existsIn: func(ns, name string) bool {
				_, err := l.DaemonSets(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	if l := cache.Services(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "Service",
			existsIn: func(ns, name string) bool {
				_, err := l.Services(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	if l := cache.ConfigMaps(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "ConfigMap",
			existsIn: func(ns, name string) bool {
				_, err := l.ConfigMaps(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	if l := cache.CronJobs(); l != nil {
		probes = append(probes, notFoundProbe{
			kind: "CronJob",
			existsIn: func(ns, name string) bool {
				_, err := l.CronJobs(ns).Get(name)
				return err == nil
			},
			namespaces: func(name string) []string {
				items, _ := l.List(everything)
				var out []string
				for _, item := range items {
					if item.Name == name {
						out = append(out, item.Namespace)
					}
				}
				return out
			},
		})
	}
	return probes
}

func kindMatchesProbe(requested, probeKind string) bool {
	r := strings.ToLower(strings.TrimSpace(requested))
	p := strings.ToLower(probeKind)
	return r == p || r == p+"s" || strings.TrimSuffix(r, "es") == p
}

func directReadBuiltinGVR(kind, group string) (schema.GroupVersionResource, bool) {
	gvr, ok := k8s.BuiltinGVRAnyGroup(strings.TrimSpace(kind))
	if !ok {
		return schema.GroupVersionResource{}, false
	}
	if group != "" && !strings.EqualFold(strings.TrimSpace(group), gvr.Group) {
		return schema.GroupVersionResource{}, false
	}
	if !k8s.ShouldBypassDynamicInformer(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}

func isCoreEndpointSliceGVR(gvr schema.GroupVersionResource) bool {
	return gvr.Group == "discovery.k8s.io" && gvr.Resource == "endpointslices"
}

func listResourcesCall(resource, group, namespace string) string {
	var args []string
	args = append(args, fmt.Sprintf("kind=%q", resource))
	if group != "" {
		args = append(args, fmt.Sprintf("group=%q", group))
	}
	if namespace != "" {
		args = append(args, fmt.Sprintf("namespace=%q", namespace))
	}
	return "list_resources(" + strings.Join(args, ", ") + ")"
}

func canSeeService(ctx context.Context, cache *k8s.ResourceCache, namespace, name string) bool {
	if cache == nil || namespace == "" || name == "" {
		return false
	}
	if cache.Services() == nil {
		return false
	}
	// Cap the entire authorization path (namespace discovery + per-kind SAR) so
	// an optional hint cannot stall an already-completed 404.
	sarCtx, cancel := context.WithTimeout(ctx, endpointSliceHintSARTimeout)
	defer cancel()
	if !checkNamespaceAccess(sarCtx, namespace) || pinExcludesVisible(sarCtx, []string{namespace}) {
		return false
	}
	// Authorize before checking the shared cache so an uncached SAR round-trip
	// cannot reveal Service existence via timing when the caller is denied.
	if !canReadInNamespace(sarCtx, "", "services", namespace, "get") {
		return false
	}
	// Revalidate both the bound connection and its cache after the review in
	// case the connection retired or rotated while authorization was in flight.
	if !k8s.StillBound(ctx) || k8s.BoundOrCurrent(ctx).ResourceCache() != cache {
		return false
	}
	svcLister := cache.Services()
	if svcLister == nil {
		return false
	}
	_, err := svcLister.Services(namespace).Get(name)
	return err == nil
}

// endpointSliceNotFoundHint explains Kubernetes' generated-suffix naming for
// EndpointSlices (<service>-<hash>) and points to supported MCP calls.
// EndpointSlices are also a direct-read kind not indexed by search, so
// list_resources is the right fallback rather than search. Service existence
// is revealed only when the caller can read Services in that namespace so a
// not-found hint cannot become an RBAC existence oracle.
func endpointSliceNotFoundHint(ctx context.Context, group, namespace, name string) string {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	listCall := listResourcesCall("endpointslices", group, namespace)
	if namespace != "" {
		if canSeeService(ctx, cache, namespace, name) {
			return fmt.Sprintf(
				"EndpointSlices typically use generated names (<service>-<hash>); found Service %s/%s — call diagnose(kind=\"service\", namespace=%q, name=%q) or get_resource(kind=\"service\", namespace=%q, name=%q), or call %s",
				namespace, name, namespace, name, namespace, name, listCall,
			)
		}
		return fmt.Sprintf(
			"EndpointSlices typically use generated names (<service>-<hash>); call %s to find slices in this namespace",
			listCall,
		)
	}
	return fmt.Sprintf("EndpointSlices typically use generated names (<service>-<hash>); call %s to find slices", listCall)
}

func notFoundSuggestion(ctx context.Context, kind, namespace, name string) string {
	return notFoundSuggestionWithGroup(ctx, kind, "", namespace, name)
}

func notFoundSuggestionWithGroup(ctx context.Context, kind, group, namespace, name string) string {
	if gvr, ok := directReadBuiltinGVR(kind, group); ok {
		if isCoreEndpointSliceGVR(gvr) {
			return endpointSliceNotFoundHint(ctx, gvr.Group, namespace, name)
		}
		parts := notFoundAlternatives(ctx, kind, namespace, name)
		if len(parts) == 0 {
			return ""
		}
		return strings.Join(parts, "; ") + "; or call " + listResourcesCall(gvr.Resource, gvr.Group, namespace)
	}
	parts := notFoundAlternatives(ctx, kind, namespace, name)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + "; or use search"
}

// notFoundNext is what get_resource's agent can try after a miss: the same
// name under another kind or namespace, else a search (or list_resources for
// direct-read built-ins that search does not index).
func notFoundNext(ctx context.Context, kind, namespace, name string) string {
	return notFoundNextWithGroup(ctx, kind, "", namespace, name)
}

func notFoundNextWithGroup(ctx context.Context, kind, group, namespace, name string) string {
	if gvr, ok := directReadBuiltinGVR(kind, group); ok {
		if isCoreEndpointSliceGVR(gvr) {
			return endpointSliceNotFoundHint(ctx, gvr.Group, namespace, name) + "."
		}
		fallback := fmt.Sprintf("call %s to list them", listResourcesCall(gvr.Resource, gvr.Group, namespace))
		if parts := notFoundAlternatives(ctx, kind, namespace, name); len(parts) > 0 {
			return upperFirst(strings.Join(parts, "; ")) + ". Otherwise, " + fallback + "."
		}
		return upperFirst(fallback) + "."
	}
	// Naming the kind lets search reach kinds a broad search skips, such as
	// deferred ones and Events.
	search := fmt.Sprintf("call search with query %q to look for it in every namespace you can read", "kind:"+kind+" "+name)
	if parts := notFoundAlternatives(ctx, kind, namespace, name); len(parts) > 0 {
		return upperFirst(strings.Join(parts, "; ")) + ". Otherwise, " + search + "."
	}
	return upperFirst(search) + "."
}

// notFoundAlternatives lists objects with the requested name under another
// kind in the same namespace, or the same kind in another namespace the
// caller can access, each with the retry that reaches it.
func notFoundAlternatives(ctx context.Context, kind, namespace, name string) []string {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil || name == "" {
		return nil
	}
	probes := notFoundProbes(cache)
	var parts []string

	// Same name under a different kind in the same namespace — the classic
	// "diagnose StatefulSet postgresql" when it's a Deployment.
	if namespace != "" {
		for _, p := range probes {
			if kindMatchesProbe(kind, p.kind) {
				continue
			}
			if p.existsIn(namespace, name) {
				parts = append(parts, fmt.Sprintf("found %s %s/%s — retry with kind=%s", p.kind, namespace, name, strings.ToLower(p.kind)))
				if len(parts) >= maxNotFoundSuggestions {
					break
				}
			}
		}
	}

	// Same kind in another namespace the caller can access.
	if len(parts) < maxNotFoundSuggestions {
		for _, p := range probes {
			if !kindMatchesProbe(kind, p.kind) {
				continue
			}
			for _, ns := range p.namespaces(name) {
				if ns == namespace || !checkNamespaceAccess(ctx, ns) {
					continue
				}
				parts = append(parts, fmt.Sprintf("found %s %s/%s — retry with namespace=%s", p.kind, ns, name, ns))
				if len(parts) >= maxNotFoundSuggestions {
					break
				}
			}
			break
		}
	}

	return parts
}
