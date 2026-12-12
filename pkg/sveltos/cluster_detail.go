package sveltos

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ReadRegistrationConnection evaluates the single connection verdict for a
// SveltosCluster or CAPI Cluster registration. A nil object or a CAPI Cluster
// (which carries no Sveltos connection status) yields an unknown verdict
// (Ready == nil, Connected == false, Disconnected == false).
func ReadRegistrationConnection(reg *unstructured.Unstructured) registrationConnection {
	return readRegistrationConnection(reg, nil)
}

func readRegistrationConnection(reg *unstructured.Unstructured, redact func(string) string) registrationConnection {
	if !isSveltosClusterObject(reg) {
		return registrationConnection{}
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

	return registrationConnection{
		Ready:            ready,
		Connected:        connected,
		Disconnected:     disconnected,
		ConnectionStatus: outConnStatus,
		Reason:           clipDiagnostic(redact, failMsg, maxDiagnosticBytes),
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
	targetRef Ref
}

// buildClusterRows constructs sorted RegistrationRow rows with per-cluster
// delivery rollups across readable SveltosCluster registrations and
// profile-referenced targets (both SveltosCluster and CAPI Cluster).
func buildClusterRows(in clusterRowsInput) []RegistrationRow {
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
	return buildRegistrationRows(in, evaluated, true, nil)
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
	idx := &evidenceIndex{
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
	idx *evidenceIndex,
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

func registrationFromSveltosCluster(sc *unstructured.Unstructured, redact func(string) string) RegistrationRow {
	ns := sc.GetNamespace()
	name := sc.GetName()
	ref := Ref{
		Group:     ClusterGroup,
		Kind:      "SveltosCluster",
		Namespace: ns,
		Name:      name,
		UID:       string(sc.GetUID()),
	}
	conn := readRegistrationConnection(sc, redact)
	paused, _ := nestedBool(sc.Object, "spec", "paused")
	pullMode, _ := nestedBool(sc.Object, "spec", "pullMode")
	hasWorkloadIdentity := hasNonNilField(sc.Object, "spec", "workloadIdentity")
	kubeconfigSecret := nestedString(sc.Object, "spec", "kubeconfigName")
	if kubeconfigSecret == "" && !pullMode && !hasWorkloadIdentity && name != "" {
		kubeconfigSecret = name + "-sveltos-kubeconfig"
	}
	version := nestedString(sc.Object, "status", "version")
	if redact != nil && version != "" {
		version = redact(version)
	}
	var labels map[string]string
	if l := sc.GetLabels(); len(l) > 0 {
		labels = maps.Clone(l)
	}
	apiVersion := sc.GetAPIVersion()
	if apiVersion == "" {
		apiVersion = ClusterGroup + "/v1beta1"
	}
	return RegistrationRow{
		Ref:                 ref,
		APIVersion:          apiVersion,
		Labels:              labels,
		Registered:          true,
		Ready:               conn.Ready,
		Disconnected:        conn.Disconnected,
		ConnectionStatus:    conn.ConnectionStatus,
		Reason:              conn.Reason,
		KubernetesVersion:   version,
		Paused:              paused,
		PullMode:            pullMode,
		AgentLastReportTime: nestedString(sc.Object, "status", "agentLastReportTime"),
		KubeconfigSecret:    kubeconfigSecret,
		HasWorkloadIdentity: hasWorkloadIdentity,
	}
}

func registrationFromCAPICluster(target Ref, capiObj *unstructured.Unstructured) RegistrationRow {
	reg := RegistrationRow{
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

// RegistrationDestinationTarget describes the registration to resolve for destination matching.
func RegistrationDestinationTarget(reg *unstructured.Unstructured) DestinationTarget {
	insecure, _ := nestedBool(reg.Object, "spec", "workloadIdentity", "insecureSkipTLSVerify")
	pull, _ := nestedBool(reg.Object, "spec", "pullMode")
	return DestinationTarget{
		PullMode:                 pull,
		Endpoint:                 nestedString(reg.Object, "spec", "workloadIdentity", "endpoint"),
		CASecretName:             nestedString(reg.Object, "spec", "workloadIdentity", "caSecretRef", "name"),
		WorkloadIdentityInsecure: insecure,
		SecretName:               cmp.Or(nestedString(reg.Object, "spec", "kubeconfigName"), reg.GetName()+"-sveltos-kubeconfig"),
		SecretKey:                nestedString(reg.Object, "spec", "kubeconfigKeyName"),
	}
}

func buildRegistrationRows(in clusterRowsInput, evaluated []evaluatedProfile, withRollups bool, resolve func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity) []RegistrationRow {
	byKey := make(map[TargetKey]RegistrationRow)
	var targets map[TargetKey]DestinationTarget
	if resolve != nil && in.IncludeDestinations && !in.DestinationsDisabled {
		targets = make(map[TargetKey]DestinationTarget)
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
		if targets != nil {
			targets[reg.Ref.Key()] = RegistrationDestinationTarget(sc)
		}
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
		ref := Ref{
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
				resolved := resolveRegistration(ref, liveRegs)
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
					byKey[key] = RegistrationRow{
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
					byKey[key] = RegistrationRow{
						Ref:        ref,
						APIVersion: apiVersion,
					}
				}
			}
		}
	}

	destinations := in.Destinations
	if targets != nil {
		for key := range byKey {
			if key.Group == CAPIGroup && key.Kind == "Cluster" {
				targets[key] = DestinationTarget{SecretName: key.Name + "-kubeconfig", SecretKey: "value"}
			}
		}
		destinations = resolve(targets)
	}
	normDests := make(map[TargetKey]DestinationIdentity, len(destinations))
	for key, dest := range destinations {
		normDests[normalizeTargetKey(key)] = dest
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

	regs := make([]RegistrationRow, 0, len(byKey))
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
			cmp.Compare(stateRank(a.target.Detail.State), stateRank(b.target.Detail.State)),
			cmp.Compare(a.profile.GetName(), b.profile.GetName()),
			cmp.Compare(a.profile.GetKind(), b.profile.GetKind()),
			cmp.Compare(a.profile.GetNamespace(), b.profile.GetNamespace()),
		)
	})
}

func applyClusterRollup(
	reg *RegistrationRow,
	entries []clusterProfileEntry,
	cpRead, pRead, sumRead ScopeRead,
	unevaluatedProfiles int,
	staleMismatch bool,
) {
	ns := reg.Ref.Namespace
	profilesPartial := !cpRead.ClusterComplete || !pRead.coversNamespace(ns)
	summariesGap := !sumRead.coversNamespace(ns)
	targetPartial := slices.ContainsFunc(entries, func(e clusterProfileEntry) bool {
		return e.target.Detail.Historical || e.target.Detail.StaleRegistration || e.target.RegistrationUnverified
	})

	reg.Partial = profilesPartial || staleMismatch || targetPartial || (len(entries) > 0 && summariesGap)
	rollup, healthEligible := buildRegistrationDeliveryRollup(entries, reg.Partial, profilesPartial, unevaluatedProfiles)
	reg.RegistrationProfileCounts = &RegistrationProfileCounts{
		ProfileCount:           len(entries),
		HealthEligibleProfiles: healthEligible,
		ProfilesPartial:        profilesPartial,
		UnevaluatedProfiles:    unevaluatedProfiles,
	}
	reg.Delivery = &rollup
}

func compareRegistrationOverview(a, b RegistrationRow) int {
	rank := func(r RegistrationRow) int {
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
	} else if budget < minByteBudget {
		budget = minByteBudget
	}

	ctx := truncateDiagnostic(in.Context, maxDiagnosticBytes)
	target := in.Target
	if target.Group == "" {
		k := normalizeTargetKey(target.Key())
		target.Group = k.Group
	}

	var reg RegistrationRow
	switch {
	case isSveltosClusterObject(in.Registration):
		reg = registrationFromSveltosCluster(in.Registration, in.Redact)
	case isCAPIClusterObject(in.Registration):
		reg = registrationFromCAPICluster(target, in.Registration)
	default:
		reg = RegistrationRow{
			Ref:               target,
			RegistrationState: in.RegistrationState,
		}
	}

	var envelopeTruncated []string
	if len(reg.Labels) > 0 {
		var cut bool
		reg.Labels, cut = capStringMap(reg.Labels, maxEnvelopeLabels, maxSpecStringBytes)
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
				resolved := resolveRegistration(td.Detail.Ref, liveRegMap)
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

	allTargeting := make([]ClusterProfileRow, 0, len(entries))
	for _, e := range entries {
		d := e.target.Detail
		allTargeting = append(allTargeting, ClusterProfileRow{
			Profile:              Ref{Group: ConfigGroup, Kind: e.profile.GetKind(), Namespace: e.profile.GetNamespace(), Name: e.profile.GetName(), UID: string(e.profile.GetUID())},
			Delivery:             &d.TargetSummary,
			SyncMode:             e.delivery.SyncMode,
			StopMatchingBehavior: d.StopMatchingBehavior,
			Paused:               e.delivery.Paused,
			PauseState:           e.delivery.PauseState,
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

	var nonTargetingPage []ClusterProfileRow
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
		nonTargetingPage = make([]ClusterProfileRow, 0, len(pageCandidates))
		for _, cand := range pageCandidates {
			setScopeRead, siblingScopeRead := scopesForProfile(cand.ep.profile)
			nonTargetingPage = append(nonTargetingPage, ClusterProfileRow{
				Profile:     Ref{Group: ConfigGroup, Kind: cand.kind, Namespace: cand.ns, Name: cand.name, UID: string(cand.ep.profile.GetUID())},
				SyncMode:    cand.ep.delivery.SyncMode,
				Paused:      cand.ep.delivery.Paused,
				PauseState:  cand.ep.delivery.PauseState,
				Explanation: new(targetIdx.explainFull(cand.ep.profile, nil, nil, setScopeRead, siblingScopeRead, in.Redact)),
			})
		}
	}

	var disagreementsSample []ClusterProfileRow
	var disagreementsTotal int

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

		disagreementsSample = make([]ClusterProfileRow, 0, min(disagreementsTotal, sampleLimit))
		for _, e := range recordedDisagreements {
			if len(disagreementsSample) >= sampleLimit {
				break
			}
			setScopeRead, siblingScopeRead := scopesForProfile(e.profile)
			ts := e.target.Detail.TargetSummary
			disagreementsSample = append(disagreementsSample, ClusterProfileRow{
				Profile:     Ref{Group: ConfigGroup, Kind: e.profile.GetKind(), Namespace: e.profile.GetNamespace(), Name: e.profile.GetName(), UID: string(e.profile.GetUID())},
				SyncMode:    e.delivery.SyncMode,
				Paused:      e.delivery.Paused,
				PauseState:  e.delivery.PauseState,
				Explanation: new(targetIdx.explainFull(e.profile, e.target.Summary, &ts, setScopeRead, siblingScopeRead, in.Redact)),
			})
		}
		for _, ep := range unrecordedDisagreements {
			if len(disagreementsSample) >= sampleLimit {
				break
			}
			setScopeRead, siblingScopeRead := scopesForProfile(ep.profile)
			disagreementsSample = append(disagreementsSample, ClusterProfileRow{
				Profile:     Ref{Group: ConfigGroup, Kind: ep.profile.GetKind(), Namespace: ep.profile.GetNamespace(), Name: ep.profile.GetName(), UID: string(ep.profile.GetUID())},
				SyncMode:    ep.delivery.SyncMode,
				Paused:      ep.delivery.Paused,
				PauseState:  ep.delivery.PauseState,
				Explanation: new(targetIdx.explainFull(ep.profile, nil, nil, setScopeRead, siblingScopeRead, in.Redact)),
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

	var allApplied []AppliedEvidence

	var appliedState AppliedState
	var appliedUnavailableCode readreason.Code
	if in.IncludeApplied {
		switch {
		case in.Configuration != nil:
			appliedState = AppliedStateRecorded
			rawGroups := readAppliedGroups(in.Configuration)
			summaryByProfile := make(map[appliedProfileKey]*unstructured.Unstructured, len(entries))
			for _, e := range entries {
				summaryByProfile[appliedProfileKey{e.profile.GetKind(), e.profile.GetNamespace(), e.profile.GetName()}] = e.target.Summary
			}
			for i := range rawGroups {
				pk := appliedProfileKey{rawGroups[i].Profile.Kind, rawGroups[i].Profile.Namespace, rawGroups[i].Profile.Name}
				if in.RegistrationState == RegistrationNotRegistered ||
					appliedGroupPredatesRegistration(in.Registration, in.Configuration, summaryByProfile[pk], rawGroups[i]) {
					rawGroups[i].Historical = true
					partial = true
				}
			}
			allApplied, _ = boundClusterAppliedGroups(
				rawGroups,
				maxClusterAppliedResources,
				maxClusterAppliedCharts,
				in.Redact,
			)
		case in.ConfigurationRead.coversNamespace(reg.Ref.Namespace):
			appliedState = AppliedStateNoConfiguration
			allApplied = []AppliedEvidence{}
		default:
			appliedState = AppliedStateUnavailable
			appliedUnavailableCode = in.ConfigurationRead.gapCodeFor(reg.Ref.Namespace, coverage["clusterconfigurations"])
			allApplied = []AppliedEvidence{}
		}
	}

	detail := ClusterDetail{
		Context:      ctx,
		Registration: reg,
		Profiles:     newPage(allTargeting),

		AppliedState:           appliedState,
		AppliedUnavailableCode: appliedUnavailableCode,

		EnvelopeTruncated:      envelopeTruncated,
		Partial:                partial,
		Coverage:               coverage,
		TargetingDisagreements: Page[ClusterProfileRow]{Items: disagreementsSample, Total: disagreementsTotal},

		TargetingDisagreementsTotalIsLowerBound: disagreementsLowerBound,
	}
	if in.IncludeNonTargeting {
		detail.NonTargeting = &Page[ClusterProfileRow]{
			Items: nonNilSlice(nonTargetingPage), Total: nonTargetingTotal,
		}
		if next := ntStart + len(detail.NonTargeting.Items); next < nonTargetingTotal {

			detail.NonTargeting.NextCursor = strconv.Itoa(next)
		}
	}
	if in.IncludeApplied {
		detail.Applied = newPage(allApplied)
	}

	if err := boundClusterDetail(&detail, ntStart, nonTargetingTotal, in.IncludeNonTargeting, in.IncludeApplied, budget); err != nil {
		return ClusterDetail{}, siblingVisits, err
	}
	return detail, siblingVisits, nil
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

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func boundClusterDetail(
	detail *ClusterDetail,
	ntStart, ntTotal int,
	includeNonTargeting, includeApplied bool,
	budget int,
) error {
	fits := func() (bool, error) {
		wire, err := json.Marshal(detail)
		if err != nil {
			return false, err
		}
		return len(wire)+1 <= budget, nil
	}
	if ok, err := fits(); err != nil || ok {
		return err
	}
	detail.Partial = true

	disagreements := &detail.TargetingDisagreements
	clipDisagreements := func() error {
		for len(disagreements.Items) > 0 {
			checksClipped := false
			for i := range disagreements.Items {
				checks := &disagreements.Items[i].Explanation.Checks
				if n := len(checks.Items); n > 0 {
					checks.Items = checks.Items[:n/2]
					checksClipped = true
				}
			}
			if !checksClipped {
				break
			}
			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
		for len(disagreements.Items) > 0 {
			disagreements.Items = disagreements.Items[:len(disagreements.Items)/2]
			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
		return ErrDetailTooLarge
	}
	if sample := disagreements.Items; len(sample) > 0 {
		// Preserve the existing cluster sections when the sample alone pushes them over budget.
		disagreements.Items = sample[:0]
		coreFits, err := fits()
		disagreements.Items = sample
		if err != nil {
			return err
		}
		if coreFits {
			return clipDisagreements()
		}
	}

	if includeApplied && len(detail.Applied.Items) > 0 {
		stripped := make([]AppliedEvidence, len(detail.Applied.Items))
		for i, g := range detail.Applied.Items {
			if len(g.Resources.Items) > 0 || len(g.Charts.Items) > 0 {
				g.Resources.Items = []AppliedResource{}
				g.Charts.Items = []AppliedChart{}

			}
			stripped[i] = g
		}
		detail.Applied.Items = stripped
		if ok, err := fits(); err != nil || ok {
			return err
		}
		for len(detail.Applied.Items) > 0 {
			detail.Applied.Items = detail.Applied.Items[:len(detail.Applied.Items)/2]

			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
	}

	if includeNonTargeting && len(detail.NonTargeting.Items) > 0 {
		compacted := make([]ClusterProfileRow, len(detail.NonTargeting.Items))
		for i, row := range detail.NonTargeting.Items {
			if len(row.Explanation.Checks.Items) > 0 {
				row.Explanation = new(*row.Explanation)
				row.Explanation.Checks.Items = []TargetingCheck{}
			}
			row.Explanation.Reason = truncateDiagnostic(firstReasonLine(row.Explanation.Reason), 256)
			row.Explanation.Delivery = nil
			compacted[i] = row
		}
		detail.NonTargeting.Items = compacted
		if ok, err := fits(); err != nil || ok {
			return err
		}
		for len(detail.NonTargeting.Items) > 0 {
			detail.NonTargeting.Items = detail.NonTargeting.Items[:len(detail.NonTargeting.Items)/2]
			next := ntStart + max(1, len(detail.NonTargeting.Items))
			if next < ntTotal {

				detail.NonTargeting.NextCursor = strconv.Itoa(next)
			} else {

				detail.NonTargeting.NextCursor = ""
			}
			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
	}

	if len(detail.Profiles.Items) > 0 {
		compacted := make([]ClusterProfileRow, len(detail.Profiles.Items))
		for i, row := range detail.Profiles.Items {
			row.Explanation = nil
			row.Delivery = new(*row.Delivery)
			row.Delivery.Reason = truncateDiagnostic(firstReasonLine(row.Delivery.Reason), 256)
			compacted[i] = row
		}
		detail.Profiles.Items = compacted
		if ok, err := fits(); err != nil || ok {
			return err
		}
		for len(detail.Profiles.Items) > 1 {
			detail.Profiles.Items = detail.Profiles.Items[:len(detail.Profiles.Items)/2]

			if ok, err := fits(); err != nil || ok {
				return err
			}
		}
		row := detail.Profiles.Items[0]
		row.Delivery.Reason = ""
		row.Delivery.SummaryRef = nil
		row.Delivery.LastApplied = ""
		detail.Profiles.Items[0] = row
		if ok, err := fits(); err != nil || ok {
			return err
		}
	}

	return clipDisagreements()
}
