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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const emptyVector = `{"status":"success","data":{"resultType":"vector","result":[]}}`

// gpuFakeProm answers the GPU engine's queries for one scenario and counts
// every query other than the connection probe.
func gpuFakeProm(t *testing.T, mode string) *atomic.Int32 {
	t.Helper()
	var queries atomic.Int32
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
			if mode == "exporter_absent" {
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
			now := time.Now().Unix()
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

// sameBody compares two GPU bodies ignoring the fields read off each read's own
// clock, which can cross a second boundary between the two calls.
func sameBody(t *testing.T, mcpBody, restBody []byte) {
	t.Helper()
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
	for _, mode := range []string{"available", "query_failed", "scope_unprovable", "exporter_absent", "no_series_for_target"} {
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
	if gpu, _ := denied["gpu"].(json.RawMessage); !bytes.Contains(gpu, []byte(`"status":"access_denied"`)) {
		t.Fatalf("signed-in caller without list pods: %+v", denied)
	}
	if n := queries.Load(); n != 0 {
		t.Fatalf("denied caller sent %d Prometheus queries", n)
	}
	allowed := map[string]any{}
	attachGPUTelemetry(t.Context(), allowed, "ReplicaSet", "apps", "ml", "trainer-rs")
	if gpu, _ := allowed["gpu"].(json.RawMessage); !bytes.Contains(gpu, []byte(`"status":"available"`)) {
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
	if body := extractText(t, res); !strings.Contains(body, "source, gpu)") {
		t.Fatalf("unknown include message does not list gpu: %s", body)
	}
}
