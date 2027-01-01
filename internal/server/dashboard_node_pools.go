package server

import (
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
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
	// Unhealthy counts every node, in any pool, that is not ready, being
	// removed while unhealthy, or under pressure, each node once.
	Unhealthy int `json:"unhealthy"`
}

type DashboardNodePool struct {
	// ID is the Capacity group ID (CapacityGroupSummary.ID) when the Capacity
	// views recognize the pool, so the two join on it; otherwise it names the
	// label that grouped the nodes, their role or machine type, or "other".
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	Source DashboardPoolSource `json:"source"`
	// LabelSelector is the "key=value" label carried by exactly this pool's
	// nodes, which opens the node list on them. Empty when the label that
	// grouped them isn't exact, or there is none.
	LabelSelector string `json:"labelSelector,omitempty"`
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
	// Unhealthy counts the pool's nodes that are not ready, being removed
	// while unhealthy, or under pressure, each node once.
	Unhealthy int `json:"unhealthy"`
	// Share of the whole pool's allocatable in use by the nodes that reported,
	// from the same metrics-server read as the cluster's usage. Set when at
	// least one node reported; nodes left out are counted below, and make the
	// share a lower bound.
	CPUUsagePercent    *float64 `json:"cpuUsagePercent,omitempty"`
	MemoryUsagePercent *float64 `json:"memoryUsagePercent,omitempty"`
	// What every node in the pool can allocate, in the units of the cluster's
	// MetricSummary: millicores and MiB.
	CPUAllocatableMillis int64 `json:"cpuAllocatableMillis"`
	MemoryAllocatableMiB int64 `json:"memoryAllocatableMiB"`
	// In use across the pool; set with the share above.
	CPUUsageMillis *int64 `json:"cpuUsageMillis,omitempty"`
	MemoryUsageMiB *int64 `json:"memoryUsageMiB,omitempty"`
	// UsageUnreportedNodes counts nodes left out of the usage above because
	// they owed no sample and had none: not Ready, or only just joined.
	UsageUnreportedNodes int `json:"usageUnreportedNodes,omitempty"`
	// UsageMissingNodes counts nodes left out of the usage above that owed
	// metrics-server a sample and had none.
	UsageMissingNodes int `json:"usageMissingNodes,omitempty"`
	// Nodes is set only for pools small enough to draw one by one.
	Nodes []DashboardPoolNode `json:"nodes,omitempty"`
}

type DashboardPoolNode struct {
	Name     string                 `json:"name"`
	Bucket   health.NodeFleetBucket `json:"bucket"`
	Pressure bool                   `json:"pressure,omitempty"`
	// Share of allocatable in use, from the node's metrics-server sample.
	CPUPercent    *float64 `json:"cpuPercent,omitempty"`
	MemoryPercent *float64 `json:"memoryPercent,omitempty"`
}

const (
	dashboardMaxPools         = 12
	dashboardPoolTileLimit    = 24
	dashboardMaxInstanceTypes = 3
)

// Pool labels the Capacity views don't group by, tried after them.
var dashboardExtraPoolLabels = []string{
	"agentpool",
	"node.kubernetes.io/pool",
}

const nodeRolePrefix = "node-role.kubernetes.io/"

var controlPlaneRoles = []string{"control-plane", "controlplane", "master"}

// What named a pool: a pool label, or, for nodes with none, their role or
// machine type; "none" holds the nodes with neither.
type DashboardPoolSource string

const (
	poolSourceLabel       DashboardPoolSource = "label"
	poolSourceRole        DashboardPoolSource = "role"
	poolSourceMachineType DashboardPoolSource = "machineType"
	poolSourceNone        DashboardPoolSource = "none"
)

const dashboardOtherNodes = "Other nodes"

// dashboardPool names a node's pool the way the Capacity views do, so Home can
// join their requests on the ID. Nodes with no pool label (kubeadm, k3s, most
// on-prem clusters) group by role, then by machine type, rather than all
// landing in one row. label is the "key=value" that placed the node, empty when
// it took more than one.
func dashboardPool(node *corev1.Node) (id, name string, source DashboardPoolSource, label string) {
	if id, name, key, ok := capacitymodel.NodeGroup(node); ok {
		return id, name, poolSourceLabel, key + "=" + node.Labels[key]
	}
	for _, key := range dashboardExtraPoolLabels {
		if v := node.Labels[key]; v != "" {
			return key + "=" + v, v, poolSourceLabel, key + "=" + v
		}
	}
	for _, role := range controlPlaneRoles {
		if v, ok := node.Labels[nodeRolePrefix+role]; ok {
			return "role=control-plane", "control-plane", poolSourceRole, nodeRolePrefix + role + "=" + v
		}
	}
	var roles []string
	for key := range node.Labels {
		role, ok := strings.CutPrefix(key, nodeRolePrefix)
		if !ok || role == "" {
			continue
		}
		roles = append(roles, role)
	}
	if len(roles) > 0 {
		sort.Strings(roles)
		name := strings.Join(roles, "+")
		if len(roles) == 1 {
			label = nodeRolePrefix + name + "=" + node.Labels[nodeRolePrefix+name]
		}
		return "role=" + name, name, poolSourceRole, label
	}
	if t := nodeInstanceType(node); t != "" {
		return "machineType=" + t, t, poolSourceMachineType, instanceTypeLabel(node) + "=" + t
	}
	return "other", dashboardOtherNodes, poolSourceNone, ""
}

