package vulnintel

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const kevBody = `{"schema":1,"version":"2026.11.20","released":"2026-11-20T00:00:00Z","entries":{
"CVE-2021-44228":{"dateAdded":"2021-12-10","dueDate":"2021-12-24","ransomwareUse":"known","requiredAction":"Apply updates.","name":"Log4Shell"},
"cve-2023-44487":{"dateAdded":"2023-10-10","dueDate":"2023-10-31","ransomwareUse":"unknown"}}}`

const epssBody = "#schema:1,model_version:v2025.03.14,score_date:2026-11-20\n" +
	"CVE-2020-0601,0.94310,0.99950\n" +
	"CVE-2021-44228,0.94400,0.99990\n" +
	"CVE-2024-123456,0.00100,0.10000\n" +
	"CVE-2024-0002,2.5,0.1\n" + // not a probability: skipped
	"GHSA-xxxx,0.1,0.1\n" // not a CVE: skipped

func TestDecodeKEV(t *testing.T) {
	c, err := DecodeKEV(strings.NewReader(kevBody))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "2026.11.20" || c.Len() != 2 {
		t.Fatalf("version %q len %d", c.Version, c.Len())
	}
	if k, ok := c.Lookup("cve-2021-44228"); !ok || k.RansomwareUse != "known" || k.DueDate != "2021-12-24" || k.Name != "Log4Shell" {
		t.Fatalf("log4shell: %+v %v", k, ok)
	}
	if _, ok := c.Lookup("CVE-2023-44487"); !ok {
		t.Fatal("an entry keyed in lower case wasn't found")
	}
	if _, ok := c.Lookup("CVE-2099-0001"); ok {
		t.Fatal("found a CVE the catalog doesn't list")
	}
	var nilCatalog *KEVCatalog
	if _, ok := nilCatalog.Lookup("CVE-2021-44228"); ok {
		t.Fatal("a nil catalog found an entry")
	}
}

func TestDecodeKEVRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"empty":        `{"schema":1,"version":"x","entries":{}}`,
		"other schema": `{"schema":2,"version":"x","entries":{"CVE-2021-44228":{}}}`,
		"not json":     `<html>`,
	} {
		if _, err := DecodeKEV(strings.NewReader(body)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func TestDecodeEPSS(t *testing.T) {
	s, err := DecodeEPSS(strings.NewReader(epssBody))
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 3 || s.ModelVersion != "v2025.03.14" || epssVersion(s) != "2026-11-20" {
		t.Fatalf("len %d model %q date %q", s.Len(), s.ModelVersion, epssVersion(s))
	}
	if e, ok := s.Lookup("CVE-2020-0601"); !ok || e.Score != 0.9431 || e.Percentile != 0.9995 {
		t.Fatalf("CVE-2020-0601: %+v %v", e, ok)
	}
	if e, ok := s.Lookup("cve-2024-123456"); !ok || e.Score != 0.001 {
		t.Fatalf("six-digit ID: %+v %v", e, ok)
	}
	for _, id := range []string{"CVE-2024-0002", "GHSA-xxxx", "CVE-1999-0001"} {
		if _, ok := s.Lookup(id); ok {
			t.Errorf("%s has a score", id)
		}
	}
}

func TestDecodeEPSSRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"no schema line": "CVE-2021-44228,0.9,0.9\n",
		"other schema":   "#schema:2,score_date:2026-11-20\nCVE-2021-44228,0.9,0.9\n",
		"no rows":        "#schema:1,score_date:2026-11-20\n",
	} {
		if _, err := DecodeEPSS(strings.NewReader(body)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

// fakeHub serves the agent intel endpoints the way Radar Cloud does.
type fakeHub struct {
	mu         sync.Mutex
	statusCode int
	kev, epss  remoteFeed
	bodies     map[string]string
	bodyCode   int
	downloads  atomic.Int32
	checks     atomic.Int32
	auth       atomic.Value
	// bodyETag, when set, is the tag a body is served under instead of the
	// status's (an older replica); gzip serves bodies gzipped.
	bodyETag map[string]string
	gzip     bool
}

func newFakeHub() *fakeHub {
	now := time.Now().Add(-time.Hour)
	ready := func(v string) FeedStatus {
		return FeedStatus{State: StateReady, Origin: "public", Version: v, LoadedAt: &now, CheckedAt: &now}
	}
	return &fakeHub{
		statusCode: http.StatusOK,
		kev:        remoteFeed{Status: ready("2026.11.20"), ETag: `"k1"`},
		epss:       remoteFeed{Status: ready("2026-11-20"), ETag: `"e1"`},
		bodies:     map[string]string{"kev": kevBody, "epss": epssBody},
		bodyCode:   http.StatusOK,
	}
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.auth.Store(r.Header.Get("Authorization"))
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.URL.Path == statusPath {
		h.checks.Add(1)
		if h.statusCode != http.StatusOK {
			w.WriteHeader(h.statusCode)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]remoteFeed{"kev": h.kev, "epss": h.epss})
		return
	}
	name := strings.TrimPrefix(r.URL.Path, statusPath+"/")
	etag := map[string]string{"kev": h.kev.ETag, "epss": h.epss.ETag}[name]
	if etag != "" && r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if h.bodyCode != http.StatusOK {
		w.WriteHeader(h.bodyCode)
		return
	}
	h.downloads.Add(1)
	if tag, ok := h.bodyETag[name]; ok {
		etag = tag
	}
	w.Header().Set("ETag", etag)
	if h.gzip && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(h.bodies[name]))
		_ = gz.Close()
		return
	}
	_, _ = w.Write([]byte(h.bodies[name]))
}

