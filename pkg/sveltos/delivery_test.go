package sveltos

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func fleetCoverage() *resourceapi.Coverage {
	ns := resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)
	return &resourceapi.Coverage{
		Status: resourceapi.CoverageComplete,
		Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns},
		Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: ns},
		Gaps:   []resourceapi.Gap{},
	}
}

func TestScopeReadFromCoverage(t *testing.T) {
	manyNS := make([]string, 65)
	for i := range manyNS {
		manyNS[i] = fmt.Sprintf("ns-%02d", i)
	}
	cappedSet := resourceapi.Names(manyNS, resourceapi.RESTSetLimit)
	if cappedSet.Names != nil || cappedSet.Count != 65 {
		t.Fatalf("expected capped NameSet with Names=nil and Count=65, got %+v", cappedSet)
	}

	tests := []struct {
		name            string
		cov             *resourceapi.Coverage
		ns              string
		wantComplete    bool
		wantClusterComp bool
		wantCovers      bool
	}{
		{
			name: "nil coverage is unknown",
			cov:  nil,
			ns:   "fleet",
		},
		{
			name:            "complete cluster scope",
			cov:             &resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeCluster}, Read: &resourceapi.Scope{Type: resourceapi.ScopeCluster}},
			ns:              "fleet",
			wantComplete:    true,
			wantClusterComp: true,
		},
		{
			name:            "complete all namespaces unnarrowed",
			cov:             &resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}, Read: &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}},
			ns:              "fleet",
			wantComplete:    true,
			wantClusterComp: false,
			wantCovers:      true,
		},
		{
			name: "narrowed all namespaces does not cover arbitrary namespace",
			cov: &resourceapi.Coverage{
				Status:     resourceapi.CoverageComplete,
				Scope:      resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:       &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				NarrowedBy: []resourceapi.Narrowing{resourceapi.NarrowedByUserAccess},
			},
			ns: "fleet",
		},
		{
			name: "partial all namespaces does not cover",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Gaps:   []resourceapi.Gap{{Code: readreason.KindSyncPending, Namespaces: resourceapi.UnknownNames()}},
			},
			ns: "fleet",
		},
		{
			name:       "listed namespaces covers member",
			cov:        fleetCoverage(),
			ns:         "fleet",
			wantCovers: true,
		},
		{
			name:       "listed namespaces does not cover non-member",
			cov:        fleetCoverage(),
			ns:         "other",
			wantCovers: false,
		},
		{
			name: "capped namespaces (>64, Names omitted) conservatively reports unknown",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoverageComplete,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: cappedSet},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: cappedSet},
			},
			ns:         "ns-00",
			wantCovers: false,
		},
		{
			name: "unknown status rejects named namespace read",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoverageStatus("unknown"),
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
			},
			ns:         "fleet",
			wantCovers: false,
		},
		{
			name: "unrecognized scope type rejects named namespace read",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoverageComplete,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeType("tenant")},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
			},
			ns:         "fleet",
			wantCovers: false,
		},
		{
			name: "unrecognized read type rejects read",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoverageComplete,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeType("tenant")},
			},
			ns:         "fleet",
			wantCovers: false,
		},
		{
			name: "incompatible namespaces scope with all_namespaces read is rejected",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoverageComplete,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
			},
			ns:         "fleet",
			wantCovers: false,
		},
		{
			name: "valid partial read preserves named membership for read namespace",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
				Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden, Namespaces: resourceapi.Names([]string{"other"}, resourceapi.RESTSetLimit)}},
			},
			ns:         "fleet",
			wantCovers: true,
		},
		{
			name: "valid partial read does not cover gap namespace",
			cov: &resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: resourceapi.Names([]string{"fleet"}, resourceapi.RESTSetLimit)},
				Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden, Namespaces: resourceapi.Names([]string{"other"}, resourceapi.RESTSetLimit)}},
			},
			ns:         "other",
			wantCovers: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScopeReadFromCoverage(tc.cov)
			if got.Complete != tc.wantComplete || got.ClusterComplete != tc.wantClusterComp || got.coversNamespace(tc.ns) != tc.wantCovers {
				t.Fatalf("ScopeRead = (Complete=%v, ClusterComplete=%v, Covers(%q)=%v), want (%v, %v, %v)",
					got.Complete, got.ClusterComplete, tc.ns, got.coversNamespace(tc.ns),
					tc.wantComplete, tc.wantClusterComp, tc.wantCovers)
			}
		})
	}

	// Uncapped ScopeRead covers namespaces past the 64-namespace wire cap.
	uncappedSet := make(map[string]bool, len(manyNS))
	for _, ns := range manyNS {
		uncappedSet[ns] = true
	}
	uncapped := ScopeRead{Covers: func(ns string) bool { return uncappedSet[ns] }}
	if !uncapped.coversNamespace("ns-64") {
		t.Fatal("uncapped ScopeRead must cover ns-64 even though wire Coverage omits Names past 64")
	}
}

func TestEffectiveFeatureState(t *testing.T) {
	tests := []struct {
		name             string
		feature          map[string]any
		dryRun           bool
		wantDisplay      string
		wantFailing      bool
		wantRetrying     bool
		wantNonRetriable bool
		wantCleaning     bool
		wantFailMsg      string
		wantLastApplied  string
	}{
		{
			name:            "provisioned",
			feature:         map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-05T21:00:00Z"},
			wantDisplay:     "Provisioned",
			wantLastApplied: "2026-12-05T21:00:00Z",
		},
		{
			name:        "failed",
			feature:     map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "boom", "consecutiveFailures": float64(3)},
			wantDisplay: "Failed",
			wantFailing: true,
			wantFailMsg: "boom",
		},
		{
			name:             "failed non-retriable",
			feature:          map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": "cannot manage"},
			wantDisplay:      "FailedNonRetriable",
			wantFailing:      true,
			wantNonRetriable: true,
			wantFailMsg:      "cannot manage",
		},
		{
			name:         "retrying failure stays failing while Provisioning",
			feature:      map[string]any{"featureID": "Resources", "status": "Provisioning", "failureMessage": "health check failed", "consecutiveFailures": int64(5)},
			wantDisplay:  "Failed · retrying",
			wantFailing:  true,
			wantRetrying: true,
			wantFailMsg:  "health check failed",
		},
		{
			name:        "dry run benign failure message normalized to Dry run",
			feature:     map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": dryRunMessage, "lastAppliedTime": "2026-12-05T21:04:29Z"},
			dryRun:      true,
			wantDisplay: "Dry run",
			wantFailMsg: "",
		},
		{
			name:        "dry run message on non-dry-run profile is still a failure",
			feature:     map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": dryRunMessage},
			dryRun:      false,
			wantDisplay: "Failed",
			wantFailing: true,
			wantFailMsg: dryRunMessage,
		},
		{
			name:        "dry run raw-object Provisioning without retry failure normalizes to Dry run",
			feature:     map[string]any{"featureID": "Resources", "status": "Provisioning", "lastAppliedTime": "2026-12-05T21:04:21Z"},
			dryRun:      true,
			wantDisplay: "Dry run",
		},
		{
			name:         "dry run never erases a real retrying failure",
			feature:      map[string]any{"featureID": "Resources", "status": "Provisioning", "failureMessage": "template error", "consecutiveFailures": float64(2)},
			dryRun:       true,
			wantDisplay:  "Failed · retrying",
			wantFailing:  true,
			wantRetrying: true,
			wantFailMsg:  "template error",
		},
		{
			name:         "removing marks cleaning",
			feature:      map[string]any{"featureID": "Resources", "status": "AgentRemoving"},
			wantDisplay:  "AgentRemoving",
			wantCleaning: true,
		},
		{
			name:        "empty status reads Not reported",
			feature:     map[string]any{"featureID": "Resources"},
			wantDisplay: "Not reported",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EffectiveFeatureState(tc.feature, tc.dryRun)
			if got.DisplayStatus != tc.wantDisplay ||
				got.Failing != tc.wantFailing ||
				got.Retrying != tc.wantRetrying ||
				got.NonRetriable != tc.wantNonRetriable ||
				got.Cleaning != tc.wantCleaning ||
				got.FailureMessage != tc.wantFailMsg ||
				got.LastAppliedTime != tc.wantLastApplied {
				t.Fatalf("EffectiveFeatureState = %+v, want display=%q failing=%v retrying=%v nonRetriable=%v cleaning=%v msg=%q lastApplied=%q",
					got, tc.wantDisplay, tc.wantFailing, tc.wantRetrying, tc.wantNonRetriable, tc.wantCleaning, tc.wantFailMsg, tc.wantLastApplied)
			}
		})
	}
}

