package sveltos

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func TestBuildOverviewLiveEKS(t *testing.T) {
	cps, ps, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeAKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}

	ov := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            true,
		ClusterProfiles:      cps,
		Profiles:             ps,
		Summaries:            summaries,
		SveltosClusters:      clusters,
		ClusterProfilesRead:  ScopeRead{Complete: true, ClusterComplete: true},
		ProfilesRead:         fleetRead,
		SummariesRead:        fleetRead,
		SveltosClustersRead:  fleetRead,
		IncludeProfiles:      true,
		IncludeDestinations:  true,
		Destinations:         map[TargetKey]DestinationIdentity{spokeAKey: {Server: "https://spoke-a.example", IdentitySource: "kubeconfigSecret"}},
		ByteBudget:           DefaultByteBudget,
	})

	if ov.Truncated || ov.TotalProfiles != 14 || ov.TotalRegistrations != 2 {
		t.Fatalf("overview totals: truncated=%v profiles=%d regs=%d", ov.Truncated, ov.TotalProfiles, ov.TotalRegistrations)
	}
	if ov.Counts.ClusterProfiles != 13 || ov.Counts.Profiles != 1 || ov.Counts.Registrations != 2 || ov.Counts.AttentionProfiles != 4 {
		t.Fatalf("overview counts = %+v", ov.Counts)
	}
	// Worst-first ordering: failed profiles first, then conflict, then blocked.
	if ov.Profiles[0].BoardState != StateFailed || ov.Profiles[0].Name != "canary-config" {
		t.Fatalf("first profile = %s (%s), want canary-config (failed)", ov.Profiles[0].Name, ov.Profiles[0].BoardState)
	}
	if ov.Registrations[0].Ref.Name != "spoke-a" || ov.Registrations[0].Destination == nil || ov.Registrations[0].Destination.Server != "https://spoke-a.example" {
		t.Fatalf("spoke-a registration = %+v", ov.Registrations[0])
	}
	if ov.Registrations[0].KubeconfigSecret != "spoke-a-sveltos-kubeconfig" {
		t.Fatalf("spoke-a kubeconfigSecret = %q", ov.Registrations[0].KubeconfigSecret)
	}
	if ov.Registrations[0].Ready == nil || !*ov.Registrations[0].Ready || ov.Registrations[0].Disconnected {
		t.Fatalf("spoke-a readiness = %+v", ov.Registrations[0])
	}

	// DestinationsDisabled omits Destination on every registration and sets flag.
	ovDisabled := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            true,
		SveltosClusters:      clusters,
		IncludeDestinations:  true,
		DestinationsDisabled: true,
		Destinations:         map[TargetKey]DestinationIdentity{spokeAKey: {Server: "https://spoke-a.example"}},
	})
	if !ovDisabled.DestinationsDisabled || ovDisabled.Profiles != nil || len(ovDisabled.Registrations) != 2 || ovDisabled.Registrations[0].Destination != nil {
		t.Fatalf("DestinationsDisabled overview = %+v", ovDisabled)
	}

	// Verify omitzero JSON semantics: omitted section is absent, requested empty section serializes [].
	emptyReqWire, err := json.Marshal(BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		IncludeProfiles: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var topLevel map[string]json.RawMessage
	if err := json.Unmarshal(emptyReqWire, &topLevel); err != nil {
		t.Fatal(err)
	}
	if string(topLevel["profiles"]) != "[]" {
		t.Fatalf("expected requested empty profiles=[], got %q in %s", string(topLevel["profiles"]), string(emptyReqWire))
	}
	if _, hasRegs := topLevel["registrations"]; hasRegs {
		t.Fatalf("expected unrequested registrations to be omitted, got %s", string(emptyReqWire))
	}
}

func TestBuildOverviewProblemTargetsCapAndByteBudget(t *testing.T) {
	// Build a profile targeting 15 failing clusters -> ProblemTargets capped at 10.
	matching := make([]any, 15)
	for i := range matching {
		matching[i] = map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       fmt.Sprintf("spoke-%02d", i),
		}
	}
	p := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "big", "uid": "big-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": matching},
	}}

	ov := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{p},
		SummariesRead:   ScopeReadFromCoverage(fleetCoverage()),
		IncludeProfiles: true,
	})
	if len(ov.Profiles) != 1 || len(ov.Profiles[0].ProblemTargets) != MaxProblemTargets || !ov.Profiles[0].ProblemTargetsTruncated || ov.Profiles[0].TargetCount != 15 {
		t.Fatalf("problemTargets cap failed: len=%d truncated=%v total=%d",
			len(ov.Profiles[0].ProblemTargets), ov.Profiles[0].ProblemTargetsTruncated, ov.Profiles[0].TargetCount)
	}

	// ByteBudget truncation keeps exact pre-truncation counts and stays within budget.
	many := make([]*unstructured.Unstructured, 10)
	for i := range many {
		cp := p.DeepCopy()
		cp.SetName(fmt.Sprintf("profile-%02d", i))
		cp.SetUID(types.UID(fmt.Sprintf("uid-%02d", i)))
		many[i] = cp
	}
	budget := 3000
	packed := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: many,
		SummariesRead:   ScopeReadFromCoverage(fleetCoverage()),
		IncludeProfiles: true,
		ByteBudget:      budget,
	})
	wire, err := json.Marshal(packed)
	if err != nil {
		t.Fatal(err)
	}
	if !packed.Truncated || !packed.Partial || packed.TotalProfiles != 10 || packed.Counts.ClusterProfiles != 10 {
		t.Fatalf("expected truncated overview with exact totals: truncated=%v partial=%v total=%d counts=%+v",
			packed.Truncated, packed.Partial, packed.TotalProfiles, packed.Counts)
	}
	if len(packed.Profiles) == 0 || len(packed.Profiles) >= 10 {
		t.Fatalf("expected partial packed profiles, got %d", len(packed.Profiles))
	}
	if len(wire) > budget {
		t.Fatalf("serialized overview %d bytes exceeded budget %d", len(wire), budget)
	}
}

