package sveltos

import (
	"reflect"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestRegistrationRecreationCatchUpWindowAcrossSurfaces(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	tk := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod"}

	regB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "prod", "uid": "uid-B",
			"creationTimestamp": "2026-12-08T12:00:00Z",
		},
		"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	// Profile status already caught up to B's UID, while Summary and
	// ClusterConfiguration still carry A's earlier timestamps.
	profB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"spec": map[string]any{
			"syncMode": "Continuous",
			"helmCharts": []any{map[string]any{
				"releaseName": "web", "releaseNamespace": "default", "chartName": "web",
			}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-B"},
			},
		},
	}}
	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "app-sveltos-prod", "uid": "sum-1",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"},
			},
		},
	}}
	cfgA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod", "uid": "cfg-1",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"labels":            map[string]any{"projectsveltos.io/cluster-name": "prod", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "app",
				"Features": []any{map[string]any{
					"featureID": "Resources",
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T10:05:00Z"}},
				}},
			}},
		},
	}}

	// 1. Profile detail: no Delivered, not health-eligible, no live Helm links,
	// recorded inventory stays inspectable with Historical=true.
	pd, err := BuildProfileDetail(ProfileDetailInput{
		Context:                    "mgmt",
		Profile:                    profB,
		Summaries:                  []*unstructured.Unstructured{sumA},
		SummariesRead:              allRead,
		SveltosClusters:            []*unstructured.Unstructured{regB},
		RolloutSveltosClustersRead: allRead,
		Configurations:             []*unstructured.Unstructured{cfgA},
		ConfigurationsRead:         allRead,
		IncludeEvidence:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pd.Targets.Items) != 1 {
		t.Fatalf("profile detail targets = %+v, want 1", pd.Targets.Items)
	}
	tgt := pd.Targets.Items[0]
	if tgt.State == StateDelivered || !tgt.Historical || tgt.HealthEligibility != HealthEligibilityNotDeployed ||
		tgt.LastApplied != "" || len(tgt.HelmTargets) != 0 {
		t.Fatalf("profile detail historical target = %+v, want non-Delivered + historical + notDeployed + empty lastApplied/helmTargets", tgt)
	}
	if tgt.Applied == nil || !tgt.Applied.Historical || len(tgt.Applied.Resources.Items) != 1 {
		t.Fatalf("profile detail historical applied = %+v, want historical=true with inspectable resources", tgt.Applied)
	}
	if pd.Delivery.Counts.Delivered != 0 || pd.Delivery.Counts.HealthEligible != 0 {
		t.Fatalf("profile detail rollup = %+v, want delivered=0 healthEligible=0", pd.Delivery)
	}

	// 2. Cluster detail for B: no Delivered, zero healthEligibleProfiles,
	// applied group kept inspectable as historical.
	cd, err := BuildClusterDetail(ClusterDetailInput{
		Context:                    "mgmt",
		Target:                     Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod", UID: "uid-B"},
		Registration:               regB,
		RolloutRegistrations:       []*unstructured.Unstructured{regB},
		ClusterProfiles:            []*unstructured.Unstructured{profB},
		Summaries:                  []*unstructured.Unstructured{sumA},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: allRead,
		IncludeApplied:             true,
		Configuration:              cfgA,
		ConfigurationRead:          allRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cd.Profiles.Items) != 1 || cd.Profiles.Items[0].Delivery.State == StateDelivered || !cd.Profiles.Items[0].Delivery.Historical || cd.Profiles.Items[0].Delivery.LastApplied != "" {
		t.Fatalf("cluster detail profiles = %+v, want 1 non-Delivered historical profile", cd.Profiles.Items)
	}
	if cd.Registration.HealthEligibleProfiles != 0 || (cd.Registration.Delivery != nil && cd.Registration.Delivery.Counts.Delivered != 0) {
		t.Fatalf("cluster detail registration rollup = %+v, want 0 delivered and 0 healthEligible", cd.Registration)
	}
	if len(cd.Applied.Items) != 1 || !cd.Applied.Items[0].Historical || len(cd.Applied.Items[0].Resources.Items) != 1 {
		t.Fatalf("cluster detail applied = %+v, want 1 historical applied group with inspectable resources", cd.Applied.Items)
	}

	// 3. Overview / Clusters board: neither profile nor cluster row reports Delivered or HealthEligible.
	ov, err := BuildOverview(OverviewInput{
		Context:                    "mgmt",
		Installed:                  new(true),
		ClusterProfiles:            []*unstructured.Unstructured{profB},
		Summaries:                  []*unstructured.Unstructured{sumA},
		SveltosClusters:            []*unstructured.Unstructured{regB},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		SveltosClustersRead:        allRead,
		RolloutSveltosClustersRead: allRead,
		IncludeProfiles:            true,
		IncludeRegistrations:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Delivery.Counts.Delivered != 0 || ov.Profiles.Items[0].Delivery.Counts.HealthEligible != 0 || !ov.Profiles.Items[0].Partial {
		t.Fatalf("overview profile = %+v, want delivered=0 healthEligible=0 partial=true", ov.Profiles.Items)
	}
	if len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].HealthEligibleProfiles != 0 || (ov.Registrations.Items[0].Delivery != nil && ov.Registrations.Items[0].Delivery.Counts.Delivered != 0) {
		t.Fatalf("overview registration = %+v, want delivered=0 healthEligible=0", ov.Registrations.Items)
	}

	// 4. Applied batch agrees: historical + notDeployed + empty LastApplied + inspectable resources.
	appRes := ResolveAppliedBatch(AppliedBatchInput{
		Pairs:           []AppliedBatchPairRequest{{Target: tk, TargetUID: "uid-B", Profile: Ref{Kind: "ClusterProfile", Name: "app", UID: "cp-1"}}},
		ClusterProfiles: []*unstructured.Unstructured{profB}, ClusterProfilesRead: allRead,
		Summaries: []*unstructured.Unstructured{sumA}, SummariesRead: allRead,
		SveltosClusters: []*unstructured.Unstructured{regB}, SveltosClustersRead: allRead,
		Configurations: []*unstructured.Unstructured{cfgA}, ConfigurationsRead: allRead,
	})
	if len(appRes.Items) != 1 || !appRes.Items[0].Historical || appRes.Items[0].HealthEligibility != HealthEligibilityNotDeployed ||
		appRes.Items[0].LastApplied != "" || len(appRes.Items[0].Resources.Items) != 1 {
		t.Fatalf("applied batch historical = %+v", appRes.Items)
	}

	// 5. UID mismatch (profile still records uid-A while live registration is uid-B):
	// delivery is gated (not Delivered), StaleRegistration+Historical are set, and applied stays inspectable as historical.
	profA := profB.DeepCopy()
	profA.Object["status"].(map[string]any)["matchingClusters"].([]any)[0].(map[string]any)["uid"] = "uid-A"
	pdMismatch, err := BuildProfileDetail(ProfileDetailInput{
		Context:                    "mgmt",
		Profile:                    profA,
		Summaries:                  []*unstructured.Unstructured{sumA},
		SummariesRead:              allRead,
		SveltosClusters:            []*unstructured.Unstructured{regB},
		RolloutSveltosClustersRead: allRead,
		Configurations:             []*unstructured.Unstructured{cfgA},
		ConfigurationsRead:         allRead,
		IncludeEvidence:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pdMismatch.Targets.Items) != 1 {
		t.Fatalf("UID mismatch targets = %+v, want 1", pdMismatch.Targets.Items)
	}
	mt := pdMismatch.Targets.Items[0]
	if mt.State == StateDelivered || !mt.StaleRegistration || !mt.Historical || mt.HealthEligibility != HealthEligibilityNotDeployed || mt.LastApplied != "" || len(mt.HelmTargets) != 0 {
		t.Fatalf("UID mismatch target = %+v, want non-Delivered + staleRegistration + historical + empty lastApplied/helmTargets", mt)
	}
	if mt.Applied == nil || !mt.Applied.Historical || len(mt.Applied.Resources.Items) != 1 {
		t.Fatalf("UID mismatch applied = %+v, want historical=true with inspectable resources", mt.Applied)
	}
	if pdMismatch.Delivery.Counts.Delivered != 0 || !pdMismatch.Partial {
		t.Fatalf("UID mismatch delivery = %+v, want delivered=0 partial=true", pdMismatch.Delivery)
	}

	// 6. Unavailable registration evidence qualifies delivery as last recorded + partial.
	sumDelivered := sumA.DeepCopy()
	sumDelivered.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"},
		map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"},
	}
	pdUnavail, err := BuildProfileDetail(ProfileDetailInput{
		Context:                    "mgmt",
		Profile:                    profB,
		Summaries:                  []*unstructured.Unstructured{sumDelivered},
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: ScopeRead{Covers: func(string) bool { return false }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !pdUnavail.Partial || pdUnavail.Delivery.Certainty != DeliveryCertaintyLowerBound || len(pdUnavail.Targets.Items) != 1 ||
		pdUnavail.Targets.Items[0].Reason != "Last recorded delivery; current cluster registration could not be verified" {
		t.Fatalf("unavailable registration delivery = partial:%v certainty:%q target:%+v", pdUnavail.Partial, pdUnavail.Delivery.Certainty, pdUnavail.Targets.Items)
	}
}

func TestPausedCanaryReleasesRolloutWaveSlot(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	canaryRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "canary", "uid": "u-canary"}
	prodRef := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "u-prod"}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "rollout-app", "uid": "cp-roll"},
		"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": []any{canaryRef, prodRef},
			"updatingClusters": map[string]any{"clusters": []any{canaryRef}},
		},
	}}
	failedCanarySum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "rollout-app-sveltos-canary", "uid": "sum-canary",
			"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "rollout-app", "uid": "cp-roll"}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "canary", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply failed"}},
		},
	}}
	mkReg := func(name, uid string, paused bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "fleet", "name": name, "uid": uid},
			"spec":     map[string]any{"paused": paused},
			"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
	}
	prodReg := mkReg("prod", "u-prod", false)

	// 1. Unpaused failed canary halts the wave: prod waits behind halted wave.
	dHalted := ReadDeliveryWithOptions(cp, []*unstructured.Unstructured{failedCanarySum}, allRead, DeliveryOptions{
		Registrations:              []*unstructured.Unstructured{mkReg("canary", "u-canary", false), prodReg},
		RolloutSveltosClustersRead: allRead,
	})
	if len(dHalted.RolloutHaltedBy) != 1 || dHalted.RolloutHaltedBy[0].Name != "canary" {
		t.Fatalf("unpaused failed canary RolloutHaltedBy = %+v, want [canary]", dHalted.RolloutHaltedBy)
	}

	// 2. Paused failed canary releases its slot: never report a confirmed halt in ProfileDetail or ClusterDetail.
	pausedCanaryReg := mkReg("canary", "u-canary", true)
	pdPaused, err := BuildProfileDetail(ProfileDetailInput{
		Context:                    "mgmt",
		Profile:                    cp,
		Summaries:                  []*unstructured.Unstructured{failedCanarySum},
		SummariesRead:              allRead,
		SveltosClusters:            []*unstructured.Unstructured{pausedCanaryReg, prodReg},
		RolloutSveltosClustersRead: allRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(pdPaused.Delivery.Warnings, WarningRolloutHalted) || len(pdPaused.Delivery.RolloutHaltedBy) != 0 {
		t.Fatalf("paused canary must not halt wave in profile detail: %+v", pdPaused.Delivery)
	}
	for _, tgt := range pdPaused.Targets.Items {
		if tgt.Ref.Name == "prod" && tgt.State == StateWaiting {
			t.Fatalf("prod must not report waiting behind paused canary: %+v", tgt)
		}
	}

	cdPaused, err := BuildClusterDetail(ClusterDetailInput{
		Context:                    "mgmt",
		Target:                     Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod", UID: "u-prod"},
		Registration:               prodReg,
		RolloutRegistrations:       []*unstructured.Unstructured{pausedCanaryReg, prodReg},
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{failedCanarySum},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: allRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cdPaused.Profiles.Items) != 1 || cdPaused.Profiles.Items[0].Delivery.State == StateWaiting {
		t.Fatalf("cluster detail for prod behind paused canary = %+v, must not be waiting/halted", cdPaused.Profiles.Items)
	}

	// 3. Unavailable holder registration: omit inferred waiting/halted attribution.
	cdUnv, err := BuildClusterDetail(ClusterDetailInput{
		Context:                    "mgmt",
		Target:                     Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod", UID: "u-prod"},
		Registration:               prodReg,
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{failedCanarySum},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: ScopeRead{Covers: func(string) bool { return false }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cdUnv.Profiles.Items) != 1 || cdUnv.Profiles.Items[0].Delivery.State == StateWaiting {
		t.Fatalf("cluster detail with unavailable wave holder = %+v, must omit inferred waiting/halted", cdUnv.Profiles.Items)
	}
}

func TestFailedAttemptDoesNotAdvanceLastAppliedClock(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "u-1"},
			},
		},
	}}
	failedSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "app-sveltos-prod", "uid": "sum-1",
			"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "boom", "lastAppliedTime": "2026-12-08T15:00:00Z"},
			},
		},
	}}
	// First failed apply (no inventory): LastApplied must be empty, LastAttemptTime carries the failure timestamp.
	d := ReadDeliveryWithOptions(cp, []*unstructured.Unstructured{failedSum}, allRead, DeliveryOptions{})
	if d.LastApplied != "" || d.Targets[0].Detail.LastApplied != "" || d.Targets[0].Detail.LastAttemptTime != "2026-12-08T15:00:00Z" {
		t.Fatalf("first failed apply: delivery.LastApplied=%q target=%+v", d.LastApplied, d.Targets[0].Detail)
	}
	ov, err := BuildOverview(OverviewInput{
		Context: "mgmt", Installed: new(true),
		ClusterProfiles: []*unstructured.Unstructured{cp}, Summaries: []*unstructured.Unstructured{failedSum},
		ClusterProfilesRead: allRead, ProfilesRead: allRead, SummariesRead: allRead, IncludeProfiles: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ov.Profiles.Items[0].Delivery.LastApplied != "" {
		t.Fatalf("overview LastApplied on failed attempt = %q, want empty", ov.Profiles.Items[0].Delivery.LastApplied)
	}

	// Repeated failure after earlier deployed inventory: ProfileDetail uses inventory timestamp, never failure timestamp.
	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod", "uid": "cfg-1",
			"labels":          map[string]any{"projectsveltos.io/cluster-name": "prod", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "app",
				"Features": []any{map[string]any{
					"featureID": "Resources",
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T11:00:00Z"}},
				}},
			}},
		},
	}}
	pd, err := BuildProfileDetail(ProfileDetailInput{
		Context: "mgmt", Profile: cp, Summaries: []*unstructured.Unstructured{failedSum}, SummariesRead: allRead,
		Configurations: []*unstructured.Unstructured{cfg}, ConfigurationsRead: allRead, IncludeEvidence: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pd.Targets.Items[0].LastApplied != "2026-12-08T11:00:00Z" || pd.Targets.Items[0].LastAttemptTime != "2026-12-08T15:00:00Z" {
		t.Fatalf("profile detail failed after earlier apply: lastApplied=%q lastAttempt=%q", pd.Targets.Items[0].LastApplied, pd.Targets.Items[0].LastAttemptTime)
	}
}

func TestSelectedTargetNeverWidensProfileListScope(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "prod", "name": "p1", "uid": "u-p1"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "edge", "uid": "u-edge"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "broken", "uid": "u-broken"},
			},
		},
	}}
	mkSum := func(ns, name, status, fail string) *unstructured.Unstructured {
		fs := map[string]any{"featureID": "Resources", "status": status}
		if fail != "" {
			fs["failureMessage"] = fail
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": ns, "name": "app-sveltos-" + name, "uid": "sum-" + ns + "-" + name,
				"ownerReferences": []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
			},
			"spec":   map[string]any{"clusterNamespace": ns, "clusterName": name, "clusterType": "Sveltos"},
			"status": map[string]any{"featureSummaries": []any{fs}},
		}}
	}
	sums := []*unstructured.Unstructured{
		mkSum("prod", "p1", "Provisioned", ""),
		mkSum("canary", "edge", "Provisioned", ""),
		mkSum("canary", "broken", "Failed", "boom"),
	}
	baseIn := ProfileDetailInput{
		Context:                 "mgmt",
		Profile:                 cp,
		Summaries:               sums,
		SummariesRead:           allRead,
		TargetNamespaceAllowed:  func(ns string) bool { return ns == "prod" || ns == "canary" },
		DisplayNamespaceAllowed: func(ns string) bool { return ns == "prod" },
		IncludeEvidence:         true,
		ConfigurationsRead:      allRead,
	}
	withoutSel, err := BuildProfileDetail(baseIn)
	if err != nil {
		t.Fatal(err)
	}
	selKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "canary", Name: "edge"}
	withSelIn := baseIn
	withSelIn.SelectedTarget = &selKey
	withSel, err := BuildProfileDetail(withSelIn)
	if err != nil {
		t.Fatal(err)
	}

	if withSel.Targets.Total != 1 || len(withSel.Targets.Items) != 1 || withSel.Targets.Items[0].Ref.Name != "p1" {
		t.Fatalf("selectedTarget widened ordinary list: %+v", withSel.Targets)
	}
	if !reflect.DeepEqual(withSel.StateCounts, withoutSel.StateCounts) || withSel.Delivery.Counts != withoutSel.Delivery.Counts {
		t.Fatalf("selectedTarget altered counts: with=%+v without=%+v", withSel.StateCounts, withoutSel.StateCounts)
	}
	if withSel.SelectedTarget == nil || withSel.SelectedTarget.Membership != MembershipActive ||
		withSel.SelectedTarget.Target == nil || withSel.SelectedTarget.Target.Ref.Name != "edge" {
		t.Fatalf("selectedTarget envelope = %+v, want active canary/edge", withSel.SelectedTarget)
	}
	if slices.ContainsFunc(withSel.Targets.Items, func(td TargetDetail) bool { return td.Ref.Namespace == "canary" }) {
		t.Fatalf("canary targets leaked into prod-filtered list")
	}
}

