package k8score

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientfeatures "k8s.io/client-go/features"
	clientfeaturestesting "k8s.io/client-go/features/testing"
	"k8s.io/client-go/rest"
)

func TestDropUnstructuredManagedFields_InternsKeysAndRepeatedValuesAcrossGC(t *testing.T) {
	in := newUnstructuredInterners()

	longBlob := strings.Repeat("x", maxInternedUnstructuredStringLen+32)
	makeJSON := func(name, uid, rv, ts string) []byte {
		return []byte(`{
			"apiVersion": "example.io/v1",
			"kind": "Widget",
			"metadata": {
				"name": "` + name + `",
				"namespace": "production",
				"uid": "` + uid + `",
				"resourceVersion": "` + rv + `",
				"creationTimestamp": "` + ts + `",
				"labels": {"app": "billing", "tier": "backend"}
			},
			"spec": {
				"enabled": true,
				"replicas": 3,
				"emptyMap": {},
				"emptySlice": [],
				"nullable": null,
				"blob": "` + longBlob + `",
				"tags": ["alpha", "beta"],
				"nested": [
					{"name": "openssl", "severity": "HIGH"}
				]
			}
		}`)
	}

	decode := func(raw []byte) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(raw); err != nil {
			t.Fatalf("UnmarshalJSON: %v", err)
		}
		return u
	}

	raw1 := makeJSON("widget-same", "11111111-1111-1111-1111-111111111111", "10001", "2026-01-01T00:00:01Z")
	raw2 := makeJSON("widget-same", "11111111-1111-1111-1111-111111111111", "10001", "2026-01-01T00:00:01Z")
	raw3 := makeJSON("widget-same", "11111111-1111-1111-1111-111111111111", "10001", "2026-01-01T00:00:01Z")

	want1 := decode(raw1)
	u1 := decode(raw1)
	u2 := decode(raw2)
	u3 := decode(raw3)

	if _, err := dropUnstructuredManagedFields(u1, in, false); err != nil {
		t.Fatalf("transform u1: %v", err)
	}
	// Values use second-hit admission: after the first object, unique values
	// have only recorded their hash and are not yet pinned in the table.
	for i := range in.vals.shards {
		if n := len(in.vals.shards[i].m); n != 0 {
			t.Fatalf("expected 0 admitted values after single object, shard %d has %d", i, n)
		}
	}
	// Second sight admits repeated values; third sight after GC reuses them.
	if _, err := dropUnstructuredManagedFields(u2, in, false); err != nil {
		t.Fatalf("transform u2: %v", err)
	}
	// Force GC between transforms to verify sharing survives across GC cycles
	// (e.g. steady-state watch updates hours after initial sync).
	runtime.GC()
	runtime.GC()
	if _, err := dropUnstructuredManagedFields(u3, in, false); err != nil {
		t.Fatalf("transform u3: %v", err)
	}

	if !equality.Semantic.DeepEqual(want1.Object, u1.Object) {
		t.Fatalf("interning changed object semantics:\ngot:  %#v\nwant: %#v", u1.Object, want1.Object)
	}
	if !equality.Semantic.DeepEqual(want1.Object, u3.Object) {
		t.Fatalf("interning changed u3 semantics:\ngot:  %#v\nwant: %#v", u3.Object, want1.Object)
	}

	// Verify map keys share backing memory immediately from the first object.
	mapKey := func(m map[string]any, target string) string {
		for k := range m {
			if k == target {
				return k
			}
		}
		t.Fatalf("key %q not found", target)
		return ""
	}
	if unsafe.StringData(mapKey(u1.Object, "spec")) != unsafe.StringData(mapKey(u2.Object, "spec")) {
		t.Error("top-level map key \"spec\" was not interned across objects")
	}
	spec1 := u1.Object["spec"].(map[string]any)
	spec2 := u2.Object["spec"].(map[string]any)
	spec3 := u3.Object["spec"].(map[string]any)
	if unsafe.StringData(mapKey(spec1, "nested")) != unsafe.StringData(mapKey(spec2, "nested")) {
		t.Error("nested map key \"nested\" was not interned across objects")
	}

	// Verify repeated short string values (nested maps, nested "name", and slices)
	// share backing memory across objects once admitted on second sight.
	meta2 := u2.Object["metadata"].(map[string]any)
	meta3 := u3.Object["metadata"].(map[string]any)
	if unsafe.StringData(meta2["namespace"].(string)) != unsafe.StringData(meta3["namespace"].(string)) {
		t.Error("metadata.namespace value was not interned")
	}
	tags2 := spec2["tags"].([]any)
	tags3 := spec3["tags"].([]any)
	if unsafe.StringData(tags2[0].(string)) != unsafe.StringData(tags3[0].(string)) {
		t.Error("slice string element was not interned")
	}
	item2 := spec2["nested"].([]any)[0].(map[string]any)
	item3 := spec3["nested"].([]any)[0].(map[string]any)
	if unsafe.StringData(item2["severity"].(string)) != unsafe.StringData(item3["severity"].(string)) {
		t.Error("slice-of-map string value was not interned")
	}
	if unsafe.StringData(item2["name"].(string)) != unsafe.StringData(item3["name"].(string)) {
		t.Error("nested \"name\" value should be interned")
	}

	// Verify high-cardinality metadata fields (including top-level metadata.name)
	// and >256-byte blobs skip interning.
	for _, field := range []string{"name", "uid", "resourceVersion", "creationTimestamp"} {
		s2 := meta2[field].(string)
		s3 := meta3[field].(string)
		if unsafe.StringData(s2) == unsafe.StringData(s3) {
			t.Errorf("high-cardinality metadata.%s should skip interning", field)
		}
	}
	if unsafe.StringData(spec2["blob"].(string)) == unsafe.StringData(spec3["blob"].(string)) {
		t.Error("string exceeding maxInternedUnstructuredStringLen should skip interning")
	}
}

