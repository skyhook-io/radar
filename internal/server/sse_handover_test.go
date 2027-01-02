package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestHandleSSEHandoverDrainCapability(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "test"}))

	tests := []struct {
		name         string
		query        string
		wantStreamID string
		user         string
		wantOwner    string
		wantCapable  bool
	}{
		{
			name:         "replacement stream",
			query:        "stream_id=fresh-stream&handover_from=old-stream",
			wantStreamID: "fresh-stream",
			user:         "alice",
			wantOwner:    "alice",
			wantCapable:  true,
		},
		{
			name:         "initial stream",
			query:        "stream_id=fresh-stream",
			wantStreamID: "fresh-stream",
		},
		{
			name:  "malformed ids are ignored",
			query: "stream_id=bad+id&handover_from=bad+id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := NewSSEBroadcaster()
			t.Cleanup(b.Stop)
			// Drive registration without the run loop so the handler returns as
			// soon as the test closes its subscription channel.
			b.unregister = make(chan chan SSEEvent, 1)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/events/stream?"+tt.query, nil)
			if tt.user != "" {
				req = req.WithContext(pkgauth.ContextWithUser(req.Context(), &pkgauth.User{Username: tt.user}))
			}
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				b.HandleSSE(rec, req, nil, nil)
			}()

			select {
			case reg := <-b.register:
				if reg.streamID != tt.wantStreamID {
					t.Fatalf("registered stream id = %q, want %q", reg.streamID, tt.wantStreamID)
				}
				if reg.owner != tt.wantOwner {
					t.Fatalf("registered owner = %q, want %q", reg.owner, tt.wantOwner)
				}
				close(reg.ch)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for SSE registration")
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not return after its subscription closed")
			}

			state := readConnectionState(t, rec.Body.String())
			capable, _ := state["handoverDrain"].(bool)
			if capable != tt.wantCapable {
				t.Fatalf("handoverDrain = %t, want %t", capable, tt.wantCapable)
			}
		})
	}
}

func readConnectionState(t *testing.T, body string) map[string]any {
	t.Helper()
	const prefix = "event: connection_state\ndata: "
	start := strings.Index(body, prefix)
	if start < 0 {
		t.Fatalf("no connection_state frame in %q", body)
	}
	data, _, _ := strings.Cut(body[start+len(prefix):], "\n")
	var state map[string]any
	if err := json.Unmarshal([]byte(data), &state); err != nil {
		t.Fatalf("decode connection_state: %v", err)
	}
	return state
}

