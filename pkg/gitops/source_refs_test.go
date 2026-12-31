package gitops

import (
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFluxSourceReferencesContracts(t *testing.T) {
	for _, tc := range []struct {
		group, kind, target, namespace, role, path string
		spec                                       map[string]any
	}{
		{"kustomize.toolkit.fluxcd.io", "Kustomization", "Bucket", "shared", "source", "spec.sourceRef", map[string]any{"sourceRef": map[string]any{"kind": "Bucket", "name": "artifact", "namespace": "shared"}}},
		{"kustomize.toolkit.fluxcd.io", "Kustomization", "ExternalArtifact", "team", "source", "spec.sourceRef", map[string]any{"sourceRef": map[string]any{"kind": "ExternalArtifact", "name": "artifact"}}},
		{"helm.toolkit.fluxcd.io", "HelmRelease", "OCIRepository", "team", "chart reference", "spec.chartRef", map[string]any{"chartRef": map[string]any{"kind": "OCIRepository", "name": "artifact"}}},
		{"helm.toolkit.fluxcd.io", "HelmRelease", "HelmChart", "shared", "chart reference", "spec.chartRef", map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "artifact", "namespace": "shared"}}},
		{"helm.toolkit.fluxcd.io", "HelmRelease", "HelmRepository", "shared", "chart source", "spec.chart.spec.sourceRef", map[string]any{"chart": map[string]any{"spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "artifact", "namespace": "shared"}}}}},
		// HelmChart sources are local references; namespace is not in their API.
		{"source.toolkit.fluxcd.io", "HelmChart", "GitRepository", "team", "source", "spec.sourceRef", map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "artifact", "namespace": "ignored"}}},
	} {
		t.Run(tc.kind+"/"+tc.target, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{"apiVersion": tc.group + "/v1", "kind": tc.kind, "metadata": map[string]any{"name": "app", "namespace": "team"}, "spec": tc.spec}}
			before := root.DeepCopy()
			want := []FluxSourceRef{{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", tc.target, tc.namespace, "artifact"), Role: tc.role, Path: tc.path}}
			if got := FluxSourceReferences(root); !reflect.DeepEqual(got, want) {
				t.Fatalf("source = %+v, want %+v", got, want)
			}
			if !reflect.DeepEqual(root, before) {
				t.Fatal("mutated source")
			}
			root.SetAPIVersion("custom.example/v1")
			if got := FluxSourceReferences(root); len(got) != 0 {
				t.Fatal("accepted unrelated group", got)
			}
		})
	}
}

func TestFluxSourceReferencesRejectInvalidDeclarations(t *testing.T) {
	for _, ref := range []map[string]any{{"name": "artifact"}, {"kind": "Secret", "name": "artifact"}, {"kind": "HelmChart"}, {"kind": "OCIRepository", "name": "artifact", "apiVersion": "custom.example/v1"}} {
		root := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"namespace": "team"}, "spec": map[string]any{"chartRef": ref, "chart": map[string]any{"spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "do-not-fallback"}}}}}}
		if got := FluxSourceReferences(root); len(got) != 0 {
			t.Fatalf("invalid reference fell back or guessed: %+v", got)
		}
	}
	if got := FluxSourceReferences(nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestFluxDependsOn(t *testing.T) {
	if got := FluxDependsOn(nil); len(got) != 0 {
		t.Fatalf("nil root declares %v", got)
	}
	for _, tc := range []struct{ group, version, kind string }{
		{"kustomize.toolkit.fluxcd.io", "v1", "Kustomization"},
		{"helm.toolkit.fluxcd.io", "v2", "HelmRelease"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			root := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.group + "/" + tc.version, "kind": tc.kind,
				"metadata": map[string]any{"namespace": "team", "name": "app"},
				"spec": map[string]any{"dependsOn": []any{
					map[string]any{"name": "base"},
					map[string]any{"name": "app"},
					map[string]any{"name": ""},
					map[string]any{"namespace": "shared"},
					"invalid",
					map[string]any{"name": "app", "namespace": "shared"},
				}},
			}}
			want := []resourceid.Ref{
				resourceid.NewRef(tc.group, tc.kind, "team", "base"),
				resourceid.NewRef(tc.group, tc.kind, "shared", "app"),
			}
			if got := FluxDependsOn(root); !reflect.DeepEqual(got, want) {
				t.Fatalf("dependencies = %v, want %v", got, want)
			}
			root.SetAPIVersion("custom.example/v1")
			if got := FluxDependsOn(root); len(got) != 0 {
				t.Fatalf("foreign %s declares %v", tc.kind, got)
			}
		})
	}
}

// Flux Operator takes each entry literally: any kind, and no default namespace.
func TestFluxDependsOnReadsAResourceSetsFullIdentities(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSet",
		"metadata": map[string]any{"namespace": "team", "name": "app"},
		"spec": map[string]any{"dependsOn": []any{
			map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "name": "widgets.example.com"},
			map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "app", "namespace": "team"},
			map[string]any{"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSet", "name": "app", "namespace": "team"},
			map[string]any{"apiVersion": "v1", "name": "no-kind"},
		}},
	}}
	want := []resourceid.Ref{
		resourceid.NewRef("apiextensions.k8s.io", "CustomResourceDefinition", "", "widgets.example.com"),
		resourceid.NewRef("", "Secret", "team", "app"),
	}
	if got := FluxDependsOn(root); !reflect.DeepEqual(got, want) {
		t.Fatalf("dependencies = %v, want %v", got, want)
	}
}

