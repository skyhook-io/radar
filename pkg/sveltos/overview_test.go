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

func TestOverviewInstallationDiscoveryOnWire(t *testing.T) {
	for _, installed := range []*bool{nil, new(false), new(true)} {
		ov, err := BuildOverview(OverviewInput{Installed: installed})
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(ov)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(wire, &got); err != nil {
			t.Fatal(err)
		}
		value, exists := got["installed"]
		if installed == nil {
			if exists {
				t.Fatalf("incomplete discovery emitted installed=%s", value)
			}
		} else if string(value) != fmt.Sprint(*installed) {
			t.Fatalf("installed on wire = %s, want %t", value, *installed)
		}
	}
}

func TestBuildOverviewLiveEKS(t *testing.T) {
	cps, ps, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeAKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}

	ov, err := BuildOverview(OverviewInput{
		Context:             "eks-mgmt",
		Installed:           new(true),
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

	if (ov.Profiles.Truncated() || ov.Registrations.Truncated()) || ov.Profiles.Items == nil || ov.Profiles.Total != 14 || ov.Registrations.Items == nil || ov.Registrations.Total != 2 {
		t.Fatalf("overview totals: truncated=%v profilesPage=%+v regsPage=%+v", (ov.Profiles.Truncated() || ov.Registrations.Truncated()), ov.Profiles.Items, ov.Registrations.Items)
	}
	if ov.Counts.ClusterProfiles != 13 || ov.Counts.Profiles != 1 || ov.Counts.Registrations != 2 || countSveltosAttentionProfiles(ov.Profiles.Items) != 4 {
		t.Fatalf("overview counts = %+v", ov.Counts)
	}
	// Worst-first ordering: failed profiles first, then conflict, then blocked.
	if ov.Profiles.Items[0].Delivery.State != StateFailed || ov.Profiles.Items[0].Name != "canary-config" {
		t.Fatalf("first profile = %s (%s), want canary-config (failed)", ov.Profiles.Items[0].Name, ov.Profiles.Items[0].Delivery.State)
	}
	if ov.Registrations.Items[0].Ref.Name != "spoke-a" || ov.Registrations.Items[0].Destination == nil || ov.Registrations.Items[0].Destination.Server != "https://spoke-a.example" {
		t.Fatalf("spoke-a registration = %+v", ov.Registrations.Items[0])
	}
	if ov.Registrations.Items[0].KubeconfigSecret != "spoke-a-sveltos-kubeconfig" {
		t.Fatalf("spoke-a kubeconfigSecret = %q", ov.Registrations.Items[0].KubeconfigSecret)
	}
	if ov.Registrations.Items[0].Ready == nil || !*ov.Registrations.Items[0].Ready || ov.Registrations.Items[0].Disconnected {
		t.Fatalf("spoke-a readiness = %+v", ov.Registrations.Items[0])
	}

	// DestinationsDisabled omits Destination on every registration and sets flag.
	ovDisabled, err := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            new(true),
		SveltosClusters:      clusters,
		IncludeDestinations:  true,
		DestinationsDisabled: true,
		Destinations:         map[TargetKey]DestinationIdentity{spokeAKey: {Server: "https://spoke-a.example"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ovDisabled.DestinationsDisabled || ovDisabled.Profiles.Items != nil || len(ovDisabled.Registrations.Items) != 2 || ovDisabled.Registrations.Items[0].Destination != nil {
		t.Fatalf("DestinationsDisabled overview = %+v", ovDisabled)
	}

	// Verify omitzero JSON semantics: omitted section is absent, requested empty section serializes [].
	emptyReqOv, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       new(true),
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
	if string(topLevel["profiles"]) != `{"items":[],"total":0}` {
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
		Installed:       new(true),
		ClusterProfiles: []*unstructured.Unstructured{p},
		SummariesRead:   ScopeReadFromCoverage(fleetCoverage()),
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Delivery.Counts.Total != 15 {
		t.Fatalf("overview profile rollup failed: profiles=%+v", ov.Profiles.Items)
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
		Installed:       new(true),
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
	if !(packed.Profiles.Truncated() || packed.Registrations.Truncated()) || !packed.Partial || packed.Profiles.Items == nil || packed.Profiles.Total != 10 || (packed.Profiles.NextCursor == "") || packed.Counts.ClusterProfiles != 10 {
		t.Fatalf("expected truncated overview with exact totals: truncated=%v partial=%v page=%+v counts=%+v",
			(packed.Profiles.Truncated() || packed.Registrations.Truncated()), packed.Partial, packed.Profiles.Items, packed.Counts)
	}
	if len(packed.Profiles.Items) == 0 || len(packed.Profiles.Items) >= 10 {
		t.Fatalf("expected partial packed profiles, got %d", len(packed.Profiles.Items))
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
		Installed:           new(true),
		ClusterProfiles:     []*unstructured.Unstructured{capiProfile},
		IncludeDestinations: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].Ref.Group != CAPIGroup || ov.Registrations.Items[0].Ref.Kind != "Cluster" || ov.Registrations.Items[0].Ref.Name != "workload-1" {
		t.Fatalf("CAPI registration = %+v", ov.Registrations.Items)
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
			Installed:           new(true),
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].APIVersion != CAPIGroup+"/v1beta2" {
			t.Fatalf("beta1 vs beta2 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations.Items)
		}
	}

	for _, pair := range [][2]*unstructured.Unstructured{{pBeta2, pGA}, {pGA, pBeta2}} {
		ov, err := BuildOverview(OverviewInput{
			Context:             "ctx",
			Installed:           new(true),
			ClusterProfiles:     []*unstructured.Unstructured{pair[0], pair[1]},
			IncludeDestinations: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].APIVersion != CAPIGroup+"/v1" {
			t.Fatalf("beta2 vs v1 order (%s, %s): got %+v", pair[0].GetName(), pair[1].GetName(), ov.Registrations.Items)
		}
	}
}

func TestBuildOverviewScopedRegistrationsFitBudget(t *testing.T) {
	cps, _, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	many := slices.Clone(clusters)
	for i := range 400 {
		c := clusters[0].DeepCopy()
		c.SetName(fmt.Sprintf("unrelated-%03d", i))
		c.SetUID(types.UID(fmt.Sprintf("uid-unrelated-%03d", i)))
		many = append(many, c)
	}
	scoped, err := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            new(true),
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
	page := scoped.Registrations
	if scoped.Counts.Registrations != 1 || page.Total != 1 || page.NextCursor != "" || len(page.Items) != 1 || page.Items[0].Ref.Key() != spokeA {
		t.Fatalf("scoped registrations count = %d, page = %+v, want only spoke-a", scoped.Counts.Registrations, page)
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

	// Limit=1 puts spoke-b (failed) in Targets.Items; selecting spoke-a populates SelectedTarget without displacing Targets or distorting TargetPage pagination.
	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "eks-mgmt",
		Profile:        podinfo,
		Summaries:      mutSums,
		SummariesRead:  fleetRead,
		Relationships:  rels,
		SelectedTarget: &spokeAKey,
		Limit:          1,
	})
	if err != nil {
		t.Fatal(err)
	}

	if detail.Targets.Total != 2 || (detail.Targets.NextCursor == "") || detail.Targets.Reset || len(detail.Targets.Items) != 1 {
		t.Fatalf("pagination+selectedTarget: page=%+v", detail.Targets)
	}
	if detail.Targets.Items[0].Ref.Name != "spoke-b" || detail.SelectedTarget == nil || detail.SelectedTarget.Membership != MembershipActive || detail.SelectedTarget.Target == nil || detail.SelectedTarget.Target.Ref.Name != "spoke-a" {
		t.Fatalf("unexpected target/selected split: targets=%+v selected=%+v", detail.Targets.Items, detail.SelectedTarget)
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
	if len(detail.SpecSummary.HelmCharts.Items) != 1 || detail.SpecSummary.HelmCharts.Total != 1 || detail.SpecSummary.HelmCharts.Items[0].ChartName != "podinfo/podinfo" {
		t.Fatalf("specSummary = %+v", detail.SpecSummary)
	}
	if len(detail.EnvelopeTruncated) != 0 {
		t.Fatalf("expected no EnvelopeTruncated on small profile, got %v", detail.EnvelopeTruncated)
	}
	if detail.Cleanup.Items == nil {
		t.Fatal("Cleanup must be non-nil []")
	}

	// Selecting a target already on the returned page still populates SelectedTarget with MembershipActive.
	spokeBKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
	onPageCheck, err := BuildProfileDetail(ProfileDetailInput{
		Profile:        podinfo,
		Summaries:      mutSums,
		SummariesRead:  fleetRead,
		SelectedTarget: &spokeBKey,
		Limit:          1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(onPageCheck.Targets.Items) != 1 || onPageCheck.SelectedTarget == nil || onPageCheck.SelectedTarget.Membership != MembershipActive || onPageCheck.SelectedTarget.Target == nil || onPageCheck.SelectedTarget.Target.Ref.Name != "spoke-b" {
		t.Fatalf("selected target on page: targets=%+v selected=%+v", onPageCheck.Targets.Items, onPageCheck.SelectedTarget)
	}

	// Selecting an absent target sets SelectedTarget.Membership = notTargeted.
	missingKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "ghost"}
	missDetail, err := BuildProfileDetail(ProfileDetailInput{
		Profile:        podinfo,
		Summaries:      mutSums,
		SummariesRead:  fleetRead,
		SelectedTarget: &missingKey,
		Query:          "spoke-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if missDetail.SelectedTarget == nil || missDetail.SelectedTarget.Membership != MembershipNotTargeted || missDetail.SelectedTarget.Target != nil || missDetail.Targets.Total != 1 || missDetail.Targets.Items[0].Ref.Name != "spoke-a" || (missDetail.Targets.NextCursor != "") {
		t.Fatalf("missing selected + query filter: selected=%+v page=%+v", missDetail.SelectedTarget, missDetail.Targets)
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
	if failedOnly.Targets.Total != 1 || failedOnly.Targets.Items[0].Ref.Name != "spoke-b" || failedOnly.Targets.NextCursor != "" {
		t.Fatalf("state filter failed: page=%+v", failedOnly.Targets)
	}

	// Empty BuildProfileDetail serializes non-nil [] for targets.items and cleanup.
	emptyDetail, err := BuildProfileDetail(ProfileDetailInput{Context: "c"})
	if err != nil {
		t.Fatal(err)
	}
	emptyWire, err := json.Marshal(emptyDetail)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(emptyWire), `"items":[]`) || !strings.Contains(string(emptyWire), `"cleanup":{"items":[],"total":0}`) {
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
		envOnly.Targets = Page[TargetDetail]{Items: []TargetDetail{}}
		envOnly.Cleanup = newPage([]TargetSummary{})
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
		if len(detail.SpecSummary.SuspensionReason) > MaxDiagnosticBytes || len(detail.Delivery.Reason) > MaxDiagnosticBytes {
			t.Fatalf("diagnostic strings not capped: susp=%d reason=%d", len(detail.SpecSummary.SuspensionReason), len(detail.Delivery.Reason))
		}
		if len(detail.Annotations) != MaxEnvelopeAnnotations || len(detail.Labels) != MaxEnvelopeLabels || len(detail.DependsOn) != MaxSpecSummaryItems {
			t.Fatalf("envelope caps mismatch: ann=%d labels=%d dependsOn=%d", len(detail.Annotations), len(detail.Labels), len(detail.DependsOn))
		}

		// SpecSummary per-list caps and totals.
		ss := detail.SpecSummary
		if ss.ClusterSelector == nil ||
			len(ss.ClusterSelector.MatchLabels.Items) != MaxSpecSummaryItems || ss.ClusterSelector.MatchLabels.Total != listLen ||
			len(ss.ClusterSelector.MatchExpressions.Items) != MaxSpecSummaryItems || ss.ClusterSelector.MatchExpressions.Total != listLen ||
			len(ss.ClusterRefs.Items) != MaxSpecSummaryItems || ss.ClusterRefs.Total != listLen ||
			len(ss.SetRefs.Items) != MaxSpecSummaryItems || ss.SetRefs.Total != listLen ||
			len(ss.HelmCharts.Items) != MaxSpecSummaryItems || ss.HelmCharts.Total != listLen ||
			len(ss.PolicyRefs.Items) != MaxSpecSummaryItems || ss.PolicyRefs.Total != listLen ||
			len(ss.KustomizationRefs.Items) != MaxSpecSummaryItems || ss.KustomizationRefs.Total != listLen {
			t.Fatalf("SpecSummary caps/totals mismatch: %+v", ss)
		}

		wantTruncated := []string{
			"labels",
			"dependsOn",
			"annotations",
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

	t.Run("in-page selected target with heavy rows makes progress and advances cursor", func(t *testing.T) {
		profile, sums := makeHeavyProfile()
		pinB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
		// Smaller than a single full target (~40 KiB), large enough for envelope (~8 KiB) + bounded rows.
		const heavyBudget = 12 << 10

		// Page 0 with default limit and selected spoke-b:
		// Targets.Items gets bounded spoke-a, NextCursor advances, and spoke-b goes in SelectedTarget.
		page0, err := BuildProfileDetail(ProfileDetailInput{
			Context:        "ctx",
			Profile:        profile,
			Summaries:      sums,
			SummariesRead:  allRead,
			SelectedTarget: &pinB,
			ByteBudget:     heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire0, _ := json.Marshal(page0)
		if len(wire0) > heavyBudget {
			t.Fatalf("page0 %d bytes exceeded budget %d", len(wire0), heavyBudget)
		}
		if len(page0.Targets.Items) != 1 || page0.Targets.Items[0].Ref.Name != "spoke-a" || !page0.Targets.Items[0].Truncated {
			t.Fatalf("page0 targets = %+v", page0.Targets.Items)
		}
		if page0.Targets.NextCursor == "" {
			t.Fatalf("page0 paging = %+v", page0.Targets)
		}
		if page0.SelectedTarget == nil || page0.SelectedTarget.Membership != MembershipActive || page0.SelectedTarget.Target == nil || page0.SelectedTarget.Target.Ref.Name != "spoke-b" || !page0.SelectedTarget.Target.Truncated {
			t.Fatalf("page0 selected = %+v", page0.SelectedTarget)
		}

		// Following NextCursor visits spoke-b in Targets.Items and keeps SelectedTarget populated.
		page1, err := BuildProfileDetail(ProfileDetailInput{
			Context:        "ctx",
			Profile:        profile,
			Summaries:      sums,
			SummariesRead:  allRead,
			SelectedTarget: &pinB,
			Cursor:         page0.Targets.NextCursor,
			ByteBudget:     heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire1, _ := json.Marshal(page1)
		if len(wire1) > heavyBudget {
			t.Fatalf("page1 %d bytes exceeded budget %d", len(wire1), heavyBudget)
		}
		if len(page1.Targets.Items) != 1 || page1.Targets.Items[0].Ref.Name != "spoke-b" || !page1.Targets.Items[0].Truncated {
			t.Fatalf("page1 targets = %+v", page1.Targets.Items)
		}
		if page1.SelectedTarget == nil || page1.SelectedTarget.Membership != MembershipActive || page1.SelectedTarget.Target == nil || page1.SelectedTarget.Target.Ref.Name != "spoke-b" {
			t.Fatalf("page1 selected = %+v", page1.SelectedTarget)
		}
		if (page1.Targets.NextCursor == "") || page1.Targets.Reset {
			t.Fatalf("page1 paging = %+v", page1.Targets)
		}

		// Following page1 NextCursor finishes on spoke-c with NextCursor empty and spoke-b in SelectedTarget.
		page2, err := BuildProfileDetail(ProfileDetailInput{
			Context:        "ctx",
			Profile:        profile,
			Summaries:      sums,
			SummariesRead:  allRead,
			SelectedTarget: &pinB,
			Cursor:         page1.Targets.NextCursor,
			ByteBudget:     heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire2, _ := json.Marshal(page2)
		if len(wire2) > heavyBudget {
			t.Fatalf("page2 %d bytes exceeded budget %d", len(wire2), heavyBudget)
		}
		if len(page2.Targets.Items) != 1 || page2.Targets.Items[0].Ref.Name != "spoke-c" || (page2.Targets.NextCursor != "") {
			t.Fatalf("page2 = %+v", page2.Targets)
		}
		if page2.SelectedTarget == nil || page2.SelectedTarget.Membership != MembershipActive || page2.SelectedTarget.Target == nil || page2.SelectedTarget.Target.Ref.Name != "spoke-b" {
			t.Fatalf("page2 selected = %+v", page2.SelectedTarget)
		}
	})

	t.Run("out-of-page selected target stays in selectedTarget without displacing regular rows", func(t *testing.T) {
		profile, sums := makeHeavyProfile()
		pinC := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-c"}
		const heavyBudget = 12 << 10

		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:        "ctx",
			Profile:        profile,
			Summaries:      sums,
			SummariesRead:  allRead,
			SelectedTarget: &pinC,
			Limit:          1,
			ByteBudget:     heavyBudget,
		})
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(detail)
		if len(wire) > heavyBudget {
			t.Fatalf("out-of-page selected %d bytes exceeded budget %d", len(wire), heavyBudget)
		}
		if len(detail.Targets.Items) != 1 || detail.Targets.Items[0].Ref.Name != "spoke-a" ||
			detail.SelectedTarget == nil || detail.SelectedTarget.Membership != MembershipActive || detail.SelectedTarget.Target == nil || detail.SelectedTarget.Target.Ref.Name != "spoke-c" ||
			(detail.Targets.NextCursor == "") {
			t.Fatalf("out-of-page selected = targets=%+v selected=%+v", detail.Targets, detail.SelectedTarget)
		}

		// Selected target filtered out by query still returns in SelectedTarget with filtered Targets.
		filteredOut, err := BuildProfileDetail(ProfileDetailInput{
			Context:        "ctx",
			Profile:        profile,
			Summaries:      sums,
			SummariesRead:  allRead,
			SelectedTarget: &pinC,
			Query:          "spoke-a",
		})
		if err != nil {
			t.Fatal(err)
		}
		if filteredOut.Targets.Total != 1 || len(filteredOut.Targets.Items) != 1 ||
			filteredOut.Targets.Items[0].Ref.Name != "spoke-a" || filteredOut.SelectedTarget == nil ||
			filteredOut.SelectedTarget.Membership != MembershipActive || filteredOut.SelectedTarget.Target == nil ||
			filteredOut.SelectedTarget.Target.Ref.Name != "spoke-c" || (filteredOut.Targets.NextCursor != "") {
			t.Fatalf("filtered-out selected = %+v", filteredOut)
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
	if !dGap.Partial || dGap.Delivery.Counts.Total != 0 || len(dGap.Cleanup.Items) != 0 {
		t.Fatalf("list_too_large detail = partial=%v total=%d cleanup=%d", dGap.Partial, dGap.Delivery.Counts.Total, len(dGap.Cleanup.Items))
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
	if dComplete.Partial || dComplete.Delivery.Counts.Total != 0 {
		t.Fatalf("complete ClusterProfile detail = partial=%v total=%d", dComplete.Partial, dComplete.Delivery.Counts.Total)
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
		Context:        "ctx",
		Profile:        emptyCP,
		Summaries:      sums,
		SummariesRead:  allRead,
		SelectedTarget: &pinFormer,
		ByteBudget:     MinByteBudget,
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
	if detail.Targets.NextCursor != "" {
		t.Fatalf("cleanup truncation must keep matched-target HasMore=false and NextCursor empty")
	}
	if !detail.Cleanup.Truncated() || detail.Cleanup.Total != totalCleanup || len(detail.Cleanup.Items) == 0 || len(detail.Cleanup.Items) >= totalCleanup {
		t.Fatalf("cleanup truncation signal: truncated=%v total=%d len=%d", detail.Cleanup.Truncated(), detail.Cleanup.Total, len(detail.Cleanup.Items))
	}
	if detail.SelectedTarget == nil || detail.SelectedTarget.Membership != MembershipCleanup || detail.SelectedTarget.Target != nil {
		t.Fatalf("selected former cleanup target should have membership=cleanup: %+v", detail.SelectedTarget)
	}
	if detail.SelectedTarget.Cleanup == nil || detail.SelectedTarget.Cleanup.Ref.Name != "former-29" {
		t.Fatalf("selected former cleanup target should populate Cleanup: %+v", detail.SelectedTarget)
	}
	for _, c := range detail.Cleanup.Items {
		if c.Ref.Name == "former-29" {
			t.Fatalf("selected former cleanup target should not be duplicated in Cleanup when placed in SelectedTarget.Cleanup")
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
		Installed:                    new(true),
		ClusterProfiles:              []*unstructured.Unstructured{cp},
		SveltosClusters:              []*unstructured.Unstructured{scIn, scOut},
		IncludeDestinations:          true,
		RegistrationNamespaceAllowed: func(ns string) bool { return ns == "apps" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if ov.Registrations.Items == nil || ov.Registrations.Total != 2 || ov.Counts.Registrations != 2 || len(ov.Registrations.Items) != 2 {
		t.Fatalf("filtered registrations = %d (page=%+v counts=%+v): %+v", len(ov.Registrations.Items), ov.Registrations.Items, ov.Counts, ov.Registrations.Items)
	}
	for _, r := range ov.Registrations.Items {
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

	// ClusterProfile detail: uncovered candidate namespace sets MembershipUnverified and Partial=true.
	dUncovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "ctx",
		Profile:        cp,
		SummariesRead:  appsOnlyRead,
		SelectedTarget: &otherKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dUncovered.SelectedTarget == nil || dUncovered.SelectedTarget.Membership != MembershipUnverified || !dUncovered.Partial {
		t.Fatalf("uncovered ClusterProfile detail: selected=%+v partial=%v, want unverified/true", dUncovered.SelectedTarget, dUncovered.Partial)
	}

	// ClusterProfile detail: covered candidate namespace confirms notTargeted.
	dCovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "ctx",
		Profile:        cp,
		SummariesRead:  appsOnlyRead,
		SelectedTarget: &appsKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dCovered.SelectedTarget == nil || dCovered.SelectedTarget.Membership != MembershipNotTargeted {
		t.Fatalf("covered ClusterProfile detail: selected=%+v, want notTargeted", dCovered.SelectedTarget)
	}

	// Namespaced Profile in apps cannot own a summary in other -> notTargeted even when other is uncovered.
	dProfOther, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "ctx",
		Profile:        profApps,
		SummariesRead:  appsOnlyRead,
		SelectedTarget: &otherKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dProfOther.SelectedTarget == nil || dProfOther.SelectedTarget.Membership != MembershipNotTargeted || dProfOther.Partial {
		t.Fatalf("namespaced Profile for other ns: selected=%+v partial=%v, want notTargeted/false", dProfOther.SelectedTarget, dProfOther.Partial)
	}

	// Namespaced Profile in apps with apps uncovered -> unverified, partial=true.
	dProfAppsUncovered, err := BuildProfileDetail(ProfileDetailInput{
		Context:        "ctx",
		Profile:        profApps,
		SummariesRead:  ScopeRead{},
		SelectedTarget: &appsKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dProfAppsUncovered.SelectedTarget == nil || dProfAppsUncovered.SelectedTarget.Membership != MembershipUnverified || !dProfAppsUncovered.Partial {
		t.Fatalf("namespaced Profile with own ns uncovered: selected=%+v partial=%v, want unverified/true", dProfAppsUncovered.SelectedTarget, dProfAppsUncovered.Partial)
	}

	// Overview FilterTargets with uncovered candidate namespace: keeps ClusterProfile marked partial, omits Profile in other ns.
	ovUncovered, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       new(true),
		ClusterProfiles: []*unstructured.Unstructured{cp},
		Profiles:        []*unstructured.Unstructured{profApps},
		SummariesRead:   appsOnlyRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{otherKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ovUncovered.Partial || len(ovUncovered.Profiles.Items) != 1 || ovUncovered.Profiles.Items[0].Name != "cp-former" || !ovUncovered.Profiles.Items[0].Partial {
		t.Fatalf("uncovered FilterTargets overview = partial:%v profiles:%+v, want partial cp-former only", ovUncovered.Partial, ovUncovered.Profiles.Items)
	}

	// Overview FilterTargets with covered candidate namespace: omits unmatched profiles cleanly.
	ovCovered, err := BuildOverview(OverviewInput{
		Context:         "ctx",
		Installed:       new(true),
		ClusterProfiles: []*unstructured.Unstructured{cp},
		Profiles:        []*unstructured.Unstructured{profApps},
		SummariesRead:   appsOnlyRead,
		IncludeProfiles: true,
		FilterTargets:   map[TargetKey]bool{appsKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ovCovered.Partial || len(ovCovered.Profiles.Items) != 0 {
		t.Fatalf("covered FilterTargets overview = partial:%v profiles:%+v, want empty non-partial", ovCovered.Partial, ovCovered.Profiles.Items)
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
	if len(detail.Targets.Items) != 1 || detail.Targets.Items[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("Targets = %+v, want matched target carrying summary WithdrawPolicies", detail.Targets.Items)
	}

	byCluster := map[string]TargetSummary{}
	for _, c := range detail.Cleanup.Items {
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
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		ClusterProfiles:     []*unstructured.Unstructured{profile},
		Summaries:           []*unstructured.Unstructured{matchedCleaning},
		ClusterProfilesRead: ScopeRead{ClusterComplete: true},
		ProfilesRead:        ScopeRead{Complete: true},
		SummariesRead:       ScopeRead{Complete: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(clusterDetail.Profiles.Items) != 1 || clusterDetail.Profiles.Items[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("ClusterDetail.Profiles = %+v, want WithdrawPolicies from ClusterSummary", clusterDetail.Profiles.Items)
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

func TestBuildOverviewDestinationsNeverDisplaceRegistrationsAtByteLimit(t *testing.T) {
	var scClusters []*unstructured.Unstructured
	dests := make(map[TargetKey]DestinationIdentity)
	for i := range 6 {
		name := fmt.Sprintf("spoke-%02d", i)
		scClusters = append(scClusters, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"namespace": "fleet", "name": name},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
		}})
		dests[TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: name}] = DestinationIdentity{
			Server:         fmt.Sprintf("https://%s.%s.example.com:6443", name, strings.Repeat("k8s-endpoint-segment-", 12)),
			IdentitySource: "kubeconfigSecret",
			CAFingerprints: []string{"sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64)},
		}
	}
	capiProf := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "capi-apps", "uid": "uid-capi-apps"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-01"},
				map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-02"},
			},
		},
	}}

	baseInput := OverviewInput{
		Context:              "eks-mgmt",
		Installed:            new(true),
		ClusterProfiles:      []*unstructured.Unstructured{capiProf},
		SveltosClusters:      scClusters,
		ClusterProfilesRead:  ScopeRead{Complete: true, ClusterComplete: true},
		SummariesRead:        ScopeRead{Complete: true},
		SveltosClustersRead:  ScopeRead{Complete: true},
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ByteBudget:           DefaultByteBudget,
	}
	unconstrained, err := BuildOverview(baseInput)
	if err != nil {
		t.Fatal(err)
	}
	unconstrainedWire, err := json.Marshal(unconstrained)
	if err != nil {
		t.Fatal(err)
	}

	// Pick a tight byte budget whose base share fits all 8 registrations
	// (6 SveltosCluster + 2 CAPI) without destinations, while leaving
	// insufficient remaining wire headroom for all 6 verbose destination identities.
	tightBudget := (len(unconstrainedWire)*4)/3 + 1200

	baseInput.ByteBudget = tightBudget
	baseOv, err := BuildOverview(baseInput)
	if err != nil {
		t.Fatal(err)
	}

	destInput := baseInput
	destInput.IncludeDestinations = true
	destInput.Destinations = dests
	destOv, err := BuildOverview(destInput)
	if err != nil {
		t.Fatal(err)
	}

	destWire, err := json.Marshal(destOv)
	if err != nil {
		t.Fatal(err)
	}
	if len(destWire) > tightBudget {
		t.Fatalf("wire size with destinations = %d, exceeds budget %d", len(destWire), tightBudget)
	}

	// Destination proof is protected: when destinations push page 1 past the
	// tight byte budget, the coarse size guard pages registrations (keeping
	// Destination intact on every returned row) and advances NextCursor so
	// draining all pages yields every registration and its destination proof.
	if len(baseOv.Registrations.Items) != 8 {
		t.Fatalf("base registrations = %d, want 8", len(baseOv.Registrations.Items))
	}
	if len(destOv.Registrations.Items) == 0 || len(destOv.Registrations.Items) >= 8 {
		t.Fatalf("expected destination-heavy page 1 to shrink registrations, got %d", len(destOv.Registrations.Items))
	}
	if !destOv.Partial || !(destOv.Profiles.Truncated() || destOv.Registrations.Truncated()) || !destOv.Registrations.Truncated() {
		t.Fatalf("expected partial/truncated flags on destination-bounded overview: partial=%v trunc=%v regTrunc=%v",
			destOv.Partial, (destOv.Profiles.Truncated() || destOv.Registrations.Truncated()), destOv.Registrations.Truncated())
	}
	if destOv.Registrations.Items == nil || (destOv.Registrations.NextCursor == "") {
		t.Fatalf("expected advancing registrations cursor: %+v", destOv.Registrations.Items)
	}
	seenRegs := map[TargetKey]bool{}
	seenDests := 0
	for page := destOv; ; {
		for _, r := range page.Registrations.Items {
			seenRegs[r.Ref.Key()] = true
			if r.Ref.Kind == "SveltosCluster" {
				if r.Destination == nil {
					t.Fatalf("registration %s lost destination proof under byte budget", r.Ref.Name)
				}
				seenDests++
			}
		}
		if page.Registrations.Items == nil || (page.Registrations.NextCursor == "") {
			break
		}
		nextIn := destInput
		nextIn.RegistrationsCursor = page.Registrations.NextCursor
		var err error
		page, err = BuildOverview(nextIn)
		if err != nil {
			t.Fatalf("next destinations page: %v", err)
		}
	}
	if len(seenRegs) != 8 || seenDests != 6 {
		t.Fatalf("drained registrations=%d dests=%d, want 8 and 6", len(seenRegs), seenDests)
	}
}

func countSveltosAttentionProfiles(profiles []ProfileSummary) int {
	count := 0
	for _, profile := range profiles {
		if counts := profile.Delivery.Counts; counts.Failed > 0 || counts.WouldConflict > 0 {
			count++
		}
	}
	return count
}
