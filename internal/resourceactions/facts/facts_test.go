package facts

import (
	"context"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	pkgresourceactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// fakeSession implements ownership.ReadSession and relations.Session for
// deterministic unit testing of authorization, completeness, and edge cases.
type fakeSession struct {
	catalog       *ownership.Catalog
	objects       map[resourceid.Ref]runtime.Object
	objectGaps    map[resourceid.Ref]readreason.Code
	indexed       map[resourceid.GroupKind][]relations.IndexedObject
	indexedGaps   map[resourceid.GroupKind][]ownership.Gap
	recorders     map[resourceid.Ref]ownership.RecordingManagersRead
	memberships   map[resourceid.Ref]ownership.MembersRead
	validateErr   error
	indexedCalled map[resourceid.GroupKind]int
}

func newFakeSession(served []ownership.ServedResource, complete bool, failedGroups ...string) *fakeSession {
	return &fakeSession{
		catalog:       ownership.NewCatalog(served, complete, failedGroups...),
		objects:       map[resourceid.Ref]runtime.Object{},
		objectGaps:    map[resourceid.Ref]readreason.Code{},
		indexed:       map[resourceid.GroupKind][]relations.IndexedObject{},
		indexedGaps:   map[resourceid.GroupKind][]ownership.Gap{},
		recorders:     map[resourceid.Ref]ownership.RecordingManagersRead{},
		memberships:   map[resourceid.Ref]ownership.MembersRead{},
		indexedCalled: map[resourceid.GroupKind]int{},
	}
}

func (s *fakeSession) Catalog() *ownership.Catalog { return s.catalog }
func (s *fakeSession) ValidateCaches() error       { return s.validateErr }

func (s *fakeSession) Object(ref resourceid.Ref) ownership.ObjectRead {
	if reason, ok := s.objectGaps[ref]; ok {
		return ownership.ObjectRead{State: ownership.Unavailable, Gap: ownership.Gap{Kind: ref.GroupKind(), Namespace: ref.Namespace, Reason: reason}}
	}
	obj, ok := s.objects[ref]
	if !ok {
		return ownership.ObjectRead{State: ownership.Absent}
	}
	meta, err := apimeta.Accessor(obj)
	if err != nil {
		return ownership.ObjectRead{State: ownership.Unavailable, Gap: ownership.Gap{Kind: ref.GroupKind(), Namespace: ref.Namespace, Reason: readreason.ReadError}}
	}
	return ownership.ObjectRead{State: ownership.Present, Object: ownership.Observe(ref, meta)}
}

func (s *fakeSession) Borrow(ref resourceid.Ref) (runtime.Object, ownership.ObjectRead) {
	read := s.Object(ref)
	if read.State != ownership.Present {
		return nil, read
	}
	return s.objects[ref], read
}

func (s *fakeSession) DependentCandidates(types.UID, ownership.SearchScope) ownership.DependentCandidatesRead {
	return ownership.DependentCandidatesRead{}
}

func (s *fakeSession) Members(manager resourceid.Ref) ownership.MembersRead {
	return s.Membership(manager)
}

func (s *fakeSession) Membership(manager resourceid.Ref) ownership.MembersRead {
	if m, ok := s.memberships[manager]; ok {
		return m
	}
	read := s.Object(manager)
	if read.State != ownership.Present {
		return ownership.MembersRead{Manager: read}
	}
	return ownership.MembersRead{Manager: read, Membership: ownership.MembersRecorded}
}

func (s *fakeSession) RecordingManagers(ref resourceid.Ref) ownership.RecordingManagersRead {
	if r, ok := s.recorders[ref]; ok {
		return r
	}
	return ownership.RecordingManagersRead{}
}

func (s *fakeSession) Indexed(gk resourceid.GroupKind, _ string, keys []string, scope ownership.SearchScope) relations.IndexedRead {
	s.indexedCalled[gk]++
	var objs []relations.IndexedObject
	for _, item := range s.indexed[gk] {
		if !scope.AllNamespaces && len(scope.Namespaces) > 0 && !slices.Contains(scope.Namespaces, item.Ref.Namespace) {
			continue
		}
		if len(keys) > 0 && !slices.Contains(keys, item.Ref.Namespace) {
			continue
		}
		objs = append(objs, item)
	}
	return relations.IndexedRead{
		Objects: objs,
		Gaps:    slices.Clone(s.indexedGaps[gk]),
	}
}

func (s *fakeSession) addObject(ref resourceid.Ref, obj runtime.Object) {
	s.objects[ref] = obj
	gk := ref.GroupKind()
	s.indexed[gk] = append(s.indexed[gk], relations.IndexedObject{Ref: ref, Object: obj})
}

func (s *fakeSession) addRecorder(target resourceid.Ref, managerRef resourceid.Ref, managerObj *unstructured.Unstructured) {
	s.objects[managerRef] = managerObj
	obs := ownership.Observe(managerRef, managerObj)
	r := s.recorders[target]
	r.Managers = append(r.Managers, obs)
	s.recorders[target] = r
}

var gcVerbs = []string{"get", "list", "watch", "delete"}

func baseServedResources(extra ...ownership.ServedResource) []ownership.ServedResource {
	base := []ownership.ServedResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespaced: true, Verbs: gcVerbs},
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Resource: "statefulsets", Namespaced: true, Verbs: gcVerbs},
		{Group: "apps", Version: "v1", Kind: "DaemonSet", Resource: "daemonsets", Namespaced: true, Verbs: gcVerbs},
		{Group: "batch", Version: "v1", Kind: "CronJob", Resource: "cronjobs", Namespaced: true, Verbs: gcVerbs},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Resource: "rollouts", Namespaced: true, Verbs: gcVerbs},
		{Group: "autoscaling", Version: "v2", Kind: "HorizontalPodAutoscaler", Resource: "horizontalpodautoscalers", Namespaced: true, Verbs: gcVerbs},
	}
	return append(base, extra...)
}

