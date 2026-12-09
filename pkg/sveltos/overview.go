package sveltos

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/readreason"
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
// pre-truncation totals, and revision-bound display pages for GET/POST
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
		SessionGen:           in.SessionGen,
		Installed:            in.Installed,
		ExpectedSatisfied:    in.ExpectedSatisfied,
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
		}, evaluated, in.IncludeRegistrations)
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

	profAuthDigest := in.ProfilesAuthDigest
	if profAuthDigest == "" {
		profAuthDigest = in.AuthDigest
	}
	regAuthDigest := in.RegistrationsAuthDigest
	if regAuthDigest == "" {
		regAuthDigest = in.AuthDigest
	}
	profFilterHash := in.ProfilesFilterHash
	if profFilterHash == "" {
		profFilterHash = in.FilterHash
	}
	regFilterHash := in.RegistrationsFilterHash
	if regFilterHash == "" {
		regFilterHash = in.FilterHash
	}

	// Resolve display-page start/limit/reset for profiles and registrations.
	profStart, profLimit, profOrderHash, profReset, err := resolveOverviewPage(
		CursorRouteOverviewProfiles,
		in.ProfilesCursor,
		in.ProfilesLimit,
		in.ByteBudget > 0,
		in.SessionGen,
		profAuthDigest,
		profFilterHash,
		profileOrderKeys(allProfiles),
	)
	if err != nil {
		return Overview{}, err
	}
	regStart, regLimit, regOrderHash, regReset, err := resolveOverviewPage(
		CursorRouteOverviewRegistrations,
		in.RegistrationsCursor,
		in.RegistrationsLimit,
		in.ByteBudget > 0,
		in.SessionGen,
		regAuthDigest,
		regFilterHash,
		registrationOrderKeys(allRegs),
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

	if in.ByteBudget <= 0 {
		out.Profiles = profSlice
		out.Registrations = regSlice
		finalizeOverviewPages(&out, in, len(allProfiles), profStart, profLimit, profOrderHash, profReset, profilesPartial, len(allRegs), regStart, regLimit, regOrderHash, regReset, regsPartial, includeRegs)
		return out, nil
	}

	// Reserve worst-case page envelopes before packing slices into ByteBudget.
	// Only reserve a continuation cursor when packing at least one row could
	// still leave another row behind.
	if in.IncludeProfiles {
		page := &OverviewPage{
			Total:     len(allProfiles),
			Limit:     profLimit,
			PageReset: profReset,
			Revision:  profOrderHash,
			Partial:   profilesPartial,
		}
		if profStart+1 < len(allProfiles) {
			page.HasMore = true
			page.NextCursor = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewProfiles,
				SessionGen: in.SessionGen,
				AuthDigest: profAuthDigest,
				FilterHash: profFilterHash,
				Revision:   profOrderHash,
				NextIndex:  len(allProfiles),
			})
		}
		out.ProfilesPage = page
	}
	if includeRegs {
		page := &OverviewPage{
			Total:     len(allRegs),
			Limit:     regLimit,
			PageReset: regReset,
			Revision:  regOrderHash,
			Partial:   regsPartial,
		}
		if regStart+1 < len(allRegs) {
			page.HasMore = true
			page.NextCursor = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewRegistrations,
				SessionGen: in.SessionGen,
				AuthDigest: regAuthDigest,
				FilterHash: regFilterHash,
				Revision:   regOrderHash,
				NextIndex:  len(allRegs),
			})
		}
		out.RegistrationsPage = page
	}

	if err := packOverview(&out, profSlice, regSlice, in.IncludeProfiles, includeRegs, in.IncludeDestinations && !in.DestinationsDisabled, in.ByteBudget); err != nil {
		return Overview{}, err
	}
	finalizeOverviewPages(&out, in, len(allProfiles), profStart, profLimit, profOrderHash, profReset, profilesPartial, len(allRegs), regStart, regLimit, regOrderHash, regReset, regsPartial, includeRegs)

	wire, err := json.Marshal(out)
	if err != nil {
		return Overview{}, err
	}
	if len(wire)+1 > in.ByteBudget {
		return Overview{}, ErrDetailTooLarge
	}
	return out, nil
}

func resolveOverviewPage(
	route CursorRoute,
	cursor string,
	reqLimit int,
	bounded bool,
	sessionGen, authDigest, filterHash string,
	orderKeys []string,
) (start, limit int, orderHash string, pageReset bool, err error) {
	orderHash = shortDigestHex(orderKeys...)
	total := len(orderKeys)
	switch {
	case reqLimit > 0:
		limit = min(reqLimit, MaxOverviewPageLimit)
	case !bounded && cursor == "":
		limit = max(DefaultOverviewPageLimit, total)
	default:
		limit = DefaultOverviewPageLimit
	}
	if cursor == "" {
		return 0, limit, orderHash, false, nil
	}
	cur, decErr := DecodePageCursor(cursor, route)
	if decErr != nil {
		return 0, 0, "", false, decErr
	}
	if cur.SessionGen != sessionGen ||
		cur.AuthDigest != authDigest || cur.FilterHash != filterHash ||
		cur.Revision != orderHash || cur.NextIndex > total {
		return 0, limit, orderHash, true, nil
	}
	return cur.NextIndex, limit, orderHash, false, nil
}

