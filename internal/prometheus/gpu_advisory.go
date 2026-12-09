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
	"github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GPUAdvisoryMode is how the operator turned on the efficiency advisory.
type GPUAdvisoryMode string

const (
	GPUAdvisoryOff GPUAdvisoryMode = ""
	// GPUAdvisoryOn shows only firing GPUs and the Pod UID setup hint in the UI.
	GPUAdvisoryOn GPUAdvisoryMode = "on"
	// GPUAdvisoryValidation also shows why every other GPU did not fire.
	GPUAdvisoryValidation GPUAdvisoryMode = "validation"
)

// GPUAdvisoryModeFromEnv reads RADAR_GPU_ADVISORY. The advisory is off unless
// an operator turns it on. REST and MCP answer the same in both modes; only
// what the UI shows differs.
func GPUAdvisoryModeFromEnv() GPUAdvisoryMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("RADAR_GPU_ADVISORY"))) {
	case "on", "1", "true":
		return GPUAdvisoryOn
	case "validation":
		return GPUAdvisoryValidation
	}
	return GPUAdvisoryOff
}

// GPUAdvisoryEnabled reports whether the advisory is on in either mode.
func GPUAdvisoryEnabled() bool {
	return GPUAdvisoryModeFromEnv() != GPUAdvisoryOff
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
	// httpStatus, when set, is the REST status for a Pod scope failure.
	httpStatus int
	// ReviewedActions is set only when every GPU of a Deployment or
	// StatefulSet fires: its reviewed scale action and the evidence for it.
	ReviewedActions []GPUAdvisoryReviewedAction `json:"reviewed_actions,omitempty"`
}

// GPUAdvisoryReviewedAction points at a reviewed resource action (GET
// /api/resource-actions) the advisory's evidence supports. It has the same
// JSON shape as an Issue's reviewed action. A pointer is not an approval:
// running it still takes that action's preview and execute.
type GPUAdvisoryReviewedAction struct {
	ActionID resourceactions.ActionID  `json:"action_id"`
	Target   resourceactions.TargetRef `json:"target"`
	// Evidence codes are "<source>:<detail>": gpu_advisory:compute_quiet,
	// then gpu_device:<node>/<uuid or index> for every GPU that fired.
	Evidence []string `json:"evidence"`
}

// GPUAdvisoryWorkloadRef is the controller a firing Pod belongs to, as far as
// the caller can read its owner chain; absent when the Pod has no controller.
type GPUAdvisoryWorkloadRef struct {
	Kind  string `json:"kind"`
	Group string `json:"group,omitempty"`
	Name  string `json:"name"`
}

// GPUAdvisoryDevice is the decision for one GPU the workload's Pods were seen
// on. Fire means compute-quiet for the whole window; otherwise Reason says why
// not. Memory in use is reported as a fact and never decides the outcome.
type GPUAdvisoryDevice struct {
	Node       string `json:"node"`
	GPU        string `json:"gpu,omitempty"`
	UUID       string `json:"uuid,omitempty"`
	ModelName  string `json:"modelName,omitempty"`
	MIGProfile string `json:"migProfile,omitempty"`
	// MIGInstanceID and MIGComputeInstanceID name a MIG slice, as on telemetry.
	MIGInstanceID        string                   `json:"migInstanceId,omitempty"`
	MIGComputeInstanceID string                   `json:"migComputeInstanceId,omitempty"`
	Sharing              accelerators.SharingMode `json:"sharing"`
	// Pod is set when the reading is attributed to one Pod on an unshared GPU.
	Pod *GPUPodRef `json:"pod,omitempty"`
	// Workload is set on a firing GPU in a node read: the Pod's controller.
	Workload            *GPUAdvisoryWorkloadRef `json:"workload,omitempty"`
	ComputeMetricFamily GPUMetricFamily         `json:"computeMetricFamily,omitempty"`
	Fire                bool                    `json:"fire"`
	Reason              gpuadvisory.Reason      `json:"reason,omitempty"`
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
	target := GPUTarget{Scope: GPUTargetScopeWorkload, Kind: CanonicalGPUWorkloadKind(kind), Namespace: namespace, Name: name}
	podScope, failure := resolveGPUWorkloadPodScope(ctx, client.cache, target.Kind, namespace, name)
	if failure != nil {
		if failure.status == "" {
			return GPUAdvisoryResponse{}, context.Canceled
		}
		resp := GPUAdvisoryStatusResponse(target, failure.status, failure.reason)
		resp.httpStatus = failure.httpStatus
		return resp, nil
	}
	return client.runGPUAdvisory(ctx, target, func(queryCtx context.Context, deps gpuDeps) (GPUAdvisoryResponse, error) {
		return collectGPUAdvisory(queryCtx, deps, target, &podScope, time.Now())
	})
}

