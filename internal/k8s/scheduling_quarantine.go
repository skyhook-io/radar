package k8s

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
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

// cordonHolds reports whether the node's cordon keeps the Pod off it.
func cordonHolds(pod *corev1.Pod, n NodeFacts) bool {
	return n.Cordoned && !tolerates(pod.Spec.Tolerations, corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule})
}

// nvsentinelCordons returns the nodes the Pod can't use because NVSentinel
// cordoned them.
func nvsentinelCordons(pod *corev1.Pod, nodes []NodeFacts) []NodeFacts {
	var out []NodeFacts
	for _, n := range nodes {
		if n.NVSentinelCordoned && cordonHolds(pod, n) {
			out = append(out, n)
		}
	}
	return out
}

var cordonedCountPattern = regexp.MustCompile(`(\d+) node\(s\) were unschedulable`)

// withNVSentinelCordonReason adds the verdict's cordon count when NVSentinel
// cordoned a target node. Schedulers with dynamic resource allocation end the
// last clause, which is the cordon one, with "no new claims to deallocate", and
// the parser drops the two together. A verdict on other cordons stays as parsed.
func withNVSentinelCordonReason(pod *corev1.Pod, schedMsg string, reasons []SchedulingReason, nodes []NodeFacts) []SchedulingReason {
	if blockedByCordon(reasons) || len(nvsentinelCordons(pod, placementNodes(pod, nodes))) == 0 {
		return reasons
	}
	match := cordonedCountPattern.FindStringSubmatch(schedMsg)
	if match == nil {
		return reasons
	}
	count, _ := strconv.Atoi(match[1])
	return append(slices.Clone(reasons), SchedulingReason{Class: SchedNodeUnschedulable, NodeCount: count, Raw: match[0]})
}

func blockedByCordon(reasons []SchedulingReason) bool {
	return slices.ContainsFunc(reasons, func(r SchedulingReason) bool {
		return r.Class == SchedNodeUnschedulable && (r.TaintKey == "" || r.TaintKey == corev1.TaintNodeUnschedulable)
	})
}

// quarantineAction is the next step when a blocking taint is a quarantine mark
// or a blocking cordon is NVSentinel's, or "" when none is. Tolerating that
// taint, or lifting that cordon, would put the Pod on a node its monitor took
// out of service, so the advice for the other reasons stays and the quarantine
// is only ever waited out.
func quarantineAction(pod *corev1.Pod, reasons []SchedulingReason, nodes []NodeFacts, nodesLoaded bool, sc schedulingContext) string {
	targets := placementNodes(pod, nodes)
	cordons := nvsentinelCordons(pod, targets)
	if len(targets) == 0 && !sc.selectorUnsatisfiable {
		// The advice then allows for the rejected nodes being the Pod's targets.
		cordons = nvsentinelCordons(pod, nodes)
	}
	if !slices.ContainsFunc(reasons, func(r SchedulingReason) bool { return r.Class == SchedUntoleratedTaint }) &&
		(len(cordons) == 0 || !blockedByCordon(reasons)) {
		return ""
	}
	var quarantine, ordinary []string
	held, open := 0, 0
	// Nodes with a role taint, such as the control plane's, aren't candidates
	// unless the Pod targets nothing else.
	rolesOnly := len(targets) > 0 && !slices.ContainsFunc(targets, func(n NodeFacts) bool { return !hasNodeRoleTaint(n) })
	for _, n := range targets {
		quarantined, reserved := n.NVSentinelCordoned && cordonHolds(pod, n), false
		for _, t := range n.Taints {
			if (t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute) || tolerates(pod.Spec.Tolerations, t) {
				continue
			}
			switch {
			case quarantineMarks(t.Key, t.Value, []NodeFacts{n}) != "":
				quarantined = true
				quarantine = appendNew(quarantine, t.Key)
			case isNodeRoleTaint(t.Key) && !rolesOnly:
				reserved = true
			case isNodeRoleTaint(t.Key), !isNodeLifecycleTaint(t.Key):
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

	if held > 0 || len(cordons) > 0 {
		candidates := targets
		if len(targets) == 0 {
			candidates = nodes
		}
		sc.recoverNodes = recoverableNodes(pod, candidates, rolesOnly)
	}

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
			} else if len(sc.recoverNodes) > 0 {
				r.Class = SchedNodeUnschedulable
				rest = append(rest, r)
			}
		case r.Class == SchedUntoleratedTaint && !slices.Contains(ordinary, r.TaintKey) && quarantineMarks(r.TaintKey, r.TaintValue, nodes) != "":
			named = appendNew(named, r.TaintKey)
		default:
			if r.TaintKey != "" && slices.Contains(ordinary, r.TaintKey) {
				r.Class = SchedUntoleratedTaint
			}
			every = every && r.Class == SchedNodeUnschedulable && isNodeRoleTaint(r.TaintKey)
			rest = append(rest, r)
		}
	}
	if !unnamed && len(named) == 0 && len(cordons) == 0 {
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
		} else if (len(ordinary) > 0 && len(rest) > 0) || (nodesLoaded && sc.defaultOrder && hasLaterFilterReason(rest)) {
			return unschedulableAction(rest, sc)
		}
	}
	if len(cordons) > 0 && len(sc.recoverNodes) == 0 {
		rest = slices.DeleteFunc(rest, func(r SchedulingReason) bool { return r.Class == SchedNodeUnschedulable })
	}
	slices.Sort(named)
	keep := strings.TrimSpace(leaveQuarantineTaints(named) + " " + leaveNVSentinelCordons(cordons))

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

