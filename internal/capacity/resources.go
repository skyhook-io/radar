package capacity

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	resourcehelper "k8s.io/component-helpers/resource"
)

type ResourceAccounting struct {
	Allocatable       corev1.ResourceList
	ScheduledRequests corev1.ResourceList
	PendingRequests   corev1.ResourceList
	DaemonRequests    corev1.ResourceList
}

// effectiveResourcesOptions are the PodResourcesOptions behind Radar's
// requests and limits: status-aware, so a resize in progress counts what the
// kubelet holds as well as what the spec asks.
var effectiveResourcesOptions = resourcehelper.PodResourcesOptions{
	UseStatusResources: true,
	InPlacePodLevelResourcesVerticalScalingEnabled: true,
	UseDRANodeAllocatableResourceClaimStatus:       true,
}

func EffectivePodRequests(pod *corev1.Pod) corev1.ResourceList {
	if pod == nil {
		return nil
	}
	requests := resourcehelper.PodRequests(pod, effectiveResourcesOptions)
	pods := requests[corev1.ResourcePods]
	pods.Add(*resource.NewQuantity(1, resource.DecimalSI))
	requests[corev1.ResourcePods] = pods
	return requests
}

func AccountResources(nodes []*corev1.Node, pods []*corev1.Pod) ResourceAccounting {
	accounting := ResourceAccounting{
		Allocatable:       corev1.ResourceList{},
		ScheduledRequests: corev1.ResourceList{},
		PendingRequests:   corev1.ResourceList{},
		DaemonRequests:    corev1.ResourceList{},
	}
	for _, node := range nodes {
		if node != nil {
			addResources(accounting.Allocatable, node.Status.Allocatable)
		}
	}
	for _, pod := range pods {
		if pod == nil || isTerminal(pod) {
			continue
		}
		if pod.Spec.NodeName == "" && pod.DeletionTimestamp != nil {
			continue
		}
		requests := EffectivePodRequests(pod)
		if pod.Spec.NodeName == "" {
			if isCapacityPendingPod(pod) {
				addResources(accounting.PendingRequests, requests)
			}
			continue
		}
		addResources(accounting.ScheduledRequests, requests)
		if isDaemonSetPod(pod) {
			addResources(accounting.DaemonRequests, requests)
		}
	}
	return accounting
}

// AccountNodeScheduledRequests sums effective scheduled Pod requests and counts
// how many non-terminal Pods bound to nodeName request each resource in a single
// pass, sharing AccountResources's exact inclusion rules and EffectivePodRequests.
func AccountNodeScheduledRequests(nodeName string, pods []*corev1.Pod) (corev1.ResourceList, map[string]int) {
	scheduled := corev1.ResourceList{}
	requestingPods := map[string]int{}
	if nodeName == "" {
		return scheduled, requestingPods
	}
	for _, pod := range pods {
		if pod == nil || isTerminal(pod) || pod.Spec.NodeName != nodeName {
			continue
		}
		requests := EffectivePodRequests(pod)
		addResources(scheduled, requests)
		for name, qty := range requests {
			if qty.Sign() > 0 {
				requestingPods[string(name)]++
			}
		}
	}
	return scheduled, requestingPods
}

// NodeScheduled is the non-terminal Pods bound to one Node: how many, what
// they request, and their limits.
type NodeScheduled struct {
	CPU    resource.Quantity
	Memory resource.Quantity
	Pods   int
	// CPULimit and MemoryLimit add up each Pod's effective limits, the way
	// PodLimits works them out with EffectivePodRequests' options. A Pod
	// with no limit on a resource adds what its containers do declare and
	// is counted in CPUUnlimited or MemoryUnlimited, so the sum is never
	// read as a ceiling it isn't.
	CPULimit        resource.Quantity
	MemoryLimit     resource.Quantity
	CPUUnlimited    int
	MemoryUnlimited int
}

// AccountScheduledByNode is AccountNodeScheduledRequests for every Node at once,
// CPU and memory only, in a single pass over pods. A Node with no such Pod has
// no entry.
func AccountScheduledByNode(pods []*corev1.Pod) map[string]*NodeScheduled {
	return scheduledByNode(pods, true)
}

// CountScheduledByNode is AccountScheduledByNode's Pod counts alone, without
// the cost of working out each Pod's requests: CPU and Memory stay zero.
func CountScheduledByNode(pods []*corev1.Pod) map[string]*NodeScheduled {
	return scheduledByNode(pods, false)
}

func scheduledByNode(pods []*corev1.Pod, withRequests bool) map[string]*NodeScheduled {
	byNode := map[string]*NodeScheduled{}
	for _, pod := range pods {
		if pod == nil || isTerminal(pod) || pod.Spec.NodeName == "" {
			continue
		}
		node := byNode[pod.Spec.NodeName]
		if node == nil {
			node = &NodeScheduled{}
			byNode[pod.Spec.NodeName] = node
		}
		node.Pods++
		if !withRequests {
			continue
		}
		addPodLimits(node, pod)
		if requestsAreContainerSum(pod) {
			for i := range pod.Spec.Containers {
				requests := pod.Spec.Containers[i].Resources.Requests
				node.CPU.Add(requests[corev1.ResourceCPU])
				node.Memory.Add(requests[corev1.ResourceMemory])
			}
			continue
		}
		requests := EffectivePodRequests(pod)
		node.CPU.Add(requests[corev1.ResourceCPU])
		node.Memory.Add(requests[corev1.ResourceMemory])
	}
	return byNode
}

