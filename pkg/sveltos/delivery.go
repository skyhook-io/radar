package sveltos

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	helmReleaseNameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	helmReleaseNamespaceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// targetDelivery is the evaluated delivery state for one matched target cluster.
type targetDelivery struct {
	Detail                 TargetDetail
	Summary                *unstructured.Unstructured
	RegistrationUnverified bool
}

// delivery is the full single-profile delivery evaluation.
type delivery struct {
	SyncMode string

	Paused                 bool
	PauseAnnotationPresent bool
	PauseState             gitops.SveltosPauseState
	ReconciliationLabel    string
	TargetsNotEvaluated    bool
	Partial                bool

	StateCounts     map[TargetState]int
	RolloutHaltedBy []Ref

	Targets                []targetDelivery
	Cleanup                []TargetSummary
	HasClusterPausedTarget bool
	HasNonRetriableFailure bool
}

func indexSummaries(summaries []*unstructured.Unstructured) map[string][]*unstructured.Unstructured {
	byOwner := make(map[string][]*unstructured.Unstructured)
	for _, s := range summaries {
		if !isSummaryObject(s) {
			continue
		}
		for _, owner := range s.GetOwnerReferences() {
			uid := string(owner.UID)
			if uid == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup ||
				(owner.Kind != "ClusterProfile" && owner.Kind != "Profile") {
				continue
			}
			byOwner[uid] = append(byOwner[uid], s)
		}
	}
	return byOwner
}

func registrationReadActive(ref Ref, scRead, capiRead ScopeRead) bool {
	if ref.Kind == "Cluster" || ref.Group == CAPIGroup {
		return capiRead.Complete || capiRead.Covers != nil
	}
	return scRead.Complete || scRead.Covers != nil
}

func registrationScopeCovers(ref Ref, scRead, capiRead ScopeRead) bool {
	if ref.Kind == "Cluster" || ref.Group == CAPIGroup {
		if capiRead.Covers == nil && !capiRead.Complete {
			return true
		}
		return capiRead.coversNamespace(ref.Namespace)
	}
	if scRead.Covers == nil && !scRead.Complete {
		return true
	}
	return scRead.coversNamespace(ref.Namespace)
}

func combineNamespaceFilters(a, b func(ns string) bool) func(ns string) bool {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return func(ns string) bool {
		return a(ns) && b(ns)
	}
}

