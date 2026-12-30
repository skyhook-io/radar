package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
	"github.com/skyhook-io/radar/pkg/redaction"
)

// Tools that know nothing about secrets return one in every way there is.
func TestEveryResultIsRedacted(t *testing.T) {
	const secret = "hunter2-swordfish"
	ctx := context.Background()
	server := newServer(true, true, "")
	confirm, err := issueMutationConfirmation(ctx, "delete", "apps/v1/Deployment/shop/cart")
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]any{
		"confirm": confirm, "overlay": map[string]any{"key": "argocd/Application/checkout-v2-pr-123"}, "continue": "eyJ2IjoibWV0YS5rOHMuaW8vdjEiLCJydiI6MTIzNDU2fQ",
		"uid": "0e8f5a52-1c8b-4f0c-9a0e-0f6c4f6f5f11", "image": "nginx@sha256:" + strings.Repeat("0123456789abcdef", 4),
		"hits":       []any{map[string]any{"matched": []any{map[string]any{"token": "payments", "site": "name"}}}},
		"secretRefs": []any{map[string]any{"kind": "Secret", "name": "db-credentials"}},
	}
	results := map[string]func() (*mcpsdk.CallToolResult, error){
		"secret_object": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(map[string]any{"kind": "Secret", "data": map[string]any{"user": secret}})
			return r, err
		},
		"config_map": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(map[string]any{"kind": "ConfigMap", "data": map[string]any{"app.ini": "[db]\npassword = " + secret + "\n"}})
			return r, err
		},
		"args": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(map[string]any{"args": []string{"--user", "app", "--password", secret}})
			return r, err
		},
		"message": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(map[string]any{"message": "dial postgres://app:" + secret + "@db:5432/shop: refused"})
			return r, err
		},
		"exec": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(map[string]any{"stdout": "HOME=/root\nDB_PASSWORD=" + secret + "\n"})
			return r, err
		},
		"structured": func() (*mcpsdk.CallToolResult, error) {
			return &mcpsdk.CallToolResult{StructuredContent: map[string]any{"password": secret}}, nil
		},
		"failure": func() (*mcpsdk.CallToolResult, error) { return nil, errors.New("login failed: password=" + secret) },
		"search": func() (*mcpsdk.CallToolResult, error) {
			r, _, err := toJSONResult(kept)
			return r, err
		},
	}
	for name, result := range results {
		server.AddTool(&mcpsdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			r, err := result()
			if err != nil {
				r = &mcpsdk.CallToolResult{}
				r.SetError(err)
			}
			return r, nil
		})
	}
	server.AddResource(&mcpsdk.Resource{Name: "test", URI: "test://one"}, func(context.Context, *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
		return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{URI: "test://one", Text: `{"password":"` + secret + `"}`}}}, nil
	})

	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); _ = ss.Wait() })

	for name := range results {
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, _ := json.Marshal(res)
		if name == "search" {
			want, _ := json.Marshal(kept)
			if text := res.Content[0].(*mcpsdk.TextContent).Text; text != string(want) {
				t.Errorf("changed what holds no secret:\ngot  %s\nwant %s", text, want)
			}
			continue
		}
		if strings.Contains(string(got), secret) || !strings.Contains(string(got), "[REDACTED]") {
			t.Errorf("%s: %s", name, got)
		}
	}
	res, err := cs.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "test://one"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Contents[0].Text != `{"password":"[REDACTED]"}` {
		t.Errorf("resource: %s", res.Contents[0].Text)
	}
}

