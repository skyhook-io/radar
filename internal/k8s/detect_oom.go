package k8s

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/skyhook-io/radar/pkg/health"
)

type oomLimitDiscrepancy struct {
	containerName string
	replicaSet    string
	templateLimit resource.Quantity
	podSpecLimit  resource.Quantity
	observedLimit resource.Quantity
	limitSource   string
}

// oomLimitDiagnosis explains an OOM against the owning ReplicaSet's template
// limit. statuses are the OOMKilled containers to check; nil means the pod's
// currently active OOMs (an OOM restart loop passes its own container, so the
// diagnosis holds between kills instead of lapsing with the active window).
func oomLimitDiagnosis(cache *ResourceCache, pod *corev1.Pod, reason, lastTerminatedReason string, statuses []corev1.ContainerStatus, now time.Time) (string, string, *corev1.ObjectReference) {
	if !podReasonClassifiesAsOOM(reason, lastTerminatedReason) {
		return "", "", nil
	}

	discrepancy, ok := activeOOMLimitDiscrepancy(cache, pod, statuses, now)
	if !ok {
		return "", "", nil
	}

	var cause string
	if discrepancy.limitSource == "status" {
		cause = fmt.Sprintf(
			"Container %q was OOMKilled. Its currently reported enacted memory limit is %s, below its owning ReplicaSet %q template limit of %s.",
			discrepancy.containerName,
			discrepancy.observedLimit.String(),
			discrepancy.replicaSet,
			discrepancy.templateLimit.String(),
		)
		if !discrepancy.podSpecLimit.IsZero() {
			cause += fmt.Sprintf(" The current Pod spec limit is %s.", discrepancy.podSpecLimit.String())
		} else {
			cause += " The current Pod spec has no explicit memory limit."
		}
	} else {
		cause = fmt.Sprintf(
			"Container %q was OOMKilled. Its current admitted Pod spec memory limit is %s, below its owning ReplicaSet %q template limit of %s. Kubernetes does not currently report an enacted runtime limit for this container.",
			discrepancy.containerName,
			discrepancy.observedLimit.String(),
			discrepancy.replicaSet,
			discrepancy.templateLimit.String(),
		)
	}

	action := "Determine why the Pod and ReplicaSet differ: inspect Pod resize status, VPA or admission mutation, and whether the ReplicaSet template changed after Pod creation before changing the workload memory limit."
	return cause, action, &corev1.ObjectReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Namespace: pod.Namespace, Name: discrepancy.replicaSet}
}

func activeOOMLimitDiscrepancy(cache *ResourceCache, pod *corev1.Pod, statuses []corev1.ContainerStatus, now time.Time) (oomLimitDiscrepancy, bool) {
	if statuses == nil {
		statuses = health.ActiveOOMKilledContainers(pod, now)
	}
	if len(statuses) == 0 || cache == nil {
		return oomLimitDiscrepancy{}, false
	}

	owner := controllerOwnerRef(pod.OwnerReferences)
	if owner == nil || owner.APIVersion != "apps/v1" || owner.Kind != "ReplicaSet" || owner.UID == "" {
		return oomLimitDiscrepancy{}, false
	}
	rsLister := cache.ReplicaSets()
	if rsLister == nil {
		return oomLimitDiscrepancy{}, false
	}
	rs, err := rsLister.ReplicaSets(pod.Namespace).Get(owner.Name)
	if err != nil || rs.UID == "" || rs.UID != owner.UID {
		return oomLimitDiscrepancy{}, false
	}

	for i := range statuses {
		status := statuses[i]
		templateLimit, ok := containerMemoryLimit(rs.Spec.Template.Spec.Containers, status.Name)
		if !ok {
			continue
		}
		podSpecLimit, _ := containerMemoryLimit(pod.Spec.Containers, status.Name)

		d := oomLimitDiscrepancy{
			containerName: status.Name,
			replicaSet:    rs.Name,
			templateLimit: templateLimit,
			podSpecLimit:  podSpecLimit,
		}
		if status.Resources != nil {
			enactedLimit, exists := explicitMemoryLimit(status.Resources.Limits)
			if !exists || enactedLimit.Cmp(templateLimit) >= 0 {
				continue
			}
			d.observedLimit = enactedLimit
			d.limitSource = "status"
			return d, true
		}

		if PodHasResizeSignal(pod) || podSpecLimit.IsZero() || podSpecLimit.Cmp(templateLimit) >= 0 {
			continue
		}
		d.observedLimit = podSpecLimit
		d.limitSource = "spec"
		return d, true
	}
	return oomLimitDiscrepancy{}, false
}

