package cnpg

import (
	"os"
	"testing"
	"time"
)

// Log-follow tests run in parallel and each waits for at least one instance
// rediscovery, so the interval is shortened once, before any of them starts.
func TestMain(m *testing.M) {
	SetTestLogDiscoveryInterval(500 * time.Millisecond)
	os.Exit(m.Run())
}
