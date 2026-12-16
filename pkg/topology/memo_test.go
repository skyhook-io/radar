package topology

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoizer_HitsAndMisses(t *testing.T) {
	m := NewMemoizer(1 * time.Second)
	opts := DefaultBuildOptions()
	opts.Namespaces = []string{"foo"}

	var calls int32
	build := func() (*Topology, error) {
		atomic.AddInt32(&calls, 1)
		return &Topology{}, nil
	}

	for i := range 5 {
		if _, err := m.Get(opts, build); err != nil {
			t.Fatalf("Get %d: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("expected 1 build call (4 cache hits), got %d", got)
	}
}

func TestMemoizer_KeyDistinguishesOpts(t *testing.T) {
	m := NewMemoizer(1 * time.Second)
	var calls int32
	build := func() (*Topology, error) {
		atomic.AddInt32(&calls, 1)
		return &Topology{}, nil
	}

	a := DefaultBuildOptions()
	a.Namespaces = []string{"foo", "bar"}
	b := DefaultBuildOptions()
	b.Namespaces = []string{"foo", "baz"}

	if _, err := m.Get(a, build); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(b, build); err != nil {
		t.Fatal(err)
	}
	// Same opts as a but namespaces in different order — must hit the cache
	// because the key sorts namespaces. If callers pass the same set in
	// different order we must still treat it as the same query.
	aReordered := DefaultBuildOptions()
	aReordered.Namespaces = []string{"bar", "foo"}
	if _, err := m.Get(aReordered, build); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("expected 2 builds (a, b; aReordered hits a), got %d", got)
	}
}

func TestMemoizer_TTLExpires(t *testing.T) {
	m := NewMemoizer(20 * time.Millisecond)
	var calls int32
	build := func() (*Topology, error) {
		atomic.AddInt32(&calls, 1)
		return &Topology{}, nil
	}
	opts := DefaultBuildOptions()

	if _, err := m.Get(opts, build); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := m.Get(opts, build); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("expected 2 builds after TTL expiry, got %d", got)
	}
}

func TestMemoizer_ZeroTTLDisables(t *testing.T) {
	m := NewMemoizer(0)
	var calls int32
	build := func() (*Topology, error) {
		atomic.AddInt32(&calls, 1)
		return &Topology{}, nil
	}
	opts := DefaultBuildOptions()

	for range 3 {
		if _, err := m.Get(opts, build); err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("expected 3 builds with TTL=0, got %d", got)
	}
}

