package sveltos

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// SpecReadsSecret reports whether a Sveltos profile spec (ClusterProfile/Profile
// spec or ClusterSummary spec.clusterProfileSpec) references a core Kubernetes
// Secret as a content source whose values can flow into rendered manifests,
// patches, or Helm/Kustomize values.
//
// Credentials-only references used solely to fetch remote charts/artifacts or
// query metrics endpoints, as well as target selectors on patches and drift
// exclusions, are excluded because they cannot inject Secret content into
// deployed resources.
func SpecReadsSecret(spec map[string]any) bool {
	if len(spec) == 0 {
		return false
	}
	return scanValueForSecretSource(spec, "", true)
}

// ProfileReadsSecret reports whether obj (a ClusterProfile, Profile, or
// ClusterSummary carrying spec.clusterProfileSpec) reads from a Secret as a
// content source.
func ProfileReadsSecret(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	switch {
	case isProfileObject(obj):
		return SpecReadsSecret(nestedMap(obj.Object, "spec"))
	case isSummaryObject(obj):
		return SpecReadsSecret(nestedMap(obj.Object, "spec", "clusterProfileSpec"))
	default:
		return false
	}
}

// HasEmbeddedProfileSpec reports whether summary is a Sveltos ClusterSummary
// carrying a spec.clusterProfileSpec snapshot.
func HasEmbeddedProfileSpec(summary *unstructured.Unstructured) bool {
	return isSummaryObject(summary) && nestedMap(summary.Object, "spec", "clusterProfileSpec") != nil
}

// ReportOwner returns the owning ClusterProfile or Profile reference recorded
// in a ClusterReport's ownerReferences. A namespaced Profile lives in the
// ClusterReport's own namespace.
func ReportOwner(report *unstructured.Unstructured) (kind, namespace, name, uid string, ok bool) {
	if !isClusterReportObject(report) {
		return "", "", "", "", false
	}
	for _, owner := range report.GetOwnerReferences() {
		if resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup || owner.Name == "" {
			continue
		}
		switch owner.Kind {
		case "ClusterProfile":
			return "ClusterProfile", "", owner.Name, string(owner.UID), true
		case "Profile":
			if report.GetNamespace() != "" {
				return "Profile", report.GetNamespace(), owner.Name, string(owner.UID), true
			}
		}
	}
	return "", "", "", "", false
}

// ReportTarget extracts the target ClusterRef from a ClusterReport whose
// spec.clusterNamespace matches its stored namespace.
func ReportTarget(report *unstructured.Unstructured) (ClusterRef, bool) {
	if !isClusterReportObject(report) {
		return ClusterRef{}, false
	}
	storedNS := report.GetNamespace()
	clusterNS := nestedString(report.Object, "spec", "clusterNamespace")
	if storedNS == "" || clusterNS != storedNS {
		return ClusterRef{}, false
	}
	return clusterRefFromTypeLabel(
		clusterNS,
		nestedString(report.Object, "spec", "clusterName"),
		report.GetLabels()["projectsveltos.io/cluster-type"],
	)
}

func scanValueForSecretSource(v any, parentKey string, isSpecRoot bool) bool {
	switch typed := v.(type) {
	case map[string]any:
		if !isSpecRoot && isCoreSecretRef(typed) {
			return true
		}
		for k, child := range typed {
			if shouldSkipSecretSourceField(k, parentKey, isSpecRoot) {
				continue
			}
			if scanValueForSecretSource(child, k, false) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if scanValueForSecretSource(child, parentKey, false) {
				return true
			}
		}
	}
	return false
}

func isCoreSecretRef(m map[string]any) bool {
	kind, ok := m["kind"].(string)
	if !ok || !strings.EqualFold(strings.TrimSpace(kind), "Secret") {
		return false
	}
	if group, ok := m["group"].(string); ok && strings.TrimSpace(group) != "" {
		return false
	}
	if av, ok := m["apiVersion"].(string); ok && strings.TrimSpace(av) != "" && resourceid.GroupFromAPIVersion(av) != "" {
		return false
	}
	return true
}

// shouldSkipSecretSourceField excludes Sveltos v1beta1 fields that hold only
// transport/registry credentials, managed-cluster target selectors, or
// free-form string maps rather than Secret content sources.
func shouldSkipSecretSourceField(key, parentKey string, isSpecRoot bool) bool {
	switch key {
	case "registryCredentialsConfig", "credentialsSecretRef", "caSecretRef", "certSecretRef", "keyPairSecretRef":
		return true
	case "extraLabels", "extraAnnotations", "matchLabels", "labels", "annotations", "values":
		return true
	case "driftExclusions", "clusterRefs", "clusterSelector":
		return isSpecRoot
	case "target":
		return parentKey == "patches"
	case "remoteURL":
		return parentKey == "policyRefs" || parentKey == "kustomizationRefs"
	case "secretRef":
		return parentKey == "helmCharts" || parentKey == "kustomizationRefs" || parentKey == "remoteURL" || parentKey == "metricSource"
	case "metricSource":
		return parentKey == "validateHealths"
	default:
		return false
	}
}
