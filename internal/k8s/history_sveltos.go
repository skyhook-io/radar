package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const (
	maxSveltosSummaryItems           = 6
	maxSveltosRolloutSummaryClusters = 3
	sveltosInlineFingerprintPrefix   = "sveltos-inline:sha256:"
)

var (
	// sveltosInlineConfigCovered suppresses the generic spec backstop on inline
	// value/patch blobs that diffSveltosInlineConfig reports by release/ref
	// identity with hidden markers.
	sveltosInlineConfigCovered = []string{
		"spec.helmCharts[*].values",
		"spec.kustomizationRefs[*].values",
		"spec.patches[*].patch",
	}
	sveltosProfileHandledStatus = []string{
		"matchingClusters",
		"conditions",
		"reconciliationSuspended",
		"suspensionReason",
		"failedClusters",
	}
	sveltosSummaryHandledStatus = []string{
		"failureMessage",
		"dependencies",
		"reconciliationSuspended",
		"suspensionReason",
		"conditions",
		"featureSummaries",
		"helmReleaseSummaries",
		"nextReconcileTime",
	}
	sveltosReportHandledStatus = []string{
		"resourceReports",
		"helmResourceReports",
		"kustomizeResourceReports",
		"releaseReports",
	}
	sveltosReportResourceLists = []string{
		"resourceReports",
		"helmResourceReports",
		"kustomizeResourceReports",
	}
	sveltosFeatureHandledFields = []string{
		"featureID",
		"status",
		"failureMessage",
		"failureReason",
		"consecutiveFailures",
	}
	sveltosHelmReleaseHandledFields = []string{
		"releaseName",
		"releaseNamespace",
		"status",
		"conflictMessage",
		"failureMessage",
		"chartVersion",
	}
)

// prepareSveltosInlineConfig drops last-applied-configuration and replaces
// inline Helm/Kustomize values and patch bodies with stable irreversible
// fingerprints so the differ detects edits without retaining raw content.
func prepareSveltosInlineConfig(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil || u.Object == nil {
		return u
	}
	if resourceid.GroupFromAPIVersion(u.GetAPIVersion()) != sveltos.ConfigGroup {
		return u
	}
	unstructured.RemoveNestedField(u.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
	switch u.GetKind() {
	case "ClusterProfile", "Profile":
		fingerprintSveltosInlineSpec(u.Object, "spec")
	case "ClusterSummary":
		fingerprintSveltosInlineSpec(u.Object, "spec", "clusterProfileSpec")
	}
	return u
}

func fingerprintSveltosInlineSpec(obj map[string]any, specPath ...string) {
	rawSpec, found, _ := unstructured.NestedFieldNoCopy(obj, specPath...)
	spec, ok := rawSpec.(map[string]any)
	if !found || !ok || spec == nil {
		return
	}
	for _, target := range []struct {
		sliceKey string
		valueKey string
	}{
		{"helmCharts", "values"},
		{"kustomizationRefs", "values"},
		{"patches", "patch"},
	} {
		items, ok := spec[target.sliceKey].([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			raw, exists := m[target.valueKey]
			if !exists {
				continue
			}
			if fp, ok := fingerprintSveltosInlineValue(raw); ok {
				m[target.valueKey] = fp
			} else {
				delete(m, target.valueKey)
			}
		}
	}
}

func fingerprintSveltosInlineValue(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	var payload []byte
	switch typed := v.(type) {
	case string:
		if typed == "" {
			return "", false
		}
		payload = append([]byte("s:"), typed...)
	case map[string]any:
		if len(typed) == 0 {
			return "", false
		}
		raw, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		payload = append([]byte("j:"), raw...)
	case []any:
		if len(typed) == 0 {
			return "", false
		}
		raw, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		payload = append([]byte("j:"), raw...)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			payload = []byte(fmt.Sprintf("v:%T:%v", typed, typed))
		} else {
			payload = append([]byte("j:"), raw...)
		}
	}
	sum := sha256.Sum256(payload)
	return sveltosInlineFingerprintPrefix + hex.EncodeToString(sum[:16]), true
}

func prepareSveltosClusterReport(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil {
		return nil
	}
	k8score.RedactSveltosClusterReportWith(u.Object, aicontext.RedactSecrets)
	return u
}

func diffSveltosProfile(oldObj, newObj any) ([]FieldChange, []string) {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		warnUnstructuredAssertFailed("ClusterProfile", newObj)
		return nil, nil
	}

	var d statusDiff
	d.deletion(oldU, newU)
	diffSveltosPauseAnnotation(&d, oldU, newU)
	diffSveltosInlineConfig(&d, oldU, newU)
	diffSveltosMatchingClusters(&d, oldU, newU)
	d.conditions(oldU, newU, genericConditionSummary)
	diffSveltosSuspension(&d, oldU, newU)
	diffSveltosUpdatingClusters(&d, oldU, newU)
	diffSveltosFailedClusters(&d, oldU, newU)
	d.otherStatus(sveltosProfileStatusForOtherStatus(oldU), sveltosProfileStatusForOtherStatus(newU), sveltosProfileHandledStatus)
	return d.changes, d.summary
}

func diffSveltosClusterSummary(oldObj, newObj any) ([]FieldChange, []string) {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		warnUnstructuredAssertFailed("ClusterSummary", newObj)
		return nil, nil
	}

	var d statusDiff
	d.deletion(oldU, newU)
	diffSveltosPauseAnnotation(&d, oldU, newU)
	diffSveltosSummaryFailure(&d, oldU, newU)
	diffSveltosSummaryDependencies(&d, oldU, newU)
	diffSveltosSuspension(&d, oldU, newU)
	d.conditions(oldU, newU, genericConditionSummary)
	diffSveltosFeatureSummaries(&d, oldU, newU)
	diffSveltosHelmReleaseSummaries(&d, oldU, newU)
	diffSveltosSummaryOtherStatus(&d, oldU, newU)
	return d.changes, d.summary
}

func diffSveltosClusterReport(oldObj, newObj any) ([]FieldChange, []string) {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		warnUnstructuredAssertFailed("ClusterReport", newObj)
		return nil, nil
	}

	var d statusDiff
	d.deletion(oldU, newU)
	diffSveltosReportEntries(&d, oldU, newU)
	d.otherStatus(sveltosStatusWithoutNoise(oldU), sveltosStatusWithoutNoise(newU), sveltosReportHandledStatus)
	return d.changes, d.summary
}

