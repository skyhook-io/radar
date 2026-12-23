package k8s

import (
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/health"
)

// quarantineMarks says what a quarantine taint marks a node as, or "" for any
// other taint. A taint outside the known list counts only if one of nodes records
// it as NVSentinel's: elsewhere the same key can be the operator's own.
func quarantineMarks(key, value string, nodes []NodeFacts) string {
	if known, ok := health.KnownNodeQuarantineTaint(key, value); ok {
		return known.Marks
	}
	for _, n := range nodes {
		if slices.ContainsFunc(n.NVSentinelTaints, func(t corev1.Taint) bool { return t.Key == key && t.Value == value }) {
			return "NVSentinel quarantined as unhealthy"
		}
	}
	return ""
}

const waitForHealthyCapacity = "the Pod waits for healthy capacity: a repaired node or a new one."

// quarantineAction is the next step when a blocking taint is a quarantine mark,
// or "" when none is. Tolerating that taint would put the Pod on a node its
// monitor took out of service, so the advice for the other reasons stays and
// the quarantine is only ever waited out.
func quarantineAction(pod *corev1.Pod, reasons []SchedulingReason, nodes []NodeFacts, nodesLoaded bool, sc schedulingContext) string {
	if !slices.ContainsFunc(reasons, func(r SchedulingReason) bool { return r.Class == SchedUntoleratedTaint }) {
		return ""
	}
	var quarantine, ordinary []string
	held, open := 0, 0
	targets := placementNodes(pod, nodes)
	for _, n := range targets {
		quarantined, reserved := false, false
		for _, t := range n.Taints {
			if (t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute) || tolerates(pod.Spec.Tolerations, t) {
				continue
			}
			switch {
			case quarantineMarks(t.Key, t.Value, []NodeFacts{n}) != "":
				quarantined = true
				quarantine = appendNew(quarantine, t.Key)
			case isNodeRoleTaint(t.Key):
				reserved = true
			case !isNodeLifecycleTaint(t.Key):
				ordinary = appendNew(ordinary, t.Key)
			}
		}
		if quarantined {
			held++
		} else if !reserved {
			open++
		}
	}
	// A toleration one target needs would also admit the Pod to a quarantined one.
	ordinary = slices.DeleteFunc(ordinary, func(key string) bool { return slices.Contains(quarantine, key) })
	slices.Sort(ordinary)

	var named []string
	var rest []SchedulingReason
	// Without nodes, a verdict naming only quarantine taints (and control-plane
	// ones, which aren't candidates) accounts for every node.
	every := len(nodes) == 0
	unnamed := false
	for _, r := range reasons {
		switch {
		case r.Class == SchedUntoleratedTaint && r.TaintKey == "" && held > 0:
			unnamed = true
			if len(ordinary) > 0 {
				sc.taintKeys = ordinary
				rest = append(rest, r)
			}
		case r.Class == SchedUntoleratedTaint && !slices.Contains(ordinary, r.TaintKey) && quarantineMarks(r.TaintKey, r.TaintValue, nodes) != "":
			named = appendNew(named, r.TaintKey)
		default:
			every = every && r.Class == SchedNodeUnschedulable && isNodeRoleTaint(r.TaintKey)
			rest = append(rest, r)
		}
	}
	if !unnamed && len(named) == 0 {
		return ""
	}
	if len(targets) > 0 {
		// The scheduler checks taints before the selector, so it also names taints
		// of nodes the Pod doesn't target. Those aren't the Pod's to act on, nor is
		// a control-plane taint while a node meant for workloads is blocked.
		rest = slices.DeleteFunc(rest, func(r SchedulingReason) bool {
			return (r.Class == SchedUntoleratedTaint && r.TaintKey != "" && !slices.Contains(ordinary, r.TaintKey)) ||
				(r.Class == SchedNodeUnschedulable && isNodeRoleTaint(r.TaintKey))
		})
		if held > 0 {
			named = quarantine
		} else if len(ordinary) > 0 && len(rest) > 0 {
			return unschedulableAction(rest, sc)
		}
	}
	slices.Sort(named)
	keep := leaveQuarantineTaints(named)

	if len(nodes) > 0 {
		every = nodesLoaded && held > 0 && open == 0 && !slices.ContainsFunc(rest, func(r SchedulingReason) bool {
			return r.Class != SchedUntoleratedTaint && r.Class != SchedNodeAffinitySelector && r.Class != SchedNodeUnschedulable
		})
	}
	if every {
		// What rejected nodes the Pod doesn't target no longer matters, but a
		// taint on its own targets still blocks it once they are repaired.
		rest = slices.DeleteFunc(rest, func(r SchedulingReason) bool { return r.Class != SchedUntoleratedTaint })
		return strings.TrimSpace(keep + " Every candidate node is quarantined, so " + waitForHealthyCapacity + " " + unschedulableAction(rest, sc))
	}

	selectorOnly := len(rest) > 0 && !slices.ContainsFunc(rest, func(r SchedulingReason) bool { return r.Class != SchedNodeAffinitySelector })
	if selectorOnly && len(nodes) == 0 && sc.defaultOrder {
		return "Some nodes were rejected before the nodeSelector/affinity check. If they're the pod's target nodes, " + waitForHealthyCapacity +
			" Otherwise, " + lowerFirst(actionForSchedClass(rest[0], sc)) + " " + keep
	}
	if held > 0 && !hasLaterFilterReason(rest) {
		// A quarantined node matches the selector, so the mismatch elsewhere is
		// the Pod's intent.
		rest = slices.DeleteFunc(rest, func(r SchedulingReason) bool { return r.Class == SchedNodeAffinitySelector })
	}
	if len(rest) == 0 {
		return keep
	}
	action := unschedulableAction(rest, sc)
	if action == "" {
		action = genericUnschedulableAction
	}
	return action + " " + keep
}

func leaveQuarantineTaints(keys []string) string {
	word, them := "taint", "it keeps"
	if len(keys) > 1 {
		word, them = "taints", "they keep"
	}
	return fmt.Sprintf("Don't tolerate or remove quarantine %s %s for a regular workload: %s Pods off a node that isn't fit to run them.", word, quotedList(keys), them)
}

func quotedList(keys []string) string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = fmt.Sprintf("%q", k)
	}
	return strings.Join(quoted, ", ")
}

// faultIssuePointer names the nodes held by taint whose fault has its own Issue.
func faultIssuePointer(taint corev1.Taint, targets []NodeFacts) string {
	var names []string
	for _, n := range targets {
		if n.Faulted && quarantineMarks(taint.Key, taint.Value, []NodeFacts{n}) != "" && slices.ContainsFunc(n.Taints, func(t corev1.Taint) bool { return t.Key == taint.Key && t.Value == taint.Value }) {
			names = append(names, n.Name)
		}
	}
	slices.Sort(names)
	switch {
	case len(names) == 0:
		return ""
	case len(names) == 1:
		return fmt.Sprintf(" Node %s has a fault Issue with the details.", names[0])
	default:
		return fmt.Sprintf(" Node %s and %d more have fault Issues with the details.", names[0], len(names)-1)
	}
}

func isNodeRoleTaint(key string) bool {
	return strings.HasPrefix(key, "node-role.kubernetes.io/")
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}
