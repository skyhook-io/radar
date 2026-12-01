package facts

import (
	"context"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/ownership/ownershiptest"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

var (
	gcVerbs = []string{"get", "list", "watch", "delete"}

	scopeScale  = Scope{Autoscaler: true, GitOps: true}
	scopeGitOps = Scope{GitOps: true}

	servedHPA  = ownership.ServedResource{Group: "autoscaling", Version: "v2", Kind: "HorizontalPodAutoscaler", Resource: "horizontalpodautoscalers", Namespaced: true, Verbs: gcVerbs}
	servedKEDA = ownership.ServedResource{Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledObject", Resource: "scaledobjects", Namespaced: true, Verbs: gcVerbs}
	servedVPA  = ownership.ServedResource{Group: "autoscaling.k8s.io", Version: "v1", Kind: "VerticalPodAutoscaler", Resource: "verticalpodautoscalers", Namespaced: true, Verbs: gcVerbs}
	servedSTS  = ownership.ServedResource{Group: "apps", Version: "v1", Kind: "StatefulSet", Resource: "statefulsets", Namespaced: true, Verbs: gcVerbs}
	servedCJ   = ownership.ServedResource{Group: "batch", Version: "v1", Kind: "CronJob", Resource: "cronjobs", Namespaced: true, Verbs: gcVerbs}
	servedArgo = ownership.ServedResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Resource: "applications", Namespaced: true, Verbs: gcVerbs}
	servedFlux = ownership.ServedResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Resource: "kustomizations", Namespaced: true, Verbs: gcVerbs}
	servedHelm = ownership.ServedResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Resource: "helmreleases", Namespaced: true, Verbs: gcVerbs}
)

// worldSession wraps ownershiptest.Scan to reuse its catalog, collection,
// controller-chain, and recording-manager semantics while supplying spec-bearing
// runtime objects (HPA/KEDA scaleTargetRef, Argo/Flux sync policies).
type worldSession struct {
	relations.Session
	specs         map[resourceid.Ref]runtime.Object
	indexedGaps   map[resourceid.GroupKind][]ownership.Gap
	validateErr   error
	indexedCalled map[resourceid.GroupKind]int
}

func (s *worldSession) ValidateCaches() error { return s.validateErr }

func (s *worldSession) Borrow(ref resourceid.Ref) (runtime.Object, ownership.ObjectRead) {
	obj, read := s.Session.Borrow(ref)
	if read.State == ownership.Present {
		if spec, ok := s.specs[ref]; ok {
			return spec, read
		}
	}
	return obj, read
}

func (s *worldSession) Indexed(gk resourceid.GroupKind, index string, keys []string, scope ownership.SearchScope) relations.IndexedRead {
	s.indexedCalled[gk]++
	read := s.Session.Indexed(gk, index, keys, scope)
	for i := range read.Objects {
		if spec, ok := s.specs[read.Objects[i].Ref]; ok {
			read.Objects[i].Object = spec
		}
	}
	read.Gaps = append(read.Gaps, s.indexedGaps[gk]...)
	return read
}

// fixture builds an ownershiptest.World with core workload + HPA resources plus
// any requested optional kinds and spec-bearing objects.
type fixture struct {
	world       ownershiptest.World
	specs       map[resourceid.Ref]runtime.Object
	indexedGaps map[resourceid.GroupKind][]ownership.Gap
	validateErr error
}

func newFixture(extra ...ownership.ServedResource) *fixture {
	base := []ownership.ServedResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespaced: true, Verbs: gcVerbs},
		servedSTS, servedCJ, servedHPA,
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Resource: "rollouts", Namespaced: true, Verbs: gcVerbs},
		{Group: "example.io", Version: "v1", Kind: "Widget", Resource: "widgets", Namespaced: true, Verbs: gcVerbs},
	}
	return &fixture{
		world: ownershiptest.World{
			Resources:  append(base, extra...),
			Collection: map[resourceid.GroupKind]ownershiptest.Collection{},
		},
		specs:       map[resourceid.Ref]runtime.Object{},
		indexedGaps: map[resourceid.GroupKind][]ownership.Gap{},
	}
}

func (f *fixture) add(ref resourceid.Ref, apiVersion string, obj runtime.Object, labels, annotations map[string]string, owners ...metav1.OwnerReference) ownershiptest.Object {
	uid := types.UID("uid-" + ref.Namespace + "-" + ref.Name)
	if m, ok := obj.(metav1.Object); ok && m.GetUID() != "" {
		uid = m.GetUID()
	}
	o := ownershiptest.Object{
		Ref:             ref,
		APIVersion:      apiVersion,
		UID:             uid,
		Labels:          labels,
		Annotations:     annotations,
		OwnerReferences: owners,
	}
	f.world.Objects = append(f.world.Objects, o)
	if obj != nil {
		f.specs[ref] = obj
	}
	return o
}

func (f *fixture) addManager(ref resourceid.Ref, state ownership.MembershipState, spec *unstructured.Unstructured, members ...resourceid.Ref) {
	o := ownershiptest.Object{
		Ref:                  ref,
		APIVersion:           spec.GetAPIVersion(),
		UID:                  types.UID("uid-" + ref.Name),
		Membership:           state,
		Members:              members,
		DestinationNamespace: "prod",
	}
	f.world.Objects = append(f.world.Objects, o)
	f.specs[ref] = spec
}

