package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// TestSveltosClusterReportAccessMatrix_ScopedGrantsAndCanaries exercises the
// 4-tier ClusterReport access policy across REST GET/drawer, REST LIST, Search,
// and ProfileDetail for callers who can see the namespace (Radar's namespace
// visibility prerequisite).
func TestSveltosClusterReportAccessMatrix_ScopedGrantsAndCanaries(t *testing.T) {
	addPackageNamespaces(t, "fleet")

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}

	const (
		plainConflictCanary = "plain-conflict-owner-canary"
		plainDiffCanary     = "plain-configmap-diff-canary"
		secretDiffCanary    = "raw-secret-token-canary"
		helmValuesCanary    = "helm-values-secret-canary"
	)

	mkClusterProfile := func(name, uid string, secretSource bool) *unstructured.Unstructured {
		kind := "ConfigMap"
		if secretSource {
			kind = "Secret"
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": name, "uid": uid},
			"spec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": kind, "namespace": "platform", "name": name + "-src"}},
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
	}
	mkReport := func(profileName, uid string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"namespace": "fleet",
				"name":      profileName + "--sveltos--prod-eks",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       profileName,
					"uid":        uid,
				}},
			},
			"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod-eks"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{
						"action":   "Conflict",
						"message":  "owned by " + plainConflictCanary,
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform", "name": "guardrails"},
					},
					map[string]any{
						"action":   "Update",
						"message":  "--- old\n+++ new\n+data: " + plainDiffCanary + "\n",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform", "name": "settings"},
					},
					map[string]any{
						"action":   "Update",
						"message":  "--- old\n+++ new\n+secret: " + secretDiffCanary + "\n",
						"resource": map[string]any{"group": "", "kind": "Secret", "namespace": "platform", "name": "webhook-secret"},
					},
					map[string]any{
						"action":   "No Action",
						"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "platform", "name": "noop"},
					},
				},
				"releaseReports": []any{
					map[string]any{
						"action":           "Update Values",
						"chartName":        "acme/app",
						"releaseNamespace": "apps",
						"releaseName":      "app",
						"message":          "--- old\n+++ new\n+password: " + helmValuesCanary + "\n",
					},
				},
			},
		}}
	}

	cpPlain := mkClusterProfile("plain-prof", "uid-plain", false)
	cpSecret := mkClusterProfile("secret-prof", "uid-secret", true)
	repPlain := mkReport("plain-prof", "uid-plain")
	repSecret := mkReport("secret-prof", "uid-secret")
	sumPlain := makeSveltosReportClusterSummary(cpPlain, "fleet", "prod-eks")
	sumSecret := makeSveltosReportClusterSummary(cpSecret, "fleet", "prod-eks")

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
	}, cpPlain, cpSecret, repPlain, repSecret, sumPlain, sumSecret)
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

	cases := []struct {
		name               string
		profileName        string
		user               string
		seed               func(*auth.UserPermissions)
		sarFailReport      bool
		wantGETStatus      int
		wantDetail         sveltos.PlanDetailLevel
		wantStructureCause sveltos.PlanStructureReason
		wantPlainText      bool
		wantGapCode        readreason.Code
	}{
		{
			name:        "tier1_exact_report_only_in_visible_ns_plain_profile",
			profileName: "plain-prof",
			user:        "tier1-exact",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
						p.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, ns == "fleet")
					}
				}
			},
			wantGETStatus: http.StatusOK,
			wantDetail:    sveltos.PlanDetailFull,
			wantPlainText: true,
		},
		{
			name:        "tier2_summary_only_plain_profile_allows_plain_text",
			profileName: "plain-prof",
			user:        "tier2-plain",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, ns == "fleet")
						p.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
					}
				}
			},
			wantGETStatus: http.StatusOK,
			wantDetail:    sveltos.PlanDetailFull,
			wantPlainText: true,
		},
		{
			name:        "tier2_summary_only_secret_source_withholds_secret_source_text",
			profileName: "secret-prof",
			user:        "tier2-secret",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, ns == "fleet")
						p.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
					}
				}
			},
			wantGETStatus: http.StatusOK,
			wantDetail:    sveltos.PlanDetailFull,
			wantPlainText: false,
		},
		{
			name:        "summary_cached_exact_report_sar_error_folds_into_d1_plain",
			profileName: "plain-prof",
			user:        "d1-incomplete-plain",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, ns == "fleet")
					}
				}
			},
			sarFailReport: true,
			wantGETStatus: http.StatusOK,
			wantDetail:    sveltos.PlanDetailFull,
			wantPlainText: true,
		},
		{
			name:        "summary_cached_exact_report_sar_error_folds_into_d1_secret_withheld",
			profileName: "secret-prof",
			user:        "d1-incomplete-secret",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, ns == "fleet")
					}
				}
			},
			sarFailReport: true,
			wantGETStatus: http.StatusOK,
			wantDetail:    sveltos.PlanDetailFull,
			wantPlainText: false,
		},
		{
			name:        "tier4_denied_neither_grant",
			profileName: "plain-prof",
			user:        "tier4-denied",
			seed: func(p *auth.UserPermissions) {
				for _, ns := range []string{"", "fleet"} {
					for _, verb := range []string{"get", "list"} {
						p.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
						p.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
					}
				}
			},
			wantGETStatus: http.StatusForbidden,
			wantPlainText: false,
			wantGapCode:   readreason.UserForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.sarFailReport {
				sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
					return jsonHTTPResponse(http.StatusInternalServerError, `{"message":"sar unavailable"}`), nil
				})
				prevClient := k8s.SetTestClient(sarClient)
				t.Cleanup(func() { k8s.SetTestClient(prevClient) })
			}

			srv := newProxyAuthServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
			perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
			perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
			tc.seed(perms)
			srv.seedUserPerms(tc.user, nil, perms)

			repName := tc.profileName + "--sveltos--prod-eks"

			// Raw GET / drawer
			wGet := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports/fleet/"+repName+"?group="+sveltos.ConfigGroup, tc.user, "", "same-origin")
			if wGet.Code != tc.wantGETStatus {
				t.Fatalf("GET status = %d, want %d; body=%s", wGet.Code, tc.wantGETStatus, wGet.Body.String())
			}
			body := wGet.Body.String()
			for _, forbidden := range []string{secretDiffCanary, helmValuesCanary} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("GET leaked %q: %s", forbidden, body)
				}
			}
			if tc.wantGETStatus == http.StatusOK {
				var drawer struct {
					Sveltos *sveltos.ResourceFacts `json:"sveltos"`
				}
				if err := json.Unmarshal(wGet.Body.Bytes(), &drawer); err != nil {
					t.Fatal(err)
				}
				if drawer.Sveltos == nil || drawer.Sveltos.Report == nil || drawer.Sveltos.Report.Plan == nil {
					t.Fatalf("GET missing sveltos.report.plan: %s", body)
				}
				plan := drawer.Sveltos.Report.Plan
				if plan.Detail != tc.wantDetail {
					t.Fatalf("GET plan.detail = %q, want %q", plan.Detail, tc.wantDetail)
				}
				if tc.wantStructureCause != "" && plan.StructureReason != tc.wantStructureCause {
					t.Fatalf("GET plan.structureReason = %q, want %q", plan.StructureReason, tc.wantStructureCause)
				}
				if tc.wantPlainText {
					if !strings.Contains(body, plainConflictCanary) || !strings.Contains(body, plainDiffCanary) {
						t.Fatalf("GET missing permitted plain canaries: %s", body)
					}
				} else {
					if strings.Contains(body, plainConflictCanary) || strings.Contains(body, plainDiffCanary) {
						t.Fatalf("GET leaked withheld text: %s", body)
					}
				}
			}

			// Derived ProfileDetail
			wDetail := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/"+tc.profileName+"?include=evidence,plan-overview", tc.user, "", "same-origin")
			if wDetail.Code != http.StatusOK {
				t.Fatalf("ProfileDetail status = %d %s", wDetail.Code, wDetail.Body.String())
			}
			detailBody := wDetail.Body.String()
			for _, forbidden := range []string{secretDiffCanary, helmValuesCanary} {
				if strings.Contains(detailBody, forbidden) {
					t.Fatalf("ProfileDetail leaked %q: %s", forbidden, detailBody)
				}
			}
			var detail sveltos.ProfileDetail
			if err := json.Unmarshal(wDetail.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			if tc.wantPlainText {
				if !strings.Contains(detailBody, plainConflictCanary) || !strings.Contains(detailBody, plainDiffCanary) {
					t.Fatalf("ProfileDetail missing permitted plain canaries: %s", detailBody)
				}
			} else {
				if strings.Contains(detailBody, plainConflictCanary) || strings.Contains(detailBody, plainDiffCanary) {
					t.Fatalf("ProfileDetail leaked withheld text: %s", detailBody)
				}
			}
			if tc.wantGapCode != "" {
				cov := detail.Coverage["clusterreports"]
				if cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != tc.wantGapCode {
					t.Fatalf("ProfileDetail coverage[clusterreports] = %+v, want gap %q", cov, tc.wantGapCode)
				}
			}

			// Search
			wSearch := serveSveltosGet(srv.Handler(), "/api/search?q="+url.QueryEscape("kind:ClusterReport "+tc.profileName)+"&include=raw&context=none", tc.user, "", "same-origin")
			if wSearch.Code != http.StatusOK {
				t.Fatalf("Search status = %d %s", wSearch.Code, wSearch.Body.String())
			}
			searchBody := wSearch.Body.String()
			for _, forbidden := range []string{secretDiffCanary, helmValuesCanary} {
				if strings.Contains(searchBody, forbidden) {
					t.Fatalf("Search leaked %q: %s", forbidden, searchBody)
				}
			}
			if tc.wantGETStatus == http.StatusForbidden {
				if strings.Contains(searchBody, repName) {
					t.Fatalf("Search returned denied report %q: %s", repName, searchBody)
				}
			} else if !strings.Contains(searchBody, repName) {
				t.Fatalf("Search omitted admitted report %q: %s", repName, searchBody)
			}
			if !tc.wantPlainText && (strings.Contains(searchBody, plainConflictCanary) || strings.Contains(searchBody, plainDiffCanary)) {
				t.Fatalf("Search leaked withheld text: %s", searchBody)
			}
		})
	}
}

