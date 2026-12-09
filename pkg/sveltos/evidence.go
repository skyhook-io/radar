package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ClusterConfigurationName returns the Sveltos ClusterConfiguration object
// name for ref ("capi--<name>" for CAPI Clusters, "sveltos--<name>" otherwise).
func ClusterConfigurationName(ref ClusterRef) string {
	if ref.Kind == "Cluster" {
		return "capi--" + ref.Name
	}
	return "sveltos--" + ref.Name
}

// ClusterReportName returns Sveltos' canonical ClusterReport name for a profile
// and target cluster ("<name>--sveltos--<cluster>" for ClusterProfiles,
// "p--<name>--sveltos--<cluster>" for namespaced Profiles, using "capi" for
// Cluster API targets).
func ClusterReportName(profileKind, profileName string, ref ClusterRef) string {
	if profileName == "" || ref.Name == "" {
		return ""
	}
	prefix := profileName
	if profileKind == "Profile" {
		prefix = "p--" + profileName
	}
	return prefix + "--" + ClusterConfigurationName(ref)
}

type profileOwnerKey struct {
	kind string
	name string
}

func configOwnerUIDs(config *unstructured.Unstructured) map[profileOwnerKey][]string {
	if config == nil {
		return nil
	}
	refs := config.GetOwnerReferences()
	if len(refs) == 0 {
		return nil
	}
	out := make(map[profileOwnerKey][]string, len(refs))
	for _, owner := range refs {
		if resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup ||
			(owner.Kind != "ClusterProfile" && owner.Kind != "Profile") ||
			owner.Name == "" || owner.UID == "" {
			continue
		}
		k := profileOwnerKey{kind: owner.Kind, name: owner.Name}
		uid := string(owner.UID)
		if !slices.Contains(out[k], uid) {
			out[k] = append(out[k], uid)
		}
	}
	return out
}

type parsedAppliedGroup struct {
	group          AppliedGroup
	explicitUID    string
	ownerRefUIDs   []string
	ambiguousOwner bool
}

func parseConfigAppliedGroups(config *unstructured.Unstructured) []parsedAppliedGroup {
	if !isClusterConfigurationObject(config) {
		return nil
	}
	ownerUIDs := configOwnerUIDs(config)
	build := func(kind, namespace, name string, entry map[string]any) parsedAppliedGroup {
		explicitUID := firstNonEmpty(nestedString(entry, "uid"), nestedString(entry, "clusterProfileUID"), nestedString(entry, "profileUID"))
		refUIDs := ownerUIDs[profileOwnerKey{kind: kind, name: name}]
		resolvedUID := explicitUID
		if resolvedUID == "" && len(refUIDs) == 1 {
			resolvedUID = refUIDs[0]
		}
		resources, charts := extractAppliedFeatures(nestedSlice(entry, "Features"))
		return parsedAppliedGroup{
			group: AppliedGroup{
				State:          AppliedStateRecorded,
				Kind:           kind,
				Namespace:      namespace,
				Name:           name,
				UID:            resolvedUID,
				Resources:      resources,
				Charts:         charts,
				ResourcesTotal: len(resources),
				ChartsTotal:    len(charts),
			},
			explicitUID:    explicitUID,
			ownerRefUIDs:   refUIDs,
			ambiguousOwner: explicitUID == "" && len(refUIDs) > 1,
		}
	}

	var out []parsedAppliedGroup
	for _, raw := range nestedSlice(config.Object, "status", "clusterProfileResources") {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if name := nestedString(entry, "clusterProfileName"); name != "" {
			out = append(out, build("ClusterProfile", "", name, entry))
		}
	}
	configNS := config.GetNamespace()
	for _, raw := range nestedSlice(config.Object, "status", "profileResources") {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if name := nestedString(entry, "profileName"); name != "" {
			out = append(out, build("Profile", configNS, name, entry))
		}
	}
	return out
}

// matchConfigGroupOwner decides how a parsed ClusterConfiguration group binds
// to wantUID: explicit UID or single unambiguous ownerReference can prove match
// or mismatch; absent UID and multiple same-name ownerReferences stay unverified.
func matchConfigGroupOwner(pg parsedAppliedGroup, wantUID string) OwnerBinding {
	if pg.explicitUID != "" {
		if wantUID == "" {
			return OwnerBindingUnverified
		}
		if pg.explicitUID != wantUID {
			return OwnerBindingMismatch
		}
		return OwnerBindingBound
	}
	switch len(pg.ownerRefUIDs) {
	case 0:
		return OwnerBindingUnverified
	case 1:
		if wantUID == "" {
			return OwnerBindingUnverified
		}
		if pg.ownerRefUIDs[0] != wantUID {
			return OwnerBindingMismatch
		}
		return OwnerBindingBound
	default:
		return OwnerBindingUnverified
	}
}