// addPodLimits adds pod's CPU and memory limits to node and counts it as
// unlimited for each resource it doesn't bound.
func addPodLimits(node *NodeScheduled, pod *corev1.Pod) {
	if limitsAreContainerSum(pod) {
		for i := range pod.Spec.Containers {
			limits := pod.Spec.Containers[i].Resources.Limits
			node.CPULimit.Add(limits[corev1.ResourceCPU])
			node.MemoryLimit.Add(limits[corev1.ResourceMemory])
		}
	} else {
		limits := resourcehelper.PodLimits(pod, effectiveResourcesOptions)
		node.CPULimit.Add(limits[corev1.ResourceCPU])
		node.MemoryLimit.Add(limits[corev1.ResourceMemory])
	}
	if podUnlimited(pod, corev1.ResourceCPU) {
		node.CPUUnlimited++
	}
	if podUnlimited(pod, corev1.ResourceMemory) {
		node.MemoryUnlimited++
	}
}

// podUnlimited reports whether pod declares no bound on name: no Pod-level
// limit, and some container, init containers included, without one. A limit of
// zero bounds nothing: the kubelet treats it as unset.
func podUnlimited(pod *corev1.Pod, name corev1.ResourceName) bool {
	bounds := func(limits corev1.ResourceList) bool {
		limit := limits[name]
		return !limit.IsZero()
	}
	if pod.Spec.Resources != nil && bounds(pod.Spec.Resources.Limits) {
		return false
	}
	for i := range pod.Spec.Containers {
		if !bounds(pod.Spec.Containers[i].Resources.Limits) {
			return true
		}
	}
	for i := range pod.Spec.InitContainers {
		if !bounds(pod.Spec.InitContainers[i].Resources.Limits) {
			return true
		}
	}
	return false
}

// limitsAreContainerSum is requestsAreContainerSum for limits: false when
// PodLimits could give anything but the containers' spec limits added up.
func limitsAreContainerSum(pod *corev1.Pod) bool {
	if len(pod.Spec.InitContainers) > 0 || pod.Spec.Resources != nil || pod.Spec.Overhead != nil ||
		pod.Status.Resources != nil || len(pod.Status.NodeAllocatableResourceClaimStatuses) > 0 {
		return false
	}
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == corev1.PodResizePending {
			return false
		}
	}
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		if status.Resources == nil {
			continue
		}
		var spec corev1.ResourceList
		for j := range pod.Spec.Containers {
			if pod.Spec.Containers[j].Name == status.Name {
				spec = pod.Spec.Containers[j].Resources.Limits
				break
			}
		}
		if exceedsRequests(status.Resources.Limits, spec) {
			return false
		}
	}
	return true
}

// requestsAreContainerSum reports whether EffectivePodRequests' CPU and memory
// are just the containers' spec requests added up, which most Pods' are.
// EffectivePodRequests builds several maps per Pod, too much garbage to make for
// every Pod of a large cluster on each poll. False only means "use it".
func requestsAreContainerSum(pod *corev1.Pod) bool {
	if len(pod.Spec.InitContainers) > 0 || pod.Spec.Resources != nil || pod.Spec.Overhead != nil ||
		pod.Status.Resources != nil || pod.Status.AllocatedResources != nil ||
		len(pod.Status.NodeAllocatableResourceClaimStatuses) > 0 {
		return false
	}
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == corev1.PodResizePending {
			return false
		}
	}
	for i := range pod.Status.ContainerStatuses {
		status := &pod.Status.ContainerStatuses[i]
		if status.AllocatedResources == nil && status.Resources == nil {
			continue
		}
		var spec corev1.ResourceList
		for j := range pod.Spec.Containers {
			if pod.Spec.Containers[j].Name == status.Name {
				spec = pod.Spec.Containers[j].Resources.Requests
				break
			}
		}
		if exceedsRequests(status.AllocatedResources, spec) || status.Resources != nil && exceedsRequests(status.Resources.Requests, spec) {
			return false
		}
	}
	return true
}

func exceedsRequests(observed, spec corev1.ResourceList) bool {
	for _, name := range [...]corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		quantity := observed[name]
		if quantity.Cmp(spec[name]) > 0 {
			return true
		}
	}
	return false
}

// negativePriorityScheduledRequests sums the effective requests of the bound,
// non-terminal pods with spec.priority < 0 — the SUBSET of
// AccountResources.ScheduledRequests that names potential preemption victims. It
// applies the identical inclusion rules (skip nil, terminal, and unscheduled
// pods), so the result is always a per-resource subset of ScheduledRequests. It
// is a measured priority fact, never an intent claim about overprovisioning.
func negativePriorityScheduledRequests(pods []*corev1.Pod) corev1.ResourceList {
	requests := corev1.ResourceList{}
	for _, pod := range pods {
		if pod == nil || isTerminal(pod) {
			continue
		}
		if pod.Spec.NodeName == "" {
			continue
		}
		if pod.Spec.Priority == nil || *pod.Spec.Priority >= 0 {
			continue
		}
		addResources(requests, EffectivePodRequests(pod))
	}
	return requests
}

func isTerminal(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func isDaemonSetPod(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "DaemonSet" {
		return false
	}
	return schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).Group == "apps"
}

func isSchedulingGatedPod(pod *corev1.Pod) bool {
	return pod != nil && len(pod.Spec.SchedulingGates) > 0
}

func addResources(total, resources corev1.ResourceList) {
	for name, quantity := range resources {
		current := total[name]
		current.Add(quantity)
		total[name] = current
	}
}
