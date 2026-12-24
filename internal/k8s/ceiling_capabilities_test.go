package k8s

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/topology"
)

type chartCeilingRule struct {
	Groups          []string `json:"groups"`
	Resources       []string `json:"resources"`
	Verbs           []string `json:"verbs"`
	NonResourceURLs []string `json:"nonResourceURLs"`
}

type chartCeiling struct {
	Always []chartCeilingRule `json:"always"`
	Read   struct {
		Cluster    []chartCeilingRule `json:"cluster"`
		Namespaced []chartCeilingRule `json:"namespaced"`
	} `json:"read"`
	Capabilities    map[string][]chartCeilingRule `json:"capabilities"`
	Catalogue       []string                      `json:"catalogue"`
	Collections     map[string][]string           `json:"collections"`
	CredentialKinds map[string]struct {
		Credential []string `json:"credential"`
		Other      []string `json:"other"`
	} `json:"credentialKinds"`
	BuiltinGroups []string `json:"builtinGroups"`
}

func readChartCeiling(t *testing.T) chartCeiling {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/helm/radar/files/impersonation-ceiling.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var chart chartCeiling
	if err := yaml.Unmarshal(raw, &chart); err != nil {
		t.Fatal(err)
	}
	return chart
}

type ceilingTuple struct {
	capability            Capability
	group, resource, verb string
}

func ceilingTuples(capability Capability, groups, resources, verbs []string, into map[ceilingTuple]bool) {
	for _, g := range groups {
		for _, r := range resources {
			for _, v := range verbs {
				into[ceilingTuple{capability, g, r, v}] = true
			}
		}
	}
}

// The Go table names the capability a refused request needs; the chart
// grants it. When they drift, Radar names the wrong fix.
func TestCeilingCapabilitiesMatchChart(t *testing.T) {
	chart := readChartCeiling(t)
	sections := map[string]Capability{"operate": CapabilityOperate, "shell": CapabilityShell, "secrets": CapabilitySecrets, "helm": capabilityHelm, "nodes": CapabilityNodes, "nodeDebug": CapabilityNodeDebug}
	want := map[ceilingTuple]bool{}
	for _, rules := range [][]chartCeilingRule{chart.Always, chart.Read.Cluster, chart.Read.Namespaced} {
		for _, r := range rules {
			if len(r.NonResourceURLs) == 0 {
				ceilingTuples(CapabilityRead, r.Groups, r.Resources, r.Verbs, want)
			}
		}
	}
	for name, rules := range chart.Capabilities {
		capability, ok := sections[name]
		if !ok {
			t.Errorf("chart capability %q has no entry in ceilingCapabilityRules", name)
			continue
		}
		for _, r := range rules {
			ceilingTuples(capability, r.Groups, r.Resources, r.Verbs, want)
		}
	}
	got := map[ceilingTuple]bool{}
	for _, r := range ceilingCapabilityRules {
		ceilingTuples(r.capability, r.groups, r.resources, r.verbs, got)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("chart grants %+v; add it to ceilingCapabilityRules", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("ceilingCapabilityRules has %+v, which the chart doesn't grant", k)
		}
	}
	if !slices.Equal(chart.Catalogue, ceilingCatalogue) {
		t.Errorf("catalogue drifted:\nchart %v\nGo    %v", chart.Catalogue, ceilingCatalogue)
	}
	if !slices.Equal(chart.BuiltinGroups, ceilingBuiltinGroups) {
		t.Errorf("builtinGroups drifted:\nchart %v\nGo    %v", chart.BuiltinGroups, ceilingBuiltinGroups)
	}
}

