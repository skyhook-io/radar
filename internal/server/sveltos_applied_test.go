package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func setupSveltosAppliedTestCluster(t *testing.T, sarClient *kubernetes.Clientset, namespaces []string, dynObjs []runtime.Object) {
	t.Helper()
	var typedObjs []runtime.Object
	for _, ns := range namespaces {
		typedObjs = append(typedObjs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(typedObjs...)); err != nil {
		t.Fatalf("init typed cache: %v", err)
	}
	if sarClient != nil {
		prevClient := k8s.SetTestClient(sarClient)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })
	}

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	pGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	cfgGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterconfigurations"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta1", Resource: "clusters"}
	listKinds := map[schema.GroupVersionResource]string{
		cpGVR: "ClusterProfileList", pGVR: "ProfileList", sumGVR: "ClusterSummaryList",
		cfgGVR: "ClusterConfigurationList", scGVR: "SveltosClusterList", capiGVR: "ClusterList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	verbs := []string{"get", "list", "watch"}
	resources := []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterConfiguration", Name: "clusterconfigurations", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true, Verbs: verbs},
		{Group: sveltos.CAPIGroup, Version: "v1beta1", Kind: "Cluster", Name: "clusters", Namespaced: true, Verbs: verbs},
	}
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(10 * time.Second):
		t.Fatal("CRD discovery timed out")
	}
	for _, gvr := range []schema.GroupVersionResource{cpGVR, pGVR, sumGVR, cfgGVR, scGVR} {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("sync %s failed: %v", gvr.Resource, err)
		}
	}
}

func servePostJSON(handler http.Handler, path string, body any, user, groups, secFetchSite string) *httptest.ResponseRecorder {
	return servePostJSONWithHeaders(handler, path, body, user, groups, secFetchSite, "", "")
}

