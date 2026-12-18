package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/trace"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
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
				"mode":     "fixed-percent",
				"value":    "50",
				"delay":    map[string]any{"latency": "250ms"},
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
	if got := diag.ActiveChaos.Experiments[0]; got.Ref.Name != "slow-cart" || got.Action != "delay (250ms)" || got.Mode != "50%" || got.State != issuesapi.ChaosStateInjecting {
		t.Errorf("unexpected diagnose activeChaos entry: %+v", got)
	}
	if len(diag.Limitations) != 0 {
		t.Errorf("unrestricted diagnose should not carry chaos scope limitation: %+v", diag.Limitations)
	}

	// 2. Restricted user without chaos-ops access does not see activeChaos, and gets a non-identifying scope limitation.
	restrictedCtx := withRestrictedUser(t, "alpha-only", []string{"alpha"})
	resRestricted, _, err := handleDiagnose(restrictedCtx, nil, testDiagnoseInput("deployment", "alpha", "cart"))
	if err != nil {
		t.Fatalf("restricted handleDiagnose: %v", err)
	}
	textRestricted := extractText(t, resRestricted)
	if strings.Contains(textRestricted, "slow-cart") || strings.Contains(textRestricted, "chaos-ops") {
		t.Fatalf("chaos-ops NetworkChaos leaked to alpha-only user in diagnose: %s", textRestricted)
	}
	var diagRestricted diagnoseResponse
	if err := json.Unmarshal([]byte(textRestricted), &diagRestricted); err != nil {
		t.Fatalf("decode restricted diagnose: %v", err)
	}
	if len(diagRestricted.Limitations) == 0 || !strings.Contains(diagRestricted.Limitations[0], "chaos-mesh.org read access") {
		t.Errorf("restricted diagnose missing non-identifying chaos scope limitation: %+v", diagRestricted.Limitations)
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

func TestDiagnoseServiceSurfacesActiveChaosMeshContext(t *testing.T) {
	selector := map[string]string{"app": "cart"}
	fakeClient := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "cart", Namespace: "alpha"},
			Spec: corev1.ServiceSpec{
				Selector: selector,
				Ports:    []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: intstr.FromInt32(8080)}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "cart-pod-1", Namespace: "alpha", Labels: selector},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "cart", Image: "nginx"}}},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				PodIP:             "10.0.0.10",
				ContainerStatuses: []corev1.ContainerStatus{{Name: "cart", Ready: true}},
			},
		},
	)
	if err := k8s.InitTestResourceCache(fakeClient); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(func() {
		k8s.ResetTestDynamicState()
		k8s.ResetTestState()
		getPermCache().Invalidate()
	})
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "fake-test"})

	gvr := schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: "httpchaos"}
	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvr: "HTTPChaosList",
	})
	httpChaos := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "chaos-mesh.org/v1alpha1",
			"kind":       "HTTPChaos",
			"metadata":   map[string]any{"name": "cart-503", "namespace": "chaos-ops"},
			"spec": map[string]any{
				"mode": "all",
				"replace": map[string]any{
					"code": int64(503),
				},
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
	if _, err := dynClient.Resource(gvr).Namespace("chaos-ops").Create(context.Background(), httpChaos, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create httpchaos: %v", err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: "chaos-mesh.org", Version: "v1alpha1", Kind: "HTTPChaos", Name: "httpchaos", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 2*time.Second) {
		t.Fatalf("watch httpchaos: %v", err)
	}

	svcRes, _, err := handleDiagnose(context.Background(), nil, testDiagnoseInput("service", "alpha", "cart"))
	if err != nil {
		t.Fatalf("handleDiagnose(service): %v", err)
	}
	var netDiag networkDiagnoseResponse
	if err := json.Unmarshal([]byte(extractText(t, svcRes)), &netDiag); err != nil {
		t.Fatalf("decode network diagnose: %v", err)
	}
	if netDiag.ActiveChaos == nil || len(netDiag.ActiveChaos.Experiments) != 1 {
		t.Fatalf("network diagnose activeChaos = %+v, want 1 active HTTPChaos", netDiag.ActiveChaos)
	}
	if got := netDiag.ActiveChaos.Experiments[0]; got.Ref.Name != "cart-503" || got.Action != "replace (HTTP 503)" || got.State != issuesapi.ChaosStateInjecting {
		t.Errorf("unexpected service activeChaos entry: %+v", got)
	}

	// Drained (weight-zero) downstream Service hops must be ignored so retired canaries do not blame the live path.
	drainedTrace := &trace.Trace{
		Subject: trace.ResourceRef{Kind: "HTTPRoute", Namespace: "alpha", Name: "cart-route"},
		Downstream: []trace.Hop{{
			Resource: trace.ResourceRef{Kind: "Service", Namespace: "alpha", Name: "cart"},
			Meta:     map[string]any{"drained": true},
		}},
	}
	if drainedChaos := chaosContextForNetworkTrace(context.Background(), k8s.Current(), drainedTrace); drainedChaos != nil {
		t.Errorf("drained weight-zero backend Service should be skipped, got %+v", drainedChaos)
	}

	// User with cluster-wide namespace visibility who lacks cluster-wide list on installed chaos kind still gets the scope limitation.
	clusterNSUserCtx := withRestrictedUser(t, "cluster-ns-no-chaos", nil)
	if lim := chaosScopeLimitation(clusterNSUserCtx, k8s.Current()); !strings.Contains(lim, "chaos-mesh.org read access") {
		t.Errorf("cluster-ns user without cluster-wide chaos list got limitation %q, want non-identifying scope note", lim)
	}
}
