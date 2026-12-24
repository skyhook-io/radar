package sveltos

import (
	"fmt"
	"slices"
	"strings"
	"testing"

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
	cps, _, summaries, _, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")

	t.Run("positions come from controller lists during an active wave", func(t *testing.T) {
		canary := findByName(t, cps, "canary-config").DeepCopy()
		matching := nestedSlice(canary.Object, "status", "matchingClusters")
		_ = unstructured.SetNestedSlice(canary.Object, matching[1:], "status", "updatedClusters", "clusters")
		key := spokeRef("spoke-b").Key()
		if got := parseRolloutWaveForScope(canary, nil).position(key, nil); got != RolloutUpdated {
			t.Fatalf("position = %q, want updated", got)
		}
		unstructured.RemoveNestedField(canary.Object, "status", "updatingClusters")
		if got := parseRolloutWaveForScope(canary, nil).position(key, nil); got != RolloutUpdated {
			t.Fatalf("position in an updated-only wave = %q, want updated", got)
		}
		if got := parseRolloutWaveForScope(canary, nil).position(spokeRef("spoke-a").Key(), nil); got != RolloutWaiting {
			t.Fatalf("target outside the updated-only wave = %q, want waiting", got)
		}
		unstructured.RemoveNestedField(canary.Object, "status", "updatedClusters")
		if got := parseRolloutWaveForScope(canary, nil).position(key, nil); got != "" {
			t.Fatalf("position on a settled wave = %q", got)
		}
	})

	t.Run("edited OneTime profile keeps its applied target delivered", func(t *testing.T) {
		edge := findByName(t, cps, "edge")
		sum := findSummaryFor(summaries, edge, "spoke-a")
		_ = unstructured.SetNestedField(sum.Object, "OneTime", "spec", "clusterProfileSpec", "syncMode")
		_ = unstructured.SetNestedField(edge.Object, "OneTime", "spec", "syncMode")
		_ = unstructured.SetNestedField(edge.Object, int64(150), "spec", "tier")
		d := readTestDelivery(edge, []*unstructured.Unstructured{sum}, ScopeReadFromCoverage(fleetCoverage()), testDeliveryOptions{})
		for _, td := range d.Targets {
			if td.Detail.Ref.Name == "spoke-a" && td.Detail.State != StateDelivered {
				t.Fatalf("OneTime spoke-a state = %q, want delivered", td.Detail.State)
			}
		}
	})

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

	// Targets wait even with room in the published wave.
	openSlot := canary.DeepCopy()
	_ = unstructured.SetNestedField(openSlot.Object, "50%", "spec", "maxUpdate")
	_ = unstructured.SetNestedSlice(openSlot.Object, []any{first, second, third}, "status", "matchingClusters")
	dOpen := readTestDelivery(openSlot, summaries, fleetRead, testDeliveryOptions{Registrations: allRegs})
	if dOpen.StateCounts[StateWaiting] != 2 {
		t.Fatalf("open wave: waiting=%d, want 2", dOpen.StateCounts[StateWaiting])
	}

	// Full wave with 1 failing and 1 non-failing: waiting yes, halted no.
	mixed := openSlot.DeepCopy()
	_ = unstructured.SetNestedSlice(mixed.Object, []any{first, second}, "status", "updatingClusters", "clusters")
	dMixed := readTestDelivery(mixed, summaries, fleetRead, testDeliveryOptions{Registrations: allRegs})
	if dMixed.StateCounts[StateWaiting] != 1 || len(dMixed.RolloutHaltedBy) != 0 {
		t.Fatalf("mixed wave: waiting=%d haltedBy=%+v", dMixed.StateCounts[StateWaiting], dMixed.RolloutHaltedBy)
	}
	var spokeC *targetDelivery
	for i := range dMixed.Targets {
		if dMixed.Targets[i].Detail.Ref.Name == "spoke-c" {
			spokeC = &dMixed.Targets[i]
		}
	}
	if spokeC == nil || spokeC.Detail.Reason != "Sveltos has not reached this cluster in the current rollout" {
		t.Fatalf("mixed wave waiting reason = %+v", spokeC)
	}

	// Every visible holder has a recorded non-retrying failure.
	var haltedSummaries []*unstructured.Unstructured
	for _, ref := range []map[string]any{first, second} {
		name := ref["name"].(string)
		sum := findSummaryFor(summaries, mixed, name)
		if sum == nil {
			sum = haltedSummaries[0].DeepCopy()
			sum.SetName("canary-" + name)
			_ = unstructured.SetNestedField(sum.Object, name, "spec", "clusterName")
			labels := sum.GetLabels()
			labels["projectsveltos.io/cluster-name"] = name
			sum.SetLabels(labels)
		}
		_ = unstructured.SetNestedSlice(sum.Object, []any{
			map[string]any{"featureID": "Resources", "status": "FailedNonRetriable", "failureMessage": "terminal failure"},
		}, "status", "featureSummaries")
		haltedSummaries = append(haltedSummaries, sum)
	}
	halted := mixed.DeepCopy()
	_ = unstructured.SetNestedField(halted.Object, int64(2), "spec", "maxUpdate")
	dHalted := readTestDelivery(halted, haltedSummaries, fleetRead, testDeliveryOptions{Registrations: allRegs})
	if dHalted.StateCounts[StateWaiting] != 1 || len(dHalted.RolloutHaltedBy) != 2 ||
		dHalted.RolloutHaltedBy[0].Name != "spoke-a" || dHalted.RolloutHaltedBy[1].Name != "spoke-b" {
		t.Fatalf("halted wave = %+v", dHalted)
	}

	failedWaiter := haltedSummaries[0].DeepCopy()
	failedWaiter.SetName("canary-spoke-c")
	_ = unstructured.SetNestedField(failedWaiter.Object, "spoke-c", "spec", "clusterName")
	waiterLabels := failedWaiter.GetLabels()
	waiterLabels["projectsveltos.io/cluster-name"] = "spoke-c"
	failedWaiter.SetLabels(waiterLabels)
	dFailedWaiter := readTestDelivery(halted, append(slices.Clone(haltedSummaries), failedWaiter), fleetRead, testDeliveryOptions{Registrations: allRegs})
	if dFailedWaiter.StateCounts[StateWaiting] != 0 || len(dFailedWaiter.RolloutHaltedBy) != 2 {
		t.Fatalf("halted wave with a previously failed waiter = %+v", dFailedWaiter)
	}

	for _, limit := range []any{nil, int64(0), "0", "0%"} {
		unlimited := halted.DeepCopy()
		if limit == nil {
			unstructured.RemoveNestedField(unlimited.Object, "spec", "maxUpdate")
		} else if err := unstructured.SetNestedField(unlimited.Object, limit, "spec", "maxUpdate"); err != nil {
			t.Fatal(err)
		}
		d := readTestDelivery(unlimited, haltedSummaries, fleetRead, testDeliveryOptions{Registrations: allRegs})
		if d.StateCounts[StateWaiting] != 1 || len(d.RolloutHaltedBy) != 0 {
			t.Fatalf("maxUpdate %v: waiting=%d haltedBy=%+v, want 1/empty", limit, d.StateCounts[StateWaiting], d.RolloutHaltedBy)
		}
	}

	hidden := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "hidden", "name": "private"}
	_ = unstructured.SetNestedSlice(halted.Object, []any{first, second, hidden}, "status", "updatingClusters", "clusters")
	dPartial := readTestDelivery(halted, haltedSummaries, fleetRead, testDeliveryOptions{
		Registrations: allRegs, TargetNamespaceAllowed: func(ns string) bool { return ns == "fleet" },
	})
	if dPartial.StateCounts[StateWaiting] != 1 || len(dPartial.RolloutHaltedBy) != 0 {
		t.Fatalf("partially visible wave = %+v", dPartial)
	}

	// A progressing holder keeps the target waiting.
	progressing := canary.DeepCopy()
	_ = unstructured.SetNestedSlice(progressing.Object, []any{second, third}, "status", "matchingClusters")
	_ = unstructured.SetNestedSlice(progressing.Object, []any{second}, "status", "updatingClusters", "clusters")
	dProg := readTestDelivery(progressing, summaries, fleetRead, testDeliveryOptions{Registrations: allRegs})
	var progSpokeC *targetDelivery
	for i := range dProg.Targets {
		if dProg.Targets[i].Detail.Ref.Name == "spoke-c" {
			progSpokeC = &dProg.Targets[i]
		}
	}
	if len(dProg.RolloutHaltedBy) != 0 || progSpokeC == nil || progSpokeC.Detail.State != StateWaiting ||
		progSpokeC.Detail.Reason != "Sveltos has not reached this cluster in the current rollout" {
		t.Fatalf("progressing single-slot waiting = %+v haltedBy=%+v", progSpokeC, dProg.RolloutHaltedBy)
	}
}

