package k8s

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/sveltos"
)

func diffSveltos(oldObj, newObj any) ([]FieldChange, []string) {
	a, b, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		return nil, nil
	}
	old, next := sveltos.DescribeObject(a), sveltos.DescribeObject(b)
	if old == nil || next == nil {
		return nil, nil
	}
	var lifecycle statusDiff
	lifecycle.deletion(a, b)
	d := specChangeSet{changes: lifecycle.changes, summary: lifecycle.summary}
	if b.GetKind() != "SveltosCluster" {
		// The controller compares annotation values, treating absence as empty.
		before := a.GetAnnotations()[sveltos.RedeployAnnotation]
		after := b.GetAnnotations()[sveltos.RedeployAnnotation]
		if before != after {
			d.addRow("metadata.annotations."+sveltos.RedeployAnnotation, "", nil, "Requested", false)
			d.summary = append(d.summary, "Redeploy requested")
		}
	}
	switch b.GetKind() {
	case "ClusterSummary":
		d.add("status.delivery", "Delivery", old.State, next.State)
		diffChartVersions(&d, a, b, "spec", "clusterProfileSpec")
		d.add("status.dependencies", "Waiting for", deliveryWait(a, old), deliveryWait(b, next))
		diffSveltosList(&d, "status.pendingFeatures", "Pending changes", pendingItems(a), pendingItems(b))
		for _, id := range changedMapKeys(old.Features, next.Features) {
			if old.Features[id] == "" && next.IsRemoving(id) {
				continue
			}
			d.add("status.featureSummaries."+id, id, old.DeliveryStep(id), next.DeliveryStep(id))
		}
		before, after := sveltos.LatestDrifts(a), sveltos.LatestDrifts(b)
		for _, id := range slices.Sorted(maps.Keys(after)) {
			report := after[id]
			if report.Detected == before[id].Detected {
				continue
			}
			label := report.Preview(maxUntrackedSummary)
			if len(report.Objects) == 0 {
				label = id + " (" + label + ")"
			}
			d.summary = append(d.summary, "Changed on the cluster: "+label)
			var previous any
			if last, ok := before[id]; ok {
				previous = last.Detected
			}
			d.addRow("status.featureSummaries."+id+".driftHistory.lastDetectedTime", "", previous, report.Detected, false)
		}
	case "SveltosCluster":
		diffSveltosLabels(&d, a, b, nil)
		d.add("status.connectionStatus", "Connection", old.State, next.State)
		before, _, _ := unstructured.NestedString(a.Object, "status", "version")
		after, _, _ := unstructured.NestedString(b.Object, "status", "version")
		if before == "" {
			before = "Not reported"
		}
		if after == "" {
			after = "Not reported"
		}
		d.add("status.version", "Kubernetes", before, after)
	case "Profile", "ClusterProfile":
		diffSveltosLabels(&d, a, b, []string{sveltos.ServiceAccountNamespaceLabel, sveltos.ServiceAccountNameLabel})
		diffChartVersions(&d, a, b, "spec")
		beforeTier, _, _ := unstructured.NestedFieldNoCopy(a.Object, "spec", "tier")
		afterTier, _, _ := unstructured.NestedFieldNoCopy(b.Object, "spec", "tier")
		d.add("spec.tier", "Tier", beforeTier, afterTier)
		_, was := a.GetAnnotations()[sveltos.PauseAnnotation]
		_, is := b.GetAnnotations()[sveltos.PauseAnnotation]
		if was != is {
			d.add("metadata.annotations."+sveltos.PauseAnnotation, "Reconciliation", old.State, next.State)
		} else if old.State != "Not reported" && next.State != "Not reported" {
			d.add("status.reconciliationSuspended", "Reconciliation", old.State, next.State)
		}
		// The controller clears both lists when it dispatches the last batch.
		// Only a move into updatedClusters confirms that a target finished.
		for _, step := range []struct{ field, label string }{
			{"updatingClusters", "Updating"},
			{"updatedClusters", "Updated"},
		} {
			before, after := clusterNames(a, step.field, "clusters"), clusterNames(b, step.field, "clusters")
			added := diffStringSlices(after, before)
			if len(added) > 0 {
				d.add("status."+step.field+".clusters", step.label, fmt.Sprint(len(before)), fmt.Sprintf("%d (added %s)", len(after), sveltosPreview(added)))
			}
		}
		diffSveltosList(&d, "status.failedClusters", "Targets with setup errors", failedClusterNames(a), failedClusterNames(b))
		diffSveltosList(&d, "status.matchingClusters", "Matching clusters", clusterNames(a, "matchingClusters"), clusterNames(b, "matchingClusters"))
	}
	return d.changes, d.summary
}

