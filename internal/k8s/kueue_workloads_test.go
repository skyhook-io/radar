package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestKueueWorkloadGVR(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "Workload", Name: "workloads", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "LocalQueue", Name: "localqueues", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "example.com", Version: "v1", Kind: "Workload", Name: "workloads", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)

	for _, tt := range []struct {
		kind, group  string
		wantResource string
		wantOK       bool
	}{
		{"workloads", "kueue.x-k8s.io", "workloads", true},
		{"Workload", "kueue.x-k8s.io", "workloads", true},
		{"localqueues", "kueue.x-k8s.io", "", false},
		{"workloads", "example.com", "", false},
		{"pods", "", "", false},
	} {
		gvr, ok := KueueWorkloadGVR(GetResourceDiscovery(), tt.kind, tt.group)
		if ok != tt.wantOK || gvr.Resource != tt.wantResource {
			t.Errorf("KueueWorkloadGVR(%q, %q) = %q, %v; want %q, %v", tt.kind, tt.group, gvr.Resource, ok, tt.wantResource, tt.wantOK)
		}
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tt.kind, tt.group)
		if (resource != "") != tt.wantOK || tt.wantOK && group != "kueue.x-k8s.io" {
			t.Errorf("ExactNamespaceAccessResource(%q, %q) = %s/%s, want exact gate %v", tt.kind, tt.group, group, resource, tt.wantOK)
		}
	}
}

func TestKueueWorkloadGVRUnqualifiedSingleGroup(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Kind: "Workload", Name: "workloads", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)

	for _, kind := range []string{"workloads", "Workload"} {
		gvr, ok := KueueWorkloadGVR(GetResourceDiscovery(), kind, "")
		if !ok || gvr.Group != "kueue.x-k8s.io" || gvr.Resource != "workloads" {
			t.Errorf("KueueWorkloadGVR(%q, \"\") = %s, %v; want kueue.x-k8s.io/workloads, true", kind, gvr, ok)
		}
	}
}

// Before discovery knows Kueue, a read naming its group is still checked.
func TestKueueWorkloadGVRUndiscovered(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	for _, kind := range []string{"workloads", "Workload"} {
		if gvr, ok := KueueWorkloadGVR(GetResourceDiscovery(), kind, "kueue.x-k8s.io"); !ok || gvr.Resource != "workloads" {
			t.Errorf("%s = %q, %v; want workloads, true", kind, gvr.Resource, ok)
		}
	}
	if _, ok := KueueWorkloadGVR(GetResourceDiscovery(), "workloads", ""); ok {
		t.Error("an undiscovered kind with no group resolved to Kueue")
	}
}
