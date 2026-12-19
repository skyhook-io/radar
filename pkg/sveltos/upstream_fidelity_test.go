package sveltos

import (
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestF1_NamespacedProfileRefsWithoutNamespace(t *testing.T) {
	// Shaped like the Sveltos docs' namespaced Profile: refs omit namespace,
	// while addon-controller's limitReferencesToNamespace pins namespace to the
	// Profile's namespace in ClusterSummary.spec.clusterProfileSpec.
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "Profile",
		"metadata": map[string]any{
			"name":      "tenant-app",
			"namespace": "tenant-a",
			"uid":       "prof-tenant-a",
		},
		"spec": map[string]any{
			"syncMode": "Continuous",
			"clusterRefs": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "name": "spoke-a"},
			},
			"policyRefs": []any{
				map[string]any{"kind": "ConfigMap", "name": "app-cm"},
				map[string]any{"remoteURL": map[string]any{"url": "https://example.invalid/manifest.yaml"}},
			},
			"kustomizationRefs": []any{
				map[string]any{
					"kind": "GitRepository",
					"name": "app-repo",
					"path": "./deploy",
					"valuesFrom": []any{
						map[string]any{"kind": "ConfigMap", "name": "kust-vals"},
					},
				},
			},
			"helmCharts": []any{
				map[string]any{
					"repositoryURL":    "https://charts.example.invalid",
					"repositoryName":   "example",
					"chartName":        "example/web",
					"chartVersion":     "1.0.0",
					"releaseName":      "web",
					"releaseNamespace": "app",
					"valuesFrom": []any{
						map[string]any{"kind": "ConfigMap", "name": "helm-vals"},
					},
				},
			},
			"patchesFrom": []any{
				map[string]any{"kind": "ConfigMap", "name": "app-patches"},
			},
			"templateResourceRefs": []any{
				map[string]any{
					"identifier": "Cfg",
					"resource":   map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "tpl-src"},
				},
			},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "tenant-a", "name": "spoke-a"},
			},
		},
	}}

	summary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "p--tenant-app-sveltos-spoke-a",
			"namespace": "tenant-a",
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "Profile", "name": "tenant-app", "uid": "prof-tenant-a"},
			},
		},
		"spec": map[string]any{
			"clusterNamespace": "tenant-a",
			"clusterName":      "spoke-a",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode": "Continuous",
				"clusterRefs": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "tenant-a", "name": "spoke-a"},
				},
				"policyRefs": []any{
					map[string]any{"kind": "ConfigMap", "namespace": "tenant-a", "name": "app-cm"},
					map[string]any{"remoteURL": map[string]any{"url": "https://example.invalid/manifest.yaml"}},
				},
				"kustomizationRefs": []any{
					map[string]any{
						"kind":      "GitRepository",
						"namespace": "tenant-a",
						"name":      "app-repo",
						"path":      "./deploy",
						"valuesFrom": []any{
							map[string]any{"kind": "ConfigMap", "namespace": "tenant-a", "name": "kust-vals"},
						},
					},
				},
				"helmCharts": []any{
					map[string]any{
						"repositoryURL":    "https://charts.example.invalid",
						"repositoryName":   "example",
						"chartName":        "example/web",
						"chartVersion":     "1.0.0",
						"releaseName":      "web",
						"releaseNamespace": "app",
						"valuesFrom": []any{
							map[string]any{"kind": "ConfigMap", "namespace": "tenant-a", "name": "helm-vals"},
						},
					},
				},
				"patchesFrom": []any{
					map[string]any{"kind": "ConfigMap", "namespace": "tenant-a", "name": "app-patches"},
				},
				"templateResourceRefs": []any{
					map[string]any{
						"identifier": "Cfg",
						"resource":   map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "namespace": "tenant-a", "name": "tpl-src"},
					},
				},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Provisioned"},
				map[string]any{"featureID": "Helm", "status": "Provisioned"},
				map[string]any{"featureID": "Kustomize", "status": "Provisioned"},
			},
		},
	}}

	tenantRead := ScopeRead{Covers: func(ns string) bool { return ns == "tenant-a" }}
	d := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{summary}, tenantRead, DeliveryOptions{})
	if len(d.Targets) != 1 || d.Targets[0].Detail.State != StateDelivered || d.Targets[0].Detail.RolloutPosition != RolloutCurrent {
		t.Fatalf("namespaced Profile delivery = %+v, want StateDelivered + RolloutCurrent", d.Targets)
	}

	// DryRun with Conflict report must NOT be suppressed as previous spec.
	dryProfile := profile.DeepCopy()
	drySummary := summary.DeepCopy()
	_ = unstructured.SetNestedField(dryProfile.Object, "DryRun", "spec", "syncMode")
	_ = unstructured.SetNestedField(drySummary.Object, "DryRun", "spec", "clusterProfileSpec", "syncMode")
	_ = unstructured.SetNestedSlice(drySummary.Object, []any{
		map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": dryRunMessage},
		map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": dryRunMessage},
		map[string]any{"featureID": "Kustomize", "status": "Failed", "failureMessage": dryRunMessage},
	}, "status", "featureSummaries")
	report := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":      "p--tenant-app--sveltos--spoke-a",
			"namespace": "tenant-a",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "Profile", "name": "tenant-app", "uid": "prof-tenant-a"},
			},
		},
		"spec": map[string]any{"clusterNamespace": "tenant-a", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Conflict", "resource": map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "shared"}},
			},
		},
	}}

	dDry := ReadDeliveryWithOptions(dryProfile, []*unstructured.Unstructured{drySummary}, tenantRead, DeliveryOptions{
		Reports: []*unstructured.Unstructured{report},
	})
	if dDry.Targets[0].Detail.State != StateWouldConflict {
		t.Fatalf("dry-run namespaced Profile state = %q, want wouldConflict", dDry.Targets[0].Detail.State)
	}
	plan := ReadPlanWithOptions(dryProfile, report, drySummary, ReadPlanOptions{})
	if plan.Freshness != nil && plan.Freshness.Status == PlanFreshnessPreviousSpec {
		t.Fatalf("dry-run namespaced Profile plan freshness = %+v, want not previousSpec", plan.Freshness)
	}
	if plan.PreviewState != PlanPreviewWouldConflict || plan.ActionCounts == nil || plan.ActionCounts.Conflict != 1 {
		t.Fatalf("dry-run namespaced Profile plan = %+v, want wouldConflict with 1 conflict", plan)
	}

	// Real edit to a ref name still marks RolloutPrevious / plan.Previous.
	edited := profile.DeepCopy()
	_ = unstructured.SetNestedSlice(edited.Object, []any{
		map[string]any{"kind": "ConfigMap", "name": "app-cm-v2"},
	}, "spec", "policyRefs")
	dEdited := ReadDeliveryWithOptions(edited, []*unstructured.Unstructured{summary}, tenantRead, DeliveryOptions{})
	if dEdited.Targets[0].Detail.State != StatePrevious || dEdited.Targets[0].Detail.RolloutPosition != RolloutPrevious {
		t.Fatalf("edited namespaced Profile = %+v, want StatePrevious + RolloutPrevious", dEdited.Targets[0].Detail)
	}
}

