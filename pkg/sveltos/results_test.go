package sveltos

import (
	"cmp"
	"encoding/json"
	"fmt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func resultFixture(t testing.TB) (*unstructured.Unstructured, *unstructured.Unstructured, *unstructured.Unstructured) {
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

func TestManagedReleasesOnClusterAndOptInTargets(t *testing.T) {
	profile, summary, cluster := resultFixture(t)
	status := summary.Object["status"].(map[string]any)
	status["failureMessage"] = "upgrade failed"
	status["helmReleaseSummaries"] = []any{
		map[string]any{"releaseNamespace": "shop", "releaseName": "web", "status": "Managing", "failureMessage": "upgrade failed"},
		map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Conflict"},
		map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Managing"},
		map[string]any{"releaseNamespace": "shop", "releaseName": "api", "status": "Conflict"},
		map[string]any{"releaseNamespace": "shop", "releaseName": "api", "status": "Managing"},
		map[string]any{"releaseNamespace": "apps", "releaseName": "cache", "status": "Managing"},
		map[string]any{"releaseName": "partial", "status": "Managing"},
		map[string]any{"releaseNamespace": "shop", "releaseName": "cache", "status": "Managing"},
	}
	want := []ManagedRelease{{"apps", "cache"}, {"shop", "cache"}, {"shop", "web"}}
	targets := func() []DeliveryTarget {
		return ProfileRollups([]*unstructured.Unstructured{profile}, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, nil, true)[profile.GetUID()].Targets
	}
	if got := targets(); len(got) != 2 || got[0].Cluster.Kind != "SveltosCluster" || got[0].Cluster.Name != "east" || got[0].State != "Failed" || !slices.Equal(got[0].Releases, want) {
		t.Fatal(got)
	}
	profile.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	if got := targets(); len(got) != 0 {
		t.Fatal(got)
	}
	delete(profile.Object, "spec")
	summary.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
	if got := targets(); len(got) != 1 || got[0].Cluster.Kind != "Cluster" {
		t.Fatal(got)
	}
	summary.SetDeletionTimestamp(nil)
	far := map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "hidden", "name": "far"}
	refused := profile.DeepCopy()
	matches, _, _ := unstructured.NestedSlice(refused.Object, "status", "matchingClusters")
	refused.Object["status"] = map[string]any{"matchingClusters": append(matches, far), "failedClusters": []any{map[string]any{"clusterRef": far, "failureMessage": "admission denied"}}}
	if got := ProfileRollups([]*unstructured.Unstructured{refused}, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, nil, true)[refused.GetUID()]; got.Counts["Failed"] != 2 || len(got.Targets) != 2 {
		t.Fatal(got)
	}
	many := profile.DeepCopy()
	matching := make([]any, 20_000)
	for i := range matching {
		matching[i] = map[string]any{"kind": "SveltosCluster", "namespace": "ns", "name": fmt.Sprint("edge-", i)}
	}
	many.Object["status"] = map[string]any{"matchingClusters": matching}
	if got := ProfileRollups([]*unstructured.Unstructured{many}, nil, map[string]bool{"ns": true}, nil, true)[many.GetUID()]; got.Targets != nil || got.Counts["Pending"] != len(matching) {
		t.Fatal(len(got.Targets), got.Counts)
	}
	for _, page := range []*unstructured.Unstructured{cluster, profile} {
		rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows
		if len(rows) == 0 {
			t.Fatal("no results")
		}
		for _, row := range rows {
			if page == profile {
				if row.Releases != nil {
					t.Fatal(row)
				}
				continue
			}
			if row.State != "Failed" || !slices.Equal(row.Releases, want) {
				t.Fatal(row)
			}
		}
	}
	status["helmReleaseSummaries"] = []any{map[string]any{"status": "Conflict", "releaseName": "api", "releaseNamespace": "shop"}}
	rows := ResultsFor(cluster, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows
	got, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(got), `"releases"`) {
		t.Fatal(string(got), err)
	}
}

func TestReleaseLifecycle(t *testing.T) {
	for _, tc := range []struct {
		mode, helm              string
		outside, deleting, want bool
	}{
		{"Continuous", "Removing", false, false, false},
		{"Continuous", "AgentRemoving", false, false, false},
		{"Continuous", "Removed", false, false, false},
		{"Continuous", "Provisioned", false, true, false},
		{"Continuous", "Provisioned", true, false, false},
		{"DryRun", "Provisioning", false, false, true},
		{"OneTime", "Provisioned", false, false, true},
	} {
		profile, summary, cluster := resultFixture(t)
		if tc.outside {
			delete(profile.Object, "status")
		}
		if tc.deleting {
			summary.Object["metadata"].(map[string]any)["deletionTimestamp"] = "2026-01-01T00:00:00Z"
		}
		if err := unstructured.SetNestedField(summary.Object, tc.mode, "spec", "clusterProfileSpec", "syncMode"); err != nil {
			t.Fatal(err)
		}
		status := summary.Object["status"].(map[string]any)
		status["featureSummaries"] = []any{map[string]any{"featureID": "Helm", "status": tc.helm}}
		status["helmReleaseSummaries"] = []any{map[string]any{"releaseNamespace": "shop", "releaseName": "web", "status": "Managing"}}
		rows := ResultsFor(cluster, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}, nil).Rows
		if len(rows) != 1 || rows[0].SyncMode != tc.mode || rows[0].OutsideMatch != tc.outside || (len(rows[0].Releases) > 0) != tc.want {
			t.Fatalf("%+v: %+v", tc, rows)
		}
	}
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

func TestDryRunPriorDelivery(t *testing.T) {
	p, s, c := resultFixture(t)
	p.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	summaries := []*unstructured.Unstructured{s}
	loaded := map[string]bool{"": true}
	if ProfileRollups([]*unstructured.Unstructured{p}, summaries, loaded, nil, false)[p.GetUID()].Counts["Delivered earlier"] != 1 {
		t.Fatal("profile")
	}
	if ClusterRollups([]*unstructured.Unstructured{c}, summaries, loaded, map[types.UID]*unstructured.Unstructured{p.GetUID(): p}, nil)[c.GetUID()].Counts["Delivered earlier"] != 1 {
		t.Fatal("cluster")
	}
}

func TestDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct{ name, profileStatus, summaryStatus, cluster, mode, want, reason string }{
		{"no rollout", `"updatedClusters":{}`, "", "", "", "Delivered", ""},
		{"outside both lists", `"updatedClusters":{"hash":"abc"}`, "", "", "", "Delivered", ""},
		{"updating", `"updatingClusters":{"hash":"abc","clusters":[{"kind":"SveltosCluster","namespace":"ns","name":"east"}]}`, "", "", "", "Delivered", ""},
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

func TestProfileLastApplied(t *testing.T) {
	p, east, _ := resultFixture(t)
	set := func(summary *unstructured.Unstructured, state, when string) {
		summary.Object["status"] = map[string]any{"featureSummaries": []any{
			map[string]any{"featureID": "Helm", "status": state, "lastAppliedTime": when},
		}}
	}
	read := func(items ...*unstructured.Unstructured) string {
		return ProfileRollups([]*unstructured.Unstructured{p}, items, map[string]bool{"": true}, nil, false)[p.GetUID()].LastApplied
	}
	west := east.DeepCopy()
	west.SetName("west")
	west.SetNamespace("unread")
	spec := west.Object["spec"].(map[string]any)
	spec["clusterName"], spec["clusterNamespace"] = "west", "unread"
	set(east, "Provisioned", "2026-01-01T11:00:00+02:00")
	set(west, "Provisioned", "2026-01-01T10:00:00Z")
	if got := read(west, east); got != "2026-01-01T10:00:00Z" {
		t.Fatal(got)
	}
	set(east, "Failed", "2026-01-01T12:00:00Z")
	spec["clusterProfileSpec"].(map[string]any)["syncMode"] = "DryRun"
	removed := west.DeepCopy()
	removed.SetName("removed")
	removed.Object["spec"].(map[string]any)["clusterName"] = "removed"
	removed.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)["syncMode"] = "Continuous"
	if got := read(east, west, removed); got != "" {
		t.Fatal(got)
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
	got := ProfileRollups([]*unstructured.Unstructured{p, other}, []*unstructured.Unstructured{old, summary}, map[string]bool{"ns": true}, map[resourceid.Ref]*unstructured.Unstructured{resourceid.NewRef(ClusterGroup, "SveltosCluster", "ns", "east"): c}, false)
	entry := got[p.GetUID()]
	if entry.Reason != "" || entry.State != "Active" || entry.Worst != "Pending" || len(entry.Counts) != 3 || entry.Counts["Delivered"] != 1 || entry.Counts["Pending"] != 1 || entry.Counts["No access"] != 1 {
		t.Fatal(entry)
	}
	if other := got[other.GetUID()]; other.Worst != "" || len(other.Counts) != 0 {
		t.Fatal(other)
	}
}

func TestProfileReasons(t *testing.T) {
	p, summary, _ := resultFixture(t)
	status := p.Object["status"].(map[string]any)
	other := summary.DeepCopy()
	other.Object["spec"].(map[string]any)["clusterType"] = "Capi"
	other.Object["status"] = map[string]any{"failureMessage": "chart missing"}
	summary.Object["status"] = map[string]any{"failureMessage": "denied"}
	read := func(items ...*unstructured.Unstructured) DeliveryRollup {
		return ProfileRollups([]*unstructured.Unstructured{p}, items, map[string]bool{"ns": true}, nil, false)[p.GetUID()]
	}
	if got := read(summary); got.Reason != "denied" || got.Target == nil || got.Target.Name != "east" || got.Counts["No access"] != 1 {
		t.Fatal(got)
	}
	if got := read(summary, other); !got.Multiple || got.Target == nil || got.Target.Kind != "Cluster" || got.Reason != "chart missing" || got.Counts["Failed"] != 2 {
		t.Fatal(got)
	}
	status["reconciliationSuspended"] = true
	status["suspensionReason"] = "maintenance"
	if got := read(); got.SuspensionReason != "maintenance" || got.State != "Suspended" {
		t.Fatal(got)
	}
	status["suspensionReason"] = "failed to unmarshal patch private"
	if got := read(summary); !got.PreviousResult || strings.Contains(got.SuspensionReason, "private") || got.Reason != "denied" {
		t.Fatal(got)
	}
	status["suspensionReason"] = "ClusterProfile is paused"
	p.SetAnnotations(map[string]string{PauseAnnotation: ""})
	if got := read(summary); got.State != "Paused" || !got.PreviousResult || got.Reason != "denied" || got.Target == nil || got.Target.Name != "east" {
		t.Fatal(got)
	}
	now := metav1.Now()
	p.SetDeletionTimestamp(&now)
	if got := read(summary); got.State != "Deleting" || !got.PreviousResult {
		t.Fatal(got)
	}
	p.SetDeletionTimestamp(nil)
	p.SetAnnotations(nil)
	delete(status, "reconciliationSuspended")
	p.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	if got := read(summary); got.Worst != "Failed" || !got.PreviousResult || got.Reason != "denied" || got.Target == nil || got.Target.Name != "east" {
		t.Fatal(got)
	}
	blocked := summary.DeepCopy()
	blocked.Object["status"] = map[string]any{"dependencies": "base missing"}
	if got := read(blocked); got.Worst != "Blocked" || !got.PreviousResult || got.Reason != "base missing" {
		t.Fatal(got)
	}
	blocked.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	if got := read(blocked); got.Worst != "Blocked" || got.PreviousResult || got.Reason != "base missing" {
		t.Fatal(got)
	}
	summary.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed"}}}
	if got := read(summary); got.Target == nil || got.Target.Name != "east" || got.TargetState != "Failed" || got.Reason != "" {
		t.Fatal(got)
	}
	summary.Object["status"] = map[string]any{"failureMessage": "denied"}
	summary.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	if got := read(summary); got.Worst != "Dry run failed" || got.PreviousResult || !strings.Contains(got.Reason, "denied") {
		t.Fatal(got)
	}
}

func TestProfileWriteFailure(t *testing.T) {
	p, summary, cluster := resultFixture(t)
	cluster.SetUID("registration")
	status := p.Object["status"].(map[string]any)
	ref := status["matchingClusters"].([]any)[1].(map[string]any)
	ref["apiVersion"] = cluster.GetAPIVersion()
	failure := map[string]any{"clusterRef": ref, "failureMessage": "admission denied: error executing template private"}
	status["failedClusters"] = []any{failure}
	owners := map[types.UID]*unstructured.Unstructured{p.GetUID(): p}
	for _, tc := range []struct {
		name      string
		summaries []*unstructured.Unstructured
		loaded    map[string]bool
	}{
		{"old success", []*unstructured.Unstructured{summary}, map[string]bool{"": true}},
		{"missing", nil, map[string]bool{"": true}},
		{"denied", []*unstructured.Unstructured{summary}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, page := range []*unstructured.Unstructured{p, cluster} {
				got := ResultsFor(page, tc.summaries, tc.loaded, owners, nil)
				counts, worst := got.Rollup()
				if worst != "Failed" || counts["Failed"] != 1 || !strings.Contains(got.Rows[0].Reason, "admission denied") || strings.Contains(got.Rows[0].Reason, "private") || (got.Rows[0].ClusterSummary != nil) != (tc.name == "old success") {
					t.Fatal(got.Rows)
				}
			}
			forward := ProfileRollups([]*unstructured.Unstructured{p}, tc.summaries, tc.loaded, nil, false)[p.GetUID()]
			reverse := ClusterRollups([]*unstructured.Unstructured{cluster}, tc.summaries, tc.loaded, owners, nil)[cluster.GetUID()]
			if !strings.Contains(forward.Reason, "This profile") || strings.Contains(forward.Reason, "private") || forward.Counts["Failed"] != 1 || reverse.Counts["Failed"] != 1 || reverse.Worst != "Failed" {
				t.Fatal(forward, reverse)
			}
		})
	}
	p.SetAnnotations(map[string]string{PauseAnnotation: ""})
	status["matchingClusters"] = []any{ref}
	for _, loaded := range []map[string]bool{nil, {"ns": false}, {"ns": true}} {
		got := ResultsFor(p, nil, loaded, owners, nil)
		if got.Rows[0].State != "Failed" || (got.Resume.Unreadable == 1) != !loaded["ns"] {
			t.Fatal(got.Rows, got.Resume)
		}
	}
	p.SetAnnotations(nil)
	p.Object["spec"] = map[string]any{"syncMode": "DryRun"}
	previews := summary.DeepCopy()
	previews.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	for _, tc := range []struct {
		summaries     []*unstructured.Unstructured
		loaded        bool
		state, reason string
	}{
		{nil, true, "Dry run failed", "latest version"},
		{[]*unstructured.Unstructured{previews}, true, "Dry run failed", "latest version"},
		{[]*unstructured.Unstructured{summary}, true, "Failed", "changes can still go live"},
		{nil, false, "Failed", "latest version"},
	} {
		entry := ProfileRollups([]*unstructured.Unstructured{p}, tc.summaries, map[string]bool{"": tc.loaded}, nil, false)[p.GetUID()]
		if entry.PreviousResult || entry.Worst != tc.state || !strings.Contains(entry.Reason, tc.reason) {
			t.Fatal(entry)
		}
		for _, page := range []*unstructured.Unstructured{p, cluster} {
			row := ResultsFor(page, tc.summaries, map[string]bool{"": tc.loaded}, owners, nil).Rows[0]
			if row.State != tc.state || !strings.Contains(row.Reason, tc.reason) {
				t.Fatal(tc, row)
			}
		}
	}
	delete(p.Object, "spec")
	summary.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
	summary.Object["status"].(map[string]any)["failureMessage"] = "cleanup failed"
	if rows := ResultsFor(p, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows; rows[0].State != "Failed" || rows[0].Reason != "cleanup failed" {
		t.Fatal(rows)
	}
	delete(summary.Object["status"].(map[string]any), "failureMessage")
	if rows := ResultsFor(p, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows; rows[len(rows)-1].State != "Cleaning up" || rows[0].State == "Failed" {
		t.Fatal(rows)
	}
	summary.SetDeletionTimestamp(nil)
	for _, key := range []string{"namespace", "kind", "apiVersion", "name"} {
		wrong := maps.Clone(ref)
		wrong[key] = "another"
		failure["clusterRef"] = wrong
		if rows := ResultsFor(p, nil, nil, nil, nil).Rows; rows[0].State == "Failed" {
			t.Fatal(key, rows)
		}
	}
	failure["clusterRef"] = ref
	failure["failureMessage"] = "ClusterSummary fleet/web being deleted"
	if failed := FailedTargets(p); len(failed) != 0 {
		t.Fatal(failed)
	}
	failure["failureMessage"] = `Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "web": the object has been modified; please apply your changes to the latest version and try again`
	for _, page := range []*unstructured.Unstructured{p, cluster} {
		for hold, want := range map[string]string{"": "Pending", "Down": "Delivered earlier"} {
			target := cluster.DeepCopy()
			if hold != "" {
				target.Object["status"] = map[string]any{"connectionStatus": hold}
			}
			view := page
			if page == cluster {
				view = target
			}
			if row := ResultsFor(view, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, owners, map[resourceid.Ref]*unstructured.Unstructured{resourceid.NewRef(ClusterGroup, target.GetKind(), target.GetNamespace(), target.GetName()): target}).Rows[0]; row.State != want || strings.Contains(row.Reason, "retrying") != (hold == "") {
				t.Fatal(want, row)
			}
		}
		if got := ResultsFor(page, nil, nil, owners, nil); got.Rollout != nil || len(got.Rows) > 0 && got.Rows[0].State == "Failed" {
			t.Fatal(got)
		}
	}
	summary.Object["status"].(map[string]any)["failureMessage"] = "chart not found"
	if row := ResultsFor(p, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows[0]; row.State != "Failed" || row.Reason != "chart not found" {
		t.Fatal(row)
	}
	delete(summary.Object["status"].(map[string]any), "failureMessage")
	failure["failureMessage"] = "admission denied"
	if failed := FailedTargets(p); len(failed) != 1 || failed[0].Message != "admission denied" {
		t.Fatal(failed)
	}
	failure["failureMessage"] = strings.Repeat("界", 400)
	for _, items := range [][]*unstructured.Unstructured{nil, {summary}} {
		row := ResultsFor(p, items, map[string]bool{"": true}, nil, nil).Rows[0]
		if len([]rune(row.Reason)) != 361 || !strings.HasSuffix(row.Reason, "…") {
			t.Fatal(row)
		}
	}
	status["matchingClusters"] = []any{}
	if rows := ResultsFor(p, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil).Rows; len(rows) != 1 || !rows[0].OutsideMatch || rows[0].State == "Failed" {
		t.Fatal(rows)
	}
}

func TestDeliveryBeforeRegistration(t *testing.T) {
	p, summary, cluster := resultFixture(t)
	cluster.SetCreationTimestamp(metav1.NewTime(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)))
	status := summary.Object["status"].(map[string]any)
	first := status["featureSummaries"].([]any)[0].(map[string]any)
	first["lastAppliedTime"] = "2026-01-01T00:00:00Z"
	second := map[string]any{"featureID": "Helm", "status": "Provisioned"}
	status["featureSummaries"] = []any{first, second}
	owners := map[types.UID]*unstructured.Unstructured{p.GetUID(): p}
	clusters := map[resourceid.Ref]*unstructured.Unstructured{summaryCluster(summary): cluster}
	for _, when := range []string{"", "bad", "2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z", "2026-01-01T00:00:00Z"} {
		second["lastAppliedTime"] = when
		for _, page := range []*unstructured.Unstructured{p, cluster} {
			rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, owners, clusters).Rows
			for _, row := range rows {
				if row.ClusterSummary != nil && (row.State == "Delivered earlier") != (when == first["lastAppliedTime"]) {
					t.Fatal(when, row)
				}
			}
		}
	}
	p.SetAnnotations(map[string]string{PauseAnnotation: ""})
	rows := ResultsFor(cluster, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, owners, nil).Rows
	if len(rows) != 1 || !strings.Contains(rows[0].Reason, "registered again") || !strings.Contains(rows[0].Reason, "paused") {
		t.Fatal(rows)
	}
}

func TestHelmRedeploy(t *testing.T) {
	_, summary, _ := resultFixture(t)
	status := summary.Object["status"].(map[string]any)
	status["featureSummaries"] = []any{map[string]any{"featureID": "Helm", "status": "Provisioned", "driftHistory": map[string]any{"lastDetectedTime": "now"}}}
	release := map[string]any{"status": "Managing", "needsRedeploy": true}
	status["helmReleaseSummaries"] = []any{release}
	if !LatestDrifts(summary)["Helm"].Queued {
		t.Fatal("pending release")
	}
	feature := status["featureSummaries"].([]any)[0].(map[string]any)
	feature["status"] = "Removing"
	if LatestDrifts(summary)["Helm"].Queued {
		t.Fatal("release being removed")
	}
	feature["status"] = "Provisioned"
	release["status"] = "Conflict"
	if LatestDrifts(summary)["Helm"].Queued {
		t.Fatal("unmanaged release")
	}
}

func TestLimitedRollout(t *testing.T) {
	profile, summary, cluster := resultFixture(t)
	east := resourceid.NewRef(ClusterGroup, cluster.GetKind(), "ns", "east")
	west := resourceid.NewRef(ClusterGroup, cluster.GetKind(), "ns", "west")
	clusters := map[resourceid.Ref]*unstructured.Unstructured{east: cluster, west: cluster.DeepCopy()}
	clusters[west].SetName("west")
	first := map[string]any{"namespace": "ns", "name": "east"}
	next := map[string]any{"namespace": "ns", "name": "west"}
	wave := map[string]any{"clusters": []any{first}}
	status := map[string]any{"matchingClusters": []any{first, next}, "updatingClusters": wave}
	profile.Object["status"] = status
	spec := map[string]any{"maxUpdate": "50%", "syncMode": "Continuous"}
	profile.Object["spec"] = spec
	summary.Object["status"] = map[string]any{"failureMessage": "health check failed"}
	read := func(items ...*unstructured.Unstructured) *Results {
		return ResultsFor(profile, items, map[string]bool{"": true}, nil, clusters)
	}
	if read(summary).Rollout != nil {
		t.Fatal("no hash")
	}
	wave["hash"] = "active"
	spec["maxUpdate"] = int64(0)
	if read(summary).Rollout != nil {
		t.Fatal("unlimited")
	}
	spec["maxUpdate"] = "50%"
	list := func() DeliveryRollup {
		return ProfileRollups([]*unstructured.Unstructured{profile}, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, clusters, false)[profile.GetUID()]
	}
	if entry := list(); !entry.RolloutStuck || entry.Reason != "health check failed" {
		t.Fatal(entry)
	}
	if hidden := ProfileRollups([]*unstructured.Unstructured{profile}, nil, nil, clusters, false)[profile.GetUID()]; hidden.RolloutStuck || hidden.Reason != "" {
		t.Fatal(hidden)
	}
	spec["maxUpdate"] = int64(2)
	if entry := list(); entry.RolloutStuck || entry.Reason != "health check failed" {
		t.Fatal(entry)
	}
	spec["maxUpdate"] = "50%"
	got := read(summary)
	if got.Rollout == nil || got.Rollout.Limit != 1 || got.Rollout.Waiting != 1 || !strings.Contains(got.Rollout.Message, "ns/east") || got.Rows[0].Reason != "health check failed" || got.Rows[0].RolloutNote != "Holding a rollout slot." || got.Rows[1].Reason != "Waiting for its turn." {
		t.Fatalf("%+v %+v", got.Rollout, got.Rows)
	}
	owners := map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}
	if rows := ResultsFor(cluster, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, owners, nil).Rows; len(rows) != 1 || rows[0].RolloutNote != "Holding a rollout slot." || rows[0].Reason != "health check failed" {
		t.Fatal(rows)
	}
	if got := ResultsFor(profile, []*unstructured.Unstructured{summary}, map[string]bool{"": true}, nil, nil); got.Rollout == nil || got.Rollout.Updating != 1 || got.Rollout.Waiting != 1 || got.Rollout.Message == "" {
		t.Fatal(got.Rollout)
	}
	status["failedClusters"] = []any{map[string]any{"clusterRef": map[string]any{"kind": "SveltosCluster", "namespace": "ns", "name": "west"}, "failureMessage": "denied"}}
	next["kind"] = "SveltosCluster"
	if got := read(summary); got.Rollout.Waiting != 1 || got.Rollout.Updating != 1 || got.Rollout.Message != "" || got.Rows[1].State != "Failed" || got.Rows[1].RolloutNote != "" || strings.Contains(got.Rows[1].Reason, "Waiting") {
		t.Fatal(got.Rows, got.Rollout)
	}
	delete(status, "failedClusters")
	next["kind"] = "Cluster"
	capi := resourceid.NewRef("cluster.x-k8s.io", "Cluster", "ns", "west")
	c := cluster.DeepCopy()
	c.SetKind("Cluster")
	c.SetName("west")
	c.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	clusters[capi] = c
	c.Object["status"] = map[string]any{}
	if got := read(summary); got.Rollout.Message != "" || got.Rollout.Waiting != 1 {
		t.Fatal(got.Rollout)
	}
	c.Object["status"] = map[string]any{"initialization": map[string]any{"controlPlaneInitialized": false}}
	if got := read(summary); got.Rollout.Message != "" || got.Rollout.Waiting != 1 {
		t.Fatal(got.Rollout)
	}
	c.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "ControlPlaneInitialized", "status": "True"}}}
	if got := read(summary); got.Rollout.Message == "" {
		t.Fatal(got.Rollout)
	}
	delete(clusters, capi)
	next["kind"] = "SveltosCluster"
	for _, registration := range []map[string]any{{"ready": false}, {}, {"failureMessage": "missing secret"}} {
		clusters[west].Object["status"] = registration
		if got := read(summary); got.Rollout.Message != "" || got.Rollout.Waiting != 1 {
			t.Fatal(got.Rollout)
		}
	}
	clusters[west].Object["status"] = map[string]any{"ready": true, "connectionStatus": "Down"}
	if got := read(summary); got.Rollout.Message != "" {
		t.Fatal(got.Rollout)
	}
	clusters[west].Object["spec"] = map[string]any{"pullMode": true}
	clusters[west].Object["status"] = map[string]any{"ready": true, "connectionStatus": "Down"}
	if got := read(summary); got.Rollout.Waiting != 1 || !strings.Contains(got.Rollout.Message, "ns/east") || got.Rows[1].Reason != "The cluster is down. Waiting for its turn." {
		t.Fatal(got.Rollout, got.Rows)
	}
	delete(clusters[west].Object, "spec")
	clusters[west].Object["status"] = map[string]any{"ready": true}
	clusters[east].Object["spec"] = map[string]any{"paused": true}
	if got := read(summary); got.Rollout.Updating != 0 || got.Rollout.Waiting != 2 || got.Rollout.Message != "" || got.Rows[0].RolloutNote != "" {
		t.Fatal(got.Rollout, got.Rows)
	}
	delete(clusters[east].Object, "spec")
	spec["syncMode"] = "DryRun"
	if entry := list(); !entry.RolloutStuck {
		t.Fatal(entry)
	}
	if got := read(summary); !strings.Contains(got.Rollout.Message, "preview them all") || got.Rows[0].RolloutNote != "Holding a rollout slot." {
		t.Fatal("missing dry run advice")
	}
	dry := read(summary)
	dry.AddPlans(profile, []*unstructured.Unstructured{summary}, func(string) ([]*unstructured.Unstructured, string) { return nil, "" }, clusters)
	for _, row := range dry.Rows {
		if row.Target.Name == "west" && row.Preview.State != "Waiting" {
			t.Fatalf("missing slot wait: %+v", row)
		}
	}
	spec["syncMode"] = "Continuous"
	other := summary.DeepCopy()
	other.SetName("second")
	other.Object["spec"].(map[string]any)["clusterName"] = "west"
	other.Object["status"] = map[string]any{"failureMessage": "older error"}
	if got := read(summary, other); got.Rows[1].Reason != "older error" || !strings.Contains(got.Rows[1].RolloutNote, "previous version") {
		t.Fatal(got.Rows)
	}
	summary.Object["status"] = map[string]any{"dependencies": "waiting"}
	if entry := ProfileRollups([]*unstructured.Unstructured{profile}, []*unstructured.Unstructured{summary, other}, map[string]bool{"": true}, clusters, false)[profile.GetUID()]; !entry.RolloutStuck || entry.Target == nil || entry.Target.Name != "east" || entry.Worst != "Failed" || entry.TargetState != "Blocked" || entry.Reason != "waiting" || entry.Counts["Failed"] != 1 || entry.Counts["Blocked"] != 1 {
		t.Fatal(entry)
	}
	summary.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}}
	rollup := func() DeliveryRollup {
		return ProfileRollups([]*unstructured.Unstructured{profile}, []*unstructured.Unstructured{other, summary}, map[string]bool{"": true}, clusters, false)[profile.GetUID()]
	}
	if entry := rollup(); entry.RolloutStuck || !entry.PreviousResult || entry.Reason != "older error" || entry.Target.Name != "west" {
		t.Fatal(entry)
	}
	old, current := Result{State: "Failed", Reason: "older error", Target: west, earlier: true}, Result{State: "Failed", Reason: "current error", Target: east}
	if entry, problem := (&Results{Rows: []Result{old, current}}).rollup(); problem.Target != east || entry.Reason != "current error" || !entry.Multiple {
		t.Fatal(entry)
	}
	summary.Object["status"] = map[string]any{"failureMessage": "health check failed"}
	other.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"maxUpdate": "50%", "syncMode": "Continuous", "selector": map[string]any{}, "refs": []any{}}
	if got := read(summary, other); got.Rollout != nil || got.Rows[1].RolloutNote != "" {
		t.Fatal(got)
	}
	status["matchingClusters"] = []any{first, next, map[string]any{"kind": "Cluster", "name": "south", "namespace": "ns"}}
	if got := read(summary, other); got.Rollout.Updated != 1 || got.Rollout.Updating != 1 || got.Rollout.Waiting != 1 {
		t.Fatal(got.Rollout)
	}
	status["matchingClusters"] = []any{first, next}
	other.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioned"}}}
	if got := read(summary, other); got.Rows[1].State != "Delivered" || got.Rows[1].RolloutNote != "" {
		t.Fatal(got.Rows)
	}
	reverse := func(items ...*unstructured.Unstructured) []Result {
		return ResultsFor(clusters[west], items, map[string]bool{"ns": true}, owners, nil).Rows
	}
	if rows := reverse(); len(rows) != 1 || rows[0].State != "Pending" || rows[0].Reason != "Waiting for its turn." {
		t.Fatal(rows)
	}
	if rows := reverse(other); len(rows) != 1 || rows[0].State != "Delivered" || rows[0].RolloutNote != "" {
		t.Fatal(rows)
	}
	spec["tier"] = int64(50)
	if rows := reverse(other); len(rows) != 1 || rows[0].State != "Delivered earlier" || rows[0].RolloutNote == "" {
		t.Fatal(rows)
	}
	other.Object["status"] = map[string]any{"failureMessage": "older error"}
	spec["syncMode"] = "OneTime"
	if read(summary, other).Rollout != nil {
		t.Fatal("one-time copy")
	}
	spec["syncMode"] = "Continuous"
	spec["maxUpdate"] = "50%"
	status["matchingClusters"] = []any{first, next, map[string]any{"kind": "Cluster", "name": "south", "namespace": "ns"}}
	wave["clusters"] = []any{first, next}
	if got := read(summary, other); got.Rollout.Limit != 2 || got.Rollout.Message != "The rollout is stuck on ns/east, ns/west. Other clusters wait until enough of these updates succeed or you pause those clusters." {
		t.Fatal(got.Rollout)
	}
	items, matching, holders := []*unstructured.Unstructured{}, []any{next}, []any{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		failed := summary.DeepCopy()
		failed.SetName(name)
		failed.Object["spec"].(map[string]any)["clusterName"] = name
		items, holders = append(items, failed), append(holders, map[string]any{"namespace": "ns", "name": name})
	}
	status["matchingClusters"], wave["clusters"], spec["maxUpdate"] = append(matching, holders...), holders, int64(5)
	if got := read(items...); !strings.HasPrefix(got.Rollout.Message, "The rollout is stuck on ns/a, ns/b, ns/c, 2 more.") {
		t.Fatal(got.Rollout)
	}
	status["matchingClusters"], wave["clusters"], spec["maxUpdate"] = []any{first, next, map[string]any{"kind": "Cluster", "name": "south", "namespace": "ns"}}, []any{first, next}, "50%"
	other.Object["status"] = map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}}
	if got := read(summary, other); got.Rollout.Message != "" {
		t.Fatal(got.Rollout)
	}
	next["namespace"] = "hidden"
	wave["clusters"] = []any{first}
	if got := ResultsFor(profile, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, nil, clusters); got.Rollout.Unreadable != 1 || got.Rollout.Updating != 1 || got.Rollout.Waiting != 1 {
		t.Fatal(got.Rollout)
	}
	wave["clusters"] = []any{first, next}
	if got := ResultsFor(profile, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, nil, clusters); !strings.Contains(got.Rollout.Message, "can’t tell") {
		t.Fatal(got.Rollout)
	}
	profile.SetAnnotations(map[string]string{PauseAnnotation: ""})
	if read(summary).Rollout != nil {
		t.Fatal("paused")
	}
}

