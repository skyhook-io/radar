package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

var (
	kueueClusterQueuesGVR   = schema.GroupVersionResource{Group: kueueGroup, Version: "v1beta2", Resource: "clusterqueues"}
	kueueResourceFlavorsGVR = schema.GroupVersionResource{Group: kueueGroup, Version: "v1beta2", Resource: "resourceflavors"}
)

func initCapacityKueueFlavorCluster(t *testing.T, coreObjects []runtime.Object, dynamicObjects []runtime.Object, includeKueue bool) {
	t.Helper()
	previousClient := k8s.SetTestClient(&kubernetes.Clientset{})
	t.Cleanup(func() { k8s.SetTestClient(previousClient) })
	useTestResourceCache(t, fake.NewClientset(coreObjects...))

	listKinds := map[schema.GroupVersionResource]string{}
	var resources []k8s.APIResource
	if includeKueue {
		listKinds[kueueClusterQueuesGVR] = "ClusterQueueList"
		listKinds[kueueResourceFlavorsGVR] = "ResourceFlavorList"
		resources = append(resources,
			k8s.APIResource{Group: kueueGroup, Version: "v1beta2", Name: "clusterqueues", Kind: "ClusterQueue", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
			k8s.APIResource{Group: kueueGroup, Version: "v1beta2", Name: "resourceflavors", Kind: "ResourceFlavor", Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		)
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynamicObjects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	<-discovered

	if includeKueue {
		for _, gvr := range []schema.GroupVersionResource{kueueClusterQueuesGVR, kueueResourceFlavorsGVR} {
			if err := dc.EnsureWatching(gvr); err != nil {
				t.Fatalf("EnsureWatching %v: %v", gvr, err)
			}
			if !dc.WaitForSync(gvr, kueueQueueSyncWait) {
				t.Fatalf("%v did not sync", gvr)
			}
		}
	}
}

func testCapacityGPUNode(name, gpuType string, gpus string, unschedulable bool) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{"gpu": gpuType},
		},
		Spec: corev1.NodeSpec{
			Unschedulable: unschedulable,
		},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:                    resource.MustParse("64"),
				corev1.ResourceMemory:                 resource.MustParse("256Gi"),
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse(gpus),
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func testKueueResourceFlavor(name string, nodeLabels map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": kueueGroup + "/v1beta2",
			"kind":       "ResourceFlavor",
			"metadata":   map[string]any{"name": name},
			"spec":       map[string]any{"nodeLabels": nodeLabels},
		},
	}
}

func testKueueClusterQueue(name, flavor, gpuQuota, borrowingLimit string) *unstructured.Unstructured {
	res := map[string]any{
		"name":         "nvidia.com/gpu",
		"nominalQuota": gpuQuota,
	}
	if borrowingLimit != "" {
		res["borrowingLimit"] = borrowingLimit
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": kueueGroup + "/v1beta2",
			"kind":       "ClusterQueue",
			"metadata":   map[string]any{"name": name},
			"spec": map[string]any{
				"cohort": "ml-cohort",
				"resourceGroups": []any{
					map[string]any{
						"coveredResources": []any{"nvidia.com/gpu"},
						"flavors": []any{
							map[string]any{
								"name":      flavor,
								"resources": []any{res},
							},
						},
					},
				},
			},
		},
	}
}