func TestDropUnstructuredManagedFields_InterningEdgeCasesAndIdempotency(t *testing.T) {
	in := newUnstructuredInterners()

	// Nil and empty Object maps must not panic.
	nilObj := &unstructured.Unstructured{}
	if _, err := dropUnstructuredManagedFields(nilObj, in, false); err != nil {
		t.Fatalf("nil Object: %v", err)
	}
	if nilObj.Object != nil {
		t.Fatalf("expected nil Object to stay nil, got %v", nilObj.Object)
	}

	emptyObj := &unstructured.Unstructured{Object: map[string]any{}}
	if _, err := dropUnstructuredManagedFields(emptyObj, in, false); err != nil {
		t.Fatalf("empty Object: %v", err)
	}
	if emptyObj.Object == nil || len(emptyObj.Object) != 0 {
		t.Fatalf("expected empty Object to stay empty, got %v", emptyObj.Object)
	}

	// Watch-list informers run the transform twice on startup objects; ensure
	// idempotency and zero allocations on a warm second pass.
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "example.io/v1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name": "w1",
				"managedFields": []any{
					map[string]any{"manager": "kubectl"},
				},
			},
			"spec": map[string]any{
				"items": []any{
					[]any{"a", "b"},
					map[string]any{"k": "v"},
				},
			},
		},
	}
	if _, err := dropUnstructuredManagedFields(u, in, false); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	afterPass1 := u.DeepCopy()
	if _, err := dropUnstructuredManagedFields(u, in, false); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if !equality.Semantic.DeepEqual(afterPass1.Object, u.Object) {
		t.Fatalf("second transform pass altered object:\npass1: %#v\npass2: %#v", afterPass1.Object, u.Object)
	}

	// A warm third pass on a generic object must allocate nothing.
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := dropUnstructuredManagedFields(u, in, false); err != nil {
			t.Fatalf("pass: %v", err)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm dropUnstructuredManagedFields pass allocated %.1f times, want 0", allocs)
	}

	// Even a freshly decoded object (distinct string backing arrays for every
	// key and value) must allocate nothing during dropUnstructuredManagedFields
	// once keys/values are in the interner tables (reuses pre-boxed any values).
	raw := []byte(`{"apiVersion":"example.io/v1","kind":"Widget","metadata":{"name":"w2","namespace":"prod"},"spec":{"tags":["alpha","beta"],"nested":[{"k":"v"}]}}`)
	for range 2 {
		warm := &unstructured.Unstructured{}
		_ = warm.UnmarshalJSON(raw)
		_, _ = dropUnstructuredManagedFields(warm, in, false)
	}

	const batch = 20
	// AllocsPerRun executes fn once as a warmup before measuring `batch` runs.
	fresh := make([]*unstructured.Unstructured, batch+1)
	for i := range fresh {
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(raw); err != nil {
			t.Fatalf("UnmarshalJSON: %v", err)
		}
		fresh[i] = obj
	}
	idx := 0
	freshAllocs := testing.AllocsPerRun(batch, func() {
		if _, err := dropUnstructuredManagedFields(fresh[idx], in, false); err != nil {
			t.Fatalf("fresh pass: %v", err)
		}
		idx++
	})
	if freshAllocs != 0 {
		t.Fatalf("warm-table dropUnstructuredManagedFields on freshly decoded object allocated %.1f times, want 0", freshAllocs)
	}
}

