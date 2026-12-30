package upgrade

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

func newTestUpgradeScanMemo(start time.Time) (*Memo, *time.Time) {
	current := start
	memo := NewMemo()
	memo.now = func() time.Time { return current }
	return memo, &current
}

func countingScan(count *int) func(context.Context) (*upgradereadiness.ScanResults, error) {
	return func(context.Context) (*upgradereadiness.ScanResults, error) {
		*count++
		return &upgradereadiness.ScanResults{TargetVersion: "1.34"}, nil
	}
}

func TestUpgradeScanMemoServesCachedWithinTTL(t *testing.T) {
	memo, clock := newTestUpgradeScanMemo(time.Now())
	scans := 0
	first, err := memo.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || first.FromCache {
		t.Fatalf("first get = fromCache=%v err=%v, want fresh scan", first.FromCache, err)
	}
	*clock = clock.Add(30 * time.Second)
	second, err := memo.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || !second.FromCache || scans != 1 {
		t.Fatalf("second get = fromCache=%v scans=%d err=%v, want cached single scan", second.FromCache, scans, err)
	}
	if second.ScanID != first.ScanID || !second.ObservedAt.Equal(first.ObservedAt) {
		t.Fatalf("cached outcome = (%s, %s), want original (%s, %s) — a cached response must keep the original scan stamp", second.ScanID, second.ObservedAt, first.ScanID, first.ObservedAt)
	}
}

func TestUpgradeScanMemoExpiresAfterTTL(t *testing.T) {
	memo, clock := newTestUpgradeScanMemo(time.Now())
	scans := 0
	first, _ := memo.get(context.Background(), "k", false, countingScan(&scans))
	*clock = clock.Add(memo.ttl + time.Second)
	second, err := memo.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || second.FromCache || scans != 2 {
		t.Fatalf("post-TTL get = fromCache=%v scans=%d err=%v, want fresh rescan", second.FromCache, scans, err)
	}
	if second.ScanID == first.ScanID {
		t.Fatal("post-TTL rescan kept the previous scanId — pages could silently mix two scans")
	}
}

func TestUpgradeScanMemoRefreshReplacesEntryPastCooldown(t *testing.T) {
	memo, clock := newTestUpgradeScanMemo(time.Now())
	scans := 0
	first, _ := memo.get(context.Background(), "k", false, countingScan(&scans))
	*clock = clock.Add(memo.cooldown + time.Second)
	second, err := memo.get(context.Background(), "k", true, countingScan(&scans))
	if err != nil || second.FromCache || scans != 2 || second.ScanID == first.ScanID {
		t.Fatalf("refresh get = fromCache=%v scans=%d err=%v, want fresh replacement scan", second.FromCache, scans, err)
	}
	third, err := memo.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || !third.FromCache || third.ScanID != second.ScanID {
		t.Fatalf("post-refresh get = fromCache=%v scanID=%s, want refreshed entry served", third.FromCache, third.ScanID)
	}
}

func TestUpgradeScanMemoRefreshCooldownServesNewestScan(t *testing.T) {
	memo, clock := newTestUpgradeScanMemo(time.Now())
	scans := 0
	first, _ := memo.get(context.Background(), "k", false, countingScan(&scans))
	*clock = clock.Add(memo.cooldown / 2)
	second, err := memo.get(context.Background(), "k", true, countingScan(&scans))
	if err != nil || !second.FromCache || scans != 1 || second.ScanID != first.ScanID {
		t.Fatalf("refresh within cooldown = fromCache=%v scans=%d, want newest completed scan without a rescan", second.FromCache, scans)
	}
}

func TestUpgradeScanMemoSingleFlightCoalesces(t *testing.T) {
	for _, refreshJoiner := range []bool{false, true} {
		memo, _ := newTestUpgradeScanMemo(time.Now())
		started := make(chan struct{})
		release := make(chan struct{})
		scans := 0
		blockedScan := func(context.Context) (*upgradereadiness.ScanResults, error) {
			scans++
			close(started)
			<-release
			return &upgradereadiness.ScanResults{}, nil
		}

		var wg sync.WaitGroup
		var leaderOut, joinerOut ScanOutcome
		wg.Add(1)
		go func() {
			defer wg.Done()
			leaderOut, _ = memo.get(context.Background(), "k", false, blockedScan)
		}()
		<-started
		wg.Add(1)
		go func() {
			defer wg.Done()
			joinerOut, _ = memo.get(context.Background(), "k", refreshJoiner, countingScan(&scans))
		}()
		close(release)
		wg.Wait()
		if scans != 1 {
			t.Fatalf("refreshJoiner=%v: %d scans ran, want the joiner to coalesce into the in-flight scan", refreshJoiner, scans)
		}
		if joinerOut.ScanID != leaderOut.ScanID {
			t.Fatalf("refreshJoiner=%v: joiner got scan %s, leader %s — want one shared snapshot", refreshJoiner, joinerOut.ScanID, leaderOut.ScanID)
		}
	}
}

