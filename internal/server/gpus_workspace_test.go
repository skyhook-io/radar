package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/k8score"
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
	if !resp.CapacityAccessible {
		t.Errorf("expected capacityAccessible=true")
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
	if resp.CapacityAccessible {
		t.Errorf("expected capacityAccessible=false when list nodes denied")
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

	// Dedicated sidebar DTO omits full-view fields (no classes:null, no telemetry:"").
	recSidebar := httptest.NewRecorder()
	s.handleGPUsWorkspace(recSidebar, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?view=sidebar", nil))
	if recSidebar.Code != http.StatusOK {
		t.Fatalf("sidebar status = %d: %s", recSidebar.Code, recSidebar.Body.String())
	}
	var sidebarRaw map[string]json.RawMessage
	if err := json.Unmarshal(recSidebar.Body.Bytes(), &sidebarRaw); err != nil {
		t.Fatalf("decode sidebar raw: %v", err)
	}
	for _, forbidden := range []string{"classes", "attention", "attentionTotal", "deviceAttentionCount", "workloadAttentionCount", "telemetry", "workloadsInScope", "coverage", "discoverySources"} {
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

func TestGPUsWorkloadsNamesKueueWorkloadOwnedByRoot(t *testing.T) {
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	podA := gpuTestPod("ml", "train-a-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	podB := gpuTestPod("ml", "train-b-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	podC := gpuTestPod("ml", "train-c-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	podD := gpuTestPod("ml", "train-d-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	kueueWL := func(name, ownerKind, ownerName string, finished bool) *unstructured.Unstructured {
		obj := map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta1",
			"kind":       "Workload",
			"metadata": map[string]any{
				"namespace": "ml",
				"name":      name,
				"uid":       "wl-" + name,
				"ownerReferences": []any{map[string]any{
					"apiVersion": "batch/v1", "kind": ownerKind, "name": ownerName, "uid": "uid-" + ownerName, "controller": true,
				}},
			},
		}
		if finished {
			obj["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Finished", "status": "True"}}}
		}
		return &unstructured.Unstructured{Object: obj}
	}
	snap := &gpuClusterSnapshot{
		pods: []*corev1.Pod{podA, podB, podC, podD},
		kueueWorkloads: []*unstructured.Unstructured{
			kueueWL("job-train-a-1", "Job", "train-a", false),
			kueueWL("job-train-b-old", "Job", "train-b", true),
			kueueWL("job-train-c-1", "Job", "train-c", false),
			kueueWL("job-train-c-2", "Job", "train-c", false),
			kueueWL("job-train-d-old", "Job", "train-d", false),
		},
		model: accelerators.BuildWorkspace(accelerators.WorkspaceInput{
			Nodes: []*corev1.Node{node}, NodesState: accelerators.SourceFull,
			Pods: []*corev1.Pod{podA, podB, podC, podD}, PodsState: accelerators.SourceFull,
		}),
	}
	roots := map[string]GPUWorkloadRef{
		"ml/train-a-0": {Kind: "Job", Group: "batch", Namespace: "ml", Name: "train-a", uid: "uid-train-a"},
		"ml/train-b-0": {Kind: "Job", Group: "batch", Namespace: "ml", Name: "train-b", uid: "uid-train-b"},
		"ml/train-c-0": {Kind: "Job", Group: "batch", Namespace: "ml", Name: "train-c", uid: "uid-train-c"},
		// Recreated under the same name: the old Job's Workload isn't this one's.
		"ml/train-d-0": {Kind: "Job", Group: "batch", Namespace: "ml", Name: "train-d", uid: "uid-train-d-new"},
	}
	got := map[string]string{}
	for _, row := range aggregateGPUWorkloads(snap, roots, nil) {
		got[row.Ref.Name] = row.KueueWorkload + "/" + string(row.KueueWorkloadUID)
		if want := "uid-" + row.Ref.Name; row.Ref.Name != "train-d" && string(row.UID) != want {
			t.Errorf("%s: uid = %q, want %q", row.Ref.Name, row.UID, want)
		}
	}
	want := map[string]string{"train-a": "job-train-a-1/wl-job-train-a-1", "train-b": "/", "train-c": "/", "train-d": "/"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kueueWorkload by root = %v, want %v (finished, ambiguous and predecessor Workloads are not named)", got, want)
	}
}

func TestGPUsWorkloadsKueueWorkloadFollowsCallerListAccess(t *testing.T) {
	controller := true
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train", UID: "uid-job-train"}}
	pod := gpuTestPod("ml", "train-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"},
		&metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: "train", UID: "uid-job-train", Controller: &controller})
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	wl := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta1",
		"kind":       "Workload",
		"metadata": map[string]any{
			"namespace": "ml",
			"name":      "job-train-abc",
			"uid":       "uid-wl-train",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "batch/v1", "kind": "Job", "name": "train", "uid": "uid-job-train", "controller": true,
			}},
		},
	}}
	dynKinds := []k8s.APIResource{
		{Group: "kueue.x-k8s.io", Version: "v1beta1", Name: "workloads", Kind: "Workload", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
	}
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, job, pod}, dynKinds, wl)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	kueueFor := func(user string, canListWorkloads bool) string {
		t.Helper()
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		perms.SetCanI("list", "", "nodes", "", true)
		perms.SetCanI("list", "", "pods", "ml", true)
		perms.SetCanI("get", "", "pods", "ml", true)
		perms.SetCanI("get", "batch", "jobs", "ml", true)
		perms.SetCanI("list", "kueue.x-k8s.io", "workloads", "", false)
		perms.SetCanI("list", "kueue.x-k8s.io", "workloads", "ml", canListWorkloads)
		s.seedUserPerms(user, nil, perms)
		rec := httptest.NewRecorder()
		s.handleGPUsWorkloads(rec, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: user}))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d: %s", user, rec.Code, rec.Body.String())
		}
		var resp GPUWorkloadsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", user, err)
		}
		if len(resp.Items) != 1 || resp.Items[0].Ref.Kind != "Job" {
			t.Fatalf("%s: expected one Job row, got %+v", user, resp.Items)
		}
		item := resp.Items[0]
		if item.UID != "uid-job-train" {
			t.Errorf("%s: uid = %q, want the Job's uid", user, item.UID)
		}
		if item.KueueWorkload == "" {
			return ""
		}
		return item.KueueWorkload + "/" + string(item.KueueWorkloadUID)
	}

	if got := kueueFor("kueue-reader", true); got != "job-train-abc/uid-wl-train" {
		t.Errorf("caller who can list Workloads: kueueWorkload = %q, want job-train-abc/uid-wl-train", got)
	}
	if got := kueueFor("no-kueue", false); got != "" {
		t.Errorf("caller who can't list Workloads must not learn one exists, got kueueWorkload = %q", got)
	}
}
