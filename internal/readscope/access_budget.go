package readscope

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"
)

// MaxAccessChecks bounds uncached SubjectAccessReviews shared by one request.
// They share Radar's client rate limit with every other screen, and a caller
// can see hundreds of namespaces.
const MaxAccessChecks = 64

// AccessStage orders exact-kind SAR priority within a single request so
// lower-priority enrichment cannot starve higher-priority inventory or delivery.
type AccessStage int

const (
	StagePrimaryInventory AccessStage = iota // Stage 1: profiles / clustersummaries
	StageRegistrations                       // Stage 2: registrations / active rollout-wave namespaces
	StageConfigurations                      // Stage 3: clusterconfigurations
	StageReportDetails                       // Stage 4: exact clusterreports text checks
	StageDestinations                        // Isolated destination enrichment reservation
)

// StagedBudget enforces one shared per-request cap (typically MaxAccessChecks)
// across exact-kind SAR checks while guaranteeing reserved allowances for
// higher-priority stages running concurrently. Cached decisions never consume
// budget; unused reserved checks return to the shared pool when Finish is called.
type StagedBudget struct {
	mu       sync.Mutex
	total    int32
	spent    int32
	reserved map[AccessStage]int32
}

// NewStagedBudget seeds a per-request staged SAR budget with total checks.
func NewStagedBudget(total int32) *StagedBudget {
	if total < 0 {
		total = 0
	}
	return &StagedBudget{
		total:    total,
		reserved: make(map[AccessStage]int32),
	}
}

func (b *StagedBudget) totalReservedLocked() int32 {
	var sum int32
	for _, n := range b.reserved {
		sum += n
	}
	return sum
}

// Reserve sets aside up to count checks exclusively for stage from the
// unreserved shared pool. Returns the number of checks actually reserved.
func (b *StagedBudget) Reserve(stage AccessStage, count int32) int32 {
	if b == nil || count <= 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	unreserved := b.total - b.spent - b.totalReservedLocked()
	if unreserved <= 0 {
		return 0
	}
	add := min(count, unreserved)
	b.reserved[stage] += add
	return add
}

// Finish releases any unused reservation held by stage back to the shared pool.
func (b *StagedBudget) Finish(stage AccessStage) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.reserved, stage)
	b.mu.Unlock()
}

// Consume attempts to spend one check for stage, drawing from stage's
// reservation first and then from the unreserved shared pool.
func (b *StagedBudget) Consume(stage AccessStage) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spent >= b.total {
		return false
	}
	if b.reserved[stage] > 0 {
		b.reserved[stage]--
		b.spent++
		return true
	}
	if b.total-b.spent-b.totalReservedLocked() <= 0 {
		return false
	}
	b.spent++
	return true
}

// StageConsumer returns a consume callback bound to stage.
func (b *StagedBudget) StageConsumer(stage AccessStage) func() bool {
	return func() bool {
		return b.Consume(stage)
	}
}

// Spent reports the total checks consumed across all stages.
func (b *StagedBudget) Spent() int32 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

// Remaining reports how many checks stage could currently acquire.
func (b *StagedBudget) Remaining(stage AccessStage) int32 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	unreserved := max(b.total-b.spent-b.totalReservedLocked(), 0)
	return b.reserved[stage] + unreserved
}

// BudgetedNamespaceAccess partitions a finite namespace set using cached
// decisions and fresh checks. Nil and empty inputs both mean no members; empty
// outputs may be nil. Denied members are omitted from both outputs. Results
// contain input members; ClusterFirstNamespaceAccess also uses this helper
// for its preliminary "" whole-scope probe.
// budget is a per-request counter seeded with MaxAccessChecks and shared across
// kinds. Cached decisions cost nothing; exhausted or unanswered checks return
// unchecked. Both callbacks return (false, false) for no answer. Fresh callbacks
// run concurrently (at most 16) and must honor the request context they capture.
func BudgetedNamespaceAccess(ctx context.Context, namespaces []string, budget *atomic.Int32, cached func(ns string) (allowed, ok bool), check func(ns string) (allowed, answered bool)) (allowed, unchecked []string) {
	return BudgetedNamespaceAccessWith(ctx, namespaces, func() bool {
		return budget != nil && budget.Add(-1) >= 0
	}, cached, check)
}

// BudgetedNamespaceAccessWith behaves like BudgetedNamespaceAccess using a
// custom budget consumer (for example StagedBudget.StageConsumer).
func BudgetedNamespaceAccessWith(ctx context.Context, namespaces []string, consume func() bool, cached func(ns string) (allowed, ok bool), check func(ns string) (allowed, answered bool)) (allowed, unchecked []string) {
	var pending []string
	for _, ns := range namespaces {
		if cached != nil {
			if v, ok := cached(ns); ok {
				if v {
					allowed = append(allowed, ns)
				}
				continue
			}
		}
		if ctx.Err() != nil || (consume != nil && !consume()) {
			unchecked = append(unchecked, ns)
			continue
		}
		pending = append(pending, ns)
	}
	const maxConcurrent = 16
	sem := make(chan struct{}, maxConcurrent)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ns := range pending {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			mu.Lock()
			unchecked = append(unchecked, ns)
			mu.Unlock()
			continue
		}
		if ctx.Err() != nil {
			<-sem
			mu.Lock()
			unchecked = append(unchecked, ns)
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(ns string) {
			defer wg.Done()
			defer func() { <-sem }()
			v, answered := false, false
			if ctx.Err() == nil {
				v, answered = check(ns)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case !answered:
				unchecked = append(unchecked, ns)
			case v:
				allowed = append(allowed, ns)
			}
		}(ns)
	}
	wg.Wait()
	sort.Strings(allowed)
	sort.Strings(unchecked)
	return allowed, unchecked
}

