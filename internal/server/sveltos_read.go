package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/clusterid"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

var (
	sveltosDynamicSyncWait         = resourceListDynamicSyncWait
	sveltosShouldBypassDynamic     = k8s.ShouldBypassDynamicInformer
	sveltosDirectListLimit         = 25000
	sveltosOverviewByteBudget      = sveltos.DefaultByteBudget
	sveltosProfileDetailByteBudget = sveltos.DefaultByteBudget
	sveltosClusterDetailByteBudget = sveltos.DefaultByteBudget
	buildSveltosProfileDetail      = sveltos.BuildProfileDetail
	buildSveltosClusterDetail      = sveltos.BuildClusterDetail
)

type sveltosKindSpec struct {
	Key                   string
	Kind                  string
	Group                 string
	Resource              string
	ClusterScoped         bool
	RequirePerKindListSAR bool
	Stage                 readscope.AccessStage
}

var (
	sveltosKindClusterProfiles = sveltosKindSpec{
		Key:                   "clusterprofiles",
		Kind:                  "ClusterProfile",
		Group:                 sveltos.ConfigGroup,
		Resource:              "clusterprofiles",
		ClusterScoped:         true,
		RequirePerKindListSAR: true,
		Stage:                 readscope.StagePrimaryInventory,
	}
	sveltosKindProfiles = sveltosKindSpec{
		Key:                   "profiles",
		Kind:                  "Profile",
		Group:                 sveltos.ConfigGroup,
		Resource:              "profiles",
		RequirePerKindListSAR: true,
		Stage:                 readscope.StagePrimaryInventory,
	}
	sveltosKindSveltosClusters = sveltosKindSpec{
		Key:                   "sveltosclusters",
		Kind:                  "SveltosCluster",
		Group:                 sveltos.ClusterGroup,
		Resource:              "sveltosclusters",
		RequirePerKindListSAR: true,
		Stage:                 readscope.StageRegistrations,
	}
	sveltosKindSveltosClusterDestinations = sveltosKindSpec{
		Key:                   "destinations",
		Kind:                  "SveltosCluster",
		Group:                 sveltos.ClusterGroup,
		Resource:              "sveltosclusters",
		RequirePerKindListSAR: true,
		Stage:                 readscope.StageDestinations,
	}
	sveltosKindSveltosClusterRegistrations = sveltosKindSpec{
		Key:      "sveltosclusters",
		Kind:     "SveltosCluster",
		Group:    sveltos.ClusterGroup,
		Resource: "sveltosclusters",
		Stage:    readscope.StageRegistrations,
	}
	sveltosKindCAPIClusters = sveltosKindSpec{
		Key:                   "clusters",
		Kind:                  "Cluster",
		Group:                 sveltos.CAPIGroup,
		Resource:              "clusters",
		RequirePerKindListSAR: true,
		Stage:                 readscope.StageRegistrations,
	}
	sveltosKindClusterSummaries = sveltosKindSpec{
		Key:      "clustersummaries",
		Kind:     "ClusterSummary",
		Group:    sveltos.ConfigGroup,
		Resource: "clustersummaries",
		Stage:    readscope.StagePrimaryInventory,
	}
	sveltosKindClusterConfigurations = sveltosKindSpec{
		Key:      "clusterconfigurations",
		Kind:     "ClusterConfiguration",
		Group:    sveltos.ConfigGroup,
		Resource: "clusterconfigurations",
		Stage:    readscope.StageConfigurations,
	}
	sveltosKindClusterReports = sveltosKindSpec{
		Key:      "clusterreports",
		Kind:     "ClusterReport",
		Group:    sveltos.ConfigGroup,
		Resource: "clusterreports",
		Stage:    readscope.StageReportDetails,
	}
	sveltosKindSets = sveltosKindSpec{
		Key:                   "sets",
		Kind:                  "Set",
		Group:                 sveltos.ClusterGroup,
		Resource:              "sets",
		RequirePerKindListSAR: true,
		Stage:                 readscope.StagePrimaryInventory,
	}
	sveltosKindClusterSets = sveltosKindSpec{
		Key:                   "clustersets",
		Kind:                  "ClusterSet",
		Group:                 sveltos.ClusterGroup,
		Resource:              "clustersets",
		ClusterScoped:         true,
		RequirePerKindListSAR: true,
		Stage:                 readscope.StagePrimaryInventory,
	}
)

type sveltosKindRead struct {
	Items        []*unstructured.Unstructured
	Coverage     *resourceapi.Coverage
	ScopeRead    sveltos.ScopeRead
	ReportAccess *k8s.ReportNamespaceAccess
	Changed      bool
}

func neverCovers(string) bool { return false }

func zeroScopeReadWithCoverage(cov *resourceapi.Coverage) sveltos.ScopeRead {
	return sveltos.ScopeRead{
		Covers:  neverCovers,
		GapCode: gapCodeFromCoverage(cov),
	}
}

func gapCodeFromCoverage(cov *resourceapi.Coverage) func(string) readreason.Code {
	if cov == nil || len(cov.Gaps) == 0 {
		return nil
	}
	byNS := make(map[string]readreason.Code)
	var fallback readreason.Code
	for _, g := range cov.Gaps {
		if g.Code == "" {
			continue
		}
		if fallback == "" {
			fallback = g.Code
		}
		if g.Namespaces != nil {
			for _, ns := range g.Namespaces.Names {
				if ns != "" {
					if _, exists := byNS[ns]; !exists {
						byNS[ns] = g.Code
					}
				}
			}
		}
	}
	if len(byNS) == 0 && fallback == "" {
		return nil
	}
	return func(ns string) readreason.Code {
		if code, ok := byNS[ns]; ok {
			return code
		}
		return fallback
	}
}

func sveltosCacheUnchanged(conn *k8s.Connection, started *k8s.ResourceCache, startedDynamic *k8s.DynamicResourceCache) bool {
	if readCache(conn) != started {
		return false
	}
	if startedDynamic != nil {
		if conn.DynamicResourceCache() != startedDynamic || startedDynamic.IsStopped() {
			return false
		}
	}
	return true
}

func sveltosNamespaceReadFailure(dynamicCache *k8s.DynamicResourceCache, gvr schema.GroupVersionResource, namespace string, clusterScoped bool) *resourceReadFailure {
	var target []string
	if !clusterScoped && namespace != "" {
		target = []string{namespace}
	}
	plan := readplan.Dynamic(dynamicCache, gvr, target, clusterScoped)
	for _, part := range plan.Partitions {
		if part.Verdict.State != readplan.Readable {
			return dynamicPlanFailure(gvr.Resource, part.Verdict.Code)
		}
	}
	return nil
}

// readSveltosKind authorizes and lists one Sveltos dynamic kind, producing
// both the uncapped ScopeRead predicate and the projected resourceapi.Coverage.
// Cached informers are read in-process without the 25k raw-JSON wire cap so
// pkg/sveltos can compute exact counts and apply its 2 MiB byte budget; direct
// reads degrade ErrResourceListTooLarge into a list_too_large coverage gap.
func (s *Server) readSveltosKind(
	r *http.Request,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	requested []string,
) sveltosKindRead {
	return readSveltosKindWithAuth(r.Context(), s.sveltosReadAuth(r), conn, started, startedDynamic, spec, requested)
}

