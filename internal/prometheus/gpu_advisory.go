package prometheus

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
	corev1 "k8s.io/api/core/v1"
)

// GPUAdvisoryEnabled reports RADAR_GPU_ADVISORY=on. The advisory is off unless
// an operator turns it on: it stays a validation-only surface until it has
// been proven against real GPUs.
func GPUAdvisoryEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("RADAR_GPU_ADVISORY"))) {
	case "on", "1", "true":
		return true
	}
	return false
}

// ErrGPUConnectionChanged means the metrics connection changed while the
// advisory was being read; the answer would mix two backends.
var ErrGPUConnectionChanged = errors.New("metrics connection changed; retry the request")

// GPUAdvisoryResponse is the efficiency advisory for one workload: one entry
// per observed GPU, each either firing or carrying one suppression reason.
// Callers must inspect Status first; it is the telemetry read's state, and
// Devices is empty unless it is "available".
type GPUAdvisoryResponse struct {
	Status       GPUTelemetryState `json:"status"`
	Reason       string            `json:"reason,omitempty"`
	Error        string            `json:"error,omitempty"`
	Target       GPUTarget         `json:"target"`
	ClusterScope *ClusterScope     `json:"clusterScope,omitempty"`
	EvaluatedAt  int64             `json:"evaluatedAt"`
	// WindowSeconds and ThresholdPercent are the rule every entry was judged by.
	WindowSeconds    int64   `json:"windowSeconds"`
	ThresholdPercent float64 `json:"thresholdPercent"`
	Pods             *int    `json:"pods,omitempty"`
	PodsTotal        int     `json:"podsTotal,omitempty"`
	// Devices is always a non-null JSON array.
	Devices []GPUAdvisoryDevice `json:"devices"`
}

// GPUAdvisoryDevice is the decision for one GPU the workload's Pods were seen
// on. Fire means compute-quiet for the whole window; otherwise Reason says why
// not. Memory in use is reported as a fact and never decides the outcome.
type GPUAdvisoryDevice struct {
	Node       string                   `json:"node"`
	GPU        string                   `json:"gpu,omitempty"`
	UUID       string                   `json:"uuid,omitempty"`
	ModelName  string                   `json:"modelName,omitempty"`
	MIGProfile string                   `json:"migProfile,omitempty"`
	Sharing    accelerators.SharingMode `json:"sharing"`
	// Pod is set when the reading is attributed to one Pod on an unshared GPU.
	Pod                 *GPUPodRef         `json:"pod,omitempty"`
	ComputeMetricFamily GPUMetricFamily    `json:"computeMetricFamily,omitempty"`
	Fire                bool               `json:"fire"`
	Reason              gpuadvisory.Reason `json:"reason,omitempty"`
	// Set only when Fire, in Unix seconds and percent.
	WindowStart   int64    `json:"windowStart,omitempty"`
	WindowEnd     int64    `json:"windowEnd,omitempty"`
	P50Percent    *float64 `json:"p50Percent,omitempty"`
	P95Percent    *float64 `json:"p95Percent,omitempty"`
	VRAMUsedBytes *int64   `json:"vramUsedBytes,omitempty"`
}

