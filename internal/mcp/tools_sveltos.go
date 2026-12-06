package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	mcpSveltosTargetsLimit  = 20
	mcpSveltosProfilesLimit = 20
)

var (
	mcpSveltosClusterEnrichMaxCount = 200
	mcpSveltosClusterEnrichMaxBytes = 256 * 1024
)

// diagnoseSveltos carries derived Sveltos delivery context for diagnose on
// ClusterProfile, Profile, ClusterSummary, SveltosCluster, and CAPI Cluster objects.
type diagnoseSveltos struct {
	Profile             *resourcecontext.SveltosProfileContext `json:"profile,omitempty"`
	Summary             *sveltos.SummaryDrawerFacts            `json:"summary,omitempty"`
	Cluster             *resourcecontext.SveltosClusterContext `json:"cluster,omitempty"`
	ParentProfile       *resourcecontext.SveltosProfileContext `json:"parentProfile,omitempty"`
	ParentProfileNotice string                                 `json:"parentProfileNotice,omitempty"`
}

func mcpSveltosReadAuth(ctx context.Context) server.SveltosReadAuth {
	return server.SveltosReadAuth{
		CanReadDecision: func(reqCtx context.Context, group, resource, namespace, verb string) (bool, bool) {
			return canReadInNamespaceDecision(reqCtx, group, resource, namespace, verb)
		},
		UserNamespacesStatus: func(reqCtx context.Context) ([]string, bool) {
			return filterNamespacesForUserWithStatus(reqCtx, nil)
		},
	}
}

func isSveltosProfileList(conn *k8s.Connection, kind, group string) (string, bool) {
	if conn == nil {
		return "", false
	}
	gvr, found := discoveredGVR(conn, kind, group)
	if !found || gvr.Group != sveltos.ConfigGroup {
		return "", false
	}
	if gvr.Resource != "clusterprofiles" && gvr.Resource != "profiles" {
		return "", false
	}
	return gvr.Resource, true
}

func sveltosClusterListKind(conn *k8s.Connection, kind, group string) (listGroup, listResource string, ok bool) {
	if conn == nil {
		return "", "", false
	}
	gvr, found := discoveredGVR(conn, kind, group)
	if !found {
		return "", "", false
	}
	if gvr.Group == sveltos.ClusterGroup && gvr.Resource == "sveltosclusters" {
		return sveltos.ClusterGroup, "sveltosclusters", true
	}
	if gvr.Group == sveltos.CAPIGroup && gvr.Resource == "clusters" && sveltosAPIInstalled(conn) {
		return sveltos.CAPIGroup, "clusters", true
	}
	return "", "", false
}

