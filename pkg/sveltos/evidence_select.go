package sveltos

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

// EvidenceIndex indexes caller-authorized informer objects by
// (ownerProfileUID, targetKey) / targetKey so Overview, Profile Detail,
// Cluster Detail, Join Inventory, MCP, and Issues select identical evidence.
type EvidenceIndex struct {
	SummariesByOwner map[string][]*unstructured.Unstructured
	ReportsByOwner   map[string]map[TargetKey]*unstructured.Unstructured
	ConfigsByTarget  map[TargetKey]*unstructured.Unstructured
	Registrations    map[TargetKey]*unstructured.Unstructured
}

// NewEvidenceIndex builds a shared indexed view of Sveltos secondary objects.
func NewEvidenceIndex(
	summaries []*unstructured.Unstructured,
	reports []*unstructured.Unstructured,
	configs []*unstructured.Unstructured,
	sveltosClusters []*unstructured.Unstructured,
	capiClusters []*unstructured.Unstructured,
) *EvidenceIndex {
	idx := &EvidenceIndex{
		SummariesByOwner: indexSummaries(summaries),
		Registrations:    indexRegistrations(sveltosClusters, capiClusters),
	}
	if len(reports) > 0 {
		idx.ReportsByOwner = indexReports(reports)
	}
	if len(configs) > 0 {
		idx.ConfigsByTarget = indexConfigurations(configs)
	}
	return idx
}

// OwnedSummaries returns ClusterSummaries owned by profile's exact UID.
func (idx *EvidenceIndex) OwnedSummaries(profile *unstructured.Unstructured) []*unstructured.Unstructured {
	if idx == nil || profile == nil {
		return nil
	}
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	return idx.SummariesByOwner[uid]
}

// OwnedReports returns ClusterReports owned by profile's exact UID keyed by TargetKey.
func (idx *EvidenceIndex) OwnedReports(profile *unstructured.Unstructured) map[TargetKey]*unstructured.Unstructured {
	if idx == nil || profile == nil || len(idx.ReportsByOwner) == 0 {
		return nil
	}
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	return idx.ReportsByOwner[uid]
}

// ConfigForTarget returns the ClusterConfiguration for target key, if present.
func (idx *EvidenceIndex) ConfigForTarget(key TargetKey) *unstructured.Unstructured {
	if idx == nil || len(idx.ConfigsByTarget) == 0 {
		return nil
	}
	return idx.ConfigsByTarget[normalizeTargetKey(key)]
}

// ResolvedRegistration binds a recorded target reference to its live
// registration object when present and UID-compatible.
//
// Rules:
//   - If the recorded ref carries a non-empty UID, that UID is always preserved.
//     When a live registration at the same key carries a different non-empty
//     UID, UIDMismatch is true and Object is nil so stale membership is never
//     stamped onto a recreated registration.
//   - If the recorded ref carries no UID (e.g. a ClusterSummary spec target or
//     synthetic ref without uid), the live registration UID is adopted when
//     available and UIDUnverified is true only if no UID exists on either side.
type ResolvedRegistration struct {
	Object      *unstructured.Unstructured
	UID         string
	RecordedUID string
	LiveUID     string
	UIDMismatch bool
}

// ResolveRegistration resolves a target reference against live registrations
// while honoring any recorded UID.
func ResolveRegistration(ref ClusterRef, regs map[TargetKey]*unstructured.Unstructured) ResolvedRegistration {
	var reg *unstructured.Unstructured
	if len(regs) > 0 {
		reg = regs[normalizeTargetKey(ref.Key())]
	}
	res := ResolvedRegistration{
		RecordedUID: ref.UID,
	}
	if reg != nil {
		res.LiveUID = string(reg.GetUID())
	}
	if res.RecordedUID != "" {
		res.UID = res.RecordedUID
		if res.LiveUID != "" && res.LiveUID != res.RecordedUID {
			res.UIDMismatch = true
			return res
		}
		res.Object = reg
		return res
	}
	res.Object = reg
	res.UID = res.LiveUID
	return res
}

