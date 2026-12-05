package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const sveltosConfigGroup = "config.projectsveltos.io"

// sveltosExactResources are the Sveltos kinds read paths authorize per kind.
// A ClusterReport holds dry-run diffs of objects on managed clusters (Radar
// withholds the ones that can carry Secret data, the rest still show other
// teams' objects), and a ClusterConfiguration lists everything every profile
// applied to one cluster. Seeing pods in a cluster registration namespace
// must not grant either.
var sveltosExactResources = map[string]string{
	"clusterreports": "clusterreports", "clusterreport": "clusterreports",
	"clusterconfigurations": "clusterconfigurations", "clusterconfiguration": "clusterconfigurations",
}

func isSveltosExactKind(group, kind string) bool {
	_, ok := sveltosExactResources[strings.ToLower(kind)]
	return group == sveltosConfigGroup && ok
}

// SveltosExactGVR resolves a read of kind (with an optional API group) the
// way the dynamic list and get paths do, and reports whether it reads a
// Sveltos ClusterReport or ClusterConfiguration. openreports.io serves its own
// ClusterReport, which is not matched.
func SveltosExactGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	sveltos := strings.EqualFold(group, sveltosConfigGroup)
	if group != "" && !sveltos {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := sveltosExactResources[strings.ToLower(kind)]; ok && sveltos {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: sveltosConfigGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != sveltosConfigGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
