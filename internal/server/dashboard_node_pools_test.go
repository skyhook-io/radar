package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
	for _, want := range []string{"general", "system", "control-plane", dashboardOtherNodes} {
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

func TestSummarizeNodePoolsCountsMissingSamples(t *testing.T) {
	now := time.Now()
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "ng"}
	nodes := []*corev1.Node{poolNode("sampled", labels), poolNode("missing", labels)}
	// 1 core of 2 allocatable, 1Gi of 4Gi.
	samples := map[string]nodeUsage{"sampled": {cpuMillis: 1000, memBytes: 1 << 30}}
	p := summarizeNodePools(nodes, samples, now).Pools[0]
	// A Ready, established node without a sample is counted as missing; the
	// pool's usage is still the reporting node's, over the whole pool.
	if p.CPUUsageMillis == nil || *p.CPUUsageMillis != 1000 || *p.CPUUsagePercent != 25 || *p.MemoryUsagePercent != 12.5 {
		t.Fatalf("pool usage = cpu %v (%v%%) mem %v%%, want 1000m, 25%%, 12.5%%", p.CPUUsageMillis, p.CPUUsagePercent, p.MemoryUsagePercent)
	}
	if p.UsageMissingNodes != 1 || p.UsageUnreportedNodes != 0 {
		t.Fatalf("missing=%d unreported=%d, want 1/0", p.UsageMissingNodes, p.UsageUnreportedNodes)
	}
	// No samples at all is metrics-server missing, not every node missing one.
	if none := summarizeNodePools(nodes, nil, now).Pools[0]; none.UsageMissingNodes != 0 || none.CPUUsageMillis != nil {
		t.Fatalf("without metrics-server: missing=%d usage=%v, want 0/nil", none.UsageMissingNodes, none.CPUUsageMillis)
	}
	full := summarizeNodePools(nodes[:1], samples, now).Pools[0]
	if full.CPUUsagePercent == nil || *full.CPUUsagePercent != 50 || *full.MemoryUsagePercent != 25 {
		t.Fatalf("a fully sampled pool should report usage: cpu=%v mem=%v", full.CPUUsagePercent, full.MemoryUsagePercent)
	}
	for _, n := range p.Nodes {
		if (n.CPUPercent != nil) != (n.Name == "sampled") {
			t.Fatalf("node %s: cpuPercent=%v", n.Name, n.CPUPercent)
		}
	}
}

func TestSummarizeNodePoolsLeavesOutNodesThatOweNoSample(t *testing.T) {
	now := time.Now()
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "ng"}
	joined := func(n *corev1.Node) { n.CreationTimestamp = metav1.NewTime(now.Add(-30 * time.Second)) }
	nodes := []*corev1.Node{poolNode("sampled", labels), poolNode("down", labels, notReady), poolNode("new", labels, joined)}
	samples := map[string]nodeUsage{"sampled": {cpuMillis: 1500, memBytes: 3 << 30}}
	p := summarizeNodePools(nodes, samples, now).Pools[0]
	if p.CPUUsageMillis == nil || *p.CPUUsageMillis != 1500 || *p.MemoryUsageMiB != 3*1024 {
		t.Fatalf("usage should sum the reporting node: cpu=%v mem=%v", p.CPUUsageMillis, p.MemoryUsageMiB)
	}
	// Shown against the whole pool's allocatable, as the cluster figure is.
	if *p.CPUUsagePercent != 25 || *p.MemoryUsagePercent != 25 {
		t.Fatalf("share should be over all three nodes' allocatable: cpu=%v mem=%v", *p.CPUUsagePercent, *p.MemoryUsagePercent)
	}
	if p.UsageUnreportedNodes != 2 {
		t.Fatalf("usageUnreportedNodes = %d, want 2", p.UsageUnreportedNodes)
	}
	if none := summarizeNodePools(nodes[1:], samples, now).Pools[0]; none.CPUUsageMillis != nil {
		t.Fatalf("a pool with no reporting node has no usage, got %v", *none.CPUUsageMillis)
	}
}

