package k8s

import (
	"testing"

	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestAgentgatewayCredentialGVRAndReadPolicy(t *testing.T) {
	resources := []APIResource{
		{Group: "agentgateway.dev", Version: "v1alpha1", Kind: "AgentgatewayBackend", Name: "agentgatewaybackends", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "agentgateway.dev", Version: "v1alpha1", Kind: "AgentgatewayPolicy", Name: "agentgatewaypolicies", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		{Group: "agentgateway.dev", Version: "v1alpha1", Kind: "AgentgatewayParameters", Name: "agentgatewayparameters", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	disc := GetResourceDiscovery()

	for _, tt := range []struct {
		kind, group, wantResource string
		wantOK                    bool
	}{
		{"agentgatewaybackends", "agentgateway.dev", "agentgatewaybackends", true},
		{"AgentgatewayBackend", "agentgateway.dev", "agentgatewaybackends", true},
		{"agentgatewaypolicies", "agentgateway.dev", "agentgatewaypolicies", true},
		{"AgentgatewayPolicy", "agentgateway.dev", "agentgatewaypolicies", true},
		{"agentgatewayparameters", "agentgateway.dev", "agentgatewayparameters", true},
		{"AgentgatewayParameters", "agentgateway.dev", "agentgatewayparameters", true},
		{"agentgatewaybackends", "example.com", "", false},
	} {
		gvr, ok := AgentgatewayCredentialGVR(disc, tt.kind, tt.group)
		if ok != tt.wantOK || (ok && (gvr.Group != "agentgateway.dev" || gvr.Resource != tt.wantResource)) {
			t.Errorf("AgentgatewayCredentialGVR(%q, %q) = (%v, %v), want (%s, %v)", tt.kind, tt.group, gvr, ok, tt.wantResource, tt.wantOK)
		}
	}

	// ExactNamespaceAccessNode refuses unresolved credential nodes and gates resolved ones.
	unresolved := &topology.Node{Data: map[string]any{"apiVersion": "agentgateway.dev/v1alpha1", "resourceKind": "AgentgatewayBackend"}}
	if _, _, resolved := ExactNamespaceAccessNode(unresolved); resolved {
		t.Fatal("expected unresolved AgentgatewayBackend node to fail closed (resolved=false)")
	}
	resolved := &topology.Node{Data: map[string]any{"apiVersion": "agentgateway.dev/v1alpha1", "resource": "agentgatewaypolicies"}}
	if g, r, ok := ExactNamespaceAccessNode(resolved); !ok || g != "agentgateway.dev" || r != "agentgatewaypolicies" {
		t.Fatalf("ExactNamespaceAccessNode(resolved) = (%q, %q, %v)", g, r, ok)
	}
	paramsNode := &topology.Node{Data: map[string]any{"apiVersion": "agentgateway.dev/v1alpha1", "resource": "agentgatewayparameters"}}
	if g, r, ok := ExactNamespaceAccessNode(paramsNode); !ok || g != "agentgateway.dev" || r != "agentgatewayparameters" {
		t.Fatalf("ExactNamespaceAccessNode(parameters) = (%q, %q, %v), want agentgateway.dev/agentgatewayparameters", g, r, ok)
	}

	// All three credential-bearing dynamic GVRs skip string interning and exclude topology.
	for _, res := range []string{"agentgatewaybackends", "agentgatewaypolicies", "agentgatewayparameters"} {
		gvr := schema.GroupVersionResource{Group: "agentgateway.dev", Version: "v1alpha1", Resource: res}
		if !IsCredentialBearingDynamicGVR(gvr) || !RequiresExactNamespaceAccess(gvr) {
			t.Errorf("%v must be credential-bearing and require exact namespace access", gvr)
		}
	}
}
