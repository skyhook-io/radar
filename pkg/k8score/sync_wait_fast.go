//go:build radar_fastsync

package k8score

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"
)

// The radar_fastsync tag is for tests: a fake client's list takes about a
// millisecond, so at the production interval a test that builds a cache mostly
// sleeps.
const syncPollInterval = 10 * time.Millisecond

// At this interval the cache more often counts as synced while its handlers are
// still on the first list, and reports those objects as new.
func init() {
	if !testing.Testing() {
		panic("k8score: the radar_fastsync build tag is only for tests")
	}
}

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
