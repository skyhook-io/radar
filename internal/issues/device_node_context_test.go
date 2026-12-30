package issues

import (
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// A workload's unhealthy-device row names every member's node; each flat row
// keeps its own Pod's node.
func TestDeviceUnhealthyRowsLinkTheirNodes(t *testing.T) {
	det := func(pod, node string) k8s.Detection {
		return k8s.Detection{
			Kind: "Pod", Namespace: "ml", Name: pod, Severity: "critical", Reason: k8s.PodDeviceUnhealthyReason,
			Message: "Container trainer: nvidia.com/gpu device GPU-1 is Unhealthy.", DeviceNode: node,
			OwnerGroup: "batch", OwnerKind: "Job", OwnerName: "train", OnsetUnknown: true,
		}
	}
	p := &fakeProvider{problems: []k8s.Detection{det("train-a", "gpu-1"), det("train-b", "gpu-2")}}

	grouped := Compose(p, Filters{Limit: NoLimit, Grouped: true})
	if len(grouped) != 1 || grouped[0].Category != issuesapi.CategoryDeviceUnhealthy || grouped[0].Kind != "Job" {
		t.Fatalf("grouped = %+v, want one device_unhealthy row on the Job", grouped)
	}
	f := findFact(grouped[0].DiagnosticContext, factDeviceNode)
	if f == nil || len(f.Refs) != 2 || f.Refs[0].Name != "gpu-1" || f.Refs[1].Name != "gpu-2" ||
		f.Message != "The kubelets on 2 nodes report these pods' devices Unhealthy." {
		t.Fatalf("grouped device_node fact = %+v", f)
	}

	for _, i := range Compose(p, Filters{Limit: NoLimit}) {
		want := map[string]string{"train-a": "gpu-1", "train-b": "gpu-2"}[i.Name]
		f := findFact(i.DiagnosticContext, factDeviceNode)
		if f == nil || len(f.Refs) != 1 || f.Refs[0] != (Ref{Kind: "Node", Name: want}) ||
			f.Message != "The kubelet on node "+want+" reports this pod's device Unhealthy." {
			t.Errorf("flat %s device_node fact = %+v", i.Name, f)
		}
	}
}

// A DRA driver message quoting a forbidden error keeps the device diagnosis.
func TestDeviceUnhealthyKeepsReasonOverForbiddenDriverMessage(t *testing.T) {
	p := &fakeProvider{problems: []k8s.Detection{{
		Kind: "Pod", Namespace: "ml", Name: "train-a", Severity: "critical", Reason: k8s.PodDeviceUnhealthyReason,
		Message:    `Container trainer: claim:gpu/single device gpu.example.com/pool/gpu-0 is Unhealthy (resourceslices.resource.k8s.io is forbidden: User "system:serviceaccount:driver:default" cannot list resource "resourceslices").`,
		Cause:      "The kubelet reports a device allocated to this Pod as Unhealthy.",
		DeviceNode: "gpu-1", OnsetUnknown: true,
	}}}
	out := Compose(p, Filters{Limit: NoLimit})
	if len(out) != 1 || out[0].Category != issuesapi.CategoryDeviceUnhealthy || out[0].Cause == "" || findFact(out[0].DiagnosticContext, factDeviceNode) == nil {
		t.Fatalf("got %+v, want a device_unhealthy row with its cause and node", out)
	}
}

// Pods of one workload on different GPUs share their next step, so the
// grouped row keeps it even though each Pod's message names its own device.
func TestDeviceUnhealthyGroupKeepsNextStep(t *testing.T) {
	const action = "Recreate the Pod so it gets healthy devices, and check the node's device plugin and any GPU health monitor."
	det := func(pod, gpu string) k8s.Detection {
		return k8s.Detection{
			Kind: "Pod", Namespace: "ml", Name: pod, Severity: "critical", Reason: k8s.PodDeviceUnhealthyReason,
			Message: "Container trainer: nvidia.com/gpu device " + gpu + " is Unhealthy.", MessageSource: issuesapi.MessageSourceRadar,
			Action: action, DeviceNode: "gpu-1", OwnerGroup: "batch", OwnerKind: "Job", OwnerName: "train", OnsetUnknown: true,
		}
	}
	p := &fakeProvider{problems: []k8s.Detection{det("train-a", "GPU-1"), det("train-b", "GPU-2")}}
	grouped := Compose(p, Filters{Limit: NoLimit, Grouped: true})
	if len(grouped) != 1 || grouped[0].Action != action {
		t.Fatalf("grouped = %+v, want one row keeping the shared next step", grouped)
	}
}
