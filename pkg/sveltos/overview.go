package sveltos

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/version"
)

// ProjectProfileForTargets projects an already-computed fleet-wide Delivery onto
// the selected target keys (matched targets plus any unmatched cleanup records
// for those keys). Returns ok=false when the profile neither targets nor cleans
// up any key in allowed.
func ProjectProfileForTargets(d Delivery, allowed map[TargetKey]bool) (ScopedProfileView, []TargetSummary, bool) {
	if len(allowed) == 0 {
		return ScopedProfileView{}, nil, false
	}
	normAllowed := make(map[TargetKey]bool, len(allowed))
	for k, ok := range allowed {
		if ok {
			normAllowed[normalizeTargetKey(k)] = true
		}
	}
	if len(normAllowed) == 0 {
		return ScopedProfileView{}, nil, false
	}

	matchedKeys := make(map[TargetKey]bool)
	var matchedProjected []TargetSummary
	for _, t := range d.Targets {
		key := t.Detail.Ref.Key()
		if normAllowed[key] {
			matchedKeys[key] = true
			matchedProjected = append(matchedProjected, t.Detail.TargetSummary)
		}
	}

	var cleanupCount int
	var formerOrder []TargetKey
	formerByKey := make(map[TargetKey]CleanupRecord)
	for _, c := range d.Cleanup {
		key := c.Ref.Key()
		if !normAllowed[key] {
			continue
		}
		cleanupCount++
		if c.Unmatched && !matchedKeys[key] {
			if existing, exists := formerByKey[key]; !exists {
				formerOrder = append(formerOrder, key)
				formerByKey[key] = c
			} else if compareFormerCleanupPreference(c, existing) < 0 {
				formerByKey[key] = c
			}
		}
	}

	projected := make([]TargetSummary, 0, len(matchedProjected)+len(formerOrder))
	projected = append(projected, matchedProjected...)
	for _, key := range formerOrder {
		c := formerByKey[key]
		refCopy := c.SummaryRef
		reason := c.Reason
		if c.State != "" && c.State != StateCleanup {
			recorded := targetStateLabel(c.State)
			if reason != "" {
				reason = recorded + ": " + reason
			} else {
				reason = recorded
			}
		}
		projected = append(projected, TargetSummary{
			Ref:        c.Ref,
			State:      StateCleanup,
			Cleaning:   c.Cleaning,
			Unmatched:  true,
			Reason:     truncateDiagnostic(reason, MaxDiagnosticBytes),
			SummaryRef: &refCopy,
			HubMatch:   c.HubMatch,
		})
	}

	if len(projected) == 0 {
		return ScopedProfileView{}, nil, false
	}

	seenLabel := make(map[string]bool, len(projected))
	labels := make([]string, 0, len(projected))
	dests := make([]string, 0, len(projected))
	seenDest := make(map[string]bool, len(projected))
	for _, t := range projected {
		lbl := targetStateLabel(t.State)
		if !seenLabel[lbl] {
			seenLabel[lbl] = true
			labels = append(labels, lbl)
		}
		dest := t.Ref.Namespace + "/" + t.Ref.Name
		if !seenDest[dest] {
			seenDest[dest] = true
			dests = append(dests, dest)
		}
	}

	var worst TargetState
	var attention int
	var lastApplied string
	for _, t := range matchedProjected {
		if t.State != StateCleanup && worst == "" {
			worst = t.State
		}
		if t.State == StateFailed || t.State == StateConflict || t.State == StateWouldConflict {
			attention++
		}
		lastApplied = latestTimestamp(lastApplied, t.LastApplied)
	}

	boardState := worst
	if len(matchedProjected) > 0 && d.SyncMode == "DryRun" && worst != StateFailed && worst != StateWouldConflict {
		boardState = StateDryRun
	}

	var reason string
	if len(projected) == 1 {
		reason = truncateDiagnostic(firstReasonLine(projected[0].Reason), MaxDiagnosticBytes)
	}

	scoped := ScopedProfileView{
		DeliveryLabel: strings.Join(labels, " · "),
		Reason:        reason,
		Worst:         worst,
		BoardState:    boardState,
		Attention:     attention,
		CleanupCount:  cleanupCount,
		LastApplied:   lastApplied,
		Destination:   strings.Join(dests, ", "),
	}
	return scoped, projected, true
}

