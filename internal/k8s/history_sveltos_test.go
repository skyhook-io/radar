package k8s

import (
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"

	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosTimeline(t *testing.T) {
	foreign := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "openreports.io/v1alpha1", "kind": "ClusterReport", "status": map[string]any{"score": "low"},
	}}
	changed := foreign.DeepCopy()
	changed.Object["status"].(map[string]any)["score"] = "high"
	if ComputeDiff("ClusterReport", foreign, changed) == nil {
		t.Fatal("OpenReports lost its generic status diff")
	}
	for _, other := range []string{"example.org/v1", "config.projectsveltos.io/v1beta1"} {
		a := &unstructured.Unstructured{Object: map[string]any{"apiVersion": other, "kind": "Profile", "status": map[string]any{"revision": "a"}}}
		b := a.DeepCopy()
		b.Object["status"].(map[string]any)["revision"] = "b"
		if got := ComputeDiff("Profile", a, b); (got != nil) != (other == "example.org/v1") {
			t.Fatalf("%s: %+v", other, got)
		}
	}
	for _, tc := range []struct{ kind, old, next, want string }{
		{"ClusterReport", `{"status":{"resourceReports":[{"resource":{"lastAppliedTime":"a"}}]}}`, `{"status":{"resourceReports":[{"resource":{"lastAppliedTime":"b"}}]}}`, ""},
		{"ClusterReport", `{"status":{"resourceReports":[{"message":"private"}]}}`, `{"status":{"resourceReports":[{"message":"private2"}]}}`, "Dry run plan changed"},
		{"ClusterReport", `{"status":{"releaseReports":[{"action":"Delete"},{"action":"Install"}]}}`, `{"status":{"releaseReports":[{"action":"Install"},{"action":"Delete"}]}}`, ""},
		{"ClusterReport", `{}`, `{"status":{"helmResourceReports":[{"action":"Create"}]}}`, "Dry run plan changed"},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Provisioned"}]}}`, `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed"}]}}`, "Delivery"},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed"}]}}`, `{"status":{"featureSummaries":[{"featureID":"Helm","status":"FailedNonRetriable"}]}}`, "non-retriable"},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","consecutiveFailures":2}]}}`, `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Provisioning","failureMessage":"retry","consecutiveFailures":3}]}}`, ""},
		{"ClusterSummary", `{}`, `{"spec":{"clusterProfileSpec":{"helmCharts":[{}]}}}`, "Helm: Not configured→Not reported"},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Removed"}]}}`, `{}`, "Helm: Removed→Not configured"},
		{"Profile", `{"spec":{"extraLabels":{"name":"old-private"},"extraAnnotations":{"host":"old-private"}}}`, `{"spec":{"extraLabels":{"name":"new-private"},"extraAnnotations":{"host":"new-private"}}}`, "extraLabels"},
		{"ClusterSummary", `{"spec":{"clusterProfileSpec":{"tier":1}}}`, `{"spec":{"clusterProfileSpec":{"tier":2}}}`, ""},
		{"ClusterSummary", `{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","failureMessage":"timeout"}]}}`, `{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Helm","status":"Provisioning","failureMessage":"timeout"}]}}`, ""},
		{"Profile", `{"spec":{"kustomizationRefs":[{"values":{"name":"old-private","host":"old-private"}}]}}`, `{"spec":{"kustomizationRefs":[{"values":{"name":"new-private","host":"new-private"}}]}}`, "values"},
		{"SveltosCluster", `{}`, `{"status":{"version":"v1.33.0"}}`, "Not reported→v1.33.0"},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"}]}}`, `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"}]}}`, "1→2 (added b)"},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"}]}}`, `{"status":{"matchingClusters":[{"name":"a"}]}}`, "2 (removed b)→1"},
		{"Profile", `{}`, `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"private"}]}}`, "4 (added a, b, c +1 more)"},
		{"ClusterProfile", `{"spec":{"helmCharts":[{"values":"old-private"}]}}`, `{"spec":{"helmCharts":[{"values":"new-private"}]}}`, "values"},
		{"Profile", `{"status":{"matchingClusters":[]}}`, `{"status":{"reconciliationSuspended":true,"suspensionReason":"Profile is paused"},"metadata":{"annotations":{"profile.projectsveltos.io/paused":""}}}`, "Paused"},
		{"SveltosCluster", `{"status":{"version":"v1.32.0"}}`, `{"status":{"version":"v1.33.0"}}`, "v1.33.0"},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"}]}}`, `{"status":{"matchingClusters":[{"name":"b"},{"name":"a"}]}}`, ""},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"}]}}`, `{"status":{"matchingClusters":[{"name":"b"}]}}`, "1 (removed a)→1 (added b)"},
		{"SveltosCluster", `{"status":{"ready":true}}`, `{"status":{"connectionStatus":"Down"}}`, "Connected→Down"},
	} {
		parse := func(data string, gen int64) *unstructured.Unstructured {
			u := &unstructured.Unstructured{}
			if err := json.Unmarshal([]byte(data), &u.Object); err != nil {
				t.Fatal(err)
			}

			u.SetKind(tc.kind)
			u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
			if tc.kind == "SveltosCluster" {
				u.SetAPIVersion(sveltos.ClusterGroup + "/v1beta1")
			}
			u.SetGeneration(gen)
			return u
		}
		a, b := parse(tc.old, 1), parse(tc.next, 2)
		diff, ok := timelineUpdateDiff(tc.kind, a, b, nil, false)
		if ok != (tc.want != "") || ok && (!strings.Contains(diff.Summary, tc.want) || strings.Contains(fmt.Sprint(diff), "private")) {
			t.Errorf("%s: %+v want %s", tc.kind, diff, tc.want)
		}
	}
}

func TestSummaryDriftTime(t *testing.T) {
	summary := func(when, state, resources string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(fmt.Sprintf(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterSummary","status":{"featureSummaries":[{"featureID":"Resources","status":"%s","driftHistory":{"lastDetectedTime":"%s","resources":[%s]}}]}}`, state, when, resources))); err != nil {
			t.Fatal(err)
		}
		return u
	}
	const latest = `{"kind":"ConfigMap","namespace":"ns","name":"settings","detectedTime":"now"}`
	const older = `{"kind":"Secret","name":"old","detectedTime":"then"}`
	next := summary("now", "Provisioning", latest+","+older)
	for _, state := range []string{"Provisioning", "Provisioned"} {
		fields, notes := diffSveltos(summary("then", state, older), next)
		if len(fields) == 0 || len(notes) == 0 {
			t.Fatal(fields, notes)
		}
		last := fields[len(fields)-1]
		if last.OldValue != "then" || last.NewValue != "now" || notes[len(notes)-1] != "Changed on the cluster: ConfigMap ns/settings" || (len(fields) > 1) != (state == "Provisioned") {
			t.Fatal(fields, notes)
		}
	}
	for _, resources := range []string{latest, older + "," + latest, ""} {
		if diff := ComputeDiff("ClusterSummary", next, summary("now", "Provisioning", resources)); diff != nil {
			t.Fatal(diff)
		}
	}

	never := summary("", "Provisioned", "")
	if fields, notes := diffSveltos(never, summary("now", "Provisioning", "")); fields[len(fields)-1].OldValue != nil || notes[len(notes)-1] != "Changed on the cluster: Resources (object not recorded)" {
		t.Fatal(fields, notes)
	}

	var objects []string
	for _, name := range []string{"one", "two", "three", "four"} {
		objects = append(objects, strings.Replace(latest, "settings", name, 1))
	}
	partial := summary("now", "Provisioning", strings.Join(objects, ","))
	features, _, _ := unstructured.NestedSlice(partial.Object, "status", "featureSummaries")
	feature := features[0].(map[string]any)
	feature["driftHistory"].(map[string]any)["truncated"] = true
	partial.Object["status"] = map[string]any{"featureSummaries": features}
	_, notes := diffSveltos(summary("then", "Provisioning", older), partial)
	if len(notes) != 1 || !strings.HasSuffix(notes[0], "(partial list)") || strings.Contains(notes[0], "more") {
		t.Fatal(notes)
	}
}