// GPUAdvisoryForWorkload is the shared entry point behind the REST route and
// MCP. It performs no per-user check: callers own the same gate as the
// workload GPU route, because the cache is read under Radar's identity.
// Scope failures come back as a response Status; errors are reserved for a
// closed or changed connection and cancellation.
func (client *Client) GPUAdvisoryForWorkload(ctx context.Context, kind, namespace, name string) (GPUAdvisoryResponse, error) {
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: canonicalGPUWorkloadKind(kind), Namespace: namespace, Name: name}
	podScope, failure := resolveGPUWorkloadPodScope(ctx, client.cache, target.Kind, namespace, name)
	if failure != nil {
		if failure.status == "" {
			return GPUAdvisoryResponse{}, context.Canceled
		}
		return gpuAdvisoryStatus(target, failure.status, failure.reason), nil
	}
	generation, epoch := client.DiscoveryGeneration(), client.BackendEpoch()
	queryCtx, cancel := context.WithTimeout(ctx, gpuQueryTimeout)
	defer cancel()
	resp, err := collectGPUAdvisory(queryCtx, productionGPUDeps(queryCtx, client), target, &podScope, time.Now())
	if client.Closed() || portforward.IsMemberClosed(ctx, err) {
		return GPUAdvisoryResponse{}, errors.New(ConnectionClosedMessage)
	}
	if errors.Is(err, errDiscoverySuperseded) || generation != client.DiscoveryGeneration() || epoch != client.BackendEpoch() {
		return GPUAdvisoryResponse{}, ErrGPUConnectionChanged
	}
	if err != nil {
		if ctx.Err() != nil {
			return GPUAdvisoryResponse{}, ctx.Err()
		}
		return gpuAdvisoryStatus(target, GPUTelemetryQueryFailed, sanitizeGPUQueryError("advisory", err)), nil
	}
	return resp, nil
}

// handleWorkloadGPUAdvisory serves
// GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name}/advisory.
// 404 while RADAR_GPU_ADVISORY is off. Otherwise it has the workload GPU
// route's gate, scope and status codes, and reads the advisory window
// (gpuadvisory.Window at gpuadvisory.ExpectedSampleInterval).
func (h Routes) handleWorkloadGPUAdvisory(w http.ResponseWriter, r *http.Request) {
	if !GPUAdvisoryEnabled() {
		writeError(w, http.StatusNotFound, "The GPU efficiency advisory is not enabled on this Radar.")
		return
	}
	target, refusalStatus, refusal := gpuWorkloadTarget(r, chi.URLParam(r, "kind"), chi.URLParam(r, "namespace"), chi.URLParam(r, "name"))
	if refusal != nil {
		writeGPUTelemetry(w, refusalStatus, refusal)
		return
	}
	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			writeJSON(w, http.StatusOK, gpuAdvisoryStatus(target, GPUTelemetryPrometheusUnavailable, connectionErr.Error()))
			return
		}
		writeError(w, http.StatusServiceUnavailable, connectionErr.Error())
		return
	}
	resp, err := client.GPUAdvisoryForWorkload(r.Context(), target.Kind, target.Namespace, target.Name)
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, ErrGPUConnectionChanged):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, gpuAdvisoryHTTPStatus(resp.Status), resp)
}

func gpuAdvisoryHTTPStatus(status GPUTelemetryState) int {
	if status == GPUTelemetryAccessDenied {
		return http.StatusForbidden
	}
	return http.StatusOK
}

func gpuAdvisoryStatus(target GPUTarget, status GPUTelemetryState, reason string) GPUAdvisoryResponse {
	resp := newGPUAdvisoryResponse(target, time.Now())
	resp.Status = status
	resp.Reason = reason
	if status == GPUTelemetryAccessDenied {
		resp.Error = reason
	}
	return resp
}

func newGPUAdvisoryResponse(target GPUTarget, now time.Time) GPUAdvisoryResponse {
	return GPUAdvisoryResponse{
		Target:           target,
		EvaluatedAt:      now.Unix(),
		WindowSeconds:    int64(gpuadvisory.Window / time.Second),
		ThresholdPercent: gpuadvisory.ActivityThresholdPercent,
		Devices:          []GPUAdvisoryDevice{},
	}
}

