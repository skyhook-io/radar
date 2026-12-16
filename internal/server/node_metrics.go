package server

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"net/http"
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

// nodeUsage is one node's live usage from metrics-server.
type nodeUsage struct {
	cpuMillis int64
	memBytes  int64
}

// fetchNodeUsage probes metrics-server for live node usage, per node
// (impersonated — a caller without metrics.k8s.io access gets ok=false, not
// someone else's numbers). Extracted so /api/vitals can memoize JUST this
// probe while computing capacity/requests fresh from the informer cache on
// every call. Sum the result with sumNodeUsage against the current nodes.
func (s *Server) fetchNodeUsage(ctx context.Context) (map[string]nodeUsage, bool) {
	ctx = k8s.CaptureConnection(ctx)
	conn := k8s.BoundOrCurrent(ctx)
	client := k8s.ClientFromContext(ctx)
	if client == nil {
		return nil, false
	}
	mctx, cancel := context.WithTimeout(ctx, metricsServerTimeout)
	defer cancel()
	metricsPath, ok := conn.MetricsAPIPath("nodes")
	if !ok {
		return nil, false
	}
	data, err := client.CoreV1().RESTClient().Get().
		AbsPath(metricsPath).
		DoRaw(mctx)
	if err != nil {
		log.Printf("[dashboard] node metrics unavailable (showing requests/capacity only): %v", err)
		return nil, false
	}
	var nodeMetricsList struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Usage struct {
				CPU    string `json:"cpu"`
				Memory string `json:"memory"`
			} `json:"usage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &nodeMetricsList); err != nil {
		log.Printf("[dashboard] failed to parse node metrics: %v", err)
		return nil, false
	}
	if len(nodeMetricsList.Items) == 0 {
		return nil, false
	}
	samples := make(map[string]nodeUsage, len(nodeMetricsList.Items))
	for _, item := range nodeMetricsList.Items {
		// A row without both figures is no sample; counting it as zero would undercount.
		if item.Usage.CPU == "" || item.Usage.Memory == "" {
			continue
		}
		samples[item.Metadata.Name] = nodeUsage{cpuMillis: parseCPUToMillis(item.Usage.CPU), memBytes: parseMemoryToBytes(item.Usage.Memory)}
	}
	return samples, true
}

// nodeUsageSampleGrace covers a node that joined or became Ready after
// metrics-server's last scrape (60s by default) plus the kubelet's first summary.
const nodeUsageSampleGrace = 2 * time.Minute

// nodeOwesUsageSample reports whether metrics-server should hold a sample for
// node. It never reports a node that is not Ready, and has none yet for one
// that joined or became Ready since its last scrape; requiring one there would
// hide the whole figure behind a single node.
func nodeOwesUsageSample(node *corev1.Node, now time.Time) bool {
	since := node.CreationTimestamp.Time
	ready := false
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			ready = c.Status == corev1.ConditionTrue
			if c.LastTransitionTime.After(since) {
				since = c.LastTransitionTime.Time
			}
			break
		}
	}
	return ready && now.Sub(since) >= nodeUsageSampleGrace
}

// nodeUsageSum is the usage of the nodes that reported a sample. Unreported
// nodes owed no sample (see nodeOwesUsageSample); Missing nodes owed one and
// had none. Both are left out of the sum while the capacity it is shown
// against still counts every node, so with either above zero the share is a
// lower bound.
type nodeUsageSum struct {
	cpuMillis  int64
	memBytes   int64
	unreported int
	missing    int
	reported   int
	// ok: at least one node reported. Set by finish.
	ok bool
}

// add counts one node and returns its sample, if any.
func (u *nodeUsageSum) add(node *corev1.Node, samples map[string]nodeUsage, now time.Time) (nodeUsage, bool) {
	s, sampled := samples[node.Name]
	switch {
	case sampled:
		u.cpuMillis += s.cpuMillis
		u.memBytes += s.memBytes
		u.reported++
	case nodeOwesUsageSample(node, now):
		u.missing++
	default:
		u.unreported++
	}
	return s, sampled
}

func (u *nodeUsageSum) finish() {
	u.ok = u.reported > 0
}

// sumNodeUsage adds up the usage of exactly the given nodes. Samples for nodes
// not in the list are left out.
func sumNodeUsage(nodes []*corev1.Node, samples map[string]nodeUsage, now time.Time) nodeUsageSum {
	var u nodeUsageSum
	for _, n := range nodes {
		if n != nil {
			u.add(n, samples, now)
		}
	}
	u.finish()
	return u
}

// podReadNamespaces narrows the caller's namespaces to those where they may list
// Pods: namespace visibility also admits a namespace on list deployments, which
// is no licence to learn its Pods' phases or requests. For all namespaces (nil)
// that takes list pods cluster-wide; readable is false when no Pod is readable.
// checked is false when a permission check failed rather than answered: such a
// namespace is not read, but is not known to be denied either.
func (s *Server) podReadNamespaces(r *http.Request, namespaces []string) (podNamespaces []string, readable, checked bool) {
	if namespaces == nil {
		allowed, decided := s.canReadDecision(r, "", "pods", "", "list")
		return nil, allowed, decided
	}
	podNamespaces, checked = s.filterNamespacesByCanReadDecision(r, "", "pods", "list", namespaces)
	return podNamespaces, len(podNamespaces) > 0, checked
}

// podsPartialRead reports a Pod read covering less than the caller's scope:
// some visible namespaces failed the Pod gate, or Radar's Pod collection
// doesn't reach every namespace asked for.
func podsPartialRead(cache *k8s.ResourceCache, namespaces, podNamespaces []string) bool {
	if namespaces != nil && len(podNamespaces) < len(namespaces) {
		return true
	}
	// Which namespaces Radar collects is known from its configuration while
	// Pods still load, so a namespace-scoped cache marks Pods partial either way.
	a := cache.AssessKindRead(k8score.Pods, podNamespaces)
	return len(a.Uncovered) > 0 ||
		(podNamespaces == nil && !a.AllNamespaces && a.Readiness != k8s.KindUnavailable)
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
