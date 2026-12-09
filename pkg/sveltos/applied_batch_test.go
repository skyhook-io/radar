package sveltos

import (
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestResolveAppliedBatch_EKSFixtureAndGroupScopedRevision(t *testing.T) {
	cps, ps, sums, clusters, configs, _ := loadFullEKSFixture(t)
	allRead := ScopeRead{
		Complete: true,
		Covers:   func(ns string) bool { return ns != "" },
	}

	spokeA := findByName(t, clusters, "spoke-a")
	podinfo := findByName(t, cps, "podinfo")
	guardrails := findByName(t, cps, "platform-guardrails")
	dryRun := findByName(t, cps, "podinfo-upgrade-preview")

	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: spokeA.GetNamespace(), Name: spokeA.GetName()}

	baseIn := AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: podinfo.GetName(), UID: string(podinfo.GetUID())}},
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: guardrails.GetName(), UID: string(guardrails.GetUID())}},
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: dryRun.GetName(), UID: string(dryRun.GetUID())}},
		},
		IncludeDisplayMeta:  false,
		ClusterProfiles:     cps,
		Profiles:            ps,
		Summaries:           sums,
		SummariesRead:       allRead,
		SveltosClusters:     clusters,
		SveltosClustersRead: allRead,
		Configurations:      configs,
		ConfigurationsRead:  allRead,
	}

	res := ResolveAppliedBatch(baseIn)
	if len(res.Items) != 3 || res.HasMore {
		t.Fatalf("got %d items (hasMore=%v), want 3/false", len(res.Items), res.HasMore)
	}

	byProf := map[string]AppliedBatchItem{}
	for _, it := range res.Items {
		byProf[it.Profile.Name] = it
	}

	pi := byProf["podinfo"]
	if pi.OwnerBinding != OwnerBindingBound || pi.HealthEligibility != HealthEligibilityEligible || pi.CollectionState != AppliedStateRecorded {
		t.Fatalf("podinfo item = %+v", pi)
	}
	if !strings.HasPrefix(pi.EvidenceRevision, "ev:") || len(pi.EvidenceRevision) != 19 {
		t.Fatalf("unexpected evidenceRevision %q", pi.EvidenceRevision)
	}
	if len(pi.Charts) != 1 || pi.Charts[0].StorageNamespace != "podinfo" || pi.Charts[0].RepoURL != "" {
		t.Fatalf("podinfo charts (includeDisplayMeta=false) = %+v", pi.Charts)
	}
	if pi.Coverage.Status != "complete" {
		t.Fatalf("podinfo coverage = %+v, want complete", pi.Coverage)
	}

	gr := byProf["platform-guardrails"]
	if gr.OwnerBinding != OwnerBindingBound || gr.HealthEligibility != HealthEligibilityEligible || len(gr.Resources) != 2 {
		t.Fatalf("guardrails item = %+v", gr)
	}
	if gr.Resources[0].DeploymentType != "Remote" {
		t.Fatalf("guardrails deploymentType = %q, want Remote", gr.Resources[0].DeploymentType)
	}

	dr := byProf["podinfo-upgrade-preview"]
	if dr.HealthEligibility != HealthEligibilityDryRun {
		t.Fatalf("dry-run eligibility = %q, want dryRun", dr.HealthEligibility)
	}

	// Mutating a sibling profile group AND bumping ClusterConfiguration.resourceVersion
	// must NOT invalidate podinfo's group-scoped evidenceRevision.
	mutConfigs := make([]*unstructured.Unstructured, len(configs))
	for i, c := range configs {
		cp := c.DeepCopy()
		if cp.GetName() == "sveltos--spoke-a" {
			cp.SetResourceVersion("999999")
			cprs, _, _ := unstructured.NestedSlice(cp.Object, "status", "clusterProfileResources")
			for j, raw := range cprs {
				m, ok := raw.(map[string]any)
				if ok && nestedString(m, "clusterProfileName") == "platform-guardrails" {
					m["Features"] = []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "changed"},
							},
						},
					}
					cprs[j] = m
				}
			}
			_ = unstructured.SetNestedSlice(cp.Object, cprs, "status", "clusterProfileResources")
		}
		mutConfigs[i] = cp
	}
	mutIn := baseIn
	mutIn.Configurations = mutConfigs
	mutIn.IncludeDisplayMeta = true
	mutRes := ResolveAppliedBatch(mutIn)
	mutByProf := map[string]AppliedBatchItem{}
	for _, it := range mutRes.Items {
		mutByProf[it.Profile.Name] = it
	}
	if mutByProf["podinfo"].EvidenceRevision != pi.EvidenceRevision {
		t.Fatalf("sibling edit + config RV bump changed podinfo evidenceRevision: %q -> %q", pi.EvidenceRevision, mutByProf["podinfo"].EvidenceRevision)
	}
	if mutByProf["podinfo"].Charts[0].RepoURL == "" {
		t.Fatalf("includeDisplayMeta=true should include repoURL")
	}
	if mutByProf["platform-guardrails"].EvidenceRevision == gr.EvidenceRevision {
		t.Fatalf("editing platform-guardrails group must change its evidenceRevision")
	}
}

