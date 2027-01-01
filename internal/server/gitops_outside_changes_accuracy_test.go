package server

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/topology"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/apimachinery/pkg/util/managedfields/managedfieldstest"
)

// The API server's own field manager writes the entries, so the test follows
// Kubernetes' ownership rules rather than a hand-written guess at them.
func TestClassifyOutsideObjectLeavesOutFieldsFluxAlsoOwns(t *testing.T) {
	replicas := func(n int64) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": "api", "namespace": "prod"}, "spec": map[string]any{"replicas": n}}}
	}
	fm := managedfieldstest.NewTestFieldManager(managedfields.NewDeducedTypeConverter(), schema.FromAPIVersionAndKind("apps/v1", "Deployment"))
	check := func(step string, want []string) {
		t.Helper()
		out, _, _ := classifyOutsideObject(fm.Live().(*unstructured.Unstructured), helmOwner, fluxHelmOwner(nil), nil)
		var got []string
		for _, c := range out.Changes {
			got = append(got, c.Paths...)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: paths = %v, want %v", step, got, want)
		}
	}
	for _, step := range []struct {
		name  string
		write func() error
		want  []string
	}{
		{"flux installs 3", func() error { return fm.Apply(replicas(3), "helm-controller", true) }, nil},
		{"kubectl sets 5", func() error { return fm.Update(replicas(5), "kubectl-edit") }, []string{"spec.replicas"}},
		{"git catches up at 5", func() error { return fm.Apply(replicas(5), "helm-controller", true) }, nil},
		{"kubectl sets 7", func() error { return fm.Update(replicas(7), "kubectl-edit") }, []string{"spec.replicas"}},
	} {
		if err := step.write(); err != nil {
			t.Fatal(err)
		}
		check(step.name, step.want)
	}
}

// Set members are owned one by one: a finalizer a person added is an edit even
// when Flux owns another finalizer in the same list.
func TestClassifyOutsideObjectKeepsASetMemberFluxDoesNotOwn(t *testing.T) {
	entry := func(manager string, op metav1.ManagedFieldsOperationType, members ...string) metav1.ManagedFieldsEntry {
		set := map[string]any{}
		for _, m := range members {
			set[fmt.Sprintf("v:%q", m)] = map[string]any{}
		}
		return fieldsEntry(t, manager, op, map[string]any{"f:metadata": map[string]any{"f:finalizers": set}})
	}
	flux := entry("helm-controller", metav1.ManagedFieldsOperationApply, "example.io/flux")
	for name, tc := range map[string]struct {
		member string
		want   int
	}{"own member": {"example.io/keep", 1}, "shared member": {"example.io/flux", 0}} {
		obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{flux, entry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, tc.member)})
		if out, _, _ := classifyOutsideObject(obj, helmOwner, fluxHelmOwner(nil), nil); len(out.Changes) != tc.want {
			t.Errorf("%s: changes = %+v, want %d", name, out.Changes, tc.want)
		}
	}
}

// The same path can name another field in another version, so ownership is
// compared only between entries written in the same one.
func TestClassifyOutsideObjectComparesOwnershipWithinAnAPIVersion(t *testing.T) {
	paused := map[string]any{"f:spec": map[string]any{"f:paused": map[string]any{}}}
	flux := fieldsEntry(t, "helm-controller", metav1.ManagedFieldsOperationApply, paused)
	hand := fieldsEntry(t, "kubectl-edit", metav1.ManagedFieldsOperationUpdate, paused)
	flux.APIVersion, hand.APIVersion = "example.io/v1", "example.io/v2"
	out, _, _ := classifyOutsideObject(evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{flux, hand}), helmOwner, fluxHelmOwner(nil), nil)
	if len(out.Changes) != 1 {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

// Flux reads IfNotPresent from the desired manifest, so a live annotation,
// possibly added by hand, is not an opt-out.
func TestClassifyOutsideObjectLiveIfNotPresentIsUnconfirmed(t *testing.T) {
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{fieldsEntry(t, "kubectl-set", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:paused": map[string]any{}}})})
	obj.SetAnnotations(map[string]string{"kustomize.toolkit.fluxcd.io/ssa": "IfNotPresent"})
	owner := &topology.ResourceRef{Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}
	out, _, _ := classifyOutsideObject(obj, owner, kustomizationRoot(), nil)
	if len(out.Changes) != 1 || out.Changes[0].Outcome != "unconfirmed" {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func onePage(items int) outsideLister {
	return func(context.Context, schema.GroupVersionResource, string, metav1.ListOptions) (*metav1.PartialObjectMetadataList, error) {
		l := &metav1.PartialObjectMetadataList{}
		for i := range items {
			l.Items = append(l.Items, metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("o%d", i), Namespace: "team"}})
		}
		return l, nil
	}
}

// Once the time limit passes, no further object is read with the expired
// context, and the answer says it stopped, even on the last object.
func TestListOutsideObjectsStopsAtTheTimeLimitInsideAPage(t *testing.T) {
	for _, items := range []int{3, 1} {
		var cov outsideCoverage
		visits := 0
		listOutsideObjects(context.Background(), onePage(items), []outsideListGroup{{GVR: deploymentsGVR, Kind: "Deployment", Namespace: "team"}}, "x=y",
			outsideLimits{Lists: 40, Objects: 100, Timeout: 200 * time.Millisecond}, &cov, func(ctx context.Context, _ outsideListGroup, _ *unstructured.Unstructured) {
				visits++
				<-ctx.Done()
			})
		if visits != 1 || !cov.Truncated {
			t.Errorf("%d items: visits = %d, coverage = %+v", items, visits, cov)
		}
	}
}

// A denial is the user's only when their own access was refused: without
// sign-in the reads are Radar's, and with it Radar's ceiling can refuse a read
// the user is allowed.
func TestListOutsideObjectsNamesWhoseAccessWasDenied(t *testing.T) {
	setConstrainedImpersonation(t)
	resource := schema.GroupResource{Resource: "services"}
	ceiling := apierrors.NewForbidden(resource, "", nil)
	ceiling.ErrStatus.Reason = k8s.ErrorCodeRadarCeiling
	errs := map[string]error{"services": ceiling, "deployments": apierrors.NewForbidden(resource, "", nil)}
	list := func(_ context.Context, gvr schema.GroupVersionResource, _ string, _ metav1.ListOptions) (*metav1.PartialObjectMetadataList, error) {
		return nil, errs[gvr.Resource]
	}
	groups := []outsideListGroup{{GVR: deploymentsGVR, Kind: "Deployment", Namespace: "team"}, {GVR: servicesGVR, Kind: "Service", Namespace: "team"}}
	signedIn := auth.ContextWithUser(context.Background(), &auth.User{Username: "alice"})
	for name, tc := range map[string]struct {
		ctx  context.Context
		want []outsideDenied
	}{
		"no sign-in": {context.Background(), []outsideDenied{{Resource: "deployments", Namespace: "team", By: "radar"}, {Resource: "services", Namespace: "team", By: "radar"}}},
		"signed in":  {signedIn, []outsideDenied{{Resource: "deployments", Namespace: "team", By: "user"}, {Resource: "services", Namespace: "team", By: "radar"}}},
	} {
		var cov outsideCoverage
		listOutsideObjects(tc.ctx, list, groups, "x=y", defaultOutsideLimits, &cov, func(context.Context, outsideListGroup, *unstructured.Unstructured) {})
		if !reflect.DeepEqual(cov.Denied, tc.want) || len(cov.Failed) != 0 {
			t.Errorf("%s: coverage = %+v, want denied %+v", name, cov, tc.want)
		}
	}
}
