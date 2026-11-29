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
	pkgresourceactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// State reports whether a preview fact was resolved or could not be completed.
type State string

const (
	StateKnown      State = "known"
	StateIncomplete State = "incomplete"
)

// Request describes one preview-time fact lookup for an already-fetched target.
type Request struct {
	ActionID pkgresourceactions.ActionID
	Target   resourceid.Ref
	// Object is the live target fetched as the caller during preview preparation.
	// When present, its metadata is used for GitOps claim/owner evaluation
	// without mutating it, and its UID is verified against the cache.
	Object runtime.Object
	// Access authorizes every secondary cache read as the request's caller.
	// If nil and ctx carries an authenticated user, the reader fails closed with
	// readreason.UserPermissionCheckFailed; if ctx is unauthenticated, it
	// defaults to ownership.Unrestricted().
	Access AccessFunc
}

// Result holds the requested facts for one preview.
// Each field is nil when that fact is out of scope for Request.ActionID.
type Result struct {
	Autoscaler *AutoscalerFact
	GitOps     *GitOpsFact
}

// Reader computes request-scoped, authorized preview facts from Radar's
// request-bound connection caches without elevated reads.
type Reader struct {
	openSession func(ctx context.Context) (ownership.ReadSession, error)
	stillBound  func(ctx context.Context) bool
}

// NewReader returns a Reader backed by Radar's request-bound connection
// (k8s.BoundOrCurrent, k8s.BeginOwnershipReadFor, k8s.StillBound).
func NewReader() *Reader {
	return &Reader{
		openSession: openBoundSession,
		stillBound:  k8s.StillBound,
	}
}

// NewReaderWithSession returns a Reader backed by a custom session opener,
// intended for deterministic testing against synthetic sessions.
func NewReaderWithSession(open func(ctx context.Context) (ownership.ReadSession, error), stillBound func(ctx context.Context) bool) *Reader {
	if stillBound == nil {
		stillBound = func(context.Context) bool { return true }
	}
	return &Reader{
		openSession: open,
		stillBound:  stillBound,
	}
}

func openBoundSession(ctx context.Context) (ownership.ReadSession, error) {
	if !k8s.StillBound(ctx) {
		return nil, ownership.ErrCachesReplaced
	}
	conn := k8s.BoundOrCurrent(ctx)
	if conn == nil {
		return nil, ownership.ErrNotConnected
	}
	cache := conn.ResourceCache()
	if cache == nil {
		return nil, ownership.ErrNotConnected
	}
	return k8s.BeginOwnershipReadFor(conn, cache)
}

// Read computes all in-scope preview facts for req from one shared cache
// session, discarding any answer if the cluster connection or caches change
// during the read.
func (r *Reader) Read(ctx context.Context, req Request) Result {
	spec, ok := approvedScopes[req.ActionID]
	if !ok || !spec.scope.Any() {
		return Result{}
	}
	scope := spec.scope

	target := req.Target
	if target.Kind == "" {
		target.Group = spec.target.Group
		target.Kind = spec.target.Kind
	}
	if target.GroupKind() != spec.target {
		return incompleteResult(scope, readreason.ReadError)
	}
	if target.Namespace == "" {
		return incompleteResult(scope, readreason.NamespaceRequired)
	}
	if target.Name == "" {
		return incompleteResult(scope, readreason.ReadError)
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
		if (meta.GetNamespace() != "" && meta.GetNamespace() != target.Namespace) ||
			(meta.GetName() != "" && meta.GetName() != target.Name) {
			return incompleteResult(scope, readreason.ReadError)
		}
		fetched = ownership.Observe(target, meta)
		hasFetched = true
	}

	access := resolveAccess(ctx, req.Access, catalog)
	switch access.CanRead(target.GroupKind(), target.Namespace) {
	case ownership.Allowed:
	case ownership.Undecided:
		return incompleteResult(scope, readreason.UserPermissionCheckFailed)
	default:
		return incompleteResult(scope, readreason.UserForbidden)
	}

	relSession, hasRelSession := session.(relations.Session)

	// Verify target incarnation consistency when a live object was supplied.
	if hasFetched && fetched.UID != "" {
		cached := session.Object(target)
		if cached.State == ownership.Present && cached.Object.UID != fetched.UID {
			if session.ValidateCaches() != nil || (r.stillBound != nil && !r.stillBound(ctx)) {
				return incompleteResult(scope, readreason.ConnectionChanged)
			}
			return incompleteResult(scope, readreason.ReadError)
		}
	}

	var res Result
	if scope.Autoscaler {
		if !hasRelSession {
			res.Autoscaler = incompleteAutoscaler(readreason.ReadError)
		} else {
			res.Autoscaler = readAutoscaler(relSession, access, target)
		}
	}
	if scope.GitOps {
		readSession := session
		if hasFetched {
			readSession = liveTargetSession{ReadSession: session, fetched: fetched}
		}
		res.GitOps = readGitOps(readSession, relSession, hasRelSession, access, target, fetched, hasFetched)
	}

	if session.ValidateCaches() != nil || (r.stillBound != nil && !r.stillBound(ctx)) {
		return incompleteResult(scope, readreason.ConnectionChanged)
	}
	return res
}

func resolveAccess(ctx context.Context, fn AccessFunc, catalog *ownership.Catalog) ownership.Access {
	if fn != nil {
		if acc := fn(catalog); acc != nil {
			return acc
		}
	}
	// Never elevate an authenticated request to unrestricted access.
	if pkgauth.UserFromContext(ctx) != nil {
		return undecidedAccess{}
	}
	return ownership.Unrestricted()
}

func incompleteResult(scope Scope, reason readreason.Code) Result {
	var res Result
	if scope.Autoscaler {
		res.Autoscaler = incompleteAutoscaler(reason)
	}
	if scope.GitOps {
		res.GitOps = incompleteGitOps(reason)
	}
	return res
}

// liveTargetSession supplies the live target's metadata while keeping cache
// provenance for ancestors and recorded memberships, matching
// internal/k8s.AnswerLiveManager.
type liveTargetSession struct {
	ownership.ReadSession
	fetched ownership.Observation
}

func (s liveTargetSession) Object(ref resourceid.Ref) ownership.ObjectRead {
	read := s.ReadSession.Object(ref)
	if ref == s.fetched.Ref && (read.State == ownership.Present && (s.fetched.UID == "" || read.Object.UID == s.fetched.UID) || read.State == ownership.Absent || read.State == ownership.Unavailable) {
		return ownership.ObjectRead{State: ownership.Present, Object: s.fetched}
	}
	return read
}
