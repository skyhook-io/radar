package traffic

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	flowpb "github.com/cilium/cilium/api/v1/flow"
	observerpb "github.com/cilium/cilium/api/v1/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/skyhook-io/radar/internal/portforward"
)

type stubObserver struct {
	observerpb.UnimplementedObserverServer
}

func (s *stubObserver) ServerStatus(ctx context.Context, req *observerpb.ServerStatusRequest) (*observerpb.ServerStatusResponse, error) {
	return &observerpb.ServerStatusResponse{}, nil
}

// startStubRelay serves a minimal Hubble observer on 127.0.0.1 and returns its
// port. Pass nil creds for plaintext.
func startStubRelay(t *testing.T, creds credentials.TransportCredentials) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var opts []grpc.ServerOption
	if creds != nil {
		opts = append(opts, grpc.Creds(creds))
	}
	srv := grpc.NewServer(opts...)
	observerpb.RegisterObserverServer(srv, &stubObserver{})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return lis.Addr().(*net.TCPAddr).Port
}

func relayService(port int, targetPort intstr.IntOrString) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: hubbleRelayService, Namespace: "kube-system"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "127.0.0.1",
			Ports:     []corev1.ServicePort{{Port: int32(port), TargetPort: targetPort}},
		},
	}
}

func TestConnectDirectPlaintext(t *testing.T) {
	port := startStubRelay(t, nil)
	client := fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245)))

	h := NewHubbleSource(client)
	h.relayNamespace = "kube-system"

	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !info.Connected {
		t.Fatalf("expected connected, got error: %s", info.Error)
	}
	wantAddr := fmt.Sprintf("127.0.0.1:%d", port)
	if info.Address != wantAddr {
		t.Errorf("Address = %q, want %q", info.Address, wantAddr)
	}
	if info.LocalPort != 0 {
		t.Errorf("LocalPort = %d, want 0 (no port-forward in direct mode)", info.LocalPort)
	}
	if pf := h.forward.Info(); pf.Connected {
		t.Error("direct connect must not involve the port-forward registry")
	}

	// The lazy Service fetch must fill both ports, not just the container port.
	if h.servicePort != port {
		t.Errorf("servicePort = %d, want %d", h.servicePort, port)
	}
	if h.relayPort != 4245 {
		t.Errorf("relayPort = %d, want 4245", h.relayPort)
	}

	// Repeat Connect reuses the live connection and reports the real address,
	// not a reconstructed localhost:0.
	info2, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("repeat Connect: %v", err)
	}
	if !info2.Connected || info2.Address != wantAddr {
		t.Errorf("repeat Connect = {connected:%v addr:%q}, want {true %q}", info2.Connected, info2.Address, wantAddr)
	}

	// Reporter: direct mode is authoritative from stored state.
	ci := h.ConnectionInfo()
	if !ci.Connected || ci.Address != wantAddr {
		t.Errorf("ConnectionInfo = {connected:%v addr:%q}, want {true %q}", ci.Connected, ci.Address, wantAddr)
	}
}

func TestConnectDirectTLSWithSANDiscovery(t *testing.T) {
	cert, pool := selfSignedCert(t, "relay.test.example")
	port := startStubRelay(t, credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}}))
	client := fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245)))

	h := NewHubbleSource(client)
	h.relayNamespace = "kube-system"
	h.useTLS = true
	// Deliberately wrong ServerName: SAN discovery must find the real one.
	h.tlsConfig = &tls.Config{
		RootCAs:    pool,
		ServerName: "hubble-relay.kube-system.svc.cluster.local",
		MinVersion: tls.VersionTLS12,
	}

	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !info.Connected {
		t.Fatalf("expected TLS connect via SAN discovery, got error: %s", info.Error)
	}
	if info.LocalPort != 0 {
		t.Errorf("LocalPort = %d, want 0 (direct mode)", info.LocalPort)
	}
}

