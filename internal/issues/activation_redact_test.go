package issues

import (
	"strings"
	"testing"
)

func TestFilterDoesNotSeeSecrets(t *testing.T) {
	const text = "dial postgres://app:hunter2@db/shop: refused"
	act := issueToActivation(Issue{Message: text, Cause: text, Action: text})
	for _, field := range []string{"message", "cause", "action"} {
		if got := act[field].(string); strings.Contains(got, "hunter2") || !strings.Contains(got, "refused") {
			t.Errorf("%s: %q", field, got)
		}
	}
}
