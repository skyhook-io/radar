package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/rbac"
	"github.com/skyhook-io/radar/pkg/topology"
)

// archGraphMemo caches recently built graphs for 5s keyed by connection + scope
// + authorization posture so N open browser tabs don't each trigger N flow queries
// or re-marshal large cluster payloads.
type archMemoEntry struct {
	graph     *architecture.Graph
	etag      string
	jsonBytes []byte
	expiresAt time.Time
}

type archInflightCall struct {
	done      chan struct{}
	graph     *architecture.Graph
	etag      string
	jsonBytes []byte
	err       error
}

var (
	archMemoMu   sync.Mutex
	archMemoData = map[string]archMemoEntry{}
	archInflight = map[string]*archInflightCall{}
)

const (
	archMemoTTL      = 5 * time.Second
	archMaxSince     = 24 * time.Hour
	archMaxMemoItems = 32
)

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

	// Only use RBAC index when the caller is authorized to read cluster RBAC;
	// prevents leaking protected ClusterRole names or operator signals to restricted users.
	var rbacIdx *rbac.Index
	canReadRBAC := s.canRead(r, "rbac.authorization.k8s.io", "clusterrolebindings", "", "list") &&
		s.canRead(r, "rbac.authorization.k8s.io", "clusterroles", "", "list")
	if canReadRBAC {
		rbacIdx = s.buildRBACIndex(r.Context(), cache)
	}

	var sigOpts archSignalOpts
	rawSignals := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("signals")))
	if rawSignals == "1" || rawSignals == "true" {
		effectiveNS, blockedReason := resolveArchitectureNamespaces(conn, namespaces)
		if blockedReason == "" {
			podsClusterWide, podsNS := s.archPodReadScope(r, effectiveNS)
			npClusterWide, npNS := s.dashboardPolicyReadScope(r, effectiveNS, "networking.k8s.io", "networkpolicies")
			sigOpts = archSignalOpts{
				enabled:           true,
				podsClusterWide:   podsClusterWide,
				podsNamespaces:    podsNS,
				netPolClusterWide: npClusterWide,
				netPolNamespaces:  npNS,
				changeAllow:       s.recentChangeReadFilter(r.Context()),
				changeViewer:      s.recentChangeViewer(r.Context()),
				reqCtx:            r.Context(),
			}
		}
	}

	graph, etag, jsonBytes, err := buildArchitectureGraphEncoded(r.Context(), conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, sigOpts)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.writeArchitectureJSON(w, r, graph, etag, jsonBytes)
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

// computeArchitectureETag hashes the architecture graph ignoring GeneratedAt so
// identical cluster snapshots across 30s polls produce the same weak ETag and
// return 304 Not Modified (0 wire bytes) when nothing changed.
func computeArchitectureETag(graph *architecture.Graph) string {
	if graph == nil {
		return ""
	}
	hashable := *graph
	hashable.GeneratedAt = time.Time{}
	h := sha256.New()
	if err := jsonv2.MarshalWrite(h, &hashable, json.DefaultOptionsV1()); err != nil {
		return ""
	}
	return fmt.Sprintf(`W/"arch-%x"`, h.Sum(nil)[:12])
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
		etag = computeArchitectureETag(graph)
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
	s.writeJSON(w, graph)
}

func resolveArchitectureNamespaces(conn *k8s.Connection, namespaces []string) ([]string, string) {
	if !k8s.ForceNamespaceScope {
		return namespaces, ""
	}
	target := conn.NamespaceScopeTarget()
	switch {
	case target == "":
		return nil, "No accessible namespace under active --namespace-scope"
	case len(namespaces) == 0:
		return []string{target}, ""
	default:
		if !slices.Contains(namespaces, target) {
			return nil, fmt.Sprintf("Requested namespace is outside active --namespace-scope (%s)", target)
		}
		return []string{target}, ""
	}
}

func allNamespacesCovered(requested, authorized []string) bool {
	if len(requested) == 0 {
		return false
	}
	authSet := make(map[string]bool, len(authorized))
	for _, ns := range authorized {
		authSet[ns] = true
	}
	for _, ns := range requested {
		if !authSet[ns] {
			return false
		}
	}
	return true
}

