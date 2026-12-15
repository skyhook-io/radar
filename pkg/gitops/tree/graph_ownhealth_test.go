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
