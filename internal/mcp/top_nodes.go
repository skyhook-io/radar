package mcp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// Node sorts, the same orders as the Nodes list's sortable columns.
const (
	nodeSortCPU             = "cpu"
	nodeSortMemory          = "memory"
	nodeSortCPURequested    = "cpu_requested"
	nodeSortMemoryRequested = "memory_requested"
	nodeSortCPULimits       = "cpu_limits"
	nodeSortMemoryLimits    = "memory_limits"
)

var nodeSorts = []string{nodeSortCPU, nodeSortMemory, nodeSortCPURequested, nodeSortMemoryRequested, nodeSortCPULimits, nodeSortMemoryLimits}

// topNodesAnswer is top_resources kind=nodes: the Nodes list's figures for
// the caller, ranked and cut. certainty and podCoverage qualify every row's
// podCount, requests and limits, as they do on the Nodes list.
type topNodesAnswer struct {
	Kind string `json:"kind"`
	Sort string `json:"sort"`
	// MetricsAvailable and Reason are about usage alone: without samples
	// the rows still carry allocatable and the Pod sums.
	MetricsAvailable bool                  `json:"metricsAvailable"`
	UsageFreshness   *k8s.UsageFreshness   `json:"usageFreshness,omitempty"`
	Reason           string                `json:"reason,omitempty"`
	Summary          string                `json:"summary"`
	Next             string                `json:"next,omitempty"`
	Certainty        capacityapi.Certainty `json:"certainty"`
	TotalNodes       int                   `json:"totalNodes"`
	NoMetrics        int                   `json:"noMetrics,omitempty"`
	PodCoverage      resourceapi.Coverage  `json:"podCoverage"`
	Items            []topNodeItem         `json:"items"`
}

// topNodeItem is one Node in millicores and MiB. Usage is absent without a
// metrics sample; podCount, requests, limits and the unlimited counts are
// absent when certainty is unknown. Status is the Nodes list's word, removal
// and cordon included. Percentages are of allocatable, shown as
// the Nodes list shows them, and only where it shows one (exact figures).
// Limits are summed Pod limits, not a cap: they often exceed 100%.
type topNodeItem struct {
	Kind                 string  `json:"kind"`
	Name                 string  `json:"name"`
	Status               string  `json:"status"`
	CPUMilli             *int64  `json:"cpuMilli,omitempty"`
	CPUPercent           string  `json:"cpuPercent,omitempty"`
	MemoryMi             *int64  `json:"memoryMi,omitempty"`
	MemoryPercent        string  `json:"memoryPercent,omitempty"`
	CPUAllocatableMilli  int64   `json:"cpuAllocatableMilli"`
	MemoryAllocatableMi  int64   `json:"memoryAllocatableMi"`
	PodCount             *int    `json:"podCount,omitempty"`
	CPURequestMilli      *int64  `json:"cpuRequestMilli,omitempty"`
	CPURequestPercent    string  `json:"cpuRequestPercent,omitempty"`
	MemoryRequestMi      *int64  `json:"memoryRequestMi,omitempty"`
	MemoryRequestPercent string  `json:"memoryRequestPercent,omitempty"`
	CPULimitsMilli       *int64  `json:"cpuLimitsMilli,omitempty"`
	CPULimitsPercent     string  `json:"cpuLimitsPercent,omitempty"`
	MemoryLimitsMi       *int64  `json:"memoryLimitsMi,omitempty"`
	MemoryLimitsPercent  string  `json:"memoryLimitsPercent,omitempty"`
	CPUUnlimitedPods     *int    `json:"cpuUnlimitedPods,omitempty"`
	MemoryUnlimitedPods  *int    `json:"memoryUnlimitedPods,omitempty"`
	sortValue            float64 `json:"-"`
}

// normalizeNodeSort accepts the node sorts; empty is cpu.
func normalizeNodeSort(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nodeSortCPU, nil
	}
	for _, valid := range nodeSorts {
		if s == valid {
			return s, nil
		}
	}
	return "", fmt.Errorf("unknown sort %q for nodes (want %s)", raw, strings.Join(nodeSorts, ", "))
}

