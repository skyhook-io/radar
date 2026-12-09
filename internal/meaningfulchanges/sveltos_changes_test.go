package meaningfulchanges

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func toTimelineDiff(d *k8s.DiffInfo) *timeline.DiffInfo {
	if d == nil {
		return nil
	}
	fields := make([]timeline.FieldChange, len(d.Fields))
	for i, f := range d.Fields {
		fields[i] = timeline.FieldChange{Path: f.Path, OldValue: f.OldValue, NewValue: f.NewValue}
	}
	return &timeline.DiffInfo{Fields: fields, Summary: d.Summary}
}

func TestSveltosTrackedKindsAndGroupGuard(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		group string
		want  bool
	}{
		{"ClusterProfile", sveltos.ConfigGroup, true},
		{"Profile", sveltos.ConfigGroup, true},
		{"ClusterSummary", sveltos.ConfigGroup, true},
		{"ClusterReport", sveltos.ConfigGroup, true},
		{"SveltosCluster", sveltos.ClusterGroup, true},
		{"ClusterReport", "openreports.io", false},
		{"Profile", "other.example.io", false},
		{"SveltosCluster", "other.example.io", false},
	} {
		if got := TrackedKindForGroup(tc.kind, tc.group); got != tc.want {
			t.Errorf("TrackedKindForGroup(%q, %q) = %v, want %v", tc.kind, tc.group, got, tc.want)
		}
	}
}

func TestSveltosChangesVisibleInRecentFeed(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	store := timeline.GetStore()
	now := time.Now().UTC()
	clusterCtx := k8s.ActiveClusterContext()

	appendDiff := func(id string, at time.Time, oldU, newU *unstructured.Unstructured) {
		t.Helper()
		d := k8s.ComputeDiff(newU.GetKind(), oldU, newU)
		if d == nil {
			t.Fatalf("%s: expected non-nil ComputeDiff", id)
		}
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID:             id,
			Timestamp:      at,
			Source:         timeline.SourceInformer,
			APIVersion:     newU.GetAPIVersion(),
			Kind:           newU.GetKind(),
			Namespace:      newU.GetNamespace(),
			Name:           newU.GetName(),
			EventType:      timeline.EventTypeUpdate,
			ClusterContext: clusterCtx,
			Diff:           toTimelineDiff(d),
		}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}

	// 1. ClusterProfile pause annotation + rollout halt.
	profBase := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "edge"},
		"spec":       map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		},
	}}
	profPaused := profBase.DeepCopy()
	profPaused.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	appendDiff("prof-pause", now.Add(-6*time.Minute), profBase, profPaused)

	profHalted := profBase.DeepCopy()
	_ = unstructured.SetNestedSlice(profHalted.Object, []any{
		map[string]any{
			"clusterRef":     map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			"failureMessage": "cannot reconcile ClusterSummary",
		},
	}, "status", "failedClusters")
	appendDiff("prof-halt", now.Add(-5*time.Minute), profBase, profHalted)

	profDeleting := profBase.DeepCopy()
	_ = unstructured.SetNestedField(profDeleting.Object, now.Format(time.RFC3339), "metadata", "deletionTimestamp")
	appendDiff("prof-del", now.Add(-4*time.Minute), profBase, profDeleting)

	// 2. ClusterSummary delivery failure, recovery, and drift.
	sumHealthy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "edge-sveltos-spoke-a", "namespace": "fleet"},
		"spec":       map[string]any{"clusterProfileSpec": map[string]any{"syncMode": "ContinuousWithDriftDetection"}},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Provisioned"},
			},
		},
	}}
	sumFailed := sumHealthy.DeepCopy()
	sumFailed.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "forbidden"},
	}
	appendDiff("sum-fail", now.Add(-3*time.Minute), sumHealthy, sumFailed)
	appendDiff("sum-recover", now.Add(-2*time.Minute), sumFailed, sumHealthy)

	sumDrifted := sumHealthy.DeepCopy()
	sumDrifted.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{
			"featureID": "Resources",
			"status":    "Provisioned",
			"driftHistory": map[string]any{
				"lastDetectedTime": now.Add(-time.Minute).Format(time.RFC3339),
				"resources":        []any{map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg", "detectedTime": now.Add(-time.Minute).Format(time.RFC3339)}},
			},
		},
	}
	appendDiff("sum-drift", now.Add(-time.Minute), sumHealthy, sumDrifted)

	// 3. SveltosCluster disconnect and label change.
	scBase := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "prod"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	scDown := scBase.DeepCopy()
	_ = unstructured.SetNestedField(scDown.Object, false, "status", "ready")
	_ = unstructured.SetNestedField(scDown.Object, "Down", "status", "connectionStatus")
	appendDiff("sc-down", now.Add(-30*time.Second), scBase, scDown)

	scRelabeled := scBase.DeepCopy()
	scRelabeled.SetLabels(map[string]string{"env": "canary"})
	appendDiff("sc-label", now.Add(-20*time.Second), scBase, scRelabeled)

	// Unfiltered Recent must return all Sveltos events (matching Argo/Flux default feed visibility).
	res, err := Recent(context.Background(), Query{Since: time.Hour, Limit: 20, FieldLimit: 10, EventIDs: true})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	byID := map[string]issuesapi.RecentChange{}
	for _, ch := range res.Changes {
		byID[ch.EventID] = ch
	}
	wantCategory := map[string]issuesapi.ChangeCategory{
		"prof-pause":  issuesapi.ChangeCategorySpecConfig,
		"prof-halt":   issuesapi.ChangeCategoryRuntimeStatus,
		"prof-del":    issuesapi.ChangeCategoryLifecycle,
		"sum-fail":    issuesapi.ChangeCategoryRuntimeStatus,
		"sum-recover": issuesapi.ChangeCategoryRuntimeStatus,
		"sum-drift":   issuesapi.ChangeCategoryRuntimeStatus,
		"sc-down":     issuesapi.ChangeCategoryRuntimeStatus,
		"sc-label":    issuesapi.ChangeCategorySpecConfig,
	}
	for id, want := range wantCategory {
		got, ok := byID[id]
		if !ok {
			t.Errorf("unfiltered Recent omitted %s; got %+v", id, res.Changes)
			continue
		}
		if got.ChangeCategory != want {
			t.Errorf("%s category = %q, want %q (summary=%q)", id, got.ChangeCategory, want, got.Summary)
		}
	}

	// Explicit get_changes(kind=ClusterProfile) preserves pause/resume and deletion-started.
	profRes, err := Recent(context.Background(), Query{Kinds: []string{"ClusterProfile"}, Since: time.Hour, Limit: 10, FieldLimit: 10, EventIDs: true})
	if err != nil {
		t.Fatalf("Recent(ClusterProfile): %v", err)
	}
	if len(profRes.Changes) != 3 {
		t.Fatalf("explicit ClusterProfile query returned %d rows, want 3 (pause, halt, deletion): %+v", len(profRes.Changes), profRes.Changes)
	}
}