func storeFor(t *testing.T, hub *fakeHub) *Store {
	t.Helper()
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	return NewStore(Config{Hub: func() (Hub, bool) {
		return Hub{Origin: srv.URL, Token: "rhc_test", Client: srv.Client()}, true
	}})
}

// snap reads the store without starting its loop: the tests drive check.
func snap(s *Store) Snapshot {
	s.start.Do(func() {})
	return s.Snapshot()
}

func TestStoreLoadsRadarCloudsCopy(t *testing.T) {
	hub := newFakeHub()
	s := storeFor(t, hub)
	if wait := s.check(context.Background()); wait != s.cfg.Poll {
		t.Fatalf("next check in %v, want %v", wait, s.cfg.Poll)
	}
	got := snap(s)
	if got.KEVStatus.State != StateReady || got.EPSSStatus.State != StateReady || got.KEVStatus.Origin != "public" {
		t.Fatalf("status %+v %+v", got.KEVStatus, got.EPSSStatus)
	}
	if _, ok := got.KEV.Lookup("CVE-2021-44228"); !ok {
		t.Fatal("KEV entry missing")
	}
	if _, ok := got.EPSS.Lookup("CVE-2021-44228"); !ok {
		t.Fatal("EPSS score missing")
	}
	if a, _ := hub.auth.Load().(string); a != "Bearer rhc_test" {
		t.Fatalf("Authorization %q", a)
	}
	// Unchanged: the next check downloads nothing.
	s.check(context.Background())
	if n := hub.downloads.Load(); n != 2 {
		t.Fatalf("%d downloads, want 2", n)
	}
	// A new KEV version is downloaded, EPSS isn't.
	hub.mu.Lock()
	hub.kev.ETag = `"k2"`
	hub.mu.Unlock()
	s.check(context.Background())
	if n := hub.downloads.Load(); n != 3 {
		t.Fatalf("%d downloads, want 3", n)
	}
}

func TestStoreWithoutCredentialsIsLoading(t *testing.T) {
	s := NewStore(Config{Hub: func() (Hub, bool) { return Hub{}, false }})
	if wait := s.check(context.Background()); wait != s.cfg.Wait {
		t.Fatalf("next check in %v, want %v", wait, s.cfg.Wait)
	}
	got := snap(s)
	if got.KEV != nil || got.KEVStatus.State != StateLoading || got.EPSSStatus.State != StateLoading {
		t.Fatalf("%+v", got)
	}
}

