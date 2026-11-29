package timeline

import (
	"testing"
	"time"
)

// A switch closes the store binding its connection captured. Closing one that
// a later connection already replaced must leave the replacement running.
func TestClosingOldStoreBindingLeavesNewStoreRunning(t *testing.T) {
	ResetStore()
	t.Cleanup(ResetStore)
	cfg := StoreConfig{Type: StoreTypeMemory}
	if err := InitStore(cfg); err != nil {
		t.Fatal(err)
	}
	old := CaptureStore()
	ResetStore()
	if err := old.InitStore(cfg); err != nil {
		t.Fatal(err)
	}
	if GetStore() != nil {
		t.Fatal("a retired binding installed a store over its successor")
	}
	if err := InitStore(cfg); err != nil {
		t.Fatal(err)
	}
	next, store := CaptureStore(), GetStore()
	start := ObservationStart()

	old.Close()

	if !old.Retired() || next.Retired() || next != CaptureStore() || store != GetStore() || start != ObservationStart() {
		t.Fatal("closing the old binding changed the replacement")
	}
	if err := store.Append(t.Context(), TimelineEvent{}); err != nil {
		t.Fatalf("replacement store did not accept an event: %v", err)
	}
}

type blockingClose struct {
	EventStore
	closing, release chan struct{}
}

func (s blockingClose) Close() error {
	close(s.closing)
	<-s.release
	return s.EventStore.Close()
}

// A persistent store must finish writing before the next one opens the same
// database or file, so the next InitStore waits for an in-flight Close.
func TestInitStoreWaitsForPreviousStoreToClose(t *testing.T) {
	ResetStore()
	t.Cleanup(ResetStore)
	cfg := StoreConfig{Type: StoreTypeMemory}
	if err := InitStore(cfg); err != nil {
		t.Fatal(err)
	}
	old := blockingClose{GetStore(), make(chan struct{}), make(chan struct{})}
	SetStoreForTest(old)
	closed := make(chan struct{})
	go func() { ResetStore(); close(closed) }()
	<-old.closing

	opened := make(chan struct{})
	go func() { _ = InitStore(cfg); close(opened) }()
	select {
	case <-opened:
		t.Fatal("the next store opened while the previous one was still closing")
	case <-time.After(200 * time.Millisecond):
	}
	close(old.release)
	<-closed
	<-opened
}
