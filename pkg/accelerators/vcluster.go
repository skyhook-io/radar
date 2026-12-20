package accelerators

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Verified loft-sh/vcluster single-namespace sync metadata keys
// (loft-sh/vcluster pkg/util/translate/labels.go).
const (
	LabelVClusterManagedBy            = "vcluster.loft.sh/managed-by"
	AnnotationVClusterObjectNamespace = "vcluster.loft.sh/object-namespace"
	AnnotationVClusterObjectName      = "vcluster.loft.sh/object-name"
	AnnotationVClusterObjectUID       = "vcluster.loft.sh/object-uid"
)

// VClusterRef uniquely identifies a vCluster instance on a host cluster via its
// composite hostNamespace/name key so two host namespaces running a vCluster
// with the same release name remain distinguishable.
type VClusterRef struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	HostNamespace string `json:"hostNamespace"`
}

// VClusterTenant describes the vCluster tenant identity synced onto a host Pod.
type VClusterTenant struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	HostNamespace   string `json:"hostNamespace"`
	TenantNamespace string `json:"tenantNamespace,omitempty"`
	TenantName      string `json:"tenantName,omitempty"`
	TenantUID       string `json:"tenantUid,omitempty"`
}

// VClusterID returns the canonical composite filter key for a vCluster instance.
func VClusterID(hostNamespace, vclusterName string) string {
	return hostNamespace + "/" + vclusterName
}

// PodVClusterTenant extracts host-side vCluster sync metadata from a Pod.
// Returns nil when the Pod is not managed by vCluster or lacks a host namespace.
func PodVClusterTenant(pod *corev1.Pod) *VClusterTenant {
	if pod == nil || pod.Namespace == "" {
		return nil
	}
	name := strings.TrimSpace(pod.Labels[LabelVClusterManagedBy])
	if name == "" {
		return nil
	}
	t := &VClusterTenant{
		ID:            VClusterID(pod.Namespace, name),
		Name:          name,
		HostNamespace: pod.Namespace,
	}
	if pod.Annotations != nil {
		t.TenantNamespace = strings.TrimSpace(pod.Annotations[AnnotationVClusterObjectNamespace])
		t.TenantName = strings.TrimSpace(pod.Annotations[AnnotationVClusterObjectName])
		t.TenantUID = strings.TrimSpace(pod.Annotations[AnnotationVClusterObjectUID])
	}
	return t
}
