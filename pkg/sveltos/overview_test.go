package sveltos

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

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

	// Unmatched cleanup target is included by ProjectProfileForTargets.
	podinfo := findByName(t, cps, "podinfo")
	mc := nestedSlice(podinfo.Object, "status", "matchingClusters")
	podinfo.Object["status"] = map[string]any{"matchingClusters": []any{mc[0]}} // drops spoke-b -> unmatched cleanup
	dCleanup := ReadDelivery(podinfo, summaries, fleetRead)
	scC, ptsC, okC := ProjectProfileForTargets(dCleanup, map[TargetKey]bool{spokeB: true})
	if !okC || len(ptsC) != 1 || !ptsC[0].Unmatched || scC.CleanupCount != 1 {
		t.Fatalf("unmatched cleanup projection = (%+v, %+v, %v)", scC, ptsC, okC)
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
