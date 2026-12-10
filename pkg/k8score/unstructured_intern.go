package k8score

import (
	"hash/maphash"
	"strings"
	"sync"
	"unsafe"
)

// maxInternedUnstructuredStringLen caps the length of strings admitted to the
// unstructured interners. Covers repeated schema keys, identifiers, PURLs,
// URLs, titles, versions, and enum values while skipping large blobs (scripts,
// PEM bundles, raw configs) that rarely repeat.
const maxInternedUnstructuredStringLen = 256

const internerShardCount = 16 // must be a power of two

// Separate bounded interners keep high-cardinality string values from evicting
// hot JSON/CRD field keys.
//   - keys:   16 * 256   =  4,096 entries (typical <50 KiB; theoretical max ~1.2 MiB if every key is 256B)
//   - values: 16 * 4,096 = 65,536 entries (typical ~3–5 MiB; theoretical max ~20 MiB if every value is 256B)
//
// Each canonical string is stored pre-boxed as `any` so assigning an interned
// value into a map[string]any or []any reuses the single 16-byte interface box
// instead of allocating a fresh box per hit.
//
// Shards allocate lazily (0 bytes on clusters without CRDs) and drop their map
// on overflow so strings from deleted objects or prior cluster contexts can be
// reclaimed.
var (
	unstructuredKeyInterner = newBoundedStringInterner(256)
	unstructuredValInterner = newBoundedStringInterner(4096)
)

type internerShard struct {
	mu sync.RWMutex
	m  map[string]any
}

type boundedStringInterner struct {
	seed        maphash.Seed
	maxPerShard int
	shards      [internerShardCount]internerShard
}

func newBoundedStringInterner(maxPerShard int) *boundedStringInterner {
	return &boundedStringInterner{
		seed:        maphash.MakeSeed(),
		maxPerShard: maxPerShard,
	}
}

func (in *boundedStringInterner) internAny(s string) (any, bool) {
	if s == "" || len(s) > maxInternedUnstructuredStringLen {
		return nil, false
	}
	sh := &in.shards[maphash.String(in.seed, s)&(internerShardCount-1)]
	sh.mu.RLock()
	if canonical, ok := sh.m[s]; ok {
		sh.mu.RUnlock()
		return canonical, true
	}
	sh.mu.RUnlock()

	sh.mu.Lock()
	if canonical, ok := sh.m[s]; ok {
		sh.mu.Unlock()
		return canonical, true
	}
	if sh.m == nil || len(sh.m) >= in.maxPerShard {
		sh.m = make(map[string]any)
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

func (in *boundedStringInterner) reset() {
	for i := range in.shards {
		sh := &in.shards[i]
		sh.mu.Lock()
		sh.m = nil
		sh.mu.Unlock()
	}
}

// skipInternUnstructuredValueKey identifies high-cardinality fields whose
// string values are virtually always unique (UUIDs, resourceVersions,
// timestamps, and top-level metadata.name), avoiding table churn.
func skipInternUnstructuredValueKey(k string, isRootMetadata bool) bool {
	if isRootMetadata && k == "name" {
		return true
	}
	switch k {
	case "uid", "resourceVersion", "selfLink",
		"creationTimestamp", "deletionTimestamp",
		"lastTransitionTime", "lastUpdateTime", "lastHeartbeatTime", "lastProbeTime",
		"startTime", "completionTime", "startedAt", "finishedAt", "updateTimestamp":
		return true
	}
	return false
}

// internUnstructuredObject walks u.Object in place, interning repeated map keys
// and short string values. Go's map assignment replaces an existing key's
// backing string header in place, so untouched maps incur zero map allocations
// and warm-table passes allocate zero bytes.
func internUnstructuredObject(root map[string]any) {
	if len(root) == 0 {
		return
	}
	for k, v := range root {
		ik := unstructuredKeyInterner.intern(k)
		newV := v
		changed := unsafe.StringData(ik) != unsafe.StringData(k)
		switch val := v.(type) {
		case string:
			if !skipInternUnstructuredValueKey(k, false) {
				if boxed, ok := unstructuredValInterner.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
					newV = boxed
					changed = true
				}
			}
		case map[string]any:
			internUnstructuredMap(val, k == "metadata")
		case []any:
			internUnstructuredSlice(val)
		}
		if changed {
			root[ik] = newV
		}
	}
}

func internUnstructuredMap(m map[string]any, isRootMetadata bool) {
	if len(m) == 0 {
		return
	}
	for k, v := range m {
		ik := unstructuredKeyInterner.intern(k)
		newV := v
		changed := unsafe.StringData(ik) != unsafe.StringData(k)
		switch val := v.(type) {
		case string:
			if !skipInternUnstructuredValueKey(k, isRootMetadata) {
				if boxed, ok := unstructuredValInterner.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
					newV = boxed
					changed = true
				}
			}
		case map[string]any:
			internUnstructuredMap(val, false)
		case []any:
			internUnstructuredSlice(val)
		}
		if changed {
			m[ik] = newV
		}
	}
}

func internUnstructuredSlice(s []any) {
	for i, v := range s {
		switch val := v.(type) {
		case string:
			if boxed, ok := unstructuredValInterner.internAny(val); ok && unsafe.StringData(boxed.(string)) != unsafe.StringData(val) {
				s[i] = boxed
			}
		case map[string]any:
			internUnstructuredMap(val, false)
		case []any:
			internUnstructuredSlice(val)
		}
	}
}
