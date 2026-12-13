package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/traffic"
	"github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/netpol"
	"github.com/skyhook-io/radar/pkg/rbac"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// archGraphMemo caches recently built graphs for 5s keyed by connection + scope
// + authorization posture so N open browser tabs don't each trigger N flow queries.
type archMemoEntry struct {
	graph     *architecture.Graph
	expiresAt time.Time
}

type archInflightCall struct {
	done  chan struct{}
	graph *architecture.Graph
	err   error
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
func (s *Server) handleArchitecture(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		g := architecture.Build(architecture.Snapshot{
			PartialReasons: []string{"No accessible namespaces for your current account"},
		})
		s.writeJSON(w, g)
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not ready")
		return
	}

	includeTraffic := r.URL.Query().Get("includeTraffic") != "false"
	since := 15 * time.Minute
	if raw := r.URL.Query().Get("since"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			if d > archMaxSince {
				d = archMaxSince
			}
			since = d
		}
	}

	// Only use RBAC index when the caller is authorized to read cluster RBAC;
	// prevents leaking protected ClusterRole names or operator signals to restricted users.
	var rbacIdx *rbac.Index
	canReadRBAC := s.canRead(r, "rbac.authorization.k8s.io", "clusterrolebindings", "", "list") &&
		s.canRead(r, "rbac.authorization.k8s.io", "clusterroles", "", "list")
	if canReadRBAC {
		rbacIdx = s.buildRBACIndex(r.Context(), cache)
	}

	var sigOpts archSignalOpts
	if r.URL.Query().Get("signals") == "1" {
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

	graph, err := buildArchitectureGraph(r.Context(), conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, sigOpts)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.writeJSON(w, graph)
}

type archSignalOpts struct {
	enabled           bool
	podsClusterWide   bool
	podsNamespaces    []string
	netPolClusterWide bool
	netPolNamespaces  []string
	changeAllow       func(issuesapi.RecentChange) bool
	changeViewer      meaningfulchanges.Viewer
	reqCtx            context.Context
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
	if conn == nil {
		return nil, fmt.Errorf("no cluster connection")
	}
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, fmt.Errorf("resource cache not ready")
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
			PartialReasons: []string{blockedReason},
		}), nil
	}
	namespaces = effectiveNS

	// Always build/serve the base Structure graph through the short per-connection
	// memo + singleflight cache so concurrent tabs and ?signals=1 polls never repeat
	// CRD lists or Hubble/Prometheus flow queries. Per-user lens signals are overlaid
	// onto a shallow copy of the cached graph after return, preserving strict RBAC isolation.
	baseGraph, err := buildBaseArchitectureGraph(ctx, conn, cache, namespaces, includeTraffic, since, rbacIdx, canReadRBAC)
	if err != nil || baseGraph == nil || !sigOpts.enabled {
		return baseGraph, err
	}
	return overlayArchitectureSignals(ctx, conn, cache, baseGraph, namespaces, sigOpts), nil
}

