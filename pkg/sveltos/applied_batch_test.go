package sveltos

import (
	"encoding/json"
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
		IncludeDisplayMeta:  false,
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
	if pi.OwnerBinding != OwnerBindingBound || pi.HealthEligibility != HealthEligibilityEligible || len(pi.Charts) != 1 || pi.Charts[0].RepoURL != "" {
		t.Fatalf("podinfo (displayMeta=false) = %+v", pi)
	}
	if byProf["podinfo-upgrade-preview"].HealthEligibility != HealthEligibilityDryRun {
		t.Fatalf("dry-run eligibility = %+v", byProf["podinfo-upgrade-preview"])
	}

	// Mutating sibling group + bumping RV + enabling includeDisplayMeta:
	// podinfo evidenceRevision MUST stay identical, orderRevision MUST change,
	// and repoURL MUST be redacted.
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
	mutIn.IncludeDisplayMeta = true
	mutIn.ExpectedOrderRevision = res.OrderRevision
	mutRes := ResolveAppliedBatch(mutIn)
	if !mutRes.RevisionChanged {
		t.Fatalf("expected RevisionChanged=true after sibling edit + displayMeta toggle")
	}
	mutByProf := map[string]AppliedBatchItem{}
	for _, it := range mutRes.Items {
		mutByProf[it.Profile.Name] = it
	}
	if mutByProf["podinfo"].EvidenceRevision != pi.EvidenceRevision {
		t.Fatalf("sibling edit + RV bump changed podinfo evidenceRevision: %q -> %q", pi.EvidenceRevision, mutByProf["podinfo"].EvidenceRevision)
	}
	gotURL := mutByProf["podinfo"].Charts[0].RepoURL
	if strings.Contains(gotURL, "s3cr3t-pass") || !strings.Contains(gotURL, "[REDACTED]") {
		t.Fatalf("applied batch leaked repoURL credential: %q", gotURL)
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
	if byName["ambig"].OwnerBinding != OwnerBindingUnverified || byName["ambig"].CollectionState != AppliedStateRecorded {
		t.Fatalf("multiple same-name ownerRefs must be unverified (not mismatch), got %+v", byName["ambig"])
	}
	if byName["recreated"].OwnerBinding != OwnerBindingMismatch || byName["recreated"].CollectionState != AppliedStateOwnerMismatch || len(byName["recreated"].Resources) != 0 {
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
	if len(noSum.Items) != 1 || noSum.Items[0].HealthEligibility != HealthEligibilityNotDeployed || !slices.Contains(noSum.Items[0].Coverage.IncompleteReasons, "summaries_unavailable") {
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
							map[string]any{"namespace": "ns", "releaseName": "chart-a", "chartVersion": "1.0.0", "repoURL": "https://charts.example.com/" + strings.Repeat("a", 200)},
							map[string]any{"namespace": "ns", "releaseName": "chart-b", "chartVersion": "1.0.0", "repoURL": "https://charts.example.com/" + strings.Repeat("b", 200)},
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
		IncludeDisplayMeta:  true,
		ClusterProfilesRead: allRead,
		SummariesRead:       allRead,
		SveltosClusters:     []*unstructured.Unstructured{reg},
		SveltosClustersRead: allRead,
		Configurations:      []*unstructured.Unstructured{cfg},
		ConfigurationsRead:  allRead,
		ByteBudget:          950, // fits 1 chart at a time, NOT 2 charts
	}

	// Page 1: chart-only halving must emit 1 chart (never stall at 0), mark pair partial, and advance offset to 1.
	p1 := ResolveAppliedBatch(in)
	raw1, _ := json.Marshal(p1.Items)
	if len(raw1) > in.ByteBudget {
		t.Fatalf("page 1 exceeded byteBudget: %d > %d", len(raw1), in.ByteBudget)
	}
	if !p1.HasMore || len(p1.Items) != 1 || len(p1.Items[0].Charts) != 1 || !p1.Items[0].PairHasMore || p1.NextItemOffset != 1 {
		t.Fatalf("chart-only page 1 = %+v", p1)
	}
	if p1.Items[0].Coverage.Status != "partial" || !slices.Contains(p1.Items[0].Coverage.IncompleteReasons, "pair_incomplete") {
		t.Fatalf("incomplete pair must be partial with pair_incomplete: %+v", p1.Items[0].Coverage)
	}

	// Page 2: final chart of p1, PairHasMore=false -> complete!
	in.StartPairKey = p1.NextPairKey
	in.StartItemOffset = p1.NextItemOffset
	p2 := ResolveAppliedBatch(in)
	if len(p2.Items) < 1 || p2.Items[0].PairHasMore || len(p2.Items[0].Charts) != 1 || p2.Items[0].Coverage.Status != "complete" {
		t.Fatalf("chart-only page 2 = %+v", p2)
	}

	// Oversized single unit (budget too small for even 1 chart, fits metadata) emits coded partial item_too_large and advances to p2-next.
	in.StartPairKey = nil
	in.StartItemOffset = 0
	in.ByteBudget = 600
	over := ResolveAppliedBatch(in)
	if len(over.Items) != 1 || !slices.Contains(over.Items[0].Coverage.IncompleteReasons, "item_too_large") || !over.HasMore || over.NextPairKey == nil || over.NextPairKey.ProfileName != "p2-next" {
		t.Fatalf("oversized single unit must emit item_too_large and advance to p2-next, got %+v", over)
	}

	// Unavailable namespace produces collectionState=unavailable + partial coverage.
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
	if len(unavail.Items) != 1 || unavail.Items[0].CollectionState != AppliedStateUnavailable || unavail.Items[0].UnavailableCode != readreason.UserForbidden {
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
		name        string
		syncMode    string
		paused      bool
		deleting    bool
		featStatus  string
		lastApplied string
		wantElig    HealthEligibility
		wantCount   int
		unreadSum   bool
	}{
		{name: "init-prov", syncMode: "Continuous", featStatus: "Provisioning", wantElig: HealthEligibilityNotDeployed, wantCount: 0},
		{name: "fail-first", syncMode: "Continuous", featStatus: "Failed", wantElig: HealthEligibilityNotDeployed, wantCount: 0},
		{name: "fail-upgrade", syncMode: "Continuous", featStatus: "Failed", lastApplied: "2026-12-08T17:00:00Z", wantElig: HealthEligibilityEligible, wantCount: 1},
		{name: "paused-prov", syncMode: "Continuous", paused: true, featStatus: "Provisioned", wantElig: HealthEligibilityEligible, wantCount: 1},
		{name: "dry-run", syncMode: "DryRun", featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", wantElig: HealthEligibilityDryRun, wantCount: 0},
		{name: "cleaning", syncMode: "Continuous", deleting: true, featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", wantElig: HealthEligibilityCleaning, wantCount: 0},
		{name: "unread-sum", syncMode: "Continuous", featStatus: "Provisioned", lastApplied: "2026-12-08T17:00:00Z", unreadSum: true, wantElig: HealthEligibilityNotDeployed, wantCount: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uid := "uid-" + tc.name
			cp := mkCP(tc.name, uid, tc.syncMode, tc.paused, tc.deleting)
			sum := mkSum("sum-"+tc.name, tc.name, uid, tc.syncMode, tc.featStatus, tc.lastApplied)
			sumRead := allRead
			sums := []*unstructured.Unstructured{sum}
			if tc.unreadSum {
				sumRead = noneRead
				sums = nil
			}
			ov, err := BuildOverview(OverviewInput{
				Context: "mgmt", Installed: true, IncludeProfiles: true,
				ClusterProfiles: []*unstructured.Unstructured{cp}, Summaries: sums, SveltosClusters: []*unstructured.Unstructured{reg},
				ClusterProfilesRead: allRead, ProfilesRead: allRead, SummariesRead: sumRead,
			})
			if err != nil {
				t.Fatalf("BuildOverview: %v", err)
			}
			if len(ov.Profiles) != 1 || ov.Profiles[0].Delivery.Counts.HealthEligible != tc.wantCount {
				t.Fatalf("overview healthEligible = %+v, want %d", ov.Profiles, tc.wantCount)
			}
			app := ResolveAppliedBatch(AppliedBatchInput{
				Pairs:               []AppliedBatchPairRequest{{Target: tk, TargetUID: "sc-eks-1", Profile: AppliedProfileRef{Kind: "ClusterProfile", Name: tc.name, UID: uid}}},
				ClusterProfiles:     []*unstructured.Unstructured{cp},
				ClusterProfilesRead: allRead,
				Summaries:           sums,
				SummariesRead:       sumRead,
				SveltosClusters:     []*unstructured.Unstructured{reg},
				SveltosClustersRead: allRead,
				ConfigurationsRead:  allRead,
			})
			if len(app.Items) != 1 || app.Items[0].HealthEligibility != tc.wantElig {
				t.Fatalf("applied healthEligibility = %+v, want %q", app.Items, tc.wantElig)
			}
		})
	}
}
