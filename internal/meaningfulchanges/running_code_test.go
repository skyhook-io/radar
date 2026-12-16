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
				NewValue: k8s.RunningCodeNewSide{
					RunningCodeSide: k8s.RunningCodeSide{
						Digest:     "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64),
						Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
						Revision:   &imagesource.Fact{Value: "9e01d7a000000000000000000000000000000000", Origin: imagesource.OriginOCILabel},
					},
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
			NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:v42"}, Reconstructed: true},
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
	if len(res.Changes) != 1 || res.Changes[0].Summary != "status.readyReplicas: 1 → 2" {
		t.Fatalf("want only the live status churn (rebuilt historical row excluded), got %+v", res.Changes)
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

func TestRecentExcludesAllRebuiltCodeChanges(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()
	row := func(id, oldImage, newImage string, at time.Time, source timeline.EventSource, approximate bool) timeline.TimelineEvent {
		return timeline.TimelineEvent{
			ID:             id,
			Timestamp:      at,
			Source:         source,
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
				NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: newImage}, Reconstructed: true, ApproximateTime: approximate},
			}}},
		}
	}
	for _, e := range []timeline.TimelineEvent{
		row("exact", "ghcr.io/acme/api:v41", "ghcr.io/acme/api:v42", now.Add(-3*time.Hour), timeline.SourceHistorical, false),
		row("approximate", "ghcr.io/acme/api:v42", "ghcr.io/acme/api:v41", now.Add(-time.Hour), timeline.SourceHistorical, true),
		row("informer-reconstructed", "ghcr.io/acme/api:v40", "ghcr.io/acme/api:v41", now.Add(-4*time.Hour), timeline.SourceInformer, false),
	} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	res, err := Recent(context.Background(), Query{Namespaces: []string{"shop"}, Kinds: []string{"Deployment"}, Name: "api", Since: 24 * time.Hour, Limit: 10})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(res.Changes) != 0 {
		t.Fatalf("changes = %+v, want all rebuilt rows excluded", res.Changes)
	}
	forResource, _, err := RecentForResource(context.Background(), "Deployment", "shop", "api", 24*time.Hour, 10, DefaultFieldLimit, Viewer{})
	if err != nil {
		t.Fatalf("RecentForResource: %v", err)
	}
	if len(forResource) != 0 {
		t.Fatalf("resource changes = %+v, want all rebuilt rows excluded", forResource)
	}
}

func TestRecentKeepsLiveCodeChangesAndDropsRebuilt(t *testing.T) {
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
				NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)}},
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
					NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:" + tag}, Reconstructed: true},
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

	allowed, err := Recent(context.Background(), Query{
		Namespaces: []string{"shop"},
		Kinds:      []string{"Deployment"},
		Name:       "api",
		Since:      24 * time.Hour,
		Limit:      10,
		Viewer: Viewer{
			CanReadPods: func(string) bool { return true },
		},
	})
	if err != nil {
		t.Fatalf("Recent (allowed): %v", err)
	}
	if len(allowed.Changes) != 1 || allowed.Changes[0].Summary != "api: live-marker" {
		t.Fatalf("allowed changes = %+v, want only live-marker", allowed.Changes)
	}
}
