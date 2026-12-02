package prometheus

import (
	"context"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/substrate"
)

const (
	substrateSummaryTTL      = 30 * time.Second
	substrateSummaryParallel = 4
	substrateSummaryQueue    = 64
	substrateSummaryBudget   = 60 * time.Second
	substrateSummaryRange    = "1h"
	substrateSummaryKeep     = 10 * time.Minute
)

type substrateSubjectEntry struct {
	at   time.Time
	pool substrate.PoolService
	node substrate.NodeService
}

type substrateSubjectJob struct {
	key     string
	backend ConnectionSnapshot
	collect func(context.Context) substrateSubjectEntry
}

type substrateSummary struct {
	mu      sync.Mutex
	backend ConnectionSnapshot
	entries map[string]substrateSubjectEntry
	pending map[string]bool
	queue   []substrateSubjectJob
	workers int
}

func (s *substrateSummary) clearLocked() {
	s.entries, s.pending, s.queue = nil, nil, nil
}

// Summary jobs run their chart queries one at a time to keep their combined
// Prometheus concurrency within the worker limit.
var (
	substrateCollectPool = func(ctx context.Context, client *Client, p substrate.PoolRef) substrate.PoolService {
		start, end, step := alignSubstrateRange(parseTimeRange(substrateSummaryRange))
		return poolServiceOf(collectSubstratePool(ctx, client, clientScopeResolver(client), p.Namespace, p.Name, substrateSummaryRange, start, end, step, 1))
	}
	substrateCollectNode = func(ctx context.Context, client *Client, node string) substrate.NodeService {
		start, end, step := alignSubstrateRange(parseTimeRange(substrateSummaryRange))
		return nodeServiceOf(collectSubstrateNode(ctx, client, clientScopeResolver(client), node, substrateSummaryRange, start, end, step, 1))
	}
)

const substrateCollecting = "Radar is collecting Substrate's metrics from Prometheus; they show on the next refresh"

// SubstrateService serves cached verdicts while refreshing them in the
// background. The caller must be allowed to read each pool and node it names.
func (c *Client) SubstrateService(pools []substrate.PoolRef, nodes []string) *substrate.Service {
	s := &c.substrateSummary
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Closed() {
		return &substrate.Service{Why: "Prometheus is not connected"}
	}
	c.mu.RLock()
	backend := c.snapshotLocked()
	c.mu.RUnlock()
	if s.backend != backend {
		s.clearLocked()
		s.backend = backend
	}
	if s.entries == nil {
		s.entries = make(map[string]substrateSubjectEntry)
		s.pending = make(map[string]bool)
	}

	svc := &substrate.Service{Read: true, Window: substrateSummaryRange, Pools: map[string]substrate.PoolService{}, Nodes: map[string]substrate.NodeService{}}
	now := time.Now()
	for key, entry := range s.entries {
		if now.Sub(entry.at) >= substrateSummaryKeep {
			delete(s.entries, key)
		}
	}
	use := func(key string, collect func(context.Context) substrateSubjectEntry) (substrateSubjectEntry, bool) {
		e, ok := s.entries[key]
		if (!ok || now.Sub(e.at) >= substrateSummaryTTL) && !s.pending[key] && len(s.queue) < substrateSummaryQueue {
			s.pending[key] = true
			s.queue = append(s.queue, substrateSubjectJob{key: key, backend: backend, collect: collect})
		}
		if ok && (svc.ReadAt.IsZero() || e.at.Before(svc.ReadAt)) {
			svc.ReadAt = e.at
		}
		return e, ok
	}
	for _, p := range pools {
		e, ok := use("p:"+p.Key(), func(ctx context.Context) substrateSubjectEntry {
			return substrateSubjectEntry{pool: substrateCollectPool(ctx, c, p)}
		})
		if !ok {
			e.pool = substrate.PoolService{Verdict: substrate.ServiceUnknown, Reason: substrateCollecting}
		}
		svc.Pools[p.Key()] = e.pool
	}
	for _, n := range nodes {
		e, ok := use("n:"+n, func(ctx context.Context) substrateSubjectEntry {
			return substrateSubjectEntry{node: substrateCollectNode(ctx, c, n)}
		})
		if !ok {
			e.node = substrate.NodeService{Verdict: substrate.ServiceUnknown, Reason: substrateCollecting}
		}
		svc.Nodes[n] = e.node
	}
	for range min(substrateSummaryParallel-s.workers, len(s.queue)) {
		s.workers++
		go c.runSubstrateSummary()
	}
	if svc.ReadAt.IsZero() && len(pools)+len(nodes) > 0 {
		return &substrate.Service{Why: substrateCollecting, Collecting: true}
	}
	return svc
}

func (c *Client) runSubstrateSummary() {
	s := &c.substrateSummary
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { s.workers-- }()
	for !c.Closed() && len(s.queue) != 0 {
		job := s.queue[0]
		s.queue[0] = substrateSubjectJob{}
		s.queue = s.queue[1:]
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(c.Lifetime(), substrateSummaryBudget)
		entry := job.collect(ctx)
		cancel()
		entry.at = time.Now()
		s.mu.Lock()
		if s.backend == job.backend {
			delete(s.pending, job.key)
			if c.ConnectionCurrent(job.backend) {
				s.entries[job.key] = entry
			}
		}
	}
}

func factValue(facts []SubstrateFact, id string) (*float64, *float64) {
	for _, f := range facts {
		if f.ID == id && f.State == SubstrateFactOK {
			return f.Value, f.Of
		}
	}
	return nil, nil
}

// noVerdictReason says why a response carries no verdict.
func noVerdictReason(resp SubstrateHealthResponse) string {
	if resp.Reason != "" {
		return resp.Reason
	}
	if resp.Status == SubstrateNotFound {
		return "Prometheus holds none of Substrate's series for it"
	}
	return "Prometheus gave no verdict (" + resp.Status + ")"
}

func poolServiceOf(resp SubstrateHealthResponse) substrate.PoolService {
	if resp.Verdict == nil {
		return substrate.PoolService{Verdict: substrate.ServiceUnknown, Reason: noVerdictReason(resp)}
	}
	v := resp.Verdict
	ps := substrate.PoolService{Verdict: v.State, Reason: v.Reason}
	ps.ResumeP95Seconds, _ = factValue(v.Facts, "resumeP95")
	ps.FailedResumesPercent, _ = factValue(v.Facts, "resumeFailures")
	ps.Crashes, _ = factValue(v.Facts, "crashes")
	ps.SchedulableWorkers, ps.DesiredWorkers = factValue(v.Facts, "schedulableWorkers")
	return ps
}

func nodeServiceOf(resp SubstrateHealthResponse) substrate.NodeService {
	if resp.Verdict == nil {
		return substrate.NodeService{Verdict: substrate.ServiceUnknown, Reason: noVerdictReason(resp)}
	}
	v := resp.Verdict
	ns := substrate.NodeService{Verdict: v.State, Reason: v.Reason}
	for _, f := range v.Facts {
		if f.ID == "overdueUploads" && f.State == SubstrateFactOK {
			ns.OverdueUploads = f.Value
			for _, p := range f.Parts {
				if ns.Bands == nil {
					ns.Bands = map[string]float64{}
				}
				ns.Bands[p.Label] = p.Value
			}
		}
	}
	ns.OldestUnsavedSeconds, _ = factValue(v.Facts, "oldestUnsaved")
	return ns
}
