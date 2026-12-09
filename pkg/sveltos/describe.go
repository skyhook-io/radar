package sveltos

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DescribeObject derives single-object drawer facts for ClusterProfile,
// Profile, ClusterSummary, SveltosCluster, and ClusterConfiguration objects
// without requiring any secondary reads. Returns nil for nil or non-Sveltos
// objects (ClusterReports require DescribeReport under EvaluateClusterReportAccess).
func DescribeObject(u *unstructured.Unstructured) *ResourceFacts {
	return DescribeObjectRedacted(u, nil)
}

// DescribeObjectRedacted behaves like DescribeObject and runs redact over
// free-text diagnostic fields before clipping.
func DescribeObjectRedacted(u *unstructured.Unstructured, redact func(string) string) *ResourceFacts {
	if u == nil {
		return nil
	}
	group := resourceid.GroupFromAPIVersion(u.GetAPIVersion())
	kind := u.GetKind()
	switch {
	case group == ConfigGroup && (kind == "ClusterProfile" || kind == "Profile"):
		return &ResourceFacts{Profile: describeProfile(u, redact)}
	case group == ConfigGroup && kind == "ClusterSummary":
		return &ResourceFacts{Summary: describeSummary(u, redact)}
	case group == ConfigGroup && kind == "ClusterConfiguration":
		return &ResourceFacts{Configuration: describeConfiguration(u, redact)}
	case group == ClusterGroup && kind == "SveltosCluster":
		return &ResourceFacts{Cluster: describeCluster(u, redact)}
	default:
		return nil
	}
}

// DescribeReport derives single-object drawer facts for a ClusterReport using
// the caller's authorized ReadPlanOptions.
func DescribeReport(u *unstructured.Unstructured, opts ReadPlanOptions) *ReportDrawerFacts {
	if !isClusterReportObject(u) {
		return nil
	}
	var ownerProfile *ObjectRef
	if okKind, okNS, okName, okUID, ok := ReportOwner(u); ok {
		ownerProfile = &ObjectRef{
			Group:     ConfigGroup,
			Kind:      okKind,
			Namespace: okNS,
			Name:      okName,
			UID:       okUID,
		}
	}
	var target *ClusterRef
	if ref, ok := ReportTarget(u); ok {
		target = &ref
	}
	plan := ReadPlanWithOptions(nil, u, target, nil, opts)
	plan, _, _ = boundPlan(plan, MaxPlanTotalDiffBytes, opts.Redact)

	var detailTarget *DrawerDetailTarget
	var detailLabel string
	if ownerProfile != nil && ownerProfile.Name != "" {
		detailTarget = profileDetailTarget(ownerProfile.Kind, ownerProfile.Namespace, ownerProfile.Name, target)
		if target != nil {
			detailLabel = "Open plan on this cluster"
		} else {
			detailLabel = "Open in GitOps"
		}
	}

	return &ReportDrawerFacts{
		OwnerProfile: ownerProfile,
		Target:       target,
		Plan:         &plan,
		DetailTarget: detailTarget,
		DetailLabel:  detailLabel,
	}
}

func isOptimisticLockConflict(message string) bool {
	if message == "" {
		return false
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "clustersummaries") && strings.Contains(lower, "the object has been modified")
}

func profileDetailTarget(kind, namespace, name string, target *ClusterRef) *DrawerDetailTarget {
	if name == "" {
		return nil
	}
	dt := &DrawerDetailTarget{
		Group: ConfigGroup,
		Kind:  kind,
		Name:  name,
	}
	if kind == "Profile" {
		dt.Namespace = namespace
	}
	if target != nil && target.Namespace != "" && target.Name != "" {
		cp := *target
		dt.Target = &cp
	}
	return dt
}

