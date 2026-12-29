package topology

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/ownership"
)

func metalLBPool(namespace, name string) runtime.Object {
	return projectionCR("metallb.io", "IPAddressPool", namespace, name, map[string]any{})
}

func metalLBService(namespace, name, annotation, pool string, change func(*corev1.Service)) runtime.Object {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: map[string]string{annotation: pool}},
		Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
		Status:     corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.10"}}}},
	}
	if change != nil {
		change(svc)
	}
	return projectionObject(svc, "", "Service")
}

const (
	allocatedFrom       = "metallb.io/ip-allocated-from-pool"
	legacyAllocatedFrom = "metallb.universe.tf/ip-allocated-from-pool"
)

func TestMetalLBPoolAndServiceLinkThroughTheAllocatedPool(t *testing.T) {
	pool := metalLBPool("metallb-system", "edge")
	poolRef := refOf(projectionRef(pool))
	web := metalLBService("shop", "web", allocatedFrom, "edge", nil)
	legacy := metalLBService("shop", "old", legacyAllocatedFrom, "edge", nil)
	unlinked := map[string]runtime.Object{
		"only requested":  metalLBService("shop", "requested", "metallb.io/address-pool", "edge", nil),
		"no address yet":  metalLBService("shop", "pending", allocatedFrom, "edge", func(s *corev1.Service) { s.Status = corev1.ServiceStatus{} }),
		"now ClusterIP":   metalLBService("shop", "internal", allocatedFrom, "edge", func(s *corev1.Service) { s.Spec.Type = corev1.ServiceTypeClusterIP }),
		"pool is missing": metalLBService("shop", "orphan", allocatedFrom, "gone", nil),
	}
	objects := []runtime.Object{pool, web, legacy}
	for _, svc := range unlinked {
		objects = append(objects, svc)
	}
	s := newProjectionSession(t, objects...)
	all := ownership.Unrestricted()

	for _, svc := range []runtime.Object{web, legacy} {
		if rel := projectionAnswer(t, s, svc, all, all); !slices.Equal(rel.Dependencies, []ResourceRef{poolRef}) {
			t.Errorf("%v dependencies = %+v, want the pool", projectionRef(svc), rel.Dependencies)
		}
	}
	for name, svc := range unlinked {
		if rel := projectionAnswer(t, s, svc, all, all); len(rel.Dependencies) != 0 {
			t.Errorf("%s: dependencies = %+v, want none", name, rel.Dependencies)
		}
	}
	rel := projectionAnswer(t, s, pool, all, all)
	if len(rel.Dependents) != 2 || !slices.Contains(rel.Dependents, refOf(projectionRef(web))) || !slices.Contains(rel.Dependents, refOf(projectionRef(legacy))) {
		t.Errorf("pool dependents = %+v, want both Services", rel.Dependents)
	}
}

func TestMetalLBAmbiguousPoolNameLinksNothing(t *testing.T) {
	a, b := metalLBPool("metallb-system", "edge"), metalLBPool("metallb-old", "edge")
	web := metalLBService("shop", "web", allocatedFrom, "edge", nil)
	s := newProjectionSession(t, a, b, web)
	for _, access := range []ownership.Access{ownership.Unrestricted(), projectionAccess{namespaces: []string{"shop", "metallb-system"}}} {
		if rel := projectionAnswer(t, s, web, access, ownership.Unrestricted()); len(rel.Dependencies) != 0 {
			t.Errorf("Service dependencies = %+v, want none", rel.Dependencies)
		}
		if rel := projectionAnswer(t, s, a, access, ownership.Unrestricted()); len(rel.Dependents) != 0 {
			t.Errorf("pool dependents = %+v, want none", rel.Dependents)
		}
	}
}

func TestMetalLBLinksFollowTheCallersAccess(t *testing.T) {
	pool := metalLBPool("metallb-system", "edge")
	web, other := metalLBService("shop", "web", allocatedFrom, "edge", nil), metalLBService("team", "api", allocatedFrom, "edge", nil)
	s := newProjectionSession(t, pool, web, other)

	rel, coverage := longhornAnswer(t, s, web, projectionAccess{namespaces: []string{"shop"}})
	if len(rel.Dependencies) != 0 || !coverage["direct"].Narrowed {
		t.Errorf("pool outside the caller's namespaces: dependencies = %+v, coverage = %+v; want none, narrowed", rel.Dependencies, coverage)
	}
	rel, coverage = longhornAnswer(t, s, pool, projectionAccess{namespaces: []string{"shop", "metallb-system"}})
	if !slices.Equal(rel.Dependents, []ResourceRef{refOf(projectionRef(web))}) || !coverage["direct"].Narrowed {
		t.Errorf("dependents = %+v, coverage = %+v; want only shop/web, narrowed", rel.Dependents, coverage)
	}

	adv := projectionCR("metallb.io", "BGPAdvertisement", "metallb-system", "all", map[string]any{})
	peer := projectionCR("metallb.io", "BGPPeer", "metallb-system", "tor", map[string]any{})
	s = newProjectionSession(t, pool, adv, peer)
	rel, coverage = longhornAnswer(t, s, adv, projectionAccess{denied: []string{"BGPPeer"}})
	if !slices.Equal(rel.Dependencies, []ResourceRef{refOf(projectionRef(pool))}) || !coverage["metalLBAdvertisements"].Narrowed {
		t.Errorf("dependencies = %+v, coverage = %+v; want the pool only, narrowed", rel.Dependencies, coverage)
	}
}
