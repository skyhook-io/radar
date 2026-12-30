package redaction

import (
	"strings"
	"testing"
)

func TestRedactSecrets_OpenAIKey(t *testing.T) {
	input := "Using API key sk-abc123def456ghi789jkl012mno345pqr678stu901 for requests"
	result := RedactSecrets(input)
	if strings.Contains(result, "sk-abc123") {
		t.Errorf("OpenAI key not redacted: %s", result)
	}
	if !strings.Contains(result, "[REDACTED]") {
		t.Errorf("Expected [REDACTED] placeholder, got: %s", result)
	}
}

func TestRedactSecrets_GitHubPAT(t *testing.T) {
	input := "token=ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij"
	result := RedactSecrets(input)
	if strings.Contains(result, "ghp_") {
		t.Errorf("GitHub PAT not redacted: %s", result)
	}
}

func TestRedactSecrets_AWSAccessKey(t *testing.T) {
	// Use a synthetic non-placeholder key (skyhook-io/redact v0.4.2+ ignores
	// AWS's documented example key AKIAIOSFODNN7EXAMPLE as a provider example).
	input := "AWS_ACCESS_KEY_ID=AKIAQ7X9M2K4P8R5T3W1"
	result := RedactSecrets(input)
	if strings.Contains(result, "AKIAQ7X9M2K4P8R5T3W1") {
		t.Errorf("AWS key not redacted: %s", result)
	}
}

func TestRedactSecrets_BearerToken(t *testing.T) {
	input := "Authorization: Bearer eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJpc3MiOiJrdWJl"
	result := RedactSecrets(input)
	if strings.Contains(result, "eyJhbGci") {
		t.Errorf("Bearer token not redacted: %s", result)
	}
	if !strings.Contains(result, "Bearer [REDACTED]") {
		t.Errorf("Expected 'Bearer [REDACTED]', got: %s", result)
	}
}

func TestRedactSecrets_Password(t *testing.T) {
	input := "password=supersecretpassword123"
	result := RedactSecrets(input)
	if strings.Contains(result, "supersecret") {
		t.Errorf("Password not redacted: %s", result)
	}
	if !strings.Contains(result, "password=") {
		t.Errorf("Expected password key to be preserved, got: %s", result)
	}
}

func TestRedactSecrets_Base64Block(t *testing.T) {
	// Long base64 string (>50 chars)
	input := "data: " + strings.Repeat("YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXo=", 3)
	result := RedactSecrets(input)
	if strings.Contains(result, "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXo") {
		t.Errorf("Base64 block not redacted: %s", result)
	}
}

func TestRedactSecrets_SafeContent(t *testing.T) {
	input := "Normal log line: pod my-app-abc123 started successfully"
	result := RedactSecrets(input)
	if result != input {
		t.Errorf("Safe content was modified: %q → %q", input, result)
	}
}

