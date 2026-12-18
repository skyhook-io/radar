package tree

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/topology"
)

func fluxObject(apiVersion, kind, namespace, name string, suspend bool, ready, reason string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": namespace, "generation": int64(2)},
		"spec":     map[string]any{"suspend": suspend},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": ready, "reason": reason, "observedGeneration": int64(2)},
		}},
	}}
	return obj
}

func healthyTopoNode(kind topology.NodeKind, apiVersion, namespace, name string) topology.Node {
	return topology.Node{
		ID: string(kind) + "/" + namespace + "/" + name, Kind: kind, Name: name, Status: topology.StatusHealthy,
		Data: map[string]any{"namespace": namespace, "apiVersion": apiVersion},
	}
}

// A Flux object a Kustomization applies is graded by its own conditions and
// spec.suspend, as on its own page, not by Radar's topology estimate.
func TestNestedFluxReconcilerReadsItsOwnStatus(t *testing.T) {
	parent := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"name": "apps", "namespace": "flux-system"},
		"spec":     map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo"}},
		"status": map[string]any{"inventory": map[string]any{"entries": []any{
			map[string]any{"id": "podinfo_podinfo_helm.toolkit.fluxcd.io_HelmRelease", "v": "v2"},
			map[string]any{"id": "flux-system_infra_kustomize.toolkit.fluxcd.io_Kustomization", "v": "v1"},
			map[string]any{"id": "podinfo_gone_helm.toolkit.fluxcd.io_HelmRelease", "v": "v2"},
			map[string]any{"id": "podinfo_web_apps_Deployment", "v": "v1"},
		}}},
	}}
	parentRef := ResourceRef{Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}
	hrRef := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "podinfo"}
	ksRef := ResourceRef{Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization", Namespace: "flux-system", Name: "infra"}
	goneRef := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "gone"}
	depRef := ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "podinfo", Name: "web"}
	getter := &fakeDynamic{objects: map[string]*unstructured.Unstructured{
		refKey(parentRef): parent,
		refKey(hrRef):     fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "podinfo", "podinfo", true, "True", "UpgradeSucceeded"),
		refKey(ksRef):     fluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "infra", false, "False", "BuildFailed"),
		refKey(depRef):    {Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "podinfo"}}},
	}}
	topo := &topology.Topology{Nodes: []topology.Node{
		healthyTopoNode(topology.KindHelmRelease, "helm.toolkit.fluxcd.io/v2", "podinfo", "podinfo"),
		healthyTopoNode(topology.KindKustomization, "kustomize.toolkit.fluxcd.io/v1", "flux-system", "infra"),
		healthyTopoNode(topology.KindHelmRelease, "helm.toolkit.fluxcd.io/v2", "podinfo", "gone"),
		healthyTopoNode(topology.KindDeployment, "apps/v1", "podinfo", "web"),
	}}
	tree, _, err := newTestBuilder(t, getter, topo).Build(context.Background(), "Kustomization", "flux-system", "apps", "kustomize.toolkit.fluxcd.io")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	for _, tc := range []struct {
		name         string
		ref          ResourceRef
		sync, health string
		source       HealthSource
		tone         string
	}{
		{"suspended child HelmRelease", hrRef, "Synced", "Suspended", HealthSourceController, "degraded"},
		{"failing child Kustomization", ksRef, "OutOfSync", "Degraded", HealthSourceController, "unhealthy"},
		{"child whose object Radar could not read keeps the topology estimate", goneRef, "", "Healthy", HealthSourceRadar, "healthy"},
		{"non-Flux member keeps the topology estimate", depRef, "", "Healthy", HealthSourceRadar, "healthy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := findNode(t, tree, tc.ref)
			if n.Sync != tc.sync || n.Health != tc.health || n.HealthSource != tc.source || n.TopologyStatus != tc.tone {
				t.Errorf("node = sync %q health %q source %q tone %q, want %q/%q/%q/%q", n.Sync, n.Health, n.HealthSource, n.TopologyStatus, tc.sync, tc.health, tc.source, tc.tone)
			}
		})
	}
	if tree.Summary.Degraded != 1 || tree.Summary.OutOfSync != 1 {
		t.Errorf("Summary = %+v, want the failing child as the one degraded and out-of-sync resource", tree.Summary)
	}
}

