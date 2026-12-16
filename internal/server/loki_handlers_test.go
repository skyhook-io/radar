package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/loki"
	"github.com/skyhook-io/radar/pkg/prom"
)

func fakeLokiServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/labels" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":["namespace","pod","container"]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func putLoki(t *testing.T, s *Server, url string, headers map[string]string) (*httptest.ResponseRecorder, localConnectionResponse) {
	t.Helper()
	target, err := k8s.CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	body := connections.Update{Target: target, Revision: s.localConnections.Resolve(target, config.IntegrationLoki, false).View.Revision, Kind: config.IntegrationLoki, Action: "save", URL: &url}
	for k, v := range headers {
		body.Headers = append(body.Headers, prom.HeaderOperation{Key: k, Action: "set", Value: v})
	}
	data, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.handleUpdateLocalConnection(rec, httptest.NewRequest(http.MethodPut, "/api/integrations/connections", strings.NewReader(string(data))))
	var out localConnectionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestLokiSaveThenProbe(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	s := setupLocalProfileTest(t)
	srv := fakeLokiServer(t)

	// Discovery saved no URL or headers to check.
	rec, got := putLoki(t, s, "", nil)
	if rec.Code != http.StatusOK || got.Connected || !strings.HasPrefix(got.Error, "Saved, but Radar couldn't find or reach Loki in this cluster") {
		t.Fatalf("discovery: %d %s", rec.Code, rec.Body.String())
	}

	rec, got = putLoki(t, s, srv.URL, nil)
	if rec.Code != http.StatusOK || !got.Connected || !got.Checked || got.Error != "" {
		t.Fatalf("live Loki: %d %s", rec.Code, rec.Body.String())
	}

	rec, got = putLoki(t, s, "http://127.0.0.1:1", nil)
	if rec.Code != http.StatusOK || got.Connected || !got.Checked || got.Error != "Saved, but Loki could not be reached. Check its URL, headers and network access." {
		t.Fatalf("dead Loki: %d %s", rec.Code, rec.Body.String())
	}
	target, _ := k8s.CurrentProfileTarget()
	if s.localConnections.Resolve(target, config.IntegrationLoki, false).View.URL != "http://127.0.0.1:1" {
		t.Fatal("an unreachable Loki was not saved")
	}
}

func TestLokiStatusRedacts(t *testing.T) {
	srv := fakeLokiServer(t)
	s := serverWithTestIntegrations(t, connectionruntime.Settings{Loki: prom.Connection{
		URL: "http://user:pw@" + strings.TrimPrefix(srv.URL, "http://"), Headers: map[string]string{"Authorization": "Bearer zzz"},
	}})
	rec := httptest.NewRecorder()
	s.handleLokiStatus(rec, httptest.NewRequest(http.MethodGet, "/api/loki/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	for _, leak := range []string{"pw", "zzz"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("status leaks %q: %s", leak, rec.Body.String())
		}
	}
}

// A shared local listener without auth: a saved Loki's headers go only to the
// server they were saved for, and a cross-site page can't read the status.
func TestLokiSettingsOnSharedLocalListener(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "false")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	s := setupLocalProfileTest(t)
	s.listenAddress = "0.0.0.0:9280"
	srv := fakeLokiServer(t)
	if rec, _ := putLoki(t, s, srv.URL, map[string]string{"X-Scope-OrgID": "tenant-a"}); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	before, _, _ := s.localConnections.Store.Read()
	if rec, _ := putLoki(t, s, "http://elsewhere.example:3100", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("moving saved headers to another server: %d %s", rec.Code, rec.Body.String())
	}
	if after, _, _ := s.localConnections.Store.Read(); !jsonEqual(before, after) {
		t.Fatal("the refused change altered the file")
	}
	req, _ := http.NewRequest(http.MethodGet, testServer.URL+"/api/loki/status", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site status read = %d", resp.StatusCode)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// fakeLokiWithLogs answers labels and query_range, recording every query.
type lokiRecorder struct {
	srv     *httptest.Server
	queries []url.Values
	mu      sync.Mutex
	status  int
	body    string
	hold    chan struct{} // when set, the next query_range waits for it to close
	// labelNames is what /labels answers.
	labelNames string
	// series is what /series answers (a JSON array of label sets); when
	// empty, the label sets of body's streams.
	series      string
	seriesCalls []url.Values
	// byQuery, when set, answers query_range by its LogQL instead of body.
	byQuery func(query string) string
	client  *loki.Client
}

func streamLabelSets(body string) string {
	var resp struct {
		Data struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
			} `json:"result"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &resp)
	sets := []map[string]string{}
	for _, r := range resp.Data.Result {
		sets = append(sets, r.Stream)
	}
	raw, _ := json.Marshal(sets)
	return string(raw)
}

func newLokiRecorder(t *testing.T, streams string) *lokiRecorder {
	t.Helper()
	return newLokiRecorderWithLabels(t, `["namespace","pod","container"]`, streams)
}

func newLokiRecorderWithLabels(t *testing.T, labelNames, streams string) *lokiRecorder {
	t.Helper()
	rec := &lokiRecorder{status: 200, body: streams, labelNames: labelNames}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			rec.mu.Lock()
			names := rec.labelNames
			rec.mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"success","data":` + names + `}`))
		case "/loki/api/v1/series":
			rec.mu.Lock()
			rec.seriesCalls = append(rec.seriesCalls, r.URL.Query())
			series := rec.series
			if series == "" {
				series = streamLabelSets(rec.body)
			}
			rec.mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"success","data":` + series + `}`))
		case "/loki/api/v1/query_range":
			rec.mu.Lock()
			rec.queries = append(rec.queries, r.URL.Query())
			status, body, hold := rec.status, rec.body, rec.hold
			if rec.byQuery != nil {
				body = rec.byQuery(r.URL.Query().Get("query"))
			}
			rec.hold = nil
			rec.mu.Unlock()
			if hold != nil {
				<-hold
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(rec.srv.Close)
	allowRadarPodLogs(t)
	rec.client = loki.NewClient(nil, prom.Connection{URL: rec.srv.URL, Headers: map[string]string{"X-Scope-OrgID": "tenant-secret"}}, nil)
	t.Cleanup(k8s.SetTestIntegrations(&connectionruntime.Set{Loki: rec.client}))
	if err := rec.client.EnsureConnected(t.Context()); err != nil {
		t.Fatal(err)
	}
	return rec
}

func (r *lokiRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.queries)
}

const twoContainers = `{"status":"success","data":{"resultType":"streams","result":[
 {"stream":{"namespace":"team","pod":"app-1","container":"web"},"values":[["1763035201000000000","fourth"],["1763035200500000000","third-b"],["1763035200500000000","third-a"],["1763035200000000002","second"],["1763035200000000001","first"]]},
 {"stream":{"namespace":"team","pod":"app-1","container":"sidecar"},"values":[["1763035200000000003","side"]]}]}}`

func lokiPodLogs(t *testing.T, query string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(testServer.URL + "/api/loki/pods/team/app-1/logs" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

func TestLokiPodLogsHappyPath(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	resp, raw := lokiPodLogs(t, "?since=1h")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	if got.Source != "loki" || !slices.Equal(got.Containers, []string{"sidecar", "web"}) || got.Truncated {
		t.Fatalf("response = %+v", got)
	}
	web := strings.Split(strings.TrimSpace(got.Logs["web"]), "\n")
	want := []string{"first", "second", "third-a", "third-b", "fourth"}
	if len(web) != len(want) {
		t.Fatalf("web lines = %q", web)
	}
	for i, line := range web {
		// Fixed-width times keep text order equal to time order, even on a whole second.
		if ts, text, _ := strings.Cut(line, " "); len(ts) != len("2025-11-13T12:00:00.000000000Z") || text != want[i] {
			t.Fatalf("line %d = %q, want text %q with a fixed-width time", i, line, want[i])
		}
	}
	q := rec.queries[0]
	if q.Get("query") != `{namespace="team", pod="app-1"}` || q.Get("direction") != "backward" || q.Get("limit") != "5000" {
		t.Fatalf("query = %v", q)
	}
	if strings.Contains(raw, "tenant-secret") {
		t.Fatal("response leaks a header value")
	}
}

func TestLokiPodLogsContainerAndTruncated(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	resp, raw := lokiPodLogs(t, "?container=web&limit=3")
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	if resp.StatusCode != 200 || !got.Truncated || got.Limit != 3 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if q := rec.queries[0]; q.Get("query") != `{namespace="team", pod="app-1", container="web"}` || q.Get("limit") != "3" {
		t.Fatalf("query = %v", q)
	}
}

func TestLokiPodLogsDeniedBeforeQuery(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	env := newAuthTestServer(t)
	env.srv.permCache.Set("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team"}})
	resp := env.authGet(t, "/api/loki/pods/team/app-1/logs", "alice", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || rec.count() != 0 {
		t.Fatalf("status %d, %d Loki queries", resp.StatusCode, rec.count())
	}
}

func TestLokiPodLogsWindowRejected(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	if resp, raw := lokiPodLogs(t, "?since=30d"); resp.StatusCode != http.StatusBadRequest || rec.count() != 0 {
		t.Fatalf("%d %s, %d queries", resp.StatusCode, raw, rec.count())
	}
}

func TestLokiPodLogsNotConnected(t *testing.T) {
	allowRadarPodLogs(t)
	t.Cleanup(k8s.SetTestIntegrations(&connectionruntime.Set{}))
	if resp, raw := lokiPodLogs(t, ""); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
}

func TestLokiPodLogsUpstreamError(t *testing.T) {
	rec := newLokiRecorder(t, "")
	rec.status, rec.body = 400, "max entries limit per query exceeded (tenant-secret)"
	resp, raw := lokiPodLogs(t, "")
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(raw, "max entries limit per query exceeded") || strings.Contains(raw, "tenant-secret") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
}

// The pod need not exist: History reads pods Kubernetes no longer holds.
func TestLokiPodLogsGonePod(t *testing.T) {
	newLokiRecorder(t, twoContainers)
	resp, err := http.Get(testServer.URL + "/api/loki/pods/team/long-gone/logs")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// A cross-site page is refused, and a caller's own query or direction never
// reaches Loki.
func TestLokiPodLogsCrossSiteAndFixedQuery(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	req, _ := http.NewRequest(http.MethodGet, testServer.URL+"/api/loki/pods/team/app-1/logs?since=1h&query=%7Bx%3D%22y%22%7D", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || rec.count() != 0 {
		t.Fatalf("cross-site: %d, %d queries", resp.StatusCode, rec.count())
	}
	if resp, raw := lokiPodLogs(t, "?since=1h&query=%7Bx%3D%22y%22%7D&direction=forward"); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if rec.count() != 1 || rec.queries[0].Get("query") != `{namespace="team", pod="app-1"}` || rec.queries[0].Get("direction") != "backward" {
		t.Fatalf("a caller's parameter reached Loki: %v", rec.queries)
	}
}

// Without authentication History may read no more than Radar's own identity:
// Loki doesn't ask Kubernetes, so Radar must.
func TestLokiPodLogsNoAuthNeedsRadarsOwnAccess(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	radarCanReadPodLogs = func(_ context.Context, ns string) bool { return ns != "kube-system" }
	resp, err := http.Get(testServer.URL + "/api/loki/pods/kube-system/etcd-0/logs")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || rec.count() != 0 {
		t.Fatalf("status %d, %d queries", resp.StatusCode, rec.count())
	}
}

func TestLokiPodLogsHonourNamespaceScope(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("other")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = false
		k8s.SetFallbackNamespace("")
	})
	if resp, raw := lokiPodLogs(t, ""); resp.StatusCode != http.StatusForbidden || rec.count() != 0 {
		t.Fatalf("outside --namespace-scope: %d %s, %d queries", resp.StatusCode, raw, rec.count())
	}
}

// An answer over the size cap is Loki answering, not Loki gone: the
// connection stays.
func TestLokiPodLogsTooLargeKeepsTheConnection(t *testing.T) {
	rec := newLokiRecorder(t, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"pod":"app-1"},"values":[["1","`+strings.Repeat("x", 9<<20)+`"]]}]}}`)
	resp, raw := lokiPodLogs(t, "")
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(raw, "shorter window") {
		t.Fatalf("%d %.200s", resp.StatusCode, raw)
	}
	if !rec.client.Status().Connected {
		t.Fatal("a large answer dropped the connection")
	}
}

