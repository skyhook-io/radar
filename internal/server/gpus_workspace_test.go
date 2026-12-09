package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/prom"
)

func seedGPUsTestCluster(t *testing.T, typedObjs []runtime.Object, dynKinds []k8s.APIResource, dynObjs ...runtime.Object) {
	t.Helper()
	if err := k8s.InitTestResourceCache(fake.NewClientset(typedObjs...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(func() {
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Logf("restore test resource cache: %v", err)
		}
	})

	listKinds := map[schema.GroupVersionResource]string{}
	for _, k := range dynKinds {
		listKinds[schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Name}] = k.Kind + "List"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	if err := k8s.InitTestDynamicResourceCache(dyn, dynKinds); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	addApplicationTypedDiscovery()
}

func gpuTestNode(name string, labels map[string]string, alloc map[string]string, ready bool) *corev1.Node {
	rl := corev1.ResourceList{}
	for k, v := range alloc {
		rl[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	cond := corev1.ConditionTrue
	if !ready {
		cond = corev1.ConditionFalse
	}
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Status: corev1.NodeStatus{
			Allocatable: rl,
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: cond}},
		},
	}
}

func gpuTestPod(ns, name, nodeName string, phase corev1.PodPhase, limits map[string]string, owner *metav1.OwnerReference) *corev1.Pod {
	rl := corev1.ResourceList{}
	for k, v := range limits {
		rl[corev1.ResourceName(k)] = resource.MustParse(v)
	}
	var owners []metav1.OwnerReference
	if owner != nil {
		owners = []metav1.OwnerReference{*owner}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            name,
			UID:             types.UID("uid-" + ns + "-" + name),
			OwnerReferences: owners,
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{
				{
					Name:      "worker",
					Resources: corev1.ResourceRequirements{Requests: rl, Limits: rl},
				},
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestGPUsWorkspaceCPUOnlyWithOperatorCRDsNotDiscovered(t *testing.T) {
	cpuNode := gpuTestNode("cpu-1", nil, map[string]string{"cpu": "8", "memory": "32Gi"}, true)
	cpuPod := gpuTestPod("default", "web-0", "cpu-1", corev1.PodRunning, map[string]string{"cpu": "1"}, nil)
	clusterPolicy := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "nvidia.com/v1",
			"kind":       "ClusterPolicy",
			"metadata":   map[string]any{"name": "cluster-policy"},
		},
	}
	karpenterNodePool := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "karpenter.sh/v1",
			"kind":       "NodePool",
			"metadata":   map[string]any{"name": "gpu-pool"},
			"spec": map[string]any{
				"limits": map[string]any{"nvidia.com/gpu": "64"},
			},
		},
	}
	dynKinds := []k8s.APIResource{
		{Group: "nvidia.com", Version: "v1", Kind: "ClusterPolicy", Name: "clusterpolicies", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "karpenter.sh", Version: "v1", Kind: "NodePool", Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	seedGPUsTestCluster(t, []runtime.Object{cpuNode, cpuPod}, dynKinds, clusterPolicy, karpenterNodePool)

	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil)
	rec := httptest.NewRecorder()
	s.handleGPUsWorkspace(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp GPUWorkspaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Discovered {
		t.Fatalf("expected discovered=false on CPU-only cluster with GPU Operator CRDs and zero-node Karpenter pool, got sources=%v", resp.DiscoverySources)
	}
	if len(resp.Classes) != 0 {
		t.Fatalf("expected 0 classes, got %d", len(resp.Classes))
	}
}

func TestGPUsWorkspaceDiscoveryIndependentOfNamespacePicker(t *testing.T) {
	a100 := gpuTestNode("gpu-a100-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB",
		"nvidia.com/gpu.count":   "8",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	emptyNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "payments"}}
	pod := gpuTestPod("ml", "train-0", "gpu-a100-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"}, nil)

	seedGPUsTestCluster(t, []runtime.Object{a100, mlNS, emptyNS, pod}, nil)

	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=payments", nil)
	rec := httptest.NewRecorder()
	s.handleGPUsWorkspace(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp GPUWorkspaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Discovered {
		t.Fatalf("expected discovered=true even when Namespace Picker selects empty namespace")
	}
	if len(resp.Classes) != 1 || *resp.Classes[0].Allocatable.Value != 8 || *resp.Classes[0].Requested.Value != 4 {
		t.Fatalf("expected cluster-wide ledger (8 allocatable, 4 requested), got %+v", resp.Classes)
	}
	if resp.Classes[0].SingleNodeName != "gpu-a100-1" {
		t.Errorf("expected SingleNodeName=gpu-a100-1 on 1-node class, got %q", resp.Classes[0].SingleNodeName)
	}
	if resp.WorkloadsInScope == nil || resp.WorkloadsInScope.Total != 0 {
		t.Errorf("expected workloadsInScope total=0, got %+v", resp.WorkloadsInScope)
	}
	if resp.Coverage["nodes"].State != integration.KindCoverageFull {
		t.Errorf("expected coverage.nodes.state=full, got %+v", resp.Coverage["nodes"])
	}
	// Full response with zero matched issues must serialize attention as [] (not null).
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("raw decode: %v", err)
	}
	if string(raw["attention"]) != "[]" {
		t.Errorf("expected attention=[] on full response, got %s", string(raw["attention"]))
	}
}

func TestGPUsWorkspaceDeniedListNodesDegradesGracefully(t *testing.T) {
	a100 := gpuTestNode("gpu-a100-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB",
		"nvidia.com/gpu.count":   "8",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	pod := gpuTestPod("ml", "train-0", "gpu-a100-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, nil)

	seedGPUsTestCluster(t, []runtime.Object{a100, mlNS, pod}, nil)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", true)
	s.seedUserPerms("alice", nil, perms)

	req := requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "alice"})
	rec := httptest.NewRecorder()
	s.handleGPUsWorkspace(rec, req)

	// MUST NEVER return 403 when list nodes is denied.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (never whole-page 403): %s", rec.Code, rec.Body.String())
	}
	var resp GPUWorkspaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Discovered {
		t.Fatalf("expected discovered=true from caller's readable GPU pod")
	}
	if resp.Coverage["nodes"].State != integration.KindCoverageDenied {
		t.Errorf("coverage.nodes.state = %q, want denied", resp.Coverage["nodes"].State)
	}
	if len(resp.Classes) != 1 || resp.Classes[0].Allocatable.Certainty != accelerators.CertaintyUnknown {
		t.Errorf("expected degraded class with unknown allocatable, got %+v", resp.Classes)
	}
}

func TestGPUsWorkloadsAccessAwareOwnerResolutionAndPagination(t *testing.T) {
	controller := true
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "vllm", UID: "uid-deploy-vllm"},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml",
			Name:      "vllm-abc",
			UID:       "uid-rs-vllm",
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: "vllm", UID: "uid-deploy-vllm", Controller: &controller},
			},
		},
	}
	rsOwner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "vllm-abc", UID: "uid-rs-vllm", Controller: &controller}
	pod1 := gpuTestPod("ml", "vllm-abc-1", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, rsOwner)
	pod2 := gpuTestPod("ml", "vllm-abc-2", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, rsOwner)
	barePod := gpuTestPod("research", "notebook-0", "gpu-1", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"}, nil)
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	resNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "research"}}

	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, resNS, deploy, rs, pod1, pod2, barePod}, nil)

	s := newTestServer(t)

	// Full cluster workloads: vllm Deployment (2 pods, 4 GPUs) + notebook-0 Pod (1 pod, 1 GPU).
	req := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?limit=1&offset=0", nil)
	rec := httptest.NewRecorder()
	s.handleGPUsWorkloads(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var page1 GPUWorkloadsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page1); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page1.Total != 2 || page1.VisibleTotal != 2 || len(page1.Items) != 1 || !page1.HasMore {
		t.Fatalf("unexpected page1: total=%d visible=%d items=%d hasMore=%v", page1.Total, page1.VisibleTotal, len(page1.Items), page1.HasMore)
	}

	// Filter to namespace ml: Deployment vllm should aggregate both pods once (4 GPUs total).
	reqML := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=ml", nil)
	recML := httptest.NewRecorder()
	s.handleGPUsWorkloads(recML, reqML)
	var respML GPUWorkloadsResponse
	if err := json.Unmarshal(recML.Body.Bytes(), &respML); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if respML.Total != 1 || respML.VisibleTotal != 2 {
		t.Fatalf("expected total=1 visibleTotal=2 for ns=ml, got total=%d visible=%d", respML.Total, respML.VisibleTotal)
	}
	row := respML.Items[0]
	if row.Ref.Kind != "Deployment" || row.Ref.Name != "vllm" || row.PodCount != 2 || len(row.Requests) != 1 || row.Requests[0].Quantity != 4 {
		t.Errorf("expected Deployment vllm with 2 pods and 4 GPUs, got %+v", row)
	}

	// Empty namespace filter: total=0, visibleTotal=2.
	reqEmpty := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=payments", nil)
	recEmpty := httptest.NewRecorder()
	s.handleGPUsWorkloads(recEmpty, reqEmpty)
	var respEmpty GPUWorkloadsResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &respEmpty); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if respEmpty.Total != 0 || respEmpty.VisibleTotal != 2 {
		t.Errorf("expected total=0 visibleTotal=2 for empty ns, got total=%d visible=%d", respEmpty.Total, respEmpty.VisibleTotal)
	}
}

func TestGPUsDevicesSearchAndPagination(t *testing.T) {
	n1 := gpuTestNode("gpu-a100-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
	n2 := gpuTestNode("gpu-l4-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, false)
	seedGPUsTestCluster(t, []runtime.Object{n1, n2}, nil)

	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/gpus/devices?q=l4", nil)
	rec := httptest.NewRecorder()
	s.handleGPUsDevices(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp GPUDevicesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].NodeName != "gpu-l4-1" {
		t.Fatalf("expected 1 device matching l4, got %+v", resp)
	}
}

func TestGPUsWorkloadsExactPerHopOwnerRBAC(t *testing.T) {
	controller := true
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "secret-trainer", UID: "uid-deploy-secret"},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml",
			Name:      "secret-trainer-abc",
			UID:       "uid-rs-secret",
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: "secret-trainer", UID: "uid-deploy-secret", Controller: &controller},
			},
		},
	}
	rsOwner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "secret-trainer-abc", UID: "uid-rs-secret", Controller: &controller}
	pod := gpuTestPod("ml", "secret-trainer-abc-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, rsOwner)
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, deploy, rs, pod}, nil)

	// Case 1: Caller can read pods in ml, denied get replicasets -> must stop at Pod.
	s := newAuthServer(auth.Config{Mode: "proxy"})
	permsPodOnly := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsPodOnly.SetCanI("list", "", "nodes", "", true)
	permsPodOnly.SetCanI("list", "", "pods", "ml", true)
	permsPodOnly.SetCanI("get", "", "pods", "ml", true)
	permsPodOnly.SetCanI("get", "apps", "replicasets", "ml", false)
	permsPodOnly.SetCanI("get", "apps", "deployments", "ml", false)
	s.seedUserPerms("pod-reader", nil, permsPodOnly)

	rec1 := httptest.NewRecorder()
	s.handleGPUsWorkloads(rec1, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "pod-reader"}))
	if rec1.Code != http.StatusOK {
		t.Fatalf("pod-reader status = %d: %s", rec1.Code, rec1.Body.String())
	}
	var resp1 GPUWorkloadsResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if len(resp1.Items) != 1 || resp1.Items[0].Ref.Kind != "Pod" || resp1.Items[0].Ref.Name != "secret-trainer-abc-0" {
		t.Fatalf("denied replicaset get must stop at Pod, got %+v", resp1.Items)
	}

	// Case 2: Caller can get replicasets but denied get deployments -> must stop at ReplicaSet.
	permsRSOnly := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsRSOnly.SetCanI("list", "", "nodes", "", true)
	permsRSOnly.SetCanI("list", "", "pods", "ml", true)
	permsRSOnly.SetCanI("get", "", "pods", "ml", true)
	permsRSOnly.SetCanI("get", "apps", "replicasets", "ml", true)
	permsRSOnly.SetCanI("get", "apps", "deployments", "ml", false)
	s.seedUserPerms("rs-reader", nil, permsRSOnly)

	rec2 := httptest.NewRecorder()
	s.handleGPUsWorkloads(rec2, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "rs-reader"}))
	if rec2.Code != http.StatusOK {
		t.Fatalf("rs-reader status = %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 GPUWorkloadsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if len(resp2.Items) != 1 || resp2.Items[0].Ref.Kind != "ReplicaSet" || resp2.Items[0].Ref.Name != "secret-trainer-abc" {
		t.Fatalf("denied deployment get must stop at ReplicaSet, got %+v", resp2.Items)
	}

	// Case 3: Caller can get both replicasets and deployments -> resolves to Deployment.
	permsAll := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsAll.SetCanI("list", "", "nodes", "", true)
	permsAll.SetCanI("list", "", "pods", "ml", true)
	permsAll.SetCanI("get", "", "pods", "ml", true)
	permsAll.SetCanI("get", "apps", "replicasets", "ml", true)
	permsAll.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("deploy-reader", nil, permsAll)

	rec3 := httptest.NewRecorder()
	s.handleGPUsWorkloads(rec3, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "deploy-reader"}))
	if rec3.Code != http.StatusOK {
		t.Fatalf("deploy-reader status = %d: %s", rec3.Code, rec3.Body.String())
	}
	var resp3 GPUWorkloadsResponse
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("decode resp3: %v", err)
	}
	if len(resp3.Items) != 1 || resp3.Items[0].Ref.Kind != "Deployment" || resp3.Items[0].Ref.Name != "secret-trainer" {
		t.Fatalf("authorized reader should resolve to Deployment, got %+v", resp3.Items)
	}
}