// BuildArchitectureGraph builds the business-architecture Graph for a connection
// and namespace scope. Reused by both GET /api/architecture and MCP get_topology(view="architecture").
// When canReadRBAC is true and rbacIdx is nil, an RBAC index is built directly from cache.
func BuildArchitectureGraph(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
) (*architecture.Graph, error) {
	return buildArchitectureGraph(ctx, conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, archSignalOpts{})
}

func buildArchitectureGraph(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
	sigOpts archSignalOpts,
) (*architecture.Graph, error) {
	g, _, _, err := buildArchitectureGraphEncoded(ctx, conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, sigOpts)
	return g, err
}

func buildArchitectureGraphEncoded(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
	sigOpts archSignalOpts,
) (*architecture.Graph, string, []byte, error) {
	if conn == nil {
		return nil, "", nil, fmt.Errorf("no cluster connection")
	}
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, "", nil, fmt.Errorf("resource cache not ready")
	}
	if since <= 0 {
		since = 15 * time.Minute
	} else if since > archMaxSince {
		since = archMaxSince
	}

	// Enforce --namespace-scope pin uniformly across both REST and MCP callers.
	effectiveNS, blockedReason := resolveArchitectureNamespaces(conn, namespaces)
	if blockedReason != "" {
		return architecture.Build(architecture.Snapshot{
			ServicesUnavailable:  true,
			WorkloadsUnavailable: true,
			PartialReasons:       []string{blockedReason},
		}), "", nil, nil
	}
	namespaces = effectiveNS

	// Always build/serve the base Structure graph through the short per-connection
	// memo + singleflight cache so concurrent tabs and ?signals=1 polls never repeat
	// CRD lists or Hubble/Prometheus flow queries. Per-user lens signals are overlaid
	// onto a shallow copy of the cached graph after return, preserving strict RBAC isolation.
	baseGraph, baseETag, baseJSON, err := buildBaseArchitectureGraph(ctx, conn, cache, namespaces, includeTraffic, since, rbacIdx, canReadRBAC)
	if err != nil || baseGraph == nil || !sigOpts.enabled {
		return baseGraph, baseETag, baseJSON, err
	}
	return overlayArchitectureSignals(ctx, conn, cache, baseGraph, namespaces, sigOpts), "", nil, nil
}