func finalizeOverviewPages(
	out *Overview,
	in OverviewInput,
	totalProfiles, profStart, profLimit int,
	profOrderHash string,
	profReset, profilesPartial bool,
	totalRegs, regStart, regLimit int,
	regOrderHash string,
	regReset, regsPartial bool,
	includeRegs bool,
) {
	profAuthDigest := in.ProfilesAuthDigest
	if profAuthDigest == "" {
		profAuthDigest = in.AuthDigest
	}
	regAuthDigest := in.RegistrationsAuthDigest
	if regAuthDigest == "" {
		regAuthDigest = in.AuthDigest
	}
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
		hasMore := nextIdx < totalProfiles
		var nextCur string
		if hasMore {
			nextCur = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewProfiles,
				SessionGen: in.SessionGen,
				AuthDigest: profAuthDigest,
				FilterHash: profFilterHash,
				Revision:   profOrderHash,
				NextIndex:  nextIdx,
			})
			out.Truncated = true
		}
		out.ProfilesPage = &OverviewPage{
			Total:      totalProfiles,
			Limit:      profLimit,
			HasMore:    hasMore,
			NextCursor: nextCur,
			PageReset:  profReset,
			Revision:   profOrderHash,
			Partial:    profilesPartial,
		}
	}
	if includeRegs {
		nextIdx := regStart + len(out.Registrations)
		hasMore := nextIdx < totalRegs
		var nextCur string
		if hasMore {
			nextCur = EncodePageCursor(PageCursor{
				Route:      CursorRouteOverviewRegistrations,
				SessionGen: in.SessionGen,
				AuthDigest: regAuthDigest,
				FilterHash: regFilterHash,
				Revision:   regOrderHash,
				NextIndex:  nextIdx,
			})
			out.RegistrationsTruncated = true
			out.Truncated = true
		}
		out.RegistrationsPage = &OverviewPage{
			Total:      totalRegs,
			Limit:      regLimit,
			HasMore:    hasMore,
			NextCursor: nextCur,
			PageReset:  regReset,
			Revision:   regOrderHash,
			Partial:    regsPartial,
		}
	}
}

func profileOrderKeys(profiles []ProfileOverview) []string {
	keys := make([]string, len(profiles))
	for i, p := range profiles {
		keys[i] = p.Kind + "/" + p.Namespace + "/" + p.Name + ":" + p.UID
	}
	return keys
}

