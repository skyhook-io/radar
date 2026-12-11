package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

func TestRequiresExactNamespaceAccess(t *testing.T) {
	for _, tc := range []struct {
		group, version, resource string
		want                     bool
	}{
		{"", "v1", "secrets", true},
		{"", "v1", "limitranges", true},
		{"aquasecurity.github.io", "v1alpha1", "vulnerabilityreports", true},
		{"aquasecurity.github.io", "v1alpha1", "exposedsecretreports", true},
		{"aquasecurity.github.io", "v1", "newreports", true},
		{"", "v1", "pods", false},
		{"", "v1", "secret", false},
		{"example.com", "v1", "secrets", false},
		{"example.com", "v1", "limitranges", false},
		{"example.com", "v1", "roles", false},
		{"example.com", "v1", "rolebindings", false},
		{"rbac.authorization.k8s.io", "v1", "clusterroles", false},
		{"rbac.authorization.k8s.io", "v1", "roles", true},
		{"rbac.authorization.k8s.io", "v1", "rolebindings", true},
		{"example.com", "v1", "vulnerabilityreports", false},
		{"metallb.io", "v1beta2", "bgppeers", true},
		{"metallb.io", "v1beta1", "ipaddresspools", false},
		{"crd.projectcalico.org", "v1", "bgppeers", false},
		{"api.kagent.dev", "v1alpha3", "remotemcpservers", true},
		{"api.kagent.dev", "v1alpha3", "modelconfigs", true},
		{"api.kagent.dev", "v1alpha3", "agents", false},
		{"api.kagent.dev", "v1alpha3", "harnesses", true},
		{"api.kagent.dev", "v1alpha3", "sandboxtemplates", true},
		{"extensions.agents.x-k8s.io", "v1alpha1", "sandboxtemplates", false},
		{"kagent.dev", "v1alpha2", "modelconfigs", false},
		{"config.projectsveltos.io", "v1beta1", "clusterreports", true},
		{"config.projectsveltos.io", "v1beta1", "clusterconfigurations", true},
		{"config.projectsveltos.io", "v1beta1", "clustersummaries", false},
		{"lib.projectsveltos.io", "v1beta1", "configurationbundles", true},
		{"lib.projectsveltos.io", "v1beta1", "healthcheckreports", true},
		{"lib.projectsveltos.io", "v1beta1", "eventreports", true},
		{"lib.projectsveltos.io", "v1beta1", "sveltosclusters", false},
		{"lib.projectsveltos.io", "v1beta1", "classifierreports", false},
		{"openreports.io", "v1alpha1", "clusterreports", false},
		{"", "", "", false},
	} {
		gvr := schema.GroupVersionResource{Group: tc.group, Version: tc.version, Resource: tc.resource}
		if got := RequiresExactNamespaceAccess(gvr); got != tc.want {
			t.Errorf("%s = %t, want %t", gvr, got, tc.want)
		}
	}
}

