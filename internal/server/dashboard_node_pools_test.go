package server

import (
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
)

type poolNodeOpt func(*corev1.Node)

func poolNode(name string, labels map[string]string, opts ...poolNodeOpt) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("2"),
				corev1.ResourceMemory: resource.MustParse("4Gi"),
				corev1.ResourcePods:   resource.MustParse("10"),
			},
			NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.35.9-eks-91f89a9"},
		},
	}
	for _, opt := range opts {
		opt(n)
	}
	return n
}

func notReady(n *corev1.Node) {
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}
}

func cordoned(n *corev1.Node) { n.Spec.Unschedulable = true }

func diskPressure(n *corev1.Node) {
	n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue})
}

func kubelet(v string) poolNodeOpt {
	return func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = v }
}

func TestSummarizeNodePoolsGroupsByFirstPoolLabel(t *testing.T) {
	nodes := []*corev1.Node{
		poolNode("a", map[string]string{"karpenter.sh/nodepool": "general", "eks.amazonaws.com/nodegroup": "ignored", "node.kubernetes.io/instance-type": "m6a.large"}),
		poolNode("b", map[string]string{"eks.amazonaws.com/nodegroup": "system", "node.kubernetes.io/instance-type": "t3.medium"}),
		poolNode("c", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
		poolNode("d", nil),
	}
	got := summarizeNodePools(nodes, nil, time.Now())
	names := map[string]DashboardNodePool{}
	for _, p := range got.Pools {
		names[p.Name] = p
	}
	for _, want := range []string{"general", "system", "control-plane", "unpooled"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("pool %q missing; got %+v", want, got.Pools)
		}
	}
	if !names["general"].Karpenter || names["system"].Karpenter {
		t.Fatalf("karpenter flag wrong: %+v", names)
	}
	if got.PoolCount != 4 || got.PodsAllocatable != 40 {
		t.Fatalf("poolCount=%d podsAllocatable=%d", got.PoolCount, got.PodsAllocatable)
	}
}

func TestSummarizeNodePoolsUsesFleetBuckets(t *testing.T) {
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "ng"}
	nodes := []*corev1.Node{
		poolNode("ready", labels),
		poolNode("down", labels, notReady),
		poolNode("cordon", labels, cordoned),
		poolNode("pressure", labels, diskPressure),
	}
	now := time.Now()
	got := summarizeNodePools(nodes, nil, now)
	p := got.Pools[0]
	if p.Counts != health.CountNodeFleet(nodes, now) {
		t.Fatalf("pool counts %+v differ from the fleet's %+v", p.Counts, health.CountNodeFleet(nodes, now))
	}
	if p.Pressure != 1 {
		t.Fatalf("pressure = %d, want 1", p.Pressure)
	}
	if p.Nodes[0].Name != "down" || p.Nodes[0].Bucket != health.NodeBucketNotReady {
		t.Fatalf("worst node should come first: %+v", p.Nodes)
	}
}

func TestSummarizeNodePoolsOmitsTilesForLargePools(t *testing.T) {
	var nodes []*corev1.Node
	for i := 0; i < dashboardPoolTileLimit+1; i++ {
		nodes = append(nodes, poolNode(fmt.Sprintf("big-%d", i), map[string]string{"eks.amazonaws.com/nodegroup": "big"}))
	}
	nodes = append(nodes, poolNode("small-0", map[string]string{"eks.amazonaws.com/nodegroup": "small"}))
	got := summarizeNodePools(nodes, nil, time.Now())
	for _, p := range got.Pools {
		switch p.Name {
		case "big":
			if p.Nodes != nil || p.Counts.Total != dashboardPoolTileLimit+1 {
				t.Fatalf("big pool: nodes=%d total=%d", len(p.Nodes), p.Counts.Total)
			}
		case "small":
			if len(p.Nodes) != 1 {
				t.Fatalf("small pool should list its node")
			}
		}
	}
}