// The pools split the very samples the cluster figure sums, so their usage
// adds up to it.
func TestSummarizeNodePoolsUsageAddsUpToTheCluster(t *testing.T) {
	now := time.Now()
	nodes := []*corev1.Node{
		poolNode("a1", map[string]string{"eks.amazonaws.com/nodegroup": "a"}),
		poolNode("a2", map[string]string{"eks.amazonaws.com/nodegroup": "a"}, notReady),
		poolNode("b1", map[string]string{"eks.amazonaws.com/nodegroup": "b"}),
	}
	samples := map[string]nodeUsage{"a1": {cpuMillis: 300, memBytes: 1 << 30}, "b1": {cpuMillis: 700, memBytes: 2 << 30}, "gone": {cpuMillis: 9000}}
	cluster := sumNodeUsage(nodes, samples, now)
	if !cluster.ok || cluster.unreported != 1 {
		t.Fatalf("cluster = %+v, want ok with one unreported node", cluster)
	}
	var cpu, memMiB int64
	unreported := 0
	for _, p := range summarizeNodePools(nodes, samples, now).Pools {
		cpu += *p.CPUUsageMillis
		memMiB += *p.MemoryUsageMiB
		unreported += p.UsageUnreportedNodes
	}
	if cpu != cluster.cpuMillis || memMiB != cluster.memBytes/bytesPerMiB || unreported != cluster.unreported {
		t.Fatalf("pools sum to cpu=%d mem=%dMiB unreported=%d, cluster has %d/%dMiB/%d", cpu, memMiB, unreported, cluster.cpuMillis, cluster.memBytes/bytesPerMiB, cluster.unreported)
	}
}

func TestSummarizeNodePoolsSumsMixedNodeSizes(t *testing.T) {
	now := time.Now()
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "ng"}
	big := func(n *corev1.Node) {
		n.Status.Allocatable[corev1.ResourceCPU] = resource.MustParse("8")
		n.Status.Allocatable[corev1.ResourceMemory] = resource.MustParse("16Gi")
	}
	nodes := []*corev1.Node{poolNode("small", labels), poolNode("big", labels, big)}
	samples := map[string]nodeUsage{
		// 1 of 2 cores and 1 of 8: the pool uses 2 of 10, not the mean of 50% and 12.5%.
		"small": {cpuMillis: 1000, memBytes: 1 << 30},
		"big":   {cpuMillis: 1000, memBytes: 1 << 30},
	}
	p := summarizeNodePools(nodes, samples, now).Pools[0]
	if p.CPUAllocatableMillis != 10_000 || p.MemoryAllocatableMiB != 20*1024 {
		t.Fatalf("allocatable should sum every node: cpu=%d mem=%d", p.CPUAllocatableMillis, p.MemoryAllocatableMiB)
	}
	if p.CPUUsageMillis == nil || *p.CPUUsageMillis != 2_000 || *p.MemoryUsageMiB != 2*1024 {
		t.Fatalf("usage should sum sampled nodes: cpu=%v mem=%v", p.CPUUsageMillis, p.MemoryUsageMiB)
	}
	if *p.CPUUsagePercent != 20 || *p.MemoryUsagePercent != 10 {
		t.Fatalf("share should be usage over the pool's allocatable: cpu=%v mem=%v", *p.CPUUsagePercent, *p.MemoryUsagePercent)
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
	samples := map[string]nodeUsage{}
	for i := 0; i < 4000; i++ {
		name := fmt.Sprintf("node-%d", i)
		nodes = append(nodes, poolNode(name, map[string]string{"karpenter.sh/nodepool": fmt.Sprintf("pool-%d", i%40), "node.kubernetes.io/instance-type": fmt.Sprintf("m6a.%dxlarge", i%5)}))
		samples[name] = nodeUsage{cpuMillis: 500, memBytes: 1 << 30}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		summarizeNodePools(nodes, samples, now)
	}
}