var (
	servedKEDA = ownership.ServedResource{Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledObject", Resource: "scaledobjects", Namespaced: true, Verbs: gcVerbs}
	servedVPA  = ownership.ServedResource{Group: "autoscaling.k8s.io", Version: "v1", Kind: "VerticalPodAutoscaler", Resource: "verticalpodautoscalers", Namespaced: true, Verbs: gcVerbs}
	servedArgo = ownership.ServedResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Resource: "applications", Namespaced: true, Verbs: gcVerbs}
	servedFlux = ownership.ServedResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Resource: "kustomizations", Namespaced: true, Verbs: gcVerbs}
	servedHelm = ownership.ServedResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Resource: "helmreleases", Namespaced: true, Verbs: gcVerbs}
)

func readerFor(s ownership.ReadSession) *Reader {
	return NewReaderWithSession(func(context.Context) (ownership.ReadSession, error) {
		return s, nil
	}, nil)
}

func makeDeployment(ns, name string, uid types.UID, annotations map[string]string, labels map[string]string, owners ...metav1.OwnerReference) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            name,
			UID:             uid,
			Annotations:     annotations,
			Labels:          labels,
			OwnerReferences: owners,
		},
	}
}

func makeHPA(ns, name, targetAPIVersion, targetKind, targetName string, min *int32, max, cur, des int32, owners ...metav1.OwnerReference) *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name), OwnerReferences: owners},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: targetAPIVersion,
				Kind:       targetKind,
				Name:       targetName,
			},
			MinReplicas: min,
			MaxReplicas: max,
		},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{
			CurrentReplicas: cur,
			DesiredReplicas: des,
		},
	}
}

func makeScaledObject(ns, name, targetAPIVersion, targetKind, targetName string, min, max *int64, annotations map[string]string) *unstructured.Unstructured {
	targetRef := map[string]any{"name": targetName}
	if targetAPIVersion != "" {
		targetRef["apiVersion"] = targetAPIVersion
	}
	if targetKind != "" {
		targetRef["kind"] = targetKind
	}
	spec := map[string]any{"scaleTargetRef": targetRef}
	if min != nil {
		spec["minReplicaCount"] = *min
	}
	if max != nil {
		spec["maxReplicaCount"] = *max
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "keda.sh/v1alpha1",
		"kind":       "ScaledObject",
		"metadata":   map[string]any{"namespace": ns, "name": name, "uid": "uid-" + name},
		"spec":       spec,
	}}
	if len(annotations) > 0 {
		u.SetAnnotations(annotations)
	}
	return u
}

