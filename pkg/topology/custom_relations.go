package topology

import (
	"cmp"
	"fmt"
	"log"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/relations/custom"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// customRelationOnlyKey marks a node drawn only because a user-declared rule
// links it to a drawn node. StripNodeIDs drops it once no path of edges joins
// it to a node drawn for its own sake, so it never shows a viewer that a
// hidden target exists.
const customRelationOnlyKey = "customRelationOnly"

const maxCustomNodesPerKind = 50

// addCustomRelationEdges draws user-declared relationship rules between drawn
// nodes. It runs after owner-reference, generic-CRD and GitOps edges, under
// its own edge IDs, so a rule never replaces or collides with a built-in edge.
// A namespaced CRD source that links to a drawn node is drawn too (up to
// maxCustomNodesPerKind per kind) when generic CRDs are included; cluster-scoped
// sources are linked only when already drawn.
func (b *Builder) addCustomRelationEdges(nodes []Node, edges []Edge, opts BuildOptions, families []*relations.Family) ([]Node, []Edge) {
	if len(families) == 0 || b.dynamic == nil {
		return nodes, edges
	}
	drawn := newDrawnNodes()
	seen := map[string]bool{}
	for _, e := range edges {
		seen[e.ID] = true
	}
	added := map[string]int{}
	for _, f := range families {
		rule := custom.RuleName(f.Name)
		for _, source := range f.Sources {
			gvr, ok := b.dynamic.GetGVRWithGroup(source.Kind.Kind, source.Kind.Group)
			if !ok {
				continue
			}
			objs, err := b.dynamic.ListNamespaces(gvr, opts.Namespaces)
			if err != nil {
				continue
			}
			// In name order, so the per-kind cap keeps the same objects on
			// every rebuild instead of a different subset each time.
			objs = slices.Clone(objs)
			slices.SortFunc(objs, func(a, b *unstructured.Unstructured) int {
				return cmp.Or(cmp.Compare(a.GetNamespace(), b.GetNamespace()), cmp.Compare(a.GetName(), b.GetName()))
			})
			for _, u := range objs {
				s := declaring{ref: resourceid.NewRef(source.Kind.Group, source.Kind.Kind, u.GetNamespace(), u.GetName()), obj: u}
				if s.ref.Namespace != "" && !opts.MatchesNamespaceFilter(s.ref.Namespace) {
					continue
				}
				targets, err := f.UnambiguousDeclaredTargets(s.ref.GroupKind(), s.obj)
				if err != nil {
					log.Printf("WARNING [topology] %s: reading %s: %v", f.Name, s.ref.Key(), err)
				}
				drawn.update(nodes)
				var linked []string
				for _, t := range targets {
					if id, ok := drawn.id(t); ok {
						linked = append(linked, id)
					}
				}
				if len(linked) == 0 {
					continue
				}
				from, ok := drawn.id(s.ref)
				if !ok {
					// Only kinds generic CRD enrollment would draw: never a
					// built-in, a kind whose reads need their own per-kind
					// check (ExactAccessCRD, via genericCRDExcluded), or a
					// Calico policy.
					typeKey := source.Kind.Group + "/" + source.Kind.Kind
					if !opts.IncludeGenericCRDs || s.ref.Namespace == "" || added[typeKey] >= maxCustomNodesPerKind ||
						!isCRDGVR(b.dynamic, gvr, source.Kind.Kind) || genericCRDExcluded(gvr, source.Kind.Kind) || isCalicoPolicyGVR(gvr) {
						continue
					}
					added[typeKey]++
					from = customSourceNodeID(gvr, s.ref)
					nodes = append(nodes, Node{
						ID:     from,
						Kind:   NodeKind(s.ref.Kind),
						Name:   s.ref.Name,
						Status: extractGenericStatus(u),
						Data: map[string]any{
							"namespace":           s.ref.Namespace,
							"labels":              u.GetLabels(),
							"apiVersion":          u.GetAPIVersion(),
							customRelationOnlyKey: true,
						},
					})
				}
				for _, t := range targets {
					to, ok := drawn.id(t)
					if !ok || to == from {
						continue
					}
					e, ok := projectedEdge(f.Projection, s.ref, t)
					if !ok {
						continue
					}
					src, dst := from, to
					if e.reverse {
						src, dst = to, from
					}
					id := fmt.Sprintf("%s-to-%s-custom-%s", src, dst, rule)
					if seen[id] {
						continue
					}
					seen[id] = true
					edges = append(edges, Edge{ID: id, Source: src, Target: dst, Type: e.edge, Label: e.label})
				}
			}
		}
	}
	return nodes, edges
}

func customSourceNodeID(gvr schema.GroupVersionResource, ref resourceid.Ref) string {
	return fmt.Sprintf("%s/%s/%s/%s", strings.ToLower(ref.Kind), ref.Namespace, ref.Name, gvr.Group)
}
