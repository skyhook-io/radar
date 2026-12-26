package search

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

func TestCredentialsOfCustomResourcesAreNotFound(t *testing.T) {
	fake := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": "Fake", "metadata": map[string]any{"name": "dev"},
		"spec": map[string]any{"data": map[string]any{"connection": "opensesame-value"}, "controller": "dev-controller"},
	}}
	c := identityFromUnstructured(fake, "Fake", "generators.external-secrets.io")
	addUnstructuredContent(&c, fake, nil)
	found := false
	for i, field := range c.Content {
		shown := c.shown(i)
		if strings.Contains(shown, "opensesame") {
			t.Errorf("%s: %s", field.Path, shown)
		}
		found = found || shown == "dev-controller"
	}
	if !found {
		t.Error("the other fields are not found")
	}
	raw, _ := json.Marshal(sanitizedActivation(fake.DeepCopy().Object, "Fake"))
	if strings.Contains(string(raw), "opensesame") {
		t.Errorf("filter: %s", raw)
	}
}

func TestSecretsInAStatusAreNotFound(t *testing.T) {
	c, _ := fromObject(&corev1.Pod{Status: corev1.PodStatus{Phase: "Failed", Message: "cannot reach postgres://app:hunter2@db/shop"}}, "Pod")
	if _, _, _, ok := match(Parse("hunter2"), c); ok {
		t.Error("a password was found")
	}
	if _, _, snippets, ok := match(Parse("reach"), c); !ok || len(snippets) != 1 || !strings.Contains(snippets[0].Snippet, "postgres://app:[REDACTED]@db") {
		t.Errorf("%v %+v", ok, snippets)
	}
}

func TestSearchOfCustomResourcesWithCredentials(t *testing.T) {
	plan := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "upgrade.cattle.io/v1", "kind": "Plan", "metadata": map[string]any{"name": "p"}, "spec": map[string]any{
		"upgrade": map[string]any{"envs": []any{map[string]any{"name": "FOO", "value": ""}}, "image": "rancher/k3s-upgrade"}, "version": "v1.30.0"}}}
	chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.cattle.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": "c", "annotations": map[string]any{
		"kubectl.kubernetes.io/last-applied-configuration": `{"spec":{"valuesContent":"customKey: opensesame"}}`}}, "spec": map[string]any{"valuesContent": "customKey: opensesame", "chart": "traefik"}}}
	found := func(u *unstructured.Unstructured, group, word string) bool {
		c := identityFromUnstructured(u, u.GetKind(), group)
		addUnstructuredContent(&c, u, nil)
		_, _, _, ok := match(Parse(word), c)
		return ok
	}
	if !found(plan, "upgrade.cattle.io", "v1.30.0") || !found(chart, "helm.cattle.io", "traefik") {
		t.Error("an object is not found by what is shown of it")
	}
	summary := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterSummary",
		"status": map[string]any{"failureMessage": `error executing template "opensesame {{.missing}}": missing key`}}}
	if found(summary, "config.projectsveltos.io", "opensesame") {
		t.Error("found quoted template input")
	}
	summary.Object["status"] = map[string]any{"pendingFeatures": []any{map[string]any{"message": `error executing template "opensesame {{.missing}}": missing key`}}}
	if found(summary, "config.projectsveltos.io", "opensesame") {
		t.Error("found pending template input")
	}
	patch := "chart=shop: failed to unmarshal patch 'key:\n  opensesame': invalid YAML"
	for field, key := range map[string]string{"featureSummaries": "failureMessage", "pendingFeatures": "message"} {
		summary.Object["status"] = map[string]any{field: []any{map[string]any{key: patch}}}
		if found(summary, "config.projectsveltos.io", "opensesame") {
			t.Errorf("found patch input in %s", field)
		}
	}
	if found(chart, "helm.cattle.io", "opensesame") {
		t.Error("found by a hidden value")
	}
	act, _ := unstructuredActivation(chart, "HelmChart", "helm.cattle.io", nil)
	if raw, _ := json.Marshal(act); strings.Contains(string(raw), "opensesame") {
		t.Errorf("%s", raw)
	}
}

func TestSearchByALabelThatHoldsASecret(t *testing.T) {
	c := candidate{Kind: "Pod", Name: "a", Labels: map[string]string{"password": "hunter2", "app": "shop"}}
	for query, want := range map[string]bool{"hunter2": false, "label:password=hunter2": false, "label:password": true, "label:app=shop": true, "shop": true} {
		if _, _, _, ok := match(Parse(query), c); ok != want {
			t.Errorf("%s: found %v", query, ok)
		}
	}
}
