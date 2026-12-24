package sveltos

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestPendingFeaturesListWhatWaitsOnAPausedSummary(t *testing.T) {
	summary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata":   map[string]any{"name": "web-sveltos-spoke-a", "namespace": "fleet"},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{"helmCharts": []any{
				map[string]any{"chartName": "example/web", "releaseName": "web", "releaseNamespace": "app"},
			}},
		},
		"status": map[string]any{
			"reconciliationSuspended": true,
			"suspensionReason":        "Owning Profile/ClusterProfile is paused",
			"featureSummaries":        []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
			"helmReleaseSummaries": []any{map[string]any{
				"releaseName": "rival", "releaseNamespace": "app", "status": "Conflict",
				"conflictMessage": "ClusterProfile secret-team managing it",
			}},
			"pendingFeatures": []any{
				map[string]any{
					"featureID": "Helm", "reason": "ConfigurationChanged", "itemsTruncated": true,
					"items": []any{
						map[string]any{"kind": "HelmChart", "namespace": "app", "name": "web", "change": "Changed", "detail": "version: 1.0.0 -> 2.0.0"},
						map[string]any{"kind": "HelmChart", "namespace": "app", "name": "rival", "change": "Added", "detail": "ClusterProfile secret-team managing it"},
					},
				},
				map[string]any{"featureID": "Resources", "reason": "EvaluationFailed", "message": "token=hunter2"},
			},
		},
	}}
	redact := func(s string) string { return strings.ReplaceAll(s, "hunter2", "[redacted]") }

	got := DescribeObjectRedacted(summary, redact).Summary.PendingFeatures
	if len(got) != 2 || got[0].Items.Total != 2 || !got[0].ItemsTruncated {
		t.Fatalf("pending features = %+v", got)
	}
	if item := got[0].Items.Items[0]; item != (PendingItem{Kind: "HelmChart", Namespace: "app", Name: "web", Change: "Changed", Detail: "version: 1.0.0 -> 2.0.0"}) {
		t.Fatalf("changed chart = %+v", item)
	}
	if detail := got[0].Items.Items[1].Detail; strings.Contains(detail, "secret-team") {
		t.Fatalf("detail names the other profile: %q", detail)
	}
	if got[1].Message != "token=[redacted]" {
		t.Fatalf("message = %q, want it redacted", got[1].Message)
	}

	resumed := summary.DeepCopy()
	unstructured.RemoveNestedField(resumed.Object, "status", "reconciliationSuspended")
	if left := DescribeObjectRedacted(resumed, redact).Summary.PendingFeatures; left != nil {
		t.Fatalf("a summary that is no longer paused still lists waiting changes: %+v", left)
	}
}
