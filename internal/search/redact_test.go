package search

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestHiddenValuesAreNotFound(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"password": "hunter2", "team": "hunter-team"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Env:     []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "hunter2"}, {Name: "DB_HOST", Value: "hunter-db"}},
			Command: []string{"docker", "login", "--password"},
			Args:    []string{"hunter2", "registry"},
		}}},
	}
	config := &corev1.ConfigMap{Data: map[string]string{"conf": "host=db\npassword=hunter2\n", "password": "hunter2"}}
	find := func(query string, obj runtime.Object, kind string) (string, bool) {
		c, _ := fromObject(obj, kind)
		_, _, snippets, ok := match(Parse(query), c)
		if len(snippets) == 0 {
			return "", ok
		}
		return snippets[0].Snippet, ok
	}
	for _, query := range []string{"hunter2", "redact"} {
		if got, ok := find(query, pod, "Pod"); ok {
			t.Errorf("%s: found %q in the Pod", query, got)
		}
		if got, ok := find(query, config, "ConfigMap"); ok {
			t.Errorf("%s: found %q in the ConfigMap", query, got)
		}
	}
	if got, ok := find("hunter-db", pod, "Pod"); !ok || got != "hunter-db" {
		t.Errorf("did not find an ordinary value: %q", got)
	}
	if _, ok := find("hunter-team", pod, "Pod"); !ok {
		t.Error("did not find an ordinary annotation")
	}
	if got, ok := find("host=db", config, "ConfigMap"); !ok || strings.Contains(got, "hunter2") {
		t.Errorf("a snippet shows a secret: %q", got)
	}
	act, err := objectActivation(config, "ConfigMap")
	if err != nil || strings.Contains(fmt.Sprint(act), "hunter2") {
		t.Errorf("a filter sees a secret: %v %v", act, err)
	}
}

func BenchmarkFilterActivation(b *testing.B) {
	pod := newPod("shop", "cart", "registry.example.com/shop/cart:v1.24.3", nil)
	for i := range 20 {
		pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, corev1.EnvVar{Name: fmt.Sprintf("SETTING_%d", i), Value: "registry.example.com/shop"})
	}
	for b.Loop() {
		if _, err := objectActivation(pod, "Pod"); err != nil {
			b.Fatal(err)
		}
	}
}
