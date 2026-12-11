package server

import (
	"context"
	"net/http"
	"slices"

	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

// SveltosReadAuth supplies caller authorization checks for shared Sveltos
// readers reused by both REST handlers and MCP tools.
type SveltosReadAuth struct {
	CanReadDecision      func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CanReadExactDecision func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	UserNamespacesStatus func(ctx context.Context) (namespaces []string, failed bool)
}

func (s *Server) sveltosReadAuth(r *http.Request) SveltosReadAuth {
	return SveltosReadAuth{
		CanReadDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecision(r, group, resource, namespace, verb)
		},
		CanReadExactDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadExactDecision(r, group, resource, namespace, verb)
		},
		UserNamespacesStatus: func(_ context.Context) ([]string, bool) {
			return s.getUserNamespacesWithStatus(r, nil)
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

func (a SveltosReadAuth) partitionNamespacesByCanReadExact(ctx context.Context, group, resource, verb string, namespaces []string) (allowed, denied, unchecked []string) {
	return readscope.PartitionAccess(namespaces, func(ns string) (bool, bool) {
		return a.canReadExactDecision(ctx, group, resource, ns, verb)
	})
}

func (a SveltosReadAuth) userNamespacesStatus(ctx context.Context) ([]string, bool) {
	if a.UserNamespacesStatus == nil {
		return nil, false
	}
	return a.UserNamespacesStatus(ctx)
}

func (a SveltosReadAuth) partitionNamespacesByCanRead(ctx context.Context, group, resource, verb string, namespaces []string) (allowed, denied, unchecked []string) {
	return readscope.PartitionAccess(namespaces, func(ns string) (bool, bool) {
		return a.canReadDecision(ctx, group, resource, ns, verb)
	})
}

func (a SveltosReadAuth) namespaceSelection(ctx context.Context, conn *k8s.Connection, cache *k8s.ResourceCache, requested []string) (readscope.Selection, readreason.Code) {
	ceiling, failed := a.userNamespacesStatus(ctx)
	access := readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}
	return resolveListNamespaces(cache, requested, access, namespaceScopePin(conn), !failed && ceiling == nil)
}

// CapCoverage returns a copy of cov whose NameSet/KindSet/ObjectSet listings
// are capped at limit (for example resourceapi.MCPSetLimit).
func CapCoverage(cov *resourceapi.Coverage, limit int) *resourceapi.Coverage {
	if cov == nil {
		return nil
	}
	out := capCoverage(*cov, limit, true)
	return &out
}

// ReadSveltosProfilesDelivery evaluates delivery overviews for already-authorized
// ClusterProfile or Profile objects using the same ClusterSummary reader and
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
	scNS, capiNS := sveltosRolloutRegistrationNamespaces(profiles, requested)
	var sumRead, scRead, capiRead sveltosKindRead
	var wg errgroup.Group
	wg.Go(func() error {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
		return sumRead.errIfChanged()
	})
	if len(scNS) > 0 {
		wg.Go(func() error {
			scRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
			return scRead.errIfChanged()
		})
	}
	if len(capiNS) > 0 {
		wg.Go(func() error {
			capiRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
			return capiRead.errIfChanged()
		})
	}
	if wg.Wait() != nil || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, nil, true
	}

	sumCov := CapCoverage(sumRead.Coverage, setLimit)
	coverage := map[string]*resourceapi.Coverage{}
	if sumCov != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumCov
	}
	if len(scNS) > 0 && scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	}
	if len(capiNS) > 0 && capiRead.Coverage != nil && capiRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, setLimit)
	}
	installed := false
	if inst := sveltosInstalled(conn.Discovery()); inst != nil {
		installed = *inst
	}

	in := sveltos.OverviewInput{
		Context:         conn.ContextName(),
		Installed:       installed,
		Summaries:       sumRead.Items,
		SveltosClusters: scRead.Items,
		CAPIClusters:    capiRead.Items,
		SummariesRead:   sumRead.ScopeRead,
		IncludeProfiles: true,
		Coverage:        coverage,
		ByteBudget:      0,
		Redact:          redact,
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
	Offset                   int
	Query                    string
	StateFilter              sveltos.TargetState
}

