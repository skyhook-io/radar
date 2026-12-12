package sveltos

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DeliveryScope distinguishes full-profile rollups from target-scoped rollups.
type DeliveryScope string

const (
	DeliveryScopeAll             DeliveryScope = "all"
	DeliveryScopeSelectedTargets DeliveryScope = "selectedTargets"
)

// DeliveryBucket is the coarse status bucket used for sorting, tiles, and facets.
type DeliveryBucket string

const (
	DeliveryBucketFailed      DeliveryBucket = "failed"
	DeliveryBucketWarning     DeliveryBucket = "warning"
	DeliveryBucketProgressing DeliveryBucket = "progressing"
	DeliveryBucketPaused      DeliveryBucket = "paused"
	DeliveryBucketDryRun      DeliveryBucket = "dryRun"
	DeliveryBucketDelivered   DeliveryBucket = "delivered"
	DeliveryBucketNoTargets   DeliveryBucket = "noTargets"
	DeliveryBucketUnknown     DeliveryBucket = "unknown"
)

// DeliveryUrgency orders rows worst-first across Radar, Hub, and MCP.
type DeliveryUrgency string

const (
	DeliveryUrgencyCritical    DeliveryUrgency = "critical"
	DeliveryUrgencyWarning     DeliveryUrgency = "warning"
	DeliveryUrgencyProgressing DeliveryUrgency = "progressing"
	DeliveryUrgencyInfo        DeliveryUrgency = "info"
	DeliveryUrgencyOK          DeliveryUrgency = "ok"
)

// BadgeSeverity is the semantic presentation tone token mapped by UIs.
type BadgeSeverity string

const (
	BadgeSeverityError   BadgeSeverity = "error"
	BadgeSeverityWarning BadgeSeverity = "warning"
	BadgeSeverityInfo    BadgeSeverity = "info"
	BadgeSeveritySuccess BadgeSeverity = "success"
	BadgeSeverityNeutral BadgeSeverity = "neutral"
)

// DeliveryCertainty states whether counts are exact, lower bounds, or unknown.
type DeliveryCertainty string

const (
	DeliveryCertaintyExact      DeliveryCertainty = "exact"
	DeliveryCertaintyLowerBound DeliveryCertainty = "lowerBound"
	DeliveryCertaintyUnknown    DeliveryCertainty = "unknown"
)

// DeliveryWarning names structured secondary conditions on a DeliveryRollup.
type DeliveryWarning string

const (
	WarningWouldConflict     DeliveryWarning = "would_conflict"
	WarningRolloutHalted     DeliveryWarning = "rollout_halted"
	WarningDriftActive       DeliveryWarning = "drift_active"
	WarningCleanupActive     DeliveryWarning = "cleanup_active"
	WarningPausedWithPending DeliveryWarning = "paused_with_pending"
)

// HealthEligibility classifies whether a target delivery is eligible for spoke workload health grading.
type HealthEligibility string

const (
	HealthEligibilityEligible    HealthEligibility = "eligible"
	HealthEligibilityDryRun      HealthEligibility = "dryRun"
	HealthEligibilityCleaning    HealthEligibility = "cleaning"
	HealthEligibilityNotDeployed HealthEligibility = "notDeployed"
	HealthEligibilityUnknown     HealthEligibility = "unknown"
)

