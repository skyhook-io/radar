package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// MCP's include=gpu reads through GPUTelemetryFor; with the server's real
// gate installed, a caller the REST route refuses gets the same refusal and
// Prometheus is never asked.
func TestGPUTelemetryFor_RealGateMatchesRESTDenial(t *testing.T) {
	t.Cleanup(func() {
		prometheuspkg.SetAuthGate(nil)
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	k8s.ResetResourceCache()
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "gpu-node"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "a"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "beta", Name: "b"}},
	)); err != nil {
		t.Fatal(err)
	}

	var queries atomic.Int32
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(promSrv.Close)
	client := prometheuspkg.NewClient(nil, nil, "gpu-mcp-test", nil, false, k8s.GetResourceCache())
	client.Configure(promSrv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	routes := prometheuspkg.Routes{Capture: func(context.Context) (*prometheuspkg.Client, error) { return client, nil }}
	rest := chi.NewRouter()
	routes.RegisterRoutes(rest)

	s := newAuthServer(auth.Config{Mode: "oidc"})
	user := &auth.User{Username: "alice", Groups: []string{"devs"}}
	// alice may get Pods in alpha only, and nothing cluster-scoped.
	fakeSARServer(t, func(attr authv1.ResourceAttributes) bool {
		return attr.Resource == "pods" && attr.Verb == "get" && attr.Namespace == "alpha"
	})
	s.seedUserPerms(user.Username, user.Groups, &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	prometheuspkg.SetAuthGate(s.prometheusAuthGate)

	for _, tc := range []struct{ kind, namespace, name, path string }{
		{"Node", "", "gpu-node", "/prometheus/gpu/nodes/gpu-node"},
		{"Pod", "beta", "b", "/prometheus/gpu/workloads/Pod/beta/b"},
		{"Deployment", "alpha", "web", "/prometheus/gpu/workloads/Deployment/alpha/web"},
	} {
		viaMCP := routes.GPUTelemetryFor(auth.ContextWithUser(t.Context(), user), tc.kind, tc.namespace, tc.name)
		rec := httptest.NewRecorder()
		rest.ServeHTTP(rec, requestWithUser(http.MethodGet, tc.path, user))
		if rec.Code != http.StatusForbidden || !bytes.Contains(viaMCP, []byte(`"status":"access_denied"`)) {
			t.Fatalf("%s: REST %d, MCP body %s", tc.kind, rec.Code, viaMCP)
		}
		strip := func(b []byte) []byte { return regexp.MustCompile(`"evaluatedAt":\d+,`).ReplaceAll(b, nil) }
		if !bytes.Equal(strip(viaMCP), strip(rec.Body.Bytes())) {
			t.Fatalf("%s: MCP %s\nREST %s", tc.kind, viaMCP, rec.Body.Bytes())
		}
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("denied callers sent %d Prometheus requests", n)
	}
}
