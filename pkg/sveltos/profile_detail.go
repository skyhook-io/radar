package sveltos

import (
	"cmp"
	"container/heap"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	lastAppliedAnnotationKey   = "kubectl.kubernetes.io/last-applied-configuration"
	pinnedTargetFieldOverhead  = len(`,"pinnedTarget":`)
	pinnedCleanupFieldOverhead = len(`,"pinnedCleanup":`)
	maxSpecStringBytes         = 512
	maxSelectorValues          = 20
)

// BuildProfileDetail constructs the single-profile detail response with
// bounded-by-construction envelope sections, a contiguous target prefix from
// offset, separate pinned target/cleanup fields when outside the returned
// prefix, and an encoded-byte budget check.
func BuildProfileDetail(in ProfileDetailInput) (ProfileDetail, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}

	budget := in.ByteBudget
	if budget <= 0 {
		budget = DefaultByteBudget
	} else if budget < MinByteBudget {
		budget = MinByteBudget
	}

	offset := max(in.Offset, 0)
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultTargetsLimit
	} else if limit > MaxTargetsLimit {
		limit = MaxTargetsLimit
	}

	ctx := truncateDiagnostic(in.Context, MaxDiagnosticBytes)
	if in.Profile == nil {
		detail := ProfileDetail{
			Context:  ctx,
			Offset:   offset,
			Limit:    limit,
			Targets:  []TargetDetail{},
			Cleanup:  []CleanupRecord{},
			Coverage: coverage,
		}
		detail.Partial = hasSecondaryReadGap(nil, in.SummariesRead, coverage)
		return finalizeProfileDetail(detail, budget)
	}

	if in.ExplainCandidatesOnly {
		needle := strings.ToLower(strings.TrimSpace(in.Query))
		candidates, total, truncated := selectExplainCandidates(in.Profile, in.SveltosClusters, in.CAPIClusters, needle, limit)
		detail := ProfileDetail{
			Context: ctx,
			ProfileOverview: ProfileOverview{
				Kind:      in.Profile.GetKind(),
				Namespace: in.Profile.GetNamespace(),
				Name:      in.Profile.GetName(),
				UID:       string(in.Profile.GetUID()),
				Partial:   hasSecondaryReadGap(nil, ScopeRead{}, coverage),
			},
			Targets:                    []TargetDetail{},
			Offset:                     offset,
			Limit:                      limit,
			Cleanup:                    []CleanupRecord{},
			ExplainCandidates:          candidates,
			ExplainCandidatesTotal:     total,
			ExplainCandidatesTruncated: truncated,
			Coverage:                   coverage,
		}
		for len(detail.ExplainCandidates) > 0 && jsonLen(detail)+1 > budget {
			detail.ExplainCandidates = detail.ExplainCandidates[:len(detail.ExplainCandidates)-1]
			detail.ExplainCandidatesTruncated = true
		}
		return finalizeProfileDetail(detail, budget)
	}

	regs := indexRegistrations(in.SveltosClusters, in.CAPIClusters)
	owned := ownedSummaries(in.Profile, in.Summaries)
	var ownedReports map[TargetKey]*unstructured.Unstructured
	if len(in.Reports) > 0 {
		if uid := string(in.Profile.GetUID()); uid != "" {
			ownedReports = indexReports(in.Reports)[uid]
		}
	}
	d := readDeliveryIndexed(in.Profile, owned, ownedReports, in.SummariesRead, regs, in.Redact)
	overview := buildProfileOverview(in.Profile, d)
	if hasSecondaryReadGap(in.Profile, in.SummariesRead, coverage) {
		overview.Partial = true
	}

	var targeting []TargetExplanation
	if len(in.ExplainTargets) > 0 {
		targetByKey := make(map[TargetKey]TargetDelivery, len(d.Targets))
		for _, td := range d.Targets {
			targetByKey[normalizeTargetKey(td.Detail.Ref.Key())] = td
		}
		summaryByKey := make(map[TargetKey]*unstructured.Unstructured, len(owned))
		for _, s := range owned {
			if ref, ok := SummaryTarget(s); ok {
				k := normalizeTargetKey(ref.Key())
				if existing, exists := summaryByKey[k]; !exists || (existing.GetDeletionTimestamp() != nil && s.GetDeletionTimestamp() == nil) {
					summaryByKey[k] = s
				}
			}
		}
		seen := make(map[TargetKey]bool, len(in.ExplainTargets))
		targeting = make([]TargetExplanation, 0, len(in.ExplainTargets))
		for _, rawKey := range in.ExplainTargets {
			k := normalizeTargetKey(rawKey)
			if seen[k] {
				continue
			}
			seen[k] = true
			ref := ClusterRef{
				Group:     k.Group,
				Kind:      k.Kind,
				Namespace: k.Namespace,
				Name:      k.Name,
			}
			reg := regs[k]
			if reg != nil && reg.GetUID() != "" {
				ref.UID = string(reg.GetUID())
			}
			var deliverySummary *TargetSummary
			var summaryObj *unstructured.Unstructured
			if td, ok := targetByKey[k]; ok {
				ts := td.Detail.TargetSummary
				deliverySummary = &ts
				summaryObj = td.Summary
			} else {
				summaryObj = summaryByKey[k]
			}
			targeting = append(targeting, ExplainTargeting(TargetingInput{
				Profile:             in.Profile,
				Cluster:             ref,
				Registration:        reg,
				Sets:                in.Sets,
				SetRead:             in.SetsRead,
				RelatedProfiles:     in.SiblingProfiles,
				SiblingProfilesRead: in.SiblingProfilesRead,
				Summary:             summaryObj,
				Delivery:            deliverySummary,
				Redact:              in.Redact,
			}))
		}
	}

	needle := strings.ToLower(strings.TrimSpace(in.Query))

	var explainCandidates []ClusterRef
	var explainCandidatesTotal int
	var explainCandidatesTruncated bool
	if in.IncludeExplainCandidates {
		explainCandidates, explainCandidatesTotal, explainCandidatesTruncated = selectExplainCandidates(
			in.Profile,
			in.SveltosClusters,
			in.CAPIClusters,
			needle,
			limit,
		)
	}

	dryRun := d.SyncMode == "DryRun"
	planRedact := in.PlanRedact
	if planRedact == nil {
		planRedact = in.Redact
	}
	profileReadsSecret := ProfileReadsSecret(in.Profile)
	profileResolved := isProfileObject(in.Profile)
	planOptionsFor := func(ns string, summary *unstructured.Unstructured) ReadPlanOptions {
		if in.ReportsFullRead.coversNamespace(ns) {
			return ReadPlanOptions{
				Detail: PlanDetailFull,
				Redact: planRedact,
			}
		}
		if in.ReportsExactChecked != nil && !in.ReportsExactChecked(ns) {
			return ReadPlanOptions{Detail: PlanDetailStructure}
		}
		if !profileResolved {
			return ReadPlanOptions{Detail: PlanDetailStructure, OwnerUnresolved: true}
		}
		return ReadPlanOptions{
			Detail:               PlanDetailFull,
			WithholdSecretSource: profileReadsSecret || ProfileReadsSecret(summary),
			Redact:               planRedact,
		}
	}
	remainingDiffBudget := MaxPlanTotalDiffBytes
	var evidenceTruncated bool
	targetReport := func(key TargetKey, ref ClusterRef, summary *unstructured.Unstructured) *unstructured.Unstructured {
		return reportForTarget(in.Profile, ownedReports, key, ref, summary)
	}
	var configsByTarget map[TargetKey]*unstructured.Unstructured
	if !dryRun && in.IncludeEvidence {
		configsByTarget = indexConfigurations(in.Configurations)
	}

	if in.IncludeEvidence {
		var pinKey *TargetKey
		if in.PinnedTarget != nil {
			k := normalizeTargetKey(*in.PinnedTarget)
			pinKey = &k
		}
		autoAll := pinKey == nil && len(d.Targets) <= MaxAutoEvidenceTargets
		for i := range d.Targets {
			key := normalizeTargetKey(d.Targets[i].Detail.Ref.Key())
			if pinKey != nil {
				if key != *pinKey {
					continue
				}
			} else if !autoAll {
				continue
			}
			ref := d.Targets[i].Detail.Ref
			if dryRun {
				if rep := targetReport(key, ref, d.Targets[i].Summary); rep != nil {
					plan := ReadPlanWithOptions(in.Profile, rep, &ref, d.Targets[i].Summary, planOptionsFor(rep.GetNamespace(), d.Targets[i].Summary))
					var trunc bool
					plan, remainingDiffBudget, trunc = boundPlan(plan, remainingDiffBudget, planRedact)
					if trunc {
						evidenceTruncated = true
					}
					d.Targets[i].Detail.Plan = &PlanEvidence{Plan: plan}
				} else if in.ReportsRead.coversNamespace(ref.Namespace) {
					plan := ReadPlanWithOptions(in.Profile, nil, &ref, d.Targets[i].Summary, planOptionsFor(ref.Namespace, d.Targets[i].Summary))
					d.Targets[i].Detail.Plan = &PlanEvidence{Plan: plan}
				} else {
					d.Targets[i].Detail.Plan = &PlanEvidence{
						Plan: Plan{
							State:           PlanStateUnavailable,
							UnavailableCode: in.ReportsRead.gapCodeFor(ref.Namespace, coverage["clusterreports"]),
						},
						Unavailable: fmt.Sprintf("Radar couldn't verify ClusterReports in %s.", ref.Namespace),
					}
				}
			} else {
				if cfg := configsByTarget[key]; cfg != nil {
					grp, appliedState := ResolveAppliedForProfile(cfg, in.Profile)
					ev, trunc := boundAppliedEvidence(grp, appliedState, MaxAppliedResourcesPerTarget, MaxAppliedChartsPerTarget, in.Redact)
					if trunc {
						evidenceTruncated = true
					}
					d.Targets[i].Detail.Applied = ev
				} else if in.ConfigurationsRead.coversNamespace(ref.Namespace) {
					d.Targets[i].Detail.Applied = &AppliedEvidence{
						State: AppliedStateNoConfiguration,
					}
				} else {
					d.Targets[i].Detail.Applied = &AppliedEvidence{
						State:           AppliedStateUnavailable,
						Unavailable:     fmt.Sprintf("Radar couldn't verify ClusterConfigurations in %s.", ref.Namespace),
						UnavailableCode: in.ConfigurationsRead.gapCodeFor(ref.Namespace, coverage["clusterconfigurations"]),
					}
				}
			}
		}
	}

	var planOverview []PlanGroup
	var planUnavailableCount int
	if in.IncludePlanOverview && dryRun {
		planItems := make([]TargetPlan, 0, len(d.Targets))
		for _, td := range d.Targets {
			if td.Detail.State == StateCleanup {
				continue
			}
			ref := td.Detail.Ref
			key := normalizeTargetKey(ref.Key())
			if rep := targetReport(key, ref, td.Summary); rep != nil {
				planItems = append(planItems, TargetPlan{
					Target: ref,
					Plan:   ReadPlanWithOptions(in.Profile, rep, &ref, td.Summary, planOptionsFor(rep.GetNamespace(), td.Summary)),
				})
			} else if in.ReportsRead.coversNamespace(ref.Namespace) {
				planItems = append(planItems, TargetPlan{
					Target: ref,
					Plan:   ReadPlanWithOptions(in.Profile, nil, &ref, td.Summary, planOptionsFor(ref.Namespace, td.Summary)),
				})
			} else {
				planUnavailableCount++
			}
		}
		var planTrunc bool
		planOverview, planTrunc = groupPlansRedacted(planItems, remainingDiffBudget, planRedact)
		if planTrunc {
			evidenceTruncated = true
		}
	}

	var envelopeTruncated []string
	boundOverviewEnvelope(&overview, &envelopeTruncated)

	annotations, annTruncated := extractAnnotations(in.Profile, in.Redact)
	if annTruncated {
		envelopeTruncated = append(envelopeTruncated, "annotations")
	}

	specSummary, specTruncated := extractSpecSummary(in.Profile, in.Redact)
	envelopeTruncated = append(envelopeTruncated, specTruncated...)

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
				APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name, UID: string(o.UID), Controller: ctrl,
			})
		}
	}

	filtered := make([]TargetDetail, 0, len(d.Targets))
	for _, t := range d.Targets {
		if (in.StateFilter == "" || t.Detail.State == in.StateFilter) &&
			(needle == "" || targetMatchesQuery(t.Detail.Ref, needle)) {
			filtered = append(filtered, t.Detail)
		}
	}

	targetsTotal := len(filtered)
	start := min(offset, targetsTotal)
	regular := filtered[start:min(start+limit, targetsTotal)]

	var pinnedTarget *TargetDetail
	var pinnedCleanup *CleanupRecord
	pinnedInRegularIdx, pinnedInCleanupIdx := -1, -1
	pinnedMissing := false
	if in.PinnedTarget != nil {
		pk := normalizeTargetKey(*in.PinnedTarget)
		if idx := slices.IndexFunc(d.Targets, func(t TargetDelivery) bool { return t.Detail.Ref.Key() == pk }); idx >= 0 {
			pt := d.Targets[idx].Detail
			pinnedTarget = &pt
			pinnedInRegularIdx = slices.IndexFunc(regular, func(t TargetDetail) bool { return t.Ref.Key() == pk })
		} else if cIdx := slices.IndexFunc(d.Cleanup, func(c CleanupRecord) bool { return c.Ref.Key() == pk }); cIdx >= 0 {
			pc := d.Cleanup[cIdx]
			pinnedCleanup = &pc
			pinnedInCleanupIdx = cIdx
		} else if summaryCoversCandidateNamespace(in.Profile, pk.Namespace, in.SummariesRead) {
			pinnedMissing = true
		} else {
			overview.Partial = true
		}
	}

	detail := ProfileDetail{
		Context:                    ctx,
		ProfileOverview:            overview,
		HasClusterPausedTarget:     d.HasClusterPausedTarget,
		HasNonRetriableFailure:     d.HasNonRetriableFailure,
		Annotations:                annotations,
		OwnerReferences:            ownerRefs,
		Relationships:              in.Relationships,
		SpecSummary:                specSummary,
		EnvelopeTruncated:          envelopeTruncated,
		Targets:                    []TargetDetail{},
		TargetsTotal:               targetsTotal,
		Offset:                     offset,
		Limit:                      limit,
		PinnedTargetMissing:        pinnedMissing,
		Cleanup:                    []CleanupRecord{},
		CleanupTotal:               len(d.Cleanup),
		PlanOverview:               planOverview,
		PlanOverviewTotal:          len(planOverview),
		PlanUnavailableCount:       planUnavailableCount,
		Targeting:                  targeting,
		TargetingTotal:             len(targeting),
		ExplainCandidates:          explainCandidates,
		ExplainCandidatesTotal:     explainCandidatesTotal,
		ExplainCandidatesTruncated: explainCandidatesTruncated,
		EvidenceTruncated:          evidenceTruncated,
		Coverage:                   coverage,
	}

	packProfileDetail(&detail, regular, start, targetsTotal, d.Cleanup, pinnedTarget, pinnedInRegularIdx, pinnedCleanup, pinnedInCleanupIdx, budget)
	return finalizeProfileDetail(detail, budget)
}

