package sveltos

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func spokeRef(name string) Ref {
	return Ref{
		Group:     ClusterGroup,
		Kind:      "SveltosCluster",
		Namespace: "fleet",
		Name:      name,
	}
}

func findSummaryFor(summaries []*unstructured.Unstructured, profile *unstructured.Unstructured, cluster string) *unstructured.Unstructured {
	uid := profile.GetUID()
	for _, s := range summaries {
		if nestedString(s.Object, "spec", "clusterName") != cluster {
			continue
		}
		for _, o := range s.GetOwnerReferences() {
			if o.UID == uid {
				return s.DeepCopy()
			}
		}
	}
	return nil
}

func TestComputeRolloutPosition_LiveEKSFixture(t *testing.T) {
	cps, ps, summaries, _, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	allProfiles := append(slices.Clone(cps), ps...)

	t.Run("every settled summary reads current including empty selector copy", func(t *testing.T) {
		checked := 0
		for _, s := range summaries {
			var owner *unstructured.Unstructured
			for _, p := range allProfiles {
				for _, o := range s.GetOwnerReferences() {
					if o.UID == p.GetUID() {
						owner = p
						break
					}
				}
				if owner != nil {
					break
				}
			}
			if owner == nil || owner.GetName() == "canary-config" {
				continue
			}
			clusterName := nestedString(s.Object, "spec", "clusterName")
			got := parseRolloutWaveForScope(owner, nil).position(spokeRef(clusterName).Key(), s, true)
			if got != RolloutCurrent {
				t.Errorf("%s (%s): rollout position = %q, want %q", s.GetName(), owner.GetName(), got, RolloutCurrent)
			}
			checked++
		}
		if checked == 0 {
			t.Fatal("expected settled summaries in EKS fixture")
		}
	})

	t.Run("summary updated to older spec reads previous", func(t *testing.T) {
		edge := findByName(t, cps, "edge")
		_ = unstructured.SetNestedField(edge.Object, int64(150), "spec", "tier")
		sum := findSummaryFor(summaries, edge, "spoke-a")
		if got := parseRolloutWaveForScope(edge, nil).position(spokeRef("spoke-a").Key(), sum, true); got != RolloutPrevious {
			t.Fatalf("rollout position = %q, want %q", got, RolloutPrevious)
		}
	})

	t.Run("cluster outside active wave reads waiting", func(t *testing.T) {
		canary := findByName(t, cps, "canary-config")
		if got := parseRolloutWaveForScope(canary, nil).position(spokeRef("spoke-b").Key(), findSummaryFor(summaries, canary, "spoke-b"), true); got != RolloutWaiting {
			t.Fatalf("spoke-b rollout position = %q, want %q", got, RolloutWaiting)
		}
		if got := parseRolloutWaveForScope(canary, nil).position(spokeRef("spoke-a").Key(), findSummaryFor(summaries, canary, "spoke-a"), true); got != RolloutCurrent {
			t.Fatalf("spoke-a rollout position = %q, want %q", got, RolloutCurrent)
		}
	})

	t.Run("uses maxUpdate against all matching clusters to infer waiting", func(t *testing.T) {
		cases := []struct {
			name      string
			maxUpdate any
			want      RolloutPosition
		}{
			{"nil", nil, ""},
			{"zero int", int64(0), ""},
			{"int 2 (open slot)", int64(2), ""},
			{"50% of 3 = 2 (open slot)", "50%", ""},
			{"30% of 3 = 1 (full wave)", "30%", RolloutWaiting},
			{"string 2 as percent of 3 = 1 (full wave)", "2", RolloutWaiting},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				canary := findByName(t, cps, "canary-config")
				spec := nestedMap(canary.Object, "spec")
				if tc.maxUpdate == nil {
					delete(spec, "maxUpdate")
				} else {
					spec["maxUpdate"] = tc.maxUpdate
				}
				_ = unstructured.SetNestedSlice(canary.Object, []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-c"},
				}, "status", "matchingClusters")
				got := parseRolloutWaveForScope(canary, nil).position(spokeRef("spoke-b").Key(), findSummaryFor(summaries, canary, "spoke-b"), true)
				if got != tc.want {
					t.Fatalf("maxUpdate=%v: got %q, want %q", tc.maxUpdate, got, tc.want)
				}
			})
		}
	})

	t.Run("OneTime skips rollout position and keeps targets delivered", func(t *testing.T) {
		edge := findByName(t, cps, "edge")
		sum := findSummaryFor(summaries, edge, "spoke-a")
		_ = unstructured.SetNestedField(sum.Object, "OneTime", "spec", "clusterProfileSpec", "syncMode")
		_ = unstructured.SetNestedField(edge.Object, "OneTime", "spec", "syncMode")
		_ = unstructured.SetNestedField(edge.Object, int64(150), "spec", "tier")
		if got := parseRolloutWaveForScope(edge, nil).position(spokeRef("spoke-a").Key(), sum, true); got != "" {
			t.Fatalf("OneTime rollout position = %q, want empty", got)
		}
		d := ReadDeliveryWithOptions(edge, []*unstructured.Unstructured{sum}, ScopeReadFromCoverage(fleetCoverage()), DeliveryOptions{})
		for _, td := range d.Targets {
			if td.Detail.Ref.Name == "spoke-a" && td.Detail.State != StateDelivered {
				t.Fatalf("OneTime spoke-a state = %q, want delivered", td.Detail.State)
			}
		}
	})

	t.Run("numeric float vs int64 and empty map normalization match", func(t *testing.T) {
		edge := findByName(t, cps, "edge")
		sum := findSummaryFor(summaries, edge, "spoke-a")
		_ = unstructured.SetNestedField(edge.Object, float64(100), "spec", "tier")
		_ = unstructured.SetNestedField(sum.Object, int64(100), "spec", "clusterProfileSpec", "tier")
		_ = unstructured.SetNestedMap(sum.Object, map[string]any{}, "spec", "clusterProfileSpec", "extraEmpty")
		if got := parseRolloutWaveForScope(edge, nil).position(spokeRef("spoke-a").Key(), sum, true); got != RolloutCurrent {
			t.Fatalf("normalized float/empty comparison = %q, want current", got)
		}
	})
}

