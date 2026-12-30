package issuesapi

import (
	"strings"
	"time"
)

// IssueSnapshot records the originally observed issue on an investigation.
// Its timestamps are optional because a detector may not know the onset or
// the creation time of the affected resource.
type IssueSnapshot struct {
	ObservedAt        time.Time `json:"observedAt,omitzero"`
	AffectedCreatedAt time.Time `json:"affectedCreatedAt,omitzero"`
	FirstSeen         time.Time `json:"firstSeen,omitzero"`
	Severity          string    `json:"severity"`
	Category          string    `json:"category"`
	Reason            string    `json:"reason"`
	Kind              string    `json:"kind"`
	Namespace         string    `json:"namespace"`
	Name              string    `json:"name"`
}

func SnapshotIssue(issue Issue, observedAt time.Time) IssueSnapshot {
	if issue.LastSeen.Before(observedAt) {
		observedAt = issue.LastSeen
	}
	return IssueSnapshot{
		ObservedAt:        observedAt.UTC(),
		AffectedCreatedAt: issue.ResourceCreatedAt.UTC(),
		FirstSeen:         issue.FirstSeen.UTC(),
		Severity:          string(issue.Severity),
		Category:          string(issue.Category),
		Reason:            issue.Reason,
		Kind:              issue.Kind,
		Namespace:         issue.Namespace,
		Name:              issue.Name,
	}
}

// Matches checks the saved subject. The run stores the API group separately.
func (s *IssueSnapshot) Matches(target Ref) bool {
	return s != nil && s.Category != "" && strings.EqualFold(s.Kind, target.Kind) &&
		s.Namespace == target.Namespace && s.Name == target.Name
}

// IssueMatchesRef compares the detector's subject with an exact resource.
func IssueMatchesRef(issue Issue, target Ref) bool {
	return issue.Group == target.Group && strings.EqualFold(issue.Kind, target.Kind) &&
		strings.EqualFold(issue.Namespace, target.Namespace) && strings.EqualFold(issue.Name, target.Name)
}

// RecoveryEvidence is a positive observation of a requested symptom. A
// consumer still has to establish target continuity and full read coverage.
type RecoveryEvidence struct {
	CreatedAt time.Time `json:"createdAt"`
	Summary   string    `json:"summary"`
}

// RecoveryRead is the issue list and completeness of a caller-authorized read.
type RecoveryRead struct {
	Issues   []Issue
	Coverage string
	Partial  bool
	Evidence *RecoveryEvidence
}

// OriginalIssueObservation is a point-in-time result about one original
// symptom. It does not attest that an action caused the observed change.
type OriginalIssueObservation struct {
	Status    string    `json:"status"`
	Reason    string    `json:"reason"`
	Category  Category  `json:"category,omitempty"`
	Evidence  string    `json:"evidence,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// EvaluateOriginalIssue applies the same clearance rules in local Radar and
// hosted investigations. The caller binds the snapshot and live read to the
// authorized run and adds the time it completed the read.
func EvaluateOriginalIssue(id string, target Ref, snapshot *IssueSnapshot, read RecoveryRead) OriginalIssueObservation {
	if read.Coverage != "ok" || read.Issues == nil {
		return OriginalIssueObservation{Status: "unknown", Reason: "incomplete_read"}
	}
	anchored := snapshot.Matches(target)
	for _, issue := range read.Issues {
		if issue.ID == id && IssueMatchesRef(issue, target) {
			reason := "detected"
			// A grouped issue's onset is the earliest among the members present
			// now, so it advances when an older member leaves while the symptom
			// continues. Only an issue about its subject alone dates a new occurrence.
			if anchored && !snapshot.FirstSeen.IsZero() && len(issue.Members) == 0 && issue.FirstSeen.After(snapshot.FirstSeen) {
				reason = "detected_again"
			}
			return OriginalIssueObservation{Status: "active", Reason: reason, Category: issue.Category}
		}
	}
	// A visible match stands on its own. An empty read only means something
	// after every source relevant to this resource was visible.
	if read.Partial {
		return OriginalIssueObservation{Status: "unknown", Reason: "incomplete_read"}
	}
	if !anchored || snapshot.ObservedAt.IsZero() || snapshot.AffectedCreatedAt.IsZero() {
		return OriginalIssueObservation{Status: "unknown", Reason: "unverified_origin"}
	}
	category := Category(snapshot.Category)
	for _, issue := range read.Issues {
		if issue.Category == category {
			return OriginalIssueObservation{Status: "unknown", Reason: "different_occurrence", Category: category}
		}
	}
	evidence := read.Evidence
	if evidence == nil || evidence.CreatedAt.IsZero() || strings.TrimSpace(evidence.Summary) == "" {
		return OriginalIssueObservation{Status: "unknown", Reason: "unconfirmed_health", Category: category}
	}
	// An owner cannot have been created after an originally affected member.
	// At second precision also require evidence of a later failing observation.
	createdAt := evidence.CreatedAt.Truncate(time.Second)
	if createdAt.After(snapshot.AffectedCreatedAt.Truncate(time.Second)) || !createdAt.Before(snapshot.ObservedAt.Truncate(time.Second)) {
		return OriginalIssueObservation{Status: "unknown", Reason: "target_changed", Category: category}
	}
	// Readiness and a brief quiet period after a restart are compatible with
	// a recurring failure. Keep the stability evidence without retiring a fix.
	switch category {
	case CategoryCrashLoop, CategoryOOMKilled, CategoryHighRestart, CategoryLivenessProbeFail:
		return OriginalIssueObservation{Status: "unknown", Reason: "recently_stable", Category: category, Evidence: evidence.Summary}
	}
	return OriginalIssueObservation{Status: "cleared", Reason: "healthy_target", Category: category, Evidence: evidence.Summary}
}
