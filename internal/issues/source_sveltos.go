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
	"k8s.io/apimachinery/pkg/types"
)

const (
	sveltosFeatureCriticalRetries         = 3
	maxSveltosInlineClusters              = 5
	factSveltosAffectedClusters           = "sveltos_affected_clusters"
	factSveltosConnectionAffectedProfiles = "sveltos_connection_affected_profiles"
	sveltosRolloutHaltedFingerprint       = "rollout-halted"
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
	case "SveltosConnectionDown", "SveltosRolloutHalted", "SveltosSummaryFailure", "SveltosReleaseFailed", "SveltosProfileFailedTarget":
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
	case "SveltosTargetBlocked":
		return "This profile's delivery is blocked waiting on one or more profiles listed in spec.dependsOn to finish deploying on the target cluster.",
			"Inspect the blocking dependency profile on the same target cluster and resolve its delivery failure or conflict so this profile can proceed."
	case "SveltosProfileFailedTarget":
		return "Sveltos failed to create or update the ClusterSummary for one or more matched target clusters.",
			"Inspect the profile's target failure message and addon-controller logs, then check cluster selectors, referenced ConfigMaps/Secrets, and RBAC."
	case "SveltosRolloutHalted":
		return "The profile's rolling update (maxUpdate) is stalled because every cluster in the active wave is failing, blocking remaining targets from receiving updates.",
			"Fix the delivery failure on the failing wave clusters, or pause the profile while you correct the rollout change."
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

func findWatchedGVR(p Provider, group, kind string) (schema.GroupVersionResource, bool) {
	for _, g := range p.WatchedDynamic() {
		if g.Group == group && p.KindForGVR(g) == kind {
			return g, true
		}
	}
	return schema.GroupVersionResource{}, false
}

func findWatchedSveltosGVR(p Provider, kind string) (schema.GroupVersionResource, bool) {
	return findWatchedGVR(p, sveltos.ConfigGroup, kind)
}

func listSyncedDynamicNS(p Provider, gvr schema.GroupVersionResource, ns string) ([]*unstructured.Unstructured, bool) {
	if sp, ok := p.(dynamicSyncProvider); ok && !sp.DynamicNamespaceSynced(gvr, ns) {
		return nil, false
	}
	items, err := p.ListDynamic(gvr, ns)
	if err != nil {
		return nil, false
	}
	return items, true
}

// detectSveltosRolloutHaltedIssues raises SveltosRolloutHalted on a
// ClusterProfile or Profile when at least one matched target is waiting for a
// rollout slot and every cluster in the active updatingClusters wave is failing.
// RequiredReads names ClusterSummaries in every updatingClusters namespace and
// every waiting target namespace consulted to establish waiting > 0.
func detectSveltosRolloutHaltedIssues(p Provider, profileGVR schema.GroupVersionResource, kind string, profiles []*unstructured.Unstructured, f Filters) []Issue {
	if len(profiles) == 0 || (kind != "ClusterProfile" && kind != "Profile") {
		return nil
	}
	sumGVR, hasSum := findWatchedSveltosGVR(p, "ClusterSummary")
	if !hasSum {
		return nil
	}
	scGVR, hasSC := findWatchedGVR(p, sveltos.ClusterGroup, "SveltosCluster")
	capiGVR, hasCAPI := findWatchedGVR(p, sveltos.CAPIGroup, "Cluster")
	scRes := scGVR.Resource
	if scRes == "" {
		scRes = "sveltosclusters"
	}
	capiRes := capiGVR.Resource
	if capiRes == "" {
		capiRes = "clusters"
	}

	var nsFilter map[string]bool
	if len(f.Namespaces) > 0 {
		nsFilter = make(map[string]bool, len(f.Namespaces))
		for _, ns := range f.Namespaces {
			nsFilter[ns] = true
		}
	}
	var targetAllowed func(string) bool
	var scAllowed, capiAllowed func(string) bool
	if f.CanReadEvidence != nil {
		sumAllowedCache := make(map[string]bool)
		scAllowedCache := make(map[string]bool)
		capiAllowedCache := make(map[string]bool)
		targetAllowed = func(ns string) bool {
			if nsFilter != nil && !nsFilter[ns] {
				return false
			}
			if v, ok := sumAllowedCache[ns]; ok {
				return v
			}
			v := f.CanReadEvidence(EvidenceRead{
				Group:     sveltos.ConfigGroup,
				Resource:  sumGVR.Resource,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			})
			sumAllowedCache[ns] = v
			return v
		}
		scAllowed = func(ns string) bool {
			if v, ok := scAllowedCache[ns]; ok {
				return v
			}
			v := f.CanReadEvidence(EvidenceRead{
				Group:     sveltos.ClusterGroup,
				Resource:  scRes,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			})
			scAllowedCache[ns] = v
			return v
		}
		capiAllowed = func(ns string) bool {
			if v, ok := capiAllowedCache[ns]; ok {
				return v
			}
			v := f.CanReadEvidence(EvidenceRead{
				Group:     sveltos.CAPIGroup,
				Resource:  capiRes,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			})
			capiAllowedCache[ns] = v
			return v
		}
	} else if nsFilter != nil {
		targetAllowed = func(ns string) bool { return nsFilter[ns] }
	}

	type nsRead struct {
		items []*unstructured.Unstructured
		ok    bool
	}
	sumCache := make(map[string]nsRead)
	summariesIn := func(ns string) nsRead {
		if r, ok := sumCache[ns]; ok {
			return r
		}
		items, ok := listSyncedDynamicNS(p, sumGVR, ns)
		r := nsRead{items: items, ok: ok}
		sumCache[ns] = r
		return r
	}
	regCache := make(map[string]nsRead)
	regsIn := func(gvr schema.GroupVersionResource, has bool, ns string) nsRead {
		if !has {
			return nsRead{}
		}
		k := gvr.Group + "/" + gvr.Resource + "/" + ns
		if r, ok := regCache[k]; ok {
			return r
		}
		items, ok := listSyncedDynamicNS(p, gvr, ns)
		r := nsRead{items: items, ok: ok}
		regCache[k] = r
		return r
	}

	var out []Issue
	for _, prof := range profiles {
		if prof == nil || prof.GetDeletionTimestamp() != nil || !sveltos.HasActiveRolloutWave(prof) {
			continue
		}
		basePlan := sveltos.PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{prof}, f.Namespaces, targetAllowed)
		matchingNS := append(slices.Clone(basePlan.SveltosClusterNamespaces), basePlan.CAPIClusterNamespaces...)
		if len(matchingNS) == 0 {
			continue
		}
		plan := sveltos.PlanDeliveryEvidenceForScope([]*unstructured.Unstructured{prof}, matchingNS, targetAllowed)

		var summaries []*unstructured.Unstructured
		var regs []*unstructured.Unstructured
		summaryNS := make([]string, 0, len(plan.SummaryNamespaces)+len(plan.ImplicitSummaryNamespaces))
		summaryNS = append(summaryNS, plan.SummaryNamespaces...)
		summaryNS = append(summaryNS, plan.ImplicitSummaryNamespaces...)
		coveredNS := make(map[string]bool, len(summaryNS))
		for _, ns := range summaryNS {
			if targetAllowed != nil && !targetAllowed(ns) {
				continue
			}
			r := summariesIn(ns)
			if r.ok {
				coveredNS[ns] = true
				summaries = append(summaries, r.items...)
			}
		}
		coveredSCNS := make(map[string]bool, len(plan.SveltosClusterNamespaces))
		for _, ns := range plan.SveltosClusterNamespaces {
			if scAllowed != nil && !scAllowed(ns) {
				continue
			}
			if scR := regsIn(scGVR, hasSC, ns); scR.ok {
				coveredSCNS[ns] = true
				regs = append(regs, scR.items...)
			}
		}
		coveredCAPINS := make(map[string]bool, len(plan.CAPIClusterNamespaces))
		for _, ns := range plan.CAPIClusterNamespaces {
			if capiAllowed != nil && !capiAllowed(ns) {
				continue
			}
			if capiR := regsIn(capiGVR, hasCAPI, ns); capiR.ok {
				coveredCAPINS[ns] = true
				regs = append(regs, capiR.items...)
			}
		}
		scopeRead := sveltos.ScopeRead{
			Covers: func(ns string) bool { return coveredNS[ns] },
		}

		d := sveltos.ReadDeliveryWithOptions(prof, summaries, scopeRead, sveltos.DeliveryOptions{
			Registrations:          regs,
			TargetNamespaceAllowed: targetAllowed,
			RolloutSveltosClustersRead: sveltos.ScopeRead{
				Covers: func(ns string) bool { return coveredSCNS[ns] },
			},
			RolloutCAPIClustersRead: sveltos.ScopeRead{
				Covers: func(ns string) bool { return coveredCAPINS[ns] },
			},
		})
		if len(d.RolloutHaltedBy) == 0 || d.Counts.Waiting == 0 {
			continue
		}

		reqNS := make(map[string]bool)
		reqSCNS := make(map[string]bool)
		reqCAPINS := make(map[string]bool)
		haltedNames := make([]string, 0, len(d.RolloutHaltedBy))
		haltedRefs := make([]Ref, 0, len(d.RolloutHaltedBy))
		for _, ref := range d.RolloutHaltedBy {
			if ref.Namespace != "" {
				reqNS[ref.Namespace] = true
				if ref.Group == sveltos.CAPIGroup && ref.Kind == "Cluster" {
					reqCAPINS[ref.Namespace] = true
				} else {
					reqSCNS[ref.Namespace] = true
				}
			}
			haltedNames = append(haltedNames, ref.Name)
			haltedRefs = append(haltedRefs, Ref{
				Group:     ref.Group,
				Kind:      ref.Kind,
				Namespace: ref.Namespace,
				Name:      ref.Name,
			})
		}
		for _, td := range d.Targets {
			if td.Detail.State == sveltos.StateWaiting && td.Detail.Ref.Namespace != "" {
				reqNS[td.Detail.Ref.Namespace] = true
				if td.Detail.Ref.Group == sveltos.CAPIGroup && td.Detail.Ref.Kind == "Cluster" {
					reqCAPINS[td.Detail.Ref.Namespace] = true
				} else {
					reqSCNS[td.Detail.Ref.Namespace] = true
				}
			}
		}
		sortedReqNS := make([]string, 0, len(reqNS))
		for ns := range reqNS {
			sortedReqNS = append(sortedReqNS, ns)
		}
		slices.Sort(sortedReqNS)

		requiredReads := make([]EvidenceRead, 0, len(sortedReqNS)+len(reqSCNS)+len(reqCAPINS))
		for _, ns := range sortedReqNS {
			requiredReads = append(requiredReads, EvidenceRead{
				Group:     sveltos.ConfigGroup,
				Resource:  sumGVR.Resource,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			})
		}
		if len(reqSCNS) > 0 {
			sortedSC := make([]string, 0, len(reqSCNS))
			for ns := range reqSCNS {
				sortedSC = append(sortedSC, ns)
			}
			slices.Sort(sortedSC)
			scRes := scGVR.Resource
			if scRes == "" {
				scRes = "sveltosclusters"
			}
			for _, ns := range sortedSC {
				requiredReads = append(requiredReads, EvidenceRead{
					Group:     sveltos.ClusterGroup,
					Resource:  scRes,
					Namespace: ns,
					Verb:      "list",
					Exact:     true,
				})
			}
		}
		if len(reqCAPINS) > 0 {
			sortedCAPI := make([]string, 0, len(reqCAPINS))
			for ns := range reqCAPINS {
				sortedCAPI = append(sortedCAPI, ns)
			}
			slices.Sort(sortedCAPI)
			capiRes := capiGVR.Resource
			if capiRes == "" {
				capiRes = "clusters"
			}
			for _, ns := range sortedCAPI {
				requiredReads = append(requiredReads, EvidenceRead{
					Group:     sveltos.CAPIGroup,
					Resource:  capiRes,
					Namespace: ns,
					Verb:      "list",
					Exact:     true,
				})
			}
		}

		profileLabel := sveltosProfileLabel(kind, prof.GetNamespace(), prof.GetName())
		waitingWord := "clusters are"
		if d.Counts.Waiting == 1 {
			waitingWord = "cluster is"
		}
		msg := fmt.Sprintf("%s rollout is halted: updates are failing on %s and %d %s waiting for a rollout slot.",
			profileLabel, formatBoundedClusterNames(haltedNames, maxSveltosInlineClusters), d.Counts.Waiting, waitingWord)

		iss := newSveltosIssue(profileGVR, kind, prof.GetNamespace(), prof.GetName(), Ref{}, SeverityCritical,
			"SveltosRolloutHalted", aicontext.RedactSecrets(msg), time.Time{}, false, sveltosRolloutHaltedFingerprint, prof.GetCreationTimestamp().Time, haltedRefs)
		iss.RequiredReads = requiredReads
		if len(haltedRefs) > 0 {
			iss.DiagnosticContext = &issuesapi.DiagnosticContext{
				Role:  issuesapi.DiagnosticRoleContext,
				Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factSveltosAffectedClusters, "Failing rollout wave clusters blocking remaining targets.", haltedRefs)},
			}
		}
		out = append(out, iss)
	}
	return out
}

