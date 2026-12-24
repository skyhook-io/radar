package server

import (
	"context"
	"slices"

	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

func (a CallerReadAuth) reportAccessChecker(ctx context.Context) k8s.ReportAccessChecker {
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

// sveltosDeliveryEvidenceOptions customizes loadSveltosDeliveryEvidence for
// surfaces that already loaded registrations or need extra namespaces beyond
// the base DeliveryEvidencePlan.
type sveltosDeliveryEvidenceOptions struct {
	SkipReports                   bool
	ReadAllRegistrations          bool
	ExtraSveltosClusterNamespaces []string

	ExtraCAPIClusterNamespaces []string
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
// Kubernetes objects planned by pkg/sveltos.PlanDeliveryEvidenceForScope or
// PlanDeliveryEvidenceForClusterScope under the caller's authorization.
func loadSveltosDeliveryEvidence(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	plan sveltos.DeliveryEvidencePlan,
	opts sveltosDeliveryEvidenceOptions,
) sveltosDeliveryEvidence {
	var out sveltosDeliveryEvidence
	readSum := plan.SummaryAllNamespaces || len(plan.SummaryNamespaces) > 0

	var scNS, capiNS []string
	if !opts.ReadAllRegistrations {
		scNS = mergeSortedStrings(plan.SveltosClusterNamespaces, opts.ExtraSveltosClusterNamespaces)
		capiNS = mergeSortedStrings(plan.CAPIClusterNamespaces, opts.ExtraCAPIClusterNamespaces)
	}
	out.ReadSveltos = opts.ReadAllRegistrations || len(scNS) > 0
	out.ReadCAPI = opts.ReadAllRegistrations || len(capiNS) > 0
	out.ReadReports = !opts.SkipReports && len(plan.DryRunReportNamespaces) > 0

	// Phase 1: ClusterSummaries before registrations and report text so
	// delivery counts and status get priority in the shared SAR budget.
	if readSum {
		if plan.SummaryAllNamespaces {
			out.Summaries = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, nil)
		} else if len(plan.SummaryNamespaces) > 0 {
			out.Summaries = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, plan.SummaryNamespaces)
		}
	}
	// Phase 2: Cluster registrations (SveltosCluster + CAPI Cluster) before
	// exact ClusterReport checks.
	if out.ReadSveltos || out.ReadCAPI {
		var regWG errgroup.Group
		if out.ReadSveltos {
			regWG.Go(func() error {
				if opts.ReadAllRegistrations || len(opts.ExtraSveltosClusterNamespaces) > 0 {
					out.SveltosClusters = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, scNS)
				} else {
					out.SveltosClusters = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusterRegistrations, scNS)
				}
				return nil
			})
		}
		if out.ReadCAPI {
			regWG.Go(func() error {
				if opts.ReadAllRegistrations || len(opts.ExtraCAPIClusterNamespaces) > 0 {
					out.CAPIClusters = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
				} else {
					out.CAPIClusters = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
				}
				return nil
			})
		}
		_ = regWG.Wait()
	}
	// Phase 3: Exact ClusterReport checks run only after summaries and
	// registrations have had their allowance.
	if out.ReadReports && !out.Summaries.Changed && !out.SveltosClusters.Changed && !out.CAPIClusters.Changed && sveltosCacheUnchanged(conn, started, startedDynamic) {
		out.Reports = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, plan.DryRunReportNamespaces)
	}

	if out.Summaries.Changed || out.SveltosClusters.Changed || out.CAPIClusters.Changed || out.Reports.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		out.Changed = true
	}
	return out
}

