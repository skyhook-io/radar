package sveltos

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const lastAppliedAnnotationKey = "kubectl.kubernetes.io/last-applied-configuration"

// BuildProfileDetail constructs the single-profile detail response with
// profile-wide pause and write-guard facts, filtered/paginated targets,
// guaranteed inclusion of PinnedTarget (when matched), and independent cleanup
// records.
func BuildProfileDetail(in ProfileDetailInput) ProfileDetail {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}

	offset := in.Offset
	if offset < 0 {
		offset = 0
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultTargetsLimit
	} else if limit > MaxTargetsLimit {
		limit = MaxTargetsLimit
	}

	if in.Profile == nil {
		return ProfileDetail{
			Context:  in.Context,
			Offset:   offset,
			Limit:    limit,
			Targets:  []TargetDetail{},
			Cleanup:  []CleanupRecord{},
			Coverage: coverage,
		}
	}

	d := ReadDelivery(in.Profile, in.Summaries, in.SummariesRead)
	overview := buildProfileOverview(in.Profile, d)

	var annotations map[string]string
	if rawAnn := in.Profile.GetAnnotations(); len(rawAnn) > 0 {
		annotations = maps.Clone(rawAnn)
		delete(annotations, lastAppliedAnnotationKey)
		if len(annotations) == 0 {
			annotations = nil
		}
	}

	var ownerRefs []OwnerRef
	if rawOwners := in.Profile.GetOwnerReferences(); len(rawOwners) > 0 {
		ownerRefs = make([]OwnerRef, 0, len(rawOwners))
		for _, o := range rawOwners {
			var ctrl *bool
			if o.Controller != nil {
				v := *o.Controller
				ctrl = &v
			}
			ownerRefs = append(ownerRefs, OwnerRef{
				APIVersion: o.APIVersion,
				Kind:       o.Kind,
				Name:       o.Name,
				UID:        string(o.UID),
				Controller: ctrl,
			})
		}
	}

	needle := strings.ToLower(strings.TrimSpace(in.Query))
	filtered := make([]TargetDetail, 0, len(d.Targets))
	for _, t := range d.Targets {
		if in.StateFilter != "" && t.Detail.State != in.StateFilter {
			continue
		}
		if needle != "" && !targetMatchesQuery(t.Detail.Ref, needle) {
			continue
		}
		filtered = append(filtered, t.Detail)
	}

	targetsTotal := len(filtered)
	start := min(offset, targetsTotal)
	end := min(start+limit, targetsTotal)
	page := make([]TargetDetail, 0, end-start+1)
	page = append(page, filtered[start:end]...)
	hasMore := end < targetsTotal

	var pinnedMissing bool
	var pinnedKey *TargetKey
	if in.PinnedTarget != nil {
		pk := normalizeTargetKey(*in.PinnedTarget)
		pinnedKey = &pk
		if idx := slices.IndexFunc(d.Targets, func(t TargetDelivery) bool { return t.Detail.Ref.Key() == pk }); idx >= 0 {
			already := slices.ContainsFunc(page, func(t TargetDetail) bool { return t.Ref.Key() == pk })
			if !already {
				page = append(page, d.Targets[idx].Detail)
			}
		} else if !slices.ContainsFunc(d.Cleanup, func(c CleanupRecord) bool { return c.Ref.Key() == pk }) {
			pinnedMissing = true
		}
	}

	cleanup := slices.Clone(d.Cleanup)
	if cleanup == nil {
		cleanup = []CleanupRecord{}
	}

	detail := ProfileDetail{
		Context:                in.Context,
		ProfileOverview:        overview,
		HasClusterPausedTarget: d.HasClusterPausedTarget,
		HasNonRetriableFailure: d.HasNonRetriableFailure,
		Annotations:            annotations,
		OwnerReferences:        ownerRefs,
		Relationships:          in.Relationships,
		SpecSummary:            extractSpecSummary(in.Profile),
		Targets:                page,
		TargetsTotal:           targetsTotal,
		Offset:                 offset,
		Limit:                  limit,
		HasMore:                hasMore,
		PinnedTargetMissing:    pinnedMissing,
		Cleanup:                cleanup,
		Coverage:               coverage,
	}

	if in.ByteBudget > 0 {
		packProfileDetail(&detail, pinnedKey, in.ByteBudget)
	}
	return detail
}

func targetMatchesQuery(ref ClusterRef, lowerQuery string) bool {
	plain := strings.ToLower(ref.Namespace + "/" + ref.Name)
	if strings.Contains(plain, lowerQuery) {
		return true
	}
	if ref.Kind == "Cluster" && strings.Contains("capi:"+plain, lowerQuery) {
		return true
	}
	return false
}