func TestSummarizeNodePoolsCountsEachUnhealthyNodeOnce(t *testing.T) {
	var nodes []*corev1.Node
	// More healthy pools than the cap, so the troubled ones compete for places.
	for i := 0; i < dashboardMaxPools+2; i++ {
		nodes = append(nodes, poolNode(fmt.Sprintf("ok-%d", i), map[string]string{"eks.amazonaws.com/nodegroup": fmt.Sprintf("ok-%02d", i)}))
	}
	ng := map[string]string{"eks.amazonaws.com/nodegroup": "sick"}
	nodes = append(nodes,
		poolNode("down-and-pressured", ng, notReady, diskPressure),
		poolNode("pressured", ng, diskPressure),
		poolNode("fine", ng),
	)
	got := summarizeNodePools(nodes, nil, time.Now())
	if got.Unhealthy != 2 {
		t.Fatalf("unhealthy = %d, want 2 (a NotReady node under pressure counts once)", got.Unhealthy)
	}
	if got.Pools[0].Name != "sick" || got.Pools[0].Unhealthy != 2 {
		t.Fatalf("troubled pool first with unhealthy=2, got %+v", got.Pools[0])
	}
}

func TestSummarizeNodePoolsCountsUnhealthyBeyondTheCap(t *testing.T) {
	var nodes []*corev1.Node
	for i := 0; i < dashboardMaxPools+2; i++ {
		nodes = append(nodes, poolNode(fmt.Sprintf("down-%d", i), map[string]string{"eks.amazonaws.com/nodegroup": fmt.Sprintf("p-%02d", i)}, notReady))
	}
	got := summarizeNodePools(nodes, nil, time.Now())
	if len(got.Pools) != dashboardMaxPools || got.Unhealthy != dashboardMaxPools+2 {
		t.Fatalf("pools=%d unhealthy=%d, want %d and %d", len(got.Pools), got.Unhealthy, dashboardMaxPools, dashboardMaxPools+2)
	}
}

func TestSummarizeNodePoolsKeepsSameNamedPoolsApart(t *testing.T) {
	nodes := []*corev1.Node{
		poolNode("k", map[string]string{"karpenter.sh/nodepool": "default"}),
		poolNode("e", map[string]string{"eks.amazonaws.com/nodegroup": "default"}),
	}
	got := summarizeNodePools(nodes, nil, time.Now())
	ids := map[string]bool{}
	for _, p := range got.Pools {
		ids[p.ID] = true
		if p.Counts.Total != 1 {
			t.Fatalf("pool %s merged nodes: %+v", p.ID, p.Counts)
		}
	}
	if !ids["karpenter-nodepool/default"] || !ids["eks-nodegroup/default"] {
		t.Fatalf("want the Capacity group IDs, got %v", ids)
	}
}

