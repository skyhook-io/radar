package trace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/probe"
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
	if f := findingByCode(up.Findings, "listenerset:attached"); f == nil || !strings.Contains(f.Message, "team/extra") {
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

// The graph and the banner show a message's first sentence only, cut at 46
// characters, so the point has to fit there.
func assertShortOpening(t *testing.T, f *Finding) {
	t.Helper()
	opening, _, found := strings.Cut(f.Message, ". ")
	if !found || len(opening) > 46 {
		t.Errorf("opening %q of %q doesn't fit the graph", opening, f.Message)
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
			assertShortOpening(t, findingByCode(tr.Upstreams[0].Findings, tc.code))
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

	rejected := listenerSetObject("extra", "False")
	rejected.Object["status"] = map[string]any{"conditions": []any{map[string]any{
		"type": "Accepted", "status": "False", "reason": "NotAllowed", "message": "not allowed by Gateway infra/front-door"}}}
	tr = listenerSetTrace(t, []string{"shop", "team"}, "HTTPRoute", "shop", "web",
		gatewayAllowing("All"), rejected, routeWithParents("web", throughSet("extra")))
	if len(tr.Upstreams) != 1 || !findingCodePresent(tr.Upstreams[0].Findings, "listenerset:not-attached") {
		t.Fatalf("upstreams = %+v", tr.Upstreams)
	}
	assertNoIdentityLeak(t, tr, "front-door", "infra")
}

func TestGatewayTraceListsRoutesOfItsListenerSets(t *testing.T) {
	gateway := map[string]any{"name": "front-door", "namespace": "infra"}
	objs := []runtime.Object{
		gatewayAllowing("All"), listenerSetObject("extra", "True"), listenerSetObject("refused", "False"),
		routeWithParents("web", throughSet("extra")), routeWithParents("lost", throughSet("refused")),
		routeWithParents("own", gateway), routeWithParents("own-and-set", gateway, throughSet("extra")),
	}
	tr := listenerSetTrace(t, nil, "Gateway", "infra", "front-door", objs...)
	if len(tr.Downstream) != 4 {
		t.Fatalf("downstream = %+v", tr.Downstream)
	}
	for i, want := range []struct {
		name         string
		via, onlyVia bool
	}{{"own", false, false}, {"own-and-set", true, false}, {"web", true, true}} {
		h := tr.Downstream[i+1]
		message := ""
		if f := findingByCode(h.Findings, "route:via-listenerset"); f != nil {
			message = f.Message
		}
		if h.Resource.Name != want.name || strings.Contains(message, "team/extra") != want.via ||
			strings.Contains(message, "tests only the Gateway's own listeners") != want.onlyVia {
			t.Errorf("route %d = %s %q, want %+v", i+1, h.Resource.Name, message, want)
		}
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

// A Gateway's trace shows a capped number of routes. Those a ListenerSet brings
// don't displace the ones that name the Gateway or change its verdict, and
// routes the caller can't read are counted without displacing any.
func TestGatewayTraceKeepsDirectRoutesUnderTheCap(t *testing.T) {
	gateway := map[string]any{"name": "front-door", "namespace": "infra"}
	for _, tc := range []struct {
		name, namespace string
		parent          map[string]any
		cut             string
		truncated       bool
		verdict         string
		hidden          string
	}{
		{"through a ListenerSet", "shop", throughSet("extra"), "Showing 20 of 23 ", false, VerdictHealthy, ""},
		{"direct", "shop", gateway, "Showing 20 of 23 ", true, VerdictUnknown, ""},
		{"through a ListenerSet, unreadable", "hidden", throughSet("extra"), "", false, VerdictUnknown, "22 HTTPRoutes"},
		{"direct, unreadable", "hidden", gateway, "", false, VerdictUnknown, "22 HTTPRoutes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []runtime.Object{gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("a-web", gateway)}
			for i := range gatewayRouteCap + 2 {
				route := routeWithParents(fmt.Sprintf("a%02d", i), tc.parent)
				route.SetNamespace(tc.namespace)
				objs = append(objs, route)
			}
			tr := listenerSetTrace(t, []string{"infra", "team", "shop"}, "Gateway", "infra", "front-door", objs...)
			if !slices.ContainsFunc(tr.Downstream, func(h Hop) bool { return h.Resource.Name == "a-web" }) {
				t.Errorf("the readable route naming the Gateway was pushed out: %+v", tr.Downstream)
			}
			cut, counted := "", ""
			for _, h := range tr.Downstream[1:] {
				if h.Resource.Kind == "Routes" {
					cut = h.Findings[0].Message
				} else if h.Resource.Name == "" {
					counted = h.Findings[0].Message
				}
			}
			if (cut != "") != (tc.cut != "") || !strings.HasPrefix(cut, tc.cut) || tr.Truncated != tc.truncated {
				t.Errorf("cut = %q, truncated = %v; want %q, %v", cut, tr.Truncated, tc.cut, tc.truncated)
			}
			if (counted != "") != (tc.hidden != "") || !strings.Contains(counted, tc.hidden) {
				t.Errorf("unreadable routes = %q, want %q", counted, tc.hidden)
			}
			if tr.Verdict != tc.verdict {
				t.Errorf("verdict = %s, want %s", tr.Verdict, tc.verdict)
			}
		})
	}
}

// Listing a route attached only through a ListenerSet doesn't turn a Gateway
// whose own listeners answered into one with untested routes. A route that also
// names the Gateway still counts, as any direct one does.
func TestGatewayVerdictCountsOnlyDirectRoutesAsUntested(t *testing.T) {
	gateway := map[string]any{"name": "front-door", "namespace": "infra"}
	for _, tc := range []struct {
		name    string
		parents []any
		note    string
		verdict string
	}{
		{"only through a ListenerSet", []any{throughSet("extra")}, "Not tested here, only via 1 ListenerSet. ", VerdictHealthy},
		{"both", []any{gateway, throughSet("extra")}, "Via 1 ListenerSet. ", VerdictUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := listenerSetTrace(t, nil, "Gateway", "infra", "front-door",
				gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("web", tc.parents...))
			if len(tr.Downstream) != 2 {
				t.Fatalf("downstream = %+v", tr.Downstream)
			}
			route := &tr.Downstream[1]
			f := findingByCode(route.Findings, "route:via-listenerset")
			if f == nil || !strings.HasPrefix(f.Message, tc.note) {
				t.Fatalf("route findings = %+v, want a note starting %q", route.Findings, tc.note)
			}
			assertShortOpening(t, f)
			tr.Downstream[0].Probes = []probe.Result{{Layer: probe.LayerHTTP, Path: probe.PathData, Port: 80, OK: true, Tone: probe.ToneHealthy, Detail: "HTTP 200"}}
			route.Probes = probeHop(context.Background(), route, probe.VantageInCluster, nil, "/")
			computeCoverage(tr)
			if got := CoverageVerdict(tr); got != tc.verdict {
				t.Errorf("verdict = %s (%s), want %s", got, tr.Headline, tc.verdict)
			}
		})
	}
}

// spentAfter is a context whose time runs out after it was checked n times.
type spentAfter struct {
	context.Context
	n int
}

func (c *spentAfter) Err() error {
	if c.n == 0 {
		return context.DeadlineExceeded
	}
	c.n--
	return nil
}

// A read can wait for its cache, so none starts once the trace's time is spent:
// what is left reads as not read, never as missing.
func TestATraceOutOfTimeStartsNoMoreListenerSetReads(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	gw := gatewayAllowing("All")
	gateway := map[string]any{"name": "front-door", "namespace": "infra"}
	route, both := routeWithParents("web", throughSet("extra")), routeWithParents("both", gateway, throughSet("extra"))
	deps := cr5Setup(t, fake.NewClientset(), gw, listenerSetObject("extra", "True"), route, both)
	spent := func(checks int) context.Context { return &spentAfter{context.Background(), checks} }
	unread := func(h Hop) bool { return h.Meta["endpointSource"] == "unknown" }

	hops := routeParentGateways(spent(0), deps, both)
	if len(hops) != 2 || hops[0].Resource.Kind != "Gateway" || unread(hops[0]) || hops[1].Resource.Kind != "ListenerSet" || !unread(hops[1]) || hops[1].Findings[0].Code != "listenerset:unreadable" {
		t.Errorf("spent before the ListenerSet: %+v", hops)
	}
	hops = routeParentGateways(spent(1), deps, route)
	if len(hops) != 1 || hops[0].Resource.Kind != "Gateway" || !unread(hops[0]) || hops[0].Config != nil || len(hops[0].Findings) != 0 {
		t.Errorf("spent before its Gateway: %+v", hops)
	}
	if hops = routeParentGateways(spent(1), deps, both); len(hops) != 1 || unread(hops[0]) || hops[0].Config == nil {
		t.Errorf("the Gateway was already read: %+v", hops)
	}

	if sets := gatewayListenerSets(spent(0), deps, gw); sets.complete || len(sets.attached) != 0 {
		t.Errorf("spent before the Gateway's ListenerSets: %+v", sets)
	}
	if routes := readGatewayRoutes(spent(0), deps, "infra"); routes.complete || len(routes.items) != 0 {
		t.Errorf("spent before the Gateway's routes: %+v", routes)
	}
}

// A slow ListenerSet read costs a Gateway only the routes that need it.
func TestGatewayTraceListsItsOwnRoutesWhenTheListenerSetReadTakesAllItsTime(t *testing.T) {
	gateway := map[string]any{"name": "front-door", "namespace": "infra"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"read in the end", nil},
		{"failed in the end", errors.New("too slow")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(k8s.ResetTestState)
			t.Cleanup(k8s.ResetTestDynamicState)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var listed atomic.Bool
			deps := cr5SetupUnread(t, "listenersets", func() error {
				listed.Store(true)
				cancel()
				return tc.err
			}, fake.NewClientset(), gatewayAllowing("All"), listenerSetObject("extra", "True"),
				routeWithParents("api", gateway), routeWithParents("both", gateway, throughSet("extra")), routeWithParents("web", gateway),
				routeWithParents("a-through", throughSet("extra")))

			tr, err := BuildTraceWithOptions(ctx, deps, "Gateway", "infra", "front-door", Options{})
			if err != nil || !listed.Load() {
				t.Fatalf("err = %v, ListenerSets listed = %v", err, listed.Load())
			}
			var names []string
			for _, h := range tr.Downstream[1:] {
				names = append(names, h.Resource.Name)
			}
			if !slices.Equal(names, []string{"api", "both", "web"}) {
				t.Errorf("routes = %v, want every route naming the Gateway", names)
			}
			f := findingByCode(tr.Downstream[0].Findings, "trace:attached-routes-incomplete")
			if f == nil || !strings.Contains(f.Message, "every ListenerSet") || strings.Contains(f.Message, "route index") {
				t.Errorf("incomplete finding = %+v", f)
			}
		})
	}
}