// The chart reads a kind that can hold credentials only with secrets, and
// Radar's own list says which kinds those are. A kind in one and not the
// other is either readable with edit alone or refused under the wrong name.
func TestCeilingCredentialKindsMatchRadarList(t *testing.T) {
	chart := readChartCeiling(t)
	radar := topology.ExactAccessCRDResources()
	radar[aicontext.TrivyGroup] = trivyCredentialResources
	credential := func(group, resource string) bool {
		return IsCredentialBearingDynamicGVR(schema.GroupVersionResource{Group: group, Resource: resource})
	}
	sorted := func(in []string) []string {
		out := slices.Clone(in)
		slices.Sort(out)
		return out
	}

	for group, resources := range radar {
		for _, r := range resources {
			if !credential(group, r) {
				t.Errorf("%s.%s is listed as holding credentials, but IsCredentialBearingDynamicGVR says it doesn't", r, group)
			}
		}
		if !slices.Equal(sorted(resources), sorted(chart.CredentialKinds[group].Credential)) {
			t.Errorf("%s: Radar's credential kinds are %v, the chart's credentialKinds has %v", group, sorted(resources), sorted(chart.CredentialKinds[group].Credential))
		}
	}
	collected := map[string]bool{}
	for _, groups := range chart.Collections {
		for _, g := range groups {
			collected[g] = true
		}
	}
	for group, kinds := range chart.CredentialKinds {
		if _, ok := radar[group]; !ok {
			t.Errorf("the chart's credentialKinds has %s, which holds no kind in Radar's list", group)
		}
		if !collected[group] {
			t.Errorf("the chart's credentialKinds has %s, which no collection lists, so its rules never render", group)
		}
		for _, r := range kinds.Other {
			if credential(group, r) {
				t.Errorf("the chart lets edit reach %s.%s, which can hold credentials", r, group)
			}
		}
		if !slices.Equal(kinds.Other, ceilingCredentialGroupKinds[group]) {
			t.Errorf("%s other kinds drifted:\nchart %v\nGo    %v", group, kinds.Other, ceilingCredentialGroupKinds[group])
		}
	}
	for group := range ceilingCredentialGroupKinds {
		if _, ok := chart.CredentialKinds[group]; !ok {
			t.Errorf("ceilingCredentialGroupKinds has %s, which the chart's credentialKinds doesn't", group)
		}
	}

	// Nothing else may reach them: no read or capability rule names one or
	// covers its group with a wildcard.
	rules := slices.Concat(chart.Always, chart.Read.Cluster, chart.Read.Namespaced)
	for _, capability := range chart.Capabilities {
		rules = append(rules, capability...)
	}
	for _, rule := range rules {
		for _, group := range rule.Groups {
			for _, r := range rule.Resources {
				base, _, _ := strings.Cut(r, "/")
				if _, credentialGroup := radar[group]; credential(group, base) || (credentialGroup || group == "*") && base == "*" {
					t.Errorf("chart rule %v %v reaches a kind that can hold credentials; only credentialKinds may", rule.Groups, rule.Resources)
				}
			}
		}
	}
}

