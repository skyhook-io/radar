package sveltos

import (
	"encoding/json"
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
		detail := ProfileDetail{
			Context:  in.Context,
			Offset:   offset,
			Limit:    limit,
			Targets:  []TargetDetail{},
			Cleanup:  []CleanupRecord{},
			Coverage: coverage,
		}
		if hasSecondaryReadGap(nil, in.SummariesRead, coverage) {
			detail.Partial = true
		}
		return detail
	}

	d := ReadDelivery(in.Profile, in.Summaries, in.SummariesRead)
	overview := buildProfileOverview(in.Profile, d)
	if hasSecondaryReadGap(in.Profile, in.SummariesRead, coverage) {
		overview.Partial = true
	}

	var annotations map[string]string
	if rawAnn := in.Profile.GetAnnotations(); len(rawAnn) > 0 {
		annotations = make(map[string]string, len(rawAnn))
		for k, v := range rawAnn {
			if k == lastAppliedAnnotationKey {
				continue
			}
			annotations[k] = truncateDiagnostic(v, MaxDiagnosticBytes)
		}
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
	regular := slices.Clone(filtered[start:end])
	if regular == nil {
		regular = []TargetDetail{}
	}
	hasMore := end < targetsTotal

	var pinnedMissing bool
	var pinnedKey *TargetKey
	var extraPinned *TargetDetail
	if in.PinnedTarget != nil {
		pk := normalizeTargetKey(*in.PinnedTarget)
		pinnedKey = &pk
		if idx := slices.IndexFunc(d.Targets, func(t TargetDelivery) bool { return t.Detail.Ref.Key() == pk }); idx >= 0 {
			already := slices.ContainsFunc(regular, func(t TargetDetail) bool { return t.Ref.Key() == pk })
			if !already {
				pt := d.Targets[idx].Detail
				extraPinned = &pt
			}
		} else if !slices.ContainsFunc(d.Cleanup, func(c CleanupRecord) bool { return c.Ref.Key() == pk }) {
			pinnedMissing = true
		}
	}

	page := make([]TargetDetail, 0, len(regular)+1)
	page = append(page, regular...)
	if extraPinned != nil {
		page = append(page, *extraPinned)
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
		CleanupTotal:           len(cleanup),
		Coverage:               coverage,
	}

	if in.ByteBudget > 0 {
		packProfileDetail(&detail, regular, extraPinned, pinnedKey, in.ByteBudget)
	}
	return detail
}

func hasSecondaryReadGap(profile *unstructured.Unstructured, summariesRead ScopeRead, coverage map[string]*resourceapi.Coverage) bool {
	for _, cov := range coverage {
		if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.Gaps) > 0 || len(cov.NarrowedBy) > 0) {
			return true
		}
	}
	if profile == nil {
		return false
	}
	if profile.GetKind() == "Profile" {
		return !summariesRead.coversNamespace(profile.GetNamespace())
	}
	return !summariesRead.Complete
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