// sveltosKindConfirmedAbsent reports true only when CRD discovery has completed
// cleanly without partial errors for spec.Group and the kind is not installed.
func sveltosKindConfirmedAbsent(conn *k8s.Connection, startedDynamic *k8s.DynamicResourceCache, spec sveltosKindSpec) bool {
	if conn == nil || startedDynamic == nil {
		return false
	}
	disc := conn.Discovery()
	if disc == nil || startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return false
	}
	if _, found := disc.GetGVRWithGroup(spec.Resource, spec.Group); found {
		return false
	}
	return !disc.GroupHadPartialDiscovery(spec.Group)
}

func readSveltosKindWithAuth(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	requested []string,
) sveltosKindRead {
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltosKindRead{Changed: true}
	}
	// Skip CAPI permission checks completely when discovery confirms Cluster API
	// is not installed on this cluster.
	if spec.Group == sveltos.CAPIGroup && sveltosKindConfirmedAbsent(conn, startedDynamic, spec) {
		scope := resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
		var named []string
		if requested != nil {
			named = slices.Compact(slices.Sorted(slices.Values(slices.Clone(requested))))
			scope = resourceapi.Scope{
				Type:       resourceapi.ScopeNamespaces,
				Namespaces: &resourceapi.NameSet{Count: len(named), Names: named},
			}
		}
		return sveltosKindRead{
			Coverage: &resourceapi.Coverage{
				Status: resourceapi.CoverageComplete,
				Scope:  scope,
			},
			ScopeRead: sveltos.ScopeRead{
				Complete: requested == nil,
				Covers: func(ns string) bool {
					return ns != "" && (requested == nil || slices.Contains(named, ns))
				},
			},
		}
	}

	target, namespaces, scopeAll, earlyCov, reportAccess, changed := authorizeSveltosKindList(ctx, readAuth, conn, started, startedDynamic, spec, requested)
	if changed {
		return sveltosKindRead{Changed: true}
	}
	if earlyCov != nil {
		return sveltosKindRead{Coverage: earlyCov, ScopeRead: zeroScopeReadWithCoverage(earlyCov), ReportAccess: reportAccess}
	}

	res := collectSveltosDynamicList(ctx, conn, started, startedDynamic, spec, target, namespaces, scopeAll)
	res.ReportAccess = reportAccess
	if reportAccess != nil && (reportAccess.ClusterWideExactUnchecked || len(reportAccess.StructureOnly) > 0) {
		if len(res.Items) > 0 || (res.Coverage != nil && res.Coverage.Status == resourceapi.CoverageComplete) {
			if res.Coverage == nil {
				res.Coverage = &resourceapi.Coverage{
					Status: resourceapi.CoveragePartial,
					Scope:  target.scope(),
				}
			}
			res.Coverage.Status = resourceapi.CoveragePartial
			res.Coverage.Gaps = append(res.Coverage.Gaps, resourceapi.Gap{
				Code:       readreason.UserPermissionCheckFailed,
				Namespaces: resourceapi.UnknownNames(),
			})
		}
	}
	return res
}

func authorizeSveltosKindList(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	requested []string,
) (target listTarget, namespaces []string, scopeAll bool, earlyCov *resourceapi.Coverage, reportAccess *k8s.ReportNamespaceAccess, changed bool) {
	if spec.ClusterScoped {
		target = listTarget{clusterScoped: true}
		allowed, _, unchecked := readAuth.clusterFirstCanRead(ctx, spec.Group, spec.Resource, "list", spec.Stage, nil)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return target, nil, false, nil, nil, true
		}
		if allowed != nil {
			code := readreason.UserForbidden
			if len(unchecked) > 0 {
				code = readreason.UserPermissionCheckFailed
			}
			cov := &resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeCluster},
				Gaps:   []resourceapi.Gap{{Code: code}},
			}
			return target, nil, false, cov, nil, false
		}
		return target, nil, false, nil, nil, false
	}

	if spec.RequirePerKindListSAR && auth.UserFromContext(ctx) != nil {
		t, ns, sa, ec, ch := authorizeSveltosPerKindNamespacedList(ctx, readAuth, conn, started, startedDynamic, spec, requested)
		return t, ns, sa, ec, nil, ch
	}

	selection, selCode := readAuth.namespaceSelection(ctx, conn, started, requested)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return listTarget{}, nil, false, nil, nil, true
	}
	target = listTarget{
		namespaces: selection.Namespaces,
		named:      selection.Named,
		explicit:   selection.Named != nil,
		narrowedBy: selection.NarrowedBy,
	}
	for _, gap := range selection.Gaps {
		target.gaps = append(target.gaps, gapOf(gap.Code, gap.Namespaces))
	}

	if selCode != "" {
		gaps := append(slices.Clone(target.gaps), resourceapi.Gap{Code: selCode})
		cov := &resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      target.scope(),
			NarrowedBy: target.narrowedBy,
			Gaps:       target.placeGaps(gaps, nil),
		}
		return target, nil, false, cov, nil, false
	}

	if spec.Group == sveltos.ConfigGroup && spec.Resource == "clusterreports" {
		access := k8s.EvaluateClusterReportAccessNamespaces(ctx, readAuth.reportAccessChecker(ctx), target.namespaces, "list")
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return target, nil, false, nil, nil, true
		}
		if len(access.Unchecked) > 0 || access.ClusterWideExactUnchecked || len(access.StructureOnly) > 0 {
			markRequestAuthNonReusable(ctx)
		}
		reportAccess = &access
		if target.namespaces == nil {
			if access.Allowed != nil {
				code := readreason.UserForbidden
				if len(access.Unchecked) > 0 {
					code = readreason.UserPermissionCheckFailed
				}
				cov := &resourceapi.Coverage{
					Status:     resourceapi.CoveragePartial,
					Scope:      target.scope(),
					NarrowedBy: target.narrowedBy,
					Gaps:       target.placeGaps([]resourceapi.Gap{{Code: code}}, nil),
				}
				return target, nil, false, cov, reportAccess, false
			}
		} else if len(target.namespaces) > 0 {
			var kindGaps []resourceapi.Gap
			if len(access.Denied) > 0 {
				kindGaps = append(kindGaps, gapOf(readreason.UserForbidden, access.Denied))
			}
			if len(access.Unchecked) > 0 {
				kindGaps = append(kindGaps, gapOf(readreason.UserPermissionCheckFailed, access.Unchecked))
			}
			target = target.withGaps(kindGaps)
			target.namespaces = access.Allowed
		}
	} else if resourceGroup, exactResource := k8s.ExactNamespaceAccessResource(conn.Discovery(), spec.Resource, spec.Group); exactResource != "" && auth.UserFromContext(ctx) != nil {
		if target.namespaces == nil {
			allowed, _, unchecked := readAuth.clusterFirstCanRead(ctx, resourceGroup, exactResource, "list", spec.Stage, nil)
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				return target, nil, false, nil, nil, true
			}
			if allowed != nil {
				code := readreason.UserForbidden
				if len(unchecked) > 0 {
					code = readreason.UserPermissionCheckFailed
				}
				cov := &resourceapi.Coverage{
					Status:     resourceapi.CoveragePartial,
					Scope:      target.scope(),
					NarrowedBy: target.narrowedBy,
					Gaps:       target.placeGaps([]resourceapi.Gap{{Code: code}}, nil),
				}
				return target, nil, false, cov, nil, false
			}
		} else if len(target.namespaces) > 0 {
			allowed, denied, unchecked := readAuth.clusterFirstCanRead(ctx, resourceGroup, exactResource, "list", spec.Stage, target.namespaces)
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				return target, nil, false, nil, nil, true
			}
			var kindGaps []resourceapi.Gap
			if len(denied) > 0 {
				kindGaps = append(kindGaps, gapOf(readreason.UserForbidden, denied))
			}
			if len(unchecked) > 0 {
				kindGaps = append(kindGaps, gapOf(readreason.UserPermissionCheckFailed, unchecked))
			}
			target = target.withGaps(kindGaps)
			target.namespaces = allowed
		}
	}

	if target.namespaces != nil && len(target.namespaces) == 0 {
		gaps := slices.Clone(target.gaps)
		if len(gaps) == 0 {
			gaps = []resourceapi.Gap{{Code: readreason.UserNoNamespaceAccess}}
		}
		cov := &resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      target.scope(),
			NarrowedBy: target.narrowedBy,
			Gaps:       target.placeGaps(gaps, nil),
		}
		return target, nil, false, cov, reportAccess, false
	}

	return target, target.namespaces, false, nil, reportAccess, false
}