func TestStoreFailuresNeverReadAsNotListed(t *testing.T) {
	for name, tc := range map[string]struct {
		code int
		want string
	}{
		"older Radar Cloud": {http.StatusNotFound, "doesn't provide"},
		"token refused":     {http.StatusUnauthorized, "token"},
		"server error":      {http.StatusBadGateway, "HTTP 502"},
	} {
		t.Run(name, func(t *testing.T) {
			hub := newFakeHub()
			hub.statusCode = tc.code
			s := storeFor(t, hub)
			s.check(context.Background())
			got := snap(s)
			if got.KEV != nil || got.KEVStatus.State != StateUnavailable || !strings.Contains(got.KEVStatus.Error, tc.want) {
				t.Fatalf("%+v", got.KEVStatus)
			}
		})
	}
}

func TestStoreKeepsLastGoodCopy(t *testing.T) {
	hub := newFakeHub()
	s := storeFor(t, hub)
	s.check(context.Background())
	hub.mu.Lock()
	hub.statusCode = http.StatusBadGateway
	hub.mu.Unlock()
	if wait := s.check(context.Background()); wait != s.cfg.RetryAfter {
		t.Fatalf("next check in %v, want %v", wait, s.cfg.RetryAfter)
	}
	got := snap(s)
	if got.KEV == nil || got.KEVStatus.State != StateReady || got.KEVStatus.Error == "" {
		t.Fatalf("lost the copy: %+v", got.KEVStatus)
	}
	// A new version Radar can't download leaves the old one in use and says
	// why, under the old version.
	hub.mu.Lock()
	hub.statusCode, hub.bodyCode = http.StatusOK, http.StatusInternalServerError
	hub.kev.ETag, hub.kev.Status.Version = `"k2"`, "2026.11.21"
	hub.mu.Unlock()
	s.check(context.Background())
	got = snap(s)
	if got.KEV == nil || got.KEVStatus.Version != "2026.11.20" || !strings.Contains(got.KEVStatus.Error, "couldn't load") {
		t.Fatalf("%+v", got.KEVStatus)
	}
}

func TestStoreStaleWhenRadarCloudsCopyIsOld(t *testing.T) {
	hub := newFakeHub()
	old := time.Now().Add(-StaleAfter - time.Hour)
	hub.kev.Status.LoadedAt = &old
	s := storeFor(t, hub)
	s.check(context.Background())
	if got := snap(s); !got.KEVStatus.Stale || got.EPSSStatus.Stale {
		t.Fatalf("stale kev %v epss %v", got.KEVStatus.Stale, got.EPSSStatus.Stale)
	}
}

func TestStoreStaleWhenRadarCloudUnreachable(t *testing.T) {
	hub := newFakeHub()
	s := storeFor(t, hub)
	s.check(context.Background())
	s.cfg.clock = func() time.Time { return time.Now().Add(StaleAfter + time.Hour) }
	if got := snap(s); !got.KEVStatus.Stale {
		t.Fatal("a copy Radar Cloud hasn't confirmed for over 72 hours isn't stale")
	}
}

func TestStoreFeedTurnedOffOnRadarCloud(t *testing.T) {
	hub := newFakeHub()
	s := storeFor(t, hub)
	s.check(context.Background())
	hub.mu.Lock()
	hub.kev = remoteFeed{Status: FeedStatus{State: StateDisabled, DownloadsOff: true}}
	hub.mu.Unlock()
	s.check(context.Background())
	got := snap(s)
	if got.KEV != nil || got.KEVStatus.State != StateDisabled || !got.KEVStatus.DownloadsOff {
		t.Fatalf("%+v", got.KEVStatus)
	}
	if got.EPSS == nil {
		t.Fatal("EPSS went with KEV")
	}
}

