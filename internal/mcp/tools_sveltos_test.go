package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func setupMCPSveltosClusterBudgetCluster(t *testing.T, objs ...runtime.Object) {
	t.Helper()
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
	)); err != nil {
		t.Fatalf("init typed cache: %v", err)
	}

	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	pGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}
	cfgGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterconfigurations"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	listKinds := map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		pGVR:   "ProfileList",
		sumGVR: "ClusterSummaryList",
		repGVR: "ClusterReportList",
		cfgGVR: "ClusterConfigurationList",
		scGVR:  "SveltosClusterList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objs...)
	verbs := []string{"get", "list", "watch"}
	resources := []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterReport", Name: "clusterreports", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterConfiguration", Name: "clusterconfigurations", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true, Verbs: verbs},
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
	for _, gvr := range []schema.GroupVersionResource{cpGVR, pGVR, sumGVR, repGVR, cfgGVR, scGVR} {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("sync %s failed: %v", gvr.Resource, err)
		}
	}
}

func TestEnrichSveltosClusterListCountCap(t *testing.T) {
	var raw []*unstructured.Unstructured
	var objs []runtime.Object
	for i := range 6 {
		ready := i > 0
		connStatus := "Healthy"
		reason := ""
		if i == 0 {
			connStatus = "Down"
			reason = strings.Repeat("disconnect-detail-", 40)
		} else {
			reason = strings.Repeat("info-", 40)
		}
		sc := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata": map[string]any{
				"name":      fmt.Sprintf("spoke-%02d", i),
				"namespace": "fleet",
				"uid":       fmt.Sprintf("uid-sc-%02d", i),
			},
			"status": map[string]any{
				"ready":            ready,
				"connectionStatus": connStatus,
				"failureMessage":   reason,
				"version":          "v1.31.1",
			},
		}}
		raw = append(raw, sc)
		objs = append(objs, sc)
	}
	setupMCPSveltosClusterBudgetCluster(t, objs...)

	conn := k8s.BoundOrCurrent(context.Background())
	started := currentReadCache(conn)
	startedDyn := conn.DynamicResourceCache()

	prevCount := mcpSveltosClusterEnrichMaxCount
	mcpSveltosClusterEnrichMaxCount = 2
	t.Cleanup(func() {
		mcpSveltosClusterEnrichMaxCount = prevCount
	})

	minified := make([]any, len(raw))
	for i, u := range raw {
		minified[i] = aicontext.MinifyUnstructured(u, aicontext.LevelSummary)
	}
	_, suffix, changed := enrichSveltosClusterList(
		context.Background(), conn, started, startedDyn,
		sveltos.ClusterGroup, "sveltosclusters", raw, minified, readTarget{},
	)
	if changed {
		t.Fatal("unexpected connection change")
	}
	var enriched []string
	for _, item := range minified {
		s := item.(*aicontext.ResourceSummary)
		if s.SveltosCluster != nil {
			enriched = append(enriched, s.Name)
		}
	}
	if len(enriched) != 2 || enriched[0] != "spoke-00" {
		t.Fatalf("enriched = %v, want 2 items led by disconnected spoke-00", enriched)
	}
	if !strings.Contains(suffix, "attached to 2 of 6 clusters") {
		t.Fatalf("summary suffix = %q, want truncation note", suffix)
	}
}