func servePostJSONWithHeaders(handler http.Handler, path string, body any, user, groups, secFetchSite, origin, host string) *httptest.ResponseRecorder {
	var payload []byte
	switch b := body.(type) {
	case string:
		payload = []byte(b)
	case []byte:
		payload = b
	default:
		payload, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, bytes.NewReader(payload))
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Forwarded-User", user)
	}
	if groups != "" {
		req.Header.Set("X-Forwarded-Groups", groups)
	}
	if secFetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", secFetchSite)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestSveltosAppliedHandler_ExactConfigGateRedactionAndRotation(t *testing.T) {
	regFleet := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	regDeniedCfg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "team-no-cfg", "name": "locked-cluster", "uid": "sc-lock-1"},
	}}
	cpPodinfo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "podinfo", "uid": "cp-pod-1"},
		"spec":     map[string]any{"syncMode": "ContinuousWithDriftDetection"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
			},
		},
	}}
	cpDry := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "guardrails-next", "uid": "cp-dry-1"},
		"spec":     map[string]any{"syncMode": "DryRun"},
	}}
	cfgFleet := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "sveltos--prod-eks", "uid": "cfg-eks-1",
			"labels":          map[string]any{"projectsveltos.io/cluster-name": "prod-eks", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "podinfo", "uid": "cp-pod-1"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "podinfo",
				"Features": []any{
					map[string]any{
						"featureID": "Resources",
						"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "edge", "name": "podinfo", "deploymentType": "Remote", "lastAppliedTime": "2026-12-08T17:58:10Z"}},
					},
					map[string]any{
						"featureID": "Helm",
						"charts":    []any{map[string]any{"namespace": "podinfo", "releaseName": "podinfo", "chartVersion": "1.0.0", "repoURL": "https://bot:topsecret@charts.example.com/repo"}},
					},
				},
			}},
		},
	}}
	cfgLocked := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "team-no-cfg", "name": "sveltos--locked-cluster", "uid": "cfg-lock-1",
			"labels":          map[string]any{"projectsveltos.io/cluster-name": "locked-cluster", "projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "podinfo", "uid": "cp-pod-1"}},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{map[string]any{
				"clusterProfileName": "podinfo",
				"Features": []any{map[string]any{
					"featureID": "Resources",
					"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "secret", "name": "never-leak"}},
				}},
			}},
		},
	}}

	var srv *Server
	var failSAR atomic.Bool
	earlierExp := time.Now().UTC().Add(35 * time.Second).Truncate(time.Second)
	laterExp := time.Now().UTC().Add(95 * time.Second).Truncate(time.Second)

	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if failSAR.Load() {
			return jsonHTTPResponse(http.StatusInternalServerError, `{"kind":"Status","status":"Failure","code":500}`), nil
		}
		var sar authv1.SubjectAccessReview
		_ = json.NewDecoder(req.Body).Decode(&sar)
		ra := sar.Spec.ResourceAttributes
		// Rotate alice's permission entry mid-request during Stage 1 (profiles SAR)
		// before Stage 3 (clusterconfigurations SAR) runs, proving authExpiresAt
		// captures the minimum across all entries used during the request.
		if ra != nil && ra.Resource == "profiles" && srv != nil {
			rotated := &auth.UserPermissions{AllowedNamespaces: []string{"fleet", "team-no-cfg"}}
			rotated.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
			k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, rotated)
			if got := k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Get("alice", nil); got != nil {
				got.ExpiresAt = earlierExp
			}
		}
		allowed := false
		if sar.Spec.User == "alice" && ra != nil {
			switch ra.Resource {
			case "clusterprofiles":
				allowed = true
			case "clusterconfigurations":
				// Explicitly ALLOW fleet, DENY team-no-cfg even though team-no-cfg IS in alice's visible namespaces!
				allowed = ra.Namespace == "fleet"
			default:
				allowed = ra.Namespace == "fleet" || ra.Namespace == "team-no-cfg"
			}
		}
		resp, _ := json.Marshal(authv1.SubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}})
		return jsonHTTPResponse(http.StatusCreated, string(resp)), nil
	})

	setupSveltosAppliedTestCluster(t, sarClient, []string{"fleet", "team-no-cfg"}, []runtime.Object{
		regFleet, regDeniedCfg, cpPodinfo, cpDry, cfgFleet, cfgLocked,
	})

	srv = newProxyAuthServer(t)
	alicePerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet", "team-no-cfg"}}
	alicePerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alicePerms)
	if got := k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Get("alice", nil); got != nil {
		got.ExpiresAt = laterExp
	}

	reqBody := sveltosAppliedRequest{
		IncludeDisplayMeta: true,
		Targets: []sveltosAppliedTargetReq{
			{
				Key: "sveltos/fleet/prod-eks", UID: "sc-eks-1",
				Profiles: []sveltosAppliedProfileReq{
					{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"},
					{Kind: "ClusterProfile", Name: "guardrails-next", UID: "cp-dry-1"},
					{Kind: "Profile", Namespace: "fleet", Name: "ns-prof", UID: "p-1"},
				},
			},
			{
				// Visible namespace, but exact ClusterConfiguration access denied!
				Key: "sveltos/team-no-cfg/locked-cluster", UID: "sc-lock-1",
				Profiles: []sveltosAppliedProfileReq{{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"}},
			},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if len(w.Body.Bytes()) > sveltos.MaxAppliedBatchResponseBytes {
		t.Fatalf("response exceeded 1 MiB: %d", len(w.Body.Bytes()))
	}
	if strings.Contains(w.Body.String(), "never-leak") || strings.Contains(w.Body.String(), "topsecret") {
		t.Fatalf("response leaked denied ClusterConfiguration resource or repoURL password: %s", w.Body.String())
	}

	var got sveltosAppliedResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AuthExpiresAt != earlierExp.Format(time.RFC3339) {
		t.Fatalf("authExpiresAt = %q, want rotated earlier expiry %q", got.AuthExpiresAt, earlierExp.Format(time.RFC3339))
	}
	assertValidCoverageMap(t, got.Coverage)

	byKey := map[string]sveltos.AppliedBatchItem{}
	for _, it := range got.Items {
		byKey[it.Target.Namespace+"/"+it.Profile.Name] = it
	}
	if vis := byKey["fleet/podinfo"]; vis.OwnerBinding != sveltos.OwnerBindingBound || vis.HealthEligibility != sveltos.HealthEligibilityEligible || len(vis.Charts) != 1 || !strings.Contains(vis.Charts[0].RepoURL, "[REDACTED]") {
		t.Fatalf("fleet/podinfo = %+v", vis)
	}
	if dry := byKey["fleet/guardrails-next"]; dry.OwnerBinding != sveltos.OwnerBindingBound || dry.HealthEligibility != sveltos.HealthEligibilityDryRun {
		t.Fatalf("fleet/guardrails-next = %+v", dry)
	}
	if denied := byKey["team-no-cfg/podinfo"]; denied.CollectionState != sveltos.AppliedStateUnavailable || denied.UnavailableCode != readreason.UserForbidden || len(denied.Resources) != 0 {
		t.Fatalf("denied ClusterConfiguration in visible ns = %+v, want unavailable/user_forbidden", denied)
	}

	// Unanswered SAR (500) must omit authExpiresAt completely.
	failSAR.Store(true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("bob", nil, &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}})
	wFail := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "bob", "", "same-origin")
	if wFail.Code != http.StatusOK {
		t.Fatalf("failed SAR status = %d", wFail.Code)
	}
	var failResp sveltosAppliedResponse
	_ = json.Unmarshal(wFail.Body.Bytes(), &failResp)
	if failResp.AuthExpiresAt != "" {
		t.Fatalf("unanswered SAR must omit authExpiresAt, got %q", failResp.AuthExpiresAt)
	}

	// Conflicting duplicate pair (same target+profile, different UID) -> 400.
	dupConflict := sveltosAppliedRequest{
		Targets: []sveltosAppliedTargetReq{
			{Key: "sveltos/fleet/prod-eks", UID: "sc-eks-1", Profiles: []sveltosAppliedProfileReq{{Kind: "ClusterProfile", Name: "podinfo", UID: "uid-a"}}},
			{Key: "sveltos/fleet/prod-eks", UID: "sc-eks-1", Profiles: []sveltosAppliedProfileReq{{Kind: "ClusterProfile", Name: "podinfo", UID: "uid-b"}}},
		},
	}
	if wDup := servePostJSON(srv.Handler(), "/api/sveltos/applied", dupConflict, "alice", "", "same-origin"); wDup.Code != http.StatusBadRequest {
		t.Fatalf("conflicting duplicate pair status = %d, want 400", wDup.Code)
	}

	// Empty targets (400), wildcard (400), >256 KiB (413).
	if w400 := servePostJSON(srv.Handler(), "/api/sveltos/applied", `{"targets":[]}`, "alice", "", "same-origin"); w400.Code != http.StatusBadRequest {
		t.Fatalf("empty targets = %d, want 400", w400.Code)
	}
	if wWild := servePostJSON(srv.Handler(), "/api/sveltos/applied", `{"targets":[{"key":"sveltos/*/prod","profiles":[{"kind":"ClusterProfile","name":"podinfo"}]}]}`, "alice", "", "same-origin"); wWild.Code != http.StatusBadRequest {
		t.Fatalf("wildcard = %d, want 400", wWild.Code)
	}
	hugeBody := `{"targets":[{"key":"` + strings.Repeat("a", sveltos.MaxAppliedBatchRequestBytes+1024) + `"}]}`
	if w413 := servePostJSON(srv.Handler(), "/api/sveltos/applied", hugeBody, "alice", "", "same-origin"); w413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413", w413.Code)
	}
}

func TestSveltosAppliedHandler_SharedWithoutAuthOriginsAndCursorReset(t *testing.T) {
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "podinfo", "uid": "cp-pod-1"},
	}}
	setupSveltosAppliedTestCluster(t, nil, []string{"fleet"}, []runtime.Object{reg, cp})

	srv := New(Config{ListenAddress: "0.0.0.0", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := sveltosAppliedRequest{
		Targets: []sveltosAppliedTargetReq{{
			Key: "sveltos/fleet/prod-eks", UID: "sc-eks-1",
			Profiles: []sveltosAppliedProfileReq{{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"}},
		}},
	}

	// Both cross-site and same-site foreign Origin must be blocked (403).
	if wCross := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "cross-site"); wCross.Code != http.StatusForbidden {
		t.Fatalf("cross-site status = %d, want 403", wCross.Code)
	}
	if wSameSiteForeign := servePostJSONWithHeaders(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "same-site", "https://evil.example.com", "radar.example.com"); wSameSiteForeign.Code != http.StatusForbidden {
		t.Fatalf("same-site foreign Origin status = %d, want 403", wSameSiteForeign.Code)
	}

	wSame := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "same-origin")
	if wSame.Code != http.StatusOK {
		t.Fatalf("same-origin status = %d body = %s", wSame.Code, wSame.Body.String())
	}
	var got sveltosAppliedResponse
	_ = json.Unmarshal(wSame.Body.Bytes(), &got)
	if got.AuthExpiresAt != "" {
		t.Fatalf("auth-off must omit authExpiresAt, got %q", got.AuthExpiresAt)
	}

	// Stale sessionGen structured cursor resets cleanly to page 0.
	reqBody.Cursor = encodeAppliedCursor(appliedBatchCursor{
		V: 1, ManagerSessionGen: "stale-gen", InputDigest: "x", AuthDigest: "y", OrderRevision: "z",
		PairKey: sveltos.AppliedPairCursorKey{TargetName: "prod-eks", ProfileName: "podinfo"}, ItemOffset: 5,
	})
	wReset := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "same-origin")
	var resetResp sveltosAppliedResponse
	_ = json.Unmarshal(wReset.Body.Bytes(), &resetResp)
	if !resetResp.StreamReset || resetResp.ResetReason != "connection_changed" || len(resetResp.Items) != 1 {
		t.Fatalf("expected streamReset connection_changed, got %+v", resetResp)
	}
}

