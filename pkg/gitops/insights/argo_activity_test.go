package insights

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fakeRootEventsResolver struct {
	fakeResolver
	rootEvents  []EventSummary
	truncated   bool
	cap         int
	denied      bool
	pending     bool
	unavailable bool
	gotFilter   RootEventsFilter
}

func (f *fakeRootEventsResolver) RootEvents(_ *unstructured.Unstructured, filter RootEventsFilter) RootEventsResult {
	f.gotFilter = filter
	out := make([]EventSummary, 0, len(f.rootEvents))
	deduped := false
	for _, ev := range f.rootEvents {
		if !deduped && filter.SkipDuplicate != nil && filter.SkipDuplicate(ev) {
			deduped = true
			continue
		}
		out = append(out, ev)
	}
	return RootEventsResult{
		Events:      out,
		Truncated:   f.truncated,
		Cap:         f.cap,
		Denied:      f.denied,
		Pending:     f.pending,
		Unavailable: f.unavailable,
	}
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
			{Type: "Normal", Reason: "ResourceUpdated", Message: "Updated health status: Healthy -> Degraded", LastTimestamp: "2026-11-10T12:30:00+02:00", Count: 3},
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
	if ev.Reason != "ResourceUpdated" || ev.Phase != "Normal" || ev.Message != "Updated health status: Healthy -> Degraded" || ev.Runs != 3 {
		t.Fatalf("unexpected event row: %+v", ev)
	}
	if resolver.gotFilter.SkipNormal == nil {
		t.Fatal("expected SkipNormal predicate to be passed")
	}
	if resolver.gotFilter.SkipNormal("ResourceUpdated") {
		t.Error("ResourceUpdated must NOT be skipped (carries real health/sync status transitions)")
	}
	for _, routine := range []string{"StatusRefreshed", "OperationStarted", "OperationCompleted", "ResourceCreated"} {
		if !resolver.gotFilter.SkipNormal(routine) {
			t.Errorf("expected %q to be skipped", routine)
		}
	}
	if resolver.gotFilter.SkipNormal("created") || resolver.gotFilter.SkipNormal("updated") {
		t.Error("ApplicationSet routine reasons should not be skipped on Application")
	}
}

func TestBuildArgoActivityFiltersApplicationSetRoutineEvents(t *testing.T) {
	appSet := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "ApplicationSet",
		"metadata":   map[string]any{"namespace": "argocd", "name": "fleet"},
		"status":     map[string]any{},
	}}
	resolver := &fakeRootEventsResolver{
		rootEvents: []EventSummary{
			{Type: "Warning", Reason: "ErrorOccurred", Message: "generator error: git repo not found", LastTimestamp: "2026-11-10T12:00:00Z", Count: 2},
		},
	}

	got := Build(appSet, nil, resolver)
	if len(got.History) != 1 || got.History[0].Kind != "event" || got.History[0].Reason != "ErrorOccurred" {
		t.Fatalf("unexpected ApplicationSet history: %+v", got.History)
	}
	if resolver.gotFilter.SkipNormal == nil || !resolver.gotFilter.SkipNormal("created") || !resolver.gotFilter.SkipNormal("updated") || !resolver.gotFilter.SkipNormal("Updated") {
		t.Fatalf("expected ApplicationSet routine created/updated reasons to be skipped")
	}
}

