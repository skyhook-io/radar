package topology

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// Memoizer is a short-TTL cache for Topology builds. The Topology graph is a
// deterministic projection of the Kubernetes informer cache, so a few-second
// TTL absorbs typical request bursts (page load fetching tree+insights,
// in-flight polls, dashboard widgets) without user-visible staleness.
// Concurrent cold reads for the same key are deduped via singleflight so
// the underlying walk runs once per burst.
//
// The Memoizer does NOT own the underlying Builder. Callers pass a build
// closure each Get(); on a hit the closure is never invoked.
type Memoizer struct {
	ttl        time.Duration
	maxEntries int
	mu         sync.Mutex
	entries    map[string]*memoEntry
	group      singleflight.Group
}

type memoEntry struct {
	topo    *Topology
	builtAt time.Time
}

// NewMemoizer returns a Memoizer with the given TTL. A zero or negative TTL
// disables caching (every Get rebuilds), useful for tests.
func NewMemoizer(ttl time.Duration) *Memoizer {
	return &Memoizer{ttl: ttl, entries: make(map[string]*memoEntry)}
}

// Get returns a cached Topology if a fresh entry exists for opts, otherwise
// invokes build, stores the result, and returns it. Errors from build are
// not cached. Concurrent callers with the same key share a single build call.
// Get is GetScoped with scope 0, so it shares entries with GetScoped(0, ...).
func (m *Memoizer) Get(opts BuildOptions, build func() (*Topology, error)) (*Topology, error) {
	return m.GetScoped(0, opts, build)
}

// GetScoped is Get for callers whose build reads a source that can be
// replaced, such as an informer cache that is rebuilt when the cluster
// changes. scope identifies the source instance: cached entries and
// in-flight builds are shared only between callers passing the same scope.
// A build from a replaced source can still finish and be stored, but only
// under its own scope, so a caller holding the replacement never receives
// it, whether from the cache or by joining that build.
func (m *Memoizer) GetScoped(scope uint64, opts BuildOptions, build func() (*Topology, error)) (*Topology, error) {
	if m == nil || m.ttl <= 0 {
		return build()
	}
	key := scopedKey(scope, opts)
	if topo, ok := m.lookup(key); ok {
		return topo, nil
	}

	v, err, _ := m.group.Do(key, func() (any, error) {
		// Re-check inside the singleflight critical section: a previous
		// caller may have populated the entry while we were waiting.
		if topo, ok := m.lookup(key); ok {
			return topo, nil
		}
		topo, err := build()
		if err != nil {
			return nil, err
		}
		m.store(key, topo)
		return topo, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*Topology), nil
}

func (m *Memoizer) lookup(key string) (*Topology, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok && time.Since(e.builtAt) < m.ttl {
		return e.topo, true
	}
	return nil, false
}

const defaultMemoMaxEntries = 32

func (m *Memoizer) limit() int {
	if m.maxEntries > 0 {
		return m.maxEntries
	}
	return defaultMemoMaxEntries
}

func (m *Memoizer) store(key string, topo *Topology) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.entries[key] = &memoEntry{topo: topo, builtAt: now}
	for k, e := range m.entries {
		if now.Sub(e.builtAt) >= m.ttl {
			delete(m.entries, k)
		}
	}
	limit := m.limit()
	for len(m.entries) > limit {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, e := range m.entries {
			if k == key {
				continue
			}
			if first || e.builtAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = e.builtAt
				first = false
			}
		}
		if first {
			break
		}
		delete(m.entries, oldestKey)
	}
}

func scopedKey(scope uint64, opts BuildOptions) string {
	return strconv.FormatUint(scope, 10) + "#" + memoKey(opts)
}

// memoKey is the cache key. Includes every BuildOptions field that changes
// the resulting graph; if a new field is added to BuildOptions that affects
// output, it must be added here too or callers will get stale-shape data.
func memoKey(opts BuildOptions) string {
	ns := append([]string(nil), opts.Namespaces...)
	sort.Strings(ns)
	var b strings.Builder
	b.WriteString(string(opts.ViewMode))
	b.WriteByte('|')
	b.WriteString(strings.Join(ns, ","))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(opts.MaxIndividualPods))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.IncludeSecrets))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.IncludeConfigMaps))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.IncludePVCs))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.IncludeReplicaSets))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.IncludeGenericCRDs))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.ForRelationshipCache))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(opts.ShowPolicyEffect))
	return b.String()
}