// buildBaseArchitectureGraph builds and memoizes the shared Structure graph.
// Invariant: NO per-caller authorization or user-scoped reads may run inside this
// function (beyond the explicit namespaces scope and canReadRBAC flag in memoKey);
// all per-user RBAC-gated data belongs in overlayArchitectureSignals on a shallow copy.
func buildBaseArchitectureGraph(
	ctx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
) (*architecture.Graph, string, []byte, error) {
	sortedNS := append([]string(nil), namespaces...)
	sort.Strings(sortedNS)
	memoKey := fmt.Sprintf("%s#%d|%p|%s|%t|%s|%t", conn.ID(), conn.ClientGeneration(), cache, strings.Join(sortedNS, ","), includeTraffic, since.String(), canReadRBAC)
	now := time.Now()
	archMemoMu.Lock()
	if ent, ok := archMemoData[memoKey]; ok && now.Before(ent.expiresAt) {
		archMemoMu.Unlock()
		return ent.graph, ent.etag, ent.jsonBytes, nil
	}
	if inflight, waiting := archInflight[memoKey]; waiting {
		archMemoMu.Unlock()
		select {
		case <-inflight.done:
			return inflight.graph, inflight.etag, inflight.jsonBytes, inflight.err
		case <-ctx.Done():
			return nil, "", nil, ctx.Err()
		}
	}
	call := &archInflightCall{done: make(chan struct{})}
	archInflight[memoKey] = call
	archMemoMu.Unlock()

	// Detach shared singleflight builds from the leader's request cancellation so a
	// disconnected first caller cannot poison waiters.
	buildCtx, buildCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer buildCancel()

	var (
		builtGraph *architecture.Graph
		builtETag  string
		builtJSON  []byte
		builtErr   error
	)
	defer func() {
		call.graph = builtGraph
		call.etag = builtETag
		call.jsonBytes = builtJSON
		call.err = builtErr
		archMemoMu.Lock()
		delete(archInflight, memoKey)
		if builtErr == nil && builtGraph != nil &&
			(builtGraph.Coverage == nil || builtGraph.Coverage.TrafficStatus != "error") {
			if len(archMemoData) >= archMaxMemoItems {
				t := time.Now()
				for k, v := range archMemoData {
					if t.After(v.expiresAt) {
						delete(archMemoData, k)
					}
				}
				// Evict the soonest-expiring entry instead of wiping the entire cache.
				if len(archMemoData) >= archMaxMemoItems {
					var oldestKey string
					var oldestExp time.Time
					for k, v := range archMemoData {
						if oldestKey == "" || v.expiresAt.Before(oldestExp) {
							oldestKey = k
							oldestExp = v.expiresAt
						}
					}
					if oldestKey != "" {
						delete(archMemoData, oldestKey)
					}
				}
			}
			archMemoData[memoKey] = archMemoEntry{
				graph:     builtGraph,
				etag:      builtETag,
				jsonBytes: builtJSON,
				expiresAt: time.Now().Add(archMemoTTL),
			}
		}
		archMemoMu.Unlock()
		close(call.done)
	}()

	if canReadRBAC && rbacIdx == nil {
		roleLister := cache.Roles()
		crLister := cache.ClusterRoles()
		rbLister := cache.RoleBindings()
		crbLister := cache.ClusterRoleBindings()
		if roleLister != nil && crLister != nil && rbLister != nil && crbLister != nil {
			roles, _ := roleLister.List(labels.Everything())
			crs, _ := crLister.List(labels.Everything())
			rbs, _ := rbLister.List(labels.Everything())
			crbs, _ := crbLister.List(labels.Everything())
			rbacIdx = rbac.BuildIndex(roles, crs, rbs, crbs)
		}
	}
	if !canReadRBAC {
		rbacIdx = nil
	}

	allowedNS := namespaceLookup(namespaces)

	svcComplete := cache.AssessKindRead("services", namespaces).Complete && cache.Services() != nil
	wlComplete := cache.AssessKindRead("deployments", namespaces).Complete && cache.Deployments() != nil &&
		cache.AssessKindRead("statefulsets", namespaces).Complete && cache.StatefulSets() != nil &&
		cache.AssessKindRead("daemonsets", namespaces).Complete && cache.DaemonSets() != nil &&
		cache.AssessKindRead("cronjobs", namespaces).Complete && cache.CronJobs() != nil &&
		cache.AssessKindRead("jobs", namespaces).Complete && cache.Jobs() != nil
	podsComplete := cache.AssessKindRead("pods", namespaces).Complete && cache.Pods() != nil
	cmComplete := cache.AssessKindRead("configmaps", namespaces).Complete && cache.ConfigMaps() != nil
	var partialReasons []string
	if !svcComplete {
		partialReasons = append(partialReasons, "Services list is incomplete or restricted — broken-route checks paused")
	}
	if !wlComplete {
		partialReasons = append(partialReasons, "Workloads list is incomplete or restricted — readiness checks paused")
	}
	if !cmComplete {
		partialReasons = append(partialReasons, "ConfigMaps still syncing or restricted — some inferred config links may be omitted")
	}

	// Pre-index ready Pods by namespace so Services can carry verified ready-endpoint
	// counts (covering Argo Rollouts, standalone Pods, StrimziPodSets, and scaled-to-zero workloads).
	var readyPodsByNS map[string][]*corev1.Pod
	if podsComplete {
		if pods, err := cache.Pods().List(labels.Everything()); err == nil {
			readyPodsByNS = make(map[string][]*corev1.Pod)
			for _, p := range pods {
				if !nsAllowed(allowedNS, p.Namespace) || p.DeletionTimestamp != nil {
					continue
				}
				if p.Status.Phase == corev1.PodRunning && isPodReady(p) {
					readyPodsByNS[p.Namespace] = append(readyPodsByNS[p.Namespace], p)
				}
			}
		}
	}

	snap := architecture.Snapshot{
		ConfigMaps:           make(map[string]map[string]string),
		ScopedNamespaces:     allowedNS,
		ServicesUnavailable:  !svcComplete,
		WorkloadsUnavailable: !wlComplete,
		PartialReasons:       partialReasons,
	}

	// Build HPA lookup set: "ns/Kind/name" -> true
	hpaTargets := make(map[string]bool)
	if hpaLister := cache.HorizontalPodAutoscalers(); hpaLister != nil {
		if hpas, err := hpaLister.List(labels.Everything()); err == nil {
			for _, h := range hpas {
				if !nsAllowed(allowedNS, h.Namespace) {
					continue
				}
				ref := h.Spec.ScaleTargetRef
				hpaTargets[h.Namespace+"/"+ref.Kind+"/"+ref.Name] = true
			}
		}
	}

	// Collect Services.
	if svcLister := cache.Services(); svcLister != nil {
		if svcs, err := svcLister.List(labels.Everything()); err == nil {
			for _, svc := range svcs {
				if !nsAllowed(allowedNS, svc.Namespace) {
					continue
				}
				ports := make([]architecture.ServicePortInput, 0, len(svc.Spec.Ports))
				for _, p := range svc.Spec.Ports {
					ports = append(ports, architecture.ServicePortInput{
						Name:       p.Name,
						Port:       int(p.Port),
						TargetPort: p.TargetPort.IntValue(),
						Protocol:   string(p.Protocol),
					})
				}
				var readyEndpoints *int
				if readyPodsByNS != nil && len(svc.Spec.Selector) > 0 && svc.Spec.Type != corev1.ServiceTypeExternalName {
					cnt := countMatchingReadyPods(svc.Spec.Selector, readyPodsByNS[svc.Namespace])
					readyEndpoints = &cnt
				}
				snap.Services = append(snap.Services, architecture.ServiceInput{
					Namespace:      svc.Namespace,
					Name:           svc.Name,
					Type:           string(svc.Spec.Type),
					ExternalName:   svc.Spec.ExternalName,
					Ports:          ports,
					Selector:       svc.Spec.Selector,
					Labels:         svc.Labels,
					ReadyEndpoints: readyEndpoints,
				})
			}
		}
	}

	// Collect Ingresses.
	if ingLister := cache.Ingresses(); ingLister != nil {
		if ings, err := ingLister.List(labels.Everything()); err == nil {
			for _, ing := range ings {
				if !nsAllowed(allowedNS, ing.Namespace) {
					continue
				}
				var hosts []string
				hostSeen := map[string]bool{}
				var targets []architecture.EntryTarget
				for _, rule := range ing.Spec.Rules {
					if rule.Host != "" && !hostSeen[rule.Host] {
						hostSeen[rule.Host] = true
						hosts = append(hosts, rule.Host)
					}
					if rule.HTTP == nil {
						continue
					}
					for _, p := range rule.HTTP.Paths {
						if p.Backend.Service == nil {
							continue
						}
						targets = append(targets, architecture.EntryTarget{
							ServiceNamespace: ing.Namespace,
							ServiceName:      p.Backend.Service.Name,
							Port:             int(p.Backend.Service.Port.Number),
							Path:             p.Path,
						})
					}
				}
				if ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil {
					targets = append(targets, architecture.EntryTarget{
						ServiceNamespace: ing.Namespace,
						ServiceName:      ing.Spec.DefaultBackend.Service.Name,
						Port:             int(ing.Spec.DefaultBackend.Service.Port.Number),
					})
				}
				if len(targets) > 0 {
					snap.Entries = append(snap.Entries, architecture.EntryInput{
						Group:     "networking.k8s.io",
						Kind:      "Ingress",
						Namespace: ing.Namespace,
						Name:      ing.Name,
						Hosts:     hosts,
						Targets:   targets,
						Labels:    ing.Labels,
					})
				}
			}
		}
	}

	// Collect Gateway API routes, Istio VirtualServices, Traefik IngressRoutes, Contour HTTPProxies & Knative Services.
	collectDynamicEntries(buildCtx, cache, allowedNS, &snap)

	// Collect Operator Data CRs (CloudNativePG Cluster, Strimzi Kafka, Altinity ClickHouse).
	collectOperatorDataCRs(buildCtx, cache, allowedNS, &snap)

	// Build memoized RBAC index checker (best-effort; nil if RBAC informers aren't readable)
	// to detect custom cluster-wide operators/controllers regardless of namespace or image.
	saOpCheck := newSAOperatorChecker(rbacIdx)

	// Collect Deployments.
	if depLister := cache.Deployments(); depLister != nil {
		if deps, err := depLister.List(labels.Everything()); err == nil {
			for _, d := range deps {
				if !nsAllowed(allowedNS, d.Namespace) {
					continue
				}
				desired := int32(1)
				if d.Spec.Replicas != nil {
					desired = *d.Spec.Replicas
				}
				snap.Workloads = append(snap.Workloads, buildWorkloadInput(
					"Deployment", d, d.Spec.Template.Spec, d.Spec.Template.Labels,
					int(d.Status.ReadyReplicas), int(desired), deploymentHealthStatus(d),
					hpaTargets[d.Namespace+"/Deployment/"+d.Name], saOpCheck,
				))
			}
		}
	}

	// Collect StatefulSets.
	if stsLister := cache.StatefulSets(); stsLister != nil {
		if stss, err := stsLister.List(labels.Everything()); err == nil {
			for _, st := range stss {
				if !nsAllowed(allowedNS, st.Namespace) {
					continue
				}
				desired := int32(1)
				if st.Spec.Replicas != nil {
					desired = *st.Spec.Replicas
				}
				wl := buildWorkloadInput(
					"StatefulSet", st, st.Spec.Template.Spec, st.Spec.Template.Labels,
					int(st.Status.ReadyReplicas), int(desired), statefulSetHealthStatus(st),
					hpaTargets[st.Namespace+"/StatefulSet/"+st.Name], saOpCheck,
				)
				if len(st.Spec.VolumeClaimTemplates) > 0 {
					wl.HasPVC = true
				}
				snap.Workloads = append(snap.Workloads, wl)
			}
		}
	}

	// Collect DaemonSets.
	if dsLister := cache.DaemonSets(); dsLister != nil {
		if dss, err := dsLister.List(labels.Everything()); err == nil {
			for _, ds := range dss {
				if !nsAllowed(allowedNS, ds.Namespace) {
					continue
				}
				snap.Workloads = append(snap.Workloads, buildWorkloadInput(
					"DaemonSet", ds, ds.Spec.Template.Spec, ds.Spec.Template.Labels,
					int(ds.Status.NumberReady), int(ds.Status.DesiredNumberScheduled), daemonSetHealthStatus(ds),
					false, saOpCheck,
				))
			}
		}
	}

	// Collect CronJobs.
	if cjLister := cache.CronJobs(); cjLister != nil {
		if cjs, err := cjLister.List(labels.Everything()); err == nil {
			for _, cj := range cjs {
				if !nsAllowed(allowedNS, cj.Namespace) {
					continue
				}
				status := "healthy"
				if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
					status = "neutral"
				}
				snap.Workloads = append(snap.Workloads, buildWorkloadInput(
					"CronJob", cj, cj.Spec.JobTemplate.Spec.Template.Spec, cj.Spec.JobTemplate.Spec.Template.Labels,
					len(cj.Status.Active), 0, status, false, saOpCheck,
				))
			}
		}
	}

	// Collect standalone Jobs (not owned by a CronJob, and not completed old jobs cluttering the diagram).
	if jobLister := cache.Jobs(); jobLister != nil {
		if jobs, err := jobLister.List(labels.Everything()); err == nil {
			for _, j := range jobs {
				if !nsAllowed(allowedNS, j.Namespace) || hasControllerOwnerKind(j, "CronJob") || hasControllerOwnerKind(j, "JobSet") {
					continue
				}
				// Skip long-completed standalone one-shot jobs (>24h old) unless failed.
				if j.Status.Succeeded > 0 && j.Status.Active == 0 && j.Status.CompletionTime != nil && time.Since(j.Status.CompletionTime.Time) > 24*time.Hour {
					continue
				}
				snap.Workloads = append(snap.Workloads, buildWorkloadInput(
					"Job", j, j.Spec.Template.Spec, j.Spec.Template.Labels,
					int(j.Status.Succeeded), 1, jobHealthStatus(j), false, saOpCheck,
				))
			}
		}
	}

	// Collect Argo Rollouts (argoproj.io) so Rollout-backed services appear cleanly
	// as first-class workloads instead of falling through to unmatched Service targets.
	collectArgoRollouts(buildCtx, cache, allowedNS, hpaTargets, saOpCheck, &snap)

	// Collect KEDA ScaledObjects (keda.sh), Istio ServiceEntries (networking.istio.io),
	// Knative Eventing Brokers/Triggers/SinkBindings, and ExternalSecret declared key names
	// strictly within the caller's authorized namespace scope (zero Secret values read).
	collectKEDAScaledObjects(buildCtx, cache, allowedNS, &snap)
	collectIstioServiceEntries(buildCtx, cache, allowedNS, &snap)
	collectKnativeEventing(buildCtx, cache, allowedNS, &snap)
	collectExternalSecretKeys(buildCtx, cache, allowedNS, &snap)

	// Resolve ONLY ConfigMaps actually referenced by collected workloads (Secrets are NEVER read).
	// Avoids iterating thousands of unrelated Helm/operator ConfigMaps on large clusters.
	if cmLister := cache.ConfigMaps(); cmLister != nil {
		for _, w := range snap.Workloads {
			loadCM := func(name string) {
				if name == "" {
					return
				}
				key := w.Namespace + "/" + name
				if _, seen := snap.ConfigMaps[key]; seen {
					return
				}
				if cm, err := cmLister.ConfigMaps(w.Namespace).Get(name); err == nil && cm != nil && len(cm.Data) > 0 {
					snap.ConfigMaps[key] = cm.Data
				} else {
					snap.ConfigMaps[key] = nil
				}
			}
			for _, c := range w.Containers {
				for _, e := range c.Env {
					if e.ConfigMapRef != "" {
						loadCM(e.ConfigMapRef)
					}
				}
				for _, ef := range c.EnvFromConfigMaps {
					loadCM(ef.Name)
				}
			}
			for _, name := range w.MountedConfigMaps {
				loadCM(name)
			}
		}
	}

	// Opportunistically enrich with observed live traffic if a source is already
	// connected on the cluster (strict short timeout so clusters without traffic stay fast).
	if includeTraffic {
		enrichSnapshotWithTraffic(buildCtx, conn, allowedNS, namespaces, since, &snap)
	}

	builtGraph = architecture.Build(snap)
	if builtGraph != nil {
		builtETag = computeArchitectureETag(builtGraph)
		if raw, merr := jsonv2.Marshal(builtGraph, json.DefaultOptionsV1()); merr == nil {
			builtJSON = raw
		}
	}
	return builtGraph, builtETag, builtJSON, nil
}

