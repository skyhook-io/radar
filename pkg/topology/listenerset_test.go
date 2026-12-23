package topology

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/relations"
)

func listenerSetFixtures() (gw, set, route *unstructured.Unstructured, svc runtime.Object) {
	const group = "gateway.networking.k8s.io"
	gw = projectionCR(group, "Gateway", "infra", "edge", map[string]any{"spec": map[string]any{}})
	set = projectionCR(group, "ListenerSet", "team", "extra", map[string]any{
		"spec":   map[string]any{"parentRef": map[string]any{"name": "edge", "namespace": "infra"}, "listeners": []any{map[string]any{"name": "https", "port": int64(443), "protocol": "HTTPS"}}},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}, map[string]any{"type": "Programmed", "status": "True"}}},
	})
	route = projectionCR(group, "HTTPRoute", "shop", "web", map[string]any{"spec": map[string]any{
		"parentRefs": []any{map[string]any{"kind": "ListenerSet", "name": "extra", "namespace": "team"}},
		"rules":      []any{map[string]any{"backendRefs": []any{map[string]any{"name": "web"}}}},
	}})
	svc = projectionObject(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}}, "", "Service")
	return
}

func TestRelatedResourcesReachTheGatewayThroughAListenerSet(t *testing.T) {
	gw, set, route, svc := listenerSetFixtures()
	s := newProjectionSession(t, gw, set, route, svc)
	gwRef, setRef, routeRef := refOf(projectionRef(gw)), refOf(projectionRef(set)), refOf(projectionRef(route))
	all := ownership.Unrestricted()

	if rel := projectionAnswer(t, s, route, all, all); !slices.Equal(rel.Gateways, []ResourceRef{gwRef}) || !slices.Equal(rel.RoutedFrom, []ResourceRef{setRef}) {
		t.Errorf("route: gateways %v, routed from %v", rel.Gateways, rel.RoutedFrom)
	}
	if rel := projectionAnswer(t, s, gw, all, all); len(rel.Backends) != 2 || !slices.Contains(rel.Backends, setRef) || !slices.Contains(rel.Backends, routeRef) {
		t.Errorf("Gateway backends = %v", rel.Backends)
	}
	if rel := projectionAnswer(t, s, set, all, all); !slices.Equal(rel.Gateways, []ResourceRef{gwRef}) || !slices.Equal(rel.Backends, []ResourceRef{routeRef}) {
		t.Errorf("ListenerSet: gateways %v, backends %v", rel.Gateways, rel.Backends)
	}
	if rel := projectionAnswer(t, s, svc, all, all); !slices.Equal(rel.Gateways, []ResourceRef{gwRef}) || !slices.Equal(rel.Routes, []ResourceRef{routeRef}) {
		t.Errorf("Service: gateways %v, routes %v", rel.Gateways, rel.Routes)
	}
}

func TestAHiddenListenerSetIsNotFollowed(t *testing.T) {
	gw, set, route, svc := listenerSetFixtures()
	s := newProjectionSession(t, gw, set, route, svc)
	noSets := projectionAccess{denied: []string{"ListenerSet"}}
	for _, tc := range []struct {
		subject runtime.Object
		field   string
	}{{route, "Gateways"}, {gw, "Backends"}, {svc, "Entrypoints"}} {
		captured, ok := relations.CaptureSubject(s, projectionRef(tc.subject), tc.subject)
		if !ok {
			t.Fatal("capture failed")
		}
		rel, extras := RelationsAnswerWithExtras(captured, noSets, ownership.Unrestricted(), ownership.NewView(captured, noSets), projectionRef(tc.subject), tc.subject, nil, nil)
		if len(rel.RoutedFrom) != 0 || len(rel.Gateways) != 0 || projectionRef(tc.subject).Kind == "Gateway" && len(rel.Backends) != 0 {
			t.Errorf("%s: followed a hidden ListenerSet: %+v", projectionRef(tc.subject).Kind, rel)
		}
		if !extras.Fields[tc.field].Narrowed {
			t.Errorf("%s: %s doesn't say anything was withheld: %+v", projectionRef(tc.subject).Kind, tc.field, extras.Fields)
		}
	}
}

func TestTopologyDrawsTheListenerSetBetweenGatewayAndRoute(t *testing.T) {
	gw, set, route, _ := listenerSetFixtures()
	f := charCluster()
	const group = "gateway.networking.k8s.io"
	f.dynamic.add(group, "v1", "Gateway", "gateways", true, gw)
	f.dynamic.add(group, "v1", "ListenerSet", "listenersets", true, set)
	f.dynamic.add(group, "v1", "HTTPRoute", "httproutes", true, route)
	topo := charBuild(t, f, DefaultBuildOptions())
	node := nodeByID(topo.Nodes, "listenerset/team/extra")
	if node == nil || node.Kind != KindListenerSet || node.Status != StatusHealthy {
		t.Fatalf("ListenerSet node = %+v", node)
	}
	want := map[string]bool{"gateway/infra/edge->listenerset/team/extra": false, "listenerset/team/extra->httproute/shop/web": false}
	for _, e := range topo.Edges {
		key := e.Source + "->" + e.Target
		if _, ok := want[key]; ok && e.Type == EdgeRoutesTo {
			want[key] = true
		}
		if key == "gateway/infra/edge->httproute/shop/web" {
			t.Error("the route names no Gateway, yet one is drawn straight to it")
		}
	}
	for key, found := range want {
		if !found {
			t.Errorf("missing edge %s", key)
		}
	}
}

func TestListenerSetHealth(t *testing.T) {
	cond := func(kind, status string) any { return map[string]any{"type": kind, "status": status} }
	for _, tc := range []struct {
		conditions []any
		want       HealthStatus
	}{
		{nil, StatusUnknown},
		{[]any{cond("Accepted", "Unknown"), cond("Programmed", "Unknown")}, StatusUnknown},
		{[]any{cond("Accepted", "False")}, StatusUnhealthy},
		{[]any{cond("Accepted", "True"), cond("Programmed", "False")}, StatusDegraded},
		{[]any{cond("Accepted", "True"), cond("Programmed", "True")}, StatusHealthy},
	} {
		ls := projectionCR("gateway.networking.k8s.io", "ListenerSet", "team", "extra", map[string]any{"status": map[string]any{"conditions": tc.conditions}})
		if got := listenerSetHealth(ls); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.conditions, got, tc.want)
		}
	}
}
