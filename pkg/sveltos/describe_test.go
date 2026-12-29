package sveltos

import (
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
)

func TestFeatureStates(t *testing.T) {
	data, err := os.ReadFile("testdata/features.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Summary map[string]any `json:"summary"`
		Feature map[string]any `json:"feature"`
		DryRun  bool           `json:"dryRun"`
		Want    string         `json:"want"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Summary != nil {
			facts := DescribeObject(&unstructured.Unstructured{Object: c.Summary})
			if facts == nil || facts.Features["Helm"] != c.Want || facts.Features["Resources"] != "Provisioned" || facts.State != "Not reported" {
				t.Errorf("partial status: %+v", facts)
			}
			continue
		}
		if got := featureStatus(c.Feature, c.DryRun); got != c.Want {
			t.Errorf("%v dryRun=%v: %s, want %s", c.Feature, c.DryRun, got, c.Want)
		}
	}
}

func TestDescribeObject(t *testing.T) {
	for _, tc := range []struct{ kind, fields, want string }{
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Resources","status":"Provisioned"}]}`, "Delivered"},
		{"ClusterSummary", `"spec":{"clusterProfileSpec":{"helmCharts":[{}]}},"status":{"featureSummaries":[{"featureID":"Resources","status":"Provisioned"}]}`, "Not reported"},
		{"ClusterSummary", `"status":{"dependencies":"Waiting for network"}`, "Blocked"},
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Resources","status":"Failed","failureMessage":"The Sveltos profile currently deploying this resource is Profile base;"}]}`, "In conflict"},
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Helm","status":"FailedNonRetriable","failureMessage":"cannot manage chart ns/app. ClusterSummary other managing it."}],"helmReleaseSummaries":[{"releaseNamespace":"ns","releaseName":"app","status":"Conflict","conflictMessage":"ClusterSummary other managing it"}]}`, "In conflict"},
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Helm","status":"FailedNonRetriable","failureMessage":"cannot manage chart ns/app. ClusterSummary other managing it.\n\n cannot manage chart ns/next."}],"helmReleaseSummaries":[{"releaseNamespace":"ns","releaseName":"next","status":"Conflict"},{"releaseNamespace":"ns","releaseName":"app","status":"Conflict","conflictMessage":"ClusterSummary other managing it"}]}`, "In conflict"},
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","failureMessage":"chart missing"}],"helmReleaseSummaries":[{"status":"Conflict"}]}`, "Failed"},
		{"ClusterSummary", `"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Resources","status":"Failed","failureMessage":"mode is DryRun. Nothing is reconciled"}]}`, "Dry run"},
		{"ClusterSummary", `"status":{"featureSummaries":[{"featureID":"Resources","status":"Provisioning","consecutiveFailures":2,"failureMessage":"missing"}]}`, "Failed"},
		{"ClusterSummary", `"status":{"reconciliationSuspended":true,"featureSummaries":[{"featureID":"Resources","status":"Provisioned"}]}`, "Paused"},
		{"Profile", `"metadata":{"annotations":{"profile.projectsveltos.io/paused":""}}`, "Pause requested"},
		{"ClusterProfile", `"status":{"reconciliationSuspended":true,"suspensionReason":"ClusterProfile is paused"}`, "Resume requested"},
		{"Profile", `"status":{"reconciliationSuspended":true,"suspensionReason":"maintenance"}`, "Suspended"},
		{"Profile", `"spec":{}`, "Not reported"},
		{"ClusterSummary", `"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":{"featureSummaries":[{"featureID":"Helm"}]}`, "Not reported"},
		{"ClusterSummary", `"status":{"reconciliationSuspended":true,"pendingFeatures":[{"featureID":"Helm","reason":"pending"}]}`, "Paused"},
		{"SveltosCluster", `"status":{"ready":true,"connectionStatus":"Down"}`, "Down"},
		{"SveltosCluster", `"status":{"failureMessage":"timeout"}`, "Not ready"},
		{"SveltosCluster", `"status":{"connectionStatus":"Healthy"}`, "Not reported"},
		{"SveltosCluster", `"status":{"ready":true}`, "Connected"},
	} {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte("{"+tc.fields+"}"), &u.Object); err != nil {
			t.Fatal(err)
		}
		u.SetKind(tc.kind)
		u.SetAPIVersion(ConfigGroup + "/v1beta1")
		if tc.kind == "SveltosCluster" {
			u.SetAPIVersion(ClusterGroup + "/v1beta1")
		}
		if got := DescribeObject(u); got == nil || got.State != tc.want {
			t.Errorf("%s %s: %+v, want %s", tc.kind, tc.fields, got, tc.want)
		}
	}
}