func compareFormerCleanupPreference(a, b CleanupRecord) int {
	cleanRank := func(c CleanupRecord) int {
		if c.Cleaning {
			return 0
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(StateRank(a.State), StateRank(b.State)),
		cmp.Compare(cleanRank(a), cleanRank(b)),
		cmp.Compare(a.SummaryRef.Name, b.SummaryRef.Name),
		cmp.Compare(a.SummaryRef.Namespace, b.SummaryRef.Namespace),
		cmp.Compare(a.SummaryRef.UID, b.SummaryRef.UID),
	)
}

// BuildOverview builds display-only profile board rows, registration rows,
// pre-truncation totals, and stable-seek display pages for GET/POST
// /api/sveltos/overview.
func BuildOverview(in OverviewInput) (Overview, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}
	scope := DeliveryScopeAll
	if len(in.FilterTargets) > 0 {
		scope = DeliveryScopeSelectedTargets
	}
	out := Overview{
		Context:              in.Context,
		Installed:            in.Installed,
		Scope:                scope,
		DestinationsDisabled: in.DestinationsDisabled,
		Coverage:             coverage,
	}

	targetAllowed := in.TargetNamespaceAllowed
	if targetAllowed == nil && in.DisplayNamespaceAllowed == nil {
		targetAllowed = in.RegistrationNamespaceAllowed
	}

	var evaluated []evaluatedProfile
	if in.IncludeProfiles || in.IncludeRegistrations {
		var regs map[TargetKey]*unstructured.Unstructured
		if in.HasRolloutRegistrations {
			regs = indexRegistrations(in.RolloutRegistrations)
		} else {
			regs = indexRegistrations(in.SveltosClusters, in.CAPIClusters)
		}
		idx := &EvidenceIndex{
			SummariesByOwner: indexSummaries(in.Summaries),
			Registrations:    regs,
		}
		if len(in.Reports) > 0 {
			idx.ReportsByOwner = indexReports(in.Reports)
		}
		evaluated = evaluateProfilesIndexed(
			in.ClusterProfiles,
			in.Profiles,
			idx,
			in.SummariesRead,
			targetAllowed,
			in.DisplayNamespaceAllowed,
			in.RolloutSveltosClustersRead,
			in.RolloutCAPIClustersRead,
			in.Redact,
		)
	}

	var allProfiles []ProfileOverview
	var profilesPartial bool
	if in.IncludeProfiles {
		allProfiles = []ProfileOverview{}
		scopedTargets := in.FilterTargets
		allScopedExcluded := false
		if len(scopedTargets) > 0 && in.DisplayNamespaceAllowed != nil {
			kept := make(map[TargetKey]bool, len(scopedTargets))
			for k, ok := range scopedTargets {
				if ok && in.DisplayNamespaceAllowed(k.Namespace) {
					kept[k] = true
				}
			}
			scopedTargets = kept
			allScopedExcluded = len(kept) == 0
		}
		for _, ep := range evaluated {
			if allScopedExcluded {
				break
			}
			p, d := ep.profile, ep.delivery
			rollup, profileCtx, matched := BuildProfileDeliveryRollup(
				p, d, scopedTargets, in.SummariesRead, targetAllowed,
				in.RolloutSveltosClustersRead, in.RolloutCAPIClustersRead,
			)
			if !matched {
				continue
			}

			po := buildProfileOverview(p, d, rollup, profileCtx)
			if rollup.CoverageStatus == RollupCoveragePartial {
				po.Partial = true
			}
			allProfiles = append(allProfiles, po)

			if po.Kind == "ClusterProfile" {
				out.Counts.ClusterProfiles++
			} else {
				out.Counts.Profiles++
			}
			if po.Delivery.Counts.Failed > 0 || po.Delivery.Counts.WouldConflict > 0 {
				out.Counts.AttentionProfiles++
			}
			if po.Partial {
				profilesPartial = true
				out.Partial = true
			}
		}

		slices.SortFunc(allProfiles, compareProfileOverview)
	}

	var allRegs []RegistrationOverview
	var regsPartial bool
	includeRegs := in.IncludeRegistrations || in.IncludeDestinations
	if includeRegs {
		allRegs = buildRegistrationRows(ClusterRowsInput{
			ClusterProfiles:              in.ClusterProfiles,
			Profiles:                     in.Profiles,
			Summaries:                    in.Summaries,
			Reports:                      in.Reports,
			SveltosClusters:              in.SveltosClusters,
			CAPIClusters:                 in.CAPIClusters,
			ClusterProfilesRead:          in.ClusterProfilesRead,
			ProfilesRead:                 in.ProfilesRead,
			SummariesRead:                in.SummariesRead,
			RolloutSveltosClustersRead:   in.RolloutSveltosClustersRead,
			RolloutCAPIClustersRead:      in.RolloutCAPIClustersRead,
			IncludeDestinations:          in.IncludeDestinations,
			DestinationsDisabled:         in.DestinationsDisabled,
			Destinations:                 in.Destinations,
			RegistrationNamespaceAllowed: in.RegistrationNamespaceAllowed,
			TargetNamespaceAllowed:       targetAllowed,
			Redact:                       in.Redact,
		}, evaluated, in.IncludeRegistrations, in.ResolveDestinations)
		if len(in.FilterTargets) > 0 && in.IncludeRegistrations {
			allowed := make(map[TargetKey]bool, len(in.FilterTargets))
			for k := range in.FilterTargets {
				allowed[normalizeTargetKey(k)] = true
			}
			kept := allRegs[:0]
			for _, r := range allRegs {
				if allowed[normalizeTargetKey(r.Ref.Key())] {
					kept = append(kept, r)
				}
			}
			allRegs = kept
		}
		out.Counts.Registrations = len(allRegs)
		for _, r := range allRegs {
			if r.Partial {
				regsPartial = true
				out.Partial = true
				break
			}
		}
	}

	covPartial := func(m map[string]*resourceapi.Coverage) bool {
		for _, cov := range m {
			if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.NarrowedBy) > 0) {
				return true
			}
		}
		return false
	}
	if covPartial(coverage) {
		out.Partial = true
	}
	if in.ProfilesCoverage != nil {
		if covPartial(in.ProfilesCoverage) {
			profilesPartial = true
		}
	} else if out.Partial {
		profilesPartial = true
	}
	if in.RegistrationsCoverage != nil {
		if covPartial(in.RegistrationsCoverage) {
			regsPartial = true
		}
	} else if out.Partial {
		regsPartial = true
	}

	profFilterHash := in.ProfilesFilterHash
	if profFilterHash == "" {
		profFilterHash = in.FilterHash
	}
	regFilterHash := in.RegistrationsFilterHash
	if regFilterHash == "" {
		regFilterHash = in.FilterHash
	}

	profStart, profLimit, err := resolveOverviewPage(
		CursorRouteOverviewProfiles,
		in.ProfilesCursor,
		in.ProfilesLimit,
		in.ByteBudget > 0,
		profFilterHash,
		allProfiles,
		profileSeekKey,
	)
	if err != nil {
		return Overview{}, err
	}
	regStart, regLimit, err := resolveOverviewPage(
		CursorRouteOverviewRegistrations,
		in.RegistrationsCursor,
		in.RegistrationsLimit,
		in.ByteBudget > 0,
		regFilterHash,
		allRegs,
		registrationSeekKey,
	)
	if err != nil {
		return Overview{}, err
	}

	var profSlice []ProfileOverview
	if in.IncludeProfiles {
		profSlice = allProfiles[profStart:min(profStart+profLimit, len(allProfiles))]
	}
	var regSlice []RegistrationOverview
	if includeRegs {
		regSlice = allRegs[regStart:min(regStart+regLimit, len(allRegs))]
	}

	out.Profiles = profSlice
	out.Registrations = regSlice
	finalizeOverviewPages(&out, in, len(allProfiles), profStart, profLimit, profilesPartial, len(allRegs), regStart, regLimit, regsPartial, includeRegs)

	if in.ByteBudget <= 0 {
		return out, nil
	}
	if err := boundOverview(&out, in, len(allProfiles), profStart, profLimit, profilesPartial, len(allRegs), regStart, regLimit, regsPartial, includeRegs); err != nil {
		return Overview{}, err
	}
	return out, nil
}

