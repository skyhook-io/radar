package upgrade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

const (
	// upgradeScanMemoTTL absorbs an agent's follow-up check expansions of one
	// scan; fix-then-rescan loops use refresh instead of waiting it out.
	upgradeScanMemoTTL = 60 * time.Second
	// upgradeScanRefreshCooldown bounds how often refresh can force a full
	// live collection per key — within it, refresh returns the newest
	// completed scan. Enforced control, not description guidance.
	upgradeScanRefreshCooldown = 5 * time.Second
	// upgradeScanMemoMaxEntries bounds memo cardinality: the key contains the
	// caller-controlled target (any forward minor validates), so without a cap
	// a caller iterating targets would retain one full ScanResults per key.
	// Completed entries beyond the cap are evicted earliest-expiry-first;
	// in-flight entries are never evicted.
	upgradeScanMemoMaxEntries = 32
	// upgradeScanMaxConcurrent bounds live collections across ALL keys —
	// single-flight only dedupes within one key, and distinct targets are
	// distinct keys. Excess leaders wait; the pre-memo endpoint had no bound
	// at all, so this is strictly tighter than the status quo.
	upgradeScanMaxConcurrent = 2
)

var (
	// ErrScanNotReady mirrors the cache-not-initialized 503.
	ErrScanNotReady = errors.New("cluster cache not initialized")
)

// ScanOutcome is one served scan snapshot. ObservedAt is when the
// underlying scan started — a memoized outcome keeps the original stamp so
// staleness stays visible. ScanID identifies the snapshot for paging
// consumers.
type ScanOutcome struct {
	Results    *upgradereadiness.ScanResults
	ObservedAt time.Time
	ScanID     string
	FromCache  bool
}

type upgradeScanEntry struct {
	done      chan struct{}
	startedAt time.Time
	// Written by the leader before done closes:
	results     *upgradereadiness.ScanResults
	err         error
	scanID      string
	completedAt time.Time
	expiresAt   time.Time
}

// Memo memoizes completed ScanResults per (identity, target, namespace-ceiling)
// for one connection's integration set, with single-flight per key: concurrent
// callers — refresh included — join the in-flight scan rather than fanning out
// live collections.
type Memo struct {
	mu         sync.Mutex
	entries    map[string]*upgradeScanEntry
	ttl        time.Duration
	cooldown   time.Duration
	maxEntries int
	scanSlots  chan struct{}
	now        func() time.Time
}

func NewMemo() *Memo {
	return &Memo{
		entries:    map[string]*upgradeScanEntry{},
		ttl:        upgradeScanMemoTTL,
		cooldown:   upgradeScanRefreshCooldown,
		maxEntries: upgradeScanMemoMaxEntries,
		scanSlots:  make(chan struct{}, upgradeScanMaxConcurrent),
		now:        time.Now,
	}
}

// upgradeScanKey distinguishes a nil (cluster-wide) ceiling from an empty
// (no-access) one, and is order-insensitive in namespaces and groups. Groups
// are part of the identity even though the SAR caches key on username alone:
// per-kind grants can differ between two requests carrying the same username
// with different group sets (forwarded-identity setups), and a whole scan is a
// far bigger privileged blob than one cached SAR verdict.
// upgradeScanKey keys a scan by the full identity, Hub groups included: the
// scan's checks refuse blocked namespaces by those, so two people on one
// Kubernetes identity can get different results.
func upgradeScanKey(user *auth.User, target string, namespaces []string) string {
	identity := ""
	if user != nil {
		identity = pkgauth.UserIdentityCacheKey(user)
	}
	scope := "\x02cluster-wide"
	if namespaces != nil {
		sorted := append([]string(nil), namespaces...)
		slices.Sort(sorted)
		scope = strings.Join(sorted, "\x01")
	}
	return identity + "\x00" + target + "\x00" + scope
}

func newUpgradeScanID() string {
	raw := make([]byte, 8)
	// crypto/rand.Read cannot fail as of Go 1.24 — it aborts the process
	// instead of returning an error, so there is no fallback path that could
	// hand two snapshots the same id.
	_, _ = rand.Read(raw)
	return "sc_" + hex.EncodeToString(raw)
}

func (m *Memo) get(ctx context.Context, key string, refresh bool, scan func(context.Context) (*upgradereadiness.ScanResults, error)) (ScanOutcome, error) {
	m.mu.Lock()
	now := m.now()
	m.sweepLocked(now)
	if entry := m.entries[key]; entry != nil {
		select {
		case <-entry.done:
			fresh := entry.err == nil && now.Before(entry.expiresAt)
			if fresh && (!refresh || now.Sub(entry.completedAt) < m.cooldown) {
				out := m.outcomeLocked(entry, true)
				m.mu.Unlock()
				return out, nil
			}
			// Expired or refresh past the cooldown:
			// fall through and become the leader of a new scan.
		default:
			// In-flight: join it. Refresh joins too — a scan already running
			// is at least as fresh as one started now.
			m.mu.Unlock()
			return m.waitForEntry(ctx, entry)
		}
	}

	leader := &upgradeScanEntry{done: make(chan struct{}), startedAt: now}
	m.entries[key] = leader
	m.evictOverCapLocked()
	m.mu.Unlock()

	results, err := m.runBoundedScan(ctx, leader, scan)

	m.mu.Lock()
	completed := m.now()
	leader.err = err
	if err == nil {
		leader.results = results
		leader.scanID = newUpgradeScanID()
		leader.completedAt = completed
		leader.expiresAt = completed.Add(m.ttl)
	} else if m.entries[key] == leader {
		// Failed scans are not cached — waiters get the error, the next caller
		// scans fresh.
		delete(m.entries, key)
	}
	out := m.outcomeLocked(leader, false)
	close(leader.done)
	// Insert-time eviction can find no completed victim when a burst of
	// distinct keys is still in flight; re-enforcing at completion is what
	// keeps stored ScanResults blobs — the actual memory — capped.
	m.evictOverCapLocked()
	m.mu.Unlock()

	if err != nil {
		return ScanOutcome{}, err
	}
	return out, nil
}

