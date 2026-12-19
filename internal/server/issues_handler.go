package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/filter"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// callerReadsAllNamespaces reports whether the caller is unrestricted by
// namespace, from the permissions parseNamespacesForUser already resolved.
// Store-wide facts, such as when Radar's held history becomes complete, go
// only to such callers.
func (s *Server) callerReadsAllNamespaces(r *http.Request) bool {
	user := auth.UserFromContext(r.Context())
	if user == nil || s.permCache == nil {
		return true
	}
	perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
	return perms != nil && perms.AllowedNamespaces == nil
}

// recentChangeReadFilter admits only RecentChange rows the ctx user can read,
// via the shared per-kind gate (RecentChange.APIVersion disambiguates CRD kind
// collisions), for meaningfulchanges.Query.Allow. nil when auth is off.
func (s *Server) recentChangeReadFilter(ctx context.Context) func(issuesapi.RecentChange) bool {
	if auth.UserFromContext(ctx) == nil {
		return nil
	}
	authz := s.changeAuthorizerForCtx(ctx)
	disc := k8s.BoundOrCurrent(ctx).Discovery()
	return func(c issuesapi.RecentChange) bool {
		return disc.ChangeReadAllowed(c.Kind, c.APIVersion, c.Namespace, authz)
	}
}

// recentChangeViewer gates the Pod and workload names change rows carry, plus
// exact ClusterReport message diff visibility. The zero Viewer when auth is off.
func (s *Server) recentChangeViewer(ctx context.Context) meaningfulchanges.Viewer {
	user := auth.UserFromContext(ctx)
	if user == nil {
		return meaningfulchanges.Viewer{}
	}
	canGetPods := map[string]bool{}
	return meaningfulchanges.Viewer{
		CanReadPods: func(namespace string) bool {
			if namespace == "" {
				return false
			}
			allowed, checked := canGetPods[namespace]
			if !checked {
				allowed = s.canReadUser(ctx, user, "", "pods", namespace, "get")
				canGetPods[namespace] = allowed
			}
			return allowed
		},
		CanReadConsumer: s.recentChangeReadFilter(ctx),
	}
}

