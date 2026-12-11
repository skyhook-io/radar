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

// BuildOverview builds compact profile board rows, registration rows, and
// pre-truncation totals for GET /api/sveltos/overview. When in.ByteBudget > 0,
// profiles and registrations are packed in worst-first order within the budget
// and Truncated is set if any items are omitted.
func BuildOverview(in OverviewInput) Overview {
	return BuildOverviewWithDestinations(in, nil)
}

type DestinationTarget struct {
	PullMode   bool
	Endpoint   string
	SecretName string
	SecretKey  string
}

// BuildOverviewWithDestinations resolves destinations only for visible
// registrations, before applying the overview's byte budget.
func BuildOverviewWithDestinations(in OverviewInput, resolve func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity) Overview {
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

	var allProfiles []ProfileOverview
	if in.IncludeProfiles {
		byOwner := indexSummaries(in.Summaries)
		allProfiles = []ProfileOverview{}
		allRaw := make([]*unstructured.Unstructured, 0, len(in.ClusterProfiles)+len(in.Profiles))
		allRaw = append(allRaw, in.ClusterProfiles...)
		allRaw = append(allRaw, in.Profiles...)

		for _, p := range allRaw {
			if !isProfileObject(p) {
				continue
			}
			var owned []*unstructured.Unstructured
			if uid := string(p.GetUID()); uid != "" {
				owned = byOwner[uid]
			}
			d := readDeliveryIndexed(p, owned, in.SummariesRead, in.Redact)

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
			if po.Partial {
				out.Partial = true
			}
		}

		slices.SortFunc(allProfiles, compareProfileOverview)
		out.TotalProfiles = len(allProfiles)
	}

	var allRegs []RegistrationOverview
	if in.IncludeRegistrations || in.IncludeDestinations {
		allRegs = buildRegistrationOverviews(in, resolve)
		out.TotalRegistrations = len(allRegs)
		out.Counts.Registrations = len(allRegs)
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
		return out
	}

	packOverview(&out, allProfiles, allRegs, in.IncludeProfiles, in.IncludeRegistrations || in.IncludeDestinations, in.ByteBudget)
	return out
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

func buildRegistrationOverviews(in OverviewInput, resolve func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity) []RegistrationOverview {
	byKey := make(map[TargetKey]RegistrationOverview)
	var targets map[TargetKey]DestinationTarget
	if resolve != nil && in.IncludeDestinations && !in.DestinationsDisabled {
		targets = make(map[TargetKey]DestinationTarget)
	}

	for _, sc := range in.SveltosClusters {
		if sc == nil {
			continue
		}
		ns := sc.GetNamespace()
		name := sc.GetName()
		if ns == "" || name == "" {
			continue
		}
		if in.RegistrationNamespaceAllowed != nil && !in.RegistrationNamespaceAllowed(ns) {
			continue
		}
		ref := ClusterRef{
			Group:     ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: ns,
			Name:      name,
			UID:       string(sc.GetUID()),
		}
		facts := describeCluster(sc, in.Redact)
		var labels map[string]string
		if l := sc.GetLabels(); len(l) > 0 {
			labels = maps.Clone(l)
		}
		apiVersion := sc.GetAPIVersion()
		if apiVersion == "" {
			apiVersion = ClusterGroup + "/v1beta1"
		}
		reg := RegistrationOverview{
			Ref:                 ref,
			APIVersion:          apiVersion,
			Labels:              labels,
			Ready:               facts.Ready,
			Disconnected:        facts.Disconnected,
			ConnectionStatus:    facts.ConnectionStatus,
			Reason:              facts.FailureMessage,
			KubernetesVersion:   facts.KubernetesVersion,
			Paused:              facts.Paused,
			PullMode:            facts.PullMode,
			AgentLastReportTime: facts.AgentLastReportTime,
			KubeconfigSecret:    facts.KubeconfigSecret,
		}
		byKey[ref.Key()] = reg
		if targets != nil {
			secretName := facts.KubeconfigSecret
			if secretName == "" {
				secretName = name + "-sveltos-kubeconfig"
			}
			targets[ref.Key()] = DestinationTarget{
				PullMode:   facts.PullMode,
				Endpoint:   nestedString(sc.Object, "spec", "workloadIdentity", "endpoint"),
				SecretName: secretName,
				SecretKey:  nestedString(sc.Object, "spec", "kubeconfigKeyName"),
			}
		}
	}

	// Discover CAPI Cluster targets referenced by readable profiles.
	allProfiles := make([]*unstructured.Unstructured, 0, len(in.ClusterProfiles)+len(in.Profiles))
	allProfiles = append(allProfiles, in.ClusterProfiles...)
	allProfiles = append(allProfiles, in.Profiles...)
	for _, p := range allProfiles {
		if !isProfileObject(p) {
			continue
		}
		for _, raw := range nestedSlice(p.Object, "status", "matchingClusters") {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			ref, ok := clusterRefFromMap(m)
			if !ok || ref.Group != CAPIGroup || ref.Kind != "Cluster" || ref.Namespace == "" || ref.Name == "" {
				continue
			}
			if in.RegistrationNamespaceAllowed != nil && !in.RegistrationNamespaceAllowed(ref.Namespace) {
				continue
			}
			key := ref.Key()
			apiVersion, _ := m["apiVersion"].(string)
			if existing, exists := byKey[key]; exists {
				if !preferCAPIRef(apiVersion, ref.UID, existing.APIVersion, existing.Ref.UID) {
					continue
				}
			}
			byKey[key] = RegistrationOverview{
				Ref:        ref,
				APIVersion: apiVersion,
			}
			if targets != nil {
				targets[key] = DestinationTarget{SecretName: ref.Name + "-kubeconfig", SecretKey: "value"}
			}
		}
	}

	destinations := in.Destinations
	if targets != nil {
		destinations = resolve(targets)
	}
	normDests := make(map[TargetKey]DestinationIdentity, len(destinations))
	for key, dest := range destinations {
		normDests[normalizeTargetKey(key)] = dest
	}

	regs := make([]RegistrationOverview, 0, len(byKey))
	for key, reg := range byKey {
		if in.IncludeDestinations && !in.DestinationsDisabled {
			if dest, ok := normDests[key]; ok {
				d := dest
				reg.Destination = &d
			}
		}
		regs = append(regs, reg)
	}

	slices.SortFunc(regs, func(a, b RegistrationOverview) int {
		rank := func(r RegistrationOverview) int {
			if r.Disconnected {
				return 0
			}
			if r.HasDeliveryProblem {
				return 1
			}
			return 2
		}
		return cmp.Or(
			cmp.Compare(rank(a), rank(b)),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
		)
	})
	return regs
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
	probe.Partial = true
	if includeProfiles {
		probe.Profiles = []ProfileOverview{}
	}
	if includeRegs {
		probe.Registrations = []RegistrationOverview{}
	}
	base, _ := json.Marshal(probe)
	used := len(base)

	var packedProfiles []ProfileOverview
	if includeProfiles {
		packedProfiles = []ProfileOverview{}
		for _, p := range allProfiles {
			b, err := json.Marshal(p)
			if err != nil {
				continue
			}
			delta := len(b)
			if len(packedProfiles) > 0 {
				delta++
			}
			if used+delta > budget {
				out.Truncated = true
				out.Partial = true
				break
			}
			packedProfiles = append(packedProfiles, p)
			used += delta
		}
	}

	var packedRegs []RegistrationOverview
	if includeRegs {
		packedRegs = []RegistrationOverview{}
		for _, r := range allRegs {
			b, err := json.Marshal(r)
			if err != nil {
				continue
			}
			delta := len(b)
			if len(packedRegs) > 0 {
				delta++
			}
			if used+delta > budget {
				out.Truncated = true
				out.Partial = true
				break
			}
			packedRegs = append(packedRegs, r)
			used += delta
		}
	}

	out.Profiles = packedProfiles
	out.Registrations = packedRegs
}
