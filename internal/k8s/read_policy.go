package k8s

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// RequiresExactNamespaceAccess reports whether namespace visibility alone is
// insufficient to read the resolved resource. Trivy findings can quote secrets,
// MetalLB BGPPeers can hold session passwords, some kagent kinds can hold
// literal request headers or runtime environment credentials, some External
// Secrets generator, Logging operator output and ClickHouse kinds can hold
// literal secret values. Kargo ProjectConfigs and ClusterConfigs publish their
// webhook receivers' secret URLs. Sveltos reports and bundles can include Secret data,
// and ClusterConfigurations list other teams' deployments. Kueue Workloads
// match the queue views' exact per-namespace RBAC gate.
func RequiresExactNamespaceAccess(gvr schema.GroupVersionResource) bool {
	return topology.ExactAccessCRD(gvr) ||
		gvr.Group == "" && (gvr.Resource == "secrets" || gvr.Resource == "limitranges") ||
		gvr.Group == "rbac.authorization.k8s.io" && (gvr.Resource == "roles" || gvr.Resource == "rolebindings") ||
		gvr.Group == kueueGroup && gvr.Resource == "workloads"
}

// IsCredentialBearingDynamicGVR reports whether dynamic objects of gvr may
// carry inline credentials or secret material and must therefore bypass
// string-value interning in the dynamic cache. Built on topology.ExactAccessCRD
// so new credential-bearing CRD groups are covered automatically, while
// excluding non-secret Trivy report kinds (VulnerabilityReport, etc.) whose
// repeated CVE/package strings are safe to deduplicate.
func IsCredentialBearingDynamicGVR(gvr schema.GroupVersionResource) bool {
	if gvr.Group == aicontext.TrivyGroup {
		return slices.Contains(trivyCredentialResources, gvr.Resource)
	}
	return topology.ExactAccessCRD(gvr)
}

// trivyCredentialResources are the Trivy reports that can quote a secret.
var trivyCredentialResources = []string{"exposedsecretreports", "clusterexposedsecretreports"}

// ExactNamespaceAccessResource resolves the resource needing the caller's own
// permission beyond namespace visibility. Only resource == "" means no exact gate; an empty group names the core API.
func ExactNamespaceAccessResource(disc *ResourceDiscovery, kind, requestedGroup string) (group, resource string) {
	gvr, ok := BuiltinGVRAnyGroup(kind)
	ok = ok && (requestedGroup == "" || requestedGroup == gvr.Group)
	if !ok {
		gvr, ok = ExactAccessCRDGVR(disc, kind, requestedGroup)
	}
	if ok && RequiresExactNamespaceAccess(gvr) {
		return gvr.Group, gvr.Resource
	}
	return "", ""
}

// ExactNamespaceAccessNode is ExactNamespaceAccessResource for a namespaced
// neighborhood node, read from the served resource the walk records on it.
// resolved is false when the node's kind may need that permission but the node
// records no resource to check it against; the caller must deny the node.
func ExactNamespaceAccessNode(n *topology.Node) (group, resource string, resolved bool) {
	apiVersion, _ := n.Data["apiVersion"].(string)
	resource, _ = n.Data["resource"].(string)
	group = resourceid.GroupFromAPIVersion(apiVersion)
	if resource == "" {
		kind, _ := n.Data["resourceKind"].(string)
		b, builtin := resourceid.BuiltinForKind(kind)
		exact := group == aicontext.TrivyGroup || group == metalLBGroup && strings.EqualFold(kind, "BGPPeer") || isKueueWorkloadKind(group, kind) || isKagentCredentialKind(group, kind) || isAgentgatewayCredentialKind(group, kind) || isExternalSecretsGeneratorKind(group, kind) || isLoggingOutputKind(group, kind) || isClickHouseCredentialKind(group, kind) || isKargoCredentialKind(group, kind) || isSveltosExactKind(group, kind) || builtin && b.Group == group && RequiresExactNamespaceAccess(schema.GroupVersionResource{Group: b.Group, Resource: b.Resource})
		return "", "", !exact
	}
	if RequiresExactNamespaceAccess(schema.GroupVersionResource{Group: group, Resource: resource}) {
		return group, resource, true
	}
	return "", "", true
}