func mergeDeliveryEvidenceCoverage(coverage map[string]*resourceapi.Coverage, ev sveltosDeliveryEvidence, setLimit int) {
	coverageAtLimit := func(cov *resourceapi.Coverage) *resourceapi.Coverage {
		if setLimit == 0 {
			return cov
		}
		return cov.Capped(setLimit)
	}
	if ev.Summaries.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = coverageAtLimit(ev.Summaries.Coverage)
	}
	for _, read := range []struct {
		key      string
		loaded   bool
		coverage *resourceapi.Coverage
	}{
		{sveltosKindSveltosClusterRegistrations.Key, ev.ReadSveltos, ev.SveltosClusters.Coverage},
		{sveltosKindCAPIClusters.Key, ev.ReadCAPI, ev.CAPIClusters.Coverage},
		{sveltosKindClusterReports.Key, ev.ReadReports, ev.Reports.Coverage},
	} {
		if read.loaded && read.coverage != nil && read.coverage.Status != resourceapi.CoverageComplete {
			coverage[read.key] = coverageAtLimit(read.coverage)
		}
	}
}

// ReadSveltosProfilesDelivery evaluates delivery overviews for already-authorized
// ClusterProfile or Profile objects using the same DeliveryEvidencePlan and
// pkg/sveltos.BuildOverview path as GET /api/sveltos/overview.
func ReadSveltosProfilesDelivery(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	kindPlural string,
	profiles []*unstructured.Unstructured,
	requested []string,
	setLimit int,
) (overview sveltos.Overview, changed bool) {
	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := baseVis.narrow(requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, true
	}
	plan := sveltos.PlanDeliveryEvidenceForScope(profiles, requested, baseVis.CallerAllowed())
	ev := loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
	if ev.Changed {
		return sveltos.Overview{}, true
	}

	coverage := map[string]*resourceapi.Coverage{}
	mergeDeliveryEvidenceCoverage(coverage, ev, setLimit)

	var displayAllowed func(string) bool
	if requested != nil {
		displayAllowed = targetVis.Allowed
	}
	in := sveltos.OverviewInput{
		Context:                    conn.ContextName(),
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
		Redact:                     aicontext.RedactSecrets,
	}
	if kindPlural == "profiles" {
		in.Profiles = profiles
	} else {
		in.ClusterProfiles = profiles
	}
	ov, _ := sveltos.BuildOverview(in)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, true
	}
	return ov, false
}

// SveltosProfileDetailOptions configures optional evidence, targeting
// explanations, and namespace scope for ReadSveltosProfileDetailWithOptions.
type SveltosProfileDetailOptions struct {
	RequestedNamespaces []string
	IncludeEvidence     bool
	IncludePlanOverview bool
	PlanOnly            bool
	TargetingOnly       bool
	ExplainTarget       *sveltos.TargetKey
	Cursor              string
	FilterHash          string
	Query               string
	StateFilter         sveltos.TargetState
}

