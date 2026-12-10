package health

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
)

// UnhealthyPodDevice is one device the kubelet reports Unhealthy in a
// container's allocatedResourcesStatus (KEP-4680). Resource is the extended
// resource name for a device plugin (nvidia.com/gpu) or claim:<claim>/<request>
// for DRA; ResourceID is the device ID or <driver>/<pool>/<device>.
type UnhealthyPodDevice struct {
	Container  string `json:"container"`
	Resource   string `json:"resource"`
	ResourceID string `json:"resourceID"`
	Message    string `json:"message,omitempty"`
}

// UnhealthyPodDevices lists the devices of a non-terminal Pod that the kubelet
// reports Unhealthy, across init, app and ephemeral containers. Healthy,
// Unknown and absent health are not faults. A terminal Pod's statuses are no
// longer updated, so it reports none; a container that exited and will not run
// again no longer uses its devices, though the kubelet keeps reporting them.
func UnhealthyPodDevices(pod *corev1.Pod) []UnhealthyPodDevice {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil
	}
	var out []UnhealthyPodDevice
	for i, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses} {
		for _, cs := range statuses {
			if i < 2 && containerDone(pod, cs, i == 0) {
				continue
			}
			for _, rs := range cs.AllocatedResourcesStatus {
				for _, r := range rs.Resources {
					if r.Health != corev1.ResourceHealthStatusUnhealthy {
						continue
					}
					d := UnhealthyPodDevice{Container: cs.Name, Resource: string(rs.Name), ResourceID: string(r.ResourceID)}
					if r.Message != nil {
						d.Message = *r.Message
					}
					out = append(out, d)
				}
			}
		}
	}
	return out
}

// containerDone reports a container that has exited and will not be started
// again. A non-sidecar init container is never rerun after it succeeds; a
// container's own restart policy overrides the Pod's, and a restart rule
// matching its exit code overrides both.
func containerDone(pod *corev1.Pod, cs corev1.ContainerStatus, init bool) bool {
	t := cs.State.Terminated
	if t == nil {
		return false
	}
	policy := pod.Spec.RestartPolicy
	if policy == "" {
		policy = corev1.RestartPolicyAlways
	}
	containers := pod.Spec.Containers
	if init {
		containers = pod.Spec.InitContainers
		if policy == corev1.RestartPolicyAlways {
			policy = corev1.RestartPolicyOnFailure
		}
	}
	for i := range containers {
		if c := &containers[i]; c.Name == cs.Name {
			for _, r := range c.RestartPolicyRules {
				if r.ExitCodes == nil || slices.Contains(r.ExitCodes.Values, t.ExitCode) == (r.ExitCodes.Operator == corev1.ContainerRestartRuleOnExitCodesOpIn) {
					return false
				}
			}
			if c.RestartPolicy != nil {
				policy = corev1.RestartPolicy(*c.RestartPolicy)
			}
		}
	}
	return policy == corev1.RestartPolicyNever || (policy == corev1.RestartPolicyOnFailure && t.ExitCode == 0)
}