func TestReadDeliveryV118Cases(t *testing.T) {
	cps, ps, summaries, _, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	unseen := map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1",
		"kind":       "SveltosCluster",
		"namespace":  "other",
		"name":       "unseen",
	}

	t.Run("partial rollout without counting Managing as delivered", func(t *testing.T) {
		podinfo := findByName(t, cps, "podinfo")
		d := ReadDeliveryWithOptions(podinfo, summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d, fleetRead).Breakdown != "1/2 delivered · 1 failed" || testProfileDeliveryRollup(d, fleetRead).Counts.Total != 2 || d.StateCounts[StateDelivered] != 1 || d.StateCounts[StateFailed] != 1 || (testProfileDeliveryRollup(d, fleetRead).Counts.Failed+testProfileDeliveryRollup(d, fleetRead).Counts.WouldConflict) != 1 {
			t.Fatalf("podinfo delivery = %+v", d)
		}
		src := extractProfileSource(podinfo)
		if src.RepositoryURL != "https://stefanprodan.github.io/podinfo" ||
			src.ChartVersion != "version set per cluster" ||
			src.ChartName != "podinfo/podinfo" {
			t.Fatalf("podinfo source = %+v", src)
		}

		monitoring := ReadDeliveryWithOptions(findByName(t, cps, "podinfo-monitoring"), summaries, fleetRead, DeliveryOptions{})
		if monitoring.Targets[0].Detail.State != StateBlocked || testProfileDeliveryRollup(monitoring, fleetRead).State != StateBlocked {
			t.Fatalf("podinfo-monitoring worst=%q board=%q", monitoring.Targets[0].Detail.State, testProfileDeliveryRollup(monitoring, fleetRead).State)
		}

		teamA := findByName(t, ps, "team-a")
		teamADel := ReadDeliveryWithOptions(teamA, summaries, fleetRead, DeliveryOptions{})
		teamASrc := extractProfileSource(teamA)
		if testProfileDeliveryRollup(teamADel, fleetRead).Breakdown != "2/2 delivered" || teamASrc.Label != "1 ConfigMap/Secret" {
			t.Fatalf("team-a label=%q source=%+v", testProfileDeliveryRollup(teamADel, fleetRead).Breakdown, teamASrc)
		}
	})

	t.Run("templated repository and chart fields preserve literal version", func(t *testing.T) {
		templated := findByName(t, cps, "podinfo")
		_ = unstructured.SetNestedSlice(templated.Object, []any{
			map[string]any{
				"chartName":     "podinfo/{{ .Cluster.metadata.name }}",
				"repositoryURL": "{{ .Cluster.metadata.annotations.repository }}",
				"chartVersion":  "6.17.0",
			},
		}, "spec", "helmCharts")
		src := extractProfileSource(templated)
		if src.RepositoryURL != "repository set per cluster" || src.ChartName != "chart set per cluster" || src.ChartVersion != "6.17.0" {
			t.Fatalf("templated source = %+v", src)
		}
	})

	t.Run("missing configured feature stays visible and withholds cluster delivery", func(t *testing.T) {
		configured := findByName(t, cps, "podinfo")
		_ = unstructured.SetNestedSlice(configured.Object, []any{map[string]any{"kind": "ConfigMap"}}, "spec", "policyRefs")
		// Copy the updated spec into the summaries so rollout position is current.
		caughtUp := make([]*unstructured.Unstructured, 0, len(summaries))
		for _, s := range summaries {
			cp := s.DeepCopy()
			for _, o := range cp.GetOwnerReferences() {
				if o.UID == configured.GetUID() {
					_ = unstructured.SetNestedMap(cp.Object, configured.Object["spec"].(map[string]any), "spec", "clusterProfileSpec")
				}
			}
			caughtUp = append(caughtUp, cp)
		}
		d := ReadDeliveryWithOptions(configured, caughtUp, fleetRead, DeliveryOptions{})
		hasResources := slices.ContainsFunc(d.Targets[0].Detail.Features, func(f FeatureDetail) bool {
			return f.FeatureID == "Resources" && f.Status == "Not reported"
		})
		if !hasResources || testProfileDeliveryRollup(d, fleetRead).Breakdown != "0/2 delivered · 1 failed · 1 awaiting status" {
			t.Fatalf("configured delivery: label=%q target0=%+v", testProfileDeliveryRollup(d, fleetRead).Breakdown, d.Targets[0])
		}
	})

	t.Run("summary holding older spec reads as previous version", func(t *testing.T) {
		configured := findByName(t, cps, "podinfo")
		_ = unstructured.SetNestedSlice(configured.Object, []any{map[string]any{"kind": "ConfigMap"}}, "spec", "policyRefs")
		d := ReadDeliveryWithOptions(configured, summaries, fleetRead, DeliveryOptions{})
		var spokeA *TargetDelivery
		for i := range d.Targets {
			if d.Targets[i].Detail.Ref.Name == "spoke-a" {
				spokeA = &d.Targets[i]
				break
			}
		}
		if spokeA == nil || spokeA.Detail.State != StatePrevious || spokeA.Detail.RolloutPosition != RolloutPrevious {
			t.Fatalf("spoke-a = %+v, want previous", spokeA)
		}
		if testProfileDeliveryRollup(d, fleetRead).Breakdown != "0/2 delivered · 1 failed · 1 in progress" {
			t.Fatalf("label = %q", testProfileDeliveryRollup(d, fleetRead).Breakdown)
		}
	})

	t.Run("exact owner UIDs and Profile namespace isolation", func(t *testing.T) {
		base := findByName(t, ps, "team-a")
		other := base.DeepCopy()
		other.SetNamespace("other")
		other.SetUID("other-uid")
		_ = unstructured.SetNestedSlice(other.Object, []any{unseen}, "status", "matchingClusters")
		dOther := ReadDeliveryWithOptions(other, summaries, fleetRead, DeliveryOptions{})
		if dOther.Targets[0].Summary != nil {
			t.Fatalf("expected no summary for other namespace/uid, got %v", dOther.Targets[0].Summary)
		}

		// Same UID in another namespace must neither keep cross-namespace matches nor join fleet summaries.
		wrongNS := base.DeepCopy()
		wrongNS.SetNamespace("other")
		dWrongNS := ReadDeliveryWithOptions(wrongNS, summaries, fleetRead, DeliveryOptions{})
		if len(dWrongNS.Targets) != 0 || len(dWrongNS.Cleanup) != 0 {
			t.Fatalf("cross-namespace Profile joined fleet targets/summaries: targets=%+v cleanup=%+v", dWrongNS.Targets, dWrongNS.Cleanup)
		}

		replaced := base.DeepCopy()
		replaced.SetUID("new-uid")
		dReplaced := ReadDeliveryWithOptions(replaced, summaries, fleetRead, DeliveryOptions{})
		for _, row := range dReplaced.Targets {
			if row.Detail.State != StateNotStarted {
				t.Fatalf("recreated profile expected notStarted, got %+v", row)
			}
		}
	})

	t.Run("namespace coverage is evidence for absence", func(t *testing.T) {
		base := findByName(t, cps, "podinfo")
		mc := nestedSlice(base.Object, "status", "matchingClusters")
		_ = unstructured.SetNestedSlice(base.Object, append(slices.Clone(mc), unseen), "status", "matchingClusters")
		d := ReadDeliveryWithOptions(base, summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d, fleetRead).Breakdown != "≥1/3 delivered · ≥1 failed · 1 unread" {
			t.Fatalf("label = %q", testProfileDeliveryRollup(d, fleetRead).Breakdown)
		}
		gotStates := []TargetState{d.Targets[0].Detail.State, d.Targets[1].Detail.State, d.Targets[2].Detail.State}
		wantStates := []TargetState{StateFailed, StateUnknown, StateDelivered}
		if !slices.Equal(gotStates, wantStates) {
			t.Fatalf("states = %v", gotStates)
		}

		notStarted := ReadDeliveryWithOptions(findByName(t, cps, "podinfo"), nil, fleetRead, DeliveryOptions{})
		if notStarted.Targets[0].Detail.State != StateNotStarted || testProfileDeliveryRollup(notStarted, fleetRead).Breakdown != "0/2 delivered · 2 awaiting status" {
			t.Fatalf("notStarted = %+v", notStarted)
		}

		unknown := ReadDeliveryWithOptions(findByName(t, cps, "podinfo"), nil, ScopeRead{}, DeliveryOptions{})
		if unknown.Targets[0].Detail.State != StateUnknown || testProfileDeliveryRollup(unknown, ScopeRead{}).Breakdown != "Delivery unknown · 2 awaiting status" {
			t.Fatalf("unknown = %+v", unknown)
		}
	})

	t.Run("dry run applied nothing and OneTime mode note", func(t *testing.T) {
		preview := ReadDeliveryWithOptions(findByName(t, cps, "podinfo-upgrade-preview"), summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(preview, fleetRead).Breakdown != "2 targets · nothing applied" {
			t.Fatalf("preview label = %q", testProfileDeliveryRollup(preview, fleetRead).Breakdown)
		}
		for _, row := range preview.Targets {
			if row.Detail.State != StateDryRun {
				t.Fatalf("unexpected dry run target: %+v", row)
			}
		}
		if preview.Targets[0].Detail.Features[0].Status != "Dry run" {
			t.Fatalf("dry run feature status = %q", preview.Targets[0].Detail.Features[0].Status)
		}
		if got := modeNote("OneTime"); got == nil || got.Code != "one_time" || got.Text != "OneTime: later spec changes are not applied" {
			t.Fatalf("OneTime ModeNote = %+v", got)
		}

		// Real failures outrank the dry-run state.
		previewProf := findByName(t, cps, "podinfo-upgrade-preview")
		sumA := preview.Targets[0].Summary.DeepCopy()
		sumB := preview.Targets[1].Summary.DeepCopy()
		sumA.Object["status"] = map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "repo 500"}},
		}
		dOneFail := ReadDeliveryWithOptions(previewProf, []*unstructured.Unstructured{sumA, sumB}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(dOneFail, fleetRead).Breakdown != "Dry run · 1 failed" || testProfileDeliveryRollup(dOneFail, fleetRead).State != StateFailed {
			t.Fatalf("dry run 1 real failure: label=%q board=%q", testProfileDeliveryRollup(dOneFail, fleetRead).Breakdown, testProfileDeliveryRollup(dOneFail, fleetRead).State)
		}
		sumB.Object["status"] = map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioning", "failureMessage": "repo 500", "consecutiveFailures": int64(2)}},
		}
		dTwoFail := ReadDeliveryWithOptions(previewProf, []*unstructured.Unstructured{sumA, sumB}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(dTwoFail, fleetRead).Breakdown != "Dry run · 2 failed" || testProfileDeliveryRollup(dTwoFail, fleetRead).State != StateFailed {
			t.Fatalf("dry run 2 real failures (incl retry): label=%q board=%q", testProfileDeliveryRollup(dTwoFail, fleetRead).Breakdown, testProfileDeliveryRollup(dTwoFail, fleetRead).State)
		}
	})

	t.Run("paused keeps recorded failures visible and qualifies missing summary", func(t *testing.T) {
		for _, annVal := range []string{"true", ""} {
			paused := findByName(t, cps, "podinfo")
			paused.SetAnnotations(map[string]string{PauseAnnotation: annVal})
			if !isPaused(paused) || !PauseAnnotationPresent(paused) {
				t.Fatalf("annotation %q should mark profile paused", annVal)
			}
			d := ReadDeliveryWithOptions(paused, summaries, fleetRead, DeliveryOptions{})
			if testProfileDeliveryRollup(d, fleetRead).Breakdown != "1/2 delivered · 1 failed · Paused" {
				t.Fatalf("paused label = %q", testProfileDeliveryRollup(d, fleetRead).Breakdown)
			}
			noSums := ReadDeliveryWithOptions(paused, nil, fleetRead, DeliveryOptions{})
			if noSums.Targets[0].Detail.State != StatePaused {
				t.Fatalf("paused missing summary absence = %q", noSums.Targets[0].Detail.State)
			}
		}
	})

	t.Run("paused profile with nil matchingClusters does not claim zero targets", func(t *testing.T) {
		paused := findByName(t, cps, "podinfo")
		paused.Object["status"] = map[string]any{
			"reconciliationSuspended": true,
			"suspensionReason":        "ClusterProfile is paused",
		}
		d := ReadDeliveryWithOptions(paused, summaries, fleetRead, DeliveryOptions{})
		if !d.Paused || !d.TargetsNotEvaluated || testProfileDeliveryRollup(d, fleetRead).Breakdown != "Targets not evaluated" || len(d.Cleanup) != 0 || len(d.Targets) != 0 {
			t.Fatalf("targetsNotEvaluated delivery = %+v", d)
		}

		empty := findByName(t, cps, "podinfo")
		empty.Object["status"] = map[string]any{"matchingClusters": []any{}}
		dEmpty := ReadDeliveryWithOptions(empty, nil, fleetRead, DeliveryOptions{})
		if dEmpty.TargetsNotEvaluated || testProfileDeliveryRollup(dEmpty, fleetRead).Breakdown != "No matching clusters" || testProfileDeliveryRollup(dEmpty, fleetRead).Counts.Total != 0 {
			t.Fatalf("empty matchingClusters = %+v", dEmpty)
		}
	})

	t.Run("cleanup outside target count and failedClusters filtered with UID check", func(t *testing.T) {
		base := findByName(t, cps, "podinfo")
		mc := nestedSlice(base.Object, "status", "matchingClusters")
		first := mc[0].(map[string]any)
		former := mc[1].(map[string]any)
		changed := base.DeepCopy()
		changed.Object["status"] = map[string]any{
			"matchingClusters": []any{first},
			"failedClusters":   []any{map[string]any{"clusterRef": former, "failureMessage": "old failure"}},
		}
		d := ReadDeliveryWithOptions(changed, summaries, fleetRead, DeliveryOptions{})
		if len(d.Targets) != 1 || len(d.Cleanup) != 1 || !d.Cleanup[0].Unmatched || d.Cleanup[0].Ref.Name != "spoke-b" || testProfileDeliveryRollup(d, fleetRead).Breakdown != "1/1 delivered · 1 cleanup record" {
			t.Fatalf("former target cleanup = %+v", d)
		}

		// UID mismatch on failedClusters for a current target must be ignored.
		firstWithUID := map[string]any{
			"apiVersion": first["apiVersion"],
			"kind":       first["kind"],
			"namespace":  first["namespace"],
			"name":       first["name"],
			"uid":        "uid-current",
		}
		staleRef := map[string]any{
			"apiVersion": first["apiVersion"],
			"kind":       first["kind"],
			"namespace":  first["namespace"],
			"name":       first["name"],
			"uid":        "uid-old",
		}
		uidMismatch := base.DeepCopy()
		uidMismatch.Object["status"] = map[string]any{
			"matchingClusters": []any{firstWithUID},
			"failedClusters":   []any{map[string]any{"clusterRef": staleRef, "failureMessage": "stale cluster uid"}},
		}
		dUID := ReadDeliveryWithOptions(uidMismatch, summaries, fleetRead, DeliveryOptions{})
		if dUID.Targets[0].Detail.State != StateDelivered || dUID.Targets[0].Detail.ProfileFailure != "" {
			t.Fatalf("UID-mismatched failedCluster should be ignored, got %+v", dUID.Targets[0])
		}
	})

	t.Run("prior Provisioned kept beside profile failure without counting delivery", func(t *testing.T) {
		base := findByName(t, cps, "podinfo")
		first := nestedSlice(base.Object, "status", "matchingClusters")[0]
		changed := base.DeepCopy()
		changed.Object["status"] = map[string]any{
			"matchingClusters": []any{first},
			"failedClusters":   []any{map[string]any{"clusterRef": first, "failureMessage": "update failed"}},
		}
		d := ReadDeliveryWithOptions(changed, summaries, fleetRead, DeliveryOptions{})
		row := d.Targets[0]
		if row.Detail.State != StateFailed || row.Detail.ProfileFailure != "update failed" ||
			len(row.Detail.Features) != 1 || row.Detail.Features[0].Status != "Provisioned" ||
			testProfileDeliveryRollup(d, fleetRead).Breakdown != "0/1 delivered · 1 failed · 1 cleanup record" {
			t.Fatalf("profile failure delivery = %+v", d)
		}
	})

	t.Run("losing Helm claimant is in conflict and keeps independent failures", func(t *testing.T) {
		rivalProfile := findByName(t, cps, "podinfo-rival")
		rival := ReadDeliveryWithOptions(rivalProfile, summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(rival, fleetRead).Breakdown != "0/1 delivered · 1 failed" || rival.StateCounts[StateFailed] != 0 || rival.Targets[0].Detail.State != StateConflict {
			t.Fatalf("rival = %+v", rival)
		}
		if len(rival.Targets[0].Detail.HelmReleases) != 1 || !strings.Contains(rival.Targets[0].Detail.HelmReleases[0].ConflictMessage, "podinfo-sveltos-spoke-a") {
			t.Fatalf("rival helmReleases = %+v", rival.Targets[0].Detail.HelmReleases)
		}

		// DryRun conflict -> wouldConflict.
		dryRival := rivalProfile.DeepCopy()
		_ = unstructured.SetNestedField(dryRival.Object, "DryRun", "spec", "syncMode")
		dDryRival := ReadDeliveryWithOptions(dryRival, summaries, fleetRead, DeliveryOptions{})
		if dDryRival.Targets[0].Detail.State != StateWouldConflict || testProfileDeliveryRollup(dDryRival, fleetRead).State != StateWouldConflict {
			t.Fatalf("dryRival state=%q boardState=%q", dDryRival.Targets[0].Detail.State, testProfileDeliveryRollup(dDryRival, fleetRead).State)
		}

		// Independent Resources failure outranks Helm conflict.
		mixed := rival.Targets[0].Summary.DeepCopy()
		fs := nestedSlice(mixed.Object, "status", "featureSummaries")
		_ = unstructured.SetNestedSlice(mixed.Object, append(slices.Clone(fs), map[string]any{"featureID": "Resources", "status": "Failed"}), "status", "featureSummaries")
		dMixed := ReadDeliveryWithOptions(rivalProfile, []*unstructured.Unstructured{mixed}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(dMixed, fleetRead).Breakdown != "0/1 delivered · 1 failed" || dMixed.Targets[0].Detail.State != StateFailed {
			t.Fatalf("mixed failure + conflict = %+v", dMixed)
		}
	})

	t.Run("blocked and provisioning targets are not failures", func(t *testing.T) {
		monProfile := findByName(t, cps, "podinfo-monitoring")
		mon := ReadDeliveryWithOptions(monProfile, summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(mon, fleetRead).Breakdown != "1/2 delivered · 1 blocked" ||
			mon.Targets[0].Detail.State != StateBlocked {
			t.Fatalf("monitoring = %+v", mon)
		}
		waiting := mon.Targets[0].Summary.DeepCopy()
		ready := mon.Targets[1].Summary.DeepCopy()
		waiting.Object["status"] = map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}},
		}
		dProv := ReadDeliveryWithOptions(monProfile, []*unstructured.Unstructured{ready, waiting}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(dProv, fleetRead).Breakdown != "1/2 delivered · 1 in progress" || dProv.Targets[0].Detail.State != StateProvisioning {
			t.Fatalf("provisioning = %+v", dProv)
		}
	})

	t.Run("worst first ordering and DryRun board bucket before summaries", func(t *testing.T) {
		podinfo := ReadDeliveryWithOptions(findByName(t, cps, "podinfo"), summaries, fleetRead, DeliveryOptions{})
		if podinfo.Targets[0].Detail.State != StateFailed || podinfo.Targets[1].Detail.State != StateDelivered {
			t.Fatalf("podinfo ordering = %+v", podinfo)
		}

		preview := findByName(t, cps, "podinfo-upgrade-preview")
		noSums := ReadDeliveryWithOptions(preview, nil, fleetRead, DeliveryOptions{})
		if noSums.Targets[0].Detail.State != StateNotStarted || testProfileDeliveryRollup(noSums, fleetRead).State != StateNotStarted {
			t.Fatalf("dry run without summaries: worst=%q board=%q", noSums.Targets[0].Detail.State, testProfileDeliveryRollup(noSums, fleetRead).State)
		}
		untargeted := preview.DeepCopy()
		untargeted.Object["status"] = map[string]any{"matchingClusters": []any{}}
		dUntargeted := ReadDeliveryWithOptions(untargeted, nil, fleetRead, DeliveryOptions{})
		if len(dUntargeted.Targets) != 0 || testProfileDeliveryRollup(dUntargeted, fleetRead).State != StateDryRun {
			t.Fatalf("untargeted dry run: targets=%v board=%q", dUntargeted.Targets, testProfileDeliveryRollup(dUntargeted, fleetRead).State)
		}
	})

	t.Run("active summary beats terminating summary for same target and matched cleaning stays in total", func(t *testing.T) {
		base := findByName(t, cps, "podinfo")
		dBase := ReadDeliveryWithOptions(base, summaries, fleetRead, DeliveryOptions{})
		active := dBase.Targets[1].Summary.DeepCopy() // spoke-a Provisioned
		terminating := active.DeepCopy()
		terminating.SetName(active.GetName() + "-old")
		terminating.SetUID("old-sum-uid")
		_ = unstructured.SetNestedField(terminating.Object, "2026-12-05T20:00:00Z", "metadata", "deletionTimestamp")
		_ = unstructured.SetNestedSlice(terminating.Object, []any{map[string]any{"featureID": "Helm", "status": "Removing"}}, "status", "featureSummaries")

		// Both terminating (first) and active present: active must win for the target row, while terminating lands in cleanup.
		dBoth := ReadDeliveryWithOptions(base, []*unstructured.Unstructured{terminating, active}, fleetRead, DeliveryOptions{})
		var spokeA TargetDelivery
		for _, r := range dBoth.Targets {
			if r.Detail.Ref.Name == "spoke-a" {
				spokeA = r
			}
		}
		if spokeA.Detail.State != StateDelivered || len(dBoth.Cleanup) != 1 || !dBoth.Cleanup[0].Cleaning {
			t.Fatalf("active tie-break failed: spokeA=%+v cleanup=%+v", spokeA, dBoth.Cleanup)
		}

		// Terminating-only failing summary: state is failed AND Cleaning is true, and target stays in counts.Total.
		termFailed := terminating.DeepCopy()
		_ = unstructured.SetNestedSlice(termFailed.Object, []any{
			map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "uninstall failed"},
		}, "status", "featureSummaries")
		dTermFail := ReadDeliveryWithOptions(base, []*unstructured.Unstructured{termFailed}, fleetRead, DeliveryOptions{})
		for _, r := range dTermFail.Targets {
			if r.Detail.Ref.Name == "spoke-a" {
				spokeA = r
			}
		}
		if spokeA.Detail.State != StateFailed || !spokeA.Detail.Cleaning || testProfileDeliveryRollup(dTermFail, fleetRead).Counts.Total != 2 || len(dTermFail.Cleanup) != 1 || dTermFail.Cleanup[0].RecordedState != StateFailed {
			t.Fatalf("terminating failing summary: spokeA=%+v counts=%+v cleanup=%+v", spokeA, testProfileDeliveryRollup(dTermFail, fleetRead).Counts, dTermFail.Cleanup)
		}
	})
}

