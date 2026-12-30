package server

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/pkg/auth"
)

func TestGitopsIssuesMemo_ComposesOncePerKeyWithinTTL(t *testing.T) {
	m := newGitopsIssuesMemo(time.Minute)
	calls := 0
	compose := func() ([]issues.Issue, []issues.Issue) {
		calls++
		return []issues.Issue{{ID: "a"}}, nil
	}
	alice := gitopsIssuesMemoKey(&auth.User{Username: "alice", Groups: []string{"b", "a"}}, []string{"prod", "dev"})
	aliceAgain := gitopsIssuesMemoKey(&auth.User{Username: "alice", Groups: []string{"a", "b"}}, []string{"dev", "prod"})
	bob := gitopsIssuesMemoKey(&auth.User{Username: "bob"}, []string{"prod", "dev"})
	if gitopsIssuesMemoKey(&auth.User{Username: "alice", HubGroups: []string{"radar:member"}}, nil) == gitopsIssuesMemoKey(&auth.User{Username: "alice", HubGroups: []string{"radar:owner"}}, nil) {
		t.Fatal("a member and an owner on one Kubernetes identity share the memo key")
	}

	m.load(alice, compose)
	m.load(aliceAgain, compose)
	if calls != 1 {
		t.Fatalf("same user + namespaces (any order) must share one composition, got %d calls", calls)
	}
	m.load(bob, compose)
	if calls != 2 {
		t.Fatalf("a different user must not read another user's composition, got %d calls", calls)
	}
	m.clear()
	m.load(alice, compose)
	if calls != 3 {
		t.Fatalf("clear must drop entries, got %d calls", calls)
	}
}

func TestGitopsIssuesMemo_DisabledComposesEveryTime(t *testing.T) {
	var m *gitopsIssuesMemo
	calls := 0
	compose := func() ([]issues.Issue, []issues.Issue) { calls++; return nil, nil }
	m.load("k", compose)
	m.load("k", compose)
	if calls != 2 {
		t.Fatalf("nil memo must compose inline, got %d calls", calls)
	}
}

func TestGitopsIssuesMemo_SweepsExpiredBelowCapAndEvictsOldestAtCap(t *testing.T) {
	m := newGitopsIssuesMemo(time.Minute)
	m.maxEntries = 4
	compose := func() ([]issues.Issue, []issues.Issue) {
		return []issues.Issue{{ID: "i1"}}, []issues.Issue{{ID: "i1"}}
	}

	// Seed 3 expired entries (well below cap) and verify a single fresh insert
	// sweeps all of them immediately.
	past := time.Now().Add(-time.Second)
	m.mu.Lock()
	for i := range 3 {
		m.entries[fmt.Sprintf("expired-%d", i)] = gitopsIssuesEntry{expiresAt: past}
	}
	m.mu.Unlock()

	m.load("fresh-0", compose)
	m.mu.Lock()
	got := len(m.entries)
	m.mu.Unlock()
	if got != 1 {
		t.Fatalf("after TTL sweep len(entries) = %d, want 1", got)
	}

	// Fill past cap with monotonic expiry order; only the oldest entries should
	// be evicted while the newest 4 remain cached.
	base := time.Now().Add(time.Minute)
	m.mu.Lock()
	m.entries = map[string]gitopsIssuesEntry{
		"k-0": {expiresAt: base.Add(1 * time.Second)},
		"k-1": {expiresAt: base.Add(2 * time.Second)},
		"k-2": {expiresAt: base.Add(3 * time.Second)},
		"k-3": {expiresAt: base.Add(4 * time.Second)},
	}
	m.mu.Unlock()

	m.load("k-4", compose)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) != 4 {
		t.Fatalf("len(entries) = %d, want 4", len(m.entries))
	}
	if _, ok := m.entries["k-0"]; ok {
		t.Fatal("oldest entry k-0 was not evicted")
	}
	for _, keep := range []string{"k-1", "k-2", "k-3", "k-4"} {
		if _, ok := m.entries[keep]; !ok {
			t.Fatalf("expected entry %q to remain cached", keep)
		}
	}
}

func TestGitopsIssuesMemo_InFlightCoalescesAcrossEviction(t *testing.T) {
	m := newGitopsIssuesMemo(time.Minute)
	m.maxEntries = 4

	started := make(chan struct{})
	release := make(chan struct{})
	var blockedCalls atomic.Int32

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.load("blocked", func() ([]issues.Issue, []issues.Issue) {
			blockedCalls.Add(1)
			close(started)
			<-release
			return []issues.Issue{{ID: "shared"}}, nil
		})
	}()
	<-started

	// Force repeated cap evictions while "blocked" is in flight.
	for i := range 10 {
		m.load(fmt.Sprintf("other-%d", i), func() ([]issues.Issue, []issues.Issue) {
			return []issues.Issue{{ID: "other"}}, nil
		})
	}

	// A second caller for "blocked" must join the original in-flight compose.
	var secondResult []issues.Issue
	wg.Add(1)
	go func() {
		defer wg.Done()
		secondResult, _ = m.load("blocked", func() ([]issues.Issue, []issues.Issue) {
			blockedCalls.Add(1)
			return []issues.Issue{{ID: "duplicate"}}, nil
		})
	}()

	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := blockedCalls.Load(); got != 1 {
		t.Fatalf("blocked key composed %d times, want 1", got)
	}
	if len(secondResult) != 1 || secondResult[0].ID != "shared" {
		t.Fatalf("second caller got %+v, want shared result", secondResult)
	}
}

func TestGitopsIssuesMemo_ClearPreventsStaleRepopulation(t *testing.T) {
	m := newGitopsIssuesMemo(time.Minute)
	started := make(chan struct{})
	release := make(chan struct{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.load("alice", func() ([]issues.Issue, []issues.Issue) {
			close(started)
			<-release
			return []issues.Issue{{ID: "old-cluster"}}, nil
		})
	}()
	<-started

	// Simulate context switch while the old cluster's compose is still running.
	m.clear()

	// Post-switch caller must NOT coalesce with the pre-switch flight.
	postFlat, _ := m.load("alice", func() ([]issues.Issue, []issues.Issue) {
		return []issues.Issue{{ID: "new-cluster"}}, nil
	})
	if len(postFlat) != 1 || postFlat[0].ID != "new-cluster" {
		t.Fatalf("post-clear caller got %+v, want new-cluster", postFlat)
	}

	// Let the pre-switch compose finish; it must not overwrite the post-switch cache.
	close(release)
	<-done

	cachedFlat, _ := m.load("alice", func() ([]issues.Issue, []issues.Issue) {
		t.Fatal("expected post-switch entry to remain cached")
		return nil, nil
	})
	if len(cachedFlat) != 1 || cachedFlat[0].ID != "new-cluster" {
		t.Fatalf("cached entry after stale completion = %+v, want new-cluster", cachedFlat)
	}
}
