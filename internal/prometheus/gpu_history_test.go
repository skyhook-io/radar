package prometheus

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/accelerators"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

// gpuHistoryBackend is a Prometheus holding one Deployment's current Pod
// (trainer-rs-new) and a replaced one (trainer-rs-old) on the same GPU.
type gpuHistoryBackend struct {
	mu      sync.Mutex
	queries []string

	noClusterLabel bool // kube_pod_info carries no cluster label
	noOwnership    bool // no retained kube_pod_owner
	noScopedDCGM   bool // DCGM series do not match the verified cluster scope
	ownershipError bool
	newPodMetric   string // compute metric the current Pod reports under
	oldPodNode     string // Node the replaced Pod ran on, when not the current one
}

func (b *gpuHistoryBackend) seen(substr string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, q := range b.queries {
		if strings.Contains(q, substr) {
			return true
		}
	}
	return false
}

func (b *gpuHistoryBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	q := r.Form.Get("query")
	if q == "up" {
		_, _ = w.Write([]byte(authProbeBody))
		return
	}
	b.mu.Lock()
	b.queries = append(b.queries, q)
	b.mu.Unlock()
	reply := func(kind string, rows ...string) {
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":%q,"result":[%s]}}`, kind, strings.Join(rows, ","))
	}
	now := time.Now().Unix()
	at := func(ago int64) int64 { return (now - ago) / 60 * 60 }
	oldNode := b.oldPodNode
	if oldNode == "" {
		oldNode = "gpu-node-1"
	}
	series := func(node, pod, uid, value string, agos ...int64) string {
		points := make([]string, len(agos))
		for i, ago := range agos {
			points[i] = fmt.Sprintf(`[%d,%q]`, at(ago), value)
		}
		return fmt.Sprintf(`{"metric":{"hostname":%q,"gpu":"0","UUID":"GPU-0","namespace":"alpha","pod":%q,"pod_uid":%q},"values":[%s]}`, node, pod, uid, strings.Join(points, ","))
	}
	newMetric := b.newPodMetric
	if newMetric == "" {
		newMetric = dcgmMetricGREngineUtilRatio
	}
	switch {
	case strings.Contains(q, "kube_pod_info") && strings.HasPrefix(q, "topk("):
		cluster := `,"cluster":"west"`
		if b.noClusterLabel {
			cluster = ""
		}
		reply("vector", fmt.Sprintf(`{"metric":{"namespace":"alpha","pod":"trainer-rs-new","uid":"uid-new"%s},"value":[%d,"1"]}`, cluster, now))
	case strings.HasPrefix(q, "count(") && strings.Contains(q, "owner"):
		if b.ownershipError {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if b.noOwnership || strings.Contains(q, ":relabel") {
			reply("matrix")
			return
		}
		reply("matrix", fmt.Sprintf(`{"metric":{},"values":[[%d,"1"],[%d,"1"]]}`, at(1800), at(60)))
	case strings.Contains(q, dcgmPresenceTagLabel):
		rows := []string{fmt.Sprintf(`{"metric":{"radar_dcgm_metric":%q},"value":[%d,"1"]}`, dcgmMetricGREngineUtilRatio, now)}
		if newMetric != dcgmMetricGREngineUtilRatio {
			rows = append(rows, fmt.Sprintf(`{"metric":{"radar_dcgm_metric":%q},"value":[%d,"1"]}`, newMetric, now))
		}
		reply("vector", rows...)
	case strings.Contains(q, "DCGM_FI_") && r.URL.Path == "/api/v1/query_range":
		joined := strings.Contains(q, "kube_pod_owner")
		if joined && b.noScopedDCGM {
			reply("matrix")
			return
		}
		var rows []string
		if joined && strings.Contains(q, dcgmMetricGREngineUtilRatio) {
			rows = append(rows, series(oldNode, "trainer-rs-old", "uid-old", "0.9", 1800, 1740))
		}
		if strings.Contains(q, newMetric) {
			rows = append(rows, series("gpu-node-1", "trainer-rs-new", "uid-new", "0.2", 120, 60))
		}
		reply("matrix", rows...)
	default:
		reply("vector")
	}
}

func gpuHistoryRoutes(t *testing.T, backend *gpuHistoryBackend, nodeLabels map[string]string) http.Handler {
	t.Helper()
	objects := []runtime.Object{
		gpuNode("gpu-node-1", "1", nodeLabels, nil, nil),
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer", UID: "trainer-uid"}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer-rs", UID: "trainer-rs-uid", OwnerReferences: []metav1.OwnerReference{scopeOwner("Deployment", "trainer")}}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "trainer-rs-new", UID: "uid-new", OwnerReferences: []metav1.OwnerReference{scopeOwner("ReplicaSet", "trainer-rs")}},
			Spec: corev1.PodSpec{NodeName: "gpu-node-1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
				Requests: resList("nvidia.com/gpu", "1")}}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(objects...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	srv := httptest.NewServer(backend)
	t.Cleanup(srv.Close)
	client := NewClient(nil, nil, "gpu-history-test", nil, false, k8s.GetResourceCache())
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	return metricsRouter(client)
}

