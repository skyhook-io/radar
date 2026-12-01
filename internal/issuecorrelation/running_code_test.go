package issuecorrelation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
)

func liveRunningCodeEvent(id string, at time.Time) timeline.TimelineEvent {
	return timeline.TimelineEvent{
		ID:             id,
		Timestamp:      at,
		Source:         timeline.SourceInformer,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "web",
		UID:            "dep-web",
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        "web: acme/web 3f2a1bc → 9e01d7a",
		Diff: &timeline.DiffInfo{
			Summary: "web: acme/web 3f2a1bc → 9e01d7a",
			Fields: []timeline.FieldChange{{
				Path: "running.web",
				OldValue: []k8s.RunningCodeSide{{
					Image:  "ghcr.io/acme/web:latest",
					Digest: "ghcr.io/acme/web@sha256:" + strings.Repeat("a", 64),
					Repository: &imagesource.Fact{
						Value:  "https://github.com/acme/web",
						Origin: imagesource.OriginOCILabel,
					},
					Revision: &imagesource.Fact{
						Value:  "3f2a1bc000000000000000000000000000000000",
						Origin: imagesource.OriginOCILabel,
					},
				}},
				NewValue: k8s.RunningCodeSide{
					Image:  "ghcr.io/acme/web:latest",
					Digest: "ghcr.io/acme/web@sha256:" + strings.Repeat("b", 64),
					Repository: &imagesource.Fact{
						Value:  "https://github.com/acme/web",
						Origin: imagesource.OriginOCILabel,
					},
					Revision: &imagesource.Fact{
						Value:  "9e01d7a000000000000000000000000000000000",
						Origin: imagesource.OriginOCILabel,
					},
					Transition: string(k8s.RunningCodeTransitionStarted),
				},
			}},
		},
	}
}

func rebuiltRunningCodeEvent(id string, at time.Time, approximate bool) timeline.TimelineEvent {
	msg := "web: v1 → v2 (from ReplicaSet history)"
	if approximate {
		msg = "web: v2 → v1 (from ReplicaSet history, time approximate)"
	}
	return timeline.TimelineEvent{
		ID:             id,
		Timestamp:      at,
		Source:         timeline.SourceHistorical,
		ClusterContext: k8s.ActiveClusterContext(),
		Kind:           "Deployment",
		APIVersion:     "apps/v1",
		Namespace:      "shop",
		Name:           "web",
		UID:            "dep-web",
		EventType:      timeline.EventTypeUpdate,
		Reason:         timeline.ReasonRunningCodeChanged,
		Message:        msg,
		Diff: &timeline.DiffInfo{
			Summary: msg,
			Fields: []timeline.FieldChange{{
				Path:     "running.web",
				OldValue: []k8s.RunningCodeSide{{Image: "ghcr.io/acme/web:v1"}},
				NewValue: k8s.RunningCodeSide{
					Image:           "ghcr.io/acme/web:v2",
					Reconstructed:   true,
					ApproximateTime: approximate,
					Transition:      string(k8s.RunningCodeTransitionStarted),
				},
			}},
		},
	}
}

func TestCorrelate_RunningCodeChanged(t *testing.T) {
	now := time.Now().UTC()
	firstSeen := now.Add(-5 * time.Minute)
	iss := webIssue(firstSeen)

	t.Run("live running-code change is admitted in anchored and significance modes while routine status churn stays out", func(t *testing.T) {
		initCache(t, webDeployment())
		store := initStore(t)

		statusChurn := timeline.TimelineEvent{
			ID:         "status-churn",
			Timestamp:  firstSeen.Add(-1 * time.Minute),
			Kind:       "Deployment",
			APIVersion: "apps/v1",
			Namespace:  "shop",
			Name:       "web",
			EventType:  timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "status.readyReplicas: 1 → 0",
				Fields:  []timeline.FieldChange{{Path: "status.readyReplicas", OldValue: 1, NewValue: 0}},
			},
		}
		appendChange(t, store, statusChurn)
		if err := store.Append(context.Background(), liveRunningCodeEvent("live-code", firstSeen.Add(-2*time.Minute))); err != nil {
			t.Fatalf("append live code: %v", err)
		}

		for _, tc := range []struct {
			name string
			opts Options
		}{
			{name: "anchored", opts: anchoredOptions(iss)},
			{name: "significance", opts: Options{
				Window:    Window{From: now.Add(-time.Hour), To: now, OpenEnded: true},
				Selection: SelectBySignificance,
				MinWindow: 5 * time.Minute,
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res := Correlate(context.Background(), iss, tc.opts, Access{})
				if len(res.Changes) != 1 {
					t.Fatalf("changes = %+v, want only the RunningCodeChanged row", res.Changes)
				}
				if res.Changes[0].Summary != "web: acme/web 3f2a1bc → 9e01d7a" {
					t.Fatalf("summary = %q, want live code change", res.Changes[0].Summary)
				}
				if res.NoChanges {
					t.Fatalf("expected NoChanges=false when live code change is present")
				}
			})
		}
	})

	t.Run("exactly-timed rebuilt running-code change is admitted while approximate-time row stays excluded", func(t *testing.T) {
		initCache(t, webDeployment())
		store := initStore(t)

		if err := store.Append(context.Background(), rebuiltRunningCodeEvent("approx-code", firstSeen.Add(-1*time.Minute), true)); err != nil {
			t.Fatalf("append approximate code: %v", err)
		}

		res := Correlate(context.Background(), iss, anchoredOptions(iss), Access{})
		if len(res.Changes) != 0 {
			t.Fatalf("approximate row should stay excluded, got %+v", res.Changes)
		}

		if err := store.Append(context.Background(), rebuiltRunningCodeEvent("exact-rebuilt", firstSeen.Add(-3*time.Minute), false)); err != nil {
			t.Fatalf("append exact rebuilt code: %v", err)
		}

		res = Correlate(context.Background(), iss, anchoredOptions(iss), Access{})
		if len(res.Changes) != 1 || res.Changes[0].EventID != "exact-rebuilt" {
			t.Fatalf("changes = %+v, want only exact-rebuilt", res.Changes)
		}
	})

	t.Run("user without get pods does not see running-code change", func(t *testing.T) {
		initCache(t, webDeployment())
		store := initStore(t)

		if err := store.Append(context.Background(), liveRunningCodeEvent("live-code", firstSeen.Add(-2*time.Minute))); err != nil {
			t.Fatalf("append live code: %v", err)
		}

		asked := map[string]int{}
		access := Access{
			Viewer: meaningfulchanges.Viewer{
				CanReadPods: func(ns string) bool {
					asked[ns]++
					return false
				},
			},
		}
		res := Correlate(context.Background(), iss, anchoredOptions(iss), access)
		if asked["shop"] == 0 {
			t.Fatalf("expected CanReadPods to be checked for namespace shop")
		}
		if len(res.Changes) != 0 {
			t.Fatalf("user without get pods should not receive RunningCodeChanged, got %+v", res.Changes)
		}
	})
}
