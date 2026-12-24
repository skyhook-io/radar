package cloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// admissionHub is a Hub that sends the given admission messages right after
// the upgrade, then holds the tunnel open until the client goes.
func admissionHub(t *testing.T, dials *atomic.Int32, sawHeader *atomic.Bool, send <-chan string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		if r.Header.Get(admissionMessagesHeader) == "1" {
			sawHeader.Store(true)
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer ws.Close()
		go func() {
			for msg := range send {
				if err := ws.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
					return
				}
			}
		}()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
}

func runAgainst(t *testing.T, srv *httptest.Server) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/agent"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = Run(ctx, Config{URL: wsURL, Token: "rhc", ClusterID: "c", Handler: http.NotFoundHandler()})
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func TestAdmissionPendingThenAccepted(t *testing.T) {
	resetJoinState(t)
	captureLog(t)
	var dials atomic.Int32
	var sawHeader atomic.Bool
	send := make(chan string, 4)
	srv := admissionHub(t, &dials, &sawHeader, send)
	defer srv.Close()
	defer close(send)

	send <- `{"type":"admission","decision":"pending"}`
	runAgainst(t, srv)
	eventually(t, "the Hub saw the header", func() bool { return sawHeader.Load() })
	// Pending keeps the cluster connecting: the open tunnel alone must not
	// mark it joined.
	time.Sleep(200 * time.Millisecond)
	if got := CurrentJoinStatus().Phase; got != JoinConnecting {
		t.Fatalf("status while pending = %q, want %q", got, JoinConnecting)
	}

	send <- `{"type":"admission","decision":"accepted"}`
	eventually(t, "joined", func() bool { return CurrentJoinStatus().Phase == JoinJoined })
	if n := dials.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

func TestAdmissionRefusedForVCPULimitWaitsBeforeDialingAgain(t *testing.T) {
	resetJoinState(t)
	captureLog(t)
	prev := admissionRetryInterval
	admissionRetryInterval = time.Hour
	t.Cleanup(func() { admissionRetryInterval = prev })

	var dials atomic.Int32
	var sawHeader atomic.Bool
	send := make(chan string, 4)
	srv := admissionHub(t, &dials, &sawHeader, send)
	defer srv.Close()
	defer close(send)

	send <- `{"type":"admission","decision":"pending"}`
	send <- `{"type":"admission","decision":"refused","reason":"vcpu_limit","max_vcpu":64,"cluster_vcpu":96.5}`
	runAgainst(t, srv)

	want := JoinStatus{Phase: JoinPlanLimit}
	eventually(t, "vCPU limit", func() bool { return CurrentJoinStatus() == want })
	// The session ends on the refusal, and the status must outlive it.
	time.Sleep(300 * time.Millisecond)
	if got := CurrentJoinStatus(); got != want {
		t.Fatalf("status after the session ended = %+v, want %+v", got, want)
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("dialed %d times right after a refusal, want 1", n)
	}
}

func TestAdmissionMessagesMapToJoinStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		msg     string
		want    JoinStatus
		refuses bool
	}{
		{"vcpu limit", `{"type":"admission","decision":"refused","reason":"vcpu_limit"}`, JoinStatus{Phase: JoinPlanLimit}, true},
		{"unknown reason", `{"type":"admission","decision":"refused","reason":"something_new"}`, refused(JoinRefusal("something_new")), true},
		{"unknown decision is ignored", `{"type":"admission","decision":"maybe"}`, JoinStatus{Phase: JoinConnecting}, false},
		{"other message types are ignored", `{"type":"hello","decision":"refused"}`, JoinStatus{Phase: JoinConnecting}, false},
		{"not JSON is ignored", `refused`, JoinStatus{Phase: JoinConnecting}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetJoinState(t)
			captureLog(t)
			a := &tunnelAdmission{}
			err := a.handleText([]byte(tc.msg))
			if (err != nil) != tc.refuses || a.wasRefused() != tc.refuses {
				t.Fatalf("err = %v, refused = %v, want refusal %v", err, a.wasRefused(), tc.refuses)
			}
			if got := CurrentJoinStatus(); got != tc.want {
				t.Fatalf("status = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A Hub message read before the dial returns must not be overwritten by the
// joined status the loop sets once the tunnel is up.
func TestAdmissionMessageBeforeConnectedWins(t *testing.T) {
	resetJoinState(t)
	captureLog(t)
	a := &tunnelAdmission{}
	if err := a.handleText([]byte(`{"type":"admission","decision":"pending"}`)); err != nil {
		t.Fatal(err)
	}
	a.connected()
	if got := CurrentJoinStatus(); got.Phase != JoinConnecting {
		t.Fatalf("status = %+v, want still connecting", got)
	}
}

func TestFormatVCPU(t *testing.T) {
	for in, want := range map[float64]string{64: "64", 96.5: "96.5", 0.26: "0.3", 12.04: "12"} {
		if got := FormatVCPU(in); got != want {
			t.Errorf("FormatVCPU(%v) = %q, want %q", in, got, want)
		}
	}
}

// A Hub that can't read the count in time closes the tunnel while the cluster
// is still pending. The page keeps saying the cluster is connecting, and
// Radar dials again with its normal backoff, not the refusal wait.
func TestAdmissionPendingSurvivesAClosedTunnel(t *testing.T) {
	resetJoinState(t)
	captureLog(t)
	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer ws.Close()
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"admission","decision":"pending"}`))
		_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(1013, "count_pending"))
	}))
	defer srv.Close()

	runAgainst(t, srv)
	eventually(t, "dialed again", func() bool { return dials.Load() >= 2 })
	if got := CurrentJoinStatus().Phase; got != JoinConnecting {
		t.Fatalf("status after the Hub closed a pending tunnel = %q, want %q", got, JoinConnecting)
	}
}
