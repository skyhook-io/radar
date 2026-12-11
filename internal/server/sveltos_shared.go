package server

import (
	"context"
	"net/http"
	"sync"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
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
	UserNamespacesStatus func(ctx context.Context) (namespaces []string, failed bool)
	selectNamespaces     func(cache *k8s.ResourceCache, requested []string) (readscope.Selection, readreason.Code)
}

func (s *Server) sveltosReadAuth(r *http.Request) SveltosReadAuth {
	return SveltosReadAuth{
		CanReadDecision: func(_ context.Context, group, resource, namespace, verb string) (bool, bool) {
			return s.canReadDecision(r, group, resource, namespace, verb)
		},
		UserNamespacesStatus: func(_ context.Context) ([]string, bool) {
			return s.getUserNamespacesWithStatus(r, nil)
		},
		selectNamespaces: func(cache *k8s.ResourceCache, requested []string) (readscope.Selection, readreason.Code) {
			return s.requestNamespaceSelection(r, cache, requested)
		},
	}
}

func (a SveltosReadAuth) canReadDecision(ctx context.Context, group, resource, namespace, verb string) (bool, bool) {
	if a.CanReadDecision == nil {
		return true, true
	}
	return a.CanReadDecision(ctx, group, resource, namespace, verb)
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
	if a.selectNamespaces != nil {
		return a.selectNamespaces(cache, requested)
	}
	ceiling, failed := a.userNamespacesStatus(ctx)
	return selectSveltosNamespaces(cache, requested, readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}, sveltosNamespacePin(conn), !failed && ceiling == nil)
}

func sveltosNamespacePin(conn *k8s.Connection) *string {
	if !k8s.ForceNamespaceScope {
		return nil
	}
	pin := conn.NamespaceScopeTarget()
	return &pin
}

func selectSveltosNamespaces(cache *k8s.ResourceCache, requested []string, access readscope.NamespaceAccess, pin *string, canSeeAllNamespaces bool) (readscope.Selection, readreason.Code) {
	var missing []string
	// A cluster-wide kind grant does not establish visibility of every namespace.
	if canSeeAllNamespaces && requested != nil {
		missing = cache.KnownMissingNamespaces(requested)
	}
	return readscope.ResolveNamespaces(requested, access, pin, missing)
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
	sumRead := readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, requested)
	if sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.Overview{}, nil, true
	}

	sumCov := CapCoverage(sumRead.Coverage, setLimit)
	coverage := map[string]*resourceapi.Coverage{}
	if sumCov != nil {
		coverage[sveltosKindClusterSummaries.Key] = sumCov
	}
	installed := false
	if inst := sveltosInstalled(conn.Discovery()); inst != nil {
		installed = *inst
	}

	in := sveltos.OverviewInput{
		Context:         conn.ContextName(),
		Installed:       installed,
		Summaries:       sumRead.Items,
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
	if profile == nil {
		return sveltos.ProfileDetail{}, false, nil
	}
	var sumRequested []string
	if profile.GetKind() == "Profile" && profile.GetNamespace() != "" {
		sumRequested = []string{profile.GetNamespace()}
	}
	sumRead := readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, sveltosKindClusterSummaries, sumRequested)
	if sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltos.ProfileDetail{}, true, nil
	}

	coverage := map[string]*resourceapi.Coverage{}
	if sumRead.Coverage != nil {
		coverage[sveltosKindClusterSummaries.Key] = CapCoverage(sumRead.Coverage, setLimit)
	}

	d, err := sveltos.BuildProfileDetail(sveltos.ProfileDetailInput{
		Context:       conn.ContextName(),
		Profile:       profile,
		Summaries:     sumRead.Items,
		SummariesRead: sumRead.ScopeRead,
		Relationships: rels,
		PinnedTarget:  pinnedTarget,
		Limit:         limit,
		Coverage:      coverage,
		ByteBudget:    sveltosProfileDetailByteBudget,
		Redact:        redact,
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
	nsScope := []string{target.Namespace}
	var cpRead, pRead, sumRead sveltosKindRead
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
	wg.Wait()

	if cpRead.Changed || pRead.Changed || sumRead.Changed || !sveltosCacheUnchanged(conn, started, startedDynamic) {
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
