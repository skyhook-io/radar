package accelerators

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodVClusterTenant(t *testing.T) {
	t.Run("non-vcluster pod returns nil", func(t *testing.T) {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "train-0"}}
		if got := PodVClusterTenant(pod); got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
		if got := PodVClusterTenant(nil); got != nil {
			t.Fatalf("nil pod: got %+v, want nil", got)
		}
	})

	t.Run("extracts verified single-namespace sync metadata", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "host-alpha",
				Name:      "trainer-0-x-default-x-vc-alpha",
				Labels: map[string]string{
					LabelVClusterManagedBy: "vc-alpha",
				},
				Annotations: map[string]string{
					AnnotationVClusterObjectNamespace: "default",
					AnnotationVClusterObjectName:      "trainer-0",
					AnnotationVClusterObjectUID:       "tenant-uid-123",
				},
			},
		}
		got := PodVClusterTenant(pod)
		if got == nil {
			t.Fatal("expected non-nil VClusterTenant")
		}
		if got.ID != "host-alpha/vc-alpha" || got.Name != "vc-alpha" || got.HostNamespace != "host-alpha" {
			t.Errorf("identity = %+v", got)
		}
		if got.TenantNamespace != "default" || got.TenantName != "trainer-0" || got.TenantUID != "tenant-uid-123" {
			t.Errorf("tenant fields = %+v", got)
		}
	})

	t.Run("same vcluster name in different host namespaces gets distinct IDs", func(t *testing.T) {
		p1 := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "p", Labels: map[string]string{LabelVClusterManagedBy: "dev"}}}
		p2 := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "p", Labels: map[string]string{LabelVClusterManagedBy: "dev"}}}
		t1, t2 := PodVClusterTenant(p1), PodVClusterTenant(p2)
		if t1 == nil || t2 == nil || t1.ID == t2.ID || t1.ID != "team-a/dev" || t2.ID != "team-b/dev" {
			t.Fatalf("t1=%+v t2=%+v, want distinct composite IDs", t1, t2)
		}
	})
}
