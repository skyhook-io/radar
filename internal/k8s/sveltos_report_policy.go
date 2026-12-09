package k8s

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// ReportAccessTier is the caller's authorized access level for a
// config.projectsveltos.io ClusterReport in a namespace.
type ReportAccessTier int

const (
	// ReportAccessDenied (Tier 4): caller has neither clusterreports nor clustersummaries access.
	ReportAccessDenied ReportAccessTier = iota
	// ReportAccessStructure (Tier 3): caller has clustersummaries access, but the exact
	// clusterreports check could not complete (e.g. SAR budget exhausted); fail closed to
	// structure-only and emit a coarse coverage gap.
	ReportAccessStructure
	// ReportAccessSummaryD1 (Tier 2): caller has clustersummaries access only; D1 redaction
	// applies (plain profiles visible minus Secret/Helm-values, Secret-sourced profiles
	// withheld, unresolved owner fails closed to structure-only).
	ReportAccessSummaryD1
	// ReportAccessFullRedacted (Tier 1): caller has exact clusterreports access; diffs and
	// messages are visible (with Secret-object/Helm-values withheld and secret scrubbing)
	// even without clustersummaries access.
	ReportAccessFullRedacted
)

// ReportAccessDecision is the result of EvaluateClusterReportAccess for a scope.
type ReportAccessDecision struct {
	Tier ReportAccessTier
	// Checked is false when a required SAR failed or was skipped due to budget exhaustion.
	Checked bool
}

// Allowed reports whether the caller may read the ClusterReport at all (Tiers 1-3).
func (d ReportAccessDecision) Allowed() bool {
	return d.Tier != ReportAccessDenied
}

// ReportAccessChecker supplies cached and fresh exact-kind SAR checks for
// config.projectsveltos.io clusterreports and clustersummaries.
type ReportAccessChecker struct {
	Unauthenticated bool
	Budget          *atomic.Int32
	Cached          func(group, resource, namespace, verb string) (allowed, ok bool)
	Check           func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
}

func (c ReportAccessChecker) lookupCached(group, resource, namespace, verb string) (allowed, ok bool) {
	if c.Cached != nil {
		return c.Cached(group, resource, namespace, verb)
	}
	return false, false
}

func (c ReportAccessChecker) cachedScoped(group, resource, namespace, verb string) (allowed, ok bool) {
	if namespace != "" {
		if allAllowed, hit := c.lookupCached(group, resource, "", verb); hit && allAllowed {
			return true, true
		}
	}
	return c.lookupCached(group, resource, namespace, verb)
}

func (c ReportAccessChecker) checkScoped(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool) {
	if v, ok := c.cachedScoped(group, resource, namespace, verb); ok {
		return v, true
	}
	if ctx.Err() != nil {
		return false, false
	}
	if c.Budget != nil && !readscope.ConsumeAccessBudget(c.Budget) {
		return false, false
	}
	if c.Check == nil {
		return false, false
	}
	return c.Check(ctx, group, resource, namespace, verb)
}

// EvaluateClusterReportAccess evaluates the unified four-tier ClusterReport
// read policy for a single namespace (or cluster-wide when namespace == "").
func EvaluateClusterReportAccess(ctx context.Context, checker ReportAccessChecker, namespace, verb string) ReportAccessDecision {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	exactAllowed, exactChecked := checker.checkScoped(ctx, sveltos.ConfigGroup, "clusterreports", namespace, verb)
	if exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	sumAllowed, sumChecked := checker.checkScoped(ctx, sveltos.ConfigGroup, "clustersummaries", namespace, verb)
	if sumAllowed {
		if exactChecked {
			return ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true}
		}
		return ReportAccessDecision{Tier: ReportAccessStructure, Checked: false}
	}
	return ReportAccessDecision{
		Tier:    ReportAccessDenied,
		Checked: exactChecked && sumChecked,
	}
}

