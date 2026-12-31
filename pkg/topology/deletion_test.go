package topology

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/ownership/ownershiptest"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestPreviewDeletionControllerPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, group, kind, finalizer string
		spec                         map[string]any
		membership                   ownership.MembershipState
		teardown, resources          bool
		destination                  string
	}{
		{"Argo local", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, ownership.MembersRecorded, true, true, "local"},
		{"Argo local uncached volume", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, ownership.MembersRecorded, true, false, "local"},
		{"Argo app of apps", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, ownership.MembersRecorded, true, true, "local"},
		{"Argo generator member", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, ownership.MembersRecorded, true, true, "local"},
		{"Argo StatefulSet member", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, ownership.MembersRecorded, true, true, "local"},
		{"Argo remote", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io/background", map[string]any{"destination": map[string]any{"name": "prod"}}, ownership.MembersRemote, true, false, "remote"},
		{"Argo moved to a remote cluster", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", map[string]any{"destination": map[string]any{"name": "prod"}}, ownership.MembersRecorded, true, false, "remote"},
		{"Argo unknown", "argoproj.io", "Application", "resources-finalizer.argocd.argoproj.io", nil, ownership.MembersUnreadable, true, false, "unknown"},
		{"Argo no finalizer", "argoproj.io", "Application", "", nil, ownership.MembersRecorded, false, false, ""},
		{"Flux prune", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": true}, ownership.MembersRecorded, true, true, "local"},
		{"Flux prunes a namespace", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": true}, ownership.MembersRecorded, true, true, "local"},
		{"Flux orphan", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": true, "deletionPolicy": "Orphan"}, ownership.MembersRecorded, false, false, ""},
		{"Flux suspended", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": true, "suspend": true}, ownership.MembersRecorded, false, false, ""},
		{"Flux Delete overrides prune", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": false, "deletionPolicy": "Delete"}, ownership.MembersRecorded, true, true, "local"},
		{"Flux remote", "kustomize.toolkit.fluxcd.io", "Kustomization", "finalizers.fluxcd.io", map[string]any{"prune": true, "kubeConfig": map[string]any{}}, ownership.MembersRemote, true, false, "remote"},
		{"Helm uninstall without inventory", "helm.toolkit.fluxcd.io", "HelmRelease", "finalizers.fluxcd.io", nil, ownership.MembersUnreadable, true, false, "local"},
		{"ResourceSet", "fluxcd.controlplane.io", "ResourceSet", "fluxcd.controlplane.io/finalizer", nil, ownership.MembersRecorded, true, true, "local"},
		{"ResourceSet no finalizer", "fluxcd.controlplane.io", "ResourceSet", "", nil, ownership.MembersRecorded, false, false, ""},
		{"ResourceSet disabled", "fluxcd.controlplane.io", "ResourceSet", "fluxcd.controlplane.io/finalizer", nil, ownership.MembersRecorded, false, false, ""},
		{"ResourceSet never applied", "fluxcd.controlplane.io", "ResourceSet", "fluxcd.controlplane.io/finalizer", nil, ownership.MembersUnreadable, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := resourceid.Ref{Group: tc.group, Kind: tc.kind, Namespace: "demo", Name: "root"}
			member := resourceid.Ref{Kind: "ConfigMap", Namespace: "demo", Name: "member"}
			switch tc.name {
			case "Argo local uncached volume":
				member.Kind = "PersistentVolumeClaim"
			case "Argo app of apps":
				member.Group, member.Kind = "argoproj.io", "Application"
			case "Argo generator member":
				member.Group, member.Kind = "source.extensions.fluxcd.io", "ArtifactGenerator"
			case "Argo moved to a remote cluster", "Flux prunes a namespace":
				member = resourceid.Ref{Kind: "Namespace", Name: "member"}
			case "Argo StatefulSet member":
				member.Group, member.Kind = "apps", "StatefulSet"
			}
			memberVersion := "v1"
			if member.Group != "" {
				memberVersion = member.Group + "/v1"
			}
			obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": tc.group + "/v1", "kind": tc.kind, "metadata": map[string]any{"name": "root", "namespace": "demo", "uid": "root", "resourceVersion": "1"}}}
			if tc.spec != nil {
				obj.Object["spec"] = tc.spec
			}
			if tc.finalizer != "" {
				obj.SetFinalizers([]string{tc.finalizer})
			}
			if tc.kind == "ResourceSet" && tc.membership == ownership.MembersRecorded {
				obj.Object["status"] = map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "demo_member__ConfigMap", "v": "v1"}}}}
			}
			if tc.name == "ResourceSet disabled" {
				obj.SetAnnotations(map[string]string{"fluxcd.controlplane.io/reconcile": "Disabled"})
			}
			w := ownershiptest.World{Resources: []ownership.ServedResource{
				{Group: tc.group, Version: "v1", Kind: tc.kind, Resource: "roots", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
			}, Objects: []ownershiptest.Object{{Ref: ref, APIVersion: tc.group + "/v1", UID: types.UID("root"), ResourceVersion: "1", Membership: tc.membership, Members: []resourceid.Ref{member}}, {Ref: member, APIVersion: memberVersion, UID: "member"}}}
			if member.GroupKind() != ref.GroupKind() {
				w.Resources = append(w.Resources, ownership.ServedResource{Group: member.Group, Version: "v1", Kind: member.Kind, Resource: strings.ToLower(member.Kind) + "s", Namespaced: member.Namespace != "", Verbs: []string{"get", "list", "watch", "delete"}})
			}
			if tc.name == "Argo local uncached volume" {
				w.Objects = w.Objects[:1]
			}
			s, _ := ownershiptest.Scan(w).Begin()
			p := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), obj)
			if !p.RootResolved || (p.ControllerTeardown != nil) != tc.teardown {
				t.Fatalf("preview = %+v", p)
			}
			if tc.teardown && (p.ControllerTeardown.Destination != tc.destination || (len(p.ControllerTeardown.Resources) > 0) != tc.resources) {
				t.Fatalf("teardown = %+v", p.ControllerTeardown)
			}
			if tc.kind == "ResourceSet" && tc.teardown && (p.ControllerTeardown.Controller != "Flux Operator" || p.ControllerTeardown.Action != "prune" || len(p.NotEnumerated) != 0) {
				t.Fatalf("teardown = %+v, not enumerated %v", p.ControllerTeardown, p.NotEnumerated)
			}
			if tc.kind == "ResourceSet" && !tc.teardown && len(p.NotEnumerated) != 0 {
				t.Fatalf("not enumerated = %v, want nothing for a finalizer the operator only releases", p.NotEnumerated)
			}
			if len(p.Dependents) != 0 {
				t.Fatalf("inventory became garbage collection: %+v", p)
			}
			wantStorageRisk := tc.teardown && (!tc.resources || tc.destination != "local" || member.Kind == "Application" || member.Kind == "ArtifactGenerator" || member.Kind == "StatefulSet" || member.Kind == "Namespace")
			if (tc.name == "Argo app of apps" || tc.name == "Argo generator member") && !strings.Contains(strings.Join(p.NotEnumerated, " "), "dependent GitOps managers") {
				t.Fatalf("nested controller cleanup hidden: %+v", p)
			}
			if named := strings.Contains(strings.Join(p.NotEnumerated, " "), "namespaces if they are deleted: member"); named != (tc.name == "Flux prunes a namespace") {
				t.Fatalf("not enumerated = %v", p.NotEnumerated)
			}
			if p.MayReclaimStorage != wantStorageRisk {
				t.Fatalf("controller storage risk = %v, want %v", p.MayReclaimStorage, wantStorageRisk)
			}
		})
	}
}

