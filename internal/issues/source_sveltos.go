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
	factSveltosConflictOwner      = "sveltos_conflict_owner"
)

func sveltosSuppressesGenericConditions(group, kind string) bool {
	return (group == sveltos.ConfigGroup && kind == "ClusterSummary") ||
		(group == sveltos.ClusterGroup && kind == "SveltosCluster")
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

func sveltosFindingSeverity(f sveltos.ObjectFinding, dryRun bool) Severity {
	switch f.Reason {
	case "SveltosConnectionDown", "SveltosSummaryFailure", "SveltosReleaseFailed", "SveltosProfileFailedTarget", "SveltosHelmConflict":
		return SeverityCritical
	case "SveltosResourceConflict":
		if dryRun {
			return SeverityWarning
		}
		return SeverityCritical
	case "SveltosFeatureFailed":
		if f.Retrying && f.ConsecutiveFailures < sveltosFeatureCriticalRetries {
			return SeverityWarning
		}
		return SeverityCritical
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
	case "SveltosResourceConflict":
		return "Another Sveltos profile already manages this resource on the target cluster.",
			"Remove the resource from one profile, narrow the profiles’ target selectors, or set their tiers to make the intended owner take precedence."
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

func newSveltosIssue(gvr schema.GroupVersionResource, kind, namespace, name string, owner Ref, severity Severity, reason, message string, createdAt time.Time, affected []Ref) Issue {
	iss := newConditionIssue(gvr, kind, namespace, name, severity, reason, message, time.Time{}, false, "", createdAt)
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

func detectSveltosIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time, canReadRelated func(Ref) bool, summaries []*unstructured.Unstructured) []Issue {
	if u == nil || !sveltos.IsIssueKind(gvr.Group, kind) {
		return nil
	}
	findings := sveltos.EvaluateObjectIssuesRedacted(u, now, aicontext.RedactSecrets)
	if kind == "ClusterSummary" && u.GetDeletionTimestamp() != nil {
		findings = slices.DeleteFunc(findings, func(f sveltos.ObjectFinding) bool {
			return f.Reason != "SveltosSummaryFailure" || !sveltos.BlocksDeletion(f.Message)
		})
	}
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
		if targetRef, ok := sveltosSummaryTargetRef(u); ok && (canReadRelated == nil || canReadRelated(targetRef)) {
			affected = []Ref{targetRef}
		}
	}

	out := make([]Issue, 0, len(findings))
	dryRun := kind == "ClusterSummary" && sveltos.SummarySyncMode(u) == "DryRun"
	for _, f := range findings {
		if f.Reason == "SveltosHelmWouldConflict" {
			continue
		}
		if kind == "ClusterSummary" && len(affected) == 0 {
			if ref, ok := sveltosSummaryTargetRef(u); ok {
				f.Message = strings.Replace(f.Message, formatSveltosClusterLabel(ref)+": ", "Target cluster: ", 1)
			}
		}
		sev := sveltosFindingSeverity(f, dryRun)
		iss := newSveltosIssue(gvr, kind, u.GetNamespace(), u.GetName(), owner, sev,
			f.Reason, f.Message, created, affected)
		if f.Reason == "SveltosFeatureFailed" {
			message := strings.ToLower(f.Message)
			switch {
			case strings.Contains(message, "no chart version found") || strings.Contains(message, "chart not found"):
				iss.Action = "Set spec.helmCharts to a chart and version available in the configured repository."
			case strings.Contains(message, "health check"):
				iss.Action = "Open the resource named in the health-check error on the affected target cluster and fix the condition the check is waiting for."
			case sveltos.IsMissingReference(f.Message):
				iss.Action = "Create the object named in the error on the management cluster, or correct the reference in the profile. Sveltos continues when the object exists."
			case strings.Contains(message, "referenced resource:") && strings.Contains(message, "forbidden"):
				iss.Action = "On the management cluster, grant the identity in the error read access to the referenced object it names."
			case strings.Contains(message, "forbidden"):
				iss.Action = "Check the Sveltos deployment identity on the target cluster and grant the verb and resource named in the error."
			case f.Fingerprint == "Helm":
				iss.Action = "Check the chart repository, chart version, and values in the profile, then fix the Helm error shown above."
			case f.Fingerprint == "Resources":
				iss.Action = "Open the policy source named in the error and correct the manifest or the target cluster permission it requires."
			case f.Fingerprint == "Kustomize":
				iss.Action = "Check the Kustomize source, path, and substitutions in the profile, then fix the error shown above."
			}
		}
		var facts []issuesapi.DiagnosticFact
		if len(affected) > 0 {
			facts = append(facts, affectedRefsFact(factSveltosAffectedClusters, "Target cluster affected by this profile issue.", affected))
		}
		ref := Ref{Group: f.ConflictOwner.Group, Kind: f.ConflictOwner.Kind, Namespace: f.ConflictOwner.Namespace, Name: f.ConflictOwner.Name}
		if f.Reason == "SveltosHelmConflict" && canReadRelated != nil {
			incumbent := sveltos.HelmConflictSummary(u, f.Fingerprint, summaries)
			if incumbent != nil && canReadRelated(Ref{Group: sveltos.ConfigGroup, Kind: "ClusterSummary", Namespace: incumbent.GetNamespace(), Name: incumbent.GetName()}) {
				if _, _, _, uid, ok := sveltos.SummaryOwner(incumbent); ok && uid != "" {
					ref = sveltosSummaryOwner(incumbent)
				}
			}
		}
		if ref.Name != "" && canReadRelated != nil && canReadRelated(ref) {
			facts = append(facts, affectedRefsFact(factSveltosConflictOwner, "Already manages this resource.", []Ref{ref}))
		}
		if len(facts) > 0 {
			iss.DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext, Facts: facts}
		}
		out = append(out, iss)
	}
	return out
}

func detectSveltosProfileFindings(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, findings []sveltos.ObjectFinding, created time.Time, canReadRelated func(Ref) bool) []Issue {
	type authorizedFailedTarget struct {
		ref     Ref
		label   string
		failure string
	}
	var authorized []authorizedFailedTarget
	for _, finding := range findings {
		ref := Ref{
			Group:     finding.Target.Group,
			Kind:      finding.Target.Kind,
			Namespace: finding.Target.Namespace,
			Name:      finding.Target.Name,
		}
		if canReadRelated != nil && !canReadRelated(ref) {
			continue
		}
		authorized = append(authorized, authorizedFailedTarget{
			ref:     ref,
			label:   formatSveltosClusterLabel(ref),
			failure: finding.TargetFailure,
		})
	}
	if len(authorized) == 0 {
		return nil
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

	msg := fmt.Sprintf("%s: %s", targetNames[0], firstFailure)
	if len(targetNames) > 1 {
		msg = fmt.Sprintf("%d targets (%s): %s", len(targetNames), formatBoundedClusterNames(targetNames, maxSveltosInlineClusters), firstFailure)
	}

	iss := newSveltosIssue(gvr, kind, u.GetNamespace(), u.GetName(), Ref{}, SeverityCritical,
		"SveltosProfileFailedTarget", msg, created, targetRefs)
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
	return []Issue{iss}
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
		ctx := issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleContext}
		if g.DiagnosticContext != nil {
			ctx = *g.DiagnosticContext
			ctx.Facts = slices.DeleteFunc(slices.Clone(ctx.Facts), func(f issuesapi.DiagnosticFact) bool {
				return f.Type == factSveltosAffectedClusters
			})
		}
		ctx.Facts = append(ctx.Facts, affectedRefsFact(factSveltosAffectedClusters, factMsg, targetRefs))
		g.DiagnosticContext = &ctx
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
	detail := g.Message
	if _, after, ok := strings.Cut(detail, ": "); ok {
		detail = after
	}
	g.Message = fmt.Sprintf("%d clusters (%s): %s", len(names), formatBoundedClusterNames(names, maxSveltosInlineClusters), detail)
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
