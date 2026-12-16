package ai

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/investigation"
)

func TestAssessmentForExplanation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker StreamEvent
		result StreamEvent
		valid  bool
	}{
		{"initial", StreamEvent{Type: "turn"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "Missing Secret"}}}, true},
		{"verification", StreamEvent{Type: "turn", Question: "Recheck", Verify: true}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "Still missing"}}}, true},
		{"healthy", StreamEvent{Type: "turn"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Healthy: true, Report: "All replicas ready"}}}, true},
		{"inconclusive", StreamEvent{Type: "turn"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Inconclusive: true, Report: "Logs unavailable"}}}, true},
		{"healthy verification", StreamEvent{Type: "turn", Question: "Recheck", Verify: true}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Healthy: true}}}, true},
		{"revised healthy", StreamEvent{Type: "turn", Question: "What about now?"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Summary: "Recovered", Healthy: true, RevisesAssessment: true}}}, true},
		{"ordinary healthy answer", StreamEvent{Type: "turn", Question: "What does ready mean?"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Healthy: true}}}, false},
		{"empty", StreamEvent{Type: "turn"}, StreamEvent{Type: "done", Diag: &Diagnosis{}}, false},
		{"ordinary question", StreamEvent{Type: "turn", Question: "Why?"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "An answer"}}}, false},
		{"explanation", StreamEvent{Type: "turn", ExplainAssessment: 2}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "An explanation"}}}, false},
		{"apply", StreamEvent{Type: "turn", Apply: true}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "Applied"}}}, false},
		{"error", StreamEvent{Type: "turn"}, StreamEvent{Type: "error"}, false},
		{"no assessment", StreamEvent{Type: "turn"}, StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{Report: "No conclusion"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Run{subs: map[int]chan RunEvent{}}
			r.append(tc.marker)
			r.append(tc.result)
			got, err := r.assessmentForExplanation(2)
			if (err == nil) != tc.valid {
				t.Fatalf("assessment=%v err=%v valid=%v", got, err, tc.valid)
			}
			for _, seq := range []int{-1, 0, 1, 3} {
				if _, err := r.assessmentForExplanation(seq); !errors.Is(err, ErrInvalidExplanation) {
					t.Fatalf("seq %d accepted: %v", seq, err)
				}
			}
		})
	}
}

func TestExplanationCompletionDoesNotPromoteModelVerdict(t *testing.T) {
	for _, verdict := range []investigation.Verdict{
		{RootCause: "Simplified cause", Remediation: []string{"An unrequested fix"}},
		{Healthy: true},
	} {
		diag := Diagnosis{Verdict: verdict}
		r := &Run{status: "running", inFlight: true, preview: "Original cause", subs: map[int]chan RunEvent{}}
		r.append(StreamEvent{Type: "turn", ExplainAssessment: 2})
		diag.Report = "A plain-language explanation."
		diag.SessionID = "continued-session"
		r.finishTurn(diag, nil, false, time.Minute)
		got := r.events[len(r.events)-1].Event.Diag
		if r.preview != "Original cause" || r.sessionID != "continued-session" {
			t.Fatalf("explanation changed preview or lost session: %+v", r.Summary())
		}
		if got.Report != diag.Report || got.RootCause != "" || got.Healthy || len(got.Remediation) != 0 || got.RootCauseEvidence != nil {
			t.Fatalf("explanation promoted a model verdict: %+v", got)
		}
	}
}

func TestExplanationReusesTurnAndPersistsOrigin(t *testing.T) {
	store, _ := testStore(t)
	m := persistedManager(t, store, "ctx")
	requests := make(chan Request, 1)
	release := make(chan struct{})
	m.diagnose = func(ctx context.Context, req Request, emit func(StreamEvent)) (Diagnosis, error) {
		requests <- req
		select {
		case <-release:
		case <-ctx.Done():
			return Diagnosis{}, ctx.Err()
		}
		return Diagnosis{Verdict: investigation.Verdict{Report: "Your app cannot start because its required configuration is missing."}, SessionID: "session"}, nil
	}
	r := &Run{ID: "explain", Context: "ctx", Agent: "claude", Profile: ExecutionProfileSafeguarded,
		status: "done", sessionID: "session", hydrated: true, store: store, subs: map[int]chan RunEvent{}, CreatedAt: nowUTC(), updatedAt: nowUTC()}
	m.runs[r.ID] = r
	m.order = []string{r.ID}
	store.SaveRun(r.Summary())
	r.append(StreamEvent{Type: "turn"})
	r.append(StreamEvent{Type: "done", Diag: &Diagnosis{Verdict: investigation.Verdict{RootCause: "Missing Secret", Report: "The saved analysis.", Remediation: []string{"Restore the configuration."}}}})
	if err := m.AddExplanation(r.ID, 2, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-requests:
		if req.Explanation == nil || req.Explanation.RootCause != "Missing Secret" || req.SessionID != "session" || req.Apply || req.Verify {
			t.Fatalf("wrong explanation request: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("agent not invoked")
	}
	if err := m.AddExplanation(r.ID, 2, nil); !errors.Is(err, ErrTurnInFlight) {
		t.Fatalf("concurrent explanation: %v", err)
	}
	store.(*sqliteRunStore).barrier()
	events, err := store.LoadEvents(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[2].Event.ExplainAssessment != 2 || events[2].Event.Question != "Explain simply" {
		t.Fatalf("origin missing on replay: %+v", events)
	}
	_, live, _, cancel, err := r.Subscribe(3)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	close(release)
	select {
	case event := <-live:
		if event.Event.Type != "done" || event.Event.Diag == nil || event.Event.Diag.Report == "" {
			t.Fatalf("no final explanation: %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("explanation did not finish")
	}
	store.(*sqliteRunStore).barrier()
	restarted := persistedManager(t, store, "ctx")
	backlog, _, _, unsubscribe, err := restarted.Get(r.ID).Subscribe(0)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if len(backlog) != 4 || backlog[2].Event.ExplainAssessment != 2 || backlog[3].Event.Diag.Report == "" {
		t.Fatalf("completed explanation lost on restart: %+v", backlog)
	}
}
