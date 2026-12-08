package context

import (
	"fmt"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// SveltosProfileSummary holds compact Sveltos profile delivery fields attached
// to ClusterProfile and Profile rows by MCP list_resources.
type SveltosProfileSummary struct {
	SyncMode        string                 `json:"syncMode"`
	Paused          bool                   `json:"paused"`
	PauseState      sveltos.PauseState     `json:"pauseState"`
	Worst           sveltos.TargetState    `json:"worst,omitempty"`
	BoardState      sveltos.TargetState    `json:"boardState,omitempty"`
	DeliveryLabel   string                 `json:"deliveryLabel"`
	Partial         bool                   `json:"partial,omitempty"`
	Counts          sveltos.DeliveryCounts `json:"counts"`
	RolloutHaltedBy []sveltos.ClusterRef   `json:"rolloutHaltedBy,omitempty"`
	DriftTargets    int                    `json:"driftTargets,omitempty"`
	TargetCount     int                    `json:"targetCount"`
}

// SveltosClusterSummary holds compact Sveltos cluster connection and delivery
// rollup fields attached to SveltosCluster rows by MCP list_resources.
type SveltosClusterSummary struct {
	Ready               *bool                   `json:"ready,omitempty"`
	Disconnected        bool                    `json:"disconnected,omitempty"`
	ConnectionStatus    string                  `json:"connectionStatus,omitempty"`
	Reason              string                  `json:"reason,omitempty"`
	KubernetesVersion   string                  `json:"kubernetesVersion,omitempty"`
	Paused              bool                    `json:"paused,omitempty"`
	PullMode            bool                    `json:"pullMode,omitempty"`
	AgentLastReportTime string                  `json:"agentLastReportTime,omitempty"`
	ProfileCount        int                     `json:"profileCount"`
	ProfilesPartial     bool                    `json:"profilesPartial,omitempty"`
	UnevaluatedProfiles int                     `json:"unevaluatedProfiles,omitempty"`
	Counts              *sveltos.DeliveryCounts `json:"counts,omitempty"`
	DeliveryLabel       string                  `json:"deliveryLabel"`
	HasDeliveryProblem  bool                    `json:"hasDeliveryProblem,omitempty"`
	Partial             bool                    `json:"partial,omitempty"`
}

func stripSveltosInlineConfig(obj map[string]any) {
	sveltos.StripInlineConfig(&unstructured.Unstructured{Object: obj})
}

func summarizeSveltosDelivery(obj *unstructured.Unstructured) *ResourceSummary {
	return summarizeSveltosDeliveryAt(obj, time.Now())
}

func summarizeSveltosDeliveryAt(obj *unstructured.Unstructured, now time.Time) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	facts := sveltos.DescribeObjectRedacted(obj, RedactSecrets)
	if facts == nil {
		return s
	}
	if p := facts.Profile; p != nil {
		if p.Paused {
			value := true
			s.Suspended = &value
		}
		s.Strategy = RedactSecrets(p.SyncMode)
		switch {
		case p.SyncMode == "DryRun" && p.MatchingCount > 0:
			s.Status = fmt.Sprintf("Dry run: nothing applied (%d matching clusters)", p.MatchingCount)
		case p.SyncMode == "DryRun":
			s.Status = "Dry run: nothing applied"
		case p.MatchingCount > 0:
			s.Status = fmt.Sprintf("%d matching clusters", p.MatchingCount)
		}
		if findings := sveltos.EvaluateObjectIssuesRedacted(obj, now, RedactSecrets); len(findings) > 0 {
			s.Issue = fmt.Sprintf("%d target(s) failed ClusterSummary reconciliation", len(findings))
		}
		return s
	}

	sum := facts.Summary
	if sum == nil {
		return s
	}
	if sum.Paused {
		value := true
		s.Suspended = &value
	}
	if sum.Target != nil && sum.Target.Name != "" {
		if sum.Target.Namespace != "" {
			s.Target = sum.Target.Namespace + "/" + sum.Target.Name
		} else {
			s.Target = sum.Target.Name
		}
	}
	s.Strategy = RedactSecrets(sveltos.SummarySyncMode(obj))
	var statuses []string
	if s.Strategy == "DryRun" {
		statuses = append(statuses, "Dry run: nothing applied")
	}
	for _, feature := range sum.Features {
		if feature.Status == "Dry run" || feature.Status == "Not reported" {
			continue
		}
		status := feature.Status
		if feature.Retrying {
			status = "Failed, retrying"
		}
		if feature.FeatureID != "" && status != "" {
			statuses = append(statuses, RedactSecrets(feature.FeatureID+": "+status))
		}
	}
	s.Status = strings.Join(statuses, ", ")
	s.Issue = summarizeSveltosSummaryFindings(sveltos.EvaluateObjectIssuesRedacted(obj, now, RedactSecrets))
	return s
}