func TestRolloutLimit(t *testing.T) {
	profile, _, _ := resultFixture(t)
	for _, tc := range []struct {
		value any
		want  int
	}{{int64(2), 2}, {"2", 1}, {"50%", 2}} {
		profile.Object["spec"] = map[string]any{"maxUpdate": tc.value}
		profile.Object["status"] = map[string]any{"updatingClusters": map[string]any{"hash": "active"}, "matchingClusters": []any{
			map[string]any{"namespace": "ns", "name": "a"}, map[string]any{"namespace": "ns", "name": "b"}, map[string]any{"namespace": "ns", "name": "c"}}}
		if got := ResultsFor(profile, nil, map[string]bool{"": true}, nil, nil).Rollout; got == nil || got.Limit != tc.want {
			t.Errorf("%#v: got %+v, want limit %d", tc.value, got, tc.want)
		}
	}
}

func TestRolloutHolders(t *testing.T) {
	profile, summary, _ := resultFixture(t)
	east := map[string]any{"namespace": "ns", "name": "east"}
	west := map[string]any{"namespace": "ns", "name": "west"}
	profile.Object["status"] = map[string]any{"matchingClusters": []any{east, west}, "updatingClusters": map[string]any{"hash": "active", "clusters": []any{east}}}
	profile.Object["spec"] = map[string]any{"maxUpdate": int64(1)}
	for _, tc := range []struct {
		name, feature, state string
		paused, stuck        bool
	}{
		{"no summary", "", "Pending", false, false},
		{"cleanup", "Removing", "Cleaning up", false, false},
		{"permanent failure", "FailedNonRetriable", "Failed", false, true},
		{"paused summary with recorded failure", "Failed", "Failed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var items []*unstructured.Unstructured
			if tc.feature != "" {
				summary.Object["status"] = map[string]any{"reconciliationSuspended": tc.paused, "featureSummaries": []any{map[string]any{"featureID": "Resources", "status": tc.feature}}}
				if tc.paused {
					summary.SetAnnotations(map[string]string{PauseAnnotation: ""})
				}
				items = append(items, summary)
			}
			got := ResultsFor(profile, items, map[string]bool{"": true}, nil, nil)
			if got.Rollout.Updating != 1 || got.Rollout.Waiting != 1 || strings.Contains(got.Rollout.Message, "ns/east") != tc.stuck {
				t.Fatal(got.Rollout)
			}
			entry := ProfileRollups([]*unstructured.Unstructured{profile}, items, map[string]bool{"": true}, nil, false)[profile.GetUID()]
			if entry.RolloutStuck != tc.stuck || (!tc.stuck && entry.Reason != "") {
				t.Fatal(entry)
			}
			holder := got.Rows[0]
			if holder.Target.Name != "east" {
				holder = got.Rows[1]
			}
			if holder.Target.Name != "east" || holder.State != tc.state || holder.RolloutNote != "Holding a rollout slot." {
				t.Fatal(got.Rows)
			}
		})
	}
}

