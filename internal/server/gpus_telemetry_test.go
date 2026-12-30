package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/auth"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
)

func stubGPUFleetRead(t *testing.T, resp prometheuspkg.GPUTelemetryResponse) {
	t.Helper()
	prev := gpuFleetTelemetryRead
	gpuFleetTelemetryRead = func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) { return resp, nil }
	t.Cleanup(func() { gpuFleetTelemetryRead = prev })
}

// seedGPUTelemetryCluster: a Deployment's Pod and a bare notebook Pod on an
// exclusive two-GPU Node, two Pods from different namespaces on a
// time-sliced GPU, and the fleet read Radar would see for them.
func seedGPUTelemetryCluster(t *testing.T) prometheuspkg.GPUTelemetryResponse {
	t.Helper()
	controller := true
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer", UID: "uid-deploy-trainer"}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Namespace: "ml", Name: "trainer-abc", UID: "uid-rs-trainer",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "trainer", UID: "uid-deploy-trainer", Controller: &controller}},
	}}
	rsOwner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-abc", UID: "uid-rs-trainer", Controller: &controller}
	exclusive := gpuTestNode("gpu-1", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "2", "nvidia.com/gpu.replicas": "1",
	}, map[string]string{"nvidia.com/gpu": "2"}, true)
	exclusive.Status.Capacity = exclusive.Status.Allocatable
	shared := gpuTestNode("gpu-ts", map[string]string{
		"nvidia.com/gpu.product": "NVIDIA-A10G-SHARED", "nvidia.com/gpu.count": "1", "nvidia.com/gpu.replicas": "4",
		"nvidia.com/gpu.sharing-strategy": "time-slicing",
	}, map[string]string{"nvidia.com/gpu": "4"}, true)
	shared.Status.Capacity = shared.Status.Allocatable
	gpu := map[string]string{"nvidia.com/gpu": "1"}
	objs := []runtime.Object{
		exclusive, shared, deploy, rs,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "research"}},
		gpuTestPod("ml", "trainer-abc-0", "gpu-1", corev1.PodRunning, gpu, rsOwner),
		gpuTestPod("research", "notebook-0", "gpu-1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "ts-a", "gpu-ts", corev1.PodRunning, gpu, nil),
		gpuTestPod("research", "ts-b", "gpu-ts", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "waiting", "", corev1.PodPending, gpu, nil),
	}
	seedGPUsTestCluster(t, objs, nil)

	pct := func(v float64) *float64 { return &v }
	b := func(v int64) *int64 { return &v }
	return prometheuspkg.GPUTelemetryResponse{
		Status: prometheuspkg.GPUTelemetryAvailable,
		Devices: []prometheuspkg.GPUDeviceTelemetry{
			{
				Node: "gpu-1", GPU: "0", UUID: "GPU-0", Sharing: accelerators.SharingExclusive, Fresh: true,
				ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
				Pod:            &prometheuspkg.GPUPodRef{Namespace: "ml", Name: "trainer-abc-0", UID: "uid-ml-trainer-abc-0"},
				ComputePercent: pct(80), FBUsedBytes: b(30), FBTotalBytes: b(100),
			},
			{
				Node: "gpu-1", GPU: "1", UUID: "GPU-1", Sharing: accelerators.SharingExclusive, Fresh: true,
				ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenancePodLabelOnly,
				Pod:            &prometheuspkg.GPUPodRef{Namespace: "research", Name: "notebook-0"},
				ComputePercent: pct(10), FBUsedBytes: b(10), FBTotalBytes: b(100),
			},
			{
				Node: "gpu-ts", GPU: "0", UUID: "GPU-TS", Sharing: accelerators.SharingTimeSliced, Fresh: true,
				ReadingScope: prometheuspkg.GPUReadingScopeDevice, Provenance: prometheuspkg.GPUProvenanceDeviceOnly,
				CoResidentPods: []prometheuspkg.GPUPodRef{
					{Namespace: "ml", Name: "ts-a", UID: "uid-ml-ts-a"},
					{Namespace: "research", Name: "ts-b", UID: "uid-research-ts-b"},
				},
				ComputePercent: pct(50), FBUsedBytes: b(40), FBTotalBytes: b(200),
			},
		},
	}
}

