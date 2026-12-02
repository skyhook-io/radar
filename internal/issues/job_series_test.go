package issues

import (
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/subject"
)

func failedJob(ns, name string, seen time.Time) Issue {
	return classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Group: "batch", Kind: "Job", Namespace: ns, Name: name, Reason: "BackoffLimitExceeded", LastSeen: seen})
}

// Owner-less Jobs that a tool creates on a schedule (velero's repository
// maintenance, trivy-operator's scans) differ only by a generated last name
// segment. Each run is the same problem, so it must be one issue whose subject
// is still a real Job, not one issue per run.
func TestJobSeries_OneIssuePerSeries(t *testing.T) {
	now := time.Now()
	names := []string{
		"radar-pr-vol-default-kopia-maintain-job-1796082323462",
		"radar-pr-vol-default-kopia-maintain-job-1796082623462",
		"radar-pr-vol-default-kopia-maintain-job-1796082923462",
	}
	// Production stamps every row with the same compose time, so the
	// representative falls to name order: the oldest run still present. It
	// changes only when that run is deleted, not on every new run.
	var flat []Issue
	for _, n := range names {
		flat = append(flat, failedJob("velero", n, now))
	}
	grouped := GroupIssues(flat)
	if len(grouped) != 1 {
		t.Fatalf("got %d issues, want 1", len(grouped))
	}
	g := grouped[0]
	if g.Kind != "Job" || g.Name != names[0] {
		t.Errorf("subject = %s/%s, want the oldest real Job %s", g.Kind, g.Name, names[0])
	}
	if len(g.Members) != 2 {
		t.Errorf("members = %v, want the two other Jobs", g.Members)
	}
	if g.Category != issuesapi.CategoryJobFailed {
		t.Errorf("category = %q", g.Category)
	}
}

// The ID depends only on a Job's own name, so it holds as runs come and go.
func TestJobSeries_IDStableAcrossRuns(t *testing.T) {
	now := time.Now()
	first := failedJob("velero", "repo-maintain-job-1796082323462", now)
	later := failedJob("velero", "repo-maintain-job-1796099999999", now)
	if first.ID != later.ID {
		t.Fatalf("IDs differ across runs: %q vs %q", first.ID, later.ID)
	}
	if got := GroupIssues([]Issue{later})[0].ID; got != first.ID {
		t.Errorf("single-run group ID = %q, want %q", got, first.ID)
	}
	// The series key is its own form: a real Job named like the series keeps
	// its own identity.
	if real := failedJob("velero", "repo-maintain-job", now); real.ID == first.ID {
		t.Error("a Job named like the series shares the series ID")
	}
}

func TestJobSeries_TrivySeries(t *testing.T) {
	now := time.Now()
	node := []Issue{
		failedJob("trivy-system", "node-collector-84cfd45c44", now),
		failedJob("trivy-system", "node-collector-7d9f8b6c5", now),
	}
	scan := []Issue{
		failedJob("trivy-system", "scan-vulnerabilityreport-5c8d7f9b4", now),
		failedJob("trivy-system", "scan-vulnerabilityreport-6f74b9c8d", now),
	}
	if got := len(GroupIssues(append(node, scan...))); got != 2 {
		t.Errorf("got %d issues, want 2 (node-collector and scan series)", got)
	}
}

func TestJobSeries_NamesThatAreNotGenerated(t *testing.T) {
	for _, name := range []string{"backup-tenant12345", "api-server", "job-v2", "migrate"} {
		if _, ok := JobSeriesName(name); ok {
			t.Errorf("%q treated as generated", name)
		}
	}
	now := time.Now()
	a := failedJob("ns", "backup-tenant12345", now)
	b := failedJob("ns", "backup-tenant67890", now)
	if a.ID == b.ID {
		t.Error("distinct tenant Jobs share an ID")
	}
	// A plain Job keeps the ID it had before series keying existed.
	plain := failedJob("ns", "migrate", now)
	if want := subject.StableID(subject.Scope(issuesapi.ScopeWorkload), resourceKey("batch", "Job", "ns", "migrate"), string(issuesapi.CategoryJobFailed)); plain.ID != want {
		t.Errorf("plain Job ID = %q, want %q", plain.ID, want)
	}
}