func packProfileDetail(detail *ProfileDetail, regular []TargetDetail, extraPinned *TargetDetail, pinnedKey *TargetKey, budget int) {
	allCleanup := detail.Cleanup
	detail.CleanupTotal = len(allCleanup)

	pinnedInRegularIdx := -1
	if pinnedKey != nil && extraPinned == nil {
		pinnedInRegularIdx = slices.IndexFunc(regular, func(t TargetDetail) bool { return t.Ref.Key() == *pinnedKey })
	}
	pinnedInCleanupIdx := -1
	if pinnedKey != nil && pinnedInRegularIdx < 0 && extraPinned == nil {
		pinnedInCleanupIdx = slices.IndexFunc(allCleanup, func(c CleanupRecord) bool { return c.Ref.Key() == *pinnedKey })
	}

	requiredTargetsMin := 0
	switch {
	case len(regular) > 0 && extraPinned != nil:
		requiredTargetsMin = minBoundedTargetSize(regular[0]) + 1 + minBoundedTargetSize(*extraPinned)
	case len(regular) > 0 && pinnedInRegularIdx >= 0:
		requiredTargetsMin = minBoundedTargetSize(regular[pinnedInRegularIdx])
	case len(regular) > 0:
		requiredTargetsMin = minBoundedTargetSize(regular[0])
	case extraPinned != nil:
		requiredTargetsMin = minBoundedTargetSize(*extraPinned)
	}
	var cleanupPinnedMin int
	if pinnedInCleanupIdx >= 0 {
		pc := allCleanup[pinnedInCleanupIdx]
		pc.Reason = ""
		if b, err := json.Marshal(pc); err == nil {
			cleanupPinnedMin = len(b)
		}
	}

	used := boundProfileDetailEnvelope(detail, len(allCleanup), budget, requiredTargetsMin+cleanupPinnedMin)

	packedTargets := make([]TargetDetail, 0, len(regular)+1)
	switch {
	case extraPinned == nil && pinnedInRegularIdx < 0:
		targetBudget := budget - cleanupPinnedMin
		for i, t := range regular {
			b, err := json.Marshal(t)
			if err != nil {
				continue
			}
			delta := len(b)
			if len(packedTargets) > 0 {
				delta++
			}
			if used+delta > targetBudget {
				if len(packedTargets) == 0 {
					bounded := boundTargetDetail(t, max(0, targetBudget-used))
					bb, _ := json.Marshal(bounded)
					packedTargets = append(packedTargets, bounded)
					used += len(bb)
					if i+1 < len(regular) {
						detail.HasMore = true
					}
					break
				}
				detail.HasMore = true
				break
			}
			packedTargets = append(packedTargets, t)
			used += delta
		}

	case pinnedInRegularIdx >= 0:
		pinnedTarget := regular[pinnedInRegularIdx]
		pinnedReserve := len(mustMarshalTarget(pinnedTarget))
		if used+pinnedReserve > budget {
			pinnedReserve = len(mustMarshalTarget(boundTargetDetail(pinnedTarget, max(0, budget-used))))
		}
		pinnedIncluded := false
		for i, t := range regular {
			b, err := json.Marshal(t)
			if err != nil {
				continue
			}
			delta := len(b)
			if len(packedTargets) > 0 {
				delta++
			}
			reserve := 0
			if !pinnedIncluded && i != pinnedInRegularIdx {
				reserve = pinnedReserve + 1
			}
			if used+delta+reserve > budget {
				if i != pinnedInRegularIdx || i+1 < len(regular) {
					detail.HasMore = true
				}
				break
			}
			packedTargets = append(packedTargets, t)
			used += delta
			if i == pinnedInRegularIdx {
				pinnedIncluded = true
			}
		}
		if !pinnedIncluded {
			rem := budget - used
			if len(packedTargets) > 0 {
				rem--
			}
			pt := boundTargetDetail(pinnedTarget, max(0, rem))
			bb := mustMarshalTarget(pt)
			delta := len(bb)
			if len(packedTargets) > 0 {
				delta++
			}
			packedTargets = append(packedTargets, pt)
			used += delta
		}

	default: // extraPinned != nil
		pinnedTarget := *extraPinned
		if len(regular) == 0 {
			pt := boundTargetDetail(pinnedTarget, max(0, budget-used))
			packedTargets = append(packedTargets, pt)
			used += len(mustMarshalTarget(pt))
		} else {
			minReg0 := minBoundedTargetSize(regular[0])
			fullPinnedLen := len(mustMarshalTarget(pinnedTarget))
			pinnedReserve := fullPinnedLen
			if used+minReg0+1+fullPinnedLen > budget {
				pinnedAvail := max(minBoundedTargetSize(pinnedTarget), (budget-used-minReg0-1))
				pinnedReserve = len(mustMarshalTarget(boundTargetDetail(pinnedTarget, max(0, pinnedAvail))))
			}
			for i, t := range regular {
				b, err := json.Marshal(t)
				if err != nil {
					continue
				}
				delta := len(b)
				if len(packedTargets) > 0 {
					delta++
				}
				reserve := pinnedReserve + 1
				if used+delta+reserve > budget {
					if len(packedTargets) == 0 {
						boundedReg := boundTargetDetail(t, max(0, budget-used-reserve))
						bb := mustMarshalTarget(boundedReg)
						packedTargets = append(packedTargets, boundedReg)
						used += len(bb)
						if i+1 < len(regular) {
							detail.HasMore = true
						}
						break
					}
					detail.HasMore = true
					break
				}
				packedTargets = append(packedTargets, t)
				used += delta
			}
			rem := budget - used - 1
			pt := boundTargetDetail(pinnedTarget, max(0, rem))
			bb := mustMarshalTarget(pt)
			packedTargets = append(packedTargets, pt)
			used += len(bb) + 1
		}
	}

	packedCleanup := make([]CleanupRecord, 0, len(allCleanup))
	var cleanupPinnedReserve int
	if pinnedInCleanupIdx >= 0 {
		pinnedCleanup := allCleanup[pinnedInCleanupIdx]
		if b, err := json.Marshal(pinnedCleanup); err == nil {
			cleanupPinnedReserve = len(b)
			if used+cleanupPinnedReserve > budget {
				pinnedCleanup.Reason = ""
				if b2, err2 := json.Marshal(pinnedCleanup); err2 == nil {
					cleanupPinnedReserve = len(b2)
				}
			}
		}
	}
	cleanupPinnedIncluded := false
	for i, c := range allCleanup {
		b, err := json.Marshal(c)
		if err != nil {
			continue
		}
		delta := len(b)
		if len(packedCleanup) > 0 {
			delta++
		}
		reserve := 0
		if pinnedInCleanupIdx >= 0 && !cleanupPinnedIncluded && i != pinnedInCleanupIdx {
			reserve = cleanupPinnedReserve + 1
		}
		if used+delta+reserve > budget {
			detail.CleanupTruncated = true
			break
		}
		packedCleanup = append(packedCleanup, c)
		used += delta
		if i == pinnedInCleanupIdx {
			cleanupPinnedIncluded = true
		}
	}
	if pinnedInCleanupIdx >= 0 && !cleanupPinnedIncluded {
		pc := allCleanup[pinnedInCleanupIdx]
		rem := budget - used
		if len(packedCleanup) > 0 {
			rem--
		}
		if b, err := json.Marshal(pc); err != nil || len(b) > rem {
			pc.Reason = ""
		}
		if b, err := json.Marshal(pc); err == nil {
			delta := len(b)
			if len(packedCleanup) > 0 {
				delta++
			}
			if used+delta <= budget {
				packedCleanup = append(packedCleanup, pc)
				used += delta
			}
		}
		if len(packedCleanup) < len(allCleanup) {
			detail.CleanupTruncated = true
		}
	}

	detail.Targets = packedTargets
	detail.Cleanup = packedCleanup

	enforceFinalProfileDetailBudget(detail, pinnedKey, budget)
}

