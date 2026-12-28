package sveltos

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/sets"
)

type ReportReader func(namespace string) ([]*unstructured.Unstructured, string)

type Preview struct {
	PreviousMode  bool   `json:"previousMode,omitempty"`
	PullUpgrade   bool   `json:"pullUpgrade,omitempty"`
	LeavePolicies bool   `json:"leavePolicies,omitempty"`
	Oldest        string `json:"oldest,omitempty"`
	Newest        string `json:"newest,omitempty"`
	State         string `json:"state,omitempty"`
	Plan          string `json:"plan,omitempty"`
	Report        string `json:"report,omitempty"`
}

type Plan struct {
	Releases map[string]int `json:"releases,omitempty"`
	Counts   map[string]int `json:"counts"`
	Objects  []PlanObject   `json:"objects,omitempty"`
}

type PlanObject struct {
	Source       string `json:"source"`
	Action       string `json:"action"`
	Group        string `json:"group,omitempty"`
	Kind         string `json:"kind"`
	Namespace    string `json:"namespace,omitempty"`
	Name         string `json:"name"`
	ChartVersion string `json:"chartVersion,omitempty"`
}

var reportFields = map[string]string{
	"releaseReports":           "helmCharts",
	"resourceReports":          "policyRefs",
	"kustomizeResourceReports": "kustomizationRefs",
	"helmResourceReports":      "",
}

func reportPlan(report *unstructured.Unstructured, preview *Preview) (Plan, string, int) {
	plan := Plan{Counts: map[string]int{}}
	status, _ := report.Object["status"].(map[string]any)
	for key := range reportFields {
		entries, _ := status[key].([]any)
		for _, entry := range entries {
			item, _ := entry.(map[string]any)
			obj := PlanObject{Source: key, Action: cmp.Or(stringField(item, "action"), "Unknown")}
			if key == "releaseReports" {
				if plan.Releases == nil {
					plan.Releases = map[string]int{}
				}
				plan.Releases[obj.Action]++
				obj.Kind = "Helm release"
				obj.Name = stringField(item, "chartName")
				obj.Namespace = stringField(item, "releaseNamespace")
				obj.ChartVersion = stringField(item, "chartVersion")
			} else {
				ref, _ := item["resource"].(map[string]any)
				if at := stringField(ref, "lastAppliedTime"); at != "" && obj.Action != "Delete" {
					if stamp, err := time.Parse(time.RFC3339, at); err == nil {
						at = stamp.UTC().Format(time.RFC3339)
						preview.Oldest = min(cmp.Or(preview.Oldest, at), at)
						preview.Newest = max(preview.Newest, at)
					}
				}
				obj.Kind = stringField(ref, "kind")
				obj.Group = stringField(ref, "group")
				obj.Name = stringField(ref, "name")
				obj.Namespace = stringField(ref, "namespace")
			}
			plan.Counts[obj.Action]++
			plan.Objects = append(plan.Objects, obj)
		}
	}
	if len(plan.Objects) == 0 {
		return plan, "", 0
	}
	slices.SortFunc(plan.Objects, func(a, b PlanObject) int {
		return cmp.Or(
			strings.Compare(a.Source, b.Source), strings.Compare(a.Action, b.Action),
			strings.Compare(a.Group, b.Group), strings.Compare(a.Kind, b.Kind),
			strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name),
			strings.Compare(a.ChartVersion, b.ChartVersion),
		)
	})
	encoded, _ := json.Marshal(plan.Objects)
	digest := sha256.Sum256(encoded)
	return plan, hex.EncodeToString(digest[:16]), len(encoded)
}

