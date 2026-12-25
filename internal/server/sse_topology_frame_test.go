package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/topology"
)

func TestTopologyFramePreservesWireOrder(t *testing.T) {
	graph := &topology.Topology{
		Nodes:              []topology.Node{{ID: "z", Data: map[string]any{"pods": []string{"one", "two"}, "label": "[,<]"}}, {ID: "a"}},
		Edges:              []topology.Edge{{ID: "z", Source: "a", Target: "z"}, {ID: "a", Source: "z", Target: "a"}},
		CRDDiscoveryStatus: "discovering",
	}
	fingerprint := func() [32]byte {
		t.Helper()
		want, err := json.Marshal(graph)
		if err != nil {
			t.Fatal(err)
		}
		data, sum, err := topologyFrame(graph)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, want) {
			t.Fatalf("wire bytes changed: %s, want %s", data, want)
		}
		return sum
	}
	original := fingerprint()
	slices.Reverse(graph.Nodes)
	slices.Reverse(graph.Edges)
	if fingerprint() != original {
		t.Fatal("reordering changed fingerprint")
	}
	graph.Nodes[1].Data["pods"] = []string{"two", "one"}
	if fingerprint() == original {
		t.Fatal("nested array change lost")
	}
	graph.Nodes[1].Data["pods"] = []string{"one", "two"}
	graph.Edges[0].PolicyEffect = "blocked"
	if fingerprint() == original {
		t.Fatal("edge change lost")
	}
	graph.Edges[0].PolicyEffect = ""
	graph.CRDDiscoveryStatus = "ready"
	if fingerprint() == original {
		t.Fatal("discovery change lost")
	}
}

func TestSSESkipsRepeatedTopologyFrames(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"}))
	b := NewSSEBroadcaster()
	// Drive the subscriber queue directly, so closing it drains all frames before we inspect the stream.
	b.unregister = make(chan chan SSEEvent, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/api/events/stream?topology=1", nil)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.HandleSSE(rec, req, nil, nil)
	}()
	select {
	case reg := <-b.register:
		b.clients[reg.ch] = ClientInfo{Topology: reg.topology}
		b.topoBuild() // repeat the opening frame
		b.Broadcast(SSEEvent{Event: "k8s_event", Data: "update"})
		graph := &topology.Topology{Nodes: []topology.Node{{ID: "a"}, {ID: "b"}}}
		send := func() {
			b.broadcastTopologyUpdate(func(*topology.Builder, topology.BuildOptions) (*topology.Topology, error) { return graph, nil })
		}
		send()
		slices.Reverse(graph.Nodes)
		send()
		graph.Nodes[0].Status = topology.StatusUnhealthy
		send()
		b.broadcastContextChanged("other", "")
		send()
		b.Broadcast(SSEEvent{Event: "heartbeat", Data: "ok"})
		close(reg.ch)
	case <-ctx.Done():
		t.Fatal("no subscription")
	}
	<-done
	var got []string
	for line := range strings.Lines(rec.Body.String()) {
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			got = append(got, strings.TrimSpace(name))
		}
	}
	want := []string{"connection_state", "topology", "k8s_event", "topology", "topology", "context_changed", "topology", "heartbeat"}
	if !slices.Equal(got, want) {
		t.Fatalf("frames %v, want %v", got, want)
	}
}
