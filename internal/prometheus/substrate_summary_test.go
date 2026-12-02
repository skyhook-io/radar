package prometheus

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/substrate"
)

// stubSubstrateCollection replaces the collectors with ones that count calls
// and concurrency, held until release is closed.
func stubSubstrateCollection(t *testing.T, release <-chan struct{}) (calls map[string]int, peak *atomic.Int32, mu *sync.Mutex) {
	t.Helper()
	calls, peak, mu = map[string]int{}, &atomic.Int32{}, &sync.Mutex{}
	var running atomic.Int32
	hold := func(ctx context.Context, key string) {
		mu.Lock()
		calls[key]++
		mu.Unlock()
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		running.Add(-1)
	}
	prevPool, prevNode := substrateCollectPool, substrateCollectNode
	substrateCollectPool = func(ctx context.Context, _ *Client, p substrate.PoolRef) substrate.PoolService {
		hold(ctx, "p:"+p.Key())
		return substrate.PoolService{Verdict: substrate.ServiceFreeActorSlots}
	}
	substrateCollectNode = func(ctx context.Context, _ *Client, n string) substrate.NodeService {
		hold(ctx, "n:"+n)
		return substrate.NodeService{Verdict: substrate.ServiceNoUploadsOverdue}
	}
	t.Cleanup(func() { substrateCollectPool, substrateCollectNode = prevPool, prevNode })
	return calls, peak, mu
}

func pools(names ...string) []substrate.PoolRef {
	out := make([]substrate.PoolRef, 0, len(names))
	for _, n := range names {
		out = append(out, substrate.PoolRef{Namespace: "ns", Name: n})
	}
	return out
}

func waitCollected(t *testing.T, c *Client) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.substrateSummary.mu.Lock()
		n := c.substrateSummary.workers
		c.substrateSummary.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("collection did not finish")
}

// Callers with different grants share each subject's collection, are
// answered only with the subjects they asked for, and together never run
// more than the connection's bound.
func TestSubstrateServiceSharesSubjectsUnderOneBound(t *testing.T) {
	release := make(chan struct{})
	calls, peak, mu := stubSubstrateCollection(t, release)
	client := summaryTestClient(t)

	var callers [][]substrate.PoolRef
	for i := range 8 {
		callers = append(callers, pools(fmt.Sprintf("p%d", i), fmt.Sprintf("p%d", i+1), "shared"))
	}
	for _, c := range callers {
		if svc := client.SubstrateService(c, nil); svc.Read || svc.Why != substrateCollecting || !svc.Collecting {
			t.Fatalf("before any answer = %+v", svc)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := peak.Load(); got > substrateSummaryParallel {
		t.Errorf("%d subjects collected at once, bound %d", got, substrateSummaryParallel)
	}
	close(release)
	waitCollected(t, client)
	mu.Lock()
	for key, n := range calls {
		if n != 1 {
			t.Errorf("%s collected %d times", key, n)
		}
	}
	mu.Unlock()

	svc := client.SubstrateService(pools("p0", "unknown"), []string{"node-a"})
	if !svc.Read || !slices.Equal(slices.Sorted(maps.Keys(svc.Pools)), []string{"ns/p0", "ns/unknown"}) {
		t.Fatalf("a caller gets exactly its subjects: %+v", svc)
	}
	if svc.Pools["ns/p0"].Verdict != substrate.ServiceFreeActorSlots || svc.Pools["ns/unknown"].Verdict != substrate.ServiceUnknown || svc.Nodes["node-a"].Verdict != substrate.ServiceUnknown {
		t.Errorf("collected, and not yet collected = %+v", svc)
	}
	if svc.ReadAt.IsZero() {
		t.Error("readAt is the oldest answer used")
	}
	// Another connection's answers are not reused.
	otherClient := summaryTestClient(t)
	if other := otherClient.SubstrateService(pools("p0"), nil); other.Read {
		t.Errorf("a new client reused the old one's answer: %+v", other)
	}
	waitCollected(t, client)
}

func summaryTestClient(t *testing.T) *Client {
	t.Helper()
	lifetime, cancel := context.WithCancel(context.Background())
	c := &Client{lifetime: lifetime, cancel: cancel}
	t.Cleanup(func() {
		_ = c.Close()
		waitCollected(t, c)
	})
	return c
}

func TestSubstrateSummaryQueueAndCacheEndWithClient(t *testing.T) {
	release := make(chan struct{})
	stubSubstrateCollection(t, release)
	c := summaryTestClient(t)

	close(release)
	c.SubstrateService(pools("old", "stale"), nil)
	waitCollected(t, c)
	release = make(chan struct{})
	// Use fresh collectors for the second batch. Existing entries survive
	// while a refresh waits, except for entries past the retention limit.
	calls, peak, mu := stubSubstrateCollection(t, release)
	t.Cleanup(func() { _ = c.Close(); waitCollected(t, c) })
	s := &c.substrateSummary
	s.mu.Lock()
	old := s.entries["p:ns/old"]
	old.at = time.Now().Add(-substrateSummaryKeep)
	s.entries["p:ns/old"] = old
	stale := s.entries["p:ns/stale"]
	stale.at = time.Now().Add(-substrateSummaryTTL)
	s.entries["p:ns/stale"] = stale
	s.mu.Unlock()

	names := make([]string, 4*substrateSummaryQueue)
	for i := range names {
		names[i] = fmt.Sprintf("pool-%d", i)
	}
	asked := append(pools("old", "stale"), pools(names...)...)
	for range 2 {
		view := c.SubstrateService(asked, nil)
		if !view.Read || view.Pools["ns/old"].Verdict != substrate.ServiceUnknown ||
			view.Pools["ns/stale"].Verdict != substrate.ServiceFreeActorSlots {
			t.Fatalf("expired and refreshing entries: %+v, %+v", view.Pools["ns/old"], view.Pools["ns/stale"])
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for peak.Load() < substrateSummaryParallel && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if peak.Load() != substrateSummaryParallel {
		t.Fatalf("parallel collectors = %d", peak.Load())
	}
	s.mu.Lock()
	queued, pending := len(s.queue), len(s.pending)
	s.mu.Unlock()
	if queued > substrateSummaryQueue || pending != queued+substrateSummaryParallel {
		t.Fatalf("queued = %d, pending = %d", queued, pending)
	}
	_ = c.Close()
	waitCollected(t, c)
	mu.Lock()
	started := len(calls)
	mu.Unlock()
	if started != substrateSummaryParallel {
		t.Errorf("%d jobs started when closing, want just the active jobs", started)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries)+len(s.pending)+len(s.queue) != 0 {
		t.Error("closed Client retained Substrate summary work or answers")
	}
}
