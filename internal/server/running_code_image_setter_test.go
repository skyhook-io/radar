package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func imageFields(container string) string {
	return `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"` + container + `\"}":{".":{},"f:image":{},"f:name":{}}}}}}}`
}

func managedEntry(manager string, op metav1.ManagedFieldsOperationType, at time.Time, fields, subresource string) metav1.ManagedFieldsEntry {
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

func setterDeployment(image string, managed ...metav1.ManagedFieldsEntry) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api", UID: "dep-uid", ManagedFields: managed},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "sidecar", Image: "envoy:1"}, {Name: "api", Image: image}},
		}}},
	}
}

var setterRoot = k8s.RunningCodeRoot{Group: "apps", Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: "dep-uid"}

func TestReadImageSetter(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	seen := t1.Add(15 * time.Minute)
	managed := []metav1.ManagedFieldsEntry{
		managedEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, t0, `{"f:metadata":{"f:labels":{}},"f:spec":{"f:replicas":{}}}`, ""),
		managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t1, imageFields("api"), ""),
		managedEntry("kube-controller-manager", metav1.ManagedFieldsOperationUpdate, t1.Add(time.Minute), `{"f:status":{"f:replicas":{}}}`, "status"),
		managedEntry("sidecar-injector", metav1.ManagedFieldsOperationUpdate, t1.Add(2*time.Minute), imageFields("sidecar"), ""),
	}

	t.Run("names the manager that owns the container's image", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", managed...))
		got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen)
		if got == nil || got.Manager != "argocd-controller" || got.Operation != "Update" || got.Time == nil || !got.Time.Equal(t1) {
			t.Fatalf("setter = %+v, want argocd-controller Update at %s", got, t1)
		}
	})

	t.Run("the latest of several owners set it", func(t *testing.T) {
		shared := append(managed[:0:0], managed...)
		shared = append(shared, managedEntry("ci-deployer", metav1.ManagedFieldsOperationApply, t1.Add(10*time.Minute), imageFields("api"), ""))
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", shared...))
		got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen)
		if got == nil || got.Manager != "ci-deployer" || got.Operation != "Apply" {
			t.Fatalf("setter = %+v, want ci-deployer Apply", got)
		}
	})

	t.Run("a template that moved on to another image answers nothing", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v43", managed...))
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen); got != nil {
			t.Fatalf("setter = %+v, want nil", got)
		}
	})

	t.Run("a replaced workload answers nothing", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", managed...))
		root := setterRoot
		root.UID = "other-uid"
		if got := readImageSetter(context.Background(), client, root, "api", "ghcr.io/acme/api:v42", seen); got != nil {
			t.Fatalf("setter = %+v, want nil", got)
		}
	})

	t.Run("no manager owns the image", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", managed[0], managed[2]))
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen); got != nil {
			t.Fatalf("setter = %+v, want nil", got)
		}
	})

	t.Run("a denied read answers nothing", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", managed...))
		client.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "api", nil)
		})
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen); got != nil {
			t.Fatalf("setter = %+v, want nil", got)
		}
	})

	t.Run("a manager that last wrote long before the change did not start it", func(t *testing.T) {
		// Argo CD applied a moving tag at 08:00; at 10:00 the tag moved and
		// a restart pulled it. The image field's owner is still Argo CD.
		applied := []metav1.ManagedFieldsEntry{
			managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t0.Add(-time.Hour), imageFields("api"), ""),
			managedEntry("kubectl-rollout", metav1.ManagedFieldsOperationUpdate, t1, `{"f:spec":{"f:template":{"f:metadata":{"f:annotations":{"f:kubectl.kubernetes.io/restartedAt":{}}}}}}`, ""),
		}
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:staging", applied...))
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:staging", t1.Add(time.Minute)); got != nil {
			t.Fatalf("setter = %+v, want nil for a write two hours before the change", got)
		}
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:staging", t0.Add(-time.Hour+20*time.Minute)); got == nil || got.Manager != "argocd-controller" {
			t.Fatalf("setter = %+v, want argocd-controller for a change seen 20 minutes after its write", got)
		}
	})

	t.Run("a manager that last wrote after observation plus skew is rejected", func(t *testing.T) {
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", managed...))
		// t1 is the manager write time; an observation 2 minutes before t1 means
		// this write happened after the observed change (beyond 1m clock skew).
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", t1.Add(-2*time.Minute)); got != nil {
			t.Fatalf("setter = %+v, want nil for a write after observation + 1m skew", got)
		}
		// Within 1m clock skew is still accepted.
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", t1.Add(-30*time.Second)); got == nil || got.Manager != "argocd-controller" {
			t.Fatalf("setter = %+v, want argocd-controller within 1m skew", got)
		}
	})

	t.Run("an owner entry with no time answers nothing", func(t *testing.T) {
		entry := managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, t1, imageFields("api"), "")
		entry.Time = nil
		client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42", entry))
		if got := readImageSetter(context.Background(), client, setterRoot, "api", "ghcr.io/acme/api:v42", seen); got != nil {
			t.Fatalf("setter = %+v, want nil", got)
		}
	})

	t.Run("a StatefulSet is read the same way", func(t *testing.T) {
		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "db", UID: "sts-uid", ManagedFields: []metav1.ManagedFieldsEntry{
				managedEntry("helm", metav1.ManagedFieldsOperationUpdate, t0, imageFields("db"), ""),
			}},
			Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Image: "postgres:17"}}}}},
		}
		root := k8s.RunningCodeRoot{Group: "apps", Kind: "StatefulSet", APIVersion: "apps/v1", Namespace: "prod", Name: "db", UID: "sts-uid"}
		got := readImageSetter(context.Background(), fake.NewClientset(sts), root, "db", "postgres:17", t0.Add(time.Minute))
		if got == nil || got.Manager != "helm" {
			t.Fatalf("setter = %+v, want helm", got)
		}
	})
}