func TestReadDeliveryLiveEKSFixture(t *testing.T) {
	cps, ps, summaries, clusters, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	allProfiles := append(slices.Clone(cps), ps...)

	wantByProfile := map[string]struct {
		state     TargetState
		label     string
		total     int
		attention int
	}{
		"baseline":                {StateDelivered, "2/2 delivered", 2, 0},
		"canary-config":           {StateFailed, "0/2 delivered · 1 failed · 1 waiting for rollout", 2, 1},
		"edge":                    {StateDelivered, "2/2 delivered", 2, 0},
		"experimental-flags":      {StatePaused, "Targets not evaluated", 0, 0},
		"guardrails-next":         {StateDryRun, "2 targets · nothing applied", 2, 0},
		"platform-guardrails":     {StateDelivered, "2/2 delivered", 2, 0},
		"podinfo":                 {StateFailed, "1/2 delivered · 1 failed", 2, 1},
		"podinfo-monitoring":      {StateBlocked, "1/2 delivered · 1 blocked", 2, 0},
		"podinfo-rival":           {StateConflict, "0/1 delivered · 1 failed", 1, 1},
		"podinfo-upgrade-preview": {StateDryRun, "2 targets · nothing applied", 2, 0},
		"prod-only":               {"", "No matching clusters", 0, 0},
		"team-quotas":             {StateDryRun, "2 targets · nothing applied", 2, 0},
		"tier1-observability":     {StateFailed, "0/1 delivered · 1 failed", 1, 1},
		"team-a":                  {StateDelivered, "2/2 delivered", 2, 0},
	}

	if len(allProfiles) != len(wantByProfile) {
		t.Fatalf("expected %d profiles in EKS fixture, got %d", len(wantByProfile), len(allProfiles))
	}

	for _, p := range allProfiles {
		name := p.GetName()
		want, ok := wantByProfile[name]
		if !ok {
			t.Fatalf("unexpected profile %q in EKS fixture", name)
		}
		t.Run(name, func(t *testing.T) {
			d := ReadDeliveryWithOptions(p, summaries, fleetRead, DeliveryOptions{Registrations: clusters})
			rollup := testProfileDeliveryRollup(d, fleetRead)
			if rollup.State != want.state || rollup.Breakdown != want.label ||
				rollup.Counts.Total != want.total || rollup.Counts.Failed+rollup.Counts.WouldConflict != want.attention {
				t.Fatalf("%s: delivery rollup = %+v, want %+v", name, rollup, want)
			}
		})
	}

	t.Run("canary-config spoke-a failed and spoke-b waiting with rollout halted", func(t *testing.T) {
		canary := findByName(t, cps, "canary-config")
		d := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{Registrations: clusters})
		if len(d.Targets) != 2 ||
			d.Targets[0].Detail.Ref.Name != "spoke-a" || d.Targets[0].Detail.State != StateFailed || d.Targets[0].Detail.RolloutPosition != RolloutCurrent || !strings.Contains(d.Targets[0].Detail.Reason, "canary-ready") ||
			d.Targets[1].Detail.Ref.Name != "spoke-b" || d.Targets[1].Detail.State != StateWaiting || d.Targets[1].Detail.RolloutPosition != RolloutWaiting ||
			d.Targets[1].Detail.Reason != "Waiting for a rollout slot: the update on spoke-a is failing" ||
			len(d.RolloutHaltedBy) != 1 || d.RolloutHaltedBy[0].Name != "spoke-a" {
			t.Fatalf("canary targets = %+v haltedBy=%+v", d.Targets, d.RolloutHaltedBy)
		}

		// Without registrations, Radar cannot verify holder eligibility, so it omits inferred waiting/halted attribution and shows spoke-b's recorded state (notStarted).
		dNoReg := ReadDeliveryWithOptions(canary, summaries, fleetRead, DeliveryOptions{})
		if dNoReg.Targets[1].Detail.State != StateNotStarted || len(dNoReg.RolloutHaltedBy) != 0 {
			t.Fatalf("without registrations: spoke-b=%+v haltedBy=%+v, want notStarted and not halted", dNoReg.Targets[1].Detail, dNoReg.RolloutHaltedBy)
		}

		// Retrying cycle: mutating canary's summary feature to Provisioning keeps spoke-a Failed.
		retrying := make([]*unstructured.Unstructured, 0, len(summaries))
		for _, s := range summaries {
			cp := s.DeepCopy()
			for _, o := range cp.GetOwnerReferences() {
				if o.UID == canary.GetUID() {
					fs := nestedSlice(cp.Object, "status", "featureSummaries")
					for _, item := range fs {
						if fm, ok := item.(map[string]any); ok {
							fm["status"] = "Provisioning"
						}
					}
				}
			}
			retrying = append(retrying, cp)
		}
		dRetry := ReadDeliveryWithOptions(canary, retrying, fleetRead, DeliveryOptions{})
		if dRetry.Targets[0].Detail.State != StateFailed ||
			dRetry.Targets[0].Detail.Features[0].Status != "Failed · retrying" ||
			dRetry.Targets[0].Detail.Features[0].ConsecutiveFailures <= 0 {
			t.Fatalf("retrying canary target = %+v", dRetry.Targets[0])
		}
	})

	t.Run("team-quotas keeps DryRun timestamp as attempt evidence, not lastApplied", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas")
		d := ReadDeliveryWithOptions(tq, summaries, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d, fleetRead).LastApplied != "" {
			t.Fatalf("team-quotas lastApplied = %q, want empty on DryRun", testProfileDeliveryRollup(d, fleetRead).LastApplied)
		}
		if len(d.Targets) == 0 || d.Targets[0].Detail.LastAttemptTime != "2026-12-05T21:04:21Z" {
			t.Fatalf("team-quotas target lastAttemptTime = %+v, want 2026-12-05T21:04:21Z", d.Targets)
		}
	})
}