func diffSveltosPauseAnnotation(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldPaused := sveltos.PauseAnnotationPresent(oldU)
	newPaused := sveltos.PauseAnnotationPresent(newU)
	if oldPaused == newPaused {
		return
	}
	oldVal := oldU.GetAnnotations()[sveltos.PauseAnnotation]
	newVal := newU.GetAnnotations()[sveltos.PauseAnnotation]
	d.add(
		"metadata.annotations["+sveltos.PauseAnnotation+"]",
		optionalString(boundMessage(oldVal), oldPaused),
		optionalString(boundMessage(newVal), newPaused),
	)
	if newPaused {
		d.summary = append(d.summary, "paused")
	} else {
		d.summary = append(d.summary, "resumed")
	}
}

func diffSveltosSuspension(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldSusp, _, _ := unstructured.NestedBool(oldU.Object, "status", "reconciliationSuspended")
	newSusp, _, _ := unstructured.NestedBool(newU.Object, "status", "reconciliationSuspended")
	oldReason, _, _ := unstructured.NestedString(oldU.Object, "status", "suspensionReason")
	newReason, _, _ := unstructured.NestedString(newU.Object, "status", "suspensionReason")

	if oldSusp != newSusp {
		d.add("status.reconciliationSuspended", oldSusp, newSusp)
		if newSusp {
			if newReason != "" {
				d.summary = append(d.summary, fmt.Sprintf("reconciliation suspended (%s)", boundMessage(newReason)))
			} else {
				d.summary = append(d.summary, "reconciliation suspended")
			}
		} else {
			d.summary = append(d.summary, "reconciliation resumed")
		}
	}
	if oldReason != newReason {
		d.add("status.suspensionReason", optionalMessage(oldReason, oldReason != ""), optionalMessage(newReason, newReason != ""))
		if oldSusp == newSusp {
			if newReason == "" {
				d.summary = append(d.summary, "suspension reason cleared")
			} else {
				d.summary = append(d.summary, "suspension reason changed")
			}
		}
	}
}

type sveltosClusterKey struct {
	kind, namespace, name string
}

func (k sveltosClusterKey) nsName() string {
	if k.namespace == "" {
		return k.name
	}
	return k.namespace + "/" + k.name
}

func sveltosClusterLabels(keys map[sveltosClusterKey]struct{}) map[sveltosClusterKey]string {
	nsNameCount := make(map[string]int, len(keys))
	for k := range keys {
		nsNameCount[k.nsName()]++
	}
	labels := make(map[sveltosClusterKey]string, len(keys))
	for k := range keys {
		base := k.nsName()
		if nsNameCount[base] > 1 && k.kind != "" {
			labels[k] = k.kind + "/" + base
		} else {
			labels[k] = base
		}
	}
	return labels
}

func sveltosClusterRefKey(m map[string]any) (sveltosClusterKey, bool) {
	if m == nil {
		return sveltosClusterKey{}, false
	}
	name, _ := m["name"].(string)
	if name == "" {
		return sveltosClusterKey{}, false
	}
	kind, _ := m["kind"].(string)
	ns, _ := m["namespace"].(string)
	return sveltosClusterKey{kind: kind, namespace: ns, name: name}, true
}

func diffSveltosInlineConfig(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	var summaries []string
	diffSveltosInlineSlice(d, oldU, newU, "helmCharts", "values", sveltosInlineHelmChartIDs, &summaries)
	diffSveltosInlineSlice(d, oldU, newU, "kustomizationRefs", "values", sveltosInlineKustomizationRefIDs, &summaries)
	diffSveltosInlineSlice(d, oldU, newU, "patches", "patch", sveltosInlinePatchIDs, &summaries)
	if len(summaries) > 0 {
		d.summary = append(d.summary, joinBoundedSummary(summaries, maxSveltosSummaryItems))
	}
}

func diffSveltosInlineSlice(
	d *statusDiff,
	oldU, newU *unstructured.Unstructured,
	sliceKey, valueKey string,
	identify func(oldItems, newItems []any) ([]string, []string),
	summaries *[]string,
) {
	oldItems, _, _ := unstructured.NestedSlice(oldU.Object, "spec", sliceKey)
	newItems, _, _ := unstructured.NestedSlice(newU.Object, "spec", sliceKey)
	if len(oldItems) == 0 && len(newItems) == 0 {
		return
	}
	oldIDs, newIDs := identify(oldItems, newItems)
	oldVals := sveltosInlineValuesByID(oldItems, oldIDs, valueKey)
	newVals := sveltosInlineValuesByID(newItems, newIDs, valueKey)
	if len(oldVals) == 0 && len(newVals) == 0 {
		return
	}
	ids := make([]string, 0, len(oldVals)+len(newVals))
	seen := make(map[string]struct{}, len(oldVals)+len(newVals))
	for id := range oldVals {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range newVals {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	for _, id := range ids {
		oldFP, oldOK := oldVals[id]
		newFP, newOK := newVals[id]
		if oldOK == newOK && oldFP == newFP {
			continue
		}
		path := "spec." + sliceKey + "[" + id + "]." + valueKey
		oldShown, newShown := hiddenValues(oldOK, newOK)
		d.add(path, oldShown, newShown)
		*summaries = append(*summaries, fmt.Sprintf("%s: %s %s", path, mapKeyVerb(oldOK, newOK), hiddenValueMarker))
	}
}

func sveltosInlineValuesByID(items []any, ids []string, valueKey string) map[string]string {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]string, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		raw, exists := m[valueKey]
		if !exists || raw == nil {
			continue
		}
		var fp string
		if s, ok := raw.(string); ok {
			if s == "" {
				continue
			}
			fp = s
		} else if hashed, ok := fingerprintSveltosInlineValue(raw); ok {
			fp = hashed
		} else {
			continue
		}
		out[ids[i]] = fp
	}
	return out
}

func disambiguateSveltosIDs(base []string) []string {
	counts := make(map[string]int, len(base))
	for _, id := range base {
		counts[id]++
	}
	seen := make(map[string]int, len(base))
	out := make([]string, len(base))
	for i, id := range base {
		if counts[id] > 1 {
			seen[id]++
			out[i] = fmt.Sprintf("%s#%d", id, seen[id])
		} else {
			out[i] = id
		}
	}
	return out
}

func sveltosInlineHelmChartIDs(oldItems, newItems []any) ([]string, []string) {
	extract := func(items []any) []string {
		base := make([]string, len(items))
		for i, item := range items {
			m, _ := item.(map[string]any)
			name, _ := m["releaseName"].(string)
			if name == "" {
				name, _ = m["chartName"].(string)
			}
			ns, _ := m["releaseNamespace"].(string)
			switch {
			case ns != "" && name != "":
				base[i] = ns + "/" + name
			case name != "":
				base[i] = name
			default:
				base[i] = strconv.Itoa(i)
			}
		}
		return disambiguateSveltosIDs(base)
	}
	return extract(oldItems), extract(newItems)
}