func makeReadySveltosCluster(ns, name string, ready, paused bool) *unstructured.Unstructured {
	status := map[string]any{"ready": ready, "connectionStatus": "Healthy"}
	if !ready {
		status["connectionStatus"] = "Down"
	}
	spec := map[string]any{}
	if paused {
		spec["paused"] = true
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": ns + "-" + name},
		"spec":       spec,
		"status":     status,
	}}
}

func TestRolloutHaltedByConditions(t *testing.T) {
	cps, _, summaries, clusters, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	canary := findByName(t, cps, "canary-config")
	matching := nestedSlice(canary.Object, "status", "matchingClusters")
	first := matching[0].(map[string]any)
	second := matching[1].(map[string]any)
	third := map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"namespace":  "fleet",
		"name":       "spoke-c",
		"uid":        "fleet-spoke-c",
	}
	allRegs := append(append([]*unstructured.Unstructured{}, clusters...), makeReadySveltosCluster("fleet", "spoke-c", true, false))

	// Open slot (maxUpdate 50% of 3 = 2, only 1 updating): neither waiting nor halted.
	openSlot := canary.DeepCopy()
	_ = unstructured.SetNestedField(openSlot.Object, "50%", "spec", "maxUpdate")
	_ = unstructured.SetNestedSlice(openSlot.Object, []any{first, second, third}, "status", "matchingClusters")
	dOpen := ReadDeliveryWithOptions(openSlot, summaries, fleetRead, DeliveryOptions{Registrations: allRegs})
	if dOpen.StateCounts[StateWaiting] != 0 || len(dOpen.RolloutHaltedBy) != 0 {
		t.Fatalf("open slot: waiting=%d haltedBy=%+v", dOpen.StateCounts[StateWaiting], dOpen.RolloutHaltedBy)
	}

	// Full wave with 1 failing and 1 non-failing: waiting yes, halted no.
	mixed := openSlot.DeepCopy()
	_ = unstructured.SetNestedSlice(mixed.Object, []any{first, second}, "status", "updatingClusters", "clusters")
	dMixed := ReadDeliveryWithOptions(mixed, summaries, fleetRead, DeliveryOptions{Registrations: allRegs})
	if dMixed.StateCounts[StateWaiting] != 1 || len(dMixed.RolloutHaltedBy) != 0 {
		t.Fatalf("mixed wave: waiting=%d haltedBy=%+v", dMixed.StateCounts[StateWaiting], dMixed.RolloutHaltedBy)
	}
	var spokeC *TargetDelivery
	for i := range dMixed.Targets {
		if dMixed.Targets[i].Detail.Ref.Name == "spoke-c" {
			spokeC = &dMixed.Targets[i]
		}
	}
	if spokeC == nil || spokeC.Detail.Reason != "Waiting for a rollout slot: Sveltos is updating spoke-a, spoke-b" {
		t.Fatalf("mixed wave waiting reason = %+v", spokeC)
	}

	// Full wave with EVERY updating cluster failing: halted by spoke-a and spoke-b.
	halted := mixed.DeepCopy()
	_ = unstructured.SetNestedSlice(halted.Object, []any{
		map[string]any{"clusterRef": second, "failureMessage": "update failed"},
	}, "status", "failedClusters")
	dHalted := ReadDeliveryWithOptions(halted, summaries, fleetRead, DeliveryOptions{Registrations: allRegs})
	if len(dHalted.RolloutHaltedBy) != 2 || dHalted.RolloutHaltedBy[0].Name != "spoke-a" || dHalted.RolloutHaltedBy[1].Name != "spoke-b" {
		t.Fatalf("halted wave = %+v, want [spoke-a, spoke-b]", dHalted.RolloutHaltedBy)
	}
	var haltedSpokeC *TargetDelivery
	for i := range dHalted.Targets {
		if dHalted.Targets[i].Detail.Ref.Name == "spoke-c" {
			haltedSpokeC = &dHalted.Targets[i]
		}
	}
	if haltedSpokeC == nil || haltedSpokeC.Detail.Reason != "Waiting for a rollout slot: updates on spoke-a, spoke-b are failing" {
		t.Fatalf("halted wave waiting reason = %+v", haltedSpokeC)
	}

	// Single progressing slot (non-failing) keeps "Sveltos is updating ...".
	progressing := canary.DeepCopy()
	_ = unstructured.SetNestedSlice(progressing.Object, []any{second, third}, "status", "matchingClusters")
	_ = unstructured.SetNestedSlice(progressing.Object, []any{second}, "status", "updatingClusters", "clusters")
	dProg := ReadDeliveryWithOptions(progressing, summaries, fleetRead, DeliveryOptions{Registrations: allRegs})
	var progSpokeC *TargetDelivery
	for i := range dProg.Targets {
		if dProg.Targets[i].Detail.Ref.Name == "spoke-c" {
			progSpokeC = &dProg.Targets[i]
		}
	}
	if len(dProg.RolloutHaltedBy) != 0 || progSpokeC == nil || progSpokeC.Detail.State != StateWaiting ||
		progSpokeC.Detail.Reason != "Waiting for a rollout slot: Sveltos is updating spoke-b" {
		t.Fatalf("progressing single-slot waiting = %+v haltedBy=%+v", progSpokeC, dProg.RolloutHaltedBy)
	}
}