// ClusterFirstNamespaceAccess partitions exact-kind list access, checking the
// whole scope first. Nil namespaces means an unenumerated whole scope; a
// non-nil empty slice has no members. A whole-scope grant returns the input
// unchanged, including nil. For an unenumerated scope, denied or unchecked
// contains "" when the whole-scope check denies or cannot answer, respectively.
// Other empty outputs may be nil; finite denied/unchecked outputs name members.
// budget must be seeded once per request with MaxAccessChecks and shared across
// kinds and both access gates, or split between kinds so that the request's
// budgets add up to no more than MaxAccessChecks. Cached decisions are free. Both callbacks return
// (false, false) for no answer and must be safe for concurrent use; fresh checks
// run at most 16 at once and must honor ctx. After an unanswered whole-scope
// check only cached namespace decisions are used; the rest remain unchecked.
func ClusterFirstNamespaceAccess(ctx context.Context, namespaces []string, budget *atomic.Int32, cached func(ns string) (allowed, ok bool), check func(ns string) (allowed, answered bool)) (allowed, denied, unchecked []string) {
	return ClusterFirstNamespaceAccessWith(ctx, namespaces, func() bool {
		return budget != nil && budget.Add(-1) >= 0
	}, cached, check)
}

// ClusterFirstNamespaceAccessWith behaves like ClusterFirstNamespaceAccess
// using a custom budget consumer (for example StagedBudget.StageConsumer).
func ClusterFirstNamespaceAccessWith(ctx context.Context, namespaces []string, consume func() bool, cached func(ns string) (allowed, ok bool), check func(ns string) (allowed, answered bool)) (allowed, denied, unchecked []string) {
	all, unknown := BudgetedNamespaceAccessWith(ctx, []string{""}, consume, cached, check)
	if len(all) > 0 {
		return namespaces, nil, nil
	}
	if len(unknown) > 0 && namespaces == nil {
		return []string{}, nil, []string{""}
	}
	if namespaces == nil {
		return []string{}, []string{""}, nil
	}
	if len(unknown) > 0 {
		// A failed cluster check cannot invalidate known namespace decisions.
		// Leave the rest unchecked without starting more reviews.
		consume = func() bool { return false }
	}
	allowed, unchecked = BudgetedNamespaceAccessWith(ctx, namespaces, consume, cached, check)
	decided := make(map[string]bool, len(allowed)+len(unchecked))
	for _, ns := range allowed {
		decided[ns] = true
	}
	for _, ns := range unchecked {
		decided[ns] = true
	}
	for _, ns := range namespaces {
		if !decided[ns] {
			denied = append(denied, ns)
		}
	}
	sort.Strings(denied)
	return allowed, denied, unchecked
}

// UnionClusterFirstNamespaceAccess runs primary and, for any scope primary did
// not allow, runs fallback. A scope is allowed when either check passes, denied
// only when both deny it, and unchecked otherwise.
func UnionClusterFirstNamespaceAccess(
	namespaces []string,
	primary func([]string) (allowed, denied, unchecked []string),
	fallback func([]string) (allowed, denied, unchecked []string),
) (allowed, denied, unchecked []string) {
	a1, d1, u1 := primary(namespaces)
	if len(d1) == 0 && len(u1) == 0 {
		return a1, nil, nil
	}
	if namespaces == nil {
		_, d2, u2 := fallback(nil)
		if len(d2) == 0 && len(u2) == 0 {
			return nil, nil, nil
		}
		if len(u1) > 0 || len(u2) > 0 {
			return []string{}, nil, []string{""}
		}
		return []string{}, []string{""}, nil
	}
	remaining := make([]string, 0, len(d1)+len(u1))
	remaining = append(remaining, d1...)
	remaining = append(remaining, u1...)
	a2, d2, u2 := fallback(remaining)

	allowed = make([]string, 0, len(a1)+len(a2))
	allowed = append(allowed, a1...)
	allowed = append(allowed, a2...)
	sort.Strings(allowed)

	if len(d2) == 0 && len(u2) == 0 {
		return allowed, nil, nil
	}
	deniedPrimary := make(map[string]bool, len(d1))
	for _, ns := range d1 {
		deniedPrimary[ns] = true
	}
	for _, ns := range d2 {
		if deniedPrimary[ns] {
			denied = append(denied, ns)
		} else {
			unchecked = append(unchecked, ns)
		}
	}
	unchecked = append(unchecked, u2...)
	sort.Strings(denied)
	sort.Strings(unchecked)
	return allowed, denied, unchecked
}
