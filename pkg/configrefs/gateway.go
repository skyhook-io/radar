package configrefs

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Gateway API reference defaults: an omitted backendRef group/kind names a core
// Service, an omitted parentRef group/kind names a Gateway, and an omitted
// namespace is the route's own. An explicit group or kind always wins, so a
// mesh parentRef to a Service or a backendRef to a same-named custom kind must
// never be joined to a Gateway or core Service that happens to share the name.

const (
	GatewayAPIGroup              = "gateway.networking.k8s.io"
	InferenceExtensionGroup      = "inference.networking.k8s.io"
	InferenceExtensionAlphaGroup = "inference.networking.x-k8s.io"
	LLMDGroup                    = "llm-d.ai"
)

// GatewayBackendIsService reports whether a route backendRef names a core Service.
func GatewayBackendIsService(ref map[string]any) bool {
	group, _ := ref["group"].(string)
	kind, _ := ref["kind"].(string)
	return group == "" && (kind == "" || kind == "Service")
}

// GatewayBackendInferencePoolGroup reports whether a route backendRef names a
// Gateway API Inference Extension InferencePool (v1 or v1alpha2), returning its
// API group. An omitted group/kind always names a core Service and never matches.
func GatewayBackendInferencePoolGroup(ref map[string]any) (string, bool) {
	group, _ := ref["group"].(string)
	kind, _ := ref["kind"].(string)
	if kind != "InferencePool" {
		return "", false
	}
	if group == InferenceExtensionGroup || group == InferenceExtensionAlphaGroup {
		return group, true
	}
	return "", false
}

// GatewayParentIsGateway reports whether a route parentRef names a Gateway.
func GatewayParentIsGateway(ref map[string]any) bool {
	group, hasGroup := ref["group"].(string)
	kind, _ := ref["kind"].(string)
	return (!hasGroup || group == GatewayAPIGroup) && (kind == "" || kind == "Gateway")
}

// gatewayParentIsListenerSet reports whether a route parentRef names a
// ListenerSet, which carries more listeners for the Gateway its own parentRef
// names.
func gatewayParentIsListenerSet(ref map[string]any) bool {
	return gatewayRefGroup(ref) == GatewayAPIGroup && gatewayRefKind(ref) == "ListenerSet"
}

// GatewayParentRefTarget is the object a parentRef names, after Gateway API
// defaulting. namespace is the referring object's own. The parentRef's
// sectionName and port aren't part of it, and a missing name stays empty.
func GatewayParentRefTarget(ref map[string]any, namespace string) resourceid.Ref {
	name, _ := ref["name"].(string)
	return resourceid.Ref{Group: gatewayRefGroup(ref), Kind: gatewayRefKind(ref), Namespace: GatewayRefNamespace(ref, namespace), Name: name}
}

// GatewayParentRefSelectsListener reports whether a parentRef selects the
// listener of its parent with this name and port: its sectionName and port,
// where set, must match. The caller has matched the parent itself
// (GatewayParentRefTarget). It doesn't say the listener accepts the route.
func GatewayParentRefSelectsListener(ref map[string]any, name string, port int64) bool {
	if section, _ := ref["sectionName"].(string); section != "" && section != name {
		return false
	}
	want := ref["port"]
	if want == nil {
		return true
	}
	p, ok := gatewayPortValue(want)
	return ok && p == port
}

// GatewayRefNamespace returns the reference's namespace, defaulting to the route's.
func GatewayRefNamespace(ref map[string]any, routeNamespace string) string {
	if ns, _ := ref["namespace"].(string); ns != "" {
		return ns
	}
	return routeNamespace
}

