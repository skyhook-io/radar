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

func EffectivePodRequests(pod *corev1.Pod) corev1.ResourceList {
	if pod == nil {
		return nil
	}
	requests := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{
		UseStatusResources: true,
		InPlacePodLevelResourcesVerticalScalingEnabled: true,
		UseDRANodeAllocatableResourceClaimStatus:       true,
	})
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

// NodeScheduled is what the non-terminal Pods bound to one Node request.
type NodeScheduled struct {
	CPU    resource.Quantity
	Memory resource.Quantity
	Pods   int
}

// AccountScheduledByNode is AccountNodeScheduledRequests for every Node at once,
// CPU and memory only, in a single pass over pods.
func AccountScheduledByNode(pods []*corev1.Pod) map[string]*NodeScheduled {
	return scheduledByNode(pods, true)
}

// CountScheduledByNode is AccountScheduledByNode's Pod counts alone, without
// the cost of working out each Pod's requests.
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
		if withRequests {
			requests := EffectivePodRequests(pod)
			node.CPU.Add(requests[corev1.ResourceCPU])
			node.Memory.Add(requests[corev1.ResourceMemory])
		}
	}
	return byNode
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