func TestMCPSveltosReportDisclosureAuthMode(t *testing.T) {
	const (
		secretVal     = "c3VwZXItc2VjcmV0"
		valuesSecret  = "c2VjcmV0LXZhbHVl"
		webhookSecret = "sk-liveSecretToken1234567890abcd"
		diffA         = "replicas-from-60"
		diffB         = "replicas-from-90"
	)
	cpUID := "cp-dryrun-uid"
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "team-quotas", "uid": cpUID},
		"spec": map[string]any{
			"syncMode":   "DryRun",
			"policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "limits"}},
			"helmCharts": []any{map[string]any{"chartName": "app"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
			},
		},
	}}
	makeSummary := func(profile *unstructured.Unstructured, clusterName string) *unstructured.Unstructured {
		summary := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{
				"clusterName":        clusterName,
				"clusterNamespace":   "fleet",
				"clusterType":        "Sveltos",
				"clusterProfileSpec": runtime.DeepCopyJSONValue(profile.Object["spec"]),
			},
		}}
		summary.SetAPIVersion(profile.GetAPIVersion())
		summary.SetKind("ClusterSummary")
		summary.SetName(profile.GetName() + "-sveltos-" + clusterName)
		summary.SetNamespace("fleet")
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
	makeRep := func(clusterName, cmDiff string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"name":      "team-quotas--sveltos--" + clusterName,
				"namespace": "fleet",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "team-quotas",
					"uid":        cpUID,
				}},
			},
			"spec": map[string]any{"clusterName": clusterName, "clusterNamespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
						"message": "--- deployed\n+++ proposed\n-  token: " + secretVal + "\n"},
					map[string]any{"action": "Error", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "webhook-err"},
						"message": "webhook rejected " + webhookSecret},
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
						"message": "--- deployed\n+++ proposed\n-  cpu: " + cmDiff + "\n"},
				},
				"releaseReports": []any{
					map[string]any{"action": "Update Values", "chartName": "app", "releaseNamespace": "apps",
						"message": "--- old\n+++ new\n-  password: " + valuesSecret + "\n"},
				},
			},
		}}
	}

	plainObjects := []runtime.Object{
		cp, makeRep("spoke-a", diffA), makeRep("spoke-b", diffB),
		makeSummary(cp, "spoke-a"), makeSummary(cp, "spoke-b"),
	}
	setupMCPSveltosClusterBudgetCluster(t, plainObjects...)
	t.Cleanup(func() { getPermCache().Invalidate() })

	callText := func(t *testing.T, res any) string {
		t.Helper()
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("summary-only caller sees plain-profile diffs with Secret diffs withheld across generic, derived, and search MCP tools", func(t *testing.T) {
		ctx := withRestrictedUser(t, "summary-viewer", []string{"fleet"})
		perms := getPermCache().Get("summary-viewer", nil)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"get", "list"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, true)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
			}
		}

		// Generic list_resources on ClusterReport
		listRes, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "clusterreports", Group: sveltos.ConfigGroup, Namespace: "fleet", Context: "none"})
		if err != nil {
			t.Fatalf("list_resources clusterreports: %v", err)
		}
		listBody := callText(t, listRes)
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
			if strings.Contains(listBody, forbidden) {
				t.Errorf("list_resources leaked %q: %s", forbidden, listBody)
			}
		}

		// Generic get_resource on ClusterReport (plain profile)
		getRepRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterReport", Group: sveltos.ConfigGroup, Namespace: "fleet", Name: "team-quotas--sveltos--spoke-a", Context: "none"})
		if err != nil {
			t.Fatalf("get_resource ClusterReport: %v", err)
		}
		getRepBody := callText(t, getRepRes)
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
			if strings.Contains(getRepBody, forbidden) {
				t.Errorf("get_resource ClusterReport leaked %q: %s", forbidden, getRepBody)
			}
		}
		if !strings.Contains(getRepBody, diffA) || !strings.Contains(getRepBody, k8score.SveltosSecretDiffWithheld) || !strings.Contains(getRepBody, "[REDACTED]") {
			t.Errorf("get_resource ClusterReport on plain profile missing expected redacted diff: %s", getRepBody)
		}

		// Derived get_resource and diagnose on ClusterProfile (plain profile)
		for _, name := range []string{"get_resource", "diagnose"} {
			var body string
			if name == "get_resource" {
				res, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterProfile", Group: sveltos.ConfigGroup, Name: "team-quotas"})
				if err != nil {
					t.Fatalf("get_resource ClusterProfile: %v", err)
				}
				body = callText(t, res)
			} else {
				res, _, err := handleDiagnose(ctx, nil, diagnoseInput{Kind: "ClusterProfile", Group: sveltos.ConfigGroup, Name: "team-quotas"})
				if err != nil {
					t.Fatalf("diagnose ClusterProfile: %v", err)
				}
				body = callText(t, res)
			}
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s ClusterProfile leaked %q: %s", name, forbidden, body)
				}
			}
			if !strings.Contains(body, `\"detail\":\"full\"`) || !strings.Contains(body, diffA) || !strings.Contains(body, "[REDACTED]") {
				t.Errorf("%s ClusterProfile on plain profile missing expected redacted diff: %s", name, body)
			}
		}

		// MCP search (token + raw + CEL filter): plain profile diff is searchable while secrets stay redacted.
		for _, in := range []searchInput{
			{Query: "kind:ClusterReport " + diffA, Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, r.message.contains("` + diffA + `"))`, Include: "raw"},
		} {
			res, _, err := handleSearch(ctx, nil, in)
			if err != nil {
				t.Fatalf("search %+v: %v", in, err)
			}
			body := callText(t, res)
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("summary-only MCP search %+v leaked %q: %s", in, forbidden, body)
				}
			}
			if !strings.Contains(body, "team-quotas--sveltos--spoke-a") || !strings.Contains(body, diffA) {
				t.Errorf("summary-only MCP search %+v missed plain-profile ClusterReport hit: %s", in, body)
			}
		}
	})

	t.Run("summary-only caller gets withheld diffs and messages on Secret-source profile across MCP get, list, diagnose, and search", func(t *testing.T) {
		secUID := "cp-secret-src-uid"
		secCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "secret-src", "uid": secUID},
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
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
				},
			},
		}}
		const (
			secSrcDiffA = "secret-src-cm-alpha"
			secSrcDiffB = "secret-src-cm-beta"
			secSrcMsgA  = "webhook rejected plain-secret-hint-alpha"
		)
		makeSecRep := func(clusterName, cmDiff, msg string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterReport",
				"metadata": map[string]any{
					"name":      "secret-src--sveltos--" + clusterName,
					"namespace": "fleet",
					"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
					"ownerReferences": []any{map[string]any{
						"apiVersion": sveltos.ConfigGroup + "/v1beta1",
						"kind":       "ClusterProfile",
						"name":       "secret-src",
						"uid":        secUID,
					}},
				},
				"spec": map[string]any{"clusterName": clusterName, "clusterNamespace": "fleet"},
				"status": map[string]any{
					"resourceReports": []any{
						map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
							"message": "--- deployed\n+++ proposed\n-  token: " + secretVal + "\n"},
						map[string]any{"action": "Error", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "err-cm"},
							"message": msg},
						map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
							"message": "--- deployed\n+++ proposed\n-  cpu: " + cmDiff + "\n"},
					},
					"releaseReports": []any{
						map[string]any{"action": "Update Values", "chartName": "app", "releaseNamespace": "apps",
							"message": "--- old\n+++ new\n-  password: " + valuesSecret + "\n"},
					},
				},
			}}
		}
		orphanRep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"name":      "orphan--sveltos--spoke-a",
				"namespace": "fleet",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
			},
			"spec": map[string]any{"clusterName": "spoke-a", "clusterNamespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
						"message": "--- deployed\n+++ proposed\n-  cpu: orphan-diff-hidden\n"},
				},
			},
		}}
		setupMCPSveltosClusterBudgetCluster(t, secCP, orphanRep,
			makeSecRep("spoke-a", secSrcDiffA, secSrcMsgA), makeSecRep("spoke-b", secSrcDiffB, "webhook rejected plain-secret-hint-beta"),
			makeSummary(secCP, "spoke-a"), makeSummary(secCP, "spoke-b"),
		)
		t.Cleanup(func() { getPermCache().Invalidate() })

		ctx := withRestrictedUser(t, "summary-secret-viewer", []string{"fleet"})
		perms := getPermCache().Get("summary-secret-viewer", nil)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"get", "list"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, true)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
			}
		}

		// get_resource on Secret-source ClusterReport
		getRepRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterReport", Group: sveltos.ConfigGroup, Namespace: "fleet", Name: "secret-src--sveltos--spoke-a", Context: "none"})
		if err != nil {
			t.Fatalf("get_resource secret-src ClusterReport: %v", err)
		}
		getRepBody := callText(t, getRepRes)
		for _, forbidden := range []string{secSrcDiffA, secSrcMsgA, "plain-secret-hint-alpha", secretVal, valuesSecret} {
			if strings.Contains(getRepBody, forbidden) {
				t.Errorf("get_resource secret-src ClusterReport leaked %q: %s", forbidden, getRepBody)
			}
		}
		if !strings.Contains(getRepBody, k8score.SveltosSecretSourceWithheld) || !strings.Contains(getRepBody, k8score.SveltosSecretDiffWithheld) {
			t.Errorf("get_resource secret-src ClusterReport missing withheld notices: %s", getRepBody)
		}

		// get_resource on unresolvable-owner ClusterReport fails closed to structure-only
		orphanRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterReport", Group: sveltos.ConfigGroup, Namespace: "fleet", Name: "orphan--sveltos--spoke-a", Context: "none"})
		if err != nil {
			t.Fatalf("get_resource orphan ClusterReport: %v", err)
		}
		orphanBody := callText(t, orphanRes)
		if strings.Contains(orphanBody, "orphan-diff-hidden") || strings.Contains(orphanBody, `\"message\"`) {
			t.Errorf("get_resource orphan ClusterReport leaked message: %s", orphanBody)
		}

		// diagnose + get_resource on Secret-source ClusterProfile
		for _, name := range []string{"get_resource", "diagnose"} {
			var body string
			if name == "get_resource" {
				res, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterProfile", Group: sveltos.ConfigGroup, Name: "secret-src"})
				if err != nil {
					t.Fatalf("get_resource secret-src ClusterProfile: %v", err)
				}
				body = callText(t, res)
			} else {
				res, _, err := handleDiagnose(ctx, nil, diagnoseInput{Kind: "ClusterProfile", Group: sveltos.ConfigGroup, Name: "secret-src"})
				if err != nil {
					t.Fatalf("diagnose secret-src ClusterProfile: %v", err)
				}
				body = callText(t, res)
			}
			for _, forbidden := range []string{secSrcDiffA, secSrcDiffB, secSrcMsgA, "plain-secret-hint-alpha", "plain-secret-hint-beta", secretVal, valuesSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s secret-src ClusterProfile leaked %q: %s", name, forbidden, body)
				}
			}
			if !strings.Contains(body, `\"withheldReason\":\"secret_source_profile\"`) {
				t.Errorf("%s secret-src ClusterProfile missing withheldReason=secret_source_profile: %s", name, body)
			}
		}

		// MCP search parity: withheld diff, withheld Sveltos message, and orphan diff must not match token or CEL queries.
		for _, in := range []searchInput{
			{Query: "kind:ClusterReport " + secSrcDiffA, Include: "raw"},
			{Query: "kind:ClusterReport plain-secret-hint-alpha", Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, has(r.message) && r.message.contains("` + secSrcDiffA + `"))`, Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, has(r.message) && r.message.contains("plain-secret-hint-alpha"))`, Include: "raw"},
			{Query: "kind:ClusterReport orphan-diff-hidden", Include: "raw"},
		} {
			res, _, err := handleSearch(ctx, nil, in)
			if err != nil {
				t.Fatalf("MCP search %+v: %v", in, err)
			}
			body := callText(t, res)
			for _, forbidden := range []string{secSrcDiffA, secSrcMsgA, "plain-secret-hint-alpha", "orphan-diff-hidden", "secret-src--sveltos--spoke-a", "orphan--sveltos--spoke-a"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("summary-only MCP search %+v matched withheld text %q: %s", in, forbidden, body)
				}
			}
		}

		// Restore original plain cluster for subsequent subtests.
		setupMCPSveltosClusterBudgetCluster(t, plainObjects...)
	})

	t.Run("exact clusterreports caller gets full secret-redacted plans and diffs", func(t *testing.T) {
		ctx := withRestrictedUser(t, "report-viewer", []string{"fleet"})
		perms := getPermCache().Get("report-viewer", nil)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"get", "list"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, true)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, true)
			}
		}

		getRepRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterReport", Group: sveltos.ConfigGroup, Namespace: "fleet", Name: "team-quotas--sveltos--spoke-a", Context: "none"})
		if err != nil {
			t.Fatalf("get_resource ClusterReport: %v", err)
		}
		getRepBody := callText(t, getRepRes)
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
			if strings.Contains(getRepBody, forbidden) {
				t.Errorf("get_resource ClusterReport leaked secret %q: %s", forbidden, getRepBody)
			}
		}
		if !strings.Contains(getRepBody, diffA) || !strings.Contains(getRepBody, k8score.SveltosSecretDiffWithheld) || !strings.Contains(getRepBody, "[REDACTED]") {
			t.Errorf("get_resource ClusterReport missing expected full redacted fields: %s", getRepBody)
		}

		diagRes, _, err := handleDiagnose(ctx, nil, diagnoseInput{Kind: "ClusterProfile", Group: sveltos.ConfigGroup, Name: "team-quotas"})
		if err != nil {
			t.Fatalf("diagnose ClusterProfile: %v", err)
		}
		diagBody := callText(t, diagRes)
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
			if strings.Contains(diagBody, forbidden) {
				t.Errorf("diagnose ClusterProfile leaked secret %q: %s", forbidden, diagBody)
			}
		}
		if !strings.Contains(diagBody, `\"detail\":\"full\"`) || !strings.Contains(diagBody, diffA) || !strings.Contains(diagBody, "[REDACTED]") {
			t.Errorf("diagnose ClusterProfile missing expected full redacted fields: %s", diagBody)
		}

		// MCP search (token + CEL): exact report reader gets redacted ClusterReport hits.
		for _, in := range []searchInput{
			{Query: "kind:ClusterReport " + diffA, Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, r.message.contains("` + diffA + `"))`, Include: "raw"},
		} {
			res, _, err := handleSearch(ctx, nil, in)
			if err != nil {
				t.Fatalf("exact MCP search %+v: %v", in, err)
			}
			body := callText(t, res)
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("exact MCP search %+v leaked secret %q: %s", in, forbidden, body)
				}
			}
			if !strings.Contains(body, "team-quotas--sveltos--spoke-a") || !strings.Contains(body, diffA) {
				t.Errorf("exact MCP search %+v missed ClusterReport hit: %s", in, body)
			}
		}
	})

	t.Run("reports-only caller without summary access searches ClusterReports with full projection", func(t *testing.T) {
		ctx := withRestrictedUser(t, "reports-only-viewer", []string{"fleet"})
		perms := getPermCache().Get("reports-only-viewer", nil)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"get", "list"} {
				perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
				perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, true)
			}
		}

		for _, in := range []searchInput{
			{Query: "kind:ClusterReport " + diffA, Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, r.message.contains("` + diffA + `"))`, Include: "raw"},
		} {
			res, _, err := handleSearch(ctx, nil, in)
			if err != nil {
				t.Fatalf("reports-only MCP search %+v: %v", in, err)
			}
			body := callText(t, res)
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
				if strings.Contains(body, forbidden) {
					t.Errorf("reports-only MCP search %+v leaked secret %q: %s", in, forbidden, body)
				}
			}
			if !strings.Contains(body, "team-quotas--sveltos--spoke-a") || !strings.Contains(body, diffA) {
				t.Errorf("reports-only MCP search %+v missed ClusterReport hit: %s", in, body)
			}
		}

		noGrantCtx := withRestrictedUser(t, "no-report-or-summary-viewer", []string{"fleet"})
		noGrantPerms := getPermCache().Get("no-report-or-summary-viewer", nil)
		for _, ns := range []string{"", "fleet"} {
			for _, verb := range []string{"get", "list"} {
				noGrantPerms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
				noGrantPerms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
			}
		}
		res, _, err := handleSearch(noGrantCtx, nil, searchInput{Query: "kind:ClusterReport " + diffA, Include: "raw"})
		if err != nil {
			t.Fatalf("denied MCP search: %v", err)
		}
		if body := callText(t, res); strings.Contains(body, "team-quotas--sveltos--spoke-a") || strings.Contains(body, diffA) {
			t.Errorf("caller without summary or report access got ClusterReport hit: %s", body)
		}
	})

	t.Run("local no-auth MCP search still searches ClusterReports with secret redaction", func(t *testing.T) {
		res, _, err := handleSearch(context.Background(), nil, searchInput{Query: "kind:ClusterReport " + diffA, Include: "raw"})
		if err != nil {
			t.Fatalf("local MCP search: %v", err)
		}
		body := callText(t, res)
		if !strings.Contains(body, "team-quotas--sveltos--spoke-a") || !strings.Contains(body, diffA) {
			t.Fatalf("local MCP search missed ClusterReport: %s", body)
		}
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("local MCP search leaked secret %q: %s", forbidden, body)
			}
		}
	})
}