func enrichSveltosClusterList(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	listGroup, _ string,
	rawItems []*unstructured.Unstructured,
	minifiedItems []any,
	target readTarget,
) (relatedCoverage map[string]*resourceapi.Coverage, summarySuffix string, changed bool) {
	if len(rawItems) == 0 {
		return nil, "", false
	}

	canonicalKind := "SveltosCluster"
	if listGroup == sveltos.CAPIGroup {
		canonicalKind = "Cluster"
	}

	summaryByKey := make(map[sveltos.TargetKey]*aicontext.ResourceSummary, len(rawItems))
	for i, raw := range rawItems {
		if i < len(minifiedItems) {
			if summary, ok := minifiedItems[i].(*aicontext.ResourceSummary); ok && summary != nil {
				key := sveltos.TargetKey{
					Group:     listGroup,
					Kind:      canonicalKind,
					Namespace: raw.GetNamespace(),
					Name:      raw.GetName(),
				}
				summaryByKey[key] = summary
			}
		}
	}

	var requested []string
	if target.explicit {
		requested = target.namespaces
	}
	rows, relCov, changed := server.ReadSveltosClustersRollup(
		ctx,
		mcpSveltosReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		rawItems,
		requested,
		resourceapi.MCPSetLimit,
		aicontext.RedactSecrets,
	)
	if changed {
		return nil, "", true
	}

	// Iterate rows in BuildClusterRows' worst-first order so disconnected and
	// failing clusters are prioritized when enrichment hits count or byte caps.
	var enrichedCount, enrichedBytes, omittedCount int
	for _, r := range rows {
		summary, ok := summaryByKey[r.Ref.Key()]
		if !ok {
			continue
		}
		cs := &aicontext.SveltosClusterSummary{
			Ready:               r.Ready,
			Disconnected:        r.Disconnected,
			ConnectionStatus:    aicontext.RedactSecrets(r.ConnectionStatus),
			Reason:              r.Reason,
			KubernetesVersion:   aicontext.RedactSecrets(r.KubernetesVersion),
			Paused:              r.Paused,
			PullMode:            r.PullMode,
			AgentLastReportTime: r.AgentLastReportTime,
			ProfileCount:        r.ProfileCount,
			ProfilesPartial:     r.ProfilesPartial,
			UnevaluatedProfiles: r.UnevaluatedProfiles,
			Counts:              r.Counts,
			DeliveryLabel:       r.DeliveryLabel,
			HasDeliveryProblem:  r.HasDeliveryProblem,
			Partial:             r.Partial,
		}
		encoded, err := json.Marshal(cs)
		if err != nil {
			continue
		}
		if (mcpSveltosClusterEnrichMaxCount > 0 && enrichedCount >= mcpSveltosClusterEnrichMaxCount) ||
			(mcpSveltosClusterEnrichMaxBytes > 0 && enrichedBytes+len(encoded) > mcpSveltosClusterEnrichMaxBytes) {
			omittedCount++
			continue
		}
		summary.SveltosCluster = cs
		enrichedCount++
		enrichedBytes += len(encoded)
	}

	var partialKinds []string
	for _, k := range []string{"clusterprofiles", "profiles", "clustersummaries"} {
		if cov := relCov[k]; cov != nil && (cov.Status == resourceapi.CoveragePartial || len(cov.NarrowedBy) > 0) {
			partialKinds = append(partialKinds, k)
		}
	}
	if len(partialKinds) > 0 {
		summarySuffix = fmt.Sprintf(" Cluster delivery rollup is partial: %s could not be read in full (see relatedCoverage).", strings.Join(partialKinds, ", "))
	}
	if omittedCount > 0 {
		summarySuffix += fmt.Sprintf(" Cluster delivery rollup attached to %d of %d clusters (enrichment budget reached; narrow by namespace or call get_resource on a specific cluster).", enrichedCount, enrichedCount+omittedCount)
	}
	return relCov, summarySuffix, false
}

func enrichSveltosProfileList(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	kindPlural string,
	rawItems []*unstructured.Unstructured,
	minifiedItems []any,
	target readTarget,
) (relatedCoverage map[string]*resourceapi.Coverage, summarySuffix string, changed bool) {
	if len(rawItems) == 0 {
		return nil, "", false
	}
	var requested []string
	if kindPlural == "profiles" && target.explicit {
		requested = target.namespaces
	}
	ov, sumCov, changed := server.ReadSveltosProfilesDelivery(
		ctx,
		mcpSveltosReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		kindPlural,
		rawItems,
		requested,
		resourceapi.MCPSetLimit,
		aicontext.RedactSecrets,
	)
	if changed {
		return nil, "", true
	}

	type profileKey struct {
		kind, namespace, name string
	}
	byKey := make(map[profileKey]sveltos.ProfileOverview, len(ov.Profiles))
	for _, p := range ov.Profiles {
		byKey[profileKey{kind: p.Kind, namespace: p.Namespace, name: p.Name}] = p
	}
	for i, raw := range rawItems {
		if i >= len(minifiedItems) {
			break
		}
		summary, ok := minifiedItems[i].(*aicontext.ResourceSummary)
		if !ok || summary == nil {
			continue
		}
		p, found := byKey[profileKey{kind: raw.GetKind(), namespace: raw.GetNamespace(), name: raw.GetName()}]
		if !found {
			continue
		}
		summary.Sveltos = &aicontext.SveltosProfileSummary{
			SyncMode:        p.SyncMode,
			Paused:          p.Paused,
			PauseState:      p.PauseState,
			Worst:           p.Worst,
			BoardState:      p.BoardState,
			DeliveryLabel:   p.DeliveryLabel,
			Partial:         p.Partial,
			Counts:          p.Counts,
			RolloutHaltedBy: p.RolloutHaltedBy,
			DriftTargets:    p.DriftTargets,
			TargetCount:     p.TargetCount,
		}
	}

	if sumCov != nil {
		relatedCoverage = map[string]*resourceapi.Coverage{
			"clustersummaries": sumCov,
		}
		if sumCov.Status == resourceapi.CoveragePartial || len(sumCov.NarrowedBy) > 0 {
			summarySuffix = " Delivery status is partial: ClusterSummaries could not be read in full (see relatedCoverage.clustersummaries)."
		}
	}
	return relatedCoverage, summarySuffix, false
}

