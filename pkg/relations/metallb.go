package relations

import (
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

const metalLBGroup = "metallb.io"

var (
	KindMetalLBPool    = resourceid.GroupKind{Group: metalLBGroup, Kind: "IPAddressPool"}
	kindMetalLBPeer    = resourceid.GroupKind{Group: metalLBGroup, Kind: "BGPPeer"}
	kindMetalLBL2Adv   = resourceid.GroupKind{Group: metalLBGroup, Kind: "L2Advertisement"}
	kindMetalLBBGPAdv  = resourceid.GroupKind{Group: metalLBGroup, Kind: "BGPAdvertisement"}
	metalLBSelectables = []Selectable{metalLBSelectable(KindMetalLBPool), metalLBSelectable(kindMetalLBPeer)}
)

func metalLBSelectable(gk resourceid.GroupKind) Selectable {
	return Selectable{Kind: gk, Candidate: func(obj runtime.Object, _ Lookup) (Candidate, bool) {
		if u, ok := unstructuredOf(obj, gk); ok {
			return Candidate{Labels: u.GetLabels()}, true
		}
		return Candidate{}, false
	}}
}

// metalLBSelection is what an advertisement applies to: the pools it names
// and those its selectors match, or every pool when it has neither; for a
// BGPAdvertisement also the peers it names, or every peer.
func metalLBSelection(obj runtime.Object) (Selection, bool, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return Selection{}, false, nil
	}
	pools, _, err := unstructured.NestedStringSlice(u.Object, "spec", "ipAddressPools")
	if err != nil {
		return Selection{}, false, err
	}
	peers, _, err := unstructured.NestedStringSlice(u.Object, "spec", "peers")
	if err != nil {
		return Selection{}, false, err
	}
	raw, _, err := unstructured.NestedSlice(u.Object, "spec", "ipAddressPoolSelectors")
	if err != nil {
		return Selection{}, false, err
	}
	var selectors []labels.Selector
	for _, r := range raw {
		m, _ := r.(map[string]any)
		var sel metav1.LabelSelector
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &sel); err != nil {
			return Selection{}, false, err
		}
		parsed, err := metav1.LabelSelectorAsSelector(&sel)
		if err != nil {
			return Selection{}, false, err
		}
		selectors = append(selectors, parsed)
	}
	return Selection{Matches: func(c Candidate, _ Lookup) (bool, bool) {
		if c.Ref.Kind == kindMetalLBPeer.Kind {
			return len(peers) == 0 || slices.Contains(peers, c.Ref.Name), true
		}
		if len(pools) == 0 && len(selectors) == 0 {
			return true, true
		}
		return slices.Contains(pools, c.Ref.Name) || slices.ContainsFunc(selectors, func(s labels.Selector) bool { return s.Matches(c.Labels) }), true
	}}, true, nil
}

// MetalLBAdvertisements is the family of the IPAddressPools a MetalLB
// advertisement announces and the BGPPeers a BGPAdvertisement announces them
// to. It is configuration: it proves neither a session nor reachability.
var MetalLBAdvertisements = &SelectorFamily{
	Name:       "metalLBAdvertisements",
	Projection: project("uses", false, "Dependencies", "Dependents"),
	Selectors: []Selector{
		{Kind: kindMetalLBL2Adv, Selects: []resourceid.GroupKind{KindMetalLBPool}, Selection: metalLBSelection},
		{Kind: kindMetalLBBGPAdv, Selection: metalLBSelection},
	},
	Selectables: metalLBSelectables,
}
