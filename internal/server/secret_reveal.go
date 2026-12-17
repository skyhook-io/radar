package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// Each agent limits explicit reads per identity across all namespaces and
// Secrets. Bound the number of identities, evicting only replenished buckets.
type secretRevealLimits struct {
	mu    sync.Mutex
	users map[string]*rate.Limiter
}

func (l *secretRevealLimits) allow(user string) (allowed, atCapacity bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.users == nil {
		l.users = make(map[string]*rate.Limiter)
	}
	if bucket := l.users[user]; bucket != nil {
		return bucket.Allow(), false
	}
	const maxUsers = 4096
	if len(l.users) >= maxUsers {
		for id, b := range l.users {
			if b.Tokens() >= float64(b.Burst()) {
				delete(l.users, id)
			}
		}
		if len(l.users) >= maxUsers {
			return false, true
		}
	}
	l.users[user] = rate.NewLimiter(rate.Every(6*time.Second), 10)
	return l.users[user].Allow(), false
}

// Apply the same budget to explicit reads from Secrets and Pod environment variables.
func (s *Server) allowSecretReveal(w http.ResponseWriter, r *http.Request, audit *auth.AuditActionDetails) bool {
	identity := ""
	if user := auth.UserFromContext(r.Context()); user != nil {
		identity = strings.TrimSpace(user.Username)
		if user.System || identity == "" || pkgauth.IsReservedPrincipal(identity) || pkgauth.IsBackgroundUsername(identity) {
			s.writeError(w, http.StatusForbidden, "Revealing Secret values requires a human identity")
			return false
		}
	} else if s.requiresAuthenticatedIdentity(r) {
		s.writeErrorFields(w, http.StatusUnauthorized, "An authenticated identity is required", map[string]string{"code": "identity_required"})
		return false
	}
	if ok, full := s.secretReveals.allow(identity); !ok {
		audit.Outcome = "rate-limited"
		if full {
			audit.Outcome = "limiter-full"
		}
		w.Header().Set("Retry-After", "6")
		s.writeError(w, http.StatusTooManyRequests, "Too many Secret reveals. Wait before trying again.")
		return false
	}
	return true
}

func (s *Server) handleRevealSecret(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ns, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	audit := auth.AuditActionDetails{Kind: "Secret", Action: "reveal-secret", Namespace: ns, Name: name, Outcome: "invalid"}
	defer func() { auth.AuditLogAction(r, audit) }()
	var req struct {
		UID             string `json:"uid"`
		ResourceVersion string `json:"resourceVersion"`
		Key             string `json:"key"`
		All             bool   `json:"all"`
	}
	if decodeBoundedJSONBody(w, r, 4096, &req) != nil || req.UID == "" || req.ResourceVersion == "" || (req.Key != "") == req.All || ns == "_" {
		s.writeError(w, http.StatusBadRequest, "Specify the Secret UID, resource version and either one key or all values")
		return
	}
	audit.Outcome = "denied"
	audit.Source = "key"
	if req.All {
		audit.Source = "full"
	}
	if !s.allowSecretReveal(w, r, &audit) {
		return
	}
	audit.Outcome = "unavailable"
	if !s.requireConnectedOrSyncing(w, r) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	cache := readCache(conn)
	if failure := s.preflightResourceGetFrom(r, cache, "secrets", ns, name, ""); failure != nil {
		switch readStatusFor(failure.code) {
		case http.StatusForbidden:
			audit.Outcome = "denied"
		case http.StatusNotFound:
			audit.Outcome = "not-found"
		}
		s.writeReadFailure(w, "secrets", failure, nil)
		return
	}
	if failure := outsideNamespacePin(conn, ns); failure != nil {
		audit.Outcome = "outside-namespace-pin"
		s.writeReadFailure(w, "secrets", failure, nil)
		return
	}
	if withheld := s.secretValuesWithheldFor(r, ns); withheld != nil {
		audit.Outcome = "denied"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		s.writeJSON(w, withheld)
		return
	}
	current, ok := s.gateResourceRead(w, conn, "secrets", "")
	if !ok {
		return
	}
	if current != cache {
		s.writeCollectionFailure(w, "secrets", errReadHandlesChanged)
		return
	}
	live := liveSecretRead(r, "secrets", "")
	if !live {
		if _, found := cache.CachedObject(k8score.Secrets, ns, name); !found {
			audit.Outcome = "not-found"
			s.writeError(w, http.StatusNotFound, "Secret unavailable. Refresh and try again.")
			return
		}
	}
	// Always reauthorize against Kubernetes as the requester. The informer
	// alone cannot establish current access or detect a recent rotation.
	var secret *corev1.Secret
	var err error
	status := http.StatusInternalServerError
	if live {
		secret, err = k8s.GetSecretLive(r.Context(), ns, name)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		secret, status, err = s.getLiveSecret(r.WithContext(ctx), ns, name)
	}
	if err != nil {
		audit.Outcome = kubernetesReadOutcome(err)
		switch {
		case k8s.IsUserTokenRequired(err.Error()):
			audit.Outcome = "denied"
			s.writeError(w, http.StatusForbidden, k8s.UserTokenRequiredMessage)
		case apierrors.IsUnauthorized(err):
			s.writeErrorFields(w, http.StatusUnauthorized, "Kubernetes authentication expired", map[string]string{"code": "identity_required"})
		case live:
			s.writeLiveSecretGetError(w, err, ns, name)
		default:
			s.writeError(w, status, "Unable to read Secret")
		}
		return
	}
	if readCache(conn) != cache {
		s.writeCollectionFailure(w, "secrets", errReadHandlesChanged)
		return
	}
	if string(secret.UID) != req.UID || secret.ResourceVersion != req.ResourceVersion {
		audit.Outcome = "changed"
		s.writeError(w, http.StatusConflict, "Secret changed. Refresh before revealing values.")
		return
	}
	data := secret.Data
	if !req.All {
		value, ok := data[req.Key]
		if !ok {
			audit.Outcome = "not-found"
			s.writeError(w, http.StatusNotFound, "Secret key not found")
			return
		}
		data = map[string][]byte{req.Key: value}
	}
	// Empty values must still serialize as base64 strings, distinct from masks.
	if data == nil {
		data = map[string][]byte{}
	}
	for key, value := range data {
		if value == nil {
			data[key] = []byte{}
		}
	}
	audit.Outcome = "success"
	s.writeJSON(w, data)
}
