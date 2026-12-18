package context

import (
	"strings"
	"testing"
)

// Repeating test tokens, built from parts so secret scanners do not flag
// them.
func testHex(n int) string   { return strings.Repeat("0a1b2c3d4e5f6789", n/16+1)[:n] }
func testAlnum(n int) string { return strings.Repeat("Ab1xZq9Kp3Wm7Rt5", n/16+1)[:n] }
func testUpper(n int) string { return strings.Repeat("AB1XZQ9KP3WM7RT5", n/16+1)[:n] }

// One example of each provider's token, and every pattern has one.
func TestProviderTokens(t *testing.T) {
	examples := map[string]string{
		"Vault service":              "hvs." + testAlnum(24),
		"Vault service, long":        "hvs." + testAlnum(95),
		"Vault batch":                "hvb." + testAlnum(140),
		"Vault recovery":             "hvr." + testAlnum(24),
		"Terraform Cloud":            testAlnum(14) + ".atlasv1." + testAlnum(64),
		"Doppler personal":           "dp.pt." + testAlnum(43),
		"Doppler CLI":                "dp.ct." + testAlnum(43),
		"Doppler service account":    "dp.sa." + testAlnum(43),
		"Doppler SCIM":               "dp.scim." + testAlnum(43),
		"Doppler audit":              "dp.audit." + testAlnum(43),
		"Doppler service":            "dp.st." + testAlnum(43),
		"Doppler service, named":     "dp.st.prd_eu." + testAlnum(43),
		"1Password service account":  "ops_eyJ" + testAlnum(250),
		"1Password secret key":       "A3-" + "ABCDEF-234567-GHJKL-MNPQR-STVWX-YZ234",
		"age":                        "AGE-SECRET-KEY-1" + testUpper(58),
		"OpenShift":                  "sha256~" + testAlnum(43),
		"Azure AD":                   "abc8Q~" + testAlnum(34),
		"Bedrock long-lived":         "ABSK" + testAlnum(128),
		"Bedrock short-lived":        "bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29t" + testAlnum(80),
		"DigitalOcean personal":      "dop_v1_" + testHex(64),
		"DigitalOcean OAuth":         "doo_v1_" + testHex(64),
		"DigitalOcean refresh":       "dor_v1_" + testHex(64),
		"Alibaba Cloud":              "LTAI" + testAlnum(20),
		"Cloudflare origin CA":       "v1.0-" + testHex(24) + "-" + testHex(146),
		"Heroku":                     "HRKU-" + testAlnum(60),
		"Fly.io":                     "fo1_" + testAlnum(43),
		"Fly.io macaroon v1":         "fm1r_" + testAlnum(120),
		"Fly.io macaroon v1, attest": "fm1a_" + testAlnum(120),
		"Fly.io macaroon v2":         "fm2_" + testAlnum(120) + "==",
		"Scalingo":                   "tk-us-" + testAlnum(48),
		"Pulumi":                     "pul-" + testHex(40),
		"Artifactory":                "AKCp" + testAlnum(69),
		"Harness personal":           "pat." + testAlnum(22) + "." + testHex(24) + "." + testAlnum(20),
		"Harness service":            "sat." + testAlnum(22) + "." + testHex(24) + "." + testAlnum(20),
		"Prefect user":               "pnu_" + testAlnum(36),
		"Prefect bot":                "pnb_" + testAlnum(36),
		"PyPI":                       "pypi-AgEIcHlwaS5vcmc" + testAlnum(120),
		"RubyGems":                   "rubygems_" + testHex(48),
		"Clojars":                    "CLOJARS_" + testHex(60),
		"GitLab runner registration": "GR1348941" + testAlnum(20),
		"Infracost":                  "ico-" + testAlnum(32),
		"Grafana Cloud":              "glc_" + testAlnum(120) + "==",
		"Grafana service account":    "glsa_" + testAlnum(32) + "_" + testHex(8),
		"Dynatrace":                  "dt0c01." + testUpper(24) + "." + testUpper(64),
		"Sentry organization":        "sntrys_eyJ" + testAlnum(120) + "==_" + testAlnum(43),
		"Sentry user":                "sntryu_" + testHex(64),
		"Databricks":                 "dapi" + testHex(32),
		"Databricks, suffixed":       "dapi" + testHex(32) + "-2",
		"PlanetScale token":          "pscale_tkn_" + testAlnum(43),
		"PlanetScale password":       "pscale_pw_" + testAlnum(43),
		"PlanetScale OAuth":          "pscale_oauth_" + testAlnum(43),
		"Perplexity":                 "pplx-" + testAlnum(48),
		"Hugging Face":               "hf_" + "QXrtYBnmKpLSdfGHjkZAwcVEuiOOplMNqr",
		"Hugging Face organization":  "api_org_" + "QXrtYBnmKpLSdfGHjkZAwcVEuiOOplMNqr",
		"Slack configuration":        "xoxe.xoxp-1-" + testAlnum(163),
		"Slack configuration, bot":   "xoxe.xoxb-1-" + testAlnum(163),
		"Slack refresh":              "xoxe-1-" + testAlnum(146),
		"Shopify":                    "shpat_" + testHex(32),
		"Shopify custom app":         "shpca_" + testHex(32),
		"Shopify private app":        "shppa_" + testHex(32),
		"Shopify shared secret":      "shpss_" + testHex(32),
		"Postman":                    "PMAK-" + testHex(24) + "-" + testHex(34),
		"Linear":                     "lin_api_" + testAlnum(40),
		"Notion":                     "ntn_12345678901" + testAlnum(35),
		"Airtable":                   "pat" + testAlnum(14) + "." + testHex(64),
		"Brevo":                      "xkeysib-" + testHex(64) + "-" + testAlnum(16),
		"Adobe":                      "p8e-" + testAlnum(32),
		"Frame.io":                   "fio-u-" + testAlnum(64),
		"ReadMe":                     "rdme_" + testHex(70),
		"MaxMind":                    testAlnum(6) + "_" + testAlnum(29) + "_mmk",
		"Facebook page":              "EAAM" + testAlnum(150),
		"Facebook page, C":           "EAAC" + testAlnum(150),
		"Square":                     "EAAA" + testAlnum(60),
		"Square token":               "sq0atp-" + testAlnum(22),
		"Square application secret":  "sq0csp-" + testAlnum(43),
		"Flutterwave":                "FLWSECK-" + testHex(32) + "-X",
		"Flutterwave test":           "FLWSECK_TEST-" + testHex(32) + "-X",
		"EasyPost":                   "EZAK" + testAlnum(54),
		"EasyPost test":              "EZTK" + testAlnum(54),
		"Shippo":                     "shippo_live_" + testHex(40),
		"Duffel":                     "duffel_test_" + testAlnum(43),
		"GitLab CI job":              "glcbt-64_" + testAlnum(20),
		"GitLab feed":                "glft-" + testAlnum(20),
		"GitLab feature flag":        "glffct-" + testAlnum(20),
		"GitLab incoming mail":       "glimt-" + testAlnum(25),
		"GitLab SCIM":                "glsoat-" + testAlnum(20),
		"GitLab OAuth application":   "gloas-" + testHex(64),
		"GitLab Kubernetes agent":    "glagent-" + testAlnum(50),
	}
	for name, token := range examples {
		// In prose, a JSON string and a URL's query.
		for before, after := range map[string]string{"login ": " ok", `{"msg":"x\n`: `","n":1}`, "GET /?x=": "&y=1", "(": "),"} {
			if got, want := RedactKnownSecrets(before+token+after), before+"[REDACTED]"+after; got != want {
				t.Errorf("%s:\n got %q\nwant %q", name, got, want)
			}
		}
		// In a custom resource's spec.
		spec := map[string]any{"args": []any{"--use", "x " + token + " y"}}
		RedactInlineSecrets(spec)
		if got := spec["args"].([]any)[1]; got != "x [REDACTED] y" {
			t.Errorf("%s in a spec: got %q", name, got)
		}
		// Part of a longer word is no token.
		if in := "x" + token; applyPatterns(in, providerTokenPatterns) != in {
			t.Errorf("%s: redacted inside the word %q", name, in)
		}
	}
	for _, p := range providerTokenPatterns {
		found := false
		for _, token := range examples {
			found = found || p.re.MatchString(token)
		}
		if !found {
			t.Errorf("no example for %s", p.re)
		}
	}
}

