package health

import (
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
// longer updated, so it reports none; a container that completed and will not
// run again no longer uses its devices, though the kubelet keeps reporting them.
func UnhealthyPodDevices(pod *corev1.Pod) []UnhealthyPodDevice {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil
	}
	var out []UnhealthyPodDevice
	for i, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses} {
		for _, cs := range statuses {
			if containerCompleted(pod, cs, i == 0) {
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

// containerCompleted reports a container that exited successfully and will not
// be started again: an init container other than a sidecar, or an app
// container of a Pod that restarts only on failure or never.
func containerCompleted(pod *corev1.Pod, cs corev1.ContainerStatus, init bool) bool {
	if cs.State.Terminated == nil || cs.State.Terminated.ExitCode != 0 {
		return false
	}
	if init {
		return !restartableInitContainer(pod, cs.Name)
	}
	return pod.Spec.RestartPolicy == corev1.RestartPolicyOnFailure || pod.Spec.RestartPolicy == corev1.RestartPolicyNever
}