func registrationOrderKeys(regs []RegistrationOverview) []string {
	keys := make([]string, len(regs))
	for i, r := range regs {
		keys[i] = TargetAPIKey(r.Ref) + ":" + r.Ref.UID
	}
	return keys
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
		Partial:                d.Partial || rollup.CoverageStatus == RollupCoveragePartial,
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

func packOverview(
	out *Overview,
	allProfiles []ProfileOverview,
	allRegs []RegistrationOverview,
	includeProfiles, includeRegs, includeDestinations bool,
	budget int,
) error {
	// Exclude destination payloads and coverage["destinations"] while sizing
	// base profiles and registrations so include=destinations never displaces
	// a base registration row under the shared byte cap.
	var destCov *resourceapi.Coverage
	if out.Coverage != nil {
		if cov, ok := out.Coverage["destinations"]; ok {
			destCov = cov
			delete(out.Coverage, "destinations")
		}
	}
	baseRegs := allRegs
	var regDests []*DestinationIdentity
	if includeRegs && len(allRegs) > 0 {
		baseRegs = make([]RegistrationOverview, len(allRegs))
		regDests = make([]*DestinationIdentity, len(allRegs))
		for i, r := range allRegs {
			regDests[i] = r.Destination
			r.Destination = nil
			baseRegs[i] = r
		}
	}

	probe := *out
	probe.Truncated = true
	probe.RegistrationsTruncated = true
	probe.Partial = true
	if includeProfiles {
		probe.Profiles = []ProfileOverview{}
	}
	if includeRegs {
		probe.Registrations = []RegistrationOverview{}
	}
	base, _ := json.Marshal(probe)

	// Reserve a fixed share for destinations whenever registrations are included
	// so base packing gets the exact same allowance whether or not
	// include=destinations was requested.
	destReserve := 0
	if includeRegs {
		destReserve = min(budget/4, 256<<10)
	}
	baseBudget := max(0, budget-destReserve)
	remaining := max(0, baseBudget-len(base)-1)

	var profLens, regLens []int
	var profNeed, regNeed int
	if includeProfiles {
		profLens, profNeed = measureOverviewItems(allProfiles, remaining)
	}
	if includeRegs {
		regLens, regNeed = measureOverviewItems(baseRegs, remaining)
	}

	var profBudget, regBudget int
	switch {
	case includeProfiles && includeRegs:
		half := remaining / 2
		switch {
		case profNeed+regNeed <= remaining:
			profBudget, regBudget = remaining, remaining
		case regNeed <= half:
			regBudget = regNeed
			profBudget = remaining - regNeed
		case profNeed <= half:
			profBudget = profNeed
			regBudget = remaining - profNeed
		default:
			regBudget = half
			profBudget = remaining - half
			if len(profLens) > 0 && len(regLens) > 0 && profLens[0]+regLens[0] <= remaining {
				if profLens[0] > profBudget {
					profBudget = profLens[0]
					regBudget = remaining - profBudget
				} else if regLens[0] > regBudget {
					regBudget = regLens[0]
					profBudget = remaining - regBudget
				}
			}
		}
	case includeProfiles:
		profBudget = remaining
	case includeRegs:
		regBudget = remaining
	}

	// Pack a strict contiguous prefix per section so every non-terminal page
	// advances its cursor without skipping or repeating rows. If the first row
	// of a non-empty section cannot fit in its budget, fail explicitly with
	// ErrDetailTooLarge instead of returning a non-advancing cursor.
	var packedProfiles []ProfileOverview
	if includeProfiles {
		packedProfiles = []ProfileOverview{}
		used := 0
		for i, itemLen := range profLens {
			delta := itemLen
			if len(packedProfiles) > 0 {
				delta++
			}
			if used+delta > profBudget {
				if len(packedProfiles) == 0 {
					return ErrDetailTooLarge
				}
				out.Truncated = true
				out.Partial = true
				break
			}
			packedProfiles = append(packedProfiles, allProfiles[i])
			used += delta
		}
		if len(allProfiles) > 0 && len(packedProfiles) == 0 {
			return ErrDetailTooLarge
		}
		if len(packedProfiles) < len(allProfiles) {
			out.Truncated = true
			out.Partial = true
		}
	}

	var packedRegs []RegistrationOverview
	if includeRegs {
		packedRegs = []RegistrationOverview{}
		used := 0
		for i, itemLen := range regLens {
			delta := itemLen
			if len(packedRegs) > 0 {
				delta++
			}
			if used+delta > regBudget {
				if len(packedRegs) == 0 {
					return ErrDetailTooLarge
				}
				out.RegistrationsTruncated = true
				out.Truncated = true
				out.Partial = true
				break
			}
			packedRegs = append(packedRegs, baseRegs[i])
			used += delta
		}
		if len(baseRegs) > 0 && len(packedRegs) == 0 {
			return ErrDetailTooLarge
		}
		if len(packedRegs) < len(baseRegs) {
			out.RegistrationsTruncated = true
			out.Truncated = true
			out.Partial = true
		}
	}

	out.Profiles = packedProfiles
	out.Registrations = packedRegs

	if destCov != nil {
		if out.Coverage == nil {
			out.Coverage = map[string]*resourceapi.Coverage{}
		}
		out.Coverage["destinations"] = destCov
	}

	if includeDestinations && len(packedRegs) > 0 {
		// Attach destinations only within remaining wire headroom without
		// dropping any already-packed registration.
		baseWire, err := json.Marshal(out)
		if err == nil {
			// Reserve bytes for a potential list_too_large destination gap.
			const gapReserve = 128
			headroom := budget - len(baseWire) - 1
			destOmitted := false
			for i := range packedRegs {
				dest := regDests[i]
				if dest == nil {
					continue
				}
				b, err := json.Marshal(dest)
				if err != nil {
					continue
				}
				// ,"destination":<bytes>
				delta := len(`,"destination":`) + len(b)
				if headroom-delta < gapReserve {
					destOmitted = true
					continue
				}
				packedRegs[i].Destination = dest
				headroom -= delta
			}
			if destOmitted {
				if out.Coverage == nil {
					out.Coverage = map[string]*resourceapi.Coverage{}
				}
				cov := out.Coverage["destinations"]
				if cov == nil {
					cov = &resourceapi.Coverage{
						Status: resourceapi.CoveragePartial,
						Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
					}
					out.Coverage["destinations"] = cov
				}
				cov.Status = resourceapi.CoveragePartial
				cov.Gaps = append(cov.Gaps, resourceapi.Gap{
					Code:       readreason.ListTooLarge,
					Namespaces: resourceapi.UnknownNames(),
				})
				out.Partial = true
			}
		}
	}
	return nil
}

func measureOverviewItems[T any](items []T, capBytes int) (itemLens []int, total int) {
	itemLens = make([]int, 0, len(items))
	for _, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		delta := len(b)
		if len(itemLens) > 0 {
			delta++
		}
		itemLens = append(itemLens, len(b))
		total += delta
		if total > capBytes {
			break
		}
	}
	return itemLens, total
}
