package sveltos

import (
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

const (
	testConfigAPIVersion  = ConfigGroup + "/v1beta1"
	testClusterAPIVersion = ClusterGroup + "/v1beta1"
)

func makeTestUnstructured(apiVersion, kind, ns, name string, labels, spec, status map[string]any) *unstructured.Unstructured {
	meta := map[string]any{"name": name}
	if ns != "" {
		meta["namespace"] = ns
	}
	if len(labels) > 0 {
		meta["labels"] = labels
	}
	obj := map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   meta,
	}
	if spec != nil {
		obj["spec"] = spec
	}
	if status != nil {
		obj["status"] = status
	}
	return &unstructured.Unstructured{Object: obj}
}

func makeTestOwnerRef(kind, name, uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: testConfigAPIVersion,
		Kind:       kind,
		Name:       name,
		UID:        types.UID(uid),
	}}
}

func testNowTime() *metav1.Time {
	t := metav1.Now()
	return &t
}

func testCompleteScope() ScopeRead {
	return ScopeRead{
		Complete:        true,
		ClusterComplete: true,
		Covers:          func(string) bool { return true },
	}
}

func testNamespaceScope(allowed ...string) ScopeRead {
	set := make(map[string]bool, len(allowed))
	for _, ns := range allowed {
		set[ns] = true
	}
	return ScopeRead{
		Covers: func(ns string) bool { return set[ns] },
	}
}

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

	// 1. ClusterProfile/guardrails-next (DryRun, would-conflict on prod-eks, clean on staging-onprem)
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

	// 2. ClusterProfile/podinfo (ContinuousWithDriftDetection, maxUpdate: "1")
	// failing on staging-onprem (halting rollout), waiting on edge-pull, delivered on prod-eks.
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
		[]any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "helm upgrade failed: chart error"}},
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

	// 3. Profile/fleet/experimental-flags (paused with pending feature, targets staging-onprem)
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

	// 4. ClusterProfile/cert-manager (Continuous, 2/2 delivered on prod-eks and staging-onprem)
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

func makeSummary(ns, name, ownerKind, ownerName, ownerUID, clusterKind, clusterName, syncMode string, featureSummaries []any) *unstructured.Unstructured {
	clusterType := "Sveltos"
	if clusterKind == "Cluster" {
		clusterType = "Capi"
	}
	obj := makeTestUnstructured(testConfigAPIVersion, "ClusterSummary", ns, name,
		nil,
		map[string]any{
			"clusterNamespace": ns,
			"clusterName":      clusterName,
			"clusterType":      clusterType,
			"clusterProfileSpec": map[string]any{
				"syncMode": syncMode,
			},
		},
		map[string]any{
			"featureSummaries": featureSummaries,
		},
	)
	obj.SetOwnerReferences(makeTestOwnerRef(ownerKind, ownerName, ownerUID))
	return obj
}