// handleIssues serves GET /api/issues — "what's broken right now."
// Composes the curated operational sources (workload/pod problems,
// dangling references, pod-startup blockers, and False CRD conditions),
// severity-ranked. Raw Warning events live at /api/events + the timeline;
// policy posture (Kyverno) and static best-practice findings live in
// /api/audit. Those are deliberately NOT issue sources — detection
// provenance is not a triage axis, so there is no source= filter (the
// `source` field is still on each returned row, and filter= CEL can slice
// on it for power users).
//
// Query params:
//
//	namespace= / namespaces=  one or comma-separated
//	severity=  critical,warning  (default: all)
//	kind=      Pod,Deployment,...  (default: all)
//	filter=    optional CEL predicate over each row (bindings include source)
//	limit=     default 200, max 1000 (counts issue groups, not member objects)
//	view=      flat → raw pre-fold evidence rows (debug); default → grouped
//	           blockers → one row per verified shared scheduling blocker
//	blocker=   with view=blockers, list the blocker’s workload issues
//	after=     continue a blocker member page after this workload issue ID
func (s *Server) handleIssues(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	q := r.URL.Query()
	blockerView := q.Get("view") == "blockers"
	if err := issues.ValidateSchedulingBlockerQuery(blockerView, q.Get("blocker"), q.Get("after")); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Auth-filter the requested namespaces. nil = "all namespaces" (user
	// is unrestricted); non-nil empty = "user has no access to anything
	// they asked for".
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		// If the caller EXPLICITLY named namespace(s) they can't access, that's
		// a denial — surface it as 403, not an empty (reads-as-"nothing broken")
		// list. Bad trust boundary otherwise, especially for an agent.
		if q.Get("namespace") != "" || q.Get("namespaces") != "" {
			s.writeError(w, http.StatusForbidden, "no access to the requested namespace(s)")
			return
		}
		s.writeJSON(w, issuesapi.Response{Issues: []issuesapi.Issue{}, SchedulingBlockerView: blockerView})
		return
	}

	severities, err := parseSeverities(q.Get("severity"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	filters := issues.Filters{
		Namespaces: namespaces,
		Severities: severities,
		Kinds:      splitCSV(q.Get("kind")),
		Limit:      parseLimit(q.Get("limit")),
		// Grouped is the product default — one row per subject+category.
		// ?view=flat returns the raw pre-fold evidence rows for debugging
		// ("what folded into this group?") and internal inspection.
		Grouped:              q.Get("view") != "flat",
		CanReadClusterScoped: s.issueClusterScopedAccess(r),
		CanReadRelated:       s.issueRelatedResourceAccess(r),
		CanReadSubject:       s.issueSubjectAccess(r),
		CanReadEvidence:      s.issueEvidenceAccess(r),
	}
	if expr := q.Get("filter"); expr != "" {
		f, err := filter.CachedIssueFilter(expr)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "filter: "+err.Error())
			return
		}
		filters.Filter = f
	}

	composeFilters := filters
	if blockerView {
		provider.ReadSchedulingBlockerEvidence(r.Context())
		composeFilters.Severities = nil
		composeFilters.FoldSchedulingAvailability = true
	}
	composeFilters.Limit = issues.NoLimit
	composeFilters.Filter = nil
	out, stats := issues.ComposeWithStats(provider, composeFilters)
	helmIssues, _, helmUnchecked, helmIncomplete := s.nativeHelmIssuesForRequest(r, nil, filters.Kinds, "")
	var resp issues.ListResponse
	if blockerView {
		resp = issues.ProjectSchedulingBlockerList(out, stats, filters, helmIssues, provider, q.Get("blocker"), q.Get("after"))
	} else {
		out, stats = issues.MergeExternalIssues(out, stats, filters, helmIssues)
		resp = issues.NewListResponse(out, stats)
	}
	if helmIncomplete {
		resp.UncheckedSources = append(resp.UncheckedSources, helmUnchecked)
	}
	inNamespace := s.callerNamespaces(r)
	resp.ClusterContext = provider.ClusterContextForIssues(namespaces, resp.Issues, func(group, resource, namespace string) bool {
		return inNamespace(namespace) && s.canRead(r, group, resource, namespace, "list")
	})
	if !blockerView && len(namespaces) == 1 && stats.TotalMatched == len(out) && meaningfulchanges.IssueChangesQueryEligible(q.Get("kind"), q.Get("filter"), q.Get("severity")) {
		if recentChangesReason := meaningfulchanges.IssueChangesReason(out); recentChangesReason != "" {
			recentResult, err := meaningfulchanges.Recent(r.Context(), meaningfulchanges.Query{
				Namespaces: []string{namespaces[0]},
				Since:      meaningfulchanges.DefaultSince,
				Limit:      meaningfulchanges.IssueChangesFetchLimit(recentChangesReason),
				FieldLimit: meaningfulchanges.DefaultFieldLimit,
				// Per-kind RBAC: recent_changes is namespace-filtered but not
				// per-kind — drop changes for kinds the caller can't read before
				// ranking and the cut, so priority/recap logic operates on the
				// visible set.
				Allow:  s.recentChangeReadFilter(r.Context()),
				Viewer: s.recentChangeViewer(r.Context()),
			})
			if err != nil {
				resp.RecentChangesError = err.Error()
			} else {
				meaningfulchanges.ApplyIssueChanges(&resp, recentResult, out, recentChangesReason,
					meaningfulchanges.IssueSeveritySetComplete(severities), s.callerReadsAllNamespaces(r))
			}
		}
	}
	if result := conn.CachedPermissionResult(); result != nil {
		if visibility := k8s.BuildVisibilitySummary(result, k8s.VisibilityNamespace(namespaces)); visibility != nil {
			resp.Visibility = visibility
		}
	}
	if blockerView && !k8s.StillBound(r.Context()) {
		s.writeReadFailure(w, "", errReadHandlesChanged, nil)
		return
	}
	s.writeJSON(w, resp)
}

func (s *Server) issueClusterScopedAccess(r *http.Request) func(kind, group string) bool {
	conn := k8s.BoundOrCurrent(r.Context())
	return func(kind, group string) bool {
		if auth.UserFromContext(r.Context()) == nil {
			return true
		}
		clusterScoped, gvrGroup, gvrResource := conn.Discovery().ClassifyKindScope(kind, group)
		if !clusterScoped {
			return false
		}
		return s.canRead(r, gvrGroup, gvrResource, "", "list")
	}
}

