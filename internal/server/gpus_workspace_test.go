package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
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
	"github.com/skyhook-io/radar/internal/gpus"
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
	resp := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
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
	resp, body := getGPUsJSONRaw[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=payments", nil))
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
	if err := json.Unmarshal(body, &raw); err != nil {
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

	// MUST NEVER return 403 when list nodes is denied.
	resp := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "alice"}))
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
	page1 := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?limit=1&offset=0", nil))
	if page1.Total != 2 || page1.VisibleTotal != 2 || len(page1.Items) != 1 || !page1.HasMore {
		t.Fatalf("unexpected page1: total=%d visible=%d items=%d hasMore=%v", page1.Total, page1.VisibleTotal, len(page1.Items), page1.HasMore)
	}

	// Filter to namespace ml: Deployment vllm should aggregate both pods once (4 GPUs total).
	respML := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=ml", nil))
	if respML.Total != 1 || respML.VisibleTotal != 2 {
		t.Fatalf("expected total=1 visibleTotal=2 for ns=ml, got total=%d visible=%d", respML.Total, respML.VisibleTotal)
	}
	row := respML.Items[0]
	if row.Ref.Kind != "Deployment" || row.Ref.Name != "vllm" || row.PodCount != 2 || len(row.Requests) != 1 || row.Requests[0].Quantity != 4 {
		t.Errorf("expected Deployment vllm with 2 pods and 4 GPUs, got %+v", row)
	}

	// Empty namespace filter: total=0, visibleTotal=2.
	respEmpty := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?namespaces=payments", nil))
	if respEmpty.Total != 0 || respEmpty.VisibleTotal != 2 {
		t.Errorf("expected total=0 visibleTotal=2 for empty ns, got total=%d visible=%d", respEmpty.Total, respEmpty.VisibleTotal)
	}
}

func TestGPUsDevicesSearchAndPagination(t *testing.T) {
	n1 := gpuTestNode("gpu-a100-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100", "nvidia.com/gpu.count": "8"}, map[string]string{"nvidia.com/gpu": "8"}, true)
	n2 := gpuTestNode("gpu-l4-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, false)
	seedGPUsTestCluster(t, []runtime.Object{n1, n2}, nil)

	s := newTestServer(t)
	resp := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, "/api/gpus/devices?q=l4", nil))
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].NodeName != "gpu-l4-1" {
		t.Fatalf("expected 1 device matching l4, got %+v", resp)
	}
}

