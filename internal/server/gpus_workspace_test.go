package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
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
					Resources: corev1.ResourceRequirements{Limits: rl},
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
	if resp.WorkloadsInScope.Total != 0 || resp.WorkloadsInScope.ClusterTotal != 1 {
		t.Errorf("expected workloadsInScope total=0 clusterTotal=1, got %+v", resp.WorkloadsInScope)
	}
	if !resp.CapacityAccessible || resp.Waiting.LinkTarget != "capacity" {
		t.Errorf("expected capacityAccessible=true and linkTarget=capacity, got %v / %q", resp.CapacityAccessible, resp.Waiting.LinkTarget)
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
	if resp.CapacityAccessible || resp.Waiting.LinkTarget != "workloads" {
		t.Errorf("expected capacityAccessible=false and linkTarget=workloads, got %v / %q", resp.CapacityAccessible, resp.Waiting.LinkTarget)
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
	if page1.Total != 2 || page1.ClusterTotal != 2 || len(page1.Items) != 1 || !page1.HasMore {
		t.Fatalf("unexpected page1: total=%d cluster=%d items=%d hasMore=%v", page1.Total, page1.ClusterTotal, len(page1.Items), page1.HasMore)
	}

	// Filter to namespace ml: Deployment vllm should aggregate both pods once (4 GPUs total).
	reqML := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=ml", nil)
	recML := httptest.NewRecorder()
	s.handleGPUsWorkloads(recML, reqML)
	var respML GPUWorkloadsResponse
	if err := json.Unmarshal(recML.Body.Bytes(), &respML); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if respML.Total != 1 || respML.ClusterTotal != 2 {
		t.Fatalf("expected total=1 clusterTotal=2 for ns=ml, got total=%d cluster=%d", respML.Total, respML.ClusterTotal)
	}
	row := respML.Items[0]
	if row.Ref.Kind != "Deployment" || row.Ref.Name != "vllm" || row.PodCount != 2 || len(row.Requests) != 1 || row.Requests[0].Quantity != 4 {
		t.Errorf("expected Deployment vllm with 2 pods and 4 GPUs, got %+v", row)
	}

	// Empty namespace filter: total=0, clusterTotal=2.
	reqEmpty := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=payments", nil)
	recEmpty := httptest.NewRecorder()
	s.handleGPUsWorkloads(recEmpty, reqEmpty)
	var respEmpty GPUWorkloadsResponse
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &respEmpty); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if respEmpty.Total != 0 || respEmpty.ClusterTotal != 2 {
		t.Errorf("expected total=0 clusterTotal=2 for empty ns, got total=%d cluster=%d", respEmpty.Total, respEmpty.ClusterTotal)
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
