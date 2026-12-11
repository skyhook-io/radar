package sveltos

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DescribeObject derives single-object drawer facts for ClusterProfile,
// Profile, ClusterSummary, and SveltosCluster objects without requiring any
// secondary reads. Returns nil for nil or non-Sveltos objects.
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
	case group == ClusterGroup && kind == "SveltosCluster":
		return &ResourceFacts{Cluster: describeCluster(u, redact)}
	default:
		return nil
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

	return &ProfileDrawerFacts{
		MatchingCount:          len(matching),
		TargetsNotEvaluated:    targetsNotEvaluated,
		SyncMode:               syncMode,
		ModeNote:               ModeNote(syncMode),
		Paused:                 paused,
		PauseAnnotationPresent: pauseAnn,
		PauseState:             pauseState,
		ReconciliationLabel:    reconLabel,
		SpecSummary:            specSummary,
		MaxUpdate:              nestedMaxUpdate(u.Object),
		Tier:                   tier,
		DependsOn:              nestedStringSlice(u.Object, "spec", "dependsOn"),
	}
}

func describeSummary(u *unstructured.Unstructured, redact func(string) string) *SummaryDrawerFacts {
	var target *ClusterRef
	if ref, ok := SummaryTarget(u); ok {
		target = &ref
	}
	specCopy := nestedMap(u.Object, "spec", "clusterProfileSpec")
	syncMode := nestedString(specCopy, "syncMode")
	dryRun := syncMode == "DryRun"

	effective, features := evaluateFeatures(specCopy, u, dryRun, redact)
	helmReleases, _ := evaluateHelmReleases(u, effective, dryRun, redact)

	return &SummaryDrawerFacts{
		Target:           target,
		Paused:           IsPaused(u),
		SuspensionReason: clipDiagnostic(redact, nestedString(u.Object, "status", "suspensionReason"), MaxDiagnosticBytes),
		ModeNote:         ModeNote(syncMode),
		FailureMessage:   clipDiagnostic(redact, nestedString(u.Object, "status", "failureMessage"), MaxDiagnosticBytes),
		Dependencies:     clipDiagnostic(redact, meaningfulDependencies(strings.TrimSpace(nestedString(u.Object, "status", "dependencies"))), MaxDiagnosticBytes),
		Features:         features,
		HelmReleases:     helmReleases,
	}
}

func describeCluster(u *unstructured.Unstructured, redact func(string) string) *ClusterDrawerFacts {
	connStatus := nestedString(u.Object, "status", "connectionStatus")
	failMsg := nestedString(u.Object, "status", "failureMessage")

	// Sveltos omits ready=false when serializing status; infer false when a failureMessage is present.
	var ready *bool
	if v, ok := nestedBool(u.Object, "status", "ready"); ok {
		ready = &v
	} else if failMsg != "" {
		v := false
		ready = &v
	}
	disconnected := connStatus == "Down" || (ready != nil && !*ready)

	paused, _ := nestedBool(u.Object, "spec", "paused")
	pullMode, _ := nestedBool(u.Object, "spec", "pullMode")
	kubeconfigSecret := nestedString(u.Object, "spec", "kubeconfigName")
	if kubeconfigSecret == "" && !pullMode && !hasNonNilField(u.Object, "spec", "workloadIdentity") && u.GetName() != "" {
		kubeconfigSecret = u.GetName() + "-sveltos-kubeconfig"
	}

	return &ClusterDrawerFacts{
		Ready:               ready,
		Disconnected:        disconnected,
		ConnectionStatus:    connStatus,
		FailureMessage:      clipDiagnostic(redact, failMsg, MaxDiagnosticBytes),
		KubernetesVersion:   nestedString(u.Object, "status", "version"),
		Paused:              paused,
		PullMode:            pullMode,
		AgentLastReportTime: nestedString(u.Object, "status", "agentLastReportTime"),
		KubeconfigSecret:    kubeconfigSecret,
	}
}
