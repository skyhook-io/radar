package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/auth"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
)

var (
	advisoryT1 = time.Unix(1700086280, 0) // gpu-1's read
	advisoryT2 = time.Unix(1700085860, 0) // gpu-2's read, older
)

func exclusiveGPUTestNode(name string) *corev1.Node {
	return gpuTestNode(name, map[string]string{
		"nvidia.com/gpu.product":          "NVIDIA-L4",
		"nvidia.com/gpu.count":            "8",
		"nvidia.com/gpu.replicas":         "1",
		"nvidia.com/gpu.sharing-strategy": "none",
	}, map[string]string{"nvidia.com/gpu": "8"}, true)
}

// seedGPUAdvisoryCluster: three exclusive L4 nodes. In ml: a Deployment's Pod
// whose GPU is compute-quiet, a busy Pod, an inference server, a Pod whose
// readings carry no pod_uid, a Pod whose decision is for an earlier
// incarnation, a Pod on a node not read yet and an unscheduled Pod. In
// secret: a compute-quiet Pod on gpu-2, read earlier than gpu-1.
func seedGPUAdvisoryCluster(t *testing.T) {
	t.Helper()
	ctrl := true
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer", UID: "dep-uid"}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-abc", UID: "rs-uid",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "trainer", UID: "dep-uid", Controller: &ctrl}}}}
	gpu := map[string]string{"nvidia.com/gpu": "1"}
	objs := []runtime.Object{
		exclusiveGPUTestNode("gpu-1"), exclusiveGPUTestNode("gpu-2"), exclusiveGPUTestNode("gpu-3"),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "secret"}},
		dep, rs,
		gpuTestPod("ml", "trainer-abc-0", "gpu-1", corev1.PodRunning, gpu, &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-abc", UID: "rs-uid", Controller: &ctrl}),
		gpuTestPod("ml", "busy-0", "gpu-1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "serve-0", "gpu-1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "nouid-0", "gpu-1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "stale-0", "gpu-1", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "train-1", "gpu-3", corev1.PodRunning, gpu, nil),
		gpuTestPod("ml", "waiting-0", "", corev1.PodPending, gpu, nil),
		gpuTestPod("secret", "hidden-0", "gpu-2", corev1.PodRunning, gpu, nil),
	}
	seedGPUsTestCluster(t, objs, nil)
}

func quietDecision(node, uuid, ns, pod, uid string) prometheuspkg.GPUAdvisoryDevice {
	p50, p95 := 0.0, 1.2
	return prometheuspkg.GPUAdvisoryDevice{
		Node: node, GPU: "0", UUID: uuid, ModelName: "NVIDIA L4", Sharing: accelerators.SharingExclusive,
		Pod: &prometheuspkg.GPUPodRef{Namespace: ns, Name: pod, UID: uid}, ComputeMetricFamily: prometheuspkg.GPUMetricGREngineActive,
		Fire: true, WindowStart: advisoryT1.Add(-24 * time.Hour).Unix(), WindowEnd: advisoryT1.Unix(), P50Percent: &p50, P95Percent: &p95,
	}
}

func suppressedDecision(node, uuid, ns, pod, uid string, reason gpuadvisory.Reason) prometheuspkg.GPUAdvisoryDevice {
	return prometheuspkg.GPUAdvisoryDevice{
		Node: node, GPU: "1", UUID: uuid, ModelName: "NVIDIA L4", Sharing: accelerators.SharingExclusive,
		Pod: &prometheuspkg.GPUPodRef{Namespace: ns, Name: pod, UID: uid}, ComputeMetricFamily: prometheuspkg.GPUMetricGREngineActive, Reason: reason,
	}
}