func TestRunningExampleScopedOverviewAndProfileContext(t *testing.T) {
	cps, profs, sums, reps, scs := runningExampleFixture()

	// Unscoped overview
	unscoped, err := BuildOverview(OverviewInput{
		Context:              "cl_mgmt_us",
		Installed:            true,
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
	if len(unscoped.Profiles) != 4 {
		t.Fatalf("unscoped profiles = %d, want 4", len(unscoped.Profiles))
	}
	if unscoped.Counts.AttentionProfiles != 2 {
		t.Fatalf("unscoped attentionProfiles = %d, want 2 (podinfo failed + guardrails-next wouldConflict)", unscoped.Counts.AttentionProfiles)
	}

	byName := map[string]ProfileOverview{}
	for _, p := range unscoped.Profiles {
		byName[p.Name] = p
	}
	if byName["podinfo"].Delivery.Bucket != DeliveryBucketFailed || !byName["podinfo"].Delivery.RolloutHalted {
		t.Fatalf("unscoped podinfo delivery = %+v", byName["podinfo"].Delivery)
	}
	if byName["guardrails-next"].Delivery.Bucket != DeliveryBucketWarning || byName["guardrails-next"].Delivery.State != StateWouldConflict {
		t.Fatalf("unscoped guardrails-next delivery = %+v", byName["guardrails-next"].Delivery)
	}
	if byName["experimental-flags"].Delivery.Bucket != DeliveryBucketPaused ||
		len(byName["experimental-flags"].Delivery.Warnings) == 0 ||
		byName["experimental-flags"].Delivery.Warnings[0] != WarningPausedWithPending {
		t.Fatalf("unscoped experimental-flags delivery = %+v", byName["experimental-flags"].Delivery)
	}
	if byName["cert-manager"].Delivery.Bucket != DeliveryBucketDelivered || byName["cert-manager"].Delivery.Counts.HealthEligible != 2 {
		t.Fatalf("unscoped cert-manager delivery = %+v", byName["cert-manager"].Delivery)
	}

	// Scoped overview for prod-eks
	prodKey := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}.Key()
	scoped, err := BuildOverview(OverviewInput{
		Context:             "cl_mgmt_us",
		Installed:           true,
		IncludeProfiles:     true,
		FilterTargets:       map[TargetKey]bool{prodKey: true},
		ClusterProfiles:     cps,
		Profiles:            profs,
		Summaries:           sums,
		Reports:             reps,
		SveltosClusters:     scs,
		ClusterProfilesRead: testCompleteScope(),
		ProfilesRead:        testCompleteScope(),
		SummariesRead:       testCompleteScope(),
	})
	if err != nil {
		t.Fatalf("BuildOverview(scoped): %v", err)
	}
	if len(scoped.Profiles) != 3 {
		t.Fatalf("scoped prod-eks profiles = %d, want 3 (experimental-flags excluded)", len(scoped.Profiles))
	}
	if scoped.Counts.AttentionProfiles != 1 {
		t.Fatalf("scoped attentionProfiles = %d, want 1 (guardrails-next wouldConflict)", scoped.Counts.AttentionProfiles)
	}

	scopedByName := map[string]ProfileOverview{}
	for _, p := range scoped.Profiles {
		scopedByName[p.Name] = p
	}

	gn := scopedByName["guardrails-next"]
	if gn.Delivery.Scope != DeliveryScopeSelectedTargets || gn.Delivery.Bucket != DeliveryBucketWarning ||
		gn.Delivery.State != StateWouldConflict || gn.Delivery.Counts.WouldConflict != 1 || gn.Delivery.Counts.HealthEligible != 0 {
		t.Fatalf("scoped guardrails-next delivery = %+v", gn.Delivery)
	}
	if gn.ProfileContext != nil {
		t.Fatalf("scoped guardrails-next should not emit profileContext: %+v", gn.ProfileContext)
	}

	pi := scopedByName["podinfo"]
	if pi.Delivery.Scope != DeliveryScopeSelectedTargets || pi.Delivery.Bucket != DeliveryBucketDelivered ||
		pi.Delivery.Counts.Total != 1 || pi.Delivery.Counts.Delivered != 1 || pi.Delivery.Counts.HealthEligible != 1 {
		t.Fatalf("scoped podinfo delivery = %+v", pi.Delivery)
	}
	if pi.ProfileContext == nil || !pi.ProfileContext.RolloutHalted ||
		len(pi.ProfileContext.RolloutHaltedBy) != 1 || pi.ProfileContext.RolloutHaltedBy[0].Name != "staging-onprem" ||
		pi.ProfileContext.WaitingTargets != 1 || pi.ProfileContext.TotalTargets != 3 || pi.ProfileContext.Partial {
		t.Fatalf("scoped podinfo profileContext = %+v", pi.ProfileContext)
	}

	cm := scopedByName["cert-manager"]
	if cm.Delivery.Bucket != DeliveryBucketDelivered || cm.Delivery.Counts.Delivered != 1 || cm.ProfileContext != nil {
		t.Fatalf("scoped cert-manager = %+v", cm)
	}
}

func TestScopedProfileContextRBACDoesNotLeakHiddenNamespaces(t *testing.T) {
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

	prodKey := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "visible-ns", Name: "prod-eks"}.Key()
	edgeKey := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "visible-ns", Name: "edge-pull"}.Key()

	scoped, err := BuildOverview(OverviewInput{
		Context:             "mgmt",
		Installed:           true,
		IncludeProfiles:     true,
		FilterTargets:       map[TargetKey]bool{prodKey: true, edgeKey: true},
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		Summaries:           []*unstructured.Unstructured{sumProd, sumSecret},
		ClusterProfilesRead: testCompleteScope(),
		ProfilesRead:        testCompleteScope(),
		SummariesRead:       testNamespaceScope("visible-ns"),
	})
	if err != nil {
		t.Fatalf("BuildOverview(rbac): %v", err)
	}
	if len(scoped.Profiles) != 1 {
		t.Fatalf("scoped profiles = %d, want 1", len(scoped.Profiles))
	}
	pc := scoped.Profiles[0].ProfileContext
	if pc == nil {
		t.Fatal("expected profileContext when waiting target is affected by hidden namespace")
	}
	if !pc.Partial {
		t.Fatalf("profileContext.Partial = false, want true when hidden namespace exists: %+v", pc)
	}
	for _, ref := range pc.RolloutHaltedBy {
		if ref.Namespace == "secret-ns" || ref.Name == "secret-spoke" {
			t.Fatalf("profileContext leaked hidden namespace ref: %+v", ref)
		}
	}
	if pc.TotalTargets != 2 {
		t.Fatalf("profileContext.TotalTargets = %d, want 2 (only visible-ns targets counted)", pc.TotalTargets)
	}
}

