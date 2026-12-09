package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

// SveltosReadAuth supplies caller authorization checks and one per-request
// staged SAR budget for shared Sveltos readers reused by REST and MCP.
type SveltosReadAuth struct {
	CanReadDecision      func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CanReadExactDecision func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CachedDecision       func(group, resource, namespace, verb string) (allowed, ok bool)
	UserNamespacesStatus func(ctx context.Context) (namespaces []string, failed bool)
	Budget               *readscope.StagedBudget
}

func (s *Server) sveltosReadAuth(r *http.Request) SveltosReadAuth {
	user := auth.UserFromContext(r.Context())
	var cached func(group, resource, namespace, verb string) (bool, bool)
	if user != nil && s.permCache != nil {
		genStr := strconv.FormatUint(k8s.BoundOrCurrent(r.Context()).ClientGeneration(), 10)
		cached = func(group, resource, namespace, verb string) (bool, bool) {
			perms := k8s.PermissionCacheFor(r.Context(), s.permCache).Get(user.Username, user.Groups)
			if perms == nil {
				return false, false
			}
			allowed, hit, exp := s.accessReviews.CachedWithExpiry(perms, genStr, pkgauth.AccessReviewQuestion{
				Verb: verb, Group: group, Resource: resource, Namespace: namespace,
			})
			if hit {
				recordRequestAuthExpiry(r.Context(), exp)
			}
			return allowed, hit
		}
	}
	budget := requestAuthBudget(r.Context())
	if budget == nil {
		budget = readscope.NewStagedBudget(readscope.MaxAccessChecks)
	}
	return SveltosReadAuth{
		CanReadDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecision(r, group, resource, namespace, verb)
		},
		CanReadExactDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecisionModeBudgeted(r, group, resource, namespace, verb, false, false)
		},
		CachedDecision: cached,
		UserNamespacesStatus: func(_ context.Context) ([]string, bool) {
			return s.getUserNamespacesWithStatus(r, nil)
		},
		Budget: budget,
	}
}

func (a SveltosReadAuth) ensureBudget() *readscope.StagedBudget {
	if a.Budget != nil {
		return a.Budget
	}
	return readscope.NewStagedBudget(readscope.MaxAccessChecks)
}

func (a SveltosReadAuth) reportAccessChecker(ctx context.Context) k8s.ReportAccessChecker {
	if auth.UserFromContext(ctx) == nil && a.CanReadDecision == nil && a.CanReadExactDecision == nil {
		return k8s.ReportAccessChecker{Unauthenticated: true}
	}
	if auth.UserFromContext(ctx) == nil {
		return k8s.ReportAccessChecker{Unauthenticated: true}
	}
	return k8s.ReportAccessChecker{
		Budget: a.ensureBudget(),
		Cached: a.CachedDecision,
		Check: func(checkCtx context.Context, group, resource, namespace, verb string) (bool, bool) {
			return a.canReadExactDecision(checkCtx, group, resource, namespace, verb)
		},
	}
}

func (a SveltosReadAuth) canReadDecision(ctx context.Context, group, resource, namespace, verb string) (bool, bool) {
	if a.CanReadDecision == nil {
		return true, true
	}
	return a.CanReadDecision(ctx, group, resource, namespace, verb)
}

func (a SveltosReadAuth) canReadExactDecision(ctx context.Context, group, resource, namespace, verb string) (bool, bool) {
	if a.CanReadExactDecision != nil {
		return a.CanReadExactDecision(ctx, group, resource, namespace, verb)
	}
	if a.CanReadDecision == nil {
		return true, true
	}
	return false, false
}

func (a SveltosReadAuth) clusterFirstCanRead(ctx context.Context, group, resource, verb string, stage readscope.AccessStage, namespaces []string) (allowed, denied, unchecked []string) {
	var cached func(string) (bool, bool)
	if a.CachedDecision != nil {
		cached = func(ns string) (bool, bool) {
			return a.CachedDecision(group, resource, ns, verb)
		}
	}
	allowed, denied, unchecked = readscope.ClusterFirstNamespaceAccessWith(ctx, namespaces, a.ensureBudget().StageConsumer(stage), cached, func(ns string) (bool, bool) {
		return a.canReadExactDecision(ctx, group, resource, ns, verb)
	})
	if len(unchecked) > 0 {
		markRequestAuthNonReusable(ctx)
	}
	return allowed, denied, unchecked
}

func (a SveltosReadAuth) userNamespacesStatus(ctx context.Context) ([]string, bool) {
	if a.UserNamespacesStatus == nil {
		return nil, false
	}
	return a.UserNamespacesStatus(ctx)
}

func (a SveltosReadAuth) namespaceSelection(ctx context.Context, conn *k8s.Connection, cache *k8s.ResourceCache, requested []string) (readscope.Selection, readreason.Code) {
	ceiling, failed := a.userNamespacesStatus(ctx)
	var pin *string
	if k8s.ForceNamespaceScope {
		target := conn.NamespaceScopeTarget()
		pin = &target
	}
	var missing []string
	if !failed && ceiling == nil && requested != nil {
		missing = cache.KnownMissingNamespaces(requested)
	}
	return readscope.ResolveNamespaces(requested, readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}, pin, missing)
}

// CapCoverage returns a copy of cov whose NameSet/KindSet/ObjectSet listings
// are capped at limit (for example resourceapi.MCPSetLimit).
func CapCoverage(cov *resourceapi.Coverage, limit int) *resourceapi.Coverage {
	if cov == nil {
		return nil
	}
	out := *cov
	out.Scope.Namespaces = out.Scope.Namespaces.Capped(limit)
	if out.Read != nil {
		r := *out.Read
		r.Namespaces = r.Namespaces.Capped(limit)
		out.Read = &r
	}
	if len(out.Gaps) > 0 {
		out.Gaps = make([]resourceapi.Gap, len(cov.Gaps))
		for i, g := range cov.Gaps {
			g.Namespaces = g.Namespaces.Capped(limit)
			g.Kinds = g.Kinds.Capped(limit)
			g.Objects = g.Objects.Capped(limit)
			out.Gaps[i] = g
		}
	}
	return &out
}

