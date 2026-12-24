package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/perfstats"
	"github.com/skyhook-io/radar/pkg/topology"
)

func drainFrames(ch chan SSEEvent) []SSEEvent {
	var frames []SSEEvent
	for {
		select {
		case event := <-ch:
			frames = append(frames, event)
		default:
			return frames
		}
	}
}

func frameNames(frames []SSEEvent) []string {
	names := make([]string, 0, len(frames))
	for _, f := range frames {
		names = append(names, f.Event)
	}
	return names
}

func countBuilds(builds *int) func(*topology.Builder, topology.BuildOptions) (*topology.Topology, error) {
	return func(builder *topology.Builder, opts topology.BuildOptions) (*topology.Topology, error) {
		*builds++
		return builder.Build(opts)
	}
}

// Only a tab that draws the graph costs a build; the others get the status
// their screens read, in the same cycle.
func TestTopologyBroadcastBuildsOnlyForTabsThatDrawTheGraph(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	if adm, ok := k8s.ServingAdmission(); !ok || adm.Connection().ResourceCache() == nil {
		t.Fatal("package fixture cache missing")
	}
	b := NewSSEBroadcaster()
	graph := make(chan SSEEvent, 4)
	unfiltered := make(chan SSEEvent, 4)
	filtered := make(chan SSEEvent, 4)
	b.clients[graph] = ClientInfo{Topology: true}
	b.clients[unfiltered] = ClientInfo{}
	b.clients[filtered] = ClientInfo{Namespaces: []string{"default"}}

	var builds int
	if !b.broadcastTopologyUpdate(countBuilds(&builds)) {
		t.Fatal("broadcast reported the cluster view unavailable")
	}
	if builds != 1 {
		t.Fatalf("builds = %d, want 1 (only the graph-drawing tab)", builds)
	}
	if got := frameNames(drainFrames(graph)); len(got) != 1 || got[0] != "topology" {
		t.Fatalf("graph tab frames = %v, want [topology]", got)
	}
	for name, ch := range map[string]chan SSEEvent{"unfiltered": unfiltered, "filtered": filtered} {
		frames := drainFrames(ch)
		if got := frameNames(frames); len(got) != 1 || got[0] != "topology_status" {
			t.Fatalf("%s tab frames = %v, want [topology_status]", name, got)
		}
		var status topology.Status
		if err := json.Unmarshal(frames[0].Data.(json.RawMessage), &status); err != nil {
			t.Fatalf("%s status: %v", name, err)
		}
		if status.RequiresNamespaceFilter {
			t.Fatalf("%s status requires a namespace filter on the small fixture cluster", name)
		}
	}
}

func TestTopologyBroadcastWithNoGraphTabsBuildsNothing(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	b := NewSSEBroadcaster()
	tab := make(chan SSEEvent, 4)
	b.clients[tab] = ClientInfo{}
	b.lastBroadcastMaxEstimated.Store(4000)

	var builds int
	cycles := perfstats.GetSSEStats().TotalBroadcasts
	if !b.broadcastTopologyUpdate(countBuilds(&builds)) {
		t.Fatal("broadcast reported the cluster view unavailable")
	}
	if builds != 0 {
		t.Fatalf("builds = %d, want 0 with no graph-drawing tab", builds)
	}
	// A cycle that reached a tab is counted, even with no graph in it.
	if got := perfstats.GetSSEStats().TotalBroadcasts - cycles; got != 1 {
		t.Fatalf("counted %d broadcast cycles, want 1", got)
	}
	if got := frameNames(drainFrames(tab)); len(got) != 1 || got[0] != "topology_status" {
		t.Fatalf("frames = %v, want [topology_status]", got)
	}
}

// The first frame on connect follows the same rule as broadcasts.
func TestSSEConnectSendsTopologyOnlyWhenAsked(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"}))
	for _, tc := range []struct {
		query     string
		wantFrame string
		notFrame  string
	}{
		{"", "event: topology_status\n", "event: topology\n"},
		{"?topology=1", "event: topology\n", "event: topology_status\n"},
	} {
		t.Run("query="+tc.query, func(t *testing.T) {
			b := NewSSEBroadcaster()
			go b.run()
			t.Cleanup(b.Stop)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			req := httptest.NewRequest("GET", "/api/events/stream"+tc.query, nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				b.handleSSEWithAuthorizer(rec, req, nil, sseClientAuthorizer{Authorize: func(string, string, string, string) bool { return true }})
				close(done)
			}()
			waitFor(t, 2*time.Second, func() bool { return b.ClientCount() > 0 })
			cancel()
			<-done
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantFrame) {
				t.Fatalf("first frames lack %q:\n%s", tc.wantFrame, body)
			}
			if strings.Contains(body, tc.notFrame) {
				t.Fatalf("first frames include %q:\n%s", tc.notFrame, body)
			}
		})
	}
}