func probeEnvelopeSize(detail *ProfileDetail, cleanupTotal int) int {
	probe := *detail
	probe.Targets = []TargetDetail{}
	probe.Cleanup = []CleanupRecord{}
	probe.HasMore = true
	probe.CleanupTotal = cleanupTotal
	probe.CleanupTruncated = cleanupTotal > 0
	b, _ := json.Marshal(probe)
	return len(b)
}

func boundProfileDetailEnvelope(detail *ProfileDetail, cleanupTotal, budget, requiredTargetsMin int) int {
	used := probeEnvelopeSize(detail, cleanupTotal)
	if used+requiredTargetsMin <= budget {
		return used
	}
	if len(detail.ProblemTargets) > 0 {
		detail.ProblemTargets = nil
		detail.ProblemTargetsTruncated = true
		used = probeEnvelopeSize(detail, cleanupTotal)
		if used+requiredTargetsMin <= budget {
			return used
		}
	}
	if len(detail.Annotations) > 0 {
		if v, ok := detail.Annotations[PauseAnnotation]; ok {
			detail.Annotations = map[string]string{PauseAnnotation: v}
		} else {
			detail.Annotations = nil
		}
		used = probeEnvelopeSize(detail, cleanupTotal)
		if used+requiredTargetsMin <= budget {
			return used
		}
	}
	if detail.Relationships != nil {
		detail.Relationships = nil
		used = probeEnvelopeSize(detail, cleanupTotal)
		if used+requiredTargetsMin <= budget {
			return used
		}
	}
	if detail.SpecSummary.ClusterSelector != nil || len(detail.SpecSummary.ClusterRefs) > 0 ||
		len(detail.SpecSummary.SetRefs) > 0 || len(detail.SpecSummary.HelmCharts) > 0 ||
		len(detail.SpecSummary.PolicyRefs) > 0 || len(detail.SpecSummary.KustomizationRefs) > 0 ||
		detail.SpecSummary.SuspensionReason != "" {
		detail.SpecSummary = SpecSummary{}
		used = probeEnvelopeSize(detail, cleanupTotal)
		if used+requiredTargetsMin <= budget {
			return used
		}
	}
	if len(detail.Labels) > 0 || len(detail.OwnerReferences) > 0 || len(detail.DependsOn) > 0 ||
		len(detail.RolloutHaltedBy) > 0 || detail.Source != (ProfileSource{}) {
		detail.Labels = nil
		detail.OwnerReferences = nil
		detail.DependsOn = nil
		detail.RolloutHaltedBy = nil
		detail.Source = ProfileSource{}
		used = probeEnvelopeSize(detail, cleanupTotal)
	}
	return used
}