func buildBaseArchitectureGraph(
	ctx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
) (*architecture.Graph, error) {
	sortedNS := append([]string(nil), namespaces...)
	sort.Strings(sortedNS)
	memoKey := fmt.Sprintf("%p|%s|%t|%s|%t", conn, strings.Join(sortedNS, ","), includeTraffic, since.String(), canReadRBAC)
	now := time.Now()
	archMemoMu.Lock()
	if ent, ok := archMemoData[memoKey]; ok && now.Before(ent.expiresAt) {
		archMemoMu.Unlock()
		return ent.graph, nil
	}
	if inflight, waiting := archInflight[memoKey]; waiting {
		archMemoMu.Unlock()
		select {
		case <-inflight.done:
			return inflight.graph, inflight.err
		case <-ctx.Done():
			return nil, ctx.Err()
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
		builtErr   error
	)
	defer func() {
		call.graph = builtGraph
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
				if len(archMemoData) >= archMaxMemoItems {
					archMemoData = map[string]archMemoEntry{}
				}
			}
			archMemoData[memoKey] = archMemoEntry{graph: builtGraph, expiresAt: time.Now().Add(archMemoTTL)}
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
	wlComplete := cache.AssessKindRead("deployments", namespaces).Complete && cache.Deployments() != nil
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

	// Collect KEDA ScaledObjects (keda.sh) and Istio ServiceEntries (networking.istio.io)
	// strictly within the caller's authorized namespace scope.
	collectKEDAScaledObjects(buildCtx, cache, allowedNS, &snap)
	collectIstioServiceEntries(buildCtx, cache, allowedNS, &snap)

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
				for _, name := range c.EnvFromConfigMaps {
					loadCM(name)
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
	return builtGraph, nil
}

func enrichSnapshotWithTraffic(
	parentCtx context.Context,
	conn *k8s.Connection,
	allowedNS map[string]bool,
	namespaces []string,
	since time.Duration,
	snap *architecture.Snapshot,
) {
	manager := connectionruntime.SetFor(conn).Traffic
	if manager == nil {
		snap.TrafficStatus = "not_connected"
		return
	}
	// Read-only guarantee: NEVER trigger cold source detection (which can probe or
	// port-forward Prometheus/Beyla) and NEVER open or replace a relay/Goldmane
	// port-forward from GET /api/architecture or read-only MCP tools. Only consume
	// live flows when an active traffic source is ALREADY selected and connected.
	active, idle := manager.ActiveSourceNameIfIdle()
	if !idle || active == "" {
		snap.TrafficStatus = "not_connected"
		return
	}
	if info := manager.GetConnectionInfoPassive(); info == nil || !info.Connected {
		snap.TrafficSource = active
		snap.TrafficStatus = "not_connected"
		return
	}

	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()

	if since <= 0 {
		since = 15 * time.Minute
	}
	opts := traffic.FlowOptions{
		Since:       since,
		Limit:       2000,
		ExcludeHost: true,
		NoReconnect: true,
	}
	if len(namespaces) == 1 {
		opts.Namespace = namespaces[0]
	} else if len(namespaces) > 1 {
		opts.Namespaces = namespaces
	}

	resp, err := manager.GetFlows(ctx, opts)
	if err != nil || resp == nil {
		snap.TrafficSource = active
		snap.TrafficStatus = "error"
		snap.PartialReasons = append(snap.PartialReasons, fmt.Sprintf("Live traffic query (%s) timed out or failed — showing cluster config only", active))
		return
	}
	snap.TrafficSource = resp.Source
	if snap.TrafficSource == "" {
		snap.TrafficSource = active
	}
	if resp.Warning != "" {
		snap.PartialReasons = append(snap.PartialReasons, fmt.Sprintf("Live traffic (%s): %s", snap.TrafficSource, resp.Warning))
	}

	flows := resolveFlowWorkloads(conn.ResourceCache(), resp.Flows)
	// Before aggregating for Architecture, distinguish Hubble External ("world") flows
	// by their DNS attribution or IP on a local copy so distinct external destinations
	// (e.g. Stripe, Datadog, AWS S3 on :443) do not collapse into one "world" edge.
	localFlows := make([]traffic.Flow, len(flows))
	for i, f := range flows {
		// For External sources (e.g. inbound internet visitors in Hubble labeled "world"),
		// keep "world" intact unless DNS attribution exists so builder.go filters raw
		// visitor client IPs instead of turning each internet visitor into an External node.
		if f.Source.Kind == traffic.EndpointKindExternal && f.Source.DNSName != "" {
			f.Source.Name = f.Source.DNSName
		}
		if f.Destination.Kind == traffic.EndpointKindExternal {
			if f.Destination.DNSName != "" {
				f.Destination.Name = f.Destination.DNSName
			} else if f.Destination.IP != "" && (f.Destination.Name == "" || f.Destination.Name == "world") {
				f.Destination.Name = f.Destination.IP
			}
		}
		localFlows[i] = f
	}
	graphFlows := traffic.GraphFlows(localFlows)
	agg := traffic.AggregateFlows(graphFlows)
	authorizedRawFlows := int64(0)
	for _, a := range agg {
		if allowedNS != nil {
			// Strict RBAC scope: never include flows whose in-cluster endpoint sits
			// in an unauthorized namespace (prevents telemetry fan-out & name leaks).
			if a.Source.Namespace != "" && !allowedNS[a.Source.Namespace] {
				continue
			}
			if a.Destination.Namespace != "" && !allowedNS[a.Destination.Namespace] {
				continue
			}
			if a.Source.Namespace == "" && a.Destination.Namespace == "" {
				continue
			}
		}
		authorizedRawFlows += a.FlowCount
		srcName := a.Source.Name
		if a.Source.DNSName != "" {
			srcName = a.Source.DNSName
		}
		dstName := a.Destination.Name
		if a.Destination.DNSName != "" {
			dstName = a.Destination.DNSName
		}
		snap.Flows = append(snap.Flows, architecture.FlowInput{
			SourceKind:       a.Source.Kind,
			SourceNamespace:  a.Source.Namespace,
			SourceName:       srcName,
			SourceWorkload:   a.Source.Workload,
			SourceIP:         a.Source.IP,
			DestKind:         a.Destination.Kind,
			DestNamespace:    a.Destination.Namespace,
			DestName:         dstName,
			DestWorkload:     a.Destination.Workload,
			DestIP:           a.Destination.IP,
			Protocol:         a.Protocol,
			L7Protocol:       a.L7Protocol,
			Port:             a.Port,
			Connections:      a.Connections,
			FlowCount:        a.FlowCount,
			BytesSent:        a.BytesSent,
			BytesRecv:        a.BytesRecv,
			RequestRate:      a.RequestRate,
			ErrorRate:        a.ErrorRate,
			LatencyP95Ms:     a.LatencyP95Ms,
			DirectionUnknown: a.DirectionUnknown,
			LikelyOverlay:    a.LikelyOverlay,
		})
	}
	// Derive traffic status and truncation strictly from authorized scope so
	// namespace-restricted callers never see cluster-wide activity/volume side channels.
	if len(snap.Flows) > 0 {
		if allowedNS == nil && len(resp.Flows) >= opts.Limit {
			snap.TruncatedFlows = true
			snap.TrafficStatus = "truncated"
		} else if allowedNS != nil && authorizedRawFlows >= int64(opts.Limit) {
			snap.TruncatedFlows = true
			snap.TrafficStatus = "truncated"
		} else {
			snap.TrafficStatus = "active"
		}
	} else if resp.WarningKind == traffic.WarningTransient || (resp.Warning != "" && resp.WarningKind == "") {
		// Transient query/connection warnings returned inside FlowsResponse (empty
		// WarningKind is also transient per pkg/traffic/types.go) should retry rather
		// than caching "none" in the short memo.
		snap.TrafficStatus = "error"
	} else {
		snap.TrafficStatus = "none"
	}
}

var reTraefikHost = regexp.MustCompile(`(?i)Host(?:SNI)?\(\s*` + "`" + `([^` + "`" + `]+)` + "`")

func collectDynamicEntries(ctx context.Context, cache *k8s.ResourceCache, allowedNS map[string]bool, snap *architecture.Snapshot) {
	// 1. Gateway API routes: HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute
	gatewayRouteProto := map[string]string{
		"HTTPRoute": "HTTP",
		"GRPCRoute": "gRPC",
		"TCPRoute":  "TCP",
		"TLSRoute":  "TLS",
		"UDPRoute":  "UDP",
	}
	for _, routeKind := range []string{"HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute"} {
		routes, err := cache.ListDynamicReadOnlyWithGroup(ctx, routeKind, "", "gateway.networking.k8s.io")
		if err != nil {
			noteDynamicReadError(routeKind, err, snap)
			continue
		}
		for _, u := range routes {
			if !nsAllowed(allowedNS, u.GetNamespace()) {
				continue
			}
			var hosts []string
			if raw, ok, _ := unstructured.NestedStringSlice(u.Object, "spec", "hostnames"); ok {
				hosts = raw
			}
			var targets []architecture.EntryTarget
			seenTarget := map[string]bool{}
			for _, ref := range configrefs.GatewayRouteBackendServices(u) {
				if ref.Ref.Name == "" {
					continue
				}
				port := extractGatewayBackendPort(u, ref.Ref.Namespace, ref.Ref.Name)
				k := fmt.Sprintf("%s/%s:%d", ref.Ref.Namespace, ref.Ref.Name, port)
				if seenTarget[k] {
					continue
				}
				seenTarget[k] = true
				targets = append(targets, architecture.EntryTarget{
					ServiceNamespace: ref.Ref.Namespace,
					ServiceName:      ref.Ref.Name,
					Port:             port,
					Protocol:         gatewayRouteProto[routeKind],
				})
			}
			if len(targets) > 0 {
				routeStatus, routeAccepted, routeRejected := extractGatewayRouteStatusAndRejected(u)
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Group:     "gateway.networking.k8s.io",
					Kind:      routeKind,
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    routeStatus,
					Accepted:  routeAccepted,
					Rejected:  routeRejected,
					Labels:    u.GetLabels(),
				})
			}
		}
	}

	// 2. Istio VirtualService — ONLY external gateway-bound ones (never internal "mesh"-only rules).
	if vss, err := cache.ListDynamicReadOnlyWithGroup(ctx, "VirtualService", "", "networking.istio.io"); err == nil {
		for _, u := range vss {
			if !nsAllowed(allowedNS, u.GetNamespace()) {
				continue
			}
			gws, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "gateways")
			hasExternalGW := false
			for _, g := range gws {
				if g != "" && g != "mesh" {
					hasExternalGW = true
					break
				}
			}
			if !hasExternalGW {
				continue
			}
			rawHosts, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "hosts")
			var hosts []string
			for _, h := range rawHosts {
				if h != "" && h != "*" {
					hosts = append(hosts, h)
				}
			}
			var targets []architecture.EntryTarget
			seenTarget := map[string]bool{}
			for _, dest := range configrefs.IstioVirtualServiceDestinations(u, "cluster.local") {
				if dest.Ref.Name == "" {
					continue
				}
				k := dest.Ref.Namespace + "/" + dest.Ref.Name
				if seenTarget[k] {
					continue
				}
				seenTarget[k] = true
				targets = append(targets, architecture.EntryTarget{
					ServiceNamespace: dest.Ref.Namespace,
					ServiceName:      dest.Ref.Name,
				})
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Group:     "networking.istio.io",
					Kind:      "VirtualService",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Labels:    u.GetLabels(),
				})
			}
		}
	}

	// 3. Traefik IngressRoute / IngressRouteTCP / IngressRouteUDP (traefik.io preferred over legacy traefik.containo.us).
	// Also index TraefikService objects so weighted/mirroring routes expand to their backing Services.
	traefikServices := map[string]*unstructured.Unstructured{}
	for _, group := range []string{"traefik.io", "traefik.containo.us"} {
		if tsvcs, err := cache.ListDynamicReadOnlyWithGroup(ctx, "TraefikService", "", group); err == nil {
			for _, ts := range tsvcs {
				if !nsAllowed(allowedNS, ts.GetNamespace()) {
					continue
				}
				k := ts.GetNamespace() + "/" + ts.GetName()
				if _, exists := traefikServices[k]; !exists {
					traefikServices[k] = ts
				}
			}
		}
	}
	traefikRouteProto := map[string]string{
		"IngressRoute":    "HTTP",
		"IngressRouteTCP": "TCP",
		"IngressRouteUDP": "UDP",
	}
	seenTraefik := map[string]bool{}
	for _, group := range []string{"traefik.io", "traefik.containo.us"} {
		for _, routeKind := range []string{"IngressRoute", "IngressRouteTCP", "IngressRouteUDP"} {
			routes, err := cache.ListDynamicReadOnlyWithGroup(ctx, routeKind, "", group)
			if err != nil {
				continue
			}
			for _, u := range routes {
				if !nsAllowed(allowedNS, u.GetNamespace()) {
					continue
				}
				key := routeKind + "/" + u.GetNamespace() + "/" + u.GetName()
				if seenTraefik[key] {
					continue
				}
				seenTraefik[key] = true

				var hosts []string
				hostSeen := map[string]bool{}
				if routeList, ok, _ := unstructured.NestedSlice(u.Object, "spec", "routes"); ok {
					for _, raw := range routeList {
						rm, ok := raw.(map[string]any)
						if !ok {
							continue
						}
						match, _, _ := unstructured.NestedString(rm, "match")
						for _, m := range reTraefikHost.FindAllStringSubmatch(match, -1) {
							h := strings.TrimSpace(m[1])
							if h != "" && h != "*" && !hostSeen[h] {
								hostSeen[h] = true
								hosts = append(hosts, h)
							}
						}
					}
				}
				var targets []architecture.EntryTarget
				seenTarget := map[string]bool{}
				visitedTS := map[string]bool{}
				var expandTraefik func(obj *unstructured.Unstructured, depth int)
				expandTraefik = func(obj *unstructured.Unstructured, depth int) {
					if depth > 4 {
						return
					}
					for _, ref := range configrefs.TraefikBackendReferences(obj) {
						if ref.Ref.Name == "" {
							continue
						}
						if ref.Ref.Kind == "TraefikService" {
							tsKey := ref.Ref.Namespace + "/" + ref.Ref.Name
							if tsObj := traefikServices[tsKey]; tsObj != nil {
								if !visitedTS[tsKey] {
									visitedTS[tsKey] = true
									expandTraefik(tsObj, depth+1)
								}
								continue
							}
						}
						nonSvc := ref.Ref.Kind != "" && ref.Ref.Kind != "Service"
						k := ref.Ref.Kind + "/" + ref.Ref.Namespace + "/" + ref.Ref.Name
						if seenTarget[k] {
							continue
						}
						seenTarget[k] = true
						targets = append(targets, architecture.EntryTarget{
							ServiceNamespace: ref.Ref.Namespace,
							ServiceName:      ref.Ref.Name,
							Protocol:         traefikRouteProto[routeKind],
							NonServiceRef:    nonSvc,
						})
					}
				}
				expandTraefik(u, 0)
				if len(targets) > 0 {
					snap.Entries = append(snap.Entries, architecture.EntryInput{
						Group:     group,
						Kind:      routeKind,
						Namespace: u.GetNamespace(),
						Name:      u.GetName(),
						Hosts:     hosts,
						Targets:   targets,
						Labels:    u.GetLabels(),
					})
				}
			}
		}
	}

	// 4. Contour HTTPProxy (projectcontour.io): emit Public Entries only for root
	// HTTPProxies (those with spec.virtualhost.fqdn) and recursively expand spec.includes
	// delegated child HTTPProxies so cross-namespace routes stay attached to their host.
	if proxies, err := cache.ListDynamicReadOnlyWithGroup(ctx, "HTTPProxy", "", "projectcontour.io"); err == nil {
		proxyByKey := make(map[string]*unstructured.Unstructured, len(proxies))
		for _, u := range proxies {
			if !nsAllowed(allowedNS, u.GetNamespace()) {
				continue
			}
			proxyByKey[u.GetNamespace()+"/"+u.GetName()] = u
		}
		for _, u := range proxies {
			if !nsAllowed(allowedNS, u.GetNamespace()) {
				continue
			}
			fqdn, _, _ := unstructured.NestedString(u.Object, "spec", "virtualhost", "fqdn")
			if fqdn == "" {
				continue
			}
			var targets []architecture.EntryTarget
			seenTarget := map[string]bool{}
			visitedProxy := map[string]bool{u.GetNamespace() + "/" + u.GetName(): true}
			var expandProxy func(obj *unstructured.Unstructured, depth int)
			expandProxy = func(obj *unstructured.Unstructured, depth int) {
				if depth > 6 {
					return
				}
				for _, ref := range configrefs.ContourBackendReferences(obj) {
					if ref.Ref.Name == "" {
						continue
					}
					if ref.Ref.Kind == "HTTPProxy" {
						childKey := ref.Ref.Namespace + "/" + ref.Ref.Name
						if child := proxyByKey[childKey]; child != nil {
							if !visitedProxy[childKey] {
								visitedProxy[childKey] = true
								expandProxy(child, depth+1)
							}
							continue
						}
					}
					nonSvc := ref.Ref.Kind != "" && ref.Ref.Kind != "Service"
					k := ref.Ref.Kind + "/" + ref.Ref.Namespace + "/" + ref.Ref.Name
					if seenTarget[k] {
						continue
					}
					seenTarget[k] = true
					targets = append(targets, architecture.EntryTarget{
						ServiceNamespace: ref.Ref.Namespace,
						ServiceName:      ref.Ref.Name,
						NonServiceRef:    nonSvc,
					})
				}
			}
			expandProxy(u, 0)
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Group:     "projectcontour.io",
					Kind:      "HTTPProxy",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     []string{fqdn},
					Targets:   targets,
					Labels:    u.GetLabels(),
				})
			}
		}
	}

	// 5. Knative Serving (Service + DomainMapping): emit a Public Entry only when externally
	// exposed (not cluster-local, or explicitly mapped by a DomainMapping), pointing to the
	// active revision's private Service so it links cleanly to the underlying revision Deployment.
	if ksvcs, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Service", "", "serving.knative.dev"); err == nil && len(ksvcs) > 0 {
		domainMappings := map[string][]string{}
		if dms, err := cache.ListDynamicReadOnlyWithGroup(ctx, "DomainMapping", "", "serving.knative.dev"); err == nil {
			for _, dm := range dms {
				if !nsAllowed(allowedNS, dm.GetNamespace()) {
					continue
				}
				ref, _, _ := unstructured.NestedMap(dm.Object, "spec", "ref")
				kind, _ := ref["kind"].(string)
				name, _ := ref["name"].(string)
				if (kind != "Service" && kind != "Route") || name == "" {
					continue
				}
				ns, _ := ref["namespace"].(string)
				if ns == "" {
					ns = dm.GetNamespace()
				}
				domainMappings[ns+"/"+name] = append(domainMappings[ns+"/"+name], dm.GetName())
			}
		}
		for _, ksvc := range ksvcs {
			ns := ksvc.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			name := ksvc.GetName()
			mapped := domainMappings[ns+"/"+name]
			isClusterLocal := ksvc.GetLabels()["networking.knative.dev/visibility"] == "cluster-local"
			if isClusterLocal && len(mapped) == 0 {
				continue
			}
			var hosts []string
			hosts = append(hosts, mapped...)
			if statusURL, _, _ := unstructured.NestedString(ksvc.Object, "status", "url"); statusURL != "" {
				if parsed, err := url.Parse(statusURL); err == nil && parsed.Hostname() != "" {
					hosts = append(hosts, parsed.Hostname())
				}
			}
			var targets []architecture.EntryTarget
			seenRev := map[string]bool{}
			if trafficList, ok, _ := unstructured.NestedSlice(ksvc.Object, "status", "traffic"); ok {
				for _, item := range trafficList {
					tm, ok := item.(map[string]any)
					if !ok {
						continue
					}
					rev, _, _ := unstructured.NestedString(tm, "revisionName")
					if rev != "" && !seenRev[rev] {
						seenRev[rev] = true
						targets = append(targets, architecture.EntryTarget{
							ServiceNamespace: ns,
							ServiceName:      rev + "-private",
						})
					}
				}
			}
			if len(targets) == 0 {
				if latest, _, _ := unstructured.NestedString(ksvc.Object, "status", "latestReadyRevisionName"); latest != "" {
					targets = append(targets, architecture.EntryTarget{
						ServiceNamespace: ns,
						ServiceName:      latest + "-private",
					})
				}
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Group:     "serving.knative.dev",
					Kind:      "Service",
					Namespace: ns,
					Name:      name,
					Hosts:     hosts,
					Targets:   targets,
					Labels:    ksvc.GetLabels(),
				})
			}
		}
	}
}