func serveCapacityOverview(t *testing.T, srv *Server, user *auth.User) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/capacity", nil)
	if user != nil {
		req = req.WithContext(auth.ContextWithUser(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestCapacityOverviewOmitsKueueFlavorsOnNonKueueClusters(t *testing.T) {
	initCapacityKueueFlavorCluster(t, []runtime.Object{testCapacityGPUNode("n1", "h100", "8", false)}, nil, false)
	srv := New(Config{})
	code, wire := serveCapacityOverview(t, srv, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/capacity status = %d, body = %s", code, string(wire))
	}
	var raw map[string]any
	if err := json.Unmarshal(wire, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, present := raw["kueueFlavorCapacity"]; present {
		t.Fatalf("expected kueueFlavorCapacity omitted on non-Kueue cluster, got %v", raw["kueueFlavorCapacity"])
	}
}

func TestCapacityOverviewKueueFlavorsComparesQuotaAndNodesAndMissingFlavors(t *testing.T) {
	coreObjs := []runtime.Object{
		testCapacityGPUNode("h100-1", "h100", "8", false),
		testCapacityGPUNode("h100-2", "h100", "8", true), // cordoned
	}
	dynObjs := []runtime.Object{
		testKueueResourceFlavor("h100-flavor", map[string]any{"gpu": "h100"}),
		testKueueClusterQueue("ml-train", "h100-flavor", "12", "4"),
		testKueueClusterQueue("ml-eval", "missing-flavor", "2", ""),
	}
	initCapacityKueueFlavorCluster(t, coreObjs, dynObjs, true)
	srv := New(Config{})
	srv.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
	code, wire := serveCapacityOverview(t, srv, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/capacity status = %d, body = %s", code, string(wire))
	}
	var resp capacityapi.OverviewResponse
	if err := json.Unmarshal(wire, &resp); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	kf := resp.KueueFlavorCapacity
	if kf == nil {
		t.Fatalf("expected kueueFlavorCapacity populated on Kueue cluster")
	}
	if kf.ClusterQueuesCoverage == nil || kf.ClusterQueuesCoverage.Status != resourceapi.CoverageComplete {
		t.Fatalf("clusterQueuesCoverage = %+v, want complete", kf.ClusterQueuesCoverage)
	}
	if kf.ResourceFlavorsCoverage == nil || kf.ResourceFlavorsCoverage.Status != resourceapi.CoverageComplete {
		t.Fatalf("resourceFlavorsCoverage = %+v, want complete", kf.ResourceFlavorsCoverage)
	}
	if kf.NodesCertainty != capacityapi.CertaintyExact {
		t.Fatalf("nodesCertainty=%q, want exact", kf.NodesCertainty)
	}
	if len(kf.Flavors) != 2 {
		t.Fatalf("flavors = %+v, want 2 (h100-flavor + missing-flavor)", kf.Flavors)
	}
	f := kf.Flavors[0]
	if f.Name != "h100-flavor" || f.Status != capacityapi.KueueFlavorObserved {
		t.Fatalf("flavor[0] = %+v, want h100-flavor observed", f)
	}
	if f.Nodes.Total != 2 || f.Nodes.Ready != 1 || f.Nodes.Cordoned != 1 {
		t.Fatalf("flavor nodes = %+v, want total=2 ready=1 cordoned=1", f.Nodes)
	}
	if len(f.Resources) != 1 || f.Resources[0].NominalQuotaTotal != "12" || f.Resources[0].ReadyAllocatable != "8" || f.Resources[0].Allocatable != "16" || f.Resources[0].AllocatableState != capacityapi.KueueAllocatableObserved {
		t.Fatalf("flavor resources = %+v, want nominal=12 ready=8 allocatable=16 observed", f.Resources)
	}
	missing := kf.Flavors[1]
	if missing.Name != "missing-flavor" || missing.Status != capacityapi.KueueFlavorMissing || len(missing.ClusterQueues) != 1 {
		t.Fatalf("missing flavor = %+v, want missing-flavor with status=missing and 1 queue", missing)
	}
}

func TestCapacityOverviewKueueFlavorsRBACDenial(t *testing.T) {
	coreObjs := []runtime.Object{testCapacityGPUNode("h100-1", "h100", "8", false)}
	dynObjs := []runtime.Object{
		testKueueResourceFlavor("h100-flavor", map[string]any{"gpu": "h100"}),
		testKueueClusterQueue("ml-train", "h100-flavor", "8", ""),
	}
	initCapacityKueueFlavorCluster(t, coreObjs, dynObjs, true)
	srv := New(Config{})
	srv.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)

	// 1. User allowed nodes, denied clusterqueues -> clusterQueuesError = permission_denied.
	permsDenyCQ := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	permsDenyCQ.SetCanI("list", "", "nodes", "", true)
	permsDenyCQ.SetCanI("list", "", "pods", "", true)
	permsDenyCQ.SetCanI("list", kueueGroup, "clusterqueues", "", false)
	permsDenyCQ.SetCanI("list", kueueGroup, "resourceflavors", "", true)
	srv.seedUserPerms("deny-cq", nil, permsDenyCQ)

	code, wire := serveCapacityOverview(t, srv, &auth.User{Username: "deny-cq"})
	if code != http.StatusOK {
		t.Fatalf("deny-cq status = %d, body = %s", code, string(wire))
	}
	var resp1 capacityapi.OverviewResponse
	if err := json.Unmarshal(wire, &resp1); err != nil {
		t.Fatalf("unmarshal deny-cq: %v", err)
	}
	if resp1.KueueFlavorCapacity == nil || resp1.KueueFlavorCapacity.ClusterQueuesError == nil || resp1.KueueFlavorCapacity.ClusterQueuesError.ErrorCode != readreason.UserForbidden {
		t.Fatalf("expected clusterQueuesError=user_forbidden, got %+v", resp1.KueueFlavorCapacity)
	}

	// 2. User allowed clusterqueues, denied resourceflavors -> resourceFlavorsError = permission_denied.
	permsDenyRF := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	permsDenyRF.SetCanI("list", "", "nodes", "", true)
	permsDenyRF.SetCanI("list", "", "pods", "", true)
	permsDenyRF.SetCanI("list", kueueGroup, "clusterqueues", "", true)
	permsDenyRF.SetCanI("list", kueueGroup, "resourceflavors", "", false)
	srv.seedUserPerms("deny-rf", nil, permsDenyRF)

	code, wire = serveCapacityOverview(t, srv, &auth.User{Username: "deny-rf"})
	if code != http.StatusOK {
		t.Fatalf("deny-rf status = %d, body = %s", code, string(wire))
	}
	var resp2 capacityapi.OverviewResponse
	if err := json.Unmarshal(wire, &resp2); err != nil {
		t.Fatalf("unmarshal deny-rf: %v", err)
	}
	if resp2.KueueFlavorCapacity == nil || resp2.KueueFlavorCapacity.ResourceFlavorsError == nil || resp2.KueueFlavorCapacity.ResourceFlavorsError.ErrorCode != readreason.UserForbidden {
		t.Fatalf("expected resourceFlavorsError=user_forbidden, got %+v", resp2.KueueFlavorCapacity)
	}
	if resp2.KueueFlavorCapacity.ClusterQueuesCoverage == nil || resp2.KueueFlavorCapacity.ClusterQueuesCoverage.Status != resourceapi.CoverageComplete {
		t.Fatalf("expected clusterQueuesCoverage=complete when only resourceflavors denied, got %+v", resp2.KueueFlavorCapacity.ClusterQueuesCoverage)
	}
}
