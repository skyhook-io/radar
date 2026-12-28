package sveltos

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

const cleanupDelay = " still depends on this profile and has not been removed yet"

var chartManagerMessage = regexp.MustCompile(`^ClusterSummary ([a-z0-9][a-z0-9.-]*) managing it\.?$`)

var contestedResource = regexp.MustCompile(`deploying resource ([A-Za-z0-9]+):(\S+)\.\s*$`)

type deliveryLookup struct {
	row     int
	summary *unstructured.Unstructured
	facts   *ResourceFacts
	saved   map[string]any
}

type deliveryKey struct {
	cluster resourceid.Ref
	profile resourceid.Ref
}

type deliveryIndex struct {
	managed   map[*unstructured.Unstructured][]ManagedRelease
	byName    map[resourceid.Ref]*unstructured.Unstructured
	byProfile map[deliveryKey]*unstructured.Unstructured
	readable  map[resourceid.Ref]bool
}

func indexDeliveries(targets sets.Set[resourceid.Ref], summaries []*unstructured.Unstructured, loaded map[string]bool, profiles map[types.UID]*unstructured.Unstructured) deliveryIndex {
	byName := map[resourceid.Ref]*unstructured.Unstructured{}
	byProfile := map[deliveryKey]*unstructured.Unstructured{}
	readable := map[resourceid.Ref]bool{}
	for _, p := range profiles {
		readable[resourceid.NewRef(ConfigGroup, p.GetKind(), p.GetNamespace(), p.GetName())] = true
	}
	for _, u := range summaries {
		ns := u.GetNamespace()
		cluster := summaryCluster(u)
		if !targets.Has(cluster) || !summaryCoverage(loaded).available(ns) || ns != cluster.Namespace || cluster.Kind == "" || cluster.Name == "" {
			continue
		}
		byName[resourceid.NewRef(ConfigGroup, "ClusterSummary", ns, u.GetName())] = u
		owner := profileOwner(u)
		p := profiles[owner.UID]
		if !sameProfile(p, u) {
			continue
		}
		key := deliveryKey{cluster, resourceid.NewRef(ConfigGroup, owner.Kind, p.GetNamespace(), owner.Name)}
		if _, exists := byProfile[key]; exists {
			byProfile[key] = nil
		} else {
			byProfile[key] = u
		}
	}
	return deliveryIndex{byName: byName, byProfile: byProfile, readable: readable, managed: map[*unstructured.Unstructured][]ManagedRelease{}}
}

func profileRef(cluster resourceid.Ref, kind, name string) resourceid.Ref {
	ref := resourceid.NewRef(ConfigGroup, kind, "", name)
	if kind == "Profile" {
		ref.Namespace = cluster.Namespace
	}
	return ref
}

func (idx deliveryIndex) link(row *Result, cluster resourceid.Ref, object, kind, name string, expected *unstructured.Unstructured) {
	ref := profileRef(cluster, kind, name)
	other := idx.byProfile[deliveryKey{cluster, ref}]
	if expected != nil && other != expected {
		return
	}
	idx.addBlocker(row, object, ref, other)
}

func (idx deliveryIndex) addBlocker(row *Result, object string, ref resourceid.Ref, other *unstructured.Unstructured) {
	if !idx.readable[ref] || slices.ContainsFunc(row.Blockers, func(b Blocker) bool { return b.Profile == ref }) {
		return
	}
	b := Blocker{Object: object, Profile: ref}
	if other != nil {
		link := resourceid.NewRef(ConfigGroup, "ClusterSummary", other.GetNamespace(), other.GetName())
		b.ClusterSummary = &link
	}
	row.Blockers = append(row.Blockers, b)
}