func TestBuildJoinInventoryPagingResetsCoverageAndByteCap(t *testing.T) {
	cps, profs, sums, _, scs := runningExampleFixture()

	// Add an unmatched cleanup ClusterSummary on prod-eks and an unmatched DryRun removal preview on edge-pull.
	cleanupSum := makeSummary("fleet", "cert-manager-sveltos-edge-pull", "ClusterProfile", "cert-manager", "cp-cm-1", "SveltosCluster", "edge-pull", "Continuous",
		[]any{map[string]any{"featureID": "Resources", "status": "Removing"}},
	)
	cleanupSum.SetDeletionTimestamp(testNowTime())
	removalSum := makeSummary("fleet", "guardrails-next-sveltos-edge-pull", "ClusterProfile", "guardrails-next", "cp-dry-1", "SveltosCluster", "edge-pull", "DryRun",
		[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	)
	sumsAll := append(append([]*unstructured.Unstructured(nil), sums...), cleanupSum, removalSum)

	key := []byte("test-cursor-hmac-key")
	baseIn := JoinInventoryInput{
		Context:             "cl_mgmt_us",
		SessionGen:          "g42",
		AuthDigest:          "auth-a",
		AuthExpiresAt:       "2026-12-09T03:00:00Z",
		CursorKey:           key,
		ClusterProfiles:     cps,
		Profiles:            profs,
		Summaries:           sumsAll,
		SveltosClusters:     scs,
		ClusterProfilesRead: testCompleteScope(),
		ProfilesRead:        testCompleteScope(),
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
		CAPIClustersRead:    testNamespaceScope(), // unreadable => unverified for CAPI targets
		MembershipKinds:     []JoinMembership{JoinMembershipActive, JoinMembershipCleanup, JoinMembershipRemovalPreview},
		Limit:               3,
	}

	page1, err := BuildJoinInventory(baseIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(page1): %v", err)
	}
	if page1.StreamReset {
		t.Fatalf("page1 should not reset: %+v", page1)
	}
	if len(page1.Relations) != 3 || !page1.HasMore || page1.NextCursor == "" || page1.OrderRevision == "" {
		t.Fatalf("page1 paging = len=%d hasMore=%v next=%q rev=%q", len(page1.Relations), page1.HasMore, page1.NextCursor, page1.OrderRevision)
	}

	// Drain remaining pages and verify all memberships (active, cleanup, removal_preview) + verified coverage.
	allRels := append([]JoinRelation(nil), page1.Relations...)
	cursor := page1.NextCursor
	for cursor != "" {
		nextIn := baseIn
		nextIn.Cursor = cursor
		pg, err := BuildJoinInventory(nextIn)
		if err != nil {
			t.Fatalf("BuildJoinInventory(next): %v", err)
		}
		if pg.StreamReset {
			t.Fatalf("unexpected streamReset while draining stable snapshot: %+v", pg)
		}
		allRels = append(allRels, pg.Relations...)
		cursor = pg.NextCursor
	}
	var seenActive, seenCleanup, seenRemoval int
	for _, r := range allRels {
		if r.Coverage.Status != JoinCoverageVerified {
			t.Fatalf("expected verified coverage for readable fleet namespace, got %+v", r)
		}
		switch r.Membership {
		case JoinMembershipActive:
			seenActive++
		case JoinMembershipCleanup:
			seenCleanup++
		case JoinMembershipRemovalPreview:
			seenRemoval++
		}
	}
	if seenActive != 8 || seenCleanup != 1 || seenRemoval != 1 {
		t.Fatalf("memberships = active:%d cleanup:%d removal_preview:%d, want 8/1/1", seenActive, seenCleanup, seenRemoval)
	}

	// Unverified coverage when summary namespace is not readable.
	unverifiedIn := baseIn
	unverifiedIn.SummariesRead = testNamespaceScope("other-ns")
	unverifiedIn.Limit = 20
	unverifiedPage, err := BuildJoinInventory(unverifiedIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(unverified): %v", err)
	}
	for _, r := range unverifiedPage.Relations {
		if r.Coverage.Status != JoinCoverageUnverified {
			t.Fatalf("expected unverified relation when summariesRead misses namespace, got %+v", r)
		}
	}

	// Reset on SessionGen change -> connection_changed
	connResetIn := baseIn
	connResetIn.Cursor = page1.NextCursor
	connResetIn.SessionGen = "g43"
	connReset, err := BuildJoinInventory(connResetIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(connReset): %v", err)
	}
	if !connReset.StreamReset || connReset.ResetReason != JoinResetConnectionChanged {
		t.Fatalf("connection change reset = %+v", connReset)
	}

	// Reset on AuthDigest change -> auth_changed
	authResetIn := baseIn
	authResetIn.Cursor = page1.NextCursor
	authResetIn.AuthDigest = "auth-b"
	authReset, err := BuildJoinInventory(authResetIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(authReset): %v", err)
	}
	if !authReset.StreamReset || authReset.ResetReason != JoinResetAuthChanged {
		t.Fatalf("auth change reset = %+v", authReset)
	}

	// Reset on OrderRevision change (new target matched) -> revision_changed
	revResetIn := baseIn
	revResetIn.Cursor = page1.NextCursor
	extraCP := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "zz-extra", nil,
		map[string]any{"syncMode": "Continuous"},
		map[string]any{"matchingClusters": []any{
			map[string]any{"apiVersion": testClusterAPIVersion, "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"},
		}},
	)
	extraCP.SetUID("cp-extra")
	revResetIn.ClusterProfiles = append(append([]*unstructured.Unstructured(nil), cps...), extraCP)
	revReset, err := BuildJoinInventory(revResetIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(revReset): %v", err)
	}
	if !revReset.StreamReset || revReset.ResetReason != JoinResetRevisionChanged {
		t.Fatalf("revision change reset = %+v", revReset)
	}

	// Byte budget forces page split even with a large Limit.
	capIn := baseIn
	capIn.Limit = 100
	capIn.ByteBudget = 900
	capped, err := BuildJoinInventory(capIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(byteCap): %v", err)
	}
	if len(capped.Relations) < 1 || len(capped.Relations) >= 10 || !capped.HasMore || capped.NextCursor == "" {
		t.Fatalf("byte-capped join-inventory = len=%d hasMore=%v next=%q", len(capped.Relations), capped.HasMore, capped.NextCursor)
	}
}

