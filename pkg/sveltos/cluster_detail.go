package sveltos

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/version"
)

// ReadRegistrationConnection evaluates the single connection verdict for a
// SveltosCluster or CAPI Cluster registration. A nil object or a CAPI Cluster
// (which carries no Sveltos connection status) yields an unknown verdict
// (Ready == nil, Connected == false, Disconnected == false).
func ReadRegistrationConnection(reg *unstructured.Unstructured) RegistrationConnection {
	return readRegistrationConnection(reg, nil)
}

func registrationNotConnected(status string, ready *bool) bool {
	return status == "Down" || (ready != nil && !*ready)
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
	disconnected := registrationNotConnected(connStatus, ready)
	if redact != nil && connStatus != "" {
		connStatus = redact(connStatus)
	}

	return RegistrationConnection{
		Ready:            ready,
		Connected:        ready != nil && *ready && !disconnected,
		Disconnected:     disconnected,
		ConnectionStatus: connStatus,
		Reason:           clipDiagnostic(redact, failMsg, maxDiagnosticBytes),
	}
}

type evaluatedProfile struct {
	profile  *unstructured.Unstructured
	delivery delivery
}

type clusterProfileEntry struct {
	profile  *unstructured.Unstructured
	delivery delivery
	target   targetDelivery

	targetRef Ref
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
	idx := newEvidenceIndex(summaries, reports, nil, regs)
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
			d, _ := readDeliveryIndexed(
				p, idx.ownedSummaries(p), idx.ownedReports(p),
				summariesRead, idx.Registrations, callerAllowed, displayAllowed,
				rolloutSCRead, rolloutCAPIRead, redact,
			)
			out = append(out, evaluatedProfile{profile: p, delivery: d})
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
		Ready:               conn.Ready,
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

func buildRegistrationRows(in OverviewInput, evaluated []evaluatedProfile, withRollups bool, resolve func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity) []RegistrationRow {
	allowed := in.DisplayNamespaceAllowed
	if allowed == nil {
		allowed = in.TargetNamespaceAllowed
	}
	byKey := make(map[TargetKey]RegistrationRow)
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
		if allowed != nil && !allowed(ns) {
			continue
		}
		reg := registrationFromSveltosCluster(sc, in.Redact)
		byKey[reg.Ref.Key()] = reg
		if targets != nil {
			targets[reg.Ref.Key()] = RegistrationDestinationTarget(sc)
		}
	}

	var byTarget map[TargetKey][]clusterProfileEntry
	if withRollups {
		byTarget = make(map[TargetKey][]clusterProfileEntry)
		for _, ep := range evaluated {
			rawAPIVersions := matchingClusterAPIVersions(ep.profile)
			for _, td := range ep.delivery.Targets {
				ref := td.Detail.Ref
				if !isValidClusterTarget(ref) {
					continue
				}
				if allowed != nil && !allowed(ref.Namespace) {
					continue
				}
				key := ref.Key()
				apiVersion := rawAPIVersions[key]
				byTarget[key] = append(byTarget[key], clusterProfileEntry{
					profile:  ep.profile,
					delivery: ep.delivery,
					target:   td,

					targetRef: ref,
				})
				if existing, exists := byKey[key]; !exists || (ref.Group == CAPIGroup && version.CompareKubeAwareVersionStrings(strings.TrimPrefix(apiVersion, CAPIGroup+"/"), strings.TrimPrefix(existing.APIVersion, CAPIGroup+"/")) > 0) {
					byKey[key] = RegistrationRow{Ref: ref, APIVersion: apiVersion}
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
					if allowed != nil && !allowed(ref.Namespace) {
						continue
					}
					key := ref.Key()
					apiVersion, _ := m["apiVersion"].(string)
					if existing, exists := byKey[key]; exists {
						if version.CompareKubeAwareVersionStrings(strings.TrimPrefix(apiVersion, CAPIGroup+"/"), strings.TrimPrefix(existing.APIVersion, CAPIGroup+"/")) <= 0 {
							continue
						}
					}
					byKey[key] = RegistrationRow{Ref: ref, APIVersion: apiVersion}
				}
			}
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
		if allowed != nil && !allowed(ns) {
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
	}

	if len(in.FilterTargets) > 0 {
		selected := make(map[TargetKey]bool, len(in.FilterTargets))
		for key, enabled := range in.FilterTargets {
			if enabled {
				selected[normalizeTargetKey(key)] = true
			}
		}
		for key := range byKey {
			if !selected[key] {
				delete(byKey, key)
				delete(targets, key)
			}
		}
	}

	var destinations map[TargetKey]DestinationIdentity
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
			applyClusterRollup(&reg, entries, in.ClusterProfilesRead, in.ProfilesRead, in.SummariesRead, unevaluated)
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
) {
	entries = slices.DeleteFunc(slices.Clone(entries), func(e clusterProfileEntry) bool {
		return e.target.Detail.Unmatched
	})
	ns := reg.Ref.Namespace
	profilesPartial := !cpRead.Complete || !pRead.coversNamespace(ns)
	summariesGap := !sumRead.coversNamespace(ns)
	targetPartial := slices.ContainsFunc(entries, func(e clusterProfileEntry) bool {
		return e.target.Detail.Historical || e.target.RegistrationUnverified
	})

	reg.Partial = profilesPartial || targetPartial || (len(entries) > 0 && summariesGap)
	rollup := buildRegistrationDeliveryRollup(entries, reg.Partial, profilesPartial, sumRead, unevaluatedProfiles)
	reg.RegistrationProfileCounts = &RegistrationProfileCounts{
		ProfileCount:        len(entries),
		ProfilesPartial:     profilesPartial,
		UnevaluatedProfiles: unevaluatedProfiles,
	}
	reg.Delivery = &rollup
}

func compareRegistrationOverview(a, b RegistrationRow) int {
	return cmp.Or(
		cmp.Compare(registrationSortRank(a), registrationSortRank(b)),
		cmp.Compare(a.Ref.Name, b.Ref.Name),
		cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
		cmp.Compare(a.Ref.Kind, b.Ref.Kind),
	)
}

// BuildClusterDetail constructs the single-cluster detail response with its
// registration connection verdict, worst-first targeting profiles evaluated via
// indexed delivery evaluation, per-kind coverage, bounded metadata, and an encoded-byte budget
// check.
func BuildClusterDetail(in ClusterDetailInput) (ClusterDetail, error) {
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
		k := target.Key()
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
	rolloutRegs := indexRegistrations(in.RolloutRegistrations)
	idx := newEvidenceIndex(in.Summaries, in.Reports, nil, rolloutRegs)
	evaluated := evaluateProfilesIndexed(
		in.ClusterProfiles, in.Profiles, idx, in.SummariesRead, in.TargetNamespaceAllowed, nil,
		in.RolloutSveltosClustersRead, in.RolloutCAPIClustersRead, in.Redact,
	)
	readableProfiles := append(slices.Clone(in.ClusterProfiles), in.Profiles...)
	var entries []clusterProfileEntry
	var unevaluatedCount int
	for _, ep := range evaluated {
		if ep.delivery.TargetsNotEvaluated &&
			(ep.profile.GetKind() == "ClusterProfile" || ep.profile.GetNamespace() == reg.Ref.Namespace) {
			unevaluatedCount++
		}
		for _, td := range ep.delivery.Targets {
			if td.Detail.Ref.Key() == targetKey {
				enrichTargetReason(&td, readableProfiles, in.Summaries, idx, in.Redact)
				enrichPlanConflictOwner(&td, ep.profile, readableProfiles, idx, nil, in.Redact)
				entries = append(entries, clusterProfileEntry{
					profile:   ep.profile,
					delivery:  ep.delivery,
					target:    td,
					targetRef: td.Detail.Ref,
				})
				break
			}
		}
	}

	sortClusterProfileEntries(entries)
	applyClusterRollup(&reg, entries, in.ClusterProfilesRead, in.ProfilesRead, in.SummariesRead, unevaluatedCount)

	allTargeting := make([]ClusterProfileRow, 0, len(entries))
	for _, e := range entries {
		d := e.target.Detail
		allTargeting = append(allTargeting, ClusterProfileRow{
			Profile:        Ref{Group: ConfigGroup, Kind: e.profile.GetKind(), Namespace: e.profile.GetNamespace(), Name: e.profile.GetName(), UID: string(e.profile.GetUID())},
			TargetDelivery: &d.TargetSummary,
			SyncMode:       e.delivery.SyncMode,
			Paused:         e.delivery.Paused,
			PauseState:     e.delivery.PauseState,
		})
	}

	partial := reg.Partial
	if in.IncludeApplied && in.Configuration == nil && !in.ConfigurationRead.coversNamespace(reg.Ref.Namespace) {
		partial = true
	}
	partial = partial || hasCoverageGap(coverage)

	var allApplied []AppliedEvidence

	var appliedState AppliedState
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
			allApplied = []AppliedEvidence{}
		}
	}

	detail := ClusterDetail{
		Context:      ctx,
		Registration: reg,
		Profiles:     newPage(allTargeting),

		AppliedState: appliedState,

		EnvelopeTruncated: envelopeTruncated,
		Partial:           partial,
		Coverage:          coverage,
	}
	if in.IncludeApplied {
		detail.Applied = newPage(allApplied)
	}

	if err := boundClusterDetail(&detail, in.IncludeApplied, budget); err != nil {
		return ClusterDetail{}, err
	}
	return detail, nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func boundClusterDetail(
	detail *ClusterDetail,
	includeApplied bool,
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

	if len(detail.Profiles.Items) > 0 {
		compacted := make([]ClusterProfileRow, len(detail.Profiles.Items))
		for i, row := range detail.Profiles.Items {
			row.TargetDelivery = new(*row.TargetDelivery)
			row.TargetDelivery.Reason = truncateDiagnostic(firstReasonLine(row.TargetDelivery.Reason), 256)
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
		row.TargetDelivery.Reason = ""
		row.TargetDelivery.SummaryRef = nil
		row.TargetDelivery.LastAppliedTime = ""
		detail.Profiles.Items[0] = row
		if ok, err := fits(); err != nil || ok {
			return err
		}
	}

	return ErrDetailTooLarge
}