func TestRolloutWaitingPrecisionAndOneTime(t *testing.T) {
	cps, _, summaries, clusters, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	canary := findByName(t, cps, "canary-config")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	holder := findSummaryFor(summaries, canary, "spoke-a")
	oldSummary := holder.DeepCopy()
	terminalFailure := []any{map[string]any{"featureID": "Resources", "status": "FailedNonRetriable", "failureMessage": "terminal failure"}}
	_ = unstructured.SetNestedSlice(holder.Object, terminalFailure, "status", "featureSummaries")
	summaries = []*unstructured.Unstructured{holder}
	oldSummary.SetName("canary-config-sveltos-spoke-b")
	_ = unstructured.SetNestedField(oldSummary.Object, "spoke-b", "spec", "clusterName")
	_ = unstructured.SetNestedSlice(oldSummary.Object, []any{
		map[string]any{"featureID": "Resources", "status": "Provisioned"},
	}, "status", "featureSummaries")
	withPreviousRevision := append(slices.Clone(summaries), oldSummary)

	t.Run("paused cluster is not waiting and does not halt rollout", func(t *testing.T) {
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("fleet", "spoke-b", true, true),
		}
		d := readTestDelivery(canary, withPreviousRevision, fleetRead, testDeliveryOptions{Registrations: regs})
		if d.StateCounts[StateWaiting] != 0 || len(d.RolloutHaltedBy) != 0 {
			t.Fatalf("paused spoke-b: waiting=%d haltedBy=%+v, want 0/empty", d.StateCounts[StateWaiting], d.RolloutHaltedBy)
		}
		if target := d.Targets[1].Detail; target.State != StatePaused || target.Reason != "Cluster reconciliation is paused" {
			t.Fatalf("paused spoke-b = %+v, want paused with its reconciliation reason", target)
		}
	})

	t.Run("paused cluster with an old failure keeps it and is not shown as waiting for a slot", func(t *testing.T) {
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("fleet", "spoke-b", true, true),
		}
		failedBefore := oldSummary.DeepCopy()
		_ = unstructured.SetNestedSlice(failedBefore.Object, terminalFailure, "status", "featureSummaries")
		d := readTestDelivery(canary, append(slices.Clone(summaries), failedBefore), fleetRead, testDeliveryOptions{Registrations: regs})
		if target := d.Targets[1].Detail; target.State != StateFailed || target.RolloutPosition != "" {
			t.Fatalf("paused, failed spoke-b = %q position %q, want failed without a rollout position", target.State, target.RolloutPosition)
		}
	})

	t.Run("unready cluster waits for the current revision without halting rollout", func(t *testing.T) {
		regs := []*unstructured.Unstructured{
			makeReadySveltosCluster("fleet", "spoke-a", true, false),
			makeReadySveltosCluster("fleet", "spoke-b", false, false),
		}
		d := readTestDelivery(canary, withPreviousRevision, fleetRead, testDeliveryOptions{Registrations: regs})
		if d.StateCounts[StateWaiting] != 1 || len(d.RolloutHaltedBy) != 0 {
			t.Fatalf("unready spoke-b: waiting=%d haltedBy=%+v, want 1/empty", d.StateCounts[StateWaiting], d.RolloutHaltedBy)
		}
		if d.Targets[1].Detail.State != StateWaiting {
			t.Fatalf("unready spoke-b state = %q, want waiting", d.Targets[1].Detail.State)
		}
	})

	t.Run("unread candidate stays unknown and unread holder prevents halt", func(t *testing.T) {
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
		dCandUncovered := readTestDelivery(multi, summaries, onlyFleet, testDeliveryOptions{Registrations: regs})
		if dCandUncovered.StateCounts[StateWaiting] != 0 || len(dCandUncovered.RolloutHaltedBy) != 0 {
			t.Fatalf("candidate ns uncovered: waiting=%d halted=%+v", dCandUncovered.StateCounts[StateWaiting], dCandUncovered.RolloutHaltedBy)
		}
		if dCandUncovered.Targets[1].Detail.State != StateUnknown {
			t.Fatalf("candidate ns uncovered state = %q, want unknown", dCandUncovered.Targets[1].Detail.State)
		}

		onlyOther := ScopeRead{Covers: func(ns string) bool { return ns == "other" }}
		dWaveUncovered := readTestDelivery(multi, summaries, onlyOther, testDeliveryOptions{Registrations: regs})
		if dWaveUncovered.StateCounts[StateWaiting] != 1 || len(dWaveUncovered.RolloutHaltedBy) != 0 {
			t.Fatalf("updating wave ns uncovered: waiting=%d halted=%+v", dWaveUncovered.StateCounts[StateWaiting], dWaveUncovered.RolloutHaltedBy)
		}
	})

	t.Run("new OneTime target goes through wave limit while existing summary skips spec diff", func(t *testing.T) {
		oneTime := canary.DeepCopy()
		_ = unstructured.SetNestedField(oneTime.Object, "OneTime", "spec", "syncMode")
		d := readTestDelivery(oneTime, summaries, fleetRead, testDeliveryOptions{Registrations: clusters})
		var spokeA, spokeB *targetDelivery
		for i := range d.Targets {
			switch d.Targets[i].Detail.Ref.Name {
			case "spoke-a":
				spokeA = &d.Targets[i]
			case "spoke-b":
				spokeB = &d.Targets[i]
			}
		}
		if spokeA == nil || spokeA.Detail.RolloutPosition != RolloutUpdating {
			t.Fatalf("existing OneTime target spoke-a = %+v, want updating", spokeA)
		}
		if spokeB == nil || spokeB.Detail.State != StateWaiting || spokeB.Detail.RolloutPosition != RolloutWaiting {
			t.Fatalf("new OneTime target spoke-b = %+v, want waiting", spokeB)
		}
		wave := parseRolloutWaveForScope(oneTime, nil)
		key := spokeA.Detail.Ref.Key()
		delete(wave.updatingSet, key)
		wave.updatedSet[key] = true
		if got := wave.position(key, spokeA.Summary); got != RolloutUpdated {
			t.Fatalf("existing OneTime target in updatedClusters = %q, want updated", got)
		}
		delete(wave.updatedSet, key)
		if got := wave.position(key, spokeA.Summary); got != "" {
			t.Fatalf("existing OneTime target outside both lists = %q, want no position", got)
		}
	})

	t.Run("down or unready registrations wait for the current revision", func(t *testing.T) {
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
		regsPullDown[1].SetAnnotations(map[string]string{PauseAnnotation: "true", CAPIPauseAnnotation: ""})
		dPull := readTestDelivery(canary, summaries, fleetRead, testDeliveryOptions{Registrations: regsPullDown})
		if dPull.StateCounts[StateWaiting] != 1 || len(dPull.RolloutHaltedBy) != 1 || dPull.RolloutHaltedBy[0].Name != "spoke-a" {
			t.Fatalf("ready pull-mode Down spoke-b must be eligible and halted behind spoke-a, got waiting=%d halted=%+v", dPull.StateCounts[StateWaiting], dPull.RolloutHaltedBy)
		}

		regsPushDown := []*unstructured.Unstructured{
			mkSC("spoke-a", false, true, "Healthy"),
			mkSC("spoke-b", false, true, "Down"),
		}
		dPush := readTestDelivery(canary, summaries, fleetRead, testDeliveryOptions{Registrations: regsPushDown})
		if dPush.StateCounts[StateWaiting] != 1 || len(dPush.RolloutHaltedBy) != 0 {
			t.Fatalf("push-mode Down spoke-b must wait without halting the rollout, got waiting=%d halted=%+v", dPush.StateCounts[StateWaiting], dPush.RolloutHaltedBy)
		}

		regsPullUnready := []*unstructured.Unstructured{
			mkSC("spoke-a", false, true, "Healthy"),
			mkSC("spoke-b", true, false, "Down"),
		}
		dUnready := readTestDelivery(canary, summaries, fleetRead, testDeliveryOptions{Registrations: regsPullUnready})
		if dUnready.StateCounts[StateWaiting] != 1 || len(dUnready.RolloutHaltedBy) != 0 {
			t.Fatalf("unready pull-mode spoke-b must wait without halting the rollout, got waiting=%d halted=%+v", dUnready.StateCounts[StateWaiting], dUnready.RolloutHaltedBy)
		}
	})

	t.Run("CAPI Cluster readiness matches ControlPlaneInitialized condition or status.initialization.controlPlaneInitialized", func(t *testing.T) {
		makeCAPIProfile := func(apiVersion string) *unstructured.Unstructured {
			refA := map[string]any{"apiVersion": apiVersion, "kind": "Cluster", "namespace": "fleet", "name": "capi-a"}
			refB := map[string]any{"apiVersion": apiVersion, "kind": "Cluster", "namespace": "fleet", "name": "capi-b"}
			profile := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "capi-canary", nil,
				map[string]any{
					"syncMode":        "Continuous",
					"maxUpdate":       int64(1),
					"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}},
				},
				map[string]any{
					"matchingClusters": []any{refA, refB},
					"updatingClusters": map[string]any{"clusters": []any{refA}},
					"failedClusters": []any{map[string]any{
						"clusterRef": refA, "failureMessage": "update failed",
					}},
				})
			profile.SetUID("uid-capi-canary")
			return profile
		}
		capiProf := makeCAPIProfile(CAPIGroup + "/v1beta2")
		holderSummaries := []*unstructured.Unstructured{makeSummary("fleet", "capi-canary-capi-a", "ClusterProfile", capiProf.GetName(), string(capiProf.GetUID()), "Cluster", "capi-a", "Continuous", terminalFailure)}
		mkCAPI := func(name string, status map[string]any) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster",
				"metadata": map[string]any{"namespace": "fleet", "name": name},
				"status":   status,
			}}
		}
		// Ready via status.initialization.controlPlaneInitialized only (older fields absent).
		dInitTrue := readTestDelivery(capiProf, holderSummaries, fleetRead, testDeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
			},
		})
		if dInitTrue.StateCounts[StateWaiting] != 1 || len(dInitTrue.RolloutHaltedBy) != 1 || dInitTrue.RolloutHaltedBy[0].Name != "capi-a" {
			t.Fatalf("CAPI controlPlaneInitialized=true must be eligible and halted behind capi-a, got waiting=%d halted=%+v", dInitTrue.StateCounts[StateWaiting], dInitTrue.RolloutHaltedBy)
		}

		// Not ready when controlPlaneInitialized=false even if older fields are absent or Ready condition is set.
		dInitFalse := readTestDelivery(capiProf, holderSummaries, fleetRead, testDeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": false}}),
			},
		})
		if dInitFalse.StateCounts[StateWaiting] != 1 || len(dInitFalse.RolloutHaltedBy) != 0 {
			t.Fatalf("CAPI controlPlaneInitialized=false must wait without halting the rollout, got waiting=%d halted=%+v", dInitFalse.StateCounts[StateWaiting], dInitFalse.RolloutHaltedBy)
		}

		for _, version := range []string{"v1beta1", "v1beta2"} {
			t.Run(version+" ControlPlaneInitialized condition", func(t *testing.T) {
				apiVersion := CAPIGroup + "/" + version
				profile := makeCAPIProfile(apiVersion)
				status := map[string]any{"conditions": []any{map[string]any{"type": "ControlPlaneInitialized", "status": "True"}}}
				labels := map[string]any{"env": "demo"}
				regA := makeTestUnstructured(apiVersion, "Cluster", "fleet", "capi-a", labels, nil, status)
				regB := makeTestUnstructured(apiVersion, "Cluster", "fleet", "capi-b", labels, nil, status)
				dCond := readTestDelivery(profile, holderSummaries, fleetRead, testDeliveryOptions{
					Registrations: []*unstructured.Unstructured{regA, regB},
				})
				target := Ref{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "capi-b"}
				if dCond.StateCounts[StateWaiting] != 1 || len(dCond.RolloutHaltedBy) != 1 || dCond.RolloutHaltedBy[0].Name != "capi-a" ||
					!slices.ContainsFunc(dCond.Targets, func(row targetDelivery) bool {
						return row.Detail.Ref.Key() == target.Key() && row.Detail.State == StateWaiting && row.Detail.RolloutPosition == RolloutWaiting
					}) {
					t.Fatalf("initialized CAPI target must be waiting and halted behind capi-a: %+v", dCond)
				}
				if version == "v1beta1" {
					exp := explainTargeting(targetingInput{
						Profile:             profile,
						Cluster:             target,
						Registration:        regB,
						SiblingProfilesRead: ScopeRead{Complete: true},
					})
					if exp.Verdict != VerdictUnknown {
						t.Fatalf("selector explanation for initialized v1beta1 CAPI = %+v, want unknown", exp)
					}
				}
			})
		}

		// A target without ControlPlaneInitialized still waits for the revision.
		dOtherCond := readTestDelivery(capiProf, holderSummaries, fleetRead, testDeliveryOptions{
			Registrations: []*unstructured.Unstructured{
				mkCAPI("capi-a", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}),
				mkCAPI("capi-b", map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}),
			},
		})
		if dOtherCond.StateCounts[StateWaiting] != 1 || len(dOtherCond.RolloutHaltedBy) != 0 {
			t.Fatalf("CAPI Ready condition alone must wait without halting the rollout, got waiting=%d", dOtherCond.StateCounts[StateWaiting])
		}
	})

	t.Run("paused profile does not fill a rollout wave", func(t *testing.T) {
		pausedCanary := canary.DeepCopy()
		pausedCanary.SetAnnotations(map[string]string{PauseAnnotation: "true"})
		if parseRolloutWaveForScope(pausedCanary, nil).active {
			t.Fatal("active must be false on paused profile")
		}
	})
}

