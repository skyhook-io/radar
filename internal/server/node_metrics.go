package server

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"time"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	corev1 "k8s.io/api/core/v1"
)

// Shared metrics-server plumbing — consumed by both /api/dashboard and
// /api/vitals. Lives in neither handler file on purpose: the probe is a
// cluster-metrics concern, not a feature of either endpoint.

// metricsServerTimeout bounds the metrics-server query so a slow or unreachable
// metrics endpoint can't consume the dashboard's whole request budget (the
// handler runs this in a goroutine and blocks on it in wg.Wait()).
const metricsServerTimeout = 8 * time.Second

// fetchNodeUsage probes metrics-server for live node usage (impersonated —
// a caller without metrics.k8s.io access gets ok=false, not someone else's
// numbers). Extracted so /api/vitals can memoize JUST this probe while
// computing capacity/requests fresh from the informer cache on every call.
func (s *Server) fetchNodeUsage(ctx context.Context) (cpuMillis, memBytes int64, ok bool) {
	ctx = k8s.CaptureConnection(ctx)
	conn := k8s.BoundOrCurrent(ctx)
	client := k8s.ClientFromContext(ctx)
	if client == nil {
		return 0, 0, false
	}
	mctx, cancel := context.WithTimeout(ctx, metricsServerTimeout)
	defer cancel()
	metricsPath, ok := conn.MetricsAPIPath("nodes")
	if !ok {
		return 0, 0, false
	}
	data, err := client.CoreV1().RESTClient().Get().
		AbsPath(metricsPath).
		DoRaw(mctx)
	if err != nil {
		log.Printf("[dashboard] node metrics unavailable (showing requests/capacity only): %v", err)
		return 0, 0, false
	}
	var nodeMetricsList struct {
		Items []struct {
			Usage struct {
				CPU    string `json:"cpu"`
				Memory string `json:"memory"`
			} `json:"usage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &nodeMetricsList); err != nil {
		log.Printf("[dashboard] failed to parse node metrics: %v", err)
		return 0, 0, false
	}
	if len(nodeMetricsList.Items) == 0 {
		return 0, 0, false
	}
	for _, item := range nodeMetricsList.Items {
		cpuMillis += parseCPUToMillis(item.Usage.CPU)
		memBytes += parseMemoryToBytes(item.Usage.Memory)
	}
	return cpuMillis, memBytes, true
}

// parseCPUToMillis delegates to k8s.ParseCPUToMillis.
func parseCPUToMillis(s string) int64 { return k8s.ParseCPUToMillis(s) }

// parseMemoryToBytes delegates to k8s.ParseMemoryToBytes.
func parseMemoryToBytes(s string) int64 { return k8s.ParseMemoryToBytes(s) }

// capacityRequests carries the informer-derived halves of the capacity
// picture: node allocatable capacity plus scheduled-pod requests (completed pods
// excluded). Usage is the metrics-server probe's job (fetchNodeUsage).
type capacityRequests struct {
	cpuCapMillis int64
	memCapBytes  int64
	cpuReqMillis int64
	memReqBytes  int64
}

func computeCapacityRequests(nodes []*corev1.Node, pods []*corev1.Pod) capacityRequests {
	accounting := capacity.AccountResources(nodes, pods)
	return capacityRequests{
		cpuCapMillis: accounting.Allocatable.Cpu().MilliValue(),
		memCapBytes:  accounting.Allocatable.Memory().Value(),
		cpuReqMillis: accounting.ScheduledRequests.Cpu().MilliValue(),
		memReqBytes:  accounting.ScheduledRequests.Memory().Value(),
	}
}

const bytesPerMiB = 1024 * 1024

func percentOf(part, total int64) int {
	if total <= 0 || part <= 0 {
		return 0
	}
	if part <= math.MaxInt64/100 {
		return int(part * 100 / total)
	}
	return int(float64(part) * 100 / float64(total))
}

func buildMetricSummaries(cr capacityRequests, cpuUsageMillis, memUsageBytes int64) (cpu, mem *MetricSummary) {
	if cr.cpuCapMillis > 0 {
		cpu = &MetricSummary{
			UsageMillis:    cpuUsageMillis,
			RequestsMillis: cr.cpuReqMillis,
			CapacityMillis: cr.cpuCapMillis,
			UsagePercent:   percentOf(cpuUsageMillis, cr.cpuCapMillis),
			RequestPercent: percentOf(cr.cpuReqMillis, cr.cpuCapMillis),
		}
	}
	if cr.memCapBytes > 0 {
		// Wire fields stay in MiB; percentages use bytes so sub-MiB capacity
		// cannot divide by zero and small values aren't skewed by MiB truncation.
		mem = &MetricSummary{
			UsageMillis:    memUsageBytes / bytesPerMiB,
			RequestsMillis: cr.memReqBytes / bytesPerMiB,
			CapacityMillis: cr.memCapBytes / bytesPerMiB,
			UsagePercent:   percentOf(memUsageBytes, cr.memCapBytes),
			RequestPercent: percentOf(cr.memReqBytes, cr.memCapBytes),
		}
	}
	return cpu, mem
}

// requestsScopeNamespaces reports the namespaces whose pods were summed into
// request totals, or nil when requests cover the whole cluster (matching node
// capacity and usage).
func requestsScopeNamespaces(cache *k8s.ResourceCache, allowedNamespaces []string) *resourceapi.NameSet {
	// An empty selection is no access; SelectNamespaces would read it as
	// every collected namespace and name them to a caller who read no Pods.
	if cache == nil || cache.Pods() == nil || (allowedNamespaces != nil && len(allowedNamespaces) == 0) {
		return resourceapi.Names(nil, resourceapi.RESTSetLimit)
	}
	collected := cache.KindNamespaces(k8score.Pods)
	if collected == nil {
		// KindNamespaces is nil both for cluster-wide Pods and when Pods have no
		// informer; only the first stands in for every namespace.
		if cache.KindReadinessFor(k8score.Pods) == k8s.KindUnavailable {
			return resourceapi.Names(nil, resourceapi.RESTSetLimit)
		}
		if allowedNamespaces == nil {
			return nil
		}
		return resourceapi.Names(allowedNamespaces, resourceapi.RESTSetLimit)
	}
	return resourceapi.Names(readscope.SelectNamespaces(collected, allowedNamespaces), resourceapi.RESTSetLimit)
}
