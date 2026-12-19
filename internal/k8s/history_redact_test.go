package k8s

import (
	"fmt"
	"strings"
	"testing"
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
