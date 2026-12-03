package issuecorrelation

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/issuesapi"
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
				NewValue: k8s.RunningCodeNewSide{
					RunningCodeSide: k8s.RunningCodeSide{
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
					},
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
				NewValue: k8s.RunningCodeNewSide{
					RunningCodeSide: k8s.RunningCodeSide{Image: "ghcr.io/acme/web:v2"},
					Reconstructed:   true,
					ApproximateTime: approximate,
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

	t.Run("all rebuilt running-code changes stay excluded from correlation evidence", func(t *testing.T) {
		initCache(t, webDeployment())
		store := initStore(t)

		if err := store.Append(context.Background(), rebuiltRunningCodeEvent("approx-code", firstSeen.Add(-1*time.Minute), true)); err != nil {
			t.Fatalf("append approximate code: %v", err)
		}
		if err := store.Append(context.Background(), rebuiltRunningCodeEvent("exact-rebuilt", firstSeen.Add(-3*time.Minute), false)); err != nil {
			t.Fatalf("append exact rebuilt code: %v", err)
		}

		res := Correlate(context.Background(), iss, anchoredOptions(iss), Access{})
		if len(res.Changes) != 0 {
			t.Fatalf("rebuilt rows must stay excluded from correlation, got %+v", res.Changes)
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
		if res.NoChanges {
			t.Fatalf("user without get pods must not receive NoChanges=true: %+v", res)
		}
	})
}

func TestCorrelate_NoChangesWithheldWhenRunningCodeUnreadable(t *testing.T) {
	now := time.Now().UTC()
	firstSeen := now.Add(-5 * time.Minute)

	t.Run("pod-denied viewer gets no NoChanges claim on Deployment regardless of hidden rows; pod-allowed gets it", func(t *testing.T) {
		run := func(withHiddenRow, canPods bool) Result {
			initCache(t, webDeployment())
			store := initStore(t)
			if withHiddenRow {
				if err := store.Append(context.Background(), liveRunningCodeEvent("live-code", firstSeen.Add(-2*time.Minute))); err != nil {
					t.Fatalf("append live code: %v", err)
				}
			}
			iss := webIssue(firstSeen)
			return Correlate(context.Background(), iss, anchoredOptions(iss), Access{
				Viewer: meaningfulchanges.Viewer{
					CanReadPods: func(string) bool { return canPods },
				},
			})
		}

		deniedQuiet := run(false, false)
		deniedHidden := run(true, false)
		if deniedQuiet.NoChanges || deniedHidden.NoChanges {
			t.Fatalf("pod-denied viewer must not get NoChanges: quiet=%+v hidden=%+v", deniedQuiet, deniedHidden)
		}
		if deniedQuiet.Unknown == nil || deniedQuiet.Unknown.Reason != issuesapi.CorrelationUnknownUserForbidden {
			t.Fatalf("pod-denied unknown = %+v, want user_forbidden", deniedQuiet.Unknown)
		}
		if !reflect.DeepEqual(deniedQuiet.Unknown, deniedHidden.Unknown) {
			t.Fatalf("pod-denied answer must not depend on hidden row existence: quiet=%+v hidden=%+v", deniedQuiet.Unknown, deniedHidden.Unknown)
		}

		allowedQuiet := run(false, true)
		if !allowedQuiet.NoChanges || allowedQuiet.Unknown != nil {
			t.Fatalf("pod-allowed viewer with no changes should get NoChanges=true, got %+v", allowedQuiet)
		}
	})

	t.Run("pod-allowed viewer gets NoChanges on Deployment and StatefulSet when only rebuilt rows exist", func(t *testing.T) {
		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop", CreationTimestamp: metav1.NewTime(watchedLongAgo)},
			Spec: appsv1.StatefulSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Image: "postgres:16"}}},
				},
			},
		}
		initCache(t, webDeployment(), sts)
		store := initStore(t)
		if err := store.Append(context.Background(), rebuiltRunningCodeEvent("rebuilt-only", firstSeen.Add(-2*time.Minute), false)); err != nil {
			t.Fatalf("append rebuilt: %v", err)
		}

		access := Access{
			Viewer: meaningfulchanges.Viewer{
				CanReadPods: func(string) bool { return true },
			},
		}

		depIss := webIssue(firstSeen)
		depRes := Correlate(context.Background(), depIss, anchoredOptions(depIss), access)
		if !depRes.NoChanges || depRes.Unknown != nil || len(depRes.Changes) != 0 {
			t.Fatalf("Deployment with only rebuilt rows should get NoChanges=true, got %+v", depRes)
		}

		stsIss := issuesapi.Issue{
			ID: "sts-1", Severity: issuesapi.SeverityCritical, Category: issuesapi.CategoryCrashLoop,
			Kind: "StatefulSet", Group: "apps", Namespace: "shop", Name: "db", FirstSeen: firstSeen,
		}
		stsRes := Correlate(context.Background(), stsIss, anchoredOptions(stsIss), access)
		if !stsRes.NoChanges || stsRes.Unknown != nil {
			t.Fatalf("StatefulSet should still get NoChanges, got %+v", stsRes)
		}
	})

	t.Run("pod-denied viewer still gets NoChanges on non-running-code kinds like Service", func(t *testing.T) {
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "cart", Namespace: "shop", CreationTimestamp: metav1.NewTime(watchedLongAgo)}}
		initCache(t, svc)
		initStore(t)

		svcIss := issuesapi.Issue{
			ID: "svc-1", Severity: issuesapi.SeverityWarning, Category: issuesapi.CategoryServiceNoEndpoints,
			Kind: "Service", Group: "", Namespace: "shop", Name: "cart", FirstSeen: firstSeen,
		}
		res := Correlate(context.Background(), svcIss, anchoredOptions(svcIss), Access{
			Viewer: meaningfulchanges.Viewer{
				CanReadPods: func(string) bool { return false },
			},
		})
		if !res.NoChanges || res.Unknown != nil {
			t.Fatalf("Service without get pods should still get NoChanges, got %+v", res)
		}
	})
}