func resolveOverviewPage[T any](
	route CursorRoute,
	cursor string,
	reqLimit int,
	bounded bool,
	filterHash string,
	items []T,
	keyFn func(T) string,
) (start, limit int, err error) {
	total := len(items)
	switch {
	case reqLimit > 0:
		limit = min(reqLimit, MaxOverviewPageLimit)
	case !bounded && cursor == "":
		limit = max(DefaultOverviewPageLimit, total)
	default:
		limit = DefaultOverviewPageLimit
	}
	if cursor == "" {
		return 0, limit, nil
	}
	cur, decErr := DecodePageCursor(cursor, route)
	if decErr != nil {
		return 0, 0, decErr
	}
	if cur.FilterHash != filterHash {
		return 0, limit, nil
	}
	return seekAfterKey(items, cur.LastKey, keyFn), limit, nil
}

func finalizeOverviewPages(
	out *Overview,
	in OverviewInput,
	totalProfiles, profStart, profLimit int,
	profilesPartial bool,
	totalRegs, regStart, regLimit int,
	regsPartial bool,
	includeRegs bool,
) {
	profFilterHash := in.ProfilesFilterHash
	if profFilterHash == "" {
		profFilterHash = in.FilterHash
	}
	regFilterHash := in.RegistrationsFilterHash
	if regFilterHash == "" {
		regFilterHash = in.FilterHash
	}
	if in.IncludeProfiles {
		nextIdx := profStart + len(out.Profiles)
		hasMore := nextIdx < totalProfiles && len(out.Profiles) > 0
		var nextCur string
		if hasMore {
			nextCur = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewProfiles,
				FilterHash: profFilterHash,
				LastKey:    profileSeekKey(out.Profiles[len(out.Profiles)-1]),
			})
			out.Truncated = true
		}
		out.ProfilesPage = &OverviewPage{
			Total:      totalProfiles,
			Limit:      profLimit,
			HasMore:    hasMore,
			NextCursor: nextCur,
			Partial:    profilesPartial,
		}
	}
	if includeRegs {
		nextIdx := regStart + len(out.Registrations)
		hasMore := nextIdx < totalRegs && len(out.Registrations) > 0
		var nextCur string
		if hasMore {
			nextCur = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewRegistrations,
				FilterHash: regFilterHash,
				LastKey:    registrationSeekKey(out.Registrations[len(out.Registrations)-1]),
			})
			out.RegistrationsTruncated = true
			out.Truncated = true
		}
		out.RegistrationsPage = &OverviewPage{
			Total:      totalRegs,
			Limit:      regLimit,
			HasMore:    hasMore,
			NextCursor: nextCur,
			Partial:    regsPartial,
		}
	}
}

