package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// scriptedProbe answers reachability checks from fail (true = unreachable),
// or alternates failing and passing by call number, and counts them.
type scriptedProbe struct {
	fail      atomic.Bool
	alternate atomic.Bool
	calls     atomic.Int64
}

func (p *scriptedProbe) probe(context.Context, *rest.Config) error {
	n := p.calls.Add(1)
	if p.fail.Load() || (p.alternate.Load() && n%2 == 1) {
		return errors.New("dial tcp: connection refused")
	}
	return nil
}

func installWatchedConnection(t *testing.T, p *scriptedProbe) string {
	t.Helper()
	ResetTestState()
	t.Cleanup(ResetTestState)
	t.Cleanup(SetTestReachabilityChecks(5*time.Millisecond, 5*time.Millisecond, p.probe))
	id, err := InstallTestServingConnection("watched", &rest.Config{Host: "https://watched.test"}, nil, fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func waitForStatus(t *testing.T, what string, ok func(ConnectionStatus) bool) ConnectionStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := GetConnectionStatus()
		if ok(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; status = %+v", what, status)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestReachabilityFlagsAndClearsWithoutChangingTheConnection(t *testing.T) {
	p := &scriptedProbe{}
	id := installWatchedConnection(t, p)

	waitForStatus(t, "a passing check", func(ConnectionStatus) bool { return p.calls.Load() >= 2 })
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("flagged while the server answers: %+v", got)
	}

	p.fail.Store(true)
	flagged := waitForStatus(t, "the flag", func(s ConnectionStatus) bool { return s.APIUnreachableSince != "" })
	if flagged.State != StateConnected || flagged.ConnectionID != id || flagged.DisconnectedAt != "" {
		t.Fatalf("flagging changed the connection: %+v, want connected %s with no outage", flagged, id)
	}
	if admission, _ := ServingAdmission(); !admission.APIUnreachable() {
		t.Fatal("serving admission not reported unreachable")
	}

	p.fail.Store(false)
	cleared := waitForStatus(t, "the flag to clear", func(s ConnectionStatus) bool { return s.APIUnreachableSince == "" })
	if cleared.State != StateConnected || cleared.ConnectionID != id {
		t.Fatalf("clearing changed the connection: %+v", cleared)
	}
}

func TestReachabilityNeedsTwoFailuresInARow(t *testing.T) {
	p := &scriptedProbe{}
	installWatchedConnection(t, p)
	waitForStatus(t, "a passing check", func(ConnectionStatus) bool { return p.calls.Load() >= 1 })

	// Every other check fails, decided by call number rather than timing:
	// never two failures in a row.
	p.alternate.Store(true)
	start := p.calls.Load()
	for p.calls.Load() < start+20 {
		if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
			t.Fatalf("flagged after a single failed check (call %d)", p.calls.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReachabilityStopsWhenTheAdmissionRetires(t *testing.T) {
	p := &scriptedProbe{}
	installWatchedConnection(t, p)
	admission, _ := ServingAdmission()
	waitForStatus(t, "a check", func(ConnectionStatus) bool { return p.calls.Load() >= 1 })

	p.fail.Store(true)
	RetireServingConnection()
	time.Sleep(20 * time.Millisecond)
	settled := p.calls.Load()
	time.Sleep(50 * time.Millisecond)
	if extra := p.calls.Load() - settled; extra > 0 {
		t.Fatalf("%d checks after the admission retired", extra)
	}
	if admission.APIUnreachable() {
		t.Fatal("a retired admission was flagged")
	}
}

func TestReachabilityFlagBelongsToOneAdmission(t *testing.T) {
	p := &scriptedProbe{}
	first := installWatchedConnection(t, p)
	p.fail.Store(true)
	waitForStatus(t, "the flag", func(s ConnectionStatus) bool { return s.APIUnreachableSince != "" })

	p.fail.Store(false)
	p.calls.Store(0)
	next, err := InstallTestServingConnection("watched", &rest.Config{Host: "https://watched.test"}, nil, fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	if next == first {
		t.Fatal("re-admission reused the ID")
	}
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("new admission inherited the flag: %+v", got)
	}
}

func TestReachabilityNeverFlagsADisconnectedStatus(t *testing.T) {
	p := &scriptedProbe{}
	id := installWatchedConnection(t, p)
	p.fail.Store(true)
	waitForStatus(t, "the flag", func(s ConnectionStatus) bool { return s.APIUnreachableSince != "" })

	// Credential loss publishes disconnected; the flag describes a connected
	// connection only, so it is not published alongside.
	SetConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: "watched", ErrorType: "auth-rejected"})
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" || got.ConnectionID != id {
		t.Fatalf("status = %+v, want the flag hidden while disconnected", got)
	}
}

// A kubeconfig may name a plain-HTTP endpoint without a scheme (a local proxy).
// The serving client treats it as HTTP; the probe must too, or a healthy
// cluster would be flagged forever and refuse every write.
func TestReachabilityProbeUsesTheServingClientsScheme(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")
	if err := defaultRuntimeAuthEndpointProbe(context.Background(), &rest.Config{Host: host}); err != nil {
		t.Fatalf("scheme-less HTTP endpoint: %v, want reachable", err)
	}
}

func TestRetirementClearsThePublishedFlag(t *testing.T) {
	p := &scriptedProbe{}
	installWatchedConnection(t, p)
	p.fail.Store(true)
	waitForStatus(t, "the flag", func(s ConnectionStatus) bool { return s.APIUnreachableSince != "" })
	RetireServingConnection()
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("retired connection's flag still published: %+v", got)
	}
}