func TestRolloutWaitingPrecisionAndOneTime(t *testing.T) {
	cps, _, summaries, clusters, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	canary := findByName(t, cps, "canary-config")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	t.Run("paused cluster is not waiting and does not halt rollout", func(t *testing.T) {
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("fleet", "spoke-b", true, true),
		}
		d := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: regs})
		if d.StateCounts[StateWaiting] != 0 || len(d.RolloutHaltedBy) != 0 {
			t.Fatalf("paused spoke-b: waiting=%d haltedBy=%+v, want 0/empty", d.StateCounts[StateWaiting], d.RolloutHaltedBy)
		}
		if d.Targets[1].Detail.State != StateNotStarted {
			t.Fatalf("paused spoke-b state = %q, want notStarted", d.Targets[1].Detail.State)
		}
	})

	t.Run("unready cluster is not waiting and does not halt rollout", func(t *testing.T) {
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("fleet", "spoke-b", false, false),
		}
		d := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: regs})
		if d.StateCounts[StateWaiting] != 0 || len(d.RolloutHaltedBy) != 0 {
			t.Fatalf("unready spoke-b: waiting=%d haltedBy=%+v, want 0/empty", d.StateCounts[StateWaiting], d.RolloutHaltedBy)
		}
		if d.Targets[1].Detail.State != StateNotStarted {
			t.Fatalf("unready spoke-b state = %q, want notStarted", d.Targets[1].Detail.State)
		}
	})

	t.Run("unsynced candidate or updating namespace prevents waiting and halt", func(t *testing.T) {
		multi := canary.DeepCopy()
		_ = unstructured.SetNestedSlice(multi.Object, []any{
			map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "other", "name": "spoke-b"},
		}, "status", "matchingClusters")
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("other", "spoke-b", true, false),
		}

		onlyFleet := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
		dCandUncovered := ReadDeliveryWithOptions(multi, summaries, onlyFleet, DeliveryOptions{Registrations: regs})
		if dCandUncovered.StateCounts[StateWaiting] != 0 || len(dCandUncovered.RolloutHaltedBy) != 0 {
			t.Fatalf("candidate ns uncovered: waiting=%d halted=%+v", dCandUncovered.StateCounts[StateWaiting], dCandUncovered.RolloutHaltedBy)
		}
		if dCandUncovered.Targets[1].Detail.State != StateUnknown {
			t.Fatalf("candidate ns uncovered state = %q, want unknown", dCandUncovered.Targets[1].Detail.State)
		}

		onlyOther := ScopeRead{Covers: func(ns string) bool { return ns == "other" }}
		dWaveUncovered := ReadDeliveryWithOptions(multi, summaries, onlyOther, DeliveryOptions{Registrations: regs})
		if dWaveUncovered.StateCounts[StateWaiting] != 0 || len(dWaveUncovered.RolloutHaltedBy) != 0 {
			t.Fatalf("updating wave ns uncovered: waiting=%d halted=%+v", dWaveUncovered.StateCounts[StateWaiting], dWaveUncovered.RolloutHaltedBy)
		}
	})

	t.Run("new OneTime target goes through wave limit while existing summary skips spec diff", func(t *testing.T) {
		oneTime := canary.DeepCopy()
		_ = unstructured.SetNestedField(oneTime.Object, "OneTime", "spec", "syncMode")
		d := ReadDeliveryWithOptions(oneTime, summaries, fleetRead, DeliveryOptions{Registrations: clusters})
		var spokeB *TargetDelivery
		for i := range d.Targets {
			if d.Targets[i].Detail.Ref.Name == "spoke-b" {
				spokeB = &d.Targets[i]
			}
		}
		if spokeB == nil || spokeB.Detail.State != StateWaiting || spokeB.Detail.RolloutPosition != RolloutWaiting {
			t.Fatalf("new OneTime target spoke-b = %+v, want waiting", spokeB)
		}
	})

	t.Run("pull-mode ready SveltosCluster with connectionStatus Down stays eligible while push-mode Down is not", func(t *testing.T) {
		mkSC := func(name string, pullMode, ready bool, connStatus string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
				"metadata": map[string]any{"namespace": "fleet", "name": name},
				"spec":     map[string]any{"pullMode": pullMode},
				"status":   map[string]any{"ready": ready, "connectionStatus": connStatus},
			}}
		}
		regsPullDown := []*unstructured.Unstructured{
			mkSC("spoke-a", false, true, "Healthy"),
			mkSC("spoke-b", true, true, "Down"),
		}
		dPull := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: regsPullDown})
		if dPull.StateCounts[StateWaiting] != 1 || len(dPull.RolloutHaltedBy) != 1 {
			t.Fatalf("ready pull-mode Down spoke-b must be eligible/waiting, got waiting=%d halted=%+v", dPull.StateCounts[StateWaiting], dPull.RolloutHaltedBy)
		}

		regsPushDown := []*unstructured.Unstructured{
			mkSC("spoke-a", false, true, "Healthy"),
			mkSC("spoke-b", false, true, "Down"),
		}
		dPush := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: regsPushDown})
		if dPush.StateCounts[StateWaiting] != 0 || len(dPush.RolloutHaltedBy) != 0 {
			t.Fatalf("push-mode Down spoke-b must NOT be eligible, got waiting=%d halted=%+v", dPush.StateCounts[StateWaiting], dPush.RolloutHaltedBy)
		}

		regsPullUnready := []*unstructured.Unstructured{
			mkSC("spoke-a", false, true, "Healthy"),
			mkSC("spoke-b", true, false, "Down"),
		}
		dUnready := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: regsPullUnready})
		if dUnready.StateCounts[StateWaiting] != 0 || len(dUnready.RolloutHaltedBy) != 0 {
			t.Fatalf("unready pull-mode spoke-b must NOT be eligible, got waiting=%d halted=%+v", dUnready.StateCounts[StateWaiting], dUnready.RolloutHaltedBy)
		}
	})

	t.Run("CAPI Cluster readiness matches ControlPlaneInitialized condition or status.initialization.controlPlaneInitialized", func(t *testing.T) {
		capiProf := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "capi-canary", "uid": "uid-capi-canary"},
			"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
					map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-b"},
				},
				"updatingClusters": map[string]any{"clusters": []any{
					map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
				}},
				"failedClusters": []any{map[string]any{
					"clusterRef":     map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
					"failureMessage": "update failed",
				}},
			},
		}}
		mkCAPI := func(name string, status map[string]any) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster",
				"metadata": map[string]any{"namespace": "fleet", "name": name},
				"status":   status,
			}}
		}
		// Ready via status.initialization.controlPlaneInitialized only (older fields absent).
		dInitTrue := ReadDeliveryWithOptions(capiProf, nil, fleetRead, DeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
			},
		})
		if dInitTrue.StateCounts[StateWaiting] != 1 || len(dInitTrue.RolloutHaltedBy) != 1 {
			t.Fatalf("CAPI controlPlaneInitialized=true must be eligible/waiting, got waiting=%d halted=%+v", dInitTrue.StateCounts[StateWaiting], dInitTrue.RolloutHaltedBy)
		}

		// Not ready when controlPlaneInitialized=false even if older fields are absent or Ready condition is set.
		dInitFalse := ReadDeliveryWithOptions(capiProf, nil, fleetRead, DeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": false}}),
			},
		})
		if dInitFalse.StateCounts[StateWaiting] != 0 || len(dInitFalse.RolloutHaltedBy) != 0 {
			t.Fatalf("CAPI controlPlaneInitialized=false must NOT be eligible, got waiting=%d halted=%+v", dInitFalse.StateCounts[StateWaiting], dInitFalse.RolloutHaltedBy)
		}

		// Ready via ControlPlaneInitialized condition True.
		dCond := ReadDeliveryWithOptions(capiProf, nil, fleetRead, DeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"conditions": []any{map[string]any{"type": "ControlPlaneInitialized", "status": "True"}}}),
				mkCAPI("capi-b", map[string]any{"conditions": []any{map[string]any{"type": "ControlPlaneInitialized", "status": "True"}}}),
			},
		})
		if dCond.StateCounts[StateWaiting] != 1 || len(dCond.RolloutHaltedBy) != 1 {
			t.Fatalf("CAPI ControlPlaneInitialized=True condition must be eligible/waiting, got waiting=%d halted=%+v", dCond.StateCounts[StateWaiting], dCond.RolloutHaltedBy)
		}

		// Unrelated Ready condition without ControlPlaneInitialized is not eligible.
		dOtherCond := ReadDeliveryWithOptions(capiProf, nil, fleetRead, DeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}),
			},
		})
		if dOtherCond.StateCounts[StateWaiting] != 0 {
			t.Fatalf("CAPI Ready condition alone must NOT be eligible, got waiting=%d", dOtherCond.StateCounts[StateWaiting])
		}
	})

	t.Run("hasVisibleActiveRolloutWave is true only when wave is actually full and unpaused", func(t *testing.T) {
		notFull := canary.DeepCopy()
		_ = unstructured.SetNestedField(notFull.Object, int64(5), "spec", "maxUpdate")
		if hasVisibleActiveRolloutWave(notFull, nil) {
			t.Fatal("hasVisibleActiveRolloutWave must be false when updatingClusters(1) < maxUpdate(5)")
		}
		if !hasVisibleActiveRolloutWave(canary, nil) {
			t.Fatal("hasVisibleActiveRolloutWave must be true when updatingClusters(1) >= maxUpdate(1)")
		}
		pausedCanary := canary.DeepCopy()
		pausedCanary.SetAnnotations(map[string]string{PauseAnnotation: "true"})
		if hasVisibleActiveRolloutWave(pausedCanary, nil) {
			t.Fatal("hasVisibleActiveRolloutWave must be false on paused profile")
		}
	})
}