func TestPauseStates(t *testing.T) {
	tests := []struct {
		name      string
		kind      string
		ann       map[string]string
		suspended bool
		reason    string
		wantState PauseState
		wantLabel string
	}{
		{"active", "ClusterProfile", nil, false, "", PauseActive, ""},
		{"clusterprofile pause requested", "ClusterProfile", map[string]string{PauseAnnotation: "true"}, false, "", PauseRequested, "Pause requested"},
		{"profile paused on annotation alone", "Profile", map[string]string{PauseAnnotation: ""}, false, "", PausePaused, "Paused"},
		{"clusterprofile paused with status", "ClusterProfile", map[string]string{PauseAnnotation: "true"}, true, "ClusterProfile is paused", PausePaused, "Paused"},
		{"resume requested", "ClusterProfile", nil, true, "ClusterProfile is paused", PauseResumeRequested, "Resume requested"},
		{"profile resume requested", "Profile", nil, true, "Profile is paused", PauseResumeRequested, "Resume requested"},
		{"other suspension reason", "ClusterProfile", nil, true, "Cluster is paused", PauseSuspended, "Suspended"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       tc.kind,
				"metadata":   map[string]any{"name": "p"},
			}}
			if tc.ann != nil {
				u.SetAnnotations(tc.ann)
			}
			if tc.suspended || tc.reason != "" {
				u.Object["status"] = map[string]any{
					"reconciliationSuspended": tc.suspended,
					"suspensionReason":        tc.reason,
				}
			}
			facts := DescribeObject(u)
			if facts.Profile.PauseState != tc.wantState || facts.Profile.ReconciliationLabel != tc.wantLabel {
				t.Fatalf("DescribeObject got (%q, %q), want (%q, %q)", facts.Profile.PauseState, facts.Profile.ReconciliationLabel, tc.wantState, tc.wantLabel)
			}
			detail, err := BuildProfileDetail(ProfileDetailInput{Profile: u})
			if err != nil {
				t.Fatalf("BuildProfileDetail: %v", err)
			}
			if detail.PauseState != tc.wantState || detail.ReconciliationLabel != tc.wantLabel {
				t.Fatalf("BuildProfileDetail got (%q, %q), want (%q, %q)", detail.PauseState, detail.ReconciliationLabel, tc.wantState, tc.wantLabel)
			}
		})
	}
}

