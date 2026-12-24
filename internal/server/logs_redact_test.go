package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/substrate"
	model "github.com/skyhook-io/radar/pkg/substrate"
)

func TestLogRoutesHideSecrets(t *testing.T) {
	previous := k8s.SetTestClient(logAPIServer(t, http.StatusOK, "text/plain", "2026-01-02T03:04:05Z ready DB_PASSWORD=hunter2 port=5432\n"))
	defer k8s.SetTestClient(previous)
	read := func(path string) string {
		if strings.Contains(path, "/stream") {
			return readSSEFor(t, path, 2*time.Second)
		}
		resp, err := http.Get(testServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, path := range []string{
		"/api/pods/default/nginx-abc-xyz/logs?container=nginx",
		"/api/pods/default/nginx-abc-xyz/logs/stream?container=nginx",
		"/api/workloads/deployments/default/nginx/logs",
		"/api/workloads/deployments/default/nginx/logs/stream",
	} {
		if body := read(path); strings.Contains(body, "hunter2") || !strings.Contains(body, "DB_PASSWORD=[REDACTED] port=5432") {
			t.Errorf("%s: %s", path, body)
		}
	}
}

func TestCNPGLogsHideSecrets(t *testing.T) {
	seedCNPGLogCluster(t, "pgredact")
	previous := k8s.SetTestClient(logAPIServer(t, http.StatusOK, "text/plain", "2026-01-02T03:04:05Z ready DB_PASSWORD=hunter2 port=5432\n"))
	defer k8s.SetTestClient(previous)
	for _, body := range []string{
		func() string { _, _, body := getCNPGLogs(t, "/api/cnpg/clusters/pgredact/pg-orders/logs"); return body }(),
		readSSEFor(t, "/api/cnpg/clusters/pgredact/pg-orders/logs/stream", 2*time.Second),
	} {
		if strings.Contains(body, "hunter2") || !strings.Contains(body, "DB_PASSWORD=[REDACTED] port=5432") {
			t.Error(body)
		}
	}
}

// The logs that are not read through a Pod's log route.
func TestOtherLogsHideSecrets(t *testing.T) {
	velero, err := decodeVeleroLog(strings.NewReader("time=\"2026-01-02T03:04:05Z\" level=error msg=\"cannot reach postgres://app:hunter2@db/shop\"\n"), map[string]bool{"error": true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	filter, err := substrate.NewLogFilter(substrate.Ref{Atespace: "research", Name: "lit"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	actor, _, _, _, err := filterSubstrateLog(strings.NewReader(`2026-01-02T03:04:05Z {"message":"cannot reach postgres://app:hunter2@db/shop","labels":{"ate.atespace":"research","ate.actor.name":"lit","ate.actor.container.name":"agent"}}`+"\n"), filter, 10)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	(&Server{}).writeRedactedJSON(rec, map[string]any{"env": []any{map[string]string{"name": "DB_PASSWORD", "value": "hunter2"}}, "note": "cannot reach postgres://app:hunter2@db/shop"})
	for name, got := range map[string]any{"velero": velero, "substrate": actor, "AI route": rec.Body.String()} {
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), "hunter2") || !strings.Contains(string(raw), "cannot reach postgres://app:[REDACTED]@db/shop") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

func TestRedactedListsKeepTheirItems(t *testing.T) {
	for _, tc := range []struct {
		data any
		want string
	}{
		{[]any{map[string]string{"password": "hunter2"}, map[string]string{"name": "b"}}, `[{"password":"[REDACTED]"},{"name":"b"}]`},
		{[]any{}, `[]`},
		{[]any(nil), `[]`},
		{[]string(nil), `[]`},
		{map[string]any{"hits": []any{map[string]any{"token": "x"}}}, `{"hits":[{"token":"x"}]}`},
	} {
		rec := httptest.NewRecorder()
		(&Server{}).writeRedactedJSON(rec, tc.data, "hits.token")
		if got := strings.TrimSpace(rec.Body.String()); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
}

func TestKeyInTheMixedLogOfSeveralActors(t *testing.T) {
	line := func(actor, message string) string {
		return `2026-01-02T03:04:05Z {"message":"` + message + `","labels":{"ate.atespace":"research","ate.actor.name":"` + actor + `","ate.actor.container.name":"agent"}}` + "\n"
	}
	log := line("lit", "-----BEGIN RSA PRIVATE "+"KEY-----") + line("other", "GET /health 200") +
		line("lit", strings.Repeat("MIIEpAIBAAKCAQEA", 4)) + line("other", "GET /health 200") + line("lit", "k3J9x8M2vQ==") +
		line("lit", "-----END RSA PRIVATE "+"KEY-----") + line("lit", "ready")
	got, _, _, matched, err := filterSubstrateLog(strings.NewReader(log), model.LogFilter{Target: model.Ref{Atespace: "research", Name: "lit"}}, 100)
	raw, _ := json.Marshal(got)
	if err != nil || matched != 5 || len(got) != 5 || strings.Contains(string(raw), "MIIE") || strings.Contains(string(raw), "k3J9") || got[4].Message != "ready" {
		t.Errorf("%d matched, %v: %s", matched, err, raw)
	}
}