func TestBuildOverviewDiscoversCAPIRegistrations(t *testing.T) {
	capiProfile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "capi-app", "uid": "capi-uid"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "prod", "name": "workload-1"},
			},
		},
	}}
	ov := BuildOverview(OverviewInput{
		Context:             "ctx",
		Installed:           true,
		ClusterProfiles:     []*unstructured.Unstructured{capiProfile},
		IncludeDestinations: true,
	})
	if len(ov.Registrations) != 1 || ov.Registrations[0].Ref.Group != CAPIGroup || ov.Registrations[0].Ref.Kind != "Cluster" || ov.Registrations[0].Ref.Name != "workload-1" {
		t.Fatalf("CAPI registration = %+v", ov.Registrations)
	}
}

func TestBuildOverviewCAPIRefVersionTieBreakBothOrders(t *testing.T) {
	makeProfile := func(name, apiVersion string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": name, "uid": name + "-uid"},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": apiVersion, "kind": "Cluster", "namespace": "prod", "name": "workload-1"},
				},
			},
		}}
	}

	pBeta1 := makeProfile("p1", CAPIGroup+"/v1beta1")
	pBeta2 := makeProfile("p2", CAPIGroup+"/v1beta2")
	pGA := makeProfile("p3", CAPIGroup+"/v1")

	for _, pair := range [][2]*unstructured.Unstructured{{pBeta1, pBeta2}, {pBeta2, pBeta1}} {
		ov := BuildOverview(OverviewInput{
			Context:             "ctx",
			Installed:           true,
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if len(ov.Registrations) != 1 || ov.Registrations[0].APIVersion != CAPIGroup+"/v1beta2" {
			t.Fatalf("beta1 vs beta2 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations)
		}
	}

	for _, pair := range [][2]*unstructured.Unstructured{{pBeta2, pGA}, {pGA, pBeta2}} {
		ov := BuildOverview(OverviewInput{
			Context:             "ctx",
			Installed:           true,
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if len(ov.Registrations) != 1 || ov.Registrations[0].APIVersion != CAPIGroup+"/v1" {
			t.Fatalf("beta2 vs v1 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations)
		}
	}
}

func TestProjectProfileForTargets(t *testing.T) {
	cps, _, summaries, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	spokeB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}

	canary := ReadDelivery(findByName(t, cps, "canary-config"), summaries, fleetRead)
	scA, ptsA, okA := ProjectProfileForTargets(canary, map[TargetKey]bool{spokeA: true})
	if !okA || len(ptsA) != 1 || scA.BoardState != StateFailed || scA.DeliveryLabel != "Failed" ||
		!strings.Contains(scA.Reason, "canary-ready") || scA.Attention != 1 || scA.Destination != "fleet/spoke-a" {
		t.Fatalf("projected spoke-a = (%+v, %+v, %v)", scA, ptsA, okA)
	}

	scB, ptsB, okB := ProjectProfileForTargets(canary, map[TargetKey]bool{spokeB: true})
	if !okB || len(ptsB) != 1 || scB.BoardState != StateNotStarted || scB.DeliveryLabel != "Not started" || scB.Attention != 0 {
		t.Fatalf("projected spoke-b = (%+v, %+v, %v)", scB, ptsB, okB)
	}

	prodOnly := ReadDelivery(findByName(t, cps, "prod-only"), summaries, fleetRead)
	if _, _, ok := ProjectProfileForTargets(prodOnly, map[TargetKey]bool{spokeA: true}); ok {
		t.Fatal("prod-only should not match spoke-a")
	}

	guardrails := ReadDelivery(findByName(t, cps, "guardrails-next"), summaries, fleetRead)
	scG, _, okG := ProjectProfileForTargets(guardrails, map[TargetKey]bool{spokeB: true})
	if !okG || scG.BoardState != StateDryRun {
		t.Fatalf("guardrails projected = (%+v, %v)", scG, okG)
	}

	// FilterTargets inside BuildOverview filters profiles and populates Scoped + ProjectedTargets.
	ov := BuildOverview(OverviewInput{
		Context:         "eks-mgmt",
		Installed:       true,
		ClusterProfiles: cps,
		Summaries:       summaries,
		SummariesRead:   fleetRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{spokeA: true},
	})
	for _, p := range ov.Profiles {
		if p.Name == "prod-only" || p.Name == "experimental-flags" {
			t.Fatalf("unmatched profile %q leaked into FilterTargets overview", p.Name)
		}
		if p.Scoped == nil || len(p.ProjectedTargets) == 0 {
			t.Fatalf("profile %q missing Scoped/ProjectedTargets", p.Name)
		}
	}

	// Unmatched cleanup target is included by ProjectProfileForTargets as cleanup, not delivery or attention.
	podinfo := findByName(t, cps, "podinfo")
	mc := nestedSlice(podinfo.Object, "status", "matchingClusters")
	podinfo.Object["status"] = map[string]any{"matchingClusters": []any{mc[0]}} // drops spoke-b -> unmatched cleanup
	dCleanup := ReadDelivery(podinfo, summaries, fleetRead)
	scC, ptsC, okC := ProjectProfileForTargets(dCleanup, map[TargetKey]bool{spokeB: true})
	if !okC || len(ptsC) != 1 || !ptsC[0].Unmatched || ptsC[0].State != StateCleanup ||
		scC.CleanupCount != 1 || scC.Worst != "" || scC.BoardState != "" || scC.Attention != 0 ||
		scC.DeliveryLabel != "Cleaning up" || !strings.HasPrefix(ptsC[0].Reason, "Failed:") {
		t.Fatalf("unmatched cleanup projection = (%+v, %+v, %v)", scC, ptsC, okC)
	}
}

func TestProjectProfileForTargetsFormerCleanupSemantics(t *testing.T) {
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	spokeB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "app", "uid": "app-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}
	makeSum := func(name, cluster, status, failMsg string) *unstructured.Unstructured {
		feat := map[string]any{"featureID": "Resources", "status": status}
		if failMsg != "" {
			feat["failureMessage"] = failMsg
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      name,
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "app-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      cluster,
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{"featureSummaries": []any{feat}},
		}}
	}

	// Former target with old Provisioned summary never shows Delivered on that spoke.
	dProv := ReadDelivery(profile, []*unstructured.Unstructured{
		makeSum("app-spoke-a", "spoke-a", "Provisioned", ""),
		makeSum("app-spoke-b-old", "spoke-b", "Provisioned", ""),
	}, fleetRead)
	scProv, ptsProv, okProv := ProjectProfileForTargets(dProv, map[TargetKey]bool{spokeB: true})
	if !okProv || len(ptsProv) != 1 || ptsProv[0].State != StateCleanup || !ptsProv[0].Unmatched ||
		ptsProv[0].Reason != "Delivered" || scProv.DeliveryLabel != "Cleaning up" ||
		scProv.Worst != "" || scProv.BoardState != "" || scProv.Attention != 0 || scProv.CleanupCount != 1 {
		t.Fatalf("former provisioned projection = (%+v, %+v, %v)", scProv, ptsProv, okProv)
	}

	// Multiple former summaries for the same former target key deduplicate to one projected entry
	// and never increment scoped Attention or set Worst.
	dDup := ReadDelivery(profile, []*unstructured.Unstructured{
		makeSum("app-spoke-a", "spoke-a", "Provisioned", ""),
		makeSum("app-spoke-b-1", "spoke-b", "Provisioned", ""),
		makeSum("app-spoke-b-2", "spoke-b", "Failed", "old error"),
	}, fleetRead)
	scDup, ptsDup, okDup := ProjectProfileForTargets(dDup, map[TargetKey]bool{spokeB: true})
	if !okDup || len(ptsDup) != 1 || ptsDup[0].State != StateCleanup || !ptsDup[0].Unmatched ||
		!strings.Contains(ptsDup[0].Reason, "Failed: Resources: old error") ||
		scDup.Worst != "" || scDup.BoardState != "" || scDup.Attention != 0 || scDup.CleanupCount != 2 {
		t.Fatalf("duplicate former cleanup projection = (%+v, %+v, %v)", scDup, ptsDup, okDup)
	}

	// Mixed matched (Delivered) + former failed cleanup: worst and attention derive only from matched row.
	scMix, ptsMix, okMix := ProjectProfileForTargets(dDup, map[TargetKey]bool{spokeA: true, spokeB: true})
	if !okMix || len(ptsMix) != 2 || scMix.Worst != StateDelivered || scMix.BoardState != StateDelivered ||
		scMix.Attention != 0 || scMix.CleanupCount != 2 || scMix.DeliveryLabel != "Delivered · Cleaning up" {
		t.Fatalf("mixed matched+cleanup projection = (%+v, %+v, %v)", scMix, ptsMix, okMix)
	}
}

func TestBuildProfileDetailPaginationPinningAndWriteGuard(t *testing.T) {
	cps, _, summaries, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	podinfo := findByName(t, cps, "podinfo")
	podinfo.SetAnnotations(map[string]string{
		lastAppliedAnnotationKey: `{"secret":"must-be-stripped"}`,
		"custom.io/keep":         "yes",
	})
	ctrl := true
	podinfo.Object["metadata"].(map[string]any)["ownerReferences"] = []any{
		map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "name": "sveltos", "uid": "flux-1", "controller": ctrl},
	}

	// Mutate spoke-a summary to have cluster-paused + non-retriable failure to test profile-wide flags before pagination.
	mutSums := make([]*unstructured.Unstructured, 0, len(summaries))
	for _, s := range summaries {
		cp := s.DeepCopy()
		if cp.GetName() == "podinfo-sveltos-spoke-a" {
			_ = unstructured.SetNestedField(cp.Object, true, "status", "reconciliationSuspended")
			_ = unstructured.SetNestedField(cp.Object, "Cluster is paused", "status", "suspensionReason")
		}
		if cp.GetName() == "podinfo-sveltos-spoke-b" {
			fs := nestedSlice(cp.Object, "status", "featureSummaries")
			fs[0].(map[string]any)["status"] = "FailedNonRetriable"
		}
		mutSums = append(mutSums, cp)
	}

	spokeAKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	rels := &topology.Relationships{}

	// Limit=1 puts spoke-b (failed) on page 0; pinning spoke-a appends spoke-a without changing TargetsTotal/HasMore.
	detail := BuildProfileDetail(ProfileDetailInput{
		Context:       "eks-mgmt",
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		Relationships: rels,
		PinnedTarget:  &spokeAKey,
		Offset:        0,
		Limit:         1,
	})

	if detail.TargetsTotal != 2 || !detail.HasMore || len(detail.Targets) != 2 || detail.PinnedTargetMissing {
		t.Fatalf("pagination+pinning: total=%d hasMore=%v len=%d missing=%v", detail.TargetsTotal, detail.HasMore, len(detail.Targets), detail.PinnedTargetMissing)
	}
	if detail.Targets[0].Ref.Name != "spoke-b" || detail.Targets[1].Ref.Name != "spoke-a" {
		t.Fatalf("unexpected target order: %s, %s", detail.Targets[0].Ref.Name, detail.Targets[1].Ref.Name)
	}
	if !detail.HasClusterPausedTarget || !detail.HasNonRetriableFailure {
		t.Fatalf("profile-wide pause/non-retriable flags: clusterPaused=%v nonRetriable=%v", detail.HasClusterPausedTarget, detail.HasNonRetriableFailure)
	}
	if _, leaked := detail.Annotations[lastAppliedAnnotationKey]; leaked || detail.Annotations["custom.io/keep"] != "yes" {
		t.Fatalf("annotations = %v", detail.Annotations)
	}
	if len(detail.OwnerReferences) != 1 || detail.OwnerReferences[0].Name != "sveltos" || detail.Relationships != rels {
		t.Fatalf("ownerRefs=%+v relationships=%v", detail.OwnerReferences, detail.Relationships)
	}
	if len(detail.SpecSummary.HelmCharts) != 1 || detail.SpecSummary.HelmCharts[0].ChartName != "podinfo/podinfo" {
		t.Fatalf("specSummary = %+v", detail.SpecSummary)
	}
	if detail.Cleanup == nil {
		t.Fatal("Cleanup must be non-nil []")
	}

	// Pinning a target already on the page must not duplicate it.
	spokeBKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
	dupCheck := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		PinnedTarget:  &spokeBKey,
		Limit:         1,
	})
	if len(dupCheck.Targets) != 1 {
		t.Fatalf("pinned target already on page was duplicated: len=%d", len(dupCheck.Targets))
	}

	// Pinning an absent target sets PinnedTargetMissing=true.
	missingKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "ghost"}
	missDetail := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		PinnedTarget:  &missingKey,
		Query:         "spoke-a",
	})
	if !missDetail.PinnedTargetMissing || missDetail.TargetsTotal != 1 || missDetail.Targets[0].Ref.Name != "spoke-a" {
		t.Fatalf("missing pin + query filter: missing=%v total=%d targets=%+v", missDetail.PinnedTargetMissing, missDetail.TargetsTotal, missDetail.Targets)
	}

	// StateFilter works cleanly.
	failedOnly := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		StateFilter:   StateFailed,
	})
	if failedOnly.TargetsTotal != 1 || failedOnly.Targets[0].Ref.Name != "spoke-b" {
		t.Fatalf("state filter failed: total=%d targets=%+v", failedOnly.TargetsTotal, failedOnly.Targets)
	}

	// Empty BuildProfileDetail serializes non-nil [] for targets and cleanup.
	emptyWire, err := json.Marshal(BuildProfileDetail(ProfileDetailInput{Context: "c"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(emptyWire), `"targets":[]`) || !strings.Contains(string(emptyWire), `"cleanup":[]`) {
		t.Fatalf("expected non-nil empty arrays in ProfileDetail JSON: %s", string(emptyWire))
	}

	// ByteBudget on ProfileDetail preserves pinned target even when page is clipped.
	fullDetail := BuildProfileDetail(ProfileDetailInput{
		Context:       "eks-mgmt",
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
	})
	fullWire, _ := json.Marshal(fullDetail)
	// Pick a tight budget that fits 1 target + envelope, not both.
	tightBudget := len(fullWire) - 200
	tightDetail := BuildProfileDetail(ProfileDetailInput{
		Context:       "eks-mgmt",
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		PinnedTarget:  &spokeAKey,
		ByteBudget:    tightBudget,
	})
	tightWire, _ := json.Marshal(tightDetail)
	if len(tightWire) > tightBudget {
		t.Fatalf("ProfileDetail %d bytes exceeded budget %d", len(tightWire), tightBudget)
	}
	if !tightDetail.HasMore || len(tightDetail.Targets) != 1 || tightDetail.Targets[0].Ref.Name != "spoke-a" {
		t.Fatalf("tight budget should retain pinned target spoke-a: hasMore=%v targets=%+v", tightDetail.HasMore, tightDetail.Targets)
	}
}

func TestBuildProfileDetailBoundedEnvelopeAndTargetProgress(t *testing.T) {
	allRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}

	t.Run("ten 230 KiB failures stay within 2 MiB budget and cap diagnostic strings", func(t *testing.T) {
		hugeErr := strings.Repeat("boom-diagnostic-line\n", 11500) // ~241 KiB
		matching := make([]any, 12)
		sums := make([]*unstructured.Unstructured, 12)
		for i := range 12 {
			name := fmt.Sprintf("spoke-%02d", i)
			matching[i] = map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"namespace":  "fleet",
				"name":       name,
			}
			sums[i] = &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterSummary",
				"metadata": map[string]any{
					"name":      "big-" + name,
					"namespace": "fleet",
					"ownerReferences": []any{
						map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "big", "uid": "big-uid"},
					},
				},
				"spec": map[string]any{
					"clusterName":      name,
					"clusterNamespace": "fleet",
					"clusterType":      "Sveltos",
				},
				"status": map[string]any{
					"failureMessage": hugeErr,
					"featureSummaries": []any{
						map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": hugeErr},
					},
				},
			}}
		}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata": map[string]any{
				"name": "big",
				"uid":  "big-uid",
				"annotations": map[string]any{
					"huge.io/blob": strings.Repeat("a", 300000),
				},
			},
			"spec":   map[string]any{"syncMode": "Continuous"},
			"status": map[string]any{"matchingClusters": matching},
		}}

		detail := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			ByteBudget:    DefaultByteBudget,
		})
		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > DefaultByteBudget {
			t.Fatalf("encoded ProfileDetail %d bytes exceeded 2 MiB budget %d", len(wire), DefaultByteBudget)
		}
		if len(detail.ProblemTargets) != MaxProblemTargets || !detail.ProblemTargetsTruncated {
			t.Fatalf("problemTargets cap: len=%d truncated=%v", len(detail.ProblemTargets), detail.ProblemTargetsTruncated)
		}
		if !strings.HasSuffix(detail.ProblemTargets[0].Reason, diagnosticTruncatedSuffix) || len(detail.ProblemTargets[0].Reason) > MaxDiagnosticBytes {
			t.Fatalf("problemTargets[0].Reason not bounded: len=%d", len(detail.ProblemTargets[0].Reason))
		}
		if !strings.HasSuffix(detail.Annotations["huge.io/blob"], diagnosticTruncatedSuffix) || len(detail.Annotations["huge.io/blob"]) > MaxDiagnosticBytes {
			t.Fatalf("annotation not bounded: len=%d", len(detail.Annotations["huge.io/blob"]))
		}
	})

	t.Run("single oversized target emits bounded row so pagination never stalls", func(t *testing.T) {
		releases := make([]any, 40)
		for i := range releases {
			releases[i] = map[string]any{
				"releaseNamespace": "apps",
				"releaseName":      fmt.Sprintf("rel-%02d", i),
				"status":           "Managing",
				"chartVersion":     "1.0.0",
				"failureMessage":   strings.Repeat("multiline helm error\n", 40),
			}
		}
		makeSum := func(spoke string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterSummary",
				"metadata": map[string]any{
					"name":      "heavy-" + spoke,
					"namespace": "fleet",
					"ownerReferences": []any{
						map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "heavy", "uid": "heavy-uid"},
					},
				},
				"spec": map[string]any{
					"clusterName":      spoke,
					"clusterNamespace": "fleet",
					"clusterType":      "Sveltos",
				},
				"status": map[string]any{
					"featureSummaries":     []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": strings.Repeat("helm err\n", 50)}},
					"helmReleaseSummaries": releases,
				},
			}}
		}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "heavy", "uid": "heavy-uid"},
			"spec":       map[string]any{"syncMode": "Continuous"},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-c"},
				},
			},
		}}
		sums := []*unstructured.Unstructured{makeSum("spoke-a"), makeSum("spoke-b"), makeSum("spoke-c")}

		// Budget smaller than a single full target (~40 KiB) but big enough for envelope + bounded target.
		budget := 3000
		detail := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			ByteBudget:    budget,
		})
		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > budget {
			t.Fatalf("encoded %d bytes exceeded budget %d", len(wire), budget)
		}
		if len(detail.Targets) == 0 || !detail.HasMore || !detail.Targets[0].Truncated {
			t.Fatalf("expected bounded first target with progress: len=%d hasMore=%v truncated=%v",
				len(detail.Targets), detail.HasMore, len(detail.Targets) > 0 && detail.Targets[0].Truncated)
		}

		// Oversized pinned target (in-page) always appears in bounded form with pinnedTargetMissing=false.
		pinA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
		pinnedInPage := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinA,
			ByteBudget:    budget,
		})
		wirePinA, _ := json.Marshal(pinnedInPage)
		if len(wirePinA) > budget {
			t.Fatalf("in-page pinned encoded %d bytes exceeded budget %d", len(wirePinA), budget)
		}
		if pinnedInPage.PinnedTargetMissing || len(pinnedInPage.Targets) != 1 ||
			pinnedInPage.Targets[0].Ref.Name != "spoke-a" || !pinnedInPage.Targets[0].Truncated || !pinnedInPage.HasMore {
			t.Fatalf("in-page oversized pin = missing=%v hasMore=%v targets=%+v",
				pinnedInPage.PinnedTargetMissing, pinnedInPage.HasMore, pinnedInPage.Targets)
		}

		// Oversized pinned target outside the current page (limit=1, pin spoke-c) keeps both regular progress and pinned target.
		pinC := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-c"}
		pinnedExtra := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinC,
			Offset:        0,
			Limit:         1,
			ByteBudget:    budget,
		})
		wirePinC, _ := json.Marshal(pinnedExtra)
		if len(wirePinC) > budget {
			t.Fatalf("extra pinned encoded %d bytes exceeded budget %d", len(wirePinC), budget)
		}
		if pinnedExtra.PinnedTargetMissing || len(pinnedExtra.Targets) != 2 ||
			pinnedExtra.Targets[0].Ref.Name != "spoke-a" || pinnedExtra.Targets[1].Ref.Name != "spoke-c" ||
			!pinnedExtra.Targets[0].Truncated || !pinnedExtra.Targets[1].Truncated || !pinnedExtra.HasMore {
			t.Fatalf("extra oversized pin = missing=%v hasMore=%v targets=%+v",
				pinnedExtra.PinnedTargetMissing, pinnedExtra.HasMore, pinnedExtra.Targets)
		}
	})

	t.Run("oversized envelope fields shed to satisfy tight byte budget even with zero targets", func(t *testing.T) {
		ann := map[string]any{PauseAnnotation: "true"}
		for i := range 80 {
			ann[fmt.Sprintf("custom.io/k-%02d", i)] = strings.Repeat("x", 1000)
		}
		policyRefs := make([]any, 100)
		for i := range policyRefs {
			policyRefs[i] = map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": fmt.Sprintf("cfg-%03d", i)}
		}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "bloated", "uid": "bloated-uid", "annotations": ann},
			"spec":       map[string]any{"syncMode": "Continuous", "policyRefs": policyRefs},
			"status":     map[string]any{"matchingClusters": []any{}},
		}}
		budget := 2000
		detail := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			SummariesRead: allRead,
			ByteBudget:    budget,
		})
		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > budget {
			t.Fatalf("oversized envelope encoded %d bytes exceeded budget %d", len(wire), budget)
		}
		if detail.Annotations[PauseAnnotation] != "true" {
			t.Fatalf("pause annotation should be preserved when shedding non-essential annotations: %v", detail.Annotations)
		}
	})
}