func TestGPUsWorkspaceSidebarViewAndPendingClassFilter(t *testing.T) {
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	pending := gpuTestPod("ml", "queued-0", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4"}, nil)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, pending}, nil)

	s := newTestServer(t)

	// Dedicated sidebar DTO carries only {context, discovered} and omits full-view fields.
	recSidebar := httptest.NewRecorder()
	s.handleGPUsWorkspace(recSidebar, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?view=sidebar", nil))
	if recSidebar.Code != http.StatusOK {
		t.Fatalf("sidebar status = %d: %s", recSidebar.Code, recSidebar.Body.String())
	}
	var sidebarRaw map[string]json.RawMessage
	if err := json.Unmarshal(recSidebar.Body.Bytes(), &sidebarRaw); err != nil {
		t.Fatalf("decode sidebar raw: %v", err)
	}
	if len(sidebarRaw) != 2 {
		t.Errorf("sidebar DTO must contain exactly 2 keys (context, discovered), got %s", recSidebar.Body.String())
	}
	for _, forbidden := range []string{"classes", "attention", "attentionTotal", "deviceAttentionCount", "workloadAttentionCount", "prometheus", "holders", "workloadsInScope", "coverage", "discoverySources"} {
		if _, present := sidebarRaw[forbidden]; present {
			t.Errorf("sidebar DTO must omit %q, got %s", forbidden, string(sidebarRaw[forbidden]))
		}
	}
	var sidebar GPUWorkspaceSidebarResponse
	if err := json.Unmarshal(recSidebar.Body.Bytes(), &sidebar); err != nil {
		t.Fatalf("decode sidebar: %v", err)
	}
	if !sidebar.Discovered {
		t.Fatalf("expected early-exit discovered=true in sidebar DTO, got %+v", sidebar)
	}

	// Fetch full workspace to get the L4 class ID, then filter workloads by that class.
	recFull := httptest.NewRecorder()
	s.handleGPUsWorkspace(recFull, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	var full GPUWorkspaceResponse
	if err := json.Unmarshal(recFull.Body.Bytes(), &full); err != nil {
		t.Fatalf("decode full: %v", err)
	}
	if len(full.Classes) != 1 {
		t.Fatalf("expected 1 class, got %d", len(full.Classes))
	}
	classID := full.Classes[0].ID

	recWL := httptest.NewRecorder()
	s.handleGPUsWorkloads(recWL, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?class="+classID, nil))
	if recWL.Code != http.StatusOK {
		t.Fatalf("workloads class filter status = %d: %s", recWL.Code, recWL.Body.String())
	}
	var wl GPUWorkloadsResponse
	if err := json.Unmarshal(recWL.Body.Bytes(), &wl); err != nil {
		t.Fatalf("decode wl: %v", err)
	}
	if wl.Total != 1 || wl.Items[0].Ref.Name != "queued-0" {
		t.Fatalf("expected pending pod to match ?class= by resourceKey, got %+v", wl)
	}
	if wl.Items[0].Requests[0].Product != "" {
		t.Errorf("unscheduled pod request must omit product instead of copying resourceKey, got %q", wl.Items[0].Requests[0].Product)
	}
	if wl.Items[0].Requests[0].Unit != accelerators.UnitUnknown || wl.Items[0].Requests[0].UnitLabel != "nvidia.com/gpu" {
		t.Errorf("unscheduled nvidia.com/gpu pod request must use neutral unit=unknown/label=nvidia.com/gpu, got unit=%q label=%q", wl.Items[0].Requests[0].Unit, wl.Items[0].Requests[0].UnitLabel)
	}
	for _, iss := range wl.Items[0].Issues {
		if iss.Category != accelerators.AttentionWorkload {
			t.Errorf("workload row issue must carry category=workload, got %q", iss.Category)
		}
	}

	// Overview attention must stay cluster-wide when Namespace Picker selects
	// an unrelated namespace.
	recOverviewOtherNS := httptest.NewRecorder()
	s.handleGPUsWorkspace(recOverviewOtherNS, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=payments", nil))
	if recOverviewOtherNS.Code != http.StatusOK {
		t.Fatalf("overview other ns status = %d: %s", recOverviewOtherNS.Code, recOverviewOtherNS.Body.String())
	}
	var overviewOtherNS GPUWorkspaceResponse
	if err := json.Unmarshal(recOverviewOtherNS.Body.Bytes(), &overviewOtherNS); err != nil {
		t.Fatalf("decode overviewOtherNS: %v", err)
	}
	if overviewOtherNS.AttentionTotal != full.AttentionTotal {
		t.Errorf("overview attentionTotal (%d) with ?namespaces=payments must stay cluster-wide (%d)", overviewOtherNS.AttentionTotal, full.AttentionTotal)
	}
}

func TestGPUsWorkspaceRedactsReplicaSetOOMDiagnosisWhenUnreadable(t *testing.T) {
	now := metav1.NewTime(time.Now().Add(-30 * time.Second))
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	ctrlTrue := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "secret-oom-rs", UID: types.UID("uid-secret-oom-rs")},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "worker",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
									corev1.ResourceMemory:                 resource.MustParse("16Gi"),
								},
							},
						},
					},
				},
			},
		},
	}
	pod := gpuTestPod("ml", "oom-gpu-pod", "gpu-1", corev1.PodRunning, map[string]string{
		"nvidia.com/gpu": "1",
		"memory":         "4Gi",
	}, &metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "ReplicaSet",
		Name:       "secret-oom-rs",
		UID:        rs.UID,
		Controller: &ctrlTrue,
	})
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{
			Name:         "worker",
			RestartCount: 3,
			State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{
					Reason:     "OOMKilled",
					ExitCode:   137,
					FinishedAt: now,
				},
			},
		},
	}

	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, rs, pod}, nil)
	s := newAuthServer(auth.Config{Mode: "proxy"})

	// Authorized reader (can get replicasets) sees the ReplicaSet template diagnosis.
	permsWithRS := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsWithRS.SetCanI("list", "", "nodes", "", true)
	permsWithRS.SetCanI("list", "", "pods", "ml", true)
	permsWithRS.SetCanI("get", "", "pods", "ml", true)
	permsWithRS.SetCanI("get", "apps", "replicasets", "ml", true)
	s.seedUserPerms("rs-allowed", nil, permsWithRS)

	recAllowed := httptest.NewRecorder()
	s.handleGPUsWorkspace(recAllowed, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "rs-allowed"}))
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("rs-allowed status = %d: %s", recAllowed.Code, recAllowed.Body.String())
	}
	var allowedResp GPUWorkspaceResponse
	if err := json.Unmarshal(recAllowed.Body.Bytes(), &allowedResp); err != nil {
		t.Fatalf("decode allowedResp: %v", err)
	}
	if len(allowedResp.Attention) == 0 || !strings.Contains(allowedResp.Attention[0].Title, "16Gi") {
		t.Fatalf("expected authorized reader to see ReplicaSet 16Gi diagnosis in attention, got %+v", allowedResp.Attention)
	}

	// Pod-only reader (denied get replicasets) must NOT receive the ReplicaSet's
	// template memory limit ("16Gi") or name ("secret-oom-rs") in attention or workloads.
	permsPodOnly := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsPodOnly.SetCanI("list", "", "nodes", "", true)
	permsPodOnly.SetCanI("list", "", "pods", "ml", true)
	permsPodOnly.SetCanI("get", "", "pods", "ml", true)
	permsPodOnly.SetCanI("get", "apps", "replicasets", "ml", false)
	s.seedUserPerms("pod-only-oom", nil, permsPodOnly)

	recDenied := httptest.NewRecorder()
	s.handleGPUsWorkspace(recDenied, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "pod-only-oom"}))
	if recDenied.Code != http.StatusOK {
		t.Fatalf("pod-only-oom status = %d: %s", recDenied.Code, recDenied.Body.String())
	}
	var deniedResp GPUWorkspaceResponse
	if err := json.Unmarshal(recDenied.Body.Bytes(), &deniedResp); err != nil {
		t.Fatalf("decode deniedResp: %v", err)
	}
	if len(deniedResp.Attention) == 0 {
		t.Fatalf("expected Pod-owned OOM finding to remain visible after ReplicaSet diagnosis redaction")
	}
	for _, item := range deniedResp.Attention {
		if strings.Contains(item.Title, "16Gi") || strings.Contains(item.Title, "secret-oom-rs") {
			t.Fatalf("denied replicaset reader must not see ReplicaSet template details in attention title: %+v", item)
		}
	}
}

func TestGPUsWorkloadsIncludesDRAOnlyPods(t *testing.T) {
	node := gpuTestNode("dra-node-1", nil, map[string]string{"cpu": "16"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	claimName := "h100-claim"
	draPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "dra-trainer-0", UID: types.UID("uid-dra-trainer")},
		Spec: corev1.PodSpec{
			NodeName:   "dra-node-1",
			Containers: []corev1.Container{{Name: "worker"}},
			ResourceClaims: []corev1.PodResourceClaim{
				{Name: "gpu", ResourceClaimName: &claimName},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	slice := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1beta1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "dra-node-1-gpu"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "dra-node-1",
				"pool":     map[string]any{"name": "dra-node-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices": []any{
					map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA-H100-80GB"}}}},
				},
			},
		},
	}
	claim := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1beta1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"namespace": "ml", "name": "h100-claim"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{map[string]any{"driver": "gpu.nvidia.com"}},
					},
				},
			},
		},
	}
	dynKinds := []k8s.APIResource{
		{Group: "resource.k8s.io", Version: "v1beta1", Name: "resourceslices", Kind: "ResourceSlice", Namespaced: false, Verbs: []string{"get", "list", "watch"}},
		{Group: "resource.k8s.io", Version: "v1beta1", Name: "resourceclaims", Kind: "ResourceClaim", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
	}
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, draPod}, dynKinds, slice, claim)

	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.handleGPUsWorkloads(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dra workloads status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp GPUWorkloadsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode dra workloads: %v", err)
	}
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].Ref.Name != "dra-trainer-0" {
		t.Fatalf("expected DRA-only pod in /api/gpus/workloads, got %+v", resp)
	}
	if len(resp.Items[0].Requests) != 1 || resp.Items[0].Requests[0].ResourceKey != "dra:gpu.nvidia.com" || resp.Items[0].Requests[0].Quantity != 1 || resp.Items[0].Requests[0].Unit != accelerators.UnitDRAClaim || resp.Items[0].Requests[0].UnitLabel != "DRA claims" {
		t.Fatalf("expected DRA claim request entry (unit=dra_claim) on workload row, got %+v", resp.Items[0].Requests)
	}
}

func TestGPUsWorkloadsNamespaceFilterAppliedBeforeClusterScopedRollup(t *testing.T) {
	node1 := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	node2 := gpuTestNode("gpu-2", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	podML := gpuTestPod("ml", "job-ml", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	podProd := gpuTestPod("prod", "job-prod", "gpu-2", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "3"}, nil)
	snap := &gpuClusterSnapshot{
		nodes: []*corev1.Node{node1, node2},
		pods:  []*corev1.Pod{podML, podProd},
		model: accelerators.BuildWorkspace(accelerators.WorkspaceInput{
			Nodes:      []*corev1.Node{node1, node2},
			NodesState: accelerators.SourceFull,
			Pods:       []*corev1.Pod{podML, podProd},
			PodsState:  accelerators.SourceFull,
		}),
	}
	clusterRoot := GPUWorkloadRef{Kind: "ClusterRunner", Group: "example.io", Name: "shared-runner"}
	roots := map[string]GPUWorkloadRef{
		"ml/job-ml":     clusterRoot,
		"prod/job-prod": clusterRoot,
	}
	rows := aggregateGPUWorkloads(snap, roots, []string{"ml"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 scoped row for cluster-scoped root, got %+v", rows)
	}
	if rows[0].PodCount != 1 || len(rows[0].Requests) != 1 || rows[0].Requests[0].Quantity != 1 || len(rows[0].Nodes) != 1 || rows[0].Nodes[0] != "gpu-1" {
		t.Fatalf("expected namespace filter applied before cluster-scoped rollup (1 pod, 1 GPU, gpu-1), got %+v", rows[0])
	}
	if rows[0].Status != GPUWorkloadStatusRunning {
		t.Errorf("expected typed GPUWorkloadStatusRunning, got %q", rows[0].Status)
	}
}

func TestGPUsWorkspaceNamespaceScopedWithoutNamespacesCache(t *testing.T) {
	// Simulate an install where Radar's identity cannot list Namespaces (no
	// Namespace informer enabled), while Pods are watched in namespace "ml" and
	// the caller holds per-namespace list pods on "ml" (no cluster-wide list pods).
	pod := gpuTestPod("ml", "train-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, nil)
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
		Client: fake.NewClientset(pod),
		ResourceScopes: map[string]k8score.ResourceScope{
			k8score.Pods: {Enabled: true, Namespace: "ml"},
		},
		DeferredTypes: map[string]bool{},
	}); err != nil {
		t.Fatalf("InitTestResourceCacheFromConfig: %v", err)
	}
	t.Cleanup(func() {
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Logf("restore test resource cache: %v", err)
		}
	})
	// Wait briefly for the scoped Pod informer to finish syncing.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if k8s.GetResourceCache().AssessKindRead("pods", nil).Readiness == k8s.KindReady {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	if err := k8s.InitTestDynamicResourceCache(dyn, nil); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", true)
	s.seedUserPerms("ns-only-user", nil, perms)

	rec := httptest.NewRecorder()
	s.handleGPUsWorkspace(rec, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "ns-only-user"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("ns-only status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp GPUWorkspaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode ns-only: %v", err)
	}
	if !resp.Discovered {
		t.Fatalf("expected GPU pod in scoped namespace ml to be discovered without Namespaces cache, got %+v", resp)
	}
	if resp.Coverage["pods"].State != integration.KindCoveragePartial {
		t.Errorf("expected partial pod coverage in namespace-scoped install, got %+v", resp.Coverage["pods"])
	}
}

