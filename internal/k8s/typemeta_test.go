package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestWithTypeMetaCopiesTypedObjects(t *testing.T) {
	cached := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Labels: map[string]string{"app": "web"}}}

	var obj runtime.Object = cached
	got := WithTypeMeta(obj)
	if got.GetObjectKind().GroupVersionKind().Kind != "Pod" || got.(*corev1.Pod).APIVersion != "v1" {
		t.Fatalf("type meta not set: %+v", got.GetObjectKind().GroupVersionKind())
	}
	if got == obj || cached.Kind != "" || cached.APIVersion != "" {
		t.Fatal("cached object was modified instead of copied")
	}
	if got.(*corev1.Pod).Name != "web" || got.(*corev1.Pod).Labels["app"] != "web" {
		t.Fatal("copy lost the object's content")
	}

	var anyObj any = cached
	if p, ok := WithTypeMeta(anyObj).(*corev1.Pod); !ok || p.Kind != "Pod" || cached.Kind != "" {
		t.Fatal("WithTypeMeta through any did not return a typed copy")
	}
	if p := WithTypeMeta(cached); p.Kind != "Pod" || p == cached {
		t.Fatal("WithTypeMeta on a concrete pointer did not return a typed copy")
	}
}

func TestWithTypeMetaLeavesOtherValues(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"kind": "Widget"}}
	if WithTypeMeta(runtime.Object(u)) != runtime.Object(u) {
		t.Fatal("unstructured object was copied")
	}
	var nilPod *corev1.Pod
	if WithTypeMeta(nilPod) != nil {
		t.Fatal("nil Pod became non-nil")
	}
	var nilObj runtime.Object
	if WithTypeMeta(nilObj) != nil {
		t.Fatal("nil object became non-nil")
	}
}
