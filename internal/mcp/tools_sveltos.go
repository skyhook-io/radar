package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"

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
	mcpSveltosCleanupLimit          = 10
	mcpSveltosProfilesLimit         = 20
	mcpSveltosAppliedGroupsLimit    = 10
	mcpSveltosAppliedResourcesLimit = 25
	mcpSveltosAppliedChartsLimit    = 15
	mcpSveltosPlanEntriesLimit      = 25
	mcpSveltosPlanGroupsLimit       = 10
	mcpSveltosPlanDiffBytes         = 2 << 10
	mcpSveltosDisagreementsLimit    = 10
	mcpSveltosChecksLimit           = 20
	mcpSveltosStatusClusterCap      = 50
	mcpSveltosHaltedByCap           = 10
	mcpSveltosStringCap             = 512
)

var (
	mcpSveltosClusterEnrichMaxCount = 200
	mcpSveltosContextMaxBytes       = 64 << 10
)

// resourcecontext.SveltosContext carries derived Sveltos delivery context for diagnose on
// ClusterProfile, Profile, ClusterSummary, SveltosCluster, and CAPI Cluster objects.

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
		Budget: readscope.NewAccessBudget(readscope.MaxAccessChecks),
	}
}

func newMCPSveltosReportProjector(ctx context.Context, verb string, budget *atomic.Int32) *k8s.SveltosReportProjector {
	if user, _ := resolveUserPerms(ctx); user == nil {
		return k8s.NewSveltosReportProjectorWithPolicy(k8s.BoundOrCurrent(ctx), verb, k8s.ReportAccessChecker{Unauthenticated: true})
	}
	return k8s.NewSveltosReportProjectorWithPolicy(k8s.BoundOrCurrent(ctx), verb, mcpReportAccessChecker(ctx, budget))
}

func projectMCPSveltosReport(ctx context.Context, u *unstructured.Unstructured, verb string) *unstructured.Unstructured {
	if !k8score.IsSveltosClusterReport(u) {
		return u
	}
	return newMCPSveltosReportProjector(ctx, verb, nil).Project(ctx, u)
}

