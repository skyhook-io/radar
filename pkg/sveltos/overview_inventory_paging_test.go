package sveltos

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func runningExampleFixture() (
	clusterProfiles []*unstructured.Unstructured,
	profiles []*unstructured.Unstructured,
	summaries []*unstructured.Unstructured,
	reports []*unstructured.Unstructured,
	sveltosClusters []*unstructured.Unstructured,
) {
	scProd := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "prod-eks",
		map[string]any{"env": "prod"},
		map[string]any{},
		map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.2"},
	)
	scProd.SetUID("sc-prod-1")

	scEdge := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "edge-pull",
		map[string]any{"env": "edge"},
		map[string]any{"pullMode": true},
		map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
	)
	scEdge.SetUID("sc-edge-1")

	scStaging := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "staging-onprem",
		map[string]any{"env": "staging"},
		map[string]any{},
		map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.1"},
	)
	scStaging.SetUID("sc-stg-1")

	sveltosClusters = []*unstructured.Unstructured{scProd, scEdge, scStaging}

	prodRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"}
	edgeRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "edge-pull"}
	stagingRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "staging-onprem"}

	cpGuardrails := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "guardrails-next",
		nil,
		map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "ops", "name": "guardrails"}},
		},
		map[string]any{
			"matchingClusters": []any{prodRef, stagingRef},
		},
	)
	cpGuardrails.SetUID("cp-dry-1")

	sumGuardrailsProd := makeSummary("fleet", "guardrails-next-sveltos-prod-eks", "ClusterProfile", "guardrails-next", "cp-dry-1", "SveltosCluster", "prod-eks", "DryRun",
		[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	)
	_ = unstructured.SetNestedSlice(sumGuardrailsProd.Object, []any{map[string]any{"kind": "ConfigMap", "namespace": "ops", "name": "guardrails"}}, "spec", "clusterProfileSpec", "policyRefs")
	sumGuardrailsStaging := makeSummary("fleet", "guardrails-next-sveltos-staging-onprem", "ClusterProfile", "guardrails-next", "cp-dry-1", "SveltosCluster", "staging-onprem", "DryRun",
		[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	)
	_ = unstructured.SetNestedSlice(sumGuardrailsStaging.Object, []any{map[string]any{"kind": "ConfigMap", "namespace": "ops", "name": "guardrails"}}, "spec", "clusterProfileSpec", "policyRefs")

	repGuardrailsProd := makeTestUnstructured(testConfigAPIVersion, "ClusterReport", "fleet", "guardrails-next-sveltos-prod-eks",
		map[string]any{
			"projectsveltos.io/cluster-profile-name": "guardrails-next",
			"projectsveltos.io/cluster-name":         "prod-eks",
			"projectsveltos.io/cluster-type":         "Sveltos",
		},
		map[string]any{
			"clusterNamespace": "fleet",
			"clusterName":      "prod-eks",
			"clusterType":      "Sveltos",
		},
		map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action": "Conflict",
					"resource": map[string]any{
						"group":     "",
						"kind":      "ServiceAccount",
						"namespace": "ops",
						"name":      "guardrails",
					},
					"message": "ServiceAccount ops/guardrails already owned by ClusterProfile/platform-base",
				},
			},
		},
	)
	repGuardrailsProd.SetOwnerReferences(makeTestOwnerRef("ClusterProfile", "guardrails-next", "cp-dry-1"))

	cpPodinfo := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "podinfo",
		nil,
		map[string]any{
			"syncMode":  "ContinuousWithDriftDetection",
			"maxUpdate": "1",
			"helmCharts": []any{
				map[string]any{"repositoryURL": "https://stefanprodan.github.io/podinfo", "chartName": "podinfo/podinfo", "chartVersion": "6.7.0"},
			},
		},
		map[string]any{
			"matchingClusters": []any{stagingRef, prodRef, edgeRef},
			"updatedClusters":  map[string]any{"clusters": []any{prodRef}},
			"updatingClusters": map[string]any{"clusters": []any{stagingRef}},
		},
	)
	cpPodinfo.SetUID("cp-pod-1")

	sumPodinfoStaging := makeSummary("fleet", "podinfo-sveltos-staging-onprem", "ClusterProfile", "podinfo", "cp-pod-1", "SveltosCluster", "staging-onprem", "ContinuousWithDriftDetection",
		[]any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": "helm upgrade failed: chart error"}},
	)
	sumPodinfoProd := makeSummary("fleet", "podinfo-sveltos-prod-eks", "ClusterProfile", "podinfo", "cp-pod-1", "SveltosCluster", "prod-eks", "ContinuousWithDriftDetection",
		[]any{
			map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-06T11:00:00Z"},
		},
	)
	_ = unstructured.SetNestedField(sumPodinfoProd.Object, "1", "spec", "clusterProfileSpec", "maxUpdate")
	_ = unstructured.SetNestedSlice(sumPodinfoProd.Object, []any{
		map[string]any{"repositoryURL": "https://stefanprodan.github.io/podinfo", "chartName": "podinfo/podinfo", "chartVersion": "6.7.0"},
	}, "spec", "clusterProfileSpec", "helmCharts")

	profExp := makeTestUnstructured(testConfigAPIVersion, "Profile", "fleet", "experimental-flags",
		nil,
		map[string]any{
			"syncMode":   "Continuous",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "flags"}},
		},
		map[string]any{
			"matchingClusters": []any{stagingRef},
		},
	)
	profExp.SetUID("p-pause-1")
	profExp.SetAnnotations(map[string]string{PauseAnnotation: "true"})
	sumExpStaging := makeSummary("fleet", "p--experimental-flags-sveltos-staging-onprem", "Profile", "experimental-flags", "p-pause-1", "SveltosCluster", "staging-onprem", "Continuous",
		[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	)
	_ = unstructured.SetNestedSlice(sumExpStaging.Object, []any{map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "flags"}}, "spec", "clusterProfileSpec", "policyRefs")
	_ = unstructured.SetNestedField(sumExpStaging.Object, true, "status", "reconciliationSuspended")
	_ = unstructured.SetNestedField(sumExpStaging.Object, "Profile is paused", "status", "suspensionReason")
	_ = unstructured.SetNestedSlice(sumExpStaging.Object, []any{
		map[string]any{"featureID": "Resources", "reason": "Profile is paused"},
	}, "status", "pendingFeatures")

	cpCert := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "cert-manager",
		nil,
		map[string]any{
			"syncMode": "Continuous",
			"helmCharts": []any{
				map[string]any{"repositoryURL": "https://charts.jetstack.io", "chartName": "cert-manager/cert-manager", "chartVersion": "1.16.0"},
			},
		},
		map[string]any{
			"matchingClusters": []any{prodRef, stagingRef},
		},
	)
	cpCert.SetUID("cp-cm-1")

	certCharts := []any{
		map[string]any{"repositoryURL": "https://charts.jetstack.io", "chartName": "cert-manager/cert-manager", "chartVersion": "1.16.0"},
	}
	sumCertProd := makeSummary("fleet", "cert-manager-sveltos-prod-eks", "ClusterProfile", "cert-manager", "cp-cm-1", "SveltosCluster", "prod-eks", "Continuous",
		[]any{map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-06T10:00:00Z"}},
	)
	_ = unstructured.SetNestedSlice(sumCertProd.Object, certCharts, "spec", "clusterProfileSpec", "helmCharts")
	sumCertStaging := makeSummary("fleet", "cert-manager-sveltos-staging-onprem", "ClusterProfile", "cert-manager", "cp-cm-1", "SveltosCluster", "staging-onprem", "Continuous",
		[]any{map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-06T10:00:00Z"}},
	)
	_ = unstructured.SetNestedSlice(sumCertStaging.Object, certCharts, "spec", "clusterProfileSpec", "helmCharts")

	clusterProfiles = []*unstructured.Unstructured{cpGuardrails, cpPodinfo, cpCert}
	profiles = []*unstructured.Unstructured{profExp}
	summaries = []*unstructured.Unstructured{
		sumGuardrailsProd, sumGuardrailsStaging,
		sumPodinfoStaging, sumPodinfoProd,
		sumExpStaging,
		sumCertProd, sumCertStaging,
	}
	reports = []*unstructured.Unstructured{repGuardrailsProd}
	return clusterProfiles, profiles, summaries, reports, sveltosClusters
}

func TestRunningExampleScopedOverviewAndProfileContext(t *testing.T) {
	cps, profs, sums, reps, scs := runningExampleFixture()

	unscoped, err := BuildOverview(OverviewInput{
		Context:              "cl_mgmt_us",
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ClusterProfiles:      cps,
		Profiles:             profs,
		Summaries:            sums,
		Reports:              reps,
		SveltosClusters:      scs,
		ClusterProfilesRead:  testCompleteScope(),
		ProfilesRead:         testCompleteScope(),
		SummariesRead:        testCompleteScope(),
	})
	if err != nil {
		t.Fatalf("BuildOverview(unscoped): %v", err)
	}
	if len(unscoped.Profiles.Items) != 4 {
		t.Fatalf("unscoped profiles = %d, want 4", len(unscoped.Profiles.Items))
	}
	if countSveltosAttentionProfiles(unscoped.Profiles.Items) != 2 {
		t.Fatalf("unscoped attentionProfiles = %d, want 2 (podinfo failed + guardrails-next wouldConflict)", countSveltosAttentionProfiles(unscoped.Profiles.Items))
	}

	byName := map[string]ProfileSummary{}
	for _, p := range unscoped.Profiles.Items {
		byName[p.Name] = p
	}
	if byName["podinfo"].Delivery.Bucket != DeliveryBucketFailed || len(byName["podinfo"].Delivery.RolloutHaltedBy) == 0 {
		t.Fatalf("unscoped podinfo delivery = %+v", byName["podinfo"].Delivery)
	}
	if byName["guardrails-next"].Delivery.Bucket != DeliveryBucketWarning || byName["guardrails-next"].Delivery.State != StateWouldConflict {
		t.Fatalf("unscoped guardrails-next delivery = %+v", byName["guardrails-next"].Delivery)
	}
	if byName["experimental-flags"].Delivery.Bucket != DeliveryBucketPaused {
		t.Fatalf("unscoped experimental-flags delivery = %+v", byName["experimental-flags"].Delivery)
	}
	if byName["cert-manager"].Delivery.Bucket != DeliveryBucketDelivered {
		t.Fatalf("unscoped cert-manager delivery = %+v", byName["cert-manager"].Delivery)
	}

	prodKey := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}.Key()
	scoped, err := BuildOverview(OverviewInput{
		Context:         "cl_mgmt_us",
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{prodKey: true},
		ClusterProfiles: cps,
		Profiles:        profs,
		Summaries:       sums,
		Reports:         reps,
		SveltosClusters: scs,
		SummariesRead:   testCompleteScope(),
	})
	if err != nil {
		t.Fatalf("BuildOverview(scoped): %v", err)
	}
	if len(scoped.Profiles.Items) != 3 {
		t.Fatalf("scoped prod-eks profiles = %d, want 3 (experimental-flags excluded)", len(scoped.Profiles.Items))
	}
	if countSveltosAttentionProfiles(scoped.Profiles.Items) != 1 {
		t.Fatalf("scoped attentionProfiles = %d, want 1 (guardrails-next wouldConflict)", countSveltosAttentionProfiles(scoped.Profiles.Items))
	}

	scopedByName := map[string]ProfileSummary{}
	for _, p := range scoped.Profiles.Items {
		scopedByName[p.Name] = p
	}

	gn := scopedByName["guardrails-next"]
	if gn.Delivery.Scope != DeliveryScopeSelectedTargets || gn.Delivery.Bucket != DeliveryBucketWarning ||
		gn.Delivery.State != StateWouldConflict || gn.Delivery.Counts.WouldConflict != 1 {
		t.Fatalf("scoped guardrails-next delivery = %+v", gn.Delivery)
	}
	if gn.ProfileRollout != nil {
		t.Fatalf("scoped guardrails-next should not emit profileContext: %+v", gn)
	}

	pi := scopedByName["podinfo"]
	if pi.Delivery.Scope != DeliveryScopeSelectedTargets || pi.Delivery.Bucket != DeliveryBucketDelivered ||
		pi.Delivery.Counts.Total != 1 || pi.Delivery.Counts.Delivered != 1 {
		t.Fatalf("scoped podinfo delivery = %+v", pi.Delivery)
	}
	if pi.ProfileRollout == nil || len(pi.ProfileRollout.HaltedBy) != 1 || pi.ProfileRollout.HaltedBy[0].Name != "staging-onprem" ||
		pi.ProfileRollout.WaitingTargets != 1 || pi.ProfileRollout.TotalTargets != 3 || pi.ProfileRollout.Partial {
		t.Fatalf("scoped podinfo profileContext = %+v", pi)
	}

	cm := scopedByName["cert-manager"]
	if cm.Delivery.Bucket != DeliveryBucketDelivered || cm.Delivery.Counts.Delivered != 1 || cm.ProfileRollout != nil {
		t.Fatalf("scoped cert-manager = %+v", cm)
	}
}

