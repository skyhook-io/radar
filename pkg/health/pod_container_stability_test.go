package health

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodContainersStableRequiresEveryContainer(t *testing.T) {
	now := time.Now()
	always := corev1.ContainerRestartPolicyAlways
	running := func(name string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}}
	}
	p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}, InitContainers: []corev1.Container{{Name: "init"}, {Name: "sidecar", RestartPolicy: &always}}}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{running("main")}, InitContainerStatuses: []corev1.ContainerStatus{{Name: "init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}}, running("sidecar")}}}
	if !PodContainersStable(p, now) {
		t.Fatal("stable application, completed init and stable native sidecar")
	}
	for _, change := range []func(*corev1.Pod){
		func(p *corev1.Pod) { p.Status.InitContainerStatuses[0].State.Terminated.ExitCode = 1 },
		func(p *corev1.Pod) { p.Status.InitContainerStatuses = p.Status.InitContainerStatuses[:1] },
		func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(now.Add(time.Minute))
		},
		func(p *corev1.Pod) {
			p.Status.InitContainerStatuses[1].State.Running.StartedAt = metav1.NewTime(now.Add(-time.Minute))
		},
		func(p *corev1.Pod) { p.Status.ContainerStatuses[0].Name = "other" },
	} {
		q := p.DeepCopy()
		change(q)
		if PodContainersStable(q, now) {
			t.Fatal("unstable or incomplete container observations")
		}
	}
}