func TestReadDeliveryFull5kWaveWith5kWaiting(t *testing.T) {
	const waveSize = 5000
	const total = 10000
	matching := make([]any, total)
	updating := make([]any, waveSize)
	regs := make([]*unstructured.Unstructured, total)
	for i := range total {
		name := fmt.Sprintf("spoke-%05d", i)
		refMap := map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       name,
		}
		matching[i] = refMap
		if i < waveSize {
			updating[i] = refMap
		}
		regs[i] = makeReadySveltosCluster("fleet", name, true, false)
	}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "large-full-wave", "uid": "large-wave-uid"},
		"spec": map[string]any{
			"syncMode":  "Continuous",
			"maxUpdate": int64(waveSize),
		},
		"status": map[string]any{
			"matchingClusters": matching,
			"updatingClusters": map[string]any{"clusters": updating},
		},
	}}
	fleetRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns == "fleet" }}

	start := time.Now()
	d := ReadDeliveryWithOptions(profile, nil, fleetRead, DeliveryOptions{Registrations: regs})
	elapsed := time.Since(start)
	if len(d.Targets) != total || d.StateCounts[StateWaiting] != total-waveSize {
		t.Fatalf("5k wave counts = %+v, want total=%d waiting=%d", d.StateCounts, total, total-waveSize)
	}
	if elapsed >= time.Second {
		t.Fatalf("5k-slot full wave with 5k waiting targets took %v, want well under 1s", elapsed)
	}
	var waitingReason string
	for _, td := range d.Targets {
		if td.Detail.State == StateWaiting {
			waitingReason = td.Detail.Reason
			break
		}
	}
	if !strings.HasPrefix(waitingReason, "Waiting for a rollout slot: Sveltos is updating spoke-00000") || len(waitingReason) > maxDiagnosticBytes {
		t.Fatalf("unexpected clipped waiting reason (len=%d): %q", len(waitingReason), waitingReason)
	}
}

