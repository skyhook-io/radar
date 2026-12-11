package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/prometheus"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const emptyVector = `{"status":"success","data":{"resultType":"vector","result":[]}}`

// gpuFakeProm answers the GPU engine's queries for one scenario and counts
// every query other than the connection probe.
func gpuFakeProm(t *testing.T, mode string) *atomic.Int32 {
	t.Helper()
	var queries atomic.Int32
	now := time.Now().Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		if q == "up" {
			_, _ = w.Write([]byte(probeOKBody))
			return
		}
		queries.Add(1)
		switch {
		case strings.HasPrefix(q, "label_replace(") && strings.Contains(q, "radar_dcgm_metric"):
			if mode == "query_failed" {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if mode == "no_dcgm_series" {
				_, _ = w.Write([]byte(emptyVector))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
		case strings.HasPrefix(q, "label_replace(") && strings.Contains(q, "radar_metric"):
			if mode == "scope_unprovable" {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
					`{"metric":{"radar_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO","cluster":"a"},"value":[1700000090,"1"]},` +
					`{"metric":{"radar_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO","cluster":"b"},"value":[1700000090,"1"]}]}}`))
				return
			}
			_, _ = w.Write([]byte(emptyVector))
		case mode == "available" && strings.Contains(q, "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"):
			_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[`+
				`{"metric":{"Hostname":"gpu-node","gpu":"0","UUID":"GPU-0","namespace":"ml","pod":"train-0","pod_uid":"uid-train"},"value":[%d,"0.64"]},`+
				`{"metric":{"Hostname":"gpu-node","gpu":"1","UUID":"GPU-1","namespace":"ml","pod":"trainer-rs-0","pod_uid":"uid-rs-pod"},"value":[%d,"0"]}]}}`, now, now)
		default:
			_, _ = w.Write([]byte(emptyVector))
		}
	}))
	t.Cleanup(srv.Close)
	installTestMetrics(t, srv.URL)
	return &queries
}

func initGPUTestCache(t *testing.T) {
	t.Helper()
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}
	one := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	ctrl := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train-0", UID: "uid-train"},
		Spec:       corev1.PodSpec{NodeName: "gpu-node", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: one, Limits: one}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	rsPod := pod.DeepCopy()
	rsPod.Name, rsPod.UID = "trainer-rs-0", "uid-rs-pod"
	rsPod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-rs", UID: "rs-uid", Controller: &ctrl}}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-node", Labels: map[string]string{"nvidia.com/gpu.count": "2", "nvidia.com/gpu.sharing-strategy": "none"}},
		Status:     corev1.NodeStatus{Capacity: gpu, Allocatable: gpu},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "cfg"}}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(ns, node, pod, rsPod, cm,
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-rs", UID: "rs-uid"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
}

func getResourceGPU(t *testing.T, kind, namespace, name string) (gpu json.RawMessage, gpuError, includeError string) {
	t.Helper()
	res, _, err := handleGetResource(t.Context(), nil, getResourceInput{Kind: kind, Namespace: namespace, Name: name, Include: "gpu", Context: "none"})
	if err != nil {
		t.Fatalf("get_resource %s: %v", kind, err)
	}
	var got struct {
		GPU          json.RawMessage `json:"gpu"`
		GPUError     string          `json:"gpuError"`
		IncludeError string          `json:"includeError"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	return got.GPU, got.GPUError, got.IncludeError
}

func restGPU(t *testing.T, path string) []byte {
	t.Helper()
	r := chi.NewRouter()
	prometheus.Routes{Capture: connectionruntime.CaptureMetrics}.RegisterRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	return rec.Body.Bytes()
}

// sameBody compares an MCP GPU body with the REST body for the same target, as
// gpuForModel bounds it, ignoring the fields read off each read's own clock,
// which can cross a second boundary between the two calls.
func sameBody(t *testing.T, mcpBody, restBody []byte) {
	t.Helper()
	var rest prometheus.GPUTelemetryResponse
	if err := json.Unmarshal(restBody, &rest); err != nil {
		t.Fatalf("decode %s: %v", restBody, err)
	}
	restBody, _ = json.Marshal(gpuForModel(rest))
	norm := func(b []byte) string {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("decode %s: %v", b, err)
		}
		delete(m, "evaluatedAt")
		devices, _ := m["devices"].([]any)
		for _, d := range devices {
			delete(d.(map[string]any), "sampleAgeSeconds")
		}
		out, _ := json.Marshal(m)
		return string(out)
	}
	if a, b := norm(mcpBody), norm(restBody); a != b {
		t.Fatalf("MCP and REST differ:\nmcp:  %s\nrest: %s", a, b)
	}
}