// authorizeSveltosPerKindNamespacedList enforces per-kind `list` SAR on
// namespaced registration sources (SveltosCluster and Profile), matching
// readWorkspaceKind's gate: namespace visibility (e.g. `list pods`) does not
// imply registration visibility, and unscoped reads never disclose hidden
// namespace names.
func authorizeSveltosPerKindNamespacedList(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	requested []string,
) (target listTarget, namespaces []string, scopeAll bool, earlyCov *resourceapi.Coverage, changed bool) {
	var pin *string
	if k8s.ForceNamespaceScope {
		p := conn.NamespaceScopeTarget()
		pin = &p
	}

	clusterAllowedSlice, _, clusterUncheckedSlice := readAuth.clusterFirstCanRead(ctx, spec.Group, spec.Resource, "list", spec.Stage, nil)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return listTarget{}, nil, false, nil, true
	}
	clusterAllowed := clusterAllowedSlice == nil
	clusterChecked := len(clusterUncheckedSlice) == 0

	if clusterAllowed {
		var missing []string
		if requested != nil {
			ceiling, failed := readAuth.userNamespacesStatus(ctx)
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				return listTarget{}, nil, false, nil, true
			}
			// KnownMissingNamespaces is consulted only for callers who can see
			// every namespace so hidden namespaces never disclose existence.
			if !failed && ceiling == nil {
				missing = started.KnownMissingNamespaces(requested)
			}
		}
		selection, selCode := readscope.ResolveNamespaces(requested, readscope.NamespaceAccess{Checked: true}, pin, missing)
		target = listTarget{
			namespaces: selection.Namespaces,
			named:      selection.Named,
			explicit:   selection.Named != nil,
			narrowedBy: selection.NarrowedBy,
		}
		for _, gap := range selection.Gaps {
			target.gaps = append(target.gaps, gapOf(gap.Code, gap.Namespaces))
		}
		if selCode != "" || (target.namespaces != nil && len(target.namespaces) == 0) {
			gaps := slices.Clone(target.gaps)
			if selCode != "" {
				gaps = append(gaps, resourceapi.Gap{Code: selCode})
			}
			if len(gaps) == 0 {
				gaps = []resourceapi.Gap{{Code: readreason.OutsideNamespacePin}}
			}
			cov := &resourceapi.Coverage{
				Status:     resourceapi.CoveragePartial,
				Scope:      target.scope(),
				NarrowedBy: target.narrowedBy,
				Gaps:       target.placeGaps(gaps, nil),
			}
			return target, nil, false, cov, false
		}
		return target, target.namespaces, false, nil, false
	}

	// Cluster-wide list denied or errored: fall back to budgeted per-namespace
	// list SARs so usable namespace-level grants still succeed.
	checkNamespaces := func(nsList []string) (allowed, denied, unchecked []string) {
		var cached func(string) (bool, bool)
		if readAuth.CachedDecision != nil {
			cached = func(ns string) (bool, bool) {
				return readAuth.CachedDecision(spec.Group, spec.Resource, ns, "list")
			}
		}
		consume := readAuth.ensureBudget().StageConsumer(spec.Stage)
		allowed, unchecked = readscope.BudgetedNamespaceAccessWith(ctx, nsList, consume, cached, func(ns string) (bool, bool) {
			return readAuth.canReadExactDecision(ctx, spec.Group, spec.Resource, ns, "list")
		})
		if len(unchecked) > 0 {
			markRequestAuthNonReusable(ctx)
		}
		decided := make(map[string]bool, len(allowed)+len(unchecked))
		for _, ns := range allowed {
			decided[ns] = true
		}
		for _, ns := range unchecked {
			decided[ns] = true
		}
		for _, ns := range nsList {
			if !decided[ns] {
				denied = append(denied, ns)
			}
		}
		slices.Sort(denied)
		return allowed, denied, unchecked
	}

	if requested != nil {
		named := slices.Compact(slices.Sorted(slices.Values(slices.Clone(requested))))
		allowed, denied, unchecked := checkNamespaces(named)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return listTarget{}, nil, false, nil, true
		}
		var gaps []resourceapi.Gap
		if len(denied) > 0 {
			gaps = append(gaps, gapOf(readreason.UserForbidden, denied))
		}
		if len(unchecked) > 0 {
			gaps = append(gaps, gapOf(readreason.UserPermissionCheckFailed, unchecked))
		}
		readable := allowed
		if pin != nil {
			var inPin, outPin []string
			for _, ns := range allowed {
				if *pin != "" && ns == *pin {
					inPin = append(inPin, ns)
				} else {
					outPin = append(outPin, ns)
				}
			}
			readable = inPin
			if len(outPin) > 0 {
				gaps = append(gaps, gapOf(readreason.OutsideNamespacePin, outPin))
			}
		}
		target = listTarget{
			explicit:   true,
			named:      named,
			namespaces: readable,
			gaps:       gaps,
		}
		if len(readable) == 0 {
			cov := &resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  target.scope(),
				Gaps:   target.placeGaps(target.gaps, nil),
			}
			return target, nil, false, cov, false
		}
		return target, readable, false, nil, false
	}

	// Unscoped read with cluster-wide list denied or errored: check ONLY
	// caller-authorized candidate namespaces so authorization work never scales
	// with invisible namespaces and never discloses hidden namespace names.
	var narrowedBy []resourceapi.Narrowing
	var candidates []string
	if pin != nil {
		narrowedBy = append(narrowedBy, resourceapi.NarrowedByNamespacePin)
		if *pin != "" {
			candidates = []string{*pin}
		}
	} else {
		ceiling, failed := readAuth.userNamespacesStatus(ctx)
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return listTarget{}, nil, false, nil, true
		}
		if failed {
			markRequestAuthNonReusable(ctx)
			cov := &resourceapi.Coverage{
				Status:     resourceapi.CoveragePartial,
				Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				NarrowedBy: narrowedBy,
				Gaps:       []resourceapi.Gap{{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.AllNames()}},
			}
			return listTarget{}, nil, false, cov, false
		}
		if ceiling != nil {
			candidates = ceiling
		} else {
			candidates = namespaceNamesInCache(started)
		}
	}
	if len(candidates) == 0 {
		code := readreason.UserForbidden
		if !clusterChecked {
			code = readreason.UserPermissionCheckFailed
		}
		cov := &resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			NarrowedBy: narrowedBy,
			Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
		}
		return listTarget{}, nil, false, cov, false
	}

	allowed, denied, unchecked := checkNamespaces(candidates)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return listTarget{}, nil, false, nil, true
	}

	// Without a pin, an errored cluster-wide SAR leaves any scope outside the
	// checked candidates unanswered.
	clusterUnanswered := !clusterChecked && pin == nil

	if len(allowed) == 0 {
		var gaps []resourceapi.Gap
		switch {
		case len(unchecked) == 0 && !clusterUnanswered:
			gaps = []resourceapi.Gap{{Code: readreason.UserForbidden, Namespaces: resourceapi.AllNames()}}
		case len(denied) == 0:
			gaps = []resourceapi.Gap{{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.AllNames()}}
		default:
			gaps = []resourceapi.Gap{
				{Code: readreason.UserForbidden, Namespaces: resourceapi.UnknownNames()},
				{Code: readreason.UserPermissionCheckFailed, Namespaces: resourceapi.UnknownNames()},
			}
		}
		cov := &resourceapi.Coverage{
			Status:     resourceapi.CoveragePartial,
			Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			NarrowedBy: narrowedBy,
			Gaps:       gaps,
		}
		return listTarget{}, nil, false, cov, false
	}

	// Cluster-wide list was denied (or some candidate namespaces were denied),
	// so the result is narrowed by user_access.
	if clusterChecked || len(denied) > 0 {
		narrowedBy = append(narrowedBy, resourceapi.NarrowedByUserAccess)
	}
	target = listTarget{
		namespaces: allowed,
		narrowedBy: narrowedBy,
	}
	if len(unchecked) > 0 || clusterUnanswered {
		target.gaps = append(target.gaps, resourceapi.Gap{
			Code:       readreason.UserPermissionCheckFailed,
			Namespaces: resourceapi.UnknownNames(),
		})
		return target, allowed, true, nil, false
	}
	return target, allowed, false, nil, false
}

