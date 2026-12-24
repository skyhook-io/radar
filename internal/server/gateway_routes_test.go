package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/configrefs"
)

var (
	gwTestGatewayGVR      = schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: "gateways"}
	gwTestGatewayClassGVR = schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: "gatewayclasses"}
	gwTestHTTPRouteGVR    = schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: "httproutes"}
	gwTestGRPCRouteGVR    = schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: "grpcroutes"}
	gwTestListenerSetGVR  = schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: "listenersets"}
)

func installGatewayRoutesClient(t *testing.T, objects ...runtime.Object) {
	t.Helper()
	var seed []runtime.Object
	var gateways []*unstructured.Unstructured
	for _, obj := range objects {
		if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "Gateway" {
			// client-go's UnsafeGuessKindToResource pluralizes Gateway as "gatewaies",
			// so create Gateways explicitly under the real "gateways" GVR.
			gateways = append(gateways, u)
			continue
		}
		seed = append(seed, obj)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			gwTestGatewayGVR:      "GatewayList",
			gwTestGatewayClassGVR: "GatewayClassList",
			gwTestHTTPRouteGVR:    "HTTPRouteList",
			gwTestGRPCRouteGVR:    "GRPCRouteList",
			gwTestListenerSetGVR:  "ListenerSetList",
		},
		seed...,
	)
	for _, gw := range gateways {
		if _, err := dyn.Resource(gwTestGatewayGVR).Namespace(gw.GetNamespace()).Create(context.Background(), gw, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create Gateway %s/%s: %v", gw.GetNamespace(), gw.GetName(), err)
		}
	}
	resources := []k8s.APIResource{
		{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: "Gateway", Name: "gateways", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: "GatewayClass", Name: "gatewayclasses", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: "HTTPRoute", Name: "httproutes", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: "GRPCRoute", Name: "grpcroutes", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: "ListenerSet", Name: "listenersets", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	// Warm watches synchronously so the relations index holds all seeded objects.
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{gwTestGatewayGVR, gwTestGatewayClassGVR, gwTestHTTPRouteGVR, gwTestGRPCRouteGVR, gwTestListenerSetGVR} {
		if _, err := dc.ListBlocking(gvr, "", 2*time.Second); err != nil {
			t.Fatalf("warm list %s: %v", gvr.Resource, err)
		}
	}
}

func testGatewayClass(name, controller string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": configrefs.GatewayAPIGroup + "/v1",
		"kind":       "GatewayClass",
		"metadata":   map[string]any{"name": name},
		"spec":       map[string]any{"controllerName": controller},
	}}
}

func testGatewayObj(ns, name, className string, listeners []any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": configrefs.GatewayAPIGroup + "/v1",
		"kind":       "Gateway",
		"metadata":   map[string]any{"namespace": ns, "name": name, "generation": int64(1)},
		"spec": map[string]any{
			"gatewayClassName": className,
			"listeners":        listeners,
		},
	}}
}

func testRouteObj(kind, ns, name string, gen int64, parentRefs, statusParents []any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": configrefs.GatewayAPIGroup + "/v1",
		"kind":       kind,
		"metadata":   map[string]any{"namespace": ns, "name": name, "generation": gen},
		"spec":       map[string]any{"parentRefs": parentRefs},
		"status":     map[string]any{"parents": statusParents},
	}}
}

func routeCond(condType, status, reason, message string, obsGen int64) map[string]any {
	m := map[string]any{"type": condType, "status": status}
	if reason != "" {
		m["reason"] = reason
	}
	if message != "" {
		m["message"] = message
	}
	if obsGen > 0 {
		m["observedGeneration"] = obsGen
	}
	return m
}

func gatewayRoutesRequest(namespace, name string, user *auth.User) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("namespace", namespace)
	rctx.URLParams.Add("name", name)
	req := requestWithUser(http.MethodGet, "/api/gateways/"+namespace+"/"+name+"/routes", user)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func decodeGatewayRoutes(t *testing.T, rec *httptest.ResponseRecorder) gatewayRoutesResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	var body gatewayRoutesResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

