package architecture

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/traffic"
	archmodel "github.com/skyhook-io/radar/pkg/architecture"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func enrichSnapshotWithTraffic(
	parentCtx context.Context,
	conn *k8s.Connection,
	allowedNS map[string]bool,
	namespaces []string,
	since time.Duration,
	snap *archmodel.Snapshot,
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

	flows := traffic.ResolveFlowWorkloads(conn.ResourceCache(), resp.Flows)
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
	// Partition by (Source.WorkloadKind, Destination.WorkloadKind) before aggregation so
	// same-named workloads of different kinds (e.g. Deployment/api vs CronJob/api) never merge.
	flowsByKindPair := make(map[string][]traffic.Flow)
	kindPairKeys := make([]string, 0, 4)
	for _, gf := range graphFlows {
		kp := gf.Source.WorkloadKind + "|" + gf.Destination.WorkloadKind
		if _, seen := flowsByKindPair[kp]; !seen {
			kindPairKeys = append(kindPairKeys, kp)
		}
		flowsByKindPair[kp] = append(flowsByKindPair[kp], gf)
	}
	sort.Strings(kindPairKeys)
	var agg []traffic.AggregatedFlow
	for _, kp := range kindPairKeys {
		agg = append(agg, traffic.AggregateFlows(flowsByKindPair[kp])...)
	}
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
		srcName := a.Source.Name
		if a.Source.DNSName != "" {
			srcName = a.Source.DNSName
		}
		dstName := a.Destination.Name
		if a.Destination.DNSName != "" {
			dstName = a.Destination.DNSName
		}
		snap.Flows = append(snap.Flows, archmodel.FlowInput{
			SourceKind:         a.Source.Kind,
			SourceNamespace:    a.Source.Namespace,
			SourceName:         srcName,
			SourceWorkload:     a.Source.Workload,
			SourceWorkloadKind: a.Source.WorkloadKind,
			SourceIP:           a.Source.IP,
			DestKind:           a.Destination.Kind,
			DestNamespace:      a.Destination.Namespace,
			DestName:           dstName,
			DestWorkload:       a.Destination.Workload,
			DestWorkloadKind:   a.Destination.WorkloadKind,
			DestIP:             a.Destination.IP,
			Protocol:           a.Protocol,
			L7Protocol:         a.L7Protocol,
			Port:               a.Port,
			Connections:        a.Connections,
			RequestRate:        a.RequestRate,
			ErrorRate:          a.ErrorRate,
			LatencyP95Ms:       a.LatencyP95Ms,
			DirectionUnknown:   a.DirectionUnknown,
			LikelyOverlay:      a.LikelyOverlay,
		})
	}
	// Mirror traffic_handlers.go: suppress partial/cluster warnings when RBAC
	// namespace filtering removed every flow so excluded traffic isn't disclosed.
	filteredEverythingOut := len(snap.Flows) == 0 && len(resp.Flows) > 0
	suppressWarning := (resp.WarningKind == traffic.WarningPartial || resp.WarningKind == traffic.WarningCluster) && filteredEverythingOut
	if resp.Warning != "" && !suppressWarning {
		snap.PartialReasons = append(snap.PartialReasons, fmt.Sprintf("Live traffic (%s): %s", snap.TrafficSource, resp.Warning))
	}
	// Derive traffic status and truncation from source-reported coverage metadata
	// (CoveredSince / FlowLimit, e.g. Hubble per-node flow caps) rather than an arbitrary
	// total-flow count heuristic, and only when authorized flows are present.
	if len(snap.Flows) > 0 {
		if resp.CoveredSince != nil || resp.FlowLimit > 0 {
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

// listArchDynamic enforces Radar's read policy at the architecture dynamic collection
// boundary: any resource gated behind RequiresExactNamespaceAccess (e.g. Secrets,
// Roles, protected operator CRs) is refused before touching the dynamic informer cache.
func listArchDynamic(ctx context.Context, cache *k8s.ResourceCache, kind, group string) ([]*unstructured.Unstructured, error) {
	if cache == nil {
		return nil, nil
	}
	if conn := k8s.BoundOrCurrent(ctx); conn != nil {
		if disc := conn.Discovery(); disc != nil {
			if gvr, ok := disc.GetGVRWithGroup(kind, group); ok && k8s.RequiresExactNamespaceAccess(gvr) {
				return nil, fmt.Errorf("architecture collector refused exact-access resource %v", gvr)
			}
		}
	}
	return cache.ListDynamicReadOnlyWithGroup(ctx, kind, "", group)
}

func collectDynamicEntries(ctx context.Context, cache *k8s.ResourceCache, allowedNS map[string]bool, snap *archmodel.Snapshot) {
	// 1. Gateway API routes: HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute
	gatewayRouteProto := map[string]string{
		"HTTPRoute": "HTTP",
		"GRPCRoute": "gRPC",
		"TCPRoute":  "TCP",
		"TLSRoute":  "TLS",
		"UDPRoute":  "UDP",
	}
	for _, routeKind := range []string{"HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute"} {
		routes, err := listArchDynamic(ctx, cache, routeKind, "gateway.networking.k8s.io")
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
			targets := extractGatewayBackendTargets(u, gatewayRouteProto[routeKind])
			if len(targets) > 0 {
				routeStatus, routeAccepted, routeRejected := extractGatewayRouteStatusAndRejected(u)
				snap.Entries = append(snap.Entries, archmodel.EntryInput{
					Group:     "gateway.networking.k8s.io",
					Kind:      routeKind,
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    routeStatus,
					Accepted:  routeAccepted,
					Rejected:  routeRejected,
				})
			}
		}
	}

	// 2. Istio VirtualService — ONLY external gateway-bound ones (never internal "mesh"-only rules).
	if vss, err := listArchDynamic(ctx, cache, "VirtualService", "networking.istio.io"); err != nil {
		noteDynamicReadError("VirtualService", err, snap)
	} else {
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
			seenHost := map[string]bool{}
			for _, h := range rawHosts {
				h = strings.TrimSpace(h)
				if h != "" && !seenHost[h] {
					seenHost[h] = true
					hosts = append(hosts, h)
				}
			}
			var targets []archmodel.EntryTarget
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
				targets = append(targets, archmodel.EntryTarget{
					ServiceNamespace: dest.Ref.Namespace,
					ServiceName:      dest.Ref.Name,
				})
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, archmodel.EntryInput{
					Group:     "networking.istio.io",
					Kind:      "VirtualService",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
				})
			}
		}
	}

	// 3. Traefik IngressRoute / IngressRouteTCP / IngressRouteUDP (traefik.io preferred over legacy traefik.containo.us).
	// Also index TraefikService objects so weighted/mirroring routes expand to their backing Services.
	traefikServices := map[string]*unstructured.Unstructured{}
	for _, group := range []string{"traefik.io", "traefik.containo.us"} {
		if tsvcs, err := listArchDynamic(ctx, cache, "TraefikService", group); err == nil {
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
			routes, err := listArchDynamic(ctx, cache, routeKind, group)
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

				// Detect spec.tls BEFORE populating targets so IngressRoute with TLS emits "HTTPS"
				// instead of hardcoded "HTTP" shadowing HasTLS.
				_, hasTLS, _ := unstructured.NestedMap(u.Object, "spec", "tls")
				routeProto := traefikRouteProto[routeKind]
				if routeKind == "IngressRoute" && hasTLS {
					routeProto = "HTTPS"
				}

				var hosts []string
				hostSeen := map[string]bool{}
				var targets []archmodel.EntryTarget
				seenTarget := map[string]bool{}

				addTraefikTarget := func(host, svcNS, svcName string, port int, nonSvc bool, targetGroup, targetKind string) {
					if svcName == "" {
						return
					}
					k := fmt.Sprintf("%s|%t|%s|%s|%s/%s:%d", host, nonSvc, targetGroup, targetKind, svcNS, svcName, port)
					if seenTarget[k] {
						return
					}
					seenTarget[k] = true
					targets = append(targets, archmodel.EntryTarget{
						Host:             host,
						ServiceNamespace: svcNS,
						ServiceName:      svcName,
						Port:             port,
						Protocol:         routeProto,
						NonServiceRef:    nonSvc,
						TargetGroup:      targetGroup,
						TargetKind:       targetKind,
					})
				}
				var expandTraefikService func(obj *unstructured.Unstructured, host string, visited map[string]bool, depth int)
				expandTraefikService = func(obj *unstructured.Unstructured, host string, visited map[string]bool, depth int) {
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
								if !visited[tsKey] {
									visited[tsKey] = true
									expandTraefikService(tsObj, host, visited, depth+1)
								}
								continue
							}
						}
						nonSvc := ref.Ref.Kind != "" && ref.Ref.Kind != "Service"
						var tg, tk string
						if nonSvc {
							tg = ref.Ref.Group
							tk = ref.Ref.Kind
						}
						addTraefikTarget(host, ref.Ref.Namespace, ref.Ref.Name, 0, nonSvc, tg, tk)
					}
				}

				if routeList, ok, _ := unstructured.NestedSlice(u.Object, "spec", "routes"); ok {
					for _, raw := range routeList {
						rm, ok := raw.(map[string]any)
						if !ok {
							continue
						}
						match, _, _ := unstructured.NestedString(rm, "match")
						var routeHosts []string
						routeHostSeen := map[string]bool{}
						for _, m := range reTraefikHost.FindAllStringSubmatch(match, -1) {
							h := strings.TrimSpace(m[1])
							if h != "" {
								if !hostSeen[h] {
									hostSeen[h] = true
									hosts = append(hosts, h)
								}
								if !routeHostSeen[h] {
									routeHostSeen[h] = true
									routeHosts = append(routeHosts, h)
								}
							}
						}
						hostBindings := routeHosts
						if len(hostBindings) == 0 {
							hostBindings = []string{""}
						}
						if svcList, ok, _ := unstructured.NestedSlice(rm, "services"); ok {
							for _, rawS := range svcList {
								sm, ok := rawS.(map[string]any)
								if !ok {
									continue
								}
								sName, _, _ := unstructured.NestedString(sm, "name")
								if sName == "" {
									continue
								}
								sNS, _, _ := unstructured.NestedString(sm, "namespace")
								if sNS == "" {
									sNS = u.GetNamespace()
								}
								sKind, _, _ := unstructured.NestedString(sm, "kind")
								var sPort int
								if rawPort, hasP, _ := unstructured.NestedFieldNoCopy(sm, "port"); hasP {
									if p, okInt := rawPort.(int64); okInt && p > 0 {
										sPort = int(p)
									}
								}
								for _, hb := range hostBindings {
									if sKind == "TraefikService" {
										tsKey := sNS + "/" + sName
										if tsObj := traefikServices[tsKey]; tsObj != nil {
											expandTraefikService(tsObj, hb, map[string]bool{tsKey: true}, 1)
											continue
										}
									}
									nonSvc := sKind != "" && sKind != "Service"
									var tg, tk string
									if nonSvc {
										tk = sKind
										if sKind == "TraefikService" {
											tg = group
										}
									}
									addTraefikTarget(hb, sNS, sName, sPort, nonSvc, tg, tk)
								}
							}
						}
					}
				}
				if len(targets) == 0 {
					expandTraefikService(u, "", map[string]bool{}, 0)
				}
				if len(targets) > 0 {
					snap.Entries = append(snap.Entries, archmodel.EntryInput{
						Group:     group,
						Kind:      routeKind,
						Namespace: u.GetNamespace(),
						Name:      u.GetName(),
						Hosts:     hosts,
						Targets:   targets,
						HasTLS:    hasTLS,
					})
				}
			}
		}
	}

	// 4. Contour HTTPProxy (projectcontour.io): emit Public Entries only for root
	// HTTPProxies (those with spec.virtualhost.fqdn) and recursively expand spec.includes
	// delegated child HTTPProxies so cross-namespace routes stay attached to their host.
	if proxies, err := listArchDynamic(ctx, cache, "HTTPProxy", "projectcontour.io"); err != nil {
		noteDynamicReadError("HTTPProxy", err, snap)
	} else {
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
			tlsMap, hasTLS, _ := unstructured.NestedMap(u.Object, "spec", "virtualhost", "tls")
			hasTLS = hasTLS && len(tlsMap) > 0
			var targets []archmodel.EntryTarget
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
					k := ref.Ref.Group + "/" + ref.Ref.Kind + "/" + ref.Ref.Namespace + "/" + ref.Ref.Name
					if seenTarget[k] {
						continue
					}
					seenTarget[k] = true
					var tg, tk string
					if nonSvc {
						tg = ref.Ref.Group
						tk = ref.Ref.Kind
					}
					targets = append(targets, archmodel.EntryTarget{
						ServiceNamespace: ref.Ref.Namespace,
						ServiceName:      ref.Ref.Name,
						NonServiceRef:    nonSvc,
						TargetGroup:      tg,
						TargetKind:       tk,
					})
				}
			}
			expandProxy(u, 0)
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, archmodel.EntryInput{
					Group:     "projectcontour.io",
					Kind:      "HTTPProxy",
					Namespace: u.GetNamespace(),
					Name:      u.GetName(),
					Hosts:     []string{fqdn},
					Targets:   targets,
					HasTLS:    hasTLS,
				})
			}
		}
	}

	// 5. Knative Serving (Service + DomainMapping): emit a Public Entry only when externally
	// exposed (not cluster-local, or explicitly mapped by a DomainMapping), pointing to the
	// active revision's private Service so it links cleanly to the underlying revision Deployment.
	if ksvcs, err := listArchDynamic(ctx, cache, "Service", "serving.knative.dev"); err == nil && len(ksvcs) > 0 {
		domainMappings := map[string][]string{}
		if dms, err := listArchDynamic(ctx, cache, "DomainMapping", "serving.knative.dev"); err == nil {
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
			var targets []archmodel.EntryTarget
			for _, revSvc := range knativeServingRevisionServices(ksvc) {
				targets = append(targets, archmodel.EntryTarget{
					ServiceNamespace: ns,
					ServiceName:      revSvc,
				})
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, archmodel.EntryInput{
					Group:     "serving.knative.dev",
					Kind:      "Service",
					Namespace: ns,
					Name:      name,
					Hosts:     hosts,
					Targets:   targets,
				})
			}
		}
	}

	// 6. OpenShift Route (route.openshift.io): spec.host / status.ingress[].host + spec.to / alternateBackends.
	if routes, err := listArchDynamic(ctx, cache, "Route", "route.openshift.io"); err != nil {
		noteDynamicReadError("Route", err, snap)
	} else {
		for _, u := range routes {
			ns := u.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			var hosts []string
			hostSeen := map[string]bool{}
			addHost := func(h string) {
				h = strings.TrimSpace(h)
				if h != "" && !hostSeen[h] {
					hostSeen[h] = true
					hosts = append(hosts, h)
				}
			}
			if specHost, _, _ := unstructured.NestedString(u.Object, "spec", "host"); specHost != "" {
				addHost(specHost)
			}
			_, hasTLS, _ := unstructured.NestedMap(u.Object, "spec", "tls")
			proto := "HTTP"
			if hasTLS {
				proto = "HTTPS"
			}
			path, _, _ := unstructured.NestedString(u.Object, "spec", "path")
			rawTargetPort, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "port", "targetPort")
			var targets []archmodel.EntryTarget
			seenTarget := map[string]bool{}
			addRouteTarget := func(m map[string]any) {
				kind, _ := m["kind"].(string)
				name, _ := m["name"].(string)
				if name == "" {
					return
				}
				nonSvc := kind != "" && kind != "Service"
				k := kind + "/" + name
				if seenTarget[k] {
					return
				}
				seenTarget[k] = true
				var svcPort int
				var tk string
				if nonSvc {
					tk = kind
				} else {
					svcPort = resolveServicePortForTargetPort(cache, ns, name, rawTargetPort)
				}
				targets = append(targets, archmodel.EntryTarget{
					ServiceNamespace: ns,
					ServiceName:      name,
					Port:             svcPort,
					Protocol:         proto,
					Path:             path,
					NonServiceRef:    nonSvc,
					TargetKind:       tk,
				})
			}
			if toMap, ok, _ := unstructured.NestedMap(u.Object, "spec", "to"); ok {
				addRouteTarget(toMap)
			}
			if altList, ok, _ := unstructured.NestedSlice(u.Object, "spec", "alternateBackends"); ok {
				for _, rawAlt := range altList {
					if am, ok := rawAlt.(map[string]any); ok {
						addRouteTarget(am)
					}
				}
			}
			var sawAdmittedTrue, sawAdmittedFalse bool
			if ingList, ok, _ := unstructured.NestedSlice(u.Object, "status", "ingress"); ok {
				for _, rawIng := range ingList {
					im, ok := rawIng.(map[string]any)
					if !ok {
						continue
					}
					if h, _ := im["host"].(string); h != "" {
						addHost(h)
					}
					if conds, ok, _ := unstructured.NestedSlice(im, "conditions"); ok {
						for _, rawC := range conds {
							cm, ok := rawC.(map[string]any)
							if !ok {
								continue
							}
							if cm["type"] == "Admitted" {
								if cm["status"] == "True" {
									sawAdmittedTrue = true
								} else if cm["status"] == "False" {
									sawAdmittedFalse = true
								}
							}
						}
					}
				}
			}
			routeStatus := ""
			accepted := sawAdmittedTrue
			rejected := sawAdmittedFalse && !sawAdmittedTrue
			if sawAdmittedFalse {
				routeStatus = "unhealthy"
			} else if sawAdmittedTrue {
				routeStatus = "healthy"
			}
			if len(targets) > 0 {
				snap.Entries = append(snap.Entries, archmodel.EntryInput{
					Group:     "route.openshift.io",
					Kind:      "Route",
					Namespace: ns,
					Name:      u.GetName(),
					Hosts:     hosts,
					Targets:   targets,
					Status:    routeStatus,
					Accepted:  accepted,
					Rejected:  rejected,
					HasTLS:    hasTLS,
				})
			}
		}
	}
}