// A status frame ends a tab's switch wait, so one computed for a cluster being
// switched away from must never go out.
func TestTopologyStatusFromThePreviousClusterIsNotPublished(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	adm, ok := k8s.ServingAdmission()
	if !ok || adm.Connection().ResourceCache() == nil {
		t.Fatal("package fixture cache missing")
	}
	b := NewSSEBroadcaster()
	tab := make(chan SSEEvent, 4)
	b.clients[tab] = ClientInfo{}

	b.publishTopologyStatus(adm, topology.NewBuilder(k8s.NewTopologyResourceProvider(adm.Connection().ResourceCache())), b.clients)
	if got := frameNames(drainFrames(tab)); len(got) != 1 {
		t.Fatalf("control: frames = %v, want one topology_status", got)
	}

	k8s.RetireServingConnection()
	b.publishTopologyStatus(adm, topology.NewBuilder(k8s.NewTopologyResourceProvider(adm.Connection().ResourceCache())), b.clients)
	if got := frameNames(drainFrames(tab)); len(got) != 0 {
		t.Fatalf("published %v for a retired cluster", got)
	}
}

// The debounce ladder paces the whole cycle by graph size. A cycle that only
// sends status must keep that pace, or a large cluster's tabs would be woken
// faster than when every tab got the graph.
func TestStatusOnlyCycleKeepsTheSizeEstimateForTheDebounce(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	adm, ok := k8s.ServingAdmission()
	if !ok || adm.Connection().ResourceCache() == nil {
		t.Fatal("package fixture cache missing")
	}
	builder := topology.NewBuilder(k8s.NewTopologyResourceProvider(adm.Connection().ResourceCache()))
	want, err := builder.Status(topology.DefaultBuildOptions())
	if err != nil || want.EstimatedNodes == 0 {
		t.Fatalf("fixture estimate = %d, err %v; need a non-empty fixture", want.EstimatedNodes, err)
	}

	b := NewSSEBroadcaster()
	tab := make(chan SSEEvent, 4)
	b.clients[tab] = ClientInfo{}
	b.lastBroadcastMaxEstimated.Store(0)
	builds := 0
	b.broadcastTopologyUpdate(countBuilds(&builds))
	if builds != 0 {
		t.Fatalf("built %d graphs for a tab that draws none", builds)
	}
	if got := b.lastBroadcastMaxEstimated.Load(); got != int64(want.EstimatedNodes) {
		t.Fatalf("estimate after a status-only cycle = %d, want %d", got, want.EstimatedNodes)
	}
}

// A namespace filter never requires one, so every filtered tab gets the same
// status frame however many scopes there are.
func TestFilteredStatusTabsShareOneFrame(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	adm, ok := k8s.ServingAdmission()
	if !ok || adm.Connection().ResourceCache() == nil {
		t.Fatal("package fixture cache missing")
	}
	b := NewSSEBroadcaster()
	a, c := make(chan SSEEvent, 4), make(chan SSEEvent, 4)
	clients := map[chan SSEEvent]ClientInfo{a: {Namespaces: []string{"a"}}, c: {Namespaces: []string{"c"}}}
	estimated, _ := b.publishTopologyStatus(adm, topology.NewBuilder(k8s.NewTopologyResourceProvider(adm.Connection().ResourceCache())), clients)
	if estimated != 0 {
		t.Fatalf("estimate = %d for filtered tabs only, want 0 (no size scan)", estimated)
	}
	fa, fc := drainFrames(a), drainFrames(c)
	if len(fa) != 1 || len(fc) != 1 || string(fa[0].Data.(json.RawMessage)) != string(fc[0].Data.(json.RawMessage)) {
		t.Fatalf("frames differ or missing: %v / %v", fa, fc)
	}
}
