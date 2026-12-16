package k8s

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/pkg/accelerators"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceactions"
)

// NodeProblem describes a detected problem on a node.
type NodeProblem struct {
	NodeName string `json:"nodeName"`
	Problem  string `json:"problem"`
	Reason   string `json:"reason,omitempty"`
	Severity string `json:"severity"` // "critical", "high", or "medium"
	Action   string `json:"action,omitempty"`
	// Fault is set when the problem is a known health monitor's fault condition.
	Fault           *health.NodeFault          `json:"-"`
	ReviewedActions []issuesapi.ReviewedAction `json:"-"`
}

// DetectNodeProblems separates intentional removal from readiness failures.
func DetectNodeProblems(nodes []*corev1.Node) []NodeProblem {
	var problems []NodeProblem
	now := time.Now()

	for _, node := range nodes {
		h := health.Node(node)

		lifecycle := health.NodeLifecycle(node, now)

		if lifecycle.ReadinessFailed {
			reason := "NotReady"
			if h.Reason != "" {
				reason = h.Reason
			}
			problems = append(problems, NodeProblem{
				NodeName: node.Name,
				Problem:  "NotReady",
				Reason:   reason,
				Severity: "critical",
			})
		}
		if lifecycle.Delayed {
			detection, _ := terminatingProblemSince("Node", "", node, now, lifecycle.StartedAt)
			reason := "Node is still present after it was marked for removal"
			if node.DeletionTimestamp != nil && len(node.Finalizers) > 0 {
				reason = detection.Message
			}
			problems = append(problems, NodeProblem{
				NodeName: node.Name, Problem: "Removal delayed", Reason: reason,
				Severity: detection.Severity, Action: "Check remaining pods, PodDisruptionBudgets and controller events; if deletion has started, check finalizers too. Keep scheduling disabled during removal.",
			})
		}
		for _, problem := range lifecycle.Problems {
			severity := "critical"
			if problem == "NetworkUnavailable" {
				severity = "high"
			}
			problems = append(problems, NodeProblem{NodeName: node.Name, Problem: problem, Reason: problem, Severity: severity})
		}
		for _, fault := range health.NodeFaults(node) {
			problems = append(problems, nodeFaultProblem(node, fault))
		}
	}

	return problems
}

func nodeFaultProblem(node *corev1.Node, fault health.NodeFault) NodeProblem {
	reason := fmt.Sprintf("%s reports %s=%s", fault.Source, fault.Type, fault.FaultStatus)
	if fault.Reason != "" {
		reason += " (" + fault.Reason + ")"
	}
	if fault.Message != "" {
		reason += ": " + fault.Message
	}
	severity := "critical"
	if fault.Level != health.LevelUnhealthy {
		severity = "high"
	}
	action := "Check the node's kernel log; recovering usually takes a reboot or a replacement node."
	if fault.Accelerator {
		action = "Move GPU workloads off this node and follow the monitor's remediation (GPU reset, reboot or replacement)."
	}
	f := fault
	return NodeProblem{NodeName: node.Name, Problem: string(fault.Type), Reason: reason, Severity: severity, Action: action, Fault: &f, ReviewedActions: nodeFaultActions(node, fault)}
}

// nodeFaultActions points a critical fault at the reviewed Node actions.
// Cordon keeps new Pods off the node, unless it is already unschedulable.
// Drain is added only where the monitor documents the fault as needing the
// node reset, rebooted or replaced: NVSentinel raises conditions only for
// fatal events and its own pipeline quarantines then drains, and EKS sets
// AcceleratedHardwareReady=False only when a reboot or replacement is due.
// A node NVSentinel holds in quarantine gets no drain, whatever the fault:
// its node-drainer owns the node's evacuation. A node being removed gets
// neither: its remover already keeps new Pods off it (cordon's preview
// refuses a deleted node outright), and a drain would race the remover's own.
func nodeFaultActions(node *corev1.Node, fault health.NodeFault) []issuesapi.ReviewedAction {
	if fault.Level != health.LevelUnhealthy || health.NodeLifecycle(node, time.Now()).Removing {
		return nil
	}
	target := resourceactions.TargetRef{Name: node.Name}
	evidence := []string{fmt.Sprintf("node_condition:%s=%s", fault.Type, fault.FaultStatus)}
	var actions []issuesapi.ReviewedAction
	if !node.Spec.Unschedulable {
		actions = append(actions, issuesapi.ReviewedAction{ActionID: resourceactions.ActionNodeCordon, Target: target, Evidence: evidence})
	}
	if (fault.Source == health.NodeFaultSourceNVSentinel || fault.Source == health.NodeFaultSourceEKS) && !quarantinedByNVSentinel(node) {
		actions = append(actions, issuesapi.ReviewedAction{ActionID: resourceactions.ActionNodeDrain, Target: target, Evidence: evidence})
	}
	return actions
}

