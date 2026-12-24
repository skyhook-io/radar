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
		"failureMessage":      dryRunMessage,
	}, true)
	if benignRetry.Failing || benignRetry.Retrying || benignRetry.DisplayStatus != "Dry run" {
		t.Fatalf("benign DryRun retry = %+v", benignRetry)
	}

	benignNonRetriable := EffectiveFeatureState(map[string]any{
		"featureID":      "Helm",
		"status":         "FailedNonRetriable",
		"failureMessage": dryRunMessage,
	}, true)
	if benignNonRetriable.Failing || benignNonRetriable.Retrying || benignNonRetriable.NonRetriable || benignNonRetriable.DisplayStatus != "Dry run" || benignNonRetriable.FailureMessage != "" {
		t.Fatalf("benign DryRun FailedNonRetriable = %+v", benignNonRetriable)
	}

	realNonRetriable := EffectiveFeatureState(map[string]any{
		"featureID":      "Helm",
		"status":         "FailedNonRetriable",
		"failureMessage": "cannot manage chart",
	}, true)
	if !realNonRetriable.Failing || !realNonRetriable.NonRetriable {
		t.Fatalf("real DryRun FailedNonRetriable = %+v", realNonRetriable)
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

	if got := EvaluateObjectIssuesRedacted(mkCluster(30*time.Second, map[string]any{"ready": false}), now, nil); len(got) != 0 {
		t.Fatalf("within 60s grace should suppress SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(60*time.Second, map[string]any{"ready": false}), now, nil); len(got) != 1 || got[0].Reason != "SveltosClusterNotReady" {
		t.Fatalf("at 60s should emit SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(2*time.Minute, map[string]any{"ready": false, "connectionStatus": "Down"}), now, nil); len(got) != 1 || got[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("Down takes precedence over NotReady, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(10*time.Second, map[string]any{"ready": false, "connectionStatus": "Down"}), now, nil); len(got) != 1 || got[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("Down bypasses the readiness grace period, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(10*time.Second, map[string]any{"ready": false, "failureMessage": "dial failed"}), now, nil); len(got) != 1 || got[0].Reason != "SveltosClusterFailure" {
		t.Fatalf("failureMessage fires immediately, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(2*time.Minute, map[string]any{}), now, nil); len(got) != 0 {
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
	got := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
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
	gotBare := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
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
	gotKeyed := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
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
	got := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
	if len(got) != 1 || got[0].Reason != "SveltosHelmConflict" || got[0].Fingerprint != "/chart" {
		t.Fatalf("conflict finding = %+v, want Fingerprint=/chart", got)
	}
	if !strings.Contains(got[0].Message, "Helm release chart,") || strings.Contains(got[0].Message, "/chart") {
		t.Fatalf("conflict display name = %q, want bare chart name", got[0].Message)
	}

	u.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"syncMode": "DryRun"}
	gotDry := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
	if len(gotDry) != 1 || gotDry[0].Reason != "SveltosHelmWouldConflict" || gotDry[0].Fingerprint != "/chart" {
		t.Fatalf("dry-run conflict finding = %+v, want Fingerprint=/chart", gotDry)
	}
}

func TestDiagnosticRedactionRunsBeforeClipping(t *testing.T) {
	// Place a secret across the truncation cut point (maxDiagnosticBytes - len(diagnosticTruncatedSuffix))
	// so clipping before redaction would leave a leaked prefix like "password=exa".
	secret := "password=example-password"
	longMsg := strings.Repeat("a", maxDiagnosticBytes-len(diagnosticTruncatedSuffix)-12) + secret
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

func TestEvaluateObjectIssuesProfileFailedTargetCurrentFilter(t *testing.T) {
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
				// Current match -> emitted.
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
					"failureMessage": "quota exceeded",
				},
				// Former target no longer in matchingClusters -> ignored.
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-c", "uid": "uid-c"},
					"failureMessage": "former target",
				},
			},
		},
	}}
	got := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
	if len(got) != 1 || got[0].Reason != "SveltosProfileFailedTarget" || !strings.Contains(got[0].Message, "fleet/spoke-a") || !strings.Contains(got[0].Message, "quota exceeded") {
		t.Fatalf("profile failed targets = %+v", got)
	}
}

