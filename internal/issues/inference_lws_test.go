package issues

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestInferencePoolParentConditionIssues(t *testing.T) {
	v1GVR := schema.GroupVersionResource{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools"}
	alphaGVR := schema.GroupVersionResource{Group: "inference.networking.x-k8s.io", Version: "v1alpha2", Resource: "inferencepools"}

	t.Run("v1 ResolvedRefs=False emits issue naming gateway", func(t *testing.T) {
		pool := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "inference.networking.k8s.io/v1",
				"kind":       "InferencePool",
				"metadata":   map[string]any{"name": "llama-pool", "namespace": "serving"},
				"status": map[string]any{
					"parents": []any{
						map[string]any{
							"parentRef": map[string]any{"kind": "Gateway", "name": "inference-gw", "namespace": "gw-system"},
							"conditions": []any{
								map[string]any{
									"type":    "ResolvedRefs",
									"status":  "False",
									"reason":  "InvalidExtensionRef",
									"message": "Service llama-epp not found",
								},
							},
						},
					},
				},
			},
		}
		got := detectCuratedConditionIssues(v1GVR, "InferencePool", pool)
		if len(got) != 1 {
			t.Fatalf("len(issues) = %d, want 1: %+v", len(got), got)
		}
		if !strings.Contains(got[0].Message, "gw-system/inference-gw") || !strings.Contains(got[0].Message, "llama-epp") {
			t.Errorf("unexpected issue message: %+v", got[0])
		}
	})

	t.Run("v1alpha2 synthetic Status/default parent emits zero issues", func(t *testing.T) {
		pool := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "inference.networking.x-k8s.io/v1alpha2",
				"kind":       "InferencePool",
				"metadata":   map[string]any{"name": "orphan-pool", "namespace": "serving"},
				"status": map[string]any{
					"parent": []any{
						map[string]any{
							"parentRef": map[string]any{"kind": "Status", "name": "default"},
							"conditions": []any{
								map[string]any{"type": "Accepted", "status": "False", "reason": "NoParent"},
							},
						},
					},
				},
			},
		}
		if got := detectCuratedConditionIssues(alphaGVR, "InferencePool", pool); len(got) != 0 {
			t.Fatalf("synthetic Status/default parent must emit 0 issues, got %+v", got)
		}
	})
}

func TestLeaderWorkerSetRolloutGraceAndStuckOutage(t *testing.T) {
	now := time.Now().UTC()
	lwsGVR := schema.GroupVersionResource{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets"}

	// Real upstream LWS keeps Progressing=True whenever readyReplicas < spec.replicas.
	// Fresh rollout (2m ago) is suppressed; stuck outage (20m ago) MUST fire an Issue!
	freshRollout := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-fresh", "namespace": "serving"},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "GroupsAreProgressing",
						"message":            "0/2 groups ready",
						"lastTransitionTime": now.Add(-2 * time.Minute).Format(time.RFC3339),
					},
					map[string]any{
						"type":               "Progressing",
						"status":             "True",
						"reason":             "GroupsAreProgressing",
						"lastTransitionTime": now.Add(-2 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}
	stuckOutage := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-stuck", "namespace": "serving"},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "GroupsAreProgressing",
						"message":            "0/2 groups ready",
						"lastTransitionTime": now.Add(-20 * time.Minute).Format(time.RFC3339),
					},
					map[string]any{
						"type":               "Progressing",
						"status":             "True",
						"reason":             "GroupsAreProgressing",
						"lastTransitionTime": now.Add(-20 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}

	if !leaderWorkerSetSuppressesGenericConditions(lwsGVR.Group, "LeaderWorkerSet", freshRollout, now) {
		t.Fatal("expected fresh rollout (2m) to suppress generic Available=False noise")
	}
	if leaderWorkerSetSuppressesGenericConditions(lwsGVR.Group, "LeaderWorkerSet", stuckOutage, now) {
		t.Fatal("expected stuck LWS (20m > 15m grace) NOT to suppress Available=False issue")
	}
}
