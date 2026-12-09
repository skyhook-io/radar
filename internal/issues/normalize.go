package issues

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// resolveGroup returns the explicit group if set, else falls back to the
// built-in (Kind→Group) table. Some legacy Problem emission sites in
// k8s.DetectProblems still leave Group="" for built-in workloads
// (Deployment, StatefulSet, etc.) — without this fallback, the
// group-aware consumer (computeIssueSummaryForResource) would silently
// drop those rows when looking up by canonical group like "apps".
// Centralised here so the (Kind→Group) map lives in one place across
// packages (pkg/resourceid owns the table; this is a pass-through).
func resolveGroup(group, kind string) string {
	if group != "" {
		return group
	}
	return resourceid.GroupForBuiltinKind(kind)
}

// issuesSeverity maps a detector/insights severity token onto the issuesapi
// two-tier wire vocabulary. The live-issues stream is critical|warning only
// (info-tier detections are dropped upstream in Compose). "alert" — the
// intermediate insights tier — collapses to critical so a GitOps detector
// that emits alert (e.g. a stuck-drift loop) is NOT silently downgraded to
// warning; every other token (high, medium, warning, "") maps to warning.
func issuesSeverity(token string) Severity {
	switch token {
	case "critical", "alert":
		return SeverityCritical
	default:
		return SeverityWarning
	}
}

func issueTimingIndependentOfOnset(basis string) bool {
	switch basis {
	case "owner_condition", "pod_creation", "spec":
		return true
	default:
		return false
	}
}

func timingSummary(i Issue) string {
	if i.OnsetCoverage != nil && i.OnsetCoverage.Unknown > 0 {
		if i.OnsetCoverage.Known > 0 && !i.FirstSeen.IsZero() {
			summary := fmt.Sprintf("Some signals were active at least since %s; exact onset is unknown for %d other %s.",
				i.FirstSeen.UTC().Format(time.RFC3339), i.OnsetCoverage.Unknown, pluralSignal(i.OnsetCoverage.Unknown))
			if evidence := independentTimingSummary(i); evidence != "" {
				return summary + " " + evidence
			}
			return summary
		}
		summary := fmt.Sprintf("Exact onset is unknown for all %d contributing %s.",
			i.OnsetCoverage.Unknown, pluralSignal(i.OnsetCoverage.Unknown))
		if evidence := independentTimingSummary(i); evidence != "" {
			return summary + " " + evidence
		}
		return summary
	}

	if i.OnsetUnknown {
		if evidence := independentTimingSummary(i); evidence != "" {
			return "Exact onset of this specific issue is unknown. " + evidence
		}
	}
	return ""
}

func independentTimingSummary(i Issue) string {
	if i.OnsetCoverage != nil && i.OnsetCoverage.Known+i.OnsetCoverage.Unknown > 1 {
		switch i.IssueTimingBasis {
		case "owner_condition":
			if i.IssueTiming == "started_at_resource_creation" {
				return "Workload-level evidence shows the owner never became healthy after deployment."
			}
			if i.IssueTiming == "started_after_resource_was_healthy" {
				return "Workload-level evidence shows the owner was healthy before its current health regression."
			}
		case "pod_creation":
			if i.IssueTiming == "started_at_resource_creation" {
				return "Pod-level evidence shows failures in pods created during workload startup."
			}
			if i.IssueTiming == "started_after_resource_was_healthy" {
				return "Pod-level evidence shows failing pods were created after an earlier healthy period."
			}
		case "spec":
			if i.IssueTiming == "started_at_resource_creation" {
				return "Specification evidence shows failure from first reconciliation."
			}
		}
	}

	switch i.IssueTimingBasis {
	case "owner_condition":
		if i.IssueTiming == "started_at_resource_creation" {
			return "Its owner workload never became healthy after deployment."
		}
		if i.IssueTiming == "started_after_resource_was_healthy" {
			return "Its owner workload was healthy before its current health regression."
		}
	case "pod_creation":
		if i.IssueTiming == "started_at_resource_creation" {
			return "The affected pod failed during startup of its workload revision."
		}
		if i.IssueTiming == "started_after_resource_was_healthy" {
			return "The affected pod belongs to a later workload revision after an earlier healthy period."
		}
	case "spec":
		if i.IssueTiming == "started_at_resource_creation" {
			return "The initial specification establishes that the resource was failing from its first reconciliation."
		}
	}
	return ""
}