func TestStoreChecksSoonWhileRadarCloudLoads(t *testing.T) {
	hub := newFakeHub()
	hub.kev = remoteFeed{Status: FeedStatus{State: StateLoading}}
	s := storeFor(t, hub)
	if wait := s.check(context.Background()); wait != s.cfg.Wait {
		t.Fatalf("next check in %v, want %v", wait, s.cfg.Wait)
	}
	if got := snap(s); got.KEVStatus.State != StateLoading || got.KEV != nil {
		t.Fatalf("%+v", got.KEVStatus)
	}
}

func TestWaitLoadedReturnsAfterFirstCheckOrClose(t *testing.T) {
	s := storeFor(t, newFakeHub())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.WaitLoaded(ctx)
	if ctx.Err() != nil {
		t.Fatal("WaitLoaded didn't return after the first check")
	}
	if got := s.Snapshot(); got.KEV == nil {
		t.Fatalf("%+v", got.KEVStatus)
	}
	s.Close()

	closed := NewStore(Config{Hub: func() (Hub, bool) { return Hub{}, false }})
	closed.Close()
	closed.WaitLoaded(context.Background())
}

func TestStoreNamesACopyByTheETagItCameWith(t *testing.T) {
	hub := newFakeHub()
	s := storeFor(t, hub)
	s.check(context.Background())
	// The status names a new copy, but the body comes from a replica that
	// still serves the old one under its old tag.
	hub.mu.Lock()
	hub.kev.ETag = `"k2"`
	hub.bodyETag = map[string]string{"kev": `"k1-old"`}
	hub.mu.Unlock()
	s.check(context.Background())
	s.mu.RLock()
	got := s.kev.etag
	s.mu.RUnlock()
	if got != `"k1-old"` {
		t.Fatalf("copy held as %s, want the tag it was served under", got)
	}
	// Its age is unknown, so it reads as out of date until the newer copy
	// arrives, and Radar looks again soon.
	if st := snap(s).KEVStatus; !st.Stale || st.State != StateReady {
		t.Fatalf("an older replica's copy: %+v", st)
	}
	// The next check downloads the copy the status names.
	hub.mu.Lock()
	hub.bodyETag = nil
	hub.mu.Unlock()
	before := hub.downloads.Load()
	s.check(context.Background())
	if hub.downloads.Load() != before+1 {
		t.Fatal("the newer copy wasn't downloaded")
	}
}

func TestStoreUnchangedCopyStaysFresh(t *testing.T) {
	hub := newFakeHub()
	old := time.Now().Add(-StaleAfter - time.Hour)
	hub.kev.Status.LoadedAt = &old
	s := storeFor(t, hub)
	s.check(context.Background())
	if !snap(s).KEVStatus.Stale {
		t.Fatal("an old copy isn't stale")
	}
	// Radar Cloud reloads the same catalog: nothing to download, but the
	// copy is fresh again.
	now := time.Now()
	hub.mu.Lock()
	hub.kev.Status.LoadedAt = &now
	hub.mu.Unlock()
	before := hub.downloads.Load()
	s.check(context.Background())
	if got := snap(s); got.KEVStatus.Stale || hub.downloads.Load() != before {
		t.Fatalf("stale %v, downloads %d", got.KEVStatus.Stale, hub.downloads.Load()-before)
	}
}

