package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/resourceactions"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var advisoryNow = time.Unix(1700086400, 30)

// advisoryPoints returns one point per minute over [from, to] (offsets from
// the advisory window end), skipping minutes for which skip returns true.
func advisoryPoints(from, to time.Duration, ratio float64, skip func(time.Duration) bool) []prom.DataPoint {
	end := advisoryNow.Truncate(gpuadvisory.ExpectedSampleInterval)
	var pts []prom.DataPoint
	for off := from; off >= to; off -= time.Minute {
		if skip != nil && skip(off) {
			continue
		}
		pts = append(pts, prom.DataPoint{Timestamp: end.Add(-off).Unix(), Value: ratio})
	}
	return pts
}

func advisorySeries(node, gpu string, extra map[string]string, pts []prom.DataPoint) prom.Series {
	lbls := map[string]string{"Hostname": node, "gpu": gpu, "UUID": "GPU-" + node + "-" + gpu, "namespace": "ml", "pod": "train-0"}
	for k, v := range extra {
		lbls[k] = v
	}
	return prom.Series{Labels: lbls, DataPoints: pts}
}

func exclusiveGPUNode(name string) *corev1.Node {
	return gpuNode(name, "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
}

func TestGPUAdvisory_PerSampleReadAndDecision(t *testing.T) {
	full := advisoryPoints(gpuadvisory.Window, 0, 0, nil)
	uid := map[string]string{"pod_uid": "uid-train"}
	servingPodObj := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	servingPodObj.Labels = map[string]string{"serving.kserve.io/inferenceservice": "llm"}
	rayWorker := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	rayWorker.Labels = map[string]string{"ray.io/cluster": "example", "ray.io/node-type": "worker"}
	serveWorker := rayWorker.DeepCopy()
	serveWorker.Labels["ray.io/serve"] = "true"
	pendingHead := rayWorker.DeepCopy()
	pendingHead.Labels["ray.io/node-type"] = "head"
	pendingHead.Labels["ray.io/serve"] = "false"
	migNode := gpuNode("n1", "1", map[string]string{"nvidia.com/mig.strategy": "single"}, nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/mig-1g.10gb"): resource.MustParse("7")})
	tsNode := gpuNode("n1", "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "time-slicing", "nvidia.com/gpu.replicas": "4"}, nil,
		corev1.ResourceList{corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4")})
	claimPod := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	claimPod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptrTo("train-gpu")}}
	youngPod := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	youngPod.CreationTimestamp = metav1.NewTime(advisoryNow.Truncate(time.Minute).Add(-(23*time.Hour + 50*time.Minute)))

	tests := []struct {
		name       string
		objs       []runtime.Object
		presence   []string
		fbUsed     []prom.Series
		series     []prom.Series
		wantStatus GPUTelemetryState
		wantFire   bool
		wantReason gpuadvisory.Reason
	}{
		{
			name:     "fires on a verified exclusive GPU quiet for the window",
			series:   []prom.Series{advisorySeries("n1", "0", uid, full)},
			fbUsed:   []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 4096, nil))},
			wantFire: true,
		},
		{
			name:       "readings without pod_uid",
			series:     []prom.Series{advisorySeries("n1", "0", nil, full)},
			wantReason: gpuadvisory.ReasonNoPodUID,
		},
		{
			name:       "pod_uid only for the last hour",
			series:     []prom.Series{advisorySeries("n1", "0", nil, advisoryPoints(gpuadvisory.Window, 61*time.Minute, 0, nil)), advisorySeries("n1", "0", uid, advisoryPoints(time.Hour, 0, 0, nil))},
			wantReason: gpuadvisory.ReasonNoPodUID,
		},
		{
			name:       "busy",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 0.5, nil))},
			wantReason: gpuadvisory.ReasonActive,
		},
		{
			name:       "only two hours of readings",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(2*time.Hour, 0, 0, nil))},
			wantReason: gpuadvisory.ReasonWindowIncomplete,
		},
		{
			name:       "half-hour gap",
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 0, func(off time.Duration) bool { return off > 10*time.Hour && off < 10*time.Hour+30*time.Minute }))},
			wantReason: gpuadvisory.ReasonSampleGap,
		},
		{
			name:       "time-sliced node",
			objs:       []runtime.Object{tsNode, gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonTimeSliced,
		},
		{
			name:       "MIG slice",
			objs:       []runtime.Object{migNode, gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)},
			series:     []prom.Series{advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train", "GPU_I_ID": "1", "GPU_CI_ID": "0", "GPU_I_PROFILE": "1g.10gb"}, full)},
			wantReason: gpuadvisory.ReasonMIG,
		},
		{
			name:       "Pod holding a resource claim",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), claimPod},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonDRA,
		},
		{
			name:       "Pod created after the window start",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), youngPod},
			series:     []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(23*time.Hour+50*time.Minute, 0, 0, nil))},
			wantReason: gpuadvisory.ReasonWindowIncomplete,
		},
		{
			name:       "serving Pod",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), servingPodObj},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonServing,
		},
		{
			name:       "RayService worker waiting for requests",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), serveWorker},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonServing,
		},
		{
			name:       "RayService head not yet receiving traffic",
			objs:       []runtime.Object{exclusiveGPUNode("n1"), pendingHead},
			series:     []prom.Series{advisorySeries("n1", "0", uid, full)},
			wantReason: gpuadvisory.ReasonServing,
		},
		{
			name:     "ordinary Ray worker remains eligible",
			objs:     []runtime.Object{exclusiveGPUNode("n1"), rayWorker},
			series:   []prom.Series{advisorySeries("n1", "0", uid, full)},
			fbUsed:   []prom.Series{advisorySeries("n1", "0", uid, advisoryPoints(gpuadvisory.Window, 0, 4096, nil))},
			wantFire: true,
		},
		{
			name:       "no curated DCGM metrics",
			presence:   []string{},
			wantStatus: GPUTelemetryNoSeriesForTarget,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := tt.objs
			if objs == nil {
				objs = []runtime.Object{exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)}
			}
			cache := initGPUCache(t, objs...)
			presence := tt.presence
			if presence == nil {
				presence = []string{dcgmMetricGREngineUtilRatio, dcgmMetricFBUsedBytes}
			}
			q := &fakeGPUQuerier{
				onInstant: func(query string) (*prom.QueryResult, error) {
					if strings.Contains(query, dcgmPresenceTagLabel) {
						return gpuPresenceResult(presence...), nil
					}
					return &prom.QueryResult{ResultType: "vector"}, nil
				},
				onRange: func(query string, start, end time.Time, step time.Duration) (*prom.QueryResult, error) {
					if step != gpuadvisory.ExpectedSampleInterval || end.Sub(start) != gpuadvisory.Window || end.After(advisoryNow) {
						t.Errorf("range = [%v, %v] step %v, want the advisory window at its sample interval", start, end, step)
					}
					if strings.Contains(query, dcgmMetricFBUsedBytes) {
						return &prom.QueryResult{ResultType: "matrix", Series: tt.fbUsed}, nil
					}
					return &prom.QueryResult{ResultType: "matrix", Series: tt.series}, nil
				},
			}
			target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}
			scope, failure := resolveGPUWorkloadPodScope(context.Background(), cache, "Pod", "ml", "train-0")
			if failure != nil {
				t.Fatalf("scope failure: %+v", failure)
			}
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil {
				t.Fatalf("collectGPUAdvisory: %v", err)
			}
			for _, call := range q.rangeCalls {
				// The co-residency read is by device, on purpose.
				if strings.Contains(call, `UUID=~`) {
					continue
				}
				if !strings.Contains(call, `"ml"`) || !strings.Contains(call, "train-0") {
					t.Fatalf("range query not scoped to the workload's Pods: %s", call)
				}
			}
			wantStatus := tt.wantStatus
			if wantStatus == "" {
				wantStatus = GPUTelemetryAvailable
			}
			if resp.Status != wantStatus {
				t.Fatalf("status = %q (%s), want %q", resp.Status, resp.Reason, wantStatus)
			}
			if wantStatus != GPUTelemetryAvailable {
				if len(resp.Devices) != 0 {
					t.Fatalf("devices = %+v, want none", resp.Devices)
				}
				return
			}
			if len(resp.Devices) != 1 {
				t.Fatalf("devices = %+v, want 1", resp.Devices)
			}
			d := resp.Devices[0]
			if d.Fire != tt.wantFire || d.Reason != tt.wantReason {
				t.Fatalf("decision = (fire=%v, %q), want (%v, %q)", d.Fire, d.Reason, tt.wantFire, tt.wantReason)
			}
			if tt.wantFire {
				if d.P95Percent == nil || *d.P95Percent != 0 || d.VRAMUsedBytes == nil || *d.VRAMUsedBytes != 4096 || d.WindowEnd == 0 || d.Pod == nil || d.Pod.UID != "uid-train" {
					t.Fatalf("fired facts = %+v", d)
				}
			}
		})
	}
}