func TestGPUsDevicesNodeUIDOnlyWhenNodesReadable(t *testing.T) {
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "4"}, map[string]string{"nvidia.com/gpu": "4"}, true)
	node.UID = "uid-gpu-1"
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	pod := gpuTestPod("ml", "train-0", "gpu-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"}, nil)
	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, pod}, nil)

	s := newAuthServer(auth.Config{Mode: "proxy"})
	readable := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	readable.SetCanI("list", "", "nodes", "", true)
	readable.SetCanI("get", "", "nodes", "", true)
	readable.SetCanI("list", "", "pods", "", true)
	s.seedUserPerms("ops", nil, readable)
	denied := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	denied.SetCanI("list", "", "nodes", "", false)
	denied.SetCanI("list", "", "pods", "", false)
	denied.SetCanI("list", "", "pods", "ml", true)
	s.seedUserPerms("dev", nil, denied)

	resp, raw := getGPUsJSONRaw[GPUDevicesResponse](t, s.handleGPUsDevices, requestWithUser(http.MethodGet, "/api/gpus/devices", &auth.User{Username: "ops"}))
	if len(resp.Items) != 1 || resp.Items[0].NodeUID != "uid-gpu-1" || !strings.Contains(string(raw), `"nodeUid":"uid-gpu-1"`) {
		t.Fatalf("readable node row must carry nodeUid, got %s", raw)
	}
	resp, raw = getGPUsJSONRaw[GPUDevicesResponse](t, s.handleGPUsDevices, requestWithUser(http.MethodGet, "/api/gpus/devices", &auth.User{Username: "dev"}))
	if len(resp.Items) != 1 || strings.Contains(string(raw), "nodeUid") {
		t.Fatalf("nodes-denied row must omit nodeUid, got %s", raw)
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

	resp1 := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "pod-reader"}))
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

	resp2 := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "rs-reader"}))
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

	resp3 := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads?namespaces=ml", &auth.User{Username: "deploy-reader"}))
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

	// Dedicated sidebar DTO carries only {context, discovered, presence} and omits full-view fields.
	sidebar, sidebarBody := getGPUsJSONRaw[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?view=sidebar", nil))
	var sidebarRaw map[string]json.RawMessage
	if err := json.Unmarshal(sidebarBody, &sidebarRaw); err != nil {
		t.Fatalf("decode sidebar raw: %v", err)
	}
	if len(sidebarRaw) != 3 {
		t.Errorf("sidebar DTO must contain exactly 3 keys (context, discovered, presence), got %s", string(sidebarBody))
	}
	for _, forbidden := range []string{"classes", "attention", "attentionTotal", "deviceAttentionCount", "workloadAttentionCount", "prometheus", "holders", "workloadsInScope", "coverage", "discoverySources"} {
		if _, present := sidebarRaw[forbidden]; present {
			t.Errorf("sidebar DTO must omit %q, got %s", forbidden, string(sidebarRaw[forbidden]))
		}
	}
	if !sidebar.Discovered || sidebar.Presence != gpus.GPUPresencePositive {
		t.Fatalf("expected early-exit discovered=true presence=positive in sidebar DTO, got %+v", sidebar)
	}

	// Fetch full workspace to get the L4 class ID, then filter workloads by that class.
	full := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if len(full.Classes) != 1 {
		t.Fatalf("expected 1 class, got %d", len(full.Classes))
	}
	classID := full.Classes[0].ID

	wl := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?class="+classID, nil))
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
		if iss.Category != gpus.AttentionWorkload {
			t.Errorf("workload row issue must carry category=workload, got %q", iss.Category)
		}
	}

	// Overview attention must stay cluster-wide when Namespace Picker selects
	// an unrelated namespace.
	overviewOtherNS := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=payments", nil))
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

	allowedResp := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "rs-allowed"}))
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

	deniedResp := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "pod-only-oom"}))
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
	resp := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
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
		model: gpus.BuildWorkspace(gpus.WorkspaceInput{
			Nodes:      []*corev1.Node{node1, node2},
			NodesState: gpus.SourceFull,
			Pods:       []*corev1.Pod{podML, podProd},
			PodsState:  gpus.SourceFull,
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

	resp := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "ns-only-user"}))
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

	model := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: gpus.SourceFull,
		Pods:       pods,
		PodsState:  gpus.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: gpus.SourceFull,
		pods:       pods,
		podsState:  gpus.SourceFull,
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
		nodesState: gpus.SourceDenied,
		pods:       pods[:1],
		podsState:  gpus.SourceFull,
		model:      gpus.BuildWorkspace(gpus.WorkspaceInput{NodesState: gpus.SourceDenied, Pods: pods[:1], PodsState: gpus.SourceFull}),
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
		nodesState:      gpus.SourceFull,
		pods:            mixPods,
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: map[string]string{"team-mix/shared-dra-claim": "gpu.nvidia.com"},
		model:           gpus.BuildWorkspace(gpus.WorkspaceInput{Nodes: mixNodes, NodesState: gpus.SourceFull, Pods: mixPods, PodsState: gpus.SourceFull}),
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
		nodesState: gpus.SourceFull,
		pods:       uPods,
		podsState:  gpus.SourceFull,
		model:      gpus.BuildWorkspace(gpus.WorkspaceInput{Nodes: []*corev1.Node{trulyUnlabeledNode}, NodesState: gpus.SourceFull, Pods: uPods, PodsState: gpus.SourceFull}),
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
	draModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:               []*corev1.Node{node},
		NodesState:          gpus.SourceFull,
		Pods:                []*corev1.Pod{draPending, draBound},
		PodsState:           gpus.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{draSlice},
		ResourceSlicesState: gpus.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{draClaim},
		ResourceClaimsState: gpus.SourceFull,
	})
	rowsOrder1 := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{node},
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{draPending, draBound},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: map[string]string{"team-dra/shared-dra-claim": "gpu.nvidia.com"},
		model:           draModel,
	}, draRoots, nil)
	rowsOrder2 := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{node},
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{draBound, draPending},
		podsState:       gpus.SourceFull,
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
		nodesState: gpus.SourceFull,
		pods:       migPods,
		podsState:  gpus.SourceFull,
		model:      gpus.BuildWorkspace(gpus.WorkspaceInput{Nodes: []*corev1.Node{migNode}, NodesState: gpus.SourceFull, Pods: migPods, PodsState: gpus.SourceFull}),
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
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{mixedSharePod},
		podsState:  gpus.SourceFull,
		model:      gpus.BuildWorkspace(gpus.WorkspaceInput{Nodes: []*corev1.Node{shareNode}, NodesState: gpus.SourceFull, Pods: []*corev1.Pod{mixedSharePod}, PodsState: gpus.SourceFull}),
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

	respFull := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "deploy-ok"}))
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

	respRS := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "rs-only"}))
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
	devRespRS := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, requestWithUser(http.MethodGet, "/api/gpus/devices", &auth.User{Username: "rs-only"}))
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

	respSkipRS := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "skip-rs"}))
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
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{p1},
		podsState:  gpus.SourceFull,
		issues: []gpus.AttentionInput{
			{
				Item:           gpus.AttentionItem{ID: redactedA, Severity: "warning", Reason: "MissingConfigMap", Title: "Missing ConfigMap", Kind: "Pod", Namespace: "ml", Name: p1.Name},
				GroupKey:       gpus.SubjectKey("apps", "ReplicaSet", "ml", "llm-rs-1"),
				OwnerKind:      "ReplicaSet",
				OwnerGroup:     "apps",
				OwnerNamespace: "ml",
				OwnerName:      "llm-rs-1",
			},
			{
				Item:           gpus.AttentionItem{ID: redactedB, Severity: "warning", Reason: "MissingConfigMap", Title: "Missing ConfigMap", Kind: "Pod", Namespace: "ml", Name: p1.Name},
				GroupKey:       gpus.SubjectKey("apps", "ReplicaSet", "ml", "llm-rs-1"),
				OwnerKind:      "ReplicaSet",
				OwnerGroup:     "apps",
				OwnerNamespace: "ml",
				OwnerName:      "llm-rs-1",
			},
		},
	}
	snapDistinct.model = gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      snapDistinct.nodes,
		NodesState: gpus.SourceFull,
		Pods:       snapDistinct.pods,
		PodsState:  gpus.SourceFull,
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
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{sharedPodA, sharedPodB},
		podsState:  gpus.SourceFull,
	}
	sharedSnap.model = gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      sharedSnap.nodes,
		NodesState: gpus.SourceFull,
		Pods:       sharedSnap.pods,
		PodsState:  gpus.SourceFull,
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
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{draPodA, draPodB},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/shared-dra-claim": "gpu.nvidia.com"},
		model: gpus.WorkspaceModel{
			Classes: []gpus.AcceleratorClass{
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
	respLost := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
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
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{draExtPod},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/dra-ext-claim": "gpu.nvidia.com"},
	}
	draExtSnap.model = gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      draExtSnap.nodes,
		NodesState: gpus.SourceFull,
		Pods:       draExtSnap.pods,
		PodsState:  gpus.SourceFull,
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
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{mixedDRAPod},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: map[string]string{"ml/explicit-dra-claim": "gpu.nvidia.com"},
	}
	mixedDRASnap.model = gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      mixedDRASnap.nodes,
		NodesState: gpus.SourceFull,
		Pods:       mixedDRASnap.pods,
		PodsState:  gpus.SourceFull,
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
	snapOrderA := &gpuClusterSnapshot{nodes: []*corev1.Node{draExtNode}, nodesState: gpus.SourceFull, pods: []*corev1.Pod{draExtPod, unboundExtPod}, podsState: gpus.SourceFull}
	snapOrderB := &gpuClusterSnapshot{nodes: []*corev1.Node{draExtNode}, nodesState: gpus.SourceFull, pods: []*corev1.Pod{unboundExtPod, draExtPod}, podsState: gpus.SourceFull}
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
	l4WorkloadModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:               []*corev1.Node{draExtNode},
		NodesState:          gpus.SourceFull,
		Pods:                []*corev1.Pod{l4PoolPod},
		PodsState:           gpus.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{h100NodeSlice, l4PoolSlice},
		ResourceSlicesState: gpus.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{l4PoolClaim},
		ResourceClaimsState: gpus.SourceFull,
	})
	l4Rows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{l4PoolPod},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: gpus.GPUClaimDrivers([]*unstructured.Unstructured{l4PoolClaim}),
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
	unresModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:               []*corev1.Node{draExtNode},
		NodesState:          gpus.SourceFull,
		Pods:                []*corev1.Pod{unresolvedBoundPod, pendingUnresPod},
		PodsState:           gpus.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{h100NodeSlice},
		ResourceSlicesState: gpus.SourceFull,
		ResourceClaims:      []*unstructured.Unstructured{unresolvedBoundClaim},
		ResourceClaimsState: gpus.SourceFull,
	})
	unresRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:           []*corev1.Node{draExtNode},
		nodesState:      gpus.SourceFull,
		pods:            []*corev1.Pod{unresolvedBoundPod, pendingUnresPod},
		podsState:       gpus.SourceFull,
		gpuClaimDrivers: gpus.GPUClaimDrivers([]*unstructured.Unstructured{unresolvedBoundClaim}),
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
		nodesState: gpus.SourceDenied,
		pods:       []*corev1.Pod{draDeniedPod, pluginDeniedPod},
		podsState:  gpus.SourceFull,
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
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{unconfPod, exclPod},
		podsState:  gpus.SourceFull,
		model: gpus.BuildWorkspace(gpus.WorkspaceInput{
			Nodes:      []*corev1.Node{exclNode, unconfirmedNode},
			NodesState: gpus.SourceFull,
			Pods:       []*corev1.Pod{unconfPod, exclPod},
			PodsState:  gpus.SourceFull,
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
	if !gpus.ParseDRASlices([]*unstructured.Unstructured{counterSlice}).Incomplete {
		t.Fatalf("expected incomplete DRA pool for 1-of-2 counter slice")
	}
	syncModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		NodesState:          gpus.SourceFull,
		PodsState:           gpus.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{counterSlice},
		ResourceSlicesState: gpus.SourceSyncing,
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
	draNodes := gpus.ParseDRASlices([]*unstructured.Unstructured{migSlice}).NodeNames
	if len(draNodes) != 1 || draNodes[0] != "gpu-mig-dra-faulted" {
		t.Fatalf("expected MIG-only DRA node in ParseDRASlices().NodeNames, got %v", draNodes)
	}
	migFaultModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:               []*corev1.Node{migNode},
		NodesState:          gpus.SourceFull,
		PodsState:           gpus.SourceFull,
		ResourceSlices:      []*unstructured.Unstructured{migSlice},
		ResourceSlicesState: gpus.SourceFull,
		Issues: []gpus.AttentionInput{{
			Item: gpus.AttentionItem{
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
	deniedMIGModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		NodesState: gpus.SourceDenied,
		Pods:       []*corev1.Pod{mig1Pod, mig3Pod},
		PodsState:  gpus.SourceFull,
	})
	deniedMIGRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodesState: gpus.SourceDenied,
		pods:       []*corev1.Pod{mig1Pod, mig3Pod},
		podsState:  gpus.SourceFull,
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
	neutralModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      []*corev1.Node{unlabeledGPUNode},
		NodesState: gpus.SourceFull,
		Pods:       []*corev1.Pod{boundUnlabeledPod, unboundMIGPod},
		PodsState:  gpus.SourceFull,
	})
	neutralRows := aggregateGPUWorkloads(&gpuClusterSnapshot{
		nodes:      []*corev1.Node{unlabeledGPUNode},
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{boundUnlabeledPod, unboundMIGPod},
		podsState:  gpus.SourceFull,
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
	orphanModel := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      []*corev1.Node{},
		NodesState: gpus.SourceFull,
		Pods:       []*corev1.Pod{orphanMIGPod},
		PodsState:  gpus.SourceFull,
	})
	orphanSnap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{},
		nodesState: gpus.SourceFull,
		pods:       []*corev1.Pod{orphanMIGPod},
		podsState:  gpus.SourceFull,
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
	devResp := getGPUsJSON[GPUDevicesResponse](t, s.handleGPUsDevices, httptest.NewRequest(http.MethodGet, "/api/gpus/devices", nil))
	if devResp.Discovered || devResp.Total != 0 || len(devResp.Items) != 0 {
		t.Errorf("TPU-only cluster must report discovered=false and 0 devices, got %+v", devResp)
	}

	wlResp := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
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
	wsResp := getGPUsJSON[GPUWorkspaceResponse](t, s2.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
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
	seriesResp := getGPUsJSON[GPUWorkspaceResponse](t, s3.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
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

	wsDeniedResp := getGPUsJSON[GPUWorkspaceResponse](t, s4.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "ml-dev"}))
	wlDeniedResp := getGPUsJSON[GPUWorkloadsResponse](t, s4.handleGPUsWorkloads, requestWithUser(http.MethodGet, "/api/gpus/workloads", &auth.User{Username: "ml-dev"}))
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

	karpDeniedResp := getGPUsJSON[GPUWorkspaceResponse](t, s5.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-denied"}))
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

	karpAllowedResp := getGPUsJSON[GPUWorkspaceResponse](t, s5.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-allowed"}))
	if !karpAllowedResp.CapacityDemandAccessible {
		t.Errorf("CapacityDemandAccessible must be true when Nodes and Karpenter NodePools are readable, got false")
	}

	// Without Karpenter NodePools installed, CapacityDemandAccessible must be false
	// so pending-pod CTAs route to /capacity Overview instead of "Karpenter not detected".
	seedGPUsTestCluster(t, []runtime.Object{gpuNode, mlNS, boundPod}, nil)
	noKarpResp := getGPUsJSON[GPUWorkspaceResponse](t, s5.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "karp-allowed"}))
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
	mlLagResp := getGPUsJSON[GPUWorkspaceResponse](t, s6.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=ml", nil))
	if mlLagResp.Holders == nil || !mlLagResp.Holders.LowerBound {
		t.Errorf("bound Pod with unresolved DRA claim in ml must set Holders.LowerBound=true, got %+v", mlLagResp.Holders)
	}
	otherResp := getGPUsJSON[GPUWorkspaceResponse](t, s6.handleGPUsWorkspace, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace?namespaces=other", nil))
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
	devSliceResp := getGPUsJSON[GPUDevicesResponse](t, s7.handleGPUsDevices, requestWithUser(http.MethodGet, "/api/gpus/devices?q=slice-pool-a", &auth.User{Username: "slice-ro"}))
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

	model := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: gpus.SourceFull,
		Pods:       pods,
		PodsState:  gpus.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: gpus.SourceFull,
		pods:       pods,
		podsState:  gpus.SourceFull,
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

	model := gpus.BuildWorkspace(gpus.WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: gpus.SourceFull,
		Pods:       pods,
		PodsState:  gpus.SourceFull,
	})
	snap := &gpuClusterSnapshot{
		nodes:      []*corev1.Node{node},
		nodesState: gpus.SourceFull,
		pods:       pods,
		podsState:  gpus.SourceFull,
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

	respFull := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "full-user"}))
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

	respPartial := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "partial-user"}))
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

	respDenied, deniedBody := getGPUsJSONRaw[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "denied-ds-user"}))
	if respDenied.Coverage["daemonSets"].State != integration.KindCoverageDenied {
		t.Errorf("denied coverage.daemonSets = %+v, want denied", respDenied.Coverage["daemonSets"])
	}
	if respDenied.Stack != nil || strings.Contains(string(deniedBody), `"stack"`) {
		t.Errorf("denied stack must be nil/omitted, got %+v", respDenied.Stack)
	}

	// 4. Readable cluster with zero recognized GPU DaemonSets: encodes explicit empty "stack":[].
	seedGPUsTestCluster(t, []runtime.Object{node, kubeSysNS}, nil)
	respEmpty, emptyBody := getGPUsJSONRaw[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "full-user"}))
	if respEmpty.Stack == nil || len(*respEmpty.Stack) != 0 || !strings.Contains(string(emptyBody), `"stack":[]`) {
		t.Errorf("readable cluster with no recognized GPU DaemonSets must return empty stack [], got %s", string(emptyBody))
	}
}

