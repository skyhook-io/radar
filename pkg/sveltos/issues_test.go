package sveltos

import (
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestEffectiveFeatureStateDryRunBenignRetry(t *testing.T) {
	benignRetry := EffectiveFeatureState(map[string]any{
		"featureID":           "Helm",
		"status":              "Provisioning",
		"consecutiveFailures": int64(3),
		"failureMessage":      DryRunMessage,
	}, true)
	if benignRetry.Failing || benignRetry.Retrying || !benignRetry.BenignDryRun || benignRetry.DisplayStatus != "Dry run" {
		t.Fatalf("benign DryRun retry = %+v", benignRetry)
	}

	benignNonRetriable := EffectiveFeatureState(map[string]any{
		"featureID":      "Helm",
		"status":         "FailedNonRetriable",
		"failureMessage": DryRunMessage,
	}, true)
	if benignNonRetriable.Failing || benignNonRetriable.Retrying || benignNonRetriable.NonRetriable || !benignNonRetriable.BenignDryRun || benignNonRetriable.DisplayStatus != "Dry run" || benignNonRetriable.FailureMessage != "" {
		t.Fatalf("benign DryRun FailedNonRetriable = %+v", benignNonRetriable)
	}

	realNonRetriable := EffectiveFeatureState(map[string]any{
		"featureID":      "Helm",
		"status":         "FailedNonRetriable",
		"failureMessage": "cannot manage chart",
	}, true)
	if !realNonRetriable.Failing || !realNonRetriable.NonRetriable || realNonRetriable.BenignDryRun {
		t.Fatalf("real DryRun FailedNonRetriable = %+v", realNonRetriable)
	}

	realRetry := EffectiveFeatureState(map[string]any{
		"featureID":           "Helm",
		"status":              "Provisioning",
		"consecutiveFailures": int64(3),
		"failureMessage":      "chart version not found",
	}, true)
	if !realRetry.Failing || !realRetry.Retrying || realRetry.BenignDryRun || realRetry.DisplayStatus != "Failed · retrying" {
		t.Fatalf("real DryRun retry = %+v", realRetry)
	}
}

func TestEvaluateObjectIssuesClusterNotReadyGrace(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	mkCluster := func(age time.Duration, status map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet"},
			"status":     status,
		}}
		if age >= 0 {
			u.SetCreationTimestamp(metav1.NewTime(now.Add(-age)))
		}
		return u
	}

	if got := EvaluateObjectIssues(mkCluster(30*time.Second, map[string]any{"ready": false}), now); len(got) != 0 {
		t.Fatalf("within 60s grace should suppress SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssues(mkCluster(60*time.Second, map[string]any{"ready": false}), now); len(got) != 1 || got[0].Reason != "SveltosClusterNotReady" {
		t.Fatalf("at 60s should emit SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssues(mkCluster(2*time.Minute, map[string]any{"ready": false, "connectionStatus": "Down"}), now); len(got) != 1 || got[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("Down takes precedence over NotReady, got %+v", got)
	}
	if got := EvaluateObjectIssues(mkCluster(10*time.Second, map[string]any{"ready": false, "connectionStatus": "Down"}), now); len(got) != 1 || got[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("Down fires immediately, without the NotReady grace, got %+v", got)
	}
	if got := EvaluateObjectIssues(mkCluster(10*time.Second, map[string]any{"ready": false, "failureMessage": "dial failed"}), now); len(got) != 1 || got[0].Reason != "SveltosClusterFailure" {
		t.Fatalf("failureMessage fires immediately, got %+v", got)
	}
	if got := EvaluateObjectIssues(mkCluster(2*time.Minute, map[string]any{}), now); len(got) != 0 {
		t.Fatalf("omitted ready should not fire, got %+v", got)
	}
}

func TestEvaluateObjectIssuesReleaseFailedDedup(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name": "apps-sveltos-spoke-a", "namespace": "fleet",
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "apps", "uid": "u1",
			}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "install app/web: chart missing"},
			},
			"helmReleaseSummaries": []any{
				// Repeats the Helm feature failure naming app/web: suppressed.
				map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Managing", "failureMessage": "chart missing"},
				// Same suffix on a different release: must still emit SveltosReleaseFailed.
				map[string]any{"releaseNamespace": "app", "releaseName": "other", "status": "Managing", "failureMessage": "chart missing"},
				// Distinct release failure: must emit SveltosReleaseFailed.
				map[string]any{"releaseNamespace": "app", "releaseName": "worker", "status": "Managing", "failureMessage": "values render error"},
			},
		},
	}}
	got := EvaluateObjectIssues(u, time.Now())
	var reasons []string
	var releaseMsgs []string
	for _, f := range got {
		reasons = append(reasons, f.Reason)
		if f.Reason == "SveltosReleaseFailed" {
			releaseMsgs = append(releaseMsgs, f.Message)
		}
	}
	slices.Sort(reasons)
	if !slices.Equal(reasons, []string{"SveltosFeatureFailed", "SveltosReleaseFailed", "SveltosReleaseFailed"}) {
		t.Fatalf("reasons = %v, got %+v", reasons, got)
	}
	joined := strings.Join(releaseMsgs, "\n")
	if strings.Contains(joined, "app/web") || !strings.Contains(joined, "app/other") || !strings.Contains(joined, "app/worker") {
		t.Fatalf("unexpected release failure messages: %v", releaseMsgs)
	}

	// Bare suffix without release identity must not suppress release errors.
	u.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "helm install failed: chart missing"},
	}
	u.Object["status"].(map[string]any)["helmReleaseSummaries"] = []any{
		map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Managing", "failureMessage": "chart missing"},
	}
	gotBare := EvaluateObjectIssues(u, time.Now())
	var bareReasons []string
	for _, f := range gotBare {
		bareReasons = append(bareReasons, f.Reason)
	}
	slices.Sort(bareReasons)
	if !slices.Equal(bareReasons, []string{"SveltosFeatureFailed", "SveltosReleaseFailed"}) {
		t.Fatalf("bare suffix should not suppress SveltosReleaseFailed: %v", bareReasons)
	}

	// Keyed releaseNamespace/releaseName must match only that release, not chart=ns/name.
	u.Object["status"].(map[string]any)["featureSummaries"] = []any{
		map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "chart=podinfo/podinfo, releaseNamespace=team-a, releaseName=web: timeout"},
	}
	u.Object["status"].(map[string]any)["helmReleaseSummaries"] = []any{
		map[string]any{"releaseNamespace": "team-a", "releaseName": "web", "status": "Managing", "failureMessage": "timeout"},
		map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing", "failureMessage": "timeout"},
	}
	gotKeyed := EvaluateObjectIssues(u, time.Now())
	var keyedReleases []string
	for _, f := range gotKeyed {
		if f.Reason == "SveltosReleaseFailed" {
			keyedReleases = append(keyedReleases, f.Message)
		}
	}
	if len(keyedReleases) != 1 || !strings.Contains(keyedReleases[0], "podinfo/podinfo") {
		t.Fatalf("expected only podinfo/podinfo release failure, got %v", keyedReleases)
	}
}

