package issues

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

// RelatedIssues returns the grouped issues whose subject OR an affected member
// is the given resource — what an agent diagnosing an object wants: "issues
// Radar already classified here." Kind is matched case-insensitively (callers
// may pass the K8s Kind or a normalized form); group is exact, including the
// empty core API group, so core/CRD kind collisions cannot bleed into each
// other's resourceContext.
func RelatedIssues(p Provider, opts RelatedIssueOptions, group, kind, namespace, name string) []Issue {
	// Compose FLAT (uncapped) then group: matching against the flat evidence —
	// not the grouped issue's inline Members (capped at maxInlineMembers) — is
	// what makes member #11..#N in a large fan-out resolve correctly.
	flat, stats := ComposeWithStats(p, Filters{
		SkipPodTemplateContext:  true,
		Namespaces:              opts.Namespaces,
		Limit:                   NoLimit,
		CanReadClusterScoped:    opts.CanReadClusterScoped,
		CanReadRelated:          opts.CanReadRelated,
		CanReadSubject:          opts.CanReadSubject,
		CanReadEvidence:         opts.CanReadEvidence,
		AllowUnfilteredEvidence: opts.AllowUnfilteredEvidence,
		OnEvidenceWithheld:      opts.OnEvidenceWithheld,
	})
	if opts.OnUnchecked != nil {
		if gaps := UncheckedFor(stats.Unchecked, group, kind, namespace, name); len(gaps) > 0 {
			opts.OnUnchecked(gaps)
		}
	}
	flat = append(flat, relatedKagentDependencyIssues(p, opts, group, kind, namespace, name)...)
	grouped := GroupIssues(flat)
	// Run the grouped-mode enrichment (mirrors the cluster path) so the grouped
	// issues get coverage-gated incident_parent pointers — GroupIssues alone only
	// carries the representative's DiagnosticContext, never the reverse pointer.
	grouped = enrichDiagnosticContextAuthorized(grouped, flat, grouped, p, opts.CanReadClusterScoped)
	matched := RelatedIssuesFrom(flat, grouped, opts, group, kind, namespace, name)
	matched = enrichAdmissionWebhookCandidates(matched, p, podTemplateAccess{opts.CanReadClusterScoped, opts.CanReadRelated})
	if !opts.SkipPodTemplateContext {
		matched = enrichChaosMeshContext(matched, flat, p, chaosAccess{cluster: opts.CanReadClusterScoped, related: opts.CanReadRelated, evidence: opts.CanReadEvidence}, true)
		matched = enrichPodTemplateContext(matched, flat, p, podTemplateAccess{opts.CanReadClusterScoped, opts.CanReadRelated}, true,
			Ref{Group: group, Kind: kind, Namespace: namespace, Name: name})
	}
	return matched
}

// OtherSubject returns the issue's own subject when the issue reaches the
// resource through another subject (a NetworkPolicy issue on the Service it
// isolates), and nil when the issue is about the resource, its owner, or a
// group the resource is a member of (a Pod under its Deployment's issue).
func OtherSubject(i Issue, group, kind, namespace, name string) *Ref {
	if Concerns(i, group, kind, namespace, name) {
		return nil
	}
	// Members are capped, so a resource beyond the cap may still be one.
	if i.MembersTruncated {
		return nil
	}
	wantGroup := resolveGroup(group, kind)
	for _, m := range i.Members {
		if strings.EqualFold(m.Kind, kind) && m.Namespace == namespace && m.Name == name && resolveGroup(m.Group, m.Kind) == wantGroup {
			return nil
		}
	}
	return &Ref{Group: i.Group, Kind: i.Kind, Namespace: i.Namespace, Name: i.Name}
}

// SummarySubject is OtherSubject shaped for a resource-context issue summary.
func SummarySubject(i Issue, group, kind, namespace, name string) *resourcecontext.ContextRef {
	ref := OtherSubject(i, group, kind, namespace, name)
	if ref == nil {
		return nil
	}
	return &resourcecontext.ContextRef{Kind: ref.Kind, Group: ref.Group, Namespace: ref.Namespace, Name: ref.Name}
}