func diffSveltosLabels(d *specChangeSet, a, b *unstructured.Unstructured, only []string) {
	before, after := a.GetLabels(), b.GetLabels()
	for _, key := range changedMapKeys(before, after) {
		if only != nil && !slices.Contains(only, key) {
			continue
		}
		_, was := before[key]
		_, is := after[key]
		from, to := templateLabelValue(key, before[key], was), templateLabelValue(key, after[key], is)
		d.addRow(specPathKey("metadata.labels", key), "Label "+key, from, to, was && is)
		if was != is {
			d.summary = append(d.summary, fmt.Sprintf("Label %s=%v %s", key, cmp.Or(to, from), mapKeyVerb(was, is)))
		}
	}
}

func diffSveltosList(d *specChangeSet, path, label string, before, after []string) {
	removed, added := diffStringSlices(before, after), diffStringSlices(after, before)
	if len(removed)+len(added) > 0 {
		from, to := fmt.Sprint(len(before)), fmt.Sprint(len(after))
		if len(removed) > 0 {
			from += " (removed " + sveltosPreview(removed) + ")"
		}
		if len(added) > 0 {
			to += " (added " + sveltosPreview(added) + ")"
		}
		d.add(path, label, from, to)
	}
}

func sveltosPreview(names []string) string {
	if len(names) > maxUntrackedSummary {
		return fmt.Sprintf("%s +%d more", strings.Join(names[:maxUntrackedSummary], ", "), len(names)-maxUntrackedSummary)
	}
	return strings.Join(names, ", ")
}

// sveltosRequestChanged reports an update whose status can still describe the previous request.
func sveltosRequestChanged(oldObj, newObj any) bool {
	a, b, ok := unstructuredPair(oldObj, newObj)
	if !ok {
		return false
	}
	before, _, _ := unstructured.NestedFieldNoCopy(a.Object, "spec", "clusterProfileSpec")
	after, _, _ := unstructured.NestedFieldNoCopy(b.Object, "spec", "clusterProfileSpec")
	return !reflect.DeepEqual(before, after) || a.GetAnnotations()[sveltos.RedeployAnnotation] != b.GetAnnotations()[sveltos.RedeployAnnotation]
}

func failedClusterNames(u *unstructured.Unstructured) []string {
	failures := sveltos.FailedTargets(u)
	names := make([]string, 0, len(failures))
	for _, failure := range failures {
		names = append(names, failure.Name())
	}
	return names
}

func clusterNames(u *unstructured.Unstructured, path ...string) []string {
	refs, _, _ := unstructured.NestedFieldNoCopy(u.Object, append([]string{"status"}, path...)...)
	entries, _ := refs.([]any)
	names := make([]string, 0, len(entries))
	for _, item := range entries {
		ref, _ := item.(map[string]any)
		kind, _ := ref["kind"].(string)
		ns, _ := ref["namespace"].(string)
		name, _ := ref["name"].(string)
		names = append(names, strings.TrimSpace(kind+" "+strings.TrimPrefix(ns+"/"+name, "/")))
	}
	return names
}

