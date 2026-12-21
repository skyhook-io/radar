package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func seedOverviewRunningExampleObjects() []runtime.Object {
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
	cpPod.SetResourceVersion("10")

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
				map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": "helm upgrade failed"},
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

func TestSveltosOverviewGetPagingAndBounds(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), seedOverviewRunningExampleObjects()...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// GET overview supports paging profiles and registrations independently with a shared limit.
	wGet1 := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,registrations&limit=1", "", "", "same-origin")
	if wGet1.Code != http.StatusOK {
		t.Fatalf("GET paged overview page1 = %d %s", wGet1.Code, wGet1.Body.String())
	}
	var getPage1 sveltos.Overview
	if err := json.Unmarshal(wGet1.Body.Bytes(), &getPage1); err != nil {
		t.Fatal(err)
	}
	if len(getPage1.Profiles.Items) != 1 || getPage1.Profiles.Items == nil || (getPage1.Profiles.NextCursor == "") {
		t.Fatalf("GET overview profiles page1 = len=%d page=%+v", len(getPage1.Profiles.Items), getPage1.Profiles.Items)
	}
	if len(getPage1.Registrations.Items) != 1 || getPage1.Registrations.Items == nil || getPage1.Registrations.Total != 3 || (getPage1.Registrations.NextCursor == "") {
		t.Fatalf("GET overview registrations page1 = len=%d page=%+v", len(getPage1.Registrations.Items), getPage1.Registrations.Items)
	}
	wGet2 := serveSveltosGet(handler, "/api/sveltos/overview?include=registrations&limit=2&registrationsCursor="+getPage1.Registrations.NextCursor, "", "", "same-origin")
	if wGet2.Code != http.StatusOK {
		t.Fatalf("GET paged registrations page2 = %d %s", wGet2.Code, wGet2.Body.String())
	}
	var getPage2 sveltos.Overview
	if err := json.Unmarshal(wGet2.Body.Bytes(), &getPage2); err != nil {
		t.Fatal(err)
	}
	if len(getPage2.Registrations.Items) != 2 || getPage2.Registrations.Items == nil || (getPage2.Registrations.NextCursor != "") {
		t.Fatalf("GET overview registrations page2 = len=%d page=%+v", len(getPage2.Registrations.Items), getPage2.Registrations.Items)
	}

	for _, query := range []string{"target=", "target=bad", "target=%zz"} {
		w := serveSveltosGet(handler, "/api/sveltos/overview?"+query, "", "", "same-origin")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d %s, want 400", query, w.Code, w.Body.String())
		}
	}
	wScoped := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles&target=sveltos/fleet/prod-eks&limit=1", "", "", "same-origin")
	if wScoped.Code != http.StatusOK {
		t.Fatalf("GET scoped overview status = %d %s", wScoped.Code, wScoped.Body.String())
	}
	var page1 sveltos.Overview
	if err := json.Unmarshal(wScoped.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Profiles.Items) != 1 || page1.Profiles.Items == nil || page1.Profiles.Total != 2 || (page1.Profiles.NextCursor == "") {
		t.Fatalf("GET scoped page1 = len=%d page=%+v", len(page1.Profiles.Items), page1.Profiles.Items)
	}

	wPage2 := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles&target=sveltos/fleet/prod-eks&limit=1&profilesCursor="+page1.Profiles.NextCursor, "", "", "same-origin")
	if wPage2.Code != http.StatusOK {
		t.Fatalf("GET scoped page2 status = %d %s", wPage2.Code, wPage2.Body.String())
	}
	var page2 sveltos.Overview
	if err := json.Unmarshal(wPage2.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Profiles.Items) != 1 || page2.Profiles.Items == nil || (page2.Profiles.NextCursor != "") {
		t.Fatalf("GET scoped page2 = len=%d page=%+v", len(page2.Profiles.Items), page2.Profiles.Items)
	}

	var foundPodinfo bool
	for _, p := range append(page1.Profiles.Items, page2.Profiles.Items...) {
		if p.Delivery.Scope != sveltos.DeliveryScopeSelectedTargets {
			t.Fatalf("profile %s delivery.scope = %q, want selectedTargets", p.Name, p.Delivery.Scope)
		}
		if p.Name == "podinfo" {
			foundPodinfo = true
			if p.Delivery.Bucket != sveltos.DeliveryBucketDelivered {
				t.Fatalf("podinfo scoped delivery = %+v", p.Delivery)
			}
			if p.ProfileRollout == nil || len(p.ProfileRollout.HaltedBy) != 1 || p.ProfileRollout.HaltedBy[0].Name != "staging-onprem" {
				t.Fatalf("podinfo profileContext = %+v", p.ProfileRollout)
			}
		}
	}
	if !foundPodinfo {
		t.Fatal("podinfo missing across scoped GET overview pages")
	}

	for _, path := range []string{"/api/sveltos/overview", "/api/sveltos/join-inventory"} {
		if w := serveSveltosPost(handler, path, "{}", "", "", "same-origin"); w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s = %d, want 405", path, w.Code)
		}
		targets := strings.Repeat("target=sveltos/fleet/prod-eks&", sveltos.MaxQueryTargets)
		w := serveSveltosGet(handler, path+"?"+targets, "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("GET at the target limit = %d %s", w.Code, w.Body.String())
		}
		for _, query := range []string{targets + "target=sveltos/fleet/extra", "q=" + strings.Repeat("x", sveltos.MaxTargetQueryBytes)} {
			w := serveSveltosGet(handler, path+"?"+query, "", "", "same-origin")
			var limit struct {
				Code       string `json:"error_code"`
				MaxTargets int    `json:"maxTargets"`
				MaxBytes   int    `json:"maxBytes"`
			}
			if w.Code != http.StatusRequestURITooLong || json.Unmarshal(w.Body.Bytes(), &limit) != nil ||
				limit.Code != string(sveltosTargetsLimitExceededCode) || limit.MaxTargets != 1024 || limit.MaxBytes != 512<<10 {
				t.Fatalf("GET oversized query = %d %s, want 414 with both limits", w.Code, w.Body.String())
			}
		}
	}
}

