package k8score

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitForSyncLooksOftenThenBacksOff(t *testing.T) {
	for _, tc := range []struct{ readyAfter, noticedBy time.Duration }{
		{0, 0},
		{15 * time.Millisecond, 20 * time.Millisecond},
		{5050 * time.Millisecond, 5100 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			start, looks := time.Now(), 0
			if !waitForSync(nil, func() bool { looks++; return time.Since(start) >= tc.readyAfter }) {
				t.Fatal("wait ended unsynced")
			}
			if got := time.Since(start); got != tc.noticedBy {
				t.Errorf("ready after %v: noticed after %v, want %v", tc.readyAfter, got, tc.noticedBy)
			}
			if looks > 1+100+41 {
				t.Errorf("ready after %v: looked %d times", tc.readyAfter, looks)
			}
		})
	}
}

func TestWaitForSyncEndsWhenStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		time.AfterFunc(3*time.Second, func() { close(stop) })
		start := time.Now()
		if waitForSync(stop, func() bool { return true }, func() bool { return false }) {
			t.Fatal("reported synced with a kind still pending")
		}
		if got := time.Since(start); got != 3*time.Second {
			t.Errorf("returned after %v, want as soon as it is stopped", got)
		}
	})
}