func TestGatewayRoutesVerdictsRankingAndExclusions(t *testing.T) {
	const ctrl = "traefik.io/gateway-controller"
	gw := testGatewayObj("infra", "edge", "traefik", []any{
		map[string]any{"name": "http", "protocol": "HTTP", "port": int64(8000)},
		map[string]any{"name": "https", "protocol": "HTTPS", "port": int64(8443)},
	})
	gc := testGatewayClass("traefik", ctrl)
	edgeRef := func(section string, port ...int64) map[string]any {
		m := map[string]any{"namespace": "infra", "name": "edge"}
		if section != "" {
			m["sectionName"] = section
		}
		if len(port) > 0 {
			m["port"] = port[0]
		}
		return m
	}

	// Accepted (both Accepted=True and ResolvedRefs=True from active controller).
	web := testRouteObj("HTTPRoute", "shop", "web", 2, []any{edgeRef("https")}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      edgeRef("https"),
			"conditions":     []any{routeCond("Accepted", "True", "Accepted", "", 2), routeCond("ResolvedRefs", "True", "ResolvedRefs", "", 2)},
		},
	})
	// Rejected by active controller.
	partner := testRouteObj("HTTPRoute", "other", "partner", 1, []any{edgeRef("https")}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      edgeRef("https"),
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "namespace not allowed", 1)},
		},
	})
	// Unresolved backend refs.
	api := testRouteObj("GRPCRoute", "shop", "api", 1, []any{edgeRef("https")}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      edgeRef("https"),
			"conditions":     []any{routeCond("Accepted", "True", "Accepted", "", 1), routeCond("ResolvedRefs", "False", "BackendNotFound", "service missing", 1)},
		},
	})
	// Pending: Accepted=True without confirmed ResolvedRefs=True.
	pending := testRouteObj("HTTPRoute", "shop", "pending", 1, []any{edgeRef("http")}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      edgeRef("http"),
			"conditions":     []any{routeCond("Accepted", "True", "Accepted", "", 1)},
		},
	})
	// Pending (superseded): status written for superseded generation 1 while route is gen 2.
	stale := testRouteObj("HTTPRoute", "shop", "stale", 2, []any{edgeRef("http")}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      edgeRef("http"),
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "old", 1)},
		},
	})
	// Unreported: no controller has written any status entry for this parentRef yet.
	unreported := testRouteObj("HTTPRoute", "shop", "unreported", 1, []any{edgeRef("http")}, nil)
	// ListenerSet-only route must be excluded from direct Gateway routes.
	ls := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": configrefs.GatewayAPIGroup + "/v1",
		"kind":       "ListenerSet",
		"metadata":   map[string]any{"namespace": "infra", "name": "extra"},
		"spec":       map[string]any{"parentRef": map[string]any{"name": "edge"}},
	}}
	viaLS := testRouteObj("HTTPRoute", "shop", "via-ls", 1, []any{
		map[string]any{"group": configrefs.GatewayAPIGroup, "kind": "ListenerSet", "namespace": "infra", "name": "extra"},
	}, nil)

	installGatewayRoutesClient(t, gw, gc, web, partner, api, pending, stale, unreported, ls, viaLS)

	rec := httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge", nil))
	body := decodeGatewayRoutes(t, rec)

	if body.Total != 6 || len(body.Routes) != 6 || body.Truncated {
		t.Fatalf("got total=%d len=%d truncated=%v, want 6 routes: %+v", body.Total, len(body.Routes), body.Truncated, body.Routes)
	}
	wantOrder := []struct{ name, state string }{
		{"partner", "rejected"},
		{"api", "unresolved"},
		{"pending", "pending"},
		{"stale", "pending"},
		{"unreported", "unreported"},
		{"web", "accepted"},
	}
	for i, w := range wantOrder {
		if body.Routes[i].Route.Name != w.name || body.Routes[i].State != w.state {
			t.Errorf("row[%d] = (%s, %s), want (%s, %s)", i, body.Routes[i].Route.Name, body.Routes[i].State, w.name, w.state)
		}
	}
	if body.Routes[3].Reason != "" || body.Routes[3].Message != "" {
		t.Errorf("stale superseded route leaked old reason/message: %+v", body.Routes[3])
	}
}

