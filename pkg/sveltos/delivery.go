package sveltos

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var (
	helmReleaseNameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	helmReleaseNamespaceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// TargetDelivery is the evaluated delivery state for one matched target cluster.
type TargetDelivery struct {
	Detail         TargetDetail
	Summary        *unstructured.Unstructured
	Absence        TargetState
	NeedsAttention bool
	Delivered      bool
}

// Delivery is the full single-profile delivery evaluation returned by ReadDeliveryWithOptions.
type Delivery struct {
	SyncMode               string
	ModeNote               string
	Paused                 bool
	PauseAnnotationPresent bool
	PauseState             PauseState
	ReconciliationLabel    string
	TargetsNotEvaluated    bool
	Partial                bool
	Worst                  TargetState
	BoardState             TargetState
	DeliveryLabel          string
	Counts                 DeliveryCounts
	RolloutHaltedBy        []ClusterRef
	DriftTargets           int
	HasDrift               bool
	LastApplied            string
	Targets                []TargetDelivery
	Cleanup                []CleanupRecord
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

// DeliveryOptions supplies optional secondary evidence for ReadDeliveryWithOptions.
type DeliveryOptions struct {
	// Registrations are SveltosCluster / CAPI Cluster objects used to establish
	// rollout-slot eligibility (ready and not paused) before classifying a
	// target as waiting.
	Registrations []*unstructured.Unstructured
	// Reports are ClusterReport objects used to classify dry-run targets with
	// Conflict entries as StateWouldConflict.
	Reports []*unstructured.Unstructured
	// TargetNamespaceAllowed, when non-nil, projects target membership through
	// the caller's target-namespace visibility before evaluation.
	TargetNamespaceAllowed func(ns string) bool
	// DisplayNamespaceAllowed, when non-nil, narrows displayed targets and counts
	// after caller-scoped rollout wave evaluation.
	DisplayNamespaceAllowed func(ns string) bool
	// RolloutSveltosClustersRead and RolloutCAPIClustersRead, when populated,
	// gate registration-identifying rollout reasons and halted-wave refs.
	RolloutSveltosClustersRead ScopeRead
	RolloutCAPIClustersRead    ScopeRead
}

// ReadDeliveryWithOptions evaluates delivery state, counts, worst/board state,
// labels, and independent cleanup records for a single ClusterProfile or
// Profile against the provided ClusterSummaries and uncapped ScopeRead
// predicate, using opts.Registrations to verify cluster readiness and pause
// state before classifying targets as waiting for a rollout slot.
//
// Only ClusterSummaries whose ownerReferences carry profile's exact UID (and
// match namespace for a namespaced Profile) are joined. When a matched target's
// namespace is not covered by read, an absent summary reports StateUnknown
// rather than StateNotStarted or StatePaused. Without Registrations, Radar
// does not classify targets as waiting because slot eligibility is unproven.
func ReadDeliveryWithOptions(profile *unstructured.Unstructured, summaries []*unstructured.Unstructured, read ScopeRead, opts DeliveryOptions) Delivery {
	if profile == nil {
		return Delivery{
			Targets: []TargetDelivery{},
			Cleanup: []CleanupRecord{},
		}
	}
	var ownedReports map[TargetKey]*unstructured.Unstructured
	if len(opts.Reports) > 0 {
		if uid := string(profile.GetUID()); uid != "" {
			ownedReports = indexReports(opts.Reports)[uid]
		}
	}
	return readDeliveryIndexed(
		profile,
		ownedSummaries(profile, summaries),
		ownedReports,
		read,
		indexRegistrations(opts.Registrations),
		opts.TargetNamespaceAllowed,
		opts.DisplayNamespaceAllowed,
		opts.RolloutSveltosClustersRead,
		opts.RolloutCAPIClustersRead,
		nil,
	)
}

func ownedSummaries(profile *unstructured.Unstructured, summaries []*unstructured.Unstructured) []*unstructured.Unstructured {
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	var owned []*unstructured.Unstructured
	for _, s := range summaries {
		if !isSummaryObject(s) {
			continue
		}
		for _, owner := range s.GetOwnerReferences() {
			if string(owner.UID) == uid &&
				resourceid.GroupFromAPIVersion(owner.APIVersion) == ConfigGroup &&
				(owner.Kind == "ClusterProfile" || owner.Kind == "Profile") {
				owned = append(owned, s)
				break
			}
		}
	}
	return owned
}

func registrationScopeCovers(ref ClusterRef, scRead, capiRead ScopeRead) bool {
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
) Delivery {
	profileSpec := nestedMap(profile.Object, "spec")
	syncMode := nestedString(profileSpec, "syncMode")
	dryRun := syncMode == "DryRun"
	dependsOn := nestedStringSlice(profileSpec, "dependsOn")

	pauseAnn := PauseAnnotationPresent(profile)
	paused := IsPaused(profile)
	pauseState, reconLabel := profilePauseState(profile)
	targetsNotEvaluated := paused && !hasNonNilField(profile.Object, "status", "matchingClusters")

	membership := SelectProfileMembership(profile, owned, regs, combineNamespaceFilters(callerAllowed, displayAllowed))

	cleanup := make([]CleanupRecord, 0, len(membership.Cleanup))
	for _, cm := range membership.Cleanup {
		cleanup = append(cleanup, evaluateCleanupRecord(profile, profileSpec, dryRun, cm.Ref, cm.Summary, cm.ProfileFailure, cm.Unmatched, cm.Cleaning, redact))
	}

	slices.SortFunc(cleanup, func(a, b CleanupRecord) int {
		return cmp.Or(
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.SummaryRef.Name, b.SummaryRef.Name),
		)
	})

	counts := DeliveryCounts{
		Total:   len(membership.Active) + len(membership.RemovalPreviews),
		Cleanup: len(cleanup),
	}
	wave := parseRolloutWaveForScope(profile, callerAllowed)
	waveSummariesCovered := !wave.grantUncertain && wave.allUpdatingNamespacesCovered(read)
	visibleUpdating := make([]ClusterRef, 0, len(wave.updating))
	for _, c := range wave.updating {
		if !registrationScopeCovers(c, rolloutSCRead, rolloutCAPIRead) {
			continue
		}
		visibleUpdating = append(visibleUpdating, c)
	}

	var callerSummaryByKey map[TargetKey]*unstructured.Unstructured
	if wave.waveFull && len(wave.updating) > 0 {
		callerSummaryByKey = make(map[TargetKey]*unstructured.Unstructured, len(wave.updating))
		for _, m := range membership.Active {
			if m.Summary != nil {
				callerSummaryByKey[normalizeTargetKey(m.Key)] = m.Summary
			}
		}
		if displayAllowed != nil {
			for _, m := range SelectProfileMembership(profile, owned, regs, callerAllowed).Active {
				nk := normalizeTargetKey(m.Key)
				if _, exists := callerSummaryByKey[nk]; !exists && m.Summary != nil {
					callerSummaryByKey[nk] = m.Summary
				}
			}
		}
	}

	// Upstream reviseUpdatingClusterList removes paused, unprovisioned holders
	// from updatingClusters when maxUpdate > 0 so they release their slot.
	releasingHolders := map[TargetKey]bool{}
	waveHoldersUnverified := false
	if wave.waveFull {
		for _, uRef := range wave.updating {
			nk := normalizeTargetKey(uRef.Key())
			uSum := callerSummaryByKey[nk]
			resolved := ResolveRegistration(uRef, regs)
			if uSum != nil && isSummaryProvisioned(uSum) && !SummaryPredatesRegistration(resolved.Object, uSum) {
				continue
			}
			if !registrationScopeCovers(uRef, rolloutSCRead, rolloutCAPIRead) || resolved.Object == nil {
				waveHoldersUnverified = true
				continue
			}
			if isRegistrationPaused(resolved.Object) {
				releasingHolders[nk] = true
			}
		}
	}
	activeWaveHolders := len(wave.updating) - len(releasingHolders)
	effectiveWave := wave
	if wave.waveFull && !waveHoldersUnverified && activeWaveHolders < wave.limit {
		effectiveWave.waveFull = false
	}
	waveHoldersUnverifiedReason := "active rollout wave registrations unreadable"
	if waveHoldersUnverified && len(visibleUpdating) > 0 {
		names := make([]string, 0, len(visibleUpdating))
		for _, c := range visibleUpdating {
			if c.Name != "" {
				names = append(names, c.Name)
			}
		}
		if len(names) > 0 {
			waveHoldersUnverifiedReason = clipDiagnostic(redact, "recorded rollout wave on "+strings.Join(names, ", ")+"; wave holder registration unreadable", MaxDiagnosticBytes)
		}
	}

	var waitingReason string
	if effectiveWave.waveFull && !waveHoldersUnverified {
		waitingWave := make([]ClusterRef, 0, len(visibleUpdating))
		for _, c := range visibleUpdating {
			if !releasingHolders[normalizeTargetKey(c.Key())] {
				waitingWave = append(waitingWave, c)
			}
		}
		waitingReason = buildWaitingReason(waitingWave, false, false, redact)
	}
	rows := make([]TargetDelivery, 0, len(membership.Active)+len(membership.RemovalPreviews))
	var lastApplied string
	var partial, hasDrift bool
	var driftTargets int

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
		if m.Registration.UIDMismatch {
			partial = true
		}
		summaryHistorical := !m.Registration.UIDMismatch && SummaryPredatesRegistration(reg, summary)
		if summaryHistorical {
			partial = true
		}
		slotEligible := waveSummariesCovered && !waveHoldersUnverified && nsCovered && targetRegistrationEligible(reg, summary)
		rolloutUnverified, rolloutUnverifiedReason := checkRolloutUnverified(&effectiveWave, key, summary, reg, nsCovered, waveSummariesCovered, waveHoldersUnverified, waveHoldersUnverifiedReason)
		if rolloutUnverified {
			partial = true
		}
		td := evaluateTarget(profile, profileSpec, dependsOn, &effectiveWave, waitingReason, slotEligible, rolloutUnverified, rolloutUnverifiedReason, dryRun, paused, false, summaryHistorical, ref, summary, report, pf, read, redact)
		if m.Registration.UIDMismatch {
			td.Detail.StaleRegistration = true
		}
		if td.Detail.State != StateCleanup {
			incrementStateCount(&counts, td.Detail.State)
		}
		if td.Detail.HasDrift {
			hasDrift = true
			if !td.Detail.DriftReconciled {
				driftTargets++
			}
		}
		lastApplied = latestTimestamp(lastApplied, td.Detail.LastApplied)
		rows = append(rows, td)
	}
	for _, rp := range membership.RemovalPreviews {
		ref := rp.Ref
		key := rp.Key
		summary := rp.Summary
		report := reportForTarget(profile, ownedReports, key, ref, summary)
		specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
		td := evaluateTarget(profile, specCopy, dependsOn, nil, "", false, false, "", dryRun, paused, true, false, ref, summary, report, "", read, redact)
		if td.Detail.State != StateCleanup {
			incrementStateCount(&counts, td.Detail.State)
		}
		lastApplied = latestTimestamp(lastApplied, td.Detail.LastApplied)
		rows = append(rows, td)
	}
	counts.Attention = counts.Failed + counts.Conflict + counts.WouldConflict

	slices.SortFunc(rows, func(a, b TargetDelivery) int {
		return cmp.Or(
			cmp.Compare(StateRank(a.Detail.State), StateRank(b.Detail.State)),
			cmp.Compare(a.Detail.Ref.Namespace, b.Detail.Ref.Namespace),
			cmp.Compare(a.Detail.Ref.Name, b.Detail.Ref.Name),
			cmp.Compare(a.Detail.Ref.Kind, b.Detail.Ref.Kind),
		)
	})

	var rolloutHaltedBy []ClusterRef
	if counts.Waiting > 0 && len(effectiveWave.updatingSet) > 0 && waveSummariesCovered && !waveHoldersUnverified && activeWaveHolders > 0 {
		waveStates := make(map[TargetKey]TargetState, len(effectiveWave.updatingSet))
		for _, r := range rows {
			nk := normalizeTargetKey(r.Detail.Ref.Key())
			if effectiveWave.updatingSet[nk] {
				waveStates[nk] = r.Detail.State
			}
		}
		if len(waveStates) < len(effectiveWave.updatingSet) && displayAllowed != nil {
			callerMembership := SelectProfileMembership(profile, owned, regs, callerAllowed)
			for _, m := range callerMembership.Active {
				nk := normalizeTargetKey(m.Key)
				if !effectiveWave.updatingSet[nk] {
					continue
				}
				if _, already := waveStates[nk]; already {
					continue
				}
				report := reportForTarget(profile, ownedReports, m.Key, m.Ref, m.Summary)
				sumHist := !m.Registration.UIDMismatch && SummaryPredatesRegistration(m.Registration.Object, m.Summary)
				td := evaluateTarget(profile, profileSpec, dependsOn, &effectiveWave, waitingReason, false, false, "", dryRun, paused, false, sumHist, m.Ref, m.Summary, report, m.ProfileFailure, read, redact)
				waveStates[nk] = td.Detail.State
			}
		}
		var haltedWave []ClusterRef
		var failingCount int
		var hasFailed, hasConflict bool
		allHaltedVisibleRegs := true
		for _, uRef := range effectiveWave.updating {
			nk := normalizeTargetKey(uRef.Key())
			if releasingHolders[nk] {
				continue
			}
			st := waveStates[nk]
			if st != StateFailed && st != StateConflict {
				continue
			}
			failingCount++
			if registrationScopeCovers(uRef, rolloutSCRead, rolloutCAPIRead) {
				haltedWave = append(haltedWave, uRef)
			} else {
				allHaltedVisibleRegs = false
				partial = true
			}
			if st == StateFailed {
				hasFailed = true
			} else {
				hasConflict = true
			}
		}
		if failingCount == activeWaveHolders {
			if allHaltedVisibleRegs {
				slices.SortFunc(haltedWave, func(a, b ClusterRef) int {
					return cmp.Or(
						cmp.Compare(a.Namespace, b.Namespace),
						cmp.Compare(a.Name, b.Name),
						cmp.Compare(a.Kind, b.Kind),
					)
				})
				rolloutHaltedBy = haltedWave
				haltedReason := buildWaitingReason(rolloutHaltedBy, true, hasConflict && !hasFailed, redact)
				for i := range rows {
					if rows[i].Detail.State == StateWaiting {
						rows[i].Detail.Reason = haltedReason
					}
				}
			} else {
				haltedReason := buildWaitingReason(nil, true, hasConflict && !hasFailed, redact)
				for i := range rows {
					if rows[i].Detail.State == StateWaiting {
						rows[i].Detail.Reason = haltedReason
					}
				}
			}
		}
	}

	var worst TargetState
	if !targetsNotEvaluated {
		for _, r := range rows {
			if r.Detail.State != StateCleanup {
				worst = r.Detail.State
				break
			}
		}
	}

	boardState := worst
	if dryRun && worst != StateFailed && worst != StateWouldConflict {
		boardState = StateDryRun
	}

	label := buildDeliveryLabel(dryRun, paused, targetsNotEvaluated, partial, counts)

	return Delivery{
		SyncMode:               syncMode,
		ModeNote:               ModeNote(syncMode),
		Paused:                 paused,
		PauseAnnotationPresent: pauseAnn,
		PauseState:             pauseState,
		ReconciliationLabel:    reconLabel,
		TargetsNotEvaluated:    targetsNotEvaluated,
		Partial:                partial,
		Worst:                  worst,
		BoardState:             boardState,
		DeliveryLabel:          label,
		Counts:                 counts,
		RolloutHaltedBy:        rolloutHaltedBy,
		DriftTargets:           driftTargets,
		HasDrift:               hasDrift,
		LastApplied:            lastApplied,
		Targets:                rows,
		Cleanup:                cleanup,
		HasClusterPausedTarget: membership.HasClusterPausedTarget,
		HasNonRetriableFailure: membership.HasNonRetriableFailure,
	}
}