// extractLoadBalancerIngress extracts deduplicated assigned hostnames and IPs from
// a LoadBalancer Service's status.loadBalancer.ingress[].
func extractLoadBalancerIngress(svc *corev1.Service) []string {
	if svc == nil || svc.Spec.Type != corev1.ServiceTypeLoadBalancer || len(svc.Status.LoadBalancer.Ingress) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool, len(svc.Status.LoadBalancer.Ingress))
	for _, ing := range svc.Status.LoadBalancer.Ingress {
		if h := strings.TrimSpace(ing.Hostname); h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
		if ip := strings.TrimSpace(ing.IP); ip != "" && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}

// knativeServingRevisionServices returns the active revision private Kubernetes Service names
// ("<rev>-private") for a Knative Serving Service, falling back to latestReadyRevisionName.
func knativeServingRevisionServices(ksvc *unstructured.Unstructured) []string {
	var svcs []string
	seenRev := map[string]bool{}
	if trafficList, ok, _ := unstructured.NestedSlice(ksvc.Object, "status", "traffic"); ok {
		for _, item := range trafficList {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rev, _, _ := unstructured.NestedString(tm, "revisionName")
			// Per Knative Serving TrafficTarget spec, an omitted percent is treated as 0% (e.g. tagged candidate).
			if pct, hasPct, _ := unstructured.NestedInt64(tm, "percent"); !hasPct || pct <= 0 {
				continue
			}
			if rev != "" && !seenRev[rev] {
				seenRev[rev] = true
				svcs = append(svcs, rev+"-private")
			}
		}
	}
	if len(svcs) == 0 {
		if latest, _, _ := unstructured.NestedString(ksvc.Object, "status", "latestReadyRevisionName"); latest != "" {
			svcs = append(svcs, latest+"-private")
		}
	}
	return svcs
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

// extractGatewayBackendTargets collects every distinct (backendRef, port) destination
// directly from spec.rules[].backendRefs[] so multi-port references to the same Service
// are all preserved and non-Service backendRefs retain their API group and kind.
func extractGatewayBackendTargets(route *unstructured.Unstructured, proto string) []archmodel.EntryTarget {
	rules, ok, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if !ok {
		return nil
	}
	routeNS := route.GetNamespace()
	var targets []archmodel.EntryTarget
	seen := map[string]bool{}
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
			if name == "" {
				continue
			}
			bns := configrefs.GatewayRefNamespace(bm, routeNS)
			var port int
			if rawPort, hasP, _ := unstructured.NestedFieldNoCopy(bm, "port"); hasP {
				switch p := rawPort.(type) {
				case int64:
					if p > 0 {
						port = int(p)
					}
				case int:
					if p > 0 {
						port = p
					}
				case float64:
					if p > 0 {
						port = int(p)
					}
				}
			}
			isSvc := configrefs.GatewayBackendIsService(bm)
			var targetGroup, targetKind string
			if !isSvc {
				targetGroup, _ = bm["group"].(string)
				targetKind, _ = bm["kind"].(string)
			}
			k := fmt.Sprintf("%t|%s|%s|%s/%s:%d", !isSvc, targetGroup, targetKind, bns, name, port)
			if seen[k] {
				continue
			}
			seen[k] = true
			targets = append(targets, archmodel.EntryTarget{
				ServiceNamespace: bns,
				ServiceName:      name,
				Port:             port,
				Protocol:         proto,
				NonServiceRef:    !isSvc,
				TargetGroup:      targetGroup,
				TargetKind:       targetKind,
			})
		}
	}
	return targets
}