func (f *fixture) session(t *testing.T) *worldSession {
	t.Helper()
	raw, err := ownershiptest.Scan(f.world).Begin()
	if err != nil {
		t.Fatalf("ownershiptest.Scan.Begin: %v", err)
	}
	return &worldSession{
		Session:       raw.(relations.Session),
		specs:         f.specs,
		indexedGaps:   f.indexedGaps,
		validateErr:   f.validateErr,
		indexedCalled: map[resourceid.GroupKind]int{},
	}
}

func readerFor(s ownership.ReadSession, stillBound func(context.Context) bool) *Reader {
	return &Reader{
		openSession: func(context.Context) (ownership.ReadSession, error) { return s, nil },
		stillBound:  stillBound,
	}
}

func makeDeployment(ns, name string, uid types.UID, annotations, labels map[string]string, owners ...metav1.OwnerReference) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: uid, Annotations: annotations, Labels: labels, OwnerReferences: owners},
	}
}

func makeHPA(ns, name, targetAPIVersion, targetKind, targetName string) *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name)},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: targetAPIVersion, Kind: targetKind, Name: targetName},
			MaxReplicas:    10,
		},
	}
}

func makeScaledObject(ns, name, targetAPIVersion, targetKind, targetName string) *unstructured.Unstructured {
	targetRef := map[string]any{"name": targetName}
	if targetAPIVersion != "" {
		targetRef["apiVersion"] = targetAPIVersion
	}
	if targetKind != "" {
		targetRef["kind"] = targetKind
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "keda.sh/v1alpha1",
		"kind":       "ScaledObject",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": "uid-" + name},
		"spec":       map[string]any{"scaleTargetRef": targetRef},
	}}
}

func makeArgoApp(ns, name string, automated map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}}
	if automated != nil {
		spec["syncPolicy"] = map[string]any{"automated": automated}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": "uid-" + name},
		"spec":       spec,
	}}
}

func makeFluxKustomization(ns, name string, prune, suspend bool) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
		"kind":       "Kustomization",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": "uid-" + name},
		"spec":       map[string]any{"prune": prune, "suspend": suspend},
	}}
}

func makeFluxHelmRelease(ns, name, driftMode string, suspend bool) *unstructured.Unstructured {
	spec := map[string]any{"suspend": suspend}
	if driftMode != "" {
		spec["driftDetection"] = map[string]any{"mode": driftMode}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       "HelmRelease",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": "uid-" + name},
		"spec":       spec,
	}}
}

func exactAccessFn(fn func(group, resource, namespace, verb string) (bool, bool)) func(*ownership.Catalog) ownership.Access {
	return func(c *ownership.Catalog) ownership.Access { return NewExactAccess(c, fn) }
}

func TestScopeSelectionAndTargetValidation(t *testing.T) {
	// Empty scope never opens a session.
	opened := false
	r := &Reader{openSession: func(context.Context) (ownership.ReadSession, error) {
		opened = true
		return nil, ownership.ErrNotConnected
	}}
	if res := r.Read(context.Background(), Request{Scope: Scope{}, Target: resourceid.NewRef("", "Pod", "prod", "p1")}); opened || res.Autoscaler != nil || res.GitOps != nil {
		t.Fatalf("empty scope: opened=%v res=%+v, want no session and nil facts", opened, res)
	}

	// Missing namespace / kind / name / mismatched object return incomplete without panicking.
	s := newFixture().session(t)
	rd := readerFor(s, nil)
	for _, tc := range []struct {
		name string
		req  Request
		want readreason.Code
	}{
		{"missing namespace", Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "", "web")}, readreason.NamespaceRequired},
		{"missing name", Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "")}, readreason.ReadError},
		{"missing kind", Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "", "prod", "web")}, readreason.ReadError},
		{"mismatched object GVK", Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "web"),
			Object: &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": map[string]any{"namespace": "prod", "name": "web"}}}}, readreason.ReadError},
		{"mismatched object name", Request{Scope: scopeScale, Target: resourceid.NewRef("apps", "Deployment", "prod", "web"),
			Object: makeDeployment("prod", "other", "uid-other", nil, nil)}, readreason.ReadError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := rd.Read(context.Background(), tc.req)
			if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != tc.want ||
				res.GitOps.State != StateIncomplete || res.GitOps.Reason != tc.want {
				t.Fatalf("res = (autoscaler=%+v, gitops=%+v), want incomplete/%s", res.Autoscaler, res.GitOps, tc.want)
			}
		})
	}
}