func TestMCPSveltosContextEncodedSizeBudget(t *testing.T) {
	t.Run("profile context projects bounded sample and falls back to core on tight budget", func(t *testing.T) {
		groups := make([]sveltos.PlanGroup, 7)
		for i := range 7 {
			entries := make([]sveltos.PlanEntry, 25)
			for j := range 25 {
				entries[j] = sveltos.PlanEntry{
					Source: "resources",
					Action: "Update",
					Ref: sveltos.PlanEntryRef{
						Kind:      "ConfigMap",
						Namespace: "apps",
						Name:      fmt.Sprintf("cm-%d-%d", i, j),
					},
					Diff: "--- old\n+++ new\n" + strings.Repeat("d", 1024),
				}
			}
			groups[i] = sveltos.PlanGroup{
				Plan: sveltos.Plan{
					State:        sveltos.PlanStateReported,
					Detail:       sveltos.PlanDetailFull,
					PreviewState: sveltos.PlanPreviewChanges,
					Summary:      "25 updates",
					ActionCounts: &sveltos.PlanActionCounts{Update: 25},
					Entries:      sveltos.Page[sveltos.PlanEntry]{Items: entries, Total: 25},
				},
				Targets: sveltos.Page[sveltos.Ref]{Items: []sveltos.Ref{{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%d", i)}}, Total: 1},
			}
		}

		// With default 64 KiB budget, fixed-size projection bounds diffs/entries/groups under 64 KiB.
		ctxObj := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileSummary: sveltos.ProfileSummary{Kind: "ClusterProfile", Name: "big-dryrun", SyncMode: "DryRun"},
			PlanOverview:   sveltos.Page[sveltos.PlanGroup]{Items: groups, Total: len(groups)},
		})
		wire, err := json.Marshal(ctxObj)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("encoded profile context = %d bytes, exceeds budget %d", len(wire), mcpSveltosContextMaxBytes)
		}
		if !ctxObj.Partial || ctxObj.PlanOverview.Total != 7 || len(ctxObj.PlanOverview.Items) > mcpSveltosPlanGroupsLimit {
			t.Fatalf("expected bounded sample with partial=true and total=7, got partial=%v groups=%d total=%d",
				ctxObj.Partial, len(ctxObj.PlanOverview.Items), ctxObj.PlanOverview.Total)
		}

		// With a tight budget (700 bytes), fallback drops secondary arrays while keeping totals and selectedTarget.
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 700
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })
		tight := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileSummary: sveltos.ProfileSummary{Kind: "ClusterProfile", Name: "big-dryrun", SyncMode: "DryRun"},
			PlanOverview:   sveltos.Page[sveltos.PlanGroup]{Items: groups, Total: len(groups)},
			SelectedTarget: &sveltos.SelectedTarget{
				Ref:        sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-0"},
				Membership: sveltos.MembershipActive,
			},
		})
		wireTight, err := json.Marshal(tight)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireTight) > 700 {
			t.Fatalf("tight encoded profile context = %d bytes, exceeds 700", len(wireTight))
		}
		if !tight.Partial || tight.PlanOverview.Total != 7 || len(tight.PlanOverview.Items) != 0 || tight.SelectedTarget == nil {
			t.Fatalf("tight budget fallback = partial:%v groups:%d total:%d selectedTarget:%v",
				tight.Partial, len(tight.PlanOverview.Items), tight.PlanOverview.Total, tight.SelectedTarget)
		}
	})

	t.Run("cluster context falls back to bounded core on tight budget and preserves totals", func(t *testing.T) {
		groups := make([]sveltos.AppliedEvidence, 5)
		for i := range 5 {
			res := make([]sveltos.AppliedResource, 20)
			for j := range 20 {
				res[j] = sveltos.AppliedResource{
					Ref: sveltos.Ref{Group: "", Kind: "ConfigMap", Namespace: "apps", Name: fmt.Sprintf("cfg-%d-%d-%s", i, j, strings.Repeat("x", 30))},
				}
			}
			groups[i] = sveltos.AppliedEvidence{
				AppliedState: sveltos.AppliedStateRecorded, Profile: &sveltos.Ref{Kind: "ClusterProfile", Name: fmt.Sprintf("prof-%d", i)},
				Resources: sveltos.Page[sveltos.AppliedResource]{Items: res, Total: 20},
			}
		}
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1200
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })

		ctxObj := projectSveltosClusterContext(sveltos.ClusterDetail{
			Applied:      sveltos.Page[sveltos.AppliedEvidence]{Items: groups, Total: len(groups)},
			AppliedState: sveltos.AppliedStateRecorded,
		})
		wire, err := json.Marshal(ctxObj)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > 1200 {
			t.Fatalf("encoded cluster context = %d bytes, exceeds 1200", len(wire))
		}
		if !ctxObj.Partial || ctxObj.Applied.Total != 5 || len(ctxObj.Applied.Items) != 0 {
			t.Fatalf("cluster context cap = partial:%v total:%d groups:%d",
				ctxObj.Partial, ctxObj.Applied.Total, len(ctxObj.Applied.Items))
		}
	})

	t.Run("20 rows with 4 KiB reasons stay within 64 KiB on both profile and cluster paths", func(t *testing.T) {
		reason4K := strings.Repeat("failure detail ", 280) // > 4 KiB

		// Cluster path: 20 profile rows carrying 4 KiB reasons (> 80 KiB raw).
		clusterProfiles := make([]sveltos.ClusterProfileRow, 20)
		for i := range 20 {
			clusterProfiles[i] = sveltos.ClusterProfileRow{
				Profile:  sveltos.Ref{Kind: "ClusterProfile", Name: fmt.Sprintf("prof-%02d", i)},
				Delivery: &sveltos.TargetSummary{State: sveltos.StateFailed, Reason: reason4K},
			}
		}
		clusterCtx := projectSveltosClusterContext(sveltos.ClusterDetail{
			Profiles: sveltos.Page[sveltos.ClusterProfileRow]{Items: clusterProfiles, Total: 20},
		})
		wireCluster, err := json.Marshal(clusterCtx)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireCluster) > mcpSveltosContextMaxBytes {
			t.Fatalf("cluster context with 20x4KiB reasons = %d bytes, exceeds %d", len(wireCluster), mcpSveltosContextMaxBytes)
		}
		if clusterCtx.Profiles.Total != 20 || !clusterCtx.Partial || len(clusterCtx.Profiles.Items[0].Delivery.Reason) > mcpSveltosStringCap {
			t.Fatalf("cluster context unexpected metadata: total=%d partial=%v reasonLen=%d",
				clusterCtx.Profiles.Total, clusterCtx.Partial, len(clusterCtx.Profiles.Items[0].Delivery.Reason))
		}

		// Tight cluster budget drops profile rows and keeps ProfilesTotal.
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1500
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })
		clusterTight := projectSveltosClusterContext(sveltos.ClusterDetail{
			Profiles: sveltos.Page[sveltos.ClusterProfileRow]{Items: clusterProfiles, Total: 20},
		})
		wireTightCluster, err := json.Marshal(clusterTight)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireTightCluster) > 1500 {
			t.Fatalf("tight cluster context = %d bytes, exceeds 1500", len(wireTightCluster))
		}
		if clusterTight.Profiles.Total != 20 || !clusterTight.Partial || len(clusterTight.Profiles.Items) != 0 {
			t.Fatalf("tight cluster context = kept:%d total:%d partial:%v",
				len(clusterTight.Profiles.Items), clusterTight.Profiles.Total, clusterTight.Partial)
		}
		mcpSveltosContextMaxBytes = prev

		// Profile path: 20 target rows with 4 KiB reasons + large cleanup rows + halted-wave references.
		targets := make([]sveltos.TargetDetail, 20)
		for i := range 20 {
			targets[i] = sveltos.TargetDetail{
				TargetSummary: sveltos.TargetSummary{
					Ref:    sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%02d", i)},
					State:  sveltos.StateFailed,
					Reason: reason4K,
				},
			}
		}
		cleanups := make([]sveltos.TargetSummary, 300)
		for i := range 300 {
			cleanups[i] = sveltos.TargetSummary{
				Ref:    sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("old-%03d", i)},
				State:  sveltos.StateCleanup,
				Reason: reason4K,
			}
		}
		halted := make([]sveltos.Ref, 800)
		for i := range 800 {
			halted[i] = sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("halted-%03d", i)}
		}
		profCtx := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileSummary: sveltos.ProfileSummary{
				Kind: "ClusterProfile", Name: "noisy-prof",
				SyncMode: "Continuous",
				Delivery: sveltos.DeliveryRollup{
					Scope:           sveltos.DeliveryScopeAll,
					Bucket:          sveltos.DeliveryBucketFailed,
					State:           sveltos.StateFailed,
					Urgency:         sveltos.DeliveryUrgencyCritical,
					BadgeLabel:      "Failed",
					BadgeSeverity:   sveltos.BadgeSeverityError,
					Warnings:        []sveltos.DeliveryWarning{sveltos.WarningRolloutHalted},
					RolloutHaltedBy: halted,
					Counts:          sveltos.DeliveryRollupCounts{Total: 20, Failed: 20},
				},
			},
			Targets: sveltos.Page[sveltos.TargetDetail]{Items: targets, Total: 20},
			Cleanup: sveltos.Page[sveltos.TargetSummary]{Items: cleanups, Total: 300},
		})
		wireProf, err := json.Marshal(profCtx)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireProf) > mcpSveltosContextMaxBytes {
			t.Fatalf("profile context with 20x4KiB reasons + cleanup + halted = %d bytes, exceeds %d", len(wireProf), mcpSveltosContextMaxBytes)
		}
		if !profCtx.Partial || profCtx.Cleanup.Total != 300 || len(profCtx.Cleanup.Items) > mcpSveltosCleanupLimit || len(profCtx.Delivery.RolloutHaltedBy) > mcpSveltosTargetsLimit {
			t.Fatalf("expected bounded sample with partial=true, got partial=%v cleanupLen=%d cleanupTotal=%d haltedLen=%d",
				profCtx.Partial, len(profCtx.Cleanup.Items), profCtx.Cleanup.Total, len(profCtx.Delivery.RolloutHaltedBy))
		}
	})

	t.Run("cluster context carries true applied total when REST omitted tail groups", func(t *testing.T) {
		ctxObj := projectSveltosClusterContext(sveltos.ClusterDetail{
			Applied: sveltos.Page[sveltos.AppliedEvidence]{Items: []sveltos.AppliedEvidence{
				{AppliedState: sveltos.AppliedStateRecorded, Profile: &sveltos.Ref{Kind: "ClusterProfile", Name: "p1"}},
				{AppliedState: sveltos.AppliedStateRecorded, Profile: &sveltos.Ref{Kind: "ClusterProfile", Name: "p2"}},
				{AppliedState: sveltos.AppliedStateRecorded, Profile: &sveltos.Ref{Kind: "ClusterProfile", Name: "p3"}},
			}, Total: 10},
			AppliedState: sveltos.AppliedStateRecorded,
		})
		if ctxObj.Applied.Total != 10 || !ctxObj.Partial {
			t.Fatalf("expected true AppliedGroupsTotal=10 and Partial=true, got total=%d partial=%v",
				ctxObj.Applied.Total, ctxObj.Partial)
		}
	})
}

