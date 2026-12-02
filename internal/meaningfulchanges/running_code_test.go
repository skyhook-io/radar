package meaningfulchanges

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestRecentClassifiesRunningCodeChangedAsRuntimeChange(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()

	// Routine status churn newer than the RunningCodeChanged row should still rank below it.
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID:             "status-churn",
		Timestamp:      now,
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "api",
		UID:            "dep-api",
		EventType:      timeline.EventTypeUpdate,
		Diff: &timeline.DiffInfo{
			Summary: "status.readyReplicas: 1 → 2",
			Fields:  []timeline.FieldChange{{Path: "status.readyReplicas", OldValue: 1, NewValue: 2}},
		},
	}); err != nil {
		t.Fatalf("append status churn: %v", err)
	}

	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID:             "running-code/dep-api/api/bbbbbbbbbbbb/100",
		Timestamp:      now.Add(-10 * time.Second),
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "api",
		UID:            "dep-api",
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        "api: acme/api 3f2a1bc → 9e01d7a",
		Diff: &timeline.DiffInfo{
			Summary: "api: acme/api 3f2a1bc → 9e01d7a",
			Fields: []timeline.FieldChange{{
				Path: "running.api",
				OldValue: []k8s.RunningCodeSide{{
					Digest:     "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64),
					Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
					Revision:   &imagesource.Fact{Value: "3f2a1bc000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
				}},
				NewValue: k8s.RunningCodeSide{
					Digest:     "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64),
					Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
					Revision:   &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
					Transition: string(k8s.RunningCodeTransitionStarted),
				},
			}},
		},
	}); err != nil {
		t.Fatalf("append running code event: %v", err)
	}

	res, err := Recent(context.Background(), Query{
		Namespaces: []string{"shop"},
		Kinds:      []string{"Deployment"},
		Name:       "api",
		Since:      time.Hour,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(res.Changes) != 2 {
		t.Fatalf("expected 2 changes, got %d: %+v", len(res.Changes), res.Changes)
	}
	first := res.Changes[0]
	if first.ChangeCategory != issuesapi.ChangeCategoryRuntimeStatus || first.RankReason != runningCodeRankReason {
		t.Fatalf("expected RunningCodeChanged ranked first as runtime_status, got %+v", first)
	}
	if first.Summary != "api: acme/api 3f2a1bc → 9e01d7a" || len(first.Fields) != 1 || first.Fields[0].Path != "running.api" {
		t.Fatalf("unexpected running-code change payload: %+v", first)
	}

	// A viewer who can't get the namespace's Pods gets every change but this
	// one: it holds what the Pods run.
	asked := map[string]int{}
	gated, err := Recent(context.Background(), Query{
		Namespaces: []string{"shop"},
		Kinds:      []string{"Deployment"},
		Name:       "api",
		Since:      time.Hour,
		Limit:      10,
		Viewer: Viewer{CanReadPods: func(namespace string) bool {
			asked[namespace]++
			return false
		}},
	})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if asked["shop"] != 1 {
		t.Fatalf("pod checks = %v, want one for shop", asked)
	}
	if len(gated.Changes) != 1 || gated.Changes[0].Summary == first.Summary {
		t.Fatalf("changes without get pods = %+v, want only the status change", gated.Changes)
	}
}

func TestRecentIncludesRebuiltCodeChangesButNoOtherHistoricalRows(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()
	base := timeline.TimelineEvent{
		Source:         timeline.SourceHistorical,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "api",
		UID:            "dep-api",
		EventType:      timeline.EventTypeUpdate,
	}
	rebuilt := base
	rebuilt.ID = "running-code/replicaset/dep-api/api/rs-42"
	rebuilt.Timestamp = now.Add(-2 * time.Hour)
	rebuilt.Reason = timeline.ReasonRunningCodeChanged
	rebuilt.Message = "api: v41 → v42 (from ReplicaSet history)"
	rebuilt.Diff = &timeline.DiffInfo{
		Summary: rebuilt.Message,
		Fields: []timeline.FieldChange{{
			Path:     "running.api",
			OldValue: []k8s.RunningCodeSide{{Image: "ghcr.io/acme/api:v41"}},
			NewValue: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:v42", Reconstructed: true, Transition: string(k8s.RunningCodeTransitionStarted)},
		}},
	}
	churn := base
	churn.ID = "status-churn"
	churn.Source = timeline.SourceInformer
	churn.Timestamp = now
	churn.Diff = &timeline.DiffInfo{Summary: "status.readyReplicas: 1 → 2", Fields: []timeline.FieldChange{{Path: "status.readyReplicas", OldValue: 1, NewValue: 2}}}
	if err := store.Append(context.Background(), churn); err != nil {
		t.Fatalf("append churn: %v", err)
	}
	other := base
	other.ID = "historical-other"
	other.Timestamp = now.Add(-time.Hour)
	other.Diff = &timeline.DiffInfo{Summary: "spec changed", Fields: []timeline.FieldChange{{Path: "spec.replicas", OldValue: 1, NewValue: 2}}}
	for _, e := range []timeline.TimelineEvent{rebuilt, other} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	res, err := Recent(context.Background(), Query{Namespaces: []string{"shop"}, Kinds: []string{"Deployment"}, Name: "api", Since: 24 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(res.Changes) != 2 {
		t.Fatalf("want the rebuilt code change and the status churn, got %+v", res.Changes)
	}
	got := res.Changes[0] // ranked above newer status churn, like a live code change
	if got.Source != "replicaset_history" || got.RankReason != rebuiltCodeRankReason || got.Summary != "api: v41 → v42 (from ReplicaSet history)" {
		t.Fatalf("rebuilt change = %+v", got)
	}

	// A query for another kind doesn't read rebuilt Deployment rows.
	cm, err := Recent(context.Background(), Query{Namespaces: []string{"shop"}, Kinds: []string{"ConfigMap"}, Since: 24 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("Recent ConfigMap: %v", err)
	}
	if len(cm.Changes) != 0 {
		t.Fatalf("ConfigMap query returned %+v", cm.Changes)
	}
}

func TestRecentLeavesOutRebuiltChangesWithApproximateTime(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()
	row := func(id, oldImage, newImage string, at time.Time, approximate bool) timeline.TimelineEvent {
		return timeline.TimelineEvent{
			ID:             id,
			Timestamp:      at,
			Source:         timeline.SourceHistorical,
			ClusterContext: k8s.ActiveClusterContext(),
			Kind:           "Deployment",
			APIVersion:     "apps/v1",
			Namespace:      "shop",
			Name:           "api",
			UID:            "dep-api",
			EventType:      timeline.EventTypeUpdate,
			Reason:         timeline.ReasonRunningCodeChanged,
			Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
				Path:     "running.api",
				OldValue: []k8s.RunningCodeSide{{Image: oldImage}},
				NewValue: k8s.RunningCodeSide{Image: newImage, Reconstructed: true, ApproximateTime: approximate},
			}}},
		}
	}
	for _, e := range []timeline.TimelineEvent{
		row("exact", "ghcr.io/acme/api:v41", "ghcr.io/acme/api:v42", now.Add(-3*time.Hour), false),
		// The newest by row time, but only a lower bound.
		row("approximate", "ghcr.io/acme/api:v42", "ghcr.io/acme/api:v41", now.Add(-time.Hour), true),
	} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	res, err := Recent(context.Background(), Query{Namespaces: []string{"shop"}, Kinds: []string{"Deployment"}, Name: "api", Since: 24 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(res.Changes) != 1 || res.Changes[0].Timestamp != now.Add(-3*time.Hour).Format(time.RFC3339) {
		t.Fatalf("changes = %+v, want only the exactly timed v41 → v42", res.Changes)
	}
	forResource, _, err := RecentForResource(context.Background(), "Deployment", "shop", "api", 24*time.Hour, 10, DefaultFieldLimit, Viewer{})
	if err != nil {
		t.Fatalf("RecentForResource: %v", err)
	}
	if len(forResource) != 1 || forResource[0].Timestamp != now.Add(-3*time.Hour).Format(time.RFC3339) {
		t.Fatalf("resource changes = %+v, want only the exactly timed one", forResource)
	}
}

func TestRecentRebuiltCodeChangesRequireGetReplicaSets(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()

	live := timeline.TimelineEvent{
		ID:             "live-row",
		Timestamp:      now.Add(-5 * time.Minute),
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "api",
		UID:            "dep-api",
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        "api: live-marker",
		Diff: &timeline.DiffInfo{
			Summary: "api: live-marker",
			Fields: []timeline.FieldChange{{
				Path:     "running.api",
				OldValue: []k8s.RunningCodeSide{{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64)}},
				NewValue: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64), Transition: string(k8s.RunningCodeTransitionStarted)},
			}},
		},
	}
	rebuiltRow := func(id string, at time.Time, tag string) timeline.TimelineEvent {
		return timeline.TimelineEvent{
			ID:             id,
			Timestamp:      at,
			Source:         timeline.SourceHistorical,
			ClusterContext: k8s.ActiveClusterContext(),
			Kind:           "Deployment",
			APIVersion:     "apps/v1",
			Namespace:      "shop",
			Name:           "api",
			UID:            "dep-api",
			EventType:      timeline.EventTypeUpdate,
			Reason:         timeline.ReasonRunningCodeChanged,
			Message:        "api: " + tag + " (from ReplicaSet history)",
			Diff: &timeline.DiffInfo{
				Summary: "api: " + tag + " (from ReplicaSet history)",
				Fields: []timeline.FieldChange{{
					Path:     "running.api",
					OldValue: []k8s.RunningCodeSide{{Image: "ghcr.io/acme/api:prev"}},
					NewValue: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:" + tag, Reconstructed: true, Transition: string(k8s.RunningCodeTransitionStarted)},
				}},
			},
		}
	}
	for _, e := range []timeline.TimelineEvent{
		live,
		rebuiltRow("rebuilt-1", now.Add(-2*time.Hour), "v41"),
		rebuiltRow("rebuilt-2", now.Add(-time.Hour), "v42"),
	} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	rsChecks := map[string]int{}
	denied, err := Recent(context.Background(), Query{
		Namespaces: []string{"shop"},
		Kinds:      []string{"Deployment"},
		Name:       "api",
		Since:      24 * time.Hour,
		Limit:      10,
		Viewer: Viewer{
			CanReadPods: func(string) bool { return true },
			CanReadReplicaSets: func(ns string) bool {
				rsChecks[ns]++
				return false
			},
		},
	})
	if err != nil {
		t.Fatalf("Recent (denied): %v", err)
	}
	if rsChecks["shop"] != 1 {
		t.Fatalf("ReplicaSet checks = %v, want 1 cached check for shop", rsChecks)
	}
	if len(denied.Changes) != 1 || denied.Changes[0].Summary != "api: live-marker" {
		t.Fatalf("denied changes = %+v, want only live-marker", denied.Changes)
	}

	allowed, err := Recent(context.Background(), Query{
		Namespaces: []string{"shop"},
		Kinds:      []string{"Deployment"},
		Name:       "api",
		Since:      24 * time.Hour,
		Limit:      10,
		Viewer: Viewer{
			CanReadPods:        func(string) bool { return true },
			CanReadReplicaSets: func(string) bool { return true },
		},
	})
	if err != nil {
		t.Fatalf("Recent (allowed): %v", err)
	}
	if len(allowed.Changes) != 3 {
		t.Fatalf("allowed changes = %d (%+v), want 3", len(allowed.Changes), allowed.Changes)
	}
}

