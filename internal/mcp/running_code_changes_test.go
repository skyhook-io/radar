package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func TestGetChangesIncludesRunningCodeChangedForWorkload(t *testing.T) {
	store := initCorrelationStore(t)
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID:             "running-code/dep-api/api/bbbbbbbbbbbb/100",
		Timestamp:      time.Now().Add(-30 * time.Second),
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
		t.Fatalf("append: %v", err)
	}

	result, _, err := handleGetChanges(context.Background(), nil, getChangesInput{
		Namespace: "shop",
		Kind:      "Deployment",
		Name:      "api",
	})
	if err != nil {
		t.Fatalf("handleGetChanges: %v", err)
	}
	raw := extractText(t, result)
	var response getChangesResponseMCP
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		t.Fatalf("decode response: %v (raw=%s)", err, raw)
	}
	if len(response.Changes) != 1 {
		t.Fatalf("changes = %+v, want 1 RunningCodeChanged entry", response.Changes)
	}
	got := response.Changes[0]
	if got.Kind != "Deployment" || got.Name != "api" || got.ChangeCategory != issuesapi.ChangeCategoryRuntimeStatus {
		t.Fatalf("unexpected change classification: %+v", got)
	}
	if got.Summary != "api: acme/api 3f2a1bc → 9e01d7a" {
		t.Fatalf("summary = %q, want %q", got.Summary, "api: acme/api 3f2a1bc → 9e01d7a")
	}
	if len(got.Fields) != 1 || got.Fields[0].Path != "running.api" {
		t.Fatalf("fields = %+v, want running.api", got.Fields)
	}
	if !strings.Contains(raw, "3f2a1bc000000000000000000000000000000000") || !strings.Contains(raw, "9e01d7a000000000000000000000000000000000") {
		t.Fatalf("expected commit SHAs in get_changes JSON output, got %s", raw)
	}
}