func TestRunningCodeResolver_RecordsImageSetterOnNewSide(t *testing.T) {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:v42",
		managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, at, imageFields("api"), "")))
	newDigest := "ghcr.io/acme/api@sha256:" + "b1"
	job := k8s.RunningCodeJob{
		Root:       setterRoot,
		Container:  "api",
		OldDigests: []string{"ghcr.io/acme/api@sha256:a1"},
		NewDigest:  newDigest,
		Images: map[string]string{
			"ghcr.io/acme/api@sha256:a1": "ghcr.io/acme/api:v41",
			newDigest:                    "ghcr.io/acme/api:v42",
		},
		Transition: k8s.RunningCodeTransitionStarted,
		ObservedAt: at.Add(2 * time.Minute),
	}

	resolver := newRunningCodeResolverWithClient(false, false, false, func(k8s.RunningCodeJob) kubernetes.Interface { return client })
	sides, err := resolver(context.Background(), job)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	side := sides[newDigest]
	if side.SetBy == nil || side.SetBy.Manager != "argocd-controller" {
		t.Fatalf("new side = %+v, want setBy argocd-controller", side)
	}
	if side.Unknown != k8s.RunningCodeUnknownNotResolved {
		t.Fatalf("a side with only setBy must still read as unresolved, got %q", side.Unknown)
	}
	if _, ok := sides["ghcr.io/acme/api@sha256:a1"]; ok {
		t.Fatalf("old side must not be invented: %+v", sides)
	}
	raw, _ := json.Marshal(side.SetBy)
	if string(raw) != `{"manager":"argocd-controller","operation":"Update","time":"2026-11-30T10:00:00Z"}` {
		t.Fatalf("setBy JSON = %s", raw)
	}

	denied := newRunningCodeResolverWithClient(false, false, false, func(k8s.RunningCodeJob) kubernetes.Interface { return nil })
	sides, err = denied(context.Background(), job)
	if err != nil || len(sides) != 0 {
		t.Fatalf("without a client the resolver must answer as before, got %+v, %v", sides, err)
	}
}

func TestRunningCodeResolver_SkipsSetterWhenImageTagUnchanged(t *testing.T) {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	client := fake.NewClientset(setterDeployment("ghcr.io/acme/api:latest",
		managedEntry("argocd-controller", metav1.ManagedFieldsOperationUpdate, at, imageFields("api"), "")))
	oldDigest := "ghcr.io/acme/api@sha256:a1"
	newDigest := "ghcr.io/acme/api@sha256:b1"

	called := 0
	resolver := newRunningCodeResolverWithClient(false, false, false, func(k8s.RunningCodeJob) kubernetes.Interface {
		called++
		return client
	})

	// Moved tag re-pulled during an unrelated sync: same template image string on
	// old and new digests, so setBy must not credit the unrelated sync.
	sides, err := resolver(context.Background(), k8s.RunningCodeJob{
		Root:       setterRoot,
		Container:  "api",
		OldDigests: []string{oldDigest},
		NewDigest:  newDigest,
		Images: map[string]string{
			oldDigest: "ghcr.io/acme/api:latest",
			newDigest: "ghcr.io/acme/api:latest",
		},
		Transition: k8s.RunningCodeTransitionStarted,
		ObservedAt: at.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sides[newDigest].SetBy != nil {
		t.Fatalf("unchanged image tag must not record setBy, got %+v", sides[newDigest].SetBy)
	}
	if called != 0 {
		t.Fatalf("clientFor called %d times, want 0 when image string did not change", called)
	}

	// Unknown old image string also skips setBy rather than guessing.
	sides, err = resolver(context.Background(), k8s.RunningCodeJob{
		Root:       setterRoot,
		Container:  "api",
		OldDigests: []string{oldDigest},
		NewDigest:  newDigest,
		Images:     map[string]string{newDigest: "ghcr.io/acme/api:latest"},
		Transition: k8s.RunningCodeTransitionStarted,
		ObservedAt: at.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("resolve missing old image: %v", err)
	}
	if sides[newDigest].SetBy != nil {
		t.Fatalf("missing old image string must not record setBy, got %+v", sides[newDigest].SetBy)
	}
}