type sveltosBlockedObserver interface {
	ObserveSveltosBlocked(uid types.UID, blocked bool, now time.Time) time.Time
}

type sveltosBlockedPurger interface {
	PurgeSveltosBlocked(now time.Time)
}

// detectSveltosTargetBlockedIssues raises SveltosTargetBlocked on a
// ClusterSummary with a Blocked feature using pkg/sveltos.EvaluateTargetBlocked:
// immediately (0s) when a dependency from the summary's embedded dependsOn is
// failed or in conflict on that cluster (gated via RequiredReads with a
// degraded subject-only fallback after TargetBlockedGrace), or after
// TargetBlockedGrace measured from Radar's first observation of the blocked
// state.
func detectSveltosTargetBlockedIssues(p Provider, sumGVR schema.GroupVersionResource, summaries []*unstructured.Unstructured, now time.Time, clusterWide bool) []Issue {
	if clusterWide {
		if purger, ok := p.(sveltosBlockedPurger); ok {
			defer purger.PurgeSveltosBlocked(now)
		}
	}
	if len(summaries) == 0 {
		return nil
	}

	observer, _ := p.(sveltosBlockedObserver)
	cpGVR, hasCP := findWatchedSveltosGVR(p, "ClusterProfile")
	profGVR, hasProf := findWatchedSveltosGVR(p, "Profile")

	var cpList []*unstructured.Unstructured
	cpLoaded := false
	loadClusterProfiles := func() []*unstructured.Unstructured {
		if !cpLoaded {
			cpLoaded = true
			if hasCP {
				cpList, _ = listSyncedDynamicNS(p, cpGVR, "")
			}
		}
		return cpList
	}

	profByNS := make(map[string][]*unstructured.Unstructured)
	loadProfiles := func(ns string) []*unstructured.Unstructured {
		if items, ok := profByNS[ns]; ok {
			return items
		}
		var items []*unstructured.Unstructured
		if hasProf {
			items, _ = listSyncedDynamicNS(p, profGVR, ns)
		}
		profByNS[ns] = items
		return items
	}

	sumByNS := make(map[string][]*unstructured.Unstructured)
	sumOKByNS := make(map[string]bool)
	loadSummariesNS := func(ns string) ([]*unstructured.Unstructured, bool) {
		if items, ok := sumByNS[ns]; ok {
			return items, sumOKByNS[ns]
		}
		items, ok := listSyncedDynamicNS(p, sumGVR, ns)
		sumByNS[ns] = items
		sumOKByNS[ns] = ok
		return items, ok
	}

	var out []Issue
	for _, sum := range summaries {
		if sum == nil {
			continue
		}
		blocked := sveltos.SummaryHasBlockedFeature(sum)
		var observedSince time.Time
		if observer != nil {
			observedSince = observer.ObserveSveltosBlocked(sum.GetUID(), blocked, now)
		}
		if !blocked {
			continue
		}

		var depProfiles []*unstructured.Unstructured
		var depResource string
		if ownerKind, ownerNS, _, _, hasOwner := sveltos.SummaryOwner(sum); hasOwner {
			if ownerKind == "ClusterProfile" && hasCP {
				depProfiles = loadClusterProfiles()
				depResource = cpGVR.Resource
			} else if ownerKind == "Profile" && hasProf {
				depProfiles = loadProfiles(ownerNS)
				depResource = profGVR.Resource
			}
		}
		nsSums, nsOK := loadSummariesNS(sum.GetNamespace())
		ev := sveltos.EvaluateTargetBlocked(sveltos.TargetBlockedInput{
			Summary:            sum,
			DependencyProfiles: depProfiles,
			TargetSummaries:    nsSums,
			TargetSummariesOK:  nsOK,
			ObservedSince:      observedSince,
			Now:                now,
			Redact:             aicontext.RedactSecrets,
		})
		if !ev.Blocked {
			continue
		}

		created := sum.GetCreationTimestamp().Time
		onsetKnown := !ev.Onset.IsZero()
		owner := sveltosSummaryOwner(sum)
		var affected []Ref
		if targetRef, ok := sveltosSummaryTargetRef(sum); ok {
			affected = []Ref{targetRef}
		}

		if ev.FailingDepName != "" {
			iss := newSveltosIssue(sumGVR, "ClusterSummary", sum.GetNamespace(), sum.GetName(), owner, SeverityWarning,
				"SveltosTargetBlocked", ev.FullMessage, ev.Onset, onsetKnown, "", created, affected)
			iss.RequiredReads = []EvidenceRead{
				{Group: sveltos.ConfigGroup, Resource: depResource, Namespace: ev.FailingDepNS, Verb: "list", Exact: true},
				{Group: sveltos.ConfigGroup, Resource: sumGVR.Resource, Namespace: sum.GetNamespace(), Verb: "list", Exact: true},
			}
			if ev.PastGrace {
				iss.Degraded = &DegradedFinding{
					Message:          ev.SubjectMessage,
					KeepSubjectOnset: true,
				}
			}
			if len(affected) > 0 {
				iss.DiagnosticContext = &issuesapi.DiagnosticContext{
					Role:  issuesapi.DiagnosticRoleContext,
					Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factSveltosAffectedClusters, "Target cluster affected by this profile issue.", affected)},
				}
			}
			out = append(out, iss)
			continue
		}

		if ev.PastGrace {
			iss := newSveltosIssue(sumGVR, "ClusterSummary", sum.GetNamespace(), sum.GetName(), owner, SeverityWarning,
				"SveltosTargetBlocked", ev.SubjectMessage, ev.Onset, onsetKnown, "", created, affected)
			if len(affected) > 0 {
				iss.DiagnosticContext = &issuesapi.DiagnosticContext{
					Role:  issuesapi.DiagnosticRoleContext,
					Facts: []issuesapi.DiagnosticFact{affectedRefsFact(factSveltosAffectedClusters, "Target cluster affected by this profile issue.", affected)},
				}
			}
			out = append(out, iss)
		}
	}
	return out
}