// DeliveryRollupCounts holds canonical target/profile counts for one DeliveryRollup.
type DeliveryRollupCounts struct {
	// Total counts target or profile deliveries in this scope, excluding cleanup records.
	Total int `json:"total"`
	// Delivered counts deliveries with provisioned features and no blocking conflict.
	Delivered int `json:"delivered,omitempty"`
	// Failed counts failed and conflicting deliveries.
	Failed int `json:"failed,omitempty"`
	// Waiting counts deliveries waiting for their rollout wave.
	Waiting int `json:"waiting,omitempty"`
	// Progressing counts provisioning deliveries and deliveries still on a previous version.
	Progressing int `json:"progressing,omitempty"`
	// Blocked counts deliveries blocked by a dependency.
	Blocked int `json:"blocked,omitempty"`
	// WouldConflict counts dry-run deliveries that report a conflict.
	WouldConflict int `json:"wouldConflict,omitempty"`
	// DryRun counts deliveries in the dryRun state.
	DryRun int `json:"dryRun,omitempty"`
	// Paused counts deliveries in the paused state.
	Paused int `json:"paused,omitempty"`
	// Cleanup counts observed cleanup records.
	Cleanup int `json:"cleanup,omitempty"`
	// RemovalPreview counts deliveries for unmatched targets pending dry-run removal.
	RemovalPreview int `json:"removalPreview,omitempty"`
	// Unread counts unknown deliveries where ClusterSummary reads did not cover the target namespace.
	Unread int `json:"unread,omitempty"`
	// AwaitingStatus counts notStarted deliveries and unknown deliveries without a known ClusterSummary read gap.
	AwaitingStatus int `json:"awaitingStatus,omitempty"`
	// HealthEligible counts deliveries eligible for workload health grading.
	HealthEligible int `json:"healthEligible,omitempty"`
	// HealthEligibilityUnknown counts deliveries whose eligibility could not be verified.
	HealthEligibilityUnknown int `json:"healthEligibilityUnknown,omitempty"`
}

// DeliveryRollup is the single Go-derived delivery summary passed verbatim
// through Radar, Hub, and MCP (TypeScript maps tokens to presentation only).
type DeliveryRollup struct {
	Scope           DeliveryScope        `json:"scope"`
	Bucket          DeliveryBucket       `json:"bucket"`
	State           TargetState          `json:"state,omitempty"`
	Urgency         DeliveryUrgency      `json:"urgency"`
	BadgeLabel      string               `json:"badgeLabel"`
	BadgeSeverity   BadgeSeverity        `json:"badgeSeverity"`
	Breakdown       string               `json:"breakdown,omitempty"`
	Reason          string               `json:"reason,omitempty"`
	Certainty       DeliveryCertainty    `json:"certainty"`
	Counts          DeliveryRollupCounts `json:"counts"`
	DriftTargets    int                  `json:"driftTargets,omitempty"`
	RolloutHaltedBy []Ref                `json:"rolloutHaltedBy,omitempty"`
	Warnings        []DeliveryWarning    `json:"warnings,omitempty"`
	LastApplied     string               `json:"lastApplied,omitempty"`
}

// scopedRolloutContext explains out-of-scope rollout state when a profile row is
// scoped to selectedTargets. Every name and count is strictly caller-authorized.
type scopedRolloutContext struct {
	RolloutHalted   bool
	RolloutHaltedBy []Ref
	WaitingTargets  int
	TotalTargets    int
	Partial         bool
}

// ModeNoteInfo pairs a stable sync-mode code with user-facing explanatory text.
type ModeNoteInfo struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// modeNote returns the sync-mode note for DryRun and OneTime profiles.
func modeNote(syncMode string) *ModeNoteInfo {
	switch syncMode {
	case "DryRun":
		return &ModeNoteInfo{Code: "dry_run", Text: dryRunLabel}
	case "OneTime":
		return &ModeNoteInfo{Code: "one_time", Text: "OneTime: later spec changes are not applied"}
	default:
		return nil
	}
}

// ExtractSourceSummary summarizes the distinct source families configured on profile.
func profileSourceKinds(profile *unstructured.Unstructured) ([]string, int) {
	if profile == nil {
		return nil, 0
	}
	spec := nestedMap(profile.Object, "spec")
	if spec == nil {
		return nil, 0
	}
	var kinds []string
	total := 0
	for _, entry := range []struct {
		field string
		kind  string
	}{
		{"helmCharts", "helm"},
		{"kustomizationRefs", "kustomize"},
		{"policyRefs", "policy"},
		{"templateResourceRefs", "template"},
	} {
		n := len(nestedSlice(spec, entry.field))
		if n > 0 {
			kinds = append(kinds, entry.kind)
			total += n
		}
	}
	return kinds, total
}

