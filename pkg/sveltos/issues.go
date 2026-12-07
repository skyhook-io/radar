package sveltos

import (
	"fmt"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// ClusterNotReadyGrace suppresses brief SveltosCluster startup flaps when
	// status.ready is false without a Down connection or failureMessage.
	ClusterNotReadyGrace = 60 * time.Second
	// DriftDetectedGrace gives Sveltos a reconcile window to self-heal detected
	// drift before raising SveltosDriftDetected.
	DriftDetectedGrace = 5 * time.Minute
	// TargetBlockedGrace avoids noise during normal ordered dependency startup
	// waves when no dependency is known to be failing or conflicting.
	TargetBlockedGrace = 5 * time.Minute
)

// DependencyBlockers returns the subset of dependsOn profile names mentioned in
// a ClusterSummary's status.dependencies text, or all of dependsOn when no
// individual name appears.
func DependencyBlockers(dependencies string, dependsOn []string) []string {
	return dependencyBlockers(meaningfulDependencies(dependencies), dependsOn)
}

// SummaryHasBlockedFeature reports whether summary is active (not deleting or
// paused) and has at least one feature in the Blocked display state.
func SummaryHasBlockedFeature(summary *unstructured.Unstructured) bool {
	if summary == nil || summary.GetDeletionTimestamp() != nil || IsPaused(summary) {
		return false
	}
	specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
	dryRun := nestedString(specCopy, "syncMode") == "DryRun"
	for _, item := range nestedSlice(summary.Object, "status", "featureSummaries") {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if EffectiveFeatureState(fm, dryRun).DisplayStatus == "Blocked" {
			return true
		}
	}
	return false
}

// SummaryBlockedTransitionTime returns the timestamp Sveltos recorded for
// entering the blocked state (from status.conditions or blocked feature status
// transition times). It intentionally never falls back to creationTimestamp so
// a newly added dependency on an old ClusterSummary gets a fresh grace window.
func SummaryBlockedTransitionTime(summary *unstructured.Unstructured) (time.Time, bool) {
	if summary == nil {
		return time.Time{}, false
	}
	var latest time.Time
	consider := func(ts time.Time) {
		if !ts.IsZero() && ts.After(latest) {
			latest = ts
		}
	}
	for _, raw := range nestedSlice(summary.Object, "status", "conditions") {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		condType := strings.ToLower(nestedString(cm, "type"))
		condStatus := nestedString(cm, "status")
		reason := strings.ToLower(nestedString(cm, "reason"))
		msg := strings.ToLower(nestedString(cm, "message"))
		isBlockedCond := strings.Contains(reason, "blocked") ||
			strings.Contains(reason, "dependenc") ||
			(strings.Contains(condType, "dependenc") && condStatus == "False") ||
			(condStatus == "False" && (strings.Contains(msg, "blocked") || strings.Contains(msg, "dependenc")))
		if !isBlockedCond {
			continue
		}
		if ts, ok := parseTimestamp(nestedString(cm, "lastTransitionTime")); ok {
			consider(ts)
		}
	}
	specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec")
	dryRun := nestedString(specCopy, "syncMode") == "DryRun"
	for _, raw := range nestedSlice(summary.Object, "status", "featureSummaries") {
		fm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if EffectiveFeatureState(fm, dryRun).DisplayStatus != "Blocked" {
			continue
		}
		if ts, ok := parseTimestamp(firstNonEmpty(nestedString(fm, "lastTransitionTime"), nestedString(fm, "transitionTime"))); ok {
			consider(ts)
		}
	}
	if latest.IsZero() {
		return time.Time{}, false
	}
	return latest, true
}

// TargetBlockedInput feeds EvaluateTargetBlocked.
type TargetBlockedInput struct {
	Summary            *unstructured.Unstructured
	DependencyProfiles []*unstructured.Unstructured
	TargetSummaries    []*unstructured.Unstructured
	TargetReports      []*unstructured.Unstructured
	TargetSummariesOK  bool
	// ObservedSince is Radar's first observation of this summary in the Blocked
	// state, used only when Sveltos recorded no blocked transition timestamp.
	ObservedSince time.Time
	Now           time.Time
	Redact        func(string) string
}