// Sveltos clears the version in ClusterSummary status before every deployment,
// so only the requested version shows a chart moving from one to the next.
func diffChartVersions(d *specChangeSet, a, b *unstructured.Unstructured, spec ...string) {
	path := append(spec, "helmCharts")
	type chart struct {
		index   int
		version string
	}
	releases := func(u *unstructured.Unstructured) map[string]chart {
		raw, _, _ := unstructured.NestedFieldNoCopy(u.Object, path...)
		items, _ := raw.([]any)
		result := make(map[string]chart, len(items))
		for i, item := range items {
			entry, _ := item.(map[string]any)
			name, _ := entry["releaseName"].(string)
			if name == "" {
				continue
			}
			ns, _ := entry["releaseNamespace"].(string)
			version, _ := entry["chartVersion"].(string)
			key := strings.TrimPrefix(ns+"/"+name, "/")
			index := i
			// Multiple entries for one release have no unambiguous predecessor.
			if _, duplicate := result[key]; duplicate {
				index = -1
			}
			result[key] = chart{index, version}
		}
		return result
	}
	old, next := releases(a), releases(b)
	for _, release := range slices.Sorted(maps.Keys(next)) {
		before, found := old[release]
		after := next[release]
		if found && before.index >= 0 && after.index >= 0 {
			d.add(fmt.Sprintf("%s[%d].chartVersion", strings.Join(path, "."), after.index), "Requested Helm version for "+release, before.version, after.version)
		}
	}
}

func pendingItems(u *unstructured.Unstructured) []string {
	raw, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "pendingFeatures")
	features, _ := raw.([]any)
	var labels []string
	for _, item := range features {
		feature, _ := item.(map[string]any)
		id, _ := feature["featureID"].(string)
		items, _ := feature["items"].([]any)
		if len(items) == 0 || feature["itemsTruncated"] == true {
			reason, _ := feature["reason"].(string)
			label := map[string]string{
				"ConfigurationChanged": "settings changed",
				"NotDeployed":          "not deployed",
				"PendingRemoval":       "removal pending",
				"EvaluationFailed":     "couldn’t check changes",
			}[reason]
			if feature["itemsTruncated"] == true {
				label = "more changes"
			}
			labels = append(labels, strings.TrimSpace(id+" "+label))
		}
		for _, raw := range items {
			entry, _ := raw.(map[string]any)
			kind, _ := entry["kind"].(string)
			namespace, _ := entry["namespace"].(string)
			name, _ := entry["name"].(string)
			change, _ := entry["change"].(string)
			labels = append(labels, strings.TrimSpace(kind+" "+strings.TrimPrefix(namespace+"/"+name, "/")+" "+strings.ToLower(change)))
		}
	}
	return labels
}

func deliveryWait(u *unstructured.Unstructured, facts *sveltos.ResourceFacts) string {
	msg := strings.Fields(sveltos.SafeControllerMessage(facts.Dependencies))
	if len(msg) < 2 {
		return "None reported"
	}
	if u.GetDeletionTimestamp() != nil {
		if strings.HasPrefix(facts.Dependencies, msg[0]+" still depends on this profile") {
			return msg[0] + " to be removed"
		}
		if strings.HasPrefix(facts.Dependencies, strings.Join(msg[:2], " ")+" is replacing this profile") {
			return strings.Join(msg[:2], " ") + " to take over"
		}
		return "None reported"
	}
	if strings.HasPrefix(facts.Dependencies, strings.Join(msg[:2], " ")+" is a dependency") {
		return strings.Join(msg[:2], " ")
	}
	return "Another profile"
}

func diffSveltosReport(oldObj, newObj any) ([]FieldChange, []string) {
	a, b, ok := unstructuredPair(oldObj, newObj)
	if !ok || slices.Equal(reportPlan(a), reportPlan(b)) {
		return nil, nil
	}
	return []FieldChange{{Path: "status", OldValue: "Previous plan", NewValue: "Updated plan"}}, []string{"Dry run plan changed"}
}

var reportFields = []string{"releaseReports", "resourceReports", "kustomizeResourceReports", "helmResourceReports"}

func reportPlan(u *unstructured.Unstructured) []string {
	var plan []string
	for _, field := range reportFields {
		items, _, _ := unstructured.NestedSlice(u.Object, "status", field)
		for _, item := range items {
			if row, ok := item.(map[string]any); ok {
				unstructured.RemoveNestedField(row, "resource", "lastAppliedTime")
			}
			body, _ := json.Marshal(item)
			plan = append(plan, field+string(body))
		}
	}
	slices.Sort(plan)
	return plan
}
