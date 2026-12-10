package k8score

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestDropUnstructuredManagedFields_InternsKeysAndRepeatedValuesAcrossGC(t *testing.T) {
	unstructuredKeyInterner.reset()
	unstructuredValInterner.reset()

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

	want1 := decode(raw1)
	u1 := decode(raw1)
	u2 := decode(raw2)

	if _, err := DropUnstructuredManagedFields(u1); err != nil {
		t.Fatalf("transform u1: %v", err)
	}
	// Force GC between transforms to verify sharing survives across GC cycles
	// (e.g. steady-state watch updates hours after initial sync).
	runtime.GC()
	runtime.GC()
	if _, err := DropUnstructuredManagedFields(u2); err != nil {
		t.Fatalf("transform u2: %v", err)
	}

	if !equality.Semantic.DeepEqual(want1.Object, u1.Object) {
		t.Fatalf("interning changed object semantics:\ngot:  %#v\nwant: %#v", u1.Object, want1.Object)
	}

	// Verify map keys share backing memory across separately decoded objects.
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
	if unsafe.StringData(mapKey(spec1, "nested")) != unsafe.StringData(mapKey(spec2, "nested")) {
		t.Error("nested map key \"nested\" was not interned across objects")
	}

	// Verify repeated short string values (nested maps, nested "name", and slices) share backing memory.
	meta1 := u1.Object["metadata"].(map[string]any)
	meta2 := u2.Object["metadata"].(map[string]any)
	if unsafe.StringData(meta1["namespace"].(string)) != unsafe.StringData(meta2["namespace"].(string)) {
		t.Error("metadata.namespace value was not interned")
	}
	tags1 := spec1["tags"].([]any)
	tags2 := spec2["tags"].([]any)
	if unsafe.StringData(tags1[0].(string)) != unsafe.StringData(tags2[0].(string)) {
		t.Error("slice string element was not interned")
	}
	item1 := spec1["nested"].([]any)[0].(map[string]any)
	item2 := spec2["nested"].([]any)[0].(map[string]any)
	if unsafe.StringData(item1["severity"].(string)) != unsafe.StringData(item2["severity"].(string)) {
		t.Error("slice-of-map string value was not interned")
	}
	if unsafe.StringData(item1["name"].(string)) != unsafe.StringData(item2["name"].(string)) {
		t.Error("nested \"name\" value should be interned")
	}

	// Verify high-cardinality metadata fields (including top-level metadata.name)
	// and >256-byte blobs skip interning.
	for _, field := range []string{"name", "uid", "resourceVersion", "creationTimestamp"} {
		s1 := meta1[field].(string)
		s2 := meta2[field].(string)
		if unsafe.StringData(s1) == unsafe.StringData(s2) {
			t.Errorf("high-cardinality metadata.%s should skip interning", field)
		}
	}
	if unsafe.StringData(spec1["blob"].(string)) == unsafe.StringData(spec2["blob"].(string)) {
		t.Error("string exceeding maxInternedUnstructuredStringLen should skip interning")
	}
}

func TestDropUnstructuredManagedFields_InterningEdgeCasesAndIdempotency(t *testing.T) {
	// Nil and empty Object maps must not panic.
	nilObj := &unstructured.Unstructured{}
	if _, err := DropUnstructuredManagedFields(nilObj); err != nil {
		t.Fatalf("nil Object: %v", err)
	}
	if nilObj.Object != nil {
		t.Fatalf("expected nil Object to stay nil, got %v", nilObj.Object)
	}

	emptyObj := &unstructured.Unstructured{Object: map[string]any{}}
	if _, err := DropUnstructuredManagedFields(emptyObj); err != nil {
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
	if _, err := DropUnstructuredManagedFields(u); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	afterPass1 := u.DeepCopy()
	if _, err := DropUnstructuredManagedFields(u); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if !equality.Semantic.DeepEqual(afterPass1.Object, u.Object) {
		t.Fatalf("second transform pass altered object:\npass1: %#v\npass2: %#v", afterPass1.Object, u.Object)
	}

	// A warm second pass on a generic object must allocate nothing.
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := DropUnstructuredManagedFields(u); err != nil {
			t.Fatalf("pass: %v", err)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm second DropUnstructuredManagedFields pass allocated %.1f times, want 0", allocs)
	}

	// Even a freshly decoded object (distinct string backing arrays for every
	// key and value) must allocate nothing during DropUnstructuredManagedFields
	// once keys/values are in the interner tables (reuses pre-boxed any values).
	raw := []byte(`{"apiVersion":"example.io/v1","kind":"Widget","metadata":{"name":"w2","namespace":"prod"},"spec":{"tags":["alpha","beta"],"nested":[{"k":"v"}]}}`)
	warm := &unstructured.Unstructured{}
	_ = warm.UnmarshalJSON(raw)
	_, _ = DropUnstructuredManagedFields(warm)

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
		if _, err := DropUnstructuredManagedFields(fresh[idx]); err != nil {
			t.Fatalf("fresh pass: %v", err)
		}
		idx++
	})
	if freshAllocs != 0 {
		t.Fatalf("warm-table DropUnstructuredManagedFields on freshly decoded object allocated %.1f times, want 0", freshAllocs)
	}
}

func TestBoundedStringInterner_BoundsShardSizeAndIsConcurrencySafe(t *testing.T) {
	in := newBoundedStringInterner(16)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 200 {
				s := fmt.Sprintf("w%d-k%d", worker, i)
				got := in.intern(s)
				if got != s {
					t.Errorf("intern(%q) = %q", s, got)
				}
			}
		}(g)
	}
	wg.Wait()

	for i := range in.shards {
		sh := &in.shards[i]
		sh.mu.RLock()
		n := len(sh.m)
		sh.mu.RUnlock()
		if n > 16 {
			t.Errorf("shard %d grew to %d entries, want <= 16", i, n)
		}
	}
}