// SummaryPredatesRegistration reports whether summary was created before
// liveReg and has no positive post-recreation reconciliation evidence.
// Upstream Sveltos reuses an existing ClusterSummary by profile and cluster
// name/type across registration recreation and leaves feature status intact
// when the spec is unchanged.
func SummaryPredatesRegistration(liveReg, summary *unstructured.Unstructured) bool {
	if liveReg == nil || summary == nil {
		return false
	}
	regCreated, regOK := parseTimestamp(formatObjectTimestamp(liveReg, "creationTimestamp"))
	if !regOK {
		return false
	}
	sumCreated, sumOK := parseTimestamp(formatObjectTimestamp(summary, "creationTimestamp"))
	if !sumOK || !sumCreated.Before(regCreated) {
		return false
	}
	rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
	if len(rawFeatures) == 0 {
		return true
	}
	hasFeature := false
	for _, item := range rawFeatures {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		hasFeature = true
		rawTS := nestedString(fm, "lastAppliedTime")
		if rawTS == "" {
			return true
		}
		ts, ok := parseTimestamp(rawTS)
		if !ok || ts.Before(regCreated) {
			return true
		}
	}
	return !hasFeature
}

// AppliedGroupPredatesRegistration reports whether a ClusterConfiguration group
// predates the current registration with no positive post-recreation evidence.
func AppliedGroupPredatesRegistration(
	liveReg, cfg, summary *unstructured.Unstructured,
	grp AppliedGroup,
) bool {
	if liveReg == nil {
		return false
	}
	regCreated, regOK := parseTimestamp(formatObjectTimestamp(liveReg, "creationTimestamp"))
	if !regOK {
		return false
	}
	allMembersPostRec := true
	memberCount := len(grp.Resources) + len(grp.Charts)
	for _, r := range grp.Resources {
		if r.LastAppliedTime == "" {
			allMembersPostRec = false
			continue
		}
		if t, ok := parseTimestamp(r.LastAppliedTime); ok {
			if t.Before(regCreated) {
				return true
			}
		} else {
			allMembersPostRec = false
		}
	}
	for _, c := range grp.Charts {
		if c.LastAppliedTime == "" {
			allMembersPostRec = false
			continue
		}
		if t, ok := parseTimestamp(c.LastAppliedTime); ok {
			if t.Before(regCreated) {
				return true
			}
		} else {
			allMembersPostRec = false
		}
	}
	if cfg != nil {
		if cfgCreated, cfgOK := parseTimestamp(formatObjectTimestamp(cfg, "creationTimestamp")); cfgOK && cfgCreated.Before(regCreated) {
			if memberCount > 0 {
				return !allMembersPostRec
			}
			if summary == nil {
				return true
			}
			return SummaryPredatesRegistration(liveReg, summary)
		}
	}
	return false
}

func latestAppliedGroupTimestamp(grp AppliedGroup) string {
	best := ""
	for _, r := range grp.Resources {
		best = latestTimestamp(best, r.LastAppliedTime)
	}
	for _, c := range grp.Charts {
		best = latestTimestamp(best, c.LastAppliedTime)
	}
	return best
}

// ActiveTargetMember is one authorized active target in a profile's membership.
type ActiveTargetMember struct {
	Key            TargetKey
	Ref            ClusterRef
	Summary        *unstructured.Unstructured
	Registration   ResolvedRegistration
	ProfileFailure string
}

// RemovalPreviewMember is one authorized unmatched DryRun preview summary.
type RemovalPreviewMember struct {
	Key          TargetKey
	Ref          ClusterRef
	Summary      *unstructured.Unstructured
	Registration ResolvedRegistration
}

// CleanupMember is one authorized cleanup summary (unmatched or deleting).
// A target that matched again while its prior summary is still deleting appears
// in both Active (recorded intent) and Cleanup (concurrent cleanup evidence).
type CleanupMember struct {
	Key            TargetKey
	Ref            ClusterRef
	Summary        *unstructured.Unstructured
	Registration   ResolvedRegistration
	Matched        bool
	Unmatched      bool
	Cleaning       bool
	ProfileFailure string
}