// BlockedEvaluation is the pure pkg/sveltos verdict for SveltosTargetBlocked.
type BlockedEvaluation struct {
	Blocked          bool
	Onset            time.Time
	OnsetFromSveltos bool
	PastGrace        bool
	DependenciesText string
	Blockers         []string
	FailingDepKind   string
	FailingDepNS     string
	FailingDepName   string
	FailingDepState  TargetState
	SubjectMessage   string
	FullMessage      string
}

// EvaluateTargetBlocked evaluates whether a ClusterSummary is blocked, its
// blocked-state onset and grace eligibility, and whether any dependency from
// the summary's embedded spec.clusterProfileSpec.dependsOn is currently failing
// or in conflict on that cluster.
func EvaluateTargetBlocked(in TargetBlockedInput) BlockedEvaluation {
	sum := in.Summary
	if !SummaryHasBlockedFeature(sum) {
		return BlockedEvaluation{}
	}

	onset, fromSveltos := SummaryBlockedTransitionTime(sum)
	if !fromSveltos {
		onset = in.ObservedSince
	}
	pastGrace := !onset.IsZero() && !in.Now.IsZero() && in.Now.Sub(onset) >= TargetBlockedGrace

	rawDeps := strings.TrimSpace(nestedString(sum.Object, "status", "dependencies"))
	depsText := clipDiagnostic(in.Redact, meaningfulDependencies(rawDeps), MaxDiagnosticBytes)
	subject := summarySubject(sum)
	subjectMsg := subject + ": delivery is blocked waiting on dependencies."
	if depsText != "" {
		subjectMsg = fmt.Sprintf("%s: delivery is blocked. %s", subject, depsText)
	}
	if in.Redact != nil {
		subjectMsg = in.Redact(subjectMsg)
	}

	// Blocker attribution uses the summary's embedded dependency list (what
	// Sveltos itself checks), never the current profile's spec.dependsOn.
	embeddedDeps := nestedStringSlice(sum.Object, "spec", "clusterProfileSpec", "dependsOn")
	blockers := dependencyBlockers(meaningfulDependencies(rawDeps), embeddedDeps)

	ev := BlockedEvaluation{
		Blocked:          true,
		Onset:            onset,
		OnsetFromSveltos: fromSveltos,
		PastGrace:        pastGrace,
		DependenciesText: depsText,
		Blockers:         blockers,
		SubjectMessage:   subjectMsg,
	}

	if len(blockers) > 0 && in.TargetSummariesOK {
		targetRef, hasTarget := SummaryTarget(sum)
		ownerKind, ownerNS, _, _, hasOwner := SummaryOwner(sum)
		if hasTarget && hasOwner {
			nsScope := ScopeRead{
				Covers: func(ns string) bool { return ns == sum.GetNamespace() },
			}
			targetKey := targetRef.Key()
			for _, bName := range blockers {
				var depProf *unstructured.Unstructured
				for _, c := range in.DependencyProfiles {
					if c != nil && c.GetKind() == ownerKind && c.GetNamespace() == ownerNS && c.GetName() == bName {
						depProf = c
						break
					}
				}
				if depProf == nil {
					continue
				}
				depDel := ReadDeliveryWithOptions(depProf, in.TargetSummaries, nsScope, DeliveryOptions{
					Reports: in.TargetReports,
				})
				for _, td := range depDel.Targets {
					if td.Detail.Ref.Key() == targetKey {
						st := td.Detail.State
						if st == StateFailed || st == StateConflict || st == StateWouldConflict {
							ev.FailingDepKind = ownerKind
							ev.FailingDepNS = ownerNS
							ev.FailingDepName = bName
							ev.FailingDepState = st
							depLabel := ownerKind + " " + bName
							if ownerNS != "" {
								depLabel = ownerKind + " " + ownerNS + "/" + bName
							}
							fullMsg := fmt.Sprintf("%s: delivery is blocked because dependency %s is %s.", subject, depLabel, st)
							if in.Redact != nil {
								fullMsg = in.Redact(fullMsg)
							}
							ev.FullMessage = fullMsg
						}
						break
					}
				}
				if ev.FailingDepName != "" {
					break
				}
			}
		}
	}

	return ev
}

// ObjectFinding is one live operational issue derived from a single Sveltos
// object without cross-object joins.
type ObjectFinding struct {
	Reason      string
	Message     string
	Fingerprint string
}

// IsIssueKind reports whether (group, kind) is handled by Sveltos issue
// detection instead of generic CRD condition walking.
func IsIssueKind(group, kind string) bool {
	return (group == ConfigGroup && (kind == "ClusterSummary" || kind == "ClusterProfile" || kind == "Profile")) ||
		(group == ClusterGroup && kind == "SveltosCluster")
}