func TestScopedProfileContextWithholdsHiddenAndUnreadableRegistrations(t *testing.T) {
	prodRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "visible-ns", "name": "prod-eks"}
	secretRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "secret-ns", "name": "secret-spoke"}
	edgeRef := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "visible-ns", "name": "edge-pull"}

	cp := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "podinfo",
		nil,
		map[string]any{"syncMode": "Continuous", "maxUpdate": "1"},
		map[string]any{
			"matchingClusters": []any{secretRef, prodRef, edgeRef},
			"updatedClusters":  map[string]any{"clusters": []any{prodRef}},
			"updatingClusters": map[string]any{"clusters": []any{secretRef}},
		},
	)
	cp.SetUID("cp-rbac-1")

	sumProd := makeSummary("visible-ns", "podinfo-sveltos-prod-eks", "ClusterProfile", "podinfo", "cp-rbac-1", "SveltosCluster", "prod-eks", "Continuous",
		[]any{map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-06T11:00:00Z"}},
	)
	sumSecret := makeSummary("secret-ns", "podinfo-sveltos-secret-spoke", "ClusterProfile", "podinfo", "cp-rbac-1", "SveltosCluster", "secret-spoke", "Continuous",
		[]any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "secret-failure-details"}},
	)
	scProd := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "visible-ns", "prod-eks", nil, nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
	scEdge := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "visible-ns", "edge-pull", nil, nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})

	prodKey := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "visible-ns", Name: "prod-eks"}.Key()
	edgeKey := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "visible-ns", Name: "edge-pull"}.Key()

	// Case 1: caller can only see visible-ns (secret-ns is hidden).
	scoped, err := BuildOverview(OverviewInput{
		Context:                "mgmt",
		IncludeProfiles:        true,
		FilterTargets:          map[TargetKey]bool{prodKey: true, edgeKey: true},
		ClusterProfiles:        []*unstructured.Unstructured{cp},
		Summaries:              []*unstructured.Unstructured{sumProd},
		SveltosClusters:        []*unstructured.Unstructured{scProd, scEdge},
		ClusterProfilesRead:    testCompleteScope(),
		ProfilesRead:           testCompleteScope(),
		SummariesRead:          testNamespaceScope("visible-ns"),
		TargetNamespaceAllowed: func(ns string) bool { return ns == "visible-ns" },
	})
	if err != nil {
		t.Fatalf("BuildOverview(hidden): %v", err)
	}
	if len(scoped.Profiles.Items) != 1 {
		t.Fatalf("scoped profiles = %d, want 1", len(scoped.Profiles.Items))
	}
	wire, _ := json.Marshal(scoped)
	if strings.Contains(string(wire), "secret-ns") || strings.Contains(string(wire), "secret-spoke") {
		t.Fatalf("overview leaked hidden target into response: %s", wire)
	}
	if pc := scoped.Profiles.Items[0]; pc.ProfileRollout != nil {
		t.Fatalf("profileContext = %+v, want nil when wave evidence is incomplete", pc)
	}

	// Case 2: caller can list summaries in both namespaces, but has registration
	// visibility only in visible-ns (denied registrations in secret-ns).
	splitRegs, err := BuildOverview(OverviewInput{
		Context:                    "mgmt",
		IncludeProfiles:            true,
		FilterTargets:              map[TargetKey]bool{prodKey: true, edgeKey: true},
		ClusterProfiles:            []*unstructured.Unstructured{cp},
		Summaries:                  []*unstructured.Unstructured{sumProd, sumSecret},
		SveltosClusters:            []*unstructured.Unstructured{scProd, scEdge},
		ClusterProfilesRead:        testCompleteScope(),
		ProfilesRead:               testCompleteScope(),
		SummariesRead:              testNamespaceScope("visible-ns", "secret-ns"),
		RolloutSveltosClustersRead: testNamespaceScope("visible-ns"),
	})
	if err != nil {
		t.Fatalf("BuildOverview(splitRegs): %v", err)
	}
	wireSplit, _ := json.Marshal(splitRegs)
	if strings.Contains(string(wireSplit), "secret-spoke") {
		t.Fatalf("profileContext leaked registration ref from namespace without registration visibility: %s", wireSplit)
	}
	if pcSplit := splitRegs.Profiles.Items[0]; pcSplit.ProfileRollout == nil || !pcSplit.ProfileRollout.Partial || len(pcSplit.ProfileRollout.HaltedBy) > 0 {
		t.Fatalf("splitRegs profileContext = %+v, want partial rollout without a holder when its registration is unreadable", pcSplit)
	}
}

