package tree

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// isEnrichNotFound treats both miss shapes as "resource absent": typed-cache
// reads return apierrors NotFound, dynamic informer reads return the plain
// k8score sentinel. Absence is a normal state for tree enrichment — Missing
// resources and hub-spoke apps whose workloads live on a remote cluster —
// so neither deserves a log line.
func isEnrichNotFound(err error) bool {
	return apierrors.IsNotFound(err) || errors.Is(err, k8score.ErrResourceNotFound)
}

// enrichConcurrency bounds the parallel live-object enrichment fan-out per
// build. Most lookups are informer-cache hits (microseconds); the bound
// exists for the slow minority — first-touch informer warmup for CRD kinds
// and the CustomResourceDefinition/APIService direct-GET bypass — so a large
// app can't open unbounded apiserver connections.
const enrichConcurrency = 8

// ErrUnknownKindMatcher lets the builder classify provider errors without
// importing internal packages: hosts inject the sentinel their DynamicGetter
// returns for kinds missing from API discovery. Nil means no classification
// (every error is treated as ordinary).
type ErrUnknownKindMatcher func(error) bool

// DynamicGetter is the small dynamic-cache surface needed by the tree builder.
type DynamicGetter interface {
	GetDynamicWithGroup(ctx context.Context, kind string, namespace string, name string, group string) (*unstructured.Unstructured, error)
}

// VerifiedDynamicGetter opts a host into confirmed-absence enrichment.
// NotFound must come from an authoritative API read, never an incomplete cache.
// Other errors and nil objects do not establish absence. Root reads still use
// DynamicGetter, preserving the host's existing root lookup behavior.
type VerifiedDynamicGetter interface {
	GetDynamicWithGroupVerified(ctx context.Context, kind, namespace, name, group string) (*unstructured.Unstructured, error)
}

// Builder constructs GitOps ownership trees from recorded inventory and cached ownership.
type Builder struct {
	dynamic           DynamicGetter
	ownership         ownership.ReadSession
	topo              *topology.Topology
	allowedNamespaces []string
	isUnknownKind     ErrUnknownKindMatcher
	canRead           func(ResourceRef) bool
}

func NewBuilder(dynamic DynamicGetter, topo *topology.Topology) *Builder {
	return &Builder{dynamic: dynamic, topo: topo}
}

// WithOwnership supplies the required session for private descendant traversal.
// Build scopes it to WithAllowedNamespaces and applies WithReadCheck before
// emitting nodes. This keeps readable descendants of hidden intermediate owners.
// The session must belong to the same connection as dynamic and topo.
func (b *Builder) WithOwnership(session ownership.ReadSession) *Builder {
	b.ownership = session
	return b
}

// WithAllowedNamespaces limits enrichment and private descendant traversal.
// nil means all namespaces; an empty slice means none.
func (b *Builder) WithAllowedNamespaces(namespaces []string) *Builder {
	b.allowedNamespaces = namespaces
	return b
}

// WithReadCheck gates enrichment and emitted nodes by the host's resource-kind
// policy. The callback runs serially, before prefetch workers read the cache.
func (b *Builder) WithReadCheck(check func(ResourceRef) bool) *Builder {
	b.canRead = check
	return b
}

func (b *Builder) canEmit(ref ResourceRef) bool {
	return b.canRead == nil || b.canRead(ref)
}

// WithUnknownKindMatcher wires the host's unknown-kind sentinel classifier
// (typically errors.Is against the dynamic cache's ErrUnknownDynamicKind).
// When set, refs whose kind is missing from API discovery are fetched once
// per kind instead of once per resource, logged once per kind per process,
// and surfaced as a single response warning.
func (b *Builder) WithUnknownKindMatcher(m ErrUnknownKindMatcher) *Builder {
	b.isUnknownKind = m
	return b
}