// SummarySyncMode returns the syncMode recorded on a ClusterSummary's embedded
// clusterProfileSpec snapshot.
func SummarySyncMode(summary *unstructured.Unstructured) string {
	if summary == nil {
		return ""
	}
	return nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode")
}

// SummaryOwner returns the owning ClusterProfile or Profile reference recorded
// in a ClusterSummary's ownerReferences. A namespaced Profile lives in the
// ClusterSummary's own namespace.
func SummaryOwner(summary *unstructured.Unstructured) (kind, namespace, name, uid string, ok bool) {
	if summary == nil {
		return "", "", "", "", false
	}
	for _, owner := range summary.GetOwnerReferences() {
		if resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup {
			continue
		}
		switch owner.Kind {
		case "ClusterProfile":
			return "ClusterProfile", "", owner.Name, string(owner.UID), owner.Name != ""
		case "Profile":
			return "Profile", summary.GetNamespace(), owner.Name, string(owner.UID), owner.Name != ""
		}
	}
	return "", "", "", "", false
}

// EvaluateObjectIssues derives single-object operational findings for
// SveltosCluster, ClusterSummary, ClusterProfile, and Profile objects.
func EvaluateObjectIssues(u *unstructured.Unstructured, now time.Time) []ObjectFinding {
	return EvaluateObjectIssuesRedacted(u, now, nil)
}

// EvaluateObjectIssuesRedacted behaves like EvaluateObjectIssues and runs
// redact over free-text diagnostic fields before clipping.
func EvaluateObjectIssuesRedacted(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	if u == nil {
		return nil
	}
	group := resourceid.GroupFromAPIVersion(u.GetAPIVersion())
	kind := u.GetKind()
	switch {
	case group == ClusterGroup && kind == "SveltosCluster":
		return evaluateClusterIssues(u, now, redact)
	case group == ConfigGroup && kind == "ClusterSummary":
		return evaluateSummaryIssues(u, now, redact)
	case group == ConfigGroup && (kind == "ClusterProfile" || kind == "Profile"):
		return evaluateProfileIssues(u, redact)
	default:
		return nil
	}
}

func evaluateClusterIssues(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	c := describeCluster(u, redact)
	switch {
	case c.ConnectionStatus == "Down":
		message := fmt.Sprintf("Sveltos can't reach cluster %s/%s, so it can't deliver or update profiles there.", u.GetNamespace(), u.GetName())
		if c.FailureMessage != "" {
			message += " " + c.FailureMessage
		}
		return []ObjectFinding{{Reason: "SveltosConnectionDown", Message: message}}
	case c.FailureMessage != "":
		return []ObjectFinding{{
			Reason:  "SveltosClusterFailure",
			Message: fmt.Sprintf("Sveltos cluster %s/%s: %s", u.GetNamespace(), u.GetName(), c.FailureMessage),
		}}
	case c.Ready != nil && !*c.Ready:
		created := u.GetCreationTimestamp().Time
		if !created.IsZero() && now.Sub(created) < ClusterNotReadyGrace {
			return nil
		}
		return []ObjectFinding{{
			Reason:  "SveltosClusterNotReady",
			Message: fmt.Sprintf("Sveltos cluster %s/%s is not ready.", u.GetNamespace(), u.GetName()),
		}}
	default:
		return nil
	}
}

