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
			message := "Sveltos reports the cluster connection is down."
			if failure != "" {
				message += " " + failure
			}
			add("SveltosConnectionDown", message, "")
		case failure != "":
			add("SveltosClusterFailure", failure, "")
		}
		return out
	}

	if failure != "" {
		add("SveltosSummaryFailure", failure, "")
	}
	syncMode, _, _ := unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
	releases, _, _ := unstructured.NestedSlice(u.Object, "status", "helmReleaseSummaries")
	features, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	for _, item := range features {
		feature, _ := item.(map[string]any)
		status, _, _ := unstructured.NestedString(feature, "status")
		if status != "Failed" && status != "FailedNonRetriable" {
			continue
		}
		id, _, _ := unstructured.NestedString(feature, "featureID")
		detail, _, _ := unstructured.NestedString(feature, "failureMessage")
		if syncMode == "DryRun" && status == "Failed" && detail == "mode is DryRun. Nothing is reconciled" {
			continue
		}
		if id == "Helm" && sveltosHelmConflictExplainsFailure(detail, releases) {
			continue
		}
		message := fmt.Sprintf("Sveltos reports %s for %s.", status, id)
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
		message := fmt.Sprintf("Sveltos reports a conflict for Helm release %s.", ref)
		if syncMode == "DryRun" {
			message = fmt.Sprintf("Sveltos reports Helm release %s would conflict if applied.", ref)
		}
		if detail, _, _ := unstructured.NestedString(release, "conflictMessage"); detail != "" {
			message += " " + detail
		}
		add("SveltosHelmConflict", message, ref)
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