func TestGetResourceGPU_MatchesRESTInEveryState(t *testing.T) {
	initGPUTestCache(t)
	targets := []struct{ kind, namespace, name, path string }{
		{"Node", "", "gpu-node", "/prometheus/gpu/nodes/gpu-node"},
		{"Node", "ml", "gpu-node", "/prometheus/gpu/nodes/gpu-node"},
		{"Pod", "ml", "train-0", "/prometheus/gpu/workloads/Pod/ml/train-0"},
		{"ReplicaSet", "ml", "trainer-rs", "/prometheus/gpu/workloads/ReplicaSet/ml/trainer-rs"},
	}
	for _, mode := range []string{"available", "query_failed", "scope_unprovable", "no_dcgm_series", "no_series_for_target"} {
		t.Run(mode, func(t *testing.T) {
			gpuFakeProm(t, mode)
			for _, tc := range targets {
				gpu, gpuErr, _ := getResourceGPU(t, tc.kind, tc.namespace, tc.name)
				if gpu == nil {
					t.Fatalf("%s: no gpu body (gpuError=%q)", tc.kind, gpuErr)
				}
				var got prometheus.GPUTelemetryResponse
				if err := json.Unmarshal(gpu, &got); err != nil {
					t.Fatal(err)
				}
				if string(got.Status) != mode {
					t.Fatalf("%s: status = %q, want %q: %s", tc.kind, got.Status, mode, gpu)
				}
				sameBody(t, gpu, restGPU(t, tc.path))
				if mode == "available" && tc.kind == "ReplicaSet" {
					if len(got.Devices) != 1 || got.Devices[0].ComputePercent == nil || *got.Devices[0].ComputePercent != 0 || !got.Devices[0].Fresh {
						t.Fatalf("measured 0%% lost: %s", gpu)
					}
				}
			}
		})
	}
	t.Run("prometheus_unavailable", func(t *testing.T) {
		t.Cleanup(k8s.SetTestIntegrations(&connectionruntime.Set{}))
		for _, tc := range targets {
			gpu, _, _ := getResourceGPU(t, tc.kind, tc.namespace, tc.name)
			if !bytes.Contains(gpu, []byte(`"status":"prometheus_unavailable"`)) {
				t.Fatalf("%s: %s", tc.kind, gpu)
			}
			sameBody(t, gpu, restGPU(t, tc.path))
		}
	})
}

func TestGetResourceGPU_RouteGateDeniesWithoutQueries(t *testing.T) {
	initGPUTestCache(t)
	queries := gpuFakeProm(t, "available")
	prometheus.SetAuthGate(func(*http.Request, string, string, string, string) bool { return false })
	t.Cleanup(func() { prometheus.SetAuthGate(nil) })
	for _, tc := range []struct{ kind, namespace, name, path string }{
		{"Node", "", "gpu-node", "/prometheus/gpu/nodes/gpu-node"},
		{"Pod", "ml", "train-0", "/prometheus/gpu/workloads/Pod/ml/train-0"},
		{"ReplicaSet", "ml", "trainer-rs", "/prometheus/gpu/workloads/ReplicaSet/ml/trainer-rs"},
	} {
		gpu, _, _ := getResourceGPU(t, tc.kind, tc.namespace, tc.name)
		if !bytes.Contains(gpu, []byte(`"status":"access_denied"`)) {
			t.Fatalf("%s: %s", tc.kind, gpu)
		}
		sameBody(t, gpu, restGPU(t, tc.path))
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("denied callers sent %d Prometheus queries", n)
	}
}

