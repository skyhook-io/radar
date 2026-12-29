package sveltos

import (
	"cmp"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var resourceConflictPattern = regexp.MustCompile(`The Sveltos profile currently deploying this resource is ((?:[A-Za-z0-9]+ [a-z0-9][a-z0-9.-]*;)+|(?:ClusterProfile|Profile) [a-z0-9][a-z0-9.-]*(?:[[:space:]]|$))`)

const (
	retrying     = "Failed · retrying"
	nonRetriable = "Failed · non-retriable"
)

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
		if (dryRun || failures > 0) && message != "" {
			return retrying
		}
		if dryRun {
			return "Dry run"
		}
	}
	if status == "FailedNonRetriable" {
		return nonRetriable
	}
	if status == "" {
		return "Not reported"
	}
	return status
}

func (r *ResourceFacts) IsRemoving(id string) bool {
	return removingFeature(r.Features[id])
}

func removingFeature(status string) bool {
	return status == "Removing" || status == "AgentRemoving" || status == "Removed"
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
	for field, id := range deliveryFields {
		if entries, _ := profile[field].([]any); len(entries) > 0 && features[id] == "" {
			features[id] = "Not reported"
		}
	}
	_, paused := u.GetAnnotations()["cluster.x-k8s.io/paused"]
	paused = paused || status["reconciliationSuspended"] == true
	cleaning := u.GetDeletionTimestamp() != nil
	problem := summaryFailures(status, reported, features)
	dependencies := strings.TrimSpace(stringField(status, "dependencies"))
	if dependencies == "no dependencies" || dependencies == "All dependencies deployed" {
		dependencies = ""
	}
	blocked := dependencies != ""
	provisioning := false
	missing := len(features) == 0
	delivered := true
	for _, state := range features {
		cleaning = cleaning || removingFeature(state)
		blocked = blocked || state == "Blocked"
		provisioning = provisioning || state == "Provisioning"
		missing = missing || state == "Not reported"
		delivered = delivered && state == "Provisioned"
	}
	facts := &ResourceFacts{problem: problem, Paused: paused, Features: features, Dependencies: dependencies}
	switch {
	case problem.failed:
		facts.State = "Failed"
	case problem.conflict && dryRun:
		facts.State = "Would conflict"
	case problem.conflict:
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

func currentReleases(status map[string]any, state string) []any {
	releases, _ := status["helmReleaseSummaries"].([]any)
	// Sveltos rewrites release summaries only when it attempts a deployment, so here they describe an older one.
	switch state {
	case "Blocked", "Provisioning", "Dry run", "Removing", "AgentRemoving", "Removed":
		return nil
	}
	return releases
}

func summaryFailures(status map[string]any, reported []any, features map[string]string) (p deliveryProblem) {
	message := stringField(status, "failureMessage")
	if match := resourceConflictPattern.FindStringIndex(message); match != nil {
		p.conflict = true
		p.message = strings.TrimSuffix(message[:match[1]], ";")
	} else if strings.TrimSpace(message) != "" {
		p.failed = true
		p.message = message
	}
	var releaseError string
	conflicts := map[string]bool{}
	for _, item := range currentReleases(status, features["Helm"]) {
		r, _ := item.(map[string]any)
		if msg := strings.TrimSpace(stringField(r, "failureMessage")); msg != "" {
			releaseError = msg
		}
		if r["status"] == "Conflict" {
			line := "cannot manage chart " + stringField(r, "releaseNamespace") + "/" + stringField(r, "releaseName") + "."
			if msg := strings.TrimSpace(stringField(r, "conflictMessage")); msg != "" {
				line += " " + msg
			}
			if !p.failed && p.message == "" {
				p.message = line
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
		if match := resourceConflictPattern.FindStringIndex(message); match != nil {
			p.conflict = true
			if !p.failed {
				p.message = strings.TrimSuffix(message[:match[1]], ";")
			}
			continue
		}
		if id == "Helm" && message != "" && len(conflicts) > 0 {
			var other []string
			for _, line := range strings.Split(message, "\n") {
				line = strings.TrimSpace(line)
				if line != "" && !conflicts[strings.TrimSuffix(line, ".")] {
					other = append(other, line)
				}
			}
			if len(other) == 0 {
				continue
			}
			message = strings.Join(other, "\n")
		}
		count, _, _ := unstructured.NestedInt64(f, "consecutiveFailures")
		critical := count >= 3 || features[id] == nonRetriable
		if !p.failed || critical && !p.critical || p.message == "" {
			p.message = message
			if message != "" {
				p.message = id + ": " + message
			}
		}
		p.failed = true
		p.critical = p.critical || critical
	}
	if releaseError != "" && (!p.failed || p.message == "") {
		p.failed = true
		p.message = releaseError
	}
	p.conflict = p.conflict || len(conflicts) > 0
	return p
}

type Failure struct {
	Feature             string `json:"feature"`
	State               string `json:"state"`
	Message             string `json:"message,omitempty"`
	ConsecutiveFailures *int64 `json:"consecutiveFailures,omitempty"`
}

const maxReleaseConflicts = 10

type ReleaseConflict struct {
	ManagedRelease
	Message string `json:"message,omitempty"`
}

func (r *Result) ExplainFailures(u *unstructured.Unstructured) {
	facts := DescribeObject(u)
	status, _ := u.Object["status"].(map[string]any)
	features, _ := status["featureSummaries"].([]any)
	for _, item := range features {
		f, _ := item.(map[string]any)
		id := stringField(f, "featureID")
		state := facts.Features[id]
		if state != "Failed" && state != retrying && state != nonRetriable {
			continue
		}
		failure := Failure{Feature: id, State: state, Message: resultReason(stringField(f, "failureMessage"))}
		if count, ok, _ := unstructured.NestedInt64(f, "consecutiveFailures"); ok {
			failure.ConsecutiveFailures = &count
		}
		if r.Reason != "" && (strings.HasPrefix(failure.Message, r.Reason) || strings.HasPrefix(resultReason(id+": "+failure.Message), r.Reason)) {
			r.Reason = ""
		}
		r.Failures = append(r.Failures, failure)
	}
	for _, item := range currentReleases(status, facts.Features["Helm"]) {
		release, _ := item.(map[string]any)
		if release["status"] == "Conflict" {
			if len(r.Conflicts) >= maxReleaseConflicts {
				r.ConflictsOmitted++
				continue
			}
			r.Conflicts = append(r.Conflicts, ReleaseConflict{
				ManagedRelease: ManagedRelease{Namespace: stringField(release, "releaseNamespace"), Name: stringField(release, "releaseName")},
				Message:        resultReason(stringField(release, "conflictMessage")),
			})
		}
	}
}

func (facts *ResourceFacts) SummaryResult(u *unstructured.Unstructured) (string, string) {
	status, _ := u.Object["status"].(map[string]any)
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
	state := facts.State
	reason := facts.problem.message
	switch state {
	case "Failed":
		if mode == "DryRun" {
			state = "Dry run failed"
		}
	case "Not reported":
		reason = "Sveltos hasn’t reported a result for every feature yet."
	case "Blocked":
		reason = cmp.Or(facts.Dependencies, "Sveltos hasn’t reported what is blocking delivery.")
	case "Paused":
		reason = stringField(status, "suspensionReason")
	}
	return state, resultReason(reason)
}
