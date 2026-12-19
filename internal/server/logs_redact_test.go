package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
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