// withInferencePools serves the InferencePool versions in served and watches
// them as Radar's relationship watches do: cluster-wide, or only in namespaces
// when the cluster-wide list is refused (none of them when it is empty).
func withInferencePools(t *testing.T, served []string, clusterWide bool, namespaces []string, pools ...runtime.Object) {
	t.Helper()
	kinds := map[schema.GroupVersionResource]string{}
	var resources []k8s.APIResource
	for _, gv := range served {
		group, version, _ := strings.Cut(gv, "/")
		kinds[schema.GroupVersionResource{Group: group, Version: version, Resource: "inferencepools"}] = "InferencePoolList"
		resources = append(resources, k8s.APIResource{Group: group, Version: version, Kind: "InferencePool", Name: "inferencepools", Namespaced: true, Verbs: []string{"get", "list", "watch"}})
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, pools...)
	client.PrependReactor("list", "inferencepools", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if clusterWide || slices.Contains(namespaces, a.GetNamespace()) {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("denied"))
	})
	if err := k8s.InitTestDynamicResourceCacheWithFallbacks(client, resources, namespaces); err != nil {
		t.Fatal(err)
	}
	cache := k8s.GetDynamicResourceCache()
	for gvr := range kinds {
		// A refused list is the state under test, not a failure.
		if cache.EnsureWatching(gvr) == nil {
			cache.WaitForSync(gvr, 5*time.Second)
		}
	}
}

const (
	inferencePoolV1    = "inference.networking.k8s.io/v1"
	inferencePoolAlpha = "inference.networking.x-k8s.io/v1alpha2"
)

func inferencePool(apiVersion, namespace string, selector map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": "InferencePool",
		"metadata": map[string]any{"namespace": namespace, "name": "llm-pool"},
		"spec":     map[string]any{"selector": selector},
	}}
}

