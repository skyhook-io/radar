package server

import (
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
)

// DashboardNodePools summarizes nodes by pool, so Home never needs the full
// Node objects: at thousands of nodes those run to tens of megabytes.
type DashboardNodePools struct {
	// Pools holds the first dashboardMaxPools, those with an unhealthy node
	// first, then the largest.
	Pools []DashboardNodePool `json:"pools"`
	// PoolCount counts every pool, including those not in Pools.
	PoolCount int `json:"poolCount"`
	// PodsAllocatable sums status.allocatable.pods over every node.
	PodsAllocatable int64 `json:"podsAllocatable"`
}

type DashboardNodePool struct {
	Name string `json:"name"`
	// InstanceTypes lists up to dashboardMaxInstanceTypes; InstanceTypeCount counts all.
	InstanceTypes     []string `json:"instanceTypes"`
	InstanceTypeCount int      `json:"instanceTypeCount"`
	// Versions are kubelet minor versions, oldest first.
	Versions  []string `json:"versions"`
	Karpenter bool     `json:"karpenter"`
	// Counts uses the fleet's exclusive buckets, the same as resourceCounts.nodes.
	Counts health.NodeFleetCounts `json:"counts"`
	// Pressure counts nodes reporting memory, disk or PID pressure. It
	// overlaps the buckets: a Ready node can be under pressure.
	Pressure int `json:"pressure"`
	// Mean share of allocatable in use, over nodes with a fresh metrics-server
	// sample. Omitted when no node has one.
	CPUUsagePercent    *float64 `json:"cpuUsagePercent,omitempty"`
	MemoryUsagePercent *float64 `json:"memoryUsagePercent,omitempty"`
	// Nodes is set only for pools small enough to draw one by one.
	Nodes []DashboardPoolNode `json:"nodes,omitempty"`
}

type DashboardPoolNode struct {
	Name     string                 `json:"name"`
	Bucket   health.NodeFleetBucket `json:"bucket"`
	Pressure bool                   `json:"pressure,omitempty"`
	// Share of allocatable in use, from a fresh metrics-server sample.
	CPUPercent    *float64 `json:"cpuPercent,omitempty"`
	MemoryPercent *float64 `json:"memoryPercent,omitempty"`
}

const (
	dashboardMaxPools         = 12
	dashboardPoolTileLimit    = 24
	dashboardMaxInstanceTypes = 3
	// A sample older than this would show a node's past load as its present one.
	dashboardNodeSampleMaxAge = 3 * k8s.MetricsPollInterval
)

// The first label a node carries names its pool.
var dashboardPoolLabels = []string{
	"karpenter.sh/nodepool",
	"eks.amazonaws.com/nodegroup",
	"cloud.google.com/gke-nodepool",
	"kubernetes.azure.com/agentpool",
	"agentpool",
	"node.kubernetes.io/pool",
}

func dashboardPoolName(node *corev1.Node) string {
	for _, label := range dashboardPoolLabels {
		if v := node.Labels[label]; v != "" {
			return v
		}
	}
	if _, ok := node.Labels["node-role.kubernetes.io/control-plane"]; ok {
		return "control-plane"
	}
	return "unpooled"
}

// kubeletMinor turns "v1.35.9-eks-91f89a9" into "1.35".
func kubeletMinor(version string) string {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "." + parts[1]
}

func minorLess(a, b string) bool {
	am, an, aok := splitMinor(a)
	bm, bn, bok := splitMinor(b)
	if !aok || !bok {
		return a < b
	}
	return am < bm || (am == bm && an < bn)
}

func splitMinor(v string) (int, int, bool) {
	major, minor, ok := strings.Cut(v, ".")
	if !ok {
		return 0, 0, false
	}
	m, err1 := strconv.Atoi(major)
	n, err2 := strconv.Atoi(minor)
	return m, n, err1 == nil && err2 == nil
}

