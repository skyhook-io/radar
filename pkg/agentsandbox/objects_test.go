package agentsandbox

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A claim's expiry is the earlier of its shutdownTime and, once finished, the
// Finished transition plus ttlSecondsAfterFinished, as the controller's ExpireAt.
func TestExpiryTimeFollowsTTLAfterFinished(t *testing.T) {
	finished := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	claim := func(lifecycle map[string]any, finishedStatus string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"lifecycle": lifecycle}}}
		if finishedStatus != "" {
			u.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Finished", "status": finishedStatus, "lastTransitionTime": finished.Format(time.RFC3339)}}}
		}
		return u
	}
	for name, tc := range map[string]struct {
		u    *unstructured.Unstructured
		want time.Time
		ok   bool
	}{
		"ttl after finish":           {claim(map[string]any{"ttlSecondsAfterFinished": int64(3600)}, "True"), finished.Add(time.Hour), true},
		"ttl, not finished":          {claim(map[string]any{"ttlSecondsAfterFinished": int64(3600)}, "False"), time.Time{}, false},
		"shutdown earlier than ttl":  {claim(map[string]any{"ttlSecondsAfterFinished": int64(7200), "shutdownTime": finished.Add(time.Hour).Format(time.RFC3339)}, "True"), finished.Add(time.Hour), true},
		"ttl earlier than shutdown":  {claim(map[string]any{"ttlSecondsAfterFinished": int64(60), "shutdownTime": finished.Add(time.Hour).Format(time.RFC3339)}, "True"), finished.Add(time.Minute), true},
		"shutdown only, no finished": {claim(map[string]any{"shutdownTime": finished.Format(time.RFC3339)}, ""), finished, true},
	} {
		got, ok := ExpiryTime(tc.u)
		if ok != tc.ok || (ok && !got.Equal(tc.want)) {
			t.Errorf("%s: got %v %v, want %v %v", name, got, ok, tc.want, tc.ok)
		}
	}
}
