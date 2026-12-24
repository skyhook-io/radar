package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// gpuAdvisoryProm serves one Pod's quiet, uid-verified GPU over the advisory
// window and counts the queries it answers.
func gpuAdvisoryProm(t *testing.T) (*prometheus.Client, func() int) {
	t.Helper()
	url, queries := quietGPUProm(t, "ml/train-0/uid-train")
	return installTestMetrics(t, url), queries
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
	withCoreDiscovery(t)
	client, queries := gpuAdvisoryProm(t)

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
		t.Fatalf("denied callers sent %d Prometheus queries", n)
	}

	got := map[string]any{}
	admin := withClusterAdmin(t, "admin")
	getPermCache().Get("admin", nil).SetCanI("get", "", "pods", "ml", true)
	attachGPUAdvisory(admin, got, "Pod", "", "ml", "train-0")
	mcpResp, ok := got["gpuAdvisory"].(prometheus.GPUAdvisoryResponse)
	if !ok {
		t.Fatalf("result = %+v", got)
	}
	restResp, err := client.GPUAdvisoryForWorkload(t.Context(), "Pod", "ml", "train-0", true)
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

// quietGPUProm serves, for each "namespace/pod/uid" on node n1, a quiet
// uid-verified GPU (index = position) over the advisory window, and counts the
// queries it answers.
func quietGPUProm(t *testing.T, pods ...string) (string, func() int) {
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
				value := "0.01"
				if strings.Contains(q, "timestamp(") {
					value = fmt.Sprint(ts.Unix())
				}
				vals = append(vals, fmt.Sprintf(`[%d,%q]`, ts.Unix(), value))
			}
			var series []string
			for i, p := range pods {
				parts := strings.Split(p, "/")
				series = append(series, fmt.Sprintf(`{"metric":{"Hostname":"n1","gpu":"%d","UUID":"GPU-%d","namespace":%q,"pod":%q,"pod_uid":%q},"values":[%s]}`,
					i, i, parts[0], parts[1], parts[2], strings.Join(vals, ",")))
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + strings.Join(series, ",") + `]}}`))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() int {
		mu.Lock()
		defer mu.Unlock()
		return queries
	}
}