func TestBuildJoinInventoryPagingResetsCoverageAndByteCap(t *testing.T) {
	cps, profs, sums, _, scs := runningExampleFixture()

	cleanupSum := makeSummary("fleet", "cert-manager-sveltos-edge-pull", "ClusterProfile", "cert-manager", "cp-cm-1", "SveltosCluster", "edge-pull", "Continuous",
		[]any{map[string]any{"featureID": "Resources", "status": "Removing"}},
	)
	cleanupSum.SetDeletionTimestamp(testNowTime())
	removalSum := makeSummary("fleet", "guardrails-next-sveltos-edge-pull", "ClusterProfile", "guardrails-next", "cp-dry-1", "SveltosCluster", "edge-pull", "DryRun",
		[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	)
	sumsAll := append(append([]*unstructured.Unstructured(nil), sums...), cleanupSum, removalSum)

	baseIn := JoinInventoryInput{
		InputDigest:         "in-1",
		ClusterProfiles:     cps,
		Profiles:            profs,
		Summaries:           sumsAll,
		SveltosClusters:     scs,
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
		CAPIClustersRead:    testNamespaceScope(),
	}

	page1, err := buildJoinInventory(baseIn, 3)
	if err != nil {
		t.Fatalf("BuildJoinInventory(page1): %v", err)
	}
	if len(page1.Relations.Items) != 3 || (page1.Relations.NextCursor == "") {
		t.Fatalf("page1 paging = len=%d hasMore=%v next=%q", len(page1.Relations.Items), (page1.Relations.NextCursor != ""), page1.Relations.NextCursor)
	}

	// Cursor from another route is rejected as ErrInvalidCursor.
	wrongRoute := encodePageCursor(pageCursor{
		Route:   cursorRouteOverviewProfiles,
		LastKey: "k1",
	})
	badRouteIn := baseIn
	badRouteIn.Cursor = wrongRoute
	if _, err := buildJoinInventory(badRouteIn, 3); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong route cursor err = %v, want ErrInvalidCursor", err)
	}

	// Drain remaining pages and verify active membership and coverage.
	allRels := append([]JoinRelation(nil), page1.Relations.Items...)
	cursor := page1.Relations.NextCursor
	for cursor != "" {
		nextIn := baseIn
		nextIn.Cursor = cursor
		pg, err := buildJoinInventory(nextIn, 3)
		if err != nil {
			t.Fatalf("BuildJoinInventory(next): %v", err)
		}
		allRels = append(allRels, pg.Relations.Items...)
		cursor = pg.Relations.NextCursor
	}
	if len(allRels) != 8 {
		t.Fatalf("relations = %d, want 8 active relations", len(allRels))
	}
	for _, r := range allRels {
		if r.Verification.Status != JoinVerificationVerified {
			t.Fatalf("expected verified active relation, got %+v", r)
		}
	}

	// Unverified coverage when summary namespace is not readable.
	unverifiedIn := baseIn
	unverifiedIn.SummariesRead = testNamespaceScope("other-ns")
	unverifiedPage, err := BuildJoinInventory(unverifiedIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(unverified): %v", err)
	}
	for _, r := range unverifiedPage.Relations.Items {
		if r.Verification.Status != JoinVerificationUnverified {
			t.Fatalf("expected unverified relation when summariesRead misses namespace, got %+v", r)
		}
	}

	// Changed query inputDigest restarts cleanly from page 0.
	changedInput := baseIn
	changedInput.Cursor = page1.Relations.NextCursor
	changedInput.InputDigest = "in-2"
	restarted, err := buildJoinInventory(changedInput, 3)
	if err != nil {
		t.Fatalf("buildJoinInventory(changedInput, 3): %v", err)
	}
	if len(restarted.Relations.Items) != 3 || !reflect.DeepEqual(restarted.Relations.Items[0], page1.Relations.Items[0]) {
		t.Fatalf("changed inputDigest did not restart from page 0: got %+v", restarted.Relations.Items)
	}

	// Adding a new profile mid-scan continues forward past LastKey without stalling.
	churnIn := baseIn
	churnIn.Cursor = page1.Relations.NextCursor
	extraCP := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "zz-extra", nil,
		map[string]any{"syncMode": "Continuous"},
		map[string]any{"matchingClusters": []any{
			map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"},
		}},
	)
	extraCP.SetUID("cp-extra")
	churnIn.ClusterProfiles = append(append([]*unstructured.Unstructured(nil), cps...), extraCP)
	churnPage, err := buildJoinInventory(churnIn, 3)
	if err != nil {
		t.Fatalf("BuildJoinInventory(churn): %v", err)
	}
	if len(churnPage.Relations.Items) == 0 || reflect.DeepEqual(churnPage.Relations.Items[0], page1.Relations.Items[0]) {
		t.Fatalf("churn continuation did not advance past page1: %+v", churnPage.Relations.Items)
	}

	// Byte budget forces page split even with a large Limit.
	capIn := baseIn
	capIn.ByteBudget = 900
	capped, err := BuildJoinInventory(capIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(byteCap): %v", err)
	}
	if len(capped.Relations.Items) < 1 || len(capped.Relations.Items) >= 10 || (capped.Relations.NextCursor == "") {
		t.Fatalf("byte-capped join-inventory = len=%d hasMore=%v next=%q", len(capped.Relations.Items), (capped.Relations.NextCursor != ""), capped.Relations.NextCursor)
	}
}

