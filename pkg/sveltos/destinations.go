package sveltos

import (
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Destinations reports list coverage by registration kind, independently of Secret access.
type Destinations struct {
	Destinations []Destination                   `json:"destinations"`
	Coverage     map[string]resourceapi.Coverage `json:"coverage"`
}

// Destination holds either a server or an unresolved reason. An absent CA set cannot establish a mismatch.
type Destination struct {
	Registration     resourceid.Ref    `json:"registration"`
	Server           string            `json:"server,omitempty"`
	PathHash         string            `json:"pathHash,omitempty"`
	CAFingerprints   []string          `json:"caFingerprints,omitempty"`
	UnresolvedReason DestinationReason `json:"unresolvedReason,omitempty"`
}

type DestinationReason string

const (
	PullMode             DestinationReason = "pull_mode"
	NoKubeconfig         DestinationReason = "no_kubeconfig"
	AmbiguousKey         DestinationReason = "ambiguous_key"
	NoServer             DestinationReason = "no_server"
	InvalidServer        DestinationReason = "invalid_server"
	SecretUnreadable     DestinationReason = "secret_unreadable"
	DestinationsDisabled DestinationReason = "disabled"
)

type ConnectionSource struct {
	Endpoint         string
	CASecret         string
	KubeconfigSecret string
	Key              string
	Pull             bool
}

func RegistrationSource(u *unstructured.Unstructured) ConnectionSource {
	if u == nil || !IsManagedCluster(u) {
		return ConnectionSource{}
	}
	if u.GetKind() == "Cluster" {
		return ConnectionSource{KubeconfigSecret: u.GetName() + "-kubeconfig", Key: "value"}
	}
	spec, _ := u.Object["spec"].(map[string]any)
	if wi, ok := spec["workloadIdentity"].(map[string]any); ok {
		ref, _ := wi["caSecretRef"].(map[string]any)
		return ConnectionSource{Endpoint: stringField(wi, "endpoint"), CASecret: stringField(ref, "name")}
	}
	if spec["pullMode"] == true {
		return ConnectionSource{Pull: true}
	}
	name := stringField(spec, "kubeconfigName")
	if name == "" {
		name = u.GetName() + "-sveltos-kubeconfig"
	}
	return ConnectionSource{KubeconfigSecret: name, Key: stringField(spec, "kubeconfigKeyName")}
}
