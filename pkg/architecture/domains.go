package architecture

import (
	"fmt"
	"sort"
	"strings"
)

func computeScraperFanout(flows []FlowInput) map[string]int {
	// Map "srcNS/srcWorkload" -> set of distinct destination namespaces hit on metrics/telemetry ports.
	targets := make(map[string]map[string]bool)
	for _, f := range flows {
		if f.SourceNamespace == "" || f.DestNamespace == "" || f.SourceNamespace == f.DestNamespace {
			continue
		}
		if !isMetricsOrProbePort(f.Port) {
			continue
		}
		src := firstNonEmpty(f.SourceWorkload, f.SourceName)
		if src == "" {
			continue
		}
		key := f.SourceNamespace + "/" + src
		if targets[key] == nil {
			targets[key] = map[string]bool{}
		}
		targets[key][f.DestNamespace] = true
	}
	out := make(map[string]int, len(targets))
	for k, nss := range targets {
		out[k] = len(nss)
	}
	return out
}

func isMetricsOrProbePort(port int) bool {
	switch port {
	case 9090, 9091, 9093, 9100, 9102, 9153, 9402, 10250, 15020, 15090, 4317, 4318:
		return true
	}
	return false
}

func propagateLeafPlatform(nodesByID map[string]*Node, edgesMap map[string]*edgeAcc) {
	inbound := make(map[string][]string)
	outbound := make(map[string][]string)
	hasUndirected := make(map[string]bool)
	for _, acc := range edgesMap {
		if acc.edge.DirectionUnknown {
			hasUndirected[acc.edge.Source] = true
			hasUndirected[acc.edge.Target] = true
			continue
		}
		inbound[acc.edge.Target] = append(inbound[acc.edge.Target], acc.edge.Source)
		outbound[acc.edge.Source] = append(outbound[acc.edge.Source], acc.edge.Target)
	}
	// Run two passes in case a helper calls a leaf DB inside a platform stack.
	for pass := 0; pass < 2; pass++ {
		changed := false
		for id, n := range nodesByID {
			if n.Layer != LayerData && n.Layer != LayerExternal && n.Layer != LayerWorker {
				continue
			}
			if hasUndirected[id] {
				continue
			}
			callers := inbound[id]
			if len(callers) == 0 || len(outbound[id]) > 0 {
				continue
			}
			allPlatform := true
			var callerNames []string
			for _, cid := range callers {
				c := nodesByID[cid]
				if c == nil || c.Layer != LayerPlatform {
					allPlatform = false
					break
				}
				callerNames = appendUnique(callerNames, c.Name)
			}
			if allPlatform {
				sort.Strings(callerNames)
				if len(callerNames) > 3 {
					callerNames = append(callerNames[:3], fmt.Sprintf("+%d", len(callerNames)-3))
				}
				n.Layer = LayerPlatform
				n.Reason = fmt.Sprintf("Only used by platform workloads (%s)", strings.Join(callerNames, ", "))
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

func contractPlatformBridges(nodesByID map[string]*Node, edgesMap map[string]*edgeAcc) {
	const (
		maxContractionProduct = 64
		maxContractedEdges    = 500
	)
	type adjHop struct {
		peer string
		acc  *edgeAcc
	}
	adj := make(map[string][]adjHop)
	inCount := make(map[string]int)
	outCount := make(map[string]int)
	// Deterministic edge order so adjacency traversal is reproducible across runs.
	edgeKeys := make([]string, 0, len(edgesMap))
	for k := range edgesMap {
		edgeKeys = append(edgeKeys, k)
	}
	sort.Strings(edgeKeys)
	for _, k := range edgeKeys {
		acc := edgesMap[k]
		adj[acc.edge.Source] = append(adj[acc.edge.Source], adjHop{peer: acc.edge.Target, acc: acc})
		outCount[acc.edge.Source]++
		inCount[acc.edge.Target]++
		// Undirected links (DirectionUnknown, e.g. Beyla alphabetically-ordered pairs)
		// must be traversable from either endpoint so hiding an intermediary never drops
		// an A -- proxy -- B dependency based on stored endpoint sort order.
		if acc.edge.DirectionUnknown {
			adj[acc.edge.Target] = append(adj[acc.edge.Target], adjHop{peer: acc.edge.Source, acc: acc})
			outCount[acc.edge.Target]++
			inCount[acc.edge.Source]++
		}
	}

	// Deterministic node order so budget cap is reproducible across runs.
	srcIDs := make([]string, 0, len(nodesByID))
	for id, n := range nodesByID {
		if n.Layer != LayerPlatform {
			srcIDs = append(srcIDs, id)
		}
	}
	sort.Strings(srcIDs)

	type candidate struct {
		src, dst         string
		via              []string
		proto            string
		port             int
		evidence         string
		directionUnknown bool
	}
	var toAdd []candidate
	seenPair := make(map[string]bool)
	hasExistingOrSeen := func(a, b string, dirUnknown bool) bool {
		fwd := a + "->" + b
		if edgesMap[fwd] != nil || seenPair[fwd] {
			return true
		}
		if dirUnknown {
			rev := b + "->" + a
			if edgesMap[rev] != nil || seenPair[rev] {
				return true
			}
		}
		return false
	}

	for _, srcID := range srcIDs {
		if len(toAdd) >= maxContractedEdges {
			break
		}
		// 1-hop and 2-hop walk through low-fanout platform bridges only.
		for _, h1 := range adj[srcID] {
			if len(toAdd) >= maxContractedEdges {
				break
			}
			e1 := h1.acc
			mid1 := nodesByID[h1.peer]
			if mid1 == nil || mid1.Layer != LayerPlatform {
				continue
			}
			if inCount[mid1.ID]*outCount[mid1.ID] > maxContractionProduct {
				continue
			}
			for _, h2 := range adj[mid1.ID] {
				if len(toAdd) >= maxContractedEdges {
					break
				}
				e2 := h2.acc
				dst := nodesByID[h2.peer]
				if dst == nil || dst.ID == srcID {
					continue
				}
				if dst.Layer != LayerPlatform {
					dirUnknown := e1.edge.DirectionUnknown || e2.edge.DirectionUnknown
					if !hasExistingOrSeen(srcID, dst.ID, dirUnknown) {
						seenPair[srcID+"->"+dst.ID] = true
						toAdd = append(toAdd, candidate{
							src:              srcID,
							dst:              dst.ID,
							via:              []string{mid1.Name},
							proto:            firstNonEmpty(e2.edge.Protocol, e1.edge.Protocol),
							port:             firstNonZero(e2.edge.Port, e1.edge.Port),
							evidence:         fmt.Sprintf("Inferred path via hidden platform node %s", mid1.Name),
							directionUnknown: dirUnknown,
						})
					}
					continue
				}
				if inCount[dst.ID]*outCount[dst.ID] > maxContractionProduct ||
					inCount[mid1.ID]*outCount[dst.ID] > maxContractionProduct {
					continue
				}
				// 2nd platform hop
				for _, h3 := range adj[dst.ID] {
					if len(toAdd) >= maxContractedEdges {
						break
					}
					e3 := h3.acc
					dst2 := nodesByID[h3.peer]
					if dst2 == nil || dst2.ID == srcID || dst2.ID == mid1.ID || dst2.Layer == LayerPlatform {
						continue
					}
					dirUnknown := e1.edge.DirectionUnknown || e2.edge.DirectionUnknown || e3.edge.DirectionUnknown
					if !hasExistingOrSeen(srcID, dst2.ID, dirUnknown) {
						seenPair[srcID+"->"+dst2.ID] = true
						toAdd = append(toAdd, candidate{
							src:              srcID,
							dst:              dst2.ID,
							via:              []string{mid1.Name, dst.Name},
							proto:            firstNonEmpty(e3.edge.Protocol, e2.edge.Protocol, e1.edge.Protocol),
							port:             firstNonZero(e3.edge.Port, e2.edge.Port),
							evidence:         fmt.Sprintf("Inferred path via %s -> %s", mid1.Name, dst.Name),
							directionUnknown: dirUnknown,
						})
					}
				}
			}
		}
	}

	for _, c := range toAdd {
		key := c.src + "->" + c.dst
		if edgesMap[key] != nil || (c.directionUnknown && edgesMap[c.dst+"->"+c.src] != nil) {
			continue
		}
		// Contracted transitive paths through hidden intermediaries are always
		// EdgeInferred: separately observing A->proxy and proxy->B does not prove A->B.
		edgesMap[key] = &edgeAcc{
			edge: Edge{
				ID:               key,
				Source:           c.src,
				Target:           c.dst,
				Kind:             EdgeInferred,
				Protocol:         c.proto,
				Port:             c.port,
				Evidence:         []string{c.evidence},
				Via:              c.via,
				Contracted:       true,
				DirectionUnknown: c.directionUnknown,
			},
			ev: map[string]bool{c.evidence: true},
		}
	}
}

// assignDomains groups non-platform, non-external business nodes into bounded Domains.
// Precedence: explicit override/annotation -> part-of (>=2) -> GitOps/Helm (>=2) ->
// multi-namespace role prefix (e.g. radar-lt-checkout-api/worker/cache -> radar-lt-checkout) -> namespace.
func assignDomains(nodesByID map[string]*Node, nodeWorkloads map[string][]WorkloadInput, edgesMap map[string]*edgeAcc, domainOverrides map[string]string) []Domain {
	// Pre-scan namespaces to see which role-prefixed namespaces have >=2 siblings.
	prefixNS := make(map[string]map[string]bool)
	for _, n := range nodesByID {
		if n.Layer == LayerPlatform || n.Layer == LayerExternal || n.Namespace == "" {
			continue
		}
		if pref, ok := splitRoleNamespace(n.Namespace); ok {
			if prefixNS[pref] == nil {
				prefixNS[pref] = map[string]bool{}
			}
			prefixNS[pref][n.Namespace] = true
		}
	}

	// Count part-of and gitops/helm managers across business nodes.
	// Scope by namespace when a node lives in an environment namespace (dev, staging, prod,
	// autopush, *-self-hosted, *-e2e) so isolated environments never merge into one domain,
	// while still allowing multi-ns part-of (e.g. northstar-ml across ml-serving + ml-training).
	scopeKey := func(ns, raw string) string {
		if isEnvironmentNamespace(ns) {
			return ns + "/" + raw
		}
		return raw
	}
	managedScopeKey := func(ns, raw string) string {
		// Helm releases are always namespace-scoped — two independent releases named
		// "backend" in different namespaces must never merge into one domain.
		if strings.HasPrefix(raw, "Helm/") || isEnvironmentNamespace(ns) {
			return ns + "/" + raw
		}
		return raw
	}
	partOfCounts := map[string]int{}
	managedCounts := map[string]int{}
	for id, n := range nodesByID {
		if n.Layer == LayerPlatform || n.Layer == LayerExternal {
			continue
		}
		if po := nodePartOf(nodeWorkloads[id]); po != "" {
			partOfCounts[scopeKey(n.Namespace, po)]++
		}
		if n.Provenance.ManagedBy != "" {
			managedCounts[managedScopeKey(n.Namespace, n.Provenance.ManagedBy)]++
		}
	}

	type domAcc struct {
		dom     Domain
		nsSet   map[string]bool
		nodeSet map[string]bool
	}
	domMap := make(map[string]*domAcc)
	assign := func(n *Node, domID, domName, source, reason string) {
		n.DomainID = domID
		acc := domMap[domID]
		if acc == nil {
			acc = &domAcc{
				dom: Domain{
					ID:     domID,
					Name:   domName,
					Source: source,
					Reason: reason,
					Status: "neutral",
				},
				nsSet:   map[string]bool{},
				nodeSet: map[string]bool{},
			}
			domMap[domID] = acc
		}
		if !acc.nodeSet[n.ID] {
			acc.nodeSet[n.ID] = true
			acc.dom.NodeIDs = append(acc.dom.NodeIDs, n.ID)
			switch n.Layer {
			case LayerEntry:
				acc.dom.Counts.Entry++
			case LayerService:
				acc.dom.Counts.Service++
			case LayerWorker:
				acc.dom.Counts.Worker++
			case LayerData:
				acc.dom.Counts.Data++
			}
			acc.dom.Status = combineWorstStatus(acc.dom.Status, n.Status)
		}
		if n.Namespace != "" && !acc.nsSet[n.Namespace] {
			acc.nsSet[n.Namespace] = true
			acc.dom.Namespaces = append(acc.dom.Namespaces, n.Namespace)
		}
	}

	// Deterministic node iteration
	ids := make([]string, 0, len(nodesByID))
	for id := range nodesByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Track nodes that fell back to plain namespace grouping so we can absorb
	// same-namespace Entry/Data satellites directly connected to a stronger domain.
	var fallbackNSNodes []*Node

	for _, id := range ids {
		n := nodesByID[id]
		if n.Layer == LayerPlatform || n.Layer == LayerExternal {
			continue
		}
		// 1. Explicit override or annotation
		if ov := domainOverrides[n.Namespace+"/"+n.Name]; ov != "" {
			assign(n, "domain/override/"+ov, ov, "declaration", "Grouped by user override")
			continue
		}
		if ann := nodeAnnotation(nodeWorkloads[id], "radar.skyhook.io/domain"); ann != "" {
			assign(n, "domain/ann/"+ann, ann, "declaration", "Declared via radar.skyhook.io/domain")
			continue
		}
		// 2. app.kubernetes.io/part-of when >=2 nodes share it (env-scoped when in env namespace)
		if po := nodePartOf(nodeWorkloads[id]); po != "" {
			sk := scopeKey(n.Namespace, po)
			if partOfCounts[sk] >= 2 {
				domName := po
				if isEnvironmentNamespace(n.Namespace) && !strings.HasPrefix(strings.ToLower(po), strings.ToLower(n.Namespace)+"-") {
					domName = n.Namespace + "/" + po
				}
				assign(n, "domain/partof/"+sk, domName, "part-of", fmt.Sprintf("Grouped by app.kubernetes.io/part-of=%s", po))
				continue
			}
		}
		// 3. Verified GitOps / Helm release when >=2 nodes share it
		if n.Provenance.ManagedBy != "" {
			sk := managedScopeKey(n.Namespace, n.Provenance.ManagedBy)
			if managedCounts[sk] >= 2 {
				name := n.Provenance.ManagedBy
				src := "gitops"
				if strings.HasPrefix(name, "Helm/") {
					src = "helm"
				}
				if idx := strings.Index(name, "/"); idx > 0 {
					name = name[idx+1:]
				}
				if isEnvironmentNamespace(n.Namespace) && !strings.Contains(strings.ToLower(name), strings.ToLower(n.Namespace)) {
					name = n.Namespace + "/" + name
				}
				assign(n, "domain/managed/"+sk, name, src, fmt.Sprintf("Deployed together by %s", n.Provenance.ManagedBy))
				continue
			}
		}
		// 4. Multi-namespace role-prefix folding (e.g. radar-lt-checkout-{api,worker,cache} -> radar-lt-checkout)
		if pref, ok := splitRoleNamespace(n.Namespace); ok && len(prefixNS[pref]) >= 2 {
			assign(n, "domain/prefix/"+pref, pref, "namespace-prefix", fmt.Sprintf("Folded %d role namespaces sharing prefix %s-*", len(prefixNS[pref]), pref))
			continue
		}
		// Defer plain namespace fallback so we can check connected same-namespace domains first.
		fallbackNSNodes = append(fallbackNSNodes, n)
	}

	// Build undirected neighbor lookup for absorbing connected Entry/Data nodes in the same namespace.
	neighbors := make(map[string][]string)
	for _, acc := range edgesMap {
		neighbors[acc.edge.Source] = append(neighbors[acc.edge.Source], acc.edge.Target)
		neighbors[acc.edge.Target] = append(neighbors[acc.edge.Target], acc.edge.Source)
	}

	for _, n := range fallbackNSNodes {
		// If this Entry/Data/Service node connects directly to a stronger domain (part-of/gitops/helm)
		// inside the SAME namespace, join that domain instead of splitting the namespace in two.
		absorbed := false
		if n.Namespace != "" {
			domVotes := map[string]int{}
			for _, nbID := range neighbors[n.ID] {
				nb := nodesByID[nbID]
				if nb != nil && nb.Namespace == n.Namespace && nb.DomainID != "" {
					domVotes[nb.DomainID]++
				}
			}
			if len(domVotes) == 1 {
				for domID := range domVotes {
					if target := domMap[domID]; target != nil {
						assign(n, domID, target.dom.Name, target.dom.Source, target.dom.Reason)
						absorbed = true
					}
				}
			}
		}
		if !absorbed {
			ns := firstNonEmpty(n.Namespace, "cluster")
			assign(n, "domain/ns/"+ns, ns, "namespace", fmt.Sprintf("Grouped by namespace %s", ns))
		}
	}

	domains := make([]Domain, 0, len(domMap))
	for _, acc := range domMap {
		sort.Strings(acc.dom.Namespaces)
		sort.Strings(acc.dom.NodeIDs)
		domains = append(domains, acc.dom)
	}
	sort.Slice(domains, func(i, j int) bool {
		if len(domains[i].NodeIDs) != len(domains[j].NodeIDs) {
			return len(domains[i].NodeIDs) > len(domains[j].NodeIDs)
		}
		if domains[i].Name != domains[j].Name {
			return domains[i].Name < domains[j].Name
		}
		return domains[i].ID < domains[j].ID
	})
	return domains
}

func buildPlatformSummary(nodes []Node) PlatformSummary {
	groups := map[string]*PlatformGroup{}
	total := 0
	for _, n := range nodes {
		if n.Layer != LayerPlatform {
			continue
		}
		total++
		key := firstNonEmpty(n.Namespace, "cluster")
		g := groups[key]
		if g == nil {
			g = &PlatformGroup{
				Name:   key,
				Reason: n.Reason,
			}
			groups[key] = g
		}
		g.Count++
		g.NodeIDs = append(g.NodeIDs, n.ID)
	}
	list := make([]PlatformGroup, 0, len(groups))
	for _, g := range groups {
		sort.Strings(g.NodeIDs)
		list = append(list, *g)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		return list[i].Name < list[j].Name
	})
	return PlatformSummary{TotalNodes: total, Groups: list}
}

// parseClickHouseShardName recognizes Altinity ClickHouse Operator StatefulSets
// (chi-<install>-<cluster>-<shard>-<rep> and chk-<install>-<cluster>-<shard>-<rep>).
func parseClickHouseShardName(w WorkloadInput) (prefix, install string, ok bool) {
	if chi := strings.TrimSpace(w.Labels["clickhouse.altinity.com/chi"]); chi != "" {
		return "chi", chi, true
	}
	if chk := strings.TrimSpace(w.Labels["clickhouse-keeper.altinity.com/chk"]); chk != "" {
		return "chk", chk, true
	}
	name := strings.ToLower(w.Name)
	if strings.HasPrefix(name, "chi-") {
		prefix = "chi"
	} else if strings.HasPrefix(name, "chk-") {
		prefix = "chk"
	} else {
		return "", "", false
	}
	parts := strings.Split(name, "-")
	// Expect at least prefix, install, shard, replica (e.g. chi-timeline-timeline-0-0).
	if len(parts) < 4 {
		return "", "", false
	}
	isDigits := func(s string) bool {
		if len(s) == 0 {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
	if !isDigits(parts[len(parts)-1]) || !isDigits(parts[len(parts)-2]) {
		return "", "", false
	}
	mid := parts[1 : len(parts)-2]
	if len(mid) == 0 {
		return "", "", false
	}
	// If Altinity repeated "<install>-<cluster>" with identical halves (e.g. timeline-timeline),
	// deduplicate to "<install>".
	if len(mid)%2 == 0 {
		half := len(mid) / 2
		same := true
		for i := 0; i < half; i++ {
			if mid[i] != mid[half+i] {
				same = false
				break
			}
		}
		if same {
			mid = mid[:half]
		}
	}
	return prefix, strings.Join(mid, "-"), true
}

// isEnvironmentNamespace returns true for standard environment/stage namespaces
// that should not merge their part-of or Helm domains across different environments.
func isEnvironmentNamespace(ns string) bool {
	n := strings.ToLower(strings.TrimSpace(ns))
	switch n {
	case "dev", "development", "staging", "stage", "prod", "production",
		"autopush", "qa", "uat", "sandbox", "preview", "canary", "nonprod":
		return true
	}
	for _, suf := range []string{"-dev", "-staging", "-prod", "-nonprod", "-e2e", "-self-hosted"} {
		if strings.HasSuffix(n, suf) {
			return true
		}
	}
	for _, pref := range []string{"dev-", "staging-", "prod-"} {
		if strings.HasPrefix(n, pref) {
			return true
		}
	}
	return false
}