func buildMCPSveltosContext(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	obj runtime.Object,
	rels *topology.Relationships,
) (*resourcecontext.SveltosContext, bool) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok || u == nil {
		return nil, false
	}
	gvk := u.GetObjectKind().GroupVersionKind()
	switch {
	case gvk.Group == sveltos.ConfigGroup && (gvk.Kind == "ClusterProfile" || gvk.Kind == "Profile"):
		detail, changed, err := server.ReadSveltosProfileDetail(
			ctx,
			mcpSveltosReadAuth(ctx),
			conn,
			started,
			startedDynamic,
			u,
			rels,
			nil,
			mcpSveltosTargetsLimit,
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
		)
		if changed {
			return nil, true
		}
		if err != nil {
			log.Printf("[mcp] Failed to build Sveltos profile context for %s/%s/%s: %v", gvk.Kind, u.GetNamespace(), u.GetName(), err)
			return nil, false
		}
		return &resourcecontext.SveltosContext{
			Profile: projectSveltosProfileContext(detail),
		}, false
	case gvk.Group == sveltos.ConfigGroup && gvk.Kind == "ClusterSummary":
		facts := sveltos.DescribeObjectRedacted(u, aicontext.RedactSecrets)
		if facts == nil || facts.Summary == nil {
			return nil, false
		}
		return &resourcecontext.SveltosContext{
			Summary: facts.Summary,
		}, false
	case gvk.Group == sveltos.ClusterGroup && gvk.Kind == "SveltosCluster",
		gvk.Group == sveltos.CAPIGroup && gvk.Kind == "Cluster" && sveltosAPIInstalled(conn):
		target := sveltos.ClusterRef{
			Group:     gvk.Group,
			Kind:      gvk.Kind,
			Namespace: u.GetNamespace(),
			Name:      u.GetName(),
			UID:       string(u.GetUID()),
		}
		detail, changed, err := server.ReadSveltosClusterDetail(
			ctx,
			mcpSveltosReadAuth(ctx),
			conn,
			started,
			startedDynamic,
			target,
			server.SveltosClusterRegistrationRead{Object: u},
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
		)
		if changed {
			return nil, true
		}
		if err != nil {
			log.Printf("[mcp] Failed to build Sveltos cluster context for %s/%s/%s: %v", gvk.Kind, u.GetNamespace(), u.GetName(), err)
			return nil, false
		}
		return &resourcecontext.SveltosContext{
			Cluster: projectSveltosClusterContext(detail),
		}, false
	default:
		return nil, false
	}
}

func sveltosAPIInstalled(conn *k8s.Connection) bool {
	if conn == nil || conn.Discovery() == nil || conn.Discovery().ResourceDiscovery == nil {
		return false
	}
	if conn.Discovery().HasGroup(sveltos.ConfigGroup) {
		return true
	}
	_, ok := conn.Discovery().GetResourceWithGroup("SveltosCluster", sveltos.ClusterGroup)
	return ok
}

func projectSveltosClusterContext(d sveltos.ClusterDetail) *resourcecontext.SveltosClusterContext {
	profiles := d.Profiles
	truncated := d.ProfilesTruncated
	if len(profiles) > mcpSveltosProfilesLimit {
		profiles = profiles[:mcpSveltosProfilesLimit]
		truncated = true
	}
	if profiles == nil {
		profiles = []sveltos.ClusterProfileTargeting{}
	}
	return &resourcecontext.SveltosClusterContext{
		Registration:      d.Registration,
		Profiles:          profiles,
		ProfilesTotal:     d.ProfilesTotal,
		ProfilesTruncated: truncated,
		Partial:           d.Partial || truncated,
		Coverage:          d.Coverage,
	}
}

