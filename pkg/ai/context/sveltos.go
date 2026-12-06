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

func stripSveltosInlineConfig(obj map[string]any) {
	sveltos.StripInlineConfig(&unstructured.Unstructured{Object: obj})
}

func summarizeSveltosDelivery(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	facts := sveltos.DescribeObject(obj)
	if facts == nil {
		return s
	}
	if p := facts.Profile; p != nil {
		if p.Paused {
			value := true
			s.Suspended = &value
		}
		s.Strategy = p.SyncMode
		switch {
		case p.SyncMode == "DryRun":
			s.Status = "Dry run: nothing applied"
		case p.MatchingCount > 0:
			s.Status = fmt.Sprintf("%d matching clusters", p.MatchingCount)
		}
		if findings := sveltos.EvaluateObjectIssues(obj, time.Time{}); len(findings) > 0 {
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
	s.Strategy = sveltos.SummarySyncMode(obj)
	var statuses, problems []string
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
			statuses = append(statuses, feature.FeatureID+": "+status)
		}
		if feature.Failing {
			problems = append(problems, feature.FeatureID+" feature failed")
		}
	}
	if sum.FailureMessage != "" {
		problems = append(problems, "ClusterSummary reconciliation failed")
	}
	for _, release := range sum.HelmReleases {
		if release.RawStatus == "Conflict" {
			message := "Helm release conflict"
			if s.Strategy == "DryRun" {
				message = "Helm release would conflict"
			}
			problems = append(problems, message)
			break
		}
	}
	for _, release := range sum.HelmReleases {
		if release.FailureMessage != "" && !release.RepeatsFeatureFailure {
			problems = append(problems, "Helm release failed")
			break
		}
	}
	s.Status = strings.Join(statuses, ", ")
	s.Issue = strings.Join(problems, ", ")
	return s
}

func summarizeSveltosCluster(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(), Name: obj.GetName(), Namespace: obj.GetNamespace(),
		Age: age(obj.GetCreationTimestamp().Time),
	}
	facts := sveltos.DescribeObject(obj)
	if facts == nil || facts.Cluster == nil {
		return s
	}
	c := facts.Cluster
	s.Status = c.ConnectionStatus
	s.Version = c.KubernetesVersion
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
	switch {
	case c.FailureMessage != "" || c.ConnectionStatus == "Down":
		s.Issue = "Sveltos reports a cluster connection or reconciliation failure"
	case c.Ready != nil && !*c.Ready:
		s.Issue = "Sveltos cluster is not ready"
	}
	return s
}