func (s *Server) issueRelatedResourceAccess(r *http.Request) func(issues.Ref) bool {
	conn := k8s.BoundOrCurrent(r.Context())
	return func(ref issues.Ref) bool {
		if auth.UserFromContext(r.Context()) == nil {
			return true
		}
		if ref.Namespace != "" || strings.EqualFold(ref.Kind, "Namespace") {
			if s.preflightResourceGet(r, normalizeKind(ref.Kind), ref.Namespace, ref.Name, ref.Group) != nil {
				return false
			}
			switch {
			case ref.Group == "apps" && ref.Kind == "ReplicaSet":
				return s.canRead(r, ref.Group, "replicasets", ref.Namespace, "get")
			case ref.Group == "batch" && ref.Kind == "Job":
				return s.canRead(r, ref.Group, "jobs", ref.Namespace, "get")
			case ref.Group == sveltos.ConfigGroup && strings.EqualFold(ref.Kind, "Profile"):
				return s.canRead(r, sveltos.ConfigGroup, "profiles", ref.Namespace, "get")
			}
			return true
		}
		clusterScoped, group, resource := conn.Discovery().ClassifyKindScope(ref.Kind, ref.Group)
		return clusterScoped && s.canRead(r, group, resource, "", "get")
	}
}

// nativeHelmIssuesForRequest reads Helm release storage on the request's
// context, so the read stops when the caller disconnects instead of running
// to completion for nobody. incomplete reports a failed read whose answer
// someone is still waiting for (see helm.IssueReadUnchecked); the issues
// returned alongside it come from the namespaces that were read. name, when
// set, keeps one release; the releases read are returned with the issues so
// one read can also serve the release's history. namespaces nil means the
// caller's namespaces, resolved on the connection the read is bound to.
func (s *Server) nativeHelmIssuesForRequest(r *http.Request, namespaces []string, kinds []string, name string) (found []issues.Issue, releases []helm.HelmRelease, unchecked issuesapi.UncheckedSource, incomplete bool) {
	if !issues.KindFilterIncludes(kinds, "HelmRelease", "helmreleases") {
		return nil, nil, unchecked, false
	}
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	helmClient := helm.GetClient(r.Context())
	if helmClient == nil {
		return nil, nil, unchecked, false
	}
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	username, groups := "", []string(nil)
	if user != nil {
		username, groups = user.Username, user.Groups
	}
	helmNamespaces := namespaces
	if helmNamespaces == nil {
		helmNamespaces = s.parseNamespacesForUser(r)
	}
	checked := true
	var unread []string
	if helmNamespaces == nil {
		var ok bool
		helmNamespaces, ok, checked, unread = s.resolveHelmStorageScope(r)
		if !ok {
			return nil, nil, unchecked, false
		}
	}
	releases, err := helmClient.ListIssueReleasesAcrossNamespaces(ctx, helmNamespaces, user)
	if name != "" {
		releases = slices.DeleteFunc(releases, func(rel helm.HelmRelease) bool { return rel.Name != name })
	}
	unchecked, incomplete = helm.ReportIssueRead(ctx, err, username, groups, helmNamespaces)
	// Namespaces left out because the caller can't read Helm's storage there
	// were never read, and the Helm view still lists their releases.
	if !errors.Is(ctx.Err(), context.Canceled) {
		unchecked, incomplete = helm.AddUnreadNamespaces(unchecked, incomplete, unread, checked)
	}
	return issues.NativeHelmReleaseIssues(releases, time.Now()), releases, unchecked, incomplete
}