func projectSveltosProfileContext(d sveltos.ProfileDetail) *resourcecontext.SveltosProfileContext {
	return &resourcecontext.SveltosProfileContext{
		Kind:                   d.Kind,
		Namespace:              d.Namespace,
		Name:                   d.Name,
		SyncMode:               d.SyncMode,
		ModeNote:               d.ModeNote,
		Paused:                 d.Paused,
		PauseState:             d.PauseState,
		Worst:                  d.Worst,
		BoardState:             d.BoardState,
		DeliveryLabel:          d.DeliveryLabel,
		Partial:                d.Partial,
		Counts:                 d.Counts,
		TargetCount:            d.TargetCount,
		RolloutHaltedBy:        d.RolloutHaltedBy,
		DriftTargets:           d.DriftTargets,
		HasClusterPausedTarget: d.HasClusterPausedTarget,
		HasNonRetriableFailure: d.HasNonRetriableFailure,
		Targets:                d.Targets,
		TargetsTotal:           d.TargetsTotal,
		TargetsTruncated:       d.HasMore,
		PinnedTarget:           d.PinnedTarget,
		Cleanup:                d.Cleanup,
		CleanupTotal:           d.CleanupTotal,
		CleanupTruncated:       d.CleanupTruncated,
		PinnedCleanup:          d.PinnedCleanup,
		Coverage:               d.Coverage,
	}
}

func sveltosDiagnoseTarget(conn *k8s.Connection, kind, group string) (canonicalKind, outGroup, resource string, clusterScoped, ok bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "clusterprofile", "clusterprofiles":
		return "ClusterProfile", sveltos.ConfigGroup, "clusterprofiles", true, true
	case "profile", "profiles":
		return "Profile", sveltos.ConfigGroup, "profiles", false, true
	case "clustersummary", "clustersummaries":
		return "ClusterSummary", sveltos.ConfigGroup, "clustersummaries", false, true
	case "sveltoscluster", "sveltosclusters":
		return "SveltosCluster", sveltos.ClusterGroup, "sveltosclusters", false, true
	case "cluster", "clusters":
		if strings.EqualFold(strings.TrimSpace(group), sveltos.CAPIGroup) {
			return "Cluster", sveltos.CAPIGroup, "clusters", false, true
		}
		if strings.TrimSpace(group) == "" && conn != nil {
			if gvr, found := discoveredGVR(conn, "clusters", ""); found && gvr.Group == sveltos.CAPIGroup {
				return "Cluster", sveltos.CAPIGroup, "clusters", false, true
			}
		}
	}
	return "", "", "", false, false
}