func TestAutoscalerPositiveHPAsAndKEDA(t *testing.T) {
	t.Run("HPA on Deployment ignores VPA and unrelated HPAs", func(t *testing.T) {
		f := newFixture(servedVPA)
		target := resourceid.NewRef("apps", "Deployment", "prod", "web")
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		f.add(target, "apps/v1", dep, nil, nil)
		hpaRef := resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa")
		f.add(hpaRef, "autoscaling/v2", makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web"), nil, nil)
		f.add(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "other-hpa"), "autoscaling/v2", makeHPA("prod", "other-hpa", "apps/v1", "Deployment", "other"), nil, nil)
		// VPA targets spec.resources, not spec.replicas — must be ignored even if broken.
		f.world.Collection[resourceid.GroupKind{Group: "autoscaling.k8s.io", Kind: "VerticalPodAutoscaler"}] = ownershiptest.Collection{State: ownershiptest.Loading}

		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
		if !res.Autoscaler.Present() || !slices.Equal(res.Autoscaler.Value.Controllers, []resourceid.Ref{hpaRef}) {
			t.Fatalf("Autoscaler = %+v, want [%v]", res.Autoscaler, hpaRef)
		}
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent", res.GitOps)
		}
	})

	t.Run("KEDA ScaledObject and HPA on Rollout ordered deterministically", func(t *testing.T) {
		f := newFixture(servedKEDA)
		target := resourceid.NewRef("argoproj.io", "Rollout", "prod", "checkout")
		rollout := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
			"metadata": map[string]any{"namespace": "prod", "name": "checkout", "uid": "uid-rollout"},
		}}
		f.add(target, "argoproj.io/v1alpha1", rollout, nil, nil)
		kedaRef := resourceid.NewRef("keda.sh", "ScaledObject", "prod", "checkout-keda")
		hpaRef := resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "keda-hpa-checkout")
		f.add(kedaRef, "keda.sh/v1alpha1", makeScaledObject("prod", "checkout-keda", "argoproj.io/v1alpha1", "Rollout", "checkout"), nil, nil)
		f.add(hpaRef, "autoscaling/v2", makeHPA("prod", "keda-hpa-checkout", "argoproj.io/v1alpha1", "Rollout", "checkout"), nil, nil)

		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: Scope{Autoscaler: true}, Target: target, Object: rollout})
		if res.GitOps != nil {
			t.Fatalf("GitOps = %+v, want nil when not requested", res.GitOps)
		}
		if !res.Autoscaler.Present() || !slices.Equal(res.Autoscaler.Value.Controllers, []resourceid.Ref{kedaRef, hpaRef}) {
			t.Fatalf("Autoscaler = %+v, want [%v %v]", res.Autoscaler, kedaRef, hpaRef)
		}
	})

	t.Run("KEDA ScaledObject alone on StatefulSet", func(t *testing.T) {
		f := newFixture(servedKEDA)
		target := resourceid.NewRef("apps", "StatefulSet", "prod", "worker")
		sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "worker", UID: "uid-sts"}}
		f.add(target, "apps/v1", sts, nil, nil)
		kedaRef := resourceid.NewRef("keda.sh", "ScaledObject", "prod", "worker-scaler")
		f.add(kedaRef, "keda.sh/v1alpha1", makeScaledObject("prod", "worker-scaler", "apps/v1", "StatefulSet", "worker"), nil, nil)

		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: sts})
		if !res.Autoscaler.Present() || !slices.Equal(res.Autoscaler.Value.Controllers, []resourceid.Ref{kedaRef}) {
			t.Fatalf("Autoscaler = %+v, want [%v]", res.Autoscaler, kedaRef)
		}
	})
}

