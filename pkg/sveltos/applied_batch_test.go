package sveltos

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestResolveAppliedBatch_EKSFixtureGroupRevisionAndRepoURLRedaction(t *testing.T) {
	cps, ps, sums, clusters, configs, _ := loadFullEKSFixture(t)
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	spokeA := findByName(t, clusters, "spoke-a")
	podinfo := findByName(t, cps, "podinfo")
	guardrails := findByName(t, cps, "platform-guardrails")
	dryRun := findByName(t, cps, "podinfo-upgrade-preview")
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: spokeA.GetNamespace(), Name: spokeA.GetName()}

	// Inject a credential-bearing repoURL on podinfo's chart to verify BOTH
	// ResolveAppliedBatch and existing applied detail redact it.
	secretRepoURL := "https://deploy:s3cr3t-pass@charts.example.com/podinfo"
	credConfigs := make([]*unstructured.Unstructured, len(configs))
	for i, c := range configs {
		cp := c.DeepCopy()
		if cp.GetName() == "sveltos--spoke-a" {
			cprs, _, _ := unstructured.NestedSlice(cp.Object, "status", "clusterProfileResources")
			for j, raw := range cprs {
				m, _ := raw.(map[string]any)
				if nestedString(m, "clusterProfileName") == "podinfo" {
					feats := nestedSlice(m, "Features")
					for _, rf := range feats {
						fm, _ := rf.(map[string]any)
						for _, rc := range nestedSlice(fm, "charts") {
							if cm, ok := rc.(map[string]any); ok {
								cm["repoURL"] = secretRepoURL
							}
						}
					}
					cprs[j] = m
				}
			}
			_ = unstructured.SetNestedSlice(cp.Object, cprs, "status", "clusterProfileResources")
		}
		credConfigs[i] = cp
	}

	// Verify existing applied detail path redacts credential-bearing repoURL even with redact==nil.
	var spokeACfg *unstructured.Unstructured
	for _, c := range credConfigs {
		if c.GetName() == "sveltos--spoke-a" {
			spokeACfg = c
		}
	}
	grp, st := ResolveAppliedForProfile(spokeACfg, podinfo)
	ev, _ := boundAppliedEvidence(grp, st, 100, 100, nil)
	if len(ev.Charts) != 1 || strings.Contains(ev.Charts[0].RepoURL, "s3cr3t-pass") || !strings.Contains(ev.Charts[0].RepoURL, "[REDACTED]") {
		t.Fatalf("existing applied detail leaked repoURL credential: %+v", ev.Charts)
	}

	baseIn := AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: podinfo.GetName(), UID: string(podinfo.GetUID())}},
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: guardrails.GetName(), UID: string(guardrails.GetUID())}},
			{Target: tk, TargetUID: string(spokeA.GetUID()), Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: dryRun.GetName(), UID: string(dryRun.GetUID())}},
		},

		ClusterProfiles:     cps,
		ClusterProfilesRead: allRead,
		Profiles:            ps,
		ProfilesRead:        allRead,
		Summaries:           sums,
		SummariesRead:       allRead,
		SveltosClusters:     clusters,
		SveltosClustersRead: allRead,
		Configurations:      credConfigs,
		ConfigurationsRead:  allRead,
	}

	res := ResolveAppliedBatch(baseIn)
	byProf := map[string]AppliedBatchItem{}
	for _, it := range res.Items {
		byProf[it.Profile.Name] = it
	}
	pi := byProf["podinfo"]
	if pi.OwnerBinding != OwnerBindingBound || pi.HealthEligibility != HealthEligibilityEligible || len(pi.Charts) != 1 {
		t.Fatalf("podinfo = %+v", pi)
	}
	if byProf["podinfo-upgrade-preview"].HealthEligibility != HealthEligibilityDryRun {
		t.Fatalf("dry-run eligibility = %+v", byProf["podinfo-upgrade-preview"])
	}

	// Mutating sibling group + bumping RV:
	// podinfo evidenceRevision MUST stay identical.
	mutConfigs := make([]*unstructured.Unstructured, len(credConfigs))
	for i, c := range credConfigs {
		cp := c.DeepCopy()
		if cp.GetName() == "sveltos--spoke-a" {
			cp.SetResourceVersion("999999")
			cprs, _, _ := unstructured.NestedSlice(cp.Object, "status", "clusterProfileResources")
			for j, raw := range cprs {
				m, _ := raw.(map[string]any)
				if nestedString(m, "clusterProfileName") == "platform-guardrails" {
					m["Features"] = []any{map[string]any{
						"featureID": "Resources",
						"resources": []any{map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "changed"}},
					}}
					cprs[j] = m
				}
			}
			_ = unstructured.SetNestedSlice(cp.Object, cprs, "status", "clusterProfileResources")
		}
		mutConfigs[i] = cp
	}
	mutIn := baseIn
	mutIn.Configurations = mutConfigs
	mutRes := ResolveAppliedBatch(mutIn)
	mutByProf := map[string]AppliedBatchItem{}
	for _, it := range mutRes.Items {
		mutByProf[it.Profile.Name] = it
	}
	if mutByProf["podinfo"].EvidenceRevision != pi.EvidenceRevision {
		t.Fatalf("sibling edit + RV bump changed podinfo evidenceRevision: %q -> %q", pi.EvidenceRevision, mutByProf["podinfo"].EvidenceRevision)
	}
	wire, err := json.Marshal(mutRes.Items)
	if err != nil || strings.Contains(string(wire), "repoURL") || strings.Contains(string(wire), "s3cr3t-pass") {
		t.Fatalf("applied batch serialized repository metadata: %s, err=%v", wire, err)
	}
}

