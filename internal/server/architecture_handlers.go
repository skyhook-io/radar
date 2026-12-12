package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/traffic"
	"github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/rbac"
	"github.com/skyhook-io/radar/pkg/topology"
)

// handleArchitecture returns the semantic business-architecture graph for the
// connected cluster, fusing K8s workloads, Operator CRs, Ingress/Gateway entries,
// static env/ConfigMap/Secret references, and opportunistic live traffic.
//
// GET /api/architecture
func (s *Server) handleArchitecture(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, architecture.Build(architecture.Snapshot{}))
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
			since = d
		}
	}

	rbacIdx := s.buildRBACIndex(r.Context(), cache)
	graph, err := BuildArchitectureGraph(r.Context(), conn, namespaces, includeTraffic, since, rbacIdx)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.writeJSON(w, graph)
}

// BuildArchitectureGraph builds the business-architecture Graph for a connection
// and namespace scope. Reused by both GET /api/architecture and MCP get_topology(view="architecture").
func BuildArchitectureGraph(
	ctx context.Context,
	conn *k8s.Connection,
	namespaces []string,
	includeTraffic bool,
	since time.Duration,
	rbacIdx *rbac.Index,
) (*architecture.Graph, error) {
	if conn == nil {
		return nil, fmt.Errorf("no cluster connection")
	}
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, fmt.Errorf("resource cache not ready")
	}
	allowedNS := namespaceLookup(namespaces)

	snap := architecture.Snapshot{
		ConfigMaps:       make(map[string]map[string]string),
		ScopedNamespaces: allowedNS,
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
				snap.Services = append(snap.Services, architecture.ServiceInput{
					Namespace:    svc.Namespace,
					Name:         svc.Name,
					Type:         string(svc.Spec.Type),
					ExternalName: svc.Spec.ExternalName,
					Ports:        ports,
					Selector:     svc.Spec.Selector,
					Labels:       svc.Labels,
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
						Kind:      "Ingress",
						Namespace: ing.Namespace,
						Name:      ing.Name,
						Hosts:     hosts,
						Targets:   targets,
						Status:    "healthy",
						Labels:    ing.Labels,
					})
				}
			}
		}
	}

	// Collect Gateway API routes, Istio VirtualServices, Traefik IngressRoutes, Contour HTTPProxies & Knative Services.
	collectDynamicEntries(ctx, cache, allowedNS, &snap)

	// Collect Operator Data CRs (CloudNativePG Cluster, Strimzi Kafka, Altinity ClickHouse).
	collectOperatorDataCRs(ctx, cache, allowedNS, &snap)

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
	// available on the cluster (strict short timeout so clusters without traffic stay fast).
	if includeTraffic {
		enrichSnapshotWithTraffic(ctx, conn, allowedNS, namespaces, since, &snap)
	}

	return architecture.Build(snap), nil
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
		return
	}
	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()

	// Use RecentSources so we don't trigger expensive re-detection on every click.
	sources, err := manager.RecentSources(ctx, 5*time.Minute)
	if err != nil || sources == nil {
		return
	}
	active := sources.Active
	if active == "" {
		// Pick the first available native source if any.
		for _, src := range sources.Detected {
			if src.Status == "available" {
				active = src.Name
				break
			}
		}
	}
	if active == "" {
		return
	}
	// For gRPC/relay sources (Hubble, Calico) ensure the port-forward is connected first.
	// Prometheus-backed sources (Istio, Caretta, Beyla) query via the metrics store and
	// do not require a traffic-manager Connect() to succeed.
	if active == "hubble" || active == "calico" {
		if info := manager.GetConnectionInfo(); info == nil || !info.Connected {
			_, _ = manager.Connect(ctx)
		}
	}

	if since <= 0 {
		since = 15 * time.Minute
	}
	opts := traffic.FlowOptions{
		Since:       since,
		Limit:       2000,
		ExcludeHost: true,
	}
	if len(namespaces) == 1 {
		opts.Namespace = namespaces[0]
	}

	resp, err := manager.GetFlows(ctx, opts)
	if err != nil || resp == nil {
		return
	}
	snap.TrafficSource = resp.Source
	if snap.TrafficSource == "" {
		snap.TrafficSource = active
	}

	flows := resolveFlowWorkloads(conn.ResourceCache(), resp.Flows)
	// Aggregate before converting so we pass compact workload-to-workload edges.
	graphFlows := traffic.GraphFlows(flows)
	agg := traffic.AggregateFlows(graphFlows)
	for _, a := range agg {
		if allowedNS != nil {
			srcOK := a.Source.Namespace != "" && allowedNS[a.Source.Namespace]
			dstOK := a.Destination.Namespace != "" && allowedNS[a.Destination.Namespace]
			if !srcOK && !dstOK {
				continue
			}
		}
		snap.Flows = append(snap.Flows, architecture.FlowInput{
			SourceKind:      a.Source.Kind,
			SourceNamespace: a.Source.Namespace,
			SourceName:      a.Source.Name,
			SourceWorkload:  a.Source.Workload,
			SourceIP:        a.Source.IP,
			DestKind:        a.Destination.Kind,
			DestNamespace:   a.Destination.Namespace,
			DestName:        a.Destination.Name,
			DestWorkload:    a.Destination.Workload,
			DestIP:          a.Destination.IP,
			Protocol:        a.Protocol,
			L7Protocol:      a.L7Protocol,
			Port:            a.Port,
			Connections:     a.Connections,
			FlowCount:       a.FlowCount,
			BytesSent:       a.BytesSent,
			BytesRecv:       a.BytesRecv,
			RequestRate:     a.RequestRate,
			ErrorRate:       a.ErrorRate,
			LatencyP95Ms:    a.LatencyP95Ms,
			LikelyOverlay:   a.LikelyOverlay,
		})
	}
}

