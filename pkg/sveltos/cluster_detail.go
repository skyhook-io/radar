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
)

// ReadRegistrationConnection evaluates the single connection verdict for a
// SveltosCluster or CAPI Cluster registration. A nil object or a CAPI Cluster
// (which carries no Sveltos connection status) yields an unknown verdict
// (Ready == nil, Connected == false, Disconnected == false).
func ReadRegistrationConnection(reg *unstructured.Unstructured) RegistrationConnection {
	return readRegistrationConnection(reg, nil)
}

func readRegistrationConnection(reg *unstructured.Unstructured, redact func(string) string) RegistrationConnection {
	if !isSveltosClusterObject(reg) {
		return RegistrationConnection{}
	}
	connStatus := nestedString(reg.Object, "status", "connectionStatus")
	failMsg := nestedString(reg.Object, "status", "failureMessage")

	// Sveltos omits ready=false when serializing status; infer false when a failureMessage is present.
	var ready *bool
	if v, ok := nestedBool(reg.Object, "status", "ready"); ok {
		ready = &v
	} else if failMsg != "" {
		v := false
		ready = &v
	}
	disconnected := connStatus == "Down" || (ready != nil && !*ready)
	connected := ready != nil && *ready && !disconnected
	outConnStatus := connStatus
	if redact != nil && outConnStatus != "" {
		outConnStatus = redact(outConnStatus)
	}

	return RegistrationConnection{
		Ready:            ready,
		Connected:        connected,
		Disconnected:     disconnected,
		ConnectionStatus: outConnStatus,
		Reason:           clipDiagnostic(redact, failMsg, MaxDiagnosticBytes),
	}
}

type evaluatedProfile struct {
	profile  *unstructured.Unstructured
	delivery Delivery
}

type clusterProfileEntry struct {
	profile   *unstructured.Unstructured
	delivery  Delivery
	target    TargetDelivery
	apiVer    string
	targetRef ClusterRef
}

// BuildClusterRows constructs sorted RegistrationOverview rows with per-cluster
// delivery rollups across readable SveltosCluster registrations and
// profile-referenced targets (both SveltosCluster and CAPI Cluster).
func BuildClusterRows(in ClusterRowsInput) []RegistrationOverview {
	regs := indexRegistrations(in.SveltosClusters, in.CAPIClusters)
	targetAllowed := in.TargetNamespaceAllowed
	if targetAllowed == nil && in.DisplayNamespaceAllowed == nil {
		targetAllowed = in.RegistrationNamespaceAllowed
	}
	evaluated := evaluateProfiles(
		in.ClusterProfiles, in.Profiles, in.Summaries, in.Reports,
		in.SummariesRead, regs, targetAllowed, in.DisplayNamespaceAllowed,
		in.RolloutSveltosClustersRead, in.RolloutCAPIClustersRead,
		in.Redact,
	)
	return buildRegistrationRows(in, evaluated, true)
}

func evaluateProfiles(
	clusterProfiles, profiles, summaries, reports []*unstructured.Unstructured,
	summariesRead ScopeRead,
	regs map[TargetKey]*unstructured.Unstructured,
	callerAllowed func(ns string) bool,
	displayAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
	redact func(string) string,
) []evaluatedProfile {
	idx := &EvidenceIndex{
		SummariesByOwner: indexSummaries(summaries),
		Registrations:    regs,
	}
	if len(reports) > 0 {
		idx.ReportsByOwner = indexReports(reports)
	}
	return evaluateProfilesIndexed(clusterProfiles, profiles, idx, summariesRead, callerAllowed, displayAllowed, rolloutSCRead, rolloutCAPIRead, redact)
}

func evaluateProfilesIndexed(
	clusterProfiles, profiles []*unstructured.Unstructured,
	idx *EvidenceIndex,
	summariesRead ScopeRead,
	callerAllowed func(ns string) bool,
	displayAllowed func(ns string) bool,
	rolloutSCRead ScopeRead,
	rolloutCAPIRead ScopeRead,
	redact func(string) string,
) []evaluatedProfile {
	out := make([]evaluatedProfile, 0, len(clusterProfiles)+len(profiles))
	for _, list := range [][]*unstructured.Unstructured{clusterProfiles, profiles} {
		for _, p := range list {
			if !isProfileObject(p) {
				continue
			}
			out = append(out, evaluatedProfile{
				profile: p,
				delivery: readDeliveryIndexed(
					p, idx.OwnedSummaries(p), idx.OwnedReports(p),
					summariesRead, idx.Registrations, callerAllowed, displayAllowed,
					rolloutSCRead, rolloutCAPIRead, redact,
				),
			})
		}
	}
	return out
}