// sweepLocked drops expired or failed completed entries — without it, distinct
// keys (the target is caller-controlled) would retain their ScanResults until
// the integration set is retired. In-flight entries are left for their leaders
// to settle.
func (m *Memo) sweepLocked(now time.Time) {
	for key, entry := range m.entries {
		select {
		case <-entry.done:
			if entry.err != nil || !now.Before(entry.expiresAt) {
				delete(m.entries, key)
			}
		default:
		}
	}
}

// evictOverCapLocked bounds memo cardinality by dropping completed entries
// earliest-expiry-first. In-flight entries are never evicted — their leaders
// hold the done channel — but they carry no results, so their footprint is
// small and their count is bounded by the scan-slot queue in practice.
func (m *Memo) evictOverCapLocked() {
	for len(m.entries) > m.maxEntries {
		victimKey := ""
		var victim *upgradeScanEntry
		for key, entry := range m.entries {
			select {
			case <-entry.done:
				if victim == nil || entry.expiresAt.Before(victim.expiresAt) {
					victimKey, victim = key, entry
				}
			default:
			}
		}
		if victim == nil {
			return
		}
		delete(m.entries, victimKey)
	}
}

// runBoundedScan gates the live collection behind the concurrency slots.
// Single-flight already dedupes per key; this bounds distinct keys (distinct
// targets) from fanning out unbounded concurrent collections. startedAt is
// re-stamped once the slot is acquired so ObservedAt reports when evidence
// collection actually began rather than when the request joined the queue.
func (m *Memo) runBoundedScan(ctx context.Context, leader *upgradeScanEntry, scan func(context.Context) (*upgradereadiness.ScanResults, error)) (*upgradereadiness.ScanResults, error) {
	select {
	case m.scanSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-m.scanSlots }()
	m.mu.Lock()
	// Only the leader writes entry fields before done closes, and waiters
	// don't read them until it does, so re-stamping under mu is safe.
	leader.startedAt = m.now()
	m.mu.Unlock()
	return scan(ctx)
}

func (m *Memo) waitForEntry(ctx context.Context, entry *upgradeScanEntry) (ScanOutcome, error) {
	select {
	case <-entry.done:
	case <-ctx.Done():
		return ScanOutcome{}, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry.err != nil {
		return ScanOutcome{}, entry.err
	}
	return m.outcomeLocked(entry, true), nil
}

func (m *Memo) outcomeLocked(entry *upgradeScanEntry, fromCache bool) ScanOutcome {
	return ScanOutcome{
		Results:    entry.results,
		ObservedAt: entry.startedAt,
		ScanID:     entry.scanID,
		FromCache:  fromCache,
	}
}

// ScanMemoized validates the target and serves the scan through memo, the
// bound connection's integration-set memo; nil (the set is not installed yet)
// is ErrScanNotReady. The HTTP handler and the MCP tool share it, so an
// agent's tier-2 expansions hit the tier-1 call's scan and a user's ordinary
// UI refetch within the TTL is free. Callers map the sentinel errors
// (upgradereadiness.ErrInvalidTargetVersion / ErrNonForwardTarget /
// ErrInvalidCurrentVersion, ErrScanNotReady) to their surface's error shape.
//
// ScanMemoized calls newAuthorizer with the captured connection context on
// every call, including memo hits.
//
// Results are shared across callers of the same key — treat the ScanResults
// as immutable; shape copies, never mutate in place.
func ScanMemoized(ctx context.Context, memo *Memo, newAuthorizer func(context.Context) EvidenceAuthorizer, targetVersion string, refresh bool) (ScanOutcome, error) {
	ctx = k8s.CaptureConnection(ctx)
	conn := k8s.ConnectionFrom(ctx)
	authz := newAuthorizer(ctx)
	if conn.ResourceCache() == nil {
		return ScanOutcome{}, ErrScanNotReady
	}
	currentVersion := k8s.ServerVersionFor(conn)
	resolvedTarget, err := upgradereadiness.EffectiveTarget(currentVersion, targetVersion)
	if err != nil {
		return ScanOutcome{}, err
	}
	targetVersion = resolvedTarget
	namespaces := authz.Namespaces()
	scan := func(ctx context.Context) (*upgradereadiness.ScanResults, error) {
		return runUpgradeReadinessScan(ctx, authz, namespaces, currentVersion, targetVersion)
	}
	if memo == nil {
		return ScanOutcome{}, ErrScanNotReady
	}
	key := upgradeScanKey(auth.UserFromContext(ctx), targetVersion, namespaces)
	return memo.get(ctx, key, refresh, scan)
}
