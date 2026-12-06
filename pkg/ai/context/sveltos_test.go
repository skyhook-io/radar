package context

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSveltosInlineConfigIsOmitted(t *testing.T) {
	for _, kind := range []string{"ClusterProfile", "Profile", "ClusterSummary", "SveltosCluster"} {
		t.Run(kind, func(t *testing.T) {
			inline := map[string]any{
				"helmCharts":        []any{map[string]any{"chartName": "podinfo", "values": "arbitrary: inline-value-secret"}},
				"patches":           []any{map[string]any{"patch": "patch-inline-secret", "target": map[string]any{"kind": "Deployment"}}},
				"kustomizationRefs": []any{map[string]any{"values": map[string]any{"custom": "kustomize-inline-secret"}}},
				"syncMode":          "OneTime",
			}
			spec := inline
			status := map[string]any{"matchingClusters": []any{map[string]any{"name": "spoke-a"}}}
			group, want, detailWant := "config.projectsveltos.io", "1 matching clusters", "podinfo"
			if kind == "ClusterSummary" {
				spec = map[string]any{"clusterProfileSpec": inline, "clusterName": "spoke-a", "clusterNamespace": "fleet"}
				status = map[string]any{
					"featureSummaries":     []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
					"helmReleaseSummaries": []any{map[string]any{"releaseName": "podinfo", "status": "Managing"}},
				}
				want = "Helm: Provisioned"
			}
			if kind == "SveltosCluster" {
				group, want, detailWant = "lib.projectsveltos.io", "Healthy", "spoke-kubeconfig"
				spec = map[string]any{"data": map[string]any{"custom": "inline-value-secret"}, "kubeconfigName": "spoke-kubeconfig"}
				status = map[string]any{"connectionStatus": "Healthy", "ready": true}
			}
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": group + "/v1beta1", "kind": kind, "spec": spec, "status": status,
				"metadata": map[string]any{"name": "example", "annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": "last-applied-inline-secret",
				}},
			}}
			for _, level := range []VerbosityLevel{LevelSummary, LevelDetail, LevelCompact} {
				raw, err := json.Marshal(MinifyUnstructured(u, level))
				if err != nil {
					t.Fatal(err)
				}
				for _, secret := range []string{"inline-value-secret", "patch-inline-secret", "kustomize-inline-secret", "last-applied-inline-secret"} {
					if strings.Contains(string(raw), secret) {
						t.Errorf("verbosity %d exposed %s", level, secret)
					}
				}
				expected := detailWant
				if level == LevelSummary {
					expected = want
				}
				if !strings.Contains(string(raw), expected) {
					t.Errorf("verbosity %d should retain %q: %s", level, expected, raw)
				}
			}
		})
	}
}

func TestSveltosPauseIsTheAnnotationsPresence(t *testing.T) {
	for _, value := range []string{"true", "", "false"} {
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "p", "annotations": map[string]any{"profile.projectsveltos.io/paused": value}},
		}}
		if s := summarizeSveltosDelivery(u); s.Suspended == nil || !*s.Suspended {
			t.Errorf("paused=%q: Sveltos treats any value as paused", value)
		}
	}
}

func TestSveltosDryRunIsNotReportedAsInProgressOrFailed(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "guardrails-next-sveltos-spoke-a", "namespace": "fleet"},
		"spec":     map[string]any{"clusterName": "spoke-a", "clusterNamespace": "fleet", "clusterProfileSpec": map[string]any{"syncMode": "DryRun"}},
		"status": map[string]any{"featureSummaries": []any{
			map[string]any{"featureID": "Resources", "status": "Provisioning"},
			map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "mode is DryRun. Nothing is reconciled"},
		}},
	}}
	s := summarizeSveltosDelivery(u)
	if s.Status != "Dry run: nothing applied" || s.Issue != "" {
		t.Errorf("status %q, issue %q", s.Status, s.Issue)
	}
}

func TestSveltosRetryAfterFailureIsAFailure(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{"name": "canary-config-sveltos-spoke-a", "namespace": "fleet"},
		"spec":     map[string]any{"clusterName": "spoke-a", "clusterNamespace": "fleet"},
		"status": map[string]any{"featureSummaries": []any{map[string]any{
			"featureID": "Resources", "status": "Provisioning", "consecutiveFailures": int64(227), "failureMessage": "health check failed",
		}}},
	}}
	s := summarizeSveltosDelivery(u)
	if s.Status != "Resources: Failed, retrying" || !strings.Contains(s.Issue, "Resources feature failed") {
		t.Errorf("status %q, issue %q", s.Status, s.Issue)
	}
}

func TestSveltosProfileSummaryFiltersFormerFailedClusters(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "podinfo", "uid": "cp-1"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
			},
			"failedClusters": []any{
				map[string]any{
					"clusterRef":     map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-old", "uid": "uid-old"},
					"failureMessage": "former target failure",
				},
			},
		},
	}}
	if s := summarizeSveltosDelivery(u); s.Issue != "" {
		t.Fatalf("former target failedCluster should not raise summary issue, got %q", s.Issue)
	}

	u.Object["status"].(map[string]any)["failedClusters"] = []any{
		map[string]any{
			"clusterRef":     map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a", "uid": "uid-a"},
			"failureMessage": "write failed",
		},
	}
	if s := summarizeSveltosDelivery(u); s.Issue == "" {
		t.Fatalf("current matched failedCluster should raise summary issue")
	}
}

func TestSveltosClusterNotReadySummary(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"name": "spoke-a", "namespace": "fleet"},
		"status":   map[string]any{"connectionStatus": "Healthy", "ready": false},
	}}
	s := summarizeSveltosCluster(u)
	if s.Ready != "false" || s.Issue == "" {
		t.Fatalf("not-ready SveltosCluster summary = %+v", s)
	}
}
