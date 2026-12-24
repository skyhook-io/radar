package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	authv1 "k8s.io/api/authorization/v1"
)

// The SSE change authorizer must not re-issue a SAR for a repeated (verb, group,
// resource, namespace) within the TTL — otherwise a long-lived stream re-SARs
// every frame once the shared permission cache expires, serially in the single
// broadcast goroutine. It must re-check after the TTL so RBAC changes propagate.
func TestMemoizedAuthorizer(t *testing.T) {
	calls := 0
	// base allows only "list secrets"; counts invocations. All verdicts here are
	// authoritative (a real apiserver answer).
	base := func(group, resource, namespace, verb string) (bool, bool) {
		calls++
		return verb == "list" && resource == "secrets", true
	}
	clock := time.Now()
	ctxName := "cluster-a"
	authz, _ := memoizedAuthorizerPair(base, nil, 2*time.Minute, 10*time.Second, 0, func() string { return ctxName }, func() time.Time { return clock })

	if !authz("", "secrets", "team-a", "list") {
		t.Fatal("secrets/list should be allowed")
	}
	// Repeat within TTL → served from memo, no new base call.
	authz("", "secrets", "team-a", "list")
	authz("", "secrets", "team-a", "list")
	if calls != 1 {
		t.Fatalf("want 1 base call within TTL, got %d", calls)
	}

	// A different tuple is a distinct decision → one more base call.
	if authz("", "pods", "team-a", "list") {
		t.Fatal("pods/list should be denied by base")
	}
	if calls != 2 {
		t.Fatalf("want 2 base calls for a new tuple, got %d", calls)
	}

	// Past the TTL, the same tuple re-checks (propagates RBAC changes).
	clock = clock.Add(2*time.Minute + time.Second)
	authz("", "secrets", "team-a", "list")
	if calls != 3 {
		t.Fatalf("want a re-check after the TTL, got %d base calls", calls)
	}
}

// A kubeconfig context switch leaves SSE connections open, so the memo must not
// serve the previous cluster's decision for the new one — a changed context
// name is a cache miss even within the TTL, re-running the SAR against the new
// apiserver.
func TestMemoizedAuthorizer_ContextSwitchIsolatesDecisions(t *testing.T) {
	calls := 0
	// Same tuple resolves differently per cluster: allowed on cluster-a, denied
	// on cluster-b.
	var ctxName string
	base := func(group, resource, namespace, verb string) (bool, bool) {
		calls++
		return ctxName == "cluster-a", true
	}
	clock := time.Now()
	authz, _ := memoizedAuthorizerPair(base, nil, 2*time.Minute, 10*time.Second, 0, func() string { return ctxName }, func() time.Time { return clock })

	ctxName = "cluster-a"
	if !authz("", "secrets", "team-a", "list") {
		t.Fatal("secrets/list should be allowed on cluster-a")
	}
	// Switch context well within the TTL — the old allow must NOT leak.
	ctxName = "cluster-b"
	if authz("", "secrets", "team-a", "list") {
		t.Fatal("cluster-a's allow leaked into cluster-b within the TTL")
	}
	if calls != 2 {
		t.Fatalf("want a fresh base call after context switch, got %d", calls)
	}
}

// If a context switch lands while the SAR is in flight, the fresh result was
// decided against a different apiserver than the key names. The frame must fail
// closed (the verdict may reflect the wrong cluster), and the result must NOT be
// cached, or a switch-back within the TTL would serve the wrong cluster's
// decision.
func TestMemoizedAuthorizer_FailsClosedAndNoCacheWhenContextChangesDuringSAR(t *testing.T) {
	calls := 0
	ctxName := "cluster-a"
	base := func(group, resource, namespace, verb string) (bool, bool) {
		calls++
		if calls == 1 {
			// simulate a context switch landing mid-SAR
			ctxName = "cluster-b"
		}
		return true, true
	}
	clock := time.Now()
	authz, _ := memoizedAuthorizerPair(base, nil, 2*time.Minute, 10*time.Second, 0, func() string { return ctxName }, func() time.Time { return clock })

	// Key computed under cluster-a, but context flips to cluster-b during base.
	// The (possibly wrong-cluster) allow must not release the frame — fail closed.
	if authz("", "secrets", "team-a", "list") {
		t.Fatal("switch-straddling SAR must fail closed, not release the frame on the wrong cluster's verdict")
	}
	// Back on cluster-a within the TTL: a cached (poisoned) entry would be served
	// with no new base call. A fresh call proves it wasn't cached.
	ctxName = "cluster-a"
	authz("", "secrets", "team-a", "list")
	if calls != 2 {
		t.Fatalf("switch-straddling SAR must not be cached; want 2 base calls, got %d", calls)
	}
}