func TestAutoscalerAbsentVsDeniedVsIncomplete(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)

	t.Run("absent when served autoscaler kinds synced with no matches", func(t *testing.T) {
		for _, extra := range [][]ownership.ServedResource{nil, {servedKEDA}} {
			f := newFixture(extra...)
			f.add(target, "apps/v1", dep, nil, nil)
			res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
			if !res.Autoscaler.Absent() {
				t.Fatalf("extra=%d: Autoscaler = %+v, want known absent", len(extra), res.Autoscaler)
			}
		}
	})

	t.Run("VPA targeting workload is ignored and never blocks known absence", func(t *testing.T) {
		f := newFixture(servedVPA)
		f.add(target, "apps/v1", dep, nil, nil)
		vpaRef := resourceid.NewRef("autoscaling.k8s.io", "VerticalPodAutoscaler", "prod", "web-vpa")
		vpa := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "autoscaling.k8s.io/v1",
			"kind":       "VerticalPodAutoscaler",
			"metadata":   map[string]any{"namespace": "prod", "name": "web-vpa", "uid": "uid-vpa"},
			"spec":       map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"}},
		}}
		f.add(vpaRef, "autoscaling.k8s.io/v1", vpa, nil, nil)
		access := exactAccessFn(func(group, resource, _, _ string) (bool, bool) {
			return !(group == "autoscaling.k8s.io" && resource == "verticalpodautoscalers"), true
		})
		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: Scope{Autoscaler: true}, Target: target, Object: dep, Access: access})
		if !res.Autoscaler.Absent() {
			t.Fatalf("VPA only: Autoscaler = %+v, want known absent", res.Autoscaler)
		}
	})

	t.Run("HPA access denied never reads cache and reveals no existence oracle", func(t *testing.T) {
		for _, withHPA := range []bool{false, true} {
			f := newFixture()
			f.add(target, "apps/v1", dep, nil, nil)
			if withHPA {
				f.add(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "secret-hpa"), "autoscaling/v2",
					makeHPA("prod", "secret-hpa", "apps/v1", "Deployment", "web"), nil, nil)
			}
			s := f.session(t)
			access := exactAccessFn(func(group, resource, _, _ string) (bool, bool) {
				return !(group == "autoscaling" && resource == "horizontalpodautoscalers"), true
			})
			res := readerFor(s, nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep, Access: access})
			if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserForbidden {
				t.Fatalf("withHPA=%v: Autoscaler = %+v, want incomplete/user_forbidden", withHPA, res.Autoscaler)
			}
			if s.indexedCalled[kindHPA] != 0 {
				t.Fatalf("withHPA=%v: Indexed(HPA) called %d times when denied", withHPA, s.indexedCalled[kindHPA])
			}
		}
	})

	t.Run("KEDA denied with no HPA is incomplete; readable HPA still known", func(t *testing.T) {
		for _, withHPA := range []bool{false, true} {
			f := newFixture(servedKEDA)
			f.add(target, "apps/v1", dep, nil, nil)
			hpaRef := resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "keda-hpa-web")
			if withHPA {
				f.add(hpaRef, "autoscaling/v2", makeHPA("prod", "keda-hpa-web", "apps/v1", "Deployment", "web"), nil, nil)
			}
			s := f.session(t)
			access := exactAccessFn(func(group, resource, _, _ string) (bool, bool) {
				return !(group == "keda.sh" && resource == "scaledobjects"), true
			})
			res := readerFor(s, nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep, Access: access})
			if s.indexedCalled[kindScaledObject] != 0 {
				t.Fatalf("withHPA=%v: Indexed(ScaledObject) called despite denial", withHPA)
			}
			if withHPA {
				if !res.Autoscaler.Present() || !slices.Equal(res.Autoscaler.Value.Controllers, []resourceid.Ref{hpaRef}) {
					t.Fatalf("withHPA=true: Autoscaler = %+v, want [%v]", res.Autoscaler, hpaRef)
				}
			} else if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserForbidden {
				t.Fatalf("withHPA=false: Autoscaler = %+v, want incomplete/user_forbidden", res.Autoscaler)
			}
		}
	})

	t.Run("incomplete inventory gaps, partial discovery, and undecided RBAC", func(t *testing.T) {
		for _, reason := range []readreason.Code{
			readreason.KindSyncPending,
			readreason.KindSyncTimedOut,
			readreason.RadarKindNotCollected,
			readreason.RadarNamespaceNotCollected,
			readreason.RadarForbidden,
		} {
			f := newFixture()
			f.add(target, "apps/v1", dep, nil, nil)
			f.indexedGaps[kindHPA] = []ownership.Gap{{Kind: kindHPA, Namespace: "prod", Reason: reason}}
			res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
			if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != reason {
				t.Fatalf("reason=%s: Autoscaler = %+v, want incomplete/%s", reason, res.Autoscaler, reason)
			}
		}

		// Partial discovery missing keda.sh group.
		fPartial := newFixture()
		fPartial.world.Partial, fPartial.world.FailedGroups = true, []string{"keda.sh"}
		fPartial.add(target, "apps/v1", dep, nil, nil)
		if res := readerFor(fPartial.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep}); res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.ReadError {
			t.Fatalf("partial discovery: Autoscaler = %+v, want incomplete/read_error", res.Autoscaler)
		}

		// Undecided RBAC.
		fUndec := newFixture()
		fUndec.add(target, "apps/v1", dep, nil, nil)
		access := exactAccessFn(func(group, resource, _, _ string) (bool, bool) {
			if group == "autoscaling" && resource == "horizontalpodautoscalers" {
				return false, false
			}
			return true, true
		})
		if res := readerFor(fUndec.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep, Access: access}); res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("undecided RBAC: Autoscaler = %+v, want incomplete/user_permission_check_failed", res.Autoscaler)
		}
	})
}