func TestBuildProfileDetailSecondaryReadGapsSetPartial(t *testing.T) {
	emptyCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "empty", "uid": "empty-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{}},
	}}
	listTooLargeCov := &resourceapi.Coverage{
		Status: resourceapi.CoveragePartial,
		Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		Gaps:   []resourceapi.Gap{{Code: readreason.ListTooLarge, Namespaces: resourceapi.AllNames()}},
	}
	allCompleteCov := &resourceapi.Coverage{
		Status: resourceapi.CoverageComplete,
		Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		Read:   &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
		Gaps:   []resourceapi.Gap{},
	}

	// Zero matching clusters + list_too_large gap on summary read sets partial=true while keeping targetCount=0.
	dGap := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		SummariesRead: ScopeReadFromCoverage(listTooLargeCov),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": listTooLargeCov},
	})
	if !dGap.Partial || dGap.TargetCount != 0 || len(dGap.Cleanup) != 0 {
		t.Fatalf("list_too_large detail = partial=%v targetCount=%d cleanup=%d", dGap.Partial, dGap.TargetCount, len(dGap.Cleanup))
	}

	// Zero matching clusters + complete all_namespaces read has partial=false.
	dComplete := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		SummariesRead: ScopeReadFromCoverage(allCompleteCov),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": allCompleteCov},
	})
	if dComplete.Partial || dComplete.TargetCount != 0 {
		t.Fatalf("complete ClusterProfile detail = partial=%v targetCount=%d", dComplete.Partial, dComplete.TargetCount)
	}

	// Namespaced Profile with complete namespace read has partial=false; denied summary read has partial=true.
	emptyProfile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "Profile",
		"metadata":   map[string]any{"name": "empty-ns", "namespace": "fleet", "uid": "empty-ns-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{}},
	}}
	dNsComplete := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyProfile,
		SummariesRead: ScopeReadFromCoverage(fleetCoverage()),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": fleetCoverage()},
	})
	if dNsComplete.Partial {
		t.Fatalf("complete namespaced Profile detail should not be partial")
	}
	dNsDenied := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyProfile,
		SummariesRead: ScopeRead{},
	})
	if !dNsDenied.Partial {
		t.Fatalf("denied namespaced Profile detail must be partial even with zero matching clusters")
	}
}

