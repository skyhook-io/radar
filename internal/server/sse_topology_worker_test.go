package server

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestSSEAdmissionEffects(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SnapshotTestAdmissionHooks())
	t.Cleanup(k8s.SetTestLocalMode())
	k8s.RetireServingConnection()
	var remembered []string
	s := New(Config{RecordLastContext: func(name string) { remembered = append(remembered, name) }})
	t.Cleanup(s.Stop)
	b := s.broadcaster
	b.registerConnectionStateCallback()
	for _, tc := range []struct {
		name        string
		reason      k8s.AdmissionReason
		switchID    string
		contextData string
		invalidates bool
	}{
		{name: "startup", reason: k8s.AdmissionStartup},
		{name: "tracked switch", reason: k8s.AdmissionSwitch, switchID: "switch-1", contextData: `{"context":"target","switchId":"switch-1"}`, invalidates: true},
		{name: "untracked switch", reason: k8s.AdmissionSwitch, contextData: `{"context":"target"}`, invalidates: true},
		{name: "rescope", reason: k8s.AdmissionRescope, invalidates: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := k8s.InstallTestConnection("target", nil, nil, nil)
			t.Cleanup(k8s.ResetAllSubsystems)
			key := nsPreferenceKey("alice", "target")
			s.nsPreferences.Store(key, []string{"old"})
			s.seededPicks.Store(key, true)
			s.yamlSchemaCache = map[string][]byte{"old": []byte("schema")}
			events := make(chan SSEEvent, 4)
			b.mu.Lock()
			b.clients[events] = ClientInfo{}
			b.mu.Unlock()
			t.Cleanup(func() {
				b.mu.Lock()
				delete(b.clients, events)
				b.mu.Unlock()
			})
			status := k8s.ConnectionStatus{State: k8s.StateConnected, Context: "target"}
			var admitted bool
			if tc.reason == k8s.AdmissionStartup {
				admitted = k8s.AdmitStartup(t.Context(), build, status)
			} else {
				k8s.WithClusterConfiguration(func() {
					admitted = k8s.Admit(t.Context(), build, status, tc.reason, tc.switchID)
				})
			}
			if !admitted {
				t.Fatal("admission was refused")
			}
			_, pick := s.nsPreferences.Load(key)
			_, seeded := s.seededPicks.Load(key)
			if pick == tc.invalidates || seeded == tc.invalidates || (len(s.yamlSchemaCache) == 0) != tc.invalidates {
				t.Fatalf("after admission pick present = %t, seed present = %t, schemas = %d", pick, seeded, len(s.yamlSchemaCache))
			}
			wantFrames := 1
			if tc.contextData != "" {
				wantFrames++
			}
			if len(events) != wantFrames {
				t.Fatalf("got %d SSE frames, want %d", len(events), wantFrames)
			}
			if tc.contextData != "" {
				event := <-events
				if event.Event != "context_changed" || string(event.Data.(json.RawMessage)) != tc.contextData {
					t.Fatalf("first SSE frame = %s %s, want context_changed %s", event.Event, event.Data, tc.contextData)
				}
			}
			event := <-events
			var got k8s.ConnectionStatus
			if err := json.Unmarshal(event.Data.(json.RawMessage), &got); event.Event != "connection_state" || err != nil || got.State != k8s.StateConnected || got.ConnectionID != build.ID() {
				t.Fatalf("expected connected frame for %s, got %+v (decode error %v)", build.ID(), event, err)
			}
		})
	}
	if want := []string{"target", "target"}; !slices.Equal(remembered, want) {
		t.Fatalf("recorded contexts = %v, want %v", remembered, want)
	}
}

// The topology worker exists so that a multi-second topology build never runs
// on the goroutine that drains the resource-change channel. These tests pin the
// two properties that make that true: requesting a broadcast never blocks the
// caller, and concurrent requests coalesce instead of queueing up builds.

// blockWorker occupies the topology worker with a build that only finishes when
// the returned release func is called, and reports when the worker has actually
// started. It stands in for a real large-cluster build without needing a census.
func blockWorker(t *testing.T, b *SSEBroadcaster) (release func()) {
	t.Helper()

	started := make(chan struct{})
	held := make(chan struct{})
	go func() {
		select {
		case <-b.topoTrigger:
			close(started)
			<-held
		case <-time.After(2 * time.Second):
			close(started)
		}
	}()

	b.requestTopologyBroadcast()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("stand-in worker never picked up the trigger")
	}

	released := false
	return func() {
		if !released {
			released = true
			close(held)
		}
	}
}