func TestHandoverDrainSignalWaitsBehindQueuedFrames(t *testing.T) {
	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(b.Stop)

	old := b.subscribe(sseSubscription{viewMode: "resources", streamID: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(old) })

	// Fill the old channel so the signal cannot be dropped when it first tries
	// to enqueue, and so every queued frame must precede the barrier.
	for i := 0; i < cap(old); i++ {
		old <- SSEEvent{Event: "k8s_event", Data: i}
	}
	next := b.subscribe(sseSubscription{viewMode: "resources", streamID: "new-stream", handoverFrom: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(next) })

	// Free one slot. The blocked signal then queues behind the remaining
	// frames, rather than taking the freed slot ahead of them.
	if event := <-old; event.Event != "k8s_event" {
		t.Fatalf("first old event = %q, want k8s_event", event.Event)
	}
	for i := 1; i < cap(old); i++ {
		select {
		case event := <-old:
			if event.Event != "k8s_event" {
				t.Fatalf("event %d = %q, want queued k8s_event", i, event.Event)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for queued event %d", i)
		}
	}
	select {
	case event := <-old:
		if event.Event != "handover_drained" {
			t.Fatalf("last old event = %q, want handover_drained", event.Event)
		}
		if drained, ok := event.Data.(handoverDrained); !ok || drained.For != "new-stream" {
			t.Fatalf("drain barrier = %#v, want successor new-stream", event.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handover_drained")
	}
}

func TestHandoverDrainSignalIsNotReadBySuccessor(t *testing.T) {
	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(b.Stop)

	old := b.subscribe(sseSubscription{viewMode: "resources", streamID: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(old) })
	next := b.subscribe(sseSubscription{viewMode: "resources", streamID: "new-stream", handoverFrom: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(next) })

	select {
	case event := <-old:
		if event.Event != "handover_drained" {
			t.Fatalf("old stream event = %q, want handover_drained", event.Event)
		}
		if drained, ok := event.Data.(handoverDrained); !ok || drained.For != "new-stream" {
			t.Fatalf("drain barrier = %#v, want successor new-stream", event.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handover_drained on the old stream")
	}
	select {
	case event := <-next:
		t.Fatalf("successor received %q, want no handover barrier", event.Event)
	default:
	}
}

func TestHandoverDrainWaitsForInFlightResourceBroadcast(t *testing.T) {
	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(b.Stop)

	authorized := make(chan struct{}, 1)
	release := make(chan struct{})
	old := b.subscribe(sseSubscription{
		viewMode: "resources",
		streamID: "old-stream",
		authorize: func(string, string, string, string) bool {
			select {
			case authorized <- struct{}{}:
			default:
			}
			<-release
			return true
		},
	})
	t.Cleanup(func() { b.Unsubscribe(old) })

	broadcastDone := make(chan struct{})
	go func() {
		defer close(broadcastDone)
		b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: "old-only"}, "", "", "pods", "Pod")
	}()
	select {
	case <-authorized:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the resource broadcast to snapshot the old stream")
	}

	next := b.subscribe(sseSubscription{viewMode: "resources", streamID: "new-stream", handoverFrom: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(next) })
	// Give the old implementation's barrier goroutine a chance to overtake the
	// paused broadcast; the fanout boundary must keep it waiting here.
	time.Sleep(20 * time.Millisecond)
	close(release)
	select {
	case <-broadcastDone:
	case <-time.After(time.Second):
		t.Fatal("resource broadcast did not finish after authorization was released")
	}

	var events []SSEEvent
	for len(events) < 2 {
		select {
		case event := <-old:
			events = append(events, event)
		case <-time.After(time.Second):
			t.Fatalf("got %d events, want the change followed by the barrier", len(events))
		}
	}
	if events[0].Event != "k8s_event" {
		t.Fatalf("event before drain barrier = %q, want the in-flight k8s_event", events[0].Event)
	}
	drained, ok := events[1].Data.(handoverDrained)
	if events[1].Event != "handover_drained" || !ok || drained.For != "new-stream" {
		t.Fatalf("second event = %q %#v, want handover_drained for new-stream", events[1].Event, events[1].Data)
	}
}

func TestRepeatedHandoverKeepsLatestDrainBarrier(t *testing.T) {
	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(b.Stop)

	old := b.subscribe(sseSubscription{viewMode: "resources", streamID: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(old) })
	for i := 0; i < cap(old); i++ {
		old <- SSEEvent{Event: "k8s_event", Data: i}
	}

	first := b.subscribe(sseSubscription{viewMode: "resources", streamID: "first-stream", handoverFrom: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(first) })
	second := b.subscribe(sseSubscription{viewMode: "resources", streamID: "second-stream", handoverFrom: "old-stream"})
	t.Cleanup(func() { b.Unsubscribe(second) })

	waitFor(t, time.Second, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		pending := b.handoverDrains[old]
		return pending != nil && pending.successorID == "second-stream"
	})

	for i := 0; i < cap(old); i++ {
		if event := <-old; event.Event != "k8s_event" {
			t.Fatalf("old event %d = %q, want k8s_event", i, event.Event)
		}
	}
	select {
	case event := <-old:
		if event.Event != "handover_drained" {
			t.Fatalf("old event = %q, want handover_drained", event.Event)
		}
		if drained, ok := event.Data.(handoverDrained); !ok || drained.For != "second-stream" {
			t.Fatalf("drain barrier = %#v, want only the latest successor", event.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the latest handover drain barrier")
	}
	select {
	case event := <-old:
		t.Fatalf("unexpected extra barrier %#v", event)
	default:
	}
}

func TestHandoverDrainRequiresSameOwner(t *testing.T) {
	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(b.Stop)

	old := b.subscribe(sseSubscription{viewMode: "resources", streamID: "old-stream", owner: "alice"})
	t.Cleanup(func() { b.Unsubscribe(old) })
	attacker := b.subscribe(sseSubscription{viewMode: "resources", streamID: "attacker-stream", handoverFrom: "old-stream", owner: "bob"})
	t.Cleanup(func() { b.Unsubscribe(attacker) })
	select {
	case event := <-old:
		t.Fatalf("another user queued %q on alice's stream", event.Event)
	case <-time.After(100 * time.Millisecond):
	}

	next := b.subscribe(sseSubscription{viewMode: "resources", streamID: "new-stream", handoverFrom: "old-stream", owner: "alice"})
	t.Cleanup(func() { b.Unsubscribe(next) })
	select {
	case event := <-old:
		drained, ok := event.Data.(handoverDrained)
		if event.Event != "handover_drained" || !ok || drained.For != "new-stream" {
			t.Fatalf("owner's barrier = %q %#v, want new-stream", event.Event, event.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the owner's handover drain barrier")
	}
}
