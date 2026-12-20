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
	kaiFracPod.Labels = map[string]string{"kai.scheduler/queue": "team-a-queue"}
	kaiFracPod.Annotations = map[string]string{
		"gpu-fraction":             "0.5",
		"gpu-fraction-num-devices": "2",
	}

	// 2. KAI NvFractions per-container memory annotation Pod (still no whole nvidia.com/gpu)
	kaiMemPod := gpuTestPod("ml-team", "kai-nvfrac-0", "gpu-node-1", corev1.PodRunning, map[string]string{"cpu": "2"}, nil)
	kaiMemPod.Labels = map[string]string{"kai.scheduler/queue": "team-b-queue"}
	kaiMemPod.Annotations = map[string]string{
		"nvidia.com/container.worker.gpu-memory.request": "4Gi",
	}

	// 3. HAMi Pod with nvidia.com/vgpu + gpumem + gpucores
	hamiPod := gpuTestPod("ml-team", "hami-serve-0", "gpu-node-1", corev1.PodRunning, map[string]string{
		"nvidia.com/vgpu":     "1",
		"nvidia.com/gpumem":   "8192",
		"nvidia.com/gpucores": "50",
	}, nil)

	// 4. Plain CPU-only Pod (must NOT appear)
	cpuPod := gpuTestPod("ml-team", "plain-web-0", "gpu-node-1", corev1.PodRunning, map[string]string{"cpu": "1"}, nil)

	seedGPUsTestCluster(t, []runtime.Object{node, kaiDeploy, kaiRS, kaiFracPod, kaiMemPod, hamiPod, cpuPod}, nil)

	srv := New(Config{DevMode: true})

	// /api/gpus/workspace must surface GPU evidence and NOT mix fractional requests into whole-GPU counts.
	wsReq := httptest.NewRequest(http.MethodGet, "/api/gpus/workspace", nil)
	wsRec := httptest.NewRecorder()
	srv.router.ServeHTTP(wsRec, wsReq)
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
	if ws.WorkloadsInScope == nil || ws.WorkloadsInScope.Total != 3 {
		t.Fatalf("WorkloadsInScope = %+v, want Total=3 (kai-embed, kai-nvfrac-0, hami-serve-0)", ws.WorkloadsInScope)
	}

	// /api/gpus/workloads should include all 3 workloads with structured FractionalRequests + KAIQueue,
	// and zero whole-GPU integer requests for the two annotation-only KAI workloads.
	wlReq := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil)
	wlRec := httptest.NewRecorder()
	srv.router.ServeHTTP(wlRec, wlReq)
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
		t.Errorf("kai-embed Requests = %+v, want empty (must not mix into whole-GPU integer requests)", kaiRow.Requests)
	}
	if kaiRow.KAIQueue != "team-a-queue" {
		t.Errorf("kai-embed KAIQueue = %q, want team-a-queue", kaiRow.KAIQueue)
	}
	if len(kaiRow.FractionalRequests) != 1 || kaiRow.FractionalRequests[0].Provider != "kai" || kaiRow.FractionalRequests[0].Label != "2×0.5 GPU" || kaiRow.FractionalRequests[0].Pods != 1 {
		t.Errorf("kai-embed FractionalRequests = %+v, want [{kai 2×0.5 GPU 1}]", kaiRow.FractionalRequests)
	}

	nvRow, ok := byName["kai-nvfrac-0"]
	if !ok {
		t.Fatalf("missing kai-nvfrac-0 row: %+v", byName)
	}
	if len(nvRow.Requests) != 0 {
		t.Errorf("kai-nvfrac-0 Requests = %+v, want empty", nvRow.Requests)
	}
	if nvRow.KAIQueue != "team-b-queue" {
		t.Errorf("kai-nvfrac-0 KAIQueue = %q, want team-b-queue", nvRow.KAIQueue)
	}
	if len(nvRow.FractionalRequests) != 1 || nvRow.FractionalRequests[0].Provider != "kai" || nvRow.FractionalRequests[0].Label != "4 GiB" {
		t.Errorf("kai-nvfrac-0 FractionalRequests = %+v, want [{kai 4 GiB 1}]", nvRow.FractionalRequests)
	}

	hamiRow, ok := byName["hami-serve-0"]
	if !ok {
		t.Fatalf("missing hami-serve-0 row: %+v", byName)
	}
	if len(hamiRow.FractionalRequests) != 1 || hamiRow.FractionalRequests[0].Provider != "hami" || hamiRow.FractionalRequests[0].Label != "8 GiB · 50% core" {
		t.Errorf("hami-serve-0 FractionalRequests = %+v, want [{hami 8 GiB · 50%% core 1}]", hamiRow.FractionalRequests)
	}

	// Search (?q=) matches KAIQueue and FractionalRequests labels.
	qReq := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?q=team-a-queue", nil)
	qRec := httptest.NewRecorder()
	srv.router.ServeHTTP(qRec, qReq)
	var qResp GPUWorkloadsResponse
	if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode search workloads: %v", err)
	}
	if len(qResp.Items) != 1 || qResp.Items[0].Ref.Name != "kai-embed" {
		t.Fatalf("search team-a-queue items = %+v, want [kai-embed]", qResp.Items)
	}

	qReq2 := httptest.NewRequest(http.MethodGet, "/api/gpus/workloads?q=50%25+core", nil)
	qRec2 := httptest.NewRecorder()
	srv.router.ServeHTTP(qRec2, qReq2)
	var qResp2 GPUWorkloadsResponse
	if err := json.Unmarshal(qRec2.Body.Bytes(), &qResp2); err != nil {
		t.Fatalf("decode search fractional workloads: %v", err)
	}
	if len(qResp2.Items) != 1 || qResp2.Items[0].Ref.Name != "hami-serve-0" {
		t.Fatalf("search '50%% core' items = %+v, want [hami-serve-0]", qResp2.Items)
	}
}

func TestGPUsWorkspaceHasGPUEvidenceFromKAIAnnotationOnlyPod(t *testing.T) {
	// Even on a cluster where Node allocatable doesn't advertise GPUs (or node is pending),
	// a pending KAI gpu-fraction Pod constitutes GPU evidence.
	cpuNode := gpuTestNode("cpu-only-1", nil, map[string]string{"cpu": "8"}, true)
	pendingKAIPod := gpuTestPod("ml-team", "kai-pending-0", "", corev1.PodPending, map[string]string{"cpu": "1"}, nil)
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