func TestMCPSveltosTargetingAutoExplainAndDisagreements(t *testing.T) {
	// Zero-target profile with 12 readable registrations: diagnose should
	// auto-explain up to 10 registrations and stay within the 64 KiB budget.
	cpZero := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "prod-only", "uid": "uid-prod-only"},
		"spec": map[string]any{
			"syncMode":        "Continuous",
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
		},
	}}
	// Disagreement profile: selector matches spoke-00 (env=demo), but status has no matchingClusters.
	cpDisagree := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "stale-unrecorded", "uid": "uid-stale-unrecorded"},
		"spec": map[string]any{
			"syncMode":        "Continuous",
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}},
		},
	}}
	// Recorded-match disagreement: status records spoke-00, but selector now requires env=prod.
	cpStaleMatch := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "stale-recorded", "uid": "uid-stale-recorded"},
		"spec": map[string]any{
			"syncMode":        "Continuous",
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-00"},
			},
		},
	}}

	objs := []runtime.Object{cpZero, cpDisagree, cpStaleMatch}
	for i := range 12 {
		sc := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata": map[string]any{
				"name":      fmt.Sprintf("spoke-%02d", i),
				"namespace": "fleet",
				"uid":       fmt.Sprintf("uid-spoke-%02d", i),
				"labels":    map[string]any{"env": "demo"},
			},
			"status": map[string]any{
				"ready":            true,
				"connectionStatus": "Healthy",
			},
		}}
		objs = append(objs, sc)
	}
	setupMCPSveltosClusterBudgetCluster(t, objs...)

	t.Run("diagnose on zero-target profile auto-explains up to 10 readable registrations within budget", func(t *testing.T) {
		res, _, err := handleSveltosDiagnose(
			context.Background(),
			diagnoseInput{Kind: "ClusterProfile", Name: "prod-only"},
			"ClusterProfile", sveltos.ConfigGroup, "clusterprofiles", true,
		)
		if err != nil {
			t.Fatalf("handleSveltosDiagnose profile: %v", err)
		}
		if res == nil || len(res.Content) == 0 {
			t.Fatalf("empty diagnose result: %#v", res)
		}
		tc, ok := res.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("expected TextContent, got %T", res.Content[0])
		}
		var resp diagnoseResponse
		if err := json.Unmarshal([]byte(tc.Text), &resp); err != nil {
			t.Fatalf("unmarshal diagnose response: %v", err)
		}
		if resp.Sveltos == nil || resp.Sveltos.Profile == nil {
			t.Fatalf("missing sveltos profile context: %s", tc.Text)
		}
		prof := resp.Sveltos.Profile
		if prof.Delivery.Counts.Total != 0 {
			t.Fatalf("Delivery.Counts.Total = %d, want 0", prof.Delivery.Counts.Total)
		}
		if len(prof.Targeting.Items) != sveltos.MaxExplainTargets {
			t.Fatalf("len(Targeting) = %d, want %d", len(prof.Targeting.Items), sveltos.MaxExplainTargets)
		}
		if prof.Targeting.Items[0].Ref.Name != "spoke-00" || prof.Targeting.Items[0].Verdict != sveltos.VerdictNoMatch ||
			!strings.Contains(prof.Targeting.Items[0].Reason, "cluster has env=demo") {
			t.Fatalf("Targeting[0] = %+v", prof.Targeting.Items[0])
		}
		wire, err := json.Marshal(prof)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("profile context = %d bytes, exceeds %d", len(wire), mcpSveltosContextMaxBytes)
		}
	})

	t.Run("diagnose on cluster lists both recorded and unrecorded targeting disagreements within budget", func(t *testing.T) {
		res, _, err := handleSveltosDiagnose(
			context.Background(),
			diagnoseInput{Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-00"},
			"SveltosCluster", sveltos.ClusterGroup, "sveltosclusters", false,
		)
		if err != nil {
			t.Fatalf("handleSveltosDiagnose cluster: %v", err)
		}
		if res == nil || len(res.Content) == 0 {
			t.Fatalf("empty diagnose cluster result: %#v", res)
		}
		tc, ok := res.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("expected TextContent, got %T", res.Content[0])
		}
		var resp diagnoseResponse
		if err := json.Unmarshal([]byte(tc.Text), &resp); err != nil {
			t.Fatalf("unmarshal diagnose cluster response: %v", err)
		}
		if resp.Sveltos == nil || resp.Sveltos.Cluster == nil {
			t.Fatalf("missing sveltos cluster context: %s", tc.Text)
		}
		cl := resp.Sveltos.Cluster
		if cl.TargetingDisagreements.Total != 2 || len(cl.TargetingDisagreements.Items) != 2 {
			t.Fatalf("TargetingDisagreements = %+v (total=%d), want 2", cl.TargetingDisagreements.Items, cl.TargetingDisagreements.Total)
		}
		names := []string{cl.TargetingDisagreements.Items[0].Profile.Name, cl.TargetingDisagreements.Items[1].Profile.Name}
		if !strings.Contains(strings.Join(names, ","), "stale-recorded") || !strings.Contains(strings.Join(names, ","), "stale-unrecorded") {
			t.Fatalf("unexpected disagreement profile names: %v", names)
		}
		wire, err := json.Marshal(cl)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("cluster context = %d bytes, exceeds %d", len(wire), mcpSveltosContextMaxBytes)
		}
	})

	t.Run("tight profile budget trims targeting explanations cleanly", func(t *testing.T) {
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1000
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })

		bigTargeting := make([]sveltos.TargetExplanation, 10)
		for i := range 10 {
			bigTargeting[i] = sveltos.TargetExplanation{
				Ref:      sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%02d", i)},
				Verdict:  sveltos.VerdictNoMatch,
				Recorded: sveltos.RecordedNoMatch,
				Reason:   strings.Repeat("selector mismatch detail ", 20),
				Checks: sveltos.Page[sveltos.TargetingCheck]{Items: []sveltos.TargetingCheck{
					{Result: sveltos.VerdictNoMatch, Kind: "selector", Text: strings.Repeat("clause detail ", 20)},
				}, Total: 1},
			}
		}
		out := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileSummary: sveltos.ProfileSummary{Kind: "ClusterProfile", Name: "prod-only", SyncMode: "Continuous"},
			Targeting:      &sveltos.Page[sveltos.TargetExplanation]{Items: bigTargeting, Total: len(bigTargeting)},
		})
		wire, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > 1000 {
			t.Fatalf("tight profile context = %d bytes, exceeds 1000", len(wire))
		}
		if !out.Partial || out.Targeting.Total != 10 || len(out.Targeting.Items) != 0 {
			t.Fatalf("expected bounded-core fallback with partial=true and total=10, got partial=%v len=%d total=%d",
				out.Partial, len(out.Targeting.Items), out.Targeting.Total)
		}
		if strings.Contains(string(wire), `"checks":null`) {
			t.Fatalf("tight profile context serialized checks:null: %s", string(wire))
		}
	})

	t.Run("zero-target profile with thousands of selector clauses stays within 64 KiB in MCP", func(t *testing.T) {
		exprs := make([]any, 0, 3000)
		for i := range 3000 {
			exprs = append(exprs, map[string]any{
				"key":      fmt.Sprintf("label.example.io/clause-%04d", i),
				"operator": "In",
				"values":   []any{fmt.Sprintf("val-%04d", i)},
			})
		}
		hugeZero := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "huge-zero", "uid": "uid-huge-zero"},
			"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchExpressions": exprs}},
		}}
		hugeObjs := []runtime.Object{hugeZero}
		for i := range 10 {
			hugeObjs = append(hugeObjs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": fmt.Sprintf("spoke-%02d", i), "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}})
		}
		setupMCPSveltosClusterBudgetCluster(t, hugeObjs...)

		res, _, err := handleSveltosDiagnose(
			context.Background(),
			diagnoseInput{Kind: "ClusterProfile", Name: "huge-zero"},
			"ClusterProfile", sveltos.ConfigGroup, "clusterprofiles", true,
		)
		if err != nil {
			t.Fatalf("handleSveltosDiagnose huge-zero: %v", err)
		}
		tc := res.Content[0].(*mcp.TextContent)
		var resp diagnoseResponse
		if err := json.Unmarshal([]byte(tc.Text), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Sveltos == nil || resp.Sveltos.Profile == nil {
			t.Fatalf("missing sveltos profile context: %s", tc.Text)
		}
		wire, err := json.Marshal(resp.Sveltos.Profile)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("huge-zero MCP profile context = %d bytes, exceeds %d", len(wire), mcpSveltosContextMaxBytes)
		}
		if resp.Sveltos.Profile.Targeting.Total != sveltos.MaxExplainTargets || !resp.Sveltos.Profile.Partial {
			t.Fatalf("huge-zero targetingTotal=%d partial=%v, want %d/true",
				resp.Sveltos.Profile.Targeting.Total, resp.Sveltos.Profile.Partial, sveltos.MaxExplainTargets)
		}
		if strings.Contains(string(wire), `"checks":null`) {
			t.Fatalf("huge-zero serialized checks:null")
		}
	})

	t.Run("201 unrecorded matching profiles report exact total 201 and bounded sample in MCP", func(t *testing.T) {
		spoke := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-201", "namespace": "fleet", "uid": "uid-spoke-201", "labels": map[string]any{"env": "demo"}},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		manyObjs := make([]runtime.Object, 0, 202)
		manyObjs = append(manyObjs, spoke)
		for i := range 201 {
			manyObjs = append(manyObjs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("unrec-%03d", i), "uid": fmt.Sprintf("uid-unrec-%03d", i)},
				"spec":       map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}},
			}})
		}
		setupMCPSveltosClusterBudgetCluster(t, manyObjs...)

		res, _, err := handleSveltosDiagnose(
			context.Background(),
			diagnoseInput{Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-201"},
			"SveltosCluster", sveltos.ClusterGroup, "sveltosclusters", false,
		)
		if err != nil {
			t.Fatalf("handleSveltosDiagnose 201 disagreements: %v", err)
		}
		tc := res.Content[0].(*mcp.TextContent)
		var resp diagnoseResponse
		if err := json.Unmarshal([]byte(tc.Text), &resp); err != nil {
			t.Fatal(err)
		}
		cl := resp.Sveltos.Cluster
		if cl == nil {
			t.Fatalf("missing cluster context: %s", tc.Text)
		}
		if cl.TargetingDisagreements.Total != 201 || len(cl.TargetingDisagreements.Items) != mcpSveltosDisagreementsLimit || !cl.Partial {
			t.Fatalf("201 disagreements = total:%d len:%d partial:%v, want 201/%d/true",
				cl.TargetingDisagreements.Total, len(cl.TargetingDisagreements.Items), cl.Partial, mcpSveltosDisagreementsLimit)
		}
	})

	t.Run("recorded disagreement dropped by cluster detail packer survives in MCP context", func(t *testing.T) {
		spoke := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		allRead := sveltos.ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
		cps := make([]*unstructured.Unstructured, 0, 31)
		for i := range 30 {
			cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("aaa-filler-%02d-padding", i), "uid": fmt.Sprintf("uid-f-%02d", i)},
				"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					},
				},
			}})
		}
		cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "zzz-dropped-recorded", "uid": "uid-zzz"},
			"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}})
		detail, err := sveltos.BuildClusterDetail(sveltos.ClusterDetailInput{
			Context:                      "mgmt",
			Target:                       sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:                 spoke,
			ClusterProfiles:              cps,
			ClusterProfilesRead:          allRead,
			ProfilesRead:                 allRead,
			SummariesRead:                allRead,
			IncludeTargetingExplanations: true,
			ByteBudget:                   sveltos.MinByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		if !detail.Profiles.Truncated() {
			t.Fatalf("expected ProfilesTruncated=true")
		}
		ctxOut := projectSveltosClusterContext(detail)
		if ctxOut.TargetingDisagreements.Total != 1 || len(ctxOut.TargetingDisagreements.Items) != 1 || ctxOut.TargetingDisagreements.Items[0].Profile.Name != "zzz-dropped-recorded" {
			t.Fatalf("projected disagreements = %+v (total=%d), want zzz-dropped-recorded", ctxOut.TargetingDisagreements.Items, ctxOut.TargetingDisagreements.Total)
		}
	})

	t.Run("applied evidence survives an 80 KiB targeting disagreement under fixed-size check capping", func(t *testing.T) {
		checks := make([]sveltos.TargetingCheck, 0, 1000)
		for i := range 1000 {
			checks = append(checks, sveltos.TargetingCheck{
				Result: sveltos.VerdictNoMatch,
				Kind:   "selector",
				Key:    fmt.Sprintf("label.example.io/key-%04d", i),
				Text:   fmt.Sprintf("Selector label.example.io/key-%04d In [expected-value-%04d] did not match cluster", i, i),
			})
		}
		detail := sveltos.ClusterDetail{
			Context: "mgmt",
			Registration: sveltos.RegistrationRow{
				Ref: sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			},
			AppliedState: sveltos.AppliedStateRecorded,
			Applied: sveltos.Page[sveltos.AppliedEvidence]{Items: []sveltos.AppliedEvidence{
				{
					AppliedState: sveltos.AppliedStateRecorded, Profile: &sveltos.Ref{Kind: "ClusterProfile", Name: "platform-base"},
					Resources: sveltos.Page[sveltos.AppliedResource]{Items: []sveltos.AppliedResource{
						{Ref: sveltos.Ref{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "web"}},
					}, Total: 1},
					Charts: sveltos.Page[sveltos.AppliedChart]{Items: []sveltos.AppliedChart{
						{StorageNamespace: "ingress", ReleaseName: "nginx", ChartVersion: "4.10.0"},
					}, Total: 1},
				},
			}, Total: 1},
			TargetingDisagreements: sveltos.Page[sveltos.ClusterProfileRow]{Items: []sveltos.ClusterProfileRow{
				{
					Profile: sveltos.Ref{Kind: "ClusterProfile", Name: "huge-disagreement"},
					Explanation: &sveltos.TargetExplanation{
						Ref:          sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
						Verdict:      sveltos.VerdictNoMatch,
						Recorded:     sveltos.RecordedMatch,
						Disagreement: true,
						Reason:       "Selector does not match cluster",
						Checks:       sveltos.Page[sveltos.TargetingCheck]{Items: checks, Total: len(checks)},
					},
				},
			}, Total: 1},
		}
		if raw := encodedJSONSize(detail.TargetingDisagreements.Items); raw < 80*1024 {
			t.Fatalf("test fixture disagreement = %d bytes, want >= 80 KiB", raw)
		}

		ctxOut := projectSveltosClusterContext(detail)
		wire, err := json.Marshal(ctxOut)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("cluster context = %d bytes, exceeds %d", len(wire), mcpSveltosContextMaxBytes)
		}
		if len(ctxOut.Applied.Items) != 1 || len(ctxOut.Applied.Items[0].Resources.Items) != 1 || len(ctxOut.Applied.Items[0].Charts.Items) != 1 {
			t.Fatalf("applied group was evicted/stripped by targeting disagreement: %+v", ctxOut.Applied)
		}
		if !ctxOut.Partial || ctxOut.TargetingDisagreements.Total != 1 {
			t.Fatalf("targeting disagreements metadata = total:%d partial:%v, want 1/true", ctxOut.TargetingDisagreements.Total, ctxOut.Partial)
		}
		if len(ctxOut.TargetingDisagreements.Items) != 1 || len(ctxOut.TargetingDisagreements.Items[0].Explanation.Checks.Items) > mcpSveltosChecksLimit ||
			ctxOut.TargetingDisagreements.Items[0].Explanation.Checks.Total != len(checks) || !ctxOut.TargetingDisagreements.Items[0].Explanation.Checks.Truncated() {
			t.Fatalf("expected disagreement checks capped with count preserved, got %+v", ctxOut.TargetingDisagreements.Items)
		}
	})
}

