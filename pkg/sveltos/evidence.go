package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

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

// ReadAppliedGroups extracts all per-profile applied object and Helm release
// groups recorded in a Sveltos ClusterConfiguration's status, attaching each
// group's owning profile UID from the group record or configuration
// ownerReferences when present.
func ReadAppliedGroups(config *unstructured.Unstructured) []AppliedGroup {
	if !isClusterConfigurationObject(config) {
		return nil
	}
	ownerUIDs := configOwnerUIDs(config)
	resolveUID := func(kind, name string, entry map[string]any) string {
		if uid := firstNonEmpty(nestedString(entry, "uid"), nestedString(entry, "clusterProfileUID"), nestedString(entry, "profileUID")); uid != "" {
			return uid
		}
		if uids := ownerUIDs[profileOwnerKey{kind: kind, name: name}]; len(uids) == 1 {
			return uids[0]
		}
		return ""
	}
	var out []AppliedGroup
	for _, raw := range nestedSlice(config.Object, "status", "clusterProfileResources") {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := nestedString(entry, "clusterProfileName")
		if name == "" {
			continue
		}
		resources, charts := extractAppliedFeatures(nestedSlice(entry, "Features"))
		out = append(out, AppliedGroup{
			State:          AppliedStateRecorded,
			Kind:           "ClusterProfile",
			Name:           name,
			UID:            resolveUID("ClusterProfile", name, entry),
			Resources:      resources,
			Charts:         charts,
			ResourcesTotal: len(resources),
			ChartsTotal:    len(charts),
		})
	}
	configNS := config.GetNamespace()
	for _, raw := range nestedSlice(config.Object, "status", "profileResources") {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := nestedString(entry, "profileName")
		if name == "" {
			continue
		}
		resources, charts := extractAppliedFeatures(nestedSlice(entry, "Features"))
		out = append(out, AppliedGroup{
			State:          AppliedStateRecorded,
			Kind:           "Profile",
			Namespace:      configNS,
			Name:           name,
			UID:            resolveUID("Profile", name, entry),
			Resources:      resources,
			Charts:         charts,
			ResourcesTotal: len(resources),
			ChartsTotal:    len(charts),
		})
	}
	return out
}

// ResolveAppliedForProfile joins config to profile using kind/namespace/name
// and verifies profile UID ownership whenever both sides record a UID. It
// distinguishes missing configuration, missing profile group, owner UID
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
	ownerUIDs := configOwnerUIDs(config)[profileOwnerKey{kind: wantKind, name: wantName}]

	for _, grp := range ReadAppliedGroups(config) {
		if grp.Kind != wantKind || grp.Namespace != wantNS || grp.Name != wantName {
			continue
		}
		if wantUID != "" {
			switch {
			case grp.UID != "" && grp.UID != wantUID:
				return nil, AppliedStateOwnerMismatch
			case grp.UID == "" && len(ownerUIDs) > 0:
				if !slices.Contains(ownerUIDs, wantUID) {
					return nil, AppliedStateOwnerMismatch
				}
				grp.UID = wantUID
			}
		}
		g := grp
		g.State = AppliedStateRecorded
		return &g, AppliedStateRecorded
	}
	return nil, AppliedStateNoProfileGroup
}

