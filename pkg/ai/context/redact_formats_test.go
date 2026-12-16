package context

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	testEvRef      = "ev_abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuv_abcdefghijklmnopqrstuvwxyz234567abcdefghij"
	testPrivateKey = "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\nVTLw7onLRnrq0/IzW7yWR7QkrmBL7jTKEn5u+qKhbwKfBstIs+bMY2Zkp18gnTxK\nLxoS2tFczGkPLPgizskuemMghRniWaoLcyehkd3qqGElvW/VDL5AaWTg0nLVkjRo\nshortTailLine==\n-----END RSA PRIVATE KEY-----"
)

func TestRedactSecretsFormats(t *testing.T) {
	for _, tc := range []struct {
		name, in, secret, keep string
	}{
		{"anthropic key", "key sk-" + "ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz012345-_x", "AbCdEfGhIjKlMnOp", "key "},
		{"openai project key", "OPENAI sk-" + "proj-AbCdEfGhIjKlMnOpQrStUv-wxyz", "AbCdEfGhIjKlMnOp", "OPENAI "},
		{"slack bot token", "token xox" + "b-123456789012-1234567890123-AbCdEfGhIjKlMnOp", "AbCdEfGhIjKlMnOp", "token "},
		{"slack app token", "xap" + "p-1-A0123456789-1234567890-abcdef", "abcdef", ""},
		{"slack webhook", "post https://hooks.slack.com/" + "services/T000/B000/XXXXXXXXXXXXXXXX", "XXXXXXXXXXXXXXXX", "https://hooks.slack.com/services/"},
		{"stripe live key", "sk_" + "live_51HabcdefGHIJKLMNOP0123", "51HabcdefGHIJKLMNOP", ""},
		{"stripe restricted key", "rk_" + "test_51HabcdefGHIJKLMNOP0123", "51HabcdefGHIJKLMNOP", ""},
		{"stripe webhook secret", "whsec" + "_AbCdEfGhIjKlMnOpQrStUvWx", "AbCdEfGhIjKlMnOp", ""},
		{"jwt", "token=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJzeXN0ZW0ifQ.c2lnbmF0dXJlLXZhbHVl", "c2lnbmF0dXJl", ""},
		{"pem private key", "key:\n" + testPrivateKey + "\nnext line", "shortTailLine", "next line"},
		{"truncated pem", "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "MIIEvQIBADAN", ""},
		{"aws secret access key", "aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI", "aws_secret_access_key = "},
		{"env pass", "DB_PASS=hunter2", "hunter2", "DB_PASS="},
		{"env secret", "export API_SECRET=s3cr3tvalue", "s3cr3tvalue", "API_SECRET="},
		{"env api key", "STRIPE_API_KEY: abc123", "abc123", "STRIPE_API_KEY: "},
		{"env pwd", "MYSQL_PWD=hunter2", "hunter2", "MYSQL_PWD="},
		{"quoted password with punctuation", "password='abc,def;ghi'", "def", "password="},
		{"pem header in prose", "The header -----BEGIN RSA PRIVATE KEY----- appears in the config, so rotate it", "BEGIN RSA", "appears in the config, so rotate it"},
		{"marker then secret", "password=[REDACTED]hunter2", "hunter2", "password="},
		{"marker-prefixed password", "password=[REDACTED_hunter2]", "hunter2", "password="},
		{"password starting with punctuation", "password=;hunter22 ok", "hunter22", " ok"},
		{"password with a semicolon", "password=p@ss;word123 ok", "word123", " ok"},
		{"password with a comma", "password=p@ss,word123", "word123", "password="},
		{"password with a brace", "password=abc}defghi", "defghi", "password="},
		{"env pass with a semicolon", "DB_PASS=hun;ter2 ok", "ter2", " ok"},
		{"unclosed quote", `ERROR password="supersecret123`, "supersecret123", "ERROR password="},
		{"quote inside password", "password=super'secret123 ok", "secret123", " ok"},
		{"password on the next line", "password:\n  supersecret123", "supersecret123", "password:"},
		{"pem header then long word", "The header -----BEGIN RSA PRIVATE KEY----- describesTheLongTechnicalWord here", "BEGIN RSA", "describesTheLongTechnicalWord here"},
		{"short password", "password=abc123 ok", "abc123", " ok"},
		{"quoted password with spaces", `password="ab cdefg" ok`, "cdefg", " ok"},
		{"quoted env value with an escaped quote", `DB_PASS="prefix\"supersecret123" ok`, "supersecret123", " ok"},
		{"quoted password then more fields", `{"message":"password='abc def'","status":401}`, "abc def", `,"status":401}`},
		{"quoted env value with spaces", `DB_PASS="first secondsecret" ok`, "secondsecret", " ok"},
		{"aws secret longer than 40", "aws_secret_access_key=" + strings.Repeat("Ab1/", 14), "Ab1/Ab1/", "aws_secret_access_key="},
		{"short password after a colon", "password: abc123", "abc123", "password: "},
		{"password in braces", "password={supersecret123}", "supersecret123", "password="},
		{"password after a backslash escape", `password=\reallysecret123`, "reallysecret123", "password="},
		{"password holding an api key", "password=sk-" + "AAAAAAAAAAAAAAAAAAAAAAAAA,hunter2pass", "hunter2pass", "password="},
		{"pem body with token-like line", "-----BEGIN PRIVATE KEY-----\nAKIAIOSFODNN7EXAMPLEABCDEFGHIJKL\nshortTailLine==\n-----END PRIVATE KEY-----\nnext", "shortTailLine", "next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSecrets(tc.in)
			if strings.Contains(got, tc.secret) {
				t.Errorf("RedactSecrets(%q) = %q, still contains %q", tc.in, got, tc.secret)
			}
			if !strings.Contains(got, tc.keep) || !strings.Contains(got, "[REDACTED]") {
				t.Errorf("RedactSecrets(%q) = %q, want %q kept and a [REDACTED] marker", tc.in, got, tc.keep)
			}
		})
	}
}

