package issues

import aicontext "github.com/skyhook-io/radar/pkg/ai/context"

// issueToActivation projects an Issue into the top-level CEL bindings
// declared by internal/filter.envIssue. Time is exposed as a unix-second
// integer so the agent can compare with `last_seen > 1700000000` or
// `last_seen > int(timestamp("2025-01-01T00:00:00Z"))` (getSeconds() would be the
// seconds field, 0-59, not the epoch) —
// CEL's int domain is the lowest-friction lingua franca.
func issueToActivation(i Issue) map[string]any {
	var lastSeen, firstSeen, resourceCreatedAt int64
	var onsetCoverageUnknown int64
	if !i.LastSeen.IsZero() {
		lastSeen = i.LastSeen.Unix()
	}
	if !i.FirstSeen.IsZero() {
		firstSeen = i.FirstSeen.Unix()
	}
	if !i.ResourceCreatedAt.IsZero() {
		resourceCreatedAt = i.ResourceCreatedAt.Unix()
	}
	if i.OnsetCoverage != nil {
		onsetCoverageUnknown = int64(i.OnsetCoverage.Unknown)
	} else if i.OnsetUnknown {
		onsetCoverageUnknown = 1
	}
	return map[string]any{
		"severity":       string(i.Severity),
		"source":         string(i.Source),
		"category":       string(i.Category),
		"category_group": string(i.CategoryGroup),
		"kind":           i.Kind,
		"group":          i.Group,
		// `ns` rather than `namespace` — `namespace` is a CEL reserved
		// identifier and bare references fail at parse time. See
		// internal/filter.envIssue for the rationale.
		"ns":     i.Namespace,
		"name":   i.Name,
		"reason": i.Reason,
		// A filter that could see a secret could be used to guess it.
		"message":            aicontext.RedactKnownSecrets(i.Message),
		"cause":              aicontext.RedactKnownSecrets(i.Cause),
		"action":             aicontext.RedactKnownSecrets(i.Action),
		"remediation_kind":   i.RemediationKind,
		"remediation_target": i.RemediationTarget,
		"count":              int64(i.Count),
		// first_seen is the evidence-backed active-time anchor (the queue's sort axis);
		// last_seen churns to compose-time every poll, so `last_seen > X` ("older
		// than…") is near-useless. Both are int unix seconds; first_seen=0 means
		// the anchor is unknown, so age filters must guard first_seen != 0.
		"first_seen":             firstSeen,
		"onset_unknown":          i.OnsetUnknown,
		"onset_coverage_unknown": onsetCoverageUnknown,
		"resource_created_at":    resourceCreatedAt,
		"last_seen":              lastSeen,
		"grouping_scope":         string(i.GroupingScope),
		"restart_count":          int64(i.RestartCount),
		"last_terminated_reason": i.LastTerminatedReason,
		// Semantics documented on issuesapi.Issue.IssueTiming / IssueTimingBasis.
		"issue_timing":          i.IssueTiming,
		"issue_timing_basis":    i.IssueTimingBasis,
		"operation_retry_count": int64(i.OperationRetryCount),
		"stuck":                 i.Stuck,
	}
}
