package loki

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/skyhook-io/radar/pkg/prom"
)

// fakeLoki answers /loki/api/v1/labels; status other than 200 answers body.
func fakeLoki(t *testing.T, status int, body string, seen *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			seen.Store(r.Header.Clone())
		}
		if r.URL.Path != "/loki/api/v1/labels" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const labelsOK = `{"status":"success","data":["namespace","pod","container"]}`

// newTestClient is a Client with no cluster: no Services, no forwards.
func newTestClient(t *testing.T, rawURL string, headers map[string]string) *Client {
	t.Helper()
	c := NewClient(nil, prom.Connection{URL: rawURL, Headers: headers}, nil)
	c.listServices = func() ([]corev1.Service, bool) { return nil, true }
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestManualURLConnectsAndDetects(t *testing.T) {
	var seen atomic.Value
	srv := fakeLoki(t, 200, labelsOK, &seen)
	c := newTestClient(t, srv.URL, map[string]string{"X-Scope-OrgID": "t"})
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := seen.Load().(http.Header).Get("X-Scope-OrgID"); got != "t" {
		t.Errorf("header = %q", got)
	}
	st := c.Status()
	if !st.Configured || !st.Connected || st.Source != "manual" || st.Labels == nil || st.Labels.Pod != "pod" || st.HistoryReason != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestStatusNeverCarriesSecrets(t *testing.T) {
	srv := fakeLoki(t, 200, labelsOK, nil)
	host := strings.TrimPrefix(srv.URL, "http://")
	c := newTestClient(t, "http://user:pw@"+host+"/?token=x", map[string]string{"Authorization": "Bearer zzz"})
	_ = c.EnsureConnected(context.Background())
	data, _ := json.Marshal(c.Status())
	for _, leak := range []string{"pw", "token=x", "zzz"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("status leaks %q: %s", leak, data)
		}
	}
}

func TestLokiErrorIsRedacted(t *testing.T) {
	srv := fakeLoki(t, 401, "bad Bearer zzz", nil)
	c := newTestClient(t, srv.URL, map[string]string{"Authorization": "Bearer zzz"})
	err := c.EnsureConnected(context.Background())
	if err == nil || strings.Contains(err.Error(), "zzz") {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(c.Status().Error, "zzz") || c.Status().Error == "" {
		t.Fatalf("status error = %q", c.Status().Error)
	}
}

// Invalid settings turn Loki off and show why.
func TestSettingsErrorDisables(t *testing.T) {
	c := NewClient(nil, prom.Connection{}, errors.New("x"))
	st := c.Status()
	if st.Connected || st.Configured || st.Error != "x" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := c.Get(context.Background(), "/loki/api/v1/labels", nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Get with invalid settings = %v", err)
	}
}

type fakeTunnel struct {
	address string
	done    chan struct{}
	stopped atomic.Bool
}

func newFakeTunnel(address string) *fakeTunnel {
	return &fakeTunnel{address: address, done: make(chan struct{})}
}
func (f *fakeTunnel) Address() string       { return f.address }
func (f *fakeTunnel) Done() <-chan struct{} { return f.done }
func (f *fakeTunnel) Stop() {
	if f.stopped.CompareAndSwap(false, true) {
		close(f.done)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

// A tunnel that ends on its own (its pod went away, the connection closed)
// drops the address it served; one replaced or stopped on purpose does not.
func TestForwardLostDropsAddress(t *testing.T) {
	c := newTestClient(t, "", nil)
	srv := fakeLoki(t, 200, labelsOK, nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	var tunnel *fakeTunnel
	c.startForward = func(context.Context, string, string, int) (string, error) {
		tunnel = newFakeTunnel(srv.URL)
		c.holdForward(tunnel)
		return srv.URL, nil
	}
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	replacement := newFakeTunnel(srv.URL)
	c.holdForward(replacement)
	if !tunnel.stopped.Load() {
		t.Fatal("a replaced tunnel kept running")
	}
	time.Sleep(20 * time.Millisecond)
	if !c.Status().Connected {
		t.Fatal("stopping a replaced tunnel dropped the connection")
	}
	close(replacement.done) // ends on its own, not through Stop
	eventually(t, "a lost forward still reads as connected", func() bool { return !c.Status().Connected })
	if !c.Status().Configured {
		t.Fatal("a lost forward retired Loki")
	}
}

func TestDiscoveryPrefersDirectThenForward(t *testing.T) {
	c := newTestClient(t, "", nil)
	srv := fakeLoki(t, 200, labelsOK, nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	var forwarded atomic.Bool
	c.startForward = func(_ context.Context, ns, name string, p int) (string, error) {
		if ns != "logging" || name != "loki" || p != 3100 {
			t.Errorf("forward to %s/%s:%d", ns, name, p)
		}
		forwarded.Store(true)
		return srv.URL, nil
	}
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := c.Status()
	if !forwarded.Load() || st.Source != "discovered" || st.Address != srv.URL || !st.Connected {
		t.Fatalf("status = %+v (the direct Service DNS name can't resolve in tests, so the forward must answer)", st)
	}
}

// A closed Client (its connection retired, or replaced by new settings) is
// never read through again.
func TestCloseDisconnects(t *testing.T) {
	srv := fakeLoki(t, 200, labelsOK, nil)
	c := newTestClient(t, srv.URL, nil)
	_ = c.EnsureConnected(context.Background())
	_ = c.Close()
	if c.Status().Connected {
		t.Fatal("a closed client reads as connected")
	}
	if _, err := c.Get(context.Background(), "/loki/api/v1/labels", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get after Close = %v", err)
	}
}

func TestNoLokiFound(t *testing.T) {
	c := newTestClient(t, "", nil)
	if err := c.EnsureConnected(context.Background()); err == nil || !strings.Contains(err.Error(), "no Loki Service") {
		t.Fatalf("error = %v", err)
	}
}

// Credentials never go to an endpoint nobody named: with headers and no URL,
// discovery doesn't run.
func TestDiscoveryNeverSendsHeaders(t *testing.T) {
	c := newTestClient(t, "", map[string]string{"Authorization": "Bearer zzz"})
	c.listServices = func() ([]corev1.Service, bool) {
		t.Error("discovery ran with credentials and no URL")
		return nil, true
	}
	if err := c.EnsureConnected(context.Background()); err == nil || !strings.Contains(err.Error(), "URL") {
		t.Fatalf("error = %v", err)
	}
}

// A slow attempt doesn't hold its caller past the caller's own deadline.
func TestEnsureConnectedHonoursCallerDeadline(t *testing.T) {
	c := newTestClient(t, "", nil)
	release := make(chan struct{})
	// Let the background attempt finish before the seams are restored.
	t.Cleanup(func() {
		close(release)
		for c.Status().Discovering {
			time.Sleep(time.Millisecond)
		}
	})
	c.listServices = func() ([]corev1.Service, bool) {
		<-release
		return nil, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.EnsureConnected(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v", err)
	}
	if !c.Status().Discovering {
		t.Fatal("the attempt should still be running")
	}
}

// Closing during discovery stops the forward that attempt opened.
func TestCloseDuringDiscoveryStopsItsForward(t *testing.T) {
	c := newTestClient(t, "", nil)
	srv := fakeLoki(t, 200, labelsOK, nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	var stops atomic.Int32
	c.stopForward = func() { stops.Add(1) }
	c.startForward = func(context.Context, string, string, int) (string, error) {
		_ = c.Close() // the connection retires while this attempt runs
		before := stops.Load()
		t.Cleanup(func() {
			if stops.Load() <= before {
				t.Error("the stale attempt's forward was left running")
			}
		})
		return srv.URL, nil
	}
	_ = c.EnsureConnected(context.Background())
}

// A connection found after Close is dropped, and its caller is told the
// connection changed.
func TestCloseDuringAttemptIsNotKept(t *testing.T) {
	var c *Client
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = c.Close() // the connection retires while the probe is answered
		_, _ = w.Write([]byte(labelsOK))
	}))
	t.Cleanup(srv.Close)
	c = newTestClient(t, srv.URL, nil)
	if err := c.EnsureConnected(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if c.Status().Connected {
		t.Fatal("an attempt that ended after Close was kept")
	}
}

// A short header value (a numeric tenant) is not a secret worth scrubbing,
// and replacing it would garble every number in an error.
func TestShortHeaderValuesKeepErrorsReadable(t *testing.T) {
	srv := fakeLoki(t, 401, "no org id 1 for tenant", nil)
	c := newTestClient(t, srv.URL, map[string]string{"X-Scope-OrgID": "1", "Authorization": "Bearer zzzz"})
	err := c.EnsureConnected(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("error = %v", err)
	}
}

// A gateway Service maps port 80 to its pod's own port; a port-forward goes
// to the pod, so it must use that port, numeric or named.
func TestForwardUsesThePodPort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target intstr.IntOrString
	}{{"numeric", intstr.FromInt32(8080)}, {"named", intstr.FromString("http")}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, "", nil)
			srv := fakeLoki(t, 200, labelsOK, nil)
			gw := svc("loki", "loki-gateway", nil, corev1.ServicePort{Name: "http", Port: 80, TargetPort: tc.target})
			gw.Spec.Selector = map[string]string{"app": "gw"}
			c.listServices = func() ([]corev1.Service, bool) { return []corev1.Service{gw}, true }
			c.namedPodPort = func(ns string, sel map[string]string, name string) int {
				if ns == "loki" && sel["app"] == "gw" && name == "http" {
					return 8080
				}
				return 0
			}
			var got atomic.Int32
			c.startForward = func(_ context.Context, _, _ string, p int) (string, error) {
				got.Store(int32(p))
				return srv.URL, nil
			}
			if err := c.EnsureConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got.Load() != 8080 {
				t.Fatalf("forwarded to pod port %d, want 8080", got.Load())
			}
		})
	}
}

// discoveredAt connects through a "forward" to srv, as discovery does.
func discoveredAt(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c := newTestClient(t, "", nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	c.startForward = func(context.Context, string, string, int) (string, error) { return srv.URL, nil }
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

// A read answered after Close belongs to a retired connection.
func TestGetDropsAnAnswerAfterClose(t *testing.T) {
	var c *Client
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/read" {
			_ = c.Close()
		}
		_, _ = w.Write([]byte(labelsOK))
	}))
	t.Cleanup(srv.Close)
	c = newTestClient(t, srv.URL, nil)
	if _, err := c.Get(context.Background(), "/read", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v, want the answer dropped", err)
	}
}