// handleResourceIssues serves GET /api/issues/resource/{kind}/{namespace}/{name}
// — the live Issues that touch ONE resource: its own issues plus, for a workload,
// the issues on its owned pods (owner rollup). Backs the "Operational Issues"
// section in the resource detail. Namespace "_" denotes a cluster-scoped resource;
// optional ?group= disambiguates a CRD whose kind collides with a core kind.
//
// RBAC follows the drawer (docs/authentication.md, "Read granularity"): the
// preflight gates the subject, and every row is gated the same way before
// grouping, so a member, count or diagnostic link never comes from a namespace
// or a Secret the caller can't open. A cluster-scoped subject's issues are
// composed across namespaces, which that per-row gate keeps to the caller's.
// ?coverage=1 returns an envelope that also says whether Radar watches the
// subject's kind and counts what the caller's access withheld.
//
// ?correlate=<issueID> (which implies the envelope) adds that issue's
// correlated changes, read as the caller over a window from an hour before
// the issue was first seen until now; other issues are unchanged. Only a
// request naming it pays for the read. A native Helm release (kind
// HelmRelease, group helm.sh) is composed from its storage read as the
// caller, and that one read also serves its history.
// ?view=blockers attaches verified shared blocker membership to local issues.
func (s *Server) handleResourceIssues(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	namespace := chi.URLParam(r, "namespace")
	if namespace == "_" { // cluster-scoped sentinel
		namespace = ""
	}
	correlateID := r.URL.Query().Get("correlate")
	if namespace != "" && r.URL.Query().Get("view") == "blockers" {
		provider.ReadSchedulingBlockerEvidence(r.Context())
	}
	var correlate []string
	if correlateID != "" {
		correlate = []string{correlateID}
	}
	read, err := s.readResourceIssues(r, provider, resourceIssuesTarget{
		rawKind:   chi.URLParam(r, "kind"),
		group:     r.URL.Query().Get("group"),
		namespace: namespace,
		name:      chi.URLParam(r, "name"),
	}, correlate)
	if err != nil {
		s.writeReadFailure(w, read.kind, err, nil)
		return
	}
	if r.URL.Query().Get("coverage") != "1" && correlateID == "" {
		s.writeJSON(w, read.related)
		return
	}
	resp := s.coveredResourceIssues(r, provider, read, issuesapi.Category(r.URL.Query().Get("recoveryFor")))
	resp.CorrelationStatus = read.correlationStatus[correlateID]
	group, kind, name := read.target.group, read.kind, read.target.name
	if kind == "CronJob" && (group == "batch" || group == "") && namespace != "" && s.canRead(r, "", "events", namespace, "list") {
		resp.SchedulingReport = k8s.GetCronJobSchedulingEvidence(conn, namespace, name)
	}
	if kind == "Node" && group == "" && namespace == "" && s.canRead(r, "", "nodes", "", "list") {
		resp.NodeCertificateReport = provider.NodeCertificateReport(name)
	}
	if namespace != "" && issues.HasChaosMeshCRDs(conn.Discovery()) {
		inNamespace := s.callerNamespaces(r)
		resp.ActiveChaos = provider.ChaosContextForResource(
			group, kind, namespace, name,
			s.chaosRelatedResourceAccess(r),
			func(g, res, ns string) bool {
				return inNamespace(ns) && s.canRead(r, g, res, ns, "list")
			},
			s.issueClusterScopedAccess(r),
		)
	}
	if resourceIssuesHandlesChanged(conn, read.subjectCache, read.subjectDynamic) {
		s.writeCollectionFailure(w, kind, errReadHandlesChanged)
		return
	}
	s.writeJSON(w, resp)
}

// ResourceActiveChaosResponse is the lightweight envelope returned by
// GET /api/issues/resource/{kind}/{namespace}/{name}/chaos so ordinary resource
// drawers can fetch active Chaos Mesh context without switching away from the
// fast per-resource issues hook or re-running issue composition.
type ResourceActiveChaosResponse struct {
	ActiveChaos *issuesapi.ClusterChaosContext `json:"active_chaos,omitempty"`
}

func canonicalResourceKind(conn *k8s.Connection, rawKind, group string) string {
	kind := rawKind
	if conn != nil {
		if disc := conn.Discovery(); disc != nil {
			if gvr, ok := disc.GetGVRWithGroup(rawKind, group); ok {
				if canonical := disc.GetKindForGVR(gvr); canonical != "" {
					kind = canonical
				}
			}
		}
	}
	if kind == rawKind {
		if b, ok := resourceid.BuiltinForName(rawKind); ok && (group == "" || group == b.Group) {
			kind = b.Kind
		}
	}
	return kind
}

func (s *Server) chaosRelatedResourceAccess(r *http.Request) func(issues.Ref) bool {
	base := s.issueRelatedResourceAccess(r)
	return func(ref issues.Ref) bool {
		if !base(ref) {
			return false
		}
		if ref.Group == "" && ref.Kind == "Service" && ref.Namespace != "" {
			return s.canRead(r, "", "services", ref.Namespace, "get")
		}
		return true
	}
}

// handleResourceActiveChaos serves GET /api/issues/resource/{kind}/{namespace}/{name}/chaos.
// It performs the same subject authorization as handleResourceIssues and runs
// only the in-memory Chaos Mesh matcher (no issue composition).
func (s *Server) handleResourceActiveChaos(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	rawKind := chi.URLParam(r, "kind")
	group := r.URL.Query().Get("group")
	namespace := chi.URLParam(r, "namespace")
	if namespace == "_" {
		namespace = ""
	}
	name := chi.URLParam(r, "name")
	if failure := s.preflightResourceGet(r, normalizeKind(rawKind), namespace, name, group); failure != nil {
		s.writeReadFailure(w, rawKind, failure, nil)
		return
	}
	resp := ResourceActiveChaosResponse{}
	if namespace != "" && issues.HasChaosMeshCRDs(conn.Discovery()) {
		kind := canonicalResourceKind(conn, rawKind, group)
		inNamespace := s.callerNamespaces(r)
		resp.ActiveChaos = provider.ChaosContextForResource(
			group, kind, namespace, name,
			s.chaosRelatedResourceAccess(r),
			func(g, res, ns string) bool {
				return inNamespace(ns) && s.canRead(r, g, res, ns, "list")
			},
			s.issueClusterScopedAccess(r),
		)
	}
	s.writeJSON(w, resp)
}