func readDeliveryIndexed(
	profile *unstructured.Unstructured,
	owned []*unstructured.Unstructured,
	ownedReports map[TargetKey]*unstructured.Unstructured,
	read ScopeRead,
	regs map[TargetKey]*unstructured.Unstructured,
	callerAllowed func(ns string) bool,
	displayAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
	redact func(string) string,
) (delivery, profileMembership) {
	profileSpec := nestedMap(profile.Object, "spec")
	syncMode := nestedString(profileSpec, "syncMode")
	dryRun := syncMode == "DryRun"
	dependsOn := nestedStringSlice(profileSpec, "dependsOn")

	pauseState, reconLabel, paused, pauseAnn := gitops.SveltosProfilePauseState(profile)
	targetsNotEvaluated := paused && !hasNonNilField(profile.Object, "status", "matchingClusters")

	displayScope := combineNamespaceFilters(callerAllowed, displayAllowed)
	membership := selectProfileMembership(profile, owned, regs, displayScope)
	partial := len(membership.Active) == 0 && displayScope != nil &&
		slices.ContainsFunc(extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")), func(ref Ref) bool {
			return !displayScope(ref.Namespace)
		})

	cleanup := make([]TargetSummary, 0, len(membership.Cleanup))
	for _, cm := range membership.Cleanup {
		cleanup = append(cleanup, evaluateCleanupRecord(profileSpec, dryRun, cm.Ref, cm.Summary, cm.ProfileFailure, cm.Unmatched, cm.Cleaning, redact))
	}

	slices.SortFunc(cleanup, func(a, b TargetSummary) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.SummaryRef.Name, b.SummaryRef.Name),
		)
	})

	stateCounts := make(map[TargetState]int)
	wave := parseRolloutWaveForScope(profile, callerAllowed)
	maxUpdate, _ := strconv.ParseUint(strings.TrimSuffix(nestedMaxUpdate(profile.Object), "%"), 10, 64)
	waveProvable := maxUpdate > 0 && len(wave.updating) > 0 && !wave.hiddenHolders && wave.allUpdatingNamespacesCovered(read)
	failedHolders := 0
	if waveProvable {
		summaryByKey := make(map[TargetKey]*unstructured.Unstructured, len(wave.updating))
		for _, summary := range owned {
			ref, ok := SummaryTarget(summary)
			if !ok || (callerAllowed != nil && !callerAllowed(ref.Namespace)) ||
				(profile.GetKind() == "Profile" && summary.GetNamespace() != profile.GetNamespace()) {
				continue
			}
			key := ref.Key()
			if current := summaryByKey[key]; wave.updatingSet[key] && (current == nil || compareSummaryPreference(summary, current) < 0) {
				summaryByKey[key] = summary
			}
		}

		// A paused holder releases its slot. A Down holder still occupies it.
		for _, ref := range wave.updating {
			summary := summaryByKey[ref.Key()]
			reg := resolveRegistration(ref, regs).Object
			historical := summaryPredatesRegistration(reg, summary)
			if !registrationScopeCovers(ref, rolloutSCRead, rolloutCAPIRead) || reg == nil ||
				rolloutTargetPaused(reg, summary) || (isSummaryProvisioned(summary) && !historical) {
				waveProvable = false
				break
			}
			if summary != nil && !historical && !isSummaryCleaning(summary) {
				features, _ := evaluateFeatures(profileSpec, summary, dryRun || SummarySyncMode(summary) == "DryRun", nil)
				if slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.Failing }) {
					failedHolders++
				}
			}
		}
	}

	hasEligibleWaiter := false
	rows := make([]targetDelivery, 0, len(membership.Active)+len(membership.RemovalPreviews))

	for _, m := range membership.Active {
		ref := m.Ref
		key := m.Key
		nsCovered := read.coversNamespace(ref.Namespace)
		if !nsCovered {
			partial = true
		}
		summary := m.Summary
		report := reportForTarget(profile, ownedReports, key, ref, summary)
		pf := m.ProfileFailure
		reg := m.Registration.Object
		regReadActive := registrationReadActive(ref, rolloutSCRead, rolloutCAPIRead)
		regCovered := registrationScopeCovers(ref, rolloutSCRead, rolloutCAPIRead)
		regUnavailable := !regCovered && reg == nil
		regAbsent := regReadActive && regCovered && reg == nil
		if regUnavailable || regAbsent {
			partial = true
		}
		summaryHistorical := regAbsent || summaryPredatesRegistration(reg, summary)
		if summaryHistorical {
			partial = true
		}
		position := wave.position(key, summary)
		if position == RolloutWaiting && !nsCovered {
			position = ""
		}
		td := evaluateTarget(profile, profileSpec, dependsOn, position, reg, dryRun, paused, false, summaryHistorical, regAbsent, regUnavailable, ref, summary, report, pf, read, redact)
		// A waiting target that failed earlier keeps its failed state.
		hasEligibleWaiter = hasEligibleWaiter || (position == RolloutWaiting && td.Detail.State != StateCleanup && targetRegistrationEligible(reg, summary))
		if td.Detail.State != StateCleanup {
			stateCounts[td.Detail.State]++
		}
		rows = append(rows, td)
	}
	for _, rp := range membership.RemovalPreviews {
		ref := rp.Ref
		key := rp.Key
		summary := rp.Summary
		report := reportForTarget(profile, ownedReports, key, ref, summary)
		specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
		td := evaluateTarget(profile, specCopy, dependsOn, "", nil, dryRun, paused, true, false, false, false, ref, summary, report, "", read, redact)
		rows = append(rows, td)
	}

	slices.SortFunc(rows, func(a, b targetDelivery) int {
		return cmp.Or(
			cmp.Compare(stateRank(a.Detail.State), stateRank(b.Detail.State)),
			cmp.Compare(a.Detail.Ref.Namespace, b.Detail.Ref.Namespace),
			cmp.Compare(a.Detail.Ref.Name, b.Detail.Ref.Name),
			cmp.Compare(a.Detail.Ref.Kind, b.Detail.Ref.Kind),
		)
	})

	var rolloutHaltedBy []Ref
	if waveProvable && hasEligibleWaiter && failedHolders == len(wave.updating) {
		rolloutHaltedBy = slices.Clone(wave.updating)
		slices.SortFunc(rolloutHaltedBy, compareClusterRefOrder)
		haltedReason := buildHaltedReason(rolloutHaltedBy, redact)
		for i := range rows {
			if rows[i].Detail.State == StateWaiting {
				rows[i].Detail.Reason = haltedReason
			}
		}
	}

	return delivery{
		SyncMode: syncMode,

		Paused:                 paused,
		PauseAnnotationPresent: pauseAnn,
		PauseState:             pauseState,
		ReconciliationLabel:    reconLabel,
		TargetsNotEvaluated:    targetsNotEvaluated,
		Partial:                partial,

		StateCounts:     stateCounts,
		RolloutHaltedBy: rolloutHaltedBy,

		Targets:                rows,
		Cleanup:                cleanup,
		HasClusterPausedTarget: membership.HasClusterPausedTarget,
		HasNonRetriableFailure: membership.HasNonRetriableFailure,
	}, membership
}