func containerMemoryLimit(containers []corev1.Container, name string) (resource.Quantity, bool) {
	for i := range containers {
		if containers[i].Name == name {
			return explicitMemoryLimit(containers[i].Resources.Limits)
		}
	}
	return resource.Quantity{}, false
}

func explicitMemoryLimit(limits corev1.ResourceList) (resource.Quantity, bool) {
	limit, ok := limits[corev1.ResourceMemory]
	return limit, ok && limit.Sign() > 0
}

func PodHasResizeSignal(pod *corev1.Pod) bool {
	if pod.Status.Resize != "" {
		return true
	}
	for i := range pod.Status.Conditions {
		switch pod.Status.Conditions[i].Type {
		case corev1.PodResizePending, corev1.PodResizeInProgress:
			return true
		}
	}
	return false
}

// PodResizeConditionInfo describes a single active in-place resize condition on a Pod.
type PodResizeConditionInfo struct {
	State          string
	Reason         string
	Message        string
	TransitionTime time.Time
}

// ActivePodResizeConditions returns all active (Status=True) in-place resize
// conditions on the Pod ordered by severity: infeasible, error, deferred, in_progress.
// Returns nil for deleting or terminal Pods, and skips conditions whose
// ObservedGeneration trails pod.Generation (e.g., after a spec edit or revert
// before kubelet has reconciled the new generation).
// A Pod can simultaneously carry PodResizePending=Infeasible and PodResizeInProgress=Error
// when a second resize is rejected while an earlier resize fails in the runtime.
func ActivePodResizeConditions(pod *corev1.Pod) []PodResizeConditionInfo {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil
	}
	type ranked struct {
		info PodResizeConditionInfo
		rank int
	}
	var out []ranked
	for i := range pod.Status.Conditions {
		c := &pod.Status.Conditions[i]
		if c.Status != corev1.ConditionTrue {
			continue
		}
		if pod.Generation > 0 && c.ObservedGeneration > 0 && c.ObservedGeneration < pod.Generation {
			continue
		}
		var state string
		var rank int
		switch c.Type {
		case corev1.PodResizePending:
			if c.Reason == corev1.PodReasonInfeasible {
				state, rank = "infeasible", 4
			} else {
				state, rank = "deferred", 2
			}
		case corev1.PodResizeInProgress:
			if c.Reason == corev1.PodReasonError {
				state, rank = "error", 3
			} else {
				state, rank = "in_progress", 1
			}
		default:
			continue
		}
		out = append(out, ranked{
			info: PodResizeConditionInfo{
				State:          state,
				Reason:         c.Reason,
				Message:        c.Message,
				TransitionTime: c.LastTransitionTime.Time,
			},
			rank: rank,
		})
	}
	// At most two resize conditions exist on a Pod; keep highest severity first.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].rank > out[j-1].rank; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	result := make([]PodResizeConditionInfo, len(out))
	for i := range out {
		result[i] = out[i].info
	}
	return result
}

// PodResizeState returns the highest-severity active in-place resize state
// reported on the Pod's resize conditions: "infeasible", "error", "deferred",
// "in_progress", or "" when no resize is active.
func PodResizeState(pod *corev1.Pod) (state, message string, transitionTime time.Time) {
	active := ActivePodResizeConditions(pod)
	if len(active) == 0 {
		return "", "", time.Time{}
	}
	return active[0].State, active[0].Message, active[0].TransitionTime
}

// This mirrors the Pod reason precedence in internal/issues without importing
// that higher layer back into the detector package. Probe, image, init, and
// waiting reasons must not receive an OOM-specific cause even with OOM history.
// Message-driven reason promotion is normalized by the issues composer, which
// clears any diagnosis belonging to the superseded detector reason.
func podReasonClassifiesAsOOM(reason, lastTerminatedReason string) bool {
	if reason == "OOMKilled" {
		return true
	}
	if lastTerminatedReason != "OOMKilled" {
		return false
	}
	if isImagePullReason(reason) {
		return false
	}
	switch reason {
	case highRestartReason,
		livenessProbeFailedReason, livenessProbeInvalidReason,
		readinessProbeFailedReason, readinessProbeInvalidReason,
		initContainerStalledReason,
		"CreateContainerConfigError", "CreateContainerError", "RunContainerError", "Pending", "ContainerCreating":
		return false
	default:
		return true
	}
}
