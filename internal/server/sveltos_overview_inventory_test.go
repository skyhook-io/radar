package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	authzv1 "k8s.io/api/authorization/v1"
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
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/timeline"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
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

func TestSveltosOverviewPostGetPagingAndBounds(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), seedOverviewRunningExampleObjects()...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// GET overview supports paging BOTH profiles (limit/cursor) and registrations (registrationsLimit/registrationsCursor).
	wGet1 := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,registrations&limit=1&registrationsLimit=2", "", "", "same-origin")
	if wGet1.Code != http.StatusOK {
		t.Fatalf("GET paged overview page1 = %d %s", wGet1.Code, wGet1.Body.String())
	}
	var getPage1 sveltos.Overview
	if err := json.Unmarshal(wGet1.Body.Bytes(), &getPage1); err != nil {
		t.Fatal(err)
	}
	if len(getPage1.Profiles) != 1 || getPage1.ProfilesPage == nil || !getPage1.ProfilesPage.HasMore || getPage1.ProfilesPage.NextCursor == "" {
		t.Fatalf("GET overview profiles page1 = len=%d page=%+v", len(getPage1.Profiles), getPage1.ProfilesPage)
	}
	if len(getPage1.Registrations) != 2 || getPage1.RegistrationsPage == nil || getPage1.RegistrationsPage.Total != 3 || !getPage1.RegistrationsPage.HasMore || getPage1.RegistrationsPage.NextCursor == "" {
		t.Fatalf("GET overview registrations page1 = len=%d page=%+v", len(getPage1.Registrations), getPage1.RegistrationsPage)
	}
	wGet2 := serveSveltosGet(handler, "/api/sveltos/overview?include=registrations&registrationsLimit=2&registrationsCursor="+getPage1.RegistrationsPage.NextCursor, "", "", "same-origin")
	if wGet2.Code != http.StatusOK {
		t.Fatalf("GET paged registrations page2 = %d %s", wGet2.Code, wGet2.Body.String())
	}
	var getPage2 sveltos.Overview
	if err := json.Unmarshal(wGet2.Body.Bytes(), &getPage2); err != nil {
		t.Fatal(err)
	}
	if len(getPage2.Registrations) != 1 || getPage2.RegistrationsPage == nil || getPage2.RegistrationsPage.HasMore || getPage2.RegistrationsPage.PageReset {
		t.Fatalf("GET overview registrations page2 = len=%d page=%+v", len(getPage2.Registrations), getPage2.RegistrationsPage)
	}

	// POST rejects empty targets[], unknown JSON fields, and trailing JSON documents.
	for _, body := range []string{
		`{"include":["profiles"],"targets":[]}`,
		`{"include":["profiles"],"unknownField":true}`,
		`{"include":["profiles"]}{"extra":1}`,
	} {
		wBad := serveSveltosPost(handler, "/api/sveltos/overview", body, "", "", "same-origin")
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("POST %s status = %d %s, want 400", body, wBad.Code, wBad.Body.String())
		}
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

func TestSveltosJoinInventoryAuthExpiryAndRevocation(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), seedOverviewRunningExampleObjects()...)

	var sarFail atomic.Bool
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			if sarFail.Load() {
				return jsonHTTPResponse(http.StatusInternalServerError, `{"message":"sar unavailable"}`), nil
			}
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

	// Page 1 returns authExpiresAt matching the earliest participating expiry.
	w1 := serveSveltosPost(handler, "/api/sveltos/join-inventory", `{"limit":2,"membershipKinds":["active"]}`, "join-alice", "devs", "same-origin")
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
	gotExp, err := time.Parse(time.RFC3339, j1.AuthExpiresAt)
	if err != nil || gotExp.After(aliceExp.Add(time.Second)) {
		t.Fatalf("authExpiresAt = %q, want <= %s", j1.AuthExpiresAt, aliceExp.Format(time.RFC3339))
	}
	for _, r := range j1.Relations {
		if r.Coverage.Status != sveltos.JoinCoverageVerified {
			t.Fatalf("relation must be verified without clusterconfigurations/clusterreports grants: %+v", r)
		}
	}

	// Page 2 with same caller continues cleanly.
	b2, _ := json.Marshal(map[string]any{"limit": 2, "membershipKinds": []string{"active"}, "cursor": j1.NextCursor})
	w2 := serveSveltosPost(handler, "/api/sveltos/join-inventory", string(b2), "join-alice", "devs", "same-origin")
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
	wAuth := serveSveltosPost(handler, "/api/sveltos/join-inventory", string(b2), "join-bob", "ops", "same-origin")
	var jAuth sveltos.JoinInventory
	if wAuth.Code != http.StatusOK || json.Unmarshal(wAuth.Body.Bytes(), &jAuth) != nil {
		t.Fatalf("join-inventory auth change = %d %s", wAuth.Code, wAuth.Body.String())
	}
	if !jAuth.StreamReset || jAuth.ResetReason != sveltos.JoinResetAuthChanged {
		t.Fatalf("different caller = reset=%v reason=%q, want auth_changed", jAuth.StreamReset, jAuth.ResetReason)
	}

	// Same caller whose grant is revoked between pages triggers streamReset + auth_changed.
	seedPerms("join-alice", []string{"devs"}, false, aliceExp)
	wRevoked := serveSveltosPost(handler, "/api/sveltos/join-inventory", string(b2), "join-alice", "devs", "same-origin")
	var jRevoked sveltos.JoinInventory
	if wRevoked.Code != http.StatusOK || json.Unmarshal(wRevoked.Body.Bytes(), &jRevoked) != nil {
		t.Fatalf("join-inventory same-caller revoke = %d %s", wRevoked.Code, wRevoked.Body.String())
	}
	if !jRevoked.StreamReset || jRevoked.ResetReason != sveltos.JoinResetAuthChanged {
		t.Fatalf("same-caller grant revocation = reset=%v reason=%q, want auth_changed", jRevoked.StreamReset, jRevoked.ResetReason)
	}

	// Failed SAR omits authExpiresAt (non-reusable).
	sarFail.Store(true)
	srv.seedUserPerms("join-uncached", []string{"qa"}, &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}, ExpiresAt: aliceExp})
	wFail := serveSveltosPost(handler, "/api/sveltos/join-inventory", `{"limit":2,"membershipKinds":["active"]}`, "join-uncached", "qa", "same-origin")
	var jFail sveltos.JoinInventory
	if wFail.Code != http.StatusOK || json.Unmarshal(wFail.Body.Bytes(), &jFail) != nil {
		t.Fatalf("join-inventory sar-fail = %d %s", wFail.Code, wFail.Body.String())
	}
	if jFail.AuthExpiresAt != "" {
		t.Fatalf("failed SAR must omit authExpiresAt, got %q", jFail.AuthExpiresAt)
	}
}