func TestBuildArgoActivityDeduplicatesFailedOperationCompletedEvent(t *testing.T) {
	app := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Failed",
			"startedAt":  "2026-11-10T11:59:00Z",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    "one or more objects failed to apply",
			"syncResult": map[string]any{"revision": "bbb222"},
		},
		"history": []any{
			map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T11:00:00Z"},
		},
	})
	concurrentDup := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Partial sync operation to bbb222 failed: one or more objects failed to apply", LastTimestamp: "2026-11-10T12:00:04Z", Count: 1}
	secondSameWindow := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Partial sync operation to bbb222 failed: one or more objects failed to apply", LastTimestamp: "2026-11-10T11:59:58Z", Count: 1}
	otherRevision := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Partial sync operation to ccc333 failed: one or more objects failed to apply", LastTimestamp: "2026-11-10T11:59:57Z", Count: 1}
	aggregated := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Partial sync operation to bbb222 failed: one or more objects failed to apply", LastTimestamp: "2026-11-10T12:00:02Z", Count: 4}
	distinctRapid := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Sync operation to bbb222 failed: admission webhook denied", LastTimestamp: "2026-11-10T11:59:55Z", Count: 1}
	earlier := EventSummary{Type: "Warning", Reason: "OperationCompleted", Message: "Earlier failed sync", LastTimestamp: "2026-11-10T11:30:00Z", Count: 1}

	resolver := &fakeRootEventsResolver{
		rootEvents: []EventSummary{concurrentDup, secondSameWindow, otherRevision, aggregated, distinctRapid, earlier},
	}

	rows := Build(app, nil, resolver).History
	// Expect: failed op + secondSameWindow (max 1 suppressed) + otherRevision + aggregated (Count=4) + distinctRapid + earlier + history #1 = 7 rows.
	if len(rows) != 7 {
		t.Fatalf("expected 7 rows (at most one matching single-occurrence duplicate dropped), got %d: %+v", len(rows), rows)
	}
	if resolver.gotFilter.SkipDuplicate == nil {
		t.Fatal("expected SkipDuplicate predicate to be passed for pre-cap deduplication")
	}
	if !resolver.gotFilter.SkipDuplicate(concurrentDup) {
		t.Fatal("SkipDuplicate must match single-occurrence concurrent OperationCompleted")
	}
	if resolver.gotFilter.SkipDuplicate(otherRevision) {
		t.Fatal("SkipDuplicate must retain failure for a different revision even with the same error prefix")
	}
	if resolver.gotFilter.SkipDuplicate(aggregated) {
		t.Fatal("SkipDuplicate must retain aggregated multi-occurrence Warning events")
	}
	if resolver.gotFilter.SkipDuplicate(distinctRapid) {
		t.Fatal("SkipDuplicate must retain distinct rapid failure with different message")
	}
	// Empty operation message (even with matching revision) must NOT suppress
	// Warning events — prevents dropping a distinct failure on revision alone.
	revOnlyOp := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Failed",
			"finishedAt": "2026-11-10T12:00:00Z",
			"syncResult": map[string]any{"revision": "bbb222"},
		},
	})
	revOnlyResolver := &fakeRootEventsResolver{rootEvents: []EventSummary{concurrentDup}}
	if revOnlyRows := Build(revOnlyOp, nil, revOnlyResolver).History; len(revOnlyRows) != 2 {
		t.Fatalf("revision-only failed op without message must preserve OperationCompleted event, got %+v", revOnlyRows)
	}

	// Distinct failures sharing the first 64 characters (differing later in the line)
	// must NOT suppress each other.
	longPrefix := "one or more objects failed to apply, reason: admission webhook \"validate.example.com\" denied "
	longOp := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Failed",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    longPrefix + "Deployment/billing-api",
			"syncResult": map[string]any{"revision": "bbb222"},
		},
	})
	otherResourceEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T11:59:59Z",
		Message: "Sync operation to bbb222 failed: " + longPrefix + "Service/billing-svc",
	}
	if longRows := Build(longOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{otherResourceEv}}).History; len(longRows) != 2 {
		t.Fatalf("distinct failure differing past 64 chars must not be suppressed, got %+v", longRows)
	}

	// Argo CD 2.14 manifest-generation failure leaves syncResult.revision empty
	// while operation.sync.revision was requested; must still deduplicate on message.
	argo214Op := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Error",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    "rpc error: code = Unknown desc = manifest generation error",
			"operation":  map[string]any{"sync": map[string]any{"revision": "release-2"}},
		},
	})
	argo214Ev := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T12:00:01Z",
		Message: "Sync operation to  failed: rpc error: code = Unknown desc = manifest generation error",
	}
	if rows214 := Build(argo214Op, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{argo214Ev}}).History; len(rows214) != 1 {
		t.Fatalf("Argo 2.14 manifest-generation failure with empty syncResult.revision should deduplicate, got %+v", rows214)
	}

	// Empty syncResult.revision MUST NOT suppress an earlier event that carries a concrete revision.
	argo214ConcreteRevEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T11:59:59Z",
		Message: "Sync operation to abc123 failed: rpc error: code = Unknown desc = manifest generation error",
	}
	if rowsRevMismatch := Build(argo214Op, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{argo214ConcreteRevEv}}).History; len(rowsRevMismatch) != 2 {
		t.Fatalf("empty syncResult.revision must not suppress an event with concrete revision abc123, got %+v", rowsRevMismatch)
	}

	// Multiline operation errors sharing line 1 but differing on line 2 must NOT suppress each other.
	multilineOp := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Failed",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    "one or more objects failed to apply:\nDeployment/api failed",
			"syncResult": map[string]any{"revision": "bbb222"},
		},
	})
	otherLine2Ev := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T11:59:59Z",
		Message: "Sync operation to bbb222 failed: one or more objects failed to apply:\nService/web failed",
	}
	if rowsMultiline := Build(multilineOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{otherLine2Ev}}).History; len(rowsMultiline) != 2 {
		t.Fatalf("multiline error differing on line 2 must not be suppressed, got %+v", rowsMultiline)
	}

	// Multi-source Argo CD failure prints comma-joined syncResult.revisions on
	// newer versions (3.4.14+/3.5.8+/3.6+) and an empty revision on older versions (2.14–3.5.4).
	multiSourceOp := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Failed",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    "one or more objects failed to apply",
			"syncResult": map[string]any{"revisions": []any{"rev-a", "rev-b"}},
		},
	})
	multiSourceEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T12:00:01Z",
		Message: "Sync operation to rev-a,rev-b failed: one or more objects failed to apply",
	}
	if rowsMulti := Build(multiSourceOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{multiSourceEv}}).History; len(rowsMulti) != 1 {
		t.Fatalf("multi-source failed op with comma-joined revisions should deduplicate, got %+v", rowsMulti)
	}
	multiSourceOlderEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T12:00:01Z",
		Message: "Sync operation to  failed: one or more objects failed to apply",
	}
	if rowsMultiOlder := Build(multiSourceOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{multiSourceOlderEv}}).History; len(rowsMultiOlder) != 1 {
		t.Fatalf("multi-source failed op on Argo <=3.5.4 (empty event revision) should deduplicate, got %+v", rowsMultiOlder)
	}
	multiSourceOtherRevEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T11:59:59Z",
		Message: "Sync operation to rev-x,rev-y failed: one or more objects failed to apply",
	}
	if rowsMultiMismatch := Build(multiSourceOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{multiSourceOtherRevEv}}).History; len(rowsMultiMismatch) != 2 {
		t.Fatalf("multi-source failed op must not suppress an event for different revisions, got %+v", rowsMultiMismatch)
	}

	// Nil syncResult emits "Sync operation failed: <msg>" without "to <rev>".
	noSyncResultOp := argoApp(map[string]any{
		"operationState": map[string]any{
			"phase":      "Error",
			"finishedAt": "2026-11-10T12:00:00Z",
			"message":    "Failed to load application project",
		},
	})
	noSyncResultEv := EventSummary{
		Type: "Warning", Reason: "OperationCompleted", Count: 1, LastTimestamp: "2026-11-10T12:00:01Z",
		Message: "Sync operation failed: Failed to load application project",
	}
	if rowsNilRes := Build(noSyncResultOp, nil, &fakeRootEventsResolver{rootEvents: []EventSummary{noSyncResultEv}}).History; len(rowsNilRes) != 1 {
		t.Fatalf("nil-syncResult failure event should deduplicate, got %+v", rowsNilRes)
	}
	foundAggregated, foundDistinct, foundOtherRev := false, false, false
	for _, r := range rows {
		if r.Kind == "event" && r.Runs == 4 {
			foundAggregated = true
		}
		if r.Kind == "event" && strings.Contains(r.Message, "admission webhook denied") {
			foundDistinct = true
		}
		if r.Kind == "event" && strings.Contains(r.Message, "ccc333") {
			foundOtherRev = true
		}
	}
	if !foundAggregated || !foundDistinct || !foundOtherRev {
		t.Fatalf("expected aggregated, distinct rapid, and other-revision Warning events retained: %+v", rows)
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
				{Type: "Warning", Reason: "OperationCompleted", Message: "secret repo error", LastTimestamp: "2026-11-10T12:00:00Z"},
			},
		},
	}

	rows := Build(app, nil, resolver).History
	if len(rows) != 1 || rows[0].ID != "1" {
		t.Fatalf("legacy Resolver without RootEventsResolver must return recorded history alone, got %+v", rows)
	}
}