// An Argo Application that deploys a Flux HelmRelease keeps Argo's verdict
// for it: only a Flux tree reads nested Flux objects' own status.
func TestArgoManagedFluxObjectKeepsArgoVerdict(t *testing.T) {
	app := healthProvenanceApp(map[string]any{
		"health": map[string]any{"status": "Healthy"},
		"resources": []any{
			map[string]any{"group": "helm.toolkit.fluxcd.io", "kind": "HelmRelease", "namespace": "podinfo", "name": "podinfo", "status": "Synced", "health": map[string]any{"status": "Healthy"}},
		},
	})
	hrRef := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "podinfo"}
	getter := &fakeDynamic{objects: map[string]*unstructured.Unstructured{
		refKey(ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "billing"}): app,
		refKey(hrRef): fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "podinfo", "podinfo", true, "True", "UpgradeSucceeded"),
	}}
	topo := &topology.Topology{Nodes: []topology.Node{healthyTopoNode(topology.KindHelmRelease, "helm.toolkit.fluxcd.io/v2", "podinfo", "podinfo")}}
	tree, _, err := newTestBuilder(t, getter, topo).Build(context.Background(), "applications", "argocd", "billing", "argoproj.io")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	n := findNode(t, tree, hrRef)
	if n.Sync != "Synced" || n.Health != "Healthy" || n.HealthSource != HealthSourceController {
		t.Errorf("node = sync %q health %q source %q, want Argo's Synced/Healthy/controller", n.Sync, n.Health, n.HealthSource)
	}
}

// Argo CD records no health for a child Application, nor from 3.0 for
// anything. A nested GitOps object then shows its own controller verdict
// instead of Radar's estimate, which reads a suspended object as Unknown or
// Healthy. Sync stays the parent's entry.
func TestArgoChildGitOpsObjectReadsItsOwnHealth(t *testing.T) {
	childApp := func(name, health string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": name, "namespace": "argocd"},
			"status":   map[string]any{"sync": map[string]any{"status": "Synced"}, "health": map[string]any{"status": health}},
		}}
	}
	entry := func(group, kind, namespace, name, sync string) map[string]any {
		return map[string]any{"group": group, "kind": kind, "namespace": namespace, "name": name, "status": sync}
	}
	app := healthProvenanceApp(map[string]any{
		"health": map[string]any{"status": "Healthy"},
		"resources": []any{
			entry("argoproj.io", "Application", "argocd", "paused", "OutOfSync"),
			entry("argoproj.io", "Application", "argocd", "failing", "Synced"),
			entry("argoproj.io", "Application", "argocd", "unread", "Synced"),
			entry("helm.toolkit.fluxcd.io", "HelmRelease", "podinfo", "podinfo", "Synced"),
			entry("source.toolkit.fluxcd.io", "GitRepository", "flux-system", "repo", "Synced"),
		},
	})
	pausedRef := ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "paused"}
	failingRef := ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "failing"}
	unreadRef := ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "unread"}
	hrRef := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "podinfo"}
	repoRef := ResourceRef{Group: "source.toolkit.fluxcd.io", Kind: "GitRepository", Namespace: "flux-system", Name: "repo"}
	getter := &fakeDynamic{objects: map[string]*unstructured.Unstructured{
		refKey(ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "billing"}): app,
		refKey(pausedRef):  childApp("paused", "Suspended"),
		refKey(failingRef): childApp("failing", "Degraded"),
		refKey(hrRef):      fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "podinfo", "podinfo", true, "True", "UpgradeSucceeded"),
		refKey(repoRef):    fluxObject("source.toolkit.fluxcd.io/v1", "GitRepository", "flux-system", "repo", true, "True", "Succeeded"),
	}}
	unknown := func(kind topology.NodeKind, apiVersion, namespace, name string) topology.Node {
		n := healthyTopoNode(kind, apiVersion, namespace, name)
		n.Status = topology.StatusUnknown
		return n
	}
	topo := &topology.Topology{Nodes: []topology.Node{
		unknown(topology.KindApplication, "argoproj.io/v1alpha1", "argocd", "paused"),
		healthyTopoNode(topology.KindApplication, "argoproj.io/v1alpha1", "argocd", "unread"),
		healthyTopoNode(topology.KindHelmRelease, "helm.toolkit.fluxcd.io/v2", "podinfo", "podinfo"),
		healthyTopoNode(topology.KindGitRepository, "source.toolkit.fluxcd.io/v1", "flux-system", "repo"),
	}}
	tree, _, err := newTestBuilder(t, getter, topo).Build(context.Background(), "applications", "argocd", "billing", "argoproj.io")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, tc := range []struct {
		name         string
		ref          ResourceRef
		sync, health string
		source       HealthSource
		own          bool
	}{
		{"child Application Argo reports Suspended", pausedRef, "OutOfSync", "Suspended", HealthSourceController, true},
		{"child Application Argo reports Degraded", failingRef, "Synced", "Degraded", HealthSourceController, true},
		{"child Application Radar could not read keeps the estimate", unreadRef, "Synced", "Healthy", HealthSourceRadar, false},
		{"suspended Flux HelmRelease under Argo", hrRef, "Synced", "Suspended", HealthSourceController, true},
		{"suspended Flux GitRepository under Argo", repoRef, "Synced", "Suspended", HealthSourceController, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := findNode(t, tree, tc.ref)
			if n.Sync != tc.sync || n.Health != tc.health || n.HealthSource != tc.source || n.OwnStatus != tc.own {
				t.Errorf("node = sync %q health %q source %q own %v, want %q/%q/%q/%v", n.Sync, n.Health, n.HealthSource, n.OwnStatus, tc.sync, tc.health, tc.source, tc.own)
			}
		})
	}
}

