package context

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func assertAbsent(t *testing.T, out any, values ...string) string {
	t.Helper()
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, value := range values {
		for _, form := range []string{value, base64.StdEncoding.EncodeToString([]byte(value))} {
			if strings.Contains(text, form) {
				t.Fatalf("%q leaked: %s", form, text)
			}
		}
	}
	return text
}

func unstructuredSecret() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name": "db", "namespace": "prod",
			"annotations": map[string]any{
				"owner":                            "team-a",
				corev1.LastAppliedConfigAnnotation: `{"kind":"Secret","stringData":{"password":"hunter2"}}`,
			},
		},
		"type":       "Opaque",
		"data":       map[string]any{"password": base64.StdEncoding.EncodeToString([]byte("hunter2")), "user": "YWRtaW4="},
		"stringData": map[string]any{"token": "s3cr3t"},
	}}
}

func TestUnstructuredSecretShowsKeysOnly(t *testing.T) {
	for _, level := range []VerbosityLevel{LevelDetail, LevelCompact} {
		out := MinifyUnstructured(unstructuredSecret(), level)
		text := assertAbsent(t, out, "hunter2", "s3cr3t", "admin")
		for _, key := range []string{"password", "token", "user"} {
			if !strings.Contains(text, key) {
				t.Fatalf("level %d: key %q missing from %s", level, key, text)
			}
		}
	}
	// Minify on the same object as a runtime.Object takes the same path.
	out, err := Minify(unstructuredSecret(), LevelDetail)
	if err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, out, "hunter2", "s3cr3t", "admin")
}

func TestLastAppliedIsOmittedFromDetail(t *testing.T) {
	deployment := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name": "web", "namespace": "prod",
			"annotations": map[string]any{
				corev1.LastAppliedConfigAnnotation: `{"spec":{"template":{"spec":{"containers":[{"env":[{"name":"API_PASSWORD","value":"envSecret9"}]}]}}}}`,
			},
		},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": "app", "env": []any{map[string]any{"name": "API_PASSWORD", "value": "envSecret9"}}},
		}}}},
	}}
	out := MinifyUnstructured(deployment, LevelDetail)
	text := assertAbsent(t, out, "envSecret9")
	if !strings.Contains(text, corev1.LastAppliedConfigAnnotation) {
		t.Fatalf("the annotation's presence should still show: %s", text)
	}
}

// Minify on an unstructured custom resource must redact like
// MinifyUnstructured; diagnose's GitOps branches call Minify.
func TestMinifyOfUnstructuredCustomResourceRedacts(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "shop", "namespace": "argocd"},
		"spec": map[string]any{"source": map[string]any{"helm": map[string]any{
			"values":       "db:\n  password: argoSecret8\n",
			"valuesObject": map[string]any{"token": "tok3n"},
		}}},
	}}
	out, err := Minify(app, LevelDetail)
	if err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, out, "argoSecret8", "tok3n")
}

func TestCoreSecretIdentityAndInput(t *testing.T) {
	obj := unstructuredSecret()
	obj.SetKind("secrets")
	initial := obj.DeepCopy()
	for _, level := range []VerbosityLevel{LevelDetail, LevelCompact} {
		assertAbsent(t, MinifyUnstructured(obj, level), "hunter2", "s3cr3t", "admin")
	}
	if !reflect.DeepEqual(obj, initial) {
		t.Fatal("minification changed cached object")
	}
	obj.SetKind("Secret")
	obj.SetAPIVersion("example.test/v1")
	obj.Object["spec"] = map[string]any{"description": "public-example"}
	encoded, _ := json.Marshal(MinifyUnstructured(obj, LevelDetail))
	if IsCoreSecret(obj) || !strings.Contains(string(encoded), "public-example") {
		t.Fatalf("CRD treated as a core Secret: %s", encoded)
	}
}
