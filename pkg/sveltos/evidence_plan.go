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
		if nestedString(p.Object, "spec", "syncMode") == "DryRun" {
			for _, ref := range matching {
				if !allowInScope(ref.Namespace, namespaced, profileNS) {
					continue
				}
				repNS[ref.Namespace] = true
			}
			continue
		}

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

func CAPITargets(profile *unstructured.Unstructured, allowNamespace func(string) bool) []TargetKey {
	matches := nestedSlice(profile.Object, "status", "matchingClusters")
	var targets []TargetKey
	for _, raw := range matches {
		ref, ok := raw.(map[string]any)
		if !ok || ref["kind"] != "Cluster" {
			continue
		}
		version, _ := ref["apiVersion"].(string)
		if resourceid.GroupFromAPIVersion(version) != CAPIGroup {
			continue
		}
		namespace, _ := ref["namespace"].(string)
		name, _ := ref["name"].(string)
		if name == "" || namespace == "" {
			continue
		}
		if allowNamespace != nil && !allowNamespace(namespace) {
			continue
		}
		targets = append(targets, TargetKey{Group: CAPIGroup, Kind: "Cluster", Namespace: namespace, Name: name})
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
	if includeEvidence && !includePlanOverview && selectedTarget == nil && visibleCount > MaxAutoEvidenceTargets {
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

func ExplainRegistrationNamespaces(profile *unstructured.Unstructured, targets []TargetKey, targetAllowed func(string) bool) (sveltosNS, capiNS []string, needSameScope bool) {
	if profile == nil || len(targets) == 0 {
		return nil, nil, false
	}
	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()
	seenSveltos := make(map[string]bool)
	seenCAPI := make(map[string]bool)
	for _, tk := range targets {
		if namespaced && tk.Namespace != profileNS {
			continue
		}
		if targetAllowed != nil && !targetAllowed(tk.Namespace) {
			continue
		}
		needSameScope = true
		if tk.Namespace == "" {
			continue
		}
		if tk.Kind == "Cluster" {
			if !seenCAPI[tk.Namespace] {
				seenCAPI[tk.Namespace] = true
				capiNS = append(capiNS, tk.Namespace)
			}
		} else if !seenSveltos[tk.Namespace] {
			seenSveltos[tk.Namespace] = true
			sveltosNS = append(sveltosNS, tk.Namespace)
		}
	}
	slices.Sort(sveltosNS)
	slices.Sort(capiNS)
	return sveltosNS, capiNS, needSameScope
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