func telemetryByID(resp GPUFleetTelemetryResponse) map[string]GPUWorkloadTelemetry {
	out := map[string]GPUWorkloadTelemetry{}
	for _, w := range resp.Workloads {
		out[w.ID] = w
	}
	return out
}

func TestGPUsTelemetryProjectsPerWorkloadAndNode(t *testing.T) {
	stubGPUFleetRead(t, seedGPUTelemetryCluster(t))
	s := newTestServer(t)

	resp := getGPUsJSON[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry", nil))
	if resp.Status != prometheuspkg.GPUTelemetryAvailable || resp.NodesWithheld || len(resp.Nodes) != 2 {
		t.Fatalf("status %s withheld %v nodes %+v", resp.Status, resp.NodesWithheld, resp.Nodes)
	}
	n := resp.Nodes[0]
	if n.Node != "gpu-1" || n.ExpectedDevices == nil || *n.ExpectedDevices != 2 || n.ComputeDevices != 2 || *n.ComputeMeanPercent != 45 {
		t.Errorf("gpu-1 entry %+v", n)
	}

	// Row IDs are the Workloads tab's, so the UI joins them directly.
	rows := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	byID := telemetryByID(resp)
	for _, row := range rows.Items {
		if row.PodCount == row.PendingPods {
			if _, ok := byID[row.ID]; ok {
				t.Errorf("unscheduled workload %s has a telemetry entry", row.ID)
			}
			continue
		}
		if _, ok := byID[row.ID]; !ok {
			t.Errorf("Workloads row %s has no telemetry entry; entries %v", row.ID, byID)
		}
	}

	for _, row := range rows.Items {
		if w, ok := byID[row.ID]; ok && w.UID != row.UID {
			t.Errorf("row %s: telemetry UID %q, row UID %q", row.ID, w.UID, row.UID)
		}
	}
	trainer := byID["apps/Deployment/ml/trainer"]
	if trainer.Reading == nil || *trainer.Reading.ComputeMeanPercent != 80 || trainer.Reading.Provenance != prometheuspkg.GPUProvenanceUIDVerified || trainer.SharedPods != 0 ||
		trainer.ScheduledPods != 1 || trainer.ReadingPods != 1 || trainer.ExpectedDevices != 1 {
		t.Errorf("trainer %+v", trainer)
	}
	notebook := byID["/Pod/research/notebook-0"]
	if notebook.Reading == nil || notebook.Reading.Provenance != prometheuspkg.GPUProvenancePodLabelOnly {
		t.Errorf("notebook %+v", notebook)
	}
	tsA := byID["/Pod/ml/ts-a"]
	if tsA.Reading != nil || tsA.SharedPods != 1 || tsA.ScheduledPods != 1 || tsA.ReadingPods != 0 || tsA.SharedDevices == nil || *tsA.SharedDevices.ComputeMeanPercent != 50 {
		t.Errorf("ts-a: a Pod on a shared GPU gets no reading of its own, the device reading for a Node reader; got %+v", tsA)
	}

	// The Devices tab asks for Nodes only and gets no workload work.
	nodesOnly := getGPUsJSON[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry?view=nodes", nil))
	if len(nodesOnly.Nodes) != 2 || len(nodesOnly.Workloads) != 0 {
		t.Errorf("view=nodes: %d nodes, %d workloads", len(nodesOnly.Nodes), len(nodesOnly.Workloads))
	}

	// The Namespace Picker narrows workloads; nodes stay cluster-wide.
	ml := getGPUsJSON[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry?namespaces=ml", nil))
	for _, w := range ml.Workloads {
		if strings.Contains(w.ID, "/research/") {
			t.Errorf("namespaces=ml returned %s", w.ID)
		}
	}
	if len(ml.Workloads) != 2 || len(ml.Nodes) != 2 {
		t.Errorf("namespaces=ml: %d workloads, %d nodes", len(ml.Workloads), len(ml.Nodes))
	}
}

func TestGPUsTelemetryNamespaceUserWithoutNodeAccess(t *testing.T) {
	fleet := seedGPUTelemetryCluster(t)
	fleet.Reason = "some shared-vGPU samples withheld on hidden nodes"
	stubGPUFleetRead(t, fleet)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", true)
	perms.SetCanI("get", "", "pods", "ml", true)
	perms.SetCanI("get", "apps", "replicasets", "ml", true)
	perms.SetCanI("get", "apps", "deployments", "ml", true)
	s.seedUserPerms("alice", nil, perms)

	resp, body := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, requestWithUser(http.MethodGet, "/api/gpus/telemetry", &auth.User{Username: "alice"}))
	if !resp.NodesWithheld || len(resp.Nodes) != 0 || resp.Reason != "" {
		t.Errorf("no list nodes: want nodes withheld and fleet reason cleared, got nodes=%+v reason=%q", resp.Nodes, resp.Reason)
	}
	byID := telemetryByID(resp)
	if len(byID) != 2 || byID["apps/Deployment/ml/trainer"].Reading == nil {
		t.Errorf("want only ml's trainer and ts-a, got %v", byID)
	}
	tsA := byID["/Pod/ml/ts-a"]
	if tsA.SharedPods != 1 || tsA.SharedDevices != nil {
		t.Errorf("ts-a without Node access: want shared GPU and no device reading, got %+v", tsA)
	}
	for _, hidden := range []string{"research", "notebook", "ts-b", "gpu-1", "gpu-ts"} {
		if strings.Contains(string(body), hidden) {
			t.Errorf("response names %q, outside alice's access: %s", hidden, body)
		}
	}

	// view=nodes requires Node list access even when the caller can list Pods in one namespace.
	reads := 0
	prev := gpuFleetTelemetryRead
	gpuFleetTelemetryRead = func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
		reads++
		return fleet, nil
	}
	t.Cleanup(func() { gpuFleetTelemetryRead = prev })
	nodesResp, nodesBody := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, requestWithUser(http.MethodGet, "/api/gpus/telemetry?view=nodes", &auth.User{Username: "alice"}))
	if nodesResp.Status != prometheuspkg.GPUTelemetryAccessDenied || !nodesResp.NodesWithheld || reads != 0 {
		t.Errorf("view=nodes without Node list: want access_denied and 0 fleet reads, got reads=%d body=%s", reads, nodesBody)
	}
}