func collectSveltosDynamicList(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	target listTarget,
	namespaces []string,
	scopeAll bool,
) sveltosKindRead {
	dynamicCache, gvr, err := dynamicReadHandles(conn, started, spec.Resource, spec.Group)
	if err != nil {
		if !sveltosCacheUnchanged(conn, started, startedDynamic) {
			return sveltosKindRead{Changed: true}
		}
		if errors.Is(err, k8s.ErrUnknownDynamicKind) {
			return sveltosMissingKindResult(conn, target, scopeAll, spec.Group)
		}
		if errors.Is(err, k8s.ErrDynamicNotReady) {
			return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: readreason.KindSyncPending}})
		}
		failure := collectionFailure(spec.Resource, err)
		return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: failure.code}})
	}

	current := func() bool {
		return readCache(conn) == started && dynamicCache == conn.DynamicResourceCache() && !dynamicCache.IsStopped()
	}
	if !current() {
		return sveltosKindRead{Changed: true}
	}

	direct := sveltosShouldBypassDynamic(gvr)
	targets := namespaces
	var collected, unanswered []string
	var unansweredCode readreason.Code
	var unknownGaps []resourceapi.Gap

	if namespaces == nil {
		if direct {
			items, listErr := dynamicCache.ListDirectBounded(ctx, gvr, "", sveltosDirectListLimit)
			if !current() {
				return sveltosKindRead{Changed: true}
			}
			if listErr == nil {
				return sveltosCompleteResult(target, scopeAll, items, nil, nil)
			}
			if errors.Is(listErr, k8score.ErrResourceListTooLarge) {
				return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: readreason.ListTooLarge}})
			}
			if !apierrors.IsForbidden(listErr) || spec.ClusterScoped {
				failure := collectionFailure(gvr.Resource, listErr)
				return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: failure.code}})
			}
			targets = dynamicCache.FallbackNamespaces()
		} else {
			items, settled, listErr := readCachedDynamicList(dynamicCache, gvr, "", func(first bool) ([]*unstructured.Unstructured, error) {
				if first {
					return dynamicCache.ListBlockingReadOnlyContext(ctx, gvr, "", sveltosDynamicSyncWait)
				}
				return dynamicCache.ListReadOnlyContext(ctx, gvr, "")
			})
			if !current() {
				return sveltosKindRead{Changed: true}
			}
			if listErr == nil && settled {
				if failure := sveltosNamespaceReadFailure(dynamicCache, gvr, "", spec.ClusterScoped); failure == nil {
					return sveltosCompleteResult(target, scopeAll, items, nil, nil)
				} else if spec.ClusterScoped || dynamicCache.Observation(gvr).Scope != k8score.DynamicObservationScopeExplicitNamespaces {
					return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: failure.code}})
				}
			}
			observation := dynamicCache.Observation(gvr)
			if spec.ClusterScoped || observation.Scope != k8score.DynamicObservationScopeExplicitNamespaces {
				if listErr != nil {
					retryErr := probeRetryFailure(dynamicCache, gvr, listErr)
					var failure *resourceReadFailure
					if !errors.As(retryErr, &failure) {
						failure = collectionFailure(gvr.Resource, retryErr)
					}
					return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: failure.code}})
				}
				failure := sveltosNamespaceReadFailure(dynamicCache, gvr, "", spec.ClusterScoped)
				if failure == nil {
					failure = dynamicPlanFailure(gvr.Resource, readreason.KindSyncPending)
				}
				return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: failure.code}})
			}
			targets = observation.Namespaces
			unanswered = observation.UnansweredNamespaces
			facts := readplan.Dynamic(dynamicCache, gvr, nil, spec.ClusterScoped)
			for _, part := range facts.Partitions {
				if part.Verdict.State == readplan.Gap && part.Extent == readplan.UnknownNamespaces {
					unknownGaps = append(unknownGaps, partitionGap(part))
				}
				if part.Verdict.State == readplan.Gap && slices.ContainsFunc(part.Namespaces, func(ns string) bool { return slices.Contains(unanswered, ns) }) {
					unansweredCode = part.Verdict.Code
				}
			}
			if listErr != nil && len(unknownGaps) == 0 && !apierrors.IsForbidden(listErr) {
				unknownGaps = append(unknownGaps, resourceapi.Gap{
					Code:       collectionFailure(gvr.Resource, listErr).code,
					Namespaces: resourceapi.UnknownNames(),
				})
			}
		}
		collected = slices.Compact(slices.Sorted(slices.Values(slices.Concat(targets, unanswered))))
	}

	targets = slices.Compact(slices.Sorted(slices.Values(targets)))
	listCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var mu sync.Mutex
	var rows []*unstructured.Unstructured
	read := []string{}
	failures := make(map[readreason.Code][]string)

	var groupReads errgroup.Group
	groupReads.SetLimit(8)
	for _, namespace := range targets {
		groupReads.Go(func() error {
			var items []*unstructured.Unstructured
			var readErr error
			if listCtx.Err() != nil {
				readErr = collectionFailure(gvr.Resource, listCtx.Err())
			} else if direct {
				items, readErr = dynamicCache.ListDirectBounded(listCtx, gvr, namespace, sveltosDirectListLimit)
			} else {
				var settled bool
				items, settled, readErr = readCachedDynamicList(dynamicCache, gvr, namespace, func(first bool) ([]*unstructured.Unstructured, error) {
					if first {
						return dynamicCache.ListBlockingReadOnlyContext(listCtx, gvr, namespace, sveltosDynamicSyncWait)
					}
					return dynamicCache.ListReadOnlyContext(listCtx, gvr, namespace)
				})
				if readErr == nil {
					if failure := sveltosNamespaceReadFailure(dynamicCache, gvr, namespace, false); failure != nil {
						readErr = failure
					} else if !settled {
						readErr = dynamicPlanFailure(gvr.Resource, readreason.KindSyncPending)
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if readErr != nil {
				var failure *resourceReadFailure
				if errors.Is(readErr, k8score.ErrResourceListTooLarge) {
					failure = readFailuref(readreason.ListTooLarge, "too many resources")
				} else if !errors.As(readErr, &failure) {
					failure = collectionFailure(gvr.Resource, readErr)
				}
				failures[failure.code] = append(failures[failure.code], namespace)
				return nil
			}
			read = append(read, namespace)
			rows = append(rows, items...)
			return nil
		})
	}
	_ = groupReads.Wait()
	if !current() {
		return sveltosKindRead{Changed: true}
	}

	var uncovered []string
	if !target.explicit && !spec.ClusterScoped && len(read) > 0 {
		for _, code := range []readreason.Code{readreason.RadarNamespaceNotCollected, readreason.RadarForbidden} {
			uncovered = append(uncovered, failures[code]...)
			delete(failures, code)
		}
		if collected != nil {
			collected = slices.DeleteFunc(collected, func(ns string) bool { return slices.Contains(uncovered, ns) })
		}
	}
	narrowed := collected != nil || len(uncovered) > 0
	if len(unanswered) > 0 {
		if unansweredCode == "" {
			unansweredCode = readreason.KindSyncPending
		}
		failures[unansweredCode] = append(failures[unansweredCode], unanswered...)
	}

	gaps := unknownGaps
	for _, code := range slices.Sorted(maps.Keys(failures)) {
		gaps = append(gaps, gapOf(code, failures[code]))
	}
	if len(read) == 0 {
		if len(gaps) == 0 {
			gaps = []resourceapi.Gap{{Code: readreason.RadarNamespaceNotCollected}}
		}
		return sveltosGapOnlyResult(target, scopeAll, gaps)
	}

	if narrowed {
		target = target.narrowedByCollection(collected, uncovered)
	}
	if !narrowed && len(failures) == 0 && namespaces == nil {
		read = nil
	}
	slices.Sort(read)
	return sveltosCompleteResult(target, scopeAll, rows, read, gaps)
}

func sveltosMissingKindResult(conn *k8s.Connection, target listTarget, scopeAll bool, group string) sveltosKindRead {
	dc := conn.DynamicResourceCache()
	disc := conn.Discovery()
	if dc == nil || disc == nil || dc.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: readreason.KindSyncPending}})
	}
	if disc.GroupHadPartialDiscovery(group) {
		return sveltosGapOnlyResult(target, scopeAll, []resourceapi.Gap{{Code: readreason.ReadError}})
	}
	// Discovery completed cleanly without this CRD: zero instances exist in scope.
	return sveltosCompleteResult(target, scopeAll, nil, nil, nil)
}