func gpuAdvisoryFleetFixture() prometheuspkg.GPUFleetSnapshot {
	return prometheuspkg.GPUFleetSnapshot{
		Status:              prometheuspkg.GPUFleetAvailable,
		Settings:            prometheuspkg.GPUFleetSettings{RefreshInterval: 10 * time.Minute, PassDeadline: 3 * time.Minute, IdleStop: 30 * time.Minute},
		LastRefreshAt:       advisoryT1,
		LastRefreshDuration: 95 * time.Second,
		Nodes: map[string]prometheuspkg.GPUFleetNode{
			"gpu-1": {EvaluatedAt: advisoryT1, LastAttemptAt: advisoryT1, Status: prometheuspkg.GPUTelemetryAvailable, Devices: []prometheuspkg.GPUAdvisoryDevice{
				quietDecision("gpu-1", "GPU-a", "ml", "trainer-abc-0", "uid-ml-trainer-abc-0"),
				suppressedDecision("gpu-1", "GPU-b", "ml", "busy-0", "uid-ml-busy-0", gpuadvisory.ReasonActive),
				suppressedDecision("gpu-1", "GPU-c", "ml", "serve-0", "uid-ml-serve-0", gpuadvisory.ReasonServing),
				suppressedDecision("gpu-1", "GPU-d", "ml", "nouid-0", "", gpuadvisory.ReasonNoPodUID),
				quietDecision("gpu-1", "GPU-e", "ml", "stale-0", "uid-earlier-incarnation"),
			}},
			// gpu-2's latest read failed; its earlier decision still counts.
			"gpu-2": {EvaluatedAt: advisoryT2, LastAttemptAt: advisoryT1, LastError: prometheuspkg.GPUTelemetryQueryFailed, Status: prometheuspkg.GPUTelemetryAvailable, Devices: []prometheuspkg.GPUAdvisoryDevice{
				quietDecision("gpu-2", "GPU-f", "secret", "hidden-0", "uid-secret-hidden-0"),
			}},
		},
	}
}

func withFleet(s *Server, fleet prometheuspkg.GPUFleetSnapshot, err error) *int {
	calls := new(int)
	s.gpuFleetSnapshot = func(context.Context) (prometheuspkg.GPUFleetSnapshot, error) {
		*calls++
		return fleet, err
	}
	return calls
}

func getAdvisories(t *testing.T, s *Server, req *http.Request) (GPUAdvisoriesResponse, []byte) {
	t.Helper()
	return getGPUsJSONRaw[GPUAdvisoriesResponse](t, s.handleGPUsAdvisories, req)
}

func mlScopedPerms(canListNodes bool) *auth.UserPermissions {
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"ml"}}
	perms.SetCanI("list", "", "nodes", "", canListNodes)
	perms.SetCanI("list", "", "pods", "", false)
	perms.SetCanI("list", "", "pods", "ml", true)
	perms.SetCanI("get", "", "pods", "ml", true)
	perms.SetCanI("get", "apps", "replicasets", "ml", true)
	perms.SetCanI("get", "apps", "deployments", "ml", true)
	return perms
}