func makeArgoApp(ns, name string, automated map[string]any) *unstructured.Unstructured {
	spec := map[string]any{
		"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
	}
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

func TestScopeForApproved14AndOutOfScope(t *testing.T) {
	if got := len(ApprovedActionIDs()); got != 14 {
		t.Fatalf("ApprovedActionIDs count = %d, want 14", got)
	}
	want := map[pkgresourceactions.ActionID]Scope{
		"apps/Deployment/scale":       {Autoscaler: true, GitOps: true},
		"apps/StatefulSet/scale":      {Autoscaler: true, GitOps: true},
		"argoproj.io/Rollout/scale":   {Autoscaler: true, GitOps: true},
		"apps/Deployment/pause":       {GitOps: true},
		"apps/Deployment/resume":      {GitOps: true},
		"batch/CronJob/suspend":       {GitOps: true},
		"batch/CronJob/resume":        {GitOps: true},
		"apps/Deployment/restart":     {GitOps: true},
		"apps/StatefulSet/restart":    {GitOps: true},
		"apps/DaemonSet/restart":      {GitOps: true},
		"argoproj.io/Rollout/restart": {GitOps: true},
		"apps/Deployment/rollback":    {GitOps: true},
		"batch/CronJob/trigger":       {GitOps: true},
		"core/Pod/evict":              {},
	}
	for id, wantScope := range want {
		if got := ScopeForAction(id); got != wantScope {
			t.Errorf("ScopeForAction(%q) = %+v, want %+v", id, got, wantScope)
		}
	}
	// Out-of-scope actions must not trigger any fact reads.
	for _, id := range []pkgresourceactions.ActionID{
		"core/Pod/evict",
		"apps/Deployment/set-images",
		"core/Node/cordon",
		"argoproj.io/Application/sync",
		"unknown/Kind/verb",
	} {
		if got := ScopeForAction(id); got.Any() {
			t.Errorf("ScopeForAction(%q) = %+v, want empty scope", id, got)
		}
		opened := false
		r := NewReaderWithSession(func(context.Context) (ownership.ReadSession, error) {
			opened = true
			return nil, ownership.ErrNotConnected
		}, nil)
		res := r.Read(context.Background(), Request{ActionID: id})
		if opened {
			t.Errorf("Read(%q) opened session for out-of-scope action", id)
		}
		if res.Autoscaler != nil || res.GitOps != nil {
			t.Errorf("Read(%q) = %+v, want nil facts", id, res)
		}
	}
}

func TestAutoscalerPositiveHPAsAndKEDA(t *testing.T) {
	t.Run("HPA on Deployment ignores VPA and unrelated HPAs", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedVPA), true)
		target := resourceid.NewRef("apps", "Deployment", "prod", "web")
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		s.addObject(target, dep)

		min := int32(2)
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"),
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web", &min, 10, 3, 4))
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "other-hpa"),
			makeHPA("prod", "other-hpa", "apps/v1", "Deployment", "other", &min, 5, 1, 1))
		// VPA targets spec.resources, not spec.replicas — must be ignored even if broken.
		s.indexedGaps[resourceid.GroupKind{Group: "autoscaling.k8s.io", Kind: "VerticalPodAutoscaler"}] = []ownership.Gap{
			{Kind: resourceid.GroupKind{Group: "autoscaling.k8s.io", Kind: "VerticalPodAutoscaler"}, Namespace: "prod", Reason: readreason.KindSyncPending},
		}

		res := readerFor(s).Read(context.Background(), Request{
			ActionID: "apps/Deployment/scale",
			Target:   target,
			Object:   dep,
		})
		if !res.Autoscaler.Present() {
			t.Fatalf("Autoscaler = %+v, want known present", res.Autoscaler)
		}
		if len(res.Autoscaler.Value.Controllers) != 1 {
			t.Fatalf("Controllers = %+v, want 1", res.Autoscaler.Value.Controllers)
		}
		got := res.Autoscaler.Value.Controllers[0]
		if got.Type != AutoscalerTypeHPA || got.Name != "web-hpa" || *got.MinReplicas != 2 || *got.MaxReplicas != 10 || *got.CurrentReplicas != 3 || *got.DesiredReplicas != 4 || got.ManagedByKEDA {
			t.Fatalf("got HPA controller = %+v", got)
		}
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent (no GitOps CRDs installed)", res.GitOps)
		}
	})

	t.Run("KEDA ScaledObject and generated HPA on Rollout ordered deterministically", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedKEDA), true)
		target := resourceid.NewRef("argoproj.io", "Rollout", "prod", "checkout")
		rollout := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Rollout",
			"metadata":   map[string]any{"namespace": "prod", "name": "checkout", "uid": "uid-rollout"},
		}}
		s.addObject(target, rollout)

		min64, max64 := int64(0), int64(20)
		s.addObject(resourceid.NewRef("keda.sh", "ScaledObject", "prod", "checkout-keda"),
			makeScaledObject("prod", "checkout-keda", "argoproj.io/v1alpha1", "Rollout", "checkout", &min64, &max64, map[string]string{"autoscaling.keda.sh/paused": "true"}))
		min32 := int32(1)
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "keda-hpa-checkout"),
			makeHPA("prod", "keda-hpa-checkout", "argoproj.io/v1alpha1", "Rollout", "checkout", &min32, 20, 2, 2, metav1.OwnerReference{
				APIVersion: "keda.sh/v1alpha1",
				Kind:       "ScaledObject",
				Name:       "checkout-keda",
				UID:        "uid-checkout-keda",
				Controller: boolPtr(true),
			}))

		res := readerFor(s).Read(context.Background(), Request{
			ActionID: "argoproj.io/Rollout/scale",
			Target:   target,
			Object:   rollout,
		})
		if !res.Autoscaler.Present() || len(res.Autoscaler.Value.Controllers) != 2 {
			t.Fatalf("Autoscaler = %+v, want 2 controllers", res.Autoscaler)
		}
		first, second := res.Autoscaler.Value.Controllers[0], res.Autoscaler.Value.Controllers[1]
		if first.Type != AutoscalerTypeKEDA || first.Name != "checkout-keda" || *first.MinReplicas != 0 || *first.MaxReplicas != 20 || first.Paused == nil || !*first.Paused {
			t.Fatalf("first controller = %+v, want paused KEDA ScaledObject", first)
		}
		if second.Type != AutoscalerTypeHPA || second.Name != "keda-hpa-checkout" || !second.ManagedByKEDA {
			t.Fatalf("second controller = %+v, want KEDA-owned HPA", second)
		}
	})

	t.Run("KEDA ScaledObject alone on StatefulSet", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedKEDA), true)
		target := resourceid.NewRef("apps", "StatefulSet", "prod", "worker")
		sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "worker", UID: "uid-sts"}}
		s.addObject(target, sts)

		max64 := int64(8)
		s.addObject(resourceid.NewRef("keda.sh", "ScaledObject", "prod", "worker-scaler"),
			makeScaledObject("prod", "worker-scaler", "apps/v1", "StatefulSet", "worker", nil, &max64, nil))

		res := readerFor(s).Read(context.Background(), Request{
			ActionID: "apps/StatefulSet/scale",
			Target:   target,
			Object:   sts,
		})
		if !res.Autoscaler.Present() || len(res.Autoscaler.Value.Controllers) != 1 {
			t.Fatalf("Autoscaler = %+v, want 1 KEDA ScaledObject", res.Autoscaler)
		}
		if got := res.Autoscaler.Value.Controllers[0]; got.Type != AutoscalerTypeKEDA || got.Name != "worker-scaler" || got.MinReplicas != nil || *got.MaxReplicas != 8 {
			t.Fatalf("got KEDA controller = %+v", got)
		}
	})
}

