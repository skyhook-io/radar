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

func TestAccessBudget(t *testing.T) {
	t.Run("cap limits uncached checks and leaves overflow unchecked while cached hits are free", func(t *testing.T) {
		b := NewAccessBudget(2)
		var calls atomic.Int32
		ns := []string{"cached-allow", "cached-deny", "fresh-1", "fresh-2", "fresh-3"}
		allowed, unchecked := BudgetedNamespaceAccess(
			context.Background(),
			ns,
			b,
			func(target string) (bool, bool) {
				switch target {
				case "cached-allow":
					return true, true
				case "cached-deny":
					return false, true
				default:
					return false, false
				}
			},
			func(target string) (bool, bool) {
				calls.Add(1)
				return true, true
			},
		)
		if calls.Load() != 2 {
			t.Fatalf("fresh calls = %d, want 2", calls.Load())
		}
		if !reflect.DeepEqual(allowed, []string{"cached-allow", "fresh-1", "fresh-2"}) {
			t.Fatalf("allowed = %v", allowed)
		}
		if !reflect.DeepEqual(unchecked, []string{"fresh-3"}) {
			t.Fatalf("unchecked = %v, want [fresh-3]", unchecked)
		}
	})

	t.Run("cluster-wide allow short-circuits per-namespace checks", func(t *testing.T) {
		b := NewAccessBudget(MaxAccessChecks)
		var calls atomic.Int32
		ns := []string{"ns-a", "ns-b", "ns-c"}
		allowed, denied, unchecked := ClusterFirstNamespaceAccess(
			context.Background(),
			ns,
			b,
			func(string) (bool, bool) { return false, false },
			func(target string) (bool, bool) {
				calls.Add(1)
				return target == "", true
			},
		)
		if !reflect.DeepEqual(allowed, ns) || len(denied) != 0 || len(unchecked) != 0 {
			t.Fatalf("got allowed=%v denied=%v unchecked=%v", allowed, denied, unchecked)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d, want 1", calls.Load())
		}
	})

	t.Run("concurrent consumers never exceed MaxAccessChecks", func(t *testing.T) {
		b := NewAccessBudget(MaxAccessChecks)
		var wg sync.WaitGroup
		var total atomic.Int32
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 40; j++ {
					if ConsumeAccessBudget(b) {
						total.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if total.Load() != MaxAccessChecks {
			t.Fatalf("total=%d, want %d", total.Load(), MaxAccessChecks)
		}
	})
}
