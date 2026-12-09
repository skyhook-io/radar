package k8s

import (
	"context"
	"slices"
	"time"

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
	// ExpiresAt is the earliest non-zero expiry across cached/fresh source decisions
	// that produced this verdict (zero when no bounded source expiry is known).
	ExpiresAt time.Time
}

// Allowed reports whether the caller may read the ClusterReport at all (Tiers 1-3).
func (d ReportAccessDecision) Allowed() bool {
	return d.Tier != ReportAccessDenied
}

// ReportAccessChecker supplies cached and fresh exact-kind SAR checks for
// config.projectsveltos.io clusterreports and clustersummaries.
type ReportAccessChecker struct {
	Unauthenticated  bool
	Budget           *readscope.StagedBudget
	SummaryStage     readscope.AccessStage
	ReportStage      readscope.AccessStage
	Cached           func(group, resource, namespace, verb string) (allowed, ok bool)
	CachedWithExpiry func(group, resource, namespace, verb string) (allowed, ok bool, expiresAt time.Time)
	Check            func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
	CheckWithExpiry  func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool, expiresAt time.Time)
}

func earliestNonZeroTime(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case b.Before(a):
		return b
	default:
		return a
	}
}

func (c ReportAccessChecker) summaryStage() readscope.AccessStage {
	if c.SummaryStage != 0 {
		return c.SummaryStage
	}
	return readscope.StagePrimaryInventory
}

func (c ReportAccessChecker) reportStage() readscope.AccessStage {
	if c.ReportStage != 0 {
		return c.ReportStage
	}
	return readscope.StageReportDetails
}

func (c ReportAccessChecker) lookupCached(group, resource, namespace, verb string) (allowed, ok bool, expiresAt time.Time) {
	if c.CachedWithExpiry != nil {
		return c.CachedWithExpiry(group, resource, namespace, verb)
	}
	if c.Cached != nil {
		allowed, ok = c.Cached(group, resource, namespace, verb)
		return allowed, ok, time.Time{}
	}
	return false, false, time.Time{}
}

func (c ReportAccessChecker) cachedScoped(group, resource, namespace, verb string) (allowed, ok bool, expiresAt time.Time) {
	if namespace != "" {
		if allAllowed, hit, exp := c.lookupCached(group, resource, "", verb); hit && allAllowed {
			return true, true, exp
		}
	}
	return c.lookupCached(group, resource, namespace, verb)
}

func (c ReportAccessChecker) checkScopedWithExpiry(ctx context.Context, group, resource, namespace, verb string, stage readscope.AccessStage) (allowed, checked bool, expiresAt time.Time) {
	if v, ok, exp := c.cachedScoped(group, resource, namespace, verb); ok {
		return v, true, exp
	}
	if ctx.Err() != nil {
		return false, false, time.Time{}
	}
	if c.Budget != nil && !c.Budget.Consume(stage) {
		return false, false, time.Time{}
	}
	if c.CheckWithExpiry != nil {
		return c.CheckWithExpiry(ctx, group, resource, namespace, verb)
	}
	if c.Check == nil {
		return false, false, time.Time{}
	}
	allowed, checked = c.Check(ctx, group, resource, namespace, verb)
	return allowed, checked, time.Time{}
}

// EvaluateClusterReportAccess evaluates the unified four-tier ClusterReport
// read policy for a single namespace (or cluster-wide when namespace == "").
func EvaluateClusterReportAccess(ctx context.Context, checker ReportAccessChecker, namespace, verb string) ReportAccessDecision {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	exactAllowed, exactChecked, exactExp := checker.checkScopedWithExpiry(ctx, sveltos.ConfigGroup, "clusterreports", namespace, verb, checker.reportStage())
	if exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true, ExpiresAt: exactExp}
	}
	sumAllowed, sumChecked, sumExp := checker.checkScopedWithExpiry(ctx, sveltos.ConfigGroup, "clustersummaries", namespace, verb, checker.summaryStage())
	exp := earliestNonZeroTime(exactExp, sumExp)
	if sumAllowed {
		if exactChecked {
			return ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true, ExpiresAt: exp}
		}
		return ReportAccessDecision{Tier: ReportAccessStructure, Checked: false, ExpiresAt: exp}
	}
	return ReportAccessDecision{
		Tier:      ReportAccessDenied,
		Checked:   exactChecked && sumChecked,
		ExpiresAt: exp,
	}
}

