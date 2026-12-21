package server

import (
	"net/http"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// MachineCPUStatus says whether MachineCPUs holds a count.
type MachineCPUStatus string

const (
	// MachineCPUsOK: Millis holds the count.
	MachineCPUsOK MachineCPUStatus = "ok"
	// MachineCPUsNotSynced: Radar is allowed to read what the count needs but
	// hasn't finished loading it. Ask again later.
	MachineCPUsNotSynced MachineCPUStatus = "not_synced"
	// MachineCPUsDenied: the caller or Radar's own service account may not
	// list nodes.
	MachineCPUsDenied MachineCPUStatus = "denied"
	// MachineCPUsUncountable: the nodes were read but the count can't be made
	// from them; Reason says why.
	MachineCPUsUncountable MachineCPUStatus = "uncountable"
)

// Reasons sent with every status but ok.
const (
	reasonCallerNodeReadDenied = "node_read_denied"
	reasonRadarNodeReadDenied  = "radar_node_read_denied"
	reasonNodesSyncing         = "nodes_syncing"
	reasonNodeSyncFailed       = "node_sync_failed"
	reasonNodeCapacityMissing  = "node_capacity_missing"
	reasonPodReadDenied        = "pod_read_denied"
	reasonPodPermissionUnknown = "pod_permission_unchecked"
	reasonPodsSyncing          = "pods_syncing"
)

// MachineCPUs is the size of the cluster for vCPU counting: node
// status.capacity.cpu in millicores, summed over every node except those
// tainted node-role.kubernetes.io/control-plane or /master with effect
// NoSchedule or NoExecute. When that would leave out every node, all count.
//
//   - EKS Fargate nodes count their capacity.
//   - Virtual-kubelet nodes count the CPU requests of the pods scheduled on
//     them, which needs a cluster-wide pod read.
//   - vCluster stand-in nodes (and host nodes mirrored into a vCluster) are
//     not in Millis. They go in VClusterStandInMillis, with their names in
//     HostNodes, so whoever totals a fleet can count the host instead when it
//     reads that host too.
//
// Millis, VClusterStandInMillis and Machines are set only with status ok, so
// a cluster that can't be counted is never sent as 0.
type MachineCPUs struct {
	Status MachineCPUStatus `json:"status"`
	// Reason is set with every status but ok.
	Reason string `json:"reason,omitempty"`
	// NodeReadAllowed is false when the caller or Radar's service account may
	// not list nodes.
	NodeReadAllowed bool `json:"nodeReadAllowed"`
	// Millis is the count over real machines, Fargate and virtual-kubelet
	// nodes, in millicores.
	Millis *int64 `json:"millis,omitempty"`
	// VClusterStandInMillis is the capacity of vCluster stand-in and mirrored
	// host nodes, in millicores, kept out of Millis.
	VClusterStandInMillis *int64 `json:"vClusterStandInMillis,omitempty"`
	// Machines is how many nodes were summed into Millis.
	Machines *int `json:"machines,omitempty"`
	// IsVCluster is true when any node carries a vCluster stand-in or
	// mirrored-node label.
	IsVCluster bool `json:"isVCluster"`
	// HostNodes names the vCluster stand-in and mirrored nodes. They carry
	// the name of the host node they stand for.
	HostNodes []string `json:"hostNodes,omitempty"`
}

// vClusterFakeNodeLabel marks the stand-in nodes vCluster creates inside a
// virtual cluster, one per host node its pods run on.
const vClusterFakeNodeLabel = "vcluster.loft.sh/fake-node"

// vClusterSyncedNodeLabel marks host nodes vCluster mirrors into a virtual
// cluster when real-node sync is on. Private nodes joined straight to a
// virtual cluster never carry it, so they count as real machines.
const vClusterSyncedNodeLabel = "vcluster.loft.sh/managed-by"

// controlPlaneTaintKeys: a node with a NoSchedule or NoExecute taint on either
// key is a dedicated control plane and is not counted (PreferNoSchedule still
// lets workloads run there). The label alone doesn't skip a
// node: an untainted control plane runs workloads.
var controlPlaneTaintKeys = []string{
	"node-role.kubernetes.io/control-plane",
	"node-role.kubernetes.io/master",
}

// Virtual-kubelet nodes (Azure virtual nodes, Admiralty, Liqo, Interlink and
// others) report a made-up capacity. The virtual-kubelet library labels them
// type=virtual-kubelet and taints them virtual-kubelet.io/provider.
const (
	virtualKubeletTypeLabel = "type"
	virtualKubeletTypeValue = "virtual-kubelet"
	virtualKubeletTaintKey  = "virtual-kubelet.io/provider"
)

func isControlPlaneTainted(node *corev1.Node) bool {
	for _, taint := range node.Spec.Taints {
		if slices.Contains(controlPlaneTaintKeys, taint.Key) &&
			(taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute) {
			return true
		}
	}
	return false
}

func isVirtualKubelet(node *corev1.Node) bool {
	if node.Labels[virtualKubeletTypeLabel] == virtualKubeletTypeValue {
		return true
	}
	for _, taint := range node.Spec.Taints {
		if taint.Key == virtualKubeletTaintKey {
			return true
		}
	}
	return false
}

func isVClusterStandIn(node *corev1.Node) bool {
	_, fake := node.Labels[vClusterFakeNodeLabel]
	_, synced := node.Labels[vClusterSyncedNodeLabel]
	return fake || synced
}

// clusterPods is what the count gets for virtual-kubelet nodes: every pod in
// the cluster, or why they can't be read.
type clusterPods struct {
	pods   []*corev1.Pod
	status MachineCPUStatus // ok, or why pods are missing
	reason string
}

func uncounted(status MachineCPUStatus, reason string, nodeReadAllowed bool) MachineCPUs {
	return MachineCPUs{Status: status, Reason: reason, NodeReadAllowed: nodeReadAllowed}
}

// countMachineCPUs applies the counting rule to a complete node list. pods is
// called only when a virtual-kubelet node is present.
func countMachineCPUs(nodes []*corev1.Node, pods func() clusterPods) MachineCPUs {
	var millis, standInMillis int64
	machines := 0
	isVCluster := false
	var hostNodes, virtualNodes []string
	// Skipping the control plane must leave something counted: when every
	// node is tainted, every node counts.
	skipControlPlane := slices.ContainsFunc(nodes, func(n *corev1.Node) bool { return n != nil && !isControlPlaneTainted(n) })
	for _, node := range nodes {
		if node == nil {
			continue
		}
		standIn := isVClusterStandIn(node)
		isVCluster = isVCluster || standIn
		if skipControlPlane && isControlPlaneTainted(node) {
			continue
		}
		if isVirtualKubelet(node) && !standIn {
			virtualNodes = append(virtualNodes, node.Name)
			machines++
			continue
		}
		cpu, reported := node.Status.Capacity[corev1.ResourceCPU]
		if !reported {
			return uncounted(MachineCPUsUncountable, reasonNodeCapacityMissing, true)
		}
		if standIn {
			hostNodes = append(hostNodes, node.Name)
			standInMillis += cpu.MilliValue()
			continue
		}
		machines++
		millis += cpu.MilliValue()
	}
	if len(virtualNodes) > 0 {
		cp := pods()
		if cp.status != MachineCPUsOK {
			return uncounted(cp.status, cp.reason, true)
		}
		millis += podRequestMillisOn(cp.pods, virtualNodes)
	}
	slices.Sort(hostNodes)
	hostNodes = slices.Compact(hostNodes)
	return MachineCPUs{
		Status:                MachineCPUsOK,
		NodeReadAllowed:       true,
		Millis:                &millis,
		VClusterStandInMillis: &standInMillis,
		Machines:              &machines,
		IsVCluster:            isVCluster,
		HostNodes:             hostNodes,
	}
}

// podRequestMillisOn sums the CPU requests of the pods that hold a place on
// the named nodes: scheduled there and not finished.
func podRequestMillisOn(pods []*corev1.Pod, nodeNames []string) int64 {
	var millis int64
	for _, pod := range pods {
		if pod == nil || !slices.Contains(nodeNames, pod.Spec.NodeName) {
			continue
		}
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		requests := capacity.EffectivePodRequests(pod)
		millis += requests.Cpu().MilliValue()
	}
	return millis
}

// machineCPUsFor counts the cluster r is bound to. In remote cluster mode
// that is the cluster Radar reads, not the one it runs in: the connection's
// cache and clients are built from the target's kubeconfig.
func (s *Server) machineCPUsFor(r *http.Request, cache *k8s.ResourceCache) MachineCPUs {
	if !s.canRead(r, "", "nodes", "", "list") {
		return uncounted(MachineCPUsDenied, reasonCallerNodeReadDenied, false)
	}
	if cache.Nodes() == nil {
		return uncounted(MachineCPUsDenied, reasonRadarNodeReadDenied, false)
	}
	switch cache.KindReadinessFor(k8score.Nodes) {
	case k8s.KindReady:
	case k8s.KindFailed:
		return uncounted(MachineCPUsNotSynced, reasonNodeSyncFailed, true)
	default:
		return uncounted(MachineCPUsNotSynced, reasonNodesSyncing, true)
	}
	nodes, err := cache.Nodes().List(labels.Everything())
	if err != nil {
		return uncounted(MachineCPUsNotSynced, reasonNodesSyncing, true)
	}
	return countMachineCPUs(nodes, func() clusterPods { return s.clusterPodsFor(r, cache) })
}

// clusterPodsFor returns every pod in the cluster when both the caller and
// Radar's cache can read them all. A partial pod read would undercount a
// virtual-kubelet node, so it makes the cluster uncountable.
func (s *Server) clusterPodsFor(r *http.Request, cache *k8s.ResourceCache) clusterPods {
	allowed, decided := s.canReadDecision(r, "", "pods", "", "list")
	if !decided {
		return clusterPods{status: MachineCPUsNotSynced, reason: reasonPodPermissionUnknown}
	}
	if !allowed || cache.Pods() == nil {
		return clusterPods{status: MachineCPUsUncountable, reason: reasonPodReadDenied}
	}
	read := cache.AssessKindRead(k8score.Pods, nil)
	if !read.AllNamespaces {
		return clusterPods{status: MachineCPUsUncountable, reason: reasonPodReadDenied}
	}
	if !read.Complete {
		return clusterPods{status: MachineCPUsNotSynced, reason: reasonPodsSyncing}
	}
	pods, err := cache.Pods().List(labels.Everything())
	if err != nil {
		return clusterPods{status: MachineCPUsNotSynced, reason: reasonPodsSyncing}
	}
	return clusterPods{pods: pods, status: MachineCPUsOK}
}