func TestJoinAndDetailUseLiveRegistrationWithConcurrentCleanup(t *testing.T) {
	// spec.clusterRefs can carry a hand-written UID. Sveltos ignores it and deploys by name.
	refA := map[string]any{
		"apiVersion": testClusterAPIVersion,
		"kind":       "SveltosCluster",
		"namespace":  "fleet",
		"name":       "spoke-recreated",
		"uid":        "uid-A",
	}
	cp := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "recreate-cp",
		nil,
		map[string]any{"syncMode": "Continuous"},
		map[string]any{"matchingClusters": []any{refA}},
	)
	cp.SetUID("cp-rec-1")

	liveB := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "spoke-recreated",
		nil, nil, map[string]any{"ready": true, "connectionStatus": "Healthy"},
	)
	liveB.SetUID("uid-B")

	// Also attach a deleting ClusterSummary for the same target (re-matched while cleaning up).
	deletingSum := makeSummary("fleet", "recreate-cp-sveltos-spoke-recreated", "ClusterProfile", "recreate-cp", "cp-rec-1", "SveltosCluster", "spoke-recreated", "Continuous",
		[]any{map[string]any{"featureID": "Resources", "status": "Removing"}},
	)
	deletingSum.SetUID("sum-del-1")
	deletingSum.SetDeletionTimestamp(testNowTime())

	inv, err := BuildJoinInventory(JoinInventoryInput{
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		Summaries:           []*unstructured.Unstructured{deletingSum},
		SveltosClusters:     []*unstructured.Unstructured{liveB},
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
	})
	if err != nil {
		t.Fatalf("BuildJoinInventory: %v", err)
	}
	if len(inv.Relations.Items) != 1 {
		t.Fatalf("relations = %+v, want one active relation", inv.Relations.Items)
	}
	for _, rel := range inv.Relations.Items {
		if rel.RegistrationUID != "uid-B" || rel.Verification.Status != JoinVerificationVerified {
			t.Fatalf("relation = %+v, want verified against live uid-B", rel)
		}
	}

	selKey := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-recreated"}.Key()
	det, err := BuildProfileDetail(ProfileDetailInput{
		Context:         "mgmt",
		Profile:         cp,
		Summaries:       []*unstructured.Unstructured{deletingSum},
		SummariesRead:   testCompleteScope(),
		SveltosClusters: []*unstructured.Unstructured{liveB},
		SelectedTarget:  &selKey,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail: %v", err)
	}
	if det.SelectedTarget == nil || det.SelectedTarget.Membership != MembershipActive {
		t.Fatalf("selectedTarget = %+v, want active", det.SelectedTarget)
	}
	if det.SelectedTarget.Ref.UID != "uid-B" {
		t.Fatalf("selectedTarget UID = %q, want live uid-B", det.SelectedTarget.Ref.UID)
	}
	if det.SelectedTarget.Target == nil || det.SelectedTarget.Cleanup == nil {
		t.Fatalf("selectedTarget must retain both active Target and concurrent Cleanup evidence: %+v", det.SelectedTarget)
	}
}