func TestF2_PausedTargetsPendingFeaturesAndSummaryAnnotation(t *testing.T) {
	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "web", "uid": "cp-web"},
		"spec": map[string]any{
			"syncMode": "Continuous",
			"helmCharts": []any{
				map[string]any{"chartName": "example/web", "chartVersion": "2.0.0", "releaseName": "web", "releaseNamespace": "app"},
			},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}

	t.Run("paused cluster with status.pendingFeatures reports StatePaused instead of StateDelivered", func(t *testing.T) {
		summary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "web-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "web", "uid": "cp-web"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace":   "fleet",
				"clusterName":        "spoke-a",
				"clusterType":        "Sveltos",
				"clusterProfileSpec": profile.Object["spec"],
			},
			"status": map[string]any{
				"reconciliationSuspended": true,
				"suspensionReason":        "Cluster is paused",
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioned"},
				},
				"pendingFeatures": []any{
					map[string]any{
						"featureID": "Helm",
						"reason":    "ConfigurationChanged",
						"items": []any{
							map[string]any{"kind": "HelmChart", "namespace": "app", "name": "web", "change": "Changed", "detail": "chartVersion 1.0.0 -> 2.0.0"},
						},
					},
				},
			},
		}}

		d := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{summary}, fleetRead, DeliveryOptions{})
		if len(d.Targets) != 1 {
			t.Fatalf("targets = %d, want 1", len(d.Targets))
		}
		got := d.Targets[0]
		if got.Detail.State != StatePaused ||
			!strings.Contains(got.Detail.Reason, "Cluster is paused") || !strings.Contains(got.Detail.Reason, "Helm") {
			t.Fatalf("paused pending delivery = %+v", got.Detail)
		}

		facts := DescribeObject(summary)
		if facts == nil || facts.Summary == nil || facts.Summary.State != StatePaused {
			t.Fatalf("DescribeObject paused pending = %+v", facts)
		}
	})

	t.Run("paused cluster mid-provisioning with pending work classifies as StatePaused and keeps evidence", func(t *testing.T) {
		summary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "web-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "web", "uid": "cp-web"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "spoke-a",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode": "Continuous",
					"helmCharts": []any{
						map[string]any{"chartName": "example/web", "chartVersion": "1.0.0", "releaseName": "web", "releaseNamespace": "app"},
					},
				},
			},
			"status": map[string]any{
				"reconciliationSuspended": true,
				"suspensionReason":        "Cluster is paused",
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioning"},
				},
				"pendingFeatures": []any{
					map[string]any{"featureID": "Helm", "reason": "ConfigurationChanged"},
				},
			},
		}}

		d := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{summary}, fleetRead, DeliveryOptions{})
		if len(d.Targets) != 1 {
			t.Fatalf("targets = %d, want 1", len(d.Targets))
		}
		got := d.Targets[0].Detail
		if got.State != StatePaused {
			t.Fatalf("mid-provisioning paused state = %q, want %q (detail=%+v)", got.State, StatePaused, got)
		}
		if got.RolloutPosition != RolloutPrevious {
			t.Fatalf("mid-provisioning paused rolloutPosition = %q, want %q preserved as evidence", got.RolloutPosition, RolloutPrevious)
		}
		if len(got.Features) != 1 || got.Features[0].Status != "Provisioning" {
			t.Fatalf("mid-provisioning paused features = %+v, want Provisioning preserved", got.Features)
		}

		facts := DescribeObject(summary)
		if facts == nil || facts.Summary == nil || facts.Summary.State != StatePaused {
			t.Fatalf("DescribeObject mid-provisioning paused = %+v, want StatePaused", facts)
		}

		// CAPI pause annotation mid-provisioning (even before status.pendingFeatures is written) also classifies as Paused.
		annotated := summary.DeepCopy()
		annotated.SetAnnotations(map[string]string{CAPIPauseAnnotation: "true"})
		annotated.Object["status"] = map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioning"},
			},
		}
		dAnn := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{annotated}, fleetRead, DeliveryOptions{})
		if dAnn.Targets[0].Detail.State != StatePaused {
			t.Fatalf("CAPI-paused mid-provisioning state = %q, want %q", dAnn.Targets[0].Detail.State, StatePaused)
		}
		factsAnn := DescribeObject(annotated)
		if factsAnn == nil || factsAnn.Summary == nil || factsAnn.Summary.State != StatePaused {
			t.Fatalf("DescribeObject CAPI-paused mid-provisioning = %+v, want StatePaused", factsAnn)
		}
	})

	t.Run("newly created paused summary with empty featureSummaries reports StatePaused instead of StateUnknown", func(t *testing.T) {
		summary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "web-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "web", "uid": "cp-web"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace":   "fleet",
				"clusterName":        "spoke-a",
				"clusterType":        "Sveltos",
				"clusterProfileSpec": profile.Object["spec"],
			},
			"status": map[string]any{
				"reconciliationSuspended": true,
				"suspensionReason":        "Cluster is paused",
			},
		}}

		d := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{summary}, fleetRead, DeliveryOptions{})
		if d.Targets[0].Detail.State != StatePaused {
			t.Fatalf("new paused summary state = %q, want paused", d.Targets[0].Detail.State)
		}
	})

	t.Run("ClusterSummary pause annotation is cluster.x-k8s.io/paused, not profile.projectsveltos.io/paused", func(t *testing.T) {
		sumWithProfileAnn := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":        "web-sveltos-spoke-a",
				"namespace":   "fleet",
				"annotations": map[string]any{PauseAnnotation: "true"},
			},
		}}
		if isPaused(sumWithProfileAnn) {
			t.Fatal("isPaused(ClusterSummary with profile.projectsveltos.io/paused) = true, want false")
		}

		sumWithCAPIAnn := sumWithProfileAnn.DeepCopy()
		sumWithCAPIAnn.SetAnnotations(map[string]string{CAPIPauseAnnotation: "true"})
		if !isPaused(sumWithCAPIAnn) {
			t.Fatal("isPaused(ClusterSummary with cluster.x-k8s.io/paused) = false, want true")
		}
	})

	t.Run("edited paused ClusterProfile reports v1 targets as StatePrevious instead of StateDelivered", func(t *testing.T) {
		pausedProf := profile.DeepCopy()
		pausedProf.SetAnnotations(map[string]string{PauseAnnotation: "true"})
		v1Summary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "web-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "web", "uid": "cp-web"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "spoke-a",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode": "Continuous",
					"helmCharts": []any{
						map[string]any{"chartName": "example/web", "chartVersion": "1.0.0", "releaseName": "web", "releaseNamespace": "app"},
					},
				},
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioned"},
				},
			},
		}}

		d := ReadDeliveryWithOptions(pausedProf, []*unstructured.Unstructured{v1Summary}, fleetRead, DeliveryOptions{})
		if d.Targets[0].Detail.State != StatePrevious || d.Targets[0].Detail.RolloutPosition != RolloutPrevious {
			t.Fatalf("edited paused profile v1 summary = %+v, want StatePrevious + RolloutPrevious", d.Targets[0].Detail)
		}
	})
}