func TestGatewayRoutesControllerSelectionAndDisagreement(t *testing.T) {
	gw := testGatewayObj("infra", "edge", "active-class", []any{
		map[string]any{"name": "https", "protocol": "HTTPS", "port": int64(8443)},
	})
	gc := testGatewayClass("active-class", "active.example/gw")
	ref := map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https"}

	// Former controller rejected, active controller accepted -> active wins.
	switched := testRouteObj("HTTPRoute", "shop", "switched", 1, []any{ref}, []any{
		map[string]any{
			"controllerName": "former.example/gw",
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "False", "OldError", "", 1)},
		},
		map[string]any{
			"controllerName": "active.example/gw",
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
		},
	})
	// Active controller has not reported yet; former controller must NOT fill in.
	onlyFormer := testRouteObj("HTTPRoute", "shop", "only-former", 1, []any{ref}, []any{
		map[string]any{
			"controllerName": "former.example/gw",
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
		},
	})

	installGatewayRoutesClient(t, gw, gc, switched, onlyFormer)

	rec := httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge", nil))
	body := decodeGatewayRoutes(t, rec)

	byName := map[string]string{}
	for _, r := range body.Routes {
		byName[r.Route.Name] = r.State
	}
	if byName["switched"] != "accepted" {
		t.Errorf("switched state = %q, want accepted", byName["switched"])
	}
	if byName["only-former"] != "unreported" {
		t.Errorf("only-former state = %q, want unreported (former controller must not fill in)", byName["only-former"])
	}

	// Without a readable GatewayClass, disagreeing current controllers produce unknown.
	gwNoClass := testGatewayObj("infra", "edge-noclass", "missing-class", []any{
		map[string]any{"name": "https", "protocol": "HTTPS", "port": int64(8443)},
	})
	ref2 := map[string]any{"namespace": "infra", "name": "edge-noclass", "sectionName": "https"}
	disagree := testRouteObj("HTTPRoute", "shop", "disagree", 1, []any{ref2}, []any{
		map[string]any{
			"controllerName": "a.example/gw",
			"parentRef":      ref2,
			"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
		},
		map[string]any{
			"controllerName": "b.example/gw",
			"parentRef":      ref2,
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "", 1)},
		},
	})
	// Multiple reports from the same controller must reduce per controllerName
	// rather than flagging ConflictingControllers when GatewayClass is unreadable.
	sameCtrl := testRouteObj("HTTPRoute", "shop", "same-ctrl", 1, []any{ref2}, []any{
		map[string]any{
			"controllerName": "single.example/gw",
			"parentRef":      ref2,
			"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
		},
		map[string]any{
			"controllerName": "single.example/gw",
			"parentRef":      ref2,
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "", 1)},
		},
	})
	installGatewayRoutesClient(t, gwNoClass, disagree, sameCtrl)
	rec = httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge-noclass", nil))
	body = decodeGatewayRoutes(t, rec)
	byName2 := map[string]gatewayRouteVerdictRow{}
	for _, r := range body.Routes {
		byName2[r.Route.Name] = r
	}
	if r := byName2["disagree"]; r.State != "unknown" || r.Reason != "ConflictingControllers" {
		t.Fatalf("disagreeing controllers = %+v, want unknown/ConflictingControllers", r)
	}
	if r := byName2["same-ctrl"]; r.State != "rejected" || r.Reason != "NotAllowedByListeners" {
		t.Fatalf("single controller duplicate reports = %+v, want rejected/NotAllowedByListeners", r)
	}
}