func TestRebuiltCodeChangesHonoursGroupsAPIVersionAndSplitAt(t *testing.T) {
	now := time.Now().UTC()

	makeRebuilt := func(id, apiVersion string, at time.Time, tag string) timeline.TimelineEvent {
		return timeline.TimelineEvent{
			ID:             id,
			Timestamp:      at,
			Source:         timeline.SourceHistorical,
			ClusterContext: k8s.ActiveClusterContext(),
			Kind:           "Deployment",
			APIVersion:     apiVersion,
			Namespace:      "shop",
			Name:           "api",
			UID:            "dep-api",
			EventType:      timeline.EventTypeUpdate,
			Reason:         timeline.ReasonRunningCodeChanged,
			Message:        "api: " + tag + " (from ReplicaSet history)",
			Diff: &timeline.DiffInfo{
				Summary: "api: " + tag + " (from ReplicaSet history)",
				Fields: []timeline.FieldChange{{
					Path:     "running.api",
					OldValue: []k8s.RunningCodeSide{{Image: "ghcr.io/acme/api:prev"}},
					NewValue: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:" + tag, Reconstructed: true, Transition: string(k8s.RunningCodeTransitionStarted)},
				}},
			},
		}
	}

	t.Run("Groups filter excludes apps and APIVersion must be apps", func(t *testing.T) {
		timeline.ResetStore()
		t.Cleanup(timeline.ResetStore)
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
			t.Fatalf("InitStore: %v", err)
		}
		store := timeline.GetStore()
		for _, e := range []timeline.TimelineEvent{
			makeRebuilt("apps-v1", "apps/v1", now.Add(-10*time.Minute), "v-apps"),
			makeRebuilt("other-group", "example.com/v1", now.Add(-9*time.Minute), "v-other"),
			makeRebuilt("no-apiversion", "", now.Add(-8*time.Minute), "v-empty"),
		} {
			if err := store.Append(context.Background(), e); err != nil {
				t.Fatalf("append %s: %v", e.ID, err)
			}
		}

		// Excluding apps returns no rebuilt rows at all.
		for _, groups := range [][]string{{"example.com"}, {""}} {
			res, err := Recent(context.Background(), Query{
				Namespaces: []string{"shop"},
				Kinds:      []string{"Deployment"},
				Groups:     groups,
				Name:       "api",
				Since:      time.Hour,
				Limit:      10,
				EventIDs:   true,
			})
			if err != nil {
				t.Fatalf("Recent(Groups=%v): %v", groups, err)
			}
			if len(res.Changes) != 0 {
				t.Fatalf("Groups=%v returned rebuilt rows %+v, want none", groups, res.Changes)
			}
		}

		// Including apps (or leaving Groups empty) returns ONLY the apps/v1 row,
		// never the other-group or missing-APIVersion rows.
		for _, groups := range [][]string{nil, {"apps"}, {"", "apps"}} {
			res, err := Recent(context.Background(), Query{
				Namespaces: []string{"shop"},
				Kinds:      []string{"Deployment"},
				Groups:     groups,
				Name:       "api",
				Since:      time.Hour,
				Limit:      10,
				EventIDs:   true,
			})
			if err != nil {
				t.Fatalf("Recent(Groups=%v): %v", groups, err)
			}
			if len(res.Changes) != 1 || res.Changes[0].EventID != "apps-v1" {
				t.Fatalf("Groups=%v changes = %+v, want only [apps-v1]", groups, res.Changes)
			}
		}
	})

	t.Run("SplitAt preserves rebuilt rows before the anchor despite many later rebuilt rows", func(t *testing.T) {
		timeline.ResetStore()
		t.Cleanup(timeline.ResetStore)
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 2 * NamedFetchBound}); err != nil {
			t.Fatalf("InitStore: %v", err)
		}
		store := timeline.GetStore()
		splitAt := now.Add(-30 * time.Minute)
		// One rebuilt row before SplitAt, plus more than NamedFetchBound newer
		// rebuilt rows after SplitAt. Without SplitAt, a single Limit=NamedFetchBound
		// query drops the pre-anchor row.
		if err := store.Append(context.Background(), makeRebuilt("before-anchor", "apps/v1", splitAt.Add(-5*time.Minute), "v-before")); err != nil {
			t.Fatalf("append before-anchor: %v", err)
		}
		for i := range NamedFetchBound + 5 {
			at := splitAt.Add(time.Duration(i+1) * time.Second)
			if err := store.Append(context.Background(), makeRebuilt("after-"+time.Duration(i+1).String(), "apps/v1", at, "v-after")); err != nil {
				t.Fatalf("append after %d: %v", i, err)
			}
		}

		res, err := Recent(context.Background(), Query{
			Namespaces: []string{"shop"},
			Kinds:      []string{"Deployment"},
			Name:       "api",
			From:       now.Add(-time.Hour),
			To:         now,
			SplitAt:    splitAt,
			EventIDs:   true,
			Select: func(changes []issuesapi.RecentChange) ([]issuesapi.RecentChange, bool) {
				return changes, false
			},
		})
		if err != nil {
			t.Fatalf("Recent with SplitAt: %v", err)
		}
		foundBefore := false
		for _, c := range res.Changes {
			if c.EventID == "before-anchor" {
				foundBefore = true
				break
			}
		}
		if !foundBefore {
			t.Fatalf("SplitAt query dropped pre-anchor rebuilt row (got %d rows)", len(res.Changes))
		}
	})
}