func TestAutoscalerAbsentVsDeniedVsIncomplete(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)

	t.Run("absent when HPA synced and KEDA not installed", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		s.addObject(target, dep)
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if !res.Autoscaler.Absent() {
			t.Fatalf("Autoscaler = %+v, want known absent", res.Autoscaler)
		}
	})

	t.Run("absent when both HPA and KEDA installed and synced with no matches", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedKEDA), true)
		s.addObject(target, dep)
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if !res.Autoscaler.Absent() {
			t.Fatalf("Autoscaler = %+v, want known absent", res.Autoscaler)
		}
	})

	t.Run("HPA access denied never reads HPA cache and reveals no existence oracle", func(t *testing.T) {
		for _, withHPA := range []bool{false, true} {
			s := newFakeSession(baseServedResources(), true)
			s.addObject(target, dep)
			if withHPA {
				s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "secret-hpa"),
					makeHPA("prod", "secret-hpa", "apps/v1", "Deployment", "web", nil, 5, 1, 1))
			}
			access := func(c *ownership.Catalog) ownership.Access {
				return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
					if group == "autoscaling" && resource == "horizontalpodautoscalers" {
						return false, true
					}
					return true, true
				})
			}
			res := readerFor(s).Read(context.Background(), Request{
				ActionID: "apps/Deployment/scale",
				Target:   target,
				Object:   dep,
				Access:   access,
			})
			if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserForbidden {
				t.Fatalf("withHPA=%v: Autoscaler = %+v, want incomplete/user_forbidden", withHPA, res.Autoscaler)
			}
			if s.indexedCalled[kindHPA] != 0 {
				t.Fatalf("withHPA=%v: Indexed(HPA) called %d times when caller was denied", withHPA, s.indexedCalled[kindHPA])
			}
		}
	})

	t.Run("KEDA denied with no HPA marks autoscaler incomplete; readable HPA still known", func(t *testing.T) {
		for _, withHPA := range []bool{false, true} {
			s := newFakeSession(baseServedResources(servedKEDA), true)
			s.addObject(target, dep)
			if withHPA {
				s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "keda-hpa-web"),
					makeHPA("prod", "keda-hpa-web", "apps/v1", "Deployment", "web", nil, 5, 2, 2, metav1.OwnerReference{
						APIVersion: "keda.sh/v1alpha1", Kind: "ScaledObject", Name: "hidden-so", UID: "uid-so", Controller: boolPtr(true),
					}))
			}
			access := func(c *ownership.Catalog) ownership.Access {
				return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
					if group == "keda.sh" && resource == "scaledobjects" {
						return false, true
					}
					return true, true
				})
			}
			res := readerFor(s).Read(context.Background(), Request{
				ActionID: "apps/Deployment/scale",
				Target:   target,
				Object:   dep,
				Access:   access,
			})
			if s.indexedCalled[kindScaledObject] != 0 {
				t.Fatalf("withHPA=%v: Indexed(ScaledObject) called despite denial", withHPA)
			}
			if withHPA {
				if !res.Autoscaler.Present() || len(res.Autoscaler.Value.Controllers) != 1 || !res.Autoscaler.Value.Controllers[0].ManagedByKEDA {
					t.Fatalf("withHPA=true: Autoscaler = %+v, want known KEDA-owned HPA", res.Autoscaler)
				}
			} else {
				if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserForbidden {
					t.Fatalf("withHPA=false: Autoscaler = %+v, want incomplete/user_forbidden", res.Autoscaler)
				}
			}
		}
	})

	t.Run("incomplete HPA or KEDA cache inventory", func(t *testing.T) {
		for _, reason := range []readreason.Code{
			readreason.KindSyncPending,
			readreason.KindSyncTimedOut,
			readreason.RadarKindNotCollected,
			readreason.RadarNamespaceNotCollected,
			readreason.RadarForbidden,
		} {
			s := newFakeSession(baseServedResources(), true)
			s.addObject(target, dep)
			s.indexedGaps[kindHPA] = []ownership.Gap{{Kind: kindHPA, Namespace: "prod", Reason: reason}}
			res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
			if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != reason {
				t.Fatalf("reason=%s: Autoscaler = %+v, want incomplete/%s", reason, res.Autoscaler, reason)
			}
		}
	})

	t.Run("partial discovery missing keda.sh group marks autoscaler incomplete", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), false, "keda.sh")
		s.addObject(target, dep)
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.ReadError {
			t.Fatalf("Autoscaler = %+v, want incomplete/read_error", res.Autoscaler)
		}
	})

	t.Run("undecided permission check marks autoscaler incomplete with user_permission_check_failed", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		s.addObject(target, dep)
		access := func(c *ownership.Catalog) ownership.Access {
			return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
				if group == "autoscaling" && resource == "horizontalpodautoscalers" {
					return false, false
				}
				return true, true
			})
		}
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep, Access: access})
		if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("Autoscaler = %+v, want incomplete/user_permission_check_failed", res.Autoscaler)
		}
	})
}

