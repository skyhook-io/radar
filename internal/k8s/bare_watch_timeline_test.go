package k8s

import (
	"context"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/timeline"
)

func TestBareWatchPromotionRecordsLiveAddEvenWhenOlderThan30s(t *testing.T) {
	defer ResetTestDynamicState()
	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	var (
		mu      sync.Mutex
		objects []*unstructured.Unstructured
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		for _, o := range objects {
			lst.Items = append(lst.Items, *o.DeepCopy())
		}
		return true, lst, nil
	})
	bareW := watch.NewFake()
	infW := watch.NewFake()
	t.Cleanup(func() { bareW.Stop(); infW.Stop() })
	var wc atomic.Int32
	bareReady := make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		if wc.Add(1) == 1 {
			close(bareReady)
			return true, bareW, nil
		}
		return true, infW, nil
	})

	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group:      gvr.Group,
		Version:    gvr.Version,
		Kind:       "Widget",
		Name:       gvr.Resource,
		Namespaced: true,
		IsCRD:      true,
		Verbs:      []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	// Mark typed initial sync complete so we specifically exercise the >30s age rule.
	Current().cacheState().initialSyncComplete.Store(true)

	dc := GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	<-bareReady

	if dc.GetBareWatchCount() != 1 || dc.GetInformerCount() != 0 {
		t.Fatalf("expected bare watch before trigger: bare=%d inf=%d", dc.GetBareWatchCount(), dc.GetInformerCount())
	}

	// Both objects carry a creationTimestamp older than 30s (e.g. slow handoff / clock skew).
	oldTime := metav1.NewTime(time.Now().Add(-5 * time.Minute)).Format(time.RFC3339)
	triggerObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-trigger",
			"namespace":         "default",
			"uid":               "uid-trigger",
			"resourceVersion":   "101",
			"creationTimestamp": oldTime,
		},
	}}
	handoffObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-handoff",
			"namespace":         "default",
			"uid":               "uid-handoff",
			"resourceVersion":   "102",
			"creationTimestamp": oldTime,
		},
	}}

	mu.Lock()
	objects = append(objects, triggerObj.DeepCopy(), handoffObj.DeepCopy())
	mu.Unlock()

	bareW.Add(triggerObj.DeepCopy())

	deadline := time.Now().Add(5 * time.Second)
	for dc.GetInformerCount() != 1 || !dc.IsSynced(gvr) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for promotion: inf=%d bare=%d synced=%v", dc.GetInformerCount(), dc.GetBareWatchCount(), dc.IsSynced(gvr))
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Wait for both informer events to land in the timeline store.
	var liveAdds []timeline.TimelineEvent
	for time.Now().Before(deadline) {
		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds: []string{"Widget"}, Namespaces: []string{"default"},
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		liveAdds = nil
		for _, e := range events {
			if e.Source == timeline.SourceInformer && e.EventType == timeline.EventTypeAdd {
				liveAdds = append(liveAdds, e)
			}
		}
		if len(liveAdds) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	// Re-query to make sure no duplicate arrived.
	events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
		Kinds: []string{"Widget"}, Namespaces: []string{"default"},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	counts := map[string]int{}
	for _, e := range events {
		if e.Source == timeline.SourceInformer && e.EventType == timeline.EventTypeAdd {
			counts[e.Name]++
		}
	}
	if counts["w-trigger"] != 1 {
		t.Fatalf("w-trigger live add count = %d, want 1 (all events: %+v)", counts["w-trigger"], events)
	}
	if counts["w-handoff"] != 1 {
		t.Fatalf("w-handoff live add count = %d, want 1 (all events: %+v)", counts["w-handoff"], events)
	}
}

