package urlutil

import "testing"

func TestNormalizeOrigin(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"https://Example.COM", "https://example.com:443", true},
		{"https://example.com:443/path?q=1", "https://example.com:443", true},
		{"http://example.com", "http://example.com:80", true},
		{"HTTP://example.com:080", "http://example.com:80", true},
		{"https://example.com:8443", "https://example.com:8443", true},
		{"https://[::1]:9090", "https://::1:9090", true},
		{"https://example.com:99999", "", false},
		{"https://example.com:http", "", false},
		{"/relative/path", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := NormalizeOrigin(c.raw)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeOrigin(%q) = %q, %v; want %q, %v", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func TestSameOriginRequiresExplicitDestinations(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"", "", false},
		{"https://cost.example", "", false},
		{"https://cost.example:99999", "https://cost.example:99999", false},
		{"https://cost.example", "https://COST.example:443/model", true},
		{"https://cost.example", "https://cost.example:8443", false},
		{"https://cost.example", "http://cost.example", false},
		{"https://cost.example", "https://other.example", false},
	} {
		if got := SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestValidateHTTPBaseURL(t *testing.T) {
	for _, raw := range []string{"", "https://example.org/model", "http://[::1]:9090"} {
		if err := ValidateHTTPBaseURL(raw); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{"relative", "file:///tmp", "https://user@example.org", "https://example.org?key=value", "https://example.org#fragment", "https://example.org:65536"} {
		if ValidateHTTPBaseURL(raw) == nil {
			t.Errorf("accepted invalid endpoint %q", raw)
		}
	}
}