func projectMCPSveltosReportList(ctx context.Context, items []*unstructured.Unstructured, seeded *k8s.ReportNamespaceAccess, budget *atomic.Int32) []*unstructured.Unstructured {
	if len(items) == 0 {
		return items
	}
	projector := newMCPSveltosReportProjector(ctx, "list", budget)
	if seeded != nil {
		projector.SeedAccess(*seeded)
	}
	return projector.ProjectList(ctx, items)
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
	// failing clusters are prioritized under the single list cap.
	var enrichedCount, omittedCount int
	for _, r := range rows {
		summary, ok := summaryByKey[r.Ref.Key()]
		if !ok {
			continue
		}
		if mcpSveltosClusterEnrichMaxCount > 0 && enrichedCount >= mcpSveltosClusterEnrichMaxCount {
			omittedCount++
			continue
		}
		summary.SveltosCluster = &sveltos.RegistrationRow{
			Ref:                       r.Ref,
			Registered:                r.Registered,
			Ready:                     r.Ready,
			Disconnected:              r.Disconnected,
			ConnectionStatus:          aicontext.RedactSecrets(r.ConnectionStatus),
			Reason:                    r.Reason,
			KubernetesVersion:         aicontext.RedactSecrets(r.KubernetesVersion),
			Paused:                    r.Paused,
			PullMode:                  r.PullMode,
			AgentLastReportTime:       r.AgentLastReportTime,
			RegistrationProfileCounts: r.RegistrationProfileCounts,
			Delivery:                  r.Delivery,
			Partial:                   r.Partial,
		}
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
	byKey := make(map[profileKey]sveltos.ProfileSummary, len(ov.Profiles.Items))
	for _, p := range ov.Profiles.Items {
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
		summary.Sveltos = &sveltos.ProfileSummary{
			Kind: p.Kind, Namespace: p.Namespace, Name: p.Name, UID: p.UID, ReconciliationLabel: p.ReconciliationLabel,
			SyncMode:               p.SyncMode,
			Paused:                 p.Paused,
			PauseAnnotationPresent: p.PauseAnnotationPresent,
			PauseState:             p.PauseState,
			TargetsNotEvaluated:    p.TargetsNotEvaluated,
			Delivery:               p.Delivery,
			Partial:                p.Partial,
		}
		if p.Delivery.Breakdown != "" {
			summary.Status = p.Delivery.Breakdown
		} else if p.Delivery.BadgeLabel != "" {
			summary.Status = p.Delivery.BadgeLabel
		}
		summary.Issue = sveltosProfileListIssue(p)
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

func sveltosProfileListIssue(p sveltos.ProfileSummary) string {
	d := p.Delivery
	switch {
	case slices.Contains(d.Warnings, sveltos.WarningRolloutHalted):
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
		target := sveltos.Ref{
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

func projectSveltosClusterContext(d sveltos.ClusterDetail) *sveltos.ClusterDetail {
	out := projectSveltosClusterContextSample(d)
	boundMCPSveltosResponse(nil, nil, out, func() int { return encodedJSONSize(out) }, mcpSveltosContextMaxBytes)
	return out
}

func projectSveltosClusterContextSample(d sveltos.ClusterDetail) *sveltos.ClusterDetail {
	partial := d.Partial || d.TargetingDisagreementsTotalIsLowerBound || d.Profiles.Truncated() || d.AppliedEvidenceTruncated() || d.TargetingDisagreements.Truncated()

	reg := d.Registration
	if v, ok := clipMCPString(reg.Reason, mcpSveltosStringCap); ok {
		reg.Reason = v
		partial = true
	}

	profiles := make([]sveltos.ClusterProfileRow, 0, min(len(d.Profiles.Items), mcpSveltosProfilesLimit))
	for i, p := range d.Profiles.Items {
		if i >= mcpSveltosProfilesLimit {
			partial = true
			break
		}
		p.Explanation = nil
		p.Delivery = new(*p.Delivery)
		if v, ok := clipMCPString(p.Delivery.Reason, mcpSveltosStringCap); ok {
			p.Delivery.Reason = v
			partial = true
		}
		profiles = append(profiles, p)
	}

	disagreements := make([]sveltos.ClusterProfileRow, 0, min(len(d.TargetingDisagreements.Items), mcpSveltosDisagreementsLimit))
	for i, nt := range d.TargetingDisagreements.Items {
		if i >= mcpSveltosDisagreementsLimit {
			partial = true
			break
		}
		if nt.Explanation != nil {
			nt.Explanation = new(*nt.Explanation)
			partial = clipMCPTargetingExplanation(nt.Explanation) || partial
		}
		disagreements = append(disagreements, nt)
	}
	disagreementsTotal := max(d.TargetingDisagreements.Total, len(d.TargetingDisagreements.Items))

	appliedTotal := d.Applied.Total
	applied, appliedTrunc := boundMCPAppliedGroups(d.Applied.Items)
	if applied == nil && d.Applied.Items != nil {
		applied = []sveltos.AppliedEvidence{}
	}
	if appliedTrunc {
		partial = true
	}
	return &sveltos.ClusterDetail{
		Registration:           reg,
		Profiles:               sveltos.Page[sveltos.ClusterProfileRow]{Items: profiles, Total: max(d.Profiles.Total, len(d.Profiles.Items))},
		Applied:                sveltos.Page[sveltos.AppliedEvidence]{Items: applied, Total: appliedTotal},
		AppliedState:           d.AppliedState,
		AppliedUnavailableCode: d.AppliedUnavailableCode,
		TargetingDisagreements: sveltos.Page[sveltos.ClusterProfileRow]{Items: disagreements, Total: disagreementsTotal},
		Partial:                partial,
		Coverage:               d.Coverage,
	}
}

func projectSveltosProfileContext(d sveltos.ProfileDetail) *sveltos.ProfileDetail {
	out := projectSveltosProfileContextSample(d)
	boundMCPSveltosResponse(nil, out, nil, func() int { return encodedJSONSize(out) }, mcpSveltosContextMaxBytes)
	return out
}

func projectSveltosProfileContextSample(d sveltos.ProfileDetail) *sveltos.ProfileDetail {
	partial := d.Partial || d.Targets.Truncated() || d.Cleanup.Truncated() || (d.RemovalPreviews.NextCursor != "") || d.EvidenceTruncated || d.PlanOverview.Truncated()

	delivery := d.Delivery
	if len(delivery.RolloutHaltedBy) > mcpSveltosHaltedByCap {
		delivery.RolloutHaltedBy = slices.Clone(delivery.RolloutHaltedBy[:mcpSveltosHaltedByCap])
		partial = true
	}

	var selected *sveltos.SelectedTarget
	if d.SelectedTarget != nil {
		sel := *d.SelectedTarget
		if sel.Target != nil {
			t, trunc := boundMCPTargetDetail(*sel.Target)
			if trunc {
				partial = true
			}
			sel.Target = &t
		}
		if sel.RemovalPreview != nil {
			rp, trunc := boundMCPTargetDetail(*sel.RemovalPreview)
			if trunc {
				partial = true
			}
			sel.RemovalPreview = &rp
		}
		if sel.Cleanup != nil {
			c := *sel.Cleanup
			if v, ok := clipMCPString(c.Reason, mcpSveltosStringCap); ok {
				c.Reason = v
				partial = true
			}
			sel.Cleanup = &c
		}
		if sel.Targeting != nil {
			te := *sel.Targeting
			if clipMCPTargetingExplanation(&te) {
				partial = true
			}
			sel.Targeting = &te
		}
		selected = &sel
	}

	targets := make([]sveltos.TargetDetail, 0, min(len(d.Targets.Items), mcpSveltosTargetsLimit))
	for i, t := range d.Targets.Items {
		if i >= mcpSveltosTargetsLimit {
			partial = true
			break
		}
		bt, trunc := boundMCPTargetDetail(t)
		if trunc {
			partial = true
		}
		targets = append(targets, bt)
	}

	cleanup := make([]sveltos.TargetSummary, 0, min(len(d.Cleanup.Items), mcpSveltosCleanupLimit))
	for i, c := range d.Cleanup.Items {
		if i >= mcpSveltosCleanupLimit {
			partial = true
			break
		}
		if v, ok := clipMCPString(c.Reason, mcpSveltosStringCap); ok {
			c.Reason = v
			partial = true
		}
		cleanup = append(cleanup, c)
	}

	removalPreviews := make([]sveltos.TargetDetail, 0, min(len(d.RemovalPreviews.Items), mcpSveltosTargetsLimit))
	for i, rp := range d.RemovalPreviews.Items {
		if i >= mcpSveltosTargetsLimit {
			partial = true
			break
		}
		brp, trunc := boundMCPTargetDetail(rp)
		if trunc {
			partial = true
		}
		removalPreviews = append(removalPreviews, brp)
	}

	planTotal := max(d.PlanOverview.Total, len(d.PlanOverview.Items))
	planOverview, planTrunc := boundMCPPlanOverview(d.PlanOverview.Items)
	if planOverview == nil && d.PlanOverview.Items != nil {
		planOverview = []sveltos.PlanGroup{}
	}
	if planTrunc {
		partial = true
	}

	var targeting *sveltos.Page[sveltos.TargetExplanation]
	if d.Targeting != nil {
		items := d.Targeting.Items[:min(len(d.Targeting.Items), mcpSveltosDisagreementsLimit)]
		targeting = &sveltos.Page[sveltos.TargetExplanation]{
			Items: make([]sveltos.TargetExplanation, 0, len(items)),
			Total: d.Targeting.Total,
		}
		for _, te := range items {
			partial = clipMCPTargetingExplanation(&te) || partial
			targeting.Items = append(targeting.Items, te)
		}
		partial = targeting.Truncated() || partial
	}

	return &sveltos.ProfileDetail{
		ProfileSummary: sveltos.ProfileSummary{
			Kind: d.Kind, Namespace: d.Namespace, Name: d.Name, UID: d.UID,
			SyncMode: d.SyncMode, ModeNote: d.ModeNote, Paused: d.Paused,
			PauseState: d.PauseState, PauseAnnotationPresent: d.PauseAnnotationPresent,
			TargetsNotEvaluated: d.TargetsNotEvaluated,
			ReconciliationLabel: d.ReconciliationLabel, Delivery: delivery, Partial: partial,
		},
		SpecSummary:            sveltos.SpecSummary{StopMatchingBehavior: d.SpecSummary.StopMatchingBehavior},
		HasClusterPausedTarget: d.HasClusterPausedTarget,
		HasNonRetriableFailure: d.HasNonRetriableFailure,
		Targets:                sveltos.Page[sveltos.TargetDetail]{Items: targets, Total: max(d.Targets.Total, len(d.Targets.Items))},
		SelectedTarget:         selected,
		Cleanup:                sveltos.Page[sveltos.TargetSummary]{Items: cleanup, Total: max(d.Cleanup.Total, len(d.Cleanup.Items))},
		RemovalPreviews:        sveltos.Page[sveltos.TargetDetail]{Items: removalPreviews, Total: max(d.RemovalPreviews.Total, len(d.RemovalPreviews.Items))},
		PlanOverview:           sveltos.Page[sveltos.PlanGroup]{Items: planOverview, Total: planTotal},
		PlanUnavailableCount:   d.PlanUnavailableCount,
		Targeting:              targeting,
		Coverage:               d.Coverage,
	}
}

func encodedJSONSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

func clipMCPString(s string, maxBytes int) (string, bool) {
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

func clipMCPTargetingExplanation(e *sveltos.TargetExplanation) bool {
	changed := false
	if v, ok := clipMCPString(e.Reason, mcpSveltosStringCap); ok {
		e.Reason = v
		changed = true
	}
	if len(e.Checks.Items) > mcpSveltosChecksLimit {
		if e.Checks.Total == 0 {
			e.Checks.Total = len(e.Checks.Items)
		}
		e.Checks.Items = slices.Clone(e.Checks.Items[:mcpSveltosChecksLimit])

		changed = true
	} else if len(e.Checks.Items) > 0 {
		e.Checks.Items = slices.Clone(e.Checks.Items)
	}
	for i := range e.Checks.Items {
		if v, ok := clipMCPString(e.Checks.Items[i].Text, mcpSveltosStringCap); ok {
			e.Checks.Items[i].Text = v
			changed = true
		}
	}
	return changed
}

func boundMCPTargetDetail(t sveltos.TargetDetail) (sveltos.TargetDetail, bool) {
	truncated := false
	clip := func(dst *string) {
		if v, ok := clipMCPString(*dst, mcpSveltosStringCap); ok {
			*dst = v
			truncated = true
		}
	}
	clip(&t.Reason)
	clip(&t.ProfileFailure)
	clip(&t.SummaryFailure)
	clip(&t.ClusterPausedReason)
	clip(&t.SummarySuspension)
	clip(&t.Dependencies)
	if len(t.Features) > 0 {
		feats := slices.Clone(t.Features)
		for i := range feats {
			clip(&feats[i].FailureMessage)
			clip(&feats[i].FailureReason)
		}
		t.Features = feats
	}
	if len(t.HelmReleases) > 0 {
		hrs := slices.Clone(t.HelmReleases)
		for i := range hrs {
			clip(&hrs[i].FailureMessage)
			clip(&hrs[i].ConflictMessage)
		}
		t.HelmReleases = hrs
	}
	if t.Applied != nil {
		ev := *t.Applied
		clip(&ev.Unavailable)
		if len(ev.Resources.Items) > mcpSveltosAppliedResourcesLimit {
			ev.Resources.Items = ev.Resources.Items[:mcpSveltosAppliedResourcesLimit]
			truncated = true
		}
		if len(ev.Charts.Items) > mcpSveltosAppliedChartsLimit {
			ev.Charts.Items = ev.Charts.Items[:mcpSveltosAppliedChartsLimit]
			truncated = true
		}
		t.Applied = &ev
	}
	if t.Plan != nil {
		pe := *t.Plan
		clip(&pe.Unavailable)
		var pTrunc bool
		pe, pTrunc = boundMCPPlan(pe)
		if pTrunc {
			truncated = true
		}
		t.Plan = &pe
	}
	return t, truncated
}

func boundMCPPlan(p sveltos.Plan) (sveltos.Plan, bool) {
	truncated := false
	if len(p.Entries.Items) > mcpSveltosPlanEntriesLimit {
		p.Entries.Items = p.Entries.Items[:mcpSveltosPlanEntriesLimit]
		p.Truncated = true
		truncated = true
	}
	if len(p.Entries.Items) > 0 {
		entries := slices.Clone(p.Entries.Items)
		for i := range entries {
			if len(entries[i].Diff) > mcpSveltosPlanDiffBytes {
				entries[i].Diff, _ = clipMCPString(entries[i].Diff, mcpSveltosPlanDiffBytes)
				entries[i].DiffTruncated = true
				truncated = true
			}
		}
		p.Entries.Items = entries
	}
	return p, truncated
}

func boundMCPPlanOverview(groups []sveltos.PlanGroup) ([]sveltos.PlanGroup, bool) {
	if len(groups) == 0 {
		return nil, false
	}
	truncated := false
	if len(groups) > mcpSveltosPlanGroupsLimit {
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
	return out, truncated
}

func boundMCPAppliedGroups(groups []sveltos.AppliedEvidence) ([]sveltos.AppliedEvidence, bool) {
	if len(groups) == 0 {
		return nil, false
	}
	truncated := false
	if len(groups) > mcpSveltosAppliedGroupsLimit {
		groups = groups[:mcpSveltosAppliedGroupsLimit]
		truncated = true
	}
	out := make([]sveltos.AppliedEvidence, len(groups))
	for i, g := range groups {
		if len(g.Resources.Items) > mcpSveltosAppliedResourcesLimit {
			g.Resources.Items = g.Resources.Items[:mcpSveltosAppliedResourcesLimit]

			truncated = true
		}
		if len(g.Charts.Items) > mcpSveltosAppliedChartsLimit {
			g.Charts.Items = g.Charts.Items[:mcpSveltosAppliedChartsLimit]

			truncated = true
		}
		out[i] = g
	}
	return out, truncated
}

// boundMCPSveltosResponse performs one encoded-size check after fixed-size
// projection; when the sample + optional resource still exceeds budget, it
// compacts/drops the optional minified resource and falls back to the bounded
// core (selected target, delivery, coverage) with partial=true.
func boundMCPSveltosResponse(
	resource *any,
	profileCtx *sveltos.ProfileDetail,
	clusterCtx *sveltos.ClusterDetail,
	measure func() int,
	budget int,
) {
	if budget <= 0 || measure() <= budget {
		return
	}
	if resource != nil && *resource != nil {
		if m, ok := (*resource).(map[string]any); ok && m != nil {
			compact := map[string]any{}
			for _, k := range []string{"apiVersion", "kind"} {
				if v, exists := m[k]; exists {
					compact[k] = v
				}
			}
			if meta, ok := m["metadata"].(map[string]any); ok {
				compactMeta := map[string]any{}
				for _, k := range []string{"name", "namespace", "uid", "resourceVersion"} {
					if v, exists := meta[k]; exists {
						compactMeta[k] = v
					}
				}
				compact["metadata"] = compactMeta
			}
			*resource = compact
		}
		if measure() <= budget {
			return
		}
	}
	if profileCtx != nil {
		profileCtx.PlanOverview.Items = []sveltos.PlanGroup{}
		profileCtx.Targets.Items = []sveltos.TargetDetail{}
		profileCtx.Cleanup.Items = []sveltos.TargetSummary{}
		profileCtx.RemovalPreviews.Items = []sveltos.TargetDetail{}
		if profileCtx.Targeting != nil {
			profileCtx.Targeting.Items = []sveltos.TargetExplanation{}
		}
		profileCtx.Partial = true
		if measure() <= budget {
			return
		}
		if profileCtx.SelectedTarget != nil {
			if profileCtx.SelectedTarget.Target != nil {
				profileCtx.SelectedTarget.Target.Plan = nil
				profileCtx.SelectedTarget.Target.Applied = nil
				profileCtx.SelectedTarget.Target.Features = nil
				profileCtx.SelectedTarget.Target.HelmReleases = nil
			}
			profileCtx.SelectedTarget.Targeting = nil
			profileCtx.SelectedTarget.RemovalPreview = nil
			profileCtx.SelectedTarget.Cleanup = nil
		}
		profileCtx.ModeNote = nil
		if measure() > budget {
			profileCtx.Delivery.RolloutHaltedBy = nil
		}
		if measure() > budget && resource != nil {
			*resource = nil
		}
	}
	if clusterCtx != nil && measure() > budget {
		if clusterCtx.TargetingDisagreements.Total > 0 {
			clusterCtx.TargetingDisagreements.Items = []sveltos.ClusterProfileRow{}
		}
		clusterCtx.Applied.Items = []sveltos.AppliedEvidence{}
		clusterCtx.Profiles.Items = []sveltos.ClusterProfileRow{}
		clusterCtx.Partial = true
		if measure() > budget {
			clusterCtx.Registration.Labels = nil
			clusterCtx.Registration.Reason = ""
		}
		if measure() > budget && resource != nil {
			*resource = nil
		}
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
	ds := &resourcecontext.SveltosContext{}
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
		ds.Profile = projectSveltosProfileContextSample(detail)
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
		target := sveltos.Ref{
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
		ds.Cluster = projectSveltosClusterContextSample(detail)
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
		Resource any                             `json:"resource,omitempty"`
		Sveltos  *resourcecontext.SveltosContext `json:"sveltos,omitempty"`
	}
	boundMCPSveltosResponse(&resp.Resource, ds.Profile, ds.Cluster, func() int {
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
) (*sveltos.ProfileDetail, string, bool) {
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
