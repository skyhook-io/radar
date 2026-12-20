package server

import (
	"net/http"
	"strings"
	"time"

	archsvc "github.com/skyhook-io/radar/internal/architecture"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/architecture"
)

const archMaxSince = 24 * time.Hour

// handleArchitecture returns the semantic business-architecture graph for the
// connected cluster, fusing K8s workloads, Operator CRs, Ingress/Gateway entries,
// static env/ConfigMap references, and opportunistic live traffic.
//
// GET /api/architecture
// Query params:
//   - namespaces / namespace: comma-separated authorized namespace scope (defaults to caller's accessible namespaces)
//   - includeTraffic: "false" or "0" skips passive traffic enrichment (default true)
//   - since: Go duration for traffic lookback, quantized to {5m, 15m, 1h, 6h, 24h} (default 15m)
//   - signals: "1" or "true" overlays per-user RBAC-gated pod health, NetworkPolicy posture, and 24h meaningful changes
//
// Caching & auth: responds with Cache-Control: private, no-cache, Vary (connection/auth/cookie),
// and a weak content ETag ignoring GeneratedAt (If-None-Match -> 304 Not Modified).
// REST responses omit DomainEdges (the UI derives grouped edges dynamically from filtered
// domains; MCP get_topology(view="architecture") retains DomainEdges).
// On shared unauthenticated listeners, behaves like /api/topology using Radar's read-only cache.
func (s *Server) handleArchitecture(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		g := architecture.Build(architecture.Snapshot{
			ServicesUnavailable:  true,
			WorkloadsUnavailable: true,
			PartialReasons:       []string{"No accessible namespaces for your current account"},
		})
		s.writeArchitectureJSON(w, r, g, "", nil)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not ready")
		return
	}

	rawIncludeTraffic := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("includeTraffic")))
	includeTraffic := rawIncludeTraffic != "false" && rawIncludeTraffic != "0"
	since := quantizeArchSince(r.URL.Query().Get("since"))

	// Only enable ClusterRole-based operator detection when the caller is authorized
	// to read cluster RBAC; leave rbacIdx nil so internal/architecture builds the
	// lightweight ClusterRole-only index lazily on memo cache misses (never on cache hits or 304s).
	canReadRBAC := s.canRead(r, "rbac.authorization.k8s.io", "clusterrolebindings", "", "list") &&
		s.canRead(r, "rbac.authorization.k8s.io", "clusterroles", "", "list")

	var sigOpts archsvc.SignalOptions
	rawSignals := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("signals")))
	if rawSignals == "1" || rawSignals == "true" {
		effectiveNS, blockedReason := archsvc.ResolveNamespaces(conn, namespaces)
		if blockedReason == "" {
			podsClusterWide, podsNS := s.archPodReadScope(r, effectiveNS)
			npClusterWide, npNS := s.dashboardPolicyReadScope(r, effectiveNS, "networking.k8s.io", "networkpolicies")
			sigOpts = archsvc.SignalOptions{
				Enabled:           true,
				PodsClusterWide:   podsClusterWide,
				PodsNamespaces:    podsNS,
				NetPolClusterWide: npClusterWide,
				NetPolNamespaces:  npNS,
				ChangeAllow:       s.recentChangeReadFilter(r.Context()),
				ChangeViewer:      s.recentChangeViewer(r.Context()),
			}
		}
	}

	graph, etag, jsonBytes, err := archsvc.BuildEncoded(r.Context(), conn, namespaces, includeTraffic, since, nil, canReadRBAC, sigOpts)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.writeArchitectureJSON(w, r, graph, etag, jsonBytes)
}