func evaluateSummaryIssues(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	var out []ObjectFinding
	subject := summarySubject(u)

	summaryFailure := clipDiagnostic(redact, nestedString(u.Object, "status", "failureMessage"), MaxDiagnosticBytes)
	if summaryFailure != "" {
		out = append(out, ObjectFinding{
			Reason:  "SveltosSummaryFailure",
			Message: subject + ": reconciliation failed. " + summaryFailure,
		})
	}

	specCopy := nestedMap(u.Object, "spec", "clusterProfileSpec")
	dryRun := nestedString(specCopy, "syncMode") == "DryRun"
	effective, featureDetails := evaluateFeatures(specCopy, u, dryRun, redact)
	helmDetails, conflicts := evaluateHelmReleases(u, effective, dryRun, redact)

	helmFeatureEmitted := false
	for _, ef := range effective {
		if !ef.Failing {
			continue
		}
		id := ef.FeatureID
		if id == "" {
			id = "Feature"
		}
		if id == "Helm" && helmConflictExplainsFailure(ef.FailureMessage, conflicts) {
			continue
		}
		message := fmt.Sprintf("%s: %s delivery failed.", subject, id)
		if ef.NonRetriable {
			message = fmt.Sprintf("%s: %s delivery failed and Sveltos will not retry it.", subject, id)
		}
		if detail := clipDiagnostic(redact, ef.FailureMessage, MaxDiagnosticBytes); detail != "" {
			message += " " + detail
		}
		if id == "Helm" {
			helmFeatureEmitted = true
		}
		out = append(out, ObjectFinding{
			Reason:      "SveltosFeatureFailed",
			Message:     message,
			Fingerprint: id,
		})
	}

	for _, fd := range featureDetails {
		if fd.Drift == nil || fd.Drift.Reconciled {
			continue
		}
		detectedAt, ok := parseTimestamp(fd.Drift.LastDetected)
		if !ok || now.IsZero() || now.Sub(detectedAt) < DriftDetectedGrace {
			continue
		}
		id := fd.FeatureID
		if id == "" {
			id = "Feature"
		}
		msg := fmt.Sprintf("%s: %s drift detected at %s has not been reconciled.", subject, id, fd.Drift.LastDetected)
		if len(fd.Drift.Latest) > 0 {
			names := make([]string, 0, min(3, len(fd.Drift.Latest)))
			for i, ref := range fd.Drift.Latest {
				if i >= 3 {
					break
				}
				if ref.Namespace != "" {
					names = append(names, fmt.Sprintf("%s %s/%s", ref.Kind, ref.Namespace, ref.Name))
				} else {
					names = append(names, fmt.Sprintf("%s %s", ref.Kind, ref.Name))
				}
			}
			msg += " Drifted: " + strings.Join(names, ", ")
			if len(fd.Drift.Latest) > 3 || fd.Drift.Truncated {
				msg += " and more"
			}
			msg += "."
		}
		out = append(out, ObjectFinding{
			Reason:      "SveltosDriftDetected",
			Message:     clipDiagnostic(redact, msg, MaxDiagnosticBytes),
			Fingerprint: "drift/" + id,
		})
	}

	for _, rel := range helmDetails {
		display := helmReleaseRef(rel.ReleaseNamespace, rel.ReleaseName)
		if rel.RawStatus == "Conflict" {
			reason := "SveltosHelmConflict"
			message := fmt.Sprintf("%s: another profile manages Helm release %s, so this one can't.", subject, display)
			if dryRun {
				reason = "SveltosHelmWouldConflict"
				message = fmt.Sprintf("%s: Helm release %s would conflict with another profile if applied.", subject, display)
			}
			if rel.ConflictMessage != "" {
				message += " " + rel.ConflictMessage
			}
			out = append(out, ObjectFinding{
				Reason:      reason,
				Message:     message,
				Fingerprint: rel.ReleaseNamespace + "/" + rel.ReleaseName,
			})
		}
		if rel.FailureMessage != "" && !(helmFeatureEmitted && rel.RepeatsFeatureFailure) {
			out = append(out, ObjectFinding{
				Reason:      "SveltosReleaseFailed",
				Message:     fmt.Sprintf("%s: Helm release %s failed. %s", subject, display, rel.FailureMessage),
				Fingerprint: "release/" + display,
			})
		}
	}
	return out
}

func evaluateProfileIssues(u *unstructured.Unstructured, redact func(string) string) []ObjectFinding {
	d := readDeliveryIndexed(u, nil, nil, ScopeRead{}, nil, redact)
	profileLabel := "ClusterProfile " + u.GetName()
	if u.GetKind() == "Profile" {
		profileLabel = "Profile " + u.GetNamespace() + "/" + u.GetName()
	}
	var out []ObjectFinding
	for _, td := range d.Targets {
		if td.Detail.ProfileFailure == "" {
			continue
		}
		ref := td.Detail.Ref
		targetLabel := ref.Name
		if ref.Namespace != "" {
			targetLabel = ref.Namespace + "/" + ref.Name
		}
		out = append(out, ObjectFinding{
			Reason:      "SveltosProfileFailedTarget",
			Message:     fmt.Sprintf("%s failed to reconcile target %s: %s", profileLabel, targetLabel, td.Detail.ProfileFailure),
			Fingerprint: fmt.Sprintf("%s/%s/%s", ref.Group, ref.Kind, targetLabel),
		})
	}
	return out
}