func TestGPUAdvisoriesOffUntilTheOperatorTurnsThemOn(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	calls := withFleet(s, gpuAdvisoryFleetFixture(), nil)
	rec := httptest.NewRecorder()
	s.handleGPUsAdvisories(rec, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if rec.Code != http.StatusNotFound || *calls != 0 {
		t.Fatalf("status %d, fleet reads %d; want 404 without starting the read", rec.Code, *calls)
	}
}

func TestGPUAdvisoriesClusterWideCaller(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))

	if resp.Status != "available" || resp.Mode != "on" || resp.ClassSplit != "available" || resp.LowerBound {
		t.Fatalf("envelope = %s", body)
	}
	if len(resp.Classes) != 1 {
		t.Fatalf("classes = %+v", resp.Classes)
	}
	c := resp.Classes[0]
	wantReasons := map[string]int64{"serving": 1, "no_pod_uid": 1, gpuAdvisoryNoReading: 1, gpuAdvisoryNotEvaluated: 1}
	if c.Requested != 7 || c.ComputeQuiet != 2 || c.Active != 1 || c.NotJudged != 4 || c.Requested != c.Active+c.ComputeQuiet+c.NotJudged || !equalCounts(c.NotJudgedByReason, wantReasons) {
		t.Fatalf("class split = %+v", c)
	}
	if resp.ComputeQuietGPUs != 2 || resp.Coverage.Judged != 3 || resp.Coverage.Total == nil || *resp.Coverage.Total != 7 ||
		resp.Coverage.OldestEvaluatedAt == nil || *resp.Coverage.OldestEvaluatedAt != advisoryT2.Unix() {
		t.Fatalf("counts = %d quiet, coverage %+v", resp.ComputeQuietGPUs, resp.Coverage)
	}
	if strings.Contains(string(body), "uid-earlier-incarnation") {
		t.Fatalf("a decision for an earlier Pod incarnation was kept: %s", body)
	}

	// The Deployment row uses the Workloads tab's ID.
	workloads := getGPUsJSON[GPUWorkloadsResponse](t, s.handleGPUsWorkloads, httptest.NewRequest(http.MethodGet, "/api/gpus/workloads", nil))
	ids := map[string]bool{}
	for _, w := range workloads.Items {
		ids[w.ID] = true
	}
	if resp.RowsTotal != 2 || len(resp.Rows) != 2 {
		t.Fatalf("rows = %+v", resp.Rows)
	}
	for _, row := range resp.Rows {
		if !ids[row.WorkloadID] || row.ComputeQuietGPUs != 1 || len(row.GPUs) != 1 || !row.GPUs[0].Fire {
			t.Fatalf("row %+v does not match a Workloads row (%v)", row, ids)
		}
	}
	if dep := resp.Rows[1]; dep.Workload.Kind != "Deployment" || dep.Workload.Name != "trainer" || dep.GPUs[0].EvaluatedAt != advisoryT1.Unix() {
		t.Fatalf("Deployment row = %+v", dep)
	}
	if f := resp.Fleet; *f.NodesFailing != 1 || *f.NodesWaiting != 3 || *f.LastRefreshDurationSeconds != 95 || *f.LastRefreshAt != advisoryT1.Unix() {
		t.Fatalf("fleet = %+v", f)
	}
	writeAdvisoriesGolden(t, "gpu-advisories-cluster-wide.json", body)
}

func TestGPUAdvisoriesFleetHealthCountsTheCallersNodes(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	fresh := time.Now().Add(-time.Minute)
	fleet := gpuAdvisoryFleetFixture()
	fleet.FailedPasses = 2
	n := fleet.Nodes["gpu-1"]
	n.LastAttemptAt = fresh
	fleet.Nodes["gpu-1"] = n
	s := newTestServer(t)
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories?namespaces=ml", nil))
	// gpu-1 was attempted a minute ago; gpu-3 was never read.
	if f := resp.Fleet; *f.NodesWaiting != 1 || *f.NodesFailing != 0 || f.FailedPasses == nil || *f.FailedPasses != 2 {
		t.Fatalf("fleet = %+v: %s", f, body)
	}
	withFleet(s, prometheuspkg.GPUFleetSnapshot{Status: prometheuspkg.GPUFleetPodCacheScoped}, nil)
	if resp, _ := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil)); *resp.Fleet.NodesWaiting != 0 {
		t.Fatalf("a read that never runs has %d Nodes waiting", *resp.Fleet.NodesWaiting)
	}
}

