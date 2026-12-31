package k8s

import (
	"context"
	"slices"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// Capability is one of the ceiling's capabilities an operator grants per
// namespace in the Helm chart (auth.impersonation.grants).
type Capability string

const (
	CapabilityRead    Capability = "read"
	CapabilityOperate Capability = "operate"
	CapabilityEdit    Capability = "edit"
	CapabilityShell   Capability = "shell"
	CapabilitySecrets Capability = "secrets"
	CapabilityNodes   Capability = "nodes"
	// CapabilityNodeDebug is cluster-wide like nodes, though the chart binds it
	// only in default, where Radar creates node debug pods.
	CapabilityNodeDebug Capability = "node-debug"

	// Rendered by the chart where edit and secrets meet, never granted on its own.
	capabilityHelm Capability = "helm"
)

type ceilingCapabilityRule struct {
	capability Capability
	groups     []string
	resources  []string
	verbs      []string
}

// ceilingCapabilityRules mirrors the rules of the chart's ceiling data
// (deploy/helm/radar/files/impersonation-ceiling.yaml), as written there:
// TestCeilingCapabilitiesMatchChart fails when the two drift. The order is
// the lookup order, most specific first.
var ceilingCapabilityRules = []ceilingCapabilityRule{
	{capabilityHelm, []string{""}, []string{"secrets"}, []string{"create", "update", "patch", "delete"}},
	{CapabilitySecrets, []string{""}, []string{"secrets"}, []string{"get", "list"}},
	{CapabilityShell, []string{""}, []string{"pods/exec"}, []string{"get", "create"}},
	{CapabilityShell, []string{""}, []string{"pods/ephemeralcontainers"}, []string{"update"}},
	{CapabilityNodes, []string{""}, []string{"nodes"}, []string{"patch"}},
	{CapabilityNodes, []string{""}, []string{"pods"}, []string{"list"}},
	{CapabilityNodes, []string{""}, []string{"pods/eviction"}, []string{"create"}},
	{CapabilityNodeDebug, []string{""}, []string{"pods"}, []string{"create", "get", "delete"}},
	{CapabilityNodeDebug, []string{""}, []string{"pods/exec"}, []string{"get", "create"}},
	{CapabilityOperate, []string{"apps"}, []string{"deployments", "statefulsets", "daemonsets"}, []string{"patch"}},
	{CapabilityOperate, []string{"apps"}, []string{"replicasets"}, []string{"patch"}},
	{CapabilityOperate, []string{""}, []string{"podtemplates"}, []string{"patch"}},
	{CapabilityOperate, []string{"batch"}, []string{"cronjobs"}, []string{"patch"}},
	{CapabilityOperate, []string{"batch"}, []string{"jobs"}, []string{"create", "delete"}},
	{CapabilityOperate, []string{""}, []string{"pods/eviction"}, []string{"create"}},
	{CapabilityOperate, []string{""}, []string{"services/proxy", "pods/proxy"}, []string{"get"}},
	{CapabilityOperate, []string{"argoproj.io"}, []string{"rollouts", "rollouts/status"}, []string{"patch"}},
	{CapabilityOperate, []string{"argoproj.io"}, []string{"workflows", "workflowtemplates"}, []string{"get", "patch", "create"}},
	{CapabilityOperate, []string{"argoproj.io"}, []string{"applications"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"source.toolkit.fluxcd.io"}, []string{"gitrepositories", "ocirepositories", "helmrepositories", "helmcharts", "buckets"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"kustomize.toolkit.fluxcd.io"}, []string{"kustomizations"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"helm.toolkit.fluxcd.io"}, []string{"helmreleases"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"notification.toolkit.fluxcd.io"}, []string{"alerts"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"cert-manager.io"}, []string{"certificates"}, []string{"get"}},
	{CapabilityOperate, []string{"cert-manager.io"}, []string{"certificates/status"}, []string{"update"}},
	{CapabilityOperate, []string{"kueue.x-k8s.io"}, []string{"workloads"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"keda.sh"}, []string{"scaledobjects", "scaledjobs"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"external-secrets.io"}, []string{"externalsecrets", "pushsecrets"}, []string{"get", "patch"}},
	{CapabilityOperate, []string{"velero.io"}, []string{"backups"}, []string{"create"}},
	{CapabilityOperate, []string{"velero.io"}, []string{"schedules"}, []string{"patch"}},
	{CapabilityOperate, []string{"velero.io"}, []string{"deletebackuprequests"}, []string{"create"}},
	{CapabilityOperate, []string{"velero.io"}, []string{"downloadrequests"}, []string{"create", "get", "delete"}},
	{CapabilityOperate, []string{"postgresql.cnpg.io"}, []string{"clusters", "clusters/status", "scheduledbackups", "poolers"}, []string{"patch"}},
	{CapabilityOperate, []string{"postgresql.cnpg.io"}, []string{"backups", "clusters"}, []string{"create"}},
	{CapabilityOperate, []string{"kargo.akuity.io"}, []string{"promotions"}, []string{"create"}},
	{CapabilityOperate, []string{""}, []string{"pods"}, []string{"delete"}},
	{CapabilityOperate, []string{""}, []string{"serviceaccounts/token"}, []string{"create"}},
	{CapabilityRead, []string{"authentication.k8s.io"}, []string{"selfsubjectreviews"}, []string{"create"}},
	{CapabilityRead, []string{"authorization.k8s.io"}, []string{"selfsubjectaccessreviews", "selfsubjectrulesreviews", "subjectaccessreviews"}, []string{"create"}},
	{CapabilityRead, []string{""}, []string{"nodes"}, []string{"get", "list"}},
	{CapabilityRead, []string{""}, []string{"namespaces"}, []string{"get", "list"}},
	{CapabilityRead, []string{"metrics.k8s.io"}, []string{"nodes"}, []string{"list"}},
	{CapabilityRead, []string{"admissionregistration.k8s.io"}, []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations"}, []string{"get", "list"}},
	{CapabilityRead, []string{"apiextensions.k8s.io"}, []string{"customresourcedefinitions"}, []string{"list"}},
	{CapabilityRead, []string{"apiregistration.k8s.io"}, []string{"apiservices"}, []string{"list"}},
	{CapabilityRead, []string{"storage.k8s.io"}, []string{"csidrivers"}, []string{"list"}},
	{CapabilityRead, []string{"networking.k8s.io"}, []string{"ingressclasses"}, []string{"list"}},
	{CapabilityRead, []string{"node.k8s.io"}, []string{"runtimeclasses"}, []string{"list"}},
	{CapabilityRead, []string{"policy"}, []string{"podsecuritypolicies"}, []string{"list"}},
	{CapabilityRead, []string{"flowcontrol.apiserver.k8s.io"}, []string{"flowschemas", "prioritylevelconfigurations"}, []string{"list"}},
	{CapabilityRead, []string{"rbac.authorization.k8s.io"}, []string{"clusterroles", "clusterrolebindings"}, []string{"list"}},
	{CapabilityRead, []string{"cert-manager.io"}, []string{"clusterissuers"}, []string{"get"}},
	{CapabilityRead, []string{""}, []string{"pods/log"}, []string{"get"}},
	{CapabilityRead, []string{""}, []string{"pods"}, []string{"get", "list"}},
	{CapabilityRead, []string{""}, []string{"configmaps"}, []string{"get", "list"}},
	{CapabilityRead, []string{""}, []string{"events", "services", "endpoints", "persistentvolumeclaims", "podtemplates"}, []string{"get", "list"}},
	{CapabilityRead, []string{"apps"}, []string{"deployments", "statefulsets", "daemonsets", "replicasets", "controllerrevisions"}, []string{"get", "list"}},
	{CapabilityRead, []string{"batch"}, []string{"jobs", "cronjobs"}, []string{"get", "list"}},
	{CapabilityRead, []string{"autoscaling"}, []string{"horizontalpodautoscalers"}, []string{"list"}},
	{CapabilityRead, []string{"policy"}, []string{"poddisruptionbudgets"}, []string{"list"}},
	{CapabilityRead, []string{"coordination.k8s.io"}, []string{"leases"}, []string{"get"}},
	{CapabilityRead, []string{"discovery.k8s.io"}, []string{"endpointslices"}, []string{"list"}},
	{CapabilityRead, []string{"networking.k8s.io"}, []string{"ingresses", "networkpolicies"}, []string{"list"}},
	{CapabilityRead, []string{"storage.k8s.io"}, []string{"csistoragecapacities"}, []string{"list"}},
	{CapabilityRead, []string{"rbac.authorization.k8s.io"}, []string{"roles", "rolebindings"}, []string{"list"}},
	{CapabilityRead, []string{"scheduling.k8s.io"}, []string{"workloads", "podgroups"}, []string{"list"}},
	{CapabilityRead, []string{"metrics.k8s.io"}, []string{"pods"}, []string{"list"}},
	{CapabilityRead, []string{"argoproj.io"}, []string{"rollouts", "analysisruns", "applications"}, []string{"get", "list"}},
	{CapabilityRead, []string{"source.toolkit.fluxcd.io"}, []string{"gitrepositories", "ocirepositories", "helmrepositories", "helmcharts", "buckets"}, []string{"get"}},
	{CapabilityRead, []string{"kustomize.toolkit.fluxcd.io"}, []string{"kustomizations"}, []string{"get"}},
	{CapabilityRead, []string{"helm.toolkit.fluxcd.io"}, []string{"helmreleases"}, []string{"get"}},
	{CapabilityRead, []string{"notification.toolkit.fluxcd.io"}, []string{"alerts"}, []string{"get"}},
	{CapabilityRead, []string{"ray.io"}, []string{"rayclusters"}, []string{"get"}},
	{CapabilityRead, []string{"cert-manager.io"}, []string{"issuers"}, []string{"get"}},
	{CapabilityRead, []string{"cert-manager.io"}, []string{"certificates"}, []string{"list"}},
	{CapabilityRead, []string{"visibility.kueue.x-k8s.io"}, []string{"localqueues/pendingworkloads"}, []string{"get"}},
	{CapabilityRead, []string{"velero.io"}, []string{"backups", "restores", "deletebackuprequests"}, []string{"get", "list"}},
	{CapabilityRead, []string{"postgresql.cnpg.io"}, []string{"clusters", "backups", "scheduledbackups", "poolers", "databases", "publications", "subscriptions", "failoverquorums"}, []string{"get", "list"}},
	{CapabilityRead, []string{"barmancloud.cnpg.io"}, []string{"objectstores"}, []string{"get", "list"}},
	{CapabilityRead, []string{"kargo.akuity.io"}, []string{"stages", "freights", "promotions"}, []string{"get", "list"}},
}

// ceilingCatalogue and ceilingBuiltinGroups mirror the chart's catalogue and
// builtinGroups: edit writes the catalogue and every CRD group, except the
// kinds that can hold credentials.
var (
	ceilingCatalogue = []string{"configmaps", "endpoints", "persistentvolumeclaims", "pods", "replicationcontrollers", "services", "deployments.apps", "daemonsets.apps", "replicasets.apps", "statefulsets.apps", "horizontalpodautoscalers.autoscaling", "jobs.batch", "cronjobs.batch", "poddisruptionbudgets.policy", "ingresses.networking.k8s.io", "networkpolicies.networking.k8s.io"}

	ceilingBuiltinGroups = []string{"", "core", "admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io", "apps", "authentication.k8s.io", "authorization.k8s.io", "autoscaling", "batch", "certificates.k8s.io", "coordination.k8s.io", "discovery.k8s.io", "events.k8s.io", "extensions", "flowcontrol.apiserver.k8s.io", "internal.apiserver.k8s.io", "networking.k8s.io", "node.k8s.io", "policy", "rbac.authorization.k8s.io", "resource.k8s.io", "scheduling.k8s.io", "storage.k8s.io", "storagemigration.k8s.io"}
)

// ceilingCredentialGroupKinds mirrors the `other` lists of the chart's
// credentialKinds: in an API group with kinds that can hold credentials
// (IsCredentialBearingDynamicGVR), the kinds edit writes. Any other kind of
// those groups is outside the ceiling.
var ceilingCredentialGroupKinds = map[string][]string{
	"agentgateway.dev":               {},
	"api.kagent.dev":                 {"agents", "agenttemplates", "modelproviderconfigs", "egresspolicies"},
	"aquasecurity.github.io":         {"vulnerabilityreports", "clustervulnerabilityreports", "configauditreports", "clusterconfigauditreports", "rbacassessmentreports", "clusterrbacassessmentreports", "infraassessmentreports", "clusterinfraassessmentreports", "sbomreports", "clustersbomreports", "clustercompliancereports"},
	"clickhouse.altinity.com":        {"clickhousebackups", "clickhousebackupschedules", "clickhouserestores"},
	"config.projectsveltos.io":       {"clusterprofiles", "profiles", "clustersummaries"},
	"generators.external-secrets.io": {"acraccesstokens", "beyondtrustworkloadcredentialsdynamicsecrets", "cloudsmithaccesstokens", "ecrauthorizationtokens", "gcraccesstokens", "githubaccesstokens", "gitlabdeploytokens", "grafanas", "mfas", "passwords", "quayaccesstokens", "sshkeys", "stssessiontokens", "uuids", "vaultdynamicsecrets"},
	"kargo.akuity.io":                {"freights", "promotionrequests", "promotions", "promotiontasks", "stages", "targets", "warehouses", "projects", "clusterpromotiontasks"},
	"lib.projectsveltos.io":          {"sveltosclusters", "sets", "clustersets", "classifiers", "managementclusterclassifiers", "classifierreports", "managementclusterclassifierreports"},
	"logging.banzaicloud.io":         {"loggings", "flows", "clusterflows", "syslogngflows", "syslogngclusterflows", "fluentbitagents", "fluentdconfigs", "syslogngconfigs", "axosyslogs", "loggingroutes"},
	"metallb.io":                     {"ipaddresspools", "l2advertisements", "bgpadvertisements", "configurationstates", "servicel2statuses", "servicebgpstatuses"},
}

var ceilingWriteVerbs = []string{"create", "update", "patch", "delete"}

// CeilingNeed is what an operator would grant for the ceiling to allow a
// request.
type CeilingNeed = pkgauth.CeilingNeed

func need(namespace string, capabilities ...Capability) CeilingNeed {
	out := CeilingNeed{Namespace: namespace}
	for _, c := range capabilities {
		out.Capabilities = append(out.Capabilities, string(c))
	}
	return out
}

// CeilingNeedFor maps a request the ceiling refused to the capability that
// would allow it. ok is false for a request no grant can allow: a read
// (always on, so refused only outside rbac.namespaces or for a kind the read
// list leaves out), a cluster-scoped write (auth.impersonation.clusterScoped
// or extraRules), or a type no capability covers (RBAC, ServiceAccounts,
// webhooks, CRDs, and in an API group with kinds that can hold credentials,
// a kind the chart doesn't name).
func CeilingNeedFor(a authv1.ResourceAttributes) (CeilingNeed, bool) {
	resource := a.Resource
	if a.Subresource != "" {
		resource += "/" + a.Subresource
	}
	// A custom resource that can hold credentials follows Secrets: secrets
	// reads it, and a write needs edit as well. Both are bound per namespace,
	// so no grant allows a cluster-scoped kind or a list across namespaces.
	if IsCredentialBearingDynamicGVR(schema.GroupVersionResource{Group: a.Group, Resource: a.Resource}) {
		switch {
		case a.Subresource != "" || a.Namespace == "":
		case a.Verb == "get" || a.Verb == "list":
			return need(a.Namespace, CapabilitySecrets), true
		case slices.Contains(ceilingWriteVerbs, a.Verb):
			return need(a.Namespace, CapabilityEdit, CapabilitySecrets), true
		}
		return CeilingNeed{}, false
	}
	for _, rule := range ceilingCapabilityRules {
		if !slices.Contains(rule.groups, a.Group) || !slices.Contains(rule.resources, resource) || !slices.Contains(rule.verbs, a.Verb) {
			continue
		}
		switch rule.capability {
		case CapabilityRead:
			return CeilingNeed{}, false
		case CapabilityNodeDebug:
			// The same requests from YAML apply or a terminal need edit or
			// shell; only a request marked as node debug names node-debug.
			continue
		case CapabilityNodes:
			// Nodes also grants namespaced kinds across every namespace, for
			// drain; in one namespace, operate or read names the need.
			if a.Namespace != "" && a.Resource != "nodes" {
				continue
			}
			return need("", CapabilityNodes), true
		case capabilityHelm:
			return need(a.Namespace, CapabilityEdit, CapabilitySecrets), true
		}
		return need(a.Namespace, rule.capability), true
	}
	if a.Namespace == "" || !slices.Contains(ceilingWriteVerbs, a.Verb) {
		return CeilingNeed{}, false
	}
	typeName := a.Resource
	if a.Group != "" {
		typeName += "." + a.Group
	}
	if others, ok := ceilingCredentialGroupKinds[a.Group]; ok {
		if a.Subresource == "" && slices.Contains(others, a.Resource) {
			return need(a.Namespace, CapabilityEdit), true
		}
		return CeilingNeed{}, false
	}
	if (a.Subresource == "" && slices.Contains(ceilingCatalogue, typeName)) || !slices.Contains(ceilingBuiltinGroups, a.Group) {
		return need(a.Namespace, CapabilityEdit), true
	}
	return CeilingNeed{}, false
}

type nodeDebugRequestKey struct{}

// WithNodeDebugRequest marks ctx as creating or removing a node debug pod, so
// the ceiling's refusal names node-debug rather than edit or shell.
func WithNodeDebugRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, nodeDebugRequestKey{}, true)
}

func ceilingNeedForRequest(ctx context.Context, a authv1.ResourceAttributes) (CeilingNeed, bool) {
	if marked, _ := ctx.Value(nodeDebugRequestKey{}).(bool); marked {
		resource := a.Resource
		if a.Subresource != "" {
			resource += "/" + a.Subresource
		}
		for _, rule := range ceilingCapabilityRules {
			if rule.capability == CapabilityNodeDebug && slices.Contains(rule.groups, a.Group) && slices.Contains(rule.resources, resource) && slices.Contains(rule.verbs, a.Verb) {
				return need("", CapabilityNodeDebug), true
			}
		}
	}
	return CeilingNeedFor(a)
}