func TestRedactSecrets_CredentialURLs(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{name: "postgres", in: "postgres://user:pass@db.example/app?ssl=require", want: "postgres://user:[REDACTED]@db.example/app?ssl=require"},
		{name: "empty username", in: "redis://:p@host", want: "redis://:[REDACTED]@host"},
		{name: "compound scheme", in: "mongodb+srv://u:p@host", want: "mongodb+srv://u:[REDACTED]@host"},
		{name: "percent encoded", in: "amqp://user:p%40ss@host", want: "amqp://user:[REDACTED]@host"},
		{name: "colon in password", in: "mysql://user:p:a:ss@host/db", want: "mysql://user:[REDACTED]@host/db"},
		{name: "unencoded at in password", in: "mongodb://user:p@ss@host/db", want: "mongodb://user:[REDACTED]@host/db"},
		{name: "at in query", in: "postgres://user:pass@host?email=a@b", want: "postgres://user:[REDACTED]@host?email=a@b"},
		{name: "empty host path", in: "amqp://guest:secret@/vhost", want: "amqp://guest:[REDACTED]@/vhost"},
		{name: "empty host query", in: "amqp://user:pass@?heartbeat=30", want: "amqp://user:[REDACTED]@?heartbeat=30"},
		{name: "trailing at", in: "mysql://user:pass@", want: "mysql://user:[REDACTED]@"},
		{name: "multiple JSON fields", in: `{"primary":"postgres://svc:p1@db1","replica":"postgres://svc:p2@db2"}`, want: `{"primary":"postgres://svc:[REDACTED]@db1","replica":"postgres://svc:[REDACTED]@db2"}`},
		{name: "multiple comma separated", in: "https://u:p1@e1,https://u:p2@e2", want: "https://u:[REDACTED]@e1,https://u:[REDACTED]@e2"},
		{name: "docker", in: "docker://user:pass@registry.example/repo", want: "docker://user:[REDACTED]@registry.example/repo"},
		{name: "docker pullable", in: "docker-pullable://user:pass@registry.example/repo", want: "docker-pullable://user:[REDACTED]@registry.example/repo"},
		{name: "oci", in: "oci://user:pass@registry.example/repo", want: "oci://user:[REDACTED]@registry.example/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSecrets(tc.in); got != tc.want {
				t.Fatalf("RedactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRedactSecrets_PreservesURLsWithoutCredentials(t *testing.T) {
	for _, input := range []string{
		"https://api.example.com/v1",
		"ssh://user@host/repo",
		"git@github.com:org/repo",
		"docker://nginx:1.21@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"docker-pullable://nginx:1.21@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"oci://registry.example/app:1.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"docker.io/library/nginx@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"docker://0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"containerd://0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"cri-o://0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	} {
		if got := RedactSecrets(input); got != input {
			t.Errorf("RedactSecrets(%q) = %q", input, got)
		}
	}
}

func TestRedactSecrets_DoesNotTreatUnanchoredHexAsDigest(t *testing.T) {
	hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for input, want := range map[string]string{
		hash:                "[REDACTED]",
		"notsha256:" + hash: "notsha256:[REDACTED]",
	} {
		if got := RedactSecrets(input); got != want {
			t.Errorf("RedactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecrets_EmptyString(t *testing.T) {
	result := RedactSecrets("")
	if result != "" {
		t.Errorf("Expected empty string, got: %s", result)
	}
}

func TestIsSensitiveEnvName(t *testing.T) {
	for _, name := range []string{
		"API_PASSWORD", "database-passwd", "KEY_PASSPHRASE", "AUTH_TOKEN", "client.secret",
		"cloud_credential", "API_KEY", "AccessKey", "PRIVATE_KEY",
	} {
		if !IsSensitiveEnvName(name) {
			t.Errorf("IsSensitiveEnvName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"APP_MODE", "LOG_LEVEL", "BUILD_SHA"} {
		if IsSensitiveEnvName(name) {
			t.Errorf("IsSensitiveEnvName(%q) = true, want false", name)
		}
	}
}

func TestRedactSecrets_GitHubAppToken(t *testing.T) {
	input := "token: ghs_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij"
	result := RedactSecrets(input)
	if strings.Contains(result, "ghs_") {
		t.Errorf("GitHub app token not redacted: %s", result)
	}
}

func TestRedactSecrets_MultipleSecrets(t *testing.T) {
	input := "key1=sk-abc123def456ghi789jkl012mno and key2=AKIAQ7X9M2K4P8R5T3W1"
	result := RedactSecrets(input)
	if strings.Contains(result, "sk-abc") || strings.Contains(result, "AKIAQ7X9") {
		t.Errorf("Not all secrets redacted: %s", result)
	}
}

func TestRedactInlineSecrets_KeyAware(t *testing.T) {
	// A Traefik Middleware basicAuth with inline htpasswd users (under a
	// sensitive key) plus benign config that must survive untouched.
	spec := map[string]any{
		"basicAuth": map[string]any{
			"users": []any{
				"admin:$apr1$abc123$Zk9x.longhashvaluehere0000",
				"ops:$2y$10$anotherbcrypthashthatisquitelong00",
			},
			"realm": "protected",
		},
		"headers": map[string]any{
			"customRequestHeaders": map[string]any{
				"X-Build-Hash": "9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1908", // SHA-like, must survive
			},
		},
	}
	RedactInlineSecrets(spec)

	users := spec["basicAuth"].(map[string]any)["users"].([]any)
	for _, u := range users {
		if strings.Contains(u.(string), "$apr1$") || strings.Contains(u.(string), "$2y$") {
			t.Errorf("inline htpasswd hash not redacted: %v", u)
		}
	}
	if realm := spec["basicAuth"].(map[string]any)["realm"]; realm != "protected" {
		t.Errorf("benign realm should survive, got %v", realm)
	}
	hash := spec["headers"].(map[string]any)["customRequestHeaders"].(map[string]any)["X-Build-Hash"]
	if hash != "9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1908" {
		t.Errorf("SHA-like config value was over-redacted: %v", hash)
	}
}

func TestRedactInlineSecrets_HighConfidenceValueAnywhere(t *testing.T) {
	// A token-shaped value under a non-sensitive key still gets caught by the
	// high-confidence patterns (but NOT the broad base64 rule).
	spec := map[string]any{
		"address": "https://auth.example.com?t=ghp_0123456789abcdef0123456789abcdef0123",
	}
	RedactInlineSecrets(spec)
	if strings.Contains(spec["address"].(string), "ghp_0123456789") {
		t.Errorf("GitHub PAT in a non-sensitive field not redacted: %v", spec["address"])
	}
}

func TestRedactInlineSecrets_CredentialURL(t *testing.T) {
	spec := map[string]any{
		"connection": "postgres://user:pass@db.example/app",
	}
	RedactInlineSecrets(spec)
	if got := spec["connection"]; got != "postgres://user:[REDACTED]@db.example/app" {
		t.Errorf("credential URL redaction = %q", got)
	}
}

func TestRedactInlineSecrets_PreservesSecretReferences(t *testing.T) {
	// Reference keys hold the NAME of a Secret, not secret material — they must
	// survive so a reader can diagnose a missing/wrong reference. Value-bearing
	// keys (password) must still be redacted.
	spec := map[string]any{
		"basicAuth":      map[string]any{"secret": "web-users"},     // Traefik: a reference
		"tls":            map[string]any{"secretName": "tls-cert"},  // reference
		"rootCAsSecrets": []any{"internal-ca"},                      // reference list
		"oauth":          map[string]any{"password": "hunter2pass"}, // inline value → redact
	}
	RedactInlineSecrets(spec)

	if got := spec["basicAuth"].(map[string]any)["secret"]; got != "web-users" {
		t.Errorf("basicAuth.secret reference should survive, got %v", got)
	}
	if got := spec["tls"].(map[string]any)["secretName"]; got != "tls-cert" {
		t.Errorf("secretName reference should survive, got %v", got)
	}
	if got := spec["rootCAsSecrets"].([]any)[0]; got != "internal-ca" {
		t.Errorf("rootCAsSecrets reference should survive, got %v", got)
	}
	if got := spec["oauth"].(map[string]any)["password"]; got != "[REDACTED]" {
		t.Errorf("inline password value must be redacted, got %v", got)
	}
}

func TestRedactInlineSecrets_PlaintextUsersKey(t *testing.T) {
	// `users` is a credential key (htpasswd entries). Even a plaintext value
	// that matches no high-confidence pattern must be redacted by key.
	spec := map[string]any{
		"basicAuth": map[string]any{"users": []any{"admin:hunter2"}},
	}
	RedactInlineSecrets(spec)
	if got := spec["basicAuth"].(map[string]any)["users"].([]any)[0]; got != "[REDACTED]" {
		t.Errorf("plaintext users entry must be redacted by key, got %v", got)
	}
}

func TestRedactInlineSecrets_AkeylessAccessKey(t *testing.T) {
	// Akeyless's Secrets Store CSI provider takes its access key inline in a
	// SecretProviderClass's parameters; the access ID and object list are
	// references the operator needs and must survive.
	spec := map[string]any{
		"provider": "akeyless",
		"parameters": map[string]any{
			"akeylessAccessId":  "p-abc123",
			"akeylessAccessKey": "s3cr3t-key-material-value",
			"objects":           "- secretPath: /prod/db\n  fileName: db",
		},
	}
	RedactInlineSecrets(spec)

	params := spec["parameters"].(map[string]any)
	if strings.Contains(params["akeylessAccessKey"].(string), "s3cr3t") {
		t.Errorf("akeylessAccessKey not redacted: %v", params["akeylessAccessKey"])
	}
	if params["akeylessAccessId"] != "p-abc123" {
		t.Errorf("access ID should survive, got %v", params["akeylessAccessId"])
	}
	if params["objects"] != "- secretPath: /prod/db\n  fileName: db" {
		t.Errorf("objects should survive, got %v", params["objects"])
	}
}

func TestRedactLog_Base64ParityAfterJSONRedaction(t *testing.T) {
	// Non-timestamped RedactLog applies base64 redaction when RedactJSONLine
	// mutates a line, matching the timestamped RedactLog path.
	b64 := "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXowMTIzNDU2Nzg5QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo="
	raw := `{"args":["redis-cli","-a","hunter2-swordfish"],"blob":"` + b64 + `"}`
	got := RedactLog(raw)
	if strings.Contains(got, "hunter2") || strings.Contains(got, b64) {
		t.Fatalf("non-timestamped RedactLog missed secret or base64 after JSON redaction: %q", got)
	}
}

func TestRedactLog_UnicodeEscapedDelimiters(t *testing.T) {
	// skyhook-io/redact v0.4.3 handles credentials behind Unicode-escaped JSON
	// delimiters (\u0040, \u003a, \u002f, \u003d) natively inside RedactSecrets/RedactLog.
	for name, line := range map[string]string{
		"dsn_at_escape":    `{"msg":"postgres://svc:hunter2-swordfish\u0040db.internal:5432/prod"}`,
		"dsn_colon_escape": `{"msg":"postgres://svc\u003ahunter2-swordfish@db.internal:5432/prod"}`,
		"dsn_slash_escape": `{"msg":"https:\u002f\u002fsvc:hunter2-swordfish@api.internal/v1"}`,
		"kv_eq_escape":     `{"msg":"password\u003dhunter2-swordfish"}`,
		"prefixed_escape":  `INFO payload={"msg":"postgres://svc:hunter2-swordfish\u0040db.internal:5432/prod"}`,
	} {
		got := RedactLog(line)
		if strings.Contains(got, "hunter2") || !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("%s leaked credential: %q", name, got)
		}
	}
}

func TestRedactLog_PasswordOnTheNextLine(t *testing.T) {
	const timestamp = "2026-01-01T00:00:00.123456789Z "
	for name, tc := range map[string]struct{ in, want string }{
		"plain":              {"password:\nhunter2\nready", "password:\n[REDACTED]\nready"},
		"prefixed name":      {"DB_PASSWORD:\nhunter2", "DB_PASSWORD:\n[REDACTED]"},
		"text before":        {"INFO generated Passphrase: \nhunter2", "INFO generated Passphrase: \n[REDACTED]"},
		"space before colon": {"password :\nhunter2", "password :\n[REDACTED]"},
		"quoted name":        {"'password':\nhunter2", "'password':\n[REDACTED]"},
		"pwd":                {"pwd:\nhunter2", "pwd:\n[REDACTED]"},
		"prefixed pwd":       {"DB_PWD:\nhunter2", "DB_PWD:\n[REDACTED]"},
		"carriage returns":   {"password:\r\nhunter2\r\nready", "password:\r\n[REDACTED]\r\nready"},
		"colors":             {"\x1b[1mpassword\x1b[0m:\n\x1b[0m\n\x1b[32mhunter2\x1b[0m", "\x1b[1mpassword\x1b[0m:\n\x1b[0m\n\x1b[32m[REDACTED]\x1b[0m"},
		"blank line between": {"password:\n\nhunter2", "password:\n\n[REDACTED]"},
		"quoted":             {"password:\n\"hunter2\"", "password:\n\"[REDACTED]\""},
		"symbols":            {"password:\n!@#$%^&*", "password:\n[REDACTED]"},
		"starts with brace":  {"password:\n{hunter2", "password:\n[REDACTED]"},
		"not ASCII":          {"password:\n密碼", "password:\n[REDACTED]"},
		"generated password": {"Generated password:\ncorrecthorse", "Generated password:\n[REDACTED]"},
		"leading slash":      {"Generated password:\n/q8F3kLz+W1xT5v=", "Generated password:\n[REDACTED]"},
		"leading dollar":     {"Generated password:\n$9xK2vLmQ7pR", "Generated password:\n[REDACTED]"},
		"plain word":         {"Password:\ncorrecthorse", "Password:\ncorrecthorse"},
		"command output":     {"Password:\nready", "Password:\nready"},
		"error status":       {"invalid password:\nretrying", "invalid password:\nretrying"},
		"secret reference":   {"DB_PASSWORD:\nvault:secret/data/app", "DB_PASSWORD:\nvault:secret/data/app"},

		"next field":       {"password:\nusername:\nbob", "password:\nusername:\nbob"},
		"sentence":         {"password:\nLogin failed for bob", "password:\nLogin failed for bob"},
		"directory":        {"pwd:\n/home/app", "pwd:\n/home/app"},
		"prompt":           {"Enter password:\n$", "Enter password:\n$"},
		"JSON record":      {"invalid password:\n{\"level\":\"error\",\"exitCode\":137}", "invalid password:\n{\"level\":\"error\",\"exitCode\":137}"},
		"empty assignment": {"DB_PASSWORD=\nREDIS_HOST=foo", "DB_PASSWORD=\nREDIS_HOST=foo"},
		"end of log":       {"ready\npassword:\n", "ready\npassword:\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := RedactLog(tc.in); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			in, want := timestamp+strings.ReplaceAll(tc.in, "\n", "\n"+timestamp), timestamp+strings.ReplaceAll(tc.want, "\n", "\n"+timestamp)
			if got := RedactLog(in); got != want {
				t.Errorf("with timestamps: got %q, want %q", got, want)
			}
		})
	}
}
