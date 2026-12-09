package sveltos

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

// EvidenceIndex indexes caller-authorized informer objects by
// (ownerProfileUID, targetKey) / targetKey so Overview, Profile Detail,
// Cluster Detail, Join Inventory, MCP, and Issues select identical evidence.
type EvidenceIndex struct {
	SummariesByOwner map[string][]*unstructured.Unstructured
	ReportsByOwner   map[string]map[TargetKey]*unstructured.Unstructured
	ConfigsByTarget  map[TargetKey]*unstructured.Unstructured
	Registrations    map[TargetKey]*unstructured.Unstructured
}

// NewEvidenceIndex builds a shared indexed view of Sveltos secondary objects.
func NewEvidenceIndex(
	summaries []*unstructured.Unstructured,
	reports []*unstructured.Unstructured,
	configs []*unstructured.Unstructured,
	sveltosClusters []*unstructured.Unstructured,
	capiClusters []*unstructured.Unstructured,
) *EvidenceIndex {
	idx := &EvidenceIndex{
		SummariesByOwner: indexSummaries(summaries),
		Registrations:    indexRegistrations(sveltosClusters, capiClusters),
	}
	if len(reports) > 0 {
		idx.ReportsByOwner = indexReports(reports)
	}
	if len(configs) > 0 {
		idx.ConfigsByTarget = indexConfigurations(configs)
	}
	return idx
}

// OwnedSummaries returns ClusterSummaries owned by profile's exact UID.
func (idx *EvidenceIndex) OwnedSummaries(profile *unstructured.Unstructured) []*unstructured.Unstructured {
	if idx == nil || profile == nil {
		return nil
	}
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	return idx.SummariesByOwner[uid]
}

// OwnedReports returns ClusterReports owned by profile's exact UID keyed by TargetKey.
func (idx *EvidenceIndex) OwnedReports(profile *unstructured.Unstructured) map[TargetKey]*unstructured.Unstructured {
	if idx == nil || profile == nil || len(idx.ReportsByOwner) == 0 {
		return nil
	}
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	return idx.ReportsByOwner[uid]
}

// ConfigForTarget returns the ClusterConfiguration for target key, if present.
func (idx *EvidenceIndex) ConfigForTarget(key TargetKey) *unstructured.Unstructured {
	if idx == nil || len(idx.ConfigsByTarget) == 0 {
		return nil
	}
	return idx.ConfigsByTarget[normalizeTargetKey(key)]
}

// RegistrationForTarget returns the live registration object for target key, if present.
func (idx *EvidenceIndex) RegistrationForTarget(key TargetKey) *unstructured.Unstructured {
	if idx == nil || len(idx.Registrations) == 0 {
		return nil
	}
	return idx.Registrations[normalizeTargetKey(key)]
}

// TargetAPIKey formats ref as "<sveltos|capi>/<namespace>/<name>".
func TargetAPIKey(ref ClusterRef) string {
	return TargetKeyAPIString(ref.Key())
}

// TargetKeyAPIString formats k as "<sveltos|capi>/<namespace>/<name>".
func TargetKeyAPIString(k TargetKey) string {
	k = normalizeTargetKey(k)
	prefix := "sveltos"
	if k.Kind == "Cluster" || k.Group == CAPIGroup {
		prefix = "capi"
	}
	return prefix + "/" + k.Namespace + "/" + k.Name
}

// ParseTargetKey parses "<sveltos|capi>/<namespace>/<name>" into a normalized TargetKey.
func ParseTargetKey(raw string) (TargetKey, error) {
	parts := strings.Split(strings.TrimSpace(raw), "/")
	if len(parts) != 3 {
		return TargetKey{}, fmt.Errorf("expected <sveltos|capi>/<namespace>/<name>")
	}
	var group, kind string
	switch strings.ToLower(parts[0]) {
	case "sveltos":
		group, kind = ClusterGroup, "SveltosCluster"
	case "capi":
		group, kind = CAPIGroup, "Cluster"
	default:
		return TargetKey{}, fmt.Errorf("unknown cluster type %q", parts[0])
	}
	ns, name := parts[1], parts[2]
	if len(validation.IsDNS1123Label(ns)) > 0 {
		return TargetKey{}, fmt.Errorf("invalid target namespace %q", ns)
	}
	if name == "" || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return TargetKey{}, fmt.Errorf("invalid target name %q", name)
	}
	return TargetKey{
		Group:     group,
		Kind:      kind,
		Namespace: ns,
		Name:      name,
	}, nil
}