func TestHelmTargets(t *testing.T) {
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "p"},
		"spec": map[string]any{
			"helmCharts": []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo"},
				map[string]any{"releaseNamespace": "{{ .Cluster.metadata.namespace }}", "releaseName": "templated"},
				map[string]any{"releaseNamespace": "Bad_NS", "releaseName": "ok"},
			},
		},
	}}
	summary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "s", "namespace": "fleet"},
		"spec": map[string]any{
			"clusterProfileSpec": map[string]any{
				"helmCharts": []any{
					map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo.v1"},
					map[string]any{"releaseNamespace": "podinfo", "releaseName": "{{ .Cluster.metadata.name }}"},
				},
			},
		},
		"status": map[string]any{
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo.v1"},
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "spoke-a"},
			},
		},
	}}

	// With summary: reads summary.spec.clusterProfileSpec (not profile.spec) + helmReleaseSummaries, deduped.
	got := helmTargets(profile, summary)
	want := []HelmTarget{
		{ReleaseNamespace: "podinfo", ReleaseName: "podinfo.v1"},
		{ReleaseNamespace: "podinfo", ReleaseName: "spoke-a"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("helmTargets(profile, summary) = %+v, want %+v", got, want)
	}

	// Without summary: falls back to profile.spec, filtering templated & invalid entries.
	gotNoSum := helmTargets(profile, nil)
	wantNoSum := []HelmTarget{{ReleaseNamespace: "podinfo", ReleaseName: "podinfo"}}
	if !slices.Equal(gotNoSum, wantNoSum) {
		t.Fatalf("helmTargets(profile, nil) = %+v, want %+v", gotNoSum, wantNoSum)
	}
}

func TestReadDeliveryCappedVsUncappedCoverage(t *testing.T) {
	manyNS := make([]string, 65)
	for i := range manyNS {
		manyNS[i] = fmt.Sprintf("ns-%02d", i)
	}
	cappedSet := resourceapi.Names(manyNS, resourceapi.RESTSetLimit)
	cappedCov := &resourceapi.Coverage{
		Status: resourceapi.CoverageComplete,
		Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: cappedSet},
		Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: cappedSet},
	}
	uncappedSet := make(map[string]bool, len(manyNS))
	for _, ns := range manyNS {
		uncappedSet[ns] = true
	}
	uncappedRead := ScopeRead{Covers: func(ns string) bool { return uncappedSet[ns] }}
	cappedRead := ScopeReadFromCoverage(cappedCov)

	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "wide", "uid": "wide-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{
					"apiVersion": ClusterGroup + "/v1beta1",
					"kind":       "SveltosCluster",
					"namespace":  "ns-64",
					"name":       "spoke-64",
				},
			},
		},
	}}

	dUncapped := ReadDeliveryWithOptions(profile, nil, uncappedRead, DeliveryOptions{})
	if len(dUncapped.Targets) != 1 || dUncapped.Targets[0].Detail.State != StateNotStarted || dUncapped.Partial {
		t.Fatalf("uncapped delivery = state=%q partial=%v, want notStarted partial=false",
			dUncapped.Targets[0].Detail.State, dUncapped.Partial)
	}

	dCapped := ReadDeliveryWithOptions(profile, nil, cappedRead, DeliveryOptions{})
	if len(dCapped.Targets) != 1 || dCapped.Targets[0].Detail.State != StateUnknown || !dCapped.Partial {
		t.Fatalf("capped delivery = state=%q partial=%v, want unknown partial=true",
			dCapped.Targets[0].Detail.State, dCapped.Partial)
	}
}