// Mid-upgrade, a HelmRelease's Ready is Unknown while Released still
// describes the previous revision: it reads Progressing, not Healthy.
func TestNestedHelmReleaseMidUpgradeReadsProgressing(t *testing.T) {
	parent := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"name": "apps", "namespace": "flux-system"},
		"spec":     map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo"}},
		"status": map[string]any{"inventory": map[string]any{"entries": []any{
			map[string]any{"id": "podinfo_podinfo_helm.toolkit.fluxcd.io_HelmRelease", "v": "v2"},
		}}},
	}}
	parentRef := ResourceRef{Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}
	hrRef := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "podinfo"}
	hr := fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "podinfo", "podinfo", false, "Unknown", "Progressing")
	hr.Object["status"].(map[string]any)["conditions"] = []any{
		map[string]any{"type": "Ready", "status": "Unknown", "reason": "Progressing", "observedGeneration": int64(2)},
		map[string]any{"type": "Released", "status": "True", "reason": "UpgradeSucceeded", "observedGeneration": int64(1)},
		map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing", "observedGeneration": int64(2)},
	}
	getter := &fakeDynamic{objects: map[string]*unstructured.Unstructured{refKey(parentRef): parent, refKey(hrRef): hr}}
	topo := &topology.Topology{Nodes: []topology.Node{healthyTopoNode(topology.KindHelmRelease, "helm.toolkit.fluxcd.io/v2", "podinfo", "podinfo")}}
	tree, _, err := newTestBuilder(t, getter, topo).Build(context.Background(), "Kustomization", "flux-system", "apps", "kustomize.toolkit.fluxcd.io")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if n := findNode(t, tree, hrRef); n.Health != "Progressing" || n.HealthSource != HealthSourceController {
		t.Errorf("node = health %q source %q, want Progressing/controller", n.Health, n.HealthSource)
	}
}

// A node built straight from topology, such as a HelmRelease two levels below
// the root, reads Suspended from topology's suspended mark rather than the
// Unknown that topology's neutral tone alone would give.
func TestTopologyFallbackReadsSuspended(t *testing.T) {
	ref := ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "podinfo", Name: "podinfo"}
	suspended := topology.Node{Kind: topology.KindHelmRelease, Name: "podinfo", Status: topology.StatusNeutral, Data: map[string]any{"suspended": true}}
	if n := nodeFromTopology(suspended, ref, RoleGenerated, ToolFluxCD, "", "", ""); n.Health != "Suspended" || n.HealthSource != HealthSourceRadar {
		t.Errorf("suspended HelmRelease = %q/%q, want Suspended/radar", n.Health, n.HealthSource)
	}
	app := topology.Node{Kind: topology.KindApplication, Name: "child", Status: topology.StatusNeutral, Data: map[string]any{"healthStatus": "Suspended"}}
	if n := nodeFromTopology(app, ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "child"}, RoleGenerated, ToolArgoCD, "", "", ""); n.Health != "Suspended" {
		t.Errorf("suspended Application = %q, want Suspended", n.Health)
	}
	job := topology.Node{Kind: topology.KindJob, Name: "done", Status: topology.StatusNeutral}
	if n := nodeFromTopology(job, ResourceRef{Group: "batch", Kind: "Job", Namespace: "ns", Name: "done"}, RoleGenerated, ToolFluxCD, "", "", ""); n.Health != "Unknown" {
		t.Errorf("neutral Job = %q, want Unknown (neutral alone is not Suspended)", n.Health)
	}
}
