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
	if benignRetry.Failing || benignRetry.Retrying || benignRetry.DisplayStatus != "Dry run" {
		t.Fatalf("benign DryRun retry = %+v", benignRetry)
	}

	benignNonRetriable := EffectiveFeatureState(map[string]any{
		"featureID":      "Helm",
		"status":         "FailedNonRetriable",
		"failureMessage": DryRunMessage,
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

	realRetry := EffectiveFeatureState(map[string]any{
		"featureID":           "Helm",
		"status":              "Provisioning",
		"consecutiveFailures": int64(3),
		"failureMessage":      "chart version not found",
	}, true)
	if !realRetry.Failing || !realRetry.Retrying || realRetry.DisplayStatus != "Failed · retrying" {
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

	if got := EvaluateObjectIssuesRedacted(mkCluster(30*time.Second, map[string]any{"ready": false}), now, nil); len(got) != 0 {
		t.Fatalf("within 60s grace should suppress SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(60*time.Second, map[string]any{"ready": false}), now, nil); len(got) != 1 || got[0].Reason != "SveltosClusterNotReady" {
		t.Fatalf("at 60s should emit SveltosClusterNotReady, got %+v", got)
	}
	if got := EvaluateObjectIssuesRedacted(mkCluster(2*time.Minute, map[string]any{"ready": false, "connectionStatus": "Down"}), now, nil); len(got) != 1 || got[0].Reason != "SveltosConnectionDown" {
		t.Fatalf("Down takes precedence over NotReady, got %+v", got)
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
	got := EvaluateObjectIssuesRedacted(u, time.Now(), nil)
	if len(got) != 1 || got[0].Reason != "SveltosProfileFailedTarget" || !strings.Contains(got[0].Message, "fleet/spoke-a") || !strings.Contains(got[0].Message, "quota exceeded") {
		t.Fatalf("profile failed targets = %+v", got)
	}
}

func TestEvaluateObjectIssuesDriftDetectedGraceAndReconcile(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 10, 0, 0, time.UTC)
	mkSummary := func(status, lastDetected, lastApplied string, resources []any) *unstructured.Unstructured {
		fs := map[string]any{
			"featureID": "Resources",
			"status":    status,
			"driftHistory": map[string]any{
				"lastDetectedTime": lastDetected,
				"resources":        resources,
			},
		}
		if lastApplied != "" {
			fs["lastAppliedTime"] = lastApplied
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
	if facts := DescribeObject(withinGrace); facts == nil || facts.Summary == nil || facts.Summary.Features[0].Drift == nil || facts.Summary.Features[0].Drift.Reconciled {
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
	if facts := DescribeObject(reconciledSkewed); facts == nil || facts.Summary == nil || facts.Summary.Features[0].Drift == nil || !facts.Summary.Features[0].Drift.Reconciled {
		t.Fatalf("reconciled drift under clock skew should report Reconciled=true: %+v", facts)
	}

	// Zero now -> suppressed.
	if got := EvaluateObjectIssuesRedacted(pastGrace, time.Time{}, nil); len(got) != 0 {
		t.Fatalf("zero now should suppress drift issue, got %+v", got)
	}
}

func TestEvaluateTargetBlockedOnsetAndEmbeddedDependsOn(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 10, 0, 0, time.UTC)

	t.Run("new dependency on a week-old summary starts grace at blocked onset, not creationTimestamp", func(t *testing.T) {
		sum := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":              "app-sveltos-spoke-a",
				"namespace":         "fleet",
				"creationTimestamp": now.Add(-7 * 24 * time.Hour).Format(time.RFC3339),
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-app",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
				"clusterProfileSpec": map[string]any{"dependsOn": []any{"base"}},
			},
			"status": map[string]any{
				"dependencies":     "waiting on ClusterProfile base",
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Blocked"}},
			},
		}}

		// First observed now -> within 5m grace despite 7-day-old creationTimestamp.
		evFresh := EvaluateTargetBlocked(TargetBlockedInput{
			Summary:       sum,
			ObservedSince: now.Add(-1 * time.Minute),
			Now:           now,
		})
		if !evFresh.Blocked || evFresh.PastGrace {
			t.Fatalf("week-old summary freshly blocked = %+v, want Blocked=true PastGrace=false", evFresh)
		}

		// Observed for >= 5m -> past grace.
		evOldObs := EvaluateTargetBlocked(TargetBlockedInput{
			Summary:       sum,
			ObservedSince: now.Add(-6 * time.Minute),
			Now:           now,
		})
		if !evOldObs.Blocked || !evOldObs.PastGrace || !evOldObs.Onset.Equal(now.Add(-6*time.Minute)) {
			t.Fatalf("observed past grace = %+v, want PastGrace=true", evOldObs)
		}
	})

	t.Run("staged update uses summary embedded dependsOn (base-v1), never current profile (base-v2)", func(t *testing.T) {
		mkCP := func(name, uid string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
				"metadata": map[string]any{"name": name, "uid": uid},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					},
				},
			}}
		}
		mkSum := func(name, ownerName, ownerUID, status string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
				"metadata": map[string]any{
					"name": name, "namespace": "fleet",
					"ownerReferences": []any{map[string]any{
						"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": ownerName, "uid": ownerUID,
					}},
				},
				"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos"},
				"status": map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": status}}},
			}}
		}
		baseV1CP := mkCP("base-v1", "cp-v1")
		baseV2CP := mkCP("base-v2", "cp-v2")
		appCP := mkCP("app", "cp-app")
		_ = unstructured.SetNestedStringSlice(appCP.Object, []string{"base-v2"}, "spec", "dependsOn")

		sumApp := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
			"metadata": map[string]any{
				"name": "app-sveltos-spoke-a", "namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-app",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
				"clusterProfileSpec": map[string]any{"dependsOn": []any{"base-v1"}},
			},
			"status": map[string]any{
				"dependencies":     "waiting on ClusterProfile base-v1",
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Blocked"}},
			},
		}}
		sumV1 := mkSum("base-v1-sveltos-spoke-a", "base-v1", "cp-v1", "Provisioning")
		sumV2 := mkSum("base-v2-sveltos-spoke-a", "base-v2", "cp-v2", "Failed")

		ev := EvaluateTargetBlocked(TargetBlockedInput{
			Summary:            sumApp,
			DependencyProfiles: []*unstructured.Unstructured{baseV1CP, baseV2CP, appCP},
			TargetSummaries:    []*unstructured.Unstructured{sumV1, sumV2, sumApp},
			TargetSummariesOK:  true,
			ObservedSince:      now,
			Now:                now,
		})
		if ev.FailingDepName != "" {
			t.Fatalf("staged update blamed %q (%s), want no failing dep (base-v1 is provisioning, base-v2 is only on current profile)", ev.FailingDepName, ev.FailingDepState)
		}
		if len(ev.Blockers) != 1 || ev.Blockers[0] != "base-v1" {
			t.Fatalf("blockers = %v, want [base-v1]", ev.Blockers)
		}
	})
}