func TestProfileDetailCursorResetSelectedTargetMembershipsAndInlineCaps(t *testing.T) {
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

	key := []byte("profile-cursor-key")

	// 1. Cursor paging + pageReset on authDigest change
	p1, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cp,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
		AuthDigest:    "auth-1",
		CursorKey:     key,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(p1): %v", err)
	}
	if len(p1.Targets.Items) != 2 || !p1.Targets.HasMore || p1.Targets.NextCursor == "" || p1.Targets.PageReset {
		t.Fatalf("p1 targets = %+v", p1.Targets)
	}

	p2, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cp,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
		Cursor:        p1.Targets.NextCursor,
		AuthDigest:    "auth-1",
		CursorKey:     key,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(p2): %v", err)
	}
	if len(p2.Targets.Items) != 1 || p2.Targets.HasMore || p2.Targets.PageReset {
		t.Fatalf("p2 targets = %+v", p2.Targets)
	}

	pReset, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cp,
		Summaries:     sums,
		SummariesRead: testCompleteScope(),
		Limit:         2,
		Cursor:        p1.Targets.NextCursor,
		AuthDigest:    "auth-2",
		CursorKey:     key,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(pReset): %v", err)
	}
	if !pReset.Targets.PageReset || len(pReset.Targets.Items) != 2 {
		t.Fatalf("pReset targets = %+v, want pageReset=true len=2", pReset.Targets)
	}

	// 2. All 5 selectedTarget memberships
	cases := []struct {
		name           string
		target         TargetKey
		summariesRead  ScopeRead
		wantMembership TargetMembership
	}{
		{
			name:           "active",
			target:         ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-3"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipActive,
		},
		{
			name:           "cleanup",
			target:         ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-cleanup"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipCleanup,
		},
		{
			name:           "removal_preview",
			target:         ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-removed"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipRemovalPreview,
		},
		{
			name:           "not_targeted",
			target:         ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "never-matched"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipNotTargeted,
		},
		{
			name:           "unverified",
			target:         ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "denied-ns", Name: "hidden-cluster"}.Key(),
			summariesRead:  testNamespaceScope("fleet"),
			wantMembership: MembershipUnverified,
		},
	}
	for _, tc := range cases {
		t.Run("selectedTarget_"+tc.name, func(t *testing.T) {
			tk := tc.target
			det, err := BuildProfileDetail(ProfileDetailInput{
				Context:        "mgmt",
				Profile:        cp,
				Summaries:      sums,
				SummariesRead:  tc.summariesRead,
				Limit:          1,
				SelectedTarget: &tk,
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
			if tc.wantMembership == MembershipRemovalPreview && det.SelectedTarget.RemovalPreview == nil {
				t.Fatal("removal_preview selectedTarget missing RemovalPreview payload")
			}
		})
	}

	// 3. Inline cap (200) on cleanup[] + cleanupCursor paging
	cpMany := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "many-cleanup", nil, map[string]any{"syncMode": "Continuous"}, nil)
	cpMany.SetUID("uid-many")
	manyCleanup := make([]*unstructured.Unstructured, 0, 205)
	for i := 0; i < 205; i++ {
		s := makeSummary("fleet", fmt.Sprintf("many-cleanup-sveltos-c-%03d", i), "ClusterProfile", "many-cleanup", "uid-many", "SveltosCluster", fmt.Sprintf("c-%03d", i), "Continuous",
			[]any{map[string]any{"featureID": "Resources", "status": "Removing"}})
		s.SetDeletionTimestamp(testNowTime())
		manyCleanup = append(manyCleanup, s)
	}
	capPage1, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cpMany,
		Summaries:     manyCleanup,
		SummariesRead: testCompleteScope(),
		CursorKey:     key,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(capPage1): %v", err)
	}
	if len(capPage1.Cleanup) != MaxTargetsLimit || !capPage1.CleanupTruncated || capPage1.CleanupTotal != 205 || capPage1.CleanupCursor == "" {
		t.Fatalf("cleanup cap page1 = len=%d total=%d trunc=%v next=%q", len(capPage1.Cleanup), capPage1.CleanupTotal, capPage1.CleanupTruncated, capPage1.CleanupCursor)
	}
	capPage2, err := BuildProfileDetail(ProfileDetailInput{
		Context:       "mgmt",
		Profile:       cpMany,
		Summaries:     manyCleanup,
		SummariesRead: testCompleteScope(),
		CleanupCursor: capPage1.CleanupCursor,
		CursorKey:     key,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(capPage2): %v", err)
	}
	if len(capPage2.Cleanup) != 5 || capPage2.CleanupTruncated || capPage2.CleanupCursor != "" {
		t.Fatalf("cleanup cap page2 = len=%d trunc=%v next=%q", len(capPage2.Cleanup), capPage2.CleanupTruncated, capPage2.CleanupCursor)
	}
}
