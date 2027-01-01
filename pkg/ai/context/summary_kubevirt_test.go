package context

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSummarizeKubeVirt(t *testing.T) {
	object := func(kind string, spec, status map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kubevirt.io/v1", "kind": kind,
			"metadata": map[string]any{"name": "db", "namespace": "vms"}, "spec": spec, "status": status,
		}}
	}
	notReady := []any{map[string]any{"type": "Ready", "status": "False", "reason": "VMINotExists"}}

	s := summarizeUnstructured(object("VirtualMachine", map[string]any{"runStrategy": "Halted"}, map[string]any{"printableStatus": "Stopped", "conditions": notReady}))
	if s.Status != "Stopped" || s.Issue != "" || s.Strategy != "Halted" {
		t.Errorf("a VM stopped on purpose must not carry an issue: %+v", s)
	}
	s = summarizeUnstructured(object("VirtualMachine", map[string]any{"running": true}, map[string]any{"printableStatus": "ErrorPvcNotFound", "conditions": notReady}))
	if s.Status != "ErrorPvcNotFound" || s.Issue != "ErrorPvcNotFound" || s.Strategy != "Always" {
		t.Errorf("got %+v", s)
	}
	s = summarizeUnstructured(object("VirtualMachineInstance", nil, map[string]any{"phase": "Running", "nodeName": "node-1", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}))
	if s.Status != "Running" || s.Issue != "" || s.Node != "node-1" {
		t.Errorf("got %+v", s)
	}
}