func sveltosInlineKustomizationRefIDs(oldItems, newItems []any) ([]string, []string) {
	type refMeta struct {
		base, kind, path string
	}
	parse := func(items []any) []refMeta {
		out := make([]refMeta, len(items))
		for i, item := range items {
			m, _ := item.(map[string]any)
			name, _ := m["name"].(string)
			ns, _ := m["namespace"].(string)
			var base string
			switch {
			case ns != "" && name != "":
				base = ns + "/" + name
			case name != "":
				base = name
			default:
				base = strconv.Itoa(i)
			}
			kind, _ := m["kind"].(string)
			p, _ := m["path"].(string)
			out[i] = refMeta{base: base, kind: kind, path: p}
		}
		return out
	}
	oldMeta := parse(oldItems)
	newMeta := parse(newItems)

	// Disambiguate a base ns/name whenever distinct paths or kinds share it on
	// either side so adding a second path does not rename the existing entry.
	type disambig struct {
		paths map[string]struct{}
		kinds map[string]struct{}
	}
	byBase := make(map[string]*disambig)
	record := func(list []refMeta) {
		for _, rm := range list {
			d := byBase[rm.base]
			if d == nil {
				d = &disambig{paths: map[string]struct{}{}, kinds: map[string]struct{}{}}
				byBase[rm.base] = d
			}
			d.paths[rm.path] = struct{}{}
			d.kinds[rm.kind] = struct{}{}
		}
	}
	record(oldMeta)
	record(newMeta)

	format := func(list []refMeta) []string {
		ids := make([]string, len(list))
		for i, rm := range list {
			id := rm.base
			d := byBase[rm.base]
			if len(d.kinds) > 1 && rm.kind != "" {
				id = rm.kind + "/" + id
			}
			if len(d.paths) > 1 && rm.path != "" {
				id += ":" + rm.path
			}
			ids[i] = id
		}
		return disambiguateSveltosIDs(ids)
	}
	return format(oldMeta), format(newMeta)
}

func sveltosPatchBaseLabel(item any, index int) string {
	m, _ := item.(map[string]any)
	target, _ := m["target"].(map[string]any)
	kind, _ := target["kind"].(string)
	ns, _ := target["namespace"].(string)
	name, _ := target["name"].(string)
	obj := name
	if ns != "" && name != "" {
		obj = ns + "/" + name
	} else if ns != "" {
		obj = ns
	}
	switch {
	case kind != "" && obj != "":
		return kind + " " + obj
	case kind != "":
		return kind
	case obj != "":
		return obj
	default:
		return strconv.Itoa(index)
	}
}

func sveltosPatchExactKey(item any) string {
	raw, err := json.Marshal(item)
	if err != nil {
		return fmt.Sprintf("%#v", item)
	}
	return string(raw)
}

func sveltosInlinePatchIDs(oldItems, newItems []any) ([]string, []string) {
	oldIDs := make([]string, len(oldItems))
	newIDs := make([]string, len(newItems))

	type groupIndices struct {
		oldIdx []int
		newIdx []int
	}
	groups := make(map[string]*groupIndices)
	var groupOrder []string
	ensureGroup := func(base string) *groupIndices {
		g := groups[base]
		if g == nil {
			g = &groupIndices{}
			groups[base] = g
			groupOrder = append(groupOrder, base)
		}
		return g
	}
	for i, item := range oldItems {
		g := ensureGroup(sveltosPatchBaseLabel(item, i))
		g.oldIdx = append(g.oldIdx, i)
	}
	for i, item := range newItems {
		g := ensureGroup(sveltosPatchBaseLabel(item, i))
		g.newIdx = append(g.newIdx, i)
	}

	for _, base := range groupOrder {
		g := groups[base]
		if len(g.oldIdx) <= 1 && len(g.newIdx) <= 1 {
			for _, oi := range g.oldIdx {
				oldIDs[oi] = base
			}
			for _, ni := range g.newIdx {
				newIDs[ni] = base
			}
			continue
		}

		// Match unchanged patches across both sides before assigning suffixes so
		// adding or removing a sibling patch for the same target does not turn
		// the surviving patch into a rename + removal.
		newKeys := make([]string, len(g.newIdx))
		for j, ni := range g.newIdx {
			newKeys[j] = sveltosPatchExactKey(newItems[ni])
		}
		matchedOld := make([]bool, len(g.oldIdx))
		matchedNew := make([]bool, len(g.newIdx))
		slot := 0
		nextID := func() string {
			slot++
			return fmt.Sprintf("%s#%d", base, slot)
		}

		for i, oi := range g.oldIdx {
			ok := sveltosPatchExactKey(oldItems[oi])
			for j, nk := range newKeys {
				if matchedNew[j] || nk != ok {
					continue
				}
				id := nextID()
				oldIDs[oi] = id
				newIDs[g.newIdx[j]] = id
				matchedOld[i] = true
				matchedNew[j] = true
				break
			}
		}

		var remOld, remNew []int
		for i, oi := range g.oldIdx {
			if !matchedOld[i] {
				remOld = append(remOld, oi)
			}
		}
		for j, ni := range g.newIdx {
			if !matchedNew[j] {
				remNew = append(remNew, ni)
			}
		}
		paired := min(len(remOld), len(remNew))
		for k := 0; k < paired; k++ {
			id := nextID()
			oldIDs[remOld[k]] = id
			newIDs[remNew[k]] = id
		}
		for _, oi := range remOld[paired:] {
			oldIDs[oi] = nextID()
		}
		for _, ni := range remNew[paired:] {
			newIDs[ni] = nextID()
		}
	}
	return oldIDs, newIDs
}

func sveltosClusterRefSet(u *unstructured.Unstructured, fields ...string) map[sveltosClusterKey]struct{} {
	items, _, _ := unstructured.NestedSlice(u.Object, fields...)
	if len(items) == 0 {
		return nil
	}
	out := make(map[sveltosClusterKey]struct{}, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if key, ok := sveltosClusterRefKey(m); ok {
			out[key] = struct{}{}
		}
	}
	return out
}

func diffSveltosMatchingClusters(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldSet := sveltosClusterRefSet(oldU, "status", "matchingClusters")
	newSet := sveltosClusterRefSet(newU, "status", "matchingClusters")
	oldLabels, newLabels, added, removed := diffSveltosClusterSets(oldSet, newSet)
	if len(added) == 0 && len(removed) == 0 {
		return
	}

	d.add("status.matchingClusters", optionalStringSlice(oldLabels), optionalStringSlice(newLabels))

	deltas := make([]string, 0, len(added)+len(removed))
	for _, l := range added {
		deltas = append(deltas, "+"+l)
	}
	for _, l := range removed {
		deltas = append(deltas, "−"+l)
	}
	d.summary = append(d.summary, "matching clusters: "+joinBoundedSummary(deltas, maxSveltosSummaryItems))
}

