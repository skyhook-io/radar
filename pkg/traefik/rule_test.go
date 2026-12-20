package traefik

import (
	"reflect"
	"testing"
)

func TestRuleHosts(t *testing.T) {
	for _, tc := range []struct {
		match string
		want  []string
	}{
		{"Host(`a.example.com`)", []string{"a.example.com"}},
		{"Host(`a.example.com`) && PathPrefix(`/api`)", []string{"a.example.com"}},
		{"Host(`a.example.com`) || Host(`b.example.com`)", []string{"a.example.com", "b.example.com"}},
		{"Host(`a.example.com`,`b.example.com`)", []string{"a.example.com", "b.example.com"}},
		{"HostRegexp(`{sub:[a-z]+}.example.com`)", []string{"{sub:[a-z]+}.example.com"}},
		{"HostRegexp(`^.+\\.example\\.com$`)", []string{"^.+\\.example\\.com$"}},
		{"Host(\"quoted.example.com\")", []string{"quoted.example.com"}},
		{"PathPrefix(`/`)", nil},
		{"Host(`unterminated", nil},
		{"Host(`A.Example.com`) || Host(`a.example.com`)", []string{"a.example.com"}},
		{"HostSNI(`tcp.example.com`)", nil},
		{"Host(\t`tab.example.com`\t)", []string{"tab.example.com"}},
		{"Host(\n  `a.example.com`,\n  `b.example.com`\n)", []string{"a.example.com", "b.example.com"}},
	} {
		if got := RuleHosts(tc.match); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("RuleHosts(%q) = %#v, want %#v", tc.match, got, tc.want)
		}
	}
}

func TestNormalizeMatch(t *testing.T) {
	if a, b := NormalizeMatch("Host(`b`) || Host(`a`)"), NormalizeMatch("Host(`a`)||Host(`b`)"); a != b {
		t.Errorf("host order and spacing should not matter: %q vs %q", a, b)
	}
	if NormalizeMatch("Host(`a`) && PathPrefix(`/x`)") == NormalizeMatch("Host(`a`) && PathPrefix(`/y`)") {
		t.Error("different paths must not normalize equal")
	}
	if a, b := NormalizeMatch("Host(`b`,`a`)"), NormalizeMatch("Host(`a`,`b`)"); a != b {
		t.Errorf("arguments of one Host call should be sorted: %q vs %q", a, b)
	}
}

func TestRuleExactHostsSkipsRegexps(t *testing.T) {
	got := RuleExactHosts("Host(`A.example.com`) || HostRegexp(`^.+\\.example\\.com$`)")
	if !reflect.DeepEqual(got, []string{"a.example.com"}) {
		t.Errorf("RuleExactHosts = %#v", got)
	}
	for _, negated := range []string{"!Host(`a.example.com`)", "Host(`b.example.com`) && !(Host(`a.example.com`) || Path(`/x`))"} {
		if got := RuleExactHosts(negated); got != nil {
			t.Errorf("negated rule %q: %#v", negated, got)
		}
	}
	if got := RuleExactHosts("Host(`a.example.com`) && Path(`/!x`)"); !reflect.DeepEqual(got, []string{"a.example.com"}) {
		t.Errorf("'!' inside a quoted argument: %#v", got)
	}
	if got := RuleExactHosts("HostRegexp(`^x$`)"); got != nil {
		t.Errorf("only a regexp: %#v", got)
	}
}