func TestGPUAdvisory_InferencePool(t *testing.T) {
	both := []string{inferencePoolV1, inferencePoolAlpha}
	vllm := map[string]any{"app": "vllm"}
	matchLabels := func(l map[string]any) map[string]any { return map[string]any{"matchLabels": l} }
	quiet := podGPUSeries("ml", "vllm-0", "uid-0", "0", 0.01)
	tests := []struct {
		name       string
		served     []string
		denied     bool
		namespaces []string
		pools      []runtime.Object
		series     prom.Series
		want       gpuadvisory.Reason
	}{
		{name: "no CRD", series: quiet},
		{name: "CRD without pools", served: both, series: quiet},
		{name: "v1 pool selects the Pod", served: []string{inferencePoolV1}, pools: []runtime.Object{inferencePool(inferencePoolV1, "ml", matchLabels(vllm))}, series: quiet, want: "serving"},
		{name: "v1alpha2 pool selects the Pod", served: []string{inferencePoolAlpha}, pools: []runtime.Object{inferencePool(inferencePoolAlpha, "ml", vllm)}, series: quiet, want: "serving"},
		{name: "both served, only the v1alpha2 pool selects", served: both, pools: []runtime.Object{inferencePool(inferencePoolV1, "ml", matchLabels(map[string]any{"app": "other"})), inferencePool(inferencePoolAlpha, "ml", vllm)}, series: quiet, want: "serving"},
		{name: "pool selects other Pods", served: both, pools: []runtime.Object{inferencePool(inferencePoolV1, "ml", matchLabels(map[string]any{"app": "vllm", "tier": "gold"}))}, series: quiet},
		{name: "pool in another namespace", served: both, pools: []runtime.Object{inferencePool(inferencePoolV1, "other", matchLabels(vllm)), inferencePool(inferencePoolAlpha, "other", vllm)}, series: quiet},
		{name: "empty selectors select nothing", served: both, pools: []runtime.Object{inferencePool(inferencePoolV1, "ml", matchLabels(map[string]any{})), inferencePool(inferencePoolAlpha, "ml", map[string]any{})}, series: quiet},
		{name: "malformed selectors select nothing", served: both, pools: []runtime.Object{inferencePool(inferencePoolV1, "ml", vllm), inferencePool(inferencePoolAlpha, "ml", matchLabels(vllm))}, series: quiet},
		{name: "pools denied", served: both, denied: true, series: quiet, want: "serving_unknown"},
		{name: "pools denied, GPU busy", served: both, denied: true, series: podGPUSeries("ml", "vllm-0", "uid-0", "0", 0.6), want: gpuadvisory.ReasonActive},
		{name: "pools readable only in another namespace", served: both, denied: true, namespaces: []string{"other"}, series: quiet, want: "serving_unknown"},
		{name: "pools readable in the Pod's namespace", served: both, denied: true, namespaces: []string{"ml"}, series: quiet},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := gpuPod("ml", "vllm-0", "uid-0", "n1", nil, nil)
			pod.Labels = map[string]string{"app": "vllm", "pod-template-hash": "abc"}
			cache := initGPUCache(t, exclusiveGPUNode("n1"), pod)
			withInferencePools(t, tt.served, !tt.denied, tt.namespaces, tt.pools...)
			deps := gpuDeps{q: advisoryQuerier(tt.series), resolve: singleClusterScopeResolver(), cache: cache}

			scope := PodScopeFromPods("Deployment", "ml", "vllm", []*corev1.Pod{pod}, 10)
			workload, err := collectGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "vllm"}, &scope, advisoryNow)
			if err != nil || len(workload.Devices) != 1 {
				t.Fatalf("workload = %+v err = %v", workload, err)
			}
			access := GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }}
			node, err := collectNodeGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"}, access, advisoryNow)
			if err != nil || len(node.Devices) != 1 {
				t.Fatalf("node = %+v err = %v", node, err)
			}
			fleet := newTestFleet(t, cache, deps.q, longFleetSettings)
			fleet.runPass(context.Background())
			held, _ := fleet.node("n1")
			if len(held.Devices) != 1 {
				t.Fatalf("fleet = %+v", held)
			}
			for surface, d := range map[string]GPUAdvisoryDevice{"workload": workload.Devices[0], "node": node.Devices[0], "fleet": held.Devices[0]} {
				if d.Reason != tt.want || d.Fire != (tt.want == "") {
					t.Errorf("%s: fire=%v reason=%q, want reason %q", surface, d.Fire, d.Reason, tt.want)
				}
			}
			if got := workload.ReviewedActions != nil; got != (tt.want == "") {
				t.Errorf("reviewedActions = %+v, want them only when the GPU fires", workload.ReviewedActions)
			}
			if body, _ := json.Marshal([]any{workload, node}); strings.Contains(strings.ToLower(string(body)), "pool") {
				t.Errorf("the response names the pool: %s", body)
			}
		})
	}
}

func TestGPUAdvisory_PerSampleProvenance(t *testing.T) {
	cache := initGPUCache(t, exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))
	end := advisoryNow.Truncate(time.Minute)
	q := &fakeGPUQuerier{
		onInstant: func(string) (*prom.QueryResult, error) { return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil },
		onRange: func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{
				advisorySeries("n1", "0", nil, []prom.DataPoint{{Timestamp: end.Add(-3 * time.Minute).Unix(), Value: 0.1}}),
				advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train"}, []prom.DataPoint{{Timestamp: end.Add(-2 * time.Minute).Unix(), Value: 0.2}}),
				advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-old"}, []prom.DataPoint{{Timestamp: end.Add(-time.Minute).Unix(), Value: 0.3}}),
			}}, nil
		},
	}
	// Node scope keeps every series, so per-sample provenance is visible for
	// the mismatched incarnation too.
	resp, err := collectGPUTelemetry(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		gpuTelemetryOptions{useRange: true, start: end.Add(-10 * time.Minute), end: end, step: time.Minute, now: advisoryNow, perSample: true,
			canReadNode: true, canReadPod: func(string) bool { return true }})
	if err != nil || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v err=%v", resp, err)
	}
	got := resp.Devices[0].attributed
	want := []struct {
		uid  string
		prov GPUAttributionProvenance
		pct  float64
	}{{"", GPUProvenancePodLabelOnly, 10}, {"uid-train", GPUProvenanceUIDVerified, 20}, {"uid-old", GPUProvenanceDeviceOnly, 30}}
	if len(got) != len(want) {
		t.Fatalf("attributed = %+v", got)
	}
	for i, w := range want {
		if got[i].attr.podUID != w.uid || got[i].provenance != w.prov || got[i].computePercent == nil || *got[i].computePercent != w.pct {
			t.Fatalf("sample %d = %+v (pct %v), want %+v", i, got[i], got[i].computePercent, w)
		}
	}

	plain, err := collectGPUTelemetry(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		gpuTelemetryOptions{useRange: true, start: end.Add(-10 * time.Minute), end: end, step: time.Minute, now: advisoryNow,
			canReadNode: true, canReadPod: func(string) bool { return true }})
	if err != nil || plain.Devices[0].attributed != nil {
		t.Fatalf("attribution kept without perSample: %+v", plain.Devices[0].attributed)
	}
}

func matrixJSON(series []prom.Series) string {
	var parts []string
	for _, s := range series {
		metric, _ := json.Marshal(s.Labels)
		var vals []string
		for _, dp := range s.DataPoints {
			vals = append(vals, fmt.Sprintf(`[%d,"%g"]`, dp.Timestamp, dp.Value))
		}
		parts = append(parts, fmt.Sprintf(`{"metric":%s,"values":[%s]}`, metric, strings.Join(vals, ",")))
	}
	return `{"status":"success","data":{"resultType":"matrix","result":[` + strings.Join(parts, ",") + `]}}`
}

