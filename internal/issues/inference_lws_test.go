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

	t.Run("v1 dual failures on same gateway stay distinct through Compose", func(t *testing.T) {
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
									"type":    "Accepted",
									"status":  "False",
									"reason":  "NotAllowedByListeners",
									"message": "Gateway listener refused InferencePool",
								},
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
		p := &fakeProvider{
			dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{v1GVR: {pool}},
			kinds:      map[schema.GroupVersionResource]string{v1GVR: "InferencePool"},
			namespaced: map[schema.GroupVersionResource]bool{v1GVR: true},
		}
		got := Compose(p, Filters{Namespaces: []string{"serving"}, Grouped: true, Limit: NoLimit})
		if len(got) != 2 {
			t.Fatalf("Compose returned %d issues, want 2 distinct issues (Accepted + ResolvedRefs): %+v", len(got), got)
		}
		var joined string
		for _, iss := range got {
			joined += iss.Message + "\n"
		}
		if !strings.Contains(joined, "gw-system/inference-gw") || !strings.Contains(joined, "llama-epp") || !strings.Contains(joined, "listener refused") {
			t.Errorf("unexpected composed messages:\n%s", joined)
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
							"parentRef":  map[string]any{"kind": "Status", "name": "default"},
							"conditions": []any{map[string]any{"type": "Accepted", "status": "False", "reason": "NoParent"}},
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

func TestLeaderWorkerSetRolloutGraceAndStuckOutageCompose(t *testing.T) {
	now := time.Now().UTC()
	lwsGVR := schema.GroupVersionResource{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets"}

	// 1. Fresh rollout (2m ago) with Available=False + Progressing=True -> suppressed (0 Issues).
	freshRollout := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-fresh", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(2)},
			"status": map[string]any{
				"readyReplicas": int64(0),
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "GroupsAreProgressing",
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

	// 2. First deploy stuck for 20m: upstream LWS reports ONLY Progressing=True
	//    (no Available condition yet!) with 0/2 ready -> MUST produce 1 Issue through Compose.
	stuckInitial := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-stuck-initial", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(2)},
			"status": map[string]any{
				"readyReplicas": int64(0),
				"conditions": []any{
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

	// 3. Regressed LWS stuck for 25m where upstream flipped Available=False in place
	//    keeping stale AllGroupsReady message -> MUST produce 1 accurate replica-count Issue.
	stuckRegressed := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-stuck-regressed", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(3)},
			"status": map[string]any{
				"readyReplicas": int64(1),
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "AllGroupsReady",
						"message":            "All replicas are ready",
						"lastTransitionTime": now.Add(-2 * time.Hour).Format(time.RFC3339),
					},
					map[string]any{
						"type":               "Progressing",
						"status":             "True",
						"reason":             "GroupsAreProgressing",
						"lastTransitionTime": now.Add(-25 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}

	// 4. Surge rollout (3/3 ready, 2/3 updated, UpdateInProgress=True > 15m,
	//    Available=False with stale AllGroupsReady message) -> MUST report
	//    incomplete update rather than falling through to stale AllGroupsReady.
	surgeRollout := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-surge", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(3)},
			"status": map[string]any{
				"readyReplicas":   int64(3),
				"updatedReplicas": int64(2),
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "AllGroupsReady",
						"message":            "All replicas are ready",
						"lastTransitionTime": now.Add(-2 * time.Hour).Format(time.RFC3339),
					},
					map[string]any{
						"type":               "UpdateInProgress",
						"status":             "True",
						"reason":             "GroupsAreUpdating",
						"lastTransitionTime": now.Add(-25 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}

	// 5. Surge rollout with omitted zero updatedReplicas (omitempty) -> MUST report 0/3 updated.
	surgeZeroUpdated := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-surge-zero", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(3)},
			"status": map[string]any{
				"readyReplicas": int64(3),
				"conditions": []any{
					map[string]any{
						"type":               "UpdateInProgress",
						"status":             "True",
						"reason":             "GroupsAreUpdating",
						"lastTransitionTime": now.Add(-20 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}

	// 6. Surge rollout where burst group makes aggregate counts appear complete
	//    (3 ready, 3 updated, desired 3) while controller still holds UpdateInProgress=True.
	surgeBurstComplete := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-surge-burst", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(3)},
			"status": map[string]any{
				"readyReplicas":   int64(3),
				"updatedReplicas": int64(3),
				"conditions": []any{
					map[string]any{
						"type":               "Available",
						"status":             "False",
						"reason":             "AllGroupsReady",
						"message":            "All replicas are ready",
						"lastTransitionTime": now.Add(-2 * time.Hour).Format(time.RFC3339),
					},
					map[string]any{
						"type":               "UpdateInProgress",
						"status":             "True",
						"reason":             "GroupsAreUpdating",
						"lastTransitionTime": now.Add(-20 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}

	// 7. Progressing-only surge with ready=3, updated=4 while not Available.
	surgeProgressingOnly := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-surge-prog", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(3)},
			"status": map[string]any{
				"readyReplicas":   int64(3),
				"updatedReplicas": int64(4),
				"conditions": []any{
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

	p := &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			lwsGVR: {freshRollout, stuckInitial, stuckRegressed, surgeRollout, surgeZeroUpdated, surgeBurstComplete, surgeProgressingOnly},
		},
		kinds:      map[schema.GroupVersionResource]string{lwsGVR: "LeaderWorkerSet"},
		namespaced: map[schema.GroupVersionResource]bool{lwsGVR: true},
	}
	got := Compose(p, Filters{Namespaces: []string{"serving"}, Grouped: true, Limit: NoLimit})
	if len(got) != 6 {
		t.Fatalf("Compose returned %d LWS issues, want 6 (excluding fresh): %+v", len(got), got)
	}
	byName := map[string]Issue{}
	for _, iss := range got {
		byName[iss.Name] = iss
	}
	if _, ok := byName["vllm-fresh"]; ok {
		t.Fatal("fresh LWS rollout (2m) should be suppressed")
	}
	if iss, ok := byName["vllm-stuck-initial"]; !ok || !strings.Contains(iss.Message, "0/2 groups ready") {
		t.Fatalf("stuck initial LWS issue = %+v, want 0/2 groups ready", iss)
	}
	if iss, ok := byName["vllm-stuck-regressed"]; !ok || !strings.Contains(iss.Message, "1/3 groups ready") || strings.Contains(iss.Message, "All replicas are ready") {
		t.Fatalf("stuck regressed LWS issue = %+v, want 1/3 groups ready without stale AllGroupsReady message", iss)
	}
	if iss, ok := byName["vllm-surge"]; !ok || !strings.Contains(iss.Message, "2/3 groups updated") || strings.Contains(iss.Message, "All replicas are ready") {
		t.Fatalf("surge LWS issue = %+v, want 2/3 groups updated without stale AllGroupsReady message", iss)
	}
	if iss, ok := byName["vllm-surge-zero"]; !ok || !strings.Contains(iss.Message, "0/3 groups updated") {
		t.Fatalf("surge zero-updated LWS issue = %+v, want 0/3 groups updated", iss)
	}
	if iss, ok := byName["vllm-surge-burst"]; !ok || !strings.Contains(iss.Message, "controller has not reported it Available") || strings.Contains(iss.Message, "All replicas are ready") {
		t.Fatalf("surge burst-complete LWS issue = %+v, want not-Available fallback message", iss)
	}
	if iss, ok := byName["vllm-surge-prog"]; !ok || !strings.Contains(iss.Message, "controller has not reported it Available") {
		t.Fatalf("surge progressing-only LWS issue = %+v, want not-Available fallback message", iss)
	}
}