func registrationFromSveltosCluster(sc *unstructured.Unstructured, redact func(string) string) RegistrationOverview {
	ns := sc.GetNamespace()
	name := sc.GetName()
	ref := ClusterRef{
		Group:     ClusterGroup,
		Kind:      "SveltosCluster",
		Namespace: ns,
		Name:      name,
		UID:       string(sc.GetUID()),
	}
	facts := describeCluster(sc, redact)
	var labels map[string]string
	if l := sc.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}
	apiVersion := sc.GetAPIVersion()
	if apiVersion == "" {
		apiVersion = ClusterGroup + "/v1beta1"
	}
	return RegistrationOverview{
		Ref:                 ref,
		APIVersion:          apiVersion,
		Labels:              labels,
		Registered:          true,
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
}

func registrationFromCAPICluster(target ClusterRef, capiObj *unstructured.Unstructured) RegistrationOverview {
	reg := RegistrationOverview{
		Ref: target,
	}
	if !isCAPIClusterObject(capiObj) {
		return reg
	}
	reg.APIVersion = capiObj.GetAPIVersion()
	if uid := string(capiObj.GetUID()); uid != "" {
		reg.Ref.UID = uid
	}
	if l := capiObj.GetLabels(); len(l) > 0 {
		reg.Labels = maps.Clone(l)
	}
	if paused, ok := nestedBool(capiObj.Object, "spec", "paused"); ok && paused {
		reg.Paused = true
	} else if _, hasAnn := capiObj.GetAnnotations()[CAPIPauseAnnotation]; hasAnn {
		reg.Paused = true
	}
	return reg
}

func buildRegistrationRows(in ClusterRowsInput, evaluated []evaluatedProfile, withRollups bool) []RegistrationOverview {
	byKey := make(map[TargetKey]RegistrationOverview)
	normDests := make(map[TargetKey]DestinationIdentity, len(in.Destinations))
	for k, v := range in.Destinations {
		normDests[normalizeTargetKey(k)] = v
	}

	liveRegs := make(map[TargetKey]*unstructured.Unstructured, len(in.SveltosClusters)+len(in.CAPIClusters))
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
		reg := registrationFromSveltosCluster(sc, in.Redact)
		byKey[reg.Ref.Key()] = reg
		liveRegs[reg.Ref.Key()] = sc
	}

	for _, cc := range in.CAPIClusters {
		if !isCAPIClusterObject(cc) {
			continue
		}
		ns := cc.GetNamespace()
		name := cc.GetName()
		if ns == "" || name == "" {
			continue
		}
		if in.RegistrationNamespaceAllowed != nil && !in.RegistrationNamespaceAllowed(ns) {
			continue
		}
		ref := ClusterRef{
			Group:     CAPIGroup,
			Kind:      "Cluster",
			Namespace: ns,
			Name:      name,
			UID:       string(cc.GetUID()),
		}
		reg := registrationFromCAPICluster(ref, cc)
		byKey[reg.Ref.Key()] = reg
		liveRegs[reg.Ref.Key()] = cc
	}

	var byTarget map[TargetKey][]clusterProfileEntry
	var staleMismatch map[TargetKey]bool
	if withRollups {
		byTarget = make(map[TargetKey][]clusterProfileEntry)
		staleMismatch = make(map[TargetKey]bool)
		for _, ep := range evaluated {
			rawAPIVersions := matchingClusterAPIVersions(ep.profile)
			for _, td := range ep.delivery.Targets {
				ref := td.Detail.Ref
				if !isValidClusterTarget(ref) {
					continue
				}
				if in.RegistrationNamespaceAllowed != nil && !in.RegistrationNamespaceAllowed(ref.Namespace) {
					continue
				}
				key := ref.Key()
				resolved := ResolveRegistration(ref, liveRegs)
				if td.Detail.StaleRegistration || resolved.UIDMismatch {
					staleMismatch[key] = true
					continue
				}
				apiVersion := rawAPIVersions[key]
				byTarget[key] = append(byTarget[key], clusterProfileEntry{
					profile:   ep.profile,
					delivery:  ep.delivery,
					target:    td,
					apiVer:    apiVersion,
					targetRef: ref,
				})
				existing, exists := byKey[key]
				if !exists {
					byKey[key] = RegistrationOverview{
						Ref:        ref,
						APIVersion: apiVersion,
					}
				} else if !existing.Registered && ref.Group == CAPIGroup && ref.Kind == "Cluster" {
					if preferCAPIRef(apiVersion, ref.UID, existing.APIVersion, existing.Ref.UID) {
						existing.Ref = ref
						existing.APIVersion = apiVersion
						byKey[key] = existing
					}
				}
			}
		}
	} else {
		// Lightweight destinations mode: discover CAPI Cluster targets from readable profiles.
		for _, list := range [][]*unstructured.Unstructured{in.ClusterProfiles, in.Profiles} {
			for _, p := range list {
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
				}
			}
		}
	}

	var globalUnevaluated int
	var nsUnevaluated map[string]int
	if withRollups {
		nsUnevaluated = make(map[string]int)
		for _, ep := range evaluated {
			if !ep.delivery.TargetsNotEvaluated {
				continue
			}
			if ep.profile.GetKind() == "ClusterProfile" {
				globalUnevaluated++
			} else if ns := ep.profile.GetNamespace(); ns != "" {
				nsUnevaluated[ns]++
			}
		}
	}

	regs := make([]RegistrationOverview, 0, len(byKey))
	for key, reg := range byKey {
		if withRollups {
			entries := byTarget[key]
			sortClusterProfileEntries(entries)
			unevaluated := globalUnevaluated + nsUnevaluated[reg.Ref.Namespace]
			applyClusterRollup(&reg, entries, in.ClusterProfilesRead, in.ProfilesRead, in.SummariesRead, unevaluated, staleMismatch[key])
		}
		if in.IncludeDestinations && !in.DestinationsDisabled {
			if dest, ok := normDests[key]; ok {
				d := dest
				reg.Destination = &d
			}
		}
		regs = append(regs, reg)
	}

	slices.SortFunc(regs, compareRegistrationOverview)
	return regs
}