func TestGitOpsPositiveArgoAndFluxPolicies(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")

	t.Run("Argo CD Application active and 3.x automated.enabled=false", func(t *testing.T) {
		f := newFixture(servedArgo)
		ann := map[string]string{"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web"}
		dep := makeDeployment("prod", "web", "uid-web", ann, nil)
		f.add(target, "apps/v1", dep, nil, ann)
		appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app")
		f.addManager(appRef, ownership.MembersRecorded, makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true, "prune": true}), target)

		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep})
		if res.Autoscaler != nil {
			t.Fatalf("gitops-only scope populated autoscaler: %+v", res.Autoscaler)
		}
		if !res.GitOps.Present() || len(res.GitOps.Value.Controllers) != 1 {
			t.Fatalf("GitOps = %+v, want 1 confirmed controller", res.GitOps)
		}
		c := res.GitOps.Value.Controllers[0]
		if c.Ref != appRef || !*c.Policy.Auto || !*c.Policy.SelfHeal || !*c.Policy.Prune || c.Policy.Suspended != nil {
			t.Fatalf("Argo controller = %+v", c)
		}

		// Argo CD 3.x automated.enabled=false turns off auto/selfHeal/prune.
		fOff := newFixture(servedArgo)
		depPlain := makeDeployment("prod", "web", "uid-web", nil, nil)
		fOff.add(target, "apps/v1", depPlain, nil, nil)
		fOff.addManager(appRef, ownership.MembersRecorded, makeArgoApp("argocd", "web-app", map[string]any{"enabled": false, "selfHeal": true, "prune": true}), target)
		resOff := readerFor(fOff.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depPlain})
		if !resOff.GitOps.Present() || len(resOff.GitOps.Value.Controllers) != 1 {
			t.Fatalf("GitOps = %+v, want 1 confirmed controller", resOff.GitOps)
		}
		p := resOff.GitOps.Value.Controllers[0].Policy
		if *p.Auto || *p.SelfHeal || *p.Prune {
			t.Fatalf("Argo 3.x disabled policy leaked true flags: %+v", p)
		}
	})

	t.Run("Flux Kustomization and HelmRelease policies", func(t *testing.T) {
		cjTarget := resourceid.NewRef("batch", "CronJob", "prod", "nightly")
		for _, tc := range []struct {
			name                          string
			prune, suspend                bool
			wantAuto, wantHeal, wantPrune bool
		}{
			{"active with prune", true, false, true, true, true},
			{"suspended with prune", true, true, false, false, true},
			{"active without prune", false, false, true, true, false},
		} {
			f := newFixture(servedFlux)
			cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "nightly", UID: "uid-cj"}}
			f.add(cjTarget, "batch/v1", cj, nil, nil)
			ksRef := resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps")
			f.addManager(ksRef, ownership.MembersRecorded, makeFluxKustomization("flux-system", "apps", tc.prune, tc.suspend), cjTarget)

			res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: cjTarget, Object: cj})
			if !res.GitOps.Present() {
				t.Fatalf("%s: GitOps = %+v, want present", tc.name, res.GitOps)
			}
			c := res.GitOps.Value.Controllers[0]
			if c.Ref != ksRef ||
				*c.Policy.Auto != tc.wantAuto || *c.Policy.SelfHeal != tc.wantHeal || *c.Policy.Prune != tc.wantPrune || *c.Policy.Suspended != tc.suspend {
				t.Fatalf("%s: Kustomization controller = %+v", tc.name, c)
			}
		}

		for _, tc := range []struct {
			mode     string
			suspend  bool
			wantHeal bool
		}{
			{"enabled", false, true},
			{"enabled", true, false},
			{"warn", false, false},
			{"", false, false},
		} {
			f := newFixture(servedHelm)
			dep := makeDeployment("prod", "web", "uid-web", nil, nil)
			f.add(target, "apps/v1", dep, nil, nil)
			hrRef := resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "flux-system", "web")
			f.addManager(hrRef, ownership.MembersRecorded, makeFluxHelmRelease("flux-system", "web", tc.mode, tc.suspend), target)

			res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep})
			c := res.GitOps.Value.Controllers[0]
			if !res.GitOps.Present() || c.Ref != hrRef || *c.Policy.SelfHeal != tc.wantHeal || c.Policy.Prune != nil {
				t.Fatalf("mode=%q suspend=%v: HelmRelease = %+v", tc.mode, tc.suspend, c)
			}
		}
	})

	t.Run("Shared lead ordering and inherited Via", func(t *testing.T) {
		// Shared recorders preserve all readable controllers with Lead first.
		fShared := newFixture(servedArgo)
		ann := map[string]string{"argocd.argoproj.io/tracking-id": "app-b:apps/Deployment:prod/web"}
		depShared := makeDeployment("prod", "web", "uid-web", ann, nil)
		fShared.add(target, "apps/v1", depShared, nil, ann)
		fShared.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "app-a"), ownership.MembersRecorded, makeArgoApp("argocd", "app-a", map[string]any{"selfHeal": false}), target)
		fShared.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "app-b"), ownership.MembersRecorded, makeArgoApp("argocd", "app-b", map[string]any{"selfHeal": true}), target)
		resShared := readerFor(fShared.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depShared})
		if !resShared.GitOps.Present() || len(resShared.GitOps.Value.Controllers) != 2 || resShared.GitOps.Value.Controllers[0].Ref.Name != "app-b" {
			t.Fatalf("shared GitOps = %+v, want app-b first", resShared.GitOps)
		}

		// Inherited via controller ancestor sets Via.
		fVia := newFixture(servedArgo)
		parentRef := resourceid.NewRef("example.io", "Widget", "prod", "shop")
		parentObj := fVia.add(parentRef, "example.io/v1", nil, nil, nil)
		depVia := makeDeployment("prod", "web", "uid-web", nil, nil, parentObj.OwnerRef(true))
		fVia.add(target, "apps/v1", depVia, nil, nil, parentObj.OwnerRef(true))
		fVia.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "platform"), ownership.MembersRecorded, makeArgoApp("argocd", "platform", map[string]any{"selfHeal": true}), parentRef)
		resVia := readerFor(fVia.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depVia})
		if !resVia.GitOps.Present() || resVia.GitOps.Value.Via == nil || *resVia.GitOps.Value.Via != parentRef || resVia.GitOps.Value.Controllers[0].Ref.Name != "platform" {
			t.Fatalf("inherited Via = %+v, want via %v", resVia.GitOps, parentRef)
		}
	})
}

