package issues

import (
	"fmt"
	"slices"
	"time"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/timeutil"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	ReasonCertificateRenewalFailed   = "CertificateRenewalFailed"
	ReasonCertificateIssuanceFailed  = "CertificateIssuanceFailed"
	ReasonCertificateIssuanceWaiting = "CertificateIssuanceWaiting"
)

// factCertificateIssuance links a Certificate's Issue to the object its
// current issuance attempt stopped at.
const factCertificateIssuance = "certificate_issuance_blocker"

// certificateFirstIssuanceGrace is how long a Certificate that was never
// issued may stay not ready, with no failure recorded and an issuer that
// exists, before it is an Issue.
// Issuers inside the cluster answer in seconds; an ACME domain check usually
// passes within a few minutes, most of it DNS propagation. It matches the
// grace a starting Pod gets.
const certificateFirstIssuanceGrace = health.PodStartupGrace

// detectCertificateIssues reports a Certificate that isn't ready, or whose
// renewal failed, with the reason read from the objects of its current
// issuance attempt. found holds the Issues of the detectors that ran before.
func detectCertificateIssues(p Provider, f Filters, gvr schema.GroupVersionResource, items []*unstructured.Unstructured, found []Issue, now time.Time) []Issue {
	chain := newCertManagerChain(p, f)
	var out []Issue
	for _, u := range items {
		if renewal := detectCertificateRenewalFailure(gvr, u, now, chain); len(renewal) > 0 {
			out = append(out, renewal...)
			continue
		}
		condition, ok := findActionableCondition(u, conditions.DefaultFalseConditionTypes...)
		if !ok {
			continue
		}
		var why issuanceExplanation
		explained := false
		if u.GetDeletionTimestamp() == nil {
			why, explained = chain.explain(u)
			if !why.Failed && !why.IssuerMissing && firstIssuanceInProgress(u, condition, now) && !missedByAnIssue(found, u, f) {
				continue
			}
		}
		issue := newConditionIssue(gvr, "Certificate", u.GetNamespace(), u.GetName(), SeverityWarning,
			condTypeReason(condition.Type, condition.Reason), condition.Message, condition.LastTransitionTime, condition.HasLastTransitionTime, "", u.GetCreationTimestamp().Time)
		if explained {
			issue.Reason = ReasonCertificateIssuanceWaiting
			if why.Failed {
				issue.Reason = ReasonCertificateIssuanceFailed
			}
			// Any other reason, such as an expired or mismatched certificate, is
			// its own fact and stays in front of why the new one isn't here. So
			// does the note that the status is from an earlier spec.
			stale := condition.ObservedGeneration > 0 && condition.ObservedGeneration < u.GetGeneration()
			if (condition.Reason != "DoesNotExist" || stale) && condition.Message != "" {
				why.Message = withReport(condition.Message, "") + " " + why.Message
			}
			issue.Message, issue.MessageSource = why.Message+failedAttemptsNote(u, why), issuesapi.MessageSourceRadar
			issue.Cause = issue.Message
			issue.Action = why.Action
			linkIssuanceAttempt(&issue, why)
		}
		out = append(out, issue)
	}
	return out
}

// missedByAnIssue reports whether an Issue the caller will see already names
// the Certificate's missing Secret, such as that of a Pod or an Ingress. On its
// own that Issue advises creating the Secret by hand; the Certificate's tells
// the real cause. An Issue withheld from the caller doesn't count: the
// Certificate's early Issue would give it away.
func missedByAnIssue(found []Issue, u *unstructured.Unstructured, f Filters) bool {
	secret, _, _ := unstructured.NestedString(u.Object, "spec", "secretName")
	return slices.ContainsFunc(found, func(i Issue) bool {
		if i.Namespace != u.GetNamespace() || !symptomNamesSecret(i, secret) {
			return false
		}
		shown := applyCallerAccess([]Issue{i}, f, nil)
		return len(shown) == 1 && symptomNamesSecret(shown[0], secret)
	})
}

func firstIssuanceInProgress(u *unstructured.Unstructured, ready conditions.FalseCondition, now time.Time) bool {
	if ready.Reason != "DoesNotExist" {
		return false
	}
	if _, issued, _ := unstructured.NestedInt64(u.Object, "status", "revision"); issued || failedIssuanceAttempts(u) > 0 {
		return false
	}
	if last, _, _ := unstructured.NestedString(u.Object, "status", "lastFailureTime"); last != "" {
		return false
	}
	issuing, since, known := certManagerCondition(u, "Issuing")
	if issuing.Status == "False" {
		return false
	}
	if !known {
		since, known = ready.LastTransitionTime, ready.HasLastTransitionTime
	}
	return known && now.Sub(since) < certificateFirstIssuanceGrace
}

func failedIssuanceAttempts(u *unstructured.Unstructured) int64 {
	attempts, _, _ := unstructured.NestedInt64(u.Object, "status", "failedIssuanceAttempts")
	return attempts
}

func failedAttemptsNote(u *unstructured.Unstructured, why issuanceExplanation) string {
	switch attempts := failedIssuanceAttempts(u); {
	case why.Failed && attempts > 1:
		return fmt.Sprintf(" %d attempts in a row have failed.", attempts)
	case !why.Failed && attempts == 1:
		return " This is a retry; the previous attempt failed."
	case !why.Failed && attempts > 1:
		return fmt.Sprintf(" This is a retry; the previous %d attempts failed.", attempts)
	}
	return ""
}