func TestStoreRecoversFromAnOlderRadarCloudAndANewToken(t *testing.T) {
	hub := newFakeHub()
	hub.statusCode = http.StatusNotFound
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	var token atomic.Value
	token.Store("rhc_old")
	s := NewStore(Config{Hub: func() (Hub, bool) {
		return Hub{Origin: srv.URL, Token: token.Load().(string), Client: srv.Client()}, true
	}})
	s.check(context.Background())
	if got := snap(s); got.KEVStatus.State != StateUnavailable {
		t.Fatalf("%+v", got.KEVStatus)
	}
	// Radar Cloud is upgraded, and refuses the old token until Radar
	// rejoins with a new one.
	hub.mu.Lock()
	hub.statusCode = http.StatusUnauthorized
	hub.mu.Unlock()
	if wait := s.check(context.Background()); wait > time.Minute*2 {
		t.Fatalf("a refused token waits %v before trying again", wait)
	}
	token.Store("rhc_new")
	hub.mu.Lock()
	hub.statusCode = http.StatusOK
	hub.mu.Unlock()
	s.check(context.Background())
	if got := snap(s); got.KEV == nil || got.KEVStatus.Error != "" {
		t.Fatalf("%+v", got.KEVStatus)
	}
	if a, _ := hub.auth.Load().(string); a != "Bearer rhc_new" {
		t.Fatalf("Authorization %q", a)
	}
}

func TestStoreAcceptsAGzippedCopy(t *testing.T) {
	hub := newFakeHub()
	hub.gzip = true
	s := storeFor(t, hub)
	s.check(context.Background())
	if got := snap(s); got.KEV == nil || got.EPSS == nil {
		t.Fatalf("%+v %+v", got.KEVStatus, got.EPSSStatus)
	}
}

func TestStoreWaitsForAReplicaStillLoading(t *testing.T) {
	hub := newFakeHub()
	hub.bodyCode = http.StatusNotFound
	s := storeFor(t, hub)
	if wait := s.check(context.Background()); wait != s.cfg.Wait {
		t.Fatalf("next check in %v, want %v", wait, s.cfg.Wait)
	}
	// Loading, not unavailable: a Known exploited filter waits for it.
	if got := snap(s); got.KEV != nil || got.KEVStatus.State != StateLoading || got.KEVStatus.Error != "" {
		t.Fatalf("%+v", got.KEVStatus)
	}
	hub.mu.Lock()
	hub.bodyCode = http.StatusOK
	hub.mu.Unlock()
	s.check(context.Background())
	if got := snap(s); got.KEV == nil || got.KEVStatus.State != StateReady {
		t.Fatalf("%+v", got.KEVStatus)
	}
}

// testClock is a clock a test moves forward.
type testClock struct{ at atomic.Int64 }

func newTestClock() *testClock {
	c := &testClock{}
	c.at.Store(time.Now().UnixNano())
	return c
}
func (c *testClock) now() time.Time           { return time.Unix(0, c.at.Load()) }
func (c *testClock) add(d time.Duration)      { c.at.Add(int64(d)) }
func withClock(s *Store, c *testClock) *Store { s.cfg.clock = c.now; s.created = c.now(); return s }

// A tunnel that never connects: loading for LoadingFor after Radar started,
// then unavailable with why, while the store keeps looking for credentials.
func TestStoreWithoutCredentialsStopsLoading(t *testing.T) {
	clock := newTestClock()
	s := withClock(NewStore(Config{Hub: func() (Hub, bool) { return Hub{}, false }}), clock)
	s.check(context.Background())
	clock.add(s.cfg.LoadingFor - time.Second)
	if got := snap(s); got.KEVStatus.State != StateLoading {
		t.Fatalf("before the deadline: %+v", got.KEVStatus)
	}
	clock.add(time.Second)
	if wait := s.check(context.Background()); wait != s.cfg.Wait {
		t.Fatalf("next check in %v, want %v: the store keeps looking", wait, s.cfg.Wait)
	}
	got := snap(s)
	for _, st := range []FeedStatus{got.KEVStatus, got.EPSSStatus} {
		if st.State != StateUnavailable || !strings.Contains(st.Error, "couldn't reach Radar Cloud") {
			t.Fatalf("after the deadline: %+v", st)
		}
	}
}

