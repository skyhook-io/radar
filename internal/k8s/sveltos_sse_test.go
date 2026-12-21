package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosDeliveryChangeNeedsSSE(t *testing.T) {
	base := sveltosSummary("edge-sveltos-spoke-a", "Continuous")

	// lastAppliedTime-only update stays out of timeline storage, but notifies SSE.
	lastAppliedOnly := base.DeepCopy()
	fs := lastAppliedOnly.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)
	fs["lastAppliedTime"] = "2026-12-06T12:05:00Z"
	if d := ComputeDiff("ClusterSummary", base, lastAppliedOnly); d != nil {
		t.Fatalf("lastAppliedTime-only update should not produce timeline diff, got %+v", d)
	}
	if !sveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, lastAppliedOnly, true) {
		t.Fatal("lastAppliedTime-only update must trigger SSE invalidation")
	}

	// Heartbeat stays quiet on both timeline and SSE.
	heartbeat := base.DeepCopy()
	heartbeat.SetResourceVersion("2")
	_ = unstructured.SetNestedField(heartbeat.Object, "2026-12-06T12:05:00Z", "status", "nextReconcileTime")
	heartbeat.Object["status"].(map[string]any)["helmReleaseSummaries"].([]any)[0].(map[string]any)["lastCheckedTime"] = "2026-12-06T12:05:00Z"
	if sveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, heartbeat, true) {
		t.Fatal("heartbeat update must not trigger SSE invalidation")
	}
	if sveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, heartbeat, false) {
		t.Fatal("heartbeat update without timeline storage must not trigger SSE invalidation")
	}

	// Without timeline storage, real delivery updates still notify SSE.
	failed := base.DeepCopy()
	failed.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["status"] = "Failed"
	failed.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["failureMessage"] = "boom"
	if !sveltosDeliveryChangeNeedsSSE("ClusterSummary", sveltos.ConfigGroup, base, failed, false) {
		t.Fatal("delivery failure without timeline storage must still trigger SSE invalidation")
	}

	// ClusterProfile label change updates board facets even though timeline doesn't diff labels.
	profBase := sveltosProfile("ClusterProfile", "", "edge")
	profLabeled := profBase.DeepCopy()
	profLabeled.SetLabels(map[string]string{"team": "platform"})
	if !sveltosDeliveryChangeNeedsSSE("ClusterProfile", sveltos.ConfigGroup, profBase, profLabeled, true) {
		t.Fatal("ClusterProfile label change must trigger SSE invalidation")
	}
	profUnmatched := profBase.DeepCopy()
	_ = unstructured.SetNestedSlice(profUnmatched.Object, nil, "status", "matchingClusters")
	if !sveltosDeliveryChangeNeedsSSE("ClusterProfile", sveltos.ConfigGroup, profBase, profUnmatched, false) {
		t.Fatal("ClusterProfile matchingClusters change without timeline storage must trigger SSE invalidation")
	}
	if sveltosDeliveryChangeNeedsSSE("Profile", "other.example.io", profBase, profLabeled, false) {
		t.Fatal("non-Sveltos group must not trigger Sveltos SSE notification")
	}

	var cfg k8score.DynamicCacheConfig
	(&Connection{}).configureDynamicCallbacks(&cfg)
	if cfg.HasDisplayChange == nil {
		t.Fatal("configureDynamicCallbacks did not wire HasDisplayChange without timeline storage")
	}
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	if !cfg.HasDisplayChange("ClusterSummary", gvr, base, lastAppliedOnly) {
		t.Fatal("HasDisplayChange without timeline storage must fire on lastAppliedTime change")
	}
	if cfg.HasDisplayChange("ClusterSummary", gvr, base, heartbeat) {
		t.Fatal("HasDisplayChange without timeline storage must ignore heartbeat")
	}

	// SveltosCluster uses ComputeDiff for timeline (and SSE when timeline is on),
	// and delegates to ComputeDiff in HasDisplayChange when timeline is off.
	// Pull-mode heartbeats stay quiet on both timeline and SSE.
	scBase := sveltosClusterObj("fleet", "spoke-a")
	scDown := scBase.DeepCopy()
	_ = unstructured.SetNestedField(scDown.Object, false, "status", "ready")
	_ = unstructured.SetNestedField(scDown.Object, "Down", "status", "connectionStatus")
	scHeartbeat := scBase.DeepCopy()
	scHeartbeat.SetResourceVersion("9")
	_ = unstructured.SetNestedField(scHeartbeat.Object, "2026-12-06T12:10:00Z", "status", "agentLastReportTime")
	_ = unstructured.SetNestedField(scHeartbeat.Object, "2026-12-06T12:10:00Z", "status", "lastReconciledTokenRequestAt")

	if ComputeDiff("SveltosCluster", scBase, scDown) == nil {
		t.Fatal("SveltosCluster connection/readiness change must produce timeline diff")
	}
	if ComputeDiff("SveltosCluster", scBase, scHeartbeat) != nil {
		t.Fatal("SveltosCluster heartbeat-only update must not produce timeline diff")
	}
	if !sveltosDeliveryChangeNeedsSSE("SveltosCluster", sveltos.ClusterGroup, scBase, scDown, false) {
		t.Fatal("SveltosCluster connection/readiness change without timeline must trigger SSE")
	}
	if sveltosDeliveryChangeNeedsSSE("SveltosCluster", sveltos.ClusterGroup, scBase, scHeartbeat, false) {
		t.Fatal("SveltosCluster heartbeat-only update without timeline must not trigger SSE")
	}
	if sveltosDeliveryChangeNeedsSSE("SveltosCluster", sveltos.ClusterGroup, scBase, scHeartbeat, true) {
		t.Fatal("SveltosCluster heartbeat-only update with timeline must not trigger SSE")
	}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	scDownStreams := (cfg.ComputeDiff != nil && cfg.ComputeDiff("SveltosCluster", scBase, scDown) != nil) || cfg.HasDisplayChange("SveltosCluster", scGVR, scBase, scDown)
	if !scDownStreams {
		t.Fatal("dynamic callbacks must stream SSE on SveltosCluster readiness/connection change")
	}
	scHeartbeatStreams := (cfg.ComputeDiff != nil && cfg.ComputeDiff("SveltosCluster", scBase, scHeartbeat) != nil) || cfg.HasDisplayChange("SveltosCluster", scGVR, scBase, scHeartbeat)
	if scHeartbeatStreams {
		t.Fatal("dynamic callbacks must ignore SveltosCluster heartbeat for both timeline and SSE")
	}

	// CAPI Cluster: label or pause changes only; status-only updates stay quiet.
	capiBase := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "capi-a", "namespace": "fleet", "labels": map[string]any{"env": "prod"}},
		"spec":       map[string]any{"paused": false},
		"status":     map[string]any{"phase": "Provisioned"},
	}}
	capiRelabeled := capiBase.DeepCopy()
	capiRelabeled.SetLabels(map[string]string{"env": "staging"})
	capiPausedSpec := capiBase.DeepCopy()
	_ = unstructured.SetNestedField(capiPausedSpec.Object, true, "spec", "paused")
	capiPausedAnn := capiBase.DeepCopy()
	capiPausedAnn.SetAnnotations(map[string]string{sveltos.CAPIPauseAnnotation: "true"})
	capiStatusOnly := capiBase.DeepCopy()
	_ = unstructured.SetNestedField(capiStatusOnly.Object, "Deleting", "status", "phase")

	for _, timelineComputed := range []bool{true, false} {
		if !sveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiRelabeled, timelineComputed) {
			t.Fatalf("CAPI Cluster label change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if !sveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiPausedSpec, timelineComputed) {
			t.Fatalf("CAPI Cluster spec.paused change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if !sveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiPausedAnn, timelineComputed) {
			t.Fatalf("CAPI Cluster pause annotation change must trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if sveltosDeliveryChangeNeedsSSE("Cluster", sveltos.CAPIGroup, capiBase, capiStatusOnly, timelineComputed) {
			t.Fatalf("CAPI Cluster status-only change must not trigger SSE (timelineComputed=%v)", timelineComputed)
		}
		if sveltosDeliveryChangeNeedsSSE("Cluster", "postgresql.cnpg.io", capiBase, capiRelabeled, timelineComputed) {
			t.Fatalf("CNPG Cluster must not trigger Sveltos CAPI SSE (timelineComputed=%v)", timelineComputed)
		}
	}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta1", Resource: "clusters"}
	if !cfg.HasDisplayChange("Cluster", capiGVR, capiBase, capiPausedSpec) {
		t.Fatal("HasDisplayChange without timeline storage must fire on CAPI Cluster pause change")
	}
	if cfg.HasDisplayChange("Cluster", capiGVR, capiBase, capiStatusOnly) {
		t.Fatal("HasDisplayChange without timeline storage must ignore CAPI Cluster status-only change")
	}
}
