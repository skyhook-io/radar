package sveltos

import (
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var resourceConflictPattern = regexp.MustCompile(`The Sveltos profile currently deploying this resource is (ClusterProfile|Profile) [a-z0-9][a-z0-9.-]*(?:;|[[:space:]]|$)`)

const dryRunMessage = "mode is DryRun. Nothing is reconciled"

func featureStatus(f map[string]any, dryRun bool) string {
	status := stringField(f, "status")
	message := stringField(f, "failureMessage")
	failed := status == "Failed" || status == "FailedNonRetriable"
	if dryRun && message == dryRunMessage && (failed || status == "Provisioning") {
		return "Dry run"
	}
	if status == "Provisioning" {
		failures, _, _ := unstructured.NestedInt64(f, "consecutiveFailures")
		if failures > 0 && message != "" {
			return "Failed · retrying"
		}
		if dryRun {
			return "Dry run"
		}
	}
	if status == "FailedNonRetriable" {
		return "Failed · no retries"
	}
	if status == "" {
		return "Not reported"
	}
	return status
}

func describeSummary(u *unstructured.Unstructured, spec, status map[string]any) *ResourceFacts {
	profile, _ := spec["clusterProfileSpec"].(map[string]any)
	dryRun := profile["syncMode"] == "DryRun"
	features := map[string]string{}
	reported, _ := status["featureSummaries"].([]any)
	for _, item := range reported {
		f, _ := item.(map[string]any)
		if id := stringField(f, "featureID"); id != "" {
			features[id] = featureStatus(f, dryRun)
		}
	}
	for field, id := range map[string]string{"policyRefs": "Resources", "helmCharts": "Helm", "kustomizationRefs": "Kustomize"} {
		if entries, _ := profile[field].([]any); len(entries) > 0 && features[id] == "" {
			features[id] = "Not reported"
		}
	}
	_, paused := u.GetAnnotations()["cluster.x-k8s.io/paused"]
	paused = paused || status["reconciliationSuspended"] == true
	cleaning := u.GetDeletionTimestamp() != nil
	failed, conflict := summaryFailures(status, reported, features)
	dependencies := strings.TrimSpace(stringField(status, "dependencies"))
	if dependencies == "no dependencies" || dependencies == "All dependencies deployed" {
		dependencies = ""
	}
	blocked := dependencies != ""
	provisioning := false
	missing := len(features) == 0
	delivered := true
	for _, state := range features {
		cleaning = cleaning || state == "Removing" || state == "AgentRemoving" || state == "Removed"
		blocked = blocked || state == "Blocked"
		provisioning = provisioning || state == "Provisioning"
		missing = missing || state == "Not reported"
		delivered = delivered && state == "Provisioned"
	}
	facts := &ResourceFacts{Paused: paused, Features: features, Dependencies: dependencies}
	switch {
	case failed:
		facts.State = "Failed"
	case conflict && dryRun:
		facts.State = "Would conflict"
	case conflict:
		facts.State = "In conflict"
	case cleaning:
		facts.State = "Cleaning up"
	case paused:
		facts.State = "Paused"
	case blocked:
		facts.State = "Blocked"
	case provisioning:
		facts.State = "In progress"
	case missing:
		facts.State = "Not reported"
	case dryRun:
		facts.State = "Dry run"
	case delivered:
		facts.State = "Delivered"
	default:
		facts.State = "Not reported"
	}
	return facts
}

func summaryFailures(status map[string]any, reported []any, features map[string]string) (failed, conflict bool) {
	message := stringField(status, "failureMessage")
	conflict = resourceConflictPattern.MatchString(message)
	failed = strings.TrimSpace(message) != "" && !conflict
	conflicts := map[string]bool{}
	releases, _ := status["helmReleaseSummaries"].([]any)
	for _, item := range releases {
		r, _ := item.(map[string]any)
		if strings.TrimSpace(stringField(r, "failureMessage")) != "" {
			failed = true
		}
		if r["status"] == "Conflict" {
			line := "cannot manage chart " + stringField(r, "releaseNamespace") + "/" + stringField(r, "releaseName") + "."
			if msg := strings.TrimSpace(stringField(r, "conflictMessage")); msg != "" {
				line += " " + msg
			}
			conflicts[strings.TrimSuffix(line, ".")] = true
		}
	}
	for _, item := range reported {
		f, _ := item.(map[string]any)
		id := stringField(f, "featureID")
		if !strings.HasPrefix(features[id], "Failed") {
			continue
		}
		message := strings.TrimSpace(stringField(f, "failureMessage"))
		if resourceConflictPattern.MatchString(message) {
			conflict = true
			continue
		}
		if id != "Helm" || message == "" || len(conflicts) == 0 {
			failed = true
			continue
		}
		for _, line := range strings.Split(message, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !conflicts[strings.TrimSuffix(line, ".")] {
				failed = true
			}
		}
	}
	return failed, conflict || len(conflicts) > 0
}
