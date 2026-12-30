package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"regexp/syntax"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestValidateLogGrep(t *testing.T) {
	t.Run("accepts empty whitespace and valid RE2", func(t *testing.T) {
		for _, pattern := range []string{"", "   ", "error|warn", `api=[^ok]`, `(?i)timeout`} {
			if err := validateLogGrep(pattern); err != nil {
				t.Errorf("validateLogGrep(%q) = %v, want nil", pattern, err)
			}
		}
	})

	t.Run("adds RE2 hint for unsupported Perl syntax", func(t *testing.T) {
		for _, pattern := range []string{
			`api=(?!ok)|error`,
			`(?=foo)bar`,
			`(?<=foo)bar`,
			`(?<!foo)bar`,
			`(?P<a>x)\k<a>`,
			`(a)\8`,
		} {
			err := validateLogGrep(pattern)
			if err == nil {
				t.Fatalf("validateLogGrep(%q) = nil, want error", pattern)
			}
			var syntaxErr *syntax.Error
			if !errors.As(err, &syntaxErr) {
				t.Errorf("validateLogGrep(%q) error does not wrap *syntax.Error: %v", pattern, err)
			}
			msg := err.Error()
			for _, want := range []string{"invalid grep regex:", "Go RE2 syntax", "Perl-only extensions", "(?!...)", "filter client-side", "omit grep"} {
				if !strings.Contains(msg, want) {
					t.Errorf("validateLogGrep(%q) = %q, missing %q", pattern, msg, want)
				}
			}
		}
	})

	t.Run("omits Perl hint for ordinary regex syntax errors", func(t *testing.T) {
		for _, pattern := range []string{"[unclosed", "(abc"} {
			err := validateLogGrep(pattern)
			if err == nil {
				t.Fatalf("validateLogGrep(%q) = nil, want error", pattern)
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "invalid grep regex:") {
				t.Errorf("validateLogGrep(%q) = %q, want invalid grep regex prefix", pattern, msg)
			}
			if strings.Contains(msg, "lookarounds") {
				t.Errorf("validateLogGrep(%q) = %q, unexpected lookarounds hint for non-Perl error", pattern, msg)
			}
		}
	})
}

func TestLogHandlersReturnRE2HintForLookarounds(t *testing.T) {
	labels := map[string]string{"app": "api"}
	controller := true
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "default", UID: types.UID("deploy-uid")},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "busybox"}}},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-rs",
			Namespace: "default",
			UID:       types.UID("rs-uid"),
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "api",
				UID:        deploy.UID,
				Controller: &controller,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "api-0",
			Namespace: "default",
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "api-rs",
				UID:        rs.UID,
				Controller: &controller,
			}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "busybox"}}},
	}
	emptyDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "scaled-zero", Namespace: "default", UID: types.UID("zero-uid")},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "scaled-zero"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "scaled-zero"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "busybox"}}},
			},
		},
	}
	client := k8sfake.NewSimpleClientset(deploy, rs, pod, emptyDeploy)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	kubeClient, err := kubernetes.NewForConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("NewForConfig: %v", err)
	}
	previous := k8s.SetTestClient(kubeClient)
	t.Cleanup(func() { k8s.SetTestClient(previous) })

	ctx := context.Background()

	_, _, err = handleGetPodLogs(ctx, nil, podLogsInput{
		Namespace: "default",
		Name:      "api-0",
		Grep:      "api=(?!ok)|error",
	})
	if err == nil || !strings.Contains(err.Error(), "grep uses Go RE2 syntax") {
		t.Fatalf("handleGetPodLogs lookaround error = %v, want RE2 hint", err)
	}

	_, _, err = handleGetWorkloadLogs(ctx, nil, getWorkloadLogsInput{
		Kind:      "deployment",
		Namespace: "default",
		Name:      "api",
		Grep:      "api=(?!ok)|error",
	})
	if err == nil || !strings.Contains(err.Error(), "grep uses Go RE2 syntax") {
		t.Fatalf("handleGetWorkloadLogs lookaround error = %v, want RE2 hint", err)
	}

	// A scaled-to-zero workload must still reject invalid RE2 syntax instead of
	// returning a silent empty-pods success response.
	_, _, err = handleGetWorkloadLogs(ctx, nil, getWorkloadLogsInput{
		Kind:      "deployment",
		Namespace: "default",
		Name:      "scaled-zero",
		Grep:      "api=(?!ok)|error",
	})
	if err == nil || !strings.Contains(err.Error(), "grep uses Go RE2 syntax") {
		t.Fatalf("handleGetWorkloadLogs (0 pods) lookaround error = %v, want RE2 hint", err)
	}
}

func TestLogToolSchemasDocumentRE2GrepConstraint(t *testing.T) {
	tools := map[string]map[string]any{}
	for _, tool := range listRegisteredTools(t) {
		if tool.Name != "get_pod_logs" && tool.Name != "get_workload_logs" {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal %s InputSchema: %v", tool.Name, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("unmarshal %s InputSchema: %v", tool.Name, err)
		}
		tools[tool.Name] = schema
	}

	for _, name := range []string{"get_pod_logs", "get_workload_logs"} {
		schema, ok := tools[name]
		if !ok {
			t.Fatalf("tool %s not registered", name)
		}
		props, _ := schema["properties"].(map[string]any)
		grepProp, _ := props["grep"].(map[string]any)
		desc, _ := grepProp["description"].(string)
		for _, want := range []string{"Go RE2", "(?!...)"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s grep description = %q, missing %q", name, desc, want)
			}
		}
	}
}