func TestResolveAppliedBatch_EligibilityAmbiguityAndBindingRules(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	mkCP := func(name, uid, syncMode string, deleting bool) *unstructured.Unstructured {
		meta := map[string]any{"name": name, "uid": uid}
		if deleting {
			meta["deletionTimestamp"] = "2026-12-08T18:00:00Z"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": meta,
			"spec":     map[string]any{"syncMode": syncMode},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
				},
			},
		}}
	}
	mkSum := func(name, ownerName, ownerUID, featureStatus, lastApplied string) *unstructured.Unstructured {
		fs := map[string]any{"featureID": "Resources", "status": featureStatus}
		if lastApplied != "" {
			fs["lastAppliedTime"] = lastApplied
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "fleet", "name": name, "uid": "sum-" + name,
				"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": ownerName, "uid": ownerUID}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks", "clusterType": "Sveltos"},
			"status": map[string]any{"featureSummaries": []any{fs}},
		}}
	}

	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod-eks", "uid": "cfg-1",
			"labels": map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "ambig", "uid": "uid-1"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "ambig", "uid": "uid-2"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "recreated", "uid": "uid-old"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "recorded", "uid": "uid-rec"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{"clusterProfileName": "ambig", "Features": []any{map[string]any{"featureID": "Resources", "resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "a"}}}}},
				map[string]any{"clusterProfileName": "recreated", "Features": []any{map[string]any{"featureID": "Resources", "resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "r"}}}}},
				map[string]any{"clusterProfileName": "recorded", "Features": []any{map[string]any{"featureID": "Helm", "charts": []any{map[string]any{"releaseName": "no-ns", "chartVersion": "1.0"}}}}},
			},
		},
	}}

	cps := []*unstructured.Unstructured{
		mkCP("prov", "uid-prov", "Continuous", false),
		mkCP("fail1", "uid-fail1", "Continuous", false),
		mkCP("clean", "uid-clean", "Continuous", true),
		mkCP("ambig", "uid-outside", "Continuous", false),
		mkCP("recreated", "uid-new", "Continuous", false),
		mkCP("recorded", "uid-rec", "Continuous", false),
	}
	sums := []*unstructured.Unstructured{
		mkSum("s-prov", "prov", "uid-prov", "Provisioning", ""),
		mkSum("s-fail1", "fail1", "uid-fail1", "Failed", ""),
	}

	res := ResolveAppliedBatch(AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "prov", UID: "uid-prov"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "fail1", UID: "uid-fail1"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "clean", UID: "uid-clean"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "absent-prof", UID: "uid-ghost"}},
			{Target: tk, TargetUID: "", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "recorded", UID: "uid-rec"}}, // omitted TargetUID cannot bind
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "ambig", UID: "uid-outside"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "recreated", UID: "uid-new"}},
		},
		ClusterProfiles:     cps,
		ClusterProfilesRead: allRead,
		Summaries:           sums,
		SummariesRead:       allRead,
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
	})

	byName := map[string]AppliedBatchItem{}
	for _, it := range res.Items {
		byName[it.Profile.Name] = it
	}
	if byName["prov"].HealthEligibility != HealthEligibilityNotDeployed {
		t.Fatalf("initial Provisioning without timestamp must be notDeployed, got %+v", byName["prov"])
	}
	if byName["fail1"].HealthEligibility != HealthEligibilityNotDeployed {
		t.Fatalf("first-attempt Failed without timestamp must be notDeployed, got %+v", byName["fail1"])
	}
	if byName["clean"].HealthEligibility != HealthEligibilityCleaning {
		t.Fatalf("deleting profile must be cleaning, got %+v", byName["clean"])
	}
	if byName["absent-prof"].OwnerBinding != OwnerBindingUnverified {
		t.Fatalf("absent profile empty pair must stay unverified, got %+v", byName["absent-prof"])
	}
	if byName["recorded"].OwnerBinding != OwnerBindingUnverified {
		t.Fatalf("omitted registration UID must never bind, got %+v", byName["recorded"])
	}
	if byName["ambig"].OwnerBinding != OwnerBindingUnverified || byName["ambig"].AppliedState != AppliedStateRecorded {
		t.Fatalf("multiple same-name ownerRefs must be unverified (not mismatch), got %+v", byName["ambig"])
	}
	if byName["recreated"].OwnerBinding != OwnerBindingMismatch || byName["recreated"].AppliedState != AppliedStateOwnerMismatch || byName["recreated"].HealthEligibility != HealthEligibilityUnknown || len(byName["recreated"].Resources) != 0 {
		t.Fatalf("recreated profile UID mismatch got %+v", byName["recreated"])
	}

	// Unreadable summaries prevent attesting eligible on a recorded group and record summaries_unavailable.
	noSum := ResolveAppliedBatch(AppliedBatchInput{
		Pairs:               []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "recorded", UID: "uid-rec"}}},
		ClusterProfiles:     cps,
		ClusterProfilesRead: allRead,
		SummariesRead:       ScopeRead{Covers: func(string) bool { return false }},
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
	})
	if len(noSum.Items) != 1 || noSum.Items[0].HealthEligibility != HealthEligibilityUnknown || noSum.Items[0].Coverage.ReadGaps["clustersummaries"] != readreason.ReadError {
		t.Fatalf("unreadable summaries must block eligible and mark summaries_unavailable, got %+v", noSum.Items)
	}
}

