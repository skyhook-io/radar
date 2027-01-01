package k8s

import (
	"context"
	"fmt"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func testImageManagedFields(container string) string {
	return `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"` + container + `\"}":{".":{},"f:image":{},"f:name":{}}}}}}}`
}

func testManagedEntry(manager string, op metav1.ManagedFieldsOperationType, at time.Time, fields, subresource string) metav1.ManagedFieldsEntry {
	mt := metav1.NewTime(at)
	return metav1.ManagedFieldsEntry{
		Manager:     manager,
		Operation:   op,
		Time:        &mt,
		FieldsType:  "FieldsV1",
		FieldsV1:    &metav1.FieldsV1{Raw: []byte(fields)},
		Subresource: subresource,
	}
}

func TestWorkloadImageSetterIndex_CaptureAndDelete(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "prod",
			Name:            "api",
			UID:             "dep-uid",
			ResourceVersion: "10",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, t0, `{"f:spec":{"f:replicas":{}}}`, ""),
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("api"), ""),
				testManagedEntry("ci-deployer", metav1.ManagedFieldsOperationApply, t1, testImageManagedFields("api"), ""),
				testManagedEntry("kube-controller-manager", metav1.ManagedFieldsOperationUpdate, t1.Add(time.Minute), `{"f:status":{"f:replicas":{}}}`, "status"),
				testManagedEntry("sidecar-injector", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("sidecar"), ""),
			},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "api", Image: "ghcr.io/acme/api:v1"},
						{Name: "sidecar", Image: "envoy:1"},
					},
				},
			},
		},
	}

	idx := newWorkloadImageSetterIndex()
	idx.capture(dep)

	// Simulate DropManagedFields stripping managedFields before a watch-list
	// second transform pass for the same version.
	depCopy := dep.DeepCopy()
	depCopy.ManagedFields = nil
	idx.capture(depCopy)

	got := idx.load("dep-uid", "10")
	if len(got) != 1 || got["sidecar"].Manager != "sidecar-injector" {
		t.Fatalf("load(dep-uid, 10) = %+v, want only sidecar=sidecar-injector (shared api image ownership must be omitted)", got)
	}
	if _, hasAPI := got["api"]; hasAPI {
		t.Fatalf("load(dep-uid, 10) unexpectedly attributed shared api image owner: %+v", got["api"])
	}
	if idx.load("dep-uid", "99") != nil {
		t.Fatalf("load with mismatched resourceVersion = %+v, want nil", idx.load("dep-uid", "99"))
	}

	// Ancestor-leaf ownership covers all template containers.
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "prod",
			Name:            "db",
			UID:             "sts-uid",
			ResourceVersion: "3",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("helm", metav1.ManagedFieldsOperationApply, t0, `{"f:spec":{"f:template":{}}}`, ""),
			},
		},
		Spec: appsv1.StatefulSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Image: "postgres:17"}}},
			},
		},
	}
	idx.capture(sts)
	if got := idx.load("sts-uid", "3"); got["db"].Manager != "helm" {
		t.Fatalf("StatefulSet load = %+v, want db=helm", got)
	}

	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "kube-system",
			Name:            "agent",
			UID:             "ds-uid",
			ResourceVersion: "5",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("flux-controller", metav1.ManagedFieldsOperationApply, t0, testImageManagedFields("agent"), ""),
			},
		},
		Spec: appsv1.DaemonSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "agent:v2"}}},
			},
		},
	}
	idx.capture(ds)
	if got := idx.load("ds-uid", "5"); got["agent"].Manager != "flux-controller" {
		t.Fatalf("DaemonSet load = %+v, want agent=flux-controller", got)
	}

	// Updating RV keeps cur and prev so a concurrent lister read of the prior RV still resolves.
	depV11 := dep.DeepCopy()
	depV11.ResourceVersion = "11"
	depV11.ManagedFields = []metav1.ManagedFieldsEntry{
		testManagedEntry("kubectl-set-image", metav1.ManagedFieldsOperationUpdate, t1.Add(time.Minute), testImageManagedFields("api"), ""),
	}
	idx.capture(depV11)
	if got := idx.load("dep-uid", "11"); got["api"].Manager != "kubectl-set-image" {
		t.Fatalf("load(dep-uid, 11) = %+v, want kubectl-set-image", got)
	}
	if got := idx.load("dep-uid", "10"); len(got) != 1 || got["sidecar"].Manager != "sidecar-injector" {
		t.Fatalf("load(dep-uid, 10) after update = %+v, want only sidecar=sidecar-injector", got)
	}

	// Delete cleans the map entry.
	idx.observeChange(nil, ResourceChange{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "api",
		UID:       "dep-uid",
		Operation: k8score.OpDelete,
	}, depV11, nil)
	if idx.load("dep-uid", "11") != nil || idx.load("dep-uid", "10") != nil {
		t.Fatalf("expected dep-uid to be cleaned after delete")
	}
	idx.mu.RLock()
	_, stillPresent := idx.entries["dep-uid"]
	idx.mu.RUnlock()
	if stillPresent {
		t.Fatalf("dep-uid still present in entries map after delete")
	}
}

