package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// Kinds whose objects can hold credentials, or that Radar otherwise reads only
// with exact per-namespace access, each resolve through a gate of their own.
func TestExactAccessGates(t *testing.T) {
	type read struct{ kind, group, want string }
	served := func(group, version string, namesByKind map[string]string) []APIResource {
		var out []APIResource
		for kind, name := range namesByKind {
			out = append(out, APIResource{Group: group, Version: version, Kind: kind, Name: name, Namespaced: kind != "ClusterGenerator", IsCRD: true, Verbs: []string{"list", "watch"}})
		}
		return out
	}
	withGet := func(resources []APIResource) []APIResource {
		for i := range resources {
			resources[i].Verbs = []string{"get", "list", "watch"}
		}
		return resources
	}
	join := func(parts ...[]APIResource) (out []APIResource) {
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}

	for _, gate := range []struct {
		name    string
		resolve func(*ResourceDiscovery, string, string) (schema.GroupVersionResource, bool)
		group   string
		served  []APIResource
		// reads with an empty want must not be gated.
		reads []read
		// gated maps each gated Kind to its resource; both spellings must
		// resolve from the group alone, before discovery has loaded.
		gated map[string]string
		// ungated is a resource of the same group that is not gated.
		ungated string
	}{
		{
			name: "ClickHouse", resolve: ClickHouseCredentialGVR, group: "clickhouse.altinity.com",
			served: served("clickhouse.altinity.com", "v1", map[string]string{
				"ClickHouseInstallation":          "clickhouseinstallations",
				"ClickHouseInstallationTemplate":  "clickhouseinstallationtemplates",
				"ClickHouseOperatorConfiguration": "clickhouseoperatorconfigurations",
				"ClickHouseBackup":                "clickhousebackups",
			}),
			reads: []read{
				{"clickhouseinstallations", "clickhouse.altinity.com", "clickhouseinstallations"},
				{"ClickHouseInstallation", "", "clickhouseinstallations"},
				{"ClickHouseInstallationTemplate", "clickhouse.altinity.com", "clickhouseinstallationtemplates"},
				{"clickhouseoperatorconfigurations", "clickhouse.altinity.com", "clickhouseoperatorconfigurations"},
				{"clickhousebackups", "clickhouse.altinity.com", ""},
				{"clickhousekeeperinstallations", "clickhouse-keeper.altinity.com", ""},
			},
			gated: map[string]string{
				"ClickHouseInstallation":          "clickhouseinstallations",
				"ClickHouseInstallationTemplate":  "clickhouseinstallationtemplates",
				"ClickHouseOperatorConfiguration": "clickhouseoperatorconfigurations",
			},
			ungated: "clickhousebackups",
		},
		{
			name: "kagent", resolve: KagentCredentialGVR, group: "api.kagent.dev",
			served: join(
				served("api.kagent.dev", "v1alpha3", map[string]string{
					"RemoteMCPServer": "remotemcpservers",
					"ModelConfig":     "modelconfigs",
					"Harness":         "harnesses",
					"SandboxTemplate": "sandboxtemplates",
					"Agent":           "agents",
				}),
				served("extensions.agents.x-k8s.io", "v1alpha1", map[string]string{"SandboxTemplate": "sandboxtemplates"}),
				served("kagent.dev", "v1alpha2", map[string]string{"ModelConfig": "modelconfigs"}),
			),
			reads: []read{
				{"remotemcpservers", "api.kagent.dev", "remotemcpservers"},
				{"RemoteMCPServer", "", "remotemcpservers"},
				{"modelconfigs", "api.kagent.dev", "modelconfigs"},
				{"ModelConfig", "api.kagent.dev", "modelconfigs"},
				{"harnesses", "api.kagent.dev", "harnesses"},
				{"Harness", "", "harnesses"},
				{"SandboxTemplate", "api.kagent.dev", "sandboxtemplates"},
				{"sandboxtemplates", "api.kagent.dev", "sandboxtemplates"},
				{"SandboxTemplate", "extensions.agents.x-k8s.io", ""},
				{"sandboxtemplates", "extensions.agents.x-k8s.io", ""},
				{"agents", "api.kagent.dev", ""},
				{"modelconfigs", "kagent.dev", ""},
			},
			gated: map[string]string{
				"RemoteMCPServer": "remotemcpservers",
				"ModelConfig":     "modelconfigs",
				"Harness":         "harnesses",
				"SandboxTemplate": "sandboxtemplates",
			},
			ungated: "agents",
		},
		{
			name: "External Secrets generators", resolve: ExternalSecretsGeneratorGVR, group: "generators.external-secrets.io",
			served: served("generators.external-secrets.io", "v1alpha1", map[string]string{
				"Fake":             "fakes",
				"GeneratorState":   "generatorstates",
				"ClusterGenerator": "clustergenerators",
				"Password":         "passwords",
				"Webhook":          "webhooks",
			}),
			reads: []read{
				{"fakes", "generators.external-secrets.io", "fakes"},
				{"Fake", "", "fakes"},
				{"GeneratorState", "generators.external-secrets.io", "generatorstates"},
				{"clustergenerators", "generators.external-secrets.io", "clustergenerators"},
				{"passwords", "generators.external-secrets.io", ""},
				{"Webhook", "", "webhooks"},
				{"externalsecrets", "external-secrets.io", ""},
			},
			gated: map[string]string{
				"Fake":             "fakes",
				"GeneratorState":   "generatorstates",
				"ClusterGenerator": "clustergenerators",
				"Webhook":          "webhooks",
			},
			ungated: "passwords",
		},
		{
			name: "Logging operator", resolve: LoggingOutputGVR, group: "logging.banzaicloud.io",
			served: served("logging.banzaicloud.io", "v1beta1", map[string]string{
				"Output":                "outputs",
				"ClusterOutput":         "clusteroutputs",
				"SyslogNGOutput":        "syslogngoutputs",
				"SyslogNGClusterOutput": "syslogngclusteroutputs",
				"Flow":                  "flows",
			}),
			reads: []read{
				{"outputs", "logging.banzaicloud.io", "outputs"},
				{"Output", "", "outputs"},
				{"ClusterOutput", "logging.banzaicloud.io", "clusteroutputs"},
				{"syslogngoutputs", "logging.banzaicloud.io", "syslogngoutputs"},
				{"SyslogNGClusterOutput", "", "syslogngclusteroutputs"},
				{"flows", "logging.banzaicloud.io", ""},
				{"outputs", "example.com", ""},
			},
			gated: map[string]string{
				"Output":                "outputs",
				"ClusterOutput":         "clusteroutputs",
				"SyslogNGOutput":        "syslogngoutputs",
				"SyslogNGClusterOutput": "syslogngclusteroutputs",
			},
			ungated: "flows",
		},
		{
			name: "MetalLB", resolve: MetalLBBGPPeerGVR, group: "metallb.io",
			served: join(
				served("metallb.io", "v1beta2", map[string]string{"BGPPeer": "bgppeers"}),
				served("metallb.io", "v1beta1", map[string]string{"IPAddressPool": "ipaddresspools"}),
			),
			reads: []read{
				{"bgppeers", "metallb.io", "bgppeers"},
				{"BGPPeer", "", "bgppeers"},
				{"ipaddresspools", "metallb.io", ""},
				{"bgppeers", "crd.projectcalico.org", ""},
			},
			gated:   map[string]string{"BGPPeer": "bgppeers"},
			ungated: "ipaddresspools",
		},
		{
			name: "Kueue beside another Workload", resolve: KueueWorkloadGVR, group: "kueue.x-k8s.io",
			served: withGet(join(
				served("kueue.x-k8s.io", "v1beta2", map[string]string{"Workload": "workloads", "LocalQueue": "localqueues"}),
				served("example.com", "v1", map[string]string{"Workload": "workloads"}),
			)),
			reads: []read{
				{"workloads", "kueue.x-k8s.io", "workloads"},
				{"Workload", "kueue.x-k8s.io", "workloads"},
				{"localqueues", "kueue.x-k8s.io", ""},
				{"workloads", "example.com", ""},
			},
			gated:   map[string]string{"Workload": "workloads"},
			ungated: "localqueues",
		},
		{
			name: "Kueue alone", resolve: KueueWorkloadGVR, group: "kueue.x-k8s.io",
			served: withGet(served("kueue.x-k8s.io", "v1beta2", map[string]string{"Workload": "workloads"})),
			reads: []read{
				{"workloads", "", "workloads"},
				{"Workload", "", "workloads"},
			},
			gated:   map[string]string{"Workload": "workloads"},
			ungated: "localqueues",
		},
	} {
		discover := func(t *testing.T, resources []APIResource) *ResourceDiscovery {
			t.Helper()
			if err := InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), resources); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(ResetTestDynamicState)
			return GetResourceDiscovery()
		}

		t.Run(gate.name+"/discovered", func(t *testing.T) {
			disc := discover(t, gate.served)
			for _, r := range append(gate.reads, read{"pods", "", ""}) {
				gvr, ok := gate.resolve(disc, r.kind, r.group)
				if ok != (r.want != "") || gvr.Resource != r.want || ok && gvr.Group != gate.group {
					t.Errorf("gate(%q, %q) = %v, %v; want resource %q", r.kind, r.group, gvr, ok, r.want)
				}
				group, resource := ExactNamespaceAccessResource(disc, r.kind, r.group)
				if (resource != "") != (r.want != "") || r.want != "" && group != gate.group {
					t.Errorf("ExactNamespaceAccessResource(%q, %q) = %s/%s, want gated %v", r.kind, r.group, group, resource, r.want != "")
				}
			}
		})

		// Before discovery knows the integration, a read naming its group is still checked.
		t.Run(gate.name+"/undiscovered", func(t *testing.T) {
			disc := discover(t, nil)
			for kind, resource := range gate.gated {
				for _, spelling := range []string{kind, resource} {
					if gvr, ok := gate.resolve(disc, spelling, gate.group); !ok || gvr.Resource != resource {
						t.Errorf("%s = %q, %v; want %s, true", spelling, gvr.Resource, ok, resource)
					}
				}
				if gvr, ok := gate.resolve(disc, resource, ""); ok {
					t.Errorf("%s with no group resolved to %v", resource, gvr)
				}
			}
			if gvr, ok := gate.resolve(disc, gate.ungated, gate.group); ok {
				t.Errorf("%s was gated as %v", gate.ungated, gvr)
			}
		})
	}
}