func TestDriftResults(t *testing.T) {
	data, err := os.ReadFile("testdata/drift.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Feature map[string]any
		Queued  bool
		DryRun  bool
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	profile, summary, cluster := resultFixture(t)
	status := summary.Object["status"].(map[string]any)
	history := map[string]any{"lastDetectedTime": "now", "resources": []any{
		map[string]any{"kind": "ConfigMap", "namespace": "ns", "name": "settings", "detectedTime": "now"},
		map[string]any{"kind": "Namespace", "name": "ns", "detectedTime": "now"},
		map[string]any{"kind": "Secret", "name": "earlier", "detectedTime": "then"},
	}}
	for _, tc := range cases {
		tc.Feature["featureID"] = "Resources"
		tc.Feature["driftHistory"] = history
		status["featureSummaries"] = []any{tc.Feature}
		mode := "ContinuousWithDriftDetection"
		if tc.DryRun {
			mode = "DryRun"
		}
		if err := unstructured.SetNestedField(summary.Object, mode, "spec", "clusterProfileSpec", "syncMode"); err != nil {
			t.Fatal(err)
		}
		for _, paused := range []bool{true, false} {
			status["reconciliationSuspended"] = paused
			status["suspensionReason"] = "Profile is paused."
			for _, page := range []*unstructured.Unstructured{profile, cluster} {
				rows := ResultsFor(page, []*unstructured.Unstructured{summary}, map[string]bool{"ns": true}, map[types.UID]*unstructured.Unstructured{profile.GetUID(): profile}, nil).Rows
				found := false
				for _, row := range rows {
					if row.ClusterSummary == nil {
						continue
					}
					found = true
					if strings.Contains(row.Reason, "Redeploy pending") != tc.Queued ||
						tc.Queued && !strings.HasPrefix(row.Reason, "Last changed on the cluster: ConfigMap ns/settings and 1 more. Redeploy pending.") ||
						row.State == "Paused" && !strings.HasSuffix(row.Reason, "Profile is paused.") {
						t.Fatalf("%v paused=%t: %+v", tc.Feature, paused, row)
					}
				}
				if !found {
					t.Fatal(rows)
				}
			}
		}
	}

	history["truncated"] = true
	status["featureSummaries"] = []any{
		map[string]any{"featureID": "Resources", "status": "Provisioning", "driftHistory": history},
		map[string]any{"featureID": "Helm", "status": "Provisioning", "driftHistory": map[string]any{"lastDetectedTime": "now"}},
	}
	denied := summary.DeepCopy()
	denied.SetNamespace("unread")
	spec := denied.Object["spec"].(map[string]any)
	spec["clusterNamespace"], spec["clusterName"] = "unread", "west"
	rows := ResultsFor(profile, []*unstructured.Unstructured{summary, denied}, map[string]bool{"ns": true}, nil, nil).Rows
	if len(rows) != 3 || rows[2].State != "No access" || rows[2].Target.Namespace != "unread" ||
		rows[2].ClusterSummary != nil || strings.Contains(rows[2].Reason, "settings") {
		t.Fatal(rows)
	}
	if !strings.Contains(rows[0].Reason, "Last changed on the cluster: object not recorded; ConfigMap ns/settings (partial list). Redeploy pending.") {
		t.Fatal(rows)
	}
}

func TestClusterRollups(t *testing.T) {
	p, summary, sc := resultFixture(t)
	sc.SetUID("registration")
	capi := sc.DeepCopy()
	capi.SetUID("api")
	capi.SetKind("Cluster")
	capi.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	foreign := capi.DeepCopy()
	foreign.SetAPIVersion("postgresql.cnpg.io/v1")
	if IsManagedCluster(foreign) || !IsManagedCluster(capi) {
		t.Fatal("wrong cluster identity")
	}
	report := summary.DeepCopy()
	report.Object["spec"].(map[string]any)["clusterType"] = "Capi"
	report.SetAnnotations(map[string]string{"cluster.x-k8s.io/paused": ""})
	pages := []*unstructured.Unstructured{capi, sc}
	summaries := []*unstructured.Unstructured{report, summary}
	profiles := map[types.UID]*unstructured.Unstructured{p.GetUID(): p}
	read := ReadCoverage{"profiles": {"ns": true}, "clusterprofiles": {"": true}}
	loaded := map[string]bool{"ns": true}
	for _, items := range [][]*unstructured.Unstructured{summaries, nil} {
		got := ClusterRollups(pages, items, loaded, profiles, read)
		for _, c := range pages {
			counts, worst := ResultsFor(c, items, loaded, profiles, nil).Rollup()
			r := got[c.GetUID()]
			if !maps.Equal(counts, r.Counts) || worst != r.Worst || len(counts) != 1 {
				t.Fatal(got)
			}
		}
		if items != nil && (got["api"].Worst != "Paused" || got["registration"].Worst != "Delivered" || got["api"].State != "") {
			t.Fatal(got)
		}
		if items == nil && got["api"].Worst != "Pending" {
			t.Fatal(got)
		}
	}
	summary.Object["status"] = map[string]any{"failureMessage": "apply failed"}
	failed := ClusterRollups(pages, summaries, loaded, profiles, read)["registration"]
	row := ResultsFor(sc, summaries, loaded, profiles, nil).Rows[0]
	if failed.Worst != "Failed" || failed.Reason == "" || failed.Reason != row.Reason {
		t.Fatal(failed, row)
	}
	for _, missing := range []string{"profiles", "clusterprofiles"} {
		partial := maps.Clone(read)
		delete(partial, missing)
		got := ClusterRollups(pages, nil, loaded, profiles, partial)["api"]
		if !got.Partial || got.Counts["Pending"] != 1 || got.Worst != "Pending" {
			t.Fatal(got)
		}
	}
	if got := ClusterRollups(pages, nil, nil, profiles, read)["api"]; !got.Partial || got.Worst != "Unavailable" || len(got.Counts) != 0 {
		t.Fatal(got)
	}
	if got := ClusterRollups(pages, nil, loaded, nil, read)["registration"]; got.Worst != "" || len(got.Counts) != 0 {
		t.Fatal(got)
	}
}

func BenchmarkClusterRollups(b *testing.B) {
	p, _, cluster := resultFixture(b)
	var pages []*unstructured.Unstructured
	var targets []any
	for i := range 200 {
		c := cluster.DeepCopy()
		c.SetName(fmt.Sprint("site-", i))
		c.SetUID(types.UID(c.GetName()))
		pages = append(pages, c)
		targets = append(targets, map[string]any{"name": c.GetName(), "namespace": "ns"})
	}
	p.Object["status"] = map[string]any{"matchingClusters": targets}
	profiles := map[types.UID]*unstructured.Unstructured{}
	for i := range 50 {
		profile := p.DeepCopy()
		profile.SetName(fmt.Sprint("policy-", i))
		profile.SetUID(types.UID(profile.GetName()))
		profiles[profile.GetUID()] = profile
	}
	for b.Loop() {
		ClusterRollups(pages, nil, map[string]bool{"ns": true}, profiles, nil)
	}
}

func TestResumePreview(t *testing.T) {
	page, summary, cluster := resultFixture(t)
	page.SetAnnotations(map[string]string{PauseAnnotation: "false"})
	page.Object["spec"] = map[string]any{"syncMode": "Continuous", "helmCharts": []any{map[string]any{"releaseName": "db"}, map[string]any{"releaseName": "ui", "chartVersion": "2"}}}
	summary.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "Continuous", "helmCharts": []any{map[string]any{"releaseName": "db"}, map[string]any{"releaseName": "ui", "chartVersion": "1"}}}
	summary.Object["status"] = map[string]any{"pendingFeatures": []any{
		map[string]any{"featureID": "Helm", "reason": "ConfigurationChanged", "itemsTruncated": true, "items": []any{
			map[string]any{"kind": "HelmChart", "name": "ui", "change": "Changed", "detail": "values changed"},
			map[string]any{"kind": "HelmChart", "name": "db", "change": "Added", "detail": "hidden-holder"}}},
		map[string]any{"featureID": "Resources", "reason": "EvaluationFailed", "message": "error executing template hidden-input"},
	}}
	var summaries []*unstructured.Unstructured
	clusters := map[resourceid.Ref]*unstructured.Unstructured{}
	for _, name := range []string{"east", "north", "held"} {
		if name != "east" {
			status := page.Object["status"].(map[string]any)
			status["matchingClusters"] = append(status["matchingClusters"].([]any), map[string]any{"name": name, "namespace": "ns", "kind": "SveltosCluster"})
		}
		u := summary.DeepCopy()
		u.SetName(name)
		u.Object["spec"].(map[string]any)["clusterName"] = name
		summaries = append(summaries, u)
		c := cluster.DeepCopy()
		c.SetName(name)
		if name == "held" {
			c.Object["spec"] = map[string]any{"paused": true}
		}
		clusters[summaryCluster(u)] = c
	}
	review := func() *ResumePreview {
		return ResultsFor(page, summaries, map[string]bool{"ns": true}, nil, clusters).Resume
	}
	got := review()
	if !slices.Equal(got.ChangedFields, []string{"helmCharts"}) || len(got.Pending) != 3 || !got.Truncated || got.Unreadable != 1 || got.StillPaused != 1 {
		t.Fatalf("%+v", got)
	}
	for _, change := range got.Pending {
		if change.Clusters != 2 || strings.Contains(fmt.Sprint(change), "hidden-") {
			t.Fatal(change)
		}
	}
	page.Object["spec"] = map[string]any{"syncMode": "Continuous", "helmCharts": []any{map[string]any{"releaseName": "db"}, map[string]any{"releaseName": "ui", "chartVersion": "1"}}}
	if identical := review(); len(identical.ChangedFields) != 0 {
		t.Fatal(identical)
	}
	spec := page.Object["spec"].(map[string]any)
	spec["syncMode"] = "DryRun"
	if got := review(); len(got.Pending) != 0 || !slices.Equal(got.ChangedFields, []string{"syncMode"}) {
		t.Fatal(got)
	}
	spec["syncMode"] = "OneTime"
	spec["helmCharts"] = []any{map[string]any{"releaseName": "db"}, map[string]any{"releaseName": "ui", "chartVersion": "3"}}
	for _, u := range summaries {
		u.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)["syncMode"] = "OneTime"
		u.Object["status"].(map[string]any)["featureSummaries"] = []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}}
	}
	if got := review(); len(got.ChangedFields) != 0 || len(got.Pending) != 0 {
		t.Fatal(got)
	}
}

