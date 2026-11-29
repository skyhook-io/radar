package timeline

import "testing"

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
