package issues

import (
	"fmt"
	"slices"
	"strings"
	"time"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	sveltosFeatureCriticalRetries = 3
	maxSveltosInlineClusters      = 5
	factSveltosAffectedClusters   = "sveltos_affected_clusters"
)

func isSveltosIssueKind(group, kind string) bool {
	return sveltos.IsIssueKind(group, kind)
}

func sveltosSuppressesGenericConditions(group, kind string) bool {
	return (group == sveltos.ConfigGroup && kind == "ClusterSummary") ||
		(group == sveltos.ClusterGroup && kind == "SveltosCluster")
}

func detectSveltosIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	return detectSveltosIssuesAt(gvr, kind, u, time.Now())
}

func detectSveltosIssuesWithAccess(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, canReadRelated func(Ref) bool) []Issue {
	return detectSveltosIssuesAtWithAccess(gvr, kind, u, time.Now(), canReadRelated)
}

func sveltosSummaryOwner(u *unstructured.Unstructured) Ref {
	ownerKind, ownerNS, ownerName, _, ok := sveltos.SummaryOwner(u)
	if !ok {
		return Ref{}
	}
	return Ref{
		Group:     sveltos.ConfigGroup,
		Kind:      ownerKind,
		Namespace: ownerNS,
		Name:      ownerName,
	}
}

func sveltosSummaryTargetRef(u *unstructured.Unstructured) (Ref, bool) {
	targetRef, ok := sveltos.SummaryTarget(u)
	if !ok || targetRef.Name == "" {
		return Ref{}, false
	}
	return Ref{
		Group:     targetRef.Group,
		Kind:      targetRef.Kind,
		Namespace: targetRef.Namespace,
		Name:      targetRef.Name,
	}, true
}

func sveltosFeatureSeverity(u *unstructured.Unstructured, featureID string) Severity {
	if u == nil {
		return SeverityCritical
	}
	dryRun := sveltos.SummarySyncMode(u) == "DryRun"
	rawFeatures, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	for _, item := range rawFeatures {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ef := sveltos.EffectiveFeatureState(fm, dryRun)
		id := ef.FeatureID
		if id == "" {
			id = "Feature"
		}
		if id != featureID {
			continue
		}
		if ef.Retrying && ef.ConsecutiveFailures < sveltosFeatureCriticalRetries {
			return SeverityWarning
		}
		return SeverityCritical
	}
	return SeverityCritical
}

func sveltosFindingSeverity(u *unstructured.Unstructured, reason, fingerprint string) Severity {
	switch reason {
	case "SveltosConnectionDown", "SveltosSummaryFailure", "SveltosReleaseFailed", "SveltosProfileFailedTarget":
		return SeverityCritical
	case "SveltosFeatureFailed":
		return sveltosFeatureSeverity(u, fingerprint)
	default:
		return SeverityWarning
	}
}

func sveltosCauseAndAction(reason string) (cause, action string) {
	switch reason {
	case "SveltosConnectionDown":
		return "Sveltos cannot reach this managed cluster's API server, so profile deliveries and updates to it cannot run.",
			"Check the cluster's kubeconfig Secret, network connectivity, and API server health; if pull mode is enabled, check the Sveltos agent on the managed cluster."
	case "SveltosClusterFailure":
		return "Sveltos reported an error reconciling this managed cluster registration.",
			"Inspect the SveltosCluster failure message and sveltoscluster-manager logs, then fix the registration or credential error."
	case "SveltosClusterNotReady":
		return "Sveltos has not marked this managed cluster ready, so profiles may not be delivered to it.",
			"Check the SveltosCluster status and kubeconfig Secret, and confirm the target cluster's API server is reachable."
	case "SveltosSummaryFailure":
		return "Sveltos failed to reconcile the ClusterSummary for this target cluster.",
			"Open the profile's target details to inspect the ClusterSummary failure message and addon-controller logs, then fix the profile configuration or target error."
	case "SveltosFeatureFailed":
		return "Sveltos failed to deliver a configured feature (Helm chart, policy resource, or Kustomization) to the target cluster.",
			"Open the profile's target details to read the feature failure message, then fix the failing chart, manifest, template, or target cluster permissions."
	case "SveltosReleaseFailed":
		return "A Helm release managed by this Sveltos profile failed to install or upgrade on the target cluster.",
			"Open the profile's target details to check the Helm release error, chart values, and target cluster events, then fix the release configuration."
	case "SveltosHelmConflict":
		return "Another Sveltos profile already manages this Helm release on the target cluster, so this profile cannot take ownership of it.",
			"Remove the duplicate Helm chart from one of the conflicting profiles, or adjust cluster selectors so only one profile targets this cluster."
	case "SveltosDriftDetected":
		return "Resources deployed by this Sveltos profile were modified on the target cluster and have not yet been reconciled back to desired state.",
			"Open the profile's target details to see which resources drifted, check whether another controller or manual edit is reverting them, and verify Sveltos can reconcile."
	case "SveltosProfileFailedTarget":
		return "Sveltos failed to create or update the ClusterSummary for one or more matched target clusters.",
			"Inspect the profile's target failure message and addon-controller logs, then check cluster selectors, referenced ConfigMaps/Secrets, and RBAC."
	default:
		return "", ""
	}
}