func TestRequestTopologyBroadcastDoesNotBlockWhileBuildInFlight(t *testing.T) {
	b := NewSSEBroadcaster()
	release := blockWorker(t, b)
	defer release()

	// A build is now in flight. The change-consumer goroutine reaches this call
	// on every debounce fire; if it blocks here, changes stop being drained and
	// the resource-change channel overflows.
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		b.requestTopologyBroadcast()
		done <- time.Since(start)
	}()

	select {
	case elapsed := <-done:
		// Generous bound: the point is "returns without waiting for the build",
		// not a latency budget. A blocking implementation waits indefinitely.
		if elapsed > 250*time.Millisecond {
			t.Errorf("requestTopologyBroadcast blocked for %v while a build was in flight; "+
				"the change consumer must never wait on a build", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("requestTopologyBroadcast blocked while a build was in flight; " +
			"the change consumer would stall and drop resource changes")
	}
}

// Every trigger source (debounce fire, context switch, CRD discovery,
// connection state) can fire while a build runs. However many arrive, the
// worker owes exactly one more build afterwards — not one per trigger, and not
// zero.
func TestConcurrentTopologyRequestsCoalesceIntoOneFollowUpBuild(t *testing.T) {
	b := NewSSEBroadcaster()

	var builds atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	b.topoBuild = func() bool {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
		return true
	}

	go b.topologyWorker(topologyRetryDelay)
	t.Cleanup(b.Stop)

	b.requestTopologyBroadcast()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker never started the first build")
	}

	for range 50 {
		b.requestTopologyBroadcast()
	}
	close(release)

	waitFor(t, 2*time.Second, func() bool { return builds.Load() >= 2 })

	// Give any surplus queued build time to run before declaring one.
	time.Sleep(100 * time.Millisecond)
	if got := builds.Load(); got != 2 {
		t.Errorf("builds = %d, want 2 (the one in flight plus a single coalesced follow-up)", got)
	}
}

// The worker consumes one token per cycle, and that token stands for every
// request that coalesced into it. Dropping it because the cluster view happens
// to be torn down strands the graph until something else triggers a build.
func TestTriggerConsumedWhileClusterViewIsDownIsRetried(t *testing.T) {
	previous := topologyRetryDelay
	topologyRetryDelay = 100 * time.Millisecond
	t.Cleanup(func() { topologyRetryDelay = previous })

	b := NewSSEBroadcaster()

	var attempts atomic.Int64
	b.topoBuild = func() bool {
		attempts.Add(1)
		return false // cluster view unavailable
	}
	// The retry is skipped when nobody is watching, so register a client.
	go b.run()
	t.Cleanup(b.Stop)
	ch := b.Subscribe(nil, "resources", nil, nil, false, true)
	t.Cleanup(func() { b.Unsubscribe(ch) })
	waitFor(t, 2*time.Second, func() bool { return b.ClientCount() > 0 })

	go b.topologyWorker(topologyRetryDelay)

	b.requestTopologyBroadcast()
	waitFor(t, topologyRetryDelay*20, func() bool { return attempts.Load() >= 2 })
}

func waitFor(t *testing.T, limit time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", limit)
}

// A cycle that started against the previous cluster must
// not reach clients, or the UI shows the old cluster's graph after it has
// already been told the context changed.
func TestBroadcastFromThePreviousClusterIsNotPublished(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	adm, ok := k8s.ServingAdmission()
	if !ok || adm.Connection().ResourceCache() == nil {
		t.Fatal("package fixture cache missing")
	}

	b := NewSSEBroadcaster()
	ch := make(chan SSEEvent, 1)
	b.clients[ch] = ClientInfo{Topology: true}

	// Control: with no switch, this same cycle does publish. Without it the
	// assertion below would hold for a broadcaster that never publishes at all.
	b.topoBuild()
	if !drainForTopologyFrame(ch) {
		t.Fatal("no topology frame published without a context switch; the test below would prove nothing")
	}

	if !b.broadcastTopologyUpdate(func(builder *topology.Builder, opts topology.BuildOptions) (*topology.Topology, error) {
		topo, err := builder.Build(opts)
		if err != nil {
			t.Fatalf("build topology for retiring admission: %v", err)
		}
		k8s.RetireServingConnection()
		return topo, nil
	}) {
		t.Fatal("a cycle built against a retiring admission should leave the next trigger to the new admission")
	}

	if drainForTopologyFrame(ch) {
		t.Fatal("published a topology frame built against the previous cluster; " +
			"the UI would render it after context_changed")
	}
}

