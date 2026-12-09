package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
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
	mcpSveltosTargetsLimit          = 20
	mcpSveltosProfilesLimit         = 20
	mcpSveltosAppliedGroupsLimit    = 10
	mcpSveltosAppliedResourcesLimit = 25
	mcpSveltosAppliedChartsLimit    = 15
	mcpSveltosPlanEntriesLimit      = 25
	mcpSveltosPlanGroupsLimit       = 10
	mcpSveltosPlanDiffBytes         = 2 << 10
	mcpSveltosDisagreementsLimit    = 10
	mcpSveltosStatusClusterCap      = 50
)

var (
	mcpSveltosClusterEnrichMaxCount = 200
	mcpSveltosClusterEnrichMaxBytes = 256 * 1024
	// mcpSveltosContextMaxBytes caps the encoded JSON size of projected Sveltos
	// profile/cluster context returned by MCP get_resource and diagnose.
	mcpSveltosContextMaxBytes = 64 << 10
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
	_, perms, authoritative := resolveUserPermsDecision(ctx)
	if !authoritative {
		perms = nil
	}
	return server.SveltosReadAuth{
		CanReadDecision: func(reqCtx context.Context, group, resource, namespace, verb string) (bool, bool) {
			return canReadInNamespaceDecision(reqCtx, group, resource, namespace, verb)
		},
		CanReadExactDecision: func(reqCtx context.Context, group, resource, namespace, verb string) (bool, bool) {
			return canReadExactInNamespaceDecision(reqCtx, group, resource, namespace, verb)
		},
		CachedDecision: func(group, resource, namespace, verb string) (bool, bool) {
			if perms == nil {
				return false, false
			}
			return perms.CanI(verb, group, resource, namespace)
		},
		UserNamespacesStatus: func(reqCtx context.Context) ([]string, bool) {
			return filterNamespacesForUserWithStatus(reqCtx, nil)
		},
		Budget: readscope.NewStagedBudget(readscope.MaxAccessChecks),
	}
}

func newMCPSveltosReportProjector(ctx context.Context, verb string, budget *readscope.StagedBudget) *k8s.SveltosReportProjector {
	if user, _ := resolveUserPerms(ctx); user == nil {
		return k8s.NewSveltosReportProjector(k8s.BoundOrCurrent(ctx), verb, nil)
	}
	return k8s.NewSveltosReportProjectorWithPolicy(k8s.BoundOrCurrent(ctx), verb, mcpReportAccessChecker(ctx, budget))
}

func projectMCPSveltosReport(ctx context.Context, u *unstructured.Unstructured, verb string) *unstructured.Unstructured {
	if !k8score.IsSveltosClusterReport(u) {
		return u
	}
	return newMCPSveltosReportProjector(ctx, verb, nil).Project(ctx, u)
}

func projectMCPSveltosReportList(ctx context.Context, items []*unstructured.Unstructured, seeded *k8s.ReportNamespaceAccess, budget *readscope.StagedBudget) ([]*unstructured.Unstructured, bool) {
	if len(items) == 0 {
		return items, false
	}
	projector := newMCPSveltosReportProjector(ctx, "list", budget)
	if seeded != nil {
		projector.SeedAccess(*seeded)
	}
	return projector.ProjectList(ctx, items), projector.StructureFallback()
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
			Ready:                  r.Ready,
			Disconnected:           r.Disconnected,
			ConnectionStatus:       aicontext.RedactSecrets(r.ConnectionStatus),
			Reason:                 r.Reason,
			KubernetesVersion:      aicontext.RedactSecrets(r.KubernetesVersion),
			Paused:                 r.Paused,
			PullMode:               r.PullMode,
			AgentLastReportTime:    r.AgentLastReportTime,
			ProfileCount:           r.ProfileCount,
			HealthEligibleProfiles: r.HealthEligibleProfiles,
			ProfilesPartial:        r.ProfilesPartial,
			UnevaluatedProfiles:    r.UnevaluatedProfiles,
			Delivery:               r.Delivery,
			Partial:                r.Partial,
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
		hasProblem := r.Delivery != nil && (r.Delivery.Bucket == sveltos.DeliveryBucketFailed || r.Delivery.Bucket == sveltos.DeliveryBucketWarning)
		if summary.Issue == "" && hasProblem {
			label := r.Delivery.Breakdown
			if label == "" {
				label = r.Delivery.BadgeLabel
			}
			if label != "" {
				summary.Issue = "Sveltos delivery problem: " + label
			} else {
				summary.Issue = "Sveltos delivery problem"
			}
		}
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
			SyncMode:   p.SyncMode,
			Paused:     p.Paused,
			PauseState: p.PauseState,
			Delivery:   p.Delivery,
			Partial:    p.Partial,
		}
		if p.Delivery.Breakdown != "" {
			summary.Status = p.Delivery.Breakdown
		} else if p.Delivery.BadgeLabel != "" {
			summary.Status = p.Delivery.BadgeLabel
		}
		if summary.Issue == "" {
			summary.Issue = sveltosProfileListIssue(p)
		}
	}

	if len(ov.Coverage) > 0 {
		relatedCoverage = make(map[string]*resourceapi.Coverage, len(ov.Coverage))
		for k, cov := range ov.Coverage {
			if cov != nil {
				relatedCoverage[k] = cov
			}
		}
	} else if sumCov != nil {
		relatedCoverage = map[string]*resourceapi.Coverage{
			"clustersummaries": sumCov,
		}
	}
	var partialKinds []string
	for _, k := range []string{"clustersummaries", "sveltosclusters", "clusters"} {
		if cov := relatedCoverage[k]; cov != nil && (cov.Status == resourceapi.CoveragePartial || len(cov.NarrowedBy) > 0) {
			partialKinds = append(partialKinds, k)
		}
	}
	if len(partialKinds) > 0 {
		summarySuffix = fmt.Sprintf(" Delivery status is partial: %s could not be read in full (see relatedCoverage).", strings.Join(partialKinds, ", "))
	}
	return relatedCoverage, summarySuffix, false
}

