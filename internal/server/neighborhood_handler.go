package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/topology"
)

// neighborhoodResponse is the wire shape returned by GET /api/ai/neighborhood.
// It deliberately differs from topology.Subgraph in two ways:
//
//   - root + truncated are lifted to top-level for easy parsing
//   - omitted carries resourcecontext-style RBAC drop records so agents can
//     tell when authorized context is incomplete
type neighborhoodResponse struct {
	Root      topology.ResourceRef           `json:"root"`
	Subgraph  neighborhoodSubgraph           `json:"subgraph"`
	Truncated bool                           `json:"truncated"`
	Omitted   []resourcecontext.OmittedField `json:"omitted,omitempty"`
}

type neighborhoodSubgraph struct {
	Nodes []topology.Node `json:"nodes"`
	Edges []topology.Edge `json:"edges"`
}

// handleAINeighborhood returns the BFS-expanded neighborhood of a root
// resource. See pkg/topology.WalkNeighborhood for the graph semantics.
//
// GET /api/ai/neighborhood/{kind}/{namespace}/{name}
//
//	?profile=auto|all  (default: auto)
//	?hops=1|2          (default: 1)
//	?max_nodes=25      (default: 25)
//
// Cluster-scoped roots use "_" as the namespace placeholder (same convention
// as handleAIGetResource).
func (s *Server) handleAINeighborhood(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	rawKind := chi.URLParam(r, "kind")
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	if namespace == "_" {
		namespace = ""
	}
	if rawKind == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "kind and name are required")
		return
	}

	// RBAC for the root.
	group := r.URL.Query().Get("group")
	// Topology pseudo-kinds (NodeClass, NodePool, NodeClaim, …) FIRST: these
	// are synthesized labels that ClassifyKindScope doesn't recognize ("nodeclass"
	// isn't a real K8s kind — the variants are EC2NodeClass / AKSNodeClass /
	// GCENodeClass). Without this branch the call falls into the namespaced
	// arm below and 400s with "namespace is required" even though "_" was
	// supplied (URL → namespace == ""). topology.RBACTuplesForKind returns the
	// per-variant SAR tuples — we iterate through s.canRead and allow on any
	// pass, matching the per-node gate's first-success semantics.
	conn := k8s.BoundOrCurrent(r.Context())
	if pseudoTuples, tracked, fallthroughAllow := topology.RBACTuplesForKind(rawKind, group, pseudoKindDiscoveryLookup(conn)); tracked {
		if !s.allowPseudoKindTuples(r, pseudoTuples, fallthroughAllow) {
			s.writeError(w, http.StatusForbidden, "insufficient permissions for cluster-scoped "+rawKind)
			return
		}
	} else if rootClusterScoped, gvrGroup, gvrResource := conn.Discovery().ClassifyKindScope(rawKind, group); rootClusterScoped {
		if !s.canRead(r, gvrGroup, gvrResource, "", "get") {
			s.writeError(w, http.StatusForbidden, "insufficient permissions for cluster-scoped "+rawKind)
			return
		}
	} else {
		if namespace == "" {
			s.writeError(w, http.StatusBadRequest, "namespace is required for namespaced kinds (use '_' for cluster-scoped)")
			return
		}
		allowed := s.getUserNamespaces(r, []string{namespace})
		if readscope.NoNamespaceAccess(allowed) {
			s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
			return
		}
	}

	opts := parseNeighborhoodOptions(r)

	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	root := topology.ResourceRef{
		Kind:      normalizeKind(rawKind),
		Namespace: namespace,
		Name:      name,
		Group:     group,
	}

	// Push RBAC into the BFS expansion itself. If we filtered post-hoc,
	// a forbidden node could still influence which allowed nodes surface
	// (acting as a path-fragment between two readable endpoints) and
	// could consume the MaxNodes truncation budget before being dropped.
	// Skipping during traversal keeps the visible graph independent of
	// hidden nodes — both for security and for predictable truncation.
	opts.Allow = func(n *topology.Node) bool {
		return s.canReadNeighborhoodNode(r, n)
	}

	sub, err := k8s.AnswerNeighborhood(r.Context(), cache, root, opts)
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		// The client left mid-walk; there is no one to answer.
		return
	case errors.Is(err, context.DeadlineExceeded):
		s.writeError(w, http.StatusGatewayTimeout, "The neighborhood didn't finish within the request deadline; narrow it with hops=1, a smaller max_nodes, or profile=auto.")
		return
	case errors.Is(err, ownership.ErrNotConnected):
		s.writeReadFailure(w, sanitizeForLog(rawKind), readFailuref(readreason.ClusterConnecting, "Radar is still connecting to the cluster or discovering its resource kinds; retry the neighborhood shortly"), nil)
		return
	case errors.Is(err, ownership.ErrCachesReplaced):
		s.writeError(w, http.StatusServiceUnavailable, "Cluster connection changed or is not ready; retry the neighborhood.")
		return
	default:
		log.Printf("[neighborhood] Failed to answer %s %s/%s: %v", sanitizeForLog(rawKind), sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusInternalServerError, "Neighborhood unavailable")
		return
	}
	// A Calico policy is served by two API groups and admitted through either,
	// but it advertises one. Point it at the group this caller can address, or
	// following the node lands on a 403.
	topology.ReadvertiseCalicoPolicyNodes(sub.Nodes, func(t topology.SARTuple) bool {
		return s.canRead(r, t.Group, t.Resource, t.Namespace, "get")
	})
	if len(sub.Nodes) > 0 && topology.IsCalicoPolicyKind(sub.Nodes[0].Kind) {
		apiVersion, _ := sub.Nodes[0].Data["apiVersion"].(string)
		sub.Root.Group = resourceid.GroupFromAPIVersion(apiVersion)
	}
	if sub.AmbiguousRoot {
		s.writeError(w, http.StatusBadRequest, "resource kind is ambiguous; provide group")
		return
	}
	if len(sub.Nodes) == 0 {
		if sub.RootUnavailable != "" {
			s.writeReadFailure(w, sanitizeForLog(rawKind), neighborhoodRootFailure(rawKind, sub.RootUnavailable), nil)
			return
		}
		s.writeError(w, http.StatusNotFound, "resource not found in topology")
		return
	}

	resp := neighborhoodResponse{
		Root: sub.Root,
		Subgraph: neighborhoodSubgraph{
			Nodes: sub.Nodes,
			Edges: sub.Edges,
		},
		Truncated: sub.Truncated,
	}
	if sub.RBACDenied > 0 {
		// Single aggregated omission rather than per-node entries —
		// surfacing the specific names of denied nodes would defeat the
		// existence-hiding guarantee the pre-filter provides.
		resp.Omitted = append(resp.Omitted, resourcecontext.OmittedField{
			Field:  "subgraph.nodes",
			Reason: resourcecontext.OmittedRBACDenied,
		})
	}

	s.writeRedactedJSON(w, resp)
}