// Build constructs the GitOps resource tree for the named root. Returns the
// live root object alongside the tree so callers (e.g. the insights handler)
// can derive additional views without re-fetching from the cache.
func (b *Builder) Build(ctx context.Context, kind, namespace, name, group string) (*ResourceTree, *unstructured.Unstructured, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if b.ownership == nil {
		return nil, nil, fmt.Errorf("ownership session not available")
	}
	if b.dynamic == nil {
		return nil, nil, fmt.Errorf("dynamic resource cache not available")
	}
	root, err := b.dynamic.GetDynamicWithGroup(ctx, kind, namespace, name, group)
	if err != nil {
		return nil, nil, err
	}
	if root.GetKind() == "" {
		root.SetKind(kind)
	}

	tool, err := detectTool(root, group)
	if err != nil {
		return nil, nil, err
	}
	managed := managedResources(root, tool)
	// An Argo Application deploying to another cluster, or a Flux object with
	// spec.kubeConfig, declares resources that live THERE. Matching them
	// against this cluster's topology or cache would attribute an unrelated
	// same-named local object's health, labels and ownership to them — so for
	// a remote destination the declared nodes carry only what the CR says
	// (sync, persisted health) and nothing local is read for them. Hub-side
	// hosts merge the destination cluster's own tree on top (mergeGitOpsTrees).
	remote := (tool == ToolArgoCD && strings.EqualFold(root.GetKind(), "Application") && (!gitops.IsInClusterDestination(root) || gitops.ArgoAppliesElsewhere(root))) ||
		(tool == ToolFluxCD && !gitops.FluxTargetsLocalCluster(root))
	// The local catalog doesn't describe a remote cluster; built-in scope
	// holds everywhere.
	if tool == ToolFluxCD && remote {
		alignManagedScope(managed, nil)
	} else if tool == ToolFluxCD {
		alignManagedScope(managed, b.ownership.Catalog())
	}
	// Without recorded Helm inventory, recover roots from topology labels.
	// A remote release's objects aren't in local topology, so a local match is
	// someone else's.
	recordedInventory := gitops.FluxMembersReadable(root)
	helmProjection := !recordedInventory && tool == ToolFluxCD && strings.EqualFold(root.GetKind(), "HelmRelease") && len(managed) == 0 && !remote
	if helmProjection {
		managed = fluxHelmReleaseManaged(root, b.topoNodes())
	}
	status := rootStatus(root, tool)
	rootRef := ResourceRef{
		Group:     apiGroup(root),
		Kind:      root.GetKind(),
		Namespace: root.GetNamespace(),
		Name:      root.GetName(),
		UID:       string(root.GetUID()),
	}
	rootNode := Node{
		ID:             nodeID(rootRef),
		Ref:            rootRef,
		Role:           RoleRoot,
		Tool:           tool,
		Sync:           status.Sync,
		Health:         status.Health,
		TopologyStatus: healthToTopology(status.Health),
		Data:           map[string]any{"namespace": rootRef.Namespace, "group": rootRef.Group},
	}
	rootNode = enrichNodeFromObject(rootNode, root)

	nodes := map[string]Node{rootNode.ID: rootNode}
	edges := map[string]Edge{}
	declaredIDs := map[string]bool{}
	var traversalRoots []ResourceRef
	omittedByReadCheck := false
	omittedDependencies := false

	topoByRef := map[string]topology.Node{}
	topoByID := map[string]topology.Node{}
	// A display PodGroup stands in for Pods that ownership finds one by one:
	// a generated Pod shows as its group, as in topology. The group's own edge
	// is not a resource relation, and a declared Pod keeps its own identity.
	podGroups := map[string]topology.Node{}
	for _, n := range b.topoNodes() {
		if pods, ok := n.Data["pods"].([]map[string]any); ok && n.Kind == topology.KindPodGroup {
			for _, pod := range pods {
				name, _ := pod["name"].(string)
				namespace, _ := pod["namespace"].(string)
				podGroups[refKey(ResourceRef{Kind: "Pod", Namespace: namespace, Name: name})] = n
			}
			continue
		}
		ref := refFromTopologyNode(n)
		topoByRef[refKey(ref)] = n
		if tuples, ok := topology.CalicoPolicyRBACTuples(&n); ok {
			for _, tuple := range tuples {
				served := ref
				served.Group = tuple.Group
				topoByRef[refKey(served)] = n
			}
		}
		topoByID[n.ID] = n
	}
	if liveRoot, ok := findTopoNode(topoByRef, rootRef); ok {
		// The root's own object outranks topology's summary of it (topology
		// records a HelmRelease revision of 0 when the v2 API omits it).
		nodes[rootNode.ID] = enrichNodeFromObject(mergeData(rootNode, liveRoot.Data), root)
	}

	var fluxRelated []relatedResource
	if tool == ToolFluxCD {
		for _, related := range fluxRelatedResources(root) {
			if b.canEmit(related.Ref) {
				fluxRelated = append(fluxRelated, related)
			} else {
				omittedDependencies = true
			}
		}
	}
	enrichRefs := make([]ResourceRef, 0, len(managed)+len(fluxRelated))
	if !remote {
		for _, res := range managed {
			enrichRefs = append(enrichRefs, res.Ref)
		}
	}
	for _, res := range fluxRelated {
		enrichRefs = append(enrichRefs, res.Ref)
	}
	objects, unknownKinds, missing := b.prefetchObjects(ctx, enrichRefs)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if helmProjection {
		// Topology carries labels, not annotations or owner references. The
		// live object rules out a label match that is a Helm hook or that a
		// controller generated: the latter shows under its controller, if the
		// tree reaches it, rather than as a member beside it.
		managed = slices.DeleteFunc(managed, func(res managedResource) bool {
			obj := objects[refKey(res.Ref)]
			if obj == nil {
				return false
			}
			release, member := gitops.FluxHelmLabelledRelease(obj)
			return !member || release != identity(rootRef)
		})
	}
	// Follow the source chain upstream from what the root references: a
	// HelmChart to its source, an ExternalArtifact to its ArtifactGenerator,
	// a generator to its sources. Only objects already reached are followed,
	// so a generator's other artifacts never join a release's tree, and the
	// walk stops after a few levels whatever the objects say.
	seenUpstream := map[string]bool{}
	frontier := fluxRelated
	for level := 0; level < gitops.MaxFluxSourceLevels && len(frontier) > 0; level++ {
		var next []relatedResource
		var refs []ResourceRef
		// A generator can list one source under several aliases; keep them all
		// on the one node.
		position := map[string]int{}
		for _, related := range frontier {
			if !gitops.IsUpstreamFluxSource(related.Ref.Group, related.Ref.Kind) || seenUpstream[refKey(related.Ref)] {
				continue
			}
			seenUpstream[refKey(related.Ref)] = true
			obj := objects[refKey(related.Ref)]
			if obj == nil {
				continue
			}
			for _, source := range gitops.FluxSourceReferences(obj) {
				ref := ResourceRef{Group: source.Group, Kind: source.Kind, Namespace: source.Namespace, Name: source.Name}
				if !b.canEmit(ref) {
					omittedDependencies = true
					continue
				}
				key := refKey(related.Ref) + "\x00" + refKey(ref)
				if i, seen := position[key]; seen {
					if source.Alias != "" {
						if prior, _ := next[i].Data["alias"].(string); prior != "" {
							next[i].Data["alias"] = prior + ", " + source.Alias
						} else {
							next[i].Data["alias"] = source.Alias
						}
					}
					continue
				}
				data := map[string]any{"relationship": source.Role}
				if source.Alias != "" {
					data["alias"] = source.Alias
				}
				position[key] = len(next)
				next = append(next, relatedResource{Parent: related.Ref, Ref: ref, Type: EdgeSource, Data: data})
				refs = append(refs, ref)
			}
		}
		if len(refs) == 0 {
			break
		}
		fetched, unavailable, _ := b.prefetchObjects(ctx, refs)
		for key, object := range fetched {
			objects[key] = object
		}
		unknownKinds = append(unknownKinds, unavailable...)
		fluxRelated = append(fluxRelated, next...)
		frontier = next
	}
	// The walk stopped at its bound with sources still naming further
	// sources: mark where the chain is cut so the tree never looks complete.
	var chainCut []ResourceRef
	for _, related := range frontier {
		key := refKey(related.Ref)
		if !gitops.IsUpstreamFluxSource(related.Ref.Group, related.Ref.Kind) || seenUpstream[key] || objects[key] == nil {
			continue
		}
		if len(gitops.FluxSourceReferences(objects[key])) == 0 {
			continue
		}
		related.Data["chainContinues"] = true
		chainCut = append(chainCut, related.Ref)
	}

	view := ownership.NewView(b.ownership, traversalScope{namespaces: b.allowedNamespaces})
	view.Seed(ownership.Observe(identity(rootRef), root))
	for _, obj := range objects {
		if obj == nil {
			continue
		}
		view.Seed(ownership.Observe(resourceid.NewRef(apiGroup(obj), obj.GetKind(), obj.GetNamespace(), obj.GetName()), obj))
	}
	for _, res := range managed {
		id := nodeID(res.Ref)
		if !remote {
			traversalRoots = append(traversalRoots, res.Ref)
		}
		if !remote && !b.canEmit(res.Ref) {
			omittedByReadCheck = true
			continue
		}
		declaredIDs[id] = true
		if remote {
			node := mergeData(syntheticNode(res.Ref, RoleDeclared, tool, res.Sync, res.Health, res.HealthSource), res.Data)
			node.Remote = true
			nodes[id] = node
			continue
		}
		obj := objects[refKey(res.Ref)]
		sync, health, source := res.Sync, res.Health, res.HealthSource
		ownStatus := false
		// A Flux inventory entry carries no health. When it is itself a Flux
		// Kustomization or HelmRelease, its own conditions and spec.suspend
		// are the verdict, as on its own page; Radar's topology estimate
		// would read a suspended release as Healthy.
		if childTool, _ := classifyGitOpsKind(obj); tool == ToolFluxCD && childTool == string(ToolFluxCD) {
			s := rootStatus(obj, ToolFluxCD)
			sync, health, source = s.Sync, s.Health, HealthSourceController
		} else if health == "" {
			// Argo CD records no health for a child Application (nor, from
			// 3.0, for anything). A nested GitOps object's own verdict beats
			// Radar's estimate, which can't tell Suspended apart. Sync stays
			// the parent's: it compares this object with the parent's manifests.
			if own := ownHealth(obj); own != "" {
				health, source, ownStatus = own, HealthSourceController, true
			}
		}
		if live, ok := findTopoNode(topoByRef, res.Ref); ok {
			nodes[id] = mergeData(enrichNodeFromObject(nodeFromTopology(live, res.Ref, RoleDeclared, tool, sync, health, source), obj), res.Data)
		} else {
			nodes[id] = mergeData(enrichNodeFromObject(syntheticNode(res.Ref, RoleDeclared, tool, sync, health, source), obj), res.Data)
		}
		if ownStatus {
			node := nodes[id]
			node.OwnStatus = true
			nodes[id] = node
		}
		if tool == ToolArgoCD && missing[refKey(res.Ref)] {
			node := nodes[id]
			node.Missing = true
			nodes[id] = node
		}
	}

	if tool == ToolFluxCD {
		for _, res := range fluxRelated {
			id := nodeID(res.Ref)
			if id == rootNode.ID {
				continue
			}
			if node, exists := nodes[id]; exists && node.Remote {
				nodes[id] = mergeData(node, res.Data)
				continue
			}
			obj := objects[refKey(res.Ref)]
			// Derive sync/health from the related CR's own Ready/Reconciling/
			// Stalled conditions. Without this, source CRs render with empty
			// Health and the frontend falls back to the generic topology
			// builder — which derives Healthy for GitRepository but Unknown
			// for HelmRepository, producing inconsistent badges. Computing
			// from conditions here makes every Flux CR with Ready=True
			// render Healthy uniformly.
			// One source can feed several generators under different aliases.
			priorAlias, _ := nodes[id].Data["alias"].(string)
			// A ResourceSet can depend on any kind, whose state Flux conditions
			// don't describe: that one keeps Radar's own estimate.
			sync, health, source := "", "", HealthSource("")
			hasFluxStatus := obj != nil && (strings.HasSuffix(apiGroup(obj), ".fluxcd.io") || apiGroup(obj) == gitops.FluxOperatorGroup)
			if hasFluxStatus {
				s := rootStatus(obj, ToolFluxCD)
				sync, health, source = s.Sync, s.Health, HealthSourceController
			}
			if live, ok := findTopoNode(topoByRef, res.Ref); ok {
				nodes[id] = mergeData(enrichNodeFromObject(nodeFromTopology(live, res.Ref, RoleDeclared, tool, sync, health, source), obj), res.Data)
			} else if _, exists := nodes[id]; !exists {
				nodes[id] = mergeData(enrichNodeFromObject(syntheticNode(res.Ref, RoleDeclared, tool, sync, health, source), obj), res.Data)
			} else {
				node := nodes[id]
				if hasFluxStatus {
					node.Sync, node.Health = sync, health
					node.HealthSource = healthSourceFor(health, HealthSourceController)
					node.TopologyStatus = healthToTopology(health)
				}
				nodes[id] = mergeData(enrichNodeFromObject(node, obj), res.Data)
			}
			if priorAlias != "" {
				node := nodes[id]
				next, _ := node.Data["alias"].(string)
				node.Data["alias"] = mergeAliases(priorAlias, next)
				nodes[id] = node
			}
			node := nodes[id]
			node.Dependency = !declaredIDs[id]
			nodes[id] = node
			parentID := rootNode.ID
			if res.Parent.Name != "" {
				parentID = nodeID(res.Parent)
			}
			// Inventory ownership and source declarations may overlap (bootstrap).
			// Preserve the authoritative ownership edge instead of overwriting it.
			if !remote && declaredIDs[id] {
				continue
			}
			edges[edgeKey(parentID, id)] = Edge{Source: parentID, Target: id, Type: res.Type}
		}
	}

	var generatedWarnings []string
	if !remote {
		if len(traversalRoots) == 0 {
			traversalRoots = append(traversalRoots, rootRef)
		}
		generatedWarnings, omittedByReadCheck = b.addGenerated(ctx, view, traversalRoots, identity(rootRef).GroupKind() == ownership.FluxResourceSet, nodes, edges, tool, topoByRef, topoByID, podGroups, omittedByReadCheck)
	}

	hasParent := map[string]bool{}
	for _, e := range edges {
		hasParent[e.Target] = true
	}
	for id := range declaredIDs {
		if id == rootNode.ID || hasParent[id] {
			continue
		}
		edges[edgeKey(rootNode.ID, id)] = Edge{Source: rootNode.ID, Target: id, Type: EdgeOwns}
	}

	nodeList, edgeList := materialize(nodes, edges)

	summary := Summarize(nodeList)
	// Use the merged-in-the-nodes-map version of root so callers reading
	// tree.Root see the same enriched data (live status, topology metadata)
	// that any consumer iterating tree.Nodes would see. Without this, the
	// initial rootNode struct goes back unchanged while nodes[rootNode.ID]
	// has been mergeData'd with topology — two different views of the same
	// node, divergent silently.
	mergedRoot := rootNode
	if r, ok := nodes[rootNode.ID]; ok {
		mergedRoot = r
	}
	warnings := generatedWarnings
	if tool == ToolArgoCD && gitops.IsInClusterDestination(root) && gitops.ArgoAppliesElsewhere(root) {
		warnings = append(warnings, "The Application targets this cluster, but its recorded resource list does not yet confirm that destination. Radar will check local resources after Argo CD compares it here.")
	}
	if helmProjection && b.limitedHelmProjection() && !slices.Contains(warnings, limitedHelmProjectionWarning) {
		warnings = append(warnings, limitedHelmProjectionWarning)
	}
	if omittedDependencies || omittedByReadCheck {
		warnings = append(warnings, "Some managed resources are hidden by RBAC.")
	}
	if len(chainCut) > 0 {
		warnings = append(warnings, fluxChainCutWarning(chainCut))
	}
	if w := unknownKindsWarning(unknownKinds); w != "" {
		warnings = append(append([]string{}, warnings...), w)
	}
	out := &ResourceTree{
		Root:     mergedRoot,
		Nodes:    nodeList,
		Edges:    edgeList,
		Warnings: warnings,
		Summary:  summary,
	}
	out.RemoteDestination = remote
	if tool == ToolArgoCD && strings.EqualFold(root.GetKind(), "Application") {
		out.HealthMode = argoHealthMode(root)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := b.ownership.ValidateCaches(); err != nil {
		return nil, nil, err
	}
	return out, root, nil
}

// unknownKindLog dedupes the "kind unavailable in discovery" log line
// process-wide: the GitOps detail page rebuilds the tree on every poll tick,
// so per-build logging still floods at 30 lines/min per absent kind. The
// response Warning (per build) is the user-facing signal; the log is for
// operators. Reset on kubeconfig context switch — a kind absent in one
// cluster may be absent in the next for a different reason, and that is
// worth one fresh line.
var unknownKindLog = struct {
	mu   sync.Mutex
	seen map[string]struct{}
}{seen: map[string]struct{}{}}

func logUnknownKindOnce(kind, group string) {
	key := kind + "|" + group
	unknownKindLog.mu.Lock()
	defer unknownKindLog.mu.Unlock()
	if _, ok := unknownKindLog.seen[key]; ok {
		return
	}
	unknownKindLog.seen[key] = struct{}{}
	log.Printf("[gitops/tree] kind %s (group %q) is unavailable in this cluster's API discovery; skipping live enrichment for its resources", kind, group)
}

// ResetUnknownKindLogDedup clears the process-wide unknown-kind log dedup.
// Hosts call it when the connected cluster changes.
func ResetUnknownKindLogDedup() {
	unknownKindLog.mu.Lock()
	defer unknownKindLog.mu.Unlock()
	unknownKindLog.seen = map[string]struct{}{}
}

// prefetchObjects resolves the live object for every enrichable ref with
// bounded parallelism, returning them keyed by refKey. Kinds the matcher
// classifies as unknown-to-discovery are negative-cached (best-effort — see
// the worker loop) so an absent CRD skips the bulk of its refs instead of
// paying one lookup per resource, and are returned (sorted) for the
// caller's response warning.
//
// Enrichment stays best-effort: per-ref failures nil out that ref's entry
// exactly like the serial loop did. Determinism of the final tree is owned
// by materialize's sort, so fetch-completion order is irrelevant.
// The final map contains only confirmed NotFound results, not failed or skipped reads.
func (b *Builder) prefetchObjects(ctx context.Context, refs []ResourceRef) (map[string]*unstructured.Unstructured, []string, map[string]bool) {
	targets := make([]ResourceRef, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if ref.Name == "" || !b.canEmit(ref) || !b.canEnrich(ref) {
			continue
		}
		key := refKey(ref)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, ref)
	}
	if len(targets) == 0 {
		return map[string]*unstructured.Unstructured{}, nil, nil
	}

	var (
		mu           sync.Mutex
		objects      = make(map[string]*unstructured.Unstructured, len(targets))
		unknownKinds = map[string]struct{}{}
		missing      = map[string]bool{}
	)
	kindKey := func(ref ResourceRef) string { return ref.Kind + "|" + ref.Group }

	// Fixed worker pool, not goroutine-per-ref: a 10k-resource app must cost
	// enrichConcurrency goroutines, not 10k queued behind a semaphore.
	workers := enrichConcurrency
	if len(targets) < workers {
		workers = len(targets)
	}
	work := make(chan ResourceRef)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range work {
				mu.Lock()
				_, skip := unknownKinds[kindKey(ref)]
				mu.Unlock()
				if skip {
					continue
				}

				getter := b.dynamic.GetDynamicWithGroup
				verified, confirmsAbsence := b.dynamic.(VerifiedDynamicGetter)
				if confirmsAbsence {
					getter = verified.GetDynamicWithGroupVerified
				}
				obj, err := getter(ctx, ref.Kind, ref.Namespace, ref.Name, ref.Group)
				if err != nil {
					if b.isUnknownKind != nil && b.isUnknownKind(err) {
						// Best-effort collapse: in-flight workers on the same
						// kind may still complete their lookup, but an
						// unknown-kind miss is a local discovery-map lookup —
						// no API round-trip — so the cache's job is skipping
						// the remaining queue and deduping the log, not
						// enforcing exactly-once.
						mu.Lock()
						unknownKinds[kindKey(ref)] = struct{}{}
						mu.Unlock()
						logUnknownKindOnce(ref.Kind, ref.Group)
					} else if isEnrichNotFound(err) {
						if !confirmsAbsence {
							continue
						}
						mu.Lock()
						missing[refKey(ref)] = true
						mu.Unlock()
					} else {
						log.Printf("[gitops/tree] enrich %s/%s %s/%s failed: %v", ref.Group, ref.Kind, ref.Namespace, ref.Name, err)
					}
					continue
				}
				mu.Lock()
				objects[refKey(ref)] = obj
				mu.Unlock()
			}
		}()
	}
	for _, ref := range targets {
		work <- ref
	}
	close(work)
	wg.Wait()

	if len(unknownKinds) == 0 {
		return objects, nil, missing
	}
	labels := make([]string, 0, len(unknownKinds))
	for k := range unknownKinds {
		parts := strings.SplitN(k, "|", 2)
		label := parts[0]
		if len(parts) == 2 && parts[1] != "" {
			label = parts[0] + " (" + parts[1] + ")"
		}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return objects, labels, missing
}