// TestSveltosStagedSARBudgetPriorityOn100ColdNamespaces exercises cold RBAC
// across 100 namespaces with real DryRun + Continuous Profiles, Summaries,
// SveltosClusters, ClusterConfigurations, and ClusterReports. It proves total
// fresh SARs stay <= 64, higher-priority summaries/registrations are populated
// ahead of reports, and report text obeys the D1 policy without leaking Secrets.
func TestSveltosStagedSARBudgetPriorityOn100ColdNamespaces(t *testing.T) {
	var nsNames []string
	var nsObjs []runtime.Object
	for i := range 100 {
		name := fmt.Sprintf("team-%03d", i)
		nsNames = append(nsNames, name)
		nsObjs = append(nsObjs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	if err := k8s.InitTestResourceCache(fake.NewClientset(nsObjs...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetResourceCache)

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}
	cfgGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterconfigurations"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	var matching []any
	var objs []runtime.Object
	for i := range 40 {
		ns := nsNames[i]
		scName := fmt.Sprintf("spoke-%03d", i)
		matching = append(matching, map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  ns,
			"name":       scName,
		})
		objs = append(objs,
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"namespace": ns, "name": scName},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterSummary",
				"metadata": map[string]any{
					"namespace": ns,
					"name":      "wide-dryrun-sveltos-" + scName,
					"ownerReferences": []any{map[string]any{
						"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "wide-dryrun", "uid": "uid-wide-dryrun",
					}},
				},
				"spec": map[string]any{
					"clusterNamespace":   ns,
					"clusterName":        scName,
					"clusterType":        "Sveltos",
					"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
				},
				"status": map[string]any{
					"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
				},
			}},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterReport",
				"metadata": map[string]any{
					"namespace": ns,
					"name":      "wide-dryrun--sveltos--" + scName,
					"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
					"ownerReferences": []any{map[string]any{
						"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "wide-dryrun", "uid": "uid-wide-dryrun",
					}},
				},
				"spec": map[string]any{"clusterNamespace": ns, "clusterName": scName},
				"status": map[string]any{
					"resourceReports": []any{
						map[string]any{
							"action":   "Update",
							"message":  "--- old\n+++ new\n+secret: never-leak-secret-" + ns + "\n",
							"resource": map[string]any{"group": "", "kind": "Secret", "namespace": ns, "name": "top-secret"},
						},
						map[string]any{
							"action":   "Update",
							"message":  "+cm: plain-diff-" + ns,
							"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": ns, "name": "cfg"},
						},
					},
				},
			}},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterConfiguration",
				"metadata": map[string]any{
					"namespace": ns,
					"name":      "sveltos--" + scName,
					"labels":    map[string]any{"projectsveltos.io/cluster-name": scName, "projectsveltos.io/cluster-type": "Sveltos"},
				},
				"status": map[string]any{"clusterProfileResources": []any{}},
			}},
		)
	}
	dryRunCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "wide-dryrun", "uid": "uid-wide-dryrun"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "platform", "name": "cfg"}},
		},
		"status": map[string]any{"matchingClusters": matching},
	}}
	contCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "wide-continuous", "uid": "uid-wide-cont"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": matching[:10]},
	}}
	objs = append(objs, dryRunCP, contCP)

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:   "ClusterProfileList",
		profGVR: "ProfileList",
		sumGVR:  "ClusterSummaryList",
		repGVR:  "ClusterReportList",
		cfgGVR:  "ClusterConfigurationList",
		scGVR:   "SveltosClusterList",
	}, objs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: profGVR.Group, Version: profGVR.Version, Kind: "Profile", Name: profGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: cfgGVR.Group, Version: cfgGVR.Version, Kind: "ClusterConfiguration", Name: cfgGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: scGVR.Group, Version: scGVR.Version, Kind: "SveltosCluster", Name: scGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, profGVR, sumGVR, repGVR, cfgGVR, scGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	var sarCalls atomic.Int32
	var summarySARs, reportSARs atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			sarCalls.Add(1)
			var sar authv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			attr := sar.Spec.ResourceAttributes
			allowed := false
			if attr != nil {
				switch attr.Resource {
				case "clusterprofiles":
					allowed = true
				case "clustersummaries":
					summarySARs.Add(1)
					allowed = attr.Namespace != "" // namespace-scoped grant -> forces per-ns checks
				case "sveltosclusters":
					allowed = attr.Namespace != ""
				case "clusterreports":
					reportSARs.Add(1)
					allowed = false
				}
			}
			sar.Status.Allowed = allowed
			body, _ := json.Marshal(&sar)
			return jsonHTTPResponse(http.StatusCreated, string(body)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	srv.seedUserPerms("cold-detail", nil, &auth.UserPermissions{AllowedNamespaces: nsNames})

	// Profile detail for wide-dryrun across 40 target namespaces: phase ordering must
	// let summaries succeed BEFORE exact report checks exhaust the 64-SAR budget.
	w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/wide-dryrun?include=evidence,plan-overview", "cold-detail", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("profile detail = %d %s", w.Code, w.Body.String())
	}
	if got := sarCalls.Load(); got > readscope.MaxAccessChecks {
		t.Fatalf("profile detail fresh SARs = %d, want <= %d", got, readscope.MaxAccessChecks)
	}
	if summarySARs.Load() < 40 {
		t.Fatalf("summaries were starved by reports: summarySARs=%d reportSARs=%d", summarySARs.Load(), reportSARs.Load())
	}
	if strings.Contains(w.Body.String(), "never-leak-secret-") {
		t.Fatalf("profile detail leaked Secret diff: %s", w.Body.String())
	}
	var detail sveltos.ProfileDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Delivery.Counts.Total != 40 {
		t.Fatalf("delivery total = %d, want 40", detail.Delivery.Counts.Total)
	}
	if len(detail.PlanOverview.Items) == 0 {
		t.Fatalf("expected D1 planOverview groups once report SAR budget exhausted; planOverview=%+v", detail.PlanOverview.Items)
	}
	for _, group := range detail.PlanOverview.Items {
		if group.Detail != sveltos.PlanDetailFull {
			t.Fatalf("expected plain profile targets to remain D1 full under exact-report SAR exhaustion; group=%+v", group)
		}
	}
}