// ReadSveltosProfileDetail evaluates single-profile delivery detail for an
// already-authorized ClusterProfile or Profile using the same ClusterSummary
// reader and pkg/sveltos.BuildProfileDetail path as GET /api/sveltos/profiles/...
func ReadSveltosProfileDetail(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	profile *unstructured.Unstructured,
	rels *topology.Relationships,
	pinnedTarget *sveltos.TargetKey,
	limit int,
	setLimit int,
	redact func(string) string,
) (detail sveltos.ProfileDetail, changed bool, err error) {
	return ReadSveltosProfileDetailWithOptions(
		ctx, readAuth, conn, started, startedDynamic, profile, rels, pinnedTarget, limit, setLimit, redact,
		SveltosProfileDetailOptions{},
	)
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
	pinnedTarget *sveltos.TargetKey,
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
		pinnedTarget == nil &&
		opts.StateFilter == "" &&
		opts.Offset == 0

	var sumRequested []string
	var readReports, readConfigs bool
	var evidenceNS []string
	var explainTargets []sveltos.TargetKey
	var autoExplain, explainSameScope bool
	var explainSCNS, explainCAPINS, scNS, capiNS []string
	readSCAll := false
	readCAPIAll := false

	if !explainCandidatesOnly {
		if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
			sumRequested = []string{profile.GetNamespace()}
		} else {
			sumRequested = opts.RequestedNamespaces
			if sumRequested != nil && pinnedTarget != nil && pinnedTarget.Namespace != "" && !slices.Contains(sumRequested, pinnedTarget.Namespace) {
				sumRequested = append(slices.Clone(sumRequested), pinnedTarget.Namespace)
			}
		}

		syncMode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode")
		dryRun := syncMode == "DryRun"
		evidenceNS = sveltosProfileEvidenceNamespaces(profile, pinnedTarget, opts.RequestedNamespaces, opts.IncludeEvidence, opts.IncludePlanOverview)
		readReports = dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && len(evidenceNS) > 0
		readConfigs = !dryRun && opts.IncludeEvidence && len(evidenceNS) > 0

		explainTargets = opts.ExplainTargets
		matchingRaw, _, _ := unstructured.NestedSlice(profile.Object, "status", "matchingClusters")
		autoExplain = opts.AutoExplainZeroTargets && len(explainTargets) == 0 && len(matchingRaw) == 0

		rolloutSCNS, rolloutCAPINS := sveltosRolloutRegistrationNamespaces([]*unstructured.Unstructured{profile}, sumRequested)
		explainSCNS, explainCAPINS, explainSameScope = sveltosExplainRegistrationNamespaces(profile, explainTargets)

		if autoExplain {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				scNS = []string{profile.GetNamespace()}
				capiNS = []string{profile.GetNamespace()}
			} else if opts.RequestedNamespaces != nil {
				scNS = opts.RequestedNamespaces
				capiNS = opts.RequestedNamespaces
			} else {
				readSCAll = true
				readCAPIAll = true
			}
			explainSameScope = true
		} else {
			scNS = mergeSortedStrings(rolloutSCNS, explainSCNS)
			capiNS = mergeSortedStrings(rolloutCAPINS, explainCAPINS)
		}
	}
	if opts.IncludeExplainCandidates {
		if opts.RequestedNamespaces != nil {
			if !readSCAll {
				scNS = mergeSortedStrings(scNS, opts.RequestedNamespaces)
			}
			if !readCAPIAll {
				capiNS = mergeSortedStrings(capiNS, opts.RequestedNamespaces)
			}
		} else {
			readSCAll = true
			readCAPIAll = true
			scNS = nil
			capiNS = nil
		}
	}

	readSets := explainSameScope && profileHasSetRefs(profile)
	readSiblings := explainSameScope

	var sumRead, cfgRead, repRead, scRead, capiRead, setsRead, siblingRead sveltosKindRead
	var reportsFullRead sveltos.ScopeRead
	var wg errgroup.Group
	if !explainCandidatesOnly {
		wg.Go(func() error {
			sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, sumRequested)
			return sumRead.errIfChanged()
		})
	}
	if readSCAll || len(scNS) > 0 {
		wg.Go(func() error {
			scRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
			return scRead.errIfChanged()
		})
	}
	if readCAPIAll || len(capiNS) > 0 {
		wg.Go(func() error {
			capiRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
			return capiRead.errIfChanged()
		})
	}
	if readConfigs {
		wg.Go(func() error {
			cfgRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, evidenceNS)
			return cfgRead.errIfChanged()
		})
	}
	if readReports {
		wg.Go(func() error {
			repRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, evidenceNS)
			return repRead.errIfChanged()
		})
		wg.Go(func() error {
			selection, _ := resolveListNamespaces(started, evidenceNS, readscope.NamespaceAccess{Checked: true}, namespaceScopePin(conn), false)
			fullAllowed, _, _ := readAuth.partitionNamespacesByCanReadExact(ctx, sveltos.ConfigGroup, "clusterreports", "list", selection.Namespaces)
			fullSet := make(map[string]bool, len(fullAllowed))
			for _, ns := range fullAllowed {
				fullSet[ns] = true
			}
			reportsFullRead = sveltos.ScopeRead{
				Covers: func(ns string) bool { return fullSet[ns] },
			}
			return nil
		})
	}
	if readSets {
		wg.Go(func() error {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSets, []string{profile.GetNamespace()})
			} else {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSets, nil)
			}
			return setsRead.errIfChanged()
		})
	}
	if readSiblings {
		wg.Go(func() error {
			if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, []string{profile.GetNamespace()})
			} else {
				siblingRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
			}
			return siblingRead.errIfChanged()
		})
	}
	if wg.Wait() != nil || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}

	if autoExplain {
		explainTargets = selectAutoExplainTargets(scRead.Items, capiRead.Items, sveltos.MaxExplainTargets)
	}

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
	}
	if (len(explainSCNS) > 0 || autoExplain || opts.IncludeExplainCandidates) && scRead.Coverage != nil {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	} else if len(scNS) > 0 && scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	}
	if len(explainCAPINS) > 0 && capiRead.Coverage != nil {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, setLimit)
	} else if (len(capiNS) > 0 || autoExplain || opts.IncludeExplainCandidates) && capiRead.Coverage != nil && (capiRead.Coverage.Status != resourceapi.CoverageComplete || (opts.IncludeExplainCandidates && len(capiRead.Items) > 0)) {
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
	}

	d, err := buildSveltosProfileDetail(sveltos.ProfileDetailInput{
		Context:                  conn.ContextName(),
		Profile:                  profile,
		Summaries:                sumRead.Items,
		SummariesRead:            sumRead.ScopeRead,
		SveltosClusters:          scRead.Items,
		CAPIClusters:             capiRead.Items,
		Relationships:            rels,
		PinnedTarget:             pinnedTarget,
		Offset:                   opts.Offset,
		Limit:                    limit,
		Query:                    opts.Query,
		StateFilter:              opts.StateFilter,
		IncludeEvidence:          opts.IncludeEvidence,
		IncludePlanOverview:      opts.IncludePlanOverview,
		Configurations:           cfgRead.Items,
		ConfigurationsRead:       cfgRead.ScopeRead,
		Reports:                  repRead.Items,
		ReportsRead:              repRead.ScopeRead,
		ReportsFullRead:          reportsFullRead,
		ExplainTargets:           explainTargets,
		IncludeExplainCandidates: opts.IncludeExplainCandidates,
		ExplainCandidatesOnly:    explainCandidatesOnly,
		Sets:                     setsRead.Items,
		SetsRead:                 setsRead.ScopeRead,
		SiblingProfiles:          siblingRead.Items,
		SiblingProfilesRead:      siblingRead.ScopeRead,
		Coverage:                 coverage,
		ByteBudget:               sveltosProfileDetailByteBudget,
		Redact:                   redact,
		PlanRedact:               aicontext.RedactSecrets,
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
	var cpRead, pRead, sumRead sveltosKindRead
	var wg errgroup.Group
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return cpRead.errIfChanged()
	})
	wg.Go(func() error {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
		return pRead.errIfChanged()
	})
	wg.Go(func() error {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
		return sumRead.errIfChanged()
	})
	if wg.Wait() != nil || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}

	relatedCoverage = map[string]*resourceapi.Coverage{}
	if cpRead.Coverage != nil {
		relatedCoverage[sveltosKindClusterProfiles.Key] = CapCoverage(cpRead.Coverage, setLimit)
	}
	if pRead.Coverage != nil {
		relatedCoverage[sveltosKindProfiles.Key] = CapCoverage(pRead.Coverage, setLimit)
	}
	if sumRead.Coverage != nil {
		relatedCoverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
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

	out := sveltos.BuildClusterRows(sveltos.ClusterRowsInput{
		ClusterProfiles:     cpRead.Items,
		Profiles:            pRead.Items,
		Summaries:           sumRead.Items,
		SveltosClusters:     sveltosClusters,
		CAPIClusters:        capiClusters,
		ClusterProfilesRead: cpRead.ScopeRead,
		ProfilesRead:        pRead.ScopeRead,
		SummariesRead:       sumRead.ScopeRead,
		Redact:              redact,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return nil, nil, true
	}
	return out, relatedCoverage, false
}

// SveltosClusterRegistrationRead carries the registration object read result
// (if readable) or its absence classification and coverage gap for
// ReadSveltosClusterDetail.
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

// ReadSveltosClusterDetail evaluates single-cluster targeting profiles and
// registration connection verdict for a SveltosCluster or CAPI Cluster using
// the same readers and pkg/sveltos.BuildClusterDetail path as
// GET /api/sveltos/clusters/{type}/{namespace}/{name}.
func ReadSveltosClusterDetail(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
	registration SveltosClusterRegistrationRead,
	setLimit int,
	redact func(string) string,
) (detail sveltos.ClusterDetail, changed bool, err error) {
	return ReadSveltosClusterDetailWithOptions(
		ctx, readAuth, conn, started, startedDynamic, target, registration, setLimit, redact,
		SveltosClusterDetailOptions{},
	)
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
	var cpRead, pRead, sumRead sveltosKindRead
	var cfgRead sveltosClusterConfigRead
	var wg errgroup.Group
	wg.Go(func() error {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
		return cpRead.errIfChanged()
	})
	wg.Go(func() error {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, nsScope)
		return pRead.errIfChanged()
	})
	wg.Go(func() error {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, nsScope)
		return sumRead.errIfChanged()
	})
	if opts.IncludeApplied {
		wg.Go(func() error {
			cfgRead = readSveltosClusterConfiguration(ctx, readAuth, conn, started, startedDynamic, target)
			return cfgRead.errIfChanged()
		})
	}
	if wg.Wait() != nil || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}

	var setsRead, clusterSetsRead sveltosKindRead
	needClusterSets := (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && profilesHaveSetRefs(cpRead.Items)
	needSets := (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && profilesHaveSetRefs(pRead.Items)
	if needClusterSets || needSets {
		var setWG errgroup.Group
		if needClusterSets {
			setWG.Go(func() error {
				clusterSetsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSets, nil)
				return clusterSetsRead.errIfChanged()
			})
		}
		if needSets {
			setWG.Go(func() error {
				setsRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSets, nsScope)
				return setsRead.errIfChanged()
			})
		}
		if setWG.Wait() != nil || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ClusterDetail{}, true, nil
		}
	}

	explainRegUnreadable := false
	var explainRegCovKey string
	var explainRegCov *resourceapi.Coverage
	if (opts.IncludeNonTargeting || opts.IncludeTargetingExplanations) && auth.UserFromContext(ctx) != nil {
		regSpec := sveltosKindSveltosClusters
		if target.Group == sveltos.CAPIGroup && target.Kind == "Cluster" {
			regSpec = sveltosKindCAPIClusters
		}
		_, _, _, earlyCov, authChanged := authorizeSveltosKindList(
			ctx, readAuth, conn, started, startedDynamic, regSpec, nsScope,
		)
		if authChanged || !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltos.ClusterDetail{}, true, nil
		}
		if earlyCov != nil {
			explainRegUnreadable = true
			explainRegCovKey = regSpec.Key
			explainRegCov = earlyCov
		}
	}

	coverage := map[string]*resourceapi.Coverage{}
	if registration.CoverageKey != "" && registration.Coverage != nil {
		coverage[registration.CoverageKey] = CapCoverage(registration.Coverage, setLimit)
	}
	if explainRegCovKey != "" && explainRegCov != nil {
		coverage[explainRegCovKey] = CapCoverage(explainRegCov, setLimit)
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

	d, err := buildSveltosClusterDetail(sveltos.ClusterDetailInput{
		Context:                       conn.ContextName(),
		Target:                        target,
		Registration:                  registration.Object,
		RegistrationState:             registration.State,
		ClusterProfiles:               cpRead.Items,
		Profiles:                      pRead.Items,
		Summaries:                     sumRead.Items,
		ClusterProfilesRead:           cpRead.ScopeRead,
		ProfilesRead:                  pRead.ScopeRead,
		SummariesRead:                 sumRead.ScopeRead,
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
