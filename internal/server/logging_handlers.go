package server

import (
	"cmp"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/logging"
)

// The log shipping wire is provider-neutral: a provider's own words (Flow,
// ClusterOutput, …) appear only as a row's kind, so another shipper adds rows,
// not fields.
const providerLoggingOperator = "logging-operator"

type logDestination struct {
	Kind      string `json:"kind"` // Output | ClusterOutput
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Type      string `json:"type,omitempty"`
	Found     bool   `json:"found"`
	Active    *bool  `json:"active,omitempty"` // nil: not found, or no state reported
	// Unresolved: several shipper instances may process the route and resolve
	// this name differently, so which destination it is isn't known.
	Unresolved bool `json:"unresolved,omitempty"`
	protected  bool
}

type logRoute struct {
	Provider  string `json:"provider"`
	Kind      string `json:"kind"`
	Group     string `json:"group"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Selected  bool   `json:"selected"`
	Uncertain bool   `json:"uncertain"`
	Ignored   bool   `json:"ignored"`
	// Invalid: why the operator can't render the route; empty when valid.
	Invalid string `json:"invalid,omitempty"`
	// RenderBlocked: the route's shipper has an invalid route (or default flow)
	// and doesn't skip invalid ones, so it renders none of its configuration
	// and Radar can't tell what the configuration still running ships.
	RenderBlocked bool `json:"renderBlocked,omitempty"`
	// RenderUnverified: an invalid route would block this one the same way, and
	// Radar couldn't check every route its shipper may take.
	RenderUnverified bool `json:"renderUnverified,omitempty"`
	// Fallback: the route receives the containers no other route of its shipper
	// selects (the Logging's defaultFlow).
	Fallback bool `json:"fallback,omitempty"`
	// Excluded: an exclude rule decided the pod; such a route is not a near miss.
	Excluded bool `json:"excluded"`
	// Delivers says whether a selecting route gets logs anywhere: it isn't
	// reported inactive and a destination it names exists and is active. nil: a
	// destination's state is unknown or its kind couldn't be read.
	Delivers     *bool            `json:"delivers,omitempty"`
	Unmet        []string         `json:"unmet"`
	HasFilters   bool             `json:"hasFilters"`
	Active       *bool            `json:"active,omitempty"`
	Destinations []logDestination `json:"destinations"`
}

type logReadError struct {
	Group    string `json:"group"`
	Resource string `json:"resource"`
}

type logShippingResponse struct {
	// Providers lists the installed shippers Radar understands; empty hides the section.
	Providers []string   `json:"providers"`
	Routes    []logRoute `json:"routes"`
	// Shipped: a counted route selects the pod for certain and delivers, and
	// nothing Radar couldn't read may stop it.
	Shipped bool `json:"shipped"`
	// Uncertain: nothing selects it for certain, but a route may.
	Uncertain bool `json:"uncertain"`
	// ReadErrors names the kinds Radar could not read; the UI never says
	// "not shipped" while it is non-empty.
	ReadErrors []logReadError `json:"readErrors"`
	// ExcludeAnnotation names the pod's annotation asking the collector to
	// drop its logs; while set, Radar never says the pod is shipped.
	ExcludeAnnotation string `json:"excludeAnnotation,omitempty"`
}

// fluent-bit drops the logs of a pod with this annotation set to true while
// its K8S-Logging.Exclude is on, the Logging operator's default.
const fluentbitExcludeAnnotation = "fluentbit.io/exclude"

// handleLoggingPod answers which Logging operator Flows forward one pod's
// logs, and where to. Gate: the caller must be able to get the pod (namespace
// access plus get pods). The Flows, Loggings and outputs are read with Radar's
// identity and projected to names, the selection decision and each output's
// kind/name/type/active state. Only the routes that decide the caller's pod
// leave the server (those that select, may select or exclude it, invalid ones
// that would select it, and the closest miss), so a caller who can't list
// Flows learns their names but not the rest of the cluster's routing; the
// closest miss's namespace and node conditions, its own namespace and its
// destinations' namespaces are withheld unless the caller may list its kind. No output configuration ever leaves the server. On a
// shared listener without auth it reads as Radar's identity; a cross-site
// request is refused by requireSameOrigin.
func (s *Server) handleLoggingPod(w http.ResponseWriter, r *http.Request) {
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !s.requireConnected(w) {
		return
	}
	if readscope.NoNamespaceAccess(s.getUserNamespaces(r, []string{ns})) || !s.canRead(r, "", "pods", ns, "get") {
		s.writeError(w, http.StatusForbidden, "no access to pod "+ns+"/"+name)
		return
	}
	resp := logShippingResponse{Providers: []string{}, Routes: []logRoute{}, ReadErrors: []logReadError{}}
	conn := k8s.BoundOrCurrent(r.Context())
	discovery := conn.Discovery()
	if discovery == nil {
		s.writeError(w, http.StatusServiceUnavailable, "API discovery not ready")
		return
	}
	if _, ok := discovery.GetGVRWithGroup("loggings", logging.Group); !ok {
		s.writeJSON(w, resp)
		return
	}
	resp.Providers = append(resp.Providers, providerLoggingOperator)
	cache := conn.ResourceCache()
	if cache == nil || cache.Pods() == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	pod, err := cache.Pods().Pods(ns).Get(name)
	if apierrors.IsNotFound(err) {
		s.writeError(w, http.StatusNotFound, "pod "+ns+"/"+name+" not found")
		return
	}
	if err != nil {
		log.Printf("[logging] Failed to get pod %s/%s: %v", ns, name, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	facts := loggingPodFacts(pod)
	// The values fluent-bit reads as true, in any case.
	if slices.Contains([]string{"true", "on", "yes"}, strings.ToLower(pod.Annotations[fluentbitExcludeAnnotation])) {
		resp.ExcludeAnnotation = fluentbitExcludeAnnotation
	}

	budget := newSyncBudget(r.Context())
	budget.readOnly = true
	// listDynamicSyncedWithin turns an informer that hasn't synced (a slow
	// apiserver, or a kind Radar may not list) into an error rather than an
	// empty list, which would read as "not shipped".
	read := func(plural, namespace string) []*unstructured.Unstructured {
		items, err := listDynamicSyncedWithin(r.Context(), cache, plural, logging.Group, namespace, budget)
		if err != nil {
			resp.ReadErrors = append(resp.ReadErrors, logReadError{logging.Group, plural})
			return nil
		}
		return items
	}
	// An invalid Flow in any watched namespace stops its Logging rendering, so
	// Flows and Outputs are read everywhere when Radar can; otherwise only in the
	// pod's namespace, which leaves the routes of such a Logging unverified.
	readWide := func(plural string) ([]*unstructured.Unstructured, bool) {
		if items, err := listDynamicSyncedWithin(r.Context(), cache, plural, logging.Group, "", budget); err == nil {
			return items, true
		}
		return read(plural, ns), false
	}
	var loggings []logging.Logging
	for _, u := range read("loggings", "") {
		loggings = append(loggings, logging.LoggingFrom(u))
	}
	namespacedFlows, flowsEverywhere := readWide("flows")
	flows := append(read("clusterflows", ""), namespacedFlows...)
	namespacedOutputs, outputsEverywhere := readWide("outputs")
	outputs := logOutputs{}
	for _, u := range append(read("clusteroutputs", ""), namespacedOutputs...) {
		outputs.add(logging.OutputFrom(u))
	}
	unread := func(plural string) bool {
		return slices.Contains(resp.ReadErrors, logReadError{logging.Group, plural})
	}
	outputsUnread := map[string]bool{"ClusterOutput": unread("clusteroutputs"), "Output": unread("outputs")}
	// Unread Loggings: whether the operator counts or watches a Flow is unknown.
	loggingsUnread := unread("loggings")
	// By Logging name, as several Loggings may share a loggingRef: whether an
	// invalid route stops it rendering, and whether an unread one may.
	blocked, unverified := defaultFlowsBlocking(loggings, outputs, outputsUnread["ClusterOutput"]), map[string]bool{}
	for _, l := range loggings {
		unverified[l.Name] = !l.SkipInvalidResources && (unread("flows") || unread("clusterflows") || !flowsEverywhere && !l.WatchesOnly(ns))
	}

	type candidate struct {
		row      logRoute
		flow     logging.Flow
		owners   []string // the Loggings that may process the Flow
		maybe    bool     // whether one does isn't certain, or which
		relevant bool     // selects, may select or excludes the pod, or would if valid
	}
	var candidates []candidate
	for _, u := range flows {
		f := logging.FlowFrom(u)
		d := logging.Selects(f, facts)
		outputUnread := outputsUnread["Output"] || !outputsEverywhere && f.Namespace != ns
		res := resolveFlow(f, loggings, outputs, map[string]bool{"ClusterOutput": outputsUnread["ClusterOutput"], "Output": outputUnread})
		for _, l := range loggings {
			if slices.Contains(res.blocks, l.Name) {
				blocked[l.Name] = true
			} else if slices.Contains(res.mayBlock, l.Name) ||
				(outputUnread && len(f.LocalOutputs) > 0 || outputsUnread["ClusterOutput"] && len(f.GlobalOutputs) > 0) && !l.SkipInvalidResources && slices.Contains(res.owners, l.Name) {
				unverified[l.Name] = true
			}
		}
		if !logging.InScope(f, ns) {
			continue
		}
		row := logRoute{
			Provider: providerLoggingOperator, Kind: u.GetKind(), Group: logging.Group, Namespace: f.Namespace, Name: f.Name,
			Ignored: res.invalid != "" || len(res.owners) == 0 && !loggingsUnread, Invalid: res.invalid,
			Unmet: []string{}, HasFilters: f.HasFilters, Active: flowActive(u), Destinations: res.destinations,
		}
		// An invalid Flow isn't explained by what it lacks, and its conditions may
		// name other nodes.
		if d.Unmet != nil && row.Invalid == "" {
			row.Unmet = d.Unmet
		}
		// An ignored Flow forwards nothing, whatever its rules say. A Flow only a
		// namespace selector (not evaluated) could admit may at most be selecting.
		maybe := loggingsUnread || !res.certain
		row.Selected, row.Uncertain = d.Selected && !row.Ignored, d.Uncertain && !row.Ignored
		if maybe && row.Selected {
			row.Selected, row.Uncertain = false, true
		}
		row.Excluded = !row.Ignored && d.Rule >= 0 && !d.Selected && !d.Uncertain
		candidates = append(candidates, candidate{row, f, res.owners, maybe, d.Selected || d.Uncertain || row.Excluded})
	}
	for i := range candidates {
		row, owners := &candidates[i].row, candidates[i].owners
		if !row.Ignored || row.Invalid != "" {
			row.RenderBlocked = len(owners) > 0 && !slices.ContainsFunc(owners, func(name string) bool { return !blocked[name] })
		}
		if row.RenderBlocked && row.Selected {
			row.Selected, row.Uncertain = false, true
		}
		if row.Selected {
			row.Delivers = loggingDelivers(*row, outputsUnread)
			row.RenderUnverified = unverified[owners[0]]
		}
	}
	// Unread Flows leave open whether one selects what the defaultFlow would get.
	flowsUnread := unread("flows") || unread("clusterflows")
	for _, l := range loggings {
		if l.DefaultFlow == nil {
			continue
		}
		var certain, maybe []logging.Flow
		for _, c := range candidates {
			switch {
			case c.row.Ignored || !slices.Contains(c.owners, l.Name):
			case c.maybe || blocked[l.Name]:
				maybe = append(maybe, c.flow)
			default:
				certain = append(certain, c.flow)
			}
		}
		left, known := logging.LeftOver(facts, certain, maybe)
		if !left {
			continue
		}
		row := logRoute{
			Provider: providerLoggingOperator, Kind: "Logging", Group: logging.Group, Name: l.Name, Fallback: true,
			Unmet: []string{}, HasFilters: l.DefaultFlow.HasFilters, RenderBlocked: blocked[l.Name],
			Destinations: flowDestinations(logging.Flow{LoggingRef: l.LoggingRef, GlobalOutputs: l.DefaultFlow.GlobalOutputs}, outputs, l.ClusterOutputNamespace()),
		}
		row.Uncertain = !known || flowsUnread || row.RenderBlocked
		row.Selected = !row.Uncertain
		if row.Selected {
			row.Delivers = loggingDelivers(row, outputsUnread)
			row.RenderUnverified = unverified[l.Name]
		}
		candidates = append(candidates, candidate{row: row, relevant: true})
	}
	for _, c := range candidates {
		if row := c.row; !row.Ignored {
			delivers := row.Delivers != nil && *row.Delivers
			resp.Shipped = resp.Shipped || delivers && !row.RenderUnverified
			resp.Uncertain = resp.Uncertain || row.Uncertain || delivers || (row.Selected && row.Delivers == nil)
		}
	}
	if resp.Shipped {
		resp.Uncertain = false
	}
	if resp.ExcludeAnnotation != "" && resp.Shipped {
		resp.Shipped, resp.Uncertain = false, true
	}
	// The closest miss: what the UI explains when nothing selects the pod.
	closest := -1
	for i, c := range candidates {
		row := c.row
		if row.Ignored || row.Selected || row.Uncertain || row.Excluded || row.Fallback {
			continue
		}
		if closest < 0 || len(row.Unmet) < len(candidates[closest].row.Unmet) ||
			(len(row.Unmet) == len(candidates[closest].row.Unmet) && row.Name < candidates[closest].row.Name) {
			closest = i
		}
	}
	for i, c := range candidates {
		row := c.row
		switch {
		case i == closest:
			if !s.canRead(r, logging.Group, strings.ToLower(row.Kind)+"s", row.Namespace, "list") {
				row.Unmet = withholdPlacement(row.Unmet)
				row.Namespace = ""
				row.Destinations = slices.Clone(row.Destinations)
				for d := range row.Destinations {
					row.Destinations[d].Namespace = ""
				}
			}
		case row.Invalid != "" && (row.Kind == "Flow" || c.relevant):
		case row.Ignored || !c.relevant && !row.Fallback:
			continue
		}
		resp.Routes = append(resp.Routes, row)
	}
	sort.SliceStable(resp.Routes, func(i, j int) bool {
		a, b := loggingFlowRank(resp.Routes[i]), loggingFlowRank(resp.Routes[j])
		if a != b {
			return a < b
		}
		return resp.Routes[i].Name < resp.Routes[j].Name
	})
	s.writeJSON(w, resp)
}

// withholdPlacement replaces the namespace and node conditions a route lacks,
// which name other namespaces and nodes, with one neutral term.
func withholdPlacement(unmet []string) []string {
	out := []string{}
	withheld := false
	for _, u := range unmet {
		if strings.HasPrefix(u, "namespace in ") || strings.HasPrefix(u, "namespace matching ") || strings.HasPrefix(u, "node in ") {
			withheld = true
			continue
		}
		out = append(out, u)
	}
	if withheld {
		out = append(out, "a namespace or node condition")
	}
	return out
}

func loggingPodFacts(pod *corev1.Pod) logging.PodFacts {
	facts := logging.PodFacts{Namespace: pod.Namespace, Name: pod.Name, Labels: pod.Labels, Node: pod.Spec.NodeName}
	// Not append: it could write into the cached Pod's spare capacity.
	for _, c := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		facts.Containers = append(facts.Containers, c.Name)
	}
	for _, c := range pod.Spec.EphemeralContainers {
		facts.Containers = append(facts.Containers, c.Name)
	}
	return facts
}

// logOutputs finds an output by kind, namespace, name and loggingRef: the
// operator resolves a ref only among its Logging's outputs. A ClusterOutput is
// also under namespace "", for a Logging that takes them from every namespace;
// like the operator, the first by namespace wins.
type logOutputs map[[4]string]logging.OutputSummary

func (m logOutputs) add(o logging.OutputSummary) {
	if !o.Cluster {
		m[[4]string{"Output", o.Namespace, o.Name, o.LoggingRef}] = o
		return
	}
	m[[4]string{"ClusterOutput", o.Namespace, o.Name, o.LoggingRef}] = o
	anywhere := [4]string{"ClusterOutput", "", o.Name, o.LoggingRef}
	if first, ok := m[anywhere]; !ok || o.Namespace < first.Namespace {
		m[anywhere] = o
	}
}

func (m logOutputs) ref(kind, namespace, loggingRef, name string) logDestination {
	o, ok := m[[4]string{kind, namespace, name, loggingRef}]
	if !ok {
		return logDestination{Kind: kind, Namespace: namespace, Name: name}
	}
	return logDestination{Kind: kind, Namespace: o.Namespace, Name: name, Type: o.Type, Found: true, Active: o.Active, protected: o.Protected}
}

// flowDestinations resolves a Flow's output refs: ClusterOutputs live where its
// Logging takes them from ("" is every namespace), Outputs in the Flow's own.
func flowDestinations(f logging.Flow, outputs logOutputs, clusterOutputNamespace string) []logDestination {
	out := []logDestination{}
	for _, name := range f.GlobalOutputs {
		out = append(out, outputs.ref("ClusterOutput", clusterOutputNamespace, f.LoggingRef, name))
	}
	for _, name := range f.LocalOutputs {
		out = append(out, outputs.ref("Output", f.Namespace, f.LoggingRef, name))
	}
	return out
}

// defaultFlowsBlocking marks, by name, a Logging whose defaultFlow or
// errorOutputRef names a ClusterOutput Radar didn't find: the operator fails the
// whole render on it, whatever skipInvalidResources says.
func defaultFlowsBlocking(loggings []logging.Logging, outputs logOutputs, clusterOutputsUnread bool) map[string]bool {
	blocked := map[string]bool{}
	if clusterOutputsUnread {
		return blocked
	}
	for _, l := range loggings {
		var refs []string
		if l.DefaultFlow != nil {
			refs = append(refs, l.DefaultFlow.GlobalOutputs...)
		}
		if l.ErrorOutput != "" {
			refs = append(refs, l.ErrorOutput)
		}
		for _, name := range refs {
			if !outputs.ref("ClusterOutput", l.ClusterOutputNamespace(), l.LoggingRef, name).Found {
				blocked[l.Name] = true
			}
		}
	}
	return blocked
}

func flowActive(u *unstructured.Unstructured) *bool {
	if active, found, _ := unstructured.NestedBool(u.Object, "status", "active"); found {
		return &active
	}
	return nil
}

// flowResolution is how the Loggings that may process a Flow would render it.
type flowResolution struct {
	owners       []string // their names
	certain      bool     // one Logging processes the Flow for certain, or none does
	invalid      string   // why none of them can render it
	blocks       []string // the owners it stops rendering anything
	mayBlock     []string // the same, for owners that only may process the Flow
	destinations []logDestination
}

// resolveFlow judges the Flow once per owner, since each resolves its output
// refs among its own outputs. unread: the output kinds Radar didn't read where
// the Flow's refs point; a ref to one is never called missing.
func resolveFlow(f logging.Flow, loggings []logging.Logging, outputs logOutputs, unread map[string]bool) flowResolution {
	owners := logging.Owners(f, loggings)
	if len(owners) == 0 {
		return flowResolution{certain: true, invalid: f.Invalid, destinations: flowDestinations(f, outputs, "")}
	}
	r := flowResolution{certain: len(owners) == 1 && owners[0].Certain}
	valid := false
	for i, o := range owners {
		r.owners = append(r.owners, o.Name)
		dests := flowDestinations(f, outputs, o.ClusterOutputNamespace())
		reason := cmp.Or(f.Invalid, missingOutput(dests, unread, f.Cluster))
		if reason != "" && !o.SkipInvalidResources {
			if o.Certain {
				r.blocks = append(r.blocks, o.Name)
			} else {
				r.mayBlock = append(r.mayBlock, o.Name)
			}
		}
		if !o.Certain {
			reason = f.Invalid // only for a Logging that takes it can an output be missing
		}
		if reason == "" {
			valid = true
		}
		if i == 0 {
			r.destinations, r.invalid = dests, reason
			continue
		}
		for d, other := range dests {
			if first := r.destinations[d]; first.Found != other.Found || first.Found && first.Namespace != other.Namespace {
				r.destinations[d] = logDestination{Kind: other.Kind, Name: other.Name, Unresolved: true}
			}
		}
	}
	if valid {
		r.invalid = ""
	}
	return r
}

// missingOutput is why the operator can't render a Flow naming an output it
// can't resolve, or (for a namespaced Flow) a protected ClusterOutput; empty
// when every named output was found and usable, or one wasn't and Radar didn't
// read its kind.
func missingOutput(dests []logDestination, unread map[string]bool, cluster bool) string {
	for _, d := range dests {
		if d.Found && d.protected && !cluster {
			return "it names ClusterOutput " + d.Name + ", which is protected: only ClusterFlows may use it"
		}
		if !d.Found && !unread[d.Kind] {
			return "it names " + d.Kind + " " + d.Name + ", which Radar didn't find for its Logging"
		}
	}
	return ""
}

// loggingDelivers decides whether a selecting Flow's logs reach an output:
// false when the operator reports the Flow inactive or no named output is
// found and active; nil when an output's state is unknown, or when one wasn't
// found and its kind wasn't read: were it missing, the whole Flow is invalid.
func loggingDelivers(row logRoute, outputsUnread map[string]bool) *bool {
	yes, no := true, false
	if row.Active != nil && !*row.Active {
		return &no
	}
	unknown, active := false, false
	for _, o := range row.Destinations {
		switch {
		case !o.Found && outputsUnread[o.Kind]:
			return nil
		case o.Found && o.Active == nil:
			unknown = true
		case o.Found && *o.Active:
			active = true
		}
	}
	switch {
	case active:
		return &yes
	case unknown:
		return nil
	}
	return &no
}

func loggingFlowRank(f logRoute) int {
	switch {
	case f.Ignored:
		return 3
	case f.Selected:
		return 0
	case f.Uncertain:
		return 1
	}
	return 2
}
