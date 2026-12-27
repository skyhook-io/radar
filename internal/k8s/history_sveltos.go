package k8s

import (
	"encoding/json"
	"fmt"
	"maps"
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
	var d specChangeSet
	switch b.GetKind() {
	case "ClusterSummary":
		d.add("status", "Delivery", old.State, next.State)
		for _, id := range changedMapKeys(old.Features, next.Features) {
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
		d.add("status.reconciliationSuspended", "Reconciliation", old.State, next.State)
		before, after := matchingClusters(a), matchingClusters(b)
		removed, added := diffStringSlices(before, after), diffStringSlices(after, before)
		if len(removed)+len(added) > 0 {
			from, to := fmt.Sprint(len(before)), fmt.Sprint(len(after))
			if len(removed) > 0 {
				from += " (removed " + clusterPreview(removed) + ")"
			}
			if len(added) > 0 {
				to += " (added " + clusterPreview(added) + ")"
			}
			d.add("status.matchingClusters", "Matching clusters", from, to)
		}
	}
	return d.changes, d.summary
}

func clusterPreview(names []string) string {
	if len(names) > maxUntrackedSummary {
		return fmt.Sprintf("%s +%d more", strings.Join(names[:maxUntrackedSummary], ", "), len(names)-maxUntrackedSummary)
	}
	return strings.Join(names, ", ")
}

func matchingClusters(u *unstructured.Unstructured) []string {
	refs, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "matchingClusters")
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

func diffSveltosReport(oldObj, newObj any) ([]FieldChange, []string) {
	a, b, ok := unstructuredPair(oldObj, newObj)
	if !ok || slices.Equal(reportPlan(a), reportPlan(b)) {
		return nil, nil
	}
	return []FieldChange{{Path: "status", OldValue: "Previous plan", NewValue: "Updated plan"}}, []string{"Dry run plan changed"}
}

func reportPlan(u *unstructured.Unstructured) []string {
	var plan []string
	for _, field := range []string{"releaseReports", "resourceReports", "kustomizeResourceReports", "helmResourceReports"} {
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
