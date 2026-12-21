package architecture

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

type edgeAcc struct {
	edge            Edge
	obsCount        int
	obsEvCount      int
	staticEvCount   int
	hasAcceptedEdge bool
}

// snapshotServiceIndex holds precomputed Service, Operator CR, Workload, and
// ExternalName indexes shared between Build() and BuildEndpoints() so the
// snapshot is indexed once instead of twice.
type snapshotServiceIndex struct {
	svcByKey                 map[string]ServiceInput   // "ns/name" -> ServiceInput
	svcByNSName              map[string]int            // "ns/name" -> index into snap.Services
	svcsByNSLabel            map[string][]int          // "ns\x00firstKey=val" -> []index into snap.Services
	clusterNS                map[string]bool           // all namespaces present in snap
	selfHosts                map[string]bool           // declared entry hosts (excluding bare "*")
	workloadServices         map[string][]ServiceInput // "ns/Kind/name" -> matching Services (sorted by Name)
	crServices               map[int][]string          // snap.OperatorCRs index -> matching "ns/svcName" keys
	externalNameAliasTarget  map[string]string         // ExternalName "ns/svcName" -> terminal in-cluster "ns/svcName"
	externalNameResolvedHost map[string]string         // ExternalName "ns/svcName" -> final lowercased external DNS host
}

func operatorCRMatchesService(cr OperatorCRInput, svc ServiceInput, assocSet map[string]bool) bool {
	if svc.Namespace != cr.Namespace {
		return false
	}
	if svc.Name == cr.Name || assocSet[svc.Name] {
		return true
	}
	if cr.Group == "postgresql.cnpg.io" || (cr.Group == "" && cr.Kind == "Cluster") {
		if svc.Name == cr.Name+"-rw" ||
			svc.Name == cr.Name+"-ro" ||
			svc.Name == cr.Name+"-r" ||
			strings.HasPrefix(svc.Name, cr.Name+"-pooler") {
			return true
		}
	}
	if cr.Group == "kafka.strimzi.io" || (cr.Group == "" && cr.Kind == "Kafka") {
		return strings.HasPrefix(svc.Name, cr.Name+"-kafka")
	}
	return false
}

func indexSnapshotServices(snap Snapshot) *snapshotServiceIndex {
	// Index Services by "ns/name", label-inverted index (O(W+S) matching), and record all
	// cluster namespaces so 2-label in-cluster DNS shortcuts are never mistaken for external domains.
	svcByKey := make(map[string]ServiceInput, len(snap.Services))
	svcByNSName := make(map[string]int, len(snap.Services))
	svcsByNSLabel := make(map[string][]int)
	clusterNS := make(map[string]bool)
	for i, svc := range snap.Services {
		key := svc.Namespace + "/" + svc.Name
		svcByKey[key] = svc
		svcByNSName[key] = i
		if svc.Namespace != "" {
			clusterNS[svc.Namespace] = true
		}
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

	// Collect declared entry hosts so app self-URLs are never misclassified as external dependencies.
	// Skip bare "*" catch-all hosts so they never shadow external dependencies.
	selfHosts := make(map[string]bool)
	for _, entry := range snap.Entries {
		for _, h := range entry.Hosts {
			h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
			if h != "" && h != "*" {
				selfHosts[h] = true
			}
		}
	}

	// Match Operator CRs to their generated Services.
	crServices := make(map[int][]string, len(snap.OperatorCRs))
	for i, cr := range snap.OperatorCRs {
		// Knative Brokers are resolved strictly via Trigger/SinkBinding Broker refs,
		// never by claiming unrelated core Services sharing the Broker name (e.g. "default").
		if cr.Kind == "Broker" && cr.Group == "eventing.knative.dev" {
			continue
		}
		assocSvcSet := make(map[string]bool, len(cr.AssociatedServices)+len(cr.AssociatedNames))
		for _, assoc := range cr.AssociatedServices {
			assocSvcSet[assoc] = true
		}
		for _, assoc := range cr.AssociatedNames {
			assocSvcSet[assoc] = true
		}
		for _, svc := range snap.Services {
			if operatorCRMatchesService(cr, svc, assocSvcSet) {
				crServices[i] = append(crServices[i], svc.Namespace+"/"+svc.Name)
			}
		}
	}

	// Determine which workloads are selected by which Services (including strategy ExplicitServices).
	workloadServices := make(map[string][]ServiceInput)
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

	// Resolve ExternalName Services, including bounded internal *.svc(.cluster.local)
	// alias chains (max depth 4, cycle-safe, scope-respecting).
	externalNameAliasTarget := make(map[string]string)
	externalNameResolvedHost := make(map[string]string)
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
				externalNameAliasTarget[startKey] = aliasKey
				break
			}
			if isValidExplicitExternalName(targetHost) {
				externalNameResolvedHost[startKey] = strings.ToLower(targetHost)
			}
			break
		}
	}

	return &snapshotServiceIndex{
		svcByKey:                 svcByKey,
		svcByNSName:              svcByNSName,
		svcsByNSLabel:            svcsByNSLabel,
		clusterNS:                clusterNS,
		selfHosts:                selfHosts,
		workloadServices:         workloadServices,
		crServices:               crServices,
		externalNameAliasTarget:  externalNameAliasTarget,
		externalNameResolvedHost: externalNameResolvedHost,
	}
}