func diffSveltosUpdatingClusters(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldSet := sveltosClusterRefSet(oldU, "status", "updatingClusters", "clusters")
	newSet := sveltosClusterRefSet(newU, "status", "updatingClusters", "clusters")
	oldLabels, newLabels, added, removed := diffSveltosClusterSets(oldSet, newSet)
	if len(added) == 0 && len(removed) == 0 {
		return
	}

	d.add("status.updatingClusters.clusters", optionalStringSlice(oldLabels), optionalStringSlice(newLabels))

	switch {
	case len(oldSet) == 0:
		unit := "clusters"
		if len(newLabels) == 1 {
			unit = "cluster"
		}
		d.summary = append(d.summary, fmt.Sprintf("rollout started: %d %s updating (%s)", len(newLabels), unit, joinBoundedSummary(newLabels, maxSveltosRolloutSummaryClusters)))
	case len(newSet) == 0:
		if sveltosRolloutCompleted(oldSet, newU) {
			d.summary = append(d.summary, "rollout finished")
		} else {
			d.summary = append(d.summary, "no clusters updating")
		}
	default:
		deltas := make([]string, 0, len(added)+len(removed))
		for _, l := range added {
			deltas = append(deltas, "+"+l)
		}
		for _, l := range removed {
			deltas = append(deltas, "−"+l)
		}
		d.summary = append(d.summary, "rollout updating: "+joinBoundedSummary(deltas, maxSveltosSummaryItems))
	}
}

func sveltosRolloutCompleted(oldUpdating map[sveltosClusterKey]struct{}, newU *unstructured.Unstructured) bool {
	newUpdated := sveltosClusterRefSet(newU, "status", "updatedClusters", "clusters")
	if len(newUpdated) == 0 || !sveltosClusterSetContainsAll(newUpdated, oldUpdating) {
		return false
	}
	newMatching := sveltosClusterRefSet(newU, "status", "matchingClusters")
	return sveltosClusterSetContainsAll(newUpdated, newMatching)
}

func sveltosClusterSetContainsAll(superset, subset map[sveltosClusterKey]struct{}) bool {
	for k := range subset {
		if _, ok := superset[k]; !ok {
			return false
		}
	}
	return true
}

func diffSveltosClusterSets(oldSet, newSet map[sveltosClusterKey]struct{}) (oldLabels, newLabels, added, removed []string) {
	allKeys := make(map[sveltosClusterKey]struct{}, len(oldSet)+len(newSet))
	for k := range oldSet {
		allKeys[k] = struct{}{}
	}
	for k := range newSet {
		allKeys[k] = struct{}{}
	}
	labels := sveltosClusterLabels(allKeys)

	for k := range newSet {
		if _, ok := oldSet[k]; !ok {
			added = append(added, labels[k])
		}
	}
	for k := range oldSet {
		if _, ok := newSet[k]; !ok {
			removed = append(removed, labels[k])
		}
	}
	if len(added) == 0 && len(removed) == 0 {
		return nil, nil, nil, nil
	}

	sort.Strings(added)
	sort.Strings(removed)

	oldLabels = make([]string, 0, len(oldSet))
	for k := range oldSet {
		oldLabels = append(oldLabels, labels[k])
	}
	sort.Strings(oldLabels)

	newLabels = make([]string, 0, len(newSet))
	for k := range newSet {
		newLabels = append(newLabels, labels[k])
	}
	sort.Strings(newLabels)
	return oldLabels, newLabels, added, removed
}

func sveltosFailedClusterMap(u *unstructured.Unstructured) map[sveltosClusterKey]string {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "failedClusters")
	if len(items) == 0 {
		return nil
	}
	out := make(map[sveltosClusterKey]string, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		refMap, _ := m["clusterRef"].(map[string]any)
		key, ok := sveltosClusterRefKey(refMap)
		if !ok {
			continue
		}
		msg, _ := m["failureMessage"].(string)
		out[key] = msg
	}
	return out
}