func TestNamespacedResumeComparison(t *testing.T) {
	current := map[string]any{"helmCharts": []any{map[string]any{"releaseNamespace": "apps", "valuesFrom": []any{map[string]any{"name": "values"}}}}}
	page := targetingObject(t, ConfigGroup, "Profile", "team/demo", "{}")
	page.Object["spec"] = current
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	r := newResumeChanges(page)
	summary := targetingObject(t, ConfigGroup, "ClusterSummary", "team/item", `{"spec":{"clusterProfileSpec":{"clusterSelector":{},"helmCharts":[{"releaseNamespace":"apps","valuesFrom":[{"name":"values","namespace":"team"}]}]}}}`)
	r.collect(resourceid.Ref{}, summary)
	r.finish(nil, nil, nil)
	if len(r.ChangedFields)+len(r.Pending) != 0 {
		t.Fatal(r.ResumePreview)
	}
}

func TestResumeRemovals(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{"stopMatchingBehavior":"LeavePolicies","policyRefs":[{"kind":"ConfigMap","name":"new"}]}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	summary := targetingObject(t, ConfigGroup, "ClusterSummary", "lab/demo", `{
 "spec":{"clusterProfileSpec":{
   "helmCharts":[{"releaseName":"store","releaseNamespace":"app"}],
   "policyRefs":[{"kind":"ConfigMap","name":"old","deploymentType":"Local"}],
   "kustomizationRefs":[{"kind":"Secret","name":"bundle"}]
 }},
 "status":{"pendingFeatures":[
   {"featureID":"Helm","items":[{"kind":"HelmChart","name":"store","namespace":"app","change":"Changed"}]},
   {"featureID":"Resources","items":[{"kind":"ConfigMap","name":"old","namespace":"lab","change":"Removed"}]}
 ]}
}`)
	review := newResumeChanges(page)
	review.collect(resourceid.Ref{Namespace: "lab", Name: "a"}, summary)
	review.collect(resourceid.Ref{Namespace: "lab", Name: "c"}, summary)
	other := summary.DeepCopy()
	other.Object["spec"].(map[string]any)["clusterProfileSpec"] = page.Object["spec"]
	other.Object["status"].(map[string]any)["pendingFeatures"] = []any{
		map[string]any{"featureID": "Resources", "items": []any{
			map[string]any{"kind": "ConfigMap", "name": "new", "namespace": "lab", "change": "Changed"},
		}},
	}
	review.collect(resourceid.Ref{Namespace: "lab", Name: "b"}, other)
	review.finish(nil, nil, nil)
	if len(review.Removals) != 3 || !review.Removals[0].Local || len(review.Pending) != 1 || review.Pending[0].Name != "new" || review.Pending[0].Clusters != 1 {
		t.Fatal(review.ResumePreview)
	}
	for _, change := range review.Removals {
		if change.Clusters != 2 || len(change.Targets) != 2 || change.Targets[0].Name != "a" || change.Targets[1].Name != "c" {
			t.Fatal(change)
		}
	}
}