// A probe that never reached the endpoint says nothing: an unreadable CA file
// must not close the write gate on a cluster the serving client still reaches.
func TestReachabilityIgnoresProbeSetupFailures(t *testing.T) {
	var calls atomic.Int64
	ResetTestState()
	t.Cleanup(ResetTestState)
	t.Cleanup(SetTestReachabilityChecks(time.Millisecond, time.Millisecond, func(context.Context, *rest.Config) error {
		calls.Add(1)
		return fmt.Errorf("%w: open /ca.crt: no such file", errProbeSetup)
	}))
	if _, err := InstallTestServingConnection("watched", &rest.Config{Host: "https://watched.test"}, nil, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, "several checks", func(ConnectionStatus) bool { return calls.Load() >= 10 })
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("flagged on probe setup failures: %+v", got)
	}
}

// A gateway answering 502/503/504 fronts an API server that is gone; any other
// status, including 401 and 500, is the endpoint answering.
func TestDefaultReachabilityProbeCountsGatewayErrors(t *testing.T) {
	for status, wantErr := range map[int]bool{
		http.StatusOK: false, http.StatusUnauthorized: false, http.StatusInternalServerError: false,
		http.StatusBadGateway: true, http.StatusServiceUnavailable: true, http.StatusGatewayTimeout: true,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		probeConfig, err := endpointProbeConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		if err := defaultReachabilityProbe(context.Background(), probeConfig); (err != nil) != wantErr {
			t.Errorf("status %d: err = %v, want error %v", status, err, wantErr)
		}
		if err := defaultRuntimeAuthEndpointProbe(context.Background(), &rest.Config{Host: server.URL}); err != nil {
			t.Errorf("status %d: auth recovery's probe must count any answer as reachable, got %v", status, err)
		}
		server.Close()
	}
}

func TestEndpointProbeConfigCarriesNoCredentials(t *testing.T) {
	config := &rest.Config{
		Host:            "https://admin:secret@cluster.test:6443",
		BearerToken:     "token",
		Username:        "user",
		Password:        "pass",
		ExecProvider:    &clientcmdapi.ExecConfig{Command: "aws"},
		TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca"), CertData: []byte("cert"), KeyData: []byte("key"), ServerName: "api.cluster.test"},
	}
	got, err := endpointProbeConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "https://cluster.test:6443" || got.BearerToken != "" || got.Username != "" || got.ExecProvider != nil ||
		got.CertData != nil || got.KeyData != nil || string(got.CAData) != "ca" || got.ServerName != "api.cluster.test" {
		t.Fatalf("probe config = %+v", got)
	}
}