func buildWorkloadInput(
	kind string,
	obj metav1.Object,
	podSpec corev1.PodSpec,
	podLabels map[string]string,
	ready, desired int,
	status string,
	hasHPA bool,
	saOpCheck *saOperatorChecker,
) architecture.WorkloadInput {
	managedBy, mKind, mName := extractManagedBy(obj)
	var ownerKind, ownerGroup, ownerName string
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller {
			ownerKind = ref.Kind
			ownerName = ref.Name
			if idx := strings.Index(ref.APIVersion, "/"); idx > 0 {
				ownerGroup = ref.APIVersion[:idx]
			}
			break
		}
	}
	var pullSecrets []string
	for _, ps := range podSpec.ImagePullSecrets {
		if ps.Name != "" {
			pullSecrets = append(pullSecrets, ps.Name)
		}
	}
	hasPVC := false
	var mountedCMs []string
	seenCM := map[string]bool{}
	addMountedCM := func(name string) {
		if name != "" && !seenCM[name] {
			seenCM[name] = true
			mountedCMs = append(mountedCMs, name)
		}
	}
	for _, v := range podSpec.Volumes {
		if v.PersistentVolumeClaim != nil {
			hasPVC = true
		}
		if v.ConfigMap != nil {
			addMountedCM(v.ConfigMap.Name)
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if src.ConfigMap != nil {
					addMountedCM(src.ConfigMap.Name)
				}
			}
		}
	}

	hasOpRBAC, opRole := saOpCheck.check(obj.GetNamespace(), podSpec.ServiceAccountName)

	containers := make([]architecture.ContainerInput, 0, len(podSpec.Containers)+len(podSpec.InitContainers))
	for _, c := range podSpec.InitContainers {
		isNativeSidecar := c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		ci := convertContainer(c, isNativeSidecar)
		ci.IsInit = !isNativeSidecar
		containers = append(containers, ci)
	}
	for _, c := range podSpec.Containers {
		containers = append(containers, convertContainer(c, false))
	}

	lbls := obj.GetLabels()
	anns := obj.GetAnnotations()
	return architecture.WorkloadInput{
		Kind:                   kind,
		Namespace:              obj.GetNamespace(),
		Name:                   obj.GetName(),
		Labels:                 lbls,
		Annotations:            anns,
		PodLabels:              podLabels,
		OwnerKind:              ownerKind,
		OwnerGroup:             ownerGroup,
		OwnerName:              ownerName,
		ReadyReplicas:          ready,
		DesiredReplicas:        desired,
		Status:                 status,
		Containers:             containers,
		ImagePullSecrets:       pullSecrets,
		HasPVC:                 hasPVC,
		HasHPA:                 hasHPA,
		ManagedBy:              managedBy,
		ManagedByKind:          mKind,
		ManagedByName:          mName,
		HelmChart:              lbls["helm.sh/chart"],
		HelmRelease:            anns["meta.helm.sh/release-name"],
		MountedConfigMaps:      mountedCMs,
		HasClusterOperatorRBAC: hasOpRBAC,
		ClusterOperatorRole:    opRole,
	}
}

