package k8score

import (
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
)

// client-go looks at an informer every 100ms while waiting for it to sync. Against
// a fake client the list takes a millisecond, so a suite that builds thousands of
// caches spends most of its time in that interval.
const (
	syncPollInterval     = 100 * time.Millisecond
	testSyncPollInterval = 10 * time.Millisecond
)

var fastTestSync atomic.Bool

// UseFastSyncForTests shortens every cache's sync waits for the rest of the
// process. Only test fixtures call it. Caches then report synced closer to the
// moment their stores fill, so a test that reads what handlers produce must wait
// for the handlers.
func UseFastSyncForTests() { fastTestSync.Store(true) }

func syncInterval() time.Duration {
	if fastTestSync.Load() {
		return testSyncPollInterval
	}
	return syncPollInterval
}

// waitForSync is cache.WaitForCacheSync, except in tests that asked for fast sync.
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	if !fastTestSync.Load() {
		return cache.WaitForCacheSync(stopCh, synced...)
	}
	return wait.PollImmediateUntil(testSyncPollInterval, func() (bool, error) {
		for _, fn := range synced {
			if !fn() {
				return false, nil
			}
		}
		return true, nil
	}, stopCh) == nil
}
