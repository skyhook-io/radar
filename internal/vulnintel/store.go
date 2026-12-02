package vulnintel

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Feed states. Only StateReady means a CVE missing from the feed is
// missing from it; every other state leaves that unknown.
const (
	StateReady       = "ready"
	StateLoading     = "loading"
	StateUnavailable = "unavailable"
	StateDisabled    = "disabled"
)

// FeedStatus describes one feed's copy. Radar shows Radar Cloud's status for
// the copy it serves, so Stale and Error describe how fresh Radar Cloud's
// copy is, and Radar adds its own trouble reaching Radar Cloud.
type FeedStatus struct {
	State string `json:"state"`
	// Origin is where Radar Cloud reads the feed: public, mirror or file.
	Origin string `json:"origin,omitempty"`
	// DownloadsOff is set on a feed Radar Cloud has turned off because its
	// feed downloads are off.
	DownloadsOff bool `json:"downloadsOff,omitempty"`
	// Version is KEV's catalog version or EPSS's score date.
	Version string `json:"version,omitempty"`
	Count   int    `json:"count,omitempty"`
	// LoadedAt is when Radar Cloud read the copy in use; CheckedAt when it
	// last tried to load the feed, whether or not that worked.
	LoadedAt  *time.Time `json:"loadedAt,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	// Stale is true when the copy in use is older than StaleAfter because
	// newer loads failed.
	Stale bool `json:"stale,omitempty"`
	// Error is the last failure, also when an older copy is in use.
	Error string `json:"error,omitempty"`
}

// StaleAfter is when a copy that couldn't be refreshed reads as stale.
const StaleAfter = 72 * time.Hour

// Snapshot is the feeds as one read sees them. A nil catalog means its
// status isn't ready.
type Snapshot struct {
	KEV        *KEVCatalog
	EPSS       *EPSSScores
	KEVStatus  FeedStatus
	EPSSStatus FeedStatus
}

// Hub is Radar Cloud's API and this cluster's credentials for it.
type Hub struct {
	// Origin is Radar Cloud's API origin, e.g. https://api.radarhq.io.
	Origin string
	// Token is the cluster token the tunnel authenticates with.
	Token string
	// Client carries the tunnel's TLS policy and refuses redirects.
	Client *http.Client
}

// Config says how to reach Radar Cloud.
type Config struct {
	// Hub returns Radar Cloud's API and credentials, or false before the
	// tunnel first connects.
	Hub func() (Hub, bool)
	// Poll is how often Radar asks Radar Cloud whether its copy changed;
	// RetryAfter how soon after a failure; Wait how soon to look again
	// while there are no credentials yet or Radar Cloud is still loading.
	Poll       time.Duration
	RetryAfter time.Duration
	Wait       time.Duration
	// LoadingFor is how long a feed without a copy may read as loading.
	// Past it the feed reads as unavailable, with why, while the store
	// keeps asking on its own schedule: a tunnel that never connects or a
	// Radar Cloud that never answers must not keep a page waiting.
	LoadingFor time.Duration
	clock      func() time.Time
}

// Store keeps Radar Cloud's copy of the feeds, starting on the first
// Snapshot so a Radar nobody opens the Vulnerabilities page on never asks
// for them. It asks Radar Cloud every Poll whether a copy changed and
// downloads only a copy it doesn't hold. A failed check keeps the last good
// copy. One loop does every request, so concurrent reads share them.
type Store struct {
	cfg   Config
	start sync.Once
	stop  context.CancelFunc
	done  chan struct{}

	// created is when the store was made, about when Radar started;
	// started when the first Snapshot started the loop.
	created, started time.Time

	mu        sync.RWMutex
	kev, epss feed
	// lastOK is when Radar Cloud last answered a check.
	lastOK time.Time
	// loaded fires after the first check.
	loaded chan struct{}
}

// feed is one feed's copy, guarded by Store.mu.
type feed struct {
	name   string
	status FeedStatus
	// data is the copy in use: *KEVCatalog or *EPSSScores; etag names it.
	data any
	etag string
	// loadedAt is Radar Cloud's LoadedAt for the copy in use.
	loadedAt *time.Time
	decode   func(io.Reader) (any, error)
	// wait is why a feed without a copy is still loading, its error once
	// loading has lasted LoadingFor. noHub counts that time from when the
	// store was made rather than from the first read: the tunnel has had
	// since Radar started to connect.
	wait  string
	noHub bool
}

// NewStore returns a store that hasn't asked for anything yet.
func NewStore(cfg Config) *Store {
	if cfg.Poll <= 0 {
		cfg.Poll = time.Hour
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = 5 * time.Minute
	}
	if cfg.Wait <= 0 {
		cfg.Wait = 15 * time.Second
	}
	if cfg.LoadingFor <= 0 {
		cfg.LoadingFor = 30 * time.Second
	}
	if cfg.clock == nil {
		cfg.clock = time.Now
	}
	loading := FeedStatus{State: StateLoading}
	s := &Store{cfg: cfg, loaded: make(chan struct{}), done: make(chan struct{}), created: cfg.clock()}
	s.kev = feed{name: "kev", status: loading, wait: waitAnswer, decode: func(r io.Reader) (any, error) { return DecodeKEV(r) }}
	s.epss = feed{name: "epss", status: loading, wait: waitAnswer, decode: func(r io.Reader) (any, error) { return DecodeEPSS(r) }}
	return s
}

func epssVersion(e *EPSSScores) string {
	if e.ScoreDate.IsZero() {
		return ""
	}
	return e.ScoreDate.UTC().Format(time.DateOnly)
}

// Why a feed is still loading.
const (
	waitAnswer  = "Radar Cloud hasn't answered yet"
	waitConnect = "couldn't reach Radar Cloud: this Radar hasn't connected to it yet"
	waitCopy    = "Radar Cloud is still loading its copy"
)

// Snapshot returns the feeds as held so far, starting the loop on the first
// call. A feed that has read as loading for LoadingFor reads as
// unavailable, with why.
func (s *Store) Snapshot() Snapshot {
	s.ensureStarted()
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := Snapshot{KEVStatus: s.kev.status, EPSSStatus: s.epss.status}
	snap.KEV, _ = s.kev.data.(*KEVCatalog)
	snap.EPSS, _ = s.epss.data.(*EPSSScores)
	now := s.cfg.clock()
	for _, p := range []struct {
		st *FeedStatus
		f  *feed
	}{{&snap.KEVStatus, &s.kev}, {&snap.EPSSStatus, &s.epss}} {
		if p.f.data == nil {
			since := s.started
			if p.f.noHub || since.IsZero() {
				since = s.created
			}
			if p.st.State == StateLoading && now.Sub(since) >= s.cfg.LoadingFor {
				p.st.State = StateUnavailable
				p.st.Error = cmp.Or(p.st.Error, p.f.wait)
			}
			continue
		}
		// Old on Radar Cloud, or Radar Cloud unreachable for as long.
		old := p.f.loadedAt != nil && now.Sub(*p.f.loadedAt) > StaleAfter
		unreachable := !s.lastOK.IsZero() && now.Sub(s.lastOK) > StaleAfter
		p.st.Stale = p.st.Stale || old || unreachable
	}
	return snap
}

// WaitLoaded waits for the first check, or ctx.
func (s *Store) WaitLoaded(ctx context.Context) {
	s.ensureStarted()
	select {
	case <-s.loaded:
	case <-s.done:
	case <-ctx.Done():
	}
}

// Close stops the loop.
func (s *Store) Close() {
	s.start.Do(func() { close(s.done) })
	if s.stop != nil {
		s.stop()
		<-s.done
	}
}

func (s *Store) ensureStarted() {
	s.start.Do(func() {
		s.mu.Lock()
		s.started = s.cfg.clock()
		s.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		s.stop = cancel
		go s.run(ctx)
	})
}

func (s *Store) run(ctx context.Context) {
	defer close(s.done)
	first := true
	for {
		wait := s.check(ctx)
		if first {
			close(s.loaded)
			first = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// remoteFeed is one feed in Radar Cloud's status answer.
type remoteFeed struct {
	Status FeedStatus `json:"status"`
	ETag   string     `json:"etag,omitempty"`
}

const statusPath = "/api/agent/vulnerability-intel"

// check asks Radar Cloud for its feeds' status, downloads any copy that
// changed, and says when to check next.
func (s *Store) check(ctx context.Context) time.Duration {
	hub, ok := s.cfg.Hub()
	if !ok || hub.Origin == "" || hub.Token == "" || hub.Client == nil {
		s.waiting(waitConnect, true)
		return s.cfg.Wait
	}
	s.waiting(waitAnswer, false)
	resp, err := s.get(ctx, hub, statusPath, "")
	if err != nil {
		s.fail(fmt.Sprintf("couldn't reach Radar Cloud: %v", err))
		return s.cfg.RetryAfter
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		// A Radar Cloud that predates the endpoint. Upgrading it fixes this
		// at the next check without restarting Radar.
		s.fail("this Radar Cloud doesn't provide known exploited CVEs and EPSS yet")
		return s.cfg.Poll
	case http.StatusUnauthorized, http.StatusForbidden:
		// Rejoining Radar Cloud brings a new token.
		s.fail("Radar Cloud didn't accept this cluster's token")
		return 4 * s.cfg.Wait
	default:
		s.fail(fmt.Sprintf("Radar Cloud answered HTTP %d", resp.StatusCode))
		return s.cfg.RetryAfter
	}
	var status struct {
		KEV  remoteFeed `json:"kev"`
		EPSS remoteFeed `json:"epss"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status); err != nil {
		s.fail("Radar Cloud's answer couldn't be read")
		return s.cfg.RetryAfter
	}
	s.mu.Lock()
	s.lastOK = s.cfg.clock()
	s.mu.Unlock()
	wait := s.cfg.Poll
	for _, p := range []struct {
		f      *feed
		remote remoteFeed
	}{{&s.kev, status.KEV}, {&s.epss, status.EPSS}} {
		switch s.apply(ctx, hub, p.f, p.remote) {
		case applyFailed:
			wait = min(wait, s.cfg.RetryAfter)
		case applySoon:
			wait = min(wait, s.cfg.Wait)
		}
		if p.remote.Status.State == StateLoading {
			wait = min(wait, s.cfg.Wait)
		}
	}
	return wait
}