func TestConnectBothLanesFailReportsBoth(t *testing.T) {
	closedPort := reserveClosedPort(t)
	client := fake.NewSimpleClientset(relayService(closedPort, intstr.FromInt(4245)))

	h := NewHubbleSource(client)
	h.relayNamespace = "kube-system"

	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if info.Connected {
		t.Fatal("expected failure")
	}
	for _, want := range []string{"direct connection to", "port-forward fallback failed"} {
		if !strings.Contains(info.Error, want) {
			t.Errorf("error %q missing %q", info.Error, want)
		}
	}
}

func TestHubbleClosedForwardManagerSkipsDirectDial(t *testing.T) {
	for _, closeDuringStart := range []bool{false, true} {
		name := "already closed"
		if closeDuringStart {
			name = "closed during Start"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			port := listener.Addr().(*net.TCPAddr).Port
			client := fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245)))
			manager := portforward.NewManager(client, &rest.Config{}, "ctx")
			defer manager.Close()
			if closeDuringStart {
				client.PrependReactor("get", "services", func(ktesting.Action) (bool, runtime.Object, error) {
					manager.Close()
					return true, nil, portforward.ErrClosed
				})
			} else {
				manager.Close()
			}

			h := NewHubbleSource(client)
			defer h.Close()
			h.forwards = manager
			h.servicePort, h.relayPort = port, 4245
			h.clusterIP, h.probedAddr = "127.0.0.1", listener.Addr().String()

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			info, err := h.Connect(ctx, "ctx")
			if !manager.Closed() {
				t.Fatal("manager never closed during Start")
			}
			listener.SetDeadline(time.Now().Add(100 * time.Millisecond))
			conn, acceptErr := listener.AcceptTCP()
			if acceptErr == nil {
				conn.Close()
				t.Fatal("Connect dialed the old relay after the forward manager closed")
			}
			if timeout, ok := acceptErr.(net.Error); !ok || !timeout.Timeout() {
				t.Fatal(acceptErr)
			}
			if ctx.Err() != nil || info != nil || !errors.Is(err, portforward.ErrClosed) {
				t.Fatalf("Connect did not promptly report the closed manager: info=%+v err=%v context=%v", info, err, ctx.Err())
			}
		})
	}
}

func TestComposeConnectErrorForbiddenRemediation(t *testing.T) {
	forbidden := errors.New(`port-forward failed: error upgrading connection: pods "hubble-relay-x" is forbidden: User "system:serviceaccount:radar:radar" cannot create resource "pods/portforward" in API group "" in the namespace "kube-system"`)

	// Unreachable direct lane + forbidden forward: both remediations apply.
	msg := composeConnectError("10.0.0.1:80", errDirectUnreachable, forbidden)
	for _, want := range []string{"rbac.portForward=true", "allow network traffic"} {
		if !strings.Contains(msg, want) {
			t.Errorf("forbidden error %q missing remediation %q", msg, want)
		}
	}

	// Direct lane reached the relay but failed TLS: opening the network path
	// would fix nothing, so only the RBAC remediation applies.
	tlsFailed := composeConnectError("10.0.0.1:80", errors.New("TLS gRPC connection test failed"), forbidden)
	if !strings.Contains(tlsFailed, "rbac.portForward=true") {
		t.Errorf("forbidden error %q missing RBAC remediation", tlsFailed)
	}
	if strings.Contains(tlsFailed, "allow network traffic") {
		t.Errorf("TLS failure should not suggest opening the network path: %q", tlsFailed)
	}

	plain := composeConnectError("10.0.0.1:80", errDirectUnreachable, errors.New("port-forward timed out"))
	if strings.Contains(plain, "rbac.portForward") {
		t.Errorf("non-RBAC failure should not carry RBAC remediation: %q", plain)
	}
}