// recoverableNodes returns the nodes no quarantine holds that a cordon or a
// lifecycle taint such as not-ready keeps the Pod off.
func recoverableNodes(pod *corev1.Pod, nodes []NodeFacts, rolesOnly bool) []string {
	var names []string
	for _, n := range nodes {
		unavailable, excluded := cordonHolds(pod, n), n.NVSentinelCordoned
		for _, t := range n.Taints {
			if (t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute) || tolerates(pod.Spec.Tolerations, t) {
				continue
			}
			role := isNodeRoleTaint(t.Key)
			excluded = excluded || (role && !rolesOnly) || quarantineMarks(t.Key, t.Value, []NodeFacts{n}) != ""
			unavailable = unavailable || (isNodeLifecycleTaint(t.Key) && !role)
		}
		if unavailable && !excluded {
			names = append(names, n.Name)
		}
	}
	return names
}

// nodeNames words a list of nodes as "gpu-1" or "gpu-1 and 2 more".
func nodeNames(names []string) string {
	first := slices.Min(names)
	if len(names) == 1 {
		return first
	}
	return fmt.Sprintf("%s and %d more", first, len(names)-1)
}

func leaveNVSentinelCordons(nodes []NodeFacts) string {
	switch len(nodes) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("Don't uncordon node %s until its fault is fixed: NVSentinel cordoned it and may cordon it again while the fault lasts.", nodes[0].Name)
	}
	return fmt.Sprintf("Don't uncordon node %s until their faults are fixed: NVSentinel cordoned them and may cordon them again while the faults last.", nodeNames(nodeFactNames(nodes)))
}

// nvsentinelCordonCause says which of the Pod's target nodes NVSentinel
// cordoned, when the verdict names a cordon, and points to their fault Issues.
func nvsentinelCordonCause(pod *corev1.Pod, reasons []SchedulingReason, nodes []NodeFacts) (cause, pointer string) {
	cordons := nvsentinelCordons(pod, placementNodes(pod, nodes))
	if len(cordons) == 0 || !blockedByCordon(reasons) {
		return "", ""
	}
	verb := "is"
	if len(cordons) > 1 {
		verb = "are"
	}
	return fmt.Sprintf("Node %s %s cordoned by NVSentinel for a fault.", nodeNames(nodeFactNames(cordons)), verb), faultIssuePointer(cordons)
}

func nodeFactNames(nodes []NodeFacts) []string {
	names := make([]string, len(nodes))
	for i, n := range nodes {
		names[i] = n.Name
	}
	return names
}

func leaveQuarantineTaints(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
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

// heldByTaint keeps the nodes the quarantine taint marks.
func heldByTaint(taint corev1.Taint, targets []NodeFacts) []NodeFacts {
	var out []NodeFacts
	for _, n := range targets {
		if quarantineMarks(taint.Key, taint.Value, []NodeFacts{n}) != "" && slices.ContainsFunc(n.Taints, func(t corev1.Taint) bool { return t.Key == taint.Key && t.Value == taint.Value }) {
			out = append(out, n)
		}
	}
	return out
}

// faultIssuePointer names the held nodes whose fault has its own Issue.
func faultIssuePointer(held []NodeFacts) string {
	var names []string
	for _, n := range held {
		if n.Faulted {
			names = append(names, n.Name)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" Node %s has a fault Issue with the details.", names[0])
	}
	return fmt.Sprintf(" Node %s have fault Issues with the details.", nodeNames(names))
}

func isNodeRoleTaint(key string) bool {
	return strings.HasPrefix(key, "node-role.kubernetes.io/")
}

func hasNodeRoleTaint(n NodeFacts) bool {
	return slices.ContainsFunc(n.Taints, func(t corev1.Taint) bool { return isNodeRoleTaint(t.Key) })
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}
