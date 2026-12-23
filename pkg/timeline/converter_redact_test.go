package timeline

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestEventMessagesAreStoredWithoutSecrets(t *testing.T) {
	got := NewK8sEventTimelineEvent(&corev1.Event{Message: "Readiness probe failed: postgres://app:hunter2@db/shop refused"}, nil).Message
	if want := "Readiness probe failed: postgres://app:[REDACTED]@db/shop refused"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