// GatewayParentRefInSpec reports whether a status.parents[].parentRef still
// names one of the route's spec.parentRefs, by exact reference identity after
// Gateway API defaulting: group, kind, namespace, name, sectionName and port
// must all agree. sectionName and port are part of that identity and are NOT
// wildcarded — an unset field matches only an unset field — so narrowing or
// widening a parentRef's scope retires the status entry recorded for the old
// scope. routeNamespace defaults an omitted namespace on EITHER side, resolved
// independently, so an omitted status namespace never inherits an explicit spec
// namespace. A status entry that matches no spec parentRef exactly is stale,
// unless GatewayParentRefExpandsSpec accepts it as a listener-scoped report for
// an unscoped spec parentRef.
func GatewayParentRefInSpec(statusRef map[string]any, specParentRefs []any, routeNamespace string) bool {
	if len(statusRef) == 0 {
		return false
	}
	for _, sp := range specParentRefs {
		specRef, ok := sp.(map[string]any)
		if !ok {
			continue
		}
		if gatewayParentRefsEqual(statusRef, specRef, routeNamespace) {
			return true
		}
	}
	return false
}

// GatewayParentRefExpandsSpec reports whether a status.parents[].parentRef is a
// listener-scoped report (sectionName or port set) for a Gateway that one of the
// route's spec.parentRefs names without a sectionName or port. NGINX Gateway
// Fabric writes the listener into status this way when the Gateway has a single
// listener, so the exact match in GatewayParentRefInSpec misses its reports.
//
// This is identity only. Widening a scoped parentRef to an unscoped one leaves
// the old scoped report behind in the same shape, so the caller must also
// require the report's conditions to describe the route's current generation.
func GatewayParentRefExpandsSpec(statusRef map[string]any, specParentRefs []any, routeNamespace string) bool {
	if !gatewayRefScoped(statusRef) || !GatewayParentIsGateway(statusRef) {
		return false
	}
	for _, sp := range specParentRefs {
		specRef, ok := sp.(map[string]any)
		if !ok || gatewayRefScoped(specRef) {
			continue
		}
		if gatewaySameParent(statusRef, specRef, routeNamespace) {
			return true
		}
	}
	return false
}

func gatewayRefScoped(ref map[string]any) bool {
	section, _ := ref["sectionName"].(string)
	_, hasPort := ref["port"]
	return section != "" || hasPort
}

// gatewaySameParent compares the parent object two parentRefs name, ignoring
// the listener scope (sectionName and port).
func gatewaySameParent(a, b map[string]any, routeNamespace string) bool {
	if gatewayRefGroup(a) != gatewayRefGroup(b) {
		return false
	}
	if gatewayRefKind(a) != gatewayRefKind(b) {
		return false
	}
	if GatewayRefNamespace(a, routeNamespace) != GatewayRefNamespace(b, routeNamespace) {
		return false
	}
	an, _ := a["name"].(string)
	bn, _ := b["name"].(string)
	return an == bn
}

func gatewayParentRefsEqual(a, b map[string]any, routeNamespace string) bool {
	if !gatewaySameParent(a, b, routeNamespace) {
		return false
	}
	as, _ := a["sectionName"].(string)
	bs, _ := b["sectionName"].(string)
	if as != bs {
		return false
	}
	return gatewayRefPortEqual(a, b)
}

// gatewayRefGroup returns the parentRef's API group, distinguishing an omitted
// group (defaults to the Gateway group) from an explicit empty group (the core
// group) — mirroring GatewayParentIsGateway, and deliberately NOT collapsing ""
// into the Gateway group the way the display-only detector helper does.
func gatewayRefGroup(ref map[string]any) string {
	if g, ok := ref["group"].(string); ok {
		return g
	}
	return GatewayAPIGroup
}

// gatewayRefKind returns the parentRef's kind. Kind defaults to Gateway
// independently of group; an absent or empty kind is Gateway.
func gatewayRefKind(ref map[string]any) string {
	if k, ok := ref["kind"].(string); ok && k != "" {
		return k
	}
	return "Gateway"
}

// gatewayRefPortEqual compares the optional port of two parentRefs. Presence is
// compared separately from value: both absent is equal, one absent is not, and
// a present-but-unparseable port never compares equal (so schema-invalid data
// cannot accidentally match).
func gatewayRefPortEqual(a, b map[string]any) bool {
	av, aPresent := a["port"]
	bv, bPresent := b["port"]
	if aPresent != bPresent {
		return false
	}
	if !aPresent {
		return true
	}
	an, aok := gatewayPortValue(av)
	bn, bok := gatewayPortValue(bv)
	if !aok || !bok {
		return false
	}
	return an == bn
}