func TestSveltosProfileDetailCursorsAndContinuation(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	objs := seedOverviewRunningExampleObjects()
	// Add 2 cleanup records for podinfo so cleanupLimit=1 exercises cleanupCursor continuation.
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
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), objs...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// Active targets cursor paging + cleanupLimit=1 cursor continuation.
	wDet1 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&cleanupLimit=1&target=sveltos/fleet/prod-eks", "", "", "same-origin")
	if wDet1.Code != http.StatusOK {
		t.Fatalf("GET profile detail page1 = %d %s", wDet1.Code, wDet1.Body.String())
	}
	var det1 sveltos.ProfileDetail
	if err := json.Unmarshal(wDet1.Body.Bytes(), &det1); err != nil {
		t.Fatal(err)
	}
	if len(det1.Targets.Items) != 1 || !det1.Targets.HasMore || det1.Targets.NextCursor == "" || det1.Targets.PageReset {
		t.Fatalf("detail targets page1 = %+v", det1.Targets)
	}
	if det1.SelectedTarget == nil || det1.SelectedTarget.Membership != sveltos.MembershipActive || det1.SelectedTarget.Target == nil {
		t.Fatalf("detail selectedTarget = %+v", det1.SelectedTarget)
	}
	if len(det1.Cleanup) != 1 || det1.CleanupTotal != 2 || !det1.CleanupTruncated || det1.CleanupCursor == "" {
		t.Fatalf("detail cleanup page1 = len=%d total=%d trunc=%v cur=%q", len(det1.Cleanup), det1.CleanupTotal, det1.CleanupTruncated, det1.CleanupCursor)
	}

	wDet2 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/podinfo?limit=1&cursor="+det1.Targets.NextCursor+"&cleanupLimit=1&cleanupCursor="+det1.CleanupCursor, "", "", "same-origin")
	if wDet2.Code != http.StatusOK {
		t.Fatalf("GET profile detail page2 = %d %s", wDet2.Code, wDet2.Body.String())
	}
	var det2 sveltos.ProfileDetail
	if err := json.Unmarshal(wDet2.Body.Bytes(), &det2); err != nil {
		t.Fatal(err)
	}
	if len(det2.Targets.Items) != 1 || det2.Targets.PageReset {
		t.Fatalf("detail targets page2 = %+v", det2.Targets)
	}
	if len(det2.Cleanup) != 1 || det2.CleanupTruncated || det2.CleanupCursor != "" || det2.Cleanup[0].Ref.Name == det1.Cleanup[0].Ref.Name {
		t.Fatalf("detail cleanup page2 = %+v (page1=%+v)", det2.Cleanup, det1.Cleanup)
	}
}