// GPUAdvisoryNodeAccess is what a node advisory reads as the caller: Pods per
// namespace, as the node GPU telemetry route redacts them, and `get` on the
// controller hops that name a firing Pod's workload.
type GPUAdvisoryNodeAccess struct {
	CanReadPod func(namespace string) bool
	CanGet     func(group, resource, namespace string) bool
}

// GPUAdvisoryForNode is the shared entry point behind the node advisory route
// and MCP: one decision per GPU the node's readings name. Callers own the node
// GPU telemetry route's gate (`get nodes`); a GPU whose Pod the caller cannot
// read answers access_denied without naming it.
func (client *Client) GPUAdvisoryForNode(ctx context.Context, name string, access GPUAdvisoryNodeAccess) (GPUAdvisoryResponse, error) {
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: name}
	return client.runGPUAdvisory(ctx, target, func(queryCtx context.Context, deps gpuDeps) (GPUAdvisoryResponse, error) {
		return collectNodeGPUAdvisory(queryCtx, deps, target, access, time.Now())
	})
}

func (client *Client) runGPUAdvisory(ctx context.Context, target GPUTarget, collect func(context.Context, gpuDeps) (GPUAdvisoryResponse, error)) (GPUAdvisoryResponse, error) {
	generation, epoch := client.DiscoveryGeneration(), client.BackendEpoch()
	queryCtx, cancel := context.WithTimeout(ctx, gpuQueryTimeout)
	defer cancel()
	resp, err := collect(queryCtx, productionGPUDeps(queryCtx, client))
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
		return GPUAdvisoryStatusResponse(target, GPUTelemetryQueryFailed, sanitizeGPUQueryError("advisory", err)), nil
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
	h.serveGPUAdvisory(w, r, target, func(client *Client) (GPUAdvisoryResponse, error) {
		return client.GPUAdvisoryForWorkload(r.Context(), target.Kind, target.Namespace, target.Name)
	})
}

// handleNodeGPUAdvisory serves GET /api/prometheus/gpu/nodes/{name}/advisory.
// 404 while RADAR_GPU_ADVISORY is off. Otherwise it has the node GPU route's
// gate (`get nodes`) and Pod redaction, and the advisory route's status codes.
func (h Routes) handleNodeGPUAdvisory(w http.ResponseWriter, r *http.Request) {
	if !GPUAdvisoryEnabled() {
		writeError(w, http.StatusNotFound, "The GPU efficiency advisory is not enabled on this Radar.")
		return
	}
	target := GPUTarget{Scope: GPUTargetScopeNode, Kind: "Node", Name: chi.URLParam(r, "name")}
	if !canRead(r, "", "nodes", "", "get") {
		writeJSON(w, http.StatusForbidden, GPUAdvisoryStatusResponse(target, GPUTelemetryAccessDenied, "GPU telemetry for a Node requires permission to get Nodes."))
		return
	}
	access := GPUAdvisoryNodeAccess{
		CanReadPod: func(namespace string) bool { return canRead(r, "", "pods", namespace, "get") },
		CanGet:     func(group, resource, namespace string) bool { return canRead(r, group, resource, namespace, "get") },
	}
	h.serveGPUAdvisory(w, r, target, func(client *Client) (GPUAdvisoryResponse, error) {
		return client.GPUAdvisoryForNode(r.Context(), target.Name, access)
	})
}

func (h Routes) serveGPUAdvisory(w http.ResponseWriter, r *http.Request, target GPUTarget, read func(*Client) (GPUAdvisoryResponse, error)) {
	client, connectionErr := h.Capture(r.Context())
	if connectionErr != nil {
		if errors.Is(connectionErr, ErrPrometheusUnavailable) {
			writeJSON(w, http.StatusOK, GPUAdvisoryStatusResponse(target, GPUTelemetryPrometheusUnavailable, connectionErr.Error()))
			return
		}
		writeError(w, http.StatusServiceUnavailable, connectionErr.Error())
		return
	}
	resp, err := read(client)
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
	writeJSON(w, gpuAdvisoryHTTPStatus(resp), resp)
}

func gpuAdvisoryHTTPStatus(resp GPUAdvisoryResponse) int {
	switch {
	case resp.httpStatus != 0:
		return resp.httpStatus
	case resp.Status == GPUTelemetryAccessDenied:
		return http.StatusForbidden
	}
	return http.StatusOK
}