func HasRelatedDeliveryProfiles(summaries []*unstructured.Unstructured, reports ...*unstructured.Unstructured) bool {
	for _, summary := range summaries {
		if !isSummaryObject(summary) {
			continue
		}
		if meaningfulDependencies(nestedString(summary.Object, "status", "dependencies")) != "" {
			return true
		}
		for _, feature := range nestedSlice(summary.Object, "status", "featureSummaries") {
			if f, ok := feature.(map[string]any); ok && resourceConflictPattern.MatchString(nestedString(f, "failureMessage")) {
				return true
			}
		}
		for _, release := range readRawHelmReleases(summary) {
			if release.status == "Conflict" {
				return true
			}
		}
	}
	return slices.ContainsFunc(reports, func(report *unstructured.Unstructured) bool {
		return len(extractPlanConflicts(report, ReadPlanOptions{Detail: PlanDetailStructure})) > 0
	})
}

func enrichPlanConflictOwner(td *targetDelivery, profile *unstructured.Unstructured, profiles []*unstructured.Unstructured, idx *evidenceIndex, planOptionsFor func(string, *unstructured.Unstructured, *unstructured.Unstructured) ReadPlanOptions, redact func(string) string) {
	row := &td.Detail
	if len(profiles) == 0 || row.State != StateWouldConflict || !strings.HasSuffix(row.Reason, planConflictSuffix) {
		return
	}
	report := reportForTarget(profile, idx.ownedReports(profile), row.Ref.Key(), row.Ref, td.Summary)
	if report == nil {
		return
	}
	opts := ReadPlanOptions{Detail: PlanDetailFull, Redact: redact}
	if planOptionsFor != nil {
		opts = planOptionsFor(report.GetNamespace(), report, td.Summary)
	}
	var owner Ref
	for i, entry := range extractPlanConflicts(report, opts) {
		ref := resourceConflictOwner(entry.Note, report.GetNamespace())
		if ref.Name == "" || (i > 0 && ref != owner) {
			return
		}
		owner = ref
	}
	if owner.Name != "" {
		setConflictOwner(row, profiles, owner.Kind, owner.Namespace, owner.Name, "", redact)
	}
}

func enrichTargetReason(td *targetDelivery, profiles, summaries []*unstructured.Unstructured, idx *evidenceIndex, redact func(string) string) {
	row := &td.Detail
	if td.Summary == nil || row.Historical || strings.HasSuffix(row.Reason, planConflictSuffix) {
		return
	}
	switch row.State {
	case StateConflict, StateWouldConflict:
		for _, item := range nestedSlice(td.Summary.Object, "status", "featureSummaries") {
			f, ok := item.(map[string]any)
			if !ok {
				continue
			}
			owner := resourceConflictOwner(nestedString(f, "failureMessage"), td.Summary.GetNamespace())
			if owner.Name != "" && setConflictOwner(row, profiles, owner.Kind, owner.Namespace, owner.Name, "", redact) {
				return
			}
		}
		for _, release := range readRawHelmReleases(td.Summary) {
			incumbent := helmConflictSummary(td.Summary, release, summaries)
			kind, ns, name, uid, ok := SummaryOwner(incumbent)
			if ok && uid != "" && setConflictOwner(row, profiles, kind, ns, name, uid, redact) {
				return
			}
		}
	case StateBlocked:
		kind, ns, _, _, ok := SummaryOwner(td.Summary)
		if !ok {
			return
		}
		for _, profile := range profiles {
			if profile.GetKind() != kind || profile.GetNamespace() != ns || profile.GetUID() == "" ||
				!slices.Contains(row.DependencyBlockers, profile.GetName()) {
				continue
			}
			row.Reason = clipDiagnostic(redact, "Waiting for dependency "+profile.GetName()+" to deploy on this cluster", maxDiagnosticBytes)
			var current *unstructured.Unstructured
			for _, summary := range idx.ownedSummaries(profile) {
				target, ok := SummaryTarget(summary)
				if ok && target.Key() == row.Ref.Key() && summary.GetDeletionTimestamp() == nil &&
					(current == nil || compareSummaryPreference(summary, current) < 0) {
					current = summary
				}
			}
			if current == nil || summaryPredatesRegistration(resolveRegistration(row.Ref, idx.Registrations).Object, current) {
				continue
			}
			features, _ := evaluateFeatures(nestedMap(current.Object, "spec", "clusterProfileSpec"), current, SummarySyncMode(current) == "DryRun", nil)
			if slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.Failing }) || nestedString(current.Object, "status", "failureMessage") != "" {
				row.Reason = clipDiagnostic(redact, "Dependency "+profile.GetName()+" failed on this cluster", maxDiagnosticBytes)
				return
			}
		}
	}
}