func TestBuildProfileDetailCleanupTruncationSignal(t *testing.T) {
	allRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	emptyCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "retiring", "uid": "retiring-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{}},
	}}

	sums := make([]*unstructured.Unstructured, 20)
	for i := range sums {
		spoke := fmt.Sprintf("former-%02d", i)
		sums[i] = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "retiring-" + spoke,
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "retiring", "uid": "retiring-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      spoke,
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Removing", "failureMessage": strings.Repeat("cleanup ", 20)},
				},
			},
		}}
	}

	budget := 2200
	pinFormer := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "former-19"}
	detail := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		Summaries:     sums,
		SummariesRead: allRead,
		PinnedTarget:  &pinFormer,
		ByteBudget:    budget,
	})
	wire, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) > budget {
		t.Fatalf("encoded %d bytes exceeded budget %d", len(wire), budget)
	}
	if detail.HasMore {
		t.Fatalf("cleanup truncation must keep matched-target HasMore=false")
	}
	if !detail.CleanupTruncated || detail.CleanupTotal != 20 || len(detail.Cleanup) == 0 || len(detail.Cleanup) >= 20 {
		t.Fatalf("cleanup truncation signal: truncated=%v total=%d len=%d", detail.CleanupTruncated, detail.CleanupTotal, len(detail.Cleanup))
	}
	if detail.PinnedTargetMissing {
		t.Fatalf("pinned former cleanup target should not be marked missing")
	}
	foundPinned := false
	for _, c := range detail.Cleanup {
		if c.Ref.Name == "former-19" {
			foundPinned = true
			break
		}
	}
	if !foundPinned {
		t.Fatalf("pinned former cleanup target former-19 was dropped from Cleanup: %+v", detail.Cleanup)
	}
}

