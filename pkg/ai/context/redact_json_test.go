package context

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestRedactJSON(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"fields stay in their order", `{"z":1,"password":"hunter2","a":[true,null,1.50]}`, `{"z":1,"password":"[REDACTED]","a":[true,null,1.50]}`},
		{"nothing to hide", `{ "b": "<ok>", "a": 12345678901234567890 }`, `{ "b": "<ok>", "a": 12345678901234567890 }`},
		{"data of a Secret", `{"kind":"Secret","data":{"user":"YWRtaW4="}}`, `{"kind":"Secret","data":{"user":"[REDACTED]"}}`},
		{"text", `level=error password=hunter2`, `level=error password=[REDACTED]`},
		{"two documents", `{"password":"hunter2"} {"password":"hunter3"}`, `{"password":"[REDACTED]"} {"password":"[REDACTED]"}`},
		{"a field that only sounds secret", `{"hits":[{"matched":[{"token":"nginx"}]}],"token":"nginx-1"}`, `{"hits":[{"matched":[{"token":"nginx"}]}],"token":"[REDACTED]"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(RedactJSON([]byte(tc.in), "hits.matched.token")); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A pattern that the caller chose must not tell what a hidden value is, and a
// private key has several lines.
func TestLogsAreRedactedBeforeTheyAreFiltered(t *testing.T) {
	got, err := FilterLogsByPattern("start\nDB_PASSWORD=hunter2\n", "hunter2")
	if err != nil || len(got.Lines) != 0 || got.TotalLines != 2 {
		t.Errorf("the pattern matched a hidden value: %+v, %v", got, err)
	}
	body := strings.Repeat("MIIEpAIBAAKCAQEA7bq2VfRz", 2)
	key := "-----BEGIN RSA PRIVATE " + "KEY-----\n" + body + "\n" + body + "\n-----END RSA PRIVATE " + "KEY-----"
	for _, line := range FilterLogs("loading key\n" + key + "\ndone").Lines {
		if strings.Contains(line, "MIIEpAIB") {
			t.Errorf("a line of a private key came through: %s", line)
		}
	}
}

func TestRedactJSONOfADeepDocument(t *testing.T) {
	deep := `{"kind":"Secret","apiVersion":"v1","data":{"a":"aHVudGVyMg=="},"x":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`
	if got := string(RedactJSON([]byte(deep))); strings.Contains(got, "aHVudGVyMg") || !strings.HasPrefix(got, "{") {
		t.Errorf("%.200s", got)
	}
}

func TestRedactToolArgs(t *testing.T) {
	for in, want := range map[string]string{
		`{"kind":"App","patch":"[{\"op\":\"replace\",\"path\":\"/spec/password\",\"value\":\"hunter2\"},{\"op\":\"replace\",\"path\":\"/spec/replicas\",\"value\":3}]"}`: `{"kind":"App","patch":"[{\"op\":\"replace\",\"path\":\"/spec/password\",\"value\":\"[REDACTED]\"},{\"op\":\"replace\",\"path\":\"/spec/replicas\",\"value\":3}]"}`,
		`{"kind":"Pod","ns":"shop"}`: `{"kind":"Pod","ns":"shop"}`,
		`not json`:                   `not json`,
	} {
		if got := string(RedactToolArgs([]byte(in))); got != want {
			t.Errorf("%s\n%s", in, got)
		}
	}
}

func TestRedactToolArgsOfASecret(t *testing.T) {
	for _, patch := range []string{`{"data":{"foo":"aHVudGVyMg=="},"stringData":{"bar":"hunter2"},"type":"Opaque"}`, `[{"op":"add","path":"/data/foo","value":"aHVudGVyMg=="},{"op":"add","path":"/type","value":"Opaque"}]`} {
		raw, _ := json.Marshal(map[string]any{"kind": "Secret", "name": "db", "patch": patch})
		if got := string(RedactToolArgs(raw)); strings.Contains(got, "hunter2") || strings.Contains(got, "aHVud") || !strings.Contains(got, "Opaque") || !strings.Contains(got, "foo") {
			t.Error(got)
		}
	}
	const large = `{"kind":"App","patch":"[{\"op\":\"add\",\"path\":\"/spec/id\",\"value\":9007199254740993}]"}`
	if got := string(RedactToolArgs([]byte(large))); got != large {
		t.Error(got)
	}
}

// Logs for agents can have the timestamp of Kubernetes before every line.
func TestLogsWithTimestampsHaveNoSecrets(t *testing.T) {
	for _, log := range []string{
		"env:\n- name: DB_PASSWORD\n  value: hunter2xyz\nready",
		"password:\n  hunter2xyz\nready",
		"apiVersion: v1\ndata:\n  foo: aHVudGVyMnh5eg==\nkind: Secret\nready",
		"kind: Secret\ndata:\n  foo: aHVudGVyMnh5eg==\nready",
		"\x1b[36mpassword=\x1b[0mhunter2xyz\nready",
	} {
		for _, timestamp := range []string{"", "2026-01-01T00:00:00.123456789Z "} {
			raw := timestamp + strings.ReplaceAll(log, "\n", "\n"+timestamp) + "\n"
			got, err := FilterLogsByPattern(raw, ".")
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(got.Lines, "\n")
			if strings.Contains(all, "hunter2") || strings.Contains(all, "aHVud") || !strings.HasSuffix(all, timestamp+"ready") {
				t.Errorf("%q", all)
			}
		}
	}
}

func TestNamesOfSecretKeysStay(t *testing.T) {
	external := map[string]any{"kind": "ExternalSecret", "spec": map[string]any{"data": []any{map[string]any{"secretKey": "database-url", "remoteRef": map[string]any{"key": "prod/db"}}}}}
	kagent := map[string]any{"kind": "ModelConfig", "spec": map[string]any{"apiKeySecret": "openai", "apiKeySecretKey": "api-key"}}
	for _, obj := range []map[string]any{external, kagent} {
		RedactInlineSecrets(obj)
		raw, _ := json.Marshal(obj)
		if got := string(RedactJSON(raw)); strings.Contains(got, "REDACTED") {
			t.Error(got)
		}
	}
	inline := map[string]any{"secretKey": "hunter2"}
	RedactInlineSecrets(inline)
	if inline["secretKey"] != HiddenValue {
		t.Error(inline)
	}
}

func TestRedactJSONWithAFieldTwice(t *testing.T) {
	for _, in := range []string{`{"msg":"postgres://app:hunter2@db/shop","msg":"ok"}`, `{"password":"hunter2","password":""}`, `[{"a":{"token":"hunter2","token":"","b":"x:y"}}]`} {
		if got := string(RedactJSON([]byte(in))); strings.Contains(got, "hunter2") || !json.Valid([]byte(got)) {
			t.Error(got)
		}
	}
}

func TestRedactObjectInAList(t *testing.T) {
	list := map[string]any{"kind": "List", "items": []any{
		map[string]any{"apiVersion": "traefik.io/v1alpha1", "kind": "Middleware", "spec": map[string]any{"basicAuth": map[string]any{"users": []any{"admin:hunter2"}}}},
		map[string]any{"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": "Fake", "spec": map[string]any{"data": map[string]any{"connection": "hunter2"}}},
		map[string]any{"kind": "ExposedSecretReport", "report": map[string]any{"secrets": []any{map[string]any{"match": "hunter2", "ruleID": "x"}}}},
	}}
	RedactObject(list)
	if raw, _ := json.Marshal(list); strings.Contains(string(raw), "hunter2") || !strings.Contains(string(raw), "ruleID") {
		t.Errorf("%s", raw)
	}
	args := []byte(`{"kind":"App","patch":"[{\"op\":\"replace\",\"path\":\"/spec/passwords/0\",\"value\":\"hunter2\"}]"}`)
	if got := string(RedactToolArgs(args)); strings.Contains(got, "hunter2") {
		t.Error(got)
	}
}

func TestCommitHashAfterItsName(t *testing.T) {
	const line = "synced gitCommit=0123456789abcdef0123456789abcdef01234567 targetRevision=0123456789abcdef0123456789abcdef01234567"
	if got := RedactSecrets(line); got != line {
		t.Error(got)
	}
}

func TestSecretWithALongValueInATimestampedLog(t *testing.T) {
	log := "apiVersion: v1\ndata:\n  db-pass: aHVudGVyMnh5eg==\n  config: |\n    line1\n    line2\nkind: Secret\nERROR apply failed"
	log = "2026-01-01T00:00:00.123456789Z " + strings.ReplaceAll(log, "\n", "\n2026-01-01T00:00:00.123456789Z ")
	got := redactLog(log)
	for _, secret := range []string{"aHVud", "line1", "line2"} {
		if strings.Contains(got, secret) {
			t.Errorf("%s in\n%s", secret, got)
		}
	}
	if !strings.HasSuffix(got, "kind: Secret\n2026-01-01T00:00:00.123456789Z ERROR apply failed") || strings.Count(got, "\n") != strings.Count(log, "\n") {
		t.Error(got)
	}
}

func TestPatchOfAnAnnotationWithAPrefix(t *testing.T) {
	args := []byte(`{"kind":"ConfigMap","patch":"[{\"op\":\"add\",\"path\":\"/metadata/annotations/example.com~1token\",\"value\":\"hunter2\"}]"}`)
	if got := string(RedactToolArgs(args)); strings.Contains(got, "hunter2") {
		t.Error(got)
	}
}

func TestPatchOfAWholeSecretOrAVariable(t *testing.T) {
	for _, args := range []string{
		`{"kind":"secret","patch":"[{\"op\":\"replace\",\"path\":\"\",\"value\":{\"data\":{\"a\":\"aHVudGVy\"}}}]"}`,
		`{"kind":"Deployment","patch":"[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/env/0/value\",\"value\":\"aHVudGVy\"}]"}`,
	} {
		if got := string(RedactToolArgs([]byte(args))); strings.Contains(got, "aHVud") || !strings.Contains(got, "replace") {
			t.Error(got)
		}
	}
}

func TestPasswordHashesUnderOrdinaryNames(t *testing.T) {
	hash := "$apr1$" + "3B8oEA5Q" + "$" + "GWHBxkzUcV8mXuR2nq/e.1"
	values := map[string]any{"ingress": map[string]any{"basicAuth": "admin:" + hash}, "adminHash": hash, "args": []any{"--basic-auth=admin:" + hash}}
	RedactHelmValues(values)
	spec := map[string]any{"staticPasswords": []any{map[string]any{"hash": hash}}, "labels": map[string]any{"basicauth.users": "admin:" + hash}}
	RedactInlineSecrets(spec)
	raw, _ := json.Marshal([]any{values, spec, RedactSecrets("ERROR auth failed, entry admin:" + hash)})
	if strings.Contains(string(raw), "GWHB") {
		t.Errorf("%s", raw)
	}
}

func TestRedactLinesKeepsEachLineInItsPlace(t *testing.T) {
	secret := []string{"apiVersion: v1", "data:", "  cert: |", "    aHVudGVyMnh5eg==", "    b3JjaGFyZDQyNDI=", "  key: cm9zZTQyNDJyb3Nl", "kind: Secret"}
	lines := slices.Concat(secret, []string{"---", "ERROR apply failed", "---"}, secret, []string{"done"})
	got := RedactLines(lines)
	if len(got) != len(lines) {
		t.Fatalf("%d lines, want %d:\n%s", len(got), len(lines), strings.Join(got, "\n"))
	}
	for i, line := range lines {
		ordinary := !strings.Contains(line, "    ") && !strings.Contains(line, "key:")
		if ordinary && got[i] != line || !ordinary && strings.Contains(got[i], strings.TrimSpace(line)) {
			t.Errorf("line %d is %q, was %q", i, got[i], line)
		}
	}
}

func TestJSONLogLines(t *testing.T) {
	for _, line := range []string{
		`{"level":"error","args":["redis-cli","-a","hunter2","PING"]}`,
		`{"level":"error","value":"hunter2","name":"DB_PASSWORD"}`,
		`{"level":"error","passwords":{"alice":"hunter2"}}`,
	} {
		log := "2026-11-08T03:46:34Z ready\n2026-11-08T03:46:35Z " + line + "\n"
		got, err := FilterLogsByPattern(log, "level")
		if err != nil || len(got.Lines) != 1 || strings.Contains(got.Lines[0], "hunter2") || !strings.Contains(got.Lines[0], `{"level":"error",`) {
			t.Errorf("%v %v", got.Lines, err)
		}
		if got := RedactLines([]string{"ready", line}); strings.Contains(got[1], "hunter2") {
			t.Error(got)
		}
	}
	const harmless = `{ "level":"info", "msg":"GET /healthz", "args":["serve","-a","0.0.0.0"], "n": 1.50 }`
	if got := RedactJSONLine(harmless); got != harmless {
		t.Error(got)
	}
}

func TestObjectsInHelmValues(t *testing.T) {
	server := func() any {
		return map[string]any{
			"apiVersion": "api.kagent.dev/v1alpha3", "kind": "RemoteMCPServer", "metadata": map[string]any{"name": "tools"},
			"spec": map[string]any{"url": "https://tools.example.com", "headersFrom": []any{map[string]any{"name": "X-Custom", "value": "opensesame-1"}}},
		}
	}
	release := func() any {
		return map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
			"spec": map[string]any{"values": map[string]any{"extraObjects": []any{server()}}}}
	}
	for name, values := range map[string]map[string]any{
		"in a list":                  {"extraObjects": []any{server()}},
		"in a List":                  {"extra": map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{server()}}},
		"in items without a version": {"extra": map[string]any{"kind": "List", "items": []any{server()}}},
		"in a HelmRelease":           {"extra": release()},
		"in a HelmRelease in a List": {"extra": map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{release()}}},
	} {
		RedactHelmValues(values)
		got, _ := json.Marshal(values)
		if strings.Contains(string(got), "opensesame") || !strings.Contains(string(got), "X-Custom") || !strings.Contains(string(got), "tools.example.com") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestChartInAListInHelmValuesIsCountedOnce(t *testing.T) {
	values := map[string]any{"extra": map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{map[string]any{
		"apiVersion": "helm.cattle.io/v1", "kind": "HelmChart", "spec": map[string]any{"valuesContent": "a: 1\nb: 2\nc: hunter2\n"},
	}}}}
	RedactHelmValues(values)
	if got, _ := json.Marshal(values); !strings.Contains(string(got), "[3 lines omitted]") {
		t.Errorf("%s", got)
	}
}
