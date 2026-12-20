package context

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSummarizeKAIQueue(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "scheduling.run.ai/v2",
			"kind":       "Queue",
			"metadata":   map[string]any{"name": "team-a"},
			"spec": map[string]any{
				"parentQueue": "dept-ml",
				"priority":    int64(100),
				"resources": map[string]any{
					"gpu": map[string]any{"quota": int64(4), "limit": int64(8)},
				},
			},
			"status": map[string]any{
				"allocated":   map[string]any{"nvidia.com/gpu": "3"},
				"requested":   map[string]any{"nvidia.com/gpu": "5"},
				"childQueues": []any{"team-a-train", "team-a-infer"},
			},
		},
	}

	s := summarizeUnstructured(obj)
	if s.Kind != "Queue" || s.Name != "team-a" {
		t.Fatalf("Kind/Name = %s/%s", s.Kind, s.Name)
	}
	if s.Status != "Active" {
		t.Errorf("Status = %q, want Active", s.Status)
	}
	if s.Owner != "dept-ml" {
		t.Errorf("Owner = %q, want dept-ml", s.Owner)
	}
	if s.Capacity != "quota 4 GPU, limit 8 GPU" {
		t.Errorf("Capacity = %q, want quota 4 GPU, limit 8 GPU", s.Capacity)
	}
	if s.Ready != "3 allocated / 5 requested GPU" {
		t.Errorf("Ready = %q, want 3 allocated / 5 requested GPU", s.Ready)
	}
	if s.Active != 2 {
		t.Errorf("Active = %d, want 2", s.Active)
	}
}

func TestSummarizeKAIPodGroup(t *testing.T) {
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "scheduling.run.ai/v2alpha2",
			"kind":       "PodGroup",
			"metadata":   map[string]any{"name": "pg-train", "namespace": "ml-team"},
			"spec": map[string]any{
				"queue":     "team-a",
				"minMember": int64(4),
			},
			"status": map[string]any{
				"phase":   "Pending",
				"running": int64(1),
				"conditions": []any{
					map[string]any{
						"type":    "Scheduled",
						"status":  "False",
						"reason":  "Unschedulable",
						"message": "insufficient nvidia.com/gpu in queue team-a",
					},
				},
			},
		},
	}

	s := summarizeUnstructured(obj)
	if s.Kind != "PodGroup" || s.Name != "pg-train" || s.Namespace != "ml-team" {
		t.Fatalf("Kind/Name/NS = %s/%s/%s", s.Kind, s.Name, s.Namespace)
	}
	if s.Status != "Pending" {
		t.Errorf("Status = %q, want Pending", s.Status)
	}
	if s.Target != "team-a" {
		t.Errorf("Target = %q, want team-a", s.Target)
	}
	if s.Ready != "1/4 minMember" {
		t.Errorf("Ready = %q, want 1/4 minMember", s.Ready)
	}
	if s.Issue != "Unschedulable: insufficient nvidia.com/gpu in queue team-a" {
		t.Errorf("Issue = %q", s.Issue)
	}
}