func TestStaleUnreachableCacheHealsViaDirectRetry(t *testing.T) {
	port := startStubRelay(t, nil)
	client := fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245)))

	h := NewHubbleSource(client)
	h.relayNamespace = "kube-system"
	h.servicePort = port
	h.relayPort = 4245
	h.clusterIP = "127.0.0.1"
	// Stale cached verdict: unreachable, though the relay actually answers —
	// e.g. a background probe that raced relay startup. The port-forward
	// fallback is dead here too (no K8s clients wired), so Connect must
	// retry the direct lane for real instead of failing on the stale cache.
	h.probedAddr = fmt.Sprintf("127.0.0.1:%d", port)
	h.probeReachable = false

	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !info.Connected {
		t.Fatalf("stale cache should not defeat a reachable relay: %s", info.Error)
	}
	if info.LocalPort != 0 {
		t.Errorf("LocalPort = %d, want 0 (direct mode)", info.LocalPort)
	}
	h.mu.RLock()
	healed := h.probeReachable
	h.mu.RUnlock()
	if !healed {
		t.Error("successful retry should refresh the cached verdict")
	}
}

func TestProbeGenerationsKeepNewestVerdict(t *testing.T) {
	h := NewHubbleSource(fake.NewSimpleClientset())

	// A probe launches, then an inline observation lands first as a newer
	// generation: the probe's late write must be refused.
	h.mu.Lock()
	h.probeSeq++
	earlyGen := h.probeSeq
	h.recordProbeLocked("10.0.0.1:80", true)
	h.mu.Unlock()

	if h.applyProbeResult(earlyGen, "10.0.0.1:80", false) {
		t.Error("stale probe generation was applied over a newer verdict")
	}
	h.mu.RLock()
	reachable := h.probeReachable
	h.mu.RUnlock()
	if !reachable {
		t.Error("older probe overwrote a newer inline verdict")
	}

	// A probe launched after the inline observation is newer information and
	// must win.
	h.mu.Lock()
	h.probeSeq++
	lateGen := h.probeSeq
	h.mu.Unlock()
	if !h.applyProbeResult(lateGen, "10.0.0.1:80", false) {
		t.Error("newer probe generation was refused")
	}
}