// resolveServicePortForTargetPort resolves an OpenShift Route spec.port.targetPort
// (numeric pod targetPort or named Service port (`ServicePort.Name`)) against the referenced
// core/v1 Service and returns the matching ServicePort.Port (never the raw pod port).
// Returns 0 when the Service is unavailable or no port matches.
func resolveServicePortForTargetPort(cache *k8s.ResourceCache, ns, svcName string, rawTargetPort any) int {
	if rawTargetPort == nil || cache == nil || cache.Services() == nil || svcName == "" {
		return 0
	}
	svc, err := cache.Services().Services(ns).Get(svcName)
	if err != nil || svc == nil {
		return 0
	}
	var wantInt int
	var wantStr string
	switch v := rawTargetPort.(type) {
	case int64:
		wantInt = int(v)
	case int:
		wantInt = v
	case float64:
		wantInt = int(v)
	case string:
		wantStr = strings.TrimSpace(v)
	default:
		return 0
	}
	if wantInt > 0 {
		for _, sp := range svc.Spec.Ports {
			if int(sp.TargetPort.IntVal) == wantInt || (sp.TargetPort.IntVal == 0 && sp.TargetPort.StrVal == "" && int(sp.Port) == wantInt) {
				return int(sp.Port)
			}
		}
		return 0
	}
	if wantStr != "" {
		// Per OpenShift Route v1 and Kubernetes EndpointPort semantics, a named
		// Route targetPort resolves against EndpointPort names, which match the
		// Service's port name (sp.Name), not the pod container port targetPort name.
		for _, sp := range svc.Spec.Ports {
			if sp.Name == wantStr {
				return int(sp.Port)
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
			actual, ok := p.Labels[k]
			if !ok || actual != v {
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

func noteDynamicReadError(kind string, err error, snap *archmodel.Snapshot) {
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
	snap *archmodel.Snapshot,
) {
	rollouts, err := listArchDynamic(ctx, cache, "Rollout", "argoproj.io")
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
		var containers []archmodel.ContainerInput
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
				var envs []archmodel.EnvInput
				if rawEnvs, ok, _ := unstructured.NestedSlice(cm, "env"); ok {
					for _, re := range rawEnvs {
						em, ok := re.(map[string]any)
						if !ok {
							continue
						}
						ename, _, _ := unstructured.NestedString(em, "name")
						eval, _, _ := unstructured.NestedString(em, "value")
						ei := archmodel.EnvInput{Name: ename, Value: eval}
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
				var envCMs, envSecs []archmodel.EnvFromRef
				if rawEF, ok, _ := unstructured.NestedSlice(cm, "envFrom"); ok {
					for _, ref := range rawEF {
						efm, ok := ref.(map[string]any)
						if !ok {
							continue
						}
						prefix, _, _ := unstructured.NestedString(efm, "prefix")
						if cmName, _, _ := unstructured.NestedString(efm, "configMapRef", "name"); cmName != "" {
							envCMs = append(envCMs, archmodel.EnvFromRef{
								Name:   cmName,
								Prefix: prefix,
							})
						}
						if secName, _, _ := unstructured.NestedString(efm, "secretRef", "name"); secName != "" {
							envSecs = append(envSecs, archmodel.EnvFromRef{
								Name:   secName,
								Prefix: prefix,
							})
						}
					}
				}
				cmd, _, _ := unstructured.NestedStringSlice(cm, "command")
				args, _, _ := unstructured.NestedStringSlice(cm, "args")
				containers = append(containers, archmodel.ContainerInput{
					Name:              cname,
					Image:             cimg,
					IsSidecar:         isNativeSidecar,
					IsInit:            isInitList && !isNativeSidecar,
					Ports:             ports,
					Env:               envs,
					EnvFromConfigMaps: envCMs,
					EnvFromSecrets:    envSecs,
					Command:           cmd,
					Args:              args,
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
		var mountedCMs []string
		var mountedSecrets []string
		seenCMVol := map[string]bool{}
		seenSecVol := map[string]bool{}
		cmAllKeys := map[string]bool{}
		cmSelectedKeys := map[string][]string{}
		addMountedCM := func(name string, rawItems []any) {
			if name == "" {
				return
			}
			if !seenCMVol[name] {
				seenCMVol[name] = true
				mountedCMs = append(mountedCMs, name)
			}
			if len(rawItems) == 0 {
				cmAllKeys[name] = true
				return
			}
			for _, ri := range rawItems {
				im, ok := ri.(map[string]any)
				if !ok {
					continue
				}
				if k, _ := im["key"].(string); k != "" && !slices.Contains(cmSelectedKeys[name], k) {
					cmSelectedKeys[name] = append(cmSelectedKeys[name], k)
				}
			}
		}
		addMountedSec := func(name string) {
			if name != "" && !seenSecVol[name] {
				seenSecVol[name] = true
				mountedSecrets = append(mountedSecrets, name)
			}
		}
		if vols, ok, _ := unstructured.NestedSlice(r.Object, "spec", "template", "spec", "volumes"); ok {
			for _, rv := range vols {
				vm, ok := rv.(map[string]any)
				if !ok {
					continue
				}
				if cmName, _, _ := unstructured.NestedString(vm, "configMap", "name"); cmName != "" {
					rawItems, _, _ := unstructured.NestedSlice(vm, "configMap", "items")
					addMountedCM(cmName, rawItems)
				}
				if sn, _, _ := unstructured.NestedString(vm, "secret", "secretName"); sn != "" {
					addMountedSec(sn)
				}
				if srcs, ok, _ := unstructured.NestedSlice(vm, "projected", "sources"); ok {
					for _, rs := range srcs {
						sm, ok := rs.(map[string]any)
						if !ok {
							continue
						}
						if cmName, _, _ := unstructured.NestedString(sm, "configMap", "name"); cmName != "" {
							rawItems, _, _ := unstructured.NestedSlice(sm, "configMap", "items")
							addMountedCM(cmName, rawItems)
						}
						if sn, _, _ := unstructured.NestedString(sm, "secret", "name"); sn != "" {
							addMountedSec(sn)
						}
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
		workloadRefName, _, _ := unstructured.NestedString(r.Object, "spec", "workloadRef", "name")
		usesWorkloadRef := workloadRefName != ""
		saName, _, _ := unstructured.NestedString(r.Object, "spec", "template", "spec", "serviceAccountName")
		var hasOpRBAC bool
		var opRole string
		if saName != "" || !usesWorkloadRef {
			hasOpRBAC, opRole = saOpCheck.check(ns, saName)
		}
		managedBy := extractManagedBy(r)
		snap.Workloads = append(snap.Workloads, archmodel.WorkloadInput{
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
			MountedConfigMaps:      mountedCMs,
			MountedConfigMapKeys:   mountedCMKeys,
			MountedSecrets:         mountedSecrets,
			ServiceAccountName:     saName,
			UsesWorkloadRef:        usesWorkloadRef,
			HasHPA:                 hpaTargets[ns+"/Rollout/"+r.GetName()],
			ManagedBy:              managedBy,
			HasClusterOperatorRBAC: hasOpRBAC,
			ClusterOperatorRole:    opRole,
		})
	}
}

func collectOperatorDataCRs(ctx context.Context, cache *k8s.ResourceCache, allowedNS map[string]bool, snap *archmodel.Snapshot) {
	// CloudNativePG Clusters + Poolers
	poolersByCluster := map[string][]string{}
	if poolers, err := listArchDynamic(ctx, cache, "Pooler", "postgresql.cnpg.io"); err == nil {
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
	if clusters, err := listArchDynamic(ctx, cache, "Cluster", "postgresql.cnpg.io"); err == nil {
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
			managedBy := extractManagedBy(c)
			assoc := append([]string(nil), poolersByCluster[c.GetNamespace()+"/"+c.GetName()]...)
			// Also associate standard CNPG pooler deployment names "<name>-pooler-rw" / "<name>-pooler-ro"
			assoc = append(assoc, c.GetName()+"-pooler-rw", c.GetName()+"-pooler-ro")
			snap.OperatorCRs = append(snap.OperatorCRs, archmodel.OperatorCRInput{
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
				AssociatedNames: assoc,
			})
		}
	}

	// Strimzi Kafka
	if kafkas, err := listArchDynamic(ctx, cache, "Kafka", "kafka.strimzi.io"); err == nil {
		for _, k := range kafkas {
			if !nsAllowed(allowedNS, k.GetNamespace()) {
				continue
			}
			replicas, _, _ := unstructured.NestedInt64(k.Object, "spec", "kafka", "replicas")
			status := "neutral"
			var inst, readyInst int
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
							if replicas > 0 {
								inst = int(replicas)
								readyInst = int(replicas)
							}
						} else if cstatus == "False" {
							status = "degraded"
						}
					} else if ctype == "NotReady" && cstatus == "True" {
						status = "unhealthy"
					}
				}
			}
			managedBy := extractManagedBy(k)
			snap.OperatorCRs = append(snap.OperatorCRs, archmodel.OperatorCRInput{
				Group:          "kafka.strimzi.io",
				Kind:           "Kafka",
				Namespace:      k.GetNamespace(),
				Name:           k.GetName(),
				Tech:           "kafka",
				Instances:      inst,
				ReadyInstances: readyInst,
				Status:         status,
				Labels:         k.GetLabels(),
				Annotations:    k.GetAnnotations(),
				ManagedBy:      managedBy,
				AssociatedNames: []string{
					k.GetName() + "-kafka",
					k.GetName() + "-zookeeper",
					k.GetName() + "-entity-operator",
				},
			})
		}
	}

	// Additional popular Data Store Operator CRs (RabbitMQ, MongoDB, Redis, Elasticsearch, OpenSearch).
	// ListDynamicReadOnlyWithGroup skips non-installed CRDs in O(1) via discovery cache.
	// Owned StatefulSets/Deployments fold into these CRs strictly via controller OwnerReference
	// (including OwnerGroup) in builder.go, which also supplies real observed replica counts when
	// the CR itself does not expose a direct ready-replica field.
	type genericDataOp struct {
		group     string
		kind      string
		tech      string
		svcSuffix []string
		svcPrefix []string
	}
	extraOps := []genericDataOp{
		{
			group: "rabbitmq.com", kind: "RabbitmqCluster", tech: "rabbitmq",
			svcSuffix: []string{"-nodes"},
		},
		{
			group: "mongodbcommunity.mongodb.com", kind: "MongoDBCommunity", tech: "mongodb",
			// currentMongoDBMembers is a membership count, not pod readiness; leave CR counts at 0
			// so builder.go rolls up real ReadyReplicas/DesiredReplicas from the owned StatefulSet.
			svcSuffix: []string{"-svc"},
		},
		{
			group: "redis.redis.opstreelabs.in", kind: "Redis", tech: "redis",
			svcSuffix: []string{"-headless", "-additional"},
		},
		{
			group: "redis.redis.opstreelabs.in", kind: "RedisCluster", tech: "redis",
			svcSuffix: []string{"-leader", "-follower", "-leader-headless", "-follower-headless"},
		},
		{
			group: "databases.spotahome.com", kind: "RedisFailover", tech: "redis",
			svcPrefix: []string{"rfr-", "rfs-"},
		},
		{
			group: "elasticsearch.k8s.elastic.co", kind: "Elasticsearch", tech: "elasticsearch",
			svcSuffix: []string{"-es-http", "-es-default", "-es-internal-http"},
		},
		{
			group: "opensearch.opster.io", kind: "OpenSearchCluster", tech: "elasticsearch",
			svcSuffix: []string{"-masters", "-nodes", "-bootstrap"},
		},
	}
	for _, op := range extraOps {
		items, err := listArchDynamic(ctx, cache, op.kind, op.group)
		if err != nil {
			noteDynamicReadError(op.kind, err, snap)
			continue
		}
		for _, item := range items {
			ns := item.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			// Real observed ready/desired counts are rolled up from owned StatefulSets in builder.go
			// rather than guessing from CR spec fields or boolean conditions.
			status := readyConditionStatus(item)
			managedBy := extractManagedBy(item)
			name := item.GetName()
			assocSvcs := make([]string, 0, len(op.svcSuffix)+len(op.svcPrefix))
			for _, suf := range op.svcSuffix {
				assocSvcs = append(assocSvcs, name+suf)
			}
			for _, pref := range op.svcPrefix {
				assocSvcs = append(assocSvcs, pref+name)
			}
			snap.OperatorCRs = append(snap.OperatorCRs, archmodel.OperatorCRInput{
				Group:              op.group,
				Kind:               op.kind,
				Namespace:          ns,
				Name:               name,
				Tech:               op.tech,
				Status:             status,
				Labels:             item.GetLabels(),
				Annotations:        item.GetAnnotations(),
				ManagedBy:          managedBy,
				AssociatedServices: assocSvcs,
			})
		}
	}
}

func readyConditionStatus(obj *unstructured.Unstructured) string {
	// Check explicit health before phase/conditions (e.g. Elasticsearch can report phase=Ready with health=yellow/red).
	if health, _, _ := unstructured.NestedString(obj.Object, "status", "health"); health != "" {
		switch strings.ToLower(health) {
		case "green", "healthy":
			return "healthy"
		case "yellow", "degraded":
			return "degraded"
		case "red", "unhealthy":
			return "unhealthy"
		}
	}
	if conds, ok, _ := unstructured.NestedSlice(obj.Object, "status", "conditions"); ok {
		var fullReadyStatus, availStatus string
		for _, rawC := range conds {
			cm, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			ctype, _ := cm["type"].(string)
			cstatus, _ := cm["status"].(string)
			switch ctype {
			case "Ready", "AllReplicasReady":
				if cstatus == "False" {
					fullReadyStatus = "degraded"
				} else if cstatus == "True" && fullReadyStatus == "" {
					fullReadyStatus = "healthy"
				}
			case "ClusterAvailable":
				if cstatus == "False" {
					availStatus = "unhealthy"
				} else if cstatus == "True" && availStatus == "" {
					availStatus = "healthy"
				}
			}
		}
		// Full readiness (Ready / AllReplicasReady) takes precedence over ClusterAvailable
		// (which only indicates >=1 pod ready in RabbitMQ), while ClusterAvailable=False is unhealthy.
		if availStatus == "unhealthy" {
			return "unhealthy"
		}
		if fullReadyStatus != "" {
			return fullReadyStatus
		}
		if availStatus != "" {
			return availStatus
		}
	}
	if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "" {
		switch strings.ToLower(phase) {
		case "running", "ready", "green", "healthy":
			return "healthy"
		case "yellow", "degraded", "updating", "pending":
			return "degraded"
		case "red", "failed", "error":
			return "unhealthy"
		}
	}
	return "neutral"
}

// collectKEDAScaledObjects reads KEDA ScaledObjects (keda.sh) strictly within allowedNS
// and extracts allowlisted non-secret trigger addresses for autoscaling link inference.
func collectKEDAScaledObjects(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	snap *archmodel.Snapshot,
) {
	items, err := listArchDynamic(ctx, cache, "ScaledObject", "keda.sh")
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
			if !archmodel.IsAllowedKEDAConsumerTrigger(tType) {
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
			snap.KEDATriggers = append(snap.KEDATriggers, archmodel.KEDATriggerInput{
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
	snap *archmodel.Snapshot,
) {
	items, err := listArchDynamic(ctx, cache, "ServiceEntry", "networking.istio.io")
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
		snap.ServiceEntries = append(snap.ServiceEntries, archmodel.ServiceEntryInput{
			Namespace: ns,
			Name:      se.GetName(),
			Hosts:     hosts,
			Ports:     ports,
			ExportTo:  exportTo,
		})
	}
}

// collectKnativeEventing reads Knative Eventing Brokers, Triggers, and SinkBindings
// strictly within allowedNS (reusing pkg/configrefs Knative parsers) to wire
// event-driven Broker -> subscriber and subject -> Broker/Service links.
func collectKnativeEventing(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	snap *archmodel.Snapshot,
) {
	// Index active revision private Services for Knative Serving Services so Triggers and
	// SinkBindings targeting serving.knative.dev/Service wire directly to the active revision
	// workload rather than the public ExternalName Service (kourier-internal / knative-local-gateway).
	ksvcRevs := make(map[string][]string)
	if ksvcs, err := listArchDynamic(ctx, cache, "Service", "serving.knative.dev"); err != nil {
		noteDynamicReadError("Service", err, snap)
	} else {
		for _, ksvc := range ksvcs {
			ns := ksvc.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			if revs := knativeServingRevisionServices(ksvc); len(revs) > 0 {
				ksvcRevs[ns+"/"+ksvc.GetName()] = revs
			}
		}
	}
	expandEventRef := func(ref resourceid.Ref) []resourceid.Ref {
		if ref.Group == "serving.knative.dev" && ref.Kind == "Service" {
			revs := ksvcRevs[ref.Namespace+"/"+ref.Name]
			if len(revs) == 0 {
				return nil
			}
			out := make([]resourceid.Ref, 0, len(revs))
			for _, revSvc := range revs {
				out = append(out, resourceid.Ref{
					Group:     "",
					Kind:      "Service",
					Namespace: ref.Namespace,
					Name:      revSvc,
				})
			}
			return out
		}
		return []resourceid.Ref{ref}
	}

	if brokers, err := listArchDynamic(ctx, cache, "Broker", configrefs.KnativeEventingGroup); err != nil {
		noteDynamicReadError("Broker", err, snap)
	} else {
		for _, b := range brokers {
			ns := b.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			managedBy := extractManagedBy(b)
			snap.OperatorCRs = append(snap.OperatorCRs, archmodel.OperatorCRInput{
				Group:       configrefs.KnativeEventingGroup,
				Kind:        "Broker",
				Namespace:   ns,
				Name:        b.GetName(),
				Tech:        "queue",
				Status:      readyConditionStatus(b),
				Labels:      b.GetLabels(),
				Annotations: b.GetAnnotations(),
				ManagedBy:   managedBy,
			})
		}
	}

	if triggers, err := listArchDynamic(ctx, cache, "Trigger", configrefs.KnativeEventingGroup); err != nil {
		noteDynamicReadError("Trigger", err, snap)
	} else {
		for _, tr := range triggers {
			ns := tr.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			brokerRef, ok := configrefs.KnativeTriggerBroker(tr)
			if !ok || !nsAllowed(allowedNS, brokerRef.Ref.Namespace) {
				continue
			}
			for _, dest := range configrefs.KnativeEventDestinations(tr) {
				if !nsAllowed(allowedNS, dest.Ref.Namespace) {
					continue
				}
				for _, resolvedDest := range expandEventRef(dest.Ref) {
					snap.KnativeEventLinks = append(snap.KnativeEventLinks, archmodel.KnativeEventLinkInput{
						Kind:            "Trigger",
						Namespace:       ns,
						Name:            tr.GetName(),
						SourceGroup:     brokerRef.Ref.Group,
						SourceKind:      brokerRef.Ref.Kind,
						SourceNamespace: brokerRef.Ref.Namespace,
						SourceName:      brokerRef.Ref.Name,
						TargetGroup:     resolvedDest.Group,
						TargetKind:      resolvedDest.Kind,
						TargetNamespace: resolvedDest.Namespace,
						TargetName:      resolvedDest.Name,
					})
				}
			}
		}
	}

	if bindings, err := listArchDynamic(ctx, cache, "SinkBinding", configrefs.KnativeSourcesGroup); err != nil {
		noteDynamicReadError("SinkBinding", err, snap)
	} else {
		for _, sb := range bindings {
			ns := sb.GetNamespace()
			if !nsAllowed(allowedNS, ns) {
				continue
			}
			subjMap, ok, _ := unstructured.NestedMap(sb.Object, "spec", "subject")
			if !ok {
				continue
			}
			subjRef, ok := configrefs.KnativeReference(subjMap, ns)
			if !ok || !nsAllowed(allowedNS, subjRef.Namespace) {
				continue
			}
			for _, dest := range configrefs.KnativeEventDestinations(sb) {
				if !nsAllowed(allowedNS, dest.Ref.Namespace) {
					continue
				}
				for _, resolvedSubj := range expandEventRef(subjRef) {
					for _, resolvedDest := range expandEventRef(dest.Ref) {
						snap.KnativeEventLinks = append(snap.KnativeEventLinks, archmodel.KnativeEventLinkInput{
							Kind:            "SinkBinding",
							Namespace:       ns,
							Name:            sb.GetName(),
							SourceGroup:     resolvedSubj.Group,
							SourceKind:      resolvedSubj.Kind,
							SourceNamespace: resolvedSubj.Namespace,
							SourceName:      resolvedSubj.Name,
							TargetGroup:     resolvedDest.Group,
							TargetKind:      resolvedDest.Kind,
							TargetNamespace: resolvedDest.Namespace,
							TargetName:      resolvedDest.Name,
						})
					}
				}
			}
		}
	}
}

// collectExternalSecretKeys reads ONLY declared output secret key names from ExternalSecret CRs
// (external-secrets.io) strictly within allowedNS so workloads mounting synced Secrets via
// envFrom.secretRef surface cloud resource links & Inspector SDK hints without ever reading Secret values.
func collectExternalSecretKeys(
	ctx context.Context,
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	snap *archmodel.Snapshot,
) {
	items, err := listArchDynamic(ctx, cache, "ExternalSecret", "external-secrets.io")
	if err != nil {
		noteDynamicReadError("ExternalSecret", err, snap)
		return
	}
	for _, es := range items {
		ns := es.GetNamespace()
		if !nsAllowed(allowedNS, ns) {
			continue
		}
		if ref, ok := extractExternalSecretRemoteRef(es); ok {
			snap.ExternalSecretRefs = append(snap.ExternalSecretRefs, ref)
		}
		targetName, keys, ok := extractExternalSecretOutputKeys(es)
		if !ok {
			continue
		}
		if snap.ExternalSecretKeys == nil {
			snap.ExternalSecretKeys = make(map[string][]string)
		}
		key := ns + "/" + targetName
		snap.ExternalSecretKeys[key] = append(snap.ExternalSecretKeys[key], keys...)
	}
}

// extractExternalSecretRemoteRef extracts strictly non-secret ExternalSecret metadata:
// spec.data[].remoteRef.key (and spec.dataFrom[].extract.key), spec.secretStoreRef.name,
// and spec.target.name. Never reads any Secret values.
func extractExternalSecretRemoteRef(es *unstructured.Unstructured) (archmodel.ExternalSecretRefInput, bool) {
	creationPolicy, _, _ := unstructured.NestedString(es.Object, "spec", "target", "creationPolicy")
	if strings.EqualFold(strings.TrimSpace(creationPolicy), "None") {
		return archmodel.ExternalSecretRefInput{}, false
	}
	targetName, _, _ := unstructured.NestedString(es.Object, "spec", "target", "name")
	if targetName == "" {
		targetName = es.GetName()
	}
	storeName, _, _ := unstructured.NestedString(es.Object, "spec", "secretStoreRef", "name")
	storeKind, _, _ := unstructured.NestedString(es.Object, "spec", "secretStoreRef", "kind")

	seen := map[string]bool{}
	var remoteKeys []string
	addKey := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			remoteKeys = append(remoteKeys, k)
		}
	}
	if rawData, ok, _ := unstructured.NestedSlice(es.Object, "spec", "data"); ok {
		for _, item := range rawData {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if rk, _, _ := unstructured.NestedString(m, "remoteRef", "key"); rk != "" {
				addKey(rk)
			}
		}
	}
	if rawDataFrom, ok, _ := unstructured.NestedSlice(es.Object, "spec", "dataFrom"); ok {
		for _, item := range rawDataFrom {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if rk, _, _ := unstructured.NestedString(m, "extract", "key"); rk != "" {
				addKey(rk)
			}
		}
	}
	if len(remoteKeys) == 0 {
		return archmodel.ExternalSecretRefInput{}, false
	}
	sort.Strings(remoteKeys)
	return archmodel.ExternalSecretRefInput{
		Namespace:        es.GetNamespace(),
		Name:             es.GetName(),
		TargetSecretName: targetName,
		SecretStoreName:  storeName,
		SecretStoreKind:  storeKind,
		RemoteKeys:       remoteKeys,
	}, true
}

// collectServiceAccountAnnotations reads ONLY the allowlisted cloud identity annotations
// (eks.amazonaws.com/role-arn, iam.gke.io/gcp-service-account) from ServiceAccounts
// within both allowedNS and the caller's authorized saScope. Records partial reasons cleanly
// when SA access is denied or incomplete.
func collectServiceAccountAnnotations(
	cache *k8s.ResourceCache,
	allowedNS map[string]bool,
	namespaces []string,
	saScope ServiceAccountReadScope,
	snap *archmodel.Snapshot,
) {
	saLister := cache.ServiceAccounts()
	cacheComplete := cache.AssessKindRead("serviceaccounts", namespaces).Complete && saLister != nil
	userAuthorized := saScope.ClusterWide || len(saScope.Namespaces) > 0
	userComplete := saScope.ClusterWide || (len(namespaces) > 0 && allNamespacesCovered(namespaces, saScope.Namespaces))

	if !userComplete {
		snap.ServiceAccountsUnavailable = true
		if !userAuthorized {
			snap.PartialReasons = append(snap.PartialReasons, "ServiceAccounts read permission restricted — AWS IRSA / GCP Workload Identity annotations omitted")
			return
		}
		snap.PartialReasons = append(snap.PartialReasons, "ServiceAccounts read permission restricted in some namespaces — AWS IRSA / GCP Workload Identity annotations may be incomplete")
	}
	if !cacheComplete {
		snap.ServiceAccountsUnavailable = true
		snap.PartialReasons = append(snap.PartialReasons, "ServiceAccounts list is incomplete or syncing — AWS IRSA / GCP Workload Identity annotations may be incomplete")
	}
	if saLister == nil {
		return
	}

	var saAllowedNS map[string]bool
	if !saScope.ClusterWide {
		saAllowedNS = make(map[string]bool, len(saScope.Namespaces))
		for _, ns := range saScope.Namespaces {
			saAllowedNS[ns] = true
		}
	}

	sas, err := saLister.List(labels.Everything())
	if err != nil {
		snap.ServiceAccountsUnavailable = true
		return
	}
	for _, sa := range sas {
		if !nsAllowed(allowedNS, sa.Namespace) {
			continue
		}
		if saAllowedNS != nil && !saAllowedNS[sa.Namespace] {
			continue
		}
		roleARN := strings.TrimSpace(sa.Annotations["eks.amazonaws.com/role-arn"])
		gcpSA := strings.TrimSpace(sa.Annotations["iam.gke.io/gcp-service-account"])
		if roleARN == "" && gcpSA == "" {
			continue
		}
		if snap.ServiceAccountAnnotations == nil {
			snap.ServiceAccountAnnotations = make(map[string]map[string]string)
		}
		anns := make(map[string]string, 2)
		if roleARN != "" {
			anns["eks.amazonaws.com/role-arn"] = roleARN
		}
		if gcpSA != "" {
			anns["iam.gke.io/gcp-service-account"] = gcpSA
		}
		snap.ServiceAccountAnnotations[sa.Namespace+"/"+sa.Name] = anns
	}
}

// extractExternalSecretOutputKeys returns the declared output Secret name and key names
// that an ExternalSecret actually writes to the target Secret, honoring ESO creationPolicy
// and template mergePolicy (default "Replace", where spec.data[].secretKey are template inputs,
// not final output Secret keys). Never reads any Secret values.
func extractExternalSecretOutputKeys(es *unstructured.Unstructured) (targetName string, keys []string, ok bool) {
	creationPolicy, _, _ := unstructured.NestedString(es.Object, "spec", "target", "creationPolicy")
	if strings.EqualFold(strings.TrimSpace(creationPolicy), "None") {
		return "", nil, false
	}
	targetName, _, _ = unstructured.NestedString(es.Object, "spec", "target", "name")
	if targetName == "" {
		targetName = es.GetName()
	}
	tmpl, hasTemplate, _ := unstructured.NestedMap(es.Object, "spec", "target", "template")
	mergePolicy, _, _ := unstructured.NestedString(es.Object, "spec", "target", "template", "mergePolicy")
	var tmplData map[string]any
	var hasTmplData, hasTmplFrom bool
	if hasTemplate && tmpl != nil {
		if td, okD, _ := unstructured.NestedMap(es.Object, "spec", "target", "template", "data"); okD && len(td) > 0 {
			tmplData = td
			hasTmplData = true
		}
		if tf, okF, _ := unstructured.NestedSlice(es.Object, "spec", "target", "template", "templateFrom"); okF && len(tf) > 0 {
			hasTmplFrom = true
		}
	}
	// Per ESO controller semantics, when a template only sets metadata/type (both template.data
	// and templateFrom are empty), spec.data[].secretKey are preserved even under Replace.
	includeSpecData := !hasTemplate || (!hasTmplData && !hasTmplFrom) || strings.EqualFold(strings.TrimSpace(mergePolicy), "Merge")

	seen := map[string]bool{}
	addKey := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range tmplData {
		addKey(k)
	}
	if includeSpecData {
		if rawData, okD, _ := unstructured.NestedSlice(es.Object, "spec", "data"); okD {
			for _, item := range rawData {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if sk, _ := m["secretKey"].(string); sk != "" {
					addKey(sk)
				}
			}
		}
	}
	if len(keys) == 0 {
		return "", nil, false
	}
	return targetName, keys, true
}