func matchingClusterAPIVersions(profile *unstructured.Unstructured) map[TargetKey]string {
	out := make(map[TargetKey]string)
	for _, raw := range nestedSlice(profile.Object, "status", "matchingClusters") {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ref, ok := clusterRefFromMap(m)
		if !ok {
			continue
		}
		if av, _ := m["apiVersion"].(string); av != "" {
			out[ref.Key()] = av
		}
	}
	return out
}

func sortClusterProfileEntries(entries []clusterProfileEntry) {
	slices.SortFunc(entries, func(a, b clusterProfileEntry) int {
		return cmp.Or(
			cmp.Compare(StateRank(a.target.Detail.State), StateRank(b.target.Detail.State)),
			cmp.Compare(a.profile.GetName(), b.profile.GetName()),
			cmp.Compare(a.profile.GetKind(), b.profile.GetKind()),
			cmp.Compare(a.profile.GetNamespace(), b.profile.GetNamespace()),
		)
	})
}

func applyClusterRollup(
	reg *RegistrationOverview,
	entries []clusterProfileEntry,
	cpRead, pRead, sumRead ScopeRead,
	unevaluatedProfiles int,
	staleMismatch bool,
) {
	ns := reg.Ref.Namespace
	profilesPartial := !cpRead.ClusterComplete || !pRead.coversNamespace(ns)
	summariesGap := !sumRead.coversNamespace(ns)

	var anyRolloutUnverified bool
	for _, e := range entries {
		if e.target.Detail.RolloutPositionUnverified {
			anyRolloutUnverified = true
		}
	}

	reg.ProfileCount = len(entries)
	reg.ProfilesPartial = profilesPartial
	reg.UnevaluatedProfiles = unevaluatedProfiles
	reg.Partial = profilesPartial || staleMismatch || (len(entries) > 0 && (summariesGap || anyRolloutUnverified))
	rollup, healthEligible := BuildRegistrationDeliveryRollup(entries, reg.Partial, profilesPartial, unevaluatedProfiles)
	reg.HealthEligibleProfiles = healthEligible
	reg.Delivery = &rollup
}

func compareRegistrationOverview(a, b RegistrationOverview) int {
	rank := func(r RegistrationOverview) int {
		if r.Disconnected {
			return 0
		}
		if r.Delivery != nil {
			switch r.Delivery.Urgency {
			case DeliveryUrgencyCritical:
				return 1
			case DeliveryUrgencyWarning:
				return 2
			}
		}
		return 3
	}
	return cmp.Or(
		cmp.Compare(rank(a), rank(b)),
		cmp.Compare(a.Ref.Name, b.Ref.Name),
		cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
		cmp.Compare(a.Ref.Kind, b.Ref.Kind),
	)
}

// BuildClusterDetail constructs the single-cluster detail response with its
// registration connection verdict, worst-first targeting profiles evaluated via
// ReadDeliveryWithOptions, per-kind coverage, bounded metadata, and an encoded-byte budget
// check.
func BuildClusterDetail(in ClusterDetailInput) (ClusterDetail, error) {
	detail, _, err := buildClusterDetail(in)
	return detail, err
}