func TestDetectKicksBackgroundProbe(t *testing.T) {
	port := startStubRelay(t, nil)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "hubble-relay-abc", Namespace: "kube-system",
			Labels: map[string]string{"k8s-app": "hubble-relay"},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	client := fake.NewSimpleClientset(pod, relayService(port, intstr.FromInt(4245)))

	h := NewHubbleSource(client)
	result, err := h.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !result.Available {
		t.Fatalf("expected detection, got: %s", result.Message)
	}

	wantAddr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.RLock()
		addr, reachable := h.probedAddr, h.probeReachable
		h.mu.RUnlock()
		if addr == wantAddr {
			if !reachable {
				t.Errorf("probe of live stub reported unreachable")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("Detect did not populate the background probe cache")
}

func TestConnectRefusedAfterClose(t *testing.T) {
	h := NewHubbleSource(fake.NewSimpleClientset())
	h.relayNamespace = "kube-system"
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if info.Connected || !strings.Contains(info.Error, "closed") {
		t.Errorf("closed source Connect = {connected:%v err:%q}, want refusal", info.Connected, info.Error)
	}

	c := &CarettaSource{}
	if err := c.Close(); err != nil {
		t.Fatalf("caretta Close: %v", err)
	}
	cInfo, err := c.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("caretta Connect: %v", err)
	}
	if cInfo.Connected || !strings.Contains(cInfo.Error, "closed") {
		t.Errorf("closed caretta Connect = {connected:%v err:%q}, want refusal", cInfo.Connected, cInfo.Error)
	}
}

func TestForwardMatches(t *testing.T) {
	live := &portforward.ConnectionInfo{
		Connected: true, Namespace: "kube-system", ServiceName: hubbleRelayService, ContextName: "ctx-a",
	}
	if !forwardMatches(live, "kube-system", hubbleRelayService, "ctx-a") {
		t.Error("matching live forward rejected")
	}
	foreign := &portforward.ConnectionInfo{
		Connected: true, Namespace: "caretta", ServiceName: "caretta-vm", ContextName: "ctx-a",
	}
	if forwardMatches(foreign, "kube-system", hubbleRelayService, "ctx-a") {
		t.Error("another source's forward accepted as hubble's")
	}
	otherCluster := &portforward.ConnectionInfo{
		Connected: true, Namespace: "kube-system", ServiceName: hubbleRelayService, ContextName: "ctx-b",
	}
	if forwardMatches(otherCluster, "kube-system", hubbleRelayService, "ctx-a") {
		t.Error("previous cluster's forward accepted")
	}
	if forwardMatches(&portforward.ConnectionInfo{Connected: false}, "kube-system", hubbleRelayService, "ctx-a") {
		t.Error("dead forward accepted")
	}
}

func TestHubbleConnectionInfoPortForwardModeUsesRegistry(t *testing.T) {
	h := NewHubbleSource(fake.NewSimpleClientset())
	h.isConnected = true
	h.viaPortForward = true
	h.connectedAddr = "localhost:55555"

	// No live forward in the registry: a dead forward must not read as connected.
	if ci := h.ConnectionInfo(); ci.Connected {
		t.Error("dead port-forward reported as connected")
	}
}

func TestHubbleConnectionInfoDisconnected(t *testing.T) {
	h := NewHubbleSource(fake.NewSimpleClientset())
	if ci := h.ConnectionInfo(); ci.Connected {
		t.Error("fresh source reported as connected")
	}
}

func TestManagerGetConnectionInfoUsesReporter(t *testing.T) {
	h := NewHubbleSource(fake.NewSimpleClientset())
	h.isConnected = true
	h.connectedAddr = "10.0.0.7:80"
	h.relayNamespace = "kube-system"

	m := &Manager{activeSource: h}
	ci := m.GetConnectionInfo()
	if !ci.Connected || ci.Address != "10.0.0.7:80" {
		t.Errorf("GetConnectionInfo = {connected:%v addr:%q}, want direct reporter state", ci.Connected, ci.Address)
	}

	// No active source: registry fallback.
	m2 := &Manager{}
	if ci := m2.GetConnectionInfo(); ci.Connected {
		t.Error("empty manager reported as connected")
	}
}

func TestCarettaConnectionInfoModes(t *testing.T) {
	direct := &CarettaSource{
		prometheusAddr:   "http://caretta-vm.caretta.svc.cluster.local:8428",
		metricsNamespace: "caretta",
		metricsService:   "caretta-vm",
		currentContext:   "test-ctx",
	}
	if ci := direct.ConnectionInfo(); !ci.Connected || ci.ServiceName != "caretta-vm" {
		t.Errorf("direct binding = {connected:%v svc:%q}, want {true caretta-vm}", ci.Connected, ci.ServiceName)
	}

	deadForward := &CarettaSource{
		forward:          &portforward.Handle{},
		prometheusAddr:   "http://localhost:54321",
		metricsNamespace: "caretta",
		metricsService:   "caretta-vm",
		currentContext:   "test-ctx",
	}
	if ci := deadForward.ConnectionInfo(); ci.Connected {
		t.Error("dead forward binding reported as connected")
	}

	manual := &CarettaSource{
		prometheusAddr: "http://localhost:9090",
		metricsURL:     "http://localhost:9090",
		currentContext: "test-ctx",
	}
	if ci := manual.ConnectionInfo(); !ci.Connected {
		t.Error("manual localhost URL reported as disconnected")
	}

	if ci := (&CarettaSource{}).ConnectionInfo(); ci.Connected {
		t.Error("unbound source reported as connected")
	}
}

func TestResolveRelayPorts(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "hubble-relay-abc", Namespace: "kube-system",
			Labels: map[string]string{"k8s-app": "hubble-relay"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:  "hubble-relay",
			Ports: []corev1.ContainerPort{{Name: "grpc", ContainerPort: 4245}},
		}}},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: hubbleRelayService, Namespace: "kube-system"},
		Spec: corev1.ServiceSpec{
			ClusterIP: "10.96.0.10",
			Selector:  map[string]string{"k8s-app": "hubble-relay"},
			Ports:     []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("grpc")}},
		},
	}
	client := fake.NewSimpleClientset(pod, svc)

	h := NewHubbleSource(client)
	h.relayNamespace = "kube-system"

	got := h.resolveTargetPort(context.Background(), svc)
	if got != 4245 {
		t.Errorf("resolveTargetPort = %d, want 4245 (named port)", got)
	}
}