// deliveryUrgencyRank returns the worst-first sort rank of u.
func deliveryUrgencyRank(u DeliveryUrgency) int {
	switch u {
	case DeliveryUrgencyCritical:
		return 0
	case DeliveryUrgencyWarning:
		return 1
	case DeliveryUrgencyProgressing:
		return 2
	case DeliveryUrgencyInfo:
		return 3
	case DeliveryUrgencyOK:
		return 4
	default:
		return 5
	}
}

// healthEligibilityInput holds the delivery and applied evidence evaluated by
// targetHealthEligibility. Both delivery rollups and POST /api/sveltos/applied
// evaluate eligibility through this single rule.
type healthEligibilityInput struct {
	Profile            *unstructured.Unstructured
	ProfileDryRun      bool
	Summary            *unstructured.Unstructured
	SummariesCovered   bool
	Cleaning           bool
	Unmatched          bool
	Historical         bool
	DryRunRemoval      bool
	AppliedState       AppliedState
	HasRecordedMembers bool
}

// targetHealthEligibility classifies whether a target delivery is eligible for
// spoke workload health grading. DryRun, cleaning/unmatched, and historical
// pre-recreation evidence take precedence; eligibility requires active
// membership plus either recorded applied members or positive Summary
// deployment status (Provisioned feature) when summaries are covered.
func targetHealthEligibility(in healthEligibilityInput) HealthEligibility {
	if in.ProfileDryRun || in.DryRunRemoval ||
		(in.Profile != nil && nestedString(in.Profile.Object, "spec", "syncMode") == "DryRun") ||
		SummarySyncMode(in.Summary) == "DryRun" {
		return HealthEligibilityDryRun
	}
	if in.Cleaning || in.Unmatched ||
		(in.Summary != nil && isSummaryCleaning(in.Summary)) ||
		(in.Profile != nil && in.Profile.GetDeletionTimestamp() != nil) {
		return HealthEligibilityCleaning
	}
	if in.Historical {
		return HealthEligibilityNotDeployed
	}
	if in.AppliedState == AppliedStateUnavailable || in.AppliedState == AppliedStateOwnerMismatch || !in.SummariesCovered {
		return HealthEligibilityUnknown
	}
	if in.AppliedState == AppliedStateRecorded && in.HasRecordedMembers {
		return HealthEligibilityEligible
	}
	if summaryHasDeploymentEvidence(in.Summary) {
		return HealthEligibilityEligible
	}
	return HealthEligibilityNotDeployed
}

func summaryHasDeploymentEvidence(summary *unstructured.Unstructured) bool {
	if summary == nil {
		return false
	}
	for _, item := range nestedSlice(summary.Object, "status", "featureSummaries") {
		if fm, ok := item.(map[string]any); ok && nestedString(fm, "status") == "Provisioned" {
			return true
		}
	}
	return false
}

