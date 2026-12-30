package cloud

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"k8s.io/client-go/kubernetes/fake"
)

func resetJoinState(t *testing.T) {
	t.Helper()
	reset := func() {
		currentJoinStatus.Store(nil)
		currentJoinHub.Store(nil)
		frontendMu.Lock()
		frontendOrigin, frontendURL, frontendFailedAt, frontendLookingUp = "", "", time.Time{}, false
		frontendMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func TestEnrollJoinStatus(t *testing.T) {
	const hub = "https://hub.example.com:8443"
	for _, tc := range []struct {
		name string
		err  error
		want JoinStatus
	}{
		{"ServiceAccount token file unusable", &serviceAccountTokenFileError{err: errors.New("ServiceAccount token file /var/run/token is empty")}, JoinStatus{Phase: JoinServiceAccountTokenRejected, Refusal: RefusalTokenFile}},
		{"key file unusable", &keyFileError{err: errors.New("enrollment key file is empty")}, JoinStatus{Phase: JoinKeyRejected}},
		{"no answer", &HubUnreachableError{HubBase: hub, Err: errors.New("dial tcp: lookup hub.example.com: no such host")}, JoinStatus{Phase: JoinUnreachable, Host: "hub.example.com:8443"}},
		{"key unknown", &EnrollError{StatusCode: 401, Code: "key_unknown"}, JoinStatus{Phase: JoinKeyRejected}},
		{"key deleted", &EnrollError{StatusCode: 401, Code: "key_deleted"}, JoinStatus{Phase: JoinKeyRejected}},
		{"plan limit", &EnrollError{StatusCode: 402}, JoinStatus{Phase: JoinPlanLimit}},
		{"removed", &EnrollError{StatusCode: 403, Code: "cluster_removed"}, JoinStatus{Phase: JoinRemoved}},
		{"pending approval", &EnrollError{StatusCode: 403, Code: "pending_approval"}, JoinStatus{Phase: JoinPendingApproval}},
		{"other 403", &EnrollError{StatusCode: 403}, refused(RefusalUnexpected)},
		{"404", &EnrollError{StatusCode: 404}, refused(RefusalUnexpected)},
		{"key full", &EnrollError{StatusCode: 409, Code: "key_full"}, JoinStatus{Phase: JoinKeyFull}},
		{"already connected", &EnrollError{StatusCode: 409, Code: "already_connected"}, refused(RefusalAlreadyConnected)},
		{"no agent address", &EnrollError{StatusCode: 409, Code: "no_agent_address"}, refused(RefusalNoAgentAddress)},
		{"bad request", &EnrollError{StatusCode: 400, Code: "bad_request"}, refused(RefusalUnexpected)},
		{"rate limited", &EnrollError{StatusCode: 429}, refused(RefusalRateLimited)},
		{"not ready", &EnrollError{StatusCode: 503, Code: "hub_not_ready"}, refused(RefusalHubNotReady)},
		{"proxy 503, no code", &EnrollError{StatusCode: 503}, refused(RefusalHubError)},
		{"503, other code", &EnrollError{StatusCode: 503, Code: "maintenance"}, refused(RefusalHubError)},
		{"hub error", &EnrollError{StatusCode: 500}, refused(RefusalHubError)},
		{"unusable answer", errors.New("enroll: decode Hub response: unexpected EOF"), refused(RefusalUnexpected)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := enrollJoinStatus(tc.err, hub, false); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A Radar joining with its ServiceAccount token has no key: a refusal is
// shown with the Hub's own reason, and every other answer as for a key.
func TestEnrollJoinStatusWithServiceAccountToken(t *testing.T) {
	const hub = "https://hub.example.com"
	const said = "Radar Hub does not know this cluster's signing key."
	for _, tc := range []struct {
		name string
		err  error
		want JoinStatus
	}{
		{"refused with a reason", &EnrollError{StatusCode: 401, Code: "cluster_token_rejected", Message: "Radar's rewrite for the log.", HubMessage: said}, JoinStatus{Phase: JoinServiceAccountTokenRejected, HubMessage: said}},
		{"refused without a reason", &EnrollError{StatusCode: 401}, JoinStatus{Phase: JoinServiceAccountTokenRejected}},
		{"removed", &EnrollError{StatusCode: 403, Code: "cluster_removed"}, JoinStatus{Phase: JoinRemoved}},
		{"pending approval", &EnrollError{StatusCode: 403, Code: "pending_approval"}, JoinStatus{Phase: JoinPendingApproval}},
		{"no answer", &HubUnreachableError{HubBase: hub, Err: errors.New("dial tcp: i/o timeout")}, JoinStatus{Phase: JoinUnreachable, Host: "hub.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := enrollJoinStatus(tc.err, hub, true); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Every refusal of a ServiceAccount token join carries the Hub's reason to
// the page, not only a 401.
func TestEnrollJoinStatusServiceAccountTokenRefusalsKeepTheHubsReason(t *testing.T) {
	const hub = "https://hub.example.com"
	for _, tc := range []struct {
		name string
		err  *EnrollError
		want JoinRefusal
	}{
		{"identity taken", &EnrollError{StatusCode: 403, Code: "identity_mismatch", HubMessage: "Radar Hub already has a cluster with this identity."}, RefusalIdentityTaken},
		{"token from before the cutoff", &EnrollError{StatusCode: 403, Code: "token_issued_before_cutoff", HubMessage: "This cluster was let back in after its current token was issued."}, RefusalTokenBeforeCutoff},
		{"join not set up", &EnrollError{StatusCode: 409, Code: "cluster_api_join_unavailable", HubMessage: "The hub's admin needs to set clusterAPIJoin.organization."}, RefusalJoinNotSetUp},
		{"join off", &EnrollError{StatusCode: 404}, RefusalJoinOff},
		{"unreadable request", &EnrollError{StatusCode: 400, Code: "bad_request", HubMessage: "Radar Hub could not read this enroll request."}, RefusalUnexpected},
		{"other 403", &EnrollError{StatusCode: 403}, RefusalUnexpected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := enrollJoinStatus(tc.err, hub, true)
			want := JoinStatus{Phase: JoinServiceAccountTokenRejected, HubMessage: tc.err.HubMessage, Refusal: tc.want}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestTunnelJoinStatus(t *testing.T) {
	const agent = "wss://agent.example.com/agent?x=1"
	for _, tc := range []struct {
		name     string
		err      error
		enrolled bool
		want     JoinStatus
	}{
		{"no answer", errors.New("ws dial: dial tcp 10.0.0.1:443: i/o timeout"), false, JoinStatus{Phase: JoinUnreachable, Host: "agent.example.com"}},
		{"token rejected", handshakeRejectionError("Radar Cloud", 401, nil), false, JoinStatus{Phase: JoinTokenRejected}},
		{"enrolled token rejected joins again", &handshakeStatusError{err: errEnrolledTokenRejected, status: 401}, true, JoinStatus{Phase: JoinConnecting}},
		{"proxy refused", handshakeRejectionError("Radar Cloud", 403, nil), false, refused(RefusalUnexpected)},
		{"wrong URL", handshakeRejectionError("Radar Cloud", 404, nil), false, refused(RefusalUnexpected)},
		{"hub down", handshakeRejectionError("Radar Cloud", 502, errors.New("bad handshake")), false, refused(RefusalHubError)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tunnelJoinStatus(tc.err, agent, tc.enrolled); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// An untrusted Hub certificate is shown as unreachable with the certificate
// named, from both the enroll call and the tunnel dial.
func TestUntrustedCertificateJoinStatus(t *testing.T) {
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer hub.Close()
	c, _ := NewEnrollClient(hub.URL, writeKeyFile(t, testKey), nil)
	_, err := c.Enroll(context.Background(), EnrollRequest{})
	got := enrollJoinStatus(err, hub.URL, false)
	if got.Phase != JoinUnreachable || !got.UntrustedCert || got.Host != strings.TrimPrefix(hub.URL, "https://") {
		t.Fatalf("enroll: %+v", got)
	}

	wsURL := "wss" + strings.TrimPrefix(hub.URL, "https") + "/agent"
	_, err = dial(context.Background(), Config{URL: wsURL, Token: "rhc", ClusterID: "c"}, false, nil)
	if got := tunnelJoinStatus(err, wsURL, false); got.Phase != JoinUnreachable || !got.UntrustedCert || !got.TokenMode {
		t.Fatalf("tunnel: %+v (%v)", got, err)
	}
}

func TestEnrollerRecordsTheJoinStatus(t *testing.T) {
	resetJoinState(t)
	fastEnrollDelays(t)
	captureLog(t)
	if got := CurrentJoinStatus(); got.Phase != JoinConnecting {
		t.Fatalf("before any answer: %+v", got)
	}
	cs := newEnrollClientset()
	hub := newFakeHub(t, refusal(403, "pending_approval", ""))
	tunnel := newFakeTunnel()
	startEnroller(t, cs, hub, writeKeyFile(t, testKey), tunnel, NameOptions{})

	eventually(t, "waiting for approval", func() bool { return CurrentJoinStatus().Phase == JoinPendingApproval })
	hub.setReplies(refusal(401, "key_deleted", ""))
	eventually(t, "key rejected", func() bool { return CurrentJoinStatus().Phase == JoinKeyRejected })
	hub.setReplies(joined("rhc_ok"))
	eventually(t, "a tunnel", func() bool { return tunnel.isRunning() })
	if got := CurrentJoinStatus(); got.Phase != JoinConnecting {
		t.Fatalf("joined but tunnel not up yet: %+v", got)
	}
}

func TestEnrollerRecordsAnUnreadableClusterIdentity(t *testing.T) {
	resetJoinState(t)
	fastEnrollDelays(t)
	captureLog(t)
	hub := newFakeHub(t, joined("rhc"))
	startEnroller(t, newEmptyClientset(), hub, writeKeyFile(t, testKey), newFakeTunnel(), NameOptions{})
	eventually(t, "the identity refusal", func() bool { return CurrentJoinStatus() == refused(RefusalClusterIdentity) })
}

func TestRunRecordsTheJoinStatus(t *testing.T) {
	resetJoinState(t)
	captureLog(t)
	var reject atomic.Bool
	reject.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reject.Load() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		serveTestTunnel(t, w, r)
	}))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/agent"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = Run(ctx, Config{URL: wsURL, Token: "rhc", ClusterID: "c", Handler: http.NotFoundHandler()})
		close(done)
	}()
	defer func() { cancel(); <-done }()

	eventually(t, "token rejected", func() bool { return CurrentJoinStatus().Phase == JoinTokenRejected })
	reject.Store(false)
	deadline := time.Now().Add(10 * time.Second)
	for CurrentJoinStatus().Phase != JoinJoined {
		if time.Now().After(deadline) {
			t.Fatalf("never joined: %+v", CurrentJoinStatus())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hub := currentJoinHub.Load(); hub == nil || hub.origin != srv.URL {
		t.Fatalf("join hub = %+v, want %s", hub, srv.URL)
	}
}

func TestHubFrontendURLIsReadOnceAndKept(t *testing.T) {
	resetJoinState(t)
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/config" || fail.Load() {
			http.Error(w, "nope", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"frontend_url":"https://app.example.com/"}`))
	}))
	defer srv.Close()

	if _, ok := HubFrontendURL(context.Background()); ok {
		t.Fatal("a frontend URL before any Hub was configured")
	}
	setJoinHub(srv.URL, nil)

	fail.Store(true)
	if _, ok := HubFrontendURL(context.Background()); ok {
		t.Fatal("a frontend URL from a failing Hub")
	}
	if _, ok := HubFrontendURL(context.Background()); ok || calls.Load() != 1 {
		t.Fatalf("retried right after a failure: %d calls", calls.Load())
	}

	prev := frontendRetryAfter
	frontendRetryAfter = 0
	t.Cleanup(func() { frontendRetryAfter = prev })
	fail.Store(false)
	for range 3 {
		got, ok := HubFrontendURL(context.Background())
		if !ok || got != "https://app.example.com" {
			t.Fatalf("got %q %v", got, ok)
		}
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("Hub config read %d times, want 2 (one failure, then kept)", n)
	}
}

// newEmptyClientset has no kube-system namespace, so the cluster's identity
// cannot be read.
func newEmptyClientset() *fake.Clientset { return fake.NewClientset() }

// serveTestTunnel accepts the tunnel's WebSocket and holds it open until the
// client goes away.
func serveTestTunnel(t *testing.T, w http.ResponseWriter, r *http.Request) {
	ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		t.Errorf("upgrade: %v", err)
		return
	}
	defer ws.Close()
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			return
		}
	}
}

func TestHubFrontendURLOutlivesACancelledPageLoad(t *testing.T) {
	resetJoinState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"frontend_url":"https://app.example.com"}`))
	}))
	defer srv.Close()
	setJoinHub(srv.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, ok := HubFrontendURL(ctx); !ok || got != "https://app.example.com" {
		t.Fatalf("lookup tied to the page request: got %q %v", got, ok)
	}
}

func TestEnrollRedirectIsNotUnreachable(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example.com"+enrollPath, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	c, _ := NewEnrollClient(redirect.URL, writeKeyFile(t, testKey), nil)
	_, err := c.Enroll(context.Background(), EnrollRequest{})
	if got := enrollJoinStatus(err, redirect.URL, false); got != refused(RefusalUnexpected) {
		t.Fatalf("redirect = %+v, want an unexpected answer", got)
	}
}