func TestHiddenValuesAreNotWrittenBack(t *testing.T) {
	_, _, applyErr := handleApplyResource(context.Background(), nil, applyResourceInput{YAML: "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata:\n  password: '[REDACTED]'\n"})
	_, _, patchErr := handlePatchResource(context.Background(), nil, patchResourceInput{Kind: "ConfigMap", Name: "a", Namespace: "b", Patch: `{"data":{"password":"[REDACTED]"}}`})
	for tool, err := range map[string]error{"apply_resource": applyErr, "patch_resource": patchErr} {
		if err == nil || !strings.Contains(err.Error(), "would destroy that value") {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

func TestPreviewDoesNotShowHiddenValues(t *testing.T) {
	deployment := func(password, host string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "spec": map[string]any{"env": []any{
			map[string]any{"name": "DB_PASSWORD", "value": password}, map[string]any{"name": "DB_HOST", "value": host},
		}}}}
	}
	got, _ := json.Marshal(beforeAfterPreviewDiff(deployment("hunter2", "db-a"), deployment("hunter3", "db-b")))
	if strings.Contains(string(got), "hunter") || !strings.Contains(string(got), "db-a") || !strings.Contains(string(got), "/spec/env/0/value") {
		t.Errorf("%s", got)
	}
}

func TestPreviewDoesNotShowNumericPasswords(t *testing.T) {
	release := func(password int64) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"kind": "HelmRelease", "spec": map[string]any{"values": map[string]any{"password": password, "replicas": password / 100000}}}}
	}
	got, _ := json.Marshal(beforeAfterPreviewDiff(release(123456), release(654321)))
	if strings.Contains(string(got), "123456") || strings.Contains(string(got), "654321") || !strings.Contains(string(got), `"after":6`) {
		t.Errorf("%s", got)
	}
}

func TestCutOutputHasNoHalfSecrets(t *testing.T) {
	const url = "postgres://app:hunter2@db/shop"
	x := strings.Repeat("x", 300)
	for name, out := range map[string]string{
		"tail":             x + " " + url + " " + strings.Repeat("y", 70) + "\nlast line\n",
		"tail of one line": x + " " + url + " " + strings.Repeat("y", 20) + " last line\n",
		"head":             "first line\n" + strings.Repeat("y", 60) + " " + url + " " + x + "\nlast line\n",
		"head of one line": "first line " + strings.Repeat("y", 50) + " " + url + " " + x + " last line\n",
		"key":              x + "\n-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("hunter2hunter2\n", 30) + "-----END PRIVATE KEY-----\nlast line\n",
		"tail of one word": x + "\n" + url + strings.Repeat("y", 60) + ",last line\n",
	} {
		for limit := 120; limit < 260; limit++ {
			b := &cappedBuffer{limit: limit}
			_, _ = b.Write([]byte(out))
			result := map[string]any{}
			addTruncation(result, "stdout", b)
			cut := result["stdout"].(string)
			got := redaction.RedactKnownSecrets(cut)
			if strings.Contains(got, "hunter") || !strings.HasSuffix(got, "last line\n") || len(cut) > limit {
				t.Fatalf("%s, %d bytes: %q", name, limit, got)
			}
		}
	}
}

func TestCutOutputKeepsLongLines(t *testing.T) {
	const limit = 4096
	for name, out := range map[string]string{
		"short line, then one long line": "start\n" + strings.Repeat("{},", 40000) + "\n200\n",
		"one line without spaces":        strings.Repeat("ab", 60000),
	} {
		b := &cappedBuffer{limit: limit}
		_, _ = b.Write([]byte(out))
		result := map[string]any{}
		addTruncation(result, "stdout", b)
		if got := len(result["stdout"].(string)); got > limit || got < limit-10 {
			t.Errorf("%s: %d of %d bytes are left", name, got, limit)
		}
	}
}