func TestSveltosJoinInventoryAuthExpiryAndRevocation(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	objects := seedOverviewRunningExampleObjects()
	for i := range sveltos.DefaultJoinInventoryLimit {
		profile := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "fleet", fmt.Sprintf("zz-profile-%04d", i),
			map[string]any{"syncMode": "Continuous"},
			map[string]any{"matchingClusters": []any{map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks",
			}}},
		)
		profile.SetUID(types.UID(profile.GetName()))
		objects = append(objects, profile)
	}
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), objects...)

	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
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
	seedPerms := func(user string, groups []string, allowProfiles bool, exp time.Time) {
		p := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		allow(p, sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(p, sveltos.ConfigGroup, "profiles", "", allowProfiles)
		allow(p, sveltos.ConfigGroup, "profiles", "fleet", allowProfiles)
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
		if cached := k8s.PermissionCacheFor(context.Background(), srv.permCache).Get(user, groups); cached != nil {
			cached.ExpiresAt = exp
		}
	}
	aliceExp := time.Now().Add(45 * time.Second).UTC().Truncate(time.Second)
	seedPerms("join-alice", []string{"devs"}, true, aliceExp)
	seedPerms("join-bob", []string{"ops"}, true, aliceExp)
	handler := srv.Handler()

	// Page 1 returns a bounded page with a nextCursor.
	w1 := serveSveltosGet(handler, "/api/sveltos/join-inventory", "join-alice", "devs", "same-origin")
	if w1.Code != http.StatusOK {
		t.Fatalf("join-inventory page1 = %d %s", w1.Code, w1.Body.String())
	}
	var j1 sveltos.JoinInventory
	if err := json.Unmarshal(w1.Body.Bytes(), &j1); err != nil {
		t.Fatal(err)
	}
	if len(j1.Relations.Items) != 5000 || j1.Relations.NextCursor == "" || w1.Body.Len() > 3<<20 {
		t.Fatalf("join-inventory page1: rows=%d, next=%t, bytes=%d", len(j1.Relations.Items), j1.Relations.NextCursor != "", w1.Body.Len())
	}
	if !slices.ContainsFunc(j1.Relations.Items, func(r sveltos.JoinRelation) bool {
		return r.Verification.Status == sveltos.JoinVerificationVerified
	}) {
		t.Fatalf("join lost verified relations without clusterconfigurations/clusterreports grants")
	}

	// Page 2 with same caller continues cleanly.
	continuation := "/api/sveltos/join-inventory?cursor=" + j1.Relations.NextCursor
	w2 := serveSveltosGet(handler, continuation, "join-alice", "devs", "same-origin")
	if w2.Code != http.StatusOK {
		t.Fatalf("join-inventory page2 = %d %s", w2.Code, w2.Body.String())
	}
	var j2 sveltos.JoinInventory
	if err := json.Unmarshal(w2.Body.Bytes(), &j2); err != nil {
		t.Fatal(err)
	}
	if len(j2.Relations.Items) != j1.Relations.Total-sveltos.DefaultJoinInventoryLimit || !slices.ContainsFunc(j2.Relations.Items, func(r sveltos.JoinRelation) bool { return r.ProfileRef.Kind == "Profile" }) {
		t.Fatalf("join-inventory page2 = len=%d", len(j2.Relations.Items))
	}

	// Fresh authorization runs on every page: revoking profiles grant omits profiles on the continuation page.
	seedPerms("join-alice", []string{"devs"}, false, aliceExp)
	wRevoked := serveSveltosGet(handler, continuation, "join-alice", "devs", "same-origin")
	var jRevoked sveltos.JoinInventory
	if wRevoked.Code != http.StatusOK || json.Unmarshal(wRevoked.Body.Bytes(), &jRevoked) != nil {
		t.Fatalf("join-inventory same-caller revoke = %d %s", wRevoked.Code, wRevoked.Body.String())
	}
	for _, r := range jRevoked.Relations.Items {
		if r.ProfileRef.Kind == "Profile" {
			t.Fatalf("revoked caller received namespaced Profile relation on continuation page: %+v", r)
		}
	}
}