func TestPreviewDeletionRootIncarnationAndOrphanPolicy(t *testing.T) {
	w := ownershiptest.Fixture()
	var root ownershiptest.Object
	for _, o := range w.Objects {
		if o.Ref.Kind == "Deployment" && o.Ref.Name == "web" && o.Ref.Namespace == "alpha" {
			root = o
			break
		}
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": root.APIVersion, "kind": root.Ref.Kind}}
	obj.SetName(root.Ref.Name)
	obj.SetNamespace(root.Ref.Namespace)
	obj.SetUID(root.UID)
	obj.SetResourceVersion(root.ResourceVersion)
	for _, mismatch := range []string{"uid", "resourceVersion", "orphan"} {
		t.Run(mismatch, func(t *testing.T) {
			u := obj.DeepCopy()
			if mismatch == "uid" {
				u.SetUID("replacement")
			}
			if mismatch == "resourceVersion" {
				u.SetResourceVersion("new")
			}
			if mismatch == "orphan" {
				u.SetFinalizers([]string{metav1.FinalizerOrphanDependents})
			}
			s, _ := ownershiptest.Scan(w).Begin()
			p := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), u)
			if mismatch == "uid" {
				if p.RootResolved || p.UnavailableReason == "" {
					t.Fatalf("mismatched preview %+v", p)
				}
				return
			}
			if mismatch == "resourceVersion" {
				if !p.RootResolved {
					t.Fatalf("status lag refused %+v", p)
				}
				return
			}
			if p.Propagation != "Orphan" || len(p.Dependents) == 0 || !p.RootResolved {
				t.Fatalf("orphan preview %+v", p)
			}
		})
	}
}

