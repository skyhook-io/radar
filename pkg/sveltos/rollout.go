package sveltos

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// rolloutWave holds pre-parsed rollout state for one profile so per-target
// rollout evaluation performs O(1) map lookups rather than O(N) scans.
type rolloutWave struct {
	syncMode      string
	updating      []Ref
	updatingSet   map[TargetKey]bool
	updatedSet    map[TargetKey]bool
	active        bool
	hiddenHolders bool
}

func filterClusterRefsByNamespace(refs []Ref, allowed func(ns string) bool) []Ref {
	if allowed == nil || len(refs) == 0 {
		return refs
	}
	var out []Ref
	for _, c := range refs {
		if allowed(c.Namespace) {
			out = append(out, c)
		}
	}
	return out
}

func parseRolloutWaveForScope(profile *unstructured.Unstructured, callerAllowed func(ns string) bool) rolloutWave {
	if profile == nil || isPaused(profile) {
		return rolloutWave{}
	}
	rawUpdating := extractClusterRefs(nestedSlice(profile.Object, "status", "updatingClusters", "clusters"))
	rawUpdated := extractClusterRefs(nestedSlice(profile.Object, "status", "updatedClusters", "clusters"))

	updating := rawUpdating
	updated := rawUpdated
	if callerAllowed != nil {
		updating = filterClusterRefsByNamespace(rawUpdating, callerAllowed)
		updated = filterClusterRefsByNamespace(rawUpdated, callerAllowed)
	}

	updatingSet := make(map[TargetKey]bool, len(updating))
	for _, c := range updating {
		updatingSet[c.Key()] = true
	}
	updatedSet := make(map[TargetKey]bool, len(updated))
	for _, c := range updated {
		updatedSet[c.Key()] = true
	}

	return rolloutWave{
		syncMode:      nestedString(profile.Object, "spec", "syncMode"),
		updating:      updating,
		updatingSet:   updatingSet,
		updatedSet:    updatedSet,
		active:        len(rawUpdating)+len(rawUpdated) > 0,
		hiddenHolders: len(updating) < len(rawUpdating),
	}
}

func (w rolloutWave) allUpdatingNamespacesCovered(read ScopeRead) bool {
	for _, c := range w.updating {
		if !read.coversNamespace(c.Namespace) {
			return false
		}
	}
	return true
}

func (w rolloutWave) position(key TargetKey, summary *unstructured.Unstructured) RolloutPosition {
	if !w.active {
		return ""
	}
	normKey := normalizeTargetKey(key)
	switch {
	case w.updatingSet[normKey]:
		return RolloutUpdating
	case w.updatedSet[normKey]:
		return RolloutUpdated
	case w.syncMode == "OneTime" && summary != nil:
		return ""
	default:
		return RolloutWaiting
	}
}

// capiControlPlaneInitialized reports whether a Cluster API Cluster carries
// either the ControlPlaneInitialized=True condition or
// status.initialization.controlPlaneInitialized=true.
func capiControlPlaneInitialized(reg *unstructured.Unstructured) bool {
	if reg == nil {
		return false
	}
	for _, raw := range nestedSlice(reg.Object, "status", "conditions") {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if nestedString(cm, "type") == "ControlPlaneInitialized" && nestedString(cm, "status") == "True" {
			return true
		}
	}
	initialized, _ := nestedBool(reg.Object, "status", "initialization", "controlPlaneInitialized")
	return initialized
}

// isClusterPaused reports whether a registration object is paused via
// spec.paused or, for a Cluster API Cluster, the cluster.x-k8s.io/paused annotation.
func isClusterPaused(reg *unstructured.Unstructured) bool {
	if reg == nil {
		return false
	}
	if paused, ok := nestedBool(reg.Object, "spec", "paused"); ok && paused {
		return true
	}
	if isCAPIClusterObject(reg) {
		_, hasAnn := reg.GetAnnotations()[CAPIPauseAnnotation]
		return hasAnn
	}
	return false
}