func TestOneTimeResume(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{"syncMode":"OneTime"}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	summary := targetingObject(t, ConfigGroup, "ClusterSummary", "lab/demo", `{
 "spec":{"clusterProfileSpec":{"syncMode":"OneTime",
    "helmCharts":[{"releaseName":"store","releaseNamespace":"app"}],
    "policyRefs":[{"kind":"Secret","name":"bundle"}]}},
 "status":{
   "featureSummaries":[{"featureID":"Helm","status":"Provisioned"},{"featureID":"Resources","status":"Failed"}],
   "pendingFeatures":[{"featureID":"Helm","items":[{"kind":"HelmChart","name":"store","namespace":"app","change":"Changed"}]}]
 }
}`)
	r := newResumeChanges(page)
	r.collect(resourceid.Ref{}, summary)
	r.finish(nil, nil, nil)
	if len(r.Pending) != 1 || len(r.Removals) != 0 {
		t.Fatal(r.ResumePreview)
	}
}

func TestResumeReleaseIdentity(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{"helmCharts":[
  {"releaseNamespace":"apps","releaseName":"catalog","helmChartAction":"Uninstall"}
 ]}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	summary := targetingObject(t, ConfigGroup, "ClusterSummary", "lab/demo", `{
  "spec":{"clusterProfileSpec":{"helmCharts":[{"releaseNamespace":"apps","releaseName":"catalog"}]}},
  "status":{"pendingFeatures":[{"featureID":"Helm","items":[
   {"kind":"HelmChart","namespace":"apps","name":"catalog","change":"Removed"},
   {"kind":"HelmChart","namespace":"apps","name":"archive","change":"Removed"}
  ]}]}
 }`)
	review := newResumeChanges(page)
	for _, name := range []string{"a", "b"} {
		review.collect(resourceid.Ref{Namespace: "lab", Name: name}, summary)
	}
	review.finish(nil, nil, nil)
	if len(review.Pending) != 0 || len(review.Removals) != 2 || review.Removals[0].Clusters != 2 || review.Removals[1].Clusters != 2 {
		t.Fatal(review.ResumePreview)
	}
	page.Object["spec"] = map[string]any{"helmCharts": []any{map[string]any{"releaseName": "{{ .Cluster.metadata.name }}"}}}
	uncertain := newResumeChanges(page)
	uncertain.collect(resourceid.Ref{}, summary)
	uncertain.finish(nil, nil, nil)
	if !uncertain.ComparisonIncomplete || len(uncertain.Removals) != 2 {
		t.Fatal(uncertain.ResumePreview)
	}
	summary.Object["status"] = map[string]any{}
	unreported := newResumeChanges(page)
	unreported.collect(resourceid.Ref{}, summary)
	unreported.finish(nil, nil, nil)
	if !unreported.ComparisonIncomplete || len(unreported.Removals) != 1 || unreported.Removals[0].Name != "catalog" {
		t.Fatal(unreported.ResumePreview)
	}
}

func TestResumeUninstallsReleaseItNeverInstalled(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{"helmCharts":[
  {"releaseNamespace":"apps","releaseName":"legacy","helmChartAction":"Uninstall"},
  {"releaseNamespace":"apps","releaseName":"gone","helmChartAction":"Uninstall"}
 ]}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	summary := targetingObject(t, ConfigGroup, "ClusterSummary", "lab/demo", `{"spec":{"clusterProfileSpec":{"helmCharts":[
  {"releaseNamespace":"apps","releaseName":"gone","helmChartAction":"Uninstall"}
 ]}}}`)
	r := newResumeChanges(page)
	r.collect(resourceid.Ref{Namespace: "lab", Name: "a"}, summary)
	r.finish(nil, nil, nil)
	if len(r.Removals) != 1 || r.Removals[0].Name != "legacy" {
		t.Fatal(r.ResumePreview)
	}
}