func TestSveltosHiddenNamespacesByteIdentityAndSARInvariance(t *testing.T) {
	runFixture := func(withHidden bool) (ovGet, ovPost, joinPost, profDetail, hiddenTargetDetail []byte, sarCount int64, hiddenSARs []string) {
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
		seedSyncedCNPGWorkspace(t, sveltosAPIResources(), dynObjs...)

		var reviews atomic.Int64
		var leaked []string
		client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "subjectaccessreviews") {
				reviews.Add(1)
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
		wOvPost := serveSveltosPost(h, "/api/sveltos/overview", `{"include":["profiles","registrations"],"targets":["sveltos/fleet/spoke-a"]}`, "tenant-a", "team-a", "same-origin")
		if wOvPost.Code != http.StatusOK {
			t.Fatalf("overview POST = %d %s", wOvPost.Code, wOvPost.Body.String())
		}
		wJoin := serveSveltosPost(h, "/api/sveltos/join-inventory", `{"membershipKinds":["active","cleanup","removal_preview"]}`, "tenant-a", "team-a", "same-origin")
		if wJoin.Code != http.StatusOK {
			t.Fatalf("join-inventory POST = %d %s", wJoin.Code, wJoin.Body.String())
		}
		wDetail := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/shared-cp", "tenant-a", "team-a", "same-origin")
		if wDetail.Code != http.StatusOK {
			t.Fatalf("profile detail = %d %s", wDetail.Code, wDetail.Body.String())
		}
		wHiddenTarget := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/shared-cp?target=sveltos/private-00/hidden-00", "tenant-a", "team-a", "same-origin")
		if wHiddenTarget.Code != http.StatusOK {
			t.Fatalf("profile detail hidden target = %d %s", wHiddenTarget.Code, wHiddenTarget.Body.String())
		}

		// Strip volatile sessionGen + authExpiresAt so we compare exact deterministic payloads.
		normalize := func(raw []byte) []byte {
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return raw
			}
			delete(m, "sessionGen")
			delete(m, "authExpiresAt")
			b, _ := json.Marshal(m)
			return b
		}
		return normalize(wOvGet.Body.Bytes()), normalize(wOvPost.Body.Bytes()), normalize(wJoin.Body.Bytes()),
			normalize(wDetail.Body.Bytes()), normalize(wHiddenTarget.Body.Bytes()), reviews.Load(), leaked
	}

	ovGetA, ovPostA, joinA, detA, hiddenA, sarA, leakedA := runFixture(false)
	ovGetB, ovPostB, joinB, detB, hiddenB, sarB, leakedB := runFixture(true)

	if len(leakedA) > 0 || len(leakedB) > 0 {
		t.Fatalf("SARs probed hidden namespaces: A=%v B=%v", leakedA, leakedB)
	}
	if sarA != sarB {
		t.Fatalf("SAR review count diverged with hidden namespaces: A=%d, B=%d", sarA, sarB)
	}
	for _, tc := range []struct {
		name string
		a, b []byte
	}{
		{"GET /api/sveltos/overview", ovGetA, ovGetB},
		{"POST /api/sveltos/overview", ovPostA, ovPostB},
		{"POST /api/sveltos/join-inventory", joinA, joinB},
		{"GET /api/sveltos/profiles/.../shared-cp", detA, detB},
		{"GET /api/sveltos/profiles/.../shared-cp?target=sveltos/private-00/hidden-00", hiddenA, hiddenB},
	} {
		if !bytes.Equal(tc.a, tc.b) {
			t.Fatalf("%s diverged when hidden namespaces were added:\nA=%s\nB=%s", tc.name, tc.a, tc.b)
		}
		if strings.Contains(string(tc.b), "private-01") || strings.Contains(string(tc.b), "secret failure") {
			t.Fatalf("%s leaked hidden namespace content: %s", tc.name, tc.b)
		}
	}
}