// sveltosDeliveryEvidenceOptions customizes loadSveltosDeliveryEvidence for
// surfaces that already loaded registrations or need extra namespaces beyond
// the base DeliveryEvidencePlan.
type sveltosDeliveryEvidenceOptions struct {
	SkipSummaries                 bool
	SkipSveltosClusters           bool
	SkipCAPIClusters              bool
	SkipReports                   bool
	ReadAllSveltosClusters        bool
	ExtraSveltosClusterNamespaces []string
	ReadAllCAPIClusters           bool
	ExtraCAPIClusterNamespaces    []string
	ExtraReportNamespaces         []string
}

type sveltosDeliveryEvidence struct {
	Summaries       sveltosKindRead
	SveltosClusters sveltosKindRead
	CAPIClusters    sveltosKindRead
	Reports         sveltosKindRead
	ReadSveltos     bool
	ReadCAPI        bool
	ReadReports     bool
	Changed         bool
}

// loadSveltosDeliveryEvidence is the single adapter that loads the secondary
// Kubernetes objects planned by pkg/sveltos.PlanDeliveryEvidence or
// PlanDeliveryEvidenceForCluster under the caller's authorization.
func loadSveltosDeliveryEvidence(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	plan sveltos.DeliveryEvidencePlan,
	opts sveltosDeliveryEvidenceOptions,
) sveltosDeliveryEvidence {
	var out sveltosDeliveryEvidence
	readSum := !opts.SkipSummaries && (plan.SummaryAllNamespaces || len(plan.SummaryNamespaces) > 0 || len(plan.ImplicitSummaryNamespaces) > 0)

	var scNS []string
	if !opts.SkipSveltosClusters {
		if opts.ReadAllSveltosClusters {
			out.ReadSveltos = true
		} else {
			scNS = mergeSortedStrings(plan.SveltosClusterNamespaces, opts.ExtraSveltosClusterNamespaces)
			out.ReadSveltos = len(scNS) > 0
		}
	}

	var capiNS []string
	if !opts.SkipCAPIClusters {
		if opts.ReadAllCAPIClusters {
			out.ReadCAPI = true
		} else {
			capiNS = mergeSortedStrings(plan.CAPIClusterNamespaces, opts.ExtraCAPIClusterNamespaces)
			out.ReadCAPI = len(capiNS) > 0
		}
	}

	reportNS := mergeSortedStrings(plan.DryRunReportNamespaces, opts.ExtraReportNamespaces)
	out.ReadReports = !opts.SkipReports && len(reportNS) > 0

	// Phase 1: ClusterSummaries before registrations and report text so
	// delivery counts and status get priority in the shared SAR budget.
	if readSum {
		if plan.SummaryAllNamespaces {
			out.Summaries = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, nil)
		} else {
			if len(plan.SummaryNamespaces) > 0 {
				out.Summaries = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, plan.SummaryNamespaces)
			}
			if !out.Summaries.Changed && len(plan.ImplicitSummaryNamespaces) > 0 {
				imp := readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, plan.ImplicitSummaryNamespaces)
				if imp.Changed {
					out.Summaries.Changed = true
				} else if len(plan.SummaryNamespaces) == 0 {
					out.Summaries = imp
				} else {
					out.Summaries = mergeSveltosKindReads(out.Summaries, imp)
				}
			}
		}
	}
	// Phase 2: Cluster registrations (SveltosCluster + CAPI Cluster) before
	// exact ClusterReport checks.
	if out.ReadSveltos || out.ReadCAPI {
		var regWG sync.WaitGroup
		if out.ReadSveltos {
			regWG.Go(func() {
				if opts.ReadAllSveltosClusters || len(opts.ExtraSveltosClusterNamespaces) > 0 {
					out.SveltosClusters = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
				} else {
					out.SveltosClusters = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
				}
			})
		}
		if out.ReadCAPI {
			regWG.Go(func() {
				if opts.ReadAllCAPIClusters || len(opts.ExtraCAPIClusterNamespaces) > 0 {
					out.CAPIClusters = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
				} else {
					out.CAPIClusters = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
				}
			})
		}
		regWG.Wait()
	}
	// Phase 3: Exact ClusterReport checks run only after summaries and
	// registrations have had their allowance.
	if out.ReadReports {
		if len(opts.ExtraReportNamespaces) > 0 {
			out.Reports = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, reportNS)
		} else {
			out.Reports = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, reportNS)
		}
	}

	if out.Summaries.Changed || out.SveltosClusters.Changed || out.CAPIClusters.Changed || out.Reports.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		out.Changed = true
	}
	return out
}