func profileSeekKey(p ProfileOverview) string {
	return fmt.Sprintf("%02d\x00%s\x00%s\x00%s", DeliveryUrgencyRank(p.Delivery.Urgency), p.Kind, p.Namespace, p.Name)
}

func registrationSeekKey(r RegistrationOverview) string {
	rank := 3
	if r.Disconnected {
		rank = 0
	} else if r.Delivery != nil {
		switch r.Delivery.Urgency {
		case DeliveryUrgencyCritical:
			rank = 1
		case DeliveryUrgencyWarning:
			rank = 2
		}
	}
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s", rank, r.Ref.Name, r.Ref.Namespace, r.Ref.Kind)
}

func buildProfileOverview(profile *unstructured.Unstructured, d Delivery, rollup DeliveryRollup, profileCtx *ProfileContext) ProfileOverview {
	var tier *int64
	if v, ok := nestedInt64(profile.Object, "spec", "tier"); ok {
		tier = &v
	}

	var labels map[string]string
	if l := profile.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}

	return ProfileOverview{
		Kind:                   profile.GetKind(),
		Namespace:              profile.GetNamespace(),
		Name:                   profile.GetName(),
		UID:                    string(profile.GetUID()),
		ResourceVersion:        profile.GetResourceVersion(),
		Labels:                 labels,
		CreationTimestamp:      formatObjectTimestamp(profile, "creationTimestamp"),
		DeletionTimestamp:      formatObjectTimestamp(profile, "deletionTimestamp"),
		SyncMode:               d.SyncMode,
		ModeNote:               ModeNoteDetail(d.SyncMode),
		Paused:                 d.Paused,
		PauseAnnotationPresent: d.PauseAnnotationPresent,
		PauseState:             d.PauseState,
		ReconciliationLabel:    d.ReconciliationLabel,
		TargetsNotEvaluated:    d.TargetsNotEvaluated,
		Tier:                   tier,
		MaxUpdate:              nestedMaxUpdate(profile.Object),
		DependsOn:              nestedStringSlice(profile.Object, "spec", "dependsOn"),
		Source:                 extractProfileSource(profile),
		SourceSummary:          ExtractSourceSummary(profile),
		Delivery:               rollup,
		ProfileContext:         profileCtx,
		Partial:                rollup.CoverageStatus == RollupCoveragePartial,
	}
}