func TestBoundedStringInterner_BoundsAndFreezeOnOverflow(t *testing.T) {
	// Reset-on-overflow mode (values): bounded and race-safe under concurrency.
	resetIn := newBoundedStringInterner(16, true, false)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 200 {
				s := fmt.Sprintf("w%d-k%d", worker, i)
				got := resetIn.intern(s)
				if got != s {
					t.Errorf("intern(%q) = %q", s, got)
				}
			}
		}(g)
	}
	wg.Wait()

	for i := range resetIn.shards {
		sh := &resetIn.shards[i]
		sh.mu.RLock()
		n := len(sh.m)
		sh.mu.RUnlock()
		if n > 16 {
			t.Errorf("reset shard %d grew to %d entries, want <= 16", i, n)
		}
	}

	// Freeze-on-overflow mode (keys): once full, hot initial entries stay resident.
	freezeIn := newBoundedStringInterner(4, false, false)
	hot := freezeIn.intern("metadata")
	for i := range 500 {
		_ = freezeIn.intern(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	if unsafe.StringData(freezeIn.intern(strings.Clone("metadata"))) != unsafe.StringData(hot) {
		t.Fatal("freeze-on-overflow interner evicted hot key \"metadata\"")
	}
	for i := range freezeIn.shards {
		if n := len(freezeIn.shards[i].m); n > 4 {
			t.Errorf("freeze shard %d grew to %d entries, want <= 4", i, n)
		}
	}

	// Second-hit admission (values): 40,000 one-shot unique status messages must
	// not accumulate in the value table — even when each message is transformed
	// twice with the same backing string (WatchList replay) — while separately
	// decoded repeated strings are admitted.
	twoHit := newBoundedStringInterner(unstructuredValMaxPerShard, true, true)
	for i := range 40000 {
		msg := fmt.Sprintf("reconcile failed for resource-%06d: upstream timeout after %dms", i, i%997)
		_ = twoHit.intern(msg)
		_ = twoHit.intern(msg) // same backing pointer (WatchList second transform pass)
	}
	admitted := 0
	for i := range twoHit.shards {
		admitted += len(twoHit.shards[i].m)
	}
	if admitted != 0 {
		t.Fatalf("second-hit interner admitted %d unique one-shot strings, want 0", admitted)
	}
	s1 := strings.Clone("Ready")
	s2 := strings.Clone("Ready")
	s3 := strings.Clone("Ready")
	_ = twoHit.intern(s1)
	r2 := twoHit.intern(s2)
	r3 := twoHit.intern(s3)
	if unsafe.StringData(r2) != unsafe.StringData(r3) {
		t.Fatal("second-hit interner failed to share repeated string after second sight")
	}
}

func TestUnstructuredInterners_LargeDictionaryMapSkipsKeyInterning(t *testing.T) {
	in := newUnstructuredInterners()
	// Model a CiliumNode-style IPAM pool map with > maxInternedKeyMapLen entries.
	pool := make(map[string]any, maxInternedKeyMapLen+10)
	for i := range maxInternedKeyMapLen + 10 {
		ip := fmt.Sprintf("10.1.0.%d", i)
		pool[ip] = map[string]any{
			"owner":    strings.Clone("default/web"),
			"resource": strings.Clone("eni-12345"),
		}
	}
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "cilium.io/v2",
			"kind":       "CiliumNode",
			"metadata":   map[string]any{"name": "node-1"},
			"status":     map[string]any{"ipam": map[string]any{"used": pool}},
		},
	}

	if _, err := dropUnstructuredManagedFields(u, in, false); err != nil {
		t.Fatalf("transform: %v", err)
	}

	// IP keys must not have been inserted into the key interner.
	for i := range in.keys.shards {
		for k := range in.keys.shards[i].m {
			if strings.HasPrefix(k, "10.1.0.") {
				t.Fatalf("large dictionary map key %q should not enter key interner", k)
			}
		}
	}

	// Nested struct values repeated across pool entries should still be interned
	// once admitted on second sight (entries 1 and 2 share the canonical value).
	used := u.Object["status"].(map[string]any)["ipam"].(map[string]any)["used"].(map[string]any)
	seenPtrs := map[*byte]int{}
	for _, rawEntry := range used {
		e := rawEntry.(map[string]any)
		seenPtrs[unsafe.StringData(e["resource"].(string))]++
	}
	maxShared := 0
	for _, cnt := range seenPtrs {
		if cnt > maxShared {
			maxShared = cnt
		}
	}
	if maxShared < maxInternedKeyMapLen {
		t.Errorf("nested value inside large dictionary map was not shared across entries (max shared=%d, distinct ptrs=%d)", maxShared, len(seenPtrs))
	}
}

