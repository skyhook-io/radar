package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/architecture"
)

func TestArchPodReadScope_RequiresBothListAndGet(t *testing.T) {
	env := newAuthTestServer(t)

	// User with ONLY list pods (no get pods) must be denied pod-derived signals.
	listOnly := &auth.UserPermissions{AllowedNamespaces: []string{"app"}}
	listOnly.SetCanI("list", "", "pods", "app", true)
	listOnly.SetCanI("get", "", "pods", "app", false)
	env.srv.seedUserPerms("list-only", nil, listOnly)

	req := httptest.NewRequest("GET", "/api/architecture?namespaces=app&signals=1", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "list-only"}))
	cw, readable := env.srv.archPodReadScope(req, []string{"app"})
	if cw || len(readable) != 0 {
		t.Fatalf("list-only user must not pass archPodReadScope: clusterWide=%v readable=%v", cw, readable)
	}

	// User with both list + get pods in ns "a" only (denied in "b").
	partial := &auth.UserPermissions{AllowedNamespaces: []string{"a", "b"}}
	partial.SetCanI("list", "", "pods", "a", true)
	partial.SetCanI("get", "", "pods", "a", true)
	partial.SetCanI("list", "", "pods", "b", true)
	partial.SetCanI("get", "", "pods", "b", false)
	env.srv.seedUserPerms("partial", nil, partial)

	req2 := httptest.NewRequest("GET", "/api/architecture?namespaces=a,b&signals=1", nil)
	req2 = req2.WithContext(auth.ContextWithUser(req2.Context(), &auth.User{Username: "partial"}))
	cw2, readable2 := env.srv.archPodReadScope(req2, []string{"a", "b"})
	if cw2 || len(readable2) != 1 || readable2[0] != "a" {
		t.Fatalf("expected only namespace 'a' authorized, got clusterWide=%v readable=%v", cw2, readable2)
	}
}

func TestWriteArchitectureJSON_ETagAnd304(t *testing.T) {
	srv := &Server{}
	g1 := &architecture.Graph{
		Nodes: []architecture.Node{
			{ID: "wl/shop/Deployment/api", Name: "api", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerService, Status: "healthy"},
		},
		GeneratedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
	}

	// 1. Initial 200 OK sets ETag, private Cache-Control, and connection/auth Vary.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	srv.writeArchitectureJSON(rec1, req1, g1, "", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `W/"arch-`) {
		t.Fatalf("expected weak arch ETag, got %q", etag1)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}
	if vary := rec1.Header().Get("Vary"); !strings.Contains(vary, "X-Radar-Connection") {
		t.Fatalf("expected Vary to include X-Radar-Connection, got %q", vary)
	}
	if rec1.Body.Len() == 0 {
		t.Fatalf("expected JSON body on 200 OK")
	}

	// 2. Identical snapshot with a later GeneratedAt produces the exact same ETag and 304 Not Modified.
	g2 := *g1
	g2.GeneratedAt = g1.GeneratedAt.Add(30 * time.Second)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req2.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec2, req2, &g2, "", nil)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for unchanged graph, got %d", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304 Not Modified, got %d bytes", rec2.Body.Len())
	}

	// Strong-quoted tag form in If-None-Match also matches under RFC 9110 weak comparison.
	recWeak := httptest.NewRecorder()
	reqWeak := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	reqWeak.Header.Set("If-None-Match", `"other", `+strings.TrimPrefix(etag1, "W/"))
	srv.writeArchitectureJSON(recWeak, reqWeak, &g2, "", nil)
	if recWeak.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for weak-equivalent If-None-Match, got %d", recWeak.Code)
	}

	// 3. Topology change yields a fresh ETag and 200 OK even when old If-None-Match is sent.
	g3 := *g1
	g3.Nodes = append(append([]architecture.Node(nil), g1.Nodes...), architecture.Node{
		ID: "wl/shop/Deployment/db", Name: "db", Namespace: "shop", Kind: "Deployment", Layer: architecture.LayerData, Status: "healthy",
	})
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/api/architecture", nil)
	req3.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureJSON(rec3, req3, &g3, "", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when graph changed, got %d", rec3.Code)
	}
	if etag3 := rec3.Header().Get("ETag"); etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected new ETag on topology change, got %q (prev %q)", etag3, etag1)
	}
}