func TestDescribeObject(t *testing.T) {
	cps, _, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")

	// ClusterProfile
	pFacts := DescribeObject(findByName(t, cps, "podinfo-monitoring"))
	if pFacts == nil || pFacts.Profile == nil || pFacts.Profile.MatchingCount != 2 || pFacts.Profile.SyncMode != "Continuous" ||
		len(pFacts.Profile.DependsOn) != 1 || pFacts.Profile.DependsOn[0] != "podinfo" {
		t.Fatalf("profile facts = %+v", pFacts)
	}

	// ClusterSummary with failed Helm release (Install failed + repeatsFeatureFailure)
	sumPodinfoB := findByName(t, summaries, "podinfo-sveltos-spoke-b")
	sFacts := DescribeObject(sumPodinfoB)
	if sFacts == nil || sFacts.Summary == nil || sFacts.Summary.Target == nil || sFacts.Summary.Target.Name != "spoke-b" ||
		sFacts.Summary.Dependencies != "" || len(sFacts.Summary.HelmReleases) != 1 ||
		sFacts.Summary.HelmReleases[0].Status != "Install failed" || !sFacts.Summary.HelmReleases[0].RepeatsFeatureFailure {
		t.Fatalf("summary facts = %+v", sFacts)
	}

	// ClusterSummary with meaningful dependency message
	sumMonB := findByName(t, summaries, "podinfo-monitoring-sveltos-spoke-b")
	sMonFacts := DescribeObject(sumMonB)
	if sMonFacts == nil || sMonFacts.Summary == nil || sMonFacts.Summary.Dependencies == "" {
		t.Fatalf("blocked summary facts missing dependencies: %+v", sMonFacts)
	}

	// SveltosCluster (healthy + failureMessage inferring ready=false + pullMode)
	cFacts := DescribeObject(findByName(t, clusters, "spoke-a"))
	if cFacts == nil || cFacts.Cluster == nil || cFacts.Cluster.Ready == nil || !*cFacts.Cluster.Ready ||
		cFacts.Cluster.Disconnected || cFacts.Cluster.KubeconfigSecret != "spoke-a-sveltos-kubeconfig" {
		t.Fatalf("cluster facts = %+v", cFacts)
	}

	unreadyPull := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "edge-pull"},
		"spec":       map[string]any{"pullMode": true, "paused": true},
		"status":     map[string]any{"failureMessage": "agent heartbeat missed"},
	}}
	upFacts := DescribeObject(unreadyPull)
	if upFacts.Cluster.Ready == nil || *upFacts.Cluster.Ready || !upFacts.Cluster.Disconnected ||
		!upFacts.Cluster.PullMode || !upFacts.Cluster.Paused || upFacts.Cluster.KubeconfigSecret != "" {
		t.Fatalf("pull cluster facts = %+v", upFacts.Cluster)
	}

	// Non-Sveltos object returns nil
	nonSveltos := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "cm"}}}
	if DescribeObject(nonSveltos) != nil || DescribeObject(nil) != nil {
		t.Fatal("expected nil ResourceFacts for non-Sveltos / nil object")
	}
}

