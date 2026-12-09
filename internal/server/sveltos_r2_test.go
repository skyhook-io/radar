package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosUnifiedClusterReportPolicy_ExactOnlyCallerAcrossAllSurfaces(t *testing.T) {
	addPackageNamespaces(t, "fleet")

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next", "uid": "uid-gn"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"namespace":  "fleet",
				"name":       "prod-eks",
			}},
		},
	}}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "guardrails-next--sveltos--prod-eks",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"name":       "guardrails-next",
				"uid":        "uid-gn",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Conflict",
					"message":  "owned by baseline-guardrails",
					"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
				},
				map[string]any{
					"action":   "Update",
					"message":  "--- old\n+++ new\n+secret: raw-secret-token\n",
					"resource": map[string]any{"group": "", "kind": "Secret", "namespace": "platform-guardrails", "name": "webhook-secret"},
				},
				map[string]any{
					"action":   "No Action",
					"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform-guardrails", "name": "noop"},
				},
			},
		},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
	}, cp, rep)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR, repGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	srv := newProxyAuthServer(t)

	// Caller has EXACT clusterreports access in fleet, and NO clustersummaries access anywhere.
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	for _, ns := range []string{"", "fleet"} {
		for _, verb := range []string{"get", "list", "watch"} {
			perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
			perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, ns == "fleet")
		}
	}
	srv.seedUserPerms("reports-only", nil, perms)

	// 1. REST drawer / GET returns 200 with typed sveltos.report.plan and Secret diff withheld.
	wGet := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports/fleet/guardrails-next--sveltos--prod-eks?group="+sveltos.ConfigGroup, "reports-only", "", "same-origin")
	if wGet.Code != http.StatusOK {
		t.Fatalf("REST GET clusterreport = %d %s", wGet.Code, wGet.Body.String())
	}
	if strings.Contains(wGet.Body.String(), "raw-secret-token") {
		t.Fatalf("REST GET leaked Secret diff: %s", wGet.Body.String())
	}
	var drawerResp struct {
		Sveltos *sveltos.ResourceFacts `json:"sveltos"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &drawerResp); err != nil {
		t.Fatal(err)
	}
	if drawerResp.Sveltos == nil || drawerResp.Sveltos.Report == nil || drawerResp.Sveltos.Report.Plan == nil {
		t.Fatalf("drawer response missing sveltos.report.plan: %+v", drawerResp.Sveltos)
	}
	if drawerResp.Sveltos.Report.Plan.PreviewState != sveltos.PlanPreviewWouldConflict || drawerResp.Sveltos.Report.Plan.EntriesExcludedNoAction != 1 {
		t.Fatalf("drawer report plan = %+v, want wouldConflict with 1 No Action excluded", drawerResp.Sveltos.Report.Plan)
	}

	// 2. REST LIST returns 200 with the report.
	wList := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports?group="+sveltos.ConfigGroup+"&namespaces=fleet", "reports-only", "", "same-origin")
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), "guardrails-next--sveltos--prod-eks") {
		t.Fatalf("REST LIST clusterreports = %d %s", wList.Code, wList.Body.String())
	}

	// 3. REST Search admits and returns the ClusterReport.
	wSearch := serveSveltosGet(srv.Handler(), "/api/search?q="+url.QueryEscape("kind:ClusterReport guardrails-next")+"&include=raw&context=none", "reports-only", "", "same-origin")
	if wSearch.Code != http.StatusOK || !strings.Contains(wSearch.Body.String(), "guardrails-next--sveltos--prod-eks") {
		t.Fatalf("REST Search clusterreport = %d %s", wSearch.Code, wSearch.Body.String())
	}

	// 4. REST Derived Plan (ProfileDetail) returns full plan from ClusterReports even without clustersummaries.
	wDetail := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next?include=evidence,plan-overview", "reports-only", "", "same-origin")
	if wDetail.Code != http.StatusOK {
		t.Fatalf("REST ProfileDetail = %d %s", wDetail.Code, wDetail.Body.String())
	}
	var detail sveltos.ProfileDetail
	if err := json.Unmarshal(wDetail.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.PlanOverview) != 1 || detail.PlanOverview[0].PreviewState != sveltos.PlanPreviewWouldConflict {
		t.Fatalf("ProfileDetail planOverview = %+v, want 1 wouldConflict group", detail.PlanOverview)
	}

	// 5. SSE change authorizer admits exact config.projectsveltos.io/clusterreports in fleet and denies other.
	t.Cleanup(k8s.SnapshotTestConnection())
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		var sar authv1.SubjectAccessReview
		if err := json.NewDecoder(req.Body).Decode(&sar); err != nil {
			t.Fatalf("decode SAR: %v", err)
		}
		attr := sar.Spec.ResourceAttributes
		sar.Status.Allowed = attr != nil && attr.Group == sveltos.ConfigGroup && attr.Resource == "clusterreports" && attr.Namespace == "fleet"
		body, _ := json.Marshal(&sar)
		return jsonHTTPResponse(http.StatusCreated, string(body)), nil
	})
	k8s.InstallTestConnection("sveltos-r2-sse", nil, sarClient, nil)
	_ = admitTestConnection(t, "sveltos-r2-sse")
	t.Cleanup(k8s.RetireServingConnection)
	authz := srv.newSSEChangeAuthorizer(context.Background(), &auth.User{Username: "reports-only"})
	if !authz(sveltos.ConfigGroup, "clusterreports", "fleet", "list") {
		t.Fatalf("SSE change authorizer denied exact clusterreports-only caller in fleet")
	}
	if authz(sveltos.ConfigGroup, "clusterreports", "other", "list") {
		t.Fatalf("SSE change authorizer allowed exact clusterreports-only caller in other")
	}
}

func TestSveltosStagedSARBudgetCapsAt64On100ColdNamespaces(t *testing.T) {
	var nsNames []string
	for i := range 100 {
		nsNames = append(nsNames, fmt.Sprintf("team-%03d", i))
	}
	addPackageNamespaces(t, nsNames...)

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:   "ClusterProfileList",
		profGVR: "ProfileList",
		sumGVR:  "ClusterSummaryList",
		scGVR:   "SveltosClusterList",
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: profGVR.Group, Version: profGVR.Version, Kind: "Profile", Name: profGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: scGVR.Group, Version: scGVR.Version, Kind: "SveltosCluster", Name: scGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	var sarCalls atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			sarCalls.Add(1)
			return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":false}}`), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	srv.seedUserPerms("cold-100", nil, &auth.UserPermissions{AllowedNamespaces: nsNames})

	w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,registrations,destinations", "cold-100", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", w.Code, w.Body.String())
	}
	if got := sarCalls.Load(); got > readscope.MaxAccessChecks {
		t.Fatalf("fresh SARs = %d, want <= %d", got, readscope.MaxAccessChecks)
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if cov := ov.Coverage["profiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial {
		t.Fatalf("profiles coverage = %+v, want partial", cov)
	}
	if cov := ov.Coverage["destinations"]; cov == nil || cov.Status != resourceapi.CoveragePartial {
		t.Fatalf("destinations coverage = %+v, want partial", cov)
	}
}

