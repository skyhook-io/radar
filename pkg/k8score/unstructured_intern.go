package k8score

import (
	"hash/maphash"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// maxInternedUnstructuredStringLen caps the length of strings admitted to the
// unstructured interners. Covers repeated schema keys, identifiers, PURLs,
// URLs, titles, versions, and enum values while skipping large blobs (scripts,
// PEM bundles, raw configs) that rarely repeat.
const maxInternedUnstructuredStringLen = 256

// maxInternedKeyMapLen skips map-key interning for large dictionary-style maps
// (e.g., CiliumNode spec.ipam.pool / status.ipam.used keyed by IP address, or
// large annotation/replica maps) while still recursing into their nested values.
// Schema-shaped CRD structs almost always have <= 32 fields.
const maxInternedKeyMapLen = 32

const internerShardCount = 16 // must be a power of two

const (
	unstructuredKeyMaxPerShard = 512  // 16 * 512   =  8,192 keys (freeze-on-full so hot schema keys are never evicted)
	unstructuredValMaxPerShard = 4096 // 16 * 4,096 = 65,536 values (reset-on-full so rolling-deploy strings can be reclaimed)

	// internerSeenBuckets is the per-shard 2-way associative hash filter used
	// by second-hit admission on the value interner: 16 * 512 * 2 * 16B = 256 KiB
	// max (lazily allocated, pointer-free so the GC never scans it). Each slot
	// records both the 64-bit hash and the backing-data address of the first
	// sighting, so WatchList's second transform pass over the exact same object
	// (same string backing address) never counts as a second occurrence, while
	// two separately decoded strings with identical content promote cleanly.
	internerSeenBuckets = 512 // must be a power of two
)

// unstructuredInterners pairs separate bounded key and value tables so
// high-cardinality CRD string values cannot evict hot JSON/schema field keys.
//
// Each DynamicResourceCache owns its own instance so switching cluster contexts
// or stopping the cache releases all interned strings. Exported
// DropUnstructuredManagedFields passes nil (no process-wide table, avoiding
// cross-tenant or cross-context retention for direct callers).
//
// Why bounded tables instead of stdlib unique.Make(s).Value():
//   - unique.Make(s).Value() drops the unique.Handle[string], so Go's weak
//     canonical table collects the entry on the next GC cycle even while cached
//     objects still reference the bytes — losing deduplication across watch
//     updates over time.
//   - Storing each canonical string pre-boxed as `any` reuses the single
//     16-byte interface string box across map[string]any and []any entries
//     instead of allocating a new box on every write (0 allocs/op on hits).
//
// Shards allocate lazily (0 bytes on clusters without CRDs).
type unstructuredInterners struct {
	keys *boundedStringInterner
	vals *boundedStringInterner
}

func newUnstructuredInterners() *unstructuredInterners {
	return &unstructuredInterners{
		keys: newBoundedStringInterner(unstructuredKeyMaxPerShard, false, false),
		vals: newBoundedStringInterner(unstructuredValMaxPerShard, true, true),
	}
}

func (u *unstructuredInterners) close() {
	if u == nil {
		return
	}
	u.keys.close()
	u.vals.close()
}

type internerSeenEntry struct {
	sig uint64
	ptr uintptr // identity tag only (never dereferenced); distinguishes WatchList replay of the same string from a second decoded copy
}

type internerShard struct {
	mu   sync.RWMutex
	m    map[string]any
	seen [][2]internerSeenEntry // lazily allocated when admitOnSecondHit is true
}

type boundedStringInterner struct {
	seed             maphash.Seed
	maxPerShard      int
	resetOnOverflow  bool
	admitOnSecondHit bool
	closed           atomic.Bool
	shards           [internerShardCount]internerShard
}

func newBoundedStringInterner(maxPerShard int, resetOnOverflow, admitOnSecondHit bool) *boundedStringInterner {
	return &boundedStringInterner{
		seed:             maphash.MakeSeed(),
		maxPerShard:      maxPerShard,
		resetOnOverflow:  resetOnOverflow,
		admitOnSecondHit: admitOnSecondHit,
	}
}

func (in *boundedStringInterner) internAny(s string) (any, bool) {
	if s == "" || len(s) > maxInternedUnstructuredStringLen || in.closed.Load() {
		return nil, false
	}
	h := maphash.String(in.seed, s)
	sh := &in.shards[h&(internerShardCount-1)]
	sh.mu.RLock()
	if in.closed.Load() {
		sh.mu.RUnlock()
		return nil, false
	}
	if canonical, ok := sh.m[s]; ok {
		sh.mu.RUnlock()
		return canonical, true
	}
	if !in.resetOnOverflow && len(sh.m) >= in.maxPerShard {
		sh.mu.RUnlock()
		return nil, false
	}
	sh.mu.RUnlock()

	sh.mu.Lock()
	if in.closed.Load() {
		sh.mu.Unlock()
		return nil, false
	}
	if canonical, ok := sh.m[s]; ok {
		sh.mu.Unlock()
		return canonical, true
	}
	if in.admitOnSecondHit {
		sig := h
		if sig == 0 {
			sig = 1
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		if sh.seen == nil {
			sh.seen = make([][2]internerSeenEntry, internerSeenBuckets)
		}
		bucket := &sh.seen[(h>>4)&(internerSeenBuckets-1)]
		admit := false
		if bucket[0].sig == sig {
			if bucket[0].ptr == ptr {
				sh.mu.Unlock()
				return nil, false
			}
			admit = true
		} else if bucket[1].sig == sig {
			if bucket[1].ptr == ptr {
				sh.mu.Unlock()
				return nil, false
			}
			admit = true
		}
		if !admit {
			bucket[1] = bucket[0]
			bucket[0] = internerSeenEntry{sig: sig, ptr: ptr}
			sh.mu.Unlock()
			return nil, false
		}
	}
	if sh.m == nil {
		sh.m = make(map[string]any)
	} else if len(sh.m) >= in.maxPerShard {
		if !in.resetOnOverflow {
			sh.mu.Unlock()
			return nil, false
		}
		sh.m = make(map[string]any)
		clear(sh.seen)
	}
	c := strings.Clone(s)
	boxed := any(c)
	sh.m[c] = boxed
	sh.mu.Unlock()
	return boxed, true
}

func (in *boundedStringInterner) intern(s string) string {
	if boxed, ok := in.internAny(s); ok {
		return boxed.(string)
	}
	return s
}

func (in *boundedStringInterner) close() {
	in.closed.Store(true)
	for i := range in.shards {
		sh := &in.shards[i]
		sh.mu.Lock()
		sh.m = nil
		sh.seen = nil
		sh.mu.Unlock()
	}
}

// isSecretBearingUnstructuredKind reports whether a dynamic object's Kind is a
// standard Secret-bearing resource (e.g., Secret, ExposedSecretReport,
// SealedSecret, ExternalSecret, SecretStore). As defense-in-depth within a
// cache's lifetime, string values on these kinds bypass value interning while
// map keys are still interned. (Arbitrary CRDs that embed inline credentials in
// generic fields remain scoped to the owning DynamicResourceCache and are freed
// when Stop runs.)
func isSecretBearingUnstructuredKind(kind string) bool {
	// Zero-alloc ASCII case-insensitive check for "secret".
	const needle = "secret"
	if len(kind) < len(needle) {
		return false
	}
	for i := 0; i <= len(kind)-len(needle); i++ {
		if (kind[i]|0x20) == 's' &&
			(kind[i+1]|0x20) == 'e' &&
			(kind[i+2]|0x20) == 'c' &&
			(kind[i+3]|0x20) == 'r' &&
			(kind[i+4]|0x20) == 'e' &&
			(kind[i+5]|0x20) == 't' {
			return true
		}
	}
	return false
}

// skipInternUnstructuredValueKey identifies high-cardinality fields whose
// string values are virtually always unique (UUIDs, resourceVersions,
// timestamps, digests, IPs, and top-level metadata.name), avoiding table churn.
func skipInternUnstructuredValueKey(k string, isRootMetadata bool) bool {
	if isRootMetadata && k == "name" {
		return true
	}
	switch k {
	case "uid", "resourceVersion", "selfLink",
		"creationTimestamp", "deletionTimestamp",
		"lastTransitionTime", "lastUpdateTime", "lastHeartbeatTime", "lastProbeTime",
		"lastScheduleTime", "lastSyncTime", "lastHandledReconcileAt",
		"reconciledAt", "deployedAt", "observedAt",
		"startTime", "completionTime", "startedAt", "finishedAt", "updateTimestamp",
		"lastAppliedRevision", "digest", "checksum",
		"podIP", "hostIP", "providerID":
		return true
	}
	return false
}

// internObject walks root in place, interning repeated map keys (on maps with
// <= maxInternedKeyMapLen entries) and, when internValues is true, short string
// values. Go's map assignment replaces an existing key's backing string header
// in place, so untouched maps incur zero map allocations and warm-table passes
// allocate zero bytes.
func (in *unstructuredInterners) internObject(root map[string]any, internValues bool) {
	if in == nil || len(root) == 0 {
		return
	}
	internKeys := len(root) <= maxInternedKeyMapLen
	for k, v := range root {
		ik := k
		changed := false
		if internKeys {
			ik = in.keys.intern(k)
			changed = unsafe.StringData(ik) != unsafe.StringData(k)
		}
		newV := v
		switch val := v.(type) {
		case string:
			if internValues && !skipInternUnstructuredValueKey(k, false) {
				if boxed, ok := in.vals.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
					newV = boxed
					changed = true
				}
			}
		case map[string]any:
			in.internMap(val, k == "metadata", internValues)
		case []any:
			in.internSlice(val, internValues)
		}
		if changed {
			root[ik] = newV
		}
	}
}

func (in *unstructuredInterners) internMap(m map[string]any, isRootMetadata, internValues bool) {
	if len(m) == 0 {
		return
	}
	internKeys := len(m) <= maxInternedKeyMapLen
	for k, v := range m {
		ik := k
		changed := false
		if internKeys {
			ik = in.keys.intern(k)
			changed = unsafe.StringData(ik) != unsafe.StringData(k)
		}
		newV := v
		switch val := v.(type) {
		case string:
			if internValues && !skipInternUnstructuredValueKey(k, isRootMetadata) {
				if boxed, ok := in.vals.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
					newV = boxed
					changed = true
				}
			}
		case map[string]any:
			in.internMap(val, false, internValues)
		case []any:
			in.internSlice(val, internValues)
		}
		if changed {
			m[ik] = newV
		}
	}
}

func (in *unstructuredInterners) internSlice(s []any, internValues bool) {
	for i, v := range s {
		switch val := v.(type) {
		case string:
			if internValues {
				if boxed, ok := in.vals.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
					s[i] = boxed
				}
			}
		case map[string]any:
			in.internMap(val, false, internValues)
		case []any:
			in.internSlice(val, internValues)
		}
	}
}
