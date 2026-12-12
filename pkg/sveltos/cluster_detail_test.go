package sveltos

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func boolPtr(v bool) *bool { return &v }

func TestReadRegistrationConnection(t *testing.T) {
	sc := func(status map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet"},
			"status":     status,
		}}
	}
	capi := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": CAPIGroup + "/v1beta1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet"},
		"status":     map[string]any{"phase": "Provisioned"},
	}}

	cases := []struct {
		name string
		obj  *unstructured.Unstructured
		want registrationConnection
	}{
		{
			name: "nil registration is unknown",
			obj:  nil,
			want: registrationConnection{},
		},
		{
			name: "CAPI Cluster carries unknown Sveltos connection",
			obj:  capi,
			want: registrationConnection{},
		},
		{
			name: "healthy ready SveltosCluster",
			obj:  sc(map[string]any{"ready": true, "connectionStatus": "Healthy"}),
			want: registrationConnection{Ready: boolPtr(true), Connected: true, Disconnected: false, ConnectionStatus: "Healthy"},
		},
		{
			name: "preserves controller reason even when connected",
			obj:  sc(map[string]any{"ready": true, "connectionStatus": "Healthy", "failureMessage": "Previous timeout"}),
			want: registrationConnection{Ready: boolPtr(true), Connected: true, Disconnected: false, ConnectionStatus: "Healthy", Reason: "Previous timeout"},
		},
		{
			name: "ready false and Down is disconnected",
			obj:  sc(map[string]any{"ready": false, "connectionStatus": "Down", "failureMessage": "API unreachable"}),
			want: registrationConnection{Ready: boolPtr(false), Connected: false, Disconnected: true, ConnectionStatus: "Down", Reason: "API unreachable"},
		},
		{
			name: "omitted ready with failureMessage infers ready false and disconnected",
			obj:  sc(map[string]any{"failureMessage": "Kubeconfig missing"}),
			want: registrationConnection{Ready: boolPtr(false), Connected: false, Disconnected: true, Reason: "Kubeconfig missing"},
		},
		{
			name: "ready true with Down connectionStatus is disconnected",
			obj:  sc(map[string]any{"ready": true, "connectionStatus": "Down"}),
			want: registrationConnection{Ready: boolPtr(true), Connected: false, Disconnected: true, ConnectionStatus: "Down"},
		},
		{
			name: "empty status is unknown",
			obj:  sc(map[string]any{}),
			want: registrationConnection{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReadRegistrationConnection(tc.obj)
			if (got.Ready == nil) != (tc.want.Ready == nil) || (got.Ready != nil && *got.Ready != *tc.want.Ready) {
				t.Fatalf("Ready = %v, want %v", got.Ready, tc.want.Ready)
			}
			if got.Connected != tc.want.Connected || got.Disconnected != tc.want.Disconnected ||
				got.ConnectionStatus != tc.want.ConnectionStatus || got.Reason != tc.want.Reason {
				t.Fatalf("ReadRegistrationConnection = %+v, want %+v", got, tc.want)
			}
			// Verify drawer facts reuse the exact same verdict for SveltosCluster.
			if tc.obj != nil && isSveltosClusterObject(tc.obj) {
				facts := DescribeObject(tc.obj)
				if facts == nil || facts.Cluster == nil {
					t.Fatalf("DescribeObject returned nil cluster facts")
				}
				if facts.Cluster.Disconnected != got.Disconnected ||
					facts.Cluster.ConnectionStatus != got.ConnectionStatus ||
					facts.Cluster.Reason != got.Reason ||
					(facts.Cluster.Ready == nil) != (got.Ready == nil) ||
					(facts.Cluster.Ready != nil && *facts.Cluster.Ready != *got.Ready) {
					t.Fatalf("DescribeObject cluster verdict %+v diverged from ReadRegistrationConnection %+v", facts.Cluster, got)
				}
			}
		})
	}
}