func TestQuantizeArchSince(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 15 * time.Minute},
		{"invalid", 15 * time.Minute},
		{"2m", 5 * time.Minute},
		{"5m", 5 * time.Minute},
		{"10m", 15 * time.Minute},
		{"45m", time.Hour},
		{"3h", 6 * time.Hour},
		{"12h", 24 * time.Hour},
		{"48h", 24 * time.Hour},
	}
	for _, tc := range cases {
		if got := quantizeArchSince(tc.in); got != tc.want {
			t.Fatalf("quantizeArchSince(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestWriteArchitectureEndpointsJSON_ETagAnd304(t *testing.T) {
	srv := &Server{}
	ep1 := &architecture.EndpointsResponse{
		Entries: []architecture.EndpointEntry{
			{Host: "api.acme.io", Port: 443, Protocol: "HTTPS", Kind: "Ingress", Namespace: "shop", Name: "shop-ing"},
		},
		Outbound:        []architecture.OutboundEndpoint{},
		CloudIdentities: []architecture.CloudIdentityRef{},
		Domains:         []architecture.DomainSummary{},
		Coverage:        architecture.EndpointsCoverage{ServicesComplete: true, WorkloadsComplete: true, ServiceAccountsComplete: true, TrafficStatus: "not_requested"},
		GeneratedAt:     time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
	}

	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	srv.writeArchitectureEndpointsJSON(rec1, req1, ep1, "", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `W/"arch-ep-`) {
		t.Fatalf("expected weak arch-ep ETag, got %q", etag1)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}

	// Identical payload with later GeneratedAt -> 304 Not Modified.
	ep2 := *ep1
	ep2.GeneratedAt = ep1.GeneratedAt.Add(time.Minute)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	req2.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureEndpointsJSON(rec2, req2, &ep2, "", nil)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for unchanged endpoints, got %d", rec2.Code)
	}

	// Changing outbound produces fresh ETag and 200 OK.
	ep3 := *ep1
	ep3.Outbound = []architecture.OutboundEndpoint{{Host: "api.stripe.com", Port: 443, HostScope: "public", Provider: "Stripe"}}
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	req3.Header.Set("If-None-Match", etag1)
	srv.writeArchitectureEndpointsJSON(rec3, req3, &ep3, "", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when endpoints changed, got %d", rec3.Code)
	}
	if etag3 := rec3.Header().Get("ETag"); etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected fresh ETag on change, got %q (prev %q)", etag3, etag1)
	}
}

