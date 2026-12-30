package mcp

import "testing"

func TestTopResourcesLimitHint(t *testing.T) {
	for _, tc := range []struct {
		omitted, limit int
		canNarrow      bool
		want           string
	}{
		{0, 20, true, ""},
		{3, 20, true, "lowest-ranked rows omitted by limit: 3; raise limit up to 100"},
		{41, 100, false, "lowest-ranked rows omitted by limit: 41"},
		{41, 100, true, "lowest-ranked rows omitted by limit: 41; set namespace to rank one namespace"},
		{81, 20, true, "lowest-ranked rows omitted by limit: 81; raise limit up to 100; set namespace to rank one namespace"},
		{80, 20, true, "lowest-ranked rows omitted by limit: 80; raise limit up to 100"},
	} {
		if got := topResourcesLimitHint(tc.omitted, tc.limit, tc.canNarrow); got != tc.want {
			t.Errorf("omitted %d at limit %d: %q, want %q", tc.omitted, tc.limit, got, tc.want)
		}
	}
}