// allowRadarPodLogs stands in for Radar's own access review, which the fake
// clientset would refuse.
func allowRadarPodLogs(t *testing.T) {
	t.Helper()
	saved := radarCanReadPodLogs
	radarCanReadPodLogs = func(context.Context, string) bool { return true }
	t.Cleanup(func() { radarCanReadPodLogs = saved })
}

// Loki keeps a multi-line entry (a stack trace) as one entry; each of its
// lines gets the entry's time so the viewer keeps them together and in order.
func TestLokiPodLogsMultiLineEntry(t *testing.T) {
	newLokiRecorder(t, `{"status":"success","data":{"resultType":"streams","result":[
 {"stream":{"namespace":"team","pod":"app-1","container":"web"},"values":[["1763035201000000000","after"],["1763035200000000000","boom\n\tat x\n"]]}]}}`)
	resp, raw := lokiPodLogs(t, "")
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	lines := strings.Split(strings.TrimSuffix(got.Logs["web"], "\n"), "\n")
	if resp.StatusCode != 200 || len(lines) != 3 {
		t.Fatalf("%d %q", resp.StatusCode, got.Logs["web"])
	}
	ts := "2025-11-13T12:00:00.000000000Z "
	if lines[0] != ts+"boom" || lines[1] != ts+"\tat x" || !strings.HasSuffix(lines[2], " after") {
		t.Fatalf("lines = %q", lines)
	}
}