func TestPreviewDeletionStorageLimitIsExplicit(t *testing.T) {
	for _, kind := range []string{"PersistentVolumeClaim", "PersistentVolume"} {
		ns := ""
		if kind == "PersistentVolumeClaim" {
			ns = "demo"
		}
		ref := resourceid.Ref{Kind: kind, Namespace: ns, Name: "data"}
		w := ownershiptest.World{Resources: []ownership.ServedResource{{Version: "v1", Kind: kind, Resource: strings.ToLower(kind) + "s", Namespaced: ns != "", Verbs: []string{"get", "list", "watch", "delete"}}}, Objects: []ownershiptest.Object{{Ref: ref, APIVersion: "v1", UID: "data"}}}
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": kind}}
		obj.SetNamespace(ns)
		obj.SetName("data")
		obj.SetUID("data")
		session, _ := ownershiptest.Scan(w).Begin()
		p := PreviewDeletion(context.Background(), ownership.NewView(session, ownership.Unrestricted()), obj)
		if !p.MayReclaimStorage || !strings.Contains(strings.Join(p.NotEnumerated, " "), "storage/data") {
			t.Fatalf("storage consequence hidden: %+v", p)
		}
	}
}

func TestPreviewDeletionWarnsForDependentStorage(t *testing.T) {
	for _, kind := range []string{"Pod", "StatefulSet"} {
		apiVersion, group := "v1", ""
		if kind == "StatefulSet" {
			apiVersion, group = "apps/v1", "apps"
		}
		root := ownershiptest.Object{Ref: resourceid.Ref{Group: group, Kind: kind, Namespace: "demo", Name: "root"}, APIVersion: apiVersion, UID: "root"}
		pvc := ownershiptest.Object{Ref: resourceid.Ref{Kind: "PersistentVolumeClaim", Namespace: "demo", Name: "data"}, APIVersion: "v1", UID: "data", OwnerReferences: []metav1.OwnerReference{root.OwnerRef(false)}}
		w := ownershiptest.World{Resources: []ownership.ServedResource{
			{Group: group, Version: "v1", Kind: kind, Resource: strings.ToLower(kind) + "s", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
			{Version: "v1", Kind: "PersistentVolumeClaim", Resource: "persistentvolumeclaims", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
		}, Objects: []ownershiptest.Object{root, pvc}}
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": "root", "namespace": "demo", "uid": "root"}}}
		s, _ := ownershiptest.Scan(w).Begin()
		p := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), obj)
		if len(p.Dependents) != 1 || !p.MayReclaimStorage || !strings.Contains(strings.Join(p.NotEnumerated, " "), "storage/data") {
			t.Fatalf("%s storage consequence hidden: %+v", kind, p)
		}
	}
}

func TestPreviewDeletionRejectsUnknownArgoFinalizerSuffix(t *testing.T) {
	ref := resourceid.Ref{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "shop"}
	member := resourceid.Ref{Kind: "ConfigMap", Namespace: "demo", Name: "cfg"}
	w := ownershiptest.World{
		Resources: []ownership.ServedResource{
			{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Resource: "applications", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
			{Version: "v1", Kind: "ConfigMap", Resource: "configmaps", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
		},
		Objects: []ownershiptest.Object{
			{Ref: ref, APIVersion: "argoproj.io/v1alpha1", UID: "app", ResourceVersion: "1", Membership: ownership.MembersRecorded, Members: []resourceid.Ref{member}},
			{Ref: member, APIVersion: "v1", UID: "cfg"},
		},
	}
	mkApp := func(finalizers ...string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": map[string]any{"name": "shop", "namespace": "argocd", "uid": "app", "resourceVersion": "1"},
			"spec":     map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}},
		}}
		obj.SetFinalizers(finalizers)
		return obj
	}
	s, _ := ownershiptest.Scan(w).Begin()
	combined := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), mkApp("resources-finalizer.argocd.argoproj.io", "resources-finalizer.argocd.argoproj.io/custom"))
	if combined.ControllerTeardown == nil || !strings.Contains(strings.Join(combined.NotEnumerated, " "), "other finalizers") {
		t.Fatalf("combined unknown Argo suffix lost warning: %+v", combined)
	}
	onlyUnknown := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), mkApp("resources-finalizer.argocd.argoproj.io/custom"))
	if onlyUnknown.ControllerTeardown != nil || !strings.Contains(strings.Join(onlyUnknown.NotEnumerated, " "), "unrecognized finalizers") {
		t.Fatalf("unknown Argo suffix treated as teardown: %+v", onlyUnknown)
	}
}