// ReadSveltosProfilesDelivery evaluates delivery overviews for already-authorized
// ClusterProfile or Profile objects using the same DeliveryEvidencePlan and
// pkg/sveltos.BuildOverview path as GET /api/sveltos/overview.
func ReadSveltosProfilesDelivery(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	kindPlural string,
	profiles []*unstructured.Unstructured,
	requested []string,
	setLimit int,
	redact func(string) string,
) (overview sveltos.Overview, summariesCoverage *resourceapi.Coverage, changed bool) {
	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, nil, true
	}
	plan := sveltos.PlanDeliveryEvidenceForScope(profiles, requested, baseVis.CallerAllowed())
	ev := loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
	if ev.Changed {
		return sveltos.Overview{}, nil, true
	}

	sumCov := CapCoverage(ev.Summaries.Coverage, setLimit)
	coverage := map[string]*resourceapi.Coverage{}
	if sumCov != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumCov
	}
	if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(ev.SveltosClusters.Coverage, setLimit)
	}
	if ev.ReadCAPI && ev.CAPIClusters.Coverage != nil && ev.CAPIClusters.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(ev.CAPIClusters.Coverage, setLimit)
	}
	if ev.ReadReports && ev.Reports.Coverage != nil && ev.Reports.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterReports.Key] = CapCoverage(ev.Reports.Coverage, setLimit)
	}
	installed := false
	if inst := sveltosInstalled(conn.Discovery()); inst != nil {
		installed = *inst
	}

	var displayAllowed func(string) bool
	if requested != nil {
		displayAllowed = targetVis.Allowed
	}
	in := sveltos.OverviewInput{
		Context:                    conn.ContextName(),
		Installed:                  installed,
		Summaries:                  ev.Summaries.Items,
		Reports:                    ev.Reports.Items,
		SveltosClusters:            ev.SveltosClusters.Items,
		CAPIClusters:               ev.CAPIClusters.Items,
		SummariesRead:              ev.Summaries.ScopeRead,
		RolloutSveltosClustersRead: ev.SveltosClusters.ScopeRead,
		RolloutCAPIClustersRead:    ev.CAPIClusters.ScopeRead,
		TargetNamespaceAllowed:     baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:    displayAllowed,
		IncludeProfiles:            true,
		Coverage:                   coverage,
		ByteBudget:                 0,
		Redact:                     redact,
	}
	if kindPlural == "profiles" {
		in.Profiles = profiles
	} else {
		in.ClusterProfiles = profiles
	}
	ov, _ := sveltos.BuildOverview(in)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, nil, true
	}
	return ov, sumCov, false
}

// SveltosProfileDetailOptions configures optional evidence, targeting
// explanations, and namespace scope for ReadSveltosProfileDetailWithOptions.
type SveltosProfileDetailOptions struct {
	RequestedNamespaces      []string
	IncludeEvidence          bool
	IncludePlanOverview      bool
	IncludeExplainCandidates bool
	ExplainTargets           []sveltos.TargetKey
	AutoExplainZeroTargets   bool
	Cursor                   string
	CleanupCursor            string
	RemovalPreviewsCursor    string
	CleanupLimit             int
	RemovalPreviewsLimit     int
	AuthDigest               string
	FilterHash               string
	Query                    string
	StateFilter              sveltos.TargetState
	ExpectedSatisfied        bool
}

