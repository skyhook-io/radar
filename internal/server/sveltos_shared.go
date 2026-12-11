package server

import (
	"context"
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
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
	return selectSveltosNamespaces(cache, requested, readscope.NamespaceAccess{Namespaces: ceiling, Checked: !failed}, sveltosNamespacePin(conn))
}

func sveltosNamespacePin(conn *k8s.Connection) *string {
	if !k8s.ForceNamespaceScope {
		return nil
	}
	pin := conn.NamespaceScopeTarget()
	return &pin
}

func selectSveltosNamespaces(cache *k8s.ResourceCache, requested []string, access readscope.NamespaceAccess, pin *string) (readscope.Selection, readreason.Code) {
	var missing []string
	if access.Checked && access.Namespaces == nil && requested != nil {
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
	ov := sveltos.BuildOverview(in)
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