func TestBuildClusterRowsAndDetailLiveEKS(t *testing.T) {
	cps, ps, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	allNS := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}

	rows := buildClusterRows(clusterRowsInput{
		ClusterProfiles:     cps,
		Profiles:            ps,
		Summaries:           summaries,
		SveltosClusters:     clusters,
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if len(rows) != 2 || rows[0].Ref.Name != "spoke-a" || rows[1].Ref.Name != "spoke-b" {
		t.Fatalf("rows = %+v, want [spoke-a, spoke-b]", rows)
	}
	for _, r := range rows {
		if !r.Registered || r.Ready == nil || !*r.Ready || r.Disconnected || r.ConnectionStatus != "Healthy" {
			t.Fatalf("%s connection = %+v", r.Ref.Name, r)
		}
		if r.ProfileCount == 0 || r.ProfilesPartial || r.Delivery == nil || r.Delivery.Bucket != DeliveryBucketFailed {
			t.Fatalf("%s rollup = %+v", r.Ref.Name, r)
		}
		if r.UnevaluatedProfiles != 1 {
			t.Fatalf("%s unevaluatedProfiles = %d, want 1 (paused experimental-flags)", r.Ref.Name, r.UnevaluatedProfiles)
		}
	}
	if rows[0].Delivery.Counts.Failed != 3 {
		t.Fatalf("spoke-a delivery counts = %+v, want 3 failed (2 failed + 1 conflict)", rows[0].Delivery.Counts)
	}
	if rows[1].Delivery.Counts.Failed != 1 || rows[1].Delivery.Counts.Blocked < 1 {
		t.Fatalf("spoke-b delivery counts = %+v, want 1 failed + >=1 blocked", rows[1].Delivery.Counts)
	}

	// BuildOverview with IncludeRegistrations matches buildClusterRows verbatim.
	ov, err := BuildOverview(OverviewInput{
		Context:              "eks-mgmt",
		Installed:            new(true),
		ClusterProfiles:      cps,
		Profiles:             ps,
		Summaries:            summaries,
		SveltosClusters:      clusters,
		ClusterProfilesRead:  cpComplete,
		ProfilesRead:         allNS,
		SummariesRead:        allNS,
		SveltosClustersRead:  allNS,
		IncludeProfiles:      true,
		IncludeRegistrations: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Registrations.Items) != 2 ||
		ov.Registrations.Items[0].Delivery == nil || ov.Registrations.Items[0].Delivery.Breakdown != rows[0].Delivery.Breakdown ||
		ov.Registrations.Items[1].Delivery == nil || ov.Registrations.Items[1].Delivery.Breakdown != rows[1].Delivery.Breakdown {
		t.Fatalf("overview registrations diverged from buildClusterRows: %+v vs %+v", ov.Registrations.Items, rows)
	}
	// IncludeDestinations alone omits rollups.
	ovDestOnly, err := BuildOverview(OverviewInput{
		Context:             "eks-mgmt",
		Installed:           new(true),
		ClusterProfiles:     cps,
		Profiles:            ps,
		SveltosClusters:     clusters,
		IncludeDestinations: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ovDestOnly.Registrations.Items[0].Delivery != nil || ovDestOnly.Registrations.Items[0].RegistrationProfileCounts != nil {
		t.Fatalf("destinations-only overview should omit rollups: %+v", ovDestOnly.Registrations.Items[0])
	}

	// BuildClusterDetail for spoke-a and spoke-b matches worst-first profile ordering and reasons.
	spokeADetail, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "eks-mgmt",
		Target:              rows[0].Ref,
		Registration:        clusters[0],
		ClusterProfiles:     cps,
		Profiles:            ps,
		Summaries:           summaries,
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail(spoke-a): %v", err)
	}
	if len(spokeADetail.Profiles.Items) < 3 {
		t.Fatalf("spoke-a profiles = %+v", spokeADetail.Profiles.Items)
	}
	wantA := [][2]string{{"canary-config", string(StateFailed)}, {"tier1-observability", string(StateFailed)}, {"podinfo-rival", string(StateConflict)}}
	for i, w := range wantA {
		if spokeADetail.Profiles.Items[i].Profile.Name != w[0] || string(spokeADetail.Profiles.Items[i].Delivery.State) != w[1] {
			t.Fatalf("spoke-a profile[%d] = %s/%s, want %s/%s", i, spokeADetail.Profiles.Items[i].Profile.Name, spokeADetail.Profiles.Items[i].Delivery.State, w[0], w[1])
		}
	}
	if !strings.Contains(spokeADetail.Profiles.Items[0].Delivery.Reason, "health check 'canary-ready'") {
		t.Fatalf("spoke-a canary-config reason = %q", spokeADetail.Profiles.Items[0].Delivery.Reason)
	}
	if !strings.Contains(spokeADetail.Profiles.Items[2].Delivery.Reason, "ClusterSummary podinfo-sveltos-spoke-a managing it") {
		t.Fatalf("spoke-a podinfo-rival reason = %q", spokeADetail.Profiles.Items[2].Delivery.Reason)
	}

	spokeBDetail, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "eks-mgmt",
		Target:              rows[1].Ref,
		Registration:        clusters[1],
		ClusterProfiles:     cps,
		Profiles:            ps,
		Summaries:           summaries,
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail(spoke-b): %v", err)
	}
	if len(spokeBDetail.Profiles.Items) < 2 ||
		spokeBDetail.Profiles.Items[0].Profile.Name != "podinfo" || spokeBDetail.Profiles.Items[0].Delivery.State != StateFailed ||
		spokeBDetail.Profiles.Items[1].Profile.Name != "podinfo-monitoring" || spokeBDetail.Profiles.Items[1].Delivery.State != StateBlocked {
		t.Fatalf("spoke-b top profiles = %+v", spokeBDetail.Profiles.Items[:min(3, len(spokeBDetail.Profiles.Items))])
	}
	if !strings.Contains(spokeBDetail.Profiles.Items[0].Delivery.Reason, "99.0.0") {
		t.Fatalf("spoke-b podinfo reason = %q", spokeBDetail.Profiles.Items[0].Delivery.Reason)
	}
	if !strings.Contains(spokeBDetail.Profiles.Items[1].Delivery.Reason, "podinfo is a dependency") {
		t.Fatalf("spoke-b podinfo-monitoring reason = %q", spokeBDetail.Profiles.Items[1].Delivery.Reason)
	}
}

func TestBuildClusterRowsNamespaceBoundsAndAbsence(t *testing.T) {
	cps, ps, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetOnly := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	noneRead := ScopeRead{Covers: func(string) bool { return false }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}

	t.Run("unread namespace with zero targeting profiles reports Unknown", func(t *testing.T) {
		unread := clusters[0].DeepCopy()
		unread.SetNamespace("unread")
		unread.SetName("unknown")
		rows := buildClusterRows(clusterRowsInput{
			SveltosClusters:     []*unstructured.Unstructured{unread},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        fleetOnly,
			SummariesRead:       fleetOnly,
		})
		if len(rows) != 1 || rows[0].ProfileCount != 0 || !rows[0].ProfilesPartial || rows[0].Delivery == nil || rows[0].Delivery.Bucket != DeliveryBucketUnknown || !rows[0].Partial {
			t.Fatalf("unread row = %+v", rows)
		}
	})

	t.Run("unread namespace with one matching ClusterProfile reports unknown bucket and unread count", func(t *testing.T) {
		unread := clusters[0].DeepCopy()
		unread.SetNamespace("unread")
		unread.SetName("unknown")
		matchCP := cps[0].DeepCopy()
		_ = unstructured.SetNestedSlice(matchCP.Object, []any{
			map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "unread", "name": "unknown"},
		}, "status", "matchingClusters")
		rows := buildClusterRows(clusterRowsInput{
			ClusterProfiles:     []*unstructured.Unstructured{matchCP},
			SveltosClusters:     []*unstructured.Unstructured{unread},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        fleetOnly,
			SummariesRead:       fleetOnly,
		})
		if len(rows) != 1 || rows[0].ProfileCount != 1 || !rows[0].ProfilesPartial || rows[0].Delivery == nil || rows[0].Delivery.Bucket != DeliveryBucketUnknown || rows[0].Delivery.Counts.Total != 1 {
			t.Fatalf("unread matched row = %+v", rows)
		}
	})

	t.Run("partial ClusterProfiles marks delivery rollup lowerBound", func(t *testing.T) {
		rows := buildClusterRows(clusterRowsInput{
			ClusterProfiles:     cps,
			Profiles:            ps,
			Summaries:           summaries,
			SveltosClusters:     []*unstructured.Unstructured{clusters[0]},
			ClusterProfilesRead: noneRead,
			ProfilesRead:        fleetOnly,
			SummariesRead:       fleetOnly,
		})
		if len(rows) == 0 || rows[0].Delivery == nil || rows[0].Delivery.Certainty != DeliveryCertaintyLowerBound || rows[0].Delivery.Counts.Failed != 3 {
			t.Fatalf("partial clusterProfiles delivery = %+v", rows)
		}
	})

	t.Run("complete profile reads with zero targets show noTargets despite missing summaries", func(t *testing.T) {
		rows := buildClusterRows(clusterRowsInput{
			SveltosClusters:     []*unstructured.Unstructured{clusters[0]},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        fleetOnly,
			SummariesRead:       noneRead,
		})
		if len(rows) != 1 || rows[0].ProfileCount != 0 || rows[0].ProfilesPartial || rows[0].Partial || rows[0].Delivery == nil || rows[0].Delivery.Bucket != DeliveryBucketNoTargets {
			t.Fatalf("zero-target complete profiles row = %+v", rows)
		}
		wire, err := json.Marshal(rows[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(wire), `"profileCount":0`) || !strings.Contains(string(wire), `"profilesPartial":false`) {
			t.Fatalf("zero-target complete profiles row must encode both facts: %s", wire)
		}
	})

	t.Run("uncapped ScopeRead covers >64 namespaces accurately", func(t *testing.T) {
		covered := make(map[string]bool, 70)
		for i := range 70 {
			covered[fmt.Sprintf("ns-%02d", i)] = true
		}
		sc := clusters[0].DeepCopy()
		sc.SetNamespace("ns-69")
		sc.SetName("late")
		rows := buildClusterRows(clusterRowsInput{
			SveltosClusters:     []*unstructured.Unstructured{sc},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        ScopeRead{Covers: func(ns string) bool { return covered[ns] }},
			SummariesRead:       ScopeRead{Covers: func(ns string) bool { return covered[ns] }},
		})
		if len(rows) != 1 || rows[0].ProfilesPartial || rows[0].Delivery == nil || rows[0].Delivery.Bucket != DeliveryBucketNoTargets {
			t.Fatalf("uncapped >64ns row = %+v, want complete with noTargets", rows)
		}
	})
}

func TestBuildClusterRowsCAPICollisionSortingAndMissingRegistrations(t *testing.T) {
	cps, _, summaries, clusters := loadFixture(t, "sveltos-v1.18-eks.json")
	allNS := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}

	t.Run("keeps colliding CAPI and Sveltos targets separate and sorts disconnected first", func(t *testing.T) {
		spokeA := clusters[0].DeepCopy()
		broken := clusters[1].DeepCopy()
		_ = unstructured.SetNestedMap(broken.Object, map[string]any{
			"ready":            false,
			"connectionStatus": "Down",
			"failureMessage":   "API unreachable",
		}, "status")

		capiProfile := cps[0].DeepCopy()
		_ = unstructured.SetNestedSlice(capiProfile.Object, []any{
			map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "spoke-a"},
		}, "status", "matchingClusters")

		rows := buildClusterRows(clusterRowsInput{
			ClusterProfiles:     []*unstructured.Unstructured{capiProfile},
			Summaries:           summaries,
			SveltosClusters:     []*unstructured.Unstructured{spokeA, broken},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        allNS,
			SummariesRead:       allNS,
		})
		if len(rows) != 3 {
			t.Fatalf("len(rows) = %d, want 3: %+v", len(rows), rows)
		}
		want := []struct {
			kind       string
			name       string
			profiles   int
			registered bool
		}{
			{"SveltosCluster", "spoke-b", 0, true},
			{"Cluster", "spoke-a", 1, false},
			{"SveltosCluster", "spoke-a", 0, true},
		}
		for i, w := range want {
			if rows[i].Ref.Kind != w.kind || rows[i].Ref.Name != w.name || rows[i].ProfileCount != w.profiles || rows[i].Registered != w.registered {
				t.Fatalf("row[%d] = %+v, want %+v", i, rows[i], w)
			}
		}
		if !rows[0].Disconnected || rows[0].Reason != "API unreachable" {
			t.Fatalf("broken row = %+v", rows[0])
		}
		if rows[1].Disconnected || rows[1].Ready != nil {
			t.Fatalf("CAPI row should have unknown connection: %+v", rows[1])
		}
	})

	t.Run("keeps readable profile targets without a SveltosCluster registration", func(t *testing.T) {
		reg := clusters[0].DeepCopy()
		cp := cps[0].DeepCopy()
		_ = unstructured.SetNestedSlice(cp.Object, []any{
			map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "unread", "name": "missing"},
		}, "status", "matchingClusters")

		rows := buildClusterRows(clusterRowsInput{
			ClusterProfiles:     []*unstructured.Unstructured{cp},
			SveltosClusters:     []*unstructured.Unstructured{reg},
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        allNS,
			SummariesRead:       allNS,
		})
		if len(rows) != 2 {
			t.Fatalf("len(rows) = %d, want 2", len(rows))
		}
		var foundMissing, foundReg *RegistrationRow
		for i := range rows {
			switch rows[i].Ref.Name {
			case "missing":
				foundMissing = &rows[i]
			case "spoke-a":
				foundReg = &rows[i]
			}
		}
		if foundMissing == nil || foundMissing.Registered || foundMissing.ProfileCount != 1 || foundMissing.Ready != nil {
			t.Fatalf("missing row = %+v", foundMissing)
		}
		if foundReg == nil || !foundReg.Registered || foundReg.ProfileCount != 1 {
			t.Fatalf("registered row = %+v", foundReg)
		}
	})
}

