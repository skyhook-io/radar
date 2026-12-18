package issues

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestOriginalIssueRecurrenceAcrossGroupedMembership(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	checked := t0.Add(time.Hour)
	crashing := func(name string, owner Ref, onset time.Time) Issue {
		i := flatPod(name, "CrashLoopBackOff", SeverityCritical, owner, onset, checked)
		i.ResourceCreatedAt = onset.Add(-time.Minute)
		return i
	}
	observe := func(t *testing.T, before, after []Issue, target Ref) issuesapi.OriginalIssueObservation {
		t.Helper()
		if len(before) != 1 || len(after) != 1 || after[0].ID != before[0].ID {
			t.Fatalf("issue identity changed: before %+v after %+v", before, after)
		}
		snapshot := issuesapi.SnapshotIssue(before[0], t0.Add(10*time.Minute))
		// Hub evaluates the issue it decodes from Radar's JSON.
		wire, err := json.Marshal(after)
		if err != nil {
			t.Fatal(err)
		}
		var decoded []Issue
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		local := issuesapi.EvaluateOriginalIssue(before[0].ID, target, &snapshot, issuesapi.RecoveryRead{Issues: after, Coverage: "ok"})
		hosted := issuesapi.EvaluateOriginalIssue(before[0].ID, target, &snapshot, issuesapi.RecoveryRead{Issues: decoded, Coverage: "ok"})
		if local != hosted {
			t.Fatalf("decoded issue evaluates differently: local %+v hosted %+v", local, hosted)
		}
		return local
	}

	t.Run("pod churn under a workload", func(t *testing.T) {
		dep := Ref{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web"}
		before := GroupIssues([]Issue{crashing("web-a", dep, t0), crashing("web-b", dep, t0.Add(5*time.Minute))})
		// The oldest crashing pod is replaced; the workload never stops failing.
		after := GroupIssues([]Issue{crashing("web-b", dep, t0.Add(5*time.Minute)), crashing("web-c", dep, t0.Add(20*time.Minute))})
		got := observe(t, before, after, dep)
		if !after[0].FirstSeen.After(before[0].FirstSeen) {
			t.Fatalf("grouped onset did not advance: before %v after %v", before[0].FirstSeen, after[0].FirstSeen)
		}
		if got.Status != "active" || got.Reason != "detected" {
			t.Fatalf("continuous failure across pod churn = %+v, want detected", got)
		}
	})

	t.Run("new onset on a standalone pod", func(t *testing.T) {
		pod := Ref{Kind: "Pod", Namespace: "ns", Name: "solo"}
		before := GroupIssues([]Issue{crashing("solo", Ref{}, t0)})
		after := GroupIssues([]Issue{crashing("solo", Ref{}, t0.Add(20*time.Minute))})
		if got := observe(t, before, after, pod); got.Status != "active" || got.Reason != "detected_again" {
			t.Fatalf("later onset on the subject itself = %+v, want detected_again", got)
		}
	})
}