// EvaluateClusterReportExistenceCached answers whether a caller can observe
// ClusterReport existence (Tier 1, 2, or 3) using cached decisions only.
func EvaluateClusterReportExistenceCached(checker ReportAccessChecker, namespace, verb string) (ReportAccessDecision, bool) {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}, true
	}
	exactAllowed, exactHit := checker.cachedScoped(sveltos.ConfigGroup, "clusterreports", namespace, verb)
	if exactHit && exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}, true
	}
	sumAllowed, sumHit := checker.cachedScoped(sveltos.ConfigGroup, "clustersummaries", namespace, verb)
	if sumHit && sumAllowed {
		if exactHit {
			return ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true}, true
		}
		return ReportAccessDecision{Tier: ReportAccessStructure, Checked: false}, true
	}
	if exactHit && sumHit {
		return ReportAccessDecision{Tier: ReportAccessDenied, Checked: true}, true
	}
	return ReportAccessDecision{}, false
}

// EvaluateClusterReportExistence answers whether a caller can observe
// ClusterReport existence (Tier 1, 2, or 3), short-circuiting on either cached
// or fresh exact/summary grants without forcing an unnecessary second SAR.
func EvaluateClusterReportExistence(ctx context.Context, checker ReportAccessChecker, namespace, verb string) ReportAccessDecision {
	if decision, ok := EvaluateClusterReportExistenceCached(checker, namespace, verb); ok {
		return decision
	}
	return EvaluateClusterReportAccess(ctx, checker, namespace, verb)
}

// ReportNamespaceAccess holds the partitioned result of evaluating the unified
// ClusterReport policy across a namespace set (or cluster-wide when input is nil).
type ReportNamespaceAccess struct {
	// Allowed lists namespaces admitted under Tier 1, 2, or 3 (nil when input
	// namespaces was nil and cluster-wide access was granted).
	Allowed []string
	// ClusterWideFull is true when cluster-wide exact clusterreports access succeeded.
	ClusterWideFull bool
	// ClusterWideExactUnchecked is true when cluster-wide exact clusterreports
	// failed or hit budget exhaustion on a cluster-wide summary-authorized caller.
	ClusterWideExactUnchecked bool
	FullRedacted              []string
	SummaryD1                 []string
	StructureOnly             []string
	Denied                    []string
	Unchecked                 []string
}

