package sveltos

import (
	"slices"

	"github.com/skyhook-io/radar/pkg/resourceid"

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

// PlanDeliveryEvidenceForScope computes the secondary evidence namespaces
// required to evaluate delivery for profiles within requestedNS, filtering
// internally discovered namespaces through targetAllowed (when non-nil) so
// hidden namespaces are never probed or reported.
func PlanDeliveryEvidenceForScope(
	profiles []*unstructured.Unstructured,
	requestedNS []string,
	targetAllowed func(ns string) bool,
) DeliveryEvidencePlan {
	return planDeliveryEvidenceForScope(profiles, requestedNS, targetAllowed, nil)
}

func planDeliveryEvidenceForScope(
	profiles []*unstructured.Unstructured,
	requestedNS []string,
	targetAllowed func(ns string) bool,
	target *TargetKey,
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
		dryRun := nestedString(p.Object, "spec", "syncMode") == "DryRun"
		staged := len(nestedSlice(p.Object, "status", "updatingClusters", "clusters")) > 0 ||
			len(nestedSlice(p.Object, "status", "updatedClusters", "clusters")) > 0

		matched := false
		for _, ref := range matching {
			if !allowInScope(ref.Namespace, namespaced, profileNS) {
				continue
			}
			if dryRun {
				repNS[ref.Namespace] = true
				if !staged {
					continue
				}
			}
			matched = matched || target == nil || ref.Key() == *target
			if ref.Kind == "Cluster" {
				capiNS[ref.Namespace] = true
			} else {
				scNS[ref.Namespace] = true
			}
		}
		if dryRun || !matched {
			continue
		}
		wave := parseRolloutWaveForScope(p, targetAllowed)
		for _, ref := range wave.updating {
			if ref.Namespace == "" || (namespaced && ref.Namespace != profileNS) {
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

	if !plan.SummaryAllNamespaces {
		plan.SummaryNamespaces = sortedKeys(sumNS)
	}
	plan.SveltosClusterNamespaces = sortedKeys(scNS)
	plan.CAPIClusterNamespaces = sortedKeys(capiNS)
	plan.DryRunReportNamespaces = sortedKeys(repNS)
	return plan
}

// PlanDeliveryEvidenceForClusterScope computes the secondary evidence
// namespaces required to evaluate delivery on target across profiles, including
// visible active rollout wave-holder namespaces so the cluster page agrees with
// the unscoped profile page without probing hidden namespaces.
func PlanDeliveryEvidenceForClusterScope(
	target Ref,
	profiles []*unstructured.Unstructured,
	targetAllowed func(ns string) bool,
) DeliveryEvidencePlan {
	if target.Namespace == "" {
		return DeliveryEvidencePlan{}
	}
	key := target.Key()
	return planDeliveryEvidenceForScope(profiles, []string{target.Namespace}, targetAllowed, &key)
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

func CAPITargets(profile *unstructured.Unstructured, allowNamespace func(string) bool) []TargetKey {
	var targets []TargetKey
	for _, ref := range extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")) {
		if ref.Group == CAPIGroup && ref.Kind == "Cluster" && ref.Namespace != "" && ref.Name != "" &&
			(allowNamespace == nil || allowNamespace(ref.Namespace)) {
			targets = append(targets, ref.Key())
		}
	}
	return targets
}

// ProfileEvidenceNamespaces collects the unique caller-visible target
// namespaces needed for ClusterConfiguration / ClusterReport reads on a profile
// detail request.
func ProfileEvidenceNamespaces(
	profile *unstructured.Unstructured,
	selectedTarget *TargetKey,
	requestedNS []string,
	targetAllowed func(string) bool,
	includeEvidence, includePlanOverview bool,
) []string {
	if profile == nil || (!includeEvidence && !includePlanOverview) {
		return nil
	}
	allow := func(ns string) bool {
		if ns == "" {
			return false
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			return false
		}
		return true
	}
	if profile.GetKind() == "Profile" {
		if ns := profile.GetNamespace(); allow(ns) {
			return []string{ns}
		}
		return nil
	}
	if includeEvidence && !includePlanOverview && selectedTarget != nil {
		if allow(selectedTarget.Namespace) {
			return []string{selectedTarget.Namespace}
		}
		return nil
	}
	matching := nestedSlice(profile.Object, "status", "matchingClusters")
	visibleCount := 0
	seen := make(map[string]bool)
	var out []string
	add := func(ns string) {
		if !allow(ns) || seen[ns] {
			return
		}
		seen[ns] = true
		out = append(out, ns)
	}
	for _, raw := range matching {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ns, _ := m["namespace"].(string)
		if !allow(ns) {
			continue
		}
		if requestedNS != nil && !slices.Contains(requestedNS, ns) {
			continue
		}
		visibleCount++
		add(ns)
	}
	if includeEvidence && !includePlanOverview && selectedTarget == nil && visibleCount > maxAutoEvidenceTargets {
		return nil
	}
	if selectedTarget != nil && allow(selectedTarget.Namespace) {
		add(selectedTarget.Namespace)
	}
	slices.Sort(out)
	return out
}

func ProfileHasSetRefs(profile *unstructured.Unstructured) bool {
	if profile == nil {
		return false
	}
	refs := nestedSlice(profile.Object, "spec", "setRefs")
	return len(refs) > 0
}

func ExplainRegistrationNamespaces(profile *unstructured.Unstructured, target *TargetKey, targetAllowed func(string) bool) (sveltosNS, capiNS []string, needSameScope bool) {
	if profile == nil || target == nil ||
		(profile.GetKind() == "Profile" && target.Namespace != profile.GetNamespace()) ||
		(targetAllowed != nil && !targetAllowed(target.Namespace)) {
		return nil, nil, false
	}
	if target.Namespace == "" {
		return nil, nil, true
	}
	if target.Kind == "Cluster" {
		return nil, []string{target.Namespace}, true
	}
	return []string{target.Namespace}, nil, true
}

func DryRunRemovalReportNamespaces(
	profile *unstructured.Unstructured,
	summaries []*unstructured.Unstructured,
	loadedNS, requestedNS []string,
	selectedTarget *TargetKey,
	includePlanOverview bool,
	targetAllowed func(string) bool,
) []string {
	uid := string(profile.GetUID())
	if uid == "" {
		return nil
	}
	seen := make(map[string]bool, len(loadedNS))
	for _, ns := range loadedNS {
		seen[ns] = true
	}
	var out []string
	for _, s := range summaries {
		if s == nil || s.GetDeletionTimestamp() != nil {
			continue
		}
		owned := false
		for _, owner := range s.GetOwnerReferences() {
			if string(owner.UID) == uid && resourceid.GroupFromAPIVersion(owner.APIVersion) == ConfigGroup {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		ns := s.GetNamespace()
		if ns == "" || seen[ns] {
			continue
		}
		if targetAllowed != nil && !targetAllowed(ns) {
			continue
		}
		if profile.GetKind() == "Profile" && ns != profile.GetNamespace() {
			continue
		}
		if !includePlanOverview && selectedTarget != nil && selectedTarget.Namespace != "" && ns != selectedTarget.Namespace {
			continue
		}
		if requestedNS != nil && !slices.Contains(requestedNS, ns) {
			continue
		}
		seen[ns] = true
		out = append(out, ns)
	}
	slices.Sort(out)
	return out
}