// ReadSveltosProfileDetailWithOptions evaluates single-profile delivery detail
// with optional applied/plan evidence and plan-overview reads.
func ReadSveltosProfileDetailWithOptions(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	profile *unstructured.Unstructured,
	rels *topology.Relationships,
	selectedTarget *sveltos.TargetKey,
	limit int,
	setLimit int,
	opts SveltosProfileDetailOptions,
) (detail sveltos.ProfileDetailResult, changed bool, err error) {
	if profile == nil {
		return sveltos.ProfileDetailResult{}, false, nil
	}

	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := baseVis.narrow(opts.RequestedNamespaces)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetailResult{}, true, nil
	}

	var sumRequested []string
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

	plan := sveltos.PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{profile}, sumRequested, baseVis.CallerAllowed())

	syncMode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode")
	dryRun := syncMode == "DryRun"
	evidenceNS := sveltos.ProfileEvidenceNamespaces(profile, selectedTarget, opts.RequestedNamespaces, baseVis.Allowed, opts.IncludeEvidence, opts.IncludePlanOverview)
	readReports := dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && len(evidenceNS) > 0
	readConfigs := !dryRun && opts.IncludeEvidence && len(evidenceNS) > 0

	explainSCNS, explainCAPINS, explainSameScope := sveltos.ExplainRegistrationNamespaces(profile, opts.ExplainTarget, baseVis.Allowed)

	readSets := explainSameScope && sveltos.ProfileHasSetRefs(profile)
	readSiblings := explainSameScope

	var ev sveltosDeliveryEvidence
	var cfgRead, setsRead, siblingRead sveltosKindRead
	var wg errgroup.Group
	// Run summaries, rollout registrations, sets, and sibling profiles before
	// optional applied configurations and dry-run reports so evidence SARs cannot
	// starve higher-priority delivery and rollout reads.
	wg.Go(func() error {
		ev = loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{
			SkipReports:                   true,
			ExtraSveltosClusterNamespaces: explainSCNS,
			ExtraCAPIClusterNamespaces:    explainCAPINS,
		})
		return nil
	})
	if readSets {
		wg.Go(func() error {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSets, []string{profile.GetNamespace()})
			} else {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSets, nil)
			}
			return nil
		})
	}
	if readSiblings {
		wg.Go(func() error {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, []string{profile.GetNamespace()})
			} else {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
			}
			return nil
		})
	}
	_ = wg.Wait()

	if ev.Changed || setsRead.Changed || siblingRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetailResult{}, true, nil
	}

	if readConfigs {
		cfgRead = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, evidenceNS)
		if cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ProfileDetailResult{}, true, nil
		}
	}

	// Load DryRun ClusterReports after higher-priority reads, merging any
	// unmatched removal-preview namespaces discovered in summaries into one batch.
	var reportNS []string
	if readReports {
		reportNS = mergeSortedStrings(plan.DryRunReportNamespaces, evidenceNS)
	} else {
		reportNS = plan.DryRunReportNamespaces
	}
	if dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && profile.GetDeletionTimestamp() == nil {
		extraRemovalNS := sveltos.DryRunRemovalReportNamespaces(profile, ev.Summaries.Items, reportNS, sumRequested, selectedTarget, opts.IncludePlanOverview, baseVis.Allowed)
		if len(extraRemovalNS) > 0 {
			reportNS = mergeSortedStrings(reportNS, extraRemovalNS)
			readReports = true
		}
	}
	var repRead sveltosKindRead
	if len(reportNS) > 0 {
		repRead = readSveltosKindImplicitWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, reportNS)
		if repRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ProfileDetailResult{}, true, nil
		}
		ev.Reports = repRead
		ev.ReadReports = true
	}

	var reportsFullRead sveltos.ScopeRead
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
					OwnerUnresolved: true,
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
	}

	sumRead := ev.Summaries
	scRead := ev.SveltosClusters
	capiRead := ev.CAPIClusters

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumRead.Coverage.Capped(setLimit)
	}
	if len(explainSCNS) > 0 && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage.Capped(setLimit)
	} else if ev.ReadSveltos && scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = scRead.Coverage.Capped(setLimit)
	}
	if len(explainCAPINS) > 0 && capiRead.Coverage != nil {
		coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage.Capped(setLimit)
	} else if capiRead.Coverage != nil && ev.ReadCAPI && capiRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindCAPIClusters.Key] = capiRead.Coverage.Capped(setLimit)
	}
	if readSets && setsRead.Coverage != nil {
		key := sveltosKindClusterSets.Key
		if profile.GetKind() == "Profile" {
			key = sveltosKindSets.Key
		}
		coverage[key] = setsRead.Coverage.Capped(setLimit)
	}
	if readSiblings && siblingRead.Coverage != nil && siblingRead.Coverage.Status != resourceapi.CoverageComplete {
		key := sveltosKindClusterProfiles.Key
		if profile.GetKind() == "Profile" {
			key = sveltosKindProfiles.Key
		}
		coverage[key] = siblingRead.Coverage.Capped(setLimit)
	}
	if readConfigs && cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = cfgRead.Coverage.Capped(setLimit)
	}
	if readReports && repRead.Coverage != nil {
		coverage[sveltosKindClusterReports.Key] = repRead.Coverage.Capped(setLimit)
	} else if ev.ReadReports && repRead.Coverage != nil && repRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindClusterReports.Key] = repRead.Coverage.Capped(setLimit)
	}

	// Keep displayTargetAllowed strictly bound to the requested list scope;
	// BuildProfileDetail resolves SelectedTarget independently so opening one
	// target never widens ordinary rows, counts, planOverview, or cursor order.
	var displayTargetAllowed func(string) bool
	if opts.RequestedNamespaces != nil {
		displayTargetAllowed = targetVis.Allowed
	}

	var relatedProfiles []*unstructured.Unstructured
	if !opts.PlanOnly && !opts.TargetingOnly && sveltos.HasRelatedDeliveryProfiles(ev.Summaries.Items, repRead.Items...) {
		cpRead := readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		pRead := readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, sumRequested)
		if cpRead.Changed || pRead.Changed {
			return sveltos.ProfileDetailResult{}, true, nil
		}
		relatedProfiles = append(cpRead.Items, pRead.Items...)
	}

	d, err := buildSveltosProfileDetail(sveltos.ProfileDetailInput{
		Context:                    conn.ContextName(),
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
		FilterHash:                 opts.FilterHash,
		Limit:                      limit,
		Query:                      opts.Query,
		StateFilter:                opts.StateFilter,
		IncludeEvidence:            opts.IncludeEvidence,
		IncludePlanOverview:        opts.IncludePlanOverview,
		PlanOnly:                   opts.PlanOnly,
		TargetingOnly:              opts.TargetingOnly,
		Configurations:             cfgRead.Items,
		ConfigurationsRead:         cfgRead.ScopeRead,
		Reports:                    repRead.Items,
		ReportsRead:                repRead.ScopeRead,
		ReportsFullRead:            reportsFullRead,
		PlanOptionsForReport:       planOptionsForReport,
		ExplainTarget:              opts.ExplainTarget,
		Sets:                       setsRead.Items,
		SetsRead:                   setsRead.ScopeRead,
		SiblingProfiles:            siblingRead.Items,
		RelatedDeliveryProfiles:    relatedProfiles,
		SiblingProfilesRead:        siblingRead.ScopeRead,
		Coverage:                   coverage,
		ByteBudget:                 sveltosProfileDetailByteBudget,
		Redact:                     aicontext.RedactSecrets,
		PlanRedact:                 aicontext.RedactSecrets,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetailResult{}, true, nil
	}
	if err != nil {
		return sveltos.ProfileDetailResult{}, false, err
	}
	return d, false, nil
}