func TestOverviewContiguousRegistrationPrefixAndOversizedRow(t *testing.T) {
	// Mixed-size registrations: large row A followed by small rows B, C.
	// Packing must never skip A to pack B and advance by 1 (which would lose A and repeat B).
	largeA := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "a-large",
		map[string]any{"note": strings.Repeat("x", 900)},
		nil,
		map[string]any{"ready": true, "connectionStatus": "Healthy"},
	)
	smallB := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "b-small",
		nil, nil, map[string]any{"ready": true, "connectionStatus": "Healthy"},
	)
	smallC := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "c-small",
		nil, nil, map[string]any{"ready": true, "connectionStatus": "Healthy"},
	)
	cp := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "p1", nil, map[string]any{"syncMode": "Continuous"}, nil)
	cp.SetUID("cp-1")

	in := OverviewInput{
		Context:              "mgmt",
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ClusterProfiles:      []*unstructured.Unstructured{cp},
		SveltosClusters:      []*unstructured.Unstructured{largeA, smallB, smallC},
		ClusterProfilesRead:  testCompleteScope(),
		ProfilesRead:         testCompleteScope(),
		SummariesRead:        testCompleteScope(),
	}
	oneRowBudget := func(input OverviewInput) int {
		t.Helper()
		input.Limit = 1
		page, err := BuildOverview(input)
		if err != nil {
			t.Fatal(err)
		}
		// Byte-budget truncation sets Partial even though an explicit limit leaves it unset.
		page.Partial = true
		wire, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return len(wire) + 1
	}
	in.ByteBudget = oneRowBudget(in)

	want := []string{"a-large", "b-small", "c-small"}
	var drained []string
	for i := range want {
		ov, err := BuildOverview(in)
		if err != nil {
			t.Fatalf("BuildOverview(cur=%q): %v", in.RegistrationsCursor, err)
		}
		page := ov.Registrations
		if i == 0 && (len(page.Items) != 1 || page.NextCursor == "") {
			t.Fatalf("first page = %+v, want one row and a continuation cursor", page)
		}
		for _, r := range page.Items {
			drained = append(drained, r.Ref.Name)
		}
		in.RegistrationsCursor = page.NextCursor
		if page.NextCursor == "" {
			break
		}
		if len(page.Items) == 0 {
			t.Fatal("non-terminal page returned 0 registrations")
		}
	}
	if !slices.Equal(drained, want) || in.RegistrationsCursor != "" {
		t.Fatalf("drained registrations = %v, cursor = %q, want %v and an empty cursor", drained, in.RegistrationsCursor, want)
	}

	smallOnly := in
	smallOnly.ByteBudget = 0
	smallOnly.SveltosClusters = []*unstructured.Unstructured{smallB, smallC}
	smallOnly.ByteBudget = oneRowBudget(smallOnly)
	if page, err := BuildOverview(smallOnly); err != nil || len(page.Registrations.Items) == 0 || page.Registrations.Items[0].Ref.Name != "b-small" {
		t.Fatalf("later registration alone = %+v (%v), want b-small within the budget", page.Registrations, err)
	}
	in.ByteBudget = smallOnly.ByteBudget
	if _, err := BuildOverview(in); !errors.Is(err, ErrDetailTooLarge) {
		t.Fatalf("oversized first registration err = %v, want ErrDetailTooLarge", err)
	}
}