// GPUAdvisoryStatusResponse is the advisory envelope for a read that has no
// devices to judge, in the same shape REST and MCP both return.
func GPUAdvisoryStatusResponse(target GPUTarget, status GPUTelemetryState, reason string) GPUAdvisoryResponse {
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
	resp, tel, err := readGPUAdvisoryWindow(ctx, deps, target, gpuTelemetryOptions{podScope: podScope}, now)
	if err != nil || resp.Status != GPUTelemetryAvailable {
		return resp, err
	}
	uids := map[string]string{}
	for _, id := range podScope.Identities {
		uids[id.Name] = id.UID
	}
	for _, dev := range tel.Devices {
		resp.Devices = append(resp.Devices, evaluateGPUDevice(dev, deps.cache, uids, now))
	}
	if gpuAdvisoryEveryGPUObserved(resp.Devices, podScope, deps.cache) {
		resp.ReviewedActions = gpuAdvisoryScalePointer(target, resp.Devices)
	}
	return resp, nil
}

// gpuAdvisoryEveryGPUObserved reports whether the devices account for every
// accelerator the workload's current Pods request (whole GPUs, MIG slices and
// any other kind): no Pod cut by the scope cap, and as many devices for each
// Pod as it requests.
func gpuAdvisoryEveryGPUObserved(devices []GPUAdvisoryDevice, podScope *PodScope, cache *k8s.ResourceCache) bool {
	if podScope.Partial() || len(podScope.CurrentPods) == 0 {
		return false
	}
	seen := map[string]int64{}
	for _, d := range devices {
		if d.Pod != nil {
			seen[d.Pod.Name]++
		}
	}
	for _, name := range podScope.CurrentPods {
		pod := cachedPod(cache, podScope.Namespace, name)
		if pod == nil {
			return false
		}
		var requested int64
		for _, n := range accelerators.EffectivePodAcceleratorRequests(pod) {
			requested += n
		}
		if seen[name] < max(1, requested) {
			return false
		}
	}
	return true
}

// gpuAdvisoryScalePointer points at the workload's reviewed scale action when
// every GPU it holds fired. A workload with one busy or unjudged GPU gets
// none: scaling it down would take that GPU too.
func gpuAdvisoryScalePointer(target GPUTarget, devices []GPUAdvisoryDevice) []GPUAdvisoryReviewedAction {
	var action resourceactions.ActionID
	switch target.Kind {
	case "Deployment":
		action = resourceactions.ActionDeploymentScale
	case "StatefulSet":
		action = resourceactions.ActionStatefulSetScale
	default:
		return nil
	}
	if len(devices) == 0 {
		return nil
	}
	evidence := []string{"gpu_advisory:compute_quiet"}
	for _, d := range devices {
		if !d.Fire {
			return nil
		}
		id := d.UUID
		if id == "" {
			id = d.GPU
		}
		evidence = append(evidence, "gpu_device:"+d.Node+"/"+id)
	}
	return []GPUAdvisoryReviewedAction{{
		ActionID: action,
		Target:   resourceactions.TargetRef{Namespace: target.Namespace, Name: target.Name},
		Evidence: evidence,
	}}
}

// collectNodeGPUAdvisory reads every GPU on the node over the advisory window
// with the node GPU route's Pod redaction, and evaluates each one.
func collectNodeGPUAdvisory(ctx context.Context, deps gpuDeps, target GPUTarget, access GPUAdvisoryNodeAccess, now time.Time) (GPUAdvisoryResponse, error) {
	canReadPod := func(namespace string) bool {
		if deps.cache != nil && !deps.cache.KindCoversNamespace("pods", namespace) {
			return false
		}
		return access.CanReadPod(namespace)
	}
	resp, tel, err := readGPUAdvisoryWindow(ctx, deps, target, gpuTelemetryOptions{canReadNode: true, canReadPod: canReadPod}, now)
	if err != nil || resp.Status != GPUTelemetryAvailable {
		return resp, err
	}
	for _, dev := range tel.Devices {
		if dev.Pod == nil && dev.PodAccessWithheld {
			resp.Devices = append(resp.Devices, GPUAdvisoryDevice{
				Node: dev.Node, GPU: dev.GPU, UUID: dev.UUID, ModelName: dev.ModelName, MIGProfile: dev.MIGProfile,
				MIGInstanceID: dev.MIGInstanceID, MIGComputeInstanceID: dev.MIGComputeInstanceID,
				Sharing: dev.Sharing, ComputeMetricFamily: dev.ComputeMetricFamily, Reason: gpuadvisory.ReasonAccessDenied,
			})
			continue
		}
		if dev.Pod != nil {
			dev.attributed = currentPodSamples(dev.attributed, *dev.Pod, cachedPod(deps.cache, dev.Pod.Namespace, dev.Pod.Name))
		}
		d := evaluateGPUDevice(dev, deps.cache, nil, now)
		if d.Fire && d.Pod != nil {
			d.Workload = gpuPodWorkload(deps.cache, d.Pod, access.CanGet)
		}
		resp.Devices = append(resp.Devices, d)
	}
	return resp, nil
}