// TestSveltosIncludeDestinationsIsolationColdRBACWithCAPI proves base overview
// registration IDs (including CAPI), profile counts, rollups, base coverage,
// and truncation are identical on cold RBAC with vs without include=destinations
// even when destination enrichment succeeds.
func TestSveltosIncludeDestinationsIsolationColdRBACWithCAPI(t *testing.T) {
	var nsNames []string
	for i := range 20 {
		nsNames = append(nsNames, fmt.Sprintf("iso-%02d", i))
	}
	addPackageNamespaces(t, nsNames...)

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta2", Resource: "clusters"}

	var objs []runtime.Object
	for i := range 10 {
		ns := nsNames[i]
		objs = append(objs,
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"namespace": ns, "name": fmt.Sprintf("spoke-%02d", i)},
				"spec": map[string]any{
					"workloadIdentity": map[string]any{"endpoint": fmt.Sprintf("https://spoke-%02d.example.com:6443", i)},
				},
				"status": map[string]any{"ready": true, "connectionStatus": "Healthy", "version": "v1.31.0"},
			}},
			&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "Profile",
				"metadata":   map[string]any{"namespace": ns, "name": fmt.Sprintf("prof-%02d", i), "uid": fmt.Sprintf("uid-p-%02d", i)},
				"spec":       map[string]any{"syncMode": "Continuous"},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": ns, "name": fmt.Sprintf("capi-%02d", i)},
					},
				},
			}},
		)
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:   "ClusterProfileList",
		profGVR: "ProfileList",
		sumGVR:  "ClusterSummaryList",
		scGVR:   "SveltosClusterList",
		capiGVR: "ClusterList",
	}, objs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: profGVR.Group, Version: profGVR.Version, Kind: "Profile", Name: profGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: scGVR.Group, Version: scGVR.Version, Kind: "SveltosCluster", Name: scGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: capiGVR.Group, Version: capiGVR.Version, Kind: "Cluster", Name: capiGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, profGVR, sumGVR, scGVR, capiGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	var sarCalls atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			sarCalls.Add(1)
			var sar authv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			attr := sar.Spec.ResourceAttributes
			// Namespace-scoped grant on profiles/sveltosclusters/clustersummaries (no cluster-wide grant)
			// so both requests do cold per-namespace SARs.
			allowed := attr != nil && (attr.Resource == "clusterprofiles" || attr.Namespace != "")
			sar.Status.Allowed = allowed
			body, _ := json.Marshal(&sar)
			return jsonHTTPResponse(http.StatusCreated, string(body)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	srv.seedUserPerms("cold-base", nil, &auth.UserPermissions{AllowedNamespaces: nsNames})
	srv.seedUserPerms("cold-dest", nil, &auth.UserPermissions{AllowedNamespaces: nsNames})

	sarCalls.Store(0)
	wBase := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,registrations", "cold-base", "", "same-origin")
	baseSARs := sarCalls.Load()
	if wBase.Code != http.StatusOK {
		t.Fatalf("base = %d %s", wBase.Code, wBase.Body.String())
	}

	sarCalls.Store(0)
	wDest := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,registrations,destinations", "cold-dest", "", "same-origin")
	destSARs := sarCalls.Load()
	if wDest.Code != http.StatusOK {
		t.Fatalf("dest = %d %s", wDest.Code, wDest.Body.String())
	}
	if baseSARs > readscope.MaxAccessChecks || destSARs > readscope.MaxAccessChecks {
		t.Fatalf("SARs exceeded 64: base=%d dest=%d", baseSARs, destSARs)
	}

	var ovBase, ovDest sveltos.Overview
	if err := json.Unmarshal(wBase.Body.Bytes(), &ovBase); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wDest.Body.Bytes(), &ovDest); err != nil {
		t.Fatal(err)
	}

	// Verify CAPI registrations are present AND destination enrichment succeeded.
	var sawCAPI, sawEnrichedDest bool
	for _, r := range ovDest.Registrations.Items {
		if r.Ref.Group == sveltos.CAPIGroup {
			sawCAPI = true
		}
		if r.Destination != nil && strings.HasPrefix(r.Destination.Server, "https://spoke-") {
			sawEnrichedDest = true
		}
	}
	if !sawCAPI || !sawEnrichedDest {
		t.Fatalf("expected CAPI registrations and enriched destinations: sawCAPI=%v sawEnrichedDest=%v regs=%d", sawCAPI, sawEnrichedDest, len(ovDest.Registrations.Items))
	}

	// Strip only Destination from ovDest and compare base registration IDs, rollups,
	// counts, truncation, and base coverage keys.
	if ovBase.Counts != ovDest.Counts || (ovBase.Profiles.Truncated() || ovBase.Registrations.Truncated()) != (ovDest.Profiles.Truncated() || ovDest.Registrations.Truncated()) {
		t.Fatalf("counts/truncated diverged: base=(%+v,%v) dest=(%+v,%v)", ovBase.Counts, (ovBase.Profiles.Truncated() || ovBase.Registrations.Truncated()), ovDest.Counts, (ovDest.Profiles.Truncated() || ovDest.Registrations.Truncated()))
	}
	if len(ovBase.Registrations.Items) != len(ovDest.Registrations.Items) {
		t.Fatalf("registration count diverged: base=%d dest=%d", len(ovBase.Registrations.Items), len(ovDest.Registrations.Items))
	}
	for i := range ovBase.Registrations.Items {
		dReg := ovDest.Registrations.Items[i]
		dReg.Destination = nil
		bJSON, _ := json.Marshal(ovBase.Registrations.Items[i])
		dJSON, _ := json.Marshal(dReg)
		if string(bJSON) != string(dJSON) {
			t.Fatalf("registration[%d] diverged:\nbase: %s\ndest: %s", i, bJSON, dJSON)
		}
	}
	for _, key := range []string{"clusterprofiles", "profiles", "clustersummaries", "sveltosclusters", "clusters"} {
		bCov, _ := json.Marshal(ovBase.Coverage[key])
		dCov, _ := json.Marshal(ovDest.Coverage[key])
		if string(bCov) != string(dCov) {
			t.Fatalf("coverage[%q] diverged:\nbase: %s\ndest: %s", key, bCov, dCov)
		}
	}
}