func TestMissingRegistrationEvidenceGuardsExactDelivery(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	keyA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-a", Name: "spoke-a"}
	keyB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-b", Name: "spoke-b"}

	regA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "team-a", "name": "spoke-a", "uid": "uid-a", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "shared", "uid": "cp-shared", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a", "uid": "uid-a"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-b", "name": "spoke-b", "uid": "uid-b"},
			},
		},
	}}
	makeSum := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"namespace": ns, "name": "shared-sveltos-" + name, "uid": "sum-" + name,
				"creationTimestamp": "2026-12-08T10:00:00Z",
				"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "shared", "uid": "cp-shared"}},
			},
			"spec": map[string]any{"clusterNamespace": ns, "clusterName": name, "clusterType": "Sveltos"},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"}},
			},
		}}
	}
	sumA := makeSum("team-a", "spoke-a")
	sumB := makeSum("team-b", "spoke-b")
	cfgB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "team-b", "name": "sveltos--spoke-b", "uid": "cfg-b",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"labels":            map[string]any{"projectsveltos.io/cluster-name": "spoke-b", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "shared", "uid": "cp-shared"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "shared",
				"Features": []any{map[string]any{
					"featureID": "Resources",
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web", "lastAppliedTime": "2026-12-08T10:05:00Z"}},
				}},
			}},
		},
	}}

	// 1. Covered absence of deleted cluster spoke-b marks target historical (not delivered/eligible/exact)
	// while preserving recorded inventory with Historical=true on both profile detail and cluster detail.
	pdDeleted, err := BuildProfileDetail(ProfileDetailInput{
		Context:                    "mgmt",
		Profile:                    cp,
		Summaries:                  []*unstructured.Unstructured{sumA, sumB},
		SummariesRead:              allRead,
		SveltosClusters:            []*unstructured.Unstructured{regA},
		RolloutSveltosClustersRead: allRead,
		Configurations:             []*unstructured.Unstructured{cfgB},
		ConfigurationsRead:         allRead,
		IncludeEvidence:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var tgtA, tgtB *TargetDetail
	for i := range pdDeleted.Targets.Items {
		switch pdDeleted.Targets.Items[i].Ref.Name {
		case "spoke-a":
			tgtA = &pdDeleted.Targets.Items[i]
		case "spoke-b":
			tgtB = &pdDeleted.Targets.Items[i]
		}
	}
	if tgtA == nil || tgtA.State != StateDelivered || tgtA.Historical {
		t.Fatalf("live spoke-a = %+v, want delivered and non-historical", tgtA)
	}
	if tgtB == nil || tgtB.State == StateDelivered || !tgtB.Historical ||
		tgtB.HealthEligibility != HealthEligibilityNotDeployed || tgtB.Reason == "" {
		t.Fatalf("deleted spoke-b = %+v, want historical non-delivered notDeployed with reason", tgtB)
	}
	if tgtB.Applied == nil || !tgtB.Applied.Historical || len(tgtB.Applied.Resources.Items) != 1 {
		t.Fatalf("deleted spoke-b applied = %+v, want historical=true with recorded resources", tgtB.Applied)
	}
	if pdDeleted.Delivery.Certainty == DeliveryCertaintyExact || !pdDeleted.Partial {
		t.Fatalf("profile detail with deleted target = partial:%v certainty:%q", pdDeleted.Partial, pdDeleted.Delivery.Certainty)
	}

	cdDeleted, err := BuildClusterDetail(ClusterDetailInput{
		Context:                    "mgmt",
		Target:                     Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-b", Name: "spoke-b"},
		RegistrationState:          RegistrationNotRegistered,
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{sumA, sumB},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: allRead,
		IncludeApplied:             true,
		Configuration:              cfgB,
		ConfigurationRead:          allRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cdDeleted.Profiles.Items) != 1 || cdDeleted.Profiles.Items[0].Delivery.State == StateDelivered || !cdDeleted.Profiles.Items[0].Delivery.Historical {
		t.Fatalf("deleted cluster detail profiles = %+v, want 1 historical non-delivered profile", cdDeleted.Profiles.Items)
	}
	if !cdDeleted.Registration.Partial || cdDeleted.Registration.Delivery == nil || cdDeleted.Registration.Delivery.Certainty == DeliveryCertaintyExact {
		t.Fatalf("deleted cluster detail registration = %+v, want partial rollup", cdDeleted.Registration)
	}
	if len(cdDeleted.Applied.Items) != 1 || !cdDeleted.Applied.Items[0].Historical || len(cdDeleted.Applied.Items[0].Resources.Items) != 1 {
		t.Fatalf("deleted cluster detail applied = %+v, want historical=true with recorded resources", cdDeleted.Applied.Items)
	}

	// 2. Denied registration read in team-b (team-a covered): scoped rollup for team-b is partial/lowerBound,
	// while scoped rollup for team-a stays exact (qualification remains local to affected target).
	onlyTeamAReg := ScopeRead{Covers: func(ns string) bool { return ns == "team-a" }}
	ovScopedB, err := BuildOverview(OverviewInput{
		Context:                    "mgmt",
		Installed:                  new(true),
		IncludeProfiles:            true,
		FilterTargets:              map[TargetKey]bool{keyB: true},
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{sumA, sumB},
		SveltosClusters:            []*unstructured.Unstructured{regA},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: onlyTeamAReg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ovScopedB.Profiles.Items) != 1 || ovScopedB.Profiles.Items[0].Delivery.Certainty == DeliveryCertaintyExact ||
		ovScopedB.Profiles.Items[0].Delivery.Certainty != DeliveryCertaintyLowerBound || !ovScopedB.Profiles.Items[0].Partial {
		t.Fatalf("scoped overview for unread registration team-b = %+v, want partial + lowerBound", ovScopedB.Profiles.Items)
	}

	ovScopedA, err := BuildOverview(OverviewInput{
		Context:                    "mgmt",
		Installed:                  new(true),
		IncludeProfiles:            true,
		FilterTargets:              map[TargetKey]bool{keyA: true},
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{sumA, sumB},
		SveltosClusters:            []*unstructured.Unstructured{regA},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: onlyTeamAReg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ovScopedA.Profiles.Items) != 1 ||
		ovScopedA.Profiles.Items[0].Delivery.Certainty != DeliveryCertaintyExact || ovScopedA.Profiles.Items[0].Partial {
		t.Fatalf("scoped overview for verified registration team-a = %+v, want complete + exact + partial=false", ovScopedA.Profiles.Items)
	}

	// 3. Registration rollup for unread registration team-b marks Partial=true and CoverageStatus=partial.
	cdUnreadable, err := BuildClusterDetail(ClusterDetailInput{
		Context:                    "mgmt",
		Target:                     Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "team-b", Name: "spoke-b"},
		RegistrationState:          RegistrationUnreadable,
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{sumA, sumB},
		ClusterProfilesRead:        allRead,
		ProfilesRead:               allRead,
		SummariesRead:              allRead,
		RolloutSveltosClustersRead: onlyTeamAReg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cdUnreadable.Registration.Partial || cdUnreadable.Registration.Delivery == nil ||
		cdUnreadable.Registration.Delivery.Certainty == DeliveryCertaintyExact ||
		cdUnreadable.Registration.Delivery.Certainty != DeliveryCertaintyLowerBound {
		t.Fatalf("unreadable registration rollup = %+v, want partial + lowerBound", cdUnreadable.Registration)
	}
}
