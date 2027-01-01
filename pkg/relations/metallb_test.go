package relations

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func metalLBObject(kind, name string, labels map[string]string, spec map[string]any) runtime.Object {
	u := object("metallb.io/v1beta1", kind, name, spec)
	u.SetLabels(labels)
	return u
}

func TestMetalLBAdvertisementsSelectPoolsAndPeers(t *testing.T) {
	edge := metalLBObject("IPAddressPool", "edge", map[string]string{"tier": "edge"}, map[string]any{})
	lab := metalLBObject("IPAddressPool", "lab", map[string]string{"tier": "lab"}, map[string]any{})
	core := metalLBObject("IPAddressPool", "core", nil, map[string]any{})
	tor1 := metalLBObject("BGPPeer", "tor-1", nil, map[string]any{})
	tor2 := metalLBObject("BGPPeer", "tor-2", nil, map[string]any{})
	matching := func(tier string) any { return map[string]any{"matchLabels": map[string]any{"tier": tier}} }

	for name, tc := range map[string]struct {
		adv  runtime.Object
		want []runtime.Object
	}{
		"L2 by name":                  {metalLBObject("L2Advertisement", "a", nil, map[string]any{"ipAddressPools": []any{"core", "gone"}}), []runtime.Object{core}},
		"L2 without either takes all": {metalLBObject("L2Advertisement", "a", nil, map[string]any{}), []runtime.Object{core, edge, lab}},
		"names and selectors add up":  {metalLBObject("L2Advertisement", "a", nil, map[string]any{"ipAddressPools": []any{"core"}, "ipAddressPoolSelectors": []any{matching("edge")}}), []runtime.Object{core, edge}},
		"any selector is enough":      {metalLBObject("L2Advertisement", "a", nil, map[string]any{"ipAddressPoolSelectors": []any{matching("edge"), matching("lab")}}), []runtime.Object{edge, lab}},
		"a selector matching none":    {metalLBObject("L2Advertisement", "a", nil, map[string]any{"ipAddressPoolSelectors": []any{matching("none")}}), nil},
		"BGP names its peers":         {metalLBObject("BGPAdvertisement", "a", nil, map[string]any{"ipAddressPools": []any{"edge"}, "peers": []any{"tor-1"}}), []runtime.Object{edge, tor1}},
		"BGP without peers takes all": {metalLBObject("BGPAdvertisement", "a", nil, map[string]any{"ipAddressPools": []any{"edge"}}), []runtime.Object{edge, tor1, tor2}},
	} {
		t.Run(name, func(t *testing.T) {
			checkSelects(t, MetalLBAdvertisements, []runtime.Object{edge, lab, core, tor1, tor2, tc.adv}, tc.adv, tc.want...)
		})
	}
}