func TestGPUAdvisoriesNamespaceScopedCallerSeesNothingOfHiddenNamespaces(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("alice", nil, mlScopedPerms(true))
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, body := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "alice"}))

	for _, hidden := range []string{"secret", "hidden-0", "gpu-2", "GPU-f", "1700085860"} {
		if strings.Contains(string(body), hidden) {
			t.Fatalf("hidden namespace leaked %q: %s", hidden, body)
		}
	}
	if len(resp.Classes) != 1 {
		t.Fatalf("classes = %+v", resp.Classes)
	}
	c := resp.Classes[0]
	if c.Requested != 6 || c.ComputeQuiet != 1 || c.Active != 1 || c.NotJudged != 4 {
		t.Fatalf("class split = %+v", c)
	}
	if resp.ComputeQuietGPUs != 1 || resp.Coverage.Judged != 2 || *resp.Coverage.Total != 6 || *resp.Coverage.OldestEvaluatedAt != advisoryT1.Unix() {
		t.Fatalf("counts = %d quiet, coverage %+v", resp.ComputeQuietGPUs, resp.Coverage)
	}
	if resp.RowsTotal != 1 || resp.Rows[0].Workload.Name != "trainer" {
		t.Fatalf("rows = %+v", resp.Rows)
	}
	if f := resp.Fleet; *f.NodesFailing != 0 || *f.NodesWaiting != 2 || f.FailedPasses != nil || f.LastRefreshAt != nil || f.LastRefreshDurationSeconds != nil {
		t.Fatalf("fleet = %+v, want only gpu-1 and gpu-3 counted and no whole-read figures, which hidden Nodes move", f)
	}
	writeAdvisoriesGolden(t, "gpu-advisories-namespace-scoped.json", body)
}

func TestGPUAdvisoriesCallerWithoutNodeAccessGetsRowsButNoClassSplit(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("bob", nil, mlScopedPerms(false))
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, body := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "bob"}))
	if resp.ClassSplit != "needs_node_access" || len(resp.Classes) != 0 || resp.Coverage.Total != nil {
		t.Fatalf("a caller without Node access got a class split: %s", body)
	}
	if resp.ComputeQuietGPUs != 1 || resp.Coverage.Judged != 2 || resp.RowsTotal != 1 || resp.Rows[0].Workload.Name != "trainer" {
		t.Fatalf("rows and counts = %s", body)
	}
	if strings.Contains(string(body), "hidden-0") {
		t.Fatalf("hidden namespace leaked: %s", body)
	}
	if f := resp.Fleet; f.NodesWaiting != nil || f.NodesFailing != nil {
		t.Fatalf("Node counts without proven exclusive GPUs: %+v", f)
	}
	writeAdvisoriesGolden(t, "gpu-advisories-no-node-access.json", body)
}

func TestGPUAdvisoriesClusterPodsWithoutNodeAccessWithholdsFleetHealth(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newAuthServer(auth.Config{Mode: "proxy"})
	perms := &auth.UserPermissions{}
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "pods", "", true)
	s.seedUserPerms("carol", nil, perms)
	fleet := gpuAdvisoryFleetFixture()
	fleet.FailedPasses = 2
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "carol"}))
	if resp.ClassSplit != "needs_node_access" || resp.Coverage.Total != nil {
		t.Fatalf("caller without Node access got class split: %s", body)
	}
	if resp.Coverage.Judged != 3 || resp.Coverage.RetainedJudged != 1 {
		t.Fatalf("caller-visible decisions/retainedJudged lost: %+v", resp.Coverage)
	}
	if f := resp.Fleet; f.FailedPasses != nil || f.LastRefreshAt != nil || f.LastRefreshDurationSeconds != nil || f.NodesWaiting != nil || f.NodesFailing != nil {
		t.Fatalf("fleet health exposed without Node access: %+v", f)
	}
	if !strings.Contains(string(body), `"fleet":{}`) {
		t.Fatalf("expected empty fleet object in JSON, got %s", body)
	}
}