func TestBuildArgoActivityPinsRunningAndTerminatingOperationsAboveNewerEvents(t *testing.T) {
	for _, phase := range []string{"Running", "Terminating"} {
		t.Run(phase, func(t *testing.T) {
			app := argoApp(map[string]any{
				"operationState": map[string]any{
					"phase":     phase,
					"startedAt": "2026-11-10T12:00:00Z",
					"message":   "waiting for operation",
				},
				"history": []any{
					map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T12:01:00Z"},
				},
			})
			resolver := &fakeRootEventsResolver{
				rootEvents: []EventSummary{
					{Type: "Normal", Reason: "ResourceUpdated", Message: "Updated health status: Progressing -> Degraded", LastTimestamp: "2026-11-10T12:05:00Z", Count: 1},
				},
			}

			rows := Build(app, nil, resolver).History
			if len(rows) != 3 {
				t.Fatalf("len = %d, want 3: %+v", len(rows), rows)
			}
			if rows[0].Phase != phase || rows[0].Kind != "" || rows[1].Kind != "event" || rows[2].ID != "1" {
				t.Fatalf("%s operation must remain pinned above newer events: %+v", phase, rows)
			}

			// Pinning must also hold with zero events and on a nil/legacy resolver.
			for _, tc := range []struct {
				name string
				r    Resolver
			}{
				{"no-events", &fakeRootEventsResolver{}},
				{"nil-resolver", nil},
			} {
				noEvRows := Build(app, nil, tc.r).History
				if len(noEvRows) != 2 || noEvRows[0].Phase != phase || noEvRows[0].Kind != "" {
					t.Fatalf("%s (%s): operation must pin above newer history timestamp: %+v", phase, tc.name, noEvRows)
				}
			}
		})
	}
}