// The deadline for a tunnel that never connects runs from when Radar
// started, so a page opened an hour later reads unavailable at once.
func TestStoreWithoutCredentialsLongAfterStartIsUnavailable(t *testing.T) {
	clock := newTestClock()
	s := withClock(NewStore(Config{Hub: func() (Hub, bool) { return Hub{}, false }}), clock)
	clock.add(time.Hour)
	s.ensureStarted()
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.WaitLoaded(ctx)
	if got := s.Snapshot(); got.KEVStatus.State != StateUnavailable || got.KEVStatus.Error == "" {
		t.Fatalf("%+v", got.KEVStatus)
	}
}

// Radar Cloud that says it is still loading reads unavailable after
// LoadingFor, then ready once its copy arrives.
func TestStoreRadarCloudStillLoadingStopsLoading(t *testing.T) {
	clock := newTestClock()
	hub := newFakeHub()
	hub.kev = remoteFeed{Status: FeedStatus{State: StateLoading}}
	s := withClock(storeFor(t, hub), clock)
	s.check(context.Background())
	clock.add(s.cfg.LoadingFor)
	got := snap(s)
	if got.KEVStatus.State != StateUnavailable || got.KEVStatus.Error != waitCopy {
		t.Fatalf("%+v", got.KEVStatus)
	}
	if got.EPSSStatus.State != StateReady {
		t.Fatalf("EPSS %+v", got.EPSSStatus)
	}
	hub.mu.Lock()
	hub.kev = newFakeHub().kev
	hub.mu.Unlock()
	s.check(context.Background())
	if got := snap(s); got.KEVStatus.State != StateReady || got.KEV == nil {
		t.Fatalf("after the copy arrived: %+v", got.KEVStatus)
	}
}

// A first check that hangs doesn't keep the feeds loading past LoadingFor.
func TestStoreUnansweredCheckStopsLoading(t *testing.T) {
	clock := newTestClock()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	s := withClock(NewStore(Config{Hub: func() (Hub, bool) {
		return Hub{Origin: srv.URL, Token: "rhc_test", Client: srv.Client()}, true
	}}), clock)
	defer s.Close()
	s.Snapshot()
	clock.add(s.cfg.LoadingFor)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := s.Snapshot()
		if got.KEVStatus.State == StateUnavailable && got.KEVStatus.Error == waitAnswer {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", got.KEVStatus)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Radar asks Radar Cloud only when a read finds its last check older than
// Poll: never between reads, and once however many reads come within Poll.
func TestStoreAsksOnlyWhenReadAndDue(t *testing.T) {
	hub := newFakeHub()
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	s := NewStore(Config{Hub: func() (Hub, bool) {
		return Hub{Origin: srv.URL, Token: "rhc_test", Client: srv.Client()}, true
	}, clock: clock})
	t.Cleanup(s.Close)
	// Made but never read: nothing is asked.
	time.Sleep(50 * time.Millisecond)
	if n := hub.checks.Load(); n != 0 {
		t.Fatalf("%d checks before any read", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.WaitLoaded(ctx)
	if got := s.Snapshot(); got.KEV == nil {
		t.Fatalf("first read: %+v", got.KEVStatus)
	}
	for range 20 {
		s.Snapshot()
	}
	advance(s.cfg.Poll - time.Second)
	s.Snapshot()
	time.Sleep(50 * time.Millisecond)
	if n := hub.checks.Load(); n != 1 {
		t.Fatalf("%d checks within one Poll, want 1", n)
	}
	// Past Poll the next read asks once more, and an unchanged copy isn't
	// downloaded again.
	advance(2 * time.Second)
	s.Snapshot()
	deadline := time.Now().Add(5 * time.Second)
	for hub.checks.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hub.checks.Load(); n != 2 {
		t.Fatalf("%d checks after Poll, want 2", n)
	}
	if n := hub.downloads.Load(); n != 2 {
		t.Fatalf("%d downloads, want 2", n)
	}
	// Long after, with no read, nothing more is asked.
	advance(24 * time.Hour)
	time.Sleep(50 * time.Millisecond)
	if n := hub.checks.Load(); n != 2 {
		t.Fatalf("%d checks without a read", n)
	}
}