func enforceFinalProfileDetailBudget(detail *ProfileDetail, pinnedKey *TargetKey, budget int) {
	encodedLen := func() int {
		b, err := json.Marshal(detail)
		if err != nil {
			return 0
		}
		return len(b)
	}
	if encodedLen() <= budget {
		return
	}

	// First shed non-pinned cleanup records.
	for len(detail.Cleanup) > 0 && encodedLen() > budget {
		dropIdx := -1
		for i := len(detail.Cleanup) - 1; i >= 0; i-- {
			if pinnedKey == nil || detail.Cleanup[i].Ref.Key() != *pinnedKey {
				dropIdx = i
				break
			}
		}
		if dropIdx < 0 {
			break
		}
		detail.Cleanup = slices.Delete(detail.Cleanup, dropIdx, dropIdx+1)
		detail.CleanupTruncated = true
	}
	if encodedLen() <= budget {
		return
	}

	// Next shed trailing non-pinned targets while preserving at least one target if any exist.
	for len(detail.Targets) > 1 && encodedLen() > budget {
		dropIdx := -1
		for i := len(detail.Targets) - 1; i >= 0; i-- {
			if pinnedKey == nil || detail.Targets[i].Ref.Key() != *pinnedKey {
				dropIdx = i
				break
			}
		}
		if dropIdx < 0 {
			break
		}
		detail.Targets = slices.Delete(detail.Targets, dropIdx, dropIdx+1)
		detail.HasMore = true
	}
	if encodedLen() <= budget {
		return
	}

	// Finally bound any remaining target(s) in place.
	for i := range detail.Targets {
		if encodedLen() <= budget {
			return
		}
		detail.Targets[i] = boundTargetDetail(detail.Targets[i], 0)
	}
}

func mustMarshalTarget(t TargetDetail) []byte {
	b, _ := json.Marshal(t)
	return b
}

func minBoundedTargetSize(t TargetDetail) int {
	return len(mustMarshalTarget(boundTargetDetail(t, 0)))
}

func boundTargetDetail(t TargetDetail, maxBytes int) TargetDetail {
	if b, err := json.Marshal(t); err == nil && len(b) <= maxBytes {
		return t
	}
	out := t
	out.Truncated = true
	if out.Features == nil {
		out.Features = []FeatureDetail{}
	}

	// Trim releases and per-feature failure details first while preserving feature statuses.
	out.HelmReleases = nil
	if len(out.Features) > 0 {
		compact := make([]FeatureDetail, len(out.Features))
		for i, f := range out.Features {
			f.FailureMessage = ""
			f.FailureReason = ""
			f.Drift = nil
			compact[i] = f
		}
		out.Features = compact
	}
	if b, err := json.Marshal(out); err == nil && len(b) <= maxBytes {
		return out
	}

	out.Features = []FeatureDetail{}
	if b, err := json.Marshal(out); err == nil && len(b) <= maxBytes {
		return out
	}

	out.ProfileFailure = ""
	out.SummaryFailure = ""
	out.Dependencies = ""
	out.DependencyBlockers = nil
	out.SummarySuspension = ""
	out.ClusterPausedReason = ""
	out.HelmTargets = nil
	out.Reason = truncateDiagnostic(firstReasonLine(out.Reason), 256)
	if b, err := json.Marshal(out); err == nil && len(b) <= maxBytes {
		return out
	}

	out.Reason = ""
	out.ModeNote = ""
	out.LastApplied = ""
	out.HubMatch = nil
	return out
}

func extractSpecSummary(profile *unstructured.Unstructured) SpecSummary {
	if profile == nil {
		return SpecSummary{}
	}
	spec := nestedMap(profile.Object, "spec")
	summary := SpecSummary{
		SuspensionReason: truncateDiagnostic(nestedString(profile.Object, "status", "suspensionReason"), MaxDiagnosticBytes),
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
