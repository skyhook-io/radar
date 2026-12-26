package insights

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fakeRootEventsResolver struct {
	fakeResolver
	rootEvents []EventSummary
	gotSkipped map[string]bool
}

func (f *fakeRootEventsResolver) RootEvents(_ *unstructured.Unstructured, skip map[string]bool) []EventSummary {
	f.gotSkipped = skip
	return f.rootEvents
}

func TestBuildArgoActivityMergesEventsWithoutRollbackID(t *testing.T) {
	app := argoApp(map[string]any{
		"history": []any{
			map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T10:00:00Z"},
			map[string]any{"id": int64(2), "revision": "bbb222", "deployedAt": "2026-11-10T11:00:00Z"},
		},
	})
	resolver := &fakeRootEventsResolver{
		rootEvents: []EventSummary{
			{Type: "Warning", Reason: "FailedToLoadSource", Message: "repo timeout", LastTimestamp: "2026-11-10T12:30:00+02:00", Count: 3},
		},
	}

	rows := Build(app, nil, resolver).History
	if len(rows) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(rows), rows)
	}
	// 12:30+02:00 is 10:30Z, which sorts between 11:00Z and 10:00Z.
	if rows[0].ID != "2" || rows[1].Kind != "event" || rows[2].ID != "1" {
		t.Fatalf("unexpected order: %+v", rows)
	}
	ev := rows[1]
	if ev.ID != "" {
		t.Fatalf("Argo event row must leave ID empty (older UI rollback guard), got %q", ev.ID)
	}
	if ev.Reason != "FailedToLoadSource" || ev.Phase != "Warning" || ev.Message != "repo timeout" || ev.Runs != 3 {
		t.Fatalf("unexpected event row: %+v", ev)
	}
	for _, routine := range []string{"ResourceUpdated", "StatusRefreshed", "OperationStarted", "OperationCompleted", "ResourceCreated"} {
		if !resolver.gotSkipped[routine] {
			t.Errorf("expected %q in skipNormalReasons", routine)
		}
	}
}

func TestBuildArgoActivitySkipsEventsOnLegacyResolverWithoutRootEvents(t *testing.T) {
	app := argoApp(map[string]any{
		"history": []any{
			map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T10:00:00Z"},
		},
	})
	resolver := &fakeResolver{
		events: map[string][]EventSummary{
			"billing": {
				{Type: "Warning", Reason: "FailedToLoadSource", Message: "secret repo error", LastTimestamp: "2026-11-10T12:00:00Z"},
			},
		},
	}

	rows := Build(app, nil, resolver).History
	if len(rows) != 1 || rows[0].ID != "1" {
		t.Fatalf("legacy Resolver without RootEventsResolver must return recorded history alone, got %+v", rows)
	}
}

func TestBuildArgoActivityPinsRunningOperationAboveNewerEvents(t *testing.T) {
	app := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":     "Running",
			"startedAt": "2026-11-10T12:00:00Z",
			"message":   "waiting for healthy state",
		},
		"history": []any{
			map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T11:00:00Z"},
		},
	})
	resolver := &fakeRootEventsResolver{
		rootEvents: []EventSummary{
			{Type: "Warning", Reason: "SyncError", Message: "transient error", LastTimestamp: "2026-11-10T12:05:00Z", Count: 1},
		},
	}

	rows := Build(app, nil, resolver).History
	if len(rows) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(rows), rows)
	}
	if rows[0].Phase != "Running" || rows[0].Kind != "" || rows[1].Kind != "event" || rows[2].ID != "1" {
		t.Fatalf("Running operation must remain pinned above newer events: %+v", rows)
	}
}
