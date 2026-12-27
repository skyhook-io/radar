package argocd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/skyhook-io/radar/internal/portforward"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/pkg/argoapi"
)

type fakeArgo struct {
	token            string
	loggedIn         bool
	managedRequests  atomic.Int64
	managedResources string
}

func (f *fakeArgo) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Version": "v2.13.0"}`))
	})
	mux.HandleFunc("/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error": "invalid session", "message": "invalid session: token is expired"}`))
			return
		}
		if f.loggedIn {
			_, _ = w.Write([]byte(`{"loggedIn": true, "username": "admin", "iss": "argocd"}`))
		} else {
			_, _ = w.Write([]byte(`{"loggedIn": false}`))
		}
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		f.managedRequests.Add(1)
		body := f.managedResources
		if body == "" {
			body = `{"items": []}`
		}
		_, _ = w.Write([]byte(body))
	})
	return mux
}

func newTestManager(cfg config.Config) *Manager {
	m := &Manager{
		clusterClients: func() probeCluster { return probeCluster{} },
		inCluster:      func() bool { return false },
		contextName:    func() string { return "" },
		loadConfig:     func() config.Config { return cfg },
	}
	m.contextBinding = func(context.Context) string { return m.currentContextName() }
	return m
}

// TestAutoDiscoveryTokenBoundToContext pins that an auto-discovery token
// (empty URL) records its context metadata and is refused by Probe with
// ErrTokenRequiresURL both on the original context and after a context switch —
// Radar never sends credentials to auto-discovered Services.
func TestAutoDiscoveryTokenBoundToContext(t *testing.T) {
	ctx := "cluster-a"
	m := newTestManager(config.Config{})
	m.contextName = func() string { return ctx }

	m.SetConfig("", "secret-token", false, true) // auto-discovery mode
	if m.tokenContext != "cluster-a" {
		t.Fatalf("tokenContext = %q, want the config-time context", m.tokenContext)
	}
	if !m.TokenRequiresURL() {
		t.Fatal("TokenRequiresURL = false for empty URL with token, want true")
	}
	if m.Connecting() {
		t.Fatal("Connecting = true when token lacks an explicit URL, want false")
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe on original context = %v, want ErrTokenRequiresURL", err)
	}

	// Switch to a different context: Probe must still refuse with ErrTokenRequiresURL.
	ctx = "cluster-b"
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe after context switch = %v, want ErrTokenRequiresURL", err)
	}
}

// TestSetConfigPreservesTokenContext pins that re-saving with a carried-forward
// token (tokenIsFresh=false) does NOT rebind the token to the current context,
// and Probe still refuses credentialed discovery with ErrTokenRequiresURL.
func TestSetConfigPreservesTokenContext(t *testing.T) {
	ctx := "cluster-a"
	m := newTestManager(config.Config{})
	m.contextName = func() string { return ctx }

	m.SetConfig("", "secret-token", false, true) // fresh token on cluster-a
	if m.tokenContext != "cluster-a" {
		t.Fatalf("tokenContext = %q, want cluster-a", m.tokenContext)
	}

	// Switch context, then re-save carrying the same token forward.
	ctx = "cluster-b"
	m.SetConfig("", "secret-token", false, false) // stale token, not fresh
	if m.tokenContext != "cluster-a" {
		t.Fatalf("tokenContext = %q after non-fresh re-save, want it still bound to cluster-a", m.tokenContext)
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe = %v, want ErrTokenRequiresURL", err)
	}
}

// TestRestoreConfigRestoresTokenContextBinding pins the connect-rollback guard:
// RestoreConfig restores the prior binding explicitly, and Probe refuses any
// URL-less token with ErrTokenRequiresURL.
func TestRestoreConfigRestoresTokenContextBinding(t *testing.T) {
	ctx := "cluster-a"
	m := newTestManager(config.Config{})
	m.contextName = func() string { return ctx }

	m.SetConfig("", "token-a", false, true) // fresh auto-discovery token on cluster-a
	if m.tokenContext != "cluster-a" {
		t.Fatalf("tokenContext = %q, want cluster-a", m.tokenContext)
	}

	// Operator switches to cluster-b and tries to connect a fresh token there; the
	// candidate SetConfig(fresh=true) stamps tokenContext=cluster-b before the probe.
	ctx = "cluster-b"
	m.SetConfig("", "token-b", false, true)
	if m.tokenContext != "cluster-b" {
		t.Fatalf("candidate tokenContext = %q, want cluster-b", m.tokenContext)
	}

	// The probe fails, so the handler rolls back to the prior token + binding.
	m.RestoreConfig("", "token-a", false, "cluster-a", "cluster-a")
	if m.tokenContext != "cluster-a" {
		t.Fatalf("tokenContext after rollback = %q, want cluster-a restored", m.tokenContext)
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe after rollback = %v, want ErrTokenRequiresURL", err)
	}
}

// TestIsConfigured pins that IsConfigured reflects whether the integration has
// connection settings (explicit URL or token), independent of any live probe.
func TestIsConfigured(t *testing.T) {
	m := newTestManager(config.Config{})
	if m.IsConfigured() {
		t.Fatal("IsConfigured = true on a fresh manager, want false")
	}
	m.SetConfig("https://argocd.example.com", "", false, false)
	if !m.IsConfigured() {
		t.Fatal("IsConfigured = false after setting an explicit URL, want true")
	}
	m.SetConfig("", "just-a-token", false, true)
	if !m.IsConfigured() {
		t.Fatal("IsConfigured = false after setting a token, want true")
	}
}

func TestProbeManualURL(t *testing.T) {
	fa := &fakeArgo{token: "good", loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "good", false, true)

	if _, ok := m.Get(); ok {
		t.Fatal("Get should report not connected before Probe")
	}
	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if _, ok := m.Get(); !ok {
		t.Fatal("Get should report connected after Probe")
	}
	if m.Address() != srv.URL {
		t.Errorf("Address = %q, want %q", m.Address(), srv.URL)
	}
}

func TestProbeUnreachable(t *testing.T) {
	m := newTestManager(config.Config{})
	m.SetConfig("http://127.0.0.1:1", "", false, true)

	err := m.Probe(context.Background())
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
	if _, ok := m.Get(); ok {
		t.Error("Get should report not connected after failed probe")
	}
}

func TestProbeTokenInvalid(t *testing.T) {
	fa := &fakeArgo{token: "good", loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "wrong", false, true)

	err := m.Probe(context.Background())
	if !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("err = %v, want ErrTokenInvalid", err)
	}
	if errors.Is(err, ErrUnreachable) {
		t.Error("token rejection must not classify as unreachable")
	}
}

func TestProbeLoggedOutTokenInvalid(t *testing.T) {
	fa := &fakeArgo{loggedIn: false}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "some-token", false, true)

	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("err = %v, want ErrTokenInvalid", err)
	}
}

func TestProbeNoTokenSkipsAuthCheck(t *testing.T) {
	fa := &fakeArgo{token: "required", loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, true)

	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe without token should only check reachability: %v", err)
	}
}

func TestSeedFromPersistedConfig(t *testing.T) {
	fa := &fakeArgo{token: "persisted", loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{
		ArgoCDURL:   srv.URL,
		ArgoCDToken: "persisted",
	})
	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe with seeded config: %v", err)
	}
}

func TestManagedResourcesCachedTTL(t *testing.T) {
	fa := &fakeArgo{loggedIn: true, managedResources: `{"items": [{"kind": "Deployment", "name": "web"}]}`}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, true)
	mustConnect(t, m)

	q := argoapi.ManagedResourcesQuery{AppName: "guestbook", AppNamespace: "argocd"}
	first, err := m.ManagedResourcesCached(context.Background(), q)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	if len(first) != 1 || first[0].Name != "web" {
		t.Fatalf("items = %+v", first)
	}
	if _, err := m.ManagedResourcesCached(context.Background(), q); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got := fa.managedRequests.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want 1 (second call should hit cache)", got)
	}

	other := argoapi.ManagedResourcesQuery{AppName: "other-app", AppNamespace: "argocd"}
	if _, err := m.ManagedResourcesCached(context.Background(), other); err != nil {
		t.Fatalf("other app: %v", err)
	}
	if got := fa.managedRequests.Load(); got != 2 {
		t.Errorf("upstream requests = %d, want 2 (different app is a different key)", got)
	}

	filtered := argoapi.ManagedResourcesQuery{AppName: "guestbook", AppNamespace: "argocd", Kind: "Deployment"}
	if _, err := m.ManagedResourcesCached(context.Background(), filtered); err != nil {
		t.Fatalf("filtered: %v", err)
	}
	if got := fa.managedRequests.Load(); got != 3 {
		t.Errorf("upstream requests = %d, want 3 (filtered query bypasses cache)", got)
	}
}

func TestResetDropsConnectionKeepsConfig(t *testing.T) {
	fa := &fakeArgo{loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, true)
	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}

	m.Reset()
	if _, ok := m.Get(); ok {
		t.Fatal("Get should report not connected after Reset")
	}
	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe after Reset should reconnect using kept config: %v", err)
	}
}

func TestSetConfigRepoints(t *testing.T) {
	fa := &fakeArgo{loggedIn: true}
	srv := httptest.NewServer(fa.handler())
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, true)
	if err := m.Probe(context.Background()); err != nil {
		t.Fatalf("Probe: %v", err)
	}

	m.SetConfig("http://127.0.0.1:1", "", false, true)
	if _, ok := m.Get(); ok {
		t.Fatal("Get should report not connected immediately after SetConfig")
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable against the new URL", err)
	}
}

func TestDiscoverCandidates(t *testing.T) {
	svc := func(ns, name string, ports ...corev1.ServicePort) *corev1.Service {
		return &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      name,
				Labels:    map[string]string{"app.kubernetes.io/name": "argocd-server"},
			},
			Spec: corev1.ServiceSpec{Ports: ports},
		}
	}

	client := fake.NewSimpleClientset(
		svc("other-ns", "argocd-server",
			corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromInt32(8080)},
		),
		svc("argocd", "argocd-server",
			corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromInt32(8080)},
			corev1.ServicePort{Name: "https", Port: 443, TargetPort: intstr.FromInt32(8080)},
		),
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "argocd",
				Name:      "argocd-repo-server",
				Labels:    map[string]string{"app.kubernetes.io/name": "argocd-repo-server"},
			},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8081}}},
		},
	)

	cands, err := discoverCandidates(context.Background(), client)
	if err != nil {
		t.Fatalf("discoverCandidates: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("len(candidates) = %d, want 2 (repo-server label must not match)", len(cands))
	}

	first := cands[0]
	if first.namespace != "argocd" {
		t.Errorf("first candidate namespace = %q, want argocd first", first.namespace)
	}
	if first.scheme != "https" || first.port != 443 {
		t.Errorf("first candidate = %+v, want https:443 preferred", first)
	}
	if first.targetPort != 8080 {
		t.Errorf("targetPort = %d, want 8080 (container port)", first.targetPort)
	}
	if got := first.clusterURL(); got != "https://argocd-server.argocd.svc:443" {
		t.Errorf("clusterURL = %q", got)
	}

	second := cands[1]
	if second.scheme != "http" || second.port != 80 {
		t.Errorf("second candidate = %+v, want http:80 fallback", second)
	}
}

// TestSeedRestoresTokenContext pins that a persisted URL-less token restores
// its stored context metadata on seed while Probe fails closed with
// ErrTokenRequiresURL rather than running discovery on any context.
func TestSeedRestoresTokenContext(t *testing.T) {
	ctx := "cluster-a"
	m := newTestManager(config.Config{
		ArgoCDToken:        "secret-token",
		ArgoCDTokenContext: "cluster-a",
		ArgoCDTokenBinding: "cluster-a",
	})
	m.contextName = func() string { return ctx }

	if m.TokenContext() != "cluster-a" || m.TokenBinding() != "cluster-a" {
		t.Fatalf("seed must restore tokenContext/tokenBinding, got (%q, %q)", m.TokenContext(), m.TokenBinding())
	}
	if !m.TokenRequiresURL() {
		t.Fatal("TokenRequiresURL = false for seeded URL-less token, want true")
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("same-context Probe with URL-less token = %v, want ErrTokenRequiresURL", err)
	}

	ctx = "cluster-b"
	m.Reset()
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("different-context Probe with URL-less token = %v, want ErrTokenRequiresURL", err)
	}
}

func TestSeedRejectsLegacyNameOnlyBinding(t *testing.T) {
	m := newTestManager(config.Config{
		ArgoCDToken:        "secret-token",
		ArgoCDTokenContext: "cluster-a",
	})
	m.contextName = func() string { return "cluster-a" }
	m.contextBinding = func(context.Context) string { return "source-a" }

	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe with URL-less name-only token stamp = %v, want ErrTokenRequiresURL", err)
	}
	if !m.TokenRequiresURL() {
		t.Fatal("URL-less token must report TokenRequiresURL")
	}
}

func TestAutoDiscoveryBindingIgnoresVisibleQualifierChanges(t *testing.T) {
	visibleName := "prod"
	binding := "source-a"
	m := newTestManager(config.Config{})
	m.contextName = func() string { return visibleName }
	m.contextBinding = func(context.Context) string { return binding }

	m.SetConfig("", "secret-token", false, true)
	if m.TokenBinding() != "source-a" {
		t.Fatalf("tokenBinding = %q, want source-a", m.TokenBinding())
	}
	visibleName = "prod (team-a)"
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe with URL-less token = %v, want ErrTokenRequiresURL", err)
	}

	binding = "source-b"
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("source change with URL-less token = %v, want ErrTokenRequiresURL", err)
	}
}

func TestAutoDiscoveryWithoutSourceIdentityFailsClosed(t *testing.T) {
	m := newTestManager(config.Config{})
	m.contextName = func() string { return "identity-less" }
	m.contextBinding = func(context.Context) string { return "" }

	m.SetConfig("", "secret-token", false, true)
	if m.tokenBinding != "" {
		t.Fatalf("tokenBinding = %q, want empty", m.tokenBinding)
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe without a URL or source identity = %v, want ErrTokenRequiresURL", err)
	}
}

func TestInClusterEnvSeedUsesDeterministicBindingWithoutClusterLookup(t *testing.T) {
	resolverCalls := 0
	m := newTestManager(config.Config{})
	m.inCluster = func() bool { return true }
	m.contextName = func() string { return "in-cluster" }
	m.contextBinding = func(context.Context) string {
		resolverCalls++
		return ""
	}

	m.SeedFromEnv("", "secret-token", false, "in-cluster", InClusterTokenBinding)
	if m.tokenBinding != InClusterTokenBinding {
		t.Fatalf("tokenBinding = %q, want %q", m.tokenBinding, InClusterTokenBinding)
	}
	if resolverCalls != 0 {
		t.Fatalf("source binding resolver called %d time(s), want none in-cluster", resolverCalls)
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("in-cluster env token without URL = %v, want ErrTokenRequiresURL", err)
	}
	if resolverCalls != 0 {
		t.Fatalf("source binding resolver called %d time(s) during probe, want none in-cluster", resolverCalls)
	}
}

func TestWatchForwardExit_DropsWhenCurrentForwardDies(t *testing.T) {
	m := newTestManager(config.Config{})
	fwd := &testForward{localPort: 12345, cancel: func() {}}
	m.forward = fwd
	m.baseURL = "https://localhost:12345"
	m.client = newClient(m.baseURL, "tok", false)

	done := make(chan struct{})
	close(done)
	m.watchForwardExit(fwd, done)

	if m.forward != nil || m.client != nil || m.baseURL != "" {
		t.Fatalf("expected connection dropped after unexpected forward exit; forward=%v client=%v baseURL=%q", m.forward, m.client, m.baseURL)
	}
	// Get() must now report not-connected so a reprobe is triggered.
	if _, ok := m.Get(); ok {
		t.Error("Get() should report not-connected after the forward was dropped")
	}
}

func TestWatchForwardExit_NoOpAfterForwardReplaced(t *testing.T) {
	m := newTestManager(config.Config{})
	oldFwd := &testForward{localPort: 1, cancel: func() {}}
	newFwd := &testForward{localPort: 2, cancel: func() {}}
	// A deliberate reconnect already replaced oldFwd with newFwd.
	m.forward = newFwd
	m.baseURL = "https://localhost:2"
	m.client = newClient(m.baseURL, "tok", false)

	done := make(chan struct{})
	close(done)
	m.watchForwardExit(oldFwd, done)

	if m.forward != newFwd || m.client == nil || m.baseURL != "https://localhost:2" {
		t.Fatal("a superseded forward's exit must not drop the current connection")
	}
}

// TestSeedFromEnvBindsAndMarksManaged pins that an env-provisioned token is
// flagged environment-managed, records its context metadata, and refuses
// URL-less discovery with ErrTokenRequiresURL.
func TestSeedFromEnvBindsAndMarksManaged(t *testing.T) {
	ctx := "in-cluster"
	m := newTestManager(config.Config{})
	m.contextName = func() string { return ctx }

	m.SeedFromEnv("", "env-token", false, ctx, ctx)
	if !m.envManaged {
		t.Fatal("SeedFromEnv must mark the manager environment-managed")
	}
	if m.tokenContext != "in-cluster" {
		t.Fatalf("tokenContext = %q, want the deploy-time context", m.tokenContext)
	}
	if !m.IsConfigured() {
		t.Fatal("an env-seeded token must count as configured")
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
		t.Fatalf("Probe without explicit URL = %v, want ErrTokenRequiresURL", err)
	}
}

func TestSeedFromEnvSetsEffectiveProbeConfig(t *testing.T) {
	m := newTestManager(config.Config{ArgoCDURL: "https://disk.example.com", ArgoCDToken: "disk-token"})
	m.contextName = func() string { return "in-cluster" }

	if !m.IsConfigured() || m.envManaged {
		t.Fatal("the seeded disk config should be configured without environment management")
	}

	m.SeedFromEnv("https://argocd.example.com", "env-token", true, "", "")
	snap := m.snapshotLocked()
	if !m.envManaged || snap.manualURL != "https://argocd.example.com" || !snap.insecureTLS {
		t.Fatalf("probe config = (%q, %v), managed = %v, want the effective env values", snap.manualURL, snap.insecureTLS, m.envManaged)
	}
}

// TestResolveEnvArgo covers the source-precedence + validation paths without
// touching the manager (M2): file>inline precedence, no-token no-op, invalid URL,
// userinfo rejection, and non-boolean TLS.
func TestResolveEnvArgo(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	readOK := func(want string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return []byte(want), nil }
	}

	t.Run("no token is a no-op", func(t *testing.T) {
		_, _, _, ok, err := resolveEnvArgo(env(map[string]string{envArgoURL: "https://x.example.com"}), readOK(""))
		if ok || err != nil {
			t.Fatalf("got ok=%v err=%v, want (false, nil) when no token is set", ok, err)
		}
	})

	t.Run("inline token without URL errors", func(t *testing.T) {
		_, _, _, ok, err := resolveEnvArgo(env(map[string]string{envArgoToken: "  inline-secret  "}), readOK(""))
		if ok || !errors.Is(err, argoapi.ErrTokenRequiresURL) {
			t.Fatalf("got ok=%v err=%v, want (false, ErrTokenRequiresURL)", ok, err)
		}
		if strings.Contains(err.Error(), "inline-secret") {
			t.Fatalf("error %q echoed the token", err)
		}
	})

	t.Run("token file without URL errors", func(t *testing.T) {
		_, _, _, ok, err := resolveEnvArgo(env(map[string]string{envArgoTokenFile: "/run/secrets/argo"}), readOK("file-secret\n"))
		if ok || !errors.Is(err, argoapi.ErrTokenRequiresURL) {
			t.Fatalf("got ok=%v err=%v, want (false, ErrTokenRequiresURL)", ok, err)
		}
		if strings.Contains(err.Error(), "file-secret") {
			t.Fatalf("error %q echoed the token", err)
		}
	})

	t.Run("inline token", func(t *testing.T) {
		url, token, insecure, ok, err := resolveEnvArgo(env(map[string]string{
			envArgoURL:   "https://argocd.example.com",
			envArgoToken: "  inline  ",
		}), readOK(""))
		if !ok || err != nil || token != "inline" || url != "https://argocd.example.com" || insecure {
			t.Fatalf("got (%q,%q,%v,%v,%v)", url, token, insecure, ok, err)
		}
	})

	t.Run("file takes precedence over inline", func(t *testing.T) {
		_, token, _, ok, err := resolveEnvArgo(
			env(map[string]string{
				envArgoURL:       "https://argocd.example.com",
				envArgoToken:     "inline",
				envArgoTokenFile: "/run/secrets/argo",
			}),
			readOK("file-token\n"),
		)
		if !ok || err != nil || token != "file-token" {
			t.Fatalf("got token=%q ok=%v err=%v, want the file token", token, ok, err)
		}
	})

	t.Run("empty file errors", func(t *testing.T) {
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoTokenFile: "/run/secrets/argo"}), readOK("  \n"))
		if err == nil {
			t.Fatal("an empty token file must error, not silently fall through")
		}
	})

	t.Run("invalid URL errors", func(t *testing.T) {
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: "ftp://x"}), readOK(""))
		if err == nil {
			t.Fatal("a non-http(s) URL must error")
		}
	})

	t.Run("userinfo URL errors", func(t *testing.T) {
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: "https://u:p@x.example.com"}), readOK(""))
		if err == nil {
			t.Fatal("a URL embedding userinfo credentials must error")
		}
	})

	t.Run("malformed URL error does not echo the raw input", func(t *testing.T) {
		// A bad percent-escape in the userinfo makes url.Parse fail — the error must
		// not carry the raw credential-bearing string into the logs.
		secret := "s3cr3t%zz"
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: "https://u:" + secret + "@x.example.com"}), readOK(""))
		if err == nil {
			t.Fatal("a malformed URL must error")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q leaked the raw URL/credential", err)
		}
	})

	t.Run("non-boolean TLS errors without echoing the value", func(t *testing.T) {
		// A miswired Secret key could point RADAR_ARGOCD_INSECURE_TLS at the token;
		// the error must not echo the value into the logs.
		secret := "s3cr3t-token"
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{
			envArgoURL:      "https://argocd.example.com",
			envArgoToken:    "t",
			envArgoInsecure: secret,
		}), readOK(""))
		if err == nil {
			t.Fatal("a non-boolean insecure flag must error, not silently default")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q echoed the raw value", err)
		}
	})

	t.Run("token-file read error fails closed", func(t *testing.T) {
		readErr := func(string) ([]byte, error) { return nil, os.ErrNotExist }
		_, _, _, ok, err := resolveEnvArgo(env(map[string]string{envArgoTokenFile: "/run/secrets/argo"}), readErr)
		if ok || err == nil {
			t.Fatalf("an unreadable token file must error (fail closed), got ok=%v err=%v", ok, err)
		}
	})

	t.Run("URL with no host errors", func(t *testing.T) {
		_, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: "https:///argocd"}), readOK(""))
		if err == nil {
			t.Fatal("a hostless URL must error")
		}
	})

	t.Run("URL with query or fragment errors", func(t *testing.T) {
		for _, u := range []string{"https://argo.example/api?token=secret", "https://argo.example/#frag"} {
			if _, _, _, _, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: u}), readOK("")); err == nil {
				t.Fatalf("URL %q with a query/fragment must error (can carry credentials)", u)
			}
		}
	})

	t.Run("URL path is allowed (ingress prefix)", func(t *testing.T) {
		url, _, _, ok, err := resolveEnvArgo(env(map[string]string{envArgoToken: "t", envArgoURL: "https://host/argocd"}), readOK(""))
		if !ok || err != nil || url != "https://host/argocd" {
			t.Fatalf("a path prefix must be allowed, got (%q,%v,%v)", url, ok, err)
		}
	})

	t.Run("valid full config", func(t *testing.T) {
		url, token, insecure, ok, err := resolveEnvArgo(env(map[string]string{
			envArgoToken:    "t",
			envArgoURL:      "https://argocd.example.com/",
			envArgoInsecure: "true",
		}), readOK(""))
		if !ok || err != nil || token != "t" || url != "https://argocd.example.com/" || !insecure {
			t.Fatalf("got (%q,%q,%v,%v,%v)", url, token, insecure, ok, err)
		}
	})
}

// TestSeedFromEnvFailed_SuppressesDiskFallback pins the fail-closed guarantee: when
// env provisioning was attempted but failed, the manager must NOT fall back to a
// stale on-disk token. It stays env-managed (UI read-only) with the error recorded
// and no credential, so IsConfigured is false and the deep diff degrades cleanly.
func TestSeedFromEnvFailed_SuppressesDiskFallback(t *testing.T) {
	// A stale disk token that a naive lazy-seed would resurrect.
	m := newTestManager(config.Config{ArgoCDURL: "https://stale.example.com", ArgoCDToken: "stale-disk-token"})
	m.contextName = func() string { return "in-cluster" }

	const reason = "invalid RADAR_ARGOCD_URL: must include a host"
	m.SeedFromEnvFailed(reason)

	if !m.envManaged {
		t.Fatal("a failed env provisioning must stay env-managed (UI read-only)")
	}
	if m.envError != reason {
		t.Fatalf("env error = %q, want %q", m.envError, reason)
	}
	if m.IsConfigured() {
		t.Fatal("a failed env provisioning must leave the integration unconfigured (no stale disk token)")
	}
	if _, ok := m.Get(); ok {
		t.Fatal("Get must not return a client for the suppressed/errored state")
	}
	if m.Connecting() {
		t.Fatal("Connecting must be false in the errored env state")
	}
	if err := m.Probe(context.Background()); !errors.Is(err, ErrEnvConfigInvalid) {
		t.Fatalf("Probe in errored env state = %v, want ErrEnvConfigInvalid", err)
	}
	// The disk token must never surface.
	snap := m.snapshotLocked()
	if snap.manualURL != "" || snap.insecureTLS || snap.token != "" {
		t.Fatal("the errored state must leave the effective probe config empty")
	}
}

// TestSeedFromEnvClearsError pins that a subsequent successful seed clears a prior
// error, and that SetConfig (interactive) clears the env-managed marker + error.
func TestSeedFromEnvClearsError(t *testing.T) {
	m := newTestManager(config.Config{})
	m.contextName = func() string { return "in-cluster" }

	m.SeedFromEnvFailed("some reason")
	m.SeedFromEnv("https://argocd.example.com", "good-token", false, "", "")
	if m.envError != "" || !m.envManaged || !m.IsConfigured() {
		t.Fatal("a successful seed after a failure must clear the error and configure the token")
	}

	m.SetConfig("https://ui.example.com", "ui-token", false, true)
	if m.envManaged || m.envError != "" {
		t.Fatal("an interactive SetConfig must clear env-managed and the env error")
	}
}

// TestEnvArgoAttempted pins the fail-closed suppression trigger: a token, token-file,
// or URL counts as an attempt; insecure-TLS alone or an empty environment does not.
func TestEnvArgoAttempted(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name string
		vars map[string]string
		want bool
	}{
		{"empty", map[string]string{}, false},
		{"token", map[string]string{envArgoToken: "t"}, true},
		{"token file", map[string]string{envArgoTokenFile: "/run/secrets/argo"}, true},
		{"url only", map[string]string{envArgoURL: "https://x"}, true},
		{"insecure only is not an attempt", map[string]string{envArgoInsecure: "true"}, false},
		{"whitespace token is not an attempt", map[string]string{envArgoToken: "   "}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := envArgoAttempted(env(c.vars)); got != c.want {
				t.Fatalf("envArgoAttempted(%v) = %v, want %v", c.vars, got, c.want)
			}
		})
	}
}

func TestClosedArgoManagerReportsMemberClosed(t *testing.T) {
	m := newTestManager(config.Config{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Version":"v3.5.2"}`))
	})
	mux.HandleFunc("/api/v1/applications/billing", func(w http.ResponseWriter, r *http.Request) {
		_ = m.Close()
		_, _ = w.Write([]byte(`{"metadata":{"uid":"u1"},"status":{"resources":[{"kind":"Deployment","name":"web","health":{"status":"Degraded"}}]}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	m.SetConfig(srv.URL, "", false, false)
	mustConnect(t, m)
	ctx := t.Context()
	if _, err := m.ApplicationHealthCached(ctx, argoapi.ApplicationQuery{AppName: "billing"}); !errors.Is(err, portforward.ErrClosed) {
		t.Fatalf("health read closed during fetch: %v", err)
	}
	if _, err := m.ManagedResourcesCached(ctx, argoapi.ManagedResourcesQuery{AppName: "billing"}); !errors.Is(err, portforward.ErrClosed) {
		t.Fatalf("managed resources after close: %v", err)
	}
	if _, err := m.RevisionMetadataCached(ctx, argoapi.RevisionMetadataQuery{AppName: "billing"}); !errors.Is(err, portforward.ErrClosed) {
		t.Fatalf("revision metadata after close: %v", err)
	}
}

// TestApplicationHealthCached_PlainGetThenTreeFallbackAndNegativeCache pins
// the read path: a plain GET that answers with health is enough; one that
// answers without any health falls back to resource-tree; and a refusal is
// cached so a polling page doesn't re-ask on every tick.
func TestApplicationHealthCached_PlainGetThenTreeFallbackAndNegativeCache(t *testing.T) {
	var appBody, treeBody string
	var appHits, treeHits, unauthorizedHits int
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"Version":"v3.5.2"}`)) })
	mux.HandleFunc("/api/v1/applications/billing", func(w http.ResponseWriter, r *http.Request) {
		appHits++
		if appBody == "" {
			unauthorizedHits++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(appBody))
	})
	var treeStatus int
	mux.HandleFunc("/api/v1/applications/billing/resource-tree", func(w http.ResponseWriter, r *http.Request) {
		treeHits++
		if treeStatus != 0 {
			w.WriteHeader(treeStatus)
			return
		}
		_, _ = w.Write([]byte(treeBody))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, false) // explicit URL, no token: the anonymous shape
	mustConnect(t, m)
	q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}

	// 1. Inline mode: the GET's own health is the answer, no tree call.
	appBody = `{"metadata":{"uid":"u1"},"status":{"resources":[{"kind":"Deployment","name":"web","health":{"status":"Degraded"}}]}}`
	h, err := m.ApplicationHealthCached(context.Background(), q)
	if err != nil || h.UID != "u1" || !h.HasHealth() || treeHits != 0 {
		t.Fatalf("inline GET: h=%+v err=%v treeHits=%d", h, err, treeHits)
	}
	if _, err := m.ApplicationHealthCached(context.Background(), q); err != nil || appHits != 1 {
		t.Fatalf("second call must be served from cache, appHits=%d err=%v", appHits, err)
	}

	// 2. appTree mode: identity from the GET, health from resource-tree (the
	// GET-side inference is mis-scoped on 3.0), even when the GET carried
	// some health of its own.
	m.Reset()
	mustConnect(t, m)
	appBody = `{"metadata":{"uid":"u1"},"status":{"resourceHealthSource":"appTree","resources":[{"kind":"Deployment","name":"web","health":{"status":"Degraded"}}]}}`
	treeBody = `{"nodes":[{"kind":"Deployment","name":"web","health":{"status":"Progressing"}}]}`
	h, err = m.ApplicationHealthCached(context.Background(), q)
	if err != nil || treeHits != 1 || h.UID != "u1" || h.Resources[0].Health != "Progressing" {
		t.Fatalf("appTree: h=%+v err=%v treeHits=%d", h, err, treeHits)
	}

	// 2b. A healthless tree is still the answer: Argo has no check for any
	// of these kinds, and the GET's inline verdicts must not sneak back in.
	m.Reset()
	mustConnect(t, m)
	treeBody = `{"nodes":[{"kind":"Namespace","name":"prod"}]}`
	h, err = m.ApplicationHealthCached(context.Background(), q)
	if err != nil || h.HasHealth() {
		t.Fatalf("healthless tree must win over GET inline health, got h=%+v err=%v", h, err)
	}

	// 2c. A tree error is no answer: the GET's inline health must not be
	// used in its place.
	m.Reset()
	mustConnect(t, m)
	treeBody = ""
	treeStatus = http.StatusInternalServerError
	if _, err := m.ApplicationHealthCached(context.Background(), q); err == nil {
		t.Fatal("tree error in appTree mode must surface as an error, not the GET's inline health")
	}
	treeStatus = 0

	// 2d. The caller's own cancellation is never cached as a miss. Connect
	// first so the cancellation hits the app fetch, then bypass the per-app
	// cache for the cancelled attempt.
	m.Reset()
	mustConnect(t, m)
	treeBody = `{"nodes":[{"kind":"Deployment","name":"web","health":{"status":"Healthy"}}]}`
	if _, err := m.ApplicationHealthCached(context.Background(), q); err != nil {
		t.Fatalf("connect: %v", err)
	}
	m.appHealthCache = nil
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.ApplicationHealthCached(cancelled, q); err == nil {
		t.Fatal("cancelled context must error")
	}
	if h, err := m.ApplicationHealthCached(context.Background(), q); err != nil || !h.HasHealth() {
		t.Fatalf("a cancelled attempt must not poison the cache, got h=%+v err=%v", h, err)
	}
	if m.LastReadError() != nil {
		t.Fatalf("a cancelled attempt must not be recorded as a failed read, got %v", m.LastReadError())
	}

	// 3. Refusal (anonymous read disabled) is cached for the TTL.
	m.Reset()
	mustConnect(t, m)
	appBody = ""
	if _, err := m.ApplicationHealthCached(context.Background(), q); err == nil {
		t.Fatal("401 must surface as an error")
	}
	if _, err := m.ApplicationHealthCached(context.Background(), q); err == nil || unauthorizedHits != 1 {
		t.Fatalf("refusal must be served from the negative cache, unauthorizedHits=%d err=%v", unauthorizedHits, err)
	}
}