func TestReadDeliverySummaryTieBreaksBothOrders(t *testing.T) {
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "app", "uid": "app-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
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
	}}
	makeSum := func(name, created, deleted, featStatus, failMsg string) *unstructured.Unstructured {
		meta := map[string]any{
			"name":              name,
			"namespace":         "fleet",
			"creationTimestamp": created,
			"ownerReferences": []any{
				map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "app-uid"},
			},
		}
		if deleted != "" {
			meta["deletionTimestamp"] = deleted
		}
		feat := map[string]any{"featureID": "Resources", "status": featStatus}
		if failMsg != "" {
			feat["failureMessage"] = failMsg
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata":   meta,
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{"featureSummaries": []any{feat}},
		}}
	}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	t.Run("newest creationTimestamp wins in both input orders", func(t *testing.T) {
		olderProv := makeSum("app-sveltos-spoke-a-old", "2026-12-05T10:00:00Z", "", "Provisioned", "")
		newerFail := makeSum("app-sveltos-spoke-a-new", "2026-12-05T11:00:00Z", "", "Failed", "newer failed")

		d1 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{olderProv, newerFail}, fleetRead, DeliveryOptions{})
		d2 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{newerFail, olderProv}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d1, ScopeRead{}).State != StateFailed || testProfileDeliveryRollup(d2, ScopeRead{}).State != StateFailed ||
			d1.Targets[0].Detail.SummaryRef.Name != "app-sveltos-spoke-a-new" ||
			d2.Targets[0].Detail.SummaryRef.Name != "app-sveltos-spoke-a-new" {
			t.Fatalf("timestamp tie-break order-dependent: d1=(%s,%s) d2=(%s,%s)",
				testProfileDeliveryRollup(d1, ScopeRead{}).State, d1.Targets[0].Detail.SummaryRef.Name,
				testProfileDeliveryRollup(d2, ScopeRead{}).State, d2.Targets[0].Detail.SummaryRef.Name)
		}
	})

	t.Run("name tie-break wins when creationTimestamps match in both input orders", func(t *testing.T) {
		sumA := makeSum("app-a", "2026-12-05T10:00:00Z", "", "Provisioned", "")
		sumB := makeSum("app-b", "2026-12-05T10:00:00Z", "", "Failed", "boom")

		d1 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{sumA, sumB}, fleetRead, DeliveryOptions{})
		d2 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{sumB, sumA}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d1, ScopeRead{}).State != StateDelivered || testProfileDeliveryRollup(d2, ScopeRead{}).State != StateDelivered ||
			d1.Targets[0].Detail.SummaryRef.Name != "app-a" ||
			d2.Targets[0].Detail.SummaryRef.Name != "app-a" {
			t.Fatalf("name tie-break order-dependent: d1=(%s,%s) d2=(%s,%s)",
				testProfileDeliveryRollup(d1, ScopeRead{}).State, d1.Targets[0].Detail.SummaryRef.Name,
				testProfileDeliveryRollup(d2, ScopeRead{}).State, d2.Targets[0].Detail.SummaryRef.Name)
		}
	})

	t.Run("non-terminating beats newer terminating in both input orders", func(t *testing.T) {
		active := makeSum("app-active", "2026-12-05T10:00:00Z", "", "Provisioned", "")
		terminating := makeSum("app-term", "2026-12-05T12:00:00Z", "2026-12-05T12:05:00Z", "Failed", "dying")

		d1 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{active, terminating}, fleetRead, DeliveryOptions{})
		d2 := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{terminating, active}, fleetRead, DeliveryOptions{})
		if testProfileDeliveryRollup(d1, ScopeRead{}).State != StateDelivered || testProfileDeliveryRollup(d2, ScopeRead{}).State != StateDelivered ||
			d1.Targets[0].Detail.SummaryRef.Name != "app-active" ||
			d2.Targets[0].Detail.SummaryRef.Name != "app-active" {
			t.Fatalf("non-terminating preference order-dependent: d1=(%s,%s) d2=(%s,%s)",
				testProfileDeliveryRollup(d1, ScopeRead{}).State, d1.Targets[0].Detail.SummaryRef.Name,
				testProfileDeliveryRollup(d2, ScopeRead{}).State, d2.Targets[0].Detail.SummaryRef.Name)
		}
	})
}

func TestHelmReleaseBadgeUsesSummarySnapshotSyncMode(t *testing.T) {
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "rival", "uid": "rival-uid"},
		"spec":       map[string]any{"syncMode": "DryRun"},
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
	}}
	makeSummary := func(summaryMode string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "rival-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "rival", "uid": "rival-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode": summaryMode,
				},
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{
						"featureID":      "Helm",
						"status":         "FailedNonRetriable",
						"failureMessage": "cannot manage chart podinfo/podinfo. ClusterSummary podinfo-sveltos-spoke-a managing it.",
					},
				},
				"helmReleaseSummaries": []any{
					map[string]any{
						"releaseNamespace": "podinfo",
						"releaseName":      "podinfo",
						"status":           "Conflict",
						"conflictMessage":  "ClusterSummary podinfo-sveltos-spoke-a managing it",
					},
				},
			},
		}}
	}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	// Profile switched to DryRun while summary snapshot is still Continuous:
	// target classifies as wouldConflict, release badge stays Conflict.
	dContinuous := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{makeSummary("Continuous")}, fleetRead, DeliveryOptions{})
	if dContinuous.Targets[0].Detail.State != StateWouldConflict ||
		len(dContinuous.Targets[0].Detail.HelmReleases) != 1 ||
		dContinuous.Targets[0].Detail.HelmReleases[0].Status != "Conflict" {
		t.Fatalf("Continuous summary snapshot: state=%q release=%+v",
			dContinuous.Targets[0].Detail.State, dContinuous.Targets[0].Detail.HelmReleases)
	}

	// Once summary snapshot switches to DryRun, release badge becomes Would conflict.
	dDryRun := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{makeSummary("DryRun")}, fleetRead, DeliveryOptions{})
	if dDryRun.Targets[0].Detail.State != StateWouldConflict ||
		len(dDryRun.Targets[0].Detail.HelmReleases) != 1 ||
		dDryRun.Targets[0].Detail.HelmReleases[0].Status != "Would conflict" {
		t.Fatalf("DryRun summary snapshot: state=%q release=%+v",
			dDryRun.Targets[0].Detail.State, dDryRun.Targets[0].Detail.HelmReleases)
	}
}

func TestRepeatsFeatureFailureUsesClippedText(t *testing.T) {
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "helm-app", "uid": "helm-app-uid"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}
	makeSummary := func(featureErr, releaseErr string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "helm-app-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "helm-app", "uid": "helm-app-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": featureErr},
				},
				"helmReleaseSummaries": []any{
					map[string]any{
						"releaseNamespace": "apps",
						"releaseName":      "app",
						"status":           "Managing",
						"chartVersion":     "1.0.0",
						"failureMessage":   releaseErr,
					},
				},
			},
		}}
	}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	// Feature error loses its "permission denied" suffix when clipped, so the
	// release error is no longer repeated in the sent feature text.
	clippedSum := makeSummary(strings.Repeat("x", 5000)+"permission denied", "permission denied")
	dClipped := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{clippedSum}, fleetRead, DeliveryOptions{})
	rel := dClipped.Targets[0].Detail.HelmReleases[0]
	if rel.RepeatsFeatureFailure || rel.FailureMessage != "permission denied" {
		t.Fatalf("clipped feature failure should not suppress release error: repeats=%v msg=%q", rel.RepeatsFeatureFailure, rel.FailureMessage)
	}
	facts := DescribeObject(clippedSum)
	if facts == nil || facts.Summary == nil || facts.Summary.HelmReleases[0].RepeatsFeatureFailure {
		t.Fatalf("DescribeObject clipped feature failure should not set RepeatsFeatureFailure: %+v", facts)
	}

	// Unclipped matching suffix naming the release marks RepeatsFeatureFailure=true.
	shortSum := makeSummary("upgrade apps/app failed: permission denied\n", "permission denied")
	dShort := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{shortSum}, fleetRead, DeliveryOptions{})
	if !dShort.Targets[0].Detail.HelmReleases[0].RepeatsFeatureFailure {
		t.Fatalf("expected RepeatsFeatureFailure=true when unclipped feature text names the release and ends with release error")
	}

	// Bare suffix or a different release name must not set RepeatsFeatureFailure.
	for _, featErr := range []string{
		"upgrade failed: permission denied\n",
		"upgrade apps/other failed: permission denied\n",
	} {
		dOther := ReadDeliveryWithOptions(profile, []*unstructured.Unstructured{makeSummary(featErr, "permission denied")}, fleetRead, DeliveryOptions{})
		if dOther.Targets[0].Detail.HelmReleases[0].RepeatsFeatureFailure {
			t.Fatalf("feature error %q should not suppress apps/app release error", featErr)
		}
	}
}