func TestResolveAppliedBatch_OwnerBindingAndStorageNamespaceAndDefaults(t *testing.T) {
	allRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}

	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "sveltos--prod-eks",
			"uid":       "cfg-1",
			"labels": map[string]any{
				"projectsveltos.io/cluster-name": "prod-eks",
				"projectsveltos.io/cluster-type": "Sveltos",
			},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "multi-owner", "uid": "uid-a"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "multi-owner", "uid": "uid-b"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "bound-chart", "uid": "uid-chart"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "mismatch-prof", "uid": "uid-old"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "name-only",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								// Missing deploymentType must default to Remote.
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "web"},
							},
						},
					},
				},
				map[string]any{
					"clusterProfileName": "multi-owner",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "multi"},
							},
						},
					},
				},
				map[string]any{
					"clusterProfileName": "bound-chart",
					"Features": []any{
						map[string]any{
							"featureID": "Helm",
							"charts": []any{
								// Empty namespace -> storageNamespaceMissing: true + partial coverage.
								map[string]any{"releaseName": "broken-ns", "chartVersion": "1.0.0"},
							},
						},
					},
				},
				map[string]any{
					"clusterProfileName": "mismatch-prof",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "secret-leak"},
							},
						},
					},
				},
			},
		},
	}}

	res := ResolveAppliedBatch(AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "name-only", UID: "uid-name-only"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "multi-owner", UID: "uid-a"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "bound-chart", UID: "uid-chart"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "mismatch-prof", UID: "uid-new"}},
			{Target: tk, TargetUID: "sc-wrong-uid", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "bound-chart", UID: "uid-chart"}},
		},
		SummariesRead:       allRead,
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
	})

	byKey := map[string]AppliedBatchItem{}
	for _, it := range res.Items {
		byKey[it.Profile.Name+"|"+it.Target.UID] = it
	}

	no := byKey["name-only|sc-eks-1"]
	if no.OwnerBinding != OwnerBindingUnverified || len(no.Resources) != 1 || no.Resources[0].DeploymentType != "Remote" {
		t.Fatalf("name-only = %+v", no)
	}

	mo := byKey["multi-owner|sc-eks-1"]
	if mo.OwnerBinding != OwnerBindingUnverified {
		t.Fatalf("multi-owner must stay unverified, got %+v", mo)
	}

	bc := byKey["bound-chart|sc-eks-1"]
	if bc.OwnerBinding != OwnerBindingBound || len(bc.Charts) != 1 || !bc.Charts[0].StorageNamespaceMissing || bc.Charts[0].StorageNamespace != "" {
		t.Fatalf("bound-chart = %+v", bc)
	}
	if bc.Coverage.Status != "partial" || len(bc.Coverage.IncompleteReasons) != 1 || bc.Coverage.IncompleteReasons[0] != "storage_namespace_missing" {
		t.Fatalf("bound-chart coverage = %+v", bc.Coverage)
	}

	mm := byKey["mismatch-prof|sc-eks-1"]
	if mm.OwnerBinding != OwnerBindingMismatch || mm.CollectionState != AppliedStateOwnerMismatch || len(mm.Resources) != 0 {
		t.Fatalf("mismatch-prof = %+v", mm)
	}

	regMM := byKey["bound-chart|sc-wrong-uid"]
	if regMM.OwnerBinding != OwnerBindingMismatch || regMM.CollectionState != AppliedStateOwnerMismatch || len(regMM.Charts) != 0 {
		t.Fatalf("reg mismatch = %+v", regMM)
	}
}