// ProfileMembership is the single authorization-aware membership and evidence
// selection for one ClusterProfile or Profile shared by join-inventory,
// delivery evaluation, profile detail, and selectedTarget.
type ProfileMembership struct {
	Active                 []ActiveTargetMember
	RemovalPreviews        []RemovalPreviewMember
	Cleanup                []CleanupMember
	HasClusterPausedTarget bool
	HasNonRetriableFailure bool
}

// SelectProfileMembership projects a profile's recorded targets, owned
// summaries, failures, and live registrations through targetAllowed before
// any downstream evaluation, counts, reasons, or revisions are computed.
//
// Namespaced Profiles are constrained to their own namespace (matching
// upstream addon-controller/controllers/profile_utils.go:55,999).
func SelectProfileMembership(
	profile *unstructured.Unstructured,
	owned []*unstructured.Unstructured,
	regs map[TargetKey]*unstructured.Unstructured,
	targetAllowed func(ns string) bool,
) ProfileMembership {
	if !isProfileObject(profile) {
		return ProfileMembership{}
	}

	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()
	dryRun := nestedString(profile.Object, "spec", "syncMode") == "DryRun"
	paused := IsPaused(profile)
	targetsNotEvaluated := paused && !hasNonNilField(profile.Object, "status", "matchingClusters")

	allowNS := func(ns string) bool {
		if ns == "" {
			return false
		}
		if namespaced && ns != profileNS {
			return false
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			return false
		}
		return true
	}

	targetOrder := make([]TargetKey, 0)
	targets := make(map[TargetKey]ClusterRef)
	for _, raw := range nestedSlice(profile.Object, "status", "matchingClusters") {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ref, ok := clusterRefFromMap(m)
		if !ok || !allowNS(ref.Namespace) {
			continue
		}
		key := ref.Key()
		if _, exists := targets[key]; !exists {
			targetOrder = append(targetOrder, key)
		}
		targets[key] = ref
	}

	profileFailures := make(map[TargetKey]string)
	for _, raw := range nestedSlice(profile.Object, "status", "failedClusters") {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		refMap, _ := m["clusterRef"].(map[string]any)
		ref, ok := clusterRefFromMap(refMap)
		if !ok || !allowNS(ref.Namespace) {
			continue
		}
		key := ref.Key()
		target, exists := targets[key]
		if !exists {
			continue
		}
		if ref.UID != "" && target.UID != "" && ref.UID != target.UID {
			continue
		}
		profileFailures[key] = nestedString(m, "failureMessage")
	}

	byTarget := make(map[TargetKey]*unstructured.Unstructured)
	dryRunRemovals := make(map[TargetKey]*unstructured.Unstructured)
	dryRunRemovalRefs := make(map[TargetKey]ClusterRef)
	cleanupMembers := make([]CleanupMember, 0)
	var hasClusterPausedTarget, hasNonRetriableFailure bool

	for _, s := range owned {
		if s == nil {
			continue
		}
		if namespaced && s.GetNamespace() != profileNS {
			continue
		}
		ref, ok := SummaryTarget(s)
		if !ok || !allowNS(ref.Namespace) {
			continue
		}
		if suspended, ok := nestedBool(s.Object, "status", "reconciliationSuspended"); ok && suspended &&
			nestedString(s.Object, "status", "suspensionReason") == "Cluster is paused" {
			hasClusterPausedTarget = true
		}
		summaryDryRun := dryRun || nestedString(s.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun"
		for _, item := range nestedSlice(s.Object, "status", "featureSummaries") {
			if fm, ok := item.(map[string]any); ok && EffectiveFeatureState(fm, summaryDryRun).NonRetriable {
				hasNonRetriableFailure = true
			}
		}

		key := ref.Key()
		matchedRef, matched := targets[key]
		unmatched := !targetsNotEvaluated && !matched
		cleaning := isSummaryCleaning(s)

		// Preserve recorded UID from matchingClusters when the target is matched.
		memberRef := ref
		if matched && matchedRef.UID != "" {
			memberRef.UID = matchedRef.UID
		}

		// In DryRun mode, Sveltos keeps an unmatched ClusterSummary alive
		// (clearing its refs) so its ClusterReport previews add-on deletions.
		if unmatched && !cleaning && dryRun && profile.GetDeletionTimestamp() == nil {
			current := dryRunRemovals[key]
			if current == nil || compareSummaryPreference(s, current) < 0 {
				dryRunRemovals[key] = s
				dryRunRemovalRefs[key] = memberRef
			}
			continue
		}
		if unmatched || cleaning {
			pf := ""
			if matched {
				pf = profileFailures[key]
			}
			resolved := ResolveRegistration(memberRef, regs)
			cleanupMembers = append(cleanupMembers, CleanupMember{
				Key:            key,
				Ref:            memberRef,
				Summary:        s,
				Registration:   resolved,
				Matched:        matched,
				Unmatched:      unmatched,
				Cleaning:       cleaning,
				ProfileFailure: pf,
			})
		}
		if !matched {
			continue
		}
		current := byTarget[key]
		if current == nil || compareSummaryPreference(s, current) < 0 {
			byTarget[key] = s
		}
	}

	active := make([]ActiveTargetMember, 0, len(targetOrder))
	for _, key := range targetOrder {
		ref := targets[key]
		resolved := ResolveRegistration(ref, regs)
		active = append(active, ActiveTargetMember{
			Key:            key,
			Ref:            ref,
			Summary:        byTarget[key],
			Registration:   resolved,
			ProfileFailure: profileFailures[key],
		})
	}

	removalKeys := make([]TargetKey, 0, len(dryRunRemovals))
	for k := range dryRunRemovals {
		removalKeys = append(removalKeys, k)
	}
	slices.SortFunc(removalKeys, func(a, b TargetKey) int {
		return cmp.Or(
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Kind, b.Kind),
		)
	})
	removals := make([]RemovalPreviewMember, 0, len(removalKeys))
	for _, key := range removalKeys {
		ref := dryRunRemovalRefs[key]
		resolved := ResolveRegistration(ref, regs)
		removals = append(removals, RemovalPreviewMember{
			Key:          key,
			Ref:          ref,
			Summary:      dryRunRemovals[key],
			Registration: resolved,
		})
	}

	return ProfileMembership{
		Active:                 active,
		RemovalPreviews:        removals,
		Cleanup:                cleanupMembers,
		HasClusterPausedTarget: hasClusterPausedTarget,
		HasNonRetriableFailure: hasNonRetriableFailure,
	}
}

