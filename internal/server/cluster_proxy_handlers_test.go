package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/settings"
)

func putContextProxy(t *testing.T, s *Server, host, contextName, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Put("/api/contexts/{name}/proxy", s.handleSetContextProxy)
	req := httptest.NewRequest(http.MethodPut, "/api/contexts/"+contextName+"/proxy", strings.NewReader(body))
	req.Host = host
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func savedProxies(t *testing.T) map[string]settings.ClusterProxy {
	t.Helper()
	proxies, err := settings.ClusterProxies()
	if err != nil {
		t.Fatal(err)
	}
	return proxies
}

func isolateProxyTest(t *testing.T) *[]string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Cleanup(k8s.SetTestLocalMode())
	t.Cleanup(k8s.SetTestRegistryEntry("prod", "/kube/prod.yaml", "prod"))
	var probed []string
	orig := testContextProxy
	testContextProxy = func(_ context.Context, name, proxyURL string, allowInsecureTLS bool) (k8s.ProxyTarget, error) {
		target := k8s.ProxyTarget{Binding: k8s.ContextBindingFor(name), Server: "https://prod.example:6443", InsecureTLS: strings.Contains(proxyURL, "unverified")}
		if strings.Contains(proxyURL, "unverified") && !allowInsecureTLS {
			return target, k8s.ErrProxyInsecureTLS
		}
		probed = append(probed, name+" via "+proxyURL)
		if strings.Contains(proxyURL, "dead") {
			return k8s.ProxyTarget{}, errors.New("cluster unreachable: proxyconnect tcp: connection refused")
		}
		if strings.Contains(proxyURL, "expired") {
			return target, fmt.Errorf("cluster unreachable: %w", apierrors.NewUnauthorized("token expired"))
		}
		return target, nil
	}
	t.Cleanup(func() { testContextProxy = orig })
	origExists := contextExists
	contextExists = func(name string) bool { return name == "prod" }
	t.Cleanup(func() { contextExists = origExists })
	return &probed
}

func TestSetContextProxySavesAfterProbe(t *testing.T) {
	probed := isolateProxyTest(t)
	s := &Server{listenAddress: DefaultListenAddress}

	w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":" socks5://user:secret@bastion:1080 "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("response leaks proxy credentials: %s", w.Body)
	}
	if got := savedProxies(t)[k8s.ContextBindingFor("prod")]; got.URL != "socks5://user:secret@bastion:1080" || got.Server != "https://prod.example:6443" {
		t.Fatalf("saved proxy = %+v, want the address and the server it was tested against", got)
	}
	if len(*probed) != 1 {
		t.Fatalf("probes = %v, want one before saving", *probed)
	}

	w = putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body %s", w.Code, w.Body)
	}
	if len(savedProxies(t)) != 0 {
		t.Fatal("empty proxyUrl must remove the saved proxy")
	}
	if len(*probed) != 1 {
		t.Fatalf("clearing must not probe, probes = %v", *probed)
	}
}

func TestSetContextProxyRefusesBadOrUnreachableProxy(t *testing.T) {
	isolateProxyTest(t)
	s := &Server{listenAddress: DefaultListenAddress}

	if w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"ftp://proxy:21"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported scheme status = %d", w.Code)
	}
	t.Cleanup(k8s.SetTestRegistryEntry("gone", "/kube/gone.yaml", "gone"))
	if w := putContextProxy(t, s, "127.0.0.1:9280", "missing", `{"proxyUrl":""}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown context status = %d", w.Code)
	}
	if w := putContextProxy(t, s, "127.0.0.1:9280", "gone", `{"proxyUrl":""}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown context status = %d", w.Code)
	}
	w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://dead:3128"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "proxy_test_failed") {
		t.Fatalf("unreachable proxy: status = %d, body %s", w.Code, w.Body)
	}
	if len(savedProxies(t)) != 0 {
		t.Fatal("a proxy that failed its probe must not be saved")
	}
}