func helmConflictSummary(claimant *unstructured.Unstructured, release rawHelmRelease, summaries []*unstructured.Unstructured) *unstructured.Unstructured {
	words := strings.Fields(release.conflictMessage)
	if release.status != "Conflict" || len(words) != 4 || words[0] != "ClusterSummary" || words[2] != "managing" || words[3] != "it" {
		return nil
	}
	target, ok := SummaryTarget(claimant)
	if !ok {
		return nil
	}
	for _, summary := range summaries {
		if summary == claimant || summary.GetName() != words[1] || summary.GetNamespace() != claimant.GetNamespace() ||
			summary.GetDeletionTimestamp() != nil {
			continue
		}
		candidate, ok := SummaryTarget(summary)
		if ok && candidate.Key() == target.Key() {
			return summary
		}
	}
	return nil
}

func setConflictOwner(row *TargetDetail, profiles []*unstructured.Unstructured, kind, ns, name, uid string, redact func(string) string) bool {
	for _, profile := range profiles {
		if profile.GetKind() == kind && profile.GetNamespace() == ns && profile.GetName() == name &&
			(uid == "" || string(profile.GetUID()) == uid) && clipDiagnostic(redact, name, maxDiagnosticBytes) == name {
			row.ConflictOwner = &Ref{Group: ConfigGroup, Kind: kind, Namespace: ns, Name: name}
			return true
		}
	}
	return false
}