func sveltosProfileListIssue(p sveltos.ProfileOverview) string {
	d := p.Delivery
	switch {
	case d.RolloutHalted:
		return "rollout halted"
	case d.Counts.Failed > 0:
		return fmt.Sprintf("%d target(s) failed delivery", d.Counts.Failed)
	case d.Counts.WouldConflict > 0:
		return fmt.Sprintf("%d target(s) would conflict", d.Counts.WouldConflict)
	case d.DriftTargets > 0:
		return fmt.Sprintf("%d target(s) drifted", d.DriftTargets)
	default:
		return ""
	}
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
		detail, changed, err := server.ReadSveltosProfileDetailWithOptions(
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
			server.SveltosProfileDetailOptions{
				IncludeEvidence:        true,
				IncludePlanOverview:    true,
				AutoExplainZeroTargets: true,
			},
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
		parent, notice, changed := loadSveltosSummaryParentContext(ctx, conn, started, startedDynamic, u, facts.Summary)
		if changed {
			return nil, true
		}
		return &resourcecontext.SveltosContext{
			Summary:             facts.Summary,
			ParentProfile:       parent,
			ParentProfileNotice: notice,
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
		detail, changed, err := server.ReadSveltosClusterDetailWithOptions(
			ctx,
			mcpSveltosReadAuth(ctx),
			conn,
			started,
			startedDynamic,
			target,
			server.SveltosClusterRegistrationRead{Object: u},
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
			server.SveltosClusterDetailOptions{
				IncludeApplied:               true,
				IncludeTargetingExplanations: true,
				TargetingDisagreementsLimit:  mcpSveltosDisagreementsLimit,
			},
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
	out := projectSveltosClusterContextUnbudgeted(d)
	enforceMCPClusterContextBudget(out, mcpSveltosContextMaxBytes)
	return out
}

func projectSveltosClusterContextUnbudgeted(d sveltos.ClusterDetail) *resourcecontext.SveltosClusterContext {
	disagreements := slices.Clone(d.TargetingDisagreements)
	disagreementsTotal := d.TargetingDisagreementsTotal
	disagreementsTrunc := d.TargetingDisagreementsTruncated
	if len(disagreements) > mcpSveltosDisagreementsLimit {
		disagreements = disagreements[:mcpSveltosDisagreementsLimit]
		disagreementsTrunc = true
	}
	if disagreementsTotal < len(disagreements) {
		disagreementsTotal = len(disagreements)
	}

	profiles := make([]sveltos.ClusterProfileTargeting, 0, min(len(d.Profiles), mcpSveltosProfilesLimit))
	truncated := d.ProfilesTruncated
	for i, p := range d.Profiles {
		if i >= mcpSveltosProfilesLimit {
			truncated = true
			break
		}
		p.Explanation = nil
		profiles = append(profiles, p)
	}
	appliedTotal := len(d.Applied) + d.AppliedOmittedGroups
	applied, omittedGroups, appliedTrunc := boundMCPAppliedGroups(d.Applied)
	omittedGroups += d.AppliedOmittedGroups
	return &resourcecontext.SveltosClusterContext{
		Registration:                            d.Registration,
		Profiles:                                profiles,
		ProfilesTotal:                           d.ProfilesTotal,
		ProfilesTruncated:                       truncated,
		Applied:                                 applied,
		AppliedGroupsTotal:                      appliedTotal,
		AppliedOmittedGroups:                    omittedGroups,
		AppliedState:                            d.AppliedState,
		AppliedUnavailableCode:                  d.AppliedUnavailableCode,
		AppliedTruncated:                        d.AppliedTruncated || appliedTrunc || d.AppliedOmittedGroups > 0,
		TargetingDisagreements:                  disagreements,
		TargetingDisagreementsTotal:             disagreementsTotal,
		TargetingDisagreementsTruncated:         disagreementsTrunc,
		TargetingDisagreementsTotalIsLowerBound: d.TargetingDisagreementsTotalIsLowerBound,
		Partial:                                 d.Partial || truncated || disagreementsTrunc,
		Coverage:                                d.Coverage,
	}
}

func projectSveltosProfileContext(d sveltos.ProfileDetail) *resourcecontext.SveltosProfileContext {
	out := projectSveltosProfileContextUnbudgeted(d)
	enforceMCPProfileContextBudget(out, mcpSveltosContextMaxBytes)
	return out
}

func projectSveltosProfileContextUnbudgeted(d sveltos.ProfileDetail) *resourcecontext.SveltosProfileContext {
	evidenceTruncated := d.EvidenceTruncated
	targets := d.Targets.Items
	if len(targets) > 0 {
		bounded := make([]sveltos.TargetDetail, len(targets))
		for i, t := range targets {
			var trunc bool
			bounded[i], trunc = boundMCPTargetEvidence(t)
			if trunc {
				evidenceTruncated = true
			}
		}
		targets = bounded
	}
	var selected *sveltos.SelectedTarget
	if d.SelectedTarget != nil {
		sel := *d.SelectedTarget
		if sel.Target != nil {
			t, trunc := boundMCPTargetEvidence(*sel.Target)
			if trunc {
				evidenceTruncated = true
			}
			sel.Target = &t
		}
		if sel.RemovalPreview != nil {
			rp, trunc := boundMCPTargetEvidence(*sel.RemovalPreview)
			if trunc {
				evidenceTruncated = true
			}
			sel.RemovalPreview = &rp
		}
		selected = &sel
	}
	removalPreviews := d.RemovalPreviews
	if len(removalPreviews) > 0 {
		bounded := make([]sveltos.TargetDetail, len(removalPreviews))
		for i, rp := range removalPreviews {
			var trunc bool
			bounded[i], trunc = boundMCPTargetEvidence(rp)
			if trunc {
				evidenceTruncated = true
			}
		}
		removalPreviews = bounded
	}
	planTotal := d.PlanOverviewTotal
	if planTotal == 0 {
		planTotal = len(d.PlanOverview) + d.PlanOverviewOmittedGroups
	}
	planOverview, omittedPlanGroups, planTrunc := boundMCPPlanOverview(d.PlanOverview)
	omittedPlanGroups += d.PlanOverviewOmittedGroups
	if planTrunc {
		evidenceTruncated = true
	}
	out := &resourcecontext.SveltosProfileContext{
		Kind:                      d.Kind,
		Namespace:                 d.Namespace,
		Name:                      d.Name,
		SyncMode:                  d.SyncMode,
		StopMatchingBehavior:      d.SpecSummary.StopMatchingBehavior,
		ModeNote:                  d.ModeNote,
		Paused:                    d.Paused,
		PauseState:                d.PauseState,
		Delivery:                  d.Delivery,
		Partial:                   d.Partial,
		HasClusterPausedTarget:    d.HasClusterPausedTarget,
		HasNonRetriableFailure:    d.HasNonRetriableFailure,
		Targets:                   targets,
		TargetsTotal:              d.Targets.Total,
		TargetsTruncated:          d.Targets.HasMore,
		SelectedTarget:            selected,
		Cleanup:                   d.Cleanup,
		CleanupTotal:              d.CleanupTotal,
		CleanupTruncated:          d.CleanupTruncated,
		RemovalPreviews:           removalPreviews,
		RemovalPreviewsTotal:      d.RemovalPreviewsTotal,
		RemovalPreviewsTruncated:  d.RemovalPreviewsTruncated,
		PlanOverview:              planOverview,
		PlanOverviewTotal:         planTotal,
		PlanOverviewOmittedGroups: omittedPlanGroups,
		PlanUnavailableCount:      d.PlanUnavailableCount,
		Targeting:                 d.Targeting,
		TargetingTotal:            d.TargetingTotal,
		TargetingTruncated:        d.TargetingTruncated,
		EvidenceTruncated:         evidenceTruncated,
		Coverage:                  d.Coverage,
	}
	return out
}

func encodedJSONSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

const mcpSveltosClipReasonBytes = 128

func clipMCPReason(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		if s == "" {
			return "", false
		}
		return "", true
	}
	if len(s) <= maxBytes {
		return s, false
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return s[:maxBytes], true
	}
	n := maxBytes - len(ellipsis)
	for n > 0 && (s[n]&0xc0) == 0x80 {
		n--
	}
	return s[:n] + ellipsis, true
}

func clipTargetDetailReasons(t *sveltos.TargetDetail, maxBytes int) bool {
	if t == nil {
		return false
	}
	changed := false
	clip := func(dst *string) {
		if v, ok := clipMCPReason(*dst, maxBytes); ok {
			*dst = v
			changed = true
		}
	}
	clip(&t.Reason)
	clip(&t.ProfileFailure)
	clip(&t.SummaryFailure)
	clip(&t.ClusterPausedReason)
	clip(&t.SummarySuspension)
	clip(&t.Dependencies)
	for i := range t.Features {
		clip(&t.Features[i].FailureMessage)
		clip(&t.Features[i].FailureReason)
	}
	for i := range t.HelmReleases {
		clip(&t.HelmReleases[i].FailureMessage)
		clip(&t.HelmReleases[i].ConflictMessage)
	}
	if t.Plan != nil {
		clip(&t.Plan.Unavailable)
	}
	if t.Applied != nil {
		clip(&t.Applied.Unavailable)
	}
	return changed
}

func enforceMCPProfileContextBudget(out *resourcecontext.SveltosProfileContext, budget int) {
	enforceMCPProfileContextBudgetWithMeasure(out, budget, func() int { return encodedJSONSize(out) })
}

func enforceMCPProfileContextBudgetWithMeasure(out *resourcecontext.SveltosProfileContext, budget int, measure func() int) {
	if out == nil || budget <= 0 {
		return
	}
	var trimmedDiffs, trimmedEntries, trimmedAppliedRows, trimmedTargets, trimmedCleanup, trimmedHaltedBy, trimmedTargeting int
	var clippedReasons bool
	initialOmittedGroups := out.PlanOverviewOmittedGroups

	stripPlanDiffs := func(p *sveltos.Plan) {
		for i := range p.Entries {
			if p.Entries[i].Diff != "" {
				p.Entries[i].Diff = ""
				p.Entries[i].DiffTruncated = true
				p.Truncated = true
				trimmedDiffs++
			}
		}
	}
	stripPlanEntries := func(p *sveltos.Plan) {
		if len(p.Entries) > 0 {
			trimmedEntries += len(p.Entries)
			p.Entries = nil
			p.Truncated = true
		}
	}

	// Stage 1: trim diffs across planOverview, targets, and removalPreviews (keeping selectedTarget intact).
	if measure() > budget {
		for i := range out.PlanOverview {
			stripPlanDiffs(&out.PlanOverview[i].Plan)
		}
		for i := range out.Targets {
			if out.Targets[i].Plan != nil {
				stripPlanDiffs(&out.Targets[i].Plan.Plan)
			}
		}
		for i := range out.RemovalPreviews {
			if out.RemovalPreviews[i].Plan != nil {
				stripPlanDiffs(&out.RemovalPreviews[i].Plan.Plan)
			}
		}
	}

	// Stage 2: trim plan entries and applied rows on list items while preserving summaries and totals.
	if measure() > budget {
		for i := range out.PlanOverview {
			stripPlanEntries(&out.PlanOverview[i].Plan)
		}
		for i := range out.Targets {
			if out.Targets[i].Plan != nil {
				stripPlanEntries(&out.Targets[i].Plan.Plan)
			}
			if out.Targets[i].Applied != nil && (len(out.Targets[i].Applied.Resources) > 0 || len(out.Targets[i].Applied.Charts) > 0) {
				trimmedAppliedRows += len(out.Targets[i].Applied.Resources) + len(out.Targets[i].Applied.Charts)
				out.Targets[i].Applied.Resources = nil
				out.Targets[i].Applied.Charts = nil
				out.Targets[i].Applied.Truncated = true
			}
		}
		for i := range out.RemovalPreviews {
			if out.RemovalPreviews[i].Plan != nil {
				stripPlanEntries(&out.RemovalPreviews[i].Plan.Plan)
			}
		}
	}

	refreshNotes := func() {
		var notes []string
		if trimmedDiffs > 0 {
			notes = append(notes, fmt.Sprintf("%d diffs trimmed", trimmedDiffs))
		}
		if trimmedEntries > 0 {
			notes = append(notes, fmt.Sprintf("%d plan entries omitted", trimmedEntries))
		}
		if trimmedAppliedRows > 0 {
			notes = append(notes, fmt.Sprintf("%d applied rows omitted", trimmedAppliedRows))
		}
		if out.PlanOverviewOmittedGroups > 0 {
			notes = append(notes, fmt.Sprintf("%d plan groups omitted", out.PlanOverviewOmittedGroups))
		}
		if clippedReasons {
			notes = append(notes, "reasons clipped")
		}
		if trimmedCleanup > 0 {
			notes = append(notes, fmt.Sprintf("%d cleanup rows omitted", trimmedCleanup))
		}
		if trimmedHaltedBy > 0 {
			notes = append(notes, fmt.Sprintf("%d halted-wave references omitted", trimmedHaltedBy))
		}
		if trimmedTargeting > 0 {
			notes = append(notes, fmt.Sprintf("%d targeting explanations omitted", trimmedTargeting))
		}
		if trimmedTargets > 0 {
			notes = append(notes, fmt.Sprintf("%d target rows omitted", trimmedTargets))
		}
		if trimmedDiffs > 0 || trimmedEntries > 0 || trimmedAppliedRows > 0 || out.PlanOverviewOmittedGroups > initialOmittedGroups {
			out.EvidenceTruncated = true
		}
		if len(notes) > 0 {
			out.EvidenceOmitted = "MCP response budget reached: " + strings.Join(notes, ", ") + "."
		}
	}

	// Stage 3: clear member target lists on plan groups, then drop tail plan groups.
	refreshNotes()
	if measure() > budget {
		for i := range out.PlanOverview {
			if len(out.PlanOverview[i].Targets) > 0 {
				if out.PlanOverview[i].TargetsTotal == 0 {
					out.PlanOverview[i].TargetsTotal = len(out.PlanOverview[i].Targets)
				}
				out.PlanOverview[i].Targets = []sveltos.ClusterRef{}
				out.PlanOverview[i].Truncated = true
			}
		}
		refreshNotes()
	}
	for len(out.PlanOverview) > 0 && measure() > budget {
		out.PlanOverview = out.PlanOverview[:len(out.PlanOverview)-1]
		out.PlanOverviewOmittedGroups++
		refreshNotes()
	}

	// Stage 4: clip free-form reasons and messages across targets, cleanup, and targeting rows.
	if measure() > budget {
		for i := range out.Targets {
			if clipTargetDetailReasons(&out.Targets[i], mcpSveltosClipReasonBytes) {
				clippedReasons = true
			}
		}
		for i := range out.RemovalPreviews {
			if clipTargetDetailReasons(&out.RemovalPreviews[i], mcpSveltosClipReasonBytes) {
				clippedReasons = true
			}
		}
		for i := range out.Cleanup {
			if v, ok := clipMCPReason(out.Cleanup[i].Reason, mcpSveltosClipReasonBytes); ok {
				out.Cleanup[i].Reason = v
				clippedReasons = true
			}
		}
		for i := range out.Targeting {
			if clipTargetingExplanation(&out.Targeting[i], mcpSveltosClipReasonBytes) {
				clippedReasons = true
			}
		}
		refreshNotes()
	}

	// Stage 5: drop cleanup rows, removal previews, and targeting details while
	// keeping counts and preserving priority-1 delivery (including RolloutHaltedBy).
	if measure() > budget && len(out.Cleanup) > 0 {
		if out.CleanupTotal < len(out.Cleanup) {
			out.CleanupTotal = len(out.Cleanup)
		}
		trimmedCleanup += len(out.Cleanup)
		out.Cleanup = nil
		out.CleanupTruncated = true
		out.Partial = true
		refreshNotes()
	}
	if measure() > budget && len(out.RemovalPreviews) > 0 {
		if out.RemovalPreviewsTotal < len(out.RemovalPreviews) {
			out.RemovalPreviewsTotal = len(out.RemovalPreviews)
		}
		out.RemovalPreviews = nil
		out.RemovalPreviewsTruncated = true
		out.Partial = true
		refreshNotes()
	}
	if measure() > budget && len(out.Targeting) > 0 {
		for i := range out.Targeting {
			if len(out.Targeting[i].Checks) > 0 {
				if out.Targeting[i].ChecksTotal == 0 {
					out.Targeting[i].ChecksTotal = len(out.Targeting[i].Checks)
				}
				out.Targeting[i].Checks = []sveltos.TargetingCheck{}
				out.Targeting[i].ChecksTruncated = true
				out.TargetingTruncated = true
			}
		}
		refreshNotes()
	}
	for len(out.Targeting) > 0 && measure() > budget {
		if out.TargetingTotal < len(out.Targeting) {
			out.TargetingTotal = len(out.Targeting)
		}
		out.Targeting = out.Targeting[:len(out.Targeting)-1]
		out.TargetingTruncated = true
		out.Partial = true
		trimmedTargeting++
		refreshNotes()
	}

	// Stage 6: drop tail target rows while protecting selectedTarget + delivery + coverage.
	for len(out.Targets) > 0 && measure() > budget {
		if out.TargetsTotal < len(out.Targets) {
			out.TargetsTotal = len(out.Targets)
		}
		out.Targets = out.Targets[:len(out.Targets)-1]
		out.TargetsTruncated = true
		out.Partial = true
		trimmedTargets++
		refreshNotes()
	}

	// Stage 7 (only if still over budget): trim selectedTarget's large evidence arrays
	// while keeping selectedTarget identity, membership, state, delivery, and coverage.
	if out.SelectedTarget != nil && measure() > budget {
		if out.SelectedTarget.Target != nil {
			if out.SelectedTarget.Target.Plan != nil {
				stripPlanDiffs(&out.SelectedTarget.Target.Plan.Plan)
				if measure() > budget {
					stripPlanEntries(&out.SelectedTarget.Target.Plan.Plan)
				}
			}
			if measure() > budget && out.SelectedTarget.Target.Applied != nil {
				trimmedAppliedRows += len(out.SelectedTarget.Target.Applied.Resources) + len(out.SelectedTarget.Target.Applied.Charts)
				out.SelectedTarget.Target.Applied.Resources = nil
				out.SelectedTarget.Target.Applied.Charts = nil
				out.SelectedTarget.Target.Applied.Truncated = true
			}
			if measure() > budget {
				if clipTargetDetailReasons(out.SelectedTarget.Target, mcpSveltosClipReasonBytes) {
					clippedReasons = true
				}
			}
		}
		if out.SelectedTarget.RemovalPreview != nil && measure() > budget {
			if out.SelectedTarget.RemovalPreview.Plan != nil {
				stripPlanDiffs(&out.SelectedTarget.RemovalPreview.Plan.Plan)
				if measure() > budget {
					stripPlanEntries(&out.SelectedTarget.RemovalPreview.Plan.Plan)
				}
			}
			if measure() > budget {
				if clipTargetDetailReasons(out.SelectedTarget.RemovalPreview, mcpSveltosClipReasonBytes) {
					clippedReasons = true
				}
			}
		}
		if out.SelectedTarget.Cleanup != nil && measure() > budget {
			if v, ok := clipMCPReason(out.SelectedTarget.Cleanup.Reason, mcpSveltosClipReasonBytes); ok {
				out.SelectedTarget.Cleanup.Reason = v
				clippedReasons = true
			}
		}
		if out.SelectedTarget.Targeting != nil && measure() > budget {
			if len(out.SelectedTarget.Targeting.Checks) > 0 {
				if out.SelectedTarget.Targeting.ChecksTotal == 0 {
					out.SelectedTarget.Targeting.ChecksTotal = len(out.SelectedTarget.Targeting.Checks)
				}
				out.SelectedTarget.Targeting.Checks = []sveltos.TargetingCheck{}
				out.SelectedTarget.Targeting.ChecksTruncated = true
			}
			if clipTargetingExplanation(out.SelectedTarget.Targeting, mcpSveltosClipReasonBytes) {
				clippedReasons = true
			}
		}
		refreshNotes()
	}

	// Stage 8 (bounded-core fallback): only if still over budget after trimming all
	// optional evidence, shed secondary envelope metadata while marking Partial.
	if measure() > budget && out.ModeNote != nil {
		out.ModeNote = nil
		out.Partial = true
		refreshNotes()
	}
	if measure() > budget && len(out.Delivery.RolloutHaltedBy) > 0 {
		if out.RolloutHaltedByTotal < len(out.Delivery.RolloutHaltedBy) {
			out.RolloutHaltedByTotal = len(out.Delivery.RolloutHaltedBy)
		}
		trimmedHaltedBy += len(out.Delivery.RolloutHaltedBy)
		out.Delivery.RolloutHaltedBy = nil
		out.Partial = true
		refreshNotes()
	}
	if measure() > budget && out.SelectedTarget != nil {
		if out.SelectedTarget.Targeting != nil {
			out.SelectedTarget.Targeting = nil
			out.Partial = true
			refreshNotes()
		}
		if measure() > budget && out.SelectedTarget.RemovalPreview != nil {
			out.SelectedTarget.RemovalPreview = nil
			out.Partial = true
			refreshNotes()
		}
		if measure() > budget && out.SelectedTarget.Cleanup != nil {
			out.SelectedTarget.Cleanup = nil
			out.Partial = true
			refreshNotes()
		}
		if measure() > budget && out.SelectedTarget.Target != nil {
			out.SelectedTarget.Target.Features = nil
			out.SelectedTarget.Target.HelmReleases = nil
			out.SelectedTarget.Target.Plan = nil
			out.SelectedTarget.Target.Applied = nil
			out.Partial = true
			refreshNotes()
		}
	}
	if measure() > budget && len(out.Coverage) > 0 {
		out.Coverage = nil
		out.Partial = true
		refreshNotes()
	}
	refreshNotes()
}

func clipTargetingExplanation(e *sveltos.TargetExplanation, maxBytes int) bool {
	if e == nil {
		return false
	}
	changed := false
	if v, ok := clipMCPReason(e.Reason, maxBytes); ok {
		e.Reason = v
		changed = true
	}
	for i := range e.Checks {
		if v, ok := clipMCPReason(e.Checks[i].Text, maxBytes); ok {
			e.Checks[i].Text = v
			changed = true
		}
	}
	return changed
}

func enforceMCPClusterContextBudget(out *resourcecontext.SveltosClusterContext, budget int) {
	enforceMCPClusterContextBudgetWithMeasure(out, budget, func() int { return encodedJSONSize(out) })
}

func enforceMCPClusterContextBudgetWithMeasure(out *resourcecontext.SveltosClusterContext, budget int, measure func() int) {
	if out == nil || budget <= 0 {
		return
	}
	var trimmedRows, trimmedProfiles, trimmedDisagreements int
	var trimmedDisagreementChecks, clippedReasons bool
	refreshNotes := func() {
		var notes []string
		if trimmedDisagreementChecks {
			notes = append(notes, "targeting disagreement checks omitted")
		}
		if trimmedDisagreements > 0 {
			notes = append(notes, fmt.Sprintf("%d targeting disagreements omitted", trimmedDisagreements))
		}
		if trimmedRows > 0 {
			notes = append(notes, fmt.Sprintf("%d applied rows omitted", trimmedRows))
		}
		if out.AppliedOmittedGroups > 0 {
			notes = append(notes, fmt.Sprintf("%d applied groups omitted", out.AppliedOmittedGroups))
		}
		if clippedReasons {
			notes = append(notes, "reasons clipped")
		}
		if trimmedProfiles > 0 {
			notes = append(notes, fmt.Sprintf("%d profile rows omitted", trimmedProfiles))
		}
		if len(notes) > 0 {
			out.EvidenceOmitted = "MCP response budget reached: " + strings.Join(notes, ", ") + "."
		}
	}
	// Stage 1: trim targeting-disagreement checks (keeping counts), then drop
	// disagreement samples (keeping totals) before stripping applied evidence.
	if measure() > budget && len(out.TargetingDisagreements) > 0 {
		for i := range out.TargetingDisagreements {
			if len(out.TargetingDisagreements[i].Explanation.Checks) > 0 {
				if out.TargetingDisagreements[i].Explanation.ChecksTotal == 0 {
					out.TargetingDisagreements[i].Explanation.ChecksTotal = len(out.TargetingDisagreements[i].Explanation.Checks)
				}
				out.TargetingDisagreements[i].Explanation.Checks = []sveltos.TargetingCheck{}
				out.TargetingDisagreements[i].Explanation.ChecksTruncated = true
				out.TargetingDisagreementsTruncated = true
				trimmedDisagreementChecks = true
			}
		}
		refreshNotes()
	}
	if measure() > budget && len(out.TargetingDisagreements) > 0 {
		for i := range out.TargetingDisagreements {
			if clipTargetingExplanation(&out.TargetingDisagreements[i].Explanation, mcpSveltosClipReasonBytes) {
				clippedReasons = true
			}
		}
		refreshNotes()
	}
	for len(out.TargetingDisagreements) > 0 && measure() > budget {
		if out.TargetingDisagreementsTotal < len(out.TargetingDisagreements) {
			out.TargetingDisagreementsTotal = len(out.TargetingDisagreements)
		}
		out.TargetingDisagreements = out.TargetingDisagreements[:len(out.TargetingDisagreements)-1]
		out.TargetingDisagreementsTruncated = true
		out.Partial = true
		trimmedDisagreements++
		refreshNotes()
	}
	// Stage 2: omit rows from tail applied groups while keeping group summaries and totals.
	for i := len(out.Applied) - 1; i >= 0 && measure() > budget; i-- {
		if len(out.Applied[i].Resources) > 0 || len(out.Applied[i].Charts) > 0 {
			trimmedRows += len(out.Applied[i].Resources) + len(out.Applied[i].Charts)
			out.Applied[i].Resources = nil
			out.Applied[i].Charts = nil
			out.Applied[i].Truncated = true
			out.AppliedTruncated = true
			refreshNotes()
		}
	}
	// Stage 3: drop tail applied groups only if even summary-only groups exceed budget.
	refreshNotes()
	for len(out.Applied) > 0 && measure() > budget {
		out.Applied = out.Applied[:len(out.Applied)-1]
		out.AppliedOmittedGroups++
		out.AppliedTruncated = true
		refreshNotes()
	}
	// Stage 4: clip free-form reasons/messages on profile rows and cluster registration.
	if measure() > budget {
		for i := range out.Profiles {
			if v, ok := clipMCPReason(out.Profiles[i].Reason, mcpSveltosClipReasonBytes); ok {
				out.Profiles[i].Reason = v
				clippedReasons = true
			}
		}
		if v, ok := clipMCPReason(out.Registration.Reason, mcpSveltosClipReasonBytes); ok {
			out.Registration.Reason = v
			clippedReasons = true
		}
		refreshNotes()
	}
	// Stage 5: drop tail profile rows while keeping totals.
	for len(out.Profiles) > 0 && measure() > budget {
		if out.ProfilesTotal < len(out.Profiles) {
			out.ProfilesTotal = len(out.Profiles)
		}
		out.Profiles = out.Profiles[:len(out.Profiles)-1]
		out.ProfilesTruncated = true
		out.Partial = true
		trimmedProfiles++
		refreshNotes()
	}
	// Safety floor: trim registration metadata if still over budget.
	if measure() > budget {
		out.Registration.Labels = nil
		out.Registration.Reason = ""
		out.Coverage = nil
		out.Partial = true
		refreshNotes()
	}
	refreshNotes()
}

func boundMCPTargetEvidence(t sveltos.TargetDetail) (sveltos.TargetDetail, bool) {
	truncated := false
	if t.Applied != nil {
		ev := *t.Applied
		if len(ev.Resources) > mcpSveltosAppliedResourcesLimit {
			ev.Resources = ev.Resources[:mcpSveltosAppliedResourcesLimit]
			ev.Truncated = true
			truncated = true
		}
		if len(ev.Charts) > mcpSveltosAppliedChartsLimit {
			ev.Charts = ev.Charts[:mcpSveltosAppliedChartsLimit]
			ev.Truncated = true
			truncated = true
		}
		t.Applied = &ev
	}
	if t.Plan != nil {
		pe := *t.Plan
		var pTrunc bool
		pe.Plan, pTrunc = boundMCPPlan(pe.Plan)
		if pTrunc {
			truncated = true
		}
		t.Plan = &pe
	}
	return t, truncated
}

func boundMCPPlan(p sveltos.Plan) (sveltos.Plan, bool) {
	truncated := false
	if len(p.Entries) > mcpSveltosPlanEntriesLimit {
		p.Entries = p.Entries[:mcpSveltosPlanEntriesLimit]
		p.Truncated = true
		truncated = true
	}
	if len(p.Entries) > 0 {
		entries := make([]sveltos.PlanEntry, len(p.Entries))
		copy(entries, p.Entries)
		for i := range entries {
			if len(entries[i].Diff) > mcpSveltosPlanDiffBytes {
				entries[i].Diff = entries[i].Diff[:mcpSveltosPlanDiffBytes] + "\n… (truncated)"
				entries[i].DiffTruncated = true
				truncated = true
			}
		}
		p.Entries = entries
	}
	return p, truncated
}

func boundMCPPlanOverview(groups []sveltos.PlanGroup) ([]sveltos.PlanGroup, int, bool) {
	if len(groups) == 0 {
		return nil, 0, false
	}
	truncated := false
	omitted := 0
	if len(groups) > mcpSveltosPlanGroupsLimit {
		omitted = len(groups) - mcpSveltosPlanGroupsLimit
		groups = groups[:mcpSveltosPlanGroupsLimit]
		truncated = true
	}
	out := make([]sveltos.PlanGroup, len(groups))
	for i, g := range groups {
		var pTrunc bool
		g.Plan, pTrunc = boundMCPPlan(g.Plan)
		if pTrunc {
			truncated = true
		}
		out[i] = g
	}
	return out, omitted, truncated
}

func boundMCPAppliedGroups(groups []sveltos.AppliedGroup) ([]sveltos.AppliedGroup, int, bool) {
	if len(groups) == 0 {
		return nil, 0, false
	}
	truncated := false
	omitted := 0
	if len(groups) > mcpSveltosAppliedGroupsLimit {
		omitted = len(groups) - mcpSveltosAppliedGroupsLimit
		groups = groups[:mcpSveltosAppliedGroupsLimit]
		truncated = true
	}
	out := make([]sveltos.AppliedGroup, len(groups))
	for i, g := range groups {
		if len(g.Resources) > mcpSveltosAppliedResourcesLimit {
			g.Resources = g.Resources[:mcpSveltosAppliedResourcesLimit]
			g.Truncated = true
			truncated = true
		}
		if len(g.Charts) > mcpSveltosAppliedChartsLimit {
			g.Charts = g.Charts[:mcpSveltosAppliedChartsLimit]
			g.Truncated = true
			truncated = true
		}
		out[i] = g
	}
	return out, omitted, truncated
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
		if !sveltosAPIInstalled(conn) {
			return "", "", "", false, false
		}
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

func capSveltosProfileResourceArrays(resource any, maxEntries int) {
	projectAndCapSveltosProfileResourceArrays(resource, maxEntries, server.SveltosTargetVisibility{AllNamespaces: true})
}

func sveltosStatusClusterEntryNamespace(entry any) string {
	m, ok := entry.(map[string]any)
	if !ok || m == nil {
		return ""
	}
	if ns, _ := m["namespace"].(string); ns != "" {
		return ns
	}
	if ref, ok := m["clusterRef"].(map[string]any); ok && ref != nil {
		if ns, _ := ref["namespace"].(string); ns != "" {
			return ns
		}
	}
	return ""
}

func projectAndCapSveltosProfileResourceArrays(resource any, maxEntries int, vis server.SveltosTargetVisibility) {
	m, ok := resource.(map[string]any)
	if !ok || m == nil || maxEntries <= 0 {
		return
	}
	kind, _ := m["kind"].(string)
	if kind != "ClusterProfile" && kind != "Profile" {
		return
	}
	status, ok := m["status"].(map[string]any)
	if !ok || status == nil {
		return
	}
	profileNS := ""
	if meta, ok := m["metadata"].(map[string]any); ok && meta != nil {
		profileNS, _ = meta["namespace"].(string)
	}
	allowNS := func(ns string) bool {
		if kind == "Profile" && profileNS != "" && ns != profileNS {
			return false
		}
		if vis.Allowed != nil && !vis.Allowed(ns) {
			return false
		}
		return true
	}
	filterAndCap := func(items []any) ([]any, int, bool) {
		filtered := make([]any, 0, len(items))
		for _, item := range items {
			if allowNS(sveltosStatusClusterEntryNamespace(item)) {
				filtered = append(filtered, item)
			}
		}
		total := len(filtered)
		if total > maxEntries {
			return filtered[:maxEntries], total, true
		}
		return filtered, total, false
	}
	if raw, ok := status["matchingClusters"].([]any); ok {
		capped, total, trunc := filterAndCap(raw)
		status["matchingClusters"] = capped
		status["matchingClustersTotal"] = total
		status["matchingClustersTruncated"] = trunc
	}
	for _, field := range []string{"updatedClusters", "updatingClusters", "failedClusters"} {
		switch v := status[field].(type) {
		case []any:
			capped, total, trunc := filterAndCap(v)
			status[field] = capped
			status[field+"Total"] = total
			status[field+"Truncated"] = trunc
		case map[string]any:
			if clusters, ok := v["clusters"].([]any); ok {
				capped, total, trunc := filterAndCap(clusters)
				v["clusters"] = capped
				status[field+"Total"] = total
				status[field+"Truncated"] = trunc
			}
		}
	}
	if kind == "ClusterProfile" && !vis.AllNamespaces {
		status["clusterRefsScope"] = "visible_namespaces_only"
	}
}

func shrinkSveltosMinifiedResource(resource *any, budget int, measure func() int) {
	if resource == nil || *resource == nil || measure() <= budget {
		return
	}
	m, ok := (*resource).(map[string]any)
	if !ok || m == nil {
		return
	}
	// Step 1: drop spec and keep minimal metadata + capped status summary.
	delete(m, "spec")
	if meta, ok := m["metadata"].(map[string]any); ok {
		compactMeta := map[string]any{}
		for _, k := range []string{"name", "namespace", "uid", "resourceVersion"} {
			if v, exists := meta[k]; exists {
				compactMeta[k] = v
			}
		}
		m["metadata"] = compactMeta
	}
	if measure() <= budget {
		return
	}
	// Step 2: drop status cluster arrays while keeping totals and scope marker.
	if status, ok := m["status"].(map[string]any); ok {
		for _, field := range []string{"matchingClusters", "updatedClusters", "updatingClusters", "failedClusters"} {
			if _, exists := status[field]; exists {
				delete(status, field)
				status[field+"Truncated"] = true
			}
		}
	}
	if measure() <= budget {
		return
	}
	// Step 3: reduce status to totals/scope counters before deleting status entirely.
	if status, ok := m["status"].(map[string]any); ok {
		summary := map[string]any{}
		for _, k := range []string{
			"matchingClustersTotal", "matchingClustersTruncated",
			"updatedClustersTotal", "updatedClustersTruncated",
			"updatingClustersTotal", "updatingClustersTruncated",
			"failedClustersTotal", "failedClustersTruncated",
			"clusterRefsScope",
		} {
			if v, exists := status[k]; exists {
				summary[k] = v
			}
		}
		if len(summary) > 0 {
			m["status"] = summary
		} else {
			delete(m, "status")
		}
	}
	if measure() <= budget {
		return
	}
	delete(m, "status")
}

func enforceMCPSveltosCombinedBudget(
	resource *any,
	profileCtx *resourcecontext.SveltosProfileContext,
	clusterCtx *resourcecontext.SveltosClusterContext,
	measure func() int,
	budget int,
) {
	if budget <= 0 || measure() <= budget {
		return
	}
	// Priority 3 trimmed first: shrink optional minified resource.
	shrinkSveltosMinifiedResource(resource, budget, measure)
	if measure() <= budget {
		return
	}
	// Priority 2 trimmed next while protecting priority 1 (selectedTarget + delivery + coverage).
	if profileCtx != nil {
		enforceMCPProfileContextBudgetWithMeasure(profileCtx, budget, measure)
	}
	if clusterCtx != nil && measure() > budget {
		enforceMCPClusterContextBudgetWithMeasure(clusterCtx, budget, measure)
	}
}

func handleSveltosDiagnose(ctx context.Context, input diagnoseInput, canonicalKind, group, resource string, clusterScoped bool) (*mcp.CallToolResult, any, error) {
	var selectedTarget *sveltos.TargetKey
	if strings.TrimSpace(input.Target) != "" && (canonicalKind == "ClusterProfile" || canonicalKind == "Profile") {
		tk, err := sveltos.ParseTargetKey(input.Target)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid_request: invalid target %q: %w", input.Target, err)
		}
		selectedTarget = &tk
	}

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

	readAuth := mcpSveltosReadAuth(ctx)
	var minified any = aicontext.MinifyUnstructured(u, aicontext.LevelDetail)
	if canonicalKind == "ClusterProfile" || canonicalKind == "Profile" {
		vis := server.SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
		projectAndCapSveltosProfileResourceArrays(minified, mcpSveltosStatusClusterCap, vis)
	}
	ds := &diagnoseSveltos{}
	var gd *gitopsDiagnosis

	switch canonicalKind {
	case "ClusterProfile", "Profile":
		var explainTargets []sveltos.TargetKey
		if selectedTarget != nil {
			explainTargets = []sveltos.TargetKey{*selectedTarget}
		}
		detail, changed, detailErr := server.ReadSveltosProfileDetailWithOptions(
			ctx,
			readAuth,
			conn,
			started,
			startedDynamic,
			u,
			nil,
			selectedTarget,
			mcpSveltosTargetsLimit,
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
			server.SveltosProfileDetailOptions{
				IncludeEvidence:        true,
				IncludePlanOverview:    true,
				ExplainTargets:         explainTargets,
				AutoExplainZeroTargets: selectedTarget == nil,
			},
		)
		if changed {
			return nil, nil, errConnectionChanged()
		}
		if detailErr != nil {
			return nil, nil, fmt.Errorf("failed to build Sveltos profile diagnosis: %w", detailErr)
		}
		ds.Profile = projectSveltosProfileContextUnbudgeted(detail)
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
		target := sveltos.ClusterRef{
			Group:     group,
			Kind:      canonicalKind,
			Namespace: u.GetNamespace(),
			Name:      u.GetName(),
			UID:       string(u.GetUID()),
		}
		detail, changed, detailErr := server.ReadSveltosClusterDetailWithOptions(
			ctx,
			readAuth,
			conn,
			started,
			startedDynamic,
			target,
			server.SveltosClusterRegistrationRead{Object: u},
			resourceapi.MCPSetLimit,
			aicontext.RedactSecrets,
			server.SveltosClusterDetailOptions{
				IncludeApplied:               true,
				IncludeTargetingExplanations: true,
				TargetingDisagreementsLimit:  mcpSveltosDisagreementsLimit,
			},
		)
		if changed {
			return nil, nil, errConnectionChanged()
		}
		if detailErr != nil {
			return nil, nil, fmt.Errorf("failed to build Sveltos cluster diagnosis: %w", detailErr)
		}
		ds.Cluster = projectSveltosClusterContextUnbudgeted(detail)
		gd = &gitopsDiagnosis{Tool: "sveltos", Suspended: detail.Registration.Paused}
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
	type diagnoseSveltosBudgetPayload struct {
		Resource any              `json:"resource,omitempty"`
		Sveltos  *diagnoseSveltos `json:"sveltos,omitempty"`
	}
	enforceMCPSveltosCombinedBudget(&resp.Resource, ds.Profile, ds.Cluster, func() int {
		return encodedJSONSize(diagnoseSveltosBudgetPayload{Resource: resp.Resource, Sveltos: resp.Sveltos})
	}, mcpSveltosContextMaxBytes)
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

	var selectedTarget *sveltos.TargetKey
	if summaryFacts != nil && summaryFacts.Target != nil {
		k := summaryFacts.Target.Key()
		selectedTarget = &k
	}
	detail, changed, detailErr := server.ReadSveltosProfileDetailWithOptions(
		ctx,
		mcpSveltosReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		parentObj,
		nil,
		selectedTarget,
		mcpSveltosTargetsLimit,
		resourceapi.MCPSetLimit,
		aicontext.RedactSecrets,
		server.SveltosProfileDetailOptions{
			IncludeEvidence: true,
		},
	)
	if changed {
		return nil, "", true
	}
	if detailErr != nil {
		return nil, fmt.Sprintf("Parent %s delivery detail unavailable: %s", ownerKind, aicontext.RedactSecrets(detailErr.Error())), false
	}
	return projectSveltosProfileContext(detail), "", false
}
