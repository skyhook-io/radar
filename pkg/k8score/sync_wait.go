package k8score

import (
	"cmp"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
)

// syncPollInterval is client-go's interval for cache.WaitForCacheSync, which our
// own sync loops share.
const syncPollInterval = 100 * time.Millisecond

func syncInterval(configured time.Duration) time.Duration {
	return cmp.Or(configured, syncPollInterval)
}

// waitForSync is cache.WaitForCacheSync, or the same wait at a configured
// SyncPollInterval.
func waitForSync(configured time.Duration, stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	if configured == 0 {
		return cache.WaitForCacheSync(stopCh, synced...)
	}
	return wait.PollImmediateUntil(configured, func() (bool, error) {
		for _, fn := range synced {
			if !fn() {
				return false, nil
			}
		}
		return true, nil
	}, stopCh) == nil
}
