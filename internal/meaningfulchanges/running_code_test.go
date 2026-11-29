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
}