// Build runs the multi-stage heuristic pipeline on a cluster Snapshot and returns
// a semantic business-architecture Graph.
func Build(snap Snapshot) *Graph {
	return buildGraph(snap, indexSnapshotServices(snap))
}

func buildGraph(snap Snapshot, idx *snapshotServiceIndex) *Graph {
	now := time.Now().UTC()

	svcByKey := idx.svcByKey
	clusterNS := idx.clusterNS
	selfHosts := idx.selfHosts
	workloadServices := idx.workloadServices
	externalNameResolvedHost := idx.externalNameResolvedHost

	// Pre-scan live traffic to detect high fan-out scrapers (e.g. Prometheus / custom telemetry agents).
	scraperNSCount := computeScraperFanout(snap.Flows)

	// Stage 1: Collapse Operator CRs and versioned workloads behind the same Service.
	nodesByID := make(map[string]*Node)
	// workloadKindToNode ("ns/kind/name") -> nodeID (exact kind-qualified match)
	workloadKindToNode := make(map[string]string)
	// workloadToNode ("ns/name") -> nodeID (name-only fallback when unambiguous)
	workloadToNode := make(map[string]string)
	ambiguousWorkloadNames := make(map[string]bool)
	registerWorkload := func(ns, kind, name, nodeID string) {
		if ns == "" || name == "" || nodeID == "" {
			return
		}
		if kind != "" {
			workloadKindToNode[ns+"/"+strings.ToLower(kind)+"/"+name] = nodeID
		}
		nk := ns + "/" + name
		if prev, exists := workloadToNode[nk]; exists && prev != nodeID {
			ambiguousWorkloadNames[nk] = true
		} else {
			workloadToNode[nk] = nodeID
		}
	}
	// serviceKey ("ns/svcName") -> []nodeID
	serviceToNodes := make(map[string][]string)

	// 1a. Create Operator Data CR nodes (e.g., CNPG Cluster, Strimzi Kafka, ClickHouseInstallation)
	// and record which generated workloads/poolers collapse into them.
	collapsedWorkloadKeys := make(map[string]string) // "ns/wlName" -> operator nodeID
	crByGKN := make(map[string]string)               // "group/kind/ns/name" -> operator nodeID
	crHasObservedReplicas := make(map[string]bool)   // operator nodeIDs that already have observed ready/desired counts
	crByNodeID := make(map[string]OperatorCRInput, len(snap.OperatorCRs))
	explicitLayerNodes := make(map[string]bool)
	for i, cr := range snap.OperatorCRs {
		nodeID := fmt.Sprintf("cr/%s/%s/%s", cr.Namespace, cr.Kind, cr.Name)
		if nodesByID[nodeID] != nil && cr.Group != "" {
			nodeID = fmt.Sprintf("cr/%s/%s/%s/%s", cr.Group, cr.Namespace, cr.Kind, cr.Name)
		}
		layer := LayerData
		reason := fmt.Sprintf("Managed %s cluster (%s)", cr.Tech, cr.Kind)
		isKnativeBroker := cr.Kind == "Broker" && cr.Group == "eventing.knative.dev"
		if isKnativeBroker {
			reason = fmt.Sprintf("Knative Eventing Broker (%s)", cr.Name)
		}
		if explicitLayer, ok := explicitLayerAnnotation(cr.Annotations); ok {
			layer = explicitLayer
			reason = fmt.Sprintf("Declared via annotation radar.skyhook.io/layer=%s", explicitLayer)
			explicitLayerNodes[nodeID] = true
		} else if isPlatformNamespace(cr.Namespace) {
			layer = LayerPlatform
			reason = fmt.Sprintf("Runs in platform namespace %s", cr.Namespace)
		}
		crByNodeID[nodeID] = cr
		var badges []string
		if cr.Instances > 0 {
			badges = append(badges, fmt.Sprintf("%d inst", cr.Instances))
			crHasObservedReplicas[nodeID] = true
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
		crByGKN[cr.Group+"/"+cr.Kind+"/"+cr.Namespace+"/"+cr.Name] = nodeID
		if !isKnativeBroker {
			registerWorkload(cr.Namespace, cr.Kind, cr.Name, nodeID)
		}
		for _, assoc := range cr.AssociatedNames {
			collapsedWorkloadKeys[cr.Namespace+"/"+assoc] = nodeID
			registerWorkload(cr.Namespace, "", assoc, nodeID)
		}
		for _, svcKey := range idx.crServices[i] {
			serviceToNodes[svcKey] = appendUnique(serviceToNodes[svcKey], nodeID)
		}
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
		layer, tech, reason := classifyWorkload(rep, true, 0)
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
		worstStatus := "neutral"
		for _, m := range members {
			memberRefs = append(memberRefs, MemberRef{
				Group:     workloadGroupForKind(m.Kind),
				Kind:      m.Kind,
				Namespace: m.Namespace,
				Name:      m.Name,
				Status:    normalizeStatus(m.Status),
			})
			ready += m.ReadyReplicas
			desired += m.DesiredReplicas
			worstStatus = combineWorstStatus(worstStatus, normalizeStatus(m.Status))
			registerWorkload(m.Namespace, m.Kind, m.Name, nodeID)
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
		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            gk.install,
			Namespace:       gk.ns,
			Kind:            rep.Kind,
			Layer:           layer,
			Status:          worstStatus,
			Tech:            tech,
			Reason:          reason,
			ReadyReplicas:   ready,
			DesiredReplicas: desired,
			Members:         memberRefs,
			Badges:          []string{badge},
			Provenance: Provenance{
				ManagedBy: rep.ManagedBy,
				HelmChart: rep.HelmChart,
				Image:     primaryC.Image,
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
		scraperNS := 0
		for _, m := range members {
			if c := scraperNSCount[m.Namespace+"/"+m.Name]; c > scraperNS {
				scraperNS = c
			}
		}
		layer, tech, reason := classifyWorkload(rep, true, scraperNS)

		var memberRefs []MemberRef
		var versions []string
		ready, desired := 0, 0
		worstStatus := "neutral"
		for _, m := range members {
			ver := firstNonEmpty(m.PodLabels["version"], m.Labels["version"], trimVersionSuffix(m.Name, gk.app))
			if ver != "" {
				versions = append(versions, ver)
			}
			memberRefs = append(memberRefs, MemberRef{
				Group:     workloadGroupForKind(m.Kind),
				Kind:      m.Kind,
				Namespace: m.Namespace,
				Name:      m.Name,
				Variant:   ver,
				Status:    normalizeStatus(m.Status),
			})
			ready += m.ReadyReplicas
			desired += m.DesiredReplicas
			worstStatus = combineWorstStatus(worstStatus, normalizeStatus(m.Status))
			registerWorkload(m.Namespace, m.Kind, m.Name, nodeID)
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
		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            gk.app,
			Namespace:       gk.ns,
			Kind:            rep.Kind,
			Layer:           layer,
			Status:          worstStatus,
			Tech:            tech,
			Reason:          reason,
			ReadyReplicas:   ready,
			DesiredReplicas: desired,
			Members:         memberRefs,
			Badges:          badges,
			Provenance: Provenance{
				ManagedBy: rep.ManagedBy,
				HelmChart: rep.HelmChart,
				Image:     primaryC.Image,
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
		// Fold workloads owned by an operator CR (or associated CNPG pooler / Strimzi workload) into the CR node,
		// transferring all selector-matched Services so custom Services targeting owned StatefulSets stay wired.
		foldIntoCR := func(crNodeID string, rollupStatefulReplicas bool) bool {
			crNode := nodesByID[crNodeID]
			if crNode == nil {
				return false
			}
			crNode.Members = append(crNode.Members, MemberRef{
				Group:     workloadGroupForKind(w.Kind),
				Kind:      w.Kind,
				Namespace: w.Namespace,
				Name:      w.Name,
				Status:    normalizeStatus(w.Status),
			})
			if strings.Contains(strings.ToLower(w.Name), "pooler") {
				crNode.Badges = appendUnique(crNode.Badges, "PgBouncer")
			}
			registerWorkload(w.Namespace, w.Kind, w.Name, crNodeID)
			for _, svc := range workloadServices[wFullKey] {
				svcKey := svc.Namespace + "/" + svc.Name
				serviceToNodes[svcKey] = appendUnique(serviceToNodes[svcKey], crNodeID)
			}
			// Only roll up observed replicas from owned StatefulSets (not helper Deployments like
			// Strimzi entity-operator, RedisFailover sentinel rfs-*, or CNPG PgBouncer poolers).
			if rollupStatefulReplicas && !crHasObservedReplicas[crNodeID] && w.Kind == "StatefulSet" && w.DesiredReplicas > 0 {
				crNode.ReadyReplicas += w.ReadyReplicas
				crNode.DesiredReplicas += w.DesiredReplicas
			}
			nodeWorkloads[crNodeID] = append(nodeWorkloads[crNodeID], w)
			collapsedCount++
			return true
		}
		// 1. Check exact controller OwnerReference (group + kind + ns + name) FIRST.
		if w.OwnerKind != "" && w.OwnerName != "" {
			if crNodeID := crByGKN[w.OwnerGroup+"/"+w.OwnerKind+"/"+w.Namespace+"/"+w.OwnerName]; crNodeID != "" {
				if foldIntoCR(crNodeID, true) {
					continue
				}
			}
		}
		// 2. Fallback to operator AssociatedNames (CNPG Pooler / Strimzi) ONLY when the workload
		// is unowned or owned by the SAME API group as the destination CR (never cross-operator).
		if crNodeID, ok := collapsedWorkloadKeys[w.Namespace+"/"+w.Name]; ok {
			destGroup := ""
			if crNode := nodesByID[crNodeID]; crNode != nil && len(crNode.Members) > 0 {
				destGroup = crNode.Members[0].Group
			}
			ownerMatches := w.OwnerKind == "" || (destGroup != "" && w.OwnerGroup == destGroup)
			if ownerMatches && foldIntoCR(crNodeID, false) {
				continue
			}
		}

		svcs := workloadServices[wFullKey]
		exposed := len(svcs) > 0 || (snap.ServicesUnavailable && len(w.ExplicitServices) > 0)
		nodeID := fmt.Sprintf("wl/%s/%s/%s", w.Namespace, w.Kind, w.Name)
		layer, tech, reason := classifyWorkload(w, exposed, scraperNSCount[w.Namespace+"/"+w.Name])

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

		nodesByID[nodeID] = &Node{
			ID:              nodeID,
			Name:            w.Name,
			Namespace:       w.Namespace,
			Kind:            w.Kind,
			Layer:           layer,
			Status:          normalizeStatus(w.Status),
			Tech:            tech,
			Reason:          reason,
			ReadyReplicas:   w.ReadyReplicas,
			DesiredReplicas: w.DesiredReplicas,
			Badges:          badges,
			Members: []MemberRef{{
				Group:     workloadGroupForKind(w.Kind),
				Kind:      w.Kind,
				Namespace: w.Namespace,
				Name:      w.Name,
				Status:    normalizeStatus(w.Status),
			}},
			Provenance: Provenance{
				ManagedBy: w.ManagedBy,
				HelmChart: w.HelmChart,
				Image:     primaryC.Image,
			},
		}
		registerWorkload(w.Namespace, w.Kind, w.Name, nodeID)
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

	// Propagate platform classification to sibling workloads inside a "*-system"
	// namespace (kubebuilder operator convention) when that namespace already hosts
	// a platform controller (cluster-wide RBAC) or DaemonSet node agent, while
	// respecting explicit radar.skyhook.io/layer annotations and keeping business
	// "*-system" namespaces (e.g. payments-system) untouched.
	systemControllerNS := make(map[string]bool)
	for id, n := range nodesByID {
		if n.Layer != LayerPlatform || !strings.HasSuffix(strings.ToLower(n.Namespace), "-system") {
			continue
		}
		for _, w := range nodeWorkloads[id] {
			if w.HasClusterOperatorRBAC || w.Kind == "DaemonSet" {
				systemControllerNS[n.Namespace] = true
				break
			}
		}
	}
	if len(systemControllerNS) > 0 {
		for id, n := range nodesByID {
			if n.Layer == LayerPlatform || !systemControllerNS[n.Namespace] {
				continue
			}
			explicit := false
			for _, w := range nodeWorkloads[id] {
				if _, ok := explicitLayerAnnotation(w.Annotations); ok {
					explicit = true
					break
				}
			}
			if explicit {
				continue
			}
			n.Layer = LayerPlatform
			n.Reason = fmt.Sprintf("Runs in platform controller namespace %s", n.Namespace)
		}
	}

	// 1d. Create Entry nodes for Ingresses, Gateways, HTTPRoutes, LoadBalancer Services,
	// and index ExternalName Services BEFORE routes so route backends resolve cleanly.
	const maxObsEdgeEvidence = 4
	const maxStaticEdgeEvidence = 4
	const maxGraphEdges = 25000
	const maxServiceFanout = 32
	edgesCapped := false
	edgesMap := make(map[string]*edgeAcc, min(maxGraphEdges, len(snap.Workloads)*2+len(snap.Entries)))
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
			if len(edgesMap) >= maxGraphEdges {
				edgesCapped = true
				return
			}
			acc = &edgeAcc{
				edge: Edge{
					ID:       key,
					Source:   src,
					Target:   dst,
					Kind:     kind,
					Protocol: protocol,
					Port:     port,
				},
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
		// Evidence is capped at 8 items total, so slices.Contains avoids per-edge map allocations.
		if evidence != "" && !slices.Contains(acc.edge.Evidence, evidence) {
			isObsEv := obs != nil
			if isObsEv && acc.obsEvCount < maxObsEdgeEvidence {
				acc.obsEvCount++
				acc.edge.Evidence = append(acc.edge.Evidence, evidence)
			} else if !isObsEv && acc.staticEvCount < maxStaticEdgeEvidence {
				acc.staticEvCount++
				acc.edge.Evidence = append(acc.edge.Evidence, evidence)
			}
		}
		if obs != nil {
			acc.obsCount++
			if acc.edge.Observed == nil {
				cp := *obs
				acc.edge.Observed = &cp
			} else {
				acc.edge.Observed.Connections += obs.Connections
				acc.edge.Observed.RequestRate += obs.RequestRate
				acc.edge.Observed.ErrorRate += obs.ErrorRate
				if obs.LatencyP95Ms > acc.edge.Observed.LatencyP95Ms {
					acc.edge.Observed.LatencyP95Ms = obs.LatencyP95Ms
				}
				// Recompute health from merged RequestRate & ErrorRate totals so multi-flow
				// edges never inherit stale first-observation health, and stay unset when
				// no request-rate telemetry is available (L4 connections only).
				acc.edge.Observed.Health = observedFlowHealth(acc.edge.Observed.RequestRate, acc.edge.Observed.ErrorRate)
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

	// Wire ExternalName Services BEFORE Entry route resolution using precomputed alias/host resolution.
	for _, svc := range snap.Services {
		if svc.Type != "ExternalName" {
			continue
		}
		startKey := svc.Namespace + "/" + svc.Name
		if aliasKey := idx.externalNameAliasTarget[startKey]; aliasKey != "" {
			for _, tid := range serviceToNodes[aliasKey] {
				serviceToNodes[startKey] = appendUnique(serviceToNodes[startKey], tid)
			}
		} else if extHost := externalNameResolvedHost[startKey]; extHost != "" {
			extID := ensureExternalNode(extHost, firstPort(svc.Ports), fmt.Sprintf("Kubernetes ExternalName Service (%s/%s -> %s)", svc.Namespace, svc.Name, extHost))
			serviceToNodes[startKey] = appendUnique(serviceToNodes[startKey], extID)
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
		for _, rawH := range entry.Hosts {
			h := strings.ToLower(strings.TrimSpace(rawH))
			if h != "" && h != "*" {
				primaryHost = h
				label = primaryHost
				break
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
				if !entry.Rejected {
					if th := strings.ToLower(strings.TrimSpace(t.Host)); th != "" && th != "*" {
						selfHostTargets[th] = appendUnique(selfHostTargets[th], targetID)
					} else {
						for _, h := range entry.Hosts {
							hl := strings.ToLower(strings.TrimSpace(h))
							if hl != "" && hl != "*" {
								selfHostTargets[hl] = appendUnique(selfHostTargets[hl], targetID)
							}
						}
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
					lbStatus := "neutral"
					lbBadges := []string{"LoadBalancer"}
					lbReason := fmt.Sprintf("LoadBalancer Service (%s/%s)", svc.Namespace, svc.Name)
					if svc.ReadyEndpoints != nil {
						if *svc.ReadyEndpoints == 0 {
							lbStatus = "degraded"
							lbBadges = append(lbBadges, "0 ready")
							lbReason += " — 0 ready endpoints"
						} else {
							lbStatus = "healthy"
						}
					}
					nodesByID[entryID] = &Node{
						ID:        entryID,
						Name:      svc.Name,
						Namespace: svc.Namespace,
						Kind:      "Service",
						Layer:     LayerEntry,
						Status:    lbStatus,
						Tech:      "ingress",
						Reason:    lbReason,
						Badges:    lbBadges,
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
	lookupWorkloadNode := func(ns, wlKind, name string) string {
		if ns == "" || name == "" {
			return ""
		}
		if wlKind != "" {
			if nid, ok := workloadKindToNode[ns+"/"+strings.ToLower(wlKind)+"/"+name]; ok {
				return nid
			}
		}
		nk := ns + "/" + name
		if ambiguousWorkloadNames[nk] {
			return ""
		}
		return workloadToNode[nk]
	}
	resolveFlowEndpoint := func(kind, ns, name, workload, workloadKind, ip string, port int, isDest bool) string {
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
		// Prefer kind-qualified workload match, then unambiguous workload/name, then single-target Service.
		if workload != "" {
			if nid := lookupWorkloadNode(ns, workloadKind, workload); nid != "" {
				return nid
			}
			// Reject ambiguous kindless workload matches rather than falling through to a same-named Service
			// (explicit Service endpoints still resolve via serviceToNodes below).
			if kind != "Service" && workloadKind == "" && ambiguousWorkloadNames[ns+"/"+workload] {
				return ""
			}
		}
		if name != "" {
			if nid := lookupWorkloadNode(ns, workloadKind, name); nid != "" {
				return nid
			}
			if kind != "Service" && workloadKind == "" && ambiguousWorkloadNames[ns+"/"+name] {
				return ""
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
		srcID := resolveFlowEndpoint(f.SourceKind, f.SourceNamespace, f.SourceName, f.SourceWorkload, f.SourceWorkloadKind, f.SourceIP, f.Port, false)
		dstID := resolveFlowEndpoint(f.DestKind, f.DestNamespace, f.DestName, f.DestWorkload, f.DestWorkloadKind, f.DestIP, f.Port, true)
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
		health := observedFlowHealth(f.RequestRate, f.ErrorRate)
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
			RequestRate:  f.RequestRate,
			ErrorRate:    f.ErrorRate,
			LatencyP95Ms: f.LatencyP95Ms,
			Health:       health,
		})
		if acc := edgesMap[srcID+"->"+dstID]; acc != nil {
			// Only keep DirectionUnknown if every observed edge on this pair is unoriented.
			if acc.obsCount == 1 {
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
		if n.Layer == LayerData || (n.Layer == LayerPlatform && isDatastoreTech(n.Tech)) {
			dataNodesByNS[n.Namespace] = append(dataNodesByNS[n.Namespace], n)
		}
	}

	// Deterministic iteration order over nodeWorkloads so ensureExternalNode
	// reasons, bounded evidence, and content ETags remain stable across builds.
	sortedSrcIDs := make([]string, 0, len(nodeWorkloads))
	for srcID := range nodeWorkloads {
		sortedSrcIDs = append(sortedSrcIDs, srcID)
	}
	sort.Strings(sortedSrcIDs)

	for _, srcID := range sortedSrcIDs {
		workloads := nodeWorkloads[srcID]
		srcNode := nodesByID[srcID]
		if srcNode == nil {
			continue
		}
		for _, w := range workloads {
			// 3a. Parse explicit URLs, host:port, and host env vars -> in-cluster Services OR External APIs.
			candidates := extractHostCandidates(w, snap.ConfigMaps)
			for _, cand := range candidates {
				if svc, ok := resolveClusterServiceHost(cand.host, w.Namespace, svcByKey); ok {
					// Ignore cluster DNS resolver references (e.g. nginx `resolver kube-dns.kube-system.svc.cluster.local`),
					// matching observed-traffic DNS filtering.
					if svc.Namespace == "kube-system" && (svc.Name == "kube-dns" || svc.Name == "coredns") {
						continue
					}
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
					targets := serviceToNodes[svcKey]
					// Skip mounted ConfigMap references to a headless/umbrella Service that selects
					// the caller itself (e.g. Bitnami Redis master+replicas sharing a redis-scripts
					// ConfigMap that mentions redis-headless): a shared chart script is not directional
					// evidence that one peer calls another. Explicit env vars (e.g. REDIS_MASTER_HOST)
					// still resolve normally.
					if strings.HasPrefix(cand.envName, "ConfigMap ") && slices.Contains(targets, srcID) {
						continue
					}
					if extHost := externalNameResolvedHost[svcKey]; extHost != "" {
						ev += " -> " + extHost
					}
					if len(targets) <= maxServiceFanout {
						for _, dstID := range targets {
							addEdge(srcID, dstID, EdgeInferred, proto, firstNonZero(cand.port, firstPort(svc.Ports)), ev, nil)
						}
					}
					continue
				}
				// If the URL points to an in-cluster Ingress/HTTPRoute hostname of another service
				// (exact or single-label *.suffix wildcard), wire directly to that in-cluster target
				// instead of dropping or creating a fake External.
				candSignalsDep := envNameSignalsDependency(cand.envName) ||
					(cand.configKey != "" && envNameSignalsDependency(normalizeConfigKeyToEnvName(cand.configKey)))
				if targets := lookupSelfHostTargets(cand.host, selfHostTargets); len(targets) > 0 && len(targets) <= 3 && candSignalsDep {
					proto := protocolForPort(cand.port, cand.scheme)
					if proto == "" {
						proto = "HTTPS"
					}
					ev := fmt.Sprintf("Env %s -> Ingress %s", cand.envName, cand.host)
					if strings.HasPrefix(cand.envName, "ConfigMap ") {
						ev = fmt.Sprintf("Mounted %s -> Ingress %s", cand.envName, cand.host)
					}
					for _, dstID := range targets {
						if dstID != srcID {
							addEdge(srcID, dstID, EdgeInferred, proto, cand.port, ev, nil)
						}
					}
					continue
				}
				// External URL dependency:
				// - From env vars: dependency-named env vars with any valid non-schema external host
				// - From known URI annotations (e.g. KServe model storage URI): any valid external host
				// - From mounted ConfigMap structured key-value entries: custom domains when the config
				//   key itself passes envNameSignalsDependency (excluding schema/docs hosts)
				// - From unstructured mounted ConfigMaps or container command/args: only recognized
				//   external cloud/SaaS hosts (avoids license/comment/download URLs like github.com)
				isMountedCM := strings.HasPrefix(cand.envName, "ConfigMap ")
				isAnnotation := strings.HasPrefix(cand.envName, "Annotation ")
				isCmdOrArg := cand.envName == "arg" || cand.envName == "command"
				mountedKeyAllowsExternal := isMountedCM && cand.configKey != "" && envNameSignalsDependency(normalizeConfigKeyToEnvName(cand.configKey))
				allowExternal := isValidExternalHost(cand.host, selfHosts, clusterNS) &&
					((!isMountedCM && !isAnnotation && !isCmdOrArg && envNameSignalsDependency(cand.envName)) ||
						isAnnotation ||
						mountedKeyAllowsExternal ||
						((isMountedCM || isCmdOrArg) && isKnownExternalServiceHost(cand.host)))
				if srcNode.Layer != LayerPlatform && allowExternal {
					extID := ensureExternalNode(cand.host, cand.port, fmt.Sprintf("Referenced by %s (%s)", srcNode.Name, cand.envName))
					proto := protocolForPort(cand.port, cand.scheme)
					if proto == "" {
						proto = "HTTPS"
					}
					ev := fmt.Sprintf("Env %s -> %s", cand.envName, cand.host)
					if isMountedCM {
						if cand.configKey != "" {
							ev = fmt.Sprintf("Mounted %s (%s) -> %s", cand.envName, cand.configKey, cand.host)
						} else {
							ev = fmt.Sprintf("Mounted %s -> %s", cand.envName, cand.host)
						}
					} else if isAnnotation {
						ev = fmt.Sprintf("%s -> %s", cand.envName, cand.host)
					} else if cand.envName == "arg" {
						ev = fmt.Sprintf("Container arg -> %s", cand.host)
					} else if cand.envName == "command" {
						ev = fmt.Sprintf("Container command -> %s", cand.host)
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

			// 3a-ii. Cloud managed-resource env names (graph links) + SaaS credential env names (Inspector hints),
			// including ExternalSecret-declared key names mounted via envFrom secretRef (zero Secret values read).
			if srcNode.Layer != LayerPlatform {
				cloudLinks, hints := extractExternalEnvHints(w, snap.ConfigMaps, snap.ExternalSecretKeys)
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
			if len(nsData) == 0 || srcNode.Layer == LayerData || (srcNode.Layer == LayerPlatform && isDatastoreTech(srcNode.Tech)) {
				continue
			}
			for _, c := range w.Containers {
				if isInfraProxySidecar(c) {
					continue
				}
				// Check secret names (e.g. CNPG "<cluster>-app" secret or "<db-name>" secret).
				secretNames := make([]string, 0, len(c.EnvFromSecrets))
				for _, ef := range c.EnvFromSecrets {
					secretNames = append(secretNames, ef.Name)
				}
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
			// Do not split URLs on commas (passwords in userinfo may contain ',');
			// only split comma-separated broker/host lists when no scheme is present.
			rawAddrs := []string{kt.Address}
			if !strings.Contains(kt.Address, "://") {
				rawAddrs = strings.Split(kt.Address, ",")
			}
			for _, rawAddr := range rawAddrs {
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

	// Stage 3d: Knative Eventing relationships (Trigger: Broker -> subscriber; SinkBinding: workload -> Broker/Service).
	resolveEventRef := func(group, kind, ns, name string) []string {
		if ns == "" || name == "" {
			return nil
		}
		if len(snap.ScopedNamespaces) > 0 && !snap.ScopedNamespaces[ns] {
			return nil
		}
		if nid := crByGKN[group+"/"+kind+"/"+ns+"/"+name]; nid != "" {
			return []string{nid}
		}
		if nid := workloadByGKN[group+"/"+kind+"/"+ns+"/"+name]; nid != "" {
			return []string{nid}
		}
		// Core Services resolve strictly through their selector-matched Service mapping
		// (Knative Serving Services are rewritten to their active <rev>-private Services in the collector).
		if group == "" && kind == "Service" {
			if nids := serviceToNodes[ns+"/"+name]; len(nids) > 0 {
				return nids
			}
		}
		return nil
	}
	for _, kl := range snap.KnativeEventLinks {
		srcs := resolveEventRef(kl.SourceGroup, kl.SourceKind, kl.SourceNamespace, kl.SourceName)
		dsts := resolveEventRef(kl.TargetGroup, kl.TargetKind, kl.TargetNamespace, kl.TargetName)
		if len(srcs) == 0 || len(dsts) == 0 {
			continue
		}
		ev := fmt.Sprintf("Knative %s %s/%s", kl.Kind, kl.Namespace, kl.Name)
		for _, sid := range srcs {
			sn := nodesByID[sid]
			if sn == nil || sn.Layer == LayerPlatform {
				continue
			}
			for _, did := range dsts {
				dn := nodesByID[did]
				if dn == nil || dn.Layer == LayerPlatform || sid == did {
					continue
				}
				addEdge(sid, did, EdgeConfig, "CloudEvents", 0, ev, nil)
			}
		}
	}

	// Mark any node whose constituent workloads declare a valid radar.skyhook.io/layer
	// so traffic refinement and leaf-platform propagation never override an explicit declaration.
	for id, wls := range nodeWorkloads {
		if hasExplicitLayerDeclaration(wls) {
			explicitLayerNodes[id] = true
		}
	}

	// Stage 3.5: Refine layers using live network traffic (observed-port datastores,
	// outbound-only workers with metrics Services, inbound-serving promotion, edge-entry).
	refineLayersFromTraffic(nodesByID, edgesMap, explicitLayerNodes)

	// Stage 4: Coroot-style Leaf Category Propagation.
	// If a Data or External node has >=1 inbound edge, 0 outbound edges, and ALL callers
	// are Platform (e.g. argocd-redis, grafana-postgres), fold it into Platform too!
	propagateLeafPlatform(nodesByID, edgesMap, explicitLayerNodes)

	// Stage 5: Transitive Edge Contraction across hidden Platform intermediaries (Datadog pattern).
	// If visible A -> platform X -> visible B (up to 2 platform hops), emit a contracted edge A -> B (via X).
	contractPlatformBridges(nodesByID, edgesMap)

	// Stage 5.5: Detect high fan-in Shared Backbones (e.g. auth-service, kafka, shared-redis)
	// before domain splitting so they don't collapse unrelated subsystems together.
	detectSharedBackbones(nodesByID, edgesMap)

	// Stage 6: Business Domain Grouping (explicit -> part-of -> GitOps/Helm -> multi-ns prefix -> namespace),
	// followed by modularity-gated dependency community splitting on large flat namespaces.
	domains := assignDomains(nodesByID, nodeWorkloads, crByNodeID, edgesMap)
	domains = splitFlatNamespacesByTraffic(domains, nodesByID, edgesMap)
	domainEdges := buildDomainEdges(domains, nodesByID, edgesMap)

	// Stage 7: Assemble deterministic sorted output + Stats.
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
		CollapsedCount: collapsedCount,
		DomainCount:    len(domains),
	}
	for _, acc := range edgesMap {
		sort.Strings(acc.edge.Evidence)
		// Preserve traversal hop order in acc.edge.Via (never alphabetize hops).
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

	partialReasons := append([]string(nil), snap.PartialReasons...)
	if edgesCapped {
		partialReasons = append(partialReasons, fmt.Sprintf("Dependency edges reached the %d-edge safety cap — some inferred links were omitted", maxGraphEdges))
	}

	return &Graph{
		Nodes:         nodes,
		Edges:         edges,
		Domains:       domains,
		DomainEdges:   domainEdges,
		TrafficSource: snap.TrafficSource,
		TrafficActive: snap.TrafficSource != "" && len(snap.Flows) > 0,
		Coverage: &GraphCoverage{
			ServicesComplete:  !snap.ServicesUnavailable,
			WorkloadsComplete: !snap.WorkloadsUnavailable,
			TrafficStatus:     trafficStatus,
			PartialReasons:    partialReasons,
		},
		Stats:       stats,
		GeneratedAt: now,
	}
}

// ============================ HELPERS ============================

func selectorMatches(selector, labels map[string]string) bool {
	if len(selector) == 0 || len(labels) == 0 {
		return false
	}
	for k, v := range selector {
		actual, ok := labels[k]
		if !ok || actual != v {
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

// observedFlowHealth maps observed request/error rates (errors per second / requests per second)
// to "ok" (<=1%), "warning" (>1..5%), or "error" (>5%), returning "" when RequestRate <= 0
// (L4 connection telemetry without L7 request-rate denominator).
func observedFlowHealth(requestRate, errorRate float64) string {
	if requestRate <= 0 {
		return ""
	}
	if errorRate > 0 {
		ratio := errorRate / requestRate
		if ratio > 0.05 {
			return "error"
		}
		if ratio > 0.01 {
			return "warning"
		}
	}
	return "ok"
}
