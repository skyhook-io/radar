package sveltos

import (
	"cmp"
	"encoding/json"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func resultFixture(t *testing.T) (*unstructured.Unstructured, *unstructured.Unstructured, *unstructured.Unstructured) {
	t.Helper()
	object := func(raw string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return u
	}
	profile := object(`{"kind":"ClusterProfile","apiVersion":"config.projectsveltos.io/v1beta1","metadata":{"uid":"new","name":"base"},
 "status":{"matchingClusters":[
 {"namespace":"ns","kind":"Cluster","name":"east"},
 {"namespace":"ns","kind":"SveltosCluster","name":"east"},
 {"namespace":"unread","kind":"SveltosCluster","name":"west"}]}}`)
	summary := object(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterSummary","metadata":{"namespace":"ns","name":"result",
 "ownerReferences":[{"kind":"ClusterProfile","name":"base","uid":"new","apiVersion":"config.projectsveltos.io/v1beta1"}]},
 "spec":{"clusterName":"east","clusterType":"Sveltos","clusterNamespace":"ns","clusterProfileSpec":{"syncMode":"OneTime","clusterSelector":{}}},
 "status":{"featureSummaries":[{"featureID":"Resources","status":"Provisioned"}]}}`)
	cluster := object(`{"kind":"SveltosCluster","apiVersion":"lib.projectsveltos.io/v1beta1","metadata":{"namespace":"ns","name":"east"},"status":{"ready":true}}`)
	return profile, summary, cluster
}

func TestResultIdentityAndCoverage(t *testing.T) {
	profile, summary, cluster := resultFixture(t)
	loaded := map[string]bool{"ns": true}
	key := resourceid.NewRef(ClusterGroup, "SveltosCluster", "ns", "east")
	rows := ResultsFor(profile, []*unstructured.Unstructured{summary}, loaded, nil, map[resourceid.Ref]*unstructured.Unstructured{key: cluster}).Rows
	if len(rows) != 3 || rows[0].Target.Kind != "Cluster" || rows[0].State != "Pending" || rows[1].State != "No access" || rows[2].State != "Delivered" {
		t.Fatal(rows)
	}
	summary.Object["spec"].(map[string]any)["clusterType"] = "Capi"
	if rows := ResultsFor(profile, []*unstructured.Unstructured{summary}, loaded, nil, nil).Rows; len(rows) != 3 || rows[2].Target.Kind != "Cluster" || rows[2].State != "Delivered" {
		t.Fatal(rows)
	}
	if got := ResultsFor(cluster, []*unstructured.Unstructured{summary}, nil, nil, nil); !got.Unavailable || len(got.Rows) != 0 {
		t.Fatal(got)
	}
}

func TestOutsideMatchAndRecreatedProfile(t *testing.T) {
	profile, summary, cluster := resultFixture(t)
	profile.Object["status"] = map[string]any{"matchingClusters": []any{map[string]any{"name": "west", "namespace": "ns"}}}
	key := resourceid.NewRef(ClusterGroup, "SveltosCluster", "ns", "east")
	for _, status := range []any{profile.Object["status"], map[string]any{}, nil} {
		profile.Object["status"] = status
		if status == nil {
			delete(profile.Object, "status")
		}
		for _, page := range []*unstructured.Unstructured{profile, cluster} {
			rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}, map[resourceid.Ref]*unstructured.Unstructured{key: cluster}).Rows
			if len(rows) == 0 || !rows[len(rows)-1].OutsideMatch || rows[len(rows)-1].State != "Delivered earlier" {
				t.Fatalf("%v %s: %+v", status, page.GetKind(), rows)
			}
		}
	}
	profile.SetUID("replacement")
	if rows := ResultsFor(profile, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, nil, nil).Rows; len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestPausedProfileKeepsPreviousSuccess(t *testing.T) {
	profile, summary, cluster := resultFixture(t)
	profile.SetAnnotations(map[string]string{"profile.projectsveltos.io/paused": ""})
	key := resourceid.NewRef(ClusterGroup, "SveltosCluster", "ns", "east")
	for _, page := range []*unstructured.Unstructured{profile, cluster} {
		rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}, map[resourceid.Ref]*unstructured.Unstructured{key: cluster}).Rows
		row := rows[len(rows)-1]
		if row.State != "Delivered earlier" || (page == cluster) != strings.Contains(row.Reason, "paused") {
			t.Fatal(rows)
		}
	}
}

func TestDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct{ name, profileStatus, summaryStatus, cluster, mode, want, reason string }{
		{"no rollout", `"updatedClusters":{}`, "", "", "", "Delivered", ""},
		{"outside both lists", `"updatedClusters":{"hash":"abc"}`, "", "", "", "Delivered earlier", "rolling out"},
		{"updating", `"updatingClusters":{"hash":"abc","clusters":[{"kind":"SveltosCluster","namespace":"ns","name":"east"}]}`, "", "", "", "Delivered earlier", "rolling out"},
		{"updated", `"updatedClusters":{"hash":"abc","clusters":[{"kind":"SveltosCluster","namespace":"ns","name":"east"}]}`, "", "", "", "Delivered", ""},
		{"preview", "", `"featureSummaries":[{"featureID":"Resources","status":"Provisioning"}]`, "", "DryRun", "Dry run", ""},
		{"failed preview", "", `"failureMessage":"health check failed"`, "", "DryRun", "Dry run failed", "health check"},
		{"paused preview", "", `"featureSummaries":[{"featureID":"Resources","status":"Provisioning"}]`, `"spec":{"paused":true}`, "DryRun", "Dry run", "paused"},
		{"preview during rollout", `"updatedClusters":{"hash":"abc"}`, `"featureSummaries":[{"featureID":"Resources","status":"Provisioning"}]`, "", "DryRun", "Dry run", ""},
		{"paused", "", "", `"spec":{"paused":true}`, "", "Delivered earlier", "paused"},
		{"down", "", "", `"status":{"connectionStatus":"Down"}`, "", "Delivered earlier", "down"},
		{"empty status", "", "", `"status":{}`, "", "Delivered earlier", "readiness"},
		{"omitted ready", "", "", `"status":{"connectionStatus":"Healthy"}`, "", "Delivered earlier", "readiness"},
		{"resume requested", `"reconciliationSuspended":true,"suspensionReason":"ClusterProfile is paused"`, "", "", "", "Delivered earlier", ""},
		{"suspended", `"reconciliationSuspended":true,"suspensionReason":"maintenance"`, "", "", "", "Delivered earlier", ""},
		{"not ready", "", "", `"status":{"ready":false}`, "", "Delivered earlier", "not ready"},
		{"one time", "", "", "", "OneTime", "Delivered", ""},
		{"blocked", "", `"dependencies":"ClusterProfile base is not deployed"`, "", "", "Blocked", "base"},
		{"paused owner", "", `"reconciliationSuspended":true,"suspensionReason":"Profile is paused"`, "", "", "Paused", "Profile is paused"},
		{"block during rollout", `"updatedClusters":{"hash":"abc"}`, `"dependencies":"base is missing"`, "", "", "Blocked", "base is missing"},
		{"failure", `"updatingClusters":{"hash":"abc"}`, `"failureMessage":"error executing template private input"`, "", "", "Failed", "hidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, summary, cluster := resultFixture(t)
			set := func(obj *unstructured.Unstructured, fields string) {
				if fields != "" {
					if err := json.Unmarshal([]byte("{"+fields+"}"), &obj.Object); err != nil {
						t.Fatal(err)
					}
				}
			}
			profileStatus := cmp.Or(tc.profileStatus, `"updatedClusters":{}`)
			set(profile, `"status":{`+profileStatus+`,"matchingClusters":[{"namespace":"ns","name":"east"}]}`)
			if tc.summaryStatus != "" {
				delete(summary.Object, "status")
				set(summary, `"status":{`+tc.summaryStatus+"}")
			}
			if tc.mode == "DryRun" {
				if err := unstructured.SetNestedField(summary.Object, tc.mode, "spec", "clusterProfileSpec", "syncMode"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cluster != "" {
				delete(cluster.Object, "status")
				set(cluster, tc.cluster)
			}
			profile.Object["spec"] = map[string]any{"syncMode": tc.mode}
			for _, page := range []*unstructured.Unstructured{profile, cluster} {
				rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}, map[resourceid.Ref]*unstructured.Unstructured{resourceid.NewRef(ClusterGroup, cluster.GetKind(), "ns", "east"): cluster}).Rows
				if page == cluster && (tc.name == "resume requested" || tc.name == "suspended") && (len(rows) == 0 || !strings.Contains(rows[0].Reason, "suspended")) {
					t.Errorf("missing profile explanation: %+v", rows)
				}
				if len(rows) == 0 || rows[0].State != tc.want || strings.Contains(rows[0].Reason, "private") {
					t.Fatalf("%s: %+v", page.GetKind(), rows)
				}
				if page == cluster && strings.Contains(rows[0].Reason, "Later profile edits") != (tc.mode == "OneTime") {
					t.Errorf("one-time note: %+v", rows)
				}
				if page == profile && (tc.reason == "" && rows[0].Reason != "" || !strings.Contains(rows[0].Reason, tc.reason)) {
					t.Errorf("expected reason containing %q: %+v", tc.reason, rows)
				}
				if tc.reason == "rolling out" && !strings.Contains(rows[0].Reason, "hasn’t confirmed this cluster yet") {
					t.Errorf("missing rollout explanation: %+v", rows)
				}
			}
		})
	}
}

func TestCurrentFailuresKeepOnlyTheirError(t *testing.T) {
	profile, summary, _ := resultFixture(t)
	profile.SetGeneration(1)
	profile.Object["spec"] = summary.Object["spec"].(map[string]any)["clusterProfileSpec"]
	profile.Object["status"].(map[string]any)["updatingClusters"] = map[string]any{"hash": "abc", "clusters": []any{map[string]any{"namespace": "ns", "kind": "SveltosCluster", "name": "east"}}}
	summary.Object["status"] = map[string]any{"failureMessage": "health check failed"}
	other := summary.DeepCopy()
	other.SetName("other")
	other.Object["spec"].(map[string]any)["clusterType"] = "Capi"
	rows := ResultsFor(profile, []*unstructured.Unstructured{summary, other}, map[string]bool{"ns": true}, nil, nil).Rows
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	for _, row := range rows[:2] {
		if row.State != "Failed" || row.Reason != "health check failed" {
			t.Fatal(rows)
		}
	}
}

func TestLastSuccessFollowsPausedDelivery(t *testing.T) {
	_, summary, cluster := resultFixture(t)
	paused := summary.DeepCopy()
	paused.SetName("paused")
	paused.Object["status"] = map[string]any{"reconciliationSuspended": true}
	rows := ResultsFor(cluster, []*unstructured.Unstructured{summary, paused}, map[string]bool{"ns": true}, nil, nil).Rows
	if len(rows) != 2 || rows[0].State != "Paused" || rows[1].State != "Delivered earlier" || rows[1].OutsideMatch || !strings.Contains(rows[1].Reason, "couldn’t check") {
		t.Fatal(rows)
	}
}

func TestProfileRollups(t *testing.T) {
	p, summary, c := resultFixture(t)
	other := p.DeepCopy()
	other.SetUID("another")
	other.Object["status"] = map[string]any{}
	old := summary.DeepCopy()
	old.Object["spec"].(map[string]any)["clusterName"] = "removed"
	old.Object["status"] = map[string]any{"failureMessage": "old"}
	got := ProfileRollups([]*unstructured.Unstructured{p, other}, []*unstructured.Unstructured{old, summary}, map[string]bool{"ns": true}, map[resourceid.Ref]*unstructured.Unstructured{resourceid.NewRef(ClusterGroup, "SveltosCluster", "ns", "east"): c})
	entry := got[p.GetUID()]
	if entry.State != "Active" || entry.Worst != "Pending" || len(entry.Counts) != 3 || entry.Counts["Delivered"] != 1 || entry.Counts["Pending"] != 1 || entry.Counts["No access"] != 1 {
		t.Fatal(entry)
	}
	if other := got[other.GetUID()]; other.Worst != "" || len(other.Counts) != 0 {
		t.Fatal(other)
	}
}