func TestReadDeliveryRolloutAtFleetScale(t *testing.T) {
	const total = 300
	matching := make([]any, total)
	registrations := make([]*unstructured.Unstructured, total)
	for i := range total {
		name := fmt.Sprintf("spoke-%03d", i)
		matching[i] = map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       name,
		}
		registrations[i] = makeReadySveltosCluster("fleet", name, true, false)
	}

	for _, tt := range []struct {
		name     string
		updated  int
		updating int
	}{
		{name: "full wave", updating: 150},
		{name: "last wave", updated: total - 2, updating: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			profile := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "fleet-rollout", nil,
				map[string]any{"syncMode": "Continuous", "maxUpdate": int64(tt.updating)},
				map[string]any{
					"matchingClusters": matching,
					"updatedClusters":  map[string]any{"clusters": matching[:tt.updated]},
					"updatingClusters": map[string]any{"clusters": matching[tt.updated : tt.updated+tt.updating]},
				},
			)
			profile.SetUID("fleet-rollout-uid")
			read := testNamespaceScope("fleet")
			read.Complete = true
			d := readTestDelivery(profile, nil, read, testDeliveryOptions{Registrations: registrations})
			wantWaiting := total - tt.updated - tt.updating
			if len(d.Targets) != total || d.StateCounts[StateWaiting] != wantWaiting {
				t.Fatalf("rollout counts = %+v, want total=%d waiting=%d", d.StateCounts, total, wantWaiting)
			}
			for _, target := range d.Targets {
				if target.Detail.State == StateWaiting {
					reason := target.Detail.Reason
					if reason != "Sveltos has not reached this cluster in the current rollout" {
						t.Fatalf("unexpected waiting reason (len=%d): %q", len(reason), reason)
					}
					break
				}
			}
		})
	}
}