func TestGPUsFleetSummaryAndSidebarPresence(t *testing.T) {
	t.Run("SingleNodeName redaction on list-without-get matches Overview and omits heavy wire fields", func(t *testing.T) {
		node := gpuTestNode(
			"gpu-single-h100",
			map[string]string{
				"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3",
				"nvidia.com/gpu.count":   "8",
			},
			map[string]string{"nvidia.com/gpu": "8"},
			false, // NotReady -> device attention issue
		)
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
		pendingPod := gpuTestPod("ml", "train-pending", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4"}, nil)
		pendingPod.Status.Conditions = []corev1.PodCondition{{
			Type:   corev1.PodScheduled,
			Status: corev1.ConditionFalse,
			Reason: corev1.PodReasonUnschedulable,
		}}

		seedGPUsTestCluster(t, []runtime.Object{node, ns, pendingPod}, nil)
		s := newAuthServer(auth.Config{Mode: "proxy"})

		// Caller with full access (list + get nodes): SingleNodeName is populated.
		fullPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		fullPerms.SetCanI("list", "", "nodes", "", true)
		fullPerms.SetCanI("get", "", "nodes", "", true)
		fullPerms.SetCanI("list", "", "pods", "", true)
		fullPerms.SetCanI("get", "", "pods", "", true)
		s.seedUserPerms("full-gpu-reader", nil, fullPerms)

		// Caller with list nodes WITHOUT get nodes: SingleNodeName MUST be redacted.
		listOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
		listOnlyPerms.SetCanI("list", "", "nodes", "", true)
		listOnlyPerms.SetCanI("get", "", "nodes", "", false)
		listOnlyPerms.SetCanI("list", "", "pods", "", true)
		listOnlyPerms.SetCanI("get", "", "pods", "", true)
		s.seedUserPerms("list-only-nodes", nil, listOnlyPerms)

		overviewFull := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "full-gpu-reader"}))
		summaryFull, summaryFullBody := getGPUsJSONRaw[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "full-gpu-reader"}))

		if !summaryFull.Discovered || summaryFull.Presence != gpus.GPUPresencePositive {
			t.Fatalf("full fleet-summary discovered=%v presence=%q, want true/positive", summaryFull.Discovered, summaryFull.Presence)
		}
		if len(summaryFull.Classes) != 1 || summaryFull.Classes[0].SingleNodeName != "gpu-single-h100" {
			t.Fatalf("full fleet-summary classes = %+v, want SingleNodeName=gpu-single-h100", summaryFull.Classes)
		}
		// Exact parity with Overview for attention counts, physical inventory, waiting, and capacityDemandAccessible.
		if summaryFull.AttentionTotal != overviewFull.AttentionTotal ||
			summaryFull.AttentionLowerBound != overviewFull.AttentionLowerBound ||
			summaryFull.DeviceAttentionCount != overviewFull.DeviceAttentionCount ||
			summaryFull.WorkloadAttentionCount != overviewFull.WorkloadAttentionCount ||
			summaryFull.AttentionTotal == 0 {
			t.Errorf("attention parity mismatch: summary=(total=%d lower=%v dev=%d wl=%d) overview=(total=%d lower=%v dev=%d wl=%d)",
				summaryFull.AttentionTotal, summaryFull.AttentionLowerBound, summaryFull.DeviceAttentionCount, summaryFull.WorkloadAttentionCount,
				overviewFull.AttentionTotal, overviewFull.AttentionLowerBound, overviewFull.DeviceAttentionCount, overviewFull.WorkloadAttentionCount)
		}
		if summaryFull.PhysicalInventory.Total.Certainty != overviewFull.PhysicalInventory.Total.Certainty ||
			summaryFull.PhysicalInventory.Total.Value == nil || *summaryFull.PhysicalInventory.Total.Value != 8 {
			t.Errorf("physicalInventory = %+v, want exact 8 matching overview %+v", summaryFull.PhysicalInventory, overviewFull.PhysicalInventory)
		}
		if summaryFull.Waiting.UnscheduledGPUPods.Value == nil || *summaryFull.Waiting.UnscheduledGPUPods.Value != 1 {
			t.Errorf("waiting.unscheduledGpuPods = %+v, want 1", summaryFull.Waiting.UnscheduledGPUPods)
		}
		// Compact wire contract: must omit attention[], holders, prometheus, stack, workloadsInScope.
		var raw map[string]any
		if err := json.Unmarshal(summaryFullBody, &raw); err != nil {
			t.Fatalf("unmarshal raw fleet-summary: %v", err)
		}
		for _, forbidden := range []string{"attention", "holders", "prometheus", "stack", "workloadsInScope"} {
			if _, exists := raw[forbidden]; exists {
				t.Errorf("fleet-summary wire payload must omit %q, got body=%s", forbidden, string(summaryFullBody))
			}
		}

		// List-without-get caller: SingleNodeName redacted identically on Overview and fleet-summary.
		overviewListOnly := getGPUsJSON[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace", &auth.User{Username: "list-only-nodes"}))
		summaryListOnly := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "list-only-nodes"}))
		if !overviewListOnly.NodeReadOnly || len(overviewListOnly.Classes) != 1 || overviewListOnly.Classes[0].SingleNodeName != "" {
			t.Fatalf("overview list-without-get must redact SingleNodeName, got nodeReadOnly=%v classes=%+v", overviewListOnly.NodeReadOnly, overviewListOnly.Classes)
		}
		if len(summaryListOnly.Classes) != 1 || summaryListOnly.Classes[0].SingleNodeName != "" {
			t.Fatalf("fleet-summary list-without-get must redact SingleNodeName, got classes=%+v", summaryListOnly.Classes)
		}

		// Sidebar probe agrees on positive presence.
		sidebar := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "full-gpu-reader"}))
		if !sidebar.Discovered || sidebar.Presence != gpus.GPUPresencePositive {
			t.Errorf("sidebar = %+v, want discovered=true presence=positive", sidebar)
		}
	})

	t.Run("presence distinguishes checked_empty vs unchecked vs positive across sidebar and fleet-summary", func(t *testing.T) {
		cpuNode := gpuTestNode("cpu-1", nil, nil, true)
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
		cpuPod := gpuTestPod("default", "web-0", "cpu-1", corev1.PodRunning, nil, nil)
		seedGPUsTestCluster(t, []runtime.Object{cpuNode, ns, cpuPod}, nil)
		s := newAuthServer(auth.Config{Mode: "proxy"})

		// 1. Full cluster visibility on CPU-only cluster -> checked_empty on both routes.
		fullPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		fullPerms.SetCanI("list", "", "nodes", "", true)
		fullPerms.SetCanI("list", "", "pods", "", true)
		s.seedUserPerms("full-cpu", nil, fullPerms)

		sbEmpty := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "full-cpu"}))
		fsEmpty := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "full-cpu"}))
		if sbEmpty.Discovered || sbEmpty.Presence != gpus.GPUPresenceCheckedEmpty {
			t.Errorf("CPU-only sidebar = %+v, want discovered=false presence=checked_empty", sbEmpty)
		}
		if fsEmpty.Discovered || fsEmpty.Presence != gpus.GPUPresenceCheckedEmpty {
			t.Errorf("CPU-only fleet-summary = %+v, want discovered=false presence=checked_empty", fsEmpty)
		}

		// 2. Nodes denied on CPU-only cluster -> unchecked on both routes.
		nodesDeniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		nodesDeniedPerms.SetCanI("list", "", "nodes", "", false)
		nodesDeniedPerms.SetCanI("list", "", "pods", "", true)
		s.seedUserPerms("nodes-denied", nil, nodesDeniedPerms)

		sbNodesDenied := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "nodes-denied"}))
		fsNodesDenied := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "nodes-denied"}))
		if sbNodesDenied.Discovered || sbNodesDenied.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("nodes-denied sidebar = %+v, want discovered=false presence=unchecked", sbNodesDenied)
		}
		if fsNodesDenied.Discovered || fsNodesDenied.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("nodes-denied fleet-summary = %+v, want discovered=false presence=unchecked", fsNodesDenied)
		}

		// 3. Partial namespace pods access on CPU-only cluster -> unchecked on both routes.
		partialPodsPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		partialPodsPerms.SetCanI("list", "", "nodes", "", true)
		partialPodsPerms.SetCanI("list", "", "pods", "", false)
		partialPodsPerms.SetCanI("list", "", "pods", "default", true)
		s.seedUserPerms("partial-pods", nil, partialPodsPerms)

		sbPartial := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "partial-pods"}))
		fsPartial, fsPartialBody := getGPUsJSONRaw[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "partial-pods"}))
		if sbPartial.Discovered || sbPartial.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("partial-pods sidebar = %+v, want discovered=false presence=unchecked", sbPartial)
		}
		if fsPartial.Discovered || fsPartial.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("partial-pods fleet-summary = %+v, want discovered=false presence=unchecked", fsPartial)
		}
		// Compact coverage: fleet-summary must strip per-namespace lists so large clusters stay bounded.
		if fsPartial.Coverage["pods"].State != integration.KindCoveragePartial ||
			len(fsPartial.Coverage["pods"].AllowedNamespaces) != 0 ||
			len(fsPartial.Coverage["pods"].DeniedNamespaces) != 0 ||
			len(fsPartial.Coverage["pods"].UncachedNamespaces) != 0 ||
			strings.Contains(string(fsPartialBody), `"allowedNamespaces"`) ||
			strings.Contains(string(fsPartialBody), `"deniedNamespaces"`) ||
			strings.Contains(string(fsPartialBody), `"uncachedNamespaces"`) {
			t.Errorf("fleet-summary coverage must carry only state without namespace lists, got %s", string(fsPartialBody))
		}

		// 3b. Scaled-to-zero DRA cluster: pending Pod referencing an unallocated ResourceClaim
		// (all 5 kinds readable as full) must report unresolvedDemand=true and presence=unchecked
		// on both ?view=sidebar and /api/gpus/fleet-summary (never contradicting checked_empty).
		draClaimKind := k8s.APIResource{Group: "resource.k8s.io", Version: "v1", Kind: "ResourceClaim", Name: "resourceclaims", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}
		draSliceKind := k8s.APIResource{Group: "resource.k8s.io", Version: "v1", Kind: "ResourceSlice", Name: "resourceslices", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}}
		claimName := "pending-gpu-claim"
		draPendingPod := gpuTestPod("default", "dra-waiter", "", corev1.PodPending, nil, nil)
		draPendingPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: &claimName}}
		unallocClaim := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceClaim",
			"metadata":   map[string]any{"name": claimName, "namespace": "default"},
		}}
		seedGPUsTestCluster(t, []runtime.Object{cpuNode, ns, draPendingPod}, []k8s.APIResource{draSliceKind, draClaimKind}, unallocClaim)
		fullDRAPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		fullDRAPerms.SetCanI("list", "", "nodes", "", true)
		fullDRAPerms.SetCanI("list", "", "pods", "", true)
		fullDRAPerms.SetCanI("list", "resource.k8s.io", "resourceslices", "", true)
		fullDRAPerms.SetCanI("list", "resource.k8s.io", "resourceclaims", "", true)
		s.seedUserPerms("full-dra", nil, fullDRAPerms)

		sbUnres := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "full-dra"}))
		fsUnres := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "full-dra"}))
		if sbUnres.Discovered || sbUnres.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("unresolved DRA demand sidebar = %+v, want discovered=false presence=unchecked", sbUnres)
		}
		if fsUnres.Discovered || !fsUnres.UnresolvedDemand || fsUnres.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("unresolved DRA demand fleet-summary = %+v, want discovered=false unresolvedDemand=true presence=unchecked", fsUnres)
		}

		// 4. Incomplete DRA pool (1 of 2 slices, no devices yet):
		// sidebar keeps discovered=true (rail stays open mid-rollout) with presence=unchecked;
		// fleet-summary reports discovered=false with presence=unchecked.
		incompleteSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "slice-rolling-1"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "dra-rolling",
				"pool":     map[string]any{"name": "dra-rolling", "generation": int64(2), "resourceSliceCount": int64(2)},
			},
		}}
		seedGPUsTestCluster(t, []runtime.Object{cpuNode, ns, cpuPod}, []k8s.APIResource{draSliceKind}, incompleteSlice)
		draPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		draPerms.SetCanI("list", "", "nodes", "", true)
		draPerms.SetCanI("list", "", "pods", "", true)
		draPerms.SetCanI("list", "resource.k8s.io", "resourceslices", "", true)
		s.seedUserPerms("dra-reader", nil, draPerms)

		sbInc := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "dra-reader"}))
		fsInc := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "dra-reader"}))
		if !sbInc.Discovered || sbInc.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("incomplete DRA sidebar = %+v, want discovered=true presence=unchecked", sbInc)
		}
		if fsInc.Discovered || fsInc.Presence != gpus.GPUPresenceUnchecked {
			t.Errorf("incomplete DRA fleet-summary = %+v, want discovered=false presence=unchecked", fsInc)
		}

		// 5. Populated DRA ResourceSlice -> positive on both routes.
		populatedSlice := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "resource.k8s.io/v1",
			"kind":       "ResourceSlice",
			"metadata":   map[string]any{"name": "slice-gpu-1"},
			"spec": map[string]any{
				"driver":   "gpu.nvidia.com",
				"nodeName": "dra-gpu",
				"pool":     map[string]any{"name": "dra-gpu", "generation": int64(1), "resourceSliceCount": int64(1)},
				"devices":  []any{map[string]any{"name": "gpu-0"}},
			},
		}}
		seedGPUsTestCluster(t, []runtime.Object{cpuNode, ns, cpuPod}, []k8s.APIResource{draSliceKind}, populatedSlice)
		sbPos := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "dra-reader"}))
		fsPos := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "dra-reader"}))
		if !sbPos.Discovered || sbPos.Presence != gpus.GPUPresencePositive {
			t.Errorf("populated DRA sidebar = %+v, want discovered=true presence=positive", sbPos)
		}
		if !fsPos.Discovered || fsPos.Presence != gpus.GPUPresencePositive {
			t.Errorf("populated DRA fleet-summary = %+v, want discovered=true presence=positive", fsPos)
		}

		// 6. Kueue Workload GPU evidence (no GPU nodes/pods/DRA) -> positive on both routes.
		kueueKind := k8s.APIResource{Group: "kueue.x-k8s.io", Version: "v1beta1", Kind: "Workload", Name: "workloads", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}
		kueueWL := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta1",
			"kind":       "Workload",
			"metadata":   map[string]any{"name": "wl-gpu", "namespace": "default"},
			"spec": map[string]any{
				"podSets": []any{
					map[string]any{
						"name":  "workers",
						"count": int64(1),
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{"name": "c", "resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "2"}}},
								},
							},
						},
					},
				},
			},
		}}
		seedGPUsTestCluster(t, []runtime.Object{cpuNode, ns, cpuPod}, []k8s.APIResource{kueueKind}, kueueWL)
		kueuePerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		kueuePerms.SetCanI("list", "", "nodes", "", true)
		kueuePerms.SetCanI("list", "", "pods", "", true)
		kueuePerms.SetCanI("list", "kueue.x-k8s.io", "workloads", "", true)
		s.seedUserPerms("kueue-reader", nil, kueuePerms)

		sbKueue := getGPUsJSON[GPUWorkspaceSidebarResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?view=sidebar", &auth.User{Username: "kueue-reader"}))
		fsKueue := getGPUsJSON[GPUFleetSummaryResponse](t, s.handleGPUsFleetSummary, requestWithUser(http.MethodGet, "/api/gpus/fleet-summary", &auth.User{Username: "kueue-reader"}))
		if !sbKueue.Discovered || sbKueue.Presence != gpus.GPUPresencePositive {
			t.Errorf("kueue GPU sidebar = %+v, want discovered=true presence=positive", sbKueue)
		}
		if !fsKueue.Discovered || fsKueue.Presence != gpus.GPUPresencePositive {
			t.Errorf("kueue GPU fleet-summary = %+v, want discovered=true presence=positive", fsKueue)
		}

		// 7. Route registration check on full server router.
		srv := New(Config{DevMode: true})
		rec := httptest.NewRecorder()
		srv.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/fleet-summary", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/gpus/fleet-summary via router status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
	})
}

