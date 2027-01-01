package tree

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// Bound repeated searches and candidate processing, including hidden intermediates.
// An indexed search still reads its complete result; this is not a byte limit.
const maxExpansionSteps = 20000

// traversalScope describes private cache reads, not what the caller may see.
// The tree already traverses hidden intermediates inside these namespaces;
// canEmit separately gates every returned node and its metadata.
type traversalScope struct{ namespaces []string }

func (s traversalScope) Namespaces() ([]string, bool) { return s.namespaces, s.namespaces == nil }
func (s traversalScope) CanRead(_ resourceid.GroupKind, namespace string) ownership.Decision {
	if namespace == "" || s.namespaces == nil || slices.Contains(s.namespaces, namespace) {
		return ownership.Allowed
	}
	return ownership.Denied
}

func identity(ref ResourceRef) resourceid.Ref {
	return resourceid.NewRef(ref.Group, ref.Kind, ref.Namespace, ref.Name)
}

// managersAreLeaves keeps every GitOps object the tree reaches a leaf, for the
// tree of a ResourceSet: with an app per tenant, following each one's list
// would draw the whole cluster. Each opens its own page instead.
func (b *Builder) addGenerated(ctx context.Context, view *ownership.View, roots []ResourceRef, managersAreLeaves bool, nodes map[string]Node, edges map[string]Edge, tool Tool, topoByRef, topoByID, podGroups map[string]topology.Node, omitted bool) ([]string, bool) {
	index := topology.IndexByResource(b.topo)
	queue := append([]ResourceRef(nil), roots...)
	slices.SortFunc(queue, func(a, b ResourceRef) int { return strings.Compare(identity(a).String(), identity(b).String()) })
	seen := make(map[resourceid.Ref]bool, len(queue))
	queued := make(map[resourceid.Ref]bool, len(queue))
	for _, ref := range queue {
		queued[identity(ref)] = true
	}
	steps, incomplete, truncated, inventoryUnavailable, limitedClaims := 0, false, false, false, false
	// An inactive ReplicaSet maps to its owner, which stands in as the parent
	// of Pods it still has, such as terminating ones, as in topology.
	hiddenRevisions := map[resourceid.Ref]ResourceRef{}
	// Topology groups Pods by app label, so a group can hold another
	// workload's Pods; each group shows only the Pods this tree reached.
	groupPods := map[string]map[string]bool{}
	takeStep := func() bool {
		if steps >= maxExpansionSteps {
			truncated = true
			return false
		}
		steps++
		return true
	}
	attach := func(parent ResourceRef, child ownership.Observation) {
		ref := ResourceRef{Group: child.Ref.Group, Kind: child.Ref.Kind, Namespace: child.Ref.Namespace, Name: child.Ref.Name, UID: string(child.UID)}
		shownRef := ref
		live, shown := findTopoNode(topoByRef, ref)
		if group, grouped := podGroups[refKey(ref)]; grouped {
			live, shown, shownRef = group, true, refFromTopologyNode(group)
		}
		id := nodeID(shownRef)
		_, retained := nodes[id]
		if !takeStep() {
			// The child has already been validated. Preserve its edge when both
			// endpoints are retained, even if it cannot be searched further.
			if !retained {
				return
			}
		} else {
			if !queued[child.Ref] {
				queued[child.Ref] = true
				queue = append(queue, ref)
			}
			if !b.canEmit(ref) {
				omitted = true
				return
			}
			if shownRef != ref {
				if groupPods[id] == nil {
					groupPods[id] = map[string]bool{}
				}
				groupPods[id][refKey(ref)] = true
			}
			if !retained {
				// Keep topology's inactive-ReplicaSet display policy, while still
				// searching it for current dependents such as terminating Pods.
				if b.topo != nil && ref.Group == "apps" && ref.Kind == "ReplicaSet" && !shown {
					hiddenRevisions[child.Ref] = parent
					return
				}
				node := syntheticNode(ref, RoleGenerated, tool, "", "", "")
				if shown {
					node = nodeFromTopology(live, shownRef, RoleGenerated, tool, "", "", "")
				}
				nodes[id] = node
			}
		}
		node := nodes[id]
		node.Dependency = false
		nodes[id] = node
		if owner, hidden := hiddenRevisions[identity(parent)]; hidden {
			parent = owner
		}
		parentID := nodeID(parent)
		if group, grouped := podGroups[refKey(parent)]; grouped {
			if _, declared := nodes[parentID]; !declared {
				parentID = nodeID(refFromTopologyNode(group))
			}
		}
		if _, visible := nodes[parentID]; visible && parentID != id {
			edges[edgeKey(parentID, id)] = Edge{Source: parentID, Target: id, Type: EdgeOwns}
		}
	}
	for i := 0; i < len(queue); i++ {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		ref := queue[i]
		key := identity(ref)
		if seen[key] {
			continue
		}
		if !takeStep() {
			break
		}
		seen[key] = true
		if managersAreLeaves && ownership.IsRecordingManager(key.GroupKind()) {
			continue
		}
		children := view.Children(key)
		if (ownershipReadFailed(children.Subject) || hasOwnershipReadFailure(children.Gaps)) && b.canEmit(ref) {
			incomplete = true
		}
		owned := make(map[resourceid.Ref]bool, len(children.Children))
		for _, child := range children.Children {
			if ctx.Err() != nil {
				truncated = true
				break
			}
			owned[child.Ref] = true
			attach(ref, child)
		}
		helmClaims := false
		// A ResourceSet can render an app per tenant, so it stays a leaf: its
		// list would pull every tenant's resources into its parent's tree.
		if ownership.IsRecordingManager(key.GroupKind()) && key.GroupKind() != ownership.FluxResourceSet {
			if !takeStep() {
				break
			}
			members := view.Members(key)
			helmClaims = key.GroupKind() == ownership.FluxHelmRelease && members.Subject.Present() && members.Membership == ownership.MembersUnreadable && len(members.Gaps) == 0
			if b.canEmit(ref) {
				if ownershipReadFailed(members.Subject) || hasOwnershipReadFailure(members.Gaps) {
					incomplete = true
				} else if members.Subject.Present() && members.Membership == ownership.MembersUnreadable && !helmClaims {
					inventoryUnavailable = true
				}
			}
			for _, member := range members.Members {
				if ctx.Err() != nil {
					truncated = true
					break
				}
				attach(ref, member)
			}
			// Helm controllers without inventory still identify their resources
			// by labels. Keep that existing projection only for a local manager
			// and a claim on the current object, never a graph edge alone.
			if !helmClaims {
				continue
			}
			if b.canEmit(ref) && b.limitedHelmProjection() {
				limitedClaims = true
			}
		}
		live, ok := findTopoNode(topoByRef, ref)
		if !ok {
			continue
		}
		_, outgoing := index.EdgesFor(live.ID)
		for _, edge := range outgoing {
			if ctx.Err() != nil {
				truncated = true
				break
			}
			if edge.Type != topology.EdgeManages {
				continue
			}
			target, ok := topoByID[edge.Target]
			if !ok {
				continue
			}
			targetRef := refFromTopologyNode(target)
			targetKey := identity(targetRef)
			if owned[targetKey] {
				continue
			}
			if !takeStep() {
				break
			}
			if helmClaims {
				subject, _ := view.References(targetKey)
				if subject.Present() {
					for _, claim := range subject.Read.Object.Claims {
						if claim.Source == gitops.ClaimFluxHelmRelease && claim.Manager == key {
							attach(ref, subject.Read.Object)
							break
						}
					}
				}
				continue
			}
			sources, missing, unsettled := topology.SpecGenerators(view, targetKey, []topology.ResourceRef{{Group: ref.Group, Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name}})
			if (missing || unsettled) && b.canEmit(targetRef) {
				incomplete = true
			}
			if len(sources) != 0 {
				subject, _ := view.References(targetKey)
				if subject.Present() {
					attach(ref, subject.Read.Object)
				}
			}
		}
	}
	for id, reached := range groupPods {
		nodes[id] = scopePodGroup(nodes[id], reached)
	}
	var warnings []string
	if incomplete {
		warnings = append(warnings, "Some generated resources could not be checked; the resource tree may be incomplete.")
	}
	if truncated {
		warnings = append(warnings, "The resource search reached its limit; additional descendants may be missing.")
	}
	if inventoryUnavailable {
		warnings = append(warnings, "Some GitOps resource lists are unavailable; the resource tree may be incomplete.")
	}
	if limitedClaims {
		warnings = append(warnings, limitedHelmProjectionWarning)
	}
	return warnings, omitted
}

