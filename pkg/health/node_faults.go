package health

import (
	"encoding/json"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// NodeFaultCondition is a node condition a known health monitor writes, with
// the status that means the fault is present. Any other status, Unknown
// included, is not a fault.
type NodeFaultCondition struct {
	Type        corev1.NodeConditionType `json:"type"`
	FaultStatus corev1.ConditionStatus   `json:"faultStatus"`
	Source      string                   `json:"source"`
	Accelerator bool                     `json:"accelerator"`
	Level       Level                    `json:"level"`
}

const (
	NodeFaultSourceNVSentinel = "NVSentinel"
	NodeFaultSourceEKS        = "EKS node monitoring agent"
	NodeFaultSourceAKS        = "AKS GPU health monitoring"
	NodeFaultSourceNPD        = "node-problem-detector"
)

// NodeFaultConditions is the closed list of node conditions Radar reads as
// faults. Conditions not listed here stay ignored.
//
// NVSentinel writes a condition only for fatal health events and clears it to
// False on recovery, so every row is unhealthy. EKS's agent uses the opposite
// polarity: AcceleratedHardwareReady=False is a terminal fault that warrants a
// reboot or replacement. AKS documents NVLink inactivity as reduced multi-GPU
// performance, so it alone is degraded; AKS's docs name XIDError/NVLinkDown
// while its node-problem-detector plugin config writes XIDErrors/
// NVLinkStatusInactive, so both spellings are listed.
var NodeFaultConditions = []NodeFaultCondition{
	{Type: "GpuMemWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuPcieWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuNvlinkWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuInforomWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuThermalWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuPowerWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuSmWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuPmuWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuMcuWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuDriverWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GpuNvswitchFatalWatch", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "SysLogsXIDError", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "SysLogsSXIDError", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "SysLogsGPUFallenOff", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNVSentinel, Accelerator: true, Level: LevelUnhealthy},
	{Type: "AcceleratedHardwareReady", FaultStatus: corev1.ConditionFalse, Source: NodeFaultSourceEKS, Accelerator: true, Level: LevelUnhealthy},
	{Type: "GPUMissing", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceAKS, Accelerator: true, Level: LevelUnhealthy},
	{Type: "XIDErrors", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceAKS, Accelerator: true, Level: LevelUnhealthy},
	{Type: "XIDError", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceAKS, Accelerator: true, Level: LevelUnhealthy},
	{Type: "NVLinkStatusInactive", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceAKS, Accelerator: true, Level: LevelDegraded},
	{Type: "NVLinkDown", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceAKS, Accelerator: true, Level: LevelDegraded},
	{Type: "KernelDeadlock", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNPD, Level: LevelUnhealthy},
	{Type: "ReadonlyFilesystem", FaultStatus: corev1.ConditionTrue, Source: NodeFaultSourceNPD, Level: LevelUnhealthy},
}

// NodeQuarantineTaint is a taint a known tool puts on a node to keep Pods off
// it while the node is faulty, being checked or being repaired.
type NodeQuarantineTaint struct {
	Key string
	// Value restricts the row to one value; empty matches any.
	Value string
	// Marks completes "marks a node …".
	Marks string
}

// NodeQuarantineTaints is the closed list of quarantine taints recognised by
// key alone.
//
// NVSentinel applies nvcre-cert-failed and external-remediation itself; the
// nvidia.com keys are the ones its documentation gives for rulesets, which most
// installs leave at cordon only. HyperPod uses the same taint for a detected
// fault and while a deep health check runs. Karpenter's reboot taint belongs to
// node repair, unlike karpenter.sh/disrupted, which any consolidation adds.
// EKS's agent, AKS and node-problem-detector report conditions and add no
// fault taint of their own.
var NodeQuarantineTaints = []NodeQuarantineTaint{
	{Key: "nvidia.com/gpu-error", Marks: "quarantined for a GPU fault"},
	{Key: "nvidia.com/gpu-xid-error", Marks: "quarantined for a GPU fault"},
	{Key: "nvidia.com/gpu-nvlink-error", Marks: "quarantined for a GPU fault"},
	{Key: "nvidia.com/syslog-xid-error", Marks: "quarantined for a GPU fault"},
	{Key: "nvsentinel.dgxc.nvidia.com/nvcre-cert-failed", Marks: "that failed NVIDIA's cluster readiness certification"},
	{Key: "nvsentinel.dgxc.nvidia.com/external-remediation", Marks: "NVSentinel handed over for repair"},
	{Key: "sagemaker.amazonaws.com/node-health-status", Value: "Unschedulable", Marks: "SageMaker HyperPod holds back for a detected fault or a deep health check"},
	{Key: "karpenter.sh/rebooting", Marks: "Karpenter is rebooting to repair it"},
}

// KnownNodeQuarantineTaint returns the table row for a taint.
func KnownNodeQuarantineTaint(key, value string) (NodeQuarantineTaint, bool) {
	for _, t := range NodeQuarantineTaints {
		if t.Key == key && (t.Value == "" || t.Value == value) {
			return t, true
		}
	}
	return NodeQuarantineTaint{}, false
}

// KnownNodeFaultCondition returns the table row for a condition type.
func KnownNodeFaultCondition(t corev1.NodeConditionType) (NodeFaultCondition, bool) {
	for _, c := range NodeFaultConditions {
		if c.Type == t {
			return c, true
		}
	}
	return NodeFaultCondition{}, false
}

// NodeFault is a known fault condition currently in its fault status.
type NodeFault struct {
	NodeFaultCondition
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since,omitzero"`
}

// NodeFaults reports the node's known fault conditions in their fault status,
// in condition order. Cordon, taints and removal are not consulted: a
// quarantined node keeps its fault until the monitor clears it.
func NodeFaults(node *corev1.Node) []NodeFault {
	var faults []NodeFault
	for _, cond := range node.Status.Conditions {
		known, ok := KnownNodeFaultCondition(cond.Type)
		if !ok || cond.Status != known.FaultStatus {
			continue
		}
		faults = append(faults, NodeFault{NodeFaultCondition: known, Reason: cond.Reason, Message: cond.Message, Since: cond.LastTransitionTime.Time})
	}
	return faults
}

const (
	// nvsentinelQuarantineAnnotation is how NVSentinel's runbook tells its own
	// quarantine from anyone else's cordon or taint. Its cordon-by label is not
	// used: the prefix is configurable and the label may outlive an uncordon.
	nvsentinelQuarantineAnnotation = "quarantineHealthEvent"
	// nvsentinelDryRunAnnotation marks a quarantine NVSentinel only recorded:
	// in dry-run it neither cordons nor drains.
	nvsentinelDryRunAnnotation = "quarantineHealthEventDryRun"
	// nvsentinelAppliedTaintsAnnotation lists, as JSON, the taints of the
	// current quarantine, including ones that were on the node before it.
	nvsentinelAppliedTaintsAnnotation = "quarantineHealthEventAppliedTaints"
	// nvsentinelCordonedAnnotation is "True" when the current quarantine
	// cordons the node; nvsentinelCordonPreExistingAnnotation is set when the
	// cordon was already there, and NVSentinel leaves that one in place.
	nvsentinelCordonedAnnotation          = "quarantineHealthEventIsCordoned"
	nvsentinelCordonPreExistingAnnotation = "quarantineHealthEventCordonPreExisting"
	// nvsentinelStateLabel records NVSentinel's drain lifecycle state.
	nvsentinelStateLabel = "dgxc.nvidia.com/nvsentinel-state"
)

// NVSentinelQuarantineActive reports whether NVSentinel currently holds the
// node in quarantine (by cordon, taint, or both). An empty or "[]" value is no
// quarantine, and a dry run neither cordons nor drains.
func NVSentinelQuarantineActive(annotations map[string]string) bool {
	v := strings.TrimSpace(annotations[nvsentinelQuarantineAnnotation])
	return v != "" && v != "[]" && annotations[nvsentinelDryRunAnnotation] != "True"
}

// NVSentinelCordoned reports whether the node's cordon is one NVSentinel applied
// for its current quarantine, not a person's.
func NVSentinelCordoned(node *corev1.Node) bool {
	_, preExisting := node.Annotations[nvsentinelCordonPreExistingAnnotation]
	return node.Spec.Unschedulable && NVSentinelQuarantineActive(node.Annotations) &&
		node.Annotations[nvsentinelCordonedAnnotation] == "True" && !preExisting
}

// NVSentinelQuarantineTaints returns the taints the node carries now that
// NVSentinel applied for its current quarantine, whatever their key. A taint
// that was already on the node is somebody else's.
func NVSentinelQuarantineTaints(node *corev1.Node) []corev1.Taint {
	if !NVSentinelQuarantineActive(node.Annotations) {
		return nil
	}
	var applied []struct {
		Key         string `json:"key"`
		Value       string `json:"value"`
		Effect      string `json:"effect"`
		PreExisting bool   `json:"preExisting"`
	}
	if json.Unmarshal([]byte(node.Annotations[nvsentinelAppliedTaintsAnnotation]), &applied) != nil {
		return nil
	}
	var out []corev1.Taint
	for _, t := range node.Spec.Taints {
		for _, a := range applied {
			if !a.PreExisting && a.Key == t.Key && a.Value == t.Value && a.Effect == string(t.Effect) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// NVSentinelDrainOwned reports whether NVSentinel's node-drainer currently owns
// evacuation for this node. When dgxc.nvidia.com/nvsentinel-state is
// drain-failed (terminal) or drain-stopped (halted by a rule set), NVSentinel
// is no longer draining the node and its runbook expects manual draining.
func NVSentinelDrainOwned(annotations, labels map[string]string) bool {
	if !NVSentinelQuarantineActive(annotations) {
		return false
	}
	state := strings.TrimSpace(labels[nvsentinelStateLabel])
	return state != "drain-failed" && state != "drain-stopped"
}