// extractGatewayRouteStatusAndRejected inspects current-generation Gateway API
// parent status conditions. Per the Gateway API spec:
//   - status is "unhealthy" if any parent reports Accepted=False or ResolvedRefs=False.
//   - accepted is true only when at least one current-generation parent reports Accepted=True.
//   - rejected is true ONLY when at least one current-generation parent reported Accepted=False
//     and NO parent reported Accepted=True (so ResolvedRefs=False on one bad ref, a pending
//     Accepted=Unknown route, or a route accepted by one Gateway and rejected by another does
//     not hide live exposed backends).
func extractGatewayRouteStatusAndRejected(route *unstructured.Unstructured) (status string, accepted bool, rejected bool) {
	parents, ok, _ := unstructured.NestedSlice(route.Object, "status", "parents")
	if !ok || len(parents) == 0 {
		return "", false, false
	}
	routeGen := route.GetGeneration()
	sawAcceptedFalse := false
	sawAcceptedTrue := false
	sawAnyFailure := false
	for _, rawP := range parents {
		pm, ok := rawP.(map[string]any)
		if !ok {
			continue
		}
		conds, ok, _ := unstructured.NestedSlice(pm, "conditions")
		if !ok {
			continue
		}
		for _, rawC := range conds {
			cm, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			// When metadata.generation is present, require a matching observedGeneration
			// so missing/0 or stale conditions never prove current-generation acceptance/rejection.
			if routeGen > 0 {
				if obsGen, ok, _ := unstructured.NestedInt64(cm, "observedGeneration"); !ok || obsGen != routeGen {
					continue
				}
			}
			ctype, _ := cm["type"].(string)
			cstatus, _ := cm["status"].(string)
			if ctype == "Accepted" {
				if cstatus == "True" {
					sawAcceptedTrue = true
				} else if cstatus == "False" {
					sawAcceptedFalse = true
					sawAnyFailure = true
				}
			} else if ctype == "ResolvedRefs" && cstatus == "False" {
				sawAnyFailure = true
			}
		}
	}
	accepted = sawAcceptedTrue
	rejected = sawAcceptedFalse && !sawAcceptedTrue
	if sawAnyFailure {
		return "unhealthy", accepted, rejected
	}
	if sawAcceptedTrue {
		return "healthy", true, false
	}
	return "", false, rejected
}

