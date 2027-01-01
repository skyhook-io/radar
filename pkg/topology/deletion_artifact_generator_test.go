package topology

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/ownership/ownershiptest"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type namespacesDenied struct{}

func (namespacesDenied) CanRead(kind resourceid.GroupKind, _ string) ownership.Decision {
	if kind.Kind == "Namespace" {
		return ownership.Denied
	}
	return ownership.Allowed
}
func (namespacesDenied) Namespaces() ([]string, bool) { return nil, true }

func TestPreviewDeletionArtifactGenerator(t *testing.T) {
	const group = "source.extensions.fluxcd.io"
	generator := resourceid.Ref{Group: group, Kind: "ArtifactGenerator", Namespace: "flux-system", Name: "tenants"}
	artifact := resourceid.Ref{Group: "source.toolkit.fluxcd.io", Kind: "ExternalArtifact", Namespace: "tenant-a", Name: "app"}
	namespace := resourceid.Ref{Kind: "Namespace", Name: "tenant-a"}
	verbs := []string{"get", "list", "watch", "delete"}
	world := ownershiptest.World{
		Resources: []ownership.ServedResource{
			{Group: group, Version: "v1beta1", Kind: "ArtifactGenerator", Resource: "artifactgenerators", Namespaced: true, Verbs: verbs},
			{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "ExternalArtifact", Resource: "externalartifacts", Namespaced: true, Verbs: verbs},
			{Version: "v1", Kind: "Namespace", Resource: "namespaces", Verbs: verbs},
		},
		Objects: []ownershiptest.Object{
			{Ref: generator, APIVersion: group + "/v1beta1", UID: "root", ResourceVersion: "1"},
			{Ref: artifact, APIVersion: "source.toolkit.fluxcd.io/v1", UID: "artifact"},
			{Ref: resourceid.Ref{Group: artifact.Group, Kind: artifact.Kind, Namespace: "flux-system", Name: "shared"}, APIVersion: "source.toolkit.fluxcd.io/v1", UID: "shared"},
			{Ref: namespace, APIVersion: "v1", UID: "namespace"},
		},
	}
	recorded := []any{
		map[string]any{"kind": "ExternalArtifact", "namespace": "tenant-a", "name": "app"},
		map[string]any{"kind": "Namespace", "name": "tenant-a"},
	}
	const contents = "everything inside these namespaces if they are deleted: tenant-a"
	for _, tc := range []struct {
		name        string
		prune       bool
		inventory   []any
		finalizers  []string
		annotations map[string]string
		access      ownership.Access
		resources   []string
		contents    bool
	}{
		{name: "prunes namespaces", prune: true, inventory: recorded, resources: []string{"Namespace", "ExternalArtifact"}, contents: true},
		{name: "a paused generator still prunes", prune: true, inventory: recorded, annotations: map[string]string{group + "/reconcile": "disabled"}, resources: []string{"Namespace", "ExternalArtifact"}, contents: true},
		{name: "names namespaces the caller can't read", prune: true, inventory: recorded, access: namespacesDenied{}, resources: []string{"ExternalArtifact"}, contents: true},
		{name: "keeps namespaces", inventory: recorded, resources: []string{"ExternalArtifact"}},
		{name: "entry without a kind or namespace", inventory: []any{map[string]any{"name": "shared"}}, resources: []string{"ExternalArtifact"}},
		{name: "nothing generated", prune: true},
		{name: "no finalizer", prune: true, inventory: recorded, finalizers: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": group + "/v1beta1", "kind": "ArtifactGenerator",
				"metadata": map[string]any{"name": "tenants", "namespace": "flux-system", "uid": "root", "resourceVersion": "1"},
				"spec":     map[string]any{"managedNamespaces": map[string]any{"prune": tc.prune}},
				"status":   map[string]any{"inventory": tc.inventory},
			}}
			obj.SetAnnotations(tc.annotations)
			obj.SetFinalizers([]string{group + "/finalizer"})
			if tc.finalizers != nil {
				obj.SetFinalizers(tc.finalizers)
			}
			access := ownership.Unrestricted()
			if tc.access != nil {
				access = tc.access
			}
			s, _ := ownershiptest.Scan(world).Begin()
			p := PreviewDeletion(context.Background(), ownership.NewView(s, access), obj)
			if wantTeardown := len(tc.inventory) > 0 && tc.finalizers == nil; (p.ControllerTeardown != nil) != wantTeardown {
				t.Fatalf("teardown = %+v, want one: %v", p.ControllerTeardown, wantTeardown)
			}
			if p.ControllerTeardown != nil {
				if p.ControllerTeardown.Controller != "source-watcher" || p.ControllerTeardown.Action != "prune" || p.ControllerTeardown.Destination != "local" {
					t.Errorf("teardown = %+v", p.ControllerTeardown)
				}
				var kinds []string
				for _, r := range p.ControllerTeardown.Resources {
					kinds = append(kinds, r.Kind)
				}
				if !slices.Equal(kinds, tc.resources) {
					t.Errorf("resources = %v, want %v", kinds, tc.resources)
				}
			}
			if slices.Contains(p.NotEnumerated, contents) != tc.contents {
				t.Errorf("not enumerated = %v, want namespace contents: %v", p.NotEnumerated, tc.contents)
			}
			if strings.Contains(strings.Join(p.NotEnumerated, " "), "finalizers") {
				t.Errorf("source-watcher's own finalizer reads as foreign: %v", p.NotEnumerated)
			}
		})
	}
}

func TestPreviewDeletionNamesPrunedNamespaces(t *testing.T) {
	var many []ownership.Observation
	for i := range maxPrunedNamespaces + 2 {
		many = append(many, ownership.Observation{Ref: resourceid.Ref{Kind: "Namespace", Name: fmt.Sprintf("tenant-%02d", i)}})
	}
	names := prunedNamespaces(&unstructured.Unstructured{Object: map[string]any{}}, append(many, many[0], ownership.Observation{Ref: resourceid.Ref{Kind: "ConfigMap", Namespace: "a", Name: "b"}}))
	if len(names) != maxPrunedNamespaces+1 || names[0] != "tenant-00" || names[maxPrunedNamespaces] != "+2 more" {
		t.Errorf("names = %v", names)
	}
}