func TestSveltosMCPPerTargetStopMatchingBehavior(t *testing.T) {
	profileDetail := sveltos.ProfileDetail{
		ProfileSummary: sveltos.ProfileSummary{
			Kind: "ClusterProfile", Name: "one-time-app",
			SyncMode: "OneTime",
		},
		SpecSummary: sveltos.SpecSummary{
			StopMatchingBehavior: "LeavePolicies",
		},
		Targets: sveltos.Page[sveltos.TargetDetail]{
			Items: []sveltos.TargetDetail{
				{
					TargetSummary: sveltos.TargetSummary{
						Ref:                  sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
						State:                sveltos.StateCleanup,
						Cleaning:             true,
						StopMatchingBehavior: "WithdrawPolicies",
					},
					TargetDiagnostics: sveltos.TargetDiagnostics{Features: []sveltos.FeatureDetail{}},
				},
			},
			Total: 1,
		},
		Cleanup: sveltos.Page[sveltos.TargetSummary]{Items: []sveltos.TargetSummary{
			{
				Ref:                  sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"},
				SummaryRef:           &sveltos.Ref{Namespace: "fleet", Name: "one-time-app-sveltos-spoke-b"},
				Unmatched:            true,
				State:                sveltos.StateCleanup,
				Cleaning:             true,
				StopMatchingBehavior: "WithdrawPolicies",
			},
			{
				Ref:        sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-c"},
				SummaryRef: &sveltos.Ref{Namespace: "fleet", Name: "one-time-app-sveltos-spoke-c"},
				Unmatched:  true,
				State:      sveltos.StateCleanup,
				Cleaning:   true,
			},
		}, Total: 2},
	}

	profCtx := projectSveltosProfileContext(profileDetail)
	if profCtx.SpecSummary.StopMatchingBehavior != "LeavePolicies" {
		t.Fatalf("profile context StopMatchingBehavior = %q, want LeavePolicies", profCtx.SpecSummary.StopMatchingBehavior)
	}
	if len(profCtx.Targets.Items) != 1 || profCtx.Targets.Items[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("profile context Targets = %+v, want per-target WithdrawPolicies", profCtx.Targets.Items)
	}
	if len(profCtx.Cleanup.Items) != 2 || profCtx.Cleanup.Items[0].StopMatchingBehavior != "WithdrawPolicies" || profCtx.Cleanup.Items[1].StopMatchingBehavior != "" {
		t.Fatalf("profile context Cleanup = %+v, want [WithdrawPolicies, empty]", profCtx.Cleanup.Items)
	}
	rawAbsent, err := json.Marshal(profCtx.Cleanup.Items[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAbsent), `"stopMatchingBehavior"`) {
		t.Fatalf("cleanup record without observed policy must omit stopMatchingBehavior, got %s", string(rawAbsent))
	}

	clusterCtx := projectSveltosClusterContext(sveltos.ClusterDetail{
		Registration: sveltos.RegistrationRow{
			Ref: sveltos.Ref{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		},
		Profiles: sveltos.Page[sveltos.ClusterProfileRow]{Items: []sveltos.ClusterProfileRow{
			{
				Profile: sveltos.Ref{Kind: "ClusterProfile", Name: "one-time-app"},
				Delivery: &sveltos.TargetSummary{
					State:    sveltos.StateCleanup,
					Cleaning: true,
				},
				StopMatchingBehavior: "WithdrawPolicies",
			},
		}, Total: 1},
	})
	if len(clusterCtx.Profiles.Items) != 1 || clusterCtx.Profiles.Items[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("cluster context Profiles = %+v, want per-target WithdrawPolicies", clusterCtx.Profiles.Items)
	}
}

func TestSveltosDiagnoseDoesNotInterceptCAPIClusterWithoutSveltos(t *testing.T) {
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
	)); err != nil {
		t.Fatalf("init typed cache: %v", err)
	}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta1", Resource: "clusters"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		capiGVR: "ClusterList",
	})
	verbs := []string{"get", "list", "watch"}
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: sveltos.CAPIGroup, Version: "v1beta1", Kind: "Cluster", Name: "clusters", Namespaced: true, Verbs: verbs},
	}); err != nil {
		t.Fatalf("init dynamic cache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	conn := k8s.Current()
	if _, _, _, _, ok := sveltosDiagnoseTarget(conn, "Cluster", sveltos.CAPIGroup); ok {
		t.Fatalf("sveltosDiagnoseTarget intercepted CAPI Cluster when Sveltos is not installed")
	}
	if _, _, _, _, ok := sveltosDiagnoseTarget(conn, "Cluster", ""); ok {
		t.Fatalf("sveltosDiagnoseTarget intercepted unqualified CAPI Cluster when Sveltos is not installed")
	}
	// handleDiagnose falls through to the normal unsupported-kind path instead of returning an empty Sveltos shell.
	if _, _, err := handleDiagnose(context.Background(), nil, diagnoseInput{
		diagnoseCommonInput: diagnoseCommonInput{Kind: "Cluster", Group: sveltos.CAPIGroup, Namespace: "fleet", Name: "prod"},
	}); err == nil || !strings.Contains(err.Error(), "invalid kind") {
		t.Fatalf("handleDiagnose(CAPI Cluster without Sveltos) err = %v, want fallthrough invalid kind error", err)
	}

	// Once Sveltos is installed, CAPI Cluster resolves to the Sveltos cluster diagnose path.
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	dynWithSveltos := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		capiGVR: "ClusterList",
		cpGVR:   "ClusterProfileList",
	})
	if err := k8s.InitTestDynamicResourceCache(dynWithSveltos, []k8s.APIResource{
		{Group: sveltos.CAPIGroup, Version: "v1beta1", Kind: "Cluster", Name: "clusters", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
	}); err != nil {
		t.Fatalf("init dynamic cache with Sveltos: %v", err)
	}
	kind, group, res, clusterScoped, ok := sveltosDiagnoseTarget(k8s.Current(), "Cluster", sveltos.CAPIGroup)
	if !ok || kind != "Cluster" || group != sveltos.CAPIGroup || res != "clusters" || clusterScoped {
		t.Fatalf("sveltosDiagnoseTarget with Sveltos installed = (%q, %q, %q, %v, %v)", kind, group, res, clusterScoped, ok)
	}
}

