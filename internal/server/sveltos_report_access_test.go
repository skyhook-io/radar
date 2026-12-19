package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

var sveltosClusterReportGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}

const (
	sveltosSecretValue     = "c3VwZXItc2VjcmV0"
	sveltosValuesSecret    = "c2VjcmV0LXZhbHVl"
	sveltosConfigMapValueA = "replicas-from-60"
	sveltosConfigMapValueB = "replicas-from-90"
	sveltosWebhookSecret   = "sk-liveSecretToken1234567890abcd"
)

func makeSveltosReportClusterSummary(profile *unstructured.Unstructured, namespace, clusterName string) *unstructured.Unstructured {
	summary := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"clusterName":        clusterName,
			"clusterNamespace":   namespace,
			"clusterType":        "Sveltos",
			"clusterProfileSpec": runtime.DeepCopyJSONValue(profile.Object["spec"]),
		},
	}}
	summary.SetAPIVersion(profile.GetAPIVersion())
	summary.SetKind("ClusterSummary")
	summary.SetName(profile.GetName() + "-sveltos-" + clusterName)
	summary.SetNamespace(namespace)
	summary.SetLabels(map[string]string{
		"projectsveltos.io/cluster-name":         clusterName,
		"projectsveltos.io/cluster-profile-name": profile.GetName(),
		"projectsveltos.io/cluster-type":         "Sveltos",
	})
	summary.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: profile.GetAPIVersion(),
		Kind:       profile.GetKind(),
		Name:       profile.GetName(),
		UID:        profile.GetUID(),
	}})
	return summary
}

func setupSveltosClusterReport(t *testing.T) {
	t.Helper()
	addPackageNamespaces(t, "fleet")
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := sveltosClusterReportGVR

	cpUID := types.UID("team-quotas-uid")
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "team-quotas", "uid": string(cpUID)},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "limits"}},
			"helmCharts": []any{map[string]any{"chartName": "app"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
			},
		},
	}}

	makeReport := func(clusterName, configMapDiff string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"clusterName": clusterName, "clusterNamespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
						"message": "--- deployed\n+++ proposed\n-  token: " + sveltosSecretValue + "\n"},
					map[string]any{"action": "Error", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "webhook-err"},
						"message": "admission webhook rejected value " + sveltosWebhookSecret},
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
						"message": "--- deployed\n+++ proposed\n-  cpu: " + configMapDiff + "\n"},
				},
				"releaseReports": []any{
					map[string]any{"action": "Update Values", "chartName": "app", "releaseNamespace": "apps",
						"message": "--- old\n+++ new\n-  password: " + sveltosValuesSecret + "\n"},
				},
			},
		}}
		u.SetAPIVersion("config.projectsveltos.io/v1beta1")
		u.SetKind("ClusterReport")
		u.SetNamespace("fleet")
		u.SetName("team-quotas--sveltos--" + clusterName)
		u.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "config.projectsveltos.io/v1beta1", Kind: "ClusterProfile", Name: "team-quotas", UID: cpUID,
		}})
		return u
	}

	repA := makeReport("spoke-a", sveltosConfigMapValueA)
	repB := makeReport("spoke-b", sveltosConfigMapValueB)
	sumA := makeSveltosReportClusterSummary(cp, "fleet", "spoke-a")
	sumB := makeSveltosReportClusterSummary(cp, "fleet", "spoke-b")

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, cp, repA, repB, sumA, sumB)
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
}

