//go:build fastsync

package k8score

import (
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
)

// The fastsync tag is for tests: a fake client's list takes about a millisecond,
// so at the production interval a test that builds a cache mostly sleeps. Never
// ship a binary with it. The cache would more often count as synced while its
// handlers are still on the first list, and report those objects as new.
const syncPollInterval = 10 * time.Millisecond

// waitForSync is cache.WaitForCacheSync at syncPollInterval.
func waitForSync(stopCh <-chan struct{}, synced ...cache.InformerSynced) bool {
	return wait.PollImmediateUntil(syncPollInterval, func() (bool, error) {
		for _, fn := range synced {
			if !fn() {
				return false, nil
			}
		}
		return true, nil
	}, stopCh) == nil
}
