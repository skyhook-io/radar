package sveltos

import (
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	RedeployAnnotation = "profile.projectsveltos.io/redeploy"
	PauseAnnotation    = "profile.projectsveltos.io/paused"
	// Sveltos deploys as this account when both are set, and stops deploying when only one is.
	ServiceAccountNamespaceLabel = "projectsveltos.io/serviceaccount-namespace"
	ServiceAccountNameLabel      = "projectsveltos.io/serviceaccount-name"

	ConfigGroup  = "config.projectsveltos.io"
	ClusterGroup = "lib.projectsveltos.io"
)

func IsWatchedResource(group, resource string) bool {
	return group == ConfigGroup && (resource == "clusterprofiles" || resource == "profiles" || resource == "clustersummaries") ||
		group == ClusterGroup && resource == "sveltosclusters"
}

type ResourceFacts struct {
	Classification   *Classification `json:"classification,omitempty"`
	Selection        *Selection      `json:"selection,omitempty"`
	Results          *Results        `json:"results,omitempty"`
	problem          deliveryProblem
	Paused           bool              `json:"paused,omitempty"`
	State            string            `json:"state"`
	Dependencies     string            `json:"dependencies,omitempty"`
	Features         map[string]string `json:"features,omitempty"`
	KubeconfigSecret string            `json:"kubeconfigSecret,omitempty"`
}

func (r *ResourceFacts) DeliveryStep(id string) string {
	switch r.Features[id] {
	case "":
		return "Not configured"
	case retrying:
		return "Failed"
	}
	return r.Features[id]
}

func DescribeObject(u *unstructured.Unstructured) *ResourceFacts {
	if u == nil {
		return nil
	}
	group := resourceid.GroupFromAPIVersion(u.GetAPIVersion())
	spec, _ := u.Object["spec"].(map[string]any)
	status, _ := u.Object["status"].(map[string]any)
	switch {
	case group == ConfigGroup && u.GetKind() == "ClusterSummary":
		return describeSummary(u, spec, status)
	case group == ConfigGroup && (u.GetKind() == "Profile" || u.GetKind() == "ClusterProfile"):
		_, requested := u.GetAnnotations()[PauseAnnotation]
		return &ResourceFacts{State: profileState(status, requested)}
	case group == ClusterGroup && u.GetKind() == "SveltosCluster":
		secret := stringField(spec, "kubeconfigName")
		if secret == "" && spec["pullMode"] != true && spec["workloadIdentity"] == nil && u.GetName() != "" {
			secret = u.GetName() + "-sveltos-kubeconfig"
		}
		return &ResourceFacts{State: connectionState(status), KubeconfigSecret: secret}
	}
	return nil
}

// DescribeForDisplay shows a profile being deleted as Deleting. DescribeObject keeps saying whether it's on hold, which results and history need.
func DescribeForDisplay(u *unstructured.Unstructured) *ResourceFacts {
	facts := DescribeObject(u)
	if facts != nil && u.GetDeletionTimestamp() != nil && (u.GetKind() == "Profile" || u.GetKind() == "ClusterProfile") {
		facts.State = "Deleting"
	}
	return facts
}

func profileState(status map[string]any, requested bool) string {
	if status["reconciliationSuspended"] == true {
		switch status["suspensionReason"] {
		case "ClusterProfile is paused", "Profile is paused":
			if requested {
				return "Paused"
			}
			return "Resume requested"
		default:
			return "Suspended"
		}
	}
	if requested {
		return "Pause requested"
	}
	if len(status) == 0 {
		return "Not reported"
	}
	return "Active"
}

func connectionState(status map[string]any) string {
	ready, known := status["ready"].(bool)
	switch {
	case status["connectionStatus"] == "Down":
		return "Down"
	case ready:
		return "Connected"
	case known || stringField(status, "failureMessage") != "":
		return "Not ready"
	default:
		return "Not reported"
	}
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}