type saOpResult struct {
	isOperator bool
	roleName   string
}

type saOperatorChecker struct {
	idx   *rbac.Index
	cache map[string]saOpResult
}

func newSAOperatorChecker(idx *rbac.Index) *saOperatorChecker {
	if idx == nil {
		return nil
	}
	return &saOperatorChecker{idx: idx, cache: map[string]saOpResult{}}
}

var operatorResources = map[string]bool{
	"*":                               true,
	"customresourcedefinitions":       true,
	"nodes":                           true,
	"validatingwebhookconfigurations": true,
	"mutatingwebhookconfigurations":   true,
	"clusterroles":                    true,
	"clusterrolebindings":             true,
	"ingresses":                       true,
	"gateways":                        true,
	"networkpolicies":                 true,
	"persistentvolumes":               true,
	"storageclasses":                  true,
	"deployments":                     true,
	"statefulsets":                    true,
	"daemonsets":                      true,
	"replicasets":                     true,
}

var operatorVerbs = map[string]bool{
	"*": true, "watch": true, "create": true, "update": true, "patch": true, "delete": true,
}

func (c *saOperatorChecker) check(namespace, saName string) (bool, string) {
	if c == nil || namespace == "" {
		return false, ""
	}
	if saName == "" {
		saName = "default"
	}
	key := namespace + "/" + saName
	if res, ok := c.cache[key]; ok {
		return res.isOperator, res.roleName
	}
	eff := c.idx.EffectiveRules(rbac.Subject{Kind: "ServiceAccount", Namespace: namespace, Name: saName})
	var res saOpResult
	for _, b := range eff.ViaBindings {
		// Only direct ClusterRoleBindings (ScopeNamespace == "") — ignore implicit group defaults
		// like system:authenticated or namespace-scoped RoleBindings that apps use for leader election.
		if b.ScopeNamespace != "" || b.InheritedFromGroup != "" {
			continue
		}
		for _, rule := range b.Rules {
			hasVerb := false
			for _, v := range rule.Verbs {
				if operatorVerbs[strings.ToLower(v)] {
					hasVerb = true
					break
				}
			}
			if !hasVerb {
				continue
			}
			for _, r := range rule.Resources {
				if operatorResources[strings.ToLower(r)] {
					res = saOpResult{isOperator: true, roleName: b.Role.Name}
					break
				}
			}
			if res.isOperator {
				break
			}
		}
		if res.isOperator {
			break
		}
	}
	c.cache[key] = res
	return res.isOperator, res.roleName
}