// applyResult says when to look at a feed again.
type applyResult int

const (
	applyOK     applyResult = iota
	applyFailed             // a download failed: retry after RetryAfter
	applySoon               // Radar Cloud's replicas disagree: look again after Wait
)

// errNotLoaded: the replica that answered a body request holds no copy yet,
// though the status (from another replica) named one.
var errNotLoaded = errors.New("Radar Cloud is still loading its copy")

// apply brings one feed in line with Radar Cloud's status, downloading its
// copy when it changed.
func (s *Store) apply(ctx context.Context, hub Hub, f *feed, remote remoteFeed) applyResult {
	if remote.Status.State == StateDisabled {
		s.mu.Lock()
		f.data, f.etag, f.loadedAt, f.status = nil, "", nil, remote.Status
		s.mu.Unlock()
		return applyOK
	}
	s.mu.RLock()
	held := f.etag
	s.mu.RUnlock()
	var fetchErr error
	if remote.ETag != "" && remote.ETag != held {
		data, tag, err := s.fetch(ctx, hub, f, held)
		switch {
		case err != nil:
			fetchErr = err
		case data != nil:
			// The body is named by its own ETag: behind several Radar Cloud
			// replicas it can be an older copy than the status named, and
			// the next check then downloads the newer one.
			if tag == "" {
				tag = remote.ETag
			}
			s.mu.Lock()
			f.data, f.etag, f.loadedAt = data, tag, nil
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.data != nil && f.etag == remote.ETag {
		// Radar Cloud reloaded the copy this Radar holds: it is as fresh
		// as Radar Cloud says, even when nothing in it changed.
		f.loadedAt = remote.Status.LoadedAt
	}
	st := remote.Status
	if st.State == StateLoading {
		f.wait = waitCopy
	}
	if f.data != nil {
		// Radar Cloud's status describes its own copy; describe the one in
		// use here, which differs when a download failed.
		st.State, st.LoadedAt = StateReady, f.loadedAt
		switch d := f.data.(type) {
		case *KEVCatalog:
			st.Version, st.Count = d.Version, d.Len()
		case *EPSSScores:
			st.Version, st.Count = epssVersion(d), d.Len()
		}
		if f.etag != remote.ETag {
			// An older copy than the one Radar Cloud names (another replica
			// served it): how old is unknown, so it reads as out of date
			// until the newer copy arrives.
			st.Stale = true
		}
	} else if st.State == StateReady {
		// Radar Cloud has a copy this Radar couldn't get.
		st.State = StateUnavailable
	}
	result := applyOK
	switch {
	case errors.Is(fetchErr, errNotLoaded):
		// A replica that is still loading answered: not a failure, so a
		// Known exploited filter waits for it rather than giving up.
		if f.data == nil {
			st.State = StateLoading
			f.wait = waitCopy
		}
		result = applySoon
	case fetchErr != nil:
		st.Error = fmt.Sprintf("couldn't load Radar Cloud's copy: %v", fetchErr)
		result = applyFailed
	case f.data != nil && f.etag != remote.ETag:
		result = applySoon
	}
	f.status = st
	return result
}

// fetch downloads a feed's copy unless Radar Cloud says the held one is
// current (a nil copy and no error).
// The copy comes with the ETag it was served under.
func (s *Store) fetch(ctx context.Context, hub Hub, f *feed, held string) (any, string, error) {
	resp, err := s.get(ctx, hub, statusPath+"/"+f.name, held)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		data, err := f.decode(resp.Body)
		if err != nil {
			return nil, "", err
		}
		return data, resp.Header.Get("ETag"), nil
	case http.StatusNotModified:
		return nil, "", nil
	case http.StatusNotFound:
		return nil, "", errNotLoaded
	}
	return nil, "", fmt.Errorf("Radar Cloud answered HTTP %d", resp.StatusCode)
}

// waiting records why both feeds wait.
func (s *Store) waiting(why string, noHub bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range []*feed{&s.kev, &s.epss} {
		f.wait, f.noHub = why, noHub
	}
}

// fail records a failed check on both feeds: each keeps its copy, and one
// without a copy is unavailable.
func (s *Store) fail(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range []*feed{&s.kev, &s.epss} {
		f.status.Error = msg
		if f.data == nil {
			f.status.State = StateUnavailable
		}
	}
}

func (s *Store) get(ctx context.Context, hub Hub, path, etag string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub.Origin, "/")+path, nil)
	if err != nil {
		return nil, errors.New("Radar Cloud's address is not valid")
	}
	req.Header.Set("Authorization", "Bearer "+hub.Token)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := hub.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, err
	}
	return resp, nil
}