// handleArchitectureEndpoints returns a compact, structured inventory of declared
// inbound entry hosts, exact outbound (host, port) dependencies (including tagged
// private DNS), non-secret cloud identities (ExternalSecret remoteRef keys, IRSA /
// GKE Workload Identity annotations, Cloud SQL Auth Proxy instances, non-secret
// literal cloud resource env vars), domain summaries, and coverage metadata.
//
// GET /api/architecture/endpoints
// Query params:
//   - namespaces / namespace: comma-separated authorized namespace scope
//   - includeTraffic: "true" or "1" opts into passive traffic enrichment (default false)
//   - since: Go duration for traffic lookback, quantized to {5m, 15m, 1h, 6h, 24h} (default 15m)
func (s *Server) handleArchitectureEndpoints(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		resp := architecture.BuildEndpoints(architecture.Snapshot{
			ServicesUnavailable:        true,
			WorkloadsUnavailable:       true,
			ServiceAccountsUnavailable: true,
			TrafficStatus:              "not_requested",
			PartialReasons:             []string{"No accessible namespaces for your current account"},
		})
		s.writeArchitectureEndpointsJSON(w, r, resp, "", nil)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not ready")
		return
	}

	// Default includeTraffic=false on /endpoints so fleet fan-out stays fast & safe unless caller opts in.
	rawIncludeTraffic := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("includeTraffic")))
	includeTraffic := rawIncludeTraffic == "true" || rawIncludeTraffic == "1"
	since := quantizeArchSince(r.URL.Query().Get("since"))

	canReadRBAC := s.canRead(r, "rbac.authorization.k8s.io", "clusterrolebindings", "", "list") &&
		s.canRead(r, "rbac.authorization.k8s.io", "clusterroles", "", "list")

	effectiveNS, blockedReason := archsvc.ResolveNamespaces(conn, namespaces)
	var saScope archsvc.ServiceAccountReadScope
	if blockedReason == "" {
		saScope.ClusterWide, saScope.Namespaces = s.dashboardPolicyReadScope(r, effectiveNS, "", "serviceaccounts")
	}

	resp, etag, jsonBytes, err := archsvc.BuildEndpointsEncoded(r.Context(), conn, namespaces, includeTraffic, since, nil, canReadRBAC, saScope)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.writeArchitectureEndpointsJSON(w, r, resp, etag, jsonBytes)
}

func (s *Server) writeArchitectureEndpointsJSON(w http.ResponseWriter, r *http.Request, resp *architecture.EndpointsResponse, etag string, cachedJSON []byte) {
	if etag == "" {
		etag = archsvc.ComputeEndpointsETag(resp)
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Add("Vary", "X-Radar-Connection, Authorization, Cookie")
	if etag != "" {
		w.Header().Set("ETag", etag)
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if len(cachedJSON) > 0 {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cachedJSON)
		return
	}
	s.writeJSON(w, resp)
}

// archPodReadScope mirrors dashboardPolicyReadScope for Pods while requiring both
// list and get on core/v1 pods so Architecture never reveals pod-derived policy or
// privileged posture under a weaker gate than Radar's dedicated policy evaluator.
func (s *Server) archPodReadScope(r *http.Request, namespaces []string) (clusterWide bool, readable []string) {
	allNamespaces := namespaces == nil || (len(namespaces) == 0 && auth.UserFromContext(r.Context()) == nil)
	if allNamespaces {
		return s.canRead(r, "", "pods", "", "list") && s.canRead(r, "", "pods", "", "get"), nil
	}
	if len(namespaces) == 0 {
		return false, nil
	}
	for _, ns := range namespaces {
		if s.canRead(r, "", "pods", ns, "list") && s.canRead(r, "", "pods", ns, "get") {
			readable = append(readable, ns)
		}
	}
	return false, readable
}

// quantizeArchSince maps arbitrary duration strings to a small fixed bucket set
// so varying query strings cannot churn the memo cache or trigger redundant flow queries.
func quantizeArchSince(raw string) time.Duration {
	if raw == "" {
		return 15 * time.Minute
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 15 * time.Minute
	}
	switch {
	case d <= 5*time.Minute:
		return 5 * time.Minute
	case d <= 15*time.Minute:
		return 15 * time.Minute
	case d <= time.Hour:
		return time.Hour
	case d <= 6*time.Hour:
		return 6 * time.Hour
	default:
		return archMaxSince
	}
}

// etagMatches implements RFC 9110 Section 13.1.2 / 8.8.3.2 weak comparison for
// If-None-Match headers (supports "*", comma-separated lists, and W/ prefixes).
func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, raw := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(raw)
		if cand == "*" {
			return true
		}
		if strings.TrimPrefix(cand, "W/") == target {
			return true
		}
	}
	return false
}

func (s *Server) writeArchitectureJSON(w http.ResponseWriter, r *http.Request, graph *architecture.Graph, etag string, cachedJSON []byte) {
	if etag == "" {
		etag = archsvc.ComputeETag(graph)
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Add("Vary", "X-Radar-Connection, Authorization, Cookie")
	if etag != "" {
		w.Header().Set("ETag", etag)
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if len(cachedJSON) > 0 {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cachedJSON)
		return
	}
	if graph != nil && len(graph.DomainEdges) > 0 {
		restGraph := *graph
		restGraph.DomainEdges = nil
		s.writeJSON(w, &restGraph)
		return
	}
	s.writeJSON(w, graph)
}
