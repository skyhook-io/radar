package context

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSummarizeInferencePool(t *testing.T) {
	t.Run("v1 accepted pool with endpointPickerRef and targetPorts", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "inference.networking.k8s.io/v1",
				"kind":       "InferencePool",
				"metadata":   map[string]any{"name": "llama-pool", "namespace": "serving"},
				"spec": map[string]any{
					"targetPorts":       []any{map[string]any{"number": int64(8000)}},
					"selector":          map[string]any{"matchLabels": map[string]any{"app": "vllm-llama"}},
					"endpointPickerRef": map[string]any{"name": "llama-epp"},
				},
				"status": map[string]any{
					"parents": []any{
						map[string]any{
							"parentRef": map[string]any{"kind": "Gateway", "name": "inference-gw"},
							"conditions": []any{
								map[string]any{"type": "Accepted", "status": "True"},
								map[string]any{"type": "ResolvedRefs", "status": "True"},
							},
						},
					},
				},
			},
		}
		s := summarizeUnstructured(obj)
		if s.Status != "Accepted" || s.Target != "llama-epp" || s.Ports != "8000" || s.Selector != "app=vllm-llama" || s.Ready != "1/1 gateways" || s.Issue != "" {
			t.Fatalf("unexpected summary: %+v", s)
		}
	})

	t.Run("v1alpha2 synthetic Status/default parent reads Not referenced", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "inference.networking.x-k8s.io/v1alpha2",
				"kind":       "InferencePool",
				"metadata":   map[string]any{"name": "orphan-pool", "namespace": "serving"},
				"spec": map[string]any{
					"targetPortNumber": int64(8000),
					"extensionRef":     map[string]any{"name": "orphan-epp"},
				},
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
		s := summarizeUnstructured(obj)
		if s.Status != "Not referenced" || s.Issue != "" || s.Target != "orphan-epp" || s.Ports != "8000" {
			t.Fatalf("unexpected summary: %+v", s)
		}
	})

	t.Run("ResolvedRefs=False surfaces issue", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "inference.networking.k8s.io/v1",
				"kind":       "InferencePool",
				"metadata":   map[string]any{"name": "broken-pool", "namespace": "serving"},
				"status": map[string]any{
					"parents": []any{
						map[string]any{
							"parentRef": map[string]any{"kind": "Gateway", "name": "gw"},
							"conditions": []any{
								map[string]any{"type": "ResolvedRefs", "status": "False", "reason": "InvalidExtensionRef", "message": "Service llama-epp not found"},
							},
						},
					},
				},
			},
		}
		s := summarizeUnstructured(obj)
		if s.Status != "InvalidExtensionRef" || s.Issue != "InvalidExtensionRef: Service llama-epp not found" {
			t.Fatalf("unexpected summary: %+v", s)
		}
	})
}

func TestSummarizeInferenceObjectiveAndLeaderWorkerSet(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "llm-d.ai/v1alpha2",
			"kind":       "InferenceObjective",
			"metadata":   map[string]any{"name": "chat-prio", "namespace": "serving"},
			"spec":       map[string]any{"poolRef": map[string]any{"name": "llama-pool"}, "priority": int64(10)},
			"status":     map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}}},
		},
	}
	os := summarizeUnstructured(obj)
	if os.Status != "Accepted" || os.Target != "llama-pool" {
		t.Fatalf("InferenceObjective summary = %+v", os)
	}

	lws := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-dist", "namespace": "serving"},
			"spec": map[string]any{
				"replicas":             int64(2),
				"rolloutStrategy":      map[string]any{"type": "RollingUpdate"},
				"leaderWorkerTemplate": map[string]any{"size": int64(4)},
			},
			"status": map[string]any{
				"readyReplicas": int64(1),
				"conditions": []any{
					map[string]any{"type": "Available", "status": "False", "reason": "GroupsNotReady"},
					map[string]any{"type": "Progressing", "status": "True", "reason": "NewReplicaSetCreated"},
				},
			},
		},
	}
	ls := summarizeUnstructured(lws)
	if ls.Status != "Progressing" || ls.Ready != "1/2" || ls.Strategy != "RollingUpdate" || ls.Capacity != "size=4" || ls.Issue != "" {
		t.Fatalf("LWS rolling summary = %+v", ls)
	}

	stalledLWS := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "leaderworkerset.x-k8s.io/v1",
			"kind":       "LeaderWorkerSet",
			"metadata":   map[string]any{"name": "vllm-stalled", "namespace": "serving"},
			"spec":       map[string]any{"replicas": int64(2)},
			"status": map[string]any{
				"readyReplicas": int64(0),
				"conditions": []any{
					map[string]any{
						"type":               "Progressing",
						"status":             "True",
						"reason":             "GroupsAreProgressing",
						"lastTransitionTime": time.Now().UTC().Add(-25 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}
	ss := summarizeUnstructured(stalledLWS)
	if ss.Status != "Progressing" || !strings.Contains(ss.Issue, "0/2 groups ready") {
		t.Fatalf("stalled LWS summary = %+v, want Progressing with stalled Issue", ss)
	}

	surgeLWS := &unstructured.Unstructured{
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
						"type":               "UpdateInProgress",
						"status":             "True",
						"reason":             "GroupsAreUpdating",
						"lastTransitionTime": time.Now().UTC().Add(-25 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	}
	su := summarizeUnstructured(surgeLWS)
	if su.Status != "Updating" || !strings.Contains(su.Issue, "2/3 groups updated") {
		t.Fatalf("surge LWS summary = %+v, want Updating with 2/3 groups updated Issue", su)
	}
}
