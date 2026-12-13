package architecture

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type edgeAcc struct {
	edge            Edge
	ev              map[string]bool
	obsEvCount      int
	staticEvCount   int
	hasAcceptedEdge bool
}

// Build runs the 4-stage heuristic pipeline on a cluster Snapshot and returns
// a semantic business-architecture Graph.
func Build(snap Snapshot) *Graph {
	now := time.Now().UTC()

	// Index Services by "ns/name" and record all cluster namespaces so 2-label
	// in-cluster DNS shortcuts (e.g. opentelemetry-collector.observability) are
	// never mistaken for external internet domains.
	svcByKey := make(map[string]ServiceInput, len(snap.Services))
	clusterNS := make(map[string]bool)
	for _, svc := range snap.Services {
		svcByKey[svc.Namespace+"/"+svc.Name] = svc
		if svc.Namespace != "" {
			clusterNS[svc.Namespace] = true
		}
	}
	for _, w := range snap.Workloads {
		if w.Namespace != "" {
			clusterNS[w.Namespace] = true
		}
	}
	for _, cr := range snap.OperatorCRs {
		if cr.Namespace != "" {
			clusterNS[cr.Namespace] = true
		}
	}
	for _, entry := range snap.Entries {
		if entry.Namespace != "" {
			clusterNS[entry.Namespace] = true
		}
	}

	// Collect all Ingress/Gateway hosts so we never misclassify the app's own
	// public URL in an env var as an external third-party dependency.
	selfHosts := make(map[string]bool)
	for _, entry := range snap.Entries {
		for _, h := range entry.Hosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h != "" {
				selfHosts[h] = true
			}
		}
	}

	// Pre-scan live traffic to detect high fan-out scrapers (e.g. Prometheus / custom telemetry agents).
	scraperNSCount := computeScraperFanout(snap.Flows)

	// Stage 1: Collapse Operator CRs and versioned workloads behind the same Service.
	nodesByID := make(map[string]*Node)
	// workloadKey ("ns/name") -> nodeID (for resolving flows, services, and static refs)
	workloadToNode := make(map[string]string)
	// serviceKey ("ns/svcName") -> []nodeID
	serviceToNodes := make(map[string][]string)

	// 1a. Create Operator Data CR nodes (e.g., CNPG Cluster, Strimzi Kafka, ClickHouseInstallation)
	// and record which generated workloads/poolers collapse into them.
	collapsedWorkloadKeys := make(map[string]string) // "ns/wlName" -> operator nodeID
	for _, cr := range snap.OperatorCRs {
		nodeID := fmt.Sprintf("cr/%s/%s/%s", cr.Namespace, cr.Kind, cr.Name)
		override := matchOverride(snap.LayerOverrides, cr.Namespace, cr.Kind, cr.Name)
		layer := LayerData
		reason := fmt.Sprintf("Managed %s cluster (%s)", cr.Tech, cr.Kind)
		if override != "" {
			layer = override
			reason = "Set explicitly by user override"
		} else if isPlatformNamespace(cr.Namespace) {
			layer = LayerPlatform
			reason = fmt.Sprintf("Runs in platform namespace %s", cr.Namespace)
		}
		var badges []string
		if cr.Instances > 0 {
			badges = append(badges, fmt.Sprintf("%d inst", cr.Instances))
		}
		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            cr.Name,
			Namespace:       cr.Namespace,
			Kind:            cr.Kind,
			Layer:           layer,
			Status:          normalizeStatus(cr.Status),
			Tech:            cr.Tech,
			Reason:          reason,
			ReadyReplicas:   cr.ReadyInstances,
			DesiredReplicas: cr.Instances,
			Badges:          badges,
			Members: []MemberRef{{
				Group:     cr.Group,
				Kind:      cr.Kind,
				Namespace: cr.Namespace,
				Name:      cr.Name,
				Status:    normalizeStatus(cr.Status),
			}},
			Provenance: Provenance{
				ManagedBy: cr.ManagedBy,
			},
		}
		workloadToNode[cr.Namespace+"/"+cr.Name] = nodeID
		for _, assoc := range cr.AssociatedNames {
			collapsedWorkloadKeys[cr.Namespace+"/"+assoc] = nodeID
			workloadToNode[cr.Namespace+"/"+assoc] = nodeID
		}
		// Match common operator-generated services (e.g. CNPG <name>-rw, <name>-ro, <name>-r, <name>-pooler-*)
		for _, svc := range snap.Services {
			if svc.Namespace != cr.Namespace {
				continue
			}
			if svc.Name == cr.Name ||
				svc.Name == cr.Name+"-rw" ||
				svc.Name == cr.Name+"-ro" ||
				svc.Name == cr.Name+"-r" ||
				strings.HasPrefix(svc.Name, cr.Name+"-pooler") ||
				strings.HasPrefix(svc.Name, cr.Name+"-kafka") {
				serviceToNodes[svc.Namespace+"/"+svc.Name] = appendUnique(serviceToNodes[svc.Namespace+"/"+svc.Name], nodeID)
			}
		}
	}

	// Determine which workloads are selected by which Services using an O(W+S)
	// label-inverted index (avoids O(W*S) scans on 1000+ workload clusters).
	svcsByNSLabel := make(map[string][]int)
	svcByNSName := make(map[string]int, len(snap.Services))
	for i, svc := range snap.Services {
		svcByNSName[svc.Namespace+"/"+svc.Name] = i
		if len(svc.Selector) == 0 {
			continue
		}
		// Pick the deterministically smallest selector key for indexing.
		firstKey := ""
		for k := range svc.Selector {
			if firstKey == "" || k < firstKey {
				firstKey = k
			}
		}
		idxKey := svc.Namespace + "\x00" + firstKey + "=" + svc.Selector[firstKey]
		svcsByNSLabel[idxKey] = append(svcsByNSLabel[idxKey], i)
	}

	workloadServices := make(map[string][]ServiceInput) // "ns/kind/name" -> matching Services
	for _, w := range snap.Workloads {
		// Batch Jobs/CronJobs do not serve live Service/Ingress traffic even if they reuse app labels.
		if w.Kind == "Job" || w.Kind == "CronJob" {
			continue
		}
		wKey := w.Namespace + "/" + w.Kind + "/" + w.Name
		podLabels := w.PodLabels
		if len(podLabels) == 0 {
			podLabels = w.Labels
		}
		seenSvc := map[int]bool{}
		for k, v := range podLabels {
			for _, svcIdx := range svcsByNSLabel[w.Namespace+"\x00"+k+"="+v] {
				if seenSvc[svcIdx] {
					continue
				}
				svc := snap.Services[svcIdx]
				if selectorMatches(svc.Selector, podLabels) {
					seenSvc[svcIdx] = true
					workloadServices[wKey] = append(workloadServices[wKey], svc)
				}
			}
		}
		// Strategy-declared Services (e.g. Argo Rollouts canary/stable/active/preview)
		// carry live rollouts-pod-template-hash selectors absent from the static template.
		for _, svcName := range w.ExplicitServices {
			if svcIdx, ok := svcByNSName[w.Namespace+"/"+svcName]; ok && !seenSvc[svcIdx] {
				seenSvc[svcIdx] = true
				workloadServices[wKey] = append(workloadServices[wKey], snap.Services[svcIdx])
			}
		}
		sort.Slice(workloadServices[wKey], func(i, j int) bool {
			return workloadServices[wKey][i].Name < workloadServices[wKey][j].Name
		})
	}

	// Detect versioned/canary sibling Deployments/Rollouts selected by the exact same
	// Service and sharing the same app label (e.g. bookinfo reviews-v1/v2/v3, Flagger storefront + storefront-primary).
	type versionGroupKey struct {
		ns  string
		app string
		svc string
	}
	versionGroups := make(map[versionGroupKey][]WorkloadInput)
	workloadInVersionGroup := make(map[string]versionGroupKey)

	for _, w := range snap.Workloads {
		if w.Kind != "Deployment" && w.Kind != "Rollout" {
			continue
		}
		if _, alreadyCR := collapsedWorkloadKeys[w.Namespace+"/"+w.Name]; alreadyCR {
			continue
		}
		wKey := w.Namespace + "/" + w.Kind + "/" + w.Name
		svcs := workloadServices[wKey]
		if len(svcs) == 0 {
			continue
		}
		appLabel := firstNonEmpty(w.PodLabels["app.kubernetes.io/name"], w.PodLabels["app"], w.Labels["app.kubernetes.io/name"], w.Labels["app"])
		if appLabel == "" {
			continue
		}
		// Pick the primary matching service whose name matches appLabel (or first sorted).
		primarySvc := svcs[0].Name
		for _, s := range svcs {
			if s.Name == appLabel {
				primarySvc = s.Name
				break
			}
		}
		gk := versionGroupKey{ns: w.Namespace, app: appLabel, svc: primarySvc}
		versionGroups[gk] = append(versionGroups[gk], w)
	}
	for gk, members := range versionGroups {
		if len(members) < 2 {
			continue
		}
		// Only collapse if members look like versions/canaries (version label, -vN, -primary, -canary, -stable).
		if !looksLikeVersionSiblings(gk.app, members) {
			continue
		}
		for _, m := range members {
			workloadInVersionGroup[m.Namespace+"/"+m.Kind+"/"+m.Name] = gk
		}
	}

	// Detect Altinity ClickHouse / ClickHouse Keeper shard StatefulSets
	// (chi-<install>-<cluster>-<shard>-<rep> / chk-<install>-<cluster>-<shard>-<rep>)
	// and collapse shards of the same installation into one logical Data node.
	type chGroupKey struct {
		ns      string
		prefix  string // "chi" or "chk"
		install string
	}
	chGroups := make(map[chGroupKey][]WorkloadInput)
	workloadInCHGroup := make(map[string]chGroupKey)
	for _, w := range snap.Workloads {
		if w.Kind != "StatefulSet" {
			continue
		}
		if _, alreadyCR := collapsedWorkloadKeys[w.Namespace+"/"+w.Name]; alreadyCR {
			continue
		}
		if pref, inst, ok := parseClickHouseShardName(w); ok {
			gk := chGroupKey{ns: w.Namespace, prefix: pref, install: inst}
			chGroups[gk] = append(chGroups[gk], w)
		}
	}
	for gk, members := range chGroups {
		if len(members) < 2 {
			continue
		}
		for _, m := range members {
			workloadInCHGroup[m.Namespace+"/"+m.Kind+"/"+m.Name] = gk
		}
	}

	// Track which workloads are kept in each node so Stage 3 can mine their env vars.
	nodeWorkloads := make(map[string][]WorkloadInput)
	collapsedCount := 0

	// 1b-ch. Create collapsed ClickHouse / ClickHouse Keeper nodes.
	for gk, members := range chGroups {
		if len(members) < 2 {
			continue
		}
		sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
		rep := members[0]
		nodeID := fmt.Sprintf("ch/%s/%s/%s", gk.ns, gk.prefix, gk.install)
		override := matchOverride(snap.LayerOverrides, gk.ns, rep.Kind, gk.install)
		layer, tech, firstParty, reason := classifyWorkload(rep, true, 0, override)
		if tech == "" {
			tech = "clickhouse"
		}
		if gk.prefix == "chk" && layer == LayerData {
			reason = fmt.Sprintf("ClickHouse Keeper cluster (%d nodes)", len(members))
		} else if layer == LayerData {
			reason = fmt.Sprintf("ClickHouse cluster (%d shards/replicas)", len(members))
		}
		var memberRefs []MemberRef
		ready, desired := 0, 0
		worstStatus := "healthy"
		for _, m := range members {
			memberRefs = append(memberRefs, MemberRef{
				Kind:      m.Kind,
				Namespace: m.Namespace,
				Name:      m.Name,
				Status:    normalizeStatus(m.Status),
			})
			ready += m.ReadyReplicas
			desired += m.DesiredReplicas
			worstStatus = combineWorstStatus(worstStatus, normalizeStatus(m.Status))
			workloadToNode[m.Namespace+"/"+m.Name] = nodeID
			for _, s := range workloadServices[m.Namespace+"/"+m.Kind+"/"+m.Name] {
				serviceToNodes[s.Namespace+"/"+s.Name] = appendUnique(serviceToNodes[s.Namespace+"/"+s.Name], nodeID)
			}
		}
		collapsedCount += len(members) - 1
		badge := fmt.Sprintf("%d shards", len(members))
		if gk.prefix == "chk" {
			badge = fmt.Sprintf("%d nodes", len(members))
		}
		primaryC, _ := primaryContainer(rep.Containers)
		reg, _, _ := parseImageParts(primaryC.Image)
		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            gk.install,
			Namespace:       gk.ns,
			Kind:            rep.Kind,
			Layer:           layer,
			Status:          worstStatus,
			Tech:            tech,
			Reason:          reason,
			FirstParty:      firstParty,
			ReadyReplicas:   ready,
			DesiredReplicas: desired,
			Members:         memberRefs,
			Badges:          []string{badge},
			Exposed:         true,
			Provenance: Provenance{
				ManagedBy: rep.ManagedBy,
				HelmChart: rep.HelmChart,
				GitRepo:   rep.GitRepo,
				Image:     primaryC.Image,
				Registry:  reg,
			},
		}
		nodeWorkloads[nodeID] = append(nodeWorkloads[nodeID], members...)
	}

	// 1b. Create collapsed versioned-service nodes.
	createdVersionGroups := make(map[versionGroupKey]bool)
	for gk, members := range versionGroups {
		if len(members) < 2 {
			continue
		}
		if _, ok := workloadInVersionGroup[members[0].Namespace+"/"+members[0].Kind+"/"+members[0].Name]; !ok {
			continue
		}
		if createdVersionGroups[gk] {
			continue
		}
		createdVersionGroups[gk] = true
		sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })

		rep := members[0]
		nodeID := fmt.Sprintf("app/%s/%s", gk.ns, gk.app)
		if gk.svc != "" && gk.svc != gk.app {
			nodeID = fmt.Sprintf("app/%s/%s/%s", gk.ns, gk.svc, gk.app)
		}
		override := matchOverride(snap.LayerOverrides, gk.ns, rep.Kind, gk.app)
		scraperNS := 0
		for _, m := range members {
			if c := scraperNSCount[m.Namespace+"/"+m.Name]; c > scraperNS {
				scraperNS = c
			}
		}
		layer, tech, firstParty, reason := classifyWorkload(rep, true, scraperNS, override)

		var memberRefs []MemberRef
		var versions []string
		ready, desired := 0, 0
		worstStatus := "healthy"
		for _, m := range members {
			ver := firstNonEmpty(m.PodLabels["version"], m.Labels["version"], trimVersionSuffix(m.Name, gk.app))
			if ver != "" {
				versions = append(versions, ver)
			}
			memberRefs = append(memberRefs, MemberRef{
				Kind:      m.Kind,
				Namespace: m.Namespace,
				Name:      m.Name,
				Version:   ver,
				Status:    normalizeStatus(m.Status),
			})
			ready += m.ReadyReplicas
			desired += m.DesiredReplicas
			worstStatus = combineWorstStatus(worstStatus, normalizeStatus(m.Status))
			workloadToNode[m.Namespace+"/"+m.Name] = nodeID
			for _, s := range workloadServices[m.Namespace+"/"+m.Kind+"/"+m.Name] {
				serviceToNodes[s.Namespace+"/"+s.Name] = appendUnique(serviceToNodes[s.Namespace+"/"+s.Name], nodeID)
			}
		}
		collapsedCount += len(members) - 1

		badges := []string{fmt.Sprintf("%d versions", len(members))}
		if rep.HasHPA {
			badges = append(badges, "HPA")
		}
		primaryC, _ := primaryContainer(rep.Containers)
		reg, _, _ := parseImageParts(primaryC.Image)
		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            gk.app,
			Namespace:       gk.ns,
			Kind:            rep.Kind,
			Layer:           layer,
			Status:          worstStatus,
			Tech:            tech,
			Reason:          reason,
			FirstParty:      firstParty,
			ReadyReplicas:   ready,
			DesiredReplicas: desired,
			Members:         memberRefs,
			Badges:          badges,
			Exposed:         true,
			Provenance: Provenance{
				ManagedBy: rep.ManagedBy,
				HelmChart: rep.HelmChart,
				GitRepo:   rep.GitRepo,
				Image:     primaryC.Image,
				Registry:  reg,
			},
		}
		nodeWorkloads[nodeID] = append(nodeWorkloads[nodeID], members...)
	}

	// 1c. Create individual workload nodes (folding operator-owned poolers/pods into their CR).
	for _, w := range snap.Workloads {
		wFullKey := w.Namespace + "/" + w.Kind + "/" + w.Name
		if _, inVG := workloadInVersionGroup[wFullKey]; inVG {
			continue
		}
		if _, inCH := workloadInCHGroup[wFullKey]; inCH {
			continue
		}
		// Fold workloads owned by an operator CR (or associated pooler) into the CR node.
		if crNodeID, ok := collapsedWorkloadKeys[w.Namespace+"/"+w.Name]; ok {
			if crNode := nodesByID[crNodeID]; crNode != nil {
				crNode.Members = append(crNode.Members, MemberRef{
					Kind:      w.Kind,
					Namespace: w.Namespace,
					Name:      w.Name,
					Status:    normalizeStatus(w.Status),
				})
				if strings.Contains(strings.ToLower(w.Name), "pooler") {
					crNode.Badges = appendUnique(crNode.Badges, "PgBouncer")
				}
				nodeWorkloads[crNodeID] = append(nodeWorkloads[crNodeID], w)
				collapsedCount++
			}
			continue
		}
		if w.OwnerKind != "" && w.OwnerName != "" {
			if crNodeID, ok := nodesByID[fmt.Sprintf("cr/%s/%s/%s", w.Namespace, w.OwnerKind, w.OwnerName)]; ok {
				crNodeID.Members = append(crNodeID.Members, MemberRef{
					Kind:      w.Kind,
					Namespace: w.Namespace,
					Name:      w.Name,
					Status:    normalizeStatus(w.Status),
				})
				workloadToNode[w.Namespace+"/"+w.Name] = crNodeID.ID
				nodeWorkloads[crNodeID.ID] = append(nodeWorkloads[crNodeID.ID], w)
				collapsedCount++
				continue
			}
		}

		svcs := workloadServices[wFullKey]
		exposed := len(svcs) > 0 || (snap.ServicesUnavailable && len(w.ExplicitServices) > 0)
		nodeID := fmt.Sprintf("wl/%s/%s/%s", w.Namespace, w.Kind, w.Name)
		override := matchOverride(snap.LayerOverrides, w.Namespace, w.Kind, w.Name)
		layer, tech, firstParty, reason := classifyWorkload(w, exposed, scraperNSCount[w.Namespace+"/"+w.Name], override)

		var badges []string
		if w.Kind == "CronJob" || w.Kind == "Job" {
			badges = append(badges, w.Kind)
		}
		if w.HasHPA {
			badges = append(badges, "HPA")
		}
		if w.HasPVC {
			badges = append(badges, "PVC")
		}
		primaryC, _ := primaryContainer(w.Containers)
		reg, _, _ := parseImageParts(primaryC.Image)

		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            w.Name,
			Namespace:       w.Namespace,
			Kind:            w.Kind,
			Layer:           layer,
			Status:          normalizeStatus(w.Status),
			Tech:            tech,
			Reason:          reason,
			FirstParty:      firstParty,
			ReadyReplicas:   w.ReadyReplicas,
			DesiredReplicas: w.DesiredReplicas,
			Exposed:         exposed,
			Badges:          badges,
			Members: []MemberRef{{
				Kind:      w.Kind,
				Namespace: w.Namespace,
				Name:      w.Name,
				Status:    normalizeStatus(w.Status),
			}},
			Provenance: Provenance{
				ManagedBy: w.ManagedBy,
				HelmChart: w.HelmChart,
				GitRepo:   w.GitRepo,
				Image:     primaryC.Image,
				Registry:  reg,
			},
		}
		workloadToNode[w.Namespace+"/"+w.Name] = nodeID
		nodeWorkloads[nodeID] = []WorkloadInput{w}
		for _, s := range svcs {
			serviceToNodes[s.Namespace+"/"+s.Name] = appendUnique(serviceToNodes[s.Namespace+"/"+s.Name], nodeID)
		}
		// Only synthesize unverified strategy Service names when the Service inventory
		// itself is unavailable; when Services are complete, missing/deleted strategy
		// Services must remain unresolved so routes report "No backend" honestly.
		if snap.ServicesUnavailable {
			for _, svcName := range w.ExplicitServices {
				if svcName != "" {
					serviceToNodes[w.Namespace+"/"+svcName] = appendUnique(serviceToNodes[w.Namespace+"/"+svcName], nodeID)
				}
			}
		}
	}

	// 1d. Create Entry nodes for Ingresses, Gateways, HTTPRoutes, LoadBalancer Services,
	// and index ExternalName Services BEFORE routes so route backends resolve cleanly.
	const maxObsEdgeEvidence = 4
	const maxStaticEdgeEvidence = 4
	edgesMap := make(map[string]*edgeAcc)
	addEdge := func(src, dst string, kind EdgeKind, protocol string, port int, evidence string, obs *ObservedEdgeMetrics) {
		if src == "" || dst == "" || src == dst {
			return
		}
		if nodesByID[src] == nil || nodesByID[dst] == nil {
			return
		}
		key := src + "->" + dst
		acc := edgesMap[key]
		if acc == nil {
			acc = &edgeAcc{
				edge: Edge{
					ID:       key,
					Source:   src,
					Target:   dst,
					Kind:     kind,
					Protocol: protocol,
					Port:     port,
				},
				ev: map[string]bool{},
			}
			edgesMap[key] = acc
		}
		// Upgrade edge kind priority: observed > config > inferred.
		if edgeKindRank(kind) > edgeKindRank(acc.edge.Kind) {
			acc.edge.Kind = kind
		}
		if acc.edge.Protocol == "" && protocol != "" {
			acc.edge.Protocol = protocol
		}
		if acc.edge.Port == 0 && port > 0 {
			acc.edge.Port = port
		}
		// Keep separate evidence budgets for observed vs. static/declaration evidence so
		// noisy multi-flow observations never evict ServiceEntry or config explanations.
		if evidence != "" && !acc.ev[evidence] {
			isObsEv := obs != nil
			if isObsEv && acc.obsEvCount < maxObsEdgeEvidence {
				acc.ev[evidence] = true
				acc.obsEvCount++
				acc.edge.Evidence = append(acc.edge.Evidence, evidence)
			} else if !isObsEv && acc.staticEvCount < maxStaticEdgeEvidence {
				acc.ev[evidence] = true
				acc.staticEvCount++
				acc.edge.Evidence = append(acc.edge.Evidence, evidence)
			}
		}
		if obs != nil {
			if acc.edge.Observed == nil {
				cp := *obs
				acc.edge.Observed = &cp
			} else {
				acc.edge.Observed.Connections += obs.Connections
				acc.edge.Observed.FlowCount += obs.FlowCount
				acc.edge.Observed.RequestRate += obs.RequestRate
				acc.edge.Observed.ErrorRate += obs.ErrorRate
				acc.edge.Observed.BytesSent += obs.BytesSent
				acc.edge.Observed.BytesRecv += obs.BytesRecv
				if obs.LatencyP95Ms > acc.edge.Observed.LatencyP95Ms {
					acc.edge.Observed.LatencyP95Ms = obs.LatencyP95Ms
				}
				// Recompute health from merged RequestRate & ErrorRate totals so multi-flow
				// edges never inherit stale first-observation health.
				acc.edge.Observed.Health = "ok"
				if acc.edge.Observed.RequestRate > 0 && acc.edge.Observed.ErrorRate > 0 {
					ratio := acc.edge.Observed.ErrorRate / acc.edge.Observed.RequestRate
					if ratio > 0.05 {
						acc.edge.Observed.Health = "error"
					} else if ratio > 0.01 {
						acc.edge.Observed.Health = "warning"
					}
				}
			}
		}
	}

	ensureExternalNode := func(host string, port int, reason string) string {
		id, label, tech := classifyExternalEndpoint(host, port)
		if nodesByID[id] == nil {
			nodesByID[id] = &Node{
				ID:     id,
				Name:   label,
				Kind:   "External",
				Layer:  LayerExternal,
				Status: "neutral",
				Tech:   tech,
				Reason: reason,
			}
		}
		return id
	}

	// Index ExternalName Services BEFORE Entry route resolution so Ingress/Traefik/Contour
	// routes targeting an ExternalName alias resolve cleanly, including bounded internal
	// *.svc(.cluster.local) alias chains (max depth 4, cycle-safe, scope-respecting).
	externalNameResolvedHost := make(map[string]string) // "ns/svcName" -> final external DNS host
	for _, svc := range snap.Services {
		if svc.Type != "ExternalName" || strings.TrimSpace(svc.ExternalName) == "" {
			continue
		}
		startKey := svc.Namespace + "/" + svc.Name
		cur := svc
		visited := map[string]bool{startKey: true}
		for depth := 0; depth < 4; depth++ {
			targetHost := strings.TrimSuffix(strings.TrimSpace(cur.ExternalName), ".")
			if targetHost == "" {
				break
			}
			// Check if ExternalName points to an in-cluster Service (internal alias).
			if aliasSvc, ok := resolveClusterServiceHost(targetHost, cur.Namespace, svcByKey); ok {
				if len(snap.ScopedNamespaces) > 0 && !snap.ScopedNamespaces[aliasSvc.Namespace] {
					break
				}
				aliasKey := aliasSvc.Namespace + "/" + aliasSvc.Name
				if visited[aliasKey] {
					break // Cycle guard
				}
				visited[aliasKey] = true
				if aliasSvc.Type == "ExternalName" && strings.TrimSpace(aliasSvc.ExternalName) != "" {
					cur = aliasSvc
					continue
				}
				for _, tid := range serviceToNodes[aliasKey] {
					serviceToNodes[startKey] = appendUnique(serviceToNodes[startKey], tid)
				}
				break
			}
			// Explicit ExternalName DNS target: preserve valid private/internal DNS hosts
			// (e.g. db.corp.internal, *.ec2.internal) while keeping readiness unknown.
			if isValidExplicitExternalName(targetHost) {
				extID := ensureExternalNode(targetHost, firstPort(svc.Ports), fmt.Sprintf("Kubernetes ExternalName Service (%s/%s -> %s)", svc.Namespace, svc.Name, targetHost))
				externalNameResolvedHost[startKey] = targetHost
				serviceToNodes[startKey] = appendUnique(serviceToNodes[startKey], extID)
			}
			break
		}
	}

	// Track in-cluster Ingress/HTTPRoute host -> target business node IDs so env URLs
	// referencing another service's in-cluster Ingress host wire directly to that service.
	selfHostTargets := make(map[string][]string)
	// Collapse multiple Ingresses/HTTPRoutes sharing the same (namespace, primaryHost)
	// into one Entry node fanning out to all their backend services.
	entryByHostKey := make(map[string]string) // "ns/host" -> entryID
	entryRouteCount := make(map[string]int)

	// Track per-Entry route health (only for Service targets whose namespace is in scope)
	// so dangling routes or 0-ready targets surface clearly without false-flagging
	// out-of-scope namespaces or non-Service backends.
	type entryHealthAcc struct {
		inScopeServiceTargets int
		resolvedTargets       int
		readyTargets          int
		unreadyTargets        int
		missingServices       []string
	}
	entryHealth := make(map[string]*entryHealthAcc)

	for _, entry := range snap.Entries {
		// Skip ephemeral cert-manager ACME HTTP-01 solver Ingresses.
		if strings.HasPrefix(strings.ToLower(entry.Name), "cm-acme-http-solver-") {
			continue
		}
		// Inspect resolved targets: skip entries that only point to Platform workloads
		// (even if the entry lives in a non-system namespace like grafana-mcp).
		hasAnyTarget := false
		hasBusinessTarget := false
		for _, t := range entry.Targets {
			tNS := firstNonEmpty(t.ServiceNamespace, entry.Namespace)
			for _, nid := range serviceToNodes[tNS+"/"+t.ServiceName] {
				if n := nodesByID[nid]; n != nil {
					hasAnyTarget = true
					if n.Layer != LayerPlatform {
						hasBusinessTarget = true
					}
				}
			}
		}
		if isPlatformNamespace(entry.Namespace) && !hasBusinessTarget {
			continue
		}
		if hasAnyTarget && !hasBusinessTarget {
			continue
		}

		label := entry.Name
		primaryHost := ""
		if len(entry.Hosts) > 0 {
			primaryHost = strings.ToLower(strings.TrimSpace(entry.Hosts[0]))
			if primaryHost != "" {
				label = primaryHost
			}
		}

		var entryID string
		if primaryHost != "" {
			hostKey := entry.Namespace + "/" + primaryHost
			if existingID, exists := entryByHostKey[hostKey]; exists {
				entryID = existingID
				if en := nodesByID[entryID]; en != nil {
					en.Members = append(en.Members, MemberRef{
						Group:     entry.Group,
						Kind:      entry.Kind,
						Namespace: entry.Namespace,
						Name:      entry.Name,
					})
					if entry.Status != "" {
						en.Status = combineWorstStatus(en.Status, normalizeStatus(entry.Status))
					}
					en.Badges = appendUnique(en.Badges, entry.Kind)
				}
				entryRouteCount[entryID]++
				collapsedCount++
			} else {
				entryID = fmt.Sprintf("entry/%s/host/%s", entry.Namespace, primaryHost)
				entryByHostKey[hostKey] = entryID
				entryRouteCount[entryID] = 1
			}
		} else {
			entryID = fmt.Sprintf("entry/%s/%s/%s", entry.Namespace, entry.Kind, entry.Name)
			entryRouteCount[entryID] = 1
		}

		if nodesByID[entryID] == nil {
			var badges []string
			if len(entry.Hosts) > 1 {
				badges = append(badges, fmt.Sprintf("+%d hosts", len(entry.Hosts)-1))
			}
			badges = append(badges, entry.Kind)
			initialStatus := "neutral"
			if entry.Status != "" {
				initialStatus = normalizeStatus(entry.Status)
			}
			nodesByID[entryID] = &Node{
				ID:        entryID,
				Name:      label,
				Namespace: entry.Namespace,
				Kind:      entry.Kind,
				Layer:     LayerEntry,
				Status:    initialStatus,
				Tech:      "ingress",
				Reason:    fmt.Sprintf("External entrypoint (%s %s)", entry.Kind, entry.Name),
				Badges:    badges,
				Members: []MemberRef{{
					Group:     entry.Group,
					Kind:      entry.Kind,
					Namespace: entry.Namespace,
					Name:      entry.Name,
				}},
			}
		}
		eh := entryHealth[entryID]
		if eh == nil {
			eh = &entryHealthAcc{}
			entryHealth[entryID] = eh
		}
		for _, t := range entry.Targets {
			tNS := firstNonEmpty(t.ServiceNamespace, entry.Namespace)
			proto := firstNonEmpty(t.Protocol, protocolForPort(t.Port, "http"))
			ev := fmt.Sprintf("%s %s -> %s", entry.Kind, label, t.ServiceName)
			if t.Path != "" && t.Path != "/" {
				ev += " (" + t.Path + ")"
			}
			if t.NonServiceRef {
				// Non-Service backend (e.g. TraefikService, Contour delegate, cloud bucket):
				// do not resolve against core Kubernetes Services of the same name.
				continue
			}
			inScope := len(snap.ScopedNamespaces) == 0 || snap.ScopedNamespaces[tNS]
			svcKey := tNS + "/" + t.ServiceName
			svc, svcExists := svcByKey[svcKey]
			targets := serviceToNodes[svcKey]
			if inScope && t.ServiceName != "" && !snap.ServicesUnavailable {
				eh.inScopeServiceTargets++
				if !svcExists {
					eh.missingServices = appendUnique(eh.missingServices, t.ServiceName)
				} else if svc.Type == "ExternalName" {
					// ExternalName readiness cannot be verified from cluster pods; mark resolved
					// without asserting ready so degraded/unknown state stays honest.
					eh.resolvedTargets++
				} else if svc.ReadyEndpoints != nil {
					// Ground-truth ready pod/endpoint count from covered Pods cache:
					// handles Argo Rollouts, standalone Pods, StrimziPodSets, and scaled-to-zero Deployments accurately.
					eh.resolvedTargets++
					if *svc.ReadyEndpoints > 0 {
						eh.readyTargets++
					} else {
						eh.unreadyTargets++
					}
				} else if len(targets) > 0 {
					eh.resolvedTargets++
					targetReady := false
					for _, tid := range targets {
						if tn := nodesByID[tid]; tn != nil && tn.ReadyReplicas > 0 {
							targetReady = true
							break
						}
					}
					if targetReady {
						eh.readyTargets++
					} else if !snap.WorkloadsUnavailable {
						eh.unreadyTargets++
					}
				}
				// When svc.ReadyEndpoints == nil and len(targets) == 0 (e.g. selectorless Service or
				// custom controller we didn't collect), leave readiness unknown rather than falsely warning.
			}
			for _, targetID := range targets {
				if tn := nodesByID[targetID]; tn != nil && tn.Layer == LayerPlatform {
					continue
				}
				edgeEv := ev
				if extHost := externalNameResolvedHost[svcKey]; extHost != "" {
					edgeEv = fmt.Sprintf("%s %s -> ExternalName Service %s -> %s", entry.Kind, label, t.ServiceName, extHost)
				}
				if entry.Rejected {
					edgeEv += " (route rejected)"
				}
				addEdge(entryID, targetID, EdgeConfig, proto, t.Port, edgeEv, nil)
				if acc := edgesMap[entryID+"->"+targetID]; acc != nil {
					if entry.Rejected {
						if !acc.hasAcceptedEdge {
							acc.edge.RouteRejected = true
						}
					} else if entry.Group != "gateway.networking.k8s.io" || entry.Accepted {
						// Ingresses or explicitly accepted Gateway routes clear sibling rejection;
						// a Gateway route without Accepted=True (e.g. empty status or ResolvedRefs=False only)
						// cannot clear a sibling's rejection.
						acc.hasAcceptedEdge = true
						acc.edge.RouteRejected = false
					}
				}
				for _, h := range entry.Hosts {
					hl := strings.ToLower(strings.TrimSpace(h))
					if hl != "" {
						selfHostTargets[hl] = appendUnique(selfHostTargets[hl], targetID)
					}
				}
			}
		}
	}
	for eid, cnt := range entryRouteCount {
		en := nodesByID[eid]
		if en == nil {
			continue
		}
		if cnt > 1 {
			en.Badges = appendUnique(en.Badges, fmt.Sprintf("%d routes", cnt))
			en.Reason = fmt.Sprintf("External entrypoint (%d %s rules sharing %s)", cnt, en.Kind, en.Name)
		}
		if eh := entryHealth[eid]; eh != nil && eh.inScopeServiceTargets > 0 {
			if len(eh.missingServices) > 0 && eh.resolvedTargets == 0 {
				en.Status = "unhealthy"
				en.Badges = appendUnique(en.Badges, "No backend")
				en.Reason += fmt.Sprintf(" — target Service %s not found", strings.Join(eh.missingServices, ", "))
			} else if len(eh.missingServices) > 0 {
				// Partial outage on a multi-route host: preserve missing-service signal even when siblings are healthy.
				en.Status = combineWorstStatus(en.Status, "degraded")
				en.Badges = appendUnique(en.Badges, "Missing backend")
				en.Reason += fmt.Sprintf(" — target Service %s not found", strings.Join(eh.missingServices, ", "))
			} else if eh.readyTargets == 0 && eh.unreadyTargets > 0 {
				en.Status = combineWorstStatus(en.Status, "degraded")
				en.Badges = appendUnique(en.Badges, "0 ready")
				en.Reason += " — target Service has 0 ready endpoints"
			} else if eh.unreadyTargets > 0 {
				en.Status = combineWorstStatus(en.Status, "degraded")
				en.Badges = appendUnique(en.Badges, "Degraded backend")
				en.Reason += fmt.Sprintf(" — %d of %d routed backends have 0 ready endpoints", eh.unreadyTargets, eh.inScopeServiceTargets)
			} else if en.Status == "neutral" && eh.readyTargets > 0 {
				en.Status = "healthy"
			}
		}
	}

	// Also turn LoadBalancer Services (not already targeted by an Ingress/Gateway) into Entry links.
	for _, svc := range snap.Services {
		if svc.Type == "LoadBalancer" && !isPlatformNamespace(svc.Namespace) {
			targets := serviceToNodes[svc.Namespace+"/"+svc.Name]
			if len(targets) > 0 {
				entryID := fmt.Sprintf("entry/%s/Service/%s", svc.Namespace, svc.Name)
				if nodesByID[entryID] == nil {
					nodesByID[entryID] = &Node{
						ID:        entryID,
						Name:      svc.Name,
						Namespace: svc.Namespace,
						Kind:      "Service",
						Layer:     LayerEntry,
						Status:    "healthy",
						Tech:      "ingress",
						Reason:    fmt.Sprintf("LoadBalancer Service (%s/%s)", svc.Namespace, svc.Name),
						Badges:    []string{"LoadBalancer"},
						Members:   []MemberRef{{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name}},
					}
				}
				p := firstPort(svc.Ports)
				for _, tid := range targets {
					addEdge(entryID, tid, EdgeConfig, protocolForPort(p, ""), p, fmt.Sprintf("LoadBalancer Service %s", svc.Name), nil)
				}
			}
		}
	}

	// Stage 2: Fuse Observed Live Traffic Edges.
	resolveFlowEndpoint := func(kind, ns, name, workload, ip string, port int, isDest bool) string {
		if kind == "Host" {
			return ""
		}
		if kind == "External" {
			// Skip noise DNS / NTP / bare unknown external when source.
			if !isDest && (name == "" || name == "world") {
				return ""
			}
			host := name
			if host == "" || host == "world" {
				host = ip
			}
			return ensureExternalNode(host, port, "Observed external network traffic")
		}
		// Prefer resolved workload name, then service name, then endpoint name.
		if workload != "" {
			if nid, ok := workloadToNode[ns+"/"+workload]; ok {
				return nid
			}
		}
		if name != "" {
			if nid, ok := workloadToNode[ns+"/"+name]; ok {
				return nid
			}
			if nids := serviceToNodes[ns+"/"+name]; len(nids) == 1 {
				return nids[0]
			}
		}
		return ""
	}

	for _, f := range snap.Flows {
		if f.LikelyOverlay {
			continue
		}
		// Ignore DNS lookups to kube-dns/coredns (noise on business architecture).
		if f.Port == 53 || strings.EqualFold(f.L7Protocol, "DNS") {
			continue
		}
		srcID := resolveFlowEndpoint(f.SourceKind, f.SourceNamespace, f.SourceName, f.SourceWorkload, f.SourceIP, f.Port, false)
		dstID := resolveFlowEndpoint(f.DestKind, f.DestNamespace, f.DestName, f.DestWorkload, f.DestIP, f.Port, true)
		if srcID == "" || dstID == "" || srcID == dstID {
			continue
		}
		proto := f.L7Protocol
		if proto == "" {
			proto = protocolForPort(f.Port, f.Protocol)
		}
		if proto == "" {
			proto = strings.ToUpper(f.Protocol)
		}
		health := "ok"
		// ErrorRate in pkg/traffic is 5xx errors per second, so convert to ratio
		// against RequestRate before applying percentage thresholds (1% / 5%).
		if f.RequestRate > 0 && f.ErrorRate > 0 {
			errRatio := f.ErrorRate / f.RequestRate
			if errRatio > 0.05 {
				health = "error"
			} else if errRatio > 0.01 {
				health = "warning"
			}
		}
		ev := fmt.Sprintf("Observed via %s", firstNonEmpty(snap.TrafficSource, "traffic"))
		if f.DirectionUnknown {
			ev += " (direction unconfirmed)"
		}
		if f.RequestRate > 0 {
			ev = fmt.Sprintf("%s (%.1f req/s)", ev, f.RequestRate)
		} else if f.Connections > 0 {
			ev = fmt.Sprintf("%s (%d conns)", ev, f.Connections)
		}
		addEdge(srcID, dstID, EdgeObserved, proto, f.Port, ev, &ObservedEdgeMetrics{
			Connections:  f.Connections,
			FlowCount:    f.FlowCount,
			RequestRate:  f.RequestRate,
			ErrorRate:    f.ErrorRate,
			BytesSent:    f.BytesSent,
			BytesRecv:    f.BytesRecv,
			LatencyP95Ms: f.LatencyP95Ms,
			Health:       health,
		})
		if acc := edgesMap[srcID+"->"+dstID]; acc != nil {
			// Only keep DirectionUnknown if every observed edge on this pair is unoriented.
			if acc.edge.Observed != nil && acc.edge.Observed.FlowCount == f.FlowCount {
				acc.edge.DirectionUnknown = f.DirectionUnknown
			} else if !f.DirectionUnknown {
				acc.edge.DirectionUnknown = false
			}
		}
		if f.DestKind == "External" && f.DestName != "" {
			if se, matched, portConfirmed := matchServiceEntry(f.DestName, f.Port, f.SourceNamespace, snap.ServiceEntries); matched {
				seEv := fmt.Sprintf("Declared by Istio ServiceEntry %s/%s", se.Namespace, se.Name)
				if !portConfirmed {
					seEv += " (host match)"
				}
				addEdge(srcID, dstID, EdgeObserved, proto, f.Port, seEv, nil)
			}
		}
	}

	// Stage 3: Static Edge Inference (Env vars, ConfigMaps, DB secret hints, External URLs).
	// Index Data nodes per namespace for clean Secret/DB-env matching.
	dataNodesByNS := make(map[string][]*Node)
	for _, n := range nodesByID {
		if n.Layer == LayerData {
			dataNodesByNS[n.Namespace] = append(dataNodesByNS[n.Namespace], n)
		}
	}

	for srcID, workloads := range nodeWorkloads {
		srcNode := nodesByID[srcID]
		if srcNode == nil {
			continue
		}
		for _, w := range workloads {
			// 3a. Parse explicit URLs, host:port, and host env vars -> in-cluster Services OR External APIs.
			candidates := extractHostCandidates(w, snap.ConfigMaps)
			for _, cand := range candidates {
				if svc, ok := resolveClusterServiceHost(cand.host, w.Namespace, svcByKey); ok {
					proto := protocolForPort(firstNonZero(cand.port, firstPort(svc.Ports)), cand.scheme)
					ev := fmt.Sprintf("Env %s -> Service %s", cand.envName, svc.Name)
					if cand.envName == "arg" {
						ev = fmt.Sprintf("Container arg -> Service %s", svc.Name)
					} else if cand.envName == "command" {
						ev = fmt.Sprintf("Container command -> Service %s", svc.Name)
					} else if strings.HasPrefix(cand.envName, "ConfigMap ") {
						ev = fmt.Sprintf("Mounted %s -> Service %s", cand.envName, svc.Name)
					} else if strings.HasPrefix(cand.envName, "Annotation ") {
						ev = fmt.Sprintf("%s -> Service %s", cand.envName, svc.Name)
					}
					svcKey := svc.Namespace + "/" + svc.Name
					if extHost := externalNameResolvedHost[svcKey]; extHost != "" {
						ev += " -> " + extHost
					}
					for _, dstID := range serviceToNodes[svcKey] {
						addEdge(srcID, dstID, EdgeInferred, proto, firstNonZero(cand.port, firstPort(svc.Ports)), ev, nil)
					}
					continue
				}
				// If the URL points to an in-cluster Ingress/HTTPRoute hostname of another service,
				// wire directly to that in-cluster target (instead of dropping or creating a fake External).
				if targets := selfHostTargets[strings.ToLower(cand.host)]; len(targets) > 0 && len(targets) <= 3 && envNameSignalsDependency(cand.envName) {
					proto := protocolForPort(cand.port, cand.scheme)
					if proto == "" {
						proto = "HTTPS"
					}
					ev := fmt.Sprintf("Env %s -> Ingress %s", cand.envName, cand.host)
					for _, dstID := range targets {
						if dstID != srcID {
							addEdge(srcID, dstID, EdgeInferred, proto, cand.port, ev, nil)
						}
					}
					continue
				}
				// External URL dependency:
				// - From env vars: dependency-named env vars with any valid external host
				// - From known URI annotations (e.g. KServe model storage URI): any valid external host
				// - From mounted ConfigMap files: only recognized external SaaS/DB hosts (avoids license/comment URLs)
				isMountedCM := strings.HasPrefix(cand.envName, "ConfigMap ")
				isAnnotation := strings.HasPrefix(cand.envName, "Annotation ")
				allowExternal := (!isMountedCM && !isAnnotation && cand.envName != "arg" && cand.envName != "command" && envNameSignalsDependency(cand.envName) && isValidExternalHost(cand.host, selfHosts, clusterNS)) ||
					(isAnnotation && isValidExternalHost(cand.host, selfHosts, clusterNS)) ||
					(isMountedCM && isValidExternalHost(cand.host, selfHosts, clusterNS) && isKnownExternalServiceHost(cand.host))
				if srcNode.Layer != LayerPlatform && allowExternal {
					extID := ensureExternalNode(cand.host, cand.port, fmt.Sprintf("Referenced by %s (%s)", srcNode.Name, cand.envName))
					proto := protocolForPort(cand.port, cand.scheme)
					if proto == "" {
						proto = "HTTPS"
					}
					ev := fmt.Sprintf("Env %s -> %s", cand.envName, cand.host)
					if isMountedCM {
						ev = fmt.Sprintf("Mounted %s -> %s", cand.envName, cand.host)
					} else if isAnnotation {
						ev = fmt.Sprintf("%s -> %s", cand.envName, cand.host)
					}
					addEdge(srcID, extID, EdgeInferred, proto, cand.port, ev, nil)
					// Declaration confirmation via Istio ServiceEntry (keeps EdgeInferred confidence honest).
					sePort := cand.port
					if sePort == 0 {
						switch strings.ToLower(cand.scheme) {
						case "https":
							sePort = 443
						case "http":
							sePort = 80
						}
					}
					if se, matched, portConfirmed := matchServiceEntry(cand.host, sePort, w.Namespace, snap.ServiceEntries); matched {
						seEv := fmt.Sprintf("Declared by Istio ServiceEntry %s/%s", se.Namespace, se.Name)
						if !portConfirmed {
							seEv += " (host match)"
						}
						addEdge(srcID, extID, EdgeInferred, proto, cand.port, seEv, nil)
					}
				}
			}

			// 3a-ii. Cloud managed-resource env names (graph links) + SaaS credential env names (Inspector hints).
			if srcNode.Layer != LayerPlatform {
				cloudLinks, hints := extractExternalEnvHints(w, snap.ConfigMaps)
				for _, cl := range cloudLinks {
					extID := ensureExternalNode(cl.canonicalHost, 443, fmt.Sprintf("Inferred from env %s on %s", cl.envName, srcNode.Name))
					addEdge(srcID, extID, EdgeInferred, "HTTPS", 443, fmt.Sprintf("Env %s -> %s", cl.envName, cl.provider), nil)
				}
				for _, h := range hints {
					exists := false
					for _, cur := range srcNode.ExternalHints {
						if cur.Provider == h.Provider {
							exists = true
							break
						}
					}
					if !exists && len(srcNode.ExternalHints) < 12 {
						srcNode.ExternalHints = append(srcNode.ExternalHints, h)
					}
				}
			}

			// 3b. Secret-name matching + DB env-var single-match inference (reads zero secret values!).
			// Skip when the source is itself a Data node (e.g. a PgBouncer pooler's PGHOST points
			// to its own database, never to a sibling database in the same namespace).
			nsData := dataNodesByNS[w.Namespace]
			if len(nsData) == 0 || srcNode.Layer == LayerData {
				continue
			}
			for _, c := range w.Containers {
				if isSidecarContainer(c) {
					continue
				}
				// Check secret names (e.g. CNPG "<cluster>-app" secret or "<db-name>" secret).
				secretNames := append([]string(nil), c.EnvFromSecrets...)
				for _, e := range c.Env {
					if e.SecretRef != "" {
						secretNames = append(secretNames, e.SecretRef)
					}
				}
				for _, sec := range secretNames {
					for _, dn := range nsData {
						if dn.ID == srcID {
							continue
						}
						if sec == dn.Name || strings.HasPrefix(sec, dn.Name+"-") {
							addEdge(srcID, dn.ID, EdgeInferred, protocolForPort(0, dn.Tech), 0, fmt.Sprintf("Mounts Secret %s matching %s", sec, dn.Name), nil)
						}
					}
				}
				// Check DB-flavored env var names (even when backed by an opaque Secret) against sole matching Data node in namespace.
				for _, e := range c.Env {
					impliedTech, genericDB := inferEnvDataTech(e.Name)
					if impliedTech == "" && !genericDB {
						continue
					}
					var matches []*Node
					for _, dn := range nsData {
						if dn.ID == srcID {
							continue
						}
						if impliedTech != "" && dn.Tech == impliedTech {
							matches = append(matches, dn)
						} else if genericDB && isSQLOrPrimaryDB(dn.Tech) {
							matches = append(matches, dn)
						}
					}
					if len(matches) == 1 {
						dn := matches[0]
						addEdge(srcID, dn.ID, EdgeInferred, protocolForPort(0, dn.Tech), 0, fmt.Sprintf("Env %s matches sole %s in %s", e.Name, firstNonEmpty(dn.Tech, "datastore"), w.Namespace), nil)
					}
				}
			}
		}
	}

	// Merge optional lens Signals from constituent workloads onto each semantic Node,
	// and build a strict (group, kind, ns, name) lookup for KEDA ScaledObject targets.
	workloadByGKN := make(map[string]string, len(snap.Workloads))
	for nid, workloads := range nodeWorkloads {
		n := nodesByID[nid]
		if n == nil {
			continue
		}
		for _, w := range workloads {
			grp := workloadGroupForKind(w.Kind)
			workloadByGKN[grp+"/"+w.Kind+"/"+w.Namespace+"/"+w.Name] = nid
			if w.Signals != nil {
				n.Signals = MergeNodeSignals(n.Signals, w.Signals)
			}
		}
	}

	// Stage 3c: KEDA ScaledObject autoscaling trigger relationships (strict group/kind/ns/name match,
	// workload-consuming scalers only — never metrics/observability scalers).
	for _, kt := range snap.KEDATriggers {
		if !IsAllowedKEDAConsumerTrigger(kt.TriggerType) {
			continue
		}
		targetID := workloadByGKN[kt.TargetGroup+"/"+kt.TargetKind+"/"+kt.Namespace+"/"+kt.TargetName]
		if targetID == "" {
			continue
		}
		targetNode := nodesByID[targetID]
		if targetNode == nil || targetNode.Layer == LayerPlatform {
			continue
		}
		ev := fmt.Sprintf("KEDA ScaledObject %s (%s trigger)", kt.ScaledObjectName, kt.TriggerType)
		wired := false
		if kt.Address != "" {
			for _, rawAddr := range strings.Split(kt.Address, ",") {
				host, port := parseTriggerAddress(rawAddr)
				if host == "" {
					continue
				}
				if svc, ok := resolveClusterServiceHost(host, kt.Namespace, svcByKey); ok {
					proto := protocolForPort(firstNonZero(port, firstPort(svc.Ports)), kt.TriggerType)
					svcKey := svc.Namespace + "/" + svc.Name
					for _, dstID := range serviceToNodes[svcKey] {
						addEdge(targetID, dstID, EdgeInferred, proto, firstNonZero(port, firstPort(svc.Ports)), ev+" -> Service "+svc.Name, nil)
						wired = true
					}
				} else if isValidExternalHost(host, selfHosts, clusterNS) {
					proto := protocolForPort(port, kt.TriggerType)
					if proto == "" {
						proto = "HTTPS"
					}
					extID := ensureExternalNode(host, port, fmt.Sprintf("Referenced by KEDA ScaledObject %s/%s", kt.Namespace, kt.ScaledObjectName))
					addEdge(targetID, extID, EdgeInferred, proto, port, ev+" -> "+host, nil)
					wired = true
				}
			}
		}
		// Only fall back to the managed cloud endpoint when no explicit Address was
		// declared on the trigger — never replace an unresolvable local/emulator endpoint.
		if !wired && strings.TrimSpace(kt.Address) == "" {
			if cloudHost, proto, ok := cloudQueueTriggerTarget(kt.TriggerType); ok {
				extID := ensureExternalNode(cloudHost, 443, fmt.Sprintf("Referenced by KEDA ScaledObject %s/%s", kt.Namespace, kt.ScaledObjectName))
				addEdge(targetID, extID, EdgeInferred, proto, 443, ev, nil)
			}
		}
	}

	// Stage 3.5: Refine layers using live network traffic (observed-port datastores,
	// outbound-only workers with metrics Services, inbound-serving promotion, edge-entry).
	refineLayersFromTraffic(nodesByID, edgesMap, snap.LayerOverrides, nodeWorkloads)

	// Stage 4: Coroot-style Leaf Category Propagation.
	// If a Data or External node has >=1 inbound edge, 0 outbound edges, and ALL callers
	// are Platform (e.g. argocd-redis, grafana-postgres), fold it into Platform too!
	propagateLeafPlatform(nodesByID, edgesMap)

	// Stage 5: Transitive Edge Contraction across hidden Platform intermediaries (Datadog pattern).
	// If visible A -> platform X -> visible B (up to 2 platform hops), emit a contracted edge A -> B (via X).
	contractPlatformBridges(nodesByID, edgesMap)

	// Stage 5.5: Detect high fan-in Shared Backbones (e.g. auth-service, kafka, shared-redis)
	// before domain splitting so they don't collapse unrelated subsystems together.
	detectSharedBackbones(nodesByID, edgesMap)

	// Stage 6: Business Domain Grouping (explicit -> GitOps/Helm -> multi-ns prefix -> namespace),
	// followed by modularity-gated traffic community splitting on large flat namespaces.
	domains := assignDomains(nodesByID, nodeWorkloads, edgesMap, snap.DomainOverrides)
	domains = splitFlatNamespacesByTraffic(domains, nodesByID, edgesMap)
	domainEdges := buildDomainEdges(domains, nodesByID, edgesMap)

	// Stage 7: Assemble deterministic sorted output + PlatformSummary + Stats.
	nodes := make([]Node, 0, len(nodesByID))
	for _, n := range nodesByID {
		sort.Strings(n.Badges)
		nodes = append(nodes, *n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Layer != nodes[j].Layer {
			return layerOrder(nodes[i].Layer) < layerOrder(nodes[j].Layer)
		}
		if nodes[i].Namespace != nodes[j].Namespace {
			return nodes[i].Namespace < nodes[j].Namespace
		}
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].ID < nodes[j].ID
	})

	edges := make([]Edge, 0, len(edgesMap))
	stats := GraphStats{
		RawWorkloads:   len(snap.Workloads) + len(snap.OperatorCRs),
		CollapsedCount: collapsedCount,
		DomainCount:    len(domains),
	}
	for _, acc := range edgesMap {
		sort.Strings(acc.edge.Evidence)
		sort.Strings(acc.edge.Via)
		edges = append(edges, acc.edge)
		// Count business-visible edges in stats.
		src := nodesByID[acc.edge.Source]
		dst := nodesByID[acc.edge.Target]
		if src != nil && dst != nil && src.Layer != LayerPlatform && dst.Layer != LayerPlatform {
			switch acc.edge.Kind {
			case EdgeObserved:
				stats.ObservedEdges++
			case EdgeConfig:
				stats.ConfigEdges++
			case EdgeInferred:
				stats.InferredEdges++
			}
		}
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })

	platSummary := buildPlatformSummary(nodes)
	for _, n := range nodes {
		switch n.Layer {
		case LayerPlatform:
			stats.PlatformNodes++
		case LayerExternal:
			stats.ExternalNodes++
		default:
			stats.BusinessNodes++
		}
	}

	if domains == nil {
		domains = []Domain{}
	}
	if domainEdges == nil {
		domainEdges = []DomainEdge{}
	}
	trafficStatus := snap.TrafficStatus
	if trafficStatus == "" {
		if snap.TrafficSource != "" && len(snap.Flows) > 0 {
			trafficStatus = "active"
		} else {
			trafficStatus = "none"
		}
	}

	return &Graph{
		Nodes:           nodes,
		Edges:           edges,
		Domains:         domains,
		DomainEdges:     domainEdges,
		PlatformSummary: platSummary,
		TrafficSource:   snap.TrafficSource,
		TrafficActive:   snap.TrafficSource != "" && len(snap.Flows) > 0,
		Coverage: &GraphCoverage{
			ServicesComplete:         !snap.ServicesUnavailable,
			WorkloadsComplete:        !snap.WorkloadsUnavailable,
			TrafficStatus:            trafficStatus,
			TruncatedFlows:           snap.TruncatedFlows,
			PartialReasons:           snap.PartialReasons,
			SignalsIncluded:          snap.SignalsIncluded,
			PodsComplete:             snap.PodsComplete,
			NetworkPoliciesComplete:  snap.NetworkPoliciesComplete,
			CNIPoliciesPresent:       snap.CNIPoliciesPresent,
			ChangesAvailable:         snap.ChangesAvailable,
			ChangesSaturated:         snap.ChangesSaturated,
			ChangesCapped:            snap.ChangesCapped,
			ChangesHistoryIncomplete: snap.ChangesHistoryIncomplete,
		},
		Stats:       stats,
		GeneratedAt: now,
	}
}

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
				if inCount[dst.ID]*outCount[dst.ID] > maxContractionProduct {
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
			managedCounts[scopeKey(n.Namespace, n.Provenance.ManagedBy)]++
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
					Status: "healthy",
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
		// 2. Multi-namespace role-prefix folding (e.g. radar-lt-checkout-{api,worker,cache} -> radar-lt-checkout)
		if pref, ok := splitRoleNamespace(n.Namespace); ok && len(prefixNS[pref]) >= 2 {
			assign(n, "domain/prefix/"+pref, pref, "namespace-prefix", fmt.Sprintf("Folded %d role namespaces sharing prefix %s-*", len(prefixNS[pref]), pref))
			continue
		}
		// 3. app.kubernetes.io/part-of when >=2 nodes share it (env-scoped when in env namespace)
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
		// 4. Verified GitOps / Helm release when >=2 nodes share it (env-scoped when in env namespace)
		if n.Provenance.ManagedBy != "" {
			sk := scopeKey(n.Namespace, n.Provenance.ManagedBy)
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
		return domains[i].Name < domains[j].Name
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

// ============================ HELPERS ============================

func selectorMatches(selector, labels map[string]string) bool {
	if len(selector) == 0 || len(labels) == 0 {
		return false
	}
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func looksLikeVersionSiblings(app string, members []WorkloadInput) bool {
	hasVersion := 0
	for _, m := range members {
		if m.PodLabels["version"] != "" || m.Labels["version"] != "" {
			hasVersion++
			continue
		}
		suf := trimVersionSuffix(m.Name, app)
		if suf != "" {
			hasVersion++
		}
	}
	return hasVersion >= len(members)-1
}

func trimVersionSuffix(name, app string) string {
	if name == app {
		return "base"
	}
	if !strings.HasPrefix(name, app+"-") {
		return ""
	}
	rest := strings.TrimPrefix(name, app+"-")
	switch rest {
	case "primary", "canary", "stable", "preview", "blue", "green":
		return rest
	}
	if len(rest) >= 2 && rest[0] == 'v' && rest[1] >= '0' && rest[1] <= '9' {
		return rest
	}
	return ""
}

func nodePartOf(workloads []WorkloadInput) string {
	for _, w := range workloads {
		if v := strings.TrimSpace(w.Labels["app.kubernetes.io/part-of"]); v != "" {
			return v
		}
	}
	return ""
}

func nodeAnnotation(workloads []WorkloadInput, key string) string {
	for _, w := range workloads {
		if v := strings.TrimSpace(w.Annotations[key]); v != "" {
			return v
		}
	}
	return ""
}

func isSQLOrPrimaryDB(tech string) bool {
	switch tech {
	case "postgres", "mysql", "clickhouse", "mongodb", "cassandra", "cockroach", "neo4j":
		return true
	}
	return false
}

func edgeKindRank(k EdgeKind) int {
	switch k {
	case EdgeObserved:
		return 3
	case EdgeConfig:
		return 2
	case EdgeInferred:
		return 1
	}
	return 0
}

func minEdgeKind(a, b EdgeKind) EdgeKind {
	if edgeKindRank(a) <= edgeKindRank(b) {
		return a
	}
	return b
}

func layerOrder(l Layer) int {
	switch l {
	case LayerEntry:
		return 0
	case LayerService:
		return 1
	case LayerWorker:
		return 2
	case LayerData:
		return 3
	case LayerExternal:
		return 4
	case LayerPlatform:
		return 5
	}
	return 6
}

func normalizeStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "healthy", "ok", "ready", "running":
		return "healthy"
	case "degraded", "warning", "progressing", "pending":
		return "degraded"
	case "unhealthy", "error", "failed", "critical":
		return "unhealthy"
	default:
		return "neutral"
	}
}

func combineWorstStatus(a, b string) string {
	rank := func(s string) int {
		switch s {
		case "unhealthy":
			return 3
		case "degraded":
			return 2
		case "healthy":
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPort(ports []ServicePortInput) int {
	if len(ports) == 0 {
		return 0
	}
	return ports[0].Port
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

func workloadGroupForKind(kind string) string {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet":
		return "apps"
	case "Rollout":
		return "argoproj.io"
	case "Job", "CronJob":
		return "batch"
	default:
		return ""
	}
}

func isNewerTimestamp(candidate, current string) bool {
	tc, errC := time.Parse(time.RFC3339Nano, candidate)
	tu, errU := time.Parse(time.RFC3339Nano, current)
	if errC == nil && errU == nil {
		return tc.After(tu)
	}
	return candidate > current
}

// MergeNodeSignals merges src lens signals into dst (returning a newly allocated copy
// when dst is nil) so multi-workload semantic Nodes and cached-graph overlays combine
// pod health, security posture, NetworkPolicy selection, and latest meaningful change cleanly.
func MergeNodeSignals(dst, src *NodeSignals) *NodeSignals {
	if src == nil {
		return dst
	}
	if dst == nil {
		cp := *src
		if src.RecentChange != nil {
			rc := *src.RecentChange
			cp.RecentChange = &rc
		}
		if src.NetworkPolicy != nil {
			np := *src.NetworkPolicy
			np.PolicyNames = append([]string(nil), src.NetworkPolicy.PolicyNames...)
			cp.NetworkPolicy = &np
		}
		return &cp
	}
	dst.UnhealthyPods += src.UnhealthyPods
	dst.DegradedPods += src.DegradedPods
	dst.Privileged = dst.Privileged || src.Privileged
	dst.HostNetwork = dst.HostNetwork || src.HostNetwork
	if src.RecentChange != nil && (dst.RecentChange == nil || isNewerTimestamp(src.RecentChange.Timestamp, dst.RecentChange.Timestamp)) {
		rc := *src.RecentChange
		dst.RecentChange = &rc
	}
	if src.NetworkPolicy != nil {
		if dst.NetworkPolicy == nil {
			np := *src.NetworkPolicy
			np.PolicyNames = append([]string(nil), src.NetworkPolicy.PolicyNames...)
			dst.NetworkPolicy = &np
		} else {
			if dst.NetworkPolicy.IngressIsolated != src.NetworkPolicy.IngressIsolated ||
				dst.NetworkPolicy.EgressIsolated != src.NetworkPolicy.EgressIsolated {
				dst.NetworkPolicy.MixedReplicas = true
			}
			dst.NetworkPolicy.IngressIsolated = dst.NetworkPolicy.IngressIsolated || src.NetworkPolicy.IngressIsolated
			dst.NetworkPolicy.EgressIsolated = dst.NetworkPolicy.EgressIsolated || src.NetworkPolicy.EgressIsolated
			dst.NetworkPolicy.MixedReplicas = dst.NetworkPolicy.MixedReplicas || src.NetworkPolicy.MixedReplicas
			for _, name := range src.NetworkPolicy.PolicyNames {
				dst.NetworkPolicy.PolicyNames = appendUnique(dst.NetworkPolicy.PolicyNames, name)
			}
		}
	}
	return dst
}

func parseTriggerAddress(raw string) (host string, port int) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "$` \t\n") {
		return "", 0
	}
	if m := reSchemeHost.FindStringSubmatch(s); len(m) >= 4 {
		p, _ := strconv.Atoi(m[3])
		return strings.ToLower(strings.TrimSuffix(m[2], ".")), p
	}
	if m := reHostPort.FindStringSubmatch(s); len(m) >= 3 {
		p, _ := strconv.Atoi(m[2])
		return strings.ToLower(strings.TrimSuffix(m[1], ".")), p
	}
	if !strings.ContainsAny(s, ":/") && len(s) >= 2 {
		return strings.ToLower(strings.TrimSuffix(s, ".")), 0
	}
	return "", 0
}