// buildProfileDeliveryRollup computes the single Go-derived DeliveryRollup for
// a profile (unscoped when filterTargets is empty, or scoped to filterTargets).
// Returns (rollup, profileContext, matched). When filterTargets is non-empty
// and the profile has no matched targets, cleanup records, or uncovered visible
// filter target namespaces, matched is false.
func buildProfileDeliveryRollup(
	profile *unstructured.Unstructured,
	d Delivery,
	filterTargets map[TargetKey]bool,
	summariesRead ScopeRead,
	targetAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
) (DeliveryRollup, *scopedRolloutContext, bool) {
	dryRun := d.SyncMode == "DryRun"
	scoped := len(filterTargets) > 0
	scope := DeliveryScopeAll
	if scoped {
		scope = DeliveryScopeSelectedTargets
	}

	var normAllowed map[TargetKey]bool
	if scoped {
		normAllowed = make(map[TargetKey]bool, len(filterTargets))
		for k, ok := range filterTargets {
			if !ok {
				continue
			}
			nk := normalizeTargetKey(k)
			if targetAllowed != nil && !targetAllowed(nk.Namespace) {
				continue
			}
			normAllowed[nk] = true
		}
		if len(normAllowed) == 0 {
			return DeliveryRollup{}, nil, false
		}
	}

	var activeTargets []TargetDelivery
	var cleanupRecords []TargetSummary
	for _, td := range d.Targets {
		if scoped && !normAllowed[normalizeTargetKey(td.Detail.Ref.Key())] {
			continue
		}
		activeTargets = append(activeTargets, td)
	}
	for _, c := range d.Cleanup {
		if scoped && !normAllowed[normalizeTargetKey(c.Ref.Key())] {
			continue
		}
		cleanupRecords = append(cleanupRecords, c)
	}

	var partial bool
	if scoped {
		uncovered := hasUncoveredFilterTarget(profile, normAllowed, summariesRead)
		if len(activeTargets) == 0 && len(cleanupRecords) == 0 && !uncovered {
			return DeliveryRollup{}, nil, false
		}
		if uncovered {
			partial = true
		}
	} else {
		partial = d.Partial
	}

	// Build scoped or full rolloutHaltedBy.
	var rolloutHaltedBy []Ref
	if scoped {
		for _, ref := range d.RolloutHaltedBy {
			if normAllowed[normalizeTargetKey(ref.Key())] {
				rolloutHaltedBy = append(rolloutHaltedBy, ref)
			}
		}
	} else {
		rolloutHaltedBy = slices.Clone(d.RolloutHaltedBy)
	}
	rolloutHalted := len(rolloutHaltedBy) > 0

	rollup := computeDeliveryRollup(rollupParams{
		scope:               scope,
		dryRun:              dryRun,
		profilePaused:       d.Paused,
		reconciliationLabel: d.ReconciliationLabel,
		targetsNotEvaluated: d.TargetsNotEvaluated,
		targets:             activeTargets,
		cleanup:             cleanupRecords,
		partial:             partial,
		rolloutHalted:       rolloutHalted,
		rolloutHaltedBy:     rolloutHaltedBy,
		summariesRead:       summariesRead,
	})

	var profileCtx *scopedRolloutContext
	if scoped {
		profileCtx = buildScopedProfileContext(d, activeTargets, normAllowed, summariesRead, targetAllowed, rolloutSCRead, rolloutCAPIRead)
	}

	return rollup, profileCtx, true
}

func buildScopedProfileContext(
	d Delivery,
	scopedTargets []TargetDelivery,
	normAllowed map[TargetKey]bool,
	summariesRead ScopeRead,
	targetAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
) *scopedRolloutContext {
	scopedHasWaiting := false
	for _, td := range scopedTargets {
		if td.Detail.State == StateWaiting {
			scopedHasWaiting = true
		}
	}
	hasOutOfScope := len(d.Targets) > len(scopedTargets)
	if !hasOutOfScope {
		return nil
	}
	fullRolloutHalted := len(d.RolloutHaltedBy) > 0
	if !fullRolloutHalted && !scopedHasWaiting {
		return nil
	}

	// Strictly RBAC-filtered: only caller-authorized targets (namespace
	// visibility + summary + registration visibility when checked) count
	// toward rolloutHaltedBy, waitingTargets, and totalTargets. Hidden or
	// unreadable scopes set partial=true with zero leaked names or counts.
	var haltedVisible []Ref
	for _, ref := range d.RolloutHaltedBy {
		if (targetAllowed == nil || targetAllowed(ref.Namespace)) &&
			summariesRead.coversNamespace(ref.Namespace) &&
			registrationScopeCovers(ref, rolloutSCRead, rolloutCAPIRead) {
			haltedVisible = append(haltedVisible, ref)
		}
	}
	var waitingVisible, totalVisible int
	ctxPartial := false
	for _, td := range d.Targets {
		ref := td.Detail.Ref
		if (targetAllowed != nil && !targetAllowed(ref.Namespace)) ||
			!summariesRead.coversNamespace(ref.Namespace) ||
			!registrationScopeCovers(ref, rolloutSCRead, rolloutCAPIRead) {
			ctxPartial = true
			continue
		}
		totalVisible++
		if td.Detail.State == StateWaiting {
			waitingVisible++
		}
	}
	if len(haltedVisible) < len(d.RolloutHaltedBy) {
		ctxPartial = true
	}

	// Only emit when out-of-scope clusters or an anonymous rollout gap actually
	// explain the profile's rollout state.
	haltedOutside := false
	for _, ref := range haltedVisible {
		if !normAllowed[normalizeTargetKey(ref.Key())] {
			haltedOutside = true
			break
		}
	}
	if !haltedOutside && !scopedHasWaiting && !ctxPartial {
		return nil
	}

	return &scopedRolloutContext{
		RolloutHalted:   fullRolloutHalted && len(haltedVisible) > 0,
		RolloutHaltedBy: haltedVisible,
		WaitingTargets:  waitingVisible,
		TotalTargets:    totalVisible,
		Partial:         ctxPartial,
	}
}

