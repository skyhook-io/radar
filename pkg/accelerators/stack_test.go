package accelerators

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func makeStackDS(ns, name string, desired, ready int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Status: appsv1.DaemonSetStatus{
			DesiredNumberScheduled: desired,
			NumberReady:            ready,
		},
	}
}

func TestSummarizeGPUStackMultiVendorAndOrder(t *testing.T) {
	got := SummarizeGPUStack([]*appsv1.DaemonSet{
		nil,
		makeStackDS("kube-system", "kube-proxy", 10, 10),
		makeStackDS("kube-system", "intel-gaudi-device-plugin-ds", 2, 2),
		makeStackDS("kube-system", "neuron-device-plugin-daemonset", 4, 4),
		makeStackDS("amd-gpu", "amd-gpu-metrics-exporter", 3, 3),
		makeStackDS("amd-gpu", "amd-gpu-dra-driver-kubelet-plugin", 3, 2),
		makeStackDS("amd-gpu", "amdgpu-device-plugin", 3, 3),
		makeStackDS("gpu-operator", "nvidia-mig-manager", 0, 0),
		makeStackDS("gpu-operator", "gpu-feature-discovery", 8, 8),
		makeStackDS("gpu-operator", "dcgm-exporter", 8, 8),
		makeStackDS("gpu-operator", "nvidia-dra-driver-gpu-kubelet-plugin", 4, 4),
		makeStackDS("gpu-operator", "nvidia-device-plugin-daemonset", 6, 6),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-small-cos", 4, 3),
		makeStackDS("gpu-operator", "nvidia-container-toolkit-daemonset", 8, 8),
		makeStackDS("gpu-operator", "nvidia-driver-daemonset", 8, 8),
	})

	wantKeys := []string{
		"driver",
		"toolkit",
		"devicePlugin",
		"draDriver",
		"dcgmExporter",
		"featureDiscovery",
		"migManager",
		"amdDevicePlugin",
		"amdDraDriver",
		"amdMetricsExporter",
		"neuronDevicePlugin",
		"gaudiDevicePlugin",
	}
	if len(got) != len(wantKeys) {
		t.Fatalf("len(got) = %d, want %d (%+v)", len(got), len(wantKeys), got)
	}
	for i, key := range wantKeys {
		if got[i].Key != key {
			t.Errorf("got[%d].Key = %q, want %q", i, got[i].Key, key)
		}
	}

	// devicePlugin sums both DaemonSets and orders the unready one first.
	dp := got[2]
	if dp.Desired != 10 || dp.Ready != 9 {
		t.Errorf("devicePlugin desired/ready = %d/%d, want 10/9", dp.Desired, dp.Ready)
	}
	if len(dp.DaemonSets) != 2 || dp.DaemonSets[0].Name != "nvidia-gpu-device-plugin-small-cos" {
		t.Errorf("devicePlugin DaemonSets = %+v, want unready kube-system DS first", dp.DaemonSets)
	}

	// Unrecognized DaemonSets ignored, empty input returns non-nil empty slice.
	empty := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeStackDS("kube-system", "coredns", 2, 2),
		makeStackDS("gpu-operator", "nvidia-device-plugin-mps-control-daemon", 4, 0),
	})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty = %#v, want non-nil empty slice (mps-control-daemon must not match devicePlugin)", empty)
	}

	// Helm-prefixed NVIDIA device plugin / DCGM exporter and GKE nvidia-driver-installer match cleanly.
	helmAndGKE := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeStackDS("kube-system", "nvidia-driver-installer", 4, 4),
		makeStackDS("gpu-system", "nvdp-nvidia-device-plugin", 4, 4),
		makeStackDS("monitoring", "prom-dcgm-exporter", 4, 4),
	})
	if len(helmAndGKE) != 3 || helmAndGKE[0].Key != "driver" || helmAndGKE[1].Key != "devicePlugin" || helmAndGKE[2].Key != "dcgmExporter" {
		t.Fatalf("helmAndGKE = %+v, want [driver, devicePlugin, dcgmExporter]", helmAndGKE)
	}
}

func TestSummarizeGPUStackFiltersZeroDesiredVariantsWhenActiveExists(t *testing.T) {
	// GKE Autopilot pre-installs 6 size/OS NVIDIA device-plugin DaemonSets where
	// only the variant matching the cluster's nodes has DesiredNumberScheduled > 0.
	got := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-large-cos", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-large-ubuntu", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-medium-cos", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-medium-ubuntu", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-small-cos", 1, 1),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-small-ubuntu", 0, 0),
	})
	if len(got) != 1 || got[0].Key != "devicePlugin" {
		t.Fatalf("got = %+v, want single devicePlugin component", got)
	}
	dp := got[0]
	if dp.Desired != 1 || dp.Ready != 1 {
		t.Errorf("devicePlugin desired/ready = %d/%d, want 1/1", dp.Desired, dp.Ready)
	}
	wantRef := StackComponentRef{Namespace: "kube-system", Name: "nvidia-gpu-device-plugin-small-cos"}
	if len(dp.DaemonSets) != 1 || dp.DaemonSets[0] != wantRef {
		t.Errorf("devicePlugin DaemonSets = %+v, want [%+v]", dp.DaemonSets, wantRef)
	}
}

func TestSummarizeGPUStackKeepsZeroDesiredDaemonSetsWhenAllZero(t *testing.T) {
	got := SummarizeGPUStack([]*appsv1.DaemonSet{
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-small-ubuntu", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-large-cos", 0, 0),
		makeStackDS("kube-system", "nvidia-gpu-device-plugin-small-cos", 0, 0),
	})
	if len(got) != 1 || got[0].Key != "devicePlugin" {
		t.Fatalf("got = %+v, want single devicePlugin component", got)
	}
	dp := got[0]
	if dp.Desired != 0 || dp.Ready != 0 {
		t.Errorf("devicePlugin desired/ready = %d/%d, want 0/0", dp.Desired, dp.Ready)
	}
	wantNames := []string{
		"nvidia-gpu-device-plugin-large-cos",
		"nvidia-gpu-device-plugin-small-cos",
		"nvidia-gpu-device-plugin-small-ubuntu",
	}
	if len(dp.DaemonSets) != len(wantNames) {
		t.Fatalf("devicePlugin DaemonSets = %+v, want %d refs", dp.DaemonSets, len(wantNames))
	}
	for i, name := range wantNames {
		if dp.DaemonSets[i].Namespace != "kube-system" || dp.DaemonSets[i].Name != name {
			t.Errorf("DaemonSets[%d] = %+v, want kube-system/%s", i, dp.DaemonSets[i], name)
		}
	}
}
