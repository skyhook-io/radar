package k8s

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// metalLBTestPool has assigned and available IPv4, then IPv6 counters; no
// counters means MetalLB hasn't reported any.
func metalLBTestPool(name string, spec map[string]any, counters ...int64) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": "metallb.io/v1beta1", "kind": "IPAddressPool",
		"metadata": map[string]any{"name": name, "namespace": "metallb-system"},
		"spec":     spec,
	}
	if len(counters) == 4 {
		obj["status"] = map[string]any{
			"assignedIPv4": counters[0], "availableIPv4": counters[1],
			"assignedIPv6": counters[2], "availableIPv6": counters[3],
		}
	}
	return &unstructured.Unstructured{Object: obj}
}

func metalLBTestService(annotations map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", Annotations: annotations, CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
		Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, IPFamilies: []corev1.IPFamily{corev1.IPv4Protocol}},
	}
}

func TestExplainMetalLBPending(t *testing.T) {
	const generic, cloud = "generic message", "cloud advice"
	class := "example.com/lb"
	dual := []corev1.IPFamily{corev1.IPv4Protocol, corev1.IPv6Protocol}
	require, prefer := corev1.IPFamilyPolicyRequireDualStack, corev1.IPFamilyPolicyPreferDualStack
	manual := map[string]any{"autoAssign": false}
	wants := map[string]string{"metallb.io/address-pool": "small"}

	for _, tc := range []struct {
		name        string
		annotations map[string]string
		mutate      func(*corev1.Service)
		pools       []*unstructured.Unstructured
		partial     bool
		message     string // what the message says
		claimed     bool   // rests on the pools, so it needs access to them
		cloudAdvice bool
	}{
		{name: "no MetalLB keeps the cloud advice", partial: true, message: generic, cloudAdvice: true},
		{name: "MetalLB has no pools", message: "MetalLB has no address pools", claimed: true},
		{name: "a requested pool when there are none", annotations: wants, message: `"small", which doesn't exist`, claimed: true},
		{name: "a class when there are no pools", mutate: func(s *corev1.Service) { s.Spec.LoadBalancerClass = &class }, message: generic, cloudAdvice: true},
		{name: "requested pool is full", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 0, 0), metalLBTestPool("free", nil, 0, 9, 0, 0)}, message: `"small", which has no free IPv4 addresses`, claimed: true},
		{name: "deprecated annotation", annotations: map[string]string{"metallb.universe.tf/address-pool": "small"}, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 0, 0)}, message: `"small", which has no free IPv4 addresses`, claimed: true},
		{name: "requested pool is missing", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("other", nil, 2, 0, 0, 0)}, message: `"small", which doesn't exist`, claimed: true},
		{name: "a partial view never says missing", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("other", nil, 2, 0, 0, 0)}, partial: true, message: `requests MetalLB pool "small" but has no`},
		{name: "requested pool has free addresses", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 1, 1, 0, 0)}, message: `requests MetalLB pool "small" but has no`},
		{name: "no counters is not full", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil)}, message: `requests MetalLB pool "small" but has no`},
		{name: "a pool MetalLB hasn't loaded has no addresses", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 0, 0, 0, 0)}, message: `"small", which has no IPv4 addresses`, claimed: true},
		{name: "two pools share the name", annotations: wants, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 0, 0), metalLBTestPool("small", nil, 2, 0, 0, 0)}, message: `requests MetalLB pool "small" but has no`},
		{name: "requested pool with a class", annotations: wants, mutate: func(s *corev1.Service) { s.Spec.LoadBalancerClass = &class }, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 0, 0)}, message: "no free IPv4", claimed: true},
		{name: "a requested address is not blamed on the pool", annotations: map[string]string{"metallb.io/address-pool": "small", "metallb.io/loadBalancerIPs": "10.0.0.1"}, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 0, 0)}, message: `requests MetalLB pool "small" but has no`},
		{name: "dual stack required, one family full", annotations: wants, mutate: func(s *corev1.Service) { s.Spec.IPFamilies, s.Spec.IPFamilyPolicy = dual, &require }, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 1, 5)}, message: "no free IPv4 addresses", claimed: true},
		{name: "dual stack preferred, one family free", annotations: wants, mutate: func(s *corev1.Service) { s.Spec.IPFamilies, s.Spec.IPFamilyPolicy = dual, &prefer }, pools: []*unstructured.Unstructured{metalLBTestPool("small", nil, 2, 0, 1, 5)}, message: "but has no assigned"},
		{name: "every automatic pool is full", pools: []*unstructured.Unstructured{metalLBTestPool("b", nil, 2, 0, 0, 0), metalLBTestPool("a", nil, 2, 0, 0, 0), metalLBTestPool("manual", manual, 0, 9, 0, 0)}, message: "is full: a, b", claimed: true},
		{name: "one automatic pool is free", pools: []*unstructured.Unstructured{metalLBTestPool("a", nil, 2, 0, 0, 0), metalLBTestPool("b", nil, 0, 2, 0, 0)}, message: generic},
		{name: "one automatic pool is unknown", pools: []*unstructured.Unstructured{metalLBTestPool("a", nil, 2, 0, 0, 0), metalLBTestPool("b", nil)}, message: generic},
		{name: "a free pool reserved for some Services is undecided", pools: []*unstructured.Unstructured{metalLBTestPool("a", nil, 2, 0, 0, 0), metalLBTestPool("b", map[string]any{"serviceAllocation": map[string]any{"priority": int64(1)}}, 0, 2, 0, 0)}, message: generic},
		{name: "no pool assigns automatically", pools: []*unstructured.Unstructured{metalLBTestPool("manual", manual, 0, 9, 0, 0)}, message: "no MetalLB pool assigns addresses automatically", claimed: true},
		{name: "a class without a MetalLB request is someone else's", mutate: func(s *corev1.Service) { s.Spec.LoadBalancerClass = &class }, pools: []*unstructured.Unstructured{metalLBTestPool("a", nil, 2, 0, 0, 0)}, message: generic, cloudAdvice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := metalLBTestService(tc.annotations)
			if tc.mutate != nil {
				tc.mutate(svc)
			}
			det := Detection{Message: generic, Action: cloud}
			explainMetalLBPending(&det, svc, metalLBPools{items: tc.pools, complete: !tc.partial})
			if !strings.Contains(det.Message, tc.message) {
				t.Errorf("message = %q, want it to contain %q", det.Message, tc.message)
			}
			if (det.Action == cloud) != tc.cloudAdvice {
				t.Errorf("action = %q, cloud advice wanted: %v", det.Action, tc.cloudAdvice)
			}
			// The issue view leads with a cause and moves the message below it.
			if det.Cause != "" {
				t.Errorf("cause = %q, want the message to lead", det.Cause)
			}
			if claimed := len(det.RequiredReads) > 0; claimed != tc.claimed || claimed != (det.Degraded != nil) {
				t.Fatalf("reads = %v, degraded = %v; claimed wanted: %v", det.RequiredReads, det.Degraded, tc.claimed)
			}
			if tc.claimed {
				told := det.Degraded.Message + det.Degraded.Cause + det.Degraded.Action
				for _, secret := range []string{"free", "full", "exist", "automatically"} {
					if strings.Contains(told, secret) {
						t.Errorf("the degraded form %q reveals pool state", told)
					}
				}
			}
		})
	}
}

func TestDetectProblemsExplainsPendingServiceFromWatchedPools(t *testing.T) {
	if err := InitTestResourceCache(fake.NewClientset(metalLBTestService(map[string]string{"metallb.io/address-pool": "small"}))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestState)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{metalLBPoolGVR: "IPAddressPoolList"}, metalLBTestPool("small", nil, 2, 0, 0, 0))
	if err := InitTestDynamicResourceCache(dyn, []APIResource{
		{Group: "metallb.io", Version: "v1beta1", Kind: "IPAddressPool", Name: "ipaddresspools", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetTestDynamicState)
	if err := GetDynamicResourceCache().EnsureWatching(metalLBPoolGVR); err != nil {
		t.Fatal(err)
	}

	var last string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if p, ok := lookupProblem(DetectProblems(GetResourceCache(), ""), "Service", "web", "LoadBalancer pending"); ok {
			if last = p.Message; strings.Contains(last, "no free IPv4 addresses") {
				if p.Fingerprint != "svc:loadbalancer-pending" {
					t.Fatalf("fingerprint = %q", p.Fingerprint)
				}
				return
			}
		}
	}
	t.Fatalf("message = %q, want the full pool", last)
}