func TestGitOpsAbsentVsDeniedVsIncomplete(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	deployOnlyAccess := exactAccessFn(func(group, resource, namespace, verb string) (bool, bool) {
		return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
	})

	t.Run("known absent cases", func(t *testing.T) {
		// No GitOps CRDs served (even for restricted caller).
		fNone := newFixture()
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		fNone.add(target, "apps/v1", dep, nil, nil)
		if res := readerFor(fNone.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: deployOnlyAccess}); !res.GitOps.Absent() {
			t.Fatalf("no CRDs: GitOps = %+v, want absent", res.GitOps)
		}

		// Argo served + caller has cluster-wide list with no match.
		fCluster := newFixture(servedArgo)
		fCluster.add(target, "apps/v1", dep, nil, nil)
		clusterArgo := exactAccessFn(func(group, resource, namespace, verb string) (bool, bool) {
			if group == "argoproj.io" && resource == "applications" && verb == "list" && namespace == "" {
				return true, true
			}
			return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
		})
		if res := readerFor(fCluster.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: clusterArgo}); !res.GitOps.Absent() {
			t.Fatalf("cluster list empty: GitOps = %+v, want absent", res.GitOps)
		}

		// Native Helm annotations alone do not report a GitOps controller.
		fHelm := newFixture(servedArgo)
		helmAnn := map[string]string{"meta.helm.sh/release-name": "web", "meta.helm.sh/release-namespace": "prod"}
		helmLbl := map[string]string{"app.kubernetes.io/managed-by": "Helm"}
		depHelm := makeDeployment("prod", "web", "uid-web", helmAnn, helmLbl)
		fHelm.add(target, "apps/v1", depHelm, helmLbl, helmAnn)
		if res := readerFor(fHelm.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depHelm}); !res.GitOps.Absent() {
			t.Fatalf("native Helm: GitOps = %+v, want absent", res.GitOps)
		}

		// Stale claim naming deleted Flux Kustomization reports absent when inventory complete.
		fStale := newFixture(servedFlux)
		staleLbl := map[string]string{"kustomize.toolkit.fluxcd.io/name": "deleted-ks", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}
		depStale := makeDeployment("prod", "web", "uid-web", nil, staleLbl)
		fStale.add(target, "apps/v1", depStale, staleLbl, nil)
		if res := readerFor(fStale.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depStale}); !res.GitOps.Absent() {
			t.Fatalf("stale claim: GitOps = %+v, want absent", res.GitOps)
		}
	})

	t.Run("denied GitOps access returns user_forbidden with no existence oracle", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			withApp bool
			ann     map[string]string
			lbl     map[string]string
		}{
			{"no app and no claim", false, nil, nil},
			{"recording app without claim", true, nil, nil},
			{"withheld Flux claim", false, nil, map[string]string{"kustomize.toolkit.fluxcd.io/name": "secret-ks", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}},
			{"withheld Argo tracking claim", true, map[string]string{"argocd.argoproj.io/tracking-id": "secret-app:apps/Deployment:prod/web"}, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(servedArgo, servedFlux)
				dep := makeDeployment("prod", "web", "uid-web", tc.ann, tc.lbl)
				f.add(target, "apps/v1", dep, tc.lbl, tc.ann)
				if tc.lbl != nil {
					f.addManager(resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "secret-ks"), ownership.MembersRecorded, makeFluxKustomization("flux-system", "secret-ks", true, false))
				}
				if tc.withApp {
					f.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "secret-app"), ownership.MembersRecorded, makeArgoApp("argocd", "secret-app", map[string]any{"selfHeal": true}), target)
				}
				res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: deployOnlyAccess})
				if res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserForbidden {
					t.Fatalf("GitOps = %+v, want incomplete/user_forbidden", res.GitOps)
				}
			})
		}
	})

	t.Run("metadata-only omitted and unreadable claims degrade to incomplete, never confirmed managers", func(t *testing.T) {
		// Flux Kustomization with prune:false whose inventory omits the object must NOT become a confirmed manager.
		fOmitted := newFixture(servedFlux)
		ksLabels := map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}
		depOmitted := makeDeployment("prod", "web", "uid-web", nil, ksLabels)
		fOmitted.add(target, "apps/v1", depOmitted, ksLabels, nil)
		otherTarget := resourceid.NewRef("apps", "Deployment", "prod", "other")
		fOmitted.addManager(
			resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps"),
			ownership.MembersRecorded,
			makeFluxKustomization("flux-system", "apps", false, false),
			otherTarget,
		)
		resOmitted := readerFor(fOmitted.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depOmitted})
		if resOmitted.GitOps.State != StateIncomplete || resOmitted.GitOps.Reason != readreason.ReadError {
			t.Fatalf("omitted Flux claim = %+v, want incomplete/read_error", resOmitted.GitOps)
		}

		// Flux HelmRelease with unreadable status inventory must NOT become a confirmed manager.
		fUnreadable := newFixture(servedHelm)
		hrLabels := map[string]string{"helm.toolkit.fluxcd.io/name": "web-release", "helm.toolkit.fluxcd.io/namespace": "flux-system"}
		depUnreadable := makeDeployment("prod", "web", "uid-web", nil, hrLabels)
		fUnreadable.add(target, "apps/v1", depUnreadable, hrLabels, nil)
		fUnreadable.addManager(
			resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "flux-system", "web-release"),
			ownership.MembersUnreadable,
			makeFluxHelmRelease("flux-system", "web-release", "enabled", false),
		)
		resUnreadable := readerFor(fUnreadable.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: depUnreadable})
		if resUnreadable.GitOps.State != StateIncomplete || resUnreadable.GitOps.Reason != readreason.ReadError {
			t.Fatalf("unreadable HelmRelease claim = %+v, want incomplete/read_error", resUnreadable.GitOps)
		}
	})

	t.Run("argocd-only list access sees matching Application without pod sentinel even when hidden sibling exists", func(t *testing.T) {
		f := newFixture(servedArgo)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		f.add(target, "apps/v1", dep, nil, nil)
		f.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), ownership.MembersRecorded, makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}), target)
		f.addManager(resourceid.NewRef("argoproj.io", "Application", "team-a", "hidden-app"), ownership.MembersRecorded, makeArgoApp("team-a", "hidden-app", map[string]any{"selfHeal": true}), target)
		access := exactAccessFn(func(group, resource, namespace, verb string) (bool, bool) {
			return (group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get") ||
				(group == "argoproj.io" && resource == "applications" && namespace == "argocd" && verb == "list"), true
		})
		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: access})
		if !res.GitOps.Present() || len(res.GitOps.Value.Controllers) != 1 || res.GitOps.Value.Controllers[0].Ref.Name != "web-app" || !*res.GitOps.Value.Controllers[0].Policy.SelfHeal {
			t.Fatalf("GitOps = %+v, want only readable web-app with selfHeal=true", res.GitOps)
		}
	})

	t.Run("undecided cluster-wide GitOps RBAC reports user_permission_check_failed", func(t *testing.T) {
		f := newFixture(servedArgo)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		f.add(target, "apps/v1", dep, nil, nil)
		access := exactAccessFn(func(group, resource, namespace, verb string) (bool, bool) {
			if group == "argoproj.io" && resource == "applications" && namespace == "" && verb == "list" {
				return false, false
			}
			return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
		})
		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: access})
		if res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("undecided GitOps RBAC = %+v, want incomplete/user_permission_check_failed", res.GitOps)
		}
	})

	t.Run("incomplete inventory, unreadable/remote managers, and withheld ancestor", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			setup func(*fixture)
			want  readreason.Code
		}{
			{"sync pending", func(f *fixture) {
				f.world.Collection[ownership.ArgoApplication] = ownershiptest.Collection{State: ownershiptest.Loading}
			}, readreason.KindSyncPending},
			{"radar forbidden", func(f *fixture) {
				f.world.Collection[ownership.ArgoApplication] = ownershiptest.Collection{State: ownershiptest.Refused, OnDemand: true}
			}, readreason.RadarForbidden},
			{"unreadable inventory", func(f *fixture) {
				f.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "broken"), ownership.MembersUnreadable, makeArgoApp("argocd", "broken", nil))
			}, readreason.ReadError},
			{"remote destination", func(f *fixture) {
				f.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "spoke"), ownership.MembersRemote, makeArgoApp("argocd", "spoke", nil), target)
			}, readreason.ReadError},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFixture(servedArgo)
				dep := makeDeployment("prod", "web", "uid-web", nil, nil)
				f.add(target, "apps/v1", dep, nil, nil)
				tc.setup(f)
				res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep})
				if res.GitOps.State != StateIncomplete || res.GitOps.Reason != tc.want {
					t.Fatalf("GitOps = %+v, want incomplete/%s", res.GitOps, tc.want)
				}
			})
		}

		// Withheld controller ancestor.
		fAnc := newFixture()
		parentObj := fAnc.add(resourceid.NewRef("example.io", "Widget", "prod", "shop"), "example.io/v1", nil, nil, nil)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil, parentObj.OwnerRef(true))
		fAnc.add(target, "apps/v1", dep, nil, nil, parentObj.OwnerRef(true))
		access := exactAccessFn(func(group, resource, _, _ string) (bool, bool) {
			return !(group == "example.io" && resource == "widgets"), true
		})
		if res := readerFor(fAnc.session(t), nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep, Access: access}); res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserForbidden {
			t.Fatalf("withheld ancestor: GitOps = %+v, want incomplete/user_forbidden", res.GitOps)
		}
	})
}

