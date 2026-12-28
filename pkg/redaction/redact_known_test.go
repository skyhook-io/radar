package redaction

import (
	"strings"
	"testing"
)

// RedactKnownSecrets redacts what RedactSecrets does, except long runs
// caught only by the base64 catch-all.
func TestRedactKnownSecrets(t *testing.T) {
	ghToken := "ghp_" + strings.Repeat("a1B2", 9)
	for in, want := range map[string]string{
		"cloning with " + ghToken:                                                       "cloning with [REDACTED]",
		"connecting to postgres://app:hunter2@db:5432/app":                              "connecting to postgres://app:[REDACTED]@db:5432/app",
		"db connect password=hunter2-correct-horse host=db":                             "db connect password=[REDACTED] host=db",
		"DB_PASSWORD=hunter2-correct-horse":                                             "DB_PASSWORD=[REDACTED]",
		"API_TOKEN=hunter2":                                                             "API_TOKEN=[REDACTED]",
		"loading\npassword:\n  hunter2-correct-horse\ndone":                             "loading\npassword:\n  [REDACTED]\ndone",
		"GET /api/v1/namespaces/production/deployments/checkout/pods":                   "GET /api/v1/namespaces/production/deployments/checkout/pods",
		"request_id=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef":   "request_id=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"https://storage.googleapis.com/mybucket/path/to/some/deeply/nested/objectname": "https://storage.googleapis.com/mybucket/path/to/some/deeply/nested/objectname",
		"": "",
	} {
		if got := RedactKnownSecrets(in); got != want {
			t.Errorf("RedactKnownSecrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	key := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAx1\nAbCd==\n-----END RSA PRIVATE KEY-----"
	if got := RedactKnownSecrets("key:\n" + key + "\nok"); strings.Contains(got, "MIIEowIBAAKCAQEAx1") || !strings.HasSuffix(got, "\nok") {
		t.Errorf("private key: got %q", got)
	}
	// On a line holding both a named secret and an opaque run, the
	// catch-all still runs after the named rule matched.
	blob := strings.Repeat("Ab1+", 15)
	mixed := "API_TOKEN=hunter2 blob " + blob
	if got := RedactKnownSecrets(mixed); got != "API_TOKEN=[REDACTED] blob "+blob {
		t.Errorf("RedactKnownSecrets(mixed) = %q", got)
	}
	if got := RedactSecrets(mixed); got != "API_TOKEN=[REDACTED] blob [REDACTED]" {
		t.Errorf("RedactSecrets(mixed) = %q", got)
	}

	// Line by line, a private key's body lines are not key-shaped: neither
	// function redacts a short one, and only RedactSecrets a long one.
	short, long64 := "MC4CAQAwBQYDK2VwBCIEIAABAgMEBQYH", strings.Repeat("MIIEowIB", 8)
	if RedactKnownSecrets(short) != short || RedactSecrets(short) != short {
		t.Errorf("a short key body line was redacted on its own")
	}
	if RedactKnownSecrets(long64) != long64 || RedactSecrets(long64) != "[REDACTED]" {
		t.Errorf("long key body line: known %q, secrets %q", RedactKnownSecrets(long64), RedactSecrets(long64))
	}
	// RedactSecrets hides the long runs that RedactKnownSecrets keeps, but not a
	// path: an agent greps for those.
	if got := RedactSecrets("request_id=" + strings.Repeat("0123456789abcdef", 4)); !strings.Contains(got, "[REDACTED]") {
		t.Errorf("RedactSecrets kept a long run: %q", got)
	}
	path := "GET /api/v1/namespaces/production/deployments/checkout/pods"
	if got := RedactSecrets(path); got != path {
		t.Errorf("RedactSecrets(%q) = %q", path, got)
	}
	// The catch-all still runs in RedactSecrets.
	long := strings.Repeat("Ab1+", 15)
	if got := RedactKnownSecrets("blob " + long); got != "blob "+long {
		t.Errorf("RedactKnownSecrets redacted an unknown run: %q", got)
	}
	if got := RedactSecrets("blob " + long); got != "blob [REDACTED]" {
		t.Errorf("RedactSecrets: got %q", got)
	}
}