func gatewayPortValue(v any) (int64, bool) {
	switch t := v.(type) {
	case int64:
		return t, true
	case int32:
		return int64(t), true
	case int:
		return int64(t), true
	case float64:
		return int64(t), true
	default:
		return 0, false
	}
}

// GatewayRouteKinds are the Gateway API route kinds.
var GatewayRouteKinds = []string{"HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute"}

// GatewayRouteParents returns the Gateways a route's parentRefs name directly,
// in their namespaces. A parent that is a ListenerSet is left out: see
// VisitGatewayRouteListenerSets.
func GatewayRouteParents(route *unstructured.Unstructured) []PathRef {
	var refs []PathRef
	VisitGatewayRouteParents(route, func(ref PathRef) { refs = append(refs, ref) })
	return refs
}

// VisitGatewayRouteParents visits references without retaining a slice.
func VisitGatewayRouteParents(route *unstructured.Unstructured, visit func(PathRef)) {
	parents, _, _ := borrowedSlice(route.Object, "spec", "parentRefs")
	for _, p := range parents {
		m, ok := p.(map[string]any)
		name, _ := m["name"].(string)
		if !ok || name == "" || !GatewayParentIsGateway(m) {
			continue
		}
		visit(PathRef{Ref: resourceid.Ref{Group: GatewayAPIGroup, Kind: "Gateway", Namespace: GatewayRefNamespace(m, route.GetNamespace()), Name: name}, Path: "spec.parentRefs[]"})
	}
}

// VisitGatewayRouteListenerSets visits the ListenerSets a route's parentRefs
// name, once per parentRef, whether or not they exist or are attached. Such a
// parentRef selects the ListenerSet's listeners only, which are served by the
// Gateway ListenerSetGateway returns.
func VisitGatewayRouteListenerSets(route *unstructured.Unstructured, visit func(PathRef)) {
	parents, _, _ := borrowedSlice(route.Object, "spec", "parentRefs")
	for _, p := range parents {
		m, _ := p.(map[string]any)
		if m == nil || !gatewayParentIsListenerSet(m) {
			continue
		}
		if ref := GatewayParentRefTarget(m, route.GetNamespace()); ref.Name != "" {
			visit(PathRef{Ref: ref, Path: "spec.parentRefs[]"})
		}
	}
}

// ListenerSetGateway returns the Gateway a ListenerSet's parentRef names,
// which may be in another namespace, and false when it names none. It says
// nothing about whether the Gateway takes the ListenerSet: see
// ListenerSetAttachmentTo.
func ListenerSetGateway(listenerSet *unstructured.Unstructured) (PathRef, bool) {
	ref, _, _ := unstructured.NestedMap(listenerSet.Object, "spec", "parentRef")
	if ref == nil || !GatewayParentIsGateway(ref) {
		return PathRef{}, false
	}
	target := GatewayParentRefTarget(ref, listenerSet.GetNamespace())
	return PathRef{Ref: target, Path: "spec.parentRef"}, target.Name != ""
}

// ListenerSetState is whether a Gateway takes a ListenerSet's listeners.
type ListenerSetState uint8

const (
	// ListenerSetPending: no controller has accepted or refused it yet.
	ListenerSetPending ListenerSetState = iota
	ListenerSetAttached
	ListenerSetRejected
)

// ListenerSetAttachment is a ListenerSet's state on its Gateway. Reason and
// Message are the controller's, empty when it gave none, except where the
// Gateway's own spec refuses the ListenerSet (ListenerSetAttachmentTo).
type ListenerSetAttachment struct {
	State   ListenerSetState
	Reason  string
	Message string
}

// GatewayAllowsListenerSets is whether a Gateway's spec.allowedListeners lets
// any ListenerSet attach. By default none may.
func GatewayAllowsListenerSets(gateway *unstructured.Unstructured) bool {
	from, _, _ := unstructured.NestedString(gateway.Object, "spec", "allowedListeners", "namespaces", "from")
	return from != "" && from != "None"
}