func evaluateTarget(
	profile *unstructured.Unstructured,
	profileSpec map[string]any,
	dependsOn []string,
	position RolloutPosition,
	registration *unstructured.Unstructured,
	profileDryRun, profilePaused, dryRunRemoval, summaryHistorical, regAbsent, regUnavailable bool,
	ref Ref,
	summary *unstructured.Unstructured,
	report *unstructured.Unstructured,
	profileFailure string,
	read ScopeRead,
	redact func(string) string,
) targetDelivery {
	if summaryHistorical {
		var summaryRef *Ref
		if summary != nil {
			summaryRef = &Ref{
				Group: ConfigGroup, Kind: "ClusterSummary",
				Namespace: summary.GetNamespace(),
				Name:      summary.GetName(),
				UID:       string(summary.GetUID()),
			}
		}
		reason := "ClusterSummary predates the current cluster registration; awaiting reconciliation"
		if regAbsent {
			if summary != nil {
				reason = "Cluster registration no longer exists; last recorded delivery is historical"
			} else {
				reason = "Cluster registration no longer exists"
			}
		}
		if profileFailure != "" {
			reason = clipDiagnostic(redact, withoutConflictOwner(profileFailure), maxDiagnosticBytes)
		}
		state := StateUnknown
		if profileFailure != "" {
			state = StateFailed
		}
		return targetDelivery{
			Detail: TargetDetail{
				TargetDiagnostics: TargetDiagnostics{
					Features: []FeatureDetail{},
				},
				TargetSummary: TargetSummary{
					Ref:        ref,
					State:      state,
					Historical: true,
					Reason:     reason,
					SummaryRef: summaryRef,
				},
				ProfileFailure:                         clipDiagnostic(redact, withoutConflictOwner(profileFailure), maxDiagnosticBytes),
				ProfileFailureIsOptimisticLockConflict: isOptimisticLockConflict(profileFailure),
			},
			Summary: summary,
		}
	}
	summaryDryRun := SummarySyncMode(summary) == "DryRun"
	targetDryRun := profileDryRun || summaryDryRun

	effective, featureDetails := evaluateFeatures(profileSpec, summary, targetDryRun, redact)
	pendingIDs := pendingFeatureIDs(summary)
	// Release status badges reflect the summary snapshot's recorded syncMode,
	// while target classification uses the combined profile/summary dry-run state.
	helmDetails, conflicts := evaluateHelmReleases(summary, effective, summaryDryRun, redact)
	for i := range featureDetails {
		if featureDetails[i].FeatureID == "Helm" {
			for _, feature := range effective {
				if feature.FeatureID == "Helm" {
					featureDetails[i].FailureMessage = clipDiagnostic(redact, withoutHelmConflictOwners(withoutConflictOwner(feature.FailureMessage), conflicts), maxDiagnosticBytes)
					break
				}
			}
		}
	}
	var planConflicts []PlanEntry
	if profileDryRun && summaryDryRun && report != nil && !dryRunRemoval {
		planConflicts = extractPlanConflicts(report, ReadPlanOptions{Detail: PlanDetailStructure})
	}
	hasConflicts := len(conflicts) > 0 || len(planConflicts) > 0 || hasResourceConflict(effective)

	var absence TargetState
	if summary == nil {
		switch {
		case !read.coversNamespace(ref.Namespace):
			absence = StateUnknown
		case profilePaused:
			absence = StatePaused
		default:
			absence = StateNotStarted
		}
	}

	summaryFailure := ""
	if summary != nil {
		summaryFailure = nestedString(summary.Object, "status", "failureMessage")
	}
	cleaning := isSummaryCleaning(summary)

	summaryPaused := summary != nil && isPaused(summary)
	pausedPending := summaryPausedWithPendingWork(summary, pendingIDs, effective)

	failed := isTargetFailed(profileFailure, summaryFailure, effective, helmDetails, conflicts)
	state := classifyTargetState(failed, hasConflicts, targetDryRun, pausedPending, position, absence, cleaning, effective)

	// Sveltos takes no rollout slot for a paused target, whatever its last result was.
	rolloutPaused := false
	if position == RolloutWaiting && rolloutTargetPaused(registration, summary) {
		position = ""
		if state == StateWaiting {
			state, rolloutPaused = StatePaused, true
		}
	}

	var rawDeps string
	var summarySuspension, clusterPausedReason, summaryStopMatchingBehavior string
	var summaryModeNote *ModeNoteInfo
	var summaryRef *Ref
	if summary != nil {
		rawDeps = strings.TrimSpace(nestedString(summary.Object, "status", "dependencies"))
		summaryRef = &Ref{
			Group: ConfigGroup, Kind: "ClusterSummary",
			Namespace: summary.GetNamespace(),
			Name:      summary.GetName(),
			UID:       string(summary.GetUID()),
		}
		summarySuspension = nestedString(summary.Object, "status", "suspensionReason")
		if susp, ok := nestedBool(summary.Object, "status", "reconciliationSuspended"); ok && susp && summarySuspension == "Cluster is paused" {
			clusterPausedReason = summarySuspension
		}
		summaryModeNote = modeNote(SummarySyncMode(summary))
		summaryStopMatchingBehavior = truncateDiagnostic(nestedString(summary.Object, "spec", "clusterProfileSpec", "stopMatchingBehavior"), maxSpecStringBytes)
	}
	deps := meaningfulDependencies(rawDeps)
	// Use the summary's embedded dependsOn snapshot (what Sveltos checks) when
	// present so a staged profile edit does not attribute blocks to a newer list.
	evalDependsOn := summaryDependsOn(summary, dependsOn)
	blockers := dependencyBlockers(deps, evalDependsOn)

	reason := buildTargetReason(state, absence, summary != nil, dryRunRemoval, profileFailure, summaryFailure, summarySuspension, pendingIDs, effective, helmDetails, conflicts, planConflicts, redact)
	switch {
	case rolloutPaused:
		reason = "Cluster reconciliation is paused"
	case state == StateWaiting:
		reason = "Sveltos has not reached this cluster in the current rollout"
	case regUnavailable && summary != nil && !targetDryRun && state == StateDelivered && reason == "":
		reason = "Last recorded delivery; current cluster registration could not be verified"
	}

	var targetLastApplied string
	for _, ef := range effective {
		targetLastApplied = latestTimestamp(targetLastApplied, ef.LastAppliedTime)
	}

	hasDrift := false
	allDriftReconciled := true
	for _, fd := range featureDetails {
		if fd.Drift != nil {
			hasDrift = true
			if !fd.Drift.Reconciled {
				allDriftReconciled = false
			}
		}
	}
	driftReconciled := hasDrift && allDriftReconciled

	detail := TargetDetail{
		TargetDiagnostics: TargetDiagnostics{
			ModeNote:     summaryModeNote,
			Dependencies: clipDiagnostic(redact, deps, maxDiagnosticBytes),
			Features:     featureDetails,
			HelmReleases: helmDetails,

			PendingFeatures: pendingFeatures(summary, conflicts, redact),
		},
		TargetSummary: TargetSummary{
			StopMatchingBehavior: summaryStopMatchingBehavior,
			Ref:                  ref,
			State:                state,
			Cleaning:             cleaning,
			Unmatched:            dryRunRemoval,
			Reason:               reason,
			RolloutPosition:      position,
			HasDrift:             hasDrift,
			DriftReconciled:      driftReconciled,
			LastAppliedTime:      targetLastApplied,
			SummaryRef:           summaryRef,
			HelmTargets:          helmTargets(profile, summary),
		},
		SummaryPaused:     summaryPaused,
		SummarySuspension: clipDiagnostic(redact, summarySuspension, maxDiagnosticBytes),

		ClusterPausedReason: clipDiagnostic(redact, clusterPausedReason, maxDiagnosticBytes),

		ProfileFailure:                         clipDiagnostic(redact, withoutConflictOwner(profileFailure), maxDiagnosticBytes),
		ProfileFailureIsOptimisticLockConflict: isOptimisticLockConflict(profileFailure),
		SummaryFailure:                         clipDiagnostic(redact, withoutConflictOwner(summaryFailure), maxDiagnosticBytes),
		SummaryFailureIsOptimisticLockConflict: isOptimisticLockConflict(summaryFailure),

		DependencyBlockers: blockers,
	}

	td := targetDelivery{
		Detail:                 detail,
		Summary:                summary,
		RegistrationUnverified: regUnavailable,
	}
	return td
}

