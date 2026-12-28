package sveltos

import (
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Owner is what Sveltos records on a workload or other object it applies
// itself. Objects from a Helm chart it installs carry no such record.
type Owner struct {
	Profile        resourceid.Ref `json:"profile"`
	Cluster        resourceid.Ref `json:"cluster,omitzero"`
	DeploymentType string         `json:"deploymentType,omitempty"`
}

func OwnerFromAnnotations(annotations map[string]string) Owner {
	kind, name := annotations["projectsveltos.io/owner-kind"], annotations["projectsveltos.io/owner-name"]
	if (kind != "ClusterProfile" && kind != "Profile") || name == "" {
		return Owner{}
	}
	owner := Owner{Profile: resourceid.NewRef(ConfigGroup, kind, "", name)}
	owner.Cluster = clusterFromAnnotation(annotations["projectsveltos.io/cluster"])
	// A Profile selects clusters only in its own namespace.
	if kind == "Profile" {
		owner.Profile.Namespace = owner.Cluster.Namespace
	}
	switch deploymentType := annotations["projectsveltos.io/deploymenttype"]; deploymentType {
	case "Local", "Remote":
		owner.DeploymentType = deploymentType
	}
	return owner
}

func clusterFromAnnotation(value string) resourceid.Ref {
	prefix, rest, _ := strings.Cut(value, "/")
	namespace, name, ok := strings.Cut(rest, "/")
	if !ok || len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return resourceid.Ref{}
	}
	switch prefix {
	case "sveltos":
		return resourceid.NewRef(clusterGroups["SveltosCluster"], "SveltosCluster", namespace, name)
	case "capi":
		return resourceid.NewRef(clusterGroups["Cluster"], "Cluster", namespace, name)
	default:
		return resourceid.Ref{}
	}
}