func buildClusterDetail(in ClusterDetailInput) (ClusterDetail, int, error) {
	coverage := in.Coverage
	if coverage == nil {
		coverage = map[string]*resourceapi.Coverage{}
	}

	budget := in.ByteBudget
	if budget <= 0 {
		budget = DefaultByteBudget
	} else if budget < MinByteBudget {
		budget = MinByteBudget
	}

	ctx := truncateDiagnostic(in.Context, MaxDiagnosticBytes)
	target := in.Target
	if target.Group == "" {
		k := normalizeTargetKey(target.Key())
		target.Group = k.Group
	}

	var reg RegistrationOverview
	switch {
	case isSveltosClusterObject(in.Registration):
		reg = registrationFromSveltosCluster(in.Registration, in.Redact)
	case isCAPIClusterObject(in.Registration):
		reg = registrationFromCAPICluster(target, in.Registration)
	default:
		reg = RegistrationOverview{
			Ref:               target,
			RegistrationState: in.RegistrationState,
		}
	}

	var envelopeTruncated []string
	if len(reg.Labels) > 0 {
		var cut bool
		reg.Labels, cut = capStringMap(reg.Labels, MaxEnvelopeLabels, maxSpecStringBytes)
		if cut {
			envelopeTruncated = append(envelopeTruncated, "registration.labels")
		}
	}
	reg.KubernetesVersion = truncateDiagnostic(reg.KubernetesVersion, maxSpecStringBytes)
	reg.KubeconfigSecret = truncateDiagnostic(reg.KubeconfigSecret, maxSpecStringBytes)

	targetKey := reg.Ref.Key()
	rolloutReg := in.Registration
	if in.HasRolloutRegistration {
		rolloutReg = in.RolloutRegistration
	}
	var regLists [][]*unstructured.Unstructured
	if len(in.RolloutRegistrations) > 0 {
		regLists = append(regLists, in.RolloutRegistrations)
	}
	if rolloutReg != nil {
		regLists = append(regLists, []*unstructured.Unstructured{rolloutReg})
	}
	rolloutRegs := indexRegistrations(regLists...)
	evaluated := evaluateProfiles(
		in.ClusterProfiles, in.Profiles, in.Summaries, in.Reports,
		in.SummariesRead, rolloutRegs, in.TargetNamespaceAllowed, nil,
		in.RolloutSveltosClustersRead, in.RolloutCAPIClustersRead, in.Redact,
	)
	var liveRegMap map[TargetKey]*unstructured.Unstructured
	if in.Registration != nil {
		liveRegMap = indexRegistrations([]*unstructured.Unstructured{in.Registration})
	}
	var entries []clusterProfileEntry
	var nonTargetingEvaluated []evaluatedProfile
	var unevaluatedCount int
	var staleMismatch bool
	for _, ep := range evaluated {
		if ep.delivery.TargetsNotEvaluated &&
			(ep.profile.GetKind() == "ClusterProfile" || ep.profile.GetNamespace() == reg.Ref.Namespace) {
			unevaluatedCount++
		}
		matched := false
		for _, td := range ep.delivery.Targets {
			if td.Detail.Ref.Key() == targetKey {
				resolved := ResolveRegistration(td.Detail.Ref, liveRegMap)
				if td.Detail.StaleRegistration || resolved.UIDMismatch {
					staleMismatch = true
					break
				}
				entries = append(entries, clusterProfileEntry{
					profile:   ep.profile,
					delivery:  ep.delivery,
					target:    td,
					targetRef: td.Detail.Ref,
				})
				matched = true
				break
			}
		}
		if !matched {
			nonTargetingEvaluated = append(nonTargetingEvaluated, ep)
		}
	}

	sortClusterProfileEntries(entries)
	applyClusterRollup(&reg, entries, in.ClusterProfilesRead, in.ProfilesRead, in.SummariesRead, unevaluatedCount, staleMismatch)

	allTargeting := make([]ClusterProfileTargeting, 0, len(entries))
	for _, e := range entries {
		d := e.target.Detail
		allTargeting = append(allTargeting, ClusterProfileTargeting{
			Kind:                      e.profile.GetKind(),
			Namespace:                 e.profile.GetNamespace(),
			Name:                      e.profile.GetName(),
			UID:                       string(e.profile.GetUID()),
			SyncMode:                  e.delivery.SyncMode,
			StopMatchingBehavior:      d.StopMatchingBehavior,
			Paused:                    e.delivery.Paused,
			State:                     d.State,
			Cleaning:                  d.Cleaning,
			Historical:                d.Historical,
			RolloutPosition:           d.RolloutPosition,
			RolloutPositionUnverified: d.RolloutPositionUnverified,
			HasDrift:                  d.HasDrift,
			DriftReconciled:           d.DriftReconciled,
			Reason:                    d.Reason,
			LastApplied:               d.LastApplied,
			LastAttemptTime:           d.LastAttemptTime,
			SummaryRef:                d.SummaryRef,
		})
	}

	var targetIdx *clusterTargetingIndex
	var siblingVisits int
	if in.IncludeNonTargeting || in.IncludeTargetingExplanations {
		explainReg := in.Registration
		if in.ExplainRegistrationUnreadable {
			explainReg = nil
		}
		targetIdx = newClusterTargetingIndex(
			reg.Ref,
			explainReg,
			in.ClusterProfiles,
			in.Profiles,
			in.ClusterSets,
			in.Sets,
		)
		siblingVisits = targetIdx.siblingVisits
	}

	scopesForProfile := func(p *unstructured.Unstructured) (setScopeRead, siblingScopeRead bool) {
		if p.GetKind() == "Profile" {
			ns := p.GetNamespace()
			return in.SetsRead.coversNamespace(ns), in.ProfilesRead.coversNamespace(ns)
		}
		return in.ClusterSetsRead.ClusterComplete, in.ClusterProfilesRead.ClusterComplete
	}

	recordedForNonTargeting := func(ep evaluatedProfile) RecordedTargeting {
		if ep.delivery.Paused && !hasNonNilField(ep.profile.Object, "status", "matchingClusters") {
			return RecordedNotEvaluated
		}
		return RecordedNoMatch
	}

	type compactNonTargetingCandidate struct {
		ep      evaluatedProfile
		kind    string
		ns      string
		name    string
		compact compactTargetingOutcome
	}

	var nonTargetingPage []NonTargetingProfile
	var nonTargetingTotal, ntOffset, ntLimit, ntStart int
	if in.IncludeNonTargeting {
		ntOffset = max(in.NonTargetingOffset, 0)
		ntLimit = in.NonTargetingLimit
		if ntLimit <= 0 {
			ntLimit = DefaultTargetsLimit
		} else if ntLimit > MaxTargetsLimit {
			ntLimit = MaxTargetsLimit
		}
		needle := strings.ToLower(strings.TrimSpace(in.NonTargetingQuery))
		candidates := make([]compactNonTargetingCandidate, 0, len(nonTargetingEvaluated))
		for _, ep := range nonTargetingEvaluated {
			name := ep.profile.GetName()
			ns := ep.profile.GetNamespace()
			kind := ep.profile.GetKind()
			if needle != "" && !profileMatchesQuery(kind, ns, name, needle) {
				continue
			}
			setScopeRead, siblingScopeRead := scopesForProfile(ep.profile)
			rec := recordedForNonTargeting(ep)
			candidates = append(candidates, compactNonTargetingCandidate{
				ep:      ep,
				kind:    kind,
				ns:      ns,
				name:    name,
				compact: targetIdx.explainCompact(ep.profile, &rec, setScopeRead, siblingScopeRead),
			})
		}
		slices.SortFunc(candidates, func(a, b compactNonTargetingCandidate) int {
			return cmp.Or(
				cmp.Compare(nonTargetingRankCompact(a.compact), nonTargetingRankCompact(b.compact)),
				cmp.Compare(a.name, b.name),
				cmp.Compare(a.kind, b.kind),
				cmp.Compare(a.ns, b.ns),
			)
		})
		nonTargetingTotal = len(candidates)
		ntStart = min(ntOffset, nonTargetingTotal)
		pageCandidates := candidates[ntStart:min(ntStart+ntLimit, nonTargetingTotal)]
		nonTargetingPage = make([]NonTargetingProfile, 0, len(pageCandidates))
		for _, cand := range pageCandidates {
			setScopeRead, siblingScopeRead := scopesForProfile(cand.ep.profile)
			nonTargetingPage = append(nonTargetingPage, NonTargetingProfile{
				Kind:        cand.kind,
				Namespace:   cand.ns,
				Name:        cand.name,
				UID:         string(cand.ep.profile.GetUID()),
				SyncMode:    cand.ep.delivery.SyncMode,
				Paused:      cand.ep.delivery.Paused,
				Explanation: targetIdx.explainFull(cand.ep.profile, nil, nil, setScopeRead, siblingScopeRead, in.Redact),
			})
		}
	}

	var disagreementsSample []NonTargetingProfile
	var disagreementsTotal int
	var disagreementsTruncated bool
	var disagreementsLowerBound bool
	if in.IncludeTargetingExplanations {
		sampleLimit := in.TargetingDisagreementsLimit
		if sampleLimit <= 0 {
			sampleLimit = MaxExplainTargets
		}
		recMatch := RecordedMatch
		var recordedDisagreements []clusterProfileEntry
		for _, e := range entries {
			setScopeRead, siblingScopeRead := scopesForProfile(e.profile)
			if targetIdx.explainCompact(e.profile, &recMatch, setScopeRead, siblingScopeRead).disagreement {
				recordedDisagreements = append(recordedDisagreements, e)
			}
		}
		var unrecordedDisagreements []evaluatedProfile
		for _, ep := range nonTargetingEvaluated {
			setScopeRead, siblingScopeRead := scopesForProfile(ep.profile)
			rec := recordedForNonTargeting(ep)
			if targetIdx.explainCompact(ep.profile, &rec, setScopeRead, siblingScopeRead).disagreement {
				unrecordedDisagreements = append(unrecordedDisagreements, ep)
			}
		}
		slices.SortFunc(unrecordedDisagreements, func(a, b evaluatedProfile) int {
			return cmp.Or(
				cmp.Compare(a.profile.GetName(), b.profile.GetName()),
				cmp.Compare(a.profile.GetKind(), b.profile.GetKind()),
				cmp.Compare(a.profile.GetNamespace(), b.profile.GetNamespace()),
			)
		})
		disagreementsTotal = len(recordedDisagreements) + len(unrecordedDisagreements)
		disagreementsTruncated = disagreementsTotal > sampleLimit
		disagreementsSample = make([]NonTargetingProfile, 0, min(disagreementsTotal, sampleLimit))
		for _, e := range recordedDisagreements {
			if len(disagreementsSample) >= sampleLimit {
				break
			}
			setScopeRead, siblingScopeRead := scopesForProfile(e.profile)
			ts := e.target.Detail.TargetSummary
			disagreementsSample = append(disagreementsSample, NonTargetingProfile{
				Kind:        e.profile.GetKind(),
				Namespace:   e.profile.GetNamespace(),
				Name:        e.profile.GetName(),
				UID:         string(e.profile.GetUID()),
				SyncMode:    e.delivery.SyncMode,
				Paused:      e.delivery.Paused,
				Explanation: targetIdx.explainFull(e.profile, e.target.Summary, &ts, setScopeRead, siblingScopeRead, in.Redact),
			})
		}
		for _, ep := range unrecordedDisagreements {
			if len(disagreementsSample) >= sampleLimit {
				break
			}
			setScopeRead, siblingScopeRead := scopesForProfile(ep.profile)
			disagreementsSample = append(disagreementsSample, NonTargetingProfile{
				Kind:        ep.profile.GetKind(),
				Namespace:   ep.profile.GetNamespace(),
				Name:        ep.profile.GetName(),
				UID:         string(ep.profile.GetUID()),
				SyncMode:    ep.delivery.SyncMode,
				Paused:      ep.delivery.Paused,
				Explanation: targetIdx.explainFull(ep.profile, nil, nil, setScopeRead, siblingScopeRead, in.Redact),
			})
		}
		disagreementsLowerBound = targetingDisagreementsInputIncomplete(in, reg.Ref.Namespace, coverage)
	}

	partial := reg.Partial
	if in.IncludeApplied && in.Configuration == nil && !in.ConfigurationRead.coversNamespace(reg.Ref.Namespace) {
		partial = true
	}
	for _, cov := range coverage {
		if cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.Gaps) > 0 || len(cov.NarrowedBy) > 0) {
			partial = true
			break
		}
	}

	var allApplied []AppliedGroup
	var appliedTruncated bool
	var appliedState AppliedState
	var appliedUnavailableCode readreason.Code
	if in.IncludeApplied {
		switch {
		case in.Configuration != nil:
			appliedState = AppliedStateRecorded
			rawGroups := ReadAppliedGroups(in.Configuration)
			summaryByProfile := make(map[appliedProfileKey]*unstructured.Unstructured, len(entries))
			for _, e := range entries {
				summaryByProfile[appliedProfileKey{e.profile.GetKind(), e.profile.GetNamespace(), e.profile.GetName()}] = e.target.Summary
			}
			for i := range rawGroups {
				pk := appliedProfileKey{rawGroups[i].Kind, rawGroups[i].Namespace, rawGroups[i].Name}
				if AppliedGroupPredatesRegistration(in.Registration, in.Configuration, summaryByProfile[pk], rawGroups[i]) {
					rawGroups[i].Historical = true
					partial = true
				}
			}
			allApplied, appliedTruncated = boundClusterAppliedGroups(
				rawGroups,
				MaxClusterAppliedResources,
				MaxClusterAppliedCharts,
				in.Redact,
			)
		case in.ConfigurationRead.coversNamespace(reg.Ref.Namespace):
			appliedState = AppliedStateNoConfiguration
			allApplied = []AppliedGroup{}
		default:
			appliedState = AppliedStateUnavailable
			appliedUnavailableCode = in.ConfigurationRead.gapCodeFor(reg.Ref.Namespace, coverage["clusterconfigurations"])
			allApplied = []AppliedGroup{}
		}
	}

	detail := ClusterDetail{
		Context:                                 ctx,
		Registration:                            reg,
		Profiles:                                []ClusterProfileTargeting{},
		ProfilesTotal:                           len(allTargeting),
		NonTargetingTotal:                       nonTargetingTotal,
		Offset:                                  ntOffset,
		Limit:                                   ntLimit,
		AppliedState:                            appliedState,
		AppliedUnavailableCode:                  appliedUnavailableCode,
		AppliedTruncated:                        appliedTruncated,
		EnvelopeTruncated:                       envelopeTruncated,
		Partial:                                 partial,
		Coverage:                                coverage,
		TargetingDisagreements:                  disagreementsSample,
		TargetingDisagreementsTotal:             disagreementsTotal,
		TargetingDisagreementsTruncated:         disagreementsTruncated,
		TargetingDisagreementsTotalIsLowerBound: disagreementsLowerBound,
	}

	packClusterDetail(&detail, allTargeting, nonTargetingPage, ntStart, nonTargetingTotal, in.IncludeNonTargeting, allApplied, in.IncludeApplied, budget)
	finalized, err := finalizeClusterDetail(detail, budget)
	return finalized, siblingVisits, err
}