// EvaluateClusterReportAccessNamespaces evaluates the unified four-tier
// ClusterReport policy cluster-first across namespaces (nil means unenumerated
// cluster-wide scope), sharing checker.Budget across all fresh SARs.
func EvaluateClusterReportAccessNamespaces(
	ctx context.Context,
	checker ReportAccessChecker,
	namespaces []string,
	verb string,
) ReportNamespaceAccess {
	if checker.Unauthenticated {
		out := ReportNamespaceAccess{
			Allowed:         namespaces,
			ClusterWideFull: true,
		}
		if namespaces != nil {
			out.FullRedacted = slices.Clone(namespaces)
		}
		return out
	}

	cachedFor := func(resource string) func(string) (bool, bool) {
		if checker.Cached == nil {
			return nil
		}
		return func(ns string) (bool, bool) {
			return checker.Cached(sveltos.ConfigGroup, resource, ns, verb)
		}
	}
	checkFor := func(resource string) func(string) (bool, bool) {
		return func(ns string) (bool, bool) {
			if checker.Check == nil {
				return false, false
			}
			return checker.Check(ctx, sveltos.ConfigGroup, resource, ns, verb)
		}
	}
	budget := checker.Budget
	if budget == nil {
		budget = readscope.NewAccessBudget(readscope.MaxAccessChecks)
	}

	// Cluster-wide exact clusterreports check first: a single grant admits every
	// namespace at Tier 1 without any per-namespace SARs.
	exactAll, exactAllUnchecked := readscope.BudgetedNamespaceAccess(
		ctx, []string{""}, budget, cachedFor("clusterreports"), checkFor("clusterreports"),
	)
	if len(exactAll) > 0 {
		out := ReportNamespaceAccess{
			Allowed:         namespaces,
			ClusterWideFull: true,
		}
		if namespaces != nil {
			out.FullRedacted = slices.Clone(namespaces)
		}
		return out
	}

	if namespaces == nil {
		sumAll, sumAllUnchecked := readscope.BudgetedNamespaceAccess(
			ctx, []string{""}, budget, cachedFor("clustersummaries"), checkFor("clustersummaries"),
		)
		if len(sumAll) > 0 {
			return ReportNamespaceAccess{
				Allowed:                   nil,
				ClusterWideExactUnchecked: len(exactAllUnchecked) > 0,
			}
		}
		if len(exactAllUnchecked) > 0 || len(sumAllUnchecked) > 0 {
			return ReportNamespaceAccess{
				Allowed:   []string{},
				Unchecked: []string{""},
			}
		}
		return ReportNamespaceAccess{
			Allowed: []string{},
			Denied:  []string{""},
		}
	}

	if len(namespaces) == 0 {
		return ReportNamespaceAccess{Allowed: []string{}}
	}

	// Evaluate clustersummaries cluster-first across the finite namespace set.
	sumAllowed, sumDenied, sumUnchecked := readscope.ClusterFirstNamespaceAccess(
		ctx, namespaces, budget, cachedFor("clustersummaries"), checkFor("clustersummaries"),
	)
	sumAllowedSet := make(map[string]bool, len(sumAllowed))
	for _, ns := range sumAllowed {
		sumAllowedSet[ns] = true
	}
	sumDeniedSet := make(map[string]bool, len(sumDenied))
	for _, ns := range sumDenied {
		sumDeniedSet[ns] = true
	}

	// Prioritize summary-authorized namespaces ahead of denied/unchecked ones
	// when spending the remaining exact-check budget.
	ordered := make([]string, 0, len(namespaces))
	ordered = append(ordered, sumAllowed...)
	ordered = append(ordered, sumDenied...)
	ordered = append(ordered, sumUnchecked...)

	exactBudget := budget
	if len(exactAllUnchecked) > 0 {
		// An unanswered cluster-wide check must not issue further per-namespace
		// exact reviews; cached decisions still apply.
		exactBudget = readscope.NewAccessBudget(0)
	}
	exactAllowed, exactUnchecked := readscope.BudgetedNamespaceAccess(
		ctx, ordered, exactBudget, cachedFor("clusterreports"), checkFor("clusterreports"),
	)
	exactAllowedSet := make(map[string]bool, len(exactAllowed))
	for _, ns := range exactAllowed {
		exactAllowedSet[ns] = true
	}
	exactUncheckedSet := make(map[string]bool, len(exactUnchecked))
	for _, ns := range exactUnchecked {
		exactUncheckedSet[ns] = true
	}

	var out ReportNamespaceAccess
	out.Allowed = []string{}
	for _, ns := range namespaces {
		switch {
		case exactAllowedSet[ns]:
			out.Allowed = append(out.Allowed, ns)
			out.FullRedacted = append(out.FullRedacted, ns)
		case sumAllowedSet[ns] && !exactUncheckedSet[ns]:
			out.Allowed = append(out.Allowed, ns)
			out.SummaryD1 = append(out.SummaryD1, ns)
		case sumAllowedSet[ns] && exactUncheckedSet[ns]:
			out.Allowed = append(out.Allowed, ns)
			out.StructureOnly = append(out.StructureOnly, ns)
		case sumDeniedSet[ns] && !exactUncheckedSet[ns]:
			out.Denied = append(out.Denied, ns)
		default:
			out.Unchecked = append(out.Unchecked, ns)
		}
	}
	slices.Sort(out.Allowed)
	slices.Sort(out.FullRedacted)
	slices.Sort(out.SummaryD1)
	slices.Sort(out.StructureOnly)
	slices.Sort(out.Denied)
	slices.Sort(out.Unchecked)
	return out
}
