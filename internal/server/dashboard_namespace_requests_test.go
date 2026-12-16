package server

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func quota(t *testing.T, ns, name string, hard, used corev1.ResourceList) *corev1.ResourceQuota {
	return &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       corev1.ResourceQuotaSpec{Hard: hard},
		Status:     corev1.ResourceQuotaStatus{Hard: hard, Used: used},
	}
}

// A caller who can't list Nodes gets the requests of the Pods they can read,
// and quota use only where they can list quotas.
func TestDashboardNamespaceRequestsWithoutNodeAccess(t *testing.T) {
	limited := requestingPod(t, "team-a", "limited")
	limited.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: mustQty(t, "2"), corev1.ResourceMemory: mustQty(t, "2Gi")}
	bare := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: "team-a"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		Spec:       corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{}}},
	}
	done := requestingPod(t, "team-a", "done")
	done.Status.Phase = corev1.PodSucceeded
	client := fake.NewClientset(
		allocatableNode(t), limited, bare, done,
		requestingPod(t, "team-b", "api"), requestingPod(t, "other", "hidden"),
		quota(t, "team-a", "wide", corev1.ResourceList{corev1.ResourceRequestsCPU: mustQty(t, "8")}, corev1.ResourceList{corev1.ResourceRequestsCPU: mustQty(t, "500m")}),
		func() *corev1.ResourceQuota {
			q := quota(t, "team-a", "scoped", corev1.ResourceList{corev1.ResourceRequestsCPU: mustQty(t, "1")}, corev1.ResourceList{})
			q.Spec.Scopes = []corev1.ResourceQuotaScope{corev1.ResourceQuotaScopeBestEffort}
			return q
		}(),
		quota(t, "team-a", "tight", corev1.ResourceList{corev1.ResourceRequestsCPU: mustQty(t, "4"), corev1.ResourceRequestsMemory: mustQty(t, "4Gi")}, corev1.ResourceList{corev1.ResourceRequestsCPU: mustQty(t, "500m"), corev1.ResourceRequestsMemory: mustQty(t, "1Gi")}),
	)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name      string
		nodes     bool
		quotas    bool
		wantQuota bool
	}{
		{"nodes listable", true, true, false},
		{"no nodes, quotas listable", false, true, true},
		{"no nodes, quotas denied in one namespace", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "nsreq-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
			perms.SetCanI("list", "", "nodes", "", tc.nodes)
			for _, ns := range []string{"team-a", "team-b"} {
				perms.SetCanI("list", "apps", "deployments", ns, true)
				perms.SetCanI("list", "", "pods", ns, true)
			}
			perms.SetCanI("list", "", "resourcequotas", "team-a", true)
			perms.SetCanI("list", "", "resourcequotas", "team-b", tc.quotas)
			env.srv.seedUserPerms(user, nil, perms)

			got := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).NamespaceRequests
			if tc.nodes {
				if got != nil {
					t.Fatalf("namespaceRequests = %+v, want none when node pools are shown", got)
				}
				return
			}
			if got == nil {
				t.Fatal("namespaceRequests missing")
			}
			if got.Namespaces != 2 || got.Pods != 3 || got.CPURequestMillis != 1000 || got.MemoryRequestBytes != 2<<30 {
				t.Errorf("sums = %+v, want 3 Pods in 2 namespaces requesting 1 cpu and 2Gi", got)
			}
			if got.PodsWithoutRequests != 1 || got.PodsWithoutLimits != 2 || got.CPULimitMillis != 2000 {
				t.Errorf("gaps = %+v, want 1 Pod without requests, 2 without limits, 2 cpu limited", got)
			}
			if !tc.wantQuota {
				if got.Quota != nil {
					t.Errorf("quota = %+v, want nil when quotas aren't readable everywhere", got.Quota)
				}
				return
			}
			q := got.Quota
			if q == nil || q.Namespaces != 1 || q.CPUHardMillis != 4000 || q.CPUUsedMillis != 500 || q.MemoryHardBytes != 4<<30 {
				t.Errorf("quota = %+v, want team-a's tightest unscoped quota: 4 cpu, 4Gi", q)
			}
		})
	}
}

func TestEveryContainerLimitsCountsInitContainers(t *testing.T) {
	limited := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: mustQty(t, "1"), corev1.ResourceMemory: mustQty(t, "1Gi")}}
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Resources: limited}}}}
	if !everyContainerLimits(pod) {
		t.Fatal("a Pod whose only container is limited should count as limited")
	}
	pod.Spec.InitContainers = []corev1.Container{{Name: "sidecar"}}
	if everyContainerLimits(pod) {
		t.Fatal("an unlimited init container leaves the Pod unlimited")
	}
}
