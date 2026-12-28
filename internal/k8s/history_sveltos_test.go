package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"

	"github.com/skyhook-io/radar/internal/timeline"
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
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Removing"}]}}`, `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Removing"},{"featureID":"Resources","status":"Removing"}]}}`, ""},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Removed"}]}}`, `{}`, "Helm: Removed→Not configured"},
		{"Profile", `{"spec":{"extraLabels":{"name":"old-private"},"extraAnnotations":{"host":"old-private"}}}`, `{"spec":{"extraLabels":{"name":"new-private"},"extraAnnotations":{"host":"new-private"}}}`, "extraLabels"},
		{"Profile", `{"metadata":{"labels":{"projectsveltos.io/serviceaccount-namespace":"team","projectsveltos.io/serviceaccount-name":"deployer"}}}`, `{"metadata":{"labels":{"projectsveltos.io/serviceaccount-namespace":"team"}}}`, "Label projectsveltos.io/serviceaccount-name=deployer removed"},
		{"ClusterProfile", `{"metadata":{"labels":{"projectsveltos.io/serviceaccount-name":"deployer"}}}`, `{"metadata":{"labels":{"projectsveltos.io/serviceaccount-name":"admin"}}}`, "Label projectsveltos.io/serviceaccount-name: deployer→admin"},
		{"Profile", `{"metadata":{"labels":{"team":"old"}}}`, `{"metadata":{"labels":{"team":"new"}}}`, ""},
		{"Profile", `{"spec":{"tier":100}}`, `{"spec":{"tier":90}}`, "Tier: 100→90"},
		{"ClusterSummary", `{"spec":{"clusterProfileSpec":{"tier":1}}}`, `{"spec":{"clusterProfileSpec":{"tier":2}}}`, ""},
		{"ClusterSummary", `{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","failureMessage":"timeout"}]}}`, `{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Helm","status":"Provisioning","failureMessage":"timeout"}]}}`, ""},
		{"Profile", `{"spec":{"kustomizationRefs":[{"values":{"name":"old-private","host":"old-private"}}]}}`, `{"spec":{"kustomizationRefs":[{"values":{"name":"new-private","host":"new-private"}}]}}`, "values"},
		{"ClusterSummary", `{"spec":{"clusterProfileSpec":{"helmCharts":[{"releaseNamespace":"test","releaseName":"api","chartVersion":"1.2.0"}]}}}`, `{"spec":{"clusterProfileSpec":{"helmCharts":[{"releaseNamespace":"test","releaseName":"api","chartVersion":"1.3.0"}]}}}`, "Requested Helm version for test/api: 1.2.0→1.3.0"},
		{"ClusterProfile", `{"spec":{"helmCharts":[{"releaseNamespace":"test","releaseName":"api","chartVersion":"1.2.0"}]}}`, `{"spec":{"helmCharts":[{"releaseNamespace":"test","releaseName":"api","chartVersion":"1.3.0"}]}}`, "Requested Helm version for test/api: 1.2.0→1.3.0"},
		{"ClusterSummary", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","consecutiveFailures":2,"failureMessage":"private"}]}}`, `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","consecutiveFailures":3,"lastAppliedTime":"2026-01-01T00:00:00Z","hash":"private","failureMessage":"private retry"}],"nextReconcileTime":"2026-01-02T00:00:00Z"}}`, ""},
		{"Profile", `{}`, `{"status":{"updatingClusters":{"hash":"private"}}}`, ""},
		{"SveltosCluster", `{"metadata":{"labels":{"team":"old"}}}`, `{"metadata":{"labels":{"team":"new"}}}`, "Label team"},
		{"SveltosCluster", `{"metadata":{"labels":{"team":"old"}}}`, `{"metadata":{}}`, "Label team=old removed"},
		{"SveltosCluster", `{"metadata":{}}`, `{"metadata":{"labels":{"team":"new"}}}`, "Label team=new added"},
		{"Profile", `{"status":{"updatingClusters":{"clusters":[{"name":"east"}]}}}`, `{"status":{"updatedClusters":{"clusters":[{"name":"east"}]},"updatingClusters":{"clusters":[{"name":"west"},{"name":"north"},{"name":"south"},{"name":"zulu"}]}}}`, "Updated: 0→1 (added east)"},
		{"ClusterSummary", `{"status":{"reconciliationSuspended":true}}`, `{"status":{"reconciliationSuspended":true,"pendingFeatures":[{"featureID":"Helm","message":"private","items":[{"kind":"HelmChart","namespace":"apps","name":"shop","change":"Changed","detail":"private"}]}]}}`, "HelmChart apps/shop changed"},
		{"ClusterSummary", `{}`, `{"status":{"dependencies":"Profile network is a dependency and it is not fully deployed yet"}}`, "Profile network"},
		{"ClusterSummary", `{}`, `{"metadata":{"deletionTimestamp":"2026-03-01T00:00:00Z"},"status":{"dependencies":"backend still depends on this profile and has not been removed yet"}}`, "backend to be removed"},
		{"SveltosCluster", `{}`, `{"status":{"version":"v1.33.0"}}`, "Not reported→v1.33.0"},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"}]}}`, `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"}]}}`, "1→2 (added b)"},
		{"Profile", `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"}]}}`, `{"status":{"matchingClusters":[{"name":"a"}]}}`, "2 (removed b)→1"},
		{"Profile", `{}`, `{"status":{"matchingClusters":[{"name":"a"},{"name":"b"},{"name":"c"},{"name":"private"}]}}`, "4 (added a, b, c +1 more)"},
		{"ClusterProfile", `{"spec":{"helmCharts":[{"values":"old-private"}]}}`, `{"spec":{"helmCharts":[{"values":"new-private"}]}}`, "values"},
		{"Profile", `{"metadata":{"annotations":{"profile.projectsveltos.io/redeploy":"private"}}}`, `{"metadata":{"annotations":{"profile.projectsveltos.io/redeploy":"private2"}}}`, "Redeploy requested"},
		{"ClusterSummary", `{}`, `{"metadata":{"annotations":{"profile.projectsveltos.io/redeploy":""}}}`, ""},
		{"ClusterSummary", `{"metadata":{"annotations":{"profile.projectsveltos.io/redeploy":"private"}}}`, `{}`, "Redeploy requested"},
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