// A Gateway that takes no ListenerSet doesn't wait for them, and nothing is
// missing from its routes. It names the refused ones once they are read.
func TestGatewayTraceDoesNotWaitForListenerSetsItsGatewayRefuses(t *testing.T) {
	for _, from := range []string{"", "None"} {
		t.Run("from="+from, func(t *testing.T) {
			t.Cleanup(k8s.ResetTestState)
			t.Cleanup(k8s.ResetTestDynamicState)
			gw := gatewayAllowing(from)
			if from == "" {
				unstructured.RemoveNestedField(gw.Object, "spec", "allowedListeners")
			}
			var listed atomic.Bool
			deps := cr5SetupUnread(t, "listenersets", func() error {
				listed.Store(true)
				return errors.New("too slow")
			}, fake.NewClientset(), gw, listenerSetObject("extra", "True"),
				routeWithParents("web", map[string]any{"name": "front-door", "namespace": "infra"}))
			tr, err := BuildTraceWithOptions(context.Background(), deps, "Gateway", "infra", "front-door", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if listed.Load() {
				t.Error("the trace read ListenerSets")
			}
			if tr.Verdict != VerdictHealthy || len(tr.Downstream) != 2 || tr.Downstream[1].Resource.Name != "web" || len(tr.Downstream[0].Findings) != 0 {
				t.Errorf("verdict = %s, downstream = %+v", tr.Verdict, tr.Downstream)
			}

			tr = listenerSetTrace(t, nil, "Gateway", "infra", "front-door", gw, listenerSetObject("extra", "True"))
			if f := findingByCode(tr.Downstream[0].Findings, "gateway:listenersets-not-attached"); f == nil || !strings.Contains(f.Message, "team/extra (NotAllowed)") {
				t.Errorf("with every ListenerSet read, Gateway findings = %+v", tr.Downstream[0].Findings)
			}
		})
	}
}

func TestRouteTraceKeepsOnlyTheListenersTheRouteSelects(t *testing.T) {
	ls := listenerSetObject("extra", "True")
	_ = unstructured.SetNestedSlice(ls.Object, []any{
		map[string]any{"name": "a", "port": int64(8443), "protocol": "HTTPS"},
		map[string]any{"name": "b", "port": int64(9443), "protocol": "HTTPS"},
		map[string]any{"name": "c", "port": int64(9444), "protocol": "HTTPS"},
	}, "spec", "listeners")
	pinned := func(key string, value any) map[string]any {
		ref := throughSet("extra")
		ref[key] = value
		return ref
	}
	for _, tc := range []struct {
		name    string
		parents []any
		want    []int32
	}{
		{"whole set", []any{throughSet("extra")}, []int32{8443, 9443, 9444}},
		{"sectionName", []any{pinned("sectionName", "b")}, []int32{9443}},
		{"port", []any{pinned("port", int64(8443))}, []int32{8443}},
		{"two parentRefs", []any{pinned("sectionName", "a"), pinned("port", int64(9444))}, []int32{8443, 9444}},
	} {
		tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", gatewayAllowing("All"), ls, routeWithParents("web", tc.parents...))
		if len(tr.Upstreams) != 1 || !slices.Equal(listenerPorts(tr.Upstreams[0]), tc.want) {
			t.Errorf("%s: upstreams = %+v; want ports %v", tc.name, tr.Upstreams, tc.want)
		}
	}

	tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", gatewayAllowing("All"), ls, routeWithParents("web", pinned("sectionName", "gone")))
	if len(tr.Upstreams) != 1 || !findingCodePresent(tr.Upstreams[0].Findings, "listenerset:no-matching-listener") || len(listenerPorts(tr.Upstreams[0])) != 0 {
		t.Errorf("upstreams = %+v; want the unmatched listener reported", tr.Upstreams)
	}
	tr = listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", gatewayAllowing("All"), ls, routeWithParents("web", pinned("sectionName", "a"), pinned("sectionName", "gone")))
	if len(tr.Upstreams) != 1 || !findingCodePresent(tr.Upstreams[0].Findings, "listenerset:no-matching-listener") ||
		!slices.Equal(listenerPorts(tr.Upstreams[0]), []int32{8443}) {
		t.Errorf("upstreams = %+v; want one listener and the other parentRef reported", tr.Upstreams)
	}
}

// Radar may not list ListenerSets: neither trace may call one missing or the
// inventory whole.
func TestTraceWhereListenerSetsCannotBeRead(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	deps := cr5SetupDenying(t, "listenersets", fake.NewClientset(),
		gatewayAllowing("All"), listenerSetObject("extra", "True"), routeWithParents("web", throughSet("extra")))

	tr, err := BuildTraceWithOptions(context.Background(), deps, "HTTPRoute", "shop", "web", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Upstreams) != 1 || !findingCodePresent(tr.Upstreams[0].Findings, "listenerset:unreadable") || tr.Verdict != VerdictUnknown {
		t.Errorf("route trace: verdict %s, upstreams %+v", tr.Verdict, tr.Upstreams)
	}

	tr, err = BuildTraceWithOptions(context.Background(), deps, "Gateway", "infra", "front-door", Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := findingByCode(tr.Downstream[0].Findings, "trace:attached-routes-incomplete")
	if f == nil || !strings.Contains(f.Message, "every ListenerSet") || strings.Contains(f.Message, "route index") {
		t.Errorf("Gateway trace: incomplete finding = %+v", f)
	}
}

func TestRouteTraceWarnsUnlessItsListenerSetIsProgrammed(t *testing.T) {
	for _, tc := range []struct{ status, code, verdict string }{
		{"True", "", VerdictHealthy},
		{"False", "listenerset:not-programmed", VerdictDegraded},
		{"Unknown", "listenerset:programming-unconfirmed", VerdictDegraded},
		{"", "listenerset:programming-unconfirmed", VerdictDegraded},
	} {
		t.Run("Programmed="+tc.status, func(t *testing.T) {
			ls := listenerSetObject("extra", "True")
			conditions := []any{map[string]any{"type": "Accepted", "status": "True"}}
			if tc.status != "" {
				conditions = append(conditions, map[string]any{"type": "Programmed", "status": tc.status, "reason": "Because", "message": "certificate not found"})
			}
			_ = unstructured.SetNestedSlice(ls.Object, conditions, "status", "conditions")
			tr := listenerSetTrace(t, nil, "HTTPRoute", "shop", "web", gatewayAllowing("All"), ls, routeWithParents("web", throughSet("extra")))
			if len(tr.Upstreams) != 1 {
				t.Fatalf("upstreams = %+v", tr.Upstreams)
			}
			for _, code := range []string{"listenerset:not-programmed", "listenerset:programming-unconfirmed"} {
				f := findingByCode(tr.Upstreams[0].Findings, code)
				if (f != nil) != (code == tc.code) {
					t.Errorf("%s present = %v; findings = %+v", code, f != nil, tr.Upstreams[0].Findings)
				}
				if f == nil {
					continue
				}
				assertShortOpening(t, f)
				if tc.status != "" && !strings.Contains(f.Message, "certificate not found") {
					t.Errorf("message = %q", f.Message)
				}
			}
			if tr.Verdict != tc.verdict {
				t.Errorf("verdict = %s, want %s", tr.Verdict, tc.verdict)
			}
		})
	}
}