func handleTopNodes(ctx context.Context, input topResourcesInput) (any, error) {
	sortBy, err := normalizeNodeSort(input.Sort)
	if err != nil {
		return nil, err
	}
	limit := k8s.NormalizeTopMetricsOptions(k8s.TopMetricsOptions{Limit: input.Limit}).Limit

	conn := k8s.BoundOrCurrent(ctx)
	cache := currentReadCache(conn)
	if cache == nil {
		return nil, errNotConnected()
	}
	// The Node read plan says why Nodes can't be read: loading, timed out,
	// forbidden or rejected credentials.
	nodeCache, _, err := planResourceInventory(ctx, "nodes", "", nil, false)
	if err != nil {
		return nil, err
	}
	if nodeCache != cache {
		return nil, errConnectionChanged()
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return nil, readErrorf(readreason.ReadError, "Radar failed to list nodes (%w).", err)
	}
	usage := map[string]k8s.TopNodeMetrics{}
	metrics, poll := conn.MetricsHistory().NodeMetricsSnapshot()
	for _, m := range metrics {
		usage[m.Name] = m
	}

	read, err := planNodePodReadMCP(ctx, cache)
	if err != nil {
		return nil, err
	}
	sums, read := k8s.SumNodePods(cache, read, k8s.MaxSummedNodePods)
	if !resourceReadCacheIsCurrent(conn, cache) {
		return nil, errConnectionChanged()
	}

	answer := topNodesAnswer{Kind: k8s.TopMetricsKindNodes, Sort: sortBy, Certainty: read.Certainty, PodCoverage: read.Coverage, TotalNodes: len(nodes)}
	items := make([]topNodeItem, 0, len(nodes))
	summed := 0
	for _, node := range nodes {
		item, hasUsage := topNodeRow(node, usage, sums, read.Certainty, sortBy)
		if !hasUsage {
			answer.NoMetrics++
		}
		if item.PodCount != nil {
			summed += *item.PodCount
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].sortValue != items[j].sortValue {
			return items[i].sortValue > items[j].sortValue
		}
		return items[i].Name < items[j].Name
	})
	if len(items) > limit {
		items = items[:limit]
	}
	answer.Items = items
	var timing k8score.MetricsTiming
	for _, item := range items {
		if m, ok := usage[item.Name]; ok {
			timing.Include(m.Timing)
		}
	}
	answer.UsageFreshness = k8s.SummarizeUsageTiming(poll, timing, time.Now())
	answer.MetricsAvailable = answer.NoMetrics < answer.TotalNodes
	if !answer.MetricsAvailable {
		answer.Reason = "no metrics samples available"
	}
	answer.Summary, answer.Next = topNodesSummary(ctx, answer, summed, limit)
	return answer, nil
}

// topNodeRow builds node's row and ranks it by sortBy on the exact figures
// (nanocores, bytes), as the Nodes list does, before they are rounded.
func topNodeRow(node *corev1.Node, usage map[string]k8s.TopNodeMetrics, sums map[string]*capacity.NodeScheduled, certainty capacityapi.Certainty, sortBy string) (topNodeItem, bool) {
	cpuAlloc := node.Status.Allocatable.Cpu().MilliValue()
	memAlloc := node.Status.Allocatable.Memory().Value()
	item := topNodeItem{Kind: "Node", Name: node.Name, Status: health.NodeLifecycle(node, time.Now()).Label, CPUAllocatableMilli: cpuAlloc, MemoryAllocatableMi: memAlloc / mib}
	m, hasUsage := usage[node.Name]
	item.sortValue = -1
	if hasUsage {
		switch sortBy {
		case nodeSortCPU:
			item.sortValue = ratio(float64(m.CPU)/1_000_000, float64(cpuAlloc))
		case nodeSortMemory:
			item.sortValue = ratio(float64(m.Memory), float64(memAlloc))
		}
	}
	if hasUsage {
		cpu, mem := m.CPU/1_000_000, m.Memory/mib
		item.CPUMilli, item.MemoryMi = &cpu, &mem
		item.CPUPercent = sharePercent(float64(m.CPU)/1_000_000, float64(cpuAlloc))
		item.MemoryPercent = sharePercent(float64(m.Memory), float64(memAlloc))
	}
	if certainty == capacityapi.CertaintyUnknown {
		return item, hasUsage
	}
	on := sums[node.Name]
	if on == nil {
		on = &capacity.NodeScheduled{}
	}
	pods, cpuUnl, memUnl := on.Pods, on.CPUUnlimited, on.MemoryUnlimited
	cpuReq, memReq := on.CPU.MilliValue(), on.Memory.Value()
	cpuLim, memLim := on.CPULimit.MilliValue(), on.MemoryLimit.Value()
	memReqMi, memLimMi := memReq/mib, memLim/mib
	item.PodCount, item.CPUUnlimitedPods, item.MemoryUnlimitedPods = &pods, &cpuUnl, &memUnl
	item.CPURequestMilli, item.MemoryRequestMi = &cpuReq, &memReqMi
	item.CPULimitsMilli, item.MemoryLimitsMi = &cpuLim, &memLimMi
	sum := func(value, allocatable float64) float64 {
		if certainty == capacityapi.CertaintyLowerBound {
			return value
		}
		return ratio(value, allocatable)
	}
	switch sortBy {
	case nodeSortCPURequested:
		item.sortValue = sum(float64(on.CPU.MilliValue()), float64(cpuAlloc))
	case nodeSortMemoryRequested:
		item.sortValue = sum(float64(on.Memory.Value()), float64(memAlloc))
	case nodeSortCPULimits:
		item.sortValue = sum(float64(on.CPULimit.MilliValue()), float64(cpuAlloc))
	case nodeSortMemoryLimits:
		item.sortValue = sum(float64(on.MemoryLimit.Value()), float64(memAlloc))
	}
	if certainty == capacityapi.CertaintyExact {
		item.CPURequestPercent = sharePercent(float64(cpuReq), float64(cpuAlloc))
		item.MemoryRequestPercent = sharePercent(float64(memReq), float64(memAlloc))
		item.CPULimitsPercent = sharePercent(float64(cpuLim), float64(cpuAlloc))
		item.MemoryLimitsPercent = sharePercent(float64(memLim), float64(memAlloc))
	}
	return item, hasUsage
}