// restAdvisory serves path through the REST advisory routes with gate
// standing in for the caller's RBAC.
func restAdvisory(t *testing.T, client *prometheus.Client, gate prometheus.AuthGate, path string) (int, prometheus.GPUAdvisoryResponse) {
	t.Helper()
	prometheus.SetAuthGate(gate)
	t.Cleanup(func() { prometheus.SetAuthGate(nil) })
	r := chi.NewRouter()
	prometheus.Routes{Capture: func(context.Context) (*prometheus.Client, error) { return client, nil }}.RegisterRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var resp prometheus.GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("REST %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Code, resp
}

func sameAdvisory(t *testing.T, mcp any, rest prometheus.GPUAdvisoryResponse) string {
	t.Helper()
	m, ok := mcp.(prometheus.GPUAdvisoryResponse)
	if !ok {
		t.Fatalf("MCP gpuAdvisory = %#v, REST = %+v", mcp, rest)
	}
	m.EvaluatedAt, rest.EvaluatedAt = 0, 0
	a, _ := json.Marshal(m)
	b, _ := json.Marshal(rest)
	if string(a) != string(b) {
		t.Fatalf("MCP and REST disagree:\nmcp:  %s\nrest: %s", a, b)
	}
	return string(a)
}

func TestGetResourceGPUAdvisory_NodeParityAndGate(t *testing.T) {
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}
	one := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	pod := func(ns, name, uid string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid)},
			Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: one, Limits: one}}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"nvidia.com/gpu.count": "2", "nvidia.com/gpu.sharing-strategy": "none"}},
		Status:     corev1.NodeStatus{Capacity: gpu, Allocatable: gpu},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node, pod("ml", "train-0", "uid-train"), pod("secret", "hidden-0", "uid-hidden"))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	withCoreDiscovery(t)
	url, queries := quietGPUProm(t, "ml/train-0/uid-train", "secret/hidden-0/uid-hidden")
	client := installTestMetrics(t, url)

	ctx := withRestrictedUser(t, "nodeless", []string{"ml"})
	getPermCache().Get("nodeless", nil).SetCanI("get", "", "nodes", "", false)
	denied := map[string]any{}
	attachGPUAdvisory(ctx, denied, "Node", "", "", "n1")
	if denied["gpuAdvisoryError"] == nil || denied["gpuAdvisory"] != nil {
		t.Fatalf("caller without get nodes: %+v", denied)
	}
	if code, _ := restAdvisory(t, client, func(_ *http.Request, _, resource, _, _ string) bool { return resource != "nodes" }, "/prometheus/gpu/nodes/n1/advisory"); code != http.StatusForbidden {
		t.Fatalf("REST without get nodes: %d", code)
	}
	if n := queries(); n != 0 {
		t.Fatalf("denied callers sent %d Prometheus queries", n)
	}

	ctx = withRestrictedUser(t, "ml-reader", []string{"ml"})
	perms := getPermCache().Get("ml-reader", nil)
	perms.SetCanI("get", "", "nodes", "", true)
	perms.SetCanI("get", "", "pods", "ml", true)
	perms.SetCanI("get", "", "pods", "secret", false)
	got := map[string]any{}
	attachGPUAdvisory(ctx, got, "Node", "", "", "n1")
	code, rest := restAdvisory(t, client, func(_ *http.Request, _, resource, ns, _ string) bool {
		return resource == "nodes" || (resource == "pods" && ns == "ml")
	}, "/prometheus/gpu/nodes/n1/advisory")
	if code != http.StatusOK {
		t.Fatalf("REST: %d", code)
	}
	body := sameAdvisory(t, got["gpuAdvisory"], rest)
	if len(rest.Devices) != 2 || !rest.Devices[0].Fire || rest.Devices[0].Pod == nil || rest.Devices[0].Pod.Name != "train-0" ||
		rest.Devices[1].Fire || rest.Devices[1].Reason != "access_denied" || strings.Contains(body, "hidden") {
		t.Fatalf("node advisory = %s", body)
	}
}

// RBAC alone is not Radar's namespace limit: a Pod in a namespace the caller's
// SAR reaches but Radar's allow-list excludes reads like any hidden Pod.
func TestGetResourceGPUAdvisory_NodeHonoursRadarNamespaceLimit(t *testing.T) {
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}
	one := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	ctrl := true
	pod := func(ns, name, uid string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: name + "-rs", UID: types.UID(uid + "-rs"), Controller: &ctrl}}},
			Spec:   corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: one, Limits: one}}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	rs := func(ns, name, uid string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid)}}
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"nvidia.com/gpu.count": "2", "nvidia.com/gpu.sharing-strategy": "none"}},
		Status:     corev1.NodeStatus{Capacity: gpu, Allocatable: gpu},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node,
		pod("team-a", "alpha-0", "uid-a"), rs("team-a", "alpha-0-rs", "uid-a-rs"),
		pod("team-b", "bravo-0", "uid-b"), rs("team-b", "bravo-0-rs", "uid-b-rs"))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	withCoreDiscovery(t)
	url, _ := quietGPUProm(t, "team-a/alpha-0/uid-a", "team-b/bravo-0/uid-b")
	installTestMetrics(t, url)

	ctx := withRestrictedUser(t, "team-a-user", []string{"team-a"})
	perms := getPermCache().Get("team-a-user", nil)
	perms.SetCanI("get", "", "nodes", "", true)
	for _, ns := range []string{"team-a", "team-b"} {
		perms.SetCanI("get", "", "pods", ns, true)
		perms.SetCanI("get", "apps", "replicasets", ns, true)
	}
	got := map[string]any{}
	attachGPUAdvisory(ctx, got, "Node", "", "", "n1")
	resp, ok := got["gpuAdvisory"].(prometheus.GPUAdvisoryResponse)
	if !ok {
		t.Fatalf("result = %+v", got)
	}
	body, _ := json.Marshal(resp)
	if strings.Contains(string(body), "bravo") || strings.Contains(string(body), "team-b") || strings.Contains(string(body), "uid-b") {
		t.Fatalf("Pod outside Radar's namespace limit leaked: %s", body)
	}
	if !strings.Contains(string(body), "alpha-0") {
		t.Fatalf("Pod inside the limit missing: %s", body)
	}
	for _, d := range resp.Devices {
		if d.GPU == "1" && (d.Pod != nil || d.Reason != "access_denied") {
			t.Fatalf("hidden Pod's GPU = %+v, want access_denied without a Pod", d)
		}
	}
}