func TestCeilingNeedFor(t *testing.T) {
	cases := []struct {
		name  string
		attrs authv1.ResourceAttributes
		want  string
		ok    bool
	}{
		{"restart", authv1.ResourceAttributes{Verb: "patch", Group: "apps", Resource: "deployments", Namespace: "shop"}, "operate in shop", true},
		{"argo sync", authv1.ResourceAttributes{Verb: "patch", Group: "argoproj.io", Resource: "applications", Namespace: "argocd"}, "operate in argocd", true},
		{"Sveltos Profile pause", authv1.ResourceAttributes{Verb: "patch", Group: "config.projectsveltos.io", Resource: "profiles", Namespace: "fleet"}, "operate in fleet", true},
		{"Sveltos ClusterProfile pause", authv1.ResourceAttributes{Verb: "patch", Group: "config.projectsveltos.io", Resource: "clusterprofiles"}, "", false},
		{"Sveltos report read", authv1.ResourceAttributes{Verb: "get", Group: "config.projectsveltos.io", Resource: "clusterreports", Namespace: "fleet"}, "secrets in fleet", true},
		{"Sveltos bundle write", authv1.ResourceAttributes{Verb: "patch", Group: "lib.projectsveltos.io", Resource: "configurationbundles", Namespace: "fleet"}, "edit and secrets in fleet", true},
		{"rollout promote", authv1.ResourceAttributes{Verb: "patch", Group: "argoproj.io", Resource: "rollouts", Subresource: "status", Namespace: "shop"}, "operate in shop", true},
		{"velero back up now", authv1.ResourceAttributes{Verb: "create", Group: "velero.io", Resource: "backups", Namespace: "velero"}, "operate in velero", true},
		{"certificate renew", authv1.ResourceAttributes{Verb: "update", Group: "cert-manager.io", Resource: "certificates", Subresource: "status", Namespace: "shop"}, "operate in shop", true},
		{"certificate renew preview read", authv1.ResourceAttributes{Verb: "get", Group: "cert-manager.io", Resource: "certificates", Namespace: "shop"}, "operate in shop", true},
		{"kueue stop", authv1.ResourceAttributes{Verb: "patch", Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "shop"}, "operate in shop", true},
		{"keda pause", authv1.ResourceAttributes{Verb: "patch", Group: "keda.sh", Resource: "scaledobjects", Namespace: "shop"}, "operate in shop", true},
		{"keda job pause preview read", authv1.ResourceAttributes{Verb: "get", Group: "keda.sh", Resource: "scaledjobs", Namespace: "shop"}, "operate in shop", true},
		{"kueue stop preview read", authv1.ResourceAttributes{Verb: "get", Group: "kueue.x-k8s.io", Resource: "workloads", Namespace: "shop"}, "operate in shop", true},
		{"external secret sync", authv1.ResourceAttributes{Verb: "patch", Group: "external-secrets.io", Resource: "externalsecrets", Namespace: "shop"}, "operate in shop", true},
		{"push secret sync preview read", authv1.ResourceAttributes{Verb: "get", Group: "external-secrets.io", Resource: "pushsecrets", Namespace: "shop"}, "operate in shop", true},
		{"pod evict", authv1.ResourceAttributes{Verb: "create", Resource: "pods", Subresource: "eviction", Namespace: "shop"}, "operate in shop", true},
		{"probe", authv1.ResourceAttributes{Verb: "get", Resource: "services", Subresource: "proxy", Namespace: "shop"}, "operate in shop", true},
		{"yaml apply", authv1.ResourceAttributes{Verb: "patch", Resource: "configmaps", Namespace: "shop"}, "edit in shop", true},
		{"yaml delete of a CRD object", authv1.ResourceAttributes{Verb: "delete", Group: "cert-manager.io", Resource: "certificates", Namespace: "shop"}, "edit in shop", true},
		{"cnpg destroy instance", authv1.ResourceAttributes{Verb: "delete", Resource: "persistentvolumeclaims", Namespace: "db"}, "edit in db", true},
		{"terminal", authv1.ResourceAttributes{Verb: "create", Resource: "pods", Subresource: "exec", Namespace: "shop"}, "shell in shop", true},
		{"debug container", authv1.ResourceAttributes{Verb: "update", Resource: "pods", Subresource: "ephemeralcontainers", Namespace: "shop"}, "shell in shop", true},
		{"secret value", authv1.ResourceAttributes{Verb: "get", Resource: "secrets", Namespace: "argocd"}, "secrets in argocd", true},
		{"helm release write", authv1.ResourceAttributes{Verb: "create", Resource: "secrets", Namespace: "staging"}, "edit and secrets in staging", true},
		{"cordon", authv1.ResourceAttributes{Verb: "patch", Resource: "nodes", Name: "n1"}, "nodes", true},
		{"node proxy", authv1.ResourceAttributes{Verb: "get", Resource: "nodes", Subresource: "proxy", Name: "n1"}, "", false},
		{"drain pod list", authv1.ResourceAttributes{Verb: "list", Resource: "pods"}, "nodes", true},
		{"node debug pod", authv1.ResourceAttributes{Verb: "create", Resource: "pods", Namespace: "default"}, "edit in default", true},
		{"logs", authv1.ResourceAttributes{Verb: "get", Resource: "pods", Subresource: "log", Namespace: "shop"}, "", false},
		{"substrate token", authv1.ResourceAttributes{Verb: "create", Resource: "serviceaccounts", Subresource: "token", Name: "ate-client", Namespace: "ate-system"}, "operate in ate-system", true},
		{"velero download", authv1.ResourceAttributes{Verb: "create", Group: "velero.io", Resource: "downloadrequests", Namespace: "velero"}, "operate in velero", true},
		{"pod list in a namespace", authv1.ResourceAttributes{Verb: "list", Resource: "pods", Namespace: "shop"}, "", false},
		{"namespace delete", authv1.ResourceAttributes{Verb: "delete", Resource: "namespaces", Name: "shop"}, "", false},
		{"rbac write", authv1.ResourceAttributes{Verb: "create", Group: "rbac.authorization.k8s.io", Resource: "rolebindings", Namespace: "shop"}, "", false},
		{"service account", authv1.ResourceAttributes{Verb: "create", Resource: "serviceaccounts", Namespace: "shop"}, "", false},
		{"helm release secret patch", authv1.ResourceAttributes{Verb: "patch", Resource: "secrets", Namespace: "shop"}, "edit and secrets in shop", true},
		{"BGP peer read", authv1.ResourceAttributes{Verb: "get", Group: "metallb.io", Resource: "bgppeers", Namespace: "metallb-system"}, "secrets in metallb-system", true},
		{"BGP peer list", authv1.ResourceAttributes{Verb: "list", Group: "metallb.io", Resource: "bgppeers", Namespace: "metallb-system"}, "secrets in metallb-system", true},
		{"BGP peer yaml apply", authv1.ResourceAttributes{Verb: "patch", Group: "metallb.io", Resource: "bgppeers", Namespace: "metallb-system"}, "edit and secrets in metallb-system", true},
		{"BGP peer delete", authv1.ResourceAttributes{Verb: "delete", Group: "metallb.io", Resource: "bgppeers", Namespace: "metallb-system"}, "edit and secrets in metallb-system", true},
		{"BGP peer status", authv1.ResourceAttributes{Verb: "patch", Group: "metallb.io", Resource: "bgppeers", Subresource: "status", Namespace: "metallb-system"}, "", false},
		{"kagent model config read", authv1.ResourceAttributes{Verb: "get", Group: "api.kagent.dev", Resource: "modelconfigs", Namespace: "kagent"}, "secrets in kagent", true},
		{"logging output yaml apply", authv1.ResourceAttributes{Verb: "update", Group: "logging.banzaicloud.io", Resource: "outputs", Namespace: "logging"}, "edit and secrets in logging", true},
		{"exposed secret report read", authv1.ResourceAttributes{Verb: "get", Group: "aquasecurity.github.io", Resource: "exposedsecretreports", Namespace: "shop"}, "secrets in shop", true},
		{"Sveltos report read", authv1.ResourceAttributes{Verb: "get", Group: "config.projectsveltos.io", Resource: "clusterreports", Namespace: "fleet"}, "secrets in fleet", true},
		{"cluster-scoped credential kind read", authv1.ResourceAttributes{Verb: "get", Group: "generators.external-secrets.io", Resource: "clustergenerators", Name: "g"}, "", false},
		{"BGP peer list across namespaces", authv1.ResourceAttributes{Verb: "list", Group: "metallb.io", Resource: "bgppeers"}, "", false},
		{"cluster-scoped credential kind write", authv1.ResourceAttributes{Verb: "patch", Group: "generators.external-secrets.io", Resource: "clustergenerators"}, "", false},
		{"address pool yaml apply", authv1.ResourceAttributes{Verb: "patch", Group: "metallb.io", Resource: "ipaddresspools", Namespace: "metallb-system"}, "edit in metallb-system", true},
		{"vulnerability report delete", authv1.ResourceAttributes{Verb: "delete", Group: "aquasecurity.github.io", Resource: "vulnerabilityreports", Namespace: "shop"}, "edit in shop", true},
		{"kind edit doesn't name in a credential group", authv1.ResourceAttributes{Verb: "patch", Group: "metallb.io", Resource: "communities", Namespace: "metallb-system"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			need, ok := CeilingNeedFor(tc.attrs)
			if ok != tc.ok || (ok && need.String() != tc.want) {
				t.Fatalf("CeilingNeedFor = %q, %v; want %q, %v", need.String(), ok, tc.want, tc.ok)
			}
		})
	}
}

