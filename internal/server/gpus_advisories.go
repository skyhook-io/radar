package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/gpus"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/gpuadvisory"
)

// gpuAdvisoriesMaxRows bounds the workload rows of one response; rowsTotal
// says how many there were.
const gpuAdvisoriesMaxRows = 200

// Reasons a requested GPU was not judged beyond pkg/gpuadvisory's own and the
// telemetry states of the node read.
const (
	gpuAdvisoryNotEvaluated  = "not_evaluated"
	gpuAdvisoryNoReading     = "no_reading"
	gpuAdvisoryTerminating   = "terminating"
	gpuAdvisoryFleetNoPromQL = "prometheus_unavailable"
)

// GPUAdvisoriesResponse is GET /api/gpus/advisories: the efficiency advisory
// over every GPU the caller can see, projected per request from the shared
// fleet read. Nothing in it describes a namespace the caller cannot list
// Pods in: rows, counts, coverage and times all come from the caller's Pods.
type GPUAdvisoriesResponse struct {
	Context     string    `json:"context"`
	GeneratedAt time.Time `json:"generatedAt"`
	// Status is available, pod_cache_scoped (Radar watches Pods in some
	// namespaces only, so no GPU can be proven unshared) or
	// prometheus_unavailable. Every requested GPU is still counted, as not
	// judged, when it is not available.
	Status string `json:"status"`
	// Mode is the RADAR_GPU_ADVISORY level: on or validation. Validation also
	// lists every judged GPU that did not fire in rows.
	Mode                   string  `json:"mode"`
	WindowSeconds          int64   `json:"windowSeconds"`
	ThresholdPercent       float64 `json:"thresholdPercent"`
	RefreshIntervalSeconds int64   `json:"refreshIntervalSeconds"`
	// Fleet is how the shared fleet read is keeping up.
	Fleet GPUAdvisoryFleetHealth `json:"fleet"`
	// ComputeQuietGPUs counts the caller's GPUs whose advisory fired.
	ComputeQuietGPUs int64 `json:"computeQuietGpus"`
	// LowerBound is set when the caller's Pod read is partial for the
	// selected namespaces, so every count is at least its value.
	LowerBound bool                `json:"lowerBound"`
	Coverage   GPUAdvisoryCoverage `json:"coverage"`
	// ClassSplit is available, or needs_node_access when the caller cannot
	// list Nodes: without them no request is a proven exclusive GPU, so
	// classes is empty and coverage.total is null.
	ClassSplit string                  `json:"classSplit"`
	Classes    []GPUAdvisoryClassSplit `json:"classes"`
	// NotJudgedByReason is set only with classSplit needs_node_access: why
	// the caller's own GPU requests were not judged, so setup problems (no
	// DCGM, no pod_uid) still show. Without Nodes a request may be a shared
	// GPU the read never covers, so not_evaluated is left out.
	// Whether a Node was read depends on Pods the caller may not see, so
	// these counts can reveal that another GPU workload shares their Node.
	NotJudgedByReason  map[string]int64 `json:"notJudgedByReason,omitempty"`
	Rows               []GPUAdvisoryRow `json:"rows"`
	RowsTotal          int              `json:"rowsTotal"`
	SelectedNamespaces []string         `json:"selectedNamespaces"`
	ForcedNamespace    string           `json:"forcedNamespace,omitempty"`
}

// GPUAdvisoryFleetHealth is how the shared fleet read is keeping up. The Node
// counts cover only the Nodes behind the caller's proven exclusive GPUs, so
// a caller who cannot list Nodes gets none: a Node read only for another
// namespace's GPU would otherwise show. The refresh and pass figures are the
// whole read's, which hidden namespaces' Nodes move, so only a caller who reads
// Nodes and Pods in every namespace gets them.
type GPUAdvisoryFleetHealth struct {
	// LastRefreshAt (Unix seconds) and LastRefreshDurationSeconds describe the
	// last full refresh, every due Node read once; absent until one completes.
	// A decision can be as old as a refresh interval plus a full refresh.
	LastRefreshAt              *int64 `json:"lastRefreshAt,omitempty"`
	LastRefreshDurationSeconds *int64 `json:"lastRefreshDurationSeconds,omitempty"`
	// FailedPasses counts passes in a row that could not reach Prometheus or
	// kept timing out; retries back off meanwhile.
	FailedPasses *int `json:"failedPasses,omitempty"`
	// NodesWaiting counts the caller's Nodes not read yet or due for a read;
	// NodesFailing those whose latest read failed (a decision they hold is
	// still counted until it expires).
	NodesWaiting *int64 `json:"nodesWaiting,omitempty"`
	NodesFailing *int64 `json:"nodesFailing,omitempty"`
}

