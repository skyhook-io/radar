package sveltos

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// BuildOverview builds display-only profile board rows, registration rows,
// pre-truncation totals, and stable-seek display pages for GET
// /api/sveltos/overview.
func BuildOverview(in OverviewInput) (Overview, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}
	out := Overview{
		Context:              in.Context,
		DestinationsDisabled: in.DestinationsDisabled,
		Coverage:             coverage,
	}

	targetAllowed := in.TargetNamespaceAllowed

	var evaluated []evaluatedProfile
	if in.IncludeProfiles || in.IncludeRegistrations {
		var regs map[TargetKey]*unstructured.Unstructured
		if in.RolloutRegistrations != nil {
			regs = indexRegistrations(in.RolloutRegistrations)
		} else {
			regs = indexRegistrations(in.SveltosClusters, in.CAPIClusters)
		}
		idx := newEvidenceIndex(in.Summaries, in.Reports, nil, regs)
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
		if in.IncludeProfiles {
			readableProfiles := slices.Concat(in.ClusterProfiles, in.Profiles)
			for _, ep := range evaluated {
				for i := range ep.delivery.Targets {
					target := &ep.delivery.Targets[i]
					if target.Detail.State == StateBlocked {
						enrichTargetReason(target, readableProfiles, in.Summaries, idx, in.Redact)
					}
				}
			}
		}
	}

	var allProfiles []ProfileSummary
	var profilesPartial bool
	if in.IncludeProfiles {
		out.Counts = &OverviewCounts{}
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

			po := buildProfileOverview(p, d, rollup, profileCtx, in.Redact)
			allProfiles = append(allProfiles, po)

			if po.Kind == "ClusterProfile" {
				out.Counts.ClusterProfiles++
			} else {
				out.Counts.Profiles++
			}
			if rollup.Certainty != DeliveryCertaintyExact {
				profilesPartial = true
				out.Partial = true
			}
		}

		slices.SortFunc(allProfiles, compareProfileOverview)
	}

	var allRegs []RegistrationRow
	includeRegs := in.IncludeRegistrations || in.IncludeDestinations
	if includeRegs {
		allRegs = buildRegistrationRows(in, evaluated, in.IncludeRegistrations, in.ResolveDestinations)
		for _, r := range allRegs {
			if r.Partial {
				out.Partial = true
				break
			}
		}
	}

	if hasCoverageGap(coverage) {
		out.Partial = true
	}
	regsPartial := hasCoverageGap(map[string]*resourceapi.Coverage{
		"sveltosclusters": coverage["sveltosclusters"],
		"clusters":        coverage["clusters"],
	})
	profilesPartial = profilesPartial || hasCoverageGap(in.ProfilesCoverage)

	profStart, profLimit, err := resolveOverviewPage(
		cursorRouteOverviewProfiles,
		in.ProfilesCursor,
		in.Limit,
		in.ByteBudget > 0,
		in.ProfilesFilterHash,
		allProfiles,
		profileSeekKey,
	)
	if err != nil {
		return Overview{}, err
	}
	regStart, regLimit, err := resolveOverviewPage(
		cursorRouteOverviewRegistrations,
		in.RegistrationsCursor,
		in.Limit,
		in.ByteBudget > 0,
		in.RegistrationsFilterHash,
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
	route cursorRoute,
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
	cur, decErr := decodePageCursor(cursor, route)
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
		out.Profiles.NextCursor = overviewNextCursor(out.Profiles, profStart, cursorRouteOverviewProfiles, in.ProfilesFilterHash, profileSeekKey)
	}
	if out.Registrations.Items != nil {
		out.Registrations.NextCursor = overviewNextCursor(out.Registrations, regStart, cursorRouteOverviewRegistrations, in.RegistrationsFilterHash, registrationSeekKey)
	}
}

func overviewNextCursor[T any](page Page[T], start int, route cursorRoute, filterHash string, seekKey func(T) string) string {
	if len(page.Items) == 0 || start+len(page.Items) >= page.Total {
		return ""
	}
	return encodePageCursor(pageCursor{Route: route, FilterHash: filterHash, LastKey: seekKey(page.Items[len(page.Items)-1])})
}

// Both cursors seek worst first by live status. Rows can move between pages, so clients drain them back to back and the next poll repairs skips or repeats.
func profileSeekKey(p ProfileSummary) string {
	return fmt.Sprintf("%02d\x00%s\x00%s\x00%s", DeliveryBucketRank(p.Delivery.Bucket), p.Kind, p.Namespace, p.Name)
}

func registrationSeekKey(r RegistrationRow) string {
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s", registrationSortRank(r), r.Ref.Name, r.Ref.Namespace, r.Ref.Kind)
}

func registrationSortRank(r RegistrationRow) int {
	if registrationNotConnected(r.ConnectionStatus, r.Ready) {
		return 0
	}
	if r.Delivery != nil {
		switch r.Delivery.Bucket {
		case DeliveryBucketFailed:
			return 1
		case DeliveryBucketWarning:
			return 2
		}
	}
	return 3
}

func hasCoverageGap(coverage map[string]*resourceapi.Coverage) bool {
	for _, cov := range coverage {
		if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.Gaps) > 0 || len(cov.NarrowedBy) > 0) {
			return true
		}
	}
	return false
}

func buildProfileOverview(profile *unstructured.Unstructured, d delivery, rollup DeliveryRollup, profileCtx *ProfileRollout, redact func(string) string) ProfileSummary {
	var tier *int64
	if v, ok := nestedInt64(profile.Object, "spec", "tier"); ok {
		tier = &v
	}

	var labels map[string]string
	if l := profile.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}

	return ProfileSummary{
		Kind:                   profile.GetKind(),
		Namespace:              profile.GetNamespace(),
		Name:                   profile.GetName(),
		UID:                    string(profile.GetUID()),
		ResourceVersion:        profile.GetResourceVersion(),
		Generation:             profile.GetGeneration(),
		Labels:                 labels,
		CreationTimestamp:      formatObjectTimestamp(profile, "creationTimestamp"),
		DeletionTimestamp:      formatObjectTimestamp(profile, "deletionTimestamp"),
		SyncMode:               d.SyncMode,
		ModeNote:               modeNote(d.SyncMode),
		Paused:                 d.Paused,
		PauseAnnotationPresent: d.PauseAnnotationPresent,
		PauseState:             d.PauseState,
		SuspensionReason:       clipDiagnostic(redact, nestedString(profile.Object, "status", "suspensionReason"), maxDiagnosticBytes),
		ReconciliationLabel:    d.ReconciliationLabel,
		TargetsNotEvaluated:    d.TargetsNotEvaluated,
		Tier:                   tier,
		MaxUpdate:              nestedMaxUpdate(profile.Object),
		DependsOn:              nestedStringSlice(profile.Object, "spec", "dependsOn"),
		Source:                 extractProfileSource(profile, redact),

		ProfileRollout: profileCtx,
		Delivery:       rollup,
	}
}

func compareProfileOverview(a, b ProfileSummary) int {
	return cmp.Or(
		cmp.Compare(DeliveryBucketRank(a.Delivery.Bucket), DeliveryBucketRank(b.Delivery.Bucket)),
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
		finalizeOverviewPages(out, in, profStart, regStart)
	}
}
