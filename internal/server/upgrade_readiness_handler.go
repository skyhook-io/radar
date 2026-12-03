package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/upgrade"
	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

// upgradeReadinessResponse wraps the scan with serving-layer freshness fields:
// observedAt is when the underlying scan ran (a memoized response keeps the
// original stamp, not the response time), and scanId identifies the snapshot
// so paging consumers can bind follow-up reads to it.
type upgradeReadinessResponse struct {
	*upgradereadiness.ScanResults
	ObservedAt time.Time `json:"observedAt"`
	ScanID     string    `json:"scanId"`
	FromCache  bool      `json:"fromCache,omitempty"`
}

func (s *Server) handleUpgradeReadiness(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	ctx := k8s.CaptureConnection(r.Context())
	memo := connectionruntime.Capture(ctx).Upgrade
	refresh := r.URL.Query().Get("refresh") == "true"
	outcome, err := upgrade.ScanMemoized(ctx, memo, func(ctx context.Context) upgrade.EvidenceAuthorizer {
		return httpUpgradeAuthorizer{s: s, r: r.WithContext(ctx)}
	}, r.URL.Query().Get("target"), refresh)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		s.writeUpgradeReadinessError(w, err)
		return
	}
	s.writeJSON(w, upgradeReadinessResponse{
		ScanResults: outcome.Results,
		ObservedAt:  outcome.ObservedAt,
		ScanID:      outcome.ScanID,
		FromCache:   outcome.FromCache,
	})
}

func (s *Server) writeUpgradeReadinessError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, upgradereadiness.ErrInvalidTargetVersion), errors.Is(err, upgradereadiness.ErrNonForwardTarget):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, upgradereadiness.ErrInvalidCurrentVersion):
		s.writeError(w, http.StatusServiceUnavailable, "Unable to determine the cluster Kubernetes version")
	case errors.Is(err, upgrade.ErrScanNotReady):
		s.writeError(w, http.StatusServiceUnavailable, "Cache not initialized")
	default:
		s.writeError(w, http.StatusInternalServerError, "Upgrade impact scan failed")
	}
}

// upgradeReadinessNamespaces intentionally ignores the active namespace picker:
// an upgrade affects the cluster, while the picker is only a browsing filter.
// Authenticated users are still limited to their full RBAC namespace ceiling,
// and --namespace-scope remains an explicit hard boundary on cached evidence.
func (s *Server) upgradeReadinessNamespaces(r *http.Request) []string {
	if k8s.ForceNamespaceScope {
		if namespace := k8s.BoundOrCurrent(r.Context()).NamespaceScopeTarget(); namespace != "" {
			return s.getUserNamespaces(r, []string{namespace})
		}
		return []string{}
	}
	return s.getUserNamespaces(r, nil)
}

func (s *Server) canReadSubresource(r *http.Request, group, resource, subresource, namespace, verb string) bool {
	allowed, _ := s.canReadSubresourceDecision(r, group, resource, subresource, namespace, verb)
	return allowed
}

func (s *Server) canReadSubresourceDecision(r *http.Request, group, resource, subresource, namespace, verb string) (bool, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		return true, true
	}
	client := k8s.BoundOrCurrent(r.Context()).Client()
	if client == nil {
		return false, false
	}
	allowed, err := auth.SubjectCanISubresource(r.Context(), client, user.Username, user.Groups, namespace, group, resource, subresource, verb)
	if err != nil {
		log.Printf("[upgrade-impact] authorization failed for %s on %s/%s: %v", verb, resource, subresource, err)
		return false, false
	}
	return ceilingGatedDecision(r.Context(), user, group, resource, subresource, namespace, verb, allowed, true)
}

// httpUpgradeAuthorizer adapts (*Server, *http.Request) to the upgrade
// evidence seam. Every method delegates to the exact helper the handler
// called before the extraction, so decisions are byte-for-byte identical.
type httpUpgradeAuthorizer struct {
	s *Server
	r *http.Request
}

func (a httpUpgradeAuthorizer) Namespaces() []string {
	return a.s.upgradeReadinessNamespaces(a.r)
}

func (a httpUpgradeAuthorizer) CanList(group, resource, namespace string) upgrade.EvidenceAuthorizationDecision {
	allowed, authoritative := a.s.canReadDecision(a.r, group, resource, namespace, "list")
	return upgrade.EvidenceAuthorizationDecision{Allowed: allowed, Authoritative: authoritative}
}

func (a httpUpgradeAuthorizer) CanGetSubresource(group, resource, subresource string) upgrade.EvidenceAuthorizationDecision {
	allowed, authoritative := a.s.canReadSubresourceDecision(a.r, group, resource, subresource, "", "get")
	return upgrade.EvidenceAuthorizationDecision{Allowed: allowed, Authoritative: authoritative}
}

func (a httpUpgradeAuthorizer) PersonCanGetSubresource(group, resource, subresource string) upgrade.EvidenceAuthorizationDecision {
	user := auth.UserFromContext(a.r.Context())
	if user == nil {
		return upgrade.EvidenceAuthorizationDecision{Allowed: true, Authoritative: true}
	}
	client := k8s.BoundOrCurrent(a.r.Context()).Client()
	if client == nil {
		return upgrade.EvidenceAuthorizationDecision{}
	}
	allowed, err := auth.SubjectCanISubresource(a.r.Context(), client, user.Username, user.Groups, "", group, resource, subresource, "get")
	if err != nil {
		log.Printf("[upgrade-impact] authorization failed for get on %s/%s: %v", resource, subresource, err)
		return upgrade.EvidenceAuthorizationDecision{}
	}
	return upgrade.EvidenceAuthorizationDecision{Allowed: allowed, Authoritative: true}
}

func (a httpUpgradeAuthorizer) FilterNamespacesByCanList(group, resource string, namespaces []string) ([]string, bool) {
	return a.s.filterNamespacesByCanReadDecision(a.r, group, resource, "list", namespaces)
}