func TestDropUnstructuredManagedFields_SecretBearingKindsSkipValueInterning(t *testing.T) {
	in := newUnstructuredInterners()
	secretKinds := []string{
		"Secret",
		"ExposedSecretReport",
		"ClusterExposedSecretReport",
		"SealedSecret",
		"ExternalSecret",
		"SecretStore",
	}

	for _, kind := range secretKinds {
		raw := []byte(`{
			"apiVersion": "aquasecurity.github.io/v1alpha1",
			"kind": "` + kind + `",
			"metadata": {"name": "item-1", "namespace": "prod"},
			"report": {"secrets": [{"match": "ghp_superSecretTokenValue12345", "target": "app.env"}]}
		}`)
		u1 := &unstructured.Unstructured{}
		u2 := &unstructured.Unstructured{}
		if err := u1.UnmarshalJSON(raw); err != nil {
			t.Fatalf("%s decode u1: %v", kind, err)
		}
		if err := u2.UnmarshalJSON(raw); err != nil {
			t.Fatalf("%s decode u2: %v", kind, err)
		}

		if _, err := dropUnstructuredManagedFields(u1, in, false); err != nil {
			t.Fatalf("%s transform u1: %v", kind, err)
		}
		if _, err := dropUnstructuredManagedFields(u2, in, false); err != nil {
			t.Fatalf("%s transform u2: %v", kind, err)
		}

		// Sensitive values must never enter the value interner table.
		sec1 := u1.Object["report"].(map[string]any)["secrets"].([]any)[0].(map[string]any)
		sec2 := u2.Object["report"].(map[string]any)["secrets"].([]any)[0].(map[string]any)
		if unsafe.StringData(sec1["match"].(string)) == unsafe.StringData(sec2["match"].(string)) {
			t.Errorf("%s: secret match value was interned", kind)
		}

		// Map keys should still be interned.
		var k1, k2 string
		for k := range sec1 {
			if k == "match" {
				k1 = k
			}
		}
		for k := range sec2 {
			if k == "match" {
				k2 = k
			}
		}
		if unsafe.StringData(k1) != unsafe.StringData(k2) {
			t.Errorf("%s: map key \"match\" was not interned", kind)
		}
	}

	// Verify value interner table remained completely empty across all secret-bearing kinds.
	for i := range in.vals.shards {
		sh := &in.vals.shards[i]
		sh.mu.RLock()
		n := len(sh.m)
		sh.mu.RUnlock()
		if n != 0 {
			t.Fatalf("value interner shard %d retained %d entries for secret-bearing kinds", i, n)
		}
	}
}