func TestBuildClusterDetailBudgetTruncationAndCAPI(t *testing.T) {
	allNS := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}
	target := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}

	t.Run("caps excessive labels with envelopeTruncated and packs profiles within byte budget", func(t *testing.T) {
		labels := make(map[string]any, maxEnvelopeLabels+10)
		for i := range maxEnvelopeLabels + 10 {
			labels[fmt.Sprintf("k-%03d", i)] = "val"
		}
		sc := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": labels},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		var manyCPs []*unstructured.Unstructured
		for i := range 80 {
			cp := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("profile-%03d", i), "uid": fmt.Sprintf("uid-%03d", i)},
				"spec":       map[string]any{"syncMode": "Continuous"},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					},
				},
			}}
			manyCPs = append(manyCPs, cp)
		}

		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "ctx",
			Target:              target,
			Registration:        sc,
			ClusterProfiles:     manyCPs,
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        allNS,
			SummariesRead:       allNS,
			ByteBudget:          minByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > minByteBudget {
			t.Fatalf("wire size = %d, exceeds budget %d", len(wire), minByteBudget)
		}
		if len(detail.Registration.Labels) != maxEnvelopeLabels {
			t.Fatalf("labels len = %d, want %d", len(detail.Registration.Labels), maxEnvelopeLabels)
		}
		if len(detail.EnvelopeTruncated) != 1 || detail.EnvelopeTruncated[0] != "registration.labels" {
			t.Fatalf("envelopeTruncated = %v", detail.EnvelopeTruncated)
		}
		if !detail.Profiles.Truncated() || !detail.Partial || detail.Profiles.Total != 80 || len(detail.Profiles.Items) == 0 || len(detail.Profiles.Items) >= 80 {
			t.Fatalf("truncation metadata = truncated:%v partial:%v total:%d packed:%d",
				detail.Profiles.Truncated(), detail.Partial, detail.Profiles.Total, len(detail.Profiles.Items))
		}
	})

	t.Run("oversized required coverage returns ErrDetailTooLarge", func(t *testing.T) {
		names := make([]string, 200)
		for i := range names {
			names[i] = fmt.Sprintf("very-long-namespace-name-%04d", i)
		}
		_, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "ctx",
			Target:              target,
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        allNS,
			SummariesRead:       allNS,
			Coverage: map[string]*resourceapi.Coverage{
				"clustersummaries": {
					Status: resourceapi.CoveragePartial,
					Scope:  resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: &resourceapi.NameSet{Count: len(names), Names: names}},
					Gaps:   []resourceapi.Gap{{Code: readreason.UserForbidden, Namespaces: &resourceapi.NameSet{Count: len(names), Names: names}}},
				},
			},
			ByteBudget: minByteBudget,
		})
		if !errors.Is(err, ErrDetailTooLarge) {
			t.Fatalf("expected ErrDetailTooLarge, got %v", err)
		}
	})

	t.Run("CAPI Cluster registration preserves labels and pause without fabricating Sveltos connection", func(t *testing.T) {
		capi := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": CAPIGroup + "/v1beta1",
			"kind":       "Cluster",
			"metadata": map[string]any{
				"name":        "workload-1",
				"namespace":   "fleet",
				"uid":         "capi-uid-1",
				"labels":      map[string]any{"env": "prod"},
				"annotations": map[string]any{CAPIPauseAnnotation: "true"},
			},
		}}
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "ctx",
			Target:              Ref{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "workload-1"},
			Registration:        capi,
			ClusterProfilesRead: cpComplete,
			ProfilesRead:        allNS,
			SummariesRead:       allNS,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail(capi): %v", err)
		}
		if detail.Registration.Registered || detail.Registration.Ready != nil || detail.Registration.Disconnected {
			t.Fatalf("CAPI connection should remain unknown: %+v", detail.Registration)
		}
		if !detail.Registration.Paused || detail.Registration.Labels["env"] != "prod" || detail.Registration.Ref.UID != "capi-uid-1" {
			t.Fatalf("CAPI metadata not preserved: %+v", detail.Registration)
		}
		if detail.Profiles.Items == nil || len(detail.Profiles.Items) != 0 || detail.Registration.Delivery == nil || detail.Registration.Delivery.Bucket != DeliveryBucketNoTargets {
			t.Fatalf("CAPI empty profiles = %+v", detail)
		}
	})
}

