package sveltos

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"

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
	var unevaluatedCount int
	var staleMismatch bool
	for _, ep := range evaluated {
		if ep.delivery.TargetsNotEvaluated &&
			(ep.profile.GetKind() == "ClusterProfile" || ep.profile.GetNamespace() == reg.Ref.Namespace) {
			unevaluatedCount++
		}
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
				break
			}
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
	detail.Partial = true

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

	return ErrDetailTooLarge
}