// ListenerSetAttachmentTo reports whether gateway, the one the ListenerSet's
// parentRef names, takes its listeners. That needs both the Gateway's
// spec.allowedListeners and the controller's Accepted=True. A namespace selector
// isn't evaluated here: the controller's answer stands for it.
func ListenerSetAttachmentTo(listenerSet, gateway *unstructured.Unstructured) ListenerSetAttachment {
	from, _, _ := unstructured.NestedString(gateway.Object, "spec", "allowedListeners", "namespaces", "from")
	if !GatewayAllowsListenerSets(gateway) || from == "Same" && listenerSet.GetNamespace() != gateway.GetNamespace() {
		return ListenerSetAttachment{State: ListenerSetRejected, Reason: "NotAllowed", Message: "the Gateway's spec.allowedListeners doesn't allow ListenerSets from this namespace"}
	}
	return ListenerSetAcceptance(listenerSet)
}

// ListenerSetAcceptance is what the ListenerSet's Accepted condition says; a
// missing or Unknown one is pending. It doesn't look at the Gateway, so it also
// serves where that can't be read.
func ListenerSetAcceptance(listenerSet *unstructured.Unstructured) ListenerSetAttachment {
	accepted, _ := conditions.Find(listenerSet, "Accepted")
	out := ListenerSetAttachment{Reason: accepted.Reason, Message: accepted.Message}
	switch accepted.Status {
	case "True":
		out.State = ListenerSetAttached
	case "False":
		out.State = ListenerSetRejected
	}
	return out
}

// GatewayRouteBackendServices returns the Services a route's rules send
// traffic to, in their namespaces. A backend in another namespace is listed
// whether or not a ReferenceGrant permits it.
func GatewayRouteBackendServices(route *unstructured.Unstructured) []PathRef {
	var refs []PathRef
	VisitGatewayRouteBackendServices(route, func(ref PathRef) { refs = append(refs, ref) })
	return refs
}

// VisitGatewayRouteBackendServices visits references without retaining a slice.
func VisitGatewayRouteBackendServices(route *unstructured.Unstructured, visit func(PathRef)) {
	rules, _, _ := borrowedSlice(route.Object, "spec", "rules")
	for _, rule := range rules {
		r, _ := rule.(map[string]any)
		backends, _, _ := borrowedSlice(r, "backendRefs")
		for _, b := range backends {
			m, ok := b.(map[string]any)
			name, _ := m["name"].(string)
			if !ok || name == "" || !GatewayBackendIsService(m) {
				continue
			}
			visit(PathRef{Ref: resourceid.Ref{Kind: "Service", Namespace: GatewayRefNamespace(m, route.GetNamespace()), Name: name}, Path: "spec.rules[].backendRefs[]"})
		}
	}
}

// VisitGatewayRouteBackendInferencePools visits InferencePool backends a
// Gateway API route sends traffic to, preserving each backendRef's exact
// Inference Extension API group (v1 or v1alpha2).
func VisitGatewayRouteBackendInferencePools(route *unstructured.Unstructured, visit func(PathRef)) {
	rules, _, _ := borrowedSlice(route.Object, "spec", "rules")
	for _, rule := range rules {
		r, _ := rule.(map[string]any)
		backends, _, _ := borrowedSlice(r, "backendRefs")
		for _, b := range backends {
			m, ok := b.(map[string]any)
			name, _ := m["name"].(string)
			if !ok || name == "" {
				continue
			}
			group, isPool := GatewayBackendInferencePoolGroup(m)
			if !isPool {
				continue
			}
			visit(PathRef{
				Ref:  resourceid.Ref{Group: group, Kind: "InferencePool", Namespace: GatewayRefNamespace(m, route.GetNamespace()), Name: name},
				Path: "spec.rules[].backendRefs[]",
			})
		}
	}
}