func TestTargetReasonPrefersSpecificFailureOverBookkeeping(t *testing.T) {
	conflict := `Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "podinfo-sveltos-spoke-b": the object has been modified`
	releases := []HelmReleaseDetail{{ReleaseNamespace: "podinfo", ReleaseName: "podinfo", FailureMessage: `chart "podinfo" matching 99.0.0 not found`}}
	features := []EffectiveFeature{{FeatureID: "Helm", Failing: true, FailureMessage: "helm install failed"}}

	if got := rawTargetReason(StateFailed, "", true, false, conflict, conflict, "", nil, "", "", features, releases, nil, nil); got != `podinfo/podinfo: chart "podinfo" matching 99.0.0 not found` {
		t.Fatalf("release failure should lead, got %q", got)
	}
	if got := rawTargetReason(StateFailed, "", true, false, conflict, "", "", nil, "", "", features, nil, nil, nil); got != "Helm: helm install failed" {
		t.Fatalf("feature failure should lead over profile failure, got %q", got)
	}
	if got := rawTargetReason(StateFailed, "", true, false, conflict, "summary failed", "", nil, "", "", nil, nil, nil, nil); got != "summary failed" {
		t.Fatalf("summary failure should lead over profile failure, got %q", got)
	}
	if got := rawTargetReason(StateFailed, "", true, false, conflict, "", "", nil, "", "", nil, nil, nil, nil); got != conflict {
		t.Fatalf("profile failure is the fallback, got %q", got)
	}
}