func planState(row Result, spec map[string]any, saved map[string]any, report *unstructured.Unstructured, plan Plan, pull, held bool) string {
	if row.ClusterSummary == nil {
		if row.State == "Dry run failed" {
			return "Failed"
		}
		if row.waitingForSlot {
			return "Waiting"
		}
		if row.State == "Unavailable" || row.State == "No access" || row.State == "Failed" {
			return "Summary unavailable"
		}
		return "No summary"
	}
	if saved == nil {
		return "Summary unavailable"
	}
	if saved["syncMode"] != "DryRun" {
		return "Previous mode"
	}
	if len(plan.Objects) > 0 {
		if gap := planGap(row, spec, saved, report, plan, pull); gap != "" {
			return gap
		}
	}
	if row.waitingForSlot {
		return "Waiting"
	}
	switch row.State {
	case "Paused", "Blocked", "Cleaning up", "Not reported", "In progress", "Pending":
		return row.State
	}
	if row.State == "Dry run failed" || row.State == "Failed" {
		return "Failed"
	}
	if row.State == "Would conflict" || row.State == "In conflict" {
		return "Conflict"
	}
	if report == nil {
		return "Missing"
	}
	if len(plan.Objects) == 0 {
		return "Empty"
	}
	if held {
		return "On hold"
	}
	if plan.Counts["Error"] > 0 {
		return "Failed"
	}
	if plan.Counts["Conflict"] > 0 {
		return "Conflict"
	}
	return ""
}

func planGap(row Result, spec, saved map[string]any, report *unstructured.Unstructured, plan Plan, pull bool) string {
	if row.OutsideMatch {
		for field := range deliveryFields {
			if nonemptySpec(saved[field]) != nil {
				return "Previous match"
			}
		}
		if plan.Counts["Delete"] == 0 || plan.Counts["Delete"]+plan.Counts["No Action"] != len(plan.Objects) {
			return "Removal unconfirmed"
		}
	} else if !reflect.DeepEqual(nonemptySpec(saved), spec) {
		return "Different settings"
	}
	status, _ := report.Object["status"].(map[string]any)
	for key, field := range reportFields {
		if field == "" {
			continue
		}
		refs, _ := saved[field].([]any)
		if !slices.ContainsFunc(refs, func(raw any) bool {
			ref, _ := raw.(map[string]any)
			return ref["deploymentType"] != "Local"
		}) {
			continue
		}
		if entries, _ := status[key].([]any); len(entries) == 0 {
			return "Partial"
		}
	}
	if pull && nonemptySpec(saved["helmCharts"]) != nil && !onlyUninstalls(saved, plan) {
		if entries, _ := status["helmResourceReports"].([]any); len(entries) == 0 {
			return "Agent entries missing"
		}
	}
	return ""
}

func onlyUninstalls(saved map[string]any, plan Plan) bool {
	charts, _ := saved["helmCharts"].([]any)
	if len(charts) == 0 || plan.Releases["Delete"] != len(charts) || len(plan.Releases) != 1 {
		return false
	}
	releases := sets.New[ManagedRelease]()
	for _, raw := range charts {
		chart, _ := raw.(map[string]any)
		if chart["helmChartAction"] != "Uninstall" {
			return false
		}
		releases.Insert(ManagedRelease{Namespace: stringField(chart, "releaseNamespace"), Name: stringField(chart, "releaseName")})
	}
	for _, obj := range plan.Objects {
		if obj.Source == "releaseReports" {
			releases.Delete(ManagedRelease{Namespace: obj.Namespace, Name: obj.Name})
		}
	}
	return len(releases) == 0
}