func TestJobSeries_GeneratedSegment(t *testing.T) {
	cases := map[string]bool{
		"1796082323462": true,  // velero ms timestamp
		"29012345":      true,  // CronJob run number
		"20261201":      true,  // date
		"84cfd45c44":    true,  // trivy hash (random alphabet)
		"x7k2b":         true,  // generateName suffix
		"bcdfg":         true,  // generateName suffix with no digit
		"1234567":       false, // too short for digits, has 0/1/3
		"a1b2c3d4":      false, // hex ID: a tenant or a commit
		"abcdefab":      false, // hex without a digit
		"tenant12345":   false,
		"server":        false,
		"v2":            false,
		"":              false,
	}
	for seg, want := range cases {
		if got := generatedSegment(seg); got != want {
			t.Errorf("generatedSegment(%q) = %v, want %v", seg, got, want)
		}
	}
}

// Pod rows whose Owner is a series Job land in the series issue with the Job
// rows, and CronJob-owned or Deployment issues keep their existing IDs.
func TestJobSeries_PodsAndOtherOwners(t *testing.T) {
	now := time.Now()
	jobA := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082323462"}
	jobB := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082623462"}
	podA := classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobA.Name + "-x7k2b", Reason: "CrashLoopBackOff", Owner: jobA, LastSeen: now})
	podB := classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobB.Name + "-q9z4d", Reason: "CrashLoopBackOff", Owner: jobB, LastSeen: now})
	if got := GroupIssues([]Issue{podA, podB}); len(got) != 1 || got[0].Kind != "Job" {
		t.Fatalf("pod rows under a Job series: got %d issues, want 1 with a Job subject", len(got))
	}

	cron := Ref{Group: "batch", Kind: "CronJob", Namespace: "ns", Name: "nightly"}
	cronPod := classifiedIssue(Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "nightly-29012345-x7k2b", Reason: "CrashLoopBackOff", Owner: cron})
	if want := subject.StableID(subject.ScopeForKind("CronJob"), resourceKey("batch", "CronJob", "ns", "nightly"), string(issuesapi.CategoryCrashLoop)); cronPod.ID != want {
		t.Errorf("CronJob-owned ID = %q, want %q", cronPod.ID, want)
	}
	deploy := Ref{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "web-84cfd45c44"}
	depPod := classifiedIssue(Issue{Source: SourceProblem, Kind: "Pod", Namespace: "ns", Name: "web-x", Reason: "CrashLoopBackOff", Owner: deploy})
	if want := subject.StableID(subject.ScopeForKind("Deployment"), resourceKey("apps", "Deployment", "ns", "web-84cfd45c44"), string(issuesapi.CategoryCrashLoop)); depPod.ID != want {
		t.Errorf("Deployment-owned ID = %q, want %q", depPod.ID, want)
	}
}