func TestResolveAppliedBatch_ByteCapChartOnlyAndOversizedUnitAdvance(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod-eks", "uid": "cfg-1",
			"labels": map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "p1-charts", "uid": "u1"},
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "p2-next", "uid": "u2"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "p1-charts",
					"Features": []any{map[string]any{
						"featureID": "Helm",
						"charts": []any{
							map[string]any{"namespace": "ns", "releaseName": "chart-a-" + strings.Repeat("a", 230), "chartVersion": "1.0.0"},
							map[string]any{"namespace": "ns", "releaseName": "chart-b-" + strings.Repeat("b", 230), "chartVersion": "1.0.0"},
						},
					}},
				},
				map[string]any{
					"clusterProfileName": "p2-next",
					"Features": []any{map[string]any{
						"featureID": "Resources",
						"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "ns", "name": "d1"}},
					}},
				},
			},
		},
	}}

	in := AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "p1-charts", UID: "u1"}},
			{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "p2-next", UID: "u2"}},
		},

		ClusterProfilesRead: allRead,
		SummariesRead:       allRead,
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
		ByteBudget:          950, // fits 1 chart at a time, NOT 2 charts
	}

	// Page 1: whole-pair budget caps p1-charts to 1 chart with pair_truncated, and advances to p2-next without splicing p1 across pages.
	p1 := ResolveAppliedBatch(in)
	raw1, _ := json.Marshal(p1.Items)
	if len(raw1) > in.ByteBudget {
		t.Fatalf("page 1 exceeded byteBudget: %d > %d", len(raw1), in.ByteBudget)
	}
	if !p1.HasMore || len(p1.Items) != 1 || p1.Items[0].Profile.Name != "p1-charts" || len(p1.Items[0].Charts) != 1 || p1.Items[0].ChartsTotal != 2 {
		t.Fatalf("chart-only page 1 = %+v", p1)
	}
	if p1.Items[0].Coverage.Status != "partial" || p1.Items[0].Coverage.Clipping != AppliedPairTruncated {
		t.Fatalf("truncated pair must be partial with pair_truncated: %+v", p1.Items[0].Coverage)
	}

	// Page 2: advances directly to p2-next (whole pair, never splits p1 across pages).
	in.AfterPairKey = p1.LastPairKey
	p2 := ResolveAppliedBatch(in)
	if len(p2.Items) != 1 || p2.Items[0].Profile.Name != "p2-next" || p2.HasMore || p2.Items[0].Coverage.Status != "complete" {
		t.Fatalf("page 2 = %+v", p2)
	}

	// Oversized single unit (budget too small for even 1 chart, fits metadata) emits coded partial item_too_large and advances to p2-next.
	in.AfterPairKey = ""
	in.ByteBudget = 600
	over := ResolveAppliedBatch(in)
	if len(over.Items) != 1 || over.Items[0].Coverage.Clipping != AppliedItemTooLarge || !over.HasMore || over.LastPairKey == "" {
		t.Fatalf("oversized single unit must emit item_too_large and advance, got %+v", over)
	}
	in.AfterPairKey = over.LastPairKey
	in.ByteBudget = 950
	afterOver := ResolveAppliedBatch(in)
	if len(afterOver.Items) != 1 || afterOver.Items[0].Profile.Name != "p2-next" || afterOver.HasMore {
		t.Fatalf("page after oversized unit = %+v, want p2-next", afterOver)
	}

	// Unavailable namespace produces appliedState=unavailable + partial coverage.
	unavail := ResolveAppliedBatch(AppliedBatchInput{
		Pairs: []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "p1-charts", UID: "u1"}}},
		ConfigurationsRead: ScopeRead{
			Covers:  func(string) bool { return false },
			GapCode: func(string) readreason.Code { return readreason.UserForbidden },
		},
		ConfigurationsCoverage: &resourceapi.Coverage{
			Status: resourceapi.CoveragePartial,
			Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden}},
		},
	})
	if len(unavail.Items) != 1 || unavail.Items[0].AppliedState != AppliedStateUnavailable || unavail.Items[0].HealthEligibility != HealthEligibilityUnknown || unavail.Items[0].UnavailableCode != readreason.UserForbidden || unavail.Items[0].Coverage.ReadGaps["clusterconfigurations"] != readreason.UserForbidden {
		t.Fatalf("unavailable = %+v", unavail.Items)
	}
}