func TestProfileDetailCursorResetSelectedTargetMembershipsAndContinuation(t *testing.T) {
	mkRef := func(name string) map[string]any {
		return map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": name}
	}
	cp := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "paged-profile",
		nil,
		map[string]any{"syncMode": "DryRun"},
		map[string]any{"matchingClusters": []any{mkRef("spoke-1"), mkRef("spoke-2"), mkRef("spoke-3")}},
	)
	cp.SetUID("uid-1")

	sums := []*unstructured.Unstructured{
		makeSummary("fleet", "paged-profile-sveltos-spoke-1", "ClusterProfile", "paged-profile", "uid-1", "SveltosCluster", "spoke-1", "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}),
		makeSummary("fleet", "paged-profile-sveltos-spoke-2", "ClusterProfile", "paged-profile", "uid-1", "SveltosCluster", "spoke-2", "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}),
		makeSummary("fleet", "paged-profile-sveltos-spoke-3", "ClusterProfile", "paged-profile", "uid-1", "SveltosCluster", "spoke-3", "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}),
		makeSummary("fleet", "paged-profile-sveltos-spoke-removed", "ClusterProfile", "paged-profile", "uid-1", "SveltosCluster", "spoke-removed", "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}),
	}
	cleanupSum := makeSummary("fleet", "paged-profile-sveltos-spoke-cleanup", "ClusterProfile", "paged-profile", "uid-1", "SveltosCluster", "spoke-cleanup", "Continuous",
		[]any{map[string]any{"featureID": "Resources", "status": "Removing"}})
	cleanupSum.SetDeletionTimestamp(testNowTime())
	sums = append(sums, cleanupSum)

	// 1. Cursor paging + pageReset on profile UID replacement
	p1, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cp,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(p1): %v", err)
	}
	if len(p1.Targets.Items) != 2 || (p1.Targets.NextCursor == "") || p1.Targets.Reset {
		t.Fatalf("p1 targets = %+v", p1.Targets)
	}

	p2, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cp,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
		Cursor:        p1.Targets.NextCursor,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(p2): %v", err)
	}
	if len(p2.Targets.Items) != 1 || (p2.Targets.NextCursor != "") || p2.Targets.Reset {
		t.Fatalf("p2 targets = %+v", p2.Targets)
	}

	cpReplaced := cp.DeepCopy()
	cpReplaced.SetUID("uid-2")
	pReset, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cpReplaced,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
		Cursor:        p1.Targets.NextCursor,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(pReset): %v", err)
	}
	if !pReset.Targets.Reset || len(pReset.Targets.Items) != 2 {
		t.Fatalf("pReset targets = %+v, want pageReset=true len=2", pReset.Targets)
	}

	// 2. Selected memberships and hidden namespaces indistinguishable from unknown keys.
	cases := []struct {
		name           string
		target         TargetKey
		summariesRead  ScopeRead
		targetAllowed  func(string) bool
		wantMembership TargetMembership
	}{
		{
			name:           "active",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-3"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipActive,
		},
		{
			name:           "cleanup",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-cleanup"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipCleanup,
		},
		{
			name:           "not_targeted",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "never-matched"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipNotTargeted,
		},
		{
			name:           "unverified_visible_ns",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "visible-unread", Name: "c-unread"}.Key(),
			summariesRead:  testNamespaceScope("fleet"),
			targetAllowed:  func(ns string) bool { return ns == "fleet" || ns == "visible-unread" },
			wantMembership: MembershipUnverified,
		},
		{
			name:           "hidden_ns_unverified_regardless_of_existence",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-1"}.Key(),
			summariesRead:  testNamespaceScope("other"),
			targetAllowed:  func(ns string) bool { return ns == "other" },
			wantMembership: MembershipUnverified,
		},
		{
			name:           "hidden_ns_absent_key_same_unverified_result",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "never-existed"}.Key(),
			summariesRead:  testNamespaceScope("other"),
			targetAllowed:  func(ns string) bool { return ns == "other" },
			wantMembership: MembershipUnverified,
		},
	}
	for _, tc := range cases {
		t.Run("selectedTarget_"+tc.name, func(t *testing.T) {
			tk := tc.target
			det, err := BuildProfileDetail(ProfileDetailInput{
				Context:                "mgmt",
				Profile:                cp,
				Summaries:              sums,
				SummariesRead:          tc.summariesRead,
				TargetNamespaceAllowed: tc.targetAllowed,
				Limit:                  1,
				SelectedTarget:         &tk,
			})
			if err != nil {
				t.Fatalf("BuildProfileDetail(%s): %v", tc.name, err)
			}
			if det.SelectedTarget == nil || det.SelectedTarget.Membership != tc.wantMembership {
				t.Fatalf("selectedTarget = %+v, want membership %q", det.SelectedTarget, tc.wantMembership)
			}
			if tc.wantMembership == MembershipActive && det.SelectedTarget.Target == nil {
				t.Fatal("active selectedTarget missing Target payload")
			}
			if tc.wantMembership == MembershipCleanup && det.SelectedTarget.Cleanup == nil {
				t.Fatal("cleanup selectedTarget missing Cleanup payload")
			}
			if tc.wantMembership == MembershipNotTargeted && det.SelectedTarget.Target != nil {
				t.Fatalf("not-targeted selection has a Target payload: %+v", det.SelectedTarget.Target)
			}
		})
	}

	// 3. Both inline lists are capped and the pinned preview can be beyond the cap.
	cpMany := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "many-preview-cleanup", nil, map[string]any{"syncMode": "DryRun"}, nil)
	cpMany.SetUID("uid-many")
	manySums := make([]*unstructured.Unstructured, 0, 1002)
	for i := range 501 {
		s := makeSummary("fleet", fmt.Sprintf("many-cleanup-sveltos-c-%03d", i), "ClusterProfile", "many-preview-cleanup", "uid-many", "SveltosCluster", fmt.Sprintf("c-%03d", i), "Continuous",
			[]any{map[string]any{"featureID": "Resources", "status": "Removing"}})
		s.SetUID(types.UID(fmt.Sprintf("sum-c-%03d", i)))
		s.SetDeletionTimestamp(testNowTime())
		manySums = append(manySums, s)
	}
	for i := range 501 {
		s := makeSummary("fleet", fmt.Sprintf("many-preview-sveltos-r-%03d", i), "ClusterProfile", "many-preview-cleanup", "uid-many", "SveltosCluster", fmt.Sprintf("r-%03d", i), "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}})
		s.SetUID(types.UID(fmt.Sprintf("sum-r-%03d", i)))
		manySums = append(manySums, s)
	}

	pinned := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "r-500"}.Key()
	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "mgmt",
		Profile:        cpMany,
		Summaries:      manySums,
		SummariesRead:  testCompleteScope(),
		SelectedTarget: &pinned,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail: %v", err)
	}
	if len(detail.Cleanup.Items) != 500 || detail.Cleanup.Total != 501 || !detail.Cleanup.Truncated() {
		t.Fatalf("cleanup = len %d, total %d", len(detail.Cleanup.Items), detail.Cleanup.Total)
	}
	if len(detail.RemovalPreviews.Items) != 500 || detail.RemovalPreviews.Total != 501 || !detail.RemovalPreviews.Truncated() {
		t.Fatalf("removal previews = len %d, total %d", len(detail.RemovalPreviews.Items), detail.RemovalPreviews.Total)
	}
	if slices.ContainsFunc(detail.RemovalPreviews.Items, func(row TargetDetail) bool { return row.Ref.Key() == pinned }) {
		t.Fatalf("pinned fixture target must be outside the inline cap")
	}
	if detail.SelectedTarget == nil || detail.SelectedTarget.Membership != MembershipRemovalPreview ||
		detail.SelectedTarget.RemovalPreview == nil || detail.SelectedTarget.RemovalPreview.Ref.Key() != pinned {
		t.Fatalf("missing selected removal preview: %+v", detail.SelectedTarget)
	}
}