func TestDirectAddress(t *testing.T) {
	h := &HubbleSource{servicePort: 80, clusterIP: "10.96.0.10"}
	if got := h.directAddressLocked("kube-system"); got != "10.96.0.10:80" {
		t.Errorf("clusterIP address = %q", got)
	}

	// Headless DNS resolves to pod IPs — the container port is the only one
	// that answers there.
	headless := &HubbleSource{servicePort: 443, relayPort: 4245, clusterIP: corev1.ClusterIPNone}
	if got := headless.directAddressLocked("cilium"); got != "hubble-relay.cilium.svc:4245" {
		t.Errorf("headless address = %q", got)
	}
}

func selfSignedCert(t *testing.T, san string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: san},
		DNSNames:              []string{san},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// reserveClosedPort returns a port that briefly listened and is now closed, so
// dialing it is refused immediately.
func reserveClosedPort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	lis.Close()
	return port
}

// slowStatusRelay is a Relay with one node it cannot reach: ServerStatus
// waits on that node until the caller gives up, while the health service and
// flows from the other nodes answer at once.
type slowStatusRelay struct {
	observerpb.UnimplementedObserverServer
}

func (s *slowStatusRelay) ServerStatus(ctx context.Context, req *observerpb.ServerStatusRequest) (*observerpb.ServerStatusResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *slowStatusRelay) GetFlows(req *observerpb.GetFlowsRequest, stream grpc.ServerStreamingServer[observerpb.GetFlowsResponse]) error {
	return stream.Send(&observerpb.GetFlowsResponse{ResponseTypes: &observerpb.GetFlowsResponse_Flow{Flow: &flowpb.Flow{
		Time:        timestamppb.Now(),
		Source:      &flowpb.Endpoint{Namespace: "shop", PodName: "frontend-1"},
		Destination: &flowpb.Endpoint{Namespace: "shop", PodName: "cart-1"},
		L4:          &flowpb.Layer4{Protocol: &flowpb.Layer4_TCP{TCP: &flowpb.TCP{DestinationPort: 7070}}},
	}}})
}

// startRelayServer serves srv's registrations on 127.0.0.1 and returns the
// port. Pass nil creds for plaintext.
func startRelayServer(t *testing.T, creds credentials.TransportCredentials, register func(*grpc.Server), extra ...grpc.ServerOption) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	opts := extra
	if creds != nil {
		opts = append(opts, grpc.Creds(creds))
	}
	srv := grpc.NewServer(opts...)
	register(srv)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return lis.Addr().(*net.TCPAddr).Port
}

func slowStatusRelayWithHealth(st healthpb.HealthCheckResponse_ServingStatus) func(*grpc.Server) {
	return func(srv *grpc.Server) {
		observerpb.RegisterObserverServer(srv, &slowStatusRelay{})
		hs := health.NewServer()
		hs.SetServingStatus(hubbleObserverHealthService, st)
		healthpb.RegisterHealthServer(srv, hs)
	}
}

func shortStatusTimeout(t *testing.T) {
	t.Helper()
	prev := hubbleStatusTimeout
	hubbleStatusTimeout = 300 * time.Millisecond
	t.Cleanup(func() { hubbleStatusTimeout = prev })
}