func TestTargetHealthEligibility_RollupAndAppliedParity(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	noneRead := ScopeRead{Covers: func(string) bool { return false }}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}
	targetRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	mkCP := func(name, uid, syncMode string, paused, deleting bool) *unstructured.Unstructured {
		meta := map[string]any{"name": name, "uid": uid}
		if paused {
			meta["annotations"] = map[string]any{PauseAnnotation: "true"}
		}
		if deleting {
			meta["deletionTimestamp"] = "2026-12-08T18:00:00Z"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": meta,
			"spec":     map[string]any{"syncMode": syncMode, "policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": name}}},
			"status":   map[string]any{"matchingClusters": []any{targetRef}},
		}}
	}
	mkSum := func(name, ownerName, ownerUID, syncMode, featStatus, lastApplied string) *unstructured.Unstructured {
		fs := map[string]any{"featureID": "Resources", "status": featStatus}
		if lastApplied != "" {
			fs["lastAppliedTime"] = lastApplied
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "fleet", "name": name, "uid": "sum-" + ownerUID,
				"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": ownerName, "uid": ownerUID}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet", "clusterName": "prod-eks", "clusterType": "Sveltos",
				"clusterProfileSpec": map[string]any{"syncMode": syncMode},
			},
			"status": map[string]any{"featureSummaries": []any{fs}},
		}}
	}

	cases := []struct {
		name           string
		syncMode       string
		paused         bool
		deleting       bool
		featStatus     string
		lastApplied    string
		helmManaging   bool
		cfgResources   []any
		noSummary      bool
		wantBoardCount int
		wantAppElig    HealthEligibility
		wantAppLast    string
		unreadSum      bool
	}{
		{name: "init-prov", syncMode: "Continuous", featStatus: "Provisioning", wantBoardCount: 0, wantAppElig: HealthEligibilityNotDeployed},
		{name: "precreated-empty-group", syncMode: "Continuous", noSummary: true, cfgResources: []any{}, wantBoardCount: 0, wantAppElig: HealthEligibilityNotDeployed},
		{name: "fail-first-with-timestamp", syncMode: "Continuous", featStatus: "Failed", lastApplied: "2026-12-08T17:00:00Z", wantBoardCount: 0, wantAppElig: HealthEligibilityNotDeployed, wantAppLast: ""},
		{name: "helm-managing-only", syncMode: "Continuous", featStatus: "Provisioning", helmManaging: true, wantBoardCount: 0, wantAppElig: HealthEligibilityNotDeployed},
		{
			name: "fail-upgrade-retained-applied", syncMode: "Continuous", featStatus: "Failed", lastApplied: "2026-12-08T17:30:00Z",
			cfgResources:   []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "web", "lastAppliedTime": "2026-12-08T16:00:00Z"}},
			wantBoardCount: 0, wantAppElig: HealthEligibilityEligible, wantAppLast: "2026-12-08T16:00:00Z",
		},
		{name: "paused-prov", syncMode: "Continuous", paused: true, featStatus: "Provisioned", wantBoardCount: 1, wantAppElig: HealthEligibilityEligible},
		{name: "dryRun", syncMode: "DryRun", featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", wantBoardCount: 0, wantAppElig: HealthEligibilityDryRun},
		{name: "cleaning", syncMode: "Continuous", deleting: true, featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", wantBoardCount: 0, wantAppElig: HealthEligibilityCleaning},
		{name: "unread-sum", syncMode: "Continuous", featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", unreadSum: true, wantBoardCount: 0, wantAppElig: HealthEligibilityUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uid := "uid-" + tc.name
			cp := mkCP(tc.name, uid, tc.syncMode, tc.paused, tc.deleting)
			var sums []*unstructured.Unstructured
			sumRead := allRead
			if !tc.noSummary {
				sum := mkSum("sum-"+tc.name, tc.name, uid, tc.syncMode, tc.featStatus, tc.lastApplied)
				if tc.helmManaging {
					_ = unstructured.SetNestedSlice(sum.Object, []any{
						map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Managing"},
					}, "status", "helmReleaseSummaries")
				}
				sums = []*unstructured.Unstructured{sum}
			}
			if tc.unreadSum {
				sumRead = noneRead
				sums = nil
			}
			var cfgs []*unstructured.Unstructured
			if tc.cfgResources != nil {
				feats := []any{}
				if len(tc.cfgResources) > 0 {
					feats = []any{map[string]any{"featureID": "Resources", "resources": tc.cfgResources}}
				}
				cfgs = []*unstructured.Unstructured{{Object: map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
					"metadata": map[string]any{
						"namespace": "fleet", "name": "sveltos--prod-eks", "uid": "cfg-1",
						"labels":          map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
						"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": tc.name, "uid": uid}},
					},
					"status": map[string]any{
						"clusterProfileResources": []any{
							map[string]any{"clusterProfileName": tc.name, "Features": feats},
						},
					},
				}}}
			}
			ov, err := BuildOverview(OverviewInput{
				Context: "mgmt", Installed: new(true), IncludeProfiles: true,
				ClusterProfiles: []*unstructured.Unstructured{cp}, Summaries: sums, SveltosClusters: []*unstructured.Unstructured{reg},
				ClusterProfilesRead: allRead, ProfilesRead: allRead, SummariesRead: sumRead,
			})
			if err != nil {
				t.Fatalf("BuildOverview: %v", err)
			}
			if len(ov.Profiles) != 1 || ov.Profiles[0].Delivery.Counts.HealthEligible != tc.wantBoardCount {
				t.Fatalf("overview healthEligible = %+v, want %d", ov.Profiles, tc.wantBoardCount)
			}
			wantUnknown := 0
			if tc.unreadSum {
				wantUnknown = 1
			}
			if got := ov.Profiles[0].Delivery.Counts.HealthEligibilityUnknown; got != wantUnknown {
				t.Fatalf("overview unknown health eligibility count = %d, want %d", got, wantUnknown)
			}
			app := ResolveAppliedBatch(AppliedBatchInput{
				Pairs:               []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: tc.name, UID: uid}}},
				ClusterProfiles:     []*unstructured.Unstructured{cp},
				ClusterProfilesRead: allRead,
				Summaries:           sums,
				SummariesRead:       sumRead,
				SveltosClusters:     []*unstructured.Unstructured{reg},
				SveltosClustersRead: allRead,
				Configurations:      cfgs,
				ConfigurationsRead:  allRead,
			})
			if len(app.Items) != 1 || app.Items[0].HealthEligibility != tc.wantAppElig {
				t.Fatalf("applied healthEligibility = %+v, want %q", app.Items, tc.wantAppElig)
			}
			if app.Items[0].LastApplied != tc.wantAppLast {
				t.Fatalf("applied lastApplied = %q, want %q", app.Items[0].LastApplied, tc.wantAppLast)
			}
		})
	}
}