func TestBuildClusterRowsAndDetailUnevaluatedPausedProfiles(t *testing.T) {
	allNS := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}

	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "uid": "uid-sc"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	pausedCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata": map[string]any{
			"name":        "paused-cp",
			"uid":         "uid-pcp",
			"annotations": map[string]any{PauseAnnotation: "true"},
		},
		"spec": map[string]any{"syncMode": "Continuous"},
	}}
	pausedSameNS := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "Profile",
		"metadata": map[string]any{
			"name":        "paused-fleet",
			"namespace":   "fleet",
			"uid":         "uid-pf",
			"annotations": map[string]any{PauseAnnotation: "true"},
		},
		"spec": map[string]any{"syncMode": "Continuous"},
	}}
	pausedOtherNS := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "Profile",
		"metadata": map[string]any{
			"name":        "paused-other",
			"namespace":   "other",
			"uid":         "uid-po",
			"annotations": map[string]any{PauseAnnotation: "true"},
		},
		"spec": map[string]any{"syncMode": "Continuous"},
	}}

	rows := buildClusterRows(clusterRowsInput{
		ClusterProfiles:     []*unstructured.Unstructured{pausedCP},
		Profiles:            []*unstructured.Unstructured{pausedSameNS, pausedOtherNS},
		SveltosClusters:     []*unstructured.Unstructured{sc},
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].UnevaluatedProfiles != 2 {
		t.Fatalf("UnevaluatedProfiles = %d, want 2 (1 ClusterProfile + 1 same-ns Profile)", rows[0].UnevaluatedProfiles)
	}
	if rows[0].Delivery == nil || rows[0].Delivery.Bucket != DeliveryBucketPaused || rows[0].Delivery.Certainty != DeliveryCertaintyUnknown {
		t.Fatalf("Delivery = %+v, want paused/partial/unknown for paused unevaluated profiles", rows[0].Delivery)
	}

	singleRows := buildClusterRows(clusterRowsInput{
		ClusterProfiles:     []*unstructured.Unstructured{pausedCP},
		SveltosClusters:     []*unstructured.Unstructured{sc},
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if singleRows[0].UnevaluatedProfiles != 1 || singleRows[0].Delivery == nil || singleRows[0].Delivery.Bucket != DeliveryBucketPaused {
		t.Fatalf("single paused row = %+v", singleRows[0])
	}

	detail, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "ctx",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		RegistrationState:   RegistrationUnreadable,
		ClusterProfiles:     []*unstructured.Unstructured{pausedCP},
		Profiles:            []*unstructured.Unstructured{pausedSameNS, pausedOtherNS},
		ClusterProfilesRead: cpComplete,
		ProfilesRead:        allNS,
		SummariesRead:       allNS,
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail: %v", err)
	}
	if detail.Registration.RegistrationState != RegistrationUnreadable {
		t.Fatalf("RegistrationState = %q, want %q", detail.Registration.RegistrationState, RegistrationUnreadable)
	}
	if detail.Registration.UnevaluatedProfiles != 2 || detail.Registration.Delivery == nil || detail.Registration.Delivery.Bucket != DeliveryBucketPaused {
		t.Fatalf("detail registration = %+v", detail.Registration)
	}
}

func TestBuildOverviewRegistrationBudgetShare(t *testing.T) {
	allNS := ScopeRead{Complete: true, Covers: func(ns string) bool { return ns != "" }}
	cpComplete := ScopeRead{Complete: true, ClusterComplete: true}

	manyCPs := make([]*unstructured.Unstructured, 40)
	for i := range manyCPs {
		manyCPs[i] = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata": map[string]any{
				"name":   fmt.Sprintf("profile-%03d", i),
				"uid":    fmt.Sprintf("uid-cp-%03d", i),
				"labels": map[string]any{"description": strings.Repeat("p", 300)},
			},
			"spec": map[string]any{"syncMode": "Continuous"},
		}}
	}
	manySCs := make([]*unstructured.Unstructured, 30)
	for i := range manySCs {
		manySCs[i] = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata": map[string]any{
				"name":      fmt.Sprintf("spoke-%03d", i),
				"namespace": "fleet",
				"uid":       fmt.Sprintf("uid-sc-%03d", i),
				"labels":    map[string]any{"note": strings.Repeat("r", 250)},
			},
			"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
	}

	budget := 8 * 1024
	ov, err := BuildOverview(OverviewInput{
		Context:              "ctx",
		Installed:            new(true),
		ClusterProfiles:      manyCPs,
		SveltosClusters:      manySCs,
		ClusterProfilesRead:  cpComplete,
		ProfilesRead:         allNS,
		SummariesRead:        allNS,
		SveltosClustersRead:  allNS,
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ByteBudget:           budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire)+1 > budget {
		t.Fatalf("overview JSON + newline = %d bytes, exceeds budget %d", len(wire)+1, budget)
	}
	if !(ov.Profiles.Truncated() || ov.Registrations.Truncated()) || !ov.Registrations.Truncated() || !ov.Partial {
		t.Fatalf("expected both profiles and registrations truncated: truncated=%v regsTruncated=%v partial=%v", (ov.Profiles.Truncated() || ov.Registrations.Truncated()), ov.Registrations.Truncated(), ov.Partial)
	}
	if len(ov.Profiles.Items) == 0 || len(ov.Profiles.Items) >= len(manyCPs) {
		t.Fatalf("profiles packed = %d of %d, want partial non-zero share", len(ov.Profiles.Items), len(manyCPs))
	}
	if len(ov.Registrations.Items) == 0 || len(ov.Registrations.Items) >= len(manySCs) || ov.Registrations.Items == nil || ov.Registrations.Total != len(manySCs) {
		t.Fatalf("registrations packed = %d (page %+v), want partial non-zero share out of %d", len(ov.Registrations.Items), ov.Registrations.Items, len(manySCs))
	}

	// Few registrations with huge profiles: registrations keep 100% of rows while profiles truncate.
	ovFewRegs, err := BuildOverview(OverviewInput{
		Context:              "ctx",
		Installed:            new(true),
		ClusterProfiles:      manyCPs,
		SveltosClusters:      manySCs[:2],
		ClusterProfilesRead:  cpComplete,
		ProfilesRead:         allNS,
		SummariesRead:        allNS,
		SveltosClustersRead:  allNS,
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ByteBudget:           budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ovFewRegs.Registrations.Items) != 2 || ovFewRegs.Registrations.Truncated() || !(ovFewRegs.Profiles.Truncated() || ovFewRegs.Registrations.Truncated()) {
		t.Fatalf("few registrations should not be truncated when profiles overflow: regs=%d regsTruncated=%v truncated=%v",
			len(ovFewRegs.Registrations.Items), ovFewRegs.Registrations.Truncated(), (ovFewRegs.Profiles.Truncated() || ovFewRegs.Registrations.Truncated()))
	}

	// An oversized first registration row is skipped so later rows still pack while setting RegistrationsTruncated.
	hugeLabels := map[string]any{}
	for i := range 30 {
		hugeLabels[fmt.Sprintf("label-%02d", i)] = strings.Repeat("v", 200)
	}
	hugeDisconnected := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "huge-first", "namespace": "fleet", "uid": "uid-huge", "labels": hugeLabels},
		"status":     map[string]any{"ready": false, "connectionStatus": "Down"},
	}}
	smallLaterA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "small-a", "namespace": "fleet", "uid": "uid-sa"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	smallLaterB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "small-b", "namespace": "fleet", "uid": "uid-sb"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	// When the first registration itself exceeds the page budget, contiguous-prefix
	// packing must fail explicitly with ErrDetailTooLarge rather than skipping it
	// and repeating later rows on subsequent pages.
	_, err = BuildOverview(OverviewInput{
		Context:              "ctx",
		Installed:            new(true),
		ClusterProfiles:      manyCPs,
		SveltosClusters:      []*unstructured.Unstructured{hugeDisconnected, smallLaterA, smallLaterB},
		ClusterProfilesRead:  cpComplete,
		ProfilesRead:         allNS,
		SummariesRead:        allNS,
		SveltosClustersRead:  allNS,
		IncludeProfiles:      true,
		IncludeRegistrations: true,
		ByteBudget:           4096,
	})
	if !errors.Is(err, ErrDetailTooLarge) {
		t.Fatalf("BuildOverview with oversized first registration err = %v, want ErrDetailTooLarge", err)
	}

	// Envelope alone exceeding the budget (including the trailing newline) returns ErrDetailTooLarge.
	envInput := OverviewInput{
		Context:         "ctx-envelope",
		Installed:       new(true),
		IncludeProfiles: true,
	}
	unboundedEnv, err := BuildOverview(envInput)
	if err != nil {
		t.Fatal(err)
	}
	envWire, err := json.Marshal(unboundedEnv)
	if err != nil {
		t.Fatal(err)
	}
	// Exact len(envWire) leaves zero room for the writer's trailing newline -> ErrDetailTooLarge.
	envInput.ByteBudget = len(envWire)
	if _, err := BuildOverview(envInput); !errors.Is(err, ErrDetailTooLarge) {
		t.Fatalf("envelope equal to budget without newline room: err = %v, want ErrDetailTooLarge", err)
	}
	// len(envWire)+1 fits the envelope plus the trailing newline.
	envInput.ByteBudget = len(envWire) + 1
	if _, err := BuildOverview(envInput); err != nil {
		t.Fatalf("envelope + newline exact fit: unexpected err = %v", err)
	}
}

