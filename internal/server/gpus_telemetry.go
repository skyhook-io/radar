package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/gpus"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"k8s.io/apimachinery/pkg/types"
)

// GPUWorkloadTelemetry is the live GPU reading of one /gpus/workloads row,
// joined by ID. Every row with a scheduled Pod has an entry while the fleet
// read is available; an entry with neither a reading nor shared Pods means
// DCGM attributes no GPU reading to its Pods.
type GPUWorkloadTelemetry struct {
	ID string `json:"id"`
	// UID is the root's, as on the row, so a UI can refuse to join a reading
	// to a same-name replacement.
	UID types.UID `json:"uid,omitempty"`
	// Reading covers only readings attributed to the workload's own Pods on
	// GPUs they do not share.
	Reading *prometheuspkg.GPUWorkloadReading `json:"reading,omitempty"`
	// SharedPods counts the workload's Pods on a shared GPU without a reading
	// of their own: a shared GPU's reading is every tenant's activity.
	SharedPods int `json:"sharedPods,omitempty"`
	// SharedDevices summarizes those shared GPUs' device readings, for callers
	// who can list Nodes, as the Devices tab shows them.
	SharedDevices *prometheuspkg.GPUReadingSummary `json:"sharedDevices,omitempty"`
	// ScheduledPods counts the workload's scheduled GPU Pods; those neither in
	// ReadingPods nor SharedPods have no reading at all.
	ScheduledPods int `json:"scheduledPods"`
	ReadingPods   int `json:"readingPods"`
	// ExpectedDevices is the whole NVIDIA GPUs the reading Pods request, so a
	// Pod reporting one of its four GPUs reads as partial; absent when unknown.
	ExpectedDevices int `json:"expectedDevices,omitempty"`
}

// GPUFleetTelemetryResponse is GET /api/gpus/telemetry.
type GPUFleetTelemetryResponse struct {
	// Status is the fleet read's telemetry state; nodes and workloads are
	// empty unless it is "available", and missing data never reads as 0%.
	Status      prometheuspkg.GPUTelemetryState `json:"status"`
	Reason      string                          `json:"reason,omitempty"`
	EvaluatedAt int64                           `json:"evaluatedAt"`
	// NodesWithheld is true when the caller cannot list Nodes: nodes is empty
	// and shared GPUs carry no device reading.
	NodesWithheld      bool                                  `json:"nodesWithheld,omitempty"`
	Nodes              []prometheuspkg.GPUFleetNodeTelemetry `json:"nodes"`
	Workloads          []GPUWorkloadTelemetry                `json:"workloads"`
	SelectedNamespaces []string                              `json:"selectedNamespaces"`
}

// gpuFleetTelemetryRead is the memoized fleet read; tests replace it.
var gpuFleetTelemetryRead = func(ctx context.Context) (prometheuspkg.GPUTelemetryResponse, error) {
	client, err := connectionruntime.Capture(ctx).MetricsClient()
	if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
		return prometheuspkg.GPUTelemetryResponse{Status: prometheuspkg.GPUTelemetryPrometheusUnavailable, Reason: err.Error()}, nil
	}
	if err != nil {
		return prometheuspkg.GPUTelemetryResponse{}, err
	}
	return client.GPUFleetTelemetry(ctx)
}

// handleGPUsTelemetry serves GET /api/gpus/telemetry?namespaces=: live
// Compute and GPU memory for the Devices and Workloads tabs, from one instant
// cluster read under Radar's identity (memoized per connection) projected
// for the caller. Nodes appear only for callers who can list Nodes; a caller
// who can list neither Nodes nor Pods in any namespace gets access_denied
// without the read. Workloads
// come from the caller's /gpus Pods within the Namespace Picker, grouped by
// the same roots as /api/gpus/workloads; a Pod on a shared GPU gets no
// number of its own.
func (s *Server) handleGPUsTelemetry(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	snap, ok := captureGPUClusterSnapshot(r)
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	selected, refused := clampViewNamespaces(parseNamespaces(r.URL.Query()), snap.forcedNamespace)
	if refused {
		s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
		return
	}
	nodesOnly := r.URL.Query().Get("view") == "nodes"
	snap.nodes, snap.nodesState, _ = s.readGPUNodes(r, snap.cache)
	if reason, denied := s.gpuTelemetryDenied(r, snap, nodesOnly); denied {
		s.writeJSON(w, GPUFleetTelemetryResponse{
			Status:             prometheuspkg.GPUTelemetryAccessDenied,
			Reason:             reason,
			NodesWithheld:      true,
			Nodes:              []prometheuspkg.GPUFleetNodeTelemetry{},
			Workloads:          []GPUWorkloadTelemetry{},
			SelectedNamespaces: nonNilStrings(selected),
		})
		return
	}
	var roots map[string]GPUWorkloadRef
	if !nodesOnly {
		snap.pods, snap.podsState, _ = s.readGPUPods(r, snap.cache, snap.clusterScope)
		budget := newSyncBudget(r.Context())
		budget.bound, budget.discovery, budget.dynamicCache, budget.readOnly = true, snap.discovery, snap.dynamicCache, true
		snap.resourceClaims, snap.resourceClaimsState, _ = s.readOptionalGPUKind(r, snap.cache, snap.discovery, gpusDRAResourceClaim, snap.clusterScope, budget)
		snap.gpuClaimDrivers = gpus.GPUClaimDrivers(snap.resourceClaims)
		roots, ok = s.resolveGPUPodRoots(r, snap)
		if !ok {
			s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
			return
		}
	}

	fleet, err := gpuFleetTelemetryRead(r.Context())
	if err != nil {
		switch {
		case r.Context().Err() != nil:
		case errors.Is(err, prometheuspkg.ErrGPUConnectionChanged):
			s.writeError(w, http.StatusConflict, err.Error())
		default:
			s.writeError(w, http.StatusServiceUnavailable, err.Error())
		}
		return
	}

	resp := projectGPUFleetTelemetry(snap, roots, selected, nodesOnly, fleet)
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, resp)
}