func TestGPUsTelemetryWithheldWithoutNodeOrPodAccess(t *testing.T) {
	seedGPUTelemetryCluster(t)
	reads := 0
	prev := gpuFleetTelemetryRead
	gpuFleetTelemetryRead = func(context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
		reads++
		return prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryNoDCGMSeries}, nil
	}
	t.Cleanup(func() { gpuFleetTelemetryRead = prev })
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", false)
	perms.SetCanI("list", "", "pods", "research", false)
	s.seedUserPerms("mallory", nil, perms)

	for _, path := range []string{"/api/gpus/telemetry", "/api/gpus/telemetry?view=nodes"} {
		resp, body := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, requestWithUser(http.MethodGet, path, &auth.User{Username: "mallory"}))
		if resp.Status != prometheuspkg.GPUTelemetryAccessDenied || !resp.NodesWithheld || len(resp.Nodes) != 0 || len(resp.Workloads) != 0 {
			t.Errorf("%s: want access_denied with nothing in it, got %s", path, body)
		}
	}
	if reads != 0 {
		t.Errorf("want no fleet read for a caller who can list neither Nodes nor Pods, got %d", reads)
	}
}

func TestGPUsTelemetryMissingStatesNeverReadAsZero(t *testing.T) {
	fleet := seedGPUTelemetryCluster(t)
	s := newTestServer(t)

	stubGPUFleetRead(t, prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryNoDCGMSeries, Reason: "no DCGM", Devices: fleet.Devices})
	resp, body := getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry", nil))
	if resp.Status != prometheuspkg.GPUTelemetryNoDCGMSeries || resp.Reason != "no DCGM" || len(resp.Nodes) != 0 || len(resp.Workloads) != 0 {
		t.Errorf("no_dcgm_series: %s", body)
	}

	// A scope failure's note can name the store's partition labels.
	stubGPUFleetRead(t, prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryScopeUnprovable, Reason: `cluster="secret-prod" did not match`,
		ClusterScope: &prometheuspkg.ClusterScope{}})
	_, body = getGPUsJSONRaw[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry", nil))
	if strings.Contains(string(body), "secret-prod") || strings.Contains(string(body), "clusterScope") {
		t.Errorf("scope details leaked: %s", body)
	}

	// A reading recorded for an earlier Pod of the same name is not this Pod's.
	fleet.Devices[0].Pod.UID = "uid-earlier"
	stubGPUFleetRead(t, fleet)
	resp = getGPUsJSON[GPUFleetTelemetryResponse](t, s.handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry", nil))
	if w, ok := telemetryByID(resp)["apps/Deployment/ml/trainer"]; !ok || w.Reading != nil || w.SharedPods != 0 {
		t.Errorf("stale UID reading: want an entry without a reading, got %+v (present %v)", w, ok)
	}
}

// Single-mode MIG Pods request slices under nvidia.com/gpu; they must not
// raise the whole-GPU count a workload's physical readings are measured against.
func TestGPUsTelemetryExpectedGPUsCountOnlyPhysicalPods(t *testing.T) {
	controller := true
	owner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "infer", UID: "uid-sts", Controller: &controller}
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "infer", UID: "uid-sts"}}
	node := gpuTestNode("gpu-1", map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "nvidia.com/gpu.count": "2"}, map[string]string{"nvidia.com/gpu": "2"}, true)
	gpu := map[string]string{"nvidia.com/gpu": "1"}
	seedGPUsTestCluster(t, []runtime.Object{node, sts, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		gpuTestPod("ml", "infer-0", "gpu-1", corev1.PodRunning, gpu, owner),
		gpuTestPod("ml", "infer-1", "gpu-1", corev1.PodRunning, gpu, owner),
	}, nil)
	pct := func(v float64) *float64 { return &v }
	stubGPUFleetRead(t, prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryAvailable, Devices: []prometheuspkg.GPUDeviceTelemetry{
		{Node: "gpu-1", UUID: "GPU-0", Fresh: true, ComputePercent: pct(40), ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
			Pod: &prometheuspkg.GPUPodRef{Namespace: "ml", Name: "infer-0", UID: "uid-ml-infer-0"}},
		{Node: "gpu-1", UUID: "GPU-1", MIGInstanceID: "1", MIGProfile: "1g.5gb", Fresh: true, ComputePercent: pct(90), ReadingScope: prometheuspkg.GPUReadingScopePod, Provenance: prometheuspkg.GPUProvenanceUIDVerified,
			Pod: &prometheuspkg.GPUPodRef{Namespace: "ml", Name: "infer-1", UID: "uid-ml-infer-1"}},
	}})
	resp := getGPUsJSON[GPUFleetTelemetryResponse](t, newTestServer(t).handleGPUsTelemetry, httptest.NewRequest(http.MethodGet, "/api/gpus/telemetry", nil))
	w := telemetryByID(resp)["apps/StatefulSet/ml/infer"]
	if w.Reading == nil || w.Reading.Devices != 1 || w.Reading.OtherUnitDevices != 1 || w.ExpectedDevices != 1 {
		t.Errorf("want 1 physical GPU expected and the MIG slice counted apart, got %+v reading %+v", w, w.Reading)
	}
}