func (s *Server) coveredResourceIssues(r *http.Request, provider *issues.CacheProvider, read resourceIssuesRead, category issuesapi.Category) ResourceIssuesResponse {
	conn := k8s.BoundOrCurrent(r.Context())
	group, kind, namespace, name := read.target.group, read.kind, read.target.namespace, read.target.name
	resp := ResourceIssuesResponse{Issues: read.related, Coverage: resourceIssuesCoverageOK, Unchecked: read.unchecked}
	if !read.nativeHelm {
		resp.Coverage = resourceIssuesCoverage(conn, kind, group, namespace)
	}
	withheld := len(read.evidenceWithheld) + s.clusterScopedSubjectIssuesWithheld(r, provider, read.related, group, kind, namespace, name)
	if withheld > 0 {
		resp.Withheld = &ResourceIssuesWithheld{Issues: withheld}
	}
	if result := conn.CachedPermissionResult(); result != nil {
		var namespaces []string
		if namespace != "" {
			namespaces = []string{namespace}
		}
		resp.Visibility = k8s.BuildVisibilitySummary(result, k8s.VisibilityNamespace(namespaces))
	}
	if category != "" && resp.Coverage == resourceIssuesCoverageOK && !resp.partial() &&
		!slices.ContainsFunc(read.related, func(issue issues.Issue) bool { return issue.Category == category }) {
		resp.Recovery = s.positiveIssueEvidence(r, read, category)
	}
	return resp
}

func (resp ResourceIssuesResponse) partial() bool {
	return resp.Visibility != nil || resp.Withheld != nil && resp.Withheld.Issues > 0 || len(resp.Unchecked) > 0
}

func resourceIssuesHandlesChanged(conn *k8s.Connection, cache *k8s.ResourceCache, dyn *k8s.DynamicResourceCache) bool {
	return conn.ResourceCache() != cache || (dyn != nil && (conn.DynamicResourceCache() != dyn || dyn.IsStopped()))
}

// resourceIssuesTarget names the resource a per-resource issues read is
// about, as the route spells it: kind may be a plural or a Kind, and an
// empty namespace is a cluster-scoped resource.
type resourceIssuesTarget struct {
	rawKind, group, namespace, name string
}

// resourceIssuesRead is one per-resource issues read before the envelope is
// built.
type resourceIssuesRead struct {
	target resourceIssuesTarget
	// kind is the canonical Kind the route's kind resolved to; on a failed
	// read it names the resource the failure is about.
	kind             string
	related          []issues.Issue
	unchecked        []issuesapi.UncheckedSource
	evidenceWithheld map[string]bool
	nativeHelm       bool
	subjectCache     *k8s.ResourceCache
	subjectDynamic   *k8s.DynamicResourceCache
	// correlationStatus is the envelope's correlation_status per correlated
	// id; empty for an id that was found.
	correlationStatus map[string]string
	// correlationHistory is each correlated id's history coverage before it
	// is filtered for the caller; server-side only.
	correlationHistory map[string]issuesapi.HistoryCoverage
}

