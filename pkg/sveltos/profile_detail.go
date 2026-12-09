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
	lastAppliedAnnotationKey    = "kubectl.kubernetes.io/last-applied-configuration"
	selectedTargetFieldOverhead = len(`,"selectedTarget":`)
	maxSpecStringBytes          = 512
	maxSelectorValues           = 20
)

// BuildProfileDetail constructs the single-profile detail response with
// bounded-by-construction envelope sections, revision-bound cursor pagination
// over targets, a complete selectedTarget envelope independent of filters,
// inline-capped cleanup and removalPreviews, and an encoded-byte budget check.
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

	limit := in.Limit
	if limit <= 0 {
		limit = DefaultTargetsLimit
	} else if limit > MaxTargetsLimit {
		limit = MaxTargetsLimit
	}

	ctx := truncateDiagnostic(in.Context, MaxDiagnosticBytes)
	if in.Profile == nil {
		detail := ProfileDetail{
			Context: ctx,
			Targets: TargetPage{
				Items: []TargetDetail{},
				Limit: limit,
			},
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
			Targets: TargetPage{
				Items: []TargetDetail{},
				Limit: limit,
			},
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

	idx := NewEvidenceIndex(in.Summaries, in.Reports, in.Configurations, in.SveltosClusters, in.CAPIClusters)
	owned := idx.OwnedSummaries(in.Profile)
	ownedReports := idx.OwnedReports(in.Profile)
	d := readDeliveryIndexed(in.Profile, owned, ownedReports, in.SummariesRead, idx.Registrations, in.Redact)
	rollup, _, _ := BuildProfileDeliveryRollup(in.Profile, d, nil, in.SummariesRead)
	overview := buildProfileOverview(in.Profile, d, rollup, nil)
	if hasSecondaryReadGap(in.Profile, in.SummariesRead, coverage) {
		overview.Partial = true
	}

	var targeting []TargetExplanation
	targetingByKey := make(map[TargetKey]TargetExplanation)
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
			reg := idx.RegistrationForTarget(k)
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
			expl := ExplainTargeting(TargetingInput{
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
			})
			targeting = append(targeting, expl)
			targetingByKey[k] = expl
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
	planOptionsFor := func(ns string, report, summary *unstructured.Unstructured) ReadPlanOptions {
		if in.PlanOptionsForReport != nil && report != nil {
			opts := in.PlanOptionsForReport(report)
			if opts.Redact == nil {
				opts.Redact = planRedact
			}
			return opts
		}
		if in.ReportsFullRead.coversNamespace(ns) {
			return ReadPlanOptions{
				Detail: PlanDetailFull,
				Redact: planRedact,
			}
		}
		if in.ReportsExactChecked != nil && !in.ReportsExactChecked(ns) {
			return ReadPlanOptions{Detail: PlanDetailStructure, StructureReason: PlanStructureAccessCheckIncomplete}
		}
		if !profileResolved {
			return ReadPlanOptions{Detail: PlanDetailStructure, StructureReason: PlanStructureOwnerUnresolved}
		}
		if profileReadsSecret || ProfileReadsSecret(summary) {
			return ReadPlanOptions{
				Detail:               PlanDetailFull,
				WithholdSecretSource: true,
				Redact:               planRedact,
			}
		}
		// Without conclusive summary coverage in ns, an older ClusterSummary
		// may still carry a Secret-reading spec; fail closed to structure-only.
		if !in.SummariesRead.coversNamespace(ns) {
			return ReadPlanOptions{Detail: PlanDetailStructure, StructureReason: PlanStructureOwnerUnresolved}
		}
		return ReadPlanOptions{
			Detail: PlanDetailFull,
			Redact: planRedact,
		}
	}
	remainingDiffBudget := MaxPlanTotalDiffBytes
	var evidenceTruncated bool
	targetReport := func(key TargetKey, ref ClusterRef, summary *unstructured.Unstructured) *unstructured.Unstructured {
		return reportForTarget(in.Profile, ownedReports, key, ref, summary)
	}

	if in.IncludeEvidence {
		var selKey *TargetKey
		if in.SelectedTarget != nil {
			k := normalizeTargetKey(*in.SelectedTarget)
			selKey = &k
		}
		autoAll := selKey == nil && len(d.Targets) <= MaxAutoEvidenceTargets
		for i := range d.Targets {
			key := normalizeTargetKey(d.Targets[i].Detail.Ref.Key())
			if selKey != nil {
				if key != *selKey {
					continue
				}
			} else if !autoAll {
				continue
			}
			ref := d.Targets[i].Detail.Ref
			if dryRun {
				if rep := targetReport(key, ref, d.Targets[i].Summary); rep != nil {
					plan := ReadPlanWithOptions(in.Profile, rep, &ref, d.Targets[i].Summary, planOptionsFor(rep.GetNamespace(), rep, d.Targets[i].Summary))
					var trunc bool
					plan, remainingDiffBudget, trunc = boundPlan(plan, remainingDiffBudget, planRedact)
					if trunc {
						evidenceTruncated = true
					}
					d.Targets[i].Detail.Plan = &PlanEvidence{Plan: plan}
				} else if in.ReportsRead.coversNamespace(ref.Namespace) {
					plan := ReadPlanWithOptions(in.Profile, nil, &ref, d.Targets[i].Summary, planOptionsFor(ref.Namespace, nil, d.Targets[i].Summary))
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
				if cfg := idx.ConfigForTarget(key); cfg != nil {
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
					Plan:   ReadPlanWithOptions(in.Profile, rep, &ref, td.Summary, planOptionsFor(rep.GetNamespace(), rep, td.Summary)),
				})
			} else if in.ReportsRead.coversNamespace(ref.Namespace) {
				planItems = append(planItems, TargetPlan{
					Target: ref,
					Plan:   ReadPlanWithOptions(in.Profile, nil, &ref, td.Summary, planOptionsFor(ref.Namespace, nil, td.Summary)),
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

	// Separate active matched targets from dry-run removal previews.
	activeTargets := make([]TargetDetail, 0, len(d.Targets))
	removalPreviews := make([]TargetDetail, 0)
	for _, t := range d.Targets {
		if t.Detail.Unmatched {
			removalPreviews = append(removalPreviews, t.Detail)
		} else {
			activeTargets = append(activeTargets, t.Detail)
		}
	}

	filtered := make([]TargetDetail, 0, len(activeTargets))
	for _, t := range activeTargets {
		if (in.StateFilter == "" || t.State == in.StateFilter) &&
			(needle == "" || targetMatchesQuery(t.Ref, needle)) {
			filtered = append(filtered, t)
		}
	}

	profileUID := string(in.Profile.GetUID())
	filterHash := shortDigestHex(in.FilterHash, needle, string(in.StateFilter))
	orderParts := make([]string, len(filtered))
	for i, t := range filtered {
		orderParts[i] = TargetAPIKey(t.Ref) + ":" + t.Ref.UID
	}
	orderHash := shortDigestHex(orderParts...)

	start := 0
	pageReset := false
	if in.Cursor != "" {
		cur, sigOK, err := DecodeProfileDetailCursor(in.Cursor, in.CursorKey)
		if err != nil {
			return ProfileDetail{}, err
		}
		if !sigOK || cur.UID != profileUID || cur.FilterHash != filterHash ||
			cur.AuthDigest != in.AuthDigest || cur.OrderHash != orderHash ||
			cur.NextIndex > len(filtered) {
			pageReset = true
			start = 0
		} else {
			start = cur.NextIndex
		}
	}

	targetsTotal := len(filtered)
	regular := filtered[start:min(start+limit, targetsTotal)]

	// Resolve cleanup cursor (inline capped at MaxInlineCleanupRecords).
	cleanupStart := 0
	cleanupOrderParts := make([]string, len(d.Cleanup))
	for i, c := range d.Cleanup {
		cleanupOrderParts[i] = TargetAPIKey(c.Ref) + ":" + c.SummaryRef.UID
	}
	cleanupOrderHash := shortDigestHex(cleanupOrderParts...)
	if in.CleanupCursor != "" {
		cur, sigOK, err := DecodeProfileDetailCursor(in.CleanupCursor, in.CursorKey)
		if err != nil {
			return ProfileDetail{}, err
		}
		if sigOK && cur.UID == profileUID && cur.AuthDigest == in.AuthDigest &&
			cur.OrderHash == cleanupOrderHash && cur.NextIndex <= len(d.Cleanup) {
			cleanupStart = cur.NextIndex
		}
	}
	cleanupWindow := d.Cleanup[cleanupStart:min(cleanupStart+MaxInlineCleanupRecords, len(d.Cleanup))]

	removalWindow := removalPreviews
	removalTruncated := false
	if len(removalWindow) > MaxInlineCleanupRecords {
		removalWindow = removalWindow[:MaxInlineCleanupRecords]
		removalTruncated = true
	}

	// Build complete selectedTarget envelope whenever SelectedTarget is set,
	// independent of list filters or paging.
	var selectedTarget *SelectedTarget
	if in.SelectedTarget != nil {
		pk := normalizeTargetKey(*in.SelectedTarget)
		ref := ClusterRef{
			Group:     pk.Group,
			Kind:      pk.Kind,
			Namespace: pk.Namespace,
			Name:      pk.Name,
		}
		if reg := idx.RegistrationForTarget(pk); reg != nil && reg.GetUID() != "" {
			ref.UID = string(reg.GetUID())
		}
		var explPtr *TargetExplanation
		if expl, ok := targetingByKey[pk]; ok {
			e := expl
			explPtr = &e
		}
		if tIdx := slices.IndexFunc(activeTargets, func(t TargetDetail) bool { return normalizeTargetKey(t.Ref.Key()) == pk }); tIdx >= 0 {
			tCopy := activeTargets[tIdx]
			if tCopy.Ref.UID != "" {
				ref.UID = tCopy.Ref.UID
			}
			selectedTarget = &SelectedTarget{
				Ref:        ref,
				Membership: MembershipActive,
				Target:     &tCopy,
				Targeting:  explPtr,
			}
		} else if rpIdx := slices.IndexFunc(removalPreviews, func(t TargetDetail) bool { return normalizeTargetKey(t.Ref.Key()) == pk }); rpIdx >= 0 {
			rpCopy := removalPreviews[rpIdx]
			if rpCopy.Ref.UID != "" {
				ref.UID = rpCopy.Ref.UID
			}
			selectedTarget = &SelectedTarget{
				Ref:            ref,
				Membership:     MembershipRemovalPreview,
				RemovalPreview: &rpCopy,
				Targeting:      explPtr,
			}
		} else if cIdx := slices.IndexFunc(d.Cleanup, func(c CleanupRecord) bool { return normalizeTargetKey(c.Ref.Key()) == pk }); cIdx >= 0 {
			cCopy := d.Cleanup[cIdx]
			if cCopy.Ref.UID != "" {
				ref.UID = cCopy.Ref.UID
			}
			selectedTarget = &SelectedTarget{
				Ref:        ref,
				Membership: MembershipCleanup,
				Cleanup:    &cCopy,
				Targeting:  explPtr,
			}
		} else if !d.TargetsNotEvaluated && summaryCoversCandidateNamespace(in.Profile, pk.Namespace, in.SummariesRead) {
			selectedTarget = &SelectedTarget{
				Ref:        ref,
				Membership: MembershipNotTargeted,
				Targeting:  explPtr,
			}
		} else {
			overview.Partial = true
			var selCov map[string]*resourceapi.Coverage
			if cov := coverage["clustersummaries"]; cov != nil {
				selCov = map[string]*resourceapi.Coverage{"clustersummaries": cov}
			}
			selectedTarget = &SelectedTarget{
				Ref:        ref,
				Membership: MembershipUnverified,
				Targeting:  explPtr,
				Coverage:   selCov,
			}
		}
	}

	detail := ProfileDetail{
		Context:                    ctx,
		ProfileOverview:            overview,
		StateCounts:                d.Counts,
		HasClusterPausedTarget:     d.HasClusterPausedTarget,
		HasNonRetriableFailure:     d.HasNonRetriableFailure,
		Annotations:                annotations,
		OwnerReferences:            ownerRefs,
		Relationships:              in.Relationships,
		SpecSummary:                specSummary,
		EnvelopeTruncated:          envelopeTruncated,
		Targets: TargetPage{
			Items:     []TargetDetail{},
			Total:     targetsTotal,
			Limit:     limit,
			PageReset: pageReset,
		},
		SelectedTarget:             selectedTarget,
		Cleanup:                    []CleanupRecord{},
		CleanupTotal:               len(d.Cleanup),
		RemovalPreviewsTotal:       len(removalPreviews),
		RemovalPreviewsTruncated:   removalTruncated,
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

	nextCursorFn := func(nextIdx int) string {
		return EncodeProfileDetailCursor(ProfileDetailCursor{
			UID:        profileUID,
			FilterHash: filterHash,
			AuthDigest: in.AuthDigest,
			OrderHash:  orderHash,
			NextIndex:  nextIdx,
		}, in.CursorKey)
	}
	cleanupCursorFn := func(nextIdx int) string {
		return EncodeProfileDetailCursor(ProfileDetailCursor{
			UID:        profileUID,
			AuthDigest: in.AuthDigest,
			OrderHash:  cleanupOrderHash,
			NextIndex:  nextIdx,
		}, in.CursorKey)
	}

	packProfileDetail(
		&detail,
		regular,
		start,
		targetsTotal,
		nextCursorFn,
		cleanupWindow,
		cleanupStart,
		len(d.Cleanup),
		cleanupCursorFn,
		removalWindow,
		selectedTarget,
		budget,
	)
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

func boundSelectedTarget(st SelectedTarget, maxBytes int) SelectedTarget {
	if jsonLen(st) <= maxBytes {
		return st
	}
	out := st
	if out.Target != nil {
		t := boundTargetDetail(*out.Target, max(0, maxBytes-selectedTargetFieldOverhead))
		out.Target = &t
	}
	if out.RemovalPreview != nil {
		rp := boundTargetDetail(*out.RemovalPreview, max(0, maxBytes-selectedTargetFieldOverhead))
		out.RemovalPreview = &rp
	}
	if out.Cleanup != nil {
		c := boundCleanupRecord(*out.Cleanup, max(0, maxBytes-selectedTargetFieldOverhead))
		out.Cleanup = &c
	}
	if jsonLen(out) <= maxBytes {
		return out
	}
	if out.Targeting != nil {
		t := *out.Targeting
		if len(t.Checks) > 0 {
			if t.ChecksTotal == 0 {
				t.ChecksTotal = len(t.Checks)
			}
			t.Checks = []TargetingCheck{}
			t.ChecksTruncated = true
		}
		t.Delivery = nil
		t.Reason = truncateDiagnostic(firstReasonLine(t.Reason), 256)
		out.Targeting = &t
	}
	return out
}

func packProfileDetail(
	detail *ProfileDetail,
	regular []TargetDetail,
	start, targetsTotal int,
	nextCursorFn func(int) string,
	cleanupWindow []CleanupRecord,
	cleanupStart, cleanupTotal int,
	cleanupCursorFn func(int) string,
	removalWindow []TargetDetail,
	selectedTarget *SelectedTarget,
	budget int,
) {
	minFirstRow := 0
	if len(regular) > 0 {
		minFirstRow = jsonLen(boundTargetDetail(regular[0], 0))
	}
	minSelRow := 0
	if selectedTarget != nil {
		minSelRow = selectedTargetFieldOverhead + jsonLen(boundSelectedTarget(*selectedTarget, 0))
	}
	minRequired := minFirstRow + minSelRow

	sampleNextCursor := nextCursorFn(targetsTotal)
	sampleCleanupCursor := cleanupCursorFn(cleanupTotal)
	used := probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)

	if used+minRequired > budget && len(detail.PlanOverview) > 0 {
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
		used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
		if used+minRequired > budget {
			for i := range detail.PlanOverview {
				if len(detail.PlanOverview[i].Entries) > 0 {
					detail.PlanOverview[i].Entries = nil
					detail.PlanOverview[i].Truncated = true
					detail.EvidenceTruncated = true
				}
			}
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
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
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
		}
		if used+minRequired > budget {
			for len(detail.PlanOverview) > 0 && used+minRequired > budget {
				detail.PlanOverview = detail.PlanOverview[:len(detail.PlanOverview)-1]
				detail.PlanOverviewOmittedGroups++
				detail.EvidenceTruncated = true
				used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
			}
		}
	}

	if used+minRequired > budget && len(detail.Targeting) > 0 {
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
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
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
				used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
			}
		}
		if used+minRequired > budget {
			for i := range detail.Targeting {
				detail.Targeting[i].Reason = truncateDiagnostic(firstReasonLine(detail.Targeting[i].Reason), 256)
				detail.Targeting[i].Delivery = nil
				detail.TargetingTruncated = true
			}
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
		}
		for len(detail.Targeting) > 0 && used+minRequired > budget {
			detail.Targeting = detail.Targeting[:len(detail.Targeting)-1]
			detail.TargetingTruncated = true
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
		}
	}

	if used+minRequired > budget && len(detail.ExplainCandidates) > 0 {
		for len(detail.ExplainCandidates) > 0 && used+minRequired > budget {
			detail.ExplainCandidates = detail.ExplainCandidates[:len(detail.ExplainCandidates)-1]
			detail.ExplainCandidatesTruncated = true
			used = probeEnvelopeSize(*detail, start, targetsTotal, cleanupTotal, sampleNextCursor, sampleCleanupCursor)
		}
	}

	// Reserve space for selectedTarget before packing target page rows so it is never squeezed out.
	selReserve := 0
	if selectedTarget != nil {
		full := selectedTargetFieldOverhead + jsonLen(*selectedTarget)
		if used+minFirstRow+full <= budget {
			selReserve = full
		} else {
			selReserve = minSelRow
		}
	}

	packedTargets := make([]TargetDetail, 0, len(regular))
	for _, t := range regular {
		delta := jsonLen(t)
		if len(packedTargets) > 0 {
			delta++
		}
		if used+delta+selReserve > budget {
			if len(packedTargets) == 0 {
				bounded := boundTargetDetail(t, max(0, budget-used-selReserve))
				packedTargets = append(packedTargets, bounded)
				used += jsonLen(bounded)
			}
			break
		}
		packedTargets = append(packedTargets, t)
		used += delta
	}
	detail.Targets.Items = packedTargets
	if next := start + len(packedTargets); next < targetsTotal {
		detail.Targets.HasMore = true
		detail.Targets.NextCursor = nextCursorFn(next)
	}

	if selectedTarget != nil {
		st := boundSelectedTarget(*selectedTarget, max(0, budget-used-selectedTargetFieldOverhead))
		detail.SelectedTarget = &st
		used += selectedTargetFieldOverhead + jsonLen(st)
	}

	packedCleanup := make([]CleanupRecord, 0, len(cleanupWindow))
	for _, c := range cleanupWindow {
		delta := jsonLen(c)
		if len(packedCleanup) > 0 {
			delta++
		}
		if used+delta > budget {
			detail.CleanupTruncated = true
			break
		}
		packedCleanup = append(packedCleanup, c)
		used += delta
	}
	detail.Cleanup = packedCleanup
	if nextCleanup := cleanupStart + len(packedCleanup); nextCleanup < cleanupTotal {
		detail.CleanupTruncated = true
		detail.CleanupCursor = cleanupCursorFn(nextCleanup)
	}

	if len(removalWindow) > 0 {
		packedRemovals := make([]TargetDetail, 0, len(removalWindow))
		for _, rp := range removalWindow {
			delta := jsonLen(rp)
			if len(packedRemovals) > 0 {
				delta++
			}
			if used+delta > budget {
				detail.RemovalPreviewsTruncated = true
				break
			}
			packedRemovals = append(packedRemovals, rp)
			used += delta
		}
		detail.RemovalPreviews = packedRemovals
		if len(packedRemovals) < detail.RemovalPreviewsTotal {
			detail.RemovalPreviewsTruncated = true
		}
	}
}

func probeEnvelopeSize(detail ProfileDetail, start, targetsTotal, cleanupTotal int, sampleNextCursor, sampleCleanupCursor string) int {
	detail.Targets.Items = []TargetDetail{}
	detail.Cleanup = []CleanupRecord{}
	detail.RemovalPreviews = nil
	detail.SelectedTarget = nil
	if start+1 < targetsTotal {
		detail.Targets.HasMore = true
		detail.Targets.NextCursor = sampleNextCursor
	}
	if cleanupTotal > 0 {
		detail.CleanupTruncated = true
		detail.CleanupCursor = sampleCleanupCursor
	}
	if detail.RemovalPreviewsTotal > 0 {
		detail.RemovalPreviewsTruncated = true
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