// checkRolloutUnverified reports whether a target outside an active full
// rollout wave could be waiting for a rollout slot, but Radar lacked either
// active-wave summary coverage or the target's cluster registration to verify it.
func checkRolloutUnverified(
	wave *rolloutWave,
	key TargetKey,
	summary, reg *unstructured.Unstructured,
	nsCovered, waveSummariesCovered, waveHoldersUnverified bool,
	waveHoldersUnverifiedReason string,
) (bool, string) {
	if wave == nil || (!wave.waveFull && !wave.grantUncertain) || wave.profilePaused || !nsCovered {
		return false, ""
	}
	if wave.syncMode == "OneTime" && summary != nil {
		return false, ""
	}
	normKey := normalizeTargetKey(key)
	if wave.updatingSet[normKey] || wave.updatedSet[normKey] {
		return false, ""
	}
	if summary != nil && IsPaused(summary) {
		return false, ""
	}
	if reg != nil && !targetRegistrationEligible(reg, summary) {
		return false, ""
	}
	if wave.grantUncertain {
		if summary != nil && wave.syncMode != "OneTime" {
			if specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec"); specCopy != nil && wave.specMatches(specCopy) {
				return false, ""
			}
		}
		return true, "rollout wave requires cluster-wide namespace access"
	}
	if !waveSummariesCovered {
		return true, "active rollout wave summaries unreadable"
	}
	if reg == nil {
		return true, "cluster registration unreadable"
	}
	if waveHoldersUnverified {
		return true, waveHoldersUnverifiedReason
	}
	return false, ""
}