func clusterDetailTarget(ref ClusterRef) *DrawerDetailTarget {
	if ref.Name == "" {
		return nil
	}
	group := ref.Group
	if ref.Kind == "Cluster" {
		if group == "" {
			group = CAPIGroup
		}
	} else if group == "" {
		group = ClusterGroup
	}
	return &DrawerDetailTarget{
		Group:     group,
		Kind:      ref.Kind,
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
}

func describeProfile(u *unstructured.Unstructured, redact func(string) string) *ProfileDrawerFacts {
	syncMode := nestedString(u.Object, "spec", "syncMode")
	pauseAnn := PauseAnnotationPresent(u)
	paused := IsPaused(u)
	pauseState, reconLabel := profilePauseState(u)
	matching := nestedSlice(u.Object, "status", "matchingClusters")
	targetsNotEvaluated := paused && !hasNonNilField(u.Object, "status", "matchingClusters")

	var tier *int64
	if v, ok := nestedInt64(u.Object, "spec", "tier"); ok {
		tier = &v
	}

	specSummary, _ := extractSpecSummary(u, redact)
	detailLabel := "Open in GitOps"
	if syncMode == "DryRun" {
		detailLabel = "Open dry-run plan"
	}

	return &ProfileDrawerFacts{
		MatchingCount:          len(matching),
		TargetsNotEvaluated:    targetsNotEvaluated,
		SyncMode:               syncMode,
		ModeNote:               ModeNote(syncMode),
		SourceSummary:          ExtractSourceSummary(u),
		Paused:                 paused,
		PauseAnnotationPresent: pauseAnn,
		PauseState:             pauseState,
		ReconciliationLabel:    reconLabel,
		SpecSummary:            specSummary,
		MaxUpdate:              nestedMaxUpdate(u.Object),
		Tier:                   tier,
		DependsOn:              nestedStringSlice(u.Object, "spec", "dependsOn"),
		DetailTarget:           profileDetailTarget(u.GetKind(), u.GetNamespace(), u.GetName(), nil),
		DetailLabel:            detailLabel,
	}
}

func describeSummary(u *unstructured.Unstructured, redact func(string) string) *SummaryDrawerFacts {
	var ownerProfile *ObjectRef
	if okKind, okNS, okName, okUID, ok := SummaryOwner(u); ok {
		ownerProfile = &ObjectRef{
			Group:     ConfigGroup,
			Kind:      okKind,
			Namespace: okNS,
			Name:      okName,
			UID:       okUID,
		}
	}
	var target *ClusterRef
	if ref, ok := SummaryTarget(u); ok {
		target = &ref
	}
	specCopy := nestedMap(u.Object, "spec", "clusterProfileSpec")
	syncMode := nestedString(specCopy, "syncMode")
	dryRun := syncMode == "DryRun"

	effective, features := evaluateFeatures(specCopy, u, dryRun, redact)
	pendingFeatures := extractPendingFeatures(u, redact)
	helmReleases, conflicts := evaluateHelmReleases(u, effective, dryRun, redact)
	summaryFailure := nestedString(u.Object, "status", "failureMessage")
	cleaning := isSummaryCleaning(u)
	paused := IsPaused(u)
	pausedPending := summaryPausedWithPendingWork(u, pendingFeatures, effective)
	failed := isTargetFailed("", summaryFailure, effective, helmReleases, conflicts)
	state := classifyTargetState(failed, len(conflicts) > 0, dryRun, pausedPending, "", "", cleaning, effective)

	var detailTarget *DrawerDetailTarget
	var detailLabel string
	if ownerProfile != nil && ownerProfile.Name != "" {
		detailTarget = profileDetailTarget(ownerProfile.Kind, ownerProfile.Namespace, ownerProfile.Name, target)
		if target != nil {
			detailLabel = "Open profile on this cluster"
		} else {
			detailLabel = "Open profile"
		}
	}

	return &SummaryDrawerFacts{
		OwnerProfile:             ownerProfile,
		Target:                   target,
		State:                    state,
		StateLabel:               targetStateLabel(state),
		Cleaning:                 cleaning,
		Paused:                   paused,
		SuspensionReason:         clipDiagnostic(redact, nestedString(u.Object, "status", "suspensionReason"), MaxDiagnosticBytes),
		PendingFeatures:          pendingFeatures,
		ModeNote:                 ModeNote(syncMode),
		StopMatchingBehavior:     truncateDiagnostic(nestedString(specCopy, "stopMatchingBehavior"), maxSpecStringBytes),
		FailureMessage:           clipDiagnostic(redact, summaryFailure, MaxDiagnosticBytes),
		IsOptimisticLockConflict: isOptimisticLockConflict(summaryFailure),
		Dependencies:             clipDiagnostic(redact, meaningfulDependencies(strings.TrimSpace(nestedString(u.Object, "status", "dependencies"))), MaxDiagnosticBytes),
		Features:                 features,
		HelmReleases:             helmReleases,
		DetailTarget:             detailTarget,
		DetailLabel:              detailLabel,
	}
}

func describeConfiguration(u *unstructured.Unstructured, redact func(string) string) *ConfigurationDrawerFacts {
	labels := u.GetLabels()
	var target *ClusterRef
	if ref, ok := clusterRefFromTypeLabel(u.GetNamespace(), labels["projectsveltos.io/cluster-name"], labels["projectsveltos.io/cluster-type"]); ok {
		target = &ref
	}
	hasStatus := nestedMap(u.Object, "status") != nil
	rawGroups := ReadAppliedGroups(u)
	var resourcesTotal, chartsTotal int
	for _, g := range rawGroups {
		resourcesTotal += len(g.Resources)
		chartsTotal += len(g.Charts)
	}
	bounded, truncated := boundClusterAppliedGroups(rawGroups, MaxClusterAppliedResources, MaxClusterAppliedCharts, redact)

	var detailTarget *DrawerDetailTarget
	var detailLabel string
	if target != nil {
		detailTarget = clusterDetailTarget(*target)
		detailLabel = "Open managed cluster"
	}

	return &ConfigurationDrawerFacts{
		Target:         target,
		HasStatus:      hasStatus,
		Groups:         bounded,
		GroupsTotal:    len(rawGroups),
		ResourcesTotal: resourcesTotal,
		ChartsTotal:    chartsTotal,
		Truncated:      truncated,
		DetailTarget:   detailTarget,
		DetailLabel:    detailLabel,
	}
}

func describeCluster(u *unstructured.Unstructured, redact func(string) string) *ClusterDrawerFacts {
	conn := readRegistrationConnection(u, redact)

	paused, _ := nestedBool(u.Object, "spec", "paused")
	pullMode, _ := nestedBool(u.Object, "spec", "pullMode")
	hasWorkloadIdentity := hasNonNilField(u.Object, "spec", "workloadIdentity")
	kubeconfigSecret := nestedString(u.Object, "spec", "kubeconfigName")
	if kubeconfigSecret == "" && !pullMode && !hasWorkloadIdentity && u.GetName() != "" {
		kubeconfigSecret = u.GetName() + "-sveltos-kubeconfig"
	}

	version := nestedString(u.Object, "status", "version")
	if redact != nil && version != "" {
		version = redact(version)
	}

	ref := ClusterRef{
		Group:     ClusterGroup,
		Kind:      "SveltosCluster",
		Namespace: u.GetNamespace(),
		Name:      u.GetName(),
	}

	return &ClusterDrawerFacts{
		Ready:               conn.Ready,
		Disconnected:        conn.Disconnected,
		ConnectionStatus:    conn.ConnectionStatus,
		FailureMessage:      conn.Reason,
		KubernetesVersion:   version,
		Paused:              paused,
		PullMode:            pullMode,
		HasWorkloadIdentity: hasWorkloadIdentity,
		AgentLastReportTime: nestedString(u.Object, "status", "agentLastReportTime"),
		KubeconfigSecret:    kubeconfigSecret,
		DetailTarget:        clusterDetailTarget(ref),
		DetailLabel:         "Open managed cluster",
	}
}
