package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestDiagnoseAndIssuesSurfaceActiveChaosMeshContext(t *testing.T) {
	setupFakeCacheForDiagnoseTests(t)
	defer k8s.ResetTestDynamicState()

	gvr := schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: "networkchaos"}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvr: "NetworkChaosList",
	})
	netChaos := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "chaos-mesh.org/v1alpha1",
			"kind":       "NetworkChaos",
			"metadata":   map[string]any{"name": "slow-cart", "namespace": "chaos-ops"},
			"spec": map[string]any{
				"action":   "delay",
				"duration": "15m",
				"selector": map[string]any{
					"namespaces":     []any{"alpha"},
					"labelSelectors": map[string]any{"app": "cart"},
				},
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Selected", "status": "True"},
					map[string]any{"type": "AllInjected", "status": "True"},
				},
				"experiment": map[string]any{"desiredPhase": "Run"},
			},
		},
	}
	if _, err := dynClient.Resource(gvr).Namespace("chaos-ops").Create(context.Background(), netChaos, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create networkchaos: %v", err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: "chaos-mesh.org", Version: "v1alpha1", Kind: "NetworkChaos", Name: "networkchaos", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 2*time.Second) {
		t.Fatalf("watch networkchaos: %v", err)
	}

	// 1. Unrestricted diagnose sees activeChaos even when the workload has no pod crashes.
	res, _, err := handleDiagnose(context.Background(), nil, testDiagnoseInput("deployment", "alpha", "cart"))
	if err != nil {
		t.Fatalf("handleDiagnose: %v", err)
	}
	var diag diagnoseResponse
	if err := json.Unmarshal([]byte(extractText(t, res)), &diag); err != nil {
		t.Fatalf("decode diagnose: %v", err)
	}
	if diag.ActiveChaos == nil || len(diag.ActiveChaos.Experiments) != 1 {
		t.Fatalf("diagnose activeChaos = %+v, want 1 active NetworkChaos", diag.ActiveChaos)
	}
	if got := diag.ActiveChaos.Experiments[0]; got.Ref.Name != "slow-cart" || got.Action != "delay" || !got.Injected {
		t.Errorf("unexpected diagnose activeChaos entry: %+v", got)
	}

	// 2. Restricted user without chaos-ops access does not see activeChaos.
	restrictedCtx := withRestrictedUser(t, "alpha-only", []string{"alpha"})
	resRestricted, _, err := handleDiagnose(restrictedCtx, nil, testDiagnoseInput("deployment", "alpha", "cart"))
	if err != nil {
		t.Fatalf("restricted handleDiagnose: %v", err)
	}
	textRestricted := extractText(t, resRestricted)
	if strings.Contains(textRestricted, "slow-cart") || strings.Contains(textRestricted, "chaos-ops") {
		t.Fatalf("chaos-ops NetworkChaos leaked to alpha-only user in diagnose: %s", textRestricted)
	}

	// 3. Unrestricted MCP issues tool attaches cluster_context.active_chaos and hint.
	issuesRes, _, err := handleIssuesTool(context.Background(), nil, issuesInput{Namespace: "alpha"})
	if err != nil {
		t.Fatalf("handleIssuesTool: %v", err)
	}
	var issuesResp struct {
		ClusterContext *issuesapi.ClusterContext `json:"cluster_context"`
		NarrowHint     string                    `json:"narrowHint"`
	}
	if err := json.Unmarshal([]byte(extractText(t, issuesRes)), &issuesResp); err != nil {
		t.Fatalf("decode issues: %v", err)
	}
	if issuesResp.ClusterContext == nil || issuesResp.ClusterContext.ActiveChaos == nil || len(issuesResp.ClusterContext.ActiveChaos.Experiments) != 1 {
		t.Fatalf("MCP issues cluster_context = %+v, want 1 active chaos experiment", issuesResp.ClusterContext)
	}
	if !strings.Contains(issuesResp.NarrowHint, "Chaos Mesh") {
		t.Errorf("MCP issues narrowHint = %q, want Chaos Mesh hint", issuesResp.NarrowHint)
	}
}