func sveltosGapOnlyResult(target listTarget, scopeAll bool, gaps []resourceapi.Gap) sveltosKindRead {
	allGaps := append(slices.Clone(target.gaps), gaps...)
	scope := target.scope()
	if scopeAll && !target.clusterScoped {
		scope = resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	}
	placed := target.placeGaps(allGaps, nil)
	// When scopeAll widened Scope from a subset to all_namespaces with multiple
	// gaps, make sure no gap claims ExtentAll alongside another gap.
	if len(placed) > 1 {
		for i := range placed {
			if placed[i].Namespaces != nil && placed[i].Namespaces.Extent == resourceapi.ExtentAll {
				placed[i].Namespaces = resourceapi.UnknownNames()
			}
		}
	}
	cov := &resourceapi.Coverage{
		Status:     resourceapi.CoveragePartial,
		Scope:      scope,
		NarrowedBy: target.narrowedBy,
		Gaps:       placed,
	}
	return sveltosKindRead{Coverage: cov, ScopeRead: zeroScopeReadWithCoverage(cov)}
}

func sveltosCompleteResult(target listTarget, scopeAll bool, rows []*unstructured.Unstructured, read []string, gaps []resourceapi.Gap) sveltosKindRead {
	cov := target.coverage(read, gaps)
	if scopeAll && !target.clusterScoped {
		cov.Scope = resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
		if len(cov.Gaps) > 0 {
			cov.Status = resourceapi.CoveragePartial
		}
	}
	sr := buildUncappedScopeRead(target, read, &cov, scopeAll)
	return sveltosKindRead{
		Items:     rows,
		Coverage:  &cov,
		ScopeRead: sr,
	}
}

func buildUncappedScopeRead(target listTarget, read []string, cov *resourceapi.Coverage, scopeAll bool) sveltos.ScopeRead {
	gapCode := gapCodeFromCoverage(cov)
	if cov == nil || cov.Read == nil {
		return sveltos.ScopeRead{Covers: neverCovers, GapCode: gapCode}
	}
	noGaps := cov.Status == resourceapi.CoverageComplete && len(cov.Gaps) == 0
	unnarrowed := len(cov.NarrowedBy) == 0
	if target.clusterScoped {
		return sveltos.ScopeRead{
			Complete:        noGaps && unnarrowed,
			ClusterComplete: noGaps,
			Covers:          neverCovers,
			GapCode:         gapCode,
		}
	}
	if !scopeAll && read == nil && target.namespaces == nil {
		if !noGaps || !unnarrowed {
			return sveltos.ScopeRead{Covers: neverCovers, GapCode: gapCode}
		}
		return sveltos.ScopeRead{
			Complete: true,
			Covers:   func(ns string) bool { return ns != "" },
			GapCode:  gapCode,
		}
	}
	readNS := read
	if readNS == nil {
		readNS = target.namespaces
	}
	if len(readNS) == 0 {
		return sveltos.ScopeRead{Covers: neverCovers, GapCode: gapCode}
	}
	covered := make(map[string]bool, len(readNS))
	for _, ns := range readNS {
		if ns != "" {
			covered[ns] = true
		}
	}
	return sveltos.ScopeRead{
		Covers:  func(ns string) bool { return covered[ns] },
		GapCode: gapCode,
	}
}

// --- Destination identity resolution (for GET /api/sveltos/overview?include=destinations) ---

