package k8s

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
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
)

var (
	sveltosProfileHandledStatus = []string{"matchingClusters", "conditions", "reconciliationSuspended", "suspensionReason", "failedClusters"}
	sveltosSummaryHandledStatus = []string{"failureMessage", "dependencies", "reconciliationSuspended", "suspensionReason", "conditions", "featureSummaries", "helmReleaseSummaries", "nextReconcileTime"}
	sveltosReportHandledStatus  = []string{"resourceReports", "helmResourceReports", "kustomizeResourceReports", "releaseReports"}
	sveltosClusterHandledStatus = []string{
		"ready", "connectionStatus", "failureMessage", "version", "conditions",
		"agentLastReportTime", "lastReconciledTokenRequestAt", "connectionFailures", "nextPause", "nextUnpause", "activeWindowHash",
	}
	sveltosFeatureIgnoredFields = []string{
		"featureID", "status", "failureMessage", "failureReason", "consecutiveFailures", "driftHistory",
		"hash", "referenceHashes", "referencesRecorded",
	}
	sveltosHelmReleaseIgnoredFields = []string{
		"releaseName", "releaseNamespace", "status", "conflictMessage", "failureMessage", "chartVersion",
		"valuesHash", "patchesHash", "appliedContentHash", "stagedContentHash", "latestVersion", "latestPatchVersion",
	}
)

// prepareSveltosProfile drops last-applied-configuration and replaces inline
// values/patch blobs with digests so the spec backstop detects edits and emits
// hidden markers without retaining raw content.
func prepareSveltosProfile(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil || u.Object == nil || resourceid.GroupFromAPIVersion(u.GetAPIVersion()) != sveltos.ConfigGroup {
		return u
	}
	unstructured.RemoveNestedField(u.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
	spec, _ := u.Object["spec"].(map[string]any)
	if spec == nil {
		return u
	}
	for _, target := range [][2]string{{"helmCharts", "values"}, {"kustomizationRefs", "values"}, {"patches", "patch"}} {
		items, _ := spec[target[0]].([]any)
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				replaceWithDigest(m, target[1])
			}
		}
	}
	return u
}