func TestBareWatchContextSwitchLeavesNoGoroutines(t *testing.T) {
	defer ResetTestDynamicState()

	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		return true, lst, nil
	})
	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group:      gvr.Group,
		Version:    gvr.Version,
		Kind:       "Widget",
		Name:       gvr.Resource,
		Namespaced: true,
		IsCRD:      true,
		Verbs:      []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}

	label := pprof.Labels("bare-switch-test", t.Name())
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), label))
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })

	dc := GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if dc.GetBareWatchCount() != 1 {
		t.Fatalf("GetBareWatchCount = %d, want 1", dc.GetBareWatchCount())
	}

	// Simulate context switch tearing down the old connection's dynamic cache.
	ResetDynamicResourceCache()

	labelLine := `# labels: {"bare-switch-test":"` + t.Name() + `"}`
	deadline := time.Now().Add(3 * time.Second)
	for {
		var buf strings.Builder
		if err := pprof.Lookup("goroutine").WriteTo(&buf, 1); err != nil {
			t.Fatalf("goroutine profile: %v", err)
		}
		leaked := false
		for _, g := range strings.Split(buf.String(), "\n\n") {
			if strings.Contains(g, labelLine) && strings.Contains(g, "runBareWatch") {
				leaked = true
				break
			}
		}
		if !leaked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("bare watch goroutine leaked after context switch")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBareWatchDeleteDuringHandoffDoesNotPoisonTimelineSeen(t *testing.T) {
	defer ResetTestDynamicState()
	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	listEntered := make(chan struct{}, 2)
	releaseList := make(chan struct{})
	var listCalls atomic.Int32
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if listCalls.Add(1) == 2 {
			listEntered <- struct{}{}
			<-releaseList
		}
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		return true, lst, nil
	})
	bareW, infW := watch.NewFake(), watch.NewFake()
	t.Cleanup(func() { bareW.Stop(); infW.Stop() })
	var wc atomic.Int32
	bareReady, infReady := make(chan struct{}), make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		switch wc.Add(1) {
		case 1:
			close(bareReady)
			return true, bareW, nil
		case 2:
			close(infReady)
			return true, infW, nil
		default:
			return true, infW, nil
		}
	})

	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group:      gvr.Group,
		Version:    gvr.Version,
		Kind:       "Widget",
		Name:       gvr.Resource,
		Namespaced: true,
		IsCRD:      true,
		Verbs:      []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	Current().cacheState().initialSyncComplete.Store(true)

	dc := GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	<-bareReady

	now := metav1.NewTime(time.Now()).Format(time.RFC3339)
	ephemeral := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-reuse",
			"namespace":         "default",
			"uid":               "uid-1",
			"resourceVersion":   "101",
			"creationTimestamp": now,
		},
	}}
	bareW.Add(ephemeral)

	select {
	case <-listEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("promoted informer never started List")
	}
	close(releaseList)
	<-infReady

	deadline := time.Now().Add(5 * time.Second)
	for !dc.IsSynced(gvr) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for promoted informer sync")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	clusterCtx := TimelineClusterContext(Current().ContextName())
	if timeline.GetStore().IsResourceSeen(clusterCtx, gvr.Group, "Widget", "default", "w-reuse") {
		t.Fatal("delete-during-handoff left timeline IsResourceSeen=true")
	}

	// A future object with the same name must be recorded, not dropped as already_seen.
	recreated := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-reuse",
			"namespace":         "default",
			"uid":               "uid-2",
			"resourceVersion":   "102",
			"creationTimestamp": now,
		},
	}}
	infW.Add(recreated)

	for time.Now().Before(deadline) {
		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds: []string{"Widget"}, Namespaces: []string{"default"},
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		for _, e := range events {
			if e.Source == timeline.SourceInformer && e.EventType == timeline.EventTypeAdd && e.UID == "uid-2" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("recreated object with same name was not recorded in timeline")
}

func TestBareWatchDeletedTriggerKeepsTimelineSeenConsistent(t *testing.T) {
	defer ResetTestDynamicState()
	timeline.ResetStore()
	defer timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}

	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "widgets"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
	)
	dyn.PrependReactor("list", "widgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		lst := &unstructured.UnstructuredList{}
		lst.SetResourceVersion("100")
		return true, lst, nil
	})
	bareW, infW := watch.NewFake(), watch.NewFake()
	t.Cleanup(func() { bareW.Stop(); infW.Stop() })
	var wc atomic.Int32
	bareReady, infReady := make(chan struct{}), make(chan struct{})
	dyn.PrependWatchReactor("widgets", func(k8stesting.Action) (bool, watch.Interface, error) {
		switch wc.Add(1) {
		case 1:
			close(bareReady)
			return true, bareW, nil
		case 2:
			close(infReady)
			return true, infW, nil
		default:
			return true, infW, nil
		}
	})

	if err := InitTestDynamicResourceCache(dyn, []APIResource{{
		Group:      gvr.Group,
		Version:    gvr.Version,
		Kind:       "Widget",
		Name:       gvr.Resource,
		Namespaced: true,
		IsCRD:      true,
		Verbs:      []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	Current().cacheState().initialSyncComplete.Store(true)

	dc := GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	<-bareReady

	now := metav1.NewTime(time.Now()).Format(time.RFC3339)
	deleted := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-del",
			"namespace":         "default",
			"uid":               "uid-del",
			"resourceVersion":   "101",
			"creationTimestamp": now,
		},
	}}
	bareW.Delete(deleted)
	<-infReady

	deadline := time.Now().Add(5 * time.Second)
	var sawDelete bool
	for time.Now().Before(deadline) {
		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds: []string{"Widget"}, Namespaces: []string{"default"},
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		for _, e := range events {
			if e.Source == timeline.SourceInformer && e.EventType == timeline.EventTypeDelete && e.UID == "uid-del" {
				sawDelete = true
				break
			}
		}
		if sawDelete {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawDelete {
		t.Fatal("deleted trigger was not recorded in timeline")
	}

	clusterCtx := TimelineClusterContext(Current().ContextName())
	if timeline.GetStore().IsResourceSeen(clusterCtx, gvr.Group, "Widget", "default", "w-del") {
		t.Fatal("deleted trigger left timeline IsResourceSeen=true")
	}

	// A future object with the same name must be recorded cleanly.
	created := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name":              "w-del",
			"namespace":         "default",
			"uid":               "uid-after",
			"resourceVersion":   "102",
			"creationTimestamp": now,
		},
	}}
	infW.Add(created)

	for time.Now().Before(deadline) {
		events, err := timeline.GetStore().Query(context.Background(), timeline.QueryOptions{
			Kinds: []string{"Widget"}, Namespaces: []string{"default"},
		})
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		for _, e := range events {
			if e.Source == timeline.SourceInformer && e.EventType == timeline.EventTypeAdd && e.UID == "uid-after" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("subsequent add after deleted trigger was not recorded in timeline")
}