// gpuAdvisoryFakeProm serves one Pod's quiet, uid-verified GPU readings over
// the window ending at the real current time.
func gpuAdvisoryFakeProm(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		if r.URL.Path == "/api/v1/query" && q == "up" {
			_, _ = w.Write([]byte(authProbeBody))
			return
		}
		mu.Lock()
		seen = append(seen, q)
		mu.Unlock()
		switch {
		case strings.HasPrefix(q, "label_replace(") && strings.Contains(q, dcgmPresenceTagLabel):
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"radar_dcgm_metric":"DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO"},"value":[1700000090,"1"]}]}}`))
		case r.URL.Path == "/api/v1/query_range" && strings.Contains(q, dcgmMetricGREngineUtilRatio):
			end := time.Now().Truncate(time.Minute)
			var pts []prom.DataPoint
			for ts := end.Add(-gpuadvisory.Window); !ts.After(end); ts = ts.Add(time.Minute) {
				value := 0.01
				if strings.Contains(q, "timestamp(") {
					value = float64(ts.Unix())
				}
				pts = append(pts, prom.DataPoint{Timestamp: ts.Unix(), Value: value})
			}
			_, _ = w.Write([]byte(matrixJSON([]prom.Series{{
				Labels:     map[string]string{"Hostname": "n1", "gpu": "0", "UUID": "GPU-0", "namespace": "ml", "pod": "train-0", "pod_uid": "uid-train"},
				DataPoints: pts,
			}})))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestGPUAdvisory_HTTPRoute_ToggleAndGate(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	withCoreDiscovery(t)
	srv, seen := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, k8s.GetResourceCache())
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	const path = "/prometheus/gpu/workloads/Pod/ml/train-0/advisory"

	recordingGate(t, func(gateCall) bool { return false })
	rec := getMetrics(t, h, path)
	var denied GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &denied); err != nil || rec.Code != http.StatusForbidden || denied.Status != GPUTelemetryAccessDenied || denied.Error == "" ||
		!strings.Contains(rec.Body.String(), `"windowSeconds":86400`) || !strings.Contains(rec.Body.String(), `"thresholdPercent":5`) {
		t.Fatalf("denied: status = %d body = %s, want the advisory shape", rec.Code, rec.Body.String())
	}
	if rec := getMetrics(t, h, "/prometheus/gpu/workloads/Service/ml/web/advisory"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error":`) {
		t.Fatalf("unsupported kind: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if q := seen(); len(q) != 0 {
		t.Fatalf("denied requests sent %d Prometheus queries", len(q))
	}

	recordingGate(t, func(c gateCall) bool { return c.namespace == "ml" })
	rec = getMetrics(t, h, path)
	var resp GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("allowed: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 1 || !resp.Devices[0].Fire || resp.WindowSeconds != 86400 || resp.ThresholdPercent != 5 {
		t.Fatalf("allowed resp = %+v", resp)
	}
}

// podGPUSeries is one Pod's readings on GPU gpu of node n1 over the window.
func podGPUSeries(ns, pod, uid, gpu string, ratio float64) prom.Series {
	return prom.Series{
		Labels:     map[string]string{"Hostname": "n1", "gpu": gpu, "UUID": "GPU-n1-" + gpu, "namespace": ns, "pod": pod, "pod_uid": uid},
		DataPoints: advisoryPoints(gpuadvisory.Window, 0, ratio, nil),
	}
}

func advisoryQuerier(series ...prom.Series) *fakeGPUQuerier {
	return &fakeGPUQuerier{
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
		onRange: func(string, time.Time, time.Time, time.Duration) (*prom.QueryResult, error) {
			return &prom.QueryResult{ResultType: "matrix", Series: series}, nil
		},
	}
}

func TestGPUAdvisory_ScalePointerOnlyWhenEveryGPUFires(t *testing.T) {
	node := gpuNode("n1", "2", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	p0 := gpuPod("ml", "trainer-0", "uid-0", "n1", nil, nil)
	p1 := gpuPod("ml", "trainer-1", "uid-1", "n1", nil, nil)
	cache := initGPUCache(t, node, p0, p1)
	quiet := []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.01)}
	oneBusy := []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.6)}

	tests := []struct {
		name       string
		kind       string
		series     []prom.Series
		wantAction resourceactions.ActionID
	}{
		{"Deployment, every GPU quiet", "Deployment", quiet, resourceactions.ActionDeploymentScale},
		{"StatefulSet, every GPU quiet", "StatefulSet", quiet, resourceactions.ActionStatefulSetScale},
		{"Deployment, one GPU busy", "Deployment", oneBusy, ""},
		{"DaemonSet has no scale action", "DaemonSet", quiet, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: tt.kind, Namespace: "ml", Name: "trainer"}
			scope := PodScopeFromPods(tt.kind, "ml", "trainer", []*corev1.Pod{p0, p1}, 10)
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: advisoryQuerier(tt.series...), resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 2 {
				t.Fatalf("resp = %+v err = %v", resp, err)
			}
			if tt.wantAction == "" {
				if resp.ReviewedActions != nil {
					t.Fatalf("reviewedActions = %+v, want none", resp.ReviewedActions)
				}
				return
			}
			got, _ := json.Marshal(resp.ReviewedActions)
			want := `[{"action_id":"` + string(tt.wantAction) + `","target":{"namespace":"ml","name":"trainer"},"evidence":["gpu_advisory:compute_quiet","gpu_device:n1/GPU-n1-0","gpu_device:n1/GPU-n1-1"]}]`
			if string(got) != want {
				t.Fatalf("reviewedActions =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestGPUAdvisory_NoScalePointerWithoutEveryGPUObserved(t *testing.T) {
	node := gpuNode("n1", "2", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	p0 := gpuPod("ml", "trainer-0", "uid-0", "n1", nil, nil)
	p1 := gpuPod("ml", "trainer-1", "uid-1", "n1", corev1.ResourceList{
		"nvidia.com/gpu": resource.MustParse("1"), "nvidia.com/mig-1g.5gb": resource.MustParse("1"),
	}, nil)
	cache := initGPUCache(t, node, p0, p1)
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "trainer"}
	for name, c := range map[string]struct {
		maxPods int
		series  []prom.Series
	}{
		"a Pod with no readings":       {10, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01)}},
		"Pods cut by the scope cap":    {1, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01)}},
		"a MIG slice with no readings": {10, []prom.Series{podGPUSeries("ml", "trainer-0", "uid-0", "0", 0.01), podGPUSeries("ml", "trainer-1", "uid-1", "1", 0.01)}},
	} {
		t.Run(name, func(t *testing.T) {
			scope := PodScopeFromPods("Deployment", "ml", "trainer", []*corev1.Pod{p0, p1}, c.maxPods)
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: advisoryQuerier(c.series...), resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
			if err != nil || len(resp.Devices) == 0 || !resp.Devices[0].Fire {
				t.Fatalf("resp = %+v err = %v", resp, err)
			}
			if resp.ReviewedActions != nil {
				t.Fatalf("reviewedActions = %+v, want none", resp.ReviewedActions)
			}
		})
	}
}

