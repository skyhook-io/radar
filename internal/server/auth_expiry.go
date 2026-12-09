package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// authExpiryTracker captures the earliest actual expiry timestamp across all
// authorization decisions evaluated during a single request. If any decision
// lacked a reusable expiry (zero time), ExpiresAt returns "" to signal zero
// cross-request reuse.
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

func connectionSessionGen(conn *k8s.Connection) string {
	if conn == nil {
		return ""
	}
	if id := conn.ID(); id != "" {
		return id
	}
	return fmt.Sprintf("g%d", conn.ClientGeneration())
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

func (s *Server) getUserNamespacesWithExpiry(r *http.Request, requested []string) (namespaces []string, discoveryFailed bool, expiresAt time.Time) {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return requested, false, time.Time{}
	}

	pc := k8s.PermissionCacheFor(r.Context(), s.permCache)
	perms := pc.Get(user.Username, user.Groups)
	if perms == nil {
		conn := k8s.BoundOrCurrent(r.Context())
		client, generation := conn.Client(), conn.ClientGeneration()
		if client == nil {
			return []string{}, true, time.Time{}
		}
		var ok bool
		perms, ok = pc.Resolve(r.Context(), user.Username, user.Groups, strconv.FormatUint(generation, 10), func(ctx context.Context) *auth.UserPermissions {
			return discoverUserPermissions(ctx, client, user)
		})
		if !ok {
			return []string{}, true, time.Time{}
		}
	}
	return auth.FilterNamespacesForUser(requested, user, perms), false, perms.ExpiresAt
}

func (s *Server) canReadDecisionWithExpiry(r *http.Request, group, resource, namespace, verb string, remap bool) (allowed, authoritative bool, expiresAt time.Time) {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return true, true, time.Time{}
	}
	pc := k8s.PermissionCacheFor(r.Context(), s.permCache)
	perms := pc.Get(user.Username, user.Groups)
	if perms == nil {
		_, failed, _ := s.getUserNamespacesWithExpiry(r, []string{})
		if !failed {
			perms = pc.Get(user.Username, user.Groups)
		}
	}
	conn := k8s.BoundOrCurrent(r.Context())
	client, generation := conn.Client(), conn.ClientGeneration()
	if remap {
		group, resource = k8s.ReadAuthorizingResource(group, resource, verb)
	}
	question := pkgauth.AccessReviewQuestion{Verb: verb, Group: group, Resource: resource, Namespace: namespace}
	return s.accessReviews.DecideWithExpiry(r.Context(), user, perms, strconv.FormatUint(generation, 10), question, func(ctx context.Context) (bool, bool) {
		ctx, cancel := context.WithTimeout(ctx, accessReviewTimeout)
		defer cancel()
		return canReadUserSARWith(ctx, client, user, group, resource, namespace, verb)
	})
}

func (s *Server) canReadCachedDecisionWithExpiry(r *http.Request, group, resource, namespace, verb string, remap bool) (allowed, ok bool, expiresAt time.Time) {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return true, true, time.Time{}
	}
	pc := k8s.PermissionCacheFor(r.Context(), s.permCache)
	perms := pc.Get(user.Username, user.Groups)
	if perms == nil {
		return false, false, time.Time{}
	}
	if remap {
		group, resource = k8s.ReadAuthorizingResource(group, resource, verb)
	}
	v, hit := perms.CanI(verb, group, resource, namespace)
	if !hit {
		return false, false, time.Time{}
	}
	return v, true, perms.ExpiresAt
}