func TestResolveAppliedBatch_InPairContinuationAndUnavailable(t *testing.T) {
	allRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}

	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "sveltos--prod-eks",
			"uid":       "cfg-1",
			"labels": map[string]any{
				"projectsveltos.io/cluster-name": "prod-eks",
				"projectsveltos.io/cluster-type": "Sveltos",
			},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "big", "uid": "uid-big"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "big",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "ns", "name": "d1"},
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "ns", "name": "d2"},
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "ns", "name": "d3"},
							},
						},
						map[string]any{
							"featureID": "Helm",
							"charts": []any{
								map[string]any{"namespace": "ns", "releaseName": "c1", "chartVersion": "1.0.0"},
								map[string]any{"namespace": "ns", "releaseName": "c2", "chartVersion": "1.0.0"},
							},
						},
					},
				},
			},
		},
	}}

	in := AppliedBatchInput{
		Pairs:                   []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "big", UID: "uid-big"}}},
		SummariesRead:           allRead,
		SveltosClusters:         []*unstructured.Unstructured{reg},
		SveltosClustersRead:     allRead,
		Configurations:          []*unstructured.Unstructured{cfg},
		ConfigurationsRead:      allRead,
		MaxResourcesPerPageItem: 2,
		MaxChartsPerPageItem:    1,
	}

	// Page 1: 2 resources, pairHasMore=true
	p1 := ResolveAppliedBatch(in)
	if !p1.HasMore || len(p1.Items) != 1 || !p1.Items[0].PairHasMore || len(p1.Items[0].Resources) != 2 || len(p1.Items[0].Charts) != 0 || p1.NextItemOffset != 2 {
		t.Fatalf("page 1 = %+v", p1)
	}

	// Page 2: 1 remaining resource + 1 chart, pairHasMore=true (1 chart left)
	in.StartPairKey = p1.NextPairKey
	in.StartItemOffset = p1.NextItemOffset
	p2 := ResolveAppliedBatch(in)
	if !p2.HasMore || len(p2.Items) != 1 || !p2.Items[0].PairHasMore || len(p2.Items[0].Resources) != 1 || len(p2.Items[0].Charts) != 1 || p2.NextItemOffset != 4 {
		t.Fatalf("page 2 = %+v", p2)
	}

	// Page 3: final chart, pairHasMore=false, hasMore=false
	in.StartPairKey = p2.NextPairKey
	in.StartItemOffset = p2.NextItemOffset
	p3 := ResolveAppliedBatch(in)
	if p3.HasMore || len(p3.Items) != 1 || p3.Items[0].PairHasMore || len(p3.Items[0].Resources) != 0 || len(p3.Items[0].Charts) != 1 {
		t.Fatalf("page 3 = %+v", p3)
	}

	// Unavailable namespace produces collectionState=unavailable + partial coverage.
	unavail := ResolveAppliedBatch(AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "big", UID: "uid-big"}}},
		ConfigurationsRead: ScopeRead{
			Covers:  func(string) bool { return false },
			GapCode: func(string) readreason.Code { return readreason.UserForbidden },
		},
		ConfigurationsCoverage: &resourceapi.Coverage{
			Status: resourceapi.CoveragePartial,
			Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden}},
		},
	})
	if len(unavail.Items) != 1 || unavail.Items[0].CollectionState != AppliedStateUnavailable || unavail.Items[0].UnavailableCode != readreason.UserForbidden || unavail.Items[0].Coverage.Status != "partial" {
		t.Fatalf("unavailable = %+v", unavail.Items)
	}
}