type sveltosDestinationTarget struct {
	key                      sveltos.TargetKey
	pullMode                 bool
	endpoint                 string
	caSecretName             string
	workloadIdentityInsecure bool
	secretName               string
	secretKey                string
}

func sveltosRegisteredTarget(obj *unstructured.Unstructured) sveltosDestinationTarget {
	t := sveltosDestinationTarget{
		key: sveltos.TargetKey{
			Group:     sveltos.ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: obj.GetNamespace(),
			Name:      obj.GetName(),
		},
	}
	t.pullMode, _, _ = unstructured.NestedBool(obj.Object, "spec", "pullMode")
	t.endpoint, _, _ = unstructured.NestedString(obj.Object, "spec", "workloadIdentity", "endpoint")
	t.caSecretName, _, _ = unstructured.NestedString(obj.Object, "spec", "workloadIdentity", "caSecretRef", "name")
	t.workloadIdentityInsecure, _, _ = unstructured.NestedBool(obj.Object, "spec", "workloadIdentity", "insecureSkipTLSVerify")
	t.secretName, _, _ = unstructured.NestedString(obj.Object, "spec", "kubeconfigName")
	t.secretKey, _, _ = unstructured.NestedString(obj.Object, "spec", "kubeconfigKeyName")
	if t.secretName == "" {
		t.secretName = t.key.Name + "-sveltos-kubeconfig"
	}
	return t
}

// readSveltosKindImplicitWithAuth reads internally discovered namespaces
// (active-wave holders, DryRun reports, rollout registrations) under caller
// authorization without reporting those internally discovered namespace names
// as caller-named scopes or leaking denied namespace names in Coverage.
func readSveltosKindImplicitWithAuth(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	spec sveltosKindSpec,
	implicitNS []string,
) sveltosKindRead {
	res := readSveltosKindWithAuth(ctx, readAuth, conn, started, startedDynamic, spec, implicitNS)
	if res.Changed || res.Coverage == nil {
		return res
	}
	res.Coverage = anonymizeImplicitCoverage(res.Coverage)
	return res
}

// anonymizeImplicitCoverage converts an internally discovered namespace read's
// coverage into an anonymous scope/gap representation so profile-derived
// namespaces are never reported as caller-named scopes or named in gaps.
func anonymizeImplicitCoverage(cov *resourceapi.Coverage) *resourceapi.Coverage {
	if cov == nil {
		return nil
	}
	out := &resourceapi.Coverage{
		Status:     cov.Status,
		Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		NarrowedBy: slices.Clone(cov.NarrowedBy),
	}
	if cov.Read != nil {
		out.Read = &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	}
	if len(cov.Gaps) > 0 {
		seenCode := make(map[readreason.Code]bool, len(cov.Gaps))
		gaps := make([]resourceapi.Gap, 0, len(cov.Gaps))
		for _, g := range cov.Gaps {
			if g.Code == "" || seenCode[g.Code] {
				continue
			}
			seenCode[g.Code] = true
			gaps = append(gaps, resourceapi.Gap{
				Code:       g.Code,
				Namespaces: resourceapi.UnknownNames(),
			})
		}
		out.Gaps = gaps
	}
	return out
}

// SveltosTargetVisibility describes a caller's target-namespace visibility
// (pin ∩ requested ∩ caller-visible namespaces) shared by REST and MCP.
type SveltosTargetVisibility struct {
	Allowed       func(ns string) bool
	AllNamespaces bool
	CheckFailed   bool
}

// CallerAllowed returns nil when the caller has unrestricted cluster-wide
// target-namespace visibility, or the visibility predicate otherwise.
func (v SveltosTargetVisibility) CallerAllowed() func(string) bool {
	if v.AllNamespaces {
		return nil
	}
	return v.Allowed
}

// SveltosTargetNamespaceVisibility computes pin ∩ ?namespaces= ∩ caller
// namespace visibility so every derived Sveltos route (overview, join-inventory,
// profile detail, cluster detail, MCP diagnose) projects target membership
// through the same boundary before building rows, counts, reasons, or revisions.
func SveltosTargetNamespaceVisibility(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	requested []string,
) SveltosTargetVisibility {
	pinActive := k8s.ForceNamespaceScope
	pin := ""
	if pinActive && conn != nil {
		pin = conn.NamespaceScopeTarget()
	}

	authenticated := auth.UserFromContext(ctx) != nil
	var ceiling []string
	var ceilingFailed bool
	if authenticated {
		ceiling, ceilingFailed = readAuth.userNamespacesStatus(ctx)
		if ceilingFailed {
			markRequestAuthNonReusable(ctx)
		}
	}

	allVisible := !pinActive && requested == nil && (!authenticated || (!ceilingFailed && ceiling == nil))
	var allowedSet map[string]bool
	if authenticated && !ceilingFailed && ceiling != nil {
		allowedSet = make(map[string]bool, len(ceiling))
		for _, ns := range ceiling {
			allowedSet[ns] = true
		}
	}
	var requestedSet map[string]bool
	if requested != nil {
		requestedSet = make(map[string]bool, len(requested))
		for _, ns := range requested {
			requestedSet[ns] = true
		}
	}

	return SveltosTargetVisibility{
		AllNamespaces: allVisible,
		CheckFailed:   ceilingFailed,
		Allowed: func(ns string) bool {
			if ns == "" {
				return false
			}
			if pinActive && (pin == "" || ns != pin) {
				return false
			}
			if requestedSet != nil && !requestedSet[ns] {
				return false
			}
			if !authenticated {
				return true
			}
			if ceilingFailed {
				return false
			}
			return allowedSet == nil || allowedSet[ns]
		},
	}
}

// sveltosRegistrationNamespaceFilter enforces pin ∩ ?namespaces= ∩ caller
// visibility on registration rows/totals so out-of-scope or hidden-namespace
// CAPI refs on a ClusterProfile cannot leak.
func sveltosRegistrationNamespaceFilter(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	requested []string,
) func(string) bool {
	return SveltosTargetNamespaceVisibility(ctx, readAuth, conn, requested).Allowed
}

func sveltosCAPITargets(profile *unstructured.Unstructured, allowNamespace func(string) bool) []sveltosDestinationTarget {
	matches, _, _ := unstructured.NestedSlice(profile.Object, "status", "matchingClusters")
	var targets []sveltosDestinationTarget
	for _, raw := range matches {
		ref, ok := raw.(map[string]any)
		if !ok || ref["kind"] != "Cluster" {
			continue
		}
		version, _ := ref["apiVersion"].(string)
		if resourceid.GroupFromAPIVersion(version) != sveltos.CAPIGroup {
			continue
		}
		namespace, _ := ref["namespace"].(string)
		name, _ := ref["name"].(string)
		if name == "" || namespace == "" {
			continue
		}
		if allowNamespace != nil && !allowNamespace(namespace) {
			continue
		}
		targets = append(targets, sveltosDestinationTarget{
			key: sveltos.TargetKey{
				Group:     sveltos.CAPIGroup,
				Kind:      "Cluster",
				Namespace: namespace,
				Name:      name,
			},
			secretName: name + "-kubeconfig",
			secretKey:  "value",
		})
	}
	return targets
}

