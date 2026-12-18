package sveltos

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fullFixtureBundle struct {
	Profiles           []map[string]any `json:"profiles"`
	NamespacedProfiles []map[string]any `json:"namespacedProfiles"`
	Summaries          []map[string]any `json:"summaries"`
	Clusters           []map[string]any `json:"clusters"`
	Configurations     []map[string]any `json:"configurations"`
	Reports            []map[string]any `json:"reports"`
}

func loadFullEKSFixture(t *testing.T) (cps, ps, summaries, clusters, configs, reports []*unstructured.Unstructured) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "sveltos-v1.18-eks.json"))
	if err != nil {
		t.Fatalf("read eks fixture: %v", err)
	}
	var b fullFixtureBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("unmarshal eks fixture: %v", err)
	}
	for _, m := range b.Profiles {
		cps = append(cps, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.NamespacedProfiles {
		ps = append(ps, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Summaries {
		summaries = append(summaries, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Clusters {
		clusters = append(clusters, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Configurations {
		configs = append(configs, &unstructured.Unstructured{Object: m})
	}
	for _, m := range b.Reports {
		reports = append(reports, &unstructured.Unstructured{Object: m})
	}
	return cps, ps, summaries, clusters, configs, reports
}

func TestReadAppliedGroupsAndForProfile(t *testing.T) {
	cps, ps, _, _, configs, _ := loadFullEKSFixture(t)
	byTarget := indexConfigurations(configs)
	spokeA := spokeRef("spoke-a")
	cfg := byTarget[spokeA.Key()]
	if cfg == nil {
		t.Fatal("expected ClusterConfiguration for spoke-a")
	}
	if cfg.GetName() != ClusterConfigurationName(spokeA) {
		t.Fatalf("config name = %q, want %q", cfg.GetName(), ClusterConfigurationName(spokeA))
	}
	if got := ClusterConfigurationName(Ref{Kind: "Cluster", Name: "prod"}); got != "capi--prod" {
		t.Fatalf("CAPI config name = %q, want capi--prod", got)
	}

	guardrails, guardrailsState := resolveAppliedForProfile(cfg, findByName(t, cps, "platform-guardrails"))
	if guardrailsState != AppliedStateRecorded || guardrails == nil || len(guardrails.Resources.Items) != 2 ||
		guardrails.Resources.Items[0].Kind != "Namespace" || guardrails.Resources.Items[0].Name != "platform-guardrails" ||
		guardrails.Resources.Items[1].Kind != "ConfigMap" || guardrails.Resources.Items[1].Namespace != "platform-guardrails" || guardrails.Resources.Items[1].Name != "guardrails" {
		t.Fatalf("guardrails applied = %+v (state=%q)", guardrails, guardrailsState)
	}

	podinfo, podinfoState := resolveAppliedForProfile(cfg, findByName(t, cps, "podinfo"))
	if podinfoState != AppliedStateRecorded || podinfo == nil || len(podinfo.Charts.Items) != 1 ||
		podinfo.Charts.Items[0].StorageNamespace != "podinfo" || podinfo.Charts.Items[0].ReleaseName != "podinfo" || podinfo.Charts.Items[0].ChartVersion != "6.17.0" {
		t.Fatalf("podinfo applied = %+v (state=%q)", podinfo, podinfoState)
	}
	if podinfo.AppliedState != AppliedStateRecorded || podinfo.Profile.UID != string(findByName(t, cps, "podinfo").GetUID()) {
		t.Fatalf("podinfo state/uid = %q/%q, want recorded/%q", podinfo.AppliedState, podinfo.Profile.UID, findByName(t, cps, "podinfo").GetUID())
	}

	// Core resource group "" must serialize explicitly (never omitted).
	wire, err := json.Marshal(guardrails.Resources.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"group":""`) {
		t.Fatalf("core AppliedResource omitted explicit group: %s", wire)
	}

	teamA, teamAState := resolveAppliedForProfile(cfg, findByName(t, ps, "team-a"))
	if teamAState != AppliedStateRecorded || teamA == nil || len(teamA.Resources.Items) != 1 {
		t.Fatalf("team-a applied = %+v (state=%q)", teamA, teamAState)
	}

	allGroups := readAppliedGroups(cfg)
	if len(allGroups) < 3 {
		t.Fatalf("expected >=3 applied groups in spoke-a ClusterConfiguration, got %d", len(allGroups))
	}

	t.Run("applied states distinguish recorded-empty, noConfiguration, noProfileGroup, ownerMismatch, and unavailable", func(t *testing.T) {
		fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
		// 1. recorded-empty group (podinfo-upgrade-preview exists in spoke-a config with 0 resources/charts)
		emptyGroupProf := findByName(t, cps, "podinfo-upgrade-preview").DeepCopy()
		_ = unstructured.SetNestedField(emptyGroupProf.Object, "Continuous", "spec", "syncMode")
		grp, st := resolveAppliedForProfile(cfg, emptyGroupProf)
		if st != AppliedStateRecorded || grp == nil || len(grp.Resources.Items) != 0 || len(grp.Charts.Items) != 0 {
			t.Fatalf("recorded-empty = (%+v, %q), want non-nil group with state=recorded", grp, st)
		}

		// 2. ownerMismatch: recreated profile with same name/kind but different UID
		recreated := findByName(t, cps, "platform-guardrails").DeepCopy()
		recreated.SetUID("brand-new-uid")
		grp, st = resolveAppliedForProfile(cfg, recreated)
		if st != AppliedStateOwnerMismatch || grp != nil {
			t.Fatalf("ownerMismatch = (%+v, %q), want (nil, ownerMismatch)", grp, st)
		}
		detailMismatch, err := BuildProfileDetail(ProfileDetailInput{
			Context:            "eks-mgmt",
			Profile:            recreated,
			SummariesRead:      fleetRead,
			IncludeEvidence:    true,
			Configurations:     configs,
			ConfigurationsRead: fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		var spokeAMismatch *TargetDetail
		for i := range detailMismatch.Targets.Items {
			if detailMismatch.Targets.Items[i].Ref.Name == "spoke-a" {
				spokeAMismatch = &detailMismatch.Targets.Items[i]
			}
		}
		if spokeAMismatch == nil || spokeAMismatch.Applied == nil || spokeAMismatch.Applied.AppliedState != AppliedStateOwnerMismatch || len(spokeAMismatch.Applied.Resources.Items) != 0 {
			t.Fatalf("profile detail ownerMismatch = %+v", spokeAMismatch)
		}

		// 3. noProfileGroup: configuration exists, but no entry for this profile
		missingProf := findByName(t, cps, "platform-guardrails").DeepCopy()
		missingProf.SetName("never-applied-profile")
		missingProf.SetUID("never-uid")
		grp, st = resolveAppliedForProfile(cfg, missingProf)
		if st != AppliedStateNoProfileGroup || grp != nil {
			t.Fatalf("noProfileGroup = (%+v, %q), want (nil, noProfileGroup)", grp, st)
		}

		// 4. noConfiguration: configurations read succeeded, no ClusterConfiguration for spoke-a
		detailNoCfg, err := BuildProfileDetail(ProfileDetailInput{
			Context:            "eks-mgmt",
			Profile:            findByName(t, cps, "podinfo"),
			SummariesRead:      fleetRead,
			IncludeEvidence:    true,
			Configurations:     nil,
			ConfigurationsRead: fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		if detailNoCfg.Targets.Items[0].Applied == nil || detailNoCfg.Targets.Items[0].Applied.AppliedState != AppliedStateNoConfiguration {
			t.Fatalf("noConfiguration applied = %+v", detailNoCfg.Targets.Items[0].Applied)
		}

		// 5. unavailable carries the pkg/readreason code
		detailUnavail, err := BuildProfileDetail(ProfileDetailInput{
			Context:            "eks-mgmt",
			Profile:            findByName(t, cps, "podinfo"),
			SummariesRead:      fleetRead,
			IncludeEvidence:    true,
			Configurations:     nil,
			ConfigurationsRead: ScopeRead{GapCode: func(string) readreason.Code { return readreason.UserForbidden }},
			Coverage: map[string]*resourceapi.Coverage{
				"clusterconfigurations": {
					Status: resourceapi.CoveragePartial,
					Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden}},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		ap := detailUnavail.Targets.Items[0].Applied
		if ap == nil || ap.AppliedState != AppliedStateUnavailable || ap.UnavailableCode != readreason.UserForbidden {
			t.Fatalf("unavailable applied = %+v, want state=unavailable code=user_forbidden", ap)
		}
	})
}

func TestReadPlanAndGroupPlans(t *testing.T) {
	cps, _, summaries, _, _, reports := loadFullEKSFixture(t)
	byOwner := indexReports(reports)
	reportFor := func(profile *unstructured.Unstructured, cluster string) *unstructured.Unstructured {
		return byOwner[string(profile.GetUID())][spokeRef(cluster).Key()]
	}

	t.Run("reads previewed change with diff and withheld Secret diff", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas")
		plan := ReadPlanWithOptions(tq, reportFor(tq, "spoke-a"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if plan.State != PlanStateReported || plan.PreviewState != PlanPreviewChanges || len(plan.Pending) != 0 ||
			len(plan.Entries.Items) != 2 || plan.Entries.Total != 2 || plan.Summary != "2 updates" ||
			!slices.Equal(plan.WithheldReasons, []PlanWithheldReason{WithheldSecretObject}) ||
			plan.ActionCounts == nil || plan.ActionCounts.Update != 2 {
			t.Fatalf("team-quotas plan = %+v", plan)
		}
		cm, sec := plan.Entries.Items[0], plan.Entries.Items[1]
		if cm.Action != "Update" || cm.Ref.Kind != "ConfigMap" || cm.Ref.Name != "team-quotas" || !strings.Contains(cm.Diff, `+  cpu: "60"`) {
			t.Fatalf("configmap entry = %+v", cm)
		}
		if sec.Action != "Update" || sec.Ref.Kind != "Secret" || sec.WithheldReason != WithheldSecretObject || sec.Diff != "" {
			t.Fatalf("secret entry = %+v", sec)
		}
	})

	t.Run("defense-in-depth withholds raw Secret and Helm release diffs even if unredacted", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas")
		rep := reportFor(tq, "spoke-a").DeepCopy()
		rr := nestedSlice(rep.Object, "status", "resourceReports")
		rr[1].(map[string]any)["message"] = "--- deployed\n+++ proposed\n-  token: raw-secret\n"
		_ = unstructured.SetNestedSlice(rep.Object, []any{
			map[string]any{"chartName": "app", "releaseNamespace": "apps", "action": "Update Values", "message": "--- old\n+++ new\n-  pw: raw\n"},
		}, "status", "releaseReports")
		plan := ReadPlanWithOptions(tq, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		for _, e := range plan.Entries.Items {
			if strings.Contains(e.Diff, "raw") || strings.Contains(e.Note, "raw") {
				t.Fatalf("raw secret/values diff leaked: %+v", e)
			}
		}
		if plan.Entries.Items[0].WithheldReason != WithheldHelmValues || plan.Entries.Items[2].WithheldReason != WithheldSecretObject {
			t.Fatalf("entries = %+v", plan.Entries.Items)
		}
		if !slices.Equal(plan.WithheldReasons, []PlanWithheldReason{WithheldHelmValues, WithheldSecretObject}) {
			t.Fatalf("withheldReasons = %v", plan.WithheldReasons)
		}
	})

	t.Run("keeps conflict and creates of raw-object dry run", func(t *testing.T) {
		gn := findByName(t, cps, "guardrails-next")
		plan := ReadPlanWithOptions(gn, reportFor(gn, "spoke-a"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if plan.State != PlanStateReported || plan.PreviewState != PlanPreviewWouldConflict ||
			len(plan.Entries.Items) != 3 || plan.Entries.Total != 3 ||
			plan.ActionCounts == nil || plan.ActionCounts.Conflict != 1 || plan.ActionCounts.Create != 2 ||
			plan.Entries.Items[0].Action != "Conflict" || plan.Entries.Items[0].Ref.Kind != "ConfigMap" || !strings.Contains(plan.Entries.Items[0].Note, "ClusterProfile platform-guardrails") ||
			plan.Entries.Items[1].Action != "Create" || plan.Entries.Items[1].Ref.Kind != "ConfigMap" ||
			plan.Entries.Items[2].Action != "Create" || plan.Entries.Items[2].Ref.Kind != "Secret" ||
			plan.Summary != "1 conflict · 2 creates" {
			t.Fatalf("guardrails-next plan = %+v", plan)
		}
	})

	t.Run("reads Helm install plan", func(t *testing.T) {
		p := findByName(t, cps, "podinfo-upgrade-preview")
		plan := ReadPlanWithOptions(p, reportFor(p, "spoke-b"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if len(plan.Entries.Items) != 1 || plan.Entries.Items[0].Source != "helm" || plan.Entries.Items[0].Action != "Install" ||
			plan.Entries.Items[0].Ref.Name != "podinfo-preview" || plan.Entries.Items[0].Version != "6.17.0" ||
			plan.ActionCounts == nil || plan.ActionCounts.Create != 1 || plan.Summary != "1 install" {
			t.Fatalf("helm plan = %+v", plan)
		}
	})

	t.Run("says pending when report is absent for configured feature", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas")
		plan := ReadPlanWithOptions(tq, nil, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if plan.State != PlanStatePending || plan.PreviewState != "" || len(plan.Pending) != 1 || plan.Pending[0] != "Resources" || plan.Summary != "Plan pending" {
			t.Fatalf("absent report plan = %+v", plan)
		}
	})

	t.Run("unchanged report omits No Action entries by default and separates freshness and failed fields", func(t *testing.T) {
		p := findByName(t, cps, "podinfo-upgrade-preview")
		target := spokeRef("spoke-b")
		rep := reportFor(p, target.Name).DeepCopy()
		for _, item := range nestedSlice(rep.Object, "status", "releaseReports") {
			item.(map[string]any)["action"] = "No Action"
		}
		sum := findSummaryFor(summaries, p, target.Name)

		current := ReadPlanWithOptions(p, rep, &target, sum, ReadPlanOptions{Detail: PlanDetailFull})
		if current.State != PlanStateReported || current.PreviewState != PlanPreviewClean ||
			current.Summary != "No changes reported" || len(current.Entries.Items) != 0 ||
			current.Entries.Total != 0 || current.EntriesExcludedNoAction != 1 ||
			current.ActionCounts == nil || current.ActionCounts.NoAction != 1 ||
			current.Freshness == nil || current.Freshness.Status != PlanFreshnessUnknown {
			t.Fatalf("unchanged plan = %+v", current)
		}

		stillPending := p.DeepCopy()
		_ = unstructured.SetNestedSlice(stillPending.Object, []any{map[string]any{"kind": "ConfigMap"}}, "spec", "policyRefs")
		sp := ReadPlanWithOptions(stillPending, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if sp.Summary != "Plan pending" || sp.PreviewState == PlanPreviewClean || len(sp.Pending) != 1 || sp.Pending[0] != "Resources" {
			t.Fatalf("stillPending = %+v", sp)
		}

		updated := p.DeepCopy()
		_ = unstructured.SetNestedField(updated.Object, int64(150), "spec", "tier")
		retrying := sum.DeepCopy()
		_ = unstructured.SetNestedSlice(retrying.Object, []any{
			map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(2), "failureMessage": "chart could not be rendered"},
			map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "no longer configured"},
		}, "status", "featureSummaries")
		prev := ReadPlanWithOptions(updated, rep, &target, retrying, ReadPlanOptions{Detail: PlanDetailFull})
		if prev.PreviewState != PlanPreviewError || strings.Contains(prev.Summary, "No changes") ||
			prev.Freshness == nil || prev.Freshness.Status != PlanFreshnessPreviousSpec || prev.Freshness.Basis != PlanFreshnessBasisSpecCopyDiff ||
			!slices.Equal(prev.Failed, []string{"Helm"}) {
			t.Fatalf("previous+failed plan = %+v", prev)
		}

		groups, _ := groupPlansByOutline([]targetPlan{{Target: target, Plan: prev}, {Target: target, Plan: current}})
		if len(groups) != 2 {
			t.Fatalf("expected 2 distinct plan groups, got %d", len(groups))
		}
	})

	t.Run("unrecognized action is not treated as unchanged", func(t *testing.T) {
		p := findByName(t, cps, "podinfo-upgrade-preview")
		rep := reportFor(p, "spoke-b").DeepCopy()
		for _, item := range nestedSlice(rep.Object, "status", "releaseReports") {
			delete(item.(map[string]any), "action")
		}
		plan := ReadPlanWithOptions(p, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if plan.Summary != "1 unrecognized action · plan may be partial" || plan.ActionCounts == nil || plan.ActionCounts.Other != 1 || plan.PreviewState != PlanPreviewOther {
			t.Fatalf("unrecognized action plan = %+v", plan)
		}
	})

	t.Run("keeps delete actions across all 4 report arrays even when removed from profile spec", func(t *testing.T) {
		p := findByName(t, cps, "podinfo-upgrade-preview")
		rep := reportFor(p, "spoke-b").DeepCopy()
		for _, item := range nestedSlice(rep.Object, "status", "releaseReports") {
			item.(map[string]any)["action"] = "Delete"
		}
		resDel := func(name string) map[string]any {
			return map[string]any{"action": "Delete", "resource": map[string]any{"kind": "ConfigMap", "name": name}}
		}
		_ = unstructured.SetNestedSlice(rep.Object, []any{resDel("rendered-by-helm")}, "status", "helmResourceReports")
		_ = unstructured.SetNestedSlice(rep.Object, []any{resDel("raw-object")}, "status", "resourceReports")
		_ = unstructured.SetNestedSlice(rep.Object, []any{resDel("kustomized-object")}, "status", "kustomizeResourceReports")
		p.Object["spec"] = map[string]any{"syncMode": "DryRun"}

		plan := ReadPlanWithOptions(p, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if len(plan.Pending) != 0 || plan.Summary != "4 deletes" || len(plan.Entries.Items) != 4 ||
			plan.ActionCounts == nil || plan.ActionCounts.Delete != 4 ||
			plan.Entries.Items[0].Ref.Name != "podinfo-preview" || plan.Entries.Items[1].Ref.Name != "rendered-by-helm" ||
			plan.Entries.Items[2].Ref.Name != "raw-object" || plan.Entries.Items[3].Ref.Name != "kustomized-object" {
			t.Fatalf("deletions plan = %+v", plan)
		}
	})

	t.Run("groups targets by visible action/ref outline and omits per-target diffs", func(t *testing.T) {
		p := findByName(t, cps, "podinfo-upgrade-preview")
		groups, trunc := groupPlansByOutline([]targetPlan{
			{Target: spokeRef("spoke-a"), Plan: ReadPlanWithOptions(p, reportFor(p, "spoke-a"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})},
			{Target: spokeRef("spoke-b"), Plan: ReadPlanWithOptions(p, reportFor(p, "spoke-b"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})},
		})
		if trunc || len(groups) != 1 || len(groups[0].Targets.Items) != 2 || groups[0].GroupingBasis != PlanGroupBasisActionOutline {
			t.Fatalf("identical outline plans = %+v trunc=%v", groups, trunc)
		}

		// Two plans with the same action/ref outline and differing diffs group together
		// by outline, with concrete diffs omitted on the group (fetched on selected target).
		prefix := "--- deployed\n+++ proposed\n" + strings.Repeat(" same line\n", 900)
		tq := findByName(t, cps, "team-quotas")
		mkRep := func(cluster, suffix string) *unstructured.Unstructured {
			rep := reportFor(tq, "spoke-a").DeepCopy()
			_ = unstructured.SetNestedField(rep.Object, cluster, "spec", "clusterName")
			_ = unstructured.SetNestedSlice(rep.Object, []any{
				map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "big"}, "message": prefix + suffix},
			}, "status", "resourceReports")
			return rep
		}
		planA := ReadPlanWithOptions(tq, mkRep("spoke-a", "+ alpha\n"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		planB := ReadPlanWithOptions(tq, mkRep("spoke-b", "+ beta\n"), nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		outlineGroups, _ := groupPlansByOutline([]targetPlan{
			{Target: spokeRef("spoke-a"), Plan: planA},
			{Target: spokeRef("spoke-b"), Plan: planB},
		})
		if len(outlineGroups) != 1 || len(outlineGroups[0].Targets.Items) != 2 || outlineGroups[0].GroupingBasis != PlanGroupBasisActionOutline {
			t.Fatalf("same action/ref outline should merge into 1 group, got %+v", outlineGroups)
		}
		if outlineGroups[0].Entries.Items[0].Diff != "" || outlineGroups[0].Entries.Items[0].Note != "" {
			t.Fatalf("grouped outline must omit per-target diff/note, got %+v", outlineGroups[0].Entries.Items[0])
		}
		// Selected target retains its own bounded diff.
		boundedA, _, truncA := boundPlan(planA, maxPlanTotalDiffBytes, nil)
		if !truncA || !boundedA.Entries.Items[0].DiffTruncated || len(boundedA.Entries.Items[0].Diff) > maxPlanDiffBytes {
			t.Fatalf("selected target diff not capped at 8 KiB: len=%d trunc=%v", len(boundedA.Entries.Items[0].Diff), truncA)
		}
	})
}

func TestBuildProfileDetailAndClusterDetailEvidence(t *testing.T) {
	cps, ps, summaries, clusters, configs, reports := loadFullEKSFixture(t)
	fleetRead := ScopeReadFromCoverage(fleetCoverage())

	t.Run("ProfileDetail attaches applied objects and marks unreadable namespace unavailable", func(t *testing.T) {
		podinfo := findByName(t, cps, "podinfo")
		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:            "eks-mgmt",
			Profile:            podinfo,
			Summaries:          summaries,
			SummariesRead:      fleetRead,
			IncludeEvidence:    true,
			Configurations:     configs,
			ConfigurationsRead: fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		var spokeA *TargetDetail
		for i := range detail.Targets.Items {
			if detail.Targets.Items[i].Ref.Name == "spoke-a" {
				spokeA = &detail.Targets.Items[i]
			}
		}
		if spokeA == nil || spokeA.Applied == nil || len(spokeA.Applied.Charts.Items) != 1 || spokeA.Applied.Charts.Items[0].ReleaseName != "podinfo" {
			t.Fatalf("spoke-a applied = %+v", spokeA)
		}

		// When configurations namespace was not read and config is absent, target gets Unavailable.
		unavail, err := BuildProfileDetail(ProfileDetailInput{
			Context:            "eks-mgmt",
			Profile:            podinfo,
			Summaries:          summaries,
			SummariesRead:      fleetRead,
			IncludeEvidence:    true,
			Configurations:     nil,
			ConfigurationsRead: ScopeRead{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if unavail.Targets.Items[0].Applied == nil || unavail.Targets.Items[0].Applied.AppliedState != AppliedStateUnavailable || !strings.Contains(unavail.Targets.Items[0].Applied.Unavailable, "ClusterConfigurations in fleet") {
			t.Fatalf("unread applied = %+v", unavail.Targets.Items[0].Applied)
		}
	})

	t.Run("ProfileDetail attaches plan and planOverview on DryRun", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas")
		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "eks-mgmt",
			Profile:             tq,
			Summaries:           summaries,
			SummariesRead:       fleetRead,
			IncludeEvidence:     true,
			IncludePlanOverview: true,
			Reports:             reports,
			ReportsRead:         fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.PlanOverview.Items) != 1 || len(detail.PlanOverview.Items[0].Targets.Items) != 2 || detail.PlanOverview.Items[0].Summary != "2 updates" || detail.PlanUnavailableCount != 0 {
			t.Fatalf("planOverview = %+v unavail=%d", detail.PlanOverview.Items, detail.PlanUnavailableCount)
		}
		if detail.Targets.Items[0].Plan == nil || detail.Targets.Items[0].Plan.Summary != "2 updates" {
			t.Fatalf("target0 plan = %+v", detail.Targets.Items[0].Plan)
		}
	})

	t.Run("plan freshness warns when profile changed after report and hash ignores controller entry order", func(t *testing.T) {
		tq := findByName(t, cps, "team-quotas").DeepCopy()
		repA := indexReports(reports)[string(tq.GetUID())][spokeRef("spoke-a").Key()].DeepCopy()
		repB := indexReports(reports)[string(tq.GetUID())][spokeRef("spoke-b").Key()].DeepCopy()
		sumA := findSummaryFor(summaries, tq, "spoke-a").DeepCopy()

		// Reverse resourceReports order on repB: canonical hash must still group spoke-a and spoke-b together!
		rrB := nestedSlice(repB.Object, "status", "resourceReports")
		reversed := []any{rrB[1], rrB[0]}
		_ = unstructured.SetNestedSlice(repB.Object, reversed, "status", "resourceReports")

		pA := ReadPlanWithOptions(tq, repA, &Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}, sumA, ReadPlanOptions{Detail: PlanDetailFull})
		pB := ReadPlanWithOptions(tq, repB, &Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}, sumA, ReadPlanOptions{Detail: PlanDetailFull})
		groups, _ := groupPlansByOutline([]targetPlan{
			{Target: spokeRef("spoke-a"), Plan: pA},
			{Target: spokeRef("spoke-b"), Plan: pB},
		})
		if len(groups) != 1 || len(groups[0].Targets.Items) != 2 {
			t.Fatalf("reordered identical plans did not merge: %+v", groups)
		}

		// When summary spec matches profile spec, an edited profile (generation > 1)
		// must not emit a false staleness warning because Sveltos ClusterReport exposes
		// no generation/revision field.
		tqEdited := tq.DeepCopy()
		tqEdited.SetGeneration(2)
		planEdited := ReadPlanWithOptions(tqEdited, repA, &Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}, sumA, ReadPlanOptions{})
		if planEdited.Freshness == nil || planEdited.Freshness.Status != PlanFreshnessUnknown || strings.Contains(planEdited.Summary, "may predate") {
			t.Fatalf("edited profile plan = %+v, want freshness=unknown without false staleness warning", planEdited)
		}
	})

	t.Run("ClusterDetail populates rolloutPosition, drift, and applied groups", func(t *testing.T) {
		spokeAObj := findByName(t, clusters, "spoke-a")
		spokeA := spokeRef("spoke-a")
		cfg := indexConfigurations(configs)[spokeA.Key()]
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "eks-mgmt",
			Target:              spokeA,
			Registration:        spokeAObj,
			ClusterProfiles:     cps,
			Profiles:            ps,
			Summaries:           summaries,
			ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
			IncludeApplied:      true,
			Configuration:       cfg,
			ConfigurationRead:   fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Applied.Items) < 3 {
			t.Fatalf("expected >=3 applied groups on spoke-a ClusterDetail, got %d", len(detail.Applied.Items))
		}
		var pgRow *ClusterProfileRow
		for i := range detail.Profiles.Items {
			if detail.Profiles.Items[i].Profile.Name == "platform-guardrails" {
				pgRow = &detail.Profiles.Items[i]
			}
		}
		if pgRow == nil || pgRow.Delivery.RolloutPosition != RolloutCurrent || !pgRow.Delivery.HasDrift || !pgRow.Delivery.DriftReconciled {
			t.Fatalf("spoke-a platform-guardrails row = %+v", pgRow)
		}

		// On spoke-b, canary-config should report waiting + rolloutPosition=waiting
		// when wave holder registrations are supplied, and unverified when omitted.
		spokeBObj := findByName(t, clusters, "spoke-b")
		detailBUnverified, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "eks-mgmt",
			Target:              spokeRef("spoke-b"),
			Registration:        spokeBObj,
			ClusterProfiles:     cps,
			Profiles:            ps,
			Summaries:           summaries,
			ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		var unvRow *ClusterProfileRow
		for i := range detailBUnverified.Profiles.Items {
			if detailBUnverified.Profiles.Items[i].Profile.Name == "canary-config" {
				unvRow = &detailBUnverified.Profiles.Items[i]
			}
		}
		if unvRow == nil || unvRow.Delivery.State == StateWaiting {
			t.Fatalf("spoke-b canary-config without holder registrations = %+v, must not infer waiting", unvRow)
		}

		detailB, err := BuildClusterDetail(ClusterDetailInput{
			Context:                    "eks-mgmt",
			Target:                     spokeRef("spoke-b"),
			Registration:               spokeBObj,
			RolloutRegistrations:       clusters,
			ClusterProfiles:            cps,
			Profiles:                   ps,
			Summaries:                  summaries,
			ClusterProfilesRead:        ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:               fleetRead,
			SummariesRead:              fleetRead,
			RolloutSveltosClustersRead: fleetRead,
		})
		if err != nil {
			t.Fatal(err)
		}
		var canaryRow *ClusterProfileRow
		for i := range detailB.Profiles.Items {
			if detailB.Profiles.Items[i].Profile.Name == "canary-config" {
				canaryRow = &detailB.Profiles.Items[i]
			}
		}
		if canaryRow == nil || canaryRow.Delivery.State != StateWaiting || canaryRow.Delivery.RolloutPosition != RolloutWaiting {
			t.Fatalf("spoke-b canary-config row = %+v", canaryRow)
		}
	})

	t.Run("ProfileDetail planOverview degrades member lists and tail groups with omitted count before ErrDetailTooLarge", func(t *testing.T) {
		matching := make([]any, 0, 40)
		reps := make([]*unstructured.Unstructured, 0, 40)
		for i := range 40 {
			name := "spoke-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
			matching = append(matching, map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": name,
			})
			reps = append(reps, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterReport",
				"metadata": map[string]any{
					"name": "many-" + name, "namespace": "fleet",
					"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
					"ownerReferences": []any{map[string]any{
						"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "many-plans", "uid": "uid-many",
					}},
				},
				"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": name},
				"status": map[string]any{
					"resourceReports": []any{
						map[string]any{
							"action":   "Update",
							"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cm-" + name},
							"message":  "--- old\n+++ new\n-" + strings.Repeat("x", 500) + name + "\n",
						},
					},
				},
			}})
		}
		prof := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "many-plans", "uid": "uid-many"},
			"spec":     map[string]any{"syncMode": "DryRun", "policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "cm"}}},
			"status":   map[string]any{"matchingClusters": matching},
		}}
		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "eks-mgmt",
			Profile:             prof,
			SummariesRead:       fleetRead,
			IncludePlanOverview: true,
			Reports:             reps,
			ReportsRead:         fleetRead,
			ReportsFullRead:     fleetRead,
			Limit:               1,
			ByteBudget:          minByteBudget,
		})
		if err != nil {
			t.Fatalf("expected graceful planOverview degradation instead of error: %v", err)
		}
		kept, total := len(detail.PlanOverview.Items), detail.PlanOverview.Total
		if kept > total || total != 40 || kept != 5 || !detail.EvidenceTruncated {
			t.Fatalf("planOverview = kept:%d total:%d evidenceTruncated:%v, want 5/40 and true", kept, total, detail.EvidenceTruncated)
		}
		for _, group := range detail.PlanOverview.Items {
			if group.Entries.Total != 1 || len(group.Entries.Items) != 0 || group.Targets.Total != 1 || len(group.Targets.Items) != 0 || !group.Truncated {
				t.Fatalf("expected a clipped group with one observed entry and target: %+v", group)
			}
		}
	})

	t.Run("ClusterDetail include=applied keeps summary-only group with totals and truncated when rows do not fit", func(t *testing.T) {
		mkRes := func(prefix string, count int) []any {
			out := make([]any, count)
			for i := range count {
				out[i] = map[string]any{
					"group": "", "kind": "ConfigMap", "namespace": "apps",
					"name": prefix + "-" + strings.Repeat("a", 40) + string(rune('a'+i%26)) + string(rune('0'+i/26)),
				}
			}
			return out
		}
		cfg := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
			"metadata": map[string]any{
				"name": "sveltos--spoke-a", "namespace": "fleet",
				"labels": map[string]any{"projectsveltos.io/cluster-name": "spoke-a", "projectsveltos.io/cluster-type": "Sveltos"},
			},
			"status": map[string]any{
				"clusterProfileResources": []any{
					map[string]any{"clusterProfileName": "first-prof", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r1", 2)}}},
					map[string]any{"clusterProfileName": "second-prof", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r2", 80)}}},
				},
			},
		}}
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "eks-mgmt",
			Target:              spokeRef("spoke-a"),
			ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
			IncludeApplied:      true,
			Configuration:       cfg,
			ConfigurationRead:   fleetRead,
			ByteBudget:          minByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail tight applied budget: %v", err)
		}
		if len(detail.Applied.Items) != 2 || !detail.AppliedEvidenceTruncated() {
			t.Fatalf("expected both groups kept (second summary-only), got len=%d trunc=%v: %+v", len(detail.Applied.Items), detail.AppliedEvidenceTruncated(), detail.Applied.Items)
		}
		second := detail.Applied.Items[1]
		if second.Profile.Name != "second-prof" || second.Resources.Total != 80 || len(second.Resources.Items) >= 80 || !second.Truncated() {
			t.Fatalf("second group = %+v, want partial/summary with ResourcesTotal=80, Truncated=true", second)
		}
	})

	t.Run("ClusterDetail include=applied packs all group summaries before filling rows and reports appliedOmittedGroups when summaries exceed budget", func(t *testing.T) {
		mkRes := func(prefix string, count int) []any {
			out := make([]any, count)
			for i := range count {
				out[i] = map[string]any{
					"group": "", "kind": "ConfigMap", "namespace": "apps",
					"name": prefix + "-" + strings.Repeat("a", 40) + string(rune('a'+i%26)) + string(rune('0'+i/26)),
				}
			}
			return out
		}
		// Group 0 has 30 resources (~3.5 KiB) which used to eat the 4 KiB budget
		// and starve groups 1..5's summaries. All 6 summaries must now survive.
		cfg := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
			"metadata": map[string]any{
				"name": "sveltos--spoke-a", "namespace": "fleet",
				"labels": map[string]any{"projectsveltos.io/cluster-name": "spoke-a", "projectsveltos.io/cluster-type": "Sveltos"},
			},
			"status": map[string]any{
				"clusterProfileResources": []any{
					map[string]any{"clusterProfileName": "p0-large", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r0", 30)}}},
					map[string]any{"clusterProfileName": "p1", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r1", 5)}}},
					map[string]any{"clusterProfileName": "p2", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r2", 4)}}},
					map[string]any{"clusterProfileName": "p3", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r3", 3)}}},
					map[string]any{"clusterProfileName": "p4", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r4", 2)}}},
					map[string]any{"clusterProfileName": "p5", "Features": []any{map[string]any{"featureID": "Resources", "resources": mkRes("r5", 1)}}},
				},
			},
		}}
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "eks-mgmt",
			Target:              spokeRef("spoke-a"),
			ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
			IncludeApplied:      true,
			Configuration:       cfg,
			ConfigurationRead:   fleetRead,
			ByteBudget:          minByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail early large group: %v", err)
		}
		if len(detail.Applied.Items) != 6 || (detail.Applied.Total-len(detail.Applied.Items)) != 0 || !detail.AppliedEvidenceTruncated() {
			t.Fatalf("expected all 6 summaries kept with AppliedOmittedGroups=0, got len=%d omitted=%d trunc=%v",
				len(detail.Applied.Items), (detail.Applied.Total - len(detail.Applied.Items)), detail.AppliedEvidenceTruncated())
		}
		if detail.Applied.Items[0].Resources.Total != 30 || detail.Applied.Items[5].Profile.Name != "p5" || detail.Applied.Items[5].Resources.Total != 1 {
			t.Fatalf("summaries corrupted: first=%+v last=%+v", detail.Applied.Items[0], detail.Applied.Items[5])
		}

		// When summaries alone exceed budget, omit tail groups and report AppliedOmittedGroups.
		manyGroups := make([]any, 60)
		for i := range 60 {
			manyGroups[i] = map[string]any{
				"clusterProfileName": fmt.Sprintf("profile-summary-group-%03d", i),
				"Features":           []any{map[string]any{"featureID": "Resources", "resources": mkRes(fmt.Sprintf("g%02d", i), 1)}},
			}
		}
		hugeCfg := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
			"metadata": map[string]any{
				"name": "sveltos--spoke-a", "namespace": "fleet",
				"labels": map[string]any{"projectsveltos.io/cluster-name": "spoke-a", "projectsveltos.io/cluster-type": "Sveltos"},
			},
			"status": map[string]any{"clusterProfileResources": manyGroups},
		}}
		detailMany, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "eks-mgmt",
			Target:              spokeRef("spoke-a"),
			ClusterProfilesRead: ScopeRead{Complete: true, ClusterComplete: true},
			ProfilesRead:        fleetRead,
			SummariesRead:       fleetRead,
			IncludeApplied:      true,
			Configuration:       hugeCfg,
			ConfigurationRead:   fleetRead,
			ByteBudget:          minByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail many groups: %v", err)
		}
		if (detailMany.Applied.Total-len(detailMany.Applied.Items)) == 0 || len(detailMany.Applied.Items)+(detailMany.Applied.Total-len(detailMany.Applied.Items)) != 60 || !detailMany.AppliedEvidenceTruncated() {
			t.Fatalf("expected tail groups omitted summing to 60, got kept=%d omitted=%d trunc=%v",
				len(detailMany.Applied.Items), (detailMany.Applied.Total - len(detailMany.Applied.Items)), detailMany.AppliedEvidenceTruncated())
		}
	})

	t.Run("cross-namespace report stored in team-a naming team-b is ignored and full detail checks stored namespace", func(t *testing.T) {
		prof := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "dryrun-cross-ns", "uid": "uid-cross"},
			"spec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "cm"}},
				"templateResourceRefs": []any{
					map[string]any{"identifier": "Creds", "resource": map[string]any{"apiVersion": "v1", "kind": "Secret", "namespace": "team-a", "name": "creds"}},
				},
			},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a"},
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-b", "name": "spoke-b"},
				},
			},
		}}
		sumA := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "dryrun-cross-ns-sveltos-spoke-a", "namespace": "team-a",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-cross-ns", "uid": "uid-cross",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "team-a", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		}}
		sumB := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "dryrun-cross-ns-sveltos-spoke-b", "namespace": "team-b",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-cross-ns", "uid": "uid-cross",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "team-b", "clusterName": "spoke-b", "clusterType": "Sveltos"},
		}}
		// Malicious/misplaced report stored in team-a claiming spec.clusterNamespace = team-b.
		forgedRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterReport",
			"metadata": map[string]any{
				"name": "forged-report", "namespace": "team-a",
				"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-cross-ns", "uid": "uid-cross",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "team-b", "clusterName": "spoke-b"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cm"},
						"message": "--- old\n+++ new\n-  leaked: team-a-secret-diff\n"},
				},
			},
		}}
		// Legitimate report stored in team-a for spoke-a.
		legitRepA := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterReport",
			"metadata": map[string]any{
				"name": "dryrun-cross-ns--sveltos--spoke-a", "namespace": "team-a",
				"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-cross-ns", "uid": "uid-cross",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "team-a", "clusterName": "spoke-a"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cm"},
						"message": "--- old\n+++ new\n-  team-a-only-diff\n"},
				},
			},
		}}
		bothNS := ScopeRead{Covers: func(ns string) bool { return ns == "team-a" || ns == "team-b" }}
		fullOnlyTeamB := ScopeRead{Covers: func(ns string) bool { return ns == "team-b" }}

		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "eks-mgmt",
			Profile:             prof,
			Summaries:           []*unstructured.Unstructured{sumA, sumB},
			SummariesRead:       bothNS,
			IncludeEvidence:     true,
			IncludePlanOverview: true,
			Reports:             []*unstructured.Unstructured{forgedRep, legitRepA},
			ReportsRead:         bothNS,
			ReportsFullRead:     fullOnlyTeamB,
		})
		if err != nil {
			t.Fatalf("BuildProfileDetail cross-namespace report: %v", err)
		}
		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), "team-a-secret-diff") || strings.Contains(string(raw), "team-a-only-diff") {
			t.Fatalf("response leaked team-a report diff to team-b-only full reader: %s", raw)
		}
		var targetA, targetB *TargetDetail
		for i := range detail.Targets.Items {
			switch detail.Targets.Items[i].Ref.Name {
			case "spoke-a":
				targetA = &detail.Targets.Items[i]
			case "spoke-b":
				targetB = &detail.Targets.Items[i]
			}
		}
		if targetA == nil || targetA.Plan == nil || targetA.Plan.Detail != PlanDetailFull || len(targetA.Plan.Entries.Items) != 1 || targetA.Plan.Entries.Items[0].Diff != "" || targetA.Plan.Entries.Items[0].WithheldReason != WithheldSecretSourceProfile {
			t.Fatalf("spoke-a should receive secretSource-withheld plan from team-a report, got %+v", targetA)
		}
		if targetB == nil || targetB.Plan == nil || len(targetB.Plan.Entries.Items) != 0 || len(targetB.Plan.Pending) == 0 {
			t.Fatalf("spoke-b must ignore forged report stored in team-a (expect pending/no entries), got %+v", targetB)
		}
		for _, g := range detail.PlanOverview.Items {
			for _, ref := range g.Targets.Items {
				if ref.Name == "spoke-b" && len(g.Entries.Items) != 0 {
					t.Fatalf("planOverview joined forged team-a report onto spoke-b: %+v", g)
				}
			}
		}
	})
}

func TestTypedPlan_SharedRunningExampleAndUpstreamActions(t *testing.T) {
	t.Run("shared running example guardrails-next on prod-eks", func(t *testing.T) {
		prof := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "guardrails-next", "uid": "uid-gn"},
			"spec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"}},
			},
		}}
		rep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"namespace": "fleet",
				"name":      "guardrails-next--sveltos--prod-eks",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "guardrails-next",
					"uid":        "uid-gn",
				}},
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{
						"action":   "Conflict",
						"message":  "owned by ClusterProfile baseline-guardrails",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
					},
					map[string]any{
						"action":   "Create",
						"message":  "--- /dev/null\n+++ proposed\n+mode: enforce\n",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "audit-policy"},
					},
					map[string]any{
						"action":   "Update",
						"message":  "--- deployed\n+++ proposed\n+token: super-secret\n",
						"resource": map[string]any{"group": "", "kind": "Secret", "namespace": "platform-guardrails", "name": "webhook-secret"},
					},
					map[string]any{
						"action":   "No Action",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "unchanged-1"},
					},
					map[string]any{
						"action":   "No Action",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "unchanged-2"},
					},
				},
			},
		}}

		plan := ReadPlanWithOptions(prof, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if plan.State != PlanStateReported {
			t.Fatalf("state = %q, want %q", plan.State, PlanStateReported)
		}
		if plan.PreviewState != PlanPreviewWouldConflict {
			t.Fatalf("previewState = %q, want %q", plan.PreviewState, PlanPreviewWouldConflict)
		}
		if plan.Entries.Total != 3 || len(plan.Entries.Items) != 3 || plan.EntriesExcludedNoAction != 2 {
			t.Fatalf("entriesTotal=%d len=%d excluded=%d, want 3/3/2", plan.Entries.Total, len(plan.Entries.Items), plan.EntriesExcludedNoAction)
		}
		if plan.ActionCounts == nil ||
			plan.ActionCounts.Create != 1 ||
			plan.ActionCounts.Update != 1 ||
			plan.ActionCounts.Conflict != 1 ||
			plan.ActionCounts.NoAction != 2 ||
			plan.ActionCounts.Delete != 0 ||
			plan.ActionCounts.Error != 0 ||
			plan.ActionCounts.Other != 0 {
			t.Fatalf("actionCounts = %+v", plan.ActionCounts)
		}
		if plan.Freshness == nil || plan.Freshness.Status != PlanFreshnessUnknown || plan.Freshness.Basis != "" {
			t.Fatalf("freshness = %+v, want status=unknown without invented basis", plan.Freshness)
		}
		if !slices.Equal(plan.WithheldReasons, []PlanWithheldReason{WithheldSecretObject}) {
			t.Fatalf("withheldReasons = %v, want [%s]", plan.WithheldReasons, WithheldSecretObject)
		}
		if plan.Entries.Items[2].Ref.Kind != "Secret" || plan.Entries.Items[2].WithheldReason != WithheldSecretObject || plan.Entries.Items[2].Diff != "" {
			t.Fatalf("secret entry = %+v, want withheld secret_object without diff", plan.Entries.Items[2])
		}
	})

	t.Run("exact upstream Helm release actions and previewState precedence", func(t *testing.T) {
		rep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "helm-all"},
			"status": map[string]any{
				"releaseReports": []any{
					map[string]any{"action": "Install", "releaseNamespace": "apps", "releaseName": "r-install", "chartVersion": "1.0.0"},
					map[string]any{"action": "Upgrade", "releaseNamespace": "apps", "releaseName": "r-upgrade", "chartVersion": "2.0.0"},
					map[string]any{"action": "Update Values", "releaseNamespace": "apps", "releaseName": "r-values", "message": "--- old\n+++ new\n"},
					map[string]any{"action": "Delete", "releaseNamespace": "apps", "releaseName": "r-delete"},
					map[string]any{"action": "Conflict", "releaseNamespace": "apps", "releaseName": "r-conflict"},
					map[string]any{"action": "No Action", "releaseNamespace": "apps", "releaseName": "r-noop"},
					map[string]any{"action": "CustomFutureAction", "releaseNamespace": "apps", "releaseName": "r-other"},
				},
				"resourceReports": []any{
					map[string]any{"action": "Error", "message": "failed to dry-run", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "bad"}},
				},
			},
		}}

		plan := ReadPlanWithOptions(nil, rep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		// Error outranks Conflict -> previewState must be "error".
		if plan.PreviewState != PlanPreviewError {
			t.Fatalf("previewState = %q, want %q", plan.PreviewState, PlanPreviewError)
		}
		if plan.ActionCounts == nil ||
			plan.ActionCounts.Create != 1 ||
			plan.ActionCounts.Update != 2 ||
			plan.ActionCounts.Delete != 1 ||
			plan.ActionCounts.Conflict != 1 ||
			plan.ActionCounts.Error != 1 ||
			plan.ActionCounts.NoAction != 1 ||
			plan.ActionCounts.Other != 1 {
			t.Fatalf("actionCounts = %+v, want create=1 update=2 delete=1 conflict=1 error=1 noAction=1 other=1", plan.ActionCounts)
		}
		if plan.EntriesExcludedNoAction != 1 || plan.Entries.Total != 7 {
			t.Fatalf("entriesTotal=%d excluded=%d, want 7/1", plan.Entries.Total, plan.EntriesExcludedNoAction)
		}
		if !slices.Contains(plan.WithheldReasons, WithheldHelmValues) {
			t.Fatalf("withheldReasons = %v, want helm_values", plan.WithheldReasons)
		}
		if plan.Entries.Items[0].Category != PlanEntryCategoryHelmRelease ||
			plan.Entries.Items[0].Ref.ReleaseName != "r-install" ||
			plan.Entries.Items[0].Ref.ReleaseNamespace != "apps" {
			t.Fatalf("helm entry typed fields = %+v", plan.Entries.Items[0])
		}
		if plan.Entries.Items[len(plan.Entries.Items)-1].Category != PlanEntryCategoryResource {
			t.Fatalf("resource entry category = %q, want %q", plan.Entries.Items[len(plan.Entries.Items)-1].Category, PlanEntryCategoryResource)
		}

		// Clean report (only No Action) -> previewState = clean, entries empty.
		cleanRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "clean"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "No Action", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "ok"}},
				},
			},
		}}
		clean := ReadPlanWithOptions(nil, cleanRep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if clean.PreviewState != PlanPreviewClean || clean.Entries.Total != 0 || clean.EntriesExcludedNoAction != 1 {
			t.Fatalf("clean plan = %+v", clean)
		}
	})

	t.Run("unknown actions, mixed no-action with failed or pending features, empty status, and typed withholding", func(t *testing.T) {
		// Only unknown action -> previewState = other (never changes), partial cue in summary.
		unknownRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "unknown-only"},
			"status": map[string]any{
				"releaseReports": []any{
					map[string]any{"action": "FutureAction", "chartName": "acme/web", "releaseNamespace": "apps", "releaseName": "web", "chartVersion": "1.2.3"},
				},
			},
		}}
		uPlan := ReadPlanWithOptions(nil, unknownRep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if uPlan.PreviewState != PlanPreviewOther {
			t.Fatalf("only-unknown previewState = %q, want %q", uPlan.PreviewState, PlanPreviewOther)
		}
		if !strings.Contains(uPlan.Summary, "partial") || strings.Contains(uPlan.Summary, "No changes") {
			t.Fatalf("only-unknown summary = %q, want partial cue without No changes", uPlan.Summary)
		}
		if len(uPlan.Entries.Items) != 1 || uPlan.Entries.Items[0].Ref.ChartName != "acme/web" || uPlan.Entries.Items[0].Ref.ReleaseName != "web" || uPlan.Entries.Items[0].Ref.ReleaseNamespace != "apps" {
			t.Fatalf("helm chart/release identity = %+v", uPlan.Entries.Items)
		}

		// Mixed No Action Helm report + failed Resources feature -> previewState = error, never "No changes".
		profBoth := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "mixed"},
			"spec": map[string]any{
				"syncMode":   "DryRun",
				"helmCharts": []any{map[string]any{"chartName": "acme/web", "releaseName": "web", "releaseNamespace": "apps"}},
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
			},
		}}
		helmNoopRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "mixed--sveltos--spoke-a"},
			"status": map[string]any{
				"releaseReports": []any{
					map[string]any{"action": "No Action", "releaseNamespace": "apps", "releaseName": "web"},
				},
			},
		}}
		failedSummary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata":   map[string]any{"namespace": "fleet", "name": "mixed-sveltos-spoke-a"},
			"spec":       map[string]any{"clusterProfileSpec": profBoth.Object["spec"]},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioned"},
					map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "template error"},
				},
			},
		}}
		mixedFail := ReadPlanWithOptions(profBoth, helmNoopRep, nil, failedSummary, ReadPlanOptions{Detail: PlanDetailFull})
		if mixedFail.PreviewState != PlanPreviewError {
			t.Fatalf("No Action + failed feature previewState = %q, want %q", mixedFail.PreviewState, PlanPreviewError)
		}
		if strings.Contains(mixedFail.Summary, "No changes") {
			t.Fatalf("No Action + failed feature summary = %q, must not claim No changes", mixedFail.Summary)
		}

		// Multiple features reporting at different times: Helm reported No Action while Resources is still pending -> never clean / No changes.
		partialReport := ReadPlanWithOptions(profBoth, helmNoopRep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if partialReport.PreviewState == PlanPreviewClean {
			t.Fatalf("Helm No Action with Resources pending previewState = %q, must not be clean", partialReport.PreviewState)
		}
		if strings.Contains(partialReport.Summary, "No changes") || len(partialReport.Pending) != 1 || partialReport.Pending[0] != "Resources" {
			t.Fatalf("partial multi-feature plan = %+v", partialReport)
		}

		// Empty initialized status -> pending.
		emptyRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "empty"},
			"status": map[string]any{
				"resourceReports": []any{},
				"releaseReports":  []any{},
			},
		}}
		emptyPlan := ReadPlanWithOptions(profBoth, emptyRep, nil, nil, ReadPlanOptions{Detail: PlanDetailFull})
		if emptyPlan.State != PlanStatePending || emptyPlan.PreviewState != "" {
			t.Fatalf("empty initialized status plan = %+v, want pending", emptyPlan)
		}

		unresolvedPlan := ReadPlanWithOptions(nil, unknownRep, nil, nil, ReadPlanOptions{
			Detail:          PlanDetailStructure,
			StructureReason: PlanStructureOwnerUnresolved,
		})
		if unresolvedPlan.StructureReason != PlanStructureOwnerUnresolved || !slices.Contains(unresolvedPlan.WithheldReasons, WithheldOwnerUnresolved) {
			t.Fatalf("unresolved structure plan = %+v, want structureReason=owner_unresolved", unresolvedPlan)
		}

		// Typed withheldContent distinguishes diff vs non-diff message on secret-source profiles.
		secretSrcRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": "fleet", "name": "sec-src"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "message": "--- a\n+++ b\n+secret", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
					map[string]any{"action": "Conflict", "message": "already owned by other", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cfg2"}},
				},
			},
		}}
		secPlan := ReadPlanWithOptions(nil, secretSrcRep, nil, nil, ReadPlanOptions{
			Detail:               PlanDetailFull,
			WithholdSecretSource: true,
		})
		if len(secPlan.Entries.Items) != 2 ||
			secPlan.Entries.Items[0].WithheldContent != WithheldContentDiff ||
			secPlan.Entries.Items[1].WithheldContent != WithheldContentMessage {
			t.Fatalf("secret-source withheldContent = %+v, want [diff, message]", secPlan.Entries.Items)
		}
	})
}

func TestDescribeObjectAndReport_AllFiveDrawerFacts(t *testing.T) {
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": "rules"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"}},
		},
	}}
	pf := DescribeObject(prof)
	if pf == nil || pf.Profile == nil || pf.Profile.DetailTarget == nil ||
		pf.Profile.DetailTarget.Kind != "ClusterProfile" ||
		pf.Profile.DetailTarget.Group != ConfigGroup ||
		pf.Profile.DetailTarget.Name != "guardrails-next" ||
		pf.Profile.DetailLabel != "Open dry-run plan" || pf.Profile.Source.Count != 1 {
		t.Fatalf("profile drawer facts = %+v", pf)
	}

	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks"},
		"spec":       map[string]any{"workloadIdentity": map[string]any{"clientID": "abc"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
	}}
	cf := DescribeObject(sc)
	if cf == nil || cf.Cluster == nil || !cf.Cluster.HasWorkloadIdentity ||
		cf.Cluster.DetailTarget == nil || cf.Cluster.DetailTarget.Kind != "SveltosCluster" ||
		cf.Cluster.DetailTarget.Group != ClusterGroup ||
		cf.Cluster.DetailTarget.Namespace != "fleet" || cf.Cluster.DetailTarget.Name != "prod-eks" ||
		cf.Cluster.DetailLabel != "Open managed cluster" {
		t.Fatalf("cluster drawer facts = %+v", cf)
	}
	wire, err := json.Marshal(cf.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"profileCount", "profilesPartial", "healthEligibleProfiles", "unevaluatedProfiles", "delivery"} {
		if strings.Contains(string(wire), `"`+field+`":`) {
			t.Fatalf("cluster drawer emitted uncomputed %s: %s", field, wire)
		}
	}

	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "guardrails-next-sveltos-prod-eks",
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"name":       "guardrails-next",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks", "clusterType": "Sveltos"},
		"status": map[string]any{
			"failureMessage": "Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io \"x\": the object has been modified",
		},
	}}
	sf := DescribeObject(sum)
	if sf == nil || sf.Summary == nil || sf.Summary.OwnerProfile == nil || sf.Summary.OwnerProfile.Name != "guardrails-next" ||
		!sf.Summary.IsOptimisticLockConflict || sf.Summary.DetailTarget == nil ||
		sf.Summary.DetailTarget.Kind != "ClusterProfile" || sf.Summary.DetailTarget.Name != "guardrails-next" ||
		sf.Summary.Target == nil || sf.Summary.Target.Name != "prod-eks" {
		t.Fatalf("summary drawer facts = %+v", sf)
	}

	cc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "sveltos--prod-eks",
			"labels":    map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "podinfo",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
						},
					},
				},
			},
		},
	}}
	ccf := DescribeObject(cc)
	if ccf == nil || ccf.Configuration == nil || !ccf.Configuration.HasStatus || ccf.Configuration.Groups.Items[0].Resources.Total != 1 ||
		ccf.Configuration.Target == nil || ccf.Configuration.DetailTarget == nil ||
		ccf.Configuration.DetailTarget.Kind != "SveltosCluster" || ccf.Configuration.DetailTarget.Name != "prod-eks" {
		t.Fatalf("configuration drawer facts = %+v", ccf)
	}

	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "guardrails-next--sveltos--prod-eks",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"name":       "guardrails-next",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Conflict", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform", "name": "guardrails"}},
			},
		},
	}}
	rf := DescribeReport(rep, ReadPlanOptions{Detail: PlanDetailFull})
	if rf == nil || rf.OwnerProfile == nil || rf.OwnerProfile.Name != "guardrails-next" || rf.Plan == nil ||
		rf.Plan.PreviewState != PlanPreviewWouldConflict ||
		rf.DetailTarget == nil || rf.DetailTarget.Kind != "ClusterProfile" || rf.DetailTarget.Name != "guardrails-next" {
		t.Fatalf("report drawer facts = %+v", rf)
	}
}

func TestPlanFreshnessProducerThroughWire(t *testing.T) {
	mkProf := func(cmName string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "dryrun-freshness", "uid": "uid-fresh"},
			"spec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": cmName}},
			},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}}
	}
	mkSum := func(cmName string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "fleet",
				"name":      "dryrun-freshness-sveltos-spoke-a",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-freshness", "uid": "uid-fresh",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "spoke-a",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode":   "DryRun",
					"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": cmName}},
				},
			},
		}}
	}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "dryrun-freshness--sveltos--spoke-a",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "dryrun-freshness", "uid": "uid-fresh",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "+k: v", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cfg-v2"}},
			},
		},
	}}

	// Matching spec copy -> freshness stays unknown (never claims current or mayPredateChange).
	matchedDetail, err := BuildProfileDetail(ProfileDetailInput{
		Context:             "ctx",
		Profile:             mkProf("cfg-v2"),
		Summaries:           []*unstructured.Unstructured{mkSum("cfg-v2")},
		Reports:             []*unstructured.Unstructured{rep},
		SummariesRead:       ScopeRead{Complete: true},
		ReportsRead:         ScopeRead{Complete: true},
		IncludeEvidence:     true,
		IncludePlanOverview: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	matchedWire, err := json.Marshal(matchedDetail)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(matchedWire), "mayPredateChange") || strings.Contains(string(matchedWire), "summary_reconcile_heuristic") {
		t.Fatalf("removed freshness tokens appeared on wire: %s", matchedWire)
	}
	if len(matchedDetail.PlanOverview.Items) != 1 || matchedDetail.PlanOverview.Items[0].Freshness.Status != PlanFreshnessUnknown {
		t.Fatalf("matching spec planOverview freshness = %+v, want unknown", matchedDetail.PlanOverview.Items)
	}

	// Differing summary spec copy -> freshness is previousSpec with spec_copy_diff basis on wire.
	staleDetail, err := BuildProfileDetail(ProfileDetailInput{
		Context:             "ctx",
		Profile:             mkProf("cfg-v2"),
		Summaries:           []*unstructured.Unstructured{mkSum("cfg-v1")},
		Reports:             []*unstructured.Unstructured{rep},
		SummariesRead:       ScopeRead{Complete: true},
		ReportsRead:         ScopeRead{Complete: true},
		IncludeEvidence:     true,
		IncludePlanOverview: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	staleWire, err := json.Marshal(staleDetail)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ProfileDetail
	if err := json.Unmarshal(staleWire, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.PlanOverview.Items) != 1 ||
		decoded.PlanOverview.Items[0].Freshness.Status != PlanFreshnessPreviousSpec ||
		decoded.PlanOverview.Items[0].Freshness.Basis != PlanFreshnessBasisSpecCopyDiff {
		t.Fatalf("decoded stale planOverview freshness = %+v, want previousSpec / spec_copy_diff", decoded.PlanOverview.Items)
	}
	if len(decoded.Targets.Items) != 1 || decoded.Targets.Items[0].Plan == nil ||
		decoded.Targets.Items[0].Plan.Freshness.Status != PlanFreshnessPreviousSpec ||
		decoded.Targets.Items[0].Plan.Freshness.Basis != PlanFreshnessBasisSpecCopyDiff {
		t.Fatalf("decoded target evidence plan freshness = %+v, want previousSpec / spec_copy_diff", decoded.Targets.Items)
	}
}

func TestReadPlanWithOptions_FeatureFailureOutranksHelmConflict(t *testing.T) {
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "mixed", "uid": "cp-mixed"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"helmCharts": []any{map[string]any{"releaseNamespace": "apps", "releaseName": "web"}},
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": "tpl"}},
		},
	}}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"namespace": "fleet", "name": "mixed--sveltos--spoke"},
		"status": map[string]any{
			"releaseReports": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "web", "action": "Conflict", "message": "already managed by ClusterProfile/other"},
			},
		},
	}}

	// Real Resources failure alongside Helm conflict: PreviewState must be error,
	// preserving both Failed=["Resources"] and ActionCounts.Conflict=1.
	sumRealErr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"namespace": "fleet", "name": "mixed-sum"},
		"spec": map[string]any{
			"clusterProfileSpec": map[string]any{
				"syncMode":   "DryRun",
				"helmCharts": []any{map[string]any{"releaseNamespace": "apps", "releaseName": "web"}},
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": "tpl"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": dryRunMessage},
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "template render error"},
			},
		},
	}}
	planErr := ReadPlanWithOptions(prof, rep, nil, sumRealErr, ReadPlanOptions{Detail: PlanDetailFull})
	if planErr.PreviewState != PlanPreviewError {
		t.Fatalf("mixed conflict+feature error previewState = %q, want %q", planErr.PreviewState, PlanPreviewError)
	}
	if !slices.Equal(planErr.Failed, []string{"Resources"}) {
		t.Fatalf("plan.Failed = %v, want [Resources]", planErr.Failed)
	}
	if planErr.ActionCounts == nil || planErr.ActionCounts.Conflict != 1 {
		t.Fatalf("plan.ActionCounts = %+v, want Conflict=1 preserved", planErr.ActionCounts)
	}

	// Helm conflict-only failure (explained by helmReleaseSummaries Conflict) stays wouldConflict.
	sumConflictOnly := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"namespace": "fleet", "name": "mixed-sum"},
		"spec": map[string]any{
			"clusterProfileSpec": map[string]any{
				"syncMode":   "DryRun",
				"helmCharts": []any{map[string]any{"releaseNamespace": "apps", "releaseName": "web"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "cannot manage chart apps/web. already managed by ClusterProfile/other"},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Conflict", "conflictMessage": "already managed by ClusterProfile/other"},
			},
		},
	}}
	planConflict := ReadPlanWithOptions(prof, rep, nil, sumConflictOnly, ReadPlanOptions{Detail: PlanDetailFull})
	if planConflict.PreviewState != PlanPreviewWouldConflict || len(planConflict.Failed) != 0 {
		t.Fatalf("helm-conflict-only plan = previewState %q failed %v, want wouldConflict and empty failed", planConflict.PreviewState, planConflict.Failed)
	}
}

func TestBuildProfileDetail_InlineTotalsUnderTightBudget(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	prof := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "tight-dry", "uid": "cp-tight"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": "rules"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "active-1"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "active-2"},
			},
		},
	}}
	var sums, reps []*unstructured.Unstructured
	mkOwner := []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "tight-dry", "uid": "cp-tight"}}
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("active-%d", i)
		sums = append(sums, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{"namespace": "fleet", "name": "sum-" + name, "uid": "uid-" + name, "ownerReferences": mkOwner},
			"spec":     map[string]any{"clusterNamespace": "fleet", "clusterName": name, "clusterType": "Sveltos", "clusterProfileSpec": map[string]any{"syncMode": "DryRun"}},
		}})
		reps = append(reps, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterReport",
			"metadata": map[string]any{
				"namespace": "fleet", "name": "tight-dry--sveltos--" + name, "uid": "rep-" + name,
				"labels":          map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": mkOwner,
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": name},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{
						"action":   "Update",
						"message":  "--- a\n+++ b\n+" + strings.Repeat("x", 3000),
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cfg-" + name},
					},
				},
			},
		}})
	}
	// Inline removal previews must be clipped to fit the budget.
	for i := 1; i <= 16; i++ {
		rName := fmt.Sprintf("rem-%d", i)
		sums = append(sums, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{"namespace": "fleet", "name": "sum-" + rName, "uid": "uid-" + rName, "ownerReferences": mkOwner},
			"spec":     map[string]any{"clusterNamespace": "fleet", "clusterName": rName, "clusterType": "Sveltos", "clusterProfileSpec": map[string]any{"syncMode": "DryRun"}},
		}})
	}
	for i := 1; i <= 3; i++ {
		cName := fmt.Sprintf("clean-%d", i)
		sums = append(sums, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": "fleet", "name": "sum-" + cName, "uid": "uid-" + cName,
				"deletionTimestamp": "2026-12-08T18:00:00Z",
				"ownerReferences":   mkOwner,
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": cName, "clusterType": "Sveltos", "clusterProfileSpec": map[string]any{"syncMode": "DryRun"}},
		}})
	}

	baseIn := ProfileDetailInput{
		Context:             "ctx",
		Profile:             prof,
		Summaries:           sums,
		Reports:             reps,
		SummariesRead:       allRead,
		ReportsRead:         allRead,
		ReportsFullRead:     allRead,
		IncludePlanOverview: true,
		ByteBudget:          minByteBudget,
	}
	first, err := BuildProfileDetail(baseIn)
	if err != nil {
		t.Fatalf("first BuildProfileDetail: %v", err)
	}
	if first.Cleanup.Total != 3 || first.RemovalPreviews.Total != 16 {
		t.Fatalf("totals = cleanup %d removal %d, want 3 and 16", first.Cleanup.Total, first.RemovalPreviews.Total)
	}
	wire, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire)+1 > minByteBudget {
		t.Fatalf("profile detail size = %d, budget %d", len(wire)+1, minByteBudget)
	}
	if !first.RemovalPreviews.Truncated() {
		t.Fatalf("expected clipped removal previews with total preserved, got %d rows", len(first.RemovalPreviews.Items))
	}
}

func TestBoundProfileDetail_PreservesCleanupWhileClippingRemovalPreviews(t *testing.T) {
	const previewCount = 500
	cleanup := TargetSummary{
		Ref:   Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "cleanup"},
		State: StateCleanup,
	}
	previews := make([]TargetDetail, previewCount)
	reason := strings.Repeat("x", 5<<10)
	for i := range previews {
		previews[i] = TargetDetail{
			TargetSummary: TargetSummary{
				Ref:    Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("preview-%03d", i)},
				Reason: reason,
			},
		}
	}
	detail := ProfileDetail{
		Cleanup:         newPage([]TargetSummary{cleanup}),
		RemovalPreviews: InlinePage[TargetDetail]{Items: previews, Total: previewCount},
	}

	if err := boundProfileDetail(&detail, 0, 0, nil, DefaultByteBudget); err != nil {
		t.Fatal(err)
	}
	if detail.Cleanup.Total != 1 || len(detail.Cleanup.Items) != 1 || detail.Cleanup.Items[0].Ref != cleanup.Ref {
		t.Fatalf("cleanup = %+v, want the original record and total 1", detail.Cleanup)
	}
	if detail.RemovalPreviews.Total != previewCount || len(detail.RemovalPreviews.Items) == 0 || !detail.RemovalPreviews.Truncated() {
		t.Fatalf("removal previews = %d of %d, want a clipped non-empty page with total %d",
			len(detail.RemovalPreviews.Items), detail.RemovalPreviews.Total, previewCount)
	}
	wire, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire)+1 > DefaultByteBudget {
		t.Fatalf("profile detail size = %d, budget %d", len(wire)+1, DefaultByteBudget)
	}
}

func TestGroupPlansByOutline_AggregatesWithholdingOrderIndependentlyAndDropsEntryWithheldReason(t *testing.T) {
	entryRef := PlanEntryRef{Kind: "ConfigMap", Namespace: "apps", Name: "cfg"}
	directPlan := targetPlan{
		Target: Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-a", Name: "spoke-a"},
		Plan: Plan{
			State:        PlanStateReported,
			Detail:       PlanDetailFull,
			PreviewState: PlanPreviewChanges,
			Summary:      "1 update",
			ActionCounts: &PlanActionCounts{Update: 1},
			Entries: newPage([]PlanEntry{
				{Source: "resources", Category: PlanEntryCategoryResource, Action: "Update", Ref: entryRef, Diff: "--- a\n+++ b\n"},
			}),
		},
	}
	d1WithheldPlan := targetPlan{
		Target: Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-b", Name: "spoke-b"},
		Plan: Plan{
			State:           PlanStateReported,
			Detail:          PlanDetailFull,
			PreviewState:    PlanPreviewChanges,
			Summary:         "1 update",
			ActionCounts:    &PlanActionCounts{Update: 1},
			WithheldReasons: []PlanWithheldReason{WithheldSecretSourceProfile},
			Entries: newPage([]PlanEntry{
				{Source: "resources", Category: PlanEntryCategoryResource, Action: "Update", Ref: entryRef, WithheldReason: WithheldSecretSourceProfile, WithheldContent: WithheldContentDiff},
			}),
		},
	}

	gAB, _ := groupPlansByOutline([]targetPlan{directPlan, d1WithheldPlan})
	gBA, _ := groupPlansByOutline([]targetPlan{d1WithheldPlan, directPlan})
	for label, groups := range map[string][]PlanGroup{"direct-first": gAB, "withheld-first": gBA} {
		if len(groups) != 1 || len(groups[0].Targets.Items) != 2 {
			t.Fatalf("%s: groups = %+v, want 1 merged group with 2 targets", label, groups)
		}
		if !slices.Equal(groups[0].WithheldReasons, []PlanWithheldReason{WithheldSecretSourceProfile}) {
			t.Fatalf("%s: group WithheldReasons = %v, want [secret_source_profile]", label, groups[0].WithheldReasons)
		}
		if len(groups[0].Entries.Items) != 1 || groups[0].Entries.Items[0].WithheldReason != "" {
			t.Fatalf("%s: outline entry retained per-target withheldReason: %+v", label, groups[0].Entries.Items)
		}
	}
}