func TestComputeGPUOverviewHolders_BoundOnlyTop8AndNamespaceGrouping(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gpu-h100-1",
			Labels: map[string]string{
				"nvidia.com/gpu.product": "NVIDIA-H100-80GB",
				"nvidia.com/gpu.count":   "64",
			},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("64"), "nvidia.com/mig-1g.10gb": resource.MustParse("7")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("64"), "nvidia.com/mig-1g.10gb": resource.MustParse("7")},
		},
	}

	var pods []*corev1.Pod
	roots := map[string]GPUWorkloadRef{}
	// 10 bound whole-GPU workloads (so top-8 cap is exercised).
	for i := 1; i <= 10; i++ {
		ns := "team-a"
		if i%2 == 0 {
			ns = "team-b"
		}
		name := "train-" + strconv.Itoa(i)
		pods = append(pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-0", Namespace: ns},
			Spec: corev1.PodSpec{
				NodeName: "gpu-h100-1",
				Containers: []corev1.Container{{
					Name: "c",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(strconv.Itoa(i))},
						Limits:   corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(strconv.Itoa(i))},
					},
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
		roots[ns+"/"+name+"-0"] = GPUWorkloadRef{Kind: "Job", Group: "batch", Namespace: ns, Name: name}
	}
	// Pending unbound Pod requesting 100 GPUs must NOT appear as a current holder.
	pods = append(pods, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pending-giant", Namespace: "team-a"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("100")},
					Limits:   corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("100")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	})
	// MIG-only bound Pod must stay in OtherUnits and never sum into GPUs.
	pods = append(pods, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "mig-pod", Namespace: "team-mig"},
		Spec: corev1.PodSpec{
			NodeName: "gpu-h100-1",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("3")},
					Limits:   corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("3")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	})

	model := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: accelerators.SourceFull,
		Pods:       pods,
		PodsState:  accelerators.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: accelerators.SourceFull,
		pods:       pods,
		podsState:  accelerators.SourceFull,
		model:      model,
	}

	holders := computeGPUOverviewHolders(snap, roots, nil, false)
	if holders.TotalWorkloads != 11 {
		t.Fatalf("expected 11 bound workloads (10 whole + 1 MIG, excluding pending-giant), got %d", holders.TotalWorkloads)
	}
	if len(holders.ByWorkload) != 8 {
		t.Fatalf("expected top-8 workload cap, got %d", len(holders.ByWorkload))
	}
	if holders.ByWorkload[0].Ref.Name != "train-10" || holders.ByWorkload[0].GPUs != 10 || holders.ByWorkload[0].Product == "" {
		t.Errorf("expected train-10 (10 confirmed-exclusive GPUs, uniform product) ranked #1, got %+v", holders.ByWorkload[0])
	}
	for _, r := range holders.ByWorkload {
		if r.Ref.Name == "pending-giant" {
			t.Errorf("unbound pending pod must never be ranked as a current holder")
		}
	}
	if holders.TotalNamespaces != 3 || len(holders.ByNamespace) != 3 {
		t.Fatalf("expected 3 namespaces, got %+v", holders.ByNamespace)
	}
	// team-b has 2+4+6+8+10 = 30 GPUs; team-a has 1+3+5+7+9 = 25; team-mig has 0 GPUs + "3 MIG slices".
	if holders.ByNamespace[0].Namespace != "team-b" || holders.ByNamespace[0].GPUs != 30 {
		t.Errorf("expected team-b with 30 GPUs first, got %+v", holders.ByNamespace[0])
	}
	if holders.ByNamespace[2].Namespace != "team-mig" || holders.ByNamespace[2].GPUs != 0 ||
		len(holders.ByNamespace[2].OtherUnits) != 1 || holders.ByNamespace[2].OtherUnits[0].Unit != accelerators.UnitMIGSlice ||
		holders.ByNamespace[2].OtherUnits[0].UnitLabel != "1g.10gb slices" || holders.ByNamespace[2].OtherUnits[0].Quantity != 3 {
		t.Errorf("expected team-mig with 0 GPUs and structured 3 1g.10gb slices, got %+v", holders.ByNamespace[2])
	}

	// Namespace picker filter must scope holders strictly to selected namespaces.
	filtered := computeGPUOverviewHolders(snap, roots, []string{"team-mig"}, false)
	if filtered.TotalWorkloads != 1 || filtered.ByWorkload[0].GPUs != 0 ||
		len(filtered.ByWorkload[0].OtherUnits) != 1 || filtered.ByWorkload[0].OtherUnits[0].Quantity != 3 {
		t.Errorf("expected namespace-scoped MIG holder, got %+v", filtered)
	}

	// When list nodes is denied, nvidia.com/gpu requests must stay in neutral OtherUnits, not GPUs.
	deniedSnap := &gpuClusterSnapshot{
		nodesState: accelerators.SourceDenied,
		pods:       pods[:1],
		podsState:  accelerators.SourceFull,
		model:      accelerators.BuildWorkspace(accelerators.WorkspaceInput{NodesState: accelerators.SourceDenied, Pods: pods[:1], PodsState: accelerators.SourceFull}),
	}
	deniedHolders := computeGPUOverviewHolders(deniedSnap, roots, nil, false)
	if len(deniedHolders.ByWorkload) != 1 || deniedHolders.ByWorkload[0].GPUs != 0 || deniedHolders.ByWorkload[0].Product != "" ||
		len(deniedHolders.ByWorkload[0].OtherUnits) != 1 || deniedHolders.ByWorkload[0].OtherUnits[0].Unit != accelerators.UnitUnknown ||
		deniedHolders.ByWorkload[0].OtherUnits[0].UnitLabel != "nvidia.com/gpu" {
		t.Errorf("node-denied holder must keep unresolved nvidia.com/gpu keyed in OtherUnits and omit Product, got %+v", deniedHolders.ByWorkload)
	}

	// Mixing a known-product Pod and an unknown-product Pod in one holder must omit Product,
	// and two Pods sharing one DRA ResourceClaim must count as 1 distinct claim in both Holders and Workloads.
	unknownNode := gpuTestNode("gpu-unlabeled", map[string]string{"nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	claimName := "shared-dra-claim"
	draPodA := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "mix-a", Namespace: "team-mix"},
		Spec: corev1.PodSpec{
			NodeName:       "gpu-h100-1",
			ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}},
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	draPodB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "mix-b", Namespace: "team-mix"},
		Spec: corev1.PodSpec{
			NodeName:       "gpu-unlabeled",
			ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}},
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	mixPods := []*corev1.Pod{draPodA, draPodB}
	mixNodes := []*corev1.Node{node, unknownNode}
	mixRoots := map[string]GPUWorkloadRef{
		"team-mix/mix-a": {Kind: "Deployment", Group: "apps", Namespace: "team-mix", Name: "shared-app"},
		"team-mix/mix-b": {Kind: "Deployment", Group: "apps", Namespace: "team-mix", Name: "shared-app"},
	}
	mixSnap := &gpuClusterSnapshot{
		nodes:           mixNodes,
		nodesState:      accelerators.SourceFull,
		pods:            mixPods,
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"team-mix/shared-dra-claim": "gpu.nvidia.com"},
		model:           accelerators.BuildWorkspace(accelerators.WorkspaceInput{Nodes: mixNodes, NodesState: accelerators.SourceFull, Pods: mixPods, PodsState: accelerators.SourceFull}),
	}
	mixHolders := computeGPUOverviewHolders(mixSnap, mixRoots, nil, false)
	if len(mixHolders.ByWorkload) != 1 {
		t.Fatalf("expected 1 mixed workload holder, got %+v", mixHolders.ByWorkload)
	}
	if mixHolders.ByWorkload[0].Product != "" {
		t.Errorf("mixed known+unknown product holder must omit Product, got %q", mixHolders.ByWorkload[0].Product)
	}
	if len(mixHolders.ByWorkload[0].OtherUnits) != 1 || mixHolders.ByWorkload[0].OtherUnits[0].Unit != accelerators.UnitDRAClaim || mixHolders.ByWorkload[0].OtherUnits[0].Quantity != 1 {
		t.Errorf("expected 1 deduplicated DRA claim on holder, got %+v", mixHolders.ByWorkload[0].OtherUnits)
	}
	wlRows := aggregateGPUWorkloads(mixSnap, mixRoots, nil)
	if len(wlRows) != 1 {
		t.Fatalf("expected 1 workload row, got %+v", wlRows)
	}
	var draQty int64
	for _, req := range wlRows[0].Requests {
		if req.Unit == accelerators.UnitDRAClaim {
			draQty += req.Quantity
		}
	}
	if draQty != 1 {
		t.Errorf("expected 1 deduplicated DRA claim on workload row (matching holders), got %d (%+v)", draQty, wlRows[0].Requests)
	}

	// Unlabeled GPU node ("Unidentified NVIDIA GPU") must omit Product on its own (without DRA masking),
	// and a Pod bound to a missing/deleted Node must stay in neutral OtherUnits rather than resolved GPUs.
	trulyUnlabeledNode := gpuTestNode("gpu-truly-unlabeled", map[string]string{}, map[string]string{"nvidia.com/gpu": "4"}, true)
	unlabeledOnlyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "unlabeled-run", Namespace: "team-u"},
		Spec: corev1.PodSpec{
			NodeName: "gpu-truly-unlabeled",
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	deletedNodePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ghost-run", Namespace: "team-u"},
		Spec: corev1.PodSpec{
			NodeName: "deleted-gpu-node",
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	uPods := []*corev1.Pod{unlabeledOnlyPod, deletedNodePod}
	uSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{trulyUnlabeledNode},
		nodesState: accelerators.SourceFull,
		pods:       uPods,
		podsState:  accelerators.SourceFull,
		model:      accelerators.BuildWorkspace(accelerators.WorkspaceInput{Nodes: []*corev1.Node{trulyUnlabeledNode}, NodesState: accelerators.SourceFull, Pods: uPods, PodsState: accelerators.SourceFull}),
	}
	uHolders := computeGPUOverviewHolders(uSnap, map[string]GPUWorkloadRef{}, nil, false)
	if len(uHolders.ByWorkload) != 2 {
		t.Fatalf("expected 2 holder rows, got %+v", uHolders.ByWorkload)
	}
	for _, r := range uHolders.ByWorkload {
		switch r.Ref.Name {
		case "unlabeled-run":
			if r.GPUs != 0 || r.Product != "" ||
				len(r.OtherUnits) != 1 || r.OtherUnits[0].UnitLabel != "GPU units" || r.OtherUnits[0].Quantity != 2 {
				t.Errorf("unlabeled SharingUnknown GPU node holder must stay in OtherUnits ('GPU units') so it never shares bar scale with exclusive GPUs, got %+v", r)
			}
		case "ghost-run":
			if r.GPUs != 0 || len(r.OtherUnits) != 1 || r.OtherUnits[0].Unit != accelerators.UnitUnknown {
				t.Errorf("pod bound to missing/deleted node must stay in neutral OtherUnits, got %+v", r)
			}
		}
	}

	// Shared DRA claim classID resolution must be independent of Pod iteration order (pending before bound vs bound before pending).
	draSlice := &unstructured.Unstructured{
		Object: map[string]any{
			"metadata": map[string]any{"name": "slice-h100"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "gpu-h100-1",
				"pool":     map[string]any{"name": "gpu-h100-1", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices":  []any{map[string]any{"name": "gpu-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}}},
			},
		},
	}
	draPending := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "dra-p", Namespace: "team-dra"},
		Spec:       corev1.PodSpec{ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	draBound := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "dra-b", Namespace: "team-dra"},
		Spec:       corev1.PodSpec{NodeName: "gpu-h100-1", ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	draRoots := map[string]GPUWorkloadRef{
		"team-dra/dra-p": {Kind: "Deployment", Group: "apps", Namespace: "team-dra", Name: "dra-app"},
		"team-dra/dra-b": {Kind: "Deployment", Group: "apps", Namespace: "team-dra", Name: "dra-app"},
	}
	draClaim := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": claimName, "namespace": "team-dra"},
			"status": map[string]any{
				"allocation": map[string]any{
					"devices": map[string]any{
						"results": []any{map[string]any{"driver": "gpu.nvidia.com", "pool": "gpu-h100-1", "device": "gpu-0"}},
					},
				},
			},
		},
	}
	draModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:               []*corev1.Node{node},
		NodesState:          accelerators.SourceFull,
		Pods:                []*corev1.Pod{draPending, draBound},
		PodsState:           accelerators.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{draSlice},
		ResourceSlicesState: accelerators.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{draClaim},
		ResourceClaimsState: accelerators.SourceFull,
	})
	rowsOrder1 := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{node},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{draPending, draBound},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"team-dra/shared-dra-claim": "gpu.nvidia.com"},
		model:           draModel,
	}, draRoots, nil)
	rowsOrder2 := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{node},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{draBound, draPending},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"team-dra/shared-dra-claim": "gpu.nvidia.com"},
		model:           draModel,
	}, draRoots, nil)
	if len(rowsOrder1) != 1 || len(rowsOrder2) != 1 || len(rowsOrder1[0].Requests) != 1 || len(rowsOrder2[0].Requests) != 1 {
		t.Fatalf("expected 1 deduplicated DRA request in both orders, got %+v vs %+v", rowsOrder1, rowsOrder2)
	}
	if rowsOrder1[0].Requests[0].ClassID == "" || rowsOrder1[0].Requests[0].ClassID != rowsOrder2[0].Requests[0].ClassID {
		t.Errorf("DRA claim classID must resolve identically regardless of Pod order: order1=%q order2=%q", rowsOrder1[0].Requests[0].ClassID, rowsOrder2[0].Requests[0].ClassID)
	}

	// Uniform MIG-only fleet ranks by slice quantity (1 pod × 7 slices > 2 pods × 1 slice),
	// while keeping distinct MIG profiles (1g.10gb vs 3g.40gb) separate in OtherUnits.
	migNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "mig-node"},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("14")},
			Allocatable: corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("14")},
		},
	}
	migBig := gpuTestPod("team-big", "big-0", "mig-node", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.10gb": "7"}, nil)
	migSmall1 := gpuTestPod("team-small", "small-0", "mig-node", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.10gb": "1"}, nil)
	migSmall2 := gpuTestPod("team-small", "small-1", "mig-node", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.10gb": "1"}, nil)
	migPods := []*corev1.Pod{migSmall1, migSmall2, migBig}
	migSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{migNode},
		nodesState: accelerators.SourceFull,
		pods:       migPods,
		podsState:  accelerators.SourceFull,
		model:      accelerators.BuildWorkspace(accelerators.WorkspaceInput{Nodes: []*corev1.Node{migNode}, NodesState: accelerators.SourceFull, Pods: migPods, PodsState: accelerators.SourceFull}),
	}
	migRoots := map[string]GPUWorkloadRef{
		"team-big/big-0":     {Kind: "Job", Group: "batch", Namespace: "team-big", Name: "big"},
		"team-small/small-0": {Kind: "Deployment", Group: "apps", Namespace: "team-small", Name: "small"},
		"team-small/small-1": {Kind: "Deployment", Group: "apps", Namespace: "team-small", Name: "small"},
	}
	migHolders := computeGPUOverviewHolders(migSnap, migRoots, nil, false)
	if len(migHolders.ByWorkload) != 2 || migHolders.ByWorkload[0].Ref.Name != "big" {
		t.Errorf("uniform MIG-only fleet must rank 7-slice workload ahead of 2-pod/2-slice workload, got %+v", migHolders.ByWorkload)
	}

	// Incompatible share types (whole-GPU time-sliced shares vs MIG 1g.10gb.shared)
	// must stay separate in OtherUnits and never sum into a single "shares" bucket.
	shareNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "share-node",
			Labels: map[string]string{
				"nvidia.com/gpu.sharing-strategy": "time-slicing",
				"nvidia.com/gpu.replicas":         "4",
			},
		},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				"nvidia.com/gpu.shared":         resource.MustParse("8"),
				"nvidia.com/mig-1g.10gb.shared": resource.MustParse("8"),
			},
			Allocatable: corev1.ResourceList{
				"nvidia.com/gpu.shared":         resource.MustParse("8"),
				"nvidia.com/mig-1g.10gb.shared": resource.MustParse("8"),
			},
		},
	}
	mixedSharePod := gpuTestPod("team-share", "mix-share-0", "share-node", corev1.PodRunning, map[string]string{
		"nvidia.com/gpu.shared":         "2",
		"nvidia.com/mig-1g.10gb.shared": "3",
	}, nil)
	shareSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{shareNode},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{mixedSharePod},
		podsState:  accelerators.SourceFull,
		model:      accelerators.BuildWorkspace(accelerators.WorkspaceInput{Nodes: []*corev1.Node{shareNode}, NodesState: accelerators.SourceFull, Pods: []*corev1.Pod{mixedSharePod}, PodsState: accelerators.SourceFull}),
	}
	shareHolders := computeGPUOverviewHolders(shareSnap, map[string]GPUWorkloadRef{}, nil, false)
	if len(shareHolders.ByWorkload) != 1 || len(shareHolders.ByWorkload[0].OtherUnits) != 2 {
		t.Fatalf("incompatible share keys must stay in 2 separate OtherUnits entries, got %+v", shareHolders.ByWorkload)
	}
	for _, u := range shareHolders.ByWorkload[0].OtherUnits {
		if u.Quantity == 5 {
			t.Errorf("incompatible share types must never sum to 5 shares: %+v", shareHolders.ByWorkload[0].OtherUnits)
		}
	}
}