// GPUAdvisoryCoverage is how much of the caller's exclusive GPU requests the
// advisory judged (active or compute-quiet), how many of those counted
// judgments are retained from a Node whose latest refresh failed (or while
// Prometheus is unreachable), and the oldest node read behind the caller's
// counted judgments, in Unix seconds.
type GPUAdvisoryCoverage struct {
	Judged            int64  `json:"judged"`
	Total             *int64 `json:"total"`
	OldestEvaluatedAt *int64 `json:"oldestEvaluatedAt,omitempty"`
	RetainedJudged    int64  `json:"retainedJudged,omitempty"`
}

// GPUAdvisoryClassSplit splits one exclusive whole-GPU class's Requested:
// requested = active + computeQuiet + notJudged. Active means only activity
// above the threshold; serving, shared, unattributed or unmeasured GPUs are
// not judged.
type GPUAdvisoryClassSplit struct {
	ClassID           string           `json:"classId"`
	Requested         int64            `json:"requested"`
	Active            int64            `json:"active"`
	ComputeQuiet      int64            `json:"computeQuiet"`
	NotJudged         int64            `json:"notJudged"`
	NotJudgedByReason map[string]int64 `json:"notJudgedByReason"`
	LowerBound        bool             `json:"lowerBound"`
}

// GPUAdvisoryRow is one workload's GPUs, keyed like /api/gpus/workloads rows.
type GPUAdvisoryRow struct {
	WorkloadID       string              `json:"workloadId"`
	Workload         GPUWorkloadRef      `json:"workload"`
	ComputeQuietGPUs int                 `json:"computeQuietGpus"`
	GPUs             []GPUAdvisoryRowGPU `json:"gpus"`
}

// GPUAdvisoryRowGPU is one GPU's decision, as the node advisory reports it,
// with the time its node was read.
type GPUAdvisoryRowGPU struct {
	prometheuspkg.GPUAdvisoryDevice
	EvaluatedAt int64 `json:"evaluatedAt"`
}

// gpuFleetRead is the fleet read a request projects: its status and the
// retained node reads.
type gpuFleetRead struct {
	status   string
	nodes    map[string]prometheuspkg.GPUFleetNode
	settings prometheuspkg.GPUFleetSettings
	// lastRefreshAt, lastRefresh and failedPasses are the snapshot's.
	lastRefreshAt time.Time
	lastRefresh   time.Duration
	failedPasses  int
}