func TestSveltosSummaryStates(t *testing.T) {
	for _, tc := range []struct {
		body string
		want timeline.HealthState
	}{
		{`{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"failureMessage":"render failed"}}`, timeline.HealthDegraded},
		{`{"metadata":{"deletionTimestamp":"2026-01-01T00:00:00Z"},"status":{"failureMessage":"cleanup failed"}}`, timeline.HealthUnhealthy},
		{`{"status":{"reconciliationSuspended":true}}`, timeline.HealthNeutral},
	} {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(tc.body), &u.Object); err != nil {
			t.Fatal(err)
		}
		u.SetKind("ClusterSummary")
		u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
		if got := classifyTimelineHealth(u.GetKind(), u, time.Now()); got != tc.want {
			t.Fatalf("%s: %s", tc.body, got)
		}
	}
}

func TestSveltosRequestedVersion(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 20}); err != nil {
		t.Fatal(err)
	}
	state := newConnectionCache()
	state.initialSyncComplete.Store(true)
	chart := map[string]any{"releaseName": "shop", "chartVersion": "1"}
	other := map[string]any{"releaseName": "other", "chartVersion": "3"}
	profile := map[string]any{"helmCharts": []any{chart, other}}
	status := map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}}}
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"clusterProfileSpec": profile}, "status": status}}
	u.SetKind("ClusterSummary")
	u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
	u.SetName("shop")
	u.SetNamespace("team")
	u.SetUID("uid")
	u.SetResourceVersion("1")
	u.SetCreationTimestamp(metav1.Now())
	record := func(op string, oldObj, newObj any) {
		state.recordToTimelineStore(timeline.CaptureStore(), ActiveClusterContext(), u.GetKind(), "team", "shop", "uid", op, oldObj, newObj, nil, false)
	}
	record("add", nil, u.DeepCopy())
	old := u.DeepCopy()
	profile["helmCharts"] = []any{other, chart}
	other["chartVersion"] = "4"
	chart["chartVersion"] = "2"
	u.SetResourceVersion("2")
	record("update", old, u.DeepCopy())
	rows, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{Kinds: []string{"ClusterSummary"}, IncludeManaged: true})
	if err != nil || len(rows) != 2 {
		t.Fatalf("%+v %v", rows, err)
	}
	for _, e := range rows {
		if e.EventType == timeline.EventTypeAdd {
			continue
		}
		if e.HealthState != timeline.HealthNeutral || e.Diff == nil || len(e.Diff.Fields) != 2 || e.Diff.Summary != "Requested Helm version for other: 3→4, Requested Helm version for shop: 1→2" || e.Diff.Fields[1].Path != "spec.clusterProfileSpec.helmCharts[1].chartVersion" {
			t.Fatalf("%+v", e)
		}
	}
	old.Object["spec"] = old.Object["spec"].(map[string]any)["clusterProfileSpec"]
	u.Object["spec"] = profile
	for _, kind := range []string{"ClusterProfile", "Profile"} {
		old.SetKind(kind)
		u.SetKind(kind)
		if d := ComputeDiff(kind, old, u); d == nil || !strings.Contains(d.Summary, "Requested Helm version for shop: 1→2") {
			t.Fatal(d)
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

func TestSveltosLargeRollout(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetKind("ClusterProfile")
	u.Object["status"] = map[string]any{"matchingClusters": []any{}}
	u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
	var targets []any
	for i := range 500 {
		targets = append(targets, map[string]any{"kind": "Cluster", "namespace": "team", "name": fmt.Sprintf("edge-%03d", i)})
	}
	v := u.DeepCopy()
	v.Object["status"] = map[string]any{"matchingClusters": []any{}, "updatingClusters": map[string]any{"clusters": targets, "hash": "private"}}
	diff := ComputeDiff("ClusterProfile", u, v)
	if diff == nil || len(diff.Fields) != 1 || !strings.Contains(diff.Summary, "edge-002 +497 more") || len(fmt.Sprint(diff.Fields)) > 200 {
		t.Fatal(diff)
	}
	if got := ComputeDiff("ClusterProfile", v, u); got != nil {
		t.Fatalf("clearing rollout slots doesn't prove delivery: %+v", got)
	}
}

func TestSveltosPullRegistrationHealth(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(sveltos.ClusterGroup + "/v1beta1")
	u.SetKind("SveltosCluster")
	u.Object["spec"] = map[string]any{"pullMode": true}
	if got := classifyTimelineHealth(u.GetKind(), u, time.Now()); got != timeline.HealthUnknown {
		t.Fatal(got)
	}
}

func TestSveltosPauseHealth(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
	u.SetKind("Profile")
	u.SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	if got := classifyTimelineHealth("Profile", u, time.Now()); got != timeline.HealthNeutral {
		t.Fatal(got)
	}
}

func TestSveltosSetupHistory(t *testing.T) {
	ref := map[string]any{"kind": "SveltosCluster", "apiVersion": sveltos.ClusterGroup + "/v1beta1", "namespace": "team", "name": "west"}
	u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"matchingClusters": []any{ref}}}}
	u.SetKind("Profile")
	u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
	v := u.DeepCopy()
	failure := map[string]any{"clusterRef": ref}
	v.Object["status"].(map[string]any)["failedClusters"] = []any{failure}
	for _, message := range []string{"ClusterSummary team/shop being deleted", `Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "shop": the object has been modified; please apply your changes to the latest version and try again`} {
		failure["failureMessage"] = message
		if sveltos.ObjectFinding(v) != nil || classifyTimelineHealth("Profile", v, time.Now()) == timeline.HealthUnhealthy || ComputeDiff("Profile", u, v) != nil || ComputeDiff("Profile", v, u) != nil {
			t.Fatal(message)
		}
	}
	failure["failureMessage"] = "private"
	if d := ComputeDiff("Profile", u, v); d == nil || !strings.Contains(d.Summary, "team/west") || strings.Contains(fmt.Sprint(d), "private") || classifyTimelineHealth("Profile", v, time.Now()) != timeline.HealthUnhealthy {
		t.Fatal(d)
	}
	retry := v.DeepCopy()
	failure["failureMessage"] = "retry"
	if d := ComputeDiff("Profile", v, retry); d != nil {
		t.Fatal(d)
	}
	for key, value := range map[string]string{"apiVersion": "other.example/v1", "namespace": "elsewhere", "kind": "Cluster", "name": "another"} {
		stale := v.DeepCopy()
		matching := stale.Object["status"].(map[string]any)["matchingClusters"].([]any)[0].(map[string]any)
		matching[key] = value
		if sveltos.ObjectFinding(stale) != nil || len(sveltos.FailedTargets(stale)) != 0 {
			t.Fatal(key)
		}
	}
	many := v.DeepCopy()
	status := many.Object["status"].(map[string]any)
	for _, name := range []string{"aaa", "bbb", "ccc"} {
		other := map[string]any{"kind": "SveltosCluster", "apiVersion": sveltos.ClusterGroup + "/v1beta1", "namespace": "team", "name": name}
		status["matchingClusters"] = append(status["matchingClusters"].([]any), other)
		status["failedClusters"] = append(status["failedClusters"].([]any), map[string]any{"clusterRef": other, "failureMessage": "other error"})
	}
	if got := sveltos.ObjectFinding(many); got == nil || !strings.Contains(got.Cause, "+1 more") || !strings.Contains(got.Message, "retry") || strings.Contains(got.Message, "other error") {
		t.Fatal(got)
	}
	synctest.Test(t, func(t *testing.T) {
		timeline.ResetStore()
		t.Cleanup(timeline.ResetStore)
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 50}); err != nil {
			t.Fatal(err)
		}
		cache := newConnectionCache()
		cache.initialSyncComplete.Store(true)
		record := func(name string, i int, before, after *unstructured.Unstructured) {
			next := after.DeepCopy()
			next.SetResourceVersion(fmt.Sprint(i))
			cache.recordToTimelineStore(timeline.CaptureStore(), "test", "Profile", "team", name, name, "update", before, next, nil, false)
		}
		for i := range 29 {
			before, after := u, v
			if i%2 == 1 {
				before, after = after, before
			}
			record("refused", i, before, after)
			record("resolved", i, after, before)
			time.Sleep(2 * time.Second)
		}
		check := func(count int, failed string) {
			t.Helper()
			synctest.Wait()
			for _, name := range []string{"refused", "resolved"} {
				rows, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{Kinds: []string{"Profile"}, Names: []string{name}})
				if err != nil || len(rows) != count || (rows[0].HealthState == timeline.HealthUnhealthy) != (name == failed) {
					t.Fatalf("%s: %+v %v", name, rows, err)
				}
			}
		}
		record("interrupted", 1, u, v)
		record("interrupted", 2, v, u)
		record("interrupted", 3, u, v)
		edit := v.DeepCopy()
		edit.SetAnnotations(map[string]string{sveltos.RedeployAnnotation: "private"})
		record("interrupted", 4, v, edit)
		check(2, "resolved")
		time.Sleep(3 * time.Second)
		check(3, "refused")
		rows, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{Names: []string{"interrupted"}})
		if err != nil || len(rows) != 4 || rows[0].Diff.Summary != "Redeploy requested" || rows[1].HealthState != timeline.HealthUnhealthy {
			t.Fatalf("edit during retries: %+v %v", rows, err)
		}
	})
}

func TestSveltosReportHealth(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetKind("ClusterReport")
	u.SetAPIVersion(sveltos.ConfigGroup + "/v1beta1")
	if classifyTimelineHealth(u.GetKind(), u, time.Now()) != timeline.HealthUnknown {
		t.Fatal("empty report")
	}
	for _, field := range reportFields {
		row := map[string]any{"action": "Conflict"}
		u.Object["status"] = map[string]any{field: []any{row}}
		if classifyTimelineHealth(u.GetKind(), u, time.Now()) != timeline.HealthDegraded {
			t.Fatal(field)
		}
		row["action"] = "Error"
		if classifyTimelineHealth(u.GetKind(), u, time.Now()) != timeline.HealthUnhealthy {
			t.Fatal(field)
		}
		row["action"] = "Install"
		if classifyTimelineHealth(u.GetKind(), u, time.Now()) != timeline.HealthNeutral {
			t.Fatal(field)
		}
	}
}
