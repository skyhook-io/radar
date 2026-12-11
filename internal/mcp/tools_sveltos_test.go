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
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	listKinds := map[schema.GroupVersionResource]string{
		cpGVR:  "ClusterProfileList",
		pGVR:   "ProfileList",
		sumGVR: "ClusterSummaryList",
		scGVR:  "SveltosClusterList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objs...)
	verbs := []string{"get", "list", "watch"}
	resources := []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, Verbs: verbs},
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
	for _, gvr := range []schema.GroupVersionResource{cpGVR, pGVR, sumGVR, scGVR} {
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
