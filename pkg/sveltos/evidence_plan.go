package sveltos

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DeliveryEvidencePlan lists the secondary Kubernetes resource namespaces
// required to evaluate delivery accurately for a set of profiles or a single
// target cluster. Caller-requested namespaces are kept separate from
// internally discovered namespaces (active-wave holders, DryRun reports,
// rollout registrations) so adapters never report internally discovered
// namespaces as caller-named scopes or leak hidden namespace names.
type DeliveryEvidencePlan struct {
	// SummaryAllNamespaces is true when ClusterSummaries must be listed across
	// all namespaces; otherwise SummaryNamespaces holds the caller-requested
	// namespaces and ImplicitSummaryNamespaces holds additional active-wave
	// holder namespaces discovered from profile status.
	SummaryAllNamespaces      bool
	SummaryNamespaces         []string
	ImplicitSummaryNamespaces []string
	SveltosClusterNamespaces  []string
	CAPIClusterNamespaces     []string
	DryRunReportNamespaces    []string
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
	implicitSumNS := make(map[string]bool)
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

	allowImplicit := func(ns string) bool {
		if ns == "" {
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
			hasMatchingInScope := false
			for _, ref := range matching {
				if !allowImplicit(ref.Namespace) {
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
			if hasMatchingInScope {
				for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) {
					if !allowImplicit(ref.Namespace) {
						continue
					}
					if namespaced && ref.Namespace != profileNS {
						continue
					}
					if !plan.SummaryAllNamespaces && !sumNS[ref.Namespace] {
						implicitSumNS[ref.Namespace] = true
					}
					if ref.Kind == "Cluster" {
						capiNS[ref.Namespace] = true
					} else {
						scNS[ref.Namespace] = true
					}
				}
			}
		}

		if nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			for _, ref := range matching {
				if !allowImplicit(ref.Namespace) {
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
		plan.ImplicitSummaryNamespaces = sortedKeys(implicitSumNS)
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
// namespaces required to evaluate delivery on target across profiles, keeping
// internally discovered active-wave namespaces separate and filtered through
// targetAllowed (when non-nil).
func PlanDeliveryEvidenceForClusterScope(
	target ClusterRef,
	profiles []*unstructured.Unstructured,
	targetAllowed func(ns string) bool,
) DeliveryEvidencePlan {
	targetKey := normalizeTargetKey(target.Key())
	sumNS := make(map[string]bool)
	implicitSumNS := make(map[string]bool)
	scNS := make(map[string]bool)
	capiNS := make(map[string]bool)
	repNS := make(map[string]bool)
	if target.Namespace != "" {
		sumNS[target.Namespace] = true
	}

	allowImplicit := func(ns string) bool {
		if ns == "" {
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

		if targetsCluster && hasVisibleActiveRolloutWave(p, targetAllowed) {
			if allowImplicit(target.Namespace) {
				if target.Kind == "Cluster" || target.Group == CAPIGroup {
					capiNS[target.Namespace] = true
				} else {
					scNS[target.Namespace] = true
				}
			}
			for _, ref := range extractClusterRefs(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) {
				if !allowImplicit(ref.Namespace) {
					continue
				}
				if namespaced && ref.Namespace != profileNS {
					continue
				}
				if !sumNS[ref.Namespace] {
					implicitSumNS[ref.Namespace] = true
				}
				if ref.Kind == "Cluster" {
					capiNS[ref.Namespace] = true
				} else {
					scNS[ref.Namespace] = true
				}
			}
		}

		if target.Namespace != "" && nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			repNS[target.Namespace] = true
		}
	}

	return DeliveryEvidencePlan{
		SummaryNamespaces:         sortedKeys(sumNS),
		ImplicitSummaryNamespaces: sortedKeys(implicitSumNS),
		SveltosClusterNamespaces:  sortedKeys(scNS),
		CAPIClusterNamespaces:     sortedKeys(capiNS),
		DryRunReportNamespaces:    sortedKeys(repNS),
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