// TestSveltosD1SameUIDEditedProfileParityAcrossWarmColdPartial proves that a
// same-UID ClusterProfile edited from a Secret policyRef to a plain ConfigMap
// while an old Secret-bearing ClusterSummary exists produces identical D1
// withholding on BOTH raw REST GET and derived ProfileDetail across warm,
// cold, and partial/unreadable summary collection.
func TestSveltosD1SameUIDEditedProfileParityAcrossWarmColdPartial(t *testing.T) {
	addPackageNamespaces(t, "fleet")

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}

	const canary = "edited-profile-secret-origin-canary"

	// Current profile has been edited to reference ONLY a plain ConfigMap.
	cpEdited := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "edited-prof", "uid": "uid-edited"},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "plain-cm"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a",
			}},
		},
	}}
	// Older ClusterSummary in the cluster still carries a Secret policyRef for the same UID.
	oldSum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "edited-prof-sveltos-spoke-a",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "edited-prof", "uid": "uid-edited",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet",
			"clusterName":      "spoke-a",
			"clusterType":      "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "Secret", "namespace": "apps", "name": "old-secret-template"}},
			},
		},
	}}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"namespace": "fleet",
			"name":      "edited-prof--sveltos--spoke-a",
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "edited-prof", "uid": "uid-edited",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Update",
					"message":  "+rendered: " + canary,
					"resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "rendered-cm"},
				},
			},
		},
	}}

	for _, mode := range []string{"warm", "cold", "partial_unreadable"} {
		t.Run(mode, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				cpGVR:  "ClusterProfileList",
				sumGVR: "ClusterSummaryList",
				repGVR: "ClusterReportList",
			}, cpEdited, oldSum, rep)
			if mode == "partial_unreadable" {
				dyn.PrependReactor("list", "clustersummaries", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clustersummaries"}, "", nil)
				})
			}
			if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
				{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
				{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
				{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)
			dc := k8s.GetDynamicResourceCache()
			// Always sync profiles and reports; sync summaries ONLY in warm mode.
			syncGVRs := []schema.GroupVersionResource{cpGVR, repGVR}
			if mode == "warm" {
				syncGVRs = append(syncGVRs, sumGVR)
			}
			for _, gvr := range syncGVRs {
				if err := dc.EnsureWatching(gvr); err != nil {
					t.Fatal(err)
				}
				if !dc.WaitForSync(gvr, 5*time.Second) {
					t.Fatalf("%s cache did not sync", gvr.Resource)
				}
			}

			// Tier 2 summary-only viewer (no exact clusterreports grant).
			srv := newProxyAuthServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
			perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
			perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
			for _, ns := range []string{"", "fleet"} {
				for _, verb := range []string{"get", "list"} {
					perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, ns == "fleet")
					perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
				}
			}
			srv.seedUserPerms("summary-viewer", nil, perms)

			// Raw REST GET / drawer
			wRaw := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports/fleet/edited-prof--sveltos--spoke-a?group="+sveltos.ConfigGroup, "summary-viewer", "", "same-origin")
			if wRaw.Code != http.StatusOK {
				t.Fatalf("raw GET = %d %s", wRaw.Code, wRaw.Body.String())
			}
			if strings.Contains(wRaw.Body.String(), canary) {
				t.Fatalf("raw GET leaked canary in %s mode: %s", mode, wRaw.Body.String())
			}

			// Derived ProfileDetail
			wDetail := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/edited-prof?include=evidence,plan-overview", "summary-viewer", "", "same-origin")
			if wDetail.Code != http.StatusOK {
				t.Fatalf("ProfileDetail = %d %s", wDetail.Code, wDetail.Body.String())
			}
			if strings.Contains(wDetail.Body.String(), canary) {
				t.Fatalf("ProfileDetail leaked canary in %s mode: %s", mode, wDetail.Body.String())
			}

			var rawDrawer struct {
				Sveltos *sveltos.ResourceFacts `json:"sveltos"`
			}
			if err := json.Unmarshal(wRaw.Body.Bytes(), &rawDrawer); err != nil {
				t.Fatal(err)
			}
			var detail sveltos.ProfileDetail
			if err := json.Unmarshal(wDetail.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			if rawDrawer.Sveltos == nil || rawDrawer.Sveltos.Report == nil || rawDrawer.Sveltos.Report.Plan == nil {
				t.Fatalf("raw drawer missing plan")
			}
			if len(detail.PlanOverview.Items) != 1 {
				t.Fatalf("detail planOverview = %+v, want 1 group", detail.PlanOverview.Items)
			}
			rawPlan := rawDrawer.Sveltos.Report.Plan
			derivedGroup := detail.PlanOverview.Items[0]
			if rawPlan.Detail != derivedGroup.Detail {
				t.Fatalf("detail mismatch in %s mode: raw=%q derived=%q", mode, rawPlan.Detail, derivedGroup.Detail)
			}
			if mode == "partial_unreadable" {
				if rawPlan.Detail != sveltos.PlanDetailStructure || rawPlan.StructureReason != sveltos.PlanStructureOwnerUnresolved {
					t.Fatalf("partial_unreadable raw plan = %+v, want structure + owner_unresolved", rawPlan)
				}
				if derivedGroup.StructureReason != sveltos.PlanStructureOwnerUnresolved {
					t.Fatalf("partial_unreadable derived group = %+v, want owner_unresolved", derivedGroup)
				}
			} else {
				if len(rawPlan.Entries.Items) != 1 || rawPlan.Entries.Items[0].WithheldReason != sveltos.WithheldSecretSourceProfile {
					t.Fatalf("%s raw entries = %+v, want secret_source_profile", mode, rawPlan.Entries.Items)
				}
				if len(derivedGroup.Entries.Items) != 1 || derivedGroup.Entries.Items[0].WithheldReason != "" || !slices.Contains(derivedGroup.WithheldReasons, sveltos.WithheldSecretSourceProfile) {
					t.Fatalf("%s derived group = %+v, want outline entry without per-entry withheldReason and group withheldReasons=[secret_source_profile]", mode, derivedGroup)
				}
				if len(detail.Targets.Items) != 1 || detail.Targets.Items[0].Plan == nil || len(detail.Targets.Items[0].Plan.Entries.Items) != 1 || detail.Targets.Items[0].Plan.Entries.Items[0].WithheldReason != sveltos.WithheldSecretSourceProfile {
					t.Fatalf("%s per-target plan = %+v, want per-entry secret_source_profile", mode, detail.Targets.Items)
				}
			}
		})
	}
}