// ReadSveltosProfileDetailWithOptions evaluates single-profile delivery detail
// with optional applied/plan evidence and plan-overview reads.
func ReadSveltosProfileDetailWithOptions(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	profile *unstructured.Unstructured,
	rels *topology.Relationships,
	selectedTarget *sveltos.TargetKey,
	limit int,
	setLimit int,
	redact func(string) string,
	opts SveltosProfileDetailOptions,
) (detail sveltos.ProfileDetail, changed bool, err error) {
	if profile == nil {
		return sveltos.ProfileDetail{}, false, nil
	}
	explainCandidatesOnly := opts.IncludeExplainCandidates &&
		!opts.IncludeEvidence &&
		!opts.IncludePlanOverview &&
		len(opts.ExplainTargets) == 0 &&
		!opts.AutoExplainZeroTargets &&
		selectedTarget == nil &&
		opts.StateFilter == "" &&
		opts.Cursor == ""

	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, opts.RequestedNamespaces)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}

	var sumRequested []string
	var dryRun, readReports, readConfigs bool
	var evidenceNS []string
	var explainTargets []sveltos.TargetKey
	var autoExplain, explainSameScope bool
	var explainSCNS, explainCAPINS []string
	var extraSCNS, extraCAPINS []string
	var plan sveltos.DeliveryEvidencePlan
	readSCAll := false
	readCAPIAll := false

	if !explainCandidatesOnly {
		if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
			sumRequested = []string{profile.GetNamespace()}
		} else {
			sumRequested = opts.RequestedNamespaces
			if sumRequested != nil && selectedTarget != nil && selectedTarget.Namespace != "" &&
				baseVis.Allowed(selectedTarget.Namespace) &&
				!slices.Contains(sumRequested, selectedTarget.Namespace) {
				sumRequested = append(slices.Clone(sumRequested), selectedTarget.Namespace)
			}
		}

		plan = sveltos.PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{profile}, sumRequested, baseVis.CallerAllowed())

		syncMode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode")
		dryRun = syncMode == "DryRun"
		evidenceNS = sveltosProfileEvidenceNamespaces(profile, selectedTarget, opts.RequestedNamespaces, baseVis.Allowed, opts.IncludeEvidence, opts.IncludePlanOverview)
		readReports = dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && len(evidenceNS) > 0
		readConfigs = !dryRun && opts.IncludeEvidence && len(evidenceNS) > 0

		explainTargets = opts.ExplainTargets
		matchingRaw, _, _ := unstructured.NestedSlice(profile.Object, "status", "matchingClusters")
		visibleMatches := 0
		for _, raw := range matchingRaw {
			if m, ok := raw.(map[string]any); ok {
				if ns, _ := m["namespace"].(string); baseVis.Allowed(ns) {
					visibleMatches++
				}
			}
		}
		autoExplain = opts.AutoExplainZeroTargets && len(explainTargets) == 0 && visibleMatches == 0

		explainSCNS, explainCAPINS, explainSameScope = sveltosExplainRegistrationNamespaces(profile, explainTargets, baseVis.Allowed)

		if autoExplain {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				extraSCNS = []string{profile.GetNamespace()}
				extraCAPINS = []string{profile.GetNamespace()}
			} else if opts.RequestedNamespaces != nil {
				extraSCNS = opts.RequestedNamespaces
				extraCAPINS = opts.RequestedNamespaces
			} else {
				readSCAll = true
				readCAPIAll = true
			}
			explainSameScope = true
		} else {
			extraSCNS = explainSCNS
			extraCAPINS = explainCAPINS
		}
	}
	if opts.IncludeExplainCandidates {
		if opts.RequestedNamespaces != nil {
			if !readSCAll {
				extraSCNS = mergeSortedStrings(extraSCNS, opts.RequestedNamespaces)
			}
			if !readCAPIAll {
				extraCAPINS = mergeSortedStrings(extraCAPINS, opts.RequestedNamespaces)
			}
		} else {
			readSCAll = true
			readCAPIAll = true
			extraSCNS = nil
			extraCAPINS = nil
		}
	}

	readSets := explainSameScope && profileHasSetRefs(profile)
	readSiblings := explainSameScope

	var ev sveltosDeliveryEvidence
	var cfgRead, setsRead, siblingRead sveltosKindRead
	var wg sync.WaitGroup
	// Run summaries, rollout registrations, sets, and sibling profiles before
	// optional applied configurations and dry-run reports so evidence SARs cannot
	// starve higher-priority delivery and rollout reads.
	wg.Go(func() {
		ev = loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{
			SkipSummaries:                 explainCandidatesOnly,
			SkipReports:                   true,
			ReadAllSveltosClusters:        readSCAll,
			ExtraSveltosClusterNamespaces: extraSCNS,
			ReadAllCAPIClusters:           readCAPIAll,
			ExtraCAPIClusterNamespaces:    extraCAPINS,
		})
	})
	if readSets {
		wg.Go(func() {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSets, []string{profile.GetNamespace()})
			} else {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSets, nil)
			}
		})
	}
	if readSiblings {
		wg.Go(func() {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, []string{profile.GetNamespace()})
			} else {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
			}
		})
	}
	wg.Wait()

	if ev.Changed || setsRead.Changed || siblingRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}

	if readConfigs {
		cfgRead = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, evidenceNS)
		if cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ProfileDetail{}, true, nil
		}
	}

	// Load DryRun ClusterReports after higher-priority reads, merging any
	// unmatched removal-preview namespaces discovered in summaries into one batch.
	var reportNS []string
	if !explainCandidatesOnly {
		if readReports {
			reportNS = mergeSortedStrings(plan.DryRunReportNamespaces, evidenceNS)
		} else {
			reportNS = plan.DryRunReportNamespaces
		}
		if dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && profile.GetDeletionTimestamp() == nil {
			extraRemovalNS := sveltosDryRunRemovalReportNamespaces(profile, ev.Summaries.Items, reportNS, sumRequested, selectedTarget, opts.IncludePlanOverview, baseVis.Allowed)
			if len(extraRemovalNS) > 0 {
				reportNS = mergeSortedStrings(reportNS, extraRemovalNS)
				readReports = true
			}
		}
	}
	var repRead sveltosKindRead
	if len(reportNS) > 0 {
		repRead = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, reportNS)
		if repRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ProfileDetail{}, true, nil
		}
		ev.Reports = repRead
		ev.ReadReports = true
	}

	var reportsFullRead sveltos.ScopeRead
	var reportsExactChecked func(string) bool
	var planOptionsForReport func(*unstructured.Unstructured) sveltos.ReadPlanOptions
	if ev.ReadReports && len(repRead.Items) > 0 {
		// Reuse SveltosReportProjector so derived ProfileDetail plans and raw
		// REST/MCP report projections always apply the same D1 owner decision.
		reportProjector := k8s.NewSveltosReportProjectorWithPolicy(conn, "list", readAuth.reportAccessChecker(ctx))
		if repRead.ReportAccess != nil {
			reportProjector.SeedAccess(*repRead.ReportAccess)
		}
		planOptionsForReport = func(report *unstructured.Unstructured) sveltos.ReadPlanOptions {
			_, planOpts, decision := reportProjector.ProjectWithPlanOptions(ctx, report)
			if !decision.Allowed() {
				return sveltos.ReadPlanOptions{
					Detail:          sveltos.PlanDetailStructure,
					StructureReason: sveltos.PlanStructureAccessCheckIncomplete,
				}
			}
			return planOpts
		}
	}
	if repRead.ReportAccess != nil {
		access := *repRead.ReportAccess
		if access.ClusterWideFull {
			reportsFullRead = sveltos.ScopeRead{
				Complete: true,
				Covers:   func(ns string) bool { return ns != "" },
			}
		} else {
			fullSet := make(map[string]bool, len(access.FullRedacted))
			for _, ns := range access.FullRedacted {
				fullSet[ns] = true
			}
			reportsFullRead = sveltos.ScopeRead{
				Covers: func(ns string) bool { return fullSet[ns] },
			}
		}
		if access.ClusterWideExactUnchecked || len(access.StructureOnly) > 0 {
			structureSet := make(map[string]bool, len(access.StructureOnly))
			for _, ns := range access.StructureOnly {
				structureSet[ns] = true
			}
			reportsExactChecked = func(ns string) bool {
				return !access.ClusterWideExactUnchecked && !structureSet[ns]
			}
		}
	}

	sumRead := ev.Summaries
	scRead := ev.SveltosClusters
	capiRead := ev.CAPIClusters

	if autoExplain {
		explainTargets = selectAutoExplainTargets(scRead.Items, capiRead.Items, sveltos.MaxExplainTargets)
	}

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
	}
	if (len(explainSCNS) > 0 || autoExplain || opts.IncludeExplainCandidates) && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	} else if ev.ReadSveltos && scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	}
	if len(explainCAPINS) > 0 && capiRead.Coverage != nil {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, setLimit)
	} else if (ev.ReadCAPI || autoExplain || opts.IncludeExplainCandidates) && capiRead.Coverage != nil && (capiRead.Coverage.Status != resourceapi.CoverageComplete || (opts.IncludeExplainCandidates && len(capiRead.Items) > 0)) {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, setLimit)
	}
	if readSets && setsRead.Coverage != nil {
		key := sveltosKindClusterSets.Key
		if profile.GetKind() == "Profile" {
			key = sveltosKindSets.Key
		}
		coverage[key] = CapCoverage(setsRead.Coverage, setLimit)
	}
	if readSiblings && siblingRead.Coverage != nil && siblingRead.Coverage.Status != resourceapi.CoverageComplete {
		key := sveltosKindClusterProfiles.Key
		if profile.GetKind() == "Profile" {
			key = sveltosKindProfiles.Key
		}
		coverage[key] = CapCoverage(siblingRead.Coverage, setLimit)
	}
	if readConfigs && cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = CapCoverage(cfgRead.Coverage, setLimit)
	}
	if readReports && repRead.Coverage != nil {
		coverage[sveltosKindClusterReports.Key] = CapCoverage(repRead.Coverage, setLimit)
	} else if ev.ReadReports && repRead.Coverage != nil && repRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterReports.Key] = CapCoverage(repRead.Coverage, setLimit)
	}

	// Keep displayTargetAllowed strictly bound to the requested list scope;
	// BuildProfileDetail resolves SelectedTarget independently so opening one
	// target never widens ordinary rows, counts, planOverview, or cursor order.
	var displayTargetAllowed func(string) bool
	if opts.RequestedNamespaces != nil {
		displayTargetAllowed = targetVis.Allowed
	}

	d, err := buildSveltosProfileDetail(sveltos.ProfileDetailInput{
		Context:                    conn.ContextName(),
		ExpectedSatisfied:          opts.ExpectedSatisfied,
		Profile:                    profile,
		Summaries:                  sumRead.Items,
		SummariesRead:              sumRead.ScopeRead,
		SveltosClusters:            scRead.Items,
		CAPIClusters:               capiRead.Items,
		RolloutSveltosClustersRead: scRead.ScopeRead,
		RolloutCAPIClustersRead:    capiRead.ScopeRead,
		TargetNamespaceAllowed:     baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:    displayTargetAllowed,
		Relationships:              rels,
		SelectedTarget:             selectedTarget,
		Cursor:                     opts.Cursor,
		CleanupCursor:              opts.CleanupCursor,
		RemovalPreviewsCursor:      opts.RemovalPreviewsCursor,
		AuthDigest:                 sveltosAuthDigest(opts.AuthDigest, conn, coverage),
		FilterHash:                 opts.FilterHash,
		Limit:                      limit,
		CleanupLimit:               opts.CleanupLimit,
		RemovalPreviewsLimit:       opts.RemovalPreviewsLimit,
		Query:                      opts.Query,
		StateFilter:                opts.StateFilter,
		IncludeEvidence:            opts.IncludeEvidence,
		IncludePlanOverview:        opts.IncludePlanOverview,
		Configurations:             cfgRead.Items,
		ConfigurationsRead:         cfgRead.ScopeRead,
		Reports:                    repRead.Items,
		ReportsRead:                repRead.ScopeRead,
		ReportsFullRead:            reportsFullRead,
		ReportsExactChecked:        reportsExactChecked,
		PlanOptionsForReport:       planOptionsForReport,
		ExplainTargets:             explainTargets,
		IncludeExplainCandidates:   opts.IncludeExplainCandidates,
		ExplainCandidatesOnly:      explainCandidatesOnly,
		Sets:                       setsRead.Items,
		SetsRead:                   setsRead.ScopeRead,
		SiblingProfiles:            siblingRead.Items,
		SiblingProfilesRead:        siblingRead.ScopeRead,
		Coverage:                   coverage,
		ByteBudget:                 sveltosProfileDetailByteBudget,
		Redact:                     redact,
		PlanRedact:                 aicontext.RedactSecrets,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}
	if err != nil {
		return sveltos.ProfileDetail{}, false, err
	}
	return d, false, nil
}