func TestGetResourceGPUAdvisory_ScalePointerParity(t *testing.T) {
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	ctrl := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-rs-0", UID: "uid-0",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-rs", UID: "rs-uid", Controller: &ctrl}}},
		Spec:   corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: gpu, Limits: gpu}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	replicas := int32(1)
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "trainer"}}
	pod.Labels = sel.MatchLabels
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer", UID: "d-uid"}, Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: sel}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-rs", UID: "rs-uid", Labels: sel.MatchLabels,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "trainer", UID: "d-uid", Controller: &ctrl}}},
		Spec: appsv1.ReplicaSetSpec{Replicas: &replicas, Selector: sel}}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"nvidia.com/gpu.count": "1", "nvidia.com/gpu.sharing-strategy": "none"}},
		Status:     corev1.NodeStatus{Capacity: gpu, Allocatable: gpu},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node, pod, rs, deploy)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	withCoreDiscovery(t)
	url, _ := quietGPUProm(t, "ml/trainer-rs-0/uid-0")
	client := installTestMetrics(t, url)

	got := map[string]any{}
	admin := withClusterAdmin(t, "admin")
	getPermCache().Get("admin", nil).SetCanI("list", "", "pods", "ml", true)
	getPermCache().Get("admin", nil).SetCanI("get", "apps", "deployments", "ml", true)
	attachGPUAdvisory(admin, got, "Deployment", "apps", "ml", "trainer")
	if got["gpuAdvisoryError"] != nil {
		t.Fatalf("MCP: %v", got["gpuAdvisoryError"])
	}
	code, rest := restAdvisory(t, client, func(*http.Request, string, string, string, string) bool { return true }, "/prometheus/gpu/workloads/Deployment/ml/trainer/advisory")
	if code != http.StatusOK {
		t.Fatalf("REST: %d", code)
	}
	body := sameAdvisory(t, got["gpuAdvisory"], rest)
	if !strings.Contains(body, `"reviewedActions":[{"action_id":"apps/Deployment/scale","target":{"namespace":"ml","name":"trainer"},"evidence":["gpu_advisory:compute_quiet","gpu_device:n1/GPU-0"]}]`) {
		t.Fatalf("advisory = %s", body)
	}

	// The same quiet Deployment behind an InferencePool is an inference server.
	gvr := schema.GroupVersionResource{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools"}
	pool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "inference.networking.k8s.io/v1", "kind": "InferencePool",
		"metadata": map[string]any{"namespace": "ml", "name": "llm-pool"},
		"spec":     map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "trainer"}}},
	}}
	if err := k8s.InitTestDynamicResourceCache(
		dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "InferencePoolList"}, pool),
		[]k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "InferencePool", Name: gvr.Resource, Namespaced: true, Verbs: []string{"get", "list", "watch"}}},
	); err != nil {
		t.Fatal(err)
	}
	if err := k8s.GetDynamicResourceCache().EnsureWatching(gvr); err != nil || !k8s.GetDynamicResourceCache().WaitForSync(gvr, 5*time.Second) {
		t.Fatalf("InferencePool watch did not sync: %v", err)
	}
	attachGPUAdvisory(admin, got, "Deployment", "apps", "ml", "trainer")
	_, rest = restAdvisory(t, client, func(*http.Request, string, string, string, string) bool { return true }, "/prometheus/gpu/workloads/Deployment/ml/trainer/advisory")
	body = sameAdvisory(t, got["gpuAdvisory"], rest)
	if !strings.Contains(body, `"reason":"serving"`) || strings.Contains(body, "reviewedActions") || strings.Contains(body, "llm-pool") {
		t.Fatalf("advisory behind an InferencePool = %s", body)
	}
}

