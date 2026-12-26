package architecture

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// refineLayersFromTraffic applies three live-traffic heuristics AFTER observed
// flows are attached to nodes (and before leaf propagation / domain grouping):
//
//  1. Observed-port datastore detection: a non-platform sink receiving live
//     traffic on a single well-known datastore port (5432, 8123, 6379, 9092, …)
//     with no non-data outbound calls is classified as LayerData, catching
//     private/custom DB wrapper images.
//  2. Outbound-only worker detection: a Service node with active live traffic
//     that receives ZERO non-platform inbound calls (and has no Ingress/Entry)
//     while making outbound calls is reclassified as LayerWorker (even if it has
//     a headless metrics Service).
//  3. Inbound-serving promotion & edge tagging: a non-batch Worker receiving live
//     inbound traffic from Entry/External/Services is promoted to LayerService;
//     services receiving direct external or ingress-controller traffic get an
//     "edge-entry" badge.
func refineLayersFromTraffic(
	nodesByID map[string]*Node,
	edgesMap map[string]*edgeAcc,
	explicitLayerNodes map[string]bool,
) {
	// Index observed edges per node.
	inObs := make(map[string][]*Edge)
	outObs := make(map[string][]*Edge)
	hasConfigEntry := make(map[string]bool)

	for _, acc := range edgesMap {
		e := &acc.edge
		src := nodesByID[e.Source]
		dst := nodesByID[e.Target]
		if src == nil || dst == nil {
			continue
		}
		if e.Kind == EdgeConfig && src.Layer == LayerEntry {
			hasConfigEntry[e.Target] = true
		}
		if e.Kind == EdgeObserved && !e.DirectionUnknown {
			inObs[e.Target] = append(inObs[e.Target], e)
			outObs[e.Source] = append(outObs[e.Source], e)
		}
	}

	// Deterministic node order.
	ids := make([]string, 0, len(nodesByID))
	for id := range nodesByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		n := nodesByID[id]
		if n.Layer == LayerPlatform || n.Layer == LayerEntry || n.Layer == LayerExternal {
			continue
		}
		// Never override explicit user/annotation declarations.
		if explicitLayerNodes[id] {
			continue
		}

		ins := inObs[id]
		outs := outObs[id]
		if len(ins) == 0 && len(outs) == 0 {
			continue
		}

		// Split inbound/outbound into business vs platform callers.
		var bizIn []*Edge
		var bizOut []*Edge
		hasExternalOrIngressIn := false
		for _, e := range ins {
			src := nodesByID[e.Source]
			if src == nil {
				continue
			}
			if src.Layer == LayerExternal || src.Layer == LayerEntry {
				hasExternalOrIngressIn = true
				bizIn = append(bizIn, e)
				continue
			}
			if src.Layer == LayerPlatform {
				if isIngressControllerNode(src) {
					hasExternalOrIngressIn = true
				}
				continue
			}
			bizIn = append(bizIn, e)
		}
		for _, e := range outs {
			dst := nodesByID[e.Target]
			if dst == nil || dst.Layer == LayerPlatform {
				continue
			}
			bizOut = append(bizOut, e)
		}

		// 1. Observed-port datastore sink detection.
		if n.Layer != LayerData && len(bizIn) > 0 && len(bizOut) == 0 {
			dataTechs := map[string]int{} // tech -> port
			allDataPorts := true
			for _, e := range bizIn {
				dt, ok := matchObservedDataPort(e.Port, e.Protocol)
				if !ok {
					allDataPorts = false
					break
				}
				dataTechs[dt] = e.Port
			}
			if allDataPorts && len(dataTechs) == 1 {
				for dt, port := range dataTechs {
					n.Layer = LayerData
					n.Tech = dt
					n.Reason = fmt.Sprintf("Receives live %s traffic on port %d (sink)", dt, port)
				}
				continue
			}
		}

		// 2. Outbound-only worker detection (catches workers that only have a headless metrics Service).
		if n.Layer == LayerService && len(bizIn) == 0 && len(bizOut) > 0 && !hasConfigEntry[id] && !hasExternalOrIngressIn {
			n.Layer = LayerWorker
			n.Reason = fmt.Sprintf("Outbound-only in live traffic (%d downstream %s, no inbound requests)",
				len(bizOut), pluralize(len(bizOut), "call", "calls"))
			continue
		}

		// 3. Inbound-serving promotion for unexposed workloads actually receiving live business/external traffic.
		if n.Layer == LayerWorker && len(bizIn) > 0 && n.Kind != "CronJob" && n.Kind != "Job" && !isWorkerName(n.Name) {
			callerName := nodesByID[bizIn[0].Source].Name
			n.Layer = LayerService
			n.Reason = fmt.Sprintf("Receives live inbound traffic from %s", callerName)
		}

		// 4. Edge-entry signal when receiving external or ingress-controller traffic directly.
		if n.Layer == LayerService && hasExternalOrIngressIn && !hasConfigEntry[id] {
			n.Badges = appendUnique(n.Badges, "edge-entry")
		}
	}
}