func connectTo(t *testing.T, port int, tlsCfg *tls.Config) (*HubbleSource, *portforward.ConnectionInfo) {
	t.Helper()
	h := NewHubbleSource(fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245))))
	h.relayNamespace = "kube-system"
	if tlsCfg != nil {
		h.useTLS = true
		h.tlsConfig = tlsCfg
	}
	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return h, info
}

func TestConnectRelayWithSlowStatusStillConnects(t *testing.T) {
	shortStatusTimeout(t)
	port := startRelayServer(t, nil, slowStatusRelayWithHealth(healthpb.HealthCheckResponse_SERVING))

	h, info := connectTo(t, port, nil)
	if !info.Connected {
		t.Fatalf("a Relay whose ServerStatus is slow must still connect, got error: %s", info.Error)
	}
	// The reuse check runs the same test and must not drop the connection.
	if info2, err := h.Connect(context.Background(), "test-ctx"); err != nil || !info2.Connected {
		t.Fatalf("repeat Connect = %+v, %v; want connected", info2, err)
	}
	resp, err := h.GetFlows(context.Background(), FlowOptions{})
	if err != nil {
		t.Fatalf("GetFlows: %v", err)
	}
	if len(resp.Flows) != 1 {
		t.Fatalf("GetFlows returned %d flows, want the 1 the Relay sent", len(resp.Flows))
	}
}

