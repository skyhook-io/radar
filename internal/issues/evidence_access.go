package issues

import (
	"time"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// EvidenceView is how a finding that rests on RequiredReads reaches a caller.
type EvidenceView int

const (
	EvidenceFull EvidenceView = iota
	EvidenceDegraded
	EvidenceWithheld
	// EvidenceExpected: the caller can make every read, and they show the
	// finding is expected, so the caller doesn't get it. Not withholding.
	EvidenceExpected
)

// ViewEvidence decides how a caller sees a finding with inventory
// dependencies: in full when it can make every read, degraded when it can't
// and the finding has a degraded form, otherwise not at all. A nil authorizer
// can't make any read, unless a shared internal memo keeps findings in full
// for authorization at its per-user projection. An expected finding a caller
// can verify is EvidenceExpected.
func ViewEvidence(reads []EvidenceRead, degraded *DegradedFinding, expected bool, canRead func(EvidenceRead) bool, allowUnfiltered bool) EvidenceView {
	view, _ := ResolveEvidence(reads, degraded, expected, canRead, allowUnfiltered)
	return view
}

// ResolveEvidence evaluates a finding's evidence reads once and returns both
// the resulting EvidenceView and, when view == EvidenceDegraded, the exact
// non-nil degraded form authorized for this caller. Callers that need the
// degraded text should use ResolveEvidence rather than calling ViewEvidence
// and degradedFor separately (which could observe different authorization
// decisions across calls).
func ResolveEvidence(reads []EvidenceRead, degraded *DegradedFinding, expected bool, canRead func(EvidenceRead) bool, allowUnfiltered bool) (EvidenceView, *DegradedFinding) {
	if len(reads) == 0 || (canRead == nil && allowUnfiltered) {
		return EvidenceFull, nil
	}
	check := canRead
	if canRead != nil {
		for d := degraded; d != nil; d = d.Degraded {
			if len(d.RequiredReads) > 0 {
				seen := make(map[EvidenceRead]bool, len(reads))
				check = func(r EvidenceRead) bool {
					if ok, cached := seen[r]; cached {
						return ok
					}
					ok := canRead(r)
					seen[r] = ok
					return ok
				}
				break
			}
		}
	}
	readable := readsAuthorized(reads, check)
	switch {
	case readable && expected:
		return EvidenceExpected, nil
	case readable:
		return EvidenceFull, nil
	case degraded != nil:
		if chosen := degradedFor(degraded, check); chosen != nil {
			return EvidenceDegraded, chosen
		}
	}
	return EvidenceWithheld, nil
}

func readsAuthorized(reads []EvidenceRead, canRead func(EvidenceRead) bool) bool {
	if len(reads) == 0 {
		return true
	}
	if canRead == nil {
		return false
	}
	for _, read := range reads {
		if !canRead(read) {
			return false
		}
	}
	return true
}

// degradedFor returns the degraded form the caller can be told: the first one
// down the chain whose own reads it can make, or nil when none is authorized.
func degradedFor(degraded *DegradedFinding, canRead func(EvidenceRead) bool) *DegradedFinding {
	for degraded != nil {
		if readsAuthorized(degraded.RequiredReads, canRead) {
			return degraded
		}
		degraded = degraded.Degraded
	}
	return nil
}

// ExactEvidenceRead reports a namespaced read that namespace access does not
// authorize, so the evidence gates check the caller's own permission for it,
// as the views read those kinds: Secrets, Velero storage locations (whose name
// and access mode a schedule's finding would otherwise reveal), and Kueue
// Workloads (which require exact per-namespace RBAC across all generic reads).
// A read marked Exact asks for the same check whatever its kind.
func ExactEvidenceRead(read EvidenceRead) bool {
	switch {
	case read.Exact:
		return true
	case read.Group == "" && read.Resource == "secrets":
		return true
	case read.Group == VeleroGroup && read.Resource == "backupstoragelocations":
		return true
	case read.Group == kueueGroup && read.Resource == "workloads":
		return true
	}
	return false
}

// ForEvidence returns the issue as the caller sees it, and false when the
// caller doesn't get it.
func ForEvidence(issue Issue, canRead func(EvidenceRead) bool, allowUnfiltered bool) (Issue, bool) {
	shown, view := forEvidence(issue, canRead, allowUnfiltered)
	return shown, view == EvidenceFull || view == EvidenceDegraded
}

// degradeIssue tells the finding without its evidence. Evidence-derived onset
// goes too; a detector can retain timing owned by the readable subject itself.
func degradeIssue(issue Issue) Issue {
	if issue.Group == "api.kagent.dev" {
		issue = stripKagentImpact(issue)
	}
	d := issue.Degraded
	issue.Message, issue.Cause, issue.Action = d.Message, d.Cause, d.Action
	if d.ClearRawMessage {
		issue.RawMessage = ""
	} else if issue.RawMessage != "" {
		issue.RawMessage = d.Message
	}
	issue.ActionPrimary, issue.ActionSecondaryTitle, issue.ActionSecondary = "", "", nil
	issue.Hazard = ""
	if issue.DiagnosticContext != nil {
		kept := make([]issuesapi.DiagnosticFact, 0, len(issue.DiagnosticContext.Facts))
		for _, fact := range issue.DiagnosticContext.Facts {
			if fact.Type == factKarpenterPoolProvisioning || fact.Type == factKarpenterPinnedPool {
				continue
			}
			kept = append(kept, fact)
		}
		if len(kept) == 0 {
			issue.DiagnosticContext = nil
		} else {
			copyCtx := *issue.DiagnosticContext
			copyCtx.Facts = kept
			issue.DiagnosticContext = &copyCtx
		}
	}
	if !d.KeepSubjectOnset {
		issue.FirstSeen, issue.OnsetUnknown, issue.OnsetCoverage = time.Time{}, true, nil
		issue.IssueTiming, issue.IssueTimingBasis = "", ""
	}
	issue.RequiredReads, issue.Degraded = nil, nil
	issue.SuppressSchedulingBlockerWhenVerified = false
	issue.KarpenterSchedulingKey = ""
	issue.MixedSchedulingGroup = false
	return issue
}

func applyEvidenceAccess(list []Issue, canRead func(EvidenceRead) bool, allowUnfiltered bool, onWithheld func(Issue)) []Issue {
	out := list[:0]
	for _, issue := range list {
		switch shown, view := forEvidence(issue, canRead, allowUnfiltered); view {
		case EvidenceFull, EvidenceDegraded:
			out = append(out, shown)
		case EvidenceWithheld:
			if onWithheld != nil {
				onWithheld(issue)
			}
		}
	}
	return out
}

func forEvidence(issue Issue, canRead func(EvidenceRead) bool, allowUnfiltered bool) (Issue, EvidenceView) {
	if issue.SchedulingBlocker != nil && !canReadSchedulingBlocker(issue, canRead, allowUnfiltered) {
		issue.SchedulingBlocker = nil
	}
	view, chosen := ResolveEvidence(issue.RequiredReads, issue.Degraded, issue.ExpectedWhenVerified, canRead, allowUnfiltered)
	if view == EvidenceFull && issue.SuppressSchedulingBlockerWhenVerified && !(canRead == nil && allowUnfiltered) {
		issue.SchedulingBlocker = nil
	}
	if view == EvidenceDegraded {
		issue.Degraded = chosen
		issue = degradeIssue(issue)
		issue.ExpectedWhenVerified = false
	}
	return issue, view
}

func canReadSchedulingBlocker(issue Issue, canRead func(EvidenceRead) bool, allowUnfiltered bool) bool {
	reads := []EvidenceRead{
		{Resource: "nodes", Verb: "list"},
		{Resource: "pods", Namespace: issue.Namespace, Verb: "list", Exact: true},
	}
	if issue.Owner.Kind != "" {
		owner, ok := resourceid.BuiltinForKind(issue.Owner.Kind)
		if !ok || owner.Group != issue.Owner.Group {
			return false
		}
		reads = append(reads, EvidenceRead{Group: owner.Group, Resource: owner.Resource, Namespace: issue.Owner.Namespace, Verb: "get", Exact: true})
	}
	return ViewEvidence(reads, nil, false, canRead, allowUnfiltered) == EvidenceFull
}