func TestRuleHostsAndExactHosts_EscapedQuotesAndIdentBoundary(t *testing.T) {
	// Escaped quotes inside double-quoted arguments must not prematurely close
	// the literal and expose text inside it as Host(...) or '!'.
	matchWithFakeHost := `Host("real.example.com") && HeaderRegexp("X-Test", "foo\"Host(\"fake.example.com\")")`
	if got, want := RuleHosts(matchWithFakeHost), []string{"real.example.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RuleHosts(%q) = %#v, want %#v", matchWithFakeHost, got, want)
	}

	matchWithEscapedBang := `Host("real.example.com") && HeaderRegexp("X-Test", "foo\"!bar")`
	if got, want := RuleExactHosts(matchWithEscapedBang), []string{"real.example.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RuleExactHosts(%q) = %#v, want %#v", matchWithEscapedBang, got, want)
	}

	matchWithEscapedBackslash := `Host("real.example.com") && HeaderRegexp("X-Test", "foo\\") && !Path("/admin")`
	if got := RuleExactHosts(matchWithEscapedBackslash); got != nil {
		t.Errorf("RuleExactHosts(%q) = %#v, want nil (real negation after escaped backslash)", matchWithEscapedBackslash, got)
	}

	// Underscore-prefixed matcher names must not match Host(.
	if got := RuleHosts("Custom_Host(`fake.example.com`)"); got != nil {
		t.Errorf("RuleHosts(Custom_Host) = %#v, want nil", got)
	}

	// NormalizeMatch must keep spaces and || intact after escaped quotes.
	a := NormalizeMatch(`Host("b.example.com") || Header("X-Test", "a\" || b")`)
	b := NormalizeMatch(`Header("X-Test", "a\" || b") || Host("b.example.com")`)
	if a != b {
		t.Errorf("NormalizeMatch mismatch with escaped quotes: %q vs %q", a, b)
	}
	if !reflect.DeepEqual(splitTopLevel(`Header("X-Test", "a\" || b")||Host("b.example.com")`, "||"), []string{`Header("X-Test", "a\" || b")`, `Host("b.example.com")`}) {
		t.Errorf("splitTopLevel split inside double-quoted string with escaped quote")
	}
	if got, want := splitTopLevel("Host(`a`))||Host(`b`)", "||"), []string{"Host(`a`))", "Host(`b`)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("splitTopLevel after unmatched ')': got %#v, want %#v", got, want)
	}
}

func TestDoubleQuotedAndBacktickEquivalence(t *testing.T) {
	// Escaped double-quoted HostRegexp literals must decode to the same value
	// and normalize to the same key as equivalent raw backtick literals.
	dqRegex := `HostRegexp("^.+\\.example\\.com$")`
	btRegex := "HostRegexp(`^.+\\.example\\.com$`)"
	if got, want := RuleHosts(dqRegex), RuleHosts(btRegex); !reflect.DeepEqual(got, want) {
		t.Errorf("RuleHosts mismatch: double-quoted=%#v backtick=%#v", got, want)
	}
	if a, b := NormalizeMatch(dqRegex), NormalizeMatch(btRegex); a != b {
		t.Errorf("NormalizeMatch mismatch for escaped regex: %q vs %q", a, b)
	}

	dqQuote := `HostRegexp("foo\"bar")`
	btQuote := "HostRegexp(`foo\"bar`)"
	if got, want := RuleHosts(dqQuote), RuleHosts(btQuote); !reflect.DeepEqual(got, want) {
		t.Errorf("RuleHosts mismatch for embedded quote: double-quoted=%#v backtick=%#v", got, want)
	}
	if a, b := NormalizeMatch(dqQuote), NormalizeMatch(btQuote); a != b {
		t.Errorf("NormalizeMatch mismatch for embedded quote: %q vs %q", a, b)
	}

	// Malformed escape sequences in double-quoted Host/HostRegexp calls must be rejected.
	if got := RuleHosts(`HostRegexp("foo\z")`); got != nil {
		t.Errorf("RuleHosts with invalid escape = %#v, want nil", got)
	}

	// Arguments containing backticks must not collide with multi-argument calls.
	if a, b := NormalizeMatch(`HostRegexp("a`+"`,`"+`b")`), NormalizeMatch("HostRegexp(`a`,`b`)"); a == b {
		t.Errorf("NormalizeMatch collided for backtick-containing arg: %q", a)
	}
}
