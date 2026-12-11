package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	sveltosConfigGroup = "config.projectsveltos.io"
	sveltosLibGroup    = "lib.projectsveltos.io"
)

// sveltosExactResources are the Sveltos kinds read paths authorize per kind,
// by API group. A ClusterReport holds dry-run diffs of objects on managed
// clusters (Radar withholds the ones that can carry Secret data, the rest
// still show other teams' objects), and a ClusterConfiguration lists
// everything every profile applied to one cluster. ConfigurationBundles hold
// the rendered objects a pull-mode agent applies, and HealthCheckReports and
// EventReports can carry whole collected objects, Secrets included. Seeing
// pods in a cluster registration namespace must not grant any of them.
var sveltosExactResources = map[string]map[string]string{
	sveltosConfigGroup: {
		"clusterreports": "clusterreports", "clusterreport": "clusterreports",
		"clusterconfigurations": "clusterconfigurations", "clusterconfiguration": "clusterconfigurations",
	},
	sveltosLibGroup: {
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

// SveltosExactGVR resolves a read of kind (with an optional API group) the
// way the dynamic list and get paths do, and reports whether it reads one of
// the Sveltos kinds above. openreports.io serves its own ClusterReport, which
// is not matched.
func SveltosExactGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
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

// ReadAuthorizingResource names the permission that authorizes a caller's
// read of group/resource. Radar serves ClusterReports with every diff that
// can carry Secret data withheld, so a caller who may read a profile's
// ClusterSummaries may read its dry-run reports; a direct clusterreports
// grant would also expose the unredacted diffs through kubectl.
func ReadAuthorizingResource(group, resource, verb string) (string, string) {
	if group == sveltosConfigGroup && resource == "clusterreports" && (verb == "get" || verb == "list" || verb == "watch") {
		return group, "clustersummaries"
	}
	return group, resource
}