func evaluateTarget(
	profile *unstructured.Unstructured,
	profileSpec map[string]any,
	dependsOn []string,
	wave *rolloutWave,
	waitingReason string,
	slotEligible bool,
	rolloutUnverified bool,
	rolloutUnverifiedReason string,
	profileDryRun, profilePaused, dryRunRemoval, summaryHistorical bool,
	ref ClusterRef,
	summary *unstructured.Unstructured,
	report *unstructured.Unstructured,
	profileFailure string,
	read ScopeRead,
	redact func(string) string,
) TargetDelivery {
	if summaryHistorical {
		var summaryRef *ObjectRef
		if summary != nil {
			summaryRef = &ObjectRef{
				Namespace: summary.GetNamespace(),
				Name:      summary.GetName(),
				UID:       string(summary.GetUID()),
			}
		}
		reason := "ClusterSummary predates the current cluster registration; awaiting reconciliation"
		if profileFailure != "" {
			reason = clipDiagnostic(redact, profileFailure, MaxDiagnosticBytes)
		}
		state := StateUnknown
		if profileFailure != "" {
			state = StateFailed
		}
		return TargetDelivery{
			Detail: TargetDetail{
				TargetSummary: TargetSummary{
					Ref:               ref,
					State:             state,
					HealthEligibility: HealthEligibilityNotDeployed,
					Historical:        true,
					Reason:            reason,
					SummaryRef:        summaryRef,
				},
				ProfileFailure:                         clipDiagnostic(redact, profileFailure, MaxDiagnosticBytes),
				ProfileFailureIsOptimisticLockConflict: isOptimisticLockConflict(profileFailure),
				Features:                               []FeatureDetail{},
			},
			Summary:        summary,
			NeedsAttention: profileFailure != "",
		}
	}
	summaryDryRun := summary != nil && nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun"
	targetDryRun := profileDryRun || summaryDryRun

	effective, featureDetails := evaluateFeatures(profileSpec, summary, targetDryRun, redact)
	pendingFeatures := extractPendingFeatures(summary, redact)
	// Release status badges reflect the summary snapshot's recorded syncMode,
	// while target classification uses the combined profile/summary dry-run state.
	helmDetails, conflicts := evaluateHelmReleases(summary, effective, summaryDryRun, redact)
	var planConflicts []planConflict
	if profileDryRun && summaryDryRun && report != nil && !dryRunRemoval && !planSpecMismatch(profile, summary) {
		planConflicts = extractPlanConflicts(report)
	}
	hasConflicts := len(conflicts) > 0 || len(planConflicts) > 0

	var absence TargetState
	if summary == nil {
		switch {
		case !read.coversNamespace(ref.Namespace):
			absence = StateUnknown
		case profilePaused:
			absence = StatePaused
		case rolloutUnverified:
			absence = StateUnknown
		default:
			absence = StateNotStarted
		}
	}

	summaryFailure := ""
	if summary != nil {
		summaryFailure = nestedString(summary.Object, "status", "failureMessage")
	}
	cleaning := isSummaryCleaning(summary)

	var position RolloutPosition
	if wave != nil {
		position = wave.position(ref.Key(), summary, slotEligible)
	}
	if rolloutUnverified && position == "" {
		position = RolloutUnknown
	}

	summaryPaused := summary != nil && IsPaused(summary)
	pausedPending := summaryPausedWithPendingWork(summary, pendingFeatures, effective)

	failed := isTargetFailed(profileFailure, summaryFailure, effective, helmDetails, conflicts)
	if failed || hasConflicts || cleaning {
		rolloutUnverified = false
		rolloutUnverifiedReason = ""
	}
	state := classifyTargetState(failed, hasConflicts, targetDryRun, pausedPending, position, absence, cleaning, effective)

	var rawDeps string
	var summarySuspension, clusterPausedReason, summaryModeNote, summaryStopMatchingBehavior string
	var summaryRef *ObjectRef
	if summary != nil {
		rawDeps = strings.TrimSpace(nestedString(summary.Object, "status", "dependencies"))
		summaryRef = &ObjectRef{
			Namespace: summary.GetNamespace(),
			Name:      summary.GetName(),
			UID:       string(summary.GetUID()),
		}
		summarySuspension = nestedString(summary.Object, "status", "suspensionReason")
		if susp, ok := nestedBool(summary.Object, "status", "reconciliationSuspended"); ok && susp && summarySuspension == "Cluster is paused" {
			clusterPausedReason = summarySuspension
		}
		summaryModeNote = ModeNote(nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode"))
		summaryStopMatchingBehavior = truncateDiagnostic(nestedString(summary.Object, "spec", "clusterProfileSpec", "stopMatchingBehavior"), maxSpecStringBytes)
	}
	deps := meaningfulDependencies(rawDeps)
	// Use the summary's embedded dependsOn snapshot (what Sveltos checks) when
	// present so a staged profile edit does not attribute blocks to a newer list.
	evalDependsOn := summaryDependsOn(summary, dependsOn)
	blockers := dependencyBlockers(deps, evalDependsOn)

	reason := buildTargetReason(state, absence, summary != nil, dryRunRemoval, rolloutUnverified, rolloutUnverifiedReason, profileFailure, summaryFailure, summarySuspension, pendingFeatures, rawDeps, waitingReason, effective, helmDetails, conflicts, planConflicts, redact)

	var targetLastApplied, targetLastAttempt string
	var targetNonRetriable bool
	for _, ef := range effective {
		targetLastApplied = latestTimestamp(targetLastApplied, ef.LastAppliedTime)
		targetLastAttempt = latestTimestamp(targetLastAttempt, ef.LastAttemptTime)
		if ef.NonRetriable {
			targetNonRetriable = true
		}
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
		TargetSummary: TargetSummary{
			Ref:                       ref,
			State:                     state,
			Cleaning:                  cleaning,
			Unmatched:                 dryRunRemoval,
			Reason:                    reason,
			RolloutPosition:           position,
			RolloutPositionUnverified: rolloutUnverified,
			RolloutEvidenceGap:        rolloutUnverified,
			HasDrift:                  hasDrift,
			DriftReconciled:           driftReconciled,
			LastApplied:               targetLastApplied,
			LastAttemptTime:           targetLastAttempt,
			SummaryRef:                summaryRef,
			HelmTargets:               HelmTargets(profile, summary),
		},
		SummaryPaused:          summaryPaused,
		SummarySuspension:      clipDiagnostic(redact, summarySuspension, MaxDiagnosticBytes),
		PendingFeatures:        pendingFeatures,
		HasNonRetriableFailure: targetNonRetriable,
		ClusterPausedReason:    clipDiagnostic(redact, clusterPausedReason, MaxDiagnosticBytes),
		ModeNote:               summaryModeNote,
		StopMatchingBehavior:   summaryStopMatchingBehavior,
		ProfileFailure:                         clipDiagnostic(redact, profileFailure, MaxDiagnosticBytes),
		ProfileFailureIsOptimisticLockConflict: isOptimisticLockConflict(profileFailure),
		SummaryFailure:                         clipDiagnostic(redact, summaryFailure, MaxDiagnosticBytes),
		SummaryFailureIsOptimisticLockConflict: isOptimisticLockConflict(summaryFailure),
		Dependencies:           clipDiagnostic(redact, deps, MaxDiagnosticBytes),
		DependencyBlockers:     blockers,
		Features:               featureDetails,
		HelmReleases:           helmDetails,
	}

	td := TargetDelivery{
		Detail:         detail,
		Summary:        summary,
		Absence:        absence,
		NeedsAttention: failed || hasConflicts,
		Delivered:      state == StateDelivered,
	}
	td.Detail.HealthEligibility = TargetHealthEligibility(HealthEligibilityInput{
		Profile:          profile,
		ProfileDryRun:    profileDryRun,
		Summary:          summary,
		SummariesCovered: read.coversNamespace(ref.Namespace),
		Cleaning:         cleaning,
		DryRunRemoval:    dryRunRemoval,
	})
	return td
}

func evaluateCleanupRecord(
	profile *unstructured.Unstructured,
	profileSpec map[string]any,
	profileDryRun bool,
	ref ClusterRef,
	summary *unstructured.Unstructured,
	profileFailure string,
	unmatched, cleaning bool,
	redact func(string) string,
) CleanupRecord {
	summaryDryRun := nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun"
	targetDryRun := profileDryRun || summaryDryRun

	effective, _ := evaluateFeatures(profileSpec, summary, targetDryRun, redact)
	pendingFeatures := extractPendingFeatures(summary, redact)
	helmDetails, conflicts := evaluateHelmReleases(summary, effective, summaryDryRun, redact)
	summaryFailure := nestedString(summary.Object, "status", "failureMessage")
	summarySuspension := nestedString(summary.Object, "status", "suspensionReason")
	rawDeps := strings.TrimSpace(nestedString(summary.Object, "status", "dependencies"))

	pausedPending := summaryPausedWithPendingWork(summary, pendingFeatures, effective)
	failed := isTargetFailed(profileFailure, summaryFailure, effective, helmDetails, conflicts)
	state := classifyTargetState(failed, len(conflicts) > 0, targetDryRun, pausedPending, "", "", cleaning, effective)
	reason := buildTargetReason(state, "", true, false, false, "", profileFailure, summaryFailure, summarySuspension, pendingFeatures, rawDeps, "", effective, helmDetails, conflicts, nil, redact)

	return CleanupRecord{
		Ref: ref,
		SummaryRef: ObjectRef{
			Namespace: summary.GetNamespace(),
			Name:      summary.GetName(),
			UID:       string(summary.GetUID()),
		},
		Unmatched:            unmatched,
		State:                state,
		Cleaning:             cleaning,
		StopMatchingBehavior: truncateDiagnostic(nestedString(summary.Object, "spec", "clusterProfileSpec", "stopMatchingBehavior"), maxSpecStringBytes),
		Reason:               reason,
	}
}

func isTargetFailed(profileFailure, summaryFailure string, features []EffectiveFeature, releases []HelmReleaseDetail, conflicts []rawHelmRelease) bool {
	if profileFailure != "" || summaryFailure != "" {
		return true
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
		if f.FeatureID == "Helm" && helmConflictExplainsFailure(f.FailureMessage, conflicts) {
			continue
		}
		return true
	}
	return false
}

func summaryPausedWithPendingWork(summary *unstructured.Unstructured, pendingFeatures []PendingFeature, effective []EffectiveFeature) bool {
	if summary == nil || !IsPaused(summary) {
		return false
	}
	if len(pendingFeatures) > 0 || !hasReportedFeature(effective) {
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
	case position == RolloutWaiting:
		return StateWaiting
	case absence != "":
		return absence
	case cleaning:
		return StateCleanup
	case pausedPending:
		return StatePaused
	case slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.DisplayStatus == "Blocked" }):
		return StateBlocked
	case slices.ContainsFunc(features, func(f EffectiveFeature) bool { return f.DisplayStatus == "Provisioning" }):
		return StateProvisioning
	case position == RolloutPrevious:
		return StatePrevious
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

// buildWaitingReason formats, redacts, and clips the rollout-slot waiting
// message once per profile so large waves do not rebuild it per target.
func buildWaitingReason(updatingWave []ClusterRef, halted, conflictOnly bool, redact func(string) string) string {
	if len(updatingWave) == 0 {
		return ""
	}
	var first, second string
	for _, c := range updatingWave {
		if c.Name == "" {
			continue
		}
		if first == "" {
			first = c.Name
		} else {
			second = c.Name
			break
		}
	}
	if first == "" {
		return ""
	}
	if halted && second == "" {
		if conflictOnly {
			return clipDiagnostic(redact, "Waiting for a rollout slot: the update on "+first+" has a conflict", MaxDiagnosticBytes)
		}
		return clipDiagnostic(redact, "Waiting for a rollout slot: the update on "+first+" is failing", MaxDiagnosticBytes)
	}
	prefix := "Waiting for a rollout slot: Sveltos is updating "
	suffix := ""
	if halted {
		prefix = "Waiting for a rollout slot: updates on "
		if conflictOnly {
			suffix = " have conflicts"
		} else {
			suffix = " are failing"
		}
	}
	var b strings.Builder
	b.Grow(min(MaxDiagnosticBytes+64, len(prefix)+len(updatingWave)*16+len(suffix)))
	b.WriteString(prefix)
	wrote := false
	for _, c := range updatingWave {
		if c.Name == "" {
			continue
		}
		if wrote {
			b.WriteString(", ")
		}
		b.WriteString(c.Name)
		wrote = true
		if b.Len() > MaxDiagnosticBytes {
			break
		}
	}
	b.WriteString(suffix)
	return clipDiagnostic(redact, b.String(), MaxDiagnosticBytes)
}

func buildTargetReason(
	state, absence TargetState,
	hasSummary, dryRunRemoval, rolloutUnverified bool,
	rolloutUnverifiedReason string,
	profileFailure, summaryFailure, summarySuspension string,
	pendingFeatures []PendingFeature,
	rawDeps, waitingReason string,
	features []EffectiveFeature,
	releases []HelmReleaseDetail,
	conflicts []rawHelmRelease,
	planConflicts []planConflict,
	redact func(string) string,
) string {
	if state == StateWaiting {
		return waitingReason
	}
	return clipDiagnostic(redact, rawTargetReason(state, absence, hasSummary, dryRunRemoval, rolloutUnverified, rolloutUnverifiedReason, profileFailure, summaryFailure, summarySuspension, pendingFeatures, rawDeps, waitingReason, features, releases, conflicts, planConflicts), MaxDiagnosticBytes)
}

func rawTargetReason(
	state, absence TargetState,
	hasSummary, dryRunRemoval, rolloutUnverified bool,
	rolloutUnverifiedReason string,
	profileFailure, summaryFailure, summarySuspension string,
	pendingFeatures []PendingFeature,
	rawDeps, waitingReason string,
	features []EffectiveFeature,
	releases []HelmReleaseDetail,
	conflicts []rawHelmRelease,
	planConflicts []planConflict,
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
			if f.Failing && !(f.FeatureID == "Helm" && helmConflictExplainsFailure(f.FailureMessage, conflicts)) {
				return fmt.Sprintf("%s: %s", f.FeatureID, firstNonEmpty(f.FailureMessage, f.FailureReason, f.RawStatus))
			}
		}
		for _, f := range features {
			if f.Failing {
				return fmt.Sprintf("%s: %s", f.FeatureID, firstNonEmpty(f.FailureMessage, f.FailureReason, f.RawStatus))
			}
		}
		if summaryFailure != "" {
			return summaryFailure
		}
		if profileFailure != "" {
			return profileFailure
		}
	case StateConflict, StateWouldConflict:
		if len(conflicts) > 0 {
			c := conflicts[0]
			return fmt.Sprintf("%s/%s: %s", c.releaseNamespace, c.releaseName, firstNonEmpty(c.conflictMessage, "claimed by another profile"))
		}
		if len(planConflicts) > 0 {
			return formatPlanConflictReason(planConflicts)
		}
	case StateBlocked:
		return rawDeps
	case StateWaiting:
		return waitingReason
	case StatePaused:
		if hasSummary {
			return formatPausedSummaryReason(summarySuspension, pendingFeatures)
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
			if rolloutUnverified {
				if rolloutUnverifiedReason != "" {
					return fmt.Sprintf("No ClusterSummary yet; rollout position unverified (%s)", rolloutUnverifiedReason)
				}
				return "No ClusterSummary yet; rollout position unverified"
			}
			return "Radar could not verify whether this namespace has a ClusterSummary"
		}
	}
	if rolloutUnverified && state == StatePrevious {
		if rolloutUnverifiedReason != "" {
			return fmt.Sprintf("Rollout position unverified (%s)", rolloutUnverifiedReason)
		}
		return "Rollout position unverified"
	}
	if state == StateUnknown {
		return "Delivery status not reported"
	}
	return ""
}