// The test before saving signs in like any request. Where the API server's
// certificate isn't verified the proxy could read that sign-in, so nothing is
// sent, and nothing saved, until the user has accepted it.
func TestSetContextProxyAsksBeforeTestingAnUnverifiedCluster(t *testing.T) {
	probed := isolateProxyTest(t)
	s := &Server{listenAddress: DefaultListenAddress}

	w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://unverified:3128"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "insecure_tls_unconfirmed") {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if len(*probed) != 0 || len(savedProxies(t)) != 0 {
		t.Fatalf("probes = %v, saved = %v: nothing may be sent or saved before the user agrees", *probed, savedProxies(t))
	}

	w = putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://unverified:3128","acknowledgeInsecureTls":true}`)
	saved := savedProxies(t)[k8s.ContextBindingFor("prod")]
	if w.Code != http.StatusOK || len(*probed) != 1 || saved.URL != "http://unverified:3128" {
		t.Fatalf("status = %d, probes = %v, body %s", w.Code, *probed, w.Body)
	}
	// Remembered, so a cluster that stops verifying later is told apart from
	// one the user already agreed to.
	if !saved.InsecureTLS {
		t.Fatal("the user's agreement was not saved with the proxy")
	}
	w = putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://proxy:3128"}`)
	if w.Code != http.StatusOK || savedProxies(t)[k8s.ContextBindingFor("prod")].InsecureTLS {
		t.Fatalf("status = %d: a verified cluster's proxy must not carry the agreement", w.Code)
	}
}

// The UI reconnects when the save was for the connected cluster. A switch
// during the test must not make it reconnect the cluster switched to.
func TestSetContextProxyReportsTheClusterConnectedWhenTheSaveEnds(t *testing.T) {
	isolateProxyTest(t)
	t.Cleanup(k8s.SetTestProfileSource("/kube/prod.yaml", "prod", "dev"))
	probe := testContextProxy
	testContextProxy = func(ctx context.Context, name, proxyURL string, allowInsecureTLS bool) (k8s.ProxyTarget, error) {
		t.Cleanup(k8s.SetTestProfileSource("/kube/other.yaml", "other", "dev"))
		return probe(ctx, name, proxyURL, allowInsecureTLS)
	}
	s := &Server{listenAddress: DefaultListenAddress}
	router := chi.NewRouter()
	router.Use(bindRequestConnection)
	router.Put("/api/contexts/{name}/proxy", s.handleSetContextProxy)
	req := httptest.NewRequest(http.MethodPut, "/api/contexts/prod/proxy", strings.NewReader(`{"proxyUrl":"http://proxy:3128"}`))
	req.Host = "127.0.0.1:9280"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"current":false`) {
		t.Fatalf("status = %d, body %s: prod is no longer the connected cluster", w.Code, w.Body)
	}
}

func TestSetContextProxyRefusesAnythingAfterTheHost(t *testing.T) {
	probed := isolateProxyTest(t)
	s := &Server{listenAddress: DefaultListenAddress}
	w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://proxy:3128/k9x2secret"}`)
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "k9x2secret") || len(*probed) != 0 {
		t.Fatalf("status = %d, probes = %v, body %s", w.Code, *probed, w.Body)
	}
	if w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://proxy:3128/"}`); w.Code != http.StatusOK {
		t.Fatalf("a trailing slash: status = %d, body %s", w.Code, w.Body)
	}
	if got := savedProxies(t)[k8s.ContextBindingFor("prod")].URL; got != "http://proxy:3128" {
		t.Fatalf("saved %q, want the address without the slash", got)
	}
}

// The message blames the proxy or the sign-in only on an error that proves
// it; the shapes are the ones client-go returns for each failure.
func TestProxyTestFailureNamesTheCauseOnlyWhenTheErrorProvesIt(t *testing.T) {
	probe := func(inner error) error {
		return fmt.Errorf("cluster unreachable: %w", &url.Error{Op: "Get", URL: "https://10.0.0.1:6443/version", Err: inner})
	}
	refused := errors.New("connect: connection refused")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"https proxy with a certificate the cluster's settings don't trust", probe(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: &tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}}), "didn't trust the https:// proxy's certificate"},
		{"proxy down", probe(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: refused}), "couldn't connect to the proxy"},
		{"HTTP proxy rejects the login", probe(errors.New("Proxy Authentication Required")), "rejected the user or password"},
		{"SOCKS5 proxy rejects the login", probe(&net.OpError{Op: "socks connect", Net: "tcp", Err: errors.New("username/password authentication failed")}), "rejected the user or password"},
		{"credential plugin fails", probe(errors.New("getting credentials: exec: executable aws failed with exit code 255")), "signing in to the cluster failed first"},
		{"cluster down behind a working SOCKS5 proxy", probe(&net.OpError{Op: "socks connect", Net: "tcp", Err: errors.New("EOF")}), "test request to the cluster failed"},
		{"timeout", fmt.Errorf("cluster unreachable: %w", context.DeadlineExceeded), "test request to the cluster failed"},
	} {
		if got := proxyTestFailure(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
}

// Shared without authentication, anyone reaching the address is a user, but
// none may reroute Radar's Kubernetes traffic through a proxy of their choosing.
func TestSetContextProxyGate(t *testing.T) {
	cases := []struct {
		name   string
		server *Server
		host   string
		tunnel bool
	}{
		{"shared listener", &Server{listenAddress: "0.0.0.0"}, "127.0.0.1:9280", false},
		{"non-loopback host", &Server{listenAddress: DefaultListenAddress}, "radar.internal", false},
		{"authentication enabled", &Server{listenAddress: DefaultListenAddress, authConfig: auth.Config{Mode: "proxy"}}, "127.0.0.1:9280", false},
		{"Radar Hub tunnel", &Server{listenAddress: DefaultListenAddress}, "127.0.0.1:9280", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probed := isolateProxyTest(t)
			router := chi.NewRouter()
			router.Put("/api/contexts/{name}/proxy", tc.server.handleSetContextProxy)
			var handler http.Handler = router
			if tc.tunnel {
				handler = cloud.AuthenticatedTunnelHandler(router)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/contexts/prod/proxy", strings.NewReader(`{"proxyUrl":"http://proxy:3128"}`))
			req.Host = tc.host
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body %s", w.Code, w.Body)
			}
			if len(*probed) != 0 || len(savedProxies(t)) != 0 {
				t.Fatal("a refused request must neither probe nor save")
			}
		})
	}
}