func TestGatewayRoutesPortOnlyExpansionAndCombinedSectionPort(t *testing.T) {
	const ctrl = "traefik.io/gateway-controller"
	gw := testGatewayObj("infra", "edge", "traefik", []any{
		map[string]any{"name": "http", "protocol": "HTTP", "port": int64(8000)},
		map[string]any{"name": "https-a", "protocol": "HTTPS", "port": int64(8443)},
		map[string]any{"name": "https-b", "protocol": "HTTPS", "port": int64(8443)},
	})
	gc := testGatewayClass("traefik", ctrl)

	// Port-only aggregate report stays port-scoped (listener == "", port == 8443).
	portAgg := testRouteObj("HTTPRoute", "shop", "port-agg", 2, []any{
		map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
	}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
			"conditions":     []any{routeCond("Accepted", "True", "", "", 2), routeCond("ResolvedRefs", "True", "", "", 2)},
		},
	})

	// Port-only declaration with current named-listener status expands to that listener
	// only when its declared port matches 8443 (the http:8000 status entry is ignored).
	portExpanded := testRouteObj("HTTPRoute", "shop", "port-expanded", 2, []any{
		map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
	}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https-a"},
			"conditions":     []any{routeCond("Accepted", "True", "", "", 2), routeCond("ResolvedRefs", "True", "", "", 2)},
		},
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "sectionName": "http"},
			"conditions":     []any{routeCond("Accepted", "True", "", "", 2), routeCond("ResolvedRefs", "True", "", "", 2)},
		},
	})

	// Port-only ref with BOTH an accepted aggregate report AND a rejected named-listener
	// report emits both rows so the aggregate acceptance cannot hide the rejection.
	portMixed := testRouteObj("HTTPRoute", "shop", "port-mixed", 2, []any{
		map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
	}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
			"conditions":     []any{routeCond("Accepted", "True", "", "", 2), routeCond("ResolvedRefs", "True", "", "", 2)},
		},
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https-b"},
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "denied on https-b", 2)},
		},
	})

	// Unscoped ref with a current port-only report (port 8443) and a mismatched-port
	// named report (https-a with port 443) emits only the port-scoped 8443 row.
	unscopedPort := testRouteObj("HTTPRoute", "shop", "unscoped-port", 2, []any{
		map[string]any{"namespace": "infra", "name": "edge"},
	}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "port": int64(8443)},
			"conditions":     []any{routeCond("Accepted", "True", "", "", 2), routeCond("ResolvedRefs", "True", "", "", 2)},
		},
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https-a", "port": int64(443)},
			"conditions":     []any{routeCond("Accepted", "False", "NoMatchingParent", "", 2)},
		},
	})

	// Combined sectionName + mismatched port preserves both fields so UI marks it missing.
	both := testRouteObj("HTTPRoute", "shop", "both", 1, []any{
		map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https-a", "port": int64(9999)},
	}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https-a", "port": int64(9999)},
			"conditions":     []any{routeCond("Accepted", "False", "NoMatchingParent", "", 1)},
		},
	})

	installGatewayRoutesClient(t, gw, gc, portAgg, portExpanded, portMixed, unscopedPort, both)
	rec := httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge", nil))
	body := decodeGatewayRoutes(t, rec)

	byName := map[string][]gatewayRouteVerdictRow{}
	for _, r := range body.Routes {
		byName[r.Route.Name] = append(byName[r.Route.Name], r)
	}
	if rows := byName["port-agg"]; len(rows) != 1 || rows[0].Listener != "" || rows[0].Port == nil || *rows[0].Port != 8443 || rows[0].State != "accepted" {
		t.Errorf("port-agg = %+v, want 1 row listener='' port=8443 accepted", rows)
	}
	if rows := byName["port-expanded"]; len(rows) != 1 || rows[0].Listener != "https-a" || rows[0].Port == nil || *rows[0].Port != 8443 || rows[0].State != "accepted" {
		t.Errorf("port-expanded = %+v, want 1 row listener='https-a' port=8443 accepted", rows)
	}
	if rows := byName["port-mixed"]; len(rows) != 2 ||
		rows[0].Listener != "https-b" || rows[0].State != "rejected" ||
		rows[1].Listener != "" || rows[1].Port == nil || *rows[1].Port != 8443 || rows[1].State != "accepted" {
		t.Errorf("port-mixed = %+v, want rejected https-b + accepted port 8443 rows", rows)
	}
	if rows := byName["unscoped-port"]; len(rows) != 1 || rows[0].Listener != "" || rows[0].Port == nil || *rows[0].Port != 8443 || rows[0].State != "accepted" {
		t.Errorf("unscoped-port = %+v, want 1 port-scoped 8443 row (mismatched-port named report ignored)", rows)
	}
	if rows := byName["both"]; len(rows) != 1 || rows[0].Listener != "https-a" || rows[0].Port == nil || *rows[0].Port != 9999 || rows[0].State != "rejected" {
		t.Errorf("both = %+v, want 1 row listener='https-a' port=9999 rejected", rows)
	}
}