// handleGPUsAdvisories serves GET /api/gpus/advisories?namespaces=. 404 while
// RADAR_GPU_ADVISORY is off. The denominator is the caller's /gpus Pods (list
// scope and coverage, as the Workloads tab reads them); decisions come from
// the connection's one background fleet read, shared by every caller and
// joined to the caller's Pods by UID.
func (s *Server) handleGPUsAdvisories(w http.ResponseWriter, r *http.Request) {
	mode := prometheuspkg.GPUAdvisoryModeFromEnv()
	if mode == prometheuspkg.GPUAdvisoryOff {
		s.writeError(w, http.StatusNotFound, "The GPU efficiency advisory is not enabled on this Radar.")
		return
	}
	if !s.requireConnected(w) {
		return
	}
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{resolveRoots: true, skipIssues: true, skipAttention: true})
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	if !coherent {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	selected, refused := clampViewNamespaces(parseNamespaces(r.URL.Query()), snap.forcedNamespace)
	if refused {
		s.writeError(w, http.StatusForbidden, "namespace is outside Radar's namespace scope")
		return
	}
	fleet := gpuFleetRead{status: string(prometheuspkg.GPUFleetAvailable), settings: prometheuspkg.GPUFleetSettingsFromEnv()}
	// A cluster without GPUs never starts the background read.
	if snap.model.Discovered {
		var err error
		if fleet, err = s.readGPUFleet(r.Context(), snap.conn); err != nil {
			s.writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}
	resp := projectGPUAdvisories(snap, fleet, selected, mode == prometheuspkg.GPUAdvisoryValidation)
	resp.Mode = string(mode)
	if !snap.stillCurrent(r.Context()) {
		s.writeError(w, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry")
		return
	}
	s.writeJSON(w, resp)
}

func (s *Server) readGPUFleet(ctx context.Context, conn *k8s.Connection) (gpuFleetRead, error) {
	read := s.gpuFleetSnapshot
	if read == nil {
		read = func(ctx context.Context) (prometheuspkg.GPUFleetSnapshot, error) {
			var set connectionruntime.Set
			if conn != nil {
				set = connectionruntime.SetFor(conn)
			} else {
				set = connectionruntime.Capture(ctx)
			}
			client, err := set.MetricsClient()
			if err != nil {
				return prometheuspkg.GPUFleetSnapshot{}, errors.Join(prometheuspkg.ErrPrometheusUnavailable, err)
			}
			return client.GPUFleetAdvisories()
		}
	}
	snap, err := read(ctx)
	if errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) {
		return gpuFleetRead{status: gpuAdvisoryFleetNoPromQL, settings: prometheuspkg.GPUFleetSettingsFromEnv()}, nil
	}
	if err != nil {
		return gpuFleetRead{}, err
	}
	return gpuFleetRead{
		status: string(snap.Status), nodes: snap.Nodes, settings: snap.Settings,
		lastRefreshAt: snap.LastRefreshAt, lastRefresh: snap.LastRefreshDuration, failedPasses: snap.FailedPasses,
	}, nil
}

// projectGPUAdvisories builds one caller's answer from their snapshot and the
// shared fleet read. Each bound Pod's exclusive whole-GPU requests are its
// units; a retained decision counts for a Pod only when its Pod UID is the
// live Pod's. Decisions without a UID (the exporter sends none) are joined
// by name for their reason only, and never fire.
func projectGPUAdvisories(snap *gpuClusterSnapshot, fleet gpuFleetRead, selected []string, validation bool) GPUAdvisoriesResponse {
	nodesReadable, observedNodes := observedNodeSet(snap)
	classByID := make(map[string]gpus.AcceleratorClass, len(snap.model.Classes))
	for _, c := range snap.model.Classes {
		classByID[c.ID] = c
	}
	lowerBound := !scopedSourceComplete(snap.podsState, snap.coverage["pods"], selected, false)
	resp := GPUAdvisoriesResponse{
		Context:                snap.clusterContext,
		GeneratedAt:            time.Now().UTC(),
		Status:                 fleet.status,
		WindowSeconds:          int64(gpuadvisory.Window / time.Second),
		ThresholdPercent:       gpuadvisory.ActivityThresholdPercent,
		RefreshIntervalSeconds: int64(fleet.settings.RefreshInterval / time.Second),
		LowerBound:             lowerBound,
		ClassSplit:             "available",
		Classes:                []GPUAdvisoryClassSplit{},
		Rows:                   []GPUAdvisoryRow{},
		SelectedNamespaces:     nonNilStrings(selected),
		ForcedNamespace:        snap.forcedNamespace,
	}
	if !nodesReadable {
		resp.ClassSplit = "needs_node_access"
	}
	if snap.podsState == gpus.SourceFull && nodesReadable {
		resp.Fleet.FailedPasses = &fleet.failedPasses
		if !fleet.lastRefreshAt.IsZero() {
			at, took := fleet.lastRefreshAt.Unix(), int64(fleet.lastRefresh.Round(time.Second)/time.Second)
			resp.Fleet.LastRefreshAt, resp.Fleet.LastRefreshDurationSeconds = &at, &took
		}
	}

	classes := map[string]*GPUAdvisoryClassSplit{}
	callerNodes := map[string]bool{}
	notJudged := map[string]int64{}
	rows := map[string]*GPUAdvisoryRow{}
	var total int64
	var oldest time.Time
	for _, pod := range snap.pods {
		if pod == nil || pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if len(selected) > 0 && !slices.Contains(selected, pod.Namespace) {
			continue
		}
		reqs := accelerators.EffectivePodAcceleratorRequests(pod)
		entries, hasGPU := classifyPodAcceleratorEntries(pod, reqs, gpus.PodGPUClaimKeys(pod, snap.gpuClaimDrivers), snap, classByID, nodesReadable, observedNodes, true)
		var units []podAcceleratorEntry
		for _, e := range entries {
			if e.Classified.ConfirmedExclusive && e.ClassID != "" && e.Quantity > 0 {
				units = append(units, e)
			}
		}
		if !hasGPU || (nodesReadable && len(units) == 0) {
			continue
		}
		if nodesReadable {
			callerNodes[pod.Spec.NodeName] = true
		}
		node, read := fleet.nodes[pod.Spec.NodeName]
		missing := fleet.status
		switch {
		case pod.DeletionTimestamp != nil:
			missing = gpuAdvisoryTerminating
		case fleet.status != string(prometheuspkg.GPUFleetAvailable):
		case !read:
			missing = gpuAdvisoryNotEvaluated
		case node.Status != prometheuspkg.GPUTelemetryAvailable:
			missing = string(node.Status)
		default:
			missing = gpuAdvisoryNoReading
		}
		var decisions []prometheuspkg.GPUAdvisoryDevice
		if pod.DeletionTimestamp == nil {
			decisions = podGPUDecisions(node.Devices, pod)
		}
		if !nodesReadable {
			// Without Nodes no request is a proven exclusive GPU, but a Pod
			// still never counts more GPUs than it requests.
			var requested int64
			for _, e := range entries {
				requested += e.Quantity
			}
			decisions = decisions[:min(int64(len(decisions)), requested)]
			for _, d := range decisions {
				if r := gpuDecisionOutcome(d); r != "fire" && r != string(gpuadvisory.ReasonActive) {
					notJudged[r]++
				}
			}
			if rest := requested - int64(len(decisions)); rest > 0 && missing != gpuAdvisoryNotEvaluated {
				notJudged[missing] += rest
			}
		}
		if nodesReadable {
			var capacity int64
			for _, u := range units {
				capacity += u.Quantity
			}
			total += capacity
			decisions = decisions[:min(int64(len(decisions)), capacity)]
			next := 0
			sort.Slice(units, func(i, j int) bool { return units[i].ClassID < units[j].ClassID })
			for _, u := range units {
				c := classes[u.ClassID]
				if c == nil {
					c = &GPUAdvisoryClassSplit{ClassID: u.ClassID, NotJudgedByReason: map[string]int64{}, LowerBound: lowerBound}
					classes[u.ClassID] = c
				}
				c.Requested += u.Quantity
				take := min(int64(len(decisions)-next), u.Quantity)
				for _, d := range decisions[next : next+int(take)] {
					switch reason := gpuDecisionOutcome(d); reason {
					case "fire":
						c.ComputeQuiet++
					case string(gpuadvisory.ReasonActive):
						c.Active++
					default:
						c.NotJudged++
						c.NotJudgedByReason[reason]++
					}
				}
				next += int(take)
				if rest := u.Quantity - take; rest > 0 {
					c.NotJudged += rest
					c.NotJudgedByReason[missing] += rest
				}
			}
		}
		retainedNode := node.LastError != "" || fleet.status == string(prometheuspkg.GPUFleetPrometheusUnavailable)
		for _, d := range decisions {
			switch gpuDecisionOutcome(d) {
			case "fire":
				resp.ComputeQuietGPUs++
				resp.Coverage.Judged++
				if retainedNode {
					resp.Coverage.RetainedJudged++
				}
				if read && (oldest.IsZero() || node.EvaluatedAt.Before(oldest)) {
					oldest = node.EvaluatedAt
				}
			case string(gpuadvisory.ReasonActive):
				resp.Coverage.Judged++
				if retainedNode {
					resp.Coverage.RetainedJudged++
				}
				if read && (oldest.IsZero() || node.EvaluatedAt.Before(oldest)) {
					oldest = node.EvaluatedAt
				}
			}
			if !d.Fire && !validation {
				continue
			}
			root, ok := snap.resolvedRoots[pod.Namespace+"/"+pod.Name]
			if !ok {
				root = GPUWorkloadRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, uid: pod.UID}
			}
			id := gpus.SubjectKey(root.Group, root.Kind, root.Namespace, root.Name)
			row := rows[id]
			if row == nil {
				row = &GPUAdvisoryRow{WorkloadID: id, Workload: root}
				rows[id] = row
			}
			if d.Fire {
				row.ComputeQuietGPUs++
			}
			row.GPUs = append(row.GPUs, GPUAdvisoryRowGPU{GPUAdvisoryDevice: d, EvaluatedAt: node.EvaluatedAt.Unix()})
		}
	}

	if !nodesReadable {
		resp.NotJudgedByReason = notJudged
	}
	if nodesReadable {
		resp.Coverage.Total = &total
		for _, c := range snap.model.Classes {
			if split := classes[c.ID]; split != nil {
				resp.Classes = append(resp.Classes, *split)
			}
		}
	}
	if !oldest.IsZero() {
		at := oldest.Unix()
		resp.Coverage.OldestEvaluatedAt = &at
	}
	if nodesReadable {
		var waiting, failing int64
		// A Pod cache that does not cover every namespace never runs the
		// read, so nothing is waiting for it.
		if fleet.status != string(prometheuspkg.GPUFleetPodCacheScoped) {
			for name := range callerNodes {
				node, read := fleet.nodes[name]
				if !read || resp.GeneratedAt.Sub(node.LastAttemptAt) >= fleet.settings.RefreshInterval {
					waiting++
				}
				if read && node.LastError != "" {
					failing++
				}
			}
		}
		resp.Fleet.NodesWaiting, resp.Fleet.NodesFailing = &waiting, &failing
	}
	for _, row := range rows {
		resp.Rows = append(resp.Rows, *row)
	}
	sort.Slice(resp.Rows, func(i, j int) bool {
		if resp.Rows[i].ComputeQuietGPUs != resp.Rows[j].ComputeQuietGPUs {
			return resp.Rows[i].ComputeQuietGPUs > resp.Rows[j].ComputeQuietGPUs
		}
		return resp.Rows[i].WorkloadID < resp.Rows[j].WorkloadID
	})
	resp.RowsTotal = len(resp.Rows)
	resp.Rows = resp.Rows[:min(len(resp.Rows), gpuAdvisoriesMaxRows)]
	return resp
}