// TestSveltosCountsDashboardAndAIListAccounting tests cold /api/resources/counts
// and /api/dashboard across two viewers' namespaces (verifying <= 64 SARs and
// denied reports never alter totals) and verifies incomplete bare AI list fails
// with its existing error contract.
func TestSveltosCountsDashboardAndAIListAccounting(t *testing.T) {
	addPackageNamespaces(t, "team-a", "team-b")

	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}
	mkRep := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"namespace": ns, "name": name},
			"spec":       map[string]any{"clusterNamespace": ns, "clusterName": "spoke"},
			"status":     map[string]any{"resourceReports": []any{}},
		}}
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		repGVR: "ClusterReportList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, mkRep("team-a", "rep-a1"), mkRep("team-a", "rep-a2"), mkRep("team-b", "rep-b1"), mkRep("team-b", "rep-b2"), mkRep("team-b", "rep-b3"))
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(repGVR); err != nil || !dc.WaitForSync(repGVR, 5*time.Second) {
		t.Fatal("clusterreports cache did not sync")
	}

	var sarCalls atomic.Int32
	var failExactReportSAR atomic.Bool
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			sarCalls.Add(1)
			var sar authv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			attr := sar.Spec.ResourceAttributes
			if attr != nil && attr.Resource == "clusterreports" && failExactReportSAR.Load() {
				return jsonHTTPResponse(http.StatusInternalServerError, `{"message":"sar error"}`), nil
			}
			allowed := false
			if attr != nil {
				// Viewer A can read clustersummaries ONLY in team-a (denied in team-b).
				if attr.Resource == "clustersummaries" && attr.Namespace == "team-a" {
					allowed = true
				}
			}
			sar.Status.Allowed = allowed
			body, _ := json.Marshal(&sar)
			return jsonHTTPResponse(http.StatusCreated, string(body)), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
	})
	prevClient := k8s.SetTestClient(sarClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	srv.seedUserPerms("viewer-a", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}})

	// Cold /api/resource-counts and /api/dashboard count ONLY team-a's 2 reports, ignoring denied team-b's 3 reports.
	sarCalls.Store(0)
	wCounts := serveSveltosGet(srv.Handler(), "/api/resource-counts", "viewer-a", "", "same-origin")
	if wCounts.Code != http.StatusOK {
		t.Fatalf("resource-counts = %d %s", wCounts.Code, wCounts.Body.String())
	}
	if got := sarCalls.Load(); got > readscope.MaxAccessChecks {
		t.Fatalf("resource-counts fresh SARs = %d, want <= %d", got, readscope.MaxAccessChecks)
	}
	var countsResp struct {
		CRDs map[string]int `json:"crds"`
	}
	if err := json.Unmarshal(wCounts.Body.Bytes(), &countsResp); err != nil {
		t.Fatal(err)
	}
	for k, v := range countsResp.CRDs {
		if strings.Contains(k, "clusterreports") && v != 2 {
			t.Fatalf("resource-counts[%q] = %d, want 2 (team-a only, team-b denied)", k, v)
		}
	}

	// Cold /api/dashboard with a fresh viewer also respects <= 64 SARs.
	srvDash := newProxyAuthServer(t)
	srvDash.seedUserPerms("viewer-dash", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}})
	sarCalls.Store(0)
	wDash := serveSveltosGet(srvDash.Handler(), "/api/dashboard", "viewer-dash", "", "same-origin")
	if wDash.Code != http.StatusOK {
		t.Fatalf("dashboard = %d %s", wDash.Code, wDash.Body.String())
	}
	if got := sarCalls.Load(); got > readscope.MaxAccessChecks {
		t.Fatalf("dashboard fresh SARs = %d, want <= %d", got, readscope.MaxAccessChecks)
	}

	// Cached clustersummaries grant with failing exact report SAR folds into D1 (returns 200 without leaking raw diffs on unresolved owners).
	failExactReportSAR.Store(true)
	srvAI := newProxyAuthServer(t)
	permsAI := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
	permsAI.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "", true)
	srvAI.seedUserPerms("ai-d1-fallback", nil, permsAI)
	wAI := serveSveltosGet(srvAI.Handler(), "/api/ai/resources/clusterreports?group="+sveltos.ConfigGroup, "ai-d1-fallback", "", "same-origin")
	if wAI.Code != http.StatusOK {
		t.Fatalf("cached summary caller with failing exact report SAR = %d %s, want 200 D1 projection", wAI.Code, wAI.Body.String())
	}

	// Without a clustersummaries grant in team-b, failing exact report SAR still returns the incomplete bare AI list error contract.
	srvAIUnchecked := newProxyAuthServer(t)
	srvAIUnchecked.seedUserPerms("ai-unchecked", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team-b"}})
	wAIUnchecked := serveSveltosGet(srvAIUnchecked.Handler(), "/api/ai/resources/clusterreports?group="+sveltos.ConfigGroup, "ai-unchecked", "", "same-origin")
	if wAIUnchecked.Code == http.StatusOK {
		t.Fatalf("incomplete bare AI list without summary grant must not return 200: %s", wAIUnchecked.Body.String())
	}
}

