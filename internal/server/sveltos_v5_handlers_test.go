package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func seedV5RunningExampleObjects() []runtime.Object {
	prodRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"}
	edgeRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "edge-pull"}
	stagingRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "staging-onprem"}

	mkSC := func(name, uid string) runtime.Object {
		u := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", name, map[string]any{}, map[string]any{
			"ready": true, "connectionStatus": "Healthy", "version": "v1.31.2",
		})
		u.SetUID(types.UID(uid))
		return u
	}

	cpPod := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo",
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
	cpPod.SetUID("cp-pod-1")

	sumPodStaging := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "podinfo-sveltos-staging-onprem",
		map[string]any{
			"clusterNamespace": "fleet",
			"clusterName":      "staging-onprem",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":  "ContinuousWithDriftDetection",
				"maxUpdate": "1",
			},
		},
		map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "helm upgrade failed"},
			},
		},
	)
	sumPodStaging.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1",
	}})

	sumPodProd := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "podinfo-sveltos-prod-eks",
		map[string]any{
			"clusterNamespace": "fleet",
			"clusterName":      "prod-eks",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":  "ContinuousWithDriftDetection",
				"maxUpdate": "1",
				"helmCharts": []any{
					map[string]any{"repositoryURL": "https://stefanprodan.github.io/podinfo", "chartName": "podinfo/podinfo", "chartVersion": "6.7.0"},
				},
			},
		},
		map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-06T11:00:00Z"},
			},
		},
	)
	sumPodProd.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1",
	}})

	cpCert := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cert-manager",
		map[string]any{"syncMode": "Continuous"},
		map[string]any{"matchingClusters": []any{prodRef, stagingRef}},
	)
	cpCert.SetUID("cp-cm-1")

	sumCertProd := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "cert-manager-sveltos-prod-eks",
		map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "prod-eks",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "Continuous"},
		},
		map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
		},
	)
	sumCertProd.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "cert-manager", UID: "cp-cm-1",
	}})

	return []runtime.Object{
		mkSC("prod-eks", "sc-prod-1"),
		mkSC("edge-pull", "sc-edge-1"),
		mkSC("staging-onprem", "sc-stg-1"),
		cpPod, sumPodStaging, sumPodProd,
		cpCert, sumCertProd,
	}
}