// Reads Radar sends as the person outside any grant. Each must be in the read
// list, or constrained mode refuses it.
func TestCeilingReadListCoversLiveReads(t *testing.T) {
	for _, tc := range []struct{ name, group, resource, verb string }{
		{"issue recovery pod list", "", "pods", "list"},
		{"issue recovery pod", "", "pods", "get"},
		{"issue recovery Deployment", "apps", "deployments", "get"},
		{"issue recovery StatefulSet", "apps", "statefulsets", "get"},
		{"issue recovery DaemonSet", "apps", "daemonsets", "get"},
		{"issue recovery PVC", "", "persistentvolumeclaims", "get"},
		{"issue recovery Node", "", "nodes", "get"},
		{"issue recovery Service", "", "services", "get"},
		{"historical ReplicaSet detail", "apps", "replicasets", "get"},
		{"Sveltos Profile refresh", "config.projectsveltos.io", "profiles", "get"},
		{"Sveltos ClusterProfile refresh", "config.projectsveltos.io", "clusterprofiles", "get"},
		{"drain plan Node", "", "nodes", "get"},
		{"drain plan PodDisruptionBudgets", "policy", "poddisruptionbudgets", "list"},
	} {
		if !slices.ContainsFunc(ceilingCapabilityRules, func(r ceilingCapabilityRule) bool {
			return r.capability == CapabilityRead && slices.Contains(r.groups, tc.group) && slices.Contains(r.resources, tc.resource) && slices.Contains(r.verbs, tc.verb)
		}) {
			t.Errorf("%s: %s %s.%s is not in the read list", tc.name, tc.verb, tc.resource, tc.group)
		}
	}
}

