package tree

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/topology"
)

// Older helm-controllers keep no status.inventory on a HelmRelease: they leave
// tracking to Helm's own release storage (a Secret in the release namespace),
// and newer ones may not have written it yet. To recover the managed set at
// query time we match on the labels Flux *itself* stamps onto every resource
// it reconciles — these are universal across charts, unlike chart-author-
// controlled labels (app.kubernetes.io/instance is recommended but many
// charts use app.kubernetes.io/name instead).
//
// Limitation: charts that strip these labels in pre-render hooks won't be
// detected. Reading the release Secret directly would be definitive but
// requires base64+gzip+JSON decoding of Helm's wire format, deferred until
// this label-based heuristic proves insufficient in practice.
const (
	fluxHelmNameLabel      = "helm.toolkit.fluxcd.io/name"
	fluxHelmNamespaceLabel = "helm.toolkit.fluxcd.io/namespace"
)

func fluxRelatedResources(root *unstructured.Unstructured) []relatedResource {
	var out []relatedResource

	for _, source := range gitops.FluxSourceReferences(root) {
		out = append(out, relatedResource{
			Ref:  ResourceRef{Group: source.Group, Kind: source.Kind, Namespace: source.Namespace, Name: source.Name},
			Type: EdgeSource,
			Data: map[string]any{"relationship": source.Role},
		})
	}

	for _, provider := range resourceSetInputProviders(root) {
		out = append(out, relatedResource{Ref: provider, Type: EdgeSource, Data: map[string]any{"relationship": "inputs"}})
	}

	for _, dep := range gitops.FluxDependsOn(root) {
		out = append(out, relatedResource{
			Ref:  ResourceRef{Group: dep.Group, Kind: dep.Kind, Namespace: dep.Namespace, Name: dep.Name},
			Type: EdgeDependsOn,
			Data: map[string]any{"relationship": "depends on"},
		})
	}

	return out
}

// resourceSetInputProviders lists the providers a ResourceSet names in
// spec.inputsFrom, always in its own namespace. An entry selecting providers by
// label names none.
func resourceSetInputProviders(root *unstructured.Unstructured) []ResourceRef {
	if apiGroup(root) != gitops.FluxOperatorGroup || root.GetKind() != "ResourceSet" {
		return nil
	}
	entries, _, _ := unstructured.NestedSlice(root.Object, "spec", "inputsFrom")
	var refs []ResourceRef
	for _, entry := range entries {
		m, _ := entry.(map[string]any)
		if name := gitops.StringValue(m["name"]); name != "" {
			refs = append(refs, ResourceRef{Group: gitops.FluxOperatorGroup, Kind: "ResourceSetInputProvider", Namespace: root.GetNamespace(), Name: name})
		}
	}
	return refs
}

// fluxHelmReleaseManaged returns the live resources stamped with this
// HelmRelease's identity (matched by labels Flux writes onto each managed
// object). Scans the supplied topology nodes (which the builder has already
// collected via the live informer cache) so we don't pay for an extra cluster
// round-trip per detail page open.
func fluxHelmReleaseManaged(root *unstructured.Unstructured, topo []topology.Node) []managedResource {
	hrName := root.GetName()
	hrNamespace := root.GetNamespace()
	if hrName == "" {
		return nil
	}

	chartRefs := map[string]bool{}
	for _, source := range gitops.FluxSourceReferences(root) {
		if source.Kind == "HelmChart" {
			chartRefs[refKey(ResourceRef{Group: source.Group, Kind: source.Kind, Namespace: source.Namespace, Name: source.Name})] = true
		}
	}
	var out []managedResource
	for _, n := range topo {
		labels, ok := n.Data["labels"].(map[string]string)
		if !ok {
			// Tolerate the case where labels were stored as map[string]any
			// (some topology builders use that shape). Fall back to nil so the
			// match check below cleanly returns false.
			if generic, ok2 := n.Data["labels"].(map[string]any); ok2 {
				labels = stringMapFromAny(generic)
			} else {
				continue
			}
		}
		if labels[fluxHelmNameLabel] != hrName {
			continue
		}
		if labels[fluxHelmNamespaceLabel] != hrNamespace {
			continue
		}
		ref := refFromTopologyNode(n)
		// Helm-controller stamps release labels on its artifact producer too;
		// those labels do not make the chart part of the installed release.
		if chartRefs[refKey(ref)] {
			continue
		}
		// Don't include the HelmRelease itself if it somehow ended up in the
		// topology with matching labels (defensive — this shouldn't happen but
		// would create a self-edge).
		if strings.EqualFold(ref.Kind, "HelmRelease") && ref.Name == hrName && ref.Namespace == hrNamespace {
			continue
		}
		out = append(out, managedResource{Ref: ref})
	}
	return out
}

func stringMapFromAny(in map[string]any) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

const limitedHelmProjectionWarning = "Some Helm resources may be missing: their label lookup couldn't read the full graph."

// Topology reads Radar's caches, so its warnings name kinds Radar doesn't
// collect, which bound every search, and namespaces the caller can't read
// hold nothing the tree could show. Only a missing graph limits the lookup.
func (b *Builder) limitedHelmProjection() bool {
	return b.topo == nil
}