func TestRegistrationRecreationAndAbsenceBinding(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	for _, kind := range []struct {
		name, apiVersion, clusterKind, clusterGroup, clusterType, cfgPrefix string
	}{
		{"sveltos", ClusterGroup + "/v1beta1", "SveltosCluster", ClusterGroup, "Sveltos", "sveltos--"},
		{"capi", CAPIGroup + "/v1beta1", "Cluster", CAPIGroup, "Capi", "capi--"},
	} {
		t.Run(kind.name, func(t *testing.T) {
			tk := TargetKey{Group: kind.clusterGroup, Kind: kind.clusterKind, Namespace: "fleet", Name: "edge"}
			prof := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
				"metadata": map[string]any{"name": "app", "uid": "cp-1"},
				"spec":     map[string]any{"syncMode": "Continuous", "policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "cm"}}},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": kind.apiVersion, "kind": kind.clusterKind, "namespace": "fleet", "name": "edge", "uid": "uid-A"},
					},
				},
			}}
			sum := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
				"metadata": map[string]any{
					"namespace": "fleet", "name": "app-sum", "uid": "sum-1",
					"creationTimestamp": "2026-12-08T10:00:00Z",
					"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
				},
				"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "edge", "clusterType": kind.clusterType},
				"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "old A failure"}}},
			}}
			cfg := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
				"metadata": map[string]any{
					"namespace": "fleet", "name": kind.cfgPrefix + "edge", "uid": "cfg-1",
					"creationTimestamp": "2026-12-08T10:00:00Z",
					"labels":            map[string]any{"projectsveltos.io/cluster-name": "edge", "projectsveltos.io/cluster-type": kind.clusterType},
					"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
				},
				"status": map[string]any{
					"clusterProfileResources": []any{
						map[string]any{
							"clusterProfileName": "app",
							"Features": []any{map[string]any{
								"featureID": "Resources",
								"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T10:05:00Z"}},
							}},
						},
					},
				},
			}}
			regB := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": kind.apiVersion, "kind": kind.clusterKind,
				"metadata": map[string]any{"namespace": "fleet", "name": "edge", "uid": "uid-B", "creationTimestamp": "2026-12-08T12:00:00Z"},
				"status":   map[string]any{"ready": true},
			}}

			var sveltosRegs, capiRegs []*unstructured.Unstructured
			if kind.clusterKind == "SveltosCluster" {
				sveltosRegs = []*unstructured.Unstructured{regB}
			} else {
				capiRegs = []*unstructured.Unstructured{regB}
			}

			// 1. Board rows: recreated reg B must not receive A's failed delivery, and must be partial.
			rows := BuildClusterRows(ClusterRowsInput{
				ClusterProfiles: []*unstructured.Unstructured{prof}, Summaries: []*unstructured.Unstructured{sum},
				SveltosClusters: sveltosRegs, CAPIClusters: capiRegs,
				ClusterProfilesRead: allRead, ProfilesRead: allRead, SummariesRead: allRead,
			})
			if len(rows) != 1 || rows[0].Ref.UID != "uid-B" || rows[0].ProfileCount != 0 || !rows[0].Partial {
				t.Fatalf("board rows for recreated %s = %+v, want UID uid-B with 0 profiles and Partial=true", kind.name, rows)
			}

			// 2. Cluster detail for B: must not attach A's failed delivery.
			detail, err := BuildClusterDetail(ClusterDetailInput{
				Target:       ClusterRef{Group: kind.clusterGroup, Kind: kind.clusterKind, Namespace: "fleet", Name: "edge", UID: "uid-B"},
				Registration: regB, ClusterProfiles: []*unstructured.Unstructured{prof}, Summaries: []*unstructured.Unstructured{sum},
				ClusterProfilesRead: allRead, ProfilesRead: allRead, SummariesRead: allRead,
			})
			if err != nil {
				t.Fatalf("BuildClusterDetail: %v", err)
			}
			if len(detail.Profiles) != 0 || !detail.Registration.Partial {
				t.Fatalf("cluster detail for recreated %s = profiles %d partial %v, want 0 and true", kind.name, len(detail.Profiles), detail.Registration.Partial)
			}

			// 3. Join inventory: relation to A is unverified with registration_uid_mismatch.
			ji, err := BuildJoinInventory(JoinInventoryInput{
				ClusterProfiles: []*unstructured.Unstructured{prof}, Summaries: []*unstructured.Unstructured{sum},
				SveltosClusters: sveltosRegs, CAPIClusters: capiRegs,
				SummariesRead:       allRead,
				SveltosClustersRead: allRead, CAPIClustersRead: allRead,
			})
			if err != nil || len(ji.Relations) != 1 || ji.Relations[0].RegistrationUID != "uid-A" ||
				ji.Relations[0].Verification.Status != JoinVerificationUnverified || ji.Relations[0].Verification.Reason != "registration_uid_mismatch" {
				t.Fatalf("join inventory recreated = %+v (err=%v)", ji.Relations, err)
			}

			// 4. Applied requesting B while profile status still records A: ownerMismatch.
			appMismatch := ResolveAppliedBatch(AppliedBatchInput{
				Pairs:           []AppliedBatchPairRequest{{Target: tk, TargetUID: "uid-B", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}},
				ClusterProfiles: []*unstructured.Unstructured{prof}, ClusterProfilesRead: allRead,
				Summaries: []*unstructured.Unstructured{sum}, SummariesRead: allRead,
				SveltosClusters: sveltosRegs, SveltosClustersRead: allRead,
				CAPIClusters: capiRegs, CAPIClustersRead: allRead,
				Configurations: []*unstructured.Unstructured{cfg}, ConfigurationsRead: allRead,
			})
			if len(appMismatch.Items) != 1 || appMismatch.Items[0].AppliedState != AppliedStateOwnerMismatch || appMismatch.Items[0].OwnerBinding != OwnerBindingMismatch {
				t.Fatalf("applied mismatch = %+v, want ownerMismatch/mismatch", appMismatch.Items)
			}

			// 5. Absent registration (deleted before recreation): join keeps recorded intent with unverified coverage.
			jiAbsent, err := BuildJoinInventory(JoinInventoryInput{
				ClusterProfiles: []*unstructured.Unstructured{prof}, Summaries: []*unstructured.Unstructured{sum},
				SummariesRead:       allRead,
				SveltosClustersRead: allRead, CAPIClustersRead: allRead,
			})
			if err != nil || len(jiAbsent.Relations) != 1 || jiAbsent.Relations[0].RegistrationUID != "uid-A" ||
				jiAbsent.Relations[0].Verification.Status != JoinVerificationUnverified || jiAbsent.Relations[0].Verification.Reason != "registration_absent" {
				t.Fatalf("join inventory absent = %+v (err=%v)", jiAbsent.Relations, err)
			}

			// 6. After status matches B, reused ClusterConfiguration predating B stays unverified until post-recreation apply.
			profB := prof.DeepCopy()
			_ = unstructured.SetNestedSlice(profB.Object, []any{
				map[string]any{"apiVersion": kind.apiVersion, "kind": kind.clusterKind, "namespace": "fleet", "name": "edge", "uid": "uid-B"},
			}, "status", "matchingClusters")
			appPredate := ResolveAppliedBatch(AppliedBatchInput{
				Pairs:           []AppliedBatchPairRequest{{Target: tk, TargetUID: "uid-B", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}},
				ClusterProfiles: []*unstructured.Unstructured{profB}, ClusterProfilesRead: allRead,
				Summaries: []*unstructured.Unstructured{sum}, SummariesRead: allRead,
				SveltosClusters: sveltosRegs, SveltosClustersRead: allRead,
				CAPIClusters: capiRegs, CAPIClustersRead: allRead,
				Configurations: []*unstructured.Unstructured{cfg}, ConfigurationsRead: allRead,
			})
			if len(appPredate.Items) != 1 || appPredate.Items[0].OwnerBinding != OwnerBindingUnverified ||
				!appPredate.Items[0].Historical || appPredate.Items[0].HealthEligibility != HealthEligibilityNotDeployed ||
				appPredate.Items[0].LastApplied != "" || len(appPredate.Items[0].Resources) == 0 ||
				!slices.Contains(appPredate.Items[0].Coverage.EvidenceLimitations, AppliedPredatesRegistration) {
				t.Fatalf("applied predating B = %+v, want unverified + historical + notDeployed + empty LastApplied + inspectable resources", appPredate.Items)
			}

			// Once applied timestamp is at/after B's creation, binding succeeds.
			cfgPost := cfg.DeepCopy()
			_ = unstructured.SetNestedSlice(cfgPost.Object, []any{
				map[string]any{
					"clusterProfileName": "app",
					"Features": []any{map[string]any{
						"featureID": "Resources",
						"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T12:05:00Z"}},
					}},
				},
			}, "status", "clusterProfileResources")
			appPost := ResolveAppliedBatch(AppliedBatchInput{
				Pairs:           []AppliedBatchPairRequest{{Target: tk, TargetUID: "uid-B", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}},
				ClusterProfiles: []*unstructured.Unstructured{profB}, ClusterProfilesRead: allRead,
				Summaries: []*unstructured.Unstructured{sum}, SummariesRead: allRead,
				SveltosClusters: sveltosRegs, SveltosClustersRead: allRead,
				CAPIClusters: capiRegs, CAPIClustersRead: allRead,
				Configurations: []*unstructured.Unstructured{cfgPost}, ConfigurationsRead: allRead,
			})
			if len(appPost.Items) != 1 || appPost.Items[0].OwnerBinding != OwnerBindingBound {
				t.Fatalf("applied post-recreation = %+v, want bound", appPost.Items)
			}
		})
	}
}