// TestSSEBroadcasterSveltosFanoutIsolationAndCachedFastPath drives an actual
// SSEBroadcaster with exact-only (slow SAR), summary-only, denied, and
// Argo/Flux clients to verify off-loop dispatch, cached grant reuse, text-free
// ClusterReport frames, and intact Argo/Flux diffs.
func TestSSEBroadcasterSveltosFanoutIsolationAndCachedFastPath(t *testing.T) {
	b := NewSSEBroadcaster()
	t.Cleanup(b.Stop)

	var coldSARCalls atomic.Int32
	chCold := make(chan SSEEvent, 4)
	chSummary := make(chan SSEEvent, 4)
	chDenied := make(chan SSEEvent, 4)
	chArgo := make(chan SSEEvent, 4)

	b.mu.Lock()
	b.clients[chCold] = ClientInfo{
		Namespaces: []string{"fleet"},
		Authorize: func(group, resource, namespace, verb string) bool {
			coldSARCalls.Add(1)
			return true
		},
		AuthorizeCached: func(_, _, _, _ string) (bool, bool) { return false, false },
	}
	b.clients[chSummary] = ClientInfo{
		Namespaces: []string{"fleet"},
		Authorize:  func(_, _, _, _ string) bool { return false },
		AuthorizeCached: func(group, resource, namespace, verb string) (bool, bool) {
			return group == sveltos.ConfigGroup && resource == "clusterreports" && namespace == "fleet", true
		},
	}
	b.clients[chDenied] = ClientInfo{
		Namespaces:      []string{"fleet"},
		Authorize:       func(_, _, _, _ string) bool { return false },
		AuthorizeCached: func(_, _, _, _ string) (bool, bool) { return false, true },
	}
	b.clients[chArgo] = ClientInfo{
		Namespaces: []string{"argocd"},
		Authorize: func(group, resource, namespace, verb string) bool {
			return group == "argoproj.io" && resource == "applications" && namespace == "argocd"
		},
	}
	b.mu.Unlock()

	reportEventData := resourceChangeEventData(k8s.ResourceChange{
		Kind:      "ClusterReport",
		Group:     sveltos.ConfigGroup,
		Resource:  "clusterreports",
		Namespace: "fleet",
		Name:      "guardrails--sveltos--spoke-a",
		Operation: "update",
		Diff:      &k8s.DiffInfo{Summary: "secret diff must never ship"},
	}, sveltos.ConfigGroup)
	argoEventData := resourceChangeEventData(k8s.ResourceChange{
		Kind:      "Application",
		Group:     "argoproj.io",
		Resource:  "applications",
		Namespace: "argocd",
		Name:      "guestbook",
		Operation: "update",
		Diff:      &k8s.DiffInfo{Summary: "spec.source.targetRevision: v1 -> v2"},
	}, "argoproj.io")

	b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: reportEventData}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport")
	b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: argoEventData}, "argocd", "argoproj.io", "applications", "Application")

	// Cold client must not trigger an inline SAR or receive the frame.
	if coldSARCalls.Load() != 0 {
		t.Fatalf("cold report client triggered %d inline SAR calls, want 0", coldSARCalls.Load())
	}
	select {
	case ev := <-chCold:
		t.Fatalf("cold client received unexpected frame: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}

	// Argo client receives its frame WITH diff.
	select {
	case ev := <-chArgo:
		raw, _ := json.Marshal(ev.Data)
		if !strings.Contains(string(raw), "spec.source.targetRevision") {
			t.Fatalf("Argo SSE frame lost diff: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("Argo client missed frame")
	}

	// Cached summary-only client receives text-free ClusterReport frame immediately.
	select {
	case ev := <-chSummary:
		raw, _ := json.Marshal(ev.Data)
		if strings.Contains(string(raw), "secret diff") || strings.Contains(string(raw), `"diff"`) {
			t.Fatalf("ClusterReport SSE frame leaked diff: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("cached summary-only client missed ClusterReport frame")
	}

	// Denied client receives nothing.
	select {
	case ev := <-chDenied:
		t.Fatalf("denied client received unexpected frame: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}

	// Cached grant fast path: newSSEClientAuthorizer reuses cached permCache grants with 0 fresh SARs.
	t.Cleanup(k8s.SnapshotTestConnection())
	var freshSARs atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		freshSARs.Add(1)
		return jsonHTTPResponse(http.StatusInternalServerError, `{"message":"should not be called"}`), nil
	})
	k8s.InstallTestConnection("sveltos-sse-cached", nil, sarClient, nil)
	_ = admitTestConnection(t, "sveltos-sse-cached")
	t.Cleanup(k8s.RetireServingConnection)

	srv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	srv.seedUserPerms("warm-sse-viewer", nil, perms)
	authz := srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "warm-sse-viewer"})
	if allowed, hit := authz.AuthorizeCached(sveltos.ConfigGroup, "clusterreports", "fleet", "list"); !hit || !allowed {
		t.Fatalf("warm cached clustersummaries grant got (%v, %v), want (true, true)", allowed, hit)
	}
	if freshSARs.Load() != 0 {
		t.Fatalf("warm cached grant issued %d fresh SARs, want 0", freshSARs.Load())
	}
}

// TestSveltosSharedWithoutAuthReportDrawerRawSearchAndSSE covers the shared
// unauthenticated listener across report drawer, raw report list, search, and
// SSE: same-origin accepted with Secret/Helm redaction intact, cross-site 403.
func TestSveltosSharedWithoutAuthReportDrawerRawSearchAndSSE(t *testing.T) {
	addPackageNamespaces(t, "fleet")

	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"namespace": "fleet", "name": "shared-prof--sveltos--spoke-a"},
		"spec":       map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "--- old\n+++ new\n+secret: shared-noauth-secret\n", "resource": map[string]any{"group": "", "kind": "Secret", "namespace": "apps", "name": "sec"}},
				map[string]any{"action": "Update", "message": "--- old\n+++ new\n+plain: shared-noauth-plain\n", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cm"}},
			},
			"releaseReports": []any{
				map[string]any{"action": "Update Values", "releaseNamespace": "apps", "releaseName": "app", "message": "--- old\n+++ new\n+token: shared-noauth-helm-secret\n"},
			},
		},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		repGVR: "ClusterReportList",
	}, rep)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(repGVR); err != nil || !dc.WaitForSync(repGVR, 5*time.Second) {
		t.Fatal("clusterreports cache did not sync")
	}

	srv := New(Config{ListenAddress: "0.0.0.0"})
	t.Cleanup(srv.Stop)
	h := srv.Handler()

	paths := []string{
		"/api/resources/clusterreports/fleet/shared-prof--sveltos--spoke-a?group=" + sveltos.ConfigGroup,
		"/api/resources/clusterreports?group=" + sveltos.ConfigGroup + "&namespaces=fleet",
		"/api/search?q=" + url.QueryEscape("kind:ClusterReport shared-prof") + "&include=raw&context=none",
	}
	for _, p := range paths {
		wCross := serveSveltosGet(h, p, "", "", "cross-site")
		if wCross.Code != http.StatusForbidden {
			t.Fatalf("cross-site %s = %d, want 403", p, wCross.Code)
		}
		wSame := serveSveltosGet(h, p, "", "", "same-origin")
		if wSame.Code != http.StatusOK {
			t.Fatalf("same-origin %s = %d %s", p, wSame.Code, wSame.Body.String())
		}
		body := wSame.Body.String()
		if strings.Contains(body, "shared-noauth-secret") || strings.Contains(body, "shared-noauth-helm-secret") {
			t.Fatalf("same-origin auth-off %s leaked Secret/Helm values: %s", p, body)
		}
		if !strings.Contains(body, "shared-noauth-plain") {
			t.Fatalf("same-origin auth-off %s missing plain diff: %s", p, body)
		}
	}

	// SSE endpoint rejects cross-site on shared unauthenticated listener.
	wSSECross := serveSveltosGet(h, "/api/events/stream", "", "", "cross-site")
	if wSSECross.Code != http.StatusForbidden {
		t.Fatalf("cross-site /api/events/stream = %d, want 403", wSSECross.Code)
	}
}