func TestUpgradeScanMemoFailedScanNotCached(t *testing.T) {
	memo, _ := newTestUpgradeScanMemo(time.Now())
	scanErr := errors.New("collection failed")
	if _, err := memo.get(context.Background(), "k", false, func(context.Context) (*upgradereadiness.ScanResults, error) {
		return nil, scanErr
	}); !errors.Is(err, scanErr) {
		t.Fatalf("failed scan error = %v, want %v", err, scanErr)
	}
	scans := 0
	out, err := memo.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || out.FromCache || scans != 1 {
		t.Fatalf("get after failure = fromCache=%v scans=%d err=%v, want a fresh scan (failures are not cached)", out.FromCache, scans, err)
	}
}

func TestUpgradeScanMemoWaiterGetsLeaderError(t *testing.T) {
	memo, _ := newTestUpgradeScanMemo(time.Now())
	scanErr := errors.New("leader canceled")
	entry := &upgradeScanEntry{done: make(chan struct{})}
	memo.entries["k"] = entry
	go func() {
		// Complete the in-flight scan exactly as an errored leader does.
		memo.mu.Lock()
		entry.err = scanErr
		delete(memo.entries, "k")
		close(entry.done)
		memo.mu.Unlock()
	}()
	if _, err := memo.waitForEntry(context.Background(), entry); !errors.Is(err, scanErr) {
		t.Fatalf("waiter error = %v, want the leader's error (no poisoned entry, no silent success)", err)
	}
}

func TestUpgradeScanMemoWaiterHonorsContextCancellation(t *testing.T) {
	memo, _ := newTestUpgradeScanMemo(time.Now())
	entry := &upgradeScanEntry{done: make(chan struct{})}
	memo.entries["k"] = entry
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := memo.waitForEntry(ctx, entry); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
	}
}

func TestUpgradeScanMemoSeparateInstancesDoNotShareEntries(t *testing.T) {
	memoA, _ := newTestUpgradeScanMemo(time.Now())
	memoB, _ := newTestUpgradeScanMemo(time.Now())
	scans := 0
	first, err := memoA.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || first.FromCache || scans != 1 {
		t.Fatalf("memoA scan = fromCache=%v scans=%d err=%v", first.FromCache, scans, err)
	}
	second, err := memoB.get(context.Background(), "k", false, countingScan(&scans))
	if err != nil || second.FromCache || scans != 2 || second.ScanID == first.ScanID {
		t.Fatalf("memoB scan = fromCache=%v scans=%d scanID=%s err=%v, want fresh scan isolated from memoA", second.FromCache, scans, second.ScanID, err)
	}
}

func TestUpgradeScanKeySeparatesIdentityTargetAndScope(t *testing.T) {
	base := upgradeScanKey(&auth.User{Username: "alice"}, "1.34", nil)
	for name, other := range map[string]string{
		"different user":       upgradeScanKey(&auth.User{Username: "bob"}, "1.34", nil),
		"different groups":     upgradeScanKey(&auth.User{Username: "alice", Groups: []string{"admins"}}, "1.34", nil),
		"different target":     upgradeScanKey(&auth.User{Username: "alice"}, "1.35", nil),
		"namespace ceiling":    upgradeScanKey(&auth.User{Username: "alice"}, "1.34", []string{"team-a"}),
		"no-access vs cluster": upgradeScanKey(&auth.User{Username: "alice"}, "1.34", []string{}),
		// User-token mode: same Kubernetes identity, different Hub groups.
		"different hub groups": upgradeScanKey(&auth.User{Username: "alice", HubGroups: []string{"radar:member"}}, "1.34", nil),
	} {
		if other == base {
			t.Fatalf("%s produced the same memo key — identities would share scans", name)
		}
	}
	if upgradeScanKey(&auth.User{Username: "alice"}, "1.34", []string{"b", "a"}) != upgradeScanKey(&auth.User{Username: "alice"}, "1.34", []string{"a", "b"}) {
		t.Fatal("namespace order changed the memo key — the same ceiling would fork the memo")
	}
	member := upgradeScanKey(&auth.User{Username: "alice", HubGroups: []string{"radar:member"}}, "1.34", nil)
	if member == upgradeScanKey(&auth.User{Username: "alice", HubGroups: []string{"radar:owner"}}, "1.34", nil) {
		t.Fatal("a member and an owner on one Kubernetes identity share the memo key")
	}
	if upgradeScanKey(&auth.User{Username: "alice", Groups: []string{"dev", "ops"}}, "1.34", nil) != upgradeScanKey(&auth.User{Username: "alice", Groups: []string{"ops", "dev"}}, "1.34", nil) {
		t.Fatal("group order changed the memo key — the same identity would fork the memo")
	}
}