func finalizeProfileDetail(detail ProfileDetail, budget int) (ProfileDetail, error) {
	wire, err := json.Marshal(detail)
	if err != nil {
		return ProfileDetail{}, err
	}
	if len(wire) > budget {
		return ProfileDetail{}, ErrDetailTooLarge
	}
	return detail, nil
}

func boundOverviewEnvelope(overview *ProfileOverview, truncated *[]string) {
	overview.MaxUpdate = truncateDiagnostic(overview.MaxUpdate, maxSpecStringBytes)
	overview.Source.RepositoryURL = truncateDiagnostic(overview.Source.RepositoryURL, maxSpecStringBytes)
	overview.Source.ChartName = truncateDiagnostic(overview.Source.ChartName, maxSpecStringBytes)
	overview.Source.ChartVersion = truncateDiagnostic(overview.Source.ChartVersion, maxSpecStringBytes)
	overview.Source.Label = truncateDiagnostic(overview.Source.Label, MaxDiagnosticBytes)

	if len(overview.Labels) > 0 {
		var cut bool
		overview.Labels, cut = capStringMap(overview.Labels, MaxEnvelopeLabels, maxSpecStringBytes)
		if cut {
			*truncated = append(*truncated, "labels")
		}
	}
	if len(overview.DependsOn) > 0 {
		var cut bool
		overview.DependsOn, cut = capStringSlice(overview.DependsOn, MaxSpecSummaryItems, maxSpecStringBytes)
		if cut {
			*truncated = append(*truncated, "dependsOn")
		}
	}
	problemCut := overview.ProblemTargetsTruncated
	for i := range overview.ProblemTargets {
		if len(overview.ProblemTargets[i].HelmTargets) > MaxSpecSummaryItems {
			overview.ProblemTargets[i].HelmTargets = slices.Clone(overview.ProblemTargets[i].HelmTargets[:MaxSpecSummaryItems])
			problemCut = true
		}
	}
	if problemCut {
		*truncated = append(*truncated, "problemTargets")
	}
}