// TestTokenlessClientSkipsTLSVerification: a client that sends no token has
// nothing to protect, so it reaches a self-signed argocd-server (the default
// in-cluster install) without the insecure setting; a client that carries
// the token still honours the setting.
func TestTokenlessClientSkipsTLSVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Version":"v3.5.2"}`))
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, "", false).Version(context.Background()); err != nil {
		t.Fatalf("tokenless client must skip TLS verification, got %v", err)
	}
	if _, err := newClient(srv.URL, "tok", false).Version(context.Background()); err == nil || !isTLSError(err) {
		t.Fatalf("token-bearing client must verify TLS, got %v", err)
	}
	if _, err := newClient(srv.URL, "tok", true).Version(context.Background()); err != nil {
		t.Fatalf("insecure setting must apply to the token-bearing client, got %v", err)
	}
}

// TestApplicationHealthCached_UnconfiguredDiscoveryIsThrottled: with neither
// URL nor token the health read starts discovery in the background and
// answers at once; when discovery fails (here: no Kubernetes client) the
// reads within probeRetryInterval repeat that failure instead of
// re-running discovery on every poll.
func TestApplicationHealthCached_UnconfiguredDiscoveryIsThrottled(t *testing.T) {
	m := newTestManager(config.Config{})
	q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
	if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, ErrConnecting) {
		t.Fatalf("first unconfigured read = %v, want ErrConnecting", err)
	}
	waitForBackgroundProbe(t, m)
	if _, err := m.ApplicationHealthCached(context.Background(), q); err == nil || !strings.Contains(err.Error(), "throttled") || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("second read = %v, want the throttle carrying ErrUnreachable from discovery", err)
	}
	// A context switch (Reset) must not carry one cluster's refusal to the
	// next: the throttle is dropped with the rest of the connection state.
	m.Reset()
	if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, ErrConnecting) {
		t.Fatalf("read after Reset = %v, want a new connect (ErrConnecting)", err)
	}
	waitForBackgroundProbe(t, m)
}

