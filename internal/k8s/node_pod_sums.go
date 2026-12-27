package k8s

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// MaxSummedNodePods is the most Pods one Nodes-list or top_resources answer
// adds up. The Nodes list polls it, and every poll adds them up again.
const MaxSummedNodePods = 50000

// NodePodRead is what a per-node Pod sum may read for the caller, and how
// certain the sum is. Under CertaintyUnknown nothing may be read. The REST
// handlers and the MCP tools each work it out with their own permission
// checks; everything after that is shared, so the Nodes list and the AI
// answer give the same figures for the same caller.
type NodePodRead struct {
	// Namespaces to read; nil reads every collected namespace.
	Namespaces []string
	Certainty  capacityapi.Certainty
	Coverage   resourceapi.Coverage
}

// Unread is read's answer when its Pods were not added up after all, with
// code as the reason.
func (read NodePodRead) Unread(code readreason.Code) NodePodRead {
	return NodePodRead{
		Certainty: capacityapi.CertaintyUnknown,
		Coverage:  UnreadPodCoverage(read.Coverage.Scope, read.Coverage.NarrowedBy, code),
	}
}

// UnreadPodCoverage is the coverage of a Pod read that read nothing, for code.
func UnreadPodCoverage(scope resourceapi.Scope, narrowedBy []resourceapi.Narrowing, code readreason.Code) resourceapi.Coverage {
	return resourceapi.Coverage{
		Status:     resourceapi.CoveragePartial,
		Scope:      scope,
		NarrowedBy: narrowedBy,
		Gaps:       []resourceapi.Gap{{Code: code, Namespaces: resourceapi.AllNames()}},
	}
}

// NodePodCertainty is how certain a per-node Pod sum over cov is: exact only
// when every namespace was read for a caller nothing narrowed.
func NodePodCertainty(cov resourceapi.Coverage) capacityapi.Certainty {
	if cov.Read == nil {
		return capacityapi.CertaintyUnknown
	}
	if cov.Status == resourceapi.CoverageComplete &&
		cov.Scope.Type == resourceapi.ScopeAllNamespaces &&
		len(cov.NarrowedBy) == 0 {
		return capacityapi.CertaintyExact
	}
	return capacityapi.CertaintyLowerBound
}

// SumNodePods adds up, per Node, the Pods read may read: counts, requests and
// limits. Over maxPods, or while a store behind read is loading, it adds up
// nothing and returns read as unread with the reason. Callers check that the
// cache is still current afterwards.
func SumNodePods(cache *ResourceCache, read NodePodRead, maxPods int) (map[string]*capacity.NodeScheduled, NodePodRead) {
	if read.Certainty == capacityapi.CertaintyUnknown {
		return nil, read
	}
	if count, ok := cache.ReadableCount(k8score.Pods, read.Namespaces); ok && count > maxPods {
		return nil, read.Unread(readreason.ListTooLarge)
	}
	pods, ok := ReadablePods(cache, read.Namespaces)
	if !ok {
		return nil, read.Unread(readreason.KindSyncPending)
	}
	sums, ok := AccountWithinLimit(pods, maxPods)
	if !ok {
		return nil, read.Unread(readreason.ListTooLarge)
	}
	return sums, read
}

// AccountWithinLimit is capacity.AccountScheduledByNode for at most maxPods
// Pods. Pods can arrive after the count that spares listing too many.
func AccountWithinLimit(pods []*corev1.Pod, maxPods int) (map[string]*capacity.NodeScheduled, bool) {
	if len(pods) > maxPods {
		return nil, false
	}
	return capacity.AccountScheduledByNode(pods), true
}

// ReadablePods lists the cached Pods in namespaces (nil: every collected
// one); ok is false when a store behind them has not loaded.
func ReadablePods(cache *ResourceCache, namespaces []string) ([]*corev1.Pod, bool) {
	objs, ok := cache.ReadableObjects(k8score.Pods, namespaces)
	if !ok {
		return nil, false
	}
	pods := make([]*corev1.Pod, 0, len(objs))
	for _, obj := range objs {
		if pod, isPod := obj.(*corev1.Pod); isPod {
			pods = append(pods, pod)
		}
	}
	return pods, true
}