// nvsentinelQuarantineAnnotation is how NVSentinel's runbook tells its own
// quarantine from anyone else's cordon or taint. Its cordon-by label is not
// used: the prefix is configurable and the label may outlive an uncordon.
const nvsentinelQuarantineAnnotation = "quarantineHealthEvent"

// nvsentinelDryRunAnnotation marks a quarantine NVSentinel only recorded: in
// dry-run it neither cordons nor drains.
const nvsentinelDryRunAnnotation = "quarantineHealthEventDryRun"

// The node need not be unschedulable: NVSentinel may quarantine by taint
// alone, and its node-drainer drains either way. It treats an empty or "[]"
// value as no quarantine.
func quarantinedByNVSentinel(node *corev1.Node) bool {
	v := strings.TrimSpace(node.Annotations[nvsentinelQuarantineAnnotation])
	return v != "" && v != "[]" && node.Annotations[nvsentinelDryRunAnnotation] != "True"
}

// VersionSkew describes a detected minor version skew across cluster nodes.
type VersionSkew struct {
	Versions   map[string][]string `json:"versions"` // minor version -> node names
	MinVersion string              `json:"minVersion"`
	MaxVersion string              `json:"maxVersion"`
}

// DetectVersionSkew checks for minor version differences across nodes.
// Returns nil if all nodes are on the same minor version (patch-only differences are normal).
func DetectVersionSkew(nodes []*corev1.Node) *VersionSkew {
	if len(nodes) == 0 {
		return nil
	}

	versions := make(map[string][]string) // minor version -> node names
	for _, node := range nodes {
		ver := node.Status.NodeInfo.KubeletVersion
		minor := extractMinorVersion(ver)
		if minor == "" {
			continue
		}
		versions[minor] = append(versions[minor], node.Name)
	}

	if len(versions) <= 1 {
		return nil
	}

	// Find min and max versions
	var minV, maxV string
	for v := range versions {
		if minV == "" || v < minV {
			minV = v
		}
		if maxV == "" || v > maxV {
			maxV = v
		}
	}

	return &VersionSkew{
		Versions:   versions,
		MinVersion: minV,
		MaxVersion: maxV,
	}
}

// extractMinorVersion extracts "v1.28" from "v1.28.3" or "1.28" from "1.28.3".
func extractMinorVersion(version string) string {
	version = strings.TrimPrefix(version, "v")
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "." + parts[1]
}

// acceleratorPodsByNode maps each node to its non-terminal Pods that request
// GPUs or other accelerators, built once per detection scope. Callers redact
// the refs per user.
func acceleratorPodsByNode(cache *ResourceCache, scope *DetectScope) map[string][]issuesapi.Ref {
	return scope.get("acceleratorPodsByNode", func() any {
		byNode := map[string][]issuesapi.Ref{}
		lister := cache.Pods()
		if lister == nil {
			return byNode
		}
		pods, _ := lister.List(labels.Everything())
		for _, pod := range pods {
			if pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				continue
			}
			if accelerators.EffectivePodAcceleratorRequests(pod) == nil {
				continue
			}
			byNode[pod.Spec.NodeName] = append(byNode[pod.Spec.NodeName], issuesapi.Ref{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name})
		}
		for node, refs := range byNode {
			sort.Slice(refs, func(i, j int) bool {
				if refs[i].Namespace != refs[j].Namespace {
					return refs[i].Namespace < refs[j].Namespace
				}
				return refs[i].Name < refs[j].Name
			})
			// Detections share these slices; clipping makes any append copy.
			byNode[node] = slices.Clip(refs)
		}
		return byNode
	}).(map[string][]issuesapi.Ref)
}