func TestGPUAdvisory_NodeRead(t *testing.T) {
	ctrl := true
	node := gpuNode("n1", "3", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	trainer := gpuPod("ml", "trainer-abc-0", "uid-t", "n1", nil, nil)
	trainer.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-abc", UID: "rs", Controller: &ctrl}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-abc", UID: "rs",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "trainer", UID: "d", Controller: &ctrl}}}}
	notebook := gpuPod("ml", "notebook", "uid-n", "n1", nil, nil)
	busy := gpuPod("ml", "busy-0", "uid-b", "n1", nil, nil)
	hidden := gpuPod("secret", "hidden-0", "uid-h", "n1", nil, nil)
	cache := initGPUCache(t, node, trainer, rs, notebook, busy, hidden)
	withWorkloadDiscovery(t)
	q := advisoryQuerier(
		podGPUSeries("ml", "trainer-abc-0", "uid-t", "0", 0.01),
		podGPUSeries("ml", "busy-0", "uid-b", "1", 0.7),
		podGPUSeries("secret", "hidden-0", "uid-h", "2", 0.01),
	)
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"}
	canReadRS := true
	access := GPUAdvisoryNodeAccess{
		CanReadPod: func(ns string) bool { return ns == "ml" },
		CanGet:     func(group, resource, ns string) bool { return canReadRS && resource == "replicasets" && ns == "ml" },
	}
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, access, advisoryNow)
	if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 3 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	byGPU := map[string]GPUAdvisoryDevice{}
	for _, d := range resp.Devices {
		byGPU[d.GPU] = d
	}
	if d := byGPU["0"]; !d.Fire || d.Pod == nil || d.Pod.Name != "trainer-abc-0" || d.Workload == nil || *d.Workload != (GPUAdvisoryWorkloadRef{Kind: "Deployment", Group: "apps", Name: "trainer"}) {
		t.Fatalf("quiet GPU = %+v (workload %+v)", d, d.Workload)
	}
	if d := byGPU["1"]; d.Fire || d.Reason != gpuadvisory.ReasonActive || d.Workload != nil {
		t.Fatalf("busy GPU = %+v", d)
	}
	if d := byGPU["2"]; d.Fire || d.Reason != gpuadvisory.ReasonAccessDenied || d.Pod != nil {
		t.Fatalf("GPU of a Pod the caller cannot read = %+v", d)
	}
	if body, _ := json.Marshal(resp); strings.Contains(string(body), "hidden-0") || strings.Contains(string(body), "secret") || strings.Contains(string(body), "uid-h") {
		t.Fatalf("hidden Pod leaked: %s", body)
	}
	if resp.ReviewedActions != nil {
		t.Fatalf("a node read carries no reviewed actions: %+v", resp.ReviewedActions)
	}

	canReadRS = false
	resp, _ = collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, access, advisoryNow)
	for _, d := range resp.Devices {
		if d.GPU == "0" && (d.Workload == nil || *d.Workload != (GPUAdvisoryWorkloadRef{Kind: "ReplicaSet", Group: "apps", Name: "trainer-abc"})) {
			t.Fatalf("without get replicasets the workload stops at the Pod's own controller: %+v", d.Workload)
		}
	}
}

func TestGPUAdvisory_NodeReadIdleGPUIsNotMissingPodUID(t *testing.T) {
	node := gpuNode("n1", "2", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	cache := initGPUCache(t, node, gpuPod("ml", "train-0", "uid-t", "n1", nil, nil))
	idle := prom.Series{
		Labels:     map[string]string{"Hostname": "n1", "gpu": "1", "UUID": "GPU-n1-1"},
		DataPoints: advisoryPoints(gpuadvisory.Window, 0, 0, nil),
	}
	q := advisoryQuerier(podGPUSeries("ml", "train-0", "uid-t", "0", 0.01), idle)
	access := GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }, CanGet: func(string, string, string) bool { return false }}
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"}, access, advisoryNow)
	if err != nil || len(resp.Devices) != 2 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	for _, d := range resp.Devices {
		if d.Reason == gpuadvisory.ReasonNoPodUID {
			t.Fatalf("GPU %s reads no_pod_uid although the exporter sends Pod UIDs: %+v", d.GPU, d)
		}
		if d.GPU == "1" && (d.Pod != nil || d.Reason != gpuadvisory.ReasonDeviceOnly) {
			t.Fatalf("idle GPU = %+v, want device_only without a Pod", d)
		}
	}
}

func TestGPUAdvisory_NodeHTTPRoute_ToggleAndGate(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	withCoreDiscovery(t)
	srv, seen := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, k8s.GetResourceCache())
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	const path = "/prometheus/gpu/nodes/n1/advisory"

	calls := recordingGate(t, func(c gateCall) bool { return c.resource != "nodes" })
	rec := getMetrics(t, h, path)
	var denied GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &denied); err != nil || rec.Code != http.StatusForbidden || denied.Status != GPUTelemetryAccessDenied || len(denied.Devices) != 0 {
		t.Fatalf("denied: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if len(*calls) != 1 || (*calls)[0] != (gateCall{"", "nodes", "", "get"}) {
		t.Fatalf("gate calls = %+v, want only get nodes", *calls)
	}
	if q := seen(); len(q) != 0 {
		t.Fatalf("denied requests sent %d Prometheus queries", len(q))
	}

	recordingGate(t, func(gateCall) bool { return true })
	rec = getMetrics(t, h, path)
	var resp GPUAdvisoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("allowed: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if resp.Status != GPUTelemetryAvailable || resp.Target.Scope != GPUTargetScopeNode || len(resp.Devices) != 1 || !resp.Devices[0].Fire {
		t.Fatalf("allowed resp = %s", rec.Body.String())
	}
}

