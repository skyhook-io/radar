package sveltos

import (
	"math"
	"reflect"
	"regexp"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var maxUpdatePercentRe = regexp.MustCompile(`^(\d+)%?$`)

// rolloutWave holds pre-parsed rollout state for one profile so per-target
// rollout evaluation performs O(1) map lookups rather than O(N) scans.
type rolloutWave struct {
	syncMode        string
	profilePaused   bool
	pinNS           string
	profileSpec     map[string]any
	normSpec        any
	normSpecOK      bool
	limit           int
	updating        []ClusterRef
	updatingSet     map[TargetKey]bool
	updatedSet      map[TargetKey]bool
	waveFull        bool
	grantUncertain  bool
	restrictedScope bool
}

func profilePinNamespace(profile *unstructured.Unstructured) string {
	if profile != nil && profile.GetKind() == "Profile" {
		return profile.GetNamespace()
	}
	return ""
}

func parseRolloutWave(profile *unstructured.Unstructured) rolloutWave {
	return parseRolloutWaveForScope(profile, nil)
}

func filterClusterRefsByNamespace(refs []ClusterRef, allowed func(ns string) bool) []ClusterRef {
	if allowed == nil || len(refs) == 0 {
		return refs
	}
	var out []ClusterRef
	for _, c := range refs {
		if allowed(c.Namespace) {
			out = append(out, c)
		}
	}
	return out
}

func parseRolloutWaveForScope(profile *unstructured.Unstructured, callerAllowed func(ns string) bool) rolloutWave {
	if profile == nil {
		return rolloutWave{}
	}
	pinNS := profilePinNamespace(profile)
	profileSpec := nestedMap(profile.Object, "spec")
	normSpec, normSpecOK := normalizeSpecForProfile(profileSpec, pinNS)
	rawUpdating := extractClusterRefs(nestedSlice(profile.Object, "status", "updatingClusters", "clusters"))
	rawUpdated := extractClusterRefs(nestedSlice(profile.Object, "status", "updatedClusters", "clusters"))

	restrictedScope := pinNS == "" && callerAllowed != nil
	updating := rawUpdating
	updated := rawUpdated
	if restrictedScope {
		updating = filterClusterRefsByNamespace(rawUpdating, callerAllowed)
		updated = filterClusterRefsByNamespace(rawUpdated, callerAllowed)
	}

	updatingSet := make(map[TargetKey]bool, len(updating))
	for _, c := range updating {
		updatingSet[normalizeTargetKey(c.Key())] = true
	}
	updatedSet := make(map[TargetKey]bool, len(updated))
	for _, c := range updated {
		updatedSet[normalizeTargetKey(c.Key())] = true
	}

	paused := IsPaused(profile)
	intLimit, isPercent, hasLimit := parseMaxUpdateSpec(profile)
	var limit int
	var waveFull, grantUncertain bool
	if !restrictedScope {
		if isPercent {
			limit = maxUpdatePercentLimit(profile, intLimit)
		} else {
			limit = intLimit
		}
		waveFull = limit > 0 && len(updating) >= limit
	} else if hasLimit && !paused {
		if !isPercent && len(updating) >= intLimit {
			limit = intLimit
			waveFull = true
		} else {
			grantUncertain = true
		}
	}

	return rolloutWave{
		syncMode:        nestedString(profileSpec, "syncMode"),
		profilePaused:   paused,
		pinNS:           pinNS,
		profileSpec:     profileSpec,
		normSpec:        normSpec,
		normSpecOK:      normSpecOK,
		limit:           limit,
		updating:        updating,
		updatingSet:     updatingSet,
		updatedSet:      updatedSet,
		waveFull:        waveFull,
		grantUncertain:  grantUncertain,
		restrictedScope: restrictedScope,
	}
}

// HasActiveRolloutWave reports whether profile has a full rollout wave (an
// unpaused profile with maxUpdate > 0 and at least maxUpdate clusters in
// status.updatingClusters), meaning targets outside the wave may be waiting
// and callers should supply cluster registrations to verify eligibility.
func HasActiveRolloutWave(profile *unstructured.Unstructured) bool {
	return hasVisibleActiveRolloutWave(profile, nil)
}

func hasVisibleActiveRolloutWave(profile *unstructured.Unstructured, callerAllowed func(ns string) bool) bool {
	if profile == nil || IsPaused(profile) {
		return false
	}
	w := parseRolloutWaveForScope(profile, callerAllowed)
	return w.waveFull
}

func (w rolloutWave) allUpdatingNamespacesCovered(read ScopeRead) bool {
	for _, c := range w.updating {
		if !read.coversNamespace(c.Namespace) {
			return false
		}
	}
	return true
}

func (w rolloutWave) position(key TargetKey, summary *unstructured.Unstructured, slotEligible bool) RolloutPosition {
	if w.profileSpec == nil && w.limit == 0 && len(w.updating) == 0 {
		return ""
	}
	// Existing OneTime summaries retain their original spec and never re-enter a
	// rollout wave. New OneTime targets (summary == nil) still pass through the
	// wave limit before Sveltos creates their ClusterSummary.
	if w.syncMode == "OneTime" && summary != nil {
		return ""
	}
	normKey := normalizeTargetKey(key)
	throttled := w.waveFull &&
		slotEligible &&
		!w.updatingSet[normKey] &&
		!w.updatedSet[normKey] &&
		!w.profilePaused &&
		(summary == nil || !IsPaused(summary))
	if throttled {
		return RolloutWaiting
	}
	if w.syncMode == "OneTime" || summary == nil {
		return ""
	}
	specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
	if specCopy == nil {
		return ""
	}
	if w.specMatches(specCopy) {
		return RolloutCurrent
	}
	return RolloutPrevious
}

func (w rolloutWave) specMatches(specCopy map[string]any) bool {
	na, aOK := normalizeSpecForProfile(specCopy, w.pinNS)
	if !aOK && !w.normSpecOK {
		return true
	}
	if aOK != w.normSpecOK {
		return false
	}
	return reflect.DeepEqual(na, w.normSpec)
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

// isRegistrationPaused reports whether Sveltos treats a cluster registration as
// paused (releasing an unprovisioned maxUpdate slot during rollout).
func isRegistrationPaused(reg *unstructured.Unstructured) bool {
	if reg == nil {
		return false
	}
	if isClusterPaused(reg) || PauseAnnotationPresent(reg) {
		return true
	}
	_, hasCAPI := reg.GetAnnotations()[CAPIPauseAnnotation]
	return hasCAPI
}

// isSummaryProvisioned reports whether all feature summaries on summary are
// marked Provisioned (matching upstream reviseUpdatingClusterList).
func isSummaryProvisioned(summary *unstructured.Unstructured) bool {
	if summary == nil {
		return false
	}
	rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
	if len(rawFeatures) == 0 {
		return false
	}
	seen := false
	for _, item := range rawFeatures {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		seen = true
		if nestedString(fm, "status") != "Provisioned" {
			return false
		}
	}
	return seen
}

// registrationSelectorEligibility evaluates Sveltos' cluster readiness and
// deletion rules for selector matching. CAPI selector readiness requires
// v1beta2 status semantics, so older served versions stay unknown here while
// rollout eligibility below retains its separate check.
func registrationSelectorEligibility(reg *unstructured.Unstructured) (TargetingVerdict, string) {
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
// not deleting, not paused, and ready/connected. When registration is nil (not
// read), this returns false so Radar never guesses a target is waiting.
func targetRegistrationEligible(reg, summary *unstructured.Unstructured) bool {
	if reg == nil || reg.GetDeletionTimestamp() != nil {
		return false
	}
	if summary != nil && IsPaused(summary) {
		return false
	}
	if isClusterPaused(reg) {
		return false
	}
	switch {
	case isSveltosClusterObject(reg):
		if ready, _ := nestedBool(reg.Object, "status", "ready"); !ready {
			return false
		}
		if PauseAnnotationPresent(reg) {
			return false
		}
		if _, hasAnn := reg.GetAnnotations()[CAPIPauseAnnotation]; hasAnn {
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

func parseMaxUpdateSpec(profile *unstructured.Unstructured) (value int, isPercent bool, hasLimit bool) {
	if profile == nil {
		return 0, false, false
	}
	v, found, err := unstructured.NestedFieldNoCopy(profile.Object, "spec", "maxUpdate")
	if err != nil || !found || v == nil {
		return 0, false, false
	}
	switch n := v.(type) {
	case int:
		if n > 0 {
			return n, false, true
		}
		return 0, false, false
	case int32:
		if n > 0 {
			return int(n), false, true
		}
		return 0, false, false
	case int64:
		if n > 0 {
			return int(n), false, true
		}
		return 0, false, false
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n && n > 0 {
			return int(n), false, true
		}
		return 0, false, false
	case string:
		m := maxUpdatePercentRe.FindStringSubmatch(n)
		if m == nil {
			return 0, false, false
		}
		pct, err := strconv.Atoi(m[1])
		if err != nil || pct <= 0 {
			return 0, false, false
		}
		return pct, true, true
	default:
		return 0, false, false
	}
}

func maxUpdatePercentLimit(profile *unstructured.Unstructured, pct int) int {
	if profile == nil || pct <= 0 {
		return 0
	}
	matchingCount := len(nestedSlice(profile.Object, "status", "matchingClusters"))
	return int(math.Ceil(float64(pct) * float64(matchingCount) / 100.0))
}

func maxUpdateLimit(profile *unstructured.Unstructured) int {
	val, isPct, hasLimit := parseMaxUpdateSpec(profile)
	if !hasLimit {
		return 0
	}
	if isPct {
		return maxUpdatePercentLimit(profile, val)
	}
	return val
}

func extractClusterRefs(raw []any) []ClusterRef {
	if len(raw) == 0 {
		return nil
	}
	out := make([]ClusterRef, 0, len(raw))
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

func profileSpecMatches(profile *unstructured.Unstructured, specCopy map[string]any) bool {
	if profile == nil {
		return false
	}
	pinNS := profilePinNamespace(profile)
	na, aOK := normalizeSpecForProfile(nestedMap(profile.Object, "spec"), pinNS)
	nb, bOK := normalizeSpecForProfile(specCopy, pinNS)
	if !aOK && !bOK {
		return true
	}
	if aOK != bOK {
		return false
	}
	return reflect.DeepEqual(na, nb)
}

// normalizeSpecForProfile mirrors addon-controller's limitReferencesToNamespace
// before normalizing values, so a namespaced Profile omitting namespace on its
// refs compares equal to the namespace-pinned copy persisted in ClusterSummary.
func normalizeSpecForProfile(spec map[string]any, pinNS string) (any, bool) {
	if pinNS == "" || len(spec) == 0 {
		return normalizeSpecValue(spec)
	}
	return normalizeSpecValue(pinProfileSpecReferences(spec, pinNS))
}

func pinProfileSpecReferences(spec map[string]any, ns string) map[string]any {
	out := make(map[string]any, len(spec))
	for k, v := range spec {
		out[k] = v
	}
	if refs, ok := spec["clusterRefs"].([]any); ok && len(refs) > 0 {
		out["clusterRefs"] = pinRefSliceNamespace(refs, ns, false, false)
	}
	if refs, ok := spec["policyRefs"].([]any); ok && len(refs) > 0 {
		out["policyRefs"] = pinRefSliceNamespace(refs, ns, true, false)
	}
	if refs, ok := spec["patchesFrom"].([]any); ok && len(refs) > 0 {
		out["patchesFrom"] = pinRefSliceNamespace(refs, ns, false, false)
	}
	if refs, ok := spec["templateResourceRefs"].([]any); ok && len(refs) > 0 {
		pinned := make([]any, len(refs))
		for i, item := range refs {
			m, ok := item.(map[string]any)
			if !ok {
				pinned[i] = item
				continue
			}
			cp := cloneShallowMap(m)
			if res, ok := m["resource"].(map[string]any); ok {
				resCopy := cloneShallowMap(res)
				resCopy["namespace"] = ns
				cp["resource"] = resCopy
			}
			pinned[i] = cp
		}
		out["templateResourceRefs"] = pinned
	}
	if refs, ok := spec["kustomizationRefs"].([]any); ok && len(refs) > 0 {
		pinned := make([]any, len(refs))
		for i, item := range refs {
			m, ok := item.(map[string]any)
			if !ok {
				pinned[i] = item
				continue
			}
			cp := cloneShallowMap(m)
			if m["remoteURL"] == nil {
				cp["namespace"] = ns
			}
			if vf, ok := m["valuesFrom"].([]any); ok && len(vf) > 0 {
				cp["valuesFrom"] = pinRefSliceNamespace(vf, ns, false, false)
			}
			pinned[i] = cp
		}
		out["kustomizationRefs"] = pinned
	}
	if charts, ok := spec["helmCharts"].([]any); ok && len(charts) > 0 {
		pinned := make([]any, len(charts))
		for i, item := range charts {
			m, ok := item.(map[string]any)
			if !ok {
				pinned[i] = item
				continue
			}
			cp := cloneShallowMap(m)
			if vf, ok := m["valuesFrom"].([]any); ok && len(vf) > 0 {
				cp["valuesFrom"] = pinRefSliceNamespace(vf, ns, false, false)
			}
			if regCfg, ok := m["registryCredentialsConfig"].(map[string]any); ok {
				rc := cloneShallowMap(regCfg)
				rc = defaultSecretRefNamespace(rc, "credentials", ns)
				rc = defaultSecretRefNamespace(rc, "ca", ns)
				cp["registryCredentialsConfig"] = rc
			}
			if sig, ok := m["signatureVerification"].(map[string]any); ok {
				cp["signatureVerification"] = defaultSecretRefNamespace(cloneShallowMap(sig), "secretRef", ns)
			}
			if prov, ok := m["provenanceVerification"].(map[string]any); ok {
				cp["provenanceVerification"] = defaultSecretRefNamespace(cloneShallowMap(prov), "keyringSecretRef", ns)
			}
			pinned[i] = cp
		}
		out["helmCharts"] = pinned
	}
	return out
}

func pinRefSliceNamespace(items []any, ns string, skipWhenRemoteURL, onlyWhenEmpty bool) []any {
	out := make([]any, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			out[i] = item
			continue
		}
		if skipWhenRemoteURL && m["remoteURL"] != nil {
			out[i] = item
			continue
		}
		if onlyWhenEmpty && nestedString(m, "namespace") != "" {
			out[i] = item
			continue
		}
		cp := cloneShallowMap(m)
		cp["namespace"] = ns
		out[i] = cp
	}
	return out
}

func defaultSecretRefNamespace(parent map[string]any, field, ns string) map[string]any {
	ref, ok := parent[field].(map[string]any)
	if !ok || nestedString(ref, "namespace") != "" {
		return parent
	}
	cp := cloneShallowMap(ref)
	cp["namespace"] = ns
	parent[field] = cp
	return parent
}

func cloneShallowMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// normalizeSpecValue drops nil, empty maps, and empty slices recursively and
// normalizes whole-number floats and integer widths to int64 so API-server
// unstructured maps and JSON-decoded fixtures compare identically.
func normalizeSpecValue(v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			return nil, false
		}
		out := make(map[string]any, len(x))
		for k, item := range x {
			if norm, ok := normalizeSpecValue(item); ok {
				out[k] = norm
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	case []any:
		if len(x) == 0 {
			return nil, false
		}
		out := make([]any, len(x))
		for i, item := range x {
			if norm, ok := normalizeSpecValue(item); ok {
				out[i] = norm
			}
		}
		return out, true
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
		return x, true
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && math.Trunc(x) == x && x >= math.MinInt64 && x <= math.MaxInt64 {
			return int64(x), true
		}
		return x, true
	default:
		return v, true
	}
}
