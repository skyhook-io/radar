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

	t.Run("PlanDeliveryEvidence with requestedNS pulls in active-wave summary namespace", func(t *testing.T) {
		plan := PlanDeliveryEvidence([]*unstructured.Unstructured{rolloutCP, dryCP}, []string{"production"})
		if plan.SummaryAllNamespaces {
			t.Fatalf("SummaryAllNamespaces = true, want false")
		}
		if !slices.Equal(plan.SummaryNamespaces, []string{"production"}) {
			t.Fatalf("SummaryNamespaces = %v, want [production]", plan.SummaryNamespaces)
		}
		if !slices.Equal(plan.ImplicitSummaryNamespaces, []string{"canary"}) {
			t.Fatalf("ImplicitSummaryNamespaces = %v, want [canary]", plan.ImplicitSummaryNamespaces)
		}
		if !slices.Equal(plan.SveltosClusterNamespaces, []string{"canary", "production"}) {
			t.Fatalf("SveltosClusterNamespaces = %v, want [canary production]", plan.SveltosClusterNamespaces)
		}
		if !slices.Equal(plan.DryRunReportNamespaces, []string{"production"}) {
			t.Fatalf("DryRunReportNamespaces = %v, want [production]", plan.DryRunReportNamespaces)
		}
	})

	t.Run("PlanDeliveryEvidenceForCluster includes target namespace and active-wave holder namespaces", func(t *testing.T) {
		targetB := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "production", Name: "b"}
		plan := PlanDeliveryEvidenceForCluster(targetB, []*unstructured.Unstructured{rolloutCP, dryCP})
		if plan.SummaryAllNamespaces {
			t.Fatalf("SummaryAllNamespaces = true, want false")
		}
		if !slices.Equal(plan.SummaryNamespaces, []string{"production"}) {
			t.Fatalf("SummaryNamespaces = %v, want [production]", plan.SummaryNamespaces)
		}
		if !slices.Equal(plan.ImplicitSummaryNamespaces, []string{"canary"}) {
			t.Fatalf("ImplicitSummaryNamespaces = %v, want [canary]", plan.ImplicitSummaryNamespaces)
		}
		if !slices.Equal(plan.SveltosClusterNamespaces, []string{"canary", "production"}) {
			t.Fatalf("SveltosClusterNamespaces = %v, want [canary production]", plan.SveltosClusterNamespaces)
		}
		if !slices.Equal(plan.DryRunReportNamespaces, []string{"production"}) {
			t.Fatalf("DryRunReportNamespaces = %v, want [production]", plan.DryRunReportNamespaces)
		}
	})

	t.Run("restricted caller ignores hidden wave holder and schedules zero extra reads", func(t *testing.T) {
		onlyProd := func(ns string) bool { return ns == "production" }
		planWithHidden := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{rolloutCP}, nil, onlyProd)
		noWaveCP := rolloutCP.DeepCopy()
		noWaveCP.Object["status"].(map[string]any)["updatingClusters"] = map[string]any{"clusters": []any{}}
		planWithoutHidden := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{noWaveCP}, nil, onlyProd)
		if !slices.Equal(planWithHidden.SveltosClusterNamespaces, planWithoutHidden.SveltosClusterNamespaces) ||
			!slices.Equal(planWithHidden.ImplicitSummaryNamespaces, planWithoutHidden.ImplicitSummaryNamespaces) {
			t.Fatalf("hidden wave holder changed plan: with=%+v without=%+v", planWithHidden, planWithoutHidden)
		}
		if len(planWithHidden.SveltosClusterNamespaces) != 0 {
			t.Fatalf("unexpected registration probe from hidden wave holder: %+v", planWithHidden)
		}
	})
}