// ReadSveltosClustersRollup evaluates per-cluster delivery rollups for
// already-authorized SveltosCluster registrations using the same profile and
// summary readers and pkg/sveltos.BuildClusterRows path as GET /api/sveltos/overview?include=registrations.
func ReadSveltosClustersRollup(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	clusters []*unstructured.Unstructured,
	requested []string,
	setLimit int,
	redact func(string) string,
) (rows []sveltos.RegistrationOverview, relatedCoverage map[string]*resourceapi.Coverage, changed bool) {
	var cpRead, pRead sveltosKindRead
	var wg sync.WaitGroup
	wg.Go(func() {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
	})
	wg.Go(func() {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
	})
	wg.Wait()

	if cpRead.Changed || pRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}

	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}

	allProfs := make([]*unstructured.Unstructured, 0, len(cpRead.Items)+len(pRead.Items))
	allProfs = append(allProfs, cpRead.Items...)
	allProfs = append(allProfs, pRead.Items...)
	plan := sveltos.PlanDeliveryEvidenceForScope(allProfs, requested, baseVis.CallerAllowed())
	ev := loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
	if ev.Changed {
		return nil, nil, true
	}

	relatedCoverage = map[string]*resourceapi.Coverage{}
	if cpRead.Coverage != nil {
		relatedCoverage[sveltosKindClusterProfiles.Key] = CapCoverage(cpRead.Coverage, setLimit)
	}
	if pRead.Coverage != nil {
		relatedCoverage[sveltosKindProfiles.Key] = CapCoverage(pRead.Coverage, setLimit)
	}
	if ev.Summaries.Coverage != nil {
		relatedCoverage[sveltosKindClusterSummaries.Key] = CapCoverage(ev.Summaries.Coverage, setLimit)
	}
	if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
		relatedCoverage[sveltosKindSveltosClusters.Key] = CapCoverage(ev.SveltosClusters.Coverage, setLimit)
	}
	if ev.ReadCAPI && ev.CAPIClusters.Coverage != nil && ev.CAPIClusters.Coverage.Status != resourceapi.CoverageComplete {
		relatedCoverage[sveltosKindCAPIClusters.Key] = CapCoverage(ev.CAPIClusters.Coverage, setLimit)
	}
	if ev.ReadReports && ev.Reports.Coverage != nil && ev.Reports.Coverage.Status != resourceapi.CoverageComplete {
		relatedCoverage[sveltosKindClusterReports.Key] = CapCoverage(ev.Reports.Coverage, setLimit)
	}

	var sveltosClusters, capiClusters []*unstructured.Unstructured
	for _, c := range clusters {
		if c == nil {
			continue
		}
		if resourceid.GroupFromAPIVersion(c.GetAPIVersion()) == sveltos.CAPIGroup && c.GetKind() == "Cluster" {
			capiClusters = append(capiClusters, c)
		} else {
			sveltosClusters = append(sveltosClusters, c)
		}
	}
	var rolloutRegs []*unstructured.Unstructured
	hasRolloutRegs := false
	if ev.ReadSveltos || ev.ReadCAPI {
		hasRolloutRegs = true
		rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(ev.CAPIClusters.Items))
		rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
		rolloutRegs = append(rolloutRegs, ev.CAPIClusters.Items...)
	}

	var rollupDisplayAllowed func(string) bool
	if requested != nil {
		rollupDisplayAllowed = targetVis.Allowed
	}
	ov, _ := sveltos.BuildOverview(sveltos.OverviewInput{
		Context:                      conn.ContextName(),
		ClusterProfiles:              cpRead.Items,
		Profiles:                     pRead.Items,
		Summaries:                    ev.Summaries.Items,
		Reports:                      ev.Reports.Items,
		SveltosClusters:              sveltosClusters,
		CAPIClusters:                 capiClusters,
		RolloutRegistrations:         rolloutRegs,
		HasRolloutRegistrations:      hasRolloutRegs,
		ClusterProfilesRead:          cpRead.ScopeRead,
		ProfilesRead:                 pRead.ScopeRead,
		SummariesRead:                ev.Summaries.ScopeRead,
		RolloutSveltosClustersRead:   ev.SveltosClusters.ScopeRead,
		RolloutCAPIClustersRead:      ev.CAPIClusters.ScopeRead,
		TargetNamespaceAllowed:       baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:      rollupDisplayAllowed,
		RegistrationNamespaceAllowed: targetVis.CallerAllowed(),
		IncludeRegistrations:         true,
		ByteBudget:                   0,
		Redact:                       redact,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}
	return ov.Registrations, relatedCoverage, false
}