func TestHandleArchitectureEndpoints_RBACAndDefaults(t *testing.T) {
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	replicas := int32(1)
	if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "secret-ns"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
					Spec: corev1.PodSpec{
						ServiceAccountName: "api-sa",
						Containers: []corev1.Container{{
							Name:  "api",
							Image: "acme/api:v1",
							Env:   []corev1.EnvVar{{Name: "PAYMENTS_API_URL", Value: "https://api.prod.acme.io"}},
						}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1},
		},
		&corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "api-sa",
				Namespace:   "shop",
				Annotations: map[string]string{"eks.amazonaws.com/role-arn": "arn:aws:iam::123456789012:role/shop-api"},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "hidden", Namespace: "secret-ns"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "hidden"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "hidden"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "hidden",
							Image: "acme/hidden:v1",
							Env:   []corev1.EnvVar{{Name: "SECRET_API_URL", Value: "https://secret.acme.io"}},
						}},
					},
				},
			},
		},
	)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	env := newAuthTestServer(t)

	// 1. User with NO namespace access gets empty inventory + unavailable coverage.
	noAccess := &auth.UserPermissions{AllowedNamespaces: []string{}}
	env.srv.seedUserPerms("nobody", nil, noAccess)
	req0 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	req0.Header.Set("X-Forwarded-User", "nobody")
	rec0 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec0, req0)
	if rec0.Code != http.StatusOK {
		t.Fatalf("expected 200 for no-access user, got %d: %s", rec0.Code, rec0.Body.String())
	}
	var resp0 architecture.EndpointsResponse
	if err := json.Unmarshal(rec0.Body.Bytes(), &resp0); err != nil {
		t.Fatalf("decode resp0: %v", err)
	}
	if len(resp0.Entries) != 0 || len(resp0.Outbound) != 0 || len(resp0.CloudIdentities) != 0 {
		t.Fatalf("no-access user must receive empty inventory, got %+v", resp0)
	}
	if resp0.Coverage.ServicesComplete || resp0.Coverage.WorkloadsComplete || resp0.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected incomplete coverage for no-access user, got %+v", resp0.Coverage)
	}

	// 2. Scoped user in "shop" WITHOUT ServiceAccount read gets shop outbound only, default trafficStatus=not_requested, and NO IRSA role.
	shopNoSA := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	shopNoSA.SetCanI("list", "", "serviceaccounts", "shop", false)
	env.srv.seedUserPerms("shop-reader", nil, shopNoSA)
	req1 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	req1.Header.Set("X-Forwarded-User", "shop-reader")
	rec1 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 for shop-reader, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var resp1 architecture.EndpointsResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if resp1.Coverage.TrafficStatus != "not_requested" {
		t.Fatalf("expected default includeTraffic=false (trafficStatus=not_requested), got %q", resp1.Coverage.TrafficStatus)
	}
	if resp1.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected ServiceAccountsComplete=false when SA list is denied")
	}
	if len(resp1.Outbound) != 1 || resp1.Outbound[0].Host != "api.prod.acme.io" {
		t.Fatalf("expected only shop outbound api.prod.acme.io (no secret-ns leak), got %+v", resp1.Outbound)
	}
	if len(resp1.CloudIdentities) != 0 {
		t.Fatalf("expected zero SA cloud identities when SA read denied, got %+v", resp1.CloudIdentities)
	}

	// 3. Scoped user in "shop" WITH ServiceAccount read gets the IRSA role.
	shopWithSA := &auth.UserPermissions{AllowedNamespaces: []string{"shop"}}
	shopWithSA.SetCanI("list", "", "serviceaccounts", "shop", true)
	env.srv.seedUserPerms("shop-sa-reader", nil, shopWithSA)
	req2 := httptest.NewRequest(http.MethodGet, "/api/architecture/endpoints", nil)
	req2.Header.Set("X-Forwarded-User", "shop-sa-reader")
	rec2 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for shop-sa-reader, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 architecture.EndpointsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if !resp2.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected ServiceAccountsComplete=true when SA list allowed, got %+v", resp2.Coverage)
	}
	if len(resp2.CloudIdentities) != 1 || resp2.CloudIdentities[0].Kind != "aws_iam_role" {
		t.Fatalf("expected aws_iam_role cloud identity, got %+v", resp2.CloudIdentities)
	}
}

func TestParseBoolQueryParam(t *testing.T) {
	cases := []struct {
		raw        string
		defaultVal bool
		want       bool
	}{
		{"", true, true},
		{"", false, false},
		{"true", false, true},
		{"1", false, true},
		{"YES", false, true},
		{"false", true, false},
		{"0", true, false},
		{"no", true, false},
		{"garbage", true, true},
		{"garbage", false, false},
	}
	for _, tc := range cases {
		if got := parseBoolQueryParam(tc.raw, tc.defaultVal); got != tc.want {
			t.Errorf("parseBoolQueryParam(%q, %v) = %v, want %v", tc.raw, tc.defaultVal, got, tc.want)
		}
	}
}