// Patterns match the text as it came, so a token's shape inside a longer
// secret never leaves the rest of that secret shown, whatever the order.
func TestOverlappingSecretsMerge(t *testing.T) {
	ltai := "LTAI" + "0123456789abcdefghij"
	shopify := "shpat_" + testHex(32)
	for in, want := range map[string]string{
		"aws_secret_access_key=Ab1+Cd2/" + ltai + "+Ef3Gh4Ij":             "aws_secret_access_key=[REDACTED]",
		"secret_access_key=Ab1/" + ltai + "+Ef3Gh4Ij":                     "secret_access_key=[REDACTED]",
		"AccountKey=Ab1+Cd2/" + ltai + "+Ef3Gh4Ij5Kl6Mn7==;x=1":           "AccountKey=[REDACTED];x=1",
		"whsec_" + "Ab1+Cd2/" + ltai + "+Ef3Gh4Ij":                        "[REDACTED]",
		"api_key=v1." + shopify + ".Q7neR3pL8xB2":                         "api_key=[REDACTED]",
		"Authorization: Bearer " + "xoxb-123456789012-abcdef=tail_secret": "Authorization: Bearer [REDACTED]",
		"Authorization: Bearer " + shopify + ".tail":                      "Authorization: Bearer [REDACTED]",
		"postgres://app:" + shopify + "x@db:5432/orders":                  "postgres://app:[REDACTED]@db:5432/orders",
		// A JWT whose signature has a provider token's shape.
		"eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiJ1c2VyIn0.EAAA" + testAlnum(60): "[REDACTED]",
		// A private key cut short, its line breaks stripped.
		"PRIVATE_KEY=-----BEGIN PRIVATE KEY-----" + "MIIEvQIBADANBgkqhkiG9w0B next": "PRIVATE_KEY=[REDACTED] next",
		// A value that reads as a path, but for the token in it.
		"GET /v1?access_token=abcd1234efgh/sk-" + testHex(32) + " HTTP/1.1":            "GET /v1?access_token=[REDACTED] HTTP/1.1",
		"api_key=v1/" + shopify + "/secret_tail":                                       "api_key=[REDACTED]",
		"access_token=abcd1234efgh/sk-" + testHex(32) + " and sk-ant-" + testAlnum(24): "access_token=[REDACTED] and [REDACTED]",
		// A path stays, with a secret elsewhere on the line.
		"--from-file=private_key=/etc/tls/tls.key --token=abcd1234efgh": "--from-file=private_key=/etc/tls/tls.key --token=[REDACTED]",
		// Text that arrives partly masked, as the Helm tools pass it.
		"Authorization: Bearer v1.[redacted].Q7neR3pL8xB2":       "Authorization: Bearer [REDACTED]",
		"GET /login?access_token=v1.[REDACTED].Q7neR3pL8xB2&n=1": "GET /login?access_token=[REDACTED]&n=1",
		"Authorization: Bearer [REDACTED].Q7neR3pL8xB2":          "Authorization: Bearer [REDACTED]",
		"Authorization: Bearer v1.[REDACTED].Q7neR3pL8xB2":       "Authorization: Bearer [REDACTED]",
		"GET /v1/orders?access_token=[REDACTED].Q7neR3pL8xB2 1":  "GET /v1/orders?access_token=[REDACTED] 1",
		// Separate secrets keep what is between them.
		shopify + " " + shopify: "[REDACTED] [REDACTED]",
	} {
		for name, redact := range map[string]func(string) string{"RedactKnownSecrets": RedactKnownSecrets, "RedactSecrets": RedactSecrets} {
			got := redact(in)
			if got != want {
				t.Errorf("%s(%q)\n got %q\nwant %q", name, in, got, want)
			}
			if again := redact(got); again != got {
				t.Errorf("%s changed its own output %q to %q", name, got, again)
			}
		}
	}
	// The same with the base64 catch-all: a token inside a long run does not
	// split it, and a key's name or a URL before the secret stays.
	run := "Ab1+Cd2+Ef3+Gh4+Ij5/" + ltai + "+Kl6+Mn7+Op8+Qr9=="
	for in, want := range map[string]string{
		"key " + run + " ok": "key [REDACTED] ok",
		"https://hooks.slack.com/" + "services/T01234567/B01234567/" + testAlnum(24): "https://hooks.slack.com/services/[REDACTED]",
		"secretkey=" + testAlnum(60): "[REDACTED]",
		// Both names stay, whichever pattern comes first.
		"password=" + testAlnum(60) + " https://hooks.slack.com/" + "services/T01234567/B01234567/" + testAlnum(24): "password=[REDACTED] https://hooks.slack.com/services/[REDACTED]",
		// A run never takes the rest of a JSON escape.
		`{"msg":"failed\n` + "eyJ" + testAlnum(60) + ".eyJ" + testAlnum(20) + "." + testAlnum(30) + `"}`: `{"msg":"failed\n[REDACTED]"}`,
		`{"msg":"failed\t` + testAlnum(60) + `"}`:                                                        `{"msg":"failed\t[REDACTED]"}`,
		`{"msg":"a\u0026` + testAlnum(60) + `"}`:                                                         `{"msg":"a\u0026[REDACTED]"}`,
		`{"msg":"C:\\` + "n" + testAlnum(60) + `"}`:                                                      `{"msg":"C:\\[REDACTED]"}`,
		`loaded key \uZ` + testAlnum(50):                                                                 `loaded key \[REDACTED]`,
		`{"msg":"X-API-Key\u003d` + testHex(48) + `"}`:                                                   `{"msg":"X-API-Key\u003d[REDACTED]"}`,
		`{"msg":"failed\n` + testAlnum(48) + `"}`:                                                        `{"msg":"failed\n` + testAlnum(48) + `"}`,
		"password=" + testAlnum(60):                                                                      "password=[REDACTED]",
	} {
		if got := RedactSecrets(in); got != want {
			t.Errorf("RedactSecrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Where a provider token starts and ends, and what only looks like one.
func TestProviderTokenBoundaries(t *testing.T) {
	hex := testHex
	mixed := func(n int) string { return strings.Repeat("Ab1xZq9-Kp3_Wm7Rt5", n/18+1)[:n] }
	vault := "hvs." + mixed(95)
	shopify := "shpat_" + hex(32)
	sentry := "sntrys_eyJpYXQiOjE3MDAwMDAwMDAsInJlZ2lvbl91cmwiOiJodHRwczovL3VzLnNlbnRyeS5pbyJ9_0123456789abcdefGHIJKLMNOPqrstuvwxyz0123454"
	for in, want := range map[string]string{
		"token " + vault + " ok":                     "token [REDACTED] ok",
		`{"msg":"vault:\n` + vault + `","n":1}`:      `{"msg":"vault:\n[REDACTED]","n":1}`,
		"\x1b[1;31m" + shopify + "\x1b[0m":           "\x1b[1;31m[REDACTED]\x1b[0m",
		"(" + shopify + ").":                         "([REDACTED]).",
		"x" + shopify:                                "x" + shopify,
		shopify + "g":                                shopify + "g",
		shopify + "-v2":                              shopify + "-v2",
		"hf_" + strings.Repeat("a", 34):              "hf_" + strings.Repeat("a", 34),
		"hf_" + "QXrtYBnmKpLSdfGHjkZAwcVEuiOOplMNqr": "[REDACTED]",
		// Legacy s. Vault tokens look like Go method calls: not taken.
		"vault token s.ab12cd34ef56gh78ij90kl1m in use":                                 "vault token s.ab12cd34ef56gh78ij90kl1m in use",
		"if !s.ReadUint16LengthPrefixed(&cipherSuites) {":                               "if !s.ReadUint16LengthPrefixed(&cipherSuites) {",
		"if err := s.ValidateRfc3339Timestamp(ts); err != nil {":                        "if err := s.ValidateRfc3339Timestamp(ts); err != nil {",
		"vault " + "hvs.CAESIJabcDefGhIjKlMnOpQrStUv" + mixed(70) + " ok":               "vault [REDACTED] ok",
		"oc login --server=https://api.x:6443 sha256~" + mixed(43):                      "oc login --server=https://api.x:6443 [REDACTED]",
		"AGE-SECRET-KEY-1" + strings.Repeat("QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L", 2)[:58]: "[REDACTED]",
		// The end is checked, not matched: the next token's boundary stays.
		`{"msg":"` + shopify + `\n` + shopify + `"}`: `{"msg":"[REDACTED]\n[REDACTED]"}`,
		shopify + " " + shopify:                      "[REDACTED] [REDACTED]",
		// After the escapes Go's JSON encoding writes for <, > and &.
		`{"msg":"received \u003c` + shopify + `\u003e"}`: `{"msg":"received \u003c[REDACTED]\u003e"}`,
		`{"u":"/?a=1\u0026` + shopify + `"}`:             `{"u":"/?a=1\u0026[REDACTED]"}`,
		// The character after a Sentry token stays.
		`{"msg":"` + sentry + `","n":1}`: `{"msg":"[REDACTED]","n":1}`,
		sentry + " next":                 "[REDACTED] next",
		// All of a short-lived Bedrock key, not only its fixed start.
		`{"msg":"bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29tLz9BY3Rpb249Q2FsbFdpdGhCZWFyZXJUb2tlbiZWZXJzaW9uPTE="}`: `{"msg":"[REDACTED]"}`,
		// After a JSON-escaped color code.
		`{"msg":"\u001b[31m` + shopify + `\u001b[0m"}`: `{"msg":"\u001b[31m[REDACTED]\u001b[0m"}`,
		// Never from inside a JSON escape (\t then k-us-…).
		`{"msg":"\tk-us-` + mixed(48) + `","n":1}`:                                `{"msg":"\tk-us-` + mixed(48) + `","n":1}`,
		`{"msg":"x tk-us-` + mixed(48) + `","n":1}`:                               `{"msg":"x [REDACTED]","n":1}`,
		`{"msg":"\tk-us-east-1-production-payments-grpc-674cd5984f-fxjkr","n":1}`: `{"msg":"\tk-us-east-1-production-payments-grpc-674cd5984f-fxjkr","n":1}`,
		// The fixed start of a Bedrock key, named in prose, is no key.
		"keys start with bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29t (base64)": "keys start with bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29t (base64)",
		// Hashes and UUIDs of a mixed-case token's shape.
		"GET /assets/ico-9f86d081884c7d659a2feaa0c55ad015.svg HTTP/1.1 200": "GET /assets/ico-9f86d081884c7d659a2feaa0c55ad015.svg HTTP/1.1 200",
		"infracost ico-Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5 ok":                 "infracost [REDACTED] ok",
		"request_id=EAAA4F2B-9C1D-4E8A-B732-1F5E8D6A2C90 status=200":        "request_id=EAAA4F2B-9C1D-4E8A-B732-1F5E8D6A2C90 status=200",
		// A provider's whole token before a generic rule cuts it short.
		"Authorization: Bearer sntrys_eyJpYXQiOjE3MDAwMDAwMDAsInJlZ2lvbl91cmwiOiJodHRwczovL3VzLnNlbnRyeS5pby8ifQ==_0123456789abcdefGHIJKLMNOPqrstuvwxyz0123454": "Authorization: Bearer [REDACTED]",
		// Azure AD's context: a JSON-escaped line break, never its n.
		`{"msg":"\nAB1Q~0a1b2c3d4e5f67890a1b2c3d4e5f6789","n":1}`: `{"msg":"\nAB1Q~0a1b2c3d4e5f67890a1b2c3d4e5f6789","n":1}`,
		`{"m":"x\nabc1Q~` + mixed(32) + `"}`:                      `{"m":"x\n[REDACTED]"}`,
		// A JWT whose signature has a provider token's shape is redacted whole.
		"eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiJ1c2VyIn0.EAAAAbCdEfGhIjKlMnOpQrStUvWxYz0123456789abc": "[REDACTED]",
		// An upper-case hex asset hash is no Infracost token.
		"GET /assets/ico-9F86D081884C7D659A2FEAA0C55AD015.svg HTTP/1.1 200": "GET /assets/ico-9F86D081884C7D659A2FEAA0C55AD015.svg HTTP/1.1 200",
		// Stripe names: radar's own rule takes 16 characters or more.
		"running test sk_test_controller in suite": "running test sk_test_controller in suite",
		// After a literal backslash, JSON's \\.
		`{"msg":"C:\\cache\\shpat_` + hex(32) + `"}`: `{"msg":"C:\\cache\\[REDACTED]"}`,
		// A single case after hf_ is a name; upper-case hex after ico-, a hash.
		"hf_" + "downloadpretrainedmodelweightsfile":                           "hf_" + "downloadpretrainedmodelweightsfile",
		`{"msg":"C:\\cache\\hf_` + "QXrtYBnmKpLSdfGHjkZAwcVEuiOOplMNqr" + `"}`: `{"msg":"C:\\cache\\[REDACTED]"}`,
		"client_credential=a-b8Q~" + mixed(34) + " ok":                         "client_credential=[REDACTED] ok",
		"refresh xoxe-1-" + "1234567890ab-1234567890ab-" + hex(90) + " ok":     "refresh [REDACTED] ok",
		// A digest in upper case.
		"app@sha256:EAAA" + strings.Repeat("0123456789ABCDEF", 4)[:60]: "app@sha256:EAAA" + strings.Repeat("0123456789ABCDEF", 4)[:60],
		`FailedMount: secret "glagent-` + hex(32) + `" not found`:      `FailedMount: secret "glagent-` + hex(32) + `" not found`,
		// A service called hvs, in a namespace with a long name.
		"lookup hvs.production-observability.svc.cluster.local: no such host": "lookup hvs.production-observability.svc.cluster.local: no such host",
		// A CamelCase name after hf_ is a code identifier.
		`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.from_pretrained("bert-base-uncased")`: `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.from_pretrained("bert-base-uncased")`,
		// A base64 JSON cursor is no Grafana key.
		"GET /events?cursor=eyJrIjoiMDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWYwMTIzNDU2Nzg5YWJjZGVmMDEyMzQ1Njc4OWFiY2RlZiJ9 HTTP/1.1": "GET /events?cursor=eyJrIjoiMDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWYwMTIzNDU2Nzg5YWJjZGVmMDEyMzQ1Njc4OWFiY2RlZiJ9 HTTP/1.1",
		// GitLab OAuth secrets are hex, which no Kubernetes name allowlist takes.
		`{"msg":"gloas-0a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4e5f67890a1b2c3d4e5f6789"}`: `{"msg":"[REDACTED]"}`,
		// A Kubernetes name of a GitLab token's shape is a name.
		"Pod glft-api-01-7f8b9c6d-xk2p started":                                             "Pod glft-api-01-7f8b9c6d-xk2p started",
		"Pod tk-us-east-1-prod-pipeline-runner-674cd5984f-xk2p9abcd started":                "Pod tk-us-east-1-prod-pipeline-runner-674cd5984f-xk2p9abcd started",
		"Failed to schedule pod glagent-production-us-east-1-gitlab-agent-674cd5984f-fxjkr": "Failed to schedule pod glagent-production-us-east-1-gitlab-agent-674cd5984f-fxjkr",
		"glagent-" + mixed(50) + " in use":                                                  "[REDACTED] in use",
		// Azure AD client secrets.
		"client_credential=" + "abc1Q~" + mixed(32) + " ok":  "client_credential=[REDACTED] ok",
		"abc1Q~" + mixed(32) + " def2Q~" + mixed(32):         "[REDACTED] [REDACTED]",
		"GET /?x=abc1Q~" + mixed(32) + "&y=1":                "GET /?x=[REDACTED]&y=1",
		`{"m":"\u001b[31mabc1Q~` + mixed(32) + `\u001b[0m"}`: `{"m":"\u001b[31m[REDACTED]\u001b[0m"}`,
		"abc1Q~" + mixed(32) + "abcdefghij":                  "abc1Q~" + mixed(32) + "abcdefghij",
		"xabc1Q~" + mixed(32):                                "xabc1Q~" + mixed(32),
	} {
		if got := RedactKnownSecrets(in); got != want {
			t.Errorf("RedactKnownSecrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}