func TestSveltosV5OverviewPostAndBounds(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), seedV5RunningExampleObjects()...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// GET ?targets= must be rejected with 400.
	wGet := serveSveltosGet(handler, "/api/sveltos/overview?targets=sveltos/fleet/prod-eks", "", "", "same-origin")
	if wGet.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/sveltos/overview?targets= status = %d %s, want 400", wGet.Code, wGet.Body.String())
	}

	// POST with empty targets[] must be rejected with 400.
	wEmpty := serveSveltosPost(handler, "/api/sveltos/overview", `{"include":["profiles"],"targets":[]}`, "", "", "same-origin")
	if wEmpty.Code != http.StatusBadRequest {
		t.Fatalf("POST empty targets status = %d %s, want 400", wEmpty.Code, wEmpty.Body.String())
	}

	// POST scoped to prod-eks returns Go-derived DeliveryRollup + profileContext.
	wScoped := serveSveltosPost(handler, "/api/sveltos/overview",
		`{"include":["profiles"],"targets":["sveltos/fleet/prod-eks"],"profilesPage":{"limit":1}}`, "", "", "same-origin")
	if wScoped.Code != http.StatusOK {
		t.Fatalf("POST scoped overview status = %d %s", wScoped.Code, wScoped.Body.String())
	}
	var page1 sveltos.Overview
	if err := json.Unmarshal(wScoped.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Profiles) != 1 || page1.ProfilesPage == nil || page1.ProfilesPage.Total != 2 || !page1.ProfilesPage.HasMore || page1.ProfilesPage.NextCursor == "" {
		t.Fatalf("POST scoped page1 = len=%d page=%+v", len(page1.Profiles), page1.ProfilesPage)
	}

	// Fetch page 2 via profilesPage.cursor.
	body2, _ := json.Marshal(map[string]any{
		"include":      []string{"profiles"},
		"targets":      []string{"sveltos/fleet/prod-eks"},
		"profilesPage": map[string]any{"limit": 1, "cursor": page1.ProfilesPage.NextCursor},
	})
	wPage2 := serveSveltosPost(handler, "/api/sveltos/overview", string(body2), "", "", "same-origin")
	if wPage2.Code != http.StatusOK {
		t.Fatalf("POST scoped page2 status = %d %s", wPage2.Code, wPage2.Body.String())
	}
	var page2 sveltos.Overview
	if err := json.Unmarshal(wPage2.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Profiles) != 1 || page2.ProfilesPage == nil || page2.ProfilesPage.HasMore || page2.ProfilesPage.PageReset {
		t.Fatalf("POST scoped page2 = len=%d page=%+v", len(page2.Profiles), page2.ProfilesPage)
	}

	var foundPodinfo bool
	for _, p := range append(page1.Profiles, page2.Profiles...) {
		if p.Delivery.Scope != sveltos.DeliveryScopeSelectedTargets {
			t.Fatalf("profile %s delivery.scope = %q, want selectedTargets", p.Name, p.Delivery.Scope)
		}
		if p.Name == "podinfo" {
			foundPodinfo = true
			if p.Delivery.Bucket != sveltos.DeliveryBucketDelivered || p.Delivery.Counts.HealthEligible != 1 {
				t.Fatalf("podinfo scoped delivery = %+v", p.Delivery)
			}
			if p.ProfileContext == nil || !p.ProfileContext.RolloutHalted || len(p.ProfileContext.RolloutHaltedBy) != 1 || p.ProfileContext.RolloutHaltedBy[0].Name != "staging-onprem" {
				t.Fatalf("podinfo profileContext = %+v", p.ProfileContext)
			}
		}
	}
	if !foundPodinfo {
		t.Fatal("podinfo missing across scoped POST overview pages")
	}

	// >2048 targets returns 413 with code=targets_limit_exceeded.
	tooMany := make([]string, 2049)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("sveltos/fleet/c-%d", i)
	}
	tooManyBody, _ := json.Marshal(map[string]any{"include": []string{"profiles"}, "targets": tooMany})
	wTooMany := serveSveltosPost(handler, "/api/sveltos/overview", string(tooManyBody), "", "", "same-origin")
	if wTooMany.Code != http.StatusRequestEntityTooLarge || !strings.Contains(wTooMany.Body.String(), "targets_limit_exceeded") {
		t.Fatalf("POST >2048 targets = %d %s, want 413 targets_limit_exceeded", wTooMany.Code, wTooMany.Body.String())
	}

	// >512 KiB body returns 413 targets_limit_exceeded.
	hugeBody := `{"include":["profiles"],"targets":["sveltos/fleet/` + strings.Repeat("a", 512*1024+128) + `"]}`
	wHuge := serveSveltosPost(handler, "/api/sveltos/overview", hugeBody, "", "", "same-origin")
	if wHuge.Code != http.StatusRequestEntityTooLarge || !strings.Contains(wHuge.Body.String(), "targets_limit_exceeded") {
		t.Fatalf("POST >512KiB body = %d %s, want 413 targets_limit_exceeded", wHuge.Code, wHuge.Body.String())
	}
}

