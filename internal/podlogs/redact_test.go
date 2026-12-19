package podlogs

import (
	"strings"
	"testing"
)

func TestRedactor(t *testing.T) {
	body := strings.Repeat("MIIEpAIBAAKCAQEA7bq2VfRz", 2)
	begin, end := "-----BEGIN RSA PRIVATE "+"KEY-----", "-----END RSA PRIVATE "+"KEY-----"
	for _, tc := range []struct {
		name     string
		in, want []string
	}{
		{"password", []string{"DB_PASSWORD=hunter2 ready"}, []string{"DB_PASSWORD=[REDACTED] ready"}},
		{"ordinary lines", []string{`{"level":"info","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`, ""}, []string{`{"level":"info","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`, ""}},
		{"private key", []string{"key:", begin, body, body, end, "started"}, []string{"key:", "[REDACTED]", "[REDACTED]", "[REDACTED]", "[REDACTED]", "started"}},
		{"a logger before each line", []string{"INFO " + begin, "INFO " + body, "INFO " + end, "INFO started"}, []string{"INFO [REDACTED]", "[REDACTED]", "[REDACTED]", "INFO started"}},
		{"two keys", []string{begin, body, end + begin, body, end, "started"}, []string{"[REDACTED]", "[REDACTED]", "[REDACTED]", "[REDACTED]", "[REDACTED]", "started"}},
		{"a message about a header", []string{"expected -----BEGIN PRIVATE KEY", "", "OK"}, []string{"expected -----BEGIN PRIVATE KEY", "", "OK"}},
		{"a record for each line", []string{`{"msg":"` + begin + `"}`, `{"msg":"` + body + `"}`, `{"msg":"` + end + `"}`, `{"msg":"started"}`}, []string{`{"msg":"` + begin + `"}`, "[REDACTED]", "[REDACTED]", `{"msg":"started"}`}},
		{"a hash after a key that was cut", []string{begin, "failed commit=0123456789abcdef0123456789abcdef01234567"}, []string{"[REDACTED]", "failed commit=0123456789abcdef0123456789abcdef01234567"}},
		{"a key that was cut", []string{begin, body, "GET /health 200", "started"}, []string{"[REDACTED]", "[REDACTED]", "GET /health 200", "started"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Redactor
			for i, line := range tc.in {
				if got := r.Line(line); got != tc.want[i] {
					t.Errorf("line %d: got %q, want %q", i+1, got, tc.want[i])
				}
			}
		})
	}
}

func TestRedactorKeepsTimestampsAndLineEnds(t *testing.T) {
	in := "2026-01-02T03:04:05.123456789Z password=hunter2\nplain\n2026-01-02T03:04:06Z last"
	want := "2026-01-02T03:04:05.123456789Z password=[REDACTED]\nplain\n2026-01-02T03:04:06Z last"
	if got := new(Redactor).Text(in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestShowSecrets(t *testing.T) {
	ShowSecrets = true
	defer func() { ShowSecrets = false }()
	if got := new(Redactor).Line("password=hunter2"); got != "password=hunter2" {
		t.Error(got)
	}
}

func TestKeyWithoutAnEndDoesNotHideTheLog(t *testing.T) {
	var r Redactor
	r.Line("-----BEGIN PRIVATE KEY-----")
	for range maxKeyLines {
		r.Line("OK")
	}
	if got := r.Line("OK"); got != "OK" {
		t.Errorf("%q", got)
	}
}
