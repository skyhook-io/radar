package k8score

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// An informer reports synced when its store is full, while its handlers may
// still be working through the first list. Objects handled after that point
// existed already, so they must not go out as live changes.
func TestDynamicInitialListIsNotSentLiveAfterSync(t *testing.T) {
	d, api, changes := newEmptyKindCache(t, false)
	for i := range 5 {
		api.add(fmt.Sprintf("existing-%d", i))
	}
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var recorded atomic.Int32
	d.config.OnChange = func(ResourceChange, any, any) {
		<-release
		recorded.Add(1)
	}
	if err := d.EnsureWatching(emptyKindGVR); err != nil {
		t.Fatalf("EnsureWatching: %v", err)
	}
	if !d.WaitForSync(emptyKindGVR, 5*time.Second) {
		t.Fatal("informer never synced")
	}
	time.Sleep(50 * time.Millisecond) // anything else that follows the sync
	releaseOnce()

	waitUntilTrue(t, "the watch", func() bool { return api.watchCount() == 1 })
	w, _ := api.lastWatch()
	w.Add(api.add("live"))
	select {
	case c := <-changes:
		if c.Name != "live" || c.Operation != OpAdd {
			t.Fatalf("first change = %s %s, want the add of live", c.Operation, c.Name)
		}
		if got := recorded.Load(); got != 6 {
			t.Fatalf("OnChange saw %d adds, want the 5 existing objects and live", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an object created after the first list was not sent live")
	}
}

// Screens drawn while a slow list was pending have no other signal that its
// objects arrived.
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
	select {
	case c := <-changes:
		if c.Name != "existing" {
			t.Fatalf("change = %s, want existing", c.Name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("objects of a slow first list were not sent live")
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
	inHand, releaseHandler := make(chan struct{}, 10), make(chan struct{})
	releaseHandlerOnce := sync.OnceFunc(func() { close(releaseHandler) })
	defer releaseHandlerOnce()
	delivered := make(chan ResourceChange, 10)
	rc, err := NewResourceCache(CacheConfig{
		Client:                  client,
		ResourceTypes:           map[string]bool{Pods: true},
		ResourceScopes:          map[string]ResourceScope{Pods: {Enabled: true, Namespace: "alpha"}},
		ResourceScopeNamespaces: map[string][]string{Pods: {"alpha", "beta"}},
		SuppressInitialAdds:     true,
		SyncTimeout:             500 * time.Millisecond,
		OnReceived: func(string) {
			inHand <- struct{}{}
			<-releaseHandler
		},
		OnChange: func(c ResourceChange, _, _ any) { delivered <- c },
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	defer rc.Stop()
	select {
	case <-inHand:
	default:
		t.Fatal("scenario: alpha's Pod must be in a handler when the cache gives up waiting for beta")
	}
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

func TestWaitForSyncRechecksKindsThatStopBeingSynced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var first, second atomic.Bool
		first.Store(true)
		done := make(chan struct{})
		go func() {
			defer close(done)
			waitForSync(t.Context().Done(), first.Load, second.Load)
		}()
		time.Sleep(time.Second)
		first.Store(false)
		second.Store(true)
		time.Sleep(time.Second)
		select {
		case <-done:
			t.Fatal("returned while the first kind was no longer synced")
		default:
		}
		first.Store(true)
		time.Sleep(time.Second)
		select {
		case <-done:
		default:
			t.Fatal("still waiting with every kind synced")
		}
	})
}