// A read cancelled by its caller, or timed out, says nothing about Loki.
func TestCancelledReadKeepsTheConnection(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(labelsOK))
	}))
	t.Cleanup(slow.Close)
	c := discoveredAt(t, slow)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Get(ctx, "/slow", nil); err == nil {
		t.Fatal("want an error")
	}
	if _, ok := c.Labels(); !ok {
		t.Fatal("a cancelled read dropped the connection")
	}
}

// A read that fails after Loki was found again must not drop the new
// connection, even when it reuses the same local address.
func TestOldFailedReadKeepsANewConnection(t *testing.T) {
	var c *Client
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/read" {
			c.mu.Lock()
			c.baseURL = "" // the forward was lost ...
			c.mu.Unlock()
			if err := c.EnsureConnected(context.Background()); err != nil { // ... and found again
				t.Error(err)
			}
			conn, _, _ := w.(http.Hijacker).Hijack()
			_, _ = conn.Write([]byte("not http\r\n\r\n")) // then the old read fails
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte(labelsOK))
	}))
	t.Cleanup(srv.Close)
	c = discoveredAt(t, srv)
	if _, err := c.Get(context.Background(), "/read", nil); err == nil {
		t.Fatal("want an error")
	}
	if _, ok := c.Labels(); !ok {
		t.Fatal("the old read dropped the new connection")
	}
}

