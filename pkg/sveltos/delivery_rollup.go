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
	DeliveryScopeSelectedTargets DeliveryScope = "selected_targets"
)

// DeliveryBucket is the coarse status bucket used for sorting, tiles, and facets.
type DeliveryBucket string

const (
	DeliveryBucketFailed      DeliveryBucket = "failed"
	DeliveryBucketWarning     DeliveryBucket = "warning"
	DeliveryBucketProgressing DeliveryBucket = "progressing"
	DeliveryBucketPaused      DeliveryBucket = "paused"
	DeliveryBucketDryRun      DeliveryBucket = "dry_run"
	DeliveryBucketDelivered   DeliveryBucket = "delivered"
	DeliveryBucketNoTargets   DeliveryBucket = "no_targets"
	DeliveryBucketUnknown     DeliveryBucket = "unknown"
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
	DeliveryCertaintyLowerBound DeliveryCertainty = "lower_bound"
	DeliveryCertaintyUnknown    DeliveryCertainty = "unknown"
)

// DeliveryRollupCounts holds canonical target/profile counts for one DeliveryRollup.
type DeliveryRollupCounts struct {
	// Total counts target or profile deliveries in this scope, excluding cleanup records.
	Total int `json:"total"`
	// Delivered counts deliveries with provisioned features and no blocking conflict.
	Delivered int `json:"delivered,omitempty"`
	// Failed counts failed deliveries.
	Failed   int `json:"failed,omitempty"`
	Conflict int `json:"conflict,omitempty"`
	// Waiting counts deliveries waiting for their rollout wave.
	Waiting int `json:"waiting,omitempty"`
	// Provisioning counts provisioning deliveries.
	Provisioning int `json:"provisioning,omitempty"`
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
	// Unread counts unknown deliveries where ClusterSummary reads did not cover the target namespace.
	Unread int `json:"unread,omitempty"`
	// AwaitingStatus counts notStarted deliveries and unknown deliveries without a known ClusterSummary read gap.
	AwaitingStatus int `json:"awaitingStatus,omitempty"`
}

// DeliveryRollup is the single Go-derived delivery summary passed verbatim
// through Radar, Hub, and MCP.
type DeliveryRollup struct {
	Scope  DeliveryScope  `json:"scope,omitempty"`
	Bucket DeliveryBucket `json:"bucket"`
	State  TargetState    `json:"state,omitempty"`
	// BadgeLabel is the headline. The UI checks "Drifted" and "Rollout delayed" to avoid repeating those badges.
	BadgeLabel      string               `json:"badgeLabel"`
	BadgeSeverity   BadgeSeverity        `json:"badgeSeverity"`
	Breakdown       string               `json:"breakdown,omitempty"`
	Reason          string               `json:"reason,omitempty"`
	Certainty       DeliveryCertainty    `json:"certainty"`
	Counts          DeliveryRollupCounts `json:"counts"`
	DriftTargets    int                  `json:"driftTargets,omitempty"`
	RolloutHaltedBy []Ref                `json:"rolloutHaltedBy,omitempty"`
	LastAppliedTime string               `json:"lastAppliedTime,omitempty"`
}

// ProfileRollout explains out-of-scope rollout state when a profile row is
// scoped to selectedTargets. Every name and count is strictly caller-authorized.
type ProfileRollout struct {
	HaltedBy       []Ref `json:"haltedBy,omitempty"`
	WaitingTargets int   `json:"waitingTargets,omitempty"`
	TotalTargets   int   `json:"totalTargets,omitempty"`
	Partial        bool  `json:"partial,omitempty"`
}

type ModeNoteCode string

const (
	ModeNoteDryRun  ModeNoteCode = "dry_run"
	ModeNoteOneTime ModeNoteCode = "one_time"
)

// ModeNoteInfo pairs a stable sync-mode code with user-facing explanatory text.
type ModeNoteInfo struct {
	Code ModeNoteCode `json:"code"`
	Text string       `json:"text"`
}

// modeNote returns the sync-mode note for DryRun and OneTime profiles.
func modeNote(syncMode string) *ModeNoteInfo {
	switch syncMode {
	case "DryRun":
		return &ModeNoteInfo{Code: ModeNoteDryRun, Text: dryRunLabel}
	case "OneTime":
		return &ModeNoteInfo{Code: ModeNoteOneTime, Text: "OneTime: later spec changes are not applied"}
	default:
		return nil
	}
}

// profileSourceKinds summarizes the distinct source families configured on profile.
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

// DeliveryBucketRank returns the worst-first sort rank of a delivery bucket.
func DeliveryBucketRank(b DeliveryBucket) int {
	switch b {
	case DeliveryBucketFailed:
		return 0
	case DeliveryBucketWarning:
		return 1
	case DeliveryBucketProgressing:
		return 2
	case DeliveryBucketPaused, DeliveryBucketDryRun, DeliveryBucketUnknown:
		return 3
	case DeliveryBucketDelivered, DeliveryBucketNoTargets:
		return 4
	default:
		return 5
	}
}