// The route's gate must see the MCP caller: denying only a signed-in user's
// `list pods` refuses that user and no one else.
func TestGetResourceGPU_RouteGateSeesCaller(t *testing.T) {
	initGPUTestCache(t)
	queries := gpuFakeProm(t, "available")
	prometheus.SetAuthGate(func(r *http.Request, _, resource, _, verb string) bool {
		return pkgauth.UserFromContext(r.Context()) == nil || resource != "pods" || verb != "list"
	})
	t.Cleanup(func() { prometheus.SetAuthGate(nil) })
	denied := map[string]any{}
	attachGPUTelemetry(withClusterAdmin(t, "alice"), denied, "ReplicaSet", "apps", "ml", "trainer-rs")
	if gpu, _ := denied["gpu"].(gpuModelAnswer); gpu.Status != prometheus.GPUTelemetryAccessDenied {
		t.Fatalf("signed-in caller without list pods: %+v", denied)
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("denied caller sent %d Prometheus queries", n)
	}
	allowed := map[string]any{}
	attachGPUTelemetry(t.Context(), allowed, "ReplicaSet", "apps", "ml", "trainer-rs")
	if gpu, _ := allowed["gpu"].(gpuModelAnswer); gpu.Status != prometheus.GPUTelemetryAvailable {
		t.Fatalf("caller without a user: %+v", allowed)
	}
}