// collectGPUAdvisory reads the workload's GPUs over the advisory window with
// per-sample attribution, through the same scope checks and workload filtering
// as the telemetry route, and evaluates each GPU.
func collectGPUAdvisory(ctx context.Context, deps gpuDeps, target GPUTarget, podScope *PodScope, now time.Time) (GPUAdvisoryResponse, error) {
	step := gpuadvisory.ExpectedSampleInterval
	end := now.Truncate(step)
	tel, err := collectGPUTelemetry(ctx, deps, target, gpuTelemetryOptions{
		rangeName: "24h",
		useRange:  true,
		start:     end.Add(-gpuadvisory.Window),
		end:       end,
		step:      step,
		now:       now,
		podScope:  podScope,
		perSample: true,
	})
	resp := newGPUAdvisoryResponse(target, now)
	if err != nil {
		return resp, err
	}
	resp.Status = tel.Status
	resp.Reason = tel.Reason
	resp.ClusterScope = tel.ClusterScope
	resp.Pods = tel.Pods
	resp.PodsTotal = tel.PodsTotal
	if tel.Status != GPUTelemetryAvailable {
		return resp, nil
	}
	uids := map[string]string{}
	for _, id := range podScope.Identities {
		uids[id.Name] = id.UID
	}
	for _, dev := range tel.Devices {
		resp.Devices = append(resp.Devices, evaluateGPUDevice(dev, deps.cache, target.Namespace, uids, now))
	}
	return resp, nil
}

func evaluateGPUDevice(dev GPUDeviceTelemetry, cache *k8s.ResourceCache, namespace string, uids map[string]string, now time.Time) GPUAdvisoryDevice {
	in := gpuadvisory.Input{Now: now, Telemetry: gpuadvisory.TelemetryAvailable}
	if dev.Pod != nil {
		in.LivePodUID = uids[dev.Pod.Name]
		if pod := cachedPod(cache, namespace, dev.Pod.Name); pod != nil {
			in.LivePodUID = string(pod.UID)
			in.Serving = servingPod(pod)
		}
	}
	mig := dev.MIGInstanceID != "" || dev.MIGComputeInstanceID != "" || dev.MIGProfile != ""
	for _, s := range dev.attributed {
		sample := gpuadvisory.Sample{
			Timestamp:               time.Unix(s.timestamp, 0),
			GraphicsActivityPercent: s.computePercent,
			PodUID:                  s.attr.podUID,
			Provenance:              gpuadvisory.Provenance(s.provenance),
			SharingMode:             dev.Sharing,
			MIG:                     mig,
			DeviceUUID:              dev.UUID,
			Node:                    dev.Node,
			VRAMUsedBytes:           s.fbUsedBytes,
		}
		in.Samples = append(in.Samples, sample)
	}
	d := gpuadvisory.Evaluate(in)
	out := GPUAdvisoryDevice{
		Node:                dev.Node,
		GPU:                 dev.GPU,
		UUID:                dev.UUID,
		ModelName:           dev.ModelName,
		MIGProfile:          dev.MIGProfile,
		Sharing:             dev.Sharing,
		Pod:                 dev.Pod,
		ComputeMetricFamily: dev.ComputeMetricFamily,
		Fire:                d.Fire,
		Reason:              d.Reason,
	}
	if d.Fire {
		out.WindowStart = d.WindowStart.Unix()
		out.WindowEnd = d.WindowEnd.Unix()
		out.P50Percent = &d.P50Percent
		out.P95Percent = &d.P95Percent
		out.VRAMUsedBytes = d.VRAMUsedBytes
	}
	return out
}

func cachedPod(cache *k8s.ResourceCache, namespace, name string) *corev1.Pod {
	if cache == nil || cache.Pods() == nil {
		return nil
	}
	pod, err := cache.Pods().Pods(namespace).Get(name)
	if err != nil {
		return nil
	}
	return pod
}

// servingPod recognizes Pods of KServe InferenceServices and
// LLMInferenceServices, Knative Services and KubeRay RayServices by the labels
// their controllers set. Inference servers legitimately hold a GPU while
// waiting for requests; a false positive only withholds the advisory.
func servingPod(pod *corev1.Pod) bool {
	l := pod.Labels
	return l["serving.kserve.io/inferenceservice"] != "" ||
		l["app.kubernetes.io/part-of"] == "llminferenceservice" ||
		l["serving.knative.dev/service"] != "" ||
		l["ray.io/originated-from-crd"] == "RayService"
}
