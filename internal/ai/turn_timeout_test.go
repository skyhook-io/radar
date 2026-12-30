package ai

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTurnTimeoutFromSeconds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seconds int
		want    time.Duration
		wantErr bool
	}{
		{name: "default", seconds: 0},
		{name: "one minute", seconds: 60, want: time.Minute},
		{name: "one hour", seconds: 3600, want: time.Hour},
		{name: "upper bound", seconds: 86400, want: 24 * time.Hour},
		{name: "too short", seconds: 59, wantErr: true},
		{name: "too long", seconds: 86401, wantErr: true},
		{name: "negative", seconds: -60, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TurnTimeoutFromSeconds(tc.seconds)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidTurnTimeout) {
					t.Fatalf("error = %v, want ErrInvalidTurnTimeout", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("timeout = %s, err = %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestRunTurnTimeoutSummaryRecordsOnlyOverride(t *testing.T) {
	t.Setenv("RADAR_AI_TURN_TIMEOUT", "45m")
	run := &Run{TurnTimeout: 2 * time.Hour}
	if got := run.Summary().TurnTimeoutSeconds; got != 7200 {
		t.Fatalf("override summary = %v seconds, want 7200", got)
	}
	run.TurnTimeout = 0
	if got := run.Summary().TurnTimeoutSeconds; got != 0 {
		t.Fatalf("summary of default run = %v seconds, want no override", got)
	}
	if got := run.effectiveTurnTimeout(); got != 45*time.Minute {
		t.Fatalf("effective timeout = %s, want the process default 45m", got)
	}
}

func TestRunTurnTimeoutIsPersisted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ai-runs.db")
	st, err := OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.SaveRun(RunSummary{
		ID: "run-timeout", Kind: "Pod", Name: "p", Context: "ctx-a",
		Agent: "claude", Profile: ExecutionProfileSafeguarded,
		TurnTimeoutSeconds: 3600,
		Status:             "done", CreatedAt: nowUTC(), UpdatedAt: nowUTC(),
	})
	st.Close()

	st2, err := OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	m := NewRunManager(nil, func() string { return "" }, "", func() string { return "ctx-a" }, st2)
	defer m.Shutdown()
	run := m.get("run-timeout")
	if run == nil {
		t.Fatal("persisted run was not loaded")
	}
	if run.TurnTimeout != time.Hour {
		t.Fatalf("loaded timeout = %s, want 1h", run.TurnTimeout)
	}
}

func TestStartKeepsTurnTimeoutOverride(t *testing.T) {
	m := NewRunManager(nil, func() string { return "" }, "", func() string { return "ctx-a" }, nil)
	defer m.Shutdown()
	summary, err := m.Start(StartSpec{Question: "why?", TurnTimeout: 90 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if summary.TurnTimeoutSeconds != 5400 {
		t.Fatalf("summary timeout = %v seconds, want 5400", summary.TurnTimeoutSeconds)
	}
	if _, err := m.Start(StartSpec{Question: "why?", TurnTimeout: 30 * time.Second}); !errors.Is(err, ErrInvalidTurnTimeout) {
		t.Fatalf("invalid override error = %v, want ErrInvalidTurnTimeout", err)
	}
}

func TestDefaultRunTimeoutFollowsChangedServerDefault(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ai-runs.db")
	st, err := OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.SaveRun(RunSummary{
		ID: "run-default", Kind: "Pod", Name: "p", Context: "ctx-a",
		Agent: "claude", Profile: ExecutionProfileSafeguarded,
		Status: "done", CreatedAt: nowUTC(), UpdatedAt: nowUTC(),
	})
	st.Close()

	t.Setenv("RADAR_AI_TURN_TIMEOUT", "90.5s")
	st2, err := OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	m := NewRunManager(nil, func() string { return "" }, "", func() string { return "ctx-a" }, st2)
	defer m.Shutdown()
	run := m.get("run-default")
	if run == nil {
		t.Fatal("persisted run was not loaded")
	}
	if run.TurnTimeout != 0 || run.effectiveTurnTimeout() != 90500*time.Millisecond {
		t.Fatalf("default run timeout = %s, want current process default 90.5s", run.effectiveTurnTimeout())
	}
	t.Setenv("RADAR_AI_TURN_TIMEOUT", "2m")
	if got := run.effectiveTurnTimeout(); got != 2*time.Minute {
		t.Fatalf("default run after operator change = %s, want 2m", got)
	}
}