func TestSveltosReportSummaryRebuiltAfterMessageStrippingNoStaleMore(t *testing.T) {
	oldReports := []any{
		map[string]any{"action": "Create", "message": "v1", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg-00"}},
	}
	newReports := []any{
		map[string]any{"action": "Update", "message": "v1", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg-00"}},
	}
	for i := 1; i <= 7; i++ {
		name := fmt.Sprintf("cfg-%02d", i)
		oldReports = append(oldReports, map[string]any{"action": "Update", "message": "old-secret-diff", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": name}})
		newReports = append(newReports, map[string]any{"action": "Update", "message": "new-secret-diff", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": name}})
	}
	oldRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"name": "app--sveltos--spoke-a", "namespace": "fleet"},
		"status":     map[string]any{"resourceReports": oldReports},
	}}
	newRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"name": "app--sveltos--spoke-a", "namespace": "fleet"},
		"status":     map[string]any{"resourceReports": newReports},
	}}
	diff := k8s.ComputeDiff("ClusterReport", oldRep, newRep)
	if diff == nil || !strings.Contains(diff.Summary, "+2 more") {
		t.Fatalf("expected raw diff summary to exceed 6-item cap with +2 more, got %+v", diff)
	}
	ev := timeline.TimelineEvent{
		ID:         "mixed-report",
		APIVersion: sveltos.ConfigGroup + "/v1beta1",
		Kind:       "ClusterReport",
		Namespace:  "fleet",
		Name:       "app--sveltos--spoke-a",
		EventType:  timeline.EventTypeUpdate,
		Diff:       toTimelineDiff(diff),
	}
	filtered, ok := FilterSveltosReportEventForViewer(ev, func(string) bool { return false })
	if !ok || filtered.Diff == nil {
		t.Fatalf("expected mixed report update to remain visible, got ok=%v diff=%+v", ok, filtered.Diff)
	}
	if strings.Contains(filtered.Diff.Summary, "+2 more") || strings.Contains(filtered.Diff.Summary, "details changed") {
		t.Fatalf("filtered summary leaked hidden message count or text: %q", filtered.Diff.Summary)
	}
	if filtered.Diff.Summary != "ConfigMap apps/cfg-00: Create → Update" {
		t.Fatalf("filtered summary = %q, want %q", filtered.Diff.Summary, "ConfigMap apps/cfg-00: Create → Update")
	}
}

