package k8score

import (
	"time"

	"k8s.io/client-go/tools/cache"
)

// syncPollInterval is how often sync waits look at their informers. client-go's
// cache.WaitForCacheSync looks every 100ms, which a reader waiting on a small
// kind pays in full even though the list itself took a millisecond.
const syncPollInterval = 10 * time.Millisecond

// waitForSync is cache.WaitForCacheSync at syncPollInterval: it reports whether
// every informer synced before stopCh closed.
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	ticker := time.NewTicker(syncPollInterval)
	defer ticker.Stop()
	for {
		if informersSynced(synced) {
			return true
		}
		select {
		case <-stopCh:
			return false
		case <-ticker.C:
		}
	}
}

func informersSynced(synced []cache.InformerSynced) bool {
	for _, fn := range synced {
		if !fn() {
			return false
		}
	}
	return true
}