// SveltosClusterRegistrationRead carries the registration object read result
// (if readable) or its absence classification and coverage gap for
// ReadSveltosClusterDetailWithOptions.
type SveltosClusterRegistrationRead struct {
	Object      *unstructured.Unstructured
	State       sveltos.RegistrationState
	CoverageKey string
	Coverage    *resourceapi.Coverage
}

// SveltosClusterDetailOptions configures optional applied-object and
// non-targeting profile explanation reads for ReadSveltosClusterDetailWithOptions.
type SveltosClusterDetailOptions struct {
	IncludeApplied               bool
	IncludeNonTargeting          bool
	IncludeTargetingExplanations bool
	TargetingDisagreementsLimit  int
	NonTargetingOffset           int
	NonTargetingLimit            int
	NonTargetingQuery            string
}

func selectAutoExplainTargets(sveltosClusters, capiClusters []*unstructured.Unstructured, maxCount int) []sveltos.TargetKey {
	if maxCount <= 0 {
		return nil
	}
	var keys []sveltos.TargetKey
	seen := make(map[sveltos.TargetKey]bool)
	add := func(items []*unstructured.Unstructured, group, kind string) {
		for _, u := range items {
			if u == nil || u.GetNamespace() == "" || u.GetName() == "" {
				continue
			}
			k := sveltos.TargetKey{Group: group, Kind: kind, Namespace: u.GetNamespace(), Name: u.GetName()}
			if seen[k] {
				continue
			}
			seen[k] = true
			keys = append(keys, k)
		}
	}
	add(sveltosClusters, sveltos.ClusterGroup, "SveltosCluster")
	add(capiClusters, sveltos.CAPIGroup, "Cluster")
	slices.SortFunc(keys, func(a, b sveltos.TargetKey) int {
		if a.Namespace != b.Namespace {
			if a.Namespace < b.Namespace {
				return -1
			}
			return 1
		}
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.Kind < b.Kind {
			return -1
		}
		if a.Kind > b.Kind {
			return 1
		}
		return 0
	})
	if len(keys) > maxCount {
		keys = keys[:maxCount]
	}
	return keys
}

