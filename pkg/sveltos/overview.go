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
		idx := &evidenceIndex{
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

	var allProfiles []ProfileSummary
	var profilesPartial bool
	if in.IncludeProfiles {
		allProfiles = []ProfileSummary{}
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
			rollup, profileCtx, matched := buildProfileDeliveryRollup(
				p, d, scopedTargets, in.SummariesRead, targetAllowed,
				in.RolloutSveltosClustersRead, in.RolloutCAPIClustersRead,
			)
			if !matched {
				continue
			}

			po := buildProfileOverview(p, d, rollup, profileCtx)
			if rollup.Certainty != DeliveryCertaintyExact {
				po.Partial = true
			}
			allProfiles = append(allProfiles, po)

			if po.Kind == "ClusterProfile" {
				out.Counts.ClusterProfiles++
			} else {
				out.Counts.Profiles++
			}
			if po.Partial {
				profilesPartial = true
				out.Partial = true
			}
		}

		slices.SortFunc(allProfiles, compareProfileOverview)
	}

	var allRegs []RegistrationRow
	var regsPartial bool
	includeRegs := in.IncludeRegistrations || in.IncludeDestinations
	if includeRegs {
		allRegs = buildRegistrationRows(clusterRowsInput{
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

	if in.IncludeProfiles {
		out.Profiles = Page[ProfileSummary]{Items: nonNilSlice(allProfiles[profStart:min(profStart+profLimit, len(allProfiles))]), Total: len(allProfiles)}
		out.ProfilesPartial = profilesPartial
	}
	if includeRegs {
		out.Registrations = Page[RegistrationRow]{Items: nonNilSlice(allRegs[regStart:min(regStart+regLimit, len(allRegs))]), Total: len(allRegs)}
		out.RegistrationsPartial = regsPartial
	}
	finalizeOverviewPages(&out, in, profStart, regStart)

	if in.ByteBudget <= 0 {
		return out, nil
	}
	if err := boundOverview(&out, in, profStart, regStart, includeRegs); err != nil {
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
		limit = max(defaultOverviewPageLimit, total)
	default:
		limit = defaultOverviewPageLimit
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

func finalizeOverviewPages(out *Overview, in OverviewInput, profStart, regStart int) {
	if out.Profiles.Items != nil {
		out.Profiles.NextCursor = overviewNextCursor(out.Profiles, profStart, CursorRouteOverviewProfiles, cmp.Or(in.ProfilesFilterHash, in.FilterHash), profileSeekKey)
	}
	if out.Registrations.Items != nil {
		out.Registrations.NextCursor = overviewNextCursor(out.Registrations, regStart, CursorRouteOverviewRegistrations, cmp.Or(in.RegistrationsFilterHash, in.FilterHash), registrationSeekKey)
	}
}

func overviewNextCursor[T any](page Page[T], start int, route CursorRoute, filterHash string, seekKey func(T) string) string {
	if len(page.Items) == 0 || start+len(page.Items) >= page.Total {
		return ""
	}
	return EncodePageCursor(PageCursor{Route: route, FilterHash: filterHash, LastKey: seekKey(page.Items[len(page.Items)-1])})
}

func profileSeekKey(p ProfileSummary) string {
	return fmt.Sprintf("%02d\x00%s\x00%s\x00%s", deliveryUrgencyRank(p.Delivery.Urgency), p.Kind, p.Namespace, p.Name)
}

func registrationSeekKey(r RegistrationRow) string {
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

func buildProfileOverview(profile *unstructured.Unstructured, d Delivery, rollup DeliveryRollup, profileCtx *scopedRolloutContext) ProfileSummary {
	var tier *int64
	if v, ok := nestedInt64(profile.Object, "spec", "tier"); ok {
		tier = &v
	}

	var labels map[string]string
	if l := profile.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}

	row := ProfileSummary{
		Kind:                   profile.GetKind(),
		Namespace:              profile.GetNamespace(),
		Name:                   profile.GetName(),
		UID:                    string(profile.GetUID()),
		ResourceVersion:        profile.GetResourceVersion(),
		Labels:                 labels,
		CreationTimestamp:      formatObjectTimestamp(profile, "creationTimestamp"),
		DeletionTimestamp:      formatObjectTimestamp(profile, "deletionTimestamp"),
		SyncMode:               d.SyncMode,
		ModeNote:               modeNote(d.SyncMode),
		Paused:                 d.Paused,
		PauseAnnotationPresent: d.PauseAnnotationPresent,
		PauseState:             d.PauseState,
		ReconciliationLabel:    d.ReconciliationLabel,
		TargetsNotEvaluated:    d.TargetsNotEvaluated,
		Tier:                   tier,
		MaxUpdate:              nestedMaxUpdate(profile.Object),
		DependsOn:              nestedStringSlice(profile.Object, "spec", "dependsOn"),
		Source:                 extractProfileSource(profile),

		Delivery: rollup,

		Partial: rollup.Certainty != DeliveryCertaintyExact,
	}
	if profileCtx != nil {
		row.ProfileRolloutHaltedBy = profileCtx.RolloutHaltedBy
		row.ProfileWaitingTargets = profileCtx.WaitingTargets
		row.ProfileTotalTargets = profileCtx.TotalTargets
		row.ProfileRolloutPartial = profileCtx.Partial
	}
	return row
}

func compareProfileOverview(a, b ProfileSummary) int {
	return cmp.Or(
		cmp.Compare(deliveryUrgencyRank(a.Delivery.Urgency), deliveryUrgencyRank(b.Delivery.Urgency)),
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
	profStart, regStart int,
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
		canShrinkProf := in.IncludeProfiles && len(out.Profiles.Items) > 1
		canShrinkReg := includeRegs && len(out.Registrations.Items) > 1
		if !canShrinkProf && !canShrinkReg {
			return ErrDetailTooLarge
		}
		if canShrinkProf && (!canShrinkReg || len(out.Profiles.Items) >= len(out.Registrations.Items)) {
			out.Profiles.Items = out.Profiles.Items[:len(out.Profiles.Items)/2]

		} else {
			out.Registrations.Items = out.Registrations.Items[:len(out.Registrations.Items)/2]

		}
		out.Partial = true
		finalizeOverviewPages(out, in, profStart, regStart)
	}
}