func TestEvaluateObjectIssuesHelmConflictEmptyNamespaceFingerprint(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "apps-sveltos-spoke-a", "namespace": "fleet"},
		"spec":       map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "", "releaseName": "chart", "status": "Conflict", "conflictMessage": "ClusterSummary other managing it"},
			},
		},
	}}
	got := EvaluateObjectIssues(u, time.Now())
	if len(got) != 1 || got[0].Reason != "SveltosHelmConflict" || got[0].Fingerprint != "/chart" {
		t.Fatalf("conflict finding = %+v, want Fingerprint=/chart", got)
	}
	if !strings.Contains(got[0].Message, "Helm release chart,") || strings.Contains(got[0].Message, "/chart") {
		t.Fatalf("conflict display name = %q, want bare chart name", got[0].Message)
	}

	u.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	gotDry := EvaluateObjectIssues(u, time.Now())
	if len(gotDry) != 1 || gotDry[0].Reason != "SveltosHelmWouldConflict" || gotDry[0].Fingerprint != "/chart" {
		t.Fatalf("dry-run conflict finding = %+v, want Fingerprint=/chart", gotDry)
	}
}

func TestDiagnosticRedactionRunsBeforeClipping(t *testing.T) {
	// Place a secret across the truncation cut point (MaxDiagnosticBytes - len(diagnosticTruncatedSuffix))
	// so clipping before redaction would leave a leaked prefix like "password=exa".
	secret := "password=example-password"
	longMsg := strings.Repeat("a", MaxDiagnosticBytes-len(diagnosticTruncatedSuffix)-12) + secret
	redact := func(s string) string {
		return strings.ReplaceAll(s, secret, "password= [REDACTED]")
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "apps-sveltos-spoke-a", "namespace": "fleet"},
		"spec":       map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
		"status": map[string]any{
			"failureMessage": longMsg,
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": longMsg},
			},
		},
	}}
	facts := DescribeObjectRedacted(u, redact)
	if facts == nil || facts.Summary == nil {
		t.Fatal("missing summary facts")
	}
	for _, field := range []string{facts.Summary.FailureMessage, facts.Summary.Features[0].FailureMessage} {
		if strings.Contains(field, "exa") || !strings.Contains(field, "password= [") {
			t.Fatalf("redaction did not run before clipping: tail=%q", field[max(0, len(field)-64):])
		}
	}
	findings := EvaluateObjectIssuesRedacted(u, time.Now(), redact)
	if len(findings) != 2 {
		t.Fatalf("findings = %+v, want 2", findings)
	}
	for _, f := range findings {
		if strings.Contains(f.Message, "exa") || !strings.Contains(f.Message, "password= [") {
			t.Fatalf("issue finding leaked clipped secret prefix: %+v", f)
		}
	}
}