func TestEveryWithheldMarkIsRefused(t *testing.T) {
	for _, mark := range []string{"[REDACTED]", "[REDACTED script]", "[REDACTED-changed]", "[redacted: may hold a credential]", "[omitted]", "[values omitted]", "[12 lines omitted]", "[42 bytes omitted]", "[3 top-level keys omitted]", "[chart archive omitted]", "(value hidden)", `{"note":"(set)"}`, "note: (set)", "abc\n…[truncated by radar: value is 90000 bytes, showing first 4096]"} {
		if refuseHiddenValues("yaml", "a: b\nc: "+mark) == nil {
			t.Errorf("%s was accepted", mark)
		}
	}
	for _, ok := range []string{"args: [--omit]", "data: {a: '[1,2]'}", "items: [omitted-field]", "# the rest is omitted"} {
		if err := refuseHiddenValues("yaml", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

func TestPreviewHidesCredentialsOfCustomResources(t *testing.T) {
	server := func(value string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kagent.dev/v1alpha3", "kind": "RemoteMCPServer", "spec": map[string]any{
			"url": "https://mcp.example.com", "headersFrom": []any{map[string]any{"name": "X-Custom", "value": value}}}}}
	}
	for _, group := range []string{"api.kagent.dev/v1alpha3"} {
		before, after := server("opensesame-1"), server("opensesame-2")
		before.SetAPIVersion(group)
		after.SetAPIVersion(group)
		got, _ := json.Marshal(beforeAfterPreviewDiff(before, after))
		if strings.Contains(string(got), "opensesame") || !strings.Contains(string(got), "headersFrom") {
			t.Errorf("%s", got)
		}
	}
}

func TestCutMessagesHaveNoHalfSecrets(t *testing.T) {
	for pad := range 320 {
		message := strings.Repeat("x", pad) + " postgres://app:hunter2-swordfish@db.shop.svc/shop refused the connection" + strings.Repeat(" y", 200)
		for name, got := range map[string]string{
			"crash log line": truncateCrashLogLine(message, 300),
			"crash excerpt":  radarlogs.CrashExcerpt(message, 300),
			"ellipsis":       truncateWithEllipsis(message, 160),
			"probe":          k8s.Truncate(message, 300),
		} {
			if strings.Contains(got, "hunter") {
				t.Fatalf("%s at %d: %q", name, pad, got)
			}
		}
	}
}

func TestRedactionDoesNotExceedTheOutputLimit(t *testing.T) {
	const limit = 4096
	b := &cappedBuffer{limit: limit}
	_, _ = b.Write([]byte(strings.Repeat("pwd=a1b2c3 ", (limit-5)/11)))
	result := map[string]any{}
	addTruncation(result, "stdout", b)
	if got := result["stdout"].(string); len(redaction.RedactKnownSecrets(got)) > limit || result["stdoutTruncated"] != true || !strings.Contains(got, "[REDACTED]") {
		t.Errorf("%d bytes, truncated %v: %.80s", len(got), result["stdoutTruncated"], got)
	}
}

func TestOmittedOutputKeepsWhatIsNextToAKey(t *testing.T) {
	const limit = 64 * 1024
	line := strings.Repeat("MIIEpAIBAAKCAQEA7bq2VfRz", 2) + "ab+/\n"
	key := "-----BEGIN RSA PRIVATE " + "KEY-----\n" + strings.Repeat(line, 60) + "-----END RSA PRIVATE " + "KEY-----\n"
	url := "postgres://app:hunter2@db/shop "
	for shift := range 60 {
		b := &cappedBuffer{limit: limit}
		_, _ = b.Write([]byte("started\n" + strings.Repeat(key, 9) + strings.Repeat("x", shift) + strings.Repeat(url, 4000) + "\n" + strings.Repeat(key, 9) + strings.Repeat("crash: cannot open /data\n", 250)))
		result := map[string]any{}
		addTruncation(result, "stdout", b)
		got := result["stdout"].(string)
		if strings.Contains(got, "hunter") || strings.Contains(got, "MIIE") || strings.Contains(got, "7bq2") {
			t.Fatalf("shift %d shows a part of a secret", shift)
		}
		if !strings.HasPrefix(got, "started\n[REDACTED]") || strings.Count(got, "crash: cannot open /data\n") != 250 {
			t.Fatalf("shift %d lost output: %d bytes, %d lines", shift, len(got), strings.Count(got, "crash:"))
		}
	}
}

