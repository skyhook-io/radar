package timeline

import (
	"context"
	"io/fs"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unique"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

type labelKV struct {
	k string
	v string
}

func internTimelineStr(s string) string {
	if s == "" {
		return ""
	}
	return unique.Make(s).Value()
}

func packLabels(m map[string]string) []labelKV {
	if len(m) == 0 {
		return nil
	}
	out := make([]labelKV, 0, len(m))
	for k, v := range m {
		out = append(out, labelKV{k: internTimelineStr(k), v: internTimelineStr(v)})
	}
	return out
}

func unpackLabels(kvs []labelKV) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		out[kv.k] = kv.v
	}
	return out
}

// storedEvent holds a TimelineEvent with its Labels map replaced by a compact
// interned key-value slice (~200-300 B saved per event vs per-event map headers
// and buckets). event.Labels is always nil in the ring; filters never read
// Labels, so Query/Identities match directly against &rec.event with zero
// allocations and unpack labels only for matched result rows.
type storedEvent struct {
	event  TimelineEvent
	labels []labelKV
}

func packEvent(ev TimelineEvent) storedEvent {
	labels := packLabels(ev.Labels)
	ev.Labels = nil
	ev.ClusterContext = internTimelineStr(ev.ClusterContext)
	ev.APIVersion = internTimelineStr(ev.APIVersion)
	ev.Kind = internTimelineStr(ev.Kind)
	ev.Namespace = internTimelineStr(ev.Namespace)
	ev.Source = EventSource(internTimelineStr(string(ev.Source)))
	ev.EventType = EventType(internTimelineStr(string(ev.EventType)))
	ev.Reason = internTimelineStr(ev.Reason)
	ev.HealthState = HealthState(internTimelineStr(string(ev.HealthState)))
	ev.OwnerEvidence = OwnerEvidence(internTimelineStr(string(ev.OwnerEvidence)))
	if ev.Owner != nil {
		o := *ev.Owner
		o.Kind = internTimelineStr(o.Kind)
		o.APIVersion = internTimelineStr(o.APIVersion)
		ev.Owner = &o
	}
	return storedEvent{
		event:  ev,
		labels: labels,
	}
}

func (se *storedEvent) toTimelineEvent() TimelineEvent {
	ev := se.event
	ev.Labels = unpackLabels(se.labels)
	return ev
}

// MemoryStore is an in-memory implementation of EventStore using a ring buffer.
// Suitable for local development and testing. Events are lost on restart.
type MemoryStore struct {
	closed        atomic.Bool
	records       []storedEvent
	maxSize       int
	head          int // next write position
	count         int
	lastSeq       int64 // arrival counter; every head write (incl. upsert re-append) takes the next value
	eventsEvicted bool
	// evictedThrough is the newest timestamp among events the ring has
	// overwritten. The ring evicts by arrival, not by event time, so the
	// boundary is the maximum, not the last evicted event's time.
	evictedThrough time.Time
	index          map[string]int // event id -> ring slot, for dedup + upsert
	mu             sync.RWMutex
	seenResources  map[string]bool
	seenMu         sync.RWMutex
	filterCache    map[string]*CompiledFilter

	// degradedReason, when non-empty, marks this store as a fallback for a
	// persistent backend that could not be opened. Set once at construction
	// before the store is published, so it needs no lock. Reported via Stats.
	degradedReason string
}

// NewMemoryStore creates a new in-memory event store
func NewMemoryStore(maxSize int) *MemoryStore {
	if maxSize <= 0 {
		maxSize = 1000
	}
	return &MemoryStore{
		records:       make([]storedEvent, 0, min(maxSize, 64)),
		maxSize:       maxSize,
		index:         make(map[string]int),
		seenResources: make(map[string]bool),
		filterCache:   make(map[string]*CompiledFilter),
	}
}

// NewDegradedMemoryStore returns an in-memory store that reports itself as a
// degraded fallback via Stats. Used when the configured persistent backend
// could not be opened, so the timeline stays alive (without persistence) for
// the session instead of the whole subsystem going dark.
func NewDegradedMemoryStore(maxSize int, reason string) *MemoryStore {
	m := NewMemoryStore(maxSize)
	m.degradedReason = reason
	return m
}

// Append adds a single event to the store
func (m *MemoryStore) Append(ctx context.Context, event TimelineEvent) error {
	return m.AppendBatch(ctx, []TimelineEvent{event})
}

// AppendBatch adds multiple events atomically
func (m *MemoryStore) AppendBatch(ctx context.Context, events []TimelineEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed.Load() {
		return fs.ErrClosed
	}
	for _, event := range events {
		m.appendLocked(event)
	}
	return nil
}

