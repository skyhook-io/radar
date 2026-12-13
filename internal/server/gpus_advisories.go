package server

import (
	"context"
	"errors"
	"log"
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
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
)

// gpuAdvisoriesMaxRows bounds the workload rows of one response; rowsTotal
// says how many there were.
const gpuAdvisoriesMaxRows = 200

// Reasons a requested GPU was not judged beyond pkg/gpuadvisory's own and the
// telemetry states of the node read.
const (
	gpuAdvisoryNotEvaluated  = "not_evaluated"
	gpuAdvisoryNoReading     = "no_reading"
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
	// IdleGPUs prices every compute-quiet GPU counted here, rows past the
	// cap included. Set only on a priced read (the cost route and MCP), never
	// on GET /api/gpus/advisories.
	IdleGPUs *IdleGPUs `json:"idleGpus,omitempty"`
}

// IdleGPUs is the idleGpus block of GET /api/opencost/gpu-idle-prices and of
// MCP get_cost view=summary with include_idle_gpu, both from the advisory's
// projection: the caller's
// compute-quiet GPUs, each priced at OpenCost's per-GPU rate for its node.
// The subtotal covers pricedGpus of quietGpus only.
type IdleGPUs struct {
	pkgopencost.IdleGPUSummary
	Coverage IdleGPUsCoverage `json:"coverage"`
	// ClusterScope says how the prices were kept to this cluster in a shared
	// metrics store, or why they were withheld.
	ClusterScope *pkgopencost.ClusterScope `json:"clusterScope,omitempty"`
}

// IdleGPUsCoverage is what quietGpus covers: the advisory's status and the
// caller's coverage, and whether the count is a lower bound.
type IdleGPUsCoverage struct {
	Status     string `json:"status"`
	LowerBound bool   `json:"lowerBound"`
	GPUAdvisoryCoverage
}

