package sveltos

import (
	"regexp"
	"strings"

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

func ObjectFinding(u *unstructured.Unstructured) *Finding {
	facts := DescribeObject(u)
	if facts == nil || facts.Paused || u.GetDeletionTimestamp() != nil {
		return nil
	}
	switch facts.State {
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
		mode, _, _ := unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "syncMode")
		if mode == "DryRun" {
			return nil
		}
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
