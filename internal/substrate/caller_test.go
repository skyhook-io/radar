package substrate

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// A caller's request mints; what reads after it, a background refresh
// included, only uses the cached token, and a retired member's token is
// never sent.
func TestCallerTokenIsMintedOnlyOnARequest(t *testing.T) {
	clock := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	m := NewManager(&Store{Path: filepath.Join(t.TempDir(), "substrate.json")}, fixedKube(), DefaultInstallationSettings())
	m.Now = now
	source := callerSource{m: m}
	if _, err := source.token(context.Background()); err == nil {
		t.Fatal("with nothing minted, a read has no token, and does not mint one")
	}

	c := fake.NewClientset()
	var requests []*authv1.TokenRequest
	tokenReactor(c, now, &requests, nil)
	caller := Caller{Client: c}
	s, tier, _ := m.settings(WithCaller(context.Background(), caller))
	if s == nil || s.Identity != IdentitySharedAsCaller || !strings.HasPrefix(s.Endpoint, APIServerName+":") || tier.Identity.Principal != SharedPrincipal {
		t.Fatalf("caller settings = %+v, %+v", s, tier)
	}
	if got, err := source.token(context.Background()); err != nil || got != "token-1" || len(requests) != 1 {
		t.Fatalf("token = %q %v after %d mints", got, err, len(requests))
	}
	m.settings(WithCaller(context.Background(), caller))
	if len(requests) != 1 {
		t.Errorf("a fresh token is reused: %d mints", len(requests))
	}
	clock = clock.Add(55 * time.Minute)
	if _, err := source.token(context.Background()); err != nil {
		t.Error("a token with minutes left is still sent")
	}
	m.settings(WithCaller(context.Background(), caller))
	if len(requests) != 2 {
		t.Errorf("a request within tokenRefreshBefore of expiry mints again: %d", len(requests))
	}
	// Saved settings are not affected by a caller's token.
	if s, _, _ := m.settings(context.Background()); s != nil {
		t.Errorf("without a caller, the saved settings (none here) are used: %+v", s)
	}
	m.Close()
	if _, err := source.token(context.Background()); err == nil {
		t.Error("Close drops the caller's token")
	}
}

// Each caller reads only on their own access: a caller whose client cannot
// mint is refused even while another's token serves, and a caller who can
// proves it once per callerProofFor, however many requests they make.
func TestCallerTokenNeedsEachCallersOwnProof(t *testing.T) {
	clock := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	capture := fixedKube()
	m := NewManager(&Store{Path: filepath.Join(t.TempDir(), "substrate.json")}, capture, DefaultInstallationSettings())
	m.Now = now
	minter := func(fail error) (Caller, *[]*authv1.TokenRequest) {
		c := fake.NewClientset()
		var requests []*authv1.TokenRequest
		tokenReactor(c, now, &requests, fail)
		return Caller{Client: c}, &requests
	}
	read := func(m *Manager, c Caller) *APITier {
		_, tier, _ := m.settings(WithCaller(context.Background(), c))
		if tier.State == TierFailed {
			return tier
		}
		return nil
	}

	alice, aliceMints := minter(nil)
	alice.Identity = "alice"
	if tier := read(m, alice); tier != nil {
		t.Fatalf("alice = %+v", tier)
	}
	bob, bobMints := minter(apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts/token"}, ClientServiceAccount, nil))
	bob.Identity = "bob"
	if tier := read(m, bob); tier == nil || tier.Code != CodeMintDenied {
		t.Errorf("bob's access cannot mint, so bob is refused although alice's token serves: %+v", tier)
	}
	if tier := read(m, alice); tier != nil || len(*aliceMints) != 1 {
		t.Errorf("alice still reads, without minting again: %+v, %d mints", tier, len(*aliceMints))
	}

	carol, carolMints := minter(nil)
	carol.Identity = "carol"
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); read(m, carol) }()
	}
	wg.Wait()
	if len(*carolMints) != 1 {
		t.Errorf("concurrent requests of one caller mint once: %d", len(*carolMints))
	}
	clockMu.Lock()
	clock = clock.Add(30 * time.Minute)
	clockMu.Unlock()
	read(m, carol)
	if len(*carolMints) != 1 {
		t.Errorf("a proof lasts the hour: %d", len(*carolMints))
	}
	clockMu.Lock()
	clock = clock.Add(25 * time.Minute)
	clockMu.Unlock()
	read(m, carol)
	if len(*carolMints) != 2 {
		t.Errorf("an hour on, carol proves again: %d", len(*carolMints))
	}
	_ = bobMints

	// A distinct admission on the same cluster must prove the caller again.
	next := NewManager(m.Store, capture, DefaultInstallationSettings())
	t.Cleanup(func() { _ = next.Close() })
	next.Now = now
	read(next, alice)
	if len(*aliceMints) != 2 {
		t.Errorf("a context switch clears the proofs: %d", len(*aliceMints))
	}
	m.Close()
	m.callerTok.mu.Lock()
	cleared := m.callerTok.proofs == nil && m.callerTok.token == ""
	m.callerTok.mu.Unlock()
	if !cleared {
		t.Error("Close clears the token and the proofs")
	}
}

