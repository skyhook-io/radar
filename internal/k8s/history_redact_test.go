package k8s

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestDiffsAreStoredWithoutSecrets(t *testing.T) {
	message := "sync failed: postgres://app:hunter2@db/shop refused"
	diff := buildDiff([]FieldChange{{Path: "status.message", NewValue: message}, {Path: "spec.replicas", OldValue: 1, NewValue: 2}}, []string{"error: " + truncateMessage(message)})
	if got := fmt.Sprint(diff.Fields, diff.Summary); strings.Contains(got, "hunter2") || !strings.Contains(got, "{spec.replicas 1 2}") {
		t.Error(got)
	}
}

func TestConfigDiffsAreStoredWithoutSecrets(t *testing.T) {
	config := func(password, host string) string {
		return `{"env":[{"name":"DB_PASSWORD","value":"` + password + `"},{"name":"DB_HOST","value":"` + host + `"}],"args":["--password","` + password + `"]}`
	}
	changes, ok := structuredConfigValueDiff("app.json", config("hunter2", "db-a"), config("hunter3", "db-b"))
	got := fmt.Sprint(changes)
	if !ok || len(changes) != 3 || strings.Contains(got, "hunter") || !strings.Contains(got, "db-a db-b") {
		t.Error(ok, got)
	}
}

func TestPodSpecDiffsAreStoredWithoutSecrets(t *testing.T) {
	spec := func(password string) corev1.PodSpec {
		return corev1.PodSpec{Containers: []corev1.Container{{
			Name: "app", Command: []string{"app", "--password"}, Args: []string{password, "--port", "80" + password[len(password)-1:]},
			Env: []corev1.EnvVar{{Name: "DB_PW", Value: password}, {Name: "ENCRYPTION_KEY", Value: password}, {Name: "DB_HOST", Value: "db-" + password[len(password)-1:]}, {Name: "DB_PW", Value: password}},
		}}}
	}
	changes := diffContainerEnv("spec", spec("hunter2").Containers[0].Env, spec("hunter3").Containers[0].Env)
	oldCommand, oldArgs := commandDisplayValues(spec("hunter2").Containers[0])
	duplicates := findDuplicateEnvVarChecks([]envServiceWorkload{{spec: spec("hunter2")}}, time.Now())
	raw, _ := json.Marshal([]any{changes, oldCommand, oldArgs, duplicates})
	got := string(raw)
	if strings.Contains(got, "hunter") || !strings.Contains(got, "db-3") || !strings.Contains(got, `["app","--password"]`) || !strings.Contains(got, `"802"`) || len(duplicates) != 1 {
		t.Error(got)
	}
}

func TestResourceChangesKeepTheirValues(t *testing.T) {
	deployment := func(cpu string) *appsv1.Deployment {
		d := &appsv1.Deployment{}
		d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Image: "app:1", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": resource.MustParse(cpu)}}}}
		return d
	}
	raw, _ := json.Marshal(ComputeDiff("Deployment", deployment("100m"), deployment("500m")))
	if got := string(raw); !strings.Contains(got, "100m") || !strings.Contains(got, "500m") || strings.Contains(got, "[REDACTED]") {
		t.Error(got)
	}
}

func TestCommandAndArgsAreOneLine(t *testing.T) {
	command, args := commandDisplayValues(corev1.Container{Command: []string{"redis-cli", "-a"}, Args: []string{"hunter2", "ping"}})
	if got := strings.Join(append(command, args...), " "); got != "redis-cli -a [REDACTED] ping" {
		t.Error(got)
	}
}