func formatPausedSummaryReason(suspensionReason string, pending []PendingFeature) string {
	base := firstNonEmpty(strings.TrimSpace(suspensionReason), "Reconciliation is paused")
	if len(pending) == 0 {
		return base + ": delivery not yet applied"
	}
	ids := make([]string, 0, len(pending))
	for _, pf := range pending {
		if pf.FeatureID != "" {
			ids = append(ids, pf.FeatureID)
		}
	}
	if len(ids) == 0 {
		return base + ": undeployed changes pending"
	}
	return fmt.Sprintf("%s: pending changes in %s", base, strings.Join(ids, ", "))
}

func incrementStateCount(counts *DeliveryCounts, state TargetState) {
	switch state {
	case StateDelivered:
		counts.Delivered++
	case StateFailed:
		counts.Failed++
	case StateConflict:
		counts.Conflict++
	case StateWouldConflict:
		counts.WouldConflict++
	case StateBlocked:
		counts.Blocked++
	case StateProvisioning:
		counts.Provisioning++
	case StateWaiting:
		counts.Waiting++
	case StatePrevious:
		counts.Previous++
	case StateNotStarted:
		counts.NotStarted++
	case StateUnknown:
		counts.Unknown++
	case StatePaused:
		counts.Paused++
	case StateDryRun:
		counts.DryRun++
	}
}

