package context

import (
	"fmt"
	"strings"

	"github.com/skyhook-io/radar/pkg/prune"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func stripSveltosInlineConfig(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	group := resourceid.GroupFromAPIVersion(apiVersion)
	switch {
	case group == "config.projectsveltos.io" && (kind == "ClusterProfile" || kind == "Profile"):
		prune.ApplyInPlace(obj, sveltosProfileRedaction)
	case group == "config.projectsveltos.io" && kind == "ClusterSummary":
		prune.ApplyInPlace(obj, sveltosSummaryRedaction)
	case group == "lib.projectsveltos.io" && kind == "SveltosCluster":
		prune.ApplyInPlace(obj, sveltosClusterRedaction)
	}
}

var sveltosLastApplied = []string{"metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration"}

var sveltosProfileRedaction = prune.Profile{
	Drop: [][]string{sveltosLastApplied},
	ElementDrops: []prune.ElementDrop{
		{Path: []string{"spec", "helmCharts"}, Keys: []string{"values"}},
		{Path: []string{"spec", "kustomizationRefs"}, Keys: []string{"values"}},
		{Path: []string{"spec", "patches"}, Keys: []string{"patch"}},
	},
}

var sveltosSummaryRedaction = prune.Profile{
	Drop: [][]string{sveltosLastApplied},
	ElementDrops: []prune.ElementDrop{
		{Path: []string{"spec", "clusterProfileSpec", "helmCharts"}, Keys: []string{"values"}},
		{Path: []string{"spec", "clusterProfileSpec", "kustomizationRefs"}, Keys: []string{"values"}},
		{Path: []string{"spec", "clusterProfileSpec", "patches"}, Keys: []string{"patch"}},
	},
}

var sveltosClusterRedaction = prune.Profile{
	Drop: [][]string{sveltosLastApplied, {"spec", "data"}},
}

func summarizeSveltosDelivery(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	// Sveltos pauses on the annotation's presence, whatever its value.
	_, paused := obj.GetAnnotations()["profile.projectsveltos.io/paused"]
	reportedPaused, _, _ := unstructured.NestedBool(obj.Object, "status", "reconciliationSuspended")
	if paused || reportedPaused {
		value := true
		s.Suspended = &value
	}
	if obj.GetKind() != "ClusterSummary" {
		s.Strategy, _, _ = unstructured.NestedString(obj.Object, "spec", "syncMode")
		matched, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "matchingClusters")
		if clusters, ok := matched.([]any); ok {
			s.Status = fmt.Sprintf("%d matching clusters", len(clusters))
		}
		if s.Strategy == "DryRun" {
			s.Status = "Dry run: nothing applied"
		}
		failed, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "failedClusters")
		if clusters, ok := failed.([]any); ok && len(clusters) > 0 {
			s.Issue = "Sveltos records ClusterSummary write failures, which can include former targets"
		}
		return s
	}

	clusterName, _, _ := unstructured.NestedString(obj.Object, "spec", "clusterName")
	clusterNamespace, _, _ := unstructured.NestedString(obj.Object, "spec", "clusterNamespace")
	if clusterName != "" {
		s.Target = clusterNamespace + "/" + clusterName
	}
	s.Strategy, _, _ = unstructured.NestedString(obj.Object, "spec", "clusterProfileSpec", "syncMode")
	items, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "featureSummaries")
	features, _ := items.([]any)
	var statuses, problems []string
	if s.Strategy == "DryRun" {
		statuses = append(statuses, "Dry run: nothing applied")
	}
	for _, item := range features {
		feature, _ := item.(map[string]any)
		id, _, _ := unstructured.NestedString(feature, "featureID")
		status, _, _ := unstructured.NestedString(feature, "status")
		// Sveltos never finishes a dry run: Helm reports this failure and raw
		// objects stay Provisioning on every pass.
		if s.Strategy == "DryRun" && (status == "Provisioning" || status == "Failed" && feature["failureMessage"] == "mode is DryRun. Nothing is reconciled") {
			continue
		}
		detail, _, _ := unstructured.NestedString(feature, "failureMessage")
		failures, _, _ := unstructured.NestedInt64(feature, "consecutiveFailures")
		// A retry sets the status back to Provisioning but keeps the failure.
		if status == "Provisioning" && detail != "" && failures > 0 {
			status = "Failed, retrying"
		}
		if id != "" && status != "" {
			statuses = append(statuses, id+": "+status)
		}
		if status == "Failed" || status == "Failed, retrying" || status == "FailedNonRetriable" {
			problems = append(problems, id+" feature failed")
		}
	}
	if failure, _, _ := unstructured.NestedString(obj.Object, "status", "failureMessage"); failure != "" {
		problems = append(problems, "ClusterSummary reconciliation failed")
	}
	releases, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "helmReleaseSummaries")
	if items, ok := releases.([]any); ok {
		for _, item := range items {
			release, _ := item.(map[string]any)
			if release["status"] == "Conflict" {
				message := "Helm release conflict"
				if s.Strategy == "DryRun" {
					message = "Helm release would conflict"
				}
				problems = append(problems, message)
				break
			}
		}
	}
	s.Status = strings.Join(statuses, ", ")
	s.Issue = strings.Join(problems, ", ")
	return s
}

func summarizeSveltosCluster(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	s.Status, _, _ = unstructured.NestedString(obj.Object, "status", "connectionStatus")
	s.Version, _, _ = unstructured.NestedString(obj.Object, "status", "version")
	if ready, found, _ := unstructured.NestedBool(obj.Object, "status", "ready"); found {
		s.Ready = fmt.Sprint(ready)
	}
	if paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); paused {
		s.Suspended = &paused
	}
	if pull, _, _ := unstructured.NestedBool(obj.Object, "spec", "pullMode"); pull {
		s.Strategy = "Pull"
	}
	if failure, _, _ := unstructured.NestedString(obj.Object, "status", "failureMessage"); failure != "" || s.Status == "Down" {
		s.Issue = "Sveltos reports a cluster connection or reconciliation failure"
	}
	return s
}
