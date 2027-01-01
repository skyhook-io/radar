package k8score

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

var emptyKindGVR = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}

// emptyKindAPI is an API server for one kind whose objects and list version
// the test sets, and whose watches the test drives.
type emptyKindAPI struct {
	mu       sync.Mutex
	rv       string
	objects  []unstructured.Unstructured
	listErr  error
	hold     chan struct{} // when set, full lists (not limit=1) wait for it to close
	lists    int
	watches  []*watch.FakeWatcher
	watchRVs []string
}

func newEmptyKindCache(t *testing.T, lazy bool) (*DynamicResourceCache, *emptyKindAPI, chan ResourceChange) {
	t.Helper()
	api := &emptyKindAPI{rv: "100"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{emptyKindGVR: "WidgetList"})
	dyn.PrependReactor("list", "widgets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		api.mu.Lock()
		hold := api.hold
		api.mu.Unlock()
		if hold != nil && action.(k8stesting.ListActionImpl).ListOptions.Limit != 1 {
			<-hold
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		api.lists++
		if api.listErr != nil {
			return true, nil, api.listErr
		}
		list := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "WidgetList"}}
		list.SetResourceVersion(api.rv)
		for i := range api.objects {
			list.Items = append(list.Items, *api.objects[i].DeepCopy())
		}
		return true, list, nil
	})
	dyn.PrependWatchReactor("widgets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		api.mu.Lock()
		defer api.mu.Unlock()
		w := watch.NewFakeWithChanSize(10, false)
		api.watches = append(api.watches, w)
		api.watchRVs = append(api.watchRVs, action.(k8stesting.WatchAction).GetWatchRestrictions().ResourceVersion)
		return true, w, nil
	})
	changes := make(chan ResourceChange, 10)
	d, err := NewDynamicResourceCache(DynamicCacheConfig{DynamicClient: dyn, Changes: changes, WatchEmptyKindsLazily: lazy})
	if err != nil {
		t.Fatalf("NewDynamicResourceCache: %v", err)
	}
	t.Cleanup(d.Stop)
	return d, api, changes
}

func (a *emptyKindAPI) listCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lists
}

func (a *emptyKindAPI) watchCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.watches)
}

func (a *emptyKindAPI) lastWatch() (*watch.FakeWatcher, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.watches[len(a.watches)-1], a.watchRVs[len(a.watchRVs)-1]
}

func (a *emptyKindAPI) add(name string) *unstructured.Unstructured {
	a.mu.Lock()
	defer a.mu.Unlock()
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget"}}
	u.SetNamespace("team")
	u.SetName(name)
	u.SetResourceVersion("101")
	u.SetCreationTimestamp(metav1.Now())
	a.objects = append(a.objects, *u)
	a.rv = "101"
	return u
}

func emptyWatchHeld(d *DynamicResourceCache) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	e := d.informers[informerKey{gvr: emptyKindGVR}]
	if e == nil {
		return false
	}
	_, ok := e.informer.(*emptyKindWatch)
	return ok
}

func informerHeld(d *DynamicResourceCache) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	e := d.informers[informerKey{gvr: emptyKindGVR}]
	if e == nil {
		return false
	}
	_, ok := e.informer.(cache.SharedIndexInformer)
	return ok
}

