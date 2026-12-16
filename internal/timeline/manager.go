package timeline

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"

	corev1 "k8s.io/api/core/v1"

	pkgtimeline "github.com/skyhook-io/radar/pkg/timeline"
)

// Re-export types from pkg/timeline so callers don't need to change imports.
type (
	// Core types
	EventSource   = pkgtimeline.EventSource
	EventType     = pkgtimeline.EventType
	HealthState   = pkgtimeline.HealthState
	TimelineEvent = pkgtimeline.TimelineEvent
	FilterPreset  = pkgtimeline.FilterPreset

	// Store types
	EventStore       = pkgtimeline.EventStore
	QueryOptions     = pkgtimeline.QueryOptions
	ResourceScope    = pkgtimeline.ResourceScope
	IdentityQuery    = pkgtimeline.IdentityQuery
	Identity         = pkgtimeline.Identity
	SequenceOrder    = pkgtimeline.SequenceOrder
	StoreStats       = pkgtimeline.StoreStats
	CompiledFilter   = pkgtimeline.CompiledFilter
	EvictionBoundary = pkgtimeline.EvictionBoundary
	RetentionConfig  = pkgtimeline.RetentionConfig

	// Config types
	StoreType   = pkgtimeline.StoreType
	StoreConfig = pkgtimeline.StoreConfig

	// k8score alias chain
	OwnerInfo     = pkgtimeline.OwnerInfo
	OwnerEvidence = pkgtimeline.OwnerEvidence
	DiffInfo      = pkgtimeline.DiffInfo
	FieldChange   = pkgtimeline.FieldChange

	// Tombstone cache types
	TombstoneCache = pkgtimeline.TombstoneCache
	TombstoneEntry = pkgtimeline.TombstoneEntry
)

// Re-export constants from pkg/timeline.
const (
	// Owner evidence and scope
	OwnerObserved      = pkgtimeline.OwnerObserved
	OwnerReconstructed = pkgtimeline.OwnerReconstructed
	OwnerEnriched      = pkgtimeline.OwnerEnriched
	OwnerMissed        = pkgtimeline.OwnerMissed
	OwnerUnidentified  = pkgtimeline.OwnerUnidentified

	// EventSource constants
	SourceInformer          = pkgtimeline.SourceInformer
	SequenceOrderAscending  = pkgtimeline.SequenceOrderAscending
	SequenceOrderDescending = pkgtimeline.SequenceOrderDescending
	SourceK8sEvent          = pkgtimeline.SourceK8sEvent
	SourceHistorical        = pkgtimeline.SourceHistorical

	// EventType constants
	EventTypeAdd     = pkgtimeline.EventTypeAdd
	EventTypeUpdate  = pkgtimeline.EventTypeUpdate
	EventTypeDelete  = pkgtimeline.EventTypeDelete
	EventTypeNormal  = pkgtimeline.EventTypeNormal
	EventTypeWarning = pkgtimeline.EventTypeWarning

	// Reason constants
	ReasonRecreated          = pkgtimeline.ReasonRecreated
	ReasonRunningCodeChanged = pkgtimeline.ReasonRunningCodeChanged

	// HealthState constants
	HealthHealthy   = pkgtimeline.HealthHealthy
	HealthDegraded  = pkgtimeline.HealthDegraded
	HealthUnhealthy = pkgtimeline.HealthUnhealthy
	HealthNeutral   = pkgtimeline.HealthNeutral
	HealthUnknown   = pkgtimeline.HealthUnknown

	// GroupingMode constants

	// StoreType constants
	StoreTypeMemory   = pkgtimeline.StoreTypeMemory
	StoreTypeSQLite   = pkgtimeline.StoreTypeSQLite
	StoreTypePostgres = pkgtimeline.StoreTypePostgres
)

// Re-export functions from pkg/timeline.

func DefaultFilterPresets() map[string]FilterPreset { return pkgtimeline.DefaultFilterPresets() }
func DefaultQueryOptions() QueryOptions             { return pkgtimeline.DefaultQueryOptions() }
func DefaultStoreConfig() StoreConfig               { return pkgtimeline.DefaultStoreConfig() }
func CompileFilter(preset *FilterPreset) (*CompiledFilter, error) {
	return pkgtimeline.CompileFilter(preset)
}
func SeenResourceKey(clusterContext, group, kind, namespace, name string) string {
	return pkgtimeline.SeenResourceKey(clusterContext, group, kind, namespace, name)
}