func readSveltosProfileCandidates(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	profile *unstructured.Unstructured,
	requested []string,
	query string,
	limit, setLimit int,
) (*sveltos.ProfileCandidates, bool, error) {
	if profile == nil {
		return nil, false, nil
	}
	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := baseVis.narrow(requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, true, nil
	}
	ev := loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, sveltos.DeliveryEvidencePlan{}, sveltosDeliveryEvidenceOptions{
		ReadAllRegistrations:          requested == nil,
		ExtraSveltosClusterNamespaces: requested,
		ExtraCAPIClusterNamespaces:    requested,
	})
	if ev.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, true, nil
	}
	coverage := map[string]*resourceapi.Coverage{}
	if ev.SveltosClusters.Coverage != nil {
		coverage[sveltosKindSveltosClusterRegistrations.Key] = ev.SveltosClusters.Coverage.Capped(setLimit)
	}
	if ev.CAPIClusters.Coverage != nil {
		coverage[sveltosKindCAPIClusters.Key] = ev.CAPIClusters.Coverage.Capped(setLimit)
	}
	var displayTargetAllowed func(string) bool
	if requested != nil {
		displayTargetAllowed = targetVis.Allowed
	}
	candidates, err := sveltos.BuildProfileCandidates(sveltos.ProfileCandidatesInput{
		Profile:                 profile,
		SveltosClusters:         ev.SveltosClusters.Items,
		CAPIClusters:            ev.CAPIClusters.Items,
		TargetNamespaceAllowed:  baseVis.CallerAllowed(),
		DisplayNamespaceAllowed: displayTargetAllowed,
		Limit:                   limit,
		Query:                   query,
		Coverage:                coverage,
		ByteBudget:              sveltosProfileDetailByteBudget,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, true, nil
	}
	return &candidates, false, err
}