func resolveSveltosDestinations(
	ctx context.Context,
	conn *k8s.Connection,
	cache *k8s.ResourceCache,
	sveltosClusters []*unstructured.Unstructured,
	clusterProfiles []*unstructured.Unstructured,
	profiles []*unstructured.Unstructured,
	allowNamespace func(string) bool,
) map[sveltos.TargetKey]sveltos.DestinationIdentity {
	targets := make(map[sveltos.TargetKey]sveltosDestinationTarget)
	for _, sc := range sveltosClusters {
		if sc == nil || sc.GetNamespace() == "" || sc.GetName() == "" {
			continue
		}
		if allowNamespace != nil && !allowNamespace(sc.GetNamespace()) {
			continue
		}
		t := sveltosRegisteredTarget(sc)
		targets[t.key] = t
	}
	for _, p := range clusterProfiles {
		if p == nil {
			continue
		}
		for _, t := range sveltosCAPITargets(p, allowNamespace) {
			targets[t.key] = t
		}
	}
	for _, p := range profiles {
		if p == nil {
			continue
		}
		for _, t := range sveltosCAPITargets(p, allowNamespace) {
			targets[t.key] = t
		}
	}
	if len(targets) == 0 {
		return nil
	}

	keys := make([]sveltos.TargetKey, 0, len(targets))
	for k := range targets {
		keys = append(keys, k)
	}

	client := conn.ClientInterface()
	lister := cache.Secrets()
	var readSecret func(context.Context, string, string) (*corev1.Secret, error)
	if client != nil || lister != nil {
		readSecret = func(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
			if lister != nil {
				if secret, err := lister.Secrets(namespace).Get(name); err == nil && !k8score.IsHelmReleaseSecret(secret) {
					return secret, nil
				}
			}
			if client != nil {
				return client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
			}
			return nil, errors.New("Secret client unavailable")
		}
	}

	results := make([]sveltos.DestinationIdentity, len(keys))
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range min(8, len(keys)) {
		wg.Go(func() {
			for i := range jobs {
				results[i] = resolveSveltosDestination(ctx, readSecret, targets[keys[i]])
			}
		})
	}
	for i := range keys {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	out := make(map[sveltos.TargetKey]sveltos.DestinationIdentity, len(keys))
	for i, k := range keys {
		out[k] = results[i]
	}
	return out
}

func resolveSveltosDestination(
	ctx context.Context,
	readSecret func(context.Context, string, string) (*corev1.Secret, error),
	target sveltosDestinationTarget,
) sveltos.DestinationIdentity {
	var dest sveltos.DestinationIdentity
	if target.pullMode {
		dest.UnresolvedReason = "pull-mode"
		return dest
	}

	server, source := target.endpoint, "workloadIdentity"
	if server != "" {
		if target.caSecretName != "" && !target.workloadIdentityInsecure && readSecret != nil && !k8s.OwnSecretReadBlocked(nil) {
			if secret, err := readSecret(ctx, target.key.Namespace, target.caSecretName); err == nil && secret != nil {
				if caPEM := secret.Data["ca.crt"]; len(caPEM) > 0 {
					dest.CAFingerprints = clusterid.CAFingerprints(caPEM)
				}
			}
		}
	} else {
		if readSecret == nil || k8s.OwnSecretReadBlocked(nil) {
			dest.UnresolvedReason = "secret-unreadable"
			return dest
		}
		secret, err := readSecret(ctx, target.key.Namespace, target.secretName)
		if apierrors.IsNotFound(err) {
			dest.UnresolvedReason = "no-endpoint"
			return dest
		}
		if err != nil {
			dest.UnresolvedReason = "secret-unreadable"
			return dest
		}
		key := target.secretKey
		if key == "" {
			if len(secret.Data) > 1 {
				dest.UnresolvedReason = "ambiguous-key"
				return dest
			}
			for name := range secret.Data {
				key = name
			}
		}
		source = "kubeconfigSecret"
		if cluster := kubeconfigDestinationCluster(secret.Data[key], false); cluster != nil {
			server = cluster.Server
			if !cluster.InsecureSkipTLSVerify {
				dest.CAFingerprints = clusterid.CAFingerprints(cluster.CertificateAuthorityData)
			}
		}
	}
	if server == "" {
		dest.UnresolvedReason = "no-endpoint"
		return dest
	}
	sanitized, ok := sanitizeDestinationServer(server)
	if !ok {
		dest.UnresolvedReason = "invalid-url"
		return dest
	}
	u, _ := url.Parse(server)
	if path := u.Path; path != "" && path != "/" {
		dest.PathHash = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(path)))
	}
	dest.Server, dest.IdentitySource = sanitized, source
	return dest
}

// sveltosInstalled reports whether discovery lists the Sveltos management APIs:
// SveltosCluster registrations, or profiles (which can target Cluster API
// clusters). A managed cluster running only the Sveltos agent serves other
// lib.projectsveltos.io kinds (classifiers, health checks) and is not a
// management cluster. A miss counts as "not installed" only when discovery is
// complete; otherwise the answer is unknown (nil).
func sveltosInstalled(discovery *k8s.ResourceDiscovery) *bool {
	if discovery == nil || discovery.ResourceDiscovery == nil {
		return nil
	}
	_, registrations := discovery.GetResourceWithGroup("SveltosCluster", sveltos.ClusterGroup)
	installed := registrations || discovery.HasGroup(sveltos.ConfigGroup)
	if !installed && !discovery.Complete() {
		return nil
	}
	return &installed
}

type sveltosClusterConfigRead struct {
	Object    *unstructured.Unstructured
	Coverage  *resourceapi.Coverage
	ScopeRead sveltos.ScopeRead
	Changed   bool
}

func singleNamespaceCompleteCoverage(ns string) *resourceapi.Coverage {
	names := resourceapi.Names([]string{ns}, resourceapi.RESTSetLimit)
	return &resourceapi.Coverage{
		Status: resourceapi.CoverageComplete,
		Scope: resourceapi.Scope{
			Type:       resourceapi.ScopeNamespaces,
			Namespaces: names,
		},
		Read: &resourceapi.Scope{
			Type:       resourceapi.ScopeNamespaces,
			Namespaces: names,
		},
		Gaps: []resourceapi.Gap{},
	}
}

func singleNamespaceScopeRead(ns string) sveltos.ScopeRead {
	return sveltos.ScopeRead{
		Covers: func(candidate string) bool { return candidate == ns },
	}
}