func isPriorityAnnotation(k string) bool {
	return k == PauseAnnotation ||
		k == "argocd.argoproj.io/tracking-id" ||
		k == "meta.helm.sh/release-name" ||
		k == "meta.helm.sh/release-namespace" ||
		strings.Contains(k, "projectsveltos.io/") ||
		strings.Contains(k, ".toolkit.fluxcd.io/")
}

func extractAnnotations(profile *unstructured.Unstructured, redact func(string) string) (map[string]string, bool) {
	rawAnn := profile.GetAnnotations()
	keys := make([]string, 0, len(rawAnn))
	for k := range rawAnn {
		if k != lastAppliedAnnotationKey {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, false
	}
	// Keep pause and GitOps ownership annotations ahead of arbitrary user annotations.
	slices.SortFunc(keys, func(a, b string) int {
		pa, pb := isPriorityAnnotation(a), isPriorityAnnotation(b)
		if pa != pb {
			if pa {
				return -1
			}
			return 1
		}
		return cmp.Compare(a, b)
	})
	truncated := len(keys) > MaxEnvelopeAnnotations
	if truncated {
		keys = keys[:MaxEnvelopeAnnotations]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = clipDiagnostic(redact, rawAnn[k], MaxDiagnosticBytes)
	}
	return out, truncated
}

func capStringMap(in map[string]string, limit, maxValBytes int) (map[string]string, bool) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	truncated := len(keys) > limit
	if truncated {
		keys = keys[:limit]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = truncateDiagnostic(in[k], maxValBytes)
	}
	return out, truncated
}

