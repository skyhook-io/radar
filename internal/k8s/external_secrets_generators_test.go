package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestExternalSecretsGeneratorGVR(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Kind: "Fake", Name: "fakes", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Kind: "GeneratorState", Name: "generatorstates", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Kind: "ClusterGenerator", Name: "clustergenerators", Namespaced: false, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Kind: "Password", Name: "passwords", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Kind: "Webhook", Name: "webhooks", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)

	for _, tt := range []struct {
		kind, group  string
		wantResource string
		wantOK       bool
	}{
		{"fakes", "generators.external-secrets.io", "fakes", true},
		{"Fake", "", "fakes", true},
		{"GeneratorState", "generators.external-secrets.io", "generatorstates", true},
		{"clustergenerators", "generators.external-secrets.io", "clustergenerators", true},
		{"passwords", "generators.external-secrets.io", "", false},
		{"Webhook", "", "webhooks", true},
		{"externalsecrets", "external-secrets.io", "", false},
		{"pods", "", "", false},
	} {
		gvr, ok := ExternalSecretsGeneratorGVR(GetResourceDiscovery(), tt.kind, tt.group)
		if ok != tt.wantOK || gvr.Resource != tt.wantResource {
			t.Errorf("ExternalSecretsGeneratorGVR(%q, %q) = %q, %v; want %q, %v", tt.kind, tt.group, gvr.Resource, ok, tt.wantResource, tt.wantOK)
		}
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tt.kind, tt.group)
		if (resource != "") != tt.wantOK || tt.wantOK && group != "generators.external-secrets.io" {
			t.Errorf("ExactNamespaceAccessResource(%q, %q) = %s/%s, want exact gate %v", tt.kind, tt.group, group, resource, tt.wantOK)
		}
	}
}

// Before discovery knows External Secrets, a read naming its group is still checked.
func TestExternalSecretsGeneratorGVRUndiscovered(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	for kind, want := range map[string]string{
		"fakes": "fakes", "Fake": "fakes",
		"generatorstates": "generatorstates", "GeneratorState": "generatorstates",
		"clustergenerators": "clustergenerators", "ClusterGenerator": "clustergenerators",
		"webhooks": "webhooks", "Webhook": "webhooks",
	} {
		if gvr, ok := ExternalSecretsGeneratorGVR(GetResourceDiscovery(), kind, "generators.external-secrets.io"); !ok || gvr.Resource != want {
			t.Errorf("%s = %q, %v; want %s, true", kind, gvr.Resource, ok, want)
		}
	}
	if _, ok := ExternalSecretsGeneratorGVR(GetResourceDiscovery(), "fakes", ""); ok {
		t.Error("an undiscovered kind with no group resolved to External Secrets")
	}
	if _, ok := ExternalSecretsGeneratorGVR(GetResourceDiscovery(), "passwords", "generators.external-secrets.io"); ok {
		t.Error("an undiscovered the Password generator read was gated as a credential kind")
	}
}