func TestPreviewDeletionFlagsMismatchedFluxFinalizer(t *testing.T) {
	for _, tc := range []struct {
		name, group, kind, resource, ownFinalizer, otherFinalizer string
		spec                                                      map[string]any
	}{
		{"Kustomization with Helm finalizer", "kustomize.toolkit.fluxcd.io", "Kustomization", "kustomizations", "finalizers.kustomize.toolkit.fluxcd.io", "finalizers.helm.toolkit.fluxcd.io", map[string]any{"prune": true}},
		{"HelmRelease with Kustomization finalizer", "helm.toolkit.fluxcd.io", "HelmRelease", "helmreleases", "finalizers.helm.toolkit.fluxcd.io", "finalizers.kustomize.toolkit.fluxcd.io", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := resourceid.Ref{Group: tc.group, Kind: tc.kind, Namespace: "flux-system", Name: "app"}
			cfg := resourceid.Ref{Kind: "ConfigMap", Namespace: "demo", Name: "cfg"}
			pvc := resourceid.Ref{Kind: "PersistentVolumeClaim", Namespace: "demo", Name: "data"}
			w := ownershiptest.World{
				Resources: []ownership.ServedResource{
					{Group: tc.group, Version: "v1", Kind: tc.kind, Resource: tc.resource, Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
					{Version: "v1", Kind: "ConfigMap", Resource: "configmaps", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
					{Version: "v1", Kind: "PersistentVolumeClaim", Resource: "persistentvolumeclaims", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
				},
				Objects: []ownershiptest.Object{
					{Ref: ref, APIVersion: tc.group + "/v1", UID: "flux", ResourceVersion: "1", Membership: ownership.MembersRecorded, Members: []resourceid.Ref{cfg, pvc}},
					{Ref: cfg, APIVersion: "v1", UID: "cfg"},
					{Ref: pvc, APIVersion: "v1", UID: "pvc"},
				},
			}
			mkObj := func(finalizers ...string) *unstructured.Unstructured {
				obj := &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": tc.group + "/v1", "kind": tc.kind,
					"metadata": map[string]any{"name": "app", "namespace": "flux-system", "uid": "flux", "resourceVersion": "1"},
				}}
				if tc.spec != nil {
					obj.Object["spec"] = tc.spec
				}
				obj.SetFinalizers(finalizers)
				return obj
			}
			s, _ := ownershiptest.Scan(w).Begin()
			for _, finalizers := range [][]string{{"finalizers.fluxcd.io", tc.otherFinalizer}, {tc.otherFinalizer}} {
				got := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), mkObj(finalizers...))
				if got.ControllerTeardown == nil || len(got.ControllerTeardown.Resources) != 2 || !got.MayReclaimStorage {
					t.Fatalf("mismatched Flux finalizer %v dropped teardown/inventory/storage risk: %+v", finalizers, got)
				}
				if !strings.Contains(strings.Join(got.NotEnumerated, " "), "other finalizers") {
					t.Fatalf("mismatched Flux finalizer %v lost other-finalizer warning: %+v", finalizers, got)
				}
			}
			own := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), mkObj(tc.ownFinalizer))
			if own.ControllerTeardown == nil || len(own.ControllerTeardown.Resources) != 2 || !own.MayReclaimStorage || strings.Contains(strings.Join(own.NotEnumerated, " "), "finalizer") {
				t.Fatalf("matching controller-specific Flux finalizer unexpected preview: %+v", own)
			}
		})
	}
	t.Run("ResourceSet with foreign finalizer", func(t *testing.T) {
		ref := resourceid.Ref{Group: "fluxcd.controlplane.io", Kind: "ResourceSet", Namespace: "flux-system", Name: "tenants"}
		pvc := resourceid.Ref{Kind: "PersistentVolumeClaim", Namespace: "demo", Name: "data"}
		w := ownershiptest.World{
			Resources: []ownership.ServedResource{
				{Group: "fluxcd.controlplane.io", Version: "v1", Kind: "ResourceSet", Resource: "resourcesets", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
				{Version: "v1", Kind: "PersistentVolumeClaim", Resource: "persistentvolumeclaims", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
			},
			Objects: []ownershiptest.Object{
				{Ref: ref, APIVersion: "fluxcd.controlplane.io/v1", UID: "rs", ResourceVersion: "1", Membership: ownership.MembersRecorded, Members: []resourceid.Ref{pvc}},
				{Ref: pvc, APIVersion: "v1", UID: "pvc"},
			},
		}
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "fluxcd.controlplane.io/v1", "kind": "ResourceSet",
			"metadata": map[string]any{"name": "tenants", "namespace": "flux-system", "uid": "rs", "resourceVersion": "1"},
			"status":   map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "demo_data__PersistentVolumeClaim", "v": "v1"}}}},
		}}
		obj.SetFinalizers([]string{"example.com/hold"})
		s, _ := ownershiptest.Scan(w).Begin()
		got := PreviewDeletion(context.Background(), ownership.NewView(s, ownership.Unrestricted()), obj)
		if got.ControllerTeardown == nil || len(got.ControllerTeardown.Resources) != 1 || !got.MayReclaimStorage {
			t.Fatalf("ResourceSet with foreign finalizer dropped teardown/storage risk: %+v", got)
		}
		if !strings.Contains(strings.Join(got.NotEnumerated, " "), "other finalizers") {
			t.Fatalf("ResourceSet with foreign finalizer lost other-finalizer warning: %+v", got)
		}
	})
	t.Run("finalizer-free propagation policies", func(t *testing.T) {
		pvc := resourceid.Ref{Kind: "PersistentVolumeClaim", Namespace: "demo", Name: "data"}
		for _, tc := range []struct {
			name, group, kind, resource string
			spec, status                map[string]any
			wantOnHeld                  bool
		}{
			{"Kustomization", "kustomize.toolkit.fluxcd.io", "Kustomization", "kustomizations", map[string]any{"prune": true}, map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "demo_data__PersistentVolumeClaim", "v": "v1"}}}}, true},
			{"HelmRelease", "helm.toolkit.fluxcd.io", "HelmRelease", "helmreleases", nil, map[string]any{"storageNamespace": "flux-system"}, true},
			{"ResourceSet", "fluxcd.controlplane.io", "ResourceSet", "resourcesets", nil, map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "demo_data__PersistentVolumeClaim", "v": "v1"}}}}, true},
			{"Argo Application", "argoproj.io", "Application", "applications", map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc"}}, nil, false},
		} {
			ref := resourceid.Ref{Group: tc.group, Kind: tc.kind, Namespace: "flux-system", Name: "app"}
			w := ownershiptest.World{
				Resources: []ownership.ServedResource{
					{Group: tc.group, Version: "v1", Kind: tc.kind, Resource: tc.resource, Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
					{Version: "v1", Kind: "PersistentVolumeClaim", Resource: "persistentvolumeclaims", Namespaced: true, Verbs: []string{"get", "list", "watch", "delete"}},
				},
				Objects: []ownershiptest.Object{
					{Ref: ref, APIVersion: tc.group + "/v1", UID: "root", ResourceVersion: "1", Membership: ownership.MembersRecorded, Members: []resourceid.Ref{pvc}},
					{Ref: pvc, APIVersion: "v1", UID: "pvc"},
				},
			}
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.group + "/v1", "kind": tc.kind,
				"metadata": map[string]any{"name": "app", "namespace": "flux-system", "uid": "root", "resourceVersion": "1"},
			}}
			if tc.spec != nil {
				obj.Object["spec"] = tc.spec
			}
			if tc.status != nil {
				obj.Object["status"] = tc.status
			}
			s, _ := ownershiptest.Scan(w).Begin()
			for _, policy := range []metav1.DeletionPropagation{metav1.DeletePropagationBackground, metav1.DeletePropagationForeground, metav1.DeletePropagationOrphan} {
				got := PreviewDeletionWithPropagation(context.Background(), ownership.NewView(s, ownership.Unrestricted()), obj, policy)
				want := tc.wantOnHeld && policy != metav1.DeletePropagationBackground
				if (got.ControllerTeardown != nil) != want {
					t.Fatalf("%s (%s): ControllerTeardown present = %v, want %v (%+v)", tc.name, policy, got.ControllerTeardown != nil, want, got)
				}
				if want && !got.MayReclaimStorage {
					t.Fatalf("%s (%s): lost storage risk: %+v", tc.name, policy, got)
				}
			}
		}
	})
}