func TestCallerTokenKubernetesUnauthorized(t *testing.T) {
	m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
	client := fake.NewClientset()
	var requests []*authv1.TokenRequest
	tokenReactor(client, m.Now, &requests, apierrors.NewUnauthorized("token expired"))
	_, tier, _ := m.settings(WithCaller(t.Context(), Caller{Client: client}))
	if tier.Code != CodeMintDenied || !strings.Contains(tier.Reason, "Kubernetes did not accept the credentials for this request") {
		t.Errorf("Kubernetes 401 = %+v", tier)
	}
}

func TestWarmCallerDoesNotWaitForAnotherMint(t *testing.T) {
	m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
	aliceClient, bobClient := fake.NewClientset(), fake.NewClientset()
	var aliceMints, bobMints []*authv1.TokenRequest
	tokenReactor(aliceClient, m.Now, &aliceMints, nil)
	tokenReactor(bobClient, m.Now, &bobMints, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	bobClient.PrependReactor("create", "serviceaccounts", func(ktesting.Action) (bool, runtime.Object, error) {
		close(entered)
		<-release
		return false, nil, nil
	})

	alice := WithCaller(t.Context(), Caller{Identity: "alice", Client: aliceClient})
	bob := WithCaller(t.Context(), Caller{Identity: "bob", Client: bobClient})
	if _, tier, _ := m.settings(alice); tier.State == TierFailed {
		t.Fatalf("warm proof = %+v", tier)
	}
	go m.settings(bob)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("cold caller did not start minting")
	}
	warm := make(chan *APITier, 1)
	go func() {
		_, tier, _ := m.settings(alice)
		warm <- tier
	}()
	select {
	case tier := <-warm:
		if tier.State == TierFailed || len(aliceMints) != 1 {
			t.Errorf("warm caller = %+v after %d mints", tier, len(aliceMints))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("warm caller waited for the cold mint")
	}
}

func TestCallerTokenLateRejectionKeepsReplacement(t *testing.T) {
	m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
	clock := time.Now()
	m.Now = func() time.Time { return clock }
	client := fake.NewClientset()
	var requests []*authv1.TokenRequest
	tokenReactor(client, m.Now, &requests, nil)
	alice := Caller{Identity: "alice", Client: client}
	bob := Caller{Identity: "bob", Client: client}
	if err := m.ensureCallerToken(t.Context(), alice); err != nil {
		t.Fatal(err)
	}

	source := callerSource{m: m}
	_ = source.recordRejection(t.Context(), "", nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		if token, err := source.token(ctx); err != nil || token != "token-1" {
			t.Fatalf("token sent = %q, %v", token, err)
		}
		clock = clock.Add(time.Second)
		if err := m.ensureCallerToken(t.Context(), bob); err != nil {
			t.Fatal(err)
		}
		return status.Error(codes.Unauthenticated, "token-1 was rejected")
	})

	if token, err := source.token(t.Context()); err != nil || token != "token-2" {
		t.Errorf("token after rejection of its predecessor = %q, %v", token, err)
	}
	if err := m.ensureCallerToken(t.Context(), alice); err != nil || len(requests) != 2 {
		t.Errorf("late rejection triggered another mint: %d requests, %v", len(requests), err)
	}
}

func TestCallerMintRefusalIsCachedPerIdentity(t *testing.T) {
	for name, refusal := range map[string]error{
		"403": apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts/token"}, ClientServiceAccount, nil),
		"401": apierrors.NewUnauthorized("token expired"),
	} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
			t.Cleanup(func() { _ = m.Close() })
			now := time.Now()
			m.Now = func() time.Time { return now }
			client := fake.NewClientset()
			var requests []*authv1.TokenRequest
			tokenReactor(client, m.Now, &requests, refusal)
			poll := func(identity string, wantRequests int) {
				t.Helper()
				err := m.ensureCallerToken(t.Context(), Caller{Identity: identity, Client: client})
				if err == nil || err.Code != CodeMintDenied || len(client.Actions()) != wantRequests {
					t.Fatalf("%s: %v after %d TokenRequests, want mintDenied after %d", identity, err, len(client.Actions()), wantRequests)
				}
			}
			for range 5 {
				poll("first", 1)
			}
			poll("second", 2)
			now = now.Add(callerRefusalTTL - time.Second)
			poll("first", 2)
			now = now.Add(time.Second)
			poll("first", 3)
		})
	}
}