// buildProfileDeliveryRollup computes the single Go-derived DeliveryRollup for
// a profile (unscoped when filterTargets is empty, or scoped to filterTargets).
// Returns (rollup, profileContext, matched). When filterTargets is non-empty
// and the profile has no matched targets, cleanup records, or uncovered visible
// filter target namespaces, matched is false.
func buildProfileDeliveryRollup(
	profile *unstructured.Unstructured,
	d delivery,
	filterTargets map[TargetKey]bool,
	summariesRead ScopeRead,
	targetAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
) (DeliveryRollup, *ProfileRollout, bool) {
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

	var activeTargets []targetDelivery
	var hasMatchingTarget bool
	var cleanupRecords []TargetSummary
	for _, td := range d.Targets {
		if scoped && !normAllowed[td.Detail.Ref.Key()] {
			continue
		}
		activeTargets = append(activeTargets, td)
		hasMatchingTarget = hasMatchingTarget || !td.Detail.Unmatched
	}
	for _, c := range d.Cleanup {
		if scoped && !normAllowed[c.Ref.Key()] {
			continue
		}
		cleanupRecords = append(cleanupRecords, c)
	}

	var partial bool
	if scoped {
		uncovered := hasUncoveredFilterTarget(profile, normAllowed, summariesRead)
		if !hasMatchingTarget && len(cleanupRecords) == 0 && !uncovered {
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
			if normAllowed[ref.Key()] {
				rolloutHaltedBy = append(rolloutHaltedBy, ref)
			}
		}
	} else {
		rolloutHaltedBy = slices.Clone(d.RolloutHaltedBy)
	}

	var profileCtx *ProfileRollout
	if scoped {
		profileCtx = buildScopedProfileContext(d, activeTargets, normAllowed, summariesRead, targetAllowed, rolloutSCRead, rolloutCAPIRead)
	}
	rollup := computeDeliveryRollup(rollupParams{
		scope:                scope,
		dryRun:               dryRun,
		profilePaused:        d.Paused,
		reconciliationLabel:  d.ReconciliationLabel,
		targetsNotEvaluated:  d.TargetsNotEvaluated,
		targets:              activeTargets,
		cleanup:              cleanupRecords,
		partial:              partial,
		rolloutHaltedBy:      rolloutHaltedBy,
		profileRolloutHalted: profileCtx != nil && len(profileCtx.HaltedBy) > 0,
		summariesRead:        summariesRead,
	})

	return rollup, profileCtx, true
}