const mib = 1024 * 1024

// sharePercent is formatExactRequestPercent in packages/k8s-ui: never 0% for
// a positive amount, never 100% for one under or over allocatable.
func sharePercent(value, allocatable float64) string {
	if !(allocatable > 0) || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return ""
	}
	if value == 0 {
		return "0%"
	}
	pct := value / allocatable * 100
	if pct < 1 {
		return "<1%"
	}
	rounded := math.Round(pct)
	if value < allocatable && rounded >= 100 {
		return fmt.Sprintf("%.1f%%", math.Floor(pct*10)/10)
	}
	if value > allocatable && rounded <= 100 {
		return ">100%"
	}
	return fmt.Sprintf("%d%%", int64(rounded))
}

// ratio is value's share of allocatable, or -1 (sorts last) without one.
func ratio(value, allocatable float64) float64 {
	if allocatable <= 0 {
		return -1
	}
	return value / allocatable
}

// topNodesSummary says what the rows are, what their Pod figures cover, and
// what the agent can do for the rest.
func topNodesSummary(ctx context.Context, a topNodesAnswer, summedPods, limit int) (summary, next string) {
	sumsKnown := a.Certainty != capacityapi.CertaintyUnknown
	ranked := a.MetricsAvailable
	if a.Sort != nodeSortCPU && a.Sort != nodeSortMemory {
		ranked = sumsKnown
	}
	order := "ranked by " + sortPhrase(a.Sort)
	switch {
	case !ranked:
		order = "in name order: there are no figures to rank by " + sortPhrase(a.Sort)
	case a.Sort == nodeSortCPU || a.Sort == nodeSortMemory:
	case a.Certainty == capacityapi.CertaintyLowerBound:
		order = "ranked by visible " + sortPhrase(a.Sort) + " (the amount, not the share of the node)"
	default:
		order += " as a share of allocatable"
	}
	s := []string{fmt.Sprintf("%d of %d nodes, %s.", len(a.Items), a.TotalNodes, order)}
	if a.NoMetrics > 0 {
		left := "usage is left out there"
		if sumsKnown {
			left += "; their requests and limits still count"
		}
		s = append(s, fmt.Sprintf("%d %s no metrics-server reading, so %s.", a.NoMetrics, plural(a.NoMetrics, "node has", "nodes have"), left))
	}
	switch a.Certainty {
	case capacityapi.CertaintyExact:
		s = append(s, "podCount, requests and limits are exact: every Pod on these nodes was read.")
	case capacityapi.CertaintyLowerBound:
		// Pods waiting for a node, and finished ones, are in no node's count.
		s = append(s, "podCount, requests, limits and the unlimited counts are lower bounds (at least): "+listSummaryWithClause(ctx, "pods", summedPods, "Pod", a.PodCoverage, " active on nodes"))
	default:
		s = append(s, "podCount, requests and limits are left out: "+unknownPodsSentence(ctx, a.PodCoverage))
	}
	if len(a.Items) < a.TotalNodes {
		if limit < k8s.MaxTopMetricsLimit {
			next = fmt.Sprintf("Raise limit (up to %d) to see more nodes, or change sort.", k8s.MaxTopMetricsLimit)
		} else {
			next = "Change sort to rank the nodes another way; at most 100 are returned."
		}
	}
	return strings.Join(s, " "), next
}