// appendLocked writes one event, collapsing duplicate ids so a relist/replay
// never produces two visible rows. An existing id from a mutable K8s Event
// (same uid, bumped count) vacates its old slot and re-appends at the head;
// an identical informer/historical id keeps the original row (same state,
// same first-observed timestamp).
func (m *MemoryStore) appendLocked(event TimelineEvent) {
	if event.ID != "" {
		if idx, ok := m.index[event.ID]; ok && m.records[idx].event.ID == event.ID {
			// K8s Events bump count/message on the same uid, but an out-of-order
			// older revision must not clobber a newer one.
			oldRec := &m.records[idx]
			if event.Source == SourceK8sEvent && oldRec.event.Source == SourceK8sEvent && !event.Timestamp.Before(oldRec.event.Timestamp) {
				// A bump that lost its enrichment (tombstone expired, object gone
				// from the live cache) must not erase what the row already knows;
				// a bump that carries enrichment wins as the fresher truth.
				if event.CreatedAt == nil {
					event.CreatedAt = oldRec.event.CreatedAt
				}
				if !OwnerReplacesOnUpsert(event) {
					event.Owner, event.OwnerEvidence = oldRec.event.Owner, oldRec.event.OwnerEvidence
				}
				preservedLabels := oldRec.labels
				// Vacate the old slot and re-append at head. Queries iterate by
				// ring position (newest insert first), so updating in place would
				// leave a count-bump buried at its stale recency; moving it to
				// head reflects the fresh timestamp. Keeps one live row per id.
				m.records[idx] = storedEvent{}
				delete(m.index, event.ID)
				if event.Labels == nil {
					m.writePackedAtHead(event, preservedLabels)
				} else {
					m.writeAtHead(event)
				}
			}
			return
		}
	}

	m.writeAtHead(event)
}

func (m *MemoryStore) writeAtHead(event TimelineEvent) {
	m.writePackedAtHead(event, packLabels(event.Labels))
}

// writePackedAtHead writes event at the head slot, advancing the ring. count
// tracks the window span behind head (holes left by upsert vacating are counted
// here and skipped on read), so the oldest live row is never scanned past.
func (m *MemoryStore) writePackedAtHead(event TimelineEvent, labels []labelKV) {
	m.lastSeq++
	event.Seq = m.lastSeq
	event.Labels = nil
	packed := packEvent(event)
	packed.labels = labels

	if len(m.records) < m.maxSize {
		if len(m.records) == cap(m.records) {
			var newCap int
			if cap(m.records) < 1024 {
				newCap = min(m.maxSize, max(64, cap(m.records)*2))
			} else {
				newCap = min(m.maxSize, cap(m.records)+cap(m.records)/2)
			}
			grown := make([]storedEvent, len(m.records), newCap)
			copy(grown, m.records)
			m.records = grown
		}
		slot := len(m.records)
		m.records = append(m.records, packed)
		if packed.event.ID != "" {
			m.index[packed.event.ID] = slot
		}
		m.count = len(m.records)
		m.head = m.count % m.maxSize
		return
	}

	// Drop the slot's current occupant from the index before overwriting it,
	// so a wrapped-over id can't leave a dangling mapping.
	if evicted := m.records[m.head]; evicted.event.ID != "" {
		m.eventsEvicted = true
		if evicted.event.Timestamp.After(m.evictedThrough) {
			m.evictedThrough = evicted.event.Timestamp
		}
		if idx, ok := m.index[evicted.event.ID]; ok && idx == m.head {
			delete(m.index, evicted.event.ID)
		}
	}

	m.records[m.head] = packed
	if packed.event.ID != "" {
		m.index[packed.event.ID] = m.head
	}
	m.head = (m.head + 1) % m.maxSize
	if m.count < m.maxSize {
		m.count++
	}
}

