package health

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestUnhealthyPodDevices(t *testing.T) {
	msg := "ECC error count exceeded threshold"
	res := func(name string, devices ...corev1.ResourceHealth) corev1.ResourceStatus {
		return corev1.ResourceStatus{Name: corev1.ResourceName(name), Resources: devices}
	}
	dev := func(id string, h corev1.ResourceHealthStatus) corev1.ResourceHealth {
		return corev1.ResourceHealth{ResourceID: corev1.ResourceID(id), Health: h}
	}
	cs := func(name string, rs ...corev1.ResourceStatus) []corev1.ContainerStatus {
		return []corev1.ContainerStatus{{Name: name, AllocatedResourcesStatus: rs}}
	}
	draUnhealthy := dev("gpu.nvidia.com/node-1/gpu-0", corev1.ResourceHealthStatusUnhealthy)
	draUnhealthy.Message = &msg

	exited := func(name string, code int32, rs ...corev1.ResourceStatus) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, AllocatedResourcesStatus: rs,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code}}}
	}
	completed := func(name string, rs ...corev1.ResourceStatus) corev1.ContainerStatus { return exited(name, 0, rs...) }
	always := corev1.ContainerRestartPolicyAlways
	never := corev1.ContainerRestartPolicyNever
	unhealthyGPU := res("nvidia.com/gpu", dev("GPU-0", corev1.ResourceHealthStatusUnhealthy))

	tests := []struct {
		name   string
		spec   corev1.PodSpec
		status corev1.PodStatus
		want   []UnhealthyPodDevice
	}{
		{
			name:   "device plugin Unhealthy",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("nvidia.com/gpu", dev("GPU-0a1b", corev1.ResourceHealthStatusUnhealthy)))},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0a1b"}},
		},
		{
			name:   "DRA Unhealthy keeps the driver's message",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("claim:gpu/single", draUnhealthy))},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "claim:gpu/single", ResourceID: "gpu.nvidia.com/node-1/gpu-0", Message: msg}},
		},
		{
			name:   "Healthy",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("nvidia.com/gpu", dev("GPU-0a1b", corev1.ResourceHealthStatusHealthy)))},
		},
		{
			name:   "Unknown",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("nvidia.com/gpu", dev("GPU-0a1b", corev1.ResourceHealthStatusUnknown)))},
		},
		{
			name:   "health not reported",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("nvidia.com/gpu", dev("GPU-0a1b", "")))},
		},
		{
			name:   "field absent",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer")},
		},
		{
			name: "one of several devices Unhealthy",
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: cs("trainer", res("nvidia.com/gpu",
				dev("GPU-0", corev1.ResourceHealthStatusHealthy),
				dev("GPU-1", corev1.ResourceHealthStatusUnhealthy),
				dev("GPU-2", corev1.ResourceHealthStatusUnknown),
			))},
			want: []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-1"}},
		},
		{
			name: "init and ephemeral containers",
			status: corev1.PodStatus{
				Phase:                      corev1.PodRunning,
				InitContainerStatuses:      cs("warmup", res("nvidia.com/gpu", dev("GPU-3", corev1.ResourceHealthStatusUnhealthy))),
				ContainerStatuses:          cs("trainer", res("nvidia.com/gpu", dev("GPU-0", corev1.ResourceHealthStatusHealthy))),
				EphemeralContainerStatuses: cs("debug", res("claim:gpu/single", dev("gpu.nvidia.com/node-1/gpu-1", corev1.ResourceHealthStatusUnhealthy))),
			},
			want: []UnhealthyPodDevice{
				{Container: "warmup", Resource: "nvidia.com/gpu", ResourceID: "GPU-3"},
				{Container: "debug", Resource: "claim:gpu/single", ResourceID: "gpu.nvidia.com/node-1/gpu-1"},
			},
		},
		{
			name:   "completed init container",
			spec:   corev1.PodSpec{InitContainers: []corev1.Container{{Name: "warmup"}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, InitContainerStatuses: []corev1.ContainerStatus{completed("warmup", unhealthyGPU)}},
		},
		{
			name:   "sidecar between restarts",
			spec:   corev1.PodSpec{InitContainers: []corev1.Container{{Name: "proxy", RestartPolicy: &always}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, InitContainerStatuses: []corev1.ContainerStatus{completed("proxy", unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "proxy", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name:   "completed app container that will not restart",
			spec:   corev1.PodSpec{RestartPolicy: corev1.RestartPolicyOnFailure},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{completed("prep", unhealthyGPU)}},
		},
		{
			name:   "completed app container that restarts",
			spec:   corev1.PodSpec{RestartPolicy: corev1.RestartPolicyAlways},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{completed("trainer", unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name:   "failed app container that will not restart",
			spec:   corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{exited("prep", 1, unhealthyGPU)}},
		},
		{
			name:   "failed app container that restarts on failure",
			spec:   corev1.PodSpec{RestartPolicy: corev1.RestartPolicyOnFailure},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{exited("trainer", 1, unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name:   "container restart policy overrides the Pod's",
			spec:   corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "trainer", RestartPolicy: &always}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{completed("trainer", unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name: "container restart rules may restart it",
			spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "trainer", RestartPolicyRules: []corev1.ContainerRestartRule{{
				Action: corev1.ContainerRestartRuleActionRestart, ExitCodes: &corev1.ContainerRestartRuleOnExitCodes{Operator: corev1.ContainerRestartRuleOnExitCodesOpIn, Values: []int32{0}},
			}}}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{completed("trainer", unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name: "container restart rule not matching its exit code",
			spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "trainer", RestartPolicy: &never, RestartPolicyRules: []corev1.ContainerRestartRule{{
				Action: corev1.ContainerRestartRuleActionRestart, ExitCodes: &corev1.ContainerRestartRuleOnExitCodes{Operator: corev1.ContainerRestartRuleOnExitCodesOpIn, Values: []int32{42}},
			}}}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{exited("trainer", 1, unhealthyGPU)}},
		},
		{
			name: "container restart rule matching by NotIn",
			spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "trainer", RestartPolicy: &never, RestartPolicyRules: []corev1.ContainerRestartRule{{
				Action: corev1.ContainerRestartRuleActionRestart, ExitCodes: &corev1.ContainerRestartRuleOnExitCodes{Operator: corev1.ContainerRestartRuleOnExitCodesOpNotIn, Values: []int32{0}},
			}}}}},
			status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{exited("trainer", 1, unhealthyGPU)}},
			want:   []UnhealthyPodDevice{{Container: "trainer", Resource: "nvidia.com/gpu", ResourceID: "GPU-0"}},
		},
		{
			name:   "terminal Pod",
			status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: cs("trainer", res("nvidia.com/gpu", dev("GPU-0a1b", corev1.ResourceHealthStatusUnhealthy)))},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := UnhealthyPodDevices(&corev1.Pod{Spec: tt.spec, Status: tt.status})
			if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