func TestGitOpsPositiveArgoAndFluxPolicies(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")

	t.Run("Argo CD Application with selfHeal and prune enabled", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", map[string]string{
			"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web",
		}, nil)
		s.addObject(target, dep)
		appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app")
		s.addRecorder(target, appRef, makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true, "prune": true}))

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if res.Autoscaler != nil {
			t.Fatalf("restart must not populate autoscaler fact: %+v", res.Autoscaler)
		}
		if !res.GitOps.Present() || res.GitOps.Value.Evidence != ownership.ManagerAgree || len(res.GitOps.Value.Controllers) != 1 {
			t.Fatalf("GitOps = %+v, want known agree with 1 controller", res.GitOps)
		}
		ctrl := res.GitOps.Value.Controllers[0]
		if ctrl.Tool != gitops.ToolArgoCD || ctrl.Name != "web-app" || ctrl.Namespace != "argocd" ||
			ctrl.AutoSync == nil || !*ctrl.AutoSync ||
			ctrl.SelfHeal == nil || !*ctrl.SelfHeal ||
			ctrl.Prune == nil || !*ctrl.Prune ||
			ctrl.Suspended != nil {
			t.Fatalf("Argo controller = %+v", ctrl)
		}
	})

	t.Run("Argo CD 3.x automated.enabled=false turns off selfHeal and prune", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		s.addObject(target, dep)
		appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app")
		s.addRecorder(target, appRef, makeArgoApp("argocd", "web-app", map[string]any{"enabled": false, "selfHeal": true, "prune": true}))

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/pause", Target: target, Object: dep})
		if !res.GitOps.Present() || res.GitOps.Value.Evidence != ownership.ManagerListed {
			t.Fatalf("GitOps = %+v, want known listed", res.GitOps)
		}
		ctrl := res.GitOps.Value.Controllers[0]
		if *ctrl.AutoSync || *ctrl.SelfHeal || *ctrl.Prune {
			t.Fatalf("Argo 3.x disabled automated policy leaked true flags: %+v", ctrl)
		}
	})

	t.Run("Flux Kustomization active and suspended on CronJob", func(t *testing.T) {
		cjTarget := resourceid.NewRef("batch", "CronJob", "prod", "nightly")
		for _, tc := range []struct {
			name      string
			prune     bool
			suspend   bool
			wantAuto  bool
			wantHeal  bool
			wantPrune bool
		}{
			{"active with prune", true, false, true, true, true},
			{"suspended with prune", true, true, false, false, true},
			{"active without prune", false, false, true, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newFakeSession(baseServedResources(servedFlux), true)
				cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "nightly", UID: "uid-cj"}}
				s.addObject(cjTarget, cj)
				ksRef := resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps")
				s.addRecorder(cjTarget, ksRef, makeFluxKustomization("flux-system", "apps", tc.prune, tc.suspend))

				res := readerFor(s).Read(context.Background(), Request{ActionID: "batch/CronJob/suspend", Target: cjTarget, Object: cj})
				if !res.GitOps.Present() {
					t.Fatalf("GitOps = %+v, want known present", res.GitOps)
				}
				ctrl := res.GitOps.Value.Controllers[0]
				if ctrl.Tool != gitops.ToolFluxCD || ctrl.Kind != "Kustomization" ||
					*ctrl.AutoSync != tc.wantAuto || *ctrl.SelfHeal != tc.wantHeal || *ctrl.Prune != tc.wantPrune || *ctrl.Suspended != tc.suspend {
					t.Fatalf("Kustomization controller = %+v", ctrl)
				}
			})
		}
	})

	t.Run("Flux HelmRelease driftDetection controls selfHeal and omits prune", func(t *testing.T) {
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
			s := newFakeSession(baseServedResources(servedHelm), true)
			dep := makeDeployment("prod", "web", "uid-web", nil, nil)
			s.addObject(target, dep)
			hrRef := resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "flux-system", "web")
			s.addRecorder(target, hrRef, makeFluxHelmRelease("flux-system", "web", tc.mode, tc.suspend))

			res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/rollback", Target: target, Object: dep})
			if !res.GitOps.Present() {
				t.Fatalf("mode=%q suspend=%v: GitOps = %+v, want present", tc.mode, tc.suspend, res.GitOps)
			}
			ctrl := res.GitOps.Value.Controllers[0]
			if ctrl.Tool != gitops.ToolFluxCD || ctrl.Kind != "HelmRelease" || *ctrl.SelfHeal != tc.wantHeal || ctrl.Prune != nil {
				t.Fatalf("mode=%q suspend=%v: HelmRelease controller = %+v", tc.mode, tc.suspend, ctrl)
			}
		}
	})

	t.Run("Flux HelmRelease with unreadable status inventory still resolves readable claimed manager", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedHelm), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, map[string]string{
			"helm.toolkit.fluxcd.io/name":      "web-release",
			"helm.toolkit.fluxcd.io/namespace": "flux-system",
		})
		s.addObject(target, dep)
		hrRef := resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "flux-system", "web-release")
		hrObj := makeFluxHelmRelease("flux-system", "web-release", "enabled", false)
		s.objects[hrRef] = hrObj
		s.recorders[target] = ownership.RecordingManagersRead{Unreadable: []resourceid.Ref{hrRef}}
		s.memberships[hrRef] = ownership.MembersRead{Manager: s.Object(hrRef), Membership: ownership.MembersUnreadable}

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if !res.GitOps.Present() || res.GitOps.Value.Evidence != ownership.ManagerClaimed {
			t.Fatalf("GitOps = %+v, want known claimed", res.GitOps)
		}
		ctrl := res.GitOps.Value.Controllers[0]
		if ctrl.Name != "web-release" || ctrl.SelfHeal == nil || !*ctrl.SelfHeal {
			t.Fatalf("controller = %+v", ctrl)
		}
	})

	t.Run("Shared and Disagree managers preserve all readable recorders", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", map[string]string{
			"argocd.argoproj.io/tracking-id": "app-b:apps/Deployment:prod/web",
		}, nil)
		s.addObject(target, dep)
		s.addRecorder(target, resourceid.NewRef("argoproj.io", "Application", "argocd", "app-a"), makeArgoApp("argocd", "app-a", map[string]any{"selfHeal": false}))
		s.addRecorder(target, resourceid.NewRef("argoproj.io", "Application", "argocd", "app-b"), makeArgoApp("argocd", "app-b", map[string]any{"selfHeal": true}))

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if !res.GitOps.Present() || res.GitOps.Value.Evidence != ownership.ManagerShared || len(res.GitOps.Value.Controllers) != 2 {
			t.Fatalf("GitOps = %+v, want shared with 2 controllers", res.GitOps)
		}
		if res.GitOps.Value.Controllers[0].Name != "app-b" {
			t.Fatalf("lead controller = %s, want app-b first", res.GitOps.Value.Controllers[0].Name)
		}
	})

	t.Run("GitOps inherited via controller ancestor sets Via", func(t *testing.T) {
		opServed := ownership.ServedResource{Group: "example.io", Version: "v1", Kind: "WebApp", Resource: "webapps", Namespaced: true, Verbs: gcVerbs}
		s := newFakeSession(baseServedResources(servedArgo, opServed), true)
		parentRef := resourceid.NewRef("example.io", "WebApp", "prod", "shop")
		parent := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.io/v1",
			"kind":       "WebApp",
			"metadata":   map[string]any{"namespace": "prod", "name": "shop", "uid": "uid-shop"},
		}}
		dep := makeDeployment("prod", "web", "uid-web", nil, nil, metav1.OwnerReference{
			APIVersion: "example.io/v1",
			Kind:       "WebApp",
			Name:       "shop",
			UID:        "uid-shop",
			Controller: boolPtr(true),
		})
		s.addObject(parentRef, parent)
		s.addObject(target, dep)
		s.addRecorder(parentRef, resourceid.NewRef("argoproj.io", "Application", "argocd", "platform"), makeArgoApp("argocd", "platform", map[string]any{"selfHeal": true}))

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if !res.GitOps.Present() || res.GitOps.Value.Via == nil || *res.GitOps.Value.Via != parentRef {
			t.Fatalf("GitOps = %+v, want known via %v", res.GitOps, parentRef)
		}
		if res.GitOps.Value.Controllers[0].Name != "platform" || !*res.GitOps.Value.Controllers[0].SelfHeal {
			t.Fatalf("controller = %+v", res.GitOps.Value.Controllers[0])
		}
	})
}

