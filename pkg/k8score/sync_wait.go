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
// every informer synced before stopCh closed. Each look starts at the first one
// not yet synced, so a slow kind among a thousand costs one check, not a thousand.
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	ticker := time.NewTicker(syncPollInterval)
	defer ticker.Stop()
	for {
		for len(synced) > 0 && synced[0]() {
			synced = synced[1:]
		}
		if len(synced) == 0 {
			return true
		}
		select {
		case <-stopCh:
			return false
		case <-ticker.C:
		}
	}
}