// withCoreDiscovery serves no CRDs, so InferencePools read as not installed
// rather than unknown.
func withCoreDiscovery(t *testing.T) {
	t.Helper()
	restore, err := k8s.SetTestResourceDiscovery(&fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

func TestGetResourceGPUAdvisory_PrometheusUnavailableParity(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.SetTestIntegrations(&connectionruntime.Set{}))
	prometheus.SetAuthGate(func(*http.Request, string, string, string, string) bool { return true })
	t.Cleanup(func() { prometheus.SetAuthGate(nil) })
	r := chi.NewRouter()
	prometheus.Routes{Capture: func(context.Context) (*prometheus.Client, error) { return nil, prometheus.ErrPrometheusUnavailable }}.RegisterRoutes(r)

	for _, c := range []struct{ kind, namespace, name, path string }{
		{"Node", "", "n1", "/prometheus/gpu/nodes/n1/advisory"},
		{"Pod", "ml", "train-0", "/prometheus/gpu/workloads/Pod/ml/train-0/advisory"},
	} {
		got := map[string]any{}
		ctx := withClusterAdmin(t, "admin")
		getPermCache().Get("admin", nil).SetCanI("get", "", "nodes", "", true)
		getPermCache().Get("admin", nil).SetCanI("get", "", "pods", "ml", true)
		attachGPUAdvisory(ctx, got, c.kind, "", c.namespace, c.name)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		var rest prometheus.GPUAdvisoryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &rest); err != nil || rec.Code != http.StatusOK || rest.Status != prometheus.GPUTelemetryPrometheusUnavailable {
			t.Fatalf("REST %s: %d %s", c.path, rec.Code, rec.Body.String())
		}
		sameAdvisory(t, got["gpuAdvisory"], rest)
	}
}

// The REST workload gate: `get` on the kind, plus `list pods` for a
// controller. Neither stands in for the other.
func TestGetResourceGPUAdvisory_WorkloadGateMatchesREST(t *testing.T) {
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "train-0", UID: "uid-train"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: gpu, Limits: gpu}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	_, queries := gpuAdvisoryProm(t)

	ctx := withRestrictedUser(t, "pod-lister", []string{"ml"})
	perms := getPermCache().Get("pod-lister", nil)
	perms.SetCanI("list", "", "pods", "ml", true)
	perms.SetCanI("get", "apps", "deployments", "ml", false)
	got := map[string]any{}
	attachGPUAdvisory(ctx, got, "Deployment", "apps", "ml", "trainer")
	if msg, _ := got["gpuAdvisoryError"].(string); !strings.HasPrefix(msg, "forbidden:") || got["gpuAdvisory"] != nil {
		t.Fatalf("list pods without get deployments: %+v", got)
	}

	ctx = withRestrictedUser(t, "deploy-lister", []string{"ml"})
	perms = getPermCache().Get("deploy-lister", nil)
	perms.SetCanI("list", "apps", "deployments", "ml", true)
	perms.SetCanI("get", "", "pods", "ml", false)
	got = map[string]any{}
	attachGPUAdvisory(ctx, got, "Pod", "", "ml", "train-0")
	if msg, _ := got["gpuAdvisoryError"].(string); !strings.HasPrefix(msg, "forbidden:") || got["gpuAdvisory"] != nil {
		t.Fatalf("Pod with only list deployments: %+v", got)
	}
	if n := queries(); n != 0 {
		t.Fatalf("refused callers sent %d Prometheus queries", n)
	}
}

