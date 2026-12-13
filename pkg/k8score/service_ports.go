package k8score

import corev1 "k8s.io/api/core/v1"

func ResolveServiceTargetPort(port corev1.ServicePort, containers []corev1.Container) (int, bool) {
	if port.TargetPort.IntVal > 0 {
		return int(port.TargetPort.IntVal), true
	}
	if port.TargetPort.StrVal == "" {
		return int(port.Port), true
	}
	for _, container := range containers {
		for _, containerPort := range container.Ports {
			if containerPort.Name == port.TargetPort.StrVal {
				return int(containerPort.ContainerPort), true
			}
		}
	}
	return 0, false
}

func servicePortProtocol(p corev1.Protocol) corev1.Protocol {
	if p == "" {
		return corev1.ProtocolTCP
	}
	return p
}

// PodDeclaresNamedPort reports whether a Service targetPort can resolve on an
// application container or a native sidecar initContainer (restartPolicy=Always).
func PodDeclaresNamedPort(pod *corev1.Pod, name string, proto corev1.Protocol) bool {
	proto = servicePortProtocol(proto)
	matches := func(c *corev1.Container) bool {
		for _, cp := range c.Ports {
			if cp.Name == name && servicePortProtocol(cp.Protocol) == proto {
				return true
			}
		}
		return false
	}
	for i := range pod.Spec.Containers {
		if matches(&pod.Spec.Containers[i]) {
			return true
		}
	}
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways && matches(c) {
			return true
		}
	}
	return false
}
