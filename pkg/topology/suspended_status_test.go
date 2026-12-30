package topology

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// A suspended Flux object, or an Application Argo CD reports as Suspended, is
// paused on purpose: neutral, not the Ready verdict of its last reconcile.
func TestSuspendedGitOpsObjectsReadNeutral(t *testing.T) {
	flux := func(apiVersion, kind, name string, suspend bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion, "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": "flux-system"},
			"spec":     map[string]any{"suspend": suspend},
			"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
		}}
	}
	app := func(name, health string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": name, "namespace": "argocd"},
			"status":   map[string]any{"sync": map[string]any{"status": "Synced"}, "health": map[string]any{"status": health}},
		}}
	}
	gvrs := map[string]schema.GroupVersionResource{
		"Kustomization": {Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"},
		"GitRepository": {Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"},
		"HelmRelease":   {Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"},
		"Application":   {Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
	}
	dynamic := &monitorDynamicProvider{gvrs: gvrs, resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{
		gvrs["Kustomization"]: {flux("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "paused-ks", true), flux("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "live-ks", false)},
		gvrs["GitRepository"]: {flux("source.toolkit.fluxcd.io/v1", "GitRepository", "paused-repo", true)},
		gvrs["HelmRelease"]:   {flux("helm.toolkit.fluxcd.io/v2", "HelmRelease", "paused-hr", true), flux("helm.toolkit.fluxcd.io/v2", "HelmRelease", "live-hr", false)},
		gvrs["Application"]:   {app("paused-app", "Suspended"), app("live-app", "Healthy")},
	}}
	topo, err := NewBuilder(smallProvider()).WithDynamic(dynamic).Build(DefaultBuildOptions())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	byID := map[string]Node{}
	for _, n := range topo.Nodes {
		byID[n.ID] = n
	}
	for _, tc := range []struct {
		id        string
		status    HealthStatus
		suspended bool
	}{
		{"kustomization/flux-system/paused-ks", StatusNeutral, true},
		{"kustomization/flux-system/live-ks", StatusHealthy, false},
		{"gitrepository/flux-system/paused-repo", StatusNeutral, true},
		{"helmrelease/flux-system/paused-hr", StatusNeutral, true},
		{"helmrelease/flux-system/live-hr", StatusHealthy, false},
		{"application/argocd/paused-app", StatusNeutral, false},
		{"application/argocd/live-app", StatusHealthy, false},
	} {
		n, ok := byID[tc.id]
		if !ok {
			t.Errorf("%s: node missing", tc.id)
			continue
		}
		suspended, _ := n.Data["suspended"].(bool)
		if n.Status != tc.status || suspended != tc.suspended {
			t.Errorf("%s: status %q suspended %v, want %q %v", tc.id, n.Status, suspended, tc.status, tc.suspended)
		}
	}
}
