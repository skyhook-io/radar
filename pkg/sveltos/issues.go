package sveltos

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type deliveryProblem struct {
	failed, conflict, critical bool
	message                    string
}

type Finding struct {
	Reason, Message, Cause, Action string
	Critical                       bool
}

var controllerInput = regexp.MustCompile(`error executing template |failed to unmarshal patch `)

func SafeControllerMessage(message string) string {
	if match := controllerInput.FindStringIndex(message); match != nil {
		return message[:match[1]] + "(input hidden)"
	}
	return message
}

func ReconciliationOnHold(u *unstructured.Unstructured, facts *ResourceFacts) bool {
	if facts.Paused || pausedTarget(u) || u.GetDeletionTimestamp() != nil {
		return true
	}
	switch facts.State {
	case "Paused", "Suspended", "Resume requested", "Pause requested":
		return true
	}
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "syncMode")
	if u.GetKind() == "ClusterSummary" {
		mode, _, _ = unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
	}
	return mode == "DryRun"
}

const registrationGracePeriod = 15 * time.Minute

func ObjectFinding(u *unstructured.Unstructured) *Finding {
	facts := DescribeObject(u)
	if facts == nil || ReconciliationOnHold(u, facts) {
		return nil
	}
	switch facts.State {
	case "Active":
		targets := FailedTargets(u)
		if len(targets) == 0 {
			return nil
		}
		names := make([]string, 0, 3)
		for _, failure := range targets[:min(3, len(targets))] {
			name := failure.Name()
			if len(name) > 90 {
				name = name[:89] + "…"
			}
			names = append(names, name)
		}
		affected := strings.Join(names, ", ")
		if len(targets) > len(names) {
			affected += fmt.Sprintf(" +%d more", len(targets)-len(names))
		}
		message := targets[0].Name() + ": " + targets[0].Message
		if targets[0].Message == "" {
			message = "Sveltos could not create or update the ClusterSummary for " + targets[0].Name() + "."
		}
		return &Finding{Reason: "SveltosProfileFailed", Message: message,
			Cause:  "Sveltos couldn’t create or update the ClusterSummary for " + affected + ".",
			Action: "Fix the reported error so Sveltos can create or update the ClusterSummary."}
	case "Not ready", "Not reported":
		if u.GetKind() != "SveltosCluster" {
			return nil
		}
		created := u.GetCreationTimestamp().Time
		if created.IsZero() || time.Since(created) < registrationGracePeriod {
			return nil
		}
		status, _ := u.Object["status"].(map[string]any)
		if facts.State == "Not reported" {
			spec, _ := u.Object["spec"].(map[string]any)
			if spec["pullMode"] != true || status["agentLastReportTime"] != nil {
				return nil
			}
			return &Finding{Reason: "SveltosClusterNotReady", Message: "Sveltos is still waiting for this cluster to connect.",
				Cause:  "Profile delivery is waiting for the first agent report.",
				Action: "Check that sveltos-applier is installed on the managed cluster and can reach the management cluster."}
		}
		message := strings.TrimSpace("The cluster hasn’t become ready. " + SafeControllerMessage(stringField(status, "failureMessage")))
		return &Finding{Reason: "SveltosClusterNotReady", Message: message,
			Cause:  "Sveltos waits for the cluster to be ready before deploying profiles.",
			Action: "Check the cluster credentials, connection and readiness checks."}
	case "Down":
		status, _ := u.Object["status"].(map[string]any)
		message := stringField(status, "failureMessage")
		if message == "" {
			message = "The controller marked this cluster as down without a reason."
		}
		action := "Check that the kubeconfig Secret exists and the management cluster can reach the target API server."
		spec, _ := u.Object["spec"].(map[string]any)
		if spec["pullMode"] == true {
			action = "Check that the Sveltos agent on the target cluster can reach the management cluster."
		} else if spec["workloadIdentity"] != nil {
			action = "Check the workload identity and API server connectivity from the management cluster."
		}
		action = "Review the reported error and any failing readiness or liveness check. " + action
		return &Finding{Reason: "SveltosClusterDown", Critical: true, Message: SafeControllerMessage(message),
			Cause: "Sveltos cannot confirm that this cluster has the requested configuration.", Action: action}
	case "Failed", "In conflict":
		ns, _, _ := unstructured.NestedString(u.Object, "spec", "clusterNamespace")
		name, _, _ := unstructured.NestedString(u.Object, "spec", "clusterName")
		target := strings.TrimPrefix(ns+"/"+name, "/")
		if name == "" {
			target = u.GetName()
		}
		message := strings.TrimSpace(SafeControllerMessage(facts.problem.message))
		if facts.State == "In conflict" {
			if message == "" {
				message = "Another profile manages this resource."
			}
			return &Finding{Reason: "SveltosDeliveryConflict", Message: target + ": " + message,
				Cause: "Two profiles claim the same resource or Helm release.", Action: "Find the resource or Helm release in the ClusterSummary and choose one profile to manage it."}
		}
		action := "Check the chart, manifest or health check named in each affected ClusterSummary’s error. For connection errors, check the target cluster’s registration."
		if message == "" {
			message = "Sveltos reported a failure without a message."
		}
		return &Finding{Reason: "SveltosDeliveryFailed", Critical: facts.problem.critical, Message: target + ": " + message,
			Cause: "Sveltos could not apply or verify the profile on the target cluster.", Action: action}
	}
	return nil
}