func TestProxyAuth_SveltosClusterReportAccessTiersInVisibleNamespace(t *testing.T) {
	setupSveltosClusterReport(t)
	for _, tt := range []struct {
		name               string
		summaries, reports bool
	}{
		{"summary reader without report RBAC", true, false},
		{"summary and exact report reader", true, true},
		{"report RBAC without summary access", false, true},
		{"neither summary nor report access", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := newProxyAuthServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
			perms.SetCanI("get", "config.projectsveltos.io", "clusterprofiles", "", true)
			for _, ns := range []string{"", "fleet"} {
				for _, verb := range []string{"list", "get"} {
					perms.SetCanI(verb, "config.projectsveltos.io", "clustersummaries", ns, tt.summaries)
					perms.SetCanI(verb, "config.projectsveltos.io", "clusterreports", ns, tt.reports)
				}
			}
			srv.seedUserPerms("viewer", nil, perms)

			// 1. Generic resource read paths.
			for _, path := range []string{
				"/api/resources/clusterreports?group=config.projectsveltos.io&namespaces=fleet",
				"/api/resources/clusterreports/fleet/team-quotas--sveltos--spoke-a?group=config.projectsveltos.io",
			} {
				w := serveSveltosGet(srv.Handler(), path, "viewer", "", "same-origin")
				body := w.Body.String()
				if strings.Contains(body, sveltosSecretValue) || strings.Contains(body, sveltosValuesSecret) || strings.Contains(body, sveltosWebhookSecret) {
					t.Fatalf("%s: response leaked secret material: %s", path, body)
				}
				switch {
				case tt.summaries || tt.reports:
					if w.Code != http.StatusOK || !strings.Contains(body, sveltosConfigMapValueA) ||
						!strings.Contains(body, k8score.SveltosSecretDiffWithheld) ||
						!strings.Contains(body, k8score.SveltosValuesDiffWithheld) ||
						!strings.Contains(body, "[REDACTED]") {
						t.Errorf("%s: status %d body %s, want full secret-redacted report for plain profile", path, w.Code, body)
					}
					if strings.Contains(path, "/fleet/") && !strings.Contains(body, `"detail":"full"`) {
						t.Errorf("%s: single-object read body %s, want sveltos.report.plan.detail=full", path, body)
					}
				default:
					if w.Code != http.StatusForbidden || strings.Contains(body, sveltosConfigMapValueA) {
						t.Errorf("%s: status %d body %s, want 403 without report", path, w.Code, body)
					}
				}
			}

			// 2. Derived Sveltos profile detail evidence and plan-overview includes.
			for _, path := range []string{
				"/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=evidence",
				"/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=plan-overview",
			} {
				w := serveSveltosGet(srv.Handler(), path, "viewer", "", "same-origin")
				body := w.Body.String()
				if w.Code != http.StatusOK {
					t.Fatalf("%s: status %d body %s, want 200", path, w.Code, body)
				}
				if strings.Contains(body, sveltosSecretValue) || strings.Contains(body, sveltosValuesSecret) || strings.Contains(body, sveltosWebhookSecret) {
					t.Fatalf("%s: response leaked secret material: %s", path, body)
				}
				var detail sveltos.ProfileDetail
				if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
					t.Fatalf("%s: decode ProfileDetail: %v", path, err)
				}
				switch {
				case tt.summaries || tt.reports:
					if !strings.Contains(body, `"detail":"full"`) {
						t.Errorf("%s: body %s, want full secret-redacted plan for plain profile", path, body)
					}
					if strings.Contains(path, "include=evidence") {
						if !strings.Contains(body, `"withheldReason":"secret_object"`) ||
							!strings.Contains(body, `"withheldReason":"helm_values"`) {
							t.Errorf("%s: body %s, want per-entry secret/helm withheld reasons on include=evidence", path, body)
						}
						if !strings.Contains(body, sveltosConfigMapValueA) || !strings.Contains(body, "[REDACTED]") {
							t.Errorf("%s: body %s, want per-target diff and redacted message on include=evidence", path, body)
						}
					}
					if strings.Contains(path, "plan-overview") {
						if len(detail.PlanOverview.Items) != 1 || detail.PlanOverview.Items[0].GroupingBasis != sveltos.PlanGroupBasisActionOutline || len(detail.PlanOverview.Items[0].Targets.Items) != 2 {
							t.Errorf("%s: plain-profile summary/report reader should see 1 action_outline plan group covering both targets, got %+v", path, detail.PlanOverview.Items)
						} else if !slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldSecretObject) ||
							!slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldHelmValues) {
							t.Errorf("%s: planOverview missing aggregated withheldReasons: %+v", path, detail.PlanOverview.Items[0].WithheldReasons)
						}
					}
				default:
					if strings.Contains(body, sveltosConfigMapValueA) || !strings.Contains(body, `"user_forbidden"`) {
						t.Errorf("%s: body %s, want user_forbidden gap without plan", path, body)
					}
				}
			}

			// 3. REST search (token + raw + CEL filter): either list clustersummaries or exact list clusterreports grants search access.
			searchQueries := []string{
				"/api/search?q=" + url.QueryEscape("kind:ClusterReport "+sveltosConfigMapValueA) + "&include=raw&context=none",
				"/api/search?q=" + url.QueryEscape("kind:ClusterReport") + "&filter=" + url.QueryEscape(`status.resourceReports.exists(r, r.message.contains("`+sveltosConfigMapValueA+`"))`) + "&include=raw&context=none",
			}
			for _, path := range searchQueries {
				w := serveSveltosGet(srv.Handler(), path, "viewer", "", "same-origin")
				body := w.Body.String()
				if w.Code != http.StatusOK {
					t.Fatalf("%s: status %d body %s, want 200", path, w.Code, body)
				}
				for _, secret := range []string{sveltosSecretValue, sveltosValuesSecret, sveltosWebhookSecret} {
					if strings.Contains(body, secret) {
						t.Fatalf("%s: search leaked secret %q: %s", path, secret, body)
					}
				}
				var res struct {
					Hits []struct {
						Kind string `json:"kind"`
						Name string `json:"name"`
					} `json:"hits"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
					t.Fatalf("%s: decode search result: %v", path, err)
				}
				if tt.summaries || tt.reports {
					if len(res.Hits) != 1 || res.Hits[0].Kind != "ClusterReport" || !strings.Contains(body, sveltosConfigMapValueA) {
						t.Errorf("%s: summary/report caller on plain profile expected 1 ClusterReport hit, got %+v body=%s", path, res.Hits, body)
					}
				} else {
					if len(res.Hits) != 0 || strings.Contains(body, sveltosConfigMapValueA) || strings.Contains(body, "team-quotas--sveltos--spoke-a") {
						t.Errorf("%s: caller without summary or report access got hits=%+v body=%s", path, res.Hits, body)
					}
				}
			}
		})
	}

	// Local / no-auth search keeps ClusterReports searchable while still redacting secrets.
	t.Run("local no-auth search still finds ClusterReports with secret redaction", func(t *testing.T) {
		srv := New(Config{})
		t.Cleanup(srv.Stop)
		w := serveSveltosGet(srv.Handler(), "/api/search?q="+url.QueryEscape("kind:ClusterReport "+sveltosConfigMapValueA)+"&include=raw&context=none", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("local search status %d: %s", w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "team-quotas--sveltos--spoke-a") || !strings.Contains(body, sveltosConfigMapValueA) {
			t.Fatalf("local search missed ClusterReport: %s", body)
		}
		for _, secret := range []string{sveltosSecretValue, sveltosValuesSecret, sveltosWebhookSecret} {
			if strings.Contains(body, secret) {
				t.Fatalf("local search leaked secret %q: %s", secret, body)
			}
		}
		wSec := serveSveltosGet(srv.Handler(), "/api/search?q="+url.QueryEscape("kind:ClusterReport "+sveltosWebhookSecret)+"&context=none", "", "", "same-origin")
		if wSec.Code != http.StatusOK || strings.Contains(wSec.Body.String(), "team-quotas--sveltos--spoke-a") {
			t.Fatalf("local search matched redacted webhook secret: status=%d body=%s", wSec.Code, wSec.Body.String())
		}
	})
}

func TestProxyAuth_SveltosClusterReportSecretSourceAndFailClosed(t *testing.T) {
	addPackageNamespaces(t, "fleet")
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := sveltosClusterReportGVR

	const (
		plainDiffA   = "plain-cm-diff-alpha"
		secretDiffA  = "secret-src-diff-alpha"
		secretDiffB  = "secret-src-diff-beta"
		secretErrMsg = "admission webhook rejected plain-hint-alpha"
		orphanDiff   = "orphan-cm-diff-alpha"
	)

	plainUID := types.UID("plain-prof-uid")
	plainCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "plain-prof", "uid": string(plainUID)},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "limits"}},
			"helmCharts": []any{map[string]any{
				"chartName": "app",
				"registryCredentialsConfig": map[string]any{
					"credentials": map[string]any{"kind": "Secret", "namespace": "sveltos", "name": "regcred"},
				},
			}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}

	secretUID := types.UID("secret-prof-uid")
	secretCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "secret-prof", "uid": string(secretUID)},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "limits"}},
			"templateResourceRefs": []any{
				map[string]any{
					"identifier": "DBCreds",
					"resource":   map[string]any{"apiVersion": "v1", "kind": "Secret", "namespace": "fleet", "name": "db-creds"},
				},
			},
			"helmCharts": []any{map[string]any{"chartName": "app"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
			},
		},
	}}

	makeReport := func(profName string, profUID types.UID, clusterName, cmDiff, errMsg string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"clusterName": clusterName, "clusterNamespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
						"message": "--- deployed\n+++ proposed\n-  token: " + sveltosSecretValue + "\n"},
					map[string]any{"action": "Error", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "err-cm"},
						"message": errMsg},
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
						"message": "--- deployed\n+++ proposed\n-  cpu: " + cmDiff + "\n"},
				},
				"releaseReports": []any{
					map[string]any{"action": "Update Values", "chartName": "app", "releaseNamespace": "apps",
						"message": "--- old\n+++ new\n-  password: " + sveltosValuesSecret + "\n"},
				},
			},
		}}
		u.SetAPIVersion("config.projectsveltos.io/v1beta1")
		u.SetKind("ClusterReport")
		u.SetNamespace("fleet")
		u.SetName(profName + "--sveltos--" + clusterName)
		u.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
		if profUID != "" {
			u.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: "config.projectsveltos.io/v1beta1", Kind: "ClusterProfile", Name: profName, UID: profUID,
			}})
		}
		return u
	}

	plainRep := makeReport("plain-prof", plainUID, "spoke-a", plainDiffA, "plain webhook warning")
	secretRepA := makeReport("secret-prof", secretUID, "spoke-a", secretDiffA, secretErrMsg)
	secretRepB := makeReport("secret-prof", secretUID, "spoke-b", secretDiffB, "admission webhook rejected plain-hint-beta")
	orphanRep := makeReport("missing-prof", types.UID("missing-uid"), "spoke-a", orphanDiff, "orphan webhook error")
	plainSum := makeSveltosReportClusterSummary(plainCP, "fleet", "spoke-a")
	secretSumA := makeSveltosReportClusterSummary(secretCP, "fleet", "spoke-a")
	secretSumB := makeSveltosReportClusterSummary(secretCP, "fleet", "spoke-b")

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, plainCP, secretCP, plainRep, secretRepA, secretRepB, orphanRep, plainSum, secretSumA, secretSumB)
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

	seedUser := func(srv *Server, user string, reports bool) {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"list", "get"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, true)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, reports)
			}
		}
		srv.seedUserPerms(user, nil, perms)
	}

	t.Run("summary-only reader", func(t *testing.T) {
		srv := newProxyAuthServer(t)
		seedUser(srv, "summary-viewer", false)

		// (a) Plain profile (even with registryCredentialsConfig): sees ConfigMap diff, (c) Secret & values diffs still withheld.
		for _, path := range []string{
			"/api/resources/clusterreports/fleet/plain-prof--sveltos--spoke-a?group=config.projectsveltos.io",
			"/api/ai/resources/clusterreports/fleet/plain-prof--sveltos--spoke-a?group=config.projectsveltos.io&context=none",
		} {
			w := serveSveltosGet(srv.Handler(), path, "summary-viewer", "", "same-origin")
			body := w.Body.String()
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d body %s", path, w.Code, body)
			}
			if !strings.Contains(body, plainDiffA) || !strings.Contains(body, "plain webhook warning") {
				t.Errorf("%s: expected plain ConfigMap diff and message, got %s", path, body)
			}
			if strings.Contains(body, sveltosSecretValue) || strings.Contains(body, sveltosValuesSecret) {
				t.Errorf("%s: leaked Secret/values diff: %s", path, body)
			}
			if !strings.Contains(body, k8score.SveltosSecretDiffWithheld) || !strings.Contains(body, k8score.SveltosValuesDiffWithheld) {
				t.Errorf("%s: missing Secret/values withheld message: %s", path, body)
			}
		}

		// (b) Secret-source profile: ConfigMap diff AND Sveltos message both withheld across REST, AI, profile detail, plan-overview, and search.
		for _, path := range []string{
			"/api/resources/clusterreports/fleet/secret-prof--sveltos--spoke-a?group=config.projectsveltos.io",
			"/api/ai/resources/clusterreports/fleet/secret-prof--sveltos--spoke-a?group=config.projectsveltos.io&context=none",
			"/api/resources/clusterreports?group=config.projectsveltos.io&namespaces=fleet",
			"/api/ai/resources/clusterreports?group=config.projectsveltos.io&namespaces=fleet&verbosity=detail&context=none",
		} {
			w := serveSveltosGet(srv.Handler(), path, "summary-viewer", "", "same-origin")
			body := w.Body.String()
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d body %s", path, w.Code, body)
			}
			for _, forbidden := range []string{secretDiffA, secretDiffB, secretErrMsg, "plain-hint-alpha", "plain-hint-beta", orphanDiff, "orphan webhook error", sveltosSecretValue, sveltosValuesSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s: leaked withheld content %q: %s", path, forbidden, body)
				}
			}
			if !strings.Contains(body, k8score.SveltosSecretSourceWithheld) || !strings.Contains(body, k8score.SveltosSecretDiffWithheld) || !strings.Contains(body, k8score.SveltosValuesDiffWithheld) {
				t.Errorf("%s: missing expected withheld notices: %s", path, body)
			}
			if strings.Contains(path, "/secret-prof--sveltos--spoke-a") && strings.Contains(path, "/api/resources/") && !strings.Contains(body, `"detail":"full"`) {
				t.Errorf("%s: want detail=full on secretSource report, got %s", path, body)
			}
		}

		for _, path := range []string{
			"/api/sveltos/profiles/clusterprofiles/_/secret-prof?include=evidence",
			"/api/sveltos/profiles/clusterprofiles/_/secret-prof?include=plan-overview",
		} {
			w := serveSveltosGet(srv.Handler(), path, "summary-viewer", "", "same-origin")
			body := w.Body.String()
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d body %s", path, w.Code, body)
			}
			for _, forbidden := range []string{secretDiffA, secretDiffB, secretErrMsg, "plain-hint-alpha", "plain-hint-beta", sveltosSecretValue, sveltosValuesSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s: leaked withheld content %q: %s", path, forbidden, body)
				}
			}
			if strings.Contains(path, "include=evidence") {
				if !strings.Contains(body, `"withheldReason":"secret_source_profile"`) || !strings.Contains(body, `"withheldReason":"secret_object"`) || !strings.Contains(body, `"withheldReason":"helm_values"`) {
					t.Errorf("%s: missing expected withheld reasons: %s", path, body)
				}
			}
			if strings.Contains(path, "plan-overview") {
				var detail sveltos.ProfileDetail
				if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
					t.Fatalf("decode ProfileDetail: %v", err)
				}
				if len(detail.PlanOverview.Items) != 1 ||
					!slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldSecretSourceProfile) ||
					!slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldSecretObject) ||
					!slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldHelmValues) {
					t.Errorf("secret-source summary reader must see 1 merged plan group with aggregated withheldReasons, got %+v", detail.PlanOverview.Items)
				}
			}
		}

		// Search parity for (b): withheld diff and withheld Sveltos message must not match token or CEL search.
		for _, q := range []string{
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport "+secretDiffA) + "&include=raw&context=none",
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport plain-hint-alpha") + "&include=raw&context=none",
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport") + "&filter=" + url.QueryEscape(`status.resourceReports.exists(r, r.message.contains("`+secretDiffA+`"))`) + "&include=raw&context=none",
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport") + "&filter=" + url.QueryEscape(`status.resourceReports.exists(r, r.message.contains("plain-hint-alpha"))`) + "&include=raw&context=none",
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport "+orphanDiff) + "&include=raw&context=none",
		} {
			w := serveSveltosGet(srv.Handler(), q, "summary-viewer", "", "same-origin")
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d body %s", q, w.Code, w.Body.String())
			}
			var res struct {
				Hits []map[string]any `json:"hits"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
				t.Fatalf("%s: decode: %v", q, err)
			}
			if len(res.Hits) != 0 {
				t.Errorf("%s: search matched withheld ClusterReport text: %s", q, w.Body.String())
			}
		}

		// (d) Unresolvable owner profile fails closed to structure-only.
		wOrphan := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports/fleet/missing-prof--sveltos--spoke-a?group=config.projectsveltos.io", "summary-viewer", "", "same-origin")
		orphanBody := wOrphan.Body.String()
		if wOrphan.Code != http.StatusOK || !strings.Contains(orphanBody, `"detail":"structure"`) ||
			strings.Contains(orphanBody, orphanDiff) || strings.Contains(orphanBody, "orphan webhook error") ||
			strings.Contains(orphanBody, `"message"`) || !strings.Contains(orphanBody, `"limits"`) {
			t.Errorf("orphan report = status %d body %s, want fail-closed structure-only", wOrphan.Code, orphanBody)
		}
	})

	t.Run("exact clusterreports reader unchanged on secret-source profile", func(t *testing.T) {
		srv := newProxyAuthServer(t)
		seedUser(srv, "report-viewer", true)

		w := serveSveltosGet(srv.Handler(), "/api/resources/clusterreports/fleet/secret-prof--sveltos--spoke-a?group=config.projectsveltos.io", "report-viewer", "", "same-origin")
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, secretDiffA) || !strings.Contains(body, secretErrMsg) || strings.Contains(body, k8score.SveltosSecretSourceWithheld) {
			t.Fatalf("full report reader should not be withheld under rule 2: status=%d body=%s", w.Code, body)
		}
		if strings.Contains(body, sveltosSecretValue) || strings.Contains(body, sveltosValuesSecret) {
			t.Fatalf("full report reader leaked Secret/values diff: %s", body)
		}

		wPlan := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/secret-prof?include=plan-overview", "report-viewer", "", "same-origin")
		var detail sveltos.ProfileDetail
		if err := json.Unmarshal(wPlan.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode ProfileDetail: %v", err)
		}
		if len(detail.PlanOverview.Items) != 1 || detail.PlanOverview.Items[0].GroupingBasis != sveltos.PlanGroupBasisActionOutline || len(detail.PlanOverview.Items[0].Targets.Items) != 2 {
			t.Fatalf("full report reader on secret-prof should see 1 action_outline plan group for both targets, got %+v", detail.PlanOverview.Items)
		}
		if slices.Contains(detail.PlanOverview.Items[0].WithheldReasons, sveltos.WithheldSecretSourceProfile) {
			t.Fatalf("full report reader should not have secret_source_profile withheld reason: %+v", detail.PlanOverview.Items[0].WithheldReasons)
		}
		wEv := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/secret-prof?include=evidence", "report-viewer", "", "same-origin")
		if evBody := wEv.Body.String(); wEv.Code != http.StatusOK || !strings.Contains(evBody, secretDiffA) || !strings.Contains(evBody, secretErrMsg) {
			t.Fatalf("full report reader include=evidence missing per-target diffs: status=%d body=%s", wEv.Code, evBody)
		}
	})

	t.Run("reports-only caller without summary access searches secret-source ClusterReports with full projection", func(t *testing.T) {
		srv := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"list", "get"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, true)
			}
		}
		srv.seedUserPerms("reports-only", nil, perms)

		for _, q := range []string{
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport "+secretDiffA) + "&include=raw&context=none",
			"/api/search?q=" + url.QueryEscape("kind:ClusterReport") + "&filter=" + url.QueryEscape(`status.resourceReports.exists(r, r.message.contains("`+secretErrMsg+`"))`) + "&include=raw&context=none",
		} {
			w := serveSveltosGet(srv.Handler(), q, "reports-only", "", "same-origin")
			body := w.Body.String()
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d body %s", q, w.Code, body)
			}
			if !strings.Contains(body, "secret-prof--sveltos--spoke-a") || !strings.Contains(body, secretDiffA) || !strings.Contains(body, secretErrMsg) {
				t.Errorf("%s: reports-only caller missed full ClusterReport hit: %s", q, body)
			}
			if strings.Contains(body, k8score.SveltosSecretSourceWithheld) || strings.Contains(body, sveltosSecretValue) || strings.Contains(body, sveltosValuesSecret) {
				t.Errorf("%s: unexpected secret-source withholding or secret leak: %s", q, body)
			}
		}
	})
}

