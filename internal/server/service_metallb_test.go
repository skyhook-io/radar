package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func testMetalLBStatus(kind, name, service, node string, extra map[string]any) *unstructured.Unstructured {
	status := map[string]any{"node": node, "serviceName": service, "serviceNamespace": "team"}
	for k, v := range extra {
		status[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "metallb.io/v1beta1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": "metallb-system", "labels": map[string]any{
			"metallb.io/service-name": service, "metallb.io/service-namespace": "team",
		}},
		"status": status,
	}}
}

func installMetalLBClient(t *testing.T, kinds []string, objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	plurals := map[string]string{"ServiceL2Status": "servicel2statuses", "ServiceBGPStatus": "servicebgpstatuses", "IPAddressPool": "ipaddresspools"}
	lists := map[schema.GroupVersionResource]string{}
	var resources []k8s.APIResource
	for _, kind := range kinds {
		lists[schema.GroupVersionResource{Group: metalLBGroup, Version: "v1beta1", Resource: plurals[kind]}] = kind + "List"
		resources = append(resources, k8s.APIResource{Group: metalLBGroup, Version: "v1beta1", Kind: kind, Name: plurals[kind], Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	return dyn
}

func getMetalLBAnnouncements(t *testing.T, s *Server, user *auth.User) (metalLBAnnouncementsResponse, int) {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("namespace", "team")
	rctx.URLParams.Add("name", "web")
	req := requestWithUser(http.MethodGet, "/api/services/team/web/metallb-announcements", user)
	rec := httptest.NewRecorder()
	s.handleServiceMetalLBAnnouncements(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
	var body metalLBAnnouncementsResponse
	if rec.Code == http.StatusOK {
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
	}
	return body, rec.Code
}

// installMetalLBClientWithPool also watches a pool in metallb-system.
func installMetalLBClientWithPool(t *testing.T, objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	pool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "metallb.io/v1beta1", "kind": "IPAddressPool",
		"metadata": map[string]any{"name": "small", "namespace": "metallb-system"},
	}}
	dyn := installMetalLBClient(t, append([]string{"IPAddressPool"}, bothMetalLBStatusKinds...), append(objects, pool)...)
	dynamic := k8s.GetDynamicResourceCache()
	if err := dynamic.EnsureWatching(metalLBPoolGVR); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); !dynamic.IsSynced(metalLBPoolGVR); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("pools did not sync")
		}
	}
	return dyn
}

var bothMetalLBStatusKinds = []string{"ServiceL2Status", "ServiceBGPStatus"}

func TestServiceMetalLBAnnouncementsListsAnnouncingNodes(t *testing.T) {
	installMetalLBClient(t, bothMetalLBStatusKinds,
		testMetalLBStatus("ServiceL2Status", "l2-a", "web", "node-a", map[string]any{"interfaces": []any{map[string]any{"name": "eth0"}}}),
		testMetalLBStatus("ServiceL2Status", "l2-b", "other", "node-b", nil),
		testMetalLBStatus("ServiceBGPStatus", "bgp-c", "web", "node-c", map[string]any{"peers": []any{"tor"}}),
		testMetalLBStatus("ServiceBGPStatus", "bgp-b", "web", "node-b", map[string]any{"peers": []any{"tor"}}),
	)
	body, _ := getMetalLBAnnouncements(t, testServerSrv, nil)
	want := []metalLBAnnouncement{
		{Mode: "layer2", Node: "node-a", Interfaces: []string{"eth0"}},
		{Mode: "bgp", Node: "node-b", Peers: []string{"tor"}},
		{Mode: "bgp", Node: "node-c", Peers: []string{"tor"}},
	}
	if !reflect.DeepEqual(body.Items, want) || len(body.Gaps) != 0 {
		t.Fatalf("got %+v, want items %+v and no gaps", body, want)
	}
}

func TestServiceMetalLBAnnouncementsSeparatesNoneFromUnknown(t *testing.T) {
	installMetalLBClient(t, bothMetalLBStatusKinds)
	if body, _ := getMetalLBAnnouncements(t, testServerSrv, nil); body.Items == nil || len(body.Items) != 0 || len(body.Gaps) != 0 {
		t.Fatalf("a complete read with no reports = %+v, want empty and no gaps", body)
	}

	dyn := installMetalLBClient(t, []string{"ServiceL2Status"})
	dyn.PrependReactor("list", "servicel2statuses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: metalLBGroup, Resource: "servicel2statuses"}, "", nil)
	})
	body, _ := getMetalLBAnnouncements(t, testServerSrv, nil)
	want := []metalLBAnnouncementGap{{Mode: "layer2", Reason: readreason.RadarForbidden}, {Mode: "bgp", Reason: readreason.KindUnknown}}
	if !reflect.DeepEqual(body.Gaps, want) {
		t.Fatalf("gaps = %+v, want %+v", body.Gaps, want)
	}
}