// Expired credentials answer 401 through the proxy, which proves the proxy
// works; the connection screen deals with the credentials.
func TestSetContextProxyAcceptsAProxyThatReachedTheAPIServer(t *testing.T) {
	isolateProxyTest(t)
	s := &Server{listenAddress: DefaultListenAddress}
	if w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://expired:3128"}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if savedProxies(t)[k8s.ContextBindingFor("prod")].URL != "http://expired:3128" {
		t.Fatal("a proxy the API server answered through must be saved")
	}
}

func TestListContextsReportsSavedProxyWithoutCredentials(t *testing.T) {
	isolateProxyTest(t)
	if err := settings.SetClusterProxy(k8s.ContextBindingFor("prod"), settings.ClusterProxy{URL: "socks5://user:secret@bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	orig := availableContexts
	availableContexts = func() ([]k8s.ContextInfo, error) { return []k8s.ContextInfo{{Name: "prod"}, {Name: "other"}}, nil }
	t.Cleanup(func() { availableContexts = orig })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contexts", nil)
	req.Host = "127.0.0.1:9280"
	(&Server{listenAddress: DefaultListenAddress}).handleListContexts(w, req)
	if strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("context list leaks proxy credentials: %s", w.Body)
	}
	var got []k8s.ContextInfo
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[0].ProxyURL != "socks5://bastion:1080" || got[1].ProxyURL != "" {
		t.Fatalf("proxies = %q, %q", got[0].ProxyURL, got[1].ProxyURL)
	}
}

// Radar connects without a proxy when the saved ones can't be read, so the
// list says why; a shared listener gets neither the reason nor the file path.
func TestListContextsReportsUnreadableSavedProxies(t *testing.T) {
	isolateProxyTest(t)
	if err := settings.SetClusterProxy(k8s.ContextBindingFor("prod"), settings.ClusterProxy{URL: "socks5://bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".radar", "cluster-proxies.json")
	if err := os.WriteFile(path, []byte(`{"damaged`), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := availableContexts
	availableContexts = func() ([]k8s.ContextInfo, error) { return []k8s.ContextInfo{{Name: "prod"}, {Name: "other"}}, nil }
	t.Cleanup(func() { availableContexts = orig })

	list := func(listen string) []k8s.ContextInfo {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/contexts", nil)
		req.Host = "127.0.0.1:9280"
		(&Server{listenAddress: listen}).handleListContexts(w, req)
		var got []k8s.ContextInfo
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 2 {
			t.Fatalf("status = %d, body %s", w.Code, w.Body)
		}
		return got
	}
	for _, c := range list(DefaultListenAddress) {
		if !strings.Contains(c.ProxyError, path) {
			t.Fatalf("context %q proxyError = %q, want the file path", c.Name, c.ProxyError)
		}
	}
	for _, c := range list("0.0.0.0") {
		if c.ProxyError != "" {
			t.Fatalf("shared listener reports %q", c.ProxyError)
		}
	}
	w := putContextProxy(t, &Server{listenAddress: DefaultListenAddress}, "127.0.0.1:9280", "prod", `{"proxyUrl":""}`)
	if data, _ := os.ReadFile(path); w.Code != http.StatusInternalServerError || string(data) != `{"damaged` {
		t.Fatalf("status = %d, file = %s: a damaged file must not be overwritten", w.Code, data)
	}
}

// Where the proxy can't be set, the list doesn't say which proxy host Radar
// reaches a cluster through.
func TestListContextsOmitsSavedProxyWhereItCantBeSet(t *testing.T) {
	isolateProxyTest(t)
	if err := settings.SetClusterProxy(k8s.ContextBindingFor("prod"), settings.ClusterProxy{URL: "socks5://bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	orig := availableContexts
	availableContexts = func() ([]k8s.ContextInfo, error) { return []k8s.ContextInfo{{Name: "prod"}}, nil }
	t.Cleanup(func() { availableContexts = orig })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contexts", nil)
	req.Host = "127.0.0.1:9280"
	(&Server{listenAddress: "0.0.0.0"}).handleListContexts(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "bastion") {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
}

// A kubeconfig reload during the probe can point the name at another file:
// the proxy is never saved for a context it wasn't tested against.
func TestSetContextProxyRefusesWhenTheContextChangedDuringTheProbe(t *testing.T) {
	isolateProxyTest(t)
	orig := testContextProxy
	testContextProxy = func(ctx context.Context, name, proxyURL string, allowInsecureTLS bool) (k8s.ProxyTarget, error) {
		target, err := orig(ctx, name, proxyURL, allowInsecureTLS)
		t.Cleanup(k8s.SetTestRegistryEntry("prod", "/kube/other.yaml", "prod"))
		return target, err
	}
	s := &Server{listenAddress: DefaultListenAddress}
	w := putContextProxy(t, s, "127.0.0.1:9280", "prod", `{"proxyUrl":"http://proxy:3128"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if got := savedProxies(t); len(got) != 0 {
		t.Fatalf("saved %v for a context that wasn't probed", got)
	}
}

func unusedProxiesRouter(s *Server) http.Handler {
	router := chi.NewRouter()
	router.Get("/api/cluster-proxies/unused", s.handleListUnusedClusterProxies)
	router.Delete("/api/cluster-proxies/unused/{id}", s.handleDeleteUnusedClusterProxy)
	return router
}

func unusedProxiesRequest(handler http.Handler, method, path, host string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

// A proxy whose kubeconfig context is gone may still hold a password, so it
// is listed (without the password) and removable; one a context uses is not.
func TestUnusedClusterProxiesAreListedAndRemovable(t *testing.T) {
	isolateProxyTest(t)
	orig := availableContexts
	availableContexts = func() ([]k8s.ContextInfo, error) { return []k8s.ContextInfo{{Name: "prod"}}, nil }
	t.Cleanup(func() { availableContexts = orig })
	inUse := k8s.ContextBindingFor("prod")
	for binding, proxy := range map[string]string{inUse: "http://proxy:3128", "kcb1_gone": "socks5://user:secret@bastion:1080"} {
		if err := settings.SetClusterProxy(binding, settings.ClusterProxy{URL: proxy}); err != nil {
			t.Fatal(err)
		}
	}
	handler := unusedProxiesRouter(&Server{listenAddress: DefaultListenAddress})

	w := unusedProxiesRequest(handler, http.MethodGet, "/api/cluster-proxies/unused", "127.0.0.1:9280")
	if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != `[{"id":"kcb1_gone","proxyUrl":"socks5://bastion:1080"}]` {
		t.Fatalf("list = %d %s", w.Code, got)
	}
	if w := unusedProxiesRequest(handler, http.MethodDelete, "/api/cluster-proxies/unused/"+inUse, "127.0.0.1:9280"); w.Code != http.StatusNotFound {
		t.Fatalf("removing a proxy a context uses = %d, want 404", w.Code)
	}
	if w := unusedProxiesRequest(handler, http.MethodDelete, "/api/cluster-proxies/unused/kcb1_gone", "127.0.0.1:9280"); w.Code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", w.Code, w.Body)
	}
	if got := savedProxies(t); len(got) != 1 || got[inUse].URL != "http://proxy:3128" {
		t.Fatalf("saved proxies after remove = %v", got)
	}
}

func TestUnusedClusterProxiesGate(t *testing.T) {
	isolateProxyTest(t)
	if err := settings.SetClusterProxy("kcb1_gone", settings.ClusterProxy{URL: "socks5://bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	handler := unusedProxiesRouter(&Server{listenAddress: "0.0.0.0"})
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		path := "/api/cluster-proxies/unused"
		if method == http.MethodDelete {
			path += "/kcb1_gone"
		}
		w := unusedProxiesRequest(handler, method, path, "127.0.0.1:9280")
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "bastion") {
			t.Fatalf("%s on a shared listener = %d %s", method, w.Code, w.Body)
		}
	}
	if len(savedProxies(t)) != 1 {
		t.Fatal("a refused request must not remove anything")
	}
}
