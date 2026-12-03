package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/k8s"
)

// Trivy reports carry CVE and exposed-secret findings, so search returns them
// only where the caller may list that report kind, not wherever they may list
// Pods.
func TestProxyAuth_SearchTrivyReports_PerKindRBAC(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}
	var objs []runtime.Object
	for _, ns := range []string{"default", "broken"} {
		u := &unstructured.Unstructured{Object: map[string]any{
			"report": map[string]any{"vulnerabilities": []any{map[string]any{"vulnerabilityID": "CVE-2026-109618", "resource": "php"}}},
		}}
		u.SetAPIVersion("aquasecurity.github.io/v1alpha1")
		u.SetKind("VulnerabilityReport")
		u.SetNamespace(ns)
		u.SetName("replicaset-web-php")
		objs = append(objs, u)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "VulnerabilityReportList"}, objs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "VulnerabilityReport", Name: gvr.Resource,
		Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("VulnerabilityReport cache did not sync")
	}

	env := newAuthTestServer(t)
	env.srv.seedUserPerms("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"default", "broken"}})
	perms := env.srv.permCache.Get("alice", nil)
	perms.SetCanI("list", gvr.Group, gvr.Resource, "default", true)
	perms.SetCanI("list", gvr.Group, gvr.Resource, "broken", false)

	resp := env.authGet(t, "/api/search?q=CVE-2026-109618&context=none&include=none", "alice", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var body struct {
		Hits []struct {
			Namespace string `json:"namespace"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range body.Hits {
		got = append(got, h.Namespace)
	}
	if !slices.Equal(got, []string{"default"}) {
		t.Fatalf("hits in %v, want default only", got)
	}
}

func TestSearch_ChecksDisabledBlocksCVEMatchingAndKeepsGenericRead(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}
	u := &unstructured.Unstructured{Object: map[string]any{
		"report": map[string]any{
			"artifact": map[string]any{"repository": "library/php", "tag": "8.3.10-apache"},
			"summary":  map[string]any{"criticalCount": int64(1)},
			"vulnerabilities": []any{map[string]any{
				"vulnerabilityID": "CVE-2026-109618", "resource": "php", "installedVersion": "8.3.10", "fixedVersion": "8.3.36", "severity": "CRITICAL",
			}},
		},
	}}
	u.SetAPIVersion("aquasecurity.github.io/v1alpha1")
	u.SetKind("VulnerabilityReport")
	u.SetNamespace("default")
	u.SetName("replicaset-web-php")

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "VulnerabilityReportList"}, u)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "VulnerabilityReport", Name: gvr.Resource,
		Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("VulnerabilityReport cache did not sync")
	}

	env := newAuthTestServer(t)
	env.srv.seedUserPerms("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"default"}})
	perms := env.srv.permCache.Get("alice", nil)
	perms.SetCanI("list", gvr.Group, gvr.Resource, "default", true)

	doReq := func(path, disabledHeader string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, env.ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-User", "alice")
		if disabledHeader != "" {
			req.Header.Set(featureaccess.HeaderName, disabledHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	searchHits := func(path, disabledHeader string) int {
		resp := doReq(path, disabledHeader)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s (disabled=%q): status = %d", path, disabledHeader, resp.StatusCode)
		}
		var body struct {
			Hits []json.RawMessage `json:"hits"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return len(body.Hits)
	}

	cvePath := "/api/search?q=CVE-2026-109618&context=none&include=none"
	if n := searchHits(cvePath, ""); n != 1 {
		t.Fatalf("header absent: got %d hits, want 1", n)
	}
	if n := searchHits(cvePath, "checks"); n != 0 {
		t.Fatalf("checks disabled: got %d hits for CVE search, want 0", n)
	}

	celExpr := url.QueryEscape(`report.vulnerabilities.exists(v, v.vulnerabilityID == "CVE-2026-109618")`)
	celPath := "/api/search?q=kind:VulnerabilityReport&context=none&include=none&filter=" + celExpr
	if n := searchHits(celPath, ""); n != 1 {
		t.Fatalf("CEL header absent: got %d hits, want 1", n)
	}
	if n := searchHits(celPath, "checks"); n != 0 {
		t.Fatalf("CEL checks disabled: got %d hits, want 0", n)
	}

	// Generic resource reads of Trivy report objects stay allowed per RBAC.
	rawResp := doReq("/api/resources/vulnerabilityreports?namespace=default&group=aquasecurity.github.io", "checks")
	defer rawResp.Body.Close()
	if rawResp.StatusCode != http.StatusOK {
		t.Fatalf("generic Trivy resource list with checks disabled: status = %d, want 200", rawResp.StatusCode)
	}
	var listBody struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.NewDecoder(rawResp.Body).Decode(&listBody); err != nil {
		t.Fatal(err)
	}
	if len(listBody.Items) != 1 {
		t.Fatalf("generic Trivy resource list with checks disabled: got %d items, want 1", len(listBody.Items))
	}
}