func getGPUHistory(t *testing.T, h http.Handler, path string) GPUTelemetryResponse {
	t.Helper()
	rec := getMetrics(t, h, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, rec.Code, rec.Body.String())
	}
	var resp GPUTelemetryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

const gpuHistoryPath = "/prometheus/gpu/workloads/Deployment/alpha/trainer?range=1h&previousPods=true"

func TestGPUHistoryIncludesReplacedPods(t *testing.T) {
	backend := &gpuHistoryBackend{}
	h := gpuHistoryRoutes(t, backend, nil)
	resp := getGPUHistory(t, h, gpuHistoryPath)
	if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	dev := resp.Devices[0]
	if len(dev.Samples) != 4 || *dev.Samples[0].ComputePercent != 90 || *dev.Samples[3].ComputePercent != 20 {
		t.Fatalf("samples = %+v, want the replaced Pod's then the current Pod's", dev.Samples)
	}
}

func TestGPUHistoryReplacedPodIsNeverExclusive(t *testing.T) {
	h := gpuHistoryRoutes(t, &gpuHistoryBackend{}, nil)
	resp := getGPUHistory(t, h, gpuHistoryPath)
	if resp.History == nil || resp.History.Mode != "workload-history" || resp.History.Reason != "" {
		t.Fatalf("history = %+v", resp.History)
	}
	if got := resp.Devices[0].Sharing; got != accelerators.SharingUnknown {
		t.Fatalf("sharing with a replaced Pod = %q, want unknown", got)
	}
	current := getGPUHistory(t, h, strings.TrimSuffix(gpuHistoryPath, "&previousPods=true"))
	if current.History != nil || len(current.Devices[0].Samples) != 2 || current.Devices[0].Sharing != accelerators.SharingExclusive {
		t.Fatalf("a read without previousPods changed: %+v", current)
	}
}