func isSveltosConnectivityMessage(msg string) bool {
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "sveltos will not retry it") {
		return false
	}
	for _, needle := range []string{
		"cluster is not ready",
		"agent in managed cluster is not healthy",
		"kubernetes cluster unreachable",
		"dial tcp",
		"dial udp",
		"connection refused",
		"connection reset by peer",
		"i/o timeout",
		"context deadline exceeded",
		"client.timeout exceeded",
		"no route to host",
		"network is unreachable",
		"no such host",
		"tls handshake timeout",
		"unable to connect to the server",
		"the server is currently unable to handle the request",
		"apiserver not ready",
		"the server has asked for the client to provide credentials",
		"x509:",
		"remote error: tls:",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isSveltosDeliveryFailureFoldableUnderConnectionDown(iss Issue) bool {
	if iss.Group != sveltos.ConfigGroup || iss.Kind != "ClusterSummary" {
		return false
	}
	switch iss.Reason {
	case "SveltosFeatureFailed", "SveltosSummaryFailure", "SveltosReleaseFailed":
		return isSveltosConnectivityMessage(iss.Message)
	default:
		return false
	}
}

// foldSveltosConnectionDownFailures suppresses connectivity-attributed
// ClusterSummary delivery failures targeting a SveltosCluster whose
// SveltosConnectionDown issue is active, keeping both the readable owning
// profile and the ClusterSummary ref available for per-resource matching.
func foldSveltosConnectionDownFailures(in []Issue) []Issue {
	downIdx := make(map[string]int)
	for i, iss := range in {
		if iss.Group == sveltos.ClusterGroup && iss.Kind == "SveltosCluster" && iss.Reason == "SveltosConnectionDown" {
			downIdx[resourceKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)] = i
		}
	}
	if len(downIdx) == 0 {
		return in
	}

	coveredFact := make(map[int][]Ref)
	seenFact := make(map[int]map[Ref]bool)
	coveredAffected := make(map[int][]Ref)
	seenAffected := make(map[int]map[Ref]bool)
	addRef := func(refs map[int][]Ref, seen map[int]map[Ref]bool, idx int, ref Ref) {
		if ref.Kind == "" {
			return
		}
		if seen[idx] == nil {
			seen[idx] = make(map[Ref]bool)
		}
		if !seen[idx][ref] {
			seen[idx][ref] = true
			refs[idx] = append(refs[idx], ref)
		}
	}
	out := make([]Issue, 0, len(in))
	for _, iss := range in {
		if isSveltosDeliveryFailureFoldableUnderConnectionDown(iss) && len(iss.AffectedRefs) == 1 {
			target := iss.AffectedRefs[0]
			if idx, ok := downIdx[resourceKey(target.Group, target.Kind, target.Namespace, target.Name)]; ok {
				summaryRef := Ref{Group: iss.Group, Kind: iss.Kind, Namespace: iss.Namespace, Name: iss.Name}
				factRef := iss.Owner
				if factRef.Kind == "" {
					factRef = summaryRef
				}
				addRef(coveredFact, seenFact, idx, factRef)
				addRef(coveredAffected, seenAffected, idx, summaryRef)
				if iss.Owner.Kind != "" {
					addRef(coveredAffected, seenAffected, idx, iss.Owner)
				}
				continue
			}
		}
		out = append(out, iss)
	}
	if len(coveredAffected) == 0 {
		return in
	}

	for i := range out {
		if out[i].Group != sveltos.ClusterGroup || out[i].Kind != "SveltosCluster" || out[i].Reason != "SveltosConnectionDown" {
			continue
		}
		idx := downIdx[resourceKey(out[i].Group, out[i].Kind, out[i].Namespace, out[i].Name)]
		affectedRefs := coveredAffected[idx]
		factRefs := coveredFact[idx]
		if len(affectedRefs) == 0 {
			continue
		}
		sortRefs(affectedRefs)
		sortRefs(factRefs)
		out[i].AffectedRefs = append(slices.Clone(out[i].AffectedRefs), affectedRefs...)
		if out[i].DiagnosticContext == nil {
			out[i].DiagnosticContext = &issuesapi.DiagnosticContext{Role: issuesapi.DiagnosticRoleRollup}
		}
		out[i].DiagnosticContext = withFact(out[i].DiagnosticContext, affectedRefsFact(
			factSveltosConnectionAffectedProfiles,
			"Sveltos cannot deliver these profiles while this cluster is unreachable.",
			factRefs,
		))
	}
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