func TestSveltosProfileListIssueSync(t *testing.T) {
	if got := sveltosProfileListIssue(sveltos.ProfileSummary{Delivery: sveltos.DeliveryRollup{Counts: sveltos.DeliveryRollupCounts{Failed: 3}}}); got != "3 target(s) failed delivery" {
		t.Fatalf("failed targets issue = %q", got)
	}
	if got := sveltosProfileListIssue(sveltos.ProfileSummary{
		Delivery: sveltos.DeliveryRollup{
			Warnings:        []sveltos.DeliveryWarning{sveltos.WarningRolloutHalted},
			RolloutHaltedBy: []sveltos.Ref{{Namespace: "fleet", Name: "spoke-1"}},
			Counts:          sveltos.DeliveryRollupCounts{Failed: 1},
		},
	}); got != "rollout halted" {
		t.Fatalf("halted rollout issue = %q", got)
	}
	if got := sveltosProfileListIssue(sveltos.ProfileSummary{Delivery: sveltos.DeliveryRollup{Counts: sveltos.DeliveryRollupCounts{Delivered: 3}}}); got != "" {
		t.Fatalf("healthy profile issue = %q, want empty", got)
	}
}

func TestMCPSveltosUnifiedClusterReportPolicy_ExactOnlyCaller(t *testing.T) {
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
			},
		},
	}}
	setupMCPSveltosClusterBudgetCluster(t, cp, rep)
	t.Cleanup(func() { getPermCache().Invalidate() })

	callText := func(t *testing.T, res any) string {
		t.Helper()
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Caller can see namespace fleet (Radar namespace-visibility prerequisite) and holds
	// exact clusterreports access without clustersummaries access (Tier 1).
	ctx := withRestrictedUser(t, "mcp-reports-only", []string{"fleet"})
	perms := getPermCache().Get("mcp-reports-only", nil)
	perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	for _, ns := range []string{"", "fleet"} {
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
			perms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, ns == "fleet")
		}
	}

	getRes, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind:      "ClusterReport",
		Group:     sveltos.ConfigGroup,
		Namespace: "fleet",
		Name:      "guardrails-next--sveltos--prod-eks",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("MCP get_resource clusterreport: %v", err)
	}
	getBody := callText(t, getRes)
	if !strings.Contains(getBody, "owned by baseline-guardrails") || strings.Contains(getBody, "raw-secret-token") {
		t.Fatalf("MCP get_resource clusterreport = %s", getBody)
	}

	listRes, _, err := handleListResources(ctx, nil, listResourcesInput{
		Kind:      "clusterreports",
		Group:     sveltos.ConfigGroup,
		Namespace: "fleet",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("MCP list_resources clusterreports: %v", err)
	}
	listBody := callText(t, listRes)
	if !strings.Contains(listBody, "guardrails-next--sveltos--prod-eks") ||
		strings.Contains(listBody, "raw-secret-token") {
		t.Fatalf("MCP list_resources clusterreports = %s", listBody)
	}

	searchRes, _, err := handleSearch(ctx, nil, searchInput{
		Query:   "kind:ClusterReport guardrails-next",
		Include: "raw",
		Context: "none",
	})
	if err != nil {
		t.Fatalf("MCP search clusterreports: %v", err)
	}
	searchBody := callText(t, searchRes)
	if !strings.Contains(searchBody, "guardrails-next--sveltos--prod-eks") ||
		!strings.Contains(searchBody, "owned by baseline-guardrails") ||
		strings.Contains(searchBody, "raw-secret-token") {
		t.Fatalf("MCP search clusterreports = %s", searchBody)
	}

	// Caller who can see fleet but holds neither clusterreports nor clustersummaries is denied (Tier 4).
	deniedCtx := withRestrictedUser(t, "mcp-reports-denied", []string{"fleet"})
	deniedPerms := getPermCache().Get("mcp-reports-denied", nil)
	for _, ns := range []string{"", "fleet"} {
		for _, verb := range []string{"get", "list"} {
			deniedPerms.SetCanI(verb, sveltos.ConfigGroup, "clustersummaries", ns, false)
			deniedPerms.SetCanI(verb, sveltos.ConfigGroup, "clusterreports", ns, false)
		}
	}
	deniedGet, _, err := handleGetResource(deniedCtx, nil, getResourceInput{
		Kind:      "ClusterReport",
		Group:     sveltos.ConfigGroup,
		Namespace: "fleet",
		Name:      "guardrails-next--sveltos--prod-eks",
		Context:   "none",
	})
	if err == nil && (deniedGet == nil || !deniedGet.IsError) {
		t.Fatalf("denied caller MCP get_resource succeeded unexpectedly: %s", callText(t, deniedGet))
	}
	deniedSearch, _, err := handleSearch(deniedCtx, nil, searchInput{
		Query:   "kind:ClusterReport guardrails-next",
		Include: "raw",
		Context: "none",
	})
	if err != nil {
		t.Fatalf("denied caller MCP search error: %v", err)
	}
	if strings.Contains(callText(t, deniedSearch), "guardrails-next--sveltos--prod-eks") {
		t.Fatalf("denied caller MCP search leaked report: %s", callText(t, deniedSearch))
	}
}

