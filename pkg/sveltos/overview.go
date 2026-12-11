package sveltos

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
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

	// Derive worst state, attention, and lastApplied strictly from matched rows
	// so former cleanup summaries never report as current delivery or attention.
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

type DestinationTarget struct {
	PullMode   bool
	Endpoint   string
	SecretName string
	SecretKey  string
}

// BuildOverview builds compact profile board rows, registration rows, and
// pre-truncation totals for GET /api/sveltos/overview. When in.ByteBudget > 0,
// profiles and registrations are packed in worst-first order within the budget
// (accounting for the trailing newline added by HTTP JSON encoders), Truncated
// is set if any items are omitted, and ErrDetailTooLarge is returned if even
// the envelope alone exceeds the budget.
func BuildOverview(in OverviewInput) (Overview, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}
	out := Overview{
		Context:              in.Context,
		Installed:            in.Installed,
		DestinationsDisabled: in.DestinationsDisabled,
		Coverage:             coverage,
	}

	var evaluated []evaluatedProfile
	if in.IncludeProfiles || in.IncludeRegistrations {
		var regs map[TargetKey]*unstructured.Unstructured
		if in.HasRolloutRegistrations {
			regs = indexRegistrations(in.RolloutRegistrations)
		} else {
			regs = indexRegistrations(in.SveltosClusters, in.CAPIClusters)
		}
		evaluated = evaluateProfiles(in.ClusterProfiles, in.Profiles, in.Summaries, in.SummariesRead, regs, in.Redact)
	}

	var allProfiles []ProfileOverview
	if in.IncludeProfiles {
		allProfiles = []ProfileOverview{}
		for _, ep := range evaluated {
			p, d := ep.profile, ep.delivery

			var scoped *ScopedProfileView
			var projected []TargetSummary
			var projectionPartial bool
			if len(in.FilterTargets) > 0 {
				sv, pts, matched := ProjectProfileForTargets(d, in.FilterTargets)
				uncovered := hasUncoveredFilterTarget(p, in.FilterTargets, in.SummariesRead)
				if !matched && !uncovered {
					continue
				}
				if matched {
					scoped = &sv
					projected = pts
				}
				if uncovered {
					projectionPartial = true
				}
			}

			po := buildProfileOverview(p, d)
			if projectionPartial {
				po.Partial = true
			}
			po.ProjectedTargets = projected
			po.Scoped = scoped
			allProfiles = append(allProfiles, po)

			if po.Kind == "ClusterProfile" {
				out.Counts.ClusterProfiles++
			} else {
				out.Counts.Profiles++
			}
			if po.Counts.Attention > 0 {
				out.Counts.AttentionProfiles++
			}
			if len(po.RolloutHaltedBy) > 0 {
				out.Counts.HaltedRollouts++
			}
			if po.DriftTargets > 0 {
				out.Counts.DriftProfiles++
			}
			if po.Partial {
				out.Partial = true
			}
		}

		slices.SortFunc(allProfiles, compareProfileOverview)
		out.TotalProfiles = len(allProfiles)
	}

	var allRegs []RegistrationOverview
	if in.IncludeRegistrations || in.IncludeDestinations {
		allRegs = buildRegistrationRows(ClusterRowsInput{
			ClusterProfiles:              in.ClusterProfiles,
			Profiles:                     in.Profiles,
			Summaries:                    in.Summaries,
			SveltosClusters:              in.SveltosClusters,
			ClusterProfilesRead:          in.ClusterProfilesRead,
			ProfilesRead:                 in.ProfilesRead,
			SummariesRead:                in.SummariesRead,
			IncludeDestinations:          in.IncludeDestinations,
			DestinationsDisabled:         in.DestinationsDisabled,
			Destinations:                 in.Destinations,
			RegistrationNamespaceAllowed: in.RegistrationNamespaceAllowed,
			Redact:                       in.Redact,
		}, evaluated, in.IncludeRegistrations, in.ResolveDestinations)
		if len(in.FilterTargets) > 0 && in.IncludeRegistrations {
			// Filter before packing: otherwise unrelated registrations can use
			// the byte budget and push a requested target out of the response.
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
		out.TotalRegistrations = len(allRegs)
		out.Counts.Registrations = len(allRegs)
		for _, r := range allRegs {
			if r.Partial {
				out.Partial = true
				break
			}
		}
	}

	for _, cov := range coverage {
		if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.NarrowedBy) > 0) {
			out.Partial = true
			break
		}
	}

	if in.ByteBudget <= 0 {
		out.Profiles = allProfiles
		out.Registrations = allRegs
		return out, nil
	}

	packOverview(&out, allProfiles, allRegs, in.IncludeProfiles, in.IncludeRegistrations || in.IncludeDestinations, in.ByteBudget)
	wire, err := json.Marshal(out)
	if err != nil {
		return Overview{}, err
	}
	if len(wire)+1 > in.ByteBudget {
		return Overview{}, ErrDetailTooLarge
	}
	return out, nil
}