func TestStripInlineConfig(t *testing.T) {
	tests := []struct {
		name string
		obj  map[string]any
		want []string
		ban  []string
	}{
		{
			name: "ClusterProfile",
			obj: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": "test", "annotations": map[string]any{lastAppliedAnnotationKey: "COPIED_SECRET", "keep": "ok"}},
				"spec": map[string]any{
					"helmCharts":        []any{map[string]any{"values": "CHART_SECRET", "chartName": "safe-chart"}},
					"kustomizationRefs": []any{map[string]any{"name": "source", "values": map[string]any{"password": "KUSTOMIZE_SECRET"}}},
					"patches":           []any{map[string]any{"patch": "PATCH_SECRET", "target": map[string]any{"kind": "Pod"}}},
				},
			},
			want: []string{"safe-chart", `"target":{"kind":"Pod"}`, `"keep":"ok"`},
			ban:  []string{"_SECRET", `"values":`, `"patch":`, "last-applied-configuration"},
		},
		{
			name: "Profile",
			obj: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "Profile",
				"metadata":   map[string]any{"name": "test", "namespace": "fleet", "annotations": map[string]any{lastAppliedAnnotationKey: "COPIED_SECRET"}},
				"spec": map[string]any{
					"helmCharts":        []any{map[string]any{"values": "CHART_SECRET", "chartName": "safe-chart"}},
					"kustomizationRefs": []any{map[string]any{"name": "source", "values": map[string]any{"password": "KUSTOMIZE_SECRET"}}},
					"patches":           []any{map[string]any{"patch": "PATCH_SECRET", "target": map[string]any{"kind": "Pod"}}},
				},
			},
			want: []string{"safe-chart", `"target":{"kind":"Pod"}`},
			ban:  []string{"_SECRET", `"values":`, `"patch":`},
		},
		{
			name: "ClusterSummary",
			obj: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterSummary",
				"metadata":   map[string]any{"name": "test", "namespace": "fleet", "annotations": map[string]any{lastAppliedAnnotationKey: "COPIED_SECRET"}},
				"spec": map[string]any{
					"clusterProfileSpec": map[string]any{
						"helmCharts":        []any{map[string]any{"values": "CHART_SECRET", "chartName": "safe-chart"}},
						"kustomizationRefs": []any{map[string]any{"name": "source", "values": map[string]any{"password": "KUSTOMIZE_SECRET"}}},
						"patches":           []any{map[string]any{"patch": "PATCH_SECRET", "target": map[string]any{"kind": "Pod"}}},
					},
				},
			},
			want: []string{"safe-chart", `"target":{"kind":"Pod"}`},
			ban:  []string{"_SECRET", `"values":`, `"patch":`},
		},
		{
			name: "SveltosCluster",
			obj: map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "annotations": map[string]any{lastAppliedAnnotationKey: "COPIED_SECRET"}},
				"spec":       map[string]any{"data": map[string]any{"token": "DATA_SECRET"}, "pullMode": true},
			},
			want: []string{`"pullMode":true`},
			ban:  []string{"_SECRET", `"data":`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: tc.obj}
			StripInlineConfig(u)
			wire, err := json.Marshal(u.Object)
			if err != nil {
				t.Fatal(err)
			}
			s := string(wire)
			for _, w := range tc.want {
				if !strings.Contains(s, w) {
					t.Fatalf("missing %s in %s", w, s)
				}
			}
			for _, b := range tc.ban {
				if strings.Contains(s, b) {
					t.Fatalf("unexpected %s in %s", b, s)
				}
			}
		})
	}
}
