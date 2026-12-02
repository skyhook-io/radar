package substrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	pfclient "k8s.io/client-go/tools/portforward"

	"github.com/skyhook-io/radar/internal/portforward"
)

// stubControl answers the snapshot's list RPCs. With block set, ListAtespaces
// waits for release. With scoped set, it is an identity with viewer on
// atespace "team" only: no atespace list, no list across atespaces.
type stubControl struct {
	ateapi.ControlClient
	entered chan struct{}
	release chan struct{}
	scoped  bool
	actor   string
	// during runs inside the read, as a context switch landing mid-read.
	during func()
	// unavailable fails ListAtespaces as an unreachable API.
	unavailable bool
	listError   error
	listActors  func(context.Context, *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error)
}

func (c *stubControl) ListAtespaces(ctx context.Context, _ *ateapi.ListAtespacesRequest, _ ...grpc.CallOption) (*ateapi.ListAtespacesResponse, error) {
	if c.entered != nil {
		close(c.entered)
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if c.unavailable {
		return nil, status.Error(codes.Unavailable, "connection refused")
	}
	if c.listError != nil {
		return nil, c.listError
	}
	if c.scoped {
		return nil, status.Error(codes.PermissionDenied, "global viewer required")
	}
	return &ateapi.ListAtespacesResponse{Atespaces: []*ateapi.Atespace{{Metadata: &ateapi.ResourceMetadata{Name: "team"}}}}, nil
}

func (c *stubControl) ListWorkers(context.Context, *ateapi.ListWorkersRequest, ...grpc.CallOption) (*ateapi.ListWorkersResponse, error) {
	if c.during != nil {
		c.during()
	}
	if c.listError != nil {
		return nil, c.listError
	}
	return &ateapi.ListWorkersResponse{}, nil
}

func (c *stubControl) allowed(atespace string) error {
	if c.listError != nil {
		return c.listError
	}
	if c.scoped && atespace != "team" {
		return status.Error(codes.PermissionDenied, "viewer on team only")
	}
	return nil
}

func (c *stubControl) ListActors(ctx context.Context, r *ateapi.ListActorsRequest, _ ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	if c.listActors != nil {
		return c.listActors(ctx, r)
	}
	if err := c.allowed(r.GetAtespace()); err != nil {
		return nil, err
	}
	name := c.actor
	if name == "" {
		name = "allowed"
	}
	return &ateapi.ListActorsResponse{Actors: []*ateapi.Actor{{Metadata: &ateapi.ResourceMetadata{Atespace: "team", Name: name}}}}, nil
}

func (c *stubControl) ListActorTemplates(_ context.Context, r *ateapi.ListActorTemplatesRequest, _ ...grpc.CallOption) (*ateapi.ListActorTemplatesResponse, error) {
	if err := c.allowed(r.GetAtespace()); err != nil {
		return nil, err
	}
	return &ateapi.ListActorTemplatesResponse{}, nil
}

func stubManager(t *testing.T, k Kube) (*Manager, Kube, Settings) {
	t.Helper()
	s := Settings{Identity: IdentityShared}
	m := NewManager(&Store{Path: filepath.Join(t.TempDir(), "substrate.json")}, k, DefaultInstallationSettings())
	_, _, revision, err := m.Store.GetRevision(k.Binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Store.Update(context.Background(), revision, k.Binding, &Saved{Target: k.Fingerprint, Settings: s}); err != nil {
		t.Fatal(err)
	}
	m.settings(t.Context())
	t.Cleanup(func() { _ = m.Close() })
	return m, k, s
}

func fixedKube() Kube { return Kube{Binding: "ctx-a", Fingerprint: "cluster-a"} }

func TestScopedActorBudgetRaceDoesNotCacheEmptyRead(t *testing.T) {
	maxActors := MaxActors
	MaxActors = 1
	t.Cleanup(func() { MaxActors = maxActors })
	m, _, settings := stubManager(t, fixedKube())
	var elapsed atomic.Int64
	m.Now = func() time.Time { return t0.Add(time.Duration(elapsed.Load())) }
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var waitingReads atomic.Int32
	m.conn = &conn{key: connKey(settings), client: &stubControl{
		listActors: func(ctx context.Context, req *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
			space := req.GetAtespace()
			switch space {
			case "waiting":
				if waitingReads.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			case "winner":
			default:
				return &ateapi.ListActorsResponse{}, nil
			}
			return &ateapi.ListActorsResponse{Actors: []*ateapi.Actor{{Metadata: &ateapi.ResourceMetadata{Atespace: space, Name: "actor"}}}}, nil
		},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var cached []string
	for i := 0; i < MaxScopedReads-1; i++ {
		space := fmt.Sprintf("cached-%d", i)
		if _, cov, tier := m.AtespaceActors(ctx, space); tier != nil || cov.State != CoverageFull {
			t.Fatalf("prime %s: %+v, %+v", space, cov, tier)
		}
		cached = append(cached, space)
	}

	type result struct {
		count int
		cov   Coverage
		tier  *APITier
	}
	waiting := make(chan result, 1)
	go func() {
		actors, cov, tier := m.AtespaceActors(ctx, "waiting")
		waiting <- result{len(actors), cov, tier}
	}()
	defer func() {
		unblock()
		// Retire the read before the test restores the global actor budget.
		m.Close()
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the waiting read did not enter")
	}
	if actors, cov, tier := m.AtespaceActors(ctx, "winner"); tier != nil || cov.State != CoverageFull || len(actors) != 1 {
		t.Fatalf("win the last budget slot: %d, %+v, %+v", len(actors), cov, tier)
	}
	elapsed.Store(int64(time.Second))
	unblock()
	select {
	case got := <-waiting:
		if got.tier != nil || got.count != 0 || got.cov.Code != CodeCapExceeded || !slices.Equal(got.cov.UnreadAtespaces, []string{"waiting"}) {
			t.Fatalf("the race loser should report an unread atespace: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("the waiting read did not finish")
	}
	for _, space := range cached {
		if _, cov, tier := m.AtespaceActors(ctx, space); tier != nil || cov.State != CoverageFull {
			t.Fatalf("the empty capped read displaced cached %s: %+v, %+v", space, cov, tier)
		}
	}
	elapsed.Store(int64(Freshness))
	actors, cov, tier := m.AtespaceActors(ctx, "waiting")
	if tier != nil || cov.State != CoverageFull || len(actors) != 1 || waitingReads.Load() != 2 {
		t.Errorf("retry after the winner expires: %d, %+v, %+v, %d RPCs", len(actors), cov, tier, waitingReads.Load())
	}
}

func TestClosingMemberCancelsSnapshotAndKeepsOtherMemberReadable(t *testing.T) {
	first, _, s := stubManager(t, fixedKube())
	next, _, _ := stubManager(t, fixedKube())
	blocked := &stubControl{entered: make(chan struct{}), release: make(chan struct{})}
	first.conn = &conn{key: connKey(s), client: blocked}
	next.conn = &conn{key: connKey(s), client: &stubControl{actor: "other cluster"}}

	other, tier := next.Snapshot(t.Context())
	if tier.State != TierConnected || len(other.Actors) != 1 || other.Actors[0].Name != "other cluster" {
		t.Fatalf("other member's first read = %+v %+v", tier, other)
	}

	done := make(chan APITier, 1)
	go func() {
		_, tier := first.Snapshot(t.Context())
		done <- tier
	}()
	select {
	case <-blocked.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("read did not start")
	}
	first.Close()
	select {
	case tier := <-done:
		if tier.Code != CodeContextChanged {
			t.Errorf("retired read = %+v", tier)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retirement did not end the read")
	}
	snap, tier := next.Snapshot(t.Context())
	if tier.State != TierConnected || snap != other {
		t.Fatalf("other member's read = %+v %+v", tier, snap)
	}
}

func TestClosingMemberCancelsTrustBundleProbe(t *testing.T) {
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/certificates.k8s.io/v1/clustertrustbundles" {
			http.NotFound(w, r)
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-release:
		}
	}))
	t.Cleanup(api.Close)
	t.Cleanup(func() { close(release) })

	k := fixedKube()
	k.Client = kubernetes.NewForConfigOrDie(&rest.Config{Host: api.URL})
	m, _, _ := stubManager(t, k)
	result := make(chan *TierError, 1)
	go func() {
		result <- m.Probe(t.Context(), Settings{Identity: IdentityShared, Endpoint: "127.0.0.1:1"})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not start reading ClusterTrustBundles")
	}
	m.Close()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the member did not cancel the Kubernetes read")
	}
	if err := <-result; err == nil || err.Code != CodeContextChanged {
		t.Errorf("retired probe = %+v", err)
	}
}

func TestProbeRefusesClosedMember(t *testing.T) {
	m, _, _ := stubManager(t, fixedKube())
	m.Close()
	if err := m.Probe(t.Context(), Settings{Identity: IdentityShared}); err == nil || err.Code != CodeContextChanged {
		t.Errorf("probe after member closed = %+v", err)
	}
}

func TestScopedIdentityReadsNamedAtespaces(t *testing.T) {
	c := &conn{client: &stubControl{scoped: true}}
	snap, tierErr := readSnapshot(context.Background(), c, time.Now(), nil)
	if tierErr != nil {
		t.Fatal(tierErr)
	}
	if snap.Coverage.Actors.State != CoverageDenied {
		t.Fatalf("without a scope, an identity that cannot list atespaces reads nothing: %+v", snap.Coverage.Actors)
	}

	snap, tierErr = readSnapshot(context.Background(), c, time.Now(), []string{"team", "other"})
	if tierErr != nil {
		t.Fatal(tierErr)
	}
	actors := snap.Coverage.Actors
	if actors.State != CoveragePartial || actors.Code != CodeDenied || !slices.Equal(actors.ReadAtespaces, []string{"team"}) ||
		!slices.Equal(actors.DeniedAtespaces, []string{"other"}) || len(snap.Actors) != 1 {
		t.Errorf("scoped actors = %+v (%d read)", actors, len(snap.Actors))
	}
	if !slices.Equal(snap.ScopedAtespaces, []string{"other", "team"}) || snap.Coverage.Atespaces.State != CoverageDenied {
		t.Errorf("scope %v, atespaces coverage %+v", snap.ScopedAtespaces, snap.Coverage.Atespaces)
	}

	snap, _ = readSnapshot(context.Background(), c, time.Now(), []string{"team"})
	if cov := snap.Coverage.Templates; cov.State != CoveragePartial || cov.Code != CodeScoped || !slices.Equal(cov.ReadAtespaces, []string{"team"}) {
		t.Errorf("every scoped atespace read is still partial: atespaces outside the scope are unknown: %+v", cov)
	}
}

func TestSettingsAtespacesValidated(t *testing.T) {
	for _, bad := range [][]string{{"Team"}, {"team", "team"}, {"a/b"}, {""}} {
		if err := (Settings{Identity: IdentityShared, Atespaces: bad}).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := (Settings{Identity: IdentityShared, Atespaces: []string{"team", "research-2"}}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestPeekKeepsTheLastFailureWhileARetryRuns(t *testing.T) {
	m, _, s := stubManager(t, fixedKube())
	now := time.Now()
	m.Now = func() time.Time { return now }
	m.conn = &conn{key: connKey(s), client: &stubControl{unavailable: true}}
	if _, tier := m.Snapshot(context.Background()); tier.State != TierFailed || tier.Code != CodeUnreachable {
		t.Fatalf("first read = %+v", tier)
	}

	// Past the failure's freshness, a status peek starts a retry; it blocks here.
	blocked := &stubControl{entered: make(chan struct{}), release: make(chan struct{}), unavailable: true}
	m.mu.Lock()
	m.conn = &conn{key: connKey(s), client: blocked}
	m.mu.Unlock()
	now = now.Add(Freshness + time.Second)
	_, tier := m.Peek(context.Background())
	if tier.State != TierFailed || tier.Code != CodeUnreachable || !tier.Refreshing {
		t.Errorf("a retry after a failure must keep the failure, refreshing, not read as a first connect: %+v", tier)
	}
	<-blocked.entered
	close(blocked.release)
}

func TestRetirementClosesClientAndForwardAndCancelsScopedRead(t *testing.T) {
	stopped := make(chan struct{}, 3)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/ate-system/services/api":
			json.NewEncoder(w).Encode(&corev1.Service{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
				ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: APIService},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "api"}, Ports: []corev1.ServicePort{{Port: APIPort}}},
			})
		case "/api/v1/namespaces/ate-system/pods":
			json.NewEncoder(w).Encode(&corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items: []corev1.Pod{{
					ObjectMeta: metav1.ObjectMeta{Namespace: SystemNamespace, Name: "api-pod"},
					Status:     corev1.PodStatus{Phase: corev1.PodRunning},
				}},
			})
		case "/api/v1/namespaces/ate-system/pods/api-pod/portforward":
			if r.Method != http.MethodPost {
				http.Error(w, "SPDY upgrade only", http.StatusBadRequest)
				return
			}
			if _, err := httpstream.Handshake(r, w, []string{pfclient.PortForwardProtocolV1Name}); err != nil {
				t.Error(err)
				return
			}
			stream := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(httpstream.Stream, <-chan struct{}) error { return nil })
			if stream != nil {
				<-stream.CloseChan()
				stopped <- struct{}{}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	cfg := &rest.Config{Host: api.URL}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	k := Kube{Binding: "ctx-a", Context: "ctx-a", Fingerprint: "cluster-a", Client: client, Config: cfg,
		Forwards: portforward.NewManager(client, cfg, "ctx-a")}
	t.Cleanup(k.Forwards.Close)
	m, _, settings := stubManager(t, k)

	if err := m.Probe(t.Context(), settings); err == nil || err.Code != CodeTLS {
		t.Fatalf("probe = %+v, want TLS failure", err)
	}
	waitForStop := func() {
		t.Helper()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("port-forward stream stayed open")
		}
	}
	waitForStop()
	forward, err := startForward(t.Context(), k)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := grpc.NewClient("passthrough:///unused", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	blocked, cancelled := make(chan struct{}), make(chan struct{})
	m.conn = &conn{key: connKey(settings), cc: cc, forward: forward, client: &stubControl{
		listActors: func(ctx context.Context, _ *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
			close(blocked)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}}
	if err := m.Probe(t.Context(), settings); err == nil || err.Code != CodeTLS {
		t.Fatalf("probe with live forward = %+v, want TLS failure", err)
	}
	waitForStop()
	if !forward.Alive() {
		t.Fatal("failed probe stopped the published connection's forward")
	}
	done := make(chan *APITier, 1)
	go func() {
		_, _, tier := m.AtespaceActors(t.Context(), "team")
		done <- tier
	}()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("scoped read did not start")
	}
	m.Close()
	waitForStop()
	if forward.Alive() || cc.GetState() != connectivity.Shutdown {
		t.Errorf("close left forward alive = %t, gRPC state = %s", forward.Alive(), cc.GetState())
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the member did not cancel the in-flight RPC")
	}
	if tier := <-done; tier == nil || tier.Code != CodeContextChanged {
		t.Errorf("scoped read after close = %+v", tier)
	}
}

func TestSaveRevisionRetiresSelectedSettings(t *testing.T) {
	m, k, old := stubManager(t, fixedKube())
	selected, _, oldSelection := m.settings(t.Context())
	if selected == nil || selected.Identity != old.Identity {
		t.Fatalf("selected before save = %+v", selected)
	}
	_, _, revision, err := m.Store.GetRevision(k.Binding)
	if err != nil {
		t.Fatal(err)
	}
	next := Settings{Identity: IdentityShared, Endpoint: "api.example:443"}
	target := Target{Binding: k.Binding, Fingerprint: k.Fingerprint}
	if err := m.SaveRevision(t.Context(), target, revision, &next); err != nil {
		t.Fatal(err)
	}
	selected, tier, selection := m.settings(t.Context())
	if selected == nil || selected.Endpoint != next.Endpoint || oldSelection.ctx.Err() == nil || oldSelection == selection {
		t.Fatalf("settings after save = %+v, tier %+v", selected, tier)
	}
	if c, err := m.client(t.Context(), old, oldSelection); c != nil || !errors.Is(err, errRetired) {
		t.Errorf("dial with retired settings = %v, %v", c, err)
	}
}