func TestGitOpsAbsentVsDeniedVsIncomplete(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")

	t.Run("absent when no GitOps CRDs are served even for restricted caller", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		s.addObject(target, dep)
		access := func(c *ownership.Catalog) ownership.Access {
			return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
				// Only allow reading the target Deployment itself.
				return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
			})
		}
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep, Access: access})
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent", res.GitOps)
		}
	})

	t.Run("absent when Argo CD served and caller has cluster-wide list access with no match", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		s.addObject(target, dep)
		access := func(c *ownership.Catalog) ownership.Access {
			return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
				if group == "argoproj.io" && resource == "applications" && verb == "list" && namespace == "" {
					return true, true
				}
				return group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get", true
			})
		}
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep, Access: access})
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent", res.GitOps)
		}
	})

	t.Run("native Helm annotations alone do not report GitOps controller", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", map[string]string{
			"meta.helm.sh/release-name":      "web",
			"meta.helm.sh/release-namespace": "prod",
		}, map[string]string{
			"app.kubernetes.io/managed-by": "Helm",
		})
		s.addObject(target, dep)
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent for native Helm", res.GitOps)
		}
	})

	t.Run("stale claim naming deleted Flux Kustomization reports absent when inventory complete", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedFlux), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, map[string]string{
			"kustomize.toolkit.fluxcd.io/name":      "deleted-ks",
			"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
		})
		s.addObject(target, dep)
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
		if !res.GitOps.Absent() {
			t.Fatalf("GitOps = %+v, want known absent for deleted claimed Kustomization", res.GitOps)
		}
	})

	t.Run("denied Argo CD access always returns incomplete/user_forbidden (with or without app or claim)", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			withApp     bool
			annotations map[string]string
		}{
			{"no app and no claim", false, nil},
			{"recording app without claim", true, nil},
			{"withheld Flux claim", false, nil},
			{"withheld Argo tracking claim", true, map[string]string{"argocd.argoproj.io/tracking-id": "secret-app:apps/Deployment:prod/web"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newFakeSession(baseServedResources(servedArgo, servedFlux), true)
				labels := map[string]string(nil)
				if tc.name == "withheld Flux claim" {
					labels = map[string]string{
						"kustomize.toolkit.fluxcd.io/name":      "secret-ks",
						"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
					}
					ksRef := resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "secret-ks")
					s.objects[ksRef] = makeFluxKustomization("flux-system", "secret-ks", true, false)
				}
				dep := makeDeployment("prod", "web", "uid-web", tc.annotations, labels)
				s.addObject(target, dep)
				if tc.withApp {
					appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "secret-app")
					s.addRecorder(target, appRef, makeArgoApp("argocd", "secret-app", map[string]any{"selfHeal": true}))
				}
				access := func(c *ownership.Catalog) ownership.Access {
					return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
						if group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get" {
							return true, true
						}
						return false, true
					})
				}
				res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep, Access: access})
				if res.GitOps == nil || res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserForbidden {
					t.Fatalf("GitOps = %+v, want incomplete/user_forbidden", res.GitOps)
				}
			})
		}
	})

	t.Run("caller with argocd-only list access sees matching Application without pod sentinel", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil)
		s.addObject(target, dep)
		appRef := resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app")
		s.addRecorder(target, appRef, makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true, "prune": false}))

		access := func(c *ownership.Catalog) ownership.Access {
			return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
				if group == "apps" && resource == "deployments" && namespace == "prod" && verb == "get" {
					return true, true
				}
				if group == "argoproj.io" && resource == "applications" && namespace == "argocd" && verb == "list" {
					return true, true
				}
				return false, true
			})
		}
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep, Access: access})
		if !res.GitOps.Present() || res.GitOps.Value.Controllers[0].Name != "web-app" || !*res.GitOps.Value.Controllers[0].SelfHeal {
			t.Fatalf("GitOps = %+v, want known web-app with selfHeal=true", res.GitOps)
		}
	})

	t.Run("incomplete GitOps inventory gaps, unreadable lists, and remote managers", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			read   ownership.RecordingManagersRead
			reason readreason.Code
		}{
			{"sync pending", ownership.RecordingManagersRead{Gaps: []ownership.Gap{{Kind: ownership.ArgoApplication, Reason: readreason.KindSyncPending}}}, readreason.KindSyncPending},
			{"radar forbidden", ownership.RecordingManagersRead{Gaps: []ownership.Gap{{Kind: ownership.ArgoApplication, Reason: readreason.RadarForbidden}}}, readreason.RadarForbidden},
			{"unreadable inventory", ownership.RecordingManagersRead{Unreadable: []resourceid.Ref{resourceid.NewRef("argoproj.io", "Application", "argocd", "broken")}}, readreason.ReadError},
			{"remote destination", ownership.RecordingManagersRead{Remote: []resourceid.Ref{resourceid.NewRef("argoproj.io", "Application", "argocd", "spoke")}}, readreason.ReadError},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := newFakeSession(baseServedResources(servedArgo), true)
				dep := makeDeployment("prod", "web", "uid-web", nil, nil)
				s.addObject(target, dep)
				s.recorders[target] = tc.read

				res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep})
				if res.GitOps == nil || res.GitOps.State != StateIncomplete || res.GitOps.Reason != tc.reason {
					t.Fatalf("GitOps = %+v, want incomplete/%s", res.GitOps, tc.reason)
				}
			})
		}
	})

	t.Run("withheld controller ancestor marks GitOps incomplete/user_forbidden", func(t *testing.T) {
		opServed := ownership.ServedResource{Group: "example.io", Version: "v1", Kind: "WebApp", Resource: "webapps", Namespaced: true, Verbs: gcVerbs}
		s := newFakeSession(baseServedResources(opServed), true)
		dep := makeDeployment("prod", "web", "uid-web", nil, nil, metav1.OwnerReference{
			APIVersion: "example.io/v1", Kind: "WebApp", Name: "shop", UID: "uid-shop", Controller: boolPtr(true),
		})
		s.addObject(target, dep)
		access := func(c *ownership.Catalog) ownership.Access {
			return NewExactAccess(c, func(group, resource, namespace, verb string) (bool, bool) {
				if group == "example.io" && resource == "webapps" {
					return false, true
				}
				return true, true
			})
		}
		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/restart", Target: target, Object: dep, Access: access})
		if res.GitOps == nil || res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserForbidden {
			t.Fatalf("GitOps = %+v, want incomplete/user_forbidden", res.GitOps)
		}
	})
}

