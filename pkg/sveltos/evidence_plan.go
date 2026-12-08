package sveltos

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DeliveryEvidencePlan lists the secondary Kubernetes resource namespaces
// required to evaluate delivery accurately for a set of profiles or a single
// target cluster. Adapters keep Kubernetes collection and caller authorization
// and load the exact namespaces planned here.
type DeliveryEvidencePlan struct {
	// SummaryAllNamespaces is true when ClusterSummaries must be listed across
	// all namespaces; otherwise SummaryNamespaces holds the sorted namespaces
	// to read (including active-wave holder namespaces for staged rollouts).
	SummaryAllNamespaces     bool
	SummaryNamespaces        []string
	SveltosClusterNamespaces []string
	CAPIClusterNamespaces    []string
	DryRunReportNamespaces   []string
}

// PlanDeliveryEvidence computes the secondary evidence namespaces required to
// evaluate delivery for profiles within requestedNS (nil means all namespaces).
func PlanDeliveryEvidence(profiles []*unstructured.Unstructured, requestedNS []string) DeliveryEvidencePlan {
	var plan DeliveryEvidencePlan

	sumNS := make(map[string]bool)
	scNS := make(map[string]bool)
	capiNS := make(map[string]bool)
	repNS := make(map[string]bool)

	if requestedNS != nil {
		for _, ns := range requestedNS {
			if ns != "" {
				sumNS[ns] = true
			}
		}
	} else {
		plan.SummaryAllNamespaces = true
	}

	for _, p := range profiles {
		if p == nil {
			continue
		}
		namespaced := p.GetKind() == "Profile"
		profileNS := p.GetNamespace()

		matching := extractClusterRefs(nestedSlice(p.Object, "status", "matchingClusters"))
		if HasActiveRolloutWave(p) {
			hasMatchingInScope := false
			for _, ref := range matching {
				if ref.Namespace == "" {
					continue
				}
				if namespaced && ref.Namespace != profileNS {
					continue
				}
				if requestedNS != nil && !slices.Contains(requestedNS, ref.Namespace) {
					continue
				}
				hasMatchingInScope = true
				if ref.Kind == "Cluster" {
					capiNS[ref.Namespace] = true
				} else {
					scNS[ref.Namespace] = true
				}
			}
			if !plan.SummaryAllNamespaces && hasMatchingInScope {
				for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) {
					if ref.Namespace == "" {
						continue
					}
					if namespaced && ref.Namespace != profileNS {
						continue
					}
					sumNS[ref.Namespace] = true
				}
			}
		}

		if nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			for _, ref := range matching {
				if ref.Namespace == "" {
					continue
				}
				if namespaced && ref.Namespace != profileNS {
					continue
				}
				if requestedNS != nil && !slices.Contains(requestedNS, ref.Namespace) {
					continue
				}
				repNS[ref.Namespace] = true
			}
		}
	}

	if !plan.SummaryAllNamespaces {
		plan.SummaryNamespaces = sortedKeys(sumNS)
	}
	plan.SveltosClusterNamespaces = sortedKeys(scNS)
	plan.CAPIClusterNamespaces = sortedKeys(capiNS)
	plan.DryRunReportNamespaces = sortedKeys(repNS)
	return plan
}

// PlanDeliveryEvidenceForCluster computes the secondary evidence namespaces
// required to evaluate delivery on target across profiles: target's own summary
// namespace, active-wave summary namespaces of every profile targeting target,
// and target's DryRun report namespace when any DryRun profile can apply there.
func PlanDeliveryEvidenceForCluster(target ClusterRef, profiles []*unstructured.Unstructured) DeliveryEvidencePlan {
	targetKey := normalizeTargetKey(target.Key())
	sumNS := make(map[string]bool)
	repNS := make(map[string]bool)
	if target.Namespace != "" {
		sumNS[target.Namespace] = true
	}

	for _, p := range profiles {
		if p == nil {
			continue
		}
		namespaced := p.GetKind() == "Profile"
		profileNS := p.GetNamespace()
		if namespaced && profileNS != target.Namespace {
			continue
		}

		matching := extractClusterRefs(nestedSlice(p.Object, "status", "matchingClusters"))
		targetsCluster := false
		for _, ref := range matching {
			if normalizeTargetKey(ref.Key()) == targetKey {
				targetsCluster = true
				break
			}
		}

		if targetsCluster && HasActiveRolloutWave(p) {
			for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) {
				if ref.Namespace == "" {
					continue
				}
				if namespaced && ref.Namespace != profileNS {
					continue
				}
				sumNS[ref.Namespace] = true
			}
		}

		if target.Namespace != "" && nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			repNS[target.Namespace] = true
		}
	}

	return DeliveryEvidencePlan{
		SummaryNamespaces:      sortedKeys(sumNS),
		DryRunReportNamespaces: sortedKeys(repNS),
	}
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