// ReadAppliedGroups extracts all per-profile applied object and Helm release
// groups recorded in a Sveltos ClusterConfiguration's status, attaching each
// group's owning profile UID from the group record or single unambiguous
// configuration ownerReference when present.
func ReadAppliedGroups(config *unstructured.Unstructured) []AppliedGroup {
	parsed := parseConfigAppliedGroups(config)
	if len(parsed) == 0 {
		return nil
	}
	out := make([]AppliedGroup, len(parsed))
	for i, pg := range parsed {
		out[i] = pg.group
	}
	return out
}

// ResolveAppliedForProfile joins config to profile using kind/namespace/name
// and verifies profile UID ownership whenever both sides record an unambiguous
// UID. It distinguishes missing configuration, missing profile group, owner UID
// mismatch, and a recorded (possibly empty) group.
func ResolveAppliedForProfile(config, profile *unstructured.Unstructured) (*AppliedGroup, AppliedState) {
	if config == nil {
		return nil, AppliedStateNoConfiguration
	}
	if profile == nil || !isClusterConfigurationObject(config) {
		return nil, AppliedStateNoProfileGroup
	}
	wantKind := profile.GetKind()
	wantNS := ""
	if wantKind == "Profile" {
		wantNS = profile.GetNamespace()
	}
	wantName := profile.GetName()
	wantUID := string(profile.GetUID())

	for _, pg := range parseConfigAppliedGroups(config) {
		if pg.group.Kind != wantKind || pg.group.Namespace != wantNS || pg.group.Name != wantName {
			continue
		}
		if wantUID != "" && matchConfigGroupOwner(pg, wantUID) == OwnerBindingMismatch {
			return nil, AppliedStateOwnerMismatch
		}
		g := pg.group
		g.State = AppliedStateRecorded
		return &g, AppliedStateRecorded
	}
	return nil, AppliedStateNoProfileGroup
}

func extractAppliedFeatures(features []any) ([]AppliedResource, []AppliedChart) {
	var resources []AppliedResource
	var charts []AppliedChart
	for _, rawFeature := range features {
		fm, ok := rawFeature.(map[string]any)
		if !ok {
			continue
		}
		for _, rawRes := range nestedSlice(fm, "resources") {
			rm, ok := rawRes.(map[string]any)
			if !ok {
				continue
			}
			depType := nestedString(rm, "deploymentType")
			if depType == "" {
				depType = "Remote"
			}
			resources = append(resources, AppliedResource{
				Group:           nestedString(rm, "group"),
				Kind:            nestedString(rm, "kind"),
				Namespace:       nestedString(rm, "namespace"),
				Name:            nestedString(rm, "name"),
				LastAppliedTime: nestedString(rm, "lastAppliedTime"),
				DeploymentType:  depType,
			})
		}
		for _, rawChart := range nestedSlice(fm, "charts") {
			cm, ok := rawChart.(map[string]any)
			if !ok {
				continue
			}
			charts = append(charts, AppliedChart{
				ReleaseName:      nestedString(cm, "releaseName"),
				ReleaseNamespace: nestedString(cm, "namespace"),
				ChartVersion:     nestedString(cm, "chartVersion"),
				RepoURL:          nestedString(cm, "repoURL"),
				LastAppliedTime:  nestedString(cm, "lastAppliedTime"),
			})
		}
	}
	return resources, charts
}

func redactRepoURL(raw string, redact func(string) string) string {
	if raw == "" {
		return ""
	}
	if redact != nil {
		raw = redact(raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	if _, hasPass := u.User.Password(); hasPass {
		return strings.Replace(raw, u.User.String()+"@", u.User.Username()+":[REDACTED]@", 1)
	}
	if user := u.User.Username(); user != "" && user != "[REDACTED]" {
		return strings.Replace(raw, user+"@", "[REDACTED]@", 1)
	}
	return raw
}

func isClusterConfigurationObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	return resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == ConfigGroup && obj.GetKind() == "ClusterConfiguration"
}

func isClusterReportObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	return resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == ConfigGroup && obj.GetKind() == "ClusterReport"
}

func clusterRefFromTypeLabel(namespace, name, clusterType string) (ClusterRef, bool) {
	if namespace == "" || name == "" {
		return ClusterRef{}, false
	}
	switch clusterType {
	case "Capi":
		return ClusterRef{
			Group:     CAPIGroup,
			Kind:      "Cluster",
			Namespace: namespace,
			Name:      name,
		}, true
	case "Sveltos":
		return ClusterRef{
			Group:     ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: namespace,
			Name:      name,
		}, true
	default:
		return ClusterRef{}, false
	}
}

func indexConfigurations(configs []*unstructured.Unstructured) map[TargetKey]*unstructured.Unstructured {
	byTarget := make(map[TargetKey]*unstructured.Unstructured, len(configs))
	for _, cfg := range configs {
		if !isClusterConfigurationObject(cfg) {
			continue
		}
		labels := cfg.GetLabels()
		ref, ok := clusterRefFromTypeLabel(cfg.GetNamespace(), labels["projectsveltos.io/cluster-name"], labels["projectsveltos.io/cluster-type"])
		if !ok {
			continue
		}
		byTarget[ref.Key()] = cfg
	}
	return byTarget
}

