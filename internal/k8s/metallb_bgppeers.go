package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

const metalLBGroup = "metallb.io"

// MetalLBBGPPeerGVR resolves a read of kind (with an optional API group) the
// way the dynamic list and get paths do, and reports whether it reads MetalLB's
// BGPPeers. A peer's spec can hold the BGP session password inline, so read
// paths authorize them per kind, like Secrets. Calico's BGPPeer shares the kind
// in another group and is not matched.
func MetalLBBGPPeerGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	metalLB := strings.EqualFold(group, metalLBGroup)
	if group != "" && !metalLB {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if metalLB && (strings.EqualFold(kind, "BGPPeer") || strings.EqualFold(kind, "bgppeers")) {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: metalLBGroup, Resource: "bgppeers"}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != metalLBGroup || gvr.Resource != "bgppeers" {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}

// ExactAccessCRDGVR reports whether a read resolves to a custom resource that
// read paths authorize per kind: Trivy Operator reports, MetalLB BGPPeers,
// Kueue Workloads, credential-bearing kagent, External Secrets generator,
// Logging operator output and ClickHouse kinds, and Sveltos ClusterReports and
// ClusterConfigurations.
func ExactAccessCRDGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	if gvr, ok := TrivyReportGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := KueueWorkloadGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := KagentCredentialGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := SveltosExactGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := AgentgatewayCredentialGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := ExternalSecretsGeneratorGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := LoggingOutputGVR(disc, kind, group); ok {
		return gvr, true
	}
	if gvr, ok := ClickHouseCredentialGVR(disc, kind, group); ok {
		return gvr, true
	}
	return MetalLBBGPPeerGVR(disc, kind, group)
}

// ExactAccessCRDResource reports the custom resource an issue or reference of
// kind in group names when read paths authorize it per kind, so every Issues
// surface (REST, MCP) gates its rows as the drawer gates the object.
func ExactAccessCRDResource(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	if group == "" {
		return schema.GroupVersionResource{}, false
	}
	gvr, ok := ExactAccessCRDGVR(disc, kind, group)
	return gvr, ok && RequiresExactNamespaceAccess(gvr)
}