// A Loki shared by several clusters: History matches this cluster's value,
// and with authentication refuses to read while no value is set.
func TestLokiPodLogsMatchesThisCluster(t *testing.T) {
	rec := newLokiRecorderWithLabels(t, `["namespace","pod","container","cluster"]`, twoContainers)
	t.Cleanup(func() { loki.SetCluster("", "", false) })
	loki.SetCluster("", "prod", true)
	if resp, raw := lokiPodLogs(t, ""); resp.StatusCode != 200 || rec.queries[0].Get("query") != `{namespace="team", pod="app-1", cluster="prod"}` {
		t.Fatalf("%d %s %v", resp.StatusCode, raw, rec.queries)
	}
	loki.SetCluster("", "", true)
	if resp, raw := lokiPodLogs(t, ""); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(raw, "--loki-cluster") || rec.count() != 1 {
		t.Fatalf("%d %s, %d queries", resp.StatusCode, raw, rec.count())
	}
}

// A user whose History read is still running gets 429 rather than a second
// read against Loki.
func TestLokiPodLogsOneReadPerUser(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	hold := make(chan struct{})
	rec.mu.Lock()
	rec.hold = hold
	rec.mu.Unlock()
	first := make(chan int)
	go func() {
		resp, _ := lokiPodLogs(t, "")
		first <- resp.StatusCode
	}()
	for rec.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	resp, raw := lokiPodLogs(t, "")
	close(hold)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(raw, "still running") || rec.count() != 1 {
		t.Fatalf("%d %s, %d queries", resp.StatusCode, raw, rec.count())
	}
	if code := <-first; code != 200 {
		t.Fatalf("first read: %d", code)
	}
	if resp, raw := lokiPodLogs(t, ""); resp.StatusCode != 200 {
		t.Fatalf("after the first read ended: %d %s", resp.StatusCode, raw)
	}
}