// Close doesn't wait for a slow attempt.
func TestCloseCancelsARunningAttempt(t *testing.T) {
	c := newTestClient(t, "", nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	started := make(chan struct{})
	c.startForward = func(ctx context.Context, _, _ string, _ int) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	first := make(chan error, 1)
	go func() { first <- c.EnsureConnected(context.Background()) }()
	<-started
	_ = c.Close()
	select {
	case err := <-first:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close left the attempt running")
	}
}

// After a failure, status polls don't start discovery again until the
// cooldown has passed.
func TestKickBacksOffAfterAFailure(t *testing.T) {
	c := newTestClient(t, "", nil)
	var lists atomic.Int32
	c.listServices = func() ([]corev1.Service, bool) { lists.Add(1); return nil, true }
	_ = c.EnsureConnected(context.Background())
	for range 5 {
		c.Kick()
		time.Sleep(5 * time.Millisecond)
	}
	for c.Status().Discovering {
		time.Sleep(time.Millisecond)
	}
	if n := lists.Load(); n != 1 {
		t.Fatalf("discovery ran %d times, want 1", n)
	}
}

// Invalid settings show no address, and their error no credential.
func TestSettingsErrorShowsNoAddress(t *testing.T) {
	c := NewClient(nil, prom.Connection{URL: "http://loki.example.com:3100", Headers: map[string]string{"Authorization": "Bearer secret-token"}}, errors.New("bad header Bearer secret-token"))
	st := c.Status()
	if st.Address != "" || strings.Contains(st.Error, "secret-token") {
		t.Fatalf("status = %+v", st)
	}
}

// Services Radar can't list are not "no Loki".
func TestServicesUnreadable(t *testing.T) {
	c := newTestClient(t, "", nil)
	c.listServices = func() ([]corev1.Service, bool) { return nil, false }
	if err := c.EnsureConnected(context.Background()); err == nil || !strings.Contains(err.Error(), "Radar can't list Services") {
		t.Fatalf("error = %v", err)
	}
}

// A candidate whose forward never answers leaves time for the next one.
func TestHungForwardDoesNotStallDiscovery(t *testing.T) {
	c := newTestClient(t, "", nil)
	saved := forwardProbeTimeout
	t.Cleanup(func() { forwardProbeTimeout = saved })
	forwardProbeTimeout = 100 * time.Millisecond
	hung := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hung }))
	t.Cleanup(func() { close(hung); slow.Close() })
	good := fakeLoki(t, 200, labelsOK, nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("logging", "loki-gateway", nil, port("http", 80)), svc("logging", "loki", nil, port("http-metrics", 3100))}, true
	}
	c.startForward = func(_ context.Context, _, name string, _ int) (string, error) {
		if name == "loki-gateway" {
			return slow.URL, nil
		}
		return good.URL, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.EnsureConnected(ctx); err != nil {
		t.Fatal(err)
	}
}