func TestGPUHistorySaysWhenOnlyReplacedPodsMakeSharingUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		backend *gpuHistoryBackend
		labels  map[string]string
		path    string
		want    map[string]string
	}{
		"replaced Pod on the current Pod's GPU": {&gpuHistoryBackend{}, nil, gpuHistoryPath, map[string]string{"gpu-node-1": "unknown true"}},
		"replaced Pod on a Node that is gone":   {&gpuHistoryBackend{oldPodNode: "gpu-node-gone"}, nil, gpuHistoryPath, map[string]string{"gpu-node-gone": "unknown true", "gpu-node-1": "exclusive false"}},
		"sharing unknown for the current Pod":   {&gpuHistoryBackend{}, map[string]string{"nvidia.com/gpu.sharing-strategy": "unrecognized"}, gpuHistoryPath, map[string]string{"gpu-node-1": "unknown false"}},
		"current Pods only":                     {&gpuHistoryBackend{noOwnership: true}, nil, gpuHistoryPath, map[string]string{"gpu-node-1": "exclusive false"}},
		"a read that did not ask for replaced":  {&gpuHistoryBackend{}, nil, strings.TrimSuffix(gpuHistoryPath, "&previousPods=true"), map[string]string{"gpu-node-1": "exclusive false"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := map[string]string{}
			for _, dev := range getGPUHistory(t, gpuHistoryRoutes(t, tc.backend, tc.labels), tc.path).Devices {
				got[dev.Node] = fmt.Sprintf("%s %t", dev.Sharing, dev.SharingUnknownFromPreviousPods)
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("sharing by Node = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGPUHistoryKeepsSharedDeviceScope(t *testing.T) {
	h := gpuHistoryRoutes(t, &gpuHistoryBackend{}, map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing", "nvidia.com/gpu.replicas": "4"})
	dev := getGPUHistory(t, h, gpuHistoryPath).Devices[0]
	if dev.Sharing != accelerators.SharingTimeSliced || dev.ReadingScope != GPUReadingScopeDevice || dev.Pod != nil || len(dev.Samples) != 4 {
		t.Fatalf("shared device = %+v", dev)
	}
}

func TestGPUHistoryFallsBackToCurrentPods(t *testing.T) {
	for name, tc := range map[string]struct {
		backend *gpuHistoryBackend
		reason  string
	}{
		"no cluster proof":   {&gpuHistoryBackend{noClusterLabel: true}, historyScopeRemedy},
		"no ownership":       {&gpuHistoryBackend{noOwnership: true}, "Workload history needs retained kube-state-metrics Pod ownership"},
		"unscoped GPU store": {&gpuHistoryBackend{noScopedDCGM: true}, historyNoSamplesReason},
	} {
		t.Run(name, func(t *testing.T) {
			resp := getGPUHistory(t, gpuHistoryRoutes(t, tc.backend, nil), gpuHistoryPath)
			if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || len(resp.Devices[0].Samples) != 2 {
				t.Fatalf("resp = %+v, want the current Pod's two samples", resp)
			}
			if resp.History == nil || resp.History.Mode != "current-pods" || !strings.HasPrefix(resp.History.Reason, tc.reason) {
				t.Fatalf("history = %+v, want current-pods: %s", resp.History, tc.reason)
			}
			if resp.Devices[0].Sharing != accelerators.SharingExclusive {
				t.Fatalf("sharing = %q", resp.Devices[0].Sharing)
			}
		})
	}
}

func TestGPUHistoryFailedOwnershipLookupIsAFailedRead(t *testing.T) {
	backend := &gpuHistoryBackend{ownershipError: true}
	resp := getGPUHistory(t, gpuHistoryRoutes(t, backend, nil), gpuHistoryPath)
	if resp.Status != GPUTelemetryQueryFailed || !strings.HasPrefix(resp.Reason, "Historical ownership lookup failed") || resp.Devices == nil || len(resp.Devices) != 0 {
		t.Fatalf("resp = %+v, want a failed read", resp)
	}
	if resp.History == nil || resp.History.Mode != "unavailable" {
		t.Fatalf("history = %+v, want unavailable", resp.History)
	}
	if backend.seen("DCGM_FI_") {
		t.Fatal("current Pods were read in place of the history")
	}
}

func TestGPUHistoryOnlyForWorkloadsWithRetainedOwnership(t *testing.T) {
	backend := &gpuHistoryBackend{}
	h := gpuHistoryRoutes(t, backend, nil)
	for _, path := range []string{
		"/prometheus/gpu/workloads/ReplicaSet/alpha/trainer-rs?range=1h&previousPods=true",
		"/prometheus/gpu/workloads/Pod/alpha/trainer-rs-new?range=1h&previousPods=true",
		"/prometheus/gpu/nodes/gpu-node-1?range=1h&previousPods=true",
	} {
		if resp := getGPUHistory(t, h, path); resp.History != nil {
			t.Fatalf("%s history = %+v", path, resp.History)
		}
	}
	if backend.seen("kube_pod_owner") {
		t.Fatal("ownership was queried")
	}
}

func TestGPUHistoryDeniedCallerQueriesNothing(t *testing.T) {
	backend := &gpuHistoryBackend{}
	h := gpuHistoryRoutes(t, backend, nil)
	recordingGate(t, func(c gateCall) bool { return c.resource == "deployments" })
	rec := getMetrics(t, h, gpuHistoryPath)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "trainer-rs") {
		t.Fatalf("caller without list pods = %d: %s", rec.Code, rec.Body.String())
	}
	if len(backend.queries) != 0 {
		t.Fatalf("denied caller sent queries: %v", backend.queries)
	}
}

func TestGPUHistoryNodeRangeRedactsPods(t *testing.T) {
	h := gpuHistoryRoutes(t, &gpuHistoryBackend{}, nil)
	recordingGate(t, func(c gateCall) bool { return c.resource == "nodes" && c.verb == "get" })
	rec := getMetrics(t, h, "/prometheus/gpu/nodes/gpu-node-1?range=1h")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "trainer-rs") || strings.Contains(rec.Body.String(), "uid-new") {
		t.Fatalf("node range = %d: %s", rec.Code, rec.Body.String())
	}
	var resp GPUTelemetryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Devices) != 1 || !resp.Devices[0].PodAccessWithheld || len(resp.Devices[0].Samples) != 2 {
		t.Fatalf("devices = %+v", resp.Devices)
	}
}

func TestGPURangeNamesOtherComputeMetric(t *testing.T) {
	h := gpuHistoryRoutes(t, &gpuHistoryBackend{newPodMetric: dcgmMetricDevGPUUtilRatio}, nil)
	dev := getGPUHistory(t, h, gpuHistoryPath).Devices[0]
	if dev.ComputeMetricFamily != GPUMetricDevGPUUtilRatio || len(dev.Samples) != 4 {
		t.Fatalf("device = %+v", dev)
	}
	for i, want := range []GPUMetricFamily{GPUMetricGREngineUtilRatio, GPUMetricGREngineUtilRatio, "", ""} {
		if got := dev.Samples[i].ComputeMetricFamily; got != want {
			t.Fatalf("sample %d family = %q, want %q", i, got, want)
		}
	}
}