func TestSveltosProfileDetailCursorsAndContinuation(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	objs := seedOverviewRunningExampleObjects()
	// Add 2 cleanup records for podinfo to verify inline cleanup reporting alongside target paging.
	for _, name := range []string{"old-a", "old-b"} {
		sum := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "podinfo-sveltos-"+name,
			map[string]any{"clusterNamespace": "fleet", "clusterName": name, "clusterType": "Sveltos"},
			map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Removing"}}},
		)
		sum.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1",
		}})
		objs = append(objs, sum)
	}
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), objs...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// Active targets cursor paging + inline cleanup records.
	wDet1 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&target=sveltos/fleet/prod-eks", "", "", "same-origin")
	if wDet1.Code != http.StatusOK {
		t.Fatalf("GET profile detail page1 = %d %s", wDet1.Code, wDet1.Body.String())
	}
	var det1 sveltos.ProfileDetail
	if err := json.Unmarshal(wDet1.Body.Bytes(), &det1); err != nil {
		t.Fatal(err)
	}
	if len(det1.Targets.Items) != 1 || (det1.Targets.NextCursor == "") || det1.Targets.Reset {
		t.Fatalf("detail targets page1 = %+v", det1.Targets)
	}
	if det1.SelectedTarget == nil || det1.SelectedTarget.Membership != sveltos.MembershipActive || det1.SelectedTarget.Target == nil {
		t.Fatalf("detail selectedTarget = %+v", det1.SelectedTarget)
	}
	if len(det1.Cleanup.Items) != 2 || det1.Cleanup.Total != 2 || det1.Cleanup.Truncated() {
		t.Fatalf("detail cleanup page1 = len=%d total=%d trunc=%v", len(det1.Cleanup.Items), det1.Cleanup.Total, det1.Cleanup.Truncated())
	}

	wDet2 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&cursor="+det1.Targets.NextCursor, "", "", "same-origin")
	if wDet2.Code != http.StatusOK {
		t.Fatalf("GET profile detail page2 = %d %s", wDet2.Code, wDet2.Body.String())
	}
	var det2 sveltos.ProfileDetail
	if err := json.Unmarshal(wDet2.Body.Bytes(), &det2); err != nil {
		t.Fatal(err)
	}
	if len(det2.Targets.Items) != 1 || det2.Targets.Reset {
		t.Fatalf("detail targets page2 = %+v", det2.Targets)
	}
	if len(det2.Cleanup.Items) != 2 || det2.Cleanup.Truncated() {
		t.Fatalf("detail cleanup page2 = %+v", det2.Cleanup.Items)
	}
}