func hasExplicitLayerDeclaration(workloads []WorkloadInput) bool {
	for _, w := range workloads {
		if _, ok := explicitLayerAnnotation(w.Annotations); ok {
			return true
		}
	}
	return false
}

func isIngressControllerNode(n *Node) bool {
	name := strings.ToLower(n.Name)
	ns := strings.ToLower(n.Namespace)
	for _, tok := range []string{"ingress", "gateway", "traefik", "contour", "kong", "envoy", "haproxy", "nginx"} {
		if strings.Contains(name, tok) || strings.Contains(ns, tok) {
			return true
		}
	}
	return false
}

func matchObservedDataPort(port int, protocol string) (string, bool) {
	if dt, ok := matchDataPort(port); ok {
		return dt, true
	}
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "postgresql", "postgres":
		return "postgres", true
	case "redis":
		return "redis", true
	case "mysql":
		return "mysql", true
	case "mongodb":
		return "mongodb", true
	case "kafka":
		return "kafka", true
	case "amqp", "rabbitmq":
		return "rabbitmq", true
	case "nats":
		return "nats", true
	case "clickhouse":
		return "clickhouse", true
	case "elasticsearch":
		return "elasticsearch", true
	}
	return "", false
}

// detectSharedBackbones identifies high fan-in shared infrastructure/business
// dependencies (e.g. auth-service, kafka, feature-flags, shared-redis) that
// are called by many distinct business workloads. Marking them lets community
// detection split subsystems cleanly AND lets the UI keep their high fan-in
// inbound wires quiet until hovered, selected, or toggled on.
func detectSharedBackbones(nodesByID map[string]*Node, edgesMap map[string]*edgeAcc) {
	// Count business workloads per namespace and cluster-wide.
	nsBizCount := map[string]int{}
	totalBiz := 0
	for _, n := range nodesByID {
		if n.Layer == LayerService || n.Layer == LayerWorker || n.Layer == LayerData {
			totalBiz++
			if n.Namespace != "" {
				nsBizCount[n.Namespace]++
			}
		}
	}

	callersByTarget := make(map[string]map[string]bool, len(nodesByID)/2)
	firstCallerNS := make(map[string]string, len(nodesByID)/2)
	multiCallerNS := make(map[string]bool)
	for _, acc := range edgesMap {
		e := acc.edge
		src := nodesByID[e.Source]
		dst := nodesByID[e.Target]
		if src == nil || dst == nil {
			continue
		}
		if src.Layer == LayerPlatform || src.Layer == LayerEntry || dst.Layer == LayerPlatform || dst.Layer == LayerEntry || dst.Layer == LayerExternal {
			continue
		}
		set := callersByTarget[dst.ID]
		if set == nil {
			set = make(map[string]bool, 4)
			callersByTarget[dst.ID] = set
		}
		set[src.ID] = true
		if src.Namespace != "" && !multiCallerNS[dst.ID] {
			if prev, ok := firstCallerNS[dst.ID]; !ok {
				firstCallerNS[dst.ID] = src.Namespace
			} else if prev != src.Namespace {
				multiCallerNS[dst.ID] = true
			}
		}
	}

	for id, callers := range callersByTarget {
		n := nodesByID[id]
		if n == nil {
			continue
		}
		c := len(callers)
		n.CallerCount = c
		if c < 5 {
			continue
		}
		// Never treat a service that is primarily an Entry/Frontend (small fan-in vs large fan-out)
		// or a 2-caller helper as a shared backbone.
		scopeSize := nsBizCount[n.Namespace]
		if multiCallerNS[id] || scopeSize < c {
			scopeSize = totalBiz
		}
		if scopeSize < 8 {
			continue
		}
		ratio := float64(c) / float64(scopeSize)
		if c >= 8 || ratio >= 0.45 {
			// Guardrail: on small cohesive apps (e.g. Boutique with 12 nodes where productcatalogservice
			// is called by 3 services), c < 5 already excludes it. Even at c=5, ensure it isn't
			// called ONLY by 1-2 hubs. Since c = distinct callers >= 5, at least 5 distinct workloads call it!
			n.SharedBackbone = true
			n.Badges = appendUnique(n.Badges, fmt.Sprintf("shared · %d callers", c))
		}
	}
}

