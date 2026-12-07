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
	var pending []string
	for _, ns := range namespaces {
		if v, ok := cached(ns); ok {
			if v {
				allowed = append(allowed, ns)
			}
			continue
		}
		if ctx.Err() != nil || budget.Add(-1) < 0 {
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
	all, unknown := BudgetedNamespaceAccess(ctx, []string{""}, budget, cached, check)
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
		budget = new(atomic.Int32)
	}
	allowed, unchecked = BudgetedNamespaceAccess(ctx, namespaces, budget, cached, check)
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
