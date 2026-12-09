package sveltos

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func profileTargetsDigestForTest(p *unstructured.Unstructured) string {
	return ReadDeliveryWithOptions(p, nil, ScopeRead{}, DeliveryOptions{}).TargetsDigest
}

func makeProfileWithMatching(kind, ns, name, uid string, matching []any) *unstructured.Unstructured {
	meta := map[string]any{
		"name": name,
		"uid":  uid,
	}
	if ns != "" {
		meta["namespace"] = ns
	}
	obj := map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       kind,
		"metadata":   meta,
		"spec":       map[string]any{"syncMode": "Continuous"},
	}
	if matching != nil {
		obj["status"] = map[string]any{"matchingClusters": matching}
	}
	return &unstructured.Unstructured{Object: obj}
}

func assertValidHexDigest(t *testing.T, digest string) {
	t.Helper()
	if len(digest) < 16 {
		t.Fatalf("digest %q too short (len=%d, want >= 16)", digest, len(digest))
	}
	if _, err := hex.DecodeString(digest); err != nil {
		t.Fatalf("digest %q is not valid hex: %v", digest, err)
	}
}

func TestTargetsDigestEmptySet(t *testing.T) {
	dNil := TargetsDigest(nil)
	dEmpty := TargetsDigest([]ClusterRef{})
	dBlank := TargetsDigest([]ClusterRef{{}})

	assertValidHexDigest(t, dNil)
	if dNil != dEmpty {
		t.Fatalf("nil digest %q != empty slice digest %q", dNil, dEmpty)
	}
	if dNil != dBlank {
		t.Fatalf("nil digest %q != blank ref digest %q", dNil, dBlank)
	}

	pAbsent := makeProfileWithMatching("ClusterProfile", "", "p-absent", "uid-absent", nil)
	pEmpty := makeProfileWithMatching("ClusterProfile", "", "p-empty", "uid-empty", []any{})

	ov, err := BuildOverview(OverviewInput{
		Context:         "mgmt",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{pAbsent, pEmpty},
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	if len(ov.Profiles) != 2 {
		t.Fatalf("profiles = %d, want 2", len(ov.Profiles))
	}
	for _, po := range ov.Profiles {
		if po.Delivery.Counts.Total != 0 {
			t.Fatalf("%s Delivery.Counts.Total = %d, want 0", po.Name, po.Delivery.Counts.Total)
		}
	}
}

func TestTargetsDigestOrderIndependence(t *testing.T) {
	a := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a", UID: "u-a"}
	b := ClusterRef{Group: CAPIGroup, Kind: "Cluster", Namespace: "capi", Name: "workload-1", UID: "u-b"}
	c := ClusterRef{Group: "", Kind: "ConfigMap", Namespace: "default", Name: "ref-c"}

	d1 := TargetsDigest([]ClusterRef{a, b, c})
	d2 := TargetsDigest([]ClusterRef{c, a, b})
	d3 := TargetsDigest([]ClusterRef{b, c, a})

	assertValidHexDigest(t, d1)
	if d1 != d2 || d1 != d3 {
		t.Fatalf("order changed digest: %q vs %q vs %q", d1, d2, d3)
	}

	rawA := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "u-a"}
	rawB := map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "capi", "name": "workload-1", "uid": "u-b"}
	rawC := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "namespace": "default", "name": "ref-c"}

	p1 := makeProfileWithMatching("ClusterProfile", "", "p1", "uid-1", []any{rawA, rawB, rawC})
	p2 := makeProfileWithMatching("ClusterProfile", "", "p2", "uid-2", []any{rawC, rawB, rawA})

	ov, err := BuildOverview(OverviewInput{
		Context:         "mgmt",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{p1, p2},
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	if d1 != profileTargetsDigestForTest(p1) || d1 != profileTargetsDigestForTest(p2) {
		t.Fatalf("matchingClusters digests = (%q, %q), want %q", profileTargetsDigestForTest(p1), profileTargetsDigestForTest(p2), d1)
	}
	if len(ov.Profiles) != 2 || ov.Profiles[0].Delivery.Counts.Total != 3 || ov.Profiles[1].Delivery.Counts.Total != 3 {
		t.Fatalf("overview profiles = %+v, want 2 profiles with 3 targets each", ov.Profiles)
	}
}

func TestTargetsDigestDedupe(t *testing.T) {
	ref := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a", UID: "u-1"}
	refDiffUID := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a", UID: "u-2"}
	refWithVer := ClusterRef{Group: ClusterGroup + "/v1beta1", Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}

	single := TargetsDigest([]ClusterRef{ref})
	duped := TargetsDigest([]ClusterRef{ref, refDiffUID, refWithVer})
	if single != duped {
		t.Fatalf("duplicate refs changed digest: single=%q duped=%q", single, duped)
	}

	pDup := makeProfileWithMatching("ClusterProfile", "", "p-dup", "uid-dup", []any{
		map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "capi", "name": "wl-1", "uid": "u1"},
		map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "capi", "name": "wl-1", "uid": "u2"},
	})
	pClean := makeProfileWithMatching("ClusterProfile", "", "p-clean", "uid-clean", []any{
		map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "capi", "name": "wl-1"},
	})

	ov, err := BuildOverview(OverviewInput{
		Context:         "mgmt",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{pDup, pClean},
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	byName := map[string]ProfileOverview{}
	for _, po := range ov.Profiles {
		byName[po.Name] = po
	}
	if byName["p-dup"].Delivery.Counts.Total != 1 {
		t.Fatalf("p-dup Delivery.Counts.Total = %d, want 1", byName["p-dup"].Delivery.Counts.Total)
	}
	if profileTargetsDigestForTest(pDup) != profileTargetsDigestForTest(pClean) {
		t.Fatalf("deduped profile digest mismatch: dup=%q clean=%q", profileTargetsDigestForTest(pDup), profileTargetsDigestForTest(pClean))
	}
}

func TestTargetsDigestGroupNormalization(t *testing.T) {
	pCore := makeProfileWithMatching("ClusterProfile", "", "p-core", "uid-core", []any{
		map[string]any{"apiVersion": "v1", "kind": "Cluster", "namespace": "fleet", "name": "shared"},
	})
	pSveltosV1Alpha := makeProfileWithMatching("ClusterProfile", "", "p-sv-a", "uid-sv-a", []any{
		map[string]any{"apiVersion": ClusterGroup + "/v1alpha1", "kind": "Cluster", "namespace": "fleet", "name": "shared"},
	})
	pSveltosV1Beta := makeProfileWithMatching("ClusterProfile", "", "p-sv-b", "uid-sv-b", []any{
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "shared"},
	})
	pCAPIV1Beta1 := makeProfileWithMatching("ClusterProfile", "", "p-capi-1", "uid-capi-1", []any{
		map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "shared"},
	})
	pCAPIV1Beta2 := makeProfileWithMatching("ClusterProfile", "", "p-capi-2", "uid-capi-2", []any{
		map[string]any{"apiVersion": CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "shared"},
	})

	ov, err := BuildOverview(OverviewInput{
		Context:         "mgmt",
		Installed:       true,
		ClusterProfiles: []*unstructured.Unstructured{pCore, pSveltosV1Alpha, pSveltosV1Beta, pCAPIV1Beta1, pCAPIV1Beta2},
		IncludeProfiles: true,
	})
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	got := map[string]string{
		"p-core":   profileTargetsDigestForTest(pCore),
		"p-sv-a":   profileTargetsDigestForTest(pSveltosV1Alpha),
		"p-sv-b":   profileTargetsDigestForTest(pSveltosV1Beta),
		"p-capi-1": profileTargetsDigestForTest(pCAPIV1Beta1),
		"p-capi-2": profileTargetsDigestForTest(pCAPIV1Beta2),
	}
	_ = ov

	wantCore := TargetsDigest([]ClusterRef{{Group: "", Kind: "Cluster", Namespace: "fleet", Name: "shared"}})
	wantSveltos := TargetsDigest([]ClusterRef{{Group: ClusterGroup, Kind: "Cluster", Namespace: "fleet", Name: "shared"}})
	wantCAPI := TargetsDigest([]ClusterRef{{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "shared"}})

	if got["p-core"] != wantCore {
		t.Fatalf("core digest = %q, want %q", got["p-core"], wantCore)
	}
	if got["p-sv-a"] != wantSveltos || got["p-sv-b"] != wantSveltos {
		t.Fatalf("sveltos digests = (%q, %q), want %q", got["p-sv-a"], got["p-sv-b"], wantSveltos)
	}
	if got["p-capi-1"] != wantCAPI || got["p-capi-2"] != wantCAPI {
		t.Fatalf("capi digests = (%q, %q), want %q", got["p-capi-1"], got["p-capi-2"], wantCAPI)
	}
	if wantCore == wantSveltos || wantCore == wantCAPI || wantSveltos == wantCAPI {
		t.Fatalf("expected distinct digests across core (%q), sveltos (%q), capi (%q)", wantCore, wantSveltos, wantCAPI)
	}
}