func capStringSlice(in []string, limit, maxBytes int) ([]string, bool) {
	truncated := len(in) > limit
	if truncated {
		in = in[:limit]
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = truncateDiagnostic(s, maxBytes)
	}
	return out, truncated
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
	return strings.Contains(plain, lowerQuery) || (ref.Kind == "Cluster" && strings.Contains("capi:"+plain, lowerQuery))
}

func compareClusterRefOrder(a, b ClusterRef) int {
	return cmp.Or(
		cmp.Compare(a.Namespace, b.Namespace),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Kind, b.Kind),
	)
}

type clusterRefMaxHeap []ClusterRef

func (h clusterRefMaxHeap) Len() int           { return len(h) }
func (h clusterRefMaxHeap) Less(i, j int) bool { return compareClusterRefOrder(h[i], h[j]) > 0 }
func (h clusterRefMaxHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *clusterRefMaxHeap) Push(x any)        { *h = append(*h, x.(ClusterRef)) }
func (h *clusterRefMaxHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// selectExplainCandidates scans readable registrations excluding the profile's
// recorded matchingClusters, applying needle and limit via a bounded max-heap
// so memory and sorting stay O(limit) instead of sorting the full inventory.
func selectExplainCandidates(
	profile *unstructured.Unstructured,
	sveltosClusters, capiClusters []*unstructured.Unstructured,
	needle string,
	limit int,
) ([]ClusterRef, int, bool) {
	recordedSet := make(map[TargetKey]bool)
	if profile != nil {
		for _, ref := range extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")) {
			recordedSet[normalizeTargetKey(ref.Key())] = true
		}
	}
	seenCand := make(map[TargetKey]bool)
	top := make(clusterRefMaxHeap, 0, min(limit, len(sveltosClusters)+len(capiClusters)))
	total := 0
	scan := func(items []*unstructured.Unstructured, group, kind string) {
		for _, obj := range items {
			if obj == nil || obj.GetNamespace() == "" || obj.GetName() == "" {
				continue
			}
			ref := ClusterRef{
				Group:     group,
				Kind:      kind,
				Namespace: obj.GetNamespace(),
				Name:      obj.GetName(),
			}
			if needle != "" && !targetMatchesQuery(ref, needle) {
				continue
			}
			k := normalizeTargetKey(ref.Key())
			if recordedSet[k] || seenCand[k] {
				continue
			}
			seenCand[k] = true
			total++
			if limit <= 0 {
				continue
			}
			if len(top) < limit {
				heap.Push(&top, ref)
			} else if compareClusterRefOrder(ref, top[0]) < 0 {
				top[0] = ref
				heap.Fix(&top, 0)
			}
		}
	}
	scan(sveltosClusters, ClusterGroup, "SveltosCluster")
	scan(capiClusters, CAPIGroup, "Cluster")
	slices.SortFunc(top, compareClusterRefOrder)
	return []ClusterRef(top), total, total > len(top)
}