func diffSveltosFailedClusters(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldMap := sveltosFailedClusterMap(oldU)
	newMap := sveltosFailedClusterMap(newU)
	if len(oldMap) == 0 && len(newMap) == 0 {
		return
	}
	allKeys := make(map[sveltosClusterKey]struct{}, len(oldMap)+len(newMap))
	for k := range oldMap {
		allKeys[k] = struct{}{}
	}
	for k := range newMap {
		allKeys[k] = struct{}{}
	}
	labels := sveltosClusterLabels(allKeys)

	sortedKeys := make([]sveltosClusterKey, 0, len(allKeys))
	for k := range allKeys {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Slice(sortedKeys, func(i, j int) bool {
		if sortedKeys[i].namespace != sortedKeys[j].namespace {
			return sortedKeys[i].namespace < sortedKeys[j].namespace
		}
		if sortedKeys[i].name != sortedKeys[j].name {
			return sortedKeys[i].name < sortedKeys[j].name
		}
		return sortedKeys[i].kind < sortedKeys[j].kind
	})

	for _, k := range sortedKeys {
		oldMsg, oldOK := oldMap[k]
		newMsg, newOK := newMap[k]
		if oldOK == newOK && oldMsg == newMsg {
			continue
		}
		label := labels[k]
		d.add("status.failedClusters["+label+"]", failedClusterValue(oldMsg, oldOK), failedClusterValue(newMsg, newOK))
		switch {
		case !oldOK:
			d.summary = append(d.summary, fmt.Sprintf("cluster %s failed", label))
		case !newOK:
			d.summary = append(d.summary, fmt.Sprintf("cluster %s failure cleared", label))
		default:
			d.summary = append(d.summary, fmt.Sprintf("cluster %s failure changed", label))
		}
	}
}

func failedClusterValue(msg string, present bool) any {
	if !present {
		return nil
	}
	if msg == "" {
		return "failed"
	}
	return boundMessage(msg)
}

func diffSveltosSummaryFailure(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldFail, _, _ := unstructured.NestedString(oldU.Object, "status", "failureMessage")
	newFail, _, _ := unstructured.NestedString(newU.Object, "status", "failureMessage")
	if oldFail == newFail {
		return
	}
	d.add("status.failureMessage", optionalMessage(oldFail, oldFail != ""), optionalMessage(newFail, newFail != ""))
	switch {
	case newFail == "":
		d.summary = append(d.summary, "failure cleared")
	case oldFail == "":
		d.summary = append(d.summary, "failed")
	default:
		d.summary = append(d.summary, "failure message changed")
	}
}

func diffSveltosSummaryDependencies(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldDeps, _, _ := unstructured.NestedString(oldU.Object, "status", "dependencies")
	newDeps, _, _ := unstructured.NestedString(newU.Object, "status", "dependencies")
	if oldDeps == newDeps {
		return
	}
	d.add("status.dependencies", optionalMessage(oldDeps, oldDeps != ""), optionalMessage(newDeps, newDeps != ""))
	switch {
	case newDeps == "":
		d.summary = append(d.summary, "dependencies cleared")
	case newDeps == "All dependencies deployed" || newDeps == "no dependencies":
		d.summary = append(d.summary, "dependencies satisfied")
	default:
		d.summary = append(d.summary, "dependencies changed")
	}
}

func sveltosSummaryDryRun(u *unstructured.Unstructured) bool {
	syncMode, _, _ := unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
	return syncMode == "DryRun"
}

// effectiveTimelineFeatureStatus collapses retrying Provisioning states into
// Failed so retry loops (Failed -> Provisioning-with-failure -> Failed) do not
// emit timeline rows on each retry attempt.
func effectiveTimelineFeatureStatus(ef sveltos.EffectiveFeature) string {
	if ef.Retrying {
		return "Failed"
	}
	return ef.DisplayStatus
}

type sveltosObservedFeature struct {
	ef             sveltos.EffectiveFeature
	effectiveState string
	driftDetected  string
}

func sveltosFeaturesByID(u *unstructured.Unstructured) map[string]sveltosObservedFeature {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	if len(items) == 0 {
		return nil
	}
	dryRun := sveltosSummaryDryRun(u)
	out := make(map[string]sveltosObservedFeature, len(items))
	for _, item := range items {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ef := sveltos.EffectiveFeatureState(fm, dryRun)
		if ef.FeatureID == "" {
			continue
		}
		driftDetected, _, _ := unstructured.NestedString(fm, "driftHistory", "lastDetectedTime")
		out[ef.FeatureID] = sveltosObservedFeature{
			ef:             ef,
			effectiveState: effectiveTimelineFeatureStatus(ef),
			driftDetected:  driftDetected,
		}
	}
	return out
}

func diffSveltosFeatureSummaries(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldF := sveltosFeaturesByID(oldU)
	newF := sveltosFeaturesByID(newU)
	if len(oldF) == 0 && len(newF) == 0 {
		return
	}
	ids := make([]string, 0, len(oldF)+len(newF))
	seen := make(map[string]struct{}, len(oldF)+len(newF))
	for id := range oldF {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range newF {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	for _, id := range ids {
		o, oldOK := oldF[id]
		n, newOK := newF[id]
		path := "status.featureSummaries[" + id + "]"

		stateChanged := oldOK != newOK || o.effectiveState != n.effectiveState
		msgChanged := o.ef.FailureMessage != n.ef.FailureMessage
		reasonChanged := o.ef.FailureReason != n.ef.FailureReason
		driftChanged := o.driftDetected != n.driftDetected

		if stateChanged {
			d.add(path+".status", optionalString(o.effectiveState, oldOK), optionalString(n.effectiveState, newOK))
			switch {
			case !oldOK:
				d.summary = append(d.summary, fmt.Sprintf("%s: %s", id, n.effectiveState))
			case !newOK:
				d.summary = append(d.summary, fmt.Sprintf("%s removed", id))
			default:
				d.summary = append(d.summary, fmt.Sprintf("%s: %s → %s", id, o.effectiveState, n.effectiveState))
			}
		}
		if msgChanged {
			d.add(
				path+".failureMessage",
				optionalMessage(o.ef.FailureMessage, oldOK && o.ef.FailureMessage != ""),
				optionalMessage(n.ef.FailureMessage, newOK && n.ef.FailureMessage != ""),
			)
			if !stateChanged {
				switch {
				case n.ef.FailureMessage == "":
					d.summary = append(d.summary, id+" failure cleared")
				case n.ef.ConsecutiveFailures > 1:
					d.summary = append(d.summary, fmt.Sprintf("%s failure changed (failures: %d)", id, n.ef.ConsecutiveFailures))
				default:
					d.summary = append(d.summary, id+" failure changed")
				}
			}
		}
		if reasonChanged {
			d.add(
				path+".failureReason",
				optionalString(o.ef.FailureReason, oldOK && o.ef.FailureReason != ""),
				optionalString(n.ef.FailureReason, newOK && n.ef.FailureReason != ""),
			)
			if !stateChanged && !msgChanged {
				d.summary = append(d.summary, id+" failure reason changed")
			}
		}
		if (stateChanged || msgChanged || reasonChanged) && newOK && n.ef.Failing && n.ef.ConsecutiveFailures > 0 && o.ef.ConsecutiveFailures != n.ef.ConsecutiveFailures {
			d.add(path+".consecutiveFailures", o.ef.ConsecutiveFailures, n.ef.ConsecutiveFailures)
		}
		if driftChanged {
			d.add(
				path+".driftHistory.lastDetectedTime",
				optionalString(o.driftDetected, o.driftDetected != ""),
				optionalString(n.driftDetected, n.driftDetected != ""),
			)
			if n.driftDetected != "" {
				d.summary = append(d.summary, id+": drift detected")
			} else {
				d.summary = append(d.summary, id+": drift history cleared")
			}
		}
	}
}

type sveltosObservedHelmRelease struct {
	status          string
	conflictMessage string
	failureMessage  string
	chartVersion    string
}

func sveltosHelmReleaseKey(m map[string]any) (string, bool) {
	name, _ := m["releaseName"].(string)
	if name == "" {
		return "", false
	}
	ns, _ := m["releaseNamespace"].(string)
	if ns != "" {
		return ns + "/" + name, true
	}
	return name, true
}

func sveltosHelmReleasesByKey(u *unstructured.Unstructured) map[string]sveltosObservedHelmRelease {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "helmReleaseSummaries")
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]sveltosObservedHelmRelease, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, ok := sveltosHelmReleaseKey(m)
		if !ok {
			continue
		}
		status, _ := m["status"].(string)
		conflict, _ := m["conflictMessage"].(string)
		failure, _ := m["failureMessage"].(string)
		version, _ := m["chartVersion"].(string)
		out[key] = sveltosObservedHelmRelease{
			status:          status,
			conflictMessage: conflict,
			failureMessage:  failure,
			chartVersion:    version,
		}
	}
	return out
}