// buildRegistrationDeliveryRollup computes the Go-derived DeliveryRollup and
// healthEligibleProfiles count for one registered cluster row.
func buildRegistrationDeliveryRollup(
	entries []clusterProfileEntry,
	partial bool,
	profilesPartial bool,
	unevaluated int,
) (DeliveryRollup, int) {
	targets := make([]TargetDelivery, 0, len(entries))
	var cleanup []TargetSummary
	anyDryRun := false
	allDryRun := len(entries) > 0
	allPaused := len(entries) > 0
	for _, e := range entries {
		targets = append(targets, e.target)
		isDry := e.delivery.SyncMode == "DryRun"
		if isDry {
			anyDryRun = true
		} else {
			allDryRun = false
		}
		if !e.delivery.Paused {
			allPaused = false
		}
		if e.target.Detail.State == StateCleanup || e.target.Detail.Cleaning {
			cleanup = append(cleanup, TargetSummary{
				Ref:      e.targetRef,
				State:    e.target.Detail.State,
				Cleaning: e.target.Detail.Cleaning,
			})
		}
	}
	effectivePartial := partial || profilesPartial || unevaluated > 0
	rollup := computeDeliveryRollup(rollupParams{
		scope:               DeliveryScopeSelectedTargets,
		dryRun:              allDryRun && anyDryRun,
		profilePaused:       allPaused && len(entries) > 0,
		targetsNotEvaluated: len(entries) == 0 && unevaluated > 0,
		targets:             targets,
		cleanup:             cleanup,
		partial:             effectivePartial,
		isRegistration:      true,
	})
	return rollup, rollup.Counts.HealthEligible
}

type rollupParams struct {
	scope               DeliveryScope
	dryRun              bool
	profilePaused       bool
	reconciliationLabel string
	targetsNotEvaluated bool
	targets             []TargetDelivery
	cleanup             []TargetSummary
	partial             bool
	rolloutHalted       bool
	rolloutHaltedBy     []Ref
	summariesRead       ScopeRead
	isRegistration      bool
}