// The node debug handlers mark their requests; the same pod create from YAML
// apply still needs edit.
func TestCeilingNeedForNodeDebugRequest(t *testing.T) {
	create := authv1.ResourceAttributes{Verb: "create", Resource: "pods", Namespace: "default"}
	if need, ok := ceilingNeedForRequest(WithNodeDebugRequest(context.Background()), create); !ok || need.String() != "node-debug" {
		t.Fatalf("marked = %q, %v", need.String(), ok)
	}
	if need, ok := ceilingNeedForRequest(context.Background(), create); !ok || need.String() != "edit in default" {
		t.Fatalf("unmarked = %q, %v", need.String(), ok)
	}
	if need, ok := ceilingNeedForRequest(WithNodeDebugRequest(context.Background()), authv1.ResourceAttributes{Verb: "patch", Group: "apps", Resource: "deployments", Namespace: "default"}); !ok || need.String() != "operate in default" {
		t.Fatalf("marked, not a node debug request = %q, %v", need.String(), ok)
	}
}

func TestCapabilityNeedsAndRefusals(t *testing.T) {
	var needs map[string]CeilingNeed
	addCeilingNeed(&needs, "helmWrite", ReasonRadarCeiling, "shop", "", "secrets", "create")
	addCeilingNeed(&needs, "exec", ReasonRadarCeiling, "shop", "", "pods/exec", "create")
	addCeilingNeed(&needs, "logs", ReasonUserDenied, "shop", "", "pods/log", "get")
	if len(needs) != 2 || needs["helmWrite"].String() != "edit and secrets in shop" || needs["exec"].String() != "shell in shop" {
		t.Fatalf("needs = %+v", needs)
	}

	caps := &Capabilities{Reasons: map[string]AccessReason{"helmWrite": ReasonRadarCeiling}, Needs: map[string]CeilingNeed{"helmWrite": {Capabilities: []string{"edit", "secrets"}}}}
	MergeCapabilityReasons(caps, &NamespaceCapabilities{Reasons: map[string]AccessReason{"helmWrite": ReasonRadarCeiling}, Needs: needs})
	if caps.Needs["helmWrite"].String() != "edit and secrets in shop" {
		t.Fatalf("merged need = %+v", caps.Needs)
	}
	caps.HelmWrite = true
	MergeCapabilityReasons(caps, &NamespaceCapabilities{Reasons: map[string]AccessReason{}})
	if _, ok := caps.Needs["helmWrite"]; ok {
		t.Fatalf("an allowed capability kept its need: %+v", caps.Needs)
	}

	need := needs["helmWrite"]
	if r := RefusalForReason(ReasonRadarCeiling, &need, nil); r == nil || r.Code != ErrorCodeRadarCeiling || r.Status != 403 || r.Message != RadarCeilingMessage+": needs edit and secrets in shop." {
		t.Fatalf("ceiling refusal = %+v", r)
	}
	if r := RefusalForReason(ReasonImpersonationUnavailable, nil, nil); r == nil || r.Status != 503 {
		t.Fatalf("unavailable refusal = %+v", r)
	}
	if r := RefusalForReason(ReasonUserDenied, nil, nil); r != nil {
		t.Fatalf("the user's own denial is not Radar's: %+v", r)
	}
}