// isSummaryProvisioned reports whether every kind of content the summary's spec
// configures is recorded as Provisioned, which is when Sveltos frees its rollout
// slot. Content added to a profile has no feature summary until it is processed.
func isSummaryProvisioned(summary *unstructured.Unstructured) bool {
	if summary == nil {
		return false
	}
	rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
	if len(rawFeatures) == 0 {
		return false
	}
	provisioned := map[string]bool{}
	for _, item := range rawFeatures {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if nestedString(fm, "status") != "Provisioned" {
			return false
		}
		provisioned[nestedString(fm, "featureID")] = true
	}
	for field, feature := range map[string]string{"helmCharts": "Helm", "policyRefs": "Resources", "kustomizationRefs": "Kustomize"} {
		if len(nestedSlice(summary.Object, "spec", "clusterProfileSpec", field)) > 0 && !provisioned[feature] {
			return false
		}
	}
	return len(provisioned) > 0
}

// registrationSelectorEligibility evaluates Sveltos' cluster readiness and
// deletion rules for selector matching. CAPI selector readiness requires
// v1beta2 status semantics, so older served versions stay unknown here while
// rollout eligibility below retains its separate check.
func registrationSelectorEligibility(reg *unstructured.Unstructured) (TargetingVerdict, string) {
	// Also covers a cluster that isn't registered, which only a hand-typed API target can name.
	if reg == nil {
		return VerdictUnknown, "Cluster registration is unreadable"
	}
	if reg.GetDeletionTimestamp() != nil {
		return VerdictNoMatch, "Cluster is being deleted"
	}
	switch {
	case isSveltosClusterObject(reg):
		if ready, _ := nestedBool(reg.Object, "status", "ready"); ready {
			return VerdictMatch, "Cluster is ready"
		}
		return VerdictNoMatch, "Cluster is not ready"
	case isCAPIClusterObject(reg):
		if reg.GetAPIVersion() != CAPIGroup+"/v1beta2" {
			return VerdictUnknown, "Cluster API v1beta2 control plane status is unreadable"
		}
		if capiControlPlaneInitialized(reg) {
			return VerdictMatch, "Cluster API control plane is initialized"
		}
		return VerdictNoMatch, "Cluster API control plane is not initialized"
	default:
		return VerdictUnknown, "Cluster registration is unreadable"
	}
}

// targetRegistrationEligible reports whether Sveltos considers the target
// cluster eligible for a rollout slot: its registration object must be present,
// not deleting, not paused, and ready/connected.
func targetRegistrationEligible(reg, summary *unstructured.Unstructured) bool {
	if reg == nil || reg.GetDeletionTimestamp() != nil {
		return false
	}
	if rolloutTargetPaused(reg, summary) {
		return false
	}
	switch {
	case isSveltosClusterObject(reg):
		if ready, _ := nestedBool(reg.Object, "status", "ready"); !ready {
			return false
		}
		// Pull-mode clusters are polled by an in-cluster agent rather than
		// reached from the management cluster, so Sveltos ignores
		// connectionStatus: Down when deciding rollout readiness.
		if pullMode, _ := nestedBool(reg.Object, "spec", "pullMode"); pullMode {
			return true
		}
		return nestedString(reg.Object, "status", "connectionStatus") != "Down"
	case isCAPIClusterObject(reg):
		return capiControlPlaneInitialized(reg)
	default:
		return false
	}
}

func rolloutTargetPaused(reg, summary *unstructured.Unstructured) bool {
	return isPaused(summary) || isClusterPaused(reg)
}

func indexRegistrations(lists ...[]*unstructured.Unstructured) map[TargetKey]*unstructured.Unstructured {
	var total int
	for _, list := range lists {
		total += len(list)
	}
	if total == 0 {
		return nil
	}
	out := make(map[TargetKey]*unstructured.Unstructured, total)
	for _, list := range lists {
		for _, obj := range list {
			if obj == nil {
				continue
			}
			ns, name := obj.GetNamespace(), obj.GetName()
			if ns == "" || name == "" {
				continue
			}
			switch {
			case isSveltosClusterObject(obj):
				out[TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: ns, Name: name}] = obj
			case isCAPIClusterObject(obj):
				out[TargetKey{Group: CAPIGroup, Kind: "Cluster", Namespace: ns, Name: name}] = obj
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractClusterRefs(raw []any) []Ref {
	if len(raw) == 0 {
		return nil
	}
	out := make([]Ref, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ref, ok := clusterRefFromMap(m); ok {
			out = append(out, ref)
		}
	}
	return out
}