func TestRadarPodLogAccessIsMemoized(t *testing.T) {
	calls := 0
	now := time.Unix(0, 0)
	check := memoizeAccess(30*time.Second, func() time.Time { return now }, func(_ context.Context, key string) (bool, error) {
		calls++
		return key == "ctx\x00team", nil
	})
	for range 3 {
		if !check(context.Background(), "ctx\x00team") {
			t.Fatal("denied")
		}
	}
	if calls != 1 {
		t.Fatalf("%d reviews, want 1", calls)
	}
	now = now.Add(31 * time.Second)
	check(context.Background(), "ctx\x00team")
	if calls != 2 {
		t.Fatalf("%d reviews after expiry, want 2", calls)
	}
	failing := memoizeAccess(30*time.Second, time.Now, func(context.Context, string) (bool, error) {
		calls++
		return false, errors.New("apiserver down")
	})
	failing(context.Background(), "x")
	failing(context.Background(), "x")
	if calls != 4 {
		t.Fatal("a failed review was remembered")
	}
}

// A read the viewer abandons frees its slot as soon as the request ends,
// while Loki is still working on it.
func TestLokiPodLogsCancelledReadFreesItsSlot(t *testing.T) {
	rec := newLokiRecorder(t, twoContainers)
	hold := make(chan struct{})
	defer close(hold)
	rec.mu.Lock()
	rec.hold = hold
	rec.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, testServer.URL+"/api/loki/pods/team/app-1/logs", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	for rec.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, raw := lokiPodLogs(t, "")
		if resp.StatusCode == 200 {
			return
		}
		if resp.StatusCode != http.StatusTooManyRequests || time.Now().After(deadline) {
			t.Fatalf("after cancelling the first read: %d %s", resp.StatusCode, raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Another shipper's "container" label in Loki doesn't decide this pod's read:
// its streams carry container_name, so the chosen container is matched by
// that label, and each line names its container.
func TestLokiPodLogsContainerAliasFromThePodsStreams(t *testing.T) {
	rec := newLokiRecorderWithLabels(t, `["namespace","pod","container","container_name"]`, `{"status":"success","data":{"resultType":"streams","result":[
 {"stream":{"namespace":"team","pod":"app-1","container_name":"web"},"values":[["1763035200000000001","hello"]]}]}}`)
	resp, raw := lokiPodLogs(t, "?container=web")
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	if resp.StatusCode != 200 || !strings.HasSuffix(strings.TrimSpace(got.Logs["web"]), " hello") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if q := rec.queries[0].Get("query"); q != `{namespace="team", pod="app-1", container_name="web"}` {
		t.Fatalf("query = %s", q)
	}
}

// A pod whose streams carry no container label is read whole: a container
// matcher would match nothing and read as an empty pod.
func TestLokiPodLogsContainerWithoutLabelReadsWholePod(t *testing.T) {
	rec := newLokiRecorder(t, `{"status":"success","data":{"resultType":"streams","result":[
 {"stream":{"namespace":"team","pod":"app-1"},"values":[["1763035200000000001","hello"]]}]}}`)
	resp, raw := lokiPodLogs(t, "?container=web")
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	if resp.StatusCode != 200 || !strings.HasSuffix(strings.TrimSpace(got.Logs[noContainerLabel]), " hello") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if q := rec.queries[0].Get("query"); q != `{namespace="team", pod="app-1"}` {
		t.Fatalf("query = %s", q)
	}
}

// When only some of the pod's streams carry a container label, the pod is
// read whole and keeps the chosen container's lines and the unlabelled ones,
// never another labelled container's.
func TestLokiPodLogsMixedStreamsKeepChosenAndUnlabelled(t *testing.T) {
	rec := newLokiRecorder(t, `{"status":"success","data":{"resultType":"streams","result":[
 {"stream":{"namespace":"team","pod":"app-1","container":"web"},"values":[["1763035200000000003","web-line"]]},
 {"stream":{"namespace":"team","pod":"app-1","container":"sidecar"},"values":[["1763035200000000002","side-line"]]},
 {"stream":{"namespace":"team","pod":"app-1"},"values":[["1763035200000000001","bare-line"]]}]}}`)
	resp, raw := lokiPodLogs(t, "?container=web")
	var got lokiPodLogsResponse
	_ = json.Unmarshal([]byte(raw), &got)
	if resp.StatusCode != 200 || !slices.Equal(got.Containers, []string{noContainerLabel, "web"}) || strings.Contains(raw, "side-line") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if q := rec.queries[0].Get("query"); q != `{namespace="team", pod="app-1"}` {
		t.Fatalf("query = %s", q)
	}
}