// scopePodGroup narrows a display PodGroup to the reached Pods, recounting
// its health the way topology counts a group.
func scopePodGroup(node Node, reached map[string]bool) Node {
	pods, _ := node.Data["pods"].([]map[string]any)
	kept := make([]map[string]any, 0, len(reached))
	healthy, degraded, unhealthy, restarts, issue := 0, 0, 0, int32(0), ""
	for _, pod := range pods {
		name, _ := pod["name"].(string)
		namespace, _ := pod["namespace"].(string)
		if !reached[refKey(ResourceRef{Kind: "Pod", Namespace: namespace, Name: name})] {
			continue
		}
		kept = append(kept, pod)
		status, _ := pod["status"].(string)
		switch topology.HealthStatus(status) {
		case topology.StatusHealthy, topology.StatusNeutral:
			healthy++
		case topology.StatusDegraded:
			degraded++
		default:
			unhealthy++
		}
		r, _ := pod["restarts"].(int32)
		restarts += r
		if podIssue, _ := pod["statusIssue"].(string); issue == "" {
			issue = podIssue
		}
	}
	if len(kept) == len(pods) {
		return node
	}
	status := topology.StatusHealthy
	if unhealthy > 0 {
		status = topology.StatusUnhealthy
	} else if degraded > 0 {
		status = topology.StatusDegraded
	}
	data := maps.Clone(node.Data)
	data["pods"], data["podCount"], data["healthy"], data["degraded"], data["unhealthy"] = kept, len(kept), healthy, degraded, unhealthy
	data["totalRestarts"], data["statusIssue"] = restarts, issue
	node.Data = data
	node.Health = healthFromTopology(status)
	node.HealthSource = healthSourceFor(node.Health, HealthSourceRadar)
	node.TopologyStatus = healthToTopology(node.Health)
	return node
}

func ownershipReadFailed(subject ownership.Subject) bool {
	return subject.Read.State == ownership.Unavailable && hasOwnershipReadFailure([]ownership.Gap{subject.Read.Gap})
}

// Kinds Radar doesn't collect, including those its identity may not list,
// define the search scope; failed discovery and reads do not. A kind complete
// discovery doesn't serve has no objects to miss.
func hasOwnershipReadFailure(gaps []ownership.Gap) bool {
	return slices.ContainsFunc(gaps, func(g ownership.Gap) bool {
		switch g.Reason {
		case readreason.RadarKindNotCollected, readreason.RadarNamespaceNotCollected, readreason.RadarForbidden, readreason.KindUnknown:
			return false
		}
		return true
	})
}