func TestServiceMetalLBAnnouncementsUsesTheCallersAccess(t *testing.T) {
	user := &auth.User{Username: "alice"}
	server := func(namespaces []string, inMetalLB bool) *Server {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: namespaces}
		for _, resource := range []string{"servicel2statuses", "servicebgpstatuses"} {
			perms.SetCanI("list", metalLBGroup, resource, "", false)
			perms.SetCanI("list", metalLBGroup, resource, "metallb-system", inMetalLB)
		}
		s.seedUserPerms(user.Username, nil, perms)
		return s
	}
	report := testMetalLBStatus("ServiceL2Status", "l2-a", "web", "node-a", nil)
	denied := []metalLBAnnouncementGap{{Mode: "layer2", Reason: readreason.UserForbidden}, {Mode: "bgp", Reason: readreason.UserForbidden}}

	installMetalLBClient(t, bothMetalLBStatusKinds, report)
	withReport, _ := getMetalLBAnnouncements(t, server([]string{"team"}, false), user)
	if len(withReport.Items) != 0 || !reflect.DeepEqual(withReport.Gaps, denied) {
		t.Fatalf("denied caller got %+v", withReport)
	}
	if body, _ := getMetalLBAnnouncements(t, server([]string{"team"}, true), user); len(body.Items) != 1 || body.Items[0].Node != "node-a" {
		t.Fatalf("caller who can list the statuses got %+v", body)
	}
	if _, code := getMetalLBAnnouncements(t, server([]string{"other"}, true), user); code != http.StatusForbidden {
		t.Fatalf("caller without the Service's namespace got %d, want 403", code)
	}

	installMetalLBClient(t, bothMetalLBStatusKinds)
	if without, _ := getMetalLBAnnouncements(t, server([]string{"team"}, false), user); !reflect.DeepEqual(without, withReport) {
		t.Fatalf("a hidden report changed the answer: %+v, without it %+v", withReport, without)
	}
}

func TestServiceMetalLBAnnouncementsNoReportWithAccessOnlyToMetalLB(t *testing.T) {
	installMetalLBClientWithPool(t)

	user := &auth.User{Username: "alice"}
	for _, allowed := range []bool{true, false} {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team"}}
		for _, resource := range []string{"servicel2statuses", "servicebgpstatuses"} {
			perms.SetCanI("list", metalLBGroup, resource, "", false)
			perms.SetCanI("list", metalLBGroup, resource, "metallb-system", allowed)
		}
		s.seedUserPerms(user.Username, nil, perms)
		body, _ := getMetalLBAnnouncements(t, s, user)
		if wantGaps := map[bool]int{true: 0, false: 2}[allowed]; len(body.Items) != 0 || len(body.Gaps) != wantGaps {
			t.Errorf("access %v: got %+v, want %d gaps", allowed, body, wantGaps)
		}
	}
}

func TestServiceMetalLBAnnouncementsWhenRadarReadsOnlyMetalLBsNamespace(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		dyn := installMetalLBClientWithPool(t, testMetalLBStatus("ServiceL2Status", "l2-a", "web", "node-a", nil))
		dyn.PrependReactor("list", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.GetResource().Resource == "ipaddresspools" || allowed && action.GetNamespace() == "metallb-system" {
				return false, nil, nil
			}
			return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", nil)
		})
		body, _ := getMetalLBAnnouncements(t, testServerSrv, nil)
		want := metalLBAnnouncementsResponse{Items: []metalLBAnnouncement{{Mode: "layer2", Node: "node-a"}}, Gaps: []metalLBAnnouncementGap{}}
		if !allowed {
			want = metalLBAnnouncementsResponse{Items: []metalLBAnnouncement{}, Gaps: []metalLBAnnouncementGap{{Mode: "layer2", Reason: readreason.RadarForbidden}, {Mode: "bgp", Reason: readreason.RadarForbidden}}}
		}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("MetalLB namespace readable %v: got %+v, want %+v", allowed, body, want)
		}
	}
}