// GPUAdvisoryFleetHealth is how the shared fleet read is keeping up. The Node
// counts cover only the Nodes behind the caller's proven exclusive GPUs, so
// a caller who cannot list Nodes gets none: a Node read only for another
// namespace's GPU would otherwise show. The refresh and pass
// figures are the whole read's, which hidden namespaces' Nodes move, so only
// a caller who reads Pods in every namespace gets them.
type GPUAdvisoryFleetHealth struct {
	// LastRefreshAt (Unix seconds) and LastRefreshSeconds describe the last
	// full refresh, every due Node read once; absent until one completes.
	// A decision can be as old as a refresh interval plus a full refresh.
	LastRefreshAt      *int64 `json:"lastRefreshAt,omitempty"`
	LastRefreshSeconds *int64 `json:"lastRefreshSeconds,omitempty"`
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
// advisory judged (active or compute-quiet), and the oldest node read behind
// the caller's GPUs, in Unix seconds.
type GPUAdvisoryCoverage struct {
	Judged            int64  `json:"judged"`
	Total             *int64 `json:"total"`
	OldestEvaluatedAt *int64 `json:"oldestEvaluatedAt,omitempty"`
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
	// Set on a firing GPU of a priced read only: its hourly price, or why it
	// has none.
	*pkgopencost.IdleGPURate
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
	resp, status, msg := s.gpuAdvisories(r, parseNamespaces(r.URL.Query()), mode, false)
	if status != http.StatusOK {
		s.writeError(w, status, msg)
		return
	}
	s.writeJSON(w, resp)
}

// GPUIdlePricesResponse is GET /api/opencost/gpu-idle-prices: the OpenCost
// prices of the caller's compute-quiet GPUs, from the same projection as GET
// /api/gpus/advisories (rows past its cap counted in idleGpus only). Rows
// list firing GPUs only, keyed like the advisory's rows.
type GPUIdlePricesResponse struct {
	IdleGPUs IdleGPUs          `json:"idleGpus"`
	Rows     []GPUIdlePriceRow `json:"rows"`
}

type GPUIdlePriceRow struct {
	WorkloadID string         `json:"workloadId"`
	GPUs       []GPUIdlePrice `json:"gpus"`
}

// GPUIdlePrice is one firing GPU's rate, named by the advisory device's node,
// gpu and uuid.
type GPUIdlePrice struct {
	Node string `json:"node"`
	GPU  string `json:"gpu,omitempty"`
	UUID string `json:"uuid,omitempty"`
	pkgopencost.IdleGPURate
}

// handleOpenCostGPUIdlePrices serves GET /api/opencost/gpu-idle-prices
// ?namespaces=. It lives with the cost routes so a host that hides cost hides
// these prices too. It answers only what the advisory answers the same
// caller (same Pod and Node gates), plus prices, which need Node list access.
func (s *Server) handleOpenCostGPUIdlePrices(w http.ResponseWriter, r *http.Request) {
	mode := prometheuspkg.GPUAdvisoryModeFromEnv()
	if mode == prometheuspkg.GPUAdvisoryOff {
		s.writeError(w, http.StatusNotFound, "The GPU efficiency advisory is not enabled on this Radar.")
		return
	}
	if !s.requireConnected(w) {
		return
	}
	resp, status, msg := s.gpuAdvisories(r, parseNamespaces(r.URL.Query()), mode, true)
	if status != http.StatusOK {
		s.writeError(w, status, msg)
		return
	}
	out := GPUIdlePricesResponse{IdleGPUs: *resp.IdleGPUs, Rows: []GPUIdlePriceRow{}}
	for _, row := range resp.Rows {
		var priced []GPUIdlePrice
		for _, g := range row.GPUs {
			if g.IdleGPURate != nil {
				priced = append(priced, GPUIdlePrice{Node: g.Node, GPU: g.GPU, UUID: g.UUID, IdleGPURate: *g.IdleGPURate})
			}
		}
		if len(priced) > 0 {
			out.Rows = append(out.Rows, GPUIdlePriceRow{WorkloadID: row.WorkloadID, GPUs: priced})
		}
	}
	s.writeJSON(w, out)
}

// gpuAdvisories builds the caller's answer for the requested namespaces, or
// the status and message to refuse with. withPrices adds the OpenCost prices
// of its compute-quiet GPUs; the price route and MCP's get_cost read them
// through here, so every surface carries the same projection.
func (s *Server) gpuAdvisories(r *http.Request, requested []string, mode prometheuspkg.GPUAdvisoryMode, withPrices bool) (GPUAdvisoriesResponse, int, string) {
	snap, coherent, ok := s.loadGPUClusterSnapshot(r, gpuSnapshotOptions{resolveRoots: true, skipIssues: true, skipAttention: true})
	if !ok {
		return GPUAdvisoriesResponse{}, http.StatusServiceUnavailable, "Resource cache not available"
	}
	if !coherent {
		return GPUAdvisoriesResponse{}, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry"
	}
	selected, refused := clampViewNamespaces(requested, snap.forcedNamespace)
	if refused {
		return GPUAdvisoriesResponse{}, http.StatusForbidden, "namespace is outside Radar's namespace scope"
	}
	fleet := gpuFleetRead{status: string(prometheuspkg.GPUFleetAvailable), settings: prometheuspkg.GPUFleetSettingsFromEnv()}
	// A cluster without GPUs never starts the background read.
	if snap.model.Discovered {
		var err error
		if fleet, err = s.readGPUFleet(r.Context()); err != nil {
			return GPUAdvisoriesResponse{}, http.StatusServiceUnavailable, err.Error()
		}
	}
	ctx := r.Context()
	var prices func() pkgopencost.GPUPriceTable
	var currency func() string
	if withPrices {
		prices = func() pkgopencost.GPUPriceTable {
			if s.gpuPrices != nil {
				return s.gpuPrices(ctx)
			}
			set := connectionruntime.Capture(ctx)
			return set.Cost.GPUPrices(ctx, set.Currency.Resolve())
		}
		currency = func() string { return connectionruntime.Capture(ctx).Currency.Resolve() }
	}
	resp := projectGPUAdvisories(snap, fleet, selected, mode == prometheuspkg.GPUAdvisoryValidation, prices, currency)
	resp.Mode = string(mode)
	if !snap.stillCurrent(ctx) {
		return GPUAdvisoriesResponse{}, http.StatusServiceUnavailable, "Cluster context changed while building GPU response; retry"
	}
	return resp, http.StatusOK, ""
}

func (s *Server) readGPUFleet(ctx context.Context) (gpuFleetRead, error) {
	read := s.gpuFleetSnapshot
	if read == nil {
		read = func(ctx context.Context) (prometheuspkg.GPUFleetSnapshot, error) {
			client, err := connectionruntime.Capture(ctx).MetricsClient()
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
// prices is read only when a GPU fired and the caller may list Nodes; nil
// prices leaves the answer unpriced.
func projectGPUAdvisories(snap *gpuClusterSnapshot, fleet gpuFleetRead, selected []string, validation bool, prices func() pkgopencost.GPUPriceTable, currency func() string) GPUAdvisoriesResponse {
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
	if snap.podsState == gpus.SourceFull {
		resp.Fleet.FailedPasses = &fleet.failedPasses
		if !fleet.lastRefreshAt.IsZero() {
			at, took := fleet.lastRefreshAt.Unix(), int64(fleet.lastRefresh.Round(time.Second)/time.Second)
			resp.Fleet.LastRefreshAt, resp.Fleet.LastRefreshSeconds = &at, &took
		}
	}

	classes := map[string]*GPUAdvisoryClassSplit{}
	callerNodes := map[string]bool{}
	notJudged := map[string]int64{}
	rows := map[string]*GPUAdvisoryRow{}
	type quietGPU struct {
		row   *GPUAdvisoryRow
		index int
	}
	var quiet []quietGPU
	var quietInputs []pkgopencost.IdleGPU
	physicalGPUs := exactNodePhysicalGPUs(snap.nodes)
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
		if read && (oldest.IsZero() || node.EvaluatedAt.Before(oldest)) {
			oldest = node.EvaluatedAt
		}
		missing := fleet.status
		switch {
		case fleet.status != string(prometheuspkg.GPUFleetAvailable):
		case !read:
			missing = gpuAdvisoryNotEvaluated
		case node.Status != prometheuspkg.GPUTelemetryAvailable:
			missing = string(node.Status)
		default:
			missing = gpuAdvisoryNoReading
		}
		decisions := podGPUDecisions(node.Devices, pod)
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
		for _, d := range decisions {
			switch gpuDecisionOutcome(d) {
			case "fire":
				resp.ComputeQuietGPUs++
				resp.Coverage.Judged++
			case string(gpuadvisory.ReasonActive):
				resp.Coverage.Judged++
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
				quiet = append(quiet, quietGPU{row: row, index: len(row.GPUs)})
				quietInputs = append(quietInputs, pkgopencost.IdleGPU{
					Node: pod.Spec.NodeName, Fired: true, Sharing: d.Sharing,
					UIDVerified:      d.Pod != nil && d.Pod.UID != "" && d.Pod.UID == string(pod.UID),
					NodePhysicalGPUs: physicalGPUs[pod.Spec.NodeName],
				})
			}
			row.GPUs = append(row.GPUs, GPUAdvisoryRowGPU{GPUAdvisoryDevice: d, EvaluatedAt: node.EvaluatedAt.Unix()})
		}
	}

	if prices != nil {
		var table pkgopencost.GPUPriceTable
		switch {
		case len(quietInputs) == 0:
			table = pkgopencost.GPUPriceTable{Currency: currency()}
		case snap.nodesState == gpus.SourceDenied:
			table = pkgopencost.GPUPriceTable{Currency: currency()}.ForCaller(false)
		default:
			table = prices()
		}
		rates, summary := pkgopencost.PriceIdleGPUs(quietInputs, table)
		for i, q := range quiet {
			q.row.GPUs[q.index].IdleGPURate = &rates[i]
		}
		resp.IdleGPUs = &IdleGPUs{IdleGPUSummary: summary, ClusterScope: table.ClusterScope}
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
	if resp.IdleGPUs != nil {
		resp.IdleGPUs.Coverage = IdleGPUsCoverage{Status: resp.Status, LowerBound: lowerBound, GPUAdvisoryCoverage: resp.Coverage}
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

// exactNodePhysicalGPUs is each Node's physical GPU count where it is exact
// and provable; a Node without one withholds its GPUs' prices.
func exactNodePhysicalGPUs(nodes []*corev1.Node) map[string]int64 {
	out := map[string]int64{}
	for _, n := range nodes {
		if n == nil {
			continue
		}
		if count, exact, provable := accelerators.NodePhysicalGPUCount(n); exact && provable {
			out[n.Name] = count
		}
	}
	return out
}

func gpuDecisionOutcome(d prometheuspkg.GPUAdvisoryDevice) string {
	if d.Fire {
		return "fire"
	}
	return string(d.Reason)
}

type gpuAdvisoriesServerKey struct{}

// IdleGPUsForCaller is MCP get_cost's idleGpus block for the caller in ctx,
// from the same projection GET /api/gpus/advisories serves; namespace narrows
// it like ?namespaces=. nil when the advisory is off, the cluster is not
// connected, the namespace is outside Radar's scope, the read failed, or ctx
// did not come through Radar's HTTP server.
func IdleGPUsForCaller(ctx context.Context, namespace string) *IdleGPUs {
	s, _ := ctx.Value(gpuAdvisoriesServerKey{}).(*Server)
	mode := prometheuspkg.GPUAdvisoryModeFromEnv()
	if s == nil || mode == prometheuspkg.GPUAdvisoryOff || !k8s.IsConnected() {
		return nil
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/api/gpus/advisories", nil)
	if err != nil {
		return nil
	}
	var requested []string
	if namespace = strings.TrimSpace(namespace); namespace != "" {
		requested = []string{namespace}
	}
	resp, status, msg := s.gpuAdvisories(r, requested, mode, true)
	if status != http.StatusOK {
		log.Printf("[gpu-advisory] idle GPU block for get_cost unavailable: %d %s", status, msg)
		return nil
	}
	return resp.IdleGPUs
}