func linkIssuanceAttempt(issue *Issue, why issuanceExplanation) {
	issue.AffectedRefs = why.Attempt
	if why.Blocker.Kind == "" {
		return
	}
	issue.DiagnosticContext = &issuesapi.DiagnosticContext{
		Role: issuesapi.DiagnosticRoleContext,
		Facts: []issuesapi.DiagnosticFact{{
			Type:    factCertificateIssuance,
			Message: fmt.Sprintf("Issuance stopped at this %s.", why.Blocker.Kind),
			Refs:    []Ref{why.Blocker},
		}},
	}
}

// foldCertificateRequests drops the Issue of a failed CertificateRequest when
// its Certificate's Issue already tells that failure. The request's own page
// still shows the Certificate's Issue, through AffectedRefs. It runs once
// access is applied and refs are redacted: a caller who can't see the
// Certificate, or its link to the request, keeps the request's.
func foldCertificateRequests(in []Issue) []Issue {
	told := map[string]bool{}
	for _, issue := range in {
		if issue.Group != configrefs.CertManagerGroup || issue.Kind != "Certificate" {
			continue
		}
		for _, ref := range issue.AffectedRefs {
			told[resourceKey(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
		}
	}
	if len(told) == 0 {
		return in
	}
	return slices.DeleteFunc(in, func(issue Issue) bool {
		return issue.Source == SourceCondition && issue.Group == configrefs.CertManagerGroup && issue.Kind == "CertificateRequest" && told[issueResourceKey(issue)]
	})
}

// detectCertificateRenewalFailure takes a nil chain when only the
// Certificate's own status should be used.
func detectCertificateRenewalFailure(gvr schema.GroupVersionResource, u *unstructured.Unstructured, now time.Time, chain *certManagerChain) []Issue {
	if u.GetDeletionTimestamp() != nil || u.GetGeneration() <= 0 {
		return nil
	}
	policy, _, _ := unstructured.NestedString(u.Object, "spec", "renewal", "policy")
	if policy == "Disabled" {
		return nil
	}
	attempts := failedIssuanceAttempts(u)
	if attempts <= 0 {
		return nil
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	ready, issuing, issuingMessage := "", "", ""
	for _, raw := range conds {
		condition, ok := raw.(map[string]any)
		if !ok || condition["observedGeneration"] != u.GetGeneration() {
			continue
		}
		status, _ := condition["status"].(string)
		switch condition["type"] {
		case "Ready":
			ready = status
		case "Issuing":
			issuing = status
			issuingMessage, _ = condition["message"].(string)
		}
	}
	if ready != "True" || (issuing != "False" && issuing != "True") {
		return nil
	}
	times := make(map[string]time.Time, 4)
	for _, field := range []string{"notBefore", "notAfter", "renewalTime", "lastFailureTime"} {
		value, _, _ := unstructured.NestedString(u.Object, "status", field)
		at, err := time.Parse(time.RFC3339, value)
		if err != nil || at.IsZero() {
			return nil
		}
		times[field] = at
	}
	start, expiry, due, failed := times["notBefore"], times["notAfter"], times["renewalTime"], times["lastFailureTime"]
	// A spec-triggered reissue before renewal is due is not a failed renewal.
	if due.Before(start) || !due.Before(expiry) || failed.Before(due) || failed.After(now) {
		return nil
	}
	attemptLabel := "attempt"
	if attempts != 1 {
		attemptLabel = "attempts"
	}
	severity := SeverityWarning
	validity := fmt.Sprintf("The recorded certificate expires in %s (%s); cert-manager reports Ready.", timeutil.FormatAgeShort(expiry.Sub(now)), expiry.UTC().Format(time.RFC3339))
	if !now.Before(expiry) {
		severity = SeverityCritical
		validity = fmt.Sprintf("The recorded certificate expired at %s despite cert-manager still reporting Ready. Check the current certificate and serving endpoint.", expiry.UTC().Format(time.RFC3339))
	}
	message := fmt.Sprintf("Certificate renewal failed (%d consecutive failed issuance %s; last failure %s ago, %s). %s", attempts, attemptLabel, timeutil.FormatAgeShort(now.Sub(failed)), failed.UTC().Format(time.RFC3339), validity)
	var why issuanceExplanation
	if chain != nil {
		why, _ = chain.explain(u)
	}
	if issuing == "True" {
		message += " A retry is in progress; renewal has not yet succeeded."
	} else if detail := quoteReport(issuingMessage); detail != "" && why.Message == "" {
		message += " Controller report: " + detail
	}
	if why.Message != "" {
		message += " " + why.Message
	}
	// The latest failure moves on retries; it is not the start of this episode.
	issue := newConditionIssue(gvr, "Certificate", u.GetNamespace(), u.GetName(), severity,
		ReasonCertificateRenewalFailed, message, time.Time{}, false, "", u.GetCreationTimestamp().Time)
	issue.Action = "Inspect this Certificate's conditions and events, its current CertificateRequest, and its issuer. Resolve the reported issuance error and confirm a successful renewal."
	if why.Message != "" {
		issue.Action = why.Action
		linkIssuanceAttempt(&issue, why)
	}
	return []Issue{issue}
}