func prepareSveltosCluster(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil || u.Object == nil || resourceid.GroupFromAPIVersion(u.GetAPIVersion()) != sveltos.ClusterGroup {
		return u
	}
	unstructured.RemoveNestedField(u.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
	if spec, _ := u.Object["spec"].(map[string]any); spec != nil {
		replaceWithDigest(spec, "data")
	}
	return u
}

func replaceWithDigest(m map[string]any, key string) {
	raw, exists := m[key]
	if !exists {
		return
	}
	if raw == nil || raw == "" {
		delete(m, key)
		return
	}
	if mp, ok := raw.(map[string]any); ok && len(mp) == 0 {
		delete(m, key)
		return
	}
	if sl, ok := raw.([]any); ok && len(sl) == 0 {
		delete(m, key)
		return
	}
	b, err := json.Marshal(raw)
	if err != nil {
		b = []byte(fmt.Sprintf("%T:%v", raw, raw))
	}
	sum := sha256.Sum256(b)
	m[key] = hex.EncodeToString(sum[:16])
}

func prepareSveltosClusterReport(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u != nil {
		k8score.RedactSveltosClusterReportWith(u.Object, aicontext.RedactSecrets)
	}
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
	oldFacts := sveltos.DescribeObjectRedacted(oldU, aicontext.RedactSecrets)
	newFacts := sveltos.DescribeObjectRedacted(newU, aicontext.RedactSecrets)
	diffSveltosFeatureSummaries(&d, oldFacts, newFacts)
	diffSveltosHelmReleaseSummaries(&d, oldFacts, newFacts)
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

// SveltosReportDiffIsMessageOnly reports whether every field in a ClusterReport
// diff represents a .message change (no entry add/remove, action, chartVersion,
// deletion, or other status change).
func SveltosReportDiffIsMessageOnly(diff *DiffInfo) bool {
	if diff == nil || len(diff.Fields) == 0 {
		return false
	}
	for _, f := range diff.Fields {
		if !strings.HasSuffix(f.Path, ".message") {
			return false
		}
	}
	return true
}

func diffSveltosCluster(oldObj, newObj any) ([]FieldChange, []string) {
	oldU, newU, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		warnUnstructuredAssertFailed("SveltosCluster", newObj)
		return nil, nil
	}
	var d statusDiff
	d.deletion(oldU, newU)
	d.metadataMap("labels", oldU.GetLabels(), newU.GetLabels(), "")

	oldPaused, _, _ := unstructured.NestedBool(oldU.Object, "spec", "paused")
	newPaused, _, _ := unstructured.NestedBool(newU.Object, "spec", "paused")
	if oldPaused != newPaused {
		d.add("spec.paused", oldPaused, newPaused)
		if newPaused {
			d.summary = append(d.summary, "paused")
		} else {
			d.summary = append(d.summary, "resumed")
		}
	}

	oldConn := sveltos.ReadRegistrationConnection(oldU)
	newConn := sveltos.ReadRegistrationConnection(newU)
	connChanged := oldConn.ConnectionStatus != newConn.ConnectionStatus
	if connChanged {
		d.add("status.connectionStatus", optionalString(oldConn.ConnectionStatus, oldConn.ConnectionStatus != ""), optionalString(newConn.ConnectionStatus, newConn.ConnectionStatus != ""))
		d.summary = append(d.summary, fmt.Sprintf("connection: %s → %s", orNone(oldConn.ConnectionStatus), orNone(newConn.ConnectionStatus)))
	}
	readyChanged := (oldConn.Ready == nil) != (newConn.Ready == nil) || (oldConn.Ready != nil && *oldConn.Ready != *newConn.Ready)
	if readyChanged {
		d.add("status.ready", optionalBoolPtr(oldConn.Ready), optionalBoolPtr(newConn.Ready))
		if !connChanged {
			d.summary = append(d.summary, fmt.Sprintf("ready: %s → %s", formatBoolPtr(oldConn.Ready), formatBoolPtr(newConn.Ready)))
		}
	}
	if oldConn.Reason != newConn.Reason {
		d.add("status.failureMessage", optionalMessage(oldConn.Reason, oldConn.Reason != ""), optionalMessage(newConn.Reason, newConn.Reason != ""))
		if !connChanged && !readyChanged {
			if newConn.Reason == "" {
				d.summary = append(d.summary, "failure cleared")
			} else {
				d.summary = append(d.summary, "failed")
			}
		}
	}
	oldVer, _, _ := unstructured.NestedString(oldU.Object, "status", "version")
	newVer, _, _ := unstructured.NestedString(newU.Object, "status", "version")
	if oldVer != newVer {
		d.add("status.version", optionalString(oldVer, oldVer != ""), optionalString(newVer, newVer != ""))
		d.summary = append(d.summary, fmt.Sprintf("version: %s → %s", orNone(oldVer), orNone(newVer)))
	}
	d.conditions(oldU, newU, genericConditionSummary)
	d.otherStatus(sveltosStatusWithoutNoise(oldU), sveltosStatusWithoutNoise(newU), sveltosClusterHandledStatus)
	return d.changes, d.summary
}

func diffSveltosPauseAnnotation(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldPaused, newPaused := sveltos.PauseAnnotationPresent(oldU), sveltos.PauseAnnotationPresent(newU)
	if oldPaused == newPaused {
		return
	}
	d.add(
		"metadata.annotations["+sveltos.PauseAnnotation+"]",
		optionalString(boundMessage(oldU.GetAnnotations()[sveltos.PauseAnnotation]), oldPaused),
		optionalString(boundMessage(newU.GetAnnotations()[sveltos.PauseAnnotation]), newPaused),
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

func sveltosTargetKeyFromMap(m map[string]any) (sveltos.TargetKey, bool) {
	name, _ := m["name"].(string)
	if name == "" {
		return sveltos.TargetKey{}, false
	}
	kind, _ := m["kind"].(string)
	ns, _ := m["namespace"].(string)
	return sveltos.TargetKey{Kind: kind, Namespace: ns, Name: name}, true
}

func sveltosTargetNSName(k sveltos.TargetKey) string {
	if k.Namespace == "" {
		return k.Name
	}
	return k.Namespace + "/" + k.Name
}

func sveltosClusterLabels(keys map[sveltos.TargetKey]struct{}) map[sveltos.TargetKey]string {
	counts := make(map[string]int, len(keys))
	for k := range keys {
		counts[sveltosTargetNSName(k)]++
	}
	labels := make(map[sveltos.TargetKey]string, len(keys))
	for k := range keys {
		base := sveltosTargetNSName(k)
		if counts[base] > 1 && k.Kind != "" {
			labels[k] = k.Kind + "/" + base
		} else {
			labels[k] = base
		}
	}
	return labels
}

func sveltosClusterRefSet(u *unstructured.Unstructured, fields ...string) map[sveltos.TargetKey]struct{} {
	items, _, _ := unstructured.NestedSlice(u.Object, fields...)
	if len(items) == 0 {
		return nil
	}
	out := make(map[sveltos.TargetKey]struct{}, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			if key, ok := sveltosTargetKeyFromMap(m); ok {
				out[key] = struct{}{}
			}
		}
	}
	return out
}

func diffSveltosMatchingClusters(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldLabels, newLabels, added, removed := diffSveltosClusterSets(
		sveltosClusterRefSet(oldU, "status", "matchingClusters"),
		sveltosClusterRefSet(newU, "status", "matchingClusters"),
	)
	if len(added) == 0 && len(removed) == 0 {
		return
	}
	d.add("status.matchingClusters", optionalStringSlice(oldLabels), optionalStringSlice(newLabels))
	d.summary = append(d.summary, "matching clusters: "+formatClusterDeltas(added, removed))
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
		d.summary = append(d.summary, "rollout updating: "+formatClusterDeltas(added, removed))
	}
}

func sveltosRolloutCompleted(oldUpdating map[sveltos.TargetKey]struct{}, newU *unstructured.Unstructured) bool {
	newUpdated := sveltosClusterRefSet(newU, "status", "updatedClusters", "clusters")
	if len(newUpdated) == 0 {
		return false
	}
	for k := range oldUpdating {
		if _, ok := newUpdated[k]; !ok {
			return false
		}
	}
	for k := range sveltosClusterRefSet(newU, "status", "matchingClusters") {
		if _, ok := newUpdated[k]; !ok {
			return false
		}
	}
	return true
}

func diffSveltosClusterSets(oldSet, newSet map[sveltos.TargetKey]struct{}) (oldLabels, newLabels, added, removed []string) {
	all := make(map[sveltos.TargetKey]struct{}, len(oldSet)+len(newSet))
	for k := range oldSet {
		all[k] = struct{}{}
	}
	for k := range newSet {
		all[k] = struct{}{}
	}
	labels := sveltosClusterLabels(all)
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
	for k := range oldSet {
		oldLabels = append(oldLabels, labels[k])
	}
	for k := range newSet {
		newLabels = append(newLabels, labels[k])
	}
	slices.Sort(added)
	slices.Sort(removed)
	slices.Sort(oldLabels)
	slices.Sort(newLabels)
	return oldLabels, newLabels, added, removed
}

func formatClusterDeltas(added, removed []string) string {
	deltas := make([]string, 0, len(added)+len(removed))
	for _, l := range added {
		deltas = append(deltas, "+"+l)
	}
	for _, l := range removed {
		deltas = append(deltas, "−"+l)
	}
	return joinBoundedSummary(deltas, maxSveltosSummaryItems)
}

func diffSveltosFailedClusters(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	parse := func(u *unstructured.Unstructured) map[sveltos.TargetKey]string {
		items, _, _ := unstructured.NestedSlice(u.Object, "status", "failedClusters")
		if len(items) == 0 {
			return nil
		}
		out := make(map[sveltos.TargetKey]string, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if refMap, _ := m["clusterRef"].(map[string]any); refMap != nil {
				if key, ok := sveltosTargetKeyFromMap(refMap); ok {
					out[key], _ = m["failureMessage"].(string)
				}
			}
		}
		return out
	}
	oldMap, newMap := parse(oldU), parse(newU)
	if len(oldMap) == 0 && len(newMap) == 0 {
		return
	}
	all := make(map[sveltos.TargetKey]struct{}, len(oldMap)+len(newMap))
	for k := range oldMap {
		all[k] = struct{}{}
	}
	for k := range newMap {
		all[k] = struct{}{}
	}
	labels := sveltosClusterLabels(all)
	sorted := make([]sveltos.TargetKey, 0, len(all))
	for k := range all {
		sorted = append(sorted, k)
	}
	slices.SortFunc(sorted, func(a, b sveltos.TargetKey) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	val := func(msg string, present bool) any {
		if !present {
			return nil
		}
		if msg == "" {
			return "failed"
		}
		return boundMessage(msg)
	}
	for _, k := range sorted {
		oldMsg, oldOK := oldMap[k]
		newMsg, newOK := newMap[k]
		if oldOK == newOK && oldMsg == newMsg {
			continue
		}
		label := labels[k]
		d.add("status.failedClusters["+label+"]", val(oldMsg, oldOK), val(newMsg, newOK))
		switch {
		case !oldOK:
			d.summary = append(d.summary, fmt.Sprintf("ClusterSummary update failed for cluster %s", label))
		case !newOK:
			d.summary = append(d.summary, fmt.Sprintf("ClusterSummary update failure cleared for cluster %s", label))
		default:
			d.summary = append(d.summary, fmt.Sprintf("ClusterSummary update failure changed for cluster %s", label))
		}
	}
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

type sveltosObservedFeature struct {
	detail         sveltos.FeatureDetail
	effectiveState string
	driftDetected  string
	driftResources []string
}

func sveltosFeaturesFromFacts(facts *sveltos.ResourceFacts) map[string]sveltosObservedFeature {
	if facts == nil || facts.Summary == nil || len(facts.Summary.Features) == 0 {
		return nil
	}
	out := make(map[string]sveltosObservedFeature, len(facts.Summary.Features))
	for _, f := range facts.Summary.Features {
		if f.FeatureID == "" || f.Status == "Not reported" {
			continue
		}
		state := f.Status
		if f.Retrying {
			state = "Failed"
		}
		var driftTime string
		var driftRes []string
		if f.Drift != nil {
			driftTime = f.Drift.LastDetected
			for _, list := range [][]sveltos.DriftResourceRef{f.Drift.Latest, f.Drift.Other} {
				for _, r := range list {
					label := r.Name
					if r.Namespace != "" {
						label = r.Namespace + "/" + r.Name
					}
					if r.Kind != "" {
						label = r.Kind + " " + label
					}
					driftRes = append(driftRes, label)
				}
			}
			slices.Sort(driftRes)
		}
		out[f.FeatureID] = sveltosObservedFeature{detail: f, effectiveState: state, driftDetected: driftTime, driftResources: driftRes}
	}
	return out
}

func diffSveltosFeatureSummaries(d *statusDiff, oldFacts, newFacts *sveltos.ResourceFacts) {
	oldF, newF := sveltosFeaturesFromFacts(oldFacts), sveltosFeaturesFromFacts(newFacts)
	for _, id := range unionMapKeys(oldF, newF) {
		o, oldOK := oldF[id]
		n, newOK := newF[id]
		path := "status.featureSummaries[" + id + "]"
		stateChanged := oldOK != newOK || o.effectiveState != n.effectiveState
		msgChanged := o.detail.FailureMessage != n.detail.FailureMessage
		reasonChanged := o.detail.FailureReason != n.detail.FailureReason
		driftTimeChanged := o.driftDetected != n.driftDetected
		driftResChanged := !slices.Equal(o.driftResources, n.driftResources)

		if stateChanged {
			d.add(path+".status", optionalString(o.effectiveState, oldOK), optionalString(n.effectiveState, newOK))
			switch {
			case !oldOK:
				d.summary = append(d.summary, fmt.Sprintf("%s: %s", id, n.effectiveState))
			case !newOK:
				d.summary = append(d.summary, id+" removed")
			default:
				d.summary = append(d.summary, fmt.Sprintf("%s: %s → %s", id, o.effectiveState, n.effectiveState))
			}
		}
		if msgChanged {
			d.add(path+".failureMessage", optionalMessage(o.detail.FailureMessage, oldOK && o.detail.FailureMessage != ""), optionalMessage(n.detail.FailureMessage, newOK && n.detail.FailureMessage != ""))
			if !stateChanged {
				switch {
				case n.detail.FailureMessage == "":
					d.summary = append(d.summary, id+" failure cleared")
				case n.detail.ConsecutiveFailures > 1:
					d.summary = append(d.summary, fmt.Sprintf("%s failure changed (failures: %d)", id, n.detail.ConsecutiveFailures))
				default:
					d.summary = append(d.summary, id+" failure changed")
				}
			}
		}
		if reasonChanged {
			d.add(path+".failureReason", optionalString(o.detail.FailureReason, oldOK && o.detail.FailureReason != ""), optionalString(n.detail.FailureReason, newOK && n.detail.FailureReason != ""))
			if !stateChanged && !msgChanged {
				d.summary = append(d.summary, id+" failure reason changed")
			}
		}
		if (stateChanged || msgChanged || reasonChanged) && newOK && n.detail.Failing && n.detail.ConsecutiveFailures > 0 && o.detail.ConsecutiveFailures != n.detail.ConsecutiveFailures {
			d.add(path+".consecutiveFailures", o.detail.ConsecutiveFailures, n.detail.ConsecutiveFailures)
		}
		if driftTimeChanged || driftResChanged {
			if driftTimeChanged {
				d.add(path+".driftHistory.lastDetectedTime", optionalString(o.driftDetected, o.driftDetected != ""), optionalString(n.driftDetected, n.driftDetected != ""))
			}
			if driftResChanged {
				d.add(path+".driftHistory.resources", optionalStringSlice(o.driftResources), optionalStringSlice(n.driftResources))
			}
			switch {
			case n.driftDetected == "" && len(n.driftResources) == 0:
				d.summary = append(d.summary, id+": drift history cleared")
			case len(n.driftResources) > 0:
				d.summary = append(d.summary, fmt.Sprintf("%s: drift detected (%s)", id, joinBoundedSummary(n.driftResources, maxSveltosRolloutSummaryClusters)))
			default:
				d.summary = append(d.summary, id+": drift detected")
			}
		}
	}
}

func sveltosHelmReleaseKey(m map[string]any) (string, bool) {
	name, _ := m["releaseName"].(string)
	if name == "" {
		return "", false
	}
	if ns, _ := m["releaseNamespace"].(string); ns != "" {
		return ns + "/" + name, true
	}
	return name, true
}

func diffSveltosHelmReleaseSummaries(d *statusDiff, oldFacts, newFacts *sveltos.ResourceFacts) {
	toMap := func(facts *sveltos.ResourceFacts) map[string]sveltos.HelmReleaseDetail {
		if facts == nil || facts.Summary == nil || len(facts.Summary.HelmReleases) == 0 {
			return nil
		}
		out := make(map[string]sveltos.HelmReleaseDetail, len(facts.Summary.HelmReleases))
		for _, r := range facts.Summary.HelmReleases {
			if r.ReleaseName == "" {
				continue
			}
			key := r.ReleaseName
			if r.ReleaseNamespace != "" {
				key = r.ReleaseNamespace + "/" + r.ReleaseName
			}
			out[key] = r
		}
		return out
	}
	oldR, newR := toMap(oldFacts), toMap(newFacts)
	for _, key := range unionMapKeys(oldR, newR) {
		o, oldOK := oldR[key]
		n, newOK := newR[key]
		path := "status.helmReleaseSummaries[" + key + "]"
		switch {
		case !oldOK:
			val := cmp.Or(n.Status, "added")
			d.add(path, nil, val)
			d.summary = append(d.summary, fmt.Sprintf("Helm release %s: %s", key, val))
			if n.ConflictMessage != "" {
				d.add(path+".conflictMessage", nil, boundMessage(n.ConflictMessage))
			}
			if n.FailureMessage != "" {
				d.add(path+".failureMessage", nil, boundMessage(n.FailureMessage))
			}
		case !newOK:
			d.add(path, cmp.Or(o.Status, "present"), nil)
			d.summary = append(d.summary, fmt.Sprintf("Helm release %s removed", key))
		default:
			statusChanged := o.Status != n.Status
			conflictChanged := o.ConflictMessage != n.ConflictMessage
			failureChanged := o.FailureMessage != n.FailureMessage
			versionChanged := o.ChartVersion != n.ChartVersion
			if statusChanged {
				d.add(path+".status", optionalString(o.Status, o.Status != ""), optionalString(n.Status, n.Status != ""))
				d.summary = append(d.summary, fmt.Sprintf("Helm release %s: %s → %s", key, orNone(o.Status), orNone(n.Status)))
			}
			if conflictChanged {
				d.add(path+".conflictMessage", optionalMessage(o.ConflictMessage, o.ConflictMessage != ""), optionalMessage(n.ConflictMessage, n.ConflictMessage != ""))
				if !statusChanged {
					if n.ConflictMessage == "" {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s conflict cleared", key))
					} else {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s conflict changed", key))
					}
				}
			}
			if failureChanged {
				d.add(path+".failureMessage", optionalMessage(o.FailureMessage, o.FailureMessage != ""), optionalMessage(n.FailureMessage, n.FailureMessage != ""))
				if !statusChanged && !conflictChanged {
					if n.FailureMessage == "" {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s failure cleared", key))
					} else {
						d.summary = append(d.summary, fmt.Sprintf("Helm release %s failure changed", key))
					}
				}
			}
			if versionChanged {
				d.add(path+".chartVersion", optionalString(o.ChartVersion, o.ChartVersion != ""), optionalString(n.ChartVersion, n.ChartVersion != ""))
				if !statusChanged && !conflictChanged && !failureChanged {
					d.summary = append(d.summary, fmt.Sprintf("Helm release %s: version %s → %s", key, orNone(o.ChartVersion), orNone(n.ChartVersion)))
				}
			}
		}
	}
}

type sveltosReportKey struct {
	list, group, kind, namespace, name string
}

func (k sveltosReportKey) targetID() string {
	obj := k.name
	if k.namespace != "" {
		obj = k.namespace + "/" + k.name
	}
	if k.list == "releaseReports" {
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

func diffSveltosReportEntries(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	read := func(u *unstructured.Unstructured) map[sveltosReportKey]sveltos.PlanEntry {
		plan := sveltos.ReadPlanWithOptions(nil, u, nil, nil, sveltos.ReadPlanOptions{
			Detail:          sveltos.PlanDetailFull,
			IncludeNoAction: true,
			Redact:          aicontext.RedactSecrets,
		})
		if len(plan.Entries) == 0 {
			return nil
		}
		out := make(map[sveltosReportKey]sveltos.PlanEntry, len(plan.Entries))
		for _, e := range plan.Entries {
			if e.Ref.Name == "" {
				continue
			}
			list := "resourceReports"
			if e.Source == "kustomize" {
				list = "kustomizeResourceReports"
			} else if e.Source == "helm" {
				if e.Category == sveltos.PlanEntryCategoryHelmRelease {
					list = "releaseReports"
				} else {
					list = "helmResourceReports"
				}
			}
			out[sveltosReportKey{list: list, group: e.Ref.Group, kind: e.Ref.Kind, namespace: e.Ref.Namespace, name: e.Ref.Name}] = e
		}
		return out
	}
	oldEntries, newEntries := read(oldU), read(newU)
	if len(oldEntries) == 0 && len(newEntries) == 0 {
		return
	}
	seen := make(map[sveltosReportKey]struct{}, len(oldEntries)+len(newEntries))
	keys := make([]sveltosReportKey, 0, len(oldEntries)+len(newEntries))
	for k := range oldEntries {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range newEntries {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b sveltosReportKey) int {
		return cmp.Or(cmp.Compare(a.list, b.list), cmp.Compare(a.group, b.group), cmp.Compare(a.kind, b.kind), cmp.Compare(a.namespace, b.namespace), cmp.Compare(a.name, b.name))
	})

	var entrySummaries []string
	for _, k := range keys {
		o, oldOK := oldEntries[k]
		n, newOK := newEntries[k]
		path := "status." + k.list + "[" + k.targetID() + "]"
		label := k.targetID()
		if k.list == "releaseReports" {
			label = "Helm release " + label
		}
		switch {
		case !oldOK:
			d.add(path, nil, n.Action)
			if n.Version != "" {
				d.add(path+".chartVersion", nil, n.Version)
			}
			entrySummaries = append(entrySummaries, fmt.Sprintf("%s: %s", label, n.Action))
		case !newOK:
			d.add(path, o.Action, nil)
			if o.Version != "" {
				d.add(path+".chartVersion", o.Version, nil)
			}
			entrySummaries = append(entrySummaries, label+" removed")
		default:
			actionChanged := o.Action != n.Action
			versionChanged := o.Version != n.Version
			detailChanged := o.Diff != n.Diff || o.Note != n.Note || o.WithheldReason != n.WithheldReason
			if actionChanged {
				d.add(path, o.Action, n.Action)
				entrySummaries = append(entrySummaries, fmt.Sprintf("%s: %s → %s", label, o.Action, n.Action))
			}
			if versionChanged {
				d.add(path+".chartVersion", optionalString(o.Version, o.Version != ""), optionalString(n.Version, n.Version != ""))
				if !actionChanged {
					entrySummaries = append(entrySummaries, fmt.Sprintf("%s: version %s → %s", label, orNone(o.Version), orNone(n.Version)))
				}
			}
			if detailChanged {
				oldVal, newVal := hiddenValues(o.Diff != "" || o.Note != "" || o.WithheldReason != "", n.Diff != "" || n.Note != "" || n.WithheldReason != "")
				d.add(path+".message", oldVal, newVal)
				if !actionChanged && !versionChanged {
					entrySummaries = append(entrySummaries, label+" details changed")
				}
			}
		}
	}
	if len(entrySummaries) > 0 {
		d.summary = append(d.summary, joinBoundedSummary(entrySummaries, maxSveltosSummaryItems))
	}
}

func stripSveltosNoise(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, child := range typed {
			if k != "lastAppliedTime" && k != "nextReconcileTime" && k != "lastCheckedTime" {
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
	return &unstructured.Unstructured{Object: map[string]any{"status": stripSveltosNoise(status)}}
}

func sveltosProfileStatusForOtherStatus(u *unstructured.Unstructured) *unstructured.Unstructured {
	cleaned := sveltosStatusWithoutNoise(u)
	status, _ := cleaned.Object["status"].(map[string]any)
	for _, spec := range []struct {
		field         string
		stripClusters bool
	}{{"updatedClusters", false}, {"updatingClusters", true}} {
		block, ok := status[spec.field].(map[string]any)
		if !ok {
			continue
		}
		delete(block, "hash")
		if spec.stripClusters {
			delete(block, "clusters")
		} else if clusters, ok := block["clusters"].([]any); ok {
			if len(clusters) == 0 {
				delete(block, "clusters")
			} else if len(clusters) > 1 {
				slices.SortStableFunc(clusters, compareSveltosClusterRef)
			}
		}
		if len(block) == 0 {
			delete(status, spec.field)
		}
	}
	return cleaned
}

func compareSveltosClusterRef(a, b any) int {
	am, _ := a.(map[string]any)
	bm, _ := b.(map[string]any)
	ka, oka := sveltosTargetKeyFromMap(am)
	kb, okb := sveltosTargetKeyFromMap(bm)
	if oka != okb {
		if oka {
			return -1
		}
		return 1
	}
	if !oka {
		return 0
	}
	avA, _ := am["apiVersion"].(string)
	avB, _ := bm["apiVersion"].(string)
	uidA, _ := am["uid"].(string)
	uidB, _ := bm["uid"].(string)
	return cmp.Or(cmp.Compare(ka.Kind, kb.Kind), cmp.Compare(ka.Namespace, kb.Namespace), cmp.Compare(ka.Name, kb.Name), cmp.Compare(avA, avB), cmp.Compare(uidA, uidB))
}

func diffSveltosSummaryOtherStatus(d *statusDiff, oldU, newU *unstructured.Unstructured) {
	oldS, _, _ := unstructured.NestedMap(sveltosStatusWithoutNoise(oldU).Object, "status")
	newS, _, _ := unstructured.NestedMap(sveltosStatusWithoutNoise(newU).Object, "status")
	var found []changedSpecPath
	for _, key := range unionKeys(oldS, newS) {
		if slices.Contains(sveltosSummaryHandledStatus, key) || isTimelineNoiseKey(key) {
			continue
		}
		collectChangedPaths("status."+key, stripTimelineNoise(oldS[key]), stripTimelineNoise(newS[key]), "", func(string) bool { return false }, &found)
	}
	featureKey := func(m map[string]any) (string, bool) { id, _ := m["featureID"].(string); return id, id != "" }
	collectSveltosMapRemainders("status.featureSummaries", sveltosSliceRemainders(oldS, "featureSummaries", featureKey, sveltosFeatureIgnoredFields), sveltosSliceRemainders(newS, "featureSummaries", featureKey, sveltosFeatureIgnoredFields), &found)
	collectSveltosMapRemainders("status.helmReleaseSummaries", sveltosSliceRemainders(oldS, "helmReleaseSummaries", sveltosHelmReleaseKey, sveltosHelmReleaseIgnoredFields), sveltosSliceRemainders(newS, "helmReleaseSummaries", sveltosHelmReleaseKey, sveltosHelmReleaseIgnoredFields), &found)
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

func sveltosSliceRemainders(status map[string]any, field string, keyFn func(map[string]any) (string, bool), ignored []string) map[string]map[string]any {
	items, _ := status[field].([]any)
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(items))
	for _, item := range items {
		m, ok := stripTimelineNoise(item).(map[string]any)
		if !ok {
			continue
		}
		key, ok := keyFn(m)
		if !ok {
			continue
		}
		for _, k := range ignored {
			delete(m, k)
		}
		out[key] = m
	}
	return out
}

func collectSveltosMapRemainders(basePath string, oldItems, newItems map[string]map[string]any, out *[]changedSpecPath) {
	if len(oldItems) == 0 || len(newItems) == 0 {
		return
	}
	var keys []string
	for k := range oldItems {
		if _, ok := newItems[k]; ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		collectChangedPaths(basePath+"["+k+"]", oldItems[k], newItems[k], "", func(string) bool { return false }, out)
	}
}

func unionMapKeys[V any](a, b map[string]V) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func optionalBoolPtr(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func formatBoolPtr(p *bool) string {
	if p == nil {
		return "(none)"
	}
	if *p {
		return "true"
	}
	return "false"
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
	return strings.Join(append(slices.Clone(items[:limit]), fmt.Sprintf("+%d more", len(items)-limit)), ", ")
}