func buildScopedProfileContext(
	d delivery,
	scopedTargets []targetDelivery,
	normAllowed map[TargetKey]bool,
	summariesRead ScopeRead,
	targetAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
) *ProfileRollout {
	scopedHasWaiting := slices.ContainsFunc(scopedTargets, func(td targetDelivery) bool {
		return !td.Detail.Unmatched && td.Detail.State == StateWaiting
	})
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
	var ctxPartial, hasOutOfScope bool
	for _, td := range d.Targets {
		if td.Detail.Unmatched {
			continue
		}
		ref := td.Detail.Ref
		hasOutOfScope = hasOutOfScope || !normAllowed[ref.Key()]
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
	if !hasOutOfScope {
		return nil
	}
	if len(haltedVisible) < len(d.RolloutHaltedBy) {
		ctxPartial = true
	}

	// Only emit when out-of-scope clusters or an anonymous rollout gap actually
	// explain the profile's rollout state.
	haltedOutside := false
	for _, ref := range haltedVisible {
		if !normAllowed[ref.Key()] {
			haltedOutside = true
			break
		}
	}
	if !haltedOutside && !scopedHasWaiting && !ctxPartial {
		return nil
	}

	return &ProfileRollout{
		HaltedBy:       haltedVisible,
		WaitingTargets: waitingVisible,
		TotalTargets:   totalVisible,
		Partial:        ctxPartial,
	}
}

// buildRegistrationDeliveryRollup computes delivery for one registered cluster.
func buildRegistrationDeliveryRollup(
	entries []clusterProfileEntry,
	partial bool,
	profilesPartial bool,
	summariesRead ScopeRead,
	unevaluated int,
) DeliveryRollup {
	targets := make([]targetDelivery, 0, len(entries))
	var cleanup []TargetSummary
	allDryRun := len(entries) > 0
	allPaused := len(entries) > 0
	for _, e := range entries {
		target := e.target
		switch target.Detail.State {
		case StateFailed, StateConflict, StateWouldConflict, StateBlocked:
			if target.Detail.Reason != "" {
				target.Detail.Reason = e.profile.GetName() + ": " + target.Detail.Reason
			}
		}
		targets = append(targets, target)
		if e.delivery.SyncMode != "DryRun" {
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
	return computeDeliveryRollup(rollupParams{
		dryRun:              allDryRun,
		profilePaused:       allPaused && len(entries) > 0,
		targetsNotEvaluated: len(entries) == 0 && unevaluated > 0,
		targets:             targets,
		cleanup:             cleanup,
		partial:             effectivePartial,
		summariesRead:       summariesRead,
		isRegistration:      true,
	})
}

type rollupParams struct {
	scope                DeliveryScope
	dryRun               bool
	profilePaused        bool
	reconciliationLabel  string
	targetsNotEvaluated  bool
	targets              []targetDelivery
	cleanup              []TargetSummary
	partial              bool
	rolloutHaltedBy      []Ref
	profileRolloutHalted bool
	summariesRead        ScopeRead
	isRegistration       bool
}

func computeDeliveryRollup(p rollupParams) DeliveryRollup {
	var counts DeliveryRollupCounts
	counts.Cleanup = len(p.cleanup)

	var driftTargets, removalPreviews int
	var hasBlocked, hasNotStarted bool
	var lastAppliedTime string
	var worstState TargetState
	var worstRank = len(stateOrder) + 2
	var matching []targetDelivery

	for _, td := range p.targets {
		st := td.Detail.State
		if td.Detail.Unmatched {
			removalPreviews++
			continue
		}
		matching = append(matching, td)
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
		case StateConflict:
			counts.Conflict++
		case StateWouldConflict:
			counts.WouldConflict++
		case StateBlocked:
			counts.Blocked++
			hasBlocked = true
		case StateProvisioning:
			counts.Provisioning++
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
		if td.Detail.Historical || td.RegistrationUnverified {
			p.partial = true
		}
		if !p.isRegistration && p.summariesRead.Covers != nil && !p.summariesRead.coversNamespace(td.Detail.Ref.Namespace) {
			p.partial = true
		}
		lastAppliedTime = latestTimestamp(lastAppliedTime, td.Detail.LastAppliedTime)
	}

	complete := !p.partial && counts.Unread == 0

	observedAny := counts.Delivered > 0 || counts.Failed+counts.Conflict > 0 || counts.WouldConflict > 0 ||
		counts.Waiting > 0 || counts.Provisioning > 0 || counts.Blocked > 0 || counts.DryRun > 0 || counts.Paused > 0

	var certainty DeliveryCertainty
	switch {
	case complete:
		certainty = DeliveryCertaintyExact
	case !observedAny || (counts.Total > 0 && counts.Unread == counts.Total):
		certainty = DeliveryCertaintyUnknown
	default:
		certainty = DeliveryCertaintyLowerBound
	}

	rolloutHalted := len(p.rolloutHaltedBy) > 0 || (p.profileRolloutHalted && counts.Waiting > 0)

	// Precedence: failed > warning (would_conflict / rollout_halted / drift_active / blocked) > progressing > paused > dryRun > delivered > noTargets > unknown.
	var bucket DeliveryBucket
	var state TargetState
	var badgeLabel string
	var badgeSeverity BadgeSeverity

	switch {
	case counts.Failed+counts.Conflict > 0:
		bucket = DeliveryBucketFailed
		state = StateConflict
		if counts.Failed > 0 {
			state = StateFailed
		}
		badgeLabel = targetStateLabel(state)
		badgeSeverity = BadgeSeverityError

	case counts.WouldConflict > 0 || rolloutHalted || driftTargets > 0 || hasBlocked:
		bucket = DeliveryBucketWarning
		badgeSeverity = BadgeSeverityWarning
		switch {
		case counts.WouldConflict > 0:
			state = StateWouldConflict
			badgeLabel = targetStateLabel(StateWouldConflict)
		case hasBlocked:
			state = StateBlocked
			badgeLabel = targetStateLabel(StateBlocked)
		case rolloutHalted:
			state = worstState
			badgeLabel = "Rollout delayed"
		default:
			state = worstState
			if state == "" {
				state = StateDelivered
			}
			badgeLabel = "Drifted"
		}

	case counts.Provisioning > 0 || counts.Waiting > 0 || hasNotStarted:
		bucket = DeliveryBucketProgressing
		badgeSeverity = BadgeSeverityInfo
		state = worstState
		if state == "" {
			state = StateProvisioning
		}
		badgeLabel = targetStateLabel(state)

	case p.targetsNotEvaluated || p.profilePaused || counts.Paused > 0:
		bucket = DeliveryBucketPaused
		badgeSeverity = BadgeSeverityInfo
		state = StatePaused
		badgeLabel = cmp.Or(p.reconciliationLabel, targetStateLabel(StatePaused))
		if p.isRegistration && p.targetsNotEvaluated {
			badgeSeverity = BadgeSeverityNeutral
			badgeLabel = "Not evaluated"
		}

	case p.dryRun || counts.DryRun > 0:
		bucket = DeliveryBucketDryRun
		badgeSeverity = BadgeSeverityNeutral
		state = StateDryRun
		badgeLabel = targetStateLabel(StateDryRun)

	case counts.Delivered > 0:
		bucket = DeliveryBucketDelivered
		badgeSeverity = BadgeSeveritySuccess
		state = StateDelivered
		badgeLabel = targetStateLabel(StateDelivered)

	case counts.Total == 0 && counts.Cleanup > 0:
		bucket = DeliveryBucketProgressing
		badgeSeverity = BadgeSeverityWarning
		state = StateCleanup
		badgeLabel = targetStateLabel(StateCleanup)

	case counts.Total == 0 && complete:
		bucket, badgeSeverity = DeliveryBucketNoTargets, BadgeSeverityNeutral
		badgeLabel = "No targets"
		if p.isRegistration {
			badgeLabel = "No profiles"
		}

	default:
		bucket = DeliveryBucketUnknown
		badgeSeverity = BadgeSeverityNeutral
		state = StateUnknown
		badgeLabel = targetStateLabel(StateUnknown)
	}

	breakdown := buildRollupBreakdown(p, counts, removalPreviews, certainty, bucket, badgeLabel)

	var reason string
	if len(matching) == 1 {
		reason = truncateDiagnostic(firstReasonLine(matching[0].Detail.Reason), maxDiagnosticBytes)
	} else if len(matching) == 0 && len(p.cleanup) == 1 {
		reason = truncateDiagnostic(firstReasonLine(p.cleanup[0].Reason), maxDiagnosticBytes)
	} else if bucket == DeliveryBucketFailed || bucket == DeliveryBucketWarning {
		for _, td := range matching {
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
		BadgeLabel:      badgeLabel,
		BadgeSeverity:   badgeSeverity,
		Breakdown:       breakdown,
		Reason:          reason,
		Certainty:       certainty,
		Counts:          counts,
		DriftTargets:    driftTargets,
		RolloutHaltedBy: p.rolloutHaltedBy,
		LastAppliedTime: lastAppliedTime,
	}
}

func buildRollupBreakdown(p rollupParams, c DeliveryRollupCounts, removalPreviews int, certainty DeliveryCertainty, bucket DeliveryBucket, badgeLabel string) string {
	bound := func(n int) string {
		if certainty == DeliveryCertaintyLowerBound && n < c.Total {
			return fmt.Sprintf("≥%d", n)
		}
		return strconv.Itoa(n)
	}

	var parts []string
	switch {
	case p.targetsNotEvaluated && p.isRegistration:
		parts = append(parts, "A paused profile may target this cluster")
	case p.targetsNotEvaluated:
		parts = append(parts, "Targets not evaluated")
	case p.dryRun && bucket == DeliveryBucketDryRun && c.Total > 0:
		unit := "target"
		if p.isRegistration {
			unit = "profile"
		}
		parts = append(parts, pluralize(c.Total, unit, unit+"s")+" · no new changes")
	case p.dryRun && bucket == DeliveryBucketDryRun:
		parts = append(parts, "No new changes")
	case p.dryRun:
		parts = append(parts, "Dry run")
	case c.Total == 0 && c.Cleanup > 0:
		return pluralize(c.Cleanup, "cleanup record", "cleanup records")
	case bucket == DeliveryBucketNoTargets && p.isRegistration:
		return badgeLabel
	case c.Total == 0 && certainty == DeliveryCertaintyUnknown:
		return "Delivery unknown"
	case c.Total == 0:
		return "No matching clusters"
	case certainty == DeliveryCertaintyUnknown, certainty == DeliveryCertaintyLowerBound && c.Delivered == 0:
		parts = append(parts, "Delivery unknown")
	default:
		parts = append(parts, fmt.Sprintf("%s/%d delivered", bound(c.Delivered), c.Total))
	}

	if c.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%s failed", bound(c.Failed)))
	}
	if c.Conflict > 0 {
		noun := "conflicts"
		if c.Conflict == 1 {
			noun = "conflict"
		}
		parts = append(parts, bound(c.Conflict)+" "+noun)
	}
	if c.WouldConflict > 0 {
		parts = append(parts, fmt.Sprintf("%s would conflict", bound(c.WouldConflict)))
	}
	if c.Provisioning > 0 {
		parts = append(parts, fmt.Sprintf("%s in progress", bound(c.Provisioning)))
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
	if removalPreviews > 0 {
		parts = append(parts, pluralize(removalPreviews, "removal preview", "removal previews"))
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