func diffSveltosHelmReleaseSummaries(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldR := sveltosHelmReleasesByKey(oldU)
	newR := sveltosHelmReleasesByKey(newU)
	if len(oldR) == 0 && len(newR) == 0 {
		return
	}
	keys := make([]string, 0, len(oldR)+len(newR))
	seen := make(map[string]struct{}, len(oldR)+len(newR))
	for k := range oldR {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range newR {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	for _, key := range keys {
		o, oldOK := oldR[key]
		n, newOK := newR[key]
		path := "status.helmReleaseSummaries[" + key + "]"

		switch {
		case !oldOK:
			val := n.status
			if val == "" {
				val = "added"
			}
			d.add(path, nil, val)
			d.summary = append(d.summary, fmt.Sprintf("Helm release %s: %s", key, val))
			if n.conflictMessage != "" {
				d.add(path+".conflictMessage", nil, boundMessage(n.conflictMessage))
			}
			if n.failureMessage != "" {
				d.add(path+".failureMessage", nil, boundMessage(n.failureMessage))
			}
		case !newOK:
			val := o.status
			if val == "" {
				val = "present"
			}
			d.add(path, val, nil)
			d.summary = append(d.summary, fmt.Sprintf("Helm release %s removed", key))
		default:
			statusChanged := o.status != n.status
			conflictChanged := o.conflictMessage != n.conflictMessage
			failureChanged := o.failureMessage != n.failureMessage
			versionChanged := o.chartVersion != n.chartVersion

			if statusChanged {
				d.add(path+".status", optionalString(o.status, o.status != ""), optionalString(n.status, n.status != ""))
				d.summary = append(d.summary, fmt.Sprintf("Helm release %s: %s → %s", key, orNone(o.status), orNone(n.status)))
			}
			if conflictChanged {
				d.add(path+".conflictMessage", optionalMessage(o.conflictMessage, o.conflictMessage != ""), optionalMessage(n.conflictMessage, n.conflictMessage != ""))
				if !statusChanged {
					if n.conflictMessage == "" {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s conflict cleared", key))
					} else {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s conflict changed", key))
					}
				}
			}
			if failureChanged {
				d.add(path+".failureMessage", optionalMessage(o.failureMessage, o.failureMessage != ""), optionalMessage(n.failureMessage, n.failureMessage != ""))
				if !statusChanged && !conflictChanged {
					if n.failureMessage == "" {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s failure cleared", key))
					} else {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s failure changed", key))
					}
				}
			}
			if versionChanged {
				d.add(path+".chartVersion", optionalString(o.chartVersion, o.chartVersion != ""), optionalString(n.chartVersion, n.chartVersion != ""))
				if !statusChanged && !conflictChanged && !failureChanged {
					d.summary = append(d.summary, fmt.Sprintf("Helm release %s: version %s → %s", key, orNone(o.chartVersion), orNone(n.chartVersion)))
				}
			}
		}
	}
}

type sveltosReportKey struct {
	source, group, kind, namespace, name string
}

func (k sveltosReportKey) targetID() string {
	obj := k.name
	if k.namespace != "" {
		obj = k.namespace + "/" + k.name
	}
	if k.source == "releaseReports" {
		return obj
	}
	kindPart := k.kind
	if k.group != "" {
		if kindPart != "" {
			kindPart += "." + k.group
		} else {
			kindPart = k.group
		}
	}
	if kindPart == "" {
		return obj
	}
	return kindPart + " " + obj
}

func (k sveltosReportKey) displayLabel() string {
	if k.source == "releaseReports" {
		return "Helm release " + k.targetID()
	}
	return k.targetID()
}

type sveltosReportEntry struct {
	state        string
	chartVersion string
	message      string
}

func formatReportState(action, status string) string {
	switch {
	case action != "" && status != "" && action != status:
		return fmt.Sprintf("%s (%s)", action, status)
	case action != "":
		return action
	case status != "":
		return status
	default:
		return "reported"
	}
}

func sveltosReportEntryMap(u *unstructured.Unstructured) map[sveltosReportKey]sveltosReportEntry {
	out := make(map[sveltosReportKey]sveltosReportEntry)
	for _, listName := range sveltosReportResourceLists {
		items, _, _ := unstructured.NestedSlice(u.Object, "status", listName)
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			res, _ := m["resource"].(map[string]any)
			if res == nil {
				continue
			}
			name, _ := res["name"].(string)
			if name == "" {
				continue
			}
			group, _ := res["group"].(string)
			kind, _ := res["kind"].(string)
			ns, _ := res["namespace"].(string)
			action, _ := m["action"].(string)
			status, _ := m["status"].(string)
			msg, _ := m["message"].(string)
			key := sveltosReportKey{
				source:    listName,
				group:     group,
				kind:      kind,
				namespace: ns,
				name:      name,
			}
			out[key] = sveltosReportEntry{
				state:   formatReportState(action, status),
				message: msg,
			}
		}
	}

	releases, _, _ := unstructured.NestedSlice(u.Object, "status", "releaseReports")
	for _, item := range releases {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["releaseName"].(string)
		if name == "" {
			name, _ = m["chartName"].(string)
		}
		if name == "" {
			continue
		}
		ns, _ := m["releaseNamespace"].(string)
		action, _ := m["action"].(string)
		status, _ := m["status"].(string)
		version, _ := m["chartVersion"].(string)
		msg, _ := m["message"].(string)
		key := sveltosReportKey{
			source:    "releaseReports",
			kind:      "HelmRelease",
			namespace: ns,
			name:      name,
		}
		out[key] = sveltosReportEntry{
			state:        formatReportState(action, status),
			chartVersion: version,
			message:      msg,
		}
	}
	return out
}

func diffSveltosReportEntries(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldEntries := sveltosReportEntryMap(oldU)
	newEntries := sveltosReportEntryMap(newU)
	if len(oldEntries) == 0 && len(newEntries) == 0 {
		return
	}

	keys := make([]sveltosReportKey, 0, len(oldEntries)+len(newEntries))
	seen := make(map[sveltosReportKey]struct{}, len(oldEntries)+len(newEntries))
	for k := range oldEntries {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range newEntries {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.source != b.source {
			return a.source < b.source
		}
		if a.group != b.group {
			return a.group < b.group
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.namespace != b.namespace {
			return a.namespace < b.namespace
		}
		return a.name < b.name
	})

	var entrySummaries []string
	for _, k := range keys {
		o, oldOK := oldEntries[k]
		n, newOK := newEntries[k]
		path := "status." + k.source + "[" + k.targetID() + "]"
		label := k.displayLabel()

		switch {
		case !oldOK:
			d.add(path, nil, n.state)
			if n.chartVersion != "" {
				d.add(path+".chartVersion", nil, n.chartVersion)
			}
			entrySummaries = append(entrySummaries, fmt.Sprintf("%s: %s", label, n.state))
		case !newOK:
			d.add(path, o.state, nil)
			if o.chartVersion != "" {
				d.add(path+".chartVersion", o.chartVersion, nil)
			}
			entrySummaries = append(entrySummaries, label+" removed")
		default:
			stateChanged := o.state != n.state
			versionChanged := o.chartVersion != n.chartVersion
			msgChanged := o.message != n.message
			if stateChanged {
				d.add(path, o.state, n.state)
				entrySummaries = append(entrySummaries, fmt.Sprintf("%s: %s → %s", label, o.state, n.state))
			}
			if versionChanged {
				d.add(path+".chartVersion", optionalString(o.chartVersion, o.chartVersion != ""), optionalString(n.chartVersion, n.chartVersion != ""))
				if !stateChanged {
					entrySummaries = append(entrySummaries, fmt.Sprintf("%s: version %s → %s", label, orNone(o.chartVersion), orNone(n.chartVersion)))
				}
			}
			// Report messages can contain rendered resource diffs or values regardless
			// of prefix; compare them in memory and persist only an opaque marker.
			if msgChanged {
				oldVal, newVal := hiddenValues(o.message != "", n.message != "")
				d.add(path+".message", oldVal, newVal)
				if !stateChanged && !versionChanged {
					entrySummaries = append(entrySummaries, label+" details changed")
				}
			}
		}
	}
	if len(entrySummaries) > 0 {
		d.summary = append(d.summary, joinBoundedSummary(entrySummaries, maxSveltosSummaryItems))
	}
}

func isSveltosTimelineNoiseKey(key string) bool {
	switch key {
	case "lastAppliedTime", "nextReconcileTime", "lastCheckedTime":
		return true
	default:
		return false
	}
}

// SveltosDeliveryChangeNeedsSSE reports whether an update to a Sveltos delivery
// or managed cluster object changes what the GitOps board, profile detail, or
// cluster detail shows, independent of timeline storage.
func SveltosDeliveryChangeNeedsSSE(kind, group string, oldObj, newObj any, timelineDiffComputed bool) bool {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		return false
	}
	switch group {
	case sveltos.ConfigGroup:
		switch kind {
		case "ClusterProfile", "Profile":
			if !maps.Equal(oldU.GetLabels(), newU.GetLabels()) {
				return true
			}
			if !reflect.DeepEqual(oldU.GetOwnerReferences(), newU.GetOwnerReferences()) {
				return true
			}
			if !timelineDiffComputed && ComputeDiff(kind, oldU, newU) != nil {
				return true
			}
			return false
		case "ClusterSummary":
			if sveltosSummaryDisplayFieldsChanged(oldU, newU) {
				return true
			}
			if !timelineDiffComputed && ComputeDiff(kind, oldU, newU) != nil {
				return true
			}
			return false
		default:
			return false
		}
	case sveltos.ClusterGroup:
		if kind != "SveltosCluster" {
			return false
		}
		return sveltosClusterDisplayFieldsChanged(oldU, newU)
	case sveltos.CAPIGroup:
		if kind != "Cluster" {
			return false
		}
		return capiClusterDisplayFieldsChanged(oldU, newU)
	default:
		return false
	}
}

func sveltosClusterDisplayFieldsChanged(oldU, newU *unstructured.Unstructured) bool {
	if !maps.Equal(oldU.GetLabels(), newU.GetLabels()) {
		return true
	}
	oldConn := sveltos.ReadRegistrationConnection(oldU)
	newConn := sveltos.ReadRegistrationConnection(newU)
	if (oldConn.Ready == nil) != (newConn.Ready == nil) ||
		(oldConn.Ready != nil && *oldConn.Ready != *newConn.Ready) ||
		oldConn.Connected != newConn.Connected ||
		oldConn.Disconnected != newConn.Disconnected ||
		oldConn.ConnectionStatus != newConn.ConnectionStatus ||
		oldConn.Reason != newConn.Reason {
		return true
	}
	oldPaused, _, _ := unstructured.NestedBool(oldU.Object, "spec", "paused")
	newPaused, _, _ := unstructured.NestedBool(newU.Object, "spec", "paused")
	if oldPaused != newPaused {
		return true
	}
	oldPull, _, _ := unstructured.NestedBool(oldU.Object, "spec", "pullMode")
	newPull, _, _ := unstructured.NestedBool(newU.Object, "spec", "pullMode")
	if oldPull != newPull {
		return true
	}
	oldVer, _, _ := unstructured.NestedString(oldU.Object, "status", "version")
	newVer, _, _ := unstructured.NestedString(newU.Object, "status", "version")
	return oldVer != newVer
}

func capiClusterDisplayFieldsChanged(oldU, newU *unstructured.Unstructured) bool {
	if !maps.Equal(oldU.GetLabels(), newU.GetLabels()) {
		return true
	}
	return capiClusterPaused(oldU) != capiClusterPaused(newU)
}

func capiClusterPaused(u *unstructured.Unstructured) bool {
	if paused, ok, _ := unstructured.NestedBool(u.Object, "spec", "paused"); ok && paused {
		return true
	}
	_, hasAnn := u.GetAnnotations()[sveltos.CAPIPauseAnnotation]
	return hasAnn
}

func sveltosSummaryDisplayFieldsChanged(oldU, newU *unstructured.Unstructured) bool {
	if !reflect.DeepEqual(oldU.GetOwnerReferences(), newU.GetOwnerReferences()) {
		return true
	}
	oldSpec, _, _ := unstructured.NestedMap(oldU.Object, "spec")
	newSpec, _, _ := unstructured.NestedMap(newU.Object, "spec")
	if !reflect.DeepEqual(oldSpec, newSpec) {
		return true
	}
	return !maps.Equal(sveltosSummaryBoardFeatureSnapshot(oldU), sveltosSummaryBoardFeatureSnapshot(newU))
}

type sveltosBoardFeatureSnapshot struct {
	rawStatus           string
	lastAppliedTime     string
	consecutiveFailures int64
}

func sveltosSummaryBoardFeatureSnapshot(u *unstructured.Unstructured) map[string]sveltosBoardFeatureSnapshot {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]sveltosBoardFeatureSnapshot, len(items))
	for _, item := range items {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := fm["featureID"].(string)
		if id == "" {
			continue
		}
		rawStatus, _ := fm["status"].(string)
		lastApplied, _ := fm["lastAppliedTime"].(string)
		failures, _, _ := unstructured.NestedInt64(fm, "consecutiveFailures")
		out[id] = sveltosBoardFeatureSnapshot{
			rawStatus:           rawStatus,
			lastAppliedTime:     lastApplied,
			consecutiveFailures: failures,
		}
	}
	return out
}

