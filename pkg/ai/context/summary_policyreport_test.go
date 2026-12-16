package context

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestSummary_PolicyReport(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "PolicyReport",
		"metadata": map[string]any{
			"name":      "polr-ns-shop-deploy-web",
			"namespace": "shop",
		},
		"scope": map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"name":       "web",
			"namespace":  "shop",
		},
		"summary": map[string]any{
			"pass":  int64(14),
			"fail":  int64(2),
			"warn":  int64(1),
			"error": int64(1),
			"skip":  int64(0),
		},
		"results": []any{
			map[string]any{"policy": "require-limits", "result": "fail"},
		},
	}}

	s := summarizeUnstructured(obj)
	if s.Target != "Deployment/web" {
		t.Errorf("Target = %q, want %q", s.Target, "Deployment/web")
	}
	if s.Status != "1 error, 2 fail, 1 warn, 14 pass" {
		t.Errorf("Status = %q", s.Status)
	}
	if s.Type != "" {
		t.Errorf("Type = %q, want empty", s.Type)
	}
}

func TestSummary_ClusterPolicyReportScopeFormatting(t *testing.T) {
	clusterScopedTarget := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "ClusterPolicyReport",
		"metadata":   map[string]any{"name": "cpolr-node-1"},
		"scope":      map[string]any{"kind": "Node", "name": "node-1"},
		"summary":    map[string]any{"pass": int64(5)},
	}}
	if s := summarizeUnstructured(clusterScopedTarget); s.Target != "Node/node-1" || s.Status != "5 pass" {
		t.Errorf("cluster target: Target=%q Status=%q", s.Target, s.Status)
	}

	namespacedTarget := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "ClusterPolicyReport",
		"metadata":   map[string]any{"name": "cpolr-web"},
		"scope":      map[string]any{"kind": "Pod", "namespace": "shop", "name": "web-0"},
		"summary":    map[string]any{"fail": int64(1), "skip": int64(3)},
	}}
	if s := summarizeUnstructured(namespacedTarget); s.Target != "Pod/shop/web-0" || s.Status != "1 fail, 3 skip" {
		t.Errorf("namespaced target: Target=%q Status=%q", s.Target, s.Status)
	}
}

func TestSummary_OpenReports(t *testing.T) {
	for _, kind := range []string{"Report", "ClusterReport"} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "openreports.io/v1alpha1",
			"kind":       kind,
			"metadata":   map[string]any{"name": "rep-1", "namespace": "shop"},
			"source":     "kyverno",
			"scope":      map[string]any{"kind": "Deployment", "namespace": "shop", "name": "api"},
			"summary":    map[string]any{"pass": int64(8), "fail": int64(1)},
		}}
		min := MinifyUnstructured(obj, LevelSummary)
		s, ok := min.(*ResourceSummary)
		if !ok {
			t.Fatalf("%s: expected *ResourceSummary, got %T", kind, min)
		}
		if s.Target != "Deployment/api" || s.Type != "kyverno" || s.Status != "1 fail, 8 pass" {
			t.Errorf("%s: Target=%q Type=%q Status=%q", kind, s.Target, s.Type, s.Status)
		}
	}
}

func TestSummary_PolicyReportEmptyAndAbsentSummary(t *testing.T) {
	zeroSummary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "PolicyReport",
		"metadata":   map[string]any{"name": "empty", "namespace": "shop"},
		"summary":    map[string]any{"pass": int64(0), "fail": int64(0)},
	}}
	if s := summarizeUnstructured(zeroSummary); s.Status != "no results" || s.Target != "" {
		t.Errorf("zero summary: Status=%q Target=%q", s.Status, s.Target)
	}

	noSummary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "PolicyReport",
		"metadata":   map[string]any{"name": "bare", "namespace": "shop"},
	}}
	if s := summarizeUnstructured(noSummary); s.Status != "" || s.Target != "" {
		t.Errorf("no summary: Status=%q Target=%q", s.Status, s.Target)
	}
}

func TestSummary_UnrelatedPolicyGroupKindUsesGenericPath(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "wgpolicyk8s.io/v1alpha2",
		"kind":       "OtherResource",
		"metadata":   map[string]any{"name": "x", "namespace": "shop"},
		"status":     map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
	if s := summarizeUnstructured(obj); s.Status != "Ready" {
		t.Errorf("Status = %q, want Ready", s.Status)
	}
}
