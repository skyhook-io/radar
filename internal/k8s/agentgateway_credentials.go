package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const agentgatewayGroup = "agentgateway.dev"

// agentgatewayCredentialResources are the agentgateway.dev kinds whose spec can
// hold inline API keys, auth headers, proxy env vars, or rawConfig credentials.
var agentgatewayCredentialResources = map[string]string{
	"agentgatewaybackends":   "agentgatewaybackends",
	"agentgatewaybackend":    "agentgatewaybackends",
	"agentgatewaypolicies":   "agentgatewaypolicies",
	"agentgatewaypolicy":     "agentgatewaypolicies",
	"agentgatewayparameters": "agentgatewayparameters",
	"agentgatewayparameter":  "agentgatewayparameters",
}

func isAgentgatewayCredentialKind(group, kind string) bool {
	_, ok := agentgatewayCredentialResources[strings.ToLower(kind)]
	return group == agentgatewayGroup && ok
}

// AgentgatewayCredentialGVR resolves a read of kind (with an optional API group)
// the way dynamic list and get paths do, and reports whether it reads a
// credential-bearing agentgateway.dev kind.
func AgentgatewayCredentialGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	agwGroup := strings.EqualFold(group, agentgatewayGroup)
	if group != "" && !agwGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := agentgatewayCredentialResources[strings.ToLower(kind)]; ok && agwGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: agentgatewayGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != agentgatewayGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
