package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
