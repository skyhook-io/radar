package sveltos

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

	ov, err := BuildOverview(OverviewInput{
		Context:             "eks-mgmt",
		Installed:           true,
		ClusterProfiles:     cps,
		Profiles:            ps,
		Summaries:           summaries,
		SveltosClusters:     clusters,
		ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
		ProfilesRead:        fleetRead,
		SummariesRead:       fleetRead,
		SveltosClustersRead: fleetRead,
		IncludeProfiles:     true,
		IncludeDestinations: true,
		Destinations:        map[TargetKey]DestinationIdentity{spokeAKey: {Server: "https://spoke-a.example", IdentitySource: "kubeconfigSecret"}},
		ByteBudget:          DefaultByteBudget,
	})
	if err != nil {
		t.Fatal(err)
	}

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
	ovDisabled, err := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            true,
		SveltosClusters:      clusters,
		IncludeDestinations:  true,
		DestinationsDisabled: true,
		Destinations:         map[TargetKey]DestinationIdentity{spokeAKey: {Server: "https://spoke-a.example"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ovDisabled.DestinationsDisabled || ovDisabled.Profiles != nil || len(ovDisabled.Registrations) != 2 || ovDisabled.Registrations[0].Destination != nil {
		t.Fatalf("DestinationsDisabled overview = %+v", ovDisabled)
	}

	// Verify omitzero JSON semantics: omitted section is absent, requested empty section serializes [].
	emptyReqOv, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyReqWire, err := json.Marshal(emptyReqOv)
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

	ov, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{p},
		SummariesRead:   ScopeReadFromCoverage(fleetCoverage()),
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatal(err)
	}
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
	packed, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: many,
		SummariesRead:   ScopeReadFromCoverage(fleetCoverage()),
		IncludeProfiles: true,
		ByteBudget:      budget,
	})
	if err != nil {
		t.Fatal(err)
	}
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
	ov, err := BuildOverview(OverviewInput{
		Context:             "ctx",
		Installed:           true,
		ClusterProfiles:     []*unstructured.Unstructured{capiProfile},
		IncludeDestinations: true,
	})
	if err != nil {
		t.Fatal(err)
	}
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
		ov, err := BuildOverview(OverviewInput{
			Context:             "ctx",
			Installed:           true,
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ov.Registrations) != 1 || ov.Registrations[0].APIVersion != CAPIGroup+"/v1beta2" {
			t.Fatalf("beta1 vs beta2 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations)
		}
	}

	for _, pair := range [][2]*unstructured.Unstructured{{pBeta2, pGA}, {pGA, pBeta2}} {
		ov, err := BuildOverview(OverviewInput{
			Context:             "ctx",
			Installed:           true,
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ov.Registrations) != 1 || ov.Registrations[0].APIVersion != CAPIGroup+"/v1" {
			t.Fatalf("beta2 vs v1 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations)
		}
	}
}

func TestProjectProfileForTargets(t *testing.T) {
	cps, _, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	spokeB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}

	canary := ReadDeliveryWithOptions(findByName(t, cps, "canary-config"), summaries, fleetRead, DeliveryOptions{Registrations: clusters})
	scA, ptsA, okA := ProjectProfileForTargets(canary, map[TargetKey]bool{spokeA: true})
	if !okA || len(ptsA) != 1 || scA.BoardState != StateFailed || scA.DeliveryLabel != "Failed" ||
		!strings.Contains(scA.Reason, "canary-ready") || scA.Attention != 1 || scA.Destination != "fleet/spoke-a" {
		t.Fatalf("projected spoke-a = (%+v, %+v, %v)", scA, ptsA, okA)
	}

	scB, ptsB, okB := ProjectProfileForTargets(canary, map[TargetKey]bool{spokeB: true})
	if !okB || len(ptsB) != 1 || scB.BoardState != StateWaiting || scB.DeliveryLabel != "Waiting for rollout" ||
		scB.Reason != "Waiting for a rollout slot: the update on spoke-a is failing" || scB.Attention != 0 {
		t.Fatalf("projected spoke-b = (%+v, %+v, %v)", scB, ptsB, okB)
	}

	prodOnly := ReadDeliveryWithOptions(findByName(t, cps, "prod-only"), summaries, fleetRead, DeliveryOptions{})
	if _, _, ok := ProjectProfileForTargets(prodOnly, map[TargetKey]bool{spokeA: true}); ok {
		t.Fatal("prod-only should not match spoke-a")
	}

	guardrails := ReadDeliveryWithOptions(findByName(t, cps, "guardrails-next"), summaries, fleetRead, DeliveryOptions{})
	scG, _, okG := ProjectProfileForTargets(guardrails, map[TargetKey]bool{spokeB: true})
	if !okG || scG.BoardState != StateDryRun {
		t.Fatalf("guardrails projected = (%+v, %v)", scG, okG)
	}

	// FilterTargets inside BuildOverview filters profiles and populates Scoped + ProjectedTargets.
	ov, err := BuildOverview(OverviewInput{
		Context:         "eks-mgmt",
		Installed:       true,
		ClusterProfiles: cps,
		Summaries:       summaries,
		SummariesRead:   fleetRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{spokeA: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ov.Profiles {
		if p.Name == "prod-only" || p.Name == "experimental-flags" {
			t.Fatalf("unmatched profile %q leaked into FilterTargets overview", p.Name)
		}
		if p.Scoped == nil || len(p.ProjectedTargets) == 0 {
			t.Fatalf("profile %q missing Scoped/ProjectedTargets", p.Name)
		}
	}

	// FilterTargets also narrows registrations before packing, so a tight
	// budget can't spend itself on registrations nobody asked for.
	many := append([]*unstructured.Unstructured{}, clusters...)
	for i := 0; i < 400; i++ {
		c := clusters[0].DeepCopy()
		c.SetName(fmt.Sprintf("unrelated-%03d", i))
		c.SetUID(types.UID(fmt.Sprintf("uid-unrelated-%03d", i)))
		many = append(many, c)
	}
	scoped, err := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            true,
		ClusterProfiles:      cps,
		Summaries:            summaries,
		SveltosClusters:      many,
		SummariesRead:        fleetRead,
		ClusterProfilesRead:  fleetRead,
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		FilterTargets:        map[TargetKey]bool{spokeA: true},
		ByteBudget:           32 << 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.Registrations) != 1 || scoped.Registrations[0].Ref.Name != "spoke-a" || scoped.TotalRegistrations != 1 {
		t.Fatalf("scoped registrations = %d (total %d), want only spoke-a", len(scoped.Registrations), scoped.TotalRegistrations)
	}

	// Unmatched cleanup target is included by ProjectProfileForTargets as cleanup, not delivery or attention.
	podinfo := findByName(t, cps, "podinfo")
	mc := nestedSlice(podinfo.Object, "status", "matchingClusters")
	podinfo.Object["status"] = map[string]any{"matchingClusters": []any{mc[0]}} // drops spoke-b -> unmatched cleanup
	dCleanup := ReadDeliveryWithOptions(podinfo, summaries, fleetRead, DeliveryOptions{})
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
	dProv := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{
		makeSum("app-spoke-a", "spoke-a", "Provisioned", ""),
		makeSum("app-spoke-b-old", "spoke-b", "Provisioned", ""),
	}, fleetRead, DeliveryOptions{})
	scProv, ptsProv, okProv := ProjectProfileForTargets(dProv, map[TargetKey]bool{spokeB: true})
	if !okProv || len(ptsProv) != 1 || ptsProv[0].State != StateCleanup || !ptsProv[0].Unmatched ||
		ptsProv[0].Reason != "Delivered" || scProv.DeliveryLabel != "Cleaning up" ||
		scProv.Worst != "" || scProv.BoardState != "" || scProv.Attention != 0 || scProv.CleanupCount != 1 {
		t.Fatalf("former provisioned projection = (%+v, %+v, %v)", scProv, ptsProv, okProv)
	}

	// Multiple former summaries for the same former target key deduplicate to one projected entry
	// and never increment scoped Attention or set Worst.
	dDup := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{
		makeSum("app-spoke-a", "spoke-a", "Provisioned", ""),
		makeSum("app-spoke-b-1", "spoke-b", "Provisioned", ""),
		makeSum("app-spoke-b-2", "spoke-b", "Failed", "old error"),
	}, fleetRead, DeliveryOptions{})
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

	// Limit=1 puts spoke-b (failed) in Targets; pinning spoke-a puts it in PinnedTarget without displacing Targets or distorting TargetsTotal/HasMore/NextOffset.
	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "eks-mgmt",
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		Relationships: rels,
		PinnedTarget:  &spokeAKey,
		Offset:        0,
		Limit:         1,
	})
	if err != nil {
		t.Fatal(err)
	}

	if detail.TargetsTotal != 2 || !detail.HasMore || detail.NextOffset == nil || *detail.NextOffset != 1 || len(detail.Targets) != 1 || detail.PinnedTargetMissing {
		t.Fatalf("pagination+pinning: total=%d hasMore=%v nextOffset=%v len=%d missing=%v", detail.TargetsTotal, detail.HasMore, detail.NextOffset, len(detail.Targets), detail.PinnedTargetMissing)
	}
	if detail.Targets[0].Ref.Name != "spoke-b" || detail.PinnedTarget == nil || detail.PinnedTarget.Ref.Name != "spoke-a" {
		t.Fatalf("unexpected target/pin split: targets=%+v pinned=%+v", detail.Targets, detail.PinnedTarget)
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
	if len(detail.SpecSummary.HelmCharts) != 1 || detail.SpecSummary.HelmChartsTotal != 1 || detail.SpecSummary.HelmCharts[0].ChartName != "podinfo/podinfo" {
		t.Fatalf("specSummary = %+v", detail.SpecSummary)
	}
	if len(detail.EnvelopeTruncated) != 0 {
		t.Fatalf("expected no EnvelopeTruncated on small profile, got %v", detail.EnvelopeTruncated)
	}
	if detail.Cleanup == nil {
		t.Fatal("Cleanup must be non-nil []")
	}

	// Pinning a target already inside the returned prefix must not duplicate it into PinnedTarget.
	spokeBKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
	dupCheck, err := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		PinnedTarget:  &spokeBKey,
		Limit:         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dupCheck.Targets) != 1 || dupCheck.PinnedTarget != nil {
		t.Fatalf("pinned target already on page was duplicated: len=%d pinned=%+v", len(dupCheck.Targets), dupCheck.PinnedTarget)
	}

	// Pinning an absent target sets PinnedTargetMissing=true.
	missingKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "ghost"}
	missDetail, err := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		PinnedTarget:  &missingKey,
		Query:         "spoke-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !missDetail.PinnedTargetMissing || missDetail.PinnedTarget != nil || missDetail.TargetsTotal != 1 || missDetail.Targets[0].Ref.Name != "spoke-a" || missDetail.NextOffset != nil || missDetail.HasMore {
		t.Fatalf("missing pin + query filter: missing=%v pinned=%+v total=%d next=%v hasMore=%v", missDetail.PinnedTargetMissing, missDetail.PinnedTarget, missDetail.TargetsTotal, missDetail.NextOffset, missDetail.HasMore)
	}

	// StateFilter works cleanly.
	failedOnly, err := BuildProfileDetail(ProfileDetailInput{
		Profile:       podinfo,
		Summaries:     mutSums,
		SummariesRead: fleetRead,
		StateFilter:   StateFailed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if failedOnly.TargetsTotal != 1 || failedOnly.Targets[0].Ref.Name != "spoke-b" || failedOnly.NextOffset != nil {
		t.Fatalf("state filter failed: total=%d next=%v targets=%+v", failedOnly.TargetsTotal, failedOnly.NextOffset, failedOnly.Targets)
	}

	// Empty BuildProfileDetail serializes non-nil [] for targets and cleanup.
	emptyDetail, err := BuildProfileDetail(ProfileDetailInput{Context: "c"})
	if err != nil {
		t.Fatal(err)
	}
	emptyWire, err := json.Marshal(emptyDetail)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(emptyWire), `"targets":[]`) || !strings.Contains(string(emptyWire), `"cleanup":[]`) {
		t.Fatalf("expected non-nil empty arrays in ProfileDetail JSON: %s", string(emptyWire))
	}
}

