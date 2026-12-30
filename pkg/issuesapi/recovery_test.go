package issuesapi

import (
	"testing"
	"time"
)

func TestEvaluateOriginalIssueRecurrenceNeedsSubjectOnset(t *testing.T) {
	target := Ref{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout"}
	t0 := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	snapshot := &IssueSnapshot{ObservedAt: t0.Add(10 * time.Minute), AffectedCreatedAt: t0, FirstSeen: t0, Category: string(CategoryCrashLoop), Kind: target.Kind, Namespace: target.Namespace, Name: target.Name}
	current := Issue{ID: "issue-1", Category: CategoryCrashLoop, Group: target.Group, Kind: target.Kind, Namespace: target.Namespace, Name: target.Name, FirstSeen: t0.Add(20 * time.Minute)}
	observe := func(issue Issue) OriginalIssueObservation {
		return EvaluateOriginalIssue("issue-1", target, snapshot, RecoveryRead{Issues: []Issue{issue}, Coverage: "ok"})
	}
	grouped := current
	grouped.Count, grouped.Members = 1, []Ref{{Kind: "Pod", Namespace: "shop", Name: "checkout-7d9c-xk2lp"}}
	if got := observe(grouped); got.Status != "active" || got.Reason != "detected" {
		t.Fatalf("pod churn under the workload = %+v, want the same detection", got)
	}
	if got := observe(current); got.Status != "active" || got.Reason != "detected_again" {
		t.Fatalf("later onset on the subject itself = %+v, want detected_again", got)
	}
}

func TestOriginalIssueRuntimeQuietWindowIsNotClearance(t *testing.T) {
	target := Ref{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout"}
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	for _, category := range []Category{CategoryCrashLoop, CategoryOOMKilled, CategoryHighRestart, CategoryLivenessProbeFail} {
		t.Run(string(category), func(t *testing.T) {
			snapshot := &IssueSnapshot{ObservedAt: now, AffectedCreatedAt: now.Add(-time.Hour), Category: string(category), Kind: target.Kind, Namespace: target.Namespace, Name: target.Name}
			read := RecoveryRead{
				Issues:   []Issue{},
				Coverage: "ok",
				Evidence: &RecoveryEvidence{CreatedAt: now.Add(-time.Hour), Summary: "Containers have been running for at least five minutes."},
			}
			got := EvaluateOriginalIssue("issue-1", target, snapshot, read)
			if got.Status != "unknown" || got.Reason != "recently_stable" || got.Evidence != read.Evidence.Summary {
				t.Fatalf("quiet window = %+v, want unconfirmed with stability evidence", got)
			}
		})
	}
}