// The configured cluster reaches the labels History reads, and a label the
// operator named replaces the detected one.
func TestClusterSettingOverlaysLabels(t *testing.T) {
	t.Cleanup(func() { SetCluster("", "", false) })
	srv := fakeLoki(t, 200, `{"status":"success","data":["namespace","pod","cluster","region_cluster"]}`, nil)
	c := newTestClient(t, srv.URL, nil)
	SetCluster("region_cluster", "prod", true)
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
	l, _ := c.Labels()
	if l.Cluster != "region_cluster" || l.ClusterValue != "prod" || !l.ClusterRequired {
		t.Fatalf("labels = %+v", l)
	}
	SetCluster("", "", true)
	if st := c.Status(); st.HistoryReason == "" {
		t.Fatalf("status = %+v", st)
	}
}

// A read inside the cooldown after a failure doesn't start discovery again.
func TestEnsureConnectedBacksOffAfterAFailure(t *testing.T) {
	c := newTestClient(t, "", nil)
	var lists atomic.Int32
	c.listServices = func() ([]corev1.Service, bool) { lists.Add(1); return nil, true }
	_ = c.EnsureConnected(context.Background())
	for range 5 {
		if err := c.EnsureConnected(context.Background()); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no Loki Service") {
			t.Fatalf("error = %v", err)
		}
	}
	if n := lists.Load(); n != 1 {
		t.Fatalf("discovery ran %d times, want 1", n)
	}
}

// A shared Radar only takes a Loki from the known Loki namespaces or its own.
func TestRestrictedDiscoveryIgnoresOtherNamespaces(t *testing.T) {
	c := newTestClient(t, "", nil)
	t.Cleanup(func() { SetDiscoveryScope(false, "") })
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("team-a", "loki-gateway", nil, port("http", 80))}, true
	}
	c.startForward = func(context.Context, string, string, int) (string, error) {
		t.Error("forwarded to a Service outside the Loki namespaces")
		return "", errors.New("no")
	}
	SetDiscoveryScope(true, "radar")
	if err := c.EnsureConnected(context.Background()); err == nil || !strings.Contains(err.Error(), "--loki-url") {
		t.Fatalf("error = %v", err)
	}
	if st := c.Status(); !strings.Contains(st.Error, "--loki-url") {
		t.Fatalf("status = %+v", st)
	}
}

func TestRestrictedDiscoveryTakesRadarsNamespace(t *testing.T) {
	c := newTestClient(t, "", nil)
	t.Cleanup(func() { SetDiscoveryScope(false, "") })
	srv := fakeLoki(t, 200, labelsOK, nil)
	c.listServices = func() ([]corev1.Service, bool) {
		return []corev1.Service{svc("radar", "loki", nil, port("http-metrics", 3100))}, true
	}
	c.startForward = func(context.Context, string, string, int) (string, error) { return srv.URL, nil }
	SetDiscoveryScope(true, "radar")
	if err := c.EnsureConnected(context.Background()); err != nil {
		t.Fatal(err)
	}
}