// ReadSveltosClusterDetailWithOptions evaluates single-cluster targeting
// profiles, registration connection verdict, and optional applied objects.
func ReadSveltosClusterDetailWithOptions(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
	registration SveltosClusterRegistrationRead,
	setLimit int,
	redact func(string) string,
	opts SveltosClusterDetailOptions,
) (detail sveltos.ClusterDetail, changed bool, err error) {
	nsScope := []string{target.Namespace}
	var cpRead, pRead sveltosKindRead
	var cfgRead sveltosClusterConfigRead
	var wg sync.WaitGroup
	wg.Go(func() {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
	})
	wg.Go(func() {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, nsScope)
	})
	if opts.IncludeApplied {
		wg.Go(func() {
			cfgRead = readSveltosClusterConfiguration(ctx, readAuth, conn, started, startedDynamic, target)
		})
	}
	wg.Wait()

	if cpRead.Changed || pRead.Changed || cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}

	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}

	allProfs := make([]*unstructured.Unstructured, 0, len(cpRead.Items)+len(pRead.Items))
	allProfs = append(allProfs, cpRead.Items...)
	allProfs = append(allProfs, pRead.Items...)
	plan := sveltos.PlanDeliveryEvidenceForClusterScope(target, allProfs, baseVis.CallerAllowed())

	var ev sveltosDeliveryEvidence
	var setsRead, clusterSetsRead sveltosKindRead
	needClusterSets := (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && profilesHaveSetRefs(cpRead.Items)
	needSets := (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && profilesHaveSetRefs(pRead.Items)
	var phase2 sync.WaitGroup
	phase2.Go(func() {
		ev = loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{
			SkipReports: true,
		})
	})
	if needClusterSets {
		phase2.Go(func() {
			clusterSetsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSets, nil)
		})
	}
	if needSets {
		phase2.Go(func() {
			setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSets, nsScope)
		})
	}
	phase2.Wait()
	if ev.Changed || clusterSetsRead.Changed || setsRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}
	if len(plan.DryRunReportNamespaces) > 0 {
		ev.Reports = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, plan.DryRunReportNamespaces)
		ev.ReadReports = true
		if ev.Reports.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ClusterDetail{}, true, nil
		}
	}
	sumRead := ev.Summaries
	repRead := ev.Reports
	needReports := ev.ReadReports

	// Apply the exact same per-kind registration policy as profile detail / overview
	// for both the destination target and any active wave-holder namespaces,
	// while preserving the registration header object policy.
	explainRegUnreadable := false
	hasRolloutReg := false
	rolloutReg := registration.Object
	rolloutSCScope := ev.SveltosClusters.ScopeRead
	rolloutCAPIScope := ev.CAPIClusters.ScopeRead
	var perKindRegCovKey string
	var perKindRegCov *resourceapi.Coverage

	targetIsCAPI := target.Group == sveltos.CAPIGroup && target.Kind == "Cluster"
	targetCheckedInWave := (targetIsCAPI && ev.ReadCAPI) || (!targetIsCAPI && ev.ReadSveltos)
	if targetCheckedInWave {
		hasRolloutReg = true
		targetScope := rolloutSCScope
		if targetIsCAPI {
			targetScope = rolloutCAPIScope
		}
		if targetScope.Covers == nil || !targetScope.Covers(target.Namespace) {
			rolloutReg = nil
			explainRegUnreadable = true
		}
	} else if (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && auth.UserFromContext(ctx) != nil {
		regSpec := sveltosKindSveltosClusters
		if targetIsCAPI {
			regSpec = sveltosKindCAPIClusters
		}
		_, _, _, earlyCov, authChanged := authorizeSveltosPerKindNamespacedList(
			ctx, readAuth, conn, started, startedDynamic, regSpec, nsScope,
		)
		if authChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ClusterDetail{}, true, nil
		}
		if earlyCov != nil {
			hasRolloutReg = true
			rolloutReg = nil
			explainRegUnreadable = true
			perKindRegCovKey = regSpec.Key
			perKindRegCov = earlyCov
		}
	}

	coverage := map[string]*resourceapi.Coverage{}
	if registration.CoverageKey != "" && registration.Coverage != nil {
		coverage[registration.CoverageKey] = CapCoverage(registration.Coverage, setLimit)
	}
	if ev.ReadSveltos && ev.SveltosClusters.Coverage != nil && ev.SveltosClusters.Coverage.Status != resourceapi.CoverageComplete {
		if coverage[sveltosKindSveltosClusters.Key] == nil {
			coverage[sveltosKindSveltosClusters.Key] = CapCoverage(ev.SveltosClusters.Coverage, setLimit)
		}
	}
	if ev.ReadCAPI && ev.CAPIClusters.Coverage != nil && ev.CAPIClusters.Coverage.Status != resourceapi.CoverageComplete {
		if coverage[sveltosKindCAPIClusters.Key] == nil {
			coverage[sveltosKindCAPIClusters.Key] = CapCoverage(ev.CAPIClusters.Coverage, setLimit)
		}
	}
	if perKindRegCovKey != "" && perKindRegCov != nil {
		coverage[perKindRegCovKey] = CapCoverage(perKindRegCov, setLimit)
	}
	if cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = CapCoverage(cpRead.Coverage, setLimit)
	}
	if pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = CapCoverage(pRead.Coverage, setLimit)
	}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
	}
	if opts.IncludeApplied && cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = CapCoverage(cfgRead.Coverage, setLimit)
	}
	if needClusterSets && clusterSetsRead.Coverage != nil {
		coverage[sveltosKindClusterSets.Key] = CapCoverage(clusterSetsRead.Coverage, setLimit)
	}
	if needSets && setsRead.Coverage != nil {
		coverage[sveltosKindSets.Key] = CapCoverage(setsRead.Coverage, setLimit)
	}
	if needReports && repRead.Coverage != nil && repRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterReports.Key] = CapCoverage(repRead.Coverage, setLimit)
	}

	var rolloutRegs []*unstructured.Unstructured
	if ev.ReadSveltos || ev.ReadCAPI {
		rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(ev.CAPIClusters.Items))
		rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
		rolloutRegs = append(rolloutRegs, ev.CAPIClusters.Items...)
	}

	d, err := buildSveltosClusterDetail(sveltos.ClusterDetailInput{
		Context:                       conn.ContextName(),
		Target:                        target,
		Registration:                  registration.Object,
		RegistrationState:             registration.State,
		RolloutRegistration:           rolloutReg,
		HasRolloutRegistration:        hasRolloutReg,
		RolloutRegistrations:          rolloutRegs,
		ClusterProfiles:               cpRead.Items,
		Profiles:                      pRead.Items,
		Summaries:                     sumRead.Items,
		Reports:                       repRead.Items,
		ClusterProfilesRead:           cpRead.ScopeRead,
		ProfilesRead:                  pRead.ScopeRead,
		SummariesRead:                 sumRead.ScopeRead,
		RolloutSveltosClustersRead:    rolloutSCScope,
		RolloutCAPIClustersRead:       rolloutCAPIScope,
		TargetNamespaceAllowed:        baseVis.CallerAllowed(),
		IncludeApplied:                opts.IncludeApplied,
		Configuration:                 cfgRead.Object,
		ConfigurationRead:             cfgRead.ScopeRead,
		IncludeNonTargeting:           opts.IncludeNonTargeting,
		IncludeTargetingExplanations:  opts.IncludeTargetingExplanations,
		ExplainRegistrationUnreadable: explainRegUnreadable,
		TargetingDisagreementsLimit:   opts.TargetingDisagreementsLimit,
		NonTargetingOffset:            opts.NonTargetingOffset,
		NonTargetingLimit:             opts.NonTargetingLimit,
		NonTargetingQuery:             opts.NonTargetingQuery,
		Sets:                          setsRead.Items,
		SetsRead:                      setsRead.ScopeRead,
		ClusterSets:                   clusterSetsRead.Items,
		ClusterSetsRead:               clusterSetsRead.ScopeRead,
		Coverage:                      coverage,
		ByteBudget:                    sveltosClusterDetailByteBudget,
		Redact:                        redact,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}
	if err != nil {
		return sveltos.ClusterDetail{}, false, err
	}
	return d, false, nil
}