func targetingDisagreementsInputIncomplete(in ClusterDetailInput, clusterNS string, coverage map[string]*resourceapi.Coverage) bool {
	if !in.ClusterProfilesRead.ClusterComplete || !in.ProfilesRead.coversNamespace(clusterNS) {
		return true
	}
	if in.ExplainRegistrationUnreadable {
		return true
	}
	if in.Registration == nil && (in.RegistrationState == RegistrationUnreadable || in.RegistrationState == RegistrationUnknown) {
		return true
	}
	for _, p := range in.ClusterProfiles {
		if p != nil && len(nestedStringSlice(p.Object, "spec", "setRefs")) > 0 && !in.ClusterSetsRead.ClusterComplete {
			return true
		}
	}
	for _, p := range in.Profiles {
		if p != nil && len(nestedStringSlice(p.Object, "spec", "setRefs")) > 0 && !in.SetsRead.coversNamespace(p.GetNamespace()) {
			return true
		}
	}
	for _, key := range []string{"clusterprofiles", "profiles", "sveltosclusters", "clusters", "clustersets", "sets"} {
		if cov := coverage[key]; cov != nil && (cov.Status != resourceapi.CoverageComplete || len(cov.Gaps) > 0 || len(cov.NarrowedBy) > 0) {
			return true
		}
	}
	return false
}

