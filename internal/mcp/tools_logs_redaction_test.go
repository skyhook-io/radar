package mcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestGetPodLogsHidesPasswordOnTheNextLine(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "starting\npassword:\nhunter2\nready\n")
	}))
	t.Cleanup(api.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(previous) })
	result, _, err := handleGetPodLogs(context.Background(), nil, podLogsInput{Namespace: "shop", Name: "api", Container: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if got := extractText(t, result); strings.Contains(got, "hunter2") || !strings.Contains(got, "ready") {
		t.Fatalf("got %s", got)
	}
}
