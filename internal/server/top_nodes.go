package server

import (
	"log"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// maxSummedPods is the most Pods one coverage=1 answer adds up. The Nodes list
// polls it, and every poll adds them up again.
var maxSummedPods = k8s.MaxSummedNodePods

// topNode is one Node's usage plus what the Pods the caller can read request
// there. PodCount and the requests are absent when certainty is unknown.
type topNode struct {
	k8s.TopNodeMetrics
	PodCount      *int   `json:"podCount,omitempty"`
	CPURequest    *int64 `json:"cpuRequest,omitempty"`    // nanocores
	MemoryRequest *int64 `json:"memoryRequest,omitempty"` // bytes
	// Limits and the Pods without one, present exactly when the requests are;
	// see NodeAllocatedResponse.Limits.
	CPULimit            *int64 `json:"cpuLimit,omitempty"`    // nanocores
	MemoryLimit         *int64 `json:"memoryLimit,omitempty"` // bytes
	CPUUnlimitedPods    *int   `json:"cpuUnlimitedPods,omitempty"`
	MemoryUnlimitedPods *int   `json:"memoryUnlimitedPods,omitempty"`
}

// TopNodesResponse is the coverage=1 answer. Certainty and PodCoverage qualify
// every row's podCount, cpuRequest and memoryRequest, as on
// NodeAllocatedResponse; usage and allocatable don't depend on them.
type TopNodesResponse struct {
	Nodes       []topNode             `json:"nodes"`
	Certainty   capacityapi.Certainty `json:"certainty"`
	PodCoverage resourceapi.Coverage  `json:"podCoverage"`
}

// handleTopNodes returns usage for every Node, for the Nodes and Pods tables.
//
// It is gated on `list nodes`. Pod counts and requests are summed only from
// Pods the caller can read (planNodePodRead) and ignore the namespace picker.
// With coverage=1 the answer is a TopNodesResponse; over maxSummedPods it keeps
// usage and gives list_too_large instead of the sums. Without coverage=1 it is
// a bare array, which has nowhere to say that a sum is partial, so it carries
// the visible Pod count but no requests.
func (s *Server) handleTopNodes(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	withCoverage := r.URL.Query().Get("coverage") == "1"
	if !s.canRead(r, "", "nodes", "", "list") {
		if withCoverage {
			s.writeError(w, http.StatusForbidden, "insufficient permissions to list nodes")
			return
		}
		s.writeJSON(w, []topNode{})
		return
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := readCache(conn)
	if cache == nil {
		s.writeCollectionFailure(w, k8score.Nodes, errReadHandlesChanged)
		return
	}

	var nodes []*corev1.Node
	if cache.Nodes() != nil {
		var err error
		if nodes, err = cache.Nodes().List(labels.Everything()); err != nil {
			log.Printf("[metrics] Failed to list nodes: %v", err)
			s.writeError(w, http.StatusInternalServerError, "Failed to list nodes")
			return
		}
	}

	usage := map[string]k8s.TopNodeMetrics{}
	if store := conn.MetricsHistory(); store != nil {
		for _, m := range store.GetAllNodeMetricsLatest() {
			usage[m.Name] = m
		}
	}

	read := s.planNodePodRead(r, cache)
	var scheduled map[string]*capacity.NodeScheduled
	if withCoverage {
		scheduled, read = k8s.SumNodePods(cache, read, maxSummedPods)
	} else if read.Certainty != capacityapi.CertaintyUnknown {
		if pods, ok := k8s.ReadablePods(cache, read.Namespaces); !ok {
			read = read.Unread(readreason.KindSyncPending)
		} else {
			scheduled = capacity.CountScheduledByNode(pods)
		}
	}
	if readCache(conn) != cache {
		s.writeCollectionFailure(w, k8score.Nodes, errReadHandlesChanged)
		return
	}

	rows := make([]topNode, 0, len(nodes))
	for _, node := range nodes {
		m := usage[node.Name]
		row := topNode{TopNodeMetrics: k8s.TopNodeMetrics{Name: node.Name, CPU: m.CPU, Memory: m.Memory, ObservedAt: m.ObservedAt}}
		row.CPUAllocatable = node.Status.Allocatable.Cpu().MilliValue() * nanocoresPerMillicore
		row.MemoryAllocatable = node.Status.Allocatable.Memory().Value()
		if scheduled != nil {
			on := scheduled[node.Name]
			if on == nil {
				on = &capacity.NodeScheduled{}
			}
			row.PodCount = &on.Pods
			if withCoverage {
				cpu, memory := on.CPU.MilliValue()*nanocoresPerMillicore, on.Memory.Value()
				row.CPURequest, row.MemoryRequest = &cpu, &memory
				cpuLimit, memoryLimit := on.CPULimit.MilliValue()*nanocoresPerMillicore, on.MemoryLimit.Value()
				row.CPULimit, row.MemoryLimit = &cpuLimit, &memoryLimit
				row.CPUUnlimitedPods, row.MemoryUnlimitedPods = &on.CPUUnlimited, &on.MemoryUnlimited
			}
		}
		rows = append(rows, row)
	}

	if withCoverage {
		s.writeJSON(w, TopNodesResponse{Nodes: rows, Certainty: read.Certainty, PodCoverage: read.Coverage})
		return
	}
	s.writeJSON(w, rows)
}

const nanocoresPerMillicore = 1_000_000

// accountWithinLimit is k8s.AccountWithinLimit at maxSummedPods.
func accountWithinLimit(pods []*corev1.Pod) (map[string]*capacity.NodeScheduled, bool) {
	return k8s.AccountWithinLimit(pods, maxSummedPods)
}
