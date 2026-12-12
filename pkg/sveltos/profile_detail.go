package sveltos

import (
	"cmp"
	"container/heap"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	lastAppliedAnnotationKey = "kubectl.kubernetes.io/last-applied-configuration"
	maxSpecStringBytes       = 512
	maxSelectorValues        = 20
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
	} else if budget < minByteBudget {
		budget = minByteBudget
	}

	limit := in.Limit
	if limit <= 0 {
		limit = DefaultTargetsLimit
	} else if limit > MaxTargetsLimit {
		limit = MaxTargetsLimit
	}

	ctx := truncateDiagnostic(in.Context, maxDiagnosticBytes)
	if in.Profile == nil {
		detail := ProfileDetail{
			Context: ctx,
			Targets: Page[TargetDetail]{
				Items: []TargetDetail{},
			},
			Cleanup:         newPage([]TargetSummary{}),
			RemovalPreviews: newPage([]TargetDetail{}),
			Coverage:        coverage,
		}
		detail.Partial = hasSecondaryReadGap(nil, in.SummariesRead, coverage)
		return finalizeProfileDetail(detail, budget)
	}

	if in.ExplainCandidatesOnly {
		needle := strings.ToLower(strings.TrimSpace(in.Query))
		candidates, total, _ := selectExplainCandidates(in.Profile, in.SveltosClusters, in.CAPIClusters, combineNamespaceFilters(in.TargetNamespaceAllowed, in.DisplayNamespaceAllowed), needle, limit)
		pauseState, reconciliationLabel := profilePauseState(in.Profile)
		paused := isPaused(in.Profile)
		detail := ProfileDetail{
			Context: ctx,
			ProfileSummary: ProfileSummary{
				Kind:                   in.Profile.GetKind(),
				Namespace:              in.Profile.GetNamespace(),
				Name:                   in.Profile.GetName(),
				UID:                    string(in.Profile.GetUID()),
				SyncMode:               nestedString(in.Profile.Object, "spec", "syncMode"),
				Paused:                 paused,
				PauseAnnotationPresent: PauseAnnotationPresent(in.Profile),
				PauseState:             pauseState,
				ReconciliationLabel:    reconciliationLabel,
				TargetsNotEvaluated:    paused && !hasNonNilField(in.Profile.Object, "status", "matchingClusters"),
				Partial:                hasSecondaryReadGap(nil, ScopeRead{}, coverage),
			},
			ExplainCandidates: Page[Ref]{Items: nonNilSlice(candidates), Total: total},

			Coverage: coverage,
		}
		for len(detail.ExplainCandidates.Items) > 0 && jsonLen(detail)+1 > budget {
			detail.ExplainCandidates.Items = detail.ExplainCandidates.Items[:len(detail.ExplainCandidates.Items)/2]

			detail.Partial = true
		}
		return finalizeProfileDetail(detail, budget)
	}

	idx := newEvidenceIndex(in.Summaries, in.Reports, in.Configurations, in.SveltosClusters, in.CAPIClusters)
	owned := idx.OwnedSummaries(in.Profile)
	ownedReports := idx.OwnedReports(in.Profile)
	membership := selectProfileMembership(in.Profile, owned, idx.Registrations, combineNamespaceFilters(in.TargetNamespaceAllowed, in.DisplayNamespaceAllowed))
	d := readDeliveryIndexed(
		in.Profile,
		owned,
		ownedReports,
		in.SummariesRead,
		idx.Registrations,
		in.TargetNamespaceAllowed,
		in.DisplayNamespaceAllowed,
		in.RolloutSveltosClustersRead,
		in.RolloutCAPIClustersRead,
		in.Redact,
	)
	rollup, _, _ := buildProfileDeliveryRollup(
		in.Profile,
		d,
		nil,
		in.SummariesRead,
		in.TargetNamespaceAllowed,
		in.RolloutSveltosClustersRead,
		in.RolloutCAPIClustersRead,
	)
	overview := buildProfileOverview(in.Profile, d, rollup, nil)
	if hasSecondaryReadGap(in.Profile, in.SummariesRead, coverage) {
		overview.Partial = true
	}

	// When SelectedTarget is in a caller-visible namespace outside the requested
	// display filter, resolve it independently so it never widens ordinary rows,
	// counts, planOverview, or cursor order.
	var selExtraDelivery *Delivery
	var selKey *TargetKey
	if in.SelectedTarget != nil {
		k := normalizeTargetKey(*in.SelectedTarget)
		selKey = &k
		if in.DisplayNamespaceAllowed != nil && !in.DisplayNamespaceAllowed(k.Namespace) &&
			(in.TargetNamespaceAllowed == nil || in.TargetNamespaceAllowed(k.Namespace)) {
			sd := readDeliveryIndexed(
				in.Profile,
				owned,
				ownedReports,
				in.SummariesRead,
				idx.Registrations,
				in.TargetNamespaceAllowed,
				func(ns string) bool { return ns == k.Namespace },
				in.RolloutSveltosClustersRead,
				in.RolloutCAPIClustersRead,
				in.Redact,
			)
			selExtraDelivery = &sd
		}
	}

	var targeting []TargetExplanation
	targetingByKey := make(map[TargetKey]TargetExplanation)
	if len(in.ExplainTargets) > 0 {
		targetByKey := make(map[TargetKey]TargetDelivery, len(d.Targets))
		for _, td := range d.Targets {
			targetByKey[normalizeTargetKey(td.Detail.Ref.Key())] = td
		}
		if selExtraDelivery != nil {
			for _, td := range selExtraDelivery.Targets {
				if normalizeTargetKey(td.Detail.Ref.Key()) == *selKey {
					targetByKey[*selKey] = td
				}
			}
		}
		// Reuse membership's preferred summary selection for non-active targets
		// (cleanup / removal previews) so explanations follow the same selection rule.
		summaryByKey := make(map[TargetKey]*unstructured.Unstructured, len(membership.Cleanup)+len(membership.RemovalPreviews))
		for _, rp := range membership.RemovalPreviews {
			summaryByKey[rp.Key] = rp.Summary
		}
		for _, cm := range membership.Cleanup {
			if existing, exists := summaryByKey[cm.Key]; !exists || compareSummaryPreference(cm.Summary, existing) < 0 {
				summaryByKey[cm.Key] = cm.Summary
			}
		}
		if selExtraDelivery != nil {
			selMem := selectProfileMembership(in.Profile, owned, idx.Registrations, combineNamespaceFilters(in.TargetNamespaceAllowed, func(ns string) bool { return ns == selKey.Namespace }))
			for _, rp := range selMem.RemovalPreviews {
				if rp.Key == *selKey {
					summaryByKey[rp.Key] = rp.Summary
				}
			}
			for _, cm := range selMem.Cleanup {
				if cm.Key == *selKey {
					if existing, exists := summaryByKey[cm.Key]; !exists || compareSummaryPreference(cm.Summary, existing) < 0 {
						summaryByKey[cm.Key] = cm.Summary
					}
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
			if in.TargetNamespaceAllowed != nil && !in.TargetNamespaceAllowed(k.Namespace) {
				continue
			}
			ref := Ref{
				Group:     k.Group,
				Kind:      k.Kind,
				Namespace: k.Namespace,
				Name:      k.Name,
			}
			var deliverySummary *TargetSummary
			var summaryObj *unstructured.Unstructured
			var reg *unstructured.Unstructured
			if td, ok := targetByKey[k]; ok {
				ts := td.Detail.TargetSummary
				deliverySummary = &ts
				summaryObj = td.Summary
				if td.Detail.Ref.UID != "" {
					ref.UID = td.Detail.Ref.UID
				}
				resolved := resolveRegistration(ref, idx.Registrations)
				reg = resolved.Object
				if ref.UID == "" {
					ref.UID = resolved.UID
				}
			} else {
				summaryObj = summaryByKey[k]
				resolved := resolveRegistration(ref, idx.Registrations)
				reg = resolved.Object
				ref.UID = resolved.UID
			}
			expl := explainTargeting(targetingInput{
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

	var explainCandidates []Ref
	var explainCandidatesTotal int

	if in.IncludeExplainCandidates {
		explainCandidates, explainCandidatesTotal, _ = selectExplainCandidates(
			in.Profile,
			in.SveltosClusters,
			in.CAPIClusters,
			in.TargetNamespaceAllowed,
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
	remainingDiffBudget := maxPlanTotalDiffBytes
	var evidenceTruncated bool
	targetReport := func(key TargetKey, ref Ref, summary *unstructured.Unstructured) *unstructured.Unstructured {
		return reportForTarget(in.Profile, ownedReports, key, ref, summary)
	}

	attachEvidence := func(td *TargetDelivery) {
		ref := td.Detail.Ref
		key := normalizeTargetKey(ref.Key())
		if dryRun {
			if rep := targetReport(key, ref, td.Summary); rep != nil {
				plan := ReadPlanWithOptions(in.Profile, rep, &ref, td.Summary, planOptionsFor(rep.GetNamespace(), rep, td.Summary))
				var trunc bool
				plan, remainingDiffBudget, trunc = boundPlan(plan, remainingDiffBudget, planRedact)
				if trunc {
					evidenceTruncated = true
				}
				td.Detail.Plan = &plan
			} else if in.ReportsRead.coversNamespace(ref.Namespace) {
				plan := ReadPlanWithOptions(in.Profile, nil, &ref, td.Summary, planOptionsFor(ref.Namespace, nil, td.Summary))
				td.Detail.Plan = &plan
			} else {
				td.Detail.Plan = &Plan{
					State:           PlanStateUnavailable,
					UnavailableCode: in.ReportsRead.gapCodeFor(ref.Namespace, coverage["clusterreports"]),
					Unavailable:     fmt.Sprintf("Radar couldn't verify ClusterReports in %s.", ref.Namespace),
				}
			}
			return
		}
		if cfg := idx.ConfigForTarget(key); cfg != nil {
			grp, appliedState := resolveAppliedForProfile(cfg, in.Profile)
			var liveReg *unstructured.Unstructured
			if !td.Detail.StaleRegistration {
				liveReg = resolveRegistration(ref, idx.Registrations).Object
			}
			appliedHistorical := grp != nil && appliedGroupPredatesRegistration(liveReg, cfg, td.Summary, *grp)
			ev, trunc := boundAppliedEvidence(grp, appliedState, maxAppliedResourcesPerTarget, maxAppliedChartsPerTarget, in.Redact)
			if trunc {
				evidenceTruncated = true
			}
			if ev != nil && (appliedHistorical || td.Detail.Historical || td.Detail.StaleRegistration) {
				ev.Historical = true
			}
			td.Detail.Applied = ev
			historical := td.Detail.Historical || appliedHistorical || td.Detail.StaleRegistration
			if appliedHistorical {
				td.Detail.Historical = true
				td.Detail.HelmTargets = nil
				td.Detail.LastApplied = ""
				if td.Detail.State == StateDelivered {
					td.Detail.State = StateUnknown
					td.Detail.Reason = "Recorded inventory predates the current cluster registration; awaiting reconciliation"
				}
			} else if !historical && grp != nil && td.Detail.LastApplied == "" {
				td.Detail.LastApplied = latestAppliedGroupTimestamp(*grp)
			}
			td.Detail.HealthEligibility = targetHealthEligibility(healthEligibilityInput{
				Profile:            in.Profile,
				ProfileDryRun:      dryRun,
				Summary:            td.Summary,
				SummariesCovered:   in.SummariesRead.coversNamespace(ref.Namespace),
				Cleaning:           td.Detail.Cleaning,
				Historical:         historical,
				DryRunRemoval:      td.Detail.Unmatched,
				AppliedState:       appliedState,
				HasRecordedMembers: grp != nil && (len(grp.Resources.Items) > 0 || len(grp.Charts.Items) > 0),
			})
		} else if in.ConfigurationsRead.coversNamespace(ref.Namespace) {
			td.Detail.Applied = &AppliedEvidence{
				AppliedState: AppliedStateNoConfiguration,
			}
		} else {
			td.Detail.Applied = &AppliedEvidence{
				AppliedState:    AppliedStateUnavailable,
				Unavailable:     fmt.Sprintf("Radar couldn't verify ClusterConfigurations in %s.", ref.Namespace),
				UnavailableCode: in.ConfigurationsRead.gapCodeFor(ref.Namespace, coverage["clusterconfigurations"]),
			}
			td.Detail.HealthEligibility = targetHealthEligibility(healthEligibilityInput{
				ProfileDryRun: dryRun,
				Summary:       td.Summary,
				Cleaning:      td.Detail.Cleaning,
				Historical:    td.Detail.Historical || td.Detail.StaleRegistration,
				DryRunRemoval: td.Detail.Unmatched,
				AppliedState:  AppliedStateUnavailable,
			})
		}
	}

	if in.IncludeEvidence {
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
			attachEvidence(&d.Targets[i])
		}
		if selExtraDelivery != nil && selKey != nil {
			for i := range selExtraDelivery.Targets {
				if normalizeTargetKey(selExtraDelivery.Targets[i].Detail.Ref.Key()) == *selKey {
					attachEvidence(&selExtraDelivery.Targets[i])
				}
			}
		}
	}

	var planOverview []PlanGroup
	var planUnavailableCount int
	if in.IncludePlanOverview && dryRun {
		planItems := make([]targetPlan, 0, len(d.Targets))
		for _, td := range d.Targets {
			if td.Detail.State == StateCleanup {
				continue
			}
			ref := td.Detail.Ref
			key := normalizeTargetKey(ref.Key())
			if rep := targetReport(key, ref, td.Summary); rep != nil {
				planItems = append(planItems, targetPlan{
					Target: ref,
					Plan:   ReadPlanWithOptions(in.Profile, rep, &ref, td.Summary, planOptionsFor(rep.GetNamespace(), rep, td.Summary)),
				})
			} else if in.ReportsRead.coversNamespace(ref.Namespace) {
				planItems = append(planItems, targetPlan{
					Target: ref,
					Plan:   ReadPlanWithOptions(in.Profile, nil, &ref, td.Summary, planOptionsFor(ref.Namespace, nil, td.Summary)),
				})
			} else {
				planUnavailableCount++
			}
		}
		var planTrunc bool
		planOverview, planTrunc = groupPlansByOutline(planItems)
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

	var ownerRefs []Ref
	if rawOwners := in.Profile.GetOwnerReferences(); len(rawOwners) > 0 {
		ownerRefs = make([]Ref, 0, len(rawOwners))
		for _, o := range rawOwners {
			var ctrl *bool
			if o.Controller != nil {
				v := *o.Controller
				ctrl = &v
			}
			ownerRefs = append(ownerRefs, Ref{
				Group: resourceid.GroupFromAPIVersion(o.APIVersion), APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name, UID: string(o.UID), Controller: ctrl,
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

	start := 0
	pageReset := false
	if in.Cursor != "" {
		cur, err := DecodePageCursor(in.Cursor, CursorRouteProfileTargets)
		if err != nil {
			return ProfileDetail{}, err
		}
		if cur.UID != profileUID {
			pageReset = true
		} else if cur.FilterHash == filterHash {
			start = seekAfterKey(filtered, cur.LastKey, targetDetailSeekKey)
		}
	}

	targetsTotal := len(filtered)
	regular := filtered[start:min(start+limit, targetsTotal)]

	cleanupWindow := d.Cleanup[:min(MaxInlineCleanupRecords, len(d.Cleanup))]

	removalLimit := in.RemovalPreviewsLimit
	if removalLimit <= 0 || removalLimit > MaxInlineCleanupRecords {
		removalLimit = MaxInlineCleanupRecords
	}
	removalStart := 0
	if in.RemovalPreviewsCursor != "" {
		cur, err := DecodePageCursor(in.RemovalPreviewsCursor, CursorRouteProfileRemovalPreviews)
		if err != nil {
			return ProfileDetail{}, err
		}
		if cur.UID == profileUID && cur.FilterHash == in.FilterHash {
			removalStart = seekAfterKey(removalPreviews, cur.LastKey, targetDetailSeekKey)
		}
	}
	removalWindow := removalPreviews[removalStart:min(removalStart+removalLimit, len(removalPreviews))]

	// Build complete selectedTarget envelope whenever SelectedTarget is set,
	// independent of list filters or paging. A target in a namespace outside
	// TargetNamespaceAllowed is indistinguishable from an unknown key.
	var selectedTarget *SelectedTarget
	if in.SelectedTarget != nil {
		pk := normalizeTargetKey(*in.SelectedTarget)
		ref := Ref{
			Group:     pk.Group,
			Kind:      pk.Kind,
			Namespace: pk.Namespace,
			Name:      pk.Name,
		}
		if in.TargetNamespaceAllowed != nil && !in.TargetNamespaceAllowed(pk.Namespace) {
			selectedTarget = &SelectedTarget{
				Ref:        ref,
				Membership: MembershipUnverified,
			}
		} else {
			var explPtr *TargetExplanation
			if expl, ok := targetingByKey[pk]; ok {
				e := expl
				explPtr = &e
			}
			selActiveTargets := activeTargets
			selRemovalPreviews := removalPreviews
			selCleanup := d.Cleanup
			if selExtraDelivery != nil {
				selActiveTargets = nil
				selRemovalPreviews = nil
				for _, t := range selExtraDelivery.Targets {
					if t.Detail.Unmatched {
						selRemovalPreviews = append(selRemovalPreviews, t.Detail)
					} else {
						selActiveTargets = append(selActiveTargets, t.Detail)
					}
				}
				selCleanup = selExtraDelivery.Cleanup
			}
			var concurrentCleanup *TargetSummary
			if cIdx := slices.IndexFunc(selCleanup, func(c TargetSummary) bool { return normalizeTargetKey(c.Ref.Key()) == pk }); cIdx >= 0 {
				cCopy := selCleanup[cIdx]
				concurrentCleanup = &cCopy
			}
			if tIdx := slices.IndexFunc(selActiveTargets, func(t TargetDetail) bool { return normalizeTargetKey(t.Ref.Key()) == pk }); tIdx >= 0 {
				tCopy := selActiveTargets[tIdx]
				resolved := resolveRegistration(tCopy.Ref, idx.Registrations)
				ref.UID = resolved.UID
				selectedTarget = &SelectedTarget{
					Ref:               ref,
					Membership:        MembershipActive,
					StaleRegistration: tCopy.StaleRegistration || resolved.UIDMismatch,
					Target:            &tCopy,
					Cleanup:           concurrentCleanup,
					Targeting:         explPtr,
				}
			} else if rpIdx := slices.IndexFunc(selRemovalPreviews, func(t TargetDetail) bool { return normalizeTargetKey(t.Ref.Key()) == pk }); rpIdx >= 0 {
				rpCopy := selRemovalPreviews[rpIdx]
				resolved := resolveRegistration(rpCopy.Ref, idx.Registrations)
				ref.UID = resolved.UID
				selectedTarget = &SelectedTarget{
					Ref:               ref,
					Membership:        MembershipRemovalPreview,
					StaleRegistration: resolved.UIDMismatch,
					RemovalPreview:    &rpCopy,
					Targeting:         explPtr,
				}
			} else if concurrentCleanup != nil {
				resolved := resolveRegistration(concurrentCleanup.Ref, idx.Registrations)
				ref.UID = resolved.UID
				selectedTarget = &SelectedTarget{
					Ref:               ref,
					Membership:        MembershipCleanup,
					StaleRegistration: resolved.UIDMismatch,
					Cleanup:           concurrentCleanup,
					Targeting:         explPtr,
				}
			} else if !d.TargetsNotEvaluated && summaryCoversCandidateNamespace(in.Profile, pk.Namespace, in.SummariesRead) {
				resolved := resolveRegistration(ref, idx.Registrations)
				ref.UID = resolved.UID
				selectedTarget = &SelectedTarget{
					Ref:        ref,
					Membership: MembershipNotTargeted,
					Targeting:  explPtr,
				}
			} else {
				overview.Partial = true
				resolved := resolveRegistration(ref, idx.Registrations)
				ref.UID = resolved.UID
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
	}

	detail := ProfileDetail{
		Context:                ctx,
		ProfileSummary:         overview,
		StateCounts:            d.StateCounts,
		HasClusterPausedTarget: d.HasClusterPausedTarget,
		HasNonRetriableFailure: d.HasNonRetriableFailure,
		Annotations:            annotations,
		OwnerReferences:        ownerRefs,
		Relationships:          in.Relationships,
		SpecSummary:            specSummary,
		EnvelopeTruncated:      envelopeTruncated,
		Targets: Page[TargetDetail]{
			Items: nonNilSlice(regular),
			Total: targetsTotal,

			Reset: pageReset,
		},
		SelectedTarget: selectedTarget,
		Cleanup:        Page[TargetSummary]{Items: nonNilSlice(cleanupWindow), Total: len(d.Cleanup)},

		RemovalPreviews: Page[TargetDetail]{Items: nonNilSlice(removalWindow), Total: len(removalPreviews)},

		PlanUnavailableCount: planUnavailableCount,

		Coverage: coverage,
	}

	detail.EvidenceTruncated = evidenceTruncated

	if in.IncludePlanOverview && dryRun {
		detail.PlanOverview = newPage(planOverview)
	}
	if targeting != nil {
		detail.Targeting = new(newPage(targeting))
	}
	if in.IncludeExplainCandidates {
		detail.ExplainCandidates = Page[Ref]{Items: nonNilSlice(explainCandidates), Total: explainCandidatesTotal}
	}

	nextCursorFn := func(lastKey string) string {
		return EncodePageCursor(PageCursor{
			Route:      CursorRouteProfileTargets,
			UID:        profileUID,
			FilterHash: filterHash,
			LastKey:    lastKey,
		})
	}
	removalCursorFn := func(lastKey string) string {
		return EncodePageCursor(PageCursor{
			Route:      CursorRouteProfileRemovalPreviews,
			UID:        profileUID,
			FilterHash: in.FilterHash,
			LastKey:    lastKey,
		})
	}

	if err := boundProfileDetail(
		&detail,
		start,
		targetsTotal,
		nextCursorFn,
		removalStart,
		len(removalPreviews),
		removalCursorFn,
		budget,
	); err != nil {
		return ProfileDetail{}, err
	}
	return detail, nil
}

func finalizeProfileDetail(detail ProfileDetail, budget int) (ProfileDetail, error) {
	wire, err := json.Marshal(detail)
	if err != nil {
		return ProfileDetail{}, err
	}
	if len(wire)+1 > budget {
		return ProfileDetail{}, ErrDetailTooLarge
	}
	return detail, nil
}

func boundOverviewEnvelope(overview *ProfileSummary, truncated *[]string) {
	overview.MaxUpdate = truncateDiagnostic(overview.MaxUpdate, maxSpecStringBytes)
	overview.Source.RepositoryURL = truncateDiagnostic(overview.Source.RepositoryURL, maxSpecStringBytes)
	overview.Source.ChartName = truncateDiagnostic(overview.Source.ChartName, maxSpecStringBytes)
	overview.Source.ChartVersion = truncateDiagnostic(overview.Source.ChartVersion, maxSpecStringBytes)
	overview.Source.Label = truncateDiagnostic(overview.Source.Label, maxDiagnosticBytes)

	if len(overview.Labels) > 0 {
		var cut bool
		overview.Labels, cut = capStringMap(overview.Labels, maxEnvelopeLabels, maxSpecStringBytes)
		if cut {
			*truncated = append(*truncated, "labels")
		}
	}
	if len(overview.DependsOn) > 0 {
		var cut bool
		overview.DependsOn, cut = capStringSlice(overview.DependsOn, maxSpecSummaryItems, maxSpecStringBytes)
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
	truncated := len(keys) > maxEnvelopeAnnotations
	if truncated {
		keys = keys[:maxEnvelopeAnnotations]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = clipDiagnostic(redact, rawAnn[k], maxDiagnosticBytes)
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

func targetMatchesQuery(ref Ref, lowerQuery string) bool {
	plain := strings.ToLower(ref.Namespace + "/" + ref.Name)
	return strings.Contains(plain, lowerQuery) || (ref.Kind == "Cluster" && strings.Contains("capi:"+plain, lowerQuery))
}

func compareClusterRefOrder(a, b Ref) int {
	return cmp.Or(
		cmp.Compare(a.Namespace, b.Namespace),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Kind, b.Kind),
	)
}

type clusterRefMaxHeap []Ref

func (h clusterRefMaxHeap) Len() int           { return len(h) }
func (h clusterRefMaxHeap) Less(i, j int) bool { return compareClusterRefOrder(h[i], h[j]) > 0 }
func (h clusterRefMaxHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *clusterRefMaxHeap) Push(x any)        { *h = append(*h, x.(Ref)) }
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
	targetAllowed func(ns string) bool,
	needle string,
	limit int,
) ([]Ref, int, bool) {
	recordedSet := make(map[TargetKey]bool)
	if profile != nil {
		for _, ref := range extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")) {
			if targetAllowed != nil && !targetAllowed(ref.Namespace) {
				continue
			}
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
			if targetAllowed != nil && !targetAllowed(obj.GetNamespace()) {
				continue
			}
			ref := Ref{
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
	return []Ref(top), total, total > len(top)
}

func targetDetailSeekKey(t TargetDetail) string {
	return fmt.Sprintf("%02d\x00%s\x00%s\x00%s", stateRank(t.State), t.Ref.Namespace, t.Ref.Name, t.Ref.Kind)
}

func boundProfileDetail(
	detail *ProfileDetail,
	start, targetsTotal int,
	nextCursorFn func(string) string,
	removalStart, removalTotal int,
	removalCursorFn func(string) string,
	budget int,
) error {
	updatePages := func() {
		if next := start + len(detail.Targets.Items); next < targetsTotal && len(detail.Targets.Items) > 0 {

			detail.Targets.NextCursor = nextCursorFn(targetDetailSeekKey(detail.Targets.Items[len(detail.Targets.Items)-1]))
		} else {

			detail.Targets.NextCursor = ""
		}
		if next := removalStart + len(detail.RemovalPreviews.Items); next < removalTotal && len(detail.RemovalPreviews.Items) > 0 {
			last := detail.RemovalPreviews.Items[len(detail.RemovalPreviews.Items)-1]
			detail.RemovalPreviews.NextCursor = removalCursorFn(targetDetailSeekKey(last))
		} else {
			detail.RemovalPreviews.NextCursor = ""
		}
	}
	updatePages()

	fits := func() (bool, error) {
		wire, err := json.Marshal(detail)
		if err != nil {
			return false, err
		}
		return len(wire)+1 <= budget, nil
	}
	if ok, err := fits(); err != nil || ok {
		return err
	}
	detail.Partial = true

	// Step 1: trim optional auxiliary sections before touching SelectedTarget or page progress.
	if len(detail.PlanOverview.Items) > 0 {
		for i := range detail.PlanOverview.Items {
			if len(detail.PlanOverview.Items[i].Entries.Items) > 0 {
				detail.PlanOverview.Items[i].Entries.Items = []PlanEntry{}
				detail.PlanOverview.Items[i].Truncated = true
				detail.EvidenceTruncated = true
			}
			if len(detail.PlanOverview.Items[i].Targets.Items) > 0 {
				if detail.PlanOverview.Items[i].Targets.Total == 0 {
					detail.PlanOverview.Items[i].Targets.Total = len(detail.PlanOverview.Items[i].Targets.Items)
				}
				detail.PlanOverview.Items[i].Targets.Items = []Ref{}
				detail.PlanOverview.Items[i].Truncated = true
				detail.EvidenceTruncated = true
			}
		}
		if ok, err := fits(); err != nil || ok {
			return err
		}
		for len(detail.PlanOverview.Items) > 0 {
			detail.PlanOverview.Items = detail.PlanOverview.Items[:len(detail.PlanOverview.Items)/2]
			detail.EvidenceTruncated = true
			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
	}

	if detail.Targeting != nil && len(detail.Targeting.Items) > 0 {
		detail.Targeting.Items = []TargetExplanation{}

	}
	if len(detail.ExplainCandidates.Items) > 0 {
		detail.ExplainCandidates.Items = []Ref{}

	}
	if ok, err := fits(); err != nil || ok {
		return err
	}
	for len(detail.Cleanup.Items) > 0 {
		detail.Cleanup.Items = detail.Cleanup.Items[:len(detail.Cleanup.Items)/2]

		if ok, err := fits(); err != nil || ok {
			return err
		}
	}

	// Step 2: shrink paged slices down to 1 row so cursors always advance.
	for len(detail.Targets.Items) > 1 {
		detail.Targets.Items = detail.Targets.Items[:len(detail.Targets.Items)/2]
		updatePages()
		if ok, err := fits(); err != nil || ok {
			return err
		}
	}
	for len(detail.RemovalPreviews.Items) > 1 {
		detail.RemovalPreviews.Items = detail.RemovalPreviews.Items[:len(detail.RemovalPreviews.Items)/2]
		updatePages()
		if ok, err := fits(); err != nil || ok {
			return err
		}
	}

	// Step 3: compact inline evidence on remaining page rows before SelectedTarget.
	for i := range detail.Targets.Items {
		compacted, evTrim := compactTargetDetail(detail.Targets.Items[i])
		detail.Targets.Items[i] = compacted
		detail.EvidenceTruncated = detail.EvidenceTruncated || evTrim
	}
	for i := range detail.RemovalPreviews.Items {
		compacted, evTrim := compactTargetDetail(detail.RemovalPreviews.Items[i])
		detail.RemovalPreviews.Items[i] = compacted
		detail.EvidenceTruncated = detail.EvidenceTruncated || evTrim
	}
	if ok, err := fits(); err != nil || ok {
		return err
	}

	// Step 4: compact SelectedTarget last while keeping its identity, membership, and verdict.
	if detail.SelectedTarget != nil {
		st := *detail.SelectedTarget
		if st.Target != nil {
			t, evTrim := compactTargetDetail(*st.Target)
			st.Target = &t
			detail.EvidenceTruncated = detail.EvidenceTruncated || evTrim
		}
		if st.RemovalPreview != nil {
			rp, evTrim := compactTargetDetail(*st.RemovalPreview)
			st.RemovalPreview = &rp
			detail.EvidenceTruncated = detail.EvidenceTruncated || evTrim
		}
		if st.Cleanup != nil {
			c := *st.Cleanup
			c.Reason = truncateDiagnostic(firstReasonLine(c.Reason), 256)
			st.Cleanup = &c
		}
		if st.Targeting != nil {
			t := *st.Targeting
			if len(t.Checks.Items) > 0 {
				t.Checks.Items = []TargetingCheck{}

			}
			t.Delivery = nil
			t.Reason = truncateDiagnostic(firstReasonLine(t.Reason), 256)
			st.Targeting = &t
		}
		detail.SelectedTarget = &st
		if ok, err := fits(); err != nil || ok {
			return err
		}
	}

	return ErrDetailTooLarge
}

func compactTargetDetail(t TargetDetail) (TargetDetail, bool) {
	evTrim := false
	out := t
	out.Truncated = true
	if out.Plan != nil {
		p := *out.Plan
		if len(p.Entries.Items) > 0 {
			p.Entries.Items = []PlanEntry{}
			p.Truncated = true
			evTrim = true
		}
		out.Plan = &p
	}
	if out.Applied != nil {
		a := *out.Applied
		if len(a.Resources.Items) > 0 || len(a.Charts.Items) > 0 {
			a.Resources.Items = []AppliedResource{}
			a.Charts.Items = []AppliedChart{}
			evTrim = true
		}
		out.Applied = &a
	}
	out.HelmReleases = nil
	out.Features = []FeatureDetail{}
	out.ProfileFailure, out.SummaryFailure, out.Dependencies = "", "", ""
	out.DependencyBlockers, out.HelmTargets = nil, nil
	out.SummarySuspension, out.ClusterPausedReason = "", ""
	out.Reason, out.ModeNote, out.LastApplied = "", nil, ""
	return out, evTrim
}

func jsonLen(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}

func collectSpecMaps[T any](items []any, parse func(map[string]any) (T, bool)) Page[T] {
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
		if len(out) < maxSpecSummaryItems {
			out = append(out, v)
		}
	}
	return Page[T]{Items: nonNilSlice(out), Total: total}
}

func extractSpecSummary(profile *unstructured.Unstructured, redact func(string) string) (SpecSummary, []string) {
	if profile == nil {
		return SpecSummary{}, nil
	}
	spec := nestedMap(profile.Object, "spec")
	summary := SpecSummary{
		SuspensionReason: clipDiagnostic(redact, nestedString(profile.Object, "status", "suspensionReason"), maxDiagnosticBytes),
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
				ls.MatchLabels.Total = len(raw)
				keys := slices.Sorted(maps.Keys(raw))
				for _, key := range keys[:min(len(keys), maxSpecSummaryItems)] {
					ls.MatchLabels.Items = append(ls.MatchLabels.Items, LabelMatch{Key: key, Value: truncateDiagnostic(raw[key], maxSpecStringBytes)})
				}
			}
		}
		exprCut := false
		ls.MatchExpressions = collectSpecMaps(nestedSlice(sel, "matchExpressions"), func(m map[string]any) (LabelSelectorRequirement, bool) {
			var vals Page[string]
			if rawVals := nestedStringSlice(m, "values"); len(rawVals) > 0 {
				var cut bool
				vals.Items, cut = capStringSlice(rawVals, maxSelectorValues, maxSpecStringBytes)
				vals.Total = len(rawVals)
				exprCut = exprCut || cut
			}
			return LabelSelectorRequirement{
				Key:      truncateDiagnostic(nestedString(m, "key"), maxSpecStringBytes),
				Operator: nestedString(m, "operator"),
				Values:   vals,
			}, true
		})
		if exprCut {
			truncated = append(truncated, "specSummary.clusterSelector.matchExpressions")
		}
		if len(ls.MatchLabels.Items) > 0 || len(ls.MatchExpressions.Items) > 0 {
			summary.ClusterSelector = &ls
		}
	}

	summary.ClusterRefs = collectSpecMaps(nestedSlice(spec, "clusterRefs"), clusterRefFromMap)

	if rawSetRefs := nestedStringSlice(spec, "setRefs"); len(rawSetRefs) > 0 {
		summary.SetRefs.Total = len(rawSetRefs)
		summary.SetRefs.Items, _ = capStringSlice(rawSetRefs, maxSpecSummaryItems, maxSpecStringBytes)
	}

	summary.HelmCharts = collectSpecMaps(nestedSlice(spec, "helmCharts"), func(m map[string]any) (HelmChartSummary, bool) {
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

	summary.PolicyRefs = collectSpecMaps(nestedSlice(spec, "policyRefs"), func(m map[string]any) (PolicyRefSummary, bool) {
		return PolicyRefSummary{
			Kind:           truncateDiagnostic(nestedString(m, "kind"), maxSpecStringBytes),
			Namespace:      truncateDiagnostic(nestedString(m, "namespace"), maxSpecStringBytes),
			Name:           truncateDiagnostic(nestedString(m, "name"), maxSpecStringBytes),
			DeploymentType: truncateDiagnostic(nestedString(m, "deploymentType"), maxSpecStringBytes),
		}, true
	})

	summary.KustomizationRefs = collectSpecMaps(nestedSlice(spec, "kustomizationRefs"), func(m map[string]any) (KustomizationRefSummary, bool) {
		return KustomizationRefSummary{
			Kind:      truncateDiagnostic(nestedString(m, "kind"), maxSpecStringBytes),
			Namespace: truncateDiagnostic(nestedString(m, "namespace"), maxSpecStringBytes),
			Name:      truncateDiagnostic(nestedString(m, "name"), maxSpecStringBytes),
			Path:      truncateDiagnostic(nestedString(m, "path"), maxSpecStringBytes),
		}, true
	})

	return summary, truncated
}