// buildDomainEdges aggregates cross-domain (and domain -> external / shared-backbone)
// edges so the Level-1 Inter-Domain Map can render real system-level arrows.
func buildDomainEdges(domains []Domain, nodesByID map[string]*Node, edgesMap map[string]*edgeAcc) []DomainEdge {
	domainIDSet := make(map[string]bool, len(domains))
	for _, d := range domains {
		domainIDSet[d.ID] = true
	}

	// Map each visible non-platform node to its Level-1 entity ID:
	// - SharedBackbone or External -> its own node ID
	// - Otherwise -> its DomainID (if present)
	level1ID := func(n *Node) string {
		if n == nil || n.Layer == LayerPlatform {
			return ""
		}
		if n.Layer == LayerExternal || n.SharedBackbone {
			return n.ID
		}
		if n.DomainID != "" && domainIDSet[n.DomainID] {
			return n.DomainID
		}
		return ""
	}

	type accDE struct {
		de                DomainEdge
		protos            map[string]bool
		hasDirectedEdge   bool
		hasUnorientedEdge bool
	}
	agg := make(map[string]*accDE)
	for _, ea := range edgesMap {
		e := ea.edge
		srcN := nodesByID[e.Source]
		dstN := nodesByID[e.Target]
		sID := level1ID(srcN)
		tID := level1ID(dstN)
		if sID == "" || tID == "" || sID == tID {
			continue
		}
		key := sID + "->" + tID
		a := agg[key]
		if a == nil {
			a = &accDE{
				de: DomainEdge{
					ID:     key,
					Source: sID,
					Target: tID,
				},
				protos: map[string]bool{},
			}
			agg[key] = a
		}
		a.de.LinkCount++
		if e.DirectionUnknown {
			a.hasUnorientedEdge = true
		} else {
			a.hasDirectedEdge = true
		}
		switch e.Kind {
		case EdgeObserved:
			a.de.ObservedCount++
		case EdgeConfig:
			a.de.ConfigCount++
		case EdgeInferred:
			a.de.InferredCount++
		}
		if e.Protocol != "" && !a.protos[e.Protocol] {
			a.protos[e.Protocol] = true
			a.de.Protocols = append(a.de.Protocols, e.Protocol)
		}
		if e.Observed != nil {
			a.de.RequestRate += e.Observed.RequestRate
			a.de.Connections += e.Observed.Connections
			if e.Observed.Health == "error" {
				a.de.Health = "error"
			} else if e.Observed.Health == "warning" && a.de.Health != "error" {
				a.de.Health = "warning"
			} else if e.Observed.Health == "ok" && a.de.Health == "" {
				a.de.Health = "ok"
			}
		}
	}

	out := make([]DomainEdge, 0, len(agg))
	for _, a := range agg {
		if a.hasUnorientedEdge && !a.hasDirectedEdge {
			a.de.DirectionUnknown = true
		}
		sort.Strings(a.de.Protocols)
		out = append(out, a.de)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// splitFlatNamespacesByTraffic inspects plain namespace-grouped domains that
// contain many workloads and splits them into cohesive sub-domains using
// modularity-gated community detection (Newman-Girvan Q >= 0.30) over
// observed + inferred edges, with automatic shared-backbone/super-hub exclusion.
//
// Guardrails:
//   - Only touches domains whose source == "namespace" (never splits declared,
//     part-of, GitOps, Helm, or role-prefix domains).
//   - Requires >= 6 nodes AND >= 2 communities of size >= 2 AND modularity Q >= 0.30
//     AND (when excluding hubs) >= 60% coverage of non-hub active nodes, so
//     tightly coupled single apps like Online Boutique stay unified while a
//     flat "prod" namespace with separate billing/search/auth stacks splits cleanly.
func splitFlatNamespacesByTraffic(
	domains []Domain,
	nodesByID map[string]*Node,
	edgesMap map[string]*edgeAcc,
) []Domain {
	const (
		minDomainSizeForSplit = 6
		minModularityQ        = 0.30
	)

	// Pre-index workload -> candidate domain ID and partition relevant edges once in O(N + E)
	// instead of scanning all cluster edges inside every candidate domain (O(D * E)).
	workloadDomain := make(map[string]string)
	for _, dom := range domains {
		if dom.Source != "namespace" || len(dom.NodeIDs) < minDomainSizeForSplit {
			continue
		}
		for _, id := range dom.NodeIDs {
			if n := nodesByID[id]; n != nil && n.Layer != LayerEntry {
				workloadDomain[id] = dom.ID
			}
		}
	}
	var edgesByDom map[string][]*edgeAcc
	if len(workloadDomain) > 0 {
		edgesByDom = make(map[string][]*edgeAcc, len(domains))
		for _, acc := range edgesMap {
			e := acc.edge
			if e.Source == e.Target {
				continue
			}
			tDom := workloadDomain[e.Target]
			if tDom == "" {
				continue
			}
			if workloadDomain[e.Source] == tDom {
				edgesByDom[tDom] = append(edgesByDom[tDom], acc)
			} else if src := nodesByID[e.Source]; src != nil && src.Layer == LayerEntry {
				edgesByDom[tDom] = append(edgesByDom[tDom], acc)
			}
		}
	}

	out := make([]Domain, 0, len(domains))
	for _, dom := range domains {
		if dom.Source != "namespace" || len(dom.NodeIDs) < minDomainSizeForSplit {
			out = append(out, dom)
			continue
		}

		subDomains, ok := detectTrafficCommunities(dom, nodesByID, edgesByDom[dom.ID], minModularityQ)
		if !ok {
			out = append(out, dom)
			continue
		}
		out = append(out, subDomains...)
	}

	sort.Slice(out, func(i, j int) bool {
		if len(out[i].NodeIDs) != len(out[j].NodeIDs) {
			return len(out[i].NodeIDs) > len(out[j].NodeIDs)
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func detectTrafficCommunities(
	dom Domain,
	nodesByID map[string]*Node,
	domainEdges []*edgeAcc,
	minQ float64,
) ([]Domain, bool) {
	// Cluster workload nodes (service/worker/data) only; Ingress/HTTPRoute Entry nodes
	// are routing wrappers and must never inflate 2-node (Ingress -> Service) pairs
	// into fake communities. Entries are attached to their target community afterward.
	workloadSet := make(map[string]bool, len(dom.NodeIDs))
	var entryIDs []string
	for _, id := range dom.NodeIDs {
		n := nodesByID[id]
		if n == nil {
			continue
		}
		if n.Layer == LayerEntry {
			entryIDs = append(entryIDs, id)
			continue
		}
		workloadSet[id] = true
	}
	if len(workloadSet) < 6 || len(domainEdges) == 0 {
		return nil, false
	}

	// Build symmetric weighted adjacency matrix over intra-domain workload-to-workload edges.
	adj := make(map[string]map[string]float64, len(workloadSet))
	for id := range workloadSet {
		adj[id] = make(map[string]float64)
	}
	entryTargets := make(map[string][]string, len(entryIDs))

	hasObserved := false
	for _, acc := range domainEdges {
		e := acc.edge
		if e.Source == e.Target {
			continue
		}
		if src := nodesByID[e.Source]; src != nil && src.Layer == LayerEntry && workloadSet[e.Target] {
			entryTargets[e.Source] = append(entryTargets[e.Source], e.Target)
			continue
		}
		if !workloadSet[e.Source] || !workloadSet[e.Target] {
			continue
		}
		w := 1.5 // inferred
		switch e.Kind {
		case EdgeObserved:
			hasObserved = true
			w = 3.0
			if e.Observed != nil {
				vol := e.Observed.RequestRate*10 + float64(e.Observed.Connections)
				if vol > 1 {
					w += math.Min(3.0, math.Log10(vol))
				}
			}
		case EdgeConfig:
			w = 2.0
		}
		adj[e.Source][e.Target] += w
		adj[e.Target][e.Source] += w
	}

	// Identify active vs isolated workloads.
	activeAll := make([]string, 0, len(workloadSet))
	isolatedAll := make([]string, 0)
	for id := range workloadSet {
		if len(adj[id]) > 0 {
			activeAll = append(activeAll, id)
		} else {
			isolatedAll = append(isolatedAll, id)
		}
	}
	if len(activeAll) < 6 {
		return nil, false
	}
	sort.Strings(activeAll)

	// Pass 1: Try partitioning directly (excluding already-flagged SharedBackbone nodes if any).
	excluded := map[string]bool{}
	for _, id := range activeAll {
		if n := nodesByID[id]; n != nil && n.SharedBackbone {
			excluded[id] = true
		}
	}
	validComms, singletons, q, ok := partitionActiveSubgraph(activeAll, adj, excluded, minQ, len(excluded) > 0)

	// Pass 2: If direct partition failed (e.g. a shared gateway or high-degree local hub
	// bridged multiple subsystems), try excluding local super-hubs touching >=45% of active nodes.
	if !ok {
		hubExcluded := map[string]bool{}
		for k, v := range excluded {
			hubExcluded[k] = v
		}
		for _, id := range activeAll {
			if len(adj[id]) >= 4 && float64(len(adj[id])) >= 0.45*float64(len(activeAll)-1) {
				hubExcluded[id] = true
			}
		}
		if len(hubExcluded) > len(excluded) && len(activeAll)-len(hubExcluded) >= 4 {
			if vc, sg, q2, ok2 := partitionActiveSubgraph(activeAll, adj, hubExcluded, minQ, true); ok2 {
				validComms, singletons, q, ok = vc, sg, q2, true
				excluded = hubExcluded
			}
		}
	}

	if !ok {
		return nil, false
	}

	// Attach non-backbone excluded hubs & singletons:
	// - SharedBackbone nodes intentionally leave DomainID empty when a single namespace is
	//   auto-split so they stay shared across the split sub-domains rather than forced into one.
	// - Non-backbone excluded hubs (e.g. api-gateway) attach to their strongest neighbor community,
	//   or stay in residual if evenly split.
	var residual []string
	commStems := make([]string, len(validComms))
	for i, members := range validComms {
		commStems[i] = commonKebabPrefix(members, nodesByID)
	}
	commIndexByNode := map[string]int{}
	for i, members := range validComms {
		for _, id := range members {
			commIndexByNode[id] = i
		}
	}

	for id := range excluded {
		n := nodesByID[id]
		if n != nil && n.SharedBackbone {
			n.DomainID = "" // shared across auto-split sub-domains
			continue
		}
		// Keep non-backbone bridge hub in residual/gateway group
		residual = append(residual, id)
	}

	allSingletons := append(singletons, isolatedAll...)
	for _, id := range allSingletons {
		n := nodesByID[id]
		matched := -1
		if n != nil {
			for i, stem := range commStems {
				if stem != "" && (n.Name == stem || strings.HasPrefix(n.Name, stem+"-")) {
					matched = i
					break
				}
			}
			// If connected to exactly one community, attach there
			if matched < 0 {
				votes := map[int]bool{}
				for nb := range adj[id] {
					if ci, has := commIndexByNode[nb]; has {
						votes[ci] = true
					}
				}
				if len(votes) == 1 {
					for ci := range votes {
						matched = ci
					}
				}
			}
		}
		if matched >= 0 {
			validComms[matched] = append(validComms[matched], id)
			commIndexByNode[id] = matched
		} else {
			residual = append(residual, id)
		}
	}

	// Attach Entry nodes (Ingress/HTTPRoute) to the community they route into (if unambiguous).
	for _, eid := range entryIDs {
		votes := map[int]bool{}
		for _, tid := range entryTargets[eid] {
			if ci, has := commIndexByNode[tid]; has {
				votes[ci] = true
			}
		}
		if len(votes) == 1 {
			for ci := range votes {
				validComms[ci] = append(validComms[ci], eid)
			}
		} else {
			residual = append(residual, eid)
		}
	}

	signalLabel := "static dependency"
	if hasObserved {
		signalLabel = "live traffic"
	}
	usedNames := map[string]int{}
	var result []Domain

	for _, members := range validComms {
		sort.Strings(members)
		baseName := inferCommunityName(dom.Name, members, nodesByID, adj)
		usedNames[baseName]++
		displayName := baseName
		if usedNames[baseName] > 1 {
			displayName = fmt.Sprintf("%s-%d", baseName, usedNames[baseName])
		}
		domID := fmt.Sprintf("domain/community/%s/%s", dom.Name, displayName)
		sub := Domain{
			ID:         domID,
			Name:       displayName,
			Source:     "dependency-community",
			Reason:     fmt.Sprintf("Auto-clustered from %s in %s (Q=%.2f, %d components)", signalLabel, dom.Name, q, len(members)),
			Namespaces: append([]string(nil), dom.Namespaces...),
			NodeIDs:    members,
			Status:     "neutral",
		}
		for _, id := range members {
			n := nodesByID[id]
			if n == nil {
				continue
			}
			n.DomainID = domID
			sub.Status = combineWorstStatus(sub.Status, n.Status)
			incrementLayerCount(&sub.Counts, n.Layer)
		}
		result = append(result, sub)
	}

	if len(residual) > 0 {
		sort.Strings(residual)
		domID := fmt.Sprintf("domain/ns/%s", dom.Name)
		sub := Domain{
			ID:         domID,
			Name:       dom.Name + " (shared)",
			Source:     "namespace",
			Reason:     fmt.Sprintf("Shared or unclustered workloads in namespace %s", dom.Name),
			Namespaces: append([]string(nil), dom.Namespaces...),
			NodeIDs:    residual,
			Status:     "neutral",
		}
		for _, id := range residual {
			n := nodesByID[id]
			if n == nil {
				continue
			}
			n.DomainID = domID
			sub.Status = combineWorstStatus(sub.Status, n.Status)
			incrementLayerCount(&sub.Counts, n.Layer)
		}
		result = append(result, sub)
	}

	return result, true
}

// partitionActiveSubgraph runs greedy modularity agglomeration (or linear-time
// weighted label propagation when N > 120) on activeAll minus excluded hubs.
func partitionActiveSubgraph(
	activeAll []string,
	fullAdj map[string]map[string]float64,
	excluded map[string]bool,
	minQ float64,
	requireCoverage bool,
) (validComms [][]string, singletons []string, q float64, ok bool) {
	subAdj := make(map[string]map[string]float64)
	degree := make(map[string]float64)
	activeNodes := make([]string, 0, len(activeAll))
	var detached []string
	totalWeight := 0.0

	for _, u := range activeAll {
		if excluded[u] {
			continue
		}
		subAdj[u] = map[string]float64{}
		deg := 0.0
		for v, w := range fullAdj[u] {
			if excluded[v] {
				continue
			}
			subAdj[u][v] = w
			deg += w
			if u < v {
				totalWeight += w
			}
		}
		degree[u] = deg
		if deg > 0 {
			activeNodes = append(activeNodes, u)
		} else {
			detached = append(detached, u)
		}
	}

	if len(activeNodes) < 4 || totalWeight == 0 {
		return nil, nil, 0, false
	}
	// Coverage guardrail when hubs were excluded: if removing hubs shattered the graph
	// into isolated singletons (like removing frontend/checkoutservice in Boutique!),
	// reject the split so cohesive apps stay unified.
	nonHubTotal := len(activeNodes) + len(detached)
	if requireCoverage && float64(len(activeNodes))/float64(nonHubTotal) < 0.60 {
		return nil, nil, 0, false
	}

	twoM := 2.0 * totalWeight
	var commOf map[string]int
	var commMembers map[int][]string

	if len(activeNodes) <= 120 {
		commOf, commMembers = greedyModularityPartition(activeNodes, subAdj, degree, twoM)
	} else {
		commOf, commMembers = labelPropagationPartition(activeNodes, subAdj)
	}

	q = computeModularity(activeNodes, subAdj, degree, commOf, twoM)
	if q < minQ {
		return nil, nil, q, false
	}

	cIDs := make([]int, 0, len(commMembers))
	for c := range commMembers {
		cIDs = append(cIDs, c)
	}
	sort.Ints(cIDs)

	covered := 0
	for _, c := range cIDs {
		members := commMembers[c]
		sort.Strings(members)
		if len(members) >= 3 {
			validComms = append(validComms, members)
			covered += len(members)
		} else {
			singletons = append(singletons, members...)
		}
	}
	singletons = append(singletons, detached...)

	if len(validComms) < 2 {
		return nil, nil, q, false
	}
	if requireCoverage && float64(covered)/float64(nonHubTotal) < 0.60 {
		return nil, nil, q, false
	}
	return validComms, singletons, q, true
}

func greedyModularityPartition(
	activeNodes []string,
	adj map[string]map[string]float64,
	degree map[string]float64,
	twoM float64,
) (map[string]int, map[int][]string) {
	commOf := make(map[string]int, len(activeNodes))
	commMembers := make(map[int][]string, len(activeNodes))
	commDeg := make(map[int]float64, len(activeNodes))
	for idx, id := range activeNodes {
		commOf[id] = idx
		commMembers[idx] = []string{id}
		commDeg[idx] = degree[id]
	}

	commAdj := make(map[int]map[int]float64, len(activeNodes))
	for _, u := range activeNodes {
		cu := commOf[u]
		if commAdj[cu] == nil {
			commAdj[cu] = map[int]float64{}
		}
		for v, w := range adj[u] {
			cv := commOf[v]
			if cu != cv {
				commAdj[cu][cv] += w
			}
		}
	}

	for {
		bestDelta := 1e-9
		bestA, bestB := -1, -1

		cIDs := make([]int, 0, len(commMembers))
		for c := range commMembers {
			cIDs = append(cIDs, c)
		}
		sort.Ints(cIDs)

		for _, ca := range cIDs {
			neighbors := commAdj[ca]
			if len(neighbors) == 0 {
				continue
			}
			nIDs := make([]int, 0, len(neighbors))
			for cb := range neighbors {
				if cb > ca {
					nIDs = append(nIDs, cb)
				}
			}
			sort.Ints(nIDs)
			for _, cb := range nIDs {
				eAB := neighbors[cb]
				deltaQ := 2.0 * (eAB/twoM - (commDeg[ca]/twoM)*(commDeg[cb]/twoM))
				if deltaQ > bestDelta {
					bestDelta = deltaQ
					bestA = ca
					bestB = cb
				}
			}
		}

		if bestA < 0 {
			break
		}

		for _, id := range commMembers[bestB] {
			commOf[id] = bestA
		}
		commMembers[bestA] = append(commMembers[bestA], commMembers[bestB]...)
		commDeg[bestA] += commDeg[bestB]
		delete(commMembers, bestB)
		delete(commDeg, bestB)

		delete(commAdj[bestA], bestB)
		for nb, w := range commAdj[bestB] {
			if nb == bestA {
				continue
			}
			commAdj[bestA][nb] += w
			if commAdj[nb] == nil {
				commAdj[nb] = map[int]float64{}
			}
			commAdj[nb][bestA] += w
			delete(commAdj[nb], bestB)
		}
		delete(commAdj, bestB)
	}
	return commOf, commMembers
}

// labelPropagationPartition runs deterministic weighted label propagation in O(E * iter)
// for very large flat namespaces (>120 active nodes).
func labelPropagationPartition(
	activeNodes []string,
	adj map[string]map[string]float64,
) (map[string]int, map[int][]string) {
	commOf := make(map[string]int, len(activeNodes))
	for i, id := range activeNodes {
		commOf[id] = i
	}
	for iter := 0; iter < 15; iter++ {
		changed := false
		for _, u := range activeNodes {
			weights := map[int]float64{}
			for v, w := range adj[u] {
				weights[commOf[v]] += w
			}
			bestC := commOf[u]
			bestW := -1.0
			for c, w := range weights {
				if w > bestW || (w == bestW && c < bestC) {
					bestW = w
					bestC = c
				}
			}
			if bestC != commOf[u] {
				commOf[u] = bestC
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	commMembers := make(map[int][]string)
	for _, id := range activeNodes {
		c := commOf[id]
		commMembers[c] = append(commMembers[c], id)
	}
	return commOf, commMembers
}

func computeModularity(nodes []string, adj map[string]map[string]float64, degree map[string]float64, commOf map[string]int, twoM float64) float64 {
	if twoM <= 0 {
		return 0
	}
	q := 0.0
	for _, u := range nodes {
		cu := commOf[u]
		ku := degree[u]
		for _, v := range nodes {
			if commOf[v] != cu {
				continue
			}
			aUV := adj[u][v]
			q += aUV - (ku*degree[v])/twoM
		}
	}
	return q / twoM
}

func commonKebabPrefix(memberIDs []string, nodesByID map[string]*Node) string {
	var names []string
	for _, id := range memberIDs {
		n := nodesByID[id]
		if n != nil && n.Layer != LayerEntry && n.Name != "" {
			names = append(names, strings.ToLower(n.Name))
		}
	}
	if len(names) < 2 {
		return ""
	}
	firstSegs := strings.Split(names[0], "-")
	if len(firstSegs) == 0 {
		return ""
	}
	// Require majority (>=60%) of members to share the first kebab token(s).
	counts := map[string]int{}
	for _, name := range names {
		tok := strings.Split(name, "-")[0]
		if len(tok) >= 3 {
			counts[tok]++
		}
	}
	bestTok, bestCount := "", 0
	for tok, c := range counts {
		if c > bestCount || (c == bestCount && tok < bestTok) {
			bestTok, bestCount = tok, c
		}
	}
	if float64(bestCount)/float64(len(names)) >= 0.6 {
		return bestTok
	}
	return ""
}

func inferCommunityName(ns string, memberIDs []string, nodesByID map[string]*Node, adj map[string]map[string]float64) string {
	// 1. Majority kebab prefix (e.g. billing-api, billing-worker, billing-db -> "billing").
	if stem := commonKebabPrefix(memberIDs, nodesByID); stem != "" {
		return stem
	}
	// 2. Highest-degree Entry or Service node inside the community.
	bestName := ""
	bestScore := -1.0
	for _, id := range memberIDs {
		n := nodesByID[id]
		if n == nil {
			continue
		}
		score := 0.0
		for _, w := range adj[id] {
			score += w
		}
		if n.Layer == LayerService {
			score += 2.0
		} else if n.Layer == LayerEntry {
			score += 1.0
		}
		if score > bestScore || (score == bestScore && n.Name < bestName) {
			bestScore = score
			bestName = n.Name
		}
	}
	if bestName != "" {
		return bestName
	}
	return ns
}

func incrementLayerCount(c *LayerCounts, l Layer) {
	switch l {
	case LayerEntry:
		c.Entry++
	case LayerService:
		c.Service++
	case LayerWorker:
		c.Worker++
	case LayerData:
		c.Data++
	case LayerExternal:
		c.External++
	case LayerPlatform:
		c.Platform++
	}
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