func TestRequestLifecycleSecurityAndCacheValidation(t *testing.T) {
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)

	t.Run("authenticated context with nil Access fails closed", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		s.addObject(target, dep)
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"),
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web", nil, 5, 1, 1))
		s.addRecorder(target, resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}))

		ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "alice"})
		res := readerFor(s).Read(ctx, Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("Autoscaler = %+v, want fail-closed incomplete/user_permission_check_failed", res.Autoscaler)
		}
		if res.GitOps == nil || res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.UserPermissionCheckFailed {
			t.Fatalf("GitOps = %+v, want fail-closed incomplete/user_permission_check_failed", res.GitOps)
		}
	})

	t.Run("cache replaced mid-read discards positive facts", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		s.addObject(target, dep)
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"),
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web", nil, 5, 1, 1))
		s.addRecorder(target, resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}))
		s.validateErr = ownership.ErrCachesReplaced

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if res.Autoscaler == nil || res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.ConnectionChanged {
			t.Fatalf("Autoscaler = %+v, want incomplete/connection_changed", res.Autoscaler)
		}
		if res.GitOps == nil || res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.ConnectionChanged {
			t.Fatalf("GitOps = %+v, want incomplete/connection_changed", res.GitOps)
		}
	})

	t.Run("connection unbound before or after read fails with connection_changed", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		s.addObject(target, dep)
		calls := 0
		r := NewReaderWithSession(func(context.Context) (ownership.ReadSession, error) {
			return s, nil
		}, func(context.Context) bool {
			calls++
			return calls == 1 // becomes unbound after session opens
		})
		res := r.Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.ConnectionChanged ||
			res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.ConnectionChanged {
			t.Fatalf("res = %+v, want connection_changed on both facts", res)
		}
	})

	t.Run("target UID mismatch between live object and cache returns incomplete/read_error", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		s.addObject(target, makeDeployment("prod", "web", "uid-old", nil, nil))
		live := makeDeployment("prod", "web", "uid-new", nil, nil)

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: live})
		if res.Autoscaler.State != StateIncomplete || res.Autoscaler.Reason != readreason.ReadError ||
			res.GitOps.State != StateIncomplete || res.GitOps.Reason != readreason.ReadError {
			t.Fatalf("res = %+v, want incomplete/read_error on UID mismatch", res)
		}
	})

	t.Run("live target absent from informer cache still resolves HPA and GitOps", func(t *testing.T) {
		s := newFakeSession(baseServedResources(servedArgo), true)
		// Deployment is NOT in s.objects (informer lagging), only supplied live in req.Object.
		s.addObject(resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "web-hpa"),
			makeHPA("prod", "web-hpa", "apps/v1", "Deployment", "web", nil, 6, 2, 2))
		s.addRecorder(target, resourceid.NewRef("argoproj.io", "Application", "argocd", "web-app"), makeArgoApp("argocd", "web-app", map[string]any{"selfHeal": true}))

		res := readerFor(s).Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
		if !res.Autoscaler.Present() || !res.GitOps.Present() {
			t.Fatalf("res = (autoscaler=%+v, gitops=%+v), want both known present", res.Autoscaler, res.GitOps)
		}
	})

	t.Run("missing namespace or mismatched kind returns incomplete without panicking", func(t *testing.T) {
		s := newFakeSession(baseServedResources(), true)
		resNoNS := readerFor(s).Read(context.Background(), Request{
			ActionID: "apps/Deployment/scale",
			Target:   resourceid.NewRef("apps", "Deployment", "", "web"),
		})
		if resNoNS.Autoscaler.Reason != readreason.NamespaceRequired || resNoNS.GitOps.Reason != readreason.NamespaceRequired {
			t.Fatalf("resNoNS = %+v, want namespace_required", resNoNS)
		}
		resWrongKind := readerFor(s).Read(context.Background(), Request{
			ActionID: "apps/Deployment/scale",
			Target:   resourceid.NewRef("apps", "StatefulSet", "prod", "web"),
		})
		if resWrongKind.Autoscaler.Reason != readreason.ReadError || resWrongKind.GitOps.Reason != readreason.ReadError {
			t.Fatalf("resWrongKind = %+v, want read_error", resWrongKind)
		}
	})
}