func buildDeliveryLabel(dryRun, paused, targetsNotEvaluated, partial bool, counts DeliveryCounts) string {
	total := counts.Total
	bound := func(n int) string {
		if partial && n < total {
			return fmt.Sprintf("≥%d", n)
		}
		return strconv.Itoa(n)
	}
	failureLabel := "failed"
	if dryRun {
		if counts.Failed == 1 {
			failureLabel = "needs attention"
		} else {
			failureLabel = "need attention"
		}
	}

	var parts []string
	switch {
	case targetsNotEvaluated:
		parts = append(parts, "Paused · targets not evaluated")
	case dryRun:
		parts = append(parts, dryRunLabel)
	case total == 0:
		parts = append(parts, "No matching clusters")
	case partial && counts.Delivered == 0:
		parts = append(parts, "Delivery count unknown")
	default:
		parts = append(parts, fmt.Sprintf("%s/%d delivered", bound(counts.Delivered), total))
	}

	if counts.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%s %s", bound(counts.Failed), failureLabel))
	}
	if counts.Conflict > 0 {
		parts = append(parts, fmt.Sprintf("%s in conflict", bound(counts.Conflict)))
	}
	if counts.WouldConflict > 0 {
		parts = append(parts, fmt.Sprintf("%s would conflict", bound(counts.WouldConflict)))
	}
	if counts.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%s blocked", bound(counts.Blocked)))
	}
	if counts.Provisioning > 0 {
		parts = append(parts, fmt.Sprintf("%s in progress", bound(counts.Provisioning)))
	}
	if counts.Waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for rollout", counts.Waiting))
	}
	if counts.Previous > 0 {
		parts = append(parts, fmt.Sprintf("%d on previous version", counts.Previous))
	}
	if counts.NotStarted > 0 {
		parts = append(parts, fmt.Sprintf("%d not started", counts.NotStarted))
	}
	if counts.Unknown > 0 {
		parts = append(parts, fmt.Sprintf("%d unknown", counts.Unknown))
	}
	if counts.Paused > 0 {
		parts = append(parts, fmt.Sprintf("%d paused", counts.Paused))
	}
	if !dryRun && counts.DryRun > 0 {
		parts = append(parts, fmt.Sprintf("%d in dry run", counts.DryRun))
	}
	if counts.Cleanup > 0 {
		parts = append(parts, pluralize(counts.Cleanup, "cleanup record", "cleanup records"))
	}
	if paused && !targetsNotEvaluated && counts.Paused == 0 {
		parts = append(parts, "Paused")
	}
	return strings.Join(parts, " · ")
}

func extractProfileSource(profile *unstructured.Unstructured) ProfileSource {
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
	src.ReferencedCount = refCount
	switch {
	case src.RepositoryURL != "":
		src.Label = src.RepositoryURL
	case len(charts) == 0 && refCount > 0:
		src.Label = pluralize(refCount, "ConfigMap/Secret", "ConfigMaps/Secrets")
	}
	return src
}

// HelmTargets returns the deduplicated literal Helm release identities eligible
// for release deep-links from summary.spec.clusterProfileSpec (falling back to
// profile.spec) and summary.status.helmReleaseSummaries. Templated or invalid
// release names/namespaces are excluded.
func HelmTargets(profile, summary *unstructured.Unstructured) []HelmTarget {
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
	case StatePrevious:
		return "Previous version"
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