func TestGPUAdvisory_NodeReadJudgesTheCurrentPodLikeItsWorkload(t *testing.T) {
	pod := gpuPod("ml", "train-0", "uid-new", "n1", nil, nil)
	cache := initGPUCache(t, exclusiveGPUNode("n1"), pod)
	q := advisoryQuerier(
		advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-old"}, advisoryPoints(gpuadvisory.Window, 61*time.Minute, 0, nil)),
		advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-new"}, advisoryPoints(time.Hour, 0, 0, nil)),
	)
	deps := gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}
	nodeResp, err := collectNodeGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }, CanGet: func(string, string, string) bool { return true }}, advisoryNow)
	if err != nil || len(nodeResp.Devices) != 1 {
		t.Fatalf("node resp = %+v err = %v", nodeResp, err)
	}
	scope := PodScopeFromPods("Pod", "ml", "train-0", []*corev1.Pod{pod}, 1)
	podResp, err := collectGPUAdvisory(context.Background(), deps, GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}, &scope, advisoryNow)
	if err != nil || len(podResp.Devices) != 1 {
		t.Fatalf("pod resp = %+v err = %v", podResp, err)
	}
	if n, p := nodeResp.Devices[0].Reason, podResp.Devices[0].Reason; n != gpuadvisory.ReasonWindowIncomplete || n != p {
		t.Fatalf("recreated Pod: node reason %q, workload reason %q, want both %q", n, p, gpuadvisory.ReasonWindowIncomplete)
	}
}

func TestGPUAdvisory_HTTPRouteKeepsPodScopeFailureStatus(t *testing.T) {
	srv, _ := gpuAdvisoryFakeProm(t)
	client := NewClient(nil, nil, "gpu-advisory-test", nil, false, nil)
	client.Configure(srv.URL, nil)
	t.Cleanup(func() { _ = client.Close() })
	h := metricsRouter(client)
	recordingGate(t, func(gateCall) bool { return true })
	telemetry := getMetrics(t, h, "/prometheus/gpu/workloads/Deployment/ml/trainer")
	advisory := getMetrics(t, h, "/prometheus/gpu/workloads/Deployment/ml/trainer/advisory")
	if advisory.Code != http.StatusServiceUnavailable || telemetry.Code != advisory.Code {
		t.Fatalf("cache not ready: advisory %d, telemetry %d (%s)", advisory.Code, telemetry.Code, advisory.Body.String())
	}
}

// evaluateGPUDevice converts provenance by name, so the engine's strings must
// be the rules' own.
func TestGPUAdvisory_ProvenanceNamesMatchRules(t *testing.T) {
	for engine, rule := range map[GPUAttributionProvenance]gpuadvisory.Provenance{
		GPUProvenanceUIDVerified:  gpuadvisory.ProvenanceUIDVerified,
		GPUProvenancePodLabelOnly: gpuadvisory.ProvenancePodLabelOnly,
		GPUProvenanceDeviceOnly:   gpuadvisory.ProvenanceDeviceOnly,
	} {
		if gpuadvisory.Provenance(engine) != rule {
			t.Errorf("engine provenance %q, rules %q", engine, rule)
		}
	}
}

// withWorkloadDiscovery serves the workload kinds' discovery, which ownership
// needs to resolve controller references.
func withWorkloadDiscovery(t *testing.T) {
	t.Helper()
	verbs := metav1.Verbs{"get", "list", "watch"}
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: verbs}}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: verbs},
			{Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: verbs},
		}},
		{GroupVersion: "batch/v1", APIResources: []metav1.APIResource{
			{Name: "jobs", Kind: "Job", Namespaced: true, Verbs: verbs},
			{Name: "cronjobs", Kind: "CronJob", Namespaced: true, Verbs: verbs},
		}},
	}
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

func ptrTo[T any](v T) *T { return &v }

func TestGPUAdvisory_NoScalePointerWithResourceClaims(t *testing.T) {
	node := gpuNode("n1", "1", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)
	p0 := gpuPod("ml", "trainer-0", "uid-0", "n1", nil, nil)
	p0.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "extra", ResourceClaimName: ptrTo("more-gpus")}}
	cache := initGPUCache(t, node, p0)
	scope := PodScopeFromPods("Deployment", "ml", "trainer", []*corev1.Pod{p0}, 10)
	devices := []GPUAdvisoryDevice{{Node: "n1", GPU: "0", UUID: "GPU-n1-0", Fire: true, Pod: &GPUPodRef{Namespace: "ml", Name: "trainer-0", UID: "uid-0"}}}
	if gpuAdvisoryEveryGPUObserved(devices, &scope, cache) {
		t.Fatal("a Pod holding a resource claim has GPUs its extended resources do not count")
	}
}

// A workload read queries only its own Pods; another workload's Pod reporting
// on the same GPU at the same time must still make it shared, without naming it.
func TestGPUAdvisory_WorkloadSeesSharingWithOtherWorkloads(t *testing.T) {
	cache := initGPUCache(t, exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))
	own := advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train"}, advisoryPoints(gpuadvisory.Window, 0, 0, nil))
	other := advisorySeries("n1", "0", map[string]string{"namespace": "team-b", "pod": "other-0", "pod_uid": "uid-other"}, advisoryPoints(3*time.Hour, 2*time.Hour, 0, nil))
	q := &fakeGPUQuerier{
		onInstant: func(string) (*prom.QueryResult, error) { return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil },
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if strings.Contains(query, `UUID=~"^(GPU-n1-0)$"`) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{own, other}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{own}}, nil
		},
	}
	scope, failure := resolveGPUWorkloadPodScope(context.Background(), cache, "Pod", "ml", "train-0")
	if failure != nil {
		t.Fatalf("scope failure: %+v", failure)
	}
	resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}, &scope, advisoryNow)
	if err != nil || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	if d := resp.Devices[0]; d.Fire || d.Reason != gpuadvisory.ReasonSharingUnknown {
		t.Fatalf("GPU shared with another workload = (fire=%v, %q), want %q", d.Fire, d.Reason, gpuadvisory.ReasonSharingUnknown)
	}
	if body, _ := json.Marshal(resp); strings.Contains(string(body), "other-0") || strings.Contains(string(body), "team-b") || strings.Contains(string(body), "uid-other") {
		t.Fatalf("the other workload's Pod leaked: %s", body)
	}
}

