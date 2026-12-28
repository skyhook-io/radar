package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestKargoCredentialGVR(t *testing.T) {
	served := []APIResource{
		{Group: "kargo.akuity.io", Version: "v1alpha1", Kind: "ProjectConfig", Name: "projectconfigs", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "kargo.akuity.io", Version: "v1alpha1", Kind: "ClusterConfig", Name: "clusterconfigs", IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "kargo.akuity.io", Version: "v1alpha1", Kind: "Stage", Name: "stages", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
	}
	for _, tt := range []struct {
		name         string
		served       []APIResource
		kind, group  string
		wantResource string
	}{
		{"by resource", served, "projectconfigs", "kargo.akuity.io", "projectconfigs"},
		{"by kind without a group", served, "ProjectConfig", "", "projectconfigs"},
		{"cluster-scoped", served, "clusterconfigs", "kargo.akuity.io", "clusterconfigs"},
		{"other Kargo kind", served, "stages", "kargo.akuity.io", ""},
		{"another group", served, "projectconfigs", "example.com", ""},
		{"undiscovered", nil, "ProjectConfig", "kargo.akuity.io", "projectconfigs"},
		{"undiscovered without a group", nil, "projectconfigs", "", ""},
		{"undiscovered other kind", nil, "stages", "kargo.akuity.io", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), tt.served); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(ResetTestDynamicState)
			if _, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tt.kind, tt.group); resource != tt.wantResource {
				t.Errorf("exact gate = %q, want %q", resource, tt.wantResource)
			}
		})
	}
}