func TestLongOutputWithASecretIsWithheld(t *testing.T) {
	value := "  k: " + strings.Repeat("aHVudGVyMnh5eg", 3) + "\n"
	run := func(output string) string {
		b := &cappedBuffer{limit: execOutputCap}
		_, _ = b.Write([]byte(output))
		result := map[string]any{}
		addTruncation(result, "stdout", b)
		return result["stdout"].(string)
	}
	long := strings.Repeat(value, 4000)
	for _, output := range []string{
		"apiVersion: v1\ndata:\n" + long + "kind: Secret\n",
		"apiVersion: v1\nkind: Secret\ndata:\n" + long,
		"apiVersion: v1\ndata:\n" + long[:45<<10] + "kind: Secret\nmetadata:\n" + long[:45<<10],
		`{"apiVersion":"v1","kind":"Secret","data":{"a":"` + strings.ReplaceAll(long, "\n", "") + `"}}`,
	} {
		if got := run(output); strings.Contains(got, "aHVud") || hiddenMark(got) == "" {
			t.Errorf("%.200q", got)
		}
	}
	if got := run(`{"nodes":[{"kind":"Secret","name":"db"}]}` + strings.Repeat("plain text\n", 10000)); !strings.Contains(got, "plain text") {
		t.Errorf("%.200q", got)
	}
	if hiddenMark("a\n[... output omitted ...]\nb") == "" {
		t.Error("cut output can be written back")
	}
}

func TestSecretSeenAcrossWrites(t *testing.T) {
	const output = "apiVersion: v1\ndata:\n  a: aHVud\nkind: Secret\nmetadata: {}\n"
	for size := 1; size <= len(output); size++ {
		var seen secretSeen
		for rest := []byte(output); len(rest) > 0; rest = rest[min(size, len(rest)):] {
			seen.look(rest[:min(size, len(rest))])
		}
		if !seen.kind || !seen.data {
			t.Errorf("in pieces of %d: %v", size, seen)
		}
	}
}

func TestLongListOfSecretsIsWithheld(t *testing.T) {
	item := `        {
            "metadata": {"name": "app"},
            "data": {
                "app.properties": "aHVudGVyMnh5eg=="
            }
        },
`
	b := &cappedBuffer{limit: execOutputCap}
	_, _ = b.Write([]byte("{\n    \"kind\": \"SecretList\",\n    \"items\": [\n" + strings.Repeat(item, 1000)))
	result := map[string]any{}
	addTruncation(result, "stdout", b)
	if got := result["stdout"].(string); strings.Contains(got, "aHVu") || !strings.Contains(got, "withheld") {
		t.Errorf("%.200s", got)
	}
}

func TestSecretsAtTheEdgesOfWhatIsKept(t *testing.T) {
	const limit = 4096
	key := "-----BEGIN PRIVATE " + "KEY-----\n" + strings.Repeat("hunter2hunter2hunter2\n", 60) + "-----END PRIVATE " + "KEY-----\n"
	kept := (&cappedBuffer{limit: limit}).half()
	for _, secret := range []string{"postgres://app:hunter2hunter2@db/shop", key} {
		for _, edge := range []int{limit / 2, kept} {
			for before := -20; before < len(secret)+20; before += max(1, len(secret)/60) {
				start := strings.Repeat("a line\n", (edge-before)/7) + secret
				end := secret + strings.Repeat("a line\n", (edge-before)/7)
				b := &cappedBuffer{limit: limit}
				_, _ = b.Write([]byte(start + strings.Repeat("a line\n", 10000) + end))
				result := map[string]any{}
				addTruncation(result, "stdout", b)
				if got := result["stdout"].(string); strings.Contains(got, "hunter") || len(got) > limit || !strings.HasSuffix(got, "a line\n") {
					t.Fatalf("%.20s, %d before the edge at %d: %d bytes", secret, before, edge, len(got))
				}
			}
		}
	}
}