// The node read treats a virtual-GPU marker on any of a GPU's series as
// sharing; a workload read must too, even when only a series outside the
// workload carries it.
func TestGPUAdvisory_WorkloadSeesVirtualGPUMarkerOutsideItsSeries(t *testing.T) {
	pod := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	cache := initGPUCache(t, exclusiveGPUNode("n1"), pod)
	own := advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train"}, advisoryPoints(gpuadvisory.Window, 0, 0, nil))
	marked := advisorySeries("n1", "0", map[string]string{"vgpu": "1"}, advisoryPoints(3*time.Hour, 2*time.Hour, 0, nil))
	delete(marked.Labels, "namespace")
	delete(marked.Labels, "pod")
	q := &fakeGPUQuerier{
		onInstant: func(string) (*prom.QueryResult, error) { return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil },
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if strings.Contains(query, `UUID=~"^(GPU-n1-0)$"`) {
				return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{own, marked}}, nil
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{own}}, nil
		},
	}
	scope := PodScopeFromPods("Deployment", "ml", "trainer", []*corev1.Pod{pod}, 10)
	resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "trainer"}, &scope, advisoryNow)
	if err != nil || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	if d := resp.Devices[0]; d.Fire || d.Reason != gpuadvisory.ReasonSharingUnknown {
		t.Fatalf("GPU with a virtual-GPU marker = (fire=%v, %q), want %q", d.Fire, d.Reason, gpuadvisory.ReasonSharingUnknown)
	}
	if resp.ReviewedActions != nil {
		t.Fatalf("reviewedActions = %+v, want none", resp.ReviewedActions)
	}
}

func TestGPUAdvisory_NodeReadRefusesAPodYoungerThanTheWindow(t *testing.T) {
	pod := gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)
	pod.CreationTimestamp = metav1.NewTime(advisoryNow.Truncate(time.Minute).Add(-(23*time.Hour + 50*time.Minute)))
	cache := initGPUCache(t, exclusiveGPUNode("n1"), pod)
	q := advisoryQuerier(advisorySeries("n1", "0", map[string]string{"pod_uid": "uid-train"}, advisoryPoints(23*time.Hour+50*time.Minute, 0, 0, nil)))
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }, CanGet: func(string, string, string) bool { return true }}, advisoryNow)
	if err != nil || len(resp.Devices) != 1 {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	if d := resp.Devices[0]; d.Fire || d.Reason != gpuadvisory.ReasonWindowIncomplete {
		t.Fatalf("Pod created 23h50m ago = (fire=%v, %q), want %q", d.Fire, d.Reason, gpuadvisory.ReasonWindowIncomplete)
	}
}

// Prometheus repeats a series' last scrape at every step for its lookback when
// no staleness marker ends it, so step values alone can hide a gap or keep an
// old reading fresh. The read checks each step's scrape time.
func TestGPUAdvisory_RepeatedReadingsAreNotSamples(t *testing.T) {
	end := advisoryNow.Truncate(time.Minute)
	tests := []struct {
		name string
		// scrapedAt is when the reading at step ts was really scraped.
		scrapedAt  func(ts time.Time) time.Time
		wantReason gpuadvisory.Reason
	}{
		{
			name: "a 14-minute outage repeated for 5 minutes of lookback",
			scrapedAt: func(ts time.Time) time.Time {
				outage := end.Add(-10 * time.Hour)
				if ts.After(outage) && !ts.After(outage.Add(14*time.Minute)) {
					return outage
				}
				return ts
			},
			wantReason: gpuadvisory.ReasonSampleGap,
		},
		{
			name: "the exporter stopped 8 minutes ago",
			scrapedAt: func(ts time.Time) time.Time {
				if stop := end.Add(-8 * time.Minute); ts.After(stop) {
					return stop
				}
				return ts
			},
			wantReason: gpuadvisory.ReasonStale,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := initGPUCache(t, exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))
			values := advisoryPoints(gpuadvisory.Window, 0, 0, func(off time.Duration) bool {
				// The lookback ends 5 minutes after the last real scrape.
				ts := end.Add(-off)
				return ts.Sub(tt.scrapedAt(ts)) > 5*time.Minute
			})
			var stamps []prom.DataPoint
			for _, dp := range values {
				stamps = append(stamps, prom.DataPoint{Timestamp: dp.Timestamp, Value: float64(tt.scrapedAt(time.Unix(dp.Timestamp, 0)).Unix())})
			}
			lbls := map[string]string{"pod_uid": "uid-train"}
			var timestampQueries []string
			q := &fakeGPUQuerier{
				keepScrapeTimes: true,
				onInstant:       func(string) (*prom.QueryResult, error) { return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil },
				onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
					if strings.HasPrefix(strings.TrimLeft(query, "("), "timestamp(") {
						timestampQueries = append(timestampQueries, query)
						s := advisorySeries("n1", "0", lbls, stamps)
						delete(s.Labels, "__name__")
						return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{s}}, nil
					}
					s := advisorySeries("n1", "0", lbls, values)
					s.Labels["__name__"] = dcgmMetricGREngineUtilRatio
					return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{s}}, nil
				},
			}
			scope, failure := resolveGPUWorkloadPodScope(context.Background(), cache, "Pod", "ml", "train-0")
			if failure != nil {
				t.Fatalf("scope failure: %+v", failure)
			}
			resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache},
				GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}, &scope, advisoryNow)
			if err != nil || len(resp.Devices) != 1 {
				t.Fatalf("resp = %+v err = %v", resp, err)
			}
			if d := resp.Devices[0]; d.Fire || d.Reason != tt.wantReason {
				t.Fatalf("decision = (fire=%v, %q), want %q", d.Fire, d.Reason, tt.wantReason)
			}
			// One timestamp() per vector selector of the value query, so each
			// reading is matched to its own scrape time.
			if len(timestampQueries) != 1 || strings.Count(timestampQueries[0], "timestamp(") != 4 {
				t.Fatalf("timestamp queries = %q", timestampQueries)
			}
		})
	}
}

func TestGPUAdvisory_NodeReadWorkloadFollowsOwnerUIDs(t *testing.T) {
	ctrl := true
	pod := gpuPod("ml", "trainer-abc-0", "uid-t", "n1", nil, nil)
	pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "trainer-abc", UID: "rs-old", Controller: &ctrl}}
	// A later ReplicaSet with the same name is not the Pod's controller.
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "trainer-abc", UID: "rs-new",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "other", UID: "d", Controller: &ctrl}}}}
	cache := initGPUCache(t, exclusiveGPUNode("n1"), pod, rs)
	withWorkloadDiscovery(t)
	resp, err := collectNodeGPUAdvisory(context.Background(), gpuDeps{q: advisoryQuerier(podGPUSeries("ml", "trainer-abc-0", "uid-t", "0", 0.01)), resolve: singleClusterScopeResolver(), cache: cache},
		GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: "n1"},
		GPUAdvisoryNodeAccess{CanReadPod: func(string) bool { return true }, CanGet: func(string, string, string) bool { return true }}, advisoryNow)
	if err != nil || len(resp.Devices) != 1 || !resp.Devices[0].Fire {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
	if w := resp.Devices[0].Workload; w != nil {
		t.Fatalf("workload = %+v, want none: the ReplicaSet by that name is a later one", w)
	}
}

