package context

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/kubevirt"
)

func summarizeVirtualMachine(obj *unstructured.Unstructured) *ResourceSummary {
	status := kubevirt.VirtualMachine(obj)
	return &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
		Status:    status.Text,
		Issue:     status.Reason,
		Strategy:  kubevirt.RunStrategy(obj),
	}
}

func summarizeVirtualMachineInstance(obj *unstructured.Unstructured) *ResourceSummary {
	status := kubevirt.VirtualMachineInstance(obj)
	node, _, _ := unstructured.NestedString(obj.Object, "status", "nodeName")
	return &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
		Status:    status.Text,
		Issue:     status.Reason,
		Node:      node,
	}
}