func compareReportPreference(a, b *unstructured.Unstructured, canonicalName string) int {
	aCanon := canonicalName != "" && a.GetName() == canonicalName
	bCanon := canonicalName != "" && b.GetName() == canonicalName
	if aCanon != bCanon {
		if aCanon {
			return -1
		}
		return 1
	}
	ta, aOK := parseTimestamp(formatObjectTimestamp(a, "creationTimestamp"))
	tb, bOK := parseTimestamp(formatObjectTimestamp(b, "creationTimestamp"))
	switch {
	case aOK && !bOK:
		return -1
	case !aOK && bOK:
		return 1
	case aOK && bOK && !ta.Equal(tb):
		if ta.After(tb) {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(a.GetName(), b.GetName()),
		cmp.Compare(a.GetNamespace(), b.GetNamespace()),
		cmp.Compare(string(a.GetUID()), string(b.GetUID())),
	)
}

func indexReports(reports []*unstructured.Unstructured) map[string]map[TargetKey]*unstructured.Unstructured {
	byOwner := make(map[string]map[TargetKey]*unstructured.Unstructured)
	for _, rep := range reports {
		if !isClusterReportObject(rep) {
			continue
		}
		storedNS := rep.GetNamespace()
		clusterNS := nestedString(rep.Object, "spec", "clusterNamespace")
		if storedNS == "" || clusterNS != storedNS {
			continue
		}
		ref, ok := clusterRefFromTypeLabel(
			clusterNS,
			nestedString(rep.Object, "spec", "clusterName"),
			rep.GetLabels()["projectsveltos.io/cluster-type"],
		)
		if !ok {
			continue
		}
		key := normalizeTargetKey(ref.Key())
		for _, owner := range rep.GetOwnerReferences() {
			uid := string(owner.UID)
			if uid == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup ||
				(owner.Kind != "ClusterProfile" && owner.Kind != "Profile") {
				continue
			}
			m := byOwner[uid]
			if m == nil {
				m = make(map[TargetKey]*unstructured.Unstructured)
				byOwner[uid] = m
			}
			canonicalName := ClusterReportName(owner.Kind, owner.Name, ref)
			if cur := m[key]; cur == nil || compareReportPreference(rep, cur, canonicalName) < 0 {
				m[key] = rep
			}
		}
	}
	return byOwner
}

type planConflict struct {
	Kind          string
	Namespace     string
	Name          string
	IsHelmRelease bool
}

func reportForTarget(
	profile *unstructured.Unstructured,
	ownedReports map[TargetKey]*unstructured.Unstructured,
	key TargetKey,
	ref ClusterRef,
	summary *unstructured.Unstructured,
) *unstructured.Unstructured {
	if len(ownedReports) == 0 {
		return nil
	}
	rep := ownedReports[normalizeTargetKey(key)]
	if rep == nil {
		return nil
	}
	targetNS := ref.Namespace
	if summary != nil && summary.GetNamespace() != "" {
		targetNS = summary.GetNamespace()
	}
	if rep.GetNamespace() == "" || rep.GetNamespace() != targetNS {
		return nil
	}
	if profile != nil && profile.GetKind() == "Profile" && rep.GetNamespace() != profile.GetNamespace() {
		return nil
	}
	return rep
}

func extractPlanConflicts(report *unstructured.Unstructured) []planConflict {
	if !isClusterReportObject(report) {
		return nil
	}
	plan := ReadPlanWithOptions(nil, report, nil, nil, ReadPlanOptions{Detail: PlanDetailStructure})
	var out []planConflict
	for _, e := range plan.Entries {
		if e.Action != "Conflict" {
			continue
		}
		out = append(out, planConflict{
			Kind:          e.Ref.Kind,
			Namespace:     e.Ref.Namespace,
			Name:          e.Ref.Name,
			IsHelmRelease: e.Category == PlanEntryCategoryHelmRelease,
		})
	}
	return out
}

func formatPlanConflictObject(c planConflict) string {
	var ref string
	switch {
	case c.Namespace != "" && c.Name != "":
		ref = c.Namespace + "/" + c.Name
	default:
		ref = firstNonEmpty(c.Name, c.Namespace)
	}
	switch {
	case c.Kind != "" && ref != "":
		return c.Kind + " " + ref
	default:
		return firstNonEmpty(c.Kind, ref, "resource")
	}
}

func formatPlanConflictReason(conflicts []planConflict) string {
	if len(conflicts) == 0 {
		return ""
	}
	first := formatPlanConflictObject(conflicts[0])
	if len(conflicts) == 1 {
		return fmt.Sprintf("%s would conflict with another profile", first)
	}
	return fmt.Sprintf("%s and %d more would conflict with another profile", first, len(conflicts)-1)
}

// ReadPlanOptions configures dry-run plan parsing in ReadPlanWithOptions.
type ReadPlanOptions struct {
	Detail               PlanDetailLevel
	StructureReason      PlanStructureReason
	WithholdSecretSource bool
	IncludeNoAction      bool
	Redact               func(string) string
}

func tallyPlanAction(counts *PlanActionCounts, action string, isRelease bool) {
	if isRelease {
		switch action {
		case "Install":
			counts.Create++
		case "Upgrade", "Update Values":
			counts.Update++
		case "Delete":
			counts.Delete++
		case "Conflict":
			counts.Conflict++
		case "No Action":
			counts.NoAction++
		case "Error":
			counts.Error++
		default:
			counts.Other++
		}
		return
	}
	switch action {
	case "Create":
		counts.Create++
	case "Update":
		counts.Update++
	case "Delete":
		counts.Delete++
	case "Conflict":
		counts.Conflict++
	case "No Action":
		counts.NoAction++
	case "Error":
		counts.Error++
	default:
		counts.Other++
	}
}

func classifyPlanPreviewState(counts PlanActionCounts, failed, pending []string) PlanPreviewState {
	switch {
	case counts.Error > 0 || len(failed) > 0:
		return PlanPreviewError
	case counts.Conflict > 0:
		return PlanPreviewWouldConflict
	case counts.Create > 0 || counts.Update > 0 || counts.Delete > 0:
		return PlanPreviewChanges
	case counts.Other > 0:
		return PlanPreviewOther
	case len(pending) > 0:
		return ""
	default:
		return PlanPreviewClean
	}
}

// ReadPlanWithOptions parses a Sveltos ClusterReport with explicit detail
// level, secret-source withholding, and redaction. PlanDetailStructure retains
// only entry structure (source, action, ref, version) and withholds all diffs
// and free-form messages so structure-only readers neither read nor distinguish
// report messages via plan hashes. PlanDetailFull withholds Secret and
// Helm-values diffs and passes remaining diffs and messages through opts.Redact.
// When WithholdSecretSource is true at PlanDetailFull, every non-empty diff and
// Sveltos message is collapsed to a uniform withheld reason so plan hashes
// cannot distinguish withheld contents.
func ReadPlanWithOptions(
	profile, report *unstructured.Unstructured,
	target *ClusterRef,
	summary *unstructured.Unstructured,
	opts ReadPlanOptions,
) Plan {
	detail := opts.Detail
	if detail != PlanDetailStructure {
		detail = PlanDetailFull
	}
	withholdSecretSource := opts.WithholdSecretSource
	redact := opts.Redact
	var profileSpec map[string]any
	if profile != nil {
		profileSpec = nestedMap(profile.Object, "spec")
	}
	dryRunRemoval := isDryRunRemovalPreviewSummary(profile, summary)
	var configured []string
	if dryRunRemoval {
		configured = configuredFeatureIDs(nestedMap(summary.Object, "spec", "clusterProfileSpec"))
	} else {
		configured = configuredFeatureIDs(profileSpec)
	}

	var status map[string]any
	if isClusterReportObject(report) {
		status = nestedMap(report.Object, "status")
	}

	var counts PlanActionCounts
	var excludedNoAction int
	rawCountByFeature := map[string]int{}

	parseResources := func(source, featureID string, raw []any) []PlanEntry {
		if len(raw) == 0 {
			return nil
		}
		out := make([]PlanEntry, 0, len(raw))
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			res := nestedMap(m, "resource")
			if res == nil {
				continue
			}
			rawCountByFeature[featureID]++
			action := nestedString(m, "action")
			if action == "" {
				action = "Unknown"
			}
			tallyPlanAction(&counts, action, false)
			if !opts.IncludeNoAction && action == "No Action" {
				excludedNoAction++
				continue
			}
			group := nestedString(res, "group")
			kind := nestedString(res, "kind")
			entry := PlanEntry{
				Source:   source,
				Category: PlanEntryCategoryResource,
				Action:   action,
				Ref: PlanEntryRef{
					Group:     group,
					Kind:      kind,
					Namespace: nestedString(res, "namespace"),
					Name:      nestedString(res, "name"),
				},
			}
			if detail == PlanDetailFull {
				applyPlanMessage(&entry, nestedString(m, "message"), kind == "Secret" && group == "", false, withholdSecretSource, redact)
			}
			out = append(out, entry)
		}
		return out
	}

	var helm []PlanEntry
	for _, item := range nestedSlice(status, "releaseReports") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rawCountByFeature["Helm"]++
		action := nestedString(m, "action")
		if action == "" {
			action = "Unknown"
		}
		tallyPlanAction(&counts, action, true)
		if !opts.IncludeNoAction && action == "No Action" {
			excludedNoAction++
			continue
		}
		chartName := nestedString(m, "chartName")
		releaseName := nestedString(m, "releaseName")
		releaseNS := nestedString(m, "releaseNamespace")
		entry := PlanEntry{
			Source:   "helm",
			Category: PlanEntryCategoryHelmRelease,
			Action:   action,
			Ref: PlanEntryRef{
				Kind:             "Helm release",
				Namespace:        releaseNS,
				Name:             firstNonEmpty(releaseName, chartName),
				ChartName:        chartName,
				ReleaseName:      releaseName,
				ReleaseNamespace: releaseNS,
			},
			Version: nestedString(m, "chartVersion"),
		}
		if detail == PlanDetailFull {
			applyPlanMessage(&entry, nestedString(m, "message"), false, true, withholdSecretSource, redact)
		}
		helm = append(helm, entry)
	}
	helm = append(helm, parseResources("helm", "Helm", nestedSlice(status, "helmResourceReports"))...)
	resEntries := parseResources("resources", "Resources", nestedSlice(status, "resourceReports"))
	kustEntries := parseResources("kustomize", "Kustomize", nestedSlice(status, "kustomizeResourceReports"))

	entries := make([]PlanEntry, 0, len(helm)+len(resEntries)+len(kustEntries))
	entries = append(entries, helm...)
	entries = append(entries, resEntries...)
	entries = append(entries, kustEntries...)

	var pending []string
	for _, src := range configured {
		if rawCountByFeature[src] == 0 {
			pending = append(pending, src)
		}
	}

	withheldSeen := make(map[PlanWithheldReason]bool)
	var withheldReasons []PlanWithheldReason
	addWithheld := func(r PlanWithheldReason) {
		if r == "" || withheldSeen[r] {
			return
		}
		withheldSeen[r] = true
		withheldReasons = append(withheldReasons, r)
	}
	for _, e := range entries {
		addWithheld(e.WithheldReason)
	}
	var structureReason PlanStructureReason
	if detail == PlanDetailStructure {
		structureReason = opts.StructureReason
		if structureReason == PlanStructureOwnerUnresolved {
			addWithheld(WithheldOwnerUnresolved)
		}
	}
	slices.Sort(withheldReasons)

	var failed []string
	if summary != nil {
		evalSpec := nestedMap(summary.Object, "spec", "clusterProfileSpec")
		if evalSpec == nil {
			evalSpec = profileSpec
		}
		var helmConflicts []rawHelmRelease
		for _, r := range readRawHelmReleases(summary) {
			if r.status == "Conflict" {
				helmConflicts = append(helmConflicts, r)
			}
		}
		rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
		for _, src := range configuredFeatureIDs(evalSpec) {
			for _, item := range rawFeatures {
				fm, ok := item.(map[string]any)
				if !ok || nestedString(fm, "featureID") != src {
					continue
				}
				ef := EffectiveFeatureState(fm, true)
				if ef.Failing && !(src == "Helm" && helmConflictExplainsFailure(ef.FailureMessage, helmConflicts)) {
					failed = append(failed, src)
					break
				}
			}
		}
	}

	totalRaw := counts.Create + counts.Update + counts.Delete + counts.Conflict + counts.NoAction + counts.Error + counts.Other
	var state PlanState
	var previewState PlanPreviewState
	var actionCounts *PlanActionCounts
	var freshness *PlanFreshness
	if totalRaw == 0 {
		state = PlanStatePending
	} else {
		state = PlanStateReported
		previewState = classifyPlanPreviewState(counts, failed, pending)
		c := counts
		actionCounts = &c

		var previous bool
		if dryRunRemoval {
			specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
			if specCopy != nil && (nestedString(specCopy, "syncMode") != "DryRun" || len(configuredFeatureIDs(specCopy)) > 0) {
				previous = true
			} else {
				previous = !isDryRunRemovalReport(entries)
			}
		} else {
			previous = planSpecMismatch(profile, summary)
		}
		if previous {
			freshness = &PlanFreshness{
				Status: PlanFreshnessPreviousSpec,
				Basis:  PlanFreshnessBasisSpecCopyDiff,
			}
		} else {
			freshness = &PlanFreshness{
				Status: PlanFreshnessUnknown,
			}
		}
	}

	plan := Plan{
		State:                   state,
		Detail:                  detail,
		StructureReason:         structureReason,
		PreviewState:            previewState,
		ActionCounts:            actionCounts,
		Freshness:               freshness,
		Pending:                 pending,
		Failed:                  failed,
		WithheldReasons:         withheldReasons,
		EntriesExcludedNoAction: excludedNoAction,
		Entries:                 entries,
		EntriesTotal:            len(entries),
	}
	plan.Summary = formatPlanSummary(plan)
	return plan
}

