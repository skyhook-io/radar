package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

// ClusterReports can contain Secret diffs and ClusterConfigurations inventory
// every profile's deployments. ConfigurationBundles carry rendered manifests,
// and HealthCheckReports and EventReports can include whole collected objects.
var sveltosExactResources = map[string]map[string]string{
	"config.projectsveltos.io": {
		"clusterreports": "clusterreports", "clusterreport": "clusterreports",
		"clusterconfigurations": "clusterconfigurations", "clusterconfiguration": "clusterconfigurations",
	},
	"lib.projectsveltos.io": {
		"configurationbundles": "configurationbundles", "configurationbundle": "configurationbundles",
		"healthcheckreports": "healthcheckreports", "healthcheckreport": "healthcheckreports",
		"eventreports": "eventreports", "eventreport": "eventreports",
	},
}

func sveltosExactResource(group, kind string) (string, bool) {
	resource, ok := sveltosExactResources[strings.ToLower(group)][strings.ToLower(kind)]
	return resource, ok
}

func isSveltosExactKind(group, kind string) bool {
	_, ok := sveltosExactResource(group, kind)
	return ok
}

// Resolve unqualified reads through discovery because openreports.io also serves ClusterReport.
func sveltosExactGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	group = strings.ToLower(group)
	if _, sveltos := sveltosExactResources[group]; group != "" && !sveltos {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := sveltosExactResource(group, kind); ok {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: group, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if _, sveltos := sveltosExactResources[gvr.Group]; !sveltos || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