func computeDeliveryRollup(p rollupParams) DeliveryRollup {
	var counts DeliveryRollupCounts
	counts.Cleanup = len(p.cleanup)

	var driftTargets int
	var hasBlocked, hasConflict, hasFailed, hasNotStarted, pausedWithPending bool
	var lastApplied string
	var worstState TargetState
	var worstRank = len(StateOrder) + 2

	for _, td := range p.targets {
		st := td.Detail.State
		if td.Detail.Unmatched {
			counts.RemovalPreview++
		}
		if st != StateCleanup {
			counts.Total++
			if rank := stateRank(st); rank < worstRank {
				worstRank = rank
				worstState = st
			}
		}
		switch st {
		case StateDelivered:
			counts.Delivered++
		case StateFailed:
			counts.Failed++
			hasFailed = true
		case StateConflict:
			counts.Failed++
			hasConflict = true
		case StateWouldConflict:
			counts.WouldConflict++
		case StateBlocked:
			counts.Blocked++
			hasBlocked = true
		case StateProvisioning, StatePrevious:
			counts.Progressing++
		case StateWaiting:
			counts.Waiting++
		case StateNotStarted:
			counts.AwaitingStatus++
			hasNotStarted = true
		case StateUnknown:
			if p.summariesRead.Covers != nil && !p.summariesRead.coversNamespace(td.Detail.Ref.Namespace) {
				counts.Unread++
			} else {
				counts.AwaitingStatus++
			}
		case StatePaused:
			counts.Paused++
		case StateDryRun:
			counts.DryRun++
		}

		if td.Detail.HasDrift && !td.Detail.DriftReconciled {
			driftTargets++
		}
		if (p.profilePaused || td.Detail.SummaryPaused) && len(td.Detail.PendingFeatures) > 0 {
			pausedWithPending = true
		}
		if td.Detail.Historical || td.Detail.StaleRegistration || td.RegistrationUnverified {
			p.partial = true
		}
		if !p.isRegistration && p.summariesRead.Covers != nil && !p.summariesRead.coversNamespace(td.Detail.Ref.Namespace) {
			p.partial = true
		}
		elig := td.Detail.HealthEligibility
		if elig == "" {
			elig = targetHealthEligibility(healthEligibilityInput{
				ProfileDryRun:    p.dryRun || td.Detail.State == StateDryRun || td.Detail.State == StateWouldConflict,
				Summary:          td.Summary,
				SummariesCovered: p.summariesRead.coversNamespace(td.Detail.Ref.Namespace) || (p.summariesRead.Covers == nil && td.Summary != nil),
				Cleaning:         td.Detail.Cleaning || td.Detail.State == StateCleanup,
				Historical:       td.Detail.Historical || td.Detail.StaleRegistration,
				DryRunRemoval:    td.Detail.Unmatched,
			})
		}
		switch elig {
		case HealthEligibilityEligible:
			counts.HealthEligible++
		case HealthEligibilityUnknown:
			counts.HealthEligibilityUnknown++
		}
		lastApplied = latestTimestamp(lastApplied, td.Detail.LastApplied)
	}

	var warnings []DeliveryWarning
	if counts.WouldConflict > 0 {
		warnings = append(warnings, WarningWouldConflict)
	}
	if p.rolloutHalted {
		warnings = append(warnings, WarningRolloutHalted)
	}
	if driftTargets > 0 {
		warnings = append(warnings, WarningDriftActive)
	}
	if counts.Cleanup > 0 {
		warnings = append(warnings, WarningCleanupActive)
	}
	if pausedWithPending {
		warnings = append(warnings, WarningPausedWithPending)
	}

	complete := !p.partial && counts.Unread == 0

	observedAny := counts.Delivered > 0 || counts.Failed > 0 || counts.WouldConflict > 0 ||
		counts.Waiting > 0 || counts.Progressing > 0 || counts.Blocked > 0 || counts.DryRun > 0 || counts.Paused > 0

	var certainty DeliveryCertainty
	switch {
	case complete:
		certainty = DeliveryCertaintyExact
	case !observedAny || (counts.Total > 0 && counts.Unread == counts.Total):
		certainty = DeliveryCertaintyUnknown
	default:
		certainty = DeliveryCertaintyLowerBound
	}

	// Precedence: failed > warning (would_conflict / rollout_halted / drift_active / blocked) > progressing > paused > dryRun > delivered > noTargets > unknown.
	var bucket DeliveryBucket
	var state TargetState
	var urgency DeliveryUrgency
	var badgeLabel string
	var badgeSeverity BadgeSeverity

	switch {
	case counts.Failed > 0:
		bucket = DeliveryBucketFailed
		if hasFailed {
			state = StateFailed
		} else if hasConflict {
			state = StateConflict
		} else {
			state = StateFailed
		}
		urgency = DeliveryUrgencyCritical
		badgeLabel = targetStateLabel(state)
		badgeSeverity = BadgeSeverityError

	case counts.WouldConflict > 0 || p.rolloutHalted || driftTargets > 0 || hasBlocked:
		bucket = DeliveryBucketWarning
		urgency = DeliveryUrgencyWarning
		badgeSeverity = BadgeSeverityWarning
		switch {
		case counts.WouldConflict > 0:
			state = StateWouldConflict
			badgeLabel = targetStateLabel(StateWouldConflict)
		case hasBlocked:
			state = StateBlocked
			badgeLabel = targetStateLabel(StateBlocked)
		case p.rolloutHalted:
			state = worstState
			if state == "" {
				state = StateWaiting
			}
			badgeLabel = "Rollout halted"
		default:
			state = worstState
			if state == "" {
				state = StateDelivered
			}
			badgeLabel = "Drifted"
		}

	case counts.Progressing > 0 || counts.Blocked > 0 || counts.Waiting > 0 || hasNotStarted:
		bucket = DeliveryBucketProgressing
		urgency = DeliveryUrgencyProgressing
		badgeSeverity = BadgeSeverityInfo
		state = worstState
		if state == "" {
			state = StateProvisioning
		}
		badgeLabel = targetStateLabel(state)

	case p.targetsNotEvaluated || p.profilePaused || counts.Paused > 0:
		bucket = DeliveryBucketPaused
		urgency = DeliveryUrgencyInfo
		badgeSeverity = BadgeSeverityInfo
		state = StatePaused
		badgeLabel = cmp.Or(p.reconciliationLabel, targetStateLabel(StatePaused))

	case p.dryRun || counts.DryRun > 0:
		bucket = DeliveryBucketDryRun
		urgency = DeliveryUrgencyInfo
		badgeSeverity = BadgeSeverityNeutral
		state = StateDryRun
		badgeLabel = targetStateLabel(StateDryRun)

	case counts.Delivered > 0:
		bucket = DeliveryBucketDelivered
		urgency = DeliveryUrgencyOK
		badgeSeverity = BadgeSeveritySuccess
		state = StateDelivered
		badgeLabel = targetStateLabel(StateDelivered)

	case counts.Total == 0 && counts.Cleanup > 0:
		bucket = DeliveryBucketProgressing
		urgency = DeliveryUrgencyProgressing
		badgeSeverity = BadgeSeverityWarning
		state = StateCleanup
		badgeLabel = targetStateLabel(StateCleanup)

	case counts.Total == 0 && complete:
		bucket = DeliveryBucketNoTargets
		urgency = DeliveryUrgencyOK
		badgeSeverity = BadgeSeverityNeutral
		badgeLabel = "No targets"

	default:
		bucket = DeliveryBucketUnknown
		urgency = DeliveryUrgencyInfo
		badgeSeverity = BadgeSeverityNeutral
		state = StateUnknown
		badgeLabel = targetStateLabel(StateUnknown)
	}

	breakdown := buildRollupBreakdown(p, counts, certainty, bucket, badgeLabel)

	var reason string
	if len(p.targets) == 1 {
		reason = truncateDiagnostic(firstReasonLine(p.targets[0].Detail.Reason), maxDiagnosticBytes)
	} else if len(p.targets) == 0 && len(p.cleanup) == 1 {
		reason = truncateDiagnostic(firstReasonLine(p.cleanup[0].Reason), maxDiagnosticBytes)
	} else if bucket == DeliveryBucketFailed || bucket == DeliveryBucketWarning {
		for _, td := range p.targets {
			if (td.Detail.State == StateFailed || td.Detail.State == StateConflict || td.Detail.State == StateWouldConflict || td.Detail.State == StateBlocked) && td.Detail.Reason != "" {
				reason = truncateDiagnostic(firstReasonLine(td.Detail.Reason), maxDiagnosticBytes)
				break
			}
		}
	}

	return DeliveryRollup{
		Scope:           p.scope,
		Bucket:          bucket,
		State:           state,
		Urgency:         urgency,
		BadgeLabel:      badgeLabel,
		BadgeSeverity:   badgeSeverity,
		Breakdown:       breakdown,
		Reason:          reason,
		Certainty:       certainty,
		Counts:          counts,
		DriftTargets:    driftTargets,
		RolloutHaltedBy: p.rolloutHaltedBy,
		Warnings:        warnings,
		LastApplied:     lastApplied,
	}
}

