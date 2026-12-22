package sveltos

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DescribeObjectRedacted derives drawer facts without secondary reads and
// redacts diagnostics before clipping. ClusterReport facts require DescribeReport.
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
	var ownerProfile *Ref
	if okKind, okNS, okName, okUID, ok := ReportOwner(u); ok {
		ownerProfile = &Ref{
			Group:     ConfigGroup,
			Kind:      okKind,
			Namespace: okNS,
			Name:      okName,
			UID:       okUID,
		}
	}
	var target *Ref
	if ref, ok := ReportTarget(u); ok {
		target = &ref
	}
	plan := ReadPlanWithOptions(nil, u, nil, opts)
	plan, _, _ = boundPlan(plan, maxPlanTotalDiffBytes, opts.Redact)

	return &ReportDrawerFacts{
		OwnerProfile: ownerProfile,
		Target:       target,
		Plan:         &plan,
	}
}

func isOptimisticLockConflict(message string) bool {
	if message == "" {
		return false
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "clustersummaries") && strings.Contains(lower, "the object has been modified")
}

func describeProfile(u *unstructured.Unstructured, redact func(string) string) *ProfileDrawerFacts {
	syncMode := nestedString(u.Object, "spec", "syncMode")
	pauseState, reconLabel, paused, pauseAnn := gitops.SveltosProfilePauseState(u)
	matching := nestedSlice(u.Object, "status", "matchingClusters")
	sourceKinds, sourceCount := profileSourceKinds(u)
	targetsNotEvaluated := paused && !hasNonNilField(u.Object, "status", "matchingClusters")

	var tier *int64
	if v, ok := nestedInt64(u.Object, "spec", "tier"); ok {
		tier = &v
	}

	specSummary, _ := extractSpecSummary(u, redact)
	return &ProfileDrawerFacts{
		ProfileSummary: ProfileSummary{
			Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName(), UID: string(u.GetUID()),
			Generation:             u.GetGeneration(),
			TargetsNotEvaluated:    targetsNotEvaluated,
			SyncMode:               syncMode,
			ModeNote:               modeNote(syncMode),
			Source:                 ProfileSource{Kinds: sourceKinds, Count: sourceCount},
			Paused:                 paused,
			PauseAnnotationPresent: pauseAnn,
			PauseState:             pauseState,
			SuspensionReason:       clipDiagnostic(redact, nestedString(u.Object, "status", "suspensionReason"), maxDiagnosticBytes),
			ReconciliationLabel:    reconLabel,
			MaxUpdate:              nestedMaxUpdate(u.Object),
			Tier:                   tier,
			DependsOn:              nestedStringSlice(u.Object, "spec", "dependsOn"),
		},
		MatchingCount: len(matching),

		SpecSummary: specSummary,
	}
}

func describeSummary(u *unstructured.Unstructured, redact func(string) string) *SummaryDrawerFacts {
	var ownerProfile *Ref
	if okKind, okNS, okName, okUID, ok := SummaryOwner(u); ok {
		ownerProfile = &Ref{
			Group:     ConfigGroup,
			Kind:      okKind,
			Namespace: okNS,
			Name:      okName,
			UID:       okUID,
		}
	}
	var target *Ref
	if ref, ok := SummaryTarget(u); ok {
		target = &ref
	}
	specCopy := nestedMap(u.Object, "spec", "clusterProfileSpec")
	syncMode := SummarySyncMode(u)
	dryRun := syncMode == "DryRun"

	effective, features := evaluateFeatures(specCopy, u, dryRun, redact)
	pendingIDs := pendingFeatureIDs(u)
	helmReleases, conflicts := evaluateHelmReleases(u, effective, dryRun, redact)
	summaryFailure := nestedString(u.Object, "status", "failureMessage")
	cleaning := isSummaryCleaning(u)
	paused := isPaused(u)
	pausedPending := summaryPausedWithPendingWork(u, pendingIDs, effective)
	failed := isTargetFailed("", summaryFailure, effective, helmReleases, conflicts)
	state := classifyTargetState(failed, len(conflicts) > 0, dryRun, pausedPending, "", "", cleaning, effective)

	return &SummaryDrawerFacts{
		TargetDiagnostics: TargetDiagnostics{
			ModeNote:     modeNote(syncMode),
			Dependencies: clipDiagnostic(redact, meaningfulDependencies(strings.TrimSpace(nestedString(u.Object, "status", "dependencies"))), maxDiagnosticBytes),
			Features:     features,
			HelmReleases: helmReleases,

			PendingFeatures: pendingFeatures(u, conflicts, redact),
		},
		OwnerProfile:     ownerProfile,
		Target:           target,
		State:            state,
		Cleaning:         cleaning,
		Paused:           paused,
		SuspensionReason: clipDiagnostic(redact, nestedString(u.Object, "status", "suspensionReason"), maxDiagnosticBytes),

		StopMatchingBehavior:     truncateDiagnostic(nestedString(specCopy, "stopMatchingBehavior"), maxSpecStringBytes),
		FailureMessage:           clipDiagnostic(redact, summaryFailure, maxDiagnosticBytes),
		IsOptimisticLockConflict: isOptimisticLockConflict(summaryFailure),
	}
}

func describeConfiguration(u *unstructured.Unstructured, redact func(string) string) *ConfigurationDrawerFacts {
	labels := u.GetLabels()
	var target *Ref
	if ref, ok := clusterRefFromTypeLabel(u.GetNamespace(), labels["projectsveltos.io/cluster-name"], labels["projectsveltos.io/cluster-type"]); ok {
		target = &ref
	}
	hasStatus := nestedMap(u.Object, "status") != nil
	rawGroups := readAppliedGroups(u)
	bounded, _ := boundClusterAppliedGroups(rawGroups, maxClusterAppliedResources, maxClusterAppliedCharts, redact)

	return &ConfigurationDrawerFacts{
		Target:    target,
		HasStatus: hasStatus,
		Groups:    newPage(bounded),
	}
}

func describeCluster(u *unstructured.Unstructured, redact func(string) string) *RegistrationRow {
	row := registrationFromSveltosCluster(u, redact)
	row.Labels = nil
	return &row
}