func pluralSignal(n int) string {
	if n == 1 {
		return "signal"
	}
	return "signals"
}

func fromProblem(p k8s.Detection, now time.Time, source Source) Issue {
	sev := issuesSeverity(p.Severity)
	var since time.Time
	if p.OnsetUnknown {
		since = time.Time{}
	} else if !p.OnsetAt.IsZero() && !p.OnsetAt.After(now) {
		since = p.OnsetAt.UTC()
	}
	reason := p.Reason
	cause, action, cleanup := p.Cause, p.Action, p.ConditionalCleanup
	hazard := p.Hazard
	actionPrimary, actionSecondaryTitle, actionSecondary := p.ActionPrimary, p.ActionSecondaryTitle, p.ActionSecondary
	issueTiming, issueTimingBasis := p.IssueTiming, p.IssueTimingBasis
	if since.IsZero() && !issueTimingIndependentOfOnset(issueTimingBasis) {
		issueTiming = ""
		issueTimingBasis = ""
	}
	if !p.OnsetAt.IsZero() && p.OnsetAt.After(now) {
		issueTiming = ""
		issueTimingBasis = ""
	}
	forbiddenMsg := p.Message
	if p.Degraded != nil && (p.KarpenterPoolProvisioning != nil || p.KarpenterPinnedPool != nil) {
		// Classify RBACForbidden from the baseline scheduler verdict so
		// NodePool controller text never alters reason/category/ID before RBAC.
		forbiddenMsg = p.Degraded.Message
	}
	if isForbiddenMessage(forbiddenMsg) && !isBatchFailureProblem(p.Kind, p.Reason) {
		if reason != "RBACForbidden" {
			// Detector diagnoses describe the original reason and would mislead
			// after the message promotes the issue to an RBAC failure.
			cause, action, cleanup = "", "", nil
			hazard = ""
			actionPrimary, actionSecondaryTitle, actionSecondary = "", "", nil
		}
		reason = "RBACForbidden"
	}
	var diagSource *Ref
	if p.DiagnosisSource != nil && (cause != "" || action != "" || hazard != "" || actionPrimary != "" || actionSecondaryTitle != "" || len(actionSecondary) > 0) {
		if gv, err := schema.ParseGroupVersion(p.DiagnosisSource.APIVersion); err == nil {
			ref := Ref{
				Group:     gv.Group,
				Kind:      p.DiagnosisSource.Kind,
				Namespace: p.DiagnosisSource.Namespace,
				Name:      p.DiagnosisSource.Name,
			}
			diagSource = &ref
		} else {
			// Unparseable APIVersion cannot be authorized at read time; strip now.
			cause, action, hazard = "", "", ""
			actionPrimary, actionSecondaryTitle, actionSecondary = "", "", nil
		}
	}
	iss := Issue{
		RequiredReads:                         p.RequiredReads,
		Degraded:                              p.Degraded,
		ExpectedWhenVerified:                  p.ExpectedWhenVerified,
		DiagnosisSource:                       diagSource,
		Severity:                              sev,
		Source:                                source,
		Kind:                                  p.Kind,
		Group:                                 resolveGroup(p.Group, p.Kind),
		Namespace:                             p.Namespace,
		Name:                                  p.Name,
		Reason:                                reason,
		Message:                               p.Message,
		RawMessage:                            p.RawMessage,
		MessageSource:                         p.MessageSource,
		Cause:                                 cause,
		Action:                                action,
		Hazard:                                hazard,
		ConditionalCleanup:                    cleanup,
		ActionPrimary:                         actionPrimary,
		ActionSecondaryTitle:                  actionSecondaryTitle,
		ActionSecondary:                       actionSecondary,
		RemediationKind:                       p.RemediationKind,
		RemediationTarget:                     p.RemediationTarget,
		OperationRetryCount:                   p.OperationRetryCount,
		Stuck:                                 p.Stuck,
		CapacityRelevant:                      p.CapacityRelevant,
		SchedulingBlocker:                     schedulingBlockerMembership(p.SchedulingBlocker),
		SchedulingPodUID:                      p.SchedulingPodUID,
		SuppressSchedulingBlockerWhenVerified: p.SuppressSchedulingBlockerWhenVerified,
		Fingerprint:                           p.Fingerprint,
		FirstSeen:                             since,
		OnsetUnknown:                          since.IsZero(),
		ResourceCreatedAt:                     p.ResourceCreatedAt.UTC(),
		LastSeen:                              now,
		Count:                                 1,
		RestartCount:                          p.RestartCount,
		LastTerminatedReason:                  p.LastTerminatedReason,
		RestartLoop:                           p.RestartLoop,
		IssueTiming:                           issueTiming,
		IssueTimingBasis:                      issueTimingBasis,
	}
	if evidence := p.NodeStartupCorroboration; evidence != nil && reason == p.Reason {
		iss.Message = p.MessageBeforeCorroboration
		refs := make([]Ref, 0, min(len(evidence.Pods), maxDiagnosticRefs))
		for _, pod := range evidence.Pods[:min(len(evidence.Pods), maxDiagnosticRefs)] {
			refs = append(refs, Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
		}
		message := fmt.Sprintf("On node %s, %d visible Pods across %d workload owners have %s, including Pod %s/%s. Matching symptoms do not establish a node cause.", evidence.Node, evidence.PodCount, evidence.OwnerCount, p.Reason, p.Namespace, p.Name)
		if len(refs) < evidence.PodCount {
			message += fmt.Sprintf(" Showing %d of %d Pod links.", len(refs), evidence.PodCount)
		}
		iss.DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext, Facts: []issuesapi.DiagnosticFact{{Type: factNodeStartupCorroboration, Message: message, Refs: refs}}}
	}
	if p.KarpenterPoolProvisioning != nil && reason == p.Reason {
		if ctx := karpenterPoolProvisioningContext(p.KarpenterPoolProvisioning); ctx != nil {
			iss.DiagnosticContext = ctx
		}
		iss.KarpenterSchedulingKey = karpenterPoolProvisioningKey(p.KarpenterPoolProvisioning)
	}
	if p.KarpenterPinnedPool != nil && reason == p.Reason {
		if ctx := karpenterPinnedPoolContext(p.KarpenterPinnedPool); ctx != nil {
			iss.DiagnosticContext = ctx
		}
		iss.KarpenterSchedulingKey = karpenterPinnedPoolKey(p.KarpenterPinnedPool)
	}
	if p.EvictedFromNode != "" && reason == p.Reason {
		iss.DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext, Facts: []issuesapi.DiagnosticFact{evictedFromNodeFact([]string{p.EvictedFromNode}, false)}}
	}
	if reason == p.Reason {
		if ctx := networkPolicyIsolationContext(p); ctx != nil {
			iss.DiagnosticContext = ctx
			iss.AffectedRefs = p.AffectedRefs
		}
		if ctx := tlsCertificateConsumersContext(p); ctx != nil {
			iss.DiagnosticContext = ctx
			iss.AffectedRefs = p.AffectedRefs
		}
	}
	if p.OwnerKind != "" {
		// Prefer the owner group resolved at detection (carries the real group
		// for CRD controllers like Argo Rollout); fall back to the builtin
		// Kind→Group table for legacy emitters that leave it empty.
		ownerGroup := p.OwnerGroup
		if ownerGroup == "" {
			ownerGroup = resolveGroup("", p.OwnerKind)
		}
		// A namespaced object's owner is in its namespace or cluster-scoped,
		// like the Node that controls a mirror Pod.
		ownerNamespace := p.Namespace
		if b, ok := resourceid.BuiltinForKind(p.OwnerKind); ok && b.Group == ownerGroup && !b.Namespaced {
			ownerNamespace = ""
		}
		iss.Owner = Ref{
			Group:     ownerGroup,
			Kind:      p.OwnerKind,
			Namespace: ownerNamespace,
			Name:      p.OwnerName,
		}
	}
	classifyIssue(&iss)
	enrichIdentity(&iss)
	return iss
}