func TestResumeUninstallsOnNewClusters(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{"helmCharts":[
  {"releaseNamespace":"apps","releaseName":"legacy","helmChartAction":"Uninstall"},
  {"releaseNamespace":"apps","releaseName":"shop"}
 ]}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	waiting, joining := resourceid.Ref{Namespace: "lab", Name: "a"}, resourceid.Ref{Namespace: "lab", Name: "b"}
	assess := func() *ResumePreview {
		r := newResumeChanges(page)
		r.Joining = []resourceid.Ref{joining}
		r.finish([]Result{{Target: waiting, State: "Pending"}}, nil, summaryCoverage{"": true})
		return r.ResumePreview
	}
	if got := assess(); len(got.Removals) != 1 || got.Removals[0].Name != "legacy" || got.Removals[0].Clusters != 2 {
		t.Fatal(got)
	}
	page.Object["spec"].(map[string]any)["syncMode"] = "DryRun"
	if got := assess(); len(got.Removals) != 0 {
		t.Fatal(got)
	}
}

func TestUneditedTemplatesCompare(t *testing.T) {
	const spec = `
  "policyRefs":[{"kind":"ConfigMap","name":"rules-{{ .Cluster.metadata.name }}"},{"remoteURL":{"url":"https://example.com/rules.yaml"}}],
  "helmCharts":[{"releaseNamespace":"apps","releaseName":"shop-{{ .Cluster.metadata.labels.tier }}"}%s]`
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{`+fmt.Sprintf(spec, "")+`}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	review := func(extra string) *resumeChanges {
		summary := targetingObject(t, ConfigGroup, "ClusterSummary", "lab/demo", `{
  "spec":{"clusterProfileSpec":{`+fmt.Sprintf(spec, extra)+`}},
  "status":{"pendingFeatures":[{"featureID":"Helm","items":[
   {"kind":"HelmChart","namespace":"apps","name":"shop-gold","change":"Added"},
   {"kind":"HelmChart","namespace":"apps","name":"shop-silver","change":"Removed"}
  ]}]}}`)
		r := newResumeChanges(page)
		r.collect(resourceid.Ref{Namespace: "lab", Name: "a"}, summary)
		r.finish(nil, nil, nil)
		return r
	}
	same := review("")
	if same.ComparisonIncomplete || len(same.Pending) != 1 || same.Pending[0].Name != "shop-gold" || len(same.Removals) != 1 || same.Removals[0].Name != "shop-silver" {
		t.Fatal(same.ResumePreview)
	}
	dropped := review(`,{"releaseNamespace":"apps","releaseName":"cache"}`)
	if dropped.ComparisonIncomplete || len(dropped.Removals) != 2 || dropped.Removals[0].Name != "cache" {
		t.Fatal(dropped.ResumePreview)
	}
}

func TestResumeCountsOmittedRemovalsApart(t *testing.T) {
	r := newResumeChanges(func() *unstructured.Unstructured {
		page := targetingObject(t, ConfigGroup, "ClusterProfile", "demo", `{"spec":{}}`)
		page.SetAnnotations(map[string]string{PauseAnnotation: ""})
		return page
	}())
	for i := range previewLimit + 5 {
		for cluster := range removalTargetsLimit + 2 {
			r.remove(sourceKey{kind: "HelmChart", namespace: "apps", name: fmt.Sprint(i)}, resourceid.Ref{Namespace: "lab", Name: fmt.Sprint(cluster)})
		}
	}
	r.add(PendingChange{FeatureID: "Resources"}, resourceid.Ref{})
	r.finish(nil, nil, nil)
	if len(r.Removals) != previewLimit || r.OmittedRemovals != 5 || r.OmittedChanges != 1 {
		t.Fatal(len(r.Removals), r.OmittedRemovals, r.OmittedChanges)
	}
	if first := r.Removals[0]; first.Clusters != removalTargetsLimit+2 || len(first.Targets) != removalTargetsLimit {
		t.Fatal(first)
	}
}

func TestDeliveryBlockers(t *testing.T) {
	const holder = "The Sveltos profile currently deploying this resource is ClusterProfile infra;"
	const missing = "ClusterProfile infra is a dependency. The ClusterSummary instance for this profile/cluster was not found"
	const pending = "ClusterProfile infra is a dependency and it is not fully deployed yet"
	const manager = "ClusterSummary infra-east managing it"
	for _, tc := range []struct {
		name, dependency, failure, conflict string
		wantProfile, wantSummary            bool
	}{
		{"waiting", pending, "", "", true, true},
		{"missing", missing, "", "", true, false},
		{"appeared", missing, "", "", true, false},
		{"template", "", "missing input", manager, false, false},
		{"local mixed", "", holder, manager, true, true},
		{"dependent", "infra-east still depends on this profile and has not been removed yet", "", "", false, false},
		{"transition", "ClusterProfile infra is replacing this profile on this cluster but has not deployed yet", "", "", false, false},
		{"resource", "", holder, "", true, true},
		{"feature", "", "A conflict was detected while deploying resource Service:apps/web. " + holder + "\nThis resource is currently deployed because of ConfigMap ns/web.", "", true, true},
		{"chart", "", "", manager, true, true},
		{"both", "", "cannot manage chart apps/web. " + manager + ".\n", manager, true, true},
		{"unrelated", "", "missing input", manager, true, true},
		{"stale", "", "missing input", manager, false, false},
		{"saved only", "", "", manager, false, false},
		{"local", "", holder, "", true, false},
		{"local profile", "", "The Sveltos profile currently deploying this resource is Profile infra;", "", false, false},
		{"owners", "", "The Sveltos profile currently deploying this resource is Set test;ClusterProfile infra;ClusterProfile shared;", "", true, true},
		{"multiple", "", "Service:ns/web. " + holder + "\nService:ns/api. The Sveltos profile currently deploying this resource is ClusterProfile shared;", "", true, true},
		{"failure", "", "cannot manage chart apps/web. " + manager + ".", "", true, true},
		{"unknown", "", "", "Currently managed by another ClusterProfile", false, false},
		{"no access", pending, "", "", false, false},
		{"hidden holder", "", "", manager, false, false},
		{"wrong type", "", "", manager, false, false},
		{"wrong release", "", "", manager, false, false},
		{"old UID", "", "", manager, false, false},
		{"unexpected dependency", pending, "", "", false, false},
		{"duplicate", pending, "", "", true, false},
		{"dry preview", "", "", manager, true, true},
		{"unnamed", "", "", "", false, false},
		{"no summary access", pending, "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, u, _ := resultFixture(t)
			other := page.DeepCopy()
			other.SetName("infra")
			other.SetUID("infra")
			remote := u.DeepCopy()
			remote.SetName("infra-east")
			refs := remote.GetOwnerReferences()
			refs[0].Name, refs[0].UID = "infra", "infra"
			remote.SetOwnerReferences(refs)
			release := map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Managing"}
			remote.Object["status"] = map[string]any{"helmReleaseSummaries": []any{release}}
			if tc.name == "wrong type" {
				remote.Object["spec"].(map[string]any)["clusterType"] = "Capi"
			}
			if tc.name == "wrong release" {
				release["releaseName"] = "other"
			}
			status := map[string]any{"dependencies": tc.dependency}
			if tc.conflict != "" || tc.name == "unnamed" {
				status["helmReleaseSummaries"] = []any{map[string]any{"releaseNamespace": "apps", "releaseName": "web", "status": "Conflict", "conflictMessage": tc.conflict}}
			}
			if tc.failure != "" {
				if tc.name == "resource" {
					status["failureMessage"] = tc.failure
				} else {
					id := "Helm"
					if tc.name == "local mixed" || tc.name == "feature" || tc.name == "unrelated" || tc.name == "multiple" {
						id = "Resources"
					}
					status["featureSummaries"] = []any{map[string]any{"featureID": id, "status": "Failed", "failureMessage": tc.failure}}
				}
			}
			u.Object["status"] = status
			spec := u.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)
			spec["dependsOn"] = []any{"first", "infra"}
			if tc.name == "template" {
				spec["syncMode"] = "Continuous"
				spec["helmCharts"] = []any{map[string]any{"releaseNamespace": "apps", "releaseName": "new"}}
				status["featureSummaries"].([]any)[0].(map[string]any)["status"] = "FailedNonRetriable"
			}
			if tc.name == "unexpected dependency" {
				delete(spec, "dependsOn")
			}
			if tc.name == "old UID" {
				other.SetUID("recreated")
			}
			if strings.HasPrefix(tc.name, "local") {
				spec["policyRefs"] = []any{map[string]any{"deploymentType": "Local"}}
			}
			if tc.name == "dry preview" {
				status["featureSummaries"] = []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "cannot manage chart apps/web. " + manager + "."}}
			}
			if tc.name == "failure" || tc.name == "dry preview" || tc.name == "stale" || tc.name == "saved only" {
				spec["syncMode"] = "DryRun"
			}
			owners := map[types.UID]*unstructured.Unstructured{"new": page, "infra": other}
			if tc.name == "owners" || tc.name == "multiple" {
				shared := other.DeepCopy()
				shared.SetName("shared")
				shared.SetUID("shared")
				owners["shared"] = shared
			}
			if tc.name == "local profile" {
				other.SetKind("Profile")
				other.SetNamespace("ns")
				refs[0].Kind = "Profile"
				remote.SetOwnerReferences(refs)
			}
			if tc.name == "old UID" {
				delete(owners, "infra")
				owners[other.GetUID()] = other
			}
			if tc.name == "no access" || tc.name == "hidden holder" {
				delete(owners, "infra")
			}
			summaries := []*unstructured.Unstructured{u, remote}
			if tc.name == "duplicate" {
				second := remote.DeepCopy()
				second.SetName("extra")
				summaries = append(summaries, second)
			}
			if tc.name == "missing" {
				summaries = summaries[:1]
			}
			rows := ResultsFor(page, summaries, map[string]bool{"ns": tc.name != "no summary access"}, owners, nil).Rows
			if len(rows) != 3 {
				t.Fatal(rows)
			}
			for _, row := range rows {
				if tc.name == "dry preview" && row.ClusterSummary != nil && row.State != "Would conflict" {
					t.Fatal(row)
				}
				if tc.name == "unknown" && row.ClusterSummary != nil && !strings.Contains(row.Reason, tc.conflict) {
					t.Fatal(row)
				}
				if (len(row.Blockers) > 0) != tc.wantProfile && row.Target.Kind == "SveltosCluster" && row.Target.Namespace == "ns" {
					t.Fatal(row)
				}
				if row.ClusterSummary != nil {
					switch tc.name {
					case "both":
						if row.Reason != "cannot manage chart apps/web. "+manager {
							t.Fatal(row)
						}
					case "appeared":
						if row.Reason != missing {
							t.Fatal(row)
						}
					case "local mixed":
						if len(row.Blockers) != 1 {
							t.Fatal(row)
						}
					case "template", "unrelated", "stale":
						if strings.Contains(row.Reason, manager) || !strings.Contains(row.Reason, "missing input") {
							t.Fatal(row)
						}
					case "owners", "multiple":
						if len(row.Blockers) != 2 || row.Blockers[1].Profile.Name != "shared" || row.Blockers[1].ClusterSummary != nil || strings.HasSuffix(row.Reason, ";") || tc.name == "multiple" && strings.Contains(row.Reason, "shared") {
							t.Fatal(row)
						}
					}
				}
				for _, b := range row.Blockers {
					if (tc.name == "owners" || tc.name == "multiple") && b.Profile.Name == "shared" {
						continue
					}
					if !tc.wantProfile || b.Profile.Name != "infra" || (b.ClusterSummary != nil) != tc.wantSummary || b.ClusterSummary != nil && b.ClusterSummary.Name != "infra-east" {
						t.Fatal(row)
					}
				}
			}
		})
	}
}