// Query retrieves events matching the given options
func (m *MemoryStore) Query(ctx context.Context, opts QueryOptions) ([]TimelineEvent, error) {
	// Get filter preset BEFORE acquiring the read lock to avoid deadlock
	// (getOrCompileFilter may acquire its own lock)
	var cf *CompiledFilter
	if opts.FilterPreset != "" {
		var err error
		cf, err = m.getOrCompileFilter(opts.FilterPreset)
		if err != nil {
			return nil, err
		}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	limit := opts.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 10000 {
		limit = 10000
	}

	// Large bounds are usually far from filled, so grow on demand instead of
	// preallocating the whole bound.
	results := make([]TimelineEvent, 0, min(limit, 256))
	skipped := 0

	// Delta reads (SinceSeq>0) page by ascending arrival order so a burst larger
	// than the limit isn't skipped: the server advances the client cursor by the
	// max seq in the page, so the next poll must resume from the lowest unseen
	// seq. Ring position tracks arrival order (each writeAtHead takes the next
	// seq), so oldest-first iteration yields ascending seq. Non-delta reads page
	// newest-first in arrival order unless ascending sequence order is explicit.
	deltaAscending := opts.SeqPaging || opts.SinceSeq > 0 || opts.SequenceOrder == SequenceOrderAscending

	ringLen := len(m.records)
	for i := 0; i < m.count && len(results) < limit; i++ {
		var idx int
		if deltaAscending {
			idx = (m.head - m.count + i + ringLen) % ringLen
		} else {
			idx = (m.head - 1 - i + ringLen) % ringLen
		}
		rec := &m.records[idx]

		// Skip empty records
		if rec.event.ID == "" {
			continue
		}

		// Apply filters directly against the stored event (filters never read Labels).
		if !m.matchesFilters(&rec.event, opts, cf) {
			continue
		}

		// Handle offset
		if opts.Offset > 0 && skipped < opts.Offset {
			skipped++
			continue
		}

		results = append(results, rec.toTimelineEvent())
	}

	return results, nil
}

// GetEvent retrieves a single event by ID
func (m *MemoryStore) GetEvent(ctx context.Context, id string) (*TimelineEvent, error) {
	if id == "" {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	if idx, ok := m.index[id]; ok && idx >= 0 && idx < len(m.records) && m.records[idx].event.ID == id {
		event := m.records[idx].toTimelineEvent()
		return &event, nil
	}
	return nil, nil
}

// MarkResourceSeen records that a resource has been seen
func (m *MemoryStore) MarkResourceSeen(clusterContext, group, kind, namespace, name string) {
	m.seenMu.Lock()
	defer m.seenMu.Unlock()
	m.seenResources[SeenResourceKey(clusterContext, group, kind, namespace, name)] = true
}

// IsResourceSeen checks if a resource has been seen before
func (m *MemoryStore) IsResourceSeen(clusterContext, group, kind, namespace, name string) bool {
	m.seenMu.RLock()
	defer m.seenMu.RUnlock()
	return m.seenResources[SeenResourceKey(clusterContext, group, kind, namespace, name)]
}

// ClearResourceSeen removes a resource from the seen set
func (m *MemoryStore) ClearResourceSeen(clusterContext, group, kind, namespace, name string) {
	m.seenMu.Lock()
	defer m.seenMu.Unlock()
	delete(m.seenResources, SeenResourceKey(clusterContext, group, kind, namespace, name))
}

// Stats returns storage statistics
func (m *MemoryStore) Stats() StoreStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	m.seenMu.RLock()
	defer m.seenMu.RUnlock()

	var oldest, newest time.Time
	var oldestSeq, newestSeq int64
	// count is the ring window span, which can include holes left by upsert
	// vacating a slot — count live records instead of reporting the span.
	var total int64
	ringLen := len(m.records)
	for i := 0; i < m.count; i++ {
		idx := (m.head - 1 - i + ringLen) % ringLen
		ev := &m.records[idx].event
		if ev.ID == "" {
			continue
		}
		total++
		if newest.IsZero() || ev.Timestamp.After(newest) {
			newest = ev.Timestamp
		}
		if oldest.IsZero() || ev.Timestamp.Before(oldest) {
			oldest = ev.Timestamp
		}
		if oldestSeq == 0 || ev.Seq < oldestSeq {
			oldestSeq = ev.Seq
		}
		if ev.Seq > newestSeq {
			newestSeq = ev.Seq
		}
	}

	return StoreStats{
		TotalEvents:    total,
		OldestEvent:    oldest,
		NewestEvent:    newest,
		OldestSeq:      oldestSeq,
		NewestSeq:      newestSeq,
		MaxEvents:      m.maxSize,
		EventsEvicted:  m.eventsEvicted,
		SeenResources:  len(m.seenResources),
		Degraded:       m.degradedReason != "",
		DegradedReason: m.degradedReason,
	}
}

// EvictedThrough implements EvictionBoundary.
func (m *MemoryStore) EvictedThrough() time.Time {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.evictedThrough
}

// RetentionConfig implements RetentionConfig without scanning the ring.
func (m *MemoryStore) RetentionConfig() (time.Duration, int) {
	return 0, m.maxSize
}

// Close releases any resources held by the store
func (m *MemoryStore) Close() error {
	m.closed.Store(true)
	return nil
}

// OwnedUIDs returns the distinct UIDs of resources whose rows name one of
// ownerUIDs as their owner.
func (m *MemoryStore) OwnedUIDs(ctx context.Context, clusterContext string, ownerUIDs []string, limit int) ([]string, error) {
	if len(ownerUIDs) == 0 || limit <= 0 {
		return nil, nil
	}
	owners := make(map[string]bool, len(ownerUIDs))
	for _, uid := range ownerUIDs {
		if uid != "" {
			owners[uid] = true
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[string]bool{}
	var out []string
	ringLen := len(m.records)
	for i := 0; i < m.count && len(out) < limit; i++ {
		ev := &m.records[(m.head-1-i+ringLen)%ringLen].event
		if ev.ID == "" || ev.UID == "" || ev.Owner == nil || !owners[ev.Owner.UID] {
			continue
		}
		if clusterContext != "" && ev.ClusterContext != clusterContext {
			continue
		}
		if !seen[ev.UID] {
			seen[ev.UID] = true
			out = append(out, ev.UID)
		}
	}
	return out, nil
}

// Identities returns the distinct resources the rows matching q were about.
func (m *MemoryStore) Identities(ctx context.Context, q IdentityQuery, limit int) ([]Identity, error) {
	if limit <= 0 {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[Identity]bool{}
	var out []Identity
	ringLen := len(m.records)
	for i := 0; i < m.count && len(out) < limit; i++ {
		ev := &m.records[(m.head-1-i+ringLen)%ringLen].event
		if ev.ID == "" || !q.Matches(ev) {
			continue
		}
		id := Identity{APIVersion: ev.APIVersion, Kind: ev.Kind, Name: ev.Name, UID: ev.UID}
		if ev.Owner != nil {
			id.OwnerUID = ev.Owner.UID
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// matchesFilters checks if an event matches the query filters
func (m *MemoryStore) matchesFilters(event *TimelineEvent, opts QueryOptions, cf *CompiledFilter) bool {
	// Apply compiled filter preset
	if cf != nil && !cf.Matches(event) {
		return false
	}

	// Apply individual filters (these override preset if both specified)
	if opts.ClusterContext != "" && event.ClusterContext != opts.ClusterContext {
		return false
	}

	if (opts.SeqPaging || opts.SinceSeq > 0) && event.Seq <= opts.SinceSeq {
		return false
	}

	if opts.UntilSeq > 0 && event.Seq >= opts.UntilSeq {
		return false
	}

	if !opts.Since.IsZero() && event.Timestamp.Before(opts.Since) {
		return false
	}

	if !opts.Until.IsZero() && event.Timestamp.After(opts.Until) {
		return false
	}

	if len(opts.Namespaces) > 0 {
		found := slices.Contains(opts.Namespaces, event.Namespace)
		if !found {
			return false
		}
	}

	if len(opts.Kinds) > 0 {
		found := slices.Contains(opts.Kinds, event.Kind)
		if !found {
			return false
		}
	}

	if opts.RequireAPIVersion && event.APIVersion == "" {
		return false
	}
	if len(opts.APIGroups) > 0 && event.APIVersion != "" {
		if !slices.Contains(opts.APIGroups, resourceid.GroupFromAPIVersion(event.APIVersion)) {
			return false
		}
	}

	if len(opts.Names) > 0 {
		found := slices.Contains(opts.Names, event.Name)
		if !found {
			return false
		}
	}

	if len(opts.Sources) > 0 {
		found := slices.Contains(opts.Sources, event.Source)
		if !found {
			return false
		}
	}

	if len(opts.EventTypes) > 0 {
		found := slices.Contains(opts.EventTypes, event.EventType)
		if !found {
			return false
		}
	}
	if len(opts.Reasons) > 0 && !slices.Contains(opts.Reasons, event.Reason) {
		return false
	}

	if opts.ExcludeDeleted && event.EventType == EventTypeDelete {
		return false
	}

	if !opts.Scope.Matches(event) {
		return false
	}

	// Handle IncludeManaged
	// If opts.IncludeManaged is true, it overrides the preset's IncludeManaged setting
	// This allows queries to explicitly request managed resources even with "default" preset
	if event.IsManaged() && !opts.IncludeManaged {
		// Check preset's IncludeManaged if a preset is applied
		if cf != nil && cf.preset != nil && !cf.preset.IncludeManaged {
			return false
		}
		// If no preset, exclude managed by default
		if cf == nil {
			return false
		}
	}

	// Handle IncludeK8sEvents
	if !opts.IncludeK8sEvents && event.Source == SourceK8sEvent {
		return false
	}

	return true
}

// getOrCompileFilter returns a cached compiled filter or compiles a new one
func (m *MemoryStore) getOrCompileFilter(presetName string) (*CompiledFilter, error) {
	m.mu.RLock()
	if cf, ok := m.filterCache[presetName]; ok {
		m.mu.RUnlock()
		return cf, nil
	}
	m.mu.RUnlock()

	presets := DefaultFilterPresets()
	preset, ok := presets[presetName]
	if !ok {
		return nil, nil // Unknown preset - no filtering
	}

	cf, err := CompileFilter(&preset)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.filterCache[presetName] = cf
	m.mu.Unlock()

	return cf, nil
}

// Note: groupEvents and helpers are defined in grouping.go