// unknownKindsWarning renders the response warning for kinds that are absent
// from the cluster's API discovery. Deliberately says "unavailable" rather
// than "not installed": incomplete discovery, RBAC-limited discovery, and a
// remote-cluster Argo destination all produce the same miss.
func unknownKindsWarning(kinds []string) string {
	if len(kinds) == 0 {
		return ""
	}
	noun := "kind is"
	if len(kinds) > 1 {
		noun = "kinds are"
	}
	return fmt.Sprintf("%d resource %s unavailable in this cluster's API discovery (%s); those nodes reflect controller status only.", len(kinds), noun, strings.Join(kinds, ", "))
}

func (b *Builder) canEnrich(ref ResourceRef) bool {
	if b.allowedNamespaces == nil {
		return true
	}
	if ref.Namespace == "" {
		return false
	}
	for _, namespace := range b.allowedNamespaces {
		if namespace == ref.Namespace {
			return true
		}
	}
	return false
}

// ErrNotGitOpsResource is returned by Build for a root that is not an Argo CD
// or Flux object, such as a SIG Apps Application (app.k8s.io).
var ErrNotGitOpsResource = errors.New("not a supported Argo CD or Flux resource")

// detectTool decides the controller family from the root's own API group. The
// requested group stands in only when the object carries no apiVersion.
func detectTool(root *unstructured.Unstructured, requestedGroup string) (Tool, error) {
	group := requestedGroup
	if root.GetAPIVersion() != "" {
		group = apiGroup(root)
	}
	if tool := gitops.ToolFor(group, root.GetKind()); tool != "" {
		return Tool(tool), nil
	}
	ref := resourceid.NewRef(group, root.GetKind(), root.GetNamespace(), root.GetName())
	return "", fmt.Errorf("%s is %w, so it has no GitOps view", ref, ErrNotGitOpsResource)
}