// Concerns reports whether an issue is about the resource: its own subject,
// or the owner a member row folds into (a Pod row under its Deployment). The
// group is compared the way RelatedIssuesFrom compares it, and so is a run of
// a Job series (the series issue names one run).
func Concerns(i Issue, group, kind, namespace, name string) bool {
	wantGroup := resolveGroup(group, kind)
	queryJob := strings.EqualFold(kind, "Job")
	queryKey := identityKey(Ref{Group: wantGroup, Kind: "Job", Namespace: namespace, Name: name})
	same := func(g, k, ns, n string) bool {
		return strings.EqualFold(k, kind) && ns == namespace && n == name && resolveGroup(g, k) == wantGroup ||
			queryJob && identityKey(Ref{Group: g, Kind: k, Namespace: ns, Name: n}) == queryKey
	}
	return same(i.Group, i.Kind, i.Namespace, i.Name) ||
		(i.Owner.Kind != "" && same(i.Owner.Group, i.Owner.Kind, i.Owner.Namespace, i.Owner.Name))
}

// RelatedIssuesFrom is the matching half of RelatedIssues over an
// already-composed (flat, grouped) pair. Split out so a caller that needs the
// related issues for MANY resources in one request (e.g. the GitOps insights
// resolver enriching every degraded managed resource) can Compose once and
// match repeatedly, instead of running a full cluster Compose per resource.
// It only matches — grouped-mode enrichment is the caller's responsibility, so
// a bare GroupIssues pair yields rows without incident_parent.
func RelatedIssuesFrom(flat, grouped []Issue, opts RelatedIssueOptions, group, kind, namespace, name string) []Issue {
	// Normalize the query group so a caller passing a raw API group — e.g. the
	// GitOps L4 bridge forwarding Argo's status.resources[].group, which is ""
	// for core kinds and "apps" for Deployments — matches composed issues, whose
	// group was already run through resolveGroup. Comparing raw "" against a
	// resolved "apps" would silently return nothing for typical workloads.
	wantGroup := resolveGroup(group, kind)
	match := func(g, k, ns, n string) bool {
		return strings.EqualFold(k, kind) && ns == namespace && n == name && resolveGroup(g, k) == wantGroup
	}
	// A precomposed pair may come from a shared memo; authorize again here.
	canReadSubject := func(i Issue) bool {
		if i.Namespace == "" {
			return opts.CanReadClusterScoped == nil || opts.CanReadClusterScoped(i.Kind, i.Group)
		}
		return opts.CanReadSubject == nil || opts.CanReadSubject(Ref{Group: i.Group, Kind: i.Kind, Namespace: i.Namespace, Name: i.Name})
	}
	forEvidence := func(i Issue) (Issue, bool) {
		shown, view := forEvidence(i, opts.CanReadEvidence, opts.AllowUnfilteredEvidence)
		if view == EvidenceWithheld && opts.OnEvidenceWithheld != nil {
			opts.OnEvidenceWithheld(i)
		}
		return shown, view == EvidenceFull || view == EvidenceDegraded
	}
	canReadEvidence := func(i Issue) bool {
		_, ok := forEvidence(i)
		return ok
	}
	// A run of a Job series matches the series issue, which names one run.
	queryJob := strings.EqualFold(kind, "Job")
	queryKey := identityKey(Ref{Group: wantGroup, Kind: "Job", Namespace: namespace, Name: name})
	ownRun := func(g Issue) bool {
		if !opts.OwnRunOnly {
			return true
		}
		for _, f := range flat {
			if f.ID == g.ID && (match(f.Group, f.Kind, f.Namespace, f.Name) || match(f.Owner.Group, f.Owner.Kind, f.Owner.Namespace, f.Owner.Name)) {
				return true
			}
		}
		return false
	}
	matchSubject := func(g Issue) bool {
		return match(g.Group, g.Kind, g.Namespace, g.Name) ||
			queryJob && identityKey(Ref{Group: g.Group, Kind: g.Kind, Namespace: g.Namespace, Name: g.Name}) == queryKey && ownRun(g)
	}
	matched := make(map[string]bool) // grouped issue IDs the resource touches
	for _, g := range grouped {      // as the grouped SUBJECT (owner-collapsed)
		if g.Group == "api.kagent.dev" && g.Degraded != nil && ViewEvidence(g.RequiredReads, g.Degraded, false, opts.CanReadEvidence, opts.AllowUnfilteredEvidence) == EvidenceDegraded {
			g = stripKagentImpact(g)
		}
		if matchSubject(g) && canReadSubject(g) && CanReadIssueRelatedRefs(g, opts.CanReadRelated) && canReadEvidence(g) {
			matched[g.ID] = true
		}
		// A finding about another subject matches every resource it affects,
		// not only the capped links its fact shows. A nil authorizer fails
		// closed, as for every cross-resource reference.
		for _, ref := range g.AffectedRefs {
			if match(ref.Group, ref.Kind, ref.Namespace, ref.Name) && opts.CanReadRelated != nil && opts.CanReadRelated(ref) && canReadSubject(g) && canReadEvidence(g) {
				matched[g.ID] = true
				break
			}
		}
		if g.DiagnosticContext != nil {
			for _, fact := range g.DiagnosticContext.Facts {
				if fact.Type != karpenterFactReferencedByNodePools {
					continue
				}
				for _, ref := range fact.Refs {
					if match(ref.Group, ref.Kind, ref.Namespace, ref.Name) && opts.CanReadRelated != nil && opts.CanReadRelated(Ref{
						Group: g.Group, Kind: g.Kind, Namespace: g.Namespace, Name: g.Name,
					}) {
						matched[g.ID] = true
						break
					}
				}
			}
		}
	}
	var directPodMembers map[string]Issue
	if wantGroup == "" && strings.EqualFold(kind, "Pod") {
		directPodMembers = make(map[string]Issue)
	}
	for _, f := range flat { // as ANY evidence row (uncapped)
		if match(f.Group, f.Kind, f.Namespace, f.Name) && canReadSubject(f) && CanReadIssueRelatedRefs(f, opts.CanReadRelated) && canReadEvidence(f) {
			matched[f.ID] = true
			if directPodMembers != nil {
				if existing, ok := directPodMembers[f.ID]; !ok || betterRepresentative(f, existing) {
					directPodMembers[f.ID] = f
				}
			}
		}
	}
	var out []Issue
	for _, g := range grouped {
		if !matched[g.ID] || !canReadSubject(g) {
			continue
		}
		target := g
		// Refold degraded precomposed Karpenter scheduling groups from flat
		// members so denied callers see exact absent-pool parity without
		// leaking mixed headlines or stale owner-rollup member refs.
		isKarpenterGroup := g.MixedSchedulingGroup || g.SuppressSchedulingBlockerWhenVerified || karpenterSchedulingFact(g) != nil
		if isKarpenterGroup && len(flat) > 0 && len(g.RequiredReads) > 0 &&
			ViewEvidence(g.RequiredReads, g.Degraded, g.ExpectedWhenVerified, opts.CanReadEvidence, opts.AllowUnfilteredEvidence) == EvidenceDegraded {
			var members []Issue
			for _, f := range flat {
				if f.ID == g.ID && canReadSubject(f) && CanReadIssueRelatedRefs(f, opts.CanReadRelated) {
					if shown, ok := ForEvidence(f, opts.CanReadEvidence, opts.AllowUnfilteredEvidence); ok {
						members = append(members, RedactIssueRelatedRefs(shown, opts.CanReadRelated))
					}
				}
			}
			if len(members) > 0 {
				rebuilt := foldGroup(members)
				if g.IncidentParent != nil && rebuilt.IncidentParent == nil {
					rebuilt.IncidentParent = g.IncidentParent
				}
				hasOwnerRollup := false
				if g.DiagnosticContext != nil {
					for _, fact := range g.DiagnosticContext.Facts {
						if fact.Type == factOwnerRollup {
							hasOwnerRollup = true
							break
						}
					}
				}
				if hasOwnerRollup && rebuilt.GroupingScope == issuesapi.ScopeWorkload && len(rebuilt.Members) > 0 {
					msg := fmt.Sprintf("Grouped from %d affected resource(s) under this %s.", rebuilt.Count, rebuilt.Kind)
					if rebuilt.MembersTruncated {
						msg += " Member refs are truncated."
					}
					rollup := issuesapi.DiagnosticFact{Type: factOwnerRollup, Message: msg, Refs: limitRefs(rebuilt.Members, maxDiagnosticRefs)}
					if rebuilt.DiagnosticContext == nil {
						rebuilt.DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleRollup, Facts: []issuesapi.DiagnosticFact{rollup}}
					} else {
						ctxCopy := *rebuilt.DiagnosticContext
						ctxCopy.Facts = append(append([]issuesapi.DiagnosticFact(nil), ctxCopy.Facts...), rollup)
						rebuilt.DiagnosticContext = &ctxCopy
					}
				}
				target = rebuilt
			}
		}
		// When a workload scheduling rollup was neutralized because sibling
		// pods disagree ("inspect individual pods for details"), drilling into
		// a specific Pod returns that Pod's own authorized diagnosis rather
		// than repeating the neutral workload summary.
		if directPodMembers != nil && target.MixedSchedulingGroup {
			if member, ok := directPodMembers[g.ID]; ok {
				if g.IncidentParent != nil && member.IncidentParent == nil {
					member.IncidentParent = g.IncidentParent
				}
				target = member
			}
		}
		if shown, ok := forEvidence(target); ok {
			// The pair may be user-agnostic (a shared memo), so drop the
			// links this caller can't read before returning the row.
			out = append(out, RedactIssueRelatedRefs(shown, opts.CanReadRelated))
		}
	}
	return out
}