func extractGatewayBackendPort(route *unstructured.Unstructured, targetNS, svcName string) int {
	rules, ok, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if !ok {
		return 0
	}
	routeNS := route.GetNamespace()
	for _, r := range rules {
		rm, ok := r.(map[string]any)
		if !ok {
			continue
		}
		brefs, ok, _ := unstructured.NestedSlice(rm, "backendRefs")
		if !ok {
			continue
		}
		for _, b := range brefs {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			name, _, _ := unstructured.NestedString(bm, "name")
			bns, _, _ := unstructured.NestedString(bm, "namespace")
			if bns == "" {
				bns = routeNS
			}
			if name == svcName && (targetNS == "" || bns == targetNS) {
				port, _, _ := unstructured.NestedInt64(bm, "port")
				if port > 0 {
					return int(port)
				}
			}
		}
	}
	return 0
}

func isPodReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func countMatchingReadyPods(selector map[string]string, pods []*corev1.Pod) int {
	count := 0
	for _, p := range pods {
		matched := true
		for k, v := range selector {
			if p.Labels[k] != v {
				matched = false
				break
			}
		}
		if matched {
			count++
		}
	}
	return count
}

func noteDynamicReadError(kind string, err error, snap *architecture.Snapshot) {
	if err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	// Ignore "CRD not installed" / unknown resource errors (normal on clusters without that CRD).
	if strings.Contains(msg, "not found") || strings.Contains(msg, "unknown") || strings.Contains(msg, "no matches for kind") {
		return
	}
	snap.PartialReasons = append(snap.PartialReasons, fmt.Sprintf("Could not read %s resources (restricted or syncing)", kind))
}

