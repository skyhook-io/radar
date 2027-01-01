package server

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestServicePodCounts(t *testing.T) {
	objects := testNamespaces("shop", "billing", "private")
	for _, ns := range []string{"shop", "billing", "private"} {
		labels := map[string]string{"app": "web"}
		objects = append(objects,
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns}, Spec: corev1.ServiceSpec{Selector: labels}},
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: ns, Labels: labels}, Status: corev1.PodStatus{
				Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}})
	}
	useTestResourceCache(t, fake.NewClientset(objects...))
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))

	signedIn := newManagedHealthAuthServer(t)
	shared := New(Config{ListenAddress: "0.0.0.0"})
	t.Cleanup(shared.Stop)
	perms := func(namespaces, pods []string) *auth.UserPermissions {
		p := &auth.UserPermissions{AllowedNamespaces: namespaces}
		allow(p, "", "pods", "", false)
		for _, ns := range []string{"shop", "billing", "private"} {
			allow(p, "", "pods", ns, false)
		}
		for _, ns := range pods {
			allow(p, "", "pods", ns, true)
		}
		return p
	}
	signedIn.seedUserPerms("partial", nil, perms([]string{"shop", "billing"}, []string{"shop"}))
	signedIn.seedUserPerms("no-pods", nil, perms([]string{"shop", "billing"}, nil))
	signedIn.seedUserPerms("unanswered", nil, &auth.UserPermissions{AllowedNamespaces: []string{"shop"}})
	signedIn.seedUserPerms("nobody", nil, perms([]string{}, nil))

	one := k8s.ServicePodCount{Ready: 1, Total: 1}
	all := map[string]k8s.ServicePodCount{"shop/web": one, "billing/web": one, "private/web": one}
	forbidden := readreason.UserForbidden
	for _, tt := range []struct {
		name, user, query string
		server            *Server
		site              string
		code              int
		counts            map[string]k8s.ServicePodCount
		uncounted         map[string]readreason.Code
	}{
		{name: "without sign-in", server: shared, code: 200, counts: all},
		{name: "one namespace", server: shared, query: "?namespaces=shop", code: 200, counts: map[string]k8s.ServicePodCount{"shop/web": one}},
		{name: "another site", server: shared, site: "cross-site", code: 403},
		{name: "pods readable in one namespace", server: signedIn, user: "partial", code: 200,
			counts: map[string]k8s.ServicePodCount{"shop/web": one}, uncounted: map[string]readreason.Code{"billing": forbidden}},
		{name: "no pod access", server: signedIn, user: "no-pods", code: 200,
			counts: map[string]k8s.ServicePodCount{}, uncounted: map[string]readreason.Code{"shop": forbidden, "billing": forbidden}},
		{name: "access check unanswered", server: signedIn, user: "unanswered", code: 200,
			counts: map[string]k8s.ServicePodCount{}, uncounted: map[string]readreason.Code{"shop": readreason.UserPermissionCheckFailed}},
		{name: "no namespace access", server: signedIn, user: "nobody", code: 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/services/pod-counts"+tt.query, nil)
			if tt.user != "" {
				req.Header.Set("X-Forwarded-User", tt.user)
			}
			if tt.site == "" {
				tt.site = "same-origin"
			}
			req.Header.Set("Sec-Fetch-Site", tt.site)
			w := httptest.NewRecorder()
			tt.server.Handler().ServeHTTP(w, req)
			if w.Code != tt.code {
				t.Fatalf("status = %d %s, want %d", w.Code, w.Body, tt.code)
			}
			if tt.code != 200 {
				return
			}
			var got servicePodCountsResponse
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got.Counts, tt.counts) || !maps.Equal(got.Uncounted, tt.uncounted) {
				t.Fatalf("got %s, want %v uncounted %v", w.Body, tt.counts, tt.uncounted)
			}
		})
	}
}

// An incomplete cache must say what it can't count, not report no pods.
func TestServicePodCountsIncompleteCache(t *testing.T) {
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	objects := testNamespaces("alpha", "beta")
	for _, ns := range []string{"alpha", "beta"} {
		objects = append(objects, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns},
			Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "web"}}})
	}
	srv := New(Config{})
	t.Cleanup(srv.Stop)
	get := func(scopes map[string]k8score.ResourceScope, query string) *httptest.ResponseRecorder {
		core, err := k8score.NewResourceCache(k8score.CacheConfig{Client: fake.NewClientset(objects...), ResourceScopes: scopes,
			DeferredTypes: map[string]bool{"pods": true}, DebugSyncDelays: map[string]time.Duration{"pods": time.Hour}, DeferredSyncTimeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(core.Stop)
		t.Cleanup(k8s.SwapResourceCacheForTest(&k8s.ResourceCache{ResourceCache: core}))
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/services/pod-counts"+query, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	namespaces := k8score.ResourceScope{Enabled: true}
	w := get(map[string]k8score.ResourceScope{"namespaces": namespaces, "services": {Enabled: true}, "pods": {Enabled: true, Namespace: "alpha"}}, "")
	var got servicePodCountsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	want := map[string]readreason.Code{"alpha": readreason.KindSyncPending, "beta": readreason.RadarNamespaceNotCollected}
	if len(got.Counts) != 0 || !maps.Equal(got.Uncounted, want) {
		t.Fatalf("pods not ready: got %s, want uncounted %v", w.Body, want)
	}

	for _, query := range []string{"", "?namespaces=beta"} {
		w := get(map[string]k8score.ResourceScope{"namespaces": namespaces, "services": {}, "pods": {Enabled: true}}, query)
		if w.Code == 200 {
			t.Fatalf("unreadable Services with %q answered 200 %s", query, w.Body)
		}
	}
}