func sveltosDryRunRemovalReportNamespaces(
	profile *unstructured.Unstructured,
	summaries []*unstructured.Unstructured,
	loadedNS, requestedNS []string,
	selectedTarget *sveltos.TargetKey,
	includePlanOverview bool,
	targetAllowed func(string) bool,
) []string {
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	seen := make(map[string]bool, len(loadedNS))
	for _, ns := range loadedNS {
		seen[ns] = true
	}
	var out []string
	for _, s := range summaries {
		if s == nil || s.GetDeletionTimestamp() != nil {
			continue
		}
		owned := false
		for _, owner := range s.GetOwnerReferences() {
			if string(owner.UID) == uid && resourceid.GroupFromAPIVersion(owner.APIVersion) == sveltos.ConfigGroup {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		ns := s.GetNamespace()
		if ns == "" || seen[ns] {
			continue
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			continue
		}
		if profile.GetKind() == "Profile" && ns != profile.GetNamespace() {
			continue
		}
		if !includePlanOverview && selectedTarget != nil && selectedTarget.Namespace != "" && ns != selectedTarget.Namespace {
			continue
		}
		if requestedNS != nil && !slices.Contains(requestedNS, ns) {
			continue
		}
		seen[ns] = true
		out = append(out, ns)
	}
	slices.Sort(out)
	return out
}

func mergeSveltosKindReads(base, extra sveltosKindRead) sveltosKindRead {
	if base.Coverage == nil {
		return extra
	}
	if extra.Coverage == nil {
		return base
	}
	mergedItems := make([]*unstructured.Unstructured, 0, len(base.Items)+len(extra.Items))
	mergedItems = append(mergedItems, base.Items...)
	mergedItems = append(mergedItems, extra.Items...)

	cov := *base.Coverage
	if extra.Coverage.Status != resourceapi.CoverageComplete {
		cov.Status = resourceapi.CoveragePartial
	}
	if len(extra.Coverage.Gaps) > 0 {
		cov.Gaps = append(slices.Clone(cov.Gaps), extra.Coverage.Gaps...)
	}

	var mergedAccess *k8s.ReportNamespaceAccess
	switch {
	case base.ReportAccess != nil && extra.ReportAccess != nil:
		a := k8s.ReportNamespaceAccess{
			ClusterWideFull:           base.ReportAccess.ClusterWideFull || extra.ReportAccess.ClusterWideFull,
			ClusterWideExactUnchecked: base.ReportAccess.ClusterWideExactUnchecked || extra.ReportAccess.ClusterWideExactUnchecked,
			FullRedacted:              mergeSortedStrings(base.ReportAccess.FullRedacted, extra.ReportAccess.FullRedacted),
			SummaryD1:                 mergeSortedStrings(base.ReportAccess.SummaryD1, extra.ReportAccess.SummaryD1),
			StructureOnly:             mergeSortedStrings(base.ReportAccess.StructureOnly, extra.ReportAccess.StructureOnly),
			Denied:                    mergeSortedStrings(base.ReportAccess.Denied, extra.ReportAccess.Denied),
			Unchecked:                 mergeSortedStrings(base.ReportAccess.Unchecked, extra.ReportAccess.Unchecked),
		}
		mergedAccess = &a
	case base.ReportAccess != nil:
		a := *base.ReportAccess
		mergedAccess = &a
	case extra.ReportAccess != nil:
		a := *extra.ReportAccess
		mergedAccess = &a
	}

	baseSR, extraSR := base.ScopeRead, extra.ScopeRead
	return sveltosKindRead{
		Items:        mergedItems,
		Coverage:     &cov,
		ReportAccess: mergedAccess,
		ScopeRead: sveltos.ScopeRead{
			Complete:        baseSR.Complete && extraSR.Complete,
			ClusterComplete: baseSR.ClusterComplete && extraSR.ClusterComplete,
			Covers: func(ns string) bool {
				return (baseSR.Covers != nil && baseSR.Covers(ns)) || (extraSR.Covers != nil && extraSR.Covers(ns))
			},
			GapCode: func(ns string) readreason.Code {
				if baseSR.GapCode != nil {
					if code := baseSR.GapCode(ns); code != "" {
						return code
					}
				}
				if extraSR.GapCode != nil {
					return extraSR.GapCode(ns)
				}
				return ""
			},
		},
	}
}

func mergeUnstructuredByKey(base, extra []*unstructured.Unstructured) []*unstructured.Unstructured {
	if len(extra) == 0 {
		return base
	}
	type objKey struct{ kind, ns, name string }
	seen := make(map[objKey]bool, len(base)+len(extra))
	out := make([]*unstructured.Unstructured, 0, len(base)+len(extra))
	for _, list := range [][]*unstructured.Unstructured{base, extra} {
		for _, u := range list {
			if u == nil {
				continue
			}
			k := objKey{kind: u.GetKind(), ns: u.GetNamespace(), name: u.GetName()}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, u)
		}
	}
	return out
}