// maxInlineMembers bounds the member refs carried inline on a grouped issue.
// Enough for a human or agent to see what folded without a second call;
// full member state stays lazy (evidence). Past this, membersTruncated is
// set and the slice is capped.
const maxInlineMembers = 10

// Affected counts the underlying resources folded into a grouped issue, by
// kind bucket. Empty for single-resource issues (no fan-out) — there the
// subject row already says everything.
type Affected = issuesapi.Affected

// GroupIssues folds flat issue rows into the public grouped model: one row
// per shared ID (subject + category). The flat rows are the evidence; a
// grouped row is the operational issue an operator or agent triages.
//
// Deterministic by construction — the representative member and member
// ordering are chosen by total comparators, so the same input always
// yields the same output regardless of input order. Input is not mutated.
func GroupIssues(flat []Issue) []Issue {
	buckets := make(map[string][]Issue)
	for _, r := range flat {
		buckets[r.ID] = append(buckets[r.ID], r)
	}
	out := make([]Issue, 0, len(buckets))
	for _, members := range buckets {
		out = append(out, foldGroup(members))
	}
	sort.SliceStable(out, func(i, j int) bool { return lessIssue(out[i], out[j]) })
	return out
}

// foldGroup collapses one group's member rows into a single grouped issue,
// applying the representative rules: the worst member drives severity +
// reason/message/crash context; first_seen is the earliest member active-time
// anchor, resource_created_at is the oldest member creation time, and last_seen
// is the newest observation. members are the folded underlying resources (the
// fan-out), excluding the subject itself.
func foldGroup(members []Issue) Issue {
	rep := members[0]
	for _, m := range members[1:] {
		if betterRepresentative(m, rep) {
			rep = m
		}
	}

	subject := Ref{Group: rep.Group, Kind: rep.Kind, Namespace: rep.Namespace, Name: rep.Name}
	if rep.Owner.Kind != "" {
		subject = rep.Owner
	}
	var representativePod string
	if rep.Kind == "Pod" && rep.Namespace == subject.Namespace && (Ref{Group: rep.Group, Kind: rep.Kind, Namespace: rep.Namespace, Name: rep.Name}) != subject {
		representativePod = rep.Name
	}

	g := Issue{
		Severity:             rep.Severity,
		Source:               rep.Source,
		Category:             rep.Category,
		CategoryGroup:        rep.CategoryGroup,
		ID:                   rep.ID,
		GroupingScope:        rep.GroupingScope,
		Kind:                 subject.Kind,
		Group:                subject.Group,
		Namespace:            subject.Namespace,
		Name:                 subject.Name,
		Reason:               rep.Reason,
		Message:              rep.Message,
		RawMessage:           rep.RawMessage,
		MessageSource:        rep.MessageSource,
		Fingerprint:          rep.Fingerprint,
		RestartCount:         rep.RestartCount,
		LastTerminatedReason: rep.LastTerminatedReason,
		RestartLoop:          rep.RestartLoop,
		RepresentativePod:    representativePod,
		FirstSeen:            rep.FirstSeen,
		OnsetUnknown:         rep.OnsetUnknown,
		ResourceCreatedAt:    rep.ResourceCreatedAt,
		LastSeen:             rep.LastSeen,
		// Per-issue context carries from the representative, like Reason/Message.
		// The per-resource RelatedIssues path enriches the flat rows first,
		// so without this the regroup would drop the representative's causal
		// links / change context.
		DiagnosticContext: rep.DiagnosticContext,
		AffectedRefs:      rep.AffectedRefs,
		ChangeContext:     rep.ChangeContext,
		Degraded:          rep.Degraded,
		ReviewedActions:   rep.ReviewedActions,
	}
	reads := map[EvidenceRead]bool{}
	g.SchedulingBlocker = rep.SchedulingBlocker
	g.ExpectedWhenVerified = true
	g.SuppressSchedulingBlockerWhenVerified = true
	for _, member := range members {
		if g.SchedulingBlocker != nil && (member.SchedulingBlocker == nil || *member.SchedulingBlocker != *g.SchedulingBlocker) {
			g.SchedulingBlocker = nil
		}
		g.ExpectedWhenVerified = g.ExpectedWhenVerified && member.ExpectedWhenVerified
		g.SuppressSchedulingBlockerWhenVerified = g.SuppressSchedulingBlockerWhenVerified && member.SuppressSchedulingBlockerWhenVerified
		for _, read := range member.RequiredReads {
			if !reads[read] {
				reads[read] = true
				g.RequiredReads = append(g.RequiredReads, read)
			}
		}
	}
	// Keep Karpenter scheduling facts/headlines only when every folded member
	// agrees; otherwise neutralize so mixed rolling-update pods stay honest.
	if karpenterSchedulingDisagrees(members) {
		if g.DiagnosticContext != nil {
			kept := make([]issuesapi.DiagnosticFact, 0, len(g.DiagnosticContext.Facts))
			for _, fact := range g.DiagnosticContext.Facts {
				if fact.Type == factKarpenterPoolProvisioning || fact.Type == factKarpenterPinnedPool {
					continue
				}
				kept = append(kept, fact)
			}
			if len(kept) == 0 {
				g.DiagnosticContext = nil
			} else {
				copyCtx := *g.DiagnosticContext
				copyCtx.Facts = kept
				g.DiagnosticContext = &copyCtx
			}
		}
		neutralHeadline := fmt.Sprintf("%d unschedulable pods have mixed scheduling blockers — inspect individual pods for details", len(members))
		g.Message = neutralHeadline
		g.RawMessage = ""
		g.MixedSchedulingGroup = true
		if g.Degraded != nil {
			d := *g.Degraded
			d.Message = neutralHeadline
			d.Cause = ""
			d.Action = ""
			d.ClearRawMessage = true
			d.RequiredReads, d.Degraded = nil, nil
			g.Degraded = &d
		} else if len(g.RequiredReads) > 0 {
			allDegraded := true
			for _, m := range members {
				if len(m.RequiredReads) > 0 && m.Degraded == nil {
					allDegraded = false
					break
				}
			}
			if allDegraded {
				g.Degraded = &issuesapi.DegradedFinding{
					Message:          neutralHeadline,
					KeepSubjectOnset: true,
					ClearRawMessage:  true,
				}
			}
		}
	}
	// A parsed diagnosis (cause/action/remediation) describes ONE resource's
	// failure. Carry it onto the grouped row only when it is true for the
	// entire group and the group was not neutralized as mixed: a single-member
	// group carries its own diagnosis, but a workload rollup omits diagnosis
	// unless every folded member agrees on the exact underlying diagnosis.
	if !g.MixedSchedulingGroup {
		if dg, ok := agreedDiagnosis(members); ok {
			g.Cause = dg.Cause
			g.Action = dg.Action
			g.Hazard = dg.Hazard
			g.ConditionalCleanup = dg.ConditionalCleanup
			g.ActionPrimary = dg.ActionPrimary
			g.ActionSecondaryTitle = dg.ActionSecondaryTitle
			g.ActionSecondary = dg.ActionSecondary
			g.RemediationKind = dg.RemediationKind
			g.RemediationTarget = dg.RemediationTarget
			g.OperationRetryCount = dg.OperationRetryCount
			g.Stuck = dg.Stuck
		}
	}

	var refs []Ref
	for _, m := range members {
		if m.LastSeen.After(g.LastSeen) {
			g.LastSeen = m.LastSeen
		}
		own := Ref{Group: m.Group, Kind: m.Kind, Namespace: m.Namespace, Name: m.Name}
		if own != subject {
			refs = append(refs, own)
		}
	}
	g.FirstSeen, g.OnsetUnknown, g.OnsetCoverage, g.ResourceCreatedAt = foldIssueOnset(members)
	sortRefs(refs)

	// IssueTiming: keep only if all members with issue_timing agree; any mix of
	// "started_at_resource_creation" and "started_after_resource_was_healthy" → omit. Members
	// without issue_timing don't contribute (they're simply unknown). IssueTiming is
	// computed by this agreement scan, never copied from the representative's
	// own field — the representative drives Reason/Message, but its issue_timing
	// alone could disagree with other members.
	// Basis follows the same rule: agreeing issue_timings with mixed bases (e.g.
	// "condition" + "owner_condition") keep the issue_timing but drop the basis
	// rather than crediting one member's evidence for the whole group.
	var groupIssueTiming, groupBasis string
	for _, m := range members {
		if m.IssueTiming == "" {
			continue
		}
		if groupIssueTiming == "" {
			groupIssueTiming, groupBasis = m.IssueTiming, m.IssueTimingBasis
		} else if groupIssueTiming != m.IssueTiming {
			groupIssueTiming, groupBasis = "", "" // disagreement → omit
			break
		} else if groupBasis != m.IssueTimingBasis {
			groupBasis = ""
		}
	}
	g.IssueTiming = groupIssueTiming
	g.IssueTimingBasis = groupBasis
	if g.OnsetCoverage != nil && g.OnsetCoverage.Known > 0 && g.OnsetCoverage.Unknown > 0 && !issueTimingIndependentOfOnset(g.IssueTimingBasis) {
		g.IssueTiming = ""
		g.IssueTimingBasis = ""
	}

	// CapacityRelevant: a group is capacity-relevant if ANY folded member is
	// (an unschedulable pod pinned to a Karpenter NodePool) — so a workload
	// rollup of NodePool-pinned pods keeps the "View in Capacity" link even
	// when the representative member happens not to carry the flag.
	for _, m := range members {
		if m.CapacityRelevant {
			g.CapacityRelevant = true
			break
		}
	}

	// IncidentParent is deliberately NOT carried through foldGroup: members of one
	// grouped symptom share an issue ID, so carrying a member's pointer can't honor
	// the whole-row coverage check. It is assigned AFTER grouping instead, in
	// enrichDiagnosticContext's grouped mode — the cluster path inline, the
	// per-resource RelatedIssues path via a second enrichment over its grouped set.
	// Precomposed RelatedIssuesFrom callers that skip that enrichment (the GitOps
	// insights resolver) get rows without the pointer.

	if rep.Kind == "ClusterSummary" && len(members) > 1 && (rep.Reason == "SveltosDeliveryFailed" || rep.Reason == "SveltosDeliveryConflict") {
		// Summary names in Members identify the delivery objects. Each visible
		// summary quotes its target before the controller error.
		var targets []string
		for _, member := range members {
			if target, _, ok := strings.Cut(member.Message, ": "); ok {
				targets = append(targets, target)
			}
		}
		slices.Sort(targets)
		targets = slices.Compact(targets)
		if len(targets) > 0 {
			g.Cause += " Affected clusters: " + strings.Join(targets[:min(3, len(targets))], ", ")
			if len(targets) > 3 {
				g.Cause += fmt.Sprintf(" +%d more", len(targets)-3)
			}
			g.Cause += "."
		}
	}

	// Count is the affected-resource fan-out — the non-subject members under
	// this subject (the subject is shown separately as the header, not under
	// "Affected resources"). Matches the UI/TS contract; captured before the
	// inline-member truncation below so "Showing X of N" stays honest.
	g.Count = len(refs)
	g.Affected = affectedOf(refs)
	if len(refs) > maxInlineMembers {
		g.MembersTruncated = true
		refs = refs[:maxInlineMembers]
	}
	g.Members = refs
	return g
}

