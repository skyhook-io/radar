package k8s

import (
	"bytes"
	"log"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/k8score"
)

type closeRecorder struct{ closed *bool }

func (r closeRecorder) Close() error { *r.closed = true; return nil }

func TestConnectionCloseStopsInOrderDespitePanic(t *testing.T) {
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	conn := &Connection{}
	var integrationsClosed bool
	conn.integrations.Store(&integrationSlot{set: closeRecorder{&integrationsClosed}})
	forwards := conn.PortForwards()
	typed, dynamic := conn.cacheState(), conn.dynamicCacheState()
	cancelDynamic := dynamic.cancel
	dynamic.cancel = func() {
		if !integrationsClosed || !forwards.Closed() || !conn.metricsClosed || typed.closed {
			t.Error("dynamic stop must follow integrations, forwards and metrics and precede typed stop")
		}
		cancelDynamic()
		panic("dynamic stop panicked")
	}
	if err := conn.InitTimeline(timeline.DefaultStoreConfig()); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	conn.Close()
	log.SetOutput(previous)

	if !typed.closed || dynamic.lifetime.Err() == nil || !conn.timelineBinding.Retired() || conn.Integrations() != nil {
		t.Fatal("Close left a step running after an earlier step panicked")
	}
	var order []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if _, step, ok := strings.Cut(line, "Stopping "); ok {
			order = append(order, step)
		}
	}
	want := []string{"integrations...", "automatic port-forwards...", "metrics history...", "dynamic resource cache...", "resource cache...", "timeline..."}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("stop order = %v, want %v", order, want)
	}
	if !strings.Contains(logs.String(), "PANIC in dynamic resource cache reset") {
		t.Fatal("dynamic stop panic was not logged")
	}
}

func TestConnectionCloseRunsOnce(t *testing.T) {
	conn := &Connection{}
	var stops atomic.Int32
	dynamic := conn.dynamicCacheState()
	cancelDynamic := dynamic.cancel
	dynamic.cancel = func() {
		stops.Add(1)
		cancelDynamic()
	}
	var callers sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		callers.Go(func() {
			<-start
			conn.Close()
		})
	}
	close(start)
	callers.Wait()
	if got := stops.Load(); got != 1 {
		t.Errorf("dynamic stop ran %d times, want once", got)
	}
	(*Connection)(nil).Close()
}

// An admission without an integration builder stores an empty slot.
func TestConnectionCloseWithEmptyIntegrationSlot(t *testing.T) {
	conn := &Connection{}
	conn.integrations.Store(&integrationSlot{})
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	conn.Close()
	log.SetOutput(previous)
	if strings.Contains(logs.String(), "PANIC") {
		t.Fatalf("Close panicked on an empty integration slot:\n%s", logs.String())
	}
}

// A closed connection stays installed after a failed open or auth demotion so
// Retry keeps its target; it must not keep reporting what it knew while open.
func TestClosedConnectionReportsNothingNew(t *testing.T) {
	conn := &Connection{}
	state := conn.permissions()
	state.resourcePermsMu.Lock()
	state.cachedPermResult = &PermissionCheckResult{Perms: &ResourcePermissions{}}
	state.resourcePermsMu.Unlock()
	if conn.CachedPermissionResult() == nil {
		t.Fatal("open connection lost its permission result")
	}
	conn.Close()
	if conn.CachedPermissionResult() != nil {
		t.Fatal("closed connection still reports its permission result")
	}
	conn.publishDiscovery(&k8score.ResourceDiscovery{})
	if conn.Discovery() != nil {
		t.Fatal("late discovery published into a closed connection")
	}
	state = conn.permissions()
	state.capabilitiesMu.Lock()
	state.cachedCapabilities = &Capabilities{}
	state.capabilitiesMu.Unlock()
	if conn.CachedCapabilities() != nil {
		t.Fatal("closed connection reports capabilities computed after it closed")
	}
	var none *Connection
	if none.CachedPermissionResult() != nil || none.CachedCapabilities() != nil {
		t.Fatal("no installed connection must report nothing")
	}
}
