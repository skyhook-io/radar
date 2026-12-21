package architecture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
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
	archmodel "github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/rbac"
	"github.com/skyhook-io/radar/pkg/topology"
)

// archGraphMemo caches recently built graphs for 5s keyed by connection + scope
// + authorization posture so N open browser tabs don't each trigger N flow queries
// or re-marshal large cluster payloads.
type archMemoEntry struct {
	graph     *archmodel.Graph
	etag      string
	jsonBytes []byte
	expiresAt time.Time
}

type archInflightCall struct {
	done      chan struct{}
	graph     *archmodel.Graph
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

// ComputeETag hashes the architecture graph ignoring GeneratedAt and DomainEdges so
// identical cluster snapshots across 30s polls produce the same weak ETag and
// return 304 Not Modified (0 wire bytes) when nothing changed.
func ComputeETag(graph *archmodel.Graph) string {
	if graph == nil {
		return ""
	}
	hashable := *graph
	hashable.GeneratedAt = time.Time{}
	hashable.DomainEdges = nil
	h := sha256.New()
	if err := jsonv2.MarshalWrite(h, &hashable, json.DefaultOptionsV1()); err != nil {
		return ""
	}
	return fmt.Sprintf(`W/"arch-%x"`, h.Sum(nil)[:12])
}

func ResolveNamespaces(conn *k8s.Connection, namespaces []string) ([]string, string) {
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

// Build builds the business-architecture Graph for a connection and namespace scope.
// Reused by both GET /api/architecture and MCP get_topology(view="architecture").
// When canReadRBAC is true and rbacIdx is nil, a cluster-scoped RBAC index is built from cache.
func Build(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
) (*archmodel.Graph, error) {
	g, _, _, err := BuildEncoded(ctx, conn, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, SignalOptions{})
	return g, err
}

func BuildEncoded(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
	sigOpts SignalOptions,
) (*archmodel.Graph, string, []byte, error) {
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
	effectiveNS, blockedReason := ResolveNamespaces(conn, namespaces)
	if blockedReason != "" {
		return archmodel.Build(archmodel.Snapshot{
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
	if err != nil || baseGraph == nil || !sigOpts.Enabled {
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
) (*archmodel.Graph, string, []byte, error) {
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
		builtGraph *archmodel.Graph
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

	snap := collectArchitectureSnapshot(buildCtx, conn, cache, namespaces, includeTraffic, since, rbacIdx, canReadRBAC, false, ServiceAccountReadScope{})

	builtGraph = archmodel.Build(snap)
	if builtGraph != nil {
		restGraph := *builtGraph
		restGraph.DomainEdges = nil
		builtETag = ComputeETag(&restGraph)
		if raw, merr := jsonv2.Marshal(&restGraph, json.DefaultOptionsV1()); merr == nil {
			builtJSON = raw
		}
	}
	return builtGraph, builtETag, builtJSON, nil
}

func collectArchitectureSnapshot(
	buildCtx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
	canReadRBAC bool,
	includeServiceAccounts bool,
	saScope ServiceAccountReadScope,
) archmodel.Snapshot {
	if canReadRBAC && rbacIdx == nil {
		// saOperatorChecker inspects only cluster-scoped bindings (ClusterRoles +
		// ClusterRoleBindings), so namespaced Roles/RoleBindings are not needed.
		crLister := cache.ClusterRoles()
		crbLister := cache.ClusterRoleBindings()
		if crLister != nil && crbLister != nil {
			crs, _ := crLister.List(labels.Everything())
			crbs, _ := crbLister.List(labels.Everything())
			rbacIdx = rbac.BuildIndex(nil, crs, nil, crbs)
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

	snap := archmodel.Snapshot{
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
				ports := make([]archmodel.ServicePortInput, 0, len(svc.Spec.Ports))
				for _, p := range svc.Spec.Ports {
					ports = append(ports, archmodel.ServicePortInput{
						Port: int(p.Port),
					})
				}
				var readyEndpoints *int
				if readyPodsByNS != nil && len(svc.Spec.Selector) > 0 && svc.Spec.Type != corev1.ServiceTypeExternalName {
					cnt := countMatchingReadyPods(svc.Spec.Selector, readyPodsByNS[svc.Namespace])
					readyEndpoints = &cnt
				}
				snap.Services = append(snap.Services, archmodel.ServiceInput{
					Namespace:           svc.Namespace,
					Name:                svc.Name,
					Type:                string(svc.Spec.Type),
					ExternalName:        svc.Spec.ExternalName,
					LoadBalancerIngress: extractLoadBalancerIngress(svc),
					Ports:               ports,
					Selector:            svc.Spec.Selector,
					ReadyEndpoints:      readyEndpoints,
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
				hasTLS := len(ing.Spec.TLS) > 0
				hasCatchAllTLS := false
				tlsHosts := make(map[string]bool)
				for _, t := range ing.Spec.TLS {
					if len(t.Hosts) == 0 {
						hasCatchAllTLS = true
						continue
					}
					for _, th := range t.Hosts {
						if norm := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(th), ".")); norm != "" {
							tlsHosts[norm] = true
						}
					}
				}
				var hosts []string
				hostSeen := map[string]bool{}
				var targets []archmodel.EntryTarget
				for _, rule := range ing.Spec.Rules {
					if rule.Host != "" && !hostSeen[rule.Host] {
						hostSeen[rule.Host] = true
						hosts = append(hosts, rule.Host)
					}
					if rule.HTTP == nil {
						continue
					}
					proto := "HTTP"
					if hasTLS && tlsCoversHost(tlsHosts, hasCatchAllTLS, rule.Host) {
						proto = "HTTPS"
					}
					for _, p := range rule.HTTP.Paths {
						if p.Backend.Service == nil {
							continue
						}
						targets = append(targets, archmodel.EntryTarget{
							Host:             rule.Host,
							ServiceNamespace: ing.Namespace,
							ServiceName:      p.Backend.Service.Name,
							Port:             int(p.Backend.Service.Port.Number),
							Protocol:         proto,
							Path:             p.Path,
						})
					}
				}
				if ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil {
					proto := "HTTP"
					if hasTLS && hasCatchAllTLS {
						proto = "HTTPS"
					}
					targets = append(targets, archmodel.EntryTarget{
						ServiceNamespace: ing.Namespace,
						ServiceName:      ing.Spec.DefaultBackend.Service.Name,
						Port:             int(ing.Spec.DefaultBackend.Service.Port.Number),
						Protocol:         proto,
					})
				}
				if len(targets) > 0 {
					snap.Entries = append(snap.Entries, archmodel.EntryInput{
						Group:     "networking.k8s.io",
						Kind:      "Ingress",
						Namespace: ing.Namespace,
						Name:      ing.Name,
						Hosts:     hosts,
						Targets:   targets,
						HasTLS:    hasTLS,
					})
				}
			}
		}
	}

	// Collect Gateway API routes, Istio VirtualServices, Traefik IngressRoutes, Contour HTTPProxies, Knative Services & OpenShift Routes.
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
					0, 0, status, false, saOpCheck,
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
					0, 0, jobHealthStatus(j), false, saOpCheck,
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

	// Collect ServiceAccount IRSA / GCP Workload Identity annotations when requested (endpoints view),
	// strictly gated on the caller's authorized ServiceAccount read scope.
	if includeServiceAccounts {
		collectServiceAccountAnnotations(cache, allowedNS, namespaces, saScope, &snap)
	}

	// Opportunistically enrich with observed live traffic if a source is already
	// connected on the cluster (strict short timeout so clusters without traffic stay fast).
	if includeTraffic {
		enrichSnapshotWithTraffic(buildCtx, conn, allowedNS, namespaces, since, &snap)
	} else {
		snap.TrafficStatus = "not_requested"
	}

	return snap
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
) archmodel.WorkloadInput {
	managedBy := extractManagedBy(obj)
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
	var mountedSecrets []string
	seenCM := map[string]bool{}
	seenSec := map[string]bool{}
	cmAllKeys := map[string]bool{}
	cmSelectedKeys := map[string][]string{}
	addMountedCM := func(name string, items []corev1.KeyToPath) {
		if name == "" {
			return
		}
		if !seenCM[name] {
			seenCM[name] = true
			mountedCMs = append(mountedCMs, name)
		}
		if len(items) == 0 {
			cmAllKeys[name] = true
			return
		}
		for _, item := range items {
			if item.Key != "" && !slices.Contains(cmSelectedKeys[name], item.Key) {
				cmSelectedKeys[name] = append(cmSelectedKeys[name], item.Key)
			}
		}
	}
	addMountedSec := func(name string) {
		if name != "" && !seenSec[name] {
			seenSec[name] = true
			mountedSecrets = append(mountedSecrets, name)
		}
	}
	for _, v := range podSpec.Volumes {
		if v.PersistentVolumeClaim != nil {
			hasPVC = true
		}
		if v.ConfigMap != nil {
			addMountedCM(v.ConfigMap.Name, v.ConfigMap.Items)
		}
		if v.Secret != nil {
			addMountedSec(v.Secret.SecretName)
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if src.ConfigMap != nil {
					addMountedCM(src.ConfigMap.Name, src.ConfigMap.Items)
				}
				if src.Secret != nil {
					addMountedSec(src.Secret.Name)
				}
			}
		}
	}
	var mountedCMKeys map[string][]string
	for _, cmName := range mountedCMs {
		if !cmAllKeys[cmName] && len(cmSelectedKeys[cmName]) > 0 {
			if mountedCMKeys == nil {
				mountedCMKeys = make(map[string][]string)
			}
			keys := cmSelectedKeys[cmName]
			sort.Strings(keys)
			mountedCMKeys[cmName] = keys
		}
	}

	hasOpRBAC, opRole := saOpCheck.check(obj.GetNamespace(), podSpec.ServiceAccountName)

	containers := make([]archmodel.ContainerInput, 0, len(podSpec.Containers)+len(podSpec.InitContainers))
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
	return archmodel.WorkloadInput{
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
		HelmChart:              lbls["helm.sh/chart"],
		MountedConfigMaps:      mountedCMs,
		MountedConfigMapKeys:   mountedCMKeys,
		MountedSecrets:         mountedSecrets,
		ServiceAccountName:     podSpec.ServiceAccountName,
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

func convertContainer(c corev1.Container, isSidecar bool) archmodel.ContainerInput {
	ports := make([]int, 0, len(c.Ports))
	for _, p := range c.Ports {
		if p.ContainerPort > 0 {
			ports = append(ports, int(p.ContainerPort))
		}
	}
	envs := make([]archmodel.EnvInput, 0, len(c.Env))
	for _, e := range c.Env {
		ei := archmodel.EnvInput{Name: e.Name, Value: e.Value}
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
	var envCMs, envSecs []archmodel.EnvFromRef
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil && ef.ConfigMapRef.Name != "" {
			envCMs = append(envCMs, archmodel.EnvFromRef{
				Name:   ef.ConfigMapRef.Name,
				Prefix: ef.Prefix,
			})
		}
		if ef.SecretRef != nil && ef.SecretRef.Name != "" {
			envSecs = append(envSecs, archmodel.EnvFromRef{
				Name:   ef.SecretRef.Name,
				Prefix: ef.Prefix,
			})
		}
	}
	return archmodel.ContainerInput{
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

func extractManagedBy(obj metav1.Object) string {
	ref := topology.ManagedByFromMeta(obj)
	if ref == nil {
		return ""
	}
	switch {
	case ref.Group == "argoproj.io":
		return fmt.Sprintf("ArgoCD/%s", ref.Name)
	case strings.Contains(ref.Group, "fluxcd.io"):
		return fmt.Sprintf("Flux/%s", ref.Name)
	case ref.Kind == "HelmRelease" && ref.Group == "":
		return fmt.Sprintf("Helm/%s", ref.Name)
	default:
		return fmt.Sprintf("%s/%s", ref.Kind, ref.Name)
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

func namespaceLookup(namespaces []string) map[string]bool {
	if namespaces == nil {
		return nil
	}
	set := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		set[ns] = true
	}
	return set
}

// tlsCoversHost reports whether an Ingress spec.tls block covers host via a catch-all
// TLS entry (empty hosts), exact match, or single-label wildcard (*.suffix) per RFC 6125.
func tlsCoversHost(tlsHosts map[string]bool, hasCatchAllTLS bool, host string) bool {
	if hasCatchAllTLS {
		return true
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if tlsHosts[h] {
		return true
	}
	if dot := strings.IndexByte(h, '.'); dot > 0 && dot < len(h)-1 {
		if tlsHosts["*"+h[dot:]] {
			return true
		}
	}
	return false
}
