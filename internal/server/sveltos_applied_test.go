package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
		cpGVR:   "ClusterProfileList",
		pGVR:    "ProfileList",
		sumGVR:  "ClusterSummaryList",
		cfgGVR:  "ClusterConfigurationList",
		scGVR:   "SveltosClusterList",
		capiGVR: "ClusterList",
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
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestSveltosAppliedHandler_AuthExpiryViewerRBACAndValidation(t *testing.T) {
	regFleet := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	regSecret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "hidden-ns", "name": "priv-cluster", "uid": "sc-priv-1"},
	}}
	cpPodinfo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "podinfo", "uid": "cp-pod-1"},
		"spec":       map[string]any{"syncMode": "ContinuousWithDriftDetection"},
	}}
	cpDry := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next", "uid": "cp-dry-1"},
		"spec":       map[string]any{"syncMode": "DryRun"},
	}}
	cfgFleet := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "sveltos--prod-eks",
			"uid":       "cfg-eks-1",
			"labels": map[string]any{
				"projectsveltos.io/cluster-name": "prod-eks",
				"projectsveltos.io/cluster-type": "Sveltos",
			},
			"ownerReferences": []any{
				map[string]any{"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "podinfo", "uid": "cp-pod-1"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "podinfo",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "edge", "name": "podinfo", "deploymentType": "Remote", "lastAppliedTime": "2026-12-08T17:58:10Z"},
							},
						},
					},
				},
			},
		},
	}}
	cfgHidden := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterConfiguration",
		"metadata": map[string]any{
			"namespace": "hidden-ns",
			"name":      "sveltos--priv-cluster",
			"uid":       "cfg-priv-1",
			"labels": map[string]any{
				"projectsveltos.io/cluster-name": "priv-cluster",
				"projectsveltos.io/cluster-type": "Sveltos",
			},
			"ownerReferences": []any{
				map[string]any{"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "podinfo", "uid": "cp-pod-1"},
			},
		},
		"status": map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "podinfo",
					"Features": []any{
						map[string]any{
							"featureID": "Resources",
							"resources": []any{
								map[string]any{"group": "apps", "kind": "Deployment", "namespace": "secret-app", "name": "top-secret"},
							},
						},
					},
				},
			},
		},
	}}

	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		var sar authv1.SubjectAccessReview
		_ = json.NewDecoder(req.Body).Decode(&sar)
		allowed := sar.Spec.User == "alice" && sar.Spec.ResourceAttributes != nil &&
			(sar.Spec.ResourceAttributes.Resource == "clusterprofiles" ||
				sar.Spec.ResourceAttributes.Namespace == "fleet")
		resp, _ := json.Marshal(authv1.SubjectAccessReview{
			Status: authv1.SubjectAccessReviewStatus{Allowed: allowed},
		})
		return jsonHTTPResponse(http.StatusCreated, string(resp)), nil
	})

	setupSveltosAppliedTestCluster(t, sarClient, []string{"fleet", "hidden-ns"}, []runtime.Object{
		regFleet, regSecret, cpPodinfo, cpDry, cfgFleet, cfgHidden,
	})

	srv := newProxyAuthServer(t)
	alicePerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	alicePerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	k8s.PermissionCacheFor(k8s.CaptureConnection(t.Context()), srv.permCache).Set("alice", nil, alicePerms)
	wantExp := alicePerms.ExpiresAt.UTC().Format(time.RFC3339)

	reqBody := sveltosAppliedRequest{
		Targets: []sveltosAppliedTargetReq{
			{
				Key: "sveltos/fleet/prod-eks",
				UID: "sc-eks-1",
				Profiles: []sveltosAppliedProfileReq{
					{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"},
					{Kind: "ClusterProfile", Name: "guardrails-next", UID: "cp-dry-1"},
				},
			},
			{
				Key: "sveltos/hidden-ns/priv-cluster",
				UID: "sc-priv-1",
				Profiles: []sveltosAppliedProfileReq{
					{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"},
				},
			},
		},
	}

	w := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "alice", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}

	var got sveltosAppliedResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionGen == "" {
		t.Fatalf("expected non-empty sessionGen")
	}
	if got.AuthExpiresAt != wantExp {
		t.Fatalf("authExpiresAt = %q, want %q", got.AuthExpiresAt, wantExp)
	}
	assertValidCoverageMap(t, got.Coverage)

	if len(got.Items) != 3 {
		t.Fatalf("got %d items, want 3: %+v", len(got.Items), got.Items)
	}
	byKey := map[string]sveltos.AppliedBatchItem{}
	for _, it := range got.Items {
		byKey[it.Target.Namespace+"/"+it.Profile.Name] = it
	}

	// Visible pair: bound + eligible + recorded
	vis := byKey["fleet/podinfo"]
	if vis.OwnerBinding != sveltos.OwnerBindingBound || vis.HealthEligibility != sveltos.HealthEligibilityEligible || vis.CollectionState != sveltos.AppliedStateRecorded || len(vis.Resources) != 1 {
		t.Fatalf("fleet/podinfo = %+v", vis)
	}
	// DryRun pair: bound + dryRun + noProfileGroup
	dry := byKey["fleet/guardrails-next"]
	if dry.OwnerBinding != sveltos.OwnerBindingBound || dry.HealthEligibility != sveltos.HealthEligibilityDryRun || dry.CollectionState != sveltos.AppliedStateNoProfileGroup {
		t.Fatalf("fleet/guardrails-next = %+v", dry)
	}
	// Hidden namespace pair: unavailable + unverified + zero leaked resources
	hid := byKey["hidden-ns/podinfo"]
	if hid.CollectionState != sveltos.AppliedStateUnavailable || hid.OwnerBinding != sveltos.OwnerBindingUnverified || len(hid.Resources) != 0 || hid.UnavailableCode != readreason.UserNamespaceNotVisible {
		t.Fatalf("hidden-ns/podinfo = %+v", hid)
	}

	// Validation: empty targets -> 400; wildcard -> 400; oversized body -> 413
	if w400 := servePostJSON(srv.Handler(), "/api/sveltos/applied", `{"targets":[]}`, "alice", "", "same-origin"); w400.Code != http.StatusBadRequest {
		t.Fatalf("empty targets status = %d, want 400", w400.Code)
	}
	if wWild := servePostJSON(srv.Handler(), "/api/sveltos/applied", `{"targets":[{"key":"sveltos/*/prod","profiles":[{"kind":"ClusterProfile","name":"podinfo"}]}]}`, "alice", "", "same-origin"); wWild.Code != http.StatusBadRequest {
		t.Fatalf("wildcard targets status = %d, want 400", wWild.Code)
	}
	hugeBody := `{"targets":[{"key":"` + strings.Repeat("a", sveltos.MaxAppliedBatchRequestBytes+1024) + `"}]}`
	if w413 := servePostJSON(srv.Handler(), "/api/sveltos/applied", hugeBody, "alice", "", "same-origin"); w413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", w413.Code)
	}
}