func TestSveltosV5JoinInventoryHandler(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), seedV5RunningExampleObjects()...)

	// Authenticated proxy mode where caller can read profiles/summaries/sveltosclusters
	// but is DENIED clusterconfigurations and clusterreports (proving independence).
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "selfsubjectaccessreviews") {
			var sar struct {
				Spec struct {
					ResourceAttributes struct {
						Resource string `json:"resource"`
					} `json:"resourceAttributes"`
				} `json:"spec"`
			}
			_ = json.NewDecoder(req.Body).Decode(&sar)
			res := sar.Spec.ResourceAttributes.Resource
			allowed := res != "clusterconfigurations" && res != "clusterreports"
			return jsonHTTPResponse(http.StatusCreated, fmt.Sprintf(`{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":%t}}`, allowed)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	seedPerms := func(user string, groups []string) {
		p := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		allow(p, sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(p, sveltos.ConfigGroup, "profiles", "", true)
		allow(p, sveltos.ConfigGroup, "profiles", "fleet", true)
		allow(p, sveltos.ConfigGroup, "clustersummaries", "", true)
		allow(p, sveltos.ConfigGroup, "clustersummaries", "fleet", true)
		allow(p, sveltos.ClusterGroup, "sveltosclusters", "", true)
		allow(p, sveltos.ClusterGroup, "sveltosclusters", "fleet", true)
		allow(p, sveltos.CAPIGroup, "clusters", "", true)
		allow(p, sveltos.CAPIGroup, "clusters", "fleet", true)
		allow(p, sveltos.ConfigGroup, "clusterconfigurations", "", false)
		allow(p, sveltos.ConfigGroup, "clusterconfigurations", "fleet", false)
		allow(p, sveltos.ConfigGroup, "clusterreports", "", false)
		allow(p, sveltos.ConfigGroup, "clusterreports", "fleet", false)
		srv.seedUserPerms(user, groups, p)
	}
	seedPerms("v5-join-alice", []string{"devs"})
	seedPerms("v5-join-bob", []string{"ops"})
	handler := srv.Handler()

	// Page 1
	w1 := serveSveltosPost(handler, "/api/sveltos/join-inventory", `{"limit":2,"membershipKinds":["active"]}`, "v5-join-alice", "devs", "same-origin")
	if w1.Code != http.StatusOK {
		t.Fatalf("join-inventory page1 = %d %s", w1.Code, w1.Body.String())
	}
	var j1 sveltos.JoinInventory
	if err := json.Unmarshal(w1.Body.Bytes(), &j1); err != nil {
		t.Fatal(err)
	}
	if j1.StreamReset || len(j1.Relations) != 2 || !j1.HasMore || j1.NextCursor == "" || j1.OrderRevision == "" {
		t.Fatalf("join-inventory page1 = %+v", j1)
	}
	if j1.AuthExpiresAt == "" {
		t.Fatal("join-inventory must include authExpiresAt")
	}
	for _, r := range j1.Relations {
		if r.Coverage.Status != sveltos.JoinCoverageVerified {
			t.Fatalf("relation must be verified without clusterconfigurations/clusterreports grants: %+v", r)
		}
	}

	// Page 2 with same caller continues cleanly.
	b2, _ := json.Marshal(map[string]any{"limit": 2, "membershipKinds": []string{"active"}, "cursor": j1.NextCursor})
	w2 := serveSveltosPost(handler, "/api/sveltos/join-inventory", string(b2), "v5-join-alice", "devs", "same-origin")
	if w2.Code != http.StatusOK {
		t.Fatalf("join-inventory page2 = %d %s", w2.Code, w2.Body.String())
	}
	var j2 sveltos.JoinInventory
	if err := json.Unmarshal(w2.Body.Bytes(), &j2); err != nil {
		t.Fatal(err)
	}
	if j2.StreamReset || len(j2.Relations) != 2 {
		t.Fatalf("join-inventory page2 = reset=%v len=%d", j2.StreamReset, len(j2.Relations))
	}

	// Different caller with alice's cursor triggers streamReset + auth_changed.
	wAuth := serveSveltosPost(handler, "/api/sveltos/join-inventory", string(b2), "v5-join-bob", "ops", "same-origin")
	if wAuth.Code != http.StatusOK {
		t.Fatalf("join-inventory auth change = %d %s", wAuth.Code, wAuth.Body.String())
	}
	var jAuth sveltos.JoinInventory
	if err := json.Unmarshal(wAuth.Body.Bytes(), &jAuth); err != nil {
		t.Fatal(err)
	}
	if !jAuth.StreamReset || jAuth.ResetReason != sveltos.JoinResetAuthChanged {
		t.Fatalf("join-inventory auth change = reset=%v reason=%q", jAuth.StreamReset, jAuth.ResetReason)
	}
}

func TestSveltosV5ProfileDetailCursorAndOffsetRejection(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), seedV5RunningExampleObjects()...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// Legacy ?offset= must be rejected with 400.
	wOff := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?offset=1", "", "", "same-origin")
	if wOff.Code != http.StatusBadRequest {
		t.Fatalf("GET profile detail ?offset=1 status = %d %s, want 400", wOff.Code, wOff.Body.String())
	}

	// Cursor paging + selectedTarget envelope.
	wDet1 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&target=sveltos/fleet/prod-eks", "", "", "same-origin")
	if wDet1.Code != http.StatusOK {
		t.Fatalf("GET profile detail page1 = %d %s", wDet1.Code, wDet1.Body.String())
	}
	var restDet sveltos.ProfileDetail
	if err := json.Unmarshal(wDet1.Body.Bytes(), &restDet); err != nil {
		t.Fatal(err)
	}
	if len(restDet.Targets.Items) != 1 || !restDet.Targets.HasMore || restDet.Targets.NextCursor == "" || restDet.Targets.PageReset {
		t.Fatalf("REST detail page1 targets = %+v", restDet.Targets)
	}
	if restDet.SelectedTarget == nil || restDet.SelectedTarget.Membership != sveltos.MembershipActive || restDet.SelectedTarget.Target == nil {
		t.Fatalf("REST detail selectedTarget = %+v", restDet.SelectedTarget)
	}

	wDet2 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&cursor="+restDet.Targets.NextCursor, "", "", "same-origin")
	if wDet2.Code != http.StatusOK {
		t.Fatalf("GET profile detail page2 = %d %s", wDet2.Code, wDet2.Body.String())
	}
	var restDet2 sveltos.ProfileDetail
	if err := json.Unmarshal(wDet2.Body.Bytes(), &restDet2); err != nil {
		t.Fatal(err)
	}
	if len(restDet2.Targets.Items) != 1 || restDet2.Targets.PageReset {
		t.Fatalf("REST detail page2 targets = %+v", restDet2.Targets)
	}
}