// readResourceIssues is the per-resource issues read shared by the
// per-resource route and the batched row-changes route: the drawer's
// preflight on the resource, the scoped composition with its per-row gates,
// and the correlation of each id in correlate. The error is a read failure
// to report as is, the preflight's or a changed connection.
func (s *Server) readResourceIssues(r *http.Request, provider *issues.CacheProvider, target resourceIssuesTarget, correlate []string) (resourceIssuesRead, error) {
	rawKind, group, namespace, name := target.rawKind, target.group, target.namespace, target.name
	read := resourceIssuesRead{target: target, kind: rawKind}

	// Authorize exactly like the resource drawer's GET (preflightResourceGet):
	// cluster-scoped get-SAR (fails closed), namespace access, and the
	// per-namespace Secret get-SAR — so this can't surface issues for a resource
	// the caller couldn't open in the drawer.
	if failure := s.preflightResourceGet(r, normalizeKind(rawKind), namespace, name, group); failure != nil {
		return read, failure
	}

	// RelatedIssues matches by canonical Kind (EqualFold). Resolve the route's
	// plural name to the canonical Kind via discovery — covers every kind + CRDs
	// (jobs, cronjobs, nodes, pvcs, hpas, pdbs, …), so a direct API consumer
	// passing a plural can't silently get an empty result. Canonical (PascalCase)
	// input passes straight through the rawKind fallback when discovery can't
	// resolve it (e.g. not yet connected).
	conn := k8s.BoundOrCurrent(r.Context())
	kind := canonicalResourceKind(conn, rawKind, group)

	// Scope the scan to the resource's namespace (a workload's owned pods live
	// there too); cluster-scoped resources scan all namespaces (nil), and
	// CanReadSubject drops the rows from namespaces the caller can't open.
	var namespaces []string
	if namespace != "" {
		namespaces = []string{namespace}
	}

	// Native Helm releases are a synthetic kind discovery doesn't serve, so
	// the singular and plural route names are matched here.
	nativeHelm := issues.KindFilterIncludes([]string{rawKind}, "HelmRelease", "helmreleases") && group == issues.NativeHelmGroup && namespace != ""

	subjectCache, subjectDynamic, _ := provider.CacheIdentity()
	evidenceWithheld := map[string]bool{}
	var unchecked []issuesapi.UncheckedSource
	var related []issues.Issue
	var helmReleases []helm.HelmRelease
	helmStatus := ""
	if nativeHelm {
		kind = "HelmRelease"
		var helmUnchecked issuesapi.UncheckedSource
		var helmIncomplete bool
		related, helmReleases, helmUnchecked, helmIncomplete = s.nativeHelmIssuesForRequest(r, []string{namespace}, nil, name)
		if helmIncomplete {
			unchecked = append(unchecked, helmUnchecked)
			helmStatus = helmCorrelationStatus(helmUnchecked)
		}
	} else {
		related = issues.RelatedIssues(provider, issues.RelatedIssueOptions{
			OnUnchecked:          func(gaps []issuesapi.UncheckedSource) { unchecked = gaps },
			Namespaces:           namespaces,
			CanReadClusterScoped: s.issueClusterScopedAccess(r),
			CanReadRelated:       s.issueRelatedResourceAccess(r),
			CanReadSubject:       s.issueSubjectAccess(r),
			CanReadEvidence:      s.issueEvidenceAccess(r),
			OnEvidenceWithheld: func(i issues.Issue) {
				if issues.Concerns(i, group, kind, namespace, name) {
					evidenceWithheld[i.ID] = true
				}
			},
		}, group, kind, namespace, name)
	}
	read.kind = kind
	if resourceIssuesHandlesChanged(conn, subjectCache, subjectDynamic) {
		return read, errReadHandlesChanged
	}
	if related == nil {
		related = []issues.Issue{}
	}
	read.related, read.unchecked, read.evidenceWithheld = related, unchecked, evidenceWithheld
	read.nativeHelm, read.subjectCache, read.subjectDynamic = nativeHelm, subjectCache, subjectDynamic
	for _, id := range correlate {
		status, history, err := s.correlateResourceIssue(r, related, id, helmReleases)
		if err != nil {
			return read, err
		}
		if status == correlationStatusNotFound && helmStatus != "" {
			status = helmStatus
		}
		if read.correlationStatus == nil {
			read.correlationStatus, read.correlationHistory = map[string]string{}, map[string]issuesapi.HistoryCoverage{}
		}
		read.correlationStatus[id], read.correlationHistory[id] = status, history
	}
	return read, nil
}

