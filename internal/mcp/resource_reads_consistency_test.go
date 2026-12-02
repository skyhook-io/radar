package mcp

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// A kind Radar first watched namespace by namespace is promoted to one
// cluster-wide informer when its identity gains cluster-wide list. A read that
// lands on the replacement before it has loaded must not stand as complete,
// even though the scope reads as synced both before and after it.
func TestDynamicReadRepeatsWhenItsWatchIsReplacedMidRead(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	gvr := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	present := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.test/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "present", "namespace": "alpha"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList"}, present)
	// Cluster-wide list is refused until promote is set; while hold is set,
	// the cluster-wide informer's initial list fails, so it serves an empty
	// store until hold clears.
	var promote, hold atomic.Bool
	var clusterLists atomic.Int32
	dyn.PrependReactor("list", "widgets", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() != "" {
			return false, nil, nil
		}
		if !promote.Load() {
			return true, nil, collectorRefusal(gvr.GroupResource(), "list", "")
		}
		if clusterLists.Add(1) > 1 && hold.Load() {
			return true, nil, fmt.Errorf("initial list held")
		}
		return false, nil, nil
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "Widget", Namespaced: true,
		Verbs: []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	d := k8s.GetDynamicResourceCache()
	if _, err := d.List(gvr, "alpha"); err != nil {
		t.Fatal(err)
	}
	if !d.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("the namespace informer did not sync")
	}

	reads := 0
	items, err := readDynamicScope(context.Background(), "widgets", gvr.Group, "alpha", "list", func() ([]*unstructured.Unstructured, error) {
		reads++
		if reads > 1 {
			return d.List(gvr, "alpha")
		}
		promote.Store(true)
		hold.Store(true)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		rows, err := d.List(gvr, "alpha")
		if err != nil || len(rows) != 0 || d.IsNamespaceSynced(gvr, "alpha") {
			t.Fatalf("scenario: the first read should land on an unloaded replacement, got %d rows, err %v, synced %v", len(rows), err, d.IsNamespaceSynced(gvr, "alpha"))
		}
		hold.Store(false)
		if !d.WaitForSync(gvr, 5*time.Second) {
			t.Fatal("the replacement did not sync")
		}
		return rows, nil
	})
	if err != nil || len(items) != 1 || reads != 2 {
		t.Fatalf("got %d rows, err %v, after %d reads; want the loaded replacement's 1 row from a second read", len(items), err, reads)
	}
}

// A get that finds its object answers with it even while the store holding it
// hasn't finished loading: the object exists. Only a miss waits for a complete
// store. Here every list is held, so the store never loads.
func TestDynamicGetFoundInALoadingStoreStands(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	gvr := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	present := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.test/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "present", "namespace": "alpha"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList"}, present)
	dyn.PrependReactor("list", "widgets", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("initial list held")
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "Widget", Namespaced: true,
		Verbs: []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	obj, err := readDynamicScope(context.Background(), "widgets", gvr.Group, "alpha", "get", func() (*unstructured.Unstructured, error) {
		return present, nil
	})
	if err != nil || obj != present {
		t.Fatalf("get found in a loading store = %v, %v; want the object", obj, err)
	}
	if k8s.GetDynamicResourceCache().IsNamespaceSynced(gvr, "alpha") {
		t.Fatal("fixture: the store loaded, so this didn't test a loading one")
	}
}

func TestDynamicGetRetryHitStandsDuringPromotion(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	gvr := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	present := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.test/v1", "kind": "Widget", "metadata": map[string]any{"name": "present", "namespace": "alpha"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList"}, present)
	var allowNamespace, promote atomic.Bool
	dyn.PrependReactor("list", "widgets", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "" {
			if !promote.Load() {
				return true, nil, collectorRefusal(gvr.GroupResource(), "list", "")
			}
		} else if a.(ktesting.ListActionImpl).GetListOptions().Limit != 1 && !allowNamespace.Load() {
			// Hold every list but Radar's access probe (Limit 1): the
			// reflector pages its initial list with Limit 500, not 0.
			return true, nil, fmt.Errorf("initial list held")
		}
		return false, nil, nil
	})
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "Widget", Namespaced: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	d := k8s.GetDynamicResourceCache()
	if _, err := d.List(gvr, "alpha"); err != nil {
		t.Fatal(err)
	}
	if d.IsNamespaceSynced(gvr, "alpha") {
		t.Fatal("fixture already synced")
	}
	reads := 0
	result, err := readDynamicScope(context.Background(), "widgets", gvr.Group, "alpha", "get", func() (*unstructured.Unstructured, error) {
		reads++
		if reads == 1 {
			allowNamespace.Store(true)
			if !d.WaitForSync(gvr, 5*time.Second) {
				t.Fatal("namespace did not sync")
			}
			return nil, k8score.ErrResourceNotFound
		}
		obj, err := d.Get(gvr, "alpha", "present")
		if err != nil {
			t.Fatal(err)
		}
		promote.Store(true)
		if err := d.EnsureWatching(gvr); err != nil {
			t.Fatal(err)
		}
		return obj, nil
	})
	if err != nil || result == nil || result.GetName() != "present" || reads != 2 {
		t.Fatalf("get retry: %v, %v, reads=%d", result, err, reads)
	}
}