func TestSveltosHiddenNamespacesNonDisclosure(t *testing.T) {
	runFixture := func(withHidden bool) (ovGet, ovScoped, joinInventory, profDetail, hiddenTargetDetail []byte, hiddenSARs []string) {
		nsObjs := []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		}
		fleetRef := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "sc-fleet-a"}
		matching := []any{fleetRef}

		scFleet := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-a", nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
		scFleet.SetUID("sc-fleet-a")
		sumFleet := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "shared-cp-sveltos-spoke-a",
			map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
			map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}},
		)
		sumFleet.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "shared-cp", UID: "cp-shared-1",
		}})
		dynObjs := []runtime.Object{scFleet, sumFleet}

		if withHidden {
			for i := range 20 {
				hns := fmt.Sprintf("private-%02d", i)
				nsObjs = append(nsObjs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hns}})
				hName := fmt.Sprintf("hidden-%02d", i)
				matching = append(matching, map[string]any{
					"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
					"namespace": hns, "name": hName, "uid": "sc-" + hName,
				})
				scH := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", hns, hName, nil, map[string]any{"ready": false, "connectionStatus": "Down"})
				scH.SetUID(types.UID("sc-" + hName))
				sumH := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", hns, "shared-cp-sveltos-"+hName,
					map[string]any{"clusterNamespace": hns, "clusterName": hName, "clusterType": "Sveltos"},
					map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "secret failure"}}},
				)
				sumH.SetOwnerReferences([]metav1.OwnerReference{{
					APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "shared-cp", UID: "cp-shared-1",
				}})
				profH := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", hns, "hidden-prof", map[string]any{"syncMode": "Continuous"}, nil)
				profH.SetUID(types.UID("prof-" + hns))
				dynObjs = append(dynObjs, scH, sumH, profH)
			}
		}

		cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "shared-cp",
			map[string]any{"syncMode": "Continuous"},
			map[string]any{"matchingClusters": matching},
		)
		cp.SetUID("cp-shared-1")
		cp.SetCreationTimestamp(metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)))
		dynObjs = append(dynObjs, cp)

		useTestResourceCache(t, fake.NewClientset(nsObjs...))
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), dynObjs...)

		var leaked []string
		client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "subjectaccessreviews") {
				var sar struct {
					Spec struct {
						ResourceAttributes struct {
							Group     string `json:"group"`
							Resource  string `json:"resource"`
							Namespace string `json:"namespace"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.NewDecoder(req.Body).Decode(&sar)
				ra := sar.Spec.ResourceAttributes
				if strings.HasPrefix(ra.Namespace, "private-") {
					leaked = append(leaked, ra.Resource+"/"+ra.Namespace)
				}
				allowed := (ra.Group == sveltos.ConfigGroup && ra.Resource == "clusterprofiles" && ra.Namespace == "") ||
					ra.Namespace == "fleet"
				return jsonHTTPResponse(http.StatusCreated, fmt.Sprintf(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":%t}}`, allowed)), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{}`), nil
		})
		prevClient := k8s.SetTestClient(client)
		defer k8s.SetTestClient(prevClient)

		srv := newProxyAuthServer(t)
		fixedExp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		srv.seedUserPerms("tenant-a", []string{"team-a"}, &auth.UserPermissions{
			AllowedNamespaces: []string{"fleet"},
			ExpiresAt:         fixedExp,
		})
		h := srv.Handler()

		wOvGet := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations", "tenant-a", "team-a", "same-origin")
		if wOvGet.Code != http.StatusOK {
			t.Fatalf("overview GET = %d %s", wOvGet.Code, wOvGet.Body.String())
		}
		wOvScoped := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations&target=sveltos/fleet/spoke-a", "tenant-a", "team-a", "same-origin")
		if wOvScoped.Code != http.StatusOK {
			t.Fatalf("scoped overview GET = %d %s", wOvScoped.Code, wOvScoped.Body.String())
		}
		wJoin := serveSveltosGet(h, "/api/sveltos/join-inventory", "tenant-a", "team-a", "same-origin")
		if wJoin.Code != http.StatusOK {
			t.Fatalf("join-inventory GET = %d %s", wJoin.Code, wJoin.Body.String())
		}
		for _, tc := range []struct {
			namespaces string
			total      int
		}{{"", 1}, {"fleet,private-00", 1}, {"private-00", 0}} {
			w := serveSveltosGet(h, "/api/sveltos/join-inventory?target=sveltos/fleet/spoke-a&namespaces="+tc.namespaces, "tenant-a", "team-a", "same-origin")
			var scoped sveltos.JoinInventory
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &scoped) != nil || scoped.Relations.Total != tc.total {
				t.Fatalf("join inventory scoped to %q = %d %s", tc.namespaces, w.Code, w.Body)
			}
			for _, kind := range []string{"profiles", "clustersummaries", "sveltosclusters", "clusters"} {
				cov := scoped.Coverage[kind]
				if tc.total == 0 && cov != nil || tc.total != 0 && kind != "clusters" && (cov == nil || cov.Status != resourceapi.CoverageComplete || len(cov.NarrowedBy) > 0) {
					t.Fatalf("join inventory scoped to %q, coverage[%s] = %+v", tc.namespaces, kind, cov)
				}
			}
		}
		wDetail := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/shared-cp", "tenant-a", "team-a", "same-origin")
		if wDetail.Code != http.StatusOK {
			t.Fatalf("profile detail = %d %s", wDetail.Code, wDetail.Body.String())
		}
		wHiddenTarget := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/shared-cp?target=sveltos/private-00/hidden-00", "tenant-a", "team-a", "same-origin")
		if wHiddenTarget.Code != http.StatusOK {
			t.Fatalf("profile detail hidden target = %d %s", wHiddenTarget.Code, wHiddenTarget.Body.String())
		}

		return wOvGet.Body.Bytes(), wOvScoped.Body.Bytes(), wJoin.Body.Bytes(),
			wDetail.Body.Bytes(), wHiddenTarget.Body.Bytes(), leaked
	}

	ovGetA, ovScopedA, joinA, detA, hiddenA, leakedA := runFixture(false)
	ovGetB, ovScopedB, joinB, detB, hiddenB, leakedB := runFixture(true)

	if len(leakedA) > 0 || len(leakedB) > 0 {
		t.Fatalf("SARs probed hidden namespaces: A=%v B=%v", leakedA, leakedB)
	}
	for _, pair := range [][2][]byte{{ovGetA, ovGetB}, {ovScopedA, ovScopedB}, {detA, detB}, {hiddenA, hiddenB}} {
		if !bytes.Equal(pair[0], pair[1]) {
			t.Fatalf("hidden fixtures changed the visible response:\nA=%s\nB=%s", pair[0], pair[1])
		}
	}
	var joins [2]sveltos.JoinInventory
	for i, raw := range [][]byte{joinA, joinB} {
		if err := json.Unmarshal(raw, &joins[i]); err != nil {
			t.Fatal(err)
		}
		joins[i].SessionGen = "" // Each fixture opens its own connection.
	}
	if !reflect.DeepEqual(joins[0], joins[1]) {
		t.Fatalf("hidden fixtures changed join inventory: A=%+v B=%+v", joins[0], joins[1])
	}
	var ovGet, ovScoped sveltos.Overview
	var join sveltos.JoinInventory
	var det, detHidden sveltos.ProfileDetail
	for _, dec := range []struct {
		raw []byte
		dst any
	}{
		{ovGetB, &ovGet}, {ovScopedB, &ovScoped}, {joinB, &join}, {detB, &det}, {hiddenB, &detHidden},
	} {
		if err := json.Unmarshal(dec.raw, dec.dst); err != nil {
			t.Fatal(err)
		}
	}
	if ovGet.Counts.ClusterProfiles != 1 || ovGet.Counts.Profiles != 0 || ovGet.Registrations.Total != 1 || len(ovGet.Profiles.Items) != 1 || ovGet.Profiles.Items[0].Delivery.Counts.Total != 1 {
		t.Fatalf("GET overview counts leaked hidden namespaces: counts=%+v profiles=%+v", ovGet.Counts, ovGet.Profiles.Items)
	}
	if len(ovScoped.Profiles.Items) != 1 || len(ovScoped.Registrations.Items) != 1 || ovScoped.Registrations.Items[0].Ref.Name != "spoke-a" {
		t.Fatalf("GET overview leaked hidden namespaces: profiles=%+v regs=%+v", ovScoped.Profiles.Items, ovScoped.Registrations.Items)
	}
	if len(join.Relations.Items) != 1 || join.Relations.Items[0].TargetKey != "sveltos/fleet/spoke-a" {
		t.Fatalf("join-inventory leaked hidden relations: %+v", join.Relations.Items)
	}
	if det.Targets.Total != 1 || len(det.Targets.Items) != 1 || det.Targets.Items[0].Ref.Name != "spoke-a" {
		t.Fatalf("profile detail leaked hidden targets: %+v", det.Targets)
	}
	if detHidden.SelectedTarget == nil || detHidden.SelectedTarget.Membership != sveltos.MembershipUnverified || detHidden.SelectedTarget.Target != nil {
		t.Fatalf("hidden selectedTarget disclosed membership: %+v", detHidden.SelectedTarget)
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"GET /api/sveltos/overview", string(ovGetB)},
		{"GET /api/sveltos/overview (scoped)", string(ovScopedB)},
		{"GET /api/sveltos/join-inventory", string(joinB)},
		{"GET /api/sveltos/profiles/.../shared-cp", string(detB)},
		{"GET /api/sveltos/profiles/.../shared-cp?target=sveltos/private-00/hidden-00", string(hiddenB)},
	} {
		for _, secret := range []string{"private-01", "hidden-01", "sc-hidden-00", "hidden-prof", "secret failure"} {
			if strings.Contains(tc.body, secret) {
				t.Fatalf("%s leaked hidden token %q: %s", tc.name, secret, tc.body)
			}
		}
	}
}

func TestSveltosSharedWithoutAuthGetOriginAndPin(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
	))
	objs := append(seedOverviewRunningExampleObjects(),
		cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "other", "outside-spoke", nil, map[string]any{"ready": true}),
	)
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), objs...)

	prevForce := k8s.ForceNamespaceScope
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("fleet")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = prevForce
		k8s.SetFallbackNamespace("")
	})

	// Shared non-loopback listener with auth disabled.
	srv := New(Config{ListenAddress: "0.0.0.0"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()

	for _, path := range []string{"/api/sveltos/overview", "/api/sveltos/join-inventory"} {
		wCross := serveSveltosGet(h, path, "", "", "cross-site")
		if wCross.Code != http.StatusForbidden {
			t.Fatalf("shared-without-auth cross-site GET %s = %d %s, want 403", path, wCross.Code, wCross.Body.String())
		}
	}

	wOv := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations", "", "", "same-origin")
	if wOv.Code != http.StatusOK {
		t.Fatalf("shared-without-auth same-origin GET overview = %d %s", wOv.Code, wOv.Body.String())
	}
	if strings.Contains(wOv.Body.String(), "outside-spoke") {
		t.Fatalf("shared-without-auth overview leaked out-of-pin cluster: %s", wOv.Body.String())
	}

	wJoin := serveSveltosGet(h, "/api/sveltos/join-inventory", "", "", "same-origin")
	if wJoin.Code != http.StatusOK {
		t.Fatalf("shared-without-auth same-origin GET join-inventory = %d %s", wJoin.Code, wJoin.Body.String())
	}
	if strings.Contains(wJoin.Body.String(), "outside-spoke") {
		t.Fatalf("shared-without-auth join-inventory leaked out-of-pin cluster: %s", wJoin.Body.String())
	}

	t.Run("collector-denied kind reports radar_forbidden on join-inventory", func(t *testing.T) {
		kinds := SveltosTestAPIResources()
		listKinds := map[schema.GroupVersionResource]string{}
		for _, k := range kinds {
			listKinds[schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Name}] = k.Kind + "List"
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
		dyn.PrependReactor("list", "clusterprofiles", func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterprofiles"}, "", errors.New("collector forbidden"))
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

		wCollectorJoin := serveSveltosGet(h, "/api/sveltos/join-inventory", "", "", "same-origin")
		if wCollectorJoin.Code != http.StatusOK {
			t.Fatalf("GET join-inventory collector-denied = %d %s", wCollectorJoin.Code, wCollectorJoin.Body.String())
		}
		var inv sveltos.JoinInventory
		if err := json.Unmarshal(wCollectorJoin.Body.Bytes(), &inv); err != nil {
			t.Fatal(err)
		}
		if cov := inv.Coverage["clusterprofiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("GET join-inventory clusterprofiles coverage = %+v, want radar_forbidden", cov)
		}
	})
}

func TestSveltosClusterReportMessageDiffGating(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...))

	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("init timeline store: %v", err)
	}
	t.Cleanup(func() { timeline.ResetStore() })

	oldRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{"namespace": "fleet", "name": "secret-dryrun--sveltos--spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Update",
					"message":  "--- deployed\n+++ proposed\n- value: old-secret-derived",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "rendered"},
				},
			},
		},
	}}
	structNew := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(structNew.Object, []any{
		map[string]any{
			"action":   "Delete",
			"message":  "--- deployed\n+++ proposed\n+ value: rotated-secret-derived",
			"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "rendered"},
		},
	}, "status", "resourceReports")
	structDiff := k8s.ComputeDiff("ClusterReport", oldRep, structNew)
	if structDiff == nil || len(structDiff.Fields) == 0 {
		t.Fatalf("expected structural ClusterReport diff, got %+v", structDiff)
	}

	now := time.Now().UTC()
	ctxName := k8s.TimelineClusterContext(k8s.ActiveClusterContext())
	if err := timeline.GetStore().Append(context.Background(), timeline.TimelineEvent{
		ID:             "cr-struct",
		Timestamp:      now.Add(-30 * time.Second),
		Source:         timeline.SourceInformer,
		ClusterContext: ctxName,
		Kind:           "ClusterReport",
		APIVersion:     sveltos.ConfigGroup + "/v1beta1",
		Namespace:      "fleet",
		Name:           "secret-dryrun--sveltos--spoke-a",
		EventType:      timeline.EventTypeUpdate,
		Diff:           structDiff,
	}); err != nil {
		t.Fatal(err)
	}

	srv := newProxyAuthServer(t)

	denied := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	denied.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", false)
	denied.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	srv.seedUserPerms("denied-user", nil, denied)

	tier2 := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier2.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	srv.seedUserPerms("tier2-summary-only", nil, tier2)

	// Denied user sees 0 events on /api/changes.
	reqDenied := httptest.NewRequest(http.MethodGet, "/api/changes?namespaces=fleet&kind=ClusterReport", nil)
	reqDenied.Header.Set("X-Forwarded-User", "denied-user")
	wDenied := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wDenied, reqDenied)
	var deniedEvents []timeline.TimelineEvent
	if wDenied.Code != http.StatusOK || json.Unmarshal(wDenied.Body.Bytes(), &deniedEvents) != nil || len(deniedEvents) != 0 {
		t.Fatalf("denied caller /api/changes = %d %+v", wDenied.Code, deniedEvents)
	}

	// Tier 2 caller sees the structural event without any message text.
	reqTier2 := httptest.NewRequest(http.MethodGet, "/api/changes?namespaces=fleet&kind=ClusterReport", nil)
	reqTier2.Header.Set("X-Forwarded-User", "tier2-summary-only")
	wTier2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wTier2, reqTier2)
	var tier2Events []timeline.TimelineEvent
	if wTier2.Code != http.StatusOK || json.Unmarshal(wTier2.Body.Bytes(), &tier2Events) != nil || len(tier2Events) != 1 {
		t.Fatalf("tier2 /api/changes = %d %+v", wTier2.Code, tier2Events)
	}
	if strings.Contains(wTier2.Body.String(), "secret-derived") {
		t.Fatalf("structural ClusterReport change leaked message text: %s", wTier2.Body.String())
	}

	// meaningfulchanges.Recent agrees.
	ctxTier2 := auth.ContextWithUser(context.Background(), &auth.User{Username: "tier2-summary-only"})
	resTier2, err := meaningfulchanges.Recent(ctxTier2, meaningfulchanges.Query{
		Namespaces: []string{"fleet"},
		Kinds:      []string{"ClusterReport"},
		Since:      time.Hour,
		Allow:      srv.recentChangeReadFilter(ctxTier2),
		Viewer:     srv.recentChangeViewer(ctxTier2),
	})
	if err != nil || len(resTier2.Changes) != 1 {
		t.Fatalf("tier2 meaningfulchanges.Recent = err:%v changes:%+v", err, resTier2.Changes)
	}
}

func sveltosOverviewTestListKinds() map[schema.GroupVersionResource]string {
	return map[schema.GroupVersionResource]string{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}:       "ClusterProfileList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}:              "ProfileList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}:      "ClusterSummaryList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterconfigurations"}: "ClusterConfigurationList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}:        "ClusterReportList",
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}:      "SveltosClusterList",
		{Group: sveltos.CAPIGroup, Version: "v1beta1", Resource: "clusters"}:                "ClusterList",
	}
}

func TestSveltosOverviewDestinationsProfilesContinuationAndResetMetadata(t *testing.T) {
	cpPod := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo", nil, nil)
	cpPod.SetUID("cp-pod-1")
	cpPod.SetResourceVersion("10")
	cpAlpha := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "alpha", nil, nil)
	cpAlpha.SetUID("cp-alpha-1")
	cpAlpha.SetResourceVersion("10")
	sc := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "prod-eks", nil, nil)
	sc.SetUID("sc-prod-1")

	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), sveltosOverviewTestListKinds(), cpPod, cpAlpha, sc)
	if err := k8s.InitTestDynamicResourceCache(dyn, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...)); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()

	// Page 0 loads profiles + registrations + destinations.
	wPage0 := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations,destinations&limit=1", "", "", "same-origin")
	if wPage0.Code != http.StatusOK {
		t.Fatalf("page0 = %d %s", wPage0.Code, wPage0.Body.String())
	}
	var page0 sveltos.Overview
	if err := json.Unmarshal(wPage0.Body.Bytes(), &page0); err != nil {
		t.Fatal(err)
	}
	if page0.Profiles.Items == nil || (page0.Profiles.NextCursor == "") {
		t.Fatalf("page0 ProfilesPage = %+v, want cursor", page0.Profiles.Items)
	}

	// Following profilesPage.nextCursor with include=profiles (omitting destinations)
	// continues cleanly because destinations only bind the registrations filter hash.
	wPage1 := serveSveltosGet(h, "/api/sveltos/overview?include=profiles&limit=1&profilesCursor="+page0.Profiles.NextCursor, "", "", "same-origin")
	if wPage1.Code != http.StatusOK {
		t.Fatalf("page1 = %d %s", wPage1.Code, wPage1.Body.String())
	}
	var page1 sveltos.Overview
	if err := json.Unmarshal(wPage1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if page1.Profiles.Items == nil || (page1.Profiles.NextCursor != "") || page1.ProfilesPartial {
		t.Fatalf("page1 ProfilesPage = %+v, want hasMore=false partial=false", page1.Profiles.Items)
	}
	if len(page1.Profiles.Items) != 1 || page1.Profiles.Items[0].Name != "podinfo" {
		t.Fatalf("page1 profiles = %+v, want [podinfo]", page1.Profiles.Items)
	}

	// A cursor from a different filter hash restarts from page 0.
	wReset := serveSveltosGet(h, "/api/sveltos/overview?include=profiles&namespaces=fleet&limit=1&profilesCursor="+page0.Profiles.NextCursor, "", "", "same-origin")
	if wReset.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", wReset.Code, wReset.Body.String())
	}
	var resetOv sveltos.Overview
	if err := json.Unmarshal(wReset.Body.Bytes(), &resetOv); err != nil {
		t.Fatal(err)
	}
	if resetOv.Profiles.Items == nil || resetOv.ProfilesPartial || resetOv.Profiles.Total != 2 || len(resetOv.Profiles.Items) != 1 || resetOv.Profiles.Items[0].Name != "alpha" {
		t.Fatalf("reset ProfilesPage = %+v profiles=%+v, want restart from alpha", resetOv.Profiles.Items, resetOv.Profiles.Items)
	}
}

func TestSveltosOverviewExplicitPinRefusalAndSARBudgets(t *testing.T) {
	nsObjs := []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}}
	explicitNS := make([]string, 0, 80)
	explicitNS = append(explicitNS, "fleet")
	for i := 0; i < 79; i++ {
		name := fmt.Sprintf("outside-%02d", i)
		explicitNS = append(explicitNS, name)
		nsObjs = append(nsObjs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}

	var sarCalls atomic.Int32
	cs := fake.NewClientset(nsObjs...)
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "subjectaccessreviews") {
			sarCalls.Add(1)
			var sar authzv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			ra := sar.Spec.ResourceAttributes
			sar.Status.Allowed = ra != nil && ra.Namespace == "fleet"
			raw, _ := json.Marshal(sar)
			return jsonHTTPResponse(http.StatusCreated, string(raw)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })
	useTestResourceCache(t, cs)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), sveltosOverviewTestListKinds(),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "platform", nil, nil),
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...)); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	prevForce := k8s.ForceNamespaceScope
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("fleet")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = prevForce
		k8s.SetFallbackNamespace("")
	})

	srv := New(Config{
		AuthConfig: auth.Config{Mode: "proxy", UserHeader: "X-Forwarded-User"},
	})
	t.Cleanup(srv.Stop)

	for _, tc := range []struct {
		include string
		budget  int32
	}{
		{"profiles,registrations", 48},
		{"profiles,registrations,destinations", readscope.MaxAccessChecks},
	} {
		t.Run(tc.include, func(t *testing.T) {
			request := func(user string) *httptest.ResponseRecorder {
				srv.seedUserPerms(user, nil, &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}})
				sarCalls.Store(0)
				path := "/api/sveltos/overview?include=" + tc.include + "&namespaces=" + strings.Join(explicitNS, ",")
				return serveSveltosGet(srv.Handler(), path, user, "", "same-origin")
			}

			pinned := request(tc.include + "-pinned")
			var body resourceapi.ReadError
			if pinned.Code != http.StatusConflict || json.Unmarshal(pinned.Body.Bytes(), &body) != nil || body.ErrorCode != readreason.OutsideNamespacePin {
				t.Fatalf("pinned request = %d %s, want 409 outside_namespace_pin", pinned.Code, pinned.Body.String())
			}
			if got := sarCalls.Load(); got != 0 {
				t.Fatalf("pinned request made %d SARs, want zero", got)
			}

			k8s.ForceNamespaceScope = false
			t.Cleanup(func() { k8s.ForceNamespaceScope = true })
			unpinned := request(tc.include + "-unpinned")
			if unpinned.Code != http.StatusOK {
				t.Fatalf("unpinned request = %d %s, want 200", unpinned.Code, unpinned.Body.String())
			}
			if got := sarCalls.Load(); got == 0 || got > tc.budget {
				t.Fatalf("unpinned request made %d SARs, want 1–%d", got, tc.budget)
			}
		})
	}
}

func TestSveltosSessionGenOnJoinInventory(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	objs := seedOverviewRunningExampleObjects()
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), objs...)
	k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "mgmt-1"})

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()

	// GET /api/sveltos/join-inventory returns top-level sessionGen + inventoryDigest.
	joinReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9280/api/sveltos/join-inventory?target=sveltos/fleet/prod-eks", nil)
	joinReq.Header.Set("Sec-Fetch-Site", "same-origin")
	wJoin := httptest.NewRecorder()
	h.ServeHTTP(wJoin, joinReq)
	if wJoin.Code != http.StatusOK {
		t.Fatalf("join-inventory = %d %s", wJoin.Code, wJoin.Body.String())
	}
	var joinResp sveltos.JoinInventory
	if err := json.Unmarshal(wJoin.Body.Bytes(), &joinResp); err != nil {
		t.Fatal(err)
	}
	if joinResp.SessionGen == "" || joinResp.InventoryDigest == "" || strings.Contains(wJoin.Body.String(), `"context"`) {
		t.Fatalf("join-inventory missing sessionGen or inventoryDigest or carrying context: %+v", joinResp)
	}
}