func convertContainer(c corev1.Container, isSidecar bool) architecture.ContainerInput {
	ports := make([]int, 0, len(c.Ports))
	for _, p := range c.Ports {
		if p.ContainerPort > 0 {
			ports = append(ports, int(p.ContainerPort))
		}
	}
	envs := make([]architecture.EnvInput, 0, len(c.Env))
	for _, e := range c.Env {
		ei := architecture.EnvInput{Name: e.Name, Value: e.Value}
		if e.ValueFrom != nil {
			if e.ValueFrom.ConfigMapKeyRef != nil {
				ei.ConfigMapRef = e.ValueFrom.ConfigMapKeyRef.Name
				ei.ConfigMapKey = e.ValueFrom.ConfigMapKeyRef.Key
			}
			if e.ValueFrom.SecretKeyRef != nil {
				ei.SecretRef = e.ValueFrom.SecretKeyRef.Name
				ei.SecretKey = e.ValueFrom.SecretKeyRef.Key
			}
		}
		envs = append(envs, ei)
	}
	var envCMs, envSecs []architecture.EnvFromRef
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil && ef.ConfigMapRef.Name != "" {
			envCMs = append(envCMs, architecture.EnvFromRef{
				Name:   ef.ConfigMapRef.Name,
				Prefix: ef.Prefix,
			})
		}
		if ef.SecretRef != nil && ef.SecretRef.Name != "" {
			envSecs = append(envSecs, architecture.EnvFromRef{
				Name:   ef.SecretRef.Name,
				Prefix: ef.Prefix,
			})
		}
	}
	return architecture.ContainerInput{
		Name:              c.Name,
		Image:             c.Image,
		IsSidecar:         isSidecar,
		Ports:             ports,
		Env:               envs,
		EnvFromConfigMaps: envCMs,
		EnvFromSecrets:    envSecs,
		Command:           c.Command,
		Args:              c.Args,
	}
}