// isDryRunRemovalPreviewSummary reports whether summary is a DryRun removal
// preview kept alive by addon-controller after a selector narrowed (unmatched,
// non-deleting summary on a non-deleting DryRun profile).
func isDryRunRemovalPreviewSummary(profile, summary *unstructured.Unstructured) bool {
	if profile == nil || summary == nil {
		return false
	}
	if nestedString(profile.Object, "spec", "syncMode") != "DryRun" || profile.GetDeletionTimestamp() != nil {
		return false
	}
	if isSummaryCleaning(summary) {
		return false
	}
	if IsPaused(profile) && !hasNonNilField(profile.Object, "status", "matchingClusters") {
		return false
	}
	ref, ok := SummaryTarget(summary)
	if !ok {
		return false
	}
	key := normalizeTargetKey(ref.Key())
	for _, m := range extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")) {
		if normalizeTargetKey(m.Key()) == key {
			return false
		}
	}
	return true
}

func isDryRunRemovalReport(entries []PlanEntry) bool {
	hasDelete := false
	for _, e := range entries {
		switch e.Action {
		case "Delete":
			hasDelete = true
		case "Error":
		default:
			return false
		}
	}
	return hasDelete
}

func planSpecMismatch(profile, summary *unstructured.Unstructured) bool {
	if profile == nil || summary == nil {
		return false
	}
	specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
	return specCopy != nil && !profileSpecMatches(profile, specCopy)
}