func TestGetResourceGPU_UnsupportedKinds(t *testing.T) {
	initGPUTestCache(t)
	queries := gpuFakeProm(t, "available")
	_, gpuErr, includeErr := getResourceGPU(t, "ConfigMap", "ml", "cfg")
	if gpuErr == "" || includeErr != "" {
		t.Fatalf("ConfigMap: gpuError=%q includeError=%q", gpuErr, includeErr)
	}
	collide := map[string]any{}
	attachGPUTelemetry(t.Context(), collide, "ReplicaSet", "example.com", "ml", "trainer-rs")
	if collide["gpuError"] == nil || collide["gpu"] != nil {
		t.Fatalf("look-alike CRD kind accepted: %+v", collide)
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("unsupported kinds sent %d Prometheus queries", n)
	}
	_, _, includeErr = getResourceGPU(t, "Pod", "ml", "train-0")
	if includeErr != "" {
		t.Fatalf("gpu reported as unknown: %q", includeErr)
	}
	res, _, err := handleGetResource(t.Context(), nil, getResourceInput{Kind: "Pod", Namespace: "ml", Name: "train-0", Include: "gpus", Context: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if body := extractText(t, res); !strings.Contains(body, "source, gpu, gpu-advisory)") {
		t.Fatalf("unknown include message does not list gpu: %s", body)
	}
}

// The skip is decided from the Pods the read would query, so a workload and
// its Pods never disagree, and from the Node signals the GPU engine uses.
func TestGetResourceGPU_NoGPUTargetsSkipPrometheus(t *testing.T) {
	ctrl := true
	owned := func(name, rs, uid string, spec corev1.PodSpec) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: name, UID: types.UID("uid-" + name),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs, UID: types.UID(uid), Controller: &ctrl}}},
			Spec:   spec,
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	cpu := corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}}}}
	gpu := corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}}}}}
	hamiMem := corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"nvidia.com/gpumem": resource.MustParse("4000")}}}}}
	hamiCores := corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"nvidia.com/gpucores": resource.MustParse("30")}}}}}
	hamiPct := corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"nvidia.com/gpumem-percentage": resource.MustParse("50")}}}}}
	claim := *cpu.DeepCopy()
	claim.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu"}}
	rs := func(name, uid string, template corev1.PodSpec) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: name, UID: types.UID(uid)}, Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: template}}}
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ml"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-node"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "plugin-down", Labels: map[string]string{"nvidia.com/gpu.count": "8"}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "gke-l4", Labels: map[string]string{"cloud.google.com/gke-accelerator": "nvidia-l4"}},
			Status: corev1.NodeStatus{Capacity: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("0")}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "hami-node", Annotations: map[string]string{"hami.io/node-nvidia-register": "GPU-0,10,24576,100,NVIDIA-L4,0,true"}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "hami-mem-0", UID: "uid-hami-mem-0"}, Spec: hamiMem, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "hami-cores-0", UID: "uid-hami-cores-0"}, Spec: hamiCores, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "hami-pct-0", UID: "uid-hami-pct-0"}, Spec: hamiPct, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "web-0", UID: "uid-web-0"}, Spec: cpu, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "claim-0", UID: "uid-claim-0"}, Spec: claim, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
		rs("web-rs", "uid-web-rs", cpu), owned("web-rs-a", "web-rs", "uid-web-rs", cpu), owned("web-rs-b", "web-rs", "uid-web-rs", cpu),
		// A template that dropped its GPU while a GPU Pod still runs.
		rs("rollout-rs", "uid-rollout-rs", cpu), owned("rollout-rs-a", "rollout-rs", "uid-rollout-rs", cpu), owned("rollout-rs-b", "rollout-rs", "uid-rollout-rs", gpu),
		// A template with only a GPU limit; its Pod carries the request Kubernetes copied from it.
		rs("limits-rs", "uid-limits-rs", corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}}}}}),
		owned("limits-rs-a", "limits-rs", "uid-limits-rs", gpu),
		rs("idle-rs", "uid-idle-rs", gpu),
	)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	queries := gpuFakeProm(t, "available")
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.Resources = []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "nodes", Kind: "Node", Verbs: metav1.Verbs{"get", "list"}}}}}
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)

	read := func(kind, group, namespace, name string) map[string]any {
		t.Helper()
		result := map[string]any{}
		attachGPUTelemetry(t.Context(), result, kind, group, namespace, name)
		if result["gpu"] == nil {
			t.Fatalf("%s %s: no gpu answer: %+v", kind, name, result)
		}
		return result
	}
	status := func(result map[string]any) string {
		return string(result["gpu"].(gpuModelAnswer).Status)
	}
	for _, tc := range []struct{ kind, group, namespace, name string }{
		{"Pod", "", "ml", "web-0"},
		{"ReplicaSet", "apps", "ml", "web-rs"},
		{"Node", "", "", "cpu-node"},
	} {
		result := read(tc.kind, tc.group, tc.namespace, tc.name)
		if got := result["gpu"].(gpuModelAnswer); got.Status != prometheus.GPUTelemetryNoGPURequested || got.Reason == "" {
			t.Fatalf("%s %s: %+v", tc.kind, tc.name, got)
		}
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("targets without a GPU sent %d Prometheus queries", n)
	}

	for _, tc := range []struct{ kind, group, namespace, name string }{
		{"ReplicaSet", "apps", "ml", "rollout-rs"},
		{"ReplicaSet", "apps", "ml", "limits-rs"},
		{"Pod", "", "ml", "claim-0"},
		{"Pod", "", "ml", "hami-mem-0"},
		{"Pod", "", "ml", "hami-cores-0"},
		{"Pod", "", "ml", "hami-pct-0"},
		{"Node", "", "", "plugin-down"},
		{"Node", "", "", "gke-l4"},
		{"Node", "", "", "hami-node"},
	} {
		before := queries.Load()
		if got := status(read(tc.kind, tc.group, tc.namespace, tc.name)); got == string(prometheus.GPUTelemetryNoGPURequested) || queries.Load() == before {
			t.Fatalf("%s %s was not read: status %s", tc.kind, tc.name, got)
		}
	}

	// A workload with no current Pods (scaled to zero, a CronJob between runs)
	// answers as the REST route does rather than claiming it uses no GPU.
	idle := read("ReplicaSet", "apps", "ml", "idle-rs")["gpu"].(gpuModelAnswer)
	var idleREST prometheus.GPUTelemetryResponse
	if err := json.Unmarshal(restGPU(t, "/prometheus/gpu/workloads/ReplicaSet/ml/idle-rs"), &idleREST); err != nil {
		t.Fatal(err)
	}
	if idle.Status != prometheus.GPUTelemetryNoSeriesForTarget || idle.Status != idleREST.Status {
		t.Fatalf("idle-rs: MCP status %s, REST status %s", idle.Status, idleREST.Status)
	}

	// Discovery that failed for resource.k8s.io cannot rule DRA out; a failure
	// in another group leaves the skip in place.
	failing := ""
	fd.PrependReactor("get", "resource", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failing == "" {
			return false, nil, nil
		}
		return true, nil, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: failing, Version: "v1"}: apierrors.NewServiceUnavailable("aggregated API down")}}
	})
	for _, tc := range []struct {
		group string
		skip  bool
	}{{"metrics.k8s.io", true}, {"resource.k8s.io", false}} {
		failing = tc.group
		_ = k8s.GetResourceDiscovery().Refresh()
		if got := status(read("Node", "", "", "cpu-node")); (got == string(prometheus.GPUTelemetryNoGPURequested)) != tc.skip {
			t.Fatalf("discovery failed for %s: status %s, want skip=%t", tc.group, got, tc.skip)
		}
	}
	failing = ""

	fd.Resources = append(fd.Resources, &metav1.APIResourceList{GroupVersion: "resource.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "resourceslices", Kind: "ResourceSlice", Verbs: metav1.Verbs{"get", "list"}}}})
	if err := k8s.GetResourceDiscovery().Refresh(); err != nil {
		t.Fatal(err)
	}
	if got := status(read("Node", "", "", "cpu-node")); got == string(prometheus.GPUTelemetryNoGPURequested) {
		t.Fatal("a Node on a cluster serving ResourceSlices was skipped")
	}

	// The REST route never skips.
	if body := restGPU(t, "/prometheus/gpu/workloads/Pod/ml/web-0"); bytes.Contains(body, []byte("no_gpu_requested")) {
		t.Fatalf("REST route skipped: %s", body)
	}
}

func TestGPUForModel_BoundsDevicesAndSummarizesAll(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	bytes := func(v int64) *int64 { return &v }
	var devices []prometheus.GPUDeviceTelemetry
	for i := range 70 {
		devices = append(devices, prometheus.GPUDeviceTelemetry{
			GPU: fmt.Sprint(i), Fresh: true, ComputePercent: pct(float64(100 - i)),
			FBUsedBytes: bytes(1), FBTotalBytes: bytes(4),
			DistinctPodUIDs: []string{"a", "b"},
		})
	}
	devices[5].Fresh = false
	devices[6].ComputePercent = nil
	devices[7].CoResidentPods = []prometheus.GPUPodRef{{Name: "p1"}, {Name: "p2"}, {Name: "p3"}, {Name: "p4"}, {Name: "p5"}}

	got := gpuForModel(prometheus.GPUTelemetryResponse{Status: prometheus.GPUTelemetryAvailable, Devices: devices})

	if got.DevicesShown != gpuDeviceLimit || len(got.Devices) != gpuDeviceLimit || !got.DevicesTruncated || !strings.Contains(got.Note, "64 of 70") {
		t.Fatalf("shown=%d len=%d truncated=%t note=%q", got.DevicesShown, len(got.Devices), got.DevicesTruncated, got.Note)
	}
	if got.Devices[0].GPU != "5" || got.Devices[1].GPU != "6" || got.Devices[2].GPU != "69" {
		t.Fatalf("order: %s, %s, %s; want stale 5, unread 6, then least used 69", got.Devices[0].GPU, got.Devices[1].GPU, got.Devices[2].GPU)
	}
	for _, d := range got.Devices {
		if d.GPU == "0" {
			t.Fatal("the busiest device survived a cut that should drop it")
		}
		if d.DistinctPodUIDs != nil {
			t.Fatal("Pod UID history kept")
		}
		if d.GPU == "7" && (len(d.CoResidentPods) != gpuCoResidentLimit || d.CoResidentPodsTotal != 5) {
			t.Fatalf("co-resident Pods not bounded: %+v", d)
		}
	}
	s := got.Summary
	if s == nil || s.Devices != 70 || s.Fresh != 69 || s.Stale != 1 || s.NoComputeReading != 1 || s.FBReadingDevices != 70 || s.FBTotalBytes != 280 {
		t.Fatalf("summary: %+v", s)
	}
	if *s.ComputePercentMax != 100 || *s.ComputePercentMin != 31 {
		t.Fatalf("summary compute min/max over fresh readings: %v / %v", *s.ComputePercentMin, *s.ComputePercentMax)
	}

	small := gpuForModel(prometheus.GPUTelemetryResponse{Status: prometheus.GPUTelemetryAvailable, Devices: devices[:8]})
	if small.DevicesTruncated || small.Note != "" || small.DevicesShown != 8 {
		t.Fatalf("an 8-GPU answer was cut: %+v", small)
	}
	empty := gpuForModel(prometheus.GPUTelemetryResponse{Status: prometheus.GPUTelemetryNoDCGMSeries, Devices: []prometheus.GPUDeviceTelemetry{}})
	if b, _ := json.Marshal(empty); !strings.Contains(string(b), `"devices":[]`) || empty.Summary != nil {
		t.Fatalf("empty answer: %s", b)
	}
}