func TestHubbleCancelledRecheckKeepsForward(t *testing.T) {
	entered := make(chan struct{})
	var blockCheck atomic.Bool
	relay := startRelayServer(t, nil, slowStatusRelayWithHealth(healthpb.HealthCheckResponse_SERVING),
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if info.FullMethod == healthpb.Health_Check_FullMethodName && blockCheck.CompareAndSwap(true, false) {
				close(entered)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return handler(ctx, req)
		}))
	svc := relayService(reserveClosedPort(t), intstr.FromInt(4245))
	svc.TypeMeta = metav1.TypeMeta{Kind: "Service", APIVersion: "v1"}
	svc.Spec.Selector = map[string]string{"app": "hubble-relay"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/kube-system/services/hubble-relay", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(svc)
	})
	mux.HandleFunc("GET /api/v1/namespaces/kube-system/pods", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"relay"},"status":{"phase":"Running"}}]}`)
	})
	mux.HandleFunc("POST /api/v1/namespaces/kube-system/pods/relay/portforward", func(w http.ResponseWriter, r *http.Request) {
		if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
			return
		}
		conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, replied <-chan struct{}) error {
			if stream.Headers().Get(corev1.StreamType) == corev1.StreamTypeData {
				go func() {
					<-replied
					defer stream.Close()
					backend, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", relay), time.Second)
					if err != nil {
						return
					}
					defer backend.Close()
					go func() {
						io.Copy(backend, stream)
						backend.Close()
					}()
					io.Copy(stream, backend)
				}()
			}
			return nil
		})
		if conn != nil {
			<-conn.CloseChan()
		}
	})
	api := httptest.NewServer(mux)
	defer api.Close()
	cfg := &rest.Config{Host: api.URL}
	client := kubernetes.NewForConfigOrDie(cfg)
	h := NewHubbleSource(client)
	h.forwards = portforward.NewManager(client, cfg, "ctx")
	defer h.forwards.Close()
	defer h.Close()
	info, err := h.Connect(t.Context(), "ctx")
	if err != nil || !info.Connected || !h.forward.Alive() {
		t.Fatalf("initial forwarded Connect = %+v, %v", info, err)
	}
	original, grpcConn := h.forward, h.grpcConn

	blockCheck.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = h.Connect(ctx, "ctx")
	}()
	select {
	case <-entered:
	case <-finished:
		t.Fatal("Connect returned before rechecking the relay")
	case <-time.After(5 * time.Second):
		t.Fatal("recheck did not reach the relay health service")
	}
	cancel()
	<-finished
	if !original.Alive() || h.forward != original || h.grpcConn != grpcConn {
		t.Fatal("cancelled recheck closed the original relay binding")
	}
	info = h.ConnectionInfo()
	if !info.Connected || info.LocalPort != original.Info().LocalPort {
		t.Fatalf("original tunnel no longer reported as connected: %+v", info)
	}
	response, err := h.GetFlows(t.Context(), FlowOptions{})
	if err != nil || len(response.Flows) != 1 || response.Warning != "" {
		t.Fatalf("flow read through the original tunnel = %+v, %v", response, err)
	}
}

func TestConnectRelayWithNoNodesYetConnects(t *testing.T) {
	shortStatusTimeout(t)
	port := startRelayServer(t, nil, slowStatusRelayWithHealth(healthpb.HealthCheckResponse_NOT_SERVING))
	if _, info := connectTo(t, port, nil); !info.Connected {
		t.Fatalf("NOT_SERVING is an answer from Relay and must connect, got error: %s", info.Error)
	}
}

func TestConnectHungEndpointIsNotARelay(t *testing.T) {
	shortStatusTimeout(t)
	// Completes the HTTP/2 handshake but never answers a call.
	hang := grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		<-stream.Context().Done()
		return stream.Context().Err()
	})
	port := startRelayServer(t, nil, func(*grpc.Server) {}, hang)
	if _, info := connectTo(t, port, nil); info.Connected {
		t.Fatal("an endpoint that never answers must not count as a Relay")
	}
}

func TestConnectFailureKeepsEachAttemptsReason(t *testing.T) {
	shortStatusTimeout(t)
	hang := grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		<-stream.Context().Done()
		return stream.Context().Err()
	})
	port := startRelayServer(t, nil, func(*grpc.Server) {}, hang)

	_, info := connectTo(t, port, &tls.Config{ServerName: "hubble-relay.kube-system.svc.cluster.local", MinVersion: tls.VersionTLS12})
	if info.Connected {
		t.Fatal("an endpoint that never answers must not count as a Relay")
	}
	for _, want := range []string{"plaintext gRPC: rpc error: code = DeadlineExceeded", "TLS gRPC: rpc error: code = Unavailable"} {
		if !strings.Contains(info.Error, want) {
			t.Errorf("error %q missing %q", info.Error, want)
		}
	}
}

func TestConnectSlowTLSRelayNotMistakenForPlaintext(t *testing.T) {
	shortStatusTimeout(t)
	cert, pool := selfSignedCert(t, "hubble-relay.kube-system.svc.cluster.local")
	port := startRelayServer(t, credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}}),
		slowStatusRelayWithHealth(healthpb.HealthCheckResponse_SERVING))

	// Without TLS credentials the only attempt is plaintext, which a TLS Relay
	// never answers: that must stay a failure.
	if _, info := connectTo(t, port, nil); info.Connected {
		t.Fatal("plaintext against a TLS Relay must not count as connected")
	}
	// With credentials, plaintext fails and TLS connects despite the slow status.
	_, info := connectTo(t, port, &tls.Config{RootCAs: pool, ServerName: "hubble-relay.kube-system.svc.cluster.local", MinVersion: tls.VersionTLS12})
	if !info.Connected {
		t.Fatalf("expected TLS connect to a slow Relay, got error: %s", info.Error)
	}
}

func TestDetectStoresNothingForACancelledRequest(t *testing.T) {
	relayPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "hubble-relay-1", Namespace: "kube-system", Labels: map[string]string{"k8s-app": "hubble-relay"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	h := NewHubbleSource(fake.NewSimpleClientset(relayPod, relayService(80, intstr.FromString("grpc"))))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := h.Detect(ctx); err == nil {
		t.Fatal("a cancelled detection should return its context error")
	}
	if h.relayNamespace != "" || h.servicePort != 0 || h.relayPort != 0 {
		t.Errorf("stored namespace=%q servicePort=%d relayPort=%d, want nothing: a cancelled request's lookups say nothing about the cluster", h.relayNamespace, h.servicePort, h.relayPort)
	}
}