func TestEvaluateObjectIssuesProfileFailedTargetUIDAndCurrentFilter(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "podinfo", "uid": "cp-1"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b", "uid": "uid-b-new"},
			},
			"failedClusters": []any{
				// Current match with matching UID -> emitted.
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
					"failureMessage": "quota exceeded",
				},
				// Stale UID on current match -> ignored.
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b", "uid": "uid-b-old"},
					"failureMessage": "stale uid",
				},
				// Former target no longer in matchingClusters -> ignored.
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-c", "uid": "uid-c"},
					"failureMessage": "former target",
				},
			},
		},
	}}
	got := EvaluateObjectIssues(u, time.Now())
	if len(got) != 1 || got[0].Reason != "SveltosProfileFailedTarget" || !strings.Contains(got[0].Message, "fleet/spoke-a") || !strings.Contains(got[0].Message, "quota exceeded") {
		t.Fatalf("profile failed targets = %+v", got)
	}
}

func TestEvaluateObjectIssuesSummaryFeatureStates(t *testing.T) {
	mkSummary := func(syncMode string, features ...any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata":   map[string]any{"name": "sum", "namespace": "fleet"},
			"spec":       map[string]any{"clusterProfileSpec": map[string]any{"syncMode": syncMode}},
			"status":     map[string]any{"featureSummaries": features},
		}}
	}
	cases := []struct {
		name    string
		summary *unstructured.Unstructured
		reasons []string
	}{
		{"waiting and provisioning do not fail", mkSummary("",
			map[string]any{"featureID": "Helm", "status": "Provisioning"},
			map[string]any{"featureID": "Resources", "status": "Blocked"}), nil},
		// Live Sveltos v1.18: a failing health check alternates Failed and
		// Provisioning on every retry, keeping the message and the count.
		{"a retry after a failure is still a failure", mkSummary("",
			map[string]any{"featureID": "Resources", "status": "Provisioning", "consecutiveFailures": int64(227),
				"failureMessage": "health check 'canary-ready' for feature Resources failed"}), []string{"SveltosFeatureFailed"}},
		{"dry run retry is not a failure", mkSummary("DryRun",
			map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(3), "failureMessage": DryRunMessage}), nil},
		{"dry run no-op is not a failure", mkSummary("DryRun",
			map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": DryRunMessage}), nil},
		{"dry run non-retriable no-op is not a failure", mkSummary("DryRun",
			map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": DryRunMessage}), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reasons []string
			for _, f := range EvaluateObjectIssues(tc.summary, time.Now()) {
				reasons = append(reasons, f.Reason)
			}
			if !slices.Equal(reasons, tc.reasons) {
				t.Fatalf("reasons = %v, want %v", reasons, tc.reasons)
			}
		})
	}
}