func TestTargetsDigestOverviewAndDetailMatch(t *testing.T) {
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "spoke-a", "uid": "uid-sc-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cp := makeProfileWithMatching("ClusterProfile", "", "platform-core", "uid-cp", []any{
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
		map[string]any{"apiVersion": CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "capi", "name": "workload-1"},
	})
	nsProf := makeProfileWithMatching("Profile", "fleet", "team-app", "uid-p", []any{
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
		map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
	})
	cfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata":   map[string]any{"namespace": "fleet", "name": "sveltos--spoke-a"},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "platform-core",
					"features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "default", "name": "web"},
							},
						},
					},
				},
			},
		},
	}}

	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	ov, err := BuildOverview(OverviewInput{
		Context:             "mgmt",
		Installed:           true,
		ClusterProfiles:     []*unstructured.Unstructured{cp},
		Profiles:            []*unstructured.Unstructured{nsProf},
		SveltosClusters:     []*unstructured.Unstructured{spokeA},
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeProfiles:     true,
	})
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	ovDigest := map[string]string{
		"ClusterProfile//platform-core": profileTargetsDigestForTest(cp),
		"Profile/fleet/team-app":        profileTargetsDigestForTest(nsProf),
	}
	for k, d := range ovDigest {
		assertValidHexDigest(t, d)
		_ = k
	}

	cpDetail, err := BuildProfileDetail(ProfileDetailInput{
		Context:         "mgmt",
		Profile:         cp,
		SummariesRead:   allRead,
		SveltosClusters: []*unstructured.Unstructured{spokeA},
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail: %v", err)
	}
	if cpDetail.Delivery.Counts.Total != 2 {
		t.Fatalf("ProfileDetail.Delivery.Counts.Total = %d, want 2", cpDetail.Delivery.Counts.Total)
	}

	for _, includeApplied := range []bool{false, true} {
		cd, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "mgmt",
			Target:              ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:        spokeA,
			ClusterProfiles:     []*unstructured.Unstructured{cp},
			Profiles:            []*unstructured.Unstructured{nsProf},
			ClusterProfilesRead: allRead,
			ProfilesRead:        allRead,
			SummariesRead:       allRead,
			IncludeApplied:      includeApplied,
			Configuration:       cfg,
			ConfigurationRead:   allRead,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail(includeApplied=%v): %v", includeApplied, err)
		}
		if len(cd.Profiles) != 2 {
			t.Fatalf("includeApplied=%v: profiles = %d, want 2", includeApplied, len(cd.Profiles))
		}
		for _, p := range cd.Profiles {
			key := p.Kind + "/" + p.Namespace + "/" + p.Name
			if p.ProfileTargetsDigest != ovDigest[key] {
				t.Fatalf("includeApplied=%v %s ProfileTargetsDigest = %q, want overview %q", includeApplied, key, p.ProfileTargetsDigest, ovDigest[key])
			}
		}

		// Verify wire JSON names.
		rawCD, err := json.Marshal(cd)
		if err != nil {
			t.Fatalf("marshal ClusterDetail: %v", err)
		}
		var wireCD struct {
			Profiles []map[string]any `json:"profiles"`
		}
		if err := json.Unmarshal(rawCD, &wireCD); err != nil {
			t.Fatalf("unmarshal ClusterDetail: %v", err)
		}
		for _, wp := range wireCD.Profiles {
			if got, _ := wp["profileTargetsDigest"].(string); got == "" {
				t.Fatalf("includeApplied=%v missing json key profileTargetsDigest on %+v", includeApplied, wp)
			}
		}
	}

	// Verify overview omits legacy targetsDigest wire key and zero ClusterProfileTargeting omits profileTargetsDigest.
	rawOV, err := json.Marshal(ov)
	if err != nil {
		t.Fatalf("marshal Overview: %v", err)
	}
	var wireOV struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rawOV, &wireOV); err != nil {
		t.Fatalf("unmarshal Overview: %v", err)
	}
	for _, wp := range wireOV.Profiles {
		if _, present := wp["targetsDigest"]; present {
			t.Fatalf("unexpected legacy json key targetsDigest on %+v", wp)
		}
	}
	zeroCPT, _ := json.Marshal(ClusterProfileTargeting{})
	var mCPT map[string]any
	_ = json.Unmarshal(zeroCPT, &mCPT)
	if _, present := mCPT["profileTargetsDigest"]; present {
		t.Fatalf("expected profileTargetsDigest omitted on zero ClusterProfileTargeting")
	}
}

func TestTargetsDigestMembershipChange(t *testing.T) {
	a := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	b := ClusterRef{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}

	dEmpty := TargetsDigest(nil)
	dA := TargetsDigest([]ClusterRef{a})
	dAB := TargetsDigest([]ClusterRef{a, b})
	dB := TargetsDigest([]ClusterRef{b})
	dOtherNS := TargetsDigest([]ClusterRef{{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "other", Name: "spoke-a"}})
	dOtherKind := TargetsDigest([]ClusterRef{{Group: ClusterGroup, Kind: "Cluster", Namespace: "fleet", Name: "spoke-a"}})

	digests := map[string]string{
		"empty":     dEmpty,
		"a":         dA,
		"a+b":       dAB,
		"b":         dB,
		"other-ns":  dOtherNS,
		"otherKind": dOtherKind,
	}
	seen := map[string]string{}
	for label, d := range digests {
		assertValidHexDigest(t, d)
		if prev, dup := seen[d]; dup {
			t.Fatalf("collision between %s and %s: %q", prev, label, d)
		}
		seen[d] = label
	}
}
