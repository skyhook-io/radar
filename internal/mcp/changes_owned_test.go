package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/timeline"
)

func TestGetChangesOwnedEditsNeedExplicitScopeAndReadAccess(t *testing.T) {
	store := initCorrelationStore(t)
	appendInformerEvent(t, store, timeline.TimelineEvent{
		ID: "edit", Timestamp: time.Now(), Kind: "Service", APIVersion: "v1", Namespace: "shop", Name: "web",
		EventType: timeline.EventTypeUpdate, Owner: &timeline.OwnerInfo{Kind: "RayService", Name: "parent"},
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: "spec.selector", OldValue: "blue", NewValue: "green"}}},
	})
	ctx := withTestUserPerms(t, "service-reader", nil, []string{"shop"})
	getPermCache().Get("service-reader", nil).SetCanI("list", "", "services", "shop", true)
	exact := getChangesInput{Namespace: "shop", Kind: "services", Name: "web"}
	result, raw := getChangesForTest(t, ctx, exact)
	if len(result.Changes) != 1 || !strings.Contains(raw, "green") || strings.Contains(raw, "parent") {
		t.Fatalf("expected the Service edit without owner metadata, got %s", raw)
	}
	for _, input := range []getChangesInput{
		{Kind: "Service", Name: "web"},
		{Namespace: "shop", Kind: "Service"},
		{Namespace: "shop", Name: "web"},
		{Namespace: "shop"},
		{},
	} {
		if got, _ := getChangesForTest(t, ctx, input); len(got.Changes) != 0 {
			t.Errorf("input %+v returned %+v", input, got.Changes)
		}
	}
	denied := withTestUserPerms(t, "no-services", nil, []string{"shop"})
	getPermCache().Get("no-services", nil).SetCanI("list", "", "services", "shop", false)
	if got, raw := getChangesForTest(t, denied, exact); len(got.Changes) != 0 || strings.Contains(raw, "green") {
		t.Fatalf("unreadable edit in %s", raw)
	}
}

func TestGetChangesOwnedStatusBurstStillReportsFetchBound(t *testing.T) {
	store := initCorrelationStore(t)
	event := timeline.TimelineEvent{
		ID: "edit", Timestamp: time.Now().Add(-30 * time.Minute), Kind: "HorizontalPodAutoscaler", APIVersion: "autoscaling/v2",
		Namespace: "shop", Name: "api", EventType: timeline.EventTypeUpdate, Owner: &timeline.OwnerInfo{Kind: "ScaledObject", Name: "api"},
		Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: "spec.maxReplicas"}}},
	}
	appendInformerEvent(t, store, event)
	input := getChangesInput{Namespace: event.Namespace, Kind: event.Kind, Name: event.Name}
	if got, _ := getChangesForTest(t, t.Context(), input); len(got.Changes) != 1 {
		t.Fatalf("missing HPA edit: %+v", got)
	}
	event.ID, event.Timestamp = "second-edit", time.Now().Add(-20*time.Minute)
	appendInformerEvent(t, store, event)
	input.Limit = 1
	if got, _ := getChangesForTest(t, t.Context(), input); len(got.Changes) != 1 || !strings.Contains(got.NarrowHint, "Raise limit") {
		t.Fatalf("expected one change and a limit hint, got %+v", got)
	}
	event.Diff = &timeline.DiffInfo{Fields: []timeline.FieldChange{{Path: "status.currentReplicas"}}}
	for i := range 4*meaningfulchanges.NamedFetchBound + 1 {
		event.ID, event.Timestamp = fmt.Sprint(i), time.Now()
		appendInformerEvent(t, store, event)
	}
	got, _ := getChangesForTest(t, t.Context(), input)
	if len(got.Changes) != 0 || !strings.Contains(got.NarrowHint, meaningfulchanges.FetchSaturatedGuidance) || strings.Contains(got.NarrowHint, "Narrow with namespace") {
		t.Fatalf("want saturation without status rows or redundant scope advice: %+v", got)
	}
}
