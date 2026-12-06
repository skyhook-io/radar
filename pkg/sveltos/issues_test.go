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
				map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "helm install failed: chart missing"},
			},
			"helmReleaseSummaries": []any{
				// Repeats the Helm feature failure suffix: should not emit duplicate SveltosReleaseFailed.
				map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Managing", "failureMessage": "chart missing"},
				// Distinct release failure: must emit SveltosReleaseFailed.
				map[string]any{"releaseNamespace": "app", "releaseName": "worker", "status": "Managing", "failureMessage": "values render error"},
			},
		},
	}}
	got := EvaluateObjectIssues(u, time.Now())
	var reasons []string
	for _, f := range got {
		reasons = append(reasons, f.Reason)
	}
	slices.Sort(reasons)
	if !slices.Equal(reasons, []string{"SveltosFeatureFailed", "SveltosReleaseFailed"}) {
		t.Fatalf("reasons = %v, got %+v", reasons, got)
	}
	for _, f := range got {
		if f.Reason == "SveltosReleaseFailed" && (!strings.Contains(f.Message, "app/worker") || !strings.Contains(f.Message, "values render error")) {
			t.Fatalf("unexpected release failure message: %+v", f)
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
