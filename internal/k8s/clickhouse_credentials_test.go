package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestClickHouseCredentialGVR(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), []APIResource{
		{Group: "clickhouse.altinity.com", Version: "v1", Kind: "ClickHouseInstallation", Name: "clickhouseinstallations", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "clickhouse.altinity.com", Version: "v1", Kind: "ClickHouseInstallationTemplate", Name: "clickhouseinstallationtemplates", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "clickhouse.altinity.com", Version: "v1", Kind: "ClickHouseOperatorConfiguration", Name: "clickhouseoperatorconfigurations", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
		{Group: "clickhouse.altinity.com", Version: "v1", Kind: "ClickHouseBackup", Name: "clickhousebackups", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)

	for _, tt := range []struct {
		kind, group  string
		wantResource string
		wantOK       bool
	}{
		{"clickhouseinstallations", "clickhouse.altinity.com", "clickhouseinstallations", true},
		{"ClickHouseInstallation", "", "clickhouseinstallations", true},
		{"ClickHouseInstallationTemplate", "clickhouse.altinity.com", "clickhouseinstallationtemplates", true},
		{"clickhouseoperatorconfigurations", "clickhouse.altinity.com", "clickhouseoperatorconfigurations", true},
		{"clickhousebackups", "clickhouse.altinity.com", "", false},
		{"clickhousekeeperinstallations", "clickhouse-keeper.altinity.com", "", false},
		{"pods", "", "", false},
	} {
		gvr, ok := ClickHouseCredentialGVR(GetResourceDiscovery(), tt.kind, tt.group)
		if ok != tt.wantOK || gvr.Resource != tt.wantResource {
			t.Errorf("ClickHouseCredentialGVR(%q, %q) = %q, %v; want %q, %v", tt.kind, tt.group, gvr.Resource, ok, tt.wantResource, tt.wantOK)
		}
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tt.kind, tt.group)
		if (resource != "") != tt.wantOK || tt.wantOK && group != "clickhouse.altinity.com" {
			t.Errorf("ExactNamespaceAccessResource(%q, %q) = %s/%s, want exact gate %v", tt.kind, tt.group, group, resource, tt.wantOK)
		}
	}
}

// Before discovery knows ClickHouse, a read naming its group is still checked.
func TestClickHouseCredentialGVRUndiscovered(t *testing.T) {
	if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	for kind, want := range map[string]string{
		"clickhouseinstallations": "clickhouseinstallations", "ClickHouseInstallation": "clickhouseinstallations",
		"clickhouseinstallationtemplates": "clickhouseinstallationtemplates", "ClickHouseInstallationTemplate": "clickhouseinstallationtemplates",
		"clickhouseoperatorconfigurations": "clickhouseoperatorconfigurations", "ClickHouseOperatorConfiguration": "clickhouseoperatorconfigurations",
	} {
		if gvr, ok := ClickHouseCredentialGVR(GetResourceDiscovery(), kind, "clickhouse.altinity.com"); !ok || gvr.Resource != want {
			t.Errorf("%s = %q, %v; want %s, true", kind, gvr.Resource, ok, want)
		}
	}
	if _, ok := ClickHouseCredentialGVR(GetResourceDiscovery(), "clickhouseinstallations", ""); ok {
		t.Error("an undiscovered kind with no group resolved to ClickHouse")
	}
	if _, ok := ClickHouseCredentialGVR(GetResourceDiscovery(), "clickhousebackups", "clickhouse.altinity.com"); ok {
		t.Error("an undiscovered a ClickHouseBackup read was gated as a credential kind")
	}
}