func nodeInstanceType(node *corev1.Node) string {
	return node.Labels[instanceTypeLabel(node)]
}

func instanceTypeLabel(node *corev1.Node) string {
	if node.Labels["node.kubernetes.io/instance-type"] != "" {
		return "node.kubernetes.io/instance-type"
	}
	return "beta.kubernetes.io/instance-type"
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

// summarizeNodePools groups nodes into pools. samples is the request's own
// metrics-server read, the one the cluster's usage is summed from, so each
// pool's usage is its share of that figure.
func summarizeNodePools(nodes []*corev1.Node, samples map[string]nodeUsage, now time.Time) *DashboardNodePools {
	type building struct {
		pool   DashboardNodePool
		types  map[string]bool
		minors map[string]bool
		nodes  []DashboardPoolNode
		use    nodeUsageSum
		// In bytes: the pool's MiB figure truncates each node.
		memAllocBytes int64
	}
	byID := map[string]*building{}
	out := &DashboardNodePools{}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if pods := node.Status.Allocatable[corev1.ResourcePods]; !pods.IsZero() {
			out.PodsAllocatable += pods.Value()
		}
		id, name, source, label := dashboardPool(node)
		b := byID[id]
		if b == nil {
			b = &building{pool: DashboardNodePool{ID: id, Name: name, Source: source, LabelSelector: label, InstanceTypes: []string{}, Versions: []string{}}, types: map[string]bool{}, minors: map[string]bool{}}
			byID[id] = b
		} else if label != b.pool.LabelSelector {
			b.pool.LabelSelector = ""
		}
		if t := nodeInstanceType(node); t != "" {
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
		if pressure || placement.Bucket == health.NodeBucketNotReady || placement.RemovingUnhealthy {
			b.pool.Unhealthy++
			out.Unhealthy++
		}
		entry := DashboardPoolNode{Name: node.Name, Bucket: placement.Bucket, Pressure: pressure}
		cpu := node.Status.Allocatable[corev1.ResourceCPU]
		mem := node.Status.Allocatable[corev1.ResourceMemory]
		b.pool.CPUAllocatableMillis += cpu.MilliValue()
		b.pool.MemoryAllocatableMiB += mem.Value() / bytesPerMiB
		b.memAllocBytes += mem.Value()
		if m, sampled := b.use.add(node, samples, now); sampled {
			if !cpu.IsZero() {
				p := float64(m.cpuMillis) / float64(cpu.MilliValue()) * 100
				entry.CPUPercent = &p
			}
			if !mem.IsZero() {
				p := float64(m.memBytes) / float64(mem.Value()) * 100
				entry.MemoryPercent = &p
			}
		}
		b.nodes = append(b.nodes, entry)
	}

	bucketRank := map[health.NodeFleetBucket]int{health.NodeBucketNotReady: 0, health.NodeBucketRemoving: 1, health.NodeBucketCordoned: 2, health.NodeBucketReady: 3}
	pools := make([]DashboardNodePool, 0, len(byID))
	for _, b := range byID {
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
		b.use.finish()
		// Without any sample, metrics-server is absent or unreadable, which
		// the cluster's usage reports once; blaming each pool's nodes misleads.
		if len(samples) > 0 {
			p.UsageUnreportedNodes, p.UsageMissingNodes = b.use.unreported, b.use.missing
		}
		if b.use.ok {
			cpuUsed, memUsed := b.use.cpuMillis, b.use.memBytes/bytesPerMiB
			p.CPUUsageMillis, p.MemoryUsageMiB = &cpuUsed, &memUsed
			if p.CPUAllocatableMillis > 0 {
				v := float64(cpuUsed) / float64(p.CPUAllocatableMillis) * 100
				p.CPUUsagePercent = &v
			}
			if b.memAllocBytes > 0 {
				v := float64(b.use.memBytes) / float64(b.memAllocBytes) * 100
				p.MemoryUsagePercent = &v
			}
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
		return p.Unhealthy > 0
	}
	sort.Slice(pools, func(i, j int) bool {
		a, b := pools[i], pools[j]
		if ta, tb := troubled(a), troubled(b); ta != tb {
			return ta
		}
		if a.Counts.Total != b.Counts.Total {
			return a.Counts.Total > b.Counts.Total
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	out.PoolCount = len(pools)
	if len(pools) > dashboardMaxPools {
		pools = pools[:dashboardMaxPools]
	}
	for i := range pools {
		// Nodes placed by a label that outranks this one can carry it too.
		if key, value, _ := strings.Cut(pools[i].LabelSelector, "="); countNodesLabeled(nodes, key, value) != pools[i].Counts.Total {
			pools[i].LabelSelector = ""
		}
	}
	out.Pools = pools
	return out
}

func countNodesLabeled(nodes []*corev1.Node, key, value string) int {
	count := 0
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if v, ok := node.Labels[key]; ok && v == value {
			count++
		}
	}
	return count
}