// EvaluateSummaryPlanIssues derives dry-run plan conflict findings
// (SveltosWouldConflict) for a dry-run ClusterSummary from its matching
// ClusterReport. Both the owning profile's current spec.syncMode and the
// summary's recorded syncMode must be DryRun, and the report must be current
// against profile. Only report structure (action, kind, namespace, name) is
// inspected; diffs and messages are ignored.
func EvaluateSummaryPlanIssues(profile, summary *unstructured.Unstructured, reports []*unstructured.Unstructured) []ObjectFinding {
	return EvaluateSummaryPlanIssuesIndexed(profile, summary, IndexReports(reports))
}

// PlanConflictApplicable reports whether a ClusterReport could yield a
// would-conflict finding for summary: both the owning profile's current spec and
// the summary are dry run and the summary reflects that spec. Callers use it to
// skip report reads that cannot change the answer.
func PlanConflictApplicable(profile, summary *unstructured.Unstructured) bool {
	if profile == nil || summary == nil {
		return false
	}
	if nestedString(profile.Object, "spec", "syncMode") != "DryRun" || SummarySyncMode(summary) != "DryRun" {
		return false
	}
	return !planSpecMismatch(profile, summary)
}

// EvaluateSummaryPlanIssuesIndexed is EvaluateSummaryPlanIssues using a
// prebuilt ReportIndex so callers scanning many summaries in a namespace index
// its ClusterReports once.
func EvaluateSummaryPlanIssuesIndexed(profile, summary *unstructured.Unstructured, reports *ReportIndex) []ObjectFinding {
	if profile == nil || summary == nil || summary.GetDeletionTimestamp() != nil || reports == nil {
		return nil
	}
	if nestedString(profile.Object, "spec", "syncMode") != "DryRun" || SummarySyncMode(summary) != "DryRun" {
		return nil
	}
	ownerKind, ownerNS, _, ownerUID, hasOwner := SummaryOwner(summary)
	targetRef, hasTarget := SummaryTarget(summary)
	if !hasOwner || ownerUID == "" || !hasTarget {
		return nil
	}
	if string(profile.GetUID()) != ownerUID || profile.GetKind() != ownerKind {
		return nil
	}
	if ownerKind == "Profile" && profile.GetNamespace() != ownerNS {
		return nil
	}
	ownedReports := reports.byOwner[ownerUID]
	rep := reportForTarget(profile, ownedReports, targetRef.Key(), targetRef, summary)
	if rep == nil || planSpecMismatch(profile, summary) {
		return nil
	}
	planConflicts := extractPlanConflicts(rep)
	if len(planConflicts) == 0 {
		return nil
	}
	// Skip Helm release report conflicts already reported via ClusterSummary helmReleaseSummaries.
	helmConflicts := make(map[string]bool)
	for _, raw := range nestedSlice(summary.Object, "status", "helmReleaseSummaries") {
		m, ok := raw.(map[string]any)
		if !ok || nestedString(m, "status") != "Conflict" {
			continue
		}
		helmConflicts[nestedString(m, "releaseNamespace")+"/"+nestedString(m, "releaseName")] = true
	}
	var filtered []planConflict
	for _, c := range planConflicts {
		if c.IsHelmRelease && helmConflicts[c.Namespace+"/"+c.Name] {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) == 0 {
		return nil
	}
	return []ObjectFinding{{
		Reason:  "SveltosWouldConflict",
		Message: fmt.Sprintf("%s: %s if applied.", summarySubject(summary), formatPlanConflictReason(filtered)),
	}}
}

func summarySubject(u *unstructured.Unstructured) string {
	profile := "Sveltos profile"
	if kind, ns, name, _, ok := SummaryOwner(u); ok {
		switch kind {
		case "ClusterProfile":
			profile = "ClusterProfile " + name
		case "Profile":
			profile = "Profile " + ns + "/" + name
		}
	}
	ref, ok := SummaryTarget(u)
	if !ok || ref.Name == "" {
		return profile
	}
	if ref.Namespace == "" {
		return profile + " on " + ref.Name
	}
	return profile + " on " + ref.Namespace + "/" + ref.Name
}

func helmReleaseRef(namespace, name string) string {
	if strings.TrimSpace(namespace) == "" {
		return name
	}
	return namespace + "/" + name
}
