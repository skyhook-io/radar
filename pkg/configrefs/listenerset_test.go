package configrefs

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func listenerSet(namespace string, spec map[string]any, conditions ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "ListenerSet",
		"metadata": map[string]any{"name": "extra", "namespace": namespace},
		"spec":     spec,
		"status":   map[string]any{"conditions": conditions},
	}}
}

func TestListenerSetGatewayDefaultsAndRefusesOtherKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  map[string]any
		want resourceid.Ref
		ok   bool
	}{
		{"own namespace", map[string]any{"name": "edge"}, resourceid.Ref{Group: GatewayAPIGroup, Kind: "Gateway", Namespace: "shop", Name: "edge"}, true},
		{"other namespace", map[string]any{"name": "edge", "namespace": "infra", "kind": "Gateway"}, resourceid.Ref{Group: GatewayAPIGroup, Kind: "Gateway", Namespace: "infra", Name: "edge"}, true},
		{"another group", map[string]any{"name": "edge", "group": "networking.istio.io", "kind": "Gateway"}, resourceid.Ref{}, false},
		{"no name", map[string]any{}, resourceid.Ref{}, false},
	} {
		got, ok := ListenerSetGateway(listenerSet("shop", map[string]any{"parentRef": tc.ref}))
		if ok != tc.ok || ok && got.Ref != tc.want {
			t.Errorf("%s: %+v, %v", tc.name, got, ok)
		}
	}
}

func TestVisitGatewayRouteListenerSets(t *testing.T) {
	route := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec": map[string]any{"parentRefs": []any{
			map[string]any{"name": "edge"},
			map[string]any{"kind": "ListenerSet", "name": "own"},
			map[string]any{"group": GatewayAPIGroup, "kind": "ListenerSet", "name": "shared", "namespace": "infra"},
			map[string]any{"group": "", "kind": "ListenerSet", "name": "core"},
			map[string]any{"group": "example.com", "kind": "ListenerSet", "name": "custom"},
		}},
	}}
	var got []string
	VisitGatewayRouteListenerSets(route, func(r PathRef) { got = append(got, r.Ref.Namespace+"/"+r.Ref.Name) })
	if len(got) != 2 || got[0] != "shop/own" || got[1] != "infra/shared" {
		t.Errorf("ListenerSets = %v", got)
	}
	if parents := GatewayRouteParents(route); len(parents) != 1 || parents[0].Ref.Name != "edge" {
		t.Errorf("Gateways named directly = %+v", parents)
	}
}

func TestListenerSetAttachmentNeedsTheGatewayAndTheController(t *testing.T) {
	accepted := map[string]any{"type": "Accepted", "status": "True", "reason": "Accepted"}
	refused := map[string]any{"type": "Accepted", "status": "False", "reason": "ListenersNotValid", "message": "port in use"}
	waiting := map[string]any{"type": "Accepted", "status": "Unknown", "reason": "Pending"}
	for _, tc := range []struct {
		name, namespace, from string
		condition             map[string]any
		want                  ListenerSetState
		reason                string
	}{
		{"allowed by default to none", "infra", "", accepted, ListenerSetRejected, "NotAllowed"},
		{"none", "infra", "None", accepted, ListenerSetRejected, "NotAllowed"},
		{"same namespace", "infra", "Same", accepted, ListenerSetAttached, "Accepted"},
		{"same, from another", "shop", "Same", accepted, ListenerSetRejected, "NotAllowed"},
		{"all", "shop", "All", accepted, ListenerSetAttached, "Accepted"},
		{"selector takes the controller's word", "shop", "Selector", accepted, ListenerSetAttached, "Accepted"},
		{"selector refused", "shop", "Selector", map[string]any{"type": "Accepted", "status": "False", "reason": "NotAllowed"}, ListenerSetRejected, "NotAllowed"},
		{"refused", "shop", "All", refused, ListenerSetRejected, "ListenersNotValid"},
		{"waiting", "shop", "All", waiting, ListenerSetPending, "Pending"},
	} {
		gw := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "edge", "namespace": "infra"}, "spec": map[string]any{}}}
		if tc.from != "" {
			gw.Object["spec"] = map[string]any{"allowedListeners": map[string]any{"namespaces": map[string]any{"from": tc.from}}}
		}
		got := ListenerSetAttachmentTo(listenerSet(tc.namespace, map[string]any{}, tc.condition), gw)
		if got.State != tc.want || got.Reason != tc.reason {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
	if got := ListenerSetAcceptance(listenerSet("shop", map[string]any{})); got.State != ListenerSetPending {
		t.Errorf("no status: %+v", got)
	}
}
