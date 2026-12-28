package sveltos

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestDryRunPreview(t *testing.T) {
	page, summary, cluster := resultFixture(t)
	target := summaryCluster(summary)
	saved := map[string]any{"syncMode": "DryRun", "policyRefs": []any{map[string]any{"name": "source"}}}
	page.Object["spec"] = saved
	report := summary.DeepCopy()
	report.SetKind("ClusterReport")
	report.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
	report.SetName(page.GetName() + "--sveltos--" + target.Name)
	item := map[string]any{"action": "Delete", "resource": map[string]any{"kind": "Secret", "name": "credentials", "group": ""}, "message": "private"}
	status := map[string]any{"resourceReports": []any{item}}
	report.Object["status"] = status
	read := func(ns string) ([]*unstructured.Unstructured, string) {
		return []*unstructured.Unstructured{report}, ""
	}
	row := Result{Target: target, ClusterSummary: &resourceid.Ref{Name: summary.GetName()}, State: "Dry run"}
	run := func(want string, link bool) {
		t.Helper()
		rows := Results{Rows: []Result{row}}
		rows.AddPlans(page, []*unstructured.Unstructured{summary}, read, map[resourceid.Ref]*unstructured.Unstructured{target: cluster})
		got := rows.Rows[0]
		if row.OutsideMatch && (!got.Preview.LeavePolicies || got.Preview.Oldest != "") {
			t.Fatalf("cleanup: %+v", got.Preview)
		}
		if row.OutsideMatch && link && len(status["resourceReports"].([]any)) == 2 && rows.Plans[got.Preview.Plan].Counts["Delete"] != 1 {
			t.Fatal("mixed removal lost its delete")
		}
		pull, _, _ := unstructured.NestedBool(cluster.Object, "spec", "pullMode")
		if got.Preview.PullUpgrade != (pull && rows.Plans[got.Preview.Plan].Releases["Upgrade"] > 0) {
			t.Fatalf("pull upgrade: %+v", got.Preview)
		}
		if got.Preview.State != want || (got.Preview.Report != "") != link {
			t.Fatalf("want %q link=%t got %+v %+v", want, link, got, got.Preview)
		}
	}
	row.waitingForSlot = true
	run("Previous mode", true)
	row.waitingForSlot = false
	for _, issue := range []string{"Unreadable", "Unavailable"} {
		rows := Results{Rows: []Result{row}}
		rows.AddPlans(page, []*unstructured.Unstructured{summary}, func(string) ([]*unstructured.Unstructured, string) {
			return nil, issue
		}, nil)
		p := rows.Rows[0].Preview
		if !p.PreviousMode || p.State != issue || p.Report != "" || p.Plan != "" || len(rows.Plans) != 0 {
			t.Fatalf("previous mode with %s: %+v", issue, p)
		}
	}
	summary.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{}
	run("Previous mode", true)
	spec := summary.Object["spec"].(map[string]any)
	spec["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	run("Different settings", true)
	spec["clusterProfileSpec"] = saved
	run("", true)
	for _, state := range []string{"Paused", "Blocked", "Cleaning up", "Not reported"} {
		row.State = state
		run(state, true)
	}
	row.State = "Dry run"
	row.waitingForSlot = true
	run("Waiting", true)
	row.waitingForSlot = false
	row.State = "Dry run failed"
	run("Failed", true)
	row.State = "Dry run"
	item["action"] = "Conflict"
	run("Conflict", true)
	cluster.Object["spec"] = map[string]any{"paused": true}
	run("On hold", true)
	delete(cluster.Object, "spec")
	item["action"] = "Error"
	run("Failed", true)
	item["action"] = "Delete"
	delete(report.Object, "status")
	run("Empty", true)
	row.State = "Dry run failed"
	run("Failed", true)
	row.State = "Dry run"
	report.Object["status"] = status
	saved["helmCharts"] = []any{map[string]any{"releaseName": "db"}}
	run("Partial", true)
	for _, action := range []string{"Conflict", "Error"} {
		item["action"] = action
		run("Partial", true)
		spec["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
		run("Different settings", true)
		spec["clusterProfileSpec"] = saved
	}
	item["action"] = "Delete"
	status["releaseReports"] = []any{map[string]any{"chartName": "db", "action": "Upgrade"}}
	run("", true)
	delete(saved, "policyRefs")
	for _, key := range []string{"kustomizationRefs", "policyRefs"} {
		saved[key] = []any{map[string]any{"deploymentType": "Local"}}
		delete(status, "resourceReports")
		run("", true)
		saved[key] = append(saved[key].([]any), map[string]any{"deploymentType": "Remote"})
		run("Partial", true)
		delete(saved, key)
	}
	saved["policyRefs"] = []any{map[string]any{"name": "source"}}
	status["resourceReports"] = []any{item}
	cluster.Object["spec"] = map[string]any{"pullMode": true}
	run("Agent entries missing", true)
	uninstall := map[string]any{"releaseName": "db", "releaseNamespace": "apps", "helmChartAction": "Uninstall"}
	saved["helmCharts"] = []any{uninstall}
	status["releaseReports"] = []any{map[string]any{"chartName": "db", "releaseNamespace": "apps", "action": "Delete"}}
	run("", true)
	uninstall["releaseNamespace"] = "elsewhere"
	run("Agent entries missing", true)
	uninstall["releaseNamespace"] = "apps"
	saved["helmCharts"] = []any{uninstall, map[string]any{"releaseName": "other"}}
	run("Agent entries missing", true)
	saved["helmCharts"] = []any{map[string]any{"releaseName": "db"}}
	status["releaseReports"] = []any{map[string]any{"chartName": "db", "action": "Upgrade"}}
	run("Agent entries missing", true)
	status["helmResourceReports"] = []any{map[string]any{"action": "Create", "resource": map[string]any{"kind": "Deployment", "name": "db"}}}
	combined, _, _ := reportPlan(report, &Preview{})
	if combined.Releases["Upgrade"] != 1 || combined.Counts["Create"] != 1 {
		t.Fatal(combined)
	}
	run("", true)
	row.OutsideMatch = true
	saved["stopMatchingBehavior"] = "LeavePolicies"
	item["resource"].(map[string]any)["lastAppliedTime"] = "2026-01-01T10:00:00Z"
	run("Previous match", true)
	spec["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	run("Removal unconfirmed", true)
	row.State = "Dry run failed"
	run("Removal unconfirmed", true)
	row.State = "Dry run"
	delete(status, "releaseReports")
	delete(status, "helmResourceReports")
	status["resourceReports"] = []any{item, map[string]any{"action": "Create", "resource": map[string]any{"kind": "Pod", "name": "old"}}}
	run("Removal unconfirmed", true)
	for _, state := range []string{"Dry run failed", "Would conflict", "Paused"} {
		row.State = state
		run("Removal unconfirmed", true)
	}
	row.State = "Dry run"
	for _, action := range []string{"Conflict", "Error"} {
		status["resourceReports"].([]any)[1].(map[string]any)["action"] = action
		run("Removal unconfirmed", true)
	}
	status["resourceReports"] = []any{item}
	delete(report.Object, "status")
	run("Empty", true)
	report.Object["status"] = status
	run("", true)
	item["action"] = "Create"
	delete(item["resource"].(map[string]any), "lastAppliedTime")
	run("Removal unconfirmed", true)
	row.OutsideMatch = false
	delete(saved, "stopMatchingBehavior")
	spec["clusterProfileSpec"] = saved
	report.SetOwnerReferences(nil)
	run("Missing", false)
	saved["helmCharts"] = nil
	report.SetOwnerReferences(summary.GetOwnerReferences())
	row.ClusterSummary = nil
	run("No summary", true)
	row.State = "Failed"
	run("Summary unavailable", true)
	row.State = "Dry run"
	row.ClusterSummary = &resourceid.Ref{Name: summary.GetName()}
	report.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Capi"})
	run("Missing", false)
	report.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
	report.SetNamespace("other")
	run("Missing", false)
	report.SetNamespace(target.Namespace)
	report.Object["spec"].(map[string]any)["clusterName"] = "another"
	run("Missing", false)
}

func TestReportGrouping(t *testing.T) {
	obj := func(name, action, message string) any {
		return map[string]any{"action": action, "resource": map[string]any{"kind": "Secret", "name": name}, "message": message}
	}
	report := &unstructured.Unstructured{}
	status := map[string]any{}
	report.Object = map[string]any{"status": status}
	status["resourceReports"] = []any{obj("a", "Update", "secret"), obj("b", "Create", "private")}
	check := &Preview{}
	status["resourceReports"].([]any)[0].(map[string]any)["resource"].(map[string]any)["lastAppliedTime"] = "2026-01-01T10:00:00Z"
	plan, id, _ := reportPlan(report, check)
	if check.Oldest != "2026-01-01T10:00:00Z" || check.Newest != check.Oldest {
		t.Fatal(check)
	}
	encoded, _ := json.Marshal(plan)
	if strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "private") || id == "" {
		t.Fatal(string(encoded))
	}
	status["resourceReports"] = []any{obj("b", "Create", "new"), obj("a", "Update", "changed")}
	if _, other, _ := reportPlan(report, &Preview{}); other != id {
		t.Fatal("diff or order changed group")
	}
	status["resourceReports"] = []any{obj("b", "Update", "new"), obj("a", "Create", "changed")}
	if _, other, _ := reportPlan(report, &Preview{}); other == id {
		t.Fatal("count-only grouping")
	}
	status["kustomizeResourceReports"] = status["resourceReports"]
	delete(status, "resourceReports")
	if _, other, _ := reportPlan(report, &Preview{}); other == id {
		t.Fatal("source ignored")
	}
}

func TestPlanAnswerSize(t *testing.T) {
	page, summary, _ := resultFixture(t)
	page.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	var reports []*unstructured.Unstructured
	var rows []Result
	for i := range 500 {
		name := fmt.Sprintf("target-%03d", i)
		target := summaryCluster(summary)
		target.Name = name
		rows = append(rows, Result{Target: target, State: "Pending"})
		u := summary.DeepCopy()
		u.SetKind("ClusterReport")
		u.SetName(page.GetName() + "--sveltos--" + name)
		u.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
		u.Object["spec"] = map[string]any{"clusterNamespace": target.Namespace, "clusterName": name}
		reports = append(reports, u)
	}
	for _, unique := range []bool{false, true} {
		for i, u := range reports {
			prefix := "shared"
			if unique {
				prefix = fmt.Sprintf("unique-%03d", i)
			}
			objects := make([]any, 100)
			for j := range objects {
				objects[j] = map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "name": fmt.Sprintf("%s-%03d", prefix, j), "namespace": "app"}, "message": "private"}
			}
			u.Object["status"] = map[string]any{"resourceReports": objects}
		}
		if unique {
			reports[499].Object["status"].(map[string]any)["resourceReports"].([]any)[0].(map[string]any)["action"] = "Delete"
		}
		r := Results{Rows: slices.Clone(rows)}
		start := time.Now()
		calls := 0
		r.AddPlans(page, nil, func(ns string) ([]*unstructured.Unstructured, string) { calls++; return reports, "" }, nil)
		if calls != 1 {
			t.Fatalf("%d reads", calls)
		}
		if unique && (r.Rows[0].Target.Name != "target-499" || len(r.Plans[r.Rows[0].Preview.Plan].Objects) != 100) {
			t.Fatal("lost risky plan")
		}
		b, _ := json.Marshal(r)
		t.Logf("grouping + JSON %v", time.Since(start))
		kept := 0
		for _, p := range r.Plans {
			if len(p.Objects) > 0 {
				kept++
			}
		}
		t.Logf("500x100: %d groups %d detailed %d bytes", len(r.Plans), kept, len(b))
		if len(b) > 512<<10 || len(r.Plans) != map[bool]int{true: 500, false: 1}[unique] || kept < 1 || strings.Contains(string(b), "private") {
			t.Fatal("invalid response")
		}
	}
}
