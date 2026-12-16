package cloud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/skyhook-io/radar/pkg/relations/custom"
)

type fakeRelationsHub struct {
	mu       sync.Mutex
	status   int
	body     CustomRelationsResponse
	gotMatch []string
	gotAuth  string
}

func (h *fakeRelationsHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.URL.Path != customRelationsPath {
		http.NotFound(w, r)
		return
	}
	h.gotAuth = r.Header.Get("Authorization")
	h.gotMatch = append(h.gotMatch, r.Header.Get("If-None-Match"))
	if h.status != 0 {
		w.WriteHeader(h.status)
		return
	}
	if r.Header.Get("If-None-Match") == `"`+h.body.Revision+`"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", `"`+h.body.Revision+`"`)
	_ = json.NewEncoder(w).Encode(h.body)
}

func newRelationsPoller(t *testing.T, hub *fakeRelationsHub) (*customRelationsPoller, *[]CustomRelationsResponse) {
	t.Helper()
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	var applied []CustomRelationsResponse
	held := ""
	p, err := newCustomRelationsPoller(Config{
		URL: wsURL(srv), Token: "rhc_test",
		OnCustomRelations:       func(r CustomRelationsResponse) { applied = append(applied, r); held = r.Revision },
		CustomRelationsRevision: func() string { return held },
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, &applied
}

func TestCustomRelationsPollerAppliesOnlyChanges(t *testing.T) {
	hub := &fakeRelationsHub{body: CustomRelationsResponse{Revision: "r1", YAML: "version: 1\nrules: []\n"}}
	p, applied := newRelationsPoller(t, hub)
	ctx := context.Background()
	if !p.poll(ctx) || !p.poll(ctx) {
		t.Fatal("poll failed")
	}
	if len(*applied) != 1 || (*applied)[0].Revision != "r1" {
		t.Fatalf("applied %+v, want r1 once", *applied)
	}
	if hub.gotAuth != "Bearer rhc_test" || hub.gotMatch[0] != "" || hub.gotMatch[1] != `"r1"` {
		t.Fatalf("auth %q, If-None-Match %q", hub.gotAuth, hub.gotMatch)
	}
	hub.mu.Lock()
	hub.body = CustomRelationsResponse{Revision: "empty"}
	hub.mu.Unlock()
	if !p.poll(ctx) || len(*applied) != 2 || (*applied)[1].Revision != "empty" {
		t.Fatalf("deleted rules must be applied as empty: %+v", *applied)
	}
}

func TestCustomRelationsPollerOlderHubAndFailures(t *testing.T) {
	hub := &fakeRelationsHub{status: http.StatusNotFound}
	p, applied := newRelationsPoller(t, hub)
	if !p.poll(context.Background()) || len(*applied) != 0 {
		t.Fatalf("a Hub without the endpoint leaves the rules as they are: ok, applied=%+v", *applied)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusInternalServerError} {
		hub.mu.Lock()
		hub.status = status
		hub.mu.Unlock()
		if p.poll(context.Background()) || len(*applied) != 0 {
			t.Fatalf("status %d: want a failed poll that keeps the rules", status)
		}
	}
}

func TestRequestCustomRelationsRefreshNudgesRunningPollers(t *testing.T) {
	hub := &fakeRelationsHub{body: CustomRelationsResponse{Revision: "r1"}}
	p, _ := newRelationsPoller(t, hub)
	customRelationsPollers.Lock()
	customRelationsPollers.set[p] = struct{}{}
	customRelationsPollers.Unlock()
	t.Cleanup(func() {
		customRelationsPollers.Lock()
		delete(customRelationsPollers.set, p)
		customRelationsPollers.Unlock()
	})
	RequestCustomRelationsRefresh()
	select {
	case <-p.nudge:
	default:
		t.Fatal("refresh did not nudge the poller")
	}
}

// A document at the size limit made only of characters JSON escapes to six
// bytes still downloads: Hub can accept it, so the agent must take it.
func TestCustomRelationsPollerTakesAFullyEscapedDocument(t *testing.T) {
	yaml := "version: 1\nrules: []\n# " + strings.Repeat("<", custom.MaxDocumentBytes-30) + "\n"
	hub := &fakeRelationsHub{body: CustomRelationsResponse{Revision: "big", YAML: yaml}}
	p, applied := newRelationsPoller(t, hub)
	if !p.poll(context.Background()) || len(*applied) != 1 || (*applied)[0].YAML != yaml {
		t.Fatalf("applied %d documents, last error %q", len(*applied), p.lastError)
	}
}