func TestIsCredentialBearingDynamicGVR(t *testing.T) {
	for _, tc := range []struct {
		group, version, resource string
		want                     bool
	}{
		{"api.kagent.dev", "v1alpha3", "remotemcpservers", true},
		{"api.kagent.dev", "v1alpha3", "modelconfigs", true},
		{"api.kagent.dev", "v1alpha3", "harnesses", true},
		{"api.kagent.dev", "v1alpha3", "sandboxtemplates", true},
		{"api.kagent.dev", "v1alpha3", "agents", false},
		{"generators.external-secrets.io", "v1alpha1", "fakes", true},
		{"generators.external-secrets.io", "v1alpha1", "generatorstates", true},
		{"generators.external-secrets.io", "v1alpha1", "clustergenerators", true},
		{"generators.external-secrets.io", "v1alpha1", "webhooks", true},
		{"generators.external-secrets.io", "v1alpha1", "passwords", false},
		{"metallb.io", "v1beta2", "bgppeers", true},
		{"logging.banzaicloud.io", "v1beta1", "outputs", true},
		{"logging.banzaicloud.io", "v1beta1", "clusteroutputs", true},
		{"clickhouse.altinity.com", "v1", "clickhouseinstallations", true},
		{"clickhouse.altinity.com", "v1", "clickhouseoperatorconfigurations", true},
		{"aquasecurity.github.io", "v1alpha1", "exposedsecretreports", true},
		{"aquasecurity.github.io", "v1alpha1", "clusterexposedsecretreports", true},
		{"aquasecurity.github.io", "v1alpha1", "vulnerabilityreports", false},
		{"aquasecurity.github.io", "v1alpha1", "configauditreports", false},
		{"aquasecurity.github.io", "v1alpha1", "rbacassessmentreports", false},
		{"example.io", "v1", "widgets", false},
	} {
		gvr := schema.GroupVersionResource{Group: tc.group, Version: tc.version, Resource: tc.resource}
		if got := IsCredentialBearingDynamicGVR(gvr); got != tc.want {
			t.Errorf("IsCredentialBearingDynamicGVR(%s) = %t, want %t", gvr, got, tc.want)
		}
	}
}

func TestExactNamespaceAccessResource(t *testing.T) {
	for _, tc := range []struct{ kind, group, wantGroup, wantResource string }{
		{"secrets", "", "", "secrets"},
		{"secret", "", "", "secrets"},
		{"limitranges", "", "", "limitranges"},
		{"limitrange", "", "", "limitranges"},
		{"roles", "", "rbac.authorization.k8s.io", "roles"},
		{"rolebindings", "rbac.authorization.k8s.io", "rbac.authorization.k8s.io", "rolebindings"},
		{"roles", "example.com", "", ""},
		{"pods", "", "", ""},
		{"secrets", "example.com", "", ""},
		{"widgets", "aquasecurity.github.io", "aquasecurity.github.io", "widgets"},
	} {
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tc.kind, tc.group)
		if group != tc.wantGroup || resource != tc.wantResource {
			t.Errorf("%s/%s = %s/%s, want %s/%s", tc.group, tc.kind, group, resource, tc.wantGroup, tc.wantResource)
		}
	}
}

