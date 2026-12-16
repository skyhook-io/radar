package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestLoggingOutputGVR(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{
		{Group: "logging.banzaicloud.io", Version: "v1beta1", Kind: "Output", Name: "outputs", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "logging.banzaicloud.io", Version: "v1beta1", Kind: "ClusterOutput", Name: "clusteroutputs", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "logging.banzaicloud.io", Version: "v1beta1", Kind: "SyslogNGOutput", Name: "syslogngoutputs", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "logging.banzaicloud.io", Version: "v1beta1", Kind: "SyslogNGClusterOutput", Name: "syslogngclusteroutputs", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "logging.banzaicloud.io", Version: "v1beta1", Kind: "Flow", Name: "flows", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)

	for _, tt := range []struct {
		kind, group  string
		wantResource string
		wantOK       bool
	}{
		{"outputs", "logging.banzaicloud.io", "outputs", true},
		{"Output", "", "outputs", true},
		{"ClusterOutput", "logging.banzaicloud.io", "clusteroutputs", true},
		{"syslogngoutputs", "logging.banzaicloud.io", "syslogngoutputs", true},
		{"SyslogNGClusterOutput", "", "syslogngclusteroutputs", true},
		{"flows", "logging.banzaicloud.io", "", false},
		{"outputs", "example.com", "", false},
		{"pods", "", "", false},
	} {
		gvr, ok := LoggingOutputGVR(GetResourceDiscovery(), tt.kind, tt.group)
		if ok != tt.wantOK || gvr.Resource != tt.wantResource {
			t.Errorf("LoggingOutputGVR(%q, %q) = %q, %v; want %q, %v", tt.kind, tt.group, gvr.Resource, ok, tt.wantResource, tt.wantOK)
		}
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tt.kind, tt.group)
		if (resource != "") != tt.wantOK || tt.wantOK && group != "logging.banzaicloud.io" {
			t.Errorf("ExactNamespaceAccessResource(%q, %q) = %s/%s, want exact gate %v", tt.kind, tt.group, group, resource, tt.wantOK)
		}
	}
}

// Before discovery knows the Logging operator, a read naming its group is still checked.
func TestLoggingOutputGVRUndiscovered(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	for kind, want := range map[string]string{
		"outputs": "outputs", "Output": "outputs",
		"clusteroutputs": "clusteroutputs", "ClusterOutput": "clusteroutputs",
		"syslogngoutputs": "syslogngoutputs", "SyslogNGOutput": "syslogngoutputs",
		"syslogngclusteroutputs": "syslogngclusteroutputs", "SyslogNGClusterOutput": "syslogngclusteroutputs",
	} {
		if gvr, ok := LoggingOutputGVR(GetResourceDiscovery(), kind, "logging.banzaicloud.io"); !ok || gvr.Resource != want {
			t.Errorf("%s = %q, %v; want %s, true", kind, gvr.Resource, ok, want)
		}
	}
	if _, ok := LoggingOutputGVR(GetResourceDiscovery(), "outputs", ""); ok {
		t.Error("an undiscovered kind with no group resolved to the Logging operator")
	}
	if _, ok := LoggingOutputGVR(GetResourceDiscovery(), "flows", "logging.banzaicloud.io"); ok {
		t.Error("an undiscovered a Flow read was gated as a credential kind")
	}
}