func TestRequestLifecycleSecurityAndCacheValidation(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)

	populated := func() *fixture {
		f := newFixture(servedArgo)
		f.add(target, "apps/v1", dep, nil, nil)
		f.add(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"), "autoscaling/v2",
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web"), nil, nil)
		f.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), ownership.MembersRecorded,
			makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}), target)
		return f
	}

	t.Run("authenticated context with nil Access fails closed", func(t *testing.T) {
		ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "alice"})
		res := readerFor(populated().session(t), nil).Read(ctx, Request{Scope: scopeScale, Target: target, Object: dep})
		if res.Autoscaler.Reason != readreason.UserPermissionCheckFailed || res.GitOps.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("res = (autoscaler=%+v, gitops=%+v), want user_permission_check_failed", res.Autoscaler, res.GitOps)
		}
	})

	t.Run("cache replaced or connection unbound mid-read discards positive facts", func(t *testing.T) {
		f := populated()
		f.validateErr = ownership.ErrCachesReplaced
		res := readerFor(f.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
		if res.Autoscaler.Reason != readreason.ConnectionChanged || res.GitOps.Reason != readreason.ConnectionChanged {
			t.Fatalf("replaced cache = %+v, want connection_changed", res)
		}

		calls := 0
		resUnbound := readerFor(populated().session(t), func(context.Context) bool {
			calls++
			return calls == 1
		}).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
		if resUnbound.Autoscaler.Reason != readreason.ConnectionChanged || resUnbound.GitOps.Reason != readreason.ConnectionChanged {
			t.Fatalf("unbound mid-read = %+v, want connection_changed", resUnbound)
		}
	})

	t.Run("live target UID mismatch fails; lagging informer cache still resolves", func(t *testing.T) {
		fMismatch := newFixture()
		fMismatch.add(target, "apps/v1", makeDeployment("prod", "web", "uid-old", nil, nil), nil, nil)
		res := readerFor(fMismatch.session(t), nil).Read(context.Background(), Request{
			Scope: scopeScale, Target: target, Object: makeDeployment("prod", "web", "uid-new", nil, nil),
		})
		if res.Autoscaler.Reason != readreason.ReadError || res.GitOps.Reason != readreason.ReadError {
			t.Fatalf("UID mismatch = %+v, want read_error", res)
		}

		// Target absent from informer cache, supplied live via req.Object.
		fLag := newFixture(servedArgo)
		fLag.add(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"), "autoscaling/v2",
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web"), nil, nil)
		fLag.addManager(resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), ownership.MembersRecorded,
			makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}), target)
		resLag := readerFor(fLag.session(t), nil).Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep})
		if !resLag.Autoscaler.Present() || !resLag.GitOps.Present() {
			t.Fatalf("lagging cache = (autoscaler=%+v, gitops=%+v), want both present", resLag.Autoscaler, resLag.GitOps)
		}
	})
}

