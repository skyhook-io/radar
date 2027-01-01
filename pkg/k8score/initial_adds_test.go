package k8score

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// An informer reports synced when its store is full, while its handlers may
// still be working through the first list. Objects handled after that point
// existed already, so they must not go out as live changes, and one created
// meanwhile must.
func TestDynamicInitialListIsNotSentLiveAfterSync(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, false)
	loaded := make(chan schema.GroupVersionResource, 2)
	d.config.OnFirstList = func(gvr schema.GroupVersionResource) { loaded <- gvr }
	for i := range 5 {
		api.add(fmt.Sprintf("existing-%d", i))
	}
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var existing, created atomic.Int32
	d.config.OnChange = func(c ResourceChange, _, _ any) {
		<-release
		if c.Existing {
			existing.Add(1)
		} else {
			created.Add(1)
		}
	}
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !d.WaitForSync(emptyKindGVR, 5*time.Second) {
		t.Fatal("informer never synced")
	}
	// Reported while every handler is still held: the store is what readers use.
	select {
	case <-loaded:
	case <-time.After(5 * time.Second):
		t.Fatal("the first list was never reported")
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	w, _ := api.lastWatch()
	w.Add(api.add("live"))
	waitUntilTrue(t, "live in the store", func() bool {
		n, err := d.Count(emptyKindGVR, nil)
		return err == nil && n == 6
	})
	releaseOnce()
	if c := nextChange(t, changes); c.Name != "live" || c.Operation != OpAdd || c.Existing {
		t.Fatalf("first change = %+v, want the add of live", c)
	}
	if len(loaded) != 0 {
		t.Fatal("the first list was reported twice")
	}
	if existing.Load() != 5 || created.Load() != 1 {
		t.Fatalf("OnChange saw %d existing and %d created objects, want 5 and 1", existing.Load(), created.Load())
	}
}

// Without OnFirstList, a consumer has no other signal that a slow list arrived.
func TestDynamicSlowFirstListIsSentLive(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, false)
	d.slowFirstList = 20 * time.Millisecond
	api.add("existing")
	hold := make(chan struct{})
	releaseHold := sync.OnceFunc(func() { close(hold) })
	defer releaseHold()
	api.hold = hold
	if err := d.startWatching(emptyKindGVR, ""); err != nil {
		t.Fatalf("startWatching: %v", err)
	}
	d.mu.RLock()
	entry := d.informers[informerKey{gvr: emptyKindGVR}]
	d.mu.RUnlock()
	waitUntilTrue(t, "the slow list to be noticed", entry.firstListLive.Load)
	releaseHold()
	if c := nextChange(t, changes); c.Name != "existing" || c.Operation != OpAdd || !c.Existing {
		t.Fatalf("change = %+v, want the add of existing, marked as existing", c)
	}
}

func TestDynamicSlowFirstListIsReportedOnce(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, false)
	d.slowFirstList = time.Millisecond
	loaded := make(chan struct{}, 2)
	d.config.OnFirstList = func(schema.GroupVersionResource) { loaded <- struct{}{} }
	handled := make(chan struct{}, 2)
	d.config.OnChange = func(ResourceChange, any, any) { handled <- struct{}{} }
	api.add("existing")
	hold := make(chan struct{})
	releaseHold := sync.OnceFunc(func() { close(hold) })
	defer releaseHold()
	api.hold = hold
	if err := d.startWatching(emptyKindGVR, ""); err != nil {
		t.Fatalf("startWatching: %v", err)
	}
	time.Sleep(50 * time.Millisecond) // well past slowFirstList
	releaseHold()
	for name, signal := range map[string]chan struct{}{"first list report": loaded, "handler": handled} {
		select {
		case <-signal:
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s", name)
		}
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	w, _ := api.lastWatch()
	w.Add(api.add("live"))
	if c := nextChange(t, changes); c.Name != "live" {
		t.Fatalf("first change = %+v, want only the add of live", c)
	}
}

// What a later list finds appeared while nobody was watching, so it is new.
func TestDynamicRelistFindsNewObjectsLive(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, false)
	api.add("existing")
	if err := d.startWatching(emptyKindGVR, ""); err != nil {
		t.Fatalf("startWatching: %v", err)
	}
	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	api.add("missed")
	w, _ := api.lastWatch()
	w.Error(&metav1.Status{Status: metav1.StatusFailure, Code: http.StatusGone, Reason: metav1.StatusReasonExpired})
	if c := nextChange(t, changes); c.Name != "missed" || c.Operation != OpAdd || c.Existing {
		t.Fatalf("first change = %+v, want the add of missed", c)
	}
}