func unknownPodsSentence(ctx context.Context, cov resourceapi.Coverage) string {
	s := make([]string, 0, len(cov.Gaps))
	for _, gap := range cov.Gaps {
		switch gap.Code {
		case readreason.ListTooLarge:
			s = append(s, fmt.Sprintf("there are more than %d Pods to add up.", k8s.MaxSummedNodePods))
		case readreason.UserNoNamespaceAccess:
			s = append(s, "you can't list Pods in any namespace. "+withCloudRole(ctx, "A cluster admin can grant access")+".")
		default:
			s = append(s, gapSentence(ctx, "pods", gap))
		}
	}
	if len(s) == 0 {
		return "Radar couldn't read the Pods on these nodes."
	}
	return strings.Join(s, " ")
}

func sortPhrase(sortBy string) string {
	switch sortBy {
	case nodeSortMemory:
		return "share of memory in use"
	case nodeSortCPURequested:
		return "CPU requested"
	case nodeSortMemoryRequested:
		return "memory requested"
	case nodeSortCPULimits:
		return "CPU limits"
	case nodeSortMemoryLimits:
		return "memory limits"
	default:
		return "share of CPU in use"
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// planNodePodReadMCP is Server.planNodePodRead for an MCP caller: the Pods
// they may read on any Node, through the same target resolution and Pod
// inventory plan list_resources uses. The namespace picker never applies.
func planNodePodReadMCP(ctx context.Context, cache *k8s.ResourceCache) (k8s.NodePodRead, error) {
	allNamespaces := resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}
	target, err := resolveReadTargetFrom(ctx, cache, nil)
	if err != nil {
		if requestFailure(err) {
			return k8s.NodePodRead{}, err
		}
		var re *readError
		errors.As(err, &re)
		return k8s.NodePodRead{Certainty: capacityapi.CertaintyUnknown, Coverage: k8s.UnreadPodCoverage(allNamespaces, target.narrowedBy, re.code)}, nil
	}
	planCache, plan, err := planResourceInventory(ctx, "pods", "", target.namespaces, false)
	if plan != nil && len(plan.collected) > 0 {
		target = target.narrowedToCollection(plan)
	}
	if err == nil && planCache != cache {
		return k8s.NodePodRead{}, errConnectionChanged()
	}
	if err != nil {
		if requestFailure(err) {
			return k8s.NodePodRead{}, err
		}
		var re *readError
		if errors.As(withListCoverage(ctx, err, "pods", target, false), &re) && re.coverage != nil {
			return k8s.NodePodRead{Certainty: capacityapi.CertaintyUnknown, Coverage: *re.coverage}, nil
		}
		return k8s.NodePodRead{Certainty: capacityapi.CertaintyUnknown, Coverage: k8s.UnreadPodCoverage(listScope(target, false), target.narrowedBy, readreason.ReadError)}, nil
	}
	cov := listCoverageFor(false, target, plan.read, plan.all, plan.gaps.gaps(ctx, resourceapi.MCPSetLimit, false))
	namespaces := plan.read
	if plan.all {
		namespaces = nil
	}
	return k8s.NodePodRead{Namespaces: namespaces, Certainty: k8s.NodePodCertainty(cov), Coverage: cov}, nil
}

// requestFailure reports a read error that fails the whole call rather than
// leaving the Pod figures unknown: the connection changed or isn't there.
func requestFailure(err error) bool {
	var re *readError
	if !errors.As(err, &re) {
		return true
	}
	return re.code == readreason.ConnectionChanged || re.code == readreason.ClusterConnecting || re.code == readreason.ClusterDisconnected
}