func karpenterSchedulingFact(issue Issue) *issuesapi.DiagnosticFact {
	if issue.DiagnosticContext == nil {
		return nil
	}
	for i := range issue.DiagnosticContext.Facts {
		t := issue.DiagnosticContext.Facts[i].Type
		if t == factKarpenterPoolProvisioning || t == factKarpenterPinnedPool {
			return &issue.DiagnosticContext.Facts[i]
		}
	}
	return nil
}

func karpenterSchedulingDisagrees(members []Issue) bool {
	if len(members) <= 1 {
		return false
	}
	firstFact := karpenterSchedulingFact(members[0])
	firstHas := firstFact != nil || members[0].SuppressSchedulingBlockerWhenVerified
	for _, m := range members[1:] {
		fact := karpenterSchedulingFact(m)
		has := fact != nil || m.SuppressSchedulingBlockerWhenVerified
		if has != firstHas {
			return true
		}
		if !firstHas {
			continue
		}
		if (firstFact == nil) != (fact == nil) ||
			(firstFact != nil && (firstFact.Type != fact.Type || firstFact.Message != fact.Message || !slices.Equal(firstFact.Refs, fact.Refs))) ||
			m.KarpenterSchedulingKey != members[0].KarpenterSchedulingKey || m.Cause != members[0].Cause || m.Action != members[0].Action {
			return true
		}
	}
	return false
}

