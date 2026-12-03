package version

import (
	"context"
	"time"
)

// InstalledAt reports when this install was set up, or the zero time when
// that can't be determined. mode is "in-cluster" or "local".
func InstalledAt(ctx context.Context, mode string) time.Time {
	ts := installTimestamp(ctx, mode)
	if ts <= 0 {
		return time.Time{}
	}
	return time.Unix(ts, 0)
}
