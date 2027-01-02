//go:build !radar_fastsync

package k8score

import (
	"time"

	"k8s.io/client-go/tools/cache"
)

// syncPollInterval is how often the cache looks whether its informers have
// synced, the same as cache.WaitForCacheSync.
const syncPollInterval = 100 * time.Millisecond

func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	return cache.WaitForCacheSync(stopCh, synced...)
}