func buildRollupBreakdown(p rollupParams, c DeliveryRollupCounts, certainty DeliveryCertainty, bucket DeliveryBucket, badgeLabel string) string {
	bound := func(n int) string {
		if certainty == DeliveryCertaintyLowerBound && n < c.Total {
			return fmt.Sprintf("≥%d", n)
		}
		return strconv.Itoa(n)
	}

	var parts []string
	switch {
	case p.targetsNotEvaluated:
		parts = append(parts, "Targets not evaluated")
	case p.dryRun:
		if bucket == DeliveryBucketDryRun {
			if c.Total > 0 {
				parts = append(parts, fmt.Sprintf("%s · nothing applied", pluralize(c.Total, "target", "targets")))
			} else {
				parts = append(parts, "Nothing applied")
			}
		} else {
			parts = append(parts, "Dry run")
		}
	case c.Total == 0 && c.Cleanup > 0:
		parts = append(parts, pluralize(c.Cleanup, "cleanup record", "cleanup records"))
		return strings.Join(parts, " · ")
	case c.Total == 0:
		if certainty == DeliveryCertaintyUnknown {
			return "Delivery unknown"
		}
		return "No matching clusters"
	case certainty == DeliveryCertaintyUnknown:
		parts = append(parts, "Delivery unknown")
	case certainty == DeliveryCertaintyLowerBound && c.Delivered == 0:
		parts = append(parts, "Delivery unknown")
	default:
		parts = append(parts, fmt.Sprintf("%s/%d delivered", bound(c.Delivered), c.Total))
	}

	if c.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%s failed", bound(c.Failed)))
	}
	if c.WouldConflict > 0 {
		parts = append(parts, fmt.Sprintf("%s would conflict", bound(c.WouldConflict)))
	}
	if c.Progressing > 0 {
		parts = append(parts, fmt.Sprintf("%s in progress", bound(c.Progressing)))
	}
	if c.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%s blocked", bound(c.Blocked)))
	}
	if c.Waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for rollout", c.Waiting))
	}
	if c.Paused > 0 && !p.targetsNotEvaluated && bucket != DeliveryBucketPaused {
		parts = append(parts, fmt.Sprintf("%d paused", c.Paused))
	}
	if !p.dryRun && c.DryRun > 0 {
		parts = append(parts, fmt.Sprintf("%d dry run", c.DryRun))
	}
	if c.AwaitingStatus > 0 {
		parts = append(parts, fmt.Sprintf("%d awaiting status", c.AwaitingStatus))
	}
	if c.Unread > 0 {
		parts = append(parts, fmt.Sprintf("%d unread", c.Unread))
	}
	if c.RemovalPreview > 0 {
		parts = append(parts, fmt.Sprintf("%d removal preview", c.RemovalPreview))
	}
	if c.Cleanup > 0 {
		parts = append(parts, pluralize(c.Cleanup, "cleanup record", "cleanup records"))
	}
	if p.profilePaused && !p.targetsNotEvaluated && c.Paused == 0 && bucket != DeliveryBucketPaused {
		parts = append(parts, "Paused")
	}
	res := strings.Join(parts, " · ")
	if strings.EqualFold(res, badgeLabel) {
		return ""
	}
	return res
}
