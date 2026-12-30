package tree

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestOwnHealthReadsAPausedArtifactGenerator(t *testing.T) {
	gen := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.extensions.fluxcd.io/v1beta1", "kind": "ArtifactGenerator",
		"metadata": map[string]any{"name": "gen", "namespace": "flux-system", "annotations": map[string]any{"source.extensions.fluxcd.io/reconcile": "disabled"}},
	}}
	if got := ownHealth(gen); got != "Suspended" {
		t.Errorf("ownHealth = %q, want Suspended", got)
	}
	deployment := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web"}}}
	if got := ownHealth(deployment); got != "" {
		t.Errorf("ownHealth(Deployment) = %q, want empty", got)
	}
}

func fluxOperatorObject(kind string, annotations map[string]any, conditions ...map[string]any) *unstructured.Unstructured {
	conds := make([]any, len(conditions))
	for i, c := range conditions {
		conds[i] = c
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "fluxcd.controlplane.io/v1", "kind": kind,
		"metadata": map[string]any{"name": "wrappers", "namespace": "flux-system", "generation": int64(2), "annotations": annotations},
		"status":   map[string]any{"conditions": conds},
	}}
}

func TestOwnHealthReadsFluxOperatorKinds(t *testing.T) {
	ready := map[string]any{"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded", "observedGeneration": int64(2)}
	failed := map[string]any{"type": "Ready", "status": "False", "reason": "BuildFailed", "observedGeneration": int64(2)}
	stalled := map[string]any{"type": "Stalled", "status": "True", "reason": "BuildFailed"}
	cases := []struct {
		name string
		obj  *unstructured.Unstructured
		want string
	}{
		{"ResourceSet ready", fluxOperatorObject("ResourceSet", nil, ready), "Healthy"},
		{"ResourceSetInputProvider failed", fluxOperatorObject("ResourceSetInputProvider", nil, failed), "Degraded"},
		{"FluxInstance stalled", fluxOperatorObject("FluxInstance", nil, stalled), "Degraded"},
		{"ResourceSet reconcile disabled", fluxOperatorObject("ResourceSet", map[string]any{"fluxcd.controlplane.io/reconcile": "disabled"}, ready), "Suspended"},
		{"ResourceSet before its first reconcile", fluxOperatorObject("ResourceSet", nil), "Unknown"},
		// FluxReport is a read-only summary the operator writes, not a reconciler.
		{"FluxReport", fluxOperatorObject("FluxReport", nil, ready), ""},
	}
	for _, tc := range cases {
		if got := ownHealth(tc.obj); got != tc.want {
			t.Errorf("%s: ownHealth = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOwnHealthReadsASuspendedNotification(t *testing.T) {
	for _, kind := range []string{"Alert", "Provider"} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "notification.toolkit.fluxcd.io/v1beta3", "kind": kind,
			"metadata": map[string]any{"name": "github-status", "namespace": "flux-system"},
			"spec":     map[string]any{"suspend": true},
		}}
		if got := ownHealth(obj); got != "Suspended" {
			t.Errorf("suspended %s: ownHealth = %q, want Suspended", kind, got)
		}
		// Notification objects carry no status since v1beta3: nothing to report.
		unstructured.RemoveNestedField(obj.Object, "spec", "suspend")
		if got := ownHealth(obj); got != "" {
			t.Errorf("%s: ownHealth = %q, want empty", kind, got)
		}
	}
}