func TestGPUAdvisoriesWithoutNodeAccessCountNotJudgedReasonsOverTheirOwnGPUs(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	fleet := gpuAdvisoryFleetFixture()
	// Hidden gpu-2 (secret/hidden-0 only) failed; the caller's gpu-3 has no DCGM.
	fleet.Nodes["gpu-2"] = prometheuspkg.GPUFleetNode{EvaluatedAt: advisoryT2, Status: prometheuspkg.GPUTelemetryQueryFailed}
	fleet.Nodes["gpu-3"] = prometheuspkg.GPUFleetNode{EvaluatedAt: advisoryT1, Status: prometheuspkg.GPUTelemetryNoDCGMSeries}
	hidden := suppressedDecision("gpu-1", "GPU-h", "secret", "hidden-1", "uid-h", gpuadvisory.ReasonNoPodUID)
	g1 := fleet.Nodes["gpu-1"]
	g1.Devices = append(append([]prometheuspkg.GPUAdvisoryDevice{}, g1.Devices...), hidden)
	fleet.Nodes["gpu-1"] = g1
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("bob", nil, mlScopedPerms(false))
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "bob"}))
	// serve-0 serving, nouid-0 no pod_uid, stale-0's decision is another
	// incarnation's (no_reading), train-1 on gpu-3 without DCGM.
	want := map[string]int64{"serving": 1, "no_pod_uid": 1, "no_reading": 1, "no_dcgm_series": 1}
	if !equalCounts(resp.NotJudgedByReason, want) {
		t.Fatalf("notJudgedByReason = %v, want %v (only bob's own GPUs): %s", resp.NotJudgedByReason, want, body)
	}

	// A caller with Node access reads the reasons from the class split.
	s.seedUserPerms("carol", nil, mlScopedPerms(true))
	resp, _ = getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "carol"}))
	if resp.NotJudgedByReason != nil {
		t.Fatalf("notJudgedByReason set beside a class split: %v", resp.NotJudgedByReason)
	}
}

func TestGPUAdvisoriesNamespaceFilter(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories?namespaces=secret", nil))
	if resp.ComputeQuietGPUs != 1 || len(resp.Classes) != 1 || resp.Classes[0].Requested != 1 || resp.RowsTotal != 1 || resp.Rows[0].Workload.Name != "hidden-0" {
		t.Fatalf("namespace filter = %s", body)
	}
}

func TestGPUAdvisoriesValidationListsEveryJudgedGPU(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "validation")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, _ := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories?namespaces=ml", nil))
	reasons := map[string]bool{}
	for _, row := range resp.Rows {
		for _, g := range row.GPUs {
			reasons[gpuDecisionOutcome(g.GPUAdvisoryDevice)] = true
		}
	}
	if resp.Mode != "validation" || !reasons["fire"] || !reasons["activity_above_threshold"] || !reasons["serving"] || !reasons["no_pod_uid"] || len(resp.Rows) != 4 {
		t.Fatalf("validation rows = %+v", resp.Rows)
	}
}

func TestGPUAdvisoriesUnavailableReadsCountEveryGPUAsNotJudged(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	for name, c := range map[string]struct {
		fleet  prometheuspkg.GPUFleetSnapshot
		err    error
		status string
	}{
		"Radar watches some namespaces only": {fleet: prometheuspkg.GPUFleetSnapshot{Status: prometheuspkg.GPUFleetPodCacheScoped}, status: "pod_cache_scoped"},
		"no Prometheus":                      {err: prometheuspkg.ErrPrometheusUnavailable, status: "prometheus_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t)
			withFleet(s, c.fleet, c.err)
			resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
			if resp.Status != c.status || len(resp.Classes) != 1 || resp.Classes[0].NotJudged != 7 || resp.Classes[0].NotJudgedByReason[c.status] != 7 || resp.ComputeQuietGPUs != 0 || len(resp.Rows) != 0 {
				t.Fatalf("response = %s", body)
			}
		})
	}
}

func TestGPUAdvisoriesUnreachablePrometheusKeepsEarlierDecisions(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	s := newTestServer(t)
	fleet := gpuAdvisoryFleetFixture()
	fleet.Status = prometheuspkg.GPUFleetPrometheusUnavailable
	for name, n := range fleet.Nodes {
		n.LastError = prometheuspkg.GPUTelemetryPrometheusUnavailable
		fleet.Nodes[name] = n
	}
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if resp.Status != "prometheus_unavailable" || resp.ComputeQuietGPUs != 2 || len(resp.Rows) != 2 || resp.Coverage.Judged != 3 ||
		resp.Coverage.OldestEvaluatedAt == nil || *resp.Coverage.OldestEvaluatedAt != advisoryT2.Unix() {
		t.Fatalf("response = %s", body)
	}
}