func managedResources(root *unstructured.Unstructured, tool Tool) []managedResource {
	if tool == ToolArgoCD {
		return parseArgoManagedResources(root)
	}
	return parseFluxManagedResources(root)
}

func (b *Builder) topoNodes() []topology.Node {
	if b.topo == nil {
		return nil
	}
	return b.topo.Nodes
}

func findTopoNode(nodes map[string]topology.Node, ref ResourceRef) (topology.Node, bool) {
	n, ok := nodes[refKey(ref)]
	return n, ok
}

func materialize(nodes map[string]Node, edges map[string]Edge) ([]Node, []Edge) {
	nodeList := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		nodeList = append(nodeList, n)
	}
	sort.Slice(nodeList, func(i, j int) bool {
		if nodeList[i].Role != nodeList[j].Role {
			return rolePriority(nodeList[i].Role) < rolePriority(nodeList[j].Role)
		}
		if p := kindPriority(nodeList[i].Ref.Kind) - kindPriority(nodeList[j].Ref.Kind); p != 0 {
			return p < 0
		}
		return refKey(nodeList[i].Ref) < refKey(nodeList[j].Ref)
	})

	edgeList := make([]Edge, 0, len(edges))
	for _, e := range edges {
		edgeList = append(edgeList, e)
	}
	sort.Slice(edgeList, func(i, j int) bool {
		if edgeList[i].Source != edgeList[j].Source {
			return edgeList[i].Source < edgeList[j].Source
		}
		return edgeList[i].Target < edgeList[j].Target
	})
	return nodeList, edgeList
}

func fluxChainCutWarning(cut []ResourceRef) string {
	slices.SortFunc(cut, func(a, b ResourceRef) int { return strings.Compare(refKey(a), refKey(b)) })
	first := cut[0]
	return fmt.Sprintf("The source chain continues beyond what this tree shows. Open %s %s/%s to follow it further.", first.Kind, first.Namespace, first.Name)
}

// mergeAliases joins two ", "-separated alias lists, keeping first-seen order.
func mergeAliases(a, b string) string {
	out := strings.Split(a, ", ")
	for _, alias := range strings.Split(b, ", ") {
		if alias != "" && !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return strings.Join(out, ", ")
}