// Converter functions.
func NewInformerEvent(kind, apiVersion, namespace, name, uid, resourceVersion string, operation EventType, healthState HealthState, diff *DiffInfo, owner *OwnerInfo, labels map[string]string, createdAt *time.Time) TimelineEvent {
	return pkgtimeline.NewInformerEvent(kind, apiVersion, namespace, name, uid, resourceVersion, operation, healthState, diff, owner, labels, createdAt)
}
func NewK8sEventTimelineEvent(event *corev1.Event, owner *OwnerInfo) TimelineEvent {
	return pkgtimeline.NewK8sEventTimelineEvent(event, owner)
}

func K8sEventSubject(event *corev1.Event) resourceid.Reference {
	return pkgtimeline.K8sEventSubject(event)
}
func NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name string, ts time.Time, reason, message string, healthState HealthState, owner *OwnerInfo, labels map[string]string) TimelineEvent {
	return pkgtimeline.NewHistoricalEvent(clusterContext, kind, apiVersion, namespace, name, ts, reason, message, healthState, owner, labels)
}
func ExtractLabels(obj any) map[string]string { return pkgtimeline.ExtractLabels(obj) }
func ExtractTombstoneEntry(obj any) (TombstoneEntry, bool) {
	return pkgtimeline.ExtractTombstoneEntry(obj)
}
func NewTombstoneCache(ttl time.Duration, capacity int) *TombstoneCache {
	return pkgtimeline.NewTombstoneCache(ttl, capacity)
}
func OperationToEventType(op string) EventType  { return pkgtimeline.OperationToEventType(op) }
func EventTypeToOperation(et EventType) string  { return pkgtimeline.EventTypeToOperation(et) }
func HealthStateToString(hs HealthState) string { return pkgtimeline.HealthStateToString(hs) }
func StringToHealthState(s string) HealthState  { return pkgtimeline.StringToHealthState(s) }
func ToLegacyDiffInfo(d *DiffInfo) *DiffInfo    { return pkgtimeline.ToLegacyDiffInfo(d) }

// Store constructors.
func NewMemoryStore(maxSize int) *pkgtimeline.MemoryStore { return pkgtimeline.NewMemoryStore(maxSize) }
func NewDegradedMemoryStore(maxSize int, reason string) *pkgtimeline.MemoryStore {
	return pkgtimeline.NewDegradedMemoryStore(maxSize, reason)
}

// ---------------------------------------------------------------------------
// Global store singleton
// ---------------------------------------------------------------------------

var (
	globalStoreInitMu sync.Mutex
	globalStore       = newStoreBinding()
	globalStoreOnce   sync.Once
	globalStoreMu     sync.Mutex
	globalConfig      StoreConfig
	globalStoreErr    error

	// Event broadcast for SSE
)

// InitStore initializes the global event store
func InitStore(cfg StoreConfig) error {
	return CaptureStore().InitStore(cfg)
}