func collectArgoRollouts(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	hpaTargets map[string]bool,
	saOpCheck *saOperatorChecker,
	snap *architecture.Snapshot,
) {
	rollouts, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Rollout", "", "argoproj.io")
	if err != nil {
		noteDynamicReadError("Rollout", err, snap)
		return
	}
	for _, r := range rollouts {
		ns := r.GetNamespace()
		if !nsAllowed(allowedNS, ns) {
			continue
		}
		desired := int64(1)
		if v, ok, _ := unstructured.NestedInt64(r.Object, "spec", "replicas"); ok {
			desired = v
		}
		ready, _, _ := unstructured.NestedInt64(r.Object, "status", "readyReplicas")
		status := "healthy"
		if desired == 0 {
			status = "neutral"
		} else if ready == 0 {
			status = "unhealthy"
		} else if ready < desired {
			status = "degraded"
		}
		podLabels, _, _ := unstructured.NestedStringMap(r.Object, "spec", "template", "metadata", "labels")
		if len(podLabels) == 0 {
			podLabels, _, _ = unstructured.NestedStringMap(r.Object, "spec", "selector", "matchLabels")
		}
		var containers []architecture.ContainerInput
		parseRolloutContainers := func(path []string, isInitList bool) {
			rawCs, ok, _ := unstructured.NestedSlice(r.Object, path...)
			if !ok {
				return
			}
			for _, rc := range rawCs {
				cm, ok := rc.(map[string]any)
				if !ok {
					continue
				}
				cname, _, _ := unstructured.NestedString(cm, "name")
				cimg, _, _ := unstructured.NestedString(cm, "image")
				restartPolicy, _, _ := unstructured.NestedString(cm, "restartPolicy")
				isNativeSidecar := isInitList && restartPolicy == string(corev1.ContainerRestartPolicyAlways)
				var ports []int
				if rawPs, ok, _ := unstructured.NestedSlice(cm, "ports"); ok {
					for _, rp := range rawPs {
						if pm, ok := rp.(map[string]any); ok {
							if cp, ok, _ := unstructured.NestedInt64(pm, "containerPort"); ok && cp > 0 {
								ports = append(ports, int(cp))
							}
						}
					}
				}
				var envs []architecture.EnvInput
				if rawEnvs, ok, _ := unstructured.NestedSlice(cm, "env"); ok {
					for _, re := range rawEnvs {
						em, ok := re.(map[string]any)
						if !ok {
							continue
						}
						ename, _, _ := unstructured.NestedString(em, "name")
						eval, _, _ := unstructured.NestedString(em, "value")
						ei := architecture.EnvInput{Name: ename, Value: eval}
						if cmName, _, _ := unstructured.NestedString(em, "valueFrom", "configMapKeyRef", "name"); cmName != "" {
							ei.ConfigMapRef = cmName
							ei.ConfigMapKey, _, _ = unstructured.NestedString(em, "valueFrom", "configMapKeyRef", "key")
						}
						if secName, _, _ := unstructured.NestedString(em, "valueFrom", "secretKeyRef", "name"); secName != "" {
							ei.SecretRef = secName
							ei.SecretKey, _, _ = unstructured.NestedString(em, "valueFrom", "secretKeyRef", "key")
						}
						envs = append(envs, ei)
					}
				}
				var envCMs, envSecs []string
				var envCMEntries []architecture.EnvFromConfigMapRef
				if rawEF, ok, _ := unstructured.NestedSlice(cm, "envFrom"); ok {
					for _, ref := range rawEF {
						efm, ok := ref.(map[string]any)
						if !ok {
							continue
						}
						if cmName, _, _ := unstructured.NestedString(efm, "configMapRef", "name"); cmName != "" {
							prefix, _, _ := unstructured.NestedString(efm, "prefix")
							envCMs = append(envCMs, cmName)
							envCMEntries = append(envCMEntries, architecture.EnvFromConfigMapRef{
								Name:   cmName,
								Prefix: prefix,
							})
						}
						if secName, _, _ := unstructured.NestedString(efm, "secretRef", "name"); secName != "" {
							envSecs = append(envSecs, secName)
						}
					}
				}
				cmd, _, _ := unstructured.NestedStringSlice(cm, "command")
				args, _, _ := unstructured.NestedStringSlice(cm, "args")
				containers = append(containers, architecture.ContainerInput{
					Name:                    cname,
					Image:                   cimg,
					IsSidecar:               isNativeSidecar,
					IsInit:                  isInitList && !isNativeSidecar,
					Ports:                   ports,
					Env:                     envs,
					EnvFromConfigMaps:       envCMs,
					EnvFromConfigMapEntries: envCMEntries,
					EnvFromSecrets:          envSecs,
					Command:                 cmd,
					Args:                    args,
				})
			}
		}
		parseRolloutContainers([]string{"spec", "template", "spec", "initContainers"}, true)
		parseRolloutContainers([]string{"spec", "template", "spec", "containers"}, false)
		var explicitServices []string
		seenExplicit := map[string]bool{}
		for _, path := range [][]string{
			{"spec", "strategy", "canary", "canaryService"},
			{"spec", "strategy", "canary", "stableService"},
			{"spec", "strategy", "blueGreen", "activeService"},
			{"spec", "strategy", "blueGreen", "previewService"},
		} {
			if svcName, _, _ := unstructured.NestedString(r.Object, path...); svcName != "" && !seenExplicit[svcName] {
				seenExplicit[svcName] = true
				explicitServices = append(explicitServices, svcName)
			}
		}
		saName, _, _ := unstructured.NestedString(r.Object, "spec", "template", "spec", "serviceAccountName")
		hasOpRBAC, opRole := saOpCheck.check(ns, saName)
		managedBy, mKind, mName := extractManagedBy(r)
		snap.Workloads = append(snap.Workloads, architecture.WorkloadInput{
			Kind:                   "Rollout",
			Namespace:              ns,
			Name:                   r.GetName(),
			ExplicitServices:       explicitServices,
			Labels:                 r.GetLabels(),
			Annotations:            r.GetAnnotations(),
			PodLabels:              podLabels,
			ReadyReplicas:          int(ready),
			DesiredReplicas:        int(desired),
			Status:                 status,
			Containers:             containers,
			HasHPA:                 hpaTargets[ns+"/Rollout/"+r.GetName()],
			ManagedBy:              managedBy,
			ManagedByKind:          mKind,
			ManagedByName:          mName,
			HasClusterOperatorRBAC: hasOpRBAC,
			ClusterOperatorRole:    opRole,
		})
	}
}