func TestInlineHelmReleaseUsesRecordedChart(t *testing.T) {
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"namespace": "team", "name": "app"},
		"spec":     map[string]any{"chart": map[string]any{"spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo", "namespace": "shared"}}}},
		"status":   map[string]any{"helmChart": "shared/team-app"},
	}}
	want := []FluxSourceRef{
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "HelmRepository", "shared", "repo"), Role: "chart source", Path: "spec.chart.spec.sourceRef"},
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "HelmChart", "shared", "team-app"), Role: "chart reference", Path: "status.helmChart"},
	}
	if got := FluxSourceReferences(root); !reflect.DeepEqual(got, want) {
		t.Fatalf("generated chart = %+v, want %+v", got, want)
	}
	for _, recorded := range []string{"", "unqualified", "/chart", "shared/", "shared/chart/extra"} {
		root.Object["status"] = map[string]any{"helmChart": recorded}
		got := FluxSourceReferences(root)
		if len(got) != 1 || got[0].Kind != "HelmRepository" || got[0].Namespace != "shared" {
			t.Fatalf("unrecorded chart = %+v", got)
		}
	}
	root.Object["status"] = map[string]any{"helmChart": "shared/stale"}
	root.Object["spec"].(map[string]any)["chartRef"] = map[string]any{"kind": "OCIRepository", "name": "current"}
	got := FluxSourceReferences(root)
	if len(got) != 1 || got[0].Kind != "OCIRepository" || got[0].Name != "current" {
		t.Fatalf("chartRef followed stale generated chart: %+v", got)
	}
}

func TestExternalArtifactNamesItsGenerator(t *testing.T) {
	ea := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "ExternalArtifact",
		"metadata": map[string]any{"namespace": "flux-system", "name": "app"},
		"spec":     map[string]any{"sourceRef": map[string]any{"apiVersion": "source.extensions.fluxcd.io/v1beta1", "kind": "ArtifactGenerator", "name": "gen"}},
	}}
	got := FluxSourceReferences(ea)
	want := []FluxSourceRef{{Ref: resourceid.NewRef("source.extensions.fluxcd.io", "ArtifactGenerator", "flux-system", "gen"), Role: "generator", Path: "spec.sourceRef"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}
	ea.Object["spec"].(map[string]any)["sourceRef"].(map[string]any)["apiVersion"] = "example.com/v1"
	if got := FluxSourceReferences(ea); got != nil {
		t.Fatalf("foreign generator group accepted: %+v", got)
	}
}

func TestArtifactGeneratorNamesItsSources(t *testing.T) {
	gen := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "source.extensions.fluxcd.io/v1beta1", "kind": "ArtifactGenerator",
		"metadata": map[string]any{"namespace": "flux-system", "name": "gen"},
		"spec": map[string]any{"sources": []any{
			map[string]any{"alias": "repo", "kind": "GitRepository", "name": "platform"},
			map[string]any{"alias": "charts", "kind": "OCIRepository", "name": "charts", "namespace": "shared"},
			map[string]any{"kind": "HelmRepository", "name": "x"},
			map[string]any{"alias": "empty", "kind": "Bucket"},
			map[string]any{"alias": "chart", "kind": "HelmChart", "name": "podinfo"},
			map[string]any{"alias": "upstream", "kind": "ExternalArtifact", "name": "base", "namespace": "shared"},
		}},
	}}
	want := []FluxSourceRef{
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "GitRepository", "flux-system", "platform"), Role: "source", Path: "spec.sources", Alias: "repo"},
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "OCIRepository", "shared", "charts"), Role: "source", Path: "spec.sources", Alias: "charts"},
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "HelmChart", "flux-system", "podinfo"), Role: "source", Path: "spec.sources", Alias: "chart"},
		{Ref: resourceid.NewRef("source.toolkit.fluxcd.io", "ExternalArtifact", "shared", "base"), Role: "source", Path: "spec.sources", Alias: "upstream"},
	}
	if got := FluxSourceReferences(gen); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}
}

func TestIsUpstreamFluxSource(t *testing.T) {
	for _, tc := range []struct {
		group, kind string
		want        bool
	}{
		{"source.toolkit.fluxcd.io", "HelmChart", true},
		{"source.toolkit.fluxcd.io", "ExternalArtifact", true},
		{"source.extensions.fluxcd.io", "ArtifactGenerator", true},
		{"source.toolkit.fluxcd.io", "GitRepository", false},
		{"example.com", "ExternalArtifact", false},
	} {
		if got := IsUpstreamFluxSource(tc.group, tc.kind); got != tc.want {
			t.Errorf("IsUpstreamFluxSource(%q, %q) = %v", tc.group, tc.kind, got)
		}
	}
}
