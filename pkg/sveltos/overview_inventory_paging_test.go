package sveltos

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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

	unscoped, err := BuildOverview(OverviewInput{
		Context:              "cl_mgmt_us",
		Installed:            new(true),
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
	if byName["podinfo"].Delivery.Bucket != DeliveryBucketFailed || !slices.Contains(byName["podinfo"].Delivery.Warnings, WarningRolloutHalted) {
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

	prodKey := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod-eks"}.Key()
	scoped, err := BuildOverview(OverviewInput{
		Context:         "cl_mgmt_us",
		Installed:       new(true),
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
		gn.Delivery.State != StateWouldConflict || gn.Delivery.Counts.WouldConflict != 1 || gn.Delivery.Counts.HealthEligible != 0 {
		t.Fatalf("scoped guardrails-next delivery = %+v", gn.Delivery)
	}
	if gn.ProfileTotalTargets != 0 || len(gn.ProfileRolloutHaltedBy) != 0 || gn.ProfileRolloutPartial {
		t.Fatalf("scoped guardrails-next should not emit profileContext: %+v", gn)
	}

	pi := scopedByName["podinfo"]
	if pi.Delivery.Scope != DeliveryScopeSelectedTargets || pi.Delivery.Bucket != DeliveryBucketDelivered ||
		pi.Delivery.Counts.Total != 1 || pi.Delivery.Counts.Delivered != 1 || pi.Delivery.Counts.HealthEligible != 1 {
		t.Fatalf("scoped podinfo delivery = %+v", pi.Delivery)
	}
	if len(pi.ProfileRolloutHaltedBy) != 1 || pi.ProfileRolloutHaltedBy[0].Name != "staging-onprem" ||
		pi.ProfileWaitingTargets != 1 || pi.ProfileTotalTargets != 3 || pi.ProfileRolloutPartial {
		t.Fatalf("scoped podinfo profileContext = %+v", pi)
	}

	cm := scopedByName["cert-manager"]
	if cm.Delivery.Bucket != DeliveryBucketDelivered || cm.Delivery.Counts.Delivered != 1 || cm.ProfileTotalTargets != 0 || len(cm.ProfileRolloutHaltedBy) != 0 || cm.ProfileRolloutPartial {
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
		Installed:              new(true),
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
	if pc := scoped.Profiles.Items[0]; pc.ProfileTotalTargets != 0 || len(pc.ProfileRolloutHaltedBy) != 0 || pc.ProfileRolloutPartial {
		t.Fatalf("profileContext = %+v, want nil when wave evidence is incomplete", pc)
	}

	// Case 2: caller can list summaries in both namespaces, but has registration
	// visibility only in visible-ns (denied registrations in secret-ns).
	splitRegs, err := BuildOverview(OverviewInput{
		Context:                    "mgmt",
		Installed:                  new(true),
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
	if pcSplit := splitRegs.Profiles.Items[0]; pcSplit.ProfileTotalTargets != 0 || len(pcSplit.ProfileRolloutHaltedBy) != 0 || pcSplit.ProfileRolloutPartial {
		t.Fatalf("splitRegs profileContext = %+v, want nil when wave holder registration is unreadable", pcSplit)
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
		Context:             "cl_mgmt_us",
		InputDigest:         "in-1",
		ClusterProfiles:     cps,
		Profiles:            profs,
		Summaries:           sumsAll,
		SveltosClusters:     scs,
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
		CAPIClustersRead:    testNamespaceScope(),
		MembershipKinds:     []JoinMembership{JoinMembershipActive, JoinMembershipCleanup, JoinMembershipRemovalPreview},
		Limit:               3,
	}

	page1, err := BuildJoinInventory(baseIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(page1): %v", err)
	}
	if len(page1.Relations.Items) != 3 || (page1.Relations.NextCursor == "") {
		t.Fatalf("page1 paging = len=%d hasMore=%v next=%q", len(page1.Relations.Items), (page1.Relations.NextCursor != ""), page1.Relations.NextCursor)
	}

	// Cursor from another route is rejected as ErrInvalidCursor.
	wrongRoute := EncodePageCursor(PageCursor{
		Route:   CursorRouteOverviewProfiles,
		LastKey: "k1",
	})
	badRouteIn := baseIn
	badRouteIn.Cursor = wrongRoute
	if _, err := BuildJoinInventory(badRouteIn); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong route cursor err = %v, want ErrInvalidCursor", err)
	}

	// Drain remaining pages and verify all memberships + verified coverage.
	allRels := append([]JoinRelation(nil), page1.Relations.Items...)
	cursor := page1.Relations.NextCursor
	for cursor != "" {
		nextIn := baseIn
		nextIn.Cursor = cursor
		pg, err := BuildJoinInventory(nextIn)
		if err != nil {
			t.Fatalf("BuildJoinInventory(next): %v", err)
		}
		allRels = append(allRels, pg.Relations.Items...)
		cursor = pg.Relations.NextCursor
	}
	var seenActive, seenCleanup, seenRemoval int
	for _, r := range allRels {
		if r.Verification.Status != JoinVerificationVerified {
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
		t.Fatalf("memberships = active:%d cleanup:%d removalPreview:%d, want 8/1/1", seenActive, seenCleanup, seenRemoval)
	}

	// Unverified coverage when summary namespace is not readable.
	unverifiedIn := baseIn
	unverifiedIn.SummariesRead = testNamespaceScope("other-ns")
	unverifiedIn.Limit = 20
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
	restarted, err := BuildJoinInventory(changedInput)
	if err != nil {
		t.Fatalf("BuildJoinInventory(changedInput): %v", err)
	}
	if len(restarted.Relations.Items) != 3 || restarted.Relations.Items[0] != page1.Relations.Items[0] {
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
	churnPage, err := BuildJoinInventory(churnIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(churn): %v", err)
	}
	if len(churnPage.Relations.Items) == 0 || churnPage.Relations.Items[0] == page1.Relations.Items[0] {
		t.Fatalf("churn continuation did not advance past page1: %+v", churnPage.Relations.Items)
	}

	// Byte budget forces page split even with a large Limit.
	capIn := baseIn
	capIn.Limit = 100
	capIn.ByteBudget = 900
	capped, err := BuildJoinInventory(capIn)
	if err != nil {
		t.Fatalf("BuildJoinInventory(byteCap): %v", err)
	}
	if len(capped.Relations.Items) < 1 || len(capped.Relations.Items) >= 10 || (capped.Relations.NextCursor == "") {
		t.Fatalf("byte-capped join-inventory = len=%d hasMore=%v next=%q", len(capped.Relations.Items), (capped.Relations.NextCursor != ""), capped.Relations.NextCursor)
	}
}

func TestJoinAndDetailHonorRecordedUIDAndConcurrentCleanup(t *testing.T) {
	// Recreated registration: profile status still records uid-A, live cluster has uid-B.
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
		Context:             "mgmt",
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		Summaries:           []*unstructured.Unstructured{deletingSum},
		SveltosClusters:     []*unstructured.Unstructured{liveB},
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
		MembershipKinds:     []JoinMembership{JoinMembershipActive, JoinMembershipCleanup},
	})
	if err != nil {
		t.Fatalf("BuildJoinInventory: %v", err)
	}
	if len(inv.Relations.Items) != 2 {
		t.Fatalf("relations = %+v, want 2 (active + concurrent cleanup)", inv.Relations.Items)
	}
	for _, rel := range inv.Relations.Items {
		if rel.RegistrationUID != "uid-A" {
			t.Fatalf("relation %s stamped live UID %q instead of recorded uid-A", rel.Membership, rel.RegistrationUID)
		}
		if rel.Verification.Status != JoinVerificationUnverified || rel.Verification.Reason != "registration_uid_mismatch" {
			t.Fatalf("relation %s coverage = %+v, want unverified/registration_uid_mismatch", rel.Membership, rel.Verification)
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
	if det.SelectedTarget.Ref.UID != "uid-A" || !det.SelectedTarget.StaleRegistration {
		t.Fatalf("selectedTarget UID/stale = uid=%q stale=%v, want uid-A / true", det.SelectedTarget.Ref.UID, det.SelectedTarget.StaleRegistration)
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

	// Measure base + largeA to pick a budget where largeA fits on page 1,
	// forcing B and C onto page 2, and drain both pages without skipping/repeating.
	in := OverviewInput{
		Context:              "mgmt",
		Installed:            new(true),
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ClusterProfiles:      []*unstructured.Unstructured{cp},
		SveltosClusters:      []*unstructured.Unstructured{largeA, smallB, smallC},
		ClusterProfilesRead:  testCompleteScope(),
		ProfilesRead:         testCompleteScope(),
		SummariesRead:        testCompleteScope(),
		SveltosClustersRead:  testCompleteScope(),
		ByteBudget:           4200,
	}
	var drained []string
	cur := ""
	for range 5 {
		pageIn := in
		pageIn.RegistrationsCursor = cur
		ov, err := BuildOverview(pageIn)
		if err != nil {
			t.Fatalf("BuildOverview(cur=%q): %v", cur, err)
		}
		for _, r := range ov.Registrations.Items {
			drained = append(drained, r.Ref.Name)
		}
		if ov.Registrations.Items == nil || (ov.Registrations.NextCursor == "") {
			break
		}
		if len(ov.Registrations.Items) == 0 {
			t.Fatal("non-terminal page returned 0 registrations")
		}
		cur = ov.Registrations.NextCursor
	}
	want := []string{"a-large", "b-small", "c-small"}
	if fmt.Sprint(drained) != fmt.Sprint(want) {
		t.Fatalf("drained registrations = %v, want %v", drained, want)
	}

	// When the first row itself exceeds the budget, BuildOverview fails explicitly with ErrDetailTooLarge.
	tinyIn := in
	tinyIn.ByteBudget = 900
	if _, err := BuildOverview(tinyIn); !errors.Is(err, ErrDetailTooLarge) {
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

	// 2. All 5 selectedTarget memberships + hidden namespace indistinguishable from unknown key.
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
			name:           "removalPreview",
			target:         Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-removed"}.Key(),
			summariesRead:  testCompleteScope(),
			wantMembership: MembershipRemovalPreview,
		},
		{
			name:           "notTargeted",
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
			if tc.wantMembership == MembershipRemovalPreview && det.SelectedTarget.RemovalPreview == nil {
				t.Fatal("removalPreview selectedTarget missing RemovalPreview payload")
			}
		})
	}

	// 3. Cleanup and removal preview continuation with explicit reset signals.
	cpMany := makeTestUnstructured(testConfigAPIVersion, "ClusterProfile", "", "many-preview-cleanup", nil, map[string]any{"syncMode": "DryRun"}, nil)
	cpMany.SetUID("uid-many")
	manySums := make([]*unstructured.Unstructured, 0, 270)
	for i := range 205 {
		s := makeSummary("fleet", fmt.Sprintf("many-cleanup-sveltos-c-%03d", i), "ClusterProfile", "many-preview-cleanup", "uid-many", "SveltosCluster", fmt.Sprintf("c-%03d", i), "Continuous",
			[]any{map[string]any{"featureID": "Resources", "status": "Removing"}})
		s.SetUID(types.UID(fmt.Sprintf("sum-c-%03d", i)))
		s.SetDeletionTimestamp(testNowTime())
		manySums = append(manySums, s)
	}
	for i := range 60 {
		s := makeSummary("fleet", fmt.Sprintf("many-preview-sveltos-r-%03d", i), "ClusterProfile", "many-preview-cleanup", "uid-many", "SveltosCluster", fmt.Sprintf("r-%03d", i), "DryRun",
			[]any{map[string]any{"featureID": "Resources", "status": "Provisioned"}})
		s.SetUID(types.UID(fmt.Sprintf("sum-r-%03d", i)))
		manySums = append(manySums, s)
	}

	capPage1, err := BuildProfileDetail(ProfileDetailInput{
		Context:              "mgmt",
		Profile:              cpMany,
		Summaries:            manySums,
		SummariesRead:        testCompleteScope(),
		RemovalPreviewsLimit: 50,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(capPage1): %v", err)
	}
	if len(capPage1.Cleanup.Items) != MaxInlineCleanupRecords || !capPage1.Cleanup.Truncated() || capPage1.Cleanup.Total != 205 {
		t.Fatalf("cleanup cap page1 = len=%d total=%d trunc=%v", len(capPage1.Cleanup.Items), capPage1.Cleanup.Total, capPage1.Cleanup.Truncated())
	}
	if len(capPage1.RemovalPreviews.Items) != 50 || capPage1.RemovalPreviews.Total != 60 || capPage1.RemovalPreviews.NextCursor == "" {
		t.Fatalf("removal previews page1 = len=%d total=%d trunc=%v next=%q", len(capPage1.RemovalPreviews.Items), capPage1.RemovalPreviews.Total, (capPage1.RemovalPreviews.NextCursor != ""), capPage1.RemovalPreviews.NextCursor)
	}

	capPage2, err := BuildProfileDetail(ProfileDetailInput{
		Context:               "mgmt",
		Profile:               cpMany,
		Summaries:             manySums,
		SummariesRead:         testCompleteScope(),
		RemovalPreviewsCursor: capPage1.RemovalPreviews.NextCursor,
		RemovalPreviewsLimit:  50,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(capPage2): %v", err)
	}
	if len(capPage2.Cleanup.Items) != MaxInlineCleanupRecords || !capPage2.Cleanup.Truncated() {
		t.Fatalf("cleanup stays inline-capped at %d, got len=%d trunc=%v", MaxInlineCleanupRecords, len(capPage2.Cleanup.Items), capPage2.Cleanup.Truncated())
	}
	if len(capPage2.RemovalPreviews.Items) != 10 || capPage2.RemovalPreviews.NextCursor != "" {
		t.Fatalf("removal previews page2 = len=%d trunc=%v next=%q", len(capPage2.RemovalPreviews.Items), (capPage2.RemovalPreviews.NextCursor != ""), capPage2.RemovalPreviews.NextCursor)
	}

	// Continuation seeks forward past LastKey even when earlier items are removed.
	churnPage, err := BuildProfileDetail(ProfileDetailInput{
		Context:               "mgmt",
		Profile:               cpMany,
		Summaries:             manySums[1 : len(manySums)-1],
		SummariesRead:         testCompleteScope(),
		RemovalPreviewsCursor: capPage1.RemovalPreviews.NextCursor,
		RemovalPreviewsLimit:  50,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail(churnPage): %v", err)
	}
	if len(churnPage.RemovalPreviews.Items) != 9 {
		t.Fatalf("expected stable seek continuation after churn: removal=%d", len(churnPage.RemovalPreviews.Items))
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
		Context:             "mgmt",
		SessionGen:          "adm-42",
		InputDigest:         "dig-1",
		Limit:               1,
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		SveltosClusters:     []*unstructured.Unstructured{scA, scB, scC},
		SummariesRead:       testCompleteScope(),
		SveltosClustersRead: testCompleteScope(),
	}
	p1, err := BuildJoinInventory(baseIn)
	if err != nil {
		t.Fatalf("p1: %v", err)
	}
	if p1.SessionGen != "adm-42" || p1.InventoryDigest == "" || (p1.Relations.NextCursor == "") {
		t.Fatalf("p1 = %+v, want sessionGen=adm-42, non-empty inventoryDigest, hasMore=true", p1)
	}
	// Cursor must not embed sessionGen.
	if cur, err := DecodePageCursor(p1.Relations.NextCursor, CursorRouteJoinInventory); err != nil || cur.LastKey == "" {
		t.Fatalf("cursor decode = %+v (%v)", cur, err)
	}

	// Stable page 2 keeps the same InventoryDigest.
	p2In := baseIn
	p2In.Cursor = p1.Relations.NextCursor
	p2, err := BuildJoinInventory(p2In)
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
	p2Churn, err := BuildJoinInventory(p2ChurnIn)
	if err != nil {
		t.Fatalf("p2Churn: %v", err)
	}
	if p2Churn.InventoryDigest == p1.InventoryDigest {
		t.Fatalf("expected InventoryDigest to change when relation inserted before seek key: %q", p2Churn.InventoryDigest)
	}
}