// Dedup keys on the series too: a run whose pods crashloop and a run that only
// reports BackoffLimitExceeded are one incident, the crashloop, not two issues.
func TestJobSeries_DedupAcrossRuns(t *testing.T) {
	now := time.Now()
	jobA := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082323462"}
	pod := classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobA.Name + "-x7k2b", Reason: "CrashLoopBackOff", Owner: jobA, LastSeen: now})
	otherRun := failedJob("velero", "repo-maintain-job-1796082623462", now)
	flat := dedupeWorkloadDegradedOverChild([]Issue{pod, otherRun})
	got := GroupIssues(flat)
	if len(got) != 1 || got[0].Category != issuesapi.CategoryCrashLoop {
		t.Fatalf("got %d issues %+v, want one crashloop issue", len(got), got)
	}
	// The suppressed run still finds the issue that absorbed it.
	for _, kind := range []string{"Job", "job"} {
		if found := RelatedIssuesFrom(flat, got, RelatedIssueOptions{AllowUnfilteredEvidence: true}, "batch", kind, "velero", otherRun.Name); len(found) != 1 {
			t.Errorf("suppressed run (kind %q): got %d issues, want the series issue", kind, len(found))
		}
	}
	// A plain Job doesn't match a series it only resembles.
	if found := RelatedIssuesFrom(flat, got, RelatedIssueOptions{AllowUnfilteredEvidence: true}, "batch", "Job", "velero", "repo-maintain-job"); len(found) != 0 {
		t.Errorf("plain Job named like the series: got %d issues, want none", len(found))
	}
}

// Every run in a series finds the series issue, not only the run it names.
func TestJobSeries_EveryRunFindsTheIssue(t *testing.T) {
	now := time.Now()
	jobA := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082323462"}
	jobB := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082623462"}
	flat := []Issue{
		classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobA.Name + "-x7k2b", Reason: "CrashLoopBackOff", Owner: jobA, LastSeen: now}),
		classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobB.Name + "-q9z4d", Reason: "CrashLoopBackOff", Owner: jobB, LastSeen: now}),
	}
	grouped := GroupIssues(flat)
	for _, j := range []Ref{jobA, jobB} {
		got := RelatedIssuesFrom(flat, grouped, RelatedIssueOptions{AllowUnfilteredEvidence: true}, "batch", "Job", "velero", j.Name)
		if len(got) != 1 {
			t.Errorf("Job %s: got %d issues, want the series issue", j.Name, len(got))
			continue
		}
		if !Concerns(got[0], "batch", "Job", "velero", j.Name) {
			t.Errorf("Job %s: the series issue should concern every run", j.Name)
		}
		if ref := OtherSubject(got[0], "batch", "Job", "velero", j.Name); ref != nil {
			t.Errorf("Job %s: series issue attributed to another subject %v", j.Name, *ref)
		}
	}
}

// Resource health asks whether this run is broken: a run that succeeded is not
// broken because an older run of its series failed, but a run whose own
// problem folded into the series issue is.
func TestJobSeries_OwnRunOnly(t *testing.T) {
	now := time.Now()
	jobA := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082323462"}
	jobB := Ref{Group: "batch", Kind: "Job", Namespace: "velero", Name: "repo-maintain-job-1796082623462"}
	succeeded := "repo-maintain-job-1796082923462"
	flat := []Issue{
		classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobA.Name + "-x7k2b", Reason: "CrashLoopBackOff", Owner: jobA, LastSeen: now}),
		classifiedIssue(Issue{Source: SourceProblem, Severity: "warning", Kind: "Pod", Namespace: "velero", Name: jobB.Name + "-q9z4d", Reason: "CrashLoopBackOff", Owner: jobB, LastSeen: now}),
	}
	grouped := GroupIssues(flat)
	opts := RelatedIssueOptions{AllowUnfilteredEvidence: true, OwnRunOnly: true}
	for _, name := range []string{jobA.Name, jobB.Name} {
		if got := RelatedIssuesFrom(flat, grouped, opts, "batch", "Job", "velero", name); len(got) != 1 {
			t.Errorf("failed run %s: got %d issues, want the series issue", name, len(got))
		}
	}
	if got := RelatedIssuesFrom(flat, grouped, opts, "batch", "Job", "velero", succeeded); len(got) != 0 {
		t.Errorf("succeeded run: got %d issues, want none", len(got))
	}
	opts.OwnRunOnly = false
	if got := RelatedIssuesFrom(flat, grouped, opts, "batch", "Job", "velero", succeeded); len(got) != 1 {
		t.Errorf("succeeded run without OwnRunOnly: got %d issues, want the series issue", len(got))
	}
}
