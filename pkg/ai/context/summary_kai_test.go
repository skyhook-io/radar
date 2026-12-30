package context

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSummarizeKAIQueue(t *testing.T) {
	t.Run("healthy queue with Orphan=False and OverQuota=False reads Active with no issue", func(t *testing.T) {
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
					"allocated": map[string]any{"nvidia.com/gpu": "3"},
					"requested": map[string]any{"nvidia.com/gpu": "5"},
					"conditions": []any{
						map[string]any{"type": "Orphan", "status": "False", "reason": "ParentExists"},
						map[string]any{"type": "OverQuota", "status": "False", "reason": "WithinQuota"},
					},
				},
			},
		}

		s := summarizeUnstructured(obj)
		if s.Kind != "Queue" || s.Name != "team-a" {
			t.Fatalf("Kind/Name = %s/%s", s.Kind, s.Name)
		}
		if s.Status != "Active" || s.Issue != "" {
			t.Errorf("Status=%q Issue=%q, want Active with empty Issue", s.Status, s.Issue)
		}
		if s.Owner != "" || s.Active != 0 {
			t.Errorf("must not overload Owner/Active: Owner=%q Active=%d", s.Owner, s.Active)
		}
		if s.Target != "parentQueue=dept-ml" {
			t.Errorf("Target = %q, want parentQueue=dept-ml", s.Target)
		}
		if s.Capacity != "quota 4 GPU, limit 8 GPU" {
			t.Errorf("Capacity = %q", s.Capacity)
		}
		if s.Ready != "3 allocated / 5 requested GPU" {
			t.Errorf("Ready = %q", s.Ready)
		}
	})

	t.Run("Orphan takes precedence over OverQuota, and OverQuota alone is informational without Issue", func(t *testing.T) {
		both := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2",
				"kind":       "Queue",
				"metadata":   map[string]any{"name": "orphan-and-over"},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "OverQuota", "status": "True", "message": "borrowing idle GPUs"},
						map[string]any{"type": "Orphan", "status": "True", "message": "parentQueue missing-dept not found"},
					},
				},
			},
		}
		sb := summarizeUnstructured(both)
		if sb.Status != "Orphan" || sb.Issue != "Orphan: parentQueue missing-dept not found" {
			t.Fatalf("Orphan+OverQuota queue = %+v, want Orphan precedence", sb)
		}

		borrowing := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2",
				"kind":       "Queue",
				"metadata":   map[string]any{"name": "borrowing-q"},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Orphan", "status": "False"},
						map[string]any{"type": "OverQuota", "status": "True", "message": "borrowing idle GPUs"},
					},
				},
			},
		}
		so := summarizeUnstructured(borrowing)
		if so.Status != "OverQuota" || so.Issue != "" {
			t.Fatalf("OverQuota queue = %+v, want Status=OverQuota with empty Issue", so)
		}

		unknownQ := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2",
				"kind":       "Queue",
				"metadata":   map[string]any{"name": "unknown-q"},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Orphan", "status": "Unknown"},
					},
				},
			},
		}
		su := summarizeUnstructured(unknownQ)
		if su.Status != "Unknown" || su.Issue != "" {
			t.Fatalf("Unknown queue = %+v, want Status=Unknown", su)
		}
	})
}

func TestSummarizeKAIPodGroup(t *testing.T) {
	t.Run("v2alpha2 schedulingConditions UnschedulableOnNodePool=True and resourcesStatus", func(t *testing.T) {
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
					"resourcesStatus": map[string]any{
						"allocated": map[string]any{"nvidia.com/gpu": "0"},
						"requested": map[string]any{"nvidia.com/gpu": "4"},
					},
					"schedulingConditions": []any{
						map[string]any{
							"type":    "UnschedulableOnNodePool",
							"status":  "True",
							"reason":  "NonPreemptibleOverQuota",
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
		if s.Status != "NonPreemptibleOverQuota" {
			t.Errorf("Status = %q, want NonPreemptibleOverQuota", s.Status)
		}
		if s.Target != "team-a" {
			t.Errorf("Target = %q, want team-a", s.Target)
		}
		if s.Ready != "0/4 GPU allocated" {
			t.Errorf("Ready = %q, want 0/4 GPU allocated", s.Ready)
		}
		if s.Issue != "NonPreemptibleOverQuota: insufficient nvidia.com/gpu in queue team-a" {
			t.Errorf("Issue = %q", s.Issue)
		}
	})

	t.Run("v2alpha2 allocated PodGroup with cleared conditions reports Allocated and formats milli quantities", func(t *testing.T) {
		obj := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2alpha2",
				"kind":       "PodGroup",
				"metadata":   map[string]any{"name": "pg-bound", "namespace": "ml-team"},
				"spec":       map[string]any{"queue": "team-a", "minMember": int64(1)},
				"status": map[string]any{
					"resourcesStatus": map[string]any{
						"allocated": map[string]any{"nvidia.com/gpu": "500m"},
						"requested": map[string]any{"nvidia.com/gpu": "500m"},
					},
				},
			},
		}
		s := summarizeUnstructured(obj)
		if s.Status != "Allocated" || s.Issue != "" || s.Ready != "0.5/0.5 GPU allocated" {
			t.Fatalf("allocated PodGroup = %+v, want Allocated and 0.5/0.5 GPU allocated", s)
		}

		empty := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2alpha2",
				"kind":       "PodGroup",
				"metadata":   map[string]any{"name": "pg-empty", "namespace": "ml-team"},
				"spec":       map[string]any{"queue": "team-a"},
			},
		}
		se := summarizeUnstructured(empty)
		if se.Status != "Unknown" || se.Issue != "" {
			t.Fatalf("unproven PodGroup = %+v, want Unknown", se)
		}

		partial := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "scheduling.run.ai/v2alpha2",
				"kind":       "PodGroup",
				"metadata":   map[string]any{"name": "pg-partial", "namespace": "ml-team"},
				"spec":       map[string]any{"queue": "team-a", "minMember": int64(2)},
				"status": map[string]any{
					"resourcesStatus": map[string]any{
						"allocated": map[string]any{"nvidia.com/gpu": "2"},
						"requested": map[string]any{"nvidia.com/gpu": "4"},
					},
				},
			},
		}
		sp := summarizeUnstructured(partial)
		if sp.Status != "PartiallyAllocated" || sp.Ready != "2/4 GPU allocated" {
			t.Fatalf("partially allocated PodGroup = %+v, want PartiallyAllocated 2/4", sp)
		}
	})
}