func TestReadRegistrationRedactsConnectionStatusAndVersion(t *testing.T) {
	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-sec", "namespace": "fleet"},
		"status": map[string]any{
			"ready":            false,
			"connectionStatus": "Down token=secret-conn",
			"version":          "v1.31.1-token=secret-ver",
			"failureMessage":   "password=secret-msg",
		},
	}}
	redact := func(s string) string {
		s = strings.ReplaceAll(s, "secret-conn", "[REDACTED]")
		s = strings.ReplaceAll(s, "secret-ver", "[REDACTED]")
		s = strings.ReplaceAll(s, "secret-msg", "[REDACTED]")
		return s
	}
	facts := DescribeObjectRedacted(sc, redact)
	if facts == nil || facts.Cluster == nil {
		t.Fatal("expected cluster facts")
	}
	if strings.Contains(facts.Cluster.ConnectionStatus, "secret-conn") || !strings.Contains(facts.Cluster.ConnectionStatus, "[REDACTED]") {
		t.Fatalf("ConnectionStatus not redacted: %q", facts.Cluster.ConnectionStatus)
	}
	if strings.Contains(facts.Cluster.KubernetesVersion, "secret-ver") || !strings.Contains(facts.Cluster.KubernetesVersion, "[REDACTED]") {
		t.Fatalf("KubernetesVersion not redacted: %q", facts.Cluster.KubernetesVersion)
	}
	if strings.Contains(facts.Cluster.Reason, "secret-msg") || !strings.Contains(facts.Cluster.Reason, "[REDACTED]") {
		t.Fatalf("FailureMessage not redacted: %q", facts.Cluster.Reason)
	}
}