func foldIssueOnset(members []Issue) (time.Time, bool, *issuesapi.OnsetCoverage, time.Time) {
	var firstSeen, resourceCreatedAt time.Time
	known, unknown := 0, 0
	for _, member := range members {
		if member.OnsetCoverage != nil {
			known += member.OnsetCoverage.Known
			unknown += member.OnsetCoverage.Unknown
		} else if member.FirstSeen.IsZero() {
			unknown++
		} else {
			known++
		}
		if !member.FirstSeen.IsZero() && (firstSeen.IsZero() || member.FirstSeen.Before(firstSeen)) {
			firstSeen = member.FirstSeen
		}
		if !member.ResourceCreatedAt.IsZero() && (resourceCreatedAt.IsZero() || member.ResourceCreatedAt.Before(resourceCreatedAt)) {
			resourceCreatedAt = member.ResourceCreatedAt
		}
	}
	var coverage *issuesapi.OnsetCoverage
	if unknown > 0 && known+unknown > 1 {
		coverage = &issuesapi.OnsetCoverage{Known: known, Unknown: unknown}
	}
	return firstSeen, known == 0, coverage, resourceCreatedAt
}

// agreedDiagnosis returns the parsed diagnosis shared by a group's members, or
// ok=false when members carry conflicting or incomplete diagnoses. The full
// (cause, action, remediation) tuple must match across every member in a
// multi-resource group, so a mixed rollup omits diagnosis rather than
// misattributing one member's fix to the group.
func agreedDiagnosis(members []Issue) (Issue, bool) {
	var picked Issue
	if len(members) == 0 {
		return Issue{}, false
	}
	for _, m := range members {
		if !hasDiagnosis(m) {
			return Issue{}, false
		}
		if !hasDiagnosis(picked) {
			picked = m
			continue
		}
		if m.Hazard != picked.Hazard || m.Cause != picked.Cause || m.Action != picked.Action || !reflect.DeepEqual(m.ConditionalCleanup, picked.ConditionalCleanup) ||
			m.ActionPrimary != picked.ActionPrimary || m.ActionSecondaryTitle != picked.ActionSecondaryTitle || !slices.Equal(m.ActionSecondary, picked.ActionSecondary) ||
			m.RemediationKind != picked.RemediationKind || m.RemediationTarget != picked.RemediationTarget ||
			m.OperationRetryCount != picked.OperationRetryCount || m.Stuck != picked.Stuck {
			return Issue{}, false
		}
	}
	return picked, true
}