func handleSveltosDiagnose(ctx context.Context, input diagnoseInput, canonicalKind, group, resource string, clusterScoped bool) (*mcp.CallToolResult, any, error) {
	conn := k8s.BoundOrCurrent(ctx)
	started := currentReadCache(conn)
	startedDynamic := conn.DynamicResourceCache()
	if started == nil {
		return nil, nil, errNotConnected()
	}

	if clusterScoped {
		granted, checked := canReadClusterScopedKindDecision(ctx, resource, group, "get")
		if !granted {
			return nil, nil, resourcePermissionError(ctx, checked, "get", group, resource, "")
		}
	} else {
		if _, err := resolveReadTargetFrom(ctx, started, []string{input.Namespace}); err != nil {
			return nil, nil, err
		}
		if canonicalKind == "Profile" {
			granted, checked := canReadInNamespaceDecision(ctx, group, resource, input.Namespace, "get")
			if !granted {
				return nil, nil, resourcePermissionError(ctx, checked, "get", group, resource, input.Namespace)
			}
		} else if exactGroup, exactResource := k8s.ExactNamespaceAccessResource(conn.Discovery(), canonicalKind, group); exactResource != "" {
			granted, checked := canReadInNamespaceDecision(ctx, exactGroup, exactResource, input.Namespace, "get")
			if !granted {
				return nil, nil, resourcePermissionError(ctx, checked, "get", exactGroup, exactResource, input.Namespace)
			}
		}
	}

	u, err := fetchMCPDynamicResource(ctx, started, canonicalKind, group, input.Namespace, input.Name)
	if err != nil {
		if errors.Is(err, k8s.ErrUnknownDynamicKind) {
			if group == sveltos.CAPIGroup {
				return nil, nil, fmt.Errorf("%s (%s) is not installed or not yet discovered in this cluster", canonicalKind, group)
			}
			return nil, nil, fmt.Errorf("%s (%s) is not installed or not yet discovered in this cluster — is Sveltos running?", canonicalKind, group)
		}
		return nil, nil, err
	}
	if !resourceReadCacheIsCurrent(conn, started) {
		return nil, nil, errConnectionChanged()
	}

	minified := aicontext.MinifyUnstructured(u, aicontext.LevelDetail)
	ds := &diagnoseSveltos{}
	var gd *gitopsDiagnosis

	switch canonicalKind {
	case "ClusterProfile", "Profile":
		detail, changed, detailErr := server.ReadSveltosProfileDetail(
			ctx,
			mcpSveltosReadAuth(ctx),
			conn,
			started,
			startedDynamic,
			u,
			nil,
			nil,
			mcpSveltosTargetsLimit,
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
		)
		if changed {
			return nil, nil, errConnectionChanged()
		}
		if detailErr != nil {
			return nil, nil, fmt.Errorf("failed to build Sveltos profile diagnosis: %w", detailErr)
		}
		ds.Profile = projectSveltosProfileContext(detail)
		gd = &gitopsDiagnosis{Tool: "sveltos", Suspended: detail.Paused}

	case "ClusterSummary":
		facts := sveltos.DescribeObjectRedacted(u, aicontext.RedactSecrets)
		if facts != nil && facts.Summary != nil {
			ds.Summary = facts.Summary
			gd = &gitopsDiagnosis{Tool: "sveltos", Suspended: facts.Summary.Paused}
		} else {
			gd = &gitopsDiagnosis{Tool: "sveltos"}
		}
		parent, notice, changed := loadSveltosSummaryParentContext(ctx, conn, started, startedDynamic, u, ds.Summary)
		if changed {
			return nil, nil, errConnectionChanged()
		}
		ds.ParentProfile = parent
		ds.ParentProfileNotice = notice

	case "SveltosCluster", "Cluster":
		if canonicalKind == "SveltosCluster" || sveltosAPIInstalled(conn) {
			target := sveltos.ClusterRef{
				Group:     group,
				Kind:      canonicalKind,
				Namespace: u.GetNamespace(),
				Name:      u.GetName(),
				UID:       string(u.GetUID()),
			}
			detail, changed, detailErr := server.ReadSveltosClusterDetail(
				ctx,
				mcpSveltosReadAuth(ctx),
				conn,
				started,
				startedDynamic,
				target,
				server.SveltosClusterRegistrationRead{Object: u},
				resourceapi.MCPSetLimit,
				aicontext.RedactSecrets,
			)
			if changed {
				return nil, nil, errConnectionChanged()
			}
			if detailErr != nil {
				return nil, nil, fmt.Errorf("failed to build Sveltos cluster diagnosis: %w", detailErr)
			}
			ds.Cluster = projectSveltosClusterContext(detail)
			gd = &gitopsDiagnosis{Tool: "sveltos", Suspended: detail.Registration.Paused}
		} else {
			ds = nil
		}
	}

	if !resourceReadCacheIsCurrent(conn, started) {
		return nil, nil, errConnectionChanged()
	}

	var issueNamespaces []string
	if !clusterScoped {
		issueNamespaces = issueNamespacesForResource(input.Namespace)
	}
	relatedIssues := redactMCPIssues(issues.RelatedIssues(issues.NewCacheProviderFor(conn), issues.RelatedIssueOptions{
		Namespaces:           issueNamespaces,
		CanReadClusterScoped: issueClusterScopedAccess(ctx),
		CanReadRelated:       issueRelatedResourceAccess(ctx),
		CanReadSubject:       issueSubjectAccess(ctx),
		CanReadEvidence:      issueEvidenceAccess(ctx),
	}, group, canonicalKind, input.Namespace, input.Name))
	resp := diagnoseResponse{
		Resource:        minified,
		GitOpsDiagnosis: gd,
		Sveltos:         ds,
		RelatedIssues:   relatedIssues,
		Warnings:        k8score.EnrichRuntimeObjectWarnings(u),
	}
	return toJSONResult(resp)
}