func TestDryRunPlanConflictsClassifyAsWouldConflict(t *testing.T) {
	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}

	mkProfile := func(syncMode string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "guardrails-next", "uid": "cp-gn"},
			"spec": map[string]any{
				"syncMode":   syncMode,
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
			},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
				},
			},
		}}
	}
	mkSummary := func(cluster, syncMode, featStatus string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "guardrails-next-sveltos-" + cluster,
				"namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      cluster,
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode":   syncMode,
					"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
				},
			},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": featStatus}},
			},
		}}
	}
	mkReport := func(cluster string, entries []any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"name":      "guardrails-next--sveltos--" + cluster,
				"namespace": "fleet",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": cluster},
			"status": map[string]any{"resourceReports": entries},
		}}
	}

	oneConflict := mkReport("spoke-a", []any{
		map[string]any{
			"action":   "Conflict",
			"message":  "secret-should-not-appear-in-reason",
			"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
		},
		map[string]any{
			"action":   "Create",
			"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "audit"},
		},
	})
	twoConflicts := mkReport("spoke-b", []any{
		map[string]any{
			"action":   "Conflict",
			"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
		},
		map[string]any{
			"action":   "Conflict",
			"resource": map[string]any{"group": "apps", "kind": "Deployment", "namespace": "platform-guardrails", "name": "enforcer"},
		},
	})
	noConflict := mkReport("spoke-a", []any{
		map[string]any{
			"action":   "Create",
			"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "audit"},
		},
	})

	t.Run("dry-run target with Conflict entry classifies as WouldConflict", func(t *testing.T) {
		p := mkProfile("DryRun")
		sums := []*unstructured.Unstructured{
			mkSummary("spoke-a", "DryRun", "Provisioning"),
			mkSummary("spoke-b", "DryRun", "Provisioning"),
		}
		d := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict, twoConflicts},
		})
		if d.Targets[0].Detail.State != StateWouldConflict || testProfileDeliveryRollup(d, fleetRead).State != StateWouldConflict {
			t.Fatalf("worst=%q boardState=%q, want wouldConflict", d.Targets[0].Detail.State, testProfileDeliveryRollup(d, fleetRead).State)
		}
		if d.StateCounts[StateWouldConflict] != 2 || (testProfileDeliveryRollup(d, fleetRead).Counts.Failed+testProfileDeliveryRollup(d, fleetRead).Counts.WouldConflict) != 2 || d.StateCounts[StateDryRun] != 0 {
			t.Fatalf("counts = %+v, want wouldConflict=2 attention=2 dryRun=0", testProfileDeliveryRollup(d, fleetRead).Counts)
		}
		if !strings.Contains(testProfileDeliveryRollup(d, fleetRead).Breakdown, "2 would conflict") {
			t.Fatalf("deliveryLabel = %q, want 2 would conflict", testProfileDeliveryRollup(d, fleetRead).Breakdown)
		}
		wantA := "ConfigMap platform-guardrails/guardrails would conflict with another profile"
		wantB := "ConfigMap platform-guardrails/guardrails and 1 more would conflict with another profile"
		if d.Targets[0].Detail.State != StateWouldConflict || d.Targets[0].Detail.Reason != wantA {
			t.Fatalf("spoke-a = %+v, want wouldConflict with %q", d.Targets[0].Detail, wantA)
		}
		if d.Targets[1].Detail.State != StateWouldConflict || d.Targets[1].Detail.Reason != wantB {
			t.Fatalf("spoke-b = %+v, want wouldConflict with %q", d.Targets[1].Detail, wantB)
		}
		if strings.Contains(d.Targets[0].Detail.Reason, "secret-should-not-appear") {
			t.Fatalf("plan conflict reason leaked report message: %q", d.Targets[0].Detail.Reason)
		}
	})

	t.Run("non-dry-run target ignores ClusterReport conflicts", func(t *testing.T) {
		p := mkProfile("Continuous")
		sums := []*unstructured.Unstructured{
			mkSummary("spoke-a", "Continuous", "Provisioned"),
			mkSummary("spoke-b", "Continuous", "Provisioned"),
		}
		d := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict, twoConflicts},
		})
		if d.Targets[0].Detail.State != StateDelivered || testProfileDeliveryRollup(d, fleetRead).State != StateDelivered || d.StateCounts[StateWouldConflict] != 0 || d.StateCounts[StateConflict] != 0 {
			t.Fatalf("non-dry-run profile affected by ClusterReport: worst=%q board=%q counts=%+v", d.Targets[0].Detail.State, testProfileDeliveryRollup(d, fleetRead).State, testProfileDeliveryRollup(d, fleetRead).Counts)
		}
	})

	t.Run("no ClusterReport or no Conflict action leaves DryRun unchanged", func(t *testing.T) {
		p := mkProfile("DryRun")
		sums := []*unstructured.Unstructured{
			mkSummary("spoke-a", "DryRun", "Provisioning"),
			mkSummary("spoke-b", "DryRun", "Provisioning"),
		}
		dNone := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{})
		if dNone.Targets[0].Detail.State != StateDryRun || testProfileDeliveryRollup(dNone, fleetRead).State != StateDryRun || dNone.StateCounts[StateDryRun] != 2 || dNone.StateCounts[StateWouldConflict] != 0 {
			t.Fatalf("without reports = worst=%q board=%q counts=%+v", dNone.Targets[0].Detail.State, testProfileDeliveryRollup(dNone, fleetRead).State, testProfileDeliveryRollup(dNone, fleetRead).Counts)
		}
		dClean := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{noConflict},
		})
		if dClean.Targets[0].Detail.State != StateDryRun || testProfileDeliveryRollup(dClean, fleetRead).State != StateDryRun || dClean.StateCounts[StateDryRun] != 2 || dClean.StateCounts[StateWouldConflict] != 0 {
			t.Fatalf("without conflict action = worst=%q board=%q counts=%+v", dClean.Targets[0].Detail.State, testProfileDeliveryRollup(dClean, fleetRead).State, testProfileDeliveryRollup(dClean, fleetRead).Counts)
		}
	})

	findTarget := func(t *testing.T, d Delivery, name string) TargetDelivery {
		t.Helper()
		for _, td := range d.Targets {
			if td.Detail.Ref.Name == name {
				return td
			}
		}
		t.Fatalf("target %q not found in %+v", name, d.Targets)
		return TargetDelivery{}
	}

	t.Run("syncMode mismatch between profile and summary ignores ClusterReport conflicts", func(t *testing.T) {
		// Profile switched from DryRun to Continuous while summary still records DryRun.
		pCont := mkProfile("Continuous")
		drySums := []*unstructured.Unstructured{mkSummary("spoke-a", "DryRun", "Provisioning")}
		dCont := ReadDeliveryWithOptions(pCont, drySums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict},
		})
		if dCont.StateCounts[StateWouldConflict] != 0 || dCont.StateCounts[StateConflict] != 0 || findTarget(t, dCont, "spoke-a").Detail.State == StateWouldConflict {
			t.Fatalf("profile=Continuous summary=DryRun counted plan conflict: counts=%+v targets=%+v", testProfileDeliveryRollup(dCont, fleetRead).Counts, dCont.Targets)
		}

		// Profile switched from Continuous to DryRun while summary still records Continuous.
		pDry := mkProfile("DryRun")
		contSums := []*unstructured.Unstructured{mkSummary("spoke-a", "Continuous", "Provisioned")}
		dDry := ReadDeliveryWithOptions(pDry, contSums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict},
		})
		if dDry.StateCounts[StateWouldConflict] != 0 || dDry.StateCounts[StateConflict] != 0 || testProfileDeliveryRollup(dDry, fleetRead).State != StatePrevious {
			t.Fatalf("profile=DryRun summary=Continuous counted plan conflict: board=%q counts=%+v targets=%+v", testProfileDeliveryRollup(dDry, fleetRead).State, testProfileDeliveryRollup(dDry, fleetRead).Counts, dDry.Targets)
		}
	})

	t.Run("stale ClusterReport preserves the previous-spec rollout state", func(t *testing.T) {
		// Spec mismatch (previous plan): profile policyRefs changed after summary snapshot.
		pEditedSpec := mkProfile("DryRun")
		_ = unstructured.SetNestedSlice(pEditedSpec.Object, []any{
			map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails-v2"},
		}, "spec", "policyRefs")
		sums := []*unstructured.Unstructured{mkSummary("spoke-a", "DryRun", "Provisioning")}
		dPrev := ReadDeliveryWithOptions(pEditedSpec, sums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict},
		})
		if dPrev.StateCounts[StateWouldConflict] != 0 || testProfileDeliveryRollup(dPrev, fleetRead).State != StatePrevious || findTarget(t, dPrev, "spoke-a").Detail.State == StateWouldConflict {
			t.Fatalf("previous plan classified as wouldConflict: board=%q state=%q counts=%+v", testProfileDeliveryRollup(dPrev, fleetRead).State, findTarget(t, dPrev, "spoke-a").Detail.State, testProfileDeliveryRollup(dPrev, fleetRead).Counts)
		}

		// Generation > 1 with matching specs still counts conflicts: ClusterReports carry no profile-generation field.
		pGen2 := mkProfile("DryRun")
		pGen2.SetGeneration(2)
		dGen2 := ReadDeliveryWithOptions(pGen2, sums, fleetRead, DeliveryOptions{
			Reports: []*unstructured.Unstructured{oneConflict},
		})
		if dGen2.StateCounts[StateWouldConflict] != 1 || testProfileDeliveryRollup(dGen2, fleetRead).State != StateWouldConflict || findTarget(t, dGen2, "spoke-a").Detail.State != StateWouldConflict {
			t.Fatalf("gen2 matching-spec plan = state:%q board:%q counts:%+v, want wouldConflict", findTarget(t, dGen2, "spoke-a").Detail.State, testProfileDeliveryRollup(dGen2, fleetRead).State, testProfileDeliveryRollup(dGen2, fleetRead).Counts)
		}
	})

	t.Run("duplicate ClusterReports prefer canonical name deterministically regardless of order", func(t *testing.T) {
		p := mkProfile("DryRun")
		sums := []*unstructured.Unstructured{mkSummary("spoke-a", "DryRun", "Provisioning")}
		canonicalClean := noConflict.DeepCopy()
		_ = unstructured.SetNestedField(canonicalClean.Object, "2026-12-05T20:00:00Z", "metadata", "creationTimestamp")

		nonCanonicalConflict := oneConflict.DeepCopy()
		nonCanonicalConflict.SetName("guardrails-next-restored-copy")
		_ = unstructured.SetNestedField(nonCanonicalConflict.Object, "2026-12-05T22:00:00Z", "metadata", "creationTimestamp")

		for name, order := range map[string][]*unstructured.Unstructured{
			"canonical first": {canonicalClean, nonCanonicalConflict},
			"canonical last":  {nonCanonicalConflict, canonicalClean},
		} {
			d := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{Reports: order})
			if got := findTarget(t, d, "spoke-a").Detail.State; got != StateDryRun || d.StateCounts[StateWouldConflict] != 0 {
				t.Fatalf("%s: non-canonical report overrode canonical clean report: state=%q", name, got)
			}
		}

		// When neither report has the canonical name, the most recently updated wins regardless of order.
		oldNonCanon := noConflict.DeepCopy()
		oldNonCanon.SetName("copy-a")
		_ = unstructured.SetNestedField(oldNonCanon.Object, "2026-12-05T20:00:00Z", "metadata", "creationTimestamp")
		newNonCanon := oneConflict.DeepCopy()
		newNonCanon.SetName("copy-b")
		_ = unstructured.SetNestedField(newNonCanon.Object, "2026-12-05T22:00:00Z", "metadata", "creationTimestamp")
		for name, order := range map[string][]*unstructured.Unstructured{
			"newer first": {newNonCanon, oldNonCanon},
			"newer last":  {oldNonCanon, newNonCanon},
		} {
			d := ReadDeliveryWithOptions(p, sums, fleetRead, DeliveryOptions{Reports: order})
			if got := findTarget(t, d, "spoke-a").Detail.State; got != StateWouldConflict {
				t.Fatalf("%s: expected newer non-canonical report to win, got state=%q", name, got)
			}
		}
	})

	t.Run("live EKS fixture guardrails-next across Overview, ProfileDetail, and ClusterDetail", func(t *testing.T) {
		cps, _, summaries, clusters, _, _, reports := loadFixture(t, "sveltos-v1.18-eks.json")
		gn := findByName(t, cps, "guardrails-next")
		ov, err := BuildOverview(OverviewInput{
			Installed:            new(true),
			ClusterProfiles:      []*unstructured.Unstructured{gn},
			Summaries:            summaries,
			Reports:              reports,
			SveltosClusters:      clusters,
			ClusterProfilesRead:  ScopeRead{ClusterComplete: true},
			ProfilesRead:         fleetRead,
			SummariesRead:        fleetRead,
			IncludeProfiles:      true,
			IncludeRegistrations: true,
		})
		if err != nil {
			t.Fatalf("BuildOverview: %v", err)
		}
		if len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Delivery.State != StateWouldConflict || ov.Profiles.Items[0].Delivery.Counts.WouldConflict != 2 {
			t.Fatalf("overview guardrails-next = %+v, want wouldConflict (2)", ov.Profiles.Items)
		}
		if len(ov.Registrations.Items) == 0 || ov.Registrations.Items[0].Delivery == nil || ov.Registrations.Items[0].Delivery.Counts.WouldConflict != 1 {
			t.Fatalf("overview registration rollup = %+v, want wouldConflict=1", ov.Registrations.Items)
		}

		pd, err := BuildProfileDetail(ProfileDetailInput{
			Profile:       gn,
			Summaries:     summaries,
			SummariesRead: fleetRead,
			Reports:       reports,
		})
		if err != nil {
			t.Fatalf("BuildProfileDetail: %v", err)
		}
		if pd.Delivery.State != StateWouldConflict || pd.Delivery.Counts.WouldConflict != 2 || len(pd.Targets.Items) != 2 || pd.Targets.Items[0].State != StateWouldConflict {
			t.Fatalf("profileDetail guardrails-next = delivery=%+v targets=%+v", pd.Delivery, pd.Targets)
		}
		wantReason := "ConfigMap platform-guardrails/guardrails would conflict with another profile"
		if pd.Targets.Items[0].Reason != wantReason {
			t.Fatalf("profileDetail target reason = %q, want %q", pd.Targets.Items[0].Reason, wantReason)
		}

		spokeA := findByName(t, clusters, "spoke-a")
		cd, err := BuildClusterDetail(ClusterDetailInput{
			Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:        spokeA,
			ClusterProfiles:     []*unstructured.Unstructured{gn},
			Summaries:           summaries,
			Reports:             reports,
			ClusterProfilesRead: ScopeRead{ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		if len(cd.Profiles.Items) != 1 || cd.Profiles.Items[0].Delivery.State != StateWouldConflict || cd.Profiles.Items[0].Delivery.Reason != wantReason {
			t.Fatalf("clusterDetail profiles = %+v, want wouldConflict with %q", cd.Profiles.Items, wantReason)
		}
	})
}

func testProfileDeliveryRollup(d Delivery, read ScopeRead) DeliveryRollup {
	rollup, _, _ := buildProfileDeliveryRollup(nil, d, nil, read, nil, ScopeRead{}, ScopeRead{})
	return rollup
}
