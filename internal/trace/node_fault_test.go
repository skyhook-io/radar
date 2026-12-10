package trace

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
)

// A node fault reaches the Pods hop through the GPU Pod it links, but a
// crash loop in that Pod must not become the fault's cause or command.
func TestPodsHopKeepsNodeFaultReadout(t *testing.T) {
	defer k8s.ResetTestState()
	labels := map[string]string{"app": "trainer"}
	gpus := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			{Type: "GpuMemWatch", Status: corev1.ConditionTrue, Reason: "GpuMemWatchIsNotHealthy", Message: "DBE detected on GPU 0"},
		}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "trainer-1", Namespace: "ml", Labels: labels},
		Spec: corev1.PodSpec{NodeName: "gpu-1", Containers: []corev1.Container{{
			Name: "c", Image: "busybox", Resources: corev1.ResourceRequirements{Requests: gpus, Limits: gpus},
		}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "c", RestartCount: 5, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		}}},
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml"},
		Spec:       corev1.ServiceSpec{Selector: labels, Ports: []corev1.ServicePort{{Port: 80}}},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(node, pod, svc)); err != nil {
		t.Fatalf("init: %v", err)
	}
	allow := IssueAccess{
		CanReadClusterScoped: func(string, string) bool { return true },
		CanReadRelated:       func(issues.Ref) bool { return true },
		CanReadSubject:       func(issues.Ref) bool { return true },
		CanReadEvidence:      func(issues.EvidenceRead) bool { return true },
	}
	deps := Deps{Cache: k8s.GetResourceCache(), Dynamic: k8s.GetDynamicResourceCache(), Discovery: k8s.GetResourceDiscovery(), Issues: issues.NewCacheProviderFor(k8s.Current()), IssueAccess: allow}

	var fault, crash *Finding
	waitFor(t, func() bool {
		tr, err := BuildTraceWithOptions(context.Background(), deps, "Service", "ml", "trainer", Options{})
		if err != nil || len(tr.Downstream) < 2 {
			return false
		}
		fault, crash = nil, nil
		for i, f := range tr.Downstream[1].Findings {
			switch {
			case f.Code == "node:GpuMemWatch":
				fault = &tr.Downstream[1].Findings[i]
			case f.Cause != "":
				crash = &tr.Downstream[1].Findings[i]
			}
		}
		return fault != nil && crash != nil
	})
	if fault.Cause != "" || fault.Command != "kubectl describe pod trainer-1 -n ml" {
		t.Fatalf("node fault finding took the Pod's crash loop: cause %q, command %q", fault.Cause, fault.Command)
	}
	if crash.Command != "kubectl logs trainer-1 -n ml --previous" {
		t.Fatalf("the Pod's own crash loop lost its command: %+v", crash)
	}
}
