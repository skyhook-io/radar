package helm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// A hook pod whose container the node has already removed answers with the
// kubelet's notice. It is evidence that the logs are gone, not a log line.
func TestFetchHookLogReportsLogsUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("unable to retrieve container logs for containerd://6e2396b58f81ea5e"))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := fetchHookLog(context.Background(), client, "apps", "migrate-abc", "migrate", false)
	if !ok || got.Error != k8score.ErrLogsUnavailable.Error() || len(got.Lines) != 0 {
		t.Fatalf("got %+v, %v", got, ok)
	}
}

func TestFetchHookLogPreservesApplicationWatcherError(t *testing.T) {
	const applicationLog = "failed to create fsnotify watcher: too many open files"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(applicationLog + "\n"))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := fetchHookLog(context.Background(), client, "apps", "migrate-abc", "migrate", false)
	if !ok || got.Error != "" || len(got.Lines) != 1 || got.Lines[0] != applicationLog {
		t.Fatalf("application output changed: %+v, %v", got, ok)
	}
}

func TestFetchHookLogSaysThatALineIsTooLong(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("error ", 25<<10) + "\n"))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := fetchHookLog(context.Background(), client, "apps", "migrate-abc", "migrate", false); !ok || !strings.Contains(got.Error, "longer than 128 KiB") {
		t.Fatalf("got %+v, %v", got, ok)
	}
}

func TestFetchHookLogPreservesTrailingTail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("WARN deprecated migration flag\nINFO payload={\"args\":[\"redis-cli\",\"-a\",\"hunter2\",\"PING\"]} duration=5ms\nKilled\n"))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := fetchHookLog(context.Background(), client, "apps", "migrate-abc", "migrate", false)
	if !ok || got.Error != "" {
		t.Fatalf("got %+v, %v", got, ok)
	}
	if len(got.Lines) != 1 || !strings.Contains(got.Lines[0], "WARN deprecated") {
		t.Fatalf("expected WARN in Lines, got %#v", got.Lines)
	}
	if len(got.Tail) != 2 || got.Tail[1] != "Killed" {
		t.Fatalf("expected trailing unmatched lines including Killed in Tail, got %#v", got.Tail)
	}
	if strings.Contains(strings.Join(got.Tail, "\n"), "hunter2") {
		t.Fatalf("prefixed JSON credential leaked in hook log Tail: %#v", got.Tail)
	}
}
