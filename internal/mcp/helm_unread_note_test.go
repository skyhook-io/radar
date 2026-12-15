package mcp

import (
	"strings"
	"testing"
)

func TestHelmUnreadNoteNamesWhatWasLeftOut(t *testing.T) {
	if got := helmUnreadNote([]string{"payments", "billing"}); !strings.HasPrefix(got, "helm: ") || !strings.Contains(got, "payments, billing") {
		t.Fatalf("named namespaces: %q", got)
	}
	if got := helmUnreadNote([]string{""}); !strings.Contains(got, "any namespace") {
		t.Fatalf("cluster-wide read: %q", got)
	}
}