func TestUnstructuredInterners_PerCacheIsolationAndReset(t *testing.T) {
	in1 := newUnstructuredInterners()
	in2 := newUnstructuredInterners()
	raw := []byte(`{"apiVersion":"example.io/v1","kind":"Widget","metadata":{"name":"w1","namespace":"prod"}}`)

	decode := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(raw); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return u
	}

	u1a, u1b := decode(), decode()
	u2a, u2b := decode(), decode()
	_, _ = dropUnstructuredManagedFields(u1a, in1, false)
	_, _ = dropUnstructuredManagedFields(u1b, in1, false)
	_, _ = dropUnstructuredManagedFields(u2a, in2, false)
	_, _ = dropUnstructuredManagedFields(u2b, in2, false)

	// Separate caches must not share value interner backing strings.
	ns1 := u1b.Object["metadata"].(map[string]any)["namespace"].(string)
	ns2 := u2b.Object["metadata"].(map[string]any)["namespace"].(string)
	if unsafe.StringData(ns1) == unsafe.StringData(ns2) {
		t.Fatal("separate cache interners unexpectedly shared string pointers")
	}

	// Direct exported DropUnstructuredManagedFields does not populate any shared global table.
	g1 := decode()
	g2 := decode()
	_, _ = DropUnstructuredManagedFields(g1)
	_, _ = DropUnstructuredManagedFields(g2)
	if unsafe.StringData(g1.Object["metadata"].(map[string]any)["namespace"].(string)) ==
		unsafe.StringData(g2.Object["metadata"].(map[string]any)["namespace"].(string)) {
		t.Fatal("exported DropUnstructuredManagedFields unexpectedly shared strings across calls")
	}

	in1.close()
	for i := range in1.keys.shards {
		if len(in1.keys.shards[i].m) != 0 || len(in1.vals.shards[i].m) != 0 || in1.vals.shards[i].seen != nil {
			t.Fatalf("close() left entries or seen filter in shard %d", i)
		}
	}

	// Late transforms after close() must not repopulate the interner tables.
	uLate := decode()
	_, _ = dropUnstructuredManagedFields(uLate, in1, false)
	for i := range in1.keys.shards {
		if len(in1.keys.shards[i].m) != 0 || len(in1.vals.shards[i].m) != 0 || in1.vals.shards[i].seen != nil {
			t.Fatalf("late transform after close() repopulated shard %d", i)
		}
	}
}

func TestDynamicResourceCache_InternsAndClearsOnStop(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	scheme := k8sruntime.NewScheme()
	obj1 := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": strings.Clone("example.io/v1"),
			"kind":       strings.Clone("Widget"),
			"metadata":   map[string]any{"name": "w1", "namespace": strings.Clone("prod")},
			"spec":       map[string]any{"tier": strings.Clone("backend")},
		},
	}
	obj2 := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": strings.Clone("example.io/v1"),
			"kind":       strings.Clone("Widget"),
			"metadata":   map[string]any{"name": "w2", "namespace": strings.Clone("prod")},
			"spec":       map[string]any{"tier": strings.Clone("backend")},
		},
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		obj1, obj2,
	)

	dc, err := NewDynamicResourceCache(DynamicCacheConfig{DynamicClient: client})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !dc.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("WaitForSync timed out")
	}

	countEntries := func(in *boundedStringInterner) int {
		total := 0
		for i := range in.shards {
			sh := &in.shards[i]
			sh.mu.RLock()
			total += len(sh.m)
			sh.mu.RUnlock()
		}
		return total
	}

	if gotKeys, gotVals := countEntries(dc.interners.keys), countEntries(dc.interners.vals); gotKeys == 0 || gotVals == 0 {
		t.Fatalf("expected DynamicResourceCache informer transform to populate interners, got keys=%d vals=%d", gotKeys, gotVals)
	}

	dc.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if dc.interners.keys.closed.Load() && dc.interners.vals.closed.Load() &&
			countEntries(dc.interners.keys) == 0 && countEntries(dc.interners.vals) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !dc.interners.keys.closed.Load() || !dc.interners.vals.closed.Load() || countEntries(dc.interners.keys) != 0 || countEntries(dc.interners.vals) != 0 {
		t.Fatalf("Stop() did not close and clear interners: keysClosed=%v valsClosed=%v keys=%d vals=%d",
			dc.interners.keys.closed.Load(), dc.interners.vals.closed.Load(), countEntries(dc.interners.keys), countEntries(dc.interners.vals))
	}

	// Any late transform invocation after Stop() must leave tables empty.
	_, _ = dc.transformUnstructured(&unstructured.Unstructured{
		Object: map[string]any{"apiVersion": "example.io/v1", "kind": "Widget", "metadata": map[string]any{"name": "w3", "namespace": "prod"}},
	})
	if gotKeys, gotVals := countEntries(dc.interners.keys), countEntries(dc.interners.vals); gotKeys != 0 || gotVals != 0 {
		t.Fatalf("late transform after Stop() repopulated interners: keys=%d vals=%d", gotKeys, gotVals)
	}
}