func TestEvaluateObjectIssuesDriftDetectedGraceAndReconcile(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 10, 0, 0, time.UTC)
	mkSummary := func(status, lastDetected, lastAppliedTime string, resources []any) *unstructured.Unstructured {
		fs := map[string]any{
			"featureID": "Resources",
			"status":    status,
			"driftHistory": map[string]any{
				"lastDetectedTime": lastDetected,
				"resources":        resources,
			},
		}
		if lastAppliedTime != "" {
			fs["lastAppliedTime"] = lastAppliedTime
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name": "apps-sveltos-spoke-a", "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "apps", "uid": "cp-1",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
			"status": map[string]any{"featureSummaries": []any{fs}},
		}}
	}

	drifted := []any{
		map[string]any{"kind": "ConfigMap", "namespace": "app", "name": "cfg", "detectedTime": "2026-12-06T12:05:00Z"},
	}

	// Within 5m grace while Provisioning (unreconciled) -> suppressed, though underlying FeatureDrift remains intact.
	withinGrace := mkSummary("Provisioning", "2026-12-06T12:06:00Z", "2026-12-06T12:00:00Z", drifted)
	if got := EvaluateObjectIssuesRedacted(withinGrace, now, nil); len(got) != 0 {
		t.Fatalf("within 5m grace should suppress SveltosDriftDetected, got %+v", got)
	}
	if facts := DescribeObjectRedacted(withinGrace, nil); facts == nil || facts.Summary == nil || facts.Summary.Features[0].Drift == nil || facts.Summary.Features[0].Drift.Reconciled {
		t.Fatalf("underlying FeatureDrift must stay intact during grace: %+v", facts)
	}

	// At/past 5m grace and unreconciled (Provisioning) -> emitted.
	pastGrace := mkSummary("Provisioning", "2026-12-06T12:05:00Z", "2026-12-06T12:00:00Z", drifted)
	got := EvaluateObjectIssuesRedacted(pastGrace, now, nil)
	if len(got) != 1 || got[0].Reason != "SveltosDriftDetected" || got[0].Fingerprint != "drift/Resources" {
		t.Fatalf("at 5m grace = %+v, want SveltosDriftDetected", got)
	}
	if !strings.Contains(got[0].Message, "ConfigMap app/cfg") {
		t.Fatalf("drift issue message = %q, want drifted resource name", got[0].Message)
	}

	// Reconciled (Provisioned) -> suppressed even when spoke clock (lastDetectedTime) is ahead of mgmt clock (lastAppliedTime).
	reconciledSkewed := mkSummary("Provisioned", "2026-12-06T12:05:00Z", "2026-12-06T12:00:00Z", drifted)
	if got := EvaluateObjectIssuesRedacted(reconciledSkewed, now, nil); len(got) != 0 {
		t.Fatalf("reconciled drift under spoke clock skew should not raise issue, got %+v", got)
	}
	if facts := DescribeObjectRedacted(reconciledSkewed, nil); facts == nil || facts.Summary == nil || facts.Summary.Features[0].Drift == nil || !facts.Summary.Features[0].Drift.Reconciled {
		t.Fatalf("reconciled drift under clock skew should report Reconciled=true: %+v", facts)
	}

	// Zero now -> suppressed.
	if got := EvaluateObjectIssuesRedacted(pastGrace, time.Time{}, nil); len(got) != 0 {
		t.Fatalf("zero now should suppress drift issue, got %+v", got)
	}
}

func TestEvaluateObjectIssuesFeatureAndClusterStates(t *testing.T) {
	for _, tc := range []struct {
		name, group, kind, syncMode string
		status                      map[string]any
		reasons                     []string
	}{
		{
			name: "feature failures and summary failure", group: "config.projectsveltos.io", kind: "ClusterSummary",
			status: map[string]any{
				"failureMessage": "summary rejected",
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply failed"},
					map[string]any{"featureID": "Kustomize", "status": "FailedNonRetriable"},
				},
			},
			reasons: []string{"SveltosFeatureFailed", "SveltosFeatureFailed", "SveltosSummaryFailure"},
		},
		{
			name: "conflict loser is reported once", group: "config.projectsveltos.io", kind: "ClusterSummary",
			status: map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable",
					"failureMessage": "cannot manage chart podinfo/podinfo. ClusterSummary podinfo-sveltos-spoke-a managing it.\n"}},
				"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Conflict",
					"conflictMessage": "ClusterSummary podinfo-sveltos-spoke-a managing it"}},
			},
			reasons: []string{"SveltosHelmConflict"},
		},
		{
			name: "waiting and provisioning do not fail", group: "config.projectsveltos.io", kind: "ClusterSummary",
			status: map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Helm", "status": "Provisioning"},
					map[string]any{"featureID": "Resources", "status": "Blocked"},
				},
				"dependencies": "A dependency is not fully deployed yet",
			},
		},
		{
			// Live Sveltos v1.18: a failing health check alternates Failed and
			// Provisioning on every retry, keeping the message and the count.
			name: "a retry after a failure is still a failure", group: "config.projectsveltos.io", kind: "ClusterSummary",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning", "consecutiveFailures": int64(227),
				"failureMessage": "health check 'canary-ready' for feature Resources failed"}}},
			reasons: []string{"SveltosFeatureFailed"},
		},
		{
			name: "dry run retry is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioning", "consecutiveFailures": int64(3),
				"failureMessage": "mode is DryRun. Nothing is reconciled"}}},
		},
		{
			name: "dry run no-op is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "mode is DryRun. Nothing is reconciled"}}},
		},
		{
			name: "dry run non-retriable no-op is not a failure", group: "config.projectsveltos.io", kind: "ClusterSummary", syncMode: "DryRun",
			status: map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "FailedNonRetriable", "failureMessage": "mode is DryRun. Nothing is reconciled"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.group + "/v1beta1", "kind": tc.kind,
				"metadata": map[string]any{"name": "example", "namespace": "fleet"},
				"spec":     map[string]any{"clusterProfileSpec": map[string]any{"syncMode": tc.syncMode}},
				"status":   tc.status,
			}}
			var reasons []string
			for _, issue := range EvaluateObjectIssuesRedacted(u, time.Now(), nil) {
				reasons = append(reasons, issue.Reason)
			}
			slices.Sort(reasons)
			if !slices.Equal(reasons, tc.reasons) {
				t.Fatalf("issue reasons = %v, want %v", reasons, tc.reasons)
			}
		})
	}
}