// A tokenless client is a connection only once argocd-server has answered a
// read through it: a reachable server that 401s must not light the diff or
// show as connected, and a successful anonymous read must.
func TestTokenlessClientCountsAsConnectedOnlyAfterAnonymousReadSucceeds(t *testing.T) {
	var allow bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"Version":"v3.5.2"}`)) })
	mux.HandleFunc("/api/v1/applications/billing", func(w http.ResponseWriter, r *http.Request) {
		if !allow {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"metadata":{"uid":"u1"},"status":{"resources":[{"kind":"Deployment","name":"web","health":{"status":"Healthy"}}]}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := newTestManager(config.Config{})
	m.SetConfig(srv.URL, "", false, false)
	mustConnect(t, m)
	q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}

	if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, argoapi.ErrUnauthorized) {
		t.Fatalf("refused read = %v, want ErrUnauthorized", err)
	}
	if _, ok := m.Get(); ok {
		t.Fatal("a tokenless client whose reads are refused must not count as connected")
	}
	if m.AnonymousReadAllowed() {
		t.Fatal("a refused read must not report anonymous reads as allowed")
	}
	m.mu.Lock()
	client := m.client
	m.mu.Unlock()
	if client == nil {
		t.Fatal("the health path still needs the tokenless client to retry through")
	}

	allow = true
	m.appHealthCache = nil
	if _, err := m.ApplicationHealthCached(context.Background(), q); err != nil {
		t.Fatalf("allowed read = %v", err)
	}
	if _, ok := m.Get(); !ok || !m.AnonymousReadAllowed() {
		t.Fatal("after a successful anonymous read the connection is usable by the rest of the product")
	}
	m.Reset()
	if m.AnonymousReadAllowed() {
		t.Fatal("Reset must forget the previous cluster's anonymous verdict")
	}
}

// A configured server that fails to connect throttles the health read the
// same way unconfigured discovery does, and repeats the real failure so the
// page can say why.
func TestApplicationHealthCached_ConfiguredConnectFailureIsThrottled(t *testing.T) {
	m := newTestManager(config.Config{})
	m.SetConfig("http://127.0.0.1:1", "tok", false, true)
	q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
	if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, ErrConnecting) {
		t.Fatalf("first read = %v, want ErrConnecting", err)
	}
	waitForBackgroundProbe(t, m)
	_, err := m.ApplicationHealthCached(context.Background(), q)
	if err == nil || !strings.Contains(err.Error(), "throttled") || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("second read = %v, want the throttle carrying ErrUnreachable", err)
	}
}

// A caller that gave up (its own deadline, a navigated-away page) is not a
// connection failure, so it must not become what Settings reports.
func TestProbe_DoesNotRecordTheCallersOwnDeadline(t *testing.T) {
	m := newTestManager(config.Config{})
	m.SetConfig("http://127.0.0.1:1", "tok", false, true)
	if err := m.Probe(context.Background()); !errors.Is(err, ErrUnreachable) || m.LastProbeError() == nil {
		t.Fatalf("real failure = %v, want it recorded", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = m.Probe(ctx)
	if !errors.Is(m.LastProbeError(), ErrUnreachable) {
		t.Fatalf("a cancelled probe replaced the recorded failure with %v", m.LastProbeError())
	}
}

type testForward struct {
	localPort int
	exited    bool
	cancel    func()
}

func (f *testForward) Alive() bool { return !f.exited }
func (f *testForward) Info() *portforward.ConnectionInfo {
	return &portforward.ConnectionInfo{LocalPort: f.localPort}
}
func (f *testForward) Stop() { f.cancel() }

// TestDiscoverManagerWithAndWithoutCredentials verifies manager-level discovery
// against a fake Kubernetes Service and fake Argo CD endpoint: credential-free
// discovery connects without sending any Authorization header, while any
// credentialed discovery or failed env config refuses before listing Services,
// opening a port-forward, or sending an HTTP request.
func TestDiscoverManagerWithAndWithoutCredentials(t *testing.T) {
	var serverHits atomic.Int64
	var sawAuth atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		_, _ = w.Write([]byte(`{"Version":"v3.5.2"}`))
	})
	mux.HandleFunc("/api/v1/applications/billing", func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		_, _ = w.Write([]byte(`{"metadata":{"uid":"u1"},"status":{"resources":[{"kind":"Deployment","name":"web","health":{"status":"Healthy"}}]}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var srvPort int
	if _, err := fmt.Sscanf(parsed.Port(), "%d", &srvPort); err != nil || srvPort == 0 {
		t.Fatalf("parse fake server port from %q: %v", srv.URL, err)
	}

	newFixture := func() (*Manager, *atomic.Int64, *atomic.Int64) {
		var listCalls, forwardCalls atomic.Int64
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "argocd",
				Name:      "argocd-server",
				Labels:    map[string]string{"app.kubernetes.io/name": "argocd-server"},
			},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 80}}},
		}
		k8sc := fake.NewSimpleClientset(svc)
		k8sc.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
			listCalls.Add(1)
			return false, nil, nil
		})
		m := newTestManager(config.Config{})
		m.inCluster = func() bool { return false }
		m.clusterClients = func() probeCluster { return probeCluster{k8sClient: k8sc} }
		m.portForward = func(context.Context, probeSnapshot, string, string, int) (activeForward, error) {
			forwardCalls.Add(1)
			return &testForward{localPort: srvPort, cancel: func() {}}, nil
		}
		return m, &listCalls, &forwardCalls
	}

	t.Run("credential-free discovery connects without auth", func(t *testing.T) {
		serverHits.Store(0)
		sawAuth.Store(false)
		m, listCalls, forwardCalls := newFixture()
		t.Cleanup(m.Reset)

		m.SetConfig("", "", false, false)
		if m.TokenRequiresURL() {
			t.Fatal("TokenRequiresURL = true without token, want false")
		}
		if err := m.Probe(context.Background()); err != nil {
			t.Fatalf("credential-free discovery Probe = %v, want nil", err)
		}
		if listCalls.Load() == 0 || forwardCalls.Load() != 1 || serverHits.Load() == 0 {
			t.Fatalf("expected discovery + port-forward + probe, got lists=%d forwards=%d hits=%d",
				listCalls.Load(), forwardCalls.Load(), serverHits.Load())
		}
		q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
		if _, err := m.ApplicationHealthCached(context.Background(), q); err != nil {
			t.Fatalf("anonymous health read after discovery = %v", err)
		}
		if _, ok := m.Get(); !ok || !m.AnonymousReadAllowed() {
			t.Fatal("anonymous discovered connection should report connected after a successful read")
		}
		if sawAuth.Load() {
			t.Fatal("credential-free discovery sent an Authorization header")
		}
	})

	t.Run("credentialed discovery fails closed without touching cluster or endpoint", func(t *testing.T) {
		serverHits.Store(0)
		sawAuth.Store(false)
		m, listCalls, forwardCalls := newFixture()
		t.Cleanup(m.Reset)

		m.SetConfig("", "secret-argo-token", false, true)
		if !m.TokenRequiresURL() {
			t.Fatal("TokenRequiresURL = false with URL-less token, want true")
		}
		if err := m.Probe(context.Background()); !errors.Is(err, ErrTokenRequiresURL) {
			t.Fatalf("Probe = %v, want ErrTokenRequiresURL", err)
		}
		if _, _, err := m.discover(context.Background(), m.snapshotLocked()); !errors.Is(err, ErrTokenRequiresURL) {
			t.Fatalf("discover = %v, want ErrTokenRequiresURL", err)
		}
		q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
		if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, ErrTokenRequiresURL) {
			t.Fatalf("ApplicationHealthCached = %v, want ErrTokenRequiresURL", err)
		}
		if _, ok := m.Get(); ok {
			t.Fatal("Get returned connected for URL-less token")
		}
		if m.Connecting() {
			t.Fatal("Connecting = true for URL-less token, want false")
		}
		if !errors.Is(m.LastProbeError(), ErrTokenRequiresURL) {
			t.Fatalf("LastProbeError = %v, want ErrTokenRequiresURL", m.LastProbeError())
		}
		if listCalls.Load() != 0 || forwardCalls.Load() != 0 || serverHits.Load() != 0 || sawAuth.Load() {
			t.Fatalf("credentialed discovery leaked activity: lists=%d forwards=%d hits=%d auth=%v",
				listCalls.Load(), forwardCalls.Load(), serverHits.Load(), sawAuth.Load())
		}
	})

	t.Run("failed env config fails closed without discovery", func(t *testing.T) {
		serverHits.Store(0)
		m, listCalls, forwardCalls := newFixture()
		t.Cleanup(m.Reset)

		m.SeedFromEnvFailed(ErrTokenRequiresURL.Error())
		if err := m.Probe(context.Background()); !errors.Is(err, ErrEnvConfigInvalid) {
			t.Fatalf("Probe = %v, want ErrEnvConfigInvalid", err)
		}
		q := argoapi.ApplicationQuery{AppName: "billing", AppNamespace: "argocd"}
		if _, err := m.ApplicationHealthCached(context.Background(), q); !errors.Is(err, ErrEnvConfigInvalid) {
			t.Fatalf("ApplicationHealthCached = %v, want ErrEnvConfigInvalid", err)
		}
		if _, ok := m.Get(); ok || m.Connecting() {
			t.Fatal("failed env config must remain disconnected and not connecting")
		}
		if listCalls.Load() != 0 || forwardCalls.Load() != 0 || serverHits.Load() != 0 {
			t.Fatalf("failed env config leaked discovery activity: lists=%d forwards=%d hits=%d",
				listCalls.Load(), forwardCalls.Load(), serverHits.Load())
		}
	})
}