// ResourceIssuesResponse is /api/issues/resource with ?coverage=1.
type ResourceIssuesResponse struct {
	// Recovery is positive, category-specific target evidence when recoveryFor
	// was requested. A missing observation does not mean the issue cleared.
	Recovery *issuesapi.RecoveryEvidence `json:"recovery,omitempty"`

	NodeCertificateReport *k8s.NodeCertificateReport     `json:"node_certificate_report,omitempty"`
	SchedulingReport      *k8s.CronJobSchedulingEvidence `json:"scheduling_report,omitempty"`
	ActiveChaos           *issuesapi.ClusterChaosContext `json:"active_chaos,omitempty"`
	Issues                []issues.Issue                 `json:"issues"`
	// Whether the issues engine reads the subject's kind: ok, syncing,
	// notWatched, or unknownKind (discovery doesn't serve the kind, as when a
	// link made on one cluster opens on another). Anything but ok makes an
	// empty list unknown, not none.
	Coverage   string                  `json:"coverage"`
	Withheld   *ResourceIssuesWithheld `json:"withheld,omitempty"`
	Visibility *k8s.VisibilitySummary  `json:"visibility,omitempty"`
	// Unchecked lists checks Radar couldn't make that it attributes to this
	// resource, such as a Kueue queue check that needs ClusterQueues the caller
	// can't read; with it, an empty list is not "none". Its absence is not a
	// completeness guarantee: read it with coverage, withheld and visibility.
	Unchecked []issuesapi.UncheckedSource `json:"unchecked_sources,omitempty"`
	// CorrelationStatus is set when ?correlate= named an issue that is not in
	// Issues: not_found when it resolved or is outside what the caller may
	// see, or, for a native Helm release whose storage couldn't be read,
	// user_forbidden or read_error. Absent when the issue was found.
	CorrelationStatus string `json:"correlation_status,omitempty"`
}

// ResourceIssuesWithheld counts what the caller's access kept out of the
// answer, without naming it.
type ResourceIssuesWithheld struct {
	// Issues about the subject the caller's access removed: a cluster-scoped
	// kind it can get but not list, or evidence it can't read.
	Issues int `json:"issues"`
}

const (
	resourceIssuesCoverageOK          = "ok"
	resourceIssuesCoverageSyncing     = "syncing"
	resourceIssuesCoverageNotWatched  = "notWatched"
	resourceIssuesCoverageUnknownKind = "unknownKind"
)

// clusterScopedSubjectIssuesWithheld counts the issues about a cluster-scoped
// subject that the composition left out because the caller can get it but not
// list its kind (the gate /api/issues applies). Without the count a NotReady
// Node would read as having none.
func (s *Server) clusterScopedSubjectIssuesWithheld(r *http.Request, provider issues.Provider, returned []issues.Issue, group, kind, namespace, name string) int {
	if namespace != "" || auth.UserFromContext(r.Context()) == nil {
		return 0
	}
	resolvedGroup, resource, clusterScoped, ok := k8s.BoundOrCurrent(r.Context()).Discovery().ResolveChangeGVR(kind, group)
	if !ok || !clusterScoped || s.issueClusterScopedAccess(r)(kind, resolvedGroup) {
		return 0
	}
	subjectKind := func(k, g string) bool {
		return strings.EqualFold(k, kind) && resourceid.NormalizeGroup(g) == resourceid.NormalizeGroup(resolvedGroup)
	}
	canReadEvidence := s.issueEvidenceAccess(r)
	// The get-authorized subject is counted, never returned; controller
	// inventories still use the caller's permissions.
	countSubjectEvidence := func(read issues.EvidenceRead) bool {
		if read.Group == resolvedGroup && read.Resource == resource && read.Namespace == "" && read.Verb == "list" {
			return true
		}
		return canReadEvidence(read)
	}
	all := issues.Compose(provider, issues.Filters{
		SkipPodTemplateContext: true,
		Kinds:                  []string{kind},
		Limit:                  issues.NoLimit,
		CanReadClusterScoped:   subjectKind,
		CanReadRelated:         s.issueRelatedResourceAccess(r),
		CanReadSubject:         s.issueSubjectAccess(r),
		CanReadEvidence:        countSubjectEvidence,
		Grouped:                true,
	})
	seen := make(map[string]bool, len(returned))
	for _, i := range returned {
		seen[i.ID] = true
	}
	n := 0
	for _, i := range all {
		if !seen[i.ID] && i.Name == name && i.Namespace == "" && subjectKind(i.Kind, i.Group) {
			n++
		}
	}
	return n
}

// resourceIssuesCoverage reports whether the issues engine has the subject's
// kind to read: a typed informer, or a dynamic one synced for its namespace.
func resourceIssuesCoverage(conn *k8s.Connection, kind, group, namespace string) string {
	cache := conn.ResourceCache()
	disc := conn.Discovery()
	if cache != nil {
		if g, resource, _, ok := disc.ResolveChangeGVR(kind, group); ok {
			if b, builtin := resourceid.BuiltinForKind(kind); builtin && b.Group == g {
				if synced, known := cache.InformerSynced(resource); known {
					switch {
					case !cache.KindCoversNamespace(resource, namespace):
						return resourceIssuesCoverageNotWatched
					case !synced:
						return resourceIssuesCoverageSyncing
					}
					return resourceIssuesCoverageOK
				}
			}
		}
	}
	dyn := conn.DynamicResourceCache()
	if disc == nil || dyn == nil {
		if cache.CustomResourcesPendingWith(dyn) {
			return resourceIssuesCoverageSyncing
		}
		return resourceIssuesCoverageNotWatched
	}
	gvr, ok := disc.GetGVRWithGroup(kind, group)
	if !ok {
		return resourceIssuesCoverageUnknownKind
	}
	if dyn.IsNamespaceSynced(gvr, namespace) {
		return resourceIssuesCoverageOK
	}
	// A watch in another namespace doesn't cover this one.
	if dyn.HasCoveringInformer(gvr, namespace) {
		return resourceIssuesCoverageSyncing
	}
	return resourceIssuesCoverageNotWatched
}