// EvaluateClusterReportExistenceCached answers whether a caller can observe
// ClusterReport existence (Tier 1, 2, or 3) using cached decisions only.
func EvaluateClusterReportExistenceCached(checker ReportAccessChecker, namespace, verb string) (ReportAccessDecision, bool) {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}, true
	}
	exactAllowed, exactHit, exactExp := checker.cachedScoped(sveltos.ConfigGroup, "clusterreports", namespace, verb)
	if exactHit && exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true, ExpiresAt: exactExp}, true
	}
	sumAllowed, sumHit, sumExp := checker.cachedScoped(sveltos.ConfigGroup, "clustersummaries", namespace, verb)
	if sumHit && sumAllowed {
		if exactHit {
			return ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true, ExpiresAt: earliestNonZeroTime(exactExp, sumExp)}, true
		}
		return ReportAccessDecision{Tier: ReportAccessStructure, Checked: false, ExpiresAt: sumExp}, true
	}
	if exactHit && sumHit {
		return ReportAccessDecision{Tier: ReportAccessDenied, Checked: true, ExpiresAt: earliestNonZeroTime(exactExp, sumExp)}, true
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

// EvaluateClusterReportExactCached answers whether a caller holds Tier 1 exact
// clusterreports access using cached decisions only.
func EvaluateClusterReportExactCached(checker ReportAccessChecker, namespace, verb string) (ReportAccessDecision, bool) {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}, true
	}
	exactAllowed, exactHit, exactExp := checker.cachedScoped(sveltos.ConfigGroup, "clusterreports", namespace, verb)
	if !exactHit {
		return ReportAccessDecision{}, false
	}
	if exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true, ExpiresAt: exactExp}, true
	}
	return ReportAccessDecision{Tier: ReportAccessDenied, Checked: true, ExpiresAt: exactExp}, true
}

// EvaluateClusterReportExact evaluates Tier 1 exact clusterreports access only
// (used when gating message-only ClusterReport updates).
func EvaluateClusterReportExact(ctx context.Context, checker ReportAccessChecker, namespace, verb string) ReportAccessDecision {
	if checker.Unauthenticated {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	exactAllowed, exactChecked, exactExp := checker.checkScopedWithExpiry(ctx, sveltos.ConfigGroup, "clusterreports", namespace, verb, checker.reportStage())
	if exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true, ExpiresAt: exactExp}
	}
	return ReportAccessDecision{Tier: ReportAccessDenied, Checked: exactChecked, ExpiresAt: exactExp}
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
	reportConsume := checker.Budget.StageConsumer(checker.reportStage())
	summaryConsume := checker.Budget.StageConsumer(checker.summaryStage())

	// Cluster-wide exact clusterreports check first: a single grant admits every
	// namespace at Tier 1 without any per-namespace SARs.
	exactAll, exactAllUnchecked := readscope.BudgetedNamespaceAccessWith(
		ctx, []string{""}, reportConsume, cachedFor("clusterreports"), checkFor("clusterreports"),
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
		sumAll, sumAllUnchecked := readscope.BudgetedNamespaceAccessWith(
			ctx, []string{""}, summaryConsume, cachedFor("clustersummaries"), checkFor("clustersummaries"),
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
	sumAllowed, sumDenied, sumUnchecked := readscope.ClusterFirstNamespaceAccessWith(
		ctx, namespaces, summaryConsume, cachedFor("clustersummaries"), checkFor("clustersummaries"),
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

	exactConsume := reportConsume
	if len(exactAllUnchecked) > 0 {
		// An unanswered cluster-wide check must not issue further per-namespace
		// exact reviews; cached decisions still apply.
		exactConsume = func() bool { return false }
	}
	exactAllowed, exactUnchecked := readscope.BudgetedNamespaceAccessWith(
		ctx, ordered, exactConsume, cachedFor("clusterreports"), checkFor("clusterreports"),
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