func TestEmptyKindIsWatchedWithoutInformerAndReadsEmpty(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !emptyWatchHeld(d) {
		t.Fatal("an empty kind should be held by an emptyKindWatch")
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	if _, rv := api.lastWatch(); rv != "100" {
		t.Fatalf("watch started at %q, want the list's version 100", rv)
	}
	items, err := d.List(emptyKindGVR, "")
	if err != nil || len(items) != 0 {
		t.Fatalf("List = %d items, %v; want empty", len(items), err)
	}
	if n, err := d.Count(emptyKindGVR, []string{"team"}); err != nil || n != 0 {
		t.Fatalf("Count = %d, %v; want 0", n, err)
	}
	if !d.IsClusterWideSynced(emptyKindGVR) {
		t.Fatal("an empty kind's answer should be complete")
	}
	if got := d.Observation(emptyKindGVR).State; got != DynamicObservationSynced {
		t.Fatalf("observation = %q, want synced", got)
	}
}

func TestEmptyKindPromotesOnFirstObjectAndSendsItLive(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, true)
	var firstLists atomic.Int32
	d.config.OnFirstList = func(string, schema.GroupVersionResource, []string) { firstLists.Add(1) }
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	var handled sync.WaitGroup
	handled.Add(1)
	if err := d.AddGVRChangeHandler(emptyKindGVR, cache.ResourceEventHandlerFuncs{AddFunc: func(any) { handled.Done() }}); err != nil {
		t.Fatalf("AddGVRChangeHandler: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	since, ok := d.WatchedSince(emptyKindGVR)
	if !ok {
		t.Fatal("an empty kind should report since when it is watched")
	}

	w, _ := api.lastWatch()
	w.Add(api.add("first"))

	waitUntilTrue(t, "the informer", func() bool { return informerHeld(d) && d.IsClusterWideSynced(emptyKindGVR) })
	if _, err := d.Get(emptyKindGVR, "team", "first"); err != nil {
		t.Fatalf("Get after promotion: %v", err)
	}
	if got, _ := d.WatchedSince(emptyKindGVR); !got.Equal(since) {
		t.Fatalf("WatchedSince = %v after promotion, want %v: the kind was watched all along", got, since)
	}
	select {
	case c := <-changes:
		if c.Name != "first" || c.Operation != OpAdd || c.Existing {
			t.Fatalf("change = %+v, want the add of first", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first object was not sent as a live change")
	}
	handled.Wait()
	if n := firstLists.Load(); n != 0 {
		t.Fatalf("OnFirstList called %d times for objects sent live", n)
	}
}

func TestEmptyKindRelistsAfterWatchError(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })

	// The version expired while the kind stayed empty: watch again from the
	// new list's version.
	api.mu.Lock()
	api.rv = "200"
	api.mu.Unlock()
	w, _ := api.lastWatch()
	w.Error(&apierrors.NewResourceExpired("too old").ErrStatus)
	waitUntilTrue(t, "a second watch", func() bool { return api.watchCount() == 2 })
	if _, rv := api.lastWatch(); rv != "200" {
		t.Fatalf("rewatch started at %q, want the new list's version 200", rv)
	}
	if !emptyWatchHeld(d) {
		t.Fatal("a kind still empty should stay on its watch")
	}

	// An object created while the watch was down is found by the list.
	api.add("missed")
	w, _ = api.lastWatch()
	w.Error(&apierrors.NewInternalError(errors.New("boom")).ErrStatus)
	waitUntilTrue(t, "the informer", func() bool { return informerHeld(d) && d.IsClusterWideSynced(emptyKindGVR) })
	if _, err := d.Get(emptyKindGVR, "team", "missed"); err != nil {
		t.Fatalf("Get after promotion: %v", err)
	}
}

func TestEmptyKindKeepsWatchWhileListFails(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	api.mu.Lock()
	api.listErr = apierrors.NewGenericServerResponse(http.StatusServiceUnavailable, "list", emptyKindGVR.GroupResource(), "", "down", 1, true)
	api.mu.Unlock()
	lists := api.listCount()
	w, _ := api.lastWatch()
	w.Stop()
	waitUntilTrue(t, "a relist", func() bool { return api.listCount() > lists })
	if !emptyWatchHeld(d) {
		t.Fatal("a failing list is no reason to start the informer")
	}
	api.mu.Lock()
	api.listErr = nil
	api.mu.Unlock()
	waitUntilTrue(t, "a new watch", func() bool { return api.watchCount() >= 2 })
}

// Startup warm-up waits on the kind's current entry, so a kind promoted
// while it waits is waited for until its informer has listed.
func TestEmptyKindSyncFollowsPromotion(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	synced := d.syncedNow(informerKey{gvr: emptyKindGVR})
	if !synced() {
		t.Fatal("an empty kind's watch is synced")
	}
	hold := make(chan struct{})
	api.mu.Lock()
	api.hold = hold
	api.mu.Unlock()
	w, _ := api.lastWatch()
	w.Add(api.add("first"))
	waitUntilTrue(t, "the informer", func() bool { return informerHeld(d) })
	if synced() {
		t.Fatal("synced while the replacing informer's list is held")
	}
	close(hold)
	waitUntilTrue(t, "the informer to sync", synced)
}

// A watch that keeps ending at once without an error may be dropping
// events, so each such end is followed by a list.
func TestEmptyKindFindsObjectWhileWatchesEndSilently(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	api.add("unseen")
	w, _ := api.lastWatch()
	w.Stop()
	waitUntilTrue(t, "the informer", func() bool { return informerHeld(d) && d.IsClusterWideSynced(emptyKindGVR) })
	if _, err := d.Get(emptyKindGVR, "team", "unseen"); err != nil {
		t.Fatalf("Get after promotion: %v", err)
	}
}

func TestEmptyKindWatchEndsWithCache(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	w, _ := api.lastWatch()
	d.Stop()
	waitUntilTrue(t, "the watch to close", func() bool { return w.IsStopped() })
	if !emptyWatchHeld(d) {
		t.Fatal("a stopped cache must not start an informer")
	}
}

func TestKindWithObjectsOrOptionOffGetsInformer(t *testing.T) {
	d, api, _ := newEmptyKindCache(t, true)
	api.add("present")
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !informerHeld(d) {
		t.Fatal("a kind with objects needs its informer")
	}

	off, _, _ := newEmptyKindCache(t, false)
	if err := off.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !informerHeld(off) {
		t.Fatal("without WatchEmptyKindsLazily every kind gets its informer")
	}
}