func TestBuildJoinInventorySessionGenAndCompletenessDigest(t *testing.T) {
	scA := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "alpha", nil, nil, map[string]any{"ready": true})
	scA.SetUID("uid-sc-a")
	scB := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "beta", nil, nil, map[string]any{"ready": true})
	scB.SetUID("uid-sc-b")
	scC := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "gamma", nil, nil, map[string]any{"ready": true})
	scC.SetUID("uid-sc-c")
	cp := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "platform", nil, map[string]any{"syncMode": "Continuous"}, map[string]any{
		"matchingClusters": []any{
			map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "beta"},
			map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "gamma"},
		},
	})
	cp.SetUID("uid-cp-1")

	baseIn := JoinInventoryInput{
		SessionGen:          "adm-42",
		InputDigest:         "dig-1",
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		SveltosClusters:     []*unstructured.Unstructured{scA, scB, scC},
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
	}
	p1, err := buildJoinInventory(baseIn, 1)
	if err != nil {
		t.Fatalf("p1: %v", err)
	}
	if p1.SessionGen != "adm-42" || p1.InventoryDigest == "" || (p1.Relations.NextCursor == "") {
		t.Fatalf("p1 = %+v, want sessionGen=adm-42, non-empty inventoryDigest, hasMore=true", p1)
	}
	// Stable page 2 keeps the same InventoryDigest.
	p2In := baseIn
	p2In.Cursor = p1.Relations.NextCursor
	p2, err := buildJoinInventory(p2In, 1)
	if err != nil {
		t.Fatalf("p2: %v", err)
	}
	if p2.InventoryDigest != p1.InventoryDigest || (p2.Relations.NextCursor != "") {
		t.Fatalf("p2 digest=%q want %q (hasMore=%v)", p2.InventoryDigest, p1.InventoryDigest, (p2.Relations.NextCursor != ""))
	}

	// Inserting an earlier relation ("alpha" < "beta") before the seek key changes InventoryDigest so Hub detects an incomplete drain.
	cpWithAlpha := cp.DeepCopy()
	_ = unstructured.SetNestedSlice(cpWithAlpha.Object, []any{
		map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "alpha"},
		map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "beta"},
		map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "gamma"},
	}, "status", "matchingClusters")
	p2ChurnIn := p2In
	p2ChurnIn.ClusterProfiles = []*unstructured.Unstructured{cpWithAlpha}
	p2Churn, err := buildJoinInventory(p2ChurnIn, 1)
	if err != nil {
		t.Fatalf("p2Churn: %v", err)
	}
	if p2Churn.InventoryDigest == p1.InventoryDigest {
		t.Fatalf("expected InventoryDigest to change when relation inserted before seek key: %q", p2Churn.InventoryDigest)
	}
}

func TestJoinInventoryHealth(t *testing.T) {
	ref := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"}
	for _, tt := range []struct {
		name, mode, featureStatus string
		conflict, wantApplies     bool
		wantReleases              int
	}{
		{"delivered", "Continuous", "Provisioned", false, true, 3},
		{"dry-run", "DryRun", "Provisioned", false, false, 0},
		{"upgrade in progress keeps the running workloads", "Continuous", "Provisioning", false, true, 3},
		{"failed upgrade keeps the running workloads", "Continuous", "Failed", false, true, 3},
		{"conflicting release belongs to another profile", "Continuous", "Provisioned", true, true, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			profile := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "health-canary", nil,
				map[string]any{"syncMode": tt.mode}, map[string]any{"matchingClusters": []any{ref}})
			profile.SetUID("profile")
			reg := makeTestUnstructured(testClusterAPIVersion, "SveltosCluster", "fleet", "spoke-b", nil, nil, nil)
			reg.SetUID("spoke")
			releases := []any{
				map[string]any{"releaseNamespace": "health-canary", "releaseName": "web", "status": "Managing", "chartVersion": "1.2.3"},
				map[string]any{"releaseNamespace": "health-canary", "releaseName": "from-flux-source", "status": "Managing", "valuesHash": "AAECAw==", "failureMessage": "upgrade failed"},
			}
			releases = append(releases,
				map[string]any{"releaseNamespace": "health-canary", "releaseName": "initial-install-failed", "status": "Managing", "failureMessage": "install failed"},
				map[string]any{"releaseNamespace": "health-canary", "releaseName": "pull-staged", "status": "Managing", "valuesHash": "AAECAw==", "stagedContentHash": "AAECAw=="},
				map[string]any{"releaseNamespace": "health-canary", "releaseName": "pull-confirmed", "status": "Managing", "appliedContentHash": "AAECAw==", "stagedContentHash": "BAUGBw=="},
			)
			if tt.conflict {
				releases = append(releases, map[string]any{
					"releaseNamespace": "health-canary", "releaseName": "rival", "status": "Conflict", "chartVersion": "9.9.9",
				})
			}
			summary := makeTestUnstructured(testConfigAPIVersion, "ClusterSummary", "fleet", "health-canary-sveltos-spoke-b", nil,
				map[string]any{
					"clusterNamespace": "fleet", "clusterName": "spoke-b", "clusterType": "Sveltos",
					"clusterProfileSpec": map[string]any{"syncMode": "Continuous", "helmCharts": []any{
						map[string]any{"releaseNamespace": "health-canary", "releaseName": "desired-only"},
					}},
				}, map[string]any{
					"featureSummaries":     []any{map[string]any{"featureID": "Helm", "status": tt.featureStatus}},
					"helmReleaseSummaries": releases,
				})
			summary.SetOwnerReferences(makeTestOwnerRef("ClusterProfile", "health-canary", "profile"))
			result, err := BuildJoinInventory(JoinInventoryInput{
				ClusterProfiles: []*unstructured.Unstructured{profile}, Summaries: []*unstructured.Unstructured{summary},
				SveltosClusters: []*unstructured.Unstructured{reg}, SummariesRead: testCompleteScope(), SveltosClustersRead: testCompleteScope(),
			})
			if err != nil || len(result.Relations.Items) != 1 {
				t.Fatalf("join inventory: %+v, %v", result, err)
			}
			got := result.Relations.Items[0]
			if got.HealthApplies != tt.wantApplies || len(got.HelmReleases) != tt.wantReleases ||
				tt.wantReleases > 0 && !reflect.DeepEqual(got.HelmReleases, []HelmTarget{{ReleaseNamespace: "health-canary", ReleaseName: "from-flux-source"}, {ReleaseNamespace: "health-canary", ReleaseName: "pull-confirmed"}, {ReleaseNamespace: "health-canary", ReleaseName: "web"}}) {
				t.Fatalf("unexpected relation: %+v", got)
			}
		})
	}
}