func TestGPUsWorkspaceAttentionPerHopFoldingAndIssueTarget(t *testing.T) {
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	ctrlTrue := true
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "llm-deploy", UID: types.UID("uid-deploy-llm")},
	}
	rs1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml",
			Name:      "llm-rs-1",
			UID:       types.UID("uid-rs-1"),
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: "llm-deploy", UID: deploy.UID, Controller: &ctrlTrue},
			},
		},
	}
	rs2 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml",
			Name:      "llm-rs-2",
			UID:       types.UID("uid-rs-2"),
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: "llm-deploy", UID: deploy.UID, Controller: &ctrlTrue},
			},
		},
	}
	mkUnschedPod := func(name string, rs *appsv1.ReplicaSet) *corev1.Pod {
		p := gpuTestPod("ml", name, "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "8"}, &metav1.OwnerReference{
			APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: &ctrlTrue,
		})
		p.Status.Conditions = []corev1.PodCondition{{
			Type:               corev1.PodScheduled,
			Status:             corev1.ConditionFalse,
			Reason:             "Unschedulable",
			Message:            "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.",
			LastTransitionTime: metav1.NewTime(time.Now().Add(-10 * time.Minute)),
		}}
		return p
	}
	p1 := mkUnschedPod("llm-rs-1-a", rs1)
	p2 := mkUnschedPod("llm-rs-2-b", rs2)
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, deploy, rs1, rs2, p1, p2}, nil)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	// Reader 1: can get pods + replicasets + deployments → folds both Pods under Deployment llm-deploy.
	permsFull := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsFull.SetCanI("list", "", "nodes", "", true)
	permsFull.SetCanI("list", "", "pods", "ml", true)
	permsFull.SetCanI("get", "", "pods", "ml", true)
	permsFull.SetCanI("get", "apps", "replicasets", "ml", true)
	permsFull.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("deploy-ok", nil, permsFull)

	recFull := httptest.NewRecorder()
	s.handleGPUsWorkspace(recFull, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "deploy-ok"}))
	if recFull.Code != http.StatusOK {
		t.Fatalf("deploy-ok status = %d: %s", recFull.Code, recFull.Body.String())
	}
	var respFull GPUWorkspaceResponse
	if err := json.Unmarshal(recFull.Body.Bytes(), &respFull); err != nil {
		t.Fatalf("decode respFull: %v", err)
	}
	if len(respFull.Attention) != 1 || respFull.Attention[0].Kind != "Deployment" || respFull.Attention[0].Name != "llm-deploy" || respFull.Attention[0].AffectedCount != 2 {
		t.Fatalf("authorized reader must fold both Pods under Deployment llm-deploy (count=2), got %+v", respFull.Attention)
	}

	// Reader 2: can get pods + replicasets, DENIED get deployments → must NOT fold
	// across the two ReplicaSets, must NOT leak llm-deploy, and must set IssueTarget
	// to the readable Pod so clicking Issues finds the finding.
	permsNoDeploy := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsNoDeploy.SetCanI("list", "", "nodes", "", true)
	permsNoDeploy.SetCanI("list", "", "pods", "ml", true)
	permsNoDeploy.SetCanI("get", "", "pods", "ml", true)
	permsNoDeploy.SetCanI("get", "apps", "replicasets", "ml", true)
	permsNoDeploy.SetCanI("get", "apps", "deployments", "ml", false)
	s.seedUserPerms("rs-only", nil, permsNoDeploy)

	recRS := httptest.NewRecorder()
	s.handleGPUsWorkspace(recRS, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "rs-only"}))
	if recRS.Code != http.StatusOK {
		t.Fatalf("rs-only status = %d: %s", recRS.Code, recRS.Body.String())
	}
	var respRS GPUWorkspaceResponse
	if err := json.Unmarshal(recRS.Body.Bytes(), &respRS); err != nil {
		t.Fatalf("decode respRS: %v", err)
	}
	if len(respRS.Attention) != 2 {
		t.Fatalf("rs-only reader must keep the two ReplicaSets separate instead of folding across unreadable Deployment, got %+v", respRS.Attention)
	}
	rsIDs := map[string]bool{}
	for _, item := range respRS.Attention {
		if item.Kind != "ReplicaSet" || strings.Contains(item.Name, "llm-deploy") {
			t.Errorf("rs-only reader must see ReplicaSet without Deployment name, got %+v", item)
		}
		if !strings.HasPrefix(item.ID, "redacted:") {
			t.Errorf("rs-only reader must receive opaque redacted ID on split ReplicaSet row, got %+v", item)
		}
		if rsIDs[item.ID] {
			t.Errorf("split ReplicaSet rows must not share an ID: %+v", respRS.Attention)
		}
		rsIDs[item.ID] = true
		if item.IssueTarget == nil || item.IssueTarget.Kind != "Pod" {
			t.Errorf("rs-only promoted ReplicaSet item must carry Pod IssueTarget for /issues navigation, got %+v", item)
		}
	}

	// /api/gpus/devices skips Pod issues and fleet-wide owner walks and zeros
	// the unused filter-catalog AttentionCount so Devices never correlates Pods
	// across the unreadable Deployment.
	recDevRS := httptest.NewRecorder()
	s.handleGPUsDevices(recDevRS, requestWithUser(http.MethodGet, "/api/gpus/devices", &auth.User{Username: "rs-only"}))
	if recDevRS.Code != http.StatusOK {
		t.Fatalf("rs-only devices status = %d: %s", recDevRS.Code, recDevRS.Body.String())
	}
	var devRespRS GPUDevicesResponse
	if err := json.Unmarshal(recDevRS.Body.Bytes(), &devRespRS); err != nil {
		t.Fatalf("decode devRespRS: %v", err)
	}
	if len(devRespRS.Classes) == 0 || devRespRS.Classes[0].AttentionCount != 0 {
		t.Errorf("rs-only /api/gpus/devices class catalog must zero unused AttentionCount, got %+v", devRespRS.Classes)
	}

	// Reader 3: allowed get pods + get deployments, DENIED get replicasets → per-hop
	// chain stops at Pod, rows stay separate, and each row gets a distinct opaque
	// redacted ID (never sharing a hidden Deployment-derived correlation ID).
	permsSkipRS := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsSkipRS.SetCanI("list", "", "nodes", "", true)
	permsSkipRS.SetCanI("list", "", "pods", "ml", true)
	permsSkipRS.SetCanI("get", "", "pods", "ml", true)
	permsSkipRS.SetCanI("get", "apps", "replicasets", "ml", false)
	permsSkipRS.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("skip-rs", nil, permsSkipRS)

	recSkipRS := httptest.NewRecorder()
	s.handleGPUsWorkspace(recSkipRS, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "skip-rs"}))
	if recSkipRS.Code != http.StatusOK {
		t.Fatalf("skip-rs status = %d: %s", recSkipRS.Code, recSkipRS.Body.String())
	}
	var respSkipRS GPUWorkspaceResponse
	if err := json.Unmarshal(recSkipRS.Body.Bytes(), &respSkipRS); err != nil {
		t.Fatalf("decode respSkipRS: %v", err)
	}
	if len(respSkipRS.Attention) != 2 {
		t.Fatalf("skip-rs reader must keep both Pods separate when ReplicaSet hop is denied, got %+v", respSkipRS.Attention)
	}
	skipRSIDs := map[string]bool{}
	for _, item := range respSkipRS.Attention {
		if item.Kind != "Pod" || !strings.HasPrefix(item.ID, "redacted:") {
			t.Errorf("skip-rs reader must receive Pod subject with opaque redacted ID, got %+v", item)
		}
		if skipRSIDs[item.ID] {
			t.Errorf("skip-rs rows must not share an ID across hidden Deployment: %+v", respSkipRS.Attention)
		}
		skipRSIDs[item.ID] = true
	}

	// Regression: rebound RBAC identities use the shared Issues discriminator so
	// equivalent single-cause reasons (ErrImagePull + ImagePullBackOff) on sibling
	// Pods under a readable ReplicaSet fold into ONE issue, while two distinct
	// fingerprints (e.g. two MissingConfigMap targets) remain separate across
	// Attention, Workloads, and React keys.
	imgA := issues.Issue{
		Kind:      "Pod",
		Namespace: "ml",
		Name:      "llm-rs-1-a",
		Owner:     issues.Ref{Group: "apps", Kind: "ReplicaSet", Namespace: "ml", Name: "llm-rs-1"},
		Category:  issuesapi.CategoryImagePullFailed,
		Reason:    "ErrImagePull",
	}
	issues.RebindIdentity(&imgA)
	imgB := issues.Issue{
		Kind:      "Pod",
		Namespace: "ml",
		Name:      "llm-rs-1-b",
		Owner:     issues.Ref{Group: "apps", Kind: "ReplicaSet", Namespace: "ml", Name: "llm-rs-1"},
		Category:  issuesapi.CategoryImagePullFailed,
		Reason:    "ImagePullBackOff",
	}
	issues.RebindIdentity(&imgB)
	if imgA.ID != imgB.ID {
		t.Fatalf("equivalent single-cause reasons under same authorized ReplicaSet must share rebound ID: %q vs %q", imgA.ID, imgB.ID)
	}
	cmA := issues.Issue{
		Kind:        "Pod",
		Namespace:   "ml",
		Name:        p1.Name,
		Owner:       issues.Ref{Group: "apps", Kind: "ReplicaSet", Namespace: "ml", Name: "llm-rs-1"},
		Category:    issuesapi.CategoryMissingConfigRef,
		Reason:      "MissingConfigMap",
		Fingerprint: "fp-cm-1",
	}
	issues.RebindIdentity(&cmA)
	cmB := cmA
	cmB.Fingerprint = "fp-cm-2"
	issues.RebindIdentity(&cmB)
	redactedA := "redacted:" + cmA.ID
	redactedB := "redacted:" + cmB.ID
	if redactedA == redactedB {
		t.Fatalf("distinct fingerprints must produce distinct rebound IDs: %q", redactedA)
	}
	snapDistinct := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{p1},
		podsState:  accelerators.SourceFull,
		issues: []accelerators.AttentionInput{
			{
				Item:           accelerators.AttentionItem{ID: redactedA, Severity: "warning", Reason: "MissingConfigMap", Title: "Missing ConfigMap", Kind: "Pod", Namespace: "ml", Name: p1.Name},
				GroupKey:       accelerators.SubjectKey("apps", "ReplicaSet", "ml", "llm-rs-1"),
				OwnerKind:      "ReplicaSet",
				OwnerGroup:     "apps",
				OwnerNamespace: "ml",
				OwnerName:      "llm-rs-1",
			},
			{
				Item:           accelerators.AttentionItem{ID: redactedB, Severity: "warning", Reason: "MissingConfigMap", Title: "Missing ConfigMap", Kind: "Pod", Namespace: "ml", Name: p1.Name},
				GroupKey:       accelerators.SubjectKey("apps", "ReplicaSet", "ml", "llm-rs-1"),
				OwnerKind:      "ReplicaSet",
				OwnerGroup:     "apps",
				OwnerNamespace: "ml",
				OwnerName:      "llm-rs-1",
			},
		},
	}
	snapDistinct.model = accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      snapDistinct.nodes,
		NodesState: accelerators.SourceFull,
		Pods:       snapDistinct.pods,
		PodsState:  accelerators.SourceFull,
		Issues:     snapDistinct.issues,
	})
	if len(snapDistinct.model.Attention) != 2 {
		t.Fatalf("distinct rebound redacted issues must both survive in Attention, got %+v", snapDistinct.model.Attention)
	}
	wlDistinct := aggregateGPUWorkloads(snapDistinct, map[string]GPUWorkloadRef{
		"ml/" + p1.Name: {Kind: "ReplicaSet", Group: "apps", Namespace: "ml", Name: "llm-rs-1"},
	}, nil)
	if len(wlDistinct) != 1 || len(wlDistinct[0].Issues) != 2 {
		t.Fatalf("distinct rebound redacted issues must both survive in Workloads, got %+v", wlDistinct)
	}

	// Regression: two distinct shared resource keys with identical display unit
	// labels in the same holder must be disambiguated by resource key.
	sharedNodeA := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "shared-key-a",
			Labels: map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing"},
		},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8"),
			},
		},
	}
	sharedNodeB := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-key-b"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("8"),
			},
		},
	}
	sharedPodA := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "multi-share-a", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "shared-key-a",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("2")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	sharedPodB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "multi-share-b", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "shared-key-b",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("3")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu.shared"): resource.MustParse("3")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	sharedSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{sharedNodeA, sharedNodeB},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{sharedPodA, sharedPodB},
		podsState:  accelerators.SourceFull,
	}
	sharedSnap.model = accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      sharedSnap.nodes,
		NodesState: accelerators.SourceFull,
		Pods:       sharedSnap.pods,
		PodsState:  accelerators.SourceFull,
	})
	sharedHolders := computeGPUOverviewHolders(sharedSnap, map[string]GPUWorkloadRef{
		"ml/multi-share-a": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "multi-share"},
		"ml/multi-share-b": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "multi-share"},
	}, nil, false)
	if len(sharedHolders.ByWorkload) != 1 || len(sharedHolders.ByWorkload[0].OtherUnits) != 2 {
		t.Fatalf("expected 2 separate OtherUnits entries for two shared resource keys, got %+v", sharedHolders.ByWorkload)
	}
	u0, u1 := sharedHolders.ByWorkload[0].OtherUnits[0].UnitLabel, sharedHolders.ByWorkload[0].OtherUnits[1].UnitLabel
	if u0 == u1 || !strings.Contains(u0, "nvidia.com/gpu") || !strings.Contains(u1, "nvidia.com/gpu.shared") {
		t.Errorf("expected identical otherUnits labels disambiguated by resource key, got %q and %q", u0, u1)
	}

	// Regression: shared DRA claim consumed by Pods on conflicting hardware
	// classes must leave ClassID and Product unset instead of picking arbitrarily.
	claimName := "shared-dra-claim"
	draPodA := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "dra-a", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "dra-node-a",
			ResourceClaims: []corev1.PodResourceClaim{
				{Name: "gpu", ResourceClaimName: &claimName},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	draPodB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "dra-b", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "dra-node-b",
			ResourceClaims: []corev1.PodResourceClaim{
				{Name: "gpu", ResourceClaimName: &claimName},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	draConflictSnap := &gpuClusterSnapshot{
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{draPodA, draPodB},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/shared-dra-claim": "gpu.nvidia.com"},
		model: accelerators.WorkspaceModel{
			Classes: []accelerators.AcceleratorClass{
				{ID: "cls-h100", Product: "NVIDIA H100 80GB"},
				{ID: "cls-l4", Product: "NVIDIA L4"},
			},
			NodeClassByKey: map[string]string{
				"dra-node-a\x00dra:gpu.nvidia.com": "cls-h100",
				"dra-node-b\x00dra:gpu.nvidia.com": "cls-l4",
			},
		},
	}
	draRows := aggregateGPUWorkloads(draConflictSnap, map[string]GPUWorkloadRef{
		"ml/dra-a": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "dra-app"},
		"ml/dra-b": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "dra-app"},
	}, nil)
	if len(draRows) != 1 || len(draRows[0].Requests) != 1 {
		t.Fatalf("expected 1 workload row with 1 deduplicated DRA claim entry, got %+v", draRows)
	}
	if draRows[0].Requests[0].ClassID != "" || draRows[0].Requests[0].Product != "" {
		t.Errorf("conflicting shared DRA claim classes must leave ClassID and Product unset, got %+v", draRows[0].Requests[0])
	}

	// Regression: a faulted GPU Node whose device plugin removed nvidia.com/gpu
	// from both Capacity and Allocatable while still hosting a bound GPU Pod must
	// still surface its Node NotReady finding in Needs attention.
	lostKeyNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-lost-plugin"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{
				Type:    corev1.NodeReady,
				Status:  corev1.ConditionFalse,
				Reason:  "KubeletNotReady",
				Message: "device plugin crashed",
			}},
		},
	}
	boundOnLostNode := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "bound-on-lost", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "gpu-lost-plugin",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	seedGPUsTestCluster(t, []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		lostKeyNode,
		boundOnLostNode,
	}, nil)
	recLost := httptest.NewRecorder()
	s.handleGPUsWorkspace(recLost, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if recLost.Code != http.StatusOK {
		t.Fatalf("lost-plugin workspace status = %d: %s", recLost.Code, recLost.Body.String())
	}
	var respLost GPUWorkspaceResponse
	if err := json.Unmarshal(recLost.Body.Bytes(), &respLost); err != nil {
		t.Fatalf("decode respLost: %v", err)
	}
	foundNodeIssue := false
	for _, item := range respLost.Attention {
		if item.Kind == "Node" && item.Name == "gpu-lost-plugin" {
			foundNodeIssue = true
			break
		}
	}
	if !foundNodeIssue {
		t.Errorf("expected NotReady issue for faulted GPU node gpu-lost-plugin whose GPU key vanished, got attention=%+v", respLost.Attention)
	}

	// Regression: DRA-backed extended-resource Pod must never inflate holder GPUs
	// and must report the backing DRA claim when readable.
	draExtNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "dra-ext-node"}}
	draExtPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "dra-ext-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "dra-ext-node",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ExtendedResourceClaimStatus: &corev1.PodExtendedResourceClaimStatus{
				ResourceClaimName: "dra-ext-claim",
				RequestMappings: []corev1.ContainerExtendedResourceRequest{
					{ContainerName: "c", ResourceName: "nvidia.com/gpu", RequestName: "req-0"},
				},
			},
		},
	}
	draExtSnap := &gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{draExtPod},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/dra-ext-claim": "gpu.nvidia.com"},
	}
	draExtSnap.model = accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      draExtSnap.nodes,
		NodesState: accelerators.SourceFull,
		Pods:       draExtSnap.pods,
		PodsState:  accelerators.SourceFull,
	})
	draExtHolders := computeGPUOverviewHolders(draExtSnap, map[string]GPUWorkloadRef{
		"ml/dra-ext-pod": {Kind: "Pod", Namespace: "ml", Name: "dra-ext-pod"},
	}, nil, false)
	if len(draExtHolders.ByWorkload) != 1 || draExtHolders.ByWorkload[0].GPUs != 0 || len(draExtHolders.ByWorkload[0].OtherUnits) != 1 || draExtHolders.ByWorkload[0].OtherUnits[0].Unit != accelerators.UnitDRAClaim {
		t.Errorf("DRA-backed extended-resource Pod must report 1 DRA claim in OtherUnits with GPUs=0, got %+v", draExtHolders.ByWorkload)
	}

	// Regression: an unrelated visible explicit DRA claim on the same Pod must
	// NOT suppress a DRA-backed extended request whose implicit claim is absent.
	explicitClaim := "explicit-dra-claim"
	mixedDRAPod := draExtPod.DeepCopy()
	mixedDRAPod.Name = "dra-mixed-pod"
	mixedDRAPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
		{Name: "explicit", ResourceClaimName: &explicitClaim},
	}
	mixedDRAPod.Status.ExtendedResourceClaimStatus.ResourceClaimName = "missing-implicit-claim"
	mixedDRASnap := &gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{mixedDRAPod},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/explicit-dra-claim": "gpu.nvidia.com"},
	}
	mixedDRASnap.model = accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      mixedDRASnap.nodes,
		NodesState: accelerators.SourceFull,
		Pods:       mixedDRASnap.pods,
		PodsState:  accelerators.SourceFull,
	})
	mixedHolders := computeGPUOverviewHolders(mixedDRASnap, map[string]GPUWorkloadRef{
		"ml/dra-mixed-pod": {Kind: "Pod", Namespace: "ml", Name: "dra-mixed-pod"},
	}, nil, false)
	if len(mixedHolders.ByWorkload) != 1 || len(mixedHolders.ByWorkload[0].OtherUnits) != 2 {
		t.Errorf("unrelated explicit DRA claim must not suppress DRA-backed extended request when implicit claim is absent; got %+v", mixedHolders.ByWorkload)
	}
	mixedWLs := aggregateGPUWorkloads(mixedDRASnap, map[string]GPUWorkloadRef{
		"ml/dra-mixed-pod": {Kind: "Pod", Namespace: "ml", Name: "dra-mixed-pod"},
	}, nil)
	if len(mixedWLs) != 1 || len(mixedWLs[0].Requests) != 2 {
		t.Errorf("workloads must keep both explicit DRA claim and unresolved DRA-backed extended request; got %+v", mixedWLs)
	}

	// Regression: unresolved DRA-backed extended request and ordinary unbound
	// request for the same resource under one workload must stay distinct and
	// produce identical output regardless of Pod slice order.
	unboundExtPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "unbound-ext-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}
	rootsOrder := map[string]GPUWorkloadRef{
		"ml/dra-ext-pod":     {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "rollout"},
		"ml/unbound-ext-pod": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "rollout"},
	}
	snapOrderA := &gpuClusterSnapshot{nodes: []*corev1.Node{draExtNode}, nodesState: accelerators.SourceFull, pods: []*corev1.Pod{draExtPod, unboundExtPod}, podsState: accelerators.SourceFull}
	snapOrderB := &gpuClusterSnapshot{nodes: []*corev1.Node{draExtNode}, nodesState: accelerators.SourceFull, pods: []*corev1.Pod{unboundExtPod, draExtPod}, podsState: accelerators.SourceFull}
	rowsA := aggregateGPUWorkloads(snapOrderA, rootsOrder, nil)
	rowsB := aggregateGPUWorkloads(snapOrderB, rootsOrder, nil)
	if len(rowsA) != 1 || len(rowsB) != 1 || len(rowsA[0].Requests) != 2 || len(rowsB[0].Requests) != 2 ||
		rowsA[0].Requests[0].Sharing != rowsB[0].Requests[0].Sharing ||
		rowsA[0].Requests[1].Sharing != rowsB[0].Requests[1].Sharing {
		t.Errorf("DRA-backed vs unbound extended requests must stay separate and order-independent: A=%+v B=%+v", rowsA, rowsB)
	}
	unitLabels := map[string]bool{}
	for _, r := range rowsA[0].Requests {
		unitLabels[r.UnitLabel] = true
	}
	if !unitLabels["nvidia.com/gpu (DRA)"] || !unitLabels["nvidia.com/gpu"] {
		t.Errorf("mixed rollout must render distinct labels for DRA-backed vs ordinary extended requests, got %+v", rowsA[0].Requests)
	}

	// Regression: an L4 DRA claim from a pool-scoped slice on a node that also
	// advertises a node-local H100 slice must resolve to L4 (never H100).
	h100NodeSlice := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "slice-h100-node"},
		"spec": map[string]any{
			"driver":   "gpu.nvidia.com",
			"nodeName": "gpu-h100-1",
			"pool":     map[string]any{"name": "gpu-h100-1", "generation": int64(1), "resourceSliceCount": int64(1)},
			"devices":  []any{map[string]any{"name": "h100-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA H100"}}}}},
		},
	}}
	l4PoolSlice := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "slice-l4-pool"},
		"spec": map[string]any{
			"driver":  "gpu.nvidia.com",
			"pool":    map[string]any{"name": "l4-pool", "generation": int64(1), "resourceSliceCount": int64(1)},
			"devices": []any{map[string]any{"name": "l4-0", "basic": map[string]any{"attributes": map[string]any{"productName": map[string]any{"string": "NVIDIA L4"}}}}},
		},
	}}
	l4PoolClaimName := "l4-pool-claim"
	l4PoolClaim := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceClaim",
		"metadata":   map[string]any{"name": l4PoolClaimName, "namespace": "ml"},
		"status": map[string]any{
			"allocation": map[string]any{
				"devices": map[string]any{
					"results": []any{map[string]any{"driver": "gpu.nvidia.com", "pool": "l4-pool", "device": "l4-0"}},
				},
			},
		},
	}}
	l4PoolPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "l4-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName:       "gpu-h100-1",
			ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &l4PoolClaimName}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	l4WorkloadModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:               []*corev1.Node{draExtNode},
		NodesState:          accelerators.SourceFull,
		Pods:                []*corev1.Pod{l4PoolPod},
		PodsState:           accelerators.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{h100NodeSlice, l4PoolSlice},
		ResourceSlicesState: accelerators.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{l4PoolClaim},
		ResourceClaimsState: accelerators.SourceFull,
	})
	l4Rows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{l4PoolPod},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: accelerators.GPUClaimDrivers([]*unstructured.Unstructured{l4PoolClaim}),
		model:           l4WorkloadModel,
	}, map[string]GPUWorkloadRef{"ml/l4-pod": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "l4-app"}}, nil)
	if len(l4Rows) != 1 || len(l4Rows[0].Requests) != 1 || l4Rows[0].Requests[0].Product != "NVIDIA L4" {
		t.Errorf("pool-scoped L4 claim on H100 node must attribute to NVIDIA L4 (never H100), got %+v", l4Rows)
	}

	// Regression: a bound DRA claim whose class attribution is unresolved
	// (e.g. missing slice) must NOT match an unrelated class from the same driver
	// in workloadMatchesClass, whereas a pending unallocated claim SHOULD match.
	unresolvedBoundClaimName := "missing-slice-claim"
	unresolvedBoundClaim := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceClaim",
		"metadata":   map[string]any{"name": unresolvedBoundClaimName, "namespace": "ml"},
		"status": map[string]any{
			"allocation": map[string]any{
				"devices": map[string]any{
					"results": []any{map[string]any{"driver": "gpu.nvidia.com", "pool": "missing-pool", "device": "gpu-9"}},
				},
			},
		},
	}}
	unresolvedBoundPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "bound-unres-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName:       "gpu-h100-1",
			ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &unresolvedBoundClaimName}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	pendingUnresPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pending-unres-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &unresolvedBoundClaimName}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}
	unresModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:               []*corev1.Node{draExtNode},
		NodesState:          accelerators.SourceFull,
		Pods:                []*corev1.Pod{unresolvedBoundPod, pendingUnresPod},
		PodsState:           accelerators.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{h100NodeSlice},
		ResourceSlicesState: accelerators.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{unresolvedBoundClaim},
		ResourceClaimsState: accelerators.SourceFull,
	})
	unresRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      accelerators.SourceFull,
		pods:            []*corev1.Pod{unresolvedBoundPod, pendingUnresPod},
		podsState:       accelerators.SourceFull,
		gpuClaimDrivers: accelerators.GPUClaimDrivers([]*unstructured.Unstructured{unresolvedBoundClaim}),
		model:           unresModel,
	}, map[string]GPUWorkloadRef{
		"ml/bound-unres-pod":   {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "bound-only"},
		"ml/pending-unres-pod": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "pending-only"},
	}, nil)
	h100ClassID := unresModel.Classes[0].ID
	for _, row := range unresRows {
		matched := workloadMatchesClass(row, h100ClassID, "dra:gpu.nvidia.com")
		if row.Ref.Name == "bound-only" && matched {
			t.Errorf("bound unresolved DRA claim must NOT match unrelated class %q via resource-key fallback", h100ClassID)
		}
		if row.Ref.Name == "pending-only" && matched {
			t.Errorf("already-allocated DRA claim with missing slice must NOT falsely match unrelated class %q even while Pod is Pending", h100ClassID)
		}
	}

	// Regression: with Nodes and claims denied, Holders must keep unresolved
	// DRA-backed extended requests separate from ordinary device-plugin requests
	// instead of merging them into one summed quantity.
	pluginDeniedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "plugin-denied-pod", Namespace: "ml"},
		Spec: corev1.PodSpec{
			NodeName: "hidden-node-2",
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
					Limits:   corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")},
				},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	draDeniedPod := draExtPod.DeepCopy()
	draDeniedPod.Name = "dra-denied-pod"
	draDeniedPod.Spec.Containers[0].Resources.Requests[corev1.ResourceName("nvidia.com/gpu")] = resource.MustParse("2")
	draDeniedPod.Spec.Containers[0].Resources.Limits[corev1.ResourceName("nvidia.com/gpu")] = resource.MustParse("2")
	deniedMixedSnap := &gpuClusterSnapshot{
		nodesState: accelerators.SourceDenied,
		pods:       []*corev1.Pod{draDeniedPod, pluginDeniedPod},
		podsState:  accelerators.SourceFull,
	}
	deniedMixedHolders := computeGPUOverviewHolders(deniedMixedSnap, map[string]GPUWorkloadRef{
		"ml/dra-denied-pod":    {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "mixed-src"},
		"ml/plugin-denied-pod": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "mixed-src"},
	}, nil, true)
	if len(deniedMixedHolders.ByWorkload) != 1 || len(deniedMixedHolders.ByWorkload[0].OtherUnits) != 2 ||
		len(deniedMixedHolders.ByNamespace) != 1 || len(deniedMixedHolders.ByNamespace[0].OtherUnits) != 2 {
		t.Fatalf("denied-node DRA-backed and device-plugin requests must stay separate in workload and namespace holders, got %+v", deniedMixedHolders)
	}

	// Regression: on a mixed cluster (confirmed exclusive GPUs + unconfirmed
	// SharingUnknown GPU units), 64 unconfirmed GPU units must stay in OtherUnits
	// and never outrank or plot on the same bar scale as 8 confirmed exclusive GPUs.
	exclNode := gpuTestNode("excl-gpu-node", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB", "nvidia.com/gpu.replicas": "1"}, map[string]string{"nvidia.com/gpu": "8"}, true)
	unconfirmedNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "unconfirmed-gpu-node"},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("64")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("64")},
		},
	}
	exclPod := gpuTestPod("team-excl", "excl-0", "excl-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "8"}, nil)
	unconfPod := gpuTestPod("team-unconf", "unconf-0", "unconfirmed-gpu-node", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "64"}, nil)
	mixedExclSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{exclNode, unconfirmedNode},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{unconfPod, exclPod},
		podsState:  accelerators.SourceFull,
		model: accelerators.BuildWorkspace(accelerators.WorkspaceInput{
			Nodes:      []*corev1.Node{exclNode, unconfirmedNode},
			NodesState: accelerators.SourceFull,
			Pods:       []*corev1.Pod{unconfPod, exclPod},
			PodsState:  accelerators.SourceFull,
		}),
	}
	mixedExclHolders := computeGPUOverviewHolders(mixedExclSnap, map[string]GPUWorkloadRef{
		"team-excl/excl-0":     {Kind: "Deployment", Group: "apps", Namespace: "team-excl", Name: "excl-app"},
		"team-unconf/unconf-0": {Kind: "Deployment", Group: "apps", Namespace: "team-unconf", Name: "unconf-app"},
	}, nil, false)
	if len(mixedExclHolders.ByWorkload) != 2 ||
		mixedExclHolders.ByWorkload[0].Ref.Name != "excl-app" ||
		mixedExclHolders.ByWorkload[0].GPUs != 8 ||
		mixedExclHolders.ByWorkload[1].Ref.Name != "unconf-app" ||
		mixedExclHolders.ByWorkload[1].GPUs != 0 ||
		len(mixedExclHolders.ByWorkload[1].OtherUnits) != 1 ||
		mixedExclHolders.ByWorkload[1].OtherUnits[0].Quantity != 64 {
		t.Errorf("confirmed exclusive 8-GPU holder must rank on GPU bar scale ahead of 64 unconfirmed GPU units in OtherUnits, got %+v", mixedExclHolders.ByWorkload)
	}
}