func TestSveltosIncludeDestinationsIsolation(t *testing.T) {
	addPackageNamespaces(t, "fleet")

	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "fleet", "name": "prod-eks"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		scGVR: "SveltosClusterList",
	}, sc)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: scGVR.Group, Version: scGVR.Version, Kind: "SveltosCluster", Name: scGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(scGVR); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(scGVR, 5*time.Second) {
		t.Fatalf("sveltosclusters cache did not sync")
	}

	srv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "fleet", false)
	srv.seedUserPerms("ns-only", nil, perms)

	wReg := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=registrations", "ns-only", "", "same-origin")
	wBoth := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=registrations,destinations", "ns-only", "", "same-origin")
	if wReg.Code != http.StatusOK || wBoth.Code != http.StatusOK {
		t.Fatalf("reg=%d both=%d", wReg.Code, wBoth.Code)
	}
	var ovReg, ovBoth sveltos.Overview
	if err := json.Unmarshal(wReg.Body.Bytes(), &ovReg); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wBoth.Body.Bytes(), &ovBoth); err != nil {
		t.Fatal(err)
	}

	regJSON, _ := json.Marshal(ovReg.Registrations)
	bothJSON, _ := json.Marshal(ovBoth.Registrations)
	if string(regJSON) != string(bothJSON) {
		t.Fatalf("include=destinations mutated registrations:\nreg:  %s\nboth: %s", regJSON, bothJSON)
	}
	regCovJSON, _ := json.Marshal(ovReg.Coverage["sveltosclusters"])
	bothCovJSON, _ := json.Marshal(ovBoth.Coverage["sveltosclusters"])
	if string(regCovJSON) != string(bothCovJSON) {
		t.Fatalf("include=destinations mutated coverage[sveltosclusters]:\nreg:  %s\nboth: %s", regCovJSON, bothCovJSON)
	}
	destCov := ovBoth.Coverage["destinations"]
	if destCov == nil || len(destCov.Gaps) == 0 || destCov.Gaps[0].Code != readreason.UserForbidden {
		t.Fatalf("coverage[destinations] = %+v, want user_forbidden", destCov)
	}
}