func nextChange(t *testing.T, changes <-chan ResourceChange) ResourceChange {
	t.Helper()
	select {
	case c := <-changes:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no change arrived")
		return ResourceChange{}
	}
}

func TestSuppressInitialAddsCoversHandlersStillRunningAfterSync(t *testing.T) {
	var existing []runtime.Object
	for i := range 5 {
		existing = append(existing, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("existing-%d", i), Namespace: "default"}})
	}
	client := fake.NewSimpleClientset(existing...)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	delivered := make(chan ResourceChange, 10)
	rc, err := NewResourceCache(CacheConfig{
		Client:              client,
		ResourceTypes:       map[string]bool{Pods: true},
		SuppressInitialAdds: true,
		OnReceived:          func(string) { <-release },
		OnChange:            func(c ResourceChange, _, _ any) { delivered <- c },
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()
	releaseOnce()

	live := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "live", Namespace: "default"}}
	if _, err := client.CoreV1().Pods("default").Create(context.Background(), live, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create pod: %v", err)
	}
	select {
	case c := <-delivered:
		if c.Name != "live" {
			t.Fatalf("first delivered change = %s %s, want the add of live", c.Operation, c.Name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a pod created after the first list was not delivered")
	}
}

// A consumer that reads the store once the sync is complete has not seen a kind
// whose list was still pending, so that kind's objects must arrive as adds.
func TestSuppressInitialAddsDeliversKindsThatSyncLate(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "late", Namespace: "default"}})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		<-release
		return false, nil, nil
	})
	delivered := make(chan ResourceChange, 10)
	rc, err := NewResourceCache(CacheConfig{
		Client:              client,
		ResourceTypes:       map[string]bool{Pods: true},
		SuppressInitialAdds: true,
		SyncTimeout:         50 * time.Millisecond,
		OnChange:            func(c ResourceChange, _, _ any) { delivered <- c },
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()
	releaseOnce()
	select {
	case c := <-delivered:
		if c.Name != "late" {
			t.Fatalf("delivered %s, want late", c.Name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a kind that synced after the initial sync never reached OnChange")
	}
}

// A kind read through several namespaces can have a handler at work in one while
// another is still loading, which makes the whole kind late.
func TestSuppressInitialAddsDeliversObjectsInHandWhenTheirKindTurnsLate(t *testing.T) {
	pod := func(namespace string) runtime.Object {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: namespace}}
	}
	client := fake.NewSimpleClientset(pod("alpha"), pod("beta"))
	// An error, not a wait: the fake serves one call at a time.
	client.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return a.GetNamespace() == "beta", nil, errors.New("beta is not answering")
	})
	inHand, releaseHandler := make(chan struct{}), make(chan struct{})
	releaseHandlerOnce := sync.OnceFunc(func() { close(releaseHandler) })
	defer releaseHandlerOnce()
	delivered := make(chan ResourceChange, 10)
	rc, err := NewResourceCache(CacheConfig{
		Client:                  client,
		ResourceTypes:           map[string]bool{Pods: true},
		ResourceScopes:          map[string]ResourceScope{Pods: {Enabled: true, Namespace: "alpha"}},
		ResourceScopeNamespaces: map[string][]string{Pods: {"alpha", "beta"}},
		SuppressInitialAdds:     true,
		SyncTimeout:             50 * time.Millisecond,
		OnReceived: func(string) {
			close(inHand)
			<-releaseHandler
		},
		// The sync timeout starts after this returns.
		OnInformersStarted: func(*ResourceCache) {
			select {
			case <-inHand:
			case <-time.After(5 * time.Second):
				t.Error("scenario: alpha's Pod never reached a handler")
			}
		},
		OnChange: func(c ResourceChange, _, _ any) { delivered <- c },
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()
	releaseHandlerOnce()
	select {
	case c := <-delivered:
		if c.Namespace != "alpha" {
			t.Fatalf("first delivered change is from %s, want alpha", c.Namespace)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Pod already in a handler when its kind turned late was not delivered")
	}
}
