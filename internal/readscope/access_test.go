package readscope

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPartitionAccess(t *testing.T) {
	for _, namespaces := range [][]string{nil, {}, {"unchecked", "denied", "allowed"}} {
		got, denied, unchecked := PartitionAccess(namespaces, func(ns string) (bool, bool) { return ns == "allowed", ns != "unchecked" })
		wantA, wantD, wantU := []string{}, []string{}, []string{}
		if len(namespaces) > 0 {
			wantA, wantD, wantU = []string{"allowed"}, []string{"denied"}, []string{"unchecked"}
		}
		if !reflect.DeepEqual(got, wantA) || !reflect.DeepEqual(denied, wantD) || !reflect.DeepEqual(unchecked, wantU) {
			t.Fatalf("%v: %v / %v / %v", namespaces, got, denied, unchecked)
		}
	}
}

func TestPartitionAccessBoundsConcurrency(t *testing.T) {
	var namespaces []string
	for i := 0; i < 64; i++ {
		namespaces = append(namespaces, fmt.Sprintf("ns-%02d", i))
	}
	var active, peak atomic.Int32
	started := make(chan struct{}, 64)
	release := make(chan struct{})
	done := make(chan []string, 1)
	go func() {
		allowed, _, _ := PartitionAccess(namespaces, func(string) (bool, bool) {
			n := active.Add(1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			started <- struct{}{}
			<-release
			active.Add(-1)
			return true, true
		})
		done <- allowed
	}()
	for i := 0; i < 16; i++ {
		<-started
	}
	close(release)
	if got := <-done; !reflect.DeepEqual(got, namespaces) {
		t.Fatalf("allowed: %v", got)
	}
	if got := peak.Load(); got != 16 {
		t.Fatalf("peak concurrent checks = %d, want 16", got)
	}
}

func TestStagedBudget(t *testing.T) {
	t.Run("total cap and stage reservations protect higher priority", func(t *testing.T) {
		b := NewStagedBudget(10)
		if got := b.Reserve(StagePrimaryInventory, 6); got != 6 {
			t.Fatalf("Reserve(primary) = %d, want 6", got)
		}
		if got := b.Reserve(StageDestinations, 2); got != 2 {
			t.Fatalf("Reserve(destinations) = %d, want 2", got)
		}
		// Unreserved pool has 2 checks; report details has 0 reserved so it can
		// consume at most 2 checks without stealing from primary or destinations.
		var reportConsumed int
		for b.Consume(StageReportDetails) {
			reportConsumed++
		}
		if reportConsumed != 2 {
			t.Fatalf("report consumed %d, want 2", reportConsumed)
		}
		// Primary still has its full 6 reserved checks.
		if got := b.Remaining(StagePrimaryInventory); got != 6 {
			t.Fatalf("primary remaining = %d, want 6", got)
		}
		// Primary uses 2, then finishes and returns 4 to the shared pool.
		if !b.Consume(StagePrimaryInventory) || !b.Consume(StagePrimaryInventory) {
			t.Fatal("expected primary to consume 2 reserved checks")
		}
		b.Finish(StagePrimaryInventory)

		// Now destinations can consume its 2 reserved + 4 released = 6.
		var destConsumed int
		for b.Consume(StageDestinations) {
			destConsumed++
		}
		if destConsumed != 6 {
			t.Fatalf("destinations consumed %d, want 6", destConsumed)
		}
		if b.Spent() != 10 {
			t.Fatalf("spent = %d, want 10", b.Spent())
		}
		if b.Consume(StageRegistrations) {
			t.Fatal("consumed past total cap")
		}
	})

	t.Run("cluster-wide allow short-circuits per-namespace checks and cached is free", func(t *testing.T) {
		b := NewStagedBudget(MaxAccessChecks)
		var calls atomic.Int32
		ns := []string{"ns-a", "ns-b", "ns-c"}
		allowed, denied, unchecked := ClusterFirstNamespaceAccessWith(
			context.Background(),
			ns,
			b.StageConsumer(StageReportDetails),
			func(string) (bool, bool) { return false, false },
			func(target string) (bool, bool) {
				calls.Add(1)
				return target == "", true
			},
		)
		if !reflect.DeepEqual(allowed, ns) || len(denied) != 0 || len(unchecked) != 0 {
			t.Fatalf("got allowed=%v denied=%v unchecked=%v", allowed, denied, unchecked)
		}
		if calls.Load() != 1 || b.Spent() != 1 {
			t.Fatalf("calls=%d spent=%d, want 1", calls.Load(), b.Spent())
		}
	})

	t.Run("concurrent stages never exceed MaxAccessChecks", func(t *testing.T) {
		b := NewStagedBudget(MaxAccessChecks)
		b.Reserve(StagePrimaryInventory, 24)
		b.Reserve(StageRegistrations, 16)
		b.Reserve(StageDestinations, 16)
		var wg sync.WaitGroup
		var total atomic.Int32
		stages := []AccessStage{StagePrimaryInventory, StageRegistrations, StageConfigurations, StageReportDetails, StageDestinations}
		for _, stage := range stages {
			wg.Add(1)
			go func(st AccessStage) {
				defer wg.Done()
				for i := 0; i < 40; i++ {
					if b.Consume(st) {
						total.Add(1)
					}
				}
				b.Finish(st)
			}(stage)
		}
		wg.Wait()
		if total.Load() > MaxAccessChecks || b.Spent() > MaxAccessChecks {
			t.Fatalf("total=%d spent=%d exceeded %d", total.Load(), b.Spent(), MaxAccessChecks)
		}
	})
}