func TestGatewayRoutesRanksFailuresBeforeResponseCap(t *testing.T) {
	const ctrl = "traefik.io/gateway-controller"
	gw := testGatewayObj("infra", "edge", "traefik", []any{
		map[string]any{"name": "https", "protocol": "HTTPS", "port": int64(8443)},
	})
	gc := testGatewayClass("traefik", ctrl)
	ref := map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https"}

	objs := []runtime.Object{gw, gc}
	for i := 0; i < 109; i++ {
		objs = append(objs, testRouteObj("HTTPRoute", "shop", fmt.Sprintf("aaa-%03d", i), 1, []any{ref}, []any{
			map[string]any{
				"controllerName": ctrl,
				"parentRef":      ref,
				"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
			},
		}))
	}
	objs = append(objs, testRouteObj("HTTPRoute", "zzz", "zzz-rejected", 1, []any{ref}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "", 1)},
		},
	}))

	installGatewayRoutesClient(t, objs...)
	rec := httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge", nil))
	body := decodeGatewayRoutes(t, rec)

	if body.Total != 110 || len(body.Routes) != gatewayRoutesResponseLimit || !body.Truncated {
		t.Fatalf("total=%d len=%d truncated=%v, want 110 / %d / true", body.Total, len(body.Routes), body.Truncated, gatewayRoutesResponseLimit)
	}
	if body.Routes[0].Route.Name != "zzz-rejected" || body.Routes[0].State != "rejected" {
		t.Fatalf("first row = %+v, want zzz-rejected ranked ahead of accepted routes before cap", body.Routes[0])
	}
}

func TestGatewayRoutesDeniedMatchingRouteLeavesResponseUnchanged(t *testing.T) {
	const ctrl = "traefik.io/gateway-controller"
	gw := testGatewayObj("infra", "edge", "traefik", []any{
		map[string]any{"name": "https", "protocol": "HTTPS", "port": int64(8443)},
	})
	gc := testGatewayClass("traefik", ctrl)
	ref := map[string]any{"namespace": "infra", "name": "edge", "sectionName": "https"}
	visible := testRouteObj("HTTPRoute", "shop", "web", 1, []any{ref}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "True", "", "", 1), routeCond("ResolvedRefs", "True", "", "", 1)},
		},
	})
	hidden := testRouteObj("HTTPRoute", "secret", "private-route", 1, []any{ref}, []any{
		map[string]any{
			"controllerName": ctrl,
			"parentRef":      ref,
			"conditions":     []any{routeCond("Accepted", "False", "NotAllowedByListeners", "", 1)},
		},
	})

	newRestrictedServer := func() (*Server, *auth.User) {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		user := &auth.User{Username: "alice"}
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"infra", "shop"}}
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "gateways", "infra", true)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "httproutes", "", false)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "httproutes", "shop", true)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "httproutes", "infra", false)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "grpcroutes", "", false)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "grpcroutes", "shop", false)
		perms.SetCanI("list", configrefs.GatewayAPIGroup, "grpcroutes", "infra", false)
		perms.SetCanI("get", configrefs.GatewayAPIGroup, "gatewayclasses", "", true)
		s.seedUserPerms(user.Username, nil, perms)
		return s, user
	}

	// Run 1: no matching route exists in denied namespace "secret".
	installGatewayRoutesClient(t, gw, gc, visible)
	s1, u1 := newRestrictedServer()
	rec1 := httptest.NewRecorder()
	s1.handleGatewayRoutes(rec1, gatewayRoutesRequest("infra", "edge", u1))
	body1 := decodeGatewayRoutes(t, rec1)
	if !body1.Coverage.Restricted || body1.Total != 1 || body1.Routes[0].Route.Name != "web" {
		t.Fatalf("without hidden route: %+v", body1)
	}
	raw1, _ := json.Marshal(body1)

	// Run 2: add a denied matching route in unreadable namespace "secret".
	installGatewayRoutesClient(t, gw, gc, visible, hidden)
	s2, u2 := newRestrictedServer()
	rec2 := httptest.NewRecorder()
	s2.handleGatewayRoutes(rec2, gatewayRoutesRequest("infra", "edge", u2))
	body2 := decodeGatewayRoutes(t, rec2)
	raw2, _ := json.Marshal(body2)

	if string(raw1) != string(raw2) {
		t.Fatalf("adding a denied route changed response:\nwithout: %s\nwith:    %s", raw1, raw2)
	}
}

func TestGatewayRoutesDeniesUnreadableGatewayNamespaceAndNotFound(t *testing.T) {
	gw := testGatewayObj("infra", "edge", "traefik", nil)
	installGatewayRoutesClient(t, gw)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	user := &auth.User{Username: "bob"}
	s.seedUserPerms(user.Username, nil, &auth.UserPermissions{AllowedNamespaces: []string{"other"}})
	rec := httptest.NewRecorder()
	s.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "edge", user))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("denied gateway namespace status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	testServerSrv.handleGatewayRoutes(rec, gatewayRoutesRequest("infra", "missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing gateway status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}
