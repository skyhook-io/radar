package mcp

import (
	"cmp"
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
)

const (
	mcpSveltosTargetsLimit          = 20
	mcpSveltosCleanupLimit          = 10
	mcpSveltosProfilesLimit         = 20
	mcpSveltosAppliedGroupsLimit    = 10
	mcpSveltosAppliedResourcesLimit = 25
	mcpSveltosAppliedChartsLimit    = 15
	mcpSveltosPendingItemsLimit     = 15
	mcpSveltosPlanEntriesLimit      = 25
	mcpSveltosPlanGroupsLimit       = 10
	mcpSveltosPlanDiffBytes         = 2 << 10
	mcpSveltosChecksLimit           = 20
	mcpSveltosStatusClusterCap      = 50
	mcpSveltosHaltedByCap           = 10
	mcpSveltosStringCap             = 512
)

var (
	mcpSveltosClusterEnrichMaxCount = 200
	mcpSveltosContextMaxBytes       = 64 << 10
)

func mcpCallerReadAuth(ctx context.Context) server.CallerReadAuth {
	_, perms, authoritative := resolveUserPermsDecision(ctx)
	if !authoritative {
		perms = nil
	}
	return server.CallerReadAuth{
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

func sveltosClusterListKind(conn *k8s.Connection, kind, group string) (listGroup string, ok bool) {
	if conn == nil {
		return "", false
	}
	gvr, found := discoveredGVR(conn, kind, group)
	if !found {
		return "", false
	}
	if gvr.Group == sveltos.ClusterGroup && gvr.Resource == "sveltosclusters" {
		return sveltos.ClusterGroup, true
	}
	installed := server.SveltosInstalled(conn.Discovery())
	if gvr.Group == sveltos.CAPIGroup && gvr.Resource == "clusters" && installed != nil && *installed {
		return sveltos.CAPIGroup, true
	}
	return "", false
}

func enrichSveltosClusterList(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	listGroup string,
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
		mcpCallerReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		rawItems,
		requested,
		resourceapi.MCPSetLimit,
	)
	if changed {
		return nil, "", true
	}

	// Iterate rows in registration rollup order so disconnected and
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
			Ready:                     r.Ready,
			ConnectionStatus:          r.ConnectionStatus,
			Reason:                    r.Reason,
			KubernetesVersion:         r.KubernetesVersion,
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
	ov, changed := server.ReadSveltosProfilesDelivery(
		ctx,
		mcpCallerReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		kindPlural,
		rawItems,
		requested,
		resourceapi.MCPSetLimit,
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
			Kind: p.Kind, Namespace: p.Namespace, Name: p.Name, UID: p.UID, Generation: p.Generation, ReconciliationLabel: p.ReconciliationLabel,
			SyncMode:               p.SyncMode,
			Paused:                 p.Paused,
			PauseAnnotationPresent: p.PauseAnnotationPresent,
			PauseState:             p.PauseState,
			TargetsNotEvaluated:    p.TargetsNotEvaluated,
			ProfileRollout:         p.ProfileRollout,
			Delivery:               p.Delivery,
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
	}
	var partialKinds []string
	for _, k := range []string{"clustersummaries", "clusterreports", "sveltosclusters", "clusters"} {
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
	badTargets := d.Counts.Failed + d.Counts.Conflict
	switch {
	case len(d.RolloutHaltedBy) > 0:
		return "rollout delayed"
	case badTargets > 0:
		return fmt.Sprintf("%d target(s) failed delivery", badTargets)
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
) (*resourcecontext.SveltosContext, bool) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok || u == nil {
		return nil, false
	}
	gvk := u.GetObjectKind().GroupVersionKind()
	installed := server.SveltosInstalled(conn.Discovery())
	switch {
	case gvk.Group == sveltos.ConfigGroup && (gvk.Kind == "ClusterProfile" || gvk.Kind == "Profile" || gvk.Kind == "ClusterSummary"),
		gvk.Group == sveltos.ClusterGroup && gvk.Kind == "SveltosCluster",
		gvk.Group == sveltos.CAPIGroup && gvk.Kind == "Cluster" && installed != nil && *installed:
	default:
		return nil, false
	}
	var readAuth server.CallerReadAuth
	if gvk.Kind != "ClusterSummary" {
		readAuth = mcpCallerReadAuth(ctx)
	}
	out, _, changed, err := buildSveltosContext(ctx, conn, started, startedDynamic, u, gvk.Kind, gvk.Group, readAuth, nil, false)
	if err != nil {
		contextType := "profile"
		if gvk.Kind == "SveltosCluster" || gvk.Kind == "Cluster" {
			contextType = "cluster"
		}
		log.Printf("[mcp] Failed to build Sveltos %s context for %s/%s/%s: %v", contextType, gvk.Kind, u.GetNamespace(), u.GetName(), err)
	}
	return out, changed
}

func buildSveltosContext(
	ctx context.Context,
	conn *k8s.Connection,
	started *k8s.ResourceCache,
	startedDynamic *k8s.DynamicResourceCache,
	u *unstructured.Unstructured,
	kind, group string,
	readAuth server.CallerReadAuth,
	selectedTarget *sveltos.TargetKey,
	diagnose bool,
) (out *resourcecontext.SveltosContext, paused, changed bool, err error) {
	out = &resourcecontext.SveltosContext{}
	switch kind {
	case "ClusterProfile", "Profile":
		detail, changed, err := server.ReadSveltosProfileDetailWithOptions(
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
			server.SveltosProfileDetailOptions{
				IncludeEvidence:     true,
				IncludePlanOverview: true,
				ExplainTarget:       selectedTarget,
			},
		)
		if changed || err != nil {
			return nil, false, changed, err
		}
		out.Profile = projectSveltosProfileContext(detail)
		paused = detail.Paused

	case "ClusterSummary":
		facts := sveltos.DescribeObjectRedacted(u, aicontext.RedactSecrets)
		if facts != nil && facts.Summary != nil {
			out.Summary = facts.Summary
			paused = facts.Summary.Paused
		} else if !diagnose {
			return nil, false, false, nil
		}
		parent, notice, changed := loadSveltosSummaryParentContext(ctx, conn, started, startedDynamic, u, out.Summary)
		if changed {
			return nil, false, true, nil
		}
		out.ParentProfile = parent
		out.ParentProfileNotice = notice

	case "SveltosCluster", "Cluster":
		target := sveltos.Ref{
			Group:     group,
			Kind:      kind,
			Namespace: u.GetNamespace(),
			Name:      u.GetName(),
			UID:       string(u.GetUID()),
		}
		detail, changed, err := server.ReadSveltosClusterDetailWithOptions(
			ctx,
			readAuth,
			conn,
			started,
			startedDynamic,
			target,
			server.SveltosClusterRegistrationRead{Object: u},
			resourceapi.MCPSetLimit,
			server.SveltosClusterDetailOptions{
				IncludeApplied: true,
			},
		)
		if changed || err != nil {
			return nil, false, changed, err
		}
		out.Cluster = projectSveltosClusterContext(detail)
		paused = detail.Registration.Paused
	}
	return out, paused, false, nil
}

func projectSveltosClusterContext(d sveltos.ClusterDetail) *resourcecontext.SveltosClusterContext {
	truncated := d.Profiles.Truncated() || d.AppliedEvidenceTruncated() || len(d.EnvelopeTruncated) > 0

	reg := d.Registration
	if v, ok := clipMCPString(reg.Reason, mcpSveltosStringCap); ok {
		reg.Reason = v
		truncated = true
	}

	profiles := make([]sveltos.ClusterProfileRow, 0, min(len(d.Profiles.Items), mcpSveltosProfilesLimit))
	for i, p := range d.Profiles.Items {
		if i >= mcpSveltosProfilesLimit {
			truncated = true
			break
		}
		if p.TargetDelivery != nil {
			if v, ok := clipMCPString(p.TargetDelivery.Reason, mcpSveltosStringCap); ok {
				copy := *p.TargetDelivery
				copy.Reason = v
				p.TargetDelivery = &copy
				truncated = true
			}
		}
		profiles = append(profiles, p)
	}

	appliedTotal := d.Applied.Total
	applied, appliedTrunc := boundMCPAppliedGroups(d.Applied.Items)
	if applied == nil && d.Applied.Items != nil {
		applied = []sveltos.AppliedEvidence{}
	}
	if appliedTrunc {
		truncated = true
	}
	return &resourcecontext.SveltosClusterContext{
		Registration: reg,
		Profiles:     sveltos.Page[sveltos.ClusterProfileRow]{Items: profiles, Total: max(d.Profiles.Total, len(d.Profiles.Items))},
		Applied:      sveltos.Page[sveltos.AppliedEvidence]{Items: applied, Total: appliedTotal},
		AppliedState: d.AppliedState,
		Truncated:    truncated,
		Coverage:     d.Coverage,
	}
}

func projectSveltosProfileContext(d sveltos.ProfileDetailResult) *resourcecontext.SveltosProfileContext {
	truncated := d.Targets.Truncated() || d.Cleanup.Truncated() || d.RemovalPreviews.Truncated() || d.EvidenceTruncated || d.PlanOverview.Truncated() || len(d.EnvelopeTruncated) > 0

	delivery := d.Delivery
	if d.Targets.Total == 0 && d.SelectedTarget == nil {
		notice := "Sveltos has recorded no targets in the readable scope."
		if d.TargetsNotEvaluated {
			notice = "Sveltos has not evaluated targets."
		} else if delivery.Certainty != sveltos.DeliveryCertaintyExact {
			notice = "Radar could not confirm the target count."
		}
		delivery.Reason = strings.TrimSpace(delivery.Reason + " " + notice +
			" Call diagnose with target=<type>/<namespace>/<name> to check a specific cluster.")
	}
	if len(delivery.RolloutHaltedBy) > mcpSveltosHaltedByCap {
		delivery.RolloutHaltedBy = slices.Clone(delivery.RolloutHaltedBy[:mcpSveltosHaltedByCap])
		truncated = true
	}

	var selected *sveltos.SelectedTarget
	if d.SelectedTarget != nil {
		sel := *d.SelectedTarget
		if sel.Target != nil {
			t, trunc := boundMCPTargetDetail(*sel.Target)
			if trunc {
				truncated = true
			}
			sel.Target = &t
		}
		if sel.RemovalPreview != nil {
			rp, trunc := boundMCPTargetDetail(*sel.RemovalPreview)
			if trunc {
				truncated = true
			}
			sel.RemovalPreview = &rp
		}
		if sel.Cleanup != nil {
			c := *sel.Cleanup
			if v, ok := clipMCPString(c.Reason, mcpSveltosStringCap); ok {
				c.Reason = v
				truncated = true
			}
			sel.Cleanup = &c
		}
		if sel.Targeting != nil {
			te := *sel.Targeting
			if len(te.Checks.Items) > mcpSveltosChecksLimit {
				te.Checks.Total = max(te.Checks.Total, len(te.Checks.Items))
				te.Checks.Items = te.Checks.Items[:mcpSveltosChecksLimit]
			}
			truncated = truncated || te.Checks.Truncated()
			sel.Targeting = &te
		}
		selected = &sel
	}

	targets := make([]sveltos.TargetDetail, 0, min(len(d.Targets.Items), mcpSveltosTargetsLimit))
	for i, t := range d.Targets.Items {
		if i >= mcpSveltosTargetsLimit {
			truncated = true
			break
		}
		bt, trunc := boundMCPTargetDetail(t)
		if trunc {
			truncated = true
		}
		targets = append(targets, bt)
	}

	cleanup := make([]sveltos.TargetSummary, 0, min(len(d.Cleanup.Items), mcpSveltosCleanupLimit))
	for i, c := range d.Cleanup.Items {
		if i >= mcpSveltosCleanupLimit {
			truncated = true
			break
		}
		if v, ok := clipMCPString(c.Reason, mcpSveltosStringCap); ok {
			c.Reason = v
			truncated = true
		}
		cleanup = append(cleanup, c)
	}

	removalPreviews := make([]sveltos.TargetDetail, 0, min(len(d.RemovalPreviews.Items), mcpSveltosTargetsLimit))
	for i, rp := range d.RemovalPreviews.Items {
		if i >= mcpSveltosTargetsLimit {
			truncated = true
			break
		}
		brp, trunc := boundMCPTargetDetail(rp)
		if trunc {
			truncated = true
		}
		removalPreviews = append(removalPreviews, brp)
	}

	planTotal := max(d.PlanOverview.Total, len(d.PlanOverview.Items))
	planOverview, planTrunc := boundMCPPlanOverview(d.PlanOverview.Items)
	if planOverview == nil && d.PlanOverview.Items != nil {
		planOverview = []sveltos.PlanGroup{}
	}
	if planTrunc {
		truncated = true
	}

	return &resourcecontext.SveltosProfileContext{
		ProfileSummary: sveltos.ProfileSummary{
			Kind: d.Kind, Namespace: d.Namespace, Name: d.Name, UID: d.UID, Generation: d.Generation,
			SyncMode: d.SyncMode, ModeNote: d.ModeNote, Paused: d.Paused,
			PauseState: d.PauseState, PauseAnnotationPresent: d.PauseAnnotationPresent, SuspensionReason: d.SuspensionReason,
			TargetsNotEvaluated: d.TargetsNotEvaluated,
			ReconciliationLabel: d.ReconciliationLabel, ProfileRollout: d.ProfileRollout, Delivery: delivery,
		},
		StopMatchingBehavior:   d.SpecSummary.StopMatchingBehavior,
		Truncated:              truncated,
		HasClusterPausedTarget: d.HasClusterPausedTarget,
		HasNonRetriableFailure: d.HasNonRetriableFailure,
		Targets:                sveltos.Page[sveltos.TargetDetail]{Items: targets, Total: max(d.Targets.Total, len(d.Targets.Items))},
		SelectedTarget:         selected,
		Cleanup:                sveltos.Page[sveltos.TargetSummary]{Items: cleanup, Total: max(d.Cleanup.Total, len(d.Cleanup.Items))},
		RemovalPreviews:        sveltos.Page[sveltos.TargetDetail]{Items: removalPreviews, Total: max(d.RemovalPreviews.Total, len(d.RemovalPreviews.Items))},
		PlanOverview:           sveltos.Page[sveltos.PlanGroup]{Items: planOverview, Total: planTotal},
		PlanUnavailableCount:   d.PlanUnavailableCount,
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
	return strings.TrimSuffix(truncateWithEllipsis(s, maxBytes), "…") + "...", true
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
	if len(t.PendingFeatures) > 0 {
		pending := slices.Clone(t.PendingFeatures)
		for i := range pending {
			clip(&pending[i].Message)
			if len(pending[i].Items.Items) > mcpSveltosPendingItemsLimit {
				pending[i].Items.Items = pending[i].Items.Items[:mcpSveltosPendingItemsLimit]
				truncated = true
			}
			pending[i].Items.Items = slices.Clone(pending[i].Items.Items)
			for j := range pending[i].Items.Items {
				clip(&pending[i].Items.Items[j].Detail)
			}
		}
		t.PendingFeatures = pending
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

// boundMCPSveltosResponse drops optional plan and applied evidence from the
// samples before compacting the resource. If still over budget, it
// drops the sampled lists and bounds the remaining context.
func boundMCPSveltosResponse(
	resource *any,
	profileCtx *resourcecontext.SveltosProfileContext,
	clusterCtx *resourcecontext.SveltosClusterContext,
	measure func() int,
	budget int,
) {
	if budget <= 0 || measure() <= budget {
		return
	}
	if profileCtx != nil {
		profileCtx.PlanOverview.Items = []sveltos.PlanGroup{}
		for _, items := range [][]sveltos.TargetDetail{profileCtx.Targets.Items, profileCtx.RemovalPreviews.Items} {
			for i := range items {
				items[i].Plan = nil
				items[i].Applied = nil
			}
		}
		profileCtx.Truncated = true
		if measure() <= budget {
			return
		}
	}
	if clusterCtx != nil {
		clusterCtx.Applied.Items = []sveltos.AppliedEvidence{}
		clusterCtx.Truncated = true
		if measure() <= budget {
			return
		}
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
				for _, k := range []string{"name", "namespace", "uid", "generation", "resourceVersion"} {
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
		profileCtx.Targets.Items = []sveltos.TargetDetail{}
		profileCtx.Cleanup.Items = []sveltos.TargetSummary{}
		profileCtx.RemovalPreviews.Items = []sveltos.TargetDetail{}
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
			profileCtx.SelectedTarget.RemovalPreview = nil
			profileCtx.SelectedTarget.Cleanup = nil
		}
		profileCtx.ModeNote = nil
		if measure() > budget {
			profileCtx.Delivery.RolloutHaltedBy = nil
		}
		if measure() > budget && profileCtx.SelectedTarget != nil {
			if targeting := profileCtx.SelectedTarget.Targeting; targeting != nil {
				targeting.Checks.Total = max(targeting.Checks.Total, len(targeting.Checks.Items))
				targeting.Checks.Items = []sveltos.TargetingCheck{}
				if measure() > budget && targeting.TargetDelivery != nil {
					delivery := *targeting.TargetDelivery
					delivery.HelmTargets = nil
					targeting.TargetDelivery = &delivery
				}
			}
		}
		if measure() > budget && resource != nil {
			*resource = nil
		}
	}
	if clusterCtx != nil && measure() > budget {
		clusterCtx.Profiles.Items = []sveltos.ClusterProfileRow{}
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
		if installed := server.SveltosInstalled(conn.Discovery()); installed == nil || !*installed {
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

func projectAndCapSveltosProfileResourceArrays(resource any, maxEntries int, vis server.SveltosTargetVisibility) map[string]any {
	m, ok := resource.(map[string]any)
	if !ok || m == nil || maxEntries <= 0 {
		return nil
	}
	kind, _ := m["kind"].(string)
	if kind != "ClusterProfile" && kind != "Profile" {
		return nil
	}
	status, ok := m["status"].(map[string]any)
	if !ok || status == nil {
		return nil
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
	statusSummary := make(map[string]any)
	for _, field := range []string{"matchingClusters", "updatedClusters", "updatingClusters", "failedClusters"} {
		switch v := status[field].(type) {
		case []any:
			capped, total, trunc := filterAndCap(v)
			status[field] = capped
			statusSummary[field+"Total"] = total
			statusSummary[field+"Truncated"] = trunc
		case map[string]any:
			if clusters, ok := v["clusters"].([]any); ok {
				capped, total, trunc := filterAndCap(clusters)
				v["clusters"] = capped
				statusSummary[field+"Total"] = total
				statusSummary[field+"Truncated"] = trunc
			}
		}
	}
	if kind == "ClusterProfile" && !vis.AllNamespaces {
		statusSummary["clusterRefsScope"] = "visible_namespaces_only"
	}
	return statusSummary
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

	readAuth := mcpCallerReadAuth(ctx)
	var minified any = aicontext.MinifyUnstructured(u, aicontext.LevelDetail)
	var statusSummary map[string]any
	if canonicalKind == "ClusterProfile" || canonicalKind == "Profile" {
		vis := server.SveltosTargetNamespaceVisibility(ctx, readAuth, conn, nil)
		statusSummary = projectAndCapSveltosProfileResourceArrays(minified, mcpSveltosStatusClusterCap, vis)
	}
	ds, paused, changed, detailErr := buildSveltosContext(ctx, conn, started, startedDynamic, u, canonicalKind, group, readAuth, selectedTarget, true)
	if changed {
		return nil, nil, errConnectionChanged()
	}
	if detailErr != nil {
		if canonicalKind == "ClusterProfile" || canonicalKind == "Profile" {
			return nil, nil, fmt.Errorf("failed to build Sveltos profile diagnosis: %w", detailErr)
		}
		return nil, nil, fmt.Errorf("failed to build Sveltos cluster diagnosis: %w", detailErr)
	}
	gd := &gitopsDiagnosis{Tool: "sveltos", Suspended: paused}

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
		SveltosStatus:   statusSummary,
		GitOpsDiagnosis: gd,
		ResourceContext: &resourcecontext.ResourceContext{Sveltos: ds},
		RelatedIssues:   relatedIssues,
		Warnings:        k8score.EnrichRuntimeObjectWarnings(u),
	}
	type diagnoseSveltosBudgetPayload struct {
		SveltosStatus   map[string]any                   `json:"sveltosStatus,omitempty"`
		Resource        any                              `json:"resource"`
		ResourceContext *resourcecontext.ResourceContext `json:"resourceContext,omitempty"`
	}
	boundMCPSveltosResponse(&resp.Resource, cmp.Or(ds.Profile, ds.ParentProfile), ds.Cluster, func() int {
		return encodedJSONSize(diagnoseSveltosBudgetPayload{Resource: resp.Resource, ResourceContext: resp.ResourceContext, SveltosStatus: resp.SveltosStatus})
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
		mcpCallerReadAuth(ctx),
		conn,
		started,
		startedDynamic,
		parentObj,
		nil,
		selectedTarget,
		mcpSveltosTargetsLimit,
		resourceapi.MCPSetLimit,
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