// Like include=gpu, a target that cannot be using a GPU answers
// no_gpu_requested without reading 24 hours of readings.
func TestGetResourceGPUAdvisory_NoGPURequestedSkipsTheQuery(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "web-0", UID: "uid-web"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	_, queries := gpuAdvisoryProm(t)
	admin := withClusterAdmin(t, "admin")
	getPermCache().Get("admin", nil).SetCanI("get", "", "pods", "ml", true)
	got := map[string]any{}
	attachGPUAdvisory(admin, got, "Pod", "", "ml", "web-0")
	resp, ok := got["gpuAdvisory"].(prometheus.GPUAdvisoryResponse)
	if !ok || resp.Status != prometheus.GPUTelemetryNoGPURequested || len(resp.Devices) != 0 {
		t.Fatalf("result = %+v", got)
	}
	if n := queries(); n != 0 {
		t.Fatalf("a Pod requesting no GPU sent %d Prometheus queries", n)
	}
}

func TestGPUAdvisoryForModel_BoundsDevicesFiringFirst(t *testing.T) {
	var devices []prometheus.GPUAdvisoryDevice
	for i := range 70 {
		d := prometheus.GPUAdvisoryDevice{Node: "n1", GPU: fmt.Sprint(i), Reason: "activity_above_threshold"}
		switch {
		case i >= 67:
			d.Fire, d.Reason = true, ""
		case i%2 == 0:
			d.Reason = "stale"
		}
		devices = append(devices, d)
	}
	pointer := []issuesapi.ReviewedAction{{ActionID: "apps/Deployment/scale"}}
	resp := prometheus.GPUAdvisoryResponse{Status: prometheus.GPUTelemetryAvailable, Devices: devices, ReviewedActions: pointer}

	got, ok := gpuAdvisoryForModel(resp).(gpuAdvisoryModelAnswer)
	if !ok {
		t.Fatalf("70 devices not bounded: %T", gpuAdvisoryForModel(resp))
	}
	if got.DevicesShown != gpuDeviceLimit || len(got.Devices) != gpuDeviceLimit || !got.DevicesTruncated {
		t.Fatalf("shown %d (%d), truncated %v", got.DevicesShown, len(got.Devices), got.DevicesTruncated)
	}
	for i := range 3 {
		if !got.Devices[i].Fire || got.Devices[i].GPU != fmt.Sprint(67+i) {
			t.Fatalf("device %d = %+v, want firing GPUs first in order", i, got.Devices[i])
		}
	}
	if got.Devices[3].GPU != "0" || got.Devices[4].GPU != "1" {
		t.Fatalf("non-firing order not kept: %s, %s", got.Devices[3].GPU, got.Devices[4].GPU)
	}
	s := got.Summary
	if s.Devices != 70 || s.Firing != 3 || s.Suppressed["stale"] != 34 || s.Suppressed["activity_above_threshold"] != 33 || len(s.Suppressed) != 2 {
		t.Fatalf("summary = %+v", s)
	}
	if got.Note != "Showing 64 of 70 GPUs, firing ones first; summary covers all 70. For the others, call get_resource include=gpu-advisory on one Pod or Node." {
		t.Fatalf("note = %q", got.Note)
	}
	if len(got.ReviewedActions) != 1 {
		t.Fatalf("reviewedActions dropped: %+v", got.ReviewedActions)
	}
	if len(resp.Devices) != 70 || resp.Devices[0].GPU != "0" {
		t.Fatal("the route's response was modified")
	}

	small := prometheus.GPUAdvisoryResponse{Status: prometheus.GPUTelemetryAvailable, Devices: devices[:gpuDeviceLimit]}
	if untouched, ok := gpuAdvisoryForModel(small).(prometheus.GPUAdvisoryResponse); !ok || len(untouched.Devices) != gpuDeviceLimit {
		t.Fatalf("64 devices = %#v, want the response unchanged", gpuAdvisoryForModel(small))
	}
}