// ReadAppliedForProfile returns the applied resources and Helm charts recorded
// for profile in config, or nil when config is absent, has no entry for
// profile, or records a different owner UID.
func ReadAppliedForProfile(config, profile *unstructured.Unstructured) *AppliedGroup {
	grp, state := ResolveAppliedForProfile(config, profile)
	if state != AppliedStateRecorded {
		return nil
	}
	return grp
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
			resources = append(resources, AppliedResource{
				Group:           nestedString(rm, "group"),
				Kind:            nestedString(rm, "kind"),
				Namespace:       nestedString(rm, "namespace"),
				Name:            nestedString(rm, "name"),
				LastAppliedTime: nestedString(rm, "lastAppliedTime"),
				DeploymentType:  nestedString(rm, "deploymentType"),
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

// ReportIndex holds ClusterReports indexed by owning profile UID and target
// cluster key, selecting one report deterministically when duplicates exist.
type ReportIndex struct {
	byOwner map[string]map[TargetKey]*unstructured.Unstructured
}

// IndexReports builds a ReportIndex over reports once so callers can evaluate
// multiple ClusterSummaries without re-scanning the report list.
func IndexReports(reports []*unstructured.Unstructured) *ReportIndex {
	if len(reports) == 0 {
		return &ReportIndex{}
	}
	return &ReportIndex{byOwner: indexReports(reports)}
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
	ta := reportLastUpdatedTime(a)
	tb := reportLastUpdatedTime(b)
	switch {
	case !ta.IsZero() && tb.IsZero():
		return -1
	case ta.IsZero() && !tb.IsZero():
		return 1
	case !ta.IsZero() && !tb.IsZero() && !ta.Equal(tb):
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

// extractPlanConflicts inspects only ClusterReport entry structure (action,
// kind, namespace, name), never diffs or free-form messages.
func extractPlanConflicts(report *unstructured.Unstructured) []planConflict {
	if !isClusterReportObject(report) {
		return nil
	}
	status := nestedMap(report.Object, "status")
	if status == nil {
		return nil
	}
	var out []planConflict
	for _, item := range nestedSlice(status, "releaseReports") {
		m, ok := item.(map[string]any)
		if !ok || nestedString(m, "action") != "Conflict" {
			continue
		}
		out = append(out, planConflict{
			Kind:          "Helm release",
			Namespace:     nestedString(m, "releaseNamespace"),
			Name:          firstNonEmpty(nestedString(m, "releaseName"), nestedString(m, "chartName")),
			IsHelmRelease: true,
		})
	}
	for _, field := range []string{"helmResourceReports", "resourceReports", "kustomizeResourceReports"} {
		for _, item := range nestedSlice(status, field) {
			m, ok := item.(map[string]any)
			if !ok || nestedString(m, "action") != "Conflict" {
				continue
			}
			res := nestedMap(m, "resource")
			if res == nil {
				continue
			}
			out = append(out, planConflict{
				Kind:      nestedString(res, "kind"),
				Namespace: nestedString(res, "namespace"),
				Name:      nestedString(res, "name"),
			})
		}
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

// ReadPlan parses a redacted Sveltos ClusterReport against profile and optional
// target/summary context at full detail level, returning the full untruncated
// Plan with its canonical SHA-256 Hash computed over the full content before
// any truncation.
//
// As defense-in-depth, any unredacted unified diff on a core Secret or Helm
// release report is withheld in the returned entry rather than emitted as diff.
func ReadPlan(profile, report *unstructured.Unstructured, target *ClusterRef, summary *unstructured.Unstructured) Plan {
	return ReadPlanWithDetail(profile, report, target, summary, PlanDetailFull, nil)
}

// ReadPlanOptions configures dry-run plan parsing in ReadPlanWithOptions.
type ReadPlanOptions struct {
	Detail               PlanDetailLevel
	WithholdSecretSource bool
	Redact               func(string) string
}

// ReadPlanWithDetail parses a Sveltos ClusterReport at the caller's authorized
// detail level. PlanDetailStructure retains only entry structure (source,
// action, group, kind, namespace, name, version) and withholds all diffs and
// free-form messages so structure-only readers neither read nor distinguish
// report messages via plan hashes. PlanDetailFull withholds Secret and
// Helm-values diffs and passes remaining diffs and messages through redact.
func ReadPlanWithDetail(
	profile, report *unstructured.Unstructured,
	target *ClusterRef,
	summary *unstructured.Unstructured,
	detail PlanDetailLevel,
	redact func(string) string,
) Plan {
	return ReadPlanWithOptions(profile, report, target, summary, ReadPlanOptions{
		Detail: detail,
		Redact: redact,
	})
}

// ReadPlanWithOptions parses a Sveltos ClusterReport with explicit detail
// level, secret-source withholding, and redaction. When WithholdSecretSource
// is true at PlanDetailFull, every non-empty diff and Sveltos message is
// collapsed to a uniform withheld marker so plan hashes cannot distinguish
// withheld contents.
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
	configured := configuredFeatureIDs(profileSpec)

	var status map[string]any
	if isClusterReportObject(report) {
		status = nestedMap(report.Object, "status")
	}

	parseResources := func(source string, raw []any) []PlanEntry {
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
			action := nestedString(m, "action")
			if action == "" {
				action = "Unknown"
			}
			group := nestedString(res, "group")
			kind := nestedString(res, "kind")
			entry := PlanEntry{
				Source:    source,
				Action:    action,
				Group:     group,
				Kind:      kind,
				Namespace: nestedString(res, "namespace"),
				Name:      nestedString(res, "name"),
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
		action := nestedString(m, "action")
		if action == "" {
			action = "Unknown"
		}
		entry := PlanEntry{
			Source:    "Helm",
			Action:    action,
			Kind:      "Helm release",
			Namespace: nestedString(m, "releaseNamespace"),
			Name:      firstNonEmpty(nestedString(m, "releaseName"), nestedString(m, "chartName")),
			Version:   nestedString(m, "chartVersion"),
		}
		if detail == PlanDetailFull {
			applyPlanMessage(&entry, nestedString(m, "message"), false, true, withholdSecretSource, redact)
		}
		helm = append(helm, entry)
	}
	helm = append(helm, parseResources("Helm", nestedSlice(status, "helmResourceReports"))...)
	resEntries := parseResources("Resources", nestedSlice(status, "resourceReports"))
	kustEntries := parseResources("Kustomize", nestedSlice(status, "kustomizeResourceReports"))

	bySource := map[string][]PlanEntry{
		"Helm":      helm,
		"Resources": resEntries,
		"Kustomize": kustEntries,
	}

	entries := make([]PlanEntry, 0, len(helm)+len(resEntries)+len(kustEntries))
	entries = append(entries, helm...)
	entries = append(entries, resEntries...)
	entries = append(entries, kustEntries...)

	var pending []string
	for _, src := range configured {
		if len(bySource[src]) == 0 {
			pending = append(pending, src)
		}
	}

	var changes int
	var hasWithheld bool
	for _, e := range entries {
		if e.Action != "No Action" {
			changes++
		}
		if e.Withheld != "" {
			hasWithheld = true
		}
	}

	var previous, mayPredate bool
	if len(entries) > 0 {
		previous, mayPredate = planStaleness(profile, summary, report)
	}

	var failed []string
	if summary != nil {
		evalSpec := nestedMap(summary.Object, "spec", "clusterProfileSpec")
		if evalSpec == nil {
			evalSpec = profileSpec
		}
		rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
		for _, src := range configuredFeatureIDs(evalSpec) {
			for _, item := range rawFeatures {
				fm, ok := item.(map[string]any)
				if !ok || nestedString(fm, "featureID") != src {
					continue
				}
				if EffectiveFeatureState(fm, true).Failing {
					failed = append(failed, src)
					break
				}
			}
		}
	}

	plan := Plan{
		Detail:            detail,
		Pending:           pending,
		Entries:           entries,
		EntriesTotal:      len(entries),
		Changes:           changes,
		Previous:          previous,
		MayPredateProfile: mayPredate,
		Failed:            failed,
		HasWithheld:       hasWithheld,
	}
	plan.Summary = formatPlanSummary(plan)
	plan.Hash = computePlanHash(plan)
	return plan
}

func planSpecMismatch(profile, summary *unstructured.Unstructured) bool {
	if profile == nil || summary == nil {
		return false
	}
	profileSpec := nestedMap(profile.Object, "spec")
	specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
	return specCopy != nil && !specsEqual(specCopy, profileSpec)
}

func planStaleness(profile, summary, report *unstructured.Unstructured) (previous, mayPredate bool) {
	previous = planSpecMismatch(profile, summary)
	if !previous && profile != nil && isClusterReportObject(report) {
		mayPredate = planMayPredateProfileChange(profile, report)
	}
	return previous, mayPredate
}

// planMayPredateProfileChange reports whether report cannot be proven current
// against profile: if the report itself records an observedGeneration matching
// profile.generation, it proves currency; otherwise, if profile changed after
// the report's last recorded update time (or profile.generation > 1 with no
// proving revision on the report), the plan may predate the latest change.
func planMayPredateProfileChange(profile, report *unstructured.Unstructured) bool {
	if profile == nil || report == nil {
		return false
	}
	profGen := profile.GetGeneration()
	if profGen > 0 {
		if obsGen, ok := nestedInt64(report.Object, "status", "observedGeneration"); ok && obsGen >= profGen {
			return false
		}
		if obsGen, ok := nestedInt64(report.Object, "status", "profileGeneration"); ok && obsGen >= profGen {
			return false
		}
	}
	profChanged := profileLastChangedTime(profile)
	repUpdated := reportLastUpdatedTime(report)
	if !profChanged.IsZero() && !repUpdated.IsZero() && profChanged.After(repUpdated) {
		return true
	}
	return profGen > 1
}

func profileLastChangedTime(profile *unstructured.Unstructured) time.Time {
	latest := profile.GetCreationTimestamp().Time
	for _, mf := range profile.GetManagedFields() {
		if mf.Subresource != "" || mf.Time == nil {
			continue
		}
		if mf.Time.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	if ts, ok := parseTimestamp(nestedString(profile.Object, "status", "lastUpdateTime")); ok && ts.After(latest) {
		latest = ts
	}
	return latest
}

func reportLastUpdatedTime(report *unstructured.Unstructured) time.Time {
	latest := report.GetCreationTimestamp().Time
	for _, mf := range report.GetManagedFields() {
		if mf.Time != nil && mf.Time.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	status := nestedMap(report.Object, "status")
	if ts, ok := parseTimestamp(nestedString(status, "lastUpdateTime")); ok && ts.After(latest) {
		latest = ts
	}
	for _, list := range []string{"resourceReports", "kustomizeResourceReports", "helmResourceReports"} {
		for _, item := range nestedSlice(status, list) {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			res := nestedMap(m, "resource")
			if ts, ok := parseTimestamp(nestedString(res, "lastAppliedTime")); ok && ts.After(latest) {
				latest = ts
			}
		}
	}
	for _, item := range nestedSlice(status, "releaseReports") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ts, ok := parseTimestamp(nestedString(m, "lastAppliedTime")); ok && ts.After(latest) {
			latest = ts
		}
	}
	return latest
}

func applyPlanMessage(entry *PlanEntry, message string, isCoreSecret, isRelease, withholdSecretSource bool, redact func(string) string) {
	if message == "" {
		return
	}
	switch {
	case message == SecretDiffWithheld:
		entry.Withheld = "secret"
	case message == ValuesDiffWithheld:
		entry.Withheld = "values"
	case message == SecretSourceWithheld:
		entry.Withheld = "secretSource"
	case strings.HasPrefix(strings.TrimLeft(message, " \t\r\n"), "--- "):
		if isCoreSecret {
			entry.Withheld = "secret"
		} else if isRelease {
			entry.Withheld = "values"
		} else if withholdSecretSource {
			entry.Withheld = "secretSource"
		} else {
			if redact != nil {
				message = redact(message)
			}
			entry.Diff = message
		}
	default:
		if withholdSecretSource {
			entry.Withheld = "secretSource"
		} else {
			if redact != nil {
				message = redact(message)
			}
			entry.Note = message
		}
	}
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
	if len(plan.Pending) > 0 || len(plan.Entries) == 0 {
		parts = append(parts, "Plan pending")
	}
	if len(plan.Entries) > 0 && len(actions) == 0 {
		parts = append(parts, "No changes reported")
	}
	parts = append(parts, actions...)
	if plan.Previous {
		parts = append(parts, "Computed for the previous profile spec")
	} else if plan.MayPredateProfile {
		parts = append(parts, "Plan may predate the latest profile change")
	}
	if len(plan.Failed) > 0 {
		parts = append(parts, fmt.Sprintf("Plan may be partial (%s failed)", strings.Join(plan.Failed, " and ")))
	}
	return strings.Join(parts, " · ")
}

type canonicalPlanDigest struct {
	Detail            PlanDetailLevel `json:"detail,omitempty"`
	Pending           []string        `json:"pending"`
	Entries           []PlanEntry     `json:"entries"`
	Previous          bool            `json:"previous"`
	MayPredateProfile bool            `json:"mayPredateProfile,omitempty"`
	Failed            []string        `json:"failed"`
}

func computePlanHash(plan Plan) string {
	entries := slices.Clone(plan.Entries)
	slices.SortFunc(entries, func(a, b PlanEntry) int {
		return cmp.Or(
			cmp.Compare(a.Source, b.Source),
			cmp.Compare(a.Action, b.Action),
			cmp.Compare(a.Group, b.Group),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.Diff, b.Diff),
			cmp.Compare(a.Note, b.Note),
			cmp.Compare(a.Withheld, b.Withheld),
		)
	})
	pending := slices.Clone(plan.Pending)
	slices.Sort(pending)
	failed := slices.Clone(plan.Failed)
	slices.Sort(failed)
	raw, _ := json.Marshal(canonicalPlanDigest{
		Detail:            plan.Detail,
		Pending:           pending,
		Entries:           entries,
		Previous:          plan.Previous,
		MayPredateProfile: plan.MayPredateProfile,
		Failed:            failed,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// GroupPlans groups targets strictly by each plan's full pre-truncation
// SHA-256 hash so plans differing only past a diff or entry cap never merge.
// After grouping, it applies MaxPlanEntriesPerTarget, MaxPlanDiffBytes (8 KiB),
// and totalDiffBudget (default MaxPlanTotalDiffBytes = 256 KiB). The second
// return value reports whether any entry list or diff was truncated.
func GroupPlans(items []TargetPlan, totalDiffBudget int) ([]PlanGroup, bool) {
	return groupPlansRedacted(items, totalDiffBudget, nil)
}

func groupPlansRedacted(items []TargetPlan, totalDiffBudget int, redact func(string) string) ([]PlanGroup, bool) {
	if totalDiffBudget <= 0 {
		totalDiffBudget = MaxPlanTotalDiffBytes
	}
	if len(items) == 0 {
		return []PlanGroup{}, false
	}

	var order []string
	byHash := make(map[string]*PlanGroup, len(items))
	for _, item := range items {
		hash := item.Plan.Hash
		if hash == "" {
			hash = computePlanHash(item.Plan)
			item.Plan.Hash = hash
		}
		if g, ok := byHash[hash]; ok {
			g.Targets = append(g.Targets, item.Target)
		} else {
			order = append(order, hash)
			byHash[hash] = &PlanGroup{
				Plan:    item.Plan,
				Targets: []ClusterRef{item.Target},
			}
		}
	}

	groups := make([]PlanGroup, 0, len(order))
	for _, hash := range order {
		g := *byHash[hash]
		g.TargetsTotal = len(g.Targets)
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b PlanGroup) int {
		if c := cmp.Compare(len(b.Targets), len(a.Targets)); c != 0 {
			return c
		}
		if len(a.Targets) > 0 && len(b.Targets) > 0 {
			if c := cmp.Or(
				cmp.Compare(a.Targets[0].Namespace, b.Targets[0].Namespace),
				cmp.Compare(a.Targets[0].Name, b.Targets[0].Name),
				cmp.Compare(a.Targets[0].Kind, b.Targets[0].Kind),
			); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.Hash, b.Hash)
	})

	remainingDiff := totalDiffBudget
	anyTruncated := false
	for i := range groups {
		var truncated bool
		groups[i].Plan, remainingDiff, truncated = boundPlan(groups[i].Plan, remainingDiff, redact)
		if truncated {
			anyTruncated = true
		}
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
			if redact != nil && c.RepoURL != "" {
				c.RepoURL = redact(c.RepoURL)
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
					if redact != nil && c.RepoURL != "" {
						c.RepoURL = redact(c.RepoURL)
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