func TestAdmissionChangeOrder_SkipsRunningCodeRows(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-5 * time.Minute)
	specEditAt := base
	quotaAt := base.Add(15 * time.Second)
	runningCodeAt := base.Add(30 * time.Second)
	firstSeen := base.Add(35 * time.Second)

	quotaMsg := `pods "web-x" is forbidden: exceeded quota: compute, requested: pods=1, used: pods=3, limited: pods=3`

	t.Run("spec edit then quota then running-code row attributes last change to quota and withdraws creation timing", func(t *testing.T) {
		quota := &corev1.ResourceQuota{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "compute",
				Namespace:         "shop",
				CreationTimestamp: metav1.NewTime(quotaAt),
			},
		}
		initCache(t, webDeployment(), quota)
		store := initStore(t)

		appendChange(t, store, timeline.TimelineEvent{
			ID:         "spec-edit",
			Timestamp:  specEditAt,
			Kind:       "Deployment",
			APIVersion: "apps/v1",
			Namespace:  "shop",
			Name:       "web",
			EventType:  timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "spec.replicas: 2 -> 4",
				Fields:  []timeline.FieldChange{{Path: "spec.replicas", OldValue: 2, NewValue: 4}},
			},
		})
		appendChange(t, store, timeline.TimelineEvent{
			ID:         "quota-add",
			Timestamp:  quotaAt,
			Kind:       "ResourceQuota",
			APIVersion: "v1",
			Namespace:  "shop",
			Name:       "compute",
			EventType:  timeline.EventTypeAdd,
		})
		appendChange(t, store, liveRunningCodeEvent("pod-start-code", runningCodeAt))

		iss := issuesapi.Issue{
			ID:               "quota-1",
			Severity:         issuesapi.SeverityCritical,
			Category:         issuesapi.CategoryQuotaExceeded,
			Kind:             "Deployment",
			Group:            "apps",
			Namespace:        "shop",
			Name:             "web",
			Message:          quotaMsg,
			FirstSeen:        firstSeen,
			IssueTiming:      "started_at_resource_creation",
			IssueTimingBasis: "resource_created_at_issue_onset",
		}
		res := Correlate(context.Background(), iss, anchoredOptions(iss), Access{
			Viewer: meaningfulchanges.Viewer{CanReadPods: func(string) bool { return true }},
		})
		if strings.Contains(res.Timing.TimingSummary, "the workload changed last") {
			t.Fatalf("running-code row treated as workload spec update: %q", res.Timing.TimingSummary)
		}
		if !strings.Contains(res.Timing.TimingSummary, "the ResourceQuota changed last.") {
			t.Fatalf("expected ResourceQuota changed last, got %q", res.Timing.TimingSummary)
		}
		if res.Timing.IssueTiming == "started_at_resource_creation" {
			t.Fatalf("expected started_at_resource_creation withdrawn when quota was created after spec edit, got %+v", res.Timing)
		}
	})

	t.Run("running-code row alone under standing policy does not say workload changed last", func(t *testing.T) {
		quota := &corev1.ResourceQuota{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "compute",
				Namespace:         "shop",
				CreationTimestamp: metav1.NewTime(watchedLongAgo),
			},
		}
		initCache(t, webDeployment(), quota)
		store := initStore(t)
		appendChange(t, store, liveRunningCodeEvent("mutable-restart", runningCodeAt))

		iss := issuesapi.Issue{
			ID:        "quota-2",
			Severity:  issuesapi.SeverityCritical,
			Category:  issuesapi.CategoryQuotaExceeded,
			Kind:      "Deployment",
			Group:     "apps",
			Namespace: "shop",
			Name:      "web",
			Message:   quotaMsg,
			FirstSeen: firstSeen,
		}
		res := Correlate(context.Background(), iss, anchoredOptions(iss), Access{
			Viewer: meaningfulchanges.Viewer{CanReadPods: func(string) bool { return true }},
		})
		if strings.Contains(res.Timing.TimingSummary, "the workload changed last") {
			t.Fatalf("running-code row alone must not say workload changed last: %q", res.Timing.TimingSummary)
		}
	})
}
