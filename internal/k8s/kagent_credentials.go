package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/kagent"
	"github.com/skyhook-io/radar/pkg/topology"
)

// kagentCredentialResources are the kagent kinds whose spec can hold a
// credential inline: request headers in RemoteMCPServers and ModelConfigs,
// and runtime environment values in Harnesses and SandboxTemplates.
var kagentCredentialResources = map[string]string{
	"remotemcpservers": "remotemcpservers", "remotemcpserver": "remotemcpservers",
	"modelconfigs": "modelconfigs", "modelconfig": "modelconfigs",
	"harnesses": "harnesses", "harness": "harnesses",
	"sandboxtemplates": "sandboxtemplates", "sandboxtemplate": "sandboxtemplates",
}

// isKagentCredentialKind matches a node or reference that names the kind
// rather than its resource.
func isKagentCredentialKind(group, kind string) bool {
	_, ok := kagentCredentialResources[strings.ToLower(kind)]
	return group == kagent.Group && ok
}

// KagentCredentialGVR resolves a read of kind (with an optional API group)
// the way the dynamic list and get paths do, and reports whether it reads
// a credential-bearing kagent kind.
func KagentCredentialGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	kagentGroup := strings.EqualFold(group, kagent.Group)
	if group != "" && !kagentGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := kagentCredentialResources[strings.ToLower(kind)]; ok && kagentGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: kagent.Group, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != kagent.Group || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