func (r *Results) AddPlans(page *unstructured.Unstructured, summaries []*unstructured.Unstructured, read ReportReader, clusters map[resourceid.Ref]*unstructured.Unstructured) {
	r.Plans = map[string]Plan{}
	byName := map[string]*unstructured.Unstructured{}
	for _, u := range summaries {
		if sameProfile(page, u) {
			byName[u.GetNamespace()+"/"+u.GetName()] = u
		}
	}
	spec, _ := page.Object["spec"].(map[string]any)
	current := comparisonSpec(spec, page.GetNamespace())
	type namespaceReports struct {
		items map[string]*unstructured.Unstructured
		issue string
	}
	namespaces := map[string]namespaceReports{}
	held := profileHold(page) != ""
	sizes := map[string]int{}
	frequency := map[string]int{}
	for i := range r.Rows {
		row := &r.Rows[i]
		target := row.Target
		ns := target.Namespace
		batch, ok := namespaces[ns]
		if !ok {
			items, issue := read(ns)
			batch = namespaceReports{map[string]*unstructured.Unstructured{}, issue}
			for _, item := range items {
				if item.GetNamespace() == ns && sameProfile(page, item) && item.GetDeletionTimestamp() == nil {
					batch.items[item.GetName()] = item
				}
			}
			namespaces[ns] = batch
		}
		preview := &Preview{State: batch.issue}
		row.Preview = preview
		var saved map[string]any
		if row.ClusterSummary != nil {
			if summary := byName[ns+"/"+row.ClusterSummary.Name]; summary != nil {
				raw, _, _ := unstructured.NestedFieldNoCopy(summary.Object, "spec", "clusterProfileSpec")
				saved, _ = raw.(map[string]any)
			}
		}

		preview.LeavePolicies = row.OutsideMatch && spec["stopMatchingBehavior"] == "LeavePolicies"
		if batch.issue != "" {
			preview.PreviousMode = saved != nil && saved["syncMode"] != "DryRun"
			continue
		}
		prefix := ""
		if page.GetKind() == "Profile" {
			prefix = "p--"
		}
		kind := "sveltos"
		if target.Kind == "Cluster" {
			kind = "capi"
		}
		name := prefix + page.GetName() + "--" + kind + "--" + target.Name
		report := batch.items[name]
		if report != nil {
			ref, _ := report.Object["spec"].(map[string]any)
			if ref["clusterNamespace"] != ns || ref["clusterName"] != target.Name || strings.ToLower(report.GetLabels()["projectsveltos.io/cluster-type"]) != kind {
				report = nil
			}
		}
		var plan Plan
		var bytes int
		if report != nil {
			plan, preview.Plan, bytes = reportPlan(report, preview)
			preview.Report = name
		}
		pull := false
		if c := clusters[target]; c != nil {
			pull, _, _ = unstructured.NestedBool(c.Object, "spec", "pullMode")
		}
		preview.PullUpgrade = plan.Releases["Upgrade"] > 0 && (pull || target.Kind == "SveltosCluster" && clusters[target] == nil)
		onHold := held || pausedTarget(clusters[target])
		preview.State = planState(*row, current, saved, report, plan, pull, onHold)
		if preview.Plan != "" {
			frequency[preview.Plan]++
			if _, ok := r.Plans[preview.Plan]; !ok {
				sizes[preview.Plan] = bytes
				r.Plans[preview.Plan] = plan
			}
		}
	}
	rank := func(row Result) int {
		p := row.Preview
		counts := r.Plans[p.Plan].Counts
		switch {
		case counts["Delete"] > 0:
			return 0
		case counts["Error"]+counts["Conflict"] > 0, p.PreviousMode, p.State == "Previous mode",
			row.State == "Would conflict", row.State == "In conflict", row.State == "Dry run failed", row.State == "Failed":
			return 1
		case p.State != "":
			return 2
		case len(counts) == 1 && counts["No Action"] > 0:
			return 4
		default:
			return 3
		}
	}
	slices.SortStableFunc(r.Rows, func(a, b Result) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(frequency[b.Preview.Plan], frequency[a.Preview.Plan]))
	})
	remaining := 256 << 10
	for _, row := range r.Rows {
		key := row.Preview.Plan
		size, ok := sizes[key]
		if !ok {
			continue
		}
		delete(sizes, key)
		if size > remaining {
			plan := r.Plans[key]
			plan.Objects = nil
			r.Plans[key] = plan
		} else {
			remaining -= size
		}
	}
}