func TestGPUAdvisoriesClusterWithoutGPUsNeverStartsTheRead(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUsTestCluster(t, []runtime.Object{gpuTestNode("cpu-1", nil, map[string]string{"cpu": "8"}, true)}, nil)
	s := newTestServer(t)
	calls := withFleet(s, gpuAdvisoryFleetFixture(), nil)
	resp, _ := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if *calls != 0 || resp.ComputeQuietGPUs != 0 || resp.Coverage.Total == nil || *resp.Coverage.Total != 0 {
		t.Fatalf("fleet reads %d, response %+v", *calls, resp)
	}
}

func equalCounts(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// writeAdvisoriesGolden compares body (generatedAt blanked) to testdata/name;
// UPDATE_GOLDEN=1 rewrites it.
func writeAdvisoriesGolden(t *testing.T, name string, body []byte) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	doc["generatedAt"] = "<generatedAt>"
	got, _ := json.MarshalIndent(doc, "", "  ")
	got = append(got, '\n')
	path := "testdata/" + name
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s changed; rerun with UPDATE_GOLDEN=1 if intended\ngot:\n%s", path, got)
	}
}

func TestGPUAdvisoriesOversizedRequestIsCountedNotLooped(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	pod := gpuTestPod("ml", "huge-0", "gpu-1", corev1.PodPending, map[string]string{"nvidia.com/gpu": "4000000000"}, nil)
	seedGPUsTestCluster(t, []runtime.Object{exclusiveGPUTestNode("gpu-1"), pod}, nil)
	s := newTestServer(t)
	withFleet(s, prometheuspkg.GPUFleetSnapshot{Status: prometheuspkg.GPUFleetAvailable}, nil)
	start := time.Now()
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if time.Since(start) > 5*time.Second || len(resp.Classes) != 1 || resp.Classes[0].NotJudgedByReason[gpuAdvisoryNotEvaluated] != 4000000000 {
		t.Fatalf("took %s: %s", time.Since(start), body)
	}
}

func TestGPUAdvisoryMIGDecisionsNeverTakeAWholeGPUsPlace(t *testing.T) {
	pod := gpuTestPod("ml", "mixed-0", "gpu-1", corev1.PodRunning, nil, nil)
	mig := suppressedDecision("gpu-1", "GPU-a", "ml", "mixed-0", string(pod.UID), gpuadvisory.ReasonMIG)
	mig.MIGProfile = "1g.10gb"
	whole := quietDecision("gpu-1", "GPU-b", "ml", "mixed-0", string(pod.UID))
	got := podGPUDecisions([]prometheuspkg.GPUAdvisoryDevice{mig, whole}, pod)
	if len(got) != 1 || !got[0].Fire {
		t.Fatalf("decisions = %+v, want only the whole GPU's", got)
	}
}

func TestGPUAdvisoriesWithoutNodeAccessCountNoMoreThanRequested(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	fleet := gpuAdvisoryFleetFixture()
	n := fleet.Nodes["gpu-1"]
	extra := quietDecision("gpu-1", "GPU-z", "ml", "trainer-abc-0", "uid-ml-trainer-abc-0")
	n.Devices = append(append([]prometheuspkg.GPUAdvisoryDevice{}, n.Devices...), extra)
	fleet.Nodes["gpu-1"] = n
	s := newAuthServer(auth.Config{Mode: "proxy"})
	s.seedUserPerms("bob", nil, mlScopedPerms(false))
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "bob"}))
	if resp.ComputeQuietGPUs != 1 || len(resp.Rows) != 1 || len(resp.Rows[0].GPUs) != 1 {
		t.Fatalf("a one-GPU Pod counted more than one GPU: %s", body)
	}
}