func TestResolveAppliedBatch_UnmatchedCleanupIneligibleAndHiddenMembershipStableCursor(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	tkVis := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod"}
	tkHidden := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "private", Name: "secret"}
	regVis := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod", "uid": "uid-prod", "creationTimestamp": "2026-12-08T10:00:00Z"},
	}}
	regHidden := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "private", "name": "secret", "uid": "uid-secret", "creationTimestamp": "2026-12-08T10:00:00Z"},
	}}
	sumVis := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "cp-sveltos-prod", "uid": "sum-1", "resourceVersion": "10",
			"creationTimestamp": "2026-12-08T10:05:00Z",
			"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:06:00Z"}},
		},
	}}
	cfgVis := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod", "uid": "cfg-1", "creationTimestamp": "2026-12-08T10:05:00Z",
			"labels":          map[string]any{"projectsveltos.io/cluster-name": "prod", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "app",
				"Features": []any{map[string]any{
					"featureID": "Resources",
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T10:06:00Z"}},
				}},
			}},
		},
	}}

	// Contract 4: narrowed selector drops prod from matchingClusters while its
	// Provisioned Summary and ClusterConfiguration remain without deletionTimestamp.
	cpUnmatched := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1", "resourceVersion": "20"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status":   map[string]any{"matchingClusters": []any{}},
	}}
	unmatchedRes := ResolveAppliedBatch(AppliedBatchInput{
		Pairs:           []AppliedBatchPairRequest{{Target: tkVis, TargetUID: "uid-prod", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}},
		ClusterProfiles: []*unstructured.Unstructured{cpUnmatched}, ClusterProfilesRead: allRead,
		Summaries: []*unstructured.Unstructured{sumVis}, SummariesRead: allRead,
		SveltosClusters: []*unstructured.Unstructured{regVis}, SveltosClustersRead: allRead,
		Configurations: []*unstructured.Unstructured{cfgVis}, ConfigurationsRead: allRead,
	})
	if len(unmatchedRes.Items) != 1 || unmatchedRes.Items[0].HealthEligibility != HealthEligibilityCleaning || len(unmatchedRes.Items[0].Resources) != 1 {
		t.Fatalf("unmatched cleanup pair = %+v, want healthEligibility=cleaning with preserved recorded resources", unmatchedRes.Items)
	}

	// Sec 3: adding a hidden match (changing whole-parent RV) must NOT change
	// OrderRevision or leak hidden target UID mismatch when TargetNamespaceAllowed excludes private.
	fleetOnly := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	allowFleet := func(ns string) bool { return ns == "fleet" }
	cpBefore := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1", "resourceVersion": "100"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-prod"},
			},
		},
	}}
	cpAfter := cpBefore.DeepCopy()
	cpAfter.SetResourceVersion("101")
	_ = unstructured.SetNestedSlice(cpAfter.Object, []any{
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-prod"},
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "private", "name": "secret", "uid": "uid-secret-real"},
	}, "status", "matchingClusters")

	run := func(cp *unstructured.Unstructured, pairs []AppliedBatchPairRequest) AppliedBatchResult {
		return ResolveAppliedBatch(AppliedBatchInput{
			Pairs:           pairs,
			ClusterProfiles: []*unstructured.Unstructured{cp}, ClusterProfilesRead: allRead,
			Summaries: []*unstructured.Unstructured{sumVis}, SummariesRead: fleetOnly,
			SveltosClusters: []*unstructured.Unstructured{regVis, regHidden}, SveltosClustersRead: fleetOnly,
			Configurations: []*unstructured.Unstructured{cfgVis}, ConfigurationsRead: fleetOnly,
			TargetNamespaceAllowed: allowFleet,
		})
	}
	visPairs := []AppliedBatchPairRequest{{Target: tkVis, TargetUID: "uid-prod", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}}
	r1 := run(cpBefore, visPairs)
	r2 := run(cpAfter, visPairs)
	if len(r1.Items) != 1 || len(r2.Items) != 1 || r1.Items[0].EvidenceRevision != r2.Items[0].EvidenceRevision {
		t.Fatalf("hidden match changed applied item: before=%+v after=%+v", r1.Items, r2.Items)
	}
	// Requesting a hidden target explicitly with a wrong UID must NOT derive mismatch from hidden membership.
	hiddenPairs := []AppliedBatchPairRequest{{Target: tkHidden, TargetUID: "uid-guessed", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}}
	rhBefore := run(cpBefore, hiddenPairs)
	rhAfter := run(cpAfter, hiddenPairs)
	if len(rhBefore.Items) != 1 || len(rhAfter.Items) != 1 || rhAfter.Items[0].OwnerBinding == OwnerBindingMismatch || rhAfter.Items[0].AppliedState != AppliedStateUnavailable {
		t.Fatalf("hidden target leaked mismatch from parent matchingClusters: %+v", rhAfter.Items)
	}
}

