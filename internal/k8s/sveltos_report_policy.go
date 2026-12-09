package k8s

import (
	"context"
	"slices"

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
	Budget          *readscope.StagedBudget
	SummaryStage    readscope.AccessStage
	ReportStage     readscope.AccessStage
	Cached          func(group, resource, namespace, verb string) (allowed, ok bool)
	Check           func(ctx context.Context, group, resource, namespace, verb string) (allowed, checked bool)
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

func (c ReportAccessChecker) checkScoped(ctx context.Context, group, resource, namespace, verb string, stage readscope.AccessStage) (allowed, checked bool) {
	if c.Cached != nil {
		if namespace != "" {
			if allAllowed, ok := c.Cached(group, resource, "", verb); ok && allAllowed {
				return true, true
			}
		}
		if v, ok := c.Cached(group, resource, namespace, verb); ok {
			return v, true
		}
	}
	if ctx.Err() != nil {
		return false, false
	}
	if c.Budget != nil && !c.Budget.Consume(stage) {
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
	exactAllowed, exactChecked := checker.checkScoped(ctx, sveltos.ConfigGroup, "clusterreports", namespace, verb, checker.reportStage())
	if exactAllowed {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	sumAllowed, sumChecked := checker.checkScoped(ctx, sveltos.ConfigGroup, "clustersummaries", namespace, verb, checker.summaryStage())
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

// TierFor returns the evaluated decision for namespace ns from a finite or
// cluster-wide partition. When namespaces was nil (cluster-wide summary grant),
// callers must still consult SveltosReportProjector per namespace for Tier 1 vs 2 vs 3.
func (a ReportNamespaceAccess) TierFor(ns string) ReportAccessDecision {
	if a.ClusterWideFull || slices.Contains(a.FullRedacted, ns) {
		return ReportAccessDecision{Tier: ReportAccessFullRedacted, Checked: true}
	}
	if a.ClusterWideExactUnchecked || slices.Contains(a.StructureOnly, ns) {
		return ReportAccessDecision{Tier: ReportAccessStructure, Checked: false}
	}
	if slices.Contains(a.SummaryD1, ns) {
		return ReportAccessDecision{Tier: ReportAccessSummaryD1, Checked: true}
	}
	if slices.Contains(a.Denied, ns) {
		return ReportAccessDecision{Tier: ReportAccessDenied, Checked: true}
	}
	return ReportAccessDecision{Tier: ReportAccessDenied, Checked: false}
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
