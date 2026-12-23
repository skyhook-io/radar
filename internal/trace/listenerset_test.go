package trace

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func gatewayAllowing(from string) *unstructured.Unstructured {
	gw := gatewayObject("front-door", "infra")
	_ = unstructured.SetNestedField(gw.Object, from, "spec", "allowedListeners", "namespaces", "from")
	_ = unstructured.SetNestedSlice(gw.Object, []any{map[string]any{"type": "IPAddress", "value": "203.0.113.7"}}, "status", "addresses")
	return gw
}

func listenerSetObject(name, accepted string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "ListenerSet",
		"metadata": map[string]any{"name": name, "namespace": "team"},
		"spec": map[string]any{
			"parentRef": map[string]any{"name": "front-door", "namespace": "infra"},
			"listeners": []any{map[string]any{"name": "extra", "port": int64(8443), "protocol": "HTTPS"}},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": accepted, "reason": "Because"}}},
	}}
}

func routeWithParents(name string, parents ...any) *unstructured.Unstructured {
	route := attachedHTTPRoute(name, "shop", "", "")
	_ = unstructured.SetNestedSlice(route.Object, parents, "spec", "parentRefs")
	return route
}

func throughSet(name string) map[string]any {
	return map[string]any{"kind": "ListenerSet", "group": "gateway.networking.k8s.io", "name": name, "namespace": "team"}
}

func listenerSetTrace(t *testing.T, allowed []string, kind, ns, name string, objs ...runtime.Object) *Trace {
	t.Helper()
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.ResetTestDynamicState)
	deps := cr5Setup(t, fake.NewClientset(), objs...)
	deps.AllowedNamespaces = allowed
	tr, err := BuildTraceWithOptions(context.Background(), deps, kind, ns, name, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func listenerPorts(h Hop) []int32 {
	var out []int32
	if h.Config != nil {
		for _, l := range h.Config.Listeners {
			out = append(out, l.Port)
		}
	}
	return out
}

func TestRouteTraceReachesTheGatewayOfItsListenerSet(t *testing.T) {
	tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web",
		gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("web", throughSet("extra")))
	if len(tr.Upstreams) != 1 {
		t.Fatalf("upstreams = %+v", tr.Upstreams)
	}
	up := tr.Upstreams[0]
	if up.Resource.Kind != "Gateway" || up.Resource.Namespace != "infra" || up.Resource.Name != "front-door" {
		t.Errorf("upstream = %+v", up.Resource)
	}
	// The route attaches only to the ListenerSet's listeners, at the Gateway's
	// address.
	if ports := listenerPorts(up); len(ports) != 1 || ports[0] != 8443 || len(up.Config.Addresses) != 1 {
		t.Errorf("config = %+v", up.Config)
	}
	if f := findingByCode(up.Findings, "gateway:through-listenerset"); f == nil || !strings.Contains(f.Message, "team/extra") {
		t.Errorf("findings = %+v", up.Findings)
	}
}

func TestRouteNamingTheGatewayAndItsListenerSetGetsOneHop(t *testing.T) {
	direct := map[string]any{"name": "front-door", "namespace": "infra"}
	for _, parents := range [][]any{{direct, throughSet("extra")}, {throughSet("extra"), direct}} {
		tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web",
			gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("web", parents...))
		if len(tr.Upstreams) != 1 || len(listenerPorts(tr.Upstreams[0])) != 2 {
			t.Errorf("upstreams = %+v; want one Gateway with both listeners", tr.Upstreams)
		}
	}
}