func applyPlanMessage(entry *PlanEntry, message string, isCoreSecret, isRelease, withholdSecretSource bool, redact func(string) string) {
	if message == "" {
		return
	}
	isDiff := strings.HasPrefix(strings.TrimLeft(message, " \t\r\n"), "--- ")
	if isCoreSecret && (isDiff || message == k8score.SveltosSecretDiffWithheld) {
		entry.WithheldReason = WithheldSecretObject
		entry.WithheldContent = WithheldContentDiff
		return
	}
	if isRelease && (isDiff || message == k8score.SveltosValuesDiffWithheld) {
		entry.WithheldReason = WithheldHelmValues
		entry.WithheldContent = WithheldContentDiff
		return
	}
	if withholdSecretSource {
		entry.WithheldReason = WithheldSecretSourceProfile
		if isDiff {
			entry.WithheldContent = WithheldContentDiff
		} else {
			entry.WithheldContent = WithheldContentMessage
		}
		return
	}
	if isDiff {
		if redact != nil {
			message = redact(message)
		}
		entry.Diff = message
		return
	}
	if redact != nil {
		message = redact(message)
	}
	entry.Note = message
}

var planActionLabels = map[string]string{
	"Create":        "create",
	"Install":       "install",
	"Update":        "update",
	"Update Values": "values update",
	"Upgrade":       "upgrade",
	"Delete":        "delete",
	"Conflict":      "conflict",
	"Error":         "error",
}