func TestGPUsWorkspaceIncompleteDRAPoolAndMIGNodeAttention(t *testing.T) {
	// 1. Incomplete DRA publication (1 of 2 slices observed, shared-counter only,
	// no devices yet): ?view=sidebar stays discovered=true so the rail item does
	// not vanish mid-rollout, while Overview reports coverage.resourceSlices=syncing
	// (rendering "Loading GPU inventory" rather than "No GPUs detected").
	counterSlice := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceSlice",
		"metadata":   map[string]any{"name": "slice-counters-1"},
		"spec": map[string]any{
			"driver":   "gpu.nvidia.com",
			"nodeName": "gpu-dra-rolling",
			"pool":     map[string]any{"name": "gpu-dra-rolling", "generation": int64(2), "resourceSliceCount": int64(2)},
		},
	}}
	if !accelerators.ParseDRASlices([]*unstructured.Unstructured{counterSlice}).Incomplete {
		t.Fatalf("expected incomplete DRA pool for 1-of-2 counter slice")
	}
	syncModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		NodesState:          accelerators.SourceFull,
		PodsState:           accelerators.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{counterSlice},
		ResourceSlicesState: accelerators.SourceSyncing,
		SkipDevices:         true,
	})
	if syncModel.Discovered {
		t.Errorf("counter-only incomplete DRA pool with no devices must keep Discovered=false so UI shows Loading instead of empty classes")
	}

	// 2. Idle, faulted MIG-only DRA node must be included in CurrentDRAGPUNodeNames
	// so loadGPUAttentionIssues prefiltering never drops its NodeNotReady finding.
	migNode := gpuTestNode("gpu-mig-dra-faulted", nil, nil, false)
	migSlice := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceSlice",
		"metadata":   map[string]any{"name": "slice-mig-faulted"},
		"spec": map[string]any{
			"driver":   "gpu.nvidia.com",
			"nodeName": "gpu-mig-dra-faulted",
			"pool":     map[string]any{"name": "gpu-mig-dra-faulted", "generation": int64(1), "resourceSliceCount": int64(1)},
			"devices": []any{
				map[string]any{
					"name":  "mig-0",
					"basic": map[string]any{"attributes": map[string]any{"type": map[string]any{"string": "mig"}}},
				},
			},
		},
	}}
	draNodes := accelerators.ParseDRASlices([]*unstructured.Unstructured{migSlice}).NodeNames
	if len(draNodes) != 1 || draNodes[0] != "gpu-mig-dra-faulted" {
		t.Fatalf("expected MIG-only DRA node in ParseDRASlices().NodeNames, got %v", draNodes)
	}
	migFaultModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:               []*corev1.Node{migNode},
		NodesState:          accelerators.SourceFull,
		PodsState:           accelerators.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{migSlice},
		ResourceSlicesState: accelerators.SourceFull,
		Issues: []accelerators.AttentionInput{{
			Item: accelerators.AttentionItem{
				ID:       "node-notready-mig",
				Severity: "critical",
				Reason:   "NodeNotReady",
				Title:    "Node gpu-mig-dra-faulted is NotReady",
				Kind:     "Node",
				Name:     "gpu-mig-dra-faulted",
			},
		}},
	})
	if migFaultModel.AttentionTotal != 1 || migFaultModel.DeviceAttentionCount != 1 {
		t.Errorf("idle faulted MIG-only DRA node must surface its NodeNotReady finding, got total=%d device=%d", migFaultModel.AttentionTotal, migFaultModel.DeviceAttentionCount)
	}

	// 3. Denied-node unsuffixed MIG profiles must retain their distinct resource
	// keys in Workloads UnitLabel rather than collapsing to generic "units".
	mig1Pod := gpuTestPod("ml", "mig-1", "hidden-n", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.5gb": "1"}, nil)
	mig3Pod := gpuTestPod("ml", "mig-3", "hidden-n", corev1.PodRunning, map[string]string{"nvidia.com/mig-3g.20gb": "1"}, nil)
	deniedMIGModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		NodesState: accelerators.SourceDenied,
		Pods:       []*corev1.Pod{mig1Pod, mig3Pod},
		PodsState:  accelerators.SourceFull,
	})
	deniedMIGRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodesState: accelerators.SourceDenied,
		pods:       []*corev1.Pod{mig1Pod, mig3Pod},
		podsState:  accelerators.SourceFull,
		model:      deniedMIGModel,
	}, map[string]GPUWorkloadRef{
		"ml/mig-1": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "mig-app"},
		"ml/mig-3": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "mig-app"},
	}, nil)
	if len(deniedMIGRows) != 1 || len(deniedMIGRows[0].Requests) != 2 {
		t.Fatalf("expected 2 distinct MIG request entries under denied Nodes, got %+v", deniedMIGRows)
	}
	labels := map[string]bool{}
	for _, req := range deniedMIGRows[0].Requests {
		labels[req.UnitLabel] = true
	}
	if !labels["nvidia.com/mig-1g.5gb"] || !labels["nvidia.com/mig-3g.20gb"] {
		t.Errorf("denied-node unsuffixed MIG requests must preserve resource keys as UnitLabel, got %+v", deniedMIGRows[0].Requests)
	}

	// 4. Unconfirmed-sharing bound GPU node and unbound unsuffixed MIG pod must
	// emit neutral unit labels ("GPU units" and resource key) in Workloads, and
	// every request entry must carry a unique deterministic ID.
	unlabeledGPUNode := gpuTestNode("unlabeled-gpu", nil, map[string]string{"nvidia.com/gpu": "4"}, true)
	boundUnlabeledPod := gpuTestPod("ml", "u-bound", "unlabeled-gpu", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "2"}, nil)
	unboundMIGPod := gpuTestPod("ml", "u-mig", "", corev1.PodPending, map[string]string{"nvidia.com/mig-1g.5gb": "1"}, nil)
	neutralModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      []*corev1.Node{unlabeledGPUNode},
		NodesState: accelerators.SourceFull,
		Pods:       []*corev1.Pod{boundUnlabeledPod, unboundMIGPod},
		PodsState:  accelerators.SourceFull,
	})
	neutralRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:      []*corev1.Node{unlabeledGPUNode},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{boundUnlabeledPod, unboundMIGPod},
		podsState:  accelerators.SourceFull,
		model:      neutralModel,
	}, map[string]GPUWorkloadRef{
		"ml/u-bound": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "neutral-app"},
		"ml/u-mig":   {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "neutral-app"},
	}, nil)
	if len(neutralRows) != 1 || len(neutralRows[0].Requests) != 2 {
		t.Fatalf("expected 2 request entries, got %+v", neutralRows)
	}
	seenIDs := map[string]bool{}
	seenLabels := map[string]bool{}
	for _, req := range neutralRows[0].Requests {
		if req.ID == "" || seenIDs[req.ID] {
			t.Errorf("expected unique non-empty request entry ID, got %+v", neutralRows[0].Requests)
		}
		seenIDs[req.ID] = true
		seenLabels[req.UnitLabel] = true
	}
	if !seenLabels["GPU units"] || !seenLabels["nvidia.com/mig-1g.5gb"] {
		t.Errorf("expected neutral 'GPU units' and 'nvidia.com/mig-1g.5gb' labels in Workloads, got %+v", neutralRows[0].Requests)
	}

	// 5. Bound Pod referencing a deleted/absent Node must keep identical neutral
	// resource-key units across Overview classes, Devices, Workloads, and Holders.
	orphanMIGPod := gpuTestPod("ml", "orphan-mig", "deleted-node-1", corev1.PodRunning, map[string]string{"nvidia.com/mig-1g.5gb": "1"}, nil)
	orphanModel := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      []*corev1.Node{},
		NodesState: accelerators.SourceFull,
		Pods:       []*corev1.Pod{orphanMIGPod},
		PodsState:  accelerators.SourceFull,
	})
	orphanSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{},
		nodesState: accelerators.SourceFull,
		pods:       []*corev1.Pod{orphanMIGPod},
		podsState:  accelerators.SourceFull,
		model:      orphanModel,
	}
	orphanRoots := map[string]GPUWorkloadRef{
		"ml/orphan-mig": {Kind: "Deployment", Group: "apps", Namespace: "ml", Name: "orphan-app"},
	}
	orphanWorkloads := aggregateGPUWorkloads(orphanSnap, orphanRoots, nil)
	orphanHolders := computeGPUOverviewHolders(orphanSnap, orphanRoots, nil, false)
	if len(orphanWorkloads) != 1 || len(orphanWorkloads[0].Requests) != 1 ||
		orphanWorkloads[0].Requests[0].Unit != accelerators.UnitUnknown ||
		orphanWorkloads[0].Requests[0].UnitLabel != "nvidia.com/mig-1g.5gb" {
		t.Errorf("missing-node unsuffixed MIG Workloads entry must stay neutral, got %+v", orphanWorkloads)
	}
	if orphanHolders == nil || len(orphanHolders.ByWorkload) != 1 || len(orphanHolders.ByWorkload[0].OtherUnits) != 1 ||
		orphanHolders.ByWorkload[0].OtherUnits[0].Unit != accelerators.UnitUnknown ||
		orphanHolders.ByWorkload[0].OtherUnits[0].UnitLabel != "nvidia.com/mig-1g.5gb" {
		t.Errorf("missing-node unsuffixed MIG Holders entry must match Workloads neutral unit, got %+v", orphanHolders)
	}
}