func TestSveltosSharedWithoutAuthPostOriginAndPin(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
	))
	objs := append(seedOverviewRunningExampleObjects(),
		cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "other", "outside-spoke", nil, map[string]any{"ready": true}),
	)
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), objs...)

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
		wCross := serveSveltosPost(h, path, `{}`, "", "", "cross-site")
		if wCross.Code != http.StatusForbidden {
			t.Fatalf("shared-without-auth cross-site POST %s = %d %s, want 403", path, wCross.Code, wCross.Body.String())
		}
	}

	wOv := serveSveltosPost(h, "/api/sveltos/overview", `{"include":["profiles","registrations"]}`, "", "", "same-origin")
	if wOv.Code != http.StatusOK {
		t.Fatalf("shared-without-auth same-origin POST overview = %d %s", wOv.Code, wOv.Body.String())
	}
	if strings.Contains(wOv.Body.String(), "outside-spoke") {
		t.Fatalf("shared-without-auth overview leaked out-of-pin cluster: %s", wOv.Body.String())
	}

	wJoin := serveSveltosPost(h, "/api/sveltos/join-inventory", `{"membershipKinds":["active"]}`, "", "", "same-origin")
	if wJoin.Code != http.StatusOK {
		t.Fatalf("shared-without-auth same-origin POST join-inventory = %d %s", wJoin.Code, wJoin.Body.String())
	}
	if strings.Contains(wJoin.Body.String(), "outside-spoke") {
		t.Fatalf("shared-without-auth join-inventory leaked out-of-pin cluster: %s", wJoin.Body.String())
	}

	t.Run("collector-denied kind reports radar_forbidden on POST routes", func(t *testing.T) {
		kinds := sveltosAPIResources()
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

		wPostOv := serveSveltosPost(h, "/api/sveltos/overview", `{"include":["profiles","registrations"]}`, "", "", "same-origin")
		if wPostOv.Code != http.StatusOK {
			t.Fatalf("POST overview collector-denied = %d %s", wPostOv.Code, wPostOv.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(wPostOv.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		if cov := ov.Coverage["clusterprofiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("POST overview clusterprofiles coverage = %+v, want radar_forbidden", cov)
		}

		wPostJoin := serveSveltosPost(h, "/api/sveltos/join-inventory", `{"membershipKinds":["active"]}`, "", "", "same-origin")
		if wPostJoin.Code != http.StatusOK {
			t.Fatalf("POST join-inventory collector-denied = %d %s", wPostJoin.Code, wPostJoin.Body.String())
		}
		var inv sveltos.JoinInventory
		if err := json.Unmarshal(wPostJoin.Body.Bytes(), &inv); err != nil {
			t.Fatal(err)
		}
		if cov := inv.Coverage["clusterprofiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("POST join-inventory clusterprofiles coverage = %+v, want radar_forbidden", cov)
		}
	})
}

func TestSveltosExpectedSatisfiedOnNewerRV(t *testing.T) {
	cached := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo", map[string]any{"syncMode": "Continuous"}, nil)
	cached.SetUID("cp-pod-1")
	cached.SetResourceVersion("10")
	srv, dyn := sveltosPauseTestServer(t, Config{ListenAddress: "127.0.0.1"}, cached)
	h := srv.Handler()

	// Warm informer cache at RV "10".
	wWarm := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/podinfo", "", "", "same-origin")
	if wWarm.Code != http.StatusOK {
		t.Fatalf("warm detail = %d %s", wWarm.Code, wWarm.Body.String())
	}

	// Live apiserver already moved from caller's expected RV "11" to newer RV "12" (same UID).
	live := cached.DeepCopy()
	live.SetResourceVersion("12")
	live.SetAnnotations(map[string]string{sveltosPauseAnnotation: "true"})
	dyn.PrependReactor("get", "clusterprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, live.DeepCopy(), nil
	})

	// Profile detail refreshes to live RV "12" but keeps expectedSatisfied=false
	// because RV "12" does not equal expectedResourceVersion "11".
	wDet := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/podinfo?expectedUid=cp-pod-1&expectedResourceVersion=11", "", "", "same-origin")
	if wDet.Code != http.StatusOK {
		t.Fatalf("detail expectedRV = %d %s", wDet.Code, wDet.Body.String())
	}
	var det sveltos.ProfileDetail
	if err := json.Unmarshal(wDet.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	if det.ExpectedSatisfied || det.ResourceVersion != "12" || !det.PauseAnnotationPresent {
		t.Fatalf("detail expectedSatisfied=%v rv=%q pauseAnnotation=%v, want false/12/true", det.ExpectedSatisfied, det.ResourceVersion, det.PauseAnnotationPresent)
	}

	// Exact UID+RV match sets expectedSatisfied=true.
	wDetMatch := serveSveltosGet(h, "/api/sveltos/profiles/clusterprofiles/_/podinfo?expectedUid=cp-pod-1&expectedResourceVersion=12", "", "", "same-origin")
	if wDetMatch.Code != http.StatusOK {
		t.Fatalf("detail matching expectedRV = %d %s", wDetMatch.Code, wDetMatch.Body.String())
	}
	var detMatch sveltos.ProfileDetail
	if err := json.Unmarshal(wDetMatch.Body.Bytes(), &detMatch); err != nil {
		t.Fatal(err)
	}
	if !detMatch.ExpectedSatisfied || detMatch.ResourceVersion != "12" {
		t.Fatalf("matching detail expectedSatisfied=%v rv=%q, want true/12", detMatch.ExpectedSatisfied, detMatch.ResourceVersion)
	}

	// Overview refreshes to live RV "12" and sets expectedSatisfied=false on unequal RV.
	wOv := serveSveltosGet(h, "/api/sveltos/overview?include=profiles&expectedProfile=clusterprofiles/_/podinfo&expectedUid=cp-pod-1&expectedResourceVersion=11", "", "", "same-origin")
	if wOv.Code != http.StatusOK {
		t.Fatalf("overview expectedRV = %d %s", wOv.Code, wOv.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.ExpectedSatisfied {
		t.Fatalf("overview expectedSatisfied = true on unequal RV 12 vs 11, want false")
	}
	var found bool
	for _, p := range ov.Profiles {
		if p.Name == "podinfo" {
			found = true
			if p.ResourceVersion != "12" || !p.PauseAnnotationPresent {
				t.Fatalf("overview podinfo rv=%q pauseAnnotation=%v, want 12/true", p.ResourceVersion, p.PauseAnnotationPresent)
			}
		}
	}
	if !found {
		t.Fatal("podinfo missing from overview")
	}
}

func TestSveltosClusterReportMessageDiffGating(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, sveltosEvidenceAPIResources())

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
					"action":  "Update",
					"message": "--- deployed\n+++ proposed\n- value: old-secret-derived",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "rendered"},
				},
			},
		},
	}}
	msgOnlyNew := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(msgOnlyNew.Object, []any{
		map[string]any{
			"action":  "Update",
			"message": "--- deployed\n+++ proposed\n+ value: rotated-secret-derived",
			"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "rendered"},
		},
	}, "status", "resourceReports")
	msgDiff := k8s.ComputeDiff("ClusterReport", oldRep, msgOnlyNew)
	if msgDiff == nil || len(msgDiff.Fields) == 0 {
		t.Fatalf("expected non-empty message-only ClusterReport diff, got %+v", msgDiff)
	}

	now := time.Now().UTC()
	ctxName := k8s.TimelineClusterContext(k8s.ActiveClusterContext())
	if err := timeline.GetStore().Append(context.Background(), timeline.TimelineEvent{
		ID:             "cr-msg-only",
		Timestamp:      now.Add(-30 * time.Second),
		Source:         timeline.SourceInformer,
		ClusterContext: ctxName,
		Kind:           "ClusterReport",
		APIVersion:     sveltos.ConfigGroup + "/v1beta1",
		Namespace:      "fleet",
		Name:           "secret-dryrun--sveltos--spoke-a",
		EventType:      timeline.EventTypeUpdate,
		Diff:           msgDiff,
	}); err != nil {
		t.Fatal(err)
	}

	srv := newProxyAuthServer(t)

	// Tier 2 caller: has ClusterSummary list access in fleet, DENIED exact ClusterReport list access.
	tier2 := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier2.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	srv.seedUserPerms("tier2-summary-only", nil, tier2)

	// Tier 1 caller: has exact ClusterReport list access in fleet.
	tier1 := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier1.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", true)
	srv.seedUserPerms("tier1-exact-reports", nil, tier1)

	// REST /api/changes: Tier 2 sees 0 events; Tier 1 sees the message-only event.
	reqTier2 := httptest.NewRequest(http.MethodGet, "/api/changes?namespaces=fleet&kind=ClusterReport", nil)
	reqTier2.Header.Set("X-Forwarded-User", "tier2-summary-only")
	wTier2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wTier2, reqTier2)
	if wTier2.Code != http.StatusOK {
		t.Fatalf("tier2 /api/changes = %d %s", wTier2.Code, wTier2.Body.String())
	}
	var tier2Events []timeline.TimelineEvent
	if err := json.Unmarshal(wTier2.Body.Bytes(), &tier2Events); err != nil {
		t.Fatal(err)
	}
	if len(tier2Events) != 0 {
		t.Fatalf("tier2 summary-only caller saw message-only ClusterReport change via /api/changes: %+v", tier2Events)
	}

	reqTier1 := httptest.NewRequest(http.MethodGet, "/api/changes?namespaces=fleet&kind=ClusterReport", nil)
	reqTier1.Header.Set("X-Forwarded-User", "tier1-exact-reports")
	wTier1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wTier1, reqTier1)
	if wTier1.Code != http.StatusOK {
		t.Fatalf("tier1 /api/changes = %d %s", wTier1.Code, wTier1.Body.String())
	}
	var tier1Events []timeline.TimelineEvent
	if err := json.Unmarshal(wTier1.Body.Bytes(), &tier1Events); err != nil {
		t.Fatal(err)
	}
	if len(tier1Events) != 1 {
		t.Fatalf("tier1 exact-reports caller expected 1 event via /api/changes, got %d", len(tier1Events))
	}

	// meaningfulchanges.Recent (shared by MCP get_changes + issues): Tier 2 gets 0, Tier 1 gets 1.
	ctxTier2 := auth.ContextWithUser(context.Background(), &auth.User{Username: "tier2-summary-only"})
	resTier2, err := meaningfulchanges.Recent(ctxTier2, meaningfulchanges.Query{
		Namespaces: []string{"fleet"},
		Kinds:      []string{"ClusterReport"},
		Since:      time.Hour,
		Allow:      srv.recentChangeReadFilter(ctxTier2),
		Viewer:     srv.recentChangeViewer(ctxTier2),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resTier2.Changes) != 0 {
		t.Fatalf("tier2 meaningfulchanges.Recent leaked message-only ClusterReport event: %+v", resTier2.Changes)
	}

	ctxTier1 := auth.ContextWithUser(context.Background(), &auth.User{Username: "tier1-exact-reports"})
	resTier1, err := meaningfulchanges.Recent(ctxTier1, meaningfulchanges.Query{
		Namespaces: []string{"fleet"},
		Kinds:      []string{"ClusterReport"},
		Since:      time.Hour,
		Allow:      srv.recentChangeReadFilter(ctxTier1),
		Viewer:     srv.recentChangeViewer(ctxTier1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resTier1.Changes) != 1 {
		t.Fatalf("tier1 meaningfulchanges.Recent expected 1 event, got %+v", resTier1.Changes)
	}
}

func TestSveltosOverviewContinuationIndependentAuthDigestAndWriteHint(t *testing.T) {
	cpAlpha := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "alpha",
		map[string]any{"syncMode": "Continuous"},
		map[string]any{},
	)
	cpAlpha.SetUID("cp-alpha-1")
	cpAlpha.SetResourceVersion("5")

	cpPod := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo",
		map[string]any{"syncMode": "Continuous"},
		map[string]any{},
	)
	cpPod.SetUID("cp-pod-1")
	cpPod.SetResourceVersion("10")

	sc := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-a",
		map[string]any{},
		map[string]any{"ready": true, "connectionStatus": "Healthy"},
	)
	sc.SetUID("sc-1")

	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}:  "ClusterProfileList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}:         "ProfileList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}: "ClusterSummaryList",
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}: "SveltosClusterList",
	}, cpAlpha, cpPod, sc)
	if err := k8s.InitTestDynamicResourceCache(dyn, sveltosAPIResources()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()

	// Warm informer cache with stale RV "10" for podinfo.
	wWarm := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations", "", "", "same-origin")
	if wWarm.Code != http.StatusOK {
		t.Fatalf("warm overview = %d %s", wWarm.Code, wWarm.Body.String())
	}

	// Live apiserver has podinfo paused at RV "11" while the informer still holds RV "10".
	livePod := cpPod.DeepCopy()
	livePod.SetResourceVersion("11")
	livePod.SetAnnotations(map[string]string{sveltosPauseAnnotation: "true"})
	dyn.PrependReactor("get", "clusterprofiles", func(act k8stesting.Action) (bool, runtime.Object, error) {
		if g, ok := act.(k8stesting.GetAction); ok && g.GetName() == "podinfo" {
			return true, livePod.DeepCopy(), nil
		}
		return false, nil, nil
	})

	// Page 0 reads profiles + registrations with limit=1 and the write hint.
	wPage0 := serveSveltosGet(h,
		"/api/sveltos/overview?include=profiles,registrations&limit=1&expectedProfile=clusterprofiles/_/podinfo&expectedUid=cp-pod-1&expectedResourceVersion=11",
		"", "", "same-origin",
	)
	if wPage0.Code != http.StatusOK {
		t.Fatalf("page0 = %d %s", wPage0.Code, wPage0.Body.String())
	}
	var page0 sveltos.Overview
	if err := json.Unmarshal(wPage0.Body.Bytes(), &page0); err != nil {
		t.Fatal(err)
	}
	if page0.Partial {
		t.Fatalf("page0.Partial = true on complete inventory, want false (only truncated should reflect paging)")
	}
	if !page0.Truncated || page0.ProfilesPage == nil || !page0.ProfilesPage.HasMore || page0.ProfilesPage.NextCursor == "" {
		t.Fatalf("page0 paging = truncated=%v page=%+v", page0.Truncated, page0.ProfilesPage)
	}
	if !page0.ExpectedSatisfied {
		t.Fatalf("page0 ExpectedSatisfied = false, want true")
	}
	if len(page0.Profiles) != 1 || page0.Profiles[0].Name != "podinfo" || page0.Profiles[0].ResourceVersion != "11" || !page0.Profiles[0].PauseAnnotationPresent {
		t.Fatalf("page0 profiles = %+v, want refreshed paused podinfo@11", page0.Profiles)
	}

	// Continuation reads only include=profiles with the cursor from page 0 + the same write hint.
	// It must NOT trigger pageReset despite omitting registrations, and must deliver page 1 cleanly.
	wPage1 := serveSveltosGet(h,
		"/api/sveltos/overview?include=profiles&limit=1&cursor="+page0.ProfilesPage.NextCursor+"&expectedProfile=clusterprofiles/_/podinfo&expectedUid=cp-pod-1&expectedResourceVersion=11",
		"", "", "same-origin",
	)
	if wPage1.Code != http.StatusOK {
		t.Fatalf("page1 = %d %s", wPage1.Code, wPage1.Body.String())
	}
	var page1 sveltos.Overview
	if err := json.Unmarshal(wPage1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if page1.ProfilesPage == nil || page1.ProfilesPage.PageReset || page1.ProfilesPage.HasMore {
		t.Fatalf("page1 ProfilesPage = %+v, want pageReset=false hasMore=false", page1.ProfilesPage)
	}
	if page1.Partial || page1.Truncated {
		t.Fatalf("page1 partial=%v truncated=%v, want false/false", page1.Partial, page1.Truncated)
	}
	if !page1.ExpectedSatisfied {
		t.Fatalf("page1 ExpectedSatisfied = false, want true")
	}
	if len(page1.Profiles) != 1 || page1.Profiles[0].Name != "alpha" {
		t.Fatalf("page1 profiles = %+v, want [alpha]", page1.Profiles)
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
	if err := k8s.InitTestDynamicResourceCache(dyn, sveltosEvidenceAPIResources()); err != nil {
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
	if page0.ProfilesPage == nil || !page0.ProfilesPage.HasMore || page0.ProfilesPage.NextCursor == "" || page0.ProfilesPage.Revision == "" {
		t.Fatalf("page0 ProfilesPage = %+v, want cursor + revision", page0.ProfilesPage)
	}

	// Following profilesPage.nextCursor with include=profiles (omitting destinations)
	// must NOT reset because destinations only bind the registrations filter hash.
	wPage1 := serveSveltosGet(h, "/api/sveltos/overview?include=profiles&limit=1&cursor="+page0.ProfilesPage.NextCursor, "", "", "same-origin")
	if wPage1.Code != http.StatusOK {
		t.Fatalf("page1 = %d %s", wPage1.Code, wPage1.Body.String())
	}
	var page1 sveltos.Overview
	if err := json.Unmarshal(wPage1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if page1.ProfilesPage == nil || page1.ProfilesPage.PageReset || page1.ProfilesPage.HasMore || page1.ProfilesPage.Partial {
		t.Fatalf("page1 ProfilesPage = %+v, want pageReset=false hasMore=false partial=false", page1.ProfilesPage)
	}
	if len(page1.Profiles) != 1 || page1.Profiles[0].Name != "podinfo" {
		t.Fatalf("page1 profiles = %+v, want [podinfo]", page1.Profiles)
	}

	// A well-formed cursor for a different filter hash resets cleanly and returns
	// the fresh page's own non-partial metadata and revision.
	wReset := serveSveltosGet(h, "/api/sveltos/overview?include=profiles&namespaces=fleet&limit=1&cursor="+page0.ProfilesPage.NextCursor, "", "", "same-origin")
	if wReset.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", wReset.Code, wReset.Body.String())
	}
	var resetOv sveltos.Overview
	if err := json.Unmarshal(wReset.Body.Bytes(), &resetOv); err != nil {
		t.Fatal(err)
	}
	if resetOv.ProfilesPage == nil || !resetOv.ProfilesPage.PageReset || resetOv.ProfilesPage.Partial || resetOv.ProfilesPage.Revision == "" || resetOv.ProfilesPage.Total != 2 {
		t.Fatalf("reset ProfilesPage = %+v, want pageReset=true partial=false total=2 revision", resetOv.ProfilesPage)
	}
}

func TestSveltosOverviewExplicitOutsidePinBoundedSARs(t *testing.T) {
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
	if err := k8s.InitTestDynamicResourceCache(dyn, sveltosEvidenceAPIResources()); err != nil {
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
	// Seed namespace visibility only (no Sveltos canI entries) so Sveltos RBAC
	// checks start cold without triggering unrelated namespace discovery SARs.
	srv.seedUserPerms("cold-get-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}})
	srv.seedUserPerms("cold-post-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}})
	h := srv.Handler()

	// Cold GET with 80 explicit namespaces must stay within the 48-check base budget (64 with destinations).
	sarCalls.Store(0)
	wGet := serveSveltosGet(h, "/api/sveltos/overview?include=profiles,registrations&namespaces="+strings.Join(explicitNS, ","), "cold-get-user", "", "same-origin")
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", wGet.Code, wGet.Body.String())
	}
	if got := sarCalls.Load(); got > 48 {
		t.Fatalf("GET cold SAR count = %d, want <= 48", got)
	}

	// Cold POST with 80 explicit namespaces + destinations must stay within MaxAccessChecks (64).
	sarCalls.Store(0)
	postBody, _ := json.Marshal(map[string]any{
		"include":    []string{"profiles", "registrations", "destinations"},
		"namespaces": explicitNS,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/sveltos/overview", bytes.NewReader(postBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-User", "cold-post-user")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	wPost := httptest.NewRecorder()
	h.ServeHTTP(wPost, req)
	if wPost.Code != http.StatusOK {
		t.Fatalf("POST status=%d body=%s", wPost.Code, wPost.Body.String())
	}
	if got := sarCalls.Load(); got > readscope.MaxAccessChecks {
		t.Fatalf("POST cold SAR count = %d, want <= %d", got, readscope.MaxAccessChecks)
	}
}

func TestSveltosAndWorkloadHealthCapAuthExpiresAtTokenReviewDeadline(t *testing.T) {
	cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo", nil, map[string]any{
		"matchingClusters": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks"},
		},
	})
	csum := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "fleet", "podinfo-sveltos-prod-eks", map[string]any{
		"clusterNamespace": "fleet",
		"clusterName":      "prod-eks",
		"clusterType":      "Sveltos",
	}, map[string]any{
		"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
	})
	csum.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: sveltos.ConfigGroup + "/v1beta1",
		Kind:       "ClusterProfile",
		Name:       "podinfo",
		UID:        "cp-uid",
	}})
	cp.SetUID("cp-uid")
	cc := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterConfiguration", "fleet", "sveltos--prod-eks", nil, map[string]any{
		"status": map[string]any{"clusterProfileResources": []any{}},
	})
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "fleet"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	cs := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}, pod)
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "subjectaccessreviews") {
			var sar authzv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			sar.Status.Allowed = true
			raw, _ := json.Marshal(sar)
			return jsonHTTPResponse(http.StatusCreated, string(raw)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })
	useTestResourceCache(t, cs)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), sveltosOverviewTestListKinds(), cp, csum, cc)
	if err := k8s.InitTestDynamicResourceCache(dyn, sveltosEvidenceAPIResources()); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	t.Setenv("RADAR_CLOUD_MODE", "true")
	prevCred := pkgauth.CurrentCredentialMode()
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(prevCred) })

	shortExp := time.Now().UTC().Add(5 * time.Second).Truncate(time.Second)
	var reviewerExp time.Time
	srv := New(Config{
		AuthConfig: auth.Config{
			Mode:         "proxy",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
			TokenReviewer: func(context.Context, string) (*auth.User, error) {
				return &auth.User{
					Username:             "oidc:alice",
					Groups:               []string{"system:authenticated"},
					TokenReviewExpiresAt: reviewerExp,
				}, nil
			},
		},
	})
	t.Cleanup(srv.Stop)
	h := cloud.AuthenticatedTunnelHandler(srv.Handler())

	// Seed long-lived RBAC entries (5m) while token review expires in 5s.
	perms := &auth.UserPermissions{}
	for _, spec := range []struct{ verb, group, res, ns string }{
		{"list", sveltos.ConfigGroup, "clusterprofiles", ""},
		{"list", sveltos.ConfigGroup, "profiles", ""},
		{"list", sveltos.ConfigGroup, "clustersummaries", ""},
		{"list", sveltos.ConfigGroup, "clusterconfigurations", ""},
		{"list", sveltos.ConfigGroup, "clusterreports", ""},
		{"list", sveltos.ClusterGroup, "sveltosclusters", ""},
		{"list", sveltos.CAPIGroup, "clusters", ""},
		{"get", "", "pods", "fleet"},
		{"list", "", "pods", "fleet"},
		{"list", "", "pods", ""},
	} {
		perms.SetCanI(spec.verb, spec.group, spec.res, spec.ns, true)
	}
	srv.seedUserPerms("oidc:alice", []string{"system:authenticated"}, perms)

	postAsTokenUser := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-User", "oidc:alice")
		req.Header.Set("X-Forwarded-Groups", "radar:owner")
		req.Header.Set(pkgauth.UserTokenHeader, "tok-alice")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	joinBody := `{"namespaces":["fleet"]}`
	appliedBody := `{"targets":[{"key":"sveltos/fleet/prod-eks","profiles":[{"kind":"ClusterProfile","name":"podinfo"}]}]}`
	healthBody := `{"items":[{"claimId":"c1","ref":{"kind":"Pod","namespace":"fleet","name":"web"}}]}`

	reviewerExp = shortExp
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"join-inventory", "/api/sveltos/join-inventory", joinBody},
		{"applied", "/api/sveltos/applied", appliedBody},
		{"workloads-health", "/api/workloads/health", healthBody},
	} {
		rec := postAsTokenUser(tc.path, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		var env struct {
			AuthExpiresAt string `json:"authExpiresAt"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s json: %v", tc.name, err)
		}
		got, err := time.Parse(time.RFC3339, env.AuthExpiresAt)
		if err != nil {
			t.Fatalf("%s authExpiresAt=%q parse err: %v", tc.name, env.AuthExpiresAt, err)
		}
		if got.After(shortExp) {
			t.Fatalf("%s authExpiresAt=%v exceeds token review deadline %v", tc.name, got, shortExp)
		}
	}

	// Zero TokenReviewExpiresAt on a bearer-token user must omit authExpiresAt.
	reviewerExp = time.Time{}
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"join-inventory", "/api/sveltos/join-inventory", joinBody},
		{"applied", "/api/sveltos/applied", appliedBody},
		{"workloads-health", "/api/workloads/health", healthBody},
	} {
		rec := postAsTokenUser(tc.path, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s zero-exp status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		var env struct {
			AuthExpiresAt string `json:"authExpiresAt"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s zero-exp json: %v", tc.name, err)
		}
		if env.AuthExpiresAt != "" {
			t.Fatalf("%s zero-exp authExpiresAt=%q, want omitted", tc.name, env.AuthExpiresAt)
		}
	}
}