func collectOperatorDataCRs(ctx context.Context, cache *k8s.ResourceCache, allowedNS map[string]bool, snap *architecture.Snapshot) {
	// CloudNativePG Clusters + Poolers
	poolersByCluster := map[string][]string{}
	if poolers, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Pooler", "", "postgresql.cnpg.io"); err == nil {
		for _, p := range poolers {
			if !nsAllowed(allowedNS, p.GetNamespace()) {
				continue
			}
			clusterName, _, _ := unstructured.NestedString(p.Object, "spec", "cluster", "name")
			if clusterName != "" {
				poolersByCluster[p.GetNamespace()+"/"+clusterName] = append(poolersByCluster[p.GetNamespace()+"/"+clusterName], p.GetName())
			}
		}
	}
	if clusters, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Cluster", "", "postgresql.cnpg.io"); err == nil {
		for _, c := range clusters {
			if !nsAllowed(allowedNS, c.GetNamespace()) {
				continue
			}
			inst, _, _ := unstructured.NestedInt64(c.Object, "spec", "instances")
			ready, _, _ := unstructured.NestedInt64(c.Object, "status", "readyInstances")
			phase, _, _ := unstructured.NestedString(c.Object, "status", "phase")
			status := "healthy"
			if ready < inst {
				status = "degraded"
			}
			if ready == 0 && inst > 0 {
				status = "unhealthy"
			}
			if strings.Contains(strings.ToLower(phase), "healthy") && ready >= inst {
				status = "healthy"
			}
			managedBy, mKind, mName := extractManagedBy(c)
			assoc := append([]string(nil), poolersByCluster[c.GetNamespace()+"/"+c.GetName()]...)
			// Also associate standard CNPG pooler deployment names "<name>-pooler-rw" / "<name>-pooler-ro"
			assoc = append(assoc, c.GetName()+"-pooler-rw", c.GetName()+"-pooler-ro")
			snap.OperatorCRs = append(snap.OperatorCRs, architecture.OperatorCRInput{
				Group:           "postgresql.cnpg.io",
				Kind:            "Cluster",
				Namespace:       c.GetNamespace(),
				Name:            c.GetName(),
				Tech:            "postgres",
				Instances:       int(inst),
				ReadyInstances:  int(ready),
				Status:          status,
				Labels:          c.GetLabels(),
				Annotations:     c.GetAnnotations(),
				ManagedBy:       managedBy,
				ManagedByKind:   mKind,
				ManagedByName:   mName,
				AssociatedNames: assoc,
			})
		}
	}

	// Strimzi Kafka
	if kafkas, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Kafka", "", "kafka.strimzi.io"); err == nil {
		for _, k := range kafkas {
			if !nsAllowed(allowedNS, k.GetNamespace()) {
				continue
			}
			replicas, _, _ := unstructured.NestedInt64(k.Object, "spec", "kafka", "replicas")
			status := "neutral"
			readyInst := 0
			if conds, ok, _ := unstructured.NestedSlice(k.Object, "status", "conditions"); ok {
				for _, rawC := range conds {
					cm, ok := rawC.(map[string]any)
					if !ok {
						continue
					}
					ctype, _ := cm["type"].(string)
					cstatus, _ := cm["status"].(string)
					if ctype == "Ready" {
						if cstatus == "True" {
							status = "healthy"
							readyInst = int(replicas)
						} else if cstatus == "False" {
							status = "degraded"
						}
					} else if ctype == "NotReady" && cstatus == "True" {
						status = "unhealthy"
					}
				}
			}
			managedBy, mKind, mName := extractManagedBy(k)
			snap.OperatorCRs = append(snap.OperatorCRs, architecture.OperatorCRInput{
				Group:          "kafka.strimzi.io",
				Kind:           "Kafka",
				Namespace:      k.GetNamespace(),
				Name:           k.GetName(),
				Tech:           "kafka",
				Instances:      int(replicas),
				ReadyInstances: readyInst,
				Status:         status,
				Labels:         k.GetLabels(),
				Annotations:    k.GetAnnotations(),
				ManagedBy:      managedBy,
				ManagedByKind:  mKind,
				ManagedByName:  mName,
				AssociatedNames: []string{
					k.GetName() + "-kafka",
					k.GetName() + "-zookeeper",
					k.GetName() + "-entity-operator",
				},
			})
		}
	}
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
	var envCMs, envSecs []string
	var envCMEntries []architecture.EnvFromConfigMapRef
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil && ef.ConfigMapRef.Name != "" {
			envCMs = append(envCMs, ef.ConfigMapRef.Name)
			envCMEntries = append(envCMEntries, architecture.EnvFromConfigMapRef{
				Name:   ef.ConfigMapRef.Name,
				Prefix: ef.Prefix,
			})
		}
		if ef.SecretRef != nil && ef.SecretRef.Name != "" {
			envSecs = append(envSecs, ef.SecretRef.Name)
		}
	}
	return architecture.ContainerInput{
		Name:                    c.Name,
		Image:                   c.Image,
		IsSidecar:               isSidecar,
		Ports:                   ports,
		Env:                     envs,
		EnvFromConfigMaps:       envCMs,
		EnvFromConfigMapEntries: envCMEntries,
		EnvFromSecrets:          envSecs,
		Command:                 c.Command,
		Args:                    c.Args,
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

// collectKEDAScaledObjects reads KEDA ScaledObjects (keda.sh) strictly within allowedNS
// and extracts allowlisted non-secret trigger addresses for autoscaling link inference.
func collectKEDAScaledObjects(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	snap *architecture.Snapshot,
) {
	items, err := cache.ListDynamicReadOnlyWithGroup(ctx, "ScaledObject", "", "keda.sh")
	if err != nil {
		noteDynamicReadError("ScaledObject", err, snap)
		return
	}
	// Allowlisted non-secret metadata fields for workload-consuming KEDA scalers only
	// (never metrics/observability scalers like prometheus, loki, or graphite).
	addressKeys := []string{"address", "host", "bootstrapServers", "queueURL", "serverAddress"}
	for _, so := range items {
		ns := so.GetNamespace()
		if !nsAllowed(allowedNS, ns) {
			continue
		}
		apiVersion, targetKind, targetName, ok := configrefs.KEDAScaleTarget(so)
		if !ok {
			continue
		}
		targetGroup := resourceid.GroupFromAPIVersion(apiVersion)
		triggers, ok, _ := unstructured.NestedSlice(so.Object, "spec", "triggers")
		if !ok {
			continue
		}
		for _, rawT := range triggers {
			tm, ok := rawT.(map[string]any)
			if !ok {
				continue
			}
			tType, _, _ := unstructured.NestedString(tm, "type")
			if !architecture.IsAllowedKEDAConsumerTrigger(tType) {
				continue
			}
			meta, _, _ := unstructured.NestedStringMap(tm, "metadata")
			var addr string
			for _, k := range addressKeys {
				if v := strings.TrimSpace(meta[k]); v != "" {
					addr = v
					break
				}
			}
			snap.KEDATriggers = append(snap.KEDATriggers, architecture.KEDATriggerInput{
				ScaledObjectName: so.GetName(),
				Namespace:        ns,
				TargetGroup:      targetGroup,
				TargetKind:       targetKind,
				TargetName:       targetName,
				TriggerType:      tType,
				Address:          addr,
			})
		}
	}
}

// collectIstioServiceEntries reads Istio ServiceEntry resources (networking.istio.io)
// strictly within allowedNS so external links can carry ServiceEntry declaration evidence.
func collectIstioServiceEntries(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	snap *architecture.Snapshot,
) {
	items, err := cache.ListDynamicReadOnlyWithGroup(ctx, "ServiceEntry", "", "networking.istio.io")
	if err != nil {
		noteDynamicReadError("ServiceEntry", err, snap)
		return
	}
	for _, se := range items {
		ns := se.GetNamespace()
		if !nsAllowed(allowedNS, ns) {
			continue
		}
		hosts, _, _ := unstructured.NestedStringSlice(se.Object, "spec", "hosts")
		if len(hosts) == 0 {
			continue
		}
		exportTo, _, _ := unstructured.NestedStringSlice(se.Object, "spec", "exportTo")
		var ports []int
		if rawPorts, ok, _ := unstructured.NestedSlice(se.Object, "spec", "ports"); ok {
			for _, rp := range rawPorts {
				if pm, ok := rp.(map[string]any); ok {
					if num, ok, _ := unstructured.NestedInt64(pm, "number"); ok && num > 0 {
						ports = append(ports, int(num))
					}
				}
			}
		}
		snap.ServiceEntries = append(snap.ServiceEntries, architecture.ServiceEntryInput{
			Namespace: ns,
			Name:      se.GetName(),
			Hosts:     hosts,
			Ports:     ports,
			ExportTo:  exportTo,
		})
	}
}

// overlayArchitectureSignals shallow-clones the shared cached Structure graph and
// attaches per-user authorized lens signals (active pod health faults, privileged /
// hostNetwork posture, core Kubernetes NetworkPolicy selector matches, and recent
// meaningful changes). Never mutates the shared cached graph and never runs on MCP.
func overlayArchitectureSignals(
	ctx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	base *architecture.Graph,
	namespaces []string,
	sigOpts archSignalOpts,
) *architecture.Graph {
	if base == nil {
		return nil
	}
	out := *base
	out.Nodes = make([]architecture.Node, len(base.Nodes))
	copy(out.Nodes, base.Nodes)
	var cov architecture.GraphCoverage
	if base.Coverage != nil {
		cov = *base.Coverage
	}
	cov.SignalsIncluded = true
	out.Coverage = &cov

	// Map constituent workload keys ("ns/Kind/name") -> node indices in out.Nodes.
	wlToNodeIdx := make(map[string][]int, len(out.Nodes))
	for i := range out.Nodes {
		n := &out.Nodes[i]
		if n.Layer == architecture.LayerEntry || n.Layer == architecture.LayerExternal {
			continue
		}
		if len(n.Members) > 0 {
			for _, m := range n.Members {
				if m.Namespace != "" && m.Kind != "" && m.Name != "" {
					key := m.Namespace + "/" + m.Kind + "/" + m.Name
					wlToNodeIdx[key] = append(wlToNodeIdx[key], i)
				}
			}
		} else if n.Namespace != "" && n.Kind != "" && n.Name != "" {
			key := n.Namespace + "/" + n.Kind + "/" + n.Name
			wlToNodeIdx[key] = append(wlToNodeIdx[key], i)
		}
	}

	allowedNS := namespaceLookup(namespaces)
	podsAuthorized := sigOpts.podsClusterWide || len(sigOpts.podsNamespaces) > 0
	var podsAllowedNS map[string]bool
	if !sigOpts.podsClusterWide && len(sigOpts.podsNamespaces) > 0 {
		podsAllowedNS = make(map[string]bool, len(sigOpts.podsNamespaces))
		for _, ns := range sigOpts.podsNamespaces {
			podsAllowedNS[ns] = true
		}
	}
	cachePodsComplete := cache.AssessKindRead("pods", namespaces).Complete && cache.Pods() != nil
	cov.PodsComplete = cachePodsComplete &&
		(sigOpts.podsClusterWide || allNamespacesCovered(namespaces, sigOpts.podsNamespaces))

	// Lightweight discovery-only check for CNI policy CRDs (zero watches).
	if disc := conn.Discovery(); disc != nil {
		for _, gvk := range [][2]string{
			{"CiliumNetworkPolicy", "cilium.io"},
			{"CiliumClusterwideNetworkPolicy", "cilium.io"},
			{"NetworkPolicy", "crd.projectcalico.org"},
			{"GlobalNetworkPolicy", "crd.projectcalico.org"},
			{"NetworkPolicy", "projectcalico.org"},
			{"GlobalNetworkPolicy", "projectcalico.org"},
		} {
			if _, ok := disc.GetGVRWithGroup(gvk[0], gvk[1]); ok {
				cov.CNIPoliciesPresent = true
				break
			}
		}
	}

	// 1. Pod-level active health faults, privileged / hostNetwork posture, and K8s NetworkPolicy evaluation.
	// Strictly gated on caller Pod read permission (list+get) so cached Pods never leak across RBAC boundaries.
	if podsAuthorized && cachePodsComplete && ctx.Err() == nil {
		// Index live controller UIDs so recreated workloads with the same name never
		// inherit faults or posture from an earlier deleted instance's pods/ReplicaSets/Jobs.
		liveWorkloadUIDs := map[string]string{}
		if l := cache.Deployments(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, d := range items {
					if nsAllowed(allowedNS, d.Namespace) && d.UID != "" {
						liveWorkloadUIDs[d.Namespace+"/Deployment/"+d.Name] = string(d.UID)
					}
				}
			}
		}
		if l := cache.StatefulSets(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, s := range items {
					if nsAllowed(allowedNS, s.Namespace) && s.UID != "" {
						liveWorkloadUIDs[s.Namespace+"/StatefulSet/"+s.Name] = string(s.UID)
					}
				}
			}
		}
		if l := cache.DaemonSets(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, d := range items {
					if nsAllowed(allowedNS, d.Namespace) && d.UID != "" {
						liveWorkloadUIDs[d.Namespace+"/DaemonSet/"+d.Name] = string(d.UID)
					}
				}
			}
		}
		if l := cache.CronJobs(); l != nil {
			if items, err := l.List(labels.Everything()); err == nil {
				for _, cj := range items {
					if nsAllowed(allowedNS, cj.Namespace) && cj.UID != "" {
						liveWorkloadUIDs[cj.Namespace+"/CronJob/"+cj.Name] = string(cj.UID)
					}
				}
			}
		}
		hasRollouts := false
		for k := range wlToNodeIdx {
			if strings.Contains(k, "/Rollout/") {
				hasRollouts = true
				break
			}
		}
		if hasRollouts {
			if items, err := cache.ListDynamicReadOnlyWithGroup(ctx, "Rollout", "", "argoproj.io"); err == nil {
				for _, ro := range items {
					if nsAllowed(allowedNS, ro.GetNamespace()) && ro.GetUID() != "" {
						liveWorkloadUIDs[ro.GetNamespace()+"/Rollout/"+ro.GetName()] = string(ro.GetUID())
					}
				}
			}
		}
		ownerUIDMatches := func(wKey, refUID string) bool {
			liveUID := liveWorkloadUIDs[wKey]
			if liveUID == "" || refUID == "" {
				return true
			}
			return liveUID == refUID
		}

		// Verify controller ownership by UID + API group all the way up to the live workload.
		rsOwnerByUID := map[string]string{}
		if rsLister := cache.ReplicaSets(); rsLister != nil {
			if rss, err := rsLister.List(labels.Everything()); err == nil {
				for _, rs := range rss {
					if !nsAllowed(allowedNS, rs.Namespace) {
						continue
					}
					for _, ref := range rs.OwnerReferences {
						if ref.Controller != nil && *ref.Controller {
							grp := resourceid.GroupFromAPIVersion(ref.APIVersion)
							if (ref.Kind == "Deployment" && grp == "apps") || (ref.Kind == "Rollout" && grp == "argoproj.io") {
								wKey := rs.Namespace + "/" + ref.Kind + "/" + ref.Name
								if ownerUIDMatches(wKey, string(ref.UID)) {
									rsOwnerByUID[string(rs.UID)] = wKey
								}
							}
							break
						}
					}
				}
			}
		}
		jobOwnerByUID := map[string]string{}
		jobActiveByUID := map[string]bool{}
		if jobLister := cache.Jobs(); jobLister != nil {
			if jobs, err := jobLister.List(labels.Everything()); err == nil {
				for _, j := range jobs {
					if !nsAllowed(allowedNS, j.Namespace) {
						continue
					}
					uid := string(j.UID)
					if uid != "" {
						liveWorkloadUIDs[j.Namespace+"/Job/"+j.Name] = uid
					}
					jobActiveByUID[uid] = j.Status.Active > 0
					for _, ref := range j.OwnerReferences {
						if ref.Controller != nil && *ref.Controller {
							if ref.Kind == "CronJob" && resourceid.GroupFromAPIVersion(ref.APIVersion) == "batch" {
								wKey := j.Namespace + "/CronJob/" + ref.Name
								if ownerUIDMatches(wKey, string(ref.UID)) {
									jobOwnerByUID[uid] = wKey
								}
							}
							break
						}
					}
				}
			}
		}

		// Pre-compile authorized Kubernetes NetworkPolicy selectors ONCE per policy per namespace.
		type compiledNetPol struct {
			name    string
			sel     labels.Selector
			ingress bool
			egress  bool
		}
		var npByNS map[string][]compiledNetPol
		var npAllowedNS map[string]bool
		npAuthorized := sigOpts.netPolClusterWide || len(sigOpts.netPolNamespaces) > 0
		if npAuthorized && cache.NetworkPolicies() != nil && cache.AssessKindRead("networkpolicies", namespaces).Complete {
			if !sigOpts.netPolClusterWide {
				npAllowedNS = make(map[string]bool, len(sigOpts.netPolNamespaces))
				for _, ns := range sigOpts.netPolNamespaces {
					npAllowedNS[ns] = true
				}
			}
			if allNPs, err := cache.NetworkPolicies().List(labels.Everything()); err == nil {
				npByNS = make(map[string][]compiledNetPol)
				for _, np := range allNPs {
					if !nsAllowed(allowedNS, np.Namespace) {
						continue
					}
					if podsAllowedNS != nil && !podsAllowedNS[np.Namespace] {
						continue
					}
					if npAllowedNS != nil && !npAllowedNS[np.Namespace] {
						continue
					}
					sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
					if err != nil {
						continue
					}
					pt := netpol.EffectivePolicyTypes(np)
					npByNS[np.Namespace] = append(npByNS[np.Namespace], compiledNetPol{
						name:    np.Name,
						sel:     sel,
						ingress: pt.Ingress,
						egress:  pt.Egress,
					})
				}
				if cov.PodsComplete && (sigOpts.netPolClusterWide || allNamespacesCovered(namespaces, sigOpts.netPolNamespaces)) {
					cov.NetworkPoliciesComplete = true
				}
			}
		}

		wlSignals := make(map[string]*architecture.NodeSignals)
		ensureWLSig := func(wKey string) *architecture.NodeSignals {
			s := wlSignals[wKey]
			if s == nil {
				s = &architecture.NodeSignals{}
				wlSignals[wKey] = s
			}
			return s
		}
		liveNetPolPods := make(map[string][]*corev1.Pod)
		canceled := false

		if pods, err := cache.Pods().List(labels.Everything()); err == nil {
			now := time.Now()
			for i, p := range pods {
				if i&255 == 0 && ctx.Err() != nil {
					canceled = true
					break
				}
				if !nsAllowed(allowedNS, p.Namespace) || p.DeletionTimestamp != nil {
					continue
				}
				if podsAllowedNS != nil && !podsAllowedNS[p.Namespace] {
					continue
				}
				if p.Status.Phase == corev1.PodSucceeded {
					continue
				}
				var wKey string
				isJobOwner := false
				jobIsActive := false
				for _, ref := range p.OwnerReferences {
					if ref.Controller == nil || !*ref.Controller {
						continue
					}
					grp := resourceid.GroupFromAPIVersion(ref.APIVersion)
					switch {
					case ref.Kind == "ReplicaSet" && grp == "apps":
						wKey = rsOwnerByUID[string(ref.UID)]
					case ref.Kind == "Job" && grp == "batch":
						isJobOwner = true
						jobIsActive = jobActiveByUID[string(ref.UID)]
						if cj, ok := jobOwnerByUID[string(ref.UID)]; ok {
							wKey = cj
						} else {
							cand := p.Namespace + "/Job/" + ref.Name
							if ownerUIDMatches(cand, string(ref.UID)) {
								wKey = cand
							}
						}
					case (ref.Kind == "StatefulSet" || ref.Kind == "DaemonSet" || ref.Kind == "Deployment") && grp == "apps":
						cand := p.Namespace + "/" + ref.Kind + "/" + ref.Name
						if ownerUIDMatches(cand, string(ref.UID)) {
							wKey = cand
						}
					case ref.Kind == "Rollout" && grp == "argoproj.io":
						cand := p.Namespace + "/Rollout/" + ref.Name
						if ownerUIDMatches(cand, string(ref.UID)) {
							wKey = cand
						}
					}
					break
				}
				if wKey == "" || len(wlToNodeIdx[wKey]) == 0 {
					continue
				}

				// Active pod health faults: skip GC-retained historical Failed pods for all
				// non-Job controllers (e.g. evicted/OOM pods on healthy Deployments) and for
				// finished Jobs (including past CronJob runs). Active retrying Jobs still count.
				skipHistoricalFailed := p.Status.Phase == corev1.PodFailed && (!isJobOwner || !jobIsActive)
				if !skipHistoricalFailed {
					v := health.Pod(p, now)
					switch v.Level {
					case health.LevelUnhealthy:
						ensureWLSig(wKey).UnhealthyPods++
					case health.LevelDegraded:
						ensureWLSig(wKey).DegradedPods++
					}
				}

				// Track privileged containers (regular + init/native sidecars) separately from hostNetwork.
				isLivePod := p.Status.Phase == corev1.PodRunning || p.Status.Phase == corev1.PodPending
				if isLivePod {
					if p.Spec.HostNetwork {
						ensureWLSig(wKey).HostNetwork = true
					} else {
						// Core Kubernetes NetworkPolicies apply only to live non-hostNetwork pods.
						liveNetPolPods[wKey] = append(liveNetPolPods[wKey], p)
					}
					if podHasPrivilegedContainer(p) {
						ensureWLSig(wKey).Privileged = true
					}
				}
			}
		}

		if ctx.Err() != nil {
			canceled = true
		}

		if npByNS != nil && !canceled {
			evalSteps := 0
			for wKey, wPods := range liveNetPolPods {
				if canceled || ctx.Err() != nil {
					canceled = true
					break
				}
				if len(wPods) == 0 {
					continue
				}
				ns := wPods[0].Namespace
				if npAllowedNS != nil && !npAllowedNS[ns] {
					continue
				}
				nsPolicies := npByNS[ns]
				posture := &architecture.NetPolPosture{}
				policySet := map[string]bool{}
				firstIng, firstEg := false, false
				for pi, p := range wPods {
					podLabels := labels.Set(p.Labels)
					podIng, podEg := false, false
					for _, np := range nsPolicies {
						if evalSteps&63 == 0 && ctx.Err() != nil {
							canceled = true
							break
						}
						evalSteps++
						if !np.sel.Matches(podLabels) {
							continue
						}
						if np.ingress {
							podIng = true
						}
						if np.egress {
							podEg = true
						}
						policySet[np.name] = true
					}
					if canceled {
						break
					}
					if pi == 0 {
						firstIng, firstEg = podIng, podEg
					} else if podIng != firstIng || podEg != firstEg {
						posture.MixedReplicas = true
					}
					posture.IngressIsolated = posture.IngressIsolated || podIng
					posture.EgressIsolated = posture.EgressIsolated || podEg
				}
				if canceled {
					break
				}
				for name := range policySet {
					posture.PolicyNames = append(posture.PolicyNames, name)
				}
				sort.Strings(posture.PolicyNames)
				ensureWLSig(wKey).NetworkPolicy = posture
			}
		}

		if canceled || ctx.Err() != nil {
			cov.PodsComplete = false
			cov.NetworkPoliciesComplete = false
		}

		for wKey, sig := range wlSignals {
			for _, nodeIdx := range wlToNodeIdx[wKey] {
				out.Nodes[nodeIdx].Signals = architecture.MergeNodeSignals(out.Nodes[nodeIdx].Signals, sig)
			}
		}
	} else if ctx.Err() != nil {
		cov.PodsComplete = false
		cov.NetworkPoliciesComplete = false
	}

	// 2. Recent meaningful workload changes (strict 500ms budget, caller RBAC filtered).
	baseCtx := sigOpts.reqCtx
	if baseCtx == nil {
		baseCtx = ctx
	}
	changeCtx, changeCancel := context.WithTimeout(baseCtx, 500*time.Millisecond)
	defer changeCancel()
	if res, err := meaningfulchanges.Recent(changeCtx, meaningfulchanges.Query{
		Namespaces:  namespaces,
		Kinds:       []string{"Deployment", "StatefulSet", "DaemonSet", "Rollout", "CronJob"},
		Since:       24 * time.Hour,
		Limit:       200,
		FieldLimit:  1,
		Allow:       sigOpts.changeAllow,
		Viewer:      sigOpts.changeViewer,
		TrackedOnly: true,
	}); err == nil {
		cov.ChangesAvailable = true
		cov.ChangesSaturated = res.FetchSaturated
		cov.ChangesCapped = res.OutputCapped || res.FetchSaturated
		cov.ChangesHistoryIncomplete = res.History.Incomplete
		for _, ch := range res.Changes {
			nodeIdxs := wlToNodeIdx[ch.Namespace+"/"+ch.Kind+"/"+ch.Name]
			if len(nodeIdxs) == 0 {
				continue
			}
			summary := ch.Summary
			if summary == "" {
				summary = ch.ChangeType
			}
			chSig := &architecture.NodeSignals{
				RecentChange: &architecture.RecentChangeInfo{
					Timestamp: ch.Timestamp,
					Summary:   summary,
					EventType: ch.ChangeType,
				},
			}
			for _, nodeIdx := range nodeIdxs {
				out.Nodes[nodeIdx].Signals = architecture.MergeNodeSignals(out.Nodes[nodeIdx].Signals, chSig)
			}
		}
	}

	return &out
}

func podHasPrivilegedContainer(p *corev1.Pod) bool {
	for _, c := range p.Spec.Containers {
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
			return true
		}
	}
	for _, c := range p.Spec.InitContainers {
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
			return true
		}
	}
	return false
}
