package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// authExpiryTracker records the earliest expiry across every authorization
// decision evaluated for a request. Any zero-expiry or unanswered decision
// disables cross-request reuse by omitting authExpiresAt.
type authExpiryTracker struct {
	mu          sync.Mutex
	seen        bool
	nonReusable bool
	earliest    time.Time
}

func (t *authExpiryTracker) record(exp time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seen = true
	if exp.IsZero() {
		t.nonReusable = true
		return
	}
	if t.earliest.IsZero() || exp.Before(t.earliest) {
		t.earliest = exp
	}
}

func (t *authExpiryTracker) markNonReusable() {
	t.record(time.Time{})
}

func (t *authExpiryTracker) expiresAt() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.seen || t.nonReusable || t.earliest.IsZero() {
		return ""
	}
	return t.earliest.UTC().Format(time.RFC3339)
}

type requestAuthStateKey struct{}

type requestAuthState struct {
	tracker *authExpiryTracker
	budget  *readscope.StagedBudget
}

func withRequestAuthState(r *http.Request, tracker *authExpiryTracker, budget *readscope.StagedBudget) *http.Request {
	if tracker != nil {
		if user := auth.UserFromContext(r.Context()); user != nil && user.Token != "" {
			// A bearer-token admission cannot remain reusable past the token review
			// that authenticated it; a zero deadline marks the response non-reusable.
			tracker.record(user.TokenReviewExpiresAt)
		}
	}
	return r.WithContext(context.WithValue(r.Context(), requestAuthStateKey{}, &requestAuthState{
		tracker: tracker,
		budget:  budget,
	}))
}

func requestAuthStateFrom(ctx context.Context) *requestAuthState {
	state, _ := ctx.Value(requestAuthStateKey{}).(*requestAuthState)
	return state
}

func requestAuthBudget(ctx context.Context) *readscope.StagedBudget {
	if state := requestAuthStateFrom(ctx); state != nil {
		return state.budget
	}
	return nil
}

func recordRequestAuthExpiry(ctx context.Context, exp time.Time) {
	if state := requestAuthStateFrom(ctx); state != nil && state.tracker != nil {
		state.tracker.record(exp)
	}
}

func markRequestAuthNonReusable(ctx context.Context) {
	if state := requestAuthStateFrom(ctx); state != nil && state.tracker != nil {
		state.tracker.markNonReusable()
	}
}

func connectionSessionGen(conn *k8s.Connection) string {
	if conn == nil {
		return ""
	}
	gen := fmt.Sprintf("g%d", conn.ClientGeneration())
	if id := conn.ID(); id != "" {
		return id + ":" + gen
	}
	return gen
}

func callerAuthDigest(r *http.Request) string {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		return "noauth"
	}
	key := pkgauth.IdentityCacheKey(user.Username, user.Groups)
	if user.Token != "" {
		tokSum := sha256.Sum256([]byte(user.Token))
		key += "\x00tok:" + hex.EncodeToString(tokSum[:8])
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}