func TestBuildProfileDetailBoundedEnvelopeAndTargetProgress(t *testing.T) {
	allRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}

	t.Run("worst-case envelope stays far under 2 MiB and names truncated sections", func(t *testing.T) {
		const listLen = 80
		hugeErr := strings.Repeat("boom-diagnostic-line\n", 11500) // ~241 KiB

		ann := map[string]any{
			PauseAnnotation:                  "true",
			"argocd.argoproj.io/tracking-id": "app:config.projectsveltos.io/ClusterProfile:/worst",
		}
		for i := range listLen {
			ann[fmt.Sprintf("custom.io/ann-%03d", i)] = strings.Repeat("a", 10000)
		}
		labels := make(map[string]any, listLen)
		matchLabels := make(map[string]any, listLen)
		for i := range listLen {
			labels[fmt.Sprintf("lbl-%03d", i)] = strings.Repeat("v", 60)
			matchLabels[fmt.Sprintf("sel-%03d", i)] = strings.Repeat("m", 60)
		}
		exprValues := make([]any, 40)
		for i := range exprValues {
			exprValues[i] = fmt.Sprintf("val-%02d-%s", i, strings.Repeat("x", 50))
		}
		matchExprs := make([]any, listLen)
		for i := range matchExprs {
			matchExprs[i] = map[string]any{
				"key":      fmt.Sprintf("expr-%03d", i),
				"operator": "In",
				"values":   exprValues,
			}
		}
		clusterRefs := make([]any, listLen)
		setRefs := make([]any, listLen)
		dependsOn := make([]any, listLen)
		helmCharts := make([]any, listLen)
		policyRefs := make([]any, listLen)
		kustRefs := make([]any, listLen)
		for i := range listLen {
			clusterRefs[i] = map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"namespace":  "fleet",
				"name":       fmt.Sprintf("cluster-%03d", i),
			}
			setRefs[i] = fmt.Sprintf("cluster-set-%03d", i)
			dependsOn[i] = fmt.Sprintf("dep-profile-%03d", i)
			helmCharts[i] = map[string]any{
				"repositoryURL":    "https://charts.example.invalid/repo",
				"repositoryName":   "example",
				"chartName":        fmt.Sprintf("chart-%03d", i),
				"chartVersion":     "1.2.3",
				"releaseName":      fmt.Sprintf("rel-%03d", i),
				"releaseNamespace": "apps",
				"helmChartAction":  "Install",
			}
			policyRefs[i] = map[string]any{
				"kind":           "ConfigMap",
				"namespace":      "platform",
				"name":           fmt.Sprintf("cfg-%03d", i),
				"deploymentType": "Remote",
			}
			kustRefs[i] = map[string]any{
				"kind":      "GitRepository",
				"namespace": "flux-system",
				"name":      fmt.Sprintf("repo-%03d", i),
				"path":      fmt.Sprintf("./clusters/prod/app-%03d", i),
			}
		}

		matching := make([]any, 15)
		sums := make([]*unstructured.Unstructured, 15)
		for i := range 15 {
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
					"name":      "worst-" + name,
					"namespace": "fleet",
					"ownerReferences": []any{
						map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "worst", "uid": "worst-uid"},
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

		longNamespaces := make([]string, 64)
		for i := range longNamespaces {
			longNamespaces[i] = fmt.Sprintf("ns-%02d-%s", i, strings.Repeat("n", 57))
		}
		nsSet := resourceapi.Names(longNamespaces, resourceapi.RESTSetLimit)
		bigCov := &resourceapi.Coverage{
			Status: resourceapi.CoverageComplete,
			Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsSet},
			Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsSet},
			Gaps:   []resourceapi.Gap{},
		}
		rels := &topology.Relationships{}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata": map[string]any{
				"name":        "worst",
				"uid":         "worst-uid",
				"annotations": ann,
				"labels":      labels,
				"ownerReferences": []any{
					map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "name": "root", "uid": "k-1"},
				},
			},
			"spec": map[string]any{
				"syncMode":          "Continuous",
				"dependsOn":         dependsOn,
				"clusterSelector":   map[string]any{"matchLabels": matchLabels, "matchExpressions": matchExprs},
				"clusterRefs":       clusterRefs,
				"setRefs":           setRefs,
				"helmCharts":        helmCharts,
				"policyRefs":        policyRefs,
				"kustomizationRefs": kustRefs,
			},
			"status": map[string]any{
				"matchingClusters": matching,
				"suspensionReason": strings.Repeat("s", 10000),
			},
		}}

		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:       strings.Repeat("c", 100000),
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			Relationships: rels,
			Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": bigCov},
			ByteBudget:    DefaultByteBudget,
		})
		if err != nil {
			t.Fatalf("worst-case profile detail failed: %v", err)
		}

		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > DefaultByteBudget {
			t.Fatalf("encoded ProfileDetail %d bytes exceeded 2 MiB budget %d", len(wire), DefaultByteBudget)
		}

		// Envelope alone must stay far under 2 MiB (< 1 MiB) by construction.
		envOnly := detail
		envOnly.Targets = []TargetDetail{}
		envOnly.Cleanup = []CleanupRecord{}
		envWire, err := json.Marshal(envOnly)
		if err != nil {
			t.Fatal(err)
		}
		if len(envWire) >= DefaultByteBudget/2 {
			t.Fatalf("worst-case envelope %d bytes is not far under 2 MiB budget", len(envWire))
		}

		// Required envelope facts are never dropped; user strings are capped.
		if detail.Relationships != rels || len(detail.OwnerReferences) != 1 {
			t.Fatalf("required write-guard/manager facts were lost: rels=%v owners=%+v", detail.Relationships, detail.OwnerReferences)
		}
		if detail.Annotations[PauseAnnotation] != "true" || detail.Annotations["argocd.argoproj.io/tracking-id"] == "" {
			t.Fatalf("priority pause/write-guard annotations were lost: %v", detail.Annotations)
		}
		if len(detail.Context) > MaxDiagnosticBytes || !strings.HasSuffix(detail.Context, diagnosticTruncatedSuffix) {
			t.Fatalf("Context was not capped at MaxDiagnosticBytes: len=%d", len(detail.Context))
		}
		if len(detail.SpecSummary.SuspensionReason) > MaxDiagnosticBytes || len(detail.ProblemTargets[0].Reason) > MaxDiagnosticBytes {
			t.Fatalf("diagnostic strings not capped: susp=%d reason=%d", len(detail.SpecSummary.SuspensionReason), len(detail.ProblemTargets[0].Reason))
		}
		if len(detail.Annotations) != MaxEnvelopeAnnotations || len(detail.Labels) != MaxEnvelopeLabels || len(detail.DependsOn) != MaxSpecSummaryItems {
			t.Fatalf("envelope caps mismatch: ann=%d labels=%d dependsOn=%d", len(detail.Annotations), len(detail.Labels), len(detail.DependsOn))
		}
		if len(detail.ProblemTargets) != MaxProblemTargets || !detail.ProblemTargetsTruncated {
			t.Fatalf("problemTargets cap: len=%d truncated=%v", len(detail.ProblemTargets), detail.ProblemTargetsTruncated)
		}

		// SpecSummary per-list caps and totals.
		ss := detail.SpecSummary
		if ss.ClusterSelector == nil ||
			len(ss.ClusterSelector.MatchLabels) != MaxSpecSummaryItems || ss.ClusterSelector.MatchLabelsTotal != listLen ||
			len(ss.ClusterSelector.MatchExpressions) != MaxSpecSummaryItems || ss.ClusterSelector.MatchExpressionsTotal != listLen ||
			len(ss.ClusterRefs) != MaxSpecSummaryItems || ss.ClusterRefsTotal != listLen ||
			len(ss.SetRefs) != MaxSpecSummaryItems || ss.SetRefsTotal != listLen ||
			len(ss.HelmCharts) != MaxSpecSummaryItems || ss.HelmChartsTotal != listLen ||
			len(ss.PolicyRefs) != MaxSpecSummaryItems || ss.PolicyRefsTotal != listLen ||
			len(ss.KustomizationRefs) != MaxSpecSummaryItems || ss.KustomizationRefsTotal != listLen {
			t.Fatalf("SpecSummary caps/totals mismatch: %+v", ss)
		}

		wantTruncated := []string{
			"labels",
			"dependsOn",
			"problemTargets",
			"annotations",
			"specSummary.clusterSelector.matchLabels",
			"specSummary.clusterSelector.matchExpressions",
			"specSummary.clusterRefs",
			"specSummary.setRefs",
			"specSummary.helmCharts",
			"specSummary.policyRefs",
			"specSummary.kustomizationRefs",
		}
		for _, section := range wantTruncated {
			if !slices.Contains(detail.EnvelopeTruncated, section) {
				t.Fatalf("EnvelopeTruncated missing %q: %v", section, detail.EnvelopeTruncated)
			}
		}
	})

	makeHeavyProfile := func() (*unstructured.Unstructured, []*unstructured.Unstructured) {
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
		return profile, []*unstructured.Unstructured{makeSum("spoke-a"), makeSum("spoke-b"), makeSum("spoke-c")}
	}

	t.Run("in-page pin with heavy rows makes progress and advances nextOffset", func(t *testing.T) {
		profile, sums := makeHeavyProfile()
		pinB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
		// Smaller than a single full target (~40 KiB), large enough for envelope (~8 KiB) + bounded rows.
		const heavyBudget = 12 << 10

		// Page 0 with default limit and pin on spoke-b (later in the same page):
		// Targets gets bounded spoke-a, NextOffset advances to 1, and spoke-b goes in PinnedTarget.
		page0, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinB,
			ByteBudget:    heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire0, _ := json.Marshal(page0)
		if len(wire0) > heavyBudget {
			t.Fatalf("page0 %d bytes exceeded budget %d", len(wire0), heavyBudget)
		}
		if len(page0.Targets) != 1 || page0.Targets[0].Ref.Name != "spoke-a" || !page0.Targets[0].Truncated {
			t.Fatalf("page0 targets = %+v", page0.Targets)
		}
		if !page0.HasMore || page0.NextOffset == nil || *page0.NextOffset != 1 {
			t.Fatalf("page0 paging = hasMore=%v nextOffset=%v", page0.HasMore, page0.NextOffset)
		}
		if page0.PinnedTargetMissing || page0.PinnedTarget == nil || page0.PinnedTarget.Ref.Name != "spoke-b" || !page0.PinnedTarget.Truncated {
			t.Fatalf("page0 pin = missing=%v pinned=%+v", page0.PinnedTargetMissing, page0.PinnedTarget)
		}

		// Following NextOffset=1 visits spoke-b in Targets without duplicating into PinnedTarget.
		page1, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinB,
			Offset:        *page0.NextOffset,
			ByteBudget:    heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire1, _ := json.Marshal(page1)
		if len(wire1) > heavyBudget {
			t.Fatalf("page1 %d bytes exceeded budget %d", len(wire1), heavyBudget)
		}
		if len(page1.Targets) != 1 || page1.Targets[0].Ref.Name != "spoke-b" || !page1.Targets[0].Truncated {
			t.Fatalf("page1 targets = %+v", page1.Targets)
		}
		if page1.PinnedTarget != nil || page1.PinnedTargetMissing {
			t.Fatalf("page1 pin should be nil when already in Targets: missing=%v pinned=%+v", page1.PinnedTargetMissing, page1.PinnedTarget)
		}
		if !page1.HasMore || page1.NextOffset == nil || *page1.NextOffset != 2 {
			t.Fatalf("page1 paging = hasMore=%v nextOffset=%v", page1.HasMore, page1.NextOffset)
		}

		// Following NextOffset=2 finishes on spoke-c with NextOffset absent and spoke-b in PinnedTarget.
		page2, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinB,
			Offset:        *page1.NextOffset,
			ByteBudget:    heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire2, _ := json.Marshal(page2)
		if len(wire2) > heavyBudget {
			t.Fatalf("page2 %d bytes exceeded budget %d", len(wire2), heavyBudget)
		}
		if len(page2.Targets) != 1 || page2.Targets[0].Ref.Name != "spoke-c" || page2.HasMore || page2.NextOffset != nil {
			t.Fatalf("page2 = targets=%+v hasMore=%v nextOffset=%v", page2.Targets, page2.HasMore, page2.NextOffset)
		}
		if page2.PinnedTarget == nil || page2.PinnedTarget.Ref.Name != "spoke-b" {
			t.Fatalf("page2 pin = %+v", page2.PinnedTarget)
		}
	})

	t.Run("out-of-page pin stays in pinnedTarget without displacing regular rows", func(t *testing.T) {
		profile, sums := makeHeavyProfile()
		pinC := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-c"}
		const heavyBudget = 12 << 10

		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinC,
			Offset:        0,
			Limit:         1,
			ByteBudget:    heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(detail)
		if len(wire) > heavyBudget {
			t.Fatalf("out-of-page pin %d bytes exceeded budget %d", len(wire), heavyBudget)
		}
		if detail.PinnedTargetMissing || len(detail.Targets) != 1 || detail.Targets[0].Ref.Name != "spoke-a" ||
			detail.PinnedTarget == nil || detail.PinnedTarget.Ref.Name != "spoke-c" ||
			!detail.HasMore || detail.NextOffset == nil || *detail.NextOffset != 1 {
			t.Fatalf("out-of-page pin = missing=%v targets=%+v pinned=%+v hasMore=%v next=%v",
				detail.PinnedTargetMissing, detail.Targets, detail.PinnedTarget, detail.HasMore, detail.NextOffset)
		}

		// Pinned target filtered out by query still returns in PinnedTarget with empty/filtered Targets.
		filteredOut, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       profile,
			Summaries:     sums,
			SummariesRead: allRead,
			PinnedTarget:  &pinC,
			Query:         "spoke-a",
		})
		if err != nil {
			t.Fatal(err)
		}
		if filteredOut.PinnedTargetMissing || filteredOut.TargetsTotal != 1 || len(filteredOut.Targets) != 1 ||
			filteredOut.Targets[0].Ref.Name != "spoke-a" || filteredOut.PinnedTarget == nil ||
			filteredOut.PinnedTarget.Ref.Name != "spoke-c" || filteredOut.HasMore || filteredOut.NextOffset != nil {
			t.Fatalf("filtered-out pin = %+v", filteredOut)
		}
	})

	t.Run("required minimum exceeding budget returns ErrDetailTooLarge", func(t *testing.T) {
		longNamespaces := make([]string, 64)
		for i := range longNamespaces {
			longNamespaces[i] = fmt.Sprintf("ns-%02d-%s", i, strings.Repeat("n", 57))
		}
		nsSet := resourceapi.Names(longNamespaces, resourceapi.RESTSetLimit)
		hugeCov := &resourceapi.Coverage{
			Status: resourceapi.CoverageComplete,
			Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsSet},
			Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsSet},
			Gaps:   []resourceapi.Gap{},
		}
		emptyCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "empty", "uid": "empty-uid"},
			"spec":       map[string]any{"syncMode": "Continuous"},
			"status":     map[string]any{"matchingClusters": []any{}},
		}}

		// Scope + Read over 64 distinct 63-char namespaces exceeds the 4 KiB floor;
		// required coverage is never trimmed, so BuildProfileDetail returns ErrDetailTooLarge.
		_, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       emptyCP,
			SummariesRead: allRead,
			Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": hugeCov},
			ByteBudget:    MinByteBudget,
		})
		if !errors.Is(err, ErrDetailTooLarge) {
			t.Fatalf("expected ErrDetailTooLarge for oversized required coverage, got %v", err)
		}

		// A 2 MiB Context string is capped at MaxDiagnosticBytes, so it succeeds within DefaultByteBudget.
		dBigCtx, err := BuildProfileDetail(ProfileDetailInput{
			Context:       strings.Repeat("x", DefaultByteBudget),
			Profile:       emptyCP,
			SummariesRead: allRead,
			ByteBudget:    DefaultByteBudget,
		})
		if err != nil {
			t.Fatalf("expected capped Context to fit DefaultByteBudget, got %v", err)
		}
		if len(dBigCtx.Context) > MaxDiagnosticBytes {
			t.Fatalf("Context len = %d, want <= %d", len(dBigCtx.Context), MaxDiagnosticBytes)
		}

		// Budgets below MinByteBudget are floored at MinByteBudget rather than supporting tiny artificial budgets.
		if _, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "ctx",
			Profile:       emptyCP,
			SummariesRead: allRead,
			ByteBudget:    100,
		}); err != nil {
			t.Fatalf("expected budget below MinByteBudget to floor at MinByteBudget, got %v", err)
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
	dGap, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		SummariesRead: ScopeReadFromCoverage(listTooLargeCov),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": listTooLargeCov},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dGap.Partial || dGap.TargetCount != 0 || len(dGap.Cleanup) != 0 {
		t.Fatalf("list_too_large detail = partial=%v targetCount=%d cleanup=%d", dGap.Partial, dGap.TargetCount, len(dGap.Cleanup))
	}

	// Zero matching clusters + complete all_namespaces read has partial=false.
	dComplete, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		SummariesRead: ScopeReadFromCoverage(allCompleteCov),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": allCompleteCov},
	})
	if err != nil {
		t.Fatal(err)
	}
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
	dNsComplete, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyProfile,
		SummariesRead: ScopeReadFromCoverage(fleetCoverage()),
		Coverage:      map[string]*resourceapi.Coverage{"clustersummaries": fleetCoverage()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if dNsComplete.Partial {
		t.Fatalf("complete namespaced Profile detail should not be partial")
	}
	dNsDenied, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyProfile,
		SummariesRead: ScopeRead{},
	})
	if err != nil {
		t.Fatal(err)
	}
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

	const totalCleanup = 30
	sums := make([]*unstructured.Unstructured, totalCleanup)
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
					map[string]any{"featureID": "Resources", "status": "Removing", "failureMessage": strings.Repeat("cleanup ", 25)},
				},
			},
		}}
	}

	pinFormer := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "former-29"}
	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       emptyCP,
		Summaries:     sums,
		SummariesRead: allRead,
		PinnedTarget:  &pinFormer,
		ByteBudget:    MinByteBudget,
	})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) > MinByteBudget {
		t.Fatalf("encoded %d bytes exceeded budget %d", len(wire), MinByteBudget)
	}
	if detail.HasMore || detail.NextOffset != nil {
		t.Fatalf("cleanup truncation must keep matched-target HasMore=false and NextOffset=nil")
	}
	if !detail.CleanupTruncated || detail.CleanupTotal != totalCleanup || len(detail.Cleanup) == 0 || len(detail.Cleanup) >= totalCleanup {
		t.Fatalf("cleanup truncation signal: truncated=%v total=%d len=%d", detail.CleanupTruncated, detail.CleanupTotal, len(detail.Cleanup))
	}
	if detail.PinnedTargetMissing || detail.PinnedTarget != nil {
		t.Fatalf("pinned former cleanup target should not be marked missing or placed in PinnedTarget: missing=%v pinnedTarget=%+v", detail.PinnedTargetMissing, detail.PinnedTarget)
	}
	if detail.PinnedCleanup == nil || detail.PinnedCleanup.Ref.Name != "former-29" {
		t.Fatalf("pinned former cleanup target should be in PinnedCleanup: %+v", detail.PinnedCleanup)
	}
	for _, c := range detail.Cleanup {
		if c.Ref.Name == "former-29" {
			t.Fatalf("pinned former cleanup target should not be duplicated in Cleanup when placed in PinnedCleanup")
		}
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
		sFacts.Summary.State != StateFailed || sFacts.Summary.StateLabel != "Failed" ||
		sFacts.Summary.Dependencies != "" || len(sFacts.Summary.HelmReleases) != 1 ||
		sFacts.Summary.HelmReleases[0].Status != "Install failed" || !sFacts.Summary.HelmReleases[0].RepeatsFeatureFailure {
		t.Fatalf("summary facts = %+v", sFacts)
	}

	// ClusterSummary with meaningful dependency message (blocked)
	sumMonB := findByName(t, summaries, "podinfo-monitoring-sveltos-spoke-b")
	sMonFacts := DescribeObject(sumMonB)
	if sMonFacts == nil || sMonFacts.Summary == nil || sMonFacts.Summary.Dependencies == "" ||
		sMonFacts.Summary.State != StateBlocked || sMonFacts.Summary.StateLabel != "Blocked" {
		t.Fatalf("blocked summary facts missing dependencies or state: %+v", sMonFacts)
	}

	// Delivered ClusterSummary
	sumBaseA := findByName(t, summaries, "baseline-sveltos-spoke-a")
	sBaseFacts := DescribeObject(sumBaseA)
	if sBaseFacts == nil || sBaseFacts.Summary == nil || sBaseFacts.Summary.State != StateDelivered || sBaseFacts.Summary.StateLabel != "Delivered" {
		t.Fatalf("delivered summary facts = %+v", sBaseFacts)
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

func TestBuildOverviewRegistrationNamespaceFilter(t *testing.T) {
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "cp-global", "uid": "cp-uid"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "apps", "name": "capi-in"},
				map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "default", "name": "capi-out"},
			},
		},
	}}
	scIn := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "apps", "name": "spoke-in"},
	}}
	scOut := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "default", "name": "spoke-out"},
	}}

	ov, err := BuildOverview(OverviewInput{
		Context:                      "ctx",
		Installed:                    true,
		ClusterProfiles:              []*unstructured.Unstructured{cp},
		SveltosClusters:              []*unstructured.Unstructured{scIn, scOut},
		IncludeDestinations:          true,
		RegistrationNamespaceAllowed: func(ns string) bool { return ns == "apps" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if ov.TotalRegistrations != 2 || ov.Counts.Registrations != 2 || len(ov.Registrations) != 2 {
		t.Fatalf("filtered registrations = %d (total=%d counts=%+v): %+v", len(ov.Registrations), ov.TotalRegistrations, ov.Counts, ov.Registrations)
	}
	for _, r := range ov.Registrations {
		if r.Ref.Namespace != "apps" {
			t.Fatalf("out-of-scope registration leaked: %+v", r)
		}
	}
}

func TestFormerTargetRequiresUncappedSummaryCoverage(t *testing.T) {
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "cp-former", "uid": "cp-former-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{}},
	}}
	profApps := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "Profile",
		"metadata":   map[string]any{"namespace": "apps", "name": "prof-apps", "uid": "prof-apps-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": []any{}},
	}}

	appsOnlyRead := ScopeRead{Covers: func(ns string) bool { return ns == "apps" }}
	otherKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "other", Name: "spoke"}
	appsKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "apps", Name: "spoke"}

	// ClusterProfile detail: uncovered candidate namespace must not assert pinnedTargetMissing and must set Partial.
	dUncovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       cp,
		SummariesRead: appsOnlyRead,
		PinnedTarget:  &otherKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dUncovered.PinnedTargetMissing || !dUncovered.Partial {
		t.Fatalf("uncovered ClusterProfile detail: missing=%v partial=%v, want false/true", dUncovered.PinnedTargetMissing, dUncovered.Partial)
	}

	// ClusterProfile detail: covered candidate namespace confirms absence.
	dCovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       cp,
		SummariesRead: appsOnlyRead,
		PinnedTarget:  &appsKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dCovered.PinnedTargetMissing {
		t.Fatalf("covered ClusterProfile detail: missing=%v, want true", dCovered.PinnedTargetMissing)
	}

	// Namespaced Profile in apps cannot own a summary in other -> missing=true even when other is uncovered.
	dProfOther, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       profApps,
		SummariesRead: appsOnlyRead,
		PinnedTarget:  &otherKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dProfOther.PinnedTargetMissing || dProfOther.Partial {
		t.Fatalf("namespaced Profile for other ns: missing=%v partial=%v, want true/false", dProfOther.PinnedTargetMissing, dProfOther.Partial)
	}

	// Namespaced Profile in apps with apps uncovered -> missing=false, partial=true.
	dProfAppsUncovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       profApps,
		SummariesRead: ScopeRead{},
		PinnedTarget:  &appsKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dProfAppsUncovered.PinnedTargetMissing || !dProfAppsUncovered.Partial {
		t.Fatalf("namespaced Profile with own ns uncovered: missing=%v partial=%v, want false/true", dProfAppsUncovered.PinnedTargetMissing, dProfAppsUncovered.Partial)
	}

	// Overview FilterTargets with uncovered candidate namespace: keeps ClusterProfile marked partial, omits Profile in other ns.
	ovUncovered, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{cp},
		Profiles:        []*unstructured.Unstructured{profApps},
		SummariesRead:   appsOnlyRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{otherKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ovUncovered.Partial || len(ovUncovered.Profiles) != 1 || ovUncovered.Profiles[0].Name != "cp-former" || !ovUncovered.Profiles[0].Partial {
		t.Fatalf("uncovered FilterTargets overview = partial:%v profiles:%+v, want partial cp-former only", ovUncovered.Partial, ovUncovered.Profiles)
	}

	// Overview FilterTargets with covered candidate namespace: omits unmatched profiles cleanly.
	ovCovered, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{cp},
		Profiles:        []*unstructured.Unstructured{profApps},
		SummariesRead:   appsOnlyRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{appsKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ovCovered.Partial || len(ovCovered.Profiles) != 0 {
		t.Fatalf("covered FilterTargets overview = partial:%v profiles:%+v, want empty non-partial", ovCovered.Partial, ovCovered.Profiles)
	}
}

func TestSpecSummaryStopMatchingBehavior(t *testing.T) {
	mkProfile := func(behavior string) *unstructured.Unstructured {
		spec := map[string]any{"syncMode": "Continuous"}
		if behavior != "" {
			spec["stopMatchingBehavior"] = behavior
		}
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata": map[string]any{
					"name": "p1",
					"uid":  "uid-p1",
				},
				"spec": spec,
			},
		}
	}

	for _, tc := range []struct {
		name     string
		behavior string
		want     string
		wantJSON bool
	}{
		{name: "omitted defaults to empty and omitempty", behavior: "", want: "", wantJSON: false},
		{name: "WithdrawPolicies preserved", behavior: "WithdrawPolicies", want: "WithdrawPolicies", wantJSON: true},
		{name: "LeavePolicies preserved", behavior: "LeavePolicies", want: "LeavePolicies", wantJSON: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prof := mkProfile(tc.behavior)
			detail, err := BuildProfileDetail(ProfileDetailInput{
				Context:       "ctx",
				Profile:       prof,
				SummariesRead: ScopeRead{Complete: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			if detail.SpecSummary.StopMatchingBehavior != tc.want {
				t.Fatalf("ProfileDetail.SpecSummary.StopMatchingBehavior = %q, want %q", detail.SpecSummary.StopMatchingBehavior, tc.want)
			}
			raw, err := json.Marshal(detail.SpecSummary)
			if err != nil {
				t.Fatal(err)
			}
			hasKey := strings.Contains(string(raw), `"stopMatchingBehavior"`)
			if hasKey != tc.wantJSON {
				t.Fatalf("SpecSummary JSON %s: has stopMatchingBehavior=%v, want %v", string(raw), hasKey, tc.wantJSON)
			}

			facts := DescribeObject(prof)
			if facts == nil || facts.Profile == nil {
				t.Fatal("expected ProfileDrawerFacts")
			}
			if facts.Profile.SpecSummary.StopMatchingBehavior != tc.want {
				t.Fatalf("DescribeObject.Profile.SpecSummary.StopMatchingBehavior = %q, want %q", facts.Profile.SpecSummary.StopMatchingBehavior, tc.want)
			}
		})
	}
}

func TestCleanupStopMatchingBehaviorReadsClusterSummary(t *testing.T) {
	// Profile is OneTime and currently set to LeavePolicies, while the ClusterSummaries
	// record WithdrawPolicies (for matched cleaning + unmatched cleanup) and absent (for a second unmatched summary).
	profile := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata": map[string]any{
				"name": "one-time-app",
				"uid":  "uid-ot",
			},
			"spec": map[string]any{
				"syncMode":             "OneTime",
				"stopMatchingBehavior": "LeavePolicies",
			},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{
						"apiVersion": ClusterGroup + "/v1beta1",
						"kind":       "SveltosCluster",
						"namespace":  "fleet",
						"name":       "spoke-a",
					},
				},
			},
		},
	}

	mkSummary := func(name, clusterName, summaryBehavior string, deleting bool) *unstructured.Unstructured {
		profileSpecCopy := map[string]any{
			"syncMode": "OneTime",
		}
		if summaryBehavior != "" {
			profileSpecCopy["stopMatchingBehavior"] = summaryBehavior
		}
		meta := map[string]any{
			"namespace": "fleet",
			"name":      name,
			"uid":       "uid-" + name,
			"ownerReferences": []any{
				map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "one-time-app",
					"uid":        "uid-ot",
				},
			},
		}
		if deleting {
			meta["deletionTimestamp"] = "2026-12-08T10:00:00Z"
		}
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterSummary",
				"metadata":   meta,
				"spec": map[string]any{
					"clusterNamespace":   "fleet",
					"clusterName":        clusterName,
					"clusterType":        "Sveltos",
					"clusterProfileSpec": profileSpecCopy,
				},
			},
		}
	}

	matchedCleaning := mkSummary("one-time-app-sveltos-spoke-a", "spoke-a", "WithdrawPolicies", true)
	unmatchedWithdraw := mkSummary("one-time-app-sveltos-spoke-b", "spoke-b", "WithdrawPolicies", true)
	unmatchedAbsent := mkSummary("one-time-app-sveltos-spoke-c", "spoke-c", "", true)

	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "ctx",
		Profile:       profile,
		Summaries:     []*unstructured.Unstructured{matchedCleaning, unmatchedWithdraw, unmatchedAbsent},
		SummariesRead: ScopeRead{Complete: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	if detail.SpecSummary.StopMatchingBehavior != "LeavePolicies" {
		t.Fatalf("SpecSummary.StopMatchingBehavior = %q, want LeavePolicies", detail.SpecSummary.StopMatchingBehavior)
	}
	if len(detail.Targets) != 1 || detail.Targets[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("Targets = %+v, want matched target carrying summary WithdrawPolicies", detail.Targets)
	}

	byCluster := map[string]CleanupRecord{}
	for _, c := range detail.Cleanup {
		byCluster[c.Ref.Name] = c
	}
	if got := byCluster["spoke-b"].StopMatchingBehavior; got != "WithdrawPolicies" {
		t.Fatalf("cleanup[spoke-b].StopMatchingBehavior = %q, want WithdrawPolicies", got)
	}
	if got := byCluster["spoke-c"].StopMatchingBehavior; got != "" {
		t.Fatalf("cleanup[spoke-c].StopMatchingBehavior = %q, want empty when summary copy is absent", got)
	}
	rawAbsent, err := json.Marshal(byCluster["spoke-c"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAbsent), `"stopMatchingBehavior"`) {
		t.Fatalf("absent summary policy must omit stopMatchingBehavior in JSON, got %s", string(rawAbsent))
	}

	// ClusterDetail reads the per-target ClusterSummary policy, not the profile's current setting.
	clusterDetail, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "ctx",
		Target:              ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		ClusterProfiles:     []*unstructured.Unstructured{profile},
		Summaries:           []*unstructured.Unstructured{matchedCleaning},
		ClusterProfilesRead: ScopeRead{ClusterComplete: true},
		ProfilesRead:        ScopeRead{Complete: true},
		SummariesRead:       ScopeRead{Complete: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(clusterDetail.Profiles) != 1 || clusterDetail.Profiles[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("ClusterDetail.Profiles = %+v, want WithdrawPolicies from ClusterSummary", clusterDetail.Profiles)
	}

	// SummaryDrawerFacts carries Cleaning and StopMatchingBehavior from the ClusterSummary itself.
	summaryFacts := DescribeObject(matchedCleaning)
	if summaryFacts == nil || summaryFacts.Summary == nil {
		t.Fatal("expected SummaryDrawerFacts")
	}
	if !summaryFacts.Summary.Cleaning || summaryFacts.Summary.StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("SummaryDrawerFacts = %+v, want Cleaning=true StopMatchingBehavior=WithdrawPolicies", summaryFacts.Summary)
	}
	absentFacts := DescribeObject(unmatchedAbsent)
	if absentFacts == nil || absentFacts.Summary == nil || absentFacts.Summary.StopMatchingBehavior != "" {
		t.Fatalf("absent SummaryDrawerFacts = %+v, want empty StopMatchingBehavior", absentFacts)
	}
}