func hasDiagnosis(i Issue) bool {
	return i.Hazard != "" || i.Cause != "" || i.Action != "" || i.ConditionalCleanup != nil || i.RemediationKind != "" || i.RemediationTarget != "" ||
		i.OperationRetryCount != 0 || i.Stuck
}

// betterRepresentative reports whether cand should replace cur as a group's
// representative: worst severity wins, then newest known last_seen, then a fully
// deterministic total order over the identity-bearing fields. The representative
// donates Source/Reason/Message/crash-context to the grouped row, so the
// tiebreak must be total — same name with a different kind/group/source must
// resolve the same way regardless of input order.
func betterRepresentative(cand, cur Issue) bool {
	if c, r := SeverityRank(cand.Severity), SeverityRank(cur.Severity); c != r {
		return c > r
	}
	if c, r := knownLastSeen(cand), knownLastSeen(cur); !c.Equal(r) {
		return c.After(r)
	}
	ck := []string{cand.Group, cand.Kind, cand.Namespace, cand.Name, string(cand.Source), cand.Reason, cand.Message}
	rk := []string{cur.Group, cur.Kind, cur.Namespace, cur.Name, string(cur.Source), cur.Reason, cur.Message}
	for i := range ck {
		if ck[i] != rk[i] {
			return ck[i] < rk[i]
		}
	}
	return false
}