func formatPlanSummary(plan Plan) string {
	var order []string
	counts := make(map[string]int)
	for _, entry := range plan.Entries {
		if entry.Action == "No Action" {
			continue
		}
		label, ok := planActionLabels[entry.Action]
		if !ok {
			label = "unrecognized action"
		}
		if _, seen := counts[label]; !seen {
			order = append(order, label)
		}
		counts[label]++
	}
	var actions []string
	for _, label := range order {
		n := counts[label]
		if n == 1 {
			actions = append(actions, fmt.Sprintf("1 %s", label))
		} else {
			actions = append(actions, fmt.Sprintf("%d %ss", n, label))
		}
	}

	var parts []string
	if plan.State == PlanStatePending {
		if len(plan.Failed) > 0 {
			parts = append(parts, "Plan incomplete (feature failed)")
		} else {
			parts = append(parts, "Plan pending")
		}
		return strings.Join(parts, " · ")
	}
	if len(plan.Pending) > 0 {
		parts = append(parts, "Plan pending")
	}
	if plan.State == PlanStateReported && len(actions) == 0 {
		if len(plan.Failed) > 0 {
			parts = append(parts, "Plan incomplete (feature failed)")
		} else if len(plan.Pending) == 0 {
			parts = append(parts, "No changes reported")
		}
	}
	parts = append(parts, actions...)
	if plan.ActionCounts != nil && plan.ActionCounts.Other > 0 {
		parts = append(parts, "plan may be partial")
	}
	return strings.Join(parts, " · ")
}

type planOutlineEntry struct {
	Source   string            `json:"source"`
	Category PlanEntryCategory `json:"category"`
	Action   string            `json:"action"`
	Ref      PlanEntryRef      `json:"ref"`
	Version  string            `json:"version,omitempty"`
}

type planOutlineDigest struct {
	State                   PlanState           `json:"state"`
	Detail                  PlanDetailLevel     `json:"detail,omitempty"`
	StructureReason         PlanStructureReason `json:"structureReason,omitempty"`
	PreviewState            PlanPreviewState    `json:"previewState,omitempty"`
	ActionCounts            *PlanActionCounts   `json:"actionCounts,omitempty"`
	Freshness               *PlanFreshness      `json:"freshness,omitempty"`
	Pending                 []string            `json:"pending"`
	Failed                  []string            `json:"failed"`
	EntriesExcludedNoAction int                 `json:"entriesExcludedNoAction,omitempty"`
	Entries                 []planOutlineEntry  `json:"entries"`
}

