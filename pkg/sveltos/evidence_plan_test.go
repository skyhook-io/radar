package sveltos

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestPlanDeliveryEvidenceAndForCluster(t *testing.T) {
	rolloutCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "rollout-app", "uid": "cp-rollout"},
		"spec":       map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "a"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "production", "name": "b"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "a"},
				},
			},
		},
	}}
	dryCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "dry-app", "uid": "cp-dry"},
		"spec":       map[string]any{"syncMode": "DryRun"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "production", "name": "b"},
			},
		},
	}}

	t.Run("planDeliveryEvidence with requestedNS scopes secondary reads strictly to requested namespaces", func(t *testing.T) {
		plan := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{rolloutCP, dryCP}, []string{"production"}, nil)
		if plan.SummaryAllNamespaces {
			t.Fatalf("SummaryAllNamespaces = true, want false")
		}
		if !slices.Equal(plan.SummaryNamespaces, []string{"production"}) {
			t.Fatalf("SummaryNamespaces = %v, want [production]", plan.SummaryNamespaces)
		}
		if !slices.Equal(plan.SveltosClusterNamespaces, []string{"production"}) {
			t.Fatalf("SveltosClusterNamespaces = %v, want [production]", plan.SveltosClusterNamespaces)
		}
		if !slices.Equal(plan.DryRunReportNamespaces, []string{"production"}) {
			t.Fatalf("DryRunReportNamespaces = %v, want [production]", plan.DryRunReportNamespaces)
		}
	})

	t.Run("planDeliveryEvidenceForCluster includes visible active wave namespaces and skips hidden ones", func(t *testing.T) {
		targetB := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "production", Name: "b"}
		plan := PlanDeliveryEvidenceForClusterScope(targetB, []*unstructured.Unstructured{rolloutCP, dryCP}, nil)
		if plan.SummaryAllNamespaces {
			t.Fatalf("SummaryAllNamespaces = true, want false")
		}
		if !slices.Equal(plan.SummaryNamespaces, []string{"canary", "production"}) {
			t.Fatalf("SummaryNamespaces = %v, want [canary production]", plan.SummaryNamespaces)
		}
		if !slices.Equal(plan.SveltosClusterNamespaces, []string{"canary", "production"}) {
			t.Fatalf("SveltosClusterNamespaces = %v, want [canary production]", plan.SveltosClusterNamespaces)
		}
		if !slices.Equal(plan.DryRunReportNamespaces, []string{"production"}) {
			t.Fatalf("DryRunReportNamespaces = %v, want [production]", plan.DryRunReportNamespaces)
		}

		restricted := PlanDeliveryEvidenceForClusterScope(targetB, []*unstructured.Unstructured{rolloutCP, dryCP}, func(ns string) bool { return ns == "production" })
		if !slices.Equal(restricted.SummaryNamespaces, []string{"production"}) {
			t.Fatalf("restricted SummaryNamespaces = %v, want [production]", restricted.SummaryNamespaces)
		}
		if !slices.Equal(restricted.SveltosClusterNamespaces, []string{"production"}) {
			t.Fatalf("restricted SveltosClusterNamespaces = %v, want [production]", restricted.SveltosClusterNamespaces)
		}
	})

	t.Run("restricted caller ignores hidden wave holder and schedules zero extra reads", func(t *testing.T) {
		onlyProd := func(ns string) bool { return ns == "production" }
		planWithHidden := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{rolloutCP}, nil, onlyProd)
		noWaveCP := rolloutCP.DeepCopy()
		noWaveCP.Object["status"].(map[string]any)["updatingClusters"] = map[string]any{"clusters": []any{}}
		planWithoutHidden := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{noWaveCP}, nil, onlyProd)
		if !slices.Equal(planWithHidden.SveltosClusterNamespaces, planWithoutHidden.SveltosClusterNamespaces) {
			t.Fatalf("hidden wave holder changed plan: with=%+v without=%+v", planWithHidden, planWithoutHidden)
		}
		if !slices.Equal(planWithHidden.SveltosClusterNamespaces, []string{"production"}) {
			t.Fatalf("unexpected registration probe from hidden wave holder: %+v", planWithHidden)
		}
	})
}