func TestReadDeliveryRolloutScale10kTargets(t *testing.T) {
	const n = 10000
	matching := make([]any, n)
	updated := make([]any, n-2)
	regs := make([]*unstructured.Unstructured, n)
	for i := range n {
		name := fmt.Sprintf("spoke-%05d", i)
		refMap := map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       name,
		}
		matching[i] = refMap
		if i < n-2 {
			updated[i] = refMap
		}
		regs[i] = makeReadySveltosCluster("fleet", name, true, false)
	}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "large-fleet", "uid": "large-uid"},
		"spec": map[string]any{
			"syncMode":  "Continuous",
			"maxUpdate": int64(1),
		},
		"status": map[string]any{
			"matchingClusters": matching,
			"updatedClusters":  map[string]any{"clusters": updated},
			"updatingClusters": map[string]any{"clusters": []any{matching[n-2]}},
		},
	}}
	fleetRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns == "fleet" }}

	start := time.Now()
	d := ReadDeliveryWithOptions(profile, nil, fleetRead, DeliveryOptions{Registrations: regs})
	elapsed := time.Since(start)
	if len(d.Targets) != n || d.StateCounts[StateWaiting] != 1 {
		t.Fatalf("10k rollout counts = %+v, want total=%d waiting=1", d.StateCounts, n)
	}
	if elapsed >= time.Second {
		t.Fatalf("10k target rollout evaluation took %v, want well under 1s", elapsed)
	}
}