func evaluateCleanupRecord(
	profileSpec map[string]any,
	profileDryRun bool,
	ref Ref,
	summary *unstructured.Unstructured,
	profileFailure string,
	unmatched, cleaning bool,
	redact func(string) string,
) TargetSummary {
	summaryDryRun := SummarySyncMode(summary) == "DryRun"
	targetDryRun := profileDryRun || summaryDryRun

	effective, _ := evaluateFeatures(profileSpec, summary, targetDryRun, redact)
	helmDetails, conflicts := evaluateHelmReleases(summary, effective, summaryDryRun, redact)
	summaryFailure := nestedString(summary.Object, "status", "failureMessage")
	summarySuspension := nestedString(summary.Object, "status", "suspensionReason")
	rawDeps := strings.TrimSpace(nestedString(summary.Object, "status", "dependencies"))

	failed := isTargetFailed(profileFailure, summaryFailure, effective, helmDetails, conflicts)
	state := classifyTargetState(failed, len(conflicts) > 0 || hasResourceConflict(effective), targetDryRun, isPaused(summary), "", "", false, effective)
	switch state {
	case StateFailed, StateConflict, StateWouldConflict, StatePaused, StateBlocked:
	default:
		if meaningfulDependencies(rawDeps) != "" {
			state = StateBlocked
		} else if cleaning {
			state = StateCleanup
		}
	}
	var reason string
	if state == StatePaused {
		reason = clipDiagnostic(redact, cmp.Or(strings.TrimSpace(summarySuspension), "Reconciliation is paused"), maxDiagnosticBytes)
	} else if state == StateBlocked {
		reason = clipDiagnostic(redact, rawDeps, maxDiagnosticBytes)
	} else {
		reason = buildTargetReason(state, "", true, false, profileFailure, summaryFailure, "", nil, effective, helmDetails, conflicts, nil, redact)
	}

	return TargetSummary{
		Ref: ref,
		SummaryRef: &Ref{
			Group: ConfigGroup, Kind: "ClusterSummary",
			Namespace: summary.GetNamespace(),
			Name:      summary.GetName(),
			UID:       string(summary.GetUID()),
		},
		Unmatched:            unmatched,
		State:                StateCleanup,
		RecordedState:        state,
		Cleaning:             cleaning,
		StopMatchingBehavior: truncateDiagnostic(nestedString(summary.Object, "spec", "clusterProfileSpec", "stopMatchingBehavior"), maxSpecStringBytes),
		Reason:               reason,
	}
}

func hasResourceConflict(features []EffectiveFeature) bool {
	return slices.ContainsFunc(features, func(f EffectiveFeature) bool {
		return f.Failing && resourceConflictPattern.MatchString(f.FailureMessage)
	})
}

func isTargetFailed(profileFailure, summaryFailure string, features []EffectiveFeature, releases []HelmReleaseDetail, conflicts []rawHelmRelease) bool {
	hasConflict := len(conflicts) > 0 || hasResourceConflict(features)
	for _, message := range []string{profileFailure, summaryFailure} {
		if message != "" && !resourceConflictPattern.MatchString(message) && !(hasConflict && isOptimisticLockConflict(message)) {
			return true
		}
	}
	for _, r := range releases {
		if r.FailureMessage != "" {
			return true
		}
	}
	for _, f := range features {
		if !f.Failing {
			continue
		}
		if resourceConflictPattern.MatchString(f.FailureMessage) || f.FeatureID == "Helm" && helmConflictExplainsFailure(f.FailureMessage, conflicts) {
			continue
		}
		return true
	}
	return false
}

func summaryPausedWithPendingWork(summary *unstructured.Unstructured, pendingIDs []string, effective []EffectiveFeature) bool {
	if summary == nil || !isPaused(summary) {
		return false
	}
	if len(pendingIDs) > 0 || !hasReportedFeature(effective) {
		return true
	}
	return slices.ContainsFunc(effective, func(f EffectiveFeature) bool {
		return f.DisplayStatus == "Provisioning"
	})
}

func classifyTargetState(failed, hasConflicts, targetDryRun, pausedPending bool, position RolloutPosition, absence TargetState, cleaning bool, features []EffectiveFeature) TargetState {
	switch {
	case failed:
		return StateFailed
	case hasConflicts:
		if targetDryRun {
			return StateWouldConflict
		}
		return StateConflict
	case cleaning:
		return StateCleanup
	case position == RolloutWaiting:
		return StateWaiting
	case absence != "":
		return absence
	case pausedPending:
		return StatePaused
	case slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.DisplayStatus == "Blocked" }):
		return StateBlocked
	case slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.DisplayStatus == "Provisioning" }):
		return StateProvisioning
	case targetDryRun:
		return StateDryRun
	case len(features) > 0 && !slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.DisplayStatus != "Provisioned" }):
		return StateDelivered
	default:
		return StateUnknown
	}
}