func stripSveltosNoise(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, child := range typed {
			if !isSveltosTimelineNoiseKey(k) {
				out[k] = stripSveltosNoise(child)
			}
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = stripSveltosNoise(child)
		}
		return out
	default:
		return v
	}
}

func sveltosStatusWithoutNoise(u *unstructured.Unstructured) *unstructured.Unstructured {
	status, found, _ := unstructured.NestedMap(u.Object, "status")
	if !found {
		return &unstructured.Unstructured{Object: map[string]any{}}
	}
	return &unstructured.Unstructured{
		Object: map[string]any{
			"status": stripSveltosNoise(status),
		},
	}
}

// sveltosProfileStatusForOtherStatus strips rollout bookkeeping hashes, drops
// updatingClusters.clusters (diffed explicitly), and normalizes remaining
// cluster reference slices by full cluster identity so reordering does not
// trigger positional diffs.
func sveltosProfileStatusForOtherStatus(u *unstructured.Unstructured) *unstructured.Unstructured {
	cleaned := sveltosStatusWithoutNoise(u)
	status, _ := cleaned.Object["status"].(map[string]any)
	if status != nil {
		cleanSveltosRolloutBlock(status, "updatedClusters", false)
		cleanSveltosRolloutBlock(status, "updatingClusters", true)
	}
	return cleaned
}