// gpuTelemetryDenied says whether the caller gets no GPU readings at all, so
// the fleet read must not run for them. A caller denied Node list gets nothing
// from the Node view; for workloads, not even whether GPU metrics exist is told
// to a caller who could see none of them.
func (s *Server) gpuTelemetryDenied(r *http.Request, snap *gpuClusterSnapshot, nodesOnly bool) (string, bool) {
	if snap.nodesState != gpus.SourceDenied {
		return "", false
	}
	if nodesOnly {
		return "Node GPU readings need permission to list Nodes.", true
	}
	if _, _, _, anyPods := s.listScopeWithCandidates(r, snap.clusterScope, "", "pods", gpuKnownNamespaces(snap.cache)); !anyPods {
		return "Live GPU readings need permission to list Nodes or Pods.", true
	}
	return "", false
}

// projectGPUFleetTelemetry reduces the shared fleet read to what the caller's
// snapshot may see.
func projectGPUFleetTelemetry(snap *gpuClusterSnapshot, roots map[string]GPUWorkloadRef, selected []string, nodesOnly bool, fleet prometheuspkg.GPUTelemetryResponse) GPUFleetTelemetryResponse {
	nodesWithheld := snap.nodesState == gpus.SourceDenied
	if fleet.Status == prometheuspkg.GPUTelemetryScopeUnprovable {
		// The resolver's note can name the store's partition labels and values.
		fleet.Reason = "Radar could not prove these GPU metrics belong to this cluster."
	}
	if nodesWithheld && fleet.Status == prometheuspkg.GPUTelemetryAvailable {
		// Fleet-level availability notes (e.g., withheld shared-vGPU samples)
		// describe Nodes the caller cannot list.
		fleet.Reason = ""
	}
	resp := GPUFleetTelemetryResponse{
		Status:             fleet.Status,
		Reason:             fleet.Reason,
		EvaluatedAt:        fleet.EvaluatedAt,
		NodesWithheld:      nodesWithheld,
		Nodes:              []prometheuspkg.GPUFleetNodeTelemetry{},
		Workloads:          []GPUWorkloadTelemetry{},
		SelectedNamespaces: nonNilStrings(selected),
	}
	if fleet.Status == prometheuspkg.GPUTelemetryAvailable {
		if !nodesWithheld {
			resp.Nodes = prometheuspkg.GPUFleetNodes(fleet, snap.nodes)
		}
		if !nodesOnly {
			resp.Workloads = projectGPUWorkloadTelemetry(snap, roots, selected, prometheuspkg.NewGPUFleetPodView(fleet), !nodesWithheld)
		}
	}
	return resp
}

func projectGPUWorkloadTelemetry(snap *gpuClusterSnapshot, roots map[string]GPUWorkloadRef, selected []string, view prometheuspkg.GPUFleetPodView, deviceReadings bool) []GPUWorkloadTelemetry {
	type agg struct {
		attributed  []prometheuspkg.GPUDeviceTelemetry
		shared      []prometheuspkg.GPUDeviceTelemetry
		sharedPods  int
		scheduled   int
		readingPods int
		expected    int64
		uid         types.UID
	}
	byRoot := map[string]*agg{}
	for _, pod := range snap.pods {
		if pod == nil || pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if accelerators.IsKAIReservationPod(pod) {
			continue
		}
		if len(selected) > 0 && !slices.Contains(selected, pod.Namespace) {
			continue
		}
		if len(accelerators.EffectivePodAcceleratorRequests(pod)) == 0 && len(gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers)) == 0 && !accelerators.HasFractionalGPURequest(pod) {
			continue
		}
		// Same root and ID as aggregateGPUWorkloads, so rows join by ID.
		root, ok := roots[pod.Namespace+"/"+pod.Name]
		if !ok {
			root = GPUWorkloadRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, uid: pod.UID}
		}
		id := gpus.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
		a := byRoot[id]
		if a == nil {
			a = &agg{uid: root.uid}
			byRoot[id] = a
		}
		attributed, shared := view.For(pod.Namespace, pod.Name, pod.UID, pod.CreationTimestamp.Time)
		a.scheduled++
		a.attributed = append(a.attributed, attributed...)
		if len(attributed) > 0 {
			a.readingPods++
			// Single-mode MIG Pods request slices under the same key.
			if r := prometheuspkg.SummarizeGPUWorkloadReadings(attributed); r.Unit == prometheuspkg.GPUMeasurementUnitPhysicalGPU && r.OtherUnitDevices == 0 {
				a.expected += accelerators.EffectivePodAcceleratorRequests(pod)["nvidia.com/gpu"]
			}
		} else if len(shared) > 0 {
			a.sharedPods++
			a.shared = append(a.shared, shared...)
		}
	}
	out := make([]GPUWorkloadTelemetry, 0, len(byRoot))
	for id, a := range byRoot {
		entry := GPUWorkloadTelemetry{
			ID:            id,
			UID:           a.uid,
			Reading:       prometheuspkg.SummarizeGPUWorkloadReadings(a.attributed),
			SharedPods:    a.sharedPods,
			ScheduledPods: a.scheduled,
			ReadingPods:   a.readingPods,
		}
		if entry.Reading != nil && entry.Reading.Unit == prometheuspkg.GPUMeasurementUnitPhysicalGPU {
			entry.ExpectedDevices = int(a.expected)
		}
		if deviceReadings {
			entry.SharedDevices = prometheuspkg.SummarizeGPUDevices(a.shared)
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