func compareSummaryPreference(a, b *unstructured.Unstructured) int {
	// Prefer non-terminating summaries, then newest creationTimestamp, then name.
	termRank := func(u *unstructured.Unstructured) int {
		if u.GetDeletionTimestamp() != nil {
			return 1
		}
		return 0
	}
	if c := cmp.Compare(termRank(a), termRank(b)); c != 0 {
		return c
	}
	ta, aOK := parseTimestamp(formatObjectTimestamp(a, "creationTimestamp"))
	tb, bOK := parseTimestamp(formatObjectTimestamp(b, "creationTimestamp"))
	switch {
	case aOK && !bOK:
		return -1
	case !aOK && bOK:
		return 1
	case aOK && bOK && !ta.Equal(tb):
		if ta.After(tb) {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(a.GetName(), b.GetName()),
		cmp.Compare(a.GetNamespace(), b.GetNamespace()),
		cmp.Compare(string(a.GetUID()), string(b.GetUID())),
	)
}

func buildHaltedReason(holders []Ref, redact func(string) string) string {
	if len(holders) == 1 {
		return clipDiagnostic(redact, "Waiting for a rollout slot: the update on "+holders[0].Name+" is failing", maxDiagnosticBytes)
	}
	var b strings.Builder
	b.WriteString("Waiting for a rollout slot: updates on ")
	for i, c := range holders {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(c.Name)
		if b.Len() > maxDiagnosticBytes {
			break
		}
	}
	b.WriteString(" are failing")
	return clipDiagnostic(redact, b.String(), maxDiagnosticBytes)
}

func buildTargetReason(
	state, absence TargetState,
	hasSummary, dryRunRemoval bool,
	profileFailure, summaryFailure, summarySuspension string,
	pendingIDs []string,
	features []EffectiveFeature,
	releases []HelmReleaseDetail,
	conflicts []rawHelmRelease,
	planConflicts []PlanEntry,
	redact func(string) string,
) string {
	return clipDiagnostic(redact, rawTargetReason(state, absence, hasSummary, dryRunRemoval, profileFailure, summaryFailure, summarySuspension, pendingIDs, features, releases, conflicts, planConflicts), maxDiagnosticBytes)
}

func rawTargetReason(
	state, absence TargetState,
	hasSummary, dryRunRemoval bool,
	profileFailure, summaryFailure, summarySuspension string,
	pendingIDs []string,
	features []EffectiveFeature,
	releases []HelmReleaseDetail,
	conflicts []rawHelmRelease,
	planConflicts []PlanEntry,
) string {
	switch state {
	case StateFailed:
		// The most specific failure leads: Sveltos records its own bookkeeping
		// errors (e.g. update conflicts) on the profile and summary while the
		// actionable cause sits on the release or feature. Profile and summary
		// failures are still reported in their own fields.
		for _, r := range releases {
			if r.FailureMessage != "" {
				return fmt.Sprintf("%s/%s: %s", r.ReleaseNamespace, r.ReleaseName, r.FailureMessage)
			}
		}
		// Prefer a failing feature not already explained by a Helm conflict.
		for _, f := range features {
			if f.Failing && !resourceConflictPattern.MatchString(f.FailureMessage) && !(f.FeatureID == "Helm" && helmConflictExplainsFailure(f.FailureMessage, conflicts)) {
				return fmt.Sprintf("%s: %s", f.FeatureID, cmp.Or(withoutHelmConflictOwners(withoutConflictOwner(f.FailureMessage), conflicts), f.FailureReason, f.RawStatus))
			}
		}
		for _, f := range features {
			if f.Failing {
				return fmt.Sprintf("%s: %s", f.FeatureID, cmp.Or(withoutHelmConflictOwners(withoutConflictOwner(f.FailureMessage), conflicts), f.FailureReason, f.RawStatus))
			}
		}
		if summaryFailure != "" {
			return withoutConflictOwner(summaryFailure)
		}
		if profileFailure != "" {
			return withoutConflictOwner(profileFailure)
		}
	case StateConflict, StateWouldConflict:
		for _, f := range features {
			if f.Failing && resourceConflictPattern.MatchString(f.FailureMessage) {
				if _, tail, ok := strings.Cut(f.FailureMessage, "A conflict was detected while deploying resource "); ok {
					if resource, _, ok := strings.Cut(tail, ". The Sveltos profile"); ok {
						return resource + ": already managed by another profile"
					}
				}
			}
		}
		if len(conflicts) > 0 {
			c := conflicts[0]
			return fmt.Sprintf("%s/%s: %s", c.releaseNamespace, c.releaseName, "already managed by another profile")
		}
		if len(planConflicts) > 0 {
			return formatPlanConflictReason(planConflicts)
		}
		return "Resource already managed by another profile"
	case StateBlocked:
		return "Waiting for a dependency to deploy on this cluster"
	case StatePaused:
		if hasSummary {
			return formatPausedSummaryReason(summarySuspension, pendingIDs)
		}
	case StateDryRun:
		if dryRunRemoval {
			return "No longer matches selector; deployed resources would be removed if applied"
		}
	}
	if !hasSummary {
		switch absence {
		case StateNotStarted:
			return "No ClusterSummary yet"
		case StatePaused:
			return "Paused before Sveltos evaluated this cluster"
		default:
			return "Radar could not verify whether this namespace has a ClusterSummary"
		}
	}
	if state == StateUnknown {
		return "Delivery status not reported"
	}
	return ""
}

func formatPausedSummaryReason(suspensionReason string, pending []string) string {
	base := cmp.Or(strings.TrimSpace(suspensionReason), "Reconciliation is paused")
	if base == "Owning Profile/ClusterProfile is paused" {
		base = "Profile is paused"
	}
	if len(pending) == 0 {
		return base + ": delivery not yet applied"
	}
	ids := make([]string, 0, len(pending))
	for _, id := range pending {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return base + ": undeployed changes pending"
	}
	return fmt.Sprintf("%s: pending changes in %s", base, strings.Join(ids, ", "))
}

func extractProfileSource(profile *unstructured.Unstructured, redact func(string) string) ProfileSource {
	spec := nestedMap(profile.Object, "spec")
	if spec == nil {
		return ProfileSource{}
	}
	charts := nestedSlice(spec, "helmCharts")
	var src ProfileSource
	if len(charts) > 0 {
		if chart, ok := charts[0].(map[string]any); ok {
			repo := nestedString(chart, "repositoryURL")
			if strings.Contains(repo, "{{") {
				repo = "repository set per cluster"
			} else {
				repo = truncateDiagnostic(redactRepositoryURL(repo, redact), maxSpecStringBytes)
			}
			chartName := nestedString(chart, "chartName")
			if strings.Contains(chartName, "{{") {
				chartName = "chart set per cluster"
			}
			version := nestedString(chart, "chartVersion")
			if strings.Contains(version, "{{") {
				version = "version set per cluster"
			}
			src.RepositoryURL = repo
			src.ChartName = chartName
			src.ChartVersion = version
		}
	}

	var refCount int
	for _, field := range []string{"policyRefs", "kustomizationRefs"} {
		for _, item := range nestedSlice(spec, field) {
			if m, ok := item.(map[string]any); ok {
				kind := nestedString(m, "kind")
				if kind == "ConfigMap" || kind == "Secret" {
					refCount++
				}
			}
		}
	}
	src.Kinds, src.Count = profileSourceKinds(profile)
	switch {
	case src.RepositoryURL != "":
		src.Label = src.RepositoryURL
	case len(charts) == 0 && refCount > 0:
		src.Label = pluralize(refCount, "ConfigMap/Secret", "ConfigMaps/Secrets")
	}
	return src
}

// helmTargets returns the deduplicated literal Helm release identities eligible
// for release deep-links from summary.spec.clusterProfileSpec (falling back to
// profile.spec) and summary.status.helmReleaseSummaries. Templated or invalid
// release names/namespaces are excluded.
func helmTargets(profile, summary *unstructured.Unstructured) []HelmTarget {
	var charts []any
	if summary != nil && nestedMap(summary.Object, "spec", "clusterProfileSpec") != nil {
		charts = nestedSlice(summary.Object, "spec", "clusterProfileSpec", "helmCharts")
	} else if profile != nil {
		charts = nestedSlice(profile.Object, "spec", "helmCharts")
	}

	var releases []any
	if summary != nil {
		releases = nestedSlice(summary.Object, "status", "helmReleaseSummaries")
	}

	seen := make(map[string]bool)
	var out []HelmTarget
	add := func(items []any) {
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			ns := nestedString(m, "releaseNamespace")
			name := nestedString(m, "releaseName")
			if !helmReleaseNamespaceRe.MatchString(ns) || !helmReleaseNameRe.MatchString(name) {
				continue
			}
			key := ns + "/" + name
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, HelmTarget{
				ReleaseNamespace: ns,
				ReleaseName:      name,
			})
		}
	}
	add(charts)
	add(releases)
	return out
}

func targetStateLabel(state TargetState) string {
	switch state {
	case StateFailed:
		return "Failed"
	case StateConflict:
		return "In conflict"
	case StateWouldConflict:
		return "Would conflict"
	case StateBlocked:
		return "Blocked"
	case StateProvisioning:
		return "In progress"
	case StateWaiting:
		return "Waiting for rollout"
	case StateNotStarted:
		return "Not started"
	case StateUnknown:
		return "Unknown"
	case StatePaused:
		return "Paused"
	case StateDryRun:
		return "Dry run"
	case StateDelivered:
		return "Delivered"
	case StateCleanup:
		return "Cleaning up"
	default:
		return string(state)
	}
}