func cleanSveltosRolloutBlock(status map[string]any, field string, stripClusters bool) {
	block, ok := status[field].(map[string]any)
	if !ok {
		return
	}
	delete(block, "hash")
	if stripClusters {
		delete(block, "clusters")
	} else {
		normalizeSveltosClusterList(block)
	}
	if len(block) == 0 {
		delete(status, field)
	}
}

func normalizeSveltosClusterList(block map[string]any) {
	clusters, ok := block["clusters"].([]any)
	if !ok {
		return
	}
	if len(clusters) == 0 {
		delete(block, "clusters")
		return
	}
	if len(clusters) < 2 {
		return
	}
	sort.SliceStable(clusters, func(i, j int) bool {
		return sveltosClusterRefLess(clusters[i], clusters[j])
	})
}

func sveltosClusterRefLess(a, b any) bool {
	am, _ := a.(map[string]any)
	bm, _ := b.(map[string]any)
	ka, oka := sveltosClusterRefKey(am)
	kb, okb := sveltosClusterRefKey(bm)
	if oka != okb {
		return oka
	}
	if !oka {
		return false
	}
	if ka.kind != kb.kind {
		return ka.kind < kb.kind
	}
	if ka.namespace != kb.namespace {
		return ka.namespace < kb.namespace
	}
	if ka.name != kb.name {
		return ka.name < kb.name
	}
	avA, _ := am["apiVersion"].(string)
	avB, _ := bm["apiVersion"].(string)
	if avA != avB {
		return avA < avB
	}
	uidA, _ := am["uid"].(string)
	uidB, _ := bm["uid"].(string)
	return uidA < uidB
}

func diffSveltosSummaryOtherStatus(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldClean := sveltosStatusWithoutNoise(oldU)
	newClean := sveltosStatusWithoutNoise(newU)
	oldS, _, _ := unstructured.NestedMap(oldClean.Object, "status")
	newS, _, _ := unstructured.NestedMap(newClean.Object, "status")

	var found []changedSpecPath
	for _, key := range unionKeys(oldS, newS) {
		if slices.Contains(sveltosSummaryHandledStatus, key) || isTimelineNoiseKey(key) {
			continue
		}
		collectChangedPaths("status."+key, stripTimelineNoise(oldS[key]), stripTimelineNoise(newS[key]), "", func(string) bool { return false }, &found)
	}

	collectSveltosMapRemainders("status.featureSummaries", sveltosFeatureRemainders(oldS), sveltosFeatureRemainders(newS), &found)
	collectSveltosMapRemainders("status.helmReleaseSummaries", sveltosHelmReleaseRemainders(oldS), sveltosHelmReleaseRemainders(newS), &found)

	if len(found) == 0 {
		return
	}
	covered := make([]changedSpecPath, 0, len(d.changes))
	for _, ch := range d.changes {
		covered = append(covered, changedSpecPath{path: ch.Path})
	}
	found = collapseUntracked(found, covered, nil)
	changes, _ := untrackedSpecRows("status", found)
	d.changes = append(d.changes, changes...)
	labels := make([]string, 0, len(found))
	for _, c := range found {
		labels = append(labels, strings.TrimPrefix(c.path, "status."))
	}
	if len(labels) > maxUntrackedSummary {
		labels = append(labels[:maxUntrackedSummary], fmt.Sprintf("+%d more", len(found)-maxUntrackedSummary))
	}
	d.summary = append(d.summary, "other status changes: "+strings.Join(labels, ", "))
}

// collectSveltosMapRemainders diffs unhandled fields on entries present on both
// sides, keyed by Sveltos identity (added/removed entries are already reported
// by the explicit feature/release differs).
func collectSveltosMapRemainders(basePath string, oldItems, newItems map[string]map[string]any, out *[]changedSpecPath) {
	if len(oldItems) == 0 || len(newItems) == 0 {
		return
	}
	keys := make([]string, 0, len(oldItems))
	for k := range oldItems {
		if _, ok := newItems[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		collectChangedPaths(basePath+"["+k+"]", oldItems[k], newItems[k], "", func(string) bool { return false }, out)
	}
}

func sveltosFeatureRemainders(status map[string]any) map[string]map[string]any {
	items, _ := status["featureSummaries"].([]any)
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(items))
	for _, item := range items {
		m, ok := stripTimelineNoise(item).(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["featureID"].(string)
		if id == "" {
			continue
		}
		for _, key := range sveltosFeatureHandledFields {
			delete(m, key)
		}
		if dh, ok := m["driftHistory"].(map[string]any); ok {
			delete(dh, "lastDetectedTime")
			if len(dh) == 0 {
				delete(m, "driftHistory")
			}
		}
		out[id] = m
	}
	return out
}

func sveltosHelmReleaseRemainders(status map[string]any) map[string]map[string]any {
	items, _ := status["helmReleaseSummaries"].([]any)
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(items))
	for _, item := range items {
		m, ok := stripTimelineNoise(item).(map[string]any)
		if !ok {
			continue
		}
		key, ok := sveltosHelmReleaseKey(m)
		if !ok {
			continue
		}
		for _, handled := range sveltosHelmReleaseHandledFields {
			delete(m, handled)
		}
		out[key] = m
	}
	return out
}

func optionalStringSlice(items []string) any {
	if len(items) == 0 {
		return nil
	}
	return items
}

func joinBoundedSummary(items []string, limit int) string {
	if len(items) <= limit {
		return strings.Join(items, ", ")
	}
	shown := make([]string, 0, limit+1)
	shown = append(shown, items[:limit]...)
	shown = append(shown, fmt.Sprintf("+%d more", len(items)-limit))
	return strings.Join(shown, ", ")
}