// knownLastSeen drops a last_seen that is only when Radar read the object.
func knownLastSeen(i Issue) time.Time {
	if i.OnsetUnknown {
		return time.Time{}
	}
	return i.LastSeen
}

func affectedOf(refs []Ref) Affected {
	var a Affected
	for _, r := range refs {
		switch r.Kind {
		case "Pod":
			a.Pods++
		case "Deployment", "Rollout", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "CronJob":
			a.Workloads++
		case "Service":
			a.Services++
		case "PersistentVolumeClaim":
			a.PVCs++
		case "Node":
			a.Nodes++
		}
	}
	return a
}

func sortRefs(refs []Ref) {
	sort.SliceStable(refs, func(i, j int) bool {
		if refs[i].Namespace != refs[j].Namespace {
			return refs[i].Namespace < refs[j].Namespace
		}
		if refs[i].Name != refs[j].Name {
			return refs[i].Name < refs[j].Name
		}
		if refs[i].Kind != refs[j].Kind {
			return refs[i].Kind < refs[j].Kind
		}
		return refs[i].Group < refs[j].Group
	})
}

func issueSortAnchor(i Issue) time.Time {
	if !i.FirstSeen.IsZero() {
		return i.FirstSeen
	}
	return i.ResourceCreatedAt
}

