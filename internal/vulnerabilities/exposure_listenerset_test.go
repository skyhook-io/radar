package vulnerabilities

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/configrefs"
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

// Read in full, a deleted ListenerSet carries no traffic, as a deleted Gateway
// doesn't: nothing in the namespace reads unknown for it.
func TestADeletedListenerSetLeavesNothingUnknown(t *testing.T) {
	src := listenerSetSources("All", "True")
	src.listenerSets = nil
	src.services = append(src.services, service("shop", "orders", corev1.ServiceTypeClusterIP, map[string]string{"app": "orders"}))
	x := mustIndex(src, nil, nil)
	for _, app := range []string{"web", "orders"} {
		if got := x.mustRoutes(appPod("shop", app)); got != nil {
			t.Errorf("%s: routes = %v", app, got)
		}
	}
	if exposureUnknownIn(&Exposure{Gaps: x.gaps()}, "shop") {
		t.Errorf("gaps = %+v; want none", x.gaps())
	}
}

// A route anywhere the caller can see is read, but a view narrowed to other
// namespaces reads no Services there, and must not name them.
func TestAnUnreadListenerSetNamesNoNamespaceOutsideTheView(t *testing.T) {
	src := listenerSetSources("All", "True")
	src.listenerSets, src.listenerSetsUnread = nil, readreason.RadarForbidden
	src.services = []*corev1.Service{service("billing", "api", corev1.ServiceTypeClusterIP, map[string]string{"app": "api"})}
	if gaps := mustIndex(src, routeVisibility([]string{"shop", "billing"}, nil), nil).gaps(); len(gaps) != 0 {
		t.Errorf("gaps = %+v; want none for a view without shop", gaps)
	}
}

func TestAnUnreadListenerSetIsAGapNotAnUnexposedWorkload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		unread readreason.Code
	}{
		{"not loaded", readreason.KindSyncPending},
		{"Radar can't list them", readreason.RadarForbidden},
	} {
		src := listenerSetSources("All", "True")
		src.listenerSets, src.listenerSetsUnread = nil, tc.unread
		x := mustIndex(src, nil, nil)
		gaps := x.gaps()
		if x.mustRoutes(appPod("shop", "web")) != nil || len(gaps) != 1 || gaps[0].Code != tc.unread ||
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

// Read from the caches: a ListenerSet Radar holds exposes the workload, and
// one it may not list leaves the exposure unknown instead of absent.
func TestReadExposureFollowsListenerSets(t *testing.T) {
	for _, denied := range []bool{false, true} {
		readFromCaches(t, listenerSetSources("All", "True"), denied)
		got, gaps := readExposure(context.Background(), k8s.GetResourceCache(), k8s.GetDynamicResourceCache(), k8s.GetResourceDiscovery(), nil)
		for _, g := range gaps {
			if g.Kinds.Names[0].Group == configrefs.GatewayAPIGroup {
				t.Errorf("denied %v: gap %+v before any route needs the ListenerSet", denied, g)
			}
		}
		x := mustIndex(got, nil, nil)
		routes := x.mustRoutes(appPod("shop", "web"))
		if exposed := len(routes) == 1; exposed == denied {
			t.Errorf("denied %v: routes %v", denied, routes)
		}
		if unread := got.listenerSetsUnread != ""; unread != denied || len(x.linkGaps) > 0 != denied {
			t.Errorf("denied %v: unread %q, gaps %v", denied, got.listenerSetsUnread, x.linkGaps)
		}
		k8s.ResetTestState()
		k8s.ResetTestDynamicState()
	}
}

func readFromCaches(t *testing.T, src routeSources, denyListenerSets bool) {
	t.Helper()
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.ResetTestDynamicState)
	if err := k8s.InitTestResourceCache(fake.NewClientset(src.services[0])); err != nil {
		t.Fatal(err)
	}
	kinds := map[schema.GroupVersionResource]string{}
	var served []k8s.APIResource
	for kind, plural := range map[string]string{"Gateway": "gateways", "HTTPRoute": "httproutes", "ListenerSet": "listenersets"} {
		kinds[schema.GroupVersionResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Resource: plural}] = kind + "List"
		served = append(served, k8s.APIResource{Group: configrefs.GatewayAPIGroup, Version: "v1", Kind: kind, Name: plural, Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}})
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(), kinds)
	for gvr, listKind := range kinds {
		for _, u := range slices.Concat(src.gateways, src.routes, src.listenerSets) {
			if u.GetKind()+"List" != listKind {
				continue
			}
			if _, err := client.Resource(gvr).Namespace(u.GetNamespace()).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if denyListenerSets {
		client.PrependReactor("list", "listenersets", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: configrefs.GatewayAPIGroup, Resource: "listenersets"}, "", nil)
		})
	}
	if err := k8s.InitTestDynamicResourceCache(client, served); err != nil {
		t.Fatal(err)
	}
	dynamic := k8s.GetDynamicResourceCache()
	for gvr, listKind := range kinds {
		if listKind == "ListenerSetList" && denyListenerSets {
			continue
		}
		if err := dynamic.EnsureWatching(gvr); err != nil || !dynamic.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s not synced: %v", gvr.Resource, err)
		}
	}
}