func buildProfileOverview(profile *unstructured.Unstructured, d Delivery) ProfileOverview {
	var tier *int64
	if v, ok := nestedInt64(profile.Object, "spec", "tier"); ok {
		tier = &v
	}

	var labels map[string]string
	if l := profile.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}

	var problems []TargetSummary
	var problemsTruncated bool
	for _, t := range d.Targets {
		if t.Detail.State == StateDelivered {
			continue
		}
		if len(problems) >= MaxProblemTargets {
			problemsTruncated = true
			break
		}
		problems = append(problems, t.Detail.TargetSummary)
	}

	return ProfileOverview{
		Kind:                    profile.GetKind(),
		Namespace:               profile.GetNamespace(),
		Name:                    profile.GetName(),
		UID:                     string(profile.GetUID()),
		ResourceVersion:         profile.GetResourceVersion(),
		Labels:                  labels,
		CreationTimestamp:       formatObjectTimestamp(profile, "creationTimestamp"),
		DeletionTimestamp:       formatObjectTimestamp(profile, "deletionTimestamp"),
		SyncMode:                d.SyncMode,
		ModeNote:                d.ModeNote,
		Paused:                  d.Paused,
		PauseAnnotationPresent:  d.PauseAnnotationPresent,
		PauseState:              d.PauseState,
		ReconciliationLabel:     d.ReconciliationLabel,
		TargetsNotEvaluated:     d.TargetsNotEvaluated,
		Tier:                    tier,
		MaxUpdate:               nestedMaxUpdate(profile.Object),
		DependsOn:               nestedStringSlice(profile.Object, "spec", "dependsOn"),
		Source:                  extractProfileSource(profile),
		Worst:                   d.Worst,
		BoardState:              d.BoardState,
		DeliveryLabel:           d.DeliveryLabel,
		Partial:                 d.Partial,
		Counts:                  d.Counts,
		RolloutHaltedBy:         d.RolloutHaltedBy,
		DriftTargets:            d.DriftTargets,
		HasDrift:                d.HasDrift,
		LastApplied:             d.LastApplied,
		TargetCount:             d.Counts.Total,
		ProblemTargets:          problems,
		ProblemTargetsTruncated: problemsTruncated,
	}
}

func overviewProfileRank(p ProfileOverview) int {
	switch p.BoardState {
	case StateFailed:
		return 0
	case StateConflict:
		return 1
	case StateWouldConflict:
		return 2
	}
	if len(p.RolloutHaltedBy) > 0 {
		return 3
	}
	if p.DriftTargets > 0 {
		return 4
	}
	if p.BoardState == "" {
		return 5 + len(StateOrder) + 1
	}
	return 5 + StateRank(p.BoardState)
}

func compareProfileOverview(a, b ProfileOverview) int {
	return cmp.Or(
		cmp.Compare(overviewProfileRank(a), overviewProfileRank(b)),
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
	_, aVersion := resourceid.SplitAPIVersion(a)
	_, bVersion := resourceid.SplitAPIVersion(b)
	if c := version.CompareKubeAwareVersionStrings(aVersion, bVersion); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

func packOverview(
	out *Overview,
	allProfiles []ProfileOverview,
	allRegs []RegistrationOverview,
	includeProfiles, includeRegs bool,
	budget int,
) {
	// Measure the envelope with worst-case truncation flags and empty requested
	// slices so the final serialized response stays within budget.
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
	// Account for the trailing newline added by the HTTP JSON writer.
	remaining := max(0, budget-len(base)-1)

	var profLens, regLens []int
	var profNeed, regNeed int
	if includeProfiles {
		profLens, profNeed = measureOverviewItems(allProfiles, remaining)
	}
	if includeRegs {
		regLens, regNeed = measureOverviewItems(allRegs, remaining)
	}

	// Reserve half of the payload budget for registrations when both sections
	// exceed it so large profile lists never starve the Clusters view, while
	// letting whichever section needs less donate its unused share to the other.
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
		}
	case includeProfiles:
		profBudget = remaining
	case includeRegs:
		regBudget = remaining
	}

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
				out.Truncated = true
				out.Partial = true
				break
			}
			packedProfiles = append(packedProfiles, allProfiles[i])
			used += delta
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
		for i, reg := range allRegs {
			var itemLen int
			if i < len(regLens) {
				itemLen = regLens[i]
			} else {
				b, err := json.Marshal(reg)
				if err != nil {
					continue
				}
				itemLen = len(b)
			}
			delta := itemLen
			if len(packedRegs) > 0 {
				delta++
			}
			if used+delta > regBudget {
				out.RegistrationsTruncated = true
				out.Truncated = true
				out.Partial = true
				if regBudget-used < 32 {
					break
				}
				continue
			}
			packedRegs = append(packedRegs, reg)
			used += delta
		}
		if len(packedRegs) < len(allRegs) {
			out.RegistrationsTruncated = true
			out.Truncated = true
			out.Partial = true
		}
	}

	out.Profiles = packedProfiles
	out.Registrations = packedRegs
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
