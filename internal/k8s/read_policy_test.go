package k8s

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/readscope"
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
		{"config.projectsveltos.io", "v1beta1", "clusterreports", true},
		{"openreports.io", "v1alpha1", "clusterreports", false},
		{"lib.projectsveltos.io", "v1beta1", "configurationbundles", true},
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
		{"kueue.x-k8s.io", "v1beta2", "workloads", true},
		{"kueue.x-k8s.io", "v1beta1", "workloads", true},
		{"kueue.x-k8s.io", "v1beta2", "localqueues", false},
		{"example.com", "v1", "workloads", false},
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
		{"config.projectsveltos.io", "v1beta1", "profiles", false},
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
		{"config.projectsveltos.io", "v1beta1", "clusterreports", true},
		{"config.projectsveltos.io", "v1beta1", "clusterconfigurations", true},
		{"config.projectsveltos.io", "v1beta1", "clustersummaries", false},
		{"config.projectsveltos.io", "v1beta1", "profiles", false},
		{"lib.projectsveltos.io", "v1beta1", "configurationbundles", true},
		{"lib.projectsveltos.io", "v1beta1", "healthcheckreports", true},
		{"lib.projectsveltos.io", "v1beta1", "eventreports", true},
		{"lib.projectsveltos.io", "v1beta1", "sveltosclusters", false},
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
		{"kueue.x-k8s.io", "v1beta2", "workloads", false},
		{"example.io", "v1", "widgets", false},
	} {
		gvr := schema.GroupVersionResource{Group: tc.group, Version: tc.version, Resource: tc.resource}
		if got := IsCredentialBearingDynamicGVR(gvr); got != tc.want {
			t.Errorf("IsCredentialBearingDynamicGVR(%s) = %t, want %t", gvr, got, tc.want)
		}
	}
}

func TestSveltosClusterReportAccess(t *testing.T) {
	const config = "config.projectsveltos.io"
	for _, tc := range []struct {
		served, requested, wantGroup, wantResource string
	}{
		{"openreports.io", "", "", ""},
		{config, "", config, "clusterreports"},
		{"", config, config, "clusterreports"},
	} {
		t.Run(tc.served+"/"+tc.requested, func(t *testing.T) {
			var resources []APIResource
			if tc.served != "" {
				resources = []APIResource{{Group: tc.served, Version: "v1alpha1", Kind: "ClusterReport", Name: "clusterreports", Namespaced: true, IsCRD: true, Verbs: []string{"list", "watch"}}}
			}
			if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), resources); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(ResetTestDynamicState)
			group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), "clusterreports", tc.requested)
			if group != tc.wantGroup || resource != tc.wantResource {
				t.Errorf("got %s/%s, want %s/%s", group, resource, tc.wantGroup, tc.wantResource)
			}
		})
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
		{"eventreports", "lib.projectsveltos.io", "lib.projectsveltos.io", "eventreports"},
		{"widgets", "aquasecurity.github.io", "aquasecurity.github.io", "widgets"},
	} {
		group, resource := ExactNamespaceAccessResource(GetResourceDiscovery(), tc.kind, tc.group)
		if group != tc.wantGroup || resource != tc.wantResource {
			t.Errorf("%s/%s = %s/%s, want %s/%s", tc.group, tc.kind, group, resource, tc.wantGroup, tc.wantResource)
		}
	}
}

func TestSveltosExactGVRBeforeDiscovery(t *testing.T) {
	for _, tc := range []struct{ kind, group, want string }{
		{"ClusterReport", "config.projectsveltos.io", "clusterreports"},
		{"eventreports", "lib.projectsveltos.io", "eventreports"},
		{"ClusterReport", "openreports.io", ""},
	} {
		if gvr, ok := SveltosExactGVR(nil, tc.kind, tc.group); gvr.Resource != tc.want || ok != (tc.want != "") {
			t.Errorf("%s/%s = %v %v, want %q", tc.group, tc.kind, gvr, ok, tc.want)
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
		{"kueue.x-k8s.io/v1beta2", "Workload", "", "", "", false},
		{"kueue.x-k8s.io/v1beta2", "Workload", "workloads", "kueue.x-k8s.io", "workloads", true},
		{"kueue.x-k8s.io/v1beta2", "LocalQueue", "", "", "", true},
		{"example.com/v1", "Workload", "", "", "", true},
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

func TestEvaluateClusterReportAccess_FourTiers(t *testing.T) {
	ctx := context.Background()

	// Tier 1: exact clusterreports allowed even when clustersummaries is denied.
	t.Run("tier1_exact_without_summaries", func(t *testing.T) {
		d := EvaluateClusterReportAccess(ctx, ReportAccessChecker{
			Check: func(_ context.Context, _, res, _, _ string) (bool, bool) {
				return res == "clusterreports", true
			},
		}, "fleet", "list")
		if d.Tier != ReportAccessFullRedacted || !d.Allowed() || !d.Checked {
			t.Fatalf("got %+v, want Tier 1 full redacted", d)
		}
	})

	// Tier 2: clustersummaries allowed, exact clusterreports denied.
	t.Run("tier2_summary_reader", func(t *testing.T) {
		d := EvaluateClusterReportAccess(ctx, ReportAccessChecker{
			Check: func(_ context.Context, _, res, _, _ string) (bool, bool) {
				return res == "clustersummaries", true
			},
		}, "fleet", "list")
		if d.Tier != ReportAccessSummaryD1 || !d.Allowed() || !d.Checked {
			t.Fatalf("got %+v, want Tier 2 summary D1", d)
		}
	})

	// Exact clusterreports check unanswered while clustersummaries is cached allowed -> folds into D1.
	t.Run("exact_budget_exhausted_after_summary_folds_into_d1", func(t *testing.T) {
		budget := readscope.NewAccessBudget(0)
		d := EvaluateClusterReportAccess(ctx, ReportAccessChecker{
			Budget: budget,
			Cached: func(_, res, _, _ string) (bool, bool) {
				if res == "clustersummaries" {
					return true, true
				}
				return false, false
			},
			Check: func(_ context.Context, _, res, _, _ string) (bool, bool) {
				return res == "clustersummaries", true
			},
		}, "fleet", "list")
		if d.Tier != ReportAccessSummaryD1 || !d.Allowed() || d.Checked {
			t.Fatalf("got %+v, want D1 summary access with Checked=false", d)
		}
	})

	// Tier 4a: neither allowed (checked denial).
	t.Run("tier4_denied", func(t *testing.T) {
		d := EvaluateClusterReportAccess(ctx, ReportAccessChecker{
			Check: func(_ context.Context, _, _, _, _ string) (bool, bool) {
				return false, true
			},
		}, "fleet", "list")
		if d.Tier != ReportAccessDenied || d.Allowed() || !d.Checked {
			t.Fatalf("got %+v, want Tier 4 checked denial", d)
		}
	})

	// Tier 4b: budget exhausted before summary check (unchecked denial).
	t.Run("tier4_budget_exhausted_before_summary", func(t *testing.T) {
		budget := readscope.NewAccessBudget(0)
		d := EvaluateClusterReportAccess(ctx, ReportAccessChecker{
			Budget: budget,
			Check: func(_ context.Context, _, _, _, _ string) (bool, bool) {
				return true, true
			},
		}, "fleet", "list")
		if d.Tier != ReportAccessDenied || d.Allowed() || d.Checked {
			t.Fatalf("got %+v, want Tier 4 unchecked denial", d)
		}
	})
}