func packProfileDetail(detail *ProfileDetail, pinnedKey *TargetKey, budget int) {
	allTargets := detail.Targets
	allCleanup := detail.Cleanup

	probe := *detail
	probe.Targets = []TargetDetail{}
	probe.Cleanup = []CleanupRecord{}
	probe.HasMore = true
	base, _ := json.Marshal(probe)
	used := len(base)

	// Reserve budget for the pinned target first so budget truncation never drops it.
	var pinnedIdx = -1
	var pinnedBytes []byte
	if pinnedKey != nil {
		pinnedIdx = slices.IndexFunc(allTargets, func(t TargetDetail) bool { return t.Ref.Key() == *pinnedKey })
		if pinnedIdx >= 0 {
			pinnedBytes, _ = json.Marshal(allTargets[pinnedIdx])
		}
	}

	packedTargets := make([]TargetDetail, 0, len(allTargets))
	pinnedIncluded := false
	for i, t := range allTargets {
		b, err := json.Marshal(t)
		if err != nil {
			continue
		}
		delta := len(b)
		if len(packedTargets) > 0 {
			delta++
		}
		reserve := 0
		if pinnedIdx >= 0 && !pinnedIncluded && i != pinnedIdx {
			reserve = len(pinnedBytes) + 1
		}
		if used+delta+reserve > budget {
			detail.HasMore = true
			break
		}
		packedTargets = append(packedTargets, t)
		used += delta
		if i == pinnedIdx {
			pinnedIncluded = true
		}
	}
	if pinnedIdx >= 0 && !pinnedIncluded {
		delta := len(pinnedBytes)
		if len(packedTargets) > 0 {
			delta++
		}
		if used+delta <= budget {
			packedTargets = append(packedTargets, allTargets[pinnedIdx])
			used += delta
		}
	}

	packedCleanup := make([]CleanupRecord, 0, len(allCleanup))
	for _, c := range allCleanup {
		b, err := json.Marshal(c)
		if err != nil {
			continue
		}
		delta := len(b)
		if len(packedCleanup) > 0 {
			delta++
		}
		if used+delta > budget {
			break
		}
		packedCleanup = append(packedCleanup, c)
		used += delta
	}

	detail.Targets = packedTargets
	detail.Cleanup = packedCleanup
}

func extractSpecSummary(profile *unstructured.Unstructured) SpecSummary {
	if profile == nil {
		return SpecSummary{}
	}
	spec := nestedMap(profile.Object, "spec")
	summary := SpecSummary{
		SuspensionReason: nestedString(profile.Object, "status", "suspensionReason"),
	}
	if spec == nil {
		return summary
	}

	if sel := nestedMap(spec, "clusterSelector"); sel != nil {
		var ls LabelSelector
		if ml := nestedMap(sel, "matchLabels"); len(ml) > 0 {
			ls.MatchLabels = make(map[string]string, len(ml))
			for k, v := range ml {
				if s, ok := v.(string); ok {
					ls.MatchLabels[k] = s
				}
			}
		}
		for _, item := range nestedSlice(sel, "matchExpressions") {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			ls.MatchExpressions = append(ls.MatchExpressions, LabelSelectorRequirement{
				Key:      nestedString(m, "key"),
				Operator: nestedString(m, "operator"),
				Values:   nestedStringSlice(m, "values"),
			})
		}
		if len(ls.MatchLabels) > 0 || len(ls.MatchExpressions) > 0 {
			summary.ClusterSelector = &ls
		}
	}

	for _, item := range nestedSlice(spec, "clusterRefs") {
		if m, ok := item.(map[string]any); ok {
			if ref, ok := clusterRefFromMap(m); ok {
				summary.ClusterRefs = append(summary.ClusterRefs, ref)
			}
		}
	}

	summary.SetRefs = nestedStringSlice(spec, "setRefs")

	for _, item := range nestedSlice(spec, "helmCharts") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		summary.HelmCharts = append(summary.HelmCharts, HelmChartSummary{
			RepositoryURL:    nestedString(m, "repositoryURL"),
			RepositoryName:   nestedString(m, "repositoryName"),
			ChartName:        nestedString(m, "chartName"),
			ChartVersion:     nestedString(m, "chartVersion"),
			ReleaseName:      nestedString(m, "releaseName"),
			ReleaseNamespace: nestedString(m, "releaseNamespace"),
			HelmChartAction:  nestedString(m, "helmChartAction"),
		})
	}

	for _, item := range nestedSlice(spec, "policyRefs") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		summary.PolicyRefs = append(summary.PolicyRefs, PolicyRefSummary{
			Kind:           nestedString(m, "kind"),
			Namespace:      nestedString(m, "namespace"),
			Name:           nestedString(m, "name"),
			DeploymentType: nestedString(m, "deploymentType"),
		})
	}

	for _, item := range nestedSlice(spec, "kustomizationRefs") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		summary.KustomizationRefs = append(summary.KustomizationRefs, KustomizationRefSummary{
			Kind:      nestedString(m, "kind"),
			Namespace: nestedString(m, "namespace"),
			Name:      nestedString(m, "name"),
			Path:      nestedString(m, "path"),
		})
	}

	return summary
}