// classifyIssue derives the user-facing Category + its CategoryGroup rollup
// from the row's detection signal. Pure: same inputs always yield the same
// labels, so the category stays stable across recomposes (a prerequisite for
// the future category-in-issue-id contract).
func classifyIssue(i *Issue) {
	i.Category = Classify(classifyInput{
		Source:               i.Source,
		APIGroup:             i.Group,
		Kind:                 i.Kind,
		Reason:               i.Reason,
		Message:              i.Message,
		LastTerminatedReason: i.LastTerminatedReason,
	})
	i.CategoryGroup = issuesapi.GroupOf(i.Category)
}

// ---------------------------------------------------------------------------
// Filter + sort helpers
// ---------------------------------------------------------------------------

func karpenterPoolProvisioningContext(prov *k8s.KarpenterPoolProvisioning) *issuesapi.DiagnosticContext {
	if prov == nil || len(prov.Pools) == 0 {
		return nil
	}
	// Always keep the full eligible candidate pool set in refs so a historical
	// failure on one pool never hides unaffected matching pools.
	refs := make([]Ref, 0, min(len(prov.Pools), maxDiagnosticRefs))
	for _, name := range prov.Pools[:min(len(prov.Pools), maxDiagnosticRefs)] {
		refs = append(refs, Ref{Group: karpenter.Group, Kind: karpenter.NodePoolKind, Name: name})
	}
	var message string
	switch {
	case len(prov.Pools) == 1 && len(prov.LaunchFailures) == 1:
		f := prov.LaunchFailures[0]
		if f.LaunchFailures == 0 && f.BlockedProvisions > 0 {
			message = fmt.Sprintf("Recent provisioning blocks on NodePool %q: %s.", f.PoolName, f.FormatReasons(2))
		} else {
			message = fmt.Sprintf("Recent provisioning failures on NodePool %q: %s.", f.PoolName, f.FormatReasons(2))
		}
		if f.LatestMessage != "" && !strings.EqualFold(strings.TrimSpace(f.LatestMessage), f.FormatReasons(2)) {
			message += " Latest: " + f.LatestMessage
		}
	case len(prov.LaunchFailures) > 0:
		anyLaunchFailure := false
		parts := make([]string, 0, min(len(prov.LaunchFailures), 2))
		for _, f := range prov.LaunchFailures {
			if f.LaunchFailures > 0 {
				anyLaunchFailure = true
			}
			if len(parts) < 2 {
				parts = append(parts, fmt.Sprintf("%s: %s", f.PoolName, f.FormatReasons(1)))
			}
		}
		if len(prov.LaunchFailures) > 2 {
			parts = append(parts, fmt.Sprintf("+%d more", len(prov.LaunchFailures)-2))
		}
		verb := "provisioning failures"
		if !anyLaunchFailure {
			verb = "provisioning blocks"
		}
		if len(prov.LaunchFailures) < len(prov.Pools) {
			message = fmt.Sprintf("Recent %s on %s (other matching Ready NodePool(s) have no observed failures).", verb, strings.Join(parts, " · "))
		} else {
			message = fmt.Sprintf("Recent %s across matching NodePools: %s.", verb, strings.Join(parts, " · "))
		}
	case len(prov.Pools) == 1:
		message = fmt.Sprintf("Pod awaits provisioning from Ready NodePool %q.", prov.Pools[0])
	default:
		quoted := make([]string, 0, len(prov.Pools))
		for _, name := range prov.Pools {
			quoted = append(quoted, fmt.Sprintf("%q", name))
		}
		message = fmt.Sprintf("Pod awaits provisioning from Ready NodePools (%s).", strings.Join(quoted, ", "))
	}
	return &issuesapi.DiagnosticContext{
		Role: issuesapi.DiagnosticRoleContext,
		Facts: []issuesapi.DiagnosticFact{{
			Type:    factKarpenterPoolProvisioning,
			Message: message,
			Refs:    refs,
		}},
	}
}

