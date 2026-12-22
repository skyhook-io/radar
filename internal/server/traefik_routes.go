package server

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/trace"
	"github.com/skyhook-io/radar/pkg/certs"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/traefik"
)

const traefikCertExpiringWithin = 14 * 24 * time.Hour

type traefikRoutesResponse struct {
	Installed   bool                                `json:"installed"`
	Coverage    map[string]integration.KindCoverage `json:"coverage"`
	Routes      []traefikRouteRow                   `json:"routes"`
	Middlewares []traefikMiddlewareUse              `json:"middlewares"`
	Truncated   bool                                `json:"truncated"`
}

type traefikRouteRef struct {
	Group     string `json:"group"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// traefikRouteRow is one spec.routes[i] of an IngressRoute.
type traefikRouteRow struct {
	Ref         traefikRouteRef `json:"ref"`
	Rule        int             `json:"rule"`
	Match       string          `json:"match"`
	Hosts       []string        `json:"hosts"`
	EntryPoints []string        `json:"entryPoints"`
	// Parents: the IngressRoutes named in spec.parentRefs (Traefik 3.6
	// multi-layer routing); the rule is matched only after theirs, never
	// directly on an entry point.
	Parents     []traefikRouteRef    `json:"parents,omitempty"`
	Priority    *int64               `json:"priority,omitempty"`
	Middlewares []traefikRefFact     `json:"middlewares"`
	Services    []traefikBackendFact `json:"services"`
	TLS         traefikTLSFact       `json:"tls"`
	// GatewayRoutes: Gateway API routes the caller can read that name one
	// of the rule's hosts, exactly or under a wildcard.
	GatewayRoutes []traefikGatewayRouteRef `json:"gatewayRoutes,omitempty"`
	Problems      []string                 `json:"problems"`
	// serviceMiddlewares: Middlewares the rule names on a backend, so the
	// Middleware drawer keeps a rule that uses one only there.
	serviceMiddlewares [][2]string
}

type traefikGatewayRouteRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Hostname is the route's hostname that matched, lowercased.
	Hostname string `json:"hostname"`
}

// traefikRefFact: Exists is nil when Radar can't tell, never false for
// something the caller merely can't read.
type traefikRefFact struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Exists    *bool  `json:"exists"`
	Via       string `json:"via,omitempty"`
	// MissingTarget: the chain member or errors-page Service missing behind
	// a Middleware that exists; the router still fails.
	MissingTarget string `json:"missingTarget,omitempty"`
}

type traefikBackendFact struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Port      string `json:"port,omitempty"`
	Kind      string `json:"kind"`
	Exists    *bool  `json:"exists"`
	// PortMissing: the Service was read and has no such port, so Traefik
	// drops the router.
	PortMissing bool `json:"portMissing,omitempty"`
	ReadyPods   *int `json:"readyPods"`
	TotalPods   *int `json:"totalPods"`
}

// traefikTLSFact: Mode secret|resolver|default|none. Certificate is
// read|denied|loading|notCollected|failed|notFound|notTLS for a secret;
// notLoaded only when no reader was wired. Only read carries
// NotAfter.
type traefikTLSFact struct {
	Mode        string     `json:"mode"`
	Secret      string     `json:"secret,omitempty"`
	Resolver    string     `json:"resolver,omitempty"`
	Certificate string     `json:"certificate,omitempty"`
	NotAfter    *time.Time `json:"notAfter,omitempty"`
}

type traefikMiddlewareUse struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UsedBy    int    `json:"usedBy"`
}

// traefikRoutesInput is everything the builder reads, as functions so the
// handler can bind them to the caller's access and the caches.
type traefikRoutesInput struct {
	// Routes is every IngressRoute the caller can see; usedBy and
	// duplicate_host are computed over all of them.
	Routes []*unstructured.Unstructured
	// Select picks the routes that get full rows; nil selects all.
	Select func(*unstructured.Unstructured) bool
	Refs   func(*unstructured.Unstructured) []k8s.TraefikRuleRefs
	// RefusesCrossNamespace: the Traefik that loads the route refuses
	// references to other namespaces; nil is "can't tell".
	RefusesCrossNamespace func(*unstructured.Unstructured) bool
	CanRead               func(issuesapi.EvidenceRead) bool
	NSVisible             func(ns string) bool
	Service               func(ns, name string) (*corev1.Service, bool)
	Pods                  func(ns string, sel labels.Selector) ([]*corev1.Pod, error)
	Cert                  func(ns, name string) (state string, notAfter *time.Time)
	Now                   time.Time
	// Limit caps the full rows; 0 is no cap.
	Limit int
	// GatewayRoutes: HTTPRoutes and GRPCRoutes the caller can read, for
	// gateway_route_host.
	GatewayRoutes []*unstructured.Unstructured
}

// buildTraefikRoutes composes one row per rule of the selected IngressRoutes
// from the caches, with no per-route API call. Problems: backend_missing,
// backend_port_missing,
// backend_not_ready, middleware_missing, cert_expired, cert_expiring,
// duplicate_host. usedBy counts distinct routes.
func buildTraefikRoutes(in traefikRoutesInput) (rows []traefikRouteRow, uses []traefikMiddlewareUse, truncated bool) {
	routes := append([]*unstructured.Unstructured(nil), in.Routes...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].GetNamespace() != routes[j].GetNamespace() {
			return routes[i].GetNamespace() < routes[j].GetNamespace()
		}
		return routes[i].GetName() < routes[j].GetName()
	})
	refsOf := in.Refs
	if refsOf == nil {
		refsOf = k8s.ParseTraefikRuleRefs
	}
	users := map[[2]string]map[traefikRouteRef]bool{}
	counts := map[[2]string]traefikPodCounts{}
	// all holds a light row for every rule (for duplicate_host); full marks
	// the ones that were enriched.
	var all []traefikRouteRow
	var full []int
	for _, route := range routes {
		ref := traefikRouteRef{Group: resourceid.GroupFromAPIVersion(route.GetAPIVersion()), Namespace: route.GetNamespace(), Name: route.GetName()}
		for _, key := range traefikAppliedMiddlewares(route, in.RefusesCrossNamespace) {
			if users[key] == nil {
				users[key] = map[traefikRouteRef]bool{}
			}
			users[key][ref] = true
		}
		selected := !truncated && (in.Select == nil || in.Select(route))
		var refs []k8s.TraefikRuleRefs
		var tls traefikTLSFact
		if selected {
			refs = refsOf(route)
			tls = traefikTLS(route, in)
		}
		rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "routes")
		entryPoints, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "entryPoints")
		parents := traefikParentRefs(route)
		for i, raw := range rules {
			r, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			match, _ := r["match"].(string)
			row := traefikRouteRow{Ref: ref, Rule: i, Match: match, Hosts: traefik.RuleHosts(match), EntryPoints: entryPoints, Parents: parents}
			if selected && in.Limit > 0 && len(full) >= in.Limit {
				truncated, selected = true, false
			}
			if selected {
				var ruleRefs k8s.TraefikRuleRefs
				if i < len(refs) {
					ruleRefs = refs[i]
				}
				row.Priority = traefikPriority(r["priority"])
				row.TLS = tls
				for _, m := range ruleRefs.ServiceMiddlewares {
					row.serviceMiddlewares = append(row.serviceMiddlewares, [2]string{m.Namespace, m.Name})
				}
				row.Middlewares = []traefikRefFact{}
				row.Services = []traefikBackendFact{}
				for _, v := range ruleRefs.Middlewares {
					fact := traefikRefFact{Namespace: v.Namespace, Name: v.Name, Exists: traefikVerdictExists(v, in)}
					if fact.Exists != nil && (!*fact.Exists || v.Target != "") {
						fact.Via, fact.MissingTarget = v.Via, v.Target
					}
					row.Middlewares = append(row.Middlewares, fact)
				}
				for _, v := range ruleRefs.Services {
					row.Services = append(row.Services, traefikBackend(v, in, counts))
				}
				row.Problems = traefikRowProblems(row, in.Now)
				full = append(full, len(all))
			}
			all = append(all, row)
		}
	}
	markDuplicateHosts(all)
	rows = make([]traefikRouteRow, 0, len(full))
	for _, i := range full {
		rows = append(rows, all[i])
	}
	markGatewayRouteHosts(rows, in.GatewayRoutes)
	for key, refs := range users {
		uses = append(uses, traefikMiddlewareUse{Namespace: key[0], Name: key[1], UsedBy: len(refs)})
	}
	sort.Slice(uses, func(i, j int) bool {
		if uses[i].Namespace != uses[j].Namespace {
			return uses[i].Namespace < uses[j].Namespace
		}
		return uses[i].Name < uses[j].Name
	})
	return rows, uses, truncated
}

// traefikAppliedMiddlewares is each namespace/name Middleware the route's
// rules name, leaving out provider-qualified names and the cross-namespace
// references its Traefik refuses (it drops those rules).
func traefikAppliedMiddlewares(route *unstructured.Unstructured, refuses func(*unstructured.Unstructured) bool) [][2]string {
	var out [][2]string
	refused := refuses != nil && refuses(route)
	for _, rule := range k8s.ParseTraefikRuleRefs(route) {
		for _, m := range append(rule.Middlewares, rule.ServiceMiddlewares...) {
			if m.Name == "" || strings.Contains(m.Name, "@") || (refused && m.Namespace != route.GetNamespace()) {
				continue
			}
			out = append(out, [2]string{m.Namespace, m.Name})
		}
	}
	return out
}

func traefikParentRefs(route *unstructured.Unstructured) []traefikRouteRef {
	refs, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
	var out []traefikRouteRef
	for _, raw := range refs {
		m, _ := raw.(map[string]any)
		name, _ := m["name"].(string)
		if name == "" {
			continue
		}
		ns, _ := m["namespace"].(string)
		if ns == "" {
			ns = route.GetNamespace()
		}
		out = append(out, traefikRouteRef{Group: resourceid.GroupFromAPIVersion(route.GetAPIVersion()), Namespace: ns, Name: name})
	}
	return out
}

func traefikPriority(v any) *int64 {
	if p, ok := v.(int64); ok {
		return &p
	}
	return nil
}

// traefikVerdictExists keeps the detector's answer only when the caller may
// see every read behind it and the target's namespace.
func traefikVerdictExists(v k8s.TraefikRefVerdict, in traefikRoutesInput) *bool {
	if v.Missing == nil || (in.NSVisible != nil && !in.NSVisible(v.Namespace)) {
		return nil
	}
	for _, read := range v.Reads {
		if in.CanRead != nil && !in.CanRead(read) {
			return nil
		}
	}
	exists := !*v.Missing
	return &exists
}

// traefikReadsAllowed: the caller may make every read behind a fact.
func traefikReadsAllowed(reads []issuesapi.EvidenceRead, in traefikRoutesInput) bool {
	for _, read := range reads {
		if in.CanRead != nil && !in.CanRead(read) {
			return false
		}
	}
	return true
}

// traefikGatedRefusal: the refusal is read from Traefik's pods, so a caller
// who can't read them isn't told and the route counts as when Radar can't
// tell.
func traefikGatedRefusal(refusal func(*unstructured.Unstructured) (bool, []issuesapi.EvidenceRead), canRead func(issuesapi.EvidenceRead) bool) func(*unstructured.Unstructured) bool {
	return func(u *unstructured.Unstructured) bool {
		refuses, reads := refusal(u)
		return refuses && traefikReadsAllowed(reads, traefikRoutesInput{CanRead: canRead})
	}
}

type traefikPodCounts struct{ ready, total *int }

// traefikBackend checks the port of a Service Traefik routes to where the
// caller may list Services, and counts ready pods once per Service per
// request where they may also list Pods.
func traefikBackend(v k8s.TraefikRefVerdict, in traefikRoutesInput, counts map[[2]string]traefikPodCounts) traefikBackendFact {
	fact := traefikBackendFact{Namespace: v.Namespace, Name: v.Name, Port: v.Port, Kind: v.Kind, Exists: traefikVerdictExists(v, in)}
	ns := v.Namespace
	if v.Kind != "Service" || (v.Refused && traefikReadsAllowed(v.Reads, in)) || in.Service == nil ||
		(in.NSVisible != nil && !in.NSVisible(ns)) ||
		(in.CanRead != nil && !in.CanRead(issuesapi.EvidenceRead{Resource: "services", Namespace: ns, Verb: "list"})) {
		return fact
	}
	if s, ok := in.Service(ns, v.Name); ok && v.Port != "" {
		fact.PortMissing = !traefikServiceHasPort(s, v.Port, v.PortName)
	}
	if in.Pods == nil || (in.CanRead != nil && !in.CanRead(issuesapi.EvidenceRead{Resource: "pods", Namespace: ns, Verb: "list"})) {
		return fact
	}
	key := [2]string{ns, v.Name}
	c, seen := counts[key]
	if !seen {
		if s, ok := in.Service(ns, v.Name); ok && len(s.Spec.Selector) > 0 && s.Spec.Type != corev1.ServiceTypeExternalName {
			if pods, err := in.Pods(ns, labels.SelectorFromSet(s.Spec.Selector)); err == nil {
				ready, total := trace.EndpointPodCounts(s, pods)
				c = traefikPodCounts{&ready, &total}
			}
		}
		counts[key] = c
	}
	fact.ReadyPods, fact.TotalPods = c.ready, c.total
	return fact
}

func traefikTLS(route *unstructured.Unstructured, in traefikRoutesInput) traefikTLSFact {
	tls, found, _ := unstructured.NestedMap(route.Object, "spec", "tls")
	if !found || tls == nil {
		return traefikTLSFact{Mode: "none"}
	}
	if secret, _ := tls["secretName"].(string); secret != "" {
		fact := traefikTLSFact{Mode: "secret", Secret: secret, Certificate: "notLoaded"}
		if in.Cert != nil {
			state, notAfter := in.Cert(route.GetNamespace(), secret)
			fact.Certificate = state
			if state == "read" {
				fact.NotAfter = notAfter
			}
		}
		return fact
	}
	if resolver, _ := tls["certResolver"].(string); resolver != "" {
		return traefikTLSFact{Mode: "resolver", Resolver: resolver}
	}
	return traefikTLSFact{Mode: "default"}
}

// traefikServiceHasPort mirrors Traefik's getServicePort (v2 and v3): a number
// matches spec.ports[].port, a name spec.ports[].name; an ExternalName
// Service accepts any number.
func traefikServiceHasPort(s *corev1.Service, port string, byName bool) bool {
	for _, p := range s.Spec.Ports {
		if (byName && p.Name == port) || (!byName && strconv.Itoa(int(p.Port)) == port) {
			return true
		}
	}
	return !byName && s.Spec.Type == corev1.ServiceTypeExternalName
}

func traefikRowProblems(row traefikRouteRow, now time.Time) []string {
	problems := []string{}
	add := func(code string, cond bool) {
		if cond {
			problems = append(problems, code)
		}
	}
	missingBackend, portMissing, notReady, missingMw := false, false, false, false
	for _, s := range row.Services {
		missingBackend = missingBackend || (s.Exists != nil && !*s.Exists)
		portMissing = portMissing || s.PortMissing
		notReady = notReady || (s.TotalPods != nil && s.ReadyPods != nil && *s.ReadyPods == 0)
	}
	for _, m := range row.Middlewares {
		missingMw = missingMw || (m.Exists != nil && !*m.Exists) || m.MissingTarget != ""
	}
	add("backend_missing", missingBackend)
	add("backend_port_missing", portMissing)
	add("backend_not_ready", notReady)
	add("middleware_missing", missingMw)
	if row.TLS.Certificate == "read" && row.TLS.NotAfter != nil {
		add("cert_expired", row.TLS.NotAfter.Before(now))
		add("cert_expiring", !row.TLS.NotAfter.Before(now) && row.TLS.NotAfter.Sub(now) <= traefikCertExpiringWithin)
	}
	return problems
}

// markDuplicateHosts flags rows of different IngressRoutes whose normalized
// match is equal and whose entry points overlap (none listed means Traefik's
// default, which overlaps everything). It's a hint: "matched by more than
// one route". A child route is matched only after its parent's rule, so it
// isn't compared.
func markDuplicateHosts(rows []traefikRouteRow) {
	// Per normalized match, which routes listed each entry point (and which
	// listed none), keeping only whether more than one route did: enough to
	// tell whether a route other than this one overlaps it.
	type owners struct {
		first traefikRouteRef
		many  bool
	}
	add := func(m map[string]*owners, key string, ref traefikRouteRef) {
		if o := m[key]; o == nil {
			m[key] = &owners{first: ref}
		} else if o.first != ref {
			o.many = true
		}
	}
	other := func(o *owners, ref traefikRouteRef) bool { return o != nil && (o.many || o.first != ref) }
	const anyEntryPoint = "\x00any"
	const noEntryPoints = "\x00none"
	groups := map[string]map[string]*owners{}
	for _, r := range rows {
		if len(r.Hosts) == 0 || len(r.Parents) > 0 {
			continue
		}
		key := traefik.NormalizeMatch(r.Match)
		g := groups[key]
		if g == nil {
			g = map[string]*owners{}
			groups[key] = g
		}
		add(g, anyEntryPoint, r.Ref)
		if len(r.EntryPoints) == 0 {
			add(g, noEntryPoints, r.Ref)
		}
		for _, ep := range r.EntryPoints {
			add(g, strings.ToLower(ep), r.Ref)
		}
	}
	for i := range rows {
		r := &rows[i]
		if len(r.Hosts) == 0 || len(r.Parents) > 0 {
			continue
		}
		g := groups[traefik.NormalizeMatch(r.Match)]
		dup := other(g[noEntryPoints], r.Ref) || (len(r.EntryPoints) == 0 && other(g[anyEntryPoint], r.Ref))
		for _, ep := range r.EntryPoints {
			dup = dup || other(g[strings.ToLower(ep)], r.Ref)
		}
		if dup && !slices.Contains(r.Problems, "duplicate_host") {
			r.Problems = append(r.Problems, "duplicate_host")
		}
	}
}

// markGatewayRouteHosts lists, per rule, the Gateway API routes that name one
// of its Host() values: the same name, or a wildcard hostname covering it.
// It's a migration hint, not a conflict verdict: whether both reach the same
// Traefik entry point depends on the Gateway listener and the static
// configuration, which Radar doesn't join here. HostRegexp values, rules with
// a negation and routes without hostnames (they take the listener's) aren't
// compared.
func markGatewayRouteHosts(rows []traefikRouteRow, routes []*unstructured.Unstructured) {
	if len(routes) == 0 {
		return
	}
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(a, b *unstructured.Unstructured) int {
		return cmp.Or(cmp.Compare(a.GetKind(), b.GetKind()), cmp.Compare(a.GetNamespace(), b.GetNamespace()), cmp.Compare(a.GetName(), b.GetName()))
	})
	// Indexed by the name a hostname matches exactly, and by the suffix a
	// "*." hostname covers, so each host costs a lookup per label.
	exact := map[string][]int{}
	wild := map[string][]int{}
	for i, route := range routes {
		names, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
		for _, name := range names {
			name = strings.ToLower(strings.TrimSuffix(name, "."))
			if suffix, ok := strings.CutPrefix(name, "*."); ok {
				wild[suffix] = append(wild[suffix], i)
			} else {
				exact[name] = append(exact[name], i)
			}
		}
	}
	for i := range rows {
		r := &rows[i]
		matched := map[int]string{}
		for _, h := range traefik.RuleExactHosts(r.Match) {
			h = strings.TrimSuffix(h, ".")
			for _, j := range exact[h] {
				matched[j] = cmp.Or(matched[j], h)
			}
			for rest := h; ; {
				dot := strings.IndexByte(rest, '.')
				if dot < 0 {
					break
				}
				rest = rest[dot+1:]
				for _, j := range wild[rest] {
					matched[j] = cmp.Or(matched[j], "*."+rest)
				}
			}
		}
		if len(matched) == 0 {
			continue
		}
		// Route indices follow the sorted order, so sorting them keeps it.
		for _, j := range slices.Sorted(maps.Keys(matched)) {
			route := routes[j]
			r.GatewayRoutes = append(r.GatewayRoutes, traefikGatewayRouteRef{Kind: route.GetKind(), Namespace: route.GetNamespace(), Name: route.GetName(), Hostname: matched[j]})
		}
		if !slices.Contains(r.Problems, "gateway_route_host") {
			r.Problems = append(r.Problems, "gateway_route_host")
		}
	}
}

var (
	traefikRouteGroups       = []string{"traefik.io", "traefik.containo.us"}
	traefikIngressRouteKind  = integration.WorkspaceKind{Key: "ingressroutes", Group: "traefik.io", Kind: "IngressRoute", Resource: "ingressroutes"}
	traefikMiddlewareKind    = integration.WorkspaceKind{Key: "middlewares", Group: "traefik.io", Kind: "Middleware", Resource: "middlewares"}
	traefikGatewayRouteKinds = []integration.WorkspaceKind{
		{Key: "httproutes", Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Resource: "httproutes"},
		{Key: "grpcroutes", Group: "gateway.networking.k8s.io", Kind: "GRPCRoute", Resource: "grpcroutes"},
	}
)

// traefikRouteRowLimit caps the list; traefikMiddlewareRouteLimit caps the
// distinct routes a Middleware's "used by" returns.
var (
	traefikRouteRowLimit        = 5000
	traefikMiddlewareRouteLimit = 200
)

// handleTraefikRoutes serves one row per IngressRoute rule (match, hosts,
// entry points, middlewares, backends with ready pods, TLS and problems),
// composed from the caches in one request, as the caller sees it:
//   - IngressRoutes and Middlewares through readWorkspaceKind, so a row exists
//     only where the caller can list IngressRoutes, with per-kind coverage;
//   - whether a Service or Middleware exists comes from the live
//     missing-reference detector, kept only where the caller may see every
//     read behind it, by kind and namespace (traefikReadGate), and the target's namespace, else
//     null ("can't tell"), never "missing";
//   - a certificate's expiry only where the caller may list Secrets in the
//     route's namespace; only notAfter leaves the server, never Secret data.
//
// ?namespace=&name=[&group=] returns one IngressRoute's rows (?namespace
// names the route; only ?namespaces narrows the read), with usedBy for its
// middlewares counted over every route the caller can see; ?middleware=ns/name
// the rows that use a Middleware (at most 200 routes, without pod counts or
// certificates, which its drawer doesn't show). Only the routes a mode
// returns get full rows; the plain list stops at traefikRouteRowLimit rows.
// On a shared listener without auth it reads as Radar's identity; a
// cross-site request is refused by requireSameOrigin.
func (s *Server) handleTraefikRoutes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	routeNs, routeName, routeGroup, middleware := q.Get("namespace"), q.Get("name"), q.Get("group"), q.Get("middleware")
	if middleware != "" && (routeNs != "" || routeName != "") {
		s.writeError(w, http.StatusBadRequest, "namespace/name and middleware can't be combined")
		return
	}
	if (routeNs == "") != (routeName == "") {
		s.writeError(w, http.StatusBadRequest, "namespace and name go together")
		return
	}
	mwNs, mwName, _ := strings.Cut(middleware, "/")
	if middleware != "" && (mwNs == "" || mwName == "") {
		s.writeError(w, http.StatusBadRequest, "middleware must be namespace/name")
		return
	}
	if !s.requireConnected(w) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	resp := traefikRoutesResponse{Coverage: map[string]integration.KindCoverage{}, Routes: []traefikRouteRow{}, Middlewares: []traefikMiddlewareUse{}}
	discovery := conn.Discovery()
	var groups []string
	if discovery != nil {
		for _, g := range traefikRouteGroups {
			if _, ok := discovery.GetGVRWithGroup("IngressRoute", g); ok {
				groups = append(groups, g)
			}
		}
	}
	resp.Installed = len(groups) > 0
	if !resp.Installed {
		s.writeJSON(w, resp)
		return
	}

	// ?namespace= names the drawer's route; only ?namespaces narrows the
	// read, so usedBy and duplicate_host see every namespace.
	scoped := r.Clone(r.Context())
	sq := scoped.URL.Query()
	sq.Del("namespace")
	scoped.URL.RawQuery = sq.Encode()
	namespaces := s.parseNamespacesForUser(scoped)
	budget := newSyncBudget(r.Context())
	budget.readOnly = true
	routeAccess, routes := s.readTraefikKind(scoped, cache, traefikIngressRouteKind, groups, namespaces, budget)
	mwAccess, _ := s.readTraefikKind(scoped, cache, traefikMiddlewareKind, groups, namespaces, budget)
	svcAccess, _ := s.typedKindScope(scoped, cache, namespaces, "", "services")
	resp.Coverage["ingressroutes"] = routeAccess.Coverage()
	resp.Coverage["middlewares"] = mwAccess.Coverage()
	resp.Coverage["services"] = svcAccess.Coverage()
	resp.Coverage["secrets"] = traefikSecretsCoverage(s.secretReadableNamespaces(r, namespaces), namespaces)
	// The Middleware drawer lists users only; it never shows gateway_route_host.
	var gatewayRoutes []*unstructured.Unstructured
	if middleware == "" {
		for _, k := range traefikGatewayRouteKinds {
			acc, list := s.readWorkspaceKind(scoped, cache, k, namespaces, []string{k.Group}, budget)
			resp.Coverage[k.Key] = acc.Coverage()
			gatewayRoutes = append(gatewayRoutes, list...)
		}
	}

	assessor := k8s.NewTraefikRouteAssessor(cache, conn.DynamicResourceCache(), discovery)
	certMemo := map[[2]string]traefikCertAnswer{}
	canRead := traefikReadGate(s.issueEvidenceAccess(r), func(group, resource, ns, verb string) bool {
		return s.canRead(r, group, resource, ns, verb)
	})
	in := traefikRoutesInput{
		Routes:                routes,
		Refs:                  assessor.RuleRefs,
		RefusesCrossNamespace: traefikGatedRefusal(assessor.CrossNamespaceRefusal, canRead),
		CanRead:               canRead,
		NSVisible:             s.callerNamespaces(r),
		Service: func(ns, name string) (*corev1.Service, bool) {
			lister := cache.Services()
			if lister == nil {
				return nil, false
			}
			svc, err := lister.Services(ns).Get(name)
			return svc, err == nil
		},
		Pods: func(ns string, sel labels.Selector) ([]*corev1.Pod, error) {
			lister := cache.Pods()
			if lister == nil {
				return nil, fmt.Errorf("pods not cached")
			}
			// As the trace: a pod store that doesn't hold this namespace, or
			// hasn't synced, lists nothing without an error.
			if !cache.AssessKindRead("pods", []string{ns}).Complete {
				return nil, fmt.Errorf("pods in %s not fully cached", ns)
			}
			return lister.Pods(ns).List(sel)
		},
		Cert: func(ns, name string) (string, *time.Time) {
			key := [2]string{ns, name}
			a, ok := certMemo[key]
			if !ok {
				a = readTraefikCert(s, r, cache, ns, name)
				certMemo[key] = a
			}
			return a.state, a.notAfter
		},
		Now:           time.Now(),
		GatewayRoutes: gatewayRoutes,
	}
	mwTruncated := false
	switch {
	case routeName != "":
		in.Select = func(u *unstructured.Unstructured) bool {
			return u.GetNamespace() == routeNs && u.GetName() == routeName &&
				(routeGroup == "" || resourceid.GroupFromAPIVersion(u.GetAPIVersion()) == routeGroup)
		}
	case middleware != "":
		// The Middleware drawer lists only who uses it: no pod scans or
		// certificate reads for its rows.
		in.Pods, in.Cert = nil, nil
		// Selection stops at the cap so routes past it aren't enriched.
		selected := 0
		in.Select = func(u *unstructured.Unstructured) bool {
			if !slices.Contains(traefikAppliedMiddlewares(u, in.RefusesCrossNamespace), [2]string{mwNs, mwName}) {
				return false
			}
			if selected >= traefikMiddlewareRouteLimit {
				mwTruncated = true
				return false
			}
			selected++
			return true
		}
	default:
		in.Limit = traefikRouteRowLimit
	}
	rows, uses, truncated := buildTraefikRoutes(in)
	switch {
	case routeName != "":
		used := map[[2]string]bool{}
		for _, row := range rows {
			for _, m := range row.Middlewares {
				used[[2]string{m.Namespace, m.Name}] = true
			}
		}
		resp.Routes = rows
		for _, u := range uses {
			if used[[2]string{u.Namespace, u.Name}] {
				resp.Middlewares = append(resp.Middlewares, u)
			}
		}
	case middleware != "":
		truncated = truncated || mwTruncated
		for _, row := range rows {
			if rowUsesMiddleware(row, mwNs, mwName) {
				resp.Routes = append(resp.Routes, row)
			}
		}
		for _, u := range uses {
			if u.Namespace == mwNs && u.Name == mwName {
				resp.Middlewares = append(resp.Middlewares, u)
			}
		}
	default:
		resp.Routes, resp.Middlewares = rows, uses
	}
	// Both drawers count middleware use across the whole cluster: a read
	// narrowed to some namespaces (the caller's access, --namespace-scope or
	// ?namespaces) gets a lower bound, not the count.
	if routeName != "" || middleware != "" {
		if cov := resp.Coverage["ingressroutes"]; cov.State == integration.KindCoverageFull {
			if namespaces != nil {
				resp.Coverage["ingressroutes"] = integration.KindCoverage{State: integration.KindCoveragePartial, AllowedNamespaces: namespaces}
			} else if visible := s.getUserNamespaces(r, nil); visible != nil {
				resp.Coverage["ingressroutes"] = integration.KindCoverage{State: integration.KindCoveragePartial, AllowedNamespaces: visible}
			}
		}
	}
	if resp.Routes == nil {
		resp.Routes = []traefikRouteRow{}
	}
	if resp.Middlewares == nil {
		resp.Middlewares = []traefikMiddlewareUse{}
	}
	resp.Truncated = truncated
	s.writeJSON(w, resp)
}

func rowUsesMiddleware(row traefikRouteRow, ns, name string) bool {
	for _, m := range row.Middlewares {
		if m.Namespace == ns && m.Name == name {
			return true
		}
	}
	return slices.Contains(row.serviceMiddlewares, [2]string{ns, name})
}

type traefikCertAnswer struct {
	state    string
	notAfter *time.Time
}

// readTraefikCert reads only a TLS Secret's expiry, where the caller may
// list Secrets in its namespace.
func readTraefikCert(s *Server, r *http.Request, cache *k8s.ResourceCache, ns, name string) traefikCertAnswer {
	if allowed := s.secretReadableNamespaces(r, []string{ns}); len(allowed) == 0 {
		return traefikCertAnswer{state: "denied"}
	}
	obj, found, ok := cache.ReadableObject("secrets", ns, name)
	switch {
	case !ok:
		return traefikCertAnswer{state: traefikUnreadSecretState(cache.AssessKindRead("secrets", []string{ns}))}
	case !found:
		return traefikCertAnswer{state: "notFound"}
	}
	sec, isSecret := obj.(*corev1.Secret)
	if !isSecret {
		return traefikCertAnswer{state: "notTLS"}
	}
	cert, isTLS := certs.FromSecretTLSCrt(sec)
	if !isTLS || cert.NotAfter == nil {
		return traefikCertAnswer{state: "notTLS"}
	}
	return traefikCertAnswer{state: "read", notAfter: cert.NotAfter}
}

// traefikUnreadSecretState says why a namespace's Secrets can't be read from
// the cache: still syncing, failed to load, or not collected by Radar there.
func traefikUnreadSecretState(a k8score.KindReadAssessment) string {
	switch {
	case len(a.Loading) > 0:
		return "loading"
	case len(a.Failed) > 0:
		return "failed"
	}
	return "notCollected"
}

// readTraefikKind reads one Traefik kind in each installed API group as the
// caller, with the groups' coverage merged.
func (s *Server) readTraefikKind(r *http.Request, cache *k8s.ResourceCache, k integration.WorkspaceKind, groups, namespaces []string, budget *syncBudget) (integration.KindAccess, []*unstructured.Unstructured) {
	var accesses []integration.KindAccess
	var out []*unstructured.Unstructured
	for _, g := range groups {
		kg := k
		kg.Group = g
		acc, list := s.readWorkspaceKind(r, cache, kg, namespaces, []string{g}, budget)
		accesses = append(accesses, acc)
		out = append(out, list...)
	}
	return mergeTraefikGroupAccess(accesses), out
}

// mergeTraefikGroupAccess: when one API group was read and another wasn't
// (denied, syncing, uncached, failed), the routes read are still an answer,
// so the merge is partial; a namespace counts as read only when every
// installed group was read there. With nothing read, a syncing group says
// to wait, otherwise the first group's failure stands.
func mergeTraefikGroupAccess(accesses []integration.KindAccess) integration.KindAccess {
	var installed []integration.KindAccess
	read, allFull := false, true
	for _, a := range accesses {
		if a.State == integration.KindCoverageNotInstalled {
			continue
		}
		installed = append(installed, a)
		read = read || a.State == integration.KindCoverageFull || a.State == integration.KindCoveragePartial
		allFull = allFull && a.State == integration.KindCoverageFull
	}
	if len(installed) == 0 {
		return integration.KindAccess{State: integration.KindCoverageNotInstalled}
	}
	if !read {
		for _, a := range installed {
			if a.State == integration.KindCoverageSyncing {
				return a
			}
		}
		return installed[0]
	}
	out := integration.KindAccess{State: integration.KindCoveragePartial, All: true}
	if allFull {
		out.State = integration.KindCoverageFull
	}
	for _, a := range installed {
		out.Denied = append(out.Denied, a.Denied...)
		out.Uncached = append(out.Uncached, a.Uncached...)
		switch {
		case a.State != integration.KindCoverageFull && a.State != integration.KindCoveragePartial:
			out.All, out.Namespaces = false, map[string]bool{}
		case a.All:
		case out.All:
			out.All, out.Namespaces = false, map[string]bool{}
			for ns := range a.Namespaces {
				out.Namespaces[ns] = true
			}
		default:
			for ns := range out.Namespaces {
				if !a.Namespaces[ns] {
					delete(out.Namespaces, ns)
				}
			}
		}
	}
	slices.Sort(out.Denied)
	out.Denied = slices.Compact(out.Denied)
	slices.Sort(out.Uncached)
	out.Uncached = slices.Compact(out.Uncached)
	return out
}

// traefikSecretsCoverage reads secretReadableNamespaces' answer: nil is every
// namespace, empty none.
func traefikSecretsCoverage(readable, requested []string) integration.KindCoverage {
	switch {
	case readable == nil:
		return integration.KindCoverage{State: integration.KindCoverageFull}
	case len(readable) == 0:
		return integration.KindCoverage{State: integration.KindCoverageDenied}
	case requested != nil && len(readable) == len(requested):
		return integration.KindCoverage{State: integration.KindCoverageFull}
	}
	return integration.KindCoverage{State: integration.KindCoveragePartial, AllowedNamespaces: readable}
}

// traefikReadGate requires, beyond the issue evidence gate (which takes a
// visible namespace as access to its ordinary kinds), the caller's own
// permission for the exact kind in each namespace, since a verdict or a
// count here answers about one named object.
func traefikReadGate(evidence func(issuesapi.EvidenceRead) bool, canRead func(group, resource, ns, verb string) bool) func(issuesapi.EvidenceRead) bool {
	return func(read issuesapi.EvidenceRead) bool {
		if !evidence(read) {
			return false
		}
		return read.Namespace == "" || canRead(read.Group, read.Resource, read.Namespace, read.Verb)
	}
}
