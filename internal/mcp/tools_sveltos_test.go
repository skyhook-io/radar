package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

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

	t.Run("summary-only caller sees structure only across generic and derived MCP tools", func(t *testing.T) {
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
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret, diffA, diffB} {
			if strings.Contains(listBody, forbidden) {
				t.Errorf("list_resources leaked %q: %s", forbidden, listBody)
			}
		}

		// Generic get_resource on ClusterReport
		getRepRes, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "ClusterReport", Group: sveltos.ConfigGroup, Namespace: "fleet", Name: "team-quotas--sveltos--spoke-a", Context: "none"})
		if err != nil {
			t.Fatalf("get_resource ClusterReport: %v", err)
		}
		getRepBody := callText(t, getRepRes)
		for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret, diffA, "webhook rejected", `"message"`} {
			if strings.Contains(getRepBody, forbidden) {
				t.Errorf("get_resource ClusterReport leaked %q: %s", forbidden, getRepBody)
			}
		}
		if !strings.Contains(getRepBody, "limits") || !strings.Contains(getRepBody, "Update Values") {
			t.Errorf("get_resource ClusterReport missing structure: %s", getRepBody)
		}

		// Derived get_resource and diagnose on ClusterProfile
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
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret, diffA, diffB, "webhook rejected"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s ClusterProfile leaked %q: %s", name, forbidden, body)
				}
			}
			if !strings.Contains(body, `\"detail\":\"structure\"`) {
				t.Errorf("%s ClusterProfile missing detail=structure: %s", name, body)
			}
		}

		// MCP search (token + raw + CEL filter): summary-only caller must get zero ClusterReport hits.
		for _, in := range []searchInput{
			{Query: "kind:ClusterReport " + diffA, Include: "raw"},
			{Query: "kind:ClusterReport", Filter: `status.resourceReports.exists(r, r.message.contains("` + diffA + `"))`, Include: "raw"},
		} {
			res, _, err := handleSearch(ctx, nil, in)
			if err != nil {
				t.Fatalf("search %+v: %v", in, err)
			}
			body := callText(t, res)
			for _, forbidden := range []string{secretVal, valuesSecret, webhookSecret, diffA, "team-quotas--sveltos--spoke-a"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("summary-only MCP search %+v leaked %q: %s", in, forbidden, body)
				}
			}
		}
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
					Source:    "Resources",
					Action:    "Update",
					Kind:      "ConfigMap",
					Namespace: "apps",
					Name:      fmt.Sprintf("cm-%d-%d", i, j),
					Diff:      "--- old\n+++ new\n" + strings.Repeat("d", 1024),
				}
			}
			groups[i] = sveltos.PlanGroup{
				Plan: sveltos.Plan{
					Detail:       sveltos.PlanDetailFull,
					Hash:         fmt.Sprintf("hash-%d", i),
					Summary:      "25 updates",
					Entries:      entries,
					EntriesTotal: 25,
					Changes:      25,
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
				Kind:            "ClusterProfile",
				Name:            "noisy-prof",
				SyncMode:        "Continuous",
				RolloutHaltedBy: halted,
			},
			Targets:      targets,
			TargetsTotal: 20,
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
		if profCtx.RolloutHaltedByTotal != 800 || len(profCtx.RolloutHaltedBy) != 0 {
			t.Fatalf("expected halted-wave refs dropped while keeping RolloutHaltedByTotal=800, got len=%d total=%d",
				len(profCtx.RolloutHaltedBy), profCtx.RolloutHaltedByTotal)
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