func TestF3_DryRunSelectorNarrowingDeletionPreview(t *testing.T) {
	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "dryrun-app", "uid": "cp-dry"},
		"spec": map[string]any{
			"syncMode": "DryRun",
			"policyRefs": []any{
				map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "app-cm"},
			},
		},
		"status": map[string]any{
			// Selector narrowed: spoke-b was dropped from matchingClusters.
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}

	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "dryrun-app-sveltos-spoke-a",
			"namespace": "fleet",
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-app", "uid": "cp-dry"},
			},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": profile.Object["spec"],
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": dryRunMessage},
			},
		},
	}}
	// Upstream clearClusterSummaryRefs keeps spoke-b's ClusterSummary alive with
	// cleared deployable refs and syncMode: DryRun.
	sumB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "dryrun-app-sveltos-spoke-b",
			"namespace": "fleet",
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-app", "uid": "cp-dry"},
			},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-b",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": dryRunMessage},
			},
		},
	}}

	repA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":      "dryrun-app--sveltos--spoke-a",
			"namespace": "fleet",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-app", "uid": "cp-dry"},
			},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "No Action", "resource": map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg"}},
			},
		},
	}}
	repB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":      "dryrun-app--sveltos--spoke-b",
			"namespace": "fleet",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-app", "uid": "cp-dry"},
			},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-b"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Delete", "resource": map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg"}},
			},
		},
	}}

	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:             "mgmt",
		Profile:             profile,
		Summaries:           []*unstructured.Unstructured{sumA, sumB},
		SummariesRead:       fleetRead,
		Reports:             []*unstructured.Unstructured{repA, repB},
		ReportsRead:         fleetRead,
		ReportsFullRead:     fleetRead,
		IncludeEvidence:     true,
		IncludePlanOverview: true,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail: %v", err)
	}
	if len(detail.Cleanup.Items) != 0 {
		t.Fatalf("DryRun removal preview leaked into Cleanup: %+v", detail.Cleanup.Items)
	}
	if len(detail.Targets.Items) != 1 || detail.Targets.Items[0].Ref.Name != "spoke-a" {
		t.Fatalf("Targets.Items = %+v, want [spoke-a] (dry-run removal preview belongs in RemovalPreviews)", detail.Targets.Items)
	}
	var spokeB *TargetDetail
	for i := range detail.RemovalPreviews.Items {
		if detail.RemovalPreviews.Items[i].Ref.Name == "spoke-b" {
			spokeB = &detail.RemovalPreviews.Items[i]
		}
	}
	if spokeB == nil || !spokeB.Unmatched || spokeB.State != StateDryRun || spokeB.Plan == nil ||
		(spokeB.Plan.Freshness != nil && spokeB.Plan.Freshness.Status == PlanFreshnessPreviousSpec) ||
		len(spokeB.Plan.Pending) != 0 || spokeB.Plan.Entries.Total != 1 ||
		spokeB.Plan.ActionCounts == nil || spokeB.Plan.ActionCounts.Delete != 1 ||
		len(spokeB.Plan.Entries.Items) != 1 || spokeB.Plan.Entries.Items[0].Action != "Delete" {
		t.Fatalf("spoke-b DryRun removal preview target = %+v", spokeB)
	}
	hasDeleteGroup := slices.ContainsFunc(detail.PlanOverview.Items, func(g PlanGroup) bool {
		return len(g.Targets.Items) == 1 && g.Targets.Items[0].Name == "spoke-b" &&
			len(g.Entries.Items) == 1 && g.Entries.Items[0].Action == "Delete" &&
			(g.Freshness == nil || g.Freshness.Status != PlanFreshnessPreviousSpec)
	})
	if !hasDeleteGroup {
		t.Fatalf("PlanOverview missing Delete group for spoke-b: %+v", detail.PlanOverview.Items)
	}

	// Window between clearClusterSummaryRefs and the DryRun report rewrite:
	// the existing ClusterReport still holds the prior Create plan. Target stays
	// in Plan (StateDryRun), and the report must be marked Previous rather than current.
	staleCreateRepB := repB.DeepCopy()
	staleCreateRepB.Object["status"] = map[string]any{
		"resourceReports": []any{
			map[string]any{"action": "Create", "resource": map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg"}},
		},
	}
	staleDetail, err := BuildProfileDetail(ProfileDetailInput{
		Context:             "mgmt",
		Profile:             profile,
		Summaries:           []*unstructured.Unstructured{sumA, sumB},
		SummariesRead:       fleetRead,
		Reports:             []*unstructured.Unstructured{repA, staleCreateRepB},
		ReportsRead:         fleetRead,
		ReportsFullRead:     fleetRead,
		IncludeEvidence:     true,
		IncludePlanOverview: true,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(stale report): %v", err)
	}
	var staleSpokeB *TargetDetail
	for i := range staleDetail.RemovalPreviews.Items {
		if staleDetail.RemovalPreviews.Items[i].Ref.Name == "spoke-b" {
			staleSpokeB = &staleDetail.RemovalPreviews.Items[i]
		}
	}
	if staleSpokeB == nil || !staleSpokeB.Unmatched || staleSpokeB.State != StateDryRun || staleSpokeB.Plan == nil ||
		staleSpokeB.Plan.Freshness == nil || staleSpokeB.Plan.Freshness.Status != PlanFreshnessPreviousSpec ||
		staleSpokeB.Plan.Freshness.Basis != PlanFreshnessBasisSpecCopyDiff {
		t.Fatalf("stale Create report during removal window = %+v, want StateDryRun + Plan.Freshness.Status=previousSpec", staleSpokeB)
	}
	hasStaleGroup := slices.ContainsFunc(staleDetail.PlanOverview.Items, func(g PlanGroup) bool {
		return len(g.Targets.Items) == 1 && g.Targets.Items[0].Name == "spoke-b" &&
			g.Freshness != nil && g.Freshness.Status == PlanFreshnessPreviousSpec
	})
	if !hasStaleGroup {
		t.Fatalf("PlanOverview did not mark stale Create report as previousSpec: %+v", staleDetail.PlanOverview.Items)
	}

	// Empty report after clearClusterSummaryRefs has no upstream freshness metadata,
	// so it remains pending/unverified rather than reporting "No changes reported".
	emptyRepB := repB.DeepCopy()
	emptyRepB.Object["status"] = map[string]any{}
	emptyPlan := ReadPlanWithOptions(profile, emptyRepB, sumB, ReadPlanOptions{Detail: PlanDetailFull})
	if emptyPlan.Summary != "Plan pending" {
		t.Fatalf("empty removal report summary = %q, want %q", emptyPlan.Summary, "Plan pending")
	}
}

func TestF6_DriftReconciledIgnoresCrossClusterClockSkewAndChecksHelmNeedsRedeploy(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 10, 0, 0, time.UTC)
	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "helm-drift", "uid": "cp-hd"},
		"spec": map[string]any{
			"syncMode": "ContinuousWithDriftDetection",
			"helmCharts": []any{
				map[string]any{"chartName": "example/app", "chartVersion": "1.0.0", "releaseName": "app", "releaseNamespace": "app"},
			},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}

	mkSummary := func(needsRedeploy bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "helm-drift-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "helm-drift", "uid": "cp-hd"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace":   "fleet",
				"clusterName":        "spoke-a",
				"clusterType":        "Sveltos",
				"clusterProfileSpec": profile.Object["spec"],
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{
						"featureID":       "Helm",
						"status":          "Provisioned",
						"lastAppliedTime": "2026-12-06T12:00:00Z", // mgmt clock behind spoke clock
						"driftHistory": map[string]any{
							"lastDetectedTime": "2026-12-06T12:00:10Z", // spoke clock 10s ahead
							"resources": []any{
								map[string]any{"kind": "Deployment", "namespace": "app", "name": "web", "detectedTime": "2026-12-06T12:00:10Z"},
							},
						},
					},
				},
				"helmReleaseSummaries": []any{
					map[string]any{
						"releaseNamespace": "app",
						"releaseName":      "app",
						"status":           "Managing",
						"needsRedeploy":    needsRedeploy,
					},
				},
			},
		}}
	}

	// Spoke clock ahead of mgmt clock, Provisioned + needsRedeploy=false -> reconciled.
	reconciledSum := mkSummary(false)
	dOK := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{reconciledSum}, fleetRead, DeliveryOptions{})
	if !slices.ContainsFunc(dOK.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(dOK, ScopeRead{}).DriftTargets != 0 || !dOK.Targets[0].Detail.DriftReconciled {
		t.Fatalf("clock-skewed reconciled drift = hasDrift:%v driftTargets:%d target:%+v", slices.ContainsFunc(dOK.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(dOK, ScopeRead{}).DriftTargets, dOK.Targets[0].Detail)
	}
	if issues := EvaluateObjectIssuesRedacted(reconciledSum, now, nil); len(issues) != 0 {
		t.Fatalf("clock-skewed reconciled drift raised issue: %+v", issues)
	}

	// Provisioned Helm with needsRedeploy=true -> NOT reconciled yet.
	pendingRedeploySum := mkSummary(true)
	dPending := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{pendingRedeploySum}, fleetRead, DeliveryOptions{})
	if !slices.ContainsFunc(dPending.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(dPending, ScopeRead{}).DriftTargets != 1 || dPending.Targets[0].Detail.DriftReconciled {
		t.Fatalf("Helm needsRedeploy=true = hasDrift:%v driftTargets:%d target:%+v", slices.ContainsFunc(dPending.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(dPending, ScopeRead{}).DriftTargets, dPending.Targets[0].Detail)
	}
	if issues := EvaluateObjectIssuesRedacted(pendingRedeploySum, now, nil); len(issues) != 1 || issues[0].Reason != "SveltosDriftDetected" {
		t.Fatalf("Helm needsRedeploy=true issues = %+v, want SveltosDriftDetected", issues)
	}
}

func TestF7_HaltedRolloutIncludesHelmConflictAndMultiChartConflict(t *testing.T) {
	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "conflict-rollout", "uid": "cp-cr"},
		"spec": map[string]any{
			"syncMode":           "Continuous",
			"maxUpdate":          int64(1),
			"continueOnConflict": true,
			"helmCharts": []any{
				map[string]any{"chartName": "example/a", "chartVersion": "1.0.0", "releaseName": "rel-a", "releaseNamespace": "app"},
				map[string]any{"chartName": "example/b", "chartVersion": "1.0.0", "releaseName": "rel-b", "releaseNamespace": "app"},
			},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		},
	}}

	// Multi-chart continueOnConflict: true produces newline-concatenated conflict messages.
	summaryA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "conflict-rollout-sveltos-spoke-a",
			"namespace": "fleet",
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "conflict-rollout", "uid": "cp-cr"},
			},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": profile.Object["spec"],
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{
					"featureID": "Helm",
					"status":    "FailedNonRetriable",
					"failureMessage": "cannot manage chart app/rel-a. ClusterSummary other-sveltos-spoke-a managing it.\n" +
						"cannot manage chart app/rel-b. ClusterSummary other-sveltos-spoke-a managing it.\n",
				},
			},
			"helmReleaseSummaries": []any{
				map[string]any{
					"releaseNamespace": "app",
					"releaseName":      "rel-a",
					"status":           "Conflict",
					"conflictMessage":  "ClusterSummary other-sveltos-spoke-a managing it",
				},
				map[string]any{
					"releaseNamespace": "app",
					"releaseName":      "rel-b",
					"status":           "Conflict",
					"conflictMessage":  "ClusterSummary other-sveltos-spoke-a managing it",
				},
			},
		},
	}}

	regs := []*unstructured.Unstructured{
		makeReadySveltosCluster("fleet", "spoke-a", true, false),
		makeReadySveltosCluster("fleet", "spoke-b", true, false),
	}

	d := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{summaryA}, fleetRead, DeliveryOptions{
		Registrations: regs,
	})
	if len(d.Targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(d.Targets))
	}
	if d.Targets[0].Detail.Ref.Name != "spoke-a" || d.Targets[0].Detail.State != StateConflict {
		t.Fatalf("multi-chart Helm conflict target = %+v, want StateConflict", d.Targets[0].Detail)
	}
	if len(d.RolloutHaltedBy) != 1 || d.RolloutHaltedBy[0].Name != "spoke-a" {
		t.Fatalf("RolloutHaltedBy = %+v, want [spoke-a]", d.RolloutHaltedBy)
	}
	if d.Targets[1].Detail.Ref.Name != "spoke-b" || d.Targets[1].Detail.State != StateWaiting ||
		d.Targets[1].Detail.Reason != "Waiting for a rollout slot: the update on spoke-a has a conflict" {
		t.Fatalf("waiting target behind conflict = %+v", d.Targets[1].Detail)
	}
}