func TestFeatureDrift(t *testing.T) {
	cps, _, summaries, _, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	t.Run("platform-guardrails reports reconciled drift and podinfo has none", func(t *testing.T) {
		pg := findByName(t, cps, "platform-guardrails")
		d := readTestDelivery(pg, summaries, fleetRead, testDeliveryOptions{})
		if !slices.ContainsFunc(d.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets != 0 {
			t.Fatalf("platform-guardrails drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(d.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets)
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
		dp := readTestDelivery(podinfo, summaries, fleetRead, testDeliveryOptions{})
		if slices.ContainsFunc(dp.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(dp, ScopeRead{}).DriftTargets != 0 {
			t.Fatalf("podinfo should not have drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(dp.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(dp, ScopeRead{}).DriftTargets)
		}
	})

	t.Run("failing feature is never marked drift reconciled and counts in DriftTargets", func(t *testing.T) {
		pg := findByName(t, cps, "platform-guardrails")
		sum := findSummaryFor(summaries, pg, "spoke-a")
		fs := nestedSlice(sum.Object, "status", "featureSummaries")
		fs[0].(map[string]any)["status"] = "Failed"
		d := readTestDelivery(pg, []*unstructured.Unstructured{sum}, fleetRead, testDeliveryOptions{})
		if !slices.ContainsFunc(d.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }) || testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets != 1 {
			t.Fatalf("unreconciled drift: hasDrift=%v driftTargets=%d", slices.ContainsFunc(d.Targets, func(target targetDelivery) bool { return target.Detail.HasDrift }), testProfileDeliveryRollup(d, ScopeRead{}).DriftTargets)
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

func TestRolloutHiddenWaveMemberAndPercentageInvariance(t *testing.T) {
	onlyTeamA := func(ns string) bool { return ns == "team-a" }
	teamARead := ScopeRead{Covers: onlyTeamA}
	visibleRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a"}
	visibleRefB := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-b"}
	hiddenRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-b", "name": "hidden-1"}
	hiddenRef2 := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "secret-b", "name": "hidden-2"}
	regA := makeReadySveltosCluster("team-a", "spoke-a", true, false)
	regB := makeReadySveltosCluster("team-a", "spoke-b", true, false)

	t.Run("a hidden holder establishes an active wave without disclosing its identity", func(t *testing.T) {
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
		dWithout := readTestDelivery(mkCP(nil), nil, teamARead, testDeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA},
			TargetNamespaceAllowed: onlyTeamA,
		})
		dWith := readTestDelivery(mkCP([]any{hiddenRef}), nil, teamARead, testDeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA},
			TargetNamespaceAllowed: onlyTeamA,
		})
		if len(dWithout.Targets) != 1 || len(dWith.Targets) != 1 {
			t.Fatalf("targets len: without=%d with=%d", len(dWithout.Targets), len(dWith.Targets))
		}
		a, b := dWithout.Targets[0].Detail, dWith.Targets[0].Detail
		if a.State != StateNotStarted || b.State != StateWaiting || b.RolloutPosition != RolloutWaiting || strings.Contains(b.Reason, "hidden-1") || len(dWith.RolloutHaltedBy) != 0 {
			t.Fatalf("unexpected state or hidden holder disclosure: without=%+v with=%+v", a, b)
		}
		if len(dWithout.Targets) != len(dWith.Targets) || dWithout.Partial != dWith.Partial {
			t.Fatalf("hidden wave holder changed target count or coverage: without=%+v with=%+v", dWithout.StateCounts, dWith.StateCounts)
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
		dSmall := readTestDelivery(mkPctCP([]any{visibleRef, visibleRefB}), nil, teamARead, testDeliveryOptions{
			Registrations:          []*unstructured.Unstructured{regA, regB},
			TargetNamespaceAllowed: onlyTeamA,
		})
		dLarge := readTestDelivery(mkPctCP([]any{visibleRef, visibleRefB, hiddenRef, hiddenRef2}), nil, teamARead, testDeliveryOptions{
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
		if smallB.State != StateWaiting || smallB.State != largeB.State || smallB.Reason != largeB.Reason {
			t.Fatalf("hidden matches changed percentage rollout state: small=%+v large=%+v", smallB, largeB)
		}
		planSmall := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{mkPctCP([]any{visibleRef, visibleRefB})}, nil, onlyTeamA)
		planLarge := PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{mkPctCP([]any{visibleRef, visibleRefB, hiddenRef, hiddenRef2})}, nil, onlyTeamA)
		if !slices.Equal(planSmall.SveltosClusterNamespaces, planLarge.SveltosClusterNamespaces) {
			t.Fatalf("hidden matches changed percentage plan: small=%+v large=%+v", planSmall, planLarge)
		}
	})
}

func TestSummaryIsProvisionedOnlyOnceEveryConfiguredFeatureIs(t *testing.T) {
	summary := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"clusterProfileSpec": map[string]any{
			"policyRefs":        []any{map[string]any{"name": "config"}},
			"kustomizationRefs": []any{map[string]any{"name": "overlay"}},
		}},
		"status": map[string]any{"featureSummaries": []any{
			map[string]any{"featureID": "Resources", "status": "Provisioned"},
		}},
	}}
	if isSummaryProvisioned(summary) {
		t.Fatal("a summary with an unreported Kustomize feature still holds its rollout slot")
	}
	_ = unstructured.SetNestedSlice(summary.Object, []any{
		map[string]any{"featureID": "Resources", "status": "Provisioned"},
		map[string]any{"featureID": "Kustomize", "status": "Provisioned"},
	}, "status", "featureSummaries")
	if !isSummaryProvisioned(summary) {
		t.Fatal("a summary with every configured feature provisioned has released its slot")
	}
}
