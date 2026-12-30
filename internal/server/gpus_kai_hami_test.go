package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/accelerators"
)

func TestGPUsWorkspaceAndWorkloadsKAIAndHAMiFractionalDemand(t *testing.T) {
	node := gpuTestNode("gpu-node-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3",
	}, map[string]string{
		"nvidia.com/gpu": "4",
		"cpu":            "32",
	}, true)

	// 1. KAI gpu-fraction Pod (0 whole nvidia.com/gpu on container spec, fractional annotation + queue label)
	kaiDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml-team",
			Name:      "kai-embed",
			UID:       types.UID("uid-deploy-kai-embed"),
		},
	}
	isCtrl := true
	kaiRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ml-team",
			Name:      "kai-embed-rs",
			UID:       types.UID("uid-rs-kai-embed"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       kaiDeploy.Name,
				UID:        kaiDeploy.UID,
				Controller: &isCtrl,
			}},
		},
	}
	kaiFracPod := gpuTestPod("ml-team", "kai-embed-0", "gpu-node-1", corev1.PodRunning, map[string]string{"cpu": "2"}, &metav1.OwnerReference{
		APIVersion: "apps/v1",
		Kind:       "ReplicaSet",
		Name:       kaiRS.Name,
		UID:        kaiRS.UID,
		Controller: &isCtrl,
	})
	kaiFracPod.Labels = map[string]string{accelerators.LabelKAIQueue: "team-a-queue"}
	kaiFracPod.Annotations = map[string]string{
		"gpu-fraction":             "0.5",
		"gpu-fraction-num-devices": "2",
	}

	// 2. KAI reservation placeholder Pod (occupies physical GPU in ledger, MUST NOT appear as user workload!)
	kaiResPod := gpuTestPod("kai-resource-reservation", "gpu-reservation-gpu-node-1-xyz", "gpu-node-1", corev1.PodRunning, map[string]string{
		"nvidia.com/gpu": "1",
	}, nil)
	kaiResPod.Labels = map[string]string{
		"app":                           "kai-resource-reservation",
		accelerators.LabelRunAIGPUGroup: "grp-1",
	}

	// 3. KAI NvFractions per-container memory annotation Pod (still no whole nvidia.com/gpu)
	kaiMemPod := gpuTestPod("ml-team", "kai-nvfrac-0", "gpu-node-1", corev1.PodRunning, map[string]string{"cpu": "2"}, nil)
	kaiMemPod.Labels = map[string]string{accelerators.LabelKAIQueue: "team-b-queue"}
	kaiMemPod.Annotations = map[string]string{
		"nvidia.com/container.worker.gpu-memory.request": "4Gi",
	}

	// 4. HAMi Pod with nvidia.com/vgpu + gpumem + gpucores
	hamiPod := gpuTestPod("ml-team", "hami-serve-0", "gpu-node-1", corev1.PodRunning, map[string]string{
		"nvidia.com/vgpu":     "1",
		"nvidia.com/gpumem":   "8192",
		"nvidia.com/gpucores": "50",
	}, nil)

	// 5. Plain CPU-only Pod (must NOT appear)
	cpuPod := gpuTestPod("ml-team", "plain-web-0", "gpu-node-1", corev1.PodRunning, map[string]string{"cpu": "1"}, nil)

	seedGPUsTestCluster(t, []runtime.Object{node, kaiDeploy, kaiRS, kaiFracPod, kaiResPod, kaiMemPod, hamiPod, cpuPod}, nil)

	srv := New(Config{DevMode: true})

	wsRec := httptest.NewRecorder()
	srv.router.ServeHTTP(wsRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if wsRec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", wsRec.Code, wsRec.Body.String())
	}
	var ws GPUWorkspaceResponse
	if err := json.Unmarshal(wsRec.Body.Bytes(), &ws); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	if !ws.Discovered {
		t.Fatal("expected Discovered=true")
	}
	// Reservation pod must NOT inflate WorkloadsInScope.Total (3 user workloads, not 4!),
	// and must NOT appear in Overview holders while still counted in physical ledger.
	if ws.WorkloadsInScope == nil || ws.WorkloadsInScope.Total != 3 {
		t.Fatalf("WorkloadsInScope = %+v, want Total=3 (excluding KAI reservation pod)", ws.WorkloadsInScope)
	}
	if ws.Holders != nil {
		for _, h := range ws.Holders.ByWorkload {
			if h.Ref.Namespace == accelerators.KAIReservationNamespace || h.Ref.Name == kaiResPod.Name {
				t.Fatalf("KAI reservation pod leaked into Overview Holders.ByWorkload: %+v", h)
			}
		}
		for _, h := range ws.Holders.ByNamespace {
			if h.Namespace == accelerators.KAIReservationNamespace {
				t.Fatalf("KAI reservation namespace leaked into Overview Holders.ByNamespace: %+v", h)
			}
		}
	}

	wlRec := httptest.NewRecorder()
	srv.router.ServeHTTP(wlRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	if wlRec.Code != http.StatusOK {
		t.Fatalf("workloads status = %d: %s", wlRec.Code, wlRec.Body.String())
	}
	var wl GPUWorkloadsResponse
	if err := json.Unmarshal(wlRec.Body.Bytes(), &wl); err != nil {
		t.Fatalf("decode workloads: %v", err)
	}
	if len(wl.Items) != 3 {
		t.Fatalf("len(wl.Items) = %d, want 3: %+v", len(wl.Items), wl.Items)
	}

	byName := make(map[string]GPUWorkloadRow, len(wl.Items))
	for _, r := range wl.Items {
		byName[r.Ref.Name] = r
	}

	kaiRow, ok := byName["kai-embed"]
	if !ok {
		t.Fatalf("missing kai-embed row: %+v", byName)
	}
	if len(kaiRow.Requests) != 0 {
		t.Errorf("kai-embed Requests = %+v, want empty", kaiRow.Requests)
	}
	if kaiRow.KAIQueue != "team-a-queue" {
		t.Errorf("kai-embed KAIQueue = %q, want team-a-queue", kaiRow.KAIQueue)
	}
	if len(kaiRow.FractionalRequests) != 1 || kaiRow.FractionalRequests[0].Provider != "kai" || kaiRow.FractionalRequests[0].Label != "2×0.5 GPU" || kaiRow.FractionalRequests[0].Pods != 1 {
		t.Errorf("kai-embed FractionalRequests = %+v", kaiRow.FractionalRequests)
	}

	nvRow, ok := byName["kai-nvfrac-0"]
	if !ok {
		t.Fatalf("missing kai-nvfrac-0 row: %+v", byName)
	}
	if len(nvRow.FractionalRequests) != 1 || nvRow.FractionalRequests[0].Label != "4 GiB" {
		t.Errorf("kai-nvfrac-0 FractionalRequests = %+v, want 4 GiB", nvRow.FractionalRequests)
	}

	hamiRow, ok := byName["hami-serve-0"]
	if !ok {
		t.Fatalf("missing hami-serve-0 row: %+v", byName)
	}
	if len(hamiRow.FractionalRequests) != 1 || hamiRow.FractionalRequests[0].Provider != "hami" || hamiRow.FractionalRequests[0].Label != "gpumem=8192 · 50% core" {
		t.Errorf("hami-serve-0 FractionalRequests = %+v, want gpumem=8192 · 50%% core", hamiRow.FractionalRequests)
	}

	qRec := httptest.NewRecorder()
	srv.router.ServeHTTP(qRec, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?q=team-a-queue", nil))
	var qResp GPUWorkloadsResponse
	if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(qResp.Items) != 1 || qResp.Items[0].Ref.Name != "kai-embed" {
		t.Fatalf("search team-a-queue items = %+v", qResp.Items)
	}
}

func TestGPUsWorkspaceHasGPUEvidenceFromKAIAnnotationOnlyPod(t *testing.T) {
	cpuNode := gpuTestNode("cpu-only-1", nil, map[string]string{"cpu": "8"}, true)
	pendingKAIPod := gpuTestPod("ml-team", "kai-pending-0", "", corev1.PodPending, map[string]string{"cpu": "1"}, nil)
	pendingKAIPod.Labels = map[string]string{accelerators.LabelKAIQueue: "team-a"}
	pendingKAIPod.Annotations = map[string]string{"gpu-fraction": "0.25"}

	seedGPUsTestCluster(t, []runtime.Object{cpuNode, pendingKAIPod}, nil)

	srv := New(Config{DevMode: true})
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var ws GPUWorkspaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ws); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !ws.Discovered {
		t.Fatal("expected Discovered=true for cluster with pending KAI fractional pod")
	}
	if ws.WorkloadsInScope == nil || ws.WorkloadsInScope.Total != 1 {
		t.Fatalf("WorkloadsInScope = %+v, want Total=1", ws.WorkloadsInScope)
	}
}
