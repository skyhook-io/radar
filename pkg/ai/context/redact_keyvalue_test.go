package context

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// Credentials logged as key=value, in any case, and the provider token
// formats. Each want is the whole output, so a partial redaction fails.
func TestRedactSecretsKeyValueAndProviders(t *testing.T) {
	alnum36 := "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	for in, want := range map[string]string{
		"Set `api_key=abcd1234efgh` in the env.":                                               "Set `api_key=[REDACTED]` in the env.",
		"token=abcd1234":                                                                       "token=[REDACTED]",
		"secret_access_key=/EezTjb0AyrNHKIZKnubCXARzL/j2OJ7BLtpmeAA":                           "secret_access_key=[REDACTED]",
		"See [logs](https://example.org/?sig=AbCdEf0123456789) for details.":                   "See [logs](https://example.org/?sig=[REDACTED]) for details.",
		"SECRET_KEY=abc(def)ghij12 next":                                                       "SECRET_KEY=[REDACTED] next",
		"SECRET_KEY=abc(def12345)":                                                             "SECRET_KEY=[REDACTED]",
		"Link: <https://example.com/v1?api_key=abcd1234efgh>":                                  "Link: <https://example.com/v1?api_key=[REDACTED]>",
		"auth failed (token=abcd1234efgh)":                                                     "auth failed (token=[REDACTED])",
		"rotated: token=abcd1234efgh.":                                                         "rotated: token=[REDACTED].",
		"GET /api?api_key=gH5kY2L.&mode=json HTTP/1.1":                                         "GET /api?api_key=[REDACTED]&mode=json HTTP/1.1",
		"See [logs](https://h/?sig=AbCdEf0123456789).":                                         "See [logs](https://h/?sig=[REDACTED]).",
		"auth failed: token=expired.":                                                          "auth failed: token=expired.",
		"token=none|DB_PASS=\"b9Y2Kx4v\"|status=401":                                           "token=none|DB_PASS=[REDACTED]|status=401",
		"auth|session_token=abcd1234efgh|user=bob":                                             "auth|session_token=[REDACTED]|user=bob",
		"Use **token=abcd1234efgh**.":                                                          "Use **token=[REDACTED]**.",
		"secret_key=/run/secrets/AbCdEfGhIjKlMn0123456789+xyz":                                 "secret_key=[REDACTED]",
		"vault login -token=abcd1234efgh":                                                      "vault login -token=[REDACTED]",
		"session_token=v1:eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.c2lnbmF0dXJl":               "session_token=v1:[REDACTED]",
		"token gh" + "r_" + alnum36 + alnum36 + "abcd":                                         "token [REDACTED]",
		"token gh" + "s_" + alnum36 + "abcd":                                                   "token [REDACTED]",
		"SECRET_KEY=abc123def":                                                                 "SECRET_KEY=[REDACTED]",
		"secret_key=abc123def next=1":                                                          "secret_key=[REDACTED] next=1",
		"Access_Key=wJalrXUtnFEMIK7MDENG":                                                      "Access_Key=[REDACTED]",
		"aws_secret_access_key=wJalrXUtnFEMIK7MDENG/bPxR":                                      "aws_secret_access_key=[REDACTED]",
		"secretAccessKey=wJalrXUtnFEMIK7MDENG":                                                 "secretAccessKey=[REDACTED]",
		"session_token=xyz123abc next":                                                         "session_token=[REDACTED] next",
		"accessToken=q83vEjRWeJA0cY0x7Z8k":                                                     "accessToken=[REDACTED]",
		"client_secret=aHsyBbGZLxmiayhQgozY":                                                   "client_secret=[REDACTED]",
		"token=0123456789abcdef":                                                               "token=[REDACTED]",
		"kubectl --token=abc123def456 get pods":                                                "kubectl --token=[REDACTED] get pods",
		"GET /cb?code=1&access_token=ya29abcdef123456&state=x":                                 "GET /cb?code=1&access_token=[REDACTED]&state=x",
		"GET /v1/data?api_key=k3y0123456789&page=2":                                            "GET /v1/data?api_key=[REDACTED]&page=2",
		"GET /c/b?sv=2022-11-02&sig=AbCdEf0123456789%2Bxyz&se=2027":                            "GET /c/b?sv=2022-11-02&sig=[REDACTED]&se=2027",
		"https://b.s3.amazonaws.com/o?X-Amz-Signature=" + strings.Repeat("ab01", 16):           "https://b.s3.amazonaws.com/o?X-Amz-Signature=[REDACTED]",
		"https://b.s3.amazonaws.com/o?X-Amz-Security-Token=FQoGZXIvYXdzEJr1234&x=1":            "https://b.s3.amazonaws.com/o?X-Amz-Security-Token=[REDACTED]&x=1",
		`{"msg":"GET /b?sv=2022\u0026sig=AbCdEf0123456789%2Bxyz\u0026se=2027"}`:                `{"msg":"GET /b?sv=2022\u0026sig=[REDACTED]\u0026se=2027"}`,
		`{"msg":"config:\nSECRET_KEY=abcdefghi\nsession_token=xyz12345","n":1}`:                `{"msg":"config:\nSECRET_KEY=[REDACTED]\nsession_token=[REDACTED]","n":1}`,
		`{"msg":"login api_key=abcd1234efgh failed","status":401}`:                             `{"msg":"login api_key=[REDACTED] failed","status":401}`,
		"Run `kubectl --token=abc123def456 get pods` again.":                                   "Run `kubectl --token=[REDACTED] get pods` again.",
		"SECRET_KEY=5#k2=p9!dWx5^b":                                                            "SECRET_KEY=[REDACTED]",
		"token=AbCdEfGh12345678==":                                                             "token=[REDACTED]",
		"X-Api-Key=A1B2C3D4E5F60718293A4B5C6D7E8F90":                                           "X-Api-Key=[REDACTED]",
		"using gl" + "pat-AbCdEfGh_jKlMn-pQrSt":                                                "using [REDACTED]",
		"using gl" + "pat-AbCdEfGhIjKlMnOpQrSt.01.123456789.":                                  "using [REDACTED].",
		"gh" + "u_" + alnum36:                                                                  "[REDACTED]",
		"gh" + "r_" + alnum36:                                                                  "[REDACTED]",
		"key AI" + "za" + "SyA0123456789abcdef_hijklmn-pqrstuv":                                "key [REDACTED]",
		"SG." + "AbCdEfGhIjKlMn_pQrSt-v" + "." + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abc_e-g": "[REDACTED]",
		"np" + "m_" + alnum36:                                                                  "[REDACTED]",
		// After a JSON-escaped line break or tab, which ends in a letter.
		`{"msg":"generated token:\ngl` + `pat-AbCdEfGh_jKlMn-pQrSt","status":200}`:                                                       `{"msg":"generated token:\n[REDACTED]","status":200}`,
		`{"msg":"key:\tAI` + `zaSyA0123456789abcdef_hijklmn-pqrstuv"}`:                                                                   `{"msg":"key:\t[REDACTED]"}`,
		`{"msg":"\nnp` + `m_` + alnum36 + `"}`:                                                                                           `{"msg":"\n[REDACTED]"}`,
		`{"msg":"\nsk-ant-` + "api03-AbCdEfGhIjKlMnOpQrSt" + `"}`:                                                                        `{"msg":"\n[REDACTED]"}`,
		`{"msg":"\reyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.c2lnbmF0dXJl"}`:                                                              `{"msg":"\r[REDACTED]"}`,
		"DefaultEndpointsProtocol=https;AccountName=x;AccountKey=" + strings.Repeat("Ab1+", 10) + "==;EndpointSuffix=core.windows.net":   "DefaultEndpointsProtocol=https;AccountName=x;AccountKey=[REDACTED];EndpointSuffix=core.windows.net",
		`{"conn":"Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=app;SharedAccessKey=` + strings.Repeat("Ab1+", 11) + `="}`: `{"conn":"Endpoint=sb://x.servicebus.windows.net/;SharedAccessKeyName=app;SharedAccessKey=[REDACTED]"}`,
		"AccountKey=" + strings.Repeat("Ab1+", 10) + "==":                                                                                "AccountKey=[REDACTED]",
		`{"msg":"AccountKey=` + strings.Repeat("Ab1+", 6) + `Ab==\nSharedAccessKey=` + strings.Repeat("Cd2+", 6) + `Cd=="}`:              `{"msg":"AccountKey=[REDACTED]\nSharedAccessKey=[REDACTED]"}`,
		"auth failed (SharedAccessKey=" + strings.Repeat("Ab1+", 10) + "Ab1=)":                                                           "auth failed (SharedAccessKey=[REDACTED])",
		"Rotate AccountKey=" + strings.Repeat("Ab1+", 10) + "Ab1=.":                                                                      "Rotate AccountKey=[REDACTED].",
		"token=none:DB_PASS=\"b9Y2Kx4v\" status=401":                                                                                     "token=none:DB_PASS=[REDACTED] status=401",
		"token=abcd1234:DB_PASS=\"b9Y2Kx4v\" status=401":                                                                                 "token=[REDACTED]:DB_PASS=[REDACTED] status=401",
		"auth|SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==|status=401":                                                               "auth|SharedAccessKey=[REDACTED]|status=401",
		"err: SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==: denied":                                                                  "err: SharedAccessKey=[REDACTED]: denied",
		"api_key=abcd1234efgh:password=hunter2":                                                                                          "api_key=[REDACTED]:password=[REDACTED]",
		"token=abcd1234efgh:AKIAIOSFODNN7EXAMPLE":                                                                                        "token=[REDACTED]:[REDACTED]",
		"GET /v1/data?access_token=v1.a83H0Kj9f/LqNr2rsU8rKxyq&limit=5 HTTP/1.1":                                                         "GET /v1/data?access_token=[REDACTED]&limit=5 HTTP/1.1",
		"kubectl --token=v1.a83H0Kj9f/LqNr2rsU8rKxyq get pods":                                                                           "kubectl --token=[REDACTED] get pods",
		`{"msg":"auth:token=abcd1234efgh:status=401:user=bob","n":1}`:                                                                    `{"msg":"auth:token=[REDACTED]:status=401:user=bob","n":1}`,
		"token=abcd1234efgh/ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij":                                                                    "token=[REDACTED]/[REDACTED]",
		"secret_access_key=/EezTjb0AyrNHKIZKnubCXARzL/j2OJ7...":                                                                          "secret_access_key=[REDACTED]...",
		"token=none:postgres://app:s3cr3tpw@db.internal:5432/orders":                                                                     "token=none:postgres://app:[REDACTED]@db.internal:5432/orders",
		"token=none:DB_PASS:hunter2":                                                                                                     "token=none:DB_PASS:[REDACTED]",
		`{"msg":"GET /cb?state=ok\u0026token=Q7neR3pL8xB2\u0026page=1"}`:                                                                 `{"msg":"GET /cb?state=ok\u0026token=[REDACTED]\u0026page=1"}`,
		`{"msg":"GET /cb?state=ok\u0026api_key=Q7neR3pL8xB2\u0026page=1"}`:                                                               `{"msg":"GET /cb?state=ok\u0026api_key=[REDACTED]\u0026page=1"}`,
		"\x1b[31mERROR token=Q7neR3pL8xB2\x1b[0m status=401":                                                                             "\x1b[31mERROR token=[REDACTED]\x1b[0m status=401",
		"token=abcd1234efgh... status=401":                                                                                               "token=[REDACTED]... status=401",
		"Can you open [logs](https://h/?sig=AbCdEf0123456789)?":                                                                          "Can you open [logs](https://h/?sig=[REDACTED])?",
		"\x1b[36mtoken=Q7neR3pL8xB2\x1b[0m status=401":                                                                                   "\x1b[36mtoken=[REDACTED]\x1b[0m status=401",
		"\x1b[38:5:196mapi_key=abcd1234efgh\x1b[0m":                                                                                      "\x1b[38:5:196mapi_key=[REDACTED]\x1b[0m",
		"\x1b[38:5:196mtoken=Q7neR3pL8xB2\x1b[0m":                                                                                        "\x1b[38:5:196mtoken=[REDACTED]\x1b[0m",
		"\x1b[38:5:196mAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\x1b[0m":                                                               "\x1b[38:5:196mAccountKey=[REDACTED]\x1b[0m",
		"client_secret=R7n2x4!!&grant_type=client_credentials":                                                                           "client_secret=[REDACTED]&grant_type=client_credentials",
		`{"msg":"GET /t?client_secret=R7n2x4ab!?\u0026grant_type=x"}`:                                                                    `{"msg":"GET /t?client_secret=[REDACTED]\u0026grant_type=x"}`,
		"\x1b[1;36mapi_key=abcd1234efgh\x1b[0m":                                                                                          "\x1b[1;36mapi_key=[REDACTED]\x1b[0m",
		"\x1b[36mapi_key=abcd1234efgh\x1b[0m":                                                                                            "\x1b[36mapi_key=[REDACTED]\x1b[0m",
		"\x1b[1;31mERROR token=Q7neR3pL8xB2\x1b[0m status=401":                                                                           "\x1b[1;31mERROR token=[REDACTED]\x1b[0m status=401",
		"\x1b[1;36mtoken=Q7neR3pL8xB2\x1b[0m status=401":                                                                                 "\x1b[1;36mtoken=[REDACTED]\x1b[0m status=401",
		"\x1b[1;31mAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\x1b[0m":                                                                   "\x1b[1;31mAccountKey=[REDACTED]\x1b[0m",
		"\x1b[31mAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\x1b[0m":                                                                     "\x1b[31mAccountKey=[REDACTED]\x1b[0m",
		"<code>token=abcd1234efgh</code>":                                                                                                "<code>token=[REDACTED]</code>",
		"Check *token=abcd1234efgh* in the logs.":                                                                                        "Check *token=[REDACTED]* in the logs.",
		"client_secret=R7n2x4p*&grant_type=client_credentials":                                                                           "client_secret=[REDACTED]&grant_type=client_credentials",
		"**Note**\nclient_secret=R7n2x4p*&grant_type=client_credentials":                                                                 "**Note**\nclient_secret=[REDACTED]&grant_type=client_credentials",
		// 'ſ' folds to 's' but isn't a word character, so \b holds before it
		// only with the character before the match in sight.
		"a\u017fecret_key=12345678":                                                       "a\u017fecret_key=[REDACTED]",
		"a\u017fharedAccessKey=Ab1+Ab1+Ab1+Ab1+Ab1+Ab1+Ab1+Ab1+Ab1+Ab1+==":                "a\u017fharedAccessKey=[REDACTED]",
		"x a\u017fftp://u:hunter22@host/p":                                                "x a\u017fftp://u:[REDACTED]@host/p",
		"client_secret=R7n2x4p)&grant_type=client_credentials":                            "client_secret=[REDACTED]&grant_type=client_credentials",
		"f(a) client_secret=R7n2x4p)":                                                     "f(a) client_secret=[REDACTED])",
		"api_key=Abc1234> next=1":                                                         "api_key=[REDACTED]> next=1",
		"Check **SECRET_KEY=F0obar!!**":                                                   "Check **SECRET_KEY=[REDACTED]!!**",
		"auth failed (api_key=gH5kY2L.)":                                                  "auth failed (api_key=[REDACTED].)",
		"**[pod logs](https://h/?sig=AbCdEf0123456789)**":                                 "**[pod logs](https://h/?sig=[REDACTED])**",
		"(see [docs](https://example.com) and token=abcd1234efgh)":                        "(see [docs](https://example.com) and token=[REDACTED])",
		`{"accept":"*/*","body":"client_secret=R7n2x4p*&grant_type=client_credentials"}`:  `{"accept":"*/*","body":"client_secret=[REDACTED]&grant_type=client_credentials"}`,
		"api_key=abc(def)":                                                                "api_key=[REDACTED]",
		"Read [logs](https://example.com/?api_key=abc(def)ghij12).":                       "Read [logs](https://example.com/?api_key=[REDACTED]).",
		"token=abcd1234efgh\u2028next":                                                    "token=[REDACTED]\u2028next",
		"token=abcd1234efgh\u00a0status=401":                                              "token=[REDACTED]\u00a0status=401",
		"token=Ab1+cd2/ ok":                                                               "token=[REDACTED] ok",
		"token=abcd1234efgh\vstatus=401":                                                  "token=[REDACTED]\vstatus=401",
		"token=abcd1234efgh\u0085status=401":                                              "token=[REDACTED]\u0085status=401",
		"token=abcd1234efgh[1]":                                                           "token=[REDACTED][1]",
		"AccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==[1]":                                  "AccountKey=[REDACTED][1]",
		"AccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\u00a0next":                           "AccountKey=[REDACTED]\u00a0next",
		"auth failed (SECRET_KEY=F0obar!!)":                                               "auth failed (SECRET_KEY=[REDACTED]!!)",
		"curl -H 'Accept: */*' -d 'client_secret=R7n2x4p*&grant_type=client_credentials'": "curl -H 'Accept: */*' -d 'client_secret=[REDACTED]&grant_type=client_credentials'",
		"kubectl create secret generic app --from-file=ca.crt --token=Q7neR3pL8xB2":       "kubectl create secret generic app --from-file=ca.crt --token=[REDACTED]",
		// A bare filename is a value: telling it from a key needs the command.
		"kubectl create secret generic ssh --from-file=private_key=id_ed25519": "kubectl create secret generic ssh --from-file=private_key=[REDACTED]",
		"SECRET_KEY=F0obar!!":                                                   "SECRET_KEY=[REDACTED]!!",
		"See **[logs](https://h/?sig=AbCdEf0123456789)**.":                      "See **[logs](https://h/?sig=[REDACTED])**.",
		"<code>SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==</code>":         "<code>SharedAccessKey=[REDACTED]</code>",
		"Did you rotate AccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==?":           "Did you rotate AccountKey=[REDACTED]?",
		"Rotate SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==!":              "Rotate SharedAccessKey=[REDACTED]!",
		"SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==...":                   "SharedAccessKey=[REDACTED]...",
		"\x1b[31mERROR SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\x1b[0m": "\x1b[31mERROR SharedAccessKey=[REDACTED]\x1b[0m",
	} {
		if got := RedactSecrets(in); got != want {
			t.Errorf("RedactSecrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Text that names a credential without holding one stays as it is.
func TestRedactSecretsKeyValueNearMisses(t *testing.T) {
	for _, in := range []string{
		// Settings and short placeholders.
		"token=none", "api_key=null", "token=abc1234", "auth failed (token=expired)", "auth failed (api_key=missing)", "auth failed (token=expired).", "Set **token=expired**.", "token=none|status=401|path=/auth", `{"msg":"x","detail":"auth failed (token=expired).","status":401}`, "<token=invalid>", "--set k8s.sa-token=abcdefgh123", "enableSecretKey=true",
		// Where the credential comes from.
		"api_key=STRIPE_API_KEY_VAR", "api_key=${STRIPE_API_KEY}", "api_key=$STRIPE_API_KEY",
		"secret_key=$(STRIPE_SECRET_KEY)", "Pass `--token=$SERVICE_TOKEN` to kubectl.",
		"kubectl create secret generic app --from-file=private_key=/etc/tls/tls.key",
		// Azure keys: the whole value is base64, and the name starts a word.
		"--serviceAccountKey=/var/run/secrets/gcp/sa.json", "AccountKey=/var/run/secrets/azure/storage.key",
		"SharedAccessKey=/var/run/secrets/azure/servicebus.key",
		"helm upgrade app chart --set gcp.serviceAccountKey=myServiceAccountKeyName",
		"kubectl create secret generic app --from-file=private_key=/private-key.pem",
		"kubectl create secret generic app --from-file=private_key=./certs/tls.key",
		"kubectl create secret generic ssh --from-file=private_key=/home/app/.ssh/id_rsa",
		"kubectl create secret generic app --from-file=private_key=certs/tls.key", "api_key=secrets/stripe-api-key", "helm upgrade app chart --set-file tls.private_key=certs/server.key",
		"kubectl create secret generic app --from-file=private_key=/run/secrets/tls", `{"msg":"auth:token=none:status=401:user=bob","n":1}`,
		`{"msg":"auth:token=:status=401:user=bob","n":1}`, "\x1b[31mERROR token=none\x1b[0m status=401",
		"ERROR token=\x1b[31mnone\x1b[0m status=401", "status=401 token=empty...", "Did you see [the error](https://h/?token=expired)?", "\x1b[36mtoken=none\x1b[0m", "<code>token=none</code>", "Set api_key=<your-api-key> in the config.", "Check *token=expired* in the logs.", "See **[logs](https://h/?token=expired)**.", "(see token=expired)", "token=disabled", "kubectl create secret generic app --from-file=private_key=/etc/letsencrypt/live/$DOMAIN/privkey.pem", "private_key=~deploy/.ssh/id_rsa", `level=error private_key=secrets/ error="is a directory"`, `level=error private_key=/etc/tls/ error="is a directory"`, "private_key=/etc/tls//", "env mapping: api_key=STRIPE__API_KEY", "kubectl create secret generic ssh --from-file=private_key=/home/jose\u0301/.ssh/id_ed25519", "kubectl create secret generic app --from-file=private_key=//tls.key", "kubectl create secret generic app --from-file=private_key=//run/secrets/tls.key", "kubectl create secret generic app --from-file=private_key=/etc/tls//server.key", "kubectl create secret generic ssh --from-file=private_key=/home/josé/.ssh/id_ed25519", `{"msg":"password = hunter2","status":401}`, `if password == "" {`, `if (password === "") {`, "ssh-add private_key=/home/alice@corp.example/.ssh/id_rsa", "kubectl create secret generic app --from-file=private_key=/etc/letsencrypt/live/${DOMAIN}/privkey.pem", "api_key=sk-$(cat /run/openai)", "api_key=sk-live-{{.Values.apiKey}}", "api_key=sk-${OPENAI_KEY}", "auth failed (token=expired)\u00a0status=401", "The request failed (token=expired)[[radar:evidence=0]].", "token=expired[1]", "**[the error](https://h/?token=expired)**", "auth failed (pod (default) token=expired)", "auth failed (api_key=REVOKED)", "api_key=????????", `{"msg":"token=!!!!!!!!","status":200}`, "(**token=expired**).", "([logs](https://h/?token=expired)).",
		"kubectl create secret generic app --from-file=private_key=certs/localhost+2-key.pem", "level=info msg=\"auth failed (token=expired)!\" status=401", `{"msg":"api_key=........","status":200}`,
		"kubectl create secret generic app --from-file=AccountKey=/var/run/secrets/azure/key",
		"kubectl create secret generic app --from-file=SharedAccessKey=/var/run/secrets/azure/key",
		"--set-file private_key=~/.ssh/id_ed25519", "api_key=/run/secrets/stripe_api_key",
		// Secret references, cursors and Helm paths.
		"--set ingress.tls.secret=app-tls-secret", "--set aws.credentials=aws-creds-secret",
		"--set timeline.postgres.secretKey=database-url", "next_page_token=abcdefgh12345",
		"next-page-token=abcdefgh12345", "GET /items?page-token=abcdefgh12345&limit=50",
		"--set k8s.sa.token=my-sa-token-secret",
		// sig outside a query string is a process signal.
		"level=info msg=\"shutting down\" sig=terminated", `{"msg":"shutting down","sig":"broken pipe"}`,
		// Not key=value: key: value, JSON keys, a blank after '='.
		"invalid_api_key: Incorrect API key provided", "invalid_token: signature verification failed",
		`{"api_key":"see the docs"}`, "client_secret= user=alice status=401",
		// JSON arrays and maps after a key.
		`{"args":["client_secret=",12345678,"prod"]}`, `{"a":"api_key=[12345678]"}`,
	} {
		if got := RedactSecrets(in); got != in {
			t.Errorf("RedactSecrets(%q) = %q, want unchanged", in, got)
		}
	}
}

// A key=value credential inside a JSON log line leaves the line valid and
// its other fields unchanged.
func TestRedactSecretsKeyValueKeepsJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"msg":"GET /x?access_token=ya29abcdef123456&state=x","status":200}`: `{"msg":"GET /x?access_token=[REDACTED]&state=x","status":200}`,
		`{"msg":"session_token=abcXYZ1234","status":401}`:                     `{"msg":"session_token=[REDACTED]","status":401}`,
		`{"args":["--client_secret=abcdefgh1234","--verbose"],"n":1}`:         `{"args":["--client_secret=[REDACTED]","--verbose"],"n":1}`,
		`{"msg":"auth: api_key=abcd1234efgh; retrying","attempt":2}`:          `{"msg":"auth: api_key=[REDACTED]; retrying","attempt":2}`,
		`{"msg":"auth: api_key=abcd1234efgh;user=bob","attempt":2}`:           `{"msg":"auth: api_key=[REDACTED];user=bob","attempt":2}`,
		`{"msg":"login\naccessToken=Q7neR3pL8xB2","n":1}`:                     `{"msg":"login\naccessToken=[REDACTED]","n":1}`,
		`{"msg":"login\raccessToken=Q7neR3pL8xB2","n":1}`:                     `{"msg":"login\raccessToken=[REDACTED]","n":1}`,
		`{"msg":"login\taccessToken=Q7neR3pL8xB2","n":1}`:                     `{"msg":"login\taccessToken=[REDACTED]","n":1}`,
		`{"msg":"config:\ntoken=Q7neR3pL8xB2","n":1}`:                         `{"msg":"config:\ntoken=[REDACTED]","n":1}`,
		`{"msg":"config:\r--token=Q7neR3pL8xB2","n":1}`:                       `{"msg":"config:\r--token=[REDACTED]","n":1}`,
		`{"msg":"config:\t-token=Q7neR3pL8xB2","n":1}`:                        `{"msg":"config:\t-token=[REDACTED]","n":1}`,
	} {
		got := RedactSecrets(in)
		if got != want || !json.Valid([]byte(got)) {
			t.Errorf("RedactSecrets(%s) = %s, want %s", in, got, want)
		}
		var before, after map[string]any
		_ = json.Unmarshal([]byte(in), &before)
		_ = json.Unmarshal([]byte(got), &after)
		for k, v := range before {
			switch v.(type) {
			case float64, bool, nil:
				if after[k] != v {
					t.Errorf("RedactSecrets(%s) changed field %q", in, k)
				}
			}
		}
	}
}

// Every credential name, in each spelling the pattern allows.
func TestRedactSecretsKeyValueEveryName(t *testing.T) {
	names := []string{"secret_key", "secret-key", "secret_access_key", "secretaccesskey", "api_key", "apikey", "api-key",
		"private_key", "privatekey", "private-key", "access_key", "accesskey", "access-key", "client_secret", "clientsecret", "client-secret"}
	for _, kind := range []string{"access", "session", "auth", "api", "bearer", "refresh", "id", "csrf", "xsrf", "security"} {
		names = append(names, kind+"_token", kind+"token", kind+"-token")
	}
	names = append(names, "token", "--token", "-token", "AWS_SECRET_KEY", "x.api_key")
	for _, name := range names {
		if got, want := RedactSecrets("a "+name+"=R7n2x4p8AbCd b"), "a "+name+"=[REDACTED] b"; got != want {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// An Azure key's '/' and '+' are base64's, unlike a mount path's.
func TestRedactKnownSecretsAzureAlphabet(t *testing.T) {
	for in, want := range map[string]string{
		"SharedAccessKey=Ab1/Cd2+Ef3/Gh4+Ij5/Kl6+Mn7/Op8+Qr9/St0+Uv0=":                "SharedAccessKey=[REDACTED]",
		"AccountKey=/b1Cd2+Ef3/Gh4+Ij5/Kl6+Mn7/Op8+Qr9/St0+Uv0Wx1Yz2==":               "AccountKey=[REDACTED]",
		"**SharedAccessKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==**":                        "**SharedAccessKey=[REDACTED]**",
		"AccountKey=${AZURE_STORAGE_ACCOUNT_KEY}":                                     "AccountKey=${AZURE_STORAGE_ACCOUNT_KEY}",
		"SharedAccessKey=abcdefghijklmnopqrstuvwxyz-1234":                             "SharedAccessKey=abcdefghijklmnopqrstuvwxyz-1234",
		"api_key=sk-92Wbxj3Mk7Ka6f8NmH4a_XquLyC5zBUw":                                 "api_key=[REDACTED]",
		"api_key=sk-92Wbxj3Mk7Ka6f8NmH4a-XquLyC5zBUw&x=1":                             "api_key=[REDACTED]&x=1",
		"see sk-92Wbxj3Mk7Ka6f8NmH4a and api_key=[REDACTED] in docs":                  "see [REDACTED] and api_key=[REDACTED] in docs",
		`{"msg":"GET /?api_key=Q7neR3pL8xB2\u0026sig=AbCdEf0123456789","status":200}`: `{"msg":"GET /?api_key=[REDACTED]\u0026sig=[REDACTED]","status":200}`,
		"AccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==(primary)":                        "AccountKey=[REDACTED](primary)",
		"SECRET_KEY=django-insecure-k3$w9!x@p2#q8&z":                                  "SECRET_KEY=[REDACTED]&z",
		"api_key=Ab1/Cd2$Ef3/Gh4":                                                     "api_key=[REDACTED]",
		// Bearer takes the rest of a credential another rule redacted the start of.
		"Authorization: Bearer shpat_" + "0123456789abcdef0123456789abcdef.Q7neR3pL8xB2": "Authorization: Bearer [REDACTED]",
		"Authorization: Bearer sk-Ab1xZq9Kp3Wm7Rt5Ab1xZq.Q7neR3pL8xB2":                   "Authorization: Bearer [REDACTED]",
		"Authorization: Bearer whsec_" + "Ab1xZq9Kp3Wm7Rt5Ab1x==extra_secret_tail":       "Authorization: Bearer [REDACTED]",
		"Authorization: Bearer v1.secret12345.sk-Ab1xZq9Kp3Wm7Rt5Ab1xZq":                 "Authorization: Bearer [REDACTED]",
		"use a Bearer token, then retry":                                                 "use a Bearer token, then retry",
		"Authorization: Bearer [REDACTED]":                                               "Authorization: Bearer [REDACTED]",
		// Named credentials inside JSON-encoded < and >.
		`{"msg":"\u003ctoken=Q7neR3pL8xB2\u003e"}`:   `{"msg":"\u003ctoken=[REDACTED]\u003e"}`,
		`{"msg":"\u003eapi_key=Q7neR3pL8xB2 retry"}`: `{"msg":"\u003eapi_key=[REDACTED] retry"}`,
		// A Kubernetes service name of a GitLab token's shape is a name.
		"GET http://glrt-runner-manager-production.default.svc.cluster.local/healthz": "GET http://glrt-runner-manager-production.default.svc.cluster.local/healthz",
		"Pod glpat-sync-worker-7f8b9c6d-xk2p started":                                 "Pod glpat-sync-worker-7f8b9c6d-xk2p started",
		"glpat-" + "Ab1xZq9Kp3Wm7Rt5Ab1x.01.0j0abc1":                                  "[REDACTED]",
		// After a literal backslash: a Windows path, \\ in JSON.
		`{"msg":"C:\\cache\\sk-ant-api03-Ab1xAb1xAb1xAb1xAb1xAb1x"}`: `{"msg":"C:\\cache\\[REDACTED]"}`,
		`C:\Users\app\sk_live_Ab1xAb1xAb1xAb1xAb1x`:                  `C:\Users\app\[REDACTED]`,
		// One starting with b, f, n, r, t or u stays: its '\' could start an escape.
		`{"msg":"C:\\x\\npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x"}`: `{"msg":"C:\\x\\npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x"}`,
		// Bearer keeps a key name before a [REDACTED].
		"Header was Bearer token=[REDACTED] on retry": "Header was Bearer token=[REDACTED] on retry",
		// Escapes and the marker are case-sensitive: \N is no line break.
		`C:\Ntoken=abcd1234efgh`:                          `C:\Ntoken=abcd1234efgh`,
		`C:\NAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==`: `C:\NAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==`,
		`{"msg":"foo\U0026sig=abcd1234efgh"}`:             `{"msg":"foo\U0026sig=abcd1234efgh"}`,
		`C:\Napi_key=abcd1234efgh`:                        `C:\Napi_key=abcd1234efgh`,
		"status: api_key=[redacted].":                     "status: api_key=[redacted].",
		// A relative path with a file extension names a file.
		"kubectl create secret generic app --from-file=private_key=certs/Client.key": "kubectl create secret generic app --from-file=private_key=certs/Client.key",
		"api_key=Ab1/Cd2Ef3Gh4": "api_key=[REDACTED]",
		// Never from inside a JSON escape.
		`{"msg":"line1\npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x","ok":true}`: `{"msg":"line1\npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x","ok":true}`,
		`{"msg":"line1\rk_live_Ab1xZq9Kp3Wm7Rt5Ab1x","ok":true}`:             `{"msg":"line1\rk_live_Ab1xZq9Kp3Wm7Rt5Ab1x","ok":true}`,
		`{"msg":"col1\token=abcd1234efgh","ok":true}`:                        `{"msg":"col1\token=abcd1234efgh","ok":true}`,
		`{"msg":"x npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x"}`:               `{"msg":"x [REDACTED]"}`,
		// After JSON-escaped color codes and <, >, &.
		`{"msg":"\u001b[31mapi_key=abcd1234efgh\u001b[0m","ok":true}`:                                              `{"msg":"\u001b[31mapi_key=[REDACTED]\u001b[0m","ok":true}`,
		`{"msg":"\u001b[31mglpat-Ab1xZq9Kp3Wm7Rt5Ab1x\u001b[0m","ok":true}`:                                        `{"msg":"\u001b[31m[REDACTED]\u001b[0m","ok":true}`,
		`{"msg":"\u001B[1;31mAccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==\u001b[0m","ok":true}`:                     `{"msg":"\u001B[1;31mAccountKey=[REDACTED]\u001b[0m","ok":true}`,
		`{"msg":"\u001b[31mtoken=abcd1234efgh"}`:                                                                   `{"msg":"\u001b[31mtoken=[REDACTED]"}`,
		`{"msg":"got \u003cglpat-Ab1xZq9Kp3Wm7Rt5Ab1x\u003e and a\u0026npm_Ab1xZq9Kp3Wm7Rt5Ab1xZq9Kp3Wm7Rt5Ab1x"}`: `{"msg":"got \u003c[REDACTED]\u003e and a\u0026[REDACTED]"}`,
		"auth [SharedAccessKey=Ab1/Cd2+Ef3/Gh4+Ij5/Kl6+] failed":                                                   "auth [SharedAccessKey=[REDACTED]] failed",
		"[AccountKey=QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==]":                                                            "[AccountKey=[REDACTED]]",
		"AccountKey=Ab1/Cd2+Ef3/Gh4+Ij5/Kl6+Mn7/Op8;EndpointSuffix=x":                                              "AccountKey=[REDACTED];EndpointSuffix=x",
		"AccountKey=/var/run/secrets/azure/key":                                                                    "AccountKey=/var/run/secrets/azure/key",
	} {
		if got := RedactKnownSecrets(in); got != want {
			t.Errorf("RedactKnownSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

// Many closing brackets cost one pass, and stay.
func TestRedactSecretsKeyValueManyClosers(t *testing.T) {
	closers := strings.Repeat(")", 1<<16)
	if got, want := RedactSecrets("token=ABCDEFGH"+closers), "token=[REDACTED]"+closers; got != want {
		t.Errorf("got %d bytes, want %d", len(got), len(want))
	}
}

// A link around a long URL keeps its ')'.
func TestRedactSecretsKeyValueLongLink(t *testing.T) {
	url := "https://b.s3.amazonaws.com/report.csv?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Date=20261217T120000Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host&response-content-disposition=" + strings.Repeat("attachment-", 30) + "&X-Amz-Signature="
	sig := strings.Repeat("0a1b2c3d", 8)
	if got, want := RedactSecrets("[download]("+url+sig+") to get it."), "[download]("+url+"[REDACTED]) to get it."; got != want {
		t.Errorf("long link: got %q", got)
	}
}

// Each provider rule with the JSON-escaped line-break start catches its
// token after \n, \r and \t, and GitHub tokens longer than 36 characters
// are caught whole. Tokens are built here so no token-shaped literal is
// committed.
func TestRedactSecretsProviderBoundaries(t *testing.T) {
	r := func(n int) string { return strings.Repeat("Ab1x", n/4+1)[:n] }
	tokens := map[string]string{
		"Anthropic":      "sk-ant-" + r(24),
		"OpenAI":         "sk-proj-" + r(24),
		"OpenAI service": "sk-svcacct-" + r(24),
		"OpenAI admin":   "sk-admin-" + r(24),
		"GitLab":         "glpat-" + r(20),
		"GitLab deploy":  "gldt-" + r(20),
		"GitLab runner":  "glrt-" + r(20),
		"GitLab trigger": "glptt-" + r(20),
		"Google":         "AIza" + r(35),
		"SendGrid":       "SG." + r(22) + "." + r(43),
		"npm":            "npm_" + r(36),
		"Slack":          "xoxb-" + r(16),
		"Slack app":      "xapp-" + r(16),
		"Stripe":         "sk_" + "live_" + r(20),
		"webhook":        "whsec_" + r(24),
		"JWT":            "eyJ" + r(10) + ".eyJ" + r(10) + "." + r(10),
		"GitHub PAT":     "ghp_" + r(36),
		"GitHub OAuth":   "gho_" + r(36),
		"GitHub app":     "ghs_" + r(36),
		"GitHub user":    "ghu_" + r(36),
		"GitHub refresh": "ghr_" + r(36),
	}
	for name, tok := range tokens {
		for _, esc := range []string{`\n`, `\r`, `\t`} {
			in := `{"msg":"x` + esc + tok + `","n":1}`
			if got, want := RedactKnownSecrets(in), `{"msg":"x`+esc+`[REDACTED]","n":1}`; got != want {
				t.Errorf("%s after %s: got %s", name, esc, got)
			}
		}
	}
	for name, tok := range tokens {
		for _, color := range []string{"\x1b[31m", "\x1b[1;31m", "\x1b[38:5:196m", "\x1b[38:2::255:0:0m"} {
			if got, want := RedactKnownSecrets(color+tok+"\x1b[0m"), color+"[REDACTED]\x1b[0m"; got != want {
				t.Errorf("%s after %q: got %q", name, color, got)
			}
		}
	}
	for _, label := range []string{"AccountKey=", "SharedAccessKey="} {
		for _, before := range []string{`\n`, `\r`, `\t`, "\x1b[31m", "\x1b[1;31m", "\x1b[38:5:196m"} {
			in := `{"msg":"x` + before + label + `QmFzZTY0VGVzdEtleVdpdGhCeXRlcw==","n":1}`
			if got, want := RedactKnownSecrets(in), `{"msg":"x`+before+label+`[REDACTED]","n":1}`; got != want {
				t.Errorf("%s after %q: got %q", label, before, got)
			}
		}
	}
	for _, prefix := range []string{"ghp_", "gho_", "ghs_", "ghu_", "ghr_"} {
		for _, n := range []int{36, 40} {
			if got := RedactSecrets("t " + prefix + r(n) + " ok"); got != "t [REDACTED] ok" {
				t.Errorf("%s with %d characters: got %q", prefix, n, got)
			}
		}
	}
}

// Many credentials on one long line cost the same per credential as a few.
func BenchmarkRedactSecretsOneLongLine(b *testing.B) {
	for _, n := range []int{512, 4096} {
		line := strings.Repeat(`"/data?api_key=abcd1234",`, n)
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.SetBytes(int64(len(line)))
			for i := 0; i < b.N; i++ {
				RedactSecrets(line)
			}
		})
	}
}