func TestFeatureDrift(t *testing.T) {
	cps, _, summaries, _, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	t.Run("platform-guardrails reports reconciled drift and podinfo has none", func(t *testing.T) {
		pg := findByName(t, cps, "platform-guardrails")
		d := ReadDeliveryWithOptions(pg, summaries, fleetRead, DeliveryOptions{})
		if !slices.ContainsFunc(d.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets != 0 {
			t.Fatalf("platform-guardrails drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(d.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets)
		}
		var spokeA *TargetDetail
		for i := range d.Targets {
			if d.Targets[i].Detail.Ref.Name == "spoke-a" {
				spokeA = &d.Targets[i].Detail
				break
			}
		}
		if spokeA == nil || !spokeA.HasDrift || !spokeA.DriftReconciled {
			t.Fatalf("spoke-a drift flags = %+v", spokeA)
		}
		var drift *FeatureDrift
		for _, f := range spokeA.Features {
			if f.Drift != nil {
				drift = f.Drift
				break
			}
		}
		if drift == nil || !drift.Reconciled || len(drift.Latest) != 1 ||
			drift.Latest[0].Kind != "ConfigMap" || drift.Latest[0].Namespace != "platform-guardrails" || drift.Latest[0].Name != "guardrails" {
			t.Fatalf("spoke-a FeatureDrift = %+v", drift)
		}

		podinfo := findByName(t, cps, "podinfo")
		dp := ReadDeliveryWithOptions(podinfo, summaries, fleetRead, DeliveryOptions{})
		if slices.ContainsFunc(dp.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(dp, ScopeRead{}).DriftTargets != 0 {
			t.Fatalf("podinfo should not have drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(dp.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(dp, ScopeRead{}).DriftTargets)
		}
	})

	t.Run("failing feature is never marked drift reconciled and counts in DriftTargets", func(t *testing.T) {
		pg := findByName(t, cps, "platform-guardrails")
		sum := findSummaryFor(summaries, pg, "spoke-a")
		fs := nestedSlice(sum.Object, "status", "featureSummaries")
		fs[0].(map[string]any)["status"] = "Failed"
		d := ReadDeliveryWithOptions(pg, []*unstructured.Unstructured{sum}, fleetRead, DeliveryOptions{})
		if !slices.ContainsFunc(d.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets != 1 {
			t.Fatalf("unreconciled drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(d.Targets, func(target TargetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets)
		}
		if d.Targets[0].Detail.DriftReconciled || d.Targets[0].Detail.Features[0].Drift.Reconciled {
			t.Fatalf("failing feature should not be reconciled: %+v", d.Targets[0].Detail.Features[0].Drift)
		}
	})

	t.Run("separates latest and earlier drifted resources and classifies otherLabel", func(t *testing.T) {
		lastDetected := "2026-12-06T09:50:00Z"
		f := map[string]any{
			"featureID":       "Resources",
			"status":          "Provisioned",
			"lastAppliedTime": "2026-12-06T09:55:00Z",
			"driftHistory": map[string]any{
				"lastDetectedTime": lastDetected,
				"truncated":        true,
				"resources": []any{
					map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "latest", "detectedTime": lastDetected},
					map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "also-latest", "detectedTime": lastDetected},
					map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "earlier", "detectedTime": "2026-12-04T09:50:00Z"},
				},
			},
		}
		drift := extractFeatureDrift(f, false)
		if drift == nil || !drift.Reconciled || !drift.Truncated || len(drift.Latest) != 2 || len(drift.Other) != 1 || drift.OtherLabel != "Earlier" {
			t.Fatalf("drift = %+v", drift)
		}
		// Later detection time in resources switches otherLabel to "Other detections".
		f["driftHistory"].(map[string]any)["resources"] = []any{
			map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "later", "detectedTime": "2026-12-06T09:52:00Z"},
		}
		drift2 := extractFeatureDrift(f, false)
		if drift2 == nil || len(drift2.Latest) != 0 || len(drift2.Other) != 1 || drift2.OtherLabel != "Other detections" {
			t.Fatalf("drift2 = %+v", drift2)
		}
	})
}

func TestCAPIV1Beta1WaitingTargetStaysEligibleForRollout(t *testing.T) {
	waveRef := map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-wave"}
	waitRef := map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-wait"}
	mkCAPIV1Beta1 := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": CAPIGroup + "/v1beta1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": name, "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "ControlPlaneInitialized", "status": "True"},
				},
			},
		}}
	}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "capi-rollout", "uid": "uid-capi-rollout"},
		"spec": map[string]any{
			"syncMode":        "Continuous",
			"maxUpdate":       int64(1),
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{waveRef, waitRef},
			"updatingClusters": map[string]any{"clusters": []any{waveRef}},
		},
	}}
	regWave := mkCAPIV1Beta1("capi-wave")
	regWait := mkCAPIV1Beta1("capi-wait")
	fleetRead := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns == "fleet" }}

	d := ReadDeliveryWithOptions(profile, nil, fleetRead, DeliveryOptions{
		Registrations: []*unstructured.Unstructured{regWave, regWait},
	})
	var waitState TargetState
	var waitPos RolloutPosition
	for _, td := range d.Targets {
		if td.Detail.Ref.Name == "capi-wait" {
			waitState = td.Detail.State
			waitPos = td.Detail.RolloutPosition
		}
	}
	if waitState != StateWaiting || waitPos != RolloutWaiting {
		t.Fatalf("v1beta1 CAPI waiting target = state:%q pos:%q, want waiting/waiting", waitState, waitPos)
	}
	// Selector explanation still stays conservative for pre-v1beta2 CAPI clusters.
	exp := explainTargeting(targetingInput{
		Profile:             profile,
		Cluster:             Ref{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "capi-wait"},
		Registration:        regWait,
		SiblingProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
	})
	if exp.Verdict != VerdictUnknown {
		t.Fatalf("selector explanation for v1beta1 CAPI = %+v, want unknown", exp)
	}
}