func (idx deliveryIndex) blockers(row *Result, u *unstructured.Unstructured, facts *ResourceFacts, spec map[string]any) {
	cluster := summaryCluster(u)
	owner := profileOwner(u)
	if u.GetDeletionTimestamp() != nil {
		name, ok := strings.CutSuffix(facts.Dependencies, cleanupDelay)
		if !ok || name == u.GetName() {
			return
		}
		other := idx.byName[resourceid.NewRef(ConfigGroup, "ClusterSummary", cluster.Namespace, name)]
		if other == nil || summaryCluster(other) != cluster {
			return
		}
		deps, _, _ := unstructured.NestedStringSlice(other.Object, "spec", "clusterProfileSpec", "dependsOn")
		if slices.Contains(deps, owner.Name) {
			dependent := profileOwner(other)
			idx.link(row, cluster, "", dependent.Kind, dependent.Name, other)
		}
		return
	}
	if row.State == "Blocked" {
		deps, _, _ := unstructured.NestedStringSlice(spec, "dependsOn")
		for _, name := range deps {
			if owner.Name == name {
				continue
			}
			prefix := owner.Kind + " " + name + " is a dependency"
			switch facts.Dependencies {
			case prefix + ". The ClusterSummary instance for this profile/cluster was not found":
				idx.addBlocker(row, "", profileRef(cluster, owner.Kind, name), nil)
				return
			case prefix + " and it is not fully deployed yet":
				idx.link(row, cluster, "", owner.Kind, name, nil)
				return
			}
		}
		return
	}
	conflict := row.State == "In conflict" || row.State == "Would conflict"
	if !conflict && !facts.problem.failed {
		return
	}
	status, _ := u.Object["status"].(map[string]any)
	linkManager := func(message, ns, name string) {
		message = strings.TrimSpace(message)
		m := chartManagerMessage.FindStringSubmatch(message)
		if m == nil || ns == "" || name == "" {
			return
		}
		manager := idx.byName[resourceid.NewRef(ConfigGroup, "ClusterSummary", cluster.Namespace, m[1])]
		if manager == nil || summaryCluster(manager) != cluster || manager.GetDeletionTimestamp() != nil {
			return
		}
		recorded, seen := idx.managed[manager]
		if !seen {
			current, _ := manager.Object["status"].(map[string]any)
			mode, _, _ := unstructured.NestedString(manager.Object, "spec", "clusterProfileSpec", "syncMode")
			if mode != "DryRun" && !removingFeature(DescribeObject(manager).Features["Helm"]) {
				recorded = managedReleases(current)
			}
			idx.managed[manager] = recorded
		}
		if !slices.Contains(recorded, ManagedRelease{ns, name}) {
			return
		}
		holder := profileOwner(manager)
		if holder.Kind != owner.Kind || holder.Name != owner.Name {
			idx.link(row, cluster, "Helm release "+ns+"/"+name, holder.Kind, holder.Name, manager)
		}
	}
	var charts []any
	// Dry runs skip release writes and template failures can precede them.
	// summaryFailures checks conflict lines against release records. For other Helm failures use the feature message below.
	if spec["syncMode"] != "DryRun" && (conflict || !strings.HasPrefix(facts.Features["Helm"], "Failed")) {
		charts = currentReleases(status, facts.Features["Helm"])
	}
	for _, item := range charts {
		chart, _ := item.(map[string]any)
		if chart["status"] == "Conflict" {
			ns, name := stringField(chart, "releaseNamespace"), stringField(chart, "releaseName")
			message := strings.TrimSpace(stringField(chart, "conflictMessage"))
			if conflict && row.Reason == "cannot manage chart "+ns+"/"+name+"." && message != "" {
				row.Reason = resultReason(row.Reason + " " + message)
			}
			linkManager(message, ns, name)
		}
	}
	idx.resourceHolders(row, cluster, owner, spec, stringField(status, "failureMessage"), conflict)
	features, _ := status["featureSummaries"].([]any)
	for _, item := range features {
		feature, _ := item.(map[string]any)
		if !strings.HasPrefix(facts.Features[stringField(feature, "featureID")], "Failed") {
			continue
		}
		message := stringField(feature, "failureMessage")
		idx.resourceHolders(row, cluster, owner, spec, message, conflict)
		if feature["featureID"] == "Helm" {
			for _, line := range strings.Split(message, "\n") {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "cannot manage chart "); ok {
					release, manager, _ := strings.Cut(rest, ". ")
					ns, name, _ := strings.Cut(release, "/")
					if conflict && row.Reason == "cannot manage chart "+release+"." && manager != "" {
						row.Reason = resultReason(strings.TrimSpace(line))
					}
					linkManager(manager, ns, name)
				}
			}
		}
	}
}