func TestSummarizeNodePoolsEncodesUnlabeledPoolsWithEmptyLists(t *testing.T) {
	n := poolNode("bare", nil)
	n.Status.NodeInfo.KubeletVersion = ""
	got := summarizeNodePools([]*corev1.Node{n}, nil, time.Now())
	b, err := json.Marshal(got.Pools[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"instanceTypes":[]`) || !strings.Contains(string(b), `"versions":[]`) {
		t.Fatalf("lists must encode as [], got %s", b)
	}
}

func TestCountDeploymentByDesiredReplicas(t *testing.T) {
	replicas := func(n int32) *int32 { return &n }
	for _, tc := range []struct {
		name                             string
		desired                          *int32
		status, available                int32
		wantAvail, wantUnavail, wantZero int
	}{
		{"scaled to zero", replicas(0), 0, 0, 0, 0, 1},
		{"blocked before its first pod", replicas(3), 0, 0, 0, 1, 0},
		{"quota let it create one of three", replicas(3), 1, 1, 0, 1, 0},
		{"default of one replica, none yet", nil, 0, 0, 0, 1, 0},
		{"all available", replicas(2), 2, 2, 1, 0, 0},
		{"surging during a rollout", replicas(2), 3, 2, 1, 0, 0},
		{"some unavailable", replicas(2), 2, 1, 0, 1, 0},
		{"scaling down to zero, pods still terminating", replicas(0), 1, 1, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c ResourceCount
			countDeployment(&c, &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: tc.desired}, Status: appsv1.DeploymentStatus{Replicas: tc.status, AvailableReplicas: tc.available}})
			if c.Available != tc.wantAvail || c.Unavailable != tc.wantUnavail || c.ScaledToZero != tc.wantZero {
				t.Errorf("available=%d unavailable=%d scaledToZero=%d, want %d/%d/%d", c.Available, c.Unavailable, c.ScaledToZero, tc.wantAvail, tc.wantUnavail, tc.wantZero)
			}
		})
	}
}

func TestSumNodeUsage(t *testing.T) {
	now := time.Now()
	nodes := []*corev1.Node{poolNode("a", nil), poolNode("b", nil)}
	got := sumNodeUsage(nodes, map[string]nodeUsage{"a": {cpuMillis: 100}, "b": {cpuMillis: 200}, "gone": {cpuMillis: 900}}, now)
	if !got.ok || got.cpuMillis != 300 {
		t.Errorf("cpu=%d ok=%v, want 300 true: only the listed nodes count", got.cpuMillis, got.ok)
	}
	// A Ready node without a sample is counted missing; it doesn't hide the
	// usage of the nodes that reported.
	if got := sumNodeUsage(nodes, map[string]nodeUsage{"a": {cpuMillis: 100}}, now); !got.ok || got.cpuMillis != 100 || got.missing != 1 || got.unreported != 0 {
		t.Errorf("got %+v, want ok, 100m, one missing", got)
	}
	if got := sumNodeUsage(nil, nil, now); got.ok {
		t.Error("no samples, want ok=false")
	}
}

// metrics-server never reports a NotReady node and has no sample for one that
// joined since its last scrape; neither may hide the cluster's usage.
func TestSumNodeUsageLeavesOutNodesThatOweNoSample(t *testing.T) {
	now := time.Now()
	at := func(age time.Duration) poolNodeOpt {
		return func(n *corev1.Node) { n.CreationTimestamp = metav1.NewTime(now.Add(-age)) }
	}
	sample := map[string]nodeUsage{"up": {cpuMillis: 100, memBytes: 1 << 20}}
	for _, tc := range []struct {
		name                        string
		other                       *corev1.Node
		wantUnreported, wantMissing int
	}{
		{"not ready", poolNode("other", nil, notReady), 1, 0},
		{"no ready condition", poolNode("other", nil, func(n *corev1.Node) { n.Status.Conditions = nil }), 1, 0},
		{"joined a minute ago", poolNode("other", nil, at(time.Minute)), 1, 0},
		{"joined ten minutes ago", poolNode("other", nil, at(10*time.Minute)), 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sumNodeUsage([]*corev1.Node{poolNode("up", nil, at(time.Hour)), tc.other}, sample, now)
			if !got.ok || got.unreported != tc.wantUnreported || got.missing != tc.wantMissing {
				t.Fatalf("ok=%v unreported=%d missing=%d, want true/%d/%d", got.ok, got.unreported, got.missing, tc.wantUnreported, tc.wantMissing)
			}
			if got.cpuMillis != 100 {
				t.Fatalf("cpu=%d, want only the reporting node's 100", got.cpuMillis)
			}
		})
	}
	// An old node that has only just become Ready again owes no sample yet.
	readyAt := func(age time.Duration) poolNodeOpt {
		return func(n *corev1.Node) {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(now.Add(-age))}}
		}
	}
	if got := nodeOwesUsageSample(poolNode("recovered", nil, at(time.Hour), readyAt(30*time.Second)), now); got {
		t.Error("node Ready again 30s ago owes a sample, want not yet")
	}
	if got := nodeOwesUsageSample(poolNode("steady", nil, at(time.Hour), readyAt(10*time.Minute)), now); !got {
		t.Error("node Ready for 10m owes no sample, want owed")
	}
	if got := sumNodeUsage([]*corev1.Node{poolNode("down", nil, notReady)}, sample, now); got.ok {
		t.Error("no node reported, want ok=false")
	}
	// A NotReady node that still has a sample counts toward usage.
	if got := sumNodeUsage([]*corev1.Node{poolNode("up", nil, notReady)}, sample, now); !got.ok || got.cpuMillis != 100 || got.unreported != 0 {
		t.Errorf("sampled NotReady node: %+v, want counted", got)
	}
}

func TestCountStatefulSetByDesiredReplicas(t *testing.T) {
	replicas := func(n int32) *int32 { return &n }
	for _, tc := range []struct {
		name                              string
		desired                           *int32
		ready                             int32
		wantTotal, wantReady, wantUnready int
	}{
		{"scaled to zero", replicas(0), 0, 0, 0, 0},
		{"blocked before its first pod", replicas(3), 0, 1, 0, 1},
		{"quota let it create one of three", replicas(3), 1, 1, 0, 1},
		{"all ready", replicas(3), 3, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c WorkloadCount
			countStatefulSet(&c, &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: tc.desired}, Status: appsv1.StatefulSetStatus{Replicas: tc.ready, ReadyReplicas: tc.ready}})
			if c.Total != tc.wantTotal || c.Ready != tc.wantReady || c.Unready != tc.wantUnready {
				t.Errorf("total=%d ready=%d unready=%d, want %d/%d/%d", c.Total, c.Ready, c.Unready, tc.wantTotal, tc.wantReady, tc.wantUnready)
			}
		})
	}
}

func TestDashboardPoolFallbacks(t *testing.T) {
	for _, tc := range []struct {
		labels     map[string]string
		wantName   string
		wantSource DashboardPoolSource
	}{
		{map[string]string{"karpenter.sh/nodepool": "general"}, "general", poolSourceLabel},
		{map[string]string{"agentpool": "agents"}, "agents", poolSourceLabel},
		{map[string]string{"node-role.kubernetes.io/control-plane": "", "node.kubernetes.io/instance-type": "m5.large"}, "control-plane", poolSourceRole},
		{map[string]string{"node-role.kubernetes.io/master": ""}, "control-plane", poolSourceRole},
		{map[string]string{"node-role.kubernetes.io/worker": "true", "node.kubernetes.io/instance-type": "m5.large"}, "worker", poolSourceRole},
		{map[string]string{"node-role.kubernetes.io/worker": "", "node-role.kubernetes.io/etcd": ""}, "etcd+worker", poolSourceRole},
		{map[string]string{"node.kubernetes.io/instance-type": "m5.large"}, "m5.large", poolSourceMachineType},
		{map[string]string{"beta.kubernetes.io/instance-type": "n2-standard-4"}, "n2-standard-4", poolSourceMachineType},
		{nil, dashboardOtherNodes, poolSourceNone},
	} {
		_, name, source, _ := dashboardPool(poolNode("n", tc.labels))
		if name != tc.wantName || source != tc.wantSource {
			t.Errorf("labels %v: got %q (%s), want %q (%s)", tc.labels, name, source, tc.wantName, tc.wantSource)
		}
	}
}

func TestSummarizeNodePoolsLabelSelector(t *testing.T) {
	const (
		nodepool     = "karpenter.sh/nodepool"
		nodegroup    = "eks.amazonaws.com/nodegroup"
		controlPlane = "node-role.kubernetes.io/control-plane"
		master       = "node-role.kubernetes.io/master"
		worker       = "node-role.kubernetes.io/worker"
		etcd         = "node-role.kubernetes.io/etcd"
		machine      = "node.kubernetes.io/instance-type"
		betaMachine  = "beta.kubernetes.io/instance-type"
	)
	for _, tc := range []struct {
		name  string
		nodes []map[string]string
		id    string
		want  string
	}{
		{"karpenter", []map[string]string{{nodepool: "general"}, {nodepool: "general"}, {nodepool: "gpu"}}, "karpenter-nodepool/general", nodepool + "=general"},
		{"cloud node group", []map[string]string{{nodegroup: "system"}, nil}, "eks-nodegroup/system", nodegroup + "=system"},
		{"extra pool label", []map[string]string{{"agentpool": "agents"}}, "agentpool=agents", "agentpool=agents"},
		{"a Karpenter node also carries the node group's label", []map[string]string{{nodepool: "general", nodegroup: "system"}, {nodegroup: "system"}}, "eks-nodegroup/system", ""},
		{"role with an empty value", []map[string]string{{controlPlane: ""}, {worker: ""}}, "role=control-plane", controlPlane + "="},
		{"both control plane labels", []map[string]string{{controlPlane: "", master: ""}, {controlPlane: "", master: ""}}, "role=control-plane", controlPlane + "="},
		{"old and new control plane labels", []map[string]string{{controlPlane: ""}, {master: ""}}, "role=control-plane", ""},
		{"single role", []map[string]string{{worker: "true"}, {worker: "true"}, {worker: "", etcd: ""}}, "role=worker", worker + "=true"},
		{"role label also on a node with several roles", []map[string]string{{worker: ""}, {worker: "", etcd: ""}}, "role=worker", ""},
		{"several roles", []map[string]string{{etcd: "", worker: ""}}, "role=etcd+worker", ""},
		{"machine type", []map[string]string{{machine: "m5.large"}, {machine: "m5.large"}}, "machineType=m5.large", machine + "=m5.large"},
		{"machine type shared with a labeled pool", []map[string]string{{machine: "m5.large"}, {machine: "m5.large", nodegroup: "system"}}, "machineType=m5.large", ""},
		{"as many nodes carry the label as the pool has, but not the same ones", []map[string]string{{machine: "m5.large"}, {betaMachine: "m5.large"}, {machine: "m5.large", nodegroup: "system"}}, "machineType=m5.large", ""},
		{"no pool", []map[string]string{nil}, "other", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var nodes []*corev1.Node
			for i, labels := range tc.nodes {
				nodes = append(nodes, poolNode(fmt.Sprintf("n%d", i), labels))
			}
			for _, p := range summarizeNodePools(nodes, nil, time.Now()).Pools {
				if p.ID == tc.id {
					if p.LabelSelector != tc.want {
						t.Fatalf("labelSelector = %q, want %q", p.LabelSelector, tc.want)
					}
					return
				}
			}
			t.Fatalf("pool %q missing", tc.id)
		})
	}
}

func TestSummarizeNodePoolsSplitsUnlabeledNodes(t *testing.T) {
	// A kubeadm cluster: control plane by role, workers by machine type; a role
	// and a pool label with the same name stay apart.
	nodes := []*corev1.Node{
		poolNode("cp-1", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
		poolNode("w-1", map[string]string{"node.kubernetes.io/instance-type": "m5.large"}),
		poolNode("w-2", map[string]string{"node.kubernetes.io/instance-type": "m5.large"}),
		poolNode("w-3", map[string]string{"node.kubernetes.io/instance-type": "c5.2xlarge"}),
		poolNode("r-1", map[string]string{"node-role.kubernetes.io/worker": ""}),
		poolNode("l-1", map[string]string{"agentpool": "worker"}),
	}
	got := map[string]int{}
	for _, p := range summarizeNodePools(nodes, nil, time.Now()).Pools {
		got[string(p.Source)+":"+p.Name] = p.Counts.Total
	}
	want := map[string]int{"role:control-plane": 1, "machineType:m5.large": 2, "machineType:c5.2xlarge": 1, "role:worker": 1, "label:worker": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("pools = %v, want %v", got, want)
	}
}