func summarizeSveltosSummaryFindings(findings []sveltos.ObjectFinding) string {
	var problems []string
	var sawConflict, sawWouldConflict, sawReleaseFailed bool
	for _, f := range findings {
		switch f.Reason {
		case "SveltosSummaryFailure":
			problems = append(problems, "ClusterSummary reconciliation failed")
		case "SveltosFeatureFailed":
			if f.Fingerprint != "" {
				problems = append(problems, RedactSecrets(f.Fingerprint)+" feature failed")
			} else {
				problems = append(problems, "feature failed")
			}
		case "SveltosDriftDetected":
			if id := strings.TrimPrefix(f.Fingerprint, "drift/"); id != "" && id != f.Fingerprint {
				problems = append(problems, RedactSecrets(id)+" drift detected")
			} else {
				problems = append(problems, "configuration drift detected")
			}
		case "SveltosHelmConflict":
			if !sawConflict {
				sawConflict = true
				problems = append(problems, "Helm release conflict")
			}
		case "SveltosHelmWouldConflict":
			if !sawWouldConflict {
				sawWouldConflict = true
				problems = append(problems, "Helm release would conflict")
			}
		case "SveltosReleaseFailed":
			if !sawReleaseFailed {
				sawReleaseFailed = true
				problems = append(problems, "Helm release failed")
			}
		}
	}
	return strings.Join(problems, ", ")
}

func summarizeSveltosCluster(obj *unstructured.Unstructured) *ResourceSummary {
	return summarizeSveltosClusterAt(obj, time.Now())
}

func summarizeSveltosClusterAt(obj *unstructured.Unstructured, now time.Time) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	facts := sveltos.DescribeObjectRedacted(obj, RedactSecrets)
	if facts == nil || facts.Cluster == nil {
		return s
	}
	c := facts.Cluster
	s.Status = RedactSecrets(c.ConnectionStatus)
	s.Version = RedactSecrets(c.KubernetesVersion)
	if c.Ready != nil {
		s.Ready = fmt.Sprint(*c.Ready)
	}
	if c.Paused {
		paused := true
		s.Suspended = &paused
	}
	if c.PullMode {
		s.Strategy = "Pull"
	}
	s.Issue = summarizeSveltosClusterFindings(sveltos.EvaluateObjectIssuesRedacted(obj, now, RedactSecrets))
	return s
}

func summarizeSveltosClusterFindings(findings []sveltos.ObjectFinding) string {
	var problems []string
	for _, f := range findings {
		switch f.Reason {
		case "SveltosConnectionDown":
			problems = append(problems, "Sveltos cluster connection is down")
		case "SveltosClusterFailure":
			problems = append(problems, "Sveltos cluster reconciliation failed")
		case "SveltosClusterNotReady":
			problems = append(problems, "Sveltos cluster is not ready")
		default:
			if f.Message != "" {
				problems = append(problems, RedactSecrets(f.Message))
			}
		}
	}
	return strings.Join(problems, ", ")
}