func TestReachabilityProbeConfigKeepsBearerTokenInClusterOnly(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)

	baseConfig := func() *rest.Config {
		return &rest.Config{
			Host:            "https://cluster.test:6443",
			BearerToken:     "sa-token",
			BearerTokenFile: "/var/run/secrets/kubernetes.io/serviceaccount/token",
			Username:        "user",
			Password:        "pass",
			TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca"), CertData: []byte("cert"), KeyData: []byte("key")},
		}
	}

	if _, err := reachabilityProbeConfig(nil); !errors.Is(err, errProbeSetup) {
		t.Fatalf("nil connection err = %v, want errProbeSetup", err)
	}

	inClusterConn := &Connection{config: baseConfig(), ownServiceAccount: true}
	if !inClusterConn.fresh().ownServiceAccount {
		t.Fatal("Connection.fresh() dropped ownServiceAccount")
	}
	got, err := reachabilityProbeConfig(inClusterConn)
	if err != nil {
		t.Fatal(err)
	}
	if got.BearerToken != "" || got.BearerTokenFile != "/var/run/secrets/kubernetes.io/serviceaccount/token" {
		t.Fatalf("in-cluster probe config = %+v, want only BearerTokenFile preserved", got)
	}
	if got.Username != "" || got.Password != "" || got.CertData != nil || got.KeyData != nil {
		t.Fatalf("in-cluster probe config leaked non-SA credentials: %+v", got)
	}

	staticOnly := baseConfig()
	staticOnly.BearerTokenFile = ""
	gotStatic, err := reachabilityProbeConfig(&Connection{config: staticOnly, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotStatic.BearerToken != "sa-token" || gotStatic.BearerTokenFile != "" {
		t.Fatalf("static-only in-cluster config = %+v, want BearerToken preserved", gotStatic)
	}

	withExec := baseConfig()
	withExec.ExecProvider = &clientcmdapi.ExecConfig{Command: "aws"}
	gotExec, err := reachabilityProbeConfig(&Connection{config: withExec, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotExec.BearerToken != "" || gotExec.BearerTokenFile != "" || gotExec.ExecProvider != nil {
		t.Fatalf("exec-enabled config = %+v, want all credentials stripped", gotExec)
	}

	withAuthProvider := baseConfig()
	withAuthProvider.AuthProvider = &clientcmdapi.AuthProviderConfig{Name: "oidc"}
	gotAuthProvider, err := reachabilityProbeConfig(&Connection{config: withAuthProvider, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuthProvider.BearerToken != "" || gotAuthProvider.BearerTokenFile != "" || gotAuthProvider.AuthProvider != nil {
		t.Fatalf("auth-provider config = %+v, want all credentials stripped", gotAuthProvider)
	}

	plainHTTP := baseConfig()
	plainHTTP.Host = "http://cluster.test:8080"
	plainHTTP.TLSClientConfig = rest.TLSClientConfig{}
	gotHTTP, err := reachabilityProbeConfig(&Connection{config: plainHTTP, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotHTTP.BearerToken != "" || gotHTTP.BearerTokenFile != "" {
		t.Fatalf("plain HTTP config = %+v, want bearer credentials stripped", gotHTTP)
	}

	insecureTLS := baseConfig()
	insecureTLS.TLSClientConfig = rest.TLSClientConfig{Insecure: true}
	gotInsecure, err := reachabilityProbeConfig(&Connection{config: insecureTLS, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotInsecure.BearerToken != "" || gotInsecure.BearerTokenFile != "" {
		t.Fatalf("insecure TLS config = %+v, want bearer credentials stripped", gotInsecure)
	}

	// --fake-in-cluster makes IsInCluster() true on a kubeconfig-backed
	// connection, but ownServiceAccount stays false so kubeconfig tokens stay stripped.
	previousForce := ForceInCluster
	ForceInCluster = true
	t.Cleanup(func() { ForceInCluster = previousForce })
	gotOut, err := reachabilityProbeConfig(&Connection{config: baseConfig(), ownServiceAccount: false})
	if err != nil {
		t.Fatal(err)
	}
	if gotOut.BearerToken != "" || gotOut.BearerTokenFile != "" {
		t.Fatalf("kubeconfig-mode probe config under ForceInCluster = %+v, want bearer token stripped", gotOut)
	}
}

func TestReachabilityInClusterSendsRotatingBearerTokenFileOverVerifiedHTTPS(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("sa-token-v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var gotAuth atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			gotAuth.Store(r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	ResetTestState()
	t.Cleanup(ResetTestState)

	clientMu.Lock()
	kubeconfigMode = "in-cluster"
	initializationStarted = true
	clientMu.Unlock()

	cfg := &rest.Config{
		Host:            server.URL,
		BearerToken:     "stale-startup-token",
		BearerTokenFile: tokenPath,
		TLSClientConfig: rest.TLSClientConfig{CAFile: writeCAFile(t, server)},
	}

	t.Cleanup(SetTestReachabilityChecks(5*time.Millisecond, 5*time.Millisecond, defaultReachabilityProbe))
	if _, err := InstallTestServingConnection("in-cluster", cfg, nil, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}

	waitForAuth := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if auth, _ := gotAuth.Load().(string); auth == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		auth, _ := gotAuth.Load().(string)
		t.Fatalf("Authorization header = %q, want %q", auth, want)
	}

	waitForAuth("Bearer sa-token-v1")

	if err := os.WriteFile(tokenPath, []byte("sa-token-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForAuth("Bearer sa-token-v2")

	// In-cluster rescope/retry rebuilds through newCandidateOnCurrentClients
	// must keep ownServiceAccount set.
	rescoped := newCandidateOnCurrentClients("default")
	if !rescoped.ownServiceAccount {
		t.Fatal("newCandidateOnCurrentClients dropped ownServiceAccount in-cluster")
	}

	// Confirm an empty/whitespace-only or unreadable token file fails as
	// errProbeSetup rather than falling back to the stale startup token or
	// sending an anonymous request.
	RetireServingConnection()
	var setupFailureRequests atomic.Int64
	setupFailureServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		setupFailureRequests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(setupFailureServer.Close)
	setupFailureCfg := &rest.Config{
		Host:            setupFailureServer.URL,
		BearerToken:     "stale-startup-token",
		BearerTokenFile: tokenPath,
		TLSClientConfig: rest.TLSClientConfig{CAFile: writeCAFile(t, setupFailureServer)},
	}
	probeCfg, err := reachabilityProbeConfig(&Connection{config: setupFailureCfg, ownServiceAccount: true})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(tokenPath, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := defaultReachabilityProbe(context.Background(), probeCfg); !errors.Is(err, errProbeSetup) {
		t.Fatalf("empty token file err = %v, want errProbeSetup", err)
	}

	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	if err := defaultReachabilityProbe(context.Background(), probeCfg); !errors.Is(err, errProbeSetup) {
		t.Fatalf("missing token file err = %v, want errProbeSetup", err)
	}
	if setupFailureRequests.Load() != 0 {
		t.Fatalf("probe sent %d request(s) with empty/unreadable token file", setupFailureRequests.Load())
	}
}

func TestReachabilityInClusterLivenessRedirectsAndAuthStatus(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("sa-liveness-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Helm liveness probe path sends the SA token without a concurrent watcher masking it.
	var livenessAuth atomic.Value
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			livenessAuth.Store(r.Header.Get("Authorization"))
		}
		w.WriteHeader(int(statusCode.Load()))
	}))
	t.Cleanup(server.Close)

	ResetTestState()
	t.Cleanup(ResetTestState)
	clientMu.Lock()
	kubeconfigMode = "in-cluster"
	initializationStarted = true
	clientMu.Unlock()

	cfg := &rest.Config{
		Host:            server.URL,
		BearerToken:     "stale-startup-token",
		BearerTokenFile: tokenPath,
		TLSClientConfig: rest.TLSClientConfig{CAFile: writeCAFile(t, server)},
	}
	t.Cleanup(SetTestReachabilityChecks(time.Hour, time.Hour, defaultReachabilityProbe))
	if _, err := InstallTestServingConnection("in-cluster", cfg, nil, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}

	if err := defaultClusterLivenessProbe(context.Background()); err != nil {
		t.Fatalf("defaultClusterLivenessProbe: %v", err)
	}
	if auth, _ := livenessAuth.Load().(string); auth != "Bearer sa-liveness-token" {
		t.Fatalf("liveness probe Authorization header = %q, want %q", auth, "Bearer sa-liveness-token")
	}

	// 2. Authenticated 401 and 403 still count as reachable and never flag the admission.
	for _, code := range []int32{http.StatusUnauthorized, http.StatusForbidden} {
		statusCode.Store(code)
		if err := defaultClusterLivenessProbe(context.Background()); err != nil {
			t.Fatalf("status %d: defaultClusterLivenessProbe returned %v, want nil", code, err)
		}
		if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
			t.Fatalf("status %d: flagged unreachable: %+v", code, got)
		}
	}

	// 3. A 302 redirect never forwards the SA bearer token to another host.
	var redirectHits atomic.Int64
	redirectTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(redirectTarget.Close)
	redirectingAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(redirectingAPI.Close)
	redirectProbeCfg, err := reachabilityProbeConfig(&Connection{
		config: &rest.Config{
			Host:            redirectingAPI.URL,
			BearerTokenFile: tokenPath,
			TLSClientConfig: rest.TLSClientConfig{CAFile: writeCAFile(t, redirectingAPI)},
		},
		ownServiceAccount: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := defaultReachabilityProbe(context.Background(), redirectProbeCfg); err != nil {
		t.Fatalf("redirecting API probe returned %v, want nil", err)
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", redirectHits.Load())
	}

	// 4. An untrusted server certificate fails before sending any authenticated request.
	var untrustedHits atomic.Int64
	untrustedAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		untrustedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(untrustedAPI.Close)
	untrustedProbeCfg, err := reachabilityProbeConfig(&Connection{
		config: &rest.Config{
			Host:            untrustedAPI.URL,
			BearerTokenFile: tokenPath,
			TLSClientConfig: rest.TLSClientConfig{CAFile: otherCAFile(t)},
		},
		ownServiceAccount: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := defaultReachabilityProbe(context.Background(), untrustedProbeCfg); err == nil || errors.Is(err, errProbeSetup) {
		t.Fatalf("untrusted TLS probe err = %v, want non-setup TLS verification error", err)
	}
	if untrustedHits.Load() != 0 {
		t.Fatalf("untrusted TLS server received %d request(s), want 0", untrustedHits.Load())
	}
}

func TestReachabilityFakeInClusterKeepsKubeconfigProbesAnonymous(t *testing.T) {
	var seen atomic.Bool
	var gotAuth atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			gotAuth.Store(r.Header.Get("Authorization"))
			seen.Store(true)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	ResetTestState()
	t.Cleanup(ResetTestState)
	previousForce := ForceInCluster
	ForceInCluster = true
	t.Cleanup(func() { ForceInCluster = previousForce })

	clientMu.Lock()
	kubeconfigMode = "single"
	initializationStarted = true
	clientMu.Unlock()

	t.Cleanup(SetTestReachabilityChecks(5*time.Millisecond, 5*time.Millisecond, defaultReachabilityProbe))
	if _, err := InstallTestServingConnection("dev-context", &rest.Config{
		Host:            server.URL,
		BearerToken:     "kubeconfig-secret",
		TLSClientConfig: rest.TLSClientConfig{CAFile: writeCAFile(t, server)},
	}, nil, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if seen.Load() {
			if auth, _ := gotAuth.Load().(string); auth != "" {
				t.Fatalf("Authorization header under --fake-in-cluster = %q, want empty", auth)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for /version probe")
}

func TestClusterLivenessProbeDoesNotWaitForClientMu(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	ResetTestState()
	t.Cleanup(ResetTestState)
	t.Cleanup(SetTestReachabilityChecks(time.Hour, time.Hour, func(context.Context, *rest.Config) error { return nil }))
	if _, err := InstallTestServingConnection("watched", &rest.Config{Host: server.URL}, nil, fake.NewClientset().Discovery()); err != nil {
		t.Fatal(err)
	}

	unlock := HoldTestClientWriteLock()
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := defaultClusterLivenessProbe(ctx); err != nil {
			done <- fmt.Errorf("defaultClusterLivenessProbe while clientMu is locked: %w", err)
			return
		}
		if FlagIfClusterUnreachable("Kubernetes cluster unreachable: dial tcp 10.0.0.1:443: i/o timeout") {
			done <- errors.New("healthy cluster was flagged unreachable while clientMu was write-locked")
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		unlock()
		<-done
		t.Fatal("liveness probe waited for clientMu write lock")
	}
}