func karpenterPinnedPoolContext(diag *k8s.KarpenterPinnedPoolDiagnosis) *issuesapi.DiagnosticContext {
	if diag == nil || len(diag.Pools) == 0 {
		return nil
	}
	refs := make([]Ref, 0, min(len(diag.Pools), maxDiagnosticRefs))
	for _, p := range diag.Pools[:min(len(diag.Pools), maxDiagnosticRefs)] {
		refs = append(refs, Ref{Group: karpenter.Group, Kind: karpenter.NodePoolKind, Name: p.PoolName})
	}
	shownNames := min(len(diag.Pools), 3)
	quoted := make([]string, 0, shownNames)
	for _, p := range diag.Pools[:shownNames] {
		quoted = append(quoted, fmt.Sprintf("%q", p.PoolName))
	}
	poolsText := strings.Join(quoted, ", ")
	if len(diag.Pools) > shownNames {
		poolsText += fmt.Sprintf(" (+%d more)", len(diag.Pools)-shownNames)
	}

	var message string
	switch diag.Kind {
	case capacitymodel.PinnedNodePoolNotReady:
		if len(diag.Pools) == 1 {
			p := diag.Pools[0]
			reason := strings.Join(strings.Fields(p.ReadyReason), " ")
			if reason != "" {
				message = fmt.Sprintf("Pod targets NodePool %q, which is NotReady (%s).", p.PoolName, reason)
			} else {
				message = fmt.Sprintf("Pod targets NodePool %q, which is NotReady.", p.PoolName)
			}
		} else {
			message = fmt.Sprintf("Pod targets NodePools (%s), which are all NotReady.", poolsText)
		}
	case capacitymodel.PinnedNodePoolUntoleratedTaint:
		taints := diag.Pools[0].UntoleratedTaints
		taintWord := "taint"
		if len(taints) > 1 {
			taintWord = "taints"
		}
		taintsText := k8s.FormatOperatorTaints(taints, 3)
		if len(diag.Pools) == 1 {
			message = fmt.Sprintf("Pod targets Ready NodePool %q, which requires tolerating %s %s.", diag.Pools[0].PoolName, taintWord, taintsText)
		} else {
			message = fmt.Sprintf("Pod targets Ready NodePools (%s), which require tolerating %s %s.", poolsText, taintWord, taintsText)
		}
	default:
		return nil
	}

	return &issuesapi.DiagnosticContext{
		Role: issuesapi.DiagnosticRoleContext,
		Facts: []issuesapi.DiagnosticFact{{
			Type:    factKarpenterPinnedPool,
			Message: message,
			Refs:    refs,
		}},
	}
}

