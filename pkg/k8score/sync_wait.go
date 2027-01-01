package k8score

import (
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
)

const (
	// syncPollInterval is client-go's interval for cache.WaitForCacheSync, which
	// our own sync loops share.
	syncPollInterval     = 100 * time.Millisecond
	fastSyncPollInterval = 10 * time.Millisecond
)

func syncInterval(fast bool) time.Duration {
	if fast {
		return fastSyncPollInterval
	}
	return syncPollInterval
}

// waitForSync is cache.WaitForCacheSync, or the same wait at the fast interval.
func waitForSync(fast bool, stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	if !fast {
		return cache.WaitForCacheSync(stopCh, synced...)
	}
	return wait.PollImmediateUntil(fastSyncPollInterval, func() (bool, error) {
		for _, fn := range synced {
			if !fn() {
				return false, nil
			}
		}
		return true, nil
	}, stopCh) == nil
}
