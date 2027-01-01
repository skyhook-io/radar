package k8score

import (
	"slices"
	"time"

	"k8s.io/client-go/tools/cache"
)

// syncPollInterval is how often sync waits look at their informers. client-go's
// cache.WaitForCacheSync looks every 100ms, which a reader waiting on a small
// kind pays in full even though the list itself took a millisecond.
const syncPollInterval = 10 * time.Millisecond

// waitForSync is cache.WaitForCacheSync at syncPollInterval: it reports whether
// every informer was synced at one look before stopCh closed. A look starts with
// the one that failed the last, so a slow kind among a thousand costs one check;
// once that one passes all are checked again, because a kind can stop being synced
// (syncedNow).
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	pending := firstUnsynced(synced)
	if pending < 0 {
		return true
	}
	ticker := time.NewTicker(syncPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return false
		case <-ticker.C:
		}
		if synced[pending]() {
			if pending = firstUnsynced(synced); pending < 0 {
				return true
			}
		}
	}
}

func firstUnsynced(synced []cache.InformerSynced) int {
	return slices.IndexFunc(synced, func(fn cache.InformerSynced) bool { return !fn() })
}