// VisitInferencePoolExtensionService visits the core Service referenced by an
// InferencePool's spec.endpointPickerRef (v1) or spec.extensionRef (v1alpha2).
// Non-core groups or non-Service kinds are ignored so custom extension kinds
// never falsely resolve to a same-named core Service.
func VisitInferencePoolExtensionService(pool *unstructured.Unstructured, visit func(PathRef)) {
	if pool == nil {
		return
	}
	spec, _ := pool.Object["spec"].(map[string]any)
	if spec == nil {
		return
	}
	for _, field := range []string{"endpointPickerRef", "extensionRef"} {
		ref, ok := spec[field].(map[string]any)
		if !ok {
			continue
		}
		name, _ := ref["name"].(string)
		if name == "" {
			continue
		}
		group, _ := ref["group"].(string)
		kind, _ := ref["kind"].(string)
		if group != "" || (kind != "" && kind != "Service") {
			continue
		}
		visit(PathRef{
			Ref:  resourceid.Ref{Kind: "Service", Namespace: pool.GetNamespace(), Name: name},
			Path: "spec." + field,
		})
		return
	}
}

// VisitInferenceObjectivePool visits the InferencePool referenced by an
// InferenceObjective's spec.poolRef.
func VisitInferenceObjectivePool(obj *unstructured.Unstructured, visit func(PathRef)) {
	if obj == nil {
		return
	}
	ref, found, _ := unstructured.NestedMap(obj.Object, "spec", "poolRef")
	if !found || len(ref) == 0 {
		return
	}
	name, _ := ref["name"].(string)
	if name == "" {
		return
	}
	kind, _ := ref["kind"].(string)
	if kind != "" && kind != "InferencePool" {
		return
	}
	group, _ := ref["group"].(string)
	if group == "" {
		// Upstream InferenceObjective (both inference.networking.x-k8s.io/v1alpha2
		// and llm-d.ai/v1alpha2) defaults poolRef.group to inference.networking.k8s.io.
		group = InferenceExtensionGroup
	}
	if group != InferenceExtensionGroup && group != InferenceExtensionAlphaGroup {
		return
	}
	visit(PathRef{
		Ref:  resourceid.Ref{Group: group, Kind: "InferencePool", Namespace: obj.GetNamespace(), Name: name},
		Path: "spec.poolRef",
	})
}

// GatewayClassOf returns the GatewayClass a Gateway names.
func GatewayClassOf(gateway *unstructured.Unstructured) (PathRef, bool) {
	name, _, _ := unstructured.NestedString(gateway.Object, "spec", "gatewayClassName")
	if name == "" {
		return PathRef{}, false
	}
	return PathRef{Ref: resourceid.Ref{Group: GatewayAPIGroup, Kind: "GatewayClass", Name: name}, Path: "spec.gatewayClassName"}, true
}

// VisitGatewayRouteTraefikMiddlewares visits the Traefik Middlewares a Gateway
// API route's ExtensionRef filters run, in rules and on backendRefs. An
// extensionRef is a local reference, so the Middleware is in the route's
// namespace; Traefik's Gateway provider reads only the traefik.io group.
func VisitGatewayRouteTraefikMiddlewares(route *unstructured.Unstructured, visit func(PathRef)) {
	visitFilters := func(owner map[string]any, path string) {
		filters, _, _ := borrowedSlice(owner, "filters")
		for _, f := range filters {
			fm, _ := f.(map[string]any)
			ext, _ := fm["extensionRef"].(map[string]any)
			group, _ := ext["group"].(string)
			kind, _ := ext["kind"].(string)
			name, _ := ext["name"].(string)
			if fm["type"] != "ExtensionRef" || group != TraefikGroup || kind != "Middleware" || name == "" {
				continue
			}
			visit(PathRef{Ref: resourceid.Ref{Group: TraefikGroup, Kind: "Middleware", Namespace: route.GetNamespace(), Name: name}, Path: path})
		}
	}
	rules, _, _ := borrowedSlice(route.Object, "spec", "rules")
	for _, rule := range rules {
		r, _ := rule.(map[string]any)
		visitFilters(r, "spec.rules[].filters[].extensionRef")
		backends, _, _ := borrowedSlice(r, "backendRefs")
		for _, b := range backends {
			if bm, ok := b.(map[string]any); ok {
				visitFilters(bm, "spec.rules[].backendRefs[].filters[].extensionRef")
			}
		}
	}
}
