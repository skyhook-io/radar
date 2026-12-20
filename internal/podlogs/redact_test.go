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
		{"a logger before each line", []string{"INFO " + begin, "INFO " + body, "INFO " + end, "INFO started"}, []string{"INFO [REDACTED]", "INFO [REDACTED]", "INFO [REDACTED]", "INFO started"}},
		{"two keys", []string{begin, body, end + begin, body, end, "started"}, []string{"[REDACTED]", "[REDACTED]", "[REDACTED]", "[REDACTED]", "[REDACTED]", "started"}},
		{"a message about a header", []string{"expected -----BEGIN PRIVATE KEY", "", "OK"}, []string{"expected -----BEGIN PRIVATE KEY", "", "OK"}},
		{"a record for each line", []string{`{"msg":"` + begin + `"}`, `{"msg":"` + body + `"}`, `{"msg":"` + end + `"}`, `{"msg":"started"}`}, []string{`{"msg":"` + begin + `"}`, `{"msg":"[REDACTED]"}`, `{"msg":"[REDACTED]"}`, `{"msg":"started"}`}},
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
	for range 250 {
		r.Line("OK")
	}
	if got := r.Line("OK"); got != "OK" {
		t.Errorf("%q", got)
	}
}

func TestValuesOnTheNextLineAreHidden(t *testing.T) {
	for name, log := range map[string][2]string{
		"value below its name": {"config:\n  password:\n    hunter2\n  host: db\nready", "config:\n  password:\n    [REDACTED]\n  host: db\nready"},
		"lists":                {"steps:\n  - build\n  - test\nready", "steps:\n  - build\n  - test\nready"},
		"not indented":         {"Reset password:\nhunter went home", "Reset password:\nhunter went home"},
		"stack trace":          {"Caused by: token:\n\tat com.example.Token.read(Token.java:42)\nready", "Caused by: token:\n\tat com.example.Token.read(Token.java:42)\nready"},
	} {
		var r Redactor
		if got := r.Text(log[0]); got != log[1] {
			t.Errorf("%s: %q", name, got)
		}
	}
	var r Redactor
	if got := r.Text("password: |\n  hunter2\n  hunter3\nhost: db"); strings.Contains(got, "hunter") || !strings.HasSuffix(got, "\nhost: db") {
		t.Errorf("block: %q", got)
	}
}

func TestKeysInWhatALoggerWrites(t *testing.T) {
	const body = "MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfnygWyF8PbnGy0AHB7Mhg3l1Q8abcdABCDe"
	key := []string{"-----BEGIN RSA PRIVATE KEY-----", "Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,9F8E7D6C5B4A3210FEDCBA9876543210", "", body, body, "k3J9x8M2vQ==", "-----END RSA PRIVATE KEY-----"}
	for name, wrap := range map[string][2]string{"plain": {"", ""}, "prefix": {"INFO ", ""}, "JSON": {`{"msg":"`, `"}`}, "JSON with line ends": {`{"msg":"`, `\n"}`}} {
		var r Redactor
		for i, line := range key {
			got := r.Line(wrap[0] + line + wrap[1])
			if i > 0 && line != "" && !strings.Contains(got, "[REDACTED]") {
				t.Errorf("%s: %q", name, got)
			}
		}
		if got := r.Line("INFO ready to serve"); got != "INFO ready to serve" {
			t.Errorf("%s: %q after the key", name, got)
		}
	}
}

func TestRedactLogHidesASecretWhoseKindComesLast(t *testing.T) {
	log := "2026-11-08T03:46:34Z data:\n2026-11-08T03:46:35Z   foo: aHVudGVyMnh5eg==\n2026-11-08T03:46:36Z kind: Secret\n"
	want := strings.Replace(log, "aHVudGVyMnh5eg==", "[REDACTED]", 1)
	if got := RedactLog(log); got != want {
		t.Errorf("%q", got)
	}
}
