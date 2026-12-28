package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const kargoGroup = "kargo.akuity.io"

// kargoCredentialResources are the Kargo kinds whose status publishes webhook
// receiver URLs. The hard-to-guess path in each URL is what keeps callers out.
var kargoCredentialResources = map[string]string{
	"projectconfigs": "projectconfigs", "projectconfig": "projectconfigs",
	"clusterconfigs": "clusterconfigs", "clusterconfig": "clusterconfigs",
}

// isKargoCredentialKind matches a node or reference that names the kind rather
// than its resource.
func isKargoCredentialKind(group, kind string) bool {
	_, ok := kargoCredentialResources[strings.ToLower(kind)]
	return group == kargoGroup && ok
}

// KargoCredentialGVR resolves a read of kind (with an optional API group) the
// way the dynamic list and get paths do, and reports whether it reads a Kargo
// ProjectConfig or ClusterConfig.
func KargoCredentialGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	inGroup := strings.EqualFold(group, kargoGroup)
	if group != "" && !inGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := kargoCredentialResources[strings.ToLower(kind)]; ok && inGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: kargoGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != kargoGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