// lessIssue is the canonical issue sort: severity desc, direct-blocker source
// priority, then a stable anchor (proven first_seen, otherwise resource creation)
// descending — deliberately NOT last_seen, which bumps to compose-time on every
// poll and would reshuffle same-severity rows on each refetch. Then namespace,
// name, and the stable id as a total tiebreak.
// The shared UI comparator (k8s-ui issues/types.ts:compareIssues) uses the same
// keys. Its only extra key is `cluster`, which is constant in single-cluster
// views. JavaScript parses timestamps at millisecond precision, so timestamps
// that differ only below a millisecond may fall through to the stable
// tiebreakers in a different order. (id is the final tiebreak — two rows can
// share subject+ns+name and differ only by cause.)
func lessIssue(a, b Issue) bool {
	if a.Severity != b.Severity {
		return SeverityRank(a.Severity) > SeverityRank(b.Severity)
	}
	// A stopped operator can fill the entire result limit with missed refreshes.
	if (a.Category == issuesapi.CategorySecretRefreshOverdue) != (b.Category == issuesapi.CategorySecretRefreshOverdue) {
		return b.Category == issuesapi.CategorySecretRefreshOverdue
	}
	if issueSourceRank(a.Source) != issueSourceRank(b.Source) {
		return issueSourceRank(a.Source) > issueSourceRank(b.Source)
	}
	aAnchor, bAnchor := issueSortAnchor(a), issueSortAnchor(b)
	if !aAnchor.Equal(bAnchor) {
		return aAnchor.After(bAnchor)
	}
	if a.Namespace != b.Namespace {
		return a.Namespace < b.Namespace
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.ID < b.ID
}

func issueSourceRank(s Source) int {
	switch s {
	case SourceScheduling:
		return 4 // active bind/admission/post-bind blockers explain why work cannot run
	case SourceMissingRef:
		return 3 // direct references to absent objects are usually root-cause shaped
	case SourceCondition:
		return 2
	case SourceProblem:
		return 1
	}
	return 0
}