func TestUpgradeScanMemoSweepsExpiredEntriesAcrossKeys(t *testing.T) {
	// The key contains the caller-controlled target: without the sweep, a
	// caller iterating targets would retain one ScanResults per key until the
	// integration set is retired.
	memo, clock := newTestUpgradeScanMemo(time.Now())
	scans := 0
	if _, err := memo.get(context.Background(), "target-a", false, countingScan(&scans)); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(memo.ttl + time.Second)
	if _, err := memo.get(context.Background(), "target-b", false, countingScan(&scans)); err != nil {
		t.Fatal(err)
	}
	memo.mu.Lock()
	_, stale := memo.entries["target-a"]
	size := len(memo.entries)
	memo.mu.Unlock()
	if stale || size != 1 {
		t.Fatalf("after TTL, entries=%d staleRetained=%v — expired keys must be swept, not retained until context switch", size, stale)
	}
}

func TestUpgradeScanMemoCapsEntryCardinality(t *testing.T) {
	memo, _ := newTestUpgradeScanMemo(time.Now())
	memo.maxEntries = 3
	scans := 0
	for _, key := range []string{"t1", "t2", "t3", "t4", "t5"} {
		if _, err := memo.get(context.Background(), key, false, countingScan(&scans)); err != nil {
			t.Fatal(err)
		}
	}
	memo.mu.Lock()
	size := len(memo.entries)
	_, newest := memo.entries["t5"]
	memo.mu.Unlock()
	if size > 3 || !newest {
		t.Fatalf("entries=%d newestRetained=%v — cardinality must stay capped with earliest-expiry eviction", size, newest)
	}
}

func TestUpgradeScanMemoCapHoldsUnderConcurrentDistinctKeys(t *testing.T) {
	// Insert-time eviction alone is bypassable: while a burst of distinct
	// keys is in flight there is no completed victim to evict, and each
	// completion then stores a full ScanResults. Completion must re-enforce
	// the cap so stored blobs stay bounded.
	memo, _ := newTestUpgradeScanMemo(time.Now())
	memo.maxEntries = 2
	memo.scanSlots = make(chan struct{}, 8)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = memo.get(context.Background(), fmt.Sprintf("t%d", i), false, func(context.Context) (*upgradereadiness.ScanResults, error) {
				<-release
				return &upgradereadiness.ScanResults{}, nil
			})
		}(i)
	}
	for {
		memo.mu.Lock()
		pending := len(memo.entries)
		memo.mu.Unlock()
		if pending == 6 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	memo.mu.Lock()
	completed := 0
	for _, entry := range memo.entries {
		if entry.results != nil {
			completed++
		}
	}
	size := len(memo.entries)
	memo.mu.Unlock()
	if completed > memo.maxEntries || size > memo.maxEntries {
		t.Fatalf("after burst: entries=%d completed-with-results=%d, want both ≤ cap %d", size, completed, memo.maxEntries)
	}
}

func TestUpgradeScanMemoBoundsCrossKeyConcurrency(t *testing.T) {
	memo, _ := newTestUpgradeScanMemo(time.Now())
	memo.scanSlots = make(chan struct{}, 1)
	inFlight := make(chan struct{}, 8)
	release := make(chan struct{})
	var maxSeen sync.Mutex
	peak := 0
	scan := func(context.Context) (*upgradereadiness.ScanResults, error) {
		inFlight <- struct{}{}
		maxSeen.Lock()
		if n := len(inFlight); n > peak {
			peak = n
		}
		maxSeen.Unlock()
		<-release
		<-inFlight
		return &upgradereadiness.ScanResults{}, nil
	}
	var wg sync.WaitGroup
	for _, key := range []string{"t1", "t2", "t3"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			if _, err := memo.get(context.Background(), key, false, scan); err != nil {
				t.Errorf("get(%s): %v", key, err)
			}
		}(key)
	}
	go func() {
		// Let the queue form, then release everyone; slots serialize them.
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()
	wg.Wait()
	if peak > 1 {
		t.Fatalf("peak concurrent scans = %d, want distinct keys serialized by the slots", peak)
	}
}

func TestUpgradeScanMemoObservedAtIsCollectionStartNotQueueTime(t *testing.T) {
	memo, clock := newTestUpgradeScanMemo(time.Now())
	memo.scanSlots = make(chan struct{}, 1)
	memo.scanSlots <- struct{}{}
	queuedAt := *clock
	type res struct {
		out ScanOutcome
		err error
	}
	result := make(chan res, 1)
	go func() {
		out, err := memo.get(context.Background(), "k", false, func(context.Context) (*upgradereadiness.ScanResults, error) {
			return &upgradereadiness.ScanResults{}, nil
		})
		result <- res{out, err}
	}()
	waitForQueuedLeader(t, memo, "k")
	*clock = clock.Add(30 * time.Second)
	<-memo.scanSlots
	got := <-result
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !got.out.ObservedAt.Equal(queuedAt.Add(30 * time.Second)) {
		t.Fatalf("observedAt = %v (queued at %v), want the collection start after the 30s slot wait — queue time would overstate staleness", got.out.ObservedAt, queuedAt)
	}
}

// waitForQueuedLeader blocks until the key's leader entry exists, i.e. the
// goroutine has passed insertion and is queueing on the scan slots.
func waitForQueuedLeader(t *testing.T, memo *Memo, key string) {
	t.Helper()
	for range 200 {
		memo.mu.Lock()
		_, ok := memo.entries[key]
		memo.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("leader never queued")
}
