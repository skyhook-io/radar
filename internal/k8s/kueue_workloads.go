package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

const kueueGroup = "kueue.x-k8s.io"

// isKueueWorkloadKind matches a node or reference that names the kind rather
// than its resource.
func isKueueWorkloadKind(group, kind string) bool {
	return strings.EqualFold(group, kueueGroup) &&
		(strings.EqualFold(kind, "Workload") || strings.EqualFold(kind, "workloads"))
}

// KueueWorkloadGVR resolves a read of kind (with an optional API group) the
// way the dynamic list and get paths do, and reports whether it reads Kueue
// Workloads (workloads.kueue.x-k8s.io). Generic resource reads authorize
// Workloads per kind in each namespace so they agree with the Kueue queue and
// admission views. A Workload CRD in another API group is not matched.
func KueueWorkloadGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	kueue := strings.EqualFold(group, kueueGroup)
	if group != "" && !kueue {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if kueue && (strings.EqualFold(kind, "Workload") || strings.EqualFold(kind, "workloads")) {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: kueueGroup, Resource: "workloads"}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != kueueGroup || gvr.Resource != "workloads" {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