func TestRedactSecretsFormatsNearMisses(t *testing.T) {
	for _, in := range []string{
		"pvc disk-abcdefghij-klmnopqrstuvwxyz-0123",
		"job task-ant-abcdefghijklmnopqrstuvwxyz",
		"BYPASS=true",
		"PWD=/app",
		"xoxb-short",
		"sk_live_short",
		"eyJhbGciOiJSUzI1NiJ9 alone",
		"-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIUQ\n-----END CERTIFICATE-----",
		"secret: my-secret",
		"token: my-token-secret",
		"password:",
		"aws_secret_access_key = short",
		"--- PASS: TestFoo (0.00s)",
		"PASS: 12 tests",
		"allowEmptyPassword=false",
		"skip-password=TRUE",
		"password: false",
	} {
		if got := RedactSecrets(in); got != in {
			t.Errorf("RedactSecrets(%q) = %q, want unchanged", in, got)
		}
	}
}

// Values under a JSON key named password are not parsed, so only shapes
// that end at a quote keep the document valid.
func TestRedactSecretsKeepsJSONValid(t *testing.T) {
	for _, in := range []string{
		`{"key":"` + strings.ReplaceAll(testPrivateKey, "\n", `\n`) + `","next":"ok"}`,
		`{"key":"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkq","next":"ok"}`,
		`{"aws_secret_access_key":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY","next":"ok"}`,
	} {
		got := RedactSecrets(in)
		if !json.Valid([]byte(got)) {
			t.Errorf("RedactSecrets(%s) = %s, not valid JSON", in, got)
		}
		if strings.Contains(got, "wJalrXUtnFEMI") || strings.Contains(got, "MIIEvQIB") {
			t.Errorf("RedactSecrets(%s) = %s, secret survived", in, got)
		}
	}
}

func TestRedactInlineSecretsFormatsNearMisses(t *testing.T) {
	spec := map[string]any{
		"volumeName": "disk-abcdefghij-klmnopqrstuvwxyz-0123",
		"secretName": "db-credentials",
		"caBundle":   "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIUQ\n-----END CERTIFICATE-----",
		"image":      "nginx@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"ref":        testEvRef,
		"env":        "DB_PASS=hunter2",
	}
	want := map[string]any{}
	for k, v := range spec {
		want[k] = v
	}
	RedactInlineSecrets(spec)
	for k, v := range want {
		if spec[k] != v {
			t.Errorf("RedactInlineSecrets changed %s: %v -> %v", k, v, spec[k])
		}
	}
}

func TestRedactProseKeepsEvidenceRefs(t *testing.T) {
	in := "Cited [[radar:evidence-ref=" + testEvRef + "]] and " + testEvRef + "; leaked " + strings.Repeat("QUJD", 16) + " and DB_PASS=hunter2"
	got := RedactProse(in)
	if strings.Count(got, testEvRef) != 2 {
		t.Errorf("RedactProse dropped an evidence ref: %q", got)
	}
	if strings.Contains(got, "QUJDQUJD") || strings.Contains(got, "hunter2") {
		t.Errorf("RedactProse kept a secret: %q", got)
	}
	if RedactSecrets(in) == got {
		t.Errorf("RedactSecrets should still redact the evidence-ref-shaped run")
	}
}

func TestIsSensitiveEnvNamePassSuffixes(t *testing.T) {
	for name, want := range map[string]bool{
		"DB_PASS": true, "MYSQL_PASS": true, "MYSQL_PWD": true, "MY_SECRET": true,
		"BYPASS": false, "COMPASS_MODE": false, "PWD": false, "OLDPWD": false,
	} {
		if got := IsSensitiveEnvName(name); got != want {
			t.Errorf("IsSensitiveEnvName(%q) = %v, want %v", name, got, want)
		}
	}
}