func TestMCPSveltosProfileList_HidesHiddenNamespaceFailedTargetCount(t *testing.T) {
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
	)); err != nil {
		t.Fatalf("init typed cache: %v", err)
	}
	t.Cleanup(func() { getPermCache().Invalidate() })
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "fleet-app", "uid": "uid-fleet-app"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-a", "name": "spoke-a", "uid": "uid-a"},
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-b", "name": "spoke-b", "uid": "uid-b"},
			},
			"failedClusters": []any{
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "team-b", "name": "spoke-b", "uid": "uid-b"},
					"failureMessage": "secret failure in team-b",
				},
			},
		},
	}}
	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "team-a", "name": "fleet-app-sveltos-spoke-a", "uid": "sum-a",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "fleet-app", "uid": "uid-fleet-app",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "team-a", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}},
		},
	}}
	scA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"namespace": "team-a", "name": "spoke-a", "uid": "uid-a"},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		sumGVR: "ClusterSummaryList",
		scGVR:  "SveltosClusterList",
	}, cp, sumA, scA)
	verbs := []string{"get", "list", "watch"}
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, IsCRD: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true, IsCRD: true, Verbs: verbs},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR, scGVR} {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching %s: %v", gvr.Resource, err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s did not sync", gvr.Resource)
		}
	}

	ctx := withRestrictedUser(t, "team-a-viewer", []string{"team-a"})
	perms := getPermCache().Get("team-a-viewer", nil)
	perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "team-a", true)
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "team-a", true)

	for _, contextMode := range []string{"", "none"} {
		res, _, err := handleListResources(ctx, nil, listResourcesInput{
			Kind:    "ClusterProfile",
			Group:   sveltos.ConfigGroup,
			Context: contextMode,
		})
		if err != nil {
			t.Fatalf("list_resources(context=%q): %v", contextMode, err)
		}
		if res == nil || len(res.Content) == 0 {
			t.Fatalf("list_resources(context=%q) returned empty content", contextMode)
		}
		tc, ok := res.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("list_resources(context=%q) content[0] = %T, want *mcp.TextContent", contextMode, res.Content[0])
		}
		var out struct {
			Items []aicontext.ResourceSummary `json:"items"`
		}
		if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
			t.Fatalf("decode list_resources(context=%q): %v (%s)", contextMode, err, tc.Text)
		}
		if len(out.Items) != 1 {
			t.Fatalf("context=%q items = %+v, want 1", contextMode, out.Items)
		}
		item := out.Items[0]
		if item.Issue != "" {
			t.Fatalf("context=%q leaked hidden failure in Issue: %q", contextMode, item.Issue)
		}
		if contextMode == "none" && strings.Contains(item.Status, "matching") {
			t.Fatalf("context=none leaked raw matching cluster count in Status: %q", item.Status)
		}
		if contextMode == "" && (item.Sveltos == nil || item.Sveltos.Delivery.Counts.Failed != 0 || item.Sveltos.Delivery.Counts.Delivered != 1) {
			t.Fatalf("enriched item Sveltos = %+v, want 1 delivered, 0 failed", item.Sveltos)
		}
	}
}