var reTraefikHost = regexp.MustCompile(`(?i)Host(?:SNI)?\(\s*` + "`" + `([^` + "`" + `]+)` + "`")

func collectDynamicEntries(ctx context.Context, cache *k8s.ResourceCache, allowedNS map[string]bool, snap *architecture.Snapshot) {
	// 1. Gateway API routes: HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute
	for _, routeKind := range []string{"HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute"} {
		routes, err := cache.ListDynamicReadOnlyWithGroup(ctx, routeKind, "", "gateway.networking.k8s.io")
		if err != nil {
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
				k := ref.Ref.Namespace + "/" + ref.Ref.Name
				if seenTarget[k] {
					continue
				}
				seenTarget[k] = true
				targets = append(targets, architecture.EntryTarget{
					ServiceNamespace: ref.Ref.Namespace,
					ServiceName:      ref.Ref.Name,
					Port:             extractGatewayBackendPort(u, ref.Ref.Name),
				})
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Kind:      routeKind,
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    "healthy",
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
					Kind:      "VirtualService",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    "healthy",
					Labels:    u.GetLabels(),
				})
			}
		}
	}

	// 3. Traefik IngressRoute / IngressRouteTCP / IngressRouteUDP (traefik.io preferred over legacy traefik.containo.us).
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
				for _, ref := range configrefs.TraefikBackendReferences(u) {
					if ref.Ref.Name == "" {
						continue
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
				if len(targets) > 0 {
					snap.Entries = append(snap.Entries, architecture.EntryInput{
						Kind:      routeKind,
						Namespace: u.GetNamespace(),
						Name:      u.GetName(),
						Hosts:     hosts,
						Targets:   targets,
						Status:    "healthy",
						Labels:    u.GetLabels(),
					})
				}
			}
		}
	}

	// 4. Contour HTTPProxy (projectcontour.io)
	if proxies, err := cache.ListDynamicReadOnlyWithGroup(ctx, "HTTPProxy", "", "projectcontour.io"); err == nil {
		for _, u := range proxies {
			if !nsAllowed(allowedNS, u.GetNamespace()) {
				continue
			}
			fqdn, _, _ := unstructured.NestedString(u.Object, "spec", "virtualhost", "fqdn")
			var hosts []string
			if fqdn != "" {
				hosts = []string{fqdn}
			}
			var targets []architecture.EntryTarget
			seenTarget := map[string]bool{}
			for _, ref := range configrefs.ContourBackendReferences(u) {
				if ref.Ref.Name == "" {
					continue
				}
				k := ref.Ref.Namespace + "/" + ref.Ref.Name
				if seenTarget[k] {
					continue
				}
				seenTarget[k] = true
				targets = append(targets, architecture.EntryTarget{
					ServiceNamespace: ref.Ref.Namespace,
					ServiceName:      ref.Ref.Name,
					NonServiceRef:    ref.Ref.Kind != "" && ref.Ref.Kind != "Service",
				})
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, architecture.EntryInput{
					Kind:      "HTTPProxy",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    "healthy",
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
					Kind:      "KnativeService",
					Namespace: ns,
					Name:      name,
					Hosts:     hosts,
					Targets:   targets,
					Status:    "healthy",
					Labels:    ksvc.GetLabels(),
				})
			}
		}
	}
}

func extractGatewayBackendPort(route *unstructured.Unstructured, svcName string) int {
	rules, ok, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if !ok {
		return 0
	}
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
			if name == svcName {
				port, _, _ := unstructured.NestedInt64(bm, "port")
				if port > 0 {
					return int(port)
				}
			}
		}
	}
	return 0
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
			managedBy, mKind, mName := extractManagedBy(k)
			snap.OperatorCRs = append(snap.OperatorCRs, architecture.OperatorCRInput{
				Group:          "kafka.strimzi.io",
				Kind:           "Kafka",
				Namespace:      k.GetNamespace(),
				Name:           k.GetName(),
				Tech:           "kafka",
				Instances:      int(replicas),
				ReadyInstances: int(replicas),
				Status:         "healthy",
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
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, convertContainer(c, true))
		}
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
	"*":                              true,
	"customresourcedefinitions":      true,
	"nodes":                          true,
	"validatingwebhookconfigurations": true,
	"mutatingwebhookconfigurations":  true,
	"clusterroles":                   true,
	"clusterrolebindings":            true,
	"ingresses":                      true,
	"gateways":                       true,
	"networkpolicies":                true,
	"persistentvolumes":              true,
	"storageclasses":                 true,
	"deployments":                    true,
	"statefulsets":                   true,
	"daemonsets":                     true,
	"replicasets":                    true,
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
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil && ef.ConfigMapRef.Name != "" {
			envCMs = append(envCMs, ef.ConfigMapRef.Name)
		}
		if ef.SecretRef != nil && ef.SecretRef.Name != "" {
			envSecs = append(envSecs, ef.SecretRef.Name)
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