func TestBuildActivityPropagatesEventsStatusWithoutPageWarnings(t *testing.T) {
	argo := argoApp(map[string]any{
		"history": []any{
			map[string]any{"id": int64(1), "revision": "aaa111", "deployedAt": "2026-11-10T10:00:00Z"},
		},
	})
	argoRes := Build(argo, nil, &fakeRootEventsResolver{denied: true})
	if argoRes.Summary.RootEventsStatus != "denied" || len(argoRes.Warnings) != 0 {
		t.Fatalf("expected RootEventsStatus=denied without page-wide warning on Argo, got status=%q warnings=%+v", argoRes.Summary.RootEventsStatus, argoRes.Warnings)
	}
	argoUnavail := Build(argo, nil, &fakeRootEventsResolver{unavailable: true})
	if argoUnavail.Summary.RootEventsStatus != "unavailable" || argoUnavail.Summary.RootEventsPending || len(argoUnavail.Warnings) != 0 {
		t.Fatalf("expected RootEventsStatus=unavailable without page-wide warning on Argo, got status=%q warnings=%+v pending=%v", argoUnavail.Summary.RootEventsStatus, argoUnavail.Warnings, argoUnavail.Summary.RootEventsPending)
	}
	argoPending := Build(argo, nil, &fakeRootEventsResolver{pending: true})
	if !argoPending.Summary.RootEventsPending || argoPending.Summary.RootEventsStatus != "pending" || len(argoPending.Warnings) != 0 {
		t.Fatalf("expected RootEventsPending + RootEventsStatus=pending without page-wide warning on Argo, got status=%q warnings=%+v pending=%v", argoPending.Summary.RootEventsStatus, argoPending.Warnings, argoPending.Summary.RootEventsPending)
	}
	argoTrunc := Build(argo, nil, &fakeRootEventsResolver{
		rootEvents: []EventSummary{
			{Type: "Warning", Reason: "SyncError", Message: "boom", FirstTimestamp: "2026-11-10T11:00:00Z", LastTimestamp: "2026-11-10T12:00:00Z", Count: 4},
		},
		truncated: true,
		cap:       20,
	})
	if !argoTrunc.Summary.RootEventsTruncated || argoTrunc.Summary.RootEventsCap != 20 {
		t.Fatalf("expected RootEventsTruncated=true cap=20, got %+v", argoTrunc.Summary)
	}
	if argoTrunc.History[0].FirstAt != "2026-11-10T11:00:00Z" {
		t.Fatalf("expected FirstAt propagated to Argo event row, got %+v", argoTrunc.History[0])
	}

	flux := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "apps"},
		"status":     map[string]any{},
	}}
	fluxDenied := Build(flux, nil, &fakeRootEventsResolver{denied: true})
	if fluxDenied.Summary.RootEventsStatus != "denied" || len(fluxDenied.Warnings) != 0 {
		t.Fatalf("expected RootEventsStatus=denied without page-wide warning on Flux, got status=%q warnings=%+v", fluxDenied.Summary.RootEventsStatus, fluxDenied.Warnings)
	}
	fluxUnavail := Build(flux, nil, &fakeRootEventsResolver{unavailable: true})
	if fluxUnavail.Summary.RootEventsStatus != "unavailable" || len(fluxUnavail.Warnings) != 0 {
		t.Fatalf("expected RootEventsStatus=unavailable without page-wide warning on Flux, got status=%q warnings=%+v", fluxUnavail.Summary.RootEventsStatus, fluxUnavail.Warnings)
	}

	fluxWithEvents := Build(flux, nil, &fakeRootEventsResolver{
		rootEvents: []EventSummary{
			{Type: "Warning", Reason: "ReconciliationFailed", Message: "kustomize build failed", FirstTimestamp: "2026-11-10T11:30:00Z", LastTimestamp: "2026-11-10T12:00:00Z", Count: 2},
		},
	})
	if len(fluxWithEvents.History) != 1 || fluxWithEvents.History[0].Kind != "event" || fluxWithEvents.History[0].Reason != "ReconciliationFailed" || fluxWithEvents.History[0].ID != "ReconciliationFailed" || fluxWithEvents.History[0].FirstAt != "2026-11-10T11:30:00Z" {
		t.Fatalf("expected Flux event row with Reason, ID, and FirstAt populated, got %+v", fluxWithEvents.History)
	}
}