func TestProxyAuth_SveltosWouldConflictCoverageAndIssueAccess(t *testing.T) {
	addPackageNamespaces(t, "fleet")
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := sveltosClusterReportGVR
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}

	cpUID := types.UID("guardrails-next-uid")
	profSpec := map[string]any{
		"syncMode":   "DryRun",
		"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
	}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next", "uid": string(cpUID)},
		"spec":       profSpec,
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}
	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name": "guardrails-next-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": string(cpUID),
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode":   "DryRun",
				"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "sveltos-fixtures", "name": "guardrails"}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}},
		},
	}}
	rep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name": "guardrails-next--sveltos--spoke-a", "namespace": "fleet",
			"labels": map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": string(cpUID),
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Conflict",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
				},
			},
		},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
		scGVR:  "SveltosClusterList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, cp, sc, sum, rep)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: scGVR.Group, Version: scGVR.Version, Kind: "SveltosCluster", Name: scGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR, repGVR, scGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	seedViewer := func(t *testing.T, profiles, summaries, reports bool) *Server {
		t.Helper()
		srv := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", profiles)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", profiles)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"list", "get"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, summaries)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, reports)
				perms.SetCanI(verb, sveltos.ClusterGroup, "sveltosclusters", ns, true)
			}
		}
		srv.seedUserPerms("viewer", nil, perms)
		return srv
	}

	t.Run("DryRun ClusterReport conflicts stay out of live Issues while profile detail surfaces them for summary+profile readers", func(t *testing.T) {
		fullReader := seedViewer(t, true, true, true)
		wFull := serveSveltosGet(fullReader.Handler(), "/api/issues/resource/ClusterSummary/fleet/guardrails-next-sveltos-spoke-a?group=config.projectsveltos.io", "viewer", "", "same-origin")
		if wFull.Code != http.StatusOK || strings.Contains(wFull.Body.String(), `"SveltosWouldConflict"`) {
			t.Fatalf("full reader live issues status=%d body=%s, want no SveltosWouldConflict", wFull.Code, wFull.Body.String())
		}

		summaryAndProfile := seedViewer(t, true, true, false)
		wPD := serveSveltosGet(summaryAndProfile.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next", "viewer", "", "same-origin")
		if wPD.Code != http.StatusOK {
			t.Fatalf("summary+profile reader profile detail status=%d body=%s", wPD.Code, wPD.Body.String())
		}
		var pd sveltos.ProfileDetail
		if err := json.Unmarshal(wPD.Body.Bytes(), &pd); err != nil {
			t.Fatalf("decode profile detail: %v", err)
		}
		if pd.Delivery.State != sveltos.StateWouldConflict || pd.Delivery.Counts.WouldConflict != 1 {
			t.Fatalf("summary+profile reader profile detail = delivery=%+v, want wouldConflict (1)", pd.Delivery)
		}

		neither := seedViewer(t, true, false, false)
		wDenied := serveSveltosGet(neither.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next", "viewer", "", "same-origin")
		if wDenied.Code != http.StatusOK {
			t.Fatalf("denied reader profile detail status=%d body=%s", wDenied.Code, wDenied.Body.String())
		}
		var pdDenied sveltos.ProfileDetail
		if err := json.Unmarshal(wDenied.Body.Bytes(), &pdDenied); err != nil {
			t.Fatalf("decode denied profile detail: %v", err)
		}
		if pdDenied.Delivery.State == sveltos.StateWouldConflict || pdDenied.Delivery.Counts.WouldConflict != 0 {
			t.Fatalf("caller without summary or report access leaked wouldConflict: delivery=%+v", pdDenied.Delivery)
		}
	})

	t.Run("denied ClusterReport conflict read records clusterreports coverage gap on overview, profile detail, and cluster detail", func(t *testing.T) {
		deniedReports := seedViewer(t, true, false, false)

		// Overview (profiles + registrations).
		wOv := serveSveltosGet(deniedReports.Handler(), "/api/sveltos/overview?include=profiles,registrations", "viewer", "", "same-origin")
		if wOv.Code != http.StatusOK {
			t.Fatalf("overview status=%d body=%s", wOv.Code, wOv.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
			t.Fatalf("decode overview: %v", err)
		}
		if cov := ov.Coverage["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "user_forbidden" {
			t.Fatalf("overview clusterreports coverage = %+v, want partial user_forbidden", cov)
		}

		// Default profile detail (without include=evidence / plan-overview).
		wPD := serveSveltosGet(deniedReports.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next", "viewer", "", "same-origin")
		if wPD.Code != http.StatusOK {
			t.Fatalf("profile detail status=%d body=%s", wPD.Code, wPD.Body.String())
		}
		var pd sveltos.ProfileDetail
		if err := json.Unmarshal(wPD.Body.Bytes(), &pd); err != nil {
			t.Fatalf("decode profile detail: %v", err)
		}
		if cov := pd.Coverage["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "user_forbidden" {
			t.Fatalf("profile detail clusterreports coverage = %+v, want partial user_forbidden", cov)
		}

		// Cluster detail.
		wCD := serveSveltosGet(deniedReports.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a", "viewer", "", "same-origin")
		if wCD.Code != http.StatusOK {
			t.Fatalf("cluster detail status=%d body=%s", wCD.Code, wCD.Body.String())
		}
		var cd sveltos.ClusterDetail
		if err := json.Unmarshal(wCD.Body.Bytes(), &cd); err != nil {
			t.Fatalf("decode cluster detail: %v", err)
		}
		if cov := cd.Coverage["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "user_forbidden" {
			t.Fatalf("cluster detail clusterreports coverage = %+v, want partial user_forbidden", cov)
		}

		// Shared helpers used by MCP: ReadSveltosProfilesDelivery and ReadSveltosClustersRollup.
		req := requestWithUser(http.MethodGet, "/", &auth.User{Username: "viewer"})
		conn := k8s.BoundOrCurrent(req.Context())
		started := readCache(conn)
		startedDyn := conn.DynamicResourceCache()
		readAuth := deniedReports.sveltosReadAuth(req)

		ovShared, _, changed := ReadSveltosProfilesDelivery(req.Context(), readAuth, conn, started, startedDyn, "clusterprofiles", []*unstructured.Unstructured{cp}, nil, 0, nil)
		if changed {
			t.Fatal("ReadSveltosProfilesDelivery reported cache changed")
		}
		if cov := ovShared.Coverage["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "user_forbidden" {
			t.Fatalf("ReadSveltosProfilesDelivery clusterreports coverage = %+v, want partial user_forbidden", cov)
		}

		_, relCov, changed := ReadSveltosClustersRollup(req.Context(), readAuth, conn, started, startedDyn, []*unstructured.Unstructured{sc}, nil, 0, nil)
		if changed {
			t.Fatal("ReadSveltosClustersRollup reported cache changed")
		}
		if cov := relCov["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "user_forbidden" {
			t.Fatalf("ReadSveltosClustersRollup clusterreports coverage = %+v, want partial user_forbidden", cov)
		}
	})
}

func TestSveltosResourceIssuesSkipsClusterReportWhileProfileDetailReportsGap(t *testing.T) {
	addPackageNamespaces(t, "fleet")
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := sveltosClusterReportGVR
	cpUID := types.UID("cp-gn-unchecked")

	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "guardrails-next", "uid": string(cpUID)},
		"spec":       map[string]any{"syncMode": "DryRun"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		},
	}}
	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name": "guardrails-next-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": string(cpUID),
			}},
		},
		"spec": map[string]any{
			"clusterNamespace":   "fleet",
			"clusterName":        "spoke-a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": map[string]any{"syncMode": "DryRun"},
		},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}},
		},
	}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, cp, sum)
	dyn.PrependReactor("list", "clusterreports", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterreports"}, "", nil)
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: cpGVR.Group, Version: cpGVR.Version, Kind: "ClusterProfile", Name: cpGVR.Resource, Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: sumGVR.Group, Version: sumGVR.Version, Kind: "ClusterSummary", Name: sumGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: repGVR.Group, Version: repGVR.Version, Kind: "ClusterReport", Name: repGVR.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}

	srv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	for _, ns := range []string{"", "fleet"} {
		for _, verb := range []string{"list", "get"} {
			perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, true)
		}
	}
	srv.seedUserPerms("viewer", nil, perms)

	w := serveSveltosGet(srv.Handler(), "/api/issues/resource/ClusterSummary/fleet/guardrails-next-sveltos-spoke-a?group=config.projectsveltos.io&coverage=1", "viewer", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp ResourceIssuesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Issues) != 0 {
		t.Fatalf("issues = %+v, want empty", resp.Issues)
	}
	if len(resp.Unchecked) != 0 {
		t.Fatalf("unchecked_sources = %+v, want empty since live Issues does not read ClusterReport", resp.Unchecked)
	}

	wPD := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/guardrails-next", "viewer", "", "same-origin")
	if wPD.Code != http.StatusOK {
		t.Fatalf("profile detail status=%d body=%s", wPD.Code, wPD.Body.String())
	}
	var pd sveltos.ProfileDetail
	if err := json.Unmarshal(wPD.Body.Bytes(), &pd); err != nil {
		t.Fatalf("decode profile detail: %v", err)
	}
	if cov := pd.Coverage["clusterreports"]; cov == nil || cov.Status != "partial" || len(cov.Gaps) == 0 || cov.Gaps[0].Code != "radar_forbidden" {
		t.Fatalf("profile detail clusterreports coverage = %+v, want partial radar_forbidden", cov)
	}
}