func extractManagedBy(obj metav1.Object) (formatted, kind, name string) {
	ref := topology.ManagedByFromMeta(obj)
	if ref == nil {
		return "", "", ""
	}
	switch {
	case ref.Group == "argoproj.io":
		return fmt.Sprintf("ArgoCD/%s", ref.Name), "ArgoCD", ref.Name
	case strings.Contains(ref.Group, "fluxcd.io"):
		return fmt.Sprintf("Flux/%s", ref.Name), "Flux", ref.Name
	case ref.Kind == "HelmRelease" && ref.Group == "":
		return fmt.Sprintf("Helm/%s", ref.Name), "Helm", ref.Name
	default:
		return fmt.Sprintf("%s/%s", ref.Kind, ref.Name), ref.Kind, ref.Name
	}
}

func nsAllowed(allowed map[string]bool, ns string) bool {
	if allowed == nil {
		return true
	}
	return allowed[ns]
}

func hasControllerOwnerKind(obj metav1.Object, kind string) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller && ref.Kind == kind {
			return true
		}
	}
	return false
}

func deploymentHealthStatus(d *appsv1.Deployment) string {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	if desired == 0 {
		return "neutral"
	}
	if d.Status.ReadyReplicas >= desired {
		return "healthy"
	}
	if d.Status.ReadyReplicas == 0 {
		return "unhealthy"
	}
	return "degraded"
}

func statefulSetHealthStatus(s *appsv1.StatefulSet) string {
	desired := int32(1)
	if s.Spec.Replicas != nil {
		desired = *s.Spec.Replicas
	}
	if desired == 0 {
		return "neutral"
	}
	if s.Status.ReadyReplicas >= desired {
		return "healthy"
	}
	if s.Status.ReadyReplicas == 0 {
		return "unhealthy"
	}
	return "degraded"
}

func daemonSetHealthStatus(d *appsv1.DaemonSet) string {
	if d.Status.DesiredNumberScheduled == 0 {
		return "neutral"
	}
	if d.Status.NumberReady >= d.Status.DesiredNumberScheduled {
		return "healthy"
	}
	if d.Status.NumberReady == 0 {
		return "unhealthy"
	}
	return "degraded"
}

func jobHealthStatus(j *batchv1.Job) string {
	if j.Status.Failed > 0 && j.Status.Succeeded == 0 {
		return "unhealthy"
	}
	if j.Status.Succeeded > 0 || j.Status.Active > 0 {
		return "healthy"
	}
	return "degraded"
}