func TestJoinRelationProfileIdentityAndDeploymentScopes(t *testing.T) {
	for _, tc := range []struct {
		name, profileField, summaryField, deploymentType string
		wantLocal, wantRemote                            bool
	}{
		{name: "local policy in profile", profileField: "policyRefs", deploymentType: "Local", wantLocal: true},
		{name: "local kustomization in summary", summaryField: "kustomizationRefs", deploymentType: "Local", wantLocal: true},
		{name: "remote by default", profileField: "kustomizationRefs", wantRemote: true},
		{name: "remote in summary", summaryField: "policyRefs", deploymentType: "Remote", wantRemote: true},
		{name: "Helm chart", profileField: "helmCharts", wantRemote: true},
		{name: "recorded releases", wantRemote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke"}
			profile := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "platform", nil,
				map[string]any{"syncMode": "Continuous"},
				map[string]any{"matchingClusters": []any{target}},
			)
			profile.SetUID("profile-uid")
			summary := makeSummary("fleet", "platform-sveltos-spoke", "ClusterProfile", "platform", "profile-uid", "SveltosCluster", "spoke", "Continuous", nil)
			ref := []any{map[string]any{"name": "add-ons"}}
			if tc.deploymentType != "" {
				ref[0].(map[string]any)["deploymentType"] = tc.deploymentType
			}
			if tc.name == "recorded releases" {
				if err := unstructured.SetNestedSlice(summary.Object, []any{map[string]any{"releaseName": "add-ons"}}, "status", "helmReleaseSummaries"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.profileField != "" {
				if err := unstructured.SetNestedSlice(profile.Object, ref, "spec", tc.profileField); err != nil {
					t.Fatal(err)
				}
			}
			if tc.summaryField != "" {
				if err := unstructured.SetNestedSlice(summary.Object, ref, "spec", "clusterProfileSpec", tc.summaryField); err != nil {
					t.Fatal(err)
				}
			}
			inventory, err := BuildJoinInventory(JoinInventoryInput{
				ClusterProfiles: []*unstructured.Unstructured{profile}, Summaries: []*unstructured.Unstructured{summary},
				SummariesRead: testCompleteScope(),
			})
			if err != nil || len(inventory.Relations.Items) != 1 {
				t.Fatalf("join inventory = %+v, %v", inventory, err)
			}
			relation := inventory.Relations.Items[0]
			wire, err := json.Marshal(relation)
			if err != nil || relation.ProfileRef.UID != "profile-uid" || relation.DeploysLocally != tc.wantLocal || relation.DeploysRemotely != tc.wantRemote ||
				!strings.Contains(string(wire), `"uid":"profile-uid"`) || strings.Contains(string(wire), `"profileUid"`) ||
				!strings.Contains(string(wire), fmt.Sprintf(`"deploysLocally":%t`, tc.wantLocal)) ||
				!strings.Contains(string(wire), fmt.Sprintf(`"deploysRemotely":%t`, tc.wantRemote)) {
				t.Fatalf("join relation = %s, err = %v", wire, err)
			}
		})
	}
}

func TestJoinInventoryDigestIncludesDeploymentScopes(t *testing.T) {
	rel := JoinRelation{TargetKey: "sveltos/fleet/spoke", ProfileRef: Ref{Kind: "ClusterProfile", Name: "platform", UID: "profile-uid"}}
	baseline := computeJoinInventoryDigest([]JoinRelation{rel}, nil)
	for _, changed := range []JoinRelation{
		{TargetKey: rel.TargetKey, ProfileRef: rel.ProfileRef, DeploysLocally: true},
		{TargetKey: rel.TargetKey, ProfileRef: rel.ProfileRef, DeploysRemotely: true},
	} {
		if computeJoinInventoryDigest([]JoinRelation{changed}, nil) == baseline || joinRelationSeekKey(changed) != joinRelationSeekKey(rel) {
			t.Fatalf("placement change must change the digest and keep the seek key: %+v", changed)
		}
	}
}

func TestJoinInventoryHealthNeedsAClusterSummaryWhenSummariesAreReadable(t *testing.T) {
	ref := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "waiting", "uid": "profile"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status":   map[string]any{"matchingClusters": []any{ref}},
	}}
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "spoke-a", "uid": "reg"},
	}}
	for name, tt := range map[string]struct {
		summaries ScopeRead
		want      bool
	}{
		"readable summaries prove nothing was deployed": {testCompleteScope(), false},
		"unreadable summaries leave it open":            {ScopeRead{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := BuildJoinInventory(JoinInventoryInput{
				ClusterProfiles: []*unstructured.Unstructured{profile}, SveltosClusters: []*unstructured.Unstructured{reg},
				SummariesRead: tt.summaries, SveltosClustersRead: testCompleteScope(),
			})
			if err != nil || len(result.Relations.Items) != 1 {
				t.Fatalf("join inventory: %+v, %v", result, err)
			}
			if got := result.Relations.Items[0]; got.HealthApplies != tt.want || got.DeploysRemotely != tt.want {
				t.Fatalf("healthApplies/deploysRemotely = %v/%v, want both %v", got.HealthApplies, got.DeploysRemotely, tt.want)
			}
		})
	}
}