func profileMatchesQuery(kind, namespace, name, lowerQuery string) bool {
	if strings.Contains(strings.ToLower(name), lowerQuery) {
		return true
	}
	if namespace != "" && strings.Contains(strings.ToLower(namespace+"/"+name), lowerQuery) {
		return true
	}
	return strings.Contains(strings.ToLower(kind), lowerQuery)
}

func packClusterDetail(
	detail *ClusterDetail,
	allTargeting []ClusterProfileTargeting,
	nonTargetingPage []NonTargetingProfile,
	ntStart, ntTotal int,
	includeNonTargeting bool,
	allApplied []AppliedGroup,
	includeApplied bool,
	budget int,
) {
	probe := *detail
	probe.Profiles = []ClusterProfileTargeting{}
	probe.ProfilesTruncated = true
	if includeNonTargeting {
		probe.NonTargeting = []NonTargetingProfile{}
		if ntStart+1 < ntTotal {
			probe.HasMore = true
			next := ntTotal
			probe.NextOffset = &next
		}
	}
	if includeApplied {
		probe.Applied = []AppliedGroup{}
		probe.AppliedOmittedGroups = len(allApplied)
		probe.AppliedTruncated = true
	}
	probe.Partial = true
	// Account for the trailing newline added by the HTTP JSON writer.
	used := jsonLen(probe) + 1

	packed := make([]ClusterProfileTargeting, 0, len(allTargeting))
	for _, row := range allTargeting {
		delta := jsonLen(row)
		if len(packed) > 0 {
			delta++
		}
		if used+delta > budget {
			if len(packed) == 0 {
				bounded := boundClusterProfileTargeting(row, max(0, budget-used))
				packed = append(packed, bounded)
				used += jsonLen(bounded)
			}
			if len(packed) < len(allTargeting) {
				detail.ProfilesTruncated = true
				detail.Partial = true
			}
			break
		}
		packed = append(packed, row)
		used += delta
	}
	detail.Profiles = packed

	if includeNonTargeting {
		packedNT := make([]NonTargetingProfile, 0, len(nonTargetingPage))
		omitted := 0
		for _, row := range nonTargetingPage {
			comma := 0
			if len(packedNT) > 0 {
				comma = 1
			}
			delta := comma + jsonLen(row)
			if used+delta <= budget {
				packedNT = append(packedNT, row)
				used += delta
				continue
			}
			// Try bounding checks/reason; if even the minimum bounded row does
			// not fit, drop it rather than appending oversized and failing the response.
			if avail := budget - used - comma; avail > 0 {
				bounded := boundNonTargetingProfile(row, avail)
				if bDelta := comma + jsonLen(bounded); used+bDelta <= budget {
					packedNT = append(packedNT, bounded)
					used += bDelta
					detail.Partial = true
					continue
				}
			}
			detail.Partial = true
			if len(packedNT) == 0 {
				omitted = 1
			}
			break
		}
		detail.NonTargeting = packedNT
		if next := ntStart + len(packedNT) + omitted; next < ntTotal {
			detail.HasMore = true
			detail.NextOffset = &next
		}
	}

	if includeApplied {
		packedApplied := make([]AppliedGroup, 0, len(allApplied))
		groupLens := make([]int, 0, len(allApplied))
		// Pass 1: reserve every group's identity, state, and totals before filling
		// rows so an early large group cannot starve later group summaries.
		for _, grp := range allApplied {
			summary := grp
			summary.Resources = nil
			summary.Charts = nil
			if len(grp.Resources) > 0 || len(grp.Charts) > 0 {
				summary.Truncated = true
			}
			sLen := jsonLen(summary)
			delta := sLen
			if len(packedApplied) > 0 {
				delta++
			}
			if used+delta <= budget {
				packedApplied = append(packedApplied, summary)
				groupLens = append(groupLens, sLen)
				used += delta
				continue
			}
			detail.AppliedOmittedGroups = len(allApplied) - len(packedApplied)
			detail.AppliedTruncated = true
			detail.Partial = true
			break
		}
		// Pass 2: fill rows in group order while budget remains.
		for i := range packedApplied {
			full := allApplied[i]
			if len(full.Resources) == 0 && len(full.Charts) == 0 {
				continue
			}
			baseLen := groupLens[i]
			fullLen := jsonLen(full)
			if used-baseLen+fullLen <= budget {
				packedApplied[i] = full
				used = used - baseLen + fullLen
				continue
			}
			partialGrp := packedApplied[i]
			partialGrp.Truncated = true
			detail.AppliedTruncated = true
			detail.Partial = true
			resExhausted := false
			for _, r := range full.Resources {
				if len(partialGrp.Resources) == 0 {
					cand := partialGrp
					cand.Resources = []AppliedResource{r}
					candLen := jsonLen(cand)
					if used-baseLen+candLen > budget {
						resExhausted = true
						break
					}
					partialGrp = cand
					used = used - baseLen + candLen
					baseLen = candLen
					continue
				}
				delta := 1 + jsonLen(r)
				if used+delta > budget {
					resExhausted = true
					break
				}
				partialGrp.Resources = append(partialGrp.Resources, r)
				used += delta
				baseLen += delta
			}
			if !resExhausted {
				for _, ch := range full.Charts {
					if len(partialGrp.Charts) == 0 {
						cand := partialGrp
						cand.Charts = []AppliedChart{ch}
						candLen := jsonLen(cand)
						if used-baseLen+candLen > budget {
							break
						}
						partialGrp = cand
						used = used - baseLen + candLen
						baseLen = candLen
						continue
					}
					delta := 1 + jsonLen(ch)
					if used+delta > budget {
						break
					}
					partialGrp.Charts = append(partialGrp.Charts, ch)
					used += delta
					baseLen += delta
				}
			}
			packedApplied[i] = partialGrp
		}
		detail.Applied = packedApplied
	}
}