func newSveltosIssue(gvr schema.GroupVersionResource, kind, namespace, name string, owner Ref, severity Severity, reason, message string, transitionAt time.Time, transitionKnown bool, fingerprint string, createdAt time.Time, affected []Ref) Issue {
	iss := newConditionIssue(gvr, kind, namespace, name, severity, reason, message, transitionAt, transitionKnown, fingerprint, createdAt)
	iss.Source = SourceProblem
	iss.Owner = owner
	iss.Cause, iss.Action = sveltosCauseAndAction(reason)
	if len(affected) > 0 {
		iss.AffectedRefs = slices.Clone(affected)
		sortRefs(iss.AffectedRefs)
	}
	classifyIssue(&iss)
	enrichIdentity(&iss)
	return iss
}

func detectSveltosIssuesAt(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) []Issue {
	return detectSveltosIssuesAtWithAccess(gvr, kind, u, now, nil)
}

func detectSveltosIssuesAtWithAccess(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time, canReadRelated func(Ref) bool) []Issue {
	if u == nil || !sveltos.IsIssueKind(gvr.Group, kind) {
		return nil
	}
	if kind == "ClusterSummary" && u.GetDeletionTimestamp() != nil {
		return nil
	}
	findings := sveltos.EvaluateObjectIssuesRedacted(u, now, aicontext.RedactSecrets)
	if len(findings) == 0 {
		return nil
	}
	created := u.GetCreationTimestamp().Time
	if kind == "ClusterProfile" || kind == "Profile" {
		return detectSveltosProfileFindings(gvr, kind, u, findings, created, canReadRelated)
	}

	var owner Ref
	var affected []Ref
	if kind == "ClusterSummary" {
		owner = sveltosSummaryOwner(u)
		if targetRef, ok := sveltosSummaryTargetRef(u); ok {
			affected = []Ref{targetRef}
		}
	}

	out := make([]Issue, 0, len(findings))
	for _, f := range findings {
		if f.Reason == "SveltosHelmWouldConflict" || f.Reason == "SveltosWouldConflict" {
			continue
		}
		sev := sveltosFindingSeverity(u, f.Reason, f.Fingerprint)
		iss := newSveltosIssue(gvr, kind, u.GetNamespace(), u.GetName(), owner, sev,
			f.Reason, f.Message, time.Time{}, false, "", created, affected)
		if len(affected) > 0 {
			iss.DiagnosticContext = &issuesapi.DiagnosticContext{
				Role:  issuesapi.DiagnosticRoleContext,
				Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factSveltosAffectedClusters, "Target cluster affected by this profile issue.", affected)},
			}
		}
		out = append(out, iss)
	}
	return out
}