func TestGPUAdvisoriesFreshnessIgnoresExpiredNodesAndTracksRetainedWithoutNodeAccess(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	seedGPUAdvisoryCluster(t)
	fleet := gpuAdvisoryFleetFixture()
	// Add a third node whose decision expired hours ago; it must not poison oldestEvaluatedAt
	// or count toward retainedJudged when its GPUs are no longer judged.
	expiredAt := advisoryT1.Add(-3 * time.Hour)
	fleet.Nodes["gpu-2"] = prometheuspkg.GPUFleetNode{
		EvaluatedAt: expiredAt, LastAttemptAt: advisoryT1, LastError: prometheuspkg.GPUTelemetryQueryFailed,
		Status: prometheuspkg.GPUFleetNodeExpired,
	}
	s := newTestServer(t)
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if resp.Coverage.OldestEvaluatedAt == nil || *resp.Coverage.OldestEvaluatedAt != advisoryT1.Unix() {
		t.Fatalf("oldestEvaluatedAt = %v, want fresh gpu-1 %d (not expired gpu-2): %s", resp.Coverage.OldestEvaluatedAt, advisoryT1.Unix(), body)
	}
	if resp.Coverage.RetainedJudged != 0 {
		t.Fatalf("retainedJudged = %d, want 0 when failing node is expired: %s", resp.Coverage.RetainedJudged, body)
	}

	// Now mark gpu-1 (which holds bob's judged GPUs) as failing while retaining decisions,
	// and verify a caller without Node access still receives retainedJudged > 0.
	n1 := fleet.Nodes["gpu-1"]
	n1.LastError = prometheuspkg.GPUTelemetryQueryFailed
	fleet.Nodes["gpu-1"] = n1
	authSrv := newAuthServer(auth.Config{Mode: "proxy"})
	authSrv.seedUserPerms("bob", nil, mlScopedPerms(false))
	withFleet(authSrv, fleet, nil)
	bobResp, bobBody := getAdvisories(t, authSrv, requestWithUser(http.MethodGet, "/api/gpus/advisories", &auth.User{Username: "bob"}))
	if bobResp.Coverage.RetainedJudged != 2 || bobResp.Fleet.NodesFailing != nil {
		t.Fatalf("no-node-access caller on failing node: retainedJudged=%d nodesFailing=%v body=%s", bobResp.Coverage.RetainedJudged, bobResp.Fleet.NodesFailing, bobBody)
	}
}

func TestGPUAdvisoriesTerminatingPodDoesNotFire(t *testing.T) {
	t.Setenv("RADAR_GPU_ADVISORY", "on")
	gpu := map[string]string{"nvidia.com/gpu": "1"}
	pod := gpuTestPod("ml", "dying-0", "gpu-1", corev1.PodRunning, gpu, nil)
	now := metav1.NewTime(advisoryT1)
	pod.DeletionTimestamp = &now
	seedGPUsTestCluster(t, []runtime.Object{exclusiveGPUTestNode("gpu-1"), pod}, nil)
	fleet := prometheuspkg.GPUFleetSnapshot{
		Status: prometheuspkg.GPUFleetAvailable,
		Nodes: map[string]prometheuspkg.GPUFleetNode{
			"gpu-1": {EvaluatedAt: advisoryT1, LastAttemptAt: advisoryT1, Status: prometheuspkg.GPUTelemetryAvailable, Devices: []prometheuspkg.GPUAdvisoryDevice{
				quietDecision("gpu-1", "GPU-a", "ml", "dying-0", string(pod.UID)),
			}},
		},
	}
	s := newTestServer(t)
	withFleet(s, fleet, nil)
	resp, body := getAdvisories(t, s, httptest.NewRequest(http.MethodGet, "/api/gpus/advisories", nil))
	if resp.ComputeQuietGPUs != 0 || len(resp.Rows) != 0 {
		t.Fatalf("terminating Pod fired: %s", body)
	}
	if len(resp.Classes) != 1 || resp.Classes[0].Requested != 1 || resp.Classes[0].NotJudgedByReason[gpuAdvisoryTerminating] != 1 {
		t.Fatalf("terminating Pod should stay in Requested as notJudged(terminating): %s", body)
	}
}