func planOutlineKey(plan Plan) string {
	entries := make([]planOutlineEntry, len(plan.Entries))
	for i, e := range plan.Entries {
		entries[i] = planOutlineEntry{
			Source:   e.Source,
			Category: e.Category,
			Action:   e.Action,
			Ref:      e.Ref,
			Version:  e.Version,
		}
	}
	slices.SortFunc(entries, func(a, b planOutlineEntry) int {
		return cmp.Or(
			cmp.Compare(a.Source, b.Source),
			cmp.Compare(a.Category, b.Category),
			cmp.Compare(a.Action, b.Action),
			cmp.Compare(a.Ref.Group, b.Ref.Group),
			cmp.Compare(a.Ref.Kind, b.Ref.Kind),
			cmp.Compare(a.Ref.Namespace, b.Ref.Namespace),
			cmp.Compare(a.Ref.Name, b.Ref.Name),
			cmp.Compare(a.Ref.ChartName, b.Ref.ChartName),
			cmp.Compare(a.Ref.ReleaseName, b.Ref.ReleaseName),
			cmp.Compare(a.Ref.ReleaseNamespace, b.Ref.ReleaseNamespace),
			cmp.Compare(a.Version, b.Version),
		)
	})
	pending := slices.Clone(plan.Pending)
	slices.Sort(pending)
	failed := slices.Clone(plan.Failed)
	slices.Sort(failed)
	raw, _ := json.Marshal(planOutlineDigest{
		State:                   plan.State,
		Detail:                  plan.Detail,
		StructureReason:         plan.StructureReason,
		PreviewState:            plan.PreviewState,
		ActionCounts:            plan.ActionCounts,
		Freshness:               plan.Freshness,
		Pending:                 pending,
		Failed:                  failed,
		EntriesExcludedNoAction: plan.EntriesExcludedNoAction,
		Entries:                 entries,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func stripPlanToOutline(plan Plan) (Plan, bool) {
	out := plan
	out.WithheldReasons = nil
	truncated := plan.Truncated
	if out.EntriesTotal == 0 && len(out.Entries) > 0 {
		out.EntriesTotal = len(out.Entries)
	}
	src := out.Entries
	if len(src) > MaxPlanEntriesPerTarget {
		src = src[:MaxPlanEntriesPerTarget]
		truncated = true
	}
	if len(src) > 0 {
		outline := make([]PlanEntry, len(src))
		for i, e := range src {
			outline[i] = PlanEntry{
				Source:   e.Source,
				Category: e.Category,
				Action:   e.Action,
				Ref:      e.Ref,
				Version:  e.Version,
			}
		}
		out.Entries = outline
	}
	out.Truncated = truncated
	return out, truncated
}

// groupPlansByOutline groups targets by their visible action/ref outline.
// Concrete per-target diffs and notes are omitted from grouped entries so
// differing targets sharing an outline never cross-display another target's diff.
func groupPlansByOutline(items []TargetPlan) ([]PlanGroup, bool) {
	if len(items) == 0 {
		return []PlanGroup{}, false
	}

	type grouped struct {
		key      string
		group    *PlanGroup
		withheld map[PlanWithheldReason]bool
	}
	var order []*grouped
	byKey := make(map[string]*grouped, len(items))
	addWithheld := func(gr *grouped, plan Plan) {
		for _, r := range plan.WithheldReasons {
			if r != "" {
				gr.withheld[r] = true
			}
		}
		for _, e := range plan.Entries {
			if e.WithheldReason != "" {
				gr.withheld[e.WithheldReason] = true
			}
		}
	}
	for _, item := range items {
		key := planOutlineKey(item.Plan)
		if gr, ok := byKey[key]; ok {
			gr.group.Targets = append(gr.group.Targets, item.Target)
			addWithheld(gr, item.Plan)
		} else {
			gr := &grouped{
				key: key,
				group: &PlanGroup{
					Plan:          item.Plan,
					GroupingBasis: PlanGroupBasisActionOutline,
					Targets:       []ClusterRef{item.Target},
				},
				withheld: make(map[PlanWithheldReason]bool),
			}
			addWithheld(gr, item.Plan)
			byKey[key] = gr
			order = append(order, gr)
		}
	}

	slices.SortFunc(order, func(a, b *grouped) int {
		if c := cmp.Compare(len(b.group.Targets), len(a.group.Targets)); c != 0 {
			return c
		}
		if len(a.group.Targets) > 0 && len(b.group.Targets) > 0 {
			if c := cmp.Or(
				cmp.Compare(a.group.Targets[0].Namespace, b.group.Targets[0].Namespace),
				cmp.Compare(a.group.Targets[0].Name, b.group.Targets[0].Name),
				cmp.Compare(a.group.Targets[0].Kind, b.group.Targets[0].Kind),
			); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.key, b.key)
	})

	groups := make([]PlanGroup, len(order))
	anyTruncated := false
	for i, item := range order {
		g := *item.group
		g.TargetsTotal = len(g.Targets)
		var truncated bool
		g.Plan, truncated = stripPlanToOutline(g.Plan)
		if len(item.withheld) > 0 {
			reasons := make([]PlanWithheldReason, 0, len(item.withheld))
			for r := range item.withheld {
				reasons = append(reasons, r)
			}
			slices.Sort(reasons)
			g.WithheldReasons = reasons
		}
		if truncated {
			anyTruncated = true
		}
		groups[i] = g
	}
	return groups, anyTruncated
}

func boundPlan(plan Plan, remainingDiff int, redact func(string) string) (Plan, int, bool) {
	out := plan
	truncated := plan.Truncated
	if out.EntriesTotal == 0 && len(out.Entries) > 0 {
		out.EntriesTotal = len(out.Entries)
	}
	srcEntries := out.Entries
	if len(srcEntries) > MaxPlanEntriesPerTarget {
		srcEntries = srcEntries[:MaxPlanEntriesPerTarget]
		truncated = true
	}
	if len(srcEntries) > 0 {
		bounded := make([]PlanEntry, len(srcEntries))
		for i, e := range srcEntries {
			if e.Note != "" {
				e.Note = clipDiagnostic(redact, e.Note, MaxDiagnosticBytes)
			}
			if e.Diff != "" {
				if redact != nil {
					e.Diff = redact(e.Diff)
				}
				capBytes := min(MaxPlanDiffBytes, remainingDiff)
				if capBytes <= 0 {
					e.Diff = ""
					e.DiffTruncated = true
					truncated = true
				} else if len(e.Diff) > capBytes {
					e.Diff = truncateDiagnostic(e.Diff, capBytes)
					e.DiffTruncated = true
					truncated = true
					remainingDiff -= len(e.Diff)
				} else {
					remainingDiff -= len(e.Diff)
				}
			}
			bounded[i] = e
		}
		out.Entries = bounded
	}
	out.Truncated = truncated
	return out, max(remainingDiff, 0), truncated
}

func boundAppliedEvidence(grp *AppliedGroup, state AppliedState, maxResources, maxCharts int, redact func(string) string) (*AppliedEvidence, bool) {
	if grp == nil {
		ev := &AppliedEvidence{State: state}
		if state == AppliedStateOwnerMismatch {
			ev.Unavailable = "ClusterConfiguration records belong to a different profile UID."
		}
		return ev, false
	}
	resTotal := len(grp.Resources)
	chartTotal := len(grp.Charts)
	truncated := grp.Truncated

	res := grp.Resources
	if len(res) > maxResources {
		res = res[:maxResources]
		truncated = true
	}
	charts := grp.Charts
	if len(charts) > maxCharts {
		charts = charts[:maxCharts]
		truncated = true
	}
	var outRes []AppliedResource
	if len(res) > 0 {
		outRes = make([]AppliedResource, len(res))
		copy(outRes, res)
	}
	var outCharts []AppliedChart
	if len(charts) > 0 {
		outCharts = make([]AppliedChart, len(charts))
		for i, c := range charts {
			if c.RepoURL != "" {
				c.RepoURL = redactRepoURL(c.RepoURL, redact)
			}
			outCharts[i] = c
		}
	}
	return &AppliedEvidence{
		State:          AppliedStateRecorded,
		UID:            grp.UID,
		Resources:      outRes,
		Charts:         outCharts,
		ResourcesTotal: resTotal,
		ChartsTotal:    chartTotal,
		Truncated:      truncated,
	}, truncated
}

func boundClusterAppliedGroups(groups []AppliedGroup, maxResources, maxCharts int, redact func(string) string) ([]AppliedGroup, bool) {
	if len(groups) == 0 {
		return []AppliedGroup{}, false
	}
	remRes := maxResources
	remCharts := maxCharts
	anyTruncated := false
	out := make([]AppliedGroup, 0, len(groups))
	for _, grp := range groups {
		state := grp.State
		if state == "" {
			state = AppliedStateRecorded
		}
		g := AppliedGroup{
			State:           state,
			Historical:      grp.Historical,
			Kind:            grp.Kind,
			Namespace:       grp.Namespace,
			Name:            grp.Name,
			UID:             grp.UID,
			ResourcesTotal:  len(grp.Resources),
			ChartsTotal:     len(grp.Charts),
			Truncated:       grp.Truncated,
			Unavailable:     grp.Unavailable,
			UnavailableCode: grp.UnavailableCode,
		}
		if len(grp.Resources) > 0 {
			take := min(len(grp.Resources), remRes)
			if take < len(grp.Resources) {
				g.Truncated = true
				anyTruncated = true
			}
			if take > 0 {
				g.Resources = make([]AppliedResource, take)
				copy(g.Resources, grp.Resources[:take])
				remRes -= take
			}
		}
		if len(grp.Charts) > 0 {
			take := min(len(grp.Charts), remCharts)
			if take < len(grp.Charts) {
				g.Truncated = true
				anyTruncated = true
			}
			if take > 0 {
				g.Charts = make([]AppliedChart, take)
				for i, c := range grp.Charts[:take] {
					if c.RepoURL != "" {
						c.RepoURL = redactRepoURL(c.RepoURL, redact)
					}
					g.Charts[i] = c
				}
				remCharts -= take
			}
		}
		out = append(out, g)
	}
	return out, anyTruncated
}