func (idx deliveryIndex) resourceHolders(row *Result, cluster resourceid.Ref, owner metav1.OwnerReference, spec map[string]any, message string, conflict bool) {
	matches := resourceConflictPattern.FindAllStringSubmatchIndex(message, -1)
	if len(matches) == 0 {
		return
	}
	local := false
	for field := range deliveryFields {
		entries, _ := spec[field].([]any)
		for _, entry := range entries {
			ref, _ := entry.(map[string]any)
			if ref["deploymentType"] == "Local" {
				local = true
				break
			}
		}
	}
	first := matches[0]
	if before := message[:first[0]]; conflict && row.Reason == resultReason(before) {
		row.Reason = resultReason(before + strings.TrimSuffix(message[first[0]:first[1]], ";"))
	}
	for _, match := range matches {
		object := ""
		if m := contestedResource.FindStringSubmatch(message[:match[0]]); m != nil {
			object = m[1] + " " + strings.TrimPrefix(m[2], "/")
		}
		for segment := range strings.SplitSeq(message[match[2]:match[3]], ";") {
			kind, name, ok := strings.Cut(strings.TrimSpace(segment), " ")
			if !ok || kind != "ClusterProfile" && kind != "Profile" || kind == owner.Kind && name == owner.Name {
				continue
			}
			// Local policies share the management cluster. The owner message omits both target and namespace.
			if local {
				if kind == "ClusterProfile" {
					idx.addBlocker(row, object, resourceid.NewRef(ConfigGroup, kind, "", name), nil)
				}
			} else {
				idx.link(row, cluster, object, kind, name, nil)
			}
		}
	}
}

func departureRule(profile, summary *unstructured.Unstructured, saved map[string]any) string {
	if !sameProfile(profile, summary) {
		return ""
	}
	mode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode")
	if summary.GetDeletionTimestamp() == nil {
		if mode == "DryRun" {
			behavior, _, _ := unstructured.NestedString(profile.Object, "spec", "stopMatchingBehavior")
			if behavior == "LeavePolicies" {
				return "A dry run previews removals. LeavePolicies keeps resources still in the profile when you switch to Continuous."
			}
			return "A dry run previews removals. Switching to Continuous can remove installed resources."
		}
		// Continuous mode refreshes the saved spec just before deletion. OneTime skips that update.
		if mode != "OneTime" {
			return ""
		}
	}
	if saved == nil || saved["syncMode"] == "DryRun" || stringField(saved, "syncMode") == "" {
		return ""
	}
	if mode != "OneTime" {
		current, _, _ := unstructured.NestedString(profile.Object, "spec", "stopMatchingBehavior")
		if mode == "DryRun" || cmp.Or(current, "WithdrawPolicies") != cmp.Or(stringField(saved, "stopMatchingBehavior"), "WithdrawPolicies") {
			return ""
		}
	}
	switch saved["stopMatchingBehavior"] {
	case "LeavePolicies":
		// Sveltos still uninstalls Helm releases dropped from the profile before the cluster left it.
		return "Sveltos is set to keep resources that are still in the profile."
	case "WithdrawPolicies", "", nil:
		return "Sveltos is set to remove installed resources."
	}
	return ""
}

func sameProfile(profile, summary *unstructured.Unstructured) bool {
	owner := profileOwner(summary)
	return profile != nil && owner.UID != "" && profile.GetUID() == owner.UID && profile.GetName() == owner.Name && profile.GetKind() == owner.Kind &&
		(owner.Kind != "Profile" || profile.GetNamespace() == summary.GetNamespace())
}