// ReadSveltosClustersRollup evaluates per-cluster delivery rollups for
// already-authorized SveltosCluster registrations using the same profile and
// summary readers and registration rollup as GET /api/sveltos/overview?include=registrations.
func ReadSveltosClustersRollup(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	clusters []*unstructured.Unstructured,
	requested []string,
	setLimit int,
) (rows []sveltos.RegistrationRow, relatedCoverage map[string]*resourceapi.Coverage, changed bool) {
	var cpRead, pRead sveltosKindRead
	var wg errgroup.Group
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return nil
	})
	wg.Go(func() error {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
		return nil
	})
	_ = wg.Wait()

	if cpRead.Changed || pRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}

	baseVis := SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
	targetVis := baseVis.narrow(requested)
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
		relatedCoverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage.Capped(setLimit)
	}
	if pRead.Coverage != nil {
		relatedCoverage[sveltosKindProfiles.Key] = pRead.Coverage.Capped(setLimit)
	}
	mergeDeliveryEvidenceCoverage(relatedCoverage, ev, setLimit)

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
	if ev.ReadSveltos || ev.ReadCAPI {
		rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(ev.CAPIClusters.Items))
		rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
		rolloutRegs = append(rolloutRegs, ev.CAPIClusters.Items...)
	}

	var rollupDisplayAllowed func(string) bool
	if requested != nil {
		rollupDisplayAllowed = targetVis.Allowed
	}
	ov, _ := sveltos.BuildOverview(sveltos.OverviewInput{
		Context:                    conn.ContextName(),
		ClusterProfiles:            cpRead.Items,
		Profiles:                   pRead.Items,
		Summaries:                  ev.Summaries.Items,
		Reports:                    ev.Reports.Items,
		SveltosClusters:            sveltosClusters,
		CAPIClusters:               capiClusters,
		RolloutRegistrations:       rolloutRegs,
		ClusterProfilesRead:        cpRead.ScopeRead,
		ProfilesRead:               pRead.ScopeRead,
		SummariesRead:              ev.Summaries.ScopeRead,
		RolloutSveltosClustersRead: ev.SveltosClusters.ScopeRead,
		RolloutCAPIClustersRead:    ev.CAPIClusters.ScopeRead,
		TargetNamespaceAllowed:     baseVis.CallerAllowed(),
		DisplayNamespaceAllowed:    rollupDisplayAllowed,
		IncludeRegistrations:       true,
		ByteBudget:                 0,
		Redact:                     aicontext.RedactSecrets,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}
	return ov.Registrations.Items, relatedCoverage, false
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

// SveltosClusterDetailOptions configures optional applied-object reads.
type SveltosClusterDetailOptions struct {
	IncludeApplied bool
}

// ReadSveltosClusterDetailWithOptions evaluates single-cluster targeting
// profiles, registration connection verdict, and optional applied objects.
func ReadSveltosClusterDetailWithOptions(
	ctx context.Context,
	readAuth CallerReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.Ref,
	registration SveltosClusterRegistrationRead,
	setLimit int,
	opts SveltosClusterDetailOptions,
) (detail sveltos.ClusterDetail, changed bool, err error) {
	nsScope := []string{target.Namespace}
	var cpRead, pRead sveltosKindRead
	var cfgRead sveltosClusterConfigRead
	var wg errgroup.Group
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return nil
	})
	wg.Go(func() error {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, nsScope)
		return nil
	})
	if opts.IncludeApplied {
		wg.Go(func() error {
			cfgRead = readSveltosClusterConfiguration(ctx, readAuth, conn, started, startedDynamic, target)
			return nil
		})
	}
	_ = wg.Wait()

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

	ev := loadSveltosDeliveryEvidence(ctx, readAuth, conn, started, startedDynamic, plan, sveltosDeliveryEvidenceOptions{})
	if ev.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}
	sumRead := ev.Summaries
	repRead := ev.Reports

	// Use the same rollout evidence as profile detail and overview, including
	// for active wave holders outside the requested target's namespace.
	rolloutReg := registration.Object
	rolloutSCScope := ev.SveltosClusters.ScopeRead
	rolloutCAPIScope := ev.CAPIClusters.ScopeRead

	targetIsCAPI := target.Group == sveltos.CAPIGroup && target.Kind == "Cluster"
	targetCheckedInWave := (targetIsCAPI && ev.ReadCAPI) || (!targetIsCAPI && ev.ReadSveltos)
	if targetCheckedInWave {
		targetScope := rolloutSCScope
		if targetIsCAPI {
			targetScope = rolloutCAPIScope
		}
		if targetScope.Covers == nil || !targetScope.Covers(target.Namespace) {
			rolloutReg = nil
		}
	}

	coverage := map[string]*resourceapi.Coverage{}
	mergeDeliveryEvidenceCoverage(coverage, ev, setLimit)
	if registration.CoverageKey != "" && registration.Coverage != nil {
		coverage[registration.CoverageKey] = registration.Coverage.Capped(setLimit)
	}
	if cpRead.Coverage != nil {
		coverage[sveltosKindClusterProfiles.Key] = cpRead.Coverage.Capped(setLimit)
	}
	if pRead.Coverage != nil {
		coverage[sveltosKindProfiles.Key] = pRead.Coverage.Capped(setLimit)
	}
	if opts.IncludeApplied && cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = cfgRead.Coverage.Capped(setLimit)
	}

	var rolloutRegs []*unstructured.Unstructured
	if ev.ReadSveltos || ev.ReadCAPI {
		rolloutRegs = make([]*unstructured.Unstructured, 0, len(ev.SveltosClusters.Items)+len(ev.CAPIClusters.Items))
		rolloutRegs = append(rolloutRegs, ev.SveltosClusters.Items...)
		rolloutRegs = append(rolloutRegs, ev.CAPIClusters.Items...)
	}

	if rolloutReg != nil {
		rolloutRegs = append(rolloutRegs, rolloutReg)
	}

	reportProjector := k8s.NewSveltosReportProjectorWithPolicy(conn, "list", readAuth.reportAccessChecker(ctx))
	if repRead.ReportAccess != nil {
		reportProjector.SeedAccess(*repRead.ReportAccess)
	}
	d, err := buildSveltosClusterDetail(sveltos.ClusterDetailInput{
		Context:                    conn.ContextName(),
		Target:                     target,
		Registration:               registration.Object,
		RegistrationState:          registration.State,
		RolloutRegistrations:       rolloutRegs,
		ClusterProfiles:            cpRead.Items,
		Profiles:                   pRead.Items,
		Summaries:                  sumRead.Items,
		Reports:                    reportProjector.ProjectList(ctx, repRead.Items),
		ClusterProfilesRead:        cpRead.ScopeRead,
		ProfilesRead:               pRead.ScopeRead,
		SummariesRead:              sumRead.ScopeRead,
		RolloutSveltosClustersRead: rolloutSCScope,
		RolloutCAPIClustersRead:    rolloutCAPIScope,
		TargetNamespaceAllowed:     baseVis.CallerAllowed(),
		IncludeApplied:             opts.IncludeApplied,
		Configuration:              cfgRead.Object,
		ConfigurationRead:          cfgRead.ScopeRead,
		Coverage:                   coverage,
		ByteBudget:                 sveltos.DefaultByteBudget,
		Redact:                     aicontext.RedactSecrets,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}
	if err != nil {
		return sveltos.ClusterDetail{}, false, err
	}
	return d, false, nil
}