// podGPUDecisions are the node read's decisions for this Pod: by UID, or by
// name for a decision whose readings carry no Pod UID. A decision for another
// incarnation of the Pod is dropped. Not-judged decisions come first, then
// active, then compute-quiet, so a Pod with more decisions than requested
// GPUs is never counted quieter than its evidence.
func podGPUDecisions(devices []prometheuspkg.GPUAdvisoryDevice, pod *corev1.Pod) []prometheuspkg.GPUAdvisoryDevice {
	var out []prometheuspkg.GPUAdvisoryDevice
	for _, d := range devices {
		// MIG slices are not in the whole-GPU denominator, so their
		// decisions must not take a whole GPU's place.
		mig := d.MIGProfile != "" || d.MIGInstanceID != "" || d.MIGComputeInstanceID != ""
		if mig || d.Pod == nil || d.Pod.Namespace != pod.Namespace || d.Pod.Name != pod.Name {
			continue
		}
		if d.Pod.UID != string(pod.UID) && (d.Pod.UID != "" || d.Fire) {
			continue
		}
		out = append(out, d)
	}
	rank := func(d prometheuspkg.GPUAdvisoryDevice) int {
		switch gpuDecisionOutcome(d) {
		case "fire":
			return 2
		case string(gpuadvisory.ReasonActive):
			return 1
		}
		return 0
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		return strings.Compare(out[i].UUID, out[j].UUID) < 0
	})
	return out
}

func gpuDecisionOutcome(d prometheuspkg.GPUAdvisoryDevice) string {
	if d.Fire {
		return "fire"
	}
	return string(d.Reason)
}
