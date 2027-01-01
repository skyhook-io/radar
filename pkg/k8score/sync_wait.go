package k8score

import (
	"time"

	"k8s.io/client-go/tools/cache"
)

// syncPollDelay is how long to sleep between looks at whether informers have
// synced. Most kinds are small and list in a few milliseconds, so a wait looks
// often for its first second, then at client-go's interval.
func syncPollDelay(waited time.Duration) time.Duration {
	if waited < time.Second {
		return 10 * time.Millisecond
	}
	return 100 * time.Millisecond
}

// waitForSync is cache.WaitForCacheSync at syncPollDelay's intervals. It reports
// whether everything synced before stopCh closed.
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	start := time.Now()
	for {
		pending := false
		for _, fn := range synced {
			if !fn() {
				pending = true
				break
			}
		}
		if !pending {
			return true
		}
		select {
		case <-stopCh:
			return false
		case <-time.After(syncPollDelay(time.Since(start))):
		}
	}
}
