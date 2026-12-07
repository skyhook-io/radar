package server

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
	var wg sync.WaitGroup
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
	})
	if len(scNS) > 0 {
		wg.Go(func() {
			scRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
		})
	}
	if len(capiNS) > 0 {
		wg.Go(func() {
			capiRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
		})
	}
	wg.Wait()
	if sumRead.Changed || scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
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

// SveltosProfileDetailOptions configures optional evidence and namespace scope
// for ReadSveltosProfileDetailWithOptions.
type SveltosProfileDetailOptions struct {
	RequestedNamespaces []string
	IncludeEvidence     bool
	IncludePlanOverview bool
	Offset              int
	Query               string
	StateFilter         sveltos.TargetState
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
	var sumRequested []string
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
	evidenceNS := sveltosProfileEvidenceNamespaces(profile, pinnedTarget, opts.RequestedNamespaces, opts.IncludeEvidence, opts.IncludePlanOverview)
	readReports := dryRun && (opts.IncludeEvidence || opts.IncludePlanOverview) && len(evidenceNS) > 0
	readConfigs := !dryRun && opts.IncludeEvidence && len(evidenceNS) > 0

	scNS, capiNS := sveltosRolloutRegistrationNamespaces([]*unstructured.Unstructured{profile}, sumRequested)
	var sumRead, cfgRead, repRead, scRead, capiRead sveltosKindRead
	var reportsFullRead sveltos.ScopeRead
	var wg sync.WaitGroup
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, sumRequested)
	})
	if len(scNS) > 0 {
		wg.Go(func() {
			scRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindSveltosClusters, scNS)
		})
	}
	if len(capiNS) > 0 {
		wg.Go(func() {
			capiRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindCAPIClusters, capiNS)
		})
	}
	if readConfigs {
		wg.Go(func() {
			cfgRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterConfigurations, evidenceNS)
		})
	}
	if readReports {
		wg.Go(func() {
			repRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterReports, evidenceNS)
		})
		wg.Go(func() {
			fullAllowed, _, _ := readAuth.partitionNamespacesByCanReadExact(ctx, sveltos.ConfigGroup, "clusterreports", "list", evidenceNS)
			fullSet := make(map[string]bool, len(fullAllowed))
			for _, ns := range fullAllowed {
				fullSet[ns] = true
			}
			reportsFullRead = sveltos.ScopeRead{
				Covers: func(ns string) bool { return fullSet[ns] },
			}
		})
	}
	wg.Wait()

	if sumRead.Changed || cfgRead.Changed || repRead.Changed || scRead.Changed || capiRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
	}
	if len(scNS) > 0 && scRead.Coverage != nil && scRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindSveltosClusters.Key] = CapCoverage(scRead.Coverage, setLimit)
	}
	if len(capiNS) > 0 && capiRead.Coverage != nil && capiRead.Coverage.Status != resourceapi.CoverageComplete {
		coverage[sveltosKindCAPIClusters.Key] = CapCoverage(capiRead.Coverage, setLimit)
	}
	if readConfigs && cfgRead.Coverage != nil {
		coverage[sveltosKindClusterConfigurations.Key] = CapCoverage(cfgRead.Coverage, setLimit)
	}
	if readReports && repRead.Coverage != nil {
		coverage[sveltosKindClusterReports.Key] = CapCoverage(repRead.Coverage, setLimit)
	}

	d, err := buildSveltosProfileDetail(sveltos.ProfileDetailInput{
		Context:             conn.ContextName(),
		Profile:             profile,
		Summaries:           sumRead.Items,
		SummariesRead:       sumRead.ScopeRead,
		SveltosClusters:     scRead.Items,
		CAPIClusters:        capiRead.Items,
		Relationships:       rels,
		PinnedTarget:        pinnedTarget,
		Offset:              opts.Offset,
		Limit:               limit,
		Query:               opts.Query,
		StateFilter:         opts.StateFilter,
		IncludeEvidence:     opts.IncludeEvidence,
		IncludePlanOverview: opts.IncludePlanOverview,
		Configurations:      cfgRead.Items,
		ConfigurationsRead:  cfgRead.ScopeRead,
		Reports:             repRead.Items,
		ReportsRead:         repRead.ScopeRead,
		ReportsFullRead:     reportsFullRead,
		Coverage:            coverage,
		ByteBudget:          sveltosProfileDetailByteBudget,
		Redact:              redact,
		PlanRedact:          aicontext.RedactSecrets,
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
	var wg sync.WaitGroup
	wg.Go(func() {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
	})
	wg.Go(func() {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, requested)
	})
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
	})
	wg.Wait()

	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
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

// SveltosClusterDetailOptions configures optional applied-object reads for
// ReadSveltosClusterDetailWithOptions.
type SveltosClusterDetailOptions struct {
	IncludeApplied bool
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
	var wg sync.WaitGroup
	wg.Go(func() {
		cpRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterProfiles, nil)
	})
	wg.Go(func() {
		pRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindProfiles, nsScope)
	})
	wg.Go(func() {
		sumRead = readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, nsScope)
	})
	if opts.IncludeApplied {
		wg.Go(func() {
			cfgRead = readSveltosClusterConfiguration(ctx, readAuth, conn, started, startedDynamic, target)
		})
	}
	wg.Wait()

	if cpRead.Changed || pRead.Changed || sumRead.Changed || cfgRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}

	coverage := map[string]*resourceapi.Coverage{}
	if registration.CoverageKey != "" && registration.Coverage != nil {
		coverage[registration.CoverageKey] = CapCoverage(registration.Coverage, setLimit)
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

	d, err := buildSveltosClusterDetail(sveltos.ClusterDetailInput{
		Context:             conn.ContextName(),
		Target:              target,
		Registration:        registration.Object,
		RegistrationState:   registration.State,
		ClusterProfiles:     cpRead.Items,
		Profiles:            pRead.Items,
		Summaries:           sumRead.Items,
		ClusterProfilesRead: cpRead.ScopeRead,
		ProfilesRead:        pRead.ScopeRead,
		SummariesRead:       sumRead.ScopeRead,
		IncludeApplied:      opts.IncludeApplied,
		Configuration:       cfgRead.Object,
		ConfigurationRead:   cfgRead.ScopeRead,
		Coverage:            coverage,
		ByteBudget:          sveltosClusterDetailByteBudget,
		Redact:              redact,
	})
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ClusterDetail{}, true, nil
	}
	if err != nil {
		return sveltos.ClusterDetail{}, false, err
	}
	return d, false, nil
}
