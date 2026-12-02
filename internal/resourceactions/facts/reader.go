// Package facts computes request-scoped, authorized preview facts (autoscaler
// and GitOps controller context) from Radar's existing informer caches and
// ownership views. Facts are informational only (no digest effect), stay bound
// to the request's cluster connection, and never elevate beyond caller access.
package facts

import (
	"context"
	"errors"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Scope selects which preview facts to compute; callers derive it from the
// canonical action family/key.
type Scope struct {
	Autoscaler bool
	GitOps     bool
}

// State reports whether a preview fact resolved or could not be completed.
type State string

const (
	StateKnown      State = "known"
	StateIncomplete State = "incomplete"
)

// Fact is the wire-neutral outcome of one preview fact lookup:
// StateKnown + Value != nil (present), StateKnown + Value == nil (proven absent),
// or StateIncomplete with Reason set.
type Fact[T any] struct {
	State  State
	Value  *T
	Reason readreason.Code
}

func (f *Fact[T]) Present() bool { return f != nil && f.State == StateKnown && f.Value != nil }
func (f *Fact[T]) Absent() bool  { return f != nil && f.State == StateKnown && f.Value == nil }

func incompleteFact[T any](reason readreason.Code) *Fact[T] {
	if reason == "" {
		reason = readreason.ReadError
	}
	return &Fact[T]{State: StateIncomplete, Reason: reason}
}

func primaryReason(reasons []readreason.Code) readreason.Code {
	if p := readreason.Primary(reasons); p != "" {
		return p
	}
	return readreason.ReadError
}

func accessDenyReason(d ownership.Decision) readreason.Code {
	switch d {
	case ownership.Allowed:
		return ""
	case ownership.Undecided:
		return readreason.UserPermissionCheckFailed
	default:
		return readreason.UserForbidden
	}
}

func kindServed(catalog *ownership.Catalog, gk resourceid.GroupKind) (bool, readreason.Code) {
	if catalog.Ambiguous(gk) {
		return false, readreason.ReadError
	}
	if _, ok := catalog.Kind(gk); ok {
		return true, ""
	}
	if !catalog.CoversGroup(gk.Group) {
		return false, readreason.ReadError
	}
	return false, ""
}

// Request describes one preview-time fact lookup for an already-fetched target.
type Request struct {
	Scope  Scope
	Target resourceid.Ref
	// Object is the live target fetched as the caller during preview preparation.
	// Its metadata is read without mutation and its UID is checked against the cache.
	Object runtime.Object
	// Access builds the caller's ownership.Access once the session catalog is known.
	// Authenticated contexts with nil Access fail closed; unauthenticated contexts
	// default to ownership.Unrestricted().
	Access func(*ownership.Catalog) ownership.Access
}

// Result holds the requested preview facts; unrequested facts are nil.
type Result struct {
	Autoscaler *Fact[AutoscalerValue]
	GitOps     *Fact[GitOpsValue]
}

// Reader computes preview facts from Radar's request-bound connection caches.
type Reader struct {
	openSession func(ctx context.Context) (ownership.ReadSession, error)
	stillBound  func(ctx context.Context) bool
}

// NewReader returns a Reader backed by Radar's request-bound connection.
func NewReader() *Reader {
	return &Reader{openSession: openBoundSession, stillBound: k8s.StillBound}
}

func openBoundSession(ctx context.Context) (ownership.ReadSession, error) {
	if !k8s.StillBound(ctx) {
		return nil, ownership.ErrCachesReplaced
	}
	conn := k8s.BoundOrCurrent(ctx)
	if conn == nil || conn.ResourceCache() == nil {
		return nil, ownership.ErrNotConnected
	}
	return k8s.BeginOwnershipReadFor(conn, conn.ResourceCache())
}

// Read computes all requested facts from one shared cache session, discarding
// any answer if the cluster connection or caches change mid-read.
func (r *Reader) Read(ctx context.Context, req Request) Result {
	scope, target := req.Scope, req.Target
	if !scope.Autoscaler && !scope.GitOps {
		return Result{}
	}
	if target.Kind == "" || target.Name == "" {
		return incompleteResult(scope, readreason.ReadError)
	}
	if target.Namespace == "" {
		return incompleteResult(scope, readreason.NamespaceRequired)
	}
	if r == nil || r.openSession == nil {
		return incompleteResult(scope, readreason.ClusterConnecting)
	}
	if r.stillBound != nil && !r.stillBound(ctx) {
		return incompleteResult(scope, readreason.ConnectionChanged)
	}

	session, err := r.openSession(ctx)
	if err != nil {
		if errors.Is(err, ownership.ErrCachesReplaced) {
			return incompleteResult(scope, readreason.ConnectionChanged)
		}
		return incompleteResult(scope, readreason.ClusterConnecting)
	}
	catalog := session.Catalog()
	if catalog == nil || len(catalog.DependentKinds()) == 0 {
		if catalog != nil && catalog.Complete() {
			return incompleteResult(scope, readreason.ReadError)
		}
		return incompleteResult(scope, readreason.ClusterConnecting)
	}

	var fetched ownership.Observation
	var hasFetched bool
	if req.Object != nil {
		meta, err := apimeta.Accessor(req.Object)
		if err != nil {
			return incompleteResult(scope, readreason.ReadError)
		}
		if gvk := req.Object.GetObjectKind().GroupVersionKind(); gvk.Kind != "" && (gvk.Group != target.Group || gvk.Kind != target.Kind) {
			return incompleteResult(scope, readreason.ReadError)
		}
		if (meta.GetNamespace() != "" && meta.GetNamespace() != target.Namespace) ||
			(meta.GetName() != "" && meta.GetName() != target.Name) {
			return incompleteResult(scope, readreason.ReadError)
		}
		fetched, hasFetched = ownership.Observe(target, meta), true
	}

	access := resolveAccess(ctx, req.Access, catalog)
	if reason := accessDenyReason(access.CanRead(target.GroupKind(), target.Namespace)); reason != "" {
		return incompleteResult(scope, reason)
	}

	relSession, _ := session.(relations.Session)
	var fetchedPtr *ownership.Observation
	if hasFetched {
		fetchedPtr = &fetched
		if relSession != nil {
			captured, current := relations.CaptureSubject(relSession, target, req.Object)
			if !current {
				if session.ValidateCaches() != nil || (r.stillBound != nil && !r.stillBound(ctx)) {
					return incompleteResult(scope, readreason.ConnectionChanged)
				}
				return incompleteResult(scope, readreason.ReadError)
			}
			relSession = seededRelSession{Session: captured, fetched: fetched, object: req.Object}
			session = captured
		} else if fetched.UID != "" {
			if cached := session.Object(target); cached.State == ownership.Present && cached.Object.UID != fetched.UID {
				if session.ValidateCaches() != nil || (r.stillBound != nil && !r.stillBound(ctx)) {
					return incompleteResult(scope, readreason.ConnectionChanged)
				}
				return incompleteResult(scope, readreason.ReadError)
			}
		}
	}

	var res Result
	if scope.Autoscaler {
		if relSession == nil {
			res.Autoscaler = incompleteFact[AutoscalerValue](readreason.ReadError)
		} else {
			res.Autoscaler = readAutoscaler(relSession, access, target, req.Object)
		}
	}
	if scope.GitOps {
		res.GitOps = readGitOps(session, relSession, access, target, fetchedPtr)
	}

	if session.ValidateCaches() != nil || (r.stillBound != nil && !r.stillBound(ctx)) {
		return incompleteResult(scope, readreason.ConnectionChanged)
	}
	return res
}

func resolveAccess(ctx context.Context, fn func(*ownership.Catalog) ownership.Access, catalog *ownership.Catalog) ownership.Access {
	if fn != nil {
		if acc := fn(catalog); acc != nil {
			return acc
		}
	}
	if pkgauth.UserFromContext(ctx) != nil {
		return undecidedAccess{}
	}
	return ownership.Unrestricted()
}

func incompleteResult(scope Scope, reason readreason.Code) Result {
	var res Result
	if scope.Autoscaler {
		res.Autoscaler = incompleteFact[AutoscalerValue](reason)
	}
	if scope.GitOps {
		res.GitOps = incompleteFact[GitOpsValue](reason)
	}
	return res
}

// seededRelSession lets relations.View.Referrers resolve a live-fetched target
// even while the informer cache lags behind the live API GET.
type seededRelSession struct {
	relations.Session
	fetched ownership.Observation
	object  runtime.Object
}

func (s seededRelSession) Borrow(ref resourceid.Ref) (runtime.Object, ownership.ObjectRead) {
	obj, read := s.Session.Borrow(ref)
	if ref == s.fetched.Ref && (read.State == ownership.Absent || read.State == ownership.Unavailable) {
		return s.object, ownership.ObjectRead{State: ownership.Present, Object: s.fetched}
	}
	return obj, read
}