func summarizeNodePools(nodes []*corev1.Node, samples []k8s.TopNodeMetrics, now time.Time) *DashboardNodePools {
	fresh := make(map[string]k8s.TopNodeMetrics, len(samples))
	for _, m := range samples {
		if !m.ObservedAt.IsZero() && now.Sub(m.ObservedAt) <= dashboardNodeSampleMaxAge {
			fresh[m.Name] = m
		}
	}

	type usage struct {
		cpu, mem   float64
		cpuN, memN int
	}
	type building struct {
		pool   DashboardNodePool
		types  map[string]bool
		minors map[string]bool
		nodes  []DashboardPoolNode
		use    usage
	}
	byName := map[string]*building{}
	out := &DashboardNodePools{}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if pods := node.Status.Allocatable[corev1.ResourcePods]; !pods.IsZero() {
			out.PodsAllocatable += pods.Value()
		}
		name := dashboardPoolName(node)
		b := byName[name]
		if b == nil {
			b = &building{pool: DashboardNodePool{Name: name}, types: map[string]bool{}, minors: map[string]bool{}}
			byName[name] = b
		}
		if t := node.Labels["node.kubernetes.io/instance-type"]; t != "" {
			b.types[t] = true
		}
		if v := kubeletMinor(node.Status.NodeInfo.KubeletVersion); v != "" {
			b.minors[v] = true
		}
		if node.Labels["karpenter.sh/nodepool"] != "" {
			b.pool.Karpenter = true
		}
		placement := health.NodeFleetBucketOf(node, now)
		b.pool.Counts.Add(placement)
		pressure := len(health.Node(node).Pressures) > 0
		if pressure {
			b.pool.Pressure++
		}
		entry := DashboardPoolNode{Name: node.Name, Bucket: placement.Bucket, Pressure: pressure}
		if m, ok := fresh[node.Name]; ok {
			if cpu := node.Status.Allocatable[corev1.ResourceCPU]; !cpu.IsZero() {
				p := float64(m.CPU) / float64(cpu.MilliValue()*1_000_000) * 100
				entry.CPUPercent = &p
				b.use.cpu += p
				b.use.cpuN++
			}
			if mem := node.Status.Allocatable[corev1.ResourceMemory]; !mem.IsZero() {
				p := float64(m.Memory) / float64(mem.Value()) * 100
				entry.MemoryPercent = &p
				b.use.mem += p
				b.use.memN++
			}
		}
		b.nodes = append(b.nodes, entry)
	}

	bucketRank := map[health.NodeFleetBucket]int{health.NodeBucketNotReady: 0, health.NodeBucketRemoving: 1, health.NodeBucketCordoned: 2, health.NodeBucketReady: 3}
	pools := make([]DashboardNodePool, 0, len(byName))
	for _, b := range byName {
		p := b.pool
		for t := range b.types {
			p.InstanceTypes = append(p.InstanceTypes, t)
		}
		sort.Strings(p.InstanceTypes)
		p.InstanceTypeCount = len(p.InstanceTypes)
		if len(p.InstanceTypes) > dashboardMaxInstanceTypes {
			p.InstanceTypes = p.InstanceTypes[:dashboardMaxInstanceTypes]
		}
		for v := range b.minors {
			p.Versions = append(p.Versions, v)
		}
		sort.Slice(p.Versions, func(i, j int) bool { return minorLess(p.Versions[i], p.Versions[j]) })
		if b.use.cpuN > 0 {
			v := b.use.cpu / float64(b.use.cpuN)
			p.CPUUsagePercent = &v
		}
		if b.use.memN > 0 {
			v := b.use.mem / float64(b.use.memN)
			p.MemoryUsagePercent = &v
		}
		if len(b.nodes) <= dashboardPoolTileLimit {
			sort.Slice(b.nodes, func(i, j int) bool {
				a, c := b.nodes[i], b.nodes[j]
				if ra, rc := bucketRank[a.Bucket], bucketRank[c.Bucket]; ra != rc {
					return ra < rc
				}
				if a.Pressure != c.Pressure {
					return a.Pressure
				}
				return a.Name < c.Name
			})
			p.Nodes = b.nodes
		}
		pools = append(pools, p)
	}
	troubled := func(p DashboardNodePool) bool {
		return p.Counts.NotReady > 0 || p.Counts.RemovingUnhealthy > 0 || p.Pressure > 0
	}
	sort.Slice(pools, func(i, j int) bool {
		a, b := pools[i], pools[j]
		if ta, tb := troubled(a), troubled(b); ta != tb {
			return ta
		}
		if a.Counts.Total != b.Counts.Total {
			return a.Counts.Total > b.Counts.Total
		}
		return a.Name < b.Name
	})
	out.PoolCount = len(pools)
	if len(pools) > dashboardMaxPools {
		pools = pools[:dashboardMaxPools]
	}
	out.Pools = pools
	return out
}