func boundClusterProfileTargeting(row ClusterProfileTargeting, maxBytes int) ClusterProfileTargeting {
	if jsonLen(row) <= maxBytes {
		return row
	}
	row.Explanation = nil
	if jsonLen(row) <= maxBytes {
		return row
	}
	row.Reason = truncateDiagnostic(firstReasonLine(row.Reason), 256)
	if jsonLen(row) <= maxBytes {
		return row
	}
	row.Reason = ""
	row.SummaryRef = nil
	row.LastApplied = ""
	return row
}

func boundNonTargetingProfile(row NonTargetingProfile, maxBytes int) NonTargetingProfile {
	if row.Explanation.Checks == nil {
		row.Explanation.Checks = []TargetingCheck{}
	}
	if jsonLen(row) <= maxBytes {
		return row
	}
	if len(row.Explanation.Checks) > 0 {
		if row.Explanation.ChecksTotal == 0 {
			row.Explanation.ChecksTotal = len(row.Explanation.Checks)
		}
		row.Explanation.Checks = []TargetingCheck{}
		row.Explanation.ChecksTruncated = true
	}
	if jsonLen(row) <= maxBytes {
		return row
	}
	row.Explanation.Reason = truncateDiagnostic(firstReasonLine(row.Explanation.Reason), 256)
	if jsonLen(row) <= maxBytes {
		return row
	}
	row.Explanation.Reason = ""
	row.Explanation.Delivery = nil
	return row
}

func finalizeClusterDetail(detail ClusterDetail, budget int) (ClusterDetail, error) {
	wire, err := json.Marshal(detail)
	if err != nil {
		return ClusterDetail{}, err
	}
	if len(wire)+1 > budget {
		return ClusterDetail{}, ErrDetailTooLarge
	}
	return detail, nil
}