func TestCallerMintRefusalDoesNotDelaySharedTokenRecovery(t *testing.T) {
	m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
	t.Cleanup(func() { _ = m.Close() })
	authorized, denied := fake.NewClientset(), fake.NewClientset()
	var tokens, refused []*authv1.TokenRequest
	tokenReactor(authorized, m.Now, &tokens, nil)
	tokenReactor(denied, m.Now, &refused, apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts/token"}, ClientServiceAccount, nil))
	reader := Caller{Identity: "reader", Client: authorized}
	viewer := Caller{Identity: "viewer", Client: denied}
	if err := m.ensureCallerToken(t.Context(), reader); err != nil {
		t.Fatal(err)
	}

	source := callerSource{m: m}
	_ = source.recordRejection(t.Context(), "", nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		if _, err := source.token(ctx); err != nil {
			t.Fatal(err)
		}
		return status.Error(codes.Unauthenticated, "token was rejected")
	})
	if err := m.ensureCallerToken(t.Context(), viewer); err == nil || err.Code != CodeMintDenied {
		t.Fatalf("viewer after rejection = %v", err)
	}
	if err := m.ensureCallerToken(t.Context(), reader); err != nil || len(tokens) != 2 {
		t.Fatalf("authorized caller could not retry immediately: %v after %d mints", err, len(tokens))
	}
	if got, err := source.token(t.Context()); err != nil || got != "token-2" {
		t.Fatalf("shared token = %q, %v", got, err)
	}
}

// A mint the ceiling refuses keeps Radar's message, which names the grant
// (operate in ate-system), instead of blaming the person's own access.
func TestMintErrorKeepsTheCeilingRefusal(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	message := k8s.RadarCeilingMessage + ": needs operate in ate-system."
	err := mintError(&apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 403, Reason: metav1.StatusReason(k8s.ErrorCodeRadarCeiling), Message: message}})
	if err.Code != CodeMintDenied || err.Message != message {
		t.Fatalf("mintError = %+v", err)
	}
}

// In user-token mode a member and an owner can share one Kubernetes identity,
// differing only in Hub groups; with Substrate's namespace blocked, the
// member's client refuses the mint and the owner's makes it. Keyed by the
// full identity, neither answer is served to the other, in either order.
func TestCallerProofSeparatesHubGroupsOnOneKubernetesIdentity(t *testing.T) {
	kube := []string{"system:authenticated"}
	member := pkgauth.UserIdentityCacheKey(&pkgauth.User{Username: "alice", Groups: kube, HubGroups: []string{"radar:member"}})
	owner := pkgauth.UserIdentityCacheKey(&pkgauth.User{Username: "alice", Groups: kube, HubGroups: []string{"radar:owner"}})
	for _, memberFirst := range []bool{true, false} {
		name := "owner first"
		if memberFirst {
			name = "member first"
		}
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil, fixedKube(), DefaultInstallationSettings())
			t.Cleanup(func() { _ = m.Close() })
			now := time.Now()
			m.Now = func() time.Time { return now }
			allowed, blocked := fake.NewClientset(), fake.NewClientset()
			var minted, refused []*authv1.TokenRequest
			tokenReactor(allowed, m.Now, &minted, nil)
			tokenReactor(blocked, m.Now, &refused, apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts/token"}, ClientServiceAccount, nil))
			asMember := func() {
				t.Helper()
				if err := m.ensureCallerToken(t.Context(), Caller{Identity: member, Client: blocked}); err == nil || err.Code != CodeMintDenied {
					t.Fatalf("member = %v, want mintDenied", err)
				}
			}
			asOwner := func() {
				t.Helper()
				if err := m.ensureCallerToken(t.Context(), Caller{Identity: owner, Client: allowed}); err != nil {
					t.Fatalf("owner = %v, want a token", err)
				}
			}
			if memberFirst {
				asMember()
				asOwner()
			} else {
				asOwner()
				asMember()
			}
			if len(minted) != 1 || len(blocked.Actions()) != 1 {
				t.Fatalf("owner mints %d, member attempts %d, want one each", len(minted), len(blocked.Actions()))
			}
		})
	}
}