func TestSveltosAppliedHandler_SharedWithoutAuthAndCursorReset(t *testing.T) {
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks", "uid": "sc-eks-1"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "podinfo", "uid": "cp-pod-1"},
	}}
	setupSveltosAppliedTestCluster(t, nil, []string{"fleet"}, []runtime.Object{reg, cp})

	// Shared without auth (0.0.0.0, auth.mode: none)
	srv := New(Config{ListenAddress: "0.0.0.0", AuthConfig: auth.Config{Mode: "none"}})
	t.Cleanup(srv.Stop)

	reqBody := sveltosAppliedRequest{
		Targets: []sveltosAppliedTargetReq{{
			Key:      "sveltos/fleet/prod-eks",
			UID:      "sc-eks-1",
			Profiles: []sveltosAppliedProfileReq{{Kind: "ClusterProfile", Name: "podinfo", UID: "cp-pod-1"}},
		}},
	}

	// Cross-site browser request blocked by requireSameOrigin (403).
	wCross := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "cross-site")
	if wCross.Code != http.StatusForbidden {
		t.Fatalf("shared-without-auth cross-site status = %d, want 403", wCross.Code)
	}

	// Same-origin request succeeds using Radar's SA and omits authExpiresAt.
	wSame := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "same-origin")
	if wSame.Code != http.StatusOK {
		t.Fatalf("shared-without-auth same-origin status = %d body = %s", wSame.Code, wSame.Body.String())
	}
	var got sveltosAppliedResponse
	if err := json.Unmarshal(wSame.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AuthExpiresAt != "" {
		t.Fatalf("auth-off must omit authExpiresAt, got %q", got.AuthExpiresAt)
	}

	// Cursor with stale sessionGen triggers streamReset: true, resetReason: "connection_changed".
	reqBody.Cursor = encodeAppliedCursor(appliedBatchCursor{
		V:                 1,
		ManagerSessionGen: "stale-gen",
		InputDigest:       "x",
		AuthDigest:        "y",
		OrderRevision:     "z",
		PairKey:           "k",
		ItemOffset:        5,
	})
	wReset := servePostJSON(srv.Handler(), "/api/sveltos/applied", reqBody, "", "", "same-origin")
	if wReset.Code != http.StatusOK {
		t.Fatalf("cursor reset status = %d body = %s", wReset.Code, wReset.Body.String())
	}
	var resetResp sveltosAppliedResponse
	if err := json.Unmarshal(wReset.Body.Bytes(), &resetResp); err != nil {
		t.Fatal(err)
	}
	if !resetResp.StreamReset || resetResp.ResetReason != "connection_changed" || len(resetResp.Items) != 1 {
		t.Fatalf("expected streamReset connection_changed with page 0, got %+v", resetResp)
	}
}