func TestRequestAuthState_StagedBudgetExpiryAndReportCheckerParity(t *testing.T) {
	setupSveltosAppliedTestCluster(t, nil, []string{"fleet"}, nil)
	srv := newProxyAuthServer(t)

	exp := time.Now().UTC().Add(45 * time.Second).Truncate(time.Second)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("carol", nil, perms)
	if got := k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Get("carol", nil); got != nil {
		got.ExpiresAt = exp
	}

	// Exhausted StagedBudget on requestAuthState forces Tier 3 structure fallback
	// on clusterreports via computeSearchKindRBACWith and must omit authExpiresAt.
	tracker := &authExpiryTracker{}
	zeroBudget := readscope.NewStagedBudget(0)
	req := httptest.NewRequest(http.MethodPost, "/api/workloads/health", nil)
	req = req.WithContext(k8s.CaptureConnection(auth.ContextWithUser(req.Context(), &auth.User{Username: "carol"})))
	req = withRequestAuthState(req, tracker, zeroBudget)

	_, _ = srv.getUserNamespacesWithStatus(req, nil)
	if tracker.expiresAt() != exp.Format(time.RFC3339) {
		t.Fatalf("expiresAt after namespace lookup = %q, want %q", tracker.expiresAt(), exp.Format(time.RFC3339))
	}
	gate := srv.computeSearchKindRBAC(req)
	allowed, _, _ := gate([]string{"fleet"}, sveltos.ConfigGroup, "clusterreports")
	if len(allowed) != 1 || allowed[0] != "fleet" {
		t.Fatalf("expected Tier 3 structure admission for fleet, got allowed=%v", allowed)
	}
	if tracker.expiresAt() != "" {
		t.Fatalf("Tier 3 structure fallback on exhausted StagedBudget must omit authExpiresAt, got %q", tracker.expiresAt())
	}

	// Cached exact grant records expiry through sveltosReportAccessChecker without spending budget.
	perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", true)
	tracker2 := &authExpiryTracker{}
	req2 := httptest.NewRequest(http.MethodPost, "/api/workloads/health", nil)
	req2 = req2.WithContext(k8s.CaptureConnection(auth.ContextWithUser(req2.Context(), &auth.User{Username: "carol"})))
	req2 = withRequestAuthState(req2, tracker2, readscope.NewStagedBudget(0))
	gate2 := srv.computeSearchKindRBAC(req2)
	allowed2, _, unchecked2 := gate2([]string{"fleet"}, sveltos.ConfigGroup, "clusterreports")
	if len(allowed2) != 1 || len(unchecked2) != 0 || tracker2.expiresAt() != exp.Format(time.RFC3339) {
		t.Fatalf("cached report grant got allowed=%v unchecked=%v exp=%q, want exp=%q", allowed2, unchecked2, tracker2.expiresAt(), exp.Format(time.RFC3339))
	}
}