func (b *StoreBinding) InitStore(cfg StoreConfig) error {
	globalStoreInitMu.Lock()
	defer globalStoreInitMu.Unlock()

	// A retired binding never installs a store over its successor.
	if b == nil || b != CaptureStore() {
		return nil
	}

	globalStoreOnce.Do(func() {
		globalConfig = cfg

		switch cfg.Type {
		case StoreTypeSQLite:
			if cfg.Path == "" {
				globalStoreErr = fmt.Errorf("SQLite store requires a path")
				return
			}
			store, err := openSQLiteWithRecovery(cfg.Path)
			if err != nil {
				// A transient open failure, or a corrupt file whose
				// quarantine-and-recreate also failed. Degrade to an in-memory
				// store so the timeline stays alive (without persistence) for
				// this session instead of the whole subsystem going dark.
				// initErr stays nil: the caller must not treat this as a fatal
				// init failure.
				maxSize := cfg.MaxSize
				if maxSize <= 0 {
					maxSize = 1000
				}
				reason := fmt.Sprintf("SQLite store at %s unusable: %v", cfg.Path, err)
				log.Printf("[timeline] %s; degrading to in-memory for this session", reason)
				setGlobalStore(NewDegradedMemoryStore(maxSize, reason))
				break
			}
			setGlobalStore(store)
			if cfg.RetentionAge > 0 || cfg.MaxStorageBytes > 0 {
				store.StartCleanupLoop(cfg.RetentionAge, time.Hour, cfg.MaxStorageBytes)
				log.Printf("Initialized SQLite event store at %s (retention: %s, max size: %d bytes)", cfg.Path, cfg.RetentionAge, cfg.MaxStorageBytes)
			} else {
				log.Printf("Initialized SQLite event store at %s (retention: disabled — events table will grow unbounded)", cfg.Path)
			}

		case StoreTypeMemory:
			fallthrough
		default:
			maxSize := cfg.MaxSize
			if maxSize <= 0 {
				maxSize = 1000
			}
			setGlobalStore(NewMemoryStore(maxSize))
			log.Printf("Initialized in-memory event store (max %d events)", maxSize)
		case StoreTypePostgres:
			if cfg.DSN == "" {
				globalStoreErr = fmt.Errorf("PostgreSQL timeline store requires a DSN")
				return
			}
			if !openPostgresStore(cfg) {
				// A database outage costs the timeline, not the cluster views.
				// Aborting here takes down workloads, logs and everything else
				// that never touches this store. Leaving it unset is the state
				// every caller already handles, and the worker reopens it when
				// the database answers. Still no fall back to memory: that one
				// looks healthy and loses history on the next restart.
				startPostgresReconnect(cfg)
			}
		}
		// Only claim observation coverage once a store exists. A degraded start
		// records nothing until it reconnects, and marking it here would tell
		// consumers history covers a window that is empty.
		if GetStore() != nil {
			observationStartNanos.Store(time.Now().UnixNano())
		}
	})
	return globalStoreErr
}

// isCorruptedSQLiteError reports whether an open/schema failure signals actual
// on-disk corruption — the only case where quarantining and recreating the file
// is right. A transient or environmental failure (locked, permission denied,
// disk full) must NOT quarantine, or a healthy database gets moved aside and its
// history is lost. modernc.org/sqlite surfaces the SQLite result text, so match
// the corruption markers.
func isCorruptedSQLiteError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"malformed",         // SQLITE_CORRUPT: "database disk image is malformed"
		"not a database",    // SQLITE_NOTADB: "file is not a database"
		"file is encrypted", // SQLITE_NOTADB variant
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// openSQLiteWithRecovery opens the SQLite store. Only an open failure that
// isCorruptedSQLiteError classifies as on-disk corruption quarantines the file
// (to a fixed ".corrupt" name, once) and recreates it; every other failure —
// and a failed quarantine rename — surfaces the original open error unchanged
// so the caller degrades to memory and the untouched file is retried next
// start.
func openSQLiteWithRecovery(path string) (*SQLiteStore, error) {
	store, err := NewSQLiteStore(path)
	if err == nil {
		return store, nil
	}
	// Only a corrupt file earns a quarantine. A transient/environmental failure
	// (locked, permission, full disk) surfaces as-is so the caller degrades to
	// memory for this session; the file stays put and is retried untouched next
	// start rather than being moved aside and its history lost.
	if !isCorruptedSQLiteError(err) {
		return nil, err
	}

	quarantine := path + ".corrupt"
	if renameErr := os.Rename(path, quarantine); renameErr != nil {
		// Nothing to move aside (or the move failed) — can't recreate cleanly.
		return nil, err
	}
	// Move the WAL/SHM sidecars aside too; a stale WAL left next to a fresh main
	// file would be replayed into it and could re-corrupt it. Best-effort — they
	// may not exist.
	_ = os.Rename(path+"-wal", quarantine+"-wal")
	_ = os.Rename(path+"-shm", quarantine+"-shm")
	log.Printf("[timeline] quarantined unreadable SQLite store %s -> %s (open error: %v)", path, quarantine, err)

	return NewSQLiteStore(path)
}

// observationStartNanos (unix nanos; 0 = no store) is when THIS process began
// recording events. Claims of the form "no changes in the last N seconds"
// must clamp to it: after a restart the store (in-memory always; SQLite
// during the downtime gap) has not been watching for the full window, and
// asserting a longer one would be a false statement. Atomic because it is
// written on context switch (ResetStore) while concurrent MCP request
// goroutines read it.
var observationStartNanos atomic.Int64