// TestMixedArgoFluxSveltosSearchAndSSE verifies shipped Argo CD and Flux
// search and SSE paths stay intact alongside Sveltos ClusterReport projection.
func TestMixedArgoFluxSveltosSearchAndSSE(t *testing.T) {
	addPackageNamespaces(t, "argocd", "flux-system", "fleet")

	argoGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	fluxGVR := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}

	argoApp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": "argocd", "name": "mixed-argo-app"},
		"spec":       map[string]any{"project": "default"},
	}}
	fluxKS := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": "flux-system", "name": "mixed-flux-ks"},
		"spec":       map[string]any{"path": "./clusters/prod"},
	}}
	sveltosRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"namespace": "fleet", "name": "mixed-sveltos--sveltos--spoke-a"},
		"spec":       map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "--- old\n+++ new\n+secret: mixed-secret-canary\n", "resource": map[string]any{"group": "", "kind": "Secret", "namespace": "apps", "name": "sec"}},
				map[string]any{"action": "Update", "message": "--- old\n+++ new\n+plain: mixed-plain-canary\n", "resource": map[string]any{"group": "", "kind": "ConfigMap", "namespace": "apps", "name": "cm"}},
			},
		},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		argoGVR: "ApplicationList",
		fluxGVR: "KustomizationList",
		repGVR:  "ClusterReportList",
	}, argoApp, fluxKS, sveltosRep)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: argoGVR.Group, Version: argoGVR.Version, Kind: "Application", Name: argoGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: fluxGVR.Group, Version: fluxGVR.Version, Kind: "Kustomization", Name: fluxGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{argoGVR, fluxGVR, repGVR} {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s did not sync", gvr.Resource)
		}
	}

	srv := New(Config{})
	t.Cleanup(srv.Stop)

	w := serveSveltosGet(srv.Handler(), "/api/search?q=mixed-&include=raw&context=none", "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("mixed search = %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{"mixed-argo-app", "mixed-flux-ks", "mixed-sveltos--sveltos--spoke-a", "mixed-plain-canary"} {
		if !strings.Contains(body, want) {
			t.Fatalf("mixed search missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "mixed-secret-canary") {
		t.Fatalf("mixed search leaked Sveltos Secret diff: %s", body)
	}

	// Verify SSE event data retains diffs for Argo and Flux while omitting diffs for Sveltos ClusterReport.
	fluxEvent := resourceChangeEventData(k8s.ResourceChange{
		Kind: "Kustomization", Group: fluxGVR.Group, Resource: fluxGVR.Resource,
		Namespace: "flux-system", Name: "mixed-flux-ks", Operation: "update",
		Diff: &k8s.DiffInfo{Summary: "spec.path: ./a -> ./b"},
	}, fluxGVR.Group)
	fluxJSON, _ := json.Marshal(fluxEvent)
	if !strings.Contains(string(fluxJSON), "spec.path") {
		t.Fatalf("Flux SSE frame lost diff: %s", fluxJSON)
	}
	sveltosEvent := resourceChangeEventData(k8s.ResourceChange{
		Kind: "ClusterReport", Group: repGVR.Group, Resource: repGVR.Resource,
		Namespace: "fleet", Name: "mixed-sveltos--sveltos--spoke-a", Operation: "update",
		Diff: &k8s.DiffInfo{Summary: "should be omitted"},
	}, repGVR.Group)
	sveltosJSON, _ := json.Marshal(sveltosEvent)
	if strings.Contains(string(sveltosJSON), "should be omitted") || strings.Contains(string(sveltosJSON), `"diff"`) {
		t.Fatalf("Sveltos ClusterReport SSE frame leaked diff: %s", sveltosJSON)
	}
}