func getGPUsJSONRaw[T any](t *testing.T, handler http.HandlerFunc, req *http.Request) (T, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s status = %d, want 200: %s", req.URL.String(), rec.Code, rec.Body.String())
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", req.URL.String(), err)
	}
	return out, rec.Body.Bytes()
}

func getGPUsJSON[T any](t *testing.T, handler http.HandlerFunc, req *http.Request) T {
	t.Helper()
	out, _ := getGPUsJSONRaw[T](t, handler, req)
	return out
}

func ptrString(s string) *string { return &s }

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
		model: gpus.BuildWorkspace(gpus.WorkspaceInput{
			Nodes: []*corev1.Node{node}, NodesState: gpus.SourceFull,
			Pods: []*corev1.Pod{podA, podB, podC, podD}, PodsState: gpus.SourceFull,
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

func TestHasClusterUnresolvedDRADemandRespectsPartialKueueCoverage(t *testing.T) {
	withUnresolved := &gpuClusterSnapshot{
		kueueWorkloadsState: gpus.SourcePartial,
		model: gpus.WorkspaceModel{
			HasUnresolvedKueueDRADemand: true,
		},
	}
	if !withUnresolved.hasClusterUnresolvedDRADemand() {
		t.Error("partial Kueue coverage with observed unresolved DRA workload must report unresolvedDemand=true")
	}
	withoutUnresolved := &gpuClusterSnapshot{
		kueueWorkloadsState: gpus.SourcePartial,
		model:               gpus.WorkspaceModel{},
	}
	if withoutUnresolved.hasClusterUnresolvedDRADemand() {
		t.Error("partial Kueue coverage without observed unresolved DRA demand must report unresolvedDemand=false")
	}
}

func TestGPUsWorkspaceAndIssuesGPURolloutHolderRBAC(t *testing.T) {
	now := time.Now()
	created := metav1.NewTime(now.Add(-5 * time.Minute))
	one := int32(1)
	depUID := types.UID("dep-secret-model-uid")
	oldRSUID := types.UID("rs-secret-model-old")
	newRSUID := types.UID("rs-secret-model-new")

	node := gpuTestNode("gpu-l4-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-L4",
		"nvidia.com/gpu.count":   "4",
		"gpu-pool":               "l4",
	}, map[string]string{"nvidia.com/gpu": "4"}, true)
	mlNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "secret-model", Namespace: "ml", UID: depUID, Generation: 2,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2},
	}
	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "secret-model-old", Namespace: "ml", UID: oldRSUID,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "secret-model", UID: depUID, Controller: new(true)}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &one},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	newRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "secret-model-new", Namespace: "ml", UID: newRSUID,
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "secret-model", UID: depUID, Controller: new(true)}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &one},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	oldPod := gpuTestPod("ml", "secret-model-old-a", "gpu-l4-1", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "4"}, &metav1.OwnerReference{
		APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "secret-model-old", UID: oldRSUID, Controller: new(true),
	})
	oldPod.UID = "pod-old-uid"
	oldPod.CreationTimestamp = created

	newPod := gpuTestPod("ml", "secret-model-new-b", "", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4"}, &metav1.OwnerReference{
		APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "secret-model-new", UID: newRSUID, Controller: new(true),
	})
	newPod.UID = "pod-new-uid"
	newPod.CreationTimestamp = created
	newPod.Spec.NodeSelector = map[string]string{"gpu-pool": "l4"}
	newPod.Status.Conditions = []corev1.PodCondition{{
		Type:               corev1.PodScheduled,
		Status:             corev1.ConditionFalse,
		Reason:             corev1.PodReasonUnschedulable,
		Message:            "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.",
		LastTransitionTime: created,
	}}

	seedGPUsTestCluster(t, []runtime.Object{node, mlNS, dep, oldRS, newRS, oldPod, newPod}, nil)
	s := newAuthServer(auth.Config{Mode: "proxy"})

	// 1. Caller with list nodes + list/get pods, DENIED replicasets and deployments:
	// - /api/gpus/workspace must NOT reveal the Deployment name or rollout-holder cause.
	// - /api/issues (grouped and flat) must NOT reveal holder pod, node, rollout cause, or strategy advice.
	podOnly := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	podOnly.SetCanI("list", "", "nodes", "", true)
	podOnly.SetCanI("list", "", "pods", "ml", true)
	podOnly.SetCanI("get", "", "pods", "ml", true)
	podOnly.SetCanI("get", "apps", "replicasets", "ml", false)
	podOnly.SetCanI("get", "apps", "deployments", "ml", false)
	s.seedUserPerms("pod-only", nil, podOnly)

	// 2. Caller with list nodes + list/get pods + get replicasets, DENIED get deployments:
	rsOnly := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	rsOnly.SetCanI("list", "", "nodes", "", true)
	rsOnly.SetCanI("list", "", "pods", "ml", true)
	rsOnly.SetCanI("get", "", "pods", "ml", true)
	rsOnly.SetCanI("get", "apps", "replicasets", "ml", true)
	rsOnly.SetCanI("get", "apps", "deployments", "ml", false)
	s.seedUserPerms("rs-only", nil, rsOnly)

	// 3. Caller with deployments+replicasets+pods in ml, DENIED cluster list nodes:
	noNodes := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	noNodes.SetCanI("list", "", "nodes", "", false)
	noNodes.SetCanI("list", "", "pods", "ml", true)
	noNodes.SetCanI("get", "", "pods", "ml", true)
	noNodes.SetCanI("get", "apps", "replicasets", "ml", true)
	noNodes.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("no-nodes", nil, noNodes)

	for _, deniedUser := range []string{"pod-only", "rs-only", "no-nodes"} {
		gpuRespDenied, gpuRawDenied := getGPUsJSONRaw[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?namespaces=ml", &auth.User{Username: deniedUser}))
		if strings.Contains(string(gpuRawDenied), "Old pod secret-model-old-a") ||
			(deniedUser != "no-nodes" && strings.Contains(string(gpuRawDenied), "Deployment secret-model")) {
			t.Fatalf("%s leaked rollout holder in /api/gpus/workspace: %s", deniedUser, gpuRawDenied)
		}
		if len(gpuRespDenied.Attention) == 0 {
			t.Fatalf("%s lost pending GPU issue in /api/gpus/workspace: %s", deniedUser, gpuRawDenied)
		}
		for _, path := range []string{"/api/issues?namespaces=ml", "/api/issues?namespaces=ml&group=none"} {
			rec := httptest.NewRecorder()
			s.handleIssues(rec, requestWithUser(http.MethodGet, path, &auth.User{Username: deniedUser}))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s status=%d body=%s", deniedUser, path, rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if strings.Contains(body, "secret-model-old-a") ||
				strings.Contains(body, "gpu-l4-1") ||
				strings.Contains(body, "spec.strategy.type to Recreate") {
				t.Fatalf("%s leaked holder details in %s: %s", deniedUser, path, body)
			}
			if !strings.Contains(strings.ToLower(body), "insufficient nvidia.com/gpu") || !strings.Contains(body, "Unschedulable") {
				t.Fatalf("%s lost generic Unschedulable issue in %s: %s", deniedUser, path, body)
			}
			if strings.Contains(body, `"onsetUnknown":true`) {
				t.Fatalf("%s lost onset on degraded Unschedulable issue in %s: %s", deniedUser, path, body)
			}
		}
	}

	// 4. Authorized caller (nodes + pods + replicasets + deployments) gets the crisp
	// rollout-holder diagnosis on both /api/gpus/workspace and /api/issues.
	fullPerms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	fullPerms.SetCanI("list", "", "nodes", "", true)
	fullPerms.SetCanI("list", "", "pods", "ml", true)
	fullPerms.SetCanI("get", "", "pods", "ml", true)
	fullPerms.SetCanI("get", "apps", "replicasets", "ml", true)
	fullPerms.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("deploy-reader", nil, fullPerms)

	_, gpuRawFull := getGPUsJSONRaw[GPUWorkspaceResponse](t, s.handleGPUsWorkspace, requestWithUser(http.MethodGet, "/api/gpus/workspace?namespaces=ml", &auth.User{Username: "deploy-reader"}))
	if !strings.Contains(string(gpuRawFull), "Old pod secret-model-old-a of Deployment secret-model holds 4 nvidia.com/gpu on node gpu-l4-1") {
		t.Fatalf("authorized reader missing rollout holder title in /api/gpus/workspace: %s", gpuRawFull)
	}
	for _, path := range []string{"/api/issues?namespaces=ml", "/api/issues?namespaces=ml&group=none"} {
		rec := httptest.NewRecorder()
		s.handleIssues(rec, requestWithUser(http.MethodGet, path, &auth.User{Username: "deploy-reader"}))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s deploy-reader status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Old pod secret-model-old-a of Deployment secret-model holds 4 nvidia.com/gpu on node gpu-l4-1") ||
			!strings.Contains(body, "spec.strategy.type to Recreate") {
			t.Fatalf("authorized reader missing rollout holder cause/action in %s: %s", path, body)
		}
	}
}
