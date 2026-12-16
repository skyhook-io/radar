package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const loggingGroup = "logging.banzaicloud.io"

// loggingOutputResources are the Logging operator outputs, whose credential
// fields each take a literal value next to a Secret reference.
var loggingOutputResources = map[string]string{
	"outputs": "outputs", "output": "outputs",
	"clusteroutputs": "clusteroutputs", "clusteroutput": "clusteroutputs",
	"syslogngoutputs": "syslogngoutputs", "syslogngoutput": "syslogngoutputs",
	"syslogngclusteroutputs": "syslogngclusteroutputs", "syslogngclusteroutput": "syslogngclusteroutputs",
}

// isLoggingOutputKind matches a node or reference that names the kind
// rather than its resource.
func isLoggingOutputKind(group, kind string) bool {
	_, ok := loggingOutputResources[strings.ToLower(kind)]
	return group == loggingGroup && ok
}

// LoggingOutputGVR resolves a read of kind (with an optional API group)
// the way the dynamic list and get paths do, and reports whether it reads a
// Logging operator output.
func LoggingOutputGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	inGroup := strings.EqualFold(group, loggingGroup)
	if group != "" && !inGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := loggingOutputResources[strings.ToLower(kind)]; ok && inGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: loggingGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != loggingGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