func detectSveltosProfileFindings(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, findings []sveltos.ObjectFinding, created time.Time, canReadRelated func(Ref) bool) []Issue {
	var failedTargets []sveltos.ObjectFinding
	var out []Issue
	for _, f := range findings {
		if f.Reason == "SveltosHelmWouldConflict" || f.Reason == "SveltosWouldConflict" {
			continue
		}
		if f.Reason == "SveltosProfileFailedTarget" {
			failedTargets = append(failedTargets, f)
			continue
		}
		sev := sveltosFindingSeverity(u, f.Reason, f.Fingerprint)
		out = append(out, newSveltosIssue(gvr, kind, u.GetNamespace(), u.GetName(), Ref{}, sev,
			f.Reason, f.Message, time.Time{}, false, "", created, nil))
	}
	if len(failedTargets) == 0 {
		return out
	}

	type authorizedFailedTarget struct {
		ref     Ref
		label   string
		failure string
	}
	d := sveltos.ReadDeliveryWithOptions(u, nil, sveltos.ScopeRead{}, sveltos.DeliveryOptions{})
	var authorized []authorizedFailedTarget
	for _, td := range d.Targets {
		if td.Detail.ProfileFailure == "" {
			continue
		}
		ref := Ref{
			Group:     td.Detail.Ref.Group,
			Kind:      td.Detail.Ref.Kind,
			Namespace: td.Detail.Ref.Namespace,
			Name:      td.Detail.Ref.Name,
		}
		if canReadRelated != nil && !canReadRelated(ref) {
			continue
		}
		authorized = append(authorized, authorizedFailedTarget{
			ref:     ref,
			label:   formatSveltosClusterLabel(ref),
			failure: aicontext.RedactSecrets(td.Detail.ProfileFailure),
		})
	}
	if len(authorized) == 0 {
		return out
	}
	slices.SortFunc(authorized, func(a, b authorizedFailedTarget) int {
		if c := strings.Compare(a.ref.Namespace, b.ref.Namespace); c != 0 {
			return c
		}
		if c := strings.Compare(a.ref.Name, b.ref.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ref.Kind, b.ref.Kind)
	})

	targetRefs := make([]Ref, 0, len(authorized))
	targetNames := make([]string, 0, len(authorized))
	for _, item := range authorized {
		targetRefs = append(targetRefs, item.ref)
		targetNames = append(targetNames, item.label)
	}
	sortRefs(targetRefs)
	firstFailure := authorized[0].failure

	profileLabel := sveltosProfileLabel(kind, u.GetNamespace(), u.GetName())
	var msg string
	if len(authorized) == 1 {
		msg = fmt.Sprintf("%s failed to reconcile target %s: %s", profileLabel, authorized[0].label, firstFailure)
	} else {
		msg = fmt.Sprintf("%s failed to reconcile %d targets (%s): %s",
			profileLabel, len(targetNames), formatBoundedClusterNames(targetNames, maxSveltosInlineClusters), firstFailure)
	}

	iss := newSveltosIssue(gvr, kind, u.GetNamespace(), u.GetName(), Ref{}, SeverityCritical,
		"SveltosProfileFailedTarget", msg, time.Time{}, false, "", created, targetRefs)
	if len(targetRefs) > 0 {
		factMsg := "Target cluster affected by this profile issue."
		if len(targetRefs) > 1 {
			factMsg = fmt.Sprintf("Target clusters affected by this profile issue (%d total).", len(targetRefs))
		}
		iss.DiagnosticContext = &issuesapi.DiagnosticContext{
			Role:  issuesapi.DiagnosticRoleContext,
			Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factSveltosAffectedClusters, factMsg, targetRefs)},
		}
	}
	out = append(out, iss)
	return out
}

func foldSveltosGroupedIssue(g *Issue, members []Issue) {
	if g.Group != sveltos.ConfigGroup || (g.Kind != "ClusterProfile" && g.Kind != "Profile") {
		return
	}
	var targetRefs []Ref
	seen := make(map[Ref]bool)
	for _, m := range members {
		for _, ref := range m.AffectedRefs {
			if !seen[ref] {
				seen[ref] = true
				targetRefs = append(targetRefs, ref)
			}
		}
	}
	sortRefs(targetRefs)
	if len(targetRefs) > 0 {
		g.AffectedRefs = targetRefs
		factMsg := "Target cluster affected by this profile issue."
		if len(targetRefs) > 1 {
			factMsg = fmt.Sprintf("Target clusters affected by this profile issue (%d total).", len(targetRefs))
		}
		if g.DiagnosticContext == nil {
			g.DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext}
		}
		g.DiagnosticContext = withFact(g.DiagnosticContext, affectedRefsFact(factSveltosAffectedClusters, factMsg, targetRefs))
	}
	if g.Count < 2 {
		return
	}
	var names []string
	if len(targetRefs) > 0 {
		names = make([]string, 0, len(targetRefs))
		for _, ref := range targetRefs {
			names = append(names, formatSveltosClusterLabel(ref))
		}
	} else {
		seenNames := make(map[string]bool)
		for _, m := range members {
			if m.Kind != "ClusterSummary" {
				continue
			}
			label := m.Name
			if m.Namespace != "" {
				label = m.Namespace + "/" + m.Name
			}
			if !seenNames[label] {
				seenNames[label] = true
				names = append(names, label)
			}
		}
		slices.Sort(names)
	}
	if len(names) == 0 {
		return
	}
	g.Message = formatSveltosMultiClusterMessage(g.Kind, g.Namespace, g.Name, names, g.Message)
}

func sveltosProfileLabel(kind, namespace, name string) string {
	if kind == "Profile" && namespace != "" {
		return "Profile " + namespace + "/" + name
	}
	return kind + " " + name
}

func formatSveltosClusterLabel(ref Ref) string {
	if ref.Namespace != "" {
		return ref.Namespace + "/" + ref.Name
	}
	return ref.Name
}

func formatBoundedClusterNames(names []string, limit int) string {
	if len(names) <= limit {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(names[:limit], ", "), len(names)-limit)
}

func formatSveltosMultiClusterMessage(kind, namespace, name string, clusters []string, repMessage string) string {
	profileLabel := sveltosProfileLabel(kind, namespace, name)
	detail := repMessage
	prefix := profileLabel + " on "
	if strings.HasPrefix(repMessage, prefix) {
		if _, after, ok := strings.Cut(repMessage[len(prefix):], ": "); ok {
			detail = after
		}
	}
	return fmt.Sprintf("%s on %d clusters (%s): %s",
		profileLabel, len(clusters), formatBoundedClusterNames(clusters, maxSveltosInlineClusters), detail)
}