// TargetAPIKey formats ref as "<sveltos|capi>/<namespace>/<name>".
func TargetAPIKey(ref ClusterRef) string {
	return TargetKeyAPIString(ref.Key())
}

// TargetKeyAPIString formats k as "<sveltos|capi>/<namespace>/<name>".
func TargetKeyAPIString(k TargetKey) string {
	k = normalizeTargetKey(k)
	prefix := "sveltos"
	if k.Kind == "Cluster" || k.Group == CAPIGroup {
		prefix = "capi"
	}
	return prefix + "/" + k.Namespace + "/" + k.Name
}

// ParseTargetKey parses "<sveltos|capi>/<namespace>/<name>" into a normalized TargetKey.
func ParseTargetKey(raw string) (TargetKey, error) {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	if len(parts) != 3 {
		return TargetKey{}, fmt.Errorf("expected <sveltos|capi>/<namespace>/<name>")
	}
	var group, kind string
	switch strings.ToLower(parts[0]) {
	case "sveltos":
		group, kind = ClusterGroup, "SveltosCluster"
	case "capi":
		group, kind = CAPIGroup, "Cluster"
	default:
		return TargetKey{}, fmt.Errorf("unknown cluster type %q", parts[0])
	}
	ns, name := parts[1], parts[2]
	if len(validation.IsDNS1123Label(ns)) > 0 {
		return TargetKey{}, fmt.Errorf("invalid target namespace %q", ns)
	}
	if name == "" || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return TargetKey{}, fmt.Errorf("invalid target name %q", name)
	}
	return TargetKey{
		Group:     group,
		Kind:      kind,
		Namespace: ns,
		Name:      name,
	}, nil
}