// largeAdvisoryWorkload is a 64-Pod workload, one quiet GPU each, with both
// DCGM schemas present.
func largeAdvisoryWorkload(t *testing.T) (*k8s.ResourceCache, *PodScope, []prom.Series) {
	t.Helper()
	objs := []runtime.Object{gpuNode("n1", "64", map[string]string{"nvidia.com/gpu.sharing-strategy": "none", "nvidia.com/gpu.replicas": "1"}, nil, nil)}
	var pods []*corev1.Pod
	var series []prom.Series
	for i := range 64 {
		p := gpuPod("ml", fmt.Sprintf("trainer-%d", i), fmt.Sprintf("uid-%d", i), "n1", nil, nil)
		pods = append(pods, p)
		objs = append(objs, p)
		series = append(series, podGPUSeries("ml", p.Name, string(p.UID), fmt.Sprint(i), 0.01))
	}
	cache := initGPUCache(t, objs...)
	scope := PodScopeFromPods("Deployment", "ml", "trainer", pods, 100)
	return cache, &scope, series
}

func allDCGMPresent(query string) (*prom.QueryResult, error) {
	if strings.Contains(query, dcgmPresenceTagLabel) {
		names := make([]string, 0, len(dcgmMetrics))
		for _, spec := range dcgmMetrics {
			names = append(names, spec.name)
		}
		return gpuPresenceResult(names...), nil
	}
	return &prom.QueryResult{ResultType: "vector"}, nil
}

func isComputeQuery(query string) bool {
	for _, spec := range dcgmMetrics {
		if spec.kind == dcgmKindCompute && strings.Contains(query, spec.name) {
			return true
		}
	}
	return false
}

func TestGPUAdvisory_ReadsOnlyWhatTheRulesUse(t *testing.T) {
	cache, scope, series := largeAdvisoryWorkload(t)
	q := &fakeGPUQuerier{
		onInstant: allDCGMPresent,
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if isComputeQuery(query) {
				return &prom.QueryResult{ResultType: "matrix", Series: series}, nil
			}
			return &prom.QueryResult{ResultType: "matrix"}, nil
		},
	}
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "trainer"}
	resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, scope, advisoryNow)
	if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 64 {
		t.Fatalf("status %q (%s), %d devices, err %v", resp.Status, resp.Reason, len(resp.Devices), err)
	}
	for _, call := range q.rangeCalls {
		if strings.Contains(call, dcgmMetricFBFreeBytes) || strings.Contains(call, dcgmMetricFBFreeMiB) {
			t.Fatalf("advisory read queried framebuffer free: %s", call)
		}
		if strings.HasPrefix(strings.TrimLeft(call, "("), "timestamp(") && !isComputeQuery(call) {
			t.Fatalf("advisory read paired framebuffer readings with scrape times: %s", call)
		}
	}
	// Per batch: value + scrape times for 4 compute metrics, value for 2
	// framebuffer-used metrics; then the co-residency read of 4 compute metrics.
	batches := (64 + gpuPodBatchSize - 1) / gpuPodBatchSize
	if want := batches*(4*2+2) + batches*4; len(q.rangeCalls) != want {
		t.Fatalf("%d range queries, want %d", len(q.rangeCalls), want)
	}
}

func TestGPUAdvisory_QueriesRunFourAtATime(t *testing.T) {
	cache, scope, series := largeAdvisoryWorkload(t)
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	q := &fakeGPUQuerier{
		onInstant: allDCGMPresent,
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			mu.Lock()
			inFlight++
			maxInFlight = max(maxInFlight, inFlight)
			mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			inFlight--
			mu.Unlock()
			if isComputeQuery(query) {
				return &prom.QueryResult{ResultType: "matrix", Series: series}, nil
			}
			return &prom.QueryResult{ResultType: "matrix"}, nil
		},
	}
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Deployment", Namespace: "ml", Name: "trainer"}
	resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, scope, advisoryNow)
	if err != nil || resp.Status != GPUTelemetryAvailable || len(resp.Devices) != 64 {
		t.Fatalf("status %q (%s), %d devices, err %v", resp.Status, resp.Reason, len(resp.Devices), err)
	}
	if maxInFlight < 2 || maxInFlight > 4 {
		t.Fatalf("at most %d queries in flight, want 2 to 4", maxInFlight)
	}
}

func TestGPUAdvisory_MissingScrapeTimesIsAQueryFailure(t *testing.T) {
	cache := initGPUCache(t, exclusiveGPUNode("n1"), gpuPod("ml", "train-0", "uid-train", "n1", nil, nil))
	q := &fakeGPUQuerier{
		keepScrapeTimes: true,
		onInstant: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, dcgmPresenceTagLabel) {
				return gpuPresenceResult(dcgmMetricGREngineUtilRatio), nil
			}
			return &prom.QueryResult{ResultType: "vector"}, nil
		},
		onRange: func(query string, _, _ time.Time, _ time.Duration) (*prom.QueryResult, error) {
			if strings.HasPrefix(strings.TrimLeft(query, "("), "timestamp(") {
				return &prom.QueryResult{ResultType: "matrix"}, nil
			}
			return &prom.QueryResult{ResultType: "matrix", Series: []prom.Series{podGPUSeries("ml", "train-0", "uid-train", "0", 0.01)}}, nil
		},
	}
	scope := PodScopeFromPods("Pod", "ml", "train-0", []*corev1.Pod{gpuPod("ml", "train-0", "uid-train", "n1", nil, nil)}, 10)
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: "Pod", Namespace: "ml", Name: "train-0"}
	resp, err := collectGPUAdvisory(context.Background(), gpuDeps{q: q, resolve: singleClusterScopeResolver(), cache: cache}, target, &scope, advisoryNow)
	if err != nil || resp.Status != GPUTelemetryQueryFailed || !strings.Contains(resp.Reason, "no scrape times") {
		t.Fatalf("status %q (%s), err %v", resp.Status, resp.Reason, err)
	}
}