// neighborhoodRootFailure is why Radar can't answer for a root the caller may
// read; its code sets the status, as for a resource read.
func neighborhoodRootFailure(resource string, code readreason.Code) *resourceReadFailure {
	if code == readreason.KindUnknown {
		return readFailuref(code, "Radar's discovery doesn't list %s", resource)
	}
	return dynamicPlanFailure(resource, code)
}

// parseNeighborhoodOptions reads the query string into NeighborhoodOptions
// with defaults (auto, hops=1, max_nodes=25) and clamps (hops max 2, max_nodes
// floor 1 / ceiling 200) applied.
func parseNeighborhoodOptions(r *http.Request) topology.NeighborhoodOptions {
	q := r.URL.Query()
	opts := topology.NeighborhoodOptions{
		Profile:  topology.ProfileAuto,
		Hops:     1,
		MaxNodes: 25,
	}
	if p := q.Get("profile"); p != "" {
		// Mirror MCP via topology.ResolveProfile so both surfaces normalize
		// identically. Unknown values fall back to auto instead of silently
		// broadening traversal to all edges.
		opts.Profile = topology.ResolveProfile(p)
	}
	if h := q.Get("hops"); h != "" {
		if n, err := strconv.Atoi(h); err == nil && n > 0 {
			opts.Hops = n
		}
	}
	if m := q.Get("max_nodes"); m != "" {
		if n, err := strconv.Atoi(m); err == nil && n > 0 {
			opts.MaxNodes = n
		}
	}
	// Top-end clamps on both Hops and MaxNodes — keep responses bounded for
	// agent contexts regardless of what the caller asks for. BFS also clamps
	// internally (neighborhoodMaxHops), but doing it here too matches the
	// doc above, keeps the two budget fields symmetric, and means
	// opts.Hops is correct if anything inspects/logs it before BFS.
	if opts.Hops > 2 {
		opts.Hops = 2
	}
	if opts.MaxNodes > 200 {
		opts.MaxNodes = 200
	}
	return opts
}