func TestResolveAppliedBatch_SinglePairUsesPageByteBudget(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	// 300 resources (> old 250 cap) is ~45 KiB and fits easily in the 1 MiB page budget.
	res300 := make([]any, 300)
	for i := range res300 {
		res300[i] = map[string]any{
			"group": "apps", "kind": "Deployment", "namespace": "apps",
			"name": fmt.Sprintf("deploy-%03d", i),
		}
	}
	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod-eks", "uid": "cfg-1",
			"labels": map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "large-platform",
					"Features":           []any{map[string]any{"featureID": "Resources", "resources": res300}},
				},
			},
		},
	}}
	in := AppliedBatchInput{
		Pairs:               []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: "large-platform", UID: "u1"}}},
		ClusterProfilesRead: allRead,
		SummariesRead:       allRead,
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
	}
	res := ResolveAppliedBatch(in)
	if len(res.Items) != 1 || len(res.Items[0].Resources) != 300 || res.Items[0].ResourcesTotal != 300 || res.Items[0].Coverage.Status != "complete" {
		t.Fatalf("300-resource pair should complete inside 1 MiB budget: got len=%d total=%d cov=%+v",
			len(res.Items[0].Resources), res.Items[0].ResourcesTotal, res.Items[0].Coverage)
	}

	// Pathological pair exceeding the byte budget caps and marks partial with pair_truncated.
	in.ByteBudget = 8 << 10
	capped := ResolveAppliedBatch(in)
	if len(capped.Items) != 1 || len(capped.Items[0].Resources) == 0 || len(capped.Items[0].Resources) >= 300 ||
		capped.Items[0].ResourcesTotal != 300 || capped.Items[0].Coverage.Status != "partial" ||
		capped.Items[0].Coverage.Clipping != AppliedPairTruncated {
		t.Fatalf("oversized pair should cap with pair_truncated: got %+v", capped.Items)
	}
}