func TestMemoizer_ConcurrentColdReadsBuildOnce(t *testing.T) {
	// The page-load case: /tree and /insights fire simultaneously on a cold
	// cache. Without singleflight, both would walk the informers; with it,
	// only one build runs and the rest receive the cached result.
	m := NewMemoizer(1 * time.Second)
	var calls int32
	start := make(chan struct{})
	build := func() (*Topology, error) {
		atomic.AddInt32(&calls, 1)
		// Hold the build open long enough that all goroutines pile up
		// at the singleflight gate before the first one stores.
		time.Sleep(20 * time.Millisecond)
		return &Topology{}, nil
	}
	opts := DefaultBuildOptions()
	opts.Namespaces = []string{"foo"}

	const n = 50
	var wg sync.WaitGroup
	wg.Add(n)
	for range n {
		go func() {
			defer wg.Done()
			<-start
			if _, err := m.Get(opts, build); err != nil {
				t.Errorf("Get: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("expected 1 build under %d concurrent cold reads, got %d", n, got)
	}
}

// TestMemoizer_EvictsStaleEntries pins the 1×TTL sweep invariant. store()
// walks the map on every write and drops entries at or past TTL (rather than
// retaining unservable entries until 2×TTL).
func TestMemoizer_EvictsStaleEntries(t *testing.T) {
	ttl := 10 * time.Second
	m := NewMemoizer(ttl)
	build := func() (*Topology, error) { return &Topology{}, nil }

	// Seed 5 entries strictly between 1×TTL and 2×TTL old so the test proves
	// the 1×TTL cutoff deterministically without sleeping.
	staleAt := time.Now().Add(-3 * ttl / 2)
	m.mu.Lock()
	for i := range 5 {
		opts := DefaultBuildOptions()
		opts.Namespaces = []string{"ns-" + string(rune('a'+i))}
		m.entries[scopedKey(0, opts)] = &memoEntry{topo: &Topology{}, builtAt: staleAt}
	}
	m.mu.Unlock()

	final := DefaultBuildOptions()
	final.Namespaces = []string{"keep"}
	if _, err := m.Get(final, build); err != nil {
		t.Fatalf("final Get: %v", err)
	}

	m.mu.Lock()
	got := len(m.entries)
	m.mu.Unlock()
	if got != 1 {
		t.Errorf("expected 1 entry after 1×TTL eviction, got %d", got)
	}
}

func TestMemoizer_EnforcesMaxEntries(t *testing.T) {
	m := NewMemoizer(time.Minute)
	m.maxEntries = 4
	base := time.Now()
	m.mu.Lock()
	for i := range 4 {
		opts := DefaultBuildOptions()
		opts.Namespaces = []string{"ns-" + string(rune('a'+i))}
		m.entries[scopedKey(0, opts)] = &memoEntry{topo: &Topology{}, builtAt: base.Add(time.Duration(i) * time.Millisecond)}
	}
	m.mu.Unlock()

	build := func() (*Topology, error) { return &Topology{}, nil }
	newest := DefaultBuildOptions()
	newest.Namespaces = []string{"ns-z"}
	if _, err := m.Get(newest, build); err != nil {
		t.Fatalf("Get newest: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) != 4 {
		t.Fatalf("len(entries) = %d, want 4", len(m.entries))
	}
	oldest := DefaultBuildOptions()
	oldest.Namespaces = []string{"ns-a"}
	if _, ok := m.entries[scopedKey(0, oldest)]; ok {
		t.Fatal("oldest entry ns-a was not evicted")
	}
	if _, ok := m.entries[scopedKey(0, newest)]; !ok {
		t.Fatal("newest entry ns-z was not retained")
	}
}

func TestMemoizer_DoesNotCacheErrors(t *testing.T) {
	m := NewMemoizer(1 * time.Second)
	var calls int32
	wantErr := errors.New("boom")
	build := func() (*Topology, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return nil, wantErr
		}
		return &Topology{}, nil
	}
	opts := DefaultBuildOptions()

	if _, err := m.Get(opts, build); err == nil {
		t.Fatal("expected error on first Get")
	}
	// Second call should re-invoke build (errors aren't cached) and succeed.
	if _, err := m.Get(opts, build); err != nil {
		t.Fatalf("expected success on second Get, got %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("expected 2 build calls, got %d", got)
	}
}

// The scopes below stand for two resource-cache instances: the cluster the
// user switched away from (oldScope) and the one they switched to.
const (
	oldScope uint64 = 1
	newScope uint64 = 2
)

func TestMemoizer_ScopedEntriesAreNotShared(t *testing.T) {
	m := NewMemoizer(5 * time.Second)
	opts := DefaultBuildOptions()
	old := &Topology{Nodes: []Node{{ID: "deployment/demo/old"}}}
	fresh := &Topology{Nodes: []Node{{ID: "deployment/demo/fresh"}}}

	if _, err := m.GetScoped(oldScope, opts, func() (*Topology, error) { return old, nil }); err != nil {
		t.Fatalf("old-scope Get: %v", err)
	}
	got, err := m.GetScoped(newScope, opts, func() (*Topology, error) { return fresh, nil })
	if err != nil {
		t.Fatalf("new-scope Get: %v", err)
	}
	if got != fresh {
		t.Errorf("new-scope Get was served the old scope's entry (%+v)", got.Nodes)
	}
}

// A topology walk takes seconds on a large cluster, so a build that started
// before a context switch routinely finishes after it. Its result must not
// reach a caller holding the new cache: neither by joining the build while
// it runs, nor from the cache once it is stored.
func TestMemoizer_StraddlingBuildNeverReachesNewScope(t *testing.T) {
	m := NewMemoizer(5 * time.Second)
	opts := DefaultBuildOptions()
	old := &Topology{Nodes: []Node{{ID: "deployment/demo/old"}}}
	fresh := &Topology{Nodes: []Node{{ID: "deployment/demo/fresh"}}}

	building := make(chan struct{})
	release := make(chan struct{})
	oldDone := make(chan struct{})
	go func() {
		defer close(oldDone)
		if _, err := m.GetScoped(oldScope, opts, func() (*Topology, error) {
			close(building)
			<-release
			return old, nil
		}); err != nil {
			t.Errorf("old-scope Get: %v", err)
		}
	}()
	<-building

	var joined *Topology
	newDone := make(chan struct{})
	go func() {
		defer close(newDone)
		var err error
		joined, err = m.GetScoped(newScope, opts, func() (*Topology, error) { return fresh, nil })
		if err != nil {
			t.Errorf("new-scope Get during old build: %v", err)
		}
	}()
	select {
	case <-newDone:
	case <-time.After(5 * time.Second):
		// Unblock both goroutines and wait for them, so neither reports
		// after the test has returned.
		close(release)
		<-oldDone
		<-newDone
		t.Fatal("new-scope Get waited on the old scope's build instead of running its own")
	}
	close(release)
	<-oldDone

	if joined != fresh {
		t.Errorf("new-scope Get during the old build got %+v", joined.Nodes)
	}
	got, err := m.GetScoped(newScope, opts, func() (*Topology, error) {
		t.Error("new-scope entry was evicted by the old scope's late store")
		return fresh, nil
	})
	if err != nil {
		t.Fatalf("new-scope Get after old build stored: %v", err)
	}
	if got != fresh {
		t.Errorf("new-scope Get after the old build stored got %+v", got.Nodes)
	}
}