func TestDepartureRule(t *testing.T) {
	for _, tc := range []struct {
		mode, rule, want string
		deleting         bool
	}{
		{"OneTime", "LeavePolicies", "keep resources that are still in the profile", false},
		{"OneTime", "WithdrawPolicies", "remove installed", false},
		{"Continuous", "LeavePolicies", "keep resources that are still in the profile", true},
		{"Continuous", "WithdrawPolicies", "", true},
		{"Continuous", "default", "remove installed", true},
		{"OneTime", "WithdrawPolicies", "remove installed", true},
		{"DryRun", "LeavePolicies", "", true},
		{"DryRun", "WithdrawPolicies", "LeavePolicies keeps", false},
		{"DryRun", "default", "remove installed resources", false},
		{"Continuous", "LeavePolicies", "", false},
		{"paused", "WithdrawPolicies", "", false},
		{"paused", "WithdrawPolicies", "", true},
	} {
		page, u, _ := resultFixture(t)
		page.Object["status"] = map[string]any{}
		if tc.mode == "paused" {
			page.SetAnnotations(map[string]string{PauseAnnotation: ""})
			tc.mode = "Continuous"
		}
		page.Object["spec"] = map[string]any{"syncMode": tc.mode, "stopMatchingBehavior": "LeavePolicies"}
		u.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": tc.mode, "stopMatchingBehavior": tc.rule}
		if tc.rule == "default" {
			delete(page.Object["spec"].(map[string]any), "stopMatchingBehavior")
			u.Object["spec"].(map[string]any)["clusterProfileSpec"].(map[string]any)["stopMatchingBehavior"] = ""
		}
		if tc.deleting {
			now := metav1.Now()
			u.SetDeletionTimestamp(&now)
			page.SetDeletionTimestamp(&now)
		}
		rows := ResultsFor(page, []*unstructured.Unstructured{u}, map[string]bool{"": true}, map[types.UID]*unstructured.Unstructured{"new": page}, nil).Rows
		if len(rows) != 1 || !rows[0].OutsideMatch || tc.want != "" && !strings.Contains(rows[0].Reason, tc.want) || tc.want == "" && strings.Contains(rows[0].Reason, "Sveltos is set to") {
			t.Errorf("%v: %+v", tc, rows)
		}
	}
}

func TestCleanupDependency(t *testing.T) {
	page, u, cluster := resultFixture(t)
	now := metav1.Now()
	u.SetDeletionTimestamp(&now)
	u.Object["status"] = map[string]any{"dependencies": "top-east still depends on this profile and has not been removed yet"}
	page.Object["status"] = map[string]any{}
	top := page.DeepCopy()
	top.SetName("top")
	top.SetUID("top")
	other := u.DeepCopy()
	other.SetName("top-east")
	other.SetDeletionTimestamp(nil)
	refs := other.GetOwnerReferences()
	refs[0].Name, refs[0].UID = "top", "top"
	other.SetOwnerReferences(refs)
	other.Object["status"] = map[string]any{}
	owners := map[types.UID]*unstructured.Unstructured{"new": page, "top": top}
	for _, target := range []*unstructured.Unstructured{page, cluster} {
		for _, tc := range []struct {
			deps    []string
			visible bool
			link    bool
		}{
			{[]string{"base", "other"}, true, true},
			{[]string{"other"}, true, false},
			{[]string{"base"}, false, false},
		} {
			delete(owners, "top")
			if tc.visible {
				owners["top"] = top
			}
			if err := unstructured.SetNestedStringSlice(other.Object, tc.deps, "spec", "clusterProfileSpec", "dependsOn"); err != nil {
				t.Fatal(err)
			}
			rows := ResultsFor(target, []*unstructured.Unstructured{u, other}, map[string]bool{"ns": true}, owners, nil).Rows
			found := false
			for _, row := range rows {
				if row.ClusterSummary == nil || row.ClusterSummary.Name != u.GetName() {
					continue
				}
				found = true
				if !strings.Contains(row.Reason, "top-east still depends on this profile and has not been removed yet. ") || !strings.Contains(row.Reason, "remove installed") || (len(row.Blockers) == 1) != tc.link || len(row.Blockers) > 1 {
					t.Fatal(row)
				}
				if len(row.Blockers) > 0 && (row.Blockers[0].ClusterSummary == nil || row.Blockers[0].ClusterSummary.Name != "top-east") {
					t.Fatal(row)
				}
			}
			if !found {
				t.Fatal(rows)
			}
		}
	}
}

func TestBlockersNameTheirRelease(t *testing.T) {
	page, u, _ := resultFixture(t)
	owners := map[types.UID]*unstructured.Unstructured{"new": page}
	summaries := []*unstructured.Unstructured{u}
	var releases []any
	for _, h := range []struct{ profile, release string }{{"hidden", "web"}, {"gateway", "api"}} {
		releases = append(releases, map[string]any{"releaseNamespace": "apps", "releaseName": h.release, "status": "Conflict", "conflictMessage": "ClusterSummary " + h.profile + "-east managing it"})
		other := page.DeepCopy()
		other.SetName(h.profile)
		other.SetUID(types.UID(h.profile))
		if h.profile != "hidden" {
			owners[other.GetUID()] = other
		}
		s := u.DeepCopy()
		s.SetName(h.profile + "-east")
		refs := s.GetOwnerReferences()
		refs[0].Name, refs[0].UID = h.profile, types.UID(h.profile)
		s.SetOwnerReferences(refs)
		s.Object["status"] = map[string]any{"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "apps", "releaseName": h.release, "status": "Managing"}}}
		summaries = append(summaries, s)
	}
	resource := "A conflict was detected while deploying resource ClusterRole:/system:edge. The Sveltos profile currently deploying this resource is ClusterProfile shared;"
	shared := page.DeepCopy()
	shared.SetName("shared")
	shared.SetUID("shared")
	owners["shared"] = shared
	u.Object["status"] = map[string]any{"helmReleaseSummaries": releases, "featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": resource}}}
	for _, row := range ResultsFor(page, summaries, map[string]bool{"ns": true}, owners, nil).Rows {
		if row.ClusterSummary == nil {
			continue
		}
		if len(row.Blockers) != 2 || row.Blockers[0].Profile.Name != "gateway" || row.Blockers[0].Object != "Helm release apps/api" ||
			row.Blockers[1].Profile.Name != "shared" || row.Blockers[1].Object != "ClusterRole system:edge" {
			t.Fatalf("%+v", row)
		}
		return
	}
	t.Fatal("no delivery row")
}
