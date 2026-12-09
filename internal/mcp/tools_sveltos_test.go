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

func TestEnrichSveltosClusterListCountAndByteBudgets(t *testing.T) {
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

	t.Run("count cap prioritizes disconnected cluster and reports truncation note", func(t *testing.T) {
		prevCount := mcpSveltosClusterEnrichMaxCount
		prevBytes := mcpSveltosClusterEnrichMaxBytes
		mcpSveltosClusterEnrichMaxCount = 2
		mcpSveltosClusterEnrichMaxBytes = 1 << 20
		t.Cleanup(func() {
			mcpSveltosClusterEnrichMaxCount = prevCount
			mcpSveltosClusterEnrichMaxBytes = prevBytes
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
	})

	t.Run("byte cap bounds total serialized sveltosCluster payload and reports truncation note", func(t *testing.T) {
		prevCount := mcpSveltosClusterEnrichMaxCount
		prevBytes := mcpSveltosClusterEnrichMaxBytes
		mcpSveltosClusterEnrichMaxCount = 100
		mcpSveltosClusterEnrichMaxBytes = 1200
		t.Cleanup(func() {
			mcpSveltosClusterEnrichMaxCount = prevCount
			mcpSveltosClusterEnrichMaxBytes = prevBytes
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
		var count, totalBytes int
		for _, item := range minified {
			s := item.(*aicontext.ResourceSummary)
			if s.SveltosCluster != nil {
				b, err := json.Marshal(s.SveltosCluster)
				if err != nil {
					t.Fatal(err)
				}
				count++
				totalBytes += len(b)
			}
		}
		if count == 0 || count >= len(raw) {
			t.Fatalf("byte-capped enriched count = %d of %d, want partial non-zero subset", count, len(raw))
		}
		if totalBytes > mcpSveltosClusterEnrichMaxBytes {
			t.Fatalf("total enriched bytes = %d, exceeds cap %d", totalBytes, mcpSveltosClusterEnrichMaxBytes)
		}
		if !strings.Contains(suffix, "enrichment budget reached") {
			t.Fatalf("summary suffix = %q, want truncation note", suffix)
		}
	})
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

	setupMCPSveltosClusterBudgetCluster(t, cp, makeRep("spoke-a", diffA), makeRep("spoke-b", diffB))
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
		setupMCPSveltosClusterBudgetCluster(t, secCP, makeSecRep("spoke-a", secSrcDiffA, secSrcMsgA), makeSecRep("spoke-b", secSrcDiffB, "webhook rejected plain-secret-hint-beta"), orphanRep)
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
		setupMCPSveltosClusterBudgetCluster(t, cp, makeRep("spoke-a", diffA), makeRep("spoke-b", diffB))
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
	t.Run("profile context trims diffs then entries then groups within encoded byte budget", func(t *testing.T) {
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
					Hash:         fmt.Sprintf("sha256:hash-%d", i),
					Summary:      "25 updates",
					ActionCounts: &sveltos.PlanActionCounts{Update: 25},
					Entries:      entries,
					EntriesTotal: 25,
				},
				Targets:      []sveltos.ClusterRef{{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%d", i)}},
				TargetsTotal: 1,
			}
		}

		// With default 64 KiB budget, 7x25x1KiB (~180 KiB) must be trimmed under 64 KiB.
		ctxObj := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileOverview: sveltos.ProfileOverview{Kind: "ClusterProfile", Name: "big-dryrun", SyncMode: "DryRun"},
			PlanOverview:    groups,
		})
		wire, err := json.Marshal(ctxObj)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > mcpSveltosContextMaxBytes {
			t.Fatalf("encoded profile context = %d bytes, exceeds budget %d", len(wire), mcpSveltosContextMaxBytes)
		}
		if !ctxObj.EvidenceTruncated || !strings.Contains(ctxObj.EvidenceOmitted, "diffs trimmed") {
			t.Fatalf("expected truncation + omitted notice, got trunc=%v omitted=%q", ctxObj.EvidenceTruncated, ctxObj.EvidenceOmitted)
		}

		// With a very tight budget (700 bytes), entries and groups are also trimmed and reported.
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 700
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })
		tight := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileOverview: sveltos.ProfileOverview{Kind: "ClusterProfile", Name: "big-dryrun", SyncMode: "DryRun"},
			PlanOverview:    groups,
		})
		wireTight, err := json.Marshal(tight)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireTight) > 700 {
			t.Fatalf("tight encoded profile context = %d bytes, exceeds 700", len(wireTight))
		}
		if tight.PlanOverviewTotal != 7 || tight.PlanOverviewOmittedGroups == 0 || !strings.Contains(tight.EvidenceOmitted, "plan groups omitted") {
			t.Fatalf("tight budget omitted = %q groups=%d total=%d omittedGroups=%d",
				tight.EvidenceOmitted, len(tight.PlanOverview), tight.PlanOverviewTotal, tight.PlanOverviewOmittedGroups)
		}
	})

	t.Run("cluster context trims applied rows before groups and reports omitted", func(t *testing.T) {
		groups := make([]sveltos.AppliedGroup, 5)
		for i := range 5 {
			res := make([]sveltos.AppliedResource, 20)
			for j := range 20 {
				res[j] = sveltos.AppliedResource{
					Group: "", Kind: "ConfigMap", Namespace: "apps",
					Name: fmt.Sprintf("cfg-%d-%d-%s", i, j, strings.Repeat("x", 30)),
				}
			}
			groups[i] = sveltos.AppliedGroup{
				State:          sveltos.AppliedStateRecorded,
				Kind:           "ClusterProfile",
				Name:           fmt.Sprintf("prof-%d", i),
				Resources:      res,
				ResourcesTotal: 20,
			}
		}
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1200
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })

		ctxObj := projectSveltosClusterContext(sveltos.ClusterDetail{
			Applied:      groups,
			AppliedState: sveltos.AppliedStateRecorded,
		})
		wire, err := json.Marshal(ctxObj)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > 1200 {
			t.Fatalf("encoded cluster context = %d bytes, exceeds 1200", len(wire))
		}
		if !ctxObj.AppliedTruncated || ctxObj.AppliedGroupsTotal != 5 || !strings.Contains(ctxObj.EvidenceOmitted, "applied rows omitted") {
			t.Fatalf("cluster context cap = trunc:%v total:%d omittedGroups:%d omitted:%q",
				ctxObj.AppliedTruncated, ctxObj.AppliedGroupsTotal, ctxObj.AppliedOmittedGroups, ctxObj.EvidenceOmitted)
		}
	})

	t.Run("20 rows with 4 KiB reasons stay within 64 KiB on both profile and cluster paths", func(t *testing.T) {
		reason4K := strings.Repeat("failure detail ", 280) // > 4 KiB

		// Cluster path: 20 profile rows carrying 4 KiB reasons (> 80 KiB raw).
		clusterProfiles := make([]sveltos.ClusterProfileTargeting, 20)
		for i := range 20 {
			clusterProfiles[i] = sveltos.ClusterProfileTargeting{
				Kind:   "ClusterProfile",
				Name:   fmt.Sprintf("prof-%02d", i),
				State:  sveltos.StateFailed,
				Reason: reason4K,
			}
		}
		clusterCtx := projectSveltosClusterContext(sveltos.ClusterDetail{
			Profiles:      clusterProfiles,
			ProfilesTotal: 20,
		})
		wireCluster, err := json.Marshal(clusterCtx)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireCluster) > mcpSveltosContextMaxBytes {
			t.Fatalf("cluster context with 20x4KiB reasons = %d bytes, exceeds %d", len(wireCluster), mcpSveltosContextMaxBytes)
		}
		if clusterCtx.ProfilesTotal != 20 || !strings.Contains(clusterCtx.EvidenceOmitted, "reasons clipped") {
			t.Fatalf("cluster context unexpected metadata: total=%d omitted=%q", clusterCtx.ProfilesTotal, clusterCtx.EvidenceOmitted)
		}

		// Tight cluster budget where clipping alone is not enough drops tail profile rows and keeps ProfilesTotal.
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1500
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })
		clusterTight := projectSveltosClusterContext(sveltos.ClusterDetail{
			Profiles:      clusterProfiles,
			ProfilesTotal: 20,
		})
		wireTightCluster, err := json.Marshal(clusterTight)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireTightCluster) > 1500 {
			t.Fatalf("tight cluster context = %d bytes, exceeds 1500", len(wireTightCluster))
		}
		if clusterTight.ProfilesTotal != 20 || !clusterTight.ProfilesTruncated || len(clusterTight.Profiles) >= 20 || !strings.Contains(clusterTight.EvidenceOmitted, "profile rows omitted") {
			t.Fatalf("tight cluster context = kept:%d total:%d trunc:%v omitted:%q",
				len(clusterTight.Profiles), clusterTight.ProfilesTotal, clusterTight.ProfilesTruncated, clusterTight.EvidenceOmitted)
		}
		mcpSveltosContextMaxBytes = prev

		// Profile path: 20 target rows with 4 KiB reasons + large cleanup rows + halted-wave references.
		targets := make([]sveltos.TargetDetail, 20)
		for i := range 20 {
			targets[i] = sveltos.TargetDetail{
				TargetSummary: sveltos.TargetSummary{
					Ref:    sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%02d", i)},
					State:  sveltos.StateFailed,
					Reason: reason4K,
				},
			}
		}
		cleanups := make([]sveltos.CleanupRecord, 300)
		for i := range 300 {
			cleanups[i] = sveltos.CleanupRecord{
				Ref:    sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("old-%03d", i)},
				State:  sveltos.StateCleanup,
				Reason: reason4K,
			}
		}
		halted := make([]sveltos.ClusterRef, 800)
		for i := range 800 {
			halted[i] = sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("halted-%03d", i)}
		}
		profCtx := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileOverview: sveltos.ProfileOverview{
				Kind:     "ClusterProfile",
				Name:     "noisy-prof",
				SyncMode: "Continuous",
				Delivery: sveltos.DeliveryRollup{
					Scope:           sveltos.DeliveryScopeAll,
					Bucket:          sveltos.DeliveryBucketFailed,
					State:           sveltos.StateFailed,
					Urgency:         sveltos.DeliveryUrgencyCritical,
					BadgeLabel:      "Failed",
					BadgeSeverity:   sveltos.BadgeSeverityError,
					RolloutHalted:   true,
					RolloutHaltedBy: halted,
					Counts:          sveltos.DeliveryRollupCounts{Total: 20, Failed: 20},
				},
			},
			Targets:      sveltos.TargetPage{Items: targets, Total: 20, Limit: 20},
			Cleanup:      cleanups,
			CleanupTotal: 300,
		})
		wireProf, err := json.Marshal(profCtx)
		if err != nil {
			t.Fatal(err)
		}
		if len(wireProf) > mcpSveltosContextMaxBytes {
			t.Fatalf("profile context with 20x4KiB reasons + cleanup + halted = %d bytes, exceeds %d", len(wireProf), mcpSveltosContextMaxBytes)
		}
		if profCtx.CleanupTotal != 300 || len(profCtx.Cleanup) != 0 || !profCtx.CleanupTruncated {
			t.Fatalf("expected cleanup rows dropped while keeping CleanupTotal=300, got len=%d total=%d trunc=%v",
				len(profCtx.Cleanup), profCtx.CleanupTotal, profCtx.CleanupTruncated)
		}
		if profCtx.RolloutHaltedByTotal != 800 || len(profCtx.Delivery.RolloutHaltedBy) != 0 {
			t.Fatalf("expected halted-wave refs dropped while keeping RolloutHaltedByTotal=800, got len=%d total=%d",
				len(profCtx.Delivery.RolloutHaltedBy), profCtx.RolloutHaltedByTotal)
		}
		if !strings.Contains(profCtx.EvidenceOmitted, "reasons clipped") ||
			!strings.Contains(profCtx.EvidenceOmitted, "cleanup rows omitted") ||
			!strings.Contains(profCtx.EvidenceOmitted, "halted-wave references omitted") {
			t.Fatalf("profile EvidenceOmitted missing expected categories: %q", profCtx.EvidenceOmitted)
		}
	})

	t.Run("cluster context carries true applied total when REST omitted tail groups", func(t *testing.T) {
		ctxObj := projectSveltosClusterContext(sveltos.ClusterDetail{
			Applied: []sveltos.AppliedGroup{
				{State: sveltos.AppliedStateRecorded, Kind: "ClusterProfile", Name: "p1"},
				{State: sveltos.AppliedStateRecorded, Kind: "ClusterProfile", Name: "p2"},
				{State: sveltos.AppliedStateRecorded, Kind: "ClusterProfile", Name: "p3"},
			},
			AppliedOmittedGroups: 7,
			AppliedState:         sveltos.AppliedStateRecorded,
			AppliedTruncated:     true,
		})
		if ctxObj.AppliedGroupsTotal != 10 || ctxObj.AppliedOmittedGroups != 7 || !ctxObj.AppliedTruncated {
			t.Fatalf("expected true AppliedGroupsTotal=10 and AppliedOmittedGroups=7, got total=%d omitted=%d trunc=%v",
				ctxObj.AppliedGroupsTotal, ctxObj.AppliedOmittedGroups, ctxObj.AppliedTruncated)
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
		if len(prof.Targeting) != sveltos.MaxExplainTargets {
			t.Fatalf("len(Targeting) = %d, want %d", len(prof.Targeting), sveltos.MaxExplainTargets)
		}
		if prof.Targeting[0].Ref.Name != "spoke-00" || prof.Targeting[0].Verdict != sveltos.VerdictNoMatch ||
			!strings.Contains(prof.Targeting[0].Reason, "cluster has env=demo") {
			t.Fatalf("Targeting[0] = %+v", prof.Targeting[0])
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
		if cl.TargetingDisagreementsTotal != 2 || len(cl.TargetingDisagreements) != 2 {
			t.Fatalf("TargetingDisagreements = %+v (total=%d), want 2", cl.TargetingDisagreements, cl.TargetingDisagreementsTotal)
		}
		names := []string{cl.TargetingDisagreements[0].Name, cl.TargetingDisagreements[1].Name}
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
				Ref:      sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: fmt.Sprintf("spoke-%02d", i)},
				Verdict:  sveltos.VerdictNoMatch,
				Recorded: sveltos.RecordedNoMatch,
				Reason:   strings.Repeat("selector mismatch detail ", 20),
				Checks: []sveltos.TargetingCheck{
					{Result: sveltos.VerdictNoMatch, Kind: "selector", Text: strings.Repeat("clause detail ", 20)},
				},
			}
		}
		out := projectSveltosProfileContext(sveltos.ProfileDetail{
			ProfileOverview: sveltos.ProfileOverview{Kind: "ClusterProfile", Name: "prod-only", SyncMode: "Continuous"},
			Targeting:       bigTargeting,
		})
		wire, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > 1000 {
			t.Fatalf("tight profile context = %d bytes, exceeds 1000", len(wire))
		}
		if !out.TargetingTruncated || !strings.Contains(out.EvidenceOmitted, "targeting explanations omitted") {
			t.Fatalf("expected targeting truncation metadata, got trunc=%v omitted=%q", out.TargetingTruncated, out.EvidenceOmitted)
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
		if resp.Sveltos.Profile.TargetingTotal != sveltos.MaxExplainTargets || !resp.Sveltos.Profile.TargetingTruncated {
			t.Fatalf("huge-zero targetingTotal=%d truncated=%v, want %d/true",
				resp.Sveltos.Profile.TargetingTotal, resp.Sveltos.Profile.TargetingTruncated, sveltos.MaxExplainTargets)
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
		if cl.TargetingDisagreementsTotal != 201 || len(cl.TargetingDisagreements) != mcpSveltosDisagreementsLimit ||
			!cl.TargetingDisagreementsTruncated || cl.TargetingDisagreementsTotalIsLowerBound {
			t.Fatalf("201 disagreements = total:%d len:%d trunc:%v lowerBound:%v, want 201/%d/true/false",
				cl.TargetingDisagreementsTotal, len(cl.TargetingDisagreements),
				cl.TargetingDisagreementsTruncated, cl.TargetingDisagreementsTotalIsLowerBound, mcpSveltosDisagreementsLimit)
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
			Target:                       sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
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
		if !detail.ProfilesTruncated {
			t.Fatalf("expected ProfilesTruncated=true")
		}
		ctxOut := projectSveltosClusterContext(detail)
		if ctxOut.TargetingDisagreementsTotal != 1 || len(ctxOut.TargetingDisagreements) != 1 || ctxOut.TargetingDisagreements[0].Name != "zzz-dropped-recorded" {
			t.Fatalf("projected disagreements = %+v (total=%d), want zzz-dropped-recorded", ctxOut.TargetingDisagreements, ctxOut.TargetingDisagreementsTotal)
		}
	})

	t.Run("applied evidence survives an 80 KiB targeting disagreement in MCP 64 KiB trim", func(t *testing.T) {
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
			Registration: sveltos.RegistrationOverview{
				Ref: sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			},
			AppliedState: sveltos.AppliedStateRecorded,
			Applied: []sveltos.AppliedGroup{
				{
					State: sveltos.AppliedStateRecorded,
					Kind:  "ClusterProfile",
					Name:  "platform-base",
					Resources: []sveltos.AppliedResource{
						{Group: "apps", Kind: "Deployment", Namespace: "app", Name: "web"},
					},
					Charts: []sveltos.AppliedChart{
						{ReleaseNamespace: "ingress", ReleaseName: "nginx", ChartVersion: "4.10.0"},
					},
					ResourcesTotal: 1,
					ChartsTotal:    1,
				},
			},
			TargetingDisagreements: []sveltos.NonTargetingProfile{
				{
					Kind: "ClusterProfile",
					Name: "huge-disagreement",
					Explanation: sveltos.TargetExplanation{
						Ref:          sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
						Verdict:      sveltos.VerdictNoMatch,
						Recorded:     sveltos.RecordedMatch,
						Disagreement: true,
						Reason:       "Selector does not match cluster",
						Checks:       checks,
					},
				},
			},
			TargetingDisagreementsTotal: 1,
		}
		if raw := encodedJSONSize(detail.TargetingDisagreements); raw < 80*1024 {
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
		if len(ctxOut.Applied) != 1 || len(ctxOut.Applied[0].Resources) != 1 || len(ctxOut.Applied[0].Charts) != 1 {
			t.Fatalf("applied group was evicted/stripped by targeting disagreement: %+v", ctxOut.Applied)
		}
		if ctxOut.AppliedTruncated || ctxOut.AppliedOmittedGroups != 0 {
			t.Fatalf("applied group marked truncated/omitted: trunc=%v omitted=%d", ctxOut.AppliedTruncated, ctxOut.AppliedOmittedGroups)
		}
		if ctxOut.TargetingDisagreementsTotal != 1 || !ctxOut.TargetingDisagreementsTruncated {
			t.Fatalf("targeting disagreements metadata = total:%d trunc:%v, want 1/true", ctxOut.TargetingDisagreementsTotal, ctxOut.TargetingDisagreementsTruncated)
		}
		if len(ctxOut.TargetingDisagreements) != 1 || len(ctxOut.TargetingDisagreements[0].Explanation.Checks) != 0 ||
			ctxOut.TargetingDisagreements[0].Explanation.ChecksTotal != len(checks) || !ctxOut.TargetingDisagreements[0].Explanation.ChecksTruncated {
			t.Fatalf("expected disagreement checks trimmed with count preserved, got %+v", ctxOut.TargetingDisagreements)
		}

		// Even when disagreement samples alone exceed the budget (tight budget), samples drop before applied rows/groups.
		prev := mcpSveltosContextMaxBytes
		mcpSveltosContextMaxBytes = 1200
		t.Cleanup(func() { mcpSveltosContextMaxBytes = prev })
		manyDisagreements := make([]sveltos.NonTargetingProfile, 10)
		for i := range 10 {
			manyDisagreements[i] = sveltos.NonTargetingProfile{
				Kind: "ClusterProfile",
				Name: fmt.Sprintf("disagree-%02d", i),
				Explanation: sveltos.TargetExplanation{
					Ref:          sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
					Verdict:      sveltos.VerdictMatch,
					Recorded:     sveltos.RecordedNoMatch,
					Disagreement: true,
					Reason:       "Cluster matches the selector",
					Checks:       []sveltos.TargetingCheck{},
				},
			}
		}
		detail.TargetingDisagreements = manyDisagreements
		detail.TargetingDisagreementsTotal = len(manyDisagreements)
		tight := projectSveltosClusterContext(detail)
		tightWire, err := json.Marshal(tight)
		if err != nil {
			t.Fatal(err)
		}
		if len(tightWire) > 1200 {
			t.Fatalf("tight cluster context = %d bytes, exceeds 1200", len(tightWire))
		}
		if len(tight.Applied) != 1 || len(tight.Applied[0].Resources) != 1 || len(tight.Applied[0].Charts) != 1 {
			t.Fatalf("applied group did not outrank disagreement samples: %+v", tight.Applied)
		}
		if tight.TargetingDisagreementsTotal != 10 || len(tight.TargetingDisagreements) >= 10 || !tight.TargetingDisagreementsTruncated {
			t.Fatalf("expected disagreement samples dropped with total preserved, got total=%d len=%d trunc=%v",
				tight.TargetingDisagreementsTotal, len(tight.TargetingDisagreements), tight.TargetingDisagreementsTruncated)
		}
	})
}

func TestSveltosMCPPerTargetStopMatchingBehavior(t *testing.T) {
	profileDetail := sveltos.ProfileDetail{
		ProfileOverview: sveltos.ProfileOverview{
			Kind:     "ClusterProfile",
			Name:     "one-time-app",
			SyncMode: "OneTime",
		},
		SpecSummary: sveltos.SpecSummary{
			StopMatchingBehavior: "LeavePolicies",
		},
		Targets: sveltos.TargetPage{
			Items: []sveltos.TargetDetail{
				{
					TargetSummary: sveltos.TargetSummary{
						Ref:      sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
						State:    sveltos.StateCleanup,
						Cleaning: true,
					},
					StopMatchingBehavior: "WithdrawPolicies",
					Features:             []sveltos.FeatureDetail{},
				},
			},
			Total: 1,
			Limit: 50,
		},
		Cleanup: []sveltos.CleanupRecord{
			{
				Ref:                  sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"},
				SummaryRef:           sveltos.ObjectRef{Namespace: "fleet", Name: "one-time-app-sveltos-spoke-b"},
				Unmatched:            true,
				State:                sveltos.StateCleanup,
				Cleaning:             true,
				StopMatchingBehavior: "WithdrawPolicies",
			},
			{
				Ref:        sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-c"},
				SummaryRef: sveltos.ObjectRef{Namespace: "fleet", Name: "one-time-app-sveltos-spoke-c"},
				Unmatched:  true,
				State:      sveltos.StateCleanup,
				Cleaning:   true,
			},
		},
		CleanupTotal: 2,
	}

	profCtx := projectSveltosProfileContext(profileDetail)
	if profCtx.StopMatchingBehavior != "LeavePolicies" {
		t.Fatalf("profile context StopMatchingBehavior = %q, want LeavePolicies", profCtx.StopMatchingBehavior)
	}
	if len(profCtx.Targets) != 1 || profCtx.Targets[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("profile context Targets = %+v, want per-target WithdrawPolicies", profCtx.Targets)
	}
	if len(profCtx.Cleanup) != 2 || profCtx.Cleanup[0].StopMatchingBehavior != "WithdrawPolicies" || profCtx.Cleanup[1].StopMatchingBehavior != "" {
		t.Fatalf("profile context Cleanup = %+v, want [WithdrawPolicies, empty]", profCtx.Cleanup)
	}
	rawAbsent, err := json.Marshal(profCtx.Cleanup[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAbsent), `"stopMatchingBehavior"`) {
		t.Fatalf("cleanup record without observed policy must omit stopMatchingBehavior, got %s", string(rawAbsent))
	}

	clusterCtx := projectSveltosClusterContext(sveltos.ClusterDetail{
		Registration: sveltos.RegistrationOverview{
			Ref: sveltos.ClusterRef{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		},
		Profiles: []sveltos.ClusterProfileTargeting{
			{
				Kind:                 "ClusterProfile",
				Name:                 "one-time-app",
				State:                sveltos.StateCleanup,
				Cleaning:             true,
				StopMatchingBehavior: "WithdrawPolicies",
			},
		},
		ProfilesTotal: 1,
	})
	if len(clusterCtx.Profiles) != 1 || clusterCtx.Profiles[0].StopMatchingBehavior != "WithdrawPolicies" {
		t.Fatalf("cluster context Profiles = %+v, want per-target WithdrawPolicies", clusterCtx.Profiles)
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
	if got := sveltosProfileListIssue(sveltos.ProfileOverview{Delivery: sveltos.DeliveryRollup{Counts: sveltos.DeliveryRollupCounts{Failed: 3}}}); got != "3 target(s) failed delivery" {
		t.Fatalf("failed targets issue = %q", got)
	}
	if got := sveltosProfileListIssue(sveltos.ProfileOverview{
		Delivery: sveltos.DeliveryRollup{
			RolloutHalted:   true,
			RolloutHaltedBy: []sveltos.ClusterRef{{Namespace: "fleet", Name: "spoke-1"}},
			Counts:          sveltos.DeliveryRollupCounts{Failed: 1},
		},
	}); got != "rollout halted" {
		t.Fatalf("halted rollout issue = %q", got)
	}
	if got := sveltosProfileListIssue(sveltos.ProfileOverview{Delivery: sveltos.DeliveryRollup{Counts: sveltos.DeliveryRollupCounts{Delivered: 3}}}); got != "" {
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