func TestSSETopologyBroadcastDuringAndAfterWarmup(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	client := fake.NewClientset()
	listCtx, releaseList := context.WithCancel(t.Context())
	defer releaseList()
	client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		<-listCtx.Done()
		return false, nil, nil
	})
	adm := admitSSETestCache(t, k8score.CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{k8score.Secrets: true},
		DeferredTypes: map[string]bool{k8score.Secrets: true},
	})

	b := NewSSEBroadcaster()
	t.Cleanup(b.Stop)
	ch := make(chan SSEEvent, 2)
	b.clients[ch] = ClientInfo{Topology: true}
	warmupDone := b.watchDeferredSync(adm)

	if !b.topoBuild() || !drainForTopologyFrame(ch) {
		t.Fatal("no display topology frame during warmup")
	}
	releaseList()
	select {
	case <-warmupDone:
	case <-time.After(3 * time.Second):
		t.Fatal("deferred sync did not complete warmup")
	}
	select {
	case event := <-ch:
		if event.Event != "deferred_ready" {
			t.Fatalf("deferred sync frame = %q, want deferred_ready", event.Event)
		}
	default:
		t.Fatal("deferred sync completed without a deferred_ready frame")
	}
	if !b.topoBuild() || !drainForTopologyFrame(ch) {
		t.Fatal("no display topology frame after warmup")
	}
}

func TestSSEChangeReaderFollowsServingAdmission(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	cfg := k8score.CacheConfig{Client: fake.NewClientset(), ResourceTypes: map[string]bool{}}
	admA := admitSSETestCache(t, cfg)

	b := NewSSEBroadcaster()
	t.Cleanup(b.Stop)
	events := make(chan SSEEvent, 4)
	b.clients[events] = ClientInfo{}

	readChange := func(want string) {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case event := <-events:
				if event.Event != "k8s_event" {
					continue
				}
				data := event.Data.(json.RawMessage)
				var change struct{ Name string }
				if err := json.Unmarshal(data, &change); err != nil || change.Name != want {
					t.Fatalf("change frame = %s, want name %q (decode error: %v)", data, want, err)
				}
				return
			case <-timeout:
				t.Fatalf("no change frame for %q", want)
			}
		}
	}

	readerDone := make(chan struct{})
	warmupDone := b.watchDeferredSync(admA)
	go func() {
		defer close(readerDone)
		b.watchResourceChanges(admA, warmupDone)
	}()
	changesA := admA.Connection().ResourceCache().ChangesRaw()
	changesA <- k8s.ResourceChange{Kind: "Pod", Name: "before-retirement", Operation: "add"}
	readChange("before-retirement")

	k8s.RetireServingConnection()
	select {
	case <-readerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("admission A's reader did not exit on retirement")
	}
	changesA <- k8s.ResourceChange{Kind: "Pod", Name: "after-retirement", Operation: "add"}

	admB := admitSSETestCache(t, cfg)
	b.startAdmissionWorkers()
	admB.Connection().ResourceCache().ChangesRaw() <- k8s.ResourceChange{Kind: "Pod", Name: "on-new-admission", Operation: "add"}
	readChange("on-new-admission")
	if len(changesA) != 1 {
		t.Fatal("a reader consumed a change from admission A after retirement")
	}
}

func TestSSELoadedKindRefreshesScreens(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.InstallTestConnection("sse-test", nil, nil, nil)
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{Client: fake.NewClientset(), ResourceTypes: map[string]bool{}}); err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "web", "namespace": "argocd"},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ApplicationList"}, app)
	if err := k8s.InitTestStreamingDynamicResourceCache(dyn, []k8s.APIResource{{Group: gvr.Group, Version: gvr.Version, Kind: "Application", Name: gvr.Resource, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
		t.Fatal(err)
	}
	conn := k8s.Current()
	t.Cleanup(func() { k8s.CloseTestConnectionCaches(conn) })
	adm := admitTestConnection(t, conn.ContextName())
	t.Cleanup(k8s.RetireServingConnection)
	b := NewSSEBroadcaster()
	t.Cleanup(b.Stop)
	events := make(chan SSEEvent, 4)
	b.clients[events] = ClientInfo{}
	// Already warm: the end of a warmup refreshes the topology too.
	warmupDone := make(chan struct{})
	close(warmupDone)
	go b.watchResourceChanges(adm, warmupDone)

	if err := conn.DynamicResourceCache().EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.topoTrigger:
	case <-time.After(10 * time.Second):
		t.Fatal("no topology refresh after a kind loaded")
	}
	if len(events) != 1 {
		t.Fatalf("%d frames, want one", len(events))
	}
	event := <-events
	want := `k8s_event {"group":"argoproj.io","kind":"Application","name":"","namespace":"","operation":"add"}`
	if got := event.Event + " " + string(event.Data.(json.RawMessage)); got != want {
		t.Fatalf("frame = %s, want %s", got, want)
	}
}