// ObservationStart returns when this process's store began observing, or the
// zero time when no store is initialized.
func ObservationStart() time.Time {
	nanos := observationStartNanos.Load()
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos)
}

// SetObservationStartForTest backdates the observation window so tests can
// exercise claims that require a longer watch period.
func SetObservationStartForTest(t time.Time) {
	if t.IsZero() {
		observationStartNanos.Store(0)
		return
	}
	observationStartNanos.Store(t.UnixNano())
}

// HistoryEvictedThrough returns the store's EvictionBoundary, or zero when the
// store deletes nothing or none is initialized. With ObservationStart it bounds
// what the store can answer completely: every event this process recorded
// after both times is still kept.
func HistoryEvictedThrough() time.Time {
	if boundary, ok := GetStore().(EvictionBoundary); ok {
		return boundary.EvictedThrough()
	}
	return time.Time{}
}

// StoreBinding belongs to one timeline initialization. PostgreSQL can become
// available after the informers start, so they capture the binding and resolve
// its store for each change. ResetStore leaves old bindings with their store and metrics.
type StoreBinding struct {
	retired                         atomic.Bool
	store                           EventStore
	metrics                         *EventMetrics
	deletedWhileUnavailable         map[string]struct{}
	deletedWhileUnavailableOverflow bool
}

func newStoreBinding() *StoreBinding {
	return &StoreBinding{metrics: newEventMetrics()}
}

func CaptureStore() *StoreBinding {
	globalStoreMu.Lock()
	defer globalStoreMu.Unlock()
	return globalStore
}

func (b *StoreBinding) Retired() bool {
	return b.retired.Load()
}

func (b *StoreBinding) Store() EventStore {
	globalStoreMu.Lock()
	defer globalStoreMu.Unlock()
	return b.store
}

// GetStore returns the global event store instance.
func GetStore() EventStore {
	globalStoreMu.Lock()
	defer globalStoreMu.Unlock()
	return globalStore.store
}

func setGlobalStore(s EventStore) {
	globalStoreMu.Lock()
	globalStore.store = s
	globalStoreMu.Unlock()
}

// SetStoreForTest lets a test wrap the current store to control when an operation runs.
func SetStoreForTest(s EventStore) {
	setGlobalStore(s)
}

// ResetStore stops and clears the event store and replaces its metrics.
func ResetStore() {
	CaptureStore().Close()
}

// Close retires b and closes its store, if b is still the installed binding;
// closing a binding that a later one already replaced does nothing, so a late
// close can't take down its successor's store. The init lock is held until the
// store has closed, so a persistent store finishes writing before the same
// database or file can be opened again.
func (b *StoreBinding) Close() {
	if b == nil {
		return
	}
	globalStoreInitMu.Lock()
	defer globalStoreInitMu.Unlock()
	if b != CaptureStore() {
		return
	}
	stopPostgresReconnect()

	globalStoreMu.Lock()
	b.retired.Store(true)
	store := b.store
	globalStore = newStoreBinding()
	observationStartNanos.Store(0)
	globalStoreOnce = sync.Once{}
	globalStoreErr = nil
	globalStoreMu.Unlock()

	// Closed outside globalStoreMu: Close waits for the store's background
	// writer, and a write failing there calls back into GetStore.
	if store != nil {
		if err := store.Close(); err != nil {
			log.Printf("Warning: error closing event store: %v", err)
		}
	}
	// Again once the store is cleared: a write failing against the old store
	// between the two can start a watch on it.
	stopPostgresOutageWatch()
}

// RecordEvent is a convenience function to record an event to the global store
func RecordEvent(ctx context.Context, event TimelineEvent) error {
	store := GetStore()
	if store == nil {
		return fmt.Errorf("event store not initialized")
	}
	return store.Append(ctx, event)
}

// RecordEvents is a convenience function to record multiple events to the global store
func RecordEvents(ctx context.Context, events []TimelineEvent) error {
	store := GetStore()
	if store == nil {
		return fmt.Errorf("event store not initialized")
	}
	return store.AppendBatch(ctx, events)
}

// QueryEvents is a convenience function to query events from the global store
func QueryEvents(ctx context.Context, opts QueryOptions) ([]TimelineEvent, error) {
	store := GetStore()
	if store == nil {
		return nil, fmt.Errorf("event store not initialized")
	}
	return store.Query(ctx, opts)
}