func karpenterPoolProvisioningKey(prov *k8s.KarpenterPoolProvisioning) string {
	if prov == nil || len(prov.Pools) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("prov:")
	for _, pool := range prov.Pools {
		b.WriteString(pool)
		b.WriteByte('\x1f')
	}
	for _, f := range prov.LaunchFailures {
		fmt.Fprintf(&b, "|%s:%d:%d:%s:%s", f.PoolName, f.LaunchFailures, f.BlockedProvisions, f.FormatReasons(0), f.LatestMessage)
	}
	return b.String()
}

func karpenterPinnedPoolKey(diag *k8s.KarpenterPinnedPoolDiagnosis) string {
	if diag == nil || len(diag.Pools) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("pinned:")
	b.WriteString(string(diag.Kind))
	for _, p := range diag.Pools {
		b.WriteByte('\x1e')
		b.WriteString(p.PoolName)
		b.WriteByte('\x1f')
		b.WriteString(p.ReadyConditionType)
		b.WriteByte('\x1f')
		b.WriteString(p.ReadyReason)
		b.WriteByte('\x1f')
		b.WriteString(p.ReadyMessage)
		if p.NodeClassRef != nil {
			fmt.Fprintf(&b, "\x1f%s/%s/%s", p.NodeClassRef.Group, p.NodeClassRef.Kind, p.NodeClassRef.Name)
		}
		for _, t := range p.UntoleratedTaints {
			b.WriteByte('\x1d')
			b.WriteString(t.ToString())
		}
	}
	return b.String()
}

// TimingSummary recomputes an issue's timing_summary from its current timing
// fields, for callers that revise them after compose.
func TimingSummary(i Issue) string {
	return timingSummary(i)
}