func TestRouteTraceSaysWhyAListenerSetLeadsNowhere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		objs    []runtime.Object
		kind    string
		code    string
		verdict string
	}{
		{"rejected", []runtime.Object{gatewayAllowing("All"), listenerSetObject("extra", "False")}, "ListenerSet", "listenerset:not-attached", VerdictBroken},
		{"not allowed by the Gateway", []runtime.Object{gatewayAllowing("Same"), listenerSetObject("extra", "True")}, "ListenerSet", "listenerset:not-attached", VerdictBroken},
		{"not decided", []runtime.Object{gatewayAllowing("All"), listenerSetObject("extra", "Unknown")}, "ListenerSet", "listenerset:pending", VerdictDegraded},
		{"missing", []runtime.Object{gatewayAllowing("All")}, "ListenerSet", "listenerset:missing-parent", VerdictBroken},
		{"Gateway missing", []runtime.Object{listenerSetObject("extra", "True")}, "Gateway", "gateway:missing-parent", VerdictBroken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", append(tc.objs, routeWithParents("web", throughSet("extra")))...)
			if len(tr.Upstreams) != 1 || tr.Upstreams[0].Resource.Kind != tc.kind || !findingCodePresent(tr.Upstreams[0].Findings, tc.code) {
				t.Fatalf("upstreams = %+v", tr.Upstreams)
			}
			if tr.Verdict != tc.verdict {
				t.Errorf("verdict = %s, want %s", tr.Verdict, tc.verdict)
			}
		})
	}
}

func TestRouteTraceDoesNotNameHiddenParents(t *testing.T) {
	objs := []runtime.Object{gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("web", throughSet("extra"))}

	tr := listenerSetTrace(t, []string{"shop"}, "HTTPRoute", "shop", "web", objs...)
	assertRedactedAggregate(t, findRedactedHop(tr.Upstreams), "1 ListenerSet")
	assertNoIdentityLeak(t, tr, "extra", "team", "front-door", "infra")

	tr = listenerSetTrace(t, []string{"shop", "team"}, "HTTPRoute", "shop", "web", objs...)
	assertRedactedAggregate(t, findRedactedHop(tr.Upstreams), "1 parent Gateway")
	assertNoIdentityLeak(t, tr, "front-door", "infra")
}

func TestGatewayTraceListsRoutesOfItsListenerSets(t *testing.T) {
	objs := []runtime.Object{
		gatewayAllowing("All"), listenerSetObject("extra", "True"), listenerSetObject("refused", "False"),
		routeWithParents("web", throughSet("extra")), routeWithParents("lost", throughSet("refused")),
	}
	tr := listenerSetTrace(t, nil, "Gateway", "infra", "front-door", objs...)
	if len(tr.Downstream) != 2 || tr.Downstream[1].Resource.Name != "web" {
		t.Fatalf("downstream = %+v", tr.Downstream)
	}
	if f := findingByCode(tr.Downstream[1].Findings, "gateway:route-through-listenerset"); f == nil || !strings.Contains(f.Message, "team/extra") {
		t.Errorf("route findings = %+v", tr.Downstream[1].Findings)
	}
	if f := findingByCode(tr.Downstream[0].Findings, "gateway:listenersets-not-attached"); f == nil || !strings.Contains(f.Message, "team/refused (Because)") {
		t.Errorf("Gateway findings = %+v", tr.Downstream[0].Findings)
	}
	if findingCodePresent(tr.Downstream[0].Findings, "trace:attached-routes-incomplete") {
		t.Error("everything is synced, yet the inventory reads incomplete")
	}

	tr = listenerSetTrace(t, []string{"infra", "shop"}, "Gateway", "infra", "front-door", objs...)
	assertRedactedAggregate(t, findRedactedHop(tr.Downstream), "1 ListenerSet")
	assertNoIdentityLeak(t, tr, "extra", "refused", "team")
}

func TestRouteTraceShowsTheIssuesOfItsAttachedListenerSet(t *testing.T) {
	ls := listenerSetObject("extra", "True")
	ls.Object["status"] = map[string]any{"conditions": []any{
		map[string]any{"type": "Accepted", "status": "True"},
		map[string]any{"type": "Ready", "status": "False", "reason": "Invalid", "message": "certificate not found", "lastTransitionTime": "2020-01-01T00:00:00Z"},
	}}
	tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", gatewayAllowing("All"), ls, routeWithParents("web", throughSet("extra")))
	if len(tr.Upstreams) != 1 {
		t.Fatalf("upstreams = %+v", tr.Upstreams)
	}
	for _, f := range tr.Upstreams[0].Findings {
		if f.Resource != nil && f.Resource.Kind == "ListenerSet" && f.Resource.Name == "extra" {
			return
		}
	}
	t.Errorf("findings = %+v; want the ListenerSet's own issue", tr.Upstreams[0].Findings)
}