// A transient SAR failure (authoritative=false) fails closed for that frame and
// is cached only for the short negativeTTL — long enough that a degraded
// apiserver isn't re-SAR'd on every frame for the same tuple (which would stall
// the single broadcast goroutine), short enough that a momentary blip can't deny
// a readable tuple for the full TTL. Once negativeTTL elapses the tuple re-checks
// and a recovered apiserver's authoritative allow is cached for the full TTL.
func TestMemoizedAuthorizer_TransientFailureCachedBriefly(t *testing.T) {
	calls := 0
	// First call is a transient failure (deny, non-authoritative); afterwards the
	// apiserver recovers and authoritatively allows.
	base := func(group, resource, namespace, verb string) (bool, bool) {
		calls++
		if calls == 1 {
			return false, false // transient failure: fail-closed, cache only briefly
		}
		return true, true // recovered: authoritative allow
	}
	clock := time.Now()
	ctxName := "cluster-a"
	negativeTTL := 10 * time.Second
	authz, _ := memoizedAuthorizerPair(base, nil, 2*time.Minute, negativeTTL, 0, func() string { return ctxName }, func() time.Time { return clock })

	if authz("", "secrets", "team-a", "list") {
		t.Fatal("transient failure must fail closed (deny) for this frame")
	}
	// Same tuple within the negativeTTL: served from the brief negative cache, so
	// the degraded apiserver is NOT re-SAR'd — no new base call.
	if authz("", "secrets", "team-a", "list") {
		t.Fatal("negative cache must keep failing closed within negativeTTL")
	}
	if calls != 1 {
		t.Fatalf("transient failure should be cached for negativeTTL; want 1 base call, got %d", calls)
	}

	// Past the negativeTTL the tuple re-checks; the apiserver has recovered.
	clock = clock.Add(negativeTTL + time.Second)
	if !authz("", "secrets", "team-a", "list") {
		t.Fatal("after negativeTTL the recovered apiserver should allow")
	}
	if calls != 2 {
		t.Fatalf("want a re-check after negativeTTL, got %d base calls", calls)
	}
	// The authoritative allow IS cached for the full TTL — a further call within it
	// is served from memo.
	clock = clock.Add(negativeTTL + time.Second) // still well within the 2m TTL
	authz("", "secrets", "team-a", "list")
	if calls != 2 {
		t.Fatalf("authoritative allow should be cached for the full TTL; want still 2 base calls, got %d", calls)
	}
}

// sweepExpiredAuthMemo reclaims only the entries whose TTL has elapsed, leaving
// live ones intact — the memory bound for a long-lived all-namespace stream that
// would otherwise accumulate expired entries for every observed tuple.
func TestSweepExpiredAuthMemo(t *testing.T) {
	base := time.Now()
	memo := map[string]authMemoEntry{
		"expired-a": {allowed: true, expires: base.Add(-time.Second)},
		"expired-b": {allowed: false, expires: base}, // expires == now → expired
		"live":      {allowed: true, expires: base.Add(time.Minute)},
	}
	removed := sweepExpiredAuthMemo(memo, base)
	if removed != 2 {
		t.Fatalf("want 2 expired entries removed, got %d", removed)
	}
	if _, ok := memo["live"]; !ok || len(memo) != 1 {
		t.Fatalf("sweep must keep only the live entry, got %v", memo)
	}
}

// nil user (auth off) is a strict passthrough — every frame is allowed and no
// SAR is ever issued.
func TestNewSSEChangeAuthorizer_AuthOff(t *testing.T) {
	s := &Server{}
	authz := s.newSSEClientAuthorizer(nil, nil).Authorize
	if !authz("", "secrets", "team-a", "list") {
		t.Fatal("auth-off authorizer must allow everything")
	}
}

func TestSSEChangeAuthorizerScopesDecisionsToServingAdmission(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	clientA, reviewsA := fakeSARClient(t, func(authv1.ResourceAttributes) bool { return true })
	clientB, reviewsB := fakeSARClient(t, func(authv1.ResourceAttributes) bool { return false })
	const contextName = "same-context"

	k8s.InstallTestConnection(contextName, nil, clientA, nil)
	admA := admitTestConnection(t, contextName)
	t.Cleanup(k8s.RetireServingConnection)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	user := &auth.User{Username: "viewer"}
	authorize := s.newSSEClientAuthorizer(context.Background(), user).Authorize
	for range 2 {
		if !authorize("", "secrets", "team-a", "list") {
			t.Fatal("admission A should allow the change")
		}
	}
	if len(*reviewsA) != 1 {
		t.Fatalf("reviews on A = %d, want one memoized decision", len(*reviewsA))
	}

	k8s.RetireServingConnection()
	k8s.InstallTestConnection(contextName, nil, clientB, nil)
	if authorize("", "secrets", "team-a", "list") {
		t.Fatal("an installed client should not authorize changes while nothing serves")
	}
	if allowed, authoritative := s.canReadUserSAR(context.Background(), user, "", "secrets", "team-a", "list"); allowed || authoritative {
		t.Fatalf("SAR during admission gap = (%v, %v), want non-authoritative denial", allowed, authoritative)
	}
	if len(*reviewsA) != 1 || len(*reviewsB) != 0 {
		t.Fatal("a SAR ran while nothing was serving")
	}

	admB := admitTestConnection(t, contextName)
	if idB := admB.ID(); idB == "" || idB == admA.ID() {
		t.Fatalf("admission B ID = %q, want a fresh ID", idB)
	}
	if authorize("", "secrets", "team-a", "list") || len(*reviewsB) != 1 {
		t.Fatalf("admission B should deny after a fresh SAR, reviews = %d", len(*reviewsB))
	}
}

