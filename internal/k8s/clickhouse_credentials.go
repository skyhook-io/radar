package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/topology"
)

const clickHouseGroup = "clickhouse.altinity.com"

// clickHouseCredentialResources are the Altinity ClickHouse kinds that can
// hold plaintext passwords: installations and their templates in
// configuration.users, and the operator configuration in its password fields.
var clickHouseCredentialResources = map[string]string{
	"clickhouseinstallations": "clickhouseinstallations", "clickhouseinstallation": "clickhouseinstallations",
	"clickhouseinstallationtemplates": "clickhouseinstallationtemplates", "clickhouseinstallationtemplate": "clickhouseinstallationtemplates",
	"clickhouseoperatorconfigurations": "clickhouseoperatorconfigurations", "clickhouseoperatorconfiguration": "clickhouseoperatorconfigurations",
}

// isClickHouseCredentialKind matches a node or reference that names the kind
// rather than its resource.
func isClickHouseCredentialKind(group, kind string) bool {
	_, ok := clickHouseCredentialResources[strings.ToLower(kind)]
	return group == clickHouseGroup && ok
}

// ClickHouseCredentialGVR resolves a read of kind (with an optional API group)
// the way the dynamic list and get paths do, and reports whether it reads a
// credential-bearing ClickHouse kind.
func ClickHouseCredentialGVR(disc *ResourceDiscovery, kind, group string) (schema.GroupVersionResource, bool) {
	inGroup := strings.EqualFold(group, clickHouseGroup)
	if group != "" && !inGroup {
		return schema.GroupVersionResource{}, false
	}
	gvr, err := resolveDynamicGVR(disc, kind, group)
	if err != nil {
		if resource, ok := clickHouseCredentialResources[strings.ToLower(kind)]; ok && inGroup {
			// Not discovered yet: authorize the read rather than skip the check.
			return schema.GroupVersionResource{Group: clickHouseGroup, Resource: resource}, true
		}
		return schema.GroupVersionResource{}, false
	}
	if gvr.Group != clickHouseGroup || !topology.ExactAccessCRD(gvr) {
		return schema.GroupVersionResource{}, false
	}
	return gvr, true
}