func compareProfileOverview(a, b ProfileOverview) int {
	return cmp.Or(
		cmp.Compare(DeliveryUrgencyRank(a.Delivery.Urgency), DeliveryUrgencyRank(b.Delivery.Urgency)),
		cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Namespace, b.Namespace),
		cmp.Compare(a.Name, b.Name),
	)
}

func summaryCoversCandidateNamespace(profile *unstructured.Unstructured, targetNS string, summariesRead ScopeRead) bool {
	if profile == nil || targetNS == "" {
		return false
	}
	// A namespaced Profile can only own ClusterSummaries in its own namespace.
	if profile.GetKind() == "Profile" && profile.GetNamespace() != targetNS {
		return true
	}
	return summariesRead.coversNamespace(targetNS)
}

func hasUncoveredFilterTarget(profile *unstructured.Unstructured, filterTargets map[TargetKey]bool, summariesRead ScopeRead) bool {
	for rawKey, enabled := range filterTargets {
		if !enabled {
			continue
		}
		key := normalizeTargetKey(rawKey)
		if !summaryCoversCandidateNamespace(profile, key.Namespace, summariesRead) {
			return true
		}
	}
	return false
}

func preferCAPIRef(candAV, candUID, curAV, curUID string) bool {
	if c := compareAPIVersion(candAV, curAV); c != 0 {
		return c > 0
	}
	if (candUID != "") != (curUID != "") {
		return candUID != ""
	}
	return candUID < curUID
}

func compareAPIVersion(a, b string) int {
	if a == b {
		return 0
	}
	verOf := func(av string) string {
		if _, v, ok := strings.Cut(av, "/"); ok {
			return v
		}
		return av
	}
	if c := version.CompareKubeAwareVersionStrings(verOf(a), verOf(b)); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

// boundOverview enforces the coarse encoded-size guard on an already
// row-capped overview while protecting cursor progress (>= 1 row per non-empty
// section) and destination proof on every returned registration.
func boundOverview(
	out *Overview,
	in OverviewInput,
	totalProfiles, profStart, profLimit int,
	profilesPartial bool,
	totalRegs, regStart, regLimit int,
	regsPartial bool,
	includeRegs bool,
) error {
	for {
		wire, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if len(wire)+1 <= in.ByteBudget {
			return nil
		}
		canShrinkProf := in.IncludeProfiles && len(out.Profiles) > 1
		canShrinkReg := includeRegs && len(out.Registrations) > 1
		if !canShrinkProf && !canShrinkReg {
			return ErrDetailTooLarge
		}
		if canShrinkProf && (!canShrinkReg || len(out.Profiles) >= len(out.Registrations)) {
			out.Profiles = out.Profiles[:len(out.Profiles)/2]
			out.Truncated = true
		} else {
			out.Registrations = out.Registrations[:len(out.Registrations)/2]
			out.RegistrationsTruncated = true
			out.Truncated = true
		}
		out.Partial = true
		finalizeOverviewPages(out, in, totalProfiles, profStart, profLimit, profilesPartial, totalRegs, regStart, regLimit, regsPartial, includeRegs)
	}
}