// A node that records no resource is denied when its kind may need the
// caller's own permission, rather than read as needing none.
func TestExactNamespaceAccessNodeFailsClosedWithoutResource(t *testing.T) {
	for _, tc := range []struct {
		apiVersion, kind, resource string
		wantGroup, wantResource    string
		wantResolved               bool
	}{
		{"rbac.authorization.k8s.io/v1", "Role", "roles", "rbac.authorization.k8s.io", "roles", true},
		{"rbac.authorization.k8s.io/v1", "Role", "", "", "", false},
		{"rbac.authorization.k8s.io/v1", "RoleBinding", "", "", "", false},
		{"v1", "LimitRange", "", "", "", false},
		{"v1", "Secret", "", "", "", false},
		{"aquasecurity.github.io/v1alpha1", "VulnerabilityReport", "", "", "", false},
		{"metallb.io/v1beta2", "BGPPeer", "", "", "", false},
		{"metallb.io/v1beta2", "BGPPeer", "bgppeers", "metallb.io", "bgppeers", true},
		{"crd.projectcalico.org/v1", "BGPPeer", "", "", "", true},
		{"api.kagent.dev/v1alpha3", "RemoteMCPServer", "", "", "", false},
		{"api.kagent.dev/v1alpha3", "ModelConfig", "", "", "", false},
		{"api.kagent.dev/v1alpha3", "ModelConfig", "modelconfigs", "api.kagent.dev", "modelconfigs", true},
		{"api.kagent.dev/v1alpha3", "Harness", "", "", "", false},
		{"api.kagent.dev/v1alpha3", "Harness", "harnesses", "api.kagent.dev", "harnesses", true},
		{"api.kagent.dev/v1alpha3", "SandboxTemplate", "", "", "", false},
		{"api.kagent.dev/v1alpha3", "SandboxTemplate", "sandboxtemplates", "api.kagent.dev", "sandboxtemplates", true},
		{"extensions.agents.x-k8s.io/v1alpha1", "SandboxTemplate", "", "", "", true},
		{"extensions.agents.x-k8s.io/v1alpha1", "SandboxTemplate", "sandboxtemplates", "", "", true},
		{"api.kagent.dev/v1alpha3", "Agent", "", "", "", true},
		{"config.projectsveltos.io/v1beta1", "ClusterReport", "", "", "", false},
		{"config.projectsveltos.io/v1beta1", "ClusterReport", "clusterreports", "config.projectsveltos.io", "clusterreports", true},
		{"config.projectsveltos.io/v1beta1", "ClusterConfiguration", "", "", "", false},
		{"config.projectsveltos.io/v1beta1", "ClusterSummary", "", "", "", true},
		{"lib.projectsveltos.io/v1beta1", "HealthCheckReport", "", "", "", false},
		{"lib.projectsveltos.io/v1beta1", "HealthCheckReport", "healthcheckreports", "lib.projectsveltos.io", "healthcheckreports", true},
		{"lib.projectsveltos.io/v1beta1", "ConfigurationBundle", "", "", "", false},
		{"lib.projectsveltos.io/v1beta1", "EventReport", "", "", "", false},
		{"lib.projectsveltos.io/v1beta1", "SveltosCluster", "", "", "", true},
		{"openreports.io/v1alpha1", "ClusterReport", "", "", "", true},
		{"generators.external-secrets.io/v1alpha1", "GeneratorState", "", "", "", false},
		{"generators.external-secrets.io/v1alpha1", "Webhook", "", "", "", false},
		{"generators.external-secrets.io/v1alpha1", "Password", "", "", "", true},
		{"logging.banzaicloud.io/v1beta1", "SyslogNGClusterOutput", "", "", "", false},
		{"logging.banzaicloud.io/v1beta1", "ClusterOutput", "clusteroutputs", "logging.banzaicloud.io", "clusteroutputs", true},
		{"logging.banzaicloud.io/v1beta1", "Flow", "", "", "", true},
		{"clickhouse.altinity.com/v1", "ClickHouseOperatorConfiguration", "", "", "", false},
		{"v1", "ConfigMap", "", "", "", true},
		{"example.com/v1", "Role", "", "", "", true},
		{"rbac.authorization.k8s.io/v1", "ClusterRole", "", "", "", true},
	} {
		n := &topology.Node{Data: map[string]any{"apiVersion": tc.apiVersion, "resourceKind": tc.kind, "resource": tc.resource}}
		group, resource, resolved := ExactNamespaceAccessNode(n)
		if group != tc.wantGroup || resource != tc.wantResource || resolved != tc.wantResolved {
			t.Errorf("%s %s %q = %q %q %t, want %q %q %t", tc.apiVersion, tc.kind, tc.resource, group, resource, resolved, tc.wantGroup, tc.wantResource, tc.wantResolved)
		}
	}
}

func TestReadAuthorizingResourceMapsOnlySveltosReportReads(t *testing.T) {
	for _, tt := range []struct{ group, resource, verb, wantResource string }{
		{"config.projectsveltos.io", "clusterreports", "list", "clustersummaries"},
		{"config.projectsveltos.io", "clusterreports", "get", "clustersummaries"},
		{"config.projectsveltos.io", "clusterreports", "watch", "clustersummaries"},
		{"config.projectsveltos.io", "clusterreports", "delete", "clusterreports"},
		{"openreports.io", "clusterreports", "list", "clusterreports"},
		{"config.projectsveltos.io", "clusterconfigurations", "list", "clusterconfigurations"},
	} {
		if group, resource := ReadAuthorizingResource(tt.group, tt.resource, tt.verb); group != tt.group || resource != tt.wantResource {
			t.Errorf("%s/%s %s → %s/%s, want %s", tt.group, tt.resource, tt.verb, group, resource, tt.wantResource)
		}
	}
}
