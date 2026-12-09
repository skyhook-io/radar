package sveltos

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DeliveryEvidencePlan lists the secondary Kubernetes resource namespaces
// needed to evaluate delivery for a set of profiles or a single target cluster.
type DeliveryEvidencePlan struct {
	SummaryAllNamespaces     bool
	SummaryNamespaces        []string
	SveltosClusterNamespaces []string
	CAPIClusterNamespaces    []string
	DryRunReportNamespaces   []string
}

// PlanDeliveryEvidence computes the secondary evidence namespaces required to
// evaluate delivery for profiles within requestedNS (nil means all namespaces).
func PlanDeliveryEvidence(profiles []*unstructured.Unstructured, requestedNS []string) DeliveryEvidencePlan {
	return PlanDeliveryEvidenceForScope(profiles, requestedNS, nil)
}

// PlanDeliveryEvidenceForScope computes the secondary evidence namespaces
// required to evaluate delivery for profiles within requestedNS, filtering
// internally discovered namespaces through targetAllowed (when non-nil) so
// hidden namespaces are never probed or reported.
func PlanDeliveryEvidenceForScope(
	profiles []*unstructured.Unstructured,
	requestedNS []string,
	targetAllowed func(ns string) bool,
) DeliveryEvidencePlan {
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

	allowInScope := func(ns string, namespaced bool, profileNS string) bool {
		if ns == "" {
			return false
		}
		if namespaced && ns != profileNS {
			return false
		}
		if requestedNS != nil && !slices.Contains(requestedNS, ns) {
			return false
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			return false
		}
		return true
	}

	for _, p := range profiles {
		if p == nil {
			continue
		}
		namespaced := p.GetKind() == "Profile"
		profileNS := p.GetNamespace()
		matching := extractClusterRefs(nestedSlice(p.Object, "status", "matchingClusters"))

		if hasVisibleActiveRolloutWave(p, targetAllowed) {
			for _, ref := range matching {
				if !allowInScope(ref.Namespace, namespaced, profileNS) {
					continue
				}
				if ref.Kind == "Cluster" {
					capiNS[ref.Namespace] = true
				} else {
					scNS[ref.Namespace] = true
				}
			}
		}

		if nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			for _, ref := range matching {
				if !allowInScope(ref.Namespace, namespaced, profileNS) {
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
// required to evaluate delivery on target across profiles.
func PlanDeliveryEvidenceForCluster(target ClusterRef, profiles []*unstructured.Unstructured) DeliveryEvidencePlan {
	return PlanDeliveryEvidenceForClusterScope(target, profiles, nil)
}

// PlanDeliveryEvidenceForClusterScope computes the secondary evidence
// namespaces required to evaluate delivery on target across profiles, including
// visible active rollout wave-holder namespaces so the cluster page agrees with
// the unscoped profile page without probing hidden namespaces.
func PlanDeliveryEvidenceForClusterScope(
	target ClusterRef,
	profiles []*unstructured.Unstructured,
	targetAllowed func(ns string) bool,
) DeliveryEvidencePlan {
	if target.Namespace == "" {
		return DeliveryEvidencePlan{}
	}
	plan := PlanDeliveryEvidenceForScope(profiles, []string{target.Namespace}, targetAllowed)
	sumNS := map[string]bool{}
	scNS := map[string]bool{}
	capiNS := map[string]bool{}
	for _, ns := range plan.SummaryNamespaces {
		sumNS[ns] = true
	}
	for _, ns := range plan.SveltosClusterNamespaces {
		scNS[ns] = true
	}
	for _, ns := range plan.CAPIClusterNamespaces {
		capiNS[ns] = true
	}
	targetKey := normalizeTargetKey(target.Key())
	for _, p := range profiles {
		if p == nil || !hasVisibleActiveRolloutWave(p, targetAllowed) {
			continue
		}
		namespaced := p.GetKind() == "Profile"
		profileNS := p.GetNamespace()
		if namespaced && profileNS != target.Namespace {
			continue
		}
		matched := false
		for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "matchingClusters")) {
			if normalizeTargetKey(ref.Key()) == targetKey {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) {
			if ref.Namespace == "" || (namespaced && ref.Namespace != profileNS) {
				continue
			}
			if targetAllowed != nil && !targetAllowed(ref.Namespace) {
				continue
			}
			sumNS[ref.Namespace] = true
			if ref.Kind == "Cluster" {
				capiNS[ref.Namespace] = true
			} else {
				scNS[ref.Namespace] = true
			}
		}
	}
	plan.SummaryNamespaces = sortedKeys(sumNS)
	plan.SveltosClusterNamespaces = sortedKeys(scNS)
	plan.CAPIClusterNamespaces = sortedKeys(capiNS)
	return plan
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
