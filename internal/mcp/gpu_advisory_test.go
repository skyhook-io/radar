package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// gpuAdvisoryProm serves one Pod's quiet, uid-verified GPU over the advisory
// window and counts the queries it answers.
func gpuAdvisoryProm(t *testing.T) (*prometheus.Client, func() int) {
	t.Helper()
	var mu sync.Mutex
	queries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		if r.URL.Path == "/api/v1/query" && q == "up" {
			_, _ = w.Write([]byte(probeOKBody))
			return
		}
		mu.Lock()
		queries++
		mu.Unlock()
		switch {
		case strings.HasPrefix(q, "label_replace(") && strings.Contains(q, "radar_dcgm_metric"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
		case r.URL.Path == "/api/v1/query_range" && strings.Contains(q, "DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"):
			end := time.Now().Truncate(time.Minute)
			var vals []string
			for ts := end.Add(-24 * time.Hour); !ts.After(end); ts = ts.Add(time.Minute) {
				vals = append(vals, fmt.Sprintf(`[%d,"0.01"]`, ts.Unix()))
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"Hostname":"n1","gpu":"0","UUID":"GPU-0","namespace":"ml","pod":"train-0","pod_uid":"uid-train"},"values":[` + strings.Join(vals, ",") + `]}]}}`))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return installTestMetrics(t, srv.URL), func() int {
		mu.Lock()
		defer mu.Unlock()
		return queries
	}
}

func TestGetResourceGPUAdvisory_ParityToggleAndGate(t *testing.T) {
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	ctrl := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train-0", UID: "uid-train"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: gpu, Limits: gpu}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	rsPod := pod.DeepCopy()
	rsPod.Name, rsPod.UID = "trainer-rs-0", "uid-rs-pod"
	rsPod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-rs", UID: "rs-uid", Controller: &ctrl}}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"nvidia.com/gpu.count": "1", "nvidia.com/gpu.sharing-strategy": "none"}},
		Status:     corev1.NodeStatus{Capacity: gpu, Allocatable: gpu},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node, pod, rsPod,
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-rs", UID: "rs-uid"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	client, queries := gpuAdvisoryProm(t)

	t.Setenv("RADAR_GPU_ADVISORY", "")
	off := map[string]any{}
	attachGPUAdvisory(t.Context(), off, "Pod", "", "ml", "train-0")
	if off["gpuAdvisoryError"] == nil || off["gpuAdvisory"] != nil {
		t.Fatalf("toggle off: %+v", off)
	}

	t.Setenv("RADAR_GPU_ADVISORY", "on")

	ctx := withRestrictedUser(t, "scoped", []string{"ml"})
	getPermCache().Get("scoped", nil).SetCanI("list", "", "pods", "ml", false)
	denied := map[string]any{}
	attachGPUAdvisory(ctx, denied, "ReplicaSet", "apps", "ml", "trainer-rs")
	if denied["gpuAdvisoryError"] == nil || denied["gpuAdvisory"] != nil {
		t.Fatalf("caller without list pods: %+v", denied)
	}
	outside := map[string]any{}
	attachGPUAdvisory(withRestrictedUser(t, "other-ns", []string{"other"}), outside, "Pod", "", "ml", "train-0")
	if outside["gpuAdvisoryError"] == nil {
		t.Fatalf("caller outside the namespace: %+v", outside)
	}
	if n := queries(); n != 0 {
		t.Fatalf("toggle-off and denied callers sent %d Prometheus queries", n)
	}

	got := map[string]any{}
	attachGPUAdvisory(withClusterAdmin(t, "admin"), got, "Pod", "", "ml", "train-0")
	mcpResp, ok := got["gpuAdvisory"].(prometheus.GPUAdvisoryResponse)
	if !ok {
		t.Fatalf("result = %+v", got)
	}
	restResp, err := client.GPUAdvisoryForWorkload(t.Context(), "Pod", "ml", "train-0")
	if err != nil {
		t.Fatal(err)
	}
	mcpResp.EvaluatedAt, restResp.EvaluatedAt = 0, 0
	a, _ := json.Marshal(mcpResp)
	b, _ := json.Marshal(restResp)
	if string(a) != string(b) {
		t.Fatalf("MCP and REST disagree:\nmcp:  %s\nrest: %s", a, b)
	}
	if mcpResp.Status != prometheus.GPUTelemetryAvailable || len(mcpResp.Devices) != 1 || !mcpResp.Devices[0].Fire {
		t.Fatalf("advisory = %s", a)
	}

	wrongGroup := map[string]any{}
	attachGPUAdvisory(withClusterAdmin(t, "admin"), wrongGroup, "ReplicaSet", "example.com", "ml", "trainer-rs")
	if wrongGroup["gpuAdvisoryError"] == nil {
		t.Fatalf("CRD kind collision accepted: %+v", wrongGroup)
	}
}
