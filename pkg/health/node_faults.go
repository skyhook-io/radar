package health

import (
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