func redactSveltosIssueRows(obj runtime.Object, rows []issues.Issue) []issues.Issue {
	if obj == nil || len(rows) == 0 {
		return rows
	}
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk.Group != sveltos.ConfigGroup && gvk.Group != sveltos.ClusterGroup {
		return rows
	}
	return redactMCPIssues(rows)
}

func redactMCPIssues(in []issues.Issue) []issues.Issue {
	if len(in) == 0 {
		return in
	}
	out := make([]issues.Issue, len(in))
	for i, iss := range in {
		iss.Message = aicontext.RedactSecrets(iss.Message)
		if iss.DiagnosticContext != nil {
			dc := *iss.DiagnosticContext
			if len(dc.Facts) > 0 {
				facts := make([]issuesapi.DiagnosticFact, len(dc.Facts))
				for j, f := range dc.Facts {
					f.Message = aicontext.RedactSecrets(f.Message)
					facts[j] = f
				}
				dc.Facts = facts
			}
			iss.DiagnosticContext = &dc
		}
		out[i] = iss
	}
	return out
}

func loadSveltosSummaryParentContext(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	summary *unstructured.Unstructured,
	summaryFacts *sveltos.SummaryDrawerFacts,
) (*resourcecontext.SveltosProfileContext, string, bool) {
	ownerKind, ownerNS, ownerName, ownerUID, ok := sveltos.SummaryOwner(summary)
	if !ok {
		return nil, "", false
	}
	ownerResource := "clusterprofiles"
	if ownerKind == "Profile" {
		ownerResource = "profiles"
	}

	if ownerKind == "ClusterProfile" {
		granted, _ := canReadClusterScopedKindDecision(ctx, ownerResource, sveltos.ConfigGroup, "get")
		if !granted {
			return nil, fmt.Sprintf("Parent %s %s could not be read under your access.", ownerKind, ownerName), false
		}
	} else {
		if !checkNamespaceAccess(ctx, ownerNS) || !canReadInNamespace(ctx, sveltos.ConfigGroup, ownerResource, ownerNS, "get") {
			return nil, fmt.Sprintf("Parent %s %s/%s could not be read under your access.", ownerKind, ownerNS, ownerName), false
		}
	}

	parentObj, err := fetchMCPDynamicResource(ctx, started, ownerKind, sveltos.ConfigGroup, ownerNS, ownerName)
	if err != nil {
		if !resourceReadCacheIsCurrent(conn, started) {
			return nil, "", true
		}
		return nil, fmt.Sprintf("Parent %s could not be loaded: %s", ownerKind, aicontext.RedactSecrets(err.Error())), false
	}
	if ownerUID != "" && string(parentObj.GetUID()) != "" && string(parentObj.GetUID()) != ownerUID {
		return nil, fmt.Sprintf("Parent %s %s has a different UID than this ClusterSummary's ownerReference.", ownerKind, ownerName), false
	}

	var pinned *sveltos.TargetKey
	if summaryFacts != nil && summaryFacts.Target != nil {
		k := summaryFacts.Target.Key()
		pinned = &k
	}
	detail, changed, detailErr := server.ReadSveltosProfileDetail(
		ctx,
		mcpSveltosReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		parentObj,
		nil,
		pinned,
		mcpSveltosTargetsLimit,
		resourceapi.MCPSetLimit,
		aicontext.RedactSecrets,
	)
	if changed {
		return nil, "", true
	}
	if detailErr != nil {
		return nil, fmt.Sprintf("Parent %s delivery detail unavailable: %s", ownerKind, aicontext.RedactSecrets(detailErr.Error())), false
	}
	return projectSveltosProfileContext(detail), "", false
}