type controllerSwapSession struct {
	relations.Session
	replacementRef resourceid.Ref
	replacement    *unstructured.Unstructured
}

func (s controllerSwapSession) Borrow(ref resourceid.Ref) (runtime.Object, ownership.ObjectRead) {
	if ref == s.replacementRef {
		return s.replacement, ownership.ObjectRead{State: ownership.Present, Object: ownership.Observe(ref, s.replacement)}
	}
	return s.Session.Borrow(ref)
}

func TestGitOpsControllerReplacementDoesNotMixPolicies(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	f := newFixture(servedArgo)
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)
	f.add(target, "apps/v1", dep, nil, nil)

	appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app")
	f.addManager(appRef, ownership.MembersRecorded, makeArgoApp("argocd", "web-app", nil), target)
	replacement := makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true, "prune": true})
	replacement.SetUID("uid-web-app-replacement")
	session := controllerSwapSession{Session: f.session(t), replacementRef: appRef, replacement: replacement}

	res := readerFor(session, nil).Read(context.Background(), Request{Scope: scopeGitOps, Target: target, Object: dep})
	if !res.GitOps.Present() || len(res.GitOps.Value.Controllers) != 1 {
		t.Fatalf("GitOps = %+v, want one confirmed recorder", res.GitOps)
	}
	controller := res.GitOps.Value.Controllers[0]
	if controller.Ref != appRef || controller.Policy.SelfHeal != nil || controller.Policy.Prune != nil {
		t.Fatalf("controller = %+v, want original recorder without replacement policy", controller)
	}
}

func TestNewExactAccessAndBoundReaderLifecycle(t *testing.T) {
	ambiguous := []ownership.ServedResource{
		{Group: "ambig.io", Version: "v1", Kind: "Thing", Resource: "things", Namespaced: true, Verbs: gcVerbs},
		{Group: "ambig.io", Version: "v1", Kind: "Thing", Resource: "otherthings", Namespaced: true, Verbs: gcVerbs},
	}
	catalog := ownership.NewCatalog(append(newFixture(servedKEDA, servedArgo, servedFlux, servedHelm).world.Resources, ambiguous...), true)

	type call struct{ group, resource, namespace, verb string }
	var calls []call
	acc := NewExactAccess(catalog, func(group, resource, namespace, verb string) (bool, bool) {
		calls = append(calls, call{group, resource, namespace, verb})
		switch {
		case group == "autoscaling" && resource == "horizontalpodautoscalers":
			return false, true
		case group == "keda.sh":
			return false, false
		default:
			return true, true
		}
	})

	if acc.CanRead(kindHPA, "prod") != ownership.Denied || acc.CanRead(kindHPA, "prod") != ownership.Denied {
		t.Fatal("HPA should be Denied and memoized")
	}
	if acc.CanRead(kindScaledObject, "prod") != ownership.Undecided ||
		acc.CanRead(ownership.ArgoApplication, "argocd") != ownership.Allowed ||
		acc.CanRead(resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, "prod") != ownership.Allowed ||
		acc.CanRead(resourceid.GroupKind{Group: "ambig.io", Kind: "Thing"}, "prod") != ownership.Undecided ||
		acc.CanRead(resourceid.GroupKind{Group: "missing.io", Kind: "Widget"}, "prod") != ownership.Allowed {
		t.Fatal("unexpected NewExactAccess decision")
	}
	wantCalls := []call{
		{"autoscaling", "horizontalpodautoscalers", "prod", "list"},
		{"keda.sh", "scaledobjects", "prod", "list"},
		{"argoproj.io", "applications", "argocd", "list"},
		{"apps", "deployments", "prod", "get"},
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("RBAC check calls = %+v, want %+v", calls, wantCalls)
	}
	if NewExactAccess(catalog, nil).CanRead(kindHPA, "prod") != ownership.Undecided {
		t.Fatal("nil check must fail closed as Undecided")
	}

	// NewReader bound connection lifecycle.
	r := NewReader()
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)
	if res := r.Read(context.Background(), Request{Scope: scopeScale, Target: target, Object: dep}); res.Autoscaler.Reason != readreason.ClusterConnecting || res.GitOps.Reason != readreason.ClusterConnecting {
		t.Fatalf("unconnected = %+v, want cluster_connecting", res)
	}
	staleCtx := k8s.WithConnection(context.Background(), &k8s.Connection{})
	if res := r.Read(staleCtx, Request{Scope: scopeScale, Target: target, Object: dep}); res.Autoscaler.Reason != readreason.ConnectionChanged || res.GitOps.Reason != readreason.ConnectionChanged {
		t.Fatalf("stale connection = %+v, want connection_changed", res)
	}
}
