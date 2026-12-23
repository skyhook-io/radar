package vulnerabilities

import (
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/readreason"
)

func listenerSetFor(ns, name, gatewayNS, gatewayName, accepted string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "ListenerSet",
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec":     map[string]any{"parentRef": map[string]any{"name": gatewayName, "namespace": gatewayNS}},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": accepted}}},
	}}
}

func listenerSetParent(ns, name string) map[string]any {
	return map[string]any{"group": "gateway.networking.k8s.io", "kind": "ListenerSet", "name": name, "namespace": ns}
}

// The shop web Service behind a route whose only parent is team's extra
// ListenerSet, itself on infra's public Gateway.
func listenerSetSources(allowedFrom, accepted string) routeSources {
	gw := gateway("infra", "public", true)
	_ = unstructured.SetNestedField(gw.Object, allowedFrom, "spec", "allowedListeners", "namespaces", "from")
	route := httpRoute("shop", "web", "", "", "shop/web")
	_ = unstructured.SetNestedSlice(route.Object, []any{listenerSetParent("team", "extra")}, "spec", "parentRefs")
	return routeSources{
		services:     []*corev1.Service{service("shop", "web", corev1.ServiceTypeClusterIP, map[string]string{"app": "web"})},
		gateways:     []*unstructured.Unstructured{gw},
		listenerSets: []*unstructured.Unstructured{listenerSetFor("team", "extra", "infra", "public", accepted)},
		routes:       []*unstructured.Unstructured{route},
	}
}

func TestExposureThroughAListenerSet(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*routeSources)
		from string
		cond string
		want bool
	}{
		{"attached", nil, "All", "True", true},
		{"allowed by selector, accepted", nil, "Selector", "True", true},
		{"rejected", nil, "All", "False", false},
		{"not decided", nil, "All", "Unknown", false},
		{"Gateway takes only its own namespace", nil, "Same", "True", false},
		{"Gateway takes none", nil, "None", "True", false},
		{"Gateway without an address", func(s *routeSources) { s.gateways = []*unstructured.Unstructured{gateway("infra", "public", false)} }, "All", "True", false},
		{"route rejected on the ListenerSet", func(s *routeSources) {
			s.routes[0].Object["status"] = map[string]any{"parents": []any{map[string]any{
				"parentRef": listenerSetParent("team", "extra"), "conditions": []any{map[string]any{"type": "Accepted", "status": "False"}},
			}}}
		}, "All", "True", false},
		{"a rejection by a Gateway of the same name says nothing here", func(s *routeSources) {
			s.routes[0].Object["status"] = map[string]any{"parents": []any{map[string]any{
				"parentRef": map[string]any{"name": "extra", "namespace": "team"}, "conditions": []any{map[string]any{"type": "Accepted", "status": "False"}},
			}}}
		}, "All", "True", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := listenerSetSources(tc.from, tc.cond)
			if tc.edit != nil {
				tc.edit(&src)
			}
			x := mustIndex(src, nil, nil)
			if got := x.mustRoutes(appPod("shop", "web")); (len(got) == 1) != tc.want {
				t.Errorf("routes = %v, want exposed %v", got, tc.want)
			}
			if gaps := x.gaps(); len(gaps) != 0 {
				t.Errorf("everything was read, yet gaps = %+v", gaps)
			}
		})
	}
}

func TestAnUnknownListenerSetIsAGapNotAnUnexposedWorkload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		unread readreason.Code
		want   readreason.Code
	}{
		{"missing", "", readreason.ObjectNotFound},
		{"not loaded", readreason.KindSyncPending, readreason.KindSyncPending},
		{"not served", readreason.KindUnknown, readreason.KindUnknown},
	} {
		src := listenerSetSources("All", "True")
		src.listenerSets, src.listenerSetsUnread = nil, tc.unread
		x := mustIndex(src, nil, nil)
		gaps := x.gaps()
		if x.mustRoutes(appPod("shop", "web")) != nil || len(gaps) != 1 || gaps[0].Code != tc.want ||
			gaps[0].Kinds.Names[0].Kind != "ListenerSet" || !slices.Equal(gaps[0].Namespaces.Names, []string{"shop"}) {
			t.Errorf("%s: gaps = %+v", tc.name, gaps)
		}

		// Another parent already shows the workload exposed: nothing is unknown.
		parents, _, _ := unstructured.NestedSlice(src.routes[0].Object, "spec", "parentRefs")
		_ = unstructured.SetNestedSlice(src.routes[0].Object, append(parents, map[string]any{"name": "public", "namespace": "infra"}), "spec", "parentRefs")
		x = mustIndex(src, nil, nil)
		if x.mustRoutes(appPod("shop", "web")) == nil || len(x.gaps()) != 0 {
			t.Errorf("%s, with a direct parent: gaps = %+v", tc.name, x.gaps())
		}
	}
}

// A caller who may not read ListenerSets gets one answer whatever exists.
func TestExposureDoesNotTellARestrictedCallerAboutAListenerSet(t *testing.T) {
	noSets := func(group, kind, ns string) bool { return kind != "ListenerSet" }
	attached := mustIndex(listenerSetSources("All", "True"), noSets, nil)
	src := listenerSetSources("All", "True")
	src.listenerSets = nil
	missing := mustIndex(src, noSets, nil)
	a, b := attached.gaps(), missing.gaps()
	if attached.mustRoutes(appPod("shop", "web")) != nil || !reflect.DeepEqual(a, b) || len(a) != 1 || a[0].Code != readreason.UserForbidden {
		t.Fatalf("gaps %+v / %+v", a, b)
	}

	noService := func(group, kind, ns string) bool { return kind != "ListenerSet" && kind != "Service" }
	if gaps := mustIndex(src, noService, nil).gaps(); len(gaps) != 0 {
		t.Fatalf("a namespace whose Services are hidden was named: %+v", gaps)
	}
}

func TestMissingListenerSetIsNoGapWhereItsRouteReachesNoPods(t *testing.T) {
	src := listenerSetSources("All", "True")
	src.listenerSets = nil
	if gaps := mustIndex(src, nil, nil).gaps(); len(gaps) != 1 {
		t.Fatalf("a missing ListenerSet leaves its backend unknown, got %+v", gaps)
	}
	src.services = nil
	if gaps := mustIndex(src, nil, nil).gaps(); len(gaps) != 0 {
		t.Errorf("the backend Service doesn't exist, so nothing is unknown, got %+v", gaps)
	}
}