func TestSummaryResume(t *testing.T) {
	status := map[string]any{
		"reconciliationSuspended": true,
		"featureSummaries":        []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
		"pendingFeatures":         []any{map[string]any{"featureID": "Helm", "message": "Awaiting approval"}},
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary", "status": status,
	}}
	if got := DescribeObject(u); !got.Paused || got.State != "Paused" {
		t.Fatalf("paused: %+v", got)
	}
	delete(status, "reconciliationSuspended")
	if got := DescribeObject(u); got.Paused || got.State != "Delivered" {
		t.Fatalf("resumed: %+v", got)
	}
}

func TestPausedFailure(t *testing.T) {
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(`{"apiVersion":"config.projectsveltos.io/v1beta1","kind":"ClusterSummary","status":{"reconciliationSuspended":true,"featureSummaries":[{"featureID":"Helm","status":"Failed"}]}}`), &u.Object); err != nil {
		t.Fatal(err)
	}
	if facts := DescribeObject(u); !facts.Paused || facts.State != "Failed" {
		t.Fatalf("%+v", facts)
	}
}

func TestSummaryDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct{ status, state, reason string }{
		{`{"dependencies":"Waiting for storage"}`, "Blocked", "Waiting for storage"},
		{`{"reconciliationSuspended":true,"suspensionReason":"maintenance"}`, "Paused", "maintenance"},
		{`{"featureSummaries":[{"featureID":"Helm","status":"Failed","failureMessage":"invalid chart"}]}`, "Dry run failed", "Helm: invalid chart"},
	} {
		u := targetingObject(t, ConfigGroup, "ClusterSummary", "app", `{"spec":{"clusterProfileSpec":{"syncMode":"DryRun"}},"status":`+tc.status+`}`)
		state, reason := DescribeObject(u).SummaryResult(u)
		if state != tc.state || reason != tc.reason {
			t.Errorf("%s: %s %s", tc.status, state, reason)
		}
	}
	u := targetingObject(t, ConfigGroup, "ClusterSummary", "app", `{}`)
	conflict := targetingObject(t, ConfigGroup, "ClusterSummary", "rival", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"FailedNonRetriable","failureMessage":"cannot manage chart app/app. ClusterSummary base owns it."}],"helmReleaseSummaries":[{"releaseNamespace":"app","releaseName":"app","status":"Conflict","conflictMessage":"ClusterSummary base owns it"}]}}`)
	_, headline := DescribeObject(conflict).SummaryResult(conflict)
	detail := Result{Reason: headline}
	detail.ExplainFailures(conflict)
	long := targetingObject(t, ConfigGroup, "ClusterSummary", "app", `{"status":{"featureSummaries":[{"featureID":"Helm","status":"Failed","failureMessage":"`+strings.Repeat("x", 500)+`"}]}}`)
	_, reason := DescribeObject(long).SummaryResult(long)
	result := Result{Reason: reason}
	result.ExplainFailures(long)
	if !strings.HasSuffix(reason, "…") || result.Reason != "" || len(result.Failures) != 1 {
		t.Fatal(reason, result)
	}
	if headline == "" || detail.Reason != "" || len(detail.Failures) != 1 || !strings.Contains(detail.Failures[0].Message, headline) {
		t.Fatal(headline, detail)
	}
	releases := []any{}
	for range 50 {
		releases = append(releases, map[string]any{"status": "Conflict", "releaseName": "app"})
	}
	u.Object["status"] = map[string]any{"helmReleaseSummaries": releases}
	row := Result{}
	row.ExplainFailures(u)
	if len(row.Conflicts) != 10 || row.ConflictsOmitted != 40 {
		t.Fatal(row)
	}
}
