package accelerators

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func makeDaemonSet(ns, name string, desired, ready int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, NumberReady: ready},
	}
}

func TestSummarizeGPUStack(t *testing.T) {
	got := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeDaemonSet("gpu-operator", "nvidia-dcgm-exporter", 4, 4),
		makeDaemonSet("gpu-operator", "nvidia-device-plugin-daemonset", 4, 3),
		makeDaemonSet("gpu-operator", "nvidia-driver-daemonset-ubuntu22.04", 2, 2),
		makeDaemonSet("gpu-operator", "nvidia-driver-daemonset-rhel9", 2, 1),
		makeDaemonSet("kube-system", "kube-proxy", 9, 9),
		makeDaemonSet("gpu-operator", "nvidia-mig-manager", 0, 0),
		nil,
	})

	wantKeys := []string{"driver", "devicePlugin", "dcgmExporter", "migManager"}
	if len(got) != len(wantKeys) {
		t.Fatalf("got %d components, want %d: %+v", len(got), len(wantKeys), got)
	}
	for i, key := range wantKeys {
		if got[i].Key != key {
			t.Errorf("component %d = %q, want %q (display order)", i, got[i].Key, key)
		}
	}
	driver := got[0]
	if driver.Desired != 4 || driver.Ready != 3 || len(driver.DaemonSets) != 2 {
		t.Errorf("driver should sum both OS variants, got %+v", driver)
	}
	if driver.DaemonSets[0].Name != "nvidia-driver-daemonset-rhel9" {
		t.Errorf("DaemonSet refs should be sorted, got %+v", driver.DaemonSets)
	}
	if got[1].Ready != 3 || got[1].Desired != 4 {
		t.Errorf("device plugin = %+v, want 3/4", got[1])
	}
}

func TestSummarizeGPUStackGKEAndEmpty(t *testing.T) {
	got := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeDaemonSet("kube-system", "nvidia-gpu-device-plugin-small-cos", 2, 2),
		makeDaemonSet("kube-system", "nvidia-gpu-device-plugin-large-cos", 1, 1),
	})
	if len(got) != 1 || got[0].Key != "devicePlugin" || got[0].Desired != 3 || got[0].Ready != 3 {
		t.Errorf("GKE device plugin variants should fold into one component, got %+v", got)
	}

	empty := SummarizeGPUStack(nil)
	if empty == nil || len(empty) != 0 {
		t.Errorf("no GPU DaemonSets should give an empty, non-nil slice, got %#v", empty)
	}
}

func TestDeviceRowCapacityShowsUnhealthyUnits(t *testing.T) {
	node := makeNode("gpu-a", map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"}, nil,
		map[string]string{"nvidia.com/gpu": "7"}, true)
	node.Status.Capacity = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")}

	model := BuildWorkspace(WorkspaceInput{
		Nodes:      []*corev1.Node{node},
		NodesState: SourceFull,
		PodsState:  SourceFull,
	})
	if len(model.Devices) != 1 {
		t.Fatalf("got %d device rows, want 1", len(model.Devices))
	}
	d := model.Devices[0]
	if d.Capacity.Certainty != CertaintyExact || d.Capacity.Value == nil || *d.Capacity.Value != 8 {
		t.Errorf("Capacity = %+v, want exact 8", d.Capacity)
	}
	if *d.Allocatable.Value != 7 {
		t.Errorf("Allocatable = %+v, want 7", d.Allocatable)
	}

	denied := BuildWorkspace(WorkspaceInput{
		NodesState: SourceDenied,
		Pods:       []*corev1.Pod{makePod("ml", "train-0", "gpu-a", corev1.PodRunning, map[string]string{"nvidia.com/gpu": "1"})},
		PodsState:  SourceFull,
	})
	if len(denied.Devices) != 1 || denied.Devices[0].Capacity.Certainty != CertaintyUnknown {
		t.Errorf("Capacity must be unknown without Node access, got %+v", denied.Devices)
	}
}
