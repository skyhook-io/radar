package server

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/pkg/auth"
)

const gitopsIssuesMemoMaxEntries = 64

// gitopsIssuesMemo holds the cluster-wide issue composition the GitOps
// detail page's resolvers ask for. One page load fires the tree and
// insights requests independently, and both may need the same
// composition; while a sync runs they poll every 2s. Composing once per
// short window instead of once per request keeps that off the hot path.
//
// The composed set is per user: Compose redacts related refs the caller
// can't read and is scoped to their namespaces, so the key carries the
// identity and the namespace set. Cleared on context switch like the other
// post-switch caches.
//
// In-flight deduplication runs in singleflight.Group separate from entries so
// cap eviction can never detach an active composition. clear() increments gen
// so an in-flight composition from before a context switch neither shares with
// post-switch callers nor repopulates the cleared cache when it finishes.
type gitopsIssuesMemo struct {
	ttl        time.Duration
	maxEntries int
	mu         sync.Mutex
	gen        uint64
	entries    map[string]gitopsIssuesEntry
	group      singleflight.Group
}

type gitopsIssuesEntry struct {
	expiresAt time.Time
	flat      []issues.Issue
	grouped   []issues.Issue
}

type gitopsIssuesResult struct {
	flat    []issues.Issue
	grouped []issues.Issue
}

func newGitopsIssuesMemo(ttl time.Duration) *gitopsIssuesMemo {
	return &gitopsIssuesMemo{ttl: ttl, entries: map[string]gitopsIssuesEntry{}}
}

func (m *gitopsIssuesMemo) limit() int {
	if m.maxEntries > 0 {
		return m.maxEntries
	}
	return gitopsIssuesMemoMaxEntries
}

func gitopsIssuesMemoKey(user *auth.User, namespaces []string) string {
	var b strings.Builder
	// Hub groups included: blocked namespaces are refused by those, so two
	// people on one Kubernetes identity can see different issues.
	if user != nil {
		b.WriteString(auth.UserIdentityCacheKey(user))
	}
	ns := append([]string(nil), namespaces...)
	sort.Strings(ns)
	b.WriteString("\x00")
	b.WriteString(strings.Join(ns, ","))
	return b.String()
}

// load returns the memoized composition for key, composing (once, even under
// concurrent callers) when it is missing or stale.
func (m *gitopsIssuesMemo) load(key string, compose func() ([]issues.Issue, []issues.Issue)) ([]issues.Issue, []issues.Issue) {
	if m == nil || m.ttl <= 0 {
		return compose()
	}
	now := time.Now()
	m.mu.Lock()
	if e, ok := m.entries[key]; ok && now.Before(e.expiresAt) {
		m.mu.Unlock()
		return e.flat, e.grouped
	}
	gen := m.gen
	m.mu.Unlock()

	flightKey := strconv.FormatUint(gen, 10) + "\x00" + key
	v, _, _ := m.group.Do(flightKey, func() (any, error) {
		now := time.Now()
		m.mu.Lock()
		if m.gen == gen {
			if e, ok := m.entries[key]; ok && now.Before(e.expiresAt) {
				m.mu.Unlock()
				return gitopsIssuesResult{flat: e.flat, grouped: e.grouped}, nil
			}
		}
		m.mu.Unlock()

		flat, grouped := compose()
		m.store(gen, key, flat, grouped)
		return gitopsIssuesResult{flat: flat, grouped: grouped}, nil
	})
	res := v.(gitopsIssuesResult)
	return res.flat, res.grouped
}

func (m *gitopsIssuesMemo) store(gen uint64, key string, flat, grouped []issues.Issue) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != gen {
		return
	}
	for k, e := range m.entries {
		if !now.Before(e.expiresAt) {
			delete(m.entries, k)
		}
	}
	if _, exists := m.entries[key]; !exists {
		limit := m.limit()
		for len(m.entries) >= limit {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, e := range m.entries {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expiresAt
					first = false
				}
			}
			if first {
				break
			}
			delete(m.entries, oldestKey)
		}
	}
	m.entries[key] = gitopsIssuesEntry{
		expiresAt: now.Add(m.ttl),
		flat:      flat,
		grouped:   grouped,
	}
}

func (m *gitopsIssuesMemo) clear() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.gen++
	m.entries = map[string]gitopsIssuesEntry{}
	m.mu.Unlock()
}
