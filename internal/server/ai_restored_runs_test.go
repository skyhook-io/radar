package server

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/k8s"
)

// A run restored from history stays resumable on the connection Radar serves
// after the restart, and goes stale when that connection retires: a reconnect
// can point the same context name at another cluster.
func TestRestoredRunGoesStaleWhenTheServingConnectionRetires(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	dbPath := filepath.Join(t.TempDir(), "ai-runs.db")
	previous, err := ai.OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	previous.SaveRun(ai.RunSummary{ID: "run-restored", Kind: "Pod", Name: "web", Context: "cluster-a", Status: "done", CreatedAt: now, UpdatedAt: now})
	previous.Close()

	store, err := ai.OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	runs := ai.NewRunManager(nil, func() string { return "" }, "", func() string { return "cluster-a" }, store)
	t.Cleanup(runs.Shutdown)
	s := &Server{aiRuns: runs}

	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"})
	s.attachRestoredRuns()
	if got := runs.Get("run-restored").Summary().Status; got != "done" {
		t.Fatalf("restored run after restart = %q, want done (resumable)", got)
	}

	k8s.RetireServingConnection()
	deadline := time.Now().Add(2 * time.Second)
	for runs.Get("run-restored").Summary().Status != "stale" {
		if time.Now().After(deadline) {
			t.Fatalf("restored run after its connection retired = %q, want stale", runs.Get("run-restored").Summary().Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Shutdown stops investigations before it retires the connection, so a run
// stays resumable after the restart instead of going stale.
func TestShutdownOrderKeepsRunsResumable(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	dbPath := filepath.Join(t.TempDir(), "ai-runs.db")
	previous, err := ai.OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	previous.SaveRun(ai.RunSummary{ID: "run-1", Kind: "Pod", Name: "web", Context: "cluster-a", Status: "done", CreatedAt: now, UpdatedAt: now})
	previous.Close()
	store, err := ai.OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	runs := ai.NewRunManager(nil, func() string { return "" }, "", func() string { return "cluster-a" }, store)
	s := &Server{aiRuns: runs}
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"})
	s.attachRestoredRuns()

	s.StopInvestigations()
	k8s.CloseConnectionAdmissions()
	time.Sleep(100 * time.Millisecond) // give a wrongly ordered watcher time to act

	reopened, err := ai.OpenRunStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	after := ai.NewRunManager(nil, func() string { return "" }, "", func() string { return "cluster-a" }, reopened)
	defer after.Shutdown()
	if got := after.Get("run-1").Summary().Status; got != "done" {
		t.Fatalf("run after shutdown and restart = %q, want done (resumable)", got)
	}
}