func packProfileDetail(
	detail *ProfileDetail,
	regular []TargetDetail,
	start, targetsTotal int,
	allCleanup []CleanupRecord,
	pinnedTarget *TargetDetail,
	pinnedInRegularIdx int,
	pinnedCleanup *CleanupRecord,
	pinnedInCleanupIdx int,
	budget int,
) {
	minFirstRow := 0
	if len(regular) > 0 {
		minFirstRow = jsonLen(boundTargetDetail(regular[0], 0))
	}
	// pinnedTarget and pinnedCleanup are mutually exclusive; reserve the
	// minimum pinned row before trimming envelope sections so target+explain
	// cannot overflow the budget when the pin is appended later.
	needTargetPin := pinnedTarget != nil && pinnedInRegularIdx != 0
	minPinRow := 0
	if needTargetPin {
		minPinRow = pinnedTargetFieldOverhead + jsonLen(boundTargetDetail(*pinnedTarget, 0))
	} else if pinnedCleanup != nil {
		minPinRow = pinnedCleanupFieldOverhead + jsonLen(boundCleanupRecord(*pinnedCleanup, 0))
	}
	minRequired := minFirstRow + minPinRow

	used := probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
	if used+minRequired > budget && len(detail.PlanOverview) > 0 {
		// Degrade plan overview progressively while preserving per-group
		// summaries, counts, and an explicit omitted-group count:
		// 1) strip diffs, 2) strip entries, 3) drop member target lists,
		// 4) drop tail groups keeping PlanOverviewTotal + PlanOverviewOmittedGroups.
		for i := range detail.PlanOverview {
			for j := range detail.PlanOverview[i].Entries {
				if detail.PlanOverview[i].Entries[j].Diff != "" {
					detail.PlanOverview[i].Entries[j].Diff = ""
					detail.PlanOverview[i].Entries[j].DiffTruncated = true
					detail.PlanOverview[i].Truncated = true
					detail.EvidenceTruncated = true
				}
			}
		}
		used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		if used+minRequired > budget {
			for i := range detail.PlanOverview {
				if len(detail.PlanOverview[i].Entries) > 0 {
					detail.PlanOverview[i].Entries = nil
					detail.PlanOverview[i].Truncated = true
					detail.EvidenceTruncated = true
				}
			}
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
		if used+minRequired > budget {
			for i := range detail.PlanOverview {
				if len(detail.PlanOverview[i].Targets) > 0 {
					if detail.PlanOverview[i].TargetsTotal == 0 {
						detail.PlanOverview[i].TargetsTotal = len(detail.PlanOverview[i].Targets)
					}
					detail.PlanOverview[i].Targets = []ClusterRef{}
					detail.PlanOverview[i].Truncated = true
					detail.EvidenceTruncated = true
				}
			}
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
		if used+minRequired > budget {
			for len(detail.PlanOverview) > 0 && used+minRequired > budget {
				detail.PlanOverview = detail.PlanOverview[:len(detail.PlanOverview)-1]
				detail.PlanOverviewOmittedGroups++
				detail.EvidenceTruncated = true
				used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
			}
		}
	}

	if used+minRequired > budget && len(detail.Targeting) > 0 {
		// Degrade targeting explanations progressively while preserving counts:
		// 1) cap per-explanation checks to a short prefix,
		// 2) clear checks to [] keeping ChecksTotal + ChecksTruncated,
		// 3) clip reasons and drop embedded delivery summaries,
		// 4) drop tail explanations keeping TargetingTotal + TargetingTruncated.
		const targetingChecksPrefix = 20
		trimmedPrefix := false
		for i := range detail.Targeting {
			if len(detail.Targeting[i].Checks) > targetingChecksPrefix {
				if detail.Targeting[i].ChecksTotal == 0 {
					detail.Targeting[i].ChecksTotal = len(detail.Targeting[i].Checks)
				}
				detail.Targeting[i].Checks = slices.Clone(detail.Targeting[i].Checks[:targetingChecksPrefix])
				detail.Targeting[i].ChecksTruncated = true
				detail.TargetingTruncated = true
				trimmedPrefix = true
			}
		}
		if trimmedPrefix {
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
		if used+minRequired > budget {
			cleared := false
			for i := range detail.Targeting {
				if len(detail.Targeting[i].Checks) > 0 {
					if detail.Targeting[i].ChecksTotal == 0 {
						detail.Targeting[i].ChecksTotal = len(detail.Targeting[i].Checks)
					}
					detail.Targeting[i].Checks = []TargetingCheck{}
					detail.Targeting[i].ChecksTruncated = true
					detail.TargetingTruncated = true
					cleared = true
				}
			}
			if cleared {
				used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
			}
		}
		if used+minRequired > budget {
			for i := range detail.Targeting {
				detail.Targeting[i].Reason = truncateDiagnostic(firstReasonLine(detail.Targeting[i].Reason), 256)
				detail.Targeting[i].Delivery = nil
				detail.TargetingTruncated = true
			}
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
		for len(detail.Targeting) > 0 && used+minRequired > budget {
			detail.Targeting = detail.Targeting[:len(detail.Targeting)-1]
			detail.TargetingTruncated = true
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
	}

	if used+minRequired > budget && len(detail.ExplainCandidates) > 0 {
		for len(detail.ExplainCandidates) > 0 && used+minRequired > budget {
			detail.ExplainCandidates = detail.ExplainCandidates[:len(detail.ExplainCandidates)-1]
			detail.ExplainCandidatesTruncated = true
			used = probeEnvelopeSize(*detail, start, targetsTotal, len(allCleanup))
		}
	}

	// Reserve space for whichever pinned field may be emitted before packing
	// regular rows. When the pinned target is regular[0], it is always packed
	// first in Targets.
	targetPinReserve, cleanupPinReserve := 0, 0
	if needTargetPin {
		full := pinnedTargetFieldOverhead + jsonLen(*pinnedTarget)
		if used+minFirstRow+full <= budget {
			targetPinReserve = full
		} else {
			targetPinReserve = minPinRow
		}
	} else if pinnedCleanup != nil {
		full := pinnedCleanupFieldOverhead + jsonLen(*pinnedCleanup)
		if used+minFirstRow+full <= budget {
			cleanupPinReserve = full
		} else {
			cleanupPinReserve = minPinRow
		}
	}

	packedTargets := make([]TargetDetail, 0, len(regular))
	pinnedTargetInPage := false
	for i, t := range regular {
		delta := jsonLen(t)
		if len(packedTargets) > 0 {
			delta++
		}
		reserve := cleanupPinReserve
		if needTargetPin && !pinnedTargetInPage && i != pinnedInRegularIdx {
			reserve += targetPinReserve
		}
		if used+delta+reserve > budget {
			if len(packedTargets) == 0 {
				bounded := boundTargetDetail(t, max(0, budget-used-reserve))
				packedTargets = append(packedTargets, bounded)
				used += jsonLen(bounded)
				pinnedTargetInPage = i == pinnedInRegularIdx
			}
			break
		}
		packedTargets = append(packedTargets, t)
		used += delta
		if i == pinnedInRegularIdx {
			pinnedTargetInPage = true
		}
	}
	detail.Targets = packedTargets
	if next := start + len(packedTargets); next < targetsTotal {
		detail.HasMore = true
		detail.NextOffset = &next
	}

	if pinnedTarget != nil && !pinnedTargetInPage {
		pt := boundTargetDetail(*pinnedTarget, max(0, budget-used-pinnedTargetFieldOverhead))
		detail.PinnedTarget = &pt
		used += pinnedTargetFieldOverhead + jsonLen(pt)
	}

	packedCleanup := make([]CleanupRecord, 0, len(allCleanup))
	pinnedCleanupInList := false
	for i, c := range allCleanup {
		delta := jsonLen(c)
		if len(packedCleanup) > 0 {
			delta++
		}
		reserve := 0
		if pinnedCleanup != nil && !pinnedCleanupInList && i != pinnedInCleanupIdx {
			reserve = cleanupPinReserve
		}
		if used+delta+reserve > budget {
			detail.CleanupTruncated = true
			break
		}
		packedCleanup = append(packedCleanup, c)
		used += delta
		if i == pinnedInCleanupIdx {
			pinnedCleanupInList = true
		}
	}
	detail.Cleanup = packedCleanup

	if pinnedCleanup != nil && !pinnedCleanupInList {
		pc := boundCleanupRecord(*pinnedCleanup, max(0, budget-used-pinnedCleanupFieldOverhead))
		detail.PinnedCleanup = &pc
		if len(packedCleanup) < len(allCleanup) {
			detail.CleanupTruncated = true
		}
	}
}

func probeEnvelopeSize(detail ProfileDetail, start, targetsTotal, cleanupTotal int) int {
	detail.Targets, detail.Cleanup = []TargetDetail{}, []CleanupRecord{}
	detail.PinnedTarget, detail.PinnedCleanup = nil, nil
	if start+1 < targetsTotal {
		detail.HasMore = true
		next := targetsTotal
		detail.NextOffset = &next
	}
	if cleanupTotal > 0 {
		detail.CleanupTruncated = true
	}
	return jsonLen(detail)
}

func jsonLen(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}

func boundTargetDetail(t TargetDetail, maxBytes int) TargetDetail {
	if jsonLen(t) <= maxBytes {
		return t
	}
	out := t
	out.Truncated = true
	if out.Features == nil {
		out.Features = []FeatureDetail{}
	}

	// Trim large evidence payloads first while preserving summaries and counts.
	if out.Plan != nil {
		p := *out.Plan
		if len(p.Entries) > 0 {
			compact := make([]PlanEntry, len(p.Entries))
			for i, e := range p.Entries {
				if e.Diff != "" {
					e.Diff = ""
					e.DiffTruncated = true
					p.Truncated = true
				}
				compact[i] = e
			}
			p.Entries = compact
			out.Plan = &p
			if jsonLen(out) <= maxBytes {
				return out
			}
		}
		p.Entries = nil
		p.Truncated = true
		out.Plan = &p
		if jsonLen(out) <= maxBytes {
			return out
		}
	}
	if out.Applied != nil {
		a := *out.Applied
		if len(a.Resources) > 0 || len(a.Charts) > 0 {
			a.Resources = nil
			a.Charts = nil
			a.Truncated = true
			out.Applied = &a
			if jsonLen(out) <= maxBytes {
				return out
			}
		}
	}

	// Trim releases and per-feature failure details next while preserving feature statuses.
	out.HelmReleases = nil
	if len(out.Features) > 0 {
		compact := make([]FeatureDetail, len(out.Features))
		for i, f := range out.Features {
			f.FailureMessage, f.FailureReason, f.Drift = "", "", nil
			compact[i] = f
		}
		out.Features = compact
	}
	if jsonLen(out) <= maxBytes {
		return out
	}

	out.Features = []FeatureDetail{}
	if jsonLen(out) <= maxBytes {
		return out
	}

	out.ProfileFailure, out.SummaryFailure, out.Dependencies = "", "", ""
	out.DependencyBlockers, out.HelmTargets = nil, nil
	out.SummarySuspension, out.ClusterPausedReason = "", ""
	out.Reason = truncateDiagnostic(firstReasonLine(out.Reason), 256)
	if jsonLen(out) <= maxBytes {
		return out
	}

	out.Reason, out.ModeNote, out.LastApplied, out.HubMatch = "", "", "", nil
	return out
}

func boundCleanupRecord(c CleanupRecord, maxBytes int) CleanupRecord {
	if jsonLen(c) <= maxBytes {
		return c
	}
	c.Reason = truncateDiagnostic(firstReasonLine(c.Reason), 256)
	if jsonLen(c) <= maxBytes {
		return c
	}
	c.Reason, c.HubMatch = "", nil
	return c
}

func collectSpecMaps[T any](items []any, parse func(map[string]any) (T, bool)) ([]T, int) {
	var out []T
	total := 0
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		v, ok := parse(m)
		if !ok {
			continue
		}
		total++
		if len(out) < MaxSpecSummaryItems {
			out = append(out, v)
		}
	}
	return out, total
}

func extractSpecSummary(profile *unstructured.Unstructured, redact func(string) string) (SpecSummary, []string) {
	if profile == nil {
		return SpecSummary{}, nil
	}
	spec := nestedMap(profile.Object, "spec")
	summary := SpecSummary{
		SuspensionReason: clipDiagnostic(redact, nestedString(profile.Object, "status", "suspensionReason"), MaxDiagnosticBytes),
	}
	if spec == nil {
		return summary, nil
	}
	summary.StopMatchingBehavior = truncateDiagnostic(nestedString(spec, "stopMatchingBehavior"), maxSpecStringBytes)

	var truncated []string

	if sel := nestedMap(spec, "clusterSelector"); sel != nil {
		var ls LabelSelector
		if ml := nestedMap(sel, "matchLabels"); len(ml) > 0 {
			raw := make(map[string]string, len(ml))
			for k, v := range ml {
				if s, ok := v.(string); ok {
					raw[k] = s
				}
			}
			if len(raw) > 0 {
				ls.MatchLabelsTotal = len(raw)
				var cut bool
				ls.MatchLabels, cut = capStringMap(raw, MaxSpecSummaryItems, maxSpecStringBytes)
				if cut {
					truncated = append(truncated, "specSummary.clusterSelector.matchLabels")
				}
			}
		}
		exprCut := false
		ls.MatchExpressions, ls.MatchExpressionsTotal = collectSpecMaps(nestedSlice(sel, "matchExpressions"), func(m map[string]any) (LabelSelectorRequirement, bool) {
			var vals []string
			if rawVals := nestedStringSlice(m, "values"); len(rawVals) > 0 {
				var cut bool
				vals, cut = capStringSlice(rawVals, maxSelectorValues, maxSpecStringBytes)
				exprCut = exprCut || cut
			}
			return LabelSelectorRequirement{
				Key:      truncateDiagnostic(nestedString(m, "key"), maxSpecStringBytes),
				Operator: nestedString(m, "operator"),
				Values:   vals,
			}, true
		})
		if exprCut || ls.MatchExpressionsTotal > len(ls.MatchExpressions) {
			truncated = append(truncated, "specSummary.clusterSelector.matchExpressions")
		}
		if len(ls.MatchLabels) > 0 || len(ls.MatchExpressions) > 0 {
			summary.ClusterSelector = &ls
		}
	}

	summary.ClusterRefs, summary.ClusterRefsTotal = collectSpecMaps(nestedSlice(spec, "clusterRefs"), clusterRefFromMap)
	if summary.ClusterRefsTotal > len(summary.ClusterRefs) {
		truncated = append(truncated, "specSummary.clusterRefs")
	}

	if rawSetRefs := nestedStringSlice(spec, "setRefs"); len(rawSetRefs) > 0 {
		summary.SetRefsTotal = len(rawSetRefs)
		var cut bool
		summary.SetRefs, cut = capStringSlice(rawSetRefs, MaxSpecSummaryItems, maxSpecStringBytes)
		if cut {
			truncated = append(truncated, "specSummary.setRefs")
		}
	}

	summary.HelmCharts, summary.HelmChartsTotal = collectSpecMaps(nestedSlice(spec, "helmCharts"), func(m map[string]any) (HelmChartSummary, bool) {
		return HelmChartSummary{
			RepositoryURL:    clipDiagnostic(redact, nestedString(m, "repositoryURL"), maxSpecStringBytes),
			RepositoryName:   truncateDiagnostic(nestedString(m, "repositoryName"), maxSpecStringBytes),
			ChartName:        truncateDiagnostic(nestedString(m, "chartName"), maxSpecStringBytes),
			ChartVersion:     truncateDiagnostic(nestedString(m, "chartVersion"), maxSpecStringBytes),
			ReleaseName:      truncateDiagnostic(nestedString(m, "releaseName"), maxSpecStringBytes),
			ReleaseNamespace: truncateDiagnostic(nestedString(m, "releaseNamespace"), maxSpecStringBytes),
			HelmChartAction:  truncateDiagnostic(nestedString(m, "helmChartAction"), maxSpecStringBytes),
		}, true
	})
	if summary.HelmChartsTotal > len(summary.HelmCharts) {
		truncated = append(truncated, "specSummary.helmCharts")
	}

	summary.PolicyRefs, summary.PolicyRefsTotal = collectSpecMaps(nestedSlice(spec, "policyRefs"), func(m map[string]any) (PolicyRefSummary, bool) {
		return PolicyRefSummary{
			Kind:           truncateDiagnostic(nestedString(m, "kind"), maxSpecStringBytes),
			Namespace:      truncateDiagnostic(nestedString(m, "namespace"), maxSpecStringBytes),
			Name:           truncateDiagnostic(nestedString(m, "name"), maxSpecStringBytes),
			DeploymentType: truncateDiagnostic(nestedString(m, "deploymentType"), maxSpecStringBytes),
		}, true
	})
	if summary.PolicyRefsTotal > len(summary.PolicyRefs) {
		truncated = append(truncated, "specSummary.policyRefs")
	}

	summary.KustomizationRefs, summary.KustomizationRefsTotal = collectSpecMaps(nestedSlice(spec, "kustomizationRefs"), func(m map[string]any) (KustomizationRefSummary, bool) {
		return KustomizationRefSummary{
			Kind:      truncateDiagnostic(nestedString(m, "kind"), maxSpecStringBytes),
			Namespace: truncateDiagnostic(nestedString(m, "namespace"), maxSpecStringBytes),
			Name:      truncateDiagnostic(nestedString(m, "name"), maxSpecStringBytes),
			Path:      truncateDiagnostic(nestedString(m, "path"), maxSpecStringBytes),
		}, true
	})
	if summary.KustomizationRefsTotal > len(summary.KustomizationRefs) {
		truncated = append(truncated, "specSummary.kustomizationRefs")
	}

	return summary, truncated
}