func TestMemoizedAuthorizerSkipsReviewWithoutAdmission(t *testing.T) {
	id := ""
	calls := 0
	base := func(_, _, _, _ string) (bool, bool) {
		calls++
		return true, true
	}
	authorize, _ := memoizedAuthorizerPair(base, nil, time.Minute, time.Second, 0, func() string { return id }, time.Now)
	if authorize("", "secrets", "team-a", "list") || calls != 0 {
		t.Fatalf("empty admission ID should deny without running a memoizable review, calls = %d", calls)
	}
	id = "first-admission"
	if !authorize("", "secrets", "team-a", "list") || calls != 1 {
		t.Fatalf("first admission should allow after a fresh review, calls = %d", calls)
	}
}

func TestSSEChangeAuthorizerDoesNotRenewSharedPermission(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	reviews := 0
	client := newInMemoryK8sClient(t, func(_ *http.Request) (*http.Response, error) {
		reviews++
		return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":false}}`), nil
	})
	k8s.InstallTestConnection("sse-shared-permission", nil, client, nil)
	admitTestConnection(t, "sse-shared-permission")
	t.Cleanup(k8s.RetireServingConnection)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	user := &auth.User{Username: "viewer"}
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", "", "secrets", "fleet", true)
	s.seedUserPerms(user.Username, nil, perms)

	authz := s.newSSEClientAuthorizer(t.Context(), user)
	if allowed, hit := authz.AuthorizeCached("", "secrets", "fleet", "list"); allowed || hit {
		t.Fatalf("stream memo miss used a shared grant: allowed=%v hit=%v", allowed, hit)
	}
	for range 2 {
		if authz.Authorize("", "secrets", "fleet", "list") {
			t.Fatal("a shared grant must not override the fresh review")
		}
	}
	if reviews != 1 {
		t.Fatalf("reviews = %d, want one fresh review memoized by the stream", reviews)
	}
}

func TestSSEChangeAuthorizerSveltosClusterReportUsesCachedPermitOnly(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	var mu sync.Mutex
	var reviews []authv1.ResourceAttributes
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		var sar authv1.SubjectAccessReview
		if err := json.NewDecoder(req.Body).Decode(&sar); err != nil {
			t.Fatalf("decode SAR: %v", err)
		}
		mu.Lock()
		reviews = append(reviews, *sar.Spec.ResourceAttributes)
		mu.Unlock()
		sar.Status.Allowed = true
		body, _ := json.Marshal(&sar)
		return jsonHTTPResponse(http.StatusCreated, string(body)), nil
	})
	k8s.InstallTestConnection("sveltos-sse", nil, client, nil)
	_ = admitTestConnection(t, "sveltos-sse")
	t.Cleanup(k8s.RetireServingConnection)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet", "other"}}
	perms.SetCanI("list", "config.projectsveltos.io", "clustersummaries", "fleet", true)
	perms.SetCanI("list", "config.projectsveltos.io", "clustersummaries", "other", false)
	perms.SetCanI("list", "config.projectsveltos.io", "clusterreports", "other", false)
	s.seedUserPerms("summary-only", nil, perms)

	authz := s.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "summary-only"})
	if allowed, ok := authz.AuthorizeCached("config.projectsveltos.io", "clusterreports", "fleet", "list"); !ok || !allowed {
		t.Fatalf("cached clustersummaries grant got (%v, %v), want (true, true)", allowed, ok)
	}
	if allowed, ok := authz.AuthorizeCached("config.projectsveltos.io", "clusterreports", "other", "list"); !ok || allowed {
		t.Fatalf("cached denial got (%v, %v), want (false, true)", allowed, ok)
	}
	if allowed, ok := authz.AuthorizeCached("config.projectsveltos.io", "clusterreports", "cold-ns", "list"); ok || allowed {
		t.Fatalf("cold namespace got (%v, %v), want (false, false)", allowed, ok)
	}
	if authz.Authorize("config.projectsveltos.io", "clusterreports", "cold-ns", "list") {
		t.Fatal("cold ClusterReport SSE check must not allow or issue a fresh SAR")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reviews) != 0 {
		t.Fatalf("SSE ClusterReport authorization issued %d fresh SARs, want 0: %+v", len(reviews), reviews)
	}
}
