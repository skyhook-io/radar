package issues

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func isSveltosIssueKind(group, kind string) bool {
	return (group == "config.projectsveltos.io" && kind == "ClusterSummary") ||
		(group == "lib.projectsveltos.io" && kind == "SveltosCluster")
}

func detectSveltosIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	if u == nil || !isSveltosIssueKind(gvr.Group, kind) {
		return nil
	}
	var out []Issue
	add := func(reason, message, fingerprint string) {
		out = append(out, newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), SeverityWarning,
			reason, message, time.Time{}, false, fingerprint, u.GetCreationTimestamp().Time))
	}
	failure, _, _ := unstructured.NestedString(u.Object, "status", "failureMessage")
	if kind == "SveltosCluster" {
		connection, _, _ := unstructured.NestedString(u.Object, "status", "connectionStatus")
		switch {
		case connection == "Down":
			message := fmt.Sprintf("Sveltos can't reach cluster %s/%s, so it can't deliver or update profiles there.", u.GetNamespace(), u.GetName())
			if failure != "" {
				message += " " + failure
			}
			add("SveltosConnectionDown", message, "")
		case failure != "":
			add("SveltosClusterFailure", fmt.Sprintf("Sveltos cluster %s/%s: %s", u.GetNamespace(), u.GetName(), failure), "")
		}
		return out
	}

	// Lead with what failed where; the ClusterSummary's own name only
	// encodes both.
	subject := sveltosSummarySubject(u)
	if failure != "" {
		add("SveltosSummaryFailure", subject+": reconciliation failed. "+failure, "")
	}
	syncMode, _, _ := unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
	releases, _, _ := unstructured.NestedSlice(u.Object, "status", "helmReleaseSummaries")
	features, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	for _, item := range features {
		feature, _ := item.(map[string]any)
		status, _, _ := unstructured.NestedString(feature, "status")
		if !sveltosFeatureFailing(feature) {
			continue
		}
		id, _, _ := unstructured.NestedString(feature, "featureID")
		if id == "" {
			id = "Feature"
		}
		detail, _, _ := unstructured.NestedString(feature, "failureMessage")
		if syncMode == "DryRun" && detail == "mode is DryRun. Nothing is reconciled" {
			continue
		}
		if id == "Helm" && sveltosHelmConflictExplainsFailure(detail, releases) {
			continue
		}
		message := fmt.Sprintf("%s: %s delivery failed.", subject, id)
		if status == "FailedNonRetriable" {
			message = fmt.Sprintf("%s: %s delivery failed and Sveltos will not retry it.", subject, id)
		}
		if detail != "" {
			message += " " + detail
		}
		add("SveltosFeatureFailed", message, id)
	}

	for _, item := range releases {
		release, _ := item.(map[string]any)
		if release["status"] != "Conflict" {
			continue
		}
		name, _, _ := unstructured.NestedString(release, "releaseName")
		namespace, _, _ := unstructured.NestedString(release, "releaseNamespace")
		ref := namespace + "/" + name
		reason, message := "SveltosHelmConflict", fmt.Sprintf("%s: another profile manages Helm release %s, so this one can't.", subject, ref)
		if syncMode == "DryRun" {
			reason, message = "SveltosHelmWouldConflict", fmt.Sprintf("%s: Helm release %s would conflict with another profile if applied.", subject, ref)
		}
		if detail, _, _ := unstructured.NestedString(release, "conflictMessage"); detail != "" {
			message += " " + detail
		}
		add(reason, message, ref)
	}
	return out
}

func sveltosHelmConflictExplainsFailure(message string, releases []any) bool {
	message = strings.TrimSpace(message)
	if !strings.HasPrefix(message, "cannot manage chart ") {
		return false
	}
	for _, item := range releases {
		release, _ := item.(map[string]any)
		conflict, _, _ := unstructured.NestedString(release, "conflictMessage")
		name, _, _ := unstructured.NestedString(release, "releaseName")
		namespace, _, _ := unstructured.NestedString(release, "releaseNamespace")
		if release["status"] == "Conflict" && conflict != "" && message ==
			fmt.Sprintf("cannot manage chart %s/%s. %s.", namespace, name, conflict) {
			return true
		}
	}
	return false
}

// sveltosSummarySubject names the profile and target cluster a ClusterSummary
// reports on, e.g. "ClusterProfile podinfo on fleet/spoke-b". A Profile lives
// in the summary's namespace.
func sveltosSummarySubject(u *unstructured.Unstructured) string {
	profile := "Sveltos profile"
	for _, owner := range u.GetOwnerReferences() {
		switch owner.Kind {
		case "ClusterProfile":
			profile = "ClusterProfile " + owner.Name
		case "Profile":
			profile = "Profile " + u.GetNamespace() + "/" + owner.Name
		default:
			continue
		}
		break
	}
	name, _, _ := unstructured.NestedString(u.Object, "spec", "clusterName")
	namespace, _, _ := unstructured.NestedString(u.Object, "spec", "clusterNamespace")
	switch {
	case name == "":
		return profile
	case namespace == "":
		return profile + " on " + name
	}
	return profile + " on " + namespace + "/" + name
}

// sveltosFeatureFailing reports a feature whose last attempt failed. A retry
// sets the status back to Provisioning but keeps the failure and its count, so
// a failing feature reads Provisioning for part of every retry.
func sveltosFeatureFailing(feature map[string]any) bool {
	status, _, _ := unstructured.NestedString(feature, "status")
	if status == "Failed" || status == "FailedNonRetriable" {
		return true
	}
	detail, _, _ := unstructured.NestedString(feature, "failureMessage")
	failures, _, _ := unstructured.NestedInt64(feature, "consecutiveFailures")
	return status == "Provisioning" && detail != "" && failures > 0
}