func TestWorkloadImageSetterIndex_BoundedEviction(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	idx := newWorkloadImageSetterIndex()
	idx.limit = 2

	for i := range 3 {
		uid := types.UID(fmt.Sprintf("uid-%d", i))
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       "prod",
				Name:            fmt.Sprintf("app-%d", i),
				UID:             uid,
				ResourceVersion: "1",
				ManagedFields: []metav1.ManagedFieldsEntry{
					testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("app"), ""),
				},
			},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "img:v1"}}},
				},
			},
		}
		idx.capture(dep)
	}

	if idx.load("uid-0", "1") != nil {
		t.Fatalf("expected oldest entry uid-0 to be evicted")
	}
	if idx.load("uid-1", "1")["app"].Manager != "argocd-controller" || idx.load("uid-2", "1")["app"].Manager != "argocd-controller" {
		t.Fatalf("expected uid-1 and uid-2 to remain")
	}
}

func TestResourceCache_CapturesImageSetByAndCleansOnDelete(t *testing.T) {
	t.Cleanup(ResetTestState)
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       "prod",
			Name:            "api",
			UID:             "dep-cache-uid",
			ResourceVersion: "42",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("app"), ""),
			},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "ghcr.io/acme/api:v1"}}},
			},
		},
	}

	client := fake.NewClientset(dep)
	if err := InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	cache := GetResourceCache()

	cached, err := cache.Deployments().Deployments("prod").Get("api")
	if err != nil {
		t.Fatalf("get cached deployment: %v", err)
	}
	if len(cached.ManagedFields) != 0 {
		t.Fatalf("cached deployment still has %d managedFields, want stripped", len(cached.ManagedFields))
	}
	got := cache.WorkloadImageSetBy(cached.UID, cached.ResourceVersion)
	if got["app"].Manager != "argocd-controller" {
		t.Fatalf("WorkloadImageSetBy = %+v, want argocd-controller", got)
	}

	if !WaitForTestWatch(client, "deployments") {
		t.Fatal("the watch on deployments never opened")
	}
	if err := client.AppsV1().Deployments("prod").Delete(context.Background(), "api", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete deployment: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cache.WorkloadImageSetBy(cached.UID, cached.ResourceVersion) == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("WorkloadImageSetBy was not cleaned after Deployment delete: %+v", cache.WorkloadImageSetBy(cached.UID, cached.ResourceVersion))
}

func TestImageFieldManager_DotOwnershipIsNotLeaf(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)

	// One manager owns only "." of the container element (its existence, not
	// its children) with a newer timestamp; another owns f:image.
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api",
			UID:       "dep-dot-uid",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationApply, t0,
					`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{"f:image":{}}}}}}}`, ""),
				testManagedEntry("hpa-or-mutator", metav1.ManagedFieldsOperationApply, t1,
					`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{".":{}}}}}}}`, ""),
			},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "ghcr.io/acme/api:v1"}}},
			},
		},
	}

	got := ImageFieldManager(dep, "app")
	if got == nil || got.Manager != "argocd-controller" {
		t.Fatalf("ImageFieldManager = %+v, want argocd-controller (manager owning only '.' must not claim f:image)", got)
	}

	// Ancestor owning only "." (existence) also must not claim all children.
	dotAncestor := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api",
			UID:       "dep-dot-anc",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("creator", metav1.ManagedFieldsOperationApply, t1,
					`{"f:spec":{"f:template":{".":{}}}}`, ""),
			},
		},
		Spec: dep.Spec,
	}
	if got := ImageFieldManager(dotAncestor, "app"); got != nil {
		t.Fatalf("ImageFieldManager for '.'-only ancestor = %+v, want nil", got)
	}
}

func TestImageFieldManager_SharedOwnershipAmbiguousSameManagerAllowed(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)

	shared := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: "api", UID: "dep-shared",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("kubectl-set", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("api"), ""),
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationApply, t1, testImageManagedFields("api"), ""),
			},
		},
	}
	if got := ImageFieldManager(shared, "api"); got != nil {
		t.Fatalf("ImageFieldManager for shared f:image = %+v, want nil", got)
	}

	sameManager := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod", Name: "api", UID: "dep-same",
			ManagedFields: []metav1.ManagedFieldsEntry{
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t0, testImageManagedFields("api"), ""),
				testManagedEntry("argocd-controller", metav1.ManagedFieldsOperationApply, t1, testImageManagedFields("api"), ""),
			},
		},
	}
	got := ImageFieldManager(sameManager, "api")
	if got == nil || got.Manager != "argocd-controller" || got.Time == nil || !got.Time.Equal(t1) {
		t.Fatalf("ImageFieldManager for duplicate same-manager entries = %+v, want argocd-controller at %v", got, t1)
	}
}