// readSveltosClusterConfiguration reads the single ClusterConfiguration for
// target under exact-access `get` SAR in target.Namespace (caller visibility
// and pin are checked before calling). Denials and read failures degrade into
// coverage gaps rather than failing the cluster detail route.
func readSveltosClusterConfiguration(
	ctx context.Context,
	readAuth SveltosReadAuth,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	target sveltos.ClusterRef,
) sveltosClusterConfigRead {
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltosClusterConfigRead{Changed: true}
	}

	if auth.UserFromContext(ctx) != nil {
		resourceGroup, exactResource := k8s.ExactNamespaceAccessResource(conn.Discovery(), "clusterconfigurations", sveltos.ConfigGroup)
		if exactResource != "" {
			allowed, checked := readAuth.canReadDecision(ctx, resourceGroup, exactResource, target.Namespace, "get")
			if !sveltosCacheUnchanged(conn, started, startedDynamic) {
				return sveltosClusterConfigRead{Changed: true}
			}
			if !allowed {
				code := readreason.UserForbidden
				if !checked {
					code = readreason.UserPermissionCheckFailed
				}
				cov := singleNamespaceGapCoverage(target.Namespace, code)
				return sveltosClusterConfigRead{
					Coverage:  cov,
					ScopeRead: zeroScopeReadWithCoverage(cov),
				}
			}
		}
	}

	if conn.Discovery() == nil {
		cov := singleNamespaceGapCoverage(target.Namespace, readreason.ClusterConnecting)
		return sveltosClusterConfigRead{
			Coverage:  cov,
			ScopeRead: zeroScopeReadWithCoverage(cov),
		}
	}
	if _, ok := conn.Discovery().GetGVRWithGroup("clusterconfigurations", sveltos.ConfigGroup); !ok {
		if startedDynamic == nil || startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
			cov := singleNamespaceGapCoverage(target.Namespace, readreason.KindSyncPending)
			return sveltosClusterConfigRead{
				Coverage:  cov,
				ScopeRead: zeroScopeReadWithCoverage(cov),
			}
		}
		if conn.Discovery().GroupHadPartialDiscovery(sveltos.ConfigGroup) {
			cov := singleNamespaceGapCoverage(target.Namespace, readreason.ReadError)
			return sveltosClusterConfigRead{
				Coverage:  cov,
				ScopeRead: zeroScopeReadWithCoverage(cov),
			}
		}
		return sveltosClusterConfigRead{
			Coverage:  singleNamespaceCompleteCoverage(target.Namespace),
			ScopeRead: singleNamespaceScopeRead(target.Namespace),
		}
	}

	cfgName := sveltos.ClusterConfigurationName(target)
	obj, getErr := readDynamicResourceGet(ctx, started, "clusterconfigurations", sveltos.ConfigGroup, target.Namespace, cfgName)
	if !sveltosCacheUnchanged(conn, started, startedDynamic) {
		return sveltosClusterConfigRead{Changed: true}
	}
	if getErr != nil {
		if errors.Is(getErr, k8s.ErrUnknownDynamicKind) {
			if startedDynamic == nil || startedDynamic.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
				cov := singleNamespaceGapCoverage(target.Namespace, readreason.KindSyncPending)
				return sveltosClusterConfigRead{
					Coverage:  cov,
					ScopeRead: zeroScopeReadWithCoverage(cov),
				}
			}
			return sveltosClusterConfigRead{
				Coverage:  singleNamespaceCompleteCoverage(target.Namespace),
				ScopeRead: singleNamespaceScopeRead(target.Namespace),
			}
		}
		if apierrors.IsNotFound(getErr) || errors.Is(getErr, k8score.ErrResourceNotFound) {
			return sveltosClusterConfigRead{
				Coverage:  singleNamespaceCompleteCoverage(target.Namespace),
				ScopeRead: singleNamespaceScopeRead(target.Namespace),
			}
		}
		failure := collectionFailure("clusterconfigurations", getErr)
		cov := singleNamespaceGapCoverage(target.Namespace, failure.code)
		return sveltosClusterConfigRead{
			Coverage:  cov,
			ScopeRead: zeroScopeReadWithCoverage(cov),
		}
	}
	setTypeMeta(obj)
	return sveltosClusterConfigRead{
		Object:    obj,
		Coverage:  singleNamespaceCompleteCoverage(target.Namespace),
		ScopeRead: singleNamespaceScopeRead(target.Namespace),
	}
}

// sveltosProfileEvidenceNamespaces collects the unique caller-visible target
// namespaces needed for ClusterConfiguration / ClusterReport reads on a profile
// detail request.
func sveltosProfileEvidenceNamespaces(
	profile *unstructured.Unstructured,
	selectedTarget *sveltos.TargetKey,
	requestedNS []string,
	targetAllowed func(string) bool,
	includeEvidence, includePlanOverview bool,
) []string {
	if profile == nil || (!includeEvidence && !includePlanOverview) {
		return nil
	}
	allow := func(ns string) bool {
		if ns == "" {
			return false
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			return false
		}
		return true
	}
	if profile.GetKind() == "Profile" {
		if ns := profile.GetNamespace(); allow(ns) {
			return []string{ns}
		}
		return nil
	}
	if includeEvidence && !includePlanOverview && selectedTarget != nil {
		if allow(selectedTarget.Namespace) {
			return []string{selectedTarget.Namespace}
		}
		return nil
	}
	matching, _, _ := unstructured.NestedSlice(profile.Object, "status", "matchingClusters")
	visibleCount := 0
	seen := make(map[string]bool)
	var out []string
	add := func(ns string) {
		if !allow(ns) || seen[ns] {
			return
		}
		seen[ns] = true
		out = append(out, ns)
	}
	for _, raw := range matching {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ns, _ := m["namespace"].(string)
		if !allow(ns) {
			continue
		}
		if requestedNS != nil && !slices.Contains(requestedNS, ns) {
			continue
		}
		visibleCount++
		add(ns)
	}
	if includeEvidence && !includePlanOverview && selectedTarget == nil && visibleCount > sveltos.MaxAutoEvidenceTargets {
		return nil
	}
	if selectedTarget != nil && allow(selectedTarget.Namespace) {
		add(selectedTarget.Namespace)
	}
	slices.Sort(out)
	return out
}

func profileHasSetRefs(profile *unstructured.Unstructured) bool {
	if profile == nil {
		return false
	}
	refs, _, _ := unstructured.NestedSlice(profile.Object, "spec", "setRefs")
	return len(refs) > 0
}

func profilesHaveSetRefs(profiles []*unstructured.Unstructured) bool {
	return slices.ContainsFunc(profiles, profileHasSetRefs)
}

func sveltosExplainRegistrationNamespaces(profile *unstructured.Unstructured, targets []sveltos.TargetKey, targetAllowed func(string) bool) (sveltosNS, capiNS []string, needSameScope bool) {
	if profile == nil || len(targets) == 0 {
		return nil, nil, false
	}
	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()
	seenSveltos := make(map[string]bool)
	seenCAPI := make(map[string]bool)
	for _, tk := range targets {
		if namespaced && tk.Namespace != profileNS {
			continue
		}
		if targetAllowed != nil && !targetAllowed(tk.Namespace) {
			continue
		}
		needSameScope = true
		if tk.Namespace == "" {
			continue
		}
		if tk.Kind == "Cluster" {
			if !seenCAPI[tk.Namespace] {
				seenCAPI[tk.Namespace] = true
				capiNS = append(capiNS, tk.Namespace)
			}
		} else if !seenSveltos[tk.Namespace] {
			seenSveltos[tk.Namespace] = true
			sveltosNS = append(sveltosNS, tk.Namespace)
		}
	}
	slices.Sort(sveltosNS)
	slices.Sort(capiNS)
	return sveltosNS, capiNS, needSameScope
}

func mergeSortedStrings(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	merged := make([]string, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	slices.Sort(merged)
	return slices.Compact(merged)
}