func TestSummarizeNodePoolsPutsTroubledPoolsFirstAndCaps(t *testing.T) {
	var nodes []*corev1.Node
	for i := 0; i < dashboardMaxPools+3; i++ {
		pool := fmt.Sprintf("pool-%02d", i)
		for j := 0; j <= i; j++ {
			nodes = append(nodes, poolNode(fmt.Sprintf("%s-%d", pool, j), map[string]string{"eks.amazonaws.com/nodegroup": pool}))
		}
	}
	// The smallest pool has the only unhealthy node.
	nodes = append(nodes, poolNode("tiny-down", map[string]string{"eks.amazonaws.com/nodegroup": "tiny"}, notReady))
	got := summarizeNodePools(nodes, nil, time.Now())
	if got.PoolCount != dashboardMaxPools+4 || len(got.Pools) != dashboardMaxPools {
		t.Fatalf("poolCount=%d len=%d", got.PoolCount, len(got.Pools))
	}
	if got.Pools[0].Name != "tiny" {
		t.Fatalf("troubled pool should lead, got %q", got.Pools[0].Name)
	}
	if got.Pools[1].Counts.Total < got.Pools[2].Counts.Total {
		t.Fatalf("healthy pools should be largest first")
	}
}

func TestSummarizeNodePoolsUsesOnlyFreshSamples(t *testing.T) {
	now := time.Now()
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "ng"}
	nodes := []*corev1.Node{poolNode("fresh", labels), poolNode("stale", labels), poolNode("none", labels)}
	samples := []k8s.TopNodeMetrics{
		// 1 core of 2 allocatable, 1Gi of 4Gi.
		{Name: "fresh", CPU: 1_000_000_000, Memory: 1 << 30, ObservedAt: now.Add(-time.Minute)},
		{Name: "stale", CPU: 2_000_000_000, Memory: 4 << 30, ObservedAt: now.Add(-time.Hour)},
	}
	p := summarizeNodePools(nodes, samples, now).Pools[0]
	if p.CPUUsagePercent == nil || *p.CPUUsagePercent != 50 || *p.MemoryUsagePercent != 25 {
		t.Fatalf("usage should average fresh samples only: cpu=%v mem=%v", p.CPUUsagePercent, p.MemoryUsagePercent)
	}
	for _, n := range p.Nodes {
		if (n.CPUPercent != nil) != (n.Name == "fresh") {
			t.Fatalf("node %s: cpuPercent=%v", n.Name, n.CPUPercent)
		}
	}
}

func TestSummarizeNodePoolsVersionsAndTypes(t *testing.T) {
	labels := func(t string) map[string]string {
		return map[string]string{"eks.amazonaws.com/nodegroup": "ng", "node.kubernetes.io/instance-type": t}
	}
	nodes := []*corev1.Node{
		poolNode("a", labels("m5.large"), kubelet("v1.35.2")),
		poolNode("b", labels("c5.large"), kubelet("v1.9.1")),
		poolNode("c", labels("r5.large"), kubelet("v1.35.4")),
		poolNode("d", labels("t3.large"), kubelet("v1.34.0")),
	}
	p := summarizeNodePools(nodes, nil, time.Now()).Pools[0]
	if fmt.Sprint(p.Versions) != "[1.9 1.34 1.35]" {
		t.Fatalf("versions should sort numerically: %v", p.Versions)
	}
	if p.InstanceTypeCount != 4 || len(p.InstanceTypes) != dashboardMaxInstanceTypes {
		t.Fatalf("instance types: %v of %d", p.InstanceTypes, p.InstanceTypeCount)
	}
}

func BenchmarkSummarizeNodePools4000(b *testing.B) {
	now := time.Now()
	var nodes []*corev1.Node
	var samples []k8s.TopNodeMetrics
	for i := 0; i < 4000; i++ {
		name := fmt.Sprintf("node-%d", i)
		nodes = append(nodes, poolNode(name, map[string]string{"karpenter.sh/nodepool": fmt.Sprintf("pool-%d", i%40), "node.kubernetes.io/instance-type": fmt.Sprintf("m6a.%dxlarge", i%5)}))
		samples = append(samples, k8s.TopNodeMetrics{Name: name, CPU: 500_000_000, Memory: 1 << 30, ObservedAt: now})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		summarizeNodePools(nodes, samples, now)
	}
}
