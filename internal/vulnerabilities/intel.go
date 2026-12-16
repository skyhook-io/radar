package vulnerabilities

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/internal/vulnintel"
)

// intelStore holds Radar Cloud's copy of CISA KEV and FIRST EPSS. It is set
// only on a Radar connected to Radar Cloud; unset (any other Radar, and
// tests) the rows carry neither and answers carry no intel.
var intelStore atomic.Pointer[vulnintel.Store]

// ConfigureIntel sets how Radar reaches Radar Cloud for the feeds; a nil
// cfg.Hub turns them off. Nothing is asked for until a read wants a
// snapshot.
func ConfigureIntel(cfg vulnintel.Config) {
	var next *vulnintel.Store
	if cfg.Hub != nil {
		next = vulnintel.NewStore(cfg)
	}
	if old := intelStore.Swap(next); old != nil {
		old.Close()
	}
}

// intelFirstWait bounds how long a read waits for the first answer from
// Radar Cloud; after that a read answers with the feeds loading.
const intelFirstWait = 2 * time.Second

// IntelSnapshot is the feeds as held so far, nil when unconfigured. The
// first call starts asking Radar Cloud and waits up to intelFirstWait for
// its answer; until a copy arrives the feeds' state is loading.
func IntelSnapshot(ctx context.Context) *vulnintel.Snapshot {
	s := intelStore.Load()
	if s == nil {
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, intelFirstWait)
	defer cancel()
	s.WaitLoaded(wait)
	snap := s.Snapshot()
	return &snap
}

// kevMissing is why a Known exploited filter can't be answered: the catalog
// is on its way (ErrKEVLoading), or this Radar has none (ErrKEVUnavailable,
// with the reason when there is one).
func kevMissing(snap *vulnintel.Snapshot) error {
	if snap == nil {
		return ErrKEVUnavailable
	}
	switch st := snap.KEVStatus; {
	case st.State == vulnintel.StateLoading:
		return ErrKEVLoading
	case st.Error != "":
		return fmt.Errorf("%w: %s", ErrKEVUnavailable, st.Error)
	}
	return ErrKEVUnavailable
}

// IntelStatus is the feeds' state for the wire, nil when unconfigured.
func IntelStatus(ctx context.Context) *Intel {
	return intelOf(IntelSnapshot(ctx))
}