func TestDryRunPlanConflictDeliveryAndPlan(t *testing.T) {
	mkProfile := func(syncMode string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "guardrails-next", "uid": "cp-gn"},
			"spec":       map[string]any{"syncMode": syncMode},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}}
	}
	mkSummary := func(syncMode string, helmSummaries []any) *unstructured.Unstructured {
		status := map[string]any{}
		if len(helmSummaries) > 0 {
			status["helmReleaseSummaries"] = helmSummaries
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "guardrails-next-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace":   "fleet",
				"clusterName":        "spoke-a",
				"clusterType":        "Sveltos",
				"clusterProfileSpec": map[string]any{"syncMode": syncMode},
			},
			"status": status,
		}}
	}
	mkReport := func(status map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterReport",
			"metadata": map[string]any{
				"name":      "guardrails-next--sveltos--spoke-a",
				"namespace": "fleet",
				"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
				"ownerReferences": []any{map[string]any{
					"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "guardrails-next", "uid": "cp-gn",
				}},
			},
			"spec":   map[string]any{"clusterNamespace": "fleet", "clusterName": "spoke-a"},
			"status": status,
		}}
	}

	conflictReport := mkReport(map[string]any{
		"resourceReports": []any{
			map[string]any{
				"action":   "Conflict",
				"resource": map[string]any{"kind": "ConfigMap", "namespace": "platform-guardrails", "name": "guardrails"},
			},
		},
	})

	fleetRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}
	reports := []*unstructured.Unstructured{conflictReport}

	// Dry-run profile + dry-run summary with current Conflict report -> StateWouldConflict in delivery & PlanPreviewWouldConflict in Plan.
	dConflict := ReadDeliveryWithOptions(mkProfile("DryRun"), []*unstructured.Unstructured{mkSummary("DryRun", nil)}, fleetRead, DeliveryOptions{Reports: reports})
	if len(dConflict.Targets) != 1 || dConflict.Targets[0].Detail.State != StateWouldConflict {
		t.Fatalf("dry-run conflict delivery = %+v, want StateWouldConflict", dConflict.Targets)
	}
	if !strings.Contains(dConflict.Targets[0].Detail.Reason, "platform-guardrails/guardrails") {
		t.Fatalf("reason = %q, want platform-guardrails/guardrails", dConflict.Targets[0].Detail.Reason)
	}
	plan := ReadPlanWithOptions(mkProfile("DryRun"), conflictReport, nil, mkSummary("DryRun", nil), ReadPlanOptions{})
	if plan.PreviewState != PlanPreviewWouldConflict || plan.ActionCounts == nil || plan.ActionCounts.Conflict != 1 {
		t.Fatalf("plan = %+v, want wouldConflict", plan)
	}

	// Sync mode mismatch (either profile or summary non-DryRun) -> never StateWouldConflict.
	dContProf := ReadDeliveryWithOptions(mkProfile("Continuous"), []*unstructured.Unstructured{mkSummary("DryRun", nil)}, fleetRead, DeliveryOptions{Reports: reports})
	if len(dContProf.Targets) == 1 && dContProf.Targets[0].Detail.State == StateWouldConflict {
		t.Fatalf("profile=Continuous summary=DryRun = %+v, must not be wouldConflict", dContProf.Targets[0].Detail)
	}
	dContSum := ReadDeliveryWithOptions(mkProfile("DryRun"), []*unstructured.Unstructured{mkSummary("Continuous", nil)}, fleetRead, DeliveryOptions{Reports: reports})
	if len(dContSum.Targets) == 1 && dContSum.Targets[0].Detail.State == StateWouldConflict {
		t.Fatalf("profile=DryRun summary=Continuous = %+v, must not be wouldConflict", dContSum.Targets[0].Detail)
	}

	// Stale report (profile spec changed relative to summary snapshot) -> previousSpec, not wouldConflict.
	editedProfile := mkProfile("DryRun")
	_ = unstructured.SetNestedSlice(editedProfile.Object, []any{map[string]any{"kind": "ConfigMap", "name": "other"}}, "spec", "policyRefs")
	dStale := ReadDeliveryWithOptions(editedProfile, []*unstructured.Unstructured{mkSummary("DryRun", nil)}, fleetRead, DeliveryOptions{Reports: reports})
	if len(dStale.Targets) != 1 || dStale.Targets[0].Detail.State == StateWouldConflict {
		t.Fatalf("stale report delivery = %+v, must not be wouldConflict", dStale.Targets)
	}
	stalePlan := ReadPlanWithOptions(editedProfile, conflictReport, nil, mkSummary("DryRun", nil), ReadPlanOptions{})
	if stalePlan.Freshness == nil || stalePlan.Freshness.Status != PlanFreshnessPreviousSpec {
		t.Fatalf("stale plan freshness = %+v, want previousSpec", stalePlan.Freshness)
	}

	// Generation 2 with matching specs and a Conflict report -> StateWouldConflict.
	gen2Profile := mkProfile("DryRun")
	gen2Profile.SetGeneration(2)
	dGen2 := ReadDeliveryWithOptions(gen2Profile, []*unstructured.Unstructured{mkSummary("DryRun", nil)}, fleetRead, DeliveryOptions{Reports: reports})
	if len(dGen2.Targets) != 1 || dGen2.Targets[0].Detail.State != StateWouldConflict {
		t.Fatalf("gen2 matching specs delivery = %+v, want StateWouldConflict", dGen2.Targets)
	}

	// No ClusterReport -> StateDryRun (not wouldConflict).
	dNoRep := ReadDeliveryWithOptions(mkProfile("DryRun"), []*unstructured.Unstructured{mkSummary("DryRun", nil)}, fleetRead, DeliveryOptions{})
	if len(dNoRep.Targets) != 1 || dNoRep.Targets[0].Detail.State != StateDryRun {
		t.Fatalf("no reports delivery = %+v, want StateDryRun", dNoRep.Targets)
	}
}