func parseSeverities(v string) ([]issues.Severity, error) {
	if v == "" {
		return nil, nil
	}
	parts := strings.Split(v, ",")
	out := make([]issues.Severity, 0, len(parts))
	for _, p := range parts {
		s := strings.ToLower(strings.TrimSpace(p))
		switch s {
		case "":
			continue
		case "critical":
			out = append(out, issues.SeverityCritical)
		case "warning":
			out = append(out, issues.SeverityWarning)
		default:
			return nil, fmt.Errorf("unknown severity %q (want: critical, warning)", p)
		}
	}
	return out, nil
}

func splitCSV(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// issueSubjectAccess is the drawer's gate for an issue's own namespaced
// resource: namespace access, plus a get for exact-gated namespaced kinds. It runs
// once per composed row, so the caller's namespaces are resolved once.
func (s *Server) issueSubjectAccess(r *http.Request) func(issues.Ref) bool {
	if auth.UserFromContext(r.Context()) == nil {
		return func(issues.Ref) bool { return true }
	}
	inNamespace := s.callerNamespaces(r)
	disc := k8s.BoundOrCurrent(r.Context()).Discovery()
	return func(ref issues.Ref) bool {
		if ref.Namespace == "" {
			return true // cluster-scoped rows are CanReadClusterScoped's
		}
		if !inNamespace(ref.Namespace) {
			return false
		}
		if ref.Group == "" {
			switch {
			case strings.EqualFold(ref.Kind, "Secret"):
				return s.canRead(r, "", "secrets", ref.Namespace, "get")
			case strings.EqualFold(ref.Kind, "LimitRange"):
				return s.canRead(r, "", "limitranges", ref.Namespace, "get")
			}
			return true
		}
		if ref.Group == sveltos.ConfigGroup && strings.EqualFold(ref.Kind, "Profile") {
			return s.canRead(r, sveltos.ConfigGroup, "profiles", ref.Namespace, "get")
		}
		// Custom resources the drawer opens only with the caller's own access
		// to the kind (a kagent RemoteMCPServer, a MetalLB BGPPeer) open their
		// issues only with it too.
		if gvr, ok := k8s.ExactAccessCRDResource(disc, ref.Kind, ref.Group); ok {
			return s.canRead(r, gvr.Group, gvr.Resource, ref.Namespace, "get")
		}
		return true
	}
}

// issueEvidenceAccess authorizes an inventory a finding was derived from at
// the granularity Radar reads it: a namespaced read needs namespace access
// (and an issues.ExactEvidenceRead its own check); a cluster-wide read needs
// the SAR.
func (s *Server) issueEvidenceAccess(r *http.Request) func(issues.EvidenceRead) bool {
	if auth.UserFromContext(r.Context()) == nil {
		return func(issues.EvidenceRead) bool { return true }
	}
	inNamespace := s.callerNamespaces(r)
	return func(read issues.EvidenceRead) bool {
		if read.Namespace == "" {
			return s.canRead(r, read.Group, read.Resource, "", read.Verb)
		}
		if !inNamespace(read.Namespace) {
			return false
		}
		if issues.ExactEvidenceRead(read) {
			return s.canRead(r, read.Group, read.Resource, read.Namespace, read.Verb)
		}
		return true
	}
}

// callerNamespaces reports whether the caller may read a namespace, resolving
// its namespaces on first use.
func (s *Server) callerNamespaces(r *http.Request) func(string) bool {
	var once sync.Once
	var allowed map[string]bool
	all := false
	return func(namespace string) bool {
		once.Do(func() {
			namespaces := s.getUserNamespaces(r, nil)
			if namespaces == nil {
				all = true
				return
			}
			allowed = make(map[string]bool, len(namespaces))
			for _, ns := range namespaces {
				allowed[ns] = true
			}
		})
		return all || allowed[namespace]
	}
}