func TestRolloutHiddenWaveMemberAndPercentageInvariance(t *testing.T) {
	onlyTeamA := func(ns string) bool { return ns == "team-a" }
	teamARead := ScopeRead{Covers: onlyTeamA}
	visibleRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a"}
	visibleRefB := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-b"}
	hiddenRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-b", "name": "hidden-1"}
	hiddenRef2 := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-b", "name": "hidden-2"}
	regA := makeReadySveltosCluster("team-a", "spoke-a", true, false)
	regB := makeReadySveltosCluster("team-a", "spoke-b", true, false)

	t.Run("integer maxUpdate keeps visible target invariant when hidden wave holder is added", func(t *testing.T) {
		mkCP := func(updating []any) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
				"metadata": map[string]any{"name": "app", "uid": "cp-int"},
				"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
				"status": map[string]any{
					"matchingClusters": []any{visibleRef, hiddenRef},
					"updatingClusters": map[string]any{"clusters": updating},
				},
			}}
		}
		dWithout := ReadDeliveryWithOptions(mkCP(nil), nil, teamARead, DeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA},
			TargetNamespaceAllowed: onlyTeamA,
		})
		dWith := ReadDeliveryWithOptions(mkCP([]any{hiddenRef}), nil, teamARead, DeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA},
			TargetNamespaceAllowed: onlyTeamA,
		})
		if len(dWithout.Targets) != 1 || len(dWith.Targets) != 1 {
			t.Fatalf("targets len: without=%d with=%d", len(dWithout.Targets), len(dWith.Targets))
		}
		a, b := dWithout.Targets[0].Detail, dWith.Targets[0].Detail
		if a.State == StateWaiting || a.State != b.State || a.Reason != b.Reason || a.RolloutPosition != b.RolloutPosition {
			t.Fatalf("hidden wave holder changed visible target: without=%+v with=%+v", a, b)
		}
		if !maps.Equal(dWithout.StateCounts, dWith.StateCounts) || len(dWithout.Targets) != len(dWith.Targets) || dWithout.Partial != dWith.Partial {
			t.Fatalf("hidden wave holder changed counts/partial: without=%+v with=%+v", dWithout.StateCounts, dWith.StateCounts)
		}
	})

	t.Run("percentage maxUpdate stays invariant when hidden matches are added", func(t *testing.T) {
		mkPctCP := func(matching []any) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
				"metadata": map[string]any{"name": "pct-app", "uid": "cp-pct"},
				"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": "50%"},
				"status": map[string]any{
					"matchingClusters": matching,
					"updatingClusters": map[string]any{"clusters": []any{visibleRef}},
				},
			}}
		}
		dSmall := ReadDeliveryWithOptions(mkPctCP([]any{visibleRef, visibleRefB}), nil, teamARead, DeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA, regB},
			TargetNamespaceAllowed: onlyTeamA,
		})
		dLarge := ReadDeliveryWithOptions(mkPctCP([]any{visibleRef, visibleRefB, hiddenRef, hiddenRef2}), nil, teamARead, DeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA, regB},
			TargetNamespaceAllowed: onlyTeamA,
		})
		var smallB, largeB TargetDetail
		for _, td := range dSmall.Targets {
			if td.Detail.Ref.Name == "spoke-b" {
				smallB = td.Detail
			}
		}
		for _, td := range dLarge.Targets {
			if td.Detail.Ref.Name == "spoke-b" {
				largeB = td.Detail
			}
		}
		if smallB.State == StateWaiting || smallB.State != largeB.State || smallB.Reason != largeB.Reason {
			t.Fatalf("hidden matches changed percentage rollout state: small=%+v large=%+v", smallB, largeB)
		}
		planSmall := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{mkPctCP([]any{visibleRef, visibleRefB})}, nil, onlyTeamA)
		planLarge := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{mkPctCP([]any{visibleRef, visibleRefB, hiddenRef, hiddenRef2})}, nil, onlyTeamA)
		if !slices.Equal(planSmall.SveltosClusterNamespaces, planLarge.SveltosClusterNamespaces) {
			t.Fatalf("hidden matches changed percentage plan: small=%+v large=%+v", planSmall, planLarge)
		}
	})
}

func TestNormalizeSpecIgnoresZeroValuesSveltosOmits(t *testing.T) {
	summaryCopy := map[string]any{"syncMode": "Continuous", "helmCharts": []any{map[string]any{"chartName": "podinfo"}}}
	for name, tc := range map[string]struct {
		profile map[string]any
		same    bool
	}{
		"explicit false and empty string": {map[string]any{"syncMode": "Continuous", "continueOnConflict": false,
			"helmCharts": []any{map[string]any{"chartName": "podinfo", "chartVersion": ""}}}, true},
		"changed to true": {map[string]any{"syncMode": "Continuous", "continueOnConflict": true,
			"helmCharts": []any{map[string]any{"chartName": "podinfo"}}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := normalizeSpecForProfile(tc.profile, "")
			want, _ := normalizeSpecForProfile(summaryCopy, "")
			if reflect.DeepEqual(got, want) != tc.same {
				t.Errorf("normalized specs equal = %v, want %v", !tc.same, tc.same)
			}
		})
	}
}
