package server

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
)

type requestAccessBudgetKey struct{}

func withRequestAccessBudget(r *http.Request, budget *atomic.Int32) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestAccessBudgetKey{}, budget))
}

func requestAccessBudget(ctx context.Context) *atomic.Int32 {
	budget, _ := ctx.Value(requestAccessBudgetKey{}).(*atomic.Int32)
	return budget
}

type CallerReadAuth struct {
	CanReadDecision      func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CanReadExactDecision func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CachedDecision       func(group, resource, namespace, verb string) (allowed, ok bool)
	UserNamespacesStatus func(ctx context.Context) (namespaces []string, failed bool)
	Budget               *atomic.Int32
}

func (s *Server) callerReadAuth(r *http.Request) CallerReadAuth {
	budget := requestAccessBudget(r.Context())
	if budget == nil {
		budget = readscope.NewAccessBudget(readscope.MaxAccessChecks)
	}
	return CallerReadAuth{
		CanReadDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecision(r, group, resource, namespace, verb)
		},
		CanReadExactDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecisionModeBudgeted(r, group, resource, namespace, verb, false, false)
		},
		CachedDecision: s.cachedAccessReview(r.Context(), auth.UserFromContext(r.Context())),
		UserNamespacesStatus: func(_ context.Context) ([]string, bool) {
			return s.getUserNamespacesWithStatus(r, nil)
		},
		Budget: budget,
	}
}

func (a CallerReadAuth) ensureBudget() *atomic.Int32 {
	if a.Budget != nil {
		return a.Budget
	}
	return readscope.NewAccessBudget(readscope.MaxAccessChecks)
}

func (a CallerReadAuth) canReadDecision(ctx context.Context, group, resource, namespace, verb string) (bool, bool) {
	if a.CanReadDecision == nil {
		return true, true
	}
	return a.CanReadDecision(ctx, group, resource, namespace, verb)
}

func (a CallerReadAuth) canReadExactDecision(ctx context.Context, group, resource, namespace, verb string) (bool, bool) {
	if a.CanReadExactDecision != nil {
		return a.CanReadExactDecision(ctx, group, resource, namespace, verb)
	}
	if a.CanReadDecision == nil {
		return true, true
	}
	return false, false
}

func (a CallerReadAuth) clusterFirstAccess(ctx context.Context, group, resource, verb string, namespaces []string) (allowed, denied, unchecked []string) {
	var cached func(string) (bool, bool)
	if a.CachedDecision != nil {
		cached = func(ns string) (bool, bool) {
			return a.CachedDecision(group, resource, ns, verb)
		}
	}
	return readscope.ClusterFirstNamespaceAccess(ctx, namespaces, a.ensureBudget(), cached, func(ns string) (bool, bool) {
		return a.canReadExactDecision(ctx, group, resource, ns, verb)
	})
}

func (a CallerReadAuth) userNamespacesStatus(ctx context.Context) ([]string, bool) {
	if a.UserNamespacesStatus == nil {
		return nil, false
	}
	return a.UserNamespacesStatus(ctx)
}

func (a CallerReadAuth) selectNamespaces(ctx context.Context, conn *k8s.Connection, cache *k8s.ResourceCache, requested []string) (readscope.Selection, readreason.Code) {
	ceiling, failed := a.userNamespacesStatus(ctx)
	access := readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}
	return resolveListNamespaces(cache, requested, access, namespaceScopePin(conn), !failed && ceiling == nil)
}

func readSessionGeneration(ctx context.Context, conn *k8s.Connection) string {
	if adm, ok := k8s.AdmissionFrom(ctx); ok && adm.Connection() == conn && adm.ID() != "" {
		return adm.ID()
	}
	if adm, ok := k8s.ServingAdmission(); ok && adm.Connection() == conn && adm.ID() != "" {
		return adm.ID()
	}
	if conn != nil && conn.ClientGeneration() > 0 {
		return strconv.FormatUint(conn.ClientGeneration(), 10)
	}
	return ""
}

func (s *Server) cachedAccessReview(ctx context.Context, user *auth.User) func(group, resource, namespace, verb string) (bool, bool) {
	if user == nil || s.permCache == nil {
		return nil
	}
	genStr := strconv.FormatUint(k8s.BoundOrCurrent(ctx).ClientGeneration(), 10)
	return func(group, resource, namespace, verb string) (bool, bool) {
		perms := k8s.PermissionCacheFor(ctx, s.permCache).Get(user.Username, user.Groups)
		if perms == nil {
			return false, false
		}
		return s.accessReviews.Cached(perms, genStr, pkgauth.AccessReviewQuestion{
			Verb: verb, Group: group, Resource: resource, Namespace: namespace,
		})
	}
}