// currentPodSamples keeps the samples of the GPU's current Pod, dropping other
// Pods and earlier incarnations the way the workload read does, so a GPU gets
// the same decision on the Node page as on its workload's Metrics tab.
func currentPodSamples(samples []gpuAttributedSample, ref GPUPodRef, live *corev1.Pod) []gpuAttributedSample {
	uid := ref.UID
	var created int64
	if live != nil {
		uid, created = string(live.UID), live.CreationTimestamp.Unix()
	}
	var kept []gpuAttributedSample
	for _, s := range samples {
		a := s.attr
		if a.namespace != ref.Namespace || a.pod != ref.Name ||
			(a.podUID != "" && uid != "" && a.podUID != uid) ||
			(a.podUID == "" && live != nil && s.timestamp < created) {
			continue
		}
		kept = append(kept, s)
	}
	return kept
}

// readGPUAdvisoryWindow reads the advisory window with per-sample attribution
// and copies the telemetry state; devices are returned only when available.
func readGPUAdvisoryWindow(ctx context.Context, deps gpuDeps, target GPUTarget, opts gpuTelemetryOptions, now time.Time) (GPUAdvisoryResponse, GPUTelemetryResponse, error) {
	step := gpuadvisory.ExpectedSampleInterval
	end := now.Truncate(step)
	opts.rangeName, opts.useRange, opts.perSample = "24h", true, true
	opts.start, opts.end, opts.step, opts.now = end.Add(-gpuadvisory.Window), end, step, now
	tel, err := collectGPUTelemetry(ctx, deps, target, opts)
	resp := newGPUAdvisoryResponse(target, now)
	if err != nil {
		return resp, tel, err
	}
	resp.Status = tel.Status
	resp.Reason = tel.Reason
	resp.ClusterScope = tel.ClusterScope
	resp.Pods = tel.Pods
	resp.PodsTotal = tel.PodsTotal
	return resp, tel, nil
}

// gpuPodWorkload names the controller a Pod belongs to: its own controller
// reference, followed one hop from a ReplicaSet to its Deployment or from a
// Job to its CronJob when the caller can get that ReplicaSet or Job.
func gpuPodWorkload(cache *k8s.ResourceCache, ref *GPUPodRef, canGet func(group, resource, namespace string) bool) *GPUAdvisoryWorkloadRef {
	pod := cachedPod(cache, ref.Namespace, ref.Name)
	if pod == nil {
		return nil
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return nil
	}
	group := resourceid.GroupFromAPIVersion(owner.APIVersion)
	var next *metav1.OwnerReference
	switch {
	case group == "apps" && owner.Kind == "ReplicaSet" && cache.ReplicaSets() != nil && canGet("apps", "replicasets", pod.Namespace):
		if rs, err := cache.ReplicaSets().ReplicaSets(pod.Namespace).Get(owner.Name); err == nil {
			next = metav1.GetControllerOf(rs)
		}
	case group == "batch" && owner.Kind == "Job" && cache.Jobs() != nil && canGet("batch", "jobs", pod.Namespace):
		if job, err := cache.Jobs().Jobs(pod.Namespace).Get(owner.Name); err == nil {
			next = metav1.GetControllerOf(job)
		}
	}
	if next != nil {
		owner, group = next, resourceid.GroupFromAPIVersion(next.APIVersion)
	}
	return &GPUAdvisoryWorkloadRef{Kind: owner.Kind, Group: group, Name: owner.Name}
}

func evaluateGPUDevice(dev GPUDeviceTelemetry, cache *k8s.ResourceCache, uids map[string]string, now time.Time) GPUAdvisoryDevice {
	in := gpuadvisory.Input{Now: now, Telemetry: gpuadvisory.TelemetryAvailable}
	if dev.Pod != nil {
		in.LivePodUID = uids[dev.Pod.Name]
		if pod := cachedPod(cache, dev.Pod.Namespace, dev.Pod.Name); pod != nil {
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
		Node:                 dev.Node,
		GPU:                  dev.GPU,
		UUID:                 dev.UUID,
		ModelName:            dev.ModelName,
		MIGProfile:           dev.MIGProfile,
		MIGInstanceID:        dev.MIGInstanceID,
		MIGComputeInstanceID: dev.MIGComputeInstanceID,
		Sharing:              dev.Sharing,
		Pod:                  dev.Pod,
		ComputeMetricFamily:  dev.ComputeMetricFamily,
		Fire:                 d.Fire,
		Reason:               d.Reason,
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
