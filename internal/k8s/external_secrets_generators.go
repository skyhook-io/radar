package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const externalSecretsGeneratorsGroup = "generators.external-secrets.io"

// externalSecretsGeneratorResources are the External Secrets generator kinds
// whose spec can hold a secret value: a Fake's literal data, a
// GeneratorState's generated value, a Webhook's literal request headers, and a
// ClusterGenerator, which can embed any of them.
var externalSecretsGeneratorResources = map[string]string{
	"fakes": "fakes", "fake": "fakes",
	"generatorstates": "generatorstates", "generatorstate": "generatorstates",
	"clustergenerators": "clustergenerators", "clustergenerator": "clustergenerators",
	"webhooks": "webhooks", "webhook": "webhooks",
}

// isExternalSecretsGeneratorKind matches a node or reference that names the kind
// rather than its resource.
func isExternalSecretsGeneratorKind(group, kind string) bool {
	_, ok := externalSecretsGeneratorResources[strings.ToLower(kind)]
	return group == externalSecretsGeneratorsGroup && ok
}

// ExternalSecretsGeneratorGVR resolves a read of kind (with an optional API group)
// the way the dynamic list and get paths do, and reports whether it reads a
// credential-bearing External Secrets generator kind.
func ExternalSecretsGeneratorGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	inGroup := strings.EqualFold(group, externalSecretsGeneratorsGroup)
	if group != "" && !inGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := externalSecretsGeneratorResources[strings.ToLower(kind)]; ok && inGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: externalSecretsGeneratorsGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != externalSecretsGeneratorsGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