// canReadNeighborhoodNode is the REST-side per-node RBAC gate. Mirrors the
// MCP equivalent canReadNeighborhoodNodeMCP — same decision tree, different
// per-user check function. The tuple-selection logic itself lives in
// topology.RBACTuplesForNode so the two surfaces stay in lockstep when the
// pseudo-kind table or Secret-tightening rules evolve.
//
// Decision dispatch (see topology.NodeRBACDecision for the four cases):
//
//   - Namespaced node: run protocol-specific namespace-list gate first, then
//     dispatch on the topology decision. Allow + CheckTuples both require
//     the namespace gate to have passed; Deny short-circuits before it.
//   - Cluster-scoped node: namespace-list gate doesn't apply; dispatch
//     directly.
//
// Secrets, Roles, RoleBindings, LimitRanges and Trivy reports get an
// additional per-kind SAR inside the namespace (k8s.RequiresExactNamespaceAccess):
// namespace access (e.g. "user can list pods in team-a") is NOT a sufficient
// signal for reading them, because the SA the cache runs under may read them
// cluster-wide while the user does not. This mirrors the gate handleGetResource
// applies — without it, the neighborhood would leak their existence + names to
// users who can't fetch them directly.
func (s *Server) canReadNeighborhoodNode(r *http.Request, n *topology.Node) bool {
	// Namespace-list gate is protocol-specific (per-user state); apply it
	// here for namespaced nodes BEFORE consulting the shared helper.
	if n != nil && n.Data != nil {
		if ns, ok := n.Data["namespace"].(string); ok && ns != "" {
			allowed := s.getUserNamespaces(r, []string{ns})
			if readscope.NoNamespaceAccess(allowed) {
				return false
			}
			if group, resource, resolved := k8s.ExactNamespaceAccessNode(n); !resolved || resource != "" && !s.canRead(r, group, resource, ns, "get") {
				return false
			}
		}
	}

	conn := k8s.BoundOrCurrent(r.Context())
	decision, tuples := topology.RBACTuplesForNode(n, pseudoKindDiscoveryLookup(conn))
	switch decision {
	case topology.NodeRBACAllow:
		return true
	case topology.NodeRBACDeny:
		return false
	case topology.NodeRBACCheckTuples:
		for _, t := range tuples {
			if s.canRead(r, t.Group, t.Resource, t.Namespace, "get") {
				return true
			}
		}
		return false
	case topology.NodeRBACConsultClassifyKindScope:
		// Cluster-scoped node that isn't a tracked pseudo-kind. Fall back
		// to the regular static-catalogue / discovery path. Unclassified
		// kinds (returns false) allow-through: the topology graph wouldn't
		// have surfaced the node for an unprivileged SA either.
		group := ""
		if n.Data != nil {
			if v, ok := n.Data["apiVersion"].(string); ok {
				group = resourceid.GroupFromAPIVersion(v)
			}
		}
		clusterScoped, gvrGroup, gvrResource := conn.Discovery().ClassifyKindScope(string(n.Kind), group)
		if !clusterScoped {
			return true
		}
		return s.canRead(r, gvrGroup, gvrResource, "", "get")
	default:
		// New decision values must be handled explicitly; default-deny is
		// the security-safe fallthrough.
		return false
	}
}

// pseudoKindDiscoveryLookup returns the function form of the discovery
// singleton that topology.RBACTuplesForKind / RBACTuplesForNode expect, or
// nil when discovery isn't initialised (test envs). Centralised here to
// sidestep the typed-nil-into-interface gotcha — see the doc on
// topology.PseudoKindDiscoveryLookup for the full rationale.
func pseudoKindDiscoveryLookup(conn *k8s.Connection) topology.PseudoKindDiscoveryLookup {
	disc := conn.Discovery()
	if disc == nil {
		return nil
	}
	return disc.GetResourceWithGroup
}

// allowPseudoKindTuples authorizes a list of per-variant SAR tuples returned
// by topology.RBACTuplesForKind for the root-preflight path. Iterates each
// tuple through s.canRead and allows on the first pass; if the helper
// returned zero tuples + fallthroughAllow=true (every variant was filtered
// out by discovery), allow — matches the pre-existing "over-include on
// absent provider variants" behavior.
func (s *Server) allowPseudoKindTuples(r *http.Request, tuples []topology.SARTuple, fallthroughAllow bool) bool {
	if len(tuples) == 0 {
		return fallthroughAllow
	}
	for _, t := range tuples {
		if s.canRead(r, t.Group, t.Resource, t.Namespace, "get") {
			return true
		}
	}
	return false
}