func TestNewExactAccessVerbsMemoizationAndFallback(t *testing.T) {
	ambiguous := []ownership.ServedResource{
		{Group: "ambig.io", Version: "v1", Kind: "Thing", Resource: "things", Namespaced: true, Verbs: gcVerbs},
		{Group: "ambig.io", Version: "v1", Kind: "Thing", Resource: "otherthings", Namespaced: true, Verbs: gcVerbs},
	}
	catalog := ownership.NewCatalog(baseServedResources(append([]ownership.ServedResource{servedKEDA, servedArgo, servedFlux, servedHelm}, ambiguous...)...), true)

	type call struct{ group, resource, namespace, verb string }
	var calls []call
	acc := NewExactAccess(catalog, func(group, resource, namespace, verb string) (bool, bool) {
		calls = append(calls, call{group, resource, namespace, verb})
		if group == "autoscaling" && resource == "horizontalpodautoscalers" {
			return false, true
		}
		if group == "keda.sh" {
			return false, false
		}
		return true, true
	})

	// Secondary fact kinds check "list"; subject/ancestor kinds check "get".
	if got := acc.CanRead(kindHPA, "prod"); got != ownership.Denied {
		t.Fatalf("CanRead(HPA) = %v, want Denied", got)
	}
	// Second call for the same tuple must be memoized.
	if got := acc.CanRead(kindHPA, "prod"); got != ownership.Denied {
		t.Fatalf("second CanRead(HPA) = %v, want Denied", got)
	}
	if got := acc.CanRead(kindScaledObject, "prod"); got != ownership.Undecided {
		t.Fatalf("CanRead(ScaledObject) = %v, want Undecided", got)
	}
	if got := acc.CanRead(ownership.ArgoApplication, "argocd"); got != ownership.Allowed {
		t.Fatalf("CanRead(ArgoApplication) = %v, want Allowed", got)
	}
	if got := acc.CanRead(resourceid.GroupKind{Group: "apps", Kind: "Deployment"}, "prod"); got != ownership.Allowed {
		t.Fatalf("CanRead(Deployment) = %v, want Allowed", got)
	}
	// Ambiguous kind fails closed as Undecided without calling check.
	if got := acc.CanRead(resourceid.GroupKind{Group: "ambig.io", Kind: "Thing"}, "prod"); got != ownership.Undecided {
		t.Fatalf("CanRead(ambiguous) = %v, want Undecided", got)
	}
	// Unserved kind returns Allowed without calling check so catalog/cache reports why.
	if got := acc.CanRead(resourceid.GroupKind{Group: "missing.io", Kind: "Widget"}, "prod"); got != ownership.Allowed {
		t.Fatalf("CanRead(unserved) = %v, want Allowed", got)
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

	// Nil DecisionFunc fails closed as Undecided.
	nilAcc := NewExactAccess(catalog, nil)
	if got := nilAcc.CanRead(kindHPA, "prod"); got != ownership.Undecided {
		t.Fatalf("nil check CanRead(HPA) = %v, want Undecided", got)
	}
}

func TestNewReaderBoundConnectionLifecycle(t *testing.T) {
	r := NewReader()
	target := resourceid.NewRef("apps", "Deployment", "prod", "web")
	dep := makeDeployment("prod", "web", "uid-web", nil, nil)

	// Unbound context with no initialized cluster connection returns cluster_connecting.
	unconnected := r.Read(context.Background(), Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
	if unconnected.Autoscaler == nil || unconnected.Autoscaler.State != StateIncomplete || unconnected.Autoscaler.Reason != readreason.ClusterConnecting {
		t.Fatalf("unconnected Autoscaler = %+v, want incomplete/cluster_connecting", unconnected.Autoscaler)
	}
	if unconnected.GitOps == nil || unconnected.GitOps.State != StateIncomplete || unconnected.GitOps.Reason != readreason.ClusterConnecting {
		t.Fatalf("unconnected GitOps = %+v, want incomplete/cluster_connecting", unconnected.GitOps)
	}

	// Context bound to a non-serving connection returns connection_changed.
	staleCtx := k8s.WithConnection(context.Background(), &k8s.Connection{})
	stale := r.Read(staleCtx, Request{ActionID: "apps/Deployment/scale", Target: target, Object: dep})
	if stale.Autoscaler == nil || stale.Autoscaler.State != StateIncomplete || stale.Autoscaler.Reason != readreason.ConnectionChanged {
		t.Fatalf("stale Autoscaler = %+v, want incomplete/connection_changed", stale.Autoscaler)
	}
	if stale.GitOps == nil || stale.GitOps.State != StateIncomplete || stale.GitOps.Reason != readreason.ConnectionChanged {
		t.Fatalf("stale GitOps = %+v, want incomplete/connection_changed", stale.GitOps)
	}
}
