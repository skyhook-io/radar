package tree

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The tree reads each object as the caller, so a pass in flight carries the
// controller's own words there, and a Rollout's wait is read from the live
// object even where no topology was built (a destination cluster).
func TestEnrichNodeRecordsActivity(t *testing.T) {
	hr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "generation": int64(3)},
		"status": map[string]any{"observedGeneration": int64(2), "conditions": []any{
			map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing", "message": "Running 'upgrade' action with timeout of 5m0s", "lastTransitionTime": "2026-11-18T10:00:00Z", "observedGeneration": int64(3)},
			map[string]any{"type": "Ready", "status": "Unknown", "reason": "Progressing", "observedGeneration": int64(3)},
		}},
	}}
	node := enrichNodeFromObject(Node{Data: map[string]any{"inFlight": map[string]any{"since": "2026-11-18T10:00:00Z"}}}, hr)
	inFlight, _ := node.Data["inFlight"].(map[string]any)
	if inFlight["message"] != "Running 'upgrade' action with timeout of 5m0s" {
		t.Fatalf("HelmRelease inFlight = %v", node.Data["inFlight"])
	}

	rollout := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec":     map[string]any{"replicas": int64(2), "strategy": map[string]any{"blueGreen": map[string]any{"autoPromotionEnabled": false}}},
		"status": map[string]any{
			"phase": "Paused", "updatedReplicas": int64(2), "readyReplicas": int64(2), "availableReplicas": int64(2),
			"pauseConditions": []any{map[string]any{"reason": "BlueGreenPause"}},
		},
	}}
	node = enrichNodeFromObject(Node{}, rollout)
	if awaiting, _ := node.Data["awaiting"].(map[string]any); awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("Rollout awaiting = %v", node.Data["awaiting"])
	}
	if _, ok := node.Data["inFlight"]; ok {
		t.Fatalf("a Rollout has no GitOps pass: %v", node.Data["inFlight"])
	}
}