func TestSveltosHiddenReportBurstDoesNotSetFetchSaturated(t *testing.T) {
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 4000}); err != nil {
		t.Fatalf("init store: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	store := timeline.GetStore()
	now := time.Now().UTC()
	clusterCtx := k8s.ActiveClusterContext()

	// Record 2 visible Deployment spec updates, then > FetchBound withheld message-only ClusterReport updates.
	for i := 0; i < 2; i++ {
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID:             fmt.Sprintf("dep-%d", i),
			Timestamp:      now.Add(-10*time.Minute + time.Duration(i)*time.Second),
			Source:         timeline.SourceInformer,
			ClusterContext: clusterCtx,
			APIVersion:     "apps/v1",
			Kind:           "Deployment",
			Namespace:      "fleet",
			Name:           fmt.Sprintf("web-%d", i),
			EventType:      timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "image updated",
				Fields:  []timeline.FieldChange{{Path: "spec.template.spec.containers[0].image", OldValue: "v1", NewValue: "v2"}},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < FetchBound+50; i++ {
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID:             fmt.Sprintf("rep-msg-%d", i),
			Timestamp:      now.Add(-5*time.Minute + time.Duration(i)*time.Millisecond),
			Source:         timeline.SourceInformer,
			ClusterContext: clusterCtx,
			APIVersion:     sveltos.ConfigGroup + "/v1beta1",
			Kind:           "ClusterReport",
			Namespace:      "fleet",
			Name:           "app--sveltos--spoke-a",
			EventType:      timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "ConfigMap apps/cfg details changed",
				Fields:  []timeline.FieldChange{{Path: "status.resourceReports[ConfigMap apps/cfg].message", OldValue: "(hidden)", NewValue: "(hidden)"}},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Recent(context.Background(), Query{
		Namespaces: []string{"fleet"},
		Since:      time.Hour,
		Limit:      20,
		EventIDs:   true,
		Viewer: Viewer{
			CanReadSveltosReportMessages: func(string) bool { return false },
		},
	})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if res.FetchSaturated {
		t.Fatalf("FetchSaturated = true after burst of withheld message-only ClusterReport updates, want false")
	}
	if len(res.Changes) != 2 {
		t.Fatalf("got %d visible changes, want 2 Deployment updates: %+v", len(res.Changes), res.Changes)
	}
}

func TestSveltosDeletionStartedRankingScopedToSveltosKindsOnly(t *testing.T) {
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("init store: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	store := timeline.GetStore()
	now := time.Now().UTC()
	clusterCtx := k8s.ActiveClusterContext()

	for _, ev := range []timeline.TimelineEvent{
		{
			ID:             "sveltos-del",
			Timestamp:      now.Add(-3 * time.Minute),
			Source:         timeline.SourceInformer,
			ClusterContext: clusterCtx,
			APIVersion:     sveltos.ConfigGroup + "/v1beta1",
			Kind:           "ClusterProfile",
			Name:           "platform",
			EventType:      timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "deletion started",
				Fields:  []timeline.FieldChange{{Path: "metadata.deletionTimestamp", OldValue: nil, NewValue: now.Format(time.RFC3339)}},
			},
		},
		{
			ID:             "argo-appset-del",
			Timestamp:      now.Add(-2 * time.Minute),
			Source:         timeline.SourceInformer,
			ClusterContext: clusterCtx,
			APIVersion:     "argoproj.io/v1alpha1",
			Kind:           "ApplicationSet",
			Namespace:      "argocd",
			Name:           "fleet",
			EventType:      timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "deletion started",
				Fields:  []timeline.FieldChange{{Path: "metadata.deletionTimestamp", OldValue: nil, NewValue: now.Format(time.RFC3339)}},
			},
		},
		{
			ID:             "flux-kust-del",
			Timestamp:      now.Add(-1 * time.Minute),
			Source:         timeline.SourceInformer,
			ClusterContext: clusterCtx,
			APIVersion:     "kustomize.toolkit.fluxcd.io/v1",
			Kind:           "Kustomization",
			Namespace:      "flux-system",
			Name:           "apps",
			EventType:      timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "deletion started",
				Fields:  []timeline.FieldChange{{Path: "metadata.deletionTimestamp", OldValue: nil, NewValue: now.Format(time.RFC3339)}},
			},
		},
	} {
		if err := store.Append(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Recent(context.Background(), Query{
		Kinds:    []string{"ClusterProfile", "ApplicationSet", "Kustomization"},
		Since:    time.Hour,
		Limit:    10,
		EventIDs: true,
	})
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	byID := map[string]issuesapi.RecentChange{}
	for _, ch := range res.Changes {
		byID[ch.EventID] = ch
	}
	if ch, ok := byID["sveltos-del"]; !ok || ch.ChangeCategory != issuesapi.ChangeCategoryLifecycle {
		t.Fatalf("sveltos-del = %+v (ok=%v), want lifecycle", ch, ok)
	}
	for _, nonSveltosID := range []string{"argo-appset-del", "flux-kust-del"} {
		if ch, ok := byID[nonSveltosID]; ok && ch.ChangeCategory == issuesapi.ChangeCategoryLifecycle {
			t.Fatalf("%s unexpectedly ranked as lifecycle: %+v", nonSveltosID, ch)
		}
	}
}