func TestDynamicResourceCache_SkipValueInterningCallback(t *testing.T) {
	credGVR := schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: "remotemcpservers"}
	scheme := k8sruntime.NewScheme()
	makeObj := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "api.kagent.dev/v1alpha3",
				"kind":       "RemoteMCPServer",
				"metadata":   map[string]any{"name": name, "namespace": "agents"},
				"spec": map[string]any{
					"headers": []any{map[string]any{"name": "Authorization", "value": "Bearer super-secret-token"}},
				},
			},
		}
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		map[schema.GroupVersionResource]string{credGVR: "RemoteMCPServerList"},
		makeObj("srv-1"), makeObj("srv-2"), makeObj("srv-3"),
	)

	dc, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient: client,
		SkipValueInterning: func(gvr schema.GroupVersionResource) bool {
			return gvr.Group == "api.kagent.dev" && gvr.Resource == "remotemcpservers"
		},
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	defer dc.Stop()

	if err := dc.EnsureWatching(credGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !dc.WaitForSync(credGVR, 5*time.Second) {
		t.Fatal("WaitForSync timed out")
	}

	// Keys should be interned, while values (including repeated bearer tokens)
	// must never enter the value interner or seen filter.
	keysCount, valsCount, seenCount := 0, 0, 0
	for i := range dc.interners.keys.shards {
		sh := &dc.interners.keys.shards[i]
		sh.mu.RLock()
		keysCount += len(sh.m)
		sh.mu.RUnlock()
	}
	for i := range dc.interners.vals.shards {
		sh := &dc.interners.vals.shards[i]
		sh.mu.RLock()
		valsCount += len(sh.m)
		if sh.seen != nil {
			seenCount++
		}
		sh.mu.RUnlock()
	}
	if keysCount == 0 {
		t.Fatal("expected map keys to still be interned for SkipValueInterning GVR")
	}
	if valsCount != 0 || seenCount != 0 {
		t.Fatalf("expected SkipValueInterning GVR to bypass value interner completely, got vals=%d seenShards=%d", valsCount, seenCount)
	}
}

func TestDynamicResourceCache_WatchListDoesNotAdmitOneShotValues(t *testing.T) {
	clientfeaturestesting.SetFeatureDuringTest(t, clientfeatures.WatchListClient, true)

	const uniquePrefix = "unique-status-msg-"
	const bookmark = `{"apiVersion":"example.io/v1","kind":"Widget","metadata":{"resourceVersion":"7","annotations":{"k8s.io/initial-events-end":"true"}}}`
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case q.Get("sendInitialEvents") == "true":
			for i := range 2000 {
				fmt.Fprintf(w, `{"type":"ADDED","object":{"apiVersion":"example.io/v1","kind":"Widget","metadata":{"name":"w-%d","namespace":"prod","resourceVersion":"%d"},"status":{"tier":"backend","message":"%s%06d"}}}`+"\n", i, i+1, uniquePrefix, i)
			}
			fmt.Fprintf(w, `{"type":"BOOKMARK","object":%s}`+"\n", bookmark)
		case q.Get("watch") == "true":
		default:
			http.Error(w, "unexpected non-watchlist LIST", http.StatusInternalServerError)
			return
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	dc, err := NewDynamicResourceCache(DynamicCacheConfig{
		DynamicClient: dynamic.NewForConfigOrDie(&rest.Config{Host: server.URL}),
	})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	defer func() {
		dc.Stop()
		dc.informerWG.Wait()
	}()

	if err := dc.startWatching(gvr, ""); err != nil {
		t.Fatalf("startWatching: %v", err)
	}
	if !dc.WaitForSync(gvr, 15*time.Second) {
		t.Fatal("WaitForSync timed out")
	}

	admittedUnique := 0
	admittedBackend := false
	for i := range dc.interners.vals.shards {
		sh := &dc.interners.vals.shards[i]
		sh.mu.RLock()
		for v := range sh.m {
			if strings.HasPrefix(v, uniquePrefix) {
				admittedUnique++
			}
			if v == "backend" {
				admittedBackend = true
			}
		}
		sh.mu.RUnlock()
	}
	if admittedUnique != 0 {
		t.Fatalf("WatchList startup admitted %d one-shot unique status messages, want 0", admittedUnique)
	}
	if !admittedBackend {
		t.Fatal("expected repeated value \"backend\" to be admitted during WatchList startup")
	}
}