func TestSSELoadedKindAccess(t *testing.T) {
	apps := k8s.KindLoaded{Kind: "Application", Group: "argoproj.io", Resource: "applications", Namespaces: []string{"argocd", "team-a"}}
	pools := k8s.KindLoaded{Kind: "ClusterProfile", Group: "config.projectsveltos.io", Resource: "clusterprofiles", Namespaces: []string{""}}
	widgets := k8s.KindLoaded{Kind: "Widget", Group: "example.com", Resource: "widgets", Namespaces: []string{"argocd"}}
	crowded := apps
	crowded.Namespaces = nil
	for i := range 500 {
		crowded.Namespaces = append(crowded.Namespaces, fmt.Sprintf("ns-%d", i))
	}
	for _, tc := range []struct {
		name       string
		loaded     k8s.KindLoaded
		namespaces []string
		mayList    []string
		want       bool
		reviews    int
	}{
		{name: "one readable namespace holds an object", loaded: apps, mayList: []string{"team-a"}, want: true, reviews: 2},
		{name: "the kind is denied", loaded: apps, want: false, reviews: 2},
		{name: "objects only outside the client's namespaces", loaded: apps, namespaces: []string{"team-b"}, mayList: []string{"team-b"}, want: false},
		{name: "a readable cluster-scoped kind", loaded: pools, namespaces: []string{"team-b"}, mayList: []string{""}, want: true, reviews: 1},
		{name: "a denied cluster-scoped kind", loaded: pools, mayList: []string{"team-a"}, want: false, reviews: 1},
		{name: "a kind no table refreshes on", loaded: widgets, mayList: []string{"argocd"}, want: false},
		{name: "reviews are capped", loaded: crowded, want: false, reviews: maxLoadedKindReviews},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewSSEBroadcaster()
			events := make(chan SSEEvent, 1)
			reviews := 0
			b.clients[events] = ClientInfo{Namespaces: tc.namespaces, Authorize: func(group, resource, namespace, verb string) bool {
				if group != tc.loaded.Group || resource != tc.loaded.Resource || verb != "list" {
					t.Errorf("reviewed %s %s/%s", verb, group, resource)
				}
				reviews++
				return slices.Contains(tc.mayList, namespace)
			}}
			b.broadcastKindLoaded(tc.loaded)
			if got := len(events) == 1; got != tc.want || reviews != tc.reviews {
				t.Fatalf("sent = %v after %d reviews, want %v after %d", got, reviews, tc.want, tc.reviews)
			}
		})
	}
}

func TestSSEWarmupCompletesImmediatelyWithoutDeferredInformers(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.InstallTestConnection("sse-test", nil, nil, nil)
	cache := &k8s.ResourceCache{ResourceCache: &k8score.ResourceCache{}}
	t.Cleanup(k8s.SwapResourceCacheForTest(cache))
	adm := admitTestConnection(t, "sse-test")
	t.Cleanup(k8s.RetireServingConnection)
	if adm.Connection().ResourceCache() != cache || cache.DeferredDone() != nil {
		t.Fatal("expected an admission whose cache has no deferred sync channel")
	}

	b := NewSSEBroadcaster()
	select {
	case <-b.watchDeferredSync(adm):
	default:
		t.Fatal("the change reader's first debounce would still use the warmup duration")
	}
}

func admitSSETestCache(t *testing.T, cfg k8score.CacheConfig) k8s.Admission {
	t.Helper()
	conn := k8s.InstallTestConnection("sse-test", nil, nil, nil)
	t.Cleanup(func() { k8s.CloseTestConnectionCaches(conn) })
	if err := k8s.InitTestResourceCacheFromConfig(cfg); err != nil {
		t.Fatal(err)
	}
	adm := admitTestConnection(t, conn.ContextName())
	t.Cleanup(k8s.RetireServingConnection)
	if adm.Connection() != conn {
		t.Fatal("test connection was not admitted")
	}
	return adm
}

func drainForTopologyFrame(ch chan SSEEvent) bool {
	found := false
	for {
		select {
		case event := <-ch:
			if event.Event == "topology" {
				found = true
			}
		default:
			return found
		}
	}
}

func TestStoppedBroadcasterStartsNoChangeReader(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	cfg := k8score.CacheConfig{Client: fake.NewClientset(), ResourceTypes: map[string]bool{}}
	stopped := NewSSEBroadcaster()
	stopped.Stop()
	adm := admitSSETestCache(t, cfg)
	stopped.startAdmissionWorkers()

	changes := adm.Connection().ResourceCache().ChangesRaw()
	changes <- k8s.ResourceChange{Kind: "Pod", Name: "unread", Operation: "add"}
	time.Sleep(50 * time.Millisecond)
	if len(changes) != 1 {
		t.Fatal("a stopped broadcaster started a reader that consumed the new admission's changes")
	}
}

func TestTopologyWorkerStopsWithBroadcaster(t *testing.T) {
	b := NewSSEBroadcaster()

	stopped := make(chan struct{})
	go func(retryDelay time.Duration) {
		b.topologyWorker(retryDelay)
		close(stopped)
	}(topologyRetryDelay)

	b.Stop()

	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("topologyWorker did not exit after Stop; goroutine leaked")
	}
}