func TestGPUsWorkspaceTPUOnlyDiscoveryAndPendingDRAHoldersCertainty(t *testing.T) {
	// 1. TPU-only cluster (no GPU evidence): direct /api/gpus/devices and
	// /api/gpus/workloads must report Discovered=false with empty items and
	// consistent total=0, visibleTotal=0.
	tpuNode := gpuTestNode("tpu-node-1", nil, map[string]string{"google.com/tpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	tpuPod := gpuTestPod("ml", "tpu-job-0", "tpu-node-1", corev1.PodRunning, map[string]string{"google.com/tpu": "4"}, nil)
	seedGPUsTestCluster(t, []runtime.Object{tpuNode, mlNS, tpuPod}, nil)

	s := newTestServer(t)
	devRec := httptest.NewRecorder()
	s.handleGPUsDevices(devRec, httptest.NewRequest(http.MethodGet, "/api/gpus/devices", nil))
	if devRec.Code != http.StatusOK {
		t.Fatalf("tpu-only devices status = %d: %s", devRec.Code, devRec.Body.String())
	}
	var devResp GPUDevicesResponse
	if err := json.Unmarshal(devRec.Body.Bytes(), &devResp); err != nil {
		t.Fatalf("decode devices: %v", err)
	}
	if devResp.Discovered || devResp.Total != 0 || len(devResp.Items) != 0 {
		t.Errorf("TPU-only cluster must report discovered=false and 0 devices, got %+v", devResp)
	}

	wlRec := httptest.NewRecorder()
	s.handleGPUsWorkloads(wlRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	if wlRec.Code != http.StatusOK {
		t.Fatalf("tpu-only workloads status = %d: %s", wlRec.Code, wlRec.Body.String())
	}
	var wlResp GPUWorkloadsResponse
	if err := json.Unmarshal(wlRec.Body.Bytes(), &wlResp); err != nil {
		t.Fatalf("decode workloads: %v", err)
	}
	if wlResp.Discovered || wlResp.Total != 0 || wlResp.VisibleTotal != 0 || len(wlResp.Items) != 0 {
		t.Errorf("TPU-only cluster must report discovered=false and total=0/visibleTotal=0, got %+v", wlResp)
	}

	// 2. Unbound pending Pod with an unresolved DRA claim must mark
	// WorkloadsInScope.LowerBound=true WITHOUT making fully readable bound
	// Holders look partial (Holders.LowerBound must stay false).
	gpuNode := gpuTestNode("gpu-1", map[string]string{
		"nvidia.com/gpu.product":  "NVIDIA-H100-80GB",
		"nvidia.com/gpu.count":    "8",
		"nvidia.com/gpu.replicas": "1",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
	boundPod := gpuTestPod("ml", "trainer-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"}, nil)
	pendingDRAPod := gpuTestPod("ml", "pending-dra-0", "", corev1.PodPending, nil, nil)
	pendingDRAPod.Spec.ResourceClaims = []corev1.PodResourceClaim{
		{Name: "gpu", ResourceClaimName: ptrString("unallocated-claim")},
	}
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, boundPod, pendingDRAPod}, nil)

	s2 := newTestServer(t)
	wsRec := httptest.NewRecorder()
	s2.handleGPUsWorkspace(wsRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if wsRec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", wsRec.Code, wsRec.Body.String())
	}
	var wsResp GPUWorkspaceResponse
	if err := json.Unmarshal(wsRec.Body.Bytes(), &wsResp); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	if wsResp.WorkloadsInScope == nil || !wsResp.WorkloadsInScope.LowerBound {
		t.Errorf("pending unresolved DRA pod must keep WorkloadsInScope.LowerBound=true, got %+v", wsResp.WorkloadsInScope)
	}
	if wsResp.Holders == nil || wsResp.Holders.LowerBound {
		t.Errorf("pending unresolved DRA pod must NOT make fully readable bound Holders lower-bound, got %+v", wsResp.Holders)
	}

	// 3. Two generated GPU Jobs in the same JobSeries (same canonical Radar Issue
	// ID) must fold into ONE Overview attention row matching /issues 1:1.
	ctrlTrue := true
	jobA := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train-job-bcdfg"}}
	jobB := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train-job-hjklm"}}
	podA := gpuTestPod("ml", "train-job-bcdfg-p1", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"}, &metav1.OwnerReference{
		APIVersion: "batch/v1", Kind: "Job", Name: "train-job-bcdfg", Controller: &ctrlTrue,
	})
	podA.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/1 nodes are available: 1 Insufficient nvidia.com/gpu."}}
	podB := gpuTestPod("ml", "train-job-hjklm-p1", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "1"}, &metav1.OwnerReference{
		APIVersion: "batch/v1", Kind: "Job", Name: "train-job-hjklm", Controller: &ctrlTrue,
	})
	podB.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/1 nodes are available: 1 Insufficient nvidia.com/gpu."}}
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, jobA, jobB, podA, podB}, nil)

	s3 := newTestServer(t)
	seriesRec := httptest.NewRecorder()
	s3.handleGPUsWorkspace(seriesRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if seriesRec.Code != http.StatusOK {
		t.Fatalf("job-series workspace status = %d: %s", seriesRec.Code, seriesRec.Body.String())
	}
	var seriesResp GPUWorkspaceResponse
	if err := json.Unmarshal(seriesRec.Body.Bytes(), &seriesResp); err != nil {
		t.Fatalf("decode job-series workspace: %v", err)
	}
	if seriesResp.AttentionTotal != 1 || len(seriesResp.Attention) != 1 || seriesResp.Attention[0].AffectedCount != 2 {
		t.Errorf("two generated GPU Jobs in the same JobSeries must fold into 1 Overview attention row with affectedCount=2, got total=%d attention=%+v",
			seriesResp.AttentionTotal, seriesResp.Attention)
	}

	// 4. Workloads and Overview holders must classify bound non-NVIDIA GPU keys
	// (amd.com/gpu, gpu.intel.com/xe) identically when Nodes are denied.
	amdPod := gpuTestPod("ml", "amd-train-0", "amd-node-1", corev1.PodRunning, map[string]string{"amd.com/gpu": "2"}, nil)
	intelPod := gpuTestPod("ml", "intel-train-0", "intel-node-1", corev1.PodRunning, map[string]string{"gpu.intel.com/xe": "1"}, nil)
	seedGPUsTestCluster(t, []runtime.Object{mlNS, amdPod, intelPod}, nil)

	s4 := newAuthServer(auth.Config{Mode: "proxy"})
	permsNoNodes := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsNoNodes.SetCanI("list", "", "nodes", "", false)
	permsNoNodes.SetCanI("list", "", "pods", "", false)
	permsNoNodes.SetCanI("list", "", "pods", "ml", true)
	permsNoNodes.SetCanI("get", "", "pods", "ml", true)
	s4.seedUserPerms("ml-dev", nil, permsNoNodes)

	wsDeniedRec := httptest.NewRecorder()
	s4.handleGPUsWorkspace(wsDeniedRec, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "ml-dev"}))
	if wsDeniedRec.Code != http.StatusOK {
		t.Fatalf("denied-nodes workspace status = %d: %s", wsDeniedRec.Code, wsDeniedRec.Body.String())
	}
	var wsDeniedResp GPUWorkspaceResponse
	if err := json.Unmarshal(wsDeniedRec.Body.Bytes(), &wsDeniedResp); err != nil {
		t.Fatalf("decode denied-nodes workspace: %v", err)
	}
	wlDeniedRec := httptest.NewRecorder()
	s4.handleGPUsWorkloads(wlDeniedRec, requestWithUser(http.MethodGet, "/api/gpus/workloads", &auth.User{Username: "ml-dev"}))
	if wlDeniedRec.Code != http.StatusOK {
		t.Fatalf("denied-nodes workloads status = %d: %s", wlDeniedRec.Code, wlDeniedRec.Body.String())
	}
	var wlDeniedResp GPUWorkloadsResponse
	if err := json.Unmarshal(wlDeniedRec.Body.Bytes(), &wlDeniedResp); err != nil {
		t.Fatalf("decode denied-nodes workloads: %v", err)
	}
	wlLabels := map[string]accelerators.Unit{}
	for _, item := range wlDeniedResp.Items {
		for _, req := range item.Requests {
			wlLabels[req.UnitLabel] = req.Unit
		}
	}
	holderLabels := map[string]accelerators.Unit{}
	if wsDeniedResp.Holders != nil {
		for _, row := range wsDeniedResp.Holders.ByWorkload {
			for _, u := range row.OtherUnits {
				holderLabels[u.UnitLabel] = u.Unit
			}
		}
	}
	for _, key := range []string{"amd.com/gpu", "gpu.intel.com/xe"} {
		if wlLabels[key] != accelerators.UnitUnknown || holderLabels[key] != accelerators.UnitUnknown {
			t.Errorf("Workloads and Overview holders must both classify node-denied %q as UnitUnknown with key label, got workloads=%v holders=%v",
				key, wlLabels, holderLabels)
		}
	}

	// 5. CapacityDemandAccessible must be false when Karpenter NodePools are
	// installed and denied to the caller, and true when NodePools are allowed.
	karpenterKind := k8s.APIResource{Group: "karpenter.sh", Version: "v1", Kind: "NodePool", Name: "nodepools", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}}
	nodePoolObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "karpenter.sh/v1",
		"kind":       "NodePool",
		"metadata":   map[string]any{"name": "gpu-pool"},
	}}
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, boundPod}, []k8s.APIResource{karpenterKind}, nodePoolObj)
	prevConnStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(prevConnStatus) })
	prevClient := k8s.SetTestClient(&kubernetes.Clientset{})
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	s5 := newAuthServer(auth.Config{Mode: "proxy"})
	permsKarpDenied := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsKarpDenied.SetCanI("list", "", "nodes", "", true)
	permsKarpDenied.SetCanI("get", "", "nodes", "", true)
	permsKarpDenied.SetCanI("list", "", "pods", "", false)
	permsKarpDenied.SetCanI("list", "", "pods", "ml", true)
	permsKarpDenied.SetCanI("get", "", "pods", "ml", true)
	permsKarpDenied.SetCanI("list", "karpenter.sh", "nodepools", "", false)
	s5.seedUserPerms("karp-denied", nil, permsKarpDenied)

	karpDeniedRec := httptest.NewRecorder()
	s5.handleGPUsWorkspace(karpDeniedRec, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-denied"}))
	if karpDeniedRec.Code != http.StatusOK {
		t.Fatalf("karpenter-denied workspace status = %d: %s", karpDeniedRec.Code, karpDeniedRec.Body.String())
	}
	var karpDeniedResp GPUWorkspaceResponse
	if err := json.Unmarshal(karpDeniedRec.Body.Bytes(), &karpDeniedResp); err != nil {
		t.Fatalf("decode karpenter-denied workspace: %v", err)
	}
	if karpDeniedResp.CapacityDemandAccessible {
		t.Errorf("CapacityDemandAccessible must be false when Karpenter NodePools list is denied, got true")
	}

	permsKarpAllowed := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsKarpAllowed.SetCanI("list", "", "nodes", "", true)
	permsKarpAllowed.SetCanI("get", "", "nodes", "", true)
	permsKarpAllowed.SetCanI("list", "", "pods", "", false)
	permsKarpAllowed.SetCanI("list", "", "pods", "ml", true)
	permsKarpAllowed.SetCanI("get", "", "pods", "ml", true)
	permsKarpAllowed.SetCanI("list", "karpenter.sh", "nodepools", "", true)
	s5.seedUserPerms("karp-allowed", nil, permsKarpAllowed)

	karpAllowedRec := httptest.NewRecorder()
	s5.handleGPUsWorkspace(karpAllowedRec, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-allowed"}))
	var karpAllowedResp GPUWorkspaceResponse
	if err := json.Unmarshal(karpAllowedRec.Body.Bytes(), &karpAllowedResp); err != nil {
		t.Fatalf("decode karpenter-allowed workspace: %v", err)
	}
	if !karpAllowedResp.CapacityDemandAccessible {
		t.Errorf("CapacityDemandAccessible must be true when Nodes and Karpenter NodePools are readable, got false")
	}

	// Without Karpenter NodePools installed, CapacityDemandAccessible must be false
	// so pending-pod CTAs route to /capacity Overview instead of "Karpenter not detected".
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, boundPod}, nil)
	noKarpRec := httptest.NewRecorder()
	s5.handleGPUsWorkspace(noKarpRec, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-allowed"}))
	var noKarpResp GPUWorkspaceResponse
	if err := json.Unmarshal(noKarpRec.Body.Bytes(), &noKarpResp); err != nil {
		t.Fatalf("decode no-karpenter workspace: %v", err)
	}
	if noKarpResp.CapacityDemandAccessible {
		t.Errorf("CapacityDemandAccessible must be false when Karpenter NodePools CRD is absent, got true")
	}

	// 6. Bound Pod referencing a missing/unallocated DRA ResourceClaim must mark
	// Holders.LowerBound=true for its namespace, while a positively non-GPU
	// allocated claim keeps Holders.LowerBound=false.
	claimKind := k8s.APIResource{Group: "resource.k8s.io", Version: "v1", Kind: "ResourceClaim", Name: "resourceclaims", Namespaced: true, Verbs: []string{"get", "list", "watch"}}
	sliceKind := k8s.APIResource{Group: "resource.k8s.io", Version: "v1", Kind: "ResourceSlice", Name: "resourceslices", Namespaced: false, Verbs: []string{"get", "list", "watch"}}
	otherNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}}
	boundLagDRAPod := gpuTestPod("ml", "bound-dra-lag-0", "gpu-1", corev1.PodRunning, nil, nil)
	boundLagDRAPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptrString("lagging-claim")}}
	boundNonGPUPod := gpuTestPod("other", "bound-nic-0", "gpu-1", corev1.PodRunning, nil, nil)
	boundNonGPUPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "nic", ResourceClaimName: ptrString("nic-claim")}}
	nonGPUClaimObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceClaim",
		"metadata":   map[string]any{"name": "nic-claim", "namespace": "other"},
		"status": map[string]any{
			"allocation": map[string]any{
				"devices": map[string]any{
					"results": []any{map[string]any{"driver": "network.example.com", "pool": "p1", "device": "nic-0"}},
				},
			},
		},
	}}
	draSliceObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "resource.k8s.io/v1",
		"kind":       "ResourceSlice",
		"metadata":   map[string]any{"name": "slice-pool-a"},
		"spec": map[string]any{
			"driver": "gpu.nvidia.com",
			"pool":   map[string]any{"name": "pool-a", "generation": int64(1), "resourceSliceCount": int64(1)},
			"devices": []any{
				map[string]any{
					"name":       "gpu-0",
					"attributes": map[string]any{"type": map[string]any{"string": "gpu"}, "productName": map[string]any{"string": "NVIDIA H100"}},
				},
			},
		},
	}}
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, otherNS, boundPod, boundLagDRAPod, boundNonGPUPod}, []k8s.APIResource{claimKind, sliceKind}, nonGPUClaimObj, draSliceObj)

	s6 := newTestServer(t)
	mlLagRec := httptest.NewRecorder()
	s6.handleGPUsWorkspace(mlLagRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=ml", nil))
	var mlLagResp GPUWorkspaceResponse
	if err := json.Unmarshal(mlLagRec.Body.Bytes(), &mlLagResp); err != nil {
		t.Fatalf("decode ml lag workspace: %v", err)
	}
	if mlLagResp.Holders == nil || !mlLagResp.Holders.LowerBound {
		t.Errorf("bound Pod with unresolved DRA claim in ml must set Holders.LowerBound=true, got %+v", mlLagResp.Holders)
	}
	otherRec := httptest.NewRecorder()
	s6.handleGPUsWorkspace(otherRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=other", nil))
	var otherResp GPUWorkspaceResponse
	if err := json.Unmarshal(otherRec.Body.Bytes(), &otherResp); err != nil {
		t.Fatalf("decode other workspace: %v", err)
	}
	if otherResp.Holders == nil || otherResp.Holders.LowerBound {
		t.Errorf("bound Pod with positively allocated non-GPU claim in other must keep Holders.LowerBound=false, got %+v", otherResp.Holders)
	}

	// 7. Devices response must expose SliceName on DRA rows and SliceReadOnly
	// when the caller can list but not get resource.k8s.io/resourceslices.
	s7 := newAuthServer(auth.Config{Mode: "proxy"})
	permsSliceRO := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	permsSliceRO.SetCanI("list", "", "nodes", "", true)
	permsSliceRO.SetCanI("get", "", "nodes", "", true)
	permsSliceRO.SetCanI("list", "", "pods", "", false)
	permsSliceRO.SetCanI("list", "", "pods", "ml", true)
	permsSliceRO.SetCanI("list", "resource.k8s.io", "resourceslices", "", true)
	permsSliceRO.SetCanI("get", "resource.k8s.io", "resourceslices", "", false)
	permsSliceRO.SetCanI("list", "resource.k8s.io", "resourceclaims", "", false)
	permsSliceRO.SetCanI("list", "resource.k8s.io", "resourceclaims", "ml", true)
	s7.seedUserPerms("slice-ro", nil, permsSliceRO)
	devSliceRec := httptest.NewRecorder()
	s7.handleGPUsDevices(devSliceRec, requestWithUser(http.MethodGet, "/api/gpus/devices?q=slice-pool-a", &auth.User{Username: "slice-ro"}))
	if devSliceRec.Code != http.StatusOK {
		t.Fatalf("slice-ro devices status = %d: %s", devSliceRec.Code, devSliceRec.Body.String())
	}
	var devSliceResp GPUDevicesResponse
	if err := json.Unmarshal(devSliceRec.Body.Bytes(), &devSliceResp); err != nil {
		t.Fatalf("decode slice-ro devices: %v", err)
	}
	if !devSliceResp.SliceReadOnly || len(devSliceResp.Items) != 1 || devSliceResp.Items[0].SliceName != "slice-pool-a" {
		t.Errorf("Devices must expose SliceName, search by SliceName, and set SliceReadOnly=true when get resourceslices is denied, got %+v", devSliceResp)
	}
}

type blockingRelayTransport struct {
	blockCh chan struct{}
}

func (b *blockingRelayTransport) Do(ctx context.Context, _, _ string, _ url.Values) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.blockCh:
		return []byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`), nil
	}
}

func (b *blockingRelayTransport) Address() string { return "https://hub.example/relay" }

func TestGPUPrometheusStatusRelayTimeoutWithStaleOutageReportsUnknown(t *testing.T) {
	client := prometheuspkg.NewClient(nil, nil, "relay-timeout-test", nil, false, nil)
	t.Cleanup(func() { client.Close() })

	blockCh := make(chan struct{})
	t.Cleanup(func() { close(blockCh) })
	tr := &blockingRelayTransport{blockCh: blockCh}
	err := client.EnableRelay(prometheuspkg.RelayConfig{
		Key:      "relay-timeout-key",
		Endpoint: "https://hub.example/api/agent/metrics/openobserve",
		Address:  "Radar Hub relay",
		Source: prom.MetricsSource{
			Kind:        "openobserve",
			Via:         "hub",
			Unavailable: true,
		},
		NewTransport: func(_ time.Duration, _ int64) prom.Transport { return tr },
	})
	if err != nil {
		t.Fatalf("EnableRelay: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	got := gpuPrometheusStatusForClient(ctx, client)
	if got.State != "unknown" {
		t.Errorf("timed-out relay health check with stale unavailable state must report 'unknown', got %+v", got)
	}
}

func TestComputeGPUOverviewHoldersTracksOmittedNonExclusive(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gpu-1",
			Labels: map[string]string{
				"nvidia.com/gpu.product": "NVIDIA-H100-80GB",
				"nvidia.com/gpu.count":   "32",
			},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("32"), "nvidia.com/mig-1g.10gb": resource.MustParse("7")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("32"), "nvidia.com/mig-1g.10gb": resource.MustParse("7")},
		},
	}
	var pods []*corev1.Pod
	roots := map[string]GPUWorkloadRef{}
	// 9 exclusive-GPU workloads in 9 namespaces + 2 MIG-only workloads in 2 other namespaces.
	for i := 0; i < 9; i++ {
		ns := "team-" + string(rune('a'+i))
		name := "trainer-" + string(rune('a'+i))
		pods = append(pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: corev1.PodSpec{
				NodeName: "gpu-1",
				Containers: []corev1.Container{{
					Name: "c",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")},
						Limits:   corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")},
					},
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
		roots[ns+"/"+name] = GPUWorkloadRef{Kind: "Deployment", Group: "apps", Namespace: ns, Name: name}
	}
	for i := 0; i < 2; i++ {
		ns := "mig-" + string(rune('a'+i))
		name := "infer-" + string(rune('a'+i))
		pods = append(pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: corev1.PodSpec{
				NodeName: "gpu-1",
				Containers: []corev1.Container{{
					Name: "c",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("1")},
						Limits:   corev1.ResourceList{"nvidia.com/mig-1g.10gb": resource.MustParse("1")},
					},
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
		roots[ns+"/"+name] = GPUWorkloadRef{Kind: "Deployment", Group: "apps", Namespace: ns, Name: name}
	}

	model := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: accelerators.SourceFull,
		Pods:       pods,
		PodsState:  accelerators.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: accelerators.SourceFull,
		pods:       pods,
		podsState:  accelerators.SourceFull,
		model:      model,
	}

	holders := computeGPUOverviewHolders(snap, roots, nil, false)
	if len(holders.ByWorkload) != 8 || holders.TotalWorkloads != 11 || holders.OmittedNonExclusiveWorkloads != 2 {
		t.Errorf("expected 8 shown, 11 total, 2 omitted non-exclusive workloads; got len=%d total=%d omitted=%d",
			len(holders.ByWorkload), holders.TotalWorkloads, holders.OmittedNonExclusiveWorkloads)
	}
	if len(holders.ByNamespace) != 8 || holders.TotalNamespaces != 11 || holders.OmittedNonExclusiveNamespaces != 2 {
		t.Errorf("expected 8 shown, 11 total, 2 omitted non-exclusive namespaces; got len=%d total=%d omitted=%d",
			len(holders.ByNamespace), holders.TotalNamespaces, holders.OmittedNonExclusiveNamespaces)
	}
}

func TestComputeGPUOverviewHoldersRunningSince(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gpu-1",
			Labels: map[string]string{
				"nvidia.com/gpu.product": "NVIDIA-H100-80GB",
				"nvidia.com/gpu.count":   "8",
			},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")},
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")},
		},
	}
	tEarliest := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	tLater := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	tPendingEarlier := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

	makeTimedPod := func(ns, name string, phase corev1.PodPhase, start *time.Time) *corev1.Pod {
		p := gpuTestPod(ns, name, "gpu-1", phase, map[string]string{"nvidia.com/gpu": "2"}, nil)
		if start != nil {
			mt := metav1.NewTime(*start)
			p.Status.StartTime = &mt
		}
		return p
	}
	pods := []*corev1.Pod{
		makeTimedPod("ml", "train-0", corev1.PodRunning, &tLater),
		makeTimedPod("ml", "train-1", corev1.PodRunning, &tEarliest),
		makeTimedPod("ml", "train-2", corev1.PodPending, &tPendingEarlier), // bound but not Running; must not contribute
		makeTimedPod("eval", "eval-0", corev1.PodPending, &tPendingEarlier),
	}
	roots := map[string]GPUWorkloadRef{
		"ml/train-0":  {Kind: "StatefulSet", Group: "apps", Namespace: "ml", Name: "train"},
		"ml/train-1":  {Kind: "StatefulSet", Group: "apps", Namespace: "ml", Name: "train"},
		"ml/train-2":  {Kind: "StatefulSet", Group: "apps", Namespace: "ml", Name: "train"},
		"eval/eval-0": {Kind: "Job", Group: "batch", Namespace: "eval", Name: "eval"},
	}

	model := accelerators.BuildWorkspace(accelerators.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: accelerators.SourceFull,
		Pods:       pods,
		PodsState:  accelerators.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: accelerators.SourceFull,
		pods:       pods,
		podsState:  accelerators.SourceFull,
		model:      model,
	}

	holders := computeGPUOverviewHolders(snap, roots, nil, false)
	if len(holders.ByWorkload) != 2 || holders.ByWorkload[0].RunningSince == nil || !holders.ByWorkload[0].RunningSince.Equal(tEarliest) {
		t.Fatalf("train RunningSince = %v, want %v", holders.ByWorkload[0].RunningSince, tEarliest)
	}
	if holders.ByWorkload[1].RunningSince != nil {
		t.Errorf("pending-only bound workload must omit RunningSince, got %v", holders.ByWorkload[1].RunningSince)
	}
	if len(holders.ByNamespace) != 2 || holders.ByNamespace[0].RunningSince == nil || !holders.ByNamespace[0].RunningSince.Equal(tEarliest) {
		t.Fatalf("ml namespace RunningSince = %v, want %v", holders.ByNamespace[0].RunningSince, tEarliest)
	}
	if holders.ByNamespace[1].RunningSince != nil {
		t.Errorf("eval pending-only namespace must omit RunningSince, got %v", holders.ByNamespace[1].RunningSince)
	}
}

func TestGPUsWorkspaceStackRBACAndEmptySlice(t *testing.T) {
	node := gpuTestNode("gpu-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-H100-80GB",
		"nvidia.com/gpu.count":   "8",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
	gpuOpNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "gpu-operator"}}
	kubeSysNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}}
	driverDS := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "gpu-operator", Name: "nvidia-driver-daemonset"},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 4, NumberReady: 4},
	}
	pluginDS := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "nvidia-device-plugin-daemonset"},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 4, NumberReady: 3},
	}

	seedGPUsTestCluster(t, []runtime.Object{node, gpuOpNS, kubeSysNS, driverDS, pluginDS}, nil)

	s := newAuthServer(auth.Config{Mode: "proxy"})

	// 1. Full list+get access: returns both components with readOnly=false.
	fullPerms := &auth.UserPermissions{AllowedNamespaces: []string{"gpu-operator", "kube-system"}}
	fullPerms.SetCanI("list", "", "nodes", "", true)
	fullPerms.SetCanI("get", "", "nodes", "", true)
	fullPerms.SetCanI("list", "", "pods", "", true)
	fullPerms.SetCanI("list", "apps", "daemonsets", "", true)
	fullPerms.SetCanI("get", "apps", "daemonsets", "", true)
	s.seedUserPerms("full-user", nil, fullPerms)

	recFull := httptest.NewRecorder()
	s.handleGPUsWorkspace(recFull, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "full-user"}))
	if recFull.Code != http.StatusOK {
		t.Fatalf("full status = %d: %s", recFull.Code, recFull.Body.String())
	}
	var respFull GPUWorkspaceResponse
	if err := json.Unmarshal(recFull.Body.Bytes(), &respFull); err != nil {
		t.Fatalf("decode full: %v", err)
	}
	if respFull.Coverage["daemonSets"].State != integration.KindCoverageFull {
		t.Errorf("full coverage.daemonSets = %+v, want full", respFull.Coverage["daemonSets"])
	}
	if respFull.Stack == nil || len(*respFull.Stack) != 2 {
		t.Fatalf("full stack = %+v, want 2 components", respFull.Stack)
	}
	if (*respFull.Stack)[0].Key != "driver" || (*respFull.Stack)[0].DaemonSets[0].ReadOnly {
		t.Errorf("expected readable driver component, got %+v", (*respFull.Stack)[0])
	}
	if (*respFull.Stack)[1].Key != "devicePlugin" || (*respFull.Stack)[1].Ready != 3 || (*respFull.Stack)[1].Desired != 4 {
		t.Errorf("expected degraded devicePlugin 3/4, got %+v", (*respFull.Stack)[1])
	}

	// 2. Partial namespace access + list-only (no get): returns only readable namespace with readOnly=true.
	partialPerms := &auth.UserPermissions{AllowedNamespaces: []string{"gpu-operator"}}
	partialPerms.SetCanI("list", "", "nodes", "", true)
	partialPerms.SetCanI("list", "", "pods", "", true)
	partialPerms.SetCanI("list", "apps", "daemonsets", "", false)
	partialPerms.SetCanI("list", "apps", "daemonsets", "gpu-operator", true)
	partialPerms.SetCanI("list", "apps", "daemonsets", "kube-system", false)
	partialPerms.SetCanI("get", "apps", "daemonsets", "", false)
	partialPerms.SetCanI("get", "apps", "daemonsets", "gpu-operator", false)
	s.seedUserPerms("partial-user", nil, partialPerms)

	recPartial := httptest.NewRecorder()
	s.handleGPUsWorkspace(recPartial, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "partial-user"}))
	var respPartial GPUWorkspaceResponse
	if err := json.Unmarshal(recPartial.Body.Bytes(), &respPartial); err != nil {
		t.Fatalf("decode partial: %v", err)
	}
	if respPartial.Coverage["daemonSets"].State != integration.KindCoveragePartial {
		t.Errorf("partial coverage.daemonSets = %+v, want partial", respPartial.Coverage["daemonSets"])
	}
	if respPartial.Stack == nil || len(*respPartial.Stack) != 1 || (*respPartial.Stack)[0].Key != "driver" {
		t.Fatalf("partial stack = %+v, want only driver", respPartial.Stack)
	}
	if !(*respPartial.Stack)[0].DaemonSets[0].ReadOnly {
		t.Errorf("expected list-only DaemonSet ref to set readOnly=true, got %+v", (*respPartial.Stack)[0].DaemonSets[0])
	}

	// 3. Denied DaemonSets: coverage=denied and stack omitted on wire (nil).
	deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"gpu-operator"}}
	deniedPerms.SetCanI("list", "", "nodes", "", true)
	deniedPerms.SetCanI("list", "", "pods", "", true)
	deniedPerms.SetCanI("list", "apps", "daemonsets", "", false)
	deniedPerms.SetCanI("list", "apps", "daemonsets", "gpu-operator", false)
	deniedPerms.SetCanI("list", "apps", "daemonsets", "kube-system", false)
	s.seedUserPerms("denied-ds-user", nil, deniedPerms)

	recDenied := httptest.NewRecorder()
	s.handleGPUsWorkspace(recDenied, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "denied-ds-user"}))
	var respDenied GPUWorkspaceResponse
	if err := json.Unmarshal(recDenied.Body.Bytes(), &respDenied); err != nil {
		t.Fatalf("decode denied: %v", err)
	}
	if respDenied.Coverage["daemonSets"].State != integration.KindCoverageDenied {
		t.Errorf("denied coverage.daemonSets = %+v, want denied", respDenied.Coverage["daemonSets"])
	}
	if respDenied.Stack != nil || strings.Contains(recDenied.Body.String(), `"stack"`) {
		t.Errorf("denied stack must be nil/omitted, got %+v", respDenied.Stack)
	}

	// 4. Readable cluster with zero recognized GPU DaemonSets: encodes explicit empty "stack":[].
	seedGPUsTestCluster(t, []runtime.Object{node, kubeSysNS}, nil)
	recEmpty := httptest.NewRecorder()
	s.handleGPUsWorkspace(recEmpty, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "full-user"}))
	var respEmpty GPUWorkspaceResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &respEmpty); err != nil {
		t.Fatalf("decode empty: %v", err)
	}
	if respEmpty.Stack == nil || len(*respEmpty.Stack) != 0 || !strings.Contains(recEmpty.Body.String(), `"stack":[]`) {
		t.Errorf("readable cluster with no recognized GPU DaemonSets must return empty stack [], got %s", recEmpty.Body.String())
	}
}

func ptrString(s string) *string { return &s }
