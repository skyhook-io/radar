package sveltos

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSveltosVerdicts(t *testing.T) {
	for _, tc := range []struct {
		kind, status, reason string
		critical             bool
	}{
		{"ClusterSummary", `{"helmReleaseSummaries":[{"failureMessage":"invalid chart"}]}`, "SveltosDeliveryFailed", false},
		{"ClusterSummary", `{"featureSummaries":[{"featureID":"Helm","status":"FailedNonRetriable","failureMessage":"cannot manage chart ns/shop. ClusterSummary second managing it."}],"helmReleaseSummaries":[{"status":"Conflict","releaseNamespace":"ns","releaseName":"shop","conflictMessage":"ClusterSummary second managing it"}]}`, "SveltosDeliveryConflict", false},
		{"ClusterSummary", `{"featureSummaries":[{"featureID":"Resources","status":"Failed","failureMessage":"A conflict was detected while deploying resource ConfigMap:apps/shop. The Sveltos profile currently deploying this resource is ClusterProfile second;\n"}]}`, "SveltosDeliveryConflict", false},
		{"ClusterSummary", `{"failureMessage":"failed","reconciliationSuspended":true}`, "", false},
		{"ClusterSummary", `{"dependencies":"Waiting for network"}`, "", false},
		{"SveltosCluster", `{"ready":true,"connectionStatus":"Down"}`, "SveltosClusterDown", true},
		{"SveltosCluster", `{"ready":false}`, "", false},
	} {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(`{"kind":"` + tc.kind + `","status":` + tc.status + `}`)); err != nil {
			t.Fatal(err)
		}
		u.SetAPIVersion(ConfigGroup + "/v1beta1")
		if tc.kind == "SveltosCluster" {
			u.SetAPIVersion(ClusterGroup + "/v1beta1")
		}
		got := ObjectFinding(u)
		if (got == nil) != (tc.reason == "") || got != nil && (got.Reason != tc.reason || got.Critical != tc.critical) {
			t.Errorf("%s: %+v", tc.status, got)
		}
		if tc.reason == "SveltosDeliveryConflict" && !strings.Contains(got.Message, " second") {
			t.Fatalf("missing manager: %+v", got)
		}
		if tc.kind == "ClusterSummary" {
			u.Object["spec"] = map[string]any{"clusterProfileSpec": map[string]any{"syncMode": "DryRun"}}
			if ObjectFinding(u) != nil {
				t.Errorf("issue in dry run: %s", tc.status)
			}
		}
	}
}

func TestHelmDelivery(t *testing.T) {
	helm := map[string]any{"featureID": "Helm"}
	status := map[string]any{"featureSummaries": []any{helm}}
	u := &unstructured.Unstructured{Object: map[string]any{"kind": "ClusterSummary", "apiVersion": ConfigGroup + "/v1beta1", "status": status}}
	u.SetName("shop")
	for _, tc := range []struct {
		state, message string
		release        map[string]any
	}{
		{"Failed", "version missing", map[string]any{"failureMessage": "version missing"}},
		{"In conflict", "cannot manage chart apps/shop.", map[string]any{"status": "Conflict", "releaseNamespace": "apps", "releaseName": "shop"}},
	} {
		helm["status"], helm["failureMessage"] = "Failed", tc.message
		status["helmReleaseSummaries"] = []any{tc.release}
		if DescribeObject(u).State != tc.state || ObjectFinding(u) == nil {
			t.Fatalf("expected %s before rollout", tc.state)
		}
		helm["status"], helm["consecutiveFailures"] = "Provisioning", int64(3)
		if got := ObjectFinding(u); got == nil || got.Critical != (tc.state == "Failed") {
			t.Fatalf("retry of %s: %+v", tc.state, got)
		}
		delete(helm, "consecutiveFailures")
		if DescribeObject(u).State != "In progress" || ObjectFinding(u) != nil {
			t.Fatalf("stale %s after chart edit", tc.state)
		}
		helm["status"] = "Provisioned"
		delete(helm, "failureMessage")
		delete(status, "helmReleaseSummaries")
		if DescribeObject(u).State != "Delivered" || ObjectFinding(u) != nil {
			t.Fatal("expected successful rollout")
		}
		status["helmReleaseSummaries"] = []any{tc.release}
		for _, next := range []struct{ status, mode, want string }{
			{"Failed", "DryRun", "Dry run"}, {"Removing", "", "Cleaning up"}, {"AgentRemoving", "", "Cleaning up"}, {"Removed", "", "Cleaning up"}, {"Blocked", "", "Blocked"},
		} {
			helm["status"], helm["failureMessage"] = next.status, dryRunMessage
			u.Object["spec"] = map[string]any{"clusterProfileSpec": map[string]any{"syncMode": next.mode}}
			if got := DescribeObject(u).State; got != next.want || ObjectFinding(u) != nil {
				t.Fatalf("stale %s after %s %s: %s", tc.state, next.mode, next.status, got)
			}
		}
	}
	status["failureMessage"] = "current error"
	if got := ObjectFinding(u); got == nil || got.Message != "shop: current error" {
		t.Fatalf("independent error: %+v", got)
	}
}

func TestSveltosRegistration(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetKind("SveltosCluster")
	u.SetAPIVersion(ClusterGroup + "/v1beta1")
	u.Object["status"] = map[string]any{"ready": true, "failureMessage": "one failed check"}
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
	if got := ObjectFinding(u); got != nil {
		t.Fatal(got)
	}
	u.Object["status"] = map[string]any{"failureMessage": "waiting for credentials"}
	u.SetCreationTimestamp(metav1.Now())
	if ObjectFinding(u) != nil {
		t.Fatal("new registration")
	}
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-20 * time.Minute)))
	if got := ObjectFinding(u); got == nil || got.Reason != "SveltosClusterNotReady" || got.Critical {
		t.Fatalf("waiting: %+v", got)
	}
	u.Object["status"].(map[string]any)["connectionStatus"] = "Down"
	if got := ObjectFinding(u); got == nil || got.Reason != "SveltosClusterDown" || !got.Critical {
		t.Fatalf("down: %+v", got)
	}
	u.Object["spec"] = map[string]any{"paused": true}
	if ObjectFinding(u) != nil {
		t.Fatal("paused registration")
	}
}

func TestSveltosPullRegistration(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetKind("SveltosCluster")
	u.SetAPIVersion(ClusterGroup + "/v1beta1")
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
	if got := ObjectFinding(u); got != nil {
		t.Fatalf("silent push registration: %+v", got)
	}
	u.Object["spec"] = map[string]any{"pullMode": true}
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-10 * time.Minute)))
	if got := ObjectFinding(u); got != nil {
		t.Fatalf("agent installation in progress: %+v", got)
	}
	u.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-16 * time.Minute)))
	if got := ObjectFinding(u); got == nil || got.Reason != "SveltosClusterNotReady" || got.Critical ||
		!strings.Contains(got.Message, "waiting") || !strings.Contains(got.Action, "sveltos-applier") {
		t.Fatalf("silent pull registration: %+v", got)
	}
	u.Object["status"] = map[string]any{"agentLastReportTime": time.Now().UTC().Format(time.RFC3339)}
	if got := ObjectFinding(u); got != nil {
		t.Fatalf("agent has reported: %+v", got)
	}
}
