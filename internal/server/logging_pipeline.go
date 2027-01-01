package server

import (
	"net/http"
	"slices"
	"sort"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/logging"
)

const maxUnroutedPods = 500

type logPodCount struct {
	Count      int  `json:"count"`
	LowerBound bool `json:"lowerBound"`
}

type logWorkload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Ready     int    `json:"ready"`
	Desired   int    `json:"desired"`
}

type logInstance struct {
	Name             string `json:"name"`
	ControlNamespace string `json:"controlNamespace"`
	// CollectorNamespace is where the collectors run (fluentBitAgentNamespace).
	CollectorNamespace string        `json:"collectorNamespace"`
	Collectors         []logWorkload `json:"collectors"`
	Aggregators        []logWorkload `json:"aggregators"`
	// Unread: the caller or Radar couldn't read that kind in this Logging's
	// control namespace (or FluentbitAgents, for collectors), so an empty
	// list means unknown, not none.
	CollectorsUnread  bool `json:"collectorsUnread"`
	AggregatorsUnread bool `json:"aggregatorsUnread"`
}

type logPipelineRoute struct {
	Provider  string `json:"provider"`
	Kind      string `json:"kind"`
	Group     string `json:"group"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Instance names the Logging that processes the route (the first when several
	// may); empty when none does.
	Instance string `json:"instance"`
	Ignored  bool   `json:"ignored"`
	// Invalid: why the operator can't render the route; empty when valid.
	Invalid string `json:"invalid,omitempty"`
	// RenderBlocked: the route's instance has an invalid route and doesn't skip
	// invalid ones, so the operator renders none of its configuration; the
	// route's count is unknown (a lower bound of what Radar can confirm).
	RenderBlocked bool `json:"renderBlocked,omitempty"`
	// Fallback: the route receives what no other route of its instance selects
	// (the Logging's defaultFlow).
	Fallback     bool             `json:"fallback,omitempty"`
	HasFilters   bool             `json:"hasFilters"`
	Active       *bool            `json:"active,omitempty"`
	Destinations []logDestination `json:"destinations"`
	SelectedPods logPodCount      `json:"selectedPods"`
}

type logPipelineDestination struct {
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Type      string   `json:"type,omitempty"`
	Address   string   `json:"address,omitempty"`
	Active    *bool    `json:"active,omitempty"`
	Problems  []string `json:"problems"`
}

type logPipelineProvider struct {
	Provider     string                   `json:"provider"`
	Instances    []logInstance            `json:"instances"`
	Routes       []logPipelineRoute       `json:"routes"`
	Destinations []logPipelineDestination `json:"destinations"`
}

type logPodRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type logUnrouted struct {
	Count      int         `json:"count"`
	LowerBound bool        `json:"lowerBound"`
	Pods       []logPodRef `json:"pods"`
	Truncated  bool        `json:"truncated"`
}

type logPipelineCoverage struct {
	// Gaps names the kinds Radar couldn't read, or the caller may not list.
	Gaps []logReadError `json:"gaps"`
	// Namespaces the pod counts cover; null is every namespace.
	Namespaces []string `json:"namespaces"`
}

type logPipelineResponse struct {
	Providers []logPipelineProvider `json:"providers"`
	Unrouted  logUnrouted           `json:"unrouted"`
	Coverage  logPipelineCoverage   `json:"coverage"`
}

// handleLoggingPipeline answers how logs flow through each installed shipper:
// collectors → aggregators → routes (with how many running pods each selects)
// → destinations, and which running pods nothing routes. Gate: the caller can
// list Loggings (cluster-scoped), as Capacity gates on NodePools. Every other
// kind is shown only where the caller may list it; what is withheld is a
// coverage gap, never an empty list. Pods are counted only in namespaces the
// caller can see, and a count over partial data is a lower bound. Outputs are
// projected to kind, type, redacted address, state and problems.
func (s *Server) handleLoggingPipeline(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	if !s.canRead(r, logging.Group, "loggings", "", "list") {
		s.writeError(w, http.StatusForbidden, "no access to list Loggings")
		return
	}
	namespaces, discoveryFailed := s.parseNamespacesForUserWithStatus(r)
	if discoveryFailed {
		s.writeError(w, http.StatusServiceUnavailable, "could not determine namespace access")
		return
	}
	resp := logPipelineResponse{
		Providers: []logPipelineProvider{},
		Unrouted:  logUnrouted{Pods: []logPodRef{}},
		Coverage:  logPipelineCoverage{Gaps: []logReadError{}, Namespaces: namespaces},
	}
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
	cache := conn.ResourceCache()
	if cache == nil || cache.Pods() == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	gap := func(group, resource string) {
		for _, g := range resp.Coverage.Gaps {
			if g.Group == group && g.Resource == resource {
				return
			}
		}
		resp.Coverage.Gaps = append(resp.Coverage.Gaps, logReadError{group, resource})
	}
	// typed reads a typed kind as far as the caller may list it and Radar's
	// informer holds it (typedKindScope); short of that is a gap. read is the
	// namespaces to take objects from, nil for all.
	typed := func(group, resource string, within []string) (read []string, partial bool) {
		acc, read := s.typedKindScope(r, cache, within, group, resource)
		if acc.State != integration.KindCoverageFull {
			gap(group, resource)
			return read, true
		}
		return read, false
	}
	in := func(read []string, ns string) bool { return read == nil || slices.Contains(read, ns) }
	budget := newSyncBudget(r.Context())
	// read lists a Logging kind as far as the caller may list it (per
	// namespace for namespaced kinds) and Radar has it; anything short of a
	// full read is a gap. Namespaced Flows and Outputs only matter within the
	// view; ClusterFlows and ClusterOutputs live in control namespaces.
	access := map[string]integration.KindAccess{}
	read := func(kind, plural string, cluster bool, within []string) []*unstructured.Unstructured {
		k := integration.WorkspaceKind{Key: plural, Group: logging.Group, Kind: kind, Resource: plural, ClusterScoped: cluster}
		acc, items := s.readWorkspaceKind(r, cache, k, within, []string{logging.Group}, budget)
		access[plural] = acc
		if acc.State != integration.KindCoverageFull {
			gap(logging.Group, plural)
		}
		return items
	}

	var loggings []logging.Logging
	for _, u := range read("Logging", "loggings", true, nil) {
		loggings = append(loggings, logging.LoggingFrom(u))
	}
	sort.Slice(loggings, func(i, j int) bool { return loggings[i].Name < loggings[j].Name })
	loggingsUnread := slices.Contains(resp.Coverage.Gaps, logReadError{logging.Group, "loggings"})
	clusterOutputNamespace := map[string]string{} // by Logging name; "" is every namespace
	for _, l := range loggings {
		clusterOutputNamespace[l.Name] = l.ControlNamespace
		if l.ClusterResourcesFromAllNamespaces {
			clusterOutputNamespace[l.Name] = ""
		}
	}
	var agents []logging.Agent
	if _, ok := discovery.GetGVRWithGroup("fluentbitagents", logging.Group); ok {
		for _, u := range read("FluentbitAgent", "fluentbitagents", true, nil) {
			ref, _, _ := unstructured.NestedString(u.Object, "spec", "loggingRef")
			agents = append(agents, logging.Agent{Name: u.GetName(), LoggingRef: ref})
		}
	}

	outputs := map[[3]string]logging.OutputSummary{}
	provider := logPipelineProvider{Provider: providerLoggingOperator, Instances: []logInstance{}, Routes: []logPipelineRoute{}, Destinations: []logPipelineDestination{}}
	for _, src := range []struct {
		kind, plural string
		within       []string
	}{{"ClusterOutput", "clusteroutputs", nil}, {"Output", "outputs", namespaces}} {
		for _, u := range read(src.kind, src.plural, false, src.within) {
			o := logging.OutputFrom(u)
			outputs[[3]string{u.GetKind(), o.Namespace, o.Name}] = o
			problems := o.Problems
			if problems == nil {
				problems = []string{}
			}
			provider.Destinations = append(provider.Destinations, logPipelineDestination{
				Kind: u.GetKind(), Namespace: o.Namespace, Name: o.Name, Type: o.Type, Address: o.Address, Active: o.Active, Problems: problems,
			})
		}
	}

	blocked := defaultFlowsBlocking(loggings, outputs, clusterOutputNamespace, access["clusteroutputs"].State != integration.KindCoverageFull)
	var cands []logging.Candidate
	for _, src := range []struct {
		kind, plural string
		within       []string
	}{{"ClusterFlow", "clusterflows", nil}, {"Flow", "flows", namespaces}} {
		for _, u := range read(src.kind, src.plural, false, src.within) {
			f := logging.FlowFrom(u)
			c, owner := pipelineCandidate(f, loggings, loggingsUnread)
			dests := flowDestinations(f, outputs, clusterOutputNamespace[c.Owner])
			// A missing output is claimed only where its kind was read in full and
			// the Flow's Logging is known.
			unread := map[string]bool{
				"ClusterOutput": access["clusteroutputs"].State != integration.KindCoverageFull,
				"Output":        !access["outputs"].Covers(f.Namespace),
			}
			invalid := f.Invalid
			if invalid == "" && owner != nil && !c.OnlyMaybe {
				invalid = missingOutput(dests, unread, f.Cluster)
			}
			c.Ignored = c.Ignored || invalid != ""
			if invalid != "" && owner != nil && !owner.SkipInvalidResources {
				blocked[c.Owner] = true
			}
			cands = append(cands, c)
			provider.Routes = append(provider.Routes, logPipelineRoute{
				Provider: providerLoggingOperator, Kind: u.GetKind(), Group: logging.Group, Namespace: f.Namespace, Name: f.Name,
				Instance: c.Owner, Ignored: c.Ignored, Invalid: invalid, HasFilters: f.HasFilters, Active: flowActive(u), Destinations: dests,
			})
		}
	}
	// An unread Flow may route a pod of its namespace, and an unread ClusterFlow
	// in a control namespace (the only place the operator counts one) any pod:
	// such pods aren't known to be unrouted. Outside the control namespaces an
	// unread ClusterFlow routes nothing, unless a Logging takes cluster
	// resources from every namespace.
	clusterFlowsKnown := !loggingsUnread
	for _, l := range loggings {
		if !access["clusterflows"].Covers(l.ControlNamespace) || (l.ClusterResourcesFromAllNamespaces && access["clusterflows"].State != integration.KindCoverageFull) {
			clusterFlowsKnown = false
		}
	}
	flowsKnownIn := func(ns string) bool { return access["flows"].Covers(ns) }

	agentsUnread := slices.Contains(resp.Coverage.Gaps, logReadError{logging.Group, "fluentbitagents"})
	for _, l := range loggings {
		var ws []logging.Workload
		ns, agentNS := l.ControlNamespace, l.CollectorNamespace
		dsRead, _ := typed("apps", "daemonsets", []string{agentNS})
		stsRead, _ := typed("apps", "statefulsets", []string{ns})
		if in(dsRead, agentNS) && cache.DaemonSets() != nil {
			list, _ := cache.DaemonSets().DaemonSets(agentNS).List(labels.Everything())
			for _, d := range list {
				ws = append(ws, ownedWorkload("DaemonSet", d.Namespace, d.Name, d.OwnerReferences, int(d.Status.NumberReady), int(d.Status.DesiredNumberScheduled)))
			}
		}
		if in(stsRead, ns) && cache.StatefulSets() != nil {
			list, _ := cache.StatefulSets().StatefulSets(ns).List(labels.Everything())
			for _, st := range list {
				desired := 1
				if st.Spec.Replicas != nil {
					desired = int(*st.Spec.Replicas)
				}
				ws = append(ws, ownedWorkload("StatefulSet", st.Namespace, st.Name, st.OwnerReferences, int(st.Status.ReadyReplicas), desired))
			}
		}
		collectors, aggregators := logging.InstanceWorkloads(l, agents, ws)
		provider.Instances = append(provider.Instances, logInstance{
			Name: l.Name, ControlNamespace: ns, CollectorNamespace: agentNS, Collectors: wireWorkloads(collectors), Aggregators: wireWorkloads(aggregators),
			CollectorsUnread: !in(dsRead, agentNS) || agentsUnread, AggregatorsUnread: !in(stsRead, ns),
		})
	}

	// shortcut: one pass over every running pod in view per request; fine for
	// thousands of pods, cache the counts if the page is polled on huge fleets.
	var pods []logging.PodFacts
	podNamespaces, podsPartial := typed("", "pods", namespaces)
	// A view narrower than every namespace leaves pods out of every count.
	podsPartial = podsPartial || namespaces != nil
	resp.Coverage.Namespaces = podNamespaces
	var listed []*corev1.Pod
	if podNamespaces == nil {
		listed, _ = cache.Pods().List(labels.Everything())
	}
	for _, ns := range podNamespaces {
		nsPods, _ := cache.Pods().Pods(ns).List(labels.Everything())
		listed = append(listed, nsPods...)
	}
	for _, p := range listed {
		if p.Status.Phase == corev1.PodRunning {
			pods = append(pods, loggingPodFacts(p))
		}
	}
	// What the running configuration of a Logging the operator can't render
	// routes is unknown: its routes count only as "may be selected".
	for i := range cands {
		if blocked[cands[i].Owner] {
			cands[i].OnlyMaybe = true
			provider.Routes[i].RenderBlocked = !cands[i].Ignored || provider.Routes[i].Invalid != ""
		}
	}
	counts, unrouted, uncertain := logging.CountPods(cands, pods)
	for i := range provider.Routes {
		provider.Routes[i].SelectedPods = logPodCount{Count: counts[i].Count, LowerBound: counts[i].LowerBound || podsPartial}
	}
	// knownUnrouted keeps the pods every route that could select them was read
	// for; partial: some were dropped.
	knownUnrouted := func(ps []logging.PodFacts) (known []logging.PodFacts, partial bool) {
		if !clusterFlowsKnown {
			return nil, true
		}
		for _, p := range ps {
			if flowsKnownIn(p.Namespace) {
				known = append(known, p)
			} else {
				partial = true
			}
		}
		return known, partial
	}
	// A Logging's defaultFlow receives every pod no Flow of that Logging
	// selects, so with one, no pod is unrouted.
	defaultCatches := false
	for _, l := range loggings {
		if l.DefaultFlow == nil {
			continue
		}
		defaultCatches = true
		var own []logging.Candidate
		for _, c := range cands {
			if c.Owner == l.Name || c.OnlyMaybe && c.Flow.LoggingRef == l.LoggingRef {
				own = append(own, c)
			}
		}
		_, caught, maybe := logging.CountPods(own, pods)
		caught, partial := knownUnrouted(caught)
		route := logPipelineRoute{
			Provider: providerLoggingOperator, Kind: "Logging", Group: logging.Group, Name: l.Name, Instance: l.Name, Fallback: true,
			HasFilters: l.DefaultFlow.HasFilters, Destinations: []logDestination{},
			SelectedPods:  logPodCount{Count: len(caught), LowerBound: podsPartial || partial || maybe || blocked[l.Name]},
			RenderBlocked: blocked[l.Name],
		}
		for _, ref := range l.DefaultFlow.GlobalOutputs {
			route.Destinations = append(route.Destinations, outputRef(outputs, "ClusterOutput", clusterOutputNamespace[l.Name], l.LoggingRef, ref))
		}
		provider.Routes = append(provider.Routes, route)
	}
	sort.Slice(provider.Routes, func(i, j int) bool {
		a, b := provider.Routes[i], provider.Routes[j]
		if a.Ignored != b.Ignored {
			return !a.Ignored
		}
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})
	sort.Slice(unrouted, func(i, j int) bool {
		return unrouted[i].Namespace+"/"+unrouted[i].Name < unrouted[j].Namespace+"/"+unrouted[j].Name
	})
	unrouted, routesPartial := knownUnrouted(unrouted)
	if defaultCatches {
		unrouted, routesPartial, uncertain = nil, false, false
	}
	resp.Unrouted.Count = len(unrouted)
	resp.Unrouted.LowerBound = podsPartial || routesPartial || uncertain
	for i, p := range unrouted {
		if i == maxUnroutedPods {
			resp.Unrouted.Truncated = true
			break
		}
		resp.Unrouted.Pods = append(resp.Unrouted.Pods, logPodRef{p.Namespace, p.Name})
	}
	resp.Providers = append(resp.Providers, provider)
	s.writeJSON(w, resp)
}

func ownedWorkload(kind, ns, name string, refs []metav1.OwnerReference, ready, desired int) logging.Workload {
	w := logging.Workload{Kind: kind, Namespace: ns, Name: name, Ready: ready, Desired: desired}
	for _, ref := range refs {
		if ref.Controller != nil && *ref.Controller {
			w.OwnerKind, w.OwnerName = ref.Kind, ref.Name
		}
	}
	return w
}

func wireWorkloads(ws []logging.Workload) []logWorkload {
	out := []logWorkload{}
	for _, w := range ws {
		out = append(out, logWorkload{Kind: w.Kind, Namespace: w.Namespace, Name: w.Name, Ready: w.Ready, Desired: w.Desired})
	}
	return out
}

// pipelineCandidate says how the operator treats a Flow, and which Logging
// processes it: ignored when the operator rejects the Flow or no Logging takes
// it; only "maybe" when which one takes it isn't certain (logging.Owner) or the
// Loggings couldn't be read.
func pipelineCandidate(f logging.Flow, loggings []logging.Logging, loggingsUnread bool) (logging.Candidate, *logging.Logging) {
	if loggingsUnread {
		return logging.Candidate{Flow: f, Ignored: f.Invalid != "", OnlyMaybe: true}, nil
	}
	owner, certain := logging.Owner(f, loggings)
	c := logging.Candidate{Flow: f, Ignored: f.Invalid != "" || owner == nil, OnlyMaybe: !certain}
	if owner != nil {
		c.Owner = owner.Name
	}
	return c, owner
}
